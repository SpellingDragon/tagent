package meditation

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// reflectionSessionQuery is the live-binding stand-in of the anchors below: the
// complete addresses each named agent currently binds.
type reflectionSessionQuery map[event.AgentID][]event.Address

// ActiveSessions reports the bound addresses of one agent.
func (q reflectionSessionQuery) ActiveSessions(agentID event.AgentID) []event.Address {
	return q[agentID]
}

// TestMeditationSendsViaSendTool drives the one face a reflection turn delivers through.
// - positive: the reflection input names every live session of every declared deliver_to target as the exact agent and session pair a send call carries
// - positive: a declared target binding no live session is reported as such, so the turn never delivers to a session it invented
// - negative: the tool face the reflection holds carries no summary tool, and the package names no deliver_summary symbol at all
func TestMeditationSendsViaSendTool(t *testing.T) {
	t.Run("delivery_targets_name_live_sessions", func(t *testing.T) {
		text := reflectionMaterialOf(t, ReflectionDelivery{
			Targets: []string{"user", "peer"},
			Sessions: reflectionSessionQuery{
				"user": {{AgentID: "user", SessionID: "session-user"}},
				"peer": {
					{AgentID: "peer", SessionID: "session-peer-one"},
					{AgentID: "peer", SessionID: "session-peer-two"},
				},
			},
		})
		for _, want := range []string{
			`- agent "user", session "session-user"`,
			`- agent "peer", session "session-peer-one"`,
			`- agent "peer", session "session-peer-two"`,
		} {
			if !strings.Contains(text, want) {
				t.Fatalf("the reflection input carries no %q, want the live session the send call names:\n%s", want, text)
			}
		}
		if !strings.Contains(text, "delivery targets (non-empty output is forwarded by the host") {
			t.Fatalf("the reflection input missing authorized delivery note:\n%s", text)
		}
		if strings.Contains(text, "issue one send") {
			t.Fatalf("the reflection input still mentions removed send tool:\n%s", text)
		}
	})

	t.Run("target_beside_no_live_session_is_reported", func(t *testing.T) {
		text := reflectionMaterialOf(t, ReflectionDelivery{
			Targets:  []string{"user"},
			Sessions: reflectionSessionQuery{},
		})
		if !strings.Contains(text, `- agent "user": no live session, so a body sent there would be refused`) {
			t.Fatalf("the reflection input omits the target binding no session, want a named gap:\n%s", text)
		}
		if strings.Contains(text, `session ""`) {
			t.Fatalf("the reflection input names an empty session, want no invented address:\n%s", text)
		}
	})

	t.Run("tool_face_has_no_deliver_summary", func(t *testing.T) {
		text := reflectionMaterialOf(t, ReflectionDelivery{
			Targets:  []string{"user"},
			Sessions: reflectionSessionQuery{"user": {{AgentID: "user", SessionID: "session-user"}}},
		})
		lowered := strings.ToLower(text)
		if strings.Contains(lowered, "deliver_summary") || strings.Contains(lowered, "summary") {
			t.Fatalf("the reflection input names a summary tool, want the send face alone:\n%s", text)
		}
		for file, body := range packageSources(t) {
			if strings.Contains(body, "DeliverSummaryTool") || strings.Contains(body, "deliver_summary") {
				t.Fatalf("%s names the removed summary tool, want the tool face to carry none", file)
			}
			if filepath.Base(file) == "deliver.go" {
				t.Fatalf("%s still carries the removed delivery tool", file)
			}
		}
	})
}

// reflectionMaterialOf renders the input body of one reflection configured with
// the given delivery face, so an anchor reads the exact material a reflection
// turn is served instead of the shape this file meant to build.
func reflectionMaterialOf(t *testing.T, delivery ReflectionDelivery) string {
	t.Helper()
	reflection, err := newWakerReflection(ReflectionConfig{
		Loop:     ReflectionLoop{Agent: "meditator", Session: "session-meditator"},
		Face:     ReflectionFace{ObservedNamespaces: []string{"user"}, ReadNamespaces: []string{"user"}},
		Cadence:  ReflectionCadence{Interval: time.Hour, MinGap: 2 * time.Hour},
		Prompt:   "reflect on the observed face",
		Delivery: delivery,
	}, nil, nil, nil)
	if err != nil {
		t.Fatalf("assemble the reflection: %v", err)
	}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	return reflection.reflectionTextWithMaterial(now, now.Add(-time.Hour), "digest: one pass", nil)
}

// packageSources reads the non-test sources of this package, keyed by path, so an
// anchor reads the material the production files really carry.
func packageSources(t *testing.T) map[string]string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("the anchor cannot locate the package directory")
	}
	dir := filepath.Dir(file)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read the package directory %s: %v", dir, err)
	}
	out := make(map[string]string, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		out[name] = string(body)
	}
	if len(out) == 0 {
		t.Fatalf("no production source was read under %s, want the package files", dir)
	}
	return out
}

