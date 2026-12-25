package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	trpclog "trpc.group/trpc-go/trpc-agent-go/log"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// TestDelegationObservation pins the lines the delegation ledger writes for every admission and every settle.
//   - a fresh admission writes one DEBUG line carrying the task, the agent and the call
//   - a settle that lands writes one INFO line carrying the task, the agent, the terminal and the elapsed time
//   - a settle whose ledger commit fails and every named refusal write their own DEBUG line
//   - a logger that fails blocks neither the admission nor the settle: the bypass drops the line and keeps the ledger
func TestDelegationObservation(t *testing.T) {
	ctx := context.Background()

	t.Run("a fresh admission and its settle write their lines", func(t *testing.T) {
		observer := &delegationObserver{}
		defer watchDelegationLog(t, observer)()
		tasks := newDelegationTasksFace()
		tasks.deliverFresh(task.AdmissionReceipt{CallID: "call-1", TaskID: "task-1", Accepted: true, Kind: task.AdmissionFresh})
		ledger := NewDelegator(tasks, nil, "inst-1")
		if _, err := ledger.Delegate(ctx, observationDelegation("call-1")); err != nil {
			t.Fatalf("admit the delegation: %v", err)
		}
		if !observer.mentions("debug", "delegation admitted", "result=fresh", "task=task-1", "agent=helper", "call=call-1") {
			t.Fatalf("debug lines = %v, want the fresh admission beside its task, agent and call", observer.all())
		}
		if _, err := ledger.Complete(ctx, "task-1", task.StatusSettled, "fact-1"); err != nil {
			t.Fatalf("settle the delegation: %v", err)
		}
		if !observer.mentions("info", "delegation settled", "task=task-1", "agent=helper", "status=settled", "elapsed=") {
			t.Fatalf("info lines = %v, want the landed settle beside its terminal and elapsed time", observer.all())
		}
	})

	t.Run("a failed settle and a refused admission write their lines", func(t *testing.T) {
		observer := &delegationObserver{}
		defer watchDelegationLog(t, observer)()
		tasks := newDelegationTasksFace()
		tasks.deliverFresh(task.AdmissionReceipt{CallID: "call-1", TaskID: "task-1", Accepted: true, Kind: task.AdmissionFresh})
		ledger := NewDelegator(tasks, nil, "inst-1")
		if _, err := ledger.Delegate(ctx, Delegation{}); err == nil {
			t.Fatal("admission of an unnamed delegation = nil, want the named refusal")
		}
		if !observer.mentions("debug", "delegation refused", "result=unnamed") {
			t.Fatalf("debug lines = %v, want the refusal that names the missing call identity", observer.all())
		}
		if _, err := ledger.Delegate(ctx, observationDelegation("call-1")); err != nil {
			t.Fatalf("admit the delegation: %v", err)
		}
		settleErr := errors.New("ledger unavailable")
		tasks.failSettle(settleErr)
		if _, err := ledger.Complete(ctx, "task-1", task.StatusSettled, "fact-1"); !errors.Is(err, settleErr) {
			t.Fatalf("settle with failing ledger = %v, want %v", err, settleErr)
		}
		if !observer.mentions("debug", "delegation refused", "result=settle", "task=task-1") {
			t.Fatalf("debug lines = %v, want the settle refusal", observer.all())
		}
		if observer.mentions("info", "delegation settled") {
			t.Fatalf("info lines = %v, want no landed settle after a failed commit", observer.all())
		}
		if pending := ledger.Pending(); pending != 1 {
			t.Fatalf("pending delegations after failed settle = %d, want 1", pending)
		}
		if _, err := ledger.Complete(ctx, "task-2", task.StatusSettled, "fact-2"); err == nil {
			t.Fatal("settle of an unknown task = nil, want the named refusal")
		}
		if !observer.mentions("debug", "delegation refused", "result=unknown", "task=task-2") {
			t.Fatalf("debug lines = %v, want the refusal that names the unknown task", observer.all())
		}
	})

	t.Run("a failing logger blocks neither the admission nor the settle", func(t *testing.T) {
		observer := &delegationObserver{panicsLeft: 2}
		defer watchDelegationLog(t, observer)()
		tasks := newDelegationTasksFace()
		tasks.deliverFresh(task.AdmissionReceipt{CallID: "call-1", TaskID: "task-1", Accepted: true, Kind: task.AdmissionFresh})
		ledger := NewDelegator(tasks, nil, "inst-1")
		if _, err := ledger.Delegate(ctx, observationDelegation("call-1")); err != nil {
			t.Fatalf("admit the delegation beside a failing logger: %v", err)
		}
		if notice, err := ledger.Complete(ctx, "task-1", task.StatusSettled, "fact-1"); err != nil || notice.TaskID != "task-1" {
			t.Fatalf("settle beside a failing logger = (%v, %v), want the settle of the admitted task", notice, err)
		}
		if pending := ledger.Pending(); pending != 0 {
			t.Fatalf("pending delegations = %d, want none after the settle landed", pending)
		}
	})
}

// observationDelegation is one delegation of the observation checks: a complete
// call identity, a complete target address and the initiating reference the pin
// takes.
func observationDelegation(callID string) Delegation {
	return Delegation{
		InvocationID: "inv-1",
		DecisionID:   "dec-1",
		CallID:       callID,
		Sites:        DelegationSites{Target: event.Address{AgentID: "helper", SessionID: "session-helper"}},
	}
}

// delegationTasksFace is the single-ledger task face the observation checks hand the ledger.
type delegationTasksFace struct {
	mu        sync.Mutex
	entries   map[event.TaskID]task.TaskEntry
	settleErr error
	receipt   task.AdmissionReceipt
}

// newDelegationTasksFace returns an empty task face.
func newDelegationTasksFace() *delegationTasksFace {
	return &delegationTasksFace{entries: map[event.TaskID]task.TaskEntry{}}
}

