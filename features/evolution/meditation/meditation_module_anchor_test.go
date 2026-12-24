package meditation_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/features/evolution/governance"
	"github.com/SpellingDragon/tagent/features/evolution/meditation"
	"github.com/SpellingDragon/tagent/features/telemetry"
	"github.com/SpellingDragon/tagent/runtime/checkpoint"
)

type anchorMemoryFactStore struct {
	mu          sync.Mutex
	closed      bool
	records     map[durable.Scope][]durable.FactRecord
	nextSeq     map[durable.Scope]int64
	checkpoints map[durable.Scope]durable.CheckpointSnapshot
}

func newAnchorMemoryFactStore() *anchorMemoryFactStore {
	return &anchorMemoryFactStore{
		records:     map[durable.Scope][]durable.FactRecord{},
		nextSeq:     map[durable.Scope]int64{},
		checkpoints: map[durable.Scope]durable.CheckpointSnapshot{},
	}
}

func (s *anchorMemoryFactStore) AppendCommitted(_ context.Context, scope durable.Scope, records ...durable.FactRecord) ([]durable.CommittedFact, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, durable.ErrClosed
	}
	out := make([]durable.CommittedFact, 0, len(records))
	for _, rec := range records {
		existing := false
		for _, prev := range s.records[scope] {
			if prev.Header.ID == rec.Header.ID {
				out = append(out, durable.CommittedFact{Header: prev.Header, Fresh: false})
				existing = true
				break
			}
		}
		if existing {
			continue
		}
		s.nextSeq[scope]++
		rec.Header.Seq = s.nextSeq[scope]
		s.records[scope] = append(s.records[scope], rec)
		out = append(out, durable.CommittedFact{Header: rec.Header, Fresh: true})
	}
	return out, nil
}

func (s *anchorMemoryFactStore) Get(_ context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return durable.FactRecord{}, false, durable.ErrClosed
	}
	for _, rec := range s.records[scope] {
		if rec.Header.ID == id {
			return rec, true, nil
		}
	}
	return durable.FactRecord{}, false, nil
}

func (s *anchorMemoryFactStore) Scan(_ context.Context, query durable.ScanQuery) ([]durable.FactRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, durable.ErrClosed
	}
	var out []durable.FactRecord
	for _, rec := range s.records[query.Scope] {
		if !query.Since.IsZero() && rec.Header.Timestamp.Before(query.Since) {
			continue
		}
		if !query.Until.IsZero() && rec.Header.Timestamp.After(query.Until) {
			continue
		}
		out = append(out, rec)
	}
	if query.Limit > 0 && len(out) > query.Limit {
		out = out[:query.Limit]
	}
	return out, nil
}

func (s *anchorMemoryFactStore) ListScopes(_ context.Context) ([]durable.Scope, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, durable.ErrClosed
	}
	out := make([]durable.Scope, 0, len(s.records))
	for scope := range s.records {
		out = append(out, scope)
	}
	return out, nil
}

func (s *anchorMemoryFactStore) SaveCheckpoint(_ context.Context, scope durable.Scope, cutSeq int64, payload []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return durable.ErrClosed
	}
	s.checkpoints[scope] = durable.CheckpointSnapshot{
		CutSeq:  cutSeq,
		Payload: append([]byte(nil), payload...),
	}
	return nil
}

func (s *anchorMemoryFactStore) LoadCheckpoint(_ context.Context, scope durable.Scope) (durable.CheckpointSnapshot, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return durable.CheckpointSnapshot{}, false, durable.ErrClosed
	}
	snap, ok := s.checkpoints[scope]
	return snap, ok, nil
}

func (s *anchorMemoryFactStore) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

func (s *anchorMemoryFactStore) reopen() durable.FactStore {
	s.mu.Lock()
	defer s.mu.Unlock()
	clone := &anchorMemoryFactStore{
		records:     make(map[durable.Scope][]durable.FactRecord, len(s.records)),
		nextSeq:     make(map[durable.Scope]int64, len(s.nextSeq)),
		checkpoints: make(map[durable.Scope]durable.CheckpointSnapshot, len(s.checkpoints)),
	}
	for k, v := range s.records {
		clone.records[k] = append([]durable.FactRecord(nil), v...)
	}
	for k, v := range s.nextSeq {
		clone.nextSeq[k] = v
	}
	for k, v := range s.checkpoints {
		clone.checkpoints[k] = durable.CheckpointSnapshot{
			CutSeq:  v.CutSeq,
			Payload: append([]byte(nil), v.Payload...),
		}
	}
	return durable.GuardFactStore(clone)
}

type anchorTelemetrySink struct {
	mu       sync.Mutex
	observed []plugin.FactObservation
}

