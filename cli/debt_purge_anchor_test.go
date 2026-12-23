package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/assembly"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/query"
	"github.com/SpellingDragon/tagent/runtime/task"
)

func TestNonADRDocsAndShapeRatchetsPurgedWithADR0008Present(t *testing.T) {
	repoRoot := filepath.Clean("..")

	adrPath := filepath.Join(repoRoot, "docs", "adr", "0008-static-assembly-and-uniform-contracts.md")
	adrRaw, err := os.ReadFile(adrPath)
	if err != nil {
		t.Fatalf("read %s: %v", adrPath, err)
	}
	adr := string(adrRaw)
	for _, token := range []string{
		"ADR-0008",
		"ADR-0007",
		"ADR-0004",
		"FactStore",
		"PreHook",
		"PostHook",
		"Verdict",
		"StatefulConsumer",
		"PluginMount",
		"tool/spec",
	} {
		if !strings.Contains(adr, token) {
			t.Errorf("ADR-0008 does not state %q", token)
		}
	}

	for _, requiredRel := range []string{
		"docs/adr/0001-dev-reverse-sync.md",
		"docs/adr/0002-delivery-obligations-as-chain-facts.md",
		"docs/adr/0003-meditation-trigger-is-a-state-machine.md",
		"docs/adr/0004-feature-mounting-is-a-plugin-registry.md",
		"docs/adr/0005-reflection-subject-is-the-host-itself.md",
		"docs/adr/0006-three-hooks-is-the-core-iteration-principle.md",
		"docs/adr/0007-generation-scoped-runtime-plugin-lifecycle.md",
		"docs/adr/0008-static-assembly-and-uniform-contracts.md",
		"docs/adr/0009-feature-endpoint-and-pure-three-hooks.md",
		"docs/adr/0010-minimal-open-kernel.md",
		"README.md",
		"tool/spec/spec.go",
		"examples/wechat-bot/resources/prompts",
	} {
		if _, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(requiredRel))); err != nil {
			t.Errorf("required artifact %s is missing: %v", requiredRel, err)
		}
	}

	adr0010Path := filepath.Join(repoRoot, "docs", "adr", "0010-minimal-open-kernel.md")
	adr0010Raw, err := os.ReadFile(adr0010Path)
	if err != nil {
		t.Fatalf("read %s: %v", adr0010Path, err)
	}
	adr0010 := string(adr0010Raw)
	for _, token := range []string{
		"ADR-0010",
		"FactStore",
		"MemoryIndex",
		"ModuleEnv",
	} {
		if !strings.Contains(adr0010, token) {
			t.Errorf("ADR-0010 does not state %q", token)
		}
	}

	readmeRaw, err := os.ReadFile(filepath.Join(repoRoot, "README.md"))
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	readmeLines := strings.Split(strings.TrimRight(string(readmeRaw), "\n"), "\n")
	if len(readmeLines) > 100 {
		t.Errorf("README.md has %d lines, want <= 100", len(readmeLines))
	}

	for _, retiredRel := range []string{
		"docs/wiki",
		"docs/api",
		"docs/demos",
		"docs/notes",
		"docs/archive",
		"docs/FACT-VOCABULARY.md",
		"docs/SMOKE-RESULTS.md",
		"docs/comment-gate-tooling.md",
		"openspec/specs",
		"GLOSSARY.md",
		"CHANGELOG.md",
		"CONTRIBUTING.md",
		"README.en.md",
	} {
		if _, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(retiredRel))); err == nil {
			t.Errorf("retired non-ADR debt path %s still exists", retiredRel)
		}
	}

	archiveDir := filepath.Join(repoRoot, "openspec", "changes", "archive")
	if archiveEntries, err := os.ReadDir(archiveDir); err == nil {
		for _, entry := range archiveEntries {
			if entry.Name() == ".DS_Store" {
				continue
			}
			t.Errorf("retired archive entry %s still exists under openspec/changes/archive", entry.Name())
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read %s: %v", archiveDir, err)
	}

	for _, retiredRel := range []string{
		"scripts/gates/check_doc_budget.py",
		"scripts/gates/check_doc_links.py",
		"scripts/gates/check_spec_hygiene.py",
		"scripts/gates/gen_godoc.sh",
		"scripts/gates/check_concept_budget.py",
		"scripts/gates/check_vocabulary_alignment.py",
		"scripts/gates/check_product_surface.py",
		"scripts/gates/check_window_bounds.py",
		"scripts/codetools/package_layout.go",
	} {
		if _, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(retiredRel))); err == nil {
			t.Errorf("retired shape/doc ratchet script %s still exists", retiredRel)
		}
	}

	spacedChainPrefix := "//" + " 契约: docs/"
	tightChainPrefix := "//" + "契约: docs/"
	var skeletonFiles []string
	var chainFiles []string
	walkErr := filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "openspec", ".wechat-config", ".dev":
				return filepath.SkipDir
			}
			return nil
		}
		rel, relErr := filepath.Rel(repoRoot, path)
		if relErr != nil {
			return relErr
		}
		relSlash := filepath.ToSlash(rel)
		if d.Name() == "skeleton_assert.go" {
			skeletonFiles = append(skeletonFiles, relSlash)
		}
		if strings.HasSuffix(d.Name(), ".go") &&
			relSlash != "assembly/nirvana_coherence_anchor_test.go" &&
			relSlash != "cli/debt_purge_anchor_test.go" {
			raw, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			text := string(raw)
			if strings.Contains(text, spacedChainPrefix) || strings.Contains(text, tightChainPrefix) {
				chainFiles = append(chainFiles, relSlash)
			}
		}
		return nil
	})
	if walkErr != nil {
		t.Fatalf("walk repo root %s: %v", repoRoot, walkErr)
	}
	if len(skeletonFiles) > 0 {
		t.Errorf("found %d retired skeleton_assert.go files (sample: %v)", len(skeletonFiles), skeletonFiles[:min(5, len(skeletonFiles))])
	}
	if len(chainFiles) > 0 {
		t.Errorf("found %d Go files with retired doc contract-chain comments (sample: %v)", len(chainFiles), chainFiles[:min(5, len(chainFiles))])
	}

	shell := NewCLI(nil, query.AuthorizationScope{})
	var stdout, stderr bytes.Buffer
	if code := shell.Main(context.Background(), []string{"bogus"}, &stdout, &stderr); code != 2 {
		t.Fatalf("Main exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "unknown command") {
		t.Fatalf("Main stderr = %q, want named unknown-command refusal", stderr.String())
	}
}