// Admit answers the configured admission receipt and records fresh entries.
func (f *delegationTasksFace) Admit(_ context.Context, spec task.Spec) (task.AdmissionReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.receipt.Accepted && f.receipt.Kind == task.AdmissionFresh {
		spec.TaskID = f.receipt.TaskID
		f.entries[f.receipt.TaskID] = task.TaskEntry{
			TaskID: f.receipt.TaskID,
			Spec:   spec,
			Status: task.StatusAccepted,
		}
	}
	return f.receipt, nil
}

// Settle updates the entry's terminal status unless a failure was injected.
func (f *delegationTasksFace) Settle(_ context.Context, _ event.Address, taskID event.TaskID, status task.Status, resultText string, resultEvent event.EventID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.settleErr != nil {
		return f.settleErr
	}
	entry, ok := f.entries[taskID]
	if !ok {
		return task.ErrTaskNotFound
	}
	entry.Status = status
	entry.ResultText = resultText
	entry.ResultEvent = resultEvent
	f.entries[taskID] = entry
	return nil
}

// PendingReflow returns settled unconsumed entries owned by source.
func (f *delegationTasksFace) PendingReflow(source event.Address) []task.TaskEntry {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []task.TaskEntry
	for _, entry := range f.entries {
		if entry.Spec.Source == source && entry.Status.IsTerminal() && !entry.Consumed {
			out = append(out, entry)
		}
	}
	return out
}

// Consume marks taskID consumed.
func (f *delegationTasksFace) Consume(_ context.Context, _ event.Address, taskID event.TaskID, consumedEvent event.EventID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	entry, ok := f.entries[taskID]
	if !ok {
		return task.ErrTaskNotFound
	}
	entry.Consumed = true
	entry.ConsumedEvent = consumedEvent
	f.entries[taskID] = entry
	return nil
}

// UnsettledTasks returns entries not yet in a terminal status.
func (f *delegationTasksFace) UnsettledTasks(source ...event.Address) []task.TaskEntry {
	f.mu.Lock()
	defer f.mu.Unlock()
	hasFilter := len(source) > 0 && source[0] != (event.Address{})
	var out []task.TaskEntry
	for _, entry := range f.entries {
		if hasFilter && entry.Spec.Source != source[0] {
			continue
		}
		if !entry.Status.IsTerminal() {
			out = append(out, entry)
		}
	}
	return out
}

// failSettle injects an error returned by Settle.
func (f *delegationTasksFace) failSettle(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settleErr = err
}

// deliverFresh makes the face answer the receipt named from now on.
func (f *delegationTasksFace) deliverFresh(receipt task.AdmissionReceipt) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.receipt = receipt
}

// delegationObserver is the framework logger the observation checks of this
// package read the delegation face through: it records every line beside its
// level and refuses the writes its counter still holds by panicking.
type delegationObserver struct {
	mu         sync.Mutex
	lines      []string
	panicsLeft int
}

// record takes one line at the named level, or refuses it by panicking.
func (o *delegationObserver) record(level, text string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.panicsLeft > 0 {
		o.panicsLeft--
		panic("the logger refused the write")
	}
	o.lines = append(o.lines, level+": "+text)
}

// Debug records one debug line.
func (o *delegationObserver) Debug(args ...any) { o.record("debug", fmt.Sprint(args...)) }

// Debugf records one formatted debug line.
func (o *delegationObserver) Debugf(format string, args ...any) {
	o.record("debug", fmt.Sprintf(format, args...))
}

// Info records one info line.
func (o *delegationObserver) Info(args ...any) { o.record("info", fmt.Sprint(args...)) }

// Infof records one formatted info line.
func (o *delegationObserver) Infof(format string, args ...any) {
	o.record("info", fmt.Sprintf(format, args...))
}

// Warn records one warning line.
func (o *delegationObserver) Warn(args ...any) { o.record("warn", fmt.Sprint(args...)) }

// Warnf records one formatted warning line.
func (o *delegationObserver) Warnf(format string, args ...any) {
	o.record("warn", fmt.Sprintf(format, args...))
}

// Error records one error line.
func (o *delegationObserver) Error(args ...any) { o.record("error", fmt.Sprint(args...)) }

// Errorf records one formatted error line.
func (o *delegationObserver) Errorf(format string, args ...any) {
	o.record("error", fmt.Sprintf(format, args...))
}

// Fatal records one fatal line without ending the test binary.
func (o *delegationObserver) Fatal(args ...any) { o.record("fatal", fmt.Sprint(args...)) }

// Fatalf records one formatted fatal line without ending the test binary.
func (o *delegationObserver) Fatalf(format string, args ...any) {
	o.record("fatal", fmt.Sprintf(format, args...))
}

// all reports every line taken, whatever the level.
func (o *delegationObserver) all() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.lines...)
}

// mentions reports whether one line taken at the level carries every fragment.
func (o *delegationObserver) mentions(level string, fragments ...string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, line := range o.lines {
		if !strings.HasPrefix(line, level+": ") {
			continue
		}
		holds := true
		for _, fragment := range fragments {
			if !strings.Contains(line, fragment) {
				holds = false
				break
			}
		}
		if holds {
			return true
		}
	}
	return false
}

// watchDelegationLog points the framework logger at the observer for the duration
// of one check and answers the restore that ends it, so a check reads the lines of
// its own face and leaves the package logger as it found it.
func watchDelegationLog(t *testing.T, observer trpclog.Logger) func() {
	t.Helper()
	restore := swapFrameworkLogger(observer)
	t.Cleanup(restore)
	return restore
}

