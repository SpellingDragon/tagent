// Package checkpoint_test exercises the uniform stateful consumer coordinator
// from outside the checkpoint package.
package checkpoint_test

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/checkpoint"
)

// matrixRestore records one Restore call answered by matrixConsumer.
type matrixRestore struct {
	Scope   event.Address
	Payload string
}

// matrixConsumer is one stateful consumer keeping per-scope applied fact IDs and
// answering JSON snapshots.
type matrixConsumer struct {
	mu          sync.Mutex
	name        string
	states      map[event.Address][]event.EventID
	applied     map[event.Address][]event.EventID
	skipFacts   map[event.EventID]bool
	restores    []matrixRestore
	snapshotFn  func(event.Address) ([]byte, error)
	restoreErrs map[event.Address]error
	applyErrs   map[event.Address]error
}

func newMatrixConsumer(name string) *matrixConsumer {
	return &matrixConsumer{
		name:        name,
		states:      map[event.Address][]event.EventID{},
		applied:     map[event.Address][]event.EventID{},
		skipFacts:   map[event.EventID]bool{},
		restoreErrs: map[event.Address]error{},
		applyErrs:   map[event.Address]error{},
	}
}

func (c *matrixConsumer) Name() string { return c.name }

func (c *matrixConsumer) Apply(_ context.Context, scope event.Address, record plugin.CommittedFact) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.applyErrs[scope]; err != nil {
		return err
	}
	if c.skipFacts[record.ID] {
		return nil
	}
	c.states[scope] = append(c.states[scope], record.ID)
	c.applied[scope] = append(c.applied[scope], record.ID)
	return nil
}

func (c *matrixConsumer) Snapshot(_ context.Context, scope event.Address) ([]byte, error) {
	c.mu.Lock()
	fn := c.snapshotFn
	c.mu.Unlock()
	if fn != nil {
		return fn(scope)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	facts := c.states[scope]
	if facts == nil {
		facts = []event.EventID{}
	}
	return json.Marshal(facts)
}

func (c *matrixConsumer) Restore(_ context.Context, scope event.Address, data []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.restores = append(c.restores, matrixRestore{Scope: scope, Payload: string(data)})
	if err := c.restoreErrs[scope]; err != nil {
		return err
	}
	var facts []event.EventID
	if err := json.Unmarshal(data, &facts); err != nil {
		return err
	}
	if facts == nil {
		facts = []event.EventID{}
	}
	c.states[scope] = facts
	return nil
}

func (c *matrixConsumer) seed(scope event.Address, ids ...event.EventID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.states[scope] = append([]event.EventID(nil), ids...)
}

func (c *matrixConsumer) state(scope event.Address) []event.EventID {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]event.EventID(nil), c.states[scope]...)
}

func (c *matrixConsumer) appliedFacts(scope event.Address) []event.EventID {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]event.EventID(nil), c.applied[scope]...)
}

func (c *matrixConsumer) restoredFor(scope event.Address) bool {
	_, ok := c.restoredPayload(scope)
	return ok
}

func (c *matrixConsumer) restoredPayload(scope event.Address) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := len(c.restores) - 1; i >= 0; i-- {
		if c.restores[i].Scope == scope {
			return c.restores[i].Payload, true
		}
	}
	return "", false
}

func (c *matrixConsumer) restoreCount(scope event.Address) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	count := 0
	for _, item := range c.restores {
		if item.Scope == scope {
			count++
		}
	}
	return count
}

func (c *matrixConsumer) setSnapshotFn(fn func(event.Address) ([]byte, error)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.snapshotFn = fn
}

func (c *matrixConsumer) skipFact(ids ...event.EventID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, id := range ids {
		c.skipFacts[id] = true
	}
}

func (c *matrixConsumer) setRestoreErr(scope event.Address, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		delete(c.restoreErrs, scope)
		return
	}
	c.restoreErrs[scope] = err
}

func sameIDs(got, want []event.EventID) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func idStrings(ids []event.EventID) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = string(id)
	}
	return out
}

func appendID(ids []event.EventID, id event.EventID) []event.EventID {
	out := make([]event.EventID, 0, len(ids)+1)
	out = append(out, ids...)
	return append(out, id)
}

// testFactWriter appends test facts and reads them back with assigned sequences.
type testFactWriter struct {
	t     *testing.T
	ctx   context.Context
	store durable.FactStore
	next  int
}

func (w *testFactWriter) append(scope durable.Scope, id event.EventID, typ string, body string) durable.FactRecord {
	w.t.Helper()
	return w.appendRaw(scope, id, typ, []byte(body))
}

func (w *testFactWriter) appendRaw(scope durable.Scope, id event.EventID, typ string, body []byte) durable.FactRecord {
	w.t.Helper()
	w.next++
	rec := durable.FactRecord{
		Header: durable.FactHeader{
			ID:        id,
			Scope:     scope,
			Timestamp: time.UnixMilli(1700000000000 + int64(w.next)),
			Type:      typ,
			Summary:   string(id),
			BodyLen:   int64(len(body)),
		},
		Body: body,
	}
	if err := w.store.Append(w.ctx, rec); err != nil {
		w.t.Fatalf("append fact %q in %s: %v", id, scope, err)
	}
	stored, ok, err := w.store.Get(w.ctx, scope, id)
	if err != nil || !ok {
		w.t.Fatalf("read back fact %q in %s = (found=%v, err=%v)", id, scope, ok, err)
	}
	return stored
}

func openCheckpointTestStore(t *testing.T, root string, write bool) durable.FactStore {
	t.Helper()
	store, err := ledger.OpenFactStore(context.Background(), ledger.StorageConfig{
		Type:        ledger.StorageJournal,
		Root:        root,
		WriteRights: write,
	})
	if err != nil {
		t.Fatalf("OpenFactStore(root=%s, write=%v) = %v", root, write, err)
	}
	return store
}