func TestCLIRunRejectsInvalidConfigCleanlyAfterPurge(t *testing.T) {
	t.Chdir(t.TempDir())

	cases := []struct {
		name     string
		args     []string
		wantCode int
		wantErr  string
	}{
		{name: "empty arguments", args: nil, wantCode: 2, wantErr: "usage: tagent"},
		{name: "unknown subcommand", args: []string{"bogus"}, wantCode: 2, wantErr: `unknown command "bogus"`},
		{name: "unknown invoke flag", args: []string{"invoke", "-no-such-flag"}, wantCode: 2, wantErr: "flag provided but not defined"},
		{name: "missing invoke identity", args: []string{"invoke", "-agent", "a"}, wantCode: 2, wantErr: "usage: tagent invoke"},
		{name: "unknown query flag", args: []string{"query", "-no-such-flag"}, wantCode: 2, wantErr: "flag provided but not defined"},
		{name: "unknown start flag", args: []string{"start", "-no-such-flag"}, wantCode: 2, wantErr: "flag provided but not defined"},
	}
	for _, tc := range cases {
		shell := NewCLI(nil, query.AuthorizationScope{})
		var stdout, stderr bytes.Buffer
		code := shell.Main(context.Background(), tc.args, &stdout, &stderr)
		if code == 0 {
			t.Errorf("%s: Main exit code = 0, want non-zero refusal", tc.name)
			continue
		}
		if code != tc.wantCode {
			t.Errorf("%s: Main exit code = %d, want %d (stderr: %s)", tc.name, code, tc.wantCode, stderr.String())
			continue
		}
		if !strings.Contains(stderr.String(), tc.wantErr) {
			t.Errorf("%s: Main stderr = %q, want %q", tc.name, stderr.String(), tc.wantErr)
		}
	}

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read working directory: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("rejected CLI runs left files behind: %v", entries)
	}

	closed := NewCLI(nil, query.AuthorizationScope{})
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	if err := closed.authenticate(req); !errors.Is(err, ErrDiagnosticNotOpen) {
		t.Fatalf("authenticate without credential = %v, want ErrDiagnosticNotOpen", err)
	}

	opened := NewCLI(nil, query.AuthorizationScope{}, WithRequestCredential("secret-token"))
	req = httptest.NewRequest(http.MethodGet, "/healthz", nil)
	if err := opened.authenticate(req); !errors.Is(err, ErrRequestNotAuthenticated) {
		t.Fatalf("authenticate without bearer = %v, want ErrRequestNotAuthenticated", err)
	}
	rec := httptest.NewRecorder()
	opened.handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated diagnostic status = %d, want 401", rec.Code)
	}
}

