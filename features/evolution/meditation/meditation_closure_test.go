package meditation_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/features/evolution/meditation"
	"github.com/SpellingDragon/tagent/resources/prompts"
)

// TestMeditationDeliverToRLDecisionAlignedCaptureAndTelemetryNestedMessage pins meditation module delivery and output-driven watermark behavior.
// - reflection wakes carry silent metadata, builtin prompt text, and active delivery targets
// - watermark advances only when committed reflection output arrives at the consumer
// - restarting after {} reset and replay from sequence one avoids re-running history
func TestMeditationDeliverToRLDecisionAlignedCaptureAndTelemetryNestedMessage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	root := t.TempDir()
	userAddr := event.Address{AgentID: "bot", SessionID: "chat-1"}
	reflectionAddr := event.Address{AgentID: "bot", SessionID: "reflection"}
	harness := newMeditationEnvHarness("bot", userAddr, reflectionAddr)

	var (
		mu             sync.Mutex
		order          []string
		wakeInputs     []plugin.WakeInput
		deliverInputs  []plugin.WakeInput
		emitOutputFlag = false
	)
	harness.wakeFn = func(wCtx context.Context, req plugin.WakeInput) error {
		mu.Lock()
		if req.Target == reflectionAddr {
			order = append(order, "wake-reflection")
			wakeInputs = append(wakeInputs, req)
			shouldEmit := emitOutputFlag
			mu.Unlock()
			if !shouldEmit {
				_, err := harness.commitEvent(wCtx, reflectionAddr, event.Event{
					Type:      event.TypeExternalInput,
					Timestamp: time.Now().UTC(),
					Owner:     reflectionAddr,
					Source:    reflectionAddr,
					Target:    reflectionAddr,
					Message:   model.Message{Role: model.RoleUser, Content: req.Prompt},
					Meta:      req.Meta,
				})
				return err
			}
			return harness.emitReflectionTurn(wCtx, req, "closure-reflection-summary")
		}
		order = append(order, "wake-deliver")
		deliverInputs = append(deliverInputs, req)
		mu.Unlock()
		return nil
	}

	bundle, err := meditation.NewModule().Build(ctx, plugin.ModuleEnv{
		AgentID: "bot",
		WorkDir: root,
		Facts:   harness,
		Waker:   harness,
	}, map[string]any{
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
	harness.onCommit = func(cbCtx context.Context, addr event.Address, rec plugin.CommittedFact) error {
		return medConsumer.Apply(cbCtx, addr, rec)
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

	close(harness.ready)
	deadline := time.Now().Add(time.Second)
	for {
		mu.Lock()
		n := len(wakeInputs)
		mu.Unlock()
		if n > 0 || !time.Now().Before(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	rawBefore, err := medConsumer.Snapshot(ctx, reflectionAddr)
	if err != nil {
		t.Fatalf("snapshot before reflection output: %v", err)
	}
	if !strings.Contains(string(rawBefore), `"watermark":"0001-01-01T00:00:00Z"`) {
		t.Fatalf("watermark advanced before committed reflection output: %s", rawBefore)
	}

	mu.Lock()
	emitOutputFlag = true
	mu.Unlock()

	deadline = time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		nDel := len(deliverInputs)
		mu.Unlock()
		if nDel > 0 || !time.Now().Before(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	mu.Lock()
	gotWakes := append([]plugin.WakeInput(nil), wakeInputs...)
	gotDelivers := append([]plugin.WakeInput(nil), deliverInputs...)
	gotOrder := append([]string(nil), order...)
	mu.Unlock()
	if len(gotWakes) == 0 {
		t.Fatalf("wakes = 0, want at least 1")
	}
	waked := gotWakes[0]
	if !strings.Contains(waked.Prompt, "delivery targets") || !strings.Contains(waked.Prompt, "chat-1") {
		t.Fatalf("reflection prompt missing active delivery target chat-1:\n%s", waked.Prompt)
	}
	if waked.Meta[event.MetaKeyDeliverySilent] != "1" {
		t.Fatalf("reflection wake meta = %+v, want %s=1", waked.Meta, event.MetaKeyDeliverySilent)
	}
	builtinBody := prompts.MustLookup("meditation.md")
	snippet := strings.TrimSpace(strings.Split(builtinBody, "\n")[0])
	if !strings.Contains(waked.Prompt, snippet) {
		t.Fatalf("reflection prompt missing builtin meditation.md text %q:\n%s", snippet, waked.Prompt)
	}
	if len(gotDelivers) != 1 || gotDelivers[0].Target != userAddr || gotDelivers[0].Prompt != "closure-reflection-summary" {
		t.Fatalf("deliver wakes = %+v, want single wake to %v with summary", gotDelivers, userAddr)
	}
	if gotOrder[0] != "wake-reflection" || gotOrder[len(gotOrder)-1] != "wake-deliver" {
		t.Fatalf("wake order = %v, want wake-reflection before wake-deliver", gotOrder)
	}

	if err := bundle.Close(ctx); err != nil {
		t.Fatalf("close first bundle: %v", err)
	}

	harness2 := newMeditationEnvHarness("bot", userAddr, reflectionAddr)
	harness2.factsByScope = map[event.Address][]plugin.CommittedFact{
		userAddr:       harness.recordsOf(userAddr),
		reflectionAddr: harness.recordsOf(reflectionAddr),
	}
	harness2.nextSeq = map[event.Address]int64{
		userAddr:       int64(len(harness2.factsByScope[userAddr])),
		reflectionAddr: int64(len(harness2.factsByScope[reflectionAddr])),
	}
	var secondWakes int
	var secondMu sync.Mutex
	harness2.wakeFn = func(context.Context, plugin.WakeInput) error {
		secondMu.Lock()
		secondWakes++
		secondMu.Unlock()
		return nil
	}
	bundle2, err := meditation.NewModule().Build(ctx, plugin.ModuleEnv{
		AgentID: "bot",
		WorkDir: root,
		Facts:   harness2,
		Waker:   harness2,
	}, map[string]any{
		"interval":   "5ms",
		"min_gap":    "0s",
		"deliver_to": []any{"bot"},
	})
	if err != nil {
		t.Fatalf("second meditation Build failed: %v", err)
	}
	defer func() { _ = bundle2.Close(ctx) }()
	if err := bundle2.Consumers[0].Restore(ctx, reflectionAddr, []byte("{}")); err != nil {
		t.Fatalf("restore reset payload {}: %v", err)
	}
	if err := harness2.replayAll(ctx, bundle2.Consumers[0]); err != nil {
		t.Fatalf("replayAll: %v", err)
	}
	close(harness2.ready)
	time.Sleep(40 * time.Millisecond)
	secondMu.Lock()
	gotSecond := secondWakes
	secondMu.Unlock()
	if gotSecond != 0 {
		t.Fatalf("restarted meditation re-ran old history %d times, want 0", gotSecond)
	}
}

// TestMeditationRefusesUnauthorizedNamespaceAndRLRefusesConcurrentDirLock pins rejected read_namespaces, unauthorized agents, and out-of-bounds namespaces.
func TestMeditationRefusesUnauthorizedNamespaceAndRLRefusesConcurrentDirLock(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()

	harness := newMeditationEnvHarness("bot")
	mod := meditation.NewModule()
	if _, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: "bot", WorkDir: root, Facts: harness}, map[string]any{
		"read_namespaces": []any{"other"},
	}); !errors.Is(err, meditation.ErrInvalidParams) {
		t.Fatalf("with.read_namespaces error = %v, want ErrInvalidParams", err)
	}
	if _, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: "bot", WorkDir: root, Facts: harness}, map[string]any{
		"observed_namespaces": []any{"secret"},
	}); !errors.Is(err, meditation.ErrInvalidParams) || !errors.Is(err, meditation.ErrObservationScopeOutOfBounds) {
		t.Fatalf("unauthorized observed_namespaces error = %v, want ErrInvalidParams and ErrObservationScopeOutOfBounds", err)
	}
	if _, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: "stranger", WorkDir: root, Facts: harness}, nil); !errors.Is(err, meditation.ErrInvalidParams) || !errors.Is(err, meditation.ErrObservationScopeOutOfBounds) {
		t.Fatalf("unauthorized agent error = %v, want ErrInvalidParams and ErrObservationScopeOutOfBounds", err)
	}
	if _, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: "bot", WorkDir: root, Facts: harness}, map[string]any{
		"prompt":      "inline prompt",
		"prompt_file": "builtin:meditation.md",
	}); !errors.Is(err, meditation.ErrInvalidParams) {
		t.Fatalf("mutually exclusive prompt/prompt_file error = %v, want ErrInvalidParams", err)
	}
}

