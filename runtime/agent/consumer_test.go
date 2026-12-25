package agent

import (
	"context"
	"errors"
	"fmt"
	"runtime"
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

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

const (
	// residentInstanceEntry is the agent the declaration names as its entry:
	// every other agent of the same declaration owns addresses of its own.
	residentInstanceEntry = "agent-a"
	// residentInstanceOther is the declared agent that is not the entry.
	residentInstanceOther = "agent-b"
	// residentInstanceSession is the session the other agent's address runs in.
	residentInstanceSession = "session-resident"
	// residentInstanceInput is the material a producer lands on the address the
	// instance mounts on.
	residentInstanceInput = "the input a producer lands on a non-entry address"
	// residentInstanceAnswer is the body the model answers the material with.
	residentInstanceAnswer = "the answer the resident instance minted"
	// residentInstanceNotice is the notification material the face that fires an
	// owed attempt lands on the address its entry still owes.
	residentInstanceNotice = "the notice an entry still owes across the restart"
	// residentInstanceQuietWindow bounds how long a check watches an address to
	// report that no driver woke beside it.
	residentInstanceQuietWindow = 500 * time.Millisecond
)

// TestConsumersResidentEveryAddress pins the resident instance of one run.
// - an instance mounts for every agent address its material names, not for the entry agent alone
// - the mounted instance drives the decision of that address from the material that landed before it
// - the segment identity the answer carries is the one its own instance minted, and the answer reaches the delivery face of the address
// - one address carries exactly one instance, however often it is asked for: two instances would drive one input twice
// - the instance ends beside the run: a stopped set answers no instance and the addresses it mounted report their end
func TestConsumersResidentEveryAddress(t *testing.T) {
	t.Run("one instance mounts for every agent address its material names", func(t *testing.T) {
		rig := newResidentInstanceRig(t)
		addr := rig.otherAddress()
		if addr.AgentID == rig.entry {
			t.Fatalf("the probed address names the entry agent %q, want another declared agent's own address", rig.entry)
		}
		key := rig.landInput(addr, residentInstanceInput)
		consumer := rig.consumers.Ensure(addr)
		if consumer == nil {
			t.Fatalf("the resident instance of %s/%s = nil, want one instance for every declared agent address", addr.AgentID, addr.SessionID)
		}
		consumer.Wake()
		answer := rig.awaitAnswer(t, addr)
		if answer.Err != nil {
			t.Fatalf("the segment of %s closed beside %v, want a completed turn", addr.SessionID, answer.Err)
		}
		if want := event.InvocationID(string(addr.SessionID) + "#c1"); answer.Turn.InvocationID != want {
			t.Fatalf("the segment of %s answered under %q, want the identity its own instance minted (%q)", addr.SessionID, answer.Turn.InvocationID, want)
		}
		if answer.Turn.Terminal != model.KindCompleted {
			t.Fatalf("the terminal of %s = %v, want %v", addr.SessionID, answer.Turn.Terminal, model.KindCompleted)
		}
		if len(answer.Consumed) != 1 || answer.Consumed[0] != key {
			t.Fatalf("the segment of %s consumed %v, want the material that landed at %q", addr.SessionID, answer.Consumed, key)
		}
		requests := rig.behaviour.requestMessages()
		if len(requests) != 1 {
			t.Fatalf("model requests of the address = %d, want the one decision its instance drove", len(requests))
		}
		if !invariantCarries(requests[0], residentInstanceInput) {
			t.Fatalf("the request of %s carries no material the instance pulled: %+v", addr.SessionID, requests[0])
		}
		outputs := rig.outputs(addr)
		if len(outputs) != 1 {
			t.Fatalf("agent_output facts of %s = %d, want the one the closing segment landed", addr.SessionID, len(outputs))
		}
		if outputs[0].InvocationID != answer.Turn.InvocationID || outputs[0].Message.Content != residentInstanceAnswer {
			t.Fatalf("the landed output of %s = (%q, %q), want the answer under the segment identity its instance minted (%q)",
				addr.SessionID, outputs[0].InvocationID, outputs[0].Message.Content, answer.Turn.InvocationID)
		}
	})

	t.Run("rejects_duplicate_instance_per_address", func(t *testing.T) {
		rig := newResidentInstanceRig(t)
		addr := rig.otherAddress()
		first := rig.consumers.Ensure(addr)
		second := rig.consumers.Ensure(addr)
		if first == nil || second == nil {
			t.Fatal("an address asked for an instance twice answered none, want the mounted instance both times")
		}
		if first != second {
			t.Fatal("the second request of one address answered another instance, want the one already mounted beside it")
		}
		if got := rig.instances(); got != 1 {
			t.Fatalf("instances mounted for one address = %d, want exactly one driver of its decisions", got)
		}
		rig.landInput(addr, residentInstanceInput)
		first.Wake()
		second.Wake()
		rig.awaitAnswer(t, addr)
		if got := len(rig.behaviour.requestMessages()); got != 1 {
			t.Fatalf("model decisions of one address = %d, want the one its single instance drove", got)
		}
		if got := len(rig.outputs(addr)); got != 1 {
			t.Fatalf("agent_output facts of one address = %d, want one closed segment", got)
		}
	})

	t.Run("the instance ends beside the run it belongs to", func(t *testing.T) {
		rig := newResidentInstanceRig(t)
		addr := rig.otherAddress()
		consumer := rig.consumers.Ensure(addr)
		if consumer == nil {
			t.Fatalf("the resident instance of %s/%s = nil, want one instance for every declared agent address", addr.AgentID, addr.SessionID)
		}
		stopLoopAndJoin(rig.loop)
		select {
		case <-consumer.done:
		case <-time.After(5 * time.Second):
			t.Fatalf("the instance of %s did not end beside the run that stopped", addr.SessionID)
		}
		if got := rig.consumers.Ensure(addr); got != nil {
			t.Fatalf("a stopped run mounted an instance for %s again, want none beside a drained run", addr.SessionID)
		}
	})
}

// TestConsumersStopJoinsTheWriter pins the stop of one consumption set as a stop over stopped writers.
// - positive: a stop returns only once every loop it cancelled returned, so the segment a loop still unwinds is closed by that loop and not beside the stop
// - negative: a stop never reports itself beside a loop that still runs, because the write a cancelled decision still owes would land after the close returned
// - the write is behind the stop: the turn-end fact a cancelled decision still owes is landed by the loop before the set answers its stop, never after it
func TestConsumersStopJoinsTheWriter(t *testing.T) {
	t.Run("a stop returns only beside the loops it cancelled", func(t *testing.T) {
		behaviour := newParkingLoopModel()
		defer behaviour.release()
		rig := newResidentInstanceRigWithModel(t, behaviour)
		addr := rig.otherAddress()
		rig.landInput(addr, residentInstanceInput)
		consumer := rig.consumers.Ensure(addr)
		if consumer == nil {
			t.Fatalf("the resident instance of %s/%s = nil, want one instance to hold a decision", addr.AgentID, addr.SessionID)
		}
		consumer.Wake()
		select {
		case <-behaviour.entered:
		case <-time.After(10 * time.Second):
			t.Fatalf("no model decision of %s/%s started: the material landed on the address drove nothing", addr.AgentID, addr.SessionID)
		}

		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			stopLoopAndJoin(rig.loop)
		}()
		select {
		case <-stopped:
			t.Fatal("the set answered its stop while the decision it flew was still unwinding: the write that decision still owes lands after the stop returned")
		case <-time.After(residentInstanceQuietWindow):
		}

		behaviour.release()
		select {
		case <-stopped:
		case <-time.After(10 * time.Second):
			t.Fatal("the stop of the set never returned beside the loop it cancelled")
		}
		select {
		case <-consumer.done:
		default:
			t.Fatal("the set answered its stop beside a loop that still runs, want every loop returned before the stop does")
		}
		if landed := rig.outputs(addr); len(landed) != 1 {
			t.Fatalf("agent_output facts of %s beside the stop = %d, want the one turn-end fact of the cancelled decision landed before the stop answered", addr.SessionID, len(landed))
		}
	})
}

// parkingLoopModel parks every request until its caller gives up and then waits
// for the release the check holds: a loop cancelled mid-decision is observably
// still unwinding the segment it flew, so a stop that does not join the loop is
// read as the stop it is not.
type parkingLoopModel struct {
	// entered signals each request the model took, so a check stops the set only
	// beside a decision that really started.
	entered chan struct{}
	// parked holds every parked request until the check lets it go.
	parked chan struct{}
	once   sync.Once
}

// newParkingLoopModel returns a model that parks every request it is handed.
func newParkingLoopModel() *parkingLoopModel {
	return &parkingLoopModel{entered: make(chan struct{}, 4), parked: make(chan struct{})}
}

// GenerateContent reports the request it took, waits for its caller to give up
// and then for the check's release, and answers the cancellation it ran under.
func (m *parkingLoopModel) GenerateContent(ctx context.Context, _ *model.Request) (<-chan *model.Response, error) {
	m.entered <- struct{}{}
	<-ctx.Done()
	<-m.parked
	return nil, ctx.Err()
}

// Info reports the model descriptor.
func (m *parkingLoopModel) Info() model.Info { return model.Info{Name: "parking-model"} }

// release lets every parked request go; a second call releases nothing more.
func (m *parkingLoopModel) release() { m.once.Do(func() { close(m.parked) }) }

// TestConsumersResumeTheOwedNotice pins the resume of one notification the settle account still owes across a restart of the process.
// - negative: a boot that opens a chain where the notice stands behind the answer the dead attempt closed on drives no segment by itself
// - positive: the face that fires the attempt names the notification, and the next pull of the address drives a segment on it
// - one name drives one segment, however often the loop is woken beside it, so one notification never answers twice
func TestConsumersResumeTheOwedNotice(t *testing.T) {
	t.Run("the boot alone drives no notice a closed segment already carried", func(t *testing.T) {
		rig := newResidentInstanceRig(t)
		addr := rig.otherAddress()
		rig.landInput(addr, residentInstanceInput)
		notice := rig.landNotice(addr, residentInstanceNotice)
		rig.landAnswer(addr, "the answer the dead attempt closed on")
		consumers := rig.restart(t)
		consumer := consumers.Ensure(addr)
		if consumer == nil {
			t.Fatalf("the restarted set mounted no instance for %s/%s", addr.AgentID, addr.SessionID)
		}
		consumer.Wake()
		rig.expectQuiet(t, addr, "the notice standing behind the closed answer drove a segment nobody named")
		if got := len(rig.outputs(addr)); got != 1 {
			t.Fatalf("agent_output facts of %s = %d, want the one the chain already held (notice %q)", addr.SessionID, got, notice)
		}
	})

	t.Run("a named notice drives the next pull of the address", func(t *testing.T) {
		rig := newResidentInstanceRig(t)
		addr := rig.otherAddress()
		rig.landInput(addr, residentInstanceInput)
		notice := rig.landNotice(addr, residentInstanceNotice)
		rig.landAnswer(addr, "the answer the dead attempt closed on")
		consumers := rig.restart(t)
		consumer := consumers.Ensure(addr)
		if consumer == nil {
			t.Fatalf("the restarted set mounted no instance for %s/%s", addr.AgentID, addr.SessionID)
		}
		consumer.Drive(notice)
		consumer.Wake()
		answer := rig.awaitAnswer(t, addr)
		if answer.Err != nil {
			t.Fatalf("the resumed segment of %s closed beside %v, want a completed turn", addr.SessionID, answer.Err)
		}
		if want := event.InvocationID(string(addr.SessionID) + "#c2"); answer.Turn.InvocationID != want {
			t.Fatalf("the resumed attempt of %s answered under %q, want the segment identity %q, past the range the closed answer already used", addr.SessionID, answer.Turn.InvocationID, want)
		}
		if len(answer.Consumed) != 1 || answer.Consumed[0] != notice {
			t.Fatalf("the resumed segment of %s consumed %v, want the named notice %q", addr.SessionID, answer.Consumed, notice)
		}
		if got := len(rig.behaviour.requestMessages()); got != 1 {
			t.Fatalf("model requests of the resumed attempt = %d, want the one decision its segment drove", got)
		}
		if got := len(rig.outputs(addr)); got != 2 {
			t.Fatalf("agent_output facts of %s = %d, want the closed answer beside the resumed one", addr.SessionID, got)
		}
	})

	t.Run("one name drives one segment", func(t *testing.T) {
		rig := newResidentInstanceRig(t)
		addr := rig.otherAddress()
		rig.landInput(addr, residentInstanceInput)
		notice := rig.landNotice(addr, residentInstanceNotice)
		rig.landAnswer(addr, "the answer the dead attempt closed on")
		consumers := rig.restart(t)
		consumer := consumers.Ensure(addr)
		if consumer == nil {
			t.Fatalf("the restarted set mounted no instance for %s/%s", addr.AgentID, addr.SessionID)
		}
		consumer.Drive(notice)
		consumer.Wake()
		consumer.Wake()
		rig.awaitAnswer(t, addr)
		rig.expectQuiet(t, addr, "a wake beside one name drove a second segment over the same notification")
		if got := len(rig.behaviour.requestMessages()); got != 1 {
			t.Fatalf("model requests of one named notice = %d, want the one attempt the name drives", got)
		}
		if got := len(rig.outputs(addr)); got != 2 {
			t.Fatalf("agent_output facts of %s = %d, want the closed answer beside the resumed one", addr.SessionID, got)
		}
	})
}

// residentInstanceRig is one run's consumption set over a two-agent declaration:
// the entry agent and a declared agent beside it, sharing one session fact chain
// and one model behaviour.
type residentInstanceRig struct {
	entry     event.AgentID
	loop      *Loop
	history   *invariantLoopHistory
	behaviour *invariantLoopModel
	consumers *Consumers
	// answers carries the closed segment of every address, so one check reads the
	// answer of the address it drove and never a neighbour's.
	answers chan SegmentAnswer
	// mu guards the fact keys and the answers taken off the delivery channel.
	mu  sync.Mutex
	seq int
	got []residentInstanceDelivery
}

// residentInstanceDelivery is one closed segment as the delivery face read it.
type residentInstanceDelivery struct {
	addr   event.Address
	answer SegmentAnswer
}

// newResidentInstanceRig assembles the consumption set of one run over two
// declared agents, with the entry agent named first as the document's entry.
func newResidentInstanceRig(t *testing.T) *residentInstanceRig {
	t.Helper()
	behaviour := newInvariantLoopModel(residentInstanceAnswer, nil)
	rig := newResidentInstanceRigWithModel(t, behaviour)
	rig.behaviour = behaviour
	return rig
}

// newResidentInstanceRigWithModel assembles the same run over the model a check
// hands it, so a check can hold one decision of the run in flight.
func newResidentInstanceRigWithModel(t *testing.T, behaviour model.Model) *residentInstanceRig {
	t.Helper()
	bindings := testBindings(t, map[event.AgentID]state.AgentBinding{
		residentInstanceEntry: {Model: behaviour, PromptSource: state.PromptSource{Version: "v1"}},
		residentInstanceOther: {Model: behaviour, PromptSource: state.PromptSource{Version: "v1"}},
	})
	history := newInvariantLoopHistory()
	loop := NewLoop(bindings, state.NewOccupancy(), "instance-resident")
	loop.SetChain(history)
	rig := &residentInstanceRig{
		entry:   residentInstanceEntry,
		loop:    loop,
		history: history,
		answers: make(chan SegmentAnswer, 8),
	}
	loop.SetFactCommitter(factCommitterOf(rig.commit))
	rig.consumers = NewConsumers(loop, context.Background(), rig.deliver)
	t.Cleanup(func() { stopConsumersAndJoin(rig.consumers) })
	return rig
}

// otherAddress reports the address of the declared agent that is not the entry.
func (r *residentInstanceRig) otherAddress() event.Address {
	return event.Address{AgentID: residentInstanceOther, SessionID: residentInstanceSession}
}

// commit lands one fact the loop produced in the chain of its own session and
// answers the identity it landed under.
func (r *residentInstanceRig) commit(evt event.Event) (event.EventID, error) {
	key := r.mint(evt.Owner)
	evt.Key = key
	r.history.land(evt)
	return key, nil
}

// landInput commits one external input on the named address the way a producer
// outside the instance lands material before the instance mounts.
func (r *residentInstanceRig) landInput(addr event.Address, content string) event.EventID {
	key := r.mint(addr)
	r.history.land(event.Event{
		Key:       key,
		Type:      event.TypeExternalInput,
		Timestamp: time.Now(),
		Message:   model.Message{Role: model.RoleUser, Content: content},
		Owner:     addr,
		Source:    addr,
		Target:    addr,
	})
	return key
}

// landNotice commits one notification material on the named address, the way the
// face that fires an owed attempt lands it: the trigger stamp makes it a driving
// fact of the loop.
func (r *residentInstanceRig) landNotice(addr event.Address, content string) event.EventID {
	key := r.mint(addr)
	r.history.land(event.Event{
		Key:       key,
		Type:      event.TypeFeedback,
		Timestamp: time.Now(),
		Message:   model.Message{Role: model.RoleUser, Content: content},
		Owner:     addr,
		Source:    addr,
		Target:    addr,
		Meta:      map[string]string{event.MetaKeyTriggerSource: "task"},
	})
	return key
}