func checkpointRecordsOf(t *testing.T, store durable.FactStore, scope durable.Scope) []durable.FactRecord {
	t.Helper()
	records, err := store.Scan(context.Background(), durable.ScanQuery{
		Scope: scope,
		Types: []string{event.TypeCheckpoint},
	})
	if err != nil {
		t.Fatalf("scan checkpoints of %s: %v", scope, err)
	}
	sort.Slice(records, func(i, j int) bool {
		return records[i].Header.Seq < records[j].Header.Seq
	})
	return records
}

func productionGoFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	var files []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		files = append(files, filepath.Join(dir, name))
	}
	sort.Strings(files)
	return files
}

func allGoFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	var files []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") {
			continue
		}
		files = append(files, filepath.Join(dir, name))
	}
	sort.Strings(files)
	return files
}

// assertCheckpointPackageHygiene proves the coordinator carries no retired
// fallback exemption symbols and no reverse imports into upper layers.
func assertCheckpointPackageHygiene(t *testing.T) {
	t.Helper()
	forbiddenIdents := map[string]bool{
		"fallbackSlices":      true,
		"IsFallbackSlice":     true,
		"restoredSlices":      true,
		"JudgeCoverage":       true,
		"NoteRestoredSlices":  true,
		"SeatGovernanceSlice": true,
		"SnapshotTasksSlice":  true,
		"RestoreTasksSlice":   true,
		"SeatTasksRestore":    true,
		"ApprovalSeatOptions": true,
		"SliceProjection":     true,
		"SliceDelivery":       true,
		"SliceTasks":          true,
		"SliceInputs":         true,
		"SliceCompress":       true,
		"SliceGovernance":     true,
	}
	forbiddenImports := []string{
		"github.com/SpellingDragon/tagent/runtime/agent",
		"github.com/SpellingDragon/tagent/runtime/state",
		"github.com/SpellingDragon/tagent/runtime/task",
		"github.com/SpellingDragon/tagent/runtime/delivery",
		"github.com/SpellingDragon/tagent/runtime/compress",
		"github.com/SpellingDragon/tagent/runtime/query",
		"github.com/SpellingDragon/tagent/features",
		"github.com/SpellingDragon/tagent/tool",
		"github.com/SpellingDragon/tagent/assembly",
	}
	fset := token.NewFileSet()
	prod := productionGoFiles(t, ".")
	if len(prod) == 0 {
		t.Fatalf("no production go files found")
	}
	for _, path := range prod {
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			ident, ok := node.(*ast.Ident)
			if ok && forbiddenIdents[ident.Name] {
				t.Errorf("%s still carries retired checkpoint identifier %q", filepath.Base(path), ident.Name)
			}
			return true
		})
	}
	for _, path := range allGoFiles(t, ".") {
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse imports of %s: %v", path, err)
		}
		for _, imp := range file.Imports {
			raw, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			for _, prefix := range forbiddenImports {
				if raw == prefix || strings.HasPrefix(raw, prefix+"/") {
					t.Errorf("%s imports forbidden package %q", filepath.Base(path), raw)
				}
			}
		}
	}
}

