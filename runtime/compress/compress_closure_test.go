package compress_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/runtime/compress"
)

type stubFactReader struct {
	facts   []plugin.CommittedFact
	scanErr error
}

func (r *stubFactReader) ListSessions(context.Context, event.AgentID) ([]event.Address, error) {
	return nil, nil
}

func (r *stubFactReader) Get(context.Context, event.Address, event.EventID) (plugin.CommittedFact, bool, error) {
	return plugin.CommittedFact{}, false, nil
}

func (r *stubFactReader) Scan(ctx context.Context, _ event.Address, _ plugin.FactFilter) ([]plugin.CommittedFact, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r.scanErr != nil {
		return nil, r.scanErr
	}
	return append([]plugin.CommittedFact(nil), r.facts...), nil
}

func committedFactOfEvent(t *testing.T, seq int64, evt event.Event) plugin.CommittedFact {
	t.Helper()
	body, err := memory.BodyFromEvent(evt, "tagent.event.v1")
	if err != nil {
		t.Fatalf("BodyFromEvent(%s): %v", evt.Key, err)
	}
	raw, err := body.Encode()
	if err != nil {
		t.Fatalf("Encode(%s): %v", evt.Key, err)
	}
	return plugin.CommittedFact{
		ID:        evt.Key,
		Seq:       seq,
		Timestamp: evt.Timestamp,
		Type:      evt.Type,
		BodyLen:   int64(len(raw)),
		Summary:   evt.Meta[event.MetaKeyEventSummary],
		Meta:      evt.Meta,
		Body:      raw,
	}
}

func diagWindow(t *testing.T, ctx context.Context, b plugin.Bundle) compress.FoldWindow {
	t.Helper()
	if b.Diagnostics == nil {
		t.Fatalf("bundle.Diagnostics = nil, want diagnostics reader")
	}
	raw, err := b.Diagnostics(ctx)
	if err != nil {
		t.Fatalf("bundle.Diagnostics error: %v", err)
	}
	w, ok := raw.(compress.FoldWindow)
	if !ok {
		t.Fatalf("bundle.Diagnostics returned %T, want compress.FoldWindow", raw)
	}
	return w
}