// TestDecodeCommittedEventHandlesEventBodyAndNeverLeaksJSON verifies EventBody Unix-millisecond decoding and guarantees JSON payloads never leak raw JSON.
func TestDecodeCommittedEventHandlesEventBodyAndNeverLeaksJSON(t *testing.T) {
	headerTS := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	eventBodyMS := int64(1700000000123)
	eventBodyJSON := []byte(`{"schema":"tagent.event.v1","key":"ev-ms-1","type":"external_input","timestamp":1700000000123,"meta":{"trigger_source":"user"},"message":{"role":"user","content":"hello from chain"}}`)

	decoded, body := decodeCommittedEvent(plugin.CommittedFact{
		ID:        "header-id",
		Type:      event.TypeExternalInput,
		Timestamp: headerTS,
		Meta:      map[string]string{"fallback": "1"},
		Body:      eventBodyJSON,
	})
	if decoded.Key != "ev-ms-1" || decoded.Type != event.TypeExternalInput {
		t.Fatalf("decoded identity = (%q, %q), want (ev-ms-1, %q)", decoded.Key, decoded.Type, event.TypeExternalInput)
	}
	wantTS := time.UnixMilli(eventBodyMS).UTC()
	if !decoded.Timestamp.Equal(wantTS) {
		t.Fatalf("decoded timestamp = %s, want %s", decoded.Timestamp, wantTS)
	}
	if decoded.Meta[event.MetaKeyTriggerSource] != "user" {
		t.Fatalf("decoded meta = %+v, want trigger_source=user", decoded.Meta)
	}
	if body != "hello from chain" {
		t.Fatalf("decoded body = %q, want %q", body, "hello from chain")
	}

	rfcTS := time.Date(2026, 3, 4, 5, 6, 7, 890000000, time.UTC)
	rfcJSON := []byte(`{"key":"ev-rfc-1","type":"agent_output","timestamp":"2026-03-04T05:06:07.89Z","message":{"role":"assistant","content":"rfc reply"}}`)
	decodedRFC, bodyRFC := decodeCommittedEvent(plugin.CommittedFact{
		ID:        "ev-rfc-1",
		Type:      event.TypeAgentOutput,
		Timestamp: headerTS,
		Meta:      map[string]string{"terminal": "completed"},
		Body:      rfcJSON,
	})
	if !decodedRFC.Timestamp.Equal(rfcTS) {
		t.Fatalf("decoded RFC timestamp = %s, want %s", decodedRFC.Timestamp, rfcTS)
	}
	if decodedRFC.Meta["terminal"] != "completed" {
		t.Fatalf("decoded RFC meta = %+v, want inherited record meta", decodedRFC.Meta)
	}
	if bodyRFC != "rfc reply" {
		t.Fatalf("decoded RFC body = %q, want %q", bodyRFC, "rfc reply")
	}

	plainEvt, plainBody := decodeCommittedEvent(plugin.CommittedFact{
		ID:        "plain-1",
		Type:      event.TypeExternalInput,
		Timestamp: headerTS,
		Meta:      map[string]string{event.MetaKeyTriggerSource: "user"},
		Body:      []byte("plain text unit body"),
	})
	if plainEvt.Key != "plain-1" || plainBody != "plain text unit body" {
		t.Fatalf("plain body = (%q, %q), want (plain-1, plain text unit body)", plainEvt.Key, plainBody)
	}

	noLeakCases := []struct {
		name string
		raw  []byte
	}{
		{
			name: "tool_call_without_text",
			raw:  []byte(`{"schema":"tagent.event.v1","key":"ev-tc-1","type":"agent_output","timestamp":1700000000000,"meta":{"terminal":"completed"},"message":{"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"recall","arguments":"{}"}}]}}`),
		},
		{
			name: "non_conversation_json_object",
			raw:  []byte(`{"kind":"checkpoint","cut_seq":42}`),
		},
		{
			name: "json_array_payload",
			raw:  []byte(`[{"content":"not an event"}]`),
		},
		{
			name: "corrupt_json_payload",
			raw:  []byte(`{"key":"ev-broken","timestamp":1700`),
		},
	}
	for _, tc := range noLeakCases {
		t.Run(tc.name, func(t *testing.T) {
			_, gotBody := decodeCommittedEvent(plugin.CommittedFact{
				ID:        event.EventID("rec-" + tc.name),
				Type:      event.TypeAgentOutput,
				Timestamp: headerTS,
				Body:      tc.raw,
			})
			if gotBody != "" {
				t.Fatalf("decodeCommittedEvent(%s) leaked body %q, want empty string", tc.name, gotBody)
			}
		})
	}
}

type unitScopedFacts struct {
	mu       sync.Mutex
	sessions map[event.AgentID][]event.Address
	records  map[event.Address][]plugin.CommittedFact
	nextSeq  map[event.Address]int64
}

func newUnitScopedFacts() *unitScopedFacts {
	return &unitScopedFacts{
		sessions: map[event.AgentID][]event.Address{},
		records:  map[event.Address][]plugin.CommittedFact{},
		nextSeq:  map[event.Address]int64{},
	}
}

func (f *unitScopedFacts) addSession(addr event.Address) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, existing := range f.sessions[addr.AgentID] {
		if existing == addr {
			return
		}
	}
	f.sessions[addr.AgentID] = append(f.sessions[addr.AgentID], addr)
}

func (f *unitScopedFacts) appendFact(addr event.Address, rec plugin.CommittedFact) plugin.CommittedFact {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextSeq[addr]++
	rec.Seq = f.nextSeq[addr]
	if rec.BodyLen == 0 {
		rec.BodyLen = int64(len(rec.Body))
	}
	f.records[addr] = append(f.records[addr], rec)
	return rec
}