func (s *anchorTelemetrySink) Observe(_ context.Context, fact plugin.FactObservation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.observed = append(s.observed, fact)
	return nil
}

func (s *anchorTelemetrySink) snapshot() []plugin.FactObservation {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]plugin.FactObservation(nil), s.observed...)
}

type anchorObservedFacts struct {
	mu    sync.Mutex
	agent event.AgentID
	held  []event.Event
}

func newAnchorObservedFacts(agent string) *anchorObservedFacts {
	return &anchorObservedFacts{agent: event.AgentID(agent)}
}

func (f *anchorObservedFacts) add(evt event.Event) {
	f.mu.Lock()
	f.held = append(f.held, evt)
	f.mu.Unlock()
}

func (f *anchorObservedFacts) ListSessions(_ context.Context, agentID event.AgentID) ([]event.Address, error) {
	if agentID != f.agent {
		return nil, plugin.ErrScopeUnauthorized
	}
	return []event.Address{{AgentID: f.agent, SessionID: "chat-1"}}, nil
}

func (f *anchorObservedFacts) Get(_ context.Context, session event.Address, id event.EventID) (plugin.CommittedFact, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if session.AgentID != f.agent {
		return plugin.CommittedFact{}, false, plugin.ErrScopeUnauthorized
	}
	for i, fact := range f.held {
		if fact.Key == id {
			body, err := json.Marshal(fact)
			if err != nil {
				return plugin.CommittedFact{}, false, err
			}
			return plugin.CommittedFact{
				ID:        fact.Key,
				Seq:       int64(i + 1),
				Timestamp: fact.Timestamp,
				Type:      fact.Type,
				BodyLen:   int64(len(body)),
				Summary:   fact.Meta[event.MetaKeyEventSummary],
				Meta:      fact.Meta,
				Body:      body,
			}, true, nil
		}
	}
	return plugin.CommittedFact{}, false, errors.New("anchor: no committed fact behind reference")
}

func (f *anchorObservedFacts) Scan(_ context.Context, session event.Address, filter plugin.FactFilter) ([]plugin.CommittedFact, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if session.AgentID != f.agent {
		return nil, plugin.ErrScopeUnauthorized
	}
	out := make([]plugin.CommittedFact, 0, len(f.held))
	for i := len(f.held) - 1; i >= 0; i-- {
		fact := f.held[i]
		if !filter.Since.IsZero() && fact.Timestamp.Before(filter.Since) {
			continue
		}
		body, err := json.Marshal(fact)
		if err != nil {
			return nil, err
		}
		out = append(out, plugin.CommittedFact{
			ID:        fact.Key,
			Seq:       int64(i + 1),
			Timestamp: fact.Timestamp,
			Type:      fact.Type,
			BodyLen:   int64(len(body)),
			Summary:   fact.Meta[event.MetaKeyEventSummary],
			Meta:      fact.Meta,
			Body:      body,
		})
		if filter.Limit > 0 && len(out) >= filter.Limit {
			break
		}
	}
	return out, nil
}

type anchorReflectionWaker struct {
	mu     sync.Mutex
	wakes  []plugin.WakeInput
	onWake func(ctx context.Context, req plugin.WakeInput) error
}

func (w *anchorReflectionWaker) WaitReady(context.Context) error { return nil }

func (w *anchorReflectionWaker) Wake(ctx context.Context, req plugin.WakeInput) error {
	w.mu.Lock()
	w.wakes = append(w.wakes, req)
	fn := w.onWake
	w.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return nil
}

func (w *anchorReflectionWaker) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.wakes)
}

func findMeditationConsumer(consumers []plugin.StatefulConsumer) *meditation.Consumer {
	for _, consumer := range consumers {
		if typed, ok := consumer.(*meditation.Consumer); ok {
			return typed
		}
	}
	return nil
}