// TestDelegatedTaskCommitFailureLeavesNoSegment pins that a refused task commit leaves the delegated round unstarted.
// - the caller reads the named cause of the refusal beside the failed terminal
// - the chain holds the instruction and the material facts and no task fact
// - no segment of the site was driven: no model request and the resident instance rests
// - a restarted loop over the same chain drives nothing either: the batch is read only through its task fact
func TestDelegatedTaskCommitFailureLeavesNoSegment(t *testing.T) {
	refused := errors.New("agent: the ledger refused the task fact")
	site := event.Address{AgentID: "agent-reviewer", SessionID: "session-caller#sub:call-review"}
	loop := NewLoop(placeholderBindings(t), state.NewOccupancy(), "instance-batch")
	history := newInvariantLoopHistory()
	loop.SetChain(history)
	ledger := &batchCommitFace{history: history, refuse: delegatedPartTask, cause: refused}
	loop.SetFactCommitter(factCommitterOf(ledger.commit))

	script := newInvariantLoopModel("the round must not run", nil)
	binding := state.AgentBinding{Model: script, PromptSource: state.PromptSource{Version: "v1"}}
	consumers := NewConsumers(loop, context.Background(), nil)
	loop.SetConsumers(consumers)
	t.Cleanup(func() { stopLoopAndJoin(loop) })

	ctx, cancel := context.WithTimeout(context.Background(), backflowNestedBudget)
	defer cancel()
	answer, err := loop.SubmitDelegated(ctx, DelegatedInput{
		Site:        site,
		Binding:     binding,
		Instruction: "record every finding beside the file it names",
		Request:     "the task whose commit the ledger refuses",
		Materials: []event.Event{{
			Key:     "ev-source",
			Type:    event.TypeExternalInput,
			Message: model.Message{Role: model.RoleUser, Content: "the material the batch projects"},
		}},
	})
	if err == nil {
		t.Fatalf("the refused task commit answered no error: the round ran beside a batch that never closed (answer=%+v)", answer)
	}
	if !errors.Is(err, refused) {
		t.Fatalf("the refused task commit answered %v, want the named cause %v", err, refused)
	}
	if answer.Status != task.StatusFailed || !strings.Contains(answer.Failure, refused.Error()) {
		t.Fatalf("the refused round = (%q, %q), want the failed terminal naming %q", answer.Failure, answer.Status, refused.Error())
	}

	facts := history.SessionFacts(site)
	parts := map[string]int{}
	for _, fact := range facts {
		parts[fact.Meta[delegatedPartMeta]]++
	}
	if parts[delegatedPartInstruction] != 1 || parts[delegatedPartMaterial] != 1 || parts[delegatedPartTask] != 0 {
		t.Fatalf("facts of the refused batch = %v, want the instruction and the material landed and no task: %+v", parts, facts)
	}

	if requests := script.requestMessages(); len(requests) != 0 {
		t.Fatalf("model requests = %d beside a batch whose task never landed, want no segment driven: %+v", len(requests), requests)
	}
	resident := consumers.Ensure(site)
	if resident == nil {
		t.Fatalf("the resident instance of %s = nil, want the mounted instance the round would run on", site.SessionID)
	}
	invariantAwait(t, resident.Resting)

	restarted := NewLoop(placeholderBindings(t), state.NewOccupancy(), "instance-batch-restart")
	restarted.SetChain(history)
	restartedScript := newInvariantLoopModel("the restarted round must not run", nil)
	restartedBinding := state.AgentBinding{Model: restartedScript, PromptSource: state.PromptSource{Version: "v1"}}
	restartedScripts := NewConsumers(restarted, context.Background(), nil)
	restarted.SetConsumers(restartedScripts)
	t.Cleanup(func() { stopLoopAndJoin(restarted) })
	instance := restartedScripts.mount(site, &restartedBinding)
	if instance == nil {
		t.Fatalf("the restarted loop mounted no instance for %s", site.SessionID)
	}
	instance.Wake()
	invariantAwait(t, instance.Resting)
	if requests := restartedScript.requestMessages(); len(requests) != 0 {
		t.Fatalf("model requests = %d after the restart, want the orphan facts to drive nothing: %+v", len(requests), requests)
	}
}

// batchCommitFace is the commit face of one delegated batch that refuses the
// named part: every other fact lands into the chain face the way the run's
// ledger lands it, and the part it was fixed to refuse answers the named cause
// beside no record.
type batchCommitFace struct {
	mu      sync.Mutex
	history *invariantLoopHistory
	refuse  string
	cause   error
	seq     int
}

// commit keeps one fact of the batch, or answers the refusal the face was fixed
// with when the fact states the refused part.
func (f *batchCommitFace) commit(evt event.Event) (event.EventID, error) {
	if evt.Meta[delegatedPartMeta] == f.refuse {
		return "", f.cause
	}
	f.mu.Lock()
	if evt.Key == "" {
		f.seq++
		evt.Key = event.EventID(fmt.Sprintf("minted-batch-%d", f.seq))
	}
	f.mu.Unlock()
	f.history.land(evt)
	return evt.Key, nil
}