func (f *unitScopedFacts) ListSessions(_ context.Context, agentID event.AgentID) ([]event.Address, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]event.Address(nil), f.sessions[agentID]...), nil
}

func (f *unitScopedFacts) Get(_ context.Context, session event.Address, id event.EventID) (plugin.CommittedFact, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, rec := range f.records[session] {
		if rec.ID == id {
			return rec, true, nil
		}
	}
	return plugin.CommittedFact{}, false, nil
}

func (f *unitScopedFacts) Scan(_ context.Context, session event.Address, filter plugin.FactFilter) ([]plugin.CommittedFact, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []plugin.CommittedFact
	for _, rec := range f.records[session] {
		if !filter.Since.IsZero() && rec.Timestamp.Before(filter.Since) {
			continue
		}
		if len(filter.Types) > 0 {
			matched := false
			for _, typ := range filter.Types {
				if rec.Type == typ {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		out = append(out, rec)
	}
	if filter.Limit > 0 && len(out) > filter.Limit {
		out = out[:filter.Limit]
	}
	return out, nil
}

type unitScopedWaker struct {
	wakeFn func(ctx context.Context, req plugin.WakeInput) error
}

func (w *unitScopedWaker) WaitReady(context.Context) error { return nil }

func (w *unitScopedWaker) Wake(ctx context.Context, req plugin.WakeInput) error {
	if w.wakeFn != nil {
		return w.wakeFn(ctx, req)
	}
	return nil
}

// TestReflectionDeliveryFiltersNonCompletedEmptyAndRetriesTransientWakeFailure pins post-turn delivery filtering and target-scoped retry.
func TestReflectionDeliveryFiltersNonCompletedEmptyAndRetriesTransientWakeFailure(t *testing.T) {
	ctx := context.Background()
	reflAddr := event.Address{AgentID: "bot", SessionID: "reflection"}
	chat1 := event.Address{AgentID: "bot", SessionID: "chat-1"}
	chat2 := event.Address{AgentID: "bot", SessionID: "chat-2"}

	t.Run("empty_and_non_completed_outputs_never_wake_targets", func(t *testing.T) {
		facts := newUnitScopedFacts()
		facts.addSession(reflAddr)
		facts.addSession(chat1)
		consumer := newScopedConsumer(reflAddr)
		base := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)

		userFact := facts.appendFact(chat1, plugin.CommittedFact{
			ID:        "u-1",
			Timestamp: base,
			Type:      event.TypeExternalInput,
			Meta:      map[string]string{event.MetaKeyTriggerSource: "user"},
			Body:      []byte(`{"key":"u-1","type":"external_input","timestamp":1775037600000,"meta":{"trigger_source":"user"},"message":{"role":"user","content":"need reflection"}}`),
		})
		if err := consumer.Apply(ctx, chat1, userFact); err != nil {
			t.Fatalf("Apply user fact: %v", err)
		}

		var delivered []plugin.WakeInput
		waker := &unitScopedWaker{
			wakeFn: func(wCtx context.Context, req plugin.WakeInput) error {
				if req.Target != reflAddr {
					delivered = append(delivered, req)
					return nil
				}
				failedOut := facts.appendFact(reflAddr, plugin.CommittedFact{
					ID:        "out-failed",
					Timestamp: base.Add(time.Second),
					Type:      event.TypeAgentOutput,
					Meta: map[string]string{
						event.MetaKeyTriggerSource: LineageReflection,
						"terminal":                 "failed",
					},
					Body: []byte(`{"key":"out-failed","type":"agent_output","timestamp":1775037601000,"meta":{"terminal":"failed"},"message":{"role":"assistant","content":"should not deliver"}}`),
				})
				if err := consumer.Apply(wCtx, reflAddr, failedOut); err != nil {
					return err
				}
				toolOnlyOut := facts.appendFact(reflAddr, plugin.CommittedFact{
					ID:        "out-tool-only",
					Timestamp: base.Add(2 * time.Second),
					Type:      event.TypeAgentOutput,
					Meta: map[string]string{
						event.MetaKeyTriggerSource: LineageReflection,
						MetaKeyWatermark:           req.Meta[MetaKeyWatermark],
						"terminal":                 "completed",
					},
					Body: []byte(`{"key":"out-tool-only","type":"agent_output","timestamp":1775037602000,"meta":{"terminal":"completed"},"message":{"role":"assistant","content":"","tool_calls":[{"id":"call-1","type":"function","function":{"name":"recall","arguments":"{}"}}]}}`),
				})
				if err := consumer.Apply(wCtx, reflAddr, toolOnlyOut); err != nil {
					return err
				}
				blankOut := facts.appendFact(reflAddr, plugin.CommittedFact{
					ID:        "out-blank",
					Timestamp: base.Add(3 * time.Second),
					Type:      event.TypeAgentOutput,
					Meta: map[string]string{
						event.MetaKeyTriggerSource: LineageReflection,
						MetaKeyWatermark:           req.Meta[MetaKeyWatermark],
						"terminal":                 "completed",
					},
					Body: []byte(`{"key":"out-blank","type":"agent_output","timestamp":1775037603000,"meta":{"terminal":"completed"},"message":{"role":"assistant","content":"   \n\t  "}}`),
				})
				return consumer.Apply(wCtx, reflAddr, blankOut)
			},
		}

		refl, err := newWakerReflection(ReflectionConfig{
			Loop:     ReflectionLoop{Agent: "bot", Session: "reflection"},
			Face:     ReflectionFace{ObservedNamespaces: []string{"bot"}, ReadNamespaces: []string{"bot"}},
			Cadence:  ReflectionCadence{Interval: time.Minute, MinGap: 0},
			Prompt:   "reflect",
			Delivery: ReflectionDelivery{Targets: []string{"bot"}},
		}, consumer, facts, waker)
		if err != nil {
			t.Fatalf("newWakerReflection: %v", err)
		}

		outcome := refl.Tick(ctx, base.Add(5*time.Second))
		if outcome.Decision.Disposition != TickFired {
			t.Fatalf("Tick disposition = %+v, want fired", outcome.Decision)
		}
		if len(delivered) != 0 {
			t.Fatalf("delivered wakes = %+v, want 0 for failed/tool-only/blank outputs", delivered)
		}
		if !refl.isDelivered("out-tool-only") || !refl.isDelivered("out-blank") {
			t.Fatalf("empty completed outputs should be marked delivered to avoid re-scanning")
		}
		if refl.isDelivered("out-failed") {
			t.Fatalf("failed output should be skipped rather than marked delivered")
		}
	})

	t.Run("transient_wake_failure_retries_only_failed_target_on_next_tick", func(t *testing.T) {
		facts := newUnitScopedFacts()
		facts.addSession(reflAddr)
		facts.addSession(chat1)
		facts.addSession(chat2)
		consumer := newScopedConsumer(reflAddr)
		base := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)

		userFact := facts.appendFact(chat1, plugin.CommittedFact{
			ID:        "u-retry-1",
			Timestamp: base,
			Type:      event.TypeExternalInput,
			Meta:      map[string]string{event.MetaKeyTriggerSource: "user"},
			Body:      []byte(`{"key":"u-retry-1","type":"external_input","timestamp":1775124000000,"meta":{"trigger_source":"user"},"message":{"role":"user","content":"retry material"}}`),
		})
		if err := consumer.Apply(ctx, chat1, userFact); err != nil {
			t.Fatalf("Apply user fact: %v", err)
		}

		failChat2 := true
		deliveredCounts := map[event.Address]int{}
		deliveredBodies := map[event.Address][]string{}
		waker := &unitScopedWaker{
			wakeFn: func(wCtx context.Context, req plugin.WakeInput) error {
				if req.Target == reflAddr {
					bodyPayload, err := json.Marshal(map[string]any{
						"schema":    "tagent.event.v1",
						"key":       "out-ok-1",
						"type":      event.TypeAgentOutput,
						"timestamp": base.Add(time.Second).UnixMilli(),
						"meta": map[string]string{
							event.MetaKeyTriggerSource: LineageReflection,
							MetaKeyWatermark:           req.Meta[MetaKeyWatermark],
							"terminal":                 "completed",
						},
						"message": model.Message{Role: model.RoleAssistant, Content: "actionable insight"},
					})
					if err != nil {
						return err
					}
					outRec := facts.appendFact(reflAddr, plugin.CommittedFact{
						ID:        "out-ok-1",
						Timestamp: base.Add(time.Second),
						Type:      event.TypeAgentOutput,
						Meta: map[string]string{
							event.MetaKeyTriggerSource: LineageReflection,
							MetaKeyWatermark:           req.Meta[MetaKeyWatermark],
							"terminal":                 "completed",
						},
						Body: bodyPayload,
					})
					return consumer.Apply(wCtx, reflAddr, outRec)
				}
				if req.Target == chat2 && failChat2 {
					return errors.New("transient delivery failure")
				}
				deliveredCounts[req.Target]++
				deliveredBodies[req.Target] = append(deliveredBodies[req.Target], req.Prompt)
				return nil
			},
		}

		refl, err := newWakerReflection(ReflectionConfig{
			Loop:     ReflectionLoop{Agent: "bot", Session: "reflection"},
			Face:     ReflectionFace{ObservedNamespaces: []string{"bot"}, ReadNamespaces: []string{"bot"}},
			Cadence:  ReflectionCadence{Interval: time.Minute, MinGap: 0},
			Prompt:   "reflect",
			Delivery: ReflectionDelivery{Targets: []string{"bot"}},
		}, consumer, facts, waker)
		if err != nil {
			t.Fatalf("newWakerReflection: %v", err)
		}

		first := refl.Tick(ctx, base.Add(2*time.Second))
		if first.Decision.Disposition != TickClosed || first.Decision.Cause == nil {
			t.Fatalf("first Tick = %+v, want TickClosed with delivery failure cause", first.Decision)
		}
		if deliveredCounts[chat1] != 1 || deliveredCounts[chat2] != 0 {
			t.Fatalf("after first Tick counts = %+v, want chat-1=1 chat-2=0", deliveredCounts)
		}
		if refl.isDelivered("out-ok-1") {
			t.Fatalf("out-ok-1 marked delivered before all targets succeeded")
		}

		failChat2 = false
		second := refl.Tick(ctx, base.Add(3*time.Second))
		if second.Decision.Disposition != TickNoNovelty {
			t.Fatalf("second Tick = %+v, want TickNoNovelty after retry delivery settles", second.Decision)
		}
		if deliveredCounts[chat1] != 1 || deliveredCounts[chat2] != 1 {
			t.Fatalf("after retry Tick counts = %+v, want chat-1=1 chat-2=1 without duplicate delivery", deliveredCounts)
		}
		for _, addr := range []event.Address{chat1, chat2} {
			if len(deliveredBodies[addr]) != 1 || deliveredBodies[addr][0] != "actionable insight" {
				t.Fatalf("delivered body to %v = %q, want [actionable insight]", addr, deliveredBodies[addr])
			}
		}
		if !refl.isDelivered("out-ok-1") {
			t.Fatalf("out-ok-1 should be marked delivered after all targets succeed")
		}

		third := refl.Tick(ctx, base.Add(4*time.Second))
		if third.Decision.Disposition != TickNoNovelty {
			t.Fatalf("third Tick = %+v, want TickNoNovelty", third.Decision)
		}
		if deliveredCounts[chat1] != 1 || deliveredCounts[chat2] != 1 {
			t.Fatalf("after third Tick counts = %+v, want unchanged [1, 1]", deliveredCounts)
		}
	})
}

// TestConsumerIsolatesScopesGuardsTerminalAndResetsEmptyObject pins single-scope isolation, terminal guards, and state resets.
func TestConsumerIsolatesScopesGuardsTerminalAndResetsEmptyObject(t *testing.T) {
	ctx := context.Background()
	reflAddr := event.Address{AgentID: "user", SessionID: "reflection"}
	chat1 := event.Address{AgentID: "user", SessionID: "chat-1"}
	chat2 := event.Address{AgentID: "user", SessionID: "chat-2"}
	consumer := newScopedConsumer(reflAddr)
	base := time.Date(2026, 4, 3, 12, 0, 0, 0, time.UTC)

	if err := consumer.Apply(ctx, chat1, plugin.CommittedFact{
		ID:        "f-chat-1",
		Timestamp: base,
		Type:      event.TypeExternalInput,
		Meta:      map[string]string{event.MetaKeyTriggerSource: "user"},
	}); err != nil {
		t.Fatalf("Apply chat-1: %v", err)
	}
	if err := consumer.Apply(ctx, chat2, plugin.CommittedFact{
		ID:        "f-chat-2",
		Timestamp: base.Add(time.Second),
		Type:      event.TypeExternalInput,
		Meta:      map[string]string{event.MetaKeyTriggerSource: "user"},
	}); err != nil {
		t.Fatalf("Apply chat-2: %v", err)
	}
	chat1State, err := consumer.State(chat1)
	if err != nil || chat1State.Energy.Charges != 1 || !chat1State.Watermark.IsZero() {
		t.Fatalf("state(chat1) = (%+v, %v), want 1 charge and zero watermark", chat1State, err)
	}
	chat2State, err := consumer.State(chat2)
	if err != nil || chat2State.Energy.Charges != 1 || !chat2State.Watermark.IsZero() {
		t.Fatalf("state(chat2) = (%+v, %v), want 1 charge and zero watermark", chat2State, err)
	}
	st, err := consumer.State(reflAddr)
	if err != nil {
		t.Fatalf("State(reflAddr): %v", err)
	}
	if st.Energy.Charges != 0 || len(st.Energy.Charged) != 0 || !st.Watermark.IsZero() {
		t.Fatalf("state(reflAddr) polluted by business sessions = %+v, want isolated empty state", st)
	}

	if err := consumer.Gate(reflAddr).(energyStore).SaveEnergy(EnergyState{
		Charges: 2,
		Charged: []string{"f-chat-1", "f-chat-2"},
	}); err != nil {
		t.Fatalf("SaveEnergy(reflAddr): %v", err)
	}

	for _, terminal := range []string{"failed", "cancelled"} {
		if err := consumer.Apply(ctx, reflAddr, plugin.CommittedFact{
			ID:        event.EventID("out-" + terminal),
			Timestamp: base.Add(10 * time.Second),
			Type:      event.TypeAgentOutput,
			Meta: map[string]string{
				event.MetaKeyTriggerSource: LineageReflection,
				MetaKeyWatermark:           base.Add(time.Second).UTC().Format(time.RFC3339Nano),
				"terminal":                 terminal,
			},
		}); err != nil {
			t.Fatalf("Apply %s output: %v", terminal, err)
		}
		afterBad, err := consumer.State(reflAddr)
		if err != nil {
			t.Fatalf("State after %s: %v", terminal, err)
		}
		if !afterBad.Watermark.IsZero() || afterBad.Energy.Charges != 2 || len(afterBad.Energy.Charged) != 2 {
			t.Fatalf("state after %s output = %+v, want zero watermark and preserved 2 charges", terminal, afterBad)
		}
	}

	candidateWM := base.Add(time.Second)
	completedAt := base.Add(20 * time.Second)
	if err := consumer.Apply(ctx, reflAddr, plugin.CommittedFact{
		ID:        "out-completed",
		Timestamp: completedAt,
		Type:      event.TypeAgentOutput,
		Meta: map[string]string{
			event.MetaKeyTriggerSource: LineageReflection,
			MetaKeyWatermark:           candidateWM.UTC().Format(time.RFC3339Nano),
			MetaKeyActivationRule:      string(ruleNovelty),
			"terminal":                 "completed",
		},
	}); err != nil {
		t.Fatalf("Apply completed output: %v", err)
	}
	afterOK, err := consumer.State(reflAddr)
	if err != nil {
		t.Fatalf("State after completed: %v", err)
	}
	if !afterOK.Watermark.Equal(candidateWM) || afterOK.Energy.Charges != 0 || len(afterOK.Energy.Charged) != 0 {
		t.Fatalf("state after completed = %+v, want watermark=%s and 0 charges", afterOK, candidateWM)
	}

	reflSnapBefore, err := consumer.Snapshot(ctx, reflAddr)
	if err != nil {
		t.Fatalf("Snapshot(reflAddr) before chat1 replay: %v", err)
	}
	if err := consumer.Restore(ctx, chat1, []byte("{}")); err != nil {
		t.Fatalf("Restore(chat1, {}): %v", err)
	}
	if err := consumer.Apply(ctx, chat1, plugin.CommittedFact{
		ID:        "f-in-flight",
		Timestamp: base.Add(5 * time.Second),
		Type:      event.TypeExternalInput,
		Meta:      map[string]string{event.MetaKeyTriggerSource: "user"},
	}); err != nil {
		t.Fatalf("Apply replayed business fact: %v", err)
	}
	reflSnapAfter, err := consumer.Snapshot(ctx, reflAddr)
	if err != nil {
		t.Fatalf("Snapshot(reflAddr) after chat1 replay: %v", err)
	}
	if string(reflSnapAfter) != string(reflSnapBefore) {
		t.Fatalf("chat1 replay mutated reflAddr snapshot:\nbefore=%s\nafter=%s", reflSnapBefore, reflSnapAfter)
	}

	zeroSnap, err := consumer.Snapshot(ctx, event.Address{})
	if err != nil {
		t.Fatalf("Snapshot(zero): %v", err)
	}
	if err := consumer.Restore(ctx, event.Address{}, []byte("{}")); err != nil {
		t.Fatalf("Restore(zero, {}): %v", err)
	}
	if err := consumer.Restore(ctx, event.Address{}, zeroSnap); err != nil {
		t.Fatalf("Restore(zero, valid): %v", err)
	}
	if err := consumer.Restore(ctx, event.Address{}, []byte(`{"watermark":"2026-01-01T00:00:00Z"}`)); !errors.Is(err, ErrCorruptState) {
		t.Fatalf("Restore(zero, missing version) = %v, want ErrCorruptState", err)
	}
	stillIntact, err := consumer.State(reflAddr)
	if err != nil || stillIntact.Energy.Charges != 0 || !stillIntact.Watermark.Equal(candidateWM) {
		t.Fatalf("zero-address operations polluted reflAddr state: (%+v, %v)", stillIntact, err)
	}

	if err := consumer.Restore(ctx, reflAddr, []byte(`{"watermark":"2026-01-01T00:00:00Z"}`)); !errors.Is(err, ErrCorruptState) {
		t.Fatalf("Restore(reflAddr, missing version) = %v, want ErrCorruptState", err)
	}
	if _, err := consumer.State(reflAddr); !errors.Is(err, ErrCorruptState) {
		t.Fatalf("State after poison = %v, want ErrCorruptState", err)
	}
	if err := consumer.Restore(ctx, reflAddr, []byte("{}")); err != nil {
		t.Fatalf("Restore(reflAddr, {}): %v", err)
	}
	resetState, err := consumer.State(reflAddr)
	if err != nil || !resetState.Watermark.IsZero() || resetState.Energy.Charges != 0 || resetState.Version != stateVersion {
		t.Fatalf("state after {} reset = (%+v, %v), want clean emptyState", resetState, err)
	}
}

// TestObserveFullWindowMinGapAndNanosecondWatermark pins observation windowing, reflection rhythm, and nanosecond precision.
// - observe scans the full window beyond PageLimit and tallies all novel facts up to FactLimit
// - MinGap blocks a second reflection before the interval since LastActiveAt elapses
// - sub-millisecond facts sharing UnixMilli with the watermark remain observable at nanosecond precision
func TestObserveFullWindowMinGapAndNanosecondWatermark(t *testing.T) {
	ctx := context.Background()

	t.Run("full_window_scan_sees_newest_facts_and_tallies_all_novel_samples", func(t *testing.T) {
		facts := newUnitScopedFacts()
		chat := event.Address{AgentID: "bot", SessionID: "long-chat"}
		facts.addSession(chat)
		base := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)

		for i := 0; i < 5; i++ {
			ts := base.Add(time.Duration(i) * time.Second)
			facts.appendFact(chat, plugin.CommittedFact{
				ID:        event.EventID("old-self-" + string(rune('a'+i))),
				Timestamp: ts,
				Type:      event.TypeExternalInput,
				Meta:      map[string]string{event.MetaKeyTriggerSource: LineageReflection},
			})
		}
		for i := 0; i < 5; i++ {
			ts := base.Add(time.Duration(10+i) * time.Second)
			facts.appendFact(chat, plugin.CommittedFact{
				ID:        event.EventID("new-user-" + string(rune('a'+i))),
				Timestamp: ts,
				Type:      event.TypeExternalInput,
				Meta:      map[string]string{event.MetaKeyTriggerSource: "user"},
			})
		}

		scope := ReflectionScope{Own: "bot", Names: []event.AgentID{"bot"}}
		scan, err := observe(ctx, scope, event.Address{AgentID: "bot", SessionID: "reflection"}, facts, ObservationScanRequest{
			Since:     base.Add(-time.Second),
			PageLimit: 4,
			FactLimit: 3,
		})
		if err != nil {
			t.Fatalf("observe = %v", err)
		}
		if !scan.Verdict.Novelty || scan.Verdict.Recent == nil || scan.Verdict.Recent.Identity.Key != "new-user-e" {
			t.Fatalf("verdict = %+v, want newest fact new-user-e", scan.Verdict)
		}
		if len(scan.Facts) != 3 || scan.Partitions[0].External != 3 {
			t.Fatalf("scan facts=%d external=%d, want 3 each without breaking on first novel", len(scan.Facts), scan.Partitions[0].External)
		}
	})

	t.Run("min_gap_enforces_floor_between_two_consumed_reflections", func(t *testing.T) {
		facts := newUnitScopedFacts()
		reflAddr := event.Address{AgentID: "bot", SessionID: "reflection"}
		chat := event.Address{AgentID: "bot", SessionID: "chat-1"}
		facts.addSession(reflAddr)
		facts.addSession(chat)
		consumer := newScopedConsumer(reflAddr)

		base := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
		if err := consumer.Apply(ctx, reflAddr, plugin.CommittedFact{
			ID:        "prev-refl-out",
			Timestamp: base.Add(15 * time.Minute),
			Type:      event.TypeAgentOutput,
			Meta: map[string]string{
				event.MetaKeyTriggerSource: LineageReflection,
				MetaKeyWatermark:           base.UTC().Format(time.RFC3339Nano),
				"terminal":                 "completed",
			},
		}); err != nil {
			t.Fatalf("Apply prev reflection: %v", err)
		}
		facts.appendFact(chat, plugin.CommittedFact{
			ID:        "new-fact-1",
			Timestamp: base.Add(5 * time.Minute),
			Type:      event.TypeExternalInput,
			Meta:      map[string]string{event.MetaKeyTriggerSource: "user"},
		})
		var wakes int
		waker := &unitScopedWaker{wakeFn: func(context.Context, plugin.WakeInput) error {
			wakes++
			return nil
		}}
		refl, err := newWakerReflection(ReflectionConfig{
			Loop:    ReflectionLoop{Agent: "bot", Session: "reflection"},
			Face:    ReflectionFace{ObservedNamespaces: []string{"bot"}, ReadNamespaces: []string{"bot"}},
			Cadence: ReflectionCadence{Interval: time.Minute, MinGap: 10 * time.Minute},
			Prompt:  "reflect",
		}, consumer, facts, waker)
		if err != nil {
			t.Fatalf("newWakerReflection = %v", err)
		}

		early := refl.Tick(ctx, base.Add(20*time.Minute))
		if early.Decision.Disposition != TickRhythm || wakes != 0 {
			t.Fatalf("early tick = (%+v, wakes=%d), want TickRhythm and 0 wakes", early.Decision, wakes)
		}

		due := refl.Tick(ctx, base.Add(25*time.Minute))
		if due.Decision.Disposition != TickFired || wakes != 1 {
			t.Fatalf("due tick = (%+v, wakes=%d), want TickFired and 1 wake", due.Decision, wakes)
		}
	})

	t.Run("nanosecond_watermark_precision_preserves_same_millisecond_ordering", func(t *testing.T) {
		facts := newUnitScopedFacts()
		reflAddr := event.Address{AgentID: "bot", SessionID: "reflection"}
		chat := event.Address{AgentID: "bot", SessionID: "chat-nano"}
		facts.addSession(reflAddr)
		facts.addSession(chat)
		consumer := newScopedConsumer(reflAddr)

		t1 := time.Date(2026, 6, 1, 12, 0, 0, 1_100_000, time.UTC)
		t2 := time.Date(2026, 6, 1, 12, 0, 0, 1_750_000, time.UTC)
		if t1.UnixMilli() != t2.UnixMilli() {
			t.Fatalf("test setup error: t1 and t2 must share UnixMilli")
		}
		if err := consumer.AdvanceWatermark(ctx, reflAddr, t1); err != nil {
			t.Fatalf("AdvanceWatermark: %v", err)
		}
		body, _ := json.Marshal(map[string]any{
			"key":       "nano-fact-2",
			"type":      event.TypeExternalInput,
			"timestamp": t2.UnixMilli(),
			"meta":      map[string]string{event.MetaKeyTriggerSource: "user"},
			"message":   model.Message{Role: model.RoleUser, Content: "sub-millisecond follow-up"},
		})
		facts.appendFact(chat, plugin.CommittedFact{
			ID:        "nano-fact-2",
			Timestamp: t2,
			Type:      event.TypeExternalInput,
			Meta:      map[string]string{event.MetaKeyTriggerSource: "user"},
			Body:      body,
		})

		scope := ReflectionScope{Own: "bot", Names: []event.AgentID{"bot"}}
		scan, err := observe(ctx, scope, reflAddr, facts, ObservationScanRequest{Since: t1})
		if err != nil {
			t.Fatalf("observe = %v", err)
		}
		if !scan.Verdict.Novelty || scan.Verdict.Recent == nil || scan.Verdict.Recent.Identity.Key != "nano-fact-2" {
			t.Fatalf("same-millisecond nanosecond fact missed: verdict=%+v", scan.Verdict)
		}
		if !scan.Verdict.Recent.Content.Timestamp.Equal(t2) {
			t.Fatalf("recent timestamp = %s, want full nanosecond precision %s", scan.Verdict.Recent.Content.Timestamp.Format(time.RFC3339Nano), t2.Format(time.RFC3339Nano))
		}
	})
}

