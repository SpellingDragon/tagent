package agent

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
	trpclog "trpc.group/trpc-go/trpc-agent-go/log"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// invariantLoopAddress is the session address the invariants' drives run in.
var invariantLoopAddress = event.Address{AgentID: "agent-a", SessionID: "session-a"}

// invariantLoopOtherAddress is the neighbouring session address the invariants' drives never mix with.
var invariantLoopOtherAddress = event.Address{AgentID: "agent-a", SessionID: "session-b"}

// TestLoopDriveNotExported pins that no caller outside this package can start a turn beside the consumption loop.
func TestLoopDriveNotExported(t *testing.T) {
	if method, ok := reflect.TypeOf((*Loop)(nil)).MethodByName("Drive"); ok {
		t.Fatalf("Loop.%s is exported, want the drive folded into the unexported consumption face", method.Name)
	}
}

// TestLoopTurnInvariants pins the decision slot, the single reduction and the session-scoped request chain of one drive.
// - one session runs one effective model decision at a time, and the slot is free again once both drives ended
// - a model entry error reaches the same single reduction every stream does, and no second decision is minted
// - a production registered for a drive confirms its stop only after that drive really ended
// - one session's history and ready input never enter another session's request, and no drive writes into another session
func TestLoopTurnInvariants(t *testing.T) {
	ctx := context.Background()

	t.Run("one session runs one effective model decision at a time", func(t *testing.T) {
		behaviour := &invariantLoopModel{gate: make(chan struct{}), answer: "answer-a"}
		loop, _, slots := invariantLoop(t, behaviour)
		results := make(chan invariantLoopResult, 2)
		drive := func(invocation event.InvocationID) {
			turn, err := loop.drive(ctx, Invocation{
				InvocationID: invocation,
				Address:      invariantLoopAddress,
				Instance:     "instance-a",
				Ready: []event.Event{{
					Key:     event.EventID(string(invocation) + "-event"),
					Message: model.Message{Role: model.RoleUser, Content: string(invocation)},
				}},
			})
			results <- invariantLoopResult{turn: turn, err: err}
		}
		go drive("invocation-1")
		invariantAwait(t, func() bool { return behaviour.inFlightCount() == 1 })
		if err := slots.Occupy(invariantLoopAddress, "instance-a", "probe-invocation", "probe-decision"); !errors.Is(err, state.ErrSlotHeld) {
			t.Fatalf("occupy probe while one drive is in flight = %v, want ErrSlotHeld", err)
		}
		go drive("invocation-2")
		time.Sleep(20 * time.Millisecond)
		if got := behaviour.peakCount(); got != 1 {
			t.Fatalf("model decisions in flight at once = %d, want the session's single slot respected", got)
		}
		close(behaviour.gate)
		for i := 0; i < 2; i++ {
			select {
			case out := <-results:
				if out.err != nil {
					t.Fatalf("drive %d ended with %v, want a completed turn", i, out.err)
				}
				if out.turn.Terminal != model.KindCompleted || out.turn.DecisionCount != 1 {
					t.Fatalf("turn %d = (%v, %d decisions), want one completed decision", i, out.turn.Terminal, out.turn.DecisionCount)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("a drive did not end after the queued decision was let through")
			}
		}
		if got := behaviour.peakCount(); got != 1 {
			t.Fatalf("model decisions in flight at once = %d, want never two beside one slot", got)
		}
		if err := slots.Occupy(invariantLoopAddress, "instance-a", "probe-after", "probe-decision"); err != nil {
			t.Fatalf("occupy probe after both drives ended = %v, want slot vacated", err)
		}
		_ = slots.Vacate(invariantLoopAddress, "instance-a", "probe-after")
	})

	t.Run("a model entry error reaches the same single reduction every stream does", func(t *testing.T) {
		behaviour := newInvariantLoopModel("", errors.New("agent: the model entry refused the request"))
		var reqMu sync.Mutex
		var seenReqs []plugin.RequestPayload
		var seenObs []plugin.FactObservation
		flow, err := plugin.NewFlow(plugin.Bundle{
			Name: "loop-invariant-test",
			RequestHooks: []plugin.RequestHook{
				func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
					reqMu.Lock()
					seenReqs = append(seenReqs, in)
					reqMu.Unlock()
					return in, plugin.Allow(), nil
				},
			},
			FactObservers: []plugin.FactObserver{
				func(_ context.Context, fact plugin.FactObservation) error {
					reqMu.Lock()
					seenObs = append(seenObs, fact)
					reqMu.Unlock()
					return nil
				},
			},
		})
		if err != nil {
			t.Fatalf("NewFlow: %v", err)
		}
		loop, _, _ := invariantLoopWithFlow(t, behaviour, flow)
		loop.SetFactCommitter(factCommitterOf(func(evt event.Event) (event.EventID, error) {
			if evt.Key == "" {
				evt.Key = "fact-" + event.EventID(evt.Type)
			}
			return evt.Key, nil
		}))
		turn, err := loop.drive(ctx, Invocation{
			InvocationID: "invocation-1",
			Address:      invariantLoopAddress,
			Instance:     "instance-a",
			Ready: []event.Event{{
				Key:       "event-1",
				EpisodeID: "episode-1",
				Message:   model.Message{Role: model.RoleUser, Content: "hello"},
			}},
		})
		if err != nil {
			t.Fatalf("drive beside a refused model entry = %v, want the refusal reduced", err)
		}
		if turn.Terminal != model.KindFailed {
			t.Fatalf("terminal beside a refused model entry = %v, want %v", turn.Terminal, model.KindFailed)
		}
		if turn.DecisionCount != 1 {
			t.Fatalf("decisions beside a refused model entry = %d, want the one attempt", turn.DecisionCount)
		}
		reqMu.Lock()
		gotReqs := append([]plugin.RequestPayload(nil), seenReqs...)
		gotObs := append([]plugin.FactObservation(nil), seenObs...)
		reqMu.Unlock()
		if len(gotReqs) != 1 {
			t.Fatalf("request hooks observed = %d, want 1", len(gotReqs))
		}
		if gotReqs[0].Meta["model"] != "loop-model" || gotReqs[0].Meta["prompt_version"] != "v1" {
			t.Fatalf("request hook meta = %+v, want model=loop-model and prompt_version=v1", gotReqs[0].Meta)
		}
		foundFailedOutput := false
		for _, obs := range gotObs {
			if obs.Record.Type == event.TypeAgentOutput && obs.DecisionID != "" && obs.Record.Meta[outputMetaTerminal] == model.KindFailed.String() {
				foundFailedOutput = true
			}
		}
		if !foundFailedOutput {
			t.Fatalf("fact observations = %+v, want failed agent output observation with decision id", gotObs)
		}
	})

	t.Run("an intermediate decision's outcome stays observable through standard request and fact hooks", func(t *testing.T) {
		script := newClosingRoundScript(
			closingRoundStep{calls: []model.ToolCall{closingRoundCall("call-1", "echo-a")}},
			closingRoundStep{answer: "delivered"},
		)
		var reqMu sync.Mutex
		var seenReqs []plugin.RequestPayload
		var seenObs []plugin.FactObservation
		flow, err := plugin.NewFlow(plugin.Bundle{
			Name: "loop-invariant-test",
			RequestHooks: []plugin.RequestHook{
				func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
					reqMu.Lock()
					seenReqs = append(seenReqs, in)
					reqMu.Unlock()
					return in, plugin.Allow(), nil
				},
			},
			FactObservers: []plugin.FactObserver{
				func(_ context.Context, fact plugin.FactObservation) error {
					reqMu.Lock()
					seenObs = append(seenObs, fact)
					reqMu.Unlock()
					return nil
				},
			},
		})
		if err != nil {
			t.Fatalf("NewFlow: %v", err)
		}
		bindings := testBindings(t, map[event.AgentID]state.AgentBinding{
			"agent-a": {Model: script, PromptSource: state.PromptSource{Version: "v1"}, Flow: flow},
		})
		loop := NewLoop(bindings, state.NewOccupancy(), "instance-a")
		history := newInvariantLoopHistory()
		marks := &closingRoundMarks{}
		loop.SetChain(history)
		loop.SetRequestFace(marks.face)
		loop.SetFactCommitter(factCommitterOf(history.commit))
		turn, err := loop.drive(ctx, Invocation{
			InvocationID: "invocation-1",
			Address:      closingRoundAddress,
			Instance:     "instance-a",
			Ready: []event.Event{{
				Key:       "event-1",
				EpisodeID: "episode-1",
				Message:   model.Message{Role: model.RoleUser, Content: "start"},
			}},
		})
		if err != nil {
			t.Fatalf("drive over a tool round and its answer = %v, want both decisions run", err)
		}
		if turn.DecisionCount != 2 || turn.Terminal != model.KindCompleted {
			t.Fatalf("turn = (%v, %d decisions), want the tool round beside the answering one", turn.Terminal, turn.DecisionCount)
		}
		reqMu.Lock()
		gotReqs := append([]plugin.RequestPayload(nil), seenReqs...)
		gotObs := append([]plugin.FactObservation(nil), seenObs...)
		reqMu.Unlock()
		if len(gotReqs) != 2 {
			t.Fatalf("request hooks observed = %d, want 2 (one per decision)", len(gotReqs))
		}
		decisionIDs := map[event.DecisionID]bool{}
		for _, obs := range gotObs {
			if obs.DecisionID != "" {
				decisionIDs[obs.DecisionID] = true
			}
		}
		if len(decisionIDs) != 2 {
			t.Fatalf("observed distinct decisions = %v, want 2", decisionIDs)
		}
		if !chainCarries(history.SessionFacts(closingRoundAddress), "delivered") {
			t.Fatalf("committed chain = %+v, want the last decision's answer kept as the drive's word", history.SessionFacts(closingRoundAddress))
		}
	})

	t.Run("a drive in flight keeps its writer registered until that drive ended", func(t *testing.T) {
		behaviour := &invariantLoopModel{gate: make(chan struct{})}
		loop, _, _ := invariantLoop(t, behaviour)
		done := make(chan invariantLoopResult, 1)
		go func() {
			turn, err := loop.drive(ctx, Invocation{
				InvocationID: "invocation-1",
				Address:      invariantLoopAddress,
				Instance:     "instance-a",
				Ready: []event.Event{{
					Key:     "event-1",
					Message: model.Message{Role: model.RoleUser, Content: "hello"},
				}},
			})
			done <- invariantLoopResult{turn: turn, err: err}
		}()
		invariantAwait(t, func() bool { return behaviour.inFlightCount() == 1 })
		if stopped, open := loop.stopped(); stopped || len(open) == 0 {
			t.Fatalf("writers beside a drive in flight = (%v, %v), want the drive registered as one that has not stopped", stopped, open)
		}
		close(behaviour.gate)
		select {
		case out := <-done:
			if out.err != nil {
				t.Fatalf("drive ended with %v, want a completed turn", out.err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the drive did not end after the model stream was let through")
		}
		if stopped, open := loop.stopped(); !stopped {
			t.Fatalf("writers left open after the drive ended = %v, want every writer stopped", open)
		}
	})

	t.Run("one session's history and ready input never enter another session's request", func(t *testing.T) {
		behaviour := newInvariantLoopModel("answer-b", nil)
		loop, _, _ := invariantLoop(t, behaviour)
		history := newInvariantLoopHistory()
		history.land(event.Event{
			Key: "alpha-1", Type: event.TypeExternalInput, Timestamp: time.Now(),
			Owner: invariantLoopAddress, Source: invariantLoopAddress, Target: invariantLoopAddress,
			Message: model.Message{Role: model.RoleUser, Content: "alpha"},
		})
		loop.SetChain(history)
		loop.SetFactCommitter(factCommitterOf(history.commit))
		chains := &invariantLoopChains{}
		loop.SetRequestFace(chains.face)
		turn, err := loop.drive(ctx, Invocation{
			InvocationID: "invocation-b",
			Address:      invariantLoopOtherAddress,
			Instance:     "instance-a",
			Ready: []event.Event{{
				Key:     "event-b",
				Message: model.Message{Role: model.RoleUser, Content: "beta"},
			}},
		})
		if err != nil || turn.Terminal != model.KindCompleted {
			t.Fatalf("drive of the neighbouring session = (%v, %v), want a completed turn", turn.Terminal, err)
		}
		if got := chains.recorded(); len(got) != 1 || got[0] != "session-b" {
			t.Fatalf("request chains of the drive = %v, want the one session it runs in", got)
		}
		sent := behaviour.requestMessages()
		if len(sent) != 1 {
			t.Fatalf("requests sent by the drive = %d, want one", len(sent))
		}
		if invariantCarries(sent[0], "alpha") {
			t.Fatalf("request of the neighbouring session carries another session's history: %+v", sent[0])
		}
		if !invariantCarries(sent[0], "beta") {
			t.Fatalf("request of the neighbouring session carries no ready input: %+v", sent[0])
		}
		if !invariantCarries(sent[0], "prefix-session-b") {
			t.Fatalf("request of the neighbouring session carries no prefix of its own chain: %+v", sent[0])
		}
		if got := history.SessionFacts(invariantLoopAddress); len(got) != 1 || chainCarries(got, "answer-b") {
			t.Fatalf("facts of the first session = %+v, want its own event alone", got)
		}
		if got := history.SessionFacts(invariantLoopOtherAddress); len(got) != 1 || chainCarries(got, "alpha") {
			t.Fatalf("facts of the driven session = %+v, want its own output fact alone", got)
		}
	})
}

// invariantLoopResult is one finished drive as the goroutine hands it back.
type invariantLoopResult struct {
	turn Turn
	err  error
}

// invariantLoopModel is the model of the invariants: it streams one answer and may hold every call at a gate.
type invariantLoopModel struct {
	mu       sync.Mutex
	gate     chan struct{}
	fail     error
	answer   string
	inFlight int
	peak     int
	requests [][]model.Message
}

// newInvariantLoopModel returns a model answering at once with the answer named, or refusing the entry.
func newInvariantLoopModel(answer string, fail error) *invariantLoopModel {
	gate := make(chan struct{})
	close(gate)
	return &invariantLoopModel{gate: gate, answer: answer, fail: fail}
}

// GenerateContent holds the call at the gate and then streams its one answer.
func (m *invariantLoopModel) GenerateContent(ctx context.Context, req *model.Request) (<-chan *model.Response, error) {
	m.mu.Lock()
	m.inFlight++
	if m.inFlight > m.peak {
		m.peak = m.inFlight
	}
	m.requests = append(m.requests, append([]model.Message(nil), req.Messages...))
	m.mu.Unlock()
	select {
	case <-m.gate:
	case <-ctx.Done():
	}
	m.mu.Lock()
	m.inFlight--
	m.mu.Unlock()
	if m.fail != nil {
		return nil, m.fail
	}
	ch := make(chan *model.Response, 1)
	ch <- &model.Response{
		Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: m.answer}}},
		Done:    true,
	}
	close(ch)
	return ch, nil
}