// TestDelegatedInstructionLandsOncePerSite pins that a delegated instruction commits once per execution site.
// - the site's chain holds exactly one system-message fact under the stable site key, carrying the instruction, its part and the delegation lineage
// - the fact carries no stamp of the round it was committed beside
// - a second round of the same site re-commits that identity and lands no second fact, while both rounds read it as a system message
func TestDelegatedInstructionLandsOncePerSite(t *testing.T) {
	const instruction = "record every finding beside the file it names"
	site := event.Address{AgentID: "agent-reviewer", SessionID: "session-caller#sub:call-review"}
	loop := NewLoop(placeholderBindings(t), state.NewOccupancy(), "instance-instruction")
	history := newInvariantLoopHistory()
	loop.SetChain(history)
	ledger := newDelegatedBatchLedger(history)
	loop.SetFactCommitter(factCommitterOf(ledger.commit))

	script := newInvariantLoopModel("review recorded", nil)
	binding := state.AgentBinding{Model: script, PromptSource: state.PromptSource{Version: "v1"}}
	consumers := NewConsumers(loop, context.Background(), nil)
	loop.SetConsumers(consumers)
	t.Cleanup(func() { stopLoopAndJoin(loop) })

	ctx, cancel := context.WithTimeout(context.Background(), backflowNestedBudget)
	defer cancel()
	for _, body := range []string{"review the first change", "review the second change"} {
		answer, err := loop.SubmitDelegated(ctx, DelegatedInput{
			Site:        site,
			Binding:     binding,
			Instruction: instruction,
			Request:     body,
		})
		if err != nil {
			t.Fatalf("the delegated round of %q = %v, want the settled answer", body, err)
		}
		if answer.Status != task.StatusSettled || answer.Body != "review recorded" {
			t.Fatalf("the delegated round of %q = (%q, %q), want the settled body the site produced", body, answer.Body, answer.Status)
		}
	}

	facts := history.SessionFacts(site)
	instructions := make([]event.Event, 0, 1)
	for _, fact := range facts {
		if fact.Meta[delegatedPartMeta] == delegatedPartInstruction {
			instructions = append(instructions, fact)
		}
	}
	if len(instructions) != 1 {
		t.Fatalf("instruction facts on the site chain = %d, want the one instruction of the site: %+v", len(instructions), facts)
	}
	got := instructions[0]
	if want := "delegated-agent-reviewer@session-caller#sub:call-review-instruction"; string(got.Key) != want {
		t.Fatalf("instruction fact key = %q, want the stable site key %q", got.Key, want)
	}
	if got.Type != event.TypeExternalInput {
		t.Fatalf("instruction fact type = %q, want the external input %q", got.Type, event.TypeExternalInput)
	}
	if got.Message.Role != model.RoleSystem {
		t.Fatalf("instruction fact role = %q, want the system message the instruction lands as", got.Message.Role)
	}
	if got.Message.Content != instruction {
		t.Fatalf("instruction fact body = %q, want the instruction the round runs under", got.Message.Content)
	}
	if got.Meta[event.MetaKeyTriggerSource] != event.LineageDelegation {
		t.Fatalf("instruction fact lineage = %q, want the delegation lineage %q", got.Meta[event.MetaKeyTriggerSource], event.LineageDelegation)
	}
	if got.DecisionID != "" || got.AttemptID != "" || got.CallID != "" || got.EpisodeID != "" || got.TaskID != "" {
		t.Fatalf("instruction fact carries round stamps (%q, %q, %q, %q, %q): the fact is one fact of the site",
			got.DecisionID, got.AttemptID, got.CallID, got.EpisodeID, got.TaskID)
	}

	if attempted := ledger.attempted(delegatedPartInstruction); attempted != 2 {
		t.Fatalf("instruction commits attempted = %d, want one per round so a re-entry keeps the fact of the site", attempted)
	}
	if landed := ledger.landed(delegatedPartInstruction); landed != 1 {
		t.Fatalf("instruction facts landed = %d, want the one identity the site already names", landed)
	}

	tasks := 0
	for _, fact := range facts {
		if fact.Meta[delegatedPartMeta] == delegatedPartTask {
			tasks++
		}
	}
	if tasks != 2 {
		t.Fatalf("task facts on the site chain = %d, want one per round", tasks)
	}

	requests := script.requestMessages()
	if len(requests) != 2 {
		t.Fatalf("model requests = %d, want the one request of each round", len(requests))
	}
	for at, messages := range requests {
		if !carriesSystemMessage(messages, instruction) {
			t.Fatalf("round %d request carries no system message with the instruction: %+v", at+1, messages)
		}
	}
}

// carriesSystemMessage reports whether one request carries the text as a system
// message.
func carriesSystemMessage(messages []model.Message, text string) bool {
	for _, message := range messages {
		if message.Role == model.RoleSystem && message.Content == text {
			return true
		}
	}
	return false
}

// delegatedBatchLedger is the commit face of one delegated batch. It lands each
// fact into the chain face the way the run's ledger does — one record per
// identity, and a second commit under an identity the ledger already names is
// the commitment it already is — and counts what it saw per delegated part, so a
// check tells a commit that landed from one that was answered as an idempotent
// replay.
type delegatedBatchLedger struct {
	mu      sync.Mutex
	history *invariantLoopHistory
	facts   map[event.EventID]event.Event
	seq     int
	seen    map[string]int
	land    map[string]int
}

// newDelegatedBatchLedger returns a ledger landing into the named chain face.
func newDelegatedBatchLedger(history *invariantLoopHistory) *delegatedBatchLedger {
	return &delegatedBatchLedger{
		history: history,
		facts:   map[event.EventID]event.Event{},
		seen:    map[string]int{},
		land:    map[string]int{},
	}
}

// commit keeps one committed fact under its identity: a key the ledger already
// holds is answered as the fact it already names and lands nothing.
func (l *delegatedBatchLedger) commit(evt event.Event) (event.EventID, error) {
	l.mu.Lock()
	if evt.Key == "" {
		l.seq++
		evt.Key = event.EventID(fmt.Sprintf("minted-instruction-%d", l.seq))
	}
	part := evt.Meta[delegatedPartMeta]
	l.seen[part]++
	_, held := l.facts[evt.Key]
	if !held {
		l.facts[evt.Key] = evt
		l.land[part]++
	}
	l.mu.Unlock()
	if !held {
		l.history.land(evt)
	}
	return evt.Key, nil
}

// attempted reports how many commits of one delegated part the ledger saw.
func (l *delegatedBatchLedger) attempted(part string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.seen[part]
}

// landed reports how many facts of one delegated part the ledger kept.
func (l *delegatedBatchLedger) landed(part string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.land[part]
}