// TestCompressModuleBuildFromEnvAndParams checks env.ContextWindow and plugins[].with parsing and strict rejection.
func TestCompressModuleBuildFromEnvAndParams(t *testing.T) {
	ctx := context.Background()
	mod := compress.NewModule()

	emptyBundle, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: event.AgentID("bot")}, nil)
	if err != nil {
		t.Fatalf("compress Build with empty env and params failed: %v", err)
	}
	if len(emptyBundle.FactObservers) != 0 {
		t.Fatalf("compress FactObservers = %d, want 0", len(emptyBundle.FactObservers))
	}
	if len(emptyBundle.Consumers) != 0 {
		t.Fatalf("compress Consumers for unwindowed mount = %d, want 0", len(emptyBundle.Consumers))
	}
	if len(emptyBundle.RequestHooks) != 1 {
		t.Fatalf("compress RequestHooks = %d, want 1", len(emptyBundle.RequestHooks))
	}
	if got := diagWindow(t, ctx, emptyBundle); got != (compress.FoldWindow{}) {
		t.Fatalf("empty Build Diagnostics = %+v, want zero FoldWindow", got)
	}

	defaultBundle, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: "bot", ContextWindow: 8192}, nil)
	if err != nil {
		t.Fatalf("compress Build with ContextWindow only failed: %v", err)
	}
	if len(defaultBundle.Consumers) != 0 {
		t.Fatalf("default Build Consumers = %+v, want 0", defaultBundle.Consumers)
	}
	wantDefault := compress.FoldWindow{
		ContextWindow:     8192,
		CompressThreshold: compress.DefaultCompressThreshold,
		KeepRecentTasks:   compress.DefaultKeepRecentTasks,
	}
	if got := diagWindow(t, ctx, defaultBundle); got != wantDefault {
		t.Fatalf("default Build Diagnostics = %+v, want %+v", got, wantDefault)
	}

	explicitBundle, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: "bot", ContextWindow: 8192}, map[string]any{
		"compress_threshold": 0.75,
		"keep_recent_tasks":  2,
	})
	if err != nil {
		t.Fatalf("compress Build with explicit params failed: %v", err)
	}
	if got := diagWindow(t, ctx, explicitBundle); got != wantDefault {
		t.Fatalf("explicit Build Diagnostics = %+v, want %+v", got, wantDefault)
	}

	validCases := []struct {
		name   string
		opts   []compress.Option
		env    plugin.ModuleEnv
		params map[string]any
		want   compress.FoldWindow
	}{
		{
			name:   "int threshold boundary and float64 integral keep",
			env:    plugin.ModuleEnv{AgentID: "bot", ContextWindow: 4096},
			params: map[string]any{"compress_threshold": int(1), "keep_recent_tasks": float64(4)},
			want:   compress.FoldWindow{ContextWindow: 4096, CompressThreshold: 1, KeepRecentTasks: 4},
		},
		{
			name:   "int64 threshold and int64 keep",
			env:    plugin.ModuleEnv{AgentID: "bot", ContextWindow: 4096},
			params: map[string]any{"compress_threshold": int64(1), "keep_recent_tasks": int64(3)},
			want:   compress.FoldWindow{ContextWindow: 4096, CompressThreshold: 1, KeepRecentTasks: 3},
		},
		{
			name:   "float32 threshold and json.Number keep",
			env:    plugin.ModuleEnv{AgentID: "bot", ContextWindow: 4096},
			params: map[string]any{"compress_threshold": float32(0.5), "keep_recent_tasks": json.Number("5")},
			want:   compress.FoldWindow{ContextWindow: 4096, CompressThreshold: 0.5, KeepRecentTasks: 5},
		},
		{
			name:   "json.Number threshold",
			env:    plugin.ModuleEnv{AgentID: "bot", ContextWindow: 2048},
			params: map[string]any{"compress_threshold": json.Number("0.625")},
			want:   compress.FoldWindow{ContextWindow: 2048, CompressThreshold: 0.625, KeepRecentTasks: compress.DefaultKeepRecentTasks},
		},
		{
			name:   "params without ContextWindow keep zero context window",
			env:    plugin.ModuleEnv{AgentID: "bot"},
			params: map[string]any{"compress_threshold": 0.6},
			want:   compress.FoldWindow{ContextWindow: 0, CompressThreshold: 0.6, KeepRecentTasks: compress.DefaultKeepRecentTasks},
		},
		{
			name:   "WithWindow kept when env and params unset",
			opts:   []compress.Option{compress.WithWindow(compress.FoldWindow{ContextWindow: 1024, CompressThreshold: 0.5, KeepRecentTasks: 3})},
			env:    plugin.ModuleEnv{AgentID: "bot"},
			params: nil,
			want:   compress.FoldWindow{ContextWindow: 1024, CompressThreshold: 0.5, KeepRecentTasks: 3},
		},
		{
			name:   "env ContextWindow overrides WithWindow context window",
			opts:   []compress.Option{compress.WithWindow(compress.FoldWindow{ContextWindow: 1024, CompressThreshold: 0.5, KeepRecentTasks: 3})},
			env:    plugin.ModuleEnv{AgentID: "bot", ContextWindow: 8192},
			params: nil,
			want:   compress.FoldWindow{ContextWindow: 8192, CompressThreshold: 0.5, KeepRecentTasks: 3},
		},
		{
			name:   "params override WithWindow fields",
			opts:   []compress.Option{compress.WithWindow(compress.FoldWindow{ContextWindow: 1024, CompressThreshold: 0.5, KeepRecentTasks: 3})},
			env:    plugin.ModuleEnv{AgentID: "bot", ContextWindow: 8192},
			params: map[string]any{"compress_threshold": 0.9, "keep_recent_tasks": 6},
			want:   compress.FoldWindow{ContextWindow: 8192, CompressThreshold: 0.9, KeepRecentTasks: 6},
		},
	}
	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			m := compress.NewModule(tc.opts...)
			b, buildErr := m.Build(ctx, tc.env, tc.params)
			if buildErr != nil {
				t.Fatalf("Build failed: %v", buildErr)
			}
			if len(b.Consumers) != 0 {
				t.Fatalf("Consumers = %+v, want 0", b.Consumers)
			}
			if len(b.RequestHooks) != 1 {
				t.Fatalf("RequestHooks = %d, want 1", len(b.RequestHooks))
			}
			got := diagWindow(t, ctx, b)
			if got != tc.want {
				t.Fatalf("Diagnostics() = %+v, want %+v", got, tc.want)
			}
		})
	}

	invalidCases := []struct {
		name    string
		env     plugin.ModuleEnv
		params  map[string]any
		wantSub string
	}{
		{name: "negative context window", env: plugin.ModuleEnv{ContextWindow: -1}, wantSub: "context_window"},
		{name: "unknown context_window param", params: map[string]any{"context_window": 4096}, wantSub: `unknown parameter "context_window"`},
		{name: "unknown key sorted first", params: map[string]any{"zeta": 1, "alpha": 2, "compress_threshold": "bad"}, wantSub: `unknown parameter "alpha"`},
		{name: "threshold zero", params: map[string]any{"compress_threshold": 0}, wantSub: "compress_threshold"},
		{name: "threshold negative", params: map[string]any{"compress_threshold": -0.1}, wantSub: "compress_threshold"},
		{name: "threshold above one", params: map[string]any{"compress_threshold": 1.01}, wantSub: "compress_threshold"},
		{name: "threshold int above one", params: map[string]any{"compress_threshold": 2}, wantSub: "compress_threshold"},
		{name: "threshold NaN", params: map[string]any{"compress_threshold": math.NaN()}, wantSub: "compress_threshold"},
		{name: "threshold Inf", params: map[string]any{"compress_threshold": math.Inf(1)}, wantSub: "compress_threshold"},
		{name: "threshold string", params: map[string]any{"compress_threshold": "half"}, wantSub: "compress_threshold"},
		{name: "threshold bool", params: map[string]any{"compress_threshold": true}, wantSub: "compress_threshold"},
		{name: "threshold nil", params: map[string]any{"compress_threshold": nil}, wantSub: "compress_threshold"},
		{name: "threshold json zero", params: map[string]any{"compress_threshold": json.Number("0")}, wantSub: "compress_threshold"},
		{name: "threshold json above one", params: map[string]any{"compress_threshold": json.Number("1.5")}, wantSub: "compress_threshold"},
		{name: "threshold json NaN", params: map[string]any{"compress_threshold": json.Number("NaN")}, wantSub: "compress_threshold"},
		{name: "threshold json invalid", params: map[string]any{"compress_threshold": json.Number("bad")}, wantSub: "compress_threshold"},
		{name: "keep zero", params: map[string]any{"keep_recent_tasks": 0}, wantSub: "keep_recent_tasks"},
		{name: "keep negative", params: map[string]any{"keep_recent_tasks": -2}, wantSub: "keep_recent_tasks"},
		{name: "keep fractional float", params: map[string]any{"keep_recent_tasks": 1.5}, wantSub: "keep_recent_tasks"},
		{name: "keep NaN", params: map[string]any{"keep_recent_tasks": math.NaN()}, wantSub: "keep_recent_tasks"},
		{name: "keep Inf", params: map[string]any{"keep_recent_tasks": math.Inf(1)}, wantSub: "keep_recent_tasks"},
		{name: "keep string", params: map[string]any{"keep_recent_tasks": "2"}, wantSub: "keep_recent_tasks"},
		{name: "keep bool", params: map[string]any{"keep_recent_tasks": true}, wantSub: "keep_recent_tasks"},
		{name: "keep nil", params: map[string]any{"keep_recent_tasks": nil}, wantSub: "keep_recent_tasks"},
		{name: "keep json fractional", params: map[string]any{"keep_recent_tasks": json.Number("1.5")}, wantSub: "keep_recent_tasks"},
		{name: "keep json zero", params: map[string]any{"keep_recent_tasks": json.Number("0")}, wantSub: "keep_recent_tasks"},
		{name: "keep json invalid", params: map[string]any{"keep_recent_tasks": json.Number("bad")}, wantSub: "keep_recent_tasks"},
		{name: "keep float64 overflows int64", params: map[string]any{"keep_recent_tasks": float64(math.MaxInt64)}, wantSub: "keep_recent_tasks"},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			_, buildErr := mod.Build(ctx, tc.env, tc.params)
			if !errors.Is(buildErr, compress.ErrInvalidParams) {
				t.Fatalf("Build error = %v, want ErrInvalidParams", buildErr)
			}
			if !strings.Contains(buildErr.Error(), tc.wantSub) {
				t.Fatalf("Build error = %q, want substring %q", buildErr.Error(), tc.wantSub)
			}
		})
	}

	var nilMod *compress.Module
	nilBundle, err := nilMod.Build(ctx, plugin.ModuleEnv{ContextWindow: 2048}, nil)
	if err != nil {
		t.Fatalf("nil Module.Build failed: %v", err)
	}
	if got := diagWindow(t, ctx, nilBundle); got.ContextWindow != 2048 {
		t.Fatalf("nil Module.Build Diagnostics = %+v, want ContextWindow 2048", got)
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := mod.Build(canceled, plugin.ModuleEnv{}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("Build with canceled ctx error = %v, want context.Canceled", err)
	}
}