// landAnswer commits one agent_output of the named address, the way a segment
// that closed leaves the boundary the next pull reads.
func (r *residentInstanceRig) landAnswer(addr event.Address, content string) event.EventID {
	key := r.mint(addr)
	r.history.land(event.Event{
		Key:          key,
		Type:         event.TypeAgentOutput,
		Timestamp:    time.Now(),
		Message:      model.Message{Role: model.RoleAssistant, Content: content},
		Owner:        addr,
		Source:       addr,
		Target:       addr,
		InvocationID: event.InvocationID(string(addr.SessionID) + "#c1"),
	})
	return key
}

// landResult commits one tool result as the result fact of its task, the way the
// settle face lands the body a settled notification points at: the notification
// names that fact, so the observation a segment drives on is read back here and
// never carried a second time on the delivery fact.
func (r *residentInstanceRig) landResult(addr event.Address, key event.EventID, taskID event.TaskID, msg model.Message) event.EventID {
	r.history.land(event.Event{
		Key:       key,
		Type:      event.TypeActionCommand,
		Timestamp: time.Now(),
		Message:   msg,
		TaskID:    taskID,
		CallID:    msg.ToolID,
		Owner:     addr,
		Source:    addr,
		Target:    addr,
	})
	return key
}

// restart mounts a fresh consumption set over the same run, the way a process
// that opens the chain again does: nothing of the ended attempt's read state
// survives it.
func (r *residentInstanceRig) restart(t *testing.T) *Consumers {
	t.Helper()
	set := NewConsumers(r.loop, context.Background(), r.deliver)
	t.Cleanup(func() { stopConsumersAndJoin(set) })
	return set
}

// expectQuiet reports that one address drives nothing further: no segment closes
// beside it and no model request left it inside the window, so a driver that
// should have stayed idle answers the named gap instead of a silent pass.
func (r *residentInstanceRig) expectQuiet(t *testing.T, addr event.Address, gap string) {
	t.Helper()
	before := len(r.behaviour.requestMessages())
	select {
	case answer := <-r.answers:
		t.Fatalf("%s: the segment of %s closed beside %q", gap, addr.SessionID, answer.Turn.InvocationID)
	case <-time.After(residentInstanceQuietWindow):
	}
	if after := len(r.behaviour.requestMessages()); after != before {
		t.Fatalf("%s: model requests of %s = %d, want the %d that stood before the wake", gap, addr.SessionID, after, before)
	}
}

// mint answers one fresh fact identity of the named address.
func (r *residentInstanceRig) mint(addr event.Address) event.EventID {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	return event.EventID(fmt.Sprintf("%s#fact-%d", addr.SessionID, r.seq))
}

// deliver records the closed segment of one address beside the answers a check
// reads off the channel.
func (r *residentInstanceRig) deliver(_ context.Context, addr event.Address, answer SegmentAnswer) {
	r.mu.Lock()
	r.got = append(r.got, residentInstanceDelivery{addr: addr, answer: answer})
	r.mu.Unlock()
	r.answers <- answer
}

// awaitAnswer waits for the closed segment of the named address, and for the
// answer it delivered to join the answer index the window and the ttl judge: the
// delivery face of one settle stands before the index write of the same settle, so
// a check that reads the window beside the delivery waits for that write here.
func (r *residentInstanceRig) awaitAnswer(t *testing.T, addr event.Address) SegmentAnswer {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case answer := <-r.answers:
			r.awaitIndexedAnswer(t, addr, answer)
			return answer
		case <-deadline:
			t.Fatalf("the instance of %s/%s closed no segment: the material that landed on the address drove nothing",
				addr.AgentID, addr.SessionID)
			return SegmentAnswer{}
		}
	}
}

// awaitIndexedAnswer waits for the answer one delivered segment closed on to
// enter the answer index: a settle hands the answer to the delivery face before
// it records the index entry and evicts the window, so the answer a check reads
// off the channel is not yet the answer the window holds. The wait is bounded by
// the same budget the delivery read uses and reads the index under its own lock,
// so a settle that never records the answer answers this gap by name.
func (r *residentInstanceRig) awaitIndexedAnswer(t *testing.T, addr event.Address, answer SegmentAnswer) {
	t.Helper()
	consumer := r.consumers.Ensure(addr)
	if consumer == nil {
		t.Fatalf("the instance of %s/%s = nil beside the answer %q it delivered", addr.AgentID, addr.SessionID, answer.Turn.InvocationID)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		consumer.mu.Lock()
		indexed := false
		for _, closed := range consumer.order {
			if closed.answer.Turn.InvocationID == answer.Turn.InvocationID {
				indexed = true
				break
			}
		}
		consumer.mu.Unlock()
		if indexed {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the answer of the closed segment %q never entered the answer index of %s",
				answer.Turn.InvocationID, addr.SessionID)
		}
		time.Sleep(time.Millisecond)
	}
}

// outputs reports the agent_output facts one address committed, in commit order.
func (r *residentInstanceRig) outputs(addr event.Address) []event.Event {
	var out []event.Event
	for _, evt := range r.history.SessionFacts(addr) {
		if evt.Type == event.TypeAgentOutput {
			out = append(out, evt)
		}
	}
	return out
}

// settledFactsOf reports the delivery facts one address committed for the named
// task, in commit order.
func (r *residentInstanceRig) settledFactsOf(addr event.Address, taskID event.TaskID) []event.Event {
	var out []event.Event
	for _, evt := range r.history.SessionFacts(addr) {
		if evt.Type == event.TypeTaskSettled && evt.TaskID == taskID {
			out = append(out, evt)
		}
	}
	return out
}

// instances reports how many instances the set mounted across every address.
func (r *residentInstanceRig) instances() int {
	r.consumers.mu.Lock()
	defer r.consumers.mu.Unlock()
	return len(r.consumers.live)
}

const (
	// receiptEntryAgent is the agent the receipt checks drive.
	receiptEntryAgent = "agent-a"
	// receiptSession is the session its address runs in.
	receiptSession = "session-receipt"
	// receiptAdmitName is the native tool that admits one call as a task.
	receiptAdmitName = "admit"
	// receiptCallID is the native call that admits the task.
	receiptCallID = "call-admit"
	// receiptTask is the task the admission answers with, and therefore the
	// identity the settle notice names.
	receiptTask = event.TaskID("task-receipt")
	// receiptInput is the material the check lands on the address.
	receiptInput = "run the admitted call"
	// receiptAnswer is the body the segment answers the settled result with.
	receiptAnswer = "the answer the waiting entry is closed on"
	// receiptNextRoundAnswer is the body the segment of the next round of the
	// same task answers its own notice with.
	receiptNextRoundAnswer = "the answer the next round of the task is closed on"
)

// consumedContains reports whether one turn names the fact among the inputs it consumed.
func consumedContains(consumed []event.EventID, key event.EventID) bool {
	for _, held := range consumed {
		if held == key {
			return true
		}
	}
	return false
}

// receiptObservation reports whether one request carries the observation of the
// named native call, which is the result its pairing produced.
func receiptObservation(messages []model.Message, callID string) bool {
	for _, message := range messages {
		if message.Role == model.RoleTool && message.ToolID == callID {
			return true
		}
	}
	return false
}

// receiptStep is one scripted answer of the receipt model: the tool calls or the
// body it streams, and whether it parks until the check releases it.
type receiptStep struct {
	calls  []model.ToolCall
	answer string
	park   bool
}

// receiptScript is the model of the receipt checks: it hands the scripted steps
// in order, reports every request it took and parks the steps that say so.
type receiptScript struct {
	mu       sync.Mutex
	steps    []receiptStep
	requests [][]model.Message
	arrived  chan struct{}
	gate     chan struct{}
	once     sync.Once
}

// newReceiptScript returns a model answering with the scripted steps in order.
func newReceiptScript(steps ...receiptStep) *receiptScript {
	return &receiptScript{
		steps:   steps,
		arrived: make(chan struct{}, 8),
		gate:    make(chan struct{}),
	}
}

// GenerateContent records the request, parks a parked step until the check
// releases it and streams the answer of its step.
func (m *receiptScript) GenerateContent(ctx context.Context, req *model.Request) (<-chan *model.Response, error) {
	m.mu.Lock()
	m.requests = append(m.requests, append([]model.Message(nil), req.Messages...))
	step := receiptStep{}
	if len(m.steps) > 0 {
		step = m.steps[0]
		m.steps = m.steps[1:]
	}
	m.mu.Unlock()
	select {
	case m.arrived <- struct{}{}:
	default:
	}
	if step.park {
		select {
		case <-m.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	message := model.Message{Role: model.RoleAssistant, Content: step.answer}
	if len(step.calls) > 0 {
		message = model.Message{Role: model.RoleAssistant, ToolCalls: step.calls}
	}
	ch := make(chan *model.Response, 1)
	ch <- &model.Response{Choices: []model.Choice{{Message: message}}, Done: true}
	close(ch)
	return ch, nil
}

// Info reports the model descriptor.
func (m *receiptScript) Info() model.Info { return model.Info{Name: "receipt-model"} }

// awaitRound waits until the model took the named number of requests.
func (m *receiptScript) awaitRound(t *testing.T, want int, what string) {
	t.Helper()
	deadline := time.After(20 * time.Second)
	for {
		m.mu.Lock()
		got := len(m.requests)
		m.mu.Unlock()
		if got >= want {
			return
		}
		select {
		case <-m.arrived:
		case <-deadline:
			t.Fatalf("the model took %d requests, want the %d of %s", got, want, what)
		}
	}
}

// requestRound reports the messages of the request at the given zero-based
// position.
func (m *receiptScript) requestRound(index int) []model.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	if index >= len(m.requests) {
		return nil
	}
	return m.requests[index]
}

// release lets every parked request go on.
func (m *receiptScript) release() { m.once.Do(func() { close(m.gate) }) }

// receiptAdmit admits one native call as the task it names, the way an
// asynchronous tool answers its admission receipt.
type receiptAdmit struct {
	mu         sync.Mutex
	taskID     event.TaskID
	calls      int
	admitted   chan struct{}
	holdCancel bool
}

// Declaration returns the declaration of the admitting tool.
func (a *receiptAdmit) Declaration() *trpctool.Declaration {
	return &trpctool.Declaration{Name: receiptAdmitName}
}

// Call answers the admission receipt of the call it is handed.
func (a *receiptAdmit) Call(ctx context.Context, _ []byte) (any, error) {
	frame, ok := task.CallFrameFrom(ctx)
	if !ok {
		return nil, task.ErrCallFrameMissing
	}
	a.mu.Lock()
	a.calls++
	a.mu.Unlock()
	select {
	case a.admitted <- struct{}{}:
	default:
	}
	if a.holdCancel {
		<-ctx.Done()
	}
	return task.AdmissionReceipt{CallID: frame.Identity.CallID, TaskID: a.taskID, Accepted: true, Kind: task.AdmissionFresh}, nil
}

// awaitAdmission waits until the tool admitted its call.
func (a *receiptAdmit) awaitAdmission(t *testing.T) {
	t.Helper()
	select {
	case <-a.admitted:
	case <-time.After(20 * time.Second):
		t.Fatal("the admitting tool received no call, want the decision to reach its admission")
	}
}

// receiptCall builds one native tool call of a scripted assistant message.
func receiptCall(id, name string) model.ToolCall {
	return model.ToolCall{
		ID:       id,
		Type:     "function",
		Function: model.FunctionDefinitionParam{Name: name, Arguments: []byte(`{}`)},
	}
}

// receiptRig is one run's consumption set over a single declared agent, with the
// task state read beside the delivery face of every closed segment.
type receiptRig struct {
	loop      *Loop
	history   *invariantLoopHistory
	consumers *Consumers
	answers   chan SegmentAnswer
	mu        sync.Mutex
	seq       int
}

// newReceiptRig assembles the consumption set of one run over the model and the
// native tools a check hands it.
func newReceiptRig(t *testing.T, behaviour model.Model, tools []trpctool.Tool) *receiptRig {
	t.Helper()
	bindings := testBindings(t, map[event.AgentID]state.AgentBinding{
		receiptEntryAgent: {Model: behaviour, Tools: tools, PromptSource: state.PromptSource{Version: "v1"}},
	})
	history := newInvariantLoopHistory()
	loop := NewLoop(bindings, state.NewOccupancy(), "instance-receipt")
	loop.SetChain(history)
	rig := &receiptRig{loop: loop, history: history, answers: make(chan SegmentAnswer, 8)}
	loop.SetFactCommitter(factCommitterOf(rig.commit))
	rig.consumers = NewConsumers(loop, context.Background(), rig.deliver)
	t.Cleanup(func() { stopConsumersAndJoin(rig.consumers) })
	return rig
}

// commit lands one fact the loop produced in the chain of its own session and
// answers the identity it landed under.
func (r *receiptRig) commit(evt event.Event) (event.EventID, error) {
	key := event.EventID(r.mint(evt.Owner))
	evt.Key = key
	r.history.land(evt)
	return key, nil
}

// landInput commits one external input on the named address, the way a producer
// outside the instance lands material before the instance mounts.
func (r *receiptRig) landInput(addr event.Address, content string) event.EventID {
	key := event.EventID(r.mint(addr))
	r.history.land(event.Event{
		Key:       key,
		Type:      event.TypeExternalInput,
		Timestamp: time.Now(),
		Message:   model.Message{Role: model.RoleUser, Content: content},
		Owner:     addr,
		Source:    addr,
		Target:    addr,
	})
	return key
}

// mint answers one fresh fact identity of the named address.
func (r *receiptRig) mint(addr event.Address) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	return fmt.Sprintf("%s#receipt-fact-%d", addr.SessionID, r.seq)
}

// deliver records the closed segment answer.
func (r *receiptRig) deliver(_ context.Context, _ event.Address, answer SegmentAnswer) {
	r.answers <- answer
}

// expectNoAnswer reports that no segment closed inside the quiet window.
func (r *receiptRig) expectNoAnswer(t *testing.T, gap string) {
	t.Helper()
	select {
	case answer := <-r.answers:
		t.Fatalf("%s: the segment of %s closed beside %q", gap, answer.Turn.InvocationID, answer.Turn.Terminal)
	case <-time.After(250 * time.Millisecond):
	}
}

// receiptAddress reports the address the receipt run drives.
func receiptAddress() event.Address {
	return event.Address{AgentID: receiptEntryAgent, SessionID: receiptSession}
}