// TestGovernanceTelemetryAndMeditationMountViaModuleWithoutAnchorsFile mounts governance, telemetry and meditation modules through one parameterized registry.
func TestGovernanceTelemetryAndMeditationMountViaModuleWithoutAnchorsFile(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	promptDir := filepath.Join(root, "prompts")
	if err := os.MkdirAll(promptDir, 0o755); err != nil {
		t.Fatalf("create prompt dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(promptDir, "med.md"), []byte("reflect carefully\n"), 0o644); err != nil {
		t.Fatalf("write prompt file: %v", err)
	}

	sink := &anchorTelemetrySink{}
	closed := 0
	registry := plugin.NewRegistry()
	if err := registry.Register(governance.NewModule()); err != nil {
		t.Fatalf("register governance: %v", err)
	}
	if err := registry.Register(telemetry.NewModule(
		telemetry.WithSink(sink),
		telemetry.WithCloser(func(context.Context) error { closed++; return nil }),
	)); err != nil {
		t.Fatalf("register telemetry: %v", err)
	}
	if err := registry.Register(meditation.NewModule()); err != nil {
		t.Fatalf("register meditation: %v", err)
	}

	env := plugin.ModuleEnv{AgentID: "worker", WorkDir: root, PromptDir: promptDir}
	mounts := []plugin.MountSpec{
		{Name: "governance", With: map[string]any{
			"risk_rules": []any{map[string]any{"tool": "skill_load", "level": "critical"}},
		}},
		{Name: "telemetry", With: map[string]any{"otel_enabled": false}},
		{Name: "meditation", With: map[string]any{
			"interval":    "10m",
			"min_gap":     "30m",
			"prompt_file": "med.md",
			"deliver_to":  []any{"user"},
		}},
	}
	flow, err := registry.BuildAll(ctx, env, mounts)
	if err != nil {
		t.Fatalf("BuildAll feature modules = %v, want nil", err)
	}
	if !slices.Contains(flow.BackgroundSessions, event.SessionID(meditation.DefaultSession)) {
		t.Fatalf("flow.BackgroundSessions = %v, want %q", flow.BackgroundSessions, meditation.DefaultSession)
	}

	addr := event.Address{AgentID: "worker", SessionID: "sess-1"}
	_, blocked, err := flow.Call(ctx, plugin.CallPayload{
		Address: addr, AgentID: "worker", CallID: "call-skill", ToolName: "skill_load",
	})
	if err != nil {
		t.Fatalf("governance CallHook on skill_load = %v", err)
	}
	if blocked.IsAllow() || (blocked.Kind != plugin.VerdictDeny && blocked.Kind != plugin.VerdictHold) {
		t.Fatalf("governance CallHook on skill_load = %+v, want a blocking deny or hold", blocked)
	}
	passed, verdict, err := flow.Call(ctx, plugin.CallPayload{
		Address: addr, AgentID: "worker", CallID: "call-read", ToolName: "read_file",
	})
	if err != nil || !verdict.IsAllow() || passed.ToolName != "read_file" {
		t.Fatalf("governance CallHook on read_file = (%+v, %+v, %v), want allow", passed, verdict, err)
	}
	govBundle, err := registry.Build(ctx, env, mounts[0])
	if err != nil {
		t.Fatalf("build governance bundle for short-circuit probe: %v", err)
	}
	trackerCalls := 0
	shortFlow, err := plugin.NewFlow(
		plugin.Bundle{Name: "governance-first", CallHooks: govBundle.CallHooks},
		plugin.Bundle{Name: "after-probe", CallHooks: []plugin.CallHook{func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
			trackerCalls++
			return in, plugin.Allow(), nil
		}}},
	)
	if err != nil {
		t.Fatalf("NewFlow short-circuit probe = %v", err)
	}
	if _, probeVerdict, err := shortFlow.Call(ctx, plugin.CallPayload{Address: addr, ToolName: "skill_load", CallID: "probe-1"}); err != nil || probeVerdict.IsAllow() {
		t.Fatalf("short-circuit probe blocked verdict = (%+v, %v)", probeVerdict, err)
	}
	if trackerCalls != 0 {
		t.Fatalf("chain after governance ran %d times on blocked skill_load, want 0", trackerCalls)
	}
	if _, probeVerdict, err := shortFlow.Call(ctx, plugin.CallPayload{Address: addr, ToolName: "read_file", CallID: "probe-2"}); err != nil || !probeVerdict.IsAllow() {
		t.Fatalf("short-circuit probe allow verdict = (%+v, %v)", probeVerdict, err)
	}
	if trackerCalls != 1 {
		t.Fatalf("chain after governance ran %d times on allowed tool, want 1", trackerCalls)
	}

	observation := plugin.FactObservation{
		Scope: addr,
		Record: plugin.CommittedFact{
			ID:        "fact-observed",
			Seq:       1,
			Timestamp: time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC),
			Type:      event.TypeAgentOutput,
			Summary:   "turn finished",
		},
		AgentID:   "worker",
		SessionID: "sess-1",
	}
	if err := flow.Observe(ctx, observation); err != nil {
		t.Fatalf("telemetry FactObserver Observe = %v", err)
	}
	if got := sink.snapshot(); len(got) != 1 || got[0].Record.ID != "fact-observed" {
		t.Fatalf("telemetry observed facts = %+v, want the committed observation", got)
	}

	medConsumer := findMeditationConsumer(flow.Consumers)
	if medConsumer == nil {
		t.Fatal("meditation module bundle carries no *meditation.Consumer")
	}

	rawStore := newAnchorMemoryFactStore()
	store := durable.GuardFactStore(rawStore)
	coordinator, err := checkpoint.NewConsumer(store, flow.Consumers)
	if err != nil {
		t.Fatalf("checkpoint.NewConsumer: %v", err)
	}
	scope, err := checkpoint.ScopeOfAddress(addr)
	if err != nil {
		t.Fatalf("ScopeOfAddress = %v", err)
	}

	reflectionAddr := event.Address{AgentID: "worker", SessionID: meditation.DefaultSession}
	reflectionScope, err := checkpoint.ScopeOfAddress(reflectionAddr)
	if err != nil {
		t.Fatalf("ScopeOfAddress(reflection) = %v", err)
	}

	tickNow := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	factATime := tickNow.Add(-5 * time.Minute)
	bodyA := []byte(`{"role":"user","content":"please reflect"}`)
	recA := durable.FactRecord{
		Header: durable.FactHeader{
			ID:        "med-fact-a",
			Scope:     scope,
			Timestamp: factATime,
			Type:      event.TypeExternalInput,
			BodyLen:   int64(len(bodyA)),
			Meta:      map[string]string{event.MetaKeyTriggerSource: "user", event.MetaKeyEventSummary: "please reflect"},
		},
		Body: bodyA,
	}
	if _, err := store.AppendCommitted(ctx, scope, recA); err != nil {
		t.Fatalf("append fact A: %v", err)
	}
	storedA, found, err := store.Get(ctx, scope, "med-fact-a")
	if err != nil || !found {
		t.Fatalf("read fact A = (%+v, %v, %v)", storedA, found, err)
	}
	if err := coordinator.ApplyFact(ctx, scope, checkpoint.CommittedFactOf(storedA)); err != nil {
		t.Fatalf("apply fact A: %v", err)
	}
	businessCharged, err := medConsumer.State(addr)
	if err != nil {
		t.Fatalf("read business meditation state after fact A: %v", err)
	}
	if businessCharged.Energy.Charges != 1 || !businessCharged.Watermark.IsZero() {
		t.Fatalf("business meditation state after fact A = %+v, want charge 1 and zero watermark", businessCharged)
	}
	reflBeforeFire, err := medConsumer.State(reflectionAddr)
	if err != nil {
		t.Fatalf("read reflection state after business fact A: %v", err)
	}
	if reflBeforeFire.Energy.Charges != 0 || !reflBeforeFire.Watermark.IsZero() {
		t.Fatalf("reflection state polluted by business scope = %+v, want isolated empty state", reflBeforeFire)
	}

	facts := newAnchorObservedFacts("worker")
	facts.add(event.Event{
		Key:       storedA.Header.ID,
		Type:      storedA.Header.Type,
		Timestamp: storedA.Header.Timestamp,
		Meta:      storedA.Header.Meta,
	})
	waker := &anchorReflectionWaker{
		onWake: func(wCtx context.Context, req plugin.WakeInput) error {
			outMeta := map[string]string{
				event.MetaKeyTriggerSource: meditation.LineageReflection,
				"terminal":                 "completed",
			}
			if wm := req.Meta[meditation.MetaKeyWatermark]; wm != "" {
				outMeta[meditation.MetaKeyWatermark] = wm
			}
			if rule := req.Meta[meditation.MetaKeyActivationRule]; rule != "" {
				outMeta[meditation.MetaKeyActivationRule] = rule
			}
			outBody, err := json.Marshal(event.Event{
				Key:       "med-reflection-out-1",
				Type:      event.TypeAgentOutput,
				Timestamp: tickNow,
				Meta:      outMeta,
				Message:   model.Message{Role: model.RoleAssistant, Content: "reflection complete"},
				Owner:     reflectionAddr,
				Source:    reflectionAddr,
				Target:    reflectionAddr,
			})
			if err != nil {
				return err
			}
			outRec := durable.FactRecord{
				Header: durable.FactHeader{
					ID:        "med-reflection-out-1",
					Scope:     reflectionScope,
					Timestamp: tickNow,
					Type:      event.TypeAgentOutput,
					BodyLen:   int64(len(outBody)),
					Meta:      outMeta,
				},
				Body: outBody,
			}
			if _, err := store.AppendCommitted(wCtx, reflectionScope, outRec); err != nil {
				return err
			}
			storedOut, ok, err := store.Get(wCtx, reflectionScope, outRec.Header.ID)
			if err != nil || !ok {
				return errors.New("stored reflection output missing")
			}
			return coordinator.ApplyFact(wCtx, reflectionScope, checkpoint.CommittedFactOf(storedOut))
		},
	}
	reflection, err := meditation.NewWakerReflection(meditation.ReflectionConfig{
		Loop:    meditation.ReflectionLoop{Agent: "worker", Session: meditation.DefaultSession},
		Face:    meditation.ReflectionFace{ObservedNamespaces: []string{"worker"}, ReadNamespaces: []string{"worker"}},
		Cadence: meditation.ReflectionCadence{Interval: 10 * time.Minute, MinGap: 0},
		Prompt:  "reflect carefully",
	}, medConsumer, facts, waker)
	if err != nil {
		t.Fatalf("NewWakerReflection = %v", err)
	}
	outcome := reflection.Tick(ctx, tickNow)
	if outcome.Decision.Disposition != meditation.TickFired || outcome.Injection == nil {
		t.Fatalf("reflection tick = %+v, want a fired activation", outcome.Decision)
	}
	if waker.count() != 1 {
		t.Fatalf("reflection issued %d wakes, want 1", waker.count())
	}
	afterFire, err := medConsumer.State(reflectionAddr)
	if err != nil {
		t.Fatalf("read meditation state after fire: %v", err)
	}
	if afterFire.Energy.Charges != 0 || !afterFire.Watermark.Equal(factATime) {
		t.Fatalf("meditation state after fire = %+v, want reset charge 0 and watermark %s", afterFire, factATime)
	}

	bodyB := []byte(`{"role":"assistant","content":"task complete"}`)
	recB := durable.FactRecord{
		Header: durable.FactHeader{
			ID:        "med-fact-b",
			Scope:     scope,
			Timestamp: tickNow.Add(time.Minute),
			Type:      event.TypeExternalInput,
			BodyLen:   int64(len(bodyB)),
			Meta:      map[string]string{event.MetaKeyTriggerSource: "task", event.MetaKeyEventSummary: "task complete"},
		},
		Body: bodyB,
	}
	if _, err := store.AppendCommitted(ctx, scope, recB); err != nil {
		t.Fatalf("append fact B: %v", err)
	}
	storedB, found, err := store.Get(ctx, scope, "med-fact-b")
	if err != nil || !found {
		t.Fatalf("read fact B = (%+v, %v, %v)", storedB, found, err)
	}
	if err := coordinator.ApplyFact(ctx, scope, checkpoint.CommittedFactOf(storedB)); err != nil {
		t.Fatalf("apply fact B: %v", err)
	}
	before, err := medConsumer.State(reflectionAddr)
	if err != nil {
		t.Fatalf("read meditation state before checkpoint: %v", err)
	}
	if before.Energy.Charges != 0 || !before.Watermark.Equal(factATime) {
		t.Fatalf("reflection state before checkpoint = %+v, want isolated charge 0 and watermark %s", before, factATime)
	}
	beforeBusiness, err := medConsumer.State(addr)
	if err != nil {
		t.Fatalf("read business state before checkpoint: %v", err)
	}
	if beforeBusiness.Energy.Charges != 2 || !beforeBusiness.Watermark.IsZero() {
		t.Fatalf("business state before checkpoint = %+v, want charge 2 and zero watermark", beforeBusiness)
	}
	beforeSnapshot, err := medConsumer.Snapshot(ctx, reflectionAddr)
	if err != nil {
		t.Fatalf("Snapshot before checkpoint: %v", err)
	}
	if len(bytes.TrimSpace(beforeSnapshot)) == 0 || !json.Valid(beforeSnapshot) || bytes.Equal(bytes.TrimSpace(beforeSnapshot), []byte("null")) {
		t.Fatalf("Snapshot before checkpoint = %q, want explicit JSON", beforeSnapshot)
	}
	checkpointSnap, err := coordinator.CheckpointScope(ctx, reflectionScope)
	if err != nil {
		t.Fatalf("CheckpointScope(reflection) = %v", err)
	}
	if checkpointSnap.CutSeq <= 0 || len(bytes.TrimSpace(checkpointSnap.Payload)) == 0 {
		t.Fatalf("checkpoint snapshot = %+v, want CutSeq>0 and non-empty payload", checkpointSnap)
	}
	if _, err := coordinator.CheckpointScope(ctx, scope); err != nil {
		t.Fatalf("CheckpointScope(business) = %v", err)
	}
	var governanceConsumer plugin.StatefulConsumer
	for _, consumer := range flow.Consumers {
		if consumer.Name() == governance.ModuleName {
			governanceConsumer = consumer
		}
	}
	if governanceConsumer == nil {
		t.Fatal("governance module bundle carries no governance consumer")
	}
	governanceSnapshot, err := governanceConsumer.Snapshot(ctx, addr)
	if err != nil || !json.Valid(governanceSnapshot) || bytes.Equal(bytes.TrimSpace(governanceSnapshot), []byte("null")) {
		t.Fatalf("governance consumer snapshot = (%q, %v), want explicit JSON", governanceSnapshot, err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	reopened := rawStore.reopen()
	t.Cleanup(func() { _ = reopened.Close() })
	flow2, err := registry.BuildAll(ctx, env, mounts)
	if err != nil {
		t.Fatalf("second BuildAll feature modules = %v", err)
	}
	coordinator2, err := checkpoint.NewConsumer(reopened, flow2.Consumers)
	if err != nil {
		t.Fatalf("second checkpoint.NewConsumer: %v", err)
	}
	if err := coordinator2.RestoreAll(ctx); err != nil {
		t.Fatalf("RestoreAll = %v", err)
	}
	medConsumer2 := findMeditationConsumer(flow2.Consumers)
	if medConsumer2 == nil {
		t.Fatal("restarted meditation bundle carries no *meditation.Consumer")
	}
	restored, err := medConsumer2.State(reflectionAddr)
	if err != nil {
		t.Fatalf("read restored meditation state: %v", err)
	}
	if !restored.Watermark.Equal(before.Watermark) {
		t.Fatalf("restored watermark = %s, want %s", restored.Watermark, before.Watermark)
	}
	if restored.Energy.Charges != before.Energy.Charges ||
		!restored.Energy.WindowStart.Equal(before.Energy.WindowStart) ||
		!restored.Energy.LastChargeAt.Equal(before.Energy.LastChargeAt) ||
		restored.Energy.LastSource != before.Energy.LastSource ||
		restored.Energy.LastLineage != before.Energy.LastLineage ||
		restored.Energy.LastRule != before.Energy.LastRule ||
		!restored.Energy.LastActiveAt.Equal(before.Energy.LastActiveAt) ||
		restored.Energy.LastRequest != before.Energy.LastRequest ||
		!slices.Equal(restored.Energy.Charged, before.Energy.Charged) {
		t.Fatalf("restored energy = %+v, want %+v", restored.Energy, before.Energy)
	}

	if err := flow2.Close(ctx); err != nil {
		t.Fatalf("close restarted flow: %v", err)
	}
	if err := flow.Close(ctx); err != nil {
		t.Fatalf("close flow: %v", err)
	}
	if err := flow.Close(ctx); err != nil {
		t.Fatalf("second close flow: %v", err)
	}
	if closed != 2 {
		t.Fatalf("telemetry Close ran %d times, want one per built bundle (2)", closed)
	}

	walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && entry.Name() == "reflection-anchors" {
			t.Errorf("legacy sidecar directory reflection-anchors created at %s", path)
		}
		if !entry.IsDir() && entry.Name() == "anchors.json" {
			t.Errorf("legacy sidecar file anchors.json created at %s", path)
		}
		return nil
	})
	if walkErr != nil {
		t.Fatalf("walk work directory: %v", walkErr)
	}
}