// TestCompressRequestHookFoldsFromFactsDeterministically verifies fact-backed deterministic age folding.
func TestCompressRequestHookFoldsFromFactsDeterministically(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "bot", SessionID: "s-facts"}
	at := time.UnixMilli(1700000000000).UTC()

	oldSecret1 := "OLD_TURN_ONE_" + strings.Repeat("a", 400) + "_TAIL_SECRET_1"
	oldReply1 := "OLD_REPLY_ONE_" + strings.Repeat("b", 400) + "_REPLY_SECRET_1"
	oldSecret2 := "OLD_TURN_TWO_" + strings.Repeat("c", 400) + "_TAIL_SECRET_2"
	oldReply2 := "OLD_REPLY_TWO_" + strings.Repeat("d", 400) + "_REPLY_SECRET_2"
	recentUser3 := "RECENT_TURN_THREE_KEEP_WHOLE"
	recentReply3 := "RECENT_REPLY_THREE_KEEP_WHOLE"
	recentUser4 := "RECENT_TURN_FOUR_KEEP_WHOLE"
	recentReply4 := "RECENT_REPLY_FOUR_KEEP_WHOLE"
	inFlight := "CURRENT_IN_FLIGHT_QUESTION"

	events := []event.Event{
		{
			Key:       "evt-u1",
			Type:      event.TypeExternalInput,
			Timestamp: at,
			Owner:     addr,
			Meta:      map[string]string{event.MetaKeyEventSummary: "turn 1 input"},
			Message:   trpcmodel.Message{Role: trpcmodel.RoleUser, Content: oldSecret1},
		},
		{
			Key:       "evt-a1",
			Type:      event.TypeAgentOutput,
			Timestamp: at.Add(time.Second),
			Owner:     addr,
			Meta:      map[string]string{event.MetaKeyEventSummary: "turn 1 output"},
			Message:   trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: oldReply1},
		},
		{
			Key:       "evt-u2",
			Type:      event.TypeExternalInput,
			Timestamp: at.Add(2 * time.Second),
			Owner:     addr,
			Meta:      map[string]string{event.MetaKeyEventSummary: "turn 2 input"},
			Message:   trpcmodel.Message{Role: trpcmodel.RoleUser, Content: oldSecret2},
		},
		{
			Key:       "evt-a2",
			Type:      event.TypeAgentOutput,
			Timestamp: at.Add(3 * time.Second),
			Owner:     addr,
			Meta:      map[string]string{event.MetaKeyEventSummary: "turn 2 output"},
			Message:   trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: oldReply2},
		},
		{
			Key:       "evt-u3",
			Type:      event.TypeExternalInput,
			Timestamp: at.Add(4 * time.Second),
			Owner:     addr,
			Meta:      map[string]string{event.MetaKeyEventSummary: "turn 3 input"},
			Message:   trpcmodel.Message{Role: trpcmodel.RoleUser, Content: recentUser3},
		},
		{
			Key:       "evt-a3",
			Type:      event.TypeAgentOutput,
			Timestamp: at.Add(5 * time.Second),
			Owner:     addr,
			Meta:      map[string]string{event.MetaKeyEventSummary: "turn 3 output"},
			Message:   trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: recentReply3},
		},
		{
			Key:       "evt-u4",
			Type:      event.TypeExternalInput,
			Timestamp: at.Add(6 * time.Second),
			Owner:     addr,
			Meta:      map[string]string{event.MetaKeyEventSummary: "turn 4 input"},
			Message:   trpcmodel.Message{Role: trpcmodel.RoleUser, Content: recentUser4},
		},
		{
			Key:       "evt-a4",
			Type:      event.TypeAgentOutput,
			Timestamp: at.Add(7 * time.Second),
			Owner:     addr,
			Meta:      map[string]string{event.MetaKeyEventSummary: "turn 4 output"},
			Message:   trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: recentReply4},
		},
	}

	facts := make([]plugin.CommittedFact, 0, len(events)+2)
	for i := len(events) - 1; i >= 0; i-- {
		facts = append(facts, committedFactOfEvent(t, int64(i+1), events[i]))
	}
	facts = append(facts,
		plugin.CommittedFact{
			ID:        "evt-settle",
			Seq:       100,
			Timestamp: at.Add(8 * time.Second),
			Type:      "delivery.settlement",
			Body:      []byte(`{"ignored":true}`),
		},
		committedFactOfEvent(t, 2, event.Event{
			Key:       "evt-delegated-instr",
			Type:      event.TypeExternalInput,
			Timestamp: at.Add(500 * time.Millisecond),
			Owner:     addr,
			Meta:      map[string]string{"delegated_part": "instruction"},
			Message:   trpcmodel.Message{Role: trpcmodel.RoleSystem, Content: "delegated instruction"},
		}),
	)

	reader := &stubFactReader{facts: facts}
	baseMessages := []trpcmodel.Message{
		{Role: trpcmodel.RoleUser, Content: oldSecret1},
		{Role: trpcmodel.RoleAssistant, Content: oldReply1},
		{Role: trpcmodel.RoleUser, Content: oldSecret2},
		{Role: trpcmodel.RoleAssistant, Content: oldReply2},
		{Role: trpcmodel.RoleUser, Content: recentUser3},
		{Role: trpcmodel.RoleAssistant, Content: recentReply3},
		{Role: trpcmodel.RoleUser, Content: recentUser4},
		{Role: trpcmodel.RoleAssistant, Content: recentReply4},
		{Role: trpcmodel.RoleUser, Content: inFlight},
	}
	payload := plugin.RequestPayload{
		Address:  addr,
		AgentID:  addr.AgentID,
		Messages: baseMessages,
	}

	wideBundle, err := compress.NewModule().Build(ctx, plugin.ModuleEnv{
		AgentID:       addr.AgentID,
		ContextWindow: 4096,
		Facts:         reader,
	}, map[string]any{"compress_threshold": 0.75, "keep_recent_tasks": 2})
	if err != nil {
		t.Fatalf("Build(wide): %v", err)
	}
	unchanged, verdict, err := wideBundle.RequestHooks[0](ctx, payload)
	if err != nil || !verdict.IsAllow() {
		t.Fatalf("wide hook = (%+v, %v), want allow", verdict, err)
	}
	if !reflect.DeepEqual(unchanged.Messages, baseMessages) {
		t.Fatalf("below-threshold messages mutated: got %d, want %d identical", len(unchanged.Messages), len(baseMessages))
	}

	tightBundle, err := compress.NewModule().Build(ctx, plugin.ModuleEnv{
		AgentID:       addr.AgentID,
		ContextWindow: 150,
		Facts:         reader,
	}, map[string]any{"compress_threshold": 0.5, "keep_recent_tasks": 2})
	if err != nil {
		t.Fatalf("Build(tight): %v", err)
	}
	firstOut, verdict, err := tightBundle.RequestHooks[0](ctx, payload)
	if err != nil || !verdict.IsAllow() {
		t.Fatalf("tight hook(1) = (%+v, %v), want allow", verdict, err)
	}
	secondOut, verdict, err := tightBundle.RequestHooks[0](ctx, payload)
	if err != nil || !verdict.IsAllow() {
		t.Fatalf("tight hook(2) = (%+v, %v), want allow", verdict, err)
	}
	if !reflect.DeepEqual(firstOut.Messages, secondOut.Messages) {
		t.Fatalf("folding is non-deterministic:\nfirst = %+v\nsecond = %+v", firstOut.Messages, secondOut.Messages)
	}
	if len(firstOut.Messages) != 6 {
		t.Fatalf("folded message count = %d, want 6 (1 history summary + 4 recent msgs + 1 in-flight): %+v", len(firstOut.Messages), firstOut.Messages)
	}
	joined := ""
	for _, m := range firstOut.Messages {
		joined += m.Content + "\n"
	}
	for _, secret := range []string{"_TAIL_SECRET_1", "_REPLY_SECRET_1", "_TAIL_SECRET_2", "_REPLY_SECRET_2"} {
		if strings.Contains(joined, secret) {
			t.Fatalf("folded messages still carry old text %q: %s", secret, joined)
		}
	}
	if !strings.Contains(firstOut.Messages[0].Content, "[folded]") {
		t.Fatalf("first folded message = %q, want [folded] history summary", firstOut.Messages[0].Content)
	}
	wantTail := []string{recentUser3, recentReply3, recentUser4, recentReply4, inFlight}
	for i, want := range wantTail {
		if got := firstOut.Messages[i+1].Content; got != want {
			t.Fatalf("message[%d] = %q, want %q", i+1, got, want)
		}
	}

	errReader := &stubFactReader{scanErr: errors.New("ledger unreadable")}
	errBundle, err := compress.NewModule().Build(ctx, plugin.ModuleEnv{
		AgentID:       addr.AgentID,
		ContextWindow: 150,
		Facts:         errReader,
	}, map[string]any{"compress_threshold": 0.5, "keep_recent_tasks": 2})
	if err != nil {
		t.Fatalf("Build(errReader): %v", err)
	}
	if _, _, hookErr := errBundle.RequestHooks[0](ctx, payload); hookErr == nil || !strings.Contains(hookErr.Error(), "ledger unreadable") {
		t.Fatalf("hook scan error = %v, want ledger unreadable", hookErr)
	}
}