// TestWaitAnswerEscapesTheLoopThatEnded pins the closure a stop promises to the entries waiting on the segment its loop flew:
// - negative: a loop that ended bears no wait that blocks on it — a wait for an input no segment will ever consume answers instead of standing there
// - positive: the segment the loop left flying is closed by that loop, so the input it consumed answers the named cancellation
// - the abandoned segment writes nothing: no output fact lands and the delivery face is handed nothing, so a restart still owes the input it read
func TestWaitAnswerEscapesTheLoopThatEnded(t *testing.T) {
	behaviour := newReceiptScript(
		receiptStep{calls: []model.ToolCall{receiptCall(receiptCallID, receiptAdmitName)}},
	)
	admit := &receiptAdmit{taskID: receiptTask, admitted: make(chan struct{}, 1), holdCancel: true}
	rig := newReceiptRig(t, behaviour, []trpctool.Tool{admit})
	addr := receiptAddress()
	key := rig.landInput(addr, receiptInput)
	consumer := rig.consumers.Ensure(addr)
	if consumer == nil {
		t.Fatalf("the instance of %s/%s = nil, want one instance to fly the material", addr.AgentID, addr.SessionID)
	}
	consumer.Wake()
	admit.awaitAdmission(t)
	if consumer.Resting() {
		t.Fatal("the address reads resting while the segment that admitted the call still flies")
	}

	stopLoopAndJoin(rig.loop)
	select {
	case <-consumer.done:
	default:
		t.Fatal("the stop of the set returned beside a loop that still runs")
	}
	if !consumer.Resting() {
		t.Fatal("the loop reads not resting after it closed the segment it flew")
	}

	answer, err := consumer.WaitAnswer(context.Background(), []event.EventID{key})
	if !errors.Is(err, ErrSegmentCancelled) {
		t.Fatalf("the wait on the abandoned segment = (%+v, %v), want the named ErrSegmentCancelled", answer, err)
	}
	if answer.Turn.Terminal != model.KindCancelled {
		t.Fatalf("the abandoned turn reads terminal %v, want %v", answer.Turn.Terminal, model.KindCancelled)
	}
	if len(answer.Consumed) != 1 || answer.Consumed[0] != key {
		t.Fatalf("the abandoned segment names the inputs it consumed as %v, want the one it pulled (%q)", answer.Consumed, key)
	}

	escaped := make(chan error, 1)
	go func() {
		_, err := consumer.WaitAnswer(context.Background(), []event.EventID{"an-input-no-segment-will-consume"})
		escaped <- err
	}()
	select {
	case err := <-escaped:
		if !errors.Is(err, ErrSegmentCancelled) {
			t.Fatalf("the wait no segment will answer = %v, want the named ErrSegmentCancelled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the wait blocked beside a loop that already ended, want the named cancellation as its escape")
	}

	if landed := receiptOutputFacts(rig.history, addr); landed != 0 {
		t.Fatalf("agent_output facts of the abandoned segment = %d, want none: the input it read stays owed on the chain", landed)
	}
	rig.expectNoAnswer(t, "the abandoned segment handed a turn to the delivery face it never committed")
}

// receiptOutputFacts counts the agent_output facts one address committed.
func receiptOutputFacts(history *invariantLoopHistory, addr event.Address) int {
	count := 0
	for _, evt := range history.SessionFacts(addr) {
		if evt.Type == event.TypeAgentOutput {
			count++
		}
	}
	return count
}

// TestOneInstancePerAddressAcrossSets pins the one-instance rule over the loop rather than over one set of instances:
// - a second set mounted over the same loop answers the instance the loop already drives instead of starting a second driver of the same decisions
// - one address carries exactly one instance however many sets ask for it, and one input drives exactly one decision
// - a set beside the driving set of the loop mounts nothing of its own, so the attach never stands between two drivers of one address
func TestOneInstancePerAddressAcrossSets(t *testing.T) {
	t.Run("a second set answers the instance the loop already drives", func(t *testing.T) {
		rig := newResidentInstanceRig(t)
		addr := rig.otherAddress()
		first := rig.consumers.Ensure(addr)
		if first == nil {
			t.Fatalf("the instance of %s/%s = nil, want one instance", addr.AgentID, addr.SessionID)
		}
		other := rig.restart(t)
		second := other.Ensure(addr)
		if second == nil {
			t.Fatal("a second set mounted over the same loop answered no instance for the address it already drives")
		}
		if first != second {
			t.Fatal("a second set mounted a second driver of one address, want the instance the loop already carries")
		}
		rig.loop.mu.Lock()
		mounted := len(rig.loop.instances)
		rig.loop.mu.Unlock()
		if mounted != 1 {
			t.Fatalf("instances the loop holds for one address = %d, want exactly one", mounted)
		}

		rig.landInput(addr, residentInstanceInput)
		first.Wake()
		second.Wake()
		rig.awaitAnswer(t, addr)
		if got := len(rig.behaviour.requestMessages()); got != 1 {
			t.Fatalf("model decisions of one address = %d, want the one its single instance drove", got)
		}
		if got := len(rig.outputs(addr)); got != 1 {
			t.Fatalf("agent_output facts of one address = %d, want one closed segment", got)
		}
	})

	t.Run("a set beside the driving set mounts nothing", func(t *testing.T) {
		rig := newResidentInstanceRig(t)
		rig.loop.SetConsumers(rig.consumers)
		addr := rig.otherAddress()
		if driver := rig.consumers.Ensure(addr); driver == nil {
			t.Fatalf("the driving set mounted no instance for %s/%s", addr.AgentID, addr.SessionID)
		}
		other := rig.restart(t)
		elsewhere := event.Address{AgentID: residentInstanceOther, SessionID: "session-beside-the-driving-set"}
		if got := other.Ensure(elsewhere); got != nil {
			t.Fatal("a set beside the driving set opened a driver of its own, want none: the close of the loop would not stop it")
		}
		if got := other.Ensure(addr); got == nil {
			t.Fatal("a set beside the driving set answered no instance for an address the loop already drives")
		}
	})
}

// TestLateWaitReadsAnAnswerPastTheSegmentWindow pins the answer index of one loop as the keys its segments consumed:
// - positive: an entry that starts waiting long after its segment closed still reads the answer of the segment that consumed its input
// - the count of segments that closed between the two is past the sixteen a recent-segment window kept, so the answer survives the segments beside it
// - the body the answer carries is the one its own segment produced, not the text the chain ends at
func TestLateWaitReadsAnAnswerPastTheSegmentWindow(t *testing.T) {
	rig := newResidentInstanceRig(t)
	addr := rig.otherAddress()
	consumer := rig.consumers.Ensure(addr)
	if consumer == nil {
		t.Fatalf("the instance of %s/%s = nil, want one instance", addr.AgentID, addr.SessionID)
	}
	const segments = 20
	keys := make([]event.EventID, 0, segments)
	for index := 0; index < segments; index++ {
		key := rig.landInput(addr, fmt.Sprintf("the input that opened segment %d", index))
		keys = append(keys, key)
		consumer.Wake()
		answer := rig.awaitAnswer(t, addr)
		if answer.Err != nil {
			t.Fatalf("segment %d of %s closed beside %v, want a completed turn", index, addr.SessionID, answer.Err)
		}
		if len(answer.Consumed) != 1 || answer.Consumed[0] != key {
			t.Fatalf("segment %d of %s consumed %v, want the material that landed at %q", index, addr.SessionID, answer.Consumed, key)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	answer, err := consumer.WaitAnswer(ctx, keys[:1])
	if err != nil {
		t.Fatalf("a wait starting %d segments after its own closed = %v, want the answer of the segment that consumed the input",
			segments-1, err)
	}
	if want := event.InvocationID(string(addr.SessionID) + "#c1"); answer.Turn.InvocationID != want {
		t.Fatalf("the late wait answered the segment %q, want the one that consumed its input (%q)", answer.Turn.InvocationID, want)
	}
	if answer.Body != residentInstanceAnswer {
		t.Fatalf("the late wait read the body %q, want the one its own segment produced (%q)", answer.Body, residentInstanceAnswer)
	}
}

// TestWaitAnswerSurvivesAnswerCacheEviction pins that a late wait reads its answer from the output fact after the cache drops it.
// - the segment that consumed the input closes and its answer is indexed, as the wait beside it reads
// - the answer index is dropped whole, so the wait below starts with no entry in memory
// - positive: the late wait reads the same invocation identity and body from the agent_output fact
// - the rebuild reads and never drives: no second model request and no second output fact stand beside it
// - negative: an output fact that records no input relation answers no key, so the wait keeps waiting
func TestWaitAnswerSurvivesAnswerCacheEviction(t *testing.T) {
	rig := newResidentInstanceRig(t)
	addr := rig.otherAddress()
	consumer := rig.consumers.Ensure(addr)
	if consumer == nil {
		t.Fatalf("the instance of %s/%s = nil, want one instance to drive the material", addr.AgentID, addr.SessionID)
	}
	key := rig.landInput(addr, residentInstanceInput)
	consumer.Wake()
	closed := rig.awaitAnswer(t, addr)
	if closed.Err != nil {
		t.Fatalf("the segment of %s closed beside %v, want a completed turn", addr.SessionID, closed.Err)
	}
	if len(closed.Consumed) != 1 || closed.Consumed[0] != key {
		t.Fatalf("the closed segment consumed %v, want the material that landed at %q", closed.Consumed, key)
	}
	evictAnswers(consumer)
	consumer.mu.Lock()
	cached := len(consumer.answers)
	consumer.mu.Unlock()
	if cached != 0 {
		t.Fatalf("the answer index of %s holds %d entries after the eviction, want none: the wait must read the chain", addr.SessionID, cached)
	}
	if got := len(rig.outputs(addr)); got != 1 {
		t.Fatalf("agent_output facts of %s = %d, want the one that closed the segment", addr.SessionID, got)
	}
	served := len(rig.behaviour.requestMessages())

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	answer, err := consumer.WaitAnswer(ctx, []event.EventID{key})
	if err != nil {
		t.Fatalf("the wait that starts after the answer cache evicted = %v, want the answer its output fact still carries", err)
	}
	if answer.Turn.InvocationID != closed.Turn.InvocationID {
		t.Fatalf("the rebuilt answer names the turn %q, want the one that consumed the input (%q)",
			answer.Turn.InvocationID, closed.Turn.InvocationID)
	}
	if answer.Body != closed.Body {
		t.Fatalf("the rebuilt answer carries the body %q, want the one the segment produced (%q)", answer.Body, closed.Body)
	}
	if len(answer.Consumed) != 1 || answer.Consumed[0] != key {
		t.Fatalf("the rebuilt answer names the inputs %v, want the one that closed the segment (%q)", answer.Consumed, key)
	}
	if got := len(rig.outputs(addr)); got != 1 {
		t.Fatalf("agent_output facts after the rebuilt wait = %d, want the one that stood before: a read adds no fact", got)
	}
	if got := len(rig.behaviour.requestMessages()); got != served {
		t.Fatalf("model requests after the rebuilt wait = %d, want the %d that stood before: a read starts no segment", got, served)
	}

	rig.history.land(event.Event{
		Key:          rig.mint(addr),
		Type:         event.TypeAgentOutput,
		Timestamp:    time.Now(),
		Message:      model.Message{Role: model.RoleAssistant, Content: "an output committed before the relation was recorded"},
		Owner:        addr,
		Source:       addr,
		Target:       addr,
		InvocationID: event.InvocationID(string(addr.SessionID) + "#legacy"),
	})
	legacy, legacyCancel := context.WithTimeout(context.Background(), residentInstanceQuietWindow)
	defer legacyCancel()
	if _, err := consumer.WaitAnswer(legacy, []event.EventID{"an-input-no-output-records"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the wait a metadata-less output never records = %v, want it to keep waiting instead of answering", err)
	}
}

// TestChainRebuildCarriesFullTurnMetadata pins that a late wait rebuilds every stable field of the turn its segment closed.
// - a completed segment closes and its answer is indexed, as the wait beside the segment reads it
// - a failed segment closes with the cause its own decision reported
// - the answer index is dropped whole, so each wait below starts with no entry in memory
// - positive: the late wait rebuilds the invocation, decisions, terminal, failure, closing round, lineage, keys and body field by field
// - the rebuild reads the fact and never derives a field from the wait: neither turn loses the metadata the chain carries
func TestChainRebuildCarriesFullTurnMetadata(t *testing.T) {
	t.Run("a completed segment rebuilds its turn", func(t *testing.T) {
		rig := newResidentInstanceRig(t)
		addr := rig.otherAddress()
		key := rig.landInput(addr, residentInstanceInput)
		expectRebuiltTurnMetadata(t, rig, addr, key, model.KindCompleted)
	})

	t.Run("a failed segment rebuilds its cause", func(t *testing.T) {
		rig := newResidentInstanceRigWithModel(t, newInvariantLoopModel("", errors.New("agent: the model entry refused the request")))
		addr := rig.otherAddress()
		key := rig.landNotice(addr, residentInstanceNotice)
		expectRebuiltTurnMetadata(t, rig, addr, key, model.KindFailed)
	})
}

// expectRebuiltTurnMetadata closes one segment of the address, drops the answer
// index so the next wait reads the chain alone, and pins the rebuilt answer to
// the segment answer the delivery face read, field by field.
func expectRebuiltTurnMetadata(t *testing.T, rig *residentInstanceRig, addr event.Address, key event.EventID, want model.Kind) {
	t.Helper()
	consumer := rig.consumers.Ensure(addr)
	if consumer == nil {
		t.Fatalf("the instance of %s/%s = nil, want one instance to drive the material", addr.AgentID, addr.SessionID)
	}
	consumer.Wake()
	closed := rig.awaitAnswer(t, addr)
	if closed.Err != nil {
		t.Fatalf("the segment of %s closed beside %v, want the turn its agent_output records", addr.SessionID, closed.Err)
	}
	if closed.Turn.Terminal != want {
		t.Fatalf("the segment of %s closed on %v, want the %v terminal its output records", addr.SessionID, closed.Turn.Terminal, want)
	}
	if closed.Turn.DecisionCount == 0 {
		t.Fatalf("the segment of %s reports no decisions, want the count its closing round ran", addr.SessionID)
	}
	if want == model.KindFailed && closed.Turn.Failure == "" {
		t.Fatalf("the failed segment of %s reports no cause, want the cause its decision reported", addr.SessionID)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		consumer.mu.Lock()
		_, indexed := consumer.answers[key]
		consumer.mu.Unlock()
		if indexed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the closed answer of %q never entered the answer index", key)
		}
		time.Sleep(time.Millisecond)
	}
	evictAnswers(consumer)
	consumer.mu.Lock()
	cached := len(consumer.answers)
	consumer.mu.Unlock()
	if cached != 0 {
		t.Fatalf("the answer index of %s holds %d entries after the eviction, want none: the wait must read the chain", addr.SessionID, cached)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rebuilt, err := consumer.WaitAnswer(ctx, []event.EventID{key})
	if err != nil {
		t.Fatalf("the wait that starts after the answer cache evicted = %v, want the answer its output fact still carries", err)
	}
	if rebuilt.Turn.InvocationID != closed.Turn.InvocationID {
		t.Fatalf("the rebuilt answer names the turn %q, want the one that consumed the input (%q)",
			rebuilt.Turn.InvocationID, closed.Turn.InvocationID)
	}
	if rebuilt.Turn.DecisionCount != closed.Turn.DecisionCount {
		t.Fatalf("the rebuilt turn ran %d decisions, want the %d the closed segment ran",
			rebuilt.Turn.DecisionCount, closed.Turn.DecisionCount)
	}
	if rebuilt.Turn.Terminal != closed.Turn.Terminal {
		t.Fatalf("the rebuilt turn ended on %v, want the %v the closed segment delivered",
			rebuilt.Turn.Terminal, closed.Turn.Terminal)
	}
	if rebuilt.Turn.Failure != closed.Turn.Failure {
		t.Fatalf("the rebuilt turn reports the cause %q, want the closed segment's %q",
			rebuilt.Turn.Failure, closed.Turn.Failure)
	}
	if rebuilt.Turn.FinalRound != closed.Turn.FinalRound {
		t.Fatalf("the rebuilt turn names the closing round %q, want the closed segment's %q",
			rebuilt.Turn.FinalRound, closed.Turn.FinalRound)
	}
	if rebuilt.Trigger != closed.Trigger {
		t.Fatalf("the rebuilt answer carries the trigger %q, want the closed segment's %q",
			rebuilt.Trigger, closed.Trigger)
	}
	if rebuilt.Body != closed.Body {
		t.Fatalf("the rebuilt answer carries the body %q, want the one the segment produced (%q)", rebuilt.Body, closed.Body)
	}
	if len(rebuilt.Consumed) != 1 || rebuilt.Consumed[0] != key {
		t.Fatalf("the rebuilt answer names the inputs %v, want the one that closed the segment (%q)", rebuilt.Consumed, key)
	}
}

// TestWaitAnswerNeverReturnsNeighbourAnswer pins that a wait reads the answer of the segment that consumed its key, never a neighbour's.
// - two segments close on one address, each consuming its own input
// - the answer index is dropped, so every wait below reads the chain alone
// - positive: each key reads the turn of the segment that consumed it, with its own invocation identity
// - negative: the wait on the earlier key never answers the later neighbour's turn
func TestWaitAnswerNeverReturnsNeighbourAnswer(t *testing.T) {
	rig := newResidentInstanceRig(t)
	addr := rig.otherAddress()
	consumer := rig.consumers.Ensure(addr)
	if consumer == nil {
		t.Fatalf("the instance of %s/%s = nil, want one instance to drive the material", addr.AgentID, addr.SessionID)
	}
	firstKey := rig.landInput(addr, "the first input of the address")
	consumer.Wake()
	first := rig.awaitAnswer(t, addr)
	if first.Err != nil {
		t.Fatalf("the first segment of %s closed beside %v, want a completed turn", addr.SessionID, first.Err)
	}
	secondKey := rig.landInput(addr, "the second input of the address")
	consumer.Wake()
	second := rig.awaitAnswer(t, addr)
	if second.Err != nil {
		t.Fatalf("the second segment of %s closed beside %v, want a completed turn", addr.SessionID, second.Err)
	}
	if first.Turn.InvocationID == second.Turn.InvocationID {
		t.Fatalf("both segments answered under %q, want two closed segments of the address", first.Turn.InvocationID)
	}
	evictAnswers(consumer)
	for _, probe := range []struct {
		name string
		key  event.EventID
		want SegmentAnswer
	}{
		{name: "the earlier key", key: firstKey, want: first},
		{name: "the later key", key: secondKey, want: second},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		answer, err := consumer.WaitAnswer(ctx, []event.EventID{probe.key})
		cancel()
		if err != nil {
			t.Fatalf("the wait on %s = %v, want the answer of the segment that consumed it", probe.name, err)
		}
		if answer.Turn.InvocationID != probe.want.Turn.InvocationID {
			t.Fatalf("the wait on %s answered the segment %q, want the one that consumed it (%q)",
				probe.name, answer.Turn.InvocationID, probe.want.Turn.InvocationID)
		}
		if answer.Body != probe.want.Body {
			t.Fatalf("the wait on %s read the body %q, want the one its own segment produced (%q)",
				probe.name, answer.Body, probe.want.Body)
		}
		if len(answer.Consumed) != 1 || answer.Consumed[0] != probe.key {
			t.Fatalf("the wait on %s named the inputs %v, want the one that closed its segment (%q)",
				probe.name, answer.Consumed, probe.key)
		}
	}
}

// TestEvictionKeepsUnrecoverableAnswers pins that the answer cache keeps the answers no output fact can rebuild.
// - negative: a segment whose agent_output the ledger refused closes failed and leaves no fact recording its input
// - the answer is aged past answerTTL, as a wait that starts long after its segment closed reads it
// - positive: the wait on the same input still reads the failed turn instead of waiting forever
// - the only copy of the result stays indexed after the read, because no output fact can rebuild it
// - the window judges the same way: after answerWindow further answers close, the rebuildable oldest is evicted
// - positive: the evicted recoverable answer is rebuilt from its output fact, so keeping the only copy narrows the window
func TestEvictionKeepsUnrecoverableAnswers(t *testing.T) {
	const probeBudget = 5 * time.Second

	t.Run("the ttl keeps the only copy of a refused turn", func(t *testing.T) {
		rig := newResidentInstanceRig(t)
		addr := rig.otherAddress()
		rig.loop.SetFactCommitter(factCommitterOf(func(evt event.Event) (event.EventID, error) {
			if evt.Type == event.TypeAgentOutput {
				return "", errors.New("the ledger refused the turn-end fact")
			}
			return rig.commit(evt)
		}))
		key := rig.landInput(addr, residentInstanceInput)
		consumer := rig.consumers.Ensure(addr)
		if consumer == nil {
			t.Fatalf("the instance of %s/%s = nil, want one instance to drive the material", addr.AgentID, addr.SessionID)
		}
		consumer.Wake()
		closed := rig.awaitAnswer(t, addr)
		if closed.Err == nil || closed.Turn.Terminal != model.KindFailed {
			t.Fatalf("the segment whose output fact the ledger refused = (%+v, %v), want a failed turn", closed.Turn, closed.Err)
		}
		if got := len(rig.outputs(addr)); got != 0 {
			t.Fatalf("agent_output facts of %s = %d, want none: the chain cannot rebuild an answer no fact records", addr.SessionID, got)
		}
		if len(closed.Consumed) != 1 || closed.Consumed[0] != key {
			t.Fatalf("the refused segment consumed %v, want the material that landed at %q", closed.Consumed, key)
		}

		ageAnswer(t, consumer, key)
		ctx, cancel := context.WithTimeout(context.Background(), probeBudget)
		defer cancel()
		answer, err := consumer.WaitAnswer(ctx, []event.EventID{key})
		if errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the wait on the input of the refused turn outlived the %s probe: the ttl evicted the one answer no output fact can rebuild", probeBudget)
		}
		if !errors.Is(err, closed.Err) {
			t.Fatalf("the wait on the input of the refused turn = %v, want the failure its own segment closed on (%v)", err, closed.Err)
		}
		if answer.Turn.InvocationID != closed.Turn.InvocationID || answer.Turn.Terminal != model.KindFailed {
			t.Fatalf("the kept answer = (%q, %v), want the turn of the refused segment (%q, %v)",
				answer.Turn.InvocationID, answer.Turn.Terminal, closed.Turn.InvocationID, model.KindFailed)
		}
		consumer.mu.Lock()
		_, retained := consumer.answers[key]
		consumer.mu.Unlock()
		if !retained {
			t.Fatalf("the only copy of the refused turn left the answer index after the wait, want it kept past %s", answerTTL)
		}
	})

	t.Run("the window keeps the only copy of a refused turn", func(t *testing.T) {
		rig := newResidentInstanceRig(t)
		addr := rig.otherAddress()
		refused := false
		rig.loop.SetFactCommitter(factCommitterOf(func(evt event.Event) (event.EventID, error) {
			if evt.Type == event.TypeAgentOutput && !refused {
				refused = true
				return "", errors.New("the ledger refused the first turn-end fact")
			}
			return rig.commit(evt)
		}))
		key := rig.landInput(addr, residentInstanceInput)
		consumer := rig.consumers.Ensure(addr)
		if consumer == nil {
			t.Fatalf("the instance of %s/%s = nil, want one instance to drive the material", addr.AgentID, addr.SessionID)
		}
		consumer.Wake()
		closed := rig.awaitAnswer(t, addr)
		if closed.Err == nil || closed.Turn.Terminal != model.KindFailed {
			t.Fatalf("the first segment of %s = (%+v, %v), want the failed turn the refused output answers", addr.SessionID, closed.Turn, closed.Err)
		}
		keys := make([]event.EventID, 0, answerWindow)
		for index := 0; index < answerWindow; index++ {
			keys = append(keys, rig.landInput(addr, fmt.Sprintf("the material that closed answer %d past the refused one", index)))
			consumer.Wake()
			answer := rig.awaitAnswer(t, addr)
			if answer.Err != nil {
				t.Fatalf("answer %d of %s closed beside %v, want the completed turn its output fact records", index, addr.SessionID, answer.Err)
			}
		}

		ctx, cancel := context.WithTimeout(context.Background(), probeBudget)
		defer cancel()
		answer, err := consumer.WaitAnswer(ctx, []event.EventID{key})
		if errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the wait on the input of the refused turn outlived the %s probe: the window evicted the one answer no output fact can rebuild after %d answers closed beside it", probeBudget, answerWindow)
		}
		if !errors.Is(err, closed.Err) {
			t.Fatalf("the wait on the input of the refused turn = %v, want the failure its own segment closed on (%v)", err, closed.Err)
		}
		if answer.Turn.InvocationID != closed.Turn.InvocationID {
			t.Fatalf("the kept answer names the turn %q, want the refused one (%q)", answer.Turn.InvocationID, closed.Turn.InvocationID)
		}
		consumer.mu.Lock()
		_, refusedRetained := consumer.answers[key]
		_, rebuildableRetained := consumer.answers[keys[0]]
		retained := len(consumer.order)
		consumer.mu.Unlock()
		if !refusedRetained {
			t.Fatalf("the window dropped the only copy of the refused turn after %d further answers closed, want it kept", answerWindow)
		}
		if rebuildableRetained {
			t.Fatalf("the window kept every answer, want the oldest answer the chain rebuilds (%q) evicted beside the refused one", keys[0])
		}
		if retained != answerWindow {
			t.Fatalf("the window retained %d answers, want the %d it bounds the rebuildable answers to", retained, answerWindow)
		}

		rebuilt, err := consumer.WaitAnswer(ctx, []event.EventID{keys[0]})
		if err != nil {
			t.Fatalf("the wait on the evicted rebuildable answer = %v, want the answer of its output fact", err)
		}
		if rebuilt.Turn.InvocationID == "" || rebuilt.Body != residentInstanceAnswer {
			t.Fatalf("the rebuilt answer = (%q, %q), want the turn of the segment that consumed the input and its body", rebuilt.Turn.InvocationID, rebuilt.Body)
		}
	})

	t.Run("the ttl still drops an answer the chain rebuilds", func(t *testing.T) {
		rig := newResidentInstanceRig(t)
		addr := rig.otherAddress()
		key := rig.landInput(addr, residentInstanceInput)
		consumer := rig.consumers.Ensure(addr)
		if consumer == nil {
			t.Fatalf("the instance of %s/%s = nil, want one instance to drive the material", addr.AgentID, addr.SessionID)
		}
		consumer.Wake()
		closed := rig.awaitAnswer(t, addr)
		if closed.Err != nil {
			t.Fatalf("the segment of %s closed beside %v, want a completed turn", addr.SessionID, closed.Err)
		}
		if got := len(rig.outputs(addr)); got != 1 {
			t.Fatalf("agent_output facts of %s = %d, want the one that records the answer", addr.SessionID, got)
		}

		ageAnswer(t, consumer, key)
		ctx, cancel := context.WithTimeout(context.Background(), probeBudget)
		defer cancel()
		answer, err := consumer.WaitAnswer(ctx, []event.EventID{key})
		if err != nil {
			t.Fatalf("the wait on the rebuildable answer past %s = %v, want the answer its output fact records", answerTTL, err)
		}
		if answer.Turn.InvocationID != closed.Turn.InvocationID || answer.Body != closed.Body {
			t.Fatalf("the rebuilt answer = (%q, %q), want the turn of the segment that consumed the input (%q, %q)",
				answer.Turn.InvocationID, answer.Body, closed.Turn.InvocationID, closed.Body)
		}
		consumer.mu.Lock()
		_, cached := consumer.answers[key]
		retained := len(consumer.order)
		consumer.mu.Unlock()
		if cached || retained != 0 {
			t.Fatalf("the ttl kept a rebuildable answer (%v, %d retained), want it evicted and the chain read", cached, retained)
		}
	})
}

// ageAnswer moves the answer indexed for one input past answerTTL, the way an entry
// that starts waiting long after its segment closed reads it.
func ageAnswer(t *testing.T, consumer *Consumer, key event.EventID) {
	t.Helper()
	consumer.mu.Lock()
	closed, held := consumer.answers[key]
	if held {
		closed.at = time.Now().Add(-answerTTL - time.Second)
	}
	consumer.mu.Unlock()
	if !held {
		t.Fatalf("no closed answer is indexed for %q, want the answer its segment closed on", key)
	}
}

// evictAnswers drops every closed answer the consumer indexed, the way the answer
// window or the answer ttl drops one: the output facts stay on the chain, and only
// the process-internal acceleration is gone.
func evictAnswers(consumer *Consumer) {
	consumer.mu.Lock()
	defer consumer.mu.Unlock()
	for _, closed := range append([]*closedAnswer(nil), consumer.order...) {
		consumer.forgetAnswerLocked(closed)
	}
}

// TestStopResidentsClosesWhatTheLoopMounted pins the stop of the resident set a loop mounted for itself:
// - negative: a resident loop beside a flying segment reads not resting, so a close reading the criterion first would judge it at rest
// - positive: the stop answers only once the loop returned, so the segment it flew is closed and joined before the stop returns
// - the address mounts nothing after the stop, and the wait on the input the segment consumed answers the named cancellation
// - the resident set a loop mounted for itself is the set the close of a run stops before it reads that criterion
func TestStopResidentsClosesWhatTheLoopMounted(t *testing.T) {
	behaviour := newReceiptScript(
		receiptStep{calls: []model.ToolCall{receiptCall(receiptCallID, receiptAdmitName)}},
	)
	admit := &receiptAdmit{taskID: receiptTask, admitted: make(chan struct{}, 1), holdCancel: true}
	rig := newReceiptRig(t, behaviour, []trpctool.Tool{admit})
	addr := receiptAddress()
	residents := rig.loop.residentOf()
	if residents == nil {
		t.Fatal("a loop beside no attached set mounted no resident set of its own")
	}
	key := rig.landInput(addr, receiptInput)
	consumer := residents.Ensure(addr)
	if consumer == nil {
		t.Fatalf("the resident set mounted no instance for %s/%s", addr.AgentID, addr.SessionID)
	}
	consumer.Wake()
	admit.awaitAdmission(t)
	if consumer.Resting() {
		t.Fatal("the resident loop reads resting while the segment it flies still admits a call")
	}

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		stopLoopAndJoin(rig.loop)
	}()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("the stop of the residents never returned beside the loop it cancelled")
	}
	select {
	case <-consumer.done:
	default:
		t.Fatal("the stop of the residents answered beside a loop that still runs")
	}
	if got := residents.Ensure(addr); got != nil {
		t.Fatalf("a stopped resident set mounted an instance for %s again, want none", addr.SessionID)
	}
	rig.loop.mu.Lock()
	_, addrHeld := rig.loop.instances[addr]
	rig.loop.mu.Unlock()
	if addrHeld {
		t.Fatal("the loop still names a driver for the address it stopped")
	}
	if _, err := consumer.WaitAnswer(context.Background(), []event.EventID{key}); !errors.Is(err, ErrSegmentCancelled) {
		t.Fatalf("the wait on the segment the stop closed = %v, want the named ErrSegmentCancelled", err)
	}
	if got := receiptOutputFacts(rig.history, addr); got != 0 {
		t.Fatalf("agent_output facts of %s beside the stop = %d, want none: the input the abandoned segment read stays owed on the chain",
			addr.SessionID, got)
	}
}