// stubEchoModel echoes the latest user message as one completed response.
type stubEchoModel struct{}

// GenerateContent returns one completed assistant response echoing the input.
func (stubEchoModel) GenerateContent(ctx context.Context, req *model.Request) (<-chan *model.Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	reply := "echo"
	if req != nil {
		for i := len(req.Messages) - 1; i >= 0; i-- {
			if req.Messages[i].Role == model.RoleUser {
				reply = "echo: " + req.Messages[i].Content
				break
			}
		}
	}
	ch := make(chan *model.Response, 1)
	ch <- &model.Response{
		Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: reply}}},
		Done:    true,
	}
	close(ch)
	return ch, nil
}

// Info reports the descriptor of stubEchoModel.
func (stubEchoModel) Info() model.Info {
	return model.Info{Name: "stub-echo"}
}

// TestCLIQueryAndHTTPReadSurfaceWithOpenFactStore verifies CLI query and GET /query JSON output against a WithFactStore run.
func TestCLIQueryAndHTTPReadSurfaceWithOpenFactStore(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	addr := event.Address{AgentID: "assistant", SessionID: "cli-query-session"}
	scope := durable.Session(addr)
	taskID := event.TaskID("cli-query-task")

	memStore := ledger.NewMemoryFactStore()
	defer func() {
		if err := memStore.Close(); err != nil {
			t.Errorf("close host-owned memory store: %v", err)
		}
	}()

	admittedBody, err := task.EncodeAdmittedFact(taskID, task.Spec{
		TaskID: taskID,
		CallID: "call-seed",
		Source: addr,
		Target: addr,
	})
	if err != nil {
		t.Fatalf("EncodeAdmittedFact failed: %v", err)
	}
	sum := sha256.Sum256(admittedBody)
	if _, err := memStore.AppendCommitted(ctx, scope, durable.FactRecord{
		Header: durable.FactHeader{
			ID:            "evt-cli-query-task-admitted",
			Scope:         scope,
			Timestamp:     time.Now().UTC(),
			Type:          task.TaskRecordFactType,
			PayloadSHA256: hex.EncodeToString(sum[:]),
			BodyLen:       int64(len(admittedBody)),
			Summary:       "seeded single-ledger task",
			Meta:          map[string]string{event.MetaKeyTaskID: string(taskID)},
		},
		Body: admittedBody,
	}); err != nil {
		t.Fatalf("seed single-ledger task fact failed: %v", err)
	}

	decl := &config.Declaration{
		Entry:  string(addr.AgentID),
		Agents: []config.AgentSpec{{ID: string(addr.AgentID), Model: "stub-echo"}},
	}
	run, err := assembly.Assemble(ctx, decl, map[event.AgentID]assembly.NativeAgent{
		addr.AgentID: {Model: stubEchoModel{}},
	}, assembly.WithFactStore(memStore))
	if err != nil {
		t.Fatalf("assembly.Assemble with WithFactStore failed: %v", err)
	}
	defer func() {
		report, closeErr := run.Close(context.Background(), agent.CloseRequest{
			Address: addr,
			Timeout: time.Now().Add(5 * time.Second),
		})
		if closeErr != nil {
			t.Errorf("run.Close failed: %v", closeErr)
		}
		if !report.Drained {
			t.Errorf("run.Close drained = false, unsettled = %+v", report.Unsettled)
		}
	}()

	const token = "cli-query-bearer-token"
	authScope := query.AuthorizationScope{
		Agents:   []event.AgentID{addr.AgentID},
		Sessions: []event.Address{addr},
	}
	shell := NewCLI(run, authScope, WithRequestCredential(token))

	var preSnap query.Snapshot
	waitDeadline := time.Now().Add(5 * time.Second)
	for {
		var preQueryOut, preQueryErr bytes.Buffer
		if code := shell.Main(ctx, []string{"query", "-kind", string(query.ObjectTask)}, &preQueryOut, &preQueryErr); code != 0 {
			t.Fatalf("CLI pre-invoke query exit = %d, stderr = %s", code, preQueryErr.String())
		}
		preSnap = query.Snapshot{}
		if err := json.Unmarshal(preQueryOut.Bytes(), &preSnap); err != nil {
			t.Fatalf("decode pre-invoke snapshot failed: %v", err)
		}
		if len(preSnap.Details) == 1 &&
			preSnap.Details[0].Ref.TaskID == taskID &&
			preSnap.Details[0].State.Task.Status == task.StatusInterrupted &&
			preSnap.Details[0].State.Task.Consumed &&
			len(run.SessionFacts(addr)) > 0 {
			break
		}
		if time.Now().After(waitDeadline) {
			t.Fatalf("pre-invoke task Details = %+v (facts=%d), want cold-boot auto-wake consumed interrupted task %s",
				preSnap.Details, len(run.SessionFacts(addr)), taskID)
		}
		time.Sleep(15 * time.Millisecond)
	}

	var invokeOut, invokeErr bytes.Buffer
	if code := shell.Main(ctx, []string{
		"invoke",
		"-agent", string(addr.AgentID),
		"-session", string(addr.SessionID),
		"-invocation", "inv-cli-query",
		"-text", "hello snapshot",
	}, &invokeOut, &invokeErr); code != 0 {
		t.Fatalf("CLI invoke exit = %d, stderr = %s", code, invokeErr.String())
	}

	assertSnapshot := func(label string, raw []byte) {
		t.Helper()
		var snap query.Snapshot
		if err := json.Unmarshal(raw, &snap); err != nil {
			t.Fatalf("%s: decode query.Snapshot JSON failed: %v (raw=%s)", label, err, string(raw))
		}
		if snap.Revision == 0 {
			t.Fatalf("%s: Revision = 0, want positive revision", label)
		}
		if len(snap.Watermarks) == 0 {
			t.Fatalf("%s: Watermarks empty, want per-source watermarks", label)
		}
		var sawAgent, sawSession, sawTask bool
		for _, detail := range snap.Details {
			switch detail.Ref.Kind {
			case query.ObjectAgent:
				if detail.Ref.Address.AgentID == addr.AgentID && detail.State.Agent.Configured && detail.State.Agent.Resident {
					sawAgent = true
				}
			case query.ObjectSession:
				if detail.Ref.Address == addr {
					sawSession = true
				}
			case query.ObjectTask:
				if detail.Ref.TaskID == taskID && detail.State.Task.Status == task.StatusInterrupted && detail.State.Task.Consumed {
					sawTask = true
				}
			}
		}
		if !sawAgent || !sawSession || !sawTask {
			t.Fatalf("%s: snapshot missing expected dimensions: agent=%v session=%v task=%v details=%+v",
				label, sawAgent, sawSession, sawTask, snap.Details)
		}
	}

	var queryOut, queryErr bytes.Buffer
	if code := shell.Main(ctx, []string{"query"}, &queryOut, &queryErr); code != 0 {
		t.Fatalf("CLI query exit = %d, stderr = %s", code, queryErr.String())
	}
	assertSnapshot("cli query", queryOut.Bytes())

	var taskOut, taskErr bytes.Buffer
	if code := shell.Main(ctx, []string{"query", "-kind", string(query.ObjectTask)}, &taskOut, &taskErr); code != 0 {
		t.Fatalf("CLI query -kind task exit = %d, stderr = %s", code, taskErr.String())
	}
	var taskSnap query.Snapshot
	if err := json.Unmarshal(taskOut.Bytes(), &taskSnap); err != nil {
		t.Fatalf("decode task-filtered snapshot failed: %v", err)
	}
	if len(taskSnap.Details) != 1 || taskSnap.Details[0].Ref.Kind != query.ObjectTask || taskSnap.Details[0].Ref.TaskID != taskID {
		t.Fatalf("task-filtered Details = %+v, want single task %s", taskSnap.Details, taskID)
	}

	req := httptest.NewRequest(http.MethodGet, "/query", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	shell.handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /query status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("GET /query Content-Type = %q, want application/json", ct)
	}
	assertSnapshot("GET /query", rec.Body.Bytes())
}