// TestCompressRequestHookInMemoryFallbackFoldsOlderTurns checks folding when no ScopedFactReader is attached.
func TestCompressRequestHookInMemoryFallbackFoldsOlderTurns(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "bot", SessionID: "s-mem"}
	old1 := "MEM_OLD_1_" + strings.Repeat("x", 300) + "_MARKER_OLD_1"
	old2 := "MEM_OLD_2_" + strings.Repeat("y", 300) + "_MARKER_OLD_2"
	recent3 := "MEM_RECENT_3_USER"
	recent3Ans := "MEM_RECENT_3_ASSISTANT"
	recent4 := "MEM_RECENT_4_USER"
	recent4Ans := "MEM_RECENT_4_ASSISTANT"
	current := "MEM_IN_FLIGHT_USER"

	messages := []trpcmodel.Message{
		{Role: trpcmodel.RoleUser, Content: old1},
		{Role: trpcmodel.RoleAssistant, Content: "reply 1 " + strings.Repeat("z", 200)},
		{Role: trpcmodel.RoleUser, Content: old2},
		{Role: trpcmodel.RoleAssistant, Content: "reply 2 " + strings.Repeat("w", 200)},
		{Role: trpcmodel.RoleUser, Content: recent3},
		{Role: trpcmodel.RoleAssistant, Content: recent3Ans},
		{Role: trpcmodel.RoleUser, Content: recent4},
		{Role: trpcmodel.RoleAssistant, Content: recent4Ans},
		{Role: trpcmodel.RoleUser, Content: current},
	}
	payload := plugin.RequestPayload{
		Address:  addr,
		AgentID:  addr.AgentID,
		Messages: messages,
	}

	zeroBundle, err := compress.NewModule().Build(ctx, plugin.ModuleEnv{AgentID: addr.AgentID}, nil)
	if err != nil {
		t.Fatalf("Build(zero): %v", err)
	}
	zeroOut, verdict, err := zeroBundle.RequestHooks[0](ctx, payload)
	if err != nil || !verdict.IsAllow() || !reflect.DeepEqual(zeroOut.Messages, messages) {
		t.Fatalf("zero window hook = (%d msgs, %+v, %v), want unchanged", len(zeroOut.Messages), verdict, err)
	}

	bundle, err := compress.NewModule().Build(ctx, plugin.ModuleEnv{
		AgentID:       addr.AgentID,
		ContextWindow: 100,
	}, map[string]any{"compress_threshold": 0.5, "keep_recent_tasks": 2})
	if err != nil {
		t.Fatalf("Build(in-memory): %v", err)
	}
	out1, verdict, err := bundle.RequestHooks[0](ctx, payload)
	if err != nil || !verdict.IsAllow() {
		t.Fatalf("in-memory hook(1) = (%+v, %v), want allow", verdict, err)
	}
	out2, verdict, err := bundle.RequestHooks[0](ctx, payload)
	if err != nil || !verdict.IsAllow() {
		t.Fatalf("in-memory hook(2) = (%+v, %v), want allow", verdict, err)
	}
	if !reflect.DeepEqual(out1.Messages, out2.Messages) {
		t.Fatalf("in-memory fold non-deterministic: %+v vs %+v", out1.Messages, out2.Messages)
	}
	if len(out1.Messages) != 7 {
		t.Fatalf("in-memory folded message count = %d, want 7 (2 folded + 4 recent + 1 tail): %+v", len(out1.Messages), out1.Messages)
	}
	for i := range 2 {
		if !strings.HasPrefix(out1.Messages[i].Content, "[folded]") {
			t.Fatalf("folded turn[%d] = %q, want [folded] prefix", i, out1.Messages[i].Content)
		}
		if strings.Contains(out1.Messages[i].Content, "_MARKER_OLD_") {
			t.Fatalf("folded turn[%d] leaked old tail text: %q", i, out1.Messages[i].Content)
		}
	}
	wantTail := []string{recent3, recent3Ans, recent4, recent4Ans, current}
	for i, want := range wantTail {
		if got := out1.Messages[i+2].Content; got != want {
			t.Fatalf("message[%d] = %q, want %q", i+2, got, want)
		}
	}
}