// TestTheConsumersTurnIsAWriterOfTheRun pins the registration the close of a run reads one consuming loop through:
// - positive: a loop in the turn of work between one wake and the next wait stands in the writer ledger of the run
// - a close therefore reads a run that still consumes as a writer that has not stopped
// - negative: the registration closes only when that work really ended: a loop the ledger does not name returned to its wait
// - the name the ledger reports is the address the loop consumes, so the clause a close leaves open names the writer that left it open
func TestTheConsumersTurnIsAWriterOfTheRun(t *testing.T) {
	behaviour := newParkingLoopModel()
	defer behaviour.release()
	rig := newResidentInstanceRigWithModel(t, behaviour)

	addr := rig.otherAddress()
	rig.landInput(addr, residentInstanceInput)
	consumer := rig.consumers.Ensure(addr)
	if consumer == nil {
		t.Fatalf("the instance of %s/%s = nil, want one instance to fly a decision", addr.AgentID, addr.SessionID)
	}
	consumer.Wake()
	select {
	case <-behaviour.entered:
	case <-time.After(10 * time.Second):
		t.Fatalf("no model decision of %s/%s started: the material that landed drove nothing", addr.AgentID, addr.SessionID)
	}
	stopped, names := rig.loop.stopped()
	if stopped {
		t.Fatal("the ledger reports every writer stopped while a consumer loop holds a decision in flight")
	}
	want := "consumer:" + string(addr.AgentID) + "/" + string(addr.SessionID)
	found := false
	for _, name := range names {
		if name == want {
			found = true
		}
	}
	if !found {
		t.Fatalf("the writers the close reads as open = %v, want the consuming loop of %q among them", names, want)
	}

	joined := make(chan struct{})
	go func() {
		defer close(joined)
		stopLoopAndJoin(rig.loop)
	}()
	behaviour.release()
	select {
	case <-joined:
	case <-time.After(10 * time.Second):
		t.Fatal("the stop of the set never returned beside the loop it cancelled")
	}
	select {
	case <-consumer.done:
	default:
		t.Fatal("the set answered its stop beside a loop that still runs")
	}
	if stopped, names := rig.loop.stopped(); !stopped {
		t.Fatalf("the ledger still names the writers %v after every loop returned, want every registration closed", names)
	}
}

// TestPendingInputsReadsTheChainBack pins that the input rounds a chain still owes a drive are read off the chain itself.
// - every driving fact past the last agent_output the chain committed is a round with no answer
// - a consumption position kept in memory alone answers no round for a restarted process
func TestPendingInputsReadsTheChainBack(t *testing.T) {
	pullPending := func(facts []event.Event) []event.Event {
		addr := event.Address{AgentID: "pending-agent", SessionID: "pending-session"}
		history := newInvariantLoopHistory()
		for _, evt := range facts {
			evt.Owner = addr
			evt.Source = addr
			evt.Target = addr
			history.land(evt)
		}
		loop := NewLoop(nil, state.NewOccupancy(), "instance-pending")
		loop.SetChain(history)
		pull, err := newConsumer(addr, loop, nil).pullDriving()
		if err != nil {
			t.Fatalf("pullDriving: %v", err)
		}
		return pull.driving
	}

	t.Run("a chain beside no answer drives every input round it holds", func(t *testing.T) {
		facts := []event.Event{drivingInput("input-1"), drivingNotice("notice-1")}
		if got := keysOf(pullPending(facts)); len(got) != 2 || got[0] != "input-1" || got[1] != "notice-1" {
			t.Fatalf("pending inputs = %v, want both rounds the chain opened at its head", got)
		}
	})

	t.Run("an input past the last answer is a round with no answer", func(t *testing.T) {
		facts := []event.Event{drivingInput("input-1"), answerOf("answer-1"), drivingInput("input-2")}
		if got := keysOf(pullPending(facts)); len(got) != 1 || got[0] != "input-2" {
			t.Fatalf("pending inputs = %v, want only the round the answer did not close", got)
		}
	})

	t.Run("an answer that closes the round leaves nothing pending", func(t *testing.T) {
		facts := []event.Event{drivingInput("input-1"), answerOf("answer-1")}
		if got := keysOf(pullPending(facts)); len(got) != 0 {
			t.Fatalf("pending inputs = %v, want none: the answer closed the round", got)
		}
	})

	t.Run("a fact that starts no range is pending never", func(t *testing.T) {
		facts := []event.Event{answerOf("answer-1"), reasoningOf("reasoning-1"), noticeOf("notice-material")}
		if got := keysOf(pullPending(facts)); len(got) != 0 {
			t.Fatalf("pending inputs = %v, want none: these facts belong to the round that committed them", got)
		}
	})
}

// TestRestingCoversThePassBeforeTheSegment pins that a loop between its pull and the segment it opens is a writer at work.
func TestRestingCoversThePassBeforeTheSegment(t *testing.T) {
	consumer := &Consumer{wake: make(chan struct{}, 1)}
	if !consumer.Resting() {
		t.Fatal("a loop between segments with no wake waiting = not resting, want it resting")
	}
	consumer.setBusy(true)
	if consumer.Resting() {
		t.Fatal("a loop inside a consumption pass = resting, want a writer at work")
	}
	consumer.setBusy(false)
	if !consumer.Resting() {
		t.Fatal("a loop that left its consumption pass = not resting, want it resting again")
	}
}

// TestRestingCoversTheWakeTakenBeforeThePass pins that a wake taken off the channel is still the pass the loop owes.
// - positive: a wake the channel accepted is a pass the loop will enter, so the wait before it is a writer at work
// - negative: the token leaving the channel is not the pass ending; only entering the pass rests the loop
// - the merged wake of a full channel queues no second pass: the one token already owes a pass
func TestRestingCoversTheWakeTakenBeforeThePass(t *testing.T) {
	consumer := &Consumer{wake: make(chan struct{}, 1)}
	if !consumer.Resting() {
		t.Fatal("a loop beside no wake and no pass = not resting, want it resting")
	}
	consumer.Wake()
	if consumer.Resting() {
		t.Fatal("a loop beside a queued wake = resting, want the pass it owes to count")
	}
	<-consumer.wake
	if consumer.Resting() {
		t.Fatal("a loop that took its wake and has not entered the pass = resting, want a writer at work")
	}
	consumer.takePass()
	if !consumer.Resting() {
		t.Fatal("a loop that entered the pass its wake queued = not resting, want it resting between passes")
	}
	consumer.Wake()
	consumer.Wake()
	consumer.mu.Lock()
	pending := consumer.pendingPass
	consumer.mu.Unlock()
	if pending != 1 {
		t.Fatalf("the passes a merged wake queued = %d, want the one pass the channel accepted", pending)
	}
}