// TestDelegatedInputRefusalLandsNothing pins that a refused delegated input commit leaves the round unstarted and the chain empty.
// - the caller reads the named cause of the refusal, not a silently empty round
// - the chain holds no input fact of the site: the refused fact was never landed
// - exactly one commit was attempted, and it is the instruction as a system message under the stable site key, stamped with its part and lineage
// - no segment of the site was driven: no model request and the resident instance rests
func TestDelegatedInputRefusalLandsNothing(t *testing.T) {
	refused := errors.New("agent: the ledger refused the delegated input")
	site := event.Address{AgentID: "agent-refused", SessionID: "session-refused"}
	loop := NewLoop(placeholderBindings(t), state.NewOccupancy(), "instance-refused")
	history := newInvariantLoopHistory()
	loop.SetChain(history)

	var mu sync.Mutex
	var attempts []event.Event
	loop.SetFactCommitter(factCommitterOf(func(evt event.Event) (event.EventID, error) {
		mu.Lock()
		attempts = append(attempts, evt)
		mu.Unlock()
		return "", refused
	}))

	consumers := NewConsumers(loop, context.Background(), nil)
	loop.SetConsumers(consumers)
	t.Cleanup(func() { stopLoopAndJoin(loop) })
	script := newInvariantLoopModel("the delegated turn must not run", nil)
	binding := state.AgentBinding{Model: script, PromptSource: state.PromptSource{Version: "v1"}}

	ctx, cancel := context.WithTimeout(context.Background(), backflowNestedBudget)
	defer cancel()
	answer, err := loop.SubmitDelegated(ctx, DelegatedInput{
		Site:        site,
		Binding:     binding,
		Instruction: "run only after the input commits",
		Request:     "the task whose commit the ledger refuses",
		Materials:   []event.Event{{Key: "ev-refused-source", Type: event.TypeExternalInput}},
	})
	if err == nil {
		t.Fatalf("the refused delegated input answered no error: the round ran beside a fact that never landed (answer=%+v)", answer)
	}
	if !errors.Is(err, refused) {
		t.Fatalf("the refused delegated input answered %v, want the named cause %v", err, refused)
	}
	if !strings.Contains(err.Error(), refused.Error()) {
		t.Fatalf("the refusal text %q does not name the cause %q", err.Error(), refused.Error())
	}

	if facts := history.SessionFacts(site); len(facts) != 0 {
		t.Fatalf("the chain of %s holds %d fact(s) beside a refused commit: %+v", site.SessionID, len(facts), facts)
	}

	mu.Lock()
	got := append([]event.Event(nil), attempts...)
	mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("commit attempts = %d, want exactly the first fact of the batch the round commits", len(got))
	}
	if got[0].Type != event.TypeExternalInput {
		t.Fatalf("the attempted fact type = %q, want the external input %q", got[0].Type, event.TypeExternalInput)
	}
	if got[0].Message.Role != model.RoleSystem {
		t.Fatalf("the attempted fact role = %q, want the system message the instruction lands as", got[0].Message.Role)
	}
	if got[0].Message.Content != "run only after the input commits" {
		t.Fatalf("the attempted fact body = %q, want the instruction the round runs under", got[0].Message.Content)
	}
	if want := "delegated-agent-refused@session-refused-instruction"; string(got[0].Key) != want {
		t.Fatalf("the attempted fact key = %q, want the stable site key %q of the instruction", got[0].Key, want)
	}
	if got[0].Meta[delegatedPartMeta] != delegatedPartInstruction {
		t.Fatalf("the attempted fact part = %q, want the instruction part %q", got[0].Meta[delegatedPartMeta], delegatedPartInstruction)
	}
	if got[0].Meta[event.MetaKeyTriggerSource] != event.LineageDelegation {
		t.Fatalf("the attempted fact lineage = %q, want the delegation lineage %q", got[0].Meta[event.MetaKeyTriggerSource], event.LineageDelegation)
	}
	if got[0].DecisionID != "" || got[0].AttemptID != "" || got[0].CallID != "" || got[0].EpisodeID != "" {
		t.Fatalf("the attempted fact carries round stamps (%q, %q, %q, %q): the instruction is one fact of the site, never a fact of the round",
			got[0].DecisionID, got[0].AttemptID, got[0].CallID, got[0].EpisodeID)
	}

	if requests := script.requestMessages(); len(requests) != 0 {
		t.Fatalf("model requests = %d beside a refused input commit, want no segment driven: %+v", len(requests), requests)
	}
	resident := consumers.Ensure(site)
	if resident == nil {
		t.Fatalf("the resident instance of %s = nil, want the mounted instance the round would run on", site.SessionID)
	}
	invariantAwait(t, resident.Resting)
	if answer.Status != task.StatusFailed {
		t.Fatalf("the refused round answered status %d, want the failed terminal %d", answer.Status, task.StatusFailed)
	}
	if !strings.Contains(answer.Failure, refused.Error()) {
		t.Fatalf("the refused round answers failure %q, want it to name the cause %q", answer.Failure, refused.Error())
	}
}