// TestCompressRequestHookFoldsToolProcessDetailFromFacts verifies tool-bearing older turns fold while recent tool calls stay verbatim.
func TestCompressRequestHookFoldsToolProcessDetailFromFacts(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "bot", SessionID: "s-tools"}
	at := time.UnixMilli(1700000000000).UTC()
	oldArg := `{"payload":"` + strings.Repeat("p", 320) + `_OLD_TOOL_SECRET"}`
	recentCall := trpcmodel.ToolCall{
		ID: "call-recent",
		Function: trpcmodel.FunctionDefinitionParam{
			Name:      "lookup",
			Arguments: []byte(`{"id":"keep-me"}`),
		},
	}

	events := []event.Event{
		{
			Key:       "t1-in",
			Type:      event.TypeExternalInput,
			Timestamp: at,
			Owner:     addr,
			Meta:      map[string]string{event.MetaKeyEventSummary: "old tool turn"},
			Message:   trpcmodel.Message{Role: trpcmodel.RoleUser, Content: "run old tool"},
		},
		{
			Key:       "t1-plan",
			Type:      event.TypeThinkingPlan,
			Timestamp: at.Add(time.Second),
			Owner:     addr,
			Meta:      map[string]string{event.MetaKeyEventSummary: "old tool call"},
			Message: trpcmodel.Message{
				Role: trpcmodel.RoleAssistant,
				ToolCalls: []trpcmodel.ToolCall{{
					ID: "call-old",
					Function: trpcmodel.FunctionDefinitionParam{
						Name:      "heavy_op",
						Arguments: []byte(oldArg),
					},
				}},
			},
		},
		{
			Key:       "t1-cmd",
			Type:      event.TypeActionCommand,
			Timestamp: at.Add(2 * time.Second),
			Owner:     addr,
			Meta:      map[string]string{event.MetaKeyEventSummary: "old tool result"},
			Message:   trpcmodel.Message{Role: trpcmodel.RoleTool, ToolID: "call-old", ToolName: "heavy_op", Content: "result " + strings.Repeat("r", 320) + "_OLD_RES_SECRET"},
		},
		{
			Key:       "t1-out",
			Type:      event.TypeAgentOutput,
			Timestamp: at.Add(3 * time.Second),
			Owner:     addr,
			Meta:      map[string]string{event.MetaKeyEventSummary: "old turn done"},
			Message:   trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: "old turn complete"},
		},
		{
			Key:       "t2-in",
			Type:      event.TypeExternalInput,
			Timestamp: at.Add(4 * time.Second),
			Owner:     addr,
			Meta:      map[string]string{event.MetaKeyEventSummary: "recent tool turn"},
			Message:   trpcmodel.Message{Role: trpcmodel.RoleUser, Content: "run recent tool"},
		},
		{
			Key:       "t2-plan",
			Type:      event.TypeThinkingPlan,
			Timestamp: at.Add(5 * time.Second),
			Owner:     addr,
			Meta:      map[string]string{event.MetaKeyEventSummary: "recent tool call"},
			Message:   trpcmodel.Message{Role: trpcmodel.RoleAssistant, ToolCalls: []trpcmodel.ToolCall{recentCall}},
		},
		{
			Key:       "t2-cmd",
			Type:      event.TypeActionCommand,
			Timestamp: at.Add(6 * time.Second),
			Owner:     addr,
			Meta:      map[string]string{event.MetaKeyEventSummary: "recent tool result"},
			Message:   trpcmodel.Message{Role: trpcmodel.RoleTool, ToolID: "call-recent", ToolName: "lookup", Content: "recent tool payload"},
		},
		{
			Key:       "t2-out",
			Type:      event.TypeAgentOutput,
			Timestamp: at.Add(7 * time.Second),
			Owner:     addr,
			Meta:      map[string]string{event.MetaKeyEventSummary: "recent turn done"},
			Message:   trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: "recent turn complete"},
		},
	}

	facts := make([]plugin.CommittedFact, 0, len(events))
	msgs := make([]trpcmodel.Message, 0, len(events)+1)
	for i, evt := range events {
		facts = append(facts, committedFactOfEvent(t, int64(i+1), evt))
		msgs = append(msgs, evt.Message)
	}
	msgs = append(msgs, trpcmodel.Message{Role: trpcmodel.RoleUser, Content: "next question"})

	bundle, err := compress.NewModule().Build(ctx, plugin.ModuleEnv{
		AgentID:       addr.AgentID,
		ContextWindow: 150,
		Facts:         &stubFactReader{facts: facts},
	}, map[string]any{"compress_threshold": 0.5, "keep_recent_tasks": 1})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	out, verdict, err := bundle.RequestHooks[0](ctx, plugin.RequestPayload{
		Address:  addr,
		AgentID:  addr.AgentID,
		Messages: msgs,
	})
	if err != nil || !verdict.IsAllow() {
		t.Fatalf("hook = (%+v, %v), want allow", verdict, err)
	}
	for _, m := range out.Messages {
		if strings.Contains(m.Content, "_OLD_RES_SECRET") {
			t.Fatalf("folded messages leaked old tool result: %+v", out.Messages)
		}
		for _, tc := range m.ToolCalls {
			if strings.Contains(string(tc.Function.Arguments), "_OLD_TOOL_SECRET") {
				t.Fatalf("folded messages leaked old tool arguments: %+v", out.Messages)
			}
		}
	}
	foundRecentCall := false
	for _, m := range out.Messages {
		if len(m.ToolCalls) == 1 && m.ToolCalls[0].ID == "call-recent" && string(m.ToolCalls[0].Function.Arguments) == `{"id":"keep-me"}` {
			foundRecentCall = true
		}
	}
	if !foundRecentCall {
		t.Fatalf("recent tool call was not preserved verbatim: %+v", out.Messages)
	}
	if last := out.Messages[len(out.Messages)-1]; last.Role != trpcmodel.RoleUser || last.Content != "next question" {
		t.Fatalf("in-flight tail = %+v, want next question", last)
	}
}