// Info reports the model descriptor.
func (m *invariantLoopModel) Info() model.Info { return model.Info{Name: "loop-model"} }

// inFlightCount reports how many calls are inside the model right now.
func (m *invariantLoopModel) inFlightCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.inFlight
}

// peakCount reports the largest number of calls the model saw at once.
func (m *invariantLoopModel) peakCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.peak
}

// requestMessages reports the message set of every request the model was handed.
func (m *invariantLoopModel) requestMessages() [][]model.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([][]model.Message(nil), m.requests...)
}

// invariantLoopChains records the request chain each assembled request ran under.
type invariantLoopChains struct {
	mu     sync.Mutex
	chains []event.SessionID
}

// face assembles one prefix naming the chain it was asked for.
func (c *invariantLoopChains) face(_ context.Context, boundary RequestBoundary) (BoundaryView, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.chains = append(c.chains, boundary.Chain.Address.SessionID)
	return BoundaryView{Messages: []model.Message{{
		Role:    model.RoleSystem,
		Content: "prefix-" + string(boundary.Chain.Address.SessionID),
	}}}, nil
}

// recorded reports the chains the assembled requests ran under, in order.
func (c *invariantLoopChains) recorded() []event.SessionID {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]event.SessionID(nil), c.chains...)
}

// invariantLoopHistory keeps one idempotent causal fact chain per session address
// and exposes both SessionFacts and point lookup SessionFact.
type invariantLoopHistory struct {
	mu      sync.Mutex
	seq     int
	facts   map[event.SessionID][]event.Event
	byKey   map[event.SessionID]map[event.EventID]event.Event
	scans   int
	lookups int
}

// newInvariantLoopHistory returns an empty session fact chain store.
func newInvariantLoopHistory() *invariantLoopHistory {
	return &invariantLoopHistory{
		facts: map[event.SessionID][]event.Event{},
		byKey: map[event.SessionID]map[event.EventID]event.Event{},
	}
}

// SessionFacts reports the fact chain accumulated for one session, as a copy.
func (h *invariantLoopHistory) SessionFacts(addr event.Address) []event.Event {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.scans++
	return append([]event.Event(nil), h.facts[addr.SessionID]...)
}

// SessionFact looks up a single fact by id without scanning SessionFacts.
func (h *invariantLoopHistory) SessionFact(addr event.Address, id event.EventID) (event.Event, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lookups++
	evt, ok := h.byKey[addr.SessionID][id]
	return evt, ok
}

// resetCounts clears scan and point-lookup counters.
func (h *invariantLoopHistory) resetCounts() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.scans = 0
	h.lookups = 0
}

// counts reports the recorded SessionFacts scans and SessionFact point lookups.
func (h *invariantLoopHistory) counts() (scans, lookups int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.scans, h.lookups
}

// commit idempotently appends evt under its key (minting one if empty).
func (h *invariantLoopHistory) commit(evt event.Event) (event.EventID, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if evt.Key == "" {
		h.seq++
		evt.Key = event.EventID(fmt.Sprintf("%s#fact-%d", evt.Owner.SessionID, h.seq))
	}
	h.landLocked(evt)
	return evt.Key, nil
}

// land commits one fact idempotently into the chain of its session.
func (h *invariantLoopHistory) land(evt event.Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.landLocked(evt)
}

func (h *invariantLoopHistory) landLocked(evt event.Event) {
	sess := evt.Owner.SessionID
	if h.byKey[sess] == nil {
		h.byKey[sess] = map[event.EventID]event.Event{}
	}
	if evt.Key != "" {
		if _, exists := h.byKey[sess][evt.Key]; exists {
			return
		}
		h.byKey[sess][evt.Key] = evt
	}
	h.facts[sess] = append(h.facts[sess], evt)
}

// invariantLoop returns one loop over one held generation and one empty occupancy ledger.
func invariantLoop(t *testing.T, serving model.Model) (*Loop, *state.Bindings, *state.Occupancy) {
	t.Helper()
	return invariantLoopWithFlow(t, serving, nil)
}

// invariantLoopWithFlow returns one loop over one held generation, optional flow and one empty occupancy ledger.
func invariantLoopWithFlow(t *testing.T, serving model.Model, flow *plugin.Flow) (*Loop, *state.Bindings, *state.Occupancy) {
	t.Helper()
	bindings := testBindings(t, map[event.AgentID]state.AgentBinding{
		"agent-a": {Model: serving, PromptSource: state.PromptSource{Version: "v1"}, Flow: flow},
	})
	slots := state.NewOccupancy()
	return NewLoop(bindings, slots, "instance-a"), bindings, slots
}

// testBindings builds a static binding table for the agent tests.
func testBindings(t *testing.T, entries map[event.AgentID]state.AgentBinding) *state.Bindings {
	t.Helper()
	bindings, err := state.NewBindings(entries)
	if err != nil {
		t.Fatalf("build bindings: %v", err)
	}
	return bindings
}

// placeholderBindings returns a non-empty binding table for tests that always
// carry an explicit delegated binding.
func placeholderBindings(t *testing.T) *state.Bindings {
	t.Helper()
	return testBindings(t, map[event.AgentID]state.AgentBinding{
		"placeholder": {Model: newInvariantLoopModel("", nil)},
	})
}

// invariantAwait waits for one expected state to arrive before a bounded deadline.
func invariantAwait(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("the expected state did not arrive before the deadline")
}

// consumerLog records the consumer lines one drive rendered: the DEBUG and INFO
// levels the observation writes, and no other level.
type consumerLog struct {
	trpclog.Logger
	mu         sync.Mutex
	lines      []string
	panicsLeft int
}

// take records one rendered line or refuses it by panicking.
func (l *consumerLog) take(level, text string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.panicsLeft > 0 {
		l.panicsLeft--
		panic("the logger refused the write")
	}
	l.lines = append(l.lines, level+": "+text)
}

// Debugf records one formatted debug line.
func (l *consumerLog) Debugf(format string, args ...any) {
	l.take("debug", fmt.Sprintf(format, args...))
}

// Infof records one formatted info line.
func (l *consumerLog) Infof(format string, args ...any) {
	l.take("info", fmt.Sprintf(format, args...))
}

// at reports the lines taken at the named level.
func (l *consumerLog) at(level string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, line := range l.lines {
		if strings.HasPrefix(line, level+": ") {
			out = append(out, line)
		}
	}
	return out
}

// mentions reports whether one line at the level carries every fragment.
func (l *consumerLog) mentions(level string, fragments ...string) bool {
	for _, line := range l.at(level) {
		holds := true
		for _, fragment := range fragments {
			if !strings.Contains(line, fragment) {
				holds = false
			}
		}
		if holds {
			return true
		}
	}
	return false
}

// watchConsumerLog points the consumer observation at the given logger for the
// duration of one check.
func watchConsumerLog(tb testing.TB, logger trpclog.Logger) {
	tb.Helper()
	restore := swapFrameworkLogger(logger)
	tb.Cleanup(restore)
}

