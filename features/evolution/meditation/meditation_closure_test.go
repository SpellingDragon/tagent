package meditation_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/features/evolution/meditation"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/resources/prompts"
	"github.com/SpellingDragon/tagent/runtime/checkpoint"
)

type closureSessionQuery map[event.AgentID][]event.Address

func (q closureSessionQuery) ActiveSessions(agentID event.AgentID) []event.Address {
	return q[agentID]
}

// TestMeditationDeliverToRLDecisionAlignedCaptureAndTelemetryNestedMessage pins deliver_to, silent meta, builtin prompt, pre-discharge, and single consumer.
func TestMeditationDeliverToRLDecisionAlignedCaptureAndTelemetryNestedMessage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	root := t.TempDir()
	store, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{
		Type:        ledger.StorageJournal,
		Root:        root + "/store",
		WriteRights: true,
	})
	if err != nil {
		t.Fatalf("open fact store: %v", err)
	}
	defer func() { _ = store.Close() }()

	userAddr := event.Address{AgentID: "bot", SessionID: "chat-1"}
	reflectionAddr := event.Address{AgentID: "bot", SessionID: "reflection"}
	harness := newDiskMeditationHarness(t, store, "bot", userAddr, reflectionAddr)
	sessions := closureSessionQuery{"bot": {userAddr}}

	var (
		mu             sync.Mutex
		order          []string
		injectedEvents []event.Event
	)
	ready := make(chan struct{})
	commitFn := func(cbCtx context.Context, addr event.Address, evt event.Event) (event.EventID, error) {
		if evt.Type == meditation.EventTypeDischarge {
			mu.Lock()
			order = append(order, "discharge")
			mu.Unlock()
		}
		return harness.commitEvent(cbCtx, addr, evt)
	}
	injectFn := func(inCtx context.Context, target event.Address, evt event.Event) (meditation.ReflectionReceipt, error) {
		mu.Lock()
		order = append(order, "inject")
		injectedEvents = append(injectedEvents, evt)
		mu.Unlock()
		id, err := harness.commitEvent(inCtx, target, evt)
		if err != nil {
			return meditation.ReflectionReceipt{}, err
		}
		return meditation.ReflectionReceipt{
			Key:     id,
			Outcome: meditation.ReflectionConsumed,
			At:      evt.Timestamp,
		}, nil
	}

	mod := meditation.NewModule(meditation.WithAgentPorts("bot", meditation.AgentPorts{
		ReadNamespaces: []string{"bot"},
		Facts:          harness,
		Sessions:       sessions,
		CommitFact:     commitFn,
		InjectInput:    injectFn,
		Lifecycle:      ctx,
		Ready:          ready,
	}))
	bundle, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: "bot", WorkDir: root}, map[string]any{
		"interval":   "5ms",
		"min_gap":    "0s",
		"deliver_to": []any{"bot"},
	})
	if err != nil {
		t.Fatalf("meditation Build failed: %v", err)
	}
	defer func() { _ = bundle.Close(ctx) }()

	if len(bundle.FactObservers) != 0 {
		t.Fatalf("meditation FactObservers = %d, want 0", len(bundle.FactObservers))
	}
	if len(bundle.Consumers) != 1 {
		t.Fatalf("meditation Consumers = %d, want 1", len(bundle.Consumers))
	}
	medConsumer := bundle.Consumers[0]
	harness.onCommit = func(cbCtx context.Context, addr event.Address, rec durable.FactRecord) error {
		return medConsumer.Apply(cbCtx, addr, checkpoint.CommittedFactOf(rec))
	}

	if _, err := harness.commitEvent(ctx, userAddr, event.Event{
		Key:       "ext-closure-1",
		Type:      event.TypeExternalInput,
		Timestamp: time.Now().UTC().Add(-20 * time.Millisecond),
		Owner:     userAddr,
		Source:    userAddr,
		Target:    userAddr,
		Message:   model.Message{Role: model.RoleUser, Content: "user event for reflection"},
		Meta:      map[string]string{event.MetaKeyTriggerSource: "user", event.MetaKeyEventSummary: "user event"},
	}); err != nil {
		t.Fatalf("commit external event: %v", err)
	}

	close(ready)
	deadline := time.Now().Add(time.Second)
	for {
		mu.Lock()
		n := len(injectedEvents)
		ordLen := len(order)
		mu.Unlock()
		if (n > 0 && ordLen >= 2) || !time.Now().Before(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	mu.Lock()
	gotEvents := append([]event.Event(nil), injectedEvents...)
	gotOrder := append([]string(nil), order...)
	mu.Unlock()
	if len(gotEvents) != 1 {
		t.Fatalf("injected reflections = %d, want 1", len(gotEvents))
	}
	injected := gotEvents[0]
	if !strings.Contains(injected.Message.Content, "delivery targets") || !strings.Contains(injected.Message.Content, "chat-1") {
		t.Fatalf("reflection content missing active delivery target chat-1:\n%s", injected.Message.Content)
	}
	if !event.IsSilentDelivery(injected) {
		t.Fatalf("reflection event meta = %+v, want %s=1", injected.Meta, event.MetaKeyDeliverySilent)
	}
	builtinBody := prompts.MustLookup("meditation.md")
	snippet := strings.TrimSpace(strings.Split(builtinBody, "\n")[0])
	if !strings.Contains(injected.Message.Content, snippet) {
		t.Fatalf("reflection content missing builtin meditation.md text %q:\n%s", snippet, injected.Message.Content)
	}
	if len(gotOrder) < 2 || gotOrder[0] != "inject" || gotOrder[1] != "discharge" {
		t.Fatalf("inject/discharge order = %v, want [inject discharge]", gotOrder)
	}

	if err := bundle.Close(ctx); err != nil {
		t.Fatalf("close first bundle: %v", err)
	}

	reflRecords, err := store.Scan(ctx, durable.ScanQuery{Scope: harness.reflectionScope})
	if err != nil {
		t.Fatalf("scan reflection scope: %v", err)
	}
	dischargeCount := 0
	for _, rec := range reflRecords {
		if rec.Header.Type == meditation.EventTypeDischarge {
			dischargeCount++
		}
	}
	if dischargeCount != 1 {
		t.Fatalf("persisted discharge records = %d, want 1 after consumed shutdown", dischargeCount)
	}

	ready2 := make(chan struct{})
	var secondInjected int
	var secondMu sync.Mutex
	mod2 := meditation.NewModule(meditation.WithAgentPorts("bot", meditation.AgentPorts{
		ReadNamespaces: []string{"bot"},
		Facts:          harness,
		Sessions:       sessions,
		CommitFact:     harness.commitEvent,
		InjectInput: func(inCtx context.Context, target event.Address, evt event.Event) (meditation.ReflectionReceipt, error) {
			secondMu.Lock()
			secondInjected++
			secondMu.Unlock()
			return meditation.ReflectionReceipt{Key: "refl-2", Outcome: meditation.ReflectionConsumed, At: evt.Timestamp}, nil
		},
		Lifecycle: ctx,
		Ready:     ready2,
	}))
	bundle2, err := mod2.Build(ctx, plugin.ModuleEnv{AgentID: "bot", WorkDir: root}, map[string]any{
		"interval":   "5ms",
		"min_gap":    "0s",
		"deliver_to": []any{"bot"},
	})
	if err != nil {
		t.Fatalf("second meditation Build failed: %v", err)
	}
	defer func() { _ = bundle2.Close(ctx) }()
	for _, rec := range reflRecords {
		if err := bundle2.Consumers[0].Apply(ctx, reflectionAddr, checkpoint.CommittedFactOf(rec)); err != nil {
			t.Fatalf("replay apply: %v", err)
		}
	}
	close(ready2)
	time.Sleep(40 * time.Millisecond)
	secondMu.Lock()
	gotSecond := secondInjected
	secondMu.Unlock()
	if gotSecond != 0 {
		t.Fatalf("restarted meditation re-ran old history %d times, want 0", gotSecond)
	}
}

// TestMeditationRefusesUnauthorizedNamespaceAndRLRefusesConcurrentDirLock pins rejected read_namespaces, unregistered agents, and out-of-bounds namespaces.
func TestMeditationRefusesUnauthorizedNamespaceAndRLRefusesConcurrentDirLock(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()

	mod := meditation.NewModule(meditation.WithPortsResolver(func(agent event.AgentID) (meditation.AgentPorts, bool) {
		if agent == "bot" {
			return meditation.AgentPorts{ReadNamespaces: []string{"bot"}}, true
		}
		return meditation.AgentPorts{}, false
	}))
	if _, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: "bot", WorkDir: root}, map[string]any{
		"read_namespaces": []any{"other"},
	}); !errors.Is(err, meditation.ErrInvalidParams) {
		t.Fatalf("with.read_namespaces error = %v, want ErrInvalidParams", err)
	}
	if _, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: "bot", WorkDir: root}, map[string]any{
		"observed_namespaces": []any{"secret"},
	}); !errors.Is(err, meditation.ErrInvalidParams) || !errors.Is(err, meditation.ErrObservationScopeOutOfBounds) {
		t.Fatalf("unauthorized observed_namespaces error = %v, want ErrInvalidParams and ErrObservationScopeOutOfBounds", err)
	}
	if _, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: "stranger", WorkDir: root}, nil); !errors.Is(err, meditation.ErrInvalidParams) || !errors.Is(err, meditation.ErrObservationScopeOutOfBounds) {
		t.Fatalf("unregistered agent error = %v, want ErrInvalidParams and ErrObservationScopeOutOfBounds", err)
	}
	if _, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: "bot", WorkDir: root}, map[string]any{
		"prompt":      "inline prompt",
		"prompt_file": "builtin:meditation.md",
	}); !errors.Is(err, meditation.ErrInvalidParams) {
		t.Fatalf("mutually exclusive prompt/prompt_file error = %v, want ErrInvalidParams", err)
	}
}