// TestCompressHistorySummaryHardCapAndUTF8Safety verifies folded old summaries stay bounded and valid UTF-8 across many turns.
func TestCompressHistorySummaryHardCapAndUTF8Safety(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "bot", SessionID: "s-cap"}
	at := time.UnixMilli(1700000000000).UTC()

	// Fact-backed path: 40 turns with long Chinese summaries must cap history_summary within window share.
	var facts []plugin.CommittedFact
	var msgs []trpcmodel.Message
	for i := range 40 {
		uContent := strings.Repeat("历史问题中文内容验证", 12)
		aContent := strings.Repeat("历史回复中文内容验证", 12)
		uEvt := event.Event{
			Key:       event.EventID("u-" + strings.Repeat("0", 2) + string(rune('a'+(i%26))) + "-" + string(rune('A'+(i/26)))),
			Type:      event.TypeExternalInput,
			Timestamp: at.Add(time.Duration(i*2) * time.Second),
			Owner:     addr,
			Meta:      map[string]string{event.MetaKeyEventSummary: strings.Repeat("摘要中文测试", 14)},
			Message:   trpcmodel.Message{Role: trpcmodel.RoleUser, Content: uContent},
		}
		aEvt := event.Event{
			Key:       event.EventID("a-" + strings.Repeat("0", 2) + string(rune('a'+(i%26))) + "-" + string(rune('A'+(i/26)))),
			Type:      event.TypeAgentOutput,
			Timestamp: at.Add(time.Duration(i*2+1) * time.Second),
			Owner:     addr,
			Meta:      map[string]string{event.MetaKeyEventSummary: strings.Repeat("回复中文测试", 14)},
			Message:   trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: aContent},
		}
		facts = append(facts, committedFactOfEvent(t, int64(i*2+1), uEvt), committedFactOfEvent(t, int64(i*2+2), aEvt))
		msgs = append(msgs, uEvt.Message, aEvt.Message)
	}
	msgs = append(msgs, trpcmodel.Message{Role: trpcmodel.RoleUser, Content: "最新在途问题"})

	window := compress.FoldWindow{ContextWindow: 200, CompressThreshold: 0.5, KeepRecentTasks: 1}
	threshold := window.VolumeThresholdBytes()
	summaryCap := threshold * 3 / 4

	factBundle, err := compress.NewModule().Build(ctx, plugin.ModuleEnv{
		AgentID:       addr.AgentID,
		ContextWindow: window.ContextWindow,
		Facts:         &stubFactReader{facts: facts},
	}, map[string]any{"compress_threshold": window.CompressThreshold, "keep_recent_tasks": window.KeepRecentTasks})
	if err != nil {
		t.Fatalf("Build(fact cap): %v", err)
	}
	factOut, verdict, err := factBundle.RequestHooks[0](ctx, plugin.RequestPayload{
		Address:  addr,
		AgentID:  addr.AgentID,
		Messages: msgs,
	})
	if err != nil || !verdict.IsAllow() {
		t.Fatalf("fact hook = (%+v, %v), want allow", verdict, err)
	}
	first := factOut.Messages[0].Content
	if !strings.HasPrefix(first, "[folded]") {
		t.Fatalf("fact folded head = %q, want [folded] prefix", first)
	}
	if len(first) > summaryCap {
		t.Fatalf("fact history_summary bytes = %d, want <= %d: %q", len(first), summaryCap, first)
	}
	if !utf8.ValidString(first) || strings.ContainsRune(first, utf8.RuneError) {
		t.Fatalf("fact history_summary invalid UTF-8: %q", first)
	}
	if gotLast := factOut.Messages[len(factOut.Messages)-1].Content; gotLast != "最新在途问题" {
		t.Fatalf("fact in-flight tail lost: %q", gotLast)
	}

	memBundle, err := compress.NewModule().Build(ctx, plugin.ModuleEnv{
		AgentID:       addr.AgentID,
		ContextWindow: window.ContextWindow,
	}, map[string]any{"compress_threshold": window.CompressThreshold, "keep_recent_tasks": window.KeepRecentTasks})
	if err != nil {
		t.Fatalf("Build(mem cap): %v", err)
	}
	memOut, verdict, err := memBundle.RequestHooks[0](ctx, plugin.RequestPayload{
		Address:  addr,
		AgentID:  addr.AgentID,
		Messages: msgs,
	})
	if err != nil || !verdict.IsAllow() {
		t.Fatalf("mem hook = (%+v, %v), want allow", verdict, err)
	}
	foldedBytes := 0
	for _, m := range memOut.Messages {
		if strings.HasPrefix(m.Content, "[folded]") {
			foldedBytes += len(m.Content)
			if !utf8.ValidString(m.Content) || strings.ContainsRune(m.Content, utf8.RuneError) {
				t.Fatalf("in-memory folded message invalid UTF-8: %q", m.Content)
			}
		}
	}
	if foldedBytes == 0 || foldedBytes > summaryCap {
		t.Fatalf("in-memory folded bytes = %d, want in (0, %d]", foldedBytes, summaryCap)
	}
}