// TestUniformStatefulConsumerTracksPerScopeMatrixAndExplicitEmptyState tracks per-(consumer, scope) state and explicit empty checkpoints.
func TestUniformStatefulConsumerTracksPerScopeMatrixAndExplicitEmptyState(t *testing.T) {
	ctx := context.Background()

	assertCheckpointPackageHygiene(t)

	probeStore := ledger.NewMemoryFactStore()
	var probe *checkpoint.Consumer = checkpoint.NewConsumer(probeStore)
	if probe == nil {
		t.Fatalf("NewConsumer returned nil Consumer")
	}
	exempt := newMatrixConsumer("projection")
	exempt.setSnapshotFn(func(event.Address) ([]byte, error) { return nil, nil })
	if err := probe.Register(exempt); err != nil {
		t.Fatalf("Register(projection consumer) = %v", err)
	}
	if _, err := probe.CheckpointScope(ctx, durable.Framework()); !errors.Is(err, checkpoint.ErrEmptySlicePayload) {
		t.Fatalf("CheckpointScope with nil snapshot = %v, want ErrEmptySlicePayload", err)
	}
	exempt.setSnapshotFn(func(event.Address) ([]byte, error) { return []byte{}, nil })
	if _, err := probe.CheckpointScope(ctx, durable.Framework()); !errors.Is(err, checkpoint.ErrEmptySlicePayload) {
		t.Fatalf("CheckpointScope with empty snapshot = %v, want ErrEmptySlicePayload", err)
	}
	probeRecords, err := probeStore.Scan(ctx, durable.ScanQuery{Scope: durable.Framework()})
	if err != nil || len(probeRecords) != 0 {
		t.Fatalf("probe framework records = (%d, %v), want none after refused snapshots", len(probeRecords), err)
	}

	root := t.TempDir()
	store := openCheckpointTestStore(t, root, true)
	writer := &testFactWriter{t: t, ctx: ctx, store: store}

	sessionA := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	sessionB := event.Address{AgentID: "agent-a", SessionID: "session-b"}
	sessionC := event.Address{AgentID: "agent-a", SessionID: "session-c"}
	frameworkAddr := event.Address{}
	scopeA, err := checkpoint.ScopeOfAddress(sessionA)
	if err != nil || scopeA != durable.Session(sessionA) {
		t.Fatalf("ScopeOfAddress(%+v) = (%s, %v), want session scope", sessionA, scopeA, err)
	}
	scopeB, err := checkpoint.ScopeOfAddress(sessionB)
	if err != nil || scopeB != durable.Session(sessionB) {
		t.Fatalf("ScopeOfAddress(%+v) = (%s, %v), want session scope", sessionB, scopeB, err)
	}
	scopeC, err := checkpoint.ScopeOfAddress(sessionC)
	if err != nil || scopeC != durable.Session(sessionC) {
		t.Fatalf("ScopeOfAddress(%+v) = (%s, %v), want session scope", sessionC, scopeC, err)
	}
	scopeF, err := checkpoint.ScopeOfAddress(frameworkAddr)
	if err != nil || scopeF != durable.Framework() {
		t.Fatalf("ScopeOfAddress(zero address) = (%s, %v), want framework scope", scopeF, err)
	}
	if got, err := checkpoint.AddressOfScope(scopeA); err != nil || got != sessionA {
		t.Fatalf("AddressOfScope(scopeA) = (%+v, %v), want %+v", got, err, sessionA)
	}
	if got, err := checkpoint.AddressOfScope(scopeF); err != nil || got != frameworkAddr {
		t.Fatalf("AddressOfScope(scopeF) = (%+v, %v), want zero address", got, err)
	}

	xWriter := newMatrixConsumer("x-consumer")
	yWriter := newMatrixConsumer("y-consumer")
	old := checkpoint.NewConsumer(store)
	if err := old.Register(yWriter); err != nil {
		t.Fatalf("old.Register(y-consumer) = %v", err)
	}
	b1 := writer.append(scopeB, "b-1", event.TypeExternalInput, `{"n":1}`)
	b2 := writer.append(scopeB, "b-2", event.TypeAgentOutput, `{"n":2}`)
	if err := old.ApplyFact(ctx, scopeB, checkpoint.CommittedFactOf(b1)); err != nil {
		t.Fatalf("old ApplyFact(b-1) = %v", err)
	}
	if err := old.ApplyFact(ctx, scopeB, checkpoint.CommittedFactOf(b2)); err != nil {
		t.Fatalf("old ApplyFact(b-2) = %v", err)
	}
	cpB, err := old.CheckpointScope(ctx, scopeB)
	if err != nil {
		t.Fatalf("old CheckpointScope(session B) = %v", err)
	}
	if !strings.Contains(string(cpB.Body), `"y-consumer"`) || strings.Contains(string(cpB.Body), `"x-consumer"`) {
		t.Fatalf("old session B checkpoint = %s, want only y-consumer slice", cpB.Body)
	}
	b3 := writer.append(scopeB, "b-3", event.TypeExternalInput, `{"n":3}`)
	b4 := writer.append(scopeB, "b-4", event.TypeAgentOutput, `{"n":4}`)

	restorer := checkpoint.NewConsumer(store)
	if err := restorer.Register(xWriter); err != nil {
		t.Fatalf("restorer.Register(x-consumer) = %v", err)
	}
	if err := restorer.Register(yWriter); err != nil {
		t.Fatalf("restorer.Register(y-consumer) = %v", err)
	}

	a1 := writer.append(scopeA, "a-1", event.TypeExternalInput, `{"n":1}`)
	a2 := writer.append(scopeA, "a-2", event.TypeAgentOutput, `{"n":2}`)
	if err := restorer.ApplyFact(ctx, scopeA, checkpoint.CommittedFactOf(a1)); err != nil {
		t.Fatalf("restorer ApplyFact(a-1) = %v", err)
	}
	if err := restorer.ApplyFact(ctx, scopeA, checkpoint.CommittedFactOf(a2)); err != nil {
		t.Fatalf("restorer ApplyFact(a-2) = %v", err)
	}
	cpA, err := restorer.CheckpointScope(ctx, scopeA)
	if err != nil {
		t.Fatalf("CheckpointScope(session A) = %v", err)
	}
	if !strings.Contains(string(cpA.Body), `"x-consumer"`) || !strings.Contains(string(cpA.Body), `"y-consumer"`) {
		t.Fatalf("session A checkpoint = %s, want both consumer slices", cpA.Body)
	}
	a3 := writer.append(scopeA, "a-3", event.TypeExternalInput, `{"n":3}`)
	a4 := writer.append(scopeA, "a-4", event.TypeAgentOutput, `{"n":4}`)

	c1 := writer.append(scopeC, "c-1", event.TypeExternalInput, `{"n":1}`)
	c2 := writer.append(scopeC, "c-2", event.TypeAgentOutput, `{"n":2}`)
	xWriter.skipFact(c1.Header.ID, c2.Header.ID)
	for _, rec := range []durable.FactRecord{c1, c2} {
		if err := restorer.ApplyFact(ctx, scopeC, checkpoint.CommittedFactOf(rec)); err != nil {
			t.Fatalf("restorer ApplyFact(%s) = %v", rec.Header.ID, err)
		}
	}
	cpC, err := restorer.CheckpointScope(ctx, scopeC)
	if err != nil {
		t.Fatalf("CheckpointScope(session C) = %v", err)
	}
	if !strings.Contains(string(cpC.Body), `"x-consumer":[]`) {
		t.Fatalf("session C checkpoint = %s, want explicit empty x-consumer slice", cpC.Body)
	}
	if !strings.Contains(string(cpC.Body), `"y-consumer"`) {
		t.Fatalf("session C checkpoint = %s, want y-consumer slice", cpC.Body)
	}
	c3 := writer.append(scopeC, "c-3", event.TypeExternalInput, `{"n":3}`)

	f1 := writer.append(scopeF, "f-1", "framework.fact", `{"n":1}`)
	if err := restorer.ApplyFact(ctx, scopeF, checkpoint.CommittedFactOf(f1)); err != nil {
		t.Fatalf("restorer ApplyFact(f-1) = %v", err)
	}
	cpF, err := restorer.CheckpointScope(ctx, scopeF)
	if err != nil {
		t.Fatalf("CheckpointScope(framework) = %v", err)
	}
	if !strings.Contains(string(cpF.Body), `"x-consumer"`) || !strings.Contains(string(cpF.Body), `"y-consumer"`) {
		t.Fatalf("framework checkpoint = %s, want both consumer slices", cpF.Body)
	}
	f2 := writer.append(scopeF, "f-2", "framework.fact", `{"n":2}`)

	xLoad := newMatrixConsumer("x-consumer")
	yLoad := newMatrixConsumer("y-consumer")
	xLoad.seed(sessionC, "stale-c-1", "stale-c-2")
	reloaded := checkpoint.NewConsumer(store)
	if err := reloaded.Register(xLoad); err != nil {
		t.Fatalf("reloaded.Register(x-consumer) = %v", err)
	}
	if err := reloaded.Register(yLoad); err != nil {
		t.Fatalf("reloaded.Register(y-consumer) = %v", err)
	}
	if got := len(reloaded.Consumers()); got != 2 {
		t.Fatalf("Consumers() length = %d, want 2", got)
	}
	if err := reloaded.RestoreAll(ctx); err != nil {
		t.Fatalf("RestoreAll = %v", err)
	}

	wantA := []event.EventID{a1.Header.ID, a2.Header.ID, a3.Header.ID, a4.Header.ID}
	wantB := []event.EventID{b1.Header.ID, b2.Header.ID, b3.Header.ID, b4.Header.ID}
	wantBxApplied := []event.EventID{b1.Header.ID, b2.Header.ID, b3.Header.ID, b4.Header.ID}
	wantByApplied := []event.EventID{b3.Header.ID, b4.Header.ID}
	wantCx := []event.EventID{c3.Header.ID}
	wantCy := []event.EventID{c1.Header.ID, c2.Header.ID, c3.Header.ID}
	wantF := []event.EventID{f1.Header.ID, f2.Header.ID}

	if got := xLoad.state(sessionA); !sameIDs(got, wantA) {
		t.Fatalf("x session A state = %v, want %v", idStrings(got), idStrings(wantA))
	}
	if got := yLoad.state(sessionA); !sameIDs(got, wantA) {
		t.Fatalf("y session A state = %v, want %v", idStrings(got), idStrings(wantA))
	}
	if got := xLoad.state(sessionB); !sameIDs(got, wantB) {
		t.Fatalf("x session B state = %v, want full history %v", idStrings(got), idStrings(wantB))
	}
	if got := yLoad.state(sessionB); !sameIDs(got, wantB) {
		t.Fatalf("y session B state = %v, want %v", idStrings(got), idStrings(wantB))
	}
	if got := xLoad.appliedFacts(sessionB); !sameIDs(got, wantBxApplied) {
		t.Fatalf("x session B applied = %v, want full history %v", idStrings(got), idStrings(wantBxApplied))
	}
	if got := yLoad.appliedFacts(sessionB); !sameIDs(got, wantByApplied) {
		t.Fatalf("y session B applied = %v, want tail %v", idStrings(got), idStrings(wantByApplied))
	}
	if xLoad.restoredFor(sessionB) {
		t.Fatalf("x restored a session B slice that the old checkpoint never carried")
	}
	if !yLoad.restoredFor(sessionB) {
		t.Fatalf("y did not restore its session B slice")
	}
	if !xLoad.restoredFor(sessionA) || !yLoad.restoredFor(sessionA) {
		t.Fatalf("session A slices were not restored")
	}
	if !xLoad.restoredFor(sessionC) || !yLoad.restoredFor(sessionC) {
		t.Fatalf("session C slices were not restored")
	}
	if !xLoad.restoredFor(frameworkAddr) || !yLoad.restoredFor(frameworkAddr) {
		t.Fatalf("framework slices were not restored")
	}
	if got := xLoad.state(sessionC); !sameIDs(got, wantCx) {
		t.Fatalf("x session C state = %v, want %v after explicit empty restore", idStrings(got), idStrings(wantCx))
	}
	if got := yLoad.state(sessionC); !sameIDs(got, wantCy) {
		t.Fatalf("y session C state = %v, want %v", idStrings(got), idStrings(wantCy))
	}
	if payload, ok := xLoad.restoredPayload(sessionC); !ok || strings.TrimSpace(payload) != "[]" {
		t.Fatalf("x session C restore payload = (%q, %v), want explicit empty []", payload, ok)
	}
	if got := xLoad.state(frameworkAddr); !sameIDs(got, wantF) {
		t.Fatalf("x framework state = %v, want %v", idStrings(got), idStrings(wantF))
	}
	if got := yLoad.state(frameworkAddr); !sameIDs(got, wantF) {
		t.Fatalf("y framework state = %v, want %v", idStrings(got), idStrings(wantF))
	}

	type markWant struct {
		consumer string
		scope    durable.Scope
		last     durable.FactRecord
	}
	markWants := []markWant{
		{"x-consumer", scopeA, a4},
		{"y-consumer", scopeA, a4},
		{"x-consumer", scopeB, b4},
		{"y-consumer", scopeB, b4},
		{"x-consumer", scopeC, c3},
		{"y-consumer", scopeC, c3},
		{"x-consumer", scopeF, f2},
		{"y-consumer", scopeF, f2},
	}
	for _, want := range markWants {
		mark, ok := reloaded.Watermark(want.consumer, want.scope)
		if !ok || mark.Seq != want.last.Header.Seq || mark.EventID != want.last.Header.ID {
			t.Fatalf("Watermark(%q, %s) = (%+v, %v), want Seq=%d EventID=%q",
				want.consumer, want.scope, mark, ok, want.last.Header.Seq, want.last.Header.ID)
		}
	}

	a5 := writer.append(scopeA, "a-5", event.TypeExternalInput, `{"n":5}`)
	if err := reloaded.ApplyFact(ctx, scopeA, checkpoint.CommittedFactOf(a5)); err != nil {
		t.Fatalf("ApplyFact(a-5) = %v", err)
	}
	for _, name := range []string{"x-consumer", "y-consumer"} {
		mark, ok := reloaded.Watermark(name, scopeA)
		if !ok || mark.Seq != a5.Header.Seq || mark.EventID != a5.Header.ID {
			t.Fatalf("Watermark(%q, scopeA) after a-5 = (%+v, %v), want Seq=%d EventID=%q",
				name, mark, ok, a5.Header.Seq, a5.Header.ID)
		}
	}
	if mark, _ := reloaded.Watermark("x-consumer", scopeB); mark.Seq != b4.Header.Seq || mark.EventID != b4.Header.ID {
		t.Fatalf("scope B watermark changed by scope A fact: %+v", mark)
	}
	if mark, _ := reloaded.Watermark("y-consumer", scopeC); mark.Seq != c3.Header.Seq || mark.EventID != c3.Header.ID {
		t.Fatalf("scope C watermark changed by scope A fact: %+v", mark)
	}
	wantAWithTail := appendID(wantA, a5.Header.ID)
	if got := xLoad.state(sessionA); !sameIDs(got, wantAWithTail) {
		t.Fatalf("x session A state after a-5 = %v, want %v", idStrings(got), idStrings(wantAWithTail))
	}

	blankX := newMatrixConsumer("x-consumer")
	blankX.skipFact(c1.Header.ID, c2.Header.ID, c3.Header.ID)
	rewriter := checkpoint.NewConsumer(store)
	if err := rewriter.Register(blankX); err != nil {
		t.Fatalf("rewriter.Register(x-consumer) = %v", err)
	}
	for _, rec := range []durable.FactRecord{c1, c2, c3} {
		if err := rewriter.ApplyFact(ctx, scopeC, checkpoint.CommittedFactOf(rec)); err != nil {
			t.Fatalf("rewriter ApplyFact(%s) = %v", rec.Header.ID, err)
		}
	}
	beforeC := len(checkpointRecordsOf(t, store, scopeC))
	cpC2, err := rewriter.CheckpointScope(ctx, scopeC)
	if err != nil {
		t.Fatalf("rewrite CheckpointScope(session C) = %v", err)
	}
	afterC := len(checkpointRecordsOf(t, store, scopeC))
	if afterC != beforeC+1 {
		t.Fatalf("explicit-empty checkpoint write changed session C checkpoint count from %d to %d", beforeC, afterC)
	}
	if !strings.Contains(string(cpC2.Body), `"x-consumer":[]`) {
		t.Fatalf("rewritten session C checkpoint = %s, want explicit empty x-consumer slice", cpC2.Body)
	}
	againC, err := rewriter.CheckpointScope(ctx, scopeC)
	if err != nil {
		t.Fatalf("second rewrite CheckpointScope(session C) = %v", err)
	}
	if againC.Header.ID == cpC2.Header.ID || againC.Header.Seq <= cpC2.Header.Seq {
		t.Fatalf("repeated explicit-empty checkpoint did not advance generation salt: first=(%q,seq=%d) second=(%q,seq=%d)",
			cpC2.Header.ID, cpC2.Header.Seq, againC.Header.ID, againC.Header.Seq)
	}
	if got := len(checkpointRecordsOf(t, store, scopeC)); got != afterC+1 {
		t.Fatalf("repeated explicit-empty checkpoint write changed count from %d to %d, want %d", afterC, got, afterC+1)
	}

	if err := store.Close(); err != nil {
		t.Fatalf("Close store = %v", err)
	}
	reopened := openCheckpointTestStore(t, root, false)
	defer func() { _ = reopened.Close() }()

	finalX := newMatrixConsumer("x-consumer")
	finalY := newMatrixConsumer("y-consumer")
	final := checkpoint.NewConsumer(reopened)
	if err := final.Register(finalX); err != nil {
		t.Fatalf("final.Register(x-consumer) = %v", err)
	}
	if err := final.Register(finalY); err != nil {
		t.Fatalf("final.Register(y-consumer) = %v", err)
	}
	checkFinal := func() {
		t.Helper()
		if err := final.RestoreAll(ctx); err != nil {
			t.Fatalf("final RestoreAll = %v", err)
		}
		if got := finalX.state(sessionA); !sameIDs(got, wantAWithTail) {
			t.Fatalf("final x session A state = %v, want %v", idStrings(got), idStrings(wantAWithTail))
		}
		if got := finalY.state(sessionA); !sameIDs(got, wantAWithTail) {
			t.Fatalf("final y session A state = %v, want %v", idStrings(got), idStrings(wantAWithTail))
		}
		if got := finalX.state(sessionB); !sameIDs(got, wantB) {
			t.Fatalf("final x session B state = %v, want %v", idStrings(got), idStrings(wantB))
		}
		if got := finalY.state(sessionB); !sameIDs(got, wantB) {
			t.Fatalf("final y session B state = %v, want %v", idStrings(got), idStrings(wantB))
		}
		if got := finalX.state(sessionC); !sameIDs(got, []event.EventID{}) {
			t.Fatalf("final x session C state = %v, want explicit empty state", idStrings(got))
		}
		if got := finalY.state(sessionC); !sameIDs(got, wantCy) {
			t.Fatalf("final y session C state = %v, want %v", idStrings(got), idStrings(wantCy))
		}
		if payload, ok := finalX.restoredPayload(sessionC); !ok || strings.TrimSpace(payload) != "[]" {
			t.Fatalf("final x session C restore payload = (%q, %v), want []", payload, ok)
		}
		if finalX.restoredFor(sessionB) {
			t.Fatalf("final x restored a session B slice, want full replay")
		}
		if !finalY.restoredFor(sessionB) {
			t.Fatalf("final y did not restore its old session B slice")
		}
		if got := finalX.state(frameworkAddr); !sameIDs(got, wantF) {
			t.Fatalf("final x framework state = %v, want %v", idStrings(got), idStrings(wantF))
		}
		if got := finalY.state(frameworkAddr); !sameIDs(got, wantF) {
			t.Fatalf("final y framework state = %v, want %v", idStrings(got), idStrings(wantF))
		}
		finalMarks := []markWant{
			{"x-consumer", scopeA, a5},
			{"y-consumer", scopeA, a5},
			{"x-consumer", scopeB, b4},
			{"y-consumer", scopeB, b4},
			{"x-consumer", scopeC, c3},
			{"y-consumer", scopeC, c3},
			{"x-consumer", scopeF, f2},
			{"y-consumer", scopeF, f2},
		}
		for _, want := range finalMarks {
			mark, ok := final.Watermark(want.consumer, want.scope)
			if !ok || mark.Seq != want.last.Header.Seq || mark.EventID != want.last.Header.ID {
				t.Fatalf("final Watermark(%q, %s) = (%+v, %v), want Seq=%d EventID=%q",
					want.consumer, want.scope, mark, ok, want.last.Header.Seq, want.last.Header.ID)
			}
		}
	}
	checkFinal()
	checkFinal()
}