// drivingInput is one entry input fact, which starts a range.
func drivingInput(key string) event.Event {
	return event.Event{Key: event.EventID(key), Type: event.TypeExternalInput}
}

// drivingNotice is one notification fact an unattended follow-up commits as the
// material its drive reads at the head, which starts a range too.
func drivingNotice(key string) event.Event {
	return event.Event{
		Key:  event.EventID(key),
		Type: event.TypeFeedback,
		Meta: map[string]string{event.MetaKeyTriggerSource: "task"},
	}
}

// noticeOf is a notice fact a running call admits, which belongs to the range in
// flight and never opens one.
func noticeOf(key string) event.Event {
	return event.Event{Key: event.EventID(key), Type: event.TypeFeedback}
}

// answerOf is one agent_output fact: the boundary a round closes on.
func answerOf(key string) event.Event {
	return event.Event{Key: event.EventID(key), Type: event.TypeAgentOutput}
}

// reasoningOf is one thinking-plan fact of a round in flight, which starts no range.
func reasoningOf(key string) event.Event {
	return event.Event{Key: event.EventID(key), Type: event.TypeThinkingPlan}
}

// keysOf reports the identities of one set of events in the order given.
func keysOf(events []event.Event) []string {
	out := make([]string, 0, len(events))
	for _, evt := range events {
		out = append(out, string(evt.Key))
	}
	return out
}

// TestIdleMountConsumesFirstEvent pins that a fact which arrived before its address was mounted needs no second event.
// - the event lands on an idle address, before any consumer exists for it
// - the first mount of that address reads the chain and drives the event
// - no wake and no second event stands beside the one request the event drives
func TestIdleMountConsumesFirstEvent(t *testing.T) {
	rig := newResidentInstanceRig(t)
	addr := rig.otherAddress()
	key := rig.landInput(addr, "the event that lands before the mount")
	consumer := rig.consumers.Ensure(addr)
	if consumer == nil {
		t.Fatalf("the instance of %s/%s = nil, want the resident consumer of the address", addr.AgentID, addr.SessionID)
	}
	answer := rig.awaitAnswer(t, addr)
	if answer.Err != nil || answer.Turn.Terminal != model.KindCompleted {
		t.Fatalf("the first mount of %s closed = (%+v, %v), want the event it found on the chain driven", addr.SessionID, answer, answer.Err)
	}
	if len(answer.Consumed) != 1 || answer.Consumed[0] != key {
		t.Fatalf("the mounted segment of %s consumed %v, want the event that landed before it (%q)", addr.SessionID, answer.Consumed, key)
	}
	requests := rig.behaviour.requestMessages()
	if len(requests) != 1 || !invariantCarries(requests[0], "the event that lands before the mount") {
		t.Fatalf("model requests of the first mount = %+v, want the one request carrying the event", requests)
	}
}

// TestNoOrphanNoSpin pins that a wake beside no related fact opens no segment and sends no model request.
// - a chain that already closed its segment carries no driving fact
// - a wake of that address opens no segment and sends no request
// - the output the chain already held stays the only one
func TestNoOrphanNoSpin(t *testing.T) {
	rig := newResidentInstanceRig(t)
	addr := rig.otherAddress()
	rig.landAnswer(addr, "the answer the chain already holds")
	consumer := rig.consumers.Ensure(addr)
	if consumer == nil {
		t.Fatalf("the instance of %s/%s = nil, want the resident consumer of the address", addr.AgentID, addr.SessionID)
	}
	consumer.Wake()
	rig.expectQuiet(t, addr, "a wake beside no related fact opened a segment out of its own wake")
	if got := len(rig.outputs(addr)); got != 1 {
		t.Fatalf("agent_output facts of %s = %d, want the one the chain already held", addr.SessionID, got)
	}
}

// exitModel kills the goroutine that drives it: its GenerateContent calls
// runtime.Goexit the way a helper that fails a check inside a decision would,
// leaving the segment that admitted the call flying beside a consumer
// goroutine that already ended.
type exitModel struct{}

func (exitModel) GenerateContent(context.Context, *model.Request) (<-chan *model.Response, error) {
	runtime.Goexit()
	return nil, nil
}

func (exitModel) Info() model.Info { return model.Info{Name: "model-exit"} }

// TestAbandonedFlyingSettlesOnAbnormalExit pins that a consumer goroutine dying inside a decision still settles the segment it left flying.
func TestAbandonedFlyingSettlesOnAbnormalExit(t *testing.T) {
	rig := newResidentInstanceRigWithModel(t, &exitOnceModel{})
	addr := rig.otherAddress()
	consumer := rig.consumers.Ensure(addr)
	if consumer == nil {
		t.Fatalf("the instance of %s/%s = nil, want one consumer to hold", addr.AgentID, addr.SessionID)
	}
	rig.landInput(addr, "the input whose decision kills the driver")
	consumer.Wake()
	time.Sleep(100 * time.Millisecond)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if consumer.Resting() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	consumer.mu.Lock()
	busy, flying, wake := consumer.busy, consumer.flying != nil, len(consumer.wake)
	consumer.mu.Unlock()
	t.Fatalf("the consumer did not rest within 2s beside an ended goroutine: busy=%v flying=%v wake=%d", busy, flying, wake)
}

// exitOnceModel kills the goroutine that drives its first decision and answers
// every later one normally: the first call proves the abnormal exit path, the
// later ones prove the decision resources the killed one held were released —
// a model writer, a decision slot or a binding handle left held would strand
// the next decision of the address on a dead instance forever.
type exitOnceModel struct {
	mu     sync.Mutex
	served int
}

func (m *exitOnceModel) GenerateContent(context.Context, *model.Request) (<-chan *model.Response, error) {
	m.mu.Lock()
	m.served++
	first := m.served == 1
	m.mu.Unlock()
	if first {
		runtime.Goexit()
		return nil, nil
	}
	ch := make(chan *model.Response, 1)
	ch <- &model.Response{Done: true, Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: "alive again"}}}}
	close(ch)
	return ch, nil
}

func (m *exitOnceModel) Info() model.Info { return model.Info{Name: "model-exit-once"} }

