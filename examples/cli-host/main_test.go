package main

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/assembly"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/query"
)

// TestCLISingleShotMockModel drives one zero-credential -c input through the assembly entry to a mock reply on stdout.
func TestCLISingleShotMockModel(t *testing.T) {
	t.Setenv("TAGENT_MODEL", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("TAGENT_API_KEY_ENV", "")

	var stdout, stderr bytes.Buffer
	code := run([]string{"-c", "hello"}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("run exit = %d, stderr = %s", code, stderr.String())
	}
	if got, want := strings.TrimSpace(stdout.String()), "mock reply: hello"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
}

// TestEventIntegrityCLIAdapter pins two CLI-host guarantees: a credential-free stdin turn reaches stdout, and a model without its key fails closed.
func TestEventIntegrityCLIAdapter(t *testing.T) {
	t.Run("formal_cli_turn", func(t *testing.T) {
		t.Setenv("TAGENT_MODEL", "")
		t.Setenv("TAGENT_BASE_URL", "")
		t.Setenv("TAGENT_API_KEY_ENV", "")
		t.Setenv("TAGENT_SESSION_ID", "")
		t.Setenv("OPENAI_API_KEY", "")

		var stdout, stderr bytes.Buffer
		code := run(nil, strings.NewReader("hello from stdin\n"), &stdout, &stderr)
		if code != 0 {
			t.Fatalf("run exit = %d, stderr = %s", code, stderr.String())
		}
		if got := stderr.String(); !strings.Contains(got, "> ") {
			t.Fatalf("stderr = %q, want the repl prompt of the stdin path", got)
		}
		lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
		if len(lines) != 1 {
			t.Fatalf("stdout = %q, want exactly one assistant turn line", stdout.String())
		}
		if got, want := strings.TrimSpace(lines[0]), "mock reply: hello from stdin"; got != want {
			t.Fatalf("stdout line = %q, want %q", got, want)
		}
	})

	t.Run("missing_model_key_fails_closed", func(t *testing.T) {
		const (
			modelName = "gpt-4.1-mini"
			keyEnv    = "TAGENT_EVENT_INTEGRITY_MISSING_KEY"
		)
		t.Setenv("TAGENT_MODEL", "")
		t.Setenv("TAGENT_BASE_URL", "")
		t.Setenv("OPENAI_API_KEY", "")
		t.Setenv(keyEnv, "")

		var stdout, stderr bytes.Buffer
		code := run(
			[]string{"-model", modelName, "-api-key-env", keyEnv},
			strings.NewReader("hello from stdin\n"),
			&stdout, &stderr,
		)
		if code != 1 {
			t.Fatalf("run exit = %d, want 1; stderr = %s", code, stderr.String())
		}
		want := fmt.Sprintf("model %q needs a key in $%s; use -model mock for the credential-free path", modelName, keyEnv)
		if got := stderr.String(); !strings.Contains(got, want) {
			t.Fatalf("stderr = %q, want the named missing-key error %q", got, want)
		}
		if got := stdout.String(); got != "" {
			t.Fatalf("stdout = %q, want no assistant body when the key is missing", got)
		}
		if strings.Contains(stdout.String(), "mock reply") {
			t.Fatalf("stdout = %q, want no mock fallback", stdout.String())
		}
	})
}

// TestCLIDurableLocalFilePersistsAcrossRuns verifies -data persists across two runs, releases the write lock on exit, and replays via WithStorage.
func TestCLIDurableLocalFilePersistsAcrossRuns(t *testing.T) {
	t.Setenv("TAGENT_MODEL", "")
	t.Setenv("TAGENT_BASE_URL", "")
	t.Setenv("TAGENT_API_KEY_ENV", "")
	t.Setenv("TAGENT_SESSION_ID", "")
	t.Setenv("OPENAI_API_KEY", "")

	dataDir := t.TempDir()
	const sessionID = "durable-session"

	var firstOut, firstErr bytes.Buffer
	if code := run(
		[]string{"-data", dataDir, "-session", sessionID, "-c", "first durable turn"},
		strings.NewReader(""), &firstOut, &firstErr,
	); code != 0 {
		t.Fatalf("first run exit = %d, stderr = %s", code, firstErr.String())
	}
	if got, want := strings.TrimSpace(firstOut.String()), "mock reply: first durable turn"; got != want {
		t.Fatalf("first stdout = %q, want %q", got, want)
	}

	var secondOut, secondErr bytes.Buffer
	if code := run(
		[]string{"-data", dataDir, "-session", sessionID, "-c", "second durable turn"},
		strings.NewReader(""), &secondOut, &secondErr,
	); code != 0 {
		t.Fatalf("second run exit = %d, stderr = %s", code, secondErr.String())
	}
	if got, want := strings.TrimSpace(secondOut.String()), "mock reply: second durable turn"; got != want {
		t.Fatalf("second stdout = %q, want %q", got, want)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	addr := event.Address{AgentID: "assistant", SessionID: sessionID}
	rt, _, err := assemble(
		ctx,
		cliConfig{modelName: mockModelName, agentID: "assistant", sessionID: sessionID},
		assembly.WithStorage(ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: dataDir}),
	)
	if err != nil {
		t.Fatalf("reopen via WithStorage failed: %v", err)
	}
	defer func() {
		if _, closeErr := rt.Close(context.Background(), agent.CloseRequest{
			Address:  addr,
			Deadline: time.Now().Add(5 * time.Second),
		}); closeErr != nil {
			t.Errorf("close reopened run failed: %v", closeErr)
		}
	}()

	facts := rt.SessionFacts(addr)
	var seenFirst, seenSecond bool
	for _, fact := range facts {
		if fact.Type != event.TypeAgentOutput {
			continue
		}
		switch strings.TrimSpace(fact.Message.Content) {
		case "mock reply: first durable turn":
			seenFirst = true
		case "mock reply: second durable turn":
			seenSecond = true
		}
	}
	if !seenFirst || !seenSecond {
		t.Fatalf("persisted facts missing replies: seenFirst=%v seenSecond=%v total=%d", seenFirst, seenSecond, len(facts))
	}
}

// TestCLIWithFactStoreAndQuerySnapshot verifies assembly.WithFactStore injection and Run.Query snapshot readings.
func TestCLIWithFactStoreAndQuerySnapshot(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	memStore := ledger.NewMemoryFactStore()
	defer func() {
		if err := memStore.Close(); err != nil {
			t.Errorf("close host-owned memory store: %v", err)
		}
	}()

	addr := event.Address{AgentID: "assistant", SessionID: "open-port-session"}
	rt, closeStore, err := assemble(
		ctx,
		cliConfig{modelName: mockModelName, agentID: "assistant", sessionID: string(addr.SessionID)},
		assembly.WithFactStore(memStore),
	)
	if err != nil {
		t.Fatalf("assemble with WithFactStore failed: %v", err)
	}
	if closeStore != nil {
		t.Fatalf("expected nil owned store closer when dataDir is empty")
	}

	turn, err := rt.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "cli-open-port-inv",
		Address:      addr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "inspect snapshot"}},
	})
	if err != nil {
		t.Fatalf("Invoke failed: %v", err)
	}
	if turn.Terminal != model.KindCompleted {
		t.Fatalf("turn terminal = %v, want completed", turn.Terminal)
	}

	records, err := memStore.Scan(ctx, durable.ScanQuery{Scope: durable.Session(addr)})
	if err != nil {
		t.Fatalf("Scan injected FactStore failed: %v", err)
	}
	if len(records) == 0 {
		t.Fatalf("expected committed fact records in injected FactStore")
	}

	snap, err := rt.Query(ctx, query.ListFilter{
		Scope: query.AuthorizationScope{
			Agents:   []event.AgentID{addr.AgentID},
			Sessions: []event.Address{addr},
		},
	})
	if err != nil {
		t.Fatalf("Run.Query failed: %v", err)
	}
	if snap.Revision == 0 {
		t.Fatalf("snapshot Revision = 0, want positive revision")
	}
	var sawAgent, sawSession bool
	for _, detail := range snap.Details {
		switch detail.Ref.Kind {
		case query.ObjectAgent:
			if detail.Ref.Address.AgentID == addr.AgentID && detail.State.Agent.Configured && detail.State.Agent.Resident {
				sawAgent = true
			}
		case query.ObjectSession:
			if detail.Ref.Address == addr && !detail.State.Session.Held {
				sawSession = true
			}
		}
	}
	if !sawAgent || !sawSession {
		t.Fatalf("snapshot Details = %+v, want configured resident agent and tracked session", snap.Details)
	}

	emptySnap, err := rt.Query(ctx, query.ListFilter{})
	if err != nil {
		t.Fatalf("Run.Query with empty scope failed: %v", err)
	}
	if len(emptySnap.Details) != 0 {
		t.Fatalf("empty scope Details = %+v, want empty view", emptySnap.Details)
	}

	report, err := rt.Close(ctx, agent.CloseRequest{
		Address:  addr,
		Deadline: time.Now().Add(5 * time.Second),
	})
	if err != nil {
		t.Fatalf("Run.Close failed: %v", err)
	}
	if !report.Drained {
		t.Fatalf("Run.Close drained = false, unsettled = %+v", report.Unsettled)
	}
	if _, err := memStore.ListScopes(ctx); err != nil {
		t.Fatalf("host-owned FactStore should remain open after Run.Close: %v", err)
	}
}