// TestSingleLedgerDelegationLifecycleAndInterruptedReflow verifies the single-ledger task lifecycle.
//   - failed TaskAdmitted commit rolls back dedup reservation so a retry admits fresh
//   - duplicate dedup keys return the first receipt without recording a second fact or unsettled count
//   - settled and crash-recovery StatusInterrupted entries both reflow once via PendingReflow and persist TaskConsumed
//   - resident Consumer wakes and opens a reflow turn when PendingReflow is non-empty without external inputs
func TestSingleLedgerDelegationLifecycleAndInterruptedReflow(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	issuer := event.Address{AgentID: "main", SessionID: "single-ledger-main"}
	workerSite := event.Address{AgentID: "worker", SessionID: "single-ledger-main#sub:c1"}
	registry := task.NewMemoryRegistry()
	admission := task.NewMemoryAdmission()

	var mu sync.Mutex
	var committed []plugin.CommittedFact
	var seq int64
	failNext := true
	injected := errors.New("fact store unavailable")
	committer := func(_ context.Context, scope event.Address, id event.EventID, factType string, body []byte) (plugin.CommittedFact, error) {
		mu.Lock()
		defer mu.Unlock()
		if failNext {
			failNext = false
			return plugin.CommittedFact{}, injected
		}
		if scope != issuer {
			return plugin.CommittedFact{}, fmt.Errorf("unexpected scope %v, want %v", scope, issuer)
		}
		seq++
		rec := plugin.CommittedFact{
			ID:        id,
			Seq:       seq,
			Timestamp: time.Now().UTC(),
			Type:      factType,
			Body:      append([]byte(nil), body...),
		}
		committed = append(committed, rec)
		return rec, nil
	}

	tasks := NewLedgerTasks(registry, admission, committer)
	delegator := NewDelegator(tasks, nil, "inst-single")
	reqOne := Delegation{
		InvocationID: "inv-single",
		DecisionID:   "dec-1",
		CallID:       "call-1",
		Sites:        DelegationSites{Target: workerSite, Issuer: issuer},
	}
	if _, err := delegator.Delegate(ctx, reqOne); !errors.Is(err, injected) {
		t.Fatalf("first Delegate under commit error = %v, want %v", err, injected)
	}
	if got := delegator.Pending(); got != 0 {
		t.Fatalf("Pending after failed admission = %d, want 0", got)
	}

	receipt1, err := delegator.Delegate(ctx, reqOne)
	if err != nil || !receipt1.Accepted || receipt1.Kind != task.AdmissionFresh {
		t.Fatalf("retry Delegate = (%+v, %v), want fresh receipt", receipt1, err)
	}
	dup, err := delegator.Delegate(ctx, reqOne)
	if err != nil || dup.Kind != task.AdmissionDedup || dup.TaskID != receipt1.TaskID {
		t.Fatalf("duplicate Delegate = (%+v, %v), want dedup of %s", dup, err, receipt1.TaskID)
	}
	if got := delegator.Pending(); got != 1 {
		t.Fatalf("Pending after fresh+dedup = %d, want 1", got)
	}

	reqTwo := Delegation{
		InvocationID: "inv-single",
		DecisionID:   "dec-1",
		CallID:       "call-2",
		Sites:        DelegationSites{Target: workerSite, Issuer: issuer},
	}
	receipt2, err := delegator.Delegate(ctx, reqTwo)
	if err != nil || receipt2.Kind != task.AdmissionFresh {
		t.Fatalf("second Delegate = (%+v, %v), want fresh receipt", receipt2, err)
	}
	if got := delegator.Pending(); got != 2 {
		t.Fatalf("Pending after two fresh tasks = %d, want 2", got)
	}

	if _, err := delegator.CompleteWithResult(ctx, receipt1.TaskID, task.StatusSettled, "evt-res-1", "worker finished"); err != nil {
		t.Fatalf("CompleteWithResult: %v", err)
	}
	interruptedBody, err := task.EncodeSettledFact(receipt2.TaskID, task.StatusInterrupted, "", "")
	if err != nil {
		t.Fatalf("EncodeSettledFact interrupted: %v", err)
	}
	interruptedRec, err := committer(ctx, issuer, event.EventID("task-settled-"+string(receipt2.TaskID)), task.TaskRecordFactType, interruptedBody)
	if err != nil {
		t.Fatalf("commit interrupted fact: %v", err)
	}
	if err := registry.Apply(ctx, issuer, interruptedRec); err != nil {
		t.Fatalf("Apply interrupted fact: %v", err)
	}
	pendingBeforeReflow := tasks.PendingReflow(issuer)
	foundInterrupted := false
	for _, entry := range pendingBeforeReflow {
		if entry.TaskID == receipt2.TaskID && entry.Status == task.StatusInterrupted {
			foundInterrupted = true
			break
		}
	}
	if !foundInterrupted {
		t.Fatalf("PendingReflow before consumption = %+v, want %s as StatusInterrupted", pendingBeforeReflow, receipt2.TaskID)
	}
	if got := delegator.Pending(); got != 0 {
		t.Fatalf("Pending after settled+interrupted = %d, want 0", got)
	}

	script := newInvariantLoopModel("reflow-ack", nil)
	bindings, err := state.NewBindings(map[event.AgentID]state.AgentBinding{
		"main": {Model: script},
	})
	if err != nil {
		t.Fatalf("NewBindings: %v", err)
	}
	loop := NewLoop(bindings, state.NewOccupancy(), "inst-single")
	loop.SetTaskLedger(tasks)
	consumers := NewConsumers(loop, ctx, nil)
	loop.SetConsumers(consumers)
	t.Cleanup(func() { stopLoopAndJoin(loop) })

	consumer := consumers.Ensure(issuer)
	consumer.Wake()
	invariantAwait(t, func() bool { return len(script.requestMessages()) == 1 })
	invariantAwait(t, consumer.Resting)

	reqs := script.requestMessages()
	if !w3Contains(reqs[0], "worker finished") || !w3Contains(reqs[0], "interrupted") {
		t.Fatalf("reflow request messages = %+v, want both settled result and interrupted status", reqs[0])
	}
	if leftover := tasks.PendingReflow(issuer); len(leftover) != 0 {
		t.Fatalf("PendingReflow after consumption = %+v, want empty", leftover)
	}
	if second := loop.stageReflowEvents(ctx, Invocation{Address: issuer, InvocationID: "inv-single"}, nil); len(second) != 0 {
		t.Fatalf("second stageReflowEvents = %+v, want empty (idempotent)", second)
	}
	mu.Lock()
	factCount := len(committed)
	mu.Unlock()
	if factCount != 6 {
		t.Fatalf("committed single-ledger task facts = %d, want 6 (2 admitted, 2 settled, 2 consumed)", factCount)
	}
}