// TestDecisionResourcesReleaseBesideAnAbnormalExit pins that a decision that dies releases the writer, slot and binding its address needs to decide again.
func TestDecisionResourcesReleaseBesideAnAbnormalExit(t *testing.T) {
	rig := newResidentInstanceRigWithModel(t, &exitOnceModel{})
	addr := rig.otherAddress()
	consumer := rig.consumers.Ensure(addr)
	if consumer == nil {
		t.Fatalf("the instance of %s/%s = nil, want one consumer to hold", addr.AgentID, addr.SessionID)
	}
	rig.landInput(addr, "the input whose decision kills the driver")
	consumer.Wake()
	time.Sleep(100 * time.Millisecond)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if stopped, live := rig.loop.stopped(); stopped {
			if len(live) != 0 {
				t.Fatalf("writers = %v, want none beside an ended goroutine", live)
			}
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if stopped, live := rig.loop.stopped(); !stopped {
		t.Fatalf("writers = %v, want the model writer of the dead decision released", live)
	}
	fresh := rig.consumers.Ensure(addr)
	if fresh == nil {
		t.Fatalf("the instance of %s/%s = nil after the abnormal exit, want a fresh one", addr.AgentID, addr.SessionID)
	}
	rig.landInput(addr, "the input the restored drive answers")
	fresh.Wake()
	answer := rig.awaitAnswer(t, addr)
	if answer.Err != nil {
		t.Fatalf("the restored drive closed beside %v, want the completed turn of the alive decision", answer.Err)
	}
	if answer.Body != "alive again" {
		t.Fatalf("restored answer = %q, want the body the alive decision produced", answer.Body)
	}
}

func newTestTaskLedger(chain *invariantLoopHistory) *LedgerTasks {
	return NewLedgerTasks(task.NewMemoryRegistry(), task.NewMemoryAdmission(), func(_ context.Context, scope event.Address, id event.EventID, factType string, body []byte) (plugin.CommittedFact, error) {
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
}

func TestConsumerReflowRetryRegistersPassWriter(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	addr := event.Address{AgentID: "agent-a", SessionID: "reflow-retry-writer"}
	const taskID = event.TaskID("task-retry-writer")
	reflowKey := event.EventID("task-reflow-" + string(taskID))

	behaviour := newParkingLoopModel()
	defer behaviour.release()
	bindings := testBindings(t, map[event.AgentID]state.AgentBinding{
		"agent-a": {Model: behaviour, PromptSource: state.PromptSource{Version: "v1"}},
	})
	loop := NewLoop(bindings, state.NewOccupancy(), "inst-reflow-writer")
	chain := newInvariantLoopHistory()
	loop.SetChain(chain)
	loop.SetFactCommitter(factCommitterOf(chain.commit))
	ledger := newTestTaskLedger(chain)
	loop.SetTaskLedger(ledger)

	consumers := NewConsumers(loop, ctx, nil)
	t.Cleanup(func() { stopConsumersAndJoin(consumers) })
	loop.SetConsumers(consumers)

	c := consumers.Ensure(addr)
	awaitResting(t, c)

	if _, err := ledger.Admit(ctx, task.Spec{TaskID: taskID, CallID: "call-rw-1", Source: addr, Target: addr}); err != nil {
		t.Fatalf("Admit: %v", err)
	}
	if err := ledger.Settle(ctx, addr, taskID, task.StatusSettled, "retry-body", "res-rw-1"); err != nil {
		t.Fatalf("Settle: %v", err)
	}
	chain.land(event.Event{
		Key:       reflowKey,
		Type:      event.TypeFeedback,
		Timestamp: time.Now(),
		Meta: map[string]string{
			event.MetaKeyTriggerSource: "task",
			event.MetaKeyTaskID:        string(taskID),
		},
		Message: model.Message{Role: model.RoleUser, Content: "reflow retry"},
		Owner:   addr,
		Source:  addr,
		Target:  addr,
		TaskID:  taskID,
	})
	c.markRead(reflowKey)
	c.Wake()

	select {
	case <-behaviour.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("reflow retry did not enter model decision")
	}

	stopped, names := loop.stopped()
	if stopped {
		t.Fatal("loop reported stopped while reflow retry decision is in flight")
	}
	want := "consumer:" + string(addr.AgentID) + "/" + string(addr.SessionID)
	found := false
	for _, name := range names {
		if name == want {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("open writers = %v, want %q registered for reflow retry pass", names, want)
	}

	joined := make(chan struct{})
	go func() {
		defer close(joined)
		stopLoopAndJoin(loop)
	}()
	behaviour.release()
	select {
	case <-joined:
	case <-time.After(5 * time.Second):
		t.Fatal("stopLoopAndJoin did not return after releasing reflow retry model")
	}
	if stopped, names := loop.stopped(); !stopped {
		t.Fatalf("open writers after reflow retry stopped = %v, want none", names)
	}
}

func TestConsumerMarkReadAndFactBoundaryHelpers(t *testing.T) {
	t.Run("markRead records non-empty keys and ignores empty keys", func(t *testing.T) {
		addr := event.Address{AgentID: "agent-a", SessionID: "mark-read"}
		chain := newInvariantLoopHistory()
		chain.land(event.Event{
			Key:       "ev-1",
			Type:      event.TypeExternalInput,
			Timestamp: time.Now(),
			Owner:     addr,
			Source:    addr,
			Target:    addr,
			Message:   model.Message{Role: model.RoleUser, Content: "hi"},
		})
		loop := NewLoop(nil, state.NewOccupancy(), "inst-mr")
		loop.SetChain(chain)
		c := newConsumer(addr, loop, nil)

		c.markRead("")
		c.markRead("ev-1")

		c.mu.Lock()
		emptyRead := c.read[""]
		evRead := c.read["ev-1"]
		c.mu.Unlock()
		if emptyRead {
			t.Fatal("markRead recorded empty key")
		}
		if !evRead {
			t.Fatal("markRead did not record ev-1")
		}
		if pull, err := c.pullDriving(); err != nil || len(pull.driving) != 0 {
			t.Fatalf("pullDriving after markRead = (%v, %v), want empty", keysOf(pull.driving), err)
		}
	})

	t.Run("causal input_events preserves interleaved unconsumed inputs across boot and replay", func(t *testing.T) {
		addr := event.Address{AgentID: "agent-a", SessionID: "causal-interleaved"}
		chain := newInvariantLoopHistory()
		in1 := event.Event{
			Key: "in-1", Type: event.TypeExternalInput, Timestamp: time.Now(),
			Owner: addr, Source: addr, Target: addr,
			Message: model.Message{Role: model.RoleUser, Content: "first question"},
		}
		in2 := event.Event{
			Key: "in-2", Type: event.TypeExternalInput, Timestamp: time.Now(),
			Owner: addr, Source: addr, Target: addr,
			Message: model.Message{Role: model.RoleUser, Content: "interleaved second question"},
		}
		out1 := event.Event{
			Key: "out-1", Type: event.TypeAgentOutput, Timestamp: time.Now(),
			InvocationID: "causal-interleaved#c1",
			Owner:        addr, Source: addr, Target: addr,
			Meta:    map[string]string{event.MetaKeyInputEvents: `["in-1"]`},
			Message: model.Message{Role: model.RoleAssistant, Content: "first answer"},
		}
		chain.land(in1)
		chain.land(in2)
		chain.land(out1)

		loop := NewLoop(nil, state.NewOccupancy(), "inst-causal")
		loop.SetChain(chain)

		replayed := loop.replayClosedHistory(addr)
		if len(replayed) != 2 || replayed[0].Content != "first question" || replayed[1].Content != "first answer" {
			t.Fatalf("replayClosedHistory = %+v, want [first question, first answer] without unconsumed in-2", replayed)
		}

		c := newConsumer(addr, loop, nil)
		pull, err := c.pullDriving()
		if err != nil {
			t.Fatalf("pullDriving: %v", err)
		}
		if len(pull.driving) != 1 || pull.driving[0].Key != "in-2" {
			t.Fatalf("pullDriving driving = %v, want [in-2]", keysOf(pull.driving))
		}
		if len(pull.material) != 1 || pull.material[0].Key != "in-2" {
			t.Fatalf("pullDriving material = %v, want [in-2]", keysOf(pull.material))
		}
		if !pull.inClosedHistory(in1) {
			t.Fatal("in-1 causally consumed by out-1 must report inClosedHistory=true")
		}
		if pull.inClosedHistory(in2) {
			t.Fatal("unconsumed interleaved in-2 must report inClosedHistory=false")
		}
	})
}

func TestOpenSegmentMarksDrivingReadAndLogsReadyCount(t *testing.T) {
	logger := &consumerLog{}
	watchConsumerLog(t, logger)
	addr := event.Address{AgentID: "agent-a", SessionID: "open-seg-read"}
	chain := newInvariantLoopHistory()
	ev := event.Event{
		Key:       "open-1",
		Type:      event.TypeExternalInput,
		Timestamp: time.Now(),
		Owner:     addr,
		Source:    addr,
		Target:    addr,
		Message:   model.Message{Role: model.RoleUser, Content: "hello"},
	}
	chain.land(ev)
	loop := NewLoop(nil, state.NewOccupancy(), "inst-open-seg")
	loop.SetChain(chain)
	c := newConsumer(addr, loop, nil)

	seg := c.openSegment(context.Background(), []event.Event{ev}, []event.Event{ev})
	if seg == nil {
		t.Fatal("openSegment returned nil")
	}
	if pull, err := c.pullDriving(); err != nil || len(pull.driving) != 0 {
		t.Fatalf("pullDriving after openSegment = (%v, %v), want empty", keysOf(pull.driving), err)
	}
	if !logger.mentions("debug", "consumer segment open", "agent=agent-a", "session=open-seg-read", "ready=1") {
		t.Fatalf("debug lines = %v, want consumer segment open with ready=1", logger.at("debug"))
	}
}

func TestSegmentDelegationAncestorsResolution(t *testing.T) {
	addr := event.Address{AgentID: "agent-a", SessionID: "anc-res"}
	chain := newInvariantLoopHistory()
	readyEvt := event.Event{
		Key:   "k-ready",
		Owner: addr, Source: addr, Target: addr,
		Meta: map[string]string{delegatedAncestorsMeta: `["root-ready"]`},
	}
	chainEvt := event.Event{
		Key:   "k-chain",
		Owner: addr, Source: addr, Target: addr,
		Meta: map[string]string{delegatedAncestorsMeta: `["root-chain"]`},
	}
	loopEvt := event.Event{
		Key:   "k-loop",
		Owner: addr, Source: addr, Target: addr,
		Meta: map[string]string{delegatedAncestorsMeta: `["root-loop"]`},
	}
	chain.land(readyEvt)
	chain.land(chainEvt)
	chain.land(loopEvt)
	loop := NewLoop(nil, state.NewOccupancy(), "inst-anc")
	loop.SetChain(chain)

	t.Run("ready events suppress redundant loop lookup", func(t *testing.T) {
		seg := &segment{
			inv:      Invocation{Address: addr, Ready: []event.Event{readyEvt}},
			consumed: []event.EventID{"k-ready"},
		}
		chain.resetCounts()
		got := segmentDelegationAncestors(seg, loop, nil)
		if len(got) != 1 || got[0] != "root-ready" {
			t.Fatalf("ancestors = %v, want [root-ready]", got)
		}
		scans, lookups := chain.counts()
		if scans != 0 || lookups != 0 {
			t.Fatalf("chain reads = (scans=%d, lookups=%d), want (0, 0)", scans, lookups)
		}
	})

	t.Run("missing consumed keys resolve from supplied chain without loop reads", func(t *testing.T) {
		supplied := chain.SessionFacts(addr)
		seg := &segment{
			inv:      Invocation{Address: addr},
			consumed: []event.EventID{"", "k-chain"},
		}
		chain.resetCounts()
		got := segmentDelegationAncestors(seg, loop, supplied)
		if len(got) != 1 || got[0] != "root-chain" {
			t.Fatalf("ancestors = %v, want [root-chain]", got)
		}
		scans, lookups := chain.counts()
		if scans != 0 || lookups != 0 {
			t.Fatalf("chain reads = (scans=%d, lookups=%d), want (0, 0)", scans, lookups)
		}
	})

	t.Run("missing consumed keys fall back to loop point lookup when chain is empty", func(t *testing.T) {
		seg := &segment{
			inv:      Invocation{Address: addr},
			consumed: []event.EventID{"", "k-loop"},
		}
		chain.resetCounts()
		got := segmentDelegationAncestors(seg, loop, nil)
		if len(got) != 1 || got[0] != "root-loop" {
			t.Fatalf("ancestors = %v, want [root-loop]", got)
		}
		scans, lookups := chain.counts()
		if scans != 0 || lookups != 1 {
			t.Fatalf("chain reads = (scans=%d, lookups=%d), want (0, 1)", scans, lookups)
		}
	})

	t.Run("nil loop with empty chain returns nil safely", func(t *testing.T) {
		seg := &segment{
			inv:      Invocation{Address: addr},
			consumed: []event.EventID{"k-loop"},
		}
		if got := segmentDelegationAncestors(seg, nil, nil); len(got) != 0 {
			t.Fatalf("ancestors = %v, want empty", got)
		}
	})
}

func TestDriveSegmentStagesUnpulledReflowAndRespectsDirty(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-a", SessionID: "drive-reflow-mid"}
	serving := &scriptedReflowModel{}
	bindings := testBindings(t, map[event.AgentID]state.AgentBinding{
		"agent-a": {Model: serving, PromptSource: state.PromptSource{Version: "v1"}},
	})
	loop := NewLoop(bindings, state.NewOccupancy(), "inst-drive-reflow")
	chain := newInvariantLoopHistory()
	loop.SetChain(chain)
	loop.SetFactCommitter(factCommitterOf(chain.commit))
	ledger := newTestTaskLedger(chain)
	loop.SetTaskLedger(ledger)

	var delivered []SegmentAnswer
	c := newConsumer(addr, loop, func(_ context.Context, _ event.Address, ans SegmentAnswer) {
		delivered = append(delivered, ans)
	})

	t.Run("clean segment without pull or reflow does not advance", func(t *testing.T) {
		seg := &segment{
			inv:   Invocation{InvocationID: "inv-clean", Address: addr, Instance: loop.instance},
			dirty: false,
		}
		advanced, failed := c.driveSegment(ctx, seg)
		if advanced || len(failed) != 0 {
			t.Fatalf("driveSegment(clean) = (%v, %v), want (false, nil)", advanced, failed)
		}
		if serving.callCount() != 0 {
			t.Fatalf("model calls = %d, want 0", serving.callCount())
		}
	})

	t.Run("staged unpulled reflow marks segment dirty records consumed key and drives model", func(t *testing.T) {
		const taskID = event.TaskID("task-mid-flight")
		const secret = "MID_FLIGHT_SECRET_7"
		reflowKey := event.EventID("task-reflow-" + string(taskID))

		chain.land(event.Event{
			Key:       "out-prior",
			Type:      event.TypeAgentOutput,
			Timestamp: time.Now(),
			Owner:     addr,
			Source:    addr,
			Target:    addr,
			Message:   model.Message{Role: model.RoleAssistant, Content: "prior"},
		})
		if _, err := ledger.Admit(ctx, task.Spec{TaskID: taskID, CallID: "call-mf-1", Source: addr, Target: addr}); err != nil {
			t.Fatalf("Admit: %v", err)
		}
		if err := ledger.Settle(ctx, addr, taskID, task.StatusSettled, secret, "res-mf-1"); err != nil {
			t.Fatalf("Settle: %v", err)
		}
		chain.land(event.Event{
			Key:       reflowKey,
			Type:      event.TypeFeedback,
			Timestamp: time.Now(),
			Meta: map[string]string{
				event.MetaKeyTriggerSource: "task",
				event.MetaKeyTaskID:        string(taskID),
			},
			Message: model.Message{Role: model.RoleUser, Content: "result: " + secret},
			Owner:   addr,
			Source:  addr,
			Target:  addr,
			TaskID:  taskID,
		})
		if _, err := c.pullDriving(); err != nil {
			t.Fatalf("pullDriving: %v", err)
		}

		serving.enqueue(func(*model.Request) (<-chan *model.Response, error) {
			return streamReply(model.Message{Role: model.RoleAssistant, Content: "mid-done"})
		})
		seg := &segment{
			inv:   Invocation{InvocationID: "inv-mid", Address: addr, Instance: loop.instance},
			dirty: false,
		}
		c.mu.Lock()
		c.flying = seg
		c.mu.Unlock()

		advanced, failed := c.driveSegment(ctx, seg)
		if !advanced || len(failed) != 0 {
			t.Fatalf("driveSegment = (%v, %v), want (true, nil)", advanced, failed)
		}
		if serving.callCount() != 1 {
			t.Fatalf("model calls = %d, want 1", serving.callCount())
		}
		if got := countMessageSubstring(serving.requestAt(0), secret); got != 1 {
			t.Fatalf("request secret count = %d, want 1", got)
		}
		if len(delivered) != 1 || delivered[0].Err != nil || delivered[0].Turn.Terminal != model.KindCompleted {
			t.Fatalf("delivered = %+v, want 1 completed answer", delivered)
		}
		if !consumedContains(delivered[0].Consumed, reflowKey) {
			t.Fatalf("consumed = %v, want %q", delivered[0].Consumed, reflowKey)
		}
		if pending := ledger.PendingReflow(addr); len(pending) != 0 {
			t.Fatalf("PendingReflow = %+v, want empty", pending)
		}
	})
}

type ctxAncestorsModel struct {
	mu       sync.Mutex
	observed []string
}

func (m *ctxAncestorsModel) GenerateContent(ctx context.Context, _ *model.Request) (<-chan *model.Response, error) {
	m.mu.Lock()
	m.observed = append([]string(nil), task.DelegationChainFromContext(ctx)...)
	m.mu.Unlock()
	return streamReply(model.Message{Role: model.RoleAssistant, Content: "ok"})
}

func (m *ctxAncestorsModel) Info() model.Info { return model.Info{Name: "ctx-ancestors-model"} }

func TestDriveSegmentPropagatesDelegationAncestorsToContext(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-a", SessionID: "ctx-ancestors"}
	serving := &ctxAncestorsModel{}
	bindings := testBindings(t, map[event.AgentID]state.AgentBinding{
		"agent-a": {Model: serving, PromptSource: state.PromptSource{Version: "v1"}},
	})
	loop := NewLoop(bindings, state.NewOccupancy(), "inst-ctx-anc")
	chain := newInvariantLoopHistory()
	loop.SetChain(chain)
	loop.SetFactCommitter(factCommitterOf(chain.commit))

	chain.land(event.Event{
		Key:       "in-anc",
		Type:      event.TypeExternalInput,
		Timestamp: time.Now(),
		Meta:      map[string]string{delegatedAncestorsMeta: `["agent-root","agent-mid"]`},
		Message:   model.Message{Role: model.RoleUser, Content: "work"},
		Owner:     addr,
		Source:    addr,
		Target:    addr,
	})

	c := newConsumer(addr, loop, nil)
	c.consume(ctx)

	serving.mu.Lock()
	got := append([]string(nil), serving.observed...)
	serving.mu.Unlock()
	if len(got) != 2 || got[0] != "agent-root" || got[1] != "agent-mid" {
		t.Fatalf("delegation chain in context = %v, want [agent-root agent-mid]", got)
	}
}

func TestDriveSegmentErrorAndFinalRoundCommitFailureReturnAdvanced(t *testing.T) {
	ctx := context.Background()

	t.Run("decideOn error returns advanced with attached reflow tasks", func(t *testing.T) {
		addr := event.Address{AgentID: "agent-missing", SessionID: "err-adv"}
		loop := NewLoop(nil, state.NewOccupancy(), "inst-err-adv")
		var delivered []SegmentAnswer
		c := newConsumer(addr, loop, func(_ context.Context, _ event.Address, ans SegmentAnswer) {
			delivered = append(delivered, ans)
		})
		seg := &segment{
			inv:   Invocation{InvocationID: "inv-err-adv", Address: addr, Instance: loop.instance},
			dirty: true,
		}
		seg.attachReflow("task-err-1")
		c.mu.Lock()
		c.flying = seg
		c.mu.Unlock()

		advanced, failed := c.driveSegment(ctx, seg)
		if !advanced {
			t.Fatal("driveSegment on decideOn error returned advanced=false, want true")
		}
		if len(failed) != 1 || failed[0] != "task-err-1" {
			t.Fatalf("failed reflows = %v, want [task-err-1]", failed)
		}
		if len(delivered) != 1 || delivered[0].Err == nil || delivered[0].Turn.Terminal != model.KindFailed {
			t.Fatalf("delivered = %+v, want 1 failed answer", delivered)
		}
		if c.flyingSegment() != nil {
			t.Fatal("flying segment not cleared after decideOn error")
		}
	})

	t.Run("final round tool call with output commit failure returns advanced with attached reflows", func(t *testing.T) {
		addr := event.Address{AgentID: "agent-a", SessionID: "final-commit-fail"}
		serving := &scriptedReflowModel{}
		serving.enqueue(func(*model.Request) (<-chan *model.Response, error) {
			return streamReply(model.Message{
				Role:      model.RoleAssistant,
				ToolCalls: []model.ToolCall{closingRoundCall("call-final-1", "noop")},
			})
		})
		bindings := testBindings(t, map[event.AgentID]state.AgentBinding{
			"agent-a": {Model: serving, PromptSource: state.PromptSource{Version: "v1"}},
		})
		loop := NewLoop(bindings, state.NewOccupancy(), "inst-final-fail")
		chain := newInvariantLoopHistory()
		loop.SetChain(chain)
		loop.SetFactCommitter(factCommitterOf(func(evt event.Event) (event.EventID, error) {
			if evt.Type == event.TypeAgentOutput {
				return "", errors.New("output commit rejected")
			}
			return chain.commit(evt)
		}))

		var delivered []SegmentAnswer
		c := newConsumer(addr, loop, func(_ context.Context, _ event.Address, ans SegmentAnswer) {
			delivered = append(delivered, ans)
		})
		seg := &segment{
			inv:    Invocation{InvocationID: "inv-final-fail", Address: addr, Instance: loop.instance},
			policy: FinalRoundPolicy{MaxRounds: 1},
			rounds: 1,
			dirty:  true,
		}
		seg.attachReflow("task-final-1")
		c.mu.Lock()
		c.flying = seg
		c.mu.Unlock()

		advanced, failed := c.driveSegment(ctx, seg)
		if !advanced {
			t.Fatal("driveSegment on final-round commitOutput failure returned advanced=false, want true")
		}
		if len(failed) != 1 || failed[0] != "task-final-1" {
			t.Fatalf("failed reflows = %v, want [task-final-1]", failed)
		}
		if len(delivered) != 1 || delivered[0].Err == nil || delivered[0].Turn.FinalRound != FinalRoundRounds {
			t.Fatalf("delivered = %+v, want 1 failed final-round answer", delivered)
		}
		if c.flyingSegment() != nil {
			t.Fatal("flying segment not cleared after final-round close failure")
		}
	})
}

func TestAbandonSegmentLogsDecisionCount(t *testing.T) {
	logger := &consumerLog{}
	watchConsumerLog(t, logger)
	addr := event.Address{AgentID: "agent-a", SessionID: "abandon-log"}
	loop := NewLoop(nil, state.NewOccupancy(), "inst-abandon-log")
	c := newConsumer(addr, loop, nil)
	c.mu.Lock()
	c.flying = &segment{
		inv:      Invocation{InvocationID: "inv-ab-0", Address: addr, Instance: loop.instance},
		consumed: []event.EventID{"in-1"},
	}
	c.mu.Unlock()

	c.abandonSegment()

	if !logger.mentions("debug", "consumer segment abandoned", "invocation=inv-ab-0", "decisions=0", "consumed=1") {
		t.Fatalf("debug lines = %v, want consumer segment abandoned with decisions=0", logger.at("debug"))
	}
}

type cancelDelayedModel struct {
	entered chan struct{}
	delay   time.Duration
}

func (m *cancelDelayedModel) GenerateContent(ctx context.Context, _ *model.Request) (<-chan *model.Response, error) {
	select {
	case m.entered <- struct{}{}:
	default:
	}
	<-ctx.Done()
	time.Sleep(m.delay)
	return nil, ctx.Err()
}

func (m *cancelDelayedModel) Info() model.Info { return model.Info{Name: "cancel-delayed"} }

func TestSettleRemainingBoundedWaitForCanceledConsumerExit(t *testing.T) {
	addr := event.Address{AgentID: "agent-a", SessionID: "settle-bounded-wait"}
	serving := &cancelDelayedModel{
		entered: make(chan struct{}, 1),
		delay:   35 * time.Millisecond,
	}
	bindings := testBindings(t, map[event.AgentID]state.AgentBinding{
		"agent-a": {Model: serving, PromptSource: state.PromptSource{Version: "v1"}},
	})
	loop := NewLoop(bindings, state.NewOccupancy(), "inst-settle-wait")
	chain := newInvariantLoopHistory()
	loop.SetChain(chain)
	loop.SetFactCommitter(factCommitterOf(chain.commit))

	consumers := NewConsumers(loop, context.Background(), nil)
	loop.SetConsumers(consumers)

	chain.land(event.Event{
		Key: "u-wait", Type: event.TypeExternalInput, Timestamp: time.Now(),
		Owner: addr, Source: addr, Target: addr,
		Message: model.Message{Role: model.RoleUser, Content: "block until cancel"},
	})
	c := consumers.Ensure(addr)
	select {
	case <-serving.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("model was not entered")
	}

	unsettled := loop.StopResidentsWithin(time.Now().Add(15 * time.Millisecond))
	if len(unsettled) != 1 || unsettled[0] != "consumer:agent-a/settle-bounded-wait" {
		t.Fatalf("unsettled = %v, want [consumer:agent-a/settle-bounded-wait]", unsettled)
	}
	select {
	case <-c.done:
	default:
		t.Fatal("StopResidentsWithin returned before canceled consumer exited")
	}
}

func TestConsumeReflowFailureNoEmptyTranscriptSpinAndIdempotentRetry(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	addr := event.Address{AgentID: "agent-a", SessionID: "consume-fail-no-spin"}
	const taskID = event.TaskID("task-consume-fail")

	serving := &scriptedReflowModel{}
	serving.enqueue(func(*model.Request) (<-chan *model.Response, error) {
		return streamReply(model.Message{Role: model.RoleAssistant, Content: "ack-reflow"})
	})
	bindings := testBindings(t, map[event.AgentID]state.AgentBinding{
		"agent-a": {Model: serving, PromptSource: state.PromptSource{Version: "v1"}},
	})
	loop := NewLoop(bindings, state.NewOccupancy(), "inst-consume-fail")
	chain := newInvariantLoopHistory()
	loop.SetChain(chain)
	loop.SetFactCommitter(factCommitterOf(chain.commit))

	var mu sync.Mutex
	failConsume := true
	consumeAttempts := 0
	consumeErr := errors.New("consume store write failed")
	ledger := NewLedgerTasks(task.NewMemoryRegistry(), task.NewMemoryAdmission(), func(_ context.Context, scope event.Address, id event.EventID, factType string, body []byte) (plugin.CommittedFact, error) {
		if strings.HasPrefix(string(id), "task-consumed-") {
			mu.Lock()
			consumeAttempts++
			shouldFail := failConsume
			mu.Unlock()
			if shouldFail {
				return plugin.CommittedFact{}, consumeErr
			}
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
	loop.SetTaskLedger(ledger)

	delivered := make(chan SegmentAnswer, 4)
	consumers := NewConsumers(loop, ctx, func(_ context.Context, _ event.Address, ans SegmentAnswer) {
		delivered <- ans
	})
	t.Cleanup(func() { stopConsumersAndJoin(consumers) })
	loop.SetConsumers(consumers)

	if _, err := ledger.Admit(ctx, task.Spec{TaskID: taskID, CallID: "call-cf-1", Source: addr, Target: addr}); err != nil {
		t.Fatalf("Admit: %v", err)
	}
	if err := ledger.Settle(ctx, addr, taskID, task.StatusSettled, "REF_BODY_1", "res-cf-1"); err != nil {
		t.Fatalf("Settle: %v", err)
	}

	c := consumers.Ensure(addr)
	select {
	case ans := <-delivered:
		if !errors.Is(ans.Err, consumeErr) {
			t.Fatalf("delivered err = %v, want %v", ans.Err, consumeErr)
		}
		if ans.Turn.Terminal != model.KindFailed {
			t.Fatalf("delivered terminal = %v, want KindFailed", ans.Turn.Terminal)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for consume failure answer")
	}
	awaitResting(t, c)

	if got := serving.callCount(); got != 1 {
		t.Fatalf("model calls after consume failure = %d, want 1", got)
	}
	if pending := ledger.PendingReflow(addr); len(pending) != 1 || pending[0].TaskID != taskID {
		t.Fatalf("PendingReflow after consume failure = %+v, want [%s]", pending, taskID)
	}

	c.Wake()
	awaitResting(t, c)
	if got := serving.callCount(); got != 1 {
		t.Fatalf("model calls on retry while consume still failing = %d, want 1", got)
	}
	mu.Lock()
	attemptsWhileFailing := consumeAttempts
	failConsume = false
	mu.Unlock()
	if attemptsWhileFailing < 2 {
		t.Fatalf("consume attempts = %d, want >= 2", attemptsWhileFailing)
	}

	c.Wake()
	awaitResting(t, c)
	if got := serving.callCount(); got != 1 {
		t.Fatalf("model calls after idempotent consume recovery = %d, want 1", got)
	}
	if pending := ledger.PendingReflow(addr); len(pending) != 0 {
		t.Fatalf("PendingReflow after consume recovery = %+v, want empty", pending)
	}
	if _, found := chain.SessionFact(addr, event.EventID("task-consumed-"+string(taskID))); !found {
		t.Fatal("expected task-consumed fact after recovery")
	}
}

func TestConcurrentUserMessageAndPendingReflowFailureIsolation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	addr := event.Address{AgentID: "agent-a", SessionID: "concurrent-user-reflow"}
	const taskID = event.TaskID("task-concurrent-1")
	reflowKey := event.EventID("task-reflow-" + string(taskID))

	serving := &scriptedReflowModel{}
	serving.enqueue(func(*model.Request) (<-chan *model.Response, error) {
		return nil, errors.New("upstream 500")
	})
	bindings := testBindings(t, map[event.AgentID]state.AgentBinding{
		"agent-a": {Model: serving, PromptSource: state.PromptSource{Version: "v1"}},
	})
	loop := NewLoop(bindings, state.NewOccupancy(), "inst-concurrent")
	chain := newInvariantLoopHistory()
	loop.SetChain(chain)
	loop.SetFactCommitter(factCommitterOf(chain.commit))
	ledger := newTestTaskLedger(chain)
	loop.SetTaskLedger(ledger)

	if _, err := ledger.Admit(ctx, task.Spec{TaskID: taskID, CallID: "call-conc-1", Source: addr, Target: addr}); err != nil {
		t.Fatalf("Admit: %v", err)
	}
	if err := ledger.Settle(ctx, addr, taskID, task.StatusSettled, "REFLOW_CONCURRENT_SECRET", "res-conc-1"); err != nil {
		t.Fatalf("Settle: %v", err)
	}
	chain.land(event.Event{
		Key: "u-conc-1", Type: event.TypeExternalInput, Timestamp: time.Now(),
		Owner: addr, Source: addr, Target: addr,
		Message: model.Message{Role: model.RoleUser, Content: "USER_CONCURRENT_PROMPT"},
	})

	c1 := newConsumer(addr, loop, nil)
	c1.consume(ctx)

	ans, err := c1.WaitAnswer(ctx, []event.EventID{"u-conc-1"})
	if err != nil {
		t.Fatalf("WaitAnswer(u-conc-1) err = %v", err)
	}
	if ans.Turn.Terminal != model.KindFailed {
		t.Fatalf("WaitAnswer terminal = %v, want KindFailed", ans.Turn.Terminal)
	}
	if !consumedContains(ans.Consumed, "u-conc-1") || consumedContains(ans.Consumed, reflowKey) {
		t.Fatalf("failed answer consumed = %v, want [u-conc-1] without %s", ans.Consumed, reflowKey)
	}
	if pending := ledger.PendingReflow(addr); len(pending) != 1 || pending[0].TaskID != taskID {
		t.Fatalf("PendingReflow after concurrent failure = %+v, want [%s]", pending, taskID)
	}

	var failedOutput event.Event
	var foundOutput bool
	for _, evt := range chain.SessionFacts(addr) {
		if evt.Type == event.TypeAgentOutput {
			failedOutput = evt
			foundOutput = true
		}
	}
	if !foundOutput {
		t.Fatal("expected failed agent_output closing concurrent user input")
	}
	inputs, ok := outputInputsOf(failedOutput)
	if !ok || len(inputs) != 1 || inputs[0] != "u-conc-1" {
		t.Fatalf("failed output input_events = (%v, %v), want [u-conc-1]", inputs, ok)
	}

	serving.enqueue(func(*model.Request) (<-chan *model.Response, error) {
		return streamReply(model.Message{Role: model.RoleAssistant, Content: "reflow-recovered"})
	})
	restarted := newConsumer(addr, loop, nil)
	pull, err := restarted.pullDriving()
	if err != nil {
		t.Fatalf("restarted pullDriving: %v", err)
	}
	if len(pull.driving) != 1 || pull.driving[0].Key != reflowKey {
		t.Fatalf("restarted pullDriving = %v, want only [%s] without replaying u-conc-1", keysOf(pull.driving), reflowKey)
	}

	restarted2 := newConsumer(addr, loop, nil)
	restarted2.consume(ctx)
	if pending := ledger.PendingReflow(addr); len(pending) != 0 {
		t.Fatalf("PendingReflow after restart recovery = %+v, want empty", pending)
	}
	if got := serving.callCount(); got != 2 {
		t.Fatalf("model calls = %d, want 2", got)
	}
	if got := countMessageSubstring(serving.requestAt(1), "REFLOW_CONCURRENT_SECRET"); got != 1 {
		t.Fatalf("retry request reflow occurrences = %d, want 1", got)
	}
}

type corruptIncrementalChain struct {
	mu      sync.Mutex
	facts   []event.Event
	failErr error
}

func (c *corruptIncrementalChain) SessionFacts(event.Address) []event.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]event.Event(nil), c.facts...)
}

func (c *corruptIncrementalChain) SessionFactsSince(_ event.Address, offset int, anchor event.EventID) ([]event.Event, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failErr != nil {
		return nil, false, c.failErr
	}
	if offset > 0 && anchor != "" && len(c.facts) >= offset && c.facts[offset-1].Key == anchor {
		return append([]event.Event(nil), c.facts[offset:]...), false, nil
	}
	return append([]event.Event(nil), c.facts...), true, nil
}

func TestIncrementalChainReaderErrorPropagatesFailClosed(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-a", SessionID: "corrupt-inc"}
	chain := &corruptIncrementalChain{
		facts: []event.Event{
			{
				Key: "in-1", Type: event.TypeExternalInput, Timestamp: time.Now(),
				Owner: addr, Source: addr, Target: addr,
				Message: model.Message{Role: model.RoleUser, Content: "hello"},
			},
		},
	}
	serving := &scriptedReflowModel{}
	bindings := testBindings(t, map[event.AgentID]state.AgentBinding{
		"agent-a": {Model: serving, PromptSource: state.PromptSource{Version: "v1"}},
	})
	loop := NewLoop(bindings, state.NewOccupancy(), "inst-corrupt-inc")
	loop.SetChain(chain)

	var delivered []SegmentAnswer
	c := newConsumer(addr, loop, func(_ context.Context, _ event.Address, ans SegmentAnswer) {
		delivered = append(delivered, ans)
	})
	initial, err := c.syncChain()
	if err != nil || len(initial) != 1 {
		t.Fatalf("initial syncChain = (%d, %v), want (1, nil)", len(initial), err)
	}

	chain.mu.Lock()
	chain.failErr = durable.ErrArchiveCorrupt
	chain.mu.Unlock()

	if _, err := c.syncChain(); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Fatalf("syncChain err = %v, want ErrArchiveCorrupt", err)
	}
	if _, err := c.pullDriving(); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Fatalf("pullDriving err = %v, want ErrArchiveCorrupt", err)
	}
	if _, err := c.WaitAnswer(ctx, []event.EventID{"in-1"}); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Fatalf("WaitAnswer err = %v, want ErrArchiveCorrupt", err)
	}

	seg := &segment{
		inv:   Invocation{InvocationID: "inv-corrupt", Address: addr, Instance: loop.instance},
		dirty: true,
	}
	c.mu.Lock()
	c.flying = seg
	c.mu.Unlock()
	advanced, _ := c.driveSegment(ctx, seg)
	if !advanced {
		t.Fatal("driveSegment on corrupt chain returned advanced=false, want true")
	}
	if serving.callCount() != 0 {
		t.Fatalf("model calls on corrupt chain = %d, want 0", serving.callCount())
	}
	if len(delivered) != 1 || !errors.Is(delivered[0].Err, durable.ErrArchiveCorrupt) {
		t.Fatalf("delivered = %+v, want ErrArchiveCorrupt", delivered)
	}
}

func TestReflowKeyExclusionAcrossAllSegmentPaths(t *testing.T) {
	ctx := context.Background()

	t.Run("attachReflow marks canonical reflow key for nonReflowConsumed", func(t *testing.T) {
		seg := &segment{
			consumed: []event.EventID{"u-1", "task-reflow-t1"},
		}
		if !seg.attachReflow("t1") {
			t.Fatal("attachReflow returned false, want true")
		}
		got := seg.nonReflowConsumed()
		if len(got) != 1 || got[0] != "u-1" {
			t.Fatalf("nonReflowConsumed = %v, want [u-1]", got)
		}
	})

	t.Run("reflow-only consume path excludes custom committed reflow key on failure", func(t *testing.T) {
		addr := event.Address{AgentID: "agent-a", SessionID: "reflow-only-custom-key"}
		const taskID = event.TaskID("task-only-custom")
		const customKey = event.EventID("committed-only-custom-1")
		canonicalKey := event.EventID("task-reflow-" + string(taskID))

		serving := &scriptedReflowModel{}
		serving.enqueue(func(*model.Request) (<-chan *model.Response, error) {
			return nil, errors.New("model failed")
		})
		bindings := testBindings(t, map[event.AgentID]state.AgentBinding{
			"agent-a": {Model: serving, PromptSource: state.PromptSource{Version: "v1"}},
		})
		loop := NewLoop(bindings, state.NewOccupancy(), "inst-only-custom")
		chain := newInvariantLoopHistory()
		loop.SetChain(chain)
		loop.SetFactCommitter(factCommitterOf(func(evt event.Event) (event.EventID, error) {
			if evt.Key == canonicalKey {
				return customKey, nil
			}
			return chain.commit(evt)
		}))
		ledger := newTestTaskLedger(chain)
		loop.SetTaskLedger(ledger)

		if _, err := ledger.Admit(ctx, task.Spec{TaskID: taskID, CallID: "c-only", Source: addr, Target: addr}); err != nil {
			t.Fatalf("Admit: %v", err)
		}
		if err := ledger.Settle(ctx, addr, taskID, task.StatusSettled, "ONLY_BODY", "r-only"); err != nil {
			t.Fatalf("Settle: %v", err)
		}

		var delivered []SegmentAnswer
		c := newConsumer(addr, loop, func(_ context.Context, _ event.Address, ans SegmentAnswer) {
			delivered = append(delivered, ans)
		})
		c.consume(ctx)

		if len(delivered) != 1 || delivered[0].Turn.Terminal != model.KindFailed {
			t.Fatalf("delivered = %+v, want 1 failed answer", delivered)
		}
		if len(delivered[0].Consumed) != 0 {
			t.Fatalf("failed reflow-only consumed = %v, want empty", delivered[0].Consumed)
		}
		for _, evt := range chain.SessionFacts(addr) {
			if evt.Type == event.TypeAgentOutput {
				t.Fatalf("unexpected agent_output committed for failed reflow-only segment: %+v", evt)
			}
		}
	})

	t.Run("mixed consume path excludes custom committed reflow key on failure", func(t *testing.T) {
		addr := event.Address{AgentID: "agent-a", SessionID: "reflow-mixed-custom-key"}
		const taskID = event.TaskID("task-mixed-custom")
		const customKey = event.EventID("committed-mixed-custom-1")
		canonicalKey := event.EventID("task-reflow-" + string(taskID))

		serving := &scriptedReflowModel{}
		serving.enqueue(func(*model.Request) (<-chan *model.Response, error) {
			return nil, errors.New("model failed")
		})
		bindings := testBindings(t, map[event.AgentID]state.AgentBinding{
			"agent-a": {Model: serving, PromptSource: state.PromptSource{Version: "v1"}},
		})
		loop := NewLoop(bindings, state.NewOccupancy(), "inst-mixed-custom")
		chain := newInvariantLoopHistory()
		loop.SetChain(chain)
		loop.SetFactCommitter(factCommitterOf(func(evt event.Event) (event.EventID, error) {
			if evt.Key == canonicalKey {
				evt.Key = customKey
				return chain.commit(evt)
			}
			return chain.commit(evt)
		}))
		ledger := newTestTaskLedger(chain)
		loop.SetTaskLedger(ledger)

		if _, err := ledger.Admit(ctx, task.Spec{TaskID: taskID, CallID: "c-mix", Source: addr, Target: addr}); err != nil {
			t.Fatalf("Admit: %v", err)
		}
		if err := ledger.Settle(ctx, addr, taskID, task.StatusSettled, "MIX_BODY", "r-mix"); err != nil {
			t.Fatalf("Settle: %v", err)
		}
		chain.land(event.Event{
			Key: "u-mix-1", Type: event.TypeExternalInput, Timestamp: time.Now(),
			Owner: addr, Source: addr, Target: addr,
			Message: model.Message{Role: model.RoleUser, Content: "user-prompt"},
		})

		var delivered []SegmentAnswer
		c := newConsumer(addr, loop, func(_ context.Context, _ event.Address, ans SegmentAnswer) {
			delivered = append(delivered, ans)
		})
		c.consume(ctx)

		if len(delivered) != 1 || delivered[0].Turn.Terminal != model.KindFailed {
			t.Fatalf("delivered = %+v, want 1 failed answer", delivered)
		}
		if len(delivered[0].Consumed) != 1 || delivered[0].Consumed[0] != "u-mix-1" {
			t.Fatalf("failed mixed consumed = %v, want [u-mix-1]", delivered[0].Consumed)
		}
		var foundOutput bool
		for _, evt := range chain.SessionFacts(addr) {
			if evt.Type == event.TypeAgentOutput {
				foundOutput = true
				inputs, ok := outputInputsOf(evt)
				if !ok || len(inputs) != 1 || inputs[0] != "u-mix-1" {
					t.Fatalf("failed output input_events = (%v, %v), want [u-mix-1]", inputs, ok)
				}
			}
		}
		if !foundOutput {
			t.Fatal("expected failed agent_output closing u-mix-1")
		}
	})

	t.Run("driveSegment staging excludes custom committed reflow key on failure", func(t *testing.T) {
		addr := event.Address{AgentID: "agent-a", SessionID: "drive-custom-key"}
		const taskID = event.TaskID("task-fly-custom")
		const customKey = event.EventID("committed-fly-custom-1")
		canonicalKey := event.EventID("task-reflow-" + string(taskID))

		serving := &scriptedReflowModel{}
		serving.enqueue(func(*model.Request) (<-chan *model.Response, error) {
			return nil, errors.New("model failed")
		})
		bindings := testBindings(t, map[event.AgentID]state.AgentBinding{
			"agent-a": {Model: serving, PromptSource: state.PromptSource{Version: "v1"}},
		})
		loop := NewLoop(bindings, state.NewOccupancy(), "inst-fly-custom")
		chain := newInvariantLoopHistory()
		loop.SetChain(chain)
		loop.SetFactCommitter(factCommitterOf(func(evt event.Event) (event.EventID, error) {
			if evt.Key == canonicalKey {
				return customKey, nil
			}
			return chain.commit(evt)
		}))
		ledger := newTestTaskLedger(chain)
		loop.SetTaskLedger(ledger)

		if _, err := ledger.Admit(ctx, task.Spec{TaskID: taskID, CallID: "c-fly", Source: addr, Target: addr}); err != nil {
			t.Fatalf("Admit: %v", err)
		}
		if err := ledger.Settle(ctx, addr, taskID, task.StatusSettled, "FLY_BODY", "r-fly"); err != nil {
			t.Fatalf("Settle: %v", err)
		}

		var delivered []SegmentAnswer
		c := newConsumer(addr, loop, func(_ context.Context, _ event.Address, ans SegmentAnswer) {
			delivered = append(delivered, ans)
		})
		seg := &segment{
			inv:      Invocation{InvocationID: "inv-fly-custom", Address: addr, Instance: loop.instance},
			consumed: []event.EventID{"u-fly-1"},
			dirty:    false,
		}
		c.mu.Lock()
		c.flying = seg
		c.mu.Unlock()

		advanced, failed := c.driveSegment(ctx, seg)
		if !advanced || len(failed) != 1 || failed[0] != taskID {
			t.Fatalf("driveSegment = (%v, %v), want (true, [%s])", advanced, failed, taskID)
		}
		if len(delivered) != 1 || len(delivered[0].Consumed) != 1 || delivered[0].Consumed[0] != "u-fly-1" {
			t.Fatalf("delivered consumed = %+v, want [u-fly-1]", delivered)
		}
	})
}

func TestDriveSegmentClosedReflowAndReturnStatus(t *testing.T) {
	ctx := context.Background()

	t.Run("zero closed reflow skips consume and failed non-reflow close returns empty failed slice", func(t *testing.T) {
		addr := event.Address{AgentID: "agent-a", SessionID: "zero-closed-reflow"}
		serving := &scriptedReflowModel{}
		serving.enqueue(func(*model.Request) (<-chan *model.Response, error) {
			return streamReply(model.Message{Role: model.RoleAssistant, Content: "plain-reply"})
		})
		bindings := testBindings(t, map[event.AgentID]state.AgentBinding{
			"agent-a": {Model: serving, PromptSource: state.PromptSource{Version: "v1"}},
		})
		loop := NewLoop(bindings, state.NewOccupancy(), "inst-zero-closed")
		chain := newInvariantLoopHistory()
		loop.SetChain(chain)
		loop.SetFactCommitter(factCommitterOf(func(evt event.Event) (event.EventID, error) {
			if evt.Type == event.TypeAgentOutput {
				return "", errors.New("reject output")
			}
			return chain.commit(evt)
		}))
		var consumedIDs []event.EventID
		ledger := NewLedgerTasks(task.NewMemoryRegistry(), task.NewMemoryAdmission(), func(_ context.Context, _ event.Address, id event.EventID, factType string, body []byte) (plugin.CommittedFact, error) {
			consumedIDs = append(consumedIDs, id)
			return plugin.CommittedFact{ID: id, Type: factType, Body: body, Timestamp: time.Now()}, nil
		})
		loop.SetTaskLedger(ledger)

		c := newConsumer(addr, loop, nil)
		seg := &segment{
			inv:   Invocation{InvocationID: "inv-zero-closed", Address: addr, Instance: loop.instance},
			dirty: true,
		}
		c.mu.Lock()
		c.flying = seg
		c.mu.Unlock()

		advanced, failed := c.driveSegment(ctx, seg)
		if !advanced {
			t.Fatal("driveSegment on non-tool close failure returned advanced=false, want true")
		}
		if len(failed) != 0 {
			t.Fatalf("failed = %v, want empty", failed)
		}
		if len(consumedIDs) != 0 {
			t.Fatalf("unexpected ledger consume calls = %v, want none", consumedIDs)
		}
	})

	t.Run("already closed reflow consumes on success and reports failed task on error", func(t *testing.T) {
		addr := event.Address{AgentID: "agent-a", SessionID: "drive-closed-reflow"}
		const taskID = event.TaskID("task-already-closed")
		reflowKey := event.EventID("task-reflow-" + string(taskID))

		chain := newInvariantLoopHistory()
		var mu sync.Mutex
		failConsume := true
		ledger := NewLedgerTasks(task.NewMemoryRegistry(), task.NewMemoryAdmission(), func(_ context.Context, scope event.Address, id event.EventID, factType string, body []byte) (plugin.CommittedFact, error) {
			mu.Lock()
			shouldFail := failConsume && id == event.EventID("task-consumed-"+string(taskID))
			mu.Unlock()
			if shouldFail {
				return plugin.CommittedFact{}, errors.New("consume failed")
			}
			key, err := chain.commit(event.Event{
				Key: id, Type: factType, Timestamp: time.Now(),
				Owner: scope, Source: scope, Target: scope,
			})
			if err != nil {
				return plugin.CommittedFact{}, err
			}
			return plugin.CommittedFact{ID: key, Type: factType, Body: body, Timestamp: time.Now()}, nil
		})
		if _, err := ledger.Admit(ctx, task.Spec{TaskID: taskID, CallID: "c-ac", Source: addr, Target: addr}); err != nil {
			t.Fatalf("Admit: %v", err)
		}
		if err := ledger.Settle(ctx, addr, taskID, task.StatusSettled, "CLOSED_BODY", "r-ac"); err != nil {
			t.Fatalf("Settle: %v", err)
		}
		chain.land(event.Event{
			Key: reflowKey, Type: event.TypeFeedback, Timestamp: time.Now(),
			Owner: addr, Source: addr, Target: addr,
			Message: model.Message{Role: model.RoleUser, Content: "closed-reflow"},
		})
		chain.land(event.Event{
			Key: "out-closed", Type: event.TypeAgentOutput, Timestamp: time.Now(),
			Owner: addr, Source: addr, Target: addr,
			Meta:    map[string]string{event.MetaKeyInputEvents: fmt.Sprintf("[%q]", reflowKey)},
			Message: model.Message{Role: model.RoleAssistant, Content: "already-answered"},
		})

		loop := NewLoop(nil, state.NewOccupancy(), "inst-closed-reflow")
		loop.SetChain(chain)
		loop.SetTaskLedger(ledger)
		c := newConsumer(addr, loop, nil)
		seg := &segment{
			inv:   Invocation{InvocationID: "inv-closed-reflow", Address: addr, Instance: loop.instance},
			dirty: false,
		}

		advanced, failed := c.driveSegment(ctx, seg)
		if advanced || len(failed) != 1 || failed[0] != taskID {
			t.Fatalf("driveSegment(failConsume) = (%v, %v), want (false, [%s])", advanced, failed, taskID)
		}
		if len(ledger.PendingReflow(addr)) != 1 {
			t.Fatalf("PendingReflow after failed consume = %+v, want 1", ledger.PendingReflow(addr))
		}

		mu.Lock()
		failConsume = false
		mu.Unlock()
		advanced, failed = c.driveSegment(ctx, seg)
		if advanced || len(failed) != 0 {
			t.Fatalf("driveSegment(okConsume) = (%v, %v), want (false, nil)", advanced, failed)
		}
		if len(ledger.PendingReflow(addr)) != 0 {
			t.Fatalf("PendingReflow after successful consume = %+v, want empty", ledger.PendingReflow(addr))
		}
	})

	t.Run("final round tool call close success returns advanced true and propagates failedClosed", func(t *testing.T) {
		addr := event.Address{AgentID: "agent-a", SessionID: "final-ok-adv"}
		const closedTaskID = event.TaskID("task-closed-fin")
		closedReflowKey := event.EventID("task-reflow-" + string(closedTaskID))

		serving := &scriptedReflowModel{}
		serving.enqueue(func(*model.Request) (<-chan *model.Response, error) {
			return streamReply(model.Message{
				Role:      model.RoleAssistant,
				ToolCalls: []model.ToolCall{closingRoundCall("call-fin-ok", "noop")},
			})
		})
		bindings := testBindings(t, map[event.AgentID]state.AgentBinding{
			"agent-a": {Model: serving, PromptSource: state.PromptSource{Version: "v1"}},
		})
		chain := newInvariantLoopHistory()
		ledger := NewLedgerTasks(task.NewMemoryRegistry(), task.NewMemoryAdmission(), func(_ context.Context, scope event.Address, id event.EventID, factType string, body []byte) (plugin.CommittedFact, error) {
			if id == event.EventID("task-consumed-"+string(closedTaskID)) {
				return plugin.CommittedFact{}, errors.New("closed consume failed")
			}
			key, err := chain.commit(event.Event{
				Key: id, Type: factType, Timestamp: time.Now(),
				Owner: scope, Source: scope, Target: scope,
			})
			if err != nil {
				return plugin.CommittedFact{}, err
			}
			return plugin.CommittedFact{ID: key, Type: factType, Body: body, Timestamp: time.Now()}, nil
		})
		if _, err := ledger.Admit(ctx, task.Spec{TaskID: closedTaskID, CallID: "c-cf", Source: addr, Target: addr}); err != nil {
			t.Fatalf("Admit: %v", err)
		}
		if err := ledger.Settle(ctx, addr, closedTaskID, task.StatusSettled, "CF_BODY", "r-cf"); err != nil {
			t.Fatalf("Settle: %v", err)
		}
		chain.land(event.Event{
			Key: closedReflowKey, Type: event.TypeFeedback, Timestamp: time.Now(),
			Owner: addr, Source: addr, Target: addr,
			Message: model.Message{Role: model.RoleUser, Content: "cf-reflow"},
		})
		chain.land(event.Event{
			Key: "out-cf", Type: event.TypeAgentOutput, Timestamp: time.Now(),
			Owner: addr, Source: addr, Target: addr,
			Meta:    map[string]string{event.MetaKeyInputEvents: fmt.Sprintf("[%q]", closedReflowKey)},
			Message: model.Message{Role: model.RoleAssistant, Content: "cf-done"},
		})

		loop := NewLoop(bindings, state.NewOccupancy(), "inst-final-ok")
		loop.SetChain(chain)
		loop.SetFactCommitter(factCommitterOf(chain.commit))
		loop.SetTaskLedger(ledger)

		var delivered []SegmentAnswer
		c := newConsumer(addr, loop, func(_ context.Context, _ event.Address, ans SegmentAnswer) {
			delivered = append(delivered, ans)
		})
		seg := &segment{
			inv:    Invocation{InvocationID: "inv-final-ok", Address: addr, Instance: loop.instance},
			policy: FinalRoundPolicy{MaxRounds: 1},
			rounds: 1,
			dirty:  true,
		}
		c.mu.Lock()
		c.flying = seg
		c.mu.Unlock()

		advanced, failed := c.driveSegment(ctx, seg)
		if !advanced {
			t.Fatal("driveSegment on final-round close success returned advanced=false, want true")
		}
		if len(failed) != 1 || failed[0] != closedTaskID {
			t.Fatalf("failed = %v, want [%s]", failed, closedTaskID)
		}
		if len(delivered) != 1 || delivered[0].Err != nil || delivered[0].Turn.Terminal != model.KindCompleted {
			t.Fatalf("delivered = %+v, want 1 completed answer", delivered)
		}
	})

	t.Run("non-tool close failure with attached reflow returns advanced true and failed IDs", func(t *testing.T) {
		addr := event.Address{AgentID: "agent-a", SessionID: "nontool-close-fail"}
		serving := &scriptedReflowModel{}
		serving.enqueue(func(*model.Request) (<-chan *model.Response, error) {
			return streamReply(model.Message{Role: model.RoleAssistant, Content: "answer"})
		})
		bindings := testBindings(t, map[event.AgentID]state.AgentBinding{
			"agent-a": {Model: serving, PromptSource: state.PromptSource{Version: "v1"}},
		})
		loop := NewLoop(bindings, state.NewOccupancy(), "inst-nontool-fail")
		chain := newInvariantLoopHistory()
		loop.SetChain(chain)
		loop.SetFactCommitter(factCommitterOf(func(evt event.Event) (event.EventID, error) {
			if evt.Type == event.TypeAgentOutput {
				return "", errors.New("output commit failed")
			}
			return chain.commit(evt)
		}))

		c := newConsumer(addr, loop, nil)
		seg := &segment{
			inv:   Invocation{InvocationID: "inv-nontool-fail", Address: addr, Instance: loop.instance},
			dirty: true,
		}
		seg.attachReflow("task-nt-1")
		c.mu.Lock()
		c.flying = seg
		c.mu.Unlock()

		advanced, failed := c.driveSegment(ctx, seg)
		if !advanced {
			t.Fatal("driveSegment on non-tool close failure returned advanced=false, want true")
		}
		if len(failed) != 1 || failed[0] != "task-nt-1" {
			t.Fatalf("failed = %v, want [task-nt-1]", failed)
		}
	})
}

type warnCaptureLog struct {
	*consumerLog
}

func (l *warnCaptureLog) Warnf(format string, args ...any) {
	l.take("warn", fmt.Sprintf(format, args...))
}

func TestSettleSegmentSyncChainWarning(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-a", SessionID: "settle-sync-warn"}

	t.Run("syncChain success logs no settle warning", func(t *testing.T) {
		logger := &warnCaptureLog{consumerLog: &consumerLog{}}
		watchConsumerLog(t, logger)
		chain := &corruptIncrementalChain{
			facts: []event.Event{
				{Key: "in-1", Type: event.TypeExternalInput, Owner: addr, Source: addr, Target: addr},
			},
		}
		loop := NewLoop(nil, state.NewOccupancy(), "inst-settle-ok")
		loop.SetChain(chain)
		c := newConsumer(addr, loop, nil)
		seg := &segment{inv: Invocation{InvocationID: "inv-settle-ok", Address: addr, Instance: loop.instance}}
		c.settleSegment(ctx, seg, SegmentAnswer{Consumed: []event.EventID{"in-1"}}, true)

		if logger.mentions("warn", "consumer chain sync after settle failed") {
			t.Fatalf("unexpected settle sync warning: %v", logger.at("warn"))
		}
		c.mu.Lock()
		chainLen := len(c.chain)
		c.mu.Unlock()
		if chainLen != 1 {
			t.Fatalf("synced chain len = %d, want 1", chainLen)
		}
	})

	t.Run("syncChain error logs settle warning", func(t *testing.T) {
		logger := &warnCaptureLog{consumerLog: &consumerLog{}}
		watchConsumerLog(t, logger)
		chain := &corruptIncrementalChain{
			failErr: durable.ErrArchiveCorrupt,
		}
		loop := NewLoop(nil, state.NewOccupancy(), "inst-settle-err")
		loop.SetChain(chain)
		c := newConsumer(addr, loop, nil)
		seg := &segment{inv: Invocation{InvocationID: "inv-settle-err", Address: addr, Instance: loop.instance}}
		c.settleSegment(ctx, seg, SegmentAnswer{Consumed: []event.EventID{"in-1"}}, true)

		if !logger.mentions("warn", "consumer chain sync after settle failed") {
			t.Fatalf("warn lines = %v, want settle sync warning", logger.at("warn"))
		}
	})
}

func TestAnswerForExpiredSyncErrorAndCachedHit(t *testing.T) {
	ctx := context.Background()
	addr := event.Address{AgentID: "agent-a", SessionID: "answer-for-paths"}

	t.Run("unexpired cached answer hit returns true and survives closed consumer", func(t *testing.T) {
		loop := NewLoop(nil, state.NewOccupancy(), "inst-ans-hit")
		c := newConsumer(addr, loop, nil)
		c.mu.Lock()
		c.answers["k-hit"] = &closedAnswer{
			answer: SegmentAnswer{Body: "cached-body", Consumed: []event.EventID{"k-hit"}},
			at:     time.Now(),
		}
		c.mu.Unlock()

		got, ok, err := c.answerFor([]event.EventID{"k-hit"})
		if err != nil || !ok || got.Body != "cached-body" {
			t.Fatalf("answerFor = (%+v, %v, %v), want (cached-body, true, nil)", got, ok, err)
		}

		close(c.done)
		ans, err := c.WaitAnswer(ctx, []event.EventID{"k-hit"})
		if err != nil || ans.Body != "cached-body" {
			t.Fatalf("WaitAnswer(closed) = (%+v, %v), want (cached-body, nil)", ans, err)
		}
	})

	t.Run("expired cached answer propagates syncChain error and rebuilds on recovery", func(t *testing.T) {
		chain := &corruptIncrementalChain{
			failErr: durable.ErrArchiveCorrupt,
		}
		loop := NewLoop(nil, state.NewOccupancy(), "inst-ans-exp")
		loop.SetChain(chain)
		c := newConsumer(addr, loop, nil)
		c.mu.Lock()
		c.answers["k-exp"] = &closedAnswer{
			answer: SegmentAnswer{Body: "stale-body", Consumed: []event.EventID{"k-exp"}},
			at:     time.Now().Add(-answerTTL - time.Minute),
		}
		c.mu.Unlock()

		if _, ok, err := c.answerFor([]event.EventID{"k-exp"}); !errors.Is(err, durable.ErrArchiveCorrupt) || ok {
			t.Fatalf("answerFor(corrupt) = (%v, %v), want (false, ErrArchiveCorrupt)", ok, err)
		}

		chain.mu.Lock()
		chain.failErr = nil
		chain.facts = []event.Event{
			{
				Key: "out-exp", Type: event.TypeAgentOutput, Timestamp: time.Now(),
				InvocationID: "inv-exp-1",
				Owner:        addr, Source: addr, Target: addr,
				Meta:    map[string]string{event.MetaKeyInputEvents: `["k-exp"]`},
				Message: model.Message{Role: model.RoleAssistant, Content: "rebuilt-body"},
			},
		}
		chain.mu.Unlock()

		got, ok, err := c.answerFor([]event.EventID{"k-exp"})
		if err != nil || !ok || got.Body != "rebuilt-body" {
			t.Fatalf("answerFor(recovered) = (%+v, %v, %v), want (rebuilt-body, true, nil)", got, ok, err)
		}
	})
}