// TestUniformStatefulConsumerRefusesCorruptSlicePayload refuses corrupt checkpoint slices without polluting valid state.
func TestUniformStatefulConsumerRefusesCorruptSlicePayload(t *testing.T) {
	ctx := context.Background()

	root := t.TempDir()
	store := openCheckpointTestStore(t, root, true)
	writer := &testFactWriter{t: t, ctx: ctx, store: store}

	sessionS := event.Address{AgentID: "agent-a", SessionID: "session-s"}
	sessionT := event.Address{AgentID: "agent-a", SessionID: "session-t"}
	sessionU := event.Address{AgentID: "agent-a", SessionID: "session-u"}
	sessionV := event.Address{AgentID: "agent-a", SessionID: "session-v"}
	sessionE := event.Address{AgentID: "agent-a", SessionID: "session-e"}
	scopeS, err := checkpoint.ScopeOfAddress(sessionS)
	if err != nil {
		t.Fatalf("ScopeOfAddress(session S) = %v", err)
	}
	scopeT, err := checkpoint.ScopeOfAddress(sessionT)
	if err != nil {
		t.Fatalf("ScopeOfAddress(session T) = %v", err)
	}
	scopeU, _ := checkpoint.ScopeOfAddress(sessionU)
	scopeV, _ := checkpoint.ScopeOfAddress(sessionV)
	scopeE, _ := checkpoint.ScopeOfAddress(sessionE)

	xWriter := newMatrixConsumer("x-consumer")
	yWriter := newMatrixConsumer("y-consumer")
	setup := checkpoint.NewConsumer(store)
	if err := setup.Register(xWriter); err != nil {
		t.Fatalf("setup.Register(x-consumer) = %v", err)
	}
	if err := setup.Register(yWriter); err != nil {
		t.Fatalf("setup.Register(y-consumer) = %v", err)
	}

	s1 := writer.append(scopeS, "s-1", event.TypeExternalInput, `{"n":1}`)
	s2 := writer.append(scopeS, "s-2", event.TypeAgentOutput, `{"n":2}`)
	for _, rec := range []durable.FactRecord{s1, s2} {
		if err := setup.ApplyFact(ctx, scopeS, checkpoint.CommittedFactOf(rec)); err != nil {
			t.Fatalf("setup ApplyFact(%s) = %v", rec.Header.ID, err)
		}
	}
	cpS, err := setup.CheckpointScope(ctx, scopeS)
	if err != nil {
		t.Fatalf("CheckpointScope(session S) = %v", err)
	}
	validBody := append([]byte(nil), cpS.Body...)
	s3 := writer.append(scopeS, "s-3", event.TypeExternalInput, `{"n":3}`)

	t1 := writer.append(scopeT, "t-1", event.TypeExternalInput, `{"n":1}`)
	t2 := writer.append(scopeT, "t-2", event.TypeAgentOutput, `{"n":2}`)
	for _, rec := range []durable.FactRecord{t1, t2} {
		if err := setup.ApplyFact(ctx, scopeT, checkpoint.CommittedFactOf(rec)); err != nil {
			t.Fatalf("setup ApplyFact(%s) = %v", rec.Header.ID, err)
		}
	}
	cpT, err := setup.CheckpointScope(ctx, scopeT)
	if err != nil {
		t.Fatalf("CheckpointScope(session T) = %v", err)
	}
	if len(cpT.Body) == 0 {
		t.Fatalf("session T checkpoint carries no body")
	}
	t3 := writer.append(scopeT, "t-3", event.TypeAgentOutput, `{"n":3}`)

	assertValidCheckpointIntact := func(label string) {
		t.Helper()
		records := checkpointRecordsOf(t, store, scopeS)
		if len(records) != 1 {
			t.Fatalf("%s: session S checkpoint count = %d, want 1", label, len(records))
		}
		if records[0].Header.ID != cpS.Header.ID {
			t.Fatalf("%s: session S checkpoint id = %q, want %q", label, records[0].Header.ID, cpS.Header.ID)
		}
		if string(records[0].Body) != string(validBody) {
			t.Fatalf("%s: session S checkpoint body changed", label)
		}
	}

	xWriter.setSnapshotFn(func(event.Address) ([]byte, error) { return nil, nil })
	if _, err := setup.CheckpointScope(ctx, scopeS); !errors.Is(err, checkpoint.ErrEmptySlicePayload) {
		t.Fatalf("CheckpointScope with nil snapshot = %v, want ErrEmptySlicePayload", err)
	}
	assertValidCheckpointIntact("nil snapshot")

	xWriter.setSnapshotFn(func(event.Address) ([]byte, error) { return []byte{}, nil })
	if _, err := setup.CheckpointScope(ctx, scopeS); !errors.Is(err, checkpoint.ErrEmptySlicePayload) {
		t.Fatalf("CheckpointScope with empty snapshot bytes = %v, want ErrEmptySlicePayload", err)
	}
	assertValidCheckpointIntact("empty snapshot")

	xWriter.setSnapshotFn(func(event.Address) ([]byte, error) { return []byte("null"), nil })
	if _, err := setup.CheckpointScope(ctx, scopeS); !errors.Is(err, checkpoint.ErrEmptySlicePayload) {
		t.Fatalf("CheckpointScope with null snapshot = %v, want ErrEmptySlicePayload", err)
	}
	assertValidCheckpointIntact("null snapshot")

	xWriter.setSnapshotFn(func(event.Address) ([]byte, error) { return []byte("{broken"), nil })
	if _, err := setup.CheckpointScope(ctx, scopeS); !errors.Is(err, checkpoint.ErrCorruptSlice) {
		t.Fatalf("CheckpointScope with corrupt snapshot = %v, want ErrCorruptSlice", err)
	}
	assertValidCheckpointIntact("corrupt snapshot")

	snapshotErr := errors.New("injected snapshot failure")
	xWriter.setSnapshotFn(func(event.Address) ([]byte, error) { return nil, snapshotErr })
	if _, err := setup.CheckpointScope(ctx, scopeS); !errors.Is(err, snapshotErr) || !strings.Contains(err.Error(), "x-consumer") {
		t.Fatalf("CheckpointScope with failed snapshot = %v, want wrapped x-consumer failure", err)
	}
	assertValidCheckpointIntact("failed snapshot")
	xWriter.setSnapshotFn(nil)

	u1 := writer.append(scopeU, "u-1", event.TypeExternalInput, `{"n":1}`)
	_ = u1
	writer.appendRaw(scopeU, "cp-corrupt-envelope", event.TypeCheckpoint, []byte("{not-json"))
	v1 := writer.append(scopeV, "v-1", event.TypeExternalInput, `{"n":1}`)
	_ = v1
	writer.appendRaw(scopeV, "cp-corrupt-slice", event.TypeCheckpoint, []byte(`{"version":1,"cut_seq":1,"cut_event_id":"v-1","slices":{"x-consumer":{"broken"}}}`))
	e1 := writer.append(scopeE, "e-1", event.TypeExternalInput, `{"n":1}`)
	_ = e1
	writer.appendRaw(scopeE, "cp-empty-slice", event.TypeCheckpoint, []byte(`{"version":1,"cut_seq":1,"cut_event_id":"e-1","slices":{"x-consumer":null}}`))

	if err := store.Close(); err != nil {
		t.Fatalf("Close store = %v", err)
	}

	broken := openCheckpointTestStore(t, root, false)
	xLoad := newMatrixConsumer("x-consumer")
	yLoad := newMatrixConsumer("y-consumer")
	loader := checkpoint.NewConsumer(broken)
	if err := loader.Register(xLoad); err != nil {
		t.Fatalf("loader.Register(x-consumer) = %v", err)
	}
	if err := loader.Register(yLoad); err != nil {
		t.Fatalf("loader.Register(y-consumer) = %v", err)
	}

	if err := loader.RestoreScope(ctx, scopeT); err != nil {
		t.Fatalf("RestoreScope(session T) = %v", err)
	}
	wantT := []event.EventID{t1.Header.ID, t2.Header.ID, t3.Header.ID}
	if got := xLoad.state(sessionT); !sameIDs(got, wantT) {
		t.Fatalf("session T x state = %v, want %v", idStrings(got), idStrings(wantT))
	}
	if got := yLoad.state(sessionT); !sameIDs(got, wantT) {
		t.Fatalf("session T y state = %v, want %v", idStrings(got), idStrings(wantT))
	}
	tMark, ok := loader.Watermark("x-consumer", scopeT)
	if !ok || tMark.Seq != t3.Header.Seq || tMark.EventID != t3.Header.ID {
		t.Fatalf("session T x watermark = (%+v, %v), want Seq=%d EventID=%q", tMark, ok, t3.Header.Seq, t3.Header.ID)
	}

	assertScopeTUntouched := func(label string) {
		t.Helper()
		mark, ok := loader.Watermark("x-consumer", scopeT)
		if !ok || mark.Seq != t3.Header.Seq || mark.EventID != t3.Header.ID {
			t.Fatalf("%s: session T x watermark = (%+v, %v), want Seq=%d EventID=%q", label, mark, ok, t3.Header.Seq, t3.Header.ID)
		}
		mark, ok = loader.Watermark("y-consumer", scopeT)
		if !ok || mark.Seq != t3.Header.Seq || mark.EventID != t3.Header.ID {
			t.Fatalf("%s: session T y watermark = (%+v, %v), want Seq=%d EventID=%q", label, mark, ok, t3.Header.Seq, t3.Header.ID)
		}
		if got := xLoad.state(sessionT); !sameIDs(got, wantT) {
			t.Fatalf("%s: session T x state polluted: %v", label, idStrings(got))
		}
		if got := yLoad.state(sessionT); !sameIDs(got, wantT) {
			t.Fatalf("%s: session T y state polluted: %v", label, idStrings(got))
		}
	}

	if err := loader.RestoreScope(ctx, scopeU); !errors.Is(err, checkpoint.ErrCorruptCheckpoint) {
		t.Fatalf("RestoreScope(corrupt envelope) = %v, want ErrCorruptCheckpoint", err)
	}
	if mark, ok := loader.Watermark("x-consumer", scopeU); ok {
		t.Fatalf("corrupt envelope scope recorded watermark %+v", mark)
	}
	assertScopeTUntouched("corrupt envelope")

	if err := loader.RestoreScope(ctx, scopeV); !errors.Is(err, checkpoint.ErrCorruptSlice) || !strings.Contains(err.Error(), "x-consumer") {
		t.Fatalf("RestoreScope(corrupt slice) = %v, want ErrCorruptSlice naming x-consumer", err)
	}
	if mark, ok := loader.Watermark("x-consumer", scopeV); ok {
		t.Fatalf("corrupt slice scope recorded watermark %+v", mark)
	}
	assertScopeTUntouched("corrupt slice")

	if err := loader.RestoreScope(ctx, scopeE); !errors.Is(err, checkpoint.ErrEmptySlicePayload) || !strings.Contains(err.Error(), "x-consumer") {
		t.Fatalf("RestoreScope(empty slice) = %v, want ErrEmptySlicePayload naming x-consumer", err)
	}
	if mark, ok := loader.Watermark("x-consumer", scopeE); ok {
		t.Fatalf("empty slice scope recorded watermark %+v", mark)
	}
	assertScopeTUntouched("empty slice")

	restoreErr := errors.New("injected restore failure")
	xLoad.setRestoreErr(sessionS, restoreErr)
	if err := loader.RestoreScope(ctx, scopeS); !errors.Is(err, restoreErr) || !strings.Contains(err.Error(), "x-consumer") {
		t.Fatalf("RestoreScope(restore failure) = %v, want wrapped x-consumer failure", err)
	}
	if mark, ok := loader.Watermark("x-consumer", scopeS); ok {
		t.Fatalf("failed restore scope recorded x watermark %+v", mark)
	}
	if mark, ok := loader.Watermark("y-consumer", scopeS); ok {
		t.Fatalf("failed restore scope recorded y watermark %+v", mark)
	}
	assertScopeTUntouched("restore failure")

	xLoad.setRestoreErr(sessionS, nil)
	if err := loader.RestoreScope(ctx, scopeS); err != nil {
		t.Fatalf("RestoreScope(session S) after removing failure = %v", err)
	}
	wantS := []event.EventID{s1.Header.ID, s2.Header.ID, s3.Header.ID}
	if got := xLoad.state(sessionS); !sameIDs(got, wantS) {
		t.Fatalf("recovered x session S state = %v, want %v", idStrings(got), idStrings(wantS))
	}
	if got := yLoad.state(sessionS); !sameIDs(got, wantS) {
		t.Fatalf("recovered y session S state = %v, want %v", idStrings(got), idStrings(wantS))
	}
	sMark, ok := loader.Watermark("x-consumer", scopeS)
	if !ok || sMark.Seq != s3.Header.Seq || sMark.EventID != s3.Header.ID {
		t.Fatalf("recovered session S x watermark = (%+v, %v), want Seq=%d EventID=%q", sMark, ok, s3.Header.Seq, s3.Header.ID)
	}

	if err := loader.RestoreAll(ctx); err == nil {
		t.Fatalf("RestoreAll over corrupt scopes = nil, want named refusal")
	}
	assertScopeTUntouched("RestoreAll over corrupt scopes")
	if mark, ok := loader.Watermark("x-consumer", scopeS); !ok || mark.Seq != s3.Header.Seq || mark.EventID != s3.Header.ID {
		t.Fatalf("RestoreAll failure changed session S x watermark to (%+v, %v)", mark, ok)
	}

	if err := broken.Close(); err != nil {
		t.Fatalf("Close broken store = %v", err)
	}

	for _, addr := range []event.Address{sessionU, sessionV, sessionE} {
		dir := filepath.Join(root, ledger.SessionRangeKey(addr))
		if err := os.RemoveAll(dir); err != nil {
			t.Fatalf("remove corrupt scope dir %s: %v", dir, err)
		}
	}
	cleanStore := openCheckpointTestStore(t, root, false)
	defer func() { _ = cleanStore.Close() }()
	xClean := newMatrixConsumer("x-consumer")
	yClean := newMatrixConsumer("y-consumer")
	clean := checkpoint.NewConsumer(cleanStore)
	if err := clean.Register(xClean); err != nil {
		t.Fatalf("clean.Register(x-consumer) = %v", err)
	}
	if err := clean.Register(yClean); err != nil {
		t.Fatalf("clean.Register(y-consumer) = %v", err)
	}
	checkClean := func() {
		t.Helper()
		if err := clean.RestoreAll(ctx); err != nil {
			t.Fatalf("clean RestoreAll = %v", err)
		}
		if got := xClean.state(sessionS); !sameIDs(got, wantS) {
			t.Fatalf("clean x session S state = %v, want %v", idStrings(got), idStrings(wantS))
		}
		if got := yClean.state(sessionT); !sameIDs(got, wantT) {
			t.Fatalf("clean y session T state = %v, want %v", idStrings(got), idStrings(wantT))
		}
		for _, want := range []struct {
			name  string
			scope durable.Scope
			last  durable.FactRecord
		}{
			{"x-consumer", scopeS, s3},
			{"y-consumer", scopeS, s3},
			{"x-consumer", scopeT, t3},
			{"y-consumer", scopeT, t3},
		} {
			mark, ok := clean.Watermark(want.name, want.scope)
			if !ok || mark.Seq != want.last.Header.Seq || mark.EventID != want.last.Header.ID {
				t.Fatalf("clean Watermark(%q, %s) = (%+v, %v), want Seq=%d EventID=%q",
					want.name, want.scope, mark, ok, want.last.Header.Seq, want.last.Header.ID)
			}
		}
		for _, scope := range []durable.Scope{scopeU, scopeV, scopeE} {
			if mark, ok := clean.Watermark("x-consumer", scope); ok {
				t.Fatalf("clean restore recorded watermark %+v for removed corrupt scope %s", mark, scope)
			}
		}
	}
	checkClean()
	checkClean()
}