// TestConsumerObservation checks the consumer face of the observation bypass.
// - one drive renders a start line carrying the address and the ready count, and an end line carrying the decision count and the terminal
// - every decision the drive consumes renders one line carrying its terminal and the number of calls the decision admitted
// - the consumer face writes nothing at INFO, so the bounded stream stays with turn boundaries and model requests
// - a logger that fails does not end the drive
func TestConsumerObservation(t *testing.T) {
	ctx := context.Background()

	t.Run("one drive renders its start, its decision and its end", func(t *testing.T) {
		logger := &consumerLog{}
		watchConsumerLog(t, logger)
		loop, _, _ := invariantLoop(t, newInvariantLoopModel("answer-a", nil))

		turn, err := loop.drive(ctx, Invocation{
			InvocationID: "invocation-1",
			Address:      invariantLoopAddress,
			Instance:     "instance-a",
			Ready: []event.Event{{
				Key:     "event-1",
				Message: model.Message{Role: model.RoleUser, Content: "hello"},
			}},
		})

		if err != nil {
			t.Fatalf("drive = %v, want a completed turn", err)
		}
		if !logger.mentions("debug", "consumer drive start", "agent=agent-a", "session=session-a", "invocation=invocation-1", "ready=1") {
			t.Fatalf("debug lines = %v, want the start line of the drive's own invocation", logger.at("debug"))
		}
		if !logger.mentions("debug", "consumer decision", "invocation=invocation-1", "terminal=completed", "calls=0", "closing=false") {
			t.Fatalf("debug lines = %v, want the decision line of the one answer", logger.at("debug"))
		}
		if !logger.mentions("debug", "consumer drive end", "invocation=invocation-1", "decisions=1", "terminal=completed", "failed=false") {
			t.Fatalf("debug lines = %v, want the end line of the drive", logger.at("debug"))
		}
		if lines := logger.at("debug"); len(lines) < 3 {
			t.Fatalf("debug lines = %v, want drive start, decision, and drive end", lines)
		}
		if lines := logger.at("info"); len(lines) != 1 || !logger.mentions("info", "model response", "terminal=completed") {
			t.Fatalf("info lines = %v, want the one bounded model-response line and no consumer line above DEBUG", lines)
		}
		if turn.Terminal != model.KindCompleted {
			t.Fatalf("terminal = %v, want the completed turn of the one answer", turn.Terminal)
		}
	})

	t.Run("a failed decision is named in the lines of its drive", func(t *testing.T) {
		logger := &consumerLog{}
		watchConsumerLog(t, logger)
		loop, _, _ := invariantLoop(t, newInvariantLoopModel("", errors.New("agent: the model entry refused the request")))

		if _, err := loop.drive(ctx, Invocation{
			InvocationID: "invocation-2",
			Address:      invariantLoopAddress,
			Instance:     "instance-a",
			Ready: []event.Event{{
				Key:     "event-2",
				Message: model.Message{Role: model.RoleUser, Content: "hello"},
			}},
		}); err != nil {
			t.Fatalf("drive beside a refused model entry = %v, want the refusal reduced", err)
		}

		if !logger.mentions("debug", "consumer decision", "invocation=invocation-2", "terminal=failed") {
			t.Fatalf("debug lines = %v, want the failed terminal named in the decision line", logger.at("debug"))
		}
		if !logger.mentions("debug", "consumer drive end", "invocation=invocation-2", "terminal=failed", "failed=false") {
			t.Fatalf("debug lines = %v, want the reduced terminal beside a drive that itself ended", logger.at("debug"))
		}
	})

	t.Run("a logger that fails does not end the drive", func(t *testing.T) {
		watchConsumerLog(t, &consumerLog{panicsLeft: 3})
		loop, _, _ := invariantLoop(t, newInvariantLoopModel("answer-c", nil))

		turn, err := loop.drive(ctx, Invocation{
			InvocationID: "invocation-3",
			Address:      invariantLoopAddress,
			Instance:     "instance-a",
			Ready: []event.Event{{
				Key:     "event-3",
				Message: model.Message{Role: model.RoleUser, Content: "hello"},
			}},
		})

		if err != nil || turn.Terminal != model.KindCompleted || turn.DecisionCount != 1 {
			t.Fatalf("drive through a failing logger = (%v, %d decisions, %v), want the one completed decision", turn.Terminal, turn.DecisionCount, err)
		}
	})
}

// invariantCarries reports whether one message set carries the content named.
func invariantCarries(msgs []model.Message, content string) bool {
	for _, msg := range msgs {
		if msg.Content == content {
			return true
		}
	}
	return false
}

// scriptedReflowModel serves scripted outcomes or errors while capturing every request.
type scriptedReflowModel struct {
	mu       sync.Mutex
	steps    []func(*model.Request) (<-chan *model.Response, error)
	requests [][]model.Message
}

func (m *scriptedReflowModel) Info() model.Info { return model.Info{Name: "reflow-model"} }

func (m *scriptedReflowModel) GenerateContent(_ context.Context, req *model.Request) (<-chan *model.Response, error) {
	m.mu.Lock()
	m.requests = append(m.requests, append([]model.Message(nil), req.Messages...))
	var step func(*model.Request) (<-chan *model.Response, error)
	if len(m.steps) > 0 {
		step = m.steps[0]
		m.steps = m.steps[1:]
	}
	m.mu.Unlock()
	if step == nil {
		return nil, errors.New("unexpected model call")
	}
	return step(req)
}

func (m *scriptedReflowModel) enqueue(fn func(*model.Request) (<-chan *model.Response, error)) {
	m.mu.Lock()
	m.steps = append(m.steps, fn)
	m.mu.Unlock()
}

func (m *scriptedReflowModel) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.requests)
}

func (m *scriptedReflowModel) requestAt(i int) []model.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]model.Message(nil), m.requests[i]...)
}

func streamReply(msg model.Message) (<-chan *model.Response, error) {
	ch := make(chan *model.Response, 1)
	ch <- &model.Response{Choices: []model.Choice{{Message: msg}}, Done: true}
	close(ch)
	return ch, nil
}

func countMessageSubstring(msgs []model.Message, sub string) int {
	total := 0
	for _, msg := range msgs {
		total += strings.Count(msg.Content, sub)
	}
	return total
}

// TestAsyncDispatchReturnsNonBlockingAndReflowTwoPhase verifies:
//   - async tool admission returns non-blockingly (<500ms) and vacates the slot
//   - reflow stage 1 commit failure aborts reflow and leaves the task unconsumed
//   - model KindFailed (HTTP 500) after stage 1 leaves TaskConsumed unwritten and stops the pass
//   - commitOutput failure leaves TaskConsumed unwritten
//   - retry success consumes the task, carrying SUBAGENT_SECRET_42 once, and replay keeps it
func TestAsyncDispatchReturnsNonBlockingAndReflowTwoPhase(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	addr := event.Address{AgentID: "agent-a", SessionID: "async-two-phase"}
	const taskID = event.TaskID("task-secret-42")
	const secret = "SUBAGENT_SECRET_42"

	tool := &asyncAdmitTool{taskID: taskID}
	serving := &scriptedReflowModel{}
	serving.enqueue(func(*model.Request) (<-chan *model.Response, error) {
		return streamReply(model.Message{
			Role:      model.RoleAssistant,
			ToolCalls: []model.ToolCall{closingRoundCall("call-async-1", backflowNestedCallToolName)},
		})
	})
	serving.enqueue(func(*model.Request) (<-chan *model.Response, error) {
		return streamReply(model.Message{Role: model.RoleAssistant, Content: "delegated"})
	})

	bindings := testBindings(t, map[event.AgentID]state.AgentBinding{
		"agent-a": {Model: serving, Tools: []trpctool.Tool{tool}, PromptSource: state.PromptSource{Version: "v1"}},
	})
	slots := state.NewOccupancy()
	loop := NewLoop(bindings, slots, "inst-two-phase")
	chain := newInvariantLoopHistory()
	loop.SetChain(chain)

	var gateMu sync.Mutex
	failReflow := false
	failOutput := false
	loop.SetFactCommitter(factCommitterOf(func(evt event.Event) (event.EventID, error) {
		gateMu.Lock()
		fr, fo := failReflow, failOutput
		gateMu.Unlock()
		if fr && evt.Type == event.TypeFeedback && evt.Meta[event.MetaKeyTriggerSource] == "task" {
			return "", errors.New("reflow commit failed")
		}
		if fo && evt.Type == event.TypeAgentOutput {
			return "", errors.New("output commit failed")
		}
		return chain.commit(evt)
	}))

	registry := task.NewMemoryRegistry()
	ledger := NewLedgerTasks(registry, task.NewMemoryAdmission(), func(_ context.Context, scope event.Address, id event.EventID, factType string, body []byte) (plugin.CommittedFact, error) {
		key, err := chain.commit(event.Event{
			Key:       id,
			Type:      factType,
			Timestamp: time.Now(),
			Owner:     scope,
			Source:    scope,
			Target:    scope,
		})
		if err != nil {
			return plugin.CommittedFact{}, err
		}
		return plugin.CommittedFact{ID: key, Type: factType, Body: body, Timestamp: time.Now()}, nil
	})
	loop.SetTaskLedger(ledger)

	var ansMu sync.Mutex
	var answers []SegmentAnswer
	notify := make(chan SegmentAnswer, 8)
	consumers := NewConsumers(loop, ctx, func(_ context.Context, _ event.Address, ans SegmentAnswer) {
		ansMu.Lock()
		answers = append(answers, ans)
		ansMu.Unlock()
		notify <- ans
	})
	t.Cleanup(func() { stopConsumersAndJoin(consumers) })
	loop.SetConsumers(consumers)

	waitNextAnswer := func() SegmentAnswer {
		t.Helper()
		select {
		case ans := <-notify:
			return ans
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for segment answer")
			return SegmentAnswer{}
		}
	}

	if _, err := ledger.Admit(ctx, task.Spec{TaskID: taskID, CallID: "call-async-1", Source: addr, Target: addr}); err != nil {
		t.Fatalf("Admit: %v", err)
	}
	chain.land(event.Event{
		Key: "u-1", Type: event.TypeExternalInput, Timestamp: time.Now(),
		Owner: addr, Source: addr, Target: addr,
		Message: model.Message{Role: model.RoleUser, Content: "run subagent"},
	})
	started := time.Now()
	c := consumers.Ensure(addr)
	c.Wake()
	firstAns := waitNextAnswer()
	elapsed := time.Since(started)
	if firstAns.Err != nil || firstAns.Turn.Terminal != model.KindCompleted || firstAns.Turn.DecisionCount != 2 {
		t.Fatalf("parent turn = (%+v, %v), want 2-decision completed turn", firstAns.Turn, firstAns.Err)
	}
	if elapsed >= 500*time.Millisecond {
		t.Fatalf("parent async dispatch blocked for %v, want <500ms", elapsed)
	}
	if err := slots.Occupy(addr, "inst-two-phase", "probe", "d-probe"); err != nil {
		t.Fatalf("slot still held after non-blocking return: %v", err)
	}
	_ = slots.Vacate(addr, "inst-two-phase", "probe")

	gateMu.Lock()
	failReflow = true
	gateMu.Unlock()
	if err := ledger.Settle(ctx, addr, taskID, task.StatusSettled, secret, "res-secret"); err != nil {
		t.Fatalf("Settle: %v", err)
	}
	c.Wake()
	awaitResting(t, c)
	if pending := ledger.PendingReflow(addr); len(pending) != 1 || pending[0].TaskID != taskID {
		t.Fatalf("PendingReflow after stage-1 failure = %+v, want [%s]", pending, taskID)
	}
	if got := serving.callCount(); got != 2 {
		t.Fatalf("model calls after stage-1 failure = %d, want unchanged 2", got)
	}

	gateMu.Lock()
	failReflow = false
	gateMu.Unlock()
	serving.enqueue(func(*model.Request) (<-chan *model.Response, error) {
		return nil, errors.New("http 500 upstream failure")
	})
	c.Wake()
	failAns := waitNextAnswer()
	if failAns.Err != nil || failAns.Turn.Terminal != model.KindFailed {
		t.Fatalf("500 turn = (%+v, %v), want KindFailed", failAns.Turn, failAns.Err)
	}
	if pending := ledger.PendingReflow(addr); len(pending) != 1 || pending[0].TaskID != taskID {
		t.Fatalf("PendingReflow after KindFailed = %+v, want [%s]", pending, taskID)
	}
	if got := serving.callCount(); got != 3 {
		t.Fatalf("model calls after KindFailed = %d, want 3 (no tight retry loop)", got)
	}
	if got := countMessageSubstring(serving.requestAt(2), secret); got != 1 {
		t.Fatalf("call 3 secret occurrences = %d, want 1", got)
	}
	awaitResting(t, c)
	var outputsAfterFailedReflow int
	for _, evt := range chain.SessionFacts(addr) {
		if evt.Type == event.TypeAgentOutput {
			outputsAfterFailedReflow++
		}
	}
	if outputsAfterFailedReflow != 1 {
		t.Fatalf("agent_output count after failed reflow = %d, want unchanged 1 (no empty closing output on failed reflow)", outputsAfterFailedReflow)
	}

	if evt, found := chain.SessionFact(addr, event.EventID("task-reflow-"+string(taskID))); !found || evt.Type != event.TypeFeedback || !strings.Contains(evt.Message.Content, secret) {
		t.Fatalf("reflow fact = (%+v, %v), want TypeFeedback carrying %s", evt, found, secret)
	}

	gateMu.Lock()
	failOutput = true
	gateMu.Unlock()
	serving.enqueue(func(*model.Request) (<-chan *model.Response, error) {
		return streamReply(model.Message{Role: model.RoleAssistant, Content: "recovered-output-fail"})
	})
	c.Wake()
	outFailAns := waitNextAnswer()
	if outFailAns.Err == nil {
		t.Fatal("expected commitOutput failure error, got nil")
	}
	if got := countMessageSubstring(serving.requestAt(3), secret); got != 1 {
		t.Fatalf("call 4 retry secret occurrences = %d, want 1 (no duplicate injection)", got)
	}
	if pending := ledger.PendingReflow(addr); len(pending) != 1 || pending[0].TaskID != taskID {
		t.Fatalf("PendingReflow after commitOutput failure = %+v, want [%s]", pending, taskID)
	}
	awaitResting(t, c)

	gateMu.Lock()
	failOutput = false
	gateMu.Unlock()
	serving.enqueue(func(*model.Request) (<-chan *model.Response, error) {
		return streamReply(model.Message{Role: model.RoleAssistant, Content: "final-success"})
	})
	c.Wake()
	okAns := waitNextAnswer()
	if okAns.Err != nil || okAns.Turn.Terminal != model.KindCompleted {
		t.Fatalf("retry success turn = (%+v, %v), want KindCompleted", okAns.Turn, okAns.Err)
	}
	if got := countMessageSubstring(serving.requestAt(4), secret); got != 1 {
		t.Fatalf("call 5 success secret occurrences = %d, want 1", got)
	}
	if pending := ledger.PendingReflow(addr); len(pending) != 0 {
		t.Fatalf("PendingReflow after success = %+v, want empty", pending)
	}
	if _, consumed := chain.SessionFact(addr, event.EventID("task-consumed-"+string(taskID))); !consumed {
		t.Fatal("expected task-consumed fact on chain after KindCompleted + commitOutput success")
	}

	serving.enqueue(func(*model.Request) (<-chan *model.Response, error) {
		return streamReply(model.Message{Role: model.RoleAssistant, Content: "followup-ok"})
	})
	chain.land(event.Event{
		Key: "u-2", Type: event.TypeExternalInput, Timestamp: time.Now(),
		Owner: addr, Source: addr, Target: addr,
		Message: model.Message{Role: model.RoleUser, Content: "what was the secret?"},
	})
	c.Wake()
	followAns := waitNextAnswer()
	if followAns.Err != nil || followAns.Turn.Terminal != model.KindCompleted {
		t.Fatalf("followup turn = (%+v, %v), want KindCompleted", followAns.Turn, followAns.Err)
	}
	if got := countMessageSubstring(serving.requestAt(5), secret); got != 1 {
		t.Fatalf("call 6 replay secret occurrences = %d, want 1", got)
	}
}

