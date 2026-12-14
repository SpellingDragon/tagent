// 契约: docs/wiki/memory/memory-architecture.md#hard-contracts
package ledger

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
)

func isRenameExpr(expr ast.Expr) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Rename" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == "os"
}

func isOSOpenExpr(expr ast.Expr) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Open" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == "os"
}

func isSyncCallExpr(expr ast.Expr) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Sync"
}

func callNameOf(expr ast.Expr) string {
	switch x := expr.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return x.Sel.Name
	default:
		return ""
	}
}

func hasDirSyncCapability(fn *ast.FuncDecl) bool {
	if fn.Body == nil {
		return false
	}
	hasOpen, hasSync := false, false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if isOSOpenExpr(call.Fun) {
			hasOpen = true
		}
		if isSyncCallExpr(call.Fun) {
			hasSync = true
		}
		return true
	})
	return hasOpen && hasSync
}

func collectDirSyncHelpers(t *testing.T, files []string) map[string]bool {
	t.Helper()
	helpers := map[string]bool{}
	fset := token.NewFileSet()
	for _, path := range files {
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if hasDirSyncCapability(fn) {
				helpers[fn.Name.Name] = true
			}
		}
	}
	return helpers
}

func isDirSyncCallName(name string, helpers map[string]bool) bool {
	if helpers[name] {
		return true
	}
	lower := strings.ToLower(name)
	return strings.Contains(lower, "sync") && strings.Contains(lower, "dir")
}

func funcHasDirSyncAfterPos(fn *ast.FuncDecl, pos token.Pos, helpers map[string]bool) bool {
	if fn.Body == nil {
		return false
	}
	found := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || call.Pos() <= pos {
			return true
		}
		if isDirSyncCallName(callNameOf(call.Fun), helpers) {
			found = true
			return false
		}
		return true
	})
	if found {
		return true
	}
	hasOpenAfter, hasSyncAfter := false, false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || call.Pos() <= pos {
			return true
		}
		if isOSOpenExpr(call.Fun) {
			hasOpenAfter = true
		}
		if isSyncCallExpr(call.Fun) {
			hasSyncAfter = true
		}
		return true
	})
	return hasOpenAfter && hasSyncAfter
}

func auditRenameDirSyncInFile(t *testing.T, path string, helpers map[string]bool) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	var allFuncs []*ast.FuncDecl
	for _, decl := range f.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok {
			allFuncs = append(allFuncs, fn)
		}
	}
	renameCount := 0
	for _, fn := range allFuncs {
		if fn.Body == nil {
			continue
		}
		var renamePos token.Pos
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if ok && isRenameExpr(call.Fun) {
				renameCount++
				renamePos = call.Pos()
			}
			return true
		})
		if !renamePos.IsValid() {
			continue
		}
		if funcHasDirSyncAfterPos(fn, renamePos, helpers) {
			continue
		}
		callerHasSync := false
		for _, caller := range allFuncs {
			if caller.Body == nil || caller == fn {
				continue
			}
			ast.Inspect(caller.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || callNameOf(call.Fun) != fn.Name.Name {
					return true
				}
				if funcHasDirSyncAfterPos(caller, call.Pos(), helpers) {
					callerHasSync = true
					return false
				}
				return true
			})
			if callerHasSync {
				break
			}
		}
		if !callerHasSync {
			t.Errorf("%s: function %s performs os.Rename without parent directory Sync barrier", path, fn.Name.Name)
		}
	}
	if renameCount == 0 {
		t.Errorf("%s: expected os.Rename calls to audit, found 0", path)
	}
}

func TestJournalCommitAndRenameFsyncParentDirectoryAndAtomicBatch(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()

	tier, err := OpenTier(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("OpenTier(journal): %v", err)
	}

	const keyCount = 600
	puts := make([]Pair, 0, keyCount)
	for i := 0; i < keyCount; i++ {
		puts = append(puts, Pair{
			Key:   fmt.Sprintf("batch:k:%04d", i),
			Value: []byte(fmt.Sprintf("value-%04d", i)),
		})
	}
	if err := tier.Store.Commit(ctx, Batch{Owner: durable.Framework(), Puts: puts}); err != nil {
		t.Fatalf("Commit(%d keys): %v", keyCount, err)
	}
	if err := tier.Close(); err != nil {
		t.Fatalf("Close tier: %v", err)
	}

	reopened, err := OpenTier(ctx, StorageConfig{Type: StorageJournal, Root: root})
	if err != nil {
		t.Fatalf("reopen OpenTier(journal): %v", err)
	}
	defer reopened.Close()
	for _, idx := range []int{0, keyCount / 2, keyCount - 1} {
		key := fmt.Sprintf("batch:k:%04d", idx)
		want := []byte(fmt.Sprintf("value-%04d", idx))
		pairs, err := reopened.Store.Read(ctx, Fetch{Key: key})
		if err != nil || len(pairs) != 1 || !bytes.Equal(pairs[0].Value, want) {
			t.Fatalf("Read(%s) after reopen = (%+v, %v), want %q", key, pairs, err, want)
		}
	}

	if _, err := os.Stat("rustviking_kv.go"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("rustviking_kv.go still exists in memory/ledger")
	}

	entries, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob *.go: %v", err)
	}
	var prodFiles []string
	for _, entry := range entries {
		if !strings.HasSuffix(entry, "_test.go") {
			prodFiles = append(prodFiles, entry)
		}
	}
	helpers := collectDirSyncHelpers(t, prodFiles)
	auditRenameDirSyncInFile(t, "journal.go", helpers)
	auditRenameDirSyncInFile(t, "session_journal.go", helpers)
}