func TestMeditationObservationTimestampPrecisionAndFloatMillis(t *testing.T) {
	ctx := context.Background()
	userAddr := event.Address{AgentID: "bot", SessionID: "chat-ts"}
	reflectionAddr := event.Address{AgentID: "bot", SessionID: "reflection"}
	harness := newMeditationEnvHarness("bot", userAddr, reflectionAddr)
	var (
		wakeMu sync.Mutex
		wakes  []plugin.WakeInput
	)
	harness.wakeFn = func(_ context.Context, req plugin.WakeInput) error {
		wakeMu.Lock()
		wakes = append(wakes, req)
		wakeMu.Unlock()
		return nil
	}

	recTS := time.Date(2026, 6, 1, 10, 0, 0, 123456789, time.UTC)
	rfc3339TS := time.Date(2026, 6, 1, 10, 0, 0, 123111111, time.UTC)

	rfcBody := []byte(fmt.Sprintf(
		`{"key":"evt-rfc3339","type":"external_input","timestamp":%q,"meta":{%q:"user"},"message":{"role":"user","content":"rfc3339-fact"}}`,
		rfc3339TS.Format(time.RFC3339Nano),
		event.MetaKeyTriggerSource,
	))
	floatMsBody := []byte(fmt.Sprintf(
		`{"key":"evt-float-ms","type":"external_input","timestamp":%d.0,"meta":{%q:"user"},"message":{"role":"user","content":"float-ms-fact"}}`,
		recTS.UnixMilli(),
		event.MetaKeyTriggerSource,
	))

	harness.factsByScope[userAddr] = []plugin.CommittedFact{
		{
			ID:        "evt-rfc3339",
			Seq:       1,
			Timestamp: recTS,
			Type:      event.TypeExternalInput,
			BodyLen:   int64(len(rfcBody)),
			Summary:   "rfc3339-fact",
			Meta:      map[string]string{event.MetaKeyTriggerSource: "user"},
			Body:      rfcBody,
		},
		{
			ID:        "evt-float-ms",
			Seq:       2,
			Timestamp: recTS,
			Type:      event.TypeExternalInput,
			BodyLen:   int64(len(floatMsBody)),
			Summary:   "float-ms-fact",
			Meta:      map[string]string{event.MetaKeyTriggerSource: "user"},
			Body:      floatMsBody,
		},
	}

	bundle, err := meditation.NewModule().Build(ctx, plugin.ModuleEnv{
		AgentID: "bot",
		WorkDir: t.TempDir(),
		Facts:   harness,
		Waker:   harness,
	}, map[string]any{
		"interval": "5ms",
		"min_gap":  "0s",
		"prompt":   "reflect",
	})
	if err != nil {
		t.Fatalf("meditation.NewModule().Build = %v", err)
	}
	defer func() { _ = bundle.Close(ctx) }()

	close(harness.ready)
	deadline := time.Now().Add(2 * time.Second)
	var firstWake plugin.WakeInput
	var fired bool
	for time.Now().Before(deadline) {
		wakeMu.Lock()
		if len(wakes) > 0 {
			firstWake = wakes[0]
			fired = true
		}
		wakeMu.Unlock()
		if fired {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !fired {
		t.Fatal("meditation module did not dispatch reflection wake within deadline")
	}

	wantRFCLine := fmt.Sprintf("[bot] external_input: rfc3339-fact (external, %s)", rfc3339TS.UTC().Format(time.RFC3339Nano))
	if !strings.Contains(firstWake.Prompt, wantRFCLine) {
		t.Fatalf("wake prompt missing exact RFC3339Nano timestamp line %q:\n%s", wantRFCLine, firstWake.Prompt)
	}
	wantFloatLine := fmt.Sprintf("[bot] external_input: float-ms-fact (external, %s)", recTS.UTC().Format(time.RFC3339Nano))
	if !strings.Contains(firstWake.Prompt, wantFloatLine) {
		t.Fatalf("wake prompt missing preserved sub-millisecond timestamp line %q:\n%s", wantFloatLine, firstWake.Prompt)
	}
	if gotWM := firstWake.Meta[meditation.MetaKeyWatermark]; gotWM != recTS.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("wake candidate watermark = %q, want %q", gotWM, recTS.UTC().Format(time.RFC3339Nano))
	}
}