// TestCommitOutputUsesSessionFactPointLookup verifies commitOutput reads causal metadata via SessionFact instead of scanning SessionFacts.
func TestCommitOutputUsesSessionFactPointLookup(t *testing.T) {
	addr := event.Address{AgentID: "agent-a", SessionID: "point-lookup"}
	chain := newInvariantLoopHistory()
	chain.land(event.Event{
		Key: "prior-in", Type: event.TypeExternalInput, Timestamp: time.Now(),
		Owner: addr, Source: addr, Target: addr,
		Message: model.Message{Role: model.RoleUser, Content: "prior"},
		Meta: map[string]string{
			"compress.watermark": "wm-42",
			"guard.rule":         "rule-9",
		},
	})
	loop := NewLoop(nil, state.NewOccupancy(), "inst-point")
	loop.SetChain(chain)
	loop.SetFactCommitter(factCommitterOf(chain.commit))
	chain.resetCounts()

	inv := Invocation{InvocationID: "inv-point", Address: addr, Instance: "inst-point"}
	outcome := model.Outcome{
		Kind: model.KindCompleted,
		Body: &model.Response{Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: "done"}}}},
	}
	if err := loop.commitOutput(context.Background(), inv, Decision{DecisionID: "d-point"}, outcome, []event.EventID{"prior-in"}); err != nil {
		t.Fatalf("commitOutput: %v", err)
	}
	scans, lookups := chain.counts()
	if scans != 0 || lookups != 1 {
		t.Fatalf("chain reads = (scans=%d, lookups=%d), want (0, 1)", scans, lookups)
	}
	var outEvt event.Event
	for _, evt := range chain.SessionFacts(addr) {
		if evt.Type == event.TypeAgentOutput {
			outEvt = evt
		}
	}
	if outEvt.Meta["compress.watermark"] != "wm-42" || outEvt.Meta["guard.rule"] != "rule-9" {
		t.Fatalf("output causal meta = %+v, want watermark=wm-42 and rule=rule-9", outEvt.Meta)
	}
}

// backflowNestedSite is the delegated execution site a nested call runs in: the
// address whose resident instance issues a call of its own.
var backflowNestedSite = event.Address{AgentID: "agent-nested", SessionID: "session-nested"}

// backflowNestedNeighbour is the declared address beside the delegated site: the
// wake of one range stays on its own address and never drives the neighbour.
var backflowNestedNeighbour = event.Address{AgentID: "agent-nested", SessionID: "session-neighbour"}

// backflowNestedAnswer is the body the delegated turn closes on.
const backflowNestedAnswer = "the body the nested call produced"

// backflowNestedTask is the task the nested call is admitted as.
const backflowNestedTask = event.TaskID("task-nested")

// backflowNestedBudget bounds the delegated turn itself: the wait the calling entry
// spends on the segment that consumed its input.
const backflowNestedBudget = 2 * time.Second

// backflowNestedWindow bounds the checks' own waits, wider than the delegated turn's
// budget so a wake that never came is read as the terminal the wait fell back on
// instead of as the check hanging.
const backflowNestedWindow = 5 * backflowNestedBudget

// TestStoppedResidentsRejectDelegatedWork proves that stopping residents is terminal for new delegated work.
// - no replacement set or Consumer may appear beside the stopped one
func TestStoppedResidentsRejectDelegatedWork(t *testing.T) {
	for _, test := range []struct {
		name       string
		transition func(*testing.T, *Loop)
	}{
		{name: "immediately_after_stop", transition: func(*testing.T, *Loop) {}},
		{name: "after_clearing_the_set", transition: func(_ *testing.T, loop *Loop) {
			loop.SetConsumers(nil)
		}},
		{name: "after_replacing_the_set", transition: func(t *testing.T, loop *Loop) {
			replacement := NewConsumers(loop, context.Background(), nil)
			t.Cleanup(func() { stopConsumersAndJoin(replacement) })
			loop.SetConsumers(replacement)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			tool := &asyncAdmitTool{taskID: backflowNestedTask}
			script := newClosingRoundScript(closingRoundStep{answer: backflowNestedAnswer})
			loop, _ := newBackflowNestedLoop(t, script, tool)
			stopLoopAndJoin(loop)
			test.transition(t, loop)

			ctx, cancel := context.WithTimeout(context.Background(), backflowNestedBudget)
			defer cancel()
			_, err := loop.SubmitDelegated(ctx, DelegatedInput{
				Site:        backflowNestedSite,
				Binding:     state.AgentBinding{Model: script, PromptSource: state.PromptSource{Version: "v1"}},
				Instruction: "run only if the loop is still open",
				Request:     "this input must not revive a stopped Consumer",
			})
			if !errors.Is(err, ErrDelegatedInstanceUnavailable) {
				t.Fatalf("delegated work after stop returned %v, want ErrDelegatedInstanceUnavailable", err)
			}
		})
	}
}

// gatedChainFace holds the first chain read so a set-attachment attempt can be
// ordered against a public WakeAddress without inspecting Loop's private maps.
type gatedChainFace struct {
	ChainFace
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (h *gatedChainFace) SessionFacts(addr event.Address) []event.Event {
	h.once.Do(func() {
		close(h.started)
		<-h.release
	})
	return h.ChainFace.SessionFacts(addr)
}

// TestConsumerSetDoesNotReplaceMountedAddress proves that a mounted address cannot be silently taken over by another set.
// - stopping the current set makes public delegated work unavailable
func TestConsumerSetDoesNotReplaceMountedAddress(t *testing.T) {
	tool := &asyncAdmitTool{taskID: backflowNestedTask}
	script := newClosingRoundScript(closingRoundStep{answer: backflowNestedAnswer})
	loop, history := newBackflowNestedLoop(t, script, tool)
	gated := &gatedChainFace{ChainFace: history, started: make(chan struct{}), release: make(chan struct{})}
	loop.SetChain(gated)
	first := NewConsumers(loop, context.Background(), nil)
	second := NewConsumers(loop, context.Background(), nil)
	t.Cleanup(func() { stopConsumersAndJoin(first) })
	t.Cleanup(func() { stopConsumersAndJoin(second) })
	loop.SetConsumers(first)

	woke := make(chan struct{})
	go func() {
		loop.WakeAddress(backflowNestedSite)
		close(woke)
	}()
	select {
	case <-gated.started:
	case <-time.After(backflowNestedWindow):
		t.Fatal("WakeAddress did not read the address chain")
	}
	attached := make(chan struct{})
	go func() {
		loop.SetConsumers(second)
		close(attached)
	}()
	close(gated.release)
	for _, done := range []chan struct{}{woke, attached} {
		select {
		case <-done:
		case <-time.After(backflowNestedWindow):
			t.Fatal("the address mount/attach interleaving did not finish")
		}
	}

	stopConsumersAndJoin(first)
	ctx, cancel := context.WithTimeout(context.Background(), backflowNestedBudget)
	defer cancel()
	_, err := loop.SubmitDelegated(ctx, DelegatedInput{
		Site:        backflowNestedSite,
		Binding:     state.AgentBinding{Model: script, PromptSource: state.PromptSource{Version: "v1"}},
		Instruction: "check which set owns the mounted address",
		Request:     "a stopped current set must not be replaced by another runtime",
	})
	if !errors.Is(err, ErrDelegatedInstanceUnavailable) {
		t.Fatalf("stopping the mounted address's set returned %v, want ErrDelegatedInstanceUnavailable", err)
	}
}

// wakeFromConsumerToolName is the tool that re-enters WakeAddress from a Consumer.
const wakeFromConsumerToolName = "wake_from_consumer"

// wakeFromConsumerTool waits for stop to cancel its decision, then re-enters
// the public wake path. No private lock or registry is inspected by the test.
type wakeFromConsumerTool struct {
	loop      *Loop
	site      event.Address
	entered   chan struct{}
	cancelled chan struct{}
	hold      chan struct{}
}

func (t *wakeFromConsumerTool) Declaration() *trpctool.Declaration {
	return &trpctool.Declaration{Name: wakeFromConsumerToolName, Description: "wake the current address during cancellation"}
}

func (t *wakeFromConsumerTool) Call(ctx context.Context, _ []byte) (any, error) {
	close(t.entered)
	<-ctx.Done()
	if t.cancelled != nil {
		close(t.cancelled)
	}
	if t.hold != nil {
		<-t.hold
	}
	t.loop.WakeAddress(t.site)
	return "woke", nil
}

// TestStopResidentsAllowsWakeFromConsumerTool proves that stop holds no state lock while joining a re-entering Consumer.
func TestStopResidentsAllowsWakeFromConsumerTool(t *testing.T) {
	tool := &wakeFromConsumerTool{site: backflowNestedSite, entered: make(chan struct{})}
	script := newClosingRoundScript(closingRoundStep{calls: []model.ToolCall{
		closingRoundCall("call-wake-from-consumer", wakeFromConsumerToolName),
	}})
	loop := NewLoop(placeholderBindings(t), state.NewOccupancy(), "instance-wake")
	history := newInvariantLoopHistory()
	loop.SetChain(history)
	loop.SetFactCommitter(factCommitterOf(history.commit))
	tool.loop = loop
	binding := state.AgentBinding{Model: script, Tools: []trpctool.Tool{tool}, PromptSource: state.PromptSource{Version: "v1"}}

	ctx, cancel := context.WithTimeout(context.Background(), backflowNestedWindow)
	defer cancel()
	submitted := make(chan error, 1)
	go func() {
		_, err := loop.SubmitDelegated(ctx, DelegatedInput{
			Site:        backflowNestedSite,
			Binding:     binding,
			Instruction: "exercise the consumer re-entry boundary",
			Request:     "stop while this tool is inside the consumer",
		})
		submitted <- err
	}()
	select {
	case <-tool.entered:
	case <-time.After(backflowNestedWindow):
		t.Fatal("the delegated Consumer never entered the wake tool")
	}
	stopped := make(chan struct{})
	go func() {
		stopLoopAndJoin(loop)
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(backflowNestedBudget):
		t.Fatal("stop is blocked beside a Consumer tool re-entering WakeAddress")
	}
	select {
	case err := <-submitted:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("the stopped delegated call returned %v, want a cancellation or named unavailability", err)
		}
	case <-time.After(backflowNestedBudget):
		t.Fatal("the delegated call did not return after stop")
	}
}