func TestOpenTierRefusesRemovedRustVikingBackendAndPropagatesDirSyncError(t *testing.T) {
	ctx := context.Background()

	if _, err := os.Stat("rustviking_kv.go"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("rustviking_kv.go still exists in memory/ledger")
	}

	for _, tierType := range []StorageType{StorageType("file"), StorageType("rustviking")} {
		_, err := OpenTier(ctx, StorageConfig{Type: tierType, Root: t.TempDir()})
		if err == nil {
			t.Errorf("OpenTier(%q) succeeded, want ErrUnknownTier refusal", tierType)
			continue
		}
		if !errors.Is(err, ErrUnknownTier) {
			t.Errorf("OpenTier(%q) error = %v, want ErrUnknownTier", tierType, err)
		}
		lower := strings.ToLower(err.Error())
		if strings.Contains(lower, "executable") || strings.Contains(lower, "binary") {
			t.Errorf("OpenTier(%q) returned CLI probe error %v, want unknown StorageType refusal", tierType, err)
		}
	}

	root := t.TempDir()
	tier, err := OpenTier(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("OpenTier(journal): %v", err)
	}
	defer tier.Close()

	addr := event.Address{AgentID: "agent-a", SessionID: "session-dirsync"}
	const partition = 1
	commitOne := func(id event.EventID, typ string, seq int64, payload []byte) (FactCommitOutcome, error) {
		var bodyWire struct {
			Key     string `json:"key"`
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		}
		bodyWire.Key = string(id)
		bodyWire.Message.Content = string(payload)
		bodyBytes, err := json.Marshal(bodyWire)
		if err != nil {
			t.Fatalf("Marshal event body: %v", err)
		}
		return CommitFact(ctx, tier, FactCommit{
			Record: SegmentRecord{
				PartitionID: partition,
				WindowTS:    seq,
				Seq:         seq,
				EventKey:    id,
				EventTime:   seq,
				Body:        bodyBytes,
			}.WithChain(typ, addr.SessionID),
			Ref: OriginalRef{
				Key:             id,
				Owner:           addr,
				Format:          "text/plain",
				RetentionPolicy: "keep",
			},
			Body: payload,
		})
	}

	if outcome, err := commitOne("ev-1", event.TypeExternalInput, 1, []byte("hello")); err != nil || outcome != FactCommitted {
		t.Fatalf("commit base event = (%v, %v), want FactCommitted", outcome, err)
	}
	offset := event.CheckpointOffset{partition: 1}
	slices := []event.CheckpointSlice{{Name: "session", Payload: []byte(`{"ok":true}`)}}
	cp, err := event.CheckpointFor(offset, slices)
	if err != nil {
		t.Fatalf("CheckpointFor: %v", err)
	}
	cpPayload, err := event.CheckpointPayloadOf(cp)
	if err != nil {
		t.Fatalf("CheckpointPayloadOf: %v", err)
	}
	cpKey, err := event.CheckpointSessionKey(addr, offset, slices)
	if err != nil {
		t.Fatalf("CheckpointSessionKey: %v", err)
	}
	if !SetSessionWALSwitchFault(tier.Store, "dirsync") {
		t.Fatalf("SetSessionWALSwitchFault(dirsync) returned false")
	}
	if _, err := commitOne(event.EventID(cpKey), event.TypeCheckpoint, 2, cpPayload); !errors.Is(err, ErrCommitUncertain) {
		t.Fatalf("checkpoint with dirsync fault = %v, want ErrCommitUncertain", err)
	}
	SetSessionWALSwitchFault(tier.Store, "")

	observer, err := OpenTier(ctx, StorageConfig{Type: StorageJournal, Root: root})
	if err != nil {
		t.Fatalf("open observer tier: %v", err)
	}
	defer observer.Close()
	if _, held, err := observer.Segments.GetEventInPartition(ctx, "ev-1", partition); err != nil || !held {
		t.Fatalf("GetEventInPartition(ev-1) after dirsync fault = (held=%t, %v), want true", held, err)
	}
}