func TestMinGapAllowsActiveSessionWithFreshFacts(t *testing.T) {
	ctx := context.Background()
	facts := newUnitScopedFacts()
	reflAddr := event.Address{AgentID: "bot", SessionID: "reflection"}
	chat := event.Address{AgentID: "bot", SessionID: "active-chat"}
	facts.addSession(reflAddr)
	facts.addSession(chat)
	consumer := newScopedConsumer(reflAddr)

	base := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	minGap := 10 * time.Minute

	var wakes int
	waker := &unitScopedWaker{wakeFn: func(context.Context, plugin.WakeInput) error {
		wakes++
		return nil
	}}
	refl, err := newWakerReflection(ReflectionConfig{
		Loop:    ReflectionLoop{Agent: "bot", Session: "reflection"},
		Face:    ReflectionFace{ObservedNamespaces: []string{"bot"}, ReadNamespaces: []string{"bot"}},
		Cadence: ReflectionCadence{Interval: time.Minute, MinGap: minGap},
		Prompt:  "reflect",
	}, consumer, facts, waker)
	if err != nil {
		t.Fatalf("newWakerReflection = %v", err)
	}

	firstFactAt := base.Add(9*time.Minute + 50*time.Second)
	facts.appendFact(chat, plugin.CommittedFact{
		ID:        "fresh-first",
		Timestamp: firstFactAt,
		Type:      event.TypeExternalInput,
		Meta:      map[string]string{event.MetaKeyTriggerSource: "user"},
	})

	firstTickAt := base.Add(10 * time.Minute)
	first := refl.Tick(ctx, firstTickAt)
	if first.Decision.Disposition != TickFired || wakes != 1 {
		t.Fatalf("first tick with fresh fact inside MinGap = (%+v, wakes=%d), want TickFired and 1 wake", first.Decision, wakes)
	}

	firstSettledAt := firstTickAt.Add(5 * time.Second)
	if err := consumer.Apply(ctx, reflAddr, plugin.CommittedFact{
		ID:        "refl-out-1",
		Timestamp: firstSettledAt,
		Type:      event.TypeAgentOutput,
		Meta: map[string]string{
			event.MetaKeyTriggerSource: LineageReflection,
			MetaKeyWatermark:           firstFactAt.UTC().Format(time.RFC3339Nano),
			"terminal":                 "completed",
		},
	}); err != nil {
		t.Fatalf("Apply first reflection output: %v", err)
	}

	midFactAt := firstSettledAt.Add(4 * time.Minute)
	facts.appendFact(chat, plugin.CommittedFact{
		ID:        "fresh-mid",
		Timestamp: midFactAt,
		Type:      event.TypeExternalInput,
		Meta:      map[string]string{event.MetaKeyTriggerSource: "user"},
	})

	early := refl.Tick(ctx, firstSettledAt.Add(5*time.Minute))
	if early.Decision.Disposition != TickRhythm || wakes != 1 {
		t.Fatalf("second tick within MinGap of lastActiveAt = (%+v, wakes=%d), want TickRhythm and 1 wake", early.Decision, wakes)
	}

	secondTickAt := firstSettledAt.Add(minGap)
	recentFactAt := secondTickAt.Add(-time.Second)
	facts.appendFact(chat, plugin.CommittedFact{
		ID:        "fresh-ongoing",
		Timestamp: recentFactAt,
		Type:      event.TypeExternalInput,
		Meta:      map[string]string{event.MetaKeyTriggerSource: "user"},
	})

	due := refl.Tick(ctx, secondTickAt)
	if due.Decision.Disposition != TickFired || wakes != 2 {
		t.Fatalf("subsequent tick after MinGap with ongoing fresh fact = (%+v, wakes=%d), want TickFired and 2 wakes", due.Decision, wakes)
	}

	secondSettledAt := secondTickAt.Add(5 * time.Second)
	if err := consumer.Apply(ctx, reflAddr, plugin.CommittedFact{
		ID:        "refl-out-2",
		Timestamp: secondSettledAt,
		Type:      event.TypeAgentOutput,
		Meta: map[string]string{
			event.MetaKeyTriggerSource: LineageReflection,
			MetaKeyWatermark:           recentFactAt.UTC().Format(time.RFC3339Nano),
			"terminal":                 "completed",
		},
	}); err != nil {
		t.Fatalf("Apply second reflection output: %v", err)
	}

	facts.appendFact(chat, plugin.CommittedFact{
		ID:        "fresh-after-second",
		Timestamp: secondSettledAt.Add(2 * time.Minute),
		Type:      event.TypeExternalInput,
		Meta:      map[string]string{event.MetaKeyTriggerSource: "user"},
	})
	blockedAgain := refl.Tick(ctx, secondSettledAt.Add(3*time.Minute))
	if blockedAgain.Decision.Disposition != TickRhythm || wakes != 2 {
		t.Fatalf("third tick within MinGap of second lastActiveAt = (%+v, wakes=%d), want TickRhythm and 2 wakes", blockedAgain.Decision, wakes)
	}
}