// TestCompressExtractInFlightTailMisalignedHistory verifies misaligned messages never drop or duplicate in-flight turns.
func TestCompressExtractInFlightTailMisalignedHistory(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "bot", SessionID: "s-misalign"}
	at := time.UnixMilli(1700000000000).UTC()

	events := []event.Event{
		{Key: "m-u1", Type: event.TypeExternalInput, Timestamp: at, Owner: addr, Meta: map[string]string{event.MetaKeyEventSummary: "turn 1"}, Message: trpcmodel.Message{Role: trpcmodel.RoleUser, Content: "OLD_1 " + strings.Repeat("a", 300)}},
		{Key: "m-a1", Type: event.TypeAgentOutput, Timestamp: at.Add(time.Second), Owner: addr, Meta: map[string]string{event.MetaKeyEventSummary: "reply 1"}, Message: trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: "REPLY_1 " + strings.Repeat("b", 300)}},
		{Key: "m-u2", Type: event.TypeExternalInput, Timestamp: at.Add(2 * time.Second), Owner: addr, Meta: map[string]string{event.MetaKeyEventSummary: "turn 2"}, Message: trpcmodel.Message{Role: trpcmodel.RoleUser, Content: "RECENT_2"}},
		{Key: "m-a2", Type: event.TypeAgentOutput, Timestamp: at.Add(3 * time.Second), Owner: addr, Meta: map[string]string{event.MetaKeyEventSummary: "reply 2"}, Message: trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: "REPLY_2"}},
	}
	facts := make([]plugin.CommittedFact, 0, len(events))
	for i, evt := range events {
		facts = append(facts, committedFactOfEvent(t, int64(i+1), evt))
	}
	bundle, err := compress.NewModule().Build(ctx, plugin.ModuleEnv{
		AgentID:       addr.AgentID,
		ContextWindow: 100,
		Facts:         &stubFactReader{facts: facts},
	}, map[string]any{"compress_threshold": 0.5, "keep_recent_tasks": 1})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	shifted := []trpcmodel.Message{
		{Role: trpcmodel.RoleUser, Content: "[folded] earlier turn"},
		{Role: trpcmodel.RoleUser, Content: "RECENT_2"},
		{Role: trpcmodel.RoleAssistant, Content: "REPLY_2"},
		{Role: trpcmodel.RoleUser, Content: "IN_FLIGHT_USER"},
		{Role: trpcmodel.RoleAssistant, ToolCalls: []trpcmodel.ToolCall{{ID: "c1", Function: trpcmodel.FunctionDefinitionParam{Name: "lookup", Arguments: []byte(`{}`)}}}},
		{Role: trpcmodel.RoleTool, ToolID: "c1", ToolName: "lookup", Content: "IN_FLIGHT_TOOL_RESULT"},
	}
	out, verdict, err := bundle.RequestHooks[0](ctx, plugin.RequestPayload{
		Address:  addr,
		AgentID:  addr.AgentID,
		Messages: shifted,
	})
	if err != nil || !verdict.IsAllow() {
		t.Fatalf("shifted hook = (%+v, %v), want allow", verdict, err)
	}
	var gotTail []string
	for _, m := range out.Messages[len(out.Messages)-3:] {
		if m.Content != "" {
			gotTail = append(gotTail, m.Content)
		} else if len(m.ToolCalls) == 1 {
			gotTail = append(gotTail, m.ToolCalls[0].Function.Name)
		}
	}
	wantTail := []string{"IN_FLIGHT_USER", "lookup", "IN_FLIGHT_TOOL_RESULT"}
	if !reflect.DeepEqual(gotTail, wantTail) {
		t.Fatalf("misaligned in-flight tail = %v, want %v (full=%+v)", gotTail, wantTail, out.Messages)
	}

	prepended := []trpcmodel.Message{
		{Role: trpcmodel.RoleUser, Content: "INJECTED_NOTE"},
		events[0].Message,
		events[1].Message,
		events[2].Message,
		events[3].Message,
		{Role: trpcmodel.RoleUser, Content: "ONLY_TAIL"},
	}
	out2, verdict, err := bundle.RequestHooks[0](ctx, plugin.RequestPayload{
		Address:  addr,
		AgentID:  addr.AgentID,
		Messages: prepended,
	})
	if err != nil || !verdict.IsAllow() {
		t.Fatalf("prepended hook = (%+v, %v), want allow", verdict, err)
	}
	reply2Count := 0
	for _, m := range out2.Messages {
		if m.Content == "REPLY_2" {
			reply2Count++
		}
	}
	if reply2Count != 1 {
		t.Fatalf("REPLY_2 appeared %d times after prepended alignment, want 1 (full=%+v)", reply2Count, out2.Messages)
	}
	if last := out2.Messages[len(out2.Messages)-1].Content; last != "ONLY_TAIL" {
		t.Fatalf("prepended tail = %q, want ONLY_TAIL", last)
	}
}