// TestCLIServeShutdownTimeoutStillClosesRun verifies a slow HTTP connection that exhausts server.Shutdown still forces server close and executes run.Close.
func TestCLIServeShutdownTimeoutStillClosesRun(t *testing.T) {
	prevGrace := serveShutdownGrace
	serveShutdownGrace = 80 * time.Millisecond
	t.Cleanup(func() { serveShutdownGrace = prevGrace })

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	addr := event.Address{AgentID: "assistant", SessionID: "cli-serve-timeout-session"}
	memStore := ledger.NewMemoryFactStore()
	defer func() {
		if err := memStore.Close(); err != nil {
			t.Errorf("close memory store: %v", err)
		}
	}()

	inHandler := make(chan struct{})
	releaseHandler := make(chan struct{})
	var inOnce, relOnce sync.Once
	release := func() { relOnce.Do(func() { close(releaseHandler) }) }
	t.Cleanup(release)

	slowDiag := plugin.ModuleFunc{
		ModuleName: "slow-diag",
		BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
			return plugin.Bundle{
				Name: "slow-diag",
				Diagnostics: func(context.Context) (any, error) {
					inOnce.Do(func() { close(inHandler) })
					<-releaseHandler
					return "slow", nil
				},
			}, nil
		},
	}

	decl := &config.Declaration{
		Entry:   string(addr.AgentID),
		Plugins: []config.PluginMount{{Name: "slow-diag"}},
		Agents:  []config.AgentSpec{{ID: string(addr.AgentID), Model: "stub-echo"}},
	}
	run, err := assembly.Assemble(ctx, decl, map[event.AgentID]assembly.NativeAgent{
		addr.AgentID: {Model: stubEchoModel{}},
	}, assembly.WithFactStore(memStore), assembly.WithModules(slowDiag))
	if err != nil {
		t.Fatalf("assembly.Assemble failed: %v", err)
	}

	if _, err := run.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-serve-timeout",
		Address:      addr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "hello before slow shutdown"}},
	}); err != nil {
		t.Fatalf("run.Invoke failed: %v", err)
	}

	const token = "serve-timeout-token"
	shell := NewCLI(run, query.AuthorizationScope{
		Agents:   []event.AgentID{addr.AgentID},
		Sessions: []event.Address{addr},
	}, WithRequestCredential(token))

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen failed: %v", err)
	}

	serveCtx, stopServe := context.WithCancel(context.Background())
	serveErrCh := make(chan error, 1)
	go func() {
		serveErrCh <- shell.Serve(serveCtx, listener)
	}()

	reqDone := make(chan struct{})
	go func() {
		defer close(reqDone)
		req, reqErr := http.NewRequest(http.MethodGet, "http://"+listener.Addr().String()+"/diagnostics", nil)
		if reqErr != nil {
			return
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, doErr := (&http.Client{}).Do(req)
		if doErr == nil && resp != nil {
			_ = resp.Body.Close()
		}
	}()

	select {
	case <-inHandler:
	case <-time.After(5 * time.Second):
		stopServe()
		release()
		t.Fatal("timed out waiting for slow /diagnostics handler to start")
	}

	stopServe()

	var serveErr error
	select {
	case serveErr = <-serveErrCh:
	case <-time.After(5 * time.Second):
		release()
		t.Fatal("CLI.Serve hung after server.Shutdown timeout")
	}
	release()
	<-reqDone

	if !errors.Is(serveErr, context.DeadlineExceeded) {
		t.Fatalf("CLI.Serve error = %v, want joined context.DeadlineExceeded from server.Shutdown", serveErr)
	}

	snap, ok, err := memStore.LoadCheckpoint(context.Background(), durable.Session(addr))
	if err != nil || !ok || len(snap.Payload) == 0 {
		t.Fatalf("session checkpoint after timed-out HTTP shutdown = (ok=%v len=%d err=%v), want run.Close checkpoint flushed", ok, len(snap.Payload), err)
	}
	if _, err := run.Invoke(context.Background(), assembly.InvokeRequest{
		InvocationID: "inv-after-serve-close",
		Address:      addr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "must fail closed"}},
	}); err == nil {
		t.Fatal("run.Invoke succeeded after CLI.Serve returned, want closed run")
	}
}