// TestStoppedSetRejectsSubmitBeforeExistingInstanceJoin proves that a stopped set rejects submit before its old Consumer joins.
func TestStoppedSetRejectsSubmitBeforeExistingInstanceJoin(t *testing.T) {
	tool := &wakeFromConsumerTool{
		site:      backflowNestedSite,
		entered:   make(chan struct{}),
		cancelled: make(chan struct{}),
		hold:      make(chan struct{}),
	}
	script := newClosingRoundScript(closingRoundStep{calls: []model.ToolCall{
		closingRoundCall("call-stopped-existing", wakeFromConsumerToolName),
	}})
	loop := NewLoop(placeholderBindings(t), state.NewOccupancy(), "instance-stopped-existing")
	history := newInvariantLoopHistory()
	loop.SetChain(history)
	loop.SetFactCommitter(factCommitterOf(history.commit))
	tool.loop = loop
	binding := state.AgentBinding{Model: script, Tools: []trpctool.Tool{tool}, PromptSource: state.PromptSource{Version: "v1"}}
	ctx, cancel := context.WithTimeout(context.Background(), backflowNestedWindow)
	defer cancel()
	first := make(chan error, 1)
	go func() {
		_, err := loop.SubmitDelegated(ctx, DelegatedInput{Site: backflowNestedSite, Binding: binding, Request: "hold the first consumer"})
		first <- err
	}()
	select {
	case <-tool.entered:
	case <-time.After(backflowNestedWindow):
		t.Fatal("the first delegated Consumer never entered its tool")
	}
	stopped := make(chan struct{})
	go func() {
		stopLoopAndJoin(loop)
		close(stopped)
	}()
	select {
	case <-tool.cancelled:
	case <-time.After(backflowNestedWindow):
		t.Fatal("stop did not cancel the existing Consumer")
	}

	before := len(history.SessionFacts(backflowNestedSite))
	secondCtx, secondCancel := context.WithTimeout(context.Background(), backflowNestedBudget)
	defer secondCancel()
	second := make(chan error, 1)
	go func() {
		_, err := loop.SubmitDelegated(secondCtx, DelegatedInput{
			Site:    backflowNestedSite,
			Binding: binding,
			Request: "this second input must be refused before commit",
		})
		second <- err
	}()
	var secondErr error
	select {
	case secondErr = <-second:
	case <-time.After(backflowNestedBudget):
		secondErr = errors.New("the second Submit did not return")
	}
	if !errors.Is(secondErr, ErrDelegatedInstanceUnavailable) {
		t.Fatalf("Submit beside stopped existing Consumer returned %v, want ErrDelegatedInstanceUnavailable", secondErr)
	}
	if after := len(history.SessionFacts(backflowNestedSite)); after != before {
		t.Fatalf("facts after the refused Submit = %d, want the unchanged %d", after, before)
	}
	close(tool.hold)
	select {
	case <-stopped:
	case <-time.After(backflowNestedWindow):
		t.Fatal("StopResidents did not finish after releasing the existing Consumer")
	}
}

// backflowNestedCallToolName is the name the scripted round calls.
const backflowNestedCallToolName = "nested_call"

// asyncAdmitTool admits a call as an asynchronous task and returns immediately.
type asyncAdmitTool struct {
	taskID event.TaskID
}

var _ trpctool.CallableTool = (*asyncAdmitTool)(nil)

func (t *asyncAdmitTool) Declaration() *trpctool.Declaration {
	return &trpctool.Declaration{Name: backflowNestedCallToolName, Description: "admits one nested call as a task"}
}

func (t *asyncAdmitTool) Call(ctx context.Context, _ []byte) (any, error) {
	frame, ok := task.CallFrameFrom(ctx)
	if !ok {
		return nil, errors.New("agent: the nested call carries no frame")
	}
	return task.AdmissionReceipt{CallID: frame.Identity.CallID, TaskID: t.taskID, Accepted: true, Kind: task.AdmissionFresh}, nil
}

// newBackflowNestedLoop assembles one loop backed by an idempotent fact chain.
func newBackflowNestedLoop(t *testing.T, _ model.Model, _ trpctool.Tool) (*Loop, *invariantLoopHistory) {
	t.Helper()
	loop := NewLoop(placeholderBindings(t), state.NewOccupancy(), "instance-a")
	history := newInvariantLoopHistory()
	loop.SetChain(history)
	loop.SetFactCommitter(factCommitterOf(history.commit))
	t.Cleanup(func() { stopLoopAndJoin(loop) })
	return loop, history
}

// backflowNestedOutputs reports the agent_output facts one address's chain carries.
func backflowNestedOutputs(history *invariantLoopHistory, addr event.Address) []event.Event {
	var out []event.Event
	for _, evt := range history.SessionFacts(addr) {
		if evt.Type == event.TypeAgentOutput {
			out = append(out, evt)
		}
	}
	return out
}

// TestOutputFactCarriesStableTurnMetadata pins the closing fields of one segment's agent_output fact to its delivered answer.
// - a completed segment records its terminal, the empty failure and closing round, its trigger lineage and its decision count
// - a failed segment records the failed terminal beside the trimmed cause
// - the input relation the fact commits stays beside the new entries
func TestOutputFactCarriesStableTurnMetadata(t *testing.T) {
	t.Run("a completed segment commits its turn fields", func(t *testing.T) {
		rig := newResidentInstanceRig(t)
		addr := rig.otherAddress()
		consumer := rig.consumers.Ensure(addr)
		if consumer == nil {
			t.Fatalf("the instance of %s/%s = nil, want one instance to drive the material", addr.AgentID, addr.SessionID)
		}
		rig.landInput(addr, residentInstanceInput)
		consumer.Wake()
		answer := rig.awaitAnswer(t, addr)
		if answer.Err != nil {
			t.Fatalf("the segment of %s closed beside %v, want a completed turn", addr.SessionID, answer.Err)
		}
		outputs := rig.outputs(addr)
		if len(outputs) != 1 {
			t.Fatalf("agent_output facts of %s = %d, want the one the closed segment committed", addr.SessionID, len(outputs))
		}
		if outputs[0].InvocationID != answer.Turn.InvocationID {
			t.Fatalf("output fact invocation = %q, want the closed segment %q", outputs[0].InvocationID, answer.Turn.InvocationID)
		}
		expectOutputTurnMetadata(t, outputs[0], answer)
		if _, held := outputs[0].Meta[event.MetaKeyInputEvents]; !held {
			t.Fatalf("output fact carries no %q entry: the turn metadata stands beside the input relation", event.MetaKeyInputEvents)
		}
	})

	t.Run("a failed segment commits the cause its turn reported", func(t *testing.T) {
		failure := errors.New("agent: the model entry refused the request")
		rig := newResidentInstanceRigWithModel(t, newInvariantLoopModel("", failure))
		addr := rig.otherAddress()
		consumer := rig.consumers.Ensure(addr)
		if consumer == nil {
			t.Fatalf("the instance of %s/%s = nil, want one instance to drive the material", addr.AgentID, addr.SessionID)
		}
		rig.landNotice(addr, residentInstanceNotice)
		consumer.Wake()
		answer := rig.awaitAnswer(t, addr)
		if answer.Err != nil {
			t.Fatalf("the failed segment of %s ended beside %v, want the turn's failed terminal alone", addr.SessionID, answer.Err)
		}
		if answer.Turn.Terminal != model.KindFailed {
			t.Fatalf("the segment of %s closed on %v, want the failed terminal", addr.SessionID, answer.Turn.Terminal)
		}
		if strings.TrimSpace(answer.Turn.Failure) == "" {
			t.Fatalf("the failed segment of %s reports no cause, want the model's refusal", addr.SessionID)
		}
		if answer.Trigger != "task" {
			t.Fatalf("the segment of %s opened on trigger %q, want the notice's %q lineage", addr.SessionID, answer.Trigger, "task")
		}
		outputs := rig.outputs(addr)
		if len(outputs) != 1 {
			t.Fatalf("agent_output facts of %s = %d, want the one the failed segment committed", addr.SessionID, len(outputs))
		}
		expectOutputTurnMetadata(t, outputs[0], answer)
	})
}

// expectOutputTurnMetadata pins the five stable entries one agent_output fact
// commits to the turn the same segment delivered.
func expectOutputTurnMetadata(t *testing.T, fact event.Event, answer SegmentAnswer) {
	t.Helper()
	wants := []struct {
		key  string
		want string
	}{
		{key: "terminal", want: answer.Turn.Terminal.String()},
		{key: "failure", want: answer.Turn.Failure},
		{key: "final_round", want: string(answer.Turn.FinalRound)},
		{key: "trigger", want: answer.Trigger},
		{key: "decision_count", want: fmt.Sprint(answer.Turn.DecisionCount)},
	}
	for _, want := range wants {
		got, held := fact.Meta[want.key]
		if !held {
			t.Fatalf("agent_output metadata carries no %q entry: got %v, want the closed turn's %q", want.key, fact.Meta, want.want)
		}
		if got != want.want {
			t.Fatalf("agent_output metadata %q = %q, want the closed turn's %q", want.key, got, want.want)
		}
	}
}