// TestInheritDeclaredBindingDistinguishesNilAndEmptyTools verifies that a non-nil empty tool slice blocks declared tool backfill while nil inherits.
func TestInheritDeclaredBindingDistinguishesNilAndEmptyTools(t *testing.T) {
	declaredTool := &w3Tool{name: "declared_tool", answer: "ok"}
	declaredSet := state.NewToolResources("declared-mcp")
	declaredSet.Register(state.ToolKindFunction, "mcp", &w3Tool{name: "declared_mcp_tool", answer: "mcp-ok"})
	declared := state.AgentBinding{
		Model: newInvariantLoopModel("worker-model", nil),
		Tools: []trpctool.Tool{declaredTool},
		Set:   declaredSet,
	}

	inherited := inheritDeclaredBinding(state.AgentBinding{Tools: nil}, declared)
	if len(inherited.Tools) != 1 || inherited.Tools[0].Declaration().Name != "declared_tool" {
		t.Fatalf("nil tools inherit = %#v, want declared_tool inherited", inherited.Tools)
	}
	if inherited.Set != declaredSet {
		t.Fatalf("nil tools inherit set = %#v, want declaredSet inherited", inherited.Set)
	}
	narrowed := inheritDeclaredBinding(state.AgentBinding{Tools: []trpctool.Tool{}}, declared)
	if narrowed.Tools == nil || len(narrowed.Tools) != 0 {
		t.Fatalf("empty tools inherit = %#v, want non-nil empty slice", narrowed.Tools)
	}
	if narrowed.Set != nil {
		t.Fatalf("empty tools inherit set = %#v, want nil (no declared Set backfill)", narrowed.Set)
	}
	if face, _ := state.ToolFace(narrowed); len(face) != 0 {
		t.Fatalf("empty tools inherit ToolFace = %v, want zero tools", face)
	}
	customTool := &w3Tool{name: "custom_tool", answer: "ok"}
	custom := inheritDeclaredBinding(state.AgentBinding{Tools: []trpctool.Tool{customTool}}, declared)
	if len(custom.Tools) != 1 || custom.Tools[0].Declaration().Name != "custom_tool" {
		t.Fatalf("non-empty tools inherit = %#v, want custom_tool", custom.Tools)
	}
	if custom.Set != declaredSet {
		t.Fatalf("non-empty tools inherit set = %#v, want declaredSet inherited", custom.Set)
	}
	declaredEmptyToolsOnly := state.AgentBinding{
		Model: declared.Model,
		Tools: []trpctool.Tool{},
		Set:   declaredSet,
	}
	inheritedFromEmptyToolsDeclared := inheritDeclaredBinding(state.AgentBinding{Tools: nil}, declaredEmptyToolsOnly)
	if inheritedFromEmptyToolsDeclared.Set != declaredSet {
		t.Fatalf("nil tools inheriting declared with empty Tools and non-nil Set = %#v, want declaredSet", inheritedFromEmptyToolsDeclared.Set)
	}

	bindings, err := state.NewBindings(map[event.AgentID]state.AgentBinding{"worker": declared})
	if err != nil {
		t.Fatalf("NewBindings: %v", err)
	}
	delegator := NewDelegator(nil, bindings, "inst-tools")
	site := event.Address{AgentID: "worker", SessionID: "sess-tools"}

	delegatedInherited := delegator.withBindingFlow(context.Background(), DelegatedInput{
		Site:    site,
		Binding: state.AgentBinding{Tools: nil},
	})
	if len(delegatedInherited.Binding.Tools) != 1 || delegatedInherited.Binding.Tools[0].Declaration().Name != "declared_tool" {
		t.Fatalf("withBindingFlow nil tools = %#v, want declared_tool inherited", delegatedInherited.Binding.Tools)
	}
	if delegatedInherited.Binding.Set != declaredSet {
		t.Fatalf("withBindingFlow nil tools set = %#v, want declaredSet inherited", delegatedInherited.Binding.Set)
	}
	delegatedNarrowed := delegator.withBindingFlow(context.Background(), DelegatedInput{
		Site:    site,
		Binding: state.AgentBinding{Tools: []trpctool.Tool{}},
	})
	if delegatedNarrowed.Binding.Tools == nil || len(delegatedNarrowed.Binding.Tools) != 0 {
		t.Fatalf("withBindingFlow empty tools = %#v, want non-nil empty slice", delegatedNarrowed.Binding.Tools)
	}
	if delegatedNarrowed.Binding.Set != nil {
		t.Fatalf("withBindingFlow empty tools set = %#v, want nil", delegatedNarrowed.Binding.Set)
	}
	if face, _ := state.ToolFace(delegatedNarrowed.Binding); len(face) != 0 {
		t.Fatalf("withBindingFlow empty tools ToolFace = %v, want zero tools", face)
	}
}

func TestInheritIssuerBindingBlocksSetBackfillOnEmptyTools(t *testing.T) {
	issuerModel := newInvariantLoopModel("issuer-model", nil)
	issuerFlow, err := plugin.NewFlow(plugin.Bundle{Name: "issuer-flow"})
	if err != nil {
		t.Fatalf("NewFlow: %v", err)
	}
	issuerSet := state.NewToolResources("issuer-mcp")
	issuerSet.Register(state.ToolKindFunction, "mcp", &w3Tool{name: "issuer_mcp_tool", answer: "mcp-ok"})
	issuer := state.AgentBinding{
		Model: issuerModel,
		Flow:  issuerFlow,
		Tools: []trpctool.Tool{&w3Tool{name: "issuer_tool", answer: "ok"}},
		Set:   issuerSet,
	}

	inherited := inheritIssuerBinding(state.AgentBinding{Tools: nil}, issuer)
	if inherited.Model != issuerModel || inherited.Flow != issuerFlow {
		t.Fatalf("nil tools issuer inherit model/flow = (%v, %v), want issuer model and flow", inherited.Model, inherited.Flow)
	}
	if inherited.Set != issuerSet {
		t.Fatalf("nil tools issuer inherit set = %#v, want issuerSet", inherited.Set)
	}

	narrowed := inheritIssuerBinding(state.AgentBinding{Tools: []trpctool.Tool{}}, issuer)
	if narrowed.Model != issuerModel || narrowed.Flow != issuerFlow {
		t.Fatalf("empty tools issuer inherit model/flow = (%v, %v), want issuer model and flow", narrowed.Model, narrowed.Flow)
	}
	if narrowed.Set != nil {
		t.Fatalf("empty tools issuer inherit set = %#v, want nil (no issuer Set backfill)", narrowed.Set)
	}
	if face, _ := state.ToolFace(narrowed); len(face) != 0 {
		t.Fatalf("empty tools issuer inherit ToolFace = %v, want zero tools", face)
	}

	customTool := &w3Tool{name: "custom_tool", answer: "ok"}
	custom := inheritIssuerBinding(state.AgentBinding{Tools: []trpctool.Tool{customTool}}, issuer)
	if custom.Set != issuerSet {
		t.Fatalf("non-empty tools issuer inherit set = %#v, want issuerSet", custom.Set)
	}

	bindings, err := state.NewBindings(map[event.AgentID]state.AgentBinding{"issuer": issuer})
	if err != nil {
		t.Fatalf("NewBindings: %v", err)
	}
	loop := NewLoop(bindings, state.NewOccupancy(), "inst-issuer")
	adHocSite := event.Address{AgentID: "adhoc-worker", SessionID: "sess-issuer#sub:call-1"}

	resolvedNil := loop.resolveDelegatedBinding(adHocSite, "issuer", state.AgentBinding{Tools: nil})
	if resolvedNil.Set != issuerSet {
		t.Fatalf("resolveDelegatedBinding nil tools set = %#v, want issuerSet", resolvedNil.Set)
	}
	resolvedEmpty := loop.resolveDelegatedBinding(adHocSite, "issuer", state.AgentBinding{Tools: []trpctool.Tool{}})
	if resolvedEmpty.Set != nil {
		t.Fatalf("resolveDelegatedBinding empty tools set = %#v, want nil", resolvedEmpty.Set)
	}
	if face, _ := state.ToolFace(resolvedEmpty); len(face) != 0 {
		t.Fatalf("resolveDelegatedBinding empty tools ToolFace = %v, want zero tools", face)
	}
}