// TestFeatureModulesRefuseInvalidParamsAndCorruptState refuses invalid module parameters and corrupt state while the meditation gate stays closed.
func TestFeatureModulesRefuseInvalidParamsAndCorruptState(t *testing.T) {
	ctx := context.Background()
	workDir := t.TempDir()
	promptDir := filepath.Join(workDir, "prompts")
	if err := os.MkdirAll(promptDir, 0o755); err != nil {
		t.Fatalf("create prompt dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(promptDir, "med.md"), []byte("reflect\n"), 0o644); err != nil {
		t.Fatalf("write prompt file: %v", err)
	}
	env := plugin.ModuleEnv{AgentID: "worker", WorkDir: workDir, PromptDir: promptDir}

	beforeFiles := map[string]bool{}
	_ = filepath.WalkDir(workDir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			rel, relErr := filepath.Rel(workDir, path)
			if relErr == nil {
				beforeFiles[rel] = true
			}
		}
		return nil
	})

	govModule := governance.NewModule()
	govInvalid := []map[string]any{
		{"bogus": true},
		{"risk_rules": "not-a-list"},
		{"risk_rules": []any{map[string]any{"tool": "skill_load"}}},
		{"risk_rules": []any{map[string]any{"tool": "skill_load", "level": "urgent"}}},
		{"risk_rules": []any{map[string]any{"tool": "skill_load", "level": 3}}},
		{"risk_rules": []any{map[string]any{"tool": "skill_load", "level": "critical", "extra": 1}}},
		{"risk_rules": []any{map[string]any{"tool": "skill_load", "level": "critical", "action": "allow"}}},
		{"risk_rules": []any{map[string]any{"tool": "", "level": "high"}}},
		{"budget": []any{1}},
		{"budget": map[string]any{"unknown": 1}},
		{"budget": map[string]any{"window": "soon"}},
		{"budget": map[string]any{"window": "-5m"}},
		{"budget": map[string]any{"max_high_risk": "many"}},
		{"budget": map[string]any{"max_medium_risk": -1}},
	}
	for i, params := range govInvalid {
		if _, err := govModule.Build(ctx, env, params); err == nil || !errors.Is(err, governance.ErrInvalidParams) {
			t.Fatalf("governance Build invalid case %d = %v, want ErrInvalidParams", i, err)
		}
	}

	telModule := telemetry.NewModule()
	telInvalid := []map[string]any{
		{"bogus": 1},
		{"otel_enabled": "yes"},
		{"endpoint": 42},
		{"otel_enabled": false, "endpoint": "collector:4317"},
	}
	for i, params := range telInvalid {
		if _, err := telModule.Build(ctx, env, params); err == nil || !errors.Is(err, telemetry.ErrInvalidParams) {
			t.Fatalf("telemetry Build invalid case %d = %v, want ErrInvalidParams", i, err)
		}
	}

	medModule := meditation.NewModule()
	medInvalid := []map[string]any{
		{"bogus": 1},
		{"interval": "-5m"},
		{"interval": "forever"},
		{"interval": true},
		{"min_gap": "-1s"},
		{"deliver_to": "user"},
		{"deliver_to": []any{7}},
		{"prompt_file": 42},
		{"prompt_file": "missing.md"},
		{"page_limit": -1},
		{"observed_namespaces": "worker"},
	}
	for i, params := range medInvalid {
		if _, err := medModule.Build(ctx, env, params); err == nil || !errors.Is(err, meditation.ErrInvalidParams) {
			t.Fatalf("meditation Build invalid case %d = %v, want ErrInvalidParams", i, err)
		}
	}

	afterFiles := map[string]bool{}
	_ = filepath.WalkDir(workDir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			rel, relErr := filepath.Rel(workDir, path)
			if relErr == nil {
				afterFiles[rel] = true
			}
		}
		return nil
	})
	if len(afterFiles) != len(beforeFiles) {
		t.Fatalf("invalid module builds wrote files: before=%v after=%v", beforeFiles, afterFiles)
	}
	for rel := range afterFiles {
		if !beforeFiles[rel] {
			t.Fatalf("invalid module builds wrote dirty file %q", rel)
		}
	}

	govBuilt, err := govModule.Build(ctx, env, map[string]any{
		"risk_rules": []any{map[string]any{"tool": "tool-a", "level": "high"}},
		"budget":     map[string]any{"max_high_risk": 2},
	})
	if err != nil {
		t.Fatalf("governance Build with valid params = %v", err)
	}
	if len(govBuilt.Consumers) != 1 || len(govBuilt.CallHooks) != 1 {
		t.Fatalf("governance bundle = %+v, want one call hook and one consumer", govBuilt)
	}
	govConsumer := govBuilt.Consumers[0]
	addr := event.Address{AgentID: "worker", SessionID: "sess-corrupt"}
	if _, verdict, err := govBuilt.CallHooks[0](ctx, plugin.CallPayload{Address: addr, AgentID: "worker", ToolName: "tool-a", CallID: "call-1"}); err != nil || !verdict.IsAllow() {
		t.Fatalf("governance CallHook high call = (%+v, %v), want allow with audit", verdict, err)
	}
	govGood, err := govConsumer.Snapshot(ctx, addr)
	if err != nil {
		t.Fatalf("governance Snapshot = %v", err)
	}
	if err := govConsumer.Restore(ctx, addr, []byte("{broken")); err == nil || !errors.Is(err, governance.ErrCorruptState) {
		t.Fatalf("governance corrupt Restore = %v, want ErrCorruptState", err)
	}
	govAfter, err := govConsumer.Snapshot(ctx, addr)
	if err != nil {
		t.Fatalf("governance Snapshot after corrupt Restore = %v", err)
	}
	if !bytes.Equal(govAfter, govGood) {
		t.Fatalf("governance state changed after corrupt Restore:\nbefore %s\nafter  %s", govGood, govAfter)
	}
	if err := govConsumer.Restore(ctx, addr, []byte(`{"version":999,"budget":{"epoch":0,"buckets":{"high":[],"medium":[]}},"audits":[]}`)); err == nil || !errors.Is(err, governance.ErrCorruptState) {
		t.Fatalf("governance wrong-version Restore = %v, want ErrCorruptState", err)
	}
	if err := govConsumer.Restore(ctx, addr, govGood); err != nil {
		t.Fatalf("governance valid Restore = %v", err)
	}

	medBuilt, err := medModule.Build(ctx, env, map[string]any{
		"interval":    "5m",
		"min_gap":     "10m",
		"prompt_file": "med.md",
	})
	if err != nil {
		t.Fatalf("meditation Build with valid params = %v", err)
	}
	if len(medBuilt.Consumers) != 1 {
		t.Fatalf("meditation bundle = %+v, want one consumer", medBuilt)
	}
	medConsumer, ok := medBuilt.Consumers[0].(*meditation.Consumer)
	if !ok {
		t.Fatalf("meditation consumer type = %T, want *meditation.Consumer", medBuilt.Consumers[0])
	}
	medScope := event.Address{AgentID: "worker", SessionID: "sess-1"}
	medReflectionScope := event.Address{AgentID: "worker", SessionID: meditation.DefaultSession}
	factAt := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	if err := medConsumer.Apply(ctx, medScope, plugin.CommittedFact{
		ID:        "med-fact-one",
		Timestamp: factAt,
		Type:      event.TypeExternalInput,
		Meta:      map[string]string{event.MetaKeyTriggerSource: "user"},
	}); err != nil {
		t.Fatalf("meditation Apply(business) = %v", err)
	}
	if err := medConsumer.Apply(ctx, medReflectionScope, plugin.CommittedFact{
		ID:        "med-refl-out-one",
		Timestamp: factAt.Add(time.Minute),
		Type:      event.TypeAgentOutput,
		Meta: map[string]string{
			event.MetaKeyTriggerSource:  meditation.LineageReflection,
			meditation.MetaKeyWatermark: factAt.UTC().Format(time.RFC3339Nano),
			"terminal":                  "completed",
		},
	}); err != nil {
		t.Fatalf("meditation Apply(reflection) = %v", err)
	}
	medGood, err := medConsumer.Snapshot(ctx, medReflectionScope)
	if err != nil {
		t.Fatalf("meditation Snapshot = %v", err)
	}
	if len(bytes.TrimSpace(medGood)) == 0 || !json.Valid(medGood) || bytes.Equal(bytes.TrimSpace(medGood), []byte("null")) {
		t.Fatalf("meditation Snapshot = %q, want explicit JSON", medGood)
	}
	if err := medConsumer.Restore(ctx, medReflectionScope, []byte(`{"version":1,"watermark":`)); err == nil || !errors.Is(err, meditation.ErrCorruptState) {
		t.Fatalf("meditation corrupt Restore = %v, want ErrCorruptState", err)
	}
	gate := medConsumer.Gate(medReflectionScope)
	if _, err := gate.Current(ctx); err == nil || !errors.Is(err, meditation.ErrCorruptState) {
		t.Fatalf("meditation gate after corrupt Restore = %v, want ErrCorruptState", err)
	}
	reflection, err := meditation.NewWakerReflection(meditation.ReflectionConfig{
		Loop:    meditation.ReflectionLoop{Agent: "worker", Session: meditation.DefaultSession},
		Face:    meditation.ReflectionFace{ObservedNamespaces: []string{"worker"}, ReadNamespaces: []string{"worker"}},
		Cadence: meditation.ReflectionCadence{Interval: 5 * time.Minute, MinGap: 10 * time.Minute},
		Prompt:  "reflect",
	}, medConsumer, nil, &anchorReflectionWaker{})
	if err != nil {
		t.Fatalf("NewWakerReflection over corrupt gate = %v", err)
	}
	closedOutcome := reflection.Tick(ctx, factAt.Add(time.Hour))
	if closedOutcome.Decision.Disposition != meditation.TickClosed || closedOutcome.Injection != nil {
		t.Fatalf("reflection tick after corrupt Restore = %+v, want closed gate and no injection", closedOutcome.Decision)
	}
	if _, err := medConsumer.Snapshot(ctx, medReflectionScope); err == nil || !errors.Is(err, meditation.ErrCorruptState) {
		t.Fatalf("meditation Snapshot after corrupt Restore = %v, want ErrCorruptState", err)
	}
	if err := medConsumer.Restore(ctx, medReflectionScope, []byte("{}")); err != nil {
		t.Fatalf("meditation empty reset Restore = %v", err)
	}
	if _, err := gate.Current(ctx); err != nil {
		t.Fatalf("meditation gate after empty reset Restore = %v, want open", err)
	}
	if err := medConsumer.Restore(ctx, medReflectionScope, medGood); err != nil {
		t.Fatalf("meditation valid Restore = %v", err)
	}
	if _, err := gate.Current(ctx); err != nil {
		t.Fatalf("meditation gate after valid Restore = %v, want open", err)
	}
	medRestored, err := medConsumer.Snapshot(ctx, medReflectionScope)
	if err != nil {
		t.Fatalf("meditation Snapshot after valid Restore = %v", err)
	}
	if !bytes.Equal(medRestored, medGood) {
		t.Fatalf("meditation restored snapshot = %s, want %s", medRestored, medGood)
	}
}