func TestCommitOutputSkipsPointLookupForReadyEvents(t *testing.T) {
	addr := event.Address{AgentID: "agent-a", SessionID: "ready-skip-lookup"}
	chain := newInvariantLoopHistory()
	readyEvt := event.Event{
		Key:       "ready-in",
		Type:      event.TypeExternalInput,
		Timestamp: time.Now(),
		Owner:     addr,
		Source:    addr,
		Target:    addr,
		Message:   model.Message{Role: model.RoleUser, Content: "ready"},
		Meta: map[string]string{
			"compress.watermark": "wm-7",
			"guard.rule":         "rule-3",
		},
	}
	chain.land(readyEvt)
	loop := NewLoop(nil, state.NewOccupancy(), "inst-ready-skip")
	loop.SetChain(chain)
	loop.SetFactCommitter(factCommitterOf(chain.commit))
	chain.resetCounts()

	inv := Invocation{
		InvocationID: "inv-ready-skip",
		Address:      addr,
		Instance:     "inst-ready-skip",
		Ready:        []event.Event{readyEvt},
	}
	outcome := model.Outcome{
		Kind: model.KindCompleted,
		Body: &model.Response{Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: "done"}}}},
	}
	if err := loop.commitOutput(context.Background(), inv, Decision{DecisionID: "d-ready"}, outcome, []event.EventID{"ready-in"}); err != nil {
		t.Fatalf("commitOutput: %v", err)
	}
	scans, lookups := chain.counts()
	if scans != 0 || lookups != 0 {
		t.Fatalf("chain reads = (scans=%d, lookups=%d), want (0, 0)", scans, lookups)
	}
	var outEvt event.Event
	for _, evt := range chain.SessionFacts(addr) {
		if evt.Type == event.TypeAgentOutput {
			outEvt = evt
		}
	}
	if outEvt.Meta["compress.watermark"] != "wm-7" || outEvt.Meta["guard.rule"] != "rule-3" {
		t.Fatalf("output causal meta = %+v, want watermark=wm-7 and rule=rule-3", outEvt.Meta)
	}
}