type recordingDelegateTool struct {
	name      string
	delegator *Delegator
	target    event.Address
}

func (r *recordingDelegateTool) Declaration() *trpctool.Declaration {
	return &trpctool.Declaration{Name: r.name}
}

func (r *recordingDelegateTool) Call(ctx context.Context, _ []byte) (any, error) {
	frame, ok := task.CallFrameFrom(ctx)
	if !ok {
		return nil, task.ErrCallFrameMissing
	}
	detachedCtx := context.WithoutCancel(ctx)
	return r.delegator.Delegate(detachedCtx, Delegation{
		InvocationID:  frame.Identity.InvocationID,
		DecisionID:    frame.Identity.DecisionID,
		CallID:        frame.Identity.CallID,
		Sites:         DelegationSites{Target: r.target, Issuer: frame.Address},
		TriggerSource: event.LineageDelegation,
	})
}

func TestDelegatorPopulatesSpecTool(t *testing.T) {
	ctx := context.Background()
	issuer := event.Address{AgentID: "main", SessionID: "spec-tool-sess"}
	target := event.Address{AgentID: "worker", SessionID: "spec-tool-sess#sub:call-1"}

	t.Run("explicit Delegation.Tool populates task.Spec.Tool", func(t *testing.T) {
		tasks := newDelegationTasksFace()
		tasks.deliverFresh(task.AdmissionReceipt{CallID: "call-1", TaskID: "task-explicit", Accepted: true, Kind: task.AdmissionFresh})
		delegator := NewDelegator(tasks, nil, "inst-spec-tool")
		if _, err := delegator.Delegate(ctx, Delegation{
			InvocationID: "inv-1",
			DecisionID:   "dec-1",
			CallID:       "call-1",
			Tool:         "call_subagent",
			Sites:        DelegationSites{Target: target, Issuer: issuer},
		}); err != nil {
			t.Fatalf("Delegate: %v", err)
		}
		if got := tasks.entries["task-explicit"].Spec.Tool; got != "call_subagent" {
			t.Fatalf("admitted spec.Tool = %q, want call_subagent", got)
		}
		delegator.mu.Lock()
		explicitEntry := delegator.entries["task-explicit"]
		delegator.mu.Unlock()
		if explicitEntry == nil || explicitEntry.record.Tool != "call_subagent" {
			t.Fatalf("delegation record.Tool = %+v, want call_subagent", explicitEntry)
		}
	})

	t.Run("context call tool name populates task.Spec.Tool through Loop tool execution", func(t *testing.T) {
		tasks := newDelegationTasksFace()
		tasks.deliverFresh(task.AdmissionReceipt{CallID: "call-ctx-1", TaskID: "task-ctx", Accepted: true, Kind: task.AdmissionFresh})
		delegator := NewDelegator(tasks, nil, "inst-spec-tool-ctx")

		tool := &recordingDelegateTool{
			name:      "custom_delegate_tool",
			delegator: delegator,
			target:    target,
		}
		serving := &scriptedReflowModel{}
		serving.enqueue(func(*model.Request) (<-chan *model.Response, error) {
			return streamReply(model.Message{
				Role:      model.RoleAssistant,
				ToolCalls: []model.ToolCall{closingRoundCall("call-ctx-1", "custom_delegate_tool")},
			})
		})
		bindings := testBindings(t, map[event.AgentID]state.AgentBinding{
			"main": {Model: serving, Tools: []trpctool.Tool{tool}, PromptSource: state.PromptSource{Version: "v1"}},
		})
		loop := NewLoop(bindings, state.NewOccupancy(), "inst-spec-tool-ctx")
		chain := newInvariantLoopHistory()
		loop.SetChain(chain)
		loop.SetFactCommitter(factCommitterOf(chain.commit))

		inv := Invocation{InvocationID: "inv-ctx-1", Address: issuer, Instance: loop.instance}
		_, outcome, _, err := loop.decideOn(ctx, inv, nil, []model.Message{{Role: model.RoleUser, Content: "delegate"}}, decisionRound{}, nil)
		if err != nil || outcome.Kind != model.KindCompleted {
			t.Fatalf("decideOn = (%v, %v), want completed", outcome.Kind, err)
		}
		if got := tasks.entries["task-ctx"].Spec.Tool; got != "custom_delegate_tool" {
			t.Fatalf("admitted spec.Tool = %q, want custom_delegate_tool", got)
		}
		delegator.mu.Lock()
		ctxEntry := delegator.entries["task-ctx"]
		delegator.mu.Unlock()
		if ctxEntry == nil || ctxEntry.record.Tool != "custom_delegate_tool" {
			t.Fatalf("delegation record.Tool = %+v, want custom_delegate_tool", ctxEntry)
		}
	})
}