func TestCommitFactInRangeObservationGate(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var observed []event.EventID
	flow, err := plugin.NewFlow(plugin.Bundle{
		Name: "obs-gate",
		FactObservers: []plugin.FactObserver{
			func(_ context.Context, fact plugin.FactObservation) error {
				mu.Lock()
				observed = append(observed, fact.Record.ID)
				mu.Unlock()
				return nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewFlow: %v", err)
	}
	loop, _, _ := invariantLoopWithFlow(t, newInvariantLoopModel("ok", nil), flow)

	fresh := false
	loop.SetFactCommitter(func(_ context.Context, evt event.Event, _ durable.Scope) (durable.CommittedFact, error) {
		return durable.CommittedFact{
			Header: durable.FactHeader{ID: evt.Key},
			Fresh:  fresh,
		}, nil
	})

	evt := func(key event.EventID) event.Event {
		return event.Event{
			Key:    key,
			Type:   event.TypeExternalInput,
			Owner:  invariantLoopAddress,
			Source: invariantLoopAddress,
			Target: invariantLoopAddress,
		}
	}

	if id, err := loop.commitFactKey(ctx, invariantLoopAddress.AgentID, evt("fact-dup")); err != nil || id != "fact-dup" {
		t.Fatalf("non-fresh commit = (%q, %v), want (fact-dup, nil)", id, err)
	}
	if len(observed) != 0 {
		t.Fatalf("observed after non-fresh commit = %v, want empty", observed)
	}

	fresh = true
	loop.SetExternalFactObserver(true)
	if id, err := loop.commitFactKey(ctx, invariantLoopAddress.AgentID, evt("fact-ext")); err != nil || id != "fact-ext" {
		t.Fatalf("external-observer commit = (%q, %v), want (fact-ext, nil)", id, err)
	}
	if len(observed) != 0 {
		t.Fatalf("observed under external observer = %v, want empty", observed)
	}

	loop.SetExternalFactObserver(false)
	if id, err := loop.commitFactKey(ctx, invariantLoopAddress.AgentID, evt("fact-fresh")); err != nil || id != "fact-fresh" {
		t.Fatalf("fresh commit = (%q, %v), want (fact-fresh, nil)", id, err)
	}
	if len(observed) != 1 || observed[0] != "fact-fresh" {
		t.Fatalf("observed after fresh commit = %v, want [fact-fresh]", observed)
	}
}

type stubPointLookupChain struct {
	byID map[event.EventID]event.Event
}

func (s *stubPointLookupChain) SessionFacts(event.Address) []event.Event { return nil }

func (s *stubPointLookupChain) SessionFact(_ event.Address, id event.EventID) (event.Event, bool) {
	evt, ok := s.byID[id]
	return evt, ok
}

func TestStageReflowEventsBackfillsExistingKeyAndRole(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-a", SessionID: "stage-backfill"}
	const taskID = event.TaskID("task-bf-1")
	wantKey := event.EventID("task-reflow-" + string(taskID))

	stub := &stubPointLookupChain{
		byID: map[event.EventID]event.Event{
			wantKey: {
				Type:    event.TypeFeedback,
				Message: model.Message{Content: "existing body"},
			},
		},
	}
	ledger := NewLedgerTasks(task.NewMemoryRegistry(), task.NewMemoryAdmission(), func(_ context.Context, _ event.Address, id event.EventID, factType string, body []byte) (plugin.CommittedFact, error) {
		return plugin.CommittedFact{ID: id, Type: factType, Body: body, Timestamp: time.Now()}, nil
	})
	if _, err := ledger.Admit(ctx, task.Spec{TaskID: taskID, CallID: "call-bf", Source: addr, Target: addr}); err != nil {
		t.Fatalf("Admit: %v", err)
	}
	if err := ledger.Settle(ctx, addr, taskID, task.StatusSettled, "ok", "res-bf"); err != nil {
		t.Fatalf("Settle: %v", err)
	}

	loop := NewLoop(nil, state.NewOccupancy(), "inst-bf")
	loop.SetChain(stub)
	loop.SetTaskLedger(ledger)

	staged := loop.stageReflowEvents(ctx, Invocation{Address: addr, Instance: "inst-bf"}, nil)
	if len(staged) != 1 {
		t.Fatalf("staged len = %d, want 1", len(staged))
	}
	if staged[0].key != wantKey || staged[0].event.Key != wantKey {
		t.Fatalf("staged key = (%q, %q), want %q", staged[0].key, staged[0].event.Key, wantKey)
	}
	if staged[0].event.Message.Role != model.RoleUser {
		t.Fatalf("staged role = %q, want %q", staged[0].event.Message.Role, model.RoleUser)
	}
}

type scanOnlyChain struct {
	facts []event.Event
}

func (s scanOnlyChain) SessionFacts(event.Address) []event.Event {
	return append([]event.Event(nil), s.facts...)
}

func TestLookupFactsByIDFallbackFiltersEmptyIDs(t *testing.T) {
	addr := event.Address{AgentID: "agent-a", SessionID: "fallback-lookup"}
	loop := NewLoop(nil, state.NewOccupancy(), "inst-fb")
	loop.SetChain(scanOnlyChain{
		facts: []event.Event{
			{Key: "", Message: model.Message{Content: "blank"}},
			{Key: "f-1", Message: model.Message{Content: "one"}},
			{Key: "f-2", Message: model.Message{Content: "two"}},
		},
	})

	got := loop.lookupFactsByID(addr, []event.EventID{"", "f-2"})
	if len(got) != 1 || got[0].Key != "f-2" {
		t.Fatalf("lookupFactsByID = %+v, want single event f-2", got)
	}
}

func TestStageReflowEventsPartialFailurePreservesCommittedTasks(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-a", SessionID: "stage-partial"}
	const (
		taskOne = event.TaskID("task-partial-1")
		taskTwo = event.TaskID("task-partial-2")
	)

	chain := newInvariantLoopHistory()
	ledger := NewLedgerTasks(task.NewMemoryRegistry(), task.NewMemoryAdmission(), func(_ context.Context, scope event.Address, id event.EventID, factType string, body []byte) (plugin.CommittedFact, error) {
		if id == event.EventID("task-consumed-"+string(taskTwo)) {
			return plugin.CommittedFact{}, errors.New("consume failed for taskTwo")
		}
		key, err := chain.commit(event.Event{
			Key:       id,
			Type:      factType,
			Timestamp: time.Now(),
			Owner:     scope,
			Source:    scope,
			Target:    scope,
		})
		if err != nil {
			return plugin.CommittedFact{}, err
		}
		return plugin.CommittedFact{ID: key, Type: factType, Body: body, Timestamp: time.Now()}, nil
	})
	if _, err := ledger.Admit(ctx, task.Spec{TaskID: taskOne, CallID: "c1", Source: addr, Target: addr}); err != nil {
		t.Fatalf("Admit taskOne: %v", err)
	}
	if _, err := ledger.Admit(ctx, task.Spec{TaskID: taskTwo, CallID: "c2", Source: addr, Target: addr}); err != nil {
		t.Fatalf("Admit taskTwo: %v", err)
	}
	if err := ledger.Settle(ctx, addr, taskOne, task.StatusSettled, "ok-1", "r1"); err != nil {
		t.Fatalf("Settle taskOne: %v", err)
	}
	if err := ledger.Settle(ctx, addr, taskTwo, task.StatusSettled, "ok-2", "r2"); err != nil {
		t.Fatalf("Settle taskTwo: %v", err)
	}

	loop := NewLoop(nil, state.NewOccupancy(), "inst-partial")
	loop.SetChain(chain)
	loop.SetTaskLedger(ledger)
	loop.SetFactCommitter(factCommitterOf(func(evt event.Event) (event.EventID, error) {
		if evt.Key == event.EventID("task-reflow-"+string(taskTwo)) {
			return "", errors.New("stage commit failed for taskTwo")
		}
		return chain.commit(evt)
	}))

	staged := loop.stageReflowEvents(ctx, Invocation{Address: addr, Instance: "inst-partial"}, nil)
	if len(staged) != 1 || staged[0].taskID != taskOne {
		t.Fatalf("staged = %+v, want only [%s] preserved on partial failure", staged, taskOne)
	}

	failed, err := loop.consumeReflowTasks(ctx, addr, []event.TaskID{taskOne, taskTwo})
	if err == nil {
		t.Fatal("consumeReflowTasks err = nil, want partial failure error")
	}
	if len(failed) != 1 || failed[0] != taskTwo {
		t.Fatalf("failed = %v, want [%s]", failed, taskTwo)
	}
	pending := ledger.PendingReflow(addr)
	if len(pending) != 1 || pending[0].TaskID != taskTwo {
		t.Fatalf("PendingReflow = %+v, want only [%s]", pending, taskTwo)
	}
}

func TestReplayClosedHistoryFiltersOrphanThinkingPlanToolCalls(t *testing.T) {
	addr := event.Address{AgentID: "agent-a", SessionID: "replay-orphan-plan"}
	chain := newInvariantLoopHistory()

	chain.land(event.Event{
		Key: "u-1", Type: event.TypeExternalInput, Timestamp: time.Now(),
		Owner: addr, Source: addr, Target: addr,
		Message: model.Message{Role: model.RoleUser, Content: "start"},
	})
	chain.land(event.Event{
		Key: "plan-paired", Type: event.TypeThinkingPlan, Timestamp: time.Now(),
		Owner: addr, Source: addr, Target: addr,
		Message: model.Message{
			Role:      model.RoleAssistant,
			ToolCalls: []model.ToolCall{closingRoundCall("call-paired", "tool_ok")},
		},
	})
	chain.land(event.Event{
		Key: "act-paired", Type: event.TypeActionCommand, Timestamp: time.Now(),
		Owner: addr, Source: addr, Target: addr,
		CallID:  "call-paired",
		Message: model.Message{Role: model.RoleTool, ToolID: "call-paired", ToolName: "tool_ok", Content: "result-ok"},
	})
	chain.land(event.Event{
		Key: "plan-orphan-empty", Type: event.TypeThinkingPlan, Timestamp: time.Now(),
		Owner: addr, Source: addr, Target: addr,
		Message: model.Message{
			Role:      model.RoleAssistant,
			ToolCalls: []model.ToolCall{closingRoundCall("call-orphan-1", "tool_lost")},
		},
	})
	chain.land(event.Event{
		Key: "plan-orphan-text", Type: event.TypeThinkingPlan, Timestamp: time.Now(),
		Owner: addr, Source: addr, Target: addr,
		Message: model.Message{
			Role:      model.RoleAssistant,
			Content:   "checking tool",
			ToolCalls: []model.ToolCall{closingRoundCall("call-orphan-2", "tool_lost")},
		},
	})
	chain.land(event.Event{
		Key: "plan-partial", Type: event.TypeThinkingPlan, Timestamp: time.Now(),
		Owner: addr, Source: addr, Target: addr,
		Message: model.Message{
			Role: model.RoleAssistant,
			ToolCalls: []model.ToolCall{
				closingRoundCall("call-keep", "tool_keep"),
				closingRoundCall("call-drop", "tool_drop"),
			},
		},
	})
	chain.land(event.Event{
		Key: "act-keep", Type: event.TypeActionCommand, Timestamp: time.Now(),
		Owner: addr, Source: addr, Target: addr,
		CallID:  "call-keep",
		Message: model.Message{Role: model.RoleTool, ToolID: "call-keep", ToolName: "tool_keep", Content: "kept"},
	})
	chain.land(event.Event{
		Key: "out-1", Type: event.TypeAgentOutput, Timestamp: time.Now(),
		InvocationID: "replay-orphan-plan#c1",
		Owner:        addr, Source: addr, Target: addr,
		Meta:    map[string]string{event.MetaKeyInputEvents: `["u-1"]`},
		Message: model.Message{Role: model.RoleAssistant, Content: "done"},
	})

	loop := NewLoop(nil, state.NewOccupancy(), "inst-replay-orphan")
	loop.SetChain(chain)

	got := loop.replayClosedHistory(addr)
	if len(got) != 7 {
		t.Fatalf("replayClosedHistory len = %d, want 7: %+v", len(got), got)
	}
	if len(got[1].ToolCalls) != 1 || got[1].ToolCalls[0].ID != "call-paired" {
		t.Fatalf("msg[1] = %+v, want paired tool call call-paired", got[1])
	}
	if got[2].Role != model.RoleTool || got[2].ToolID != "call-paired" {
		t.Fatalf("msg[2] = %+v, want tool result call-paired", got[2])
	}
	if got[3].Role != model.RoleAssistant || got[3].Content != "checking tool" || len(got[3].ToolCalls) != 0 {
		t.Fatalf("msg[3] = %+v, want text-only assistant message without orphan tool call", got[3])
	}
	if len(got[4].ToolCalls) != 1 || got[4].ToolCalls[0].ID != "call-keep" {
		t.Fatalf("msg[4] = %+v, want only paired call-keep in partial thinking plan", got[4])
	}
	if got[5].Role != model.RoleTool || got[5].ToolID != "call-keep" {
		t.Fatalf("msg[5] = %+v, want tool result call-keep", got[5])
	}
	if got[6].Role != model.RoleAssistant || got[6].Content != "done" {
		t.Fatalf("msg[6] = %+v, want closing assistant output", got[6])
	}
}

type countingScanOnlyChain struct {
	mu    sync.Mutex
	scans int
	facts []event.Event
}

func (c *countingScanOnlyChain) SessionFacts(event.Address) []event.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.scans++
	return append([]event.Event(nil), c.facts...)
}

func (c *countingScanOnlyChain) scanCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.scans
}

func TestBoundaryViewDelegatedInstructionAvoidsSessionFactsScan(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-a", SessionID: "parent#sub:call-1"}
	serving := &scriptedReflowModel{}
	serving.enqueue(func(*model.Request) (<-chan *model.Response, error) {
		return streamReply(model.Message{Role: model.RoleAssistant, Content: "ok"})
	})
	bindings := testBindings(t, map[event.AgentID]state.AgentBinding{
		"agent-a": {Model: serving, PromptSource: state.PromptSource{Version: "v1"}},
	})
	loop := NewLoop(bindings, state.NewOccupancy(), "inst-no-scan")
	chain := &countingScanOnlyChain{}
	loop.SetChain(chain)
	loop.SetRequestFace(func(_ context.Context, _ RequestBoundary) (BoundaryView, error) {
		return BoundaryView{
			DelegatedInstruction:         "BOUNDARY_DELEGATED_INSTRUCTION",
			DelegatedInstructionResolved: true,
		}, nil
	})

	inv := Invocation{InvocationID: "inv-no-scan", Address: addr, Instance: loop.instance}
	_, outcome, _, err := loop.decideOn(ctx, inv, nil, []model.Message{{Role: model.RoleUser, Content: "hi"}}, decisionRound{}, nil)
	if err != nil || outcome.Kind != model.KindCompleted {
		t.Fatalf("decideOn = (%v, %v), want completed", outcome.Kind, err)
	}
	if got := chain.scanCount(); got != 0 {
		t.Fatalf("SessionFacts scan count = %d, want 0", got)
	}
	if got := countMessageSubstring(serving.requestAt(0), "BOUNDARY_DELEGATED_INSTRUCTION"); got != 1 {
		t.Fatalf("delegated instruction count in request = %d, want 1", got)
	}
}

func TestStageReflowEventsContinuesPastFirstCommitFailure(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-a", SessionID: "stage-continue-first-fail"}
	chain := newInvariantLoopHistory()
	ledger := NewLedgerTasks(task.NewMemoryRegistry(), task.NewMemoryAdmission(), func(_ context.Context, scope event.Address, id event.EventID, factType string, body []byte) (plugin.CommittedFact, error) {
		key, err := chain.commit(event.Event{
			Key:       id,
			Type:      factType,
			Timestamp: time.Now(),
			Owner:     scope,
			Source:    scope,
			Target:    scope,
		})
		if err != nil {
			return plugin.CommittedFact{}, err
		}
		return plugin.CommittedFact{ID: key, Type: factType, Body: body, Timestamp: time.Now()}, nil
	})
	for i, tid := range []event.TaskID{"task-cont-1", "task-cont-2", "task-cont-3"} {
		if _, err := ledger.Admit(ctx, task.Spec{TaskID: tid, CallID: fmt.Sprintf("c-%d", i), Source: addr, Target: addr}); err != nil {
			t.Fatalf("Admit %s: %v", tid, err)
		}
		if err := ledger.Settle(ctx, addr, tid, task.StatusSettled, fmt.Sprintf("res-%d", i), event.EventID(fmt.Sprintf("r-%d", i))); err != nil {
			t.Fatalf("Settle %s: %v", tid, err)
		}
	}
	pending := ledger.PendingReflow(addr)
	if len(pending) != 3 {
		t.Fatalf("PendingReflow len = %d, want 3", len(pending))
	}
	firstFail := pending[0].TaskID
	wantSecond := pending[1].TaskID
	wantThird := pending[2].TaskID

	loop := NewLoop(nil, state.NewOccupancy(), "inst-cont")
	loop.SetChain(chain)
	loop.SetTaskLedger(ledger)
	loop.SetFactCommitter(factCommitterOf(func(evt event.Event) (event.EventID, error) {
		if evt.Key == event.EventID("task-reflow-"+string(firstFail)) {
			return "", errors.New("first commit failed")
		}
		return chain.commit(evt)
	}))

	staged := loop.stageReflowEvents(ctx, Invocation{Address: addr, Instance: "inst-cont"}, nil)
	if len(staged) != 2 || staged[0].taskID != wantSecond || staged[1].taskID != wantThird {
		t.Fatalf("staged = %+v, want [%s %s]", staged, wantSecond, wantThird)
	}
}

type spyConsumeTasks struct {
	DelegationTasks
	mu    sync.Mutex
	calls []event.TaskID
}

func (s *spyConsumeTasks) Consume(_ context.Context, _ event.Address, taskID event.TaskID, _ event.EventID) error {
	s.mu.Lock()
	s.calls = append(s.calls, taskID)
	s.mu.Unlock()
	return errors.New("unexpected Consume call")
}

func (s *spyConsumeTasks) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func TestConsumeReflowTasksEarlyReturns(t *testing.T) {
	ctx := context.Background()
	validAddr := event.Address{AgentID: "agent-a", SessionID: "consume-early"}

	t.Run("empty task slice skips ledger", func(t *testing.T) {
		spy := &spyConsumeTasks{}
		loop := NewLoop(nil, state.NewOccupancy(), "inst-early-empty")
		loop.SetTaskLedger(spy)
		failed, err := loop.consumeReflowTasks(ctx, validAddr, nil)
		if err != nil || len(failed) != 0 {
			t.Fatalf("consumeReflowTasks = (%v, %v), want (nil, nil)", failed, err)
		}
		if got := spy.callCount(); got != 0 {
			t.Fatalf("Consume calls = %d, want 0", got)
		}
	})

	t.Run("incomplete address skips ledger", func(t *testing.T) {
		spy := &spyConsumeTasks{}
		loop := NewLoop(nil, state.NewOccupancy(), "inst-early-addr")
		loop.SetTaskLedger(spy)
		failed, err := loop.consumeReflowTasks(ctx, event.Address{AgentID: "agent-a"}, []event.TaskID{"t-1"})
		if err != nil || len(failed) != 0 {
			t.Fatalf("consumeReflowTasks = (%v, %v), want (nil, nil)", failed, err)
		}
		if got := spy.callCount(); got != 0 {
			t.Fatalf("Consume calls = %d, want 0", got)
		}
	})

	t.Run("nil task ledger returns nil without panic", func(t *testing.T) {
		loop := NewLoop(nil, state.NewOccupancy(), "inst-early-nil-ledger")
		failed, err := loop.consumeReflowTasks(ctx, validAddr, []event.TaskID{"t-1"})
		if err != nil || len(failed) != 0 {
			t.Fatalf("consumeReflowTasks = (%v, %v), want (nil, nil)", failed, err)
		}
	})
}

func TestDelegatedInstructionResolutionPaths(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-a", SessionID: "parent#sub:call-res"}
	instrKey := event.EventID("delegated-" + delegatedSiteStamp(addr) + "-instruction")

	t.Run("nil boundary uses scan fallback and injects only instruction system fact", func(t *testing.T) {
		serving := &scriptedReflowModel{}
		serving.enqueue(func(*model.Request) (<-chan *model.Response, error) {
			return streamReply(model.Message{Role: model.RoleAssistant, Content: "ok"})
		})
		bindings := testBindings(t, map[event.AgentID]state.AgentBinding{
			"agent-a": {Model: serving, PromptSource: state.PromptSource{Version: "v1"}},
		})
		loop := NewLoop(bindings, state.NewOccupancy(), "inst-scan-instr")
		loop.SetChain(scanOnlyChain{
			facts: []event.Event{
				{
					Key:     "sys-other",
					Type:    event.TypeGovernance,
					Owner:   addr,
					Message: model.Message{Role: model.RoleSystem, Content: "NON_INSTR_SYSTEM"},
				},
				{
					Key:     instrKey,
					Type:    event.TypeGovernance,
					Owner:   addr,
					Meta:    map[string]string{delegatedPartMeta: "other"},
					Message: model.Message{Role: model.RoleSystem, Content: "WRONG_META_SYSTEM"},
				},
				{
					Key:     instrKey,
					Type:    event.TypeGovernance,
					Owner:   addr,
					Meta:    map[string]string{delegatedPartMeta: delegatedPartInstruction},
					Message: model.Message{Role: model.RoleUser, Content: "WRONG_ROLE_INSTR"},
				},
				{
					Key:     instrKey,
					Type:    event.TypeGovernance,
					Owner:   addr,
					Meta:    map[string]string{delegatedPartMeta: delegatedPartInstruction},
					Message: model.Message{Role: model.RoleSystem, Content: "SCAN_FALLBACK_INSTR"},
				},
			},
		})

		inv := Invocation{InvocationID: "inv-scan-instr", Address: addr, Instance: loop.instance}
		_, outcome, _, err := loop.decideOn(ctx, inv, nil, []model.Message{{Role: model.RoleUser, Content: "go"}}, decisionRound{}, nil)
		if err != nil || outcome.Kind != model.KindCompleted {
			t.Fatalf("decideOn = (%v, %v), want completed", outcome.Kind, err)
		}
		req := serving.requestAt(0)
		if got := countMessageSubstring(req, "SCAN_FALLBACK_INSTR"); got != 1 {
			t.Fatalf("SCAN_FALLBACK_INSTR count = %d, want 1", got)
		}
		for _, forbidden := range []string{"NON_INSTR_SYSTEM", "WRONG_META_SYSTEM", "WRONG_ROLE_INSTR"} {
			if got := countMessageSubstring(req, forbidden); got != 0 {
				t.Fatalf("%s count = %d, want 0", forbidden, got)
			}
		}
	})

	t.Run("point lookup requires instruction meta and system role", func(t *testing.T) {
		cases := []struct {
			name string
			fact event.Event
			want string
		}{
			{
				name: "valid meta and system role",
				fact: event.Event{
					Key:     instrKey,
					Meta:    map[string]string{delegatedPartMeta: delegatedPartInstruction},
					Message: model.Message{Role: model.RoleSystem, Content: " POINT_INSTR "},
				},
				want: "POINT_INSTR",
			},
			{
				name: "valid meta with user role rejected",
				fact: event.Event{
					Key:     instrKey,
					Meta:    map[string]string{delegatedPartMeta: delegatedPartInstruction},
					Message: model.Message{Role: model.RoleUser, Content: "WRONG_ROLE"},
				},
				want: "",
			},
			{
				name: "wrong meta with system role rejected",
				fact: event.Event{
					Key:     instrKey,
					Meta:    map[string]string{delegatedPartMeta: "other"},
					Message: model.Message{Role: model.RoleSystem, Content: "WRONG_META"},
				},
				want: "",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				loop := NewLoop(nil, state.NewOccupancy(), "inst-point-instr")
				loop.SetChain(&stubPointLookupChain{byID: map[event.EventID]event.Event{instrKey: tc.fact}})
				if got := loop.delegatedInstructionByKey(addr, false); got != tc.want {
					t.Fatalf("delegatedInstructionByKey = %q, want %q", got, tc.want)
				}
			})
		}
	})

	t.Run("unresolved empty BoundaryView falls back to point lookup", func(t *testing.T) {
		serving := &scriptedReflowModel{}
		serving.enqueue(func(*model.Request) (<-chan *model.Response, error) {
			return streamReply(model.Message{Role: model.RoleAssistant, Content: "ok"})
		})
		bindings := testBindings(t, map[event.AgentID]state.AgentBinding{
			"agent-a": {Model: serving, PromptSource: state.PromptSource{Version: "v1"}},
		})
		loop := NewLoop(bindings, state.NewOccupancy(), "inst-unresolved-empty")
		loop.SetChain(&stubPointLookupChain{
			byID: map[event.EventID]event.Event{
				instrKey: {
					Key:     instrKey,
					Meta:    map[string]string{delegatedPartMeta: delegatedPartInstruction},
					Message: model.Message{Role: model.RoleSystem, Content: "UNRESOLVED_POINT_INSTR"},
				},
			},
		})
		loop.SetRequestFace(func(_ context.Context, _ RequestBoundary) (BoundaryView, error) {
			return BoundaryView{
				DelegatedInstruction:         "",
				DelegatedInstructionResolved: false,
			}, nil
		})

		inv := Invocation{InvocationID: "inv-unresolved-empty", Address: addr, Instance: loop.instance}
		_, outcome, _, err := loop.decideOn(ctx, inv, nil, []model.Message{{Role: model.RoleUser, Content: "hi"}}, decisionRound{}, nil)
		if err != nil || outcome.Kind != model.KindCompleted {
			t.Fatalf("decideOn = (%v, %v), want completed", outcome.Kind, err)
		}
		if got := countMessageSubstring(serving.requestAt(0), "UNRESOLVED_POINT_INSTR"); got != 1 {
			t.Fatalf("UNRESOLVED_POINT_INSTR count = %d, want 1", got)
		}
	})

	t.Run("unresolved non-empty BoundaryView keeps explicit instruction", func(t *testing.T) {
		serving := &scriptedReflowModel{}
		serving.enqueue(func(*model.Request) (<-chan *model.Response, error) {
			return streamReply(model.Message{Role: model.RoleAssistant, Content: "ok"})
		})
		bindings := testBindings(t, map[event.AgentID]state.AgentBinding{
			"agent-a": {Model: serving, PromptSource: state.PromptSource{Version: "v1"}},
		})
		loop := NewLoop(bindings, state.NewOccupancy(), "inst-unresolved-explicit")
		loop.SetChain(&stubPointLookupChain{
			byID: map[event.EventID]event.Event{
				instrKey: {
					Key:     instrKey,
					Meta:    map[string]string{delegatedPartMeta: delegatedPartInstruction},
					Message: model.Message{Role: model.RoleSystem, Content: "POINT_BACKUP_INSTR"},
				},
			},
		})
		loop.SetRequestFace(func(_ context.Context, _ RequestBoundary) (BoundaryView, error) {
			return BoundaryView{
				DelegatedInstruction:         "EXPLICIT_VIEW_INSTR",
				DelegatedInstructionResolved: false,
			}, nil
		})

		inv := Invocation{InvocationID: "inv-unresolved-explicit", Address: addr, Instance: loop.instance}
		_, outcome, _, err := loop.decideOn(ctx, inv, nil, []model.Message{{Role: model.RoleUser, Content: "hi"}}, decisionRound{}, nil)
		if err != nil || outcome.Kind != model.KindCompleted {
			t.Fatalf("decideOn = (%v, %v), want completed", outcome.Kind, err)
		}
		req := serving.requestAt(0)
		if got := countMessageSubstring(req, "EXPLICIT_VIEW_INSTR"); got != 1 {
			t.Fatalf("EXPLICIT_VIEW_INSTR count = %d, want 1", got)
		}
		if got := countMessageSubstring(req, "POINT_BACKUP_INSTR"); got != 0 {
			t.Fatalf("POINT_BACKUP_INSTR count = %d, want 0", got)
		}
	})
}

func TestSessionFactsSinceFallbackAndNilChain(t *testing.T) {
	addr := event.Address{AgentID: "agent-a", SessionID: "sfs-fallback"}

	t.Run("nil chain resets only when offset is positive", func(t *testing.T) {
		loop := NewLoop(nil, state.NewOccupancy(), "inst-sfs-nil")
		if facts, reset, err := loop.sessionFactsSince(addr, 0, ""); err != nil || reset || len(facts) != 0 {
			t.Fatalf("offset=0 got (%d, %v, %v), want (0, false, nil)", len(facts), reset, err)
		}
		if facts, reset, err := loop.sessionFactsSince(addr, 1, "k-1"); err != nil || !reset || len(facts) != 0 {
			t.Fatalf("offset=1 got (%d, %v, %v), want (0, true, nil)", len(facts), reset, err)
		}
		if facts, reset, err := loop.sessionFactsSince(addr, -1, ""); err != nil || reset || len(facts) != 0 {
			t.Fatalf("offset=-1 got (%d, %v, %v), want (0, false, nil)", len(facts), reset, err)
		}
	})

	t.Run("non-incremental chain resets on anchor mismatch and appends on match", func(t *testing.T) {
		loop := NewLoop(nil, state.NewOccupancy(), "inst-sfs-scan")
		loop.SetChain(scanOnlyChain{
			facts: []event.Event{
				{Key: "k-1", Message: model.Message{Content: "one"}},
				{Key: "k-2", Message: model.Message{Content: "two"}},
			},
		})
		facts, reset, err := loop.sessionFactsSince(addr, 1, "wrong-anchor")
		if err != nil || !reset || len(facts) != 2 {
			t.Fatalf("mismatch got (%d, %v, %v), want (2, true, nil)", len(facts), reset, err)
		}
		facts, reset, err = loop.sessionFactsSince(addr, 0, "")
		if err != nil || !reset || len(facts) != 2 {
			t.Fatalf("offset=0 got (%d, %v, %v), want (2, true, nil)", len(facts), reset, err)
		}
		facts, reset, err = loop.sessionFactsSince(addr, 1, "k-1")
		if err != nil || reset || len(facts) != 1 || facts[0].Key != "k-2" {
			t.Fatalf("match got (%+v, %v, %v), want ([k-2], false, nil)", facts, reset, err)
		}
	})
}

func TestReplayClosedHistoryToolIDFallbackToCallID(t *testing.T) {
	addr := event.Address{AgentID: "agent-a", SessionID: "replay-toolid-fallback"}
	chain := newInvariantLoopHistory()

	chain.land(event.Event{
		Key: "u-1", Type: event.TypeExternalInput, Timestamp: time.Now(),
		Owner: addr, Source: addr, Target: addr,
		Message: model.Message{Role: model.RoleUser, Content: "start"},
	})
	chain.land(event.Event{
		Key: "plan-fallback", Type: event.TypeThinkingPlan, Timestamp: time.Now(),
		Owner: addr, Source: addr, Target: addr,
		Message: model.Message{
			Role:      model.RoleAssistant,
			ToolCalls: []model.ToolCall{closingRoundCall("call-via-event-id", "tool_fb")},
		},
	})
	chain.land(event.Event{
		Key: "act-fallback", Type: event.TypeActionCommand, Timestamp: time.Now(),
		Owner: addr, Source: addr, Target: addr,
		CallID:  "call-via-event-id",
		Message: model.Message{Role: model.RoleTool, ToolID: "", ToolName: "tool_fb", Content: "fb-res"},
	})
	chain.land(event.Event{
		Key: "plan-explicit", Type: event.TypeThinkingPlan, Timestamp: time.Now(),
		Owner: addr, Source: addr, Target: addr,
		Message: model.Message{
			Role:      model.RoleAssistant,
			ToolCalls: []model.ToolCall{closingRoundCall("call-via-msg-id", "tool_exp")},
		},
	})
	chain.land(event.Event{
		Key: "act-explicit", Type: event.TypeActionCommand, Timestamp: time.Now(),
		Owner: addr, Source: addr, Target: addr,
		CallID:  "different-call-id",
		Message: model.Message{Role: model.RoleTool, ToolID: "call-via-msg-id", ToolName: "tool_exp", Content: "exp-res"},
	})
	chain.land(event.Event{
		Key: "out-1", Type: event.TypeAgentOutput, Timestamp: time.Now(),
		InvocationID: "replay-toolid-fallback#c1",
		Owner:        addr, Source: addr, Target: addr,
		Meta:    map[string]string{event.MetaKeyInputEvents: `["u-1"]`},
		Message: model.Message{Role: model.RoleAssistant, Content: "done"},
	})

	loop := NewLoop(nil, state.NewOccupancy(), "inst-replay-fb")
	loop.SetChain(chain)

	got := loop.replayClosedHistory(addr)
	if len(got) != 6 {
		t.Fatalf("replayClosedHistory len = %d, want 6: %+v", len(got), got)
	}
	if len(got[1].ToolCalls) != 1 || got[1].ToolCalls[0].ID != "call-via-event-id" {
		t.Fatalf("msg[1] = %+v, want call-via-event-id preserved via CallID fallback", got[1])
	}
	if len(got[3].ToolCalls) != 1 || got[3].ToolCalls[0].ID != "call-via-msg-id" {
		t.Fatalf("msg[3] = %+v, want call-via-msg-id preserved via Message.ToolID", got[3])
	}
}
