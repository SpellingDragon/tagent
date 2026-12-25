// The resident consumption loop of one (agent, session) address: pull the
// events that arrived → dispatch them by what they are → call the model once
// when they drive → return to the pull. The loop never waits for a dispatched
// tool to settle: each settled result arrives as the event it is and drives the
// next decision of the segment it belongs to.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// segment is one in-flight consumption segment of an address: the range
// identity the segment mints, the transcript it accumulated past the chain
// history it opened on, the decisions it ran, and the unconsumed task reflows
// awaiting post-commit consumption. A segment opens on driving events or pending
// task reflows, continues immediately on tool-call admission receipts and any
// input arriving while it flies, and closes when the model answers without a
// tool call — the agent_output fact closes the boundary replay folds by.
type segment struct {
	inv         Invocation
	policy      FinalRoundPolicy
	transcript  []model.Message
	decisions   []Decision
	consumed    []event.EventID
	reflowTasks []event.TaskID
	reflowSeen  map[event.TaskID]bool
	reflowKeys  map[event.EventID]bool
	started     time.Time
	rounds      int
	dirty       bool
	// trigger is the trigger-source stamp of the material the segment opened
	// on: the lineage its closing answer leaves under.
	trigger string
}

// attachReflow records taskID on the segment once so closeSegment consumes it
// only after a KindCompleted close whose commitOutput succeeded.
func (s *segment) attachReflow(taskID event.TaskID) bool {
	if s == nil || taskID == "" {
		return false
	}
	if s.reflowSeen == nil {
		s.reflowSeen = map[event.TaskID]bool{}
	}
	if s.reflowSeen[taskID] {
		return false
	}
	s.reflowSeen[taskID] = true
	s.reflowTasks = append(s.reflowTasks, taskID)
	s.markReflowKey(event.EventID("task-reflow-" + string(taskID)))
	return true
}

func (s *segment) markReflowKey(key event.EventID) {
	if s == nil || key == "" {
		return
	}
	if s.reflowKeys == nil {
		s.reflowKeys = map[event.EventID]bool{}
	}
	s.reflowKeys[key] = true
}

func (s *segment) nonReflowConsumed() []event.EventID {
	if s == nil || len(s.consumed) == 0 {
		return nil
	}
	if len(s.reflowKeys) == 0 {
		return append([]event.EventID(nil), s.consumed...)
	}
	out := make([]event.EventID, 0, len(s.consumed))
	for _, key := range s.consumed {
		if s.reflowKeys[key] {
			continue
		}
		out = append(out, key)
	}
	return out
}

// Consumer is the resident consumption loop of one address. It is the only
// driver of the model decisions of its address: every entry commits its facts
// and wakes the loop, the loop pulls what arrived, and the answer a waiting
// entry reads is the closed segment that consumed its input.
//
// The redline list (3 rules):
// MUST return to the pull after each model call, never exit beside a dispatched call.
// MUST NOT wait for every dispatched call: the first arrived result drives the next decision.
// MUST answer a waiting entry only from the segment that consumed its input, never from a neighbour's.
type Consumer struct {
	addr    event.Address
	loop    *Loop
	deliver SegmentDelivery
	// turnContext decorates the context of each decision with the lineage the
	// segment opened on; nil leaves the decision context as it is.
	turnContext func(ctx context.Context, trigger string) context.Context
	// bound is the binding this address decides on when its material names one
	// explicitly — the binding of a delegated execution site, which is the
	// assembled sub-agent's own rather than one a published generation holds for
	// a declared agent. A nil bound leaves every decision on the generation the
	// borrowing face serves at its start.
	bound  *state.AgentBinding
	wake   chan struct{}
	done   chan struct{}
	cancel context.CancelFunc

	mu             sync.Mutex
	chain          []event.Event
	anchor         event.EventID
	scanPos        int
	priorDriving   []event.EventID
	consumedInputs map[event.EventID]bool
	closedKeys     map[event.EventID]bool
	lastOutputPos  int
	read           map[event.EventID]bool
	// taken names the driving facts a segment of this process pulled, so a name
	// that arrives for one of them knows its material was already driven here.
	taken map[event.EventID]bool
	// named names the driving facts the next pull must take whatever the closed
	// segments of the chain present them as: the notification an entry still
	// owes is named by the face that fires the attempt, never guessed from a
	// position.
	named  map[event.EventID]bool
	flying *segment
	// busy reports that this loop stands inside a consumption pass: a pull is
	// being read, or a segment is being opened. A close that reads the loop as
	// resting reads a writer stopped, and a loop that stands between a pull and
	// the segment it opens still writes — the pull marks its facts read and the
	// segment commits the answer — so the window between them is a writer at
	// work, never a loop at rest.
	busy bool
	// pendingPass counts the consumption passes this loop queued but has not
	// entered yet: a wake the channel accepted and the boot pass a mount owes.
	// A loop that took its wake off the channel and has not entered the pass it
	// asked for is still a writer at work, so the count is what covers the
	// window between the wake and the pass, never the channel length alone. The
	// count lives in this process only: no restart reads it.
	pendingPass int
	// segCount counts the segments this consumer opened, so each minted
	// invocation identity names the segment it belongs to. The first pull of a
	// chain continues the count that chain already committed facts under, so a
	// restarted loop mints no identity the chain carries.
	segCount int
	// answers indexes the closed answers by the key of every input the closing
	// segment consumed, so an entry that starts waiting after its segment closed
	// reads that answer by key instead of scanning a window of recent segments.
	// order names the retained answers by the age they closed at, so the window
	// evicts the oldest answer whole.
	answers map[event.EventID]*closedAnswer
	order   []*closedAnswer
	// set is the consumption set this instance was mounted by: the instance is
	// forgotten from that set and from the loop's registry when its loop ends.
	set    *Consumers
	notify chan struct{}
	// quiet marks a consumer mounted for a delegated batch: the first read is
	// suppressed, because the batch is committed after the mount and woken on
	// once it is whole, so a read that ran in between could take one fact of it
	// and drive half a round. Every later input of the address reaches the loop
	// through the wake its producer sends after the commit.
	quiet bool
}

// answerWindow bounds how many closed answers stay readable by their input
// keys: an input is consumed by the segment that pulled it, and a late reader
// finds that answer unless answerWindow further segments closed on the same
// address first. The count is of answers rather than of inputs, so a segment
// that consumed a batch evicts one entry and not one per input.
const answerWindow = 256

// answerTTL bounds how long one closed answer stays readable by its input keys:
// an entry that was admitted long before it waits reads the answer of a segment
// that closed inside this window, and a wait that starts past it is answered by
// the segment that consumes the input next rather than by a stale answer.
const answerTTL = 5 * time.Minute

// closedAnswer is one closed segment's answer as the entries waiting on its
// inputs read it, beside the moment it closed.
type closedAnswer struct {
	answer SegmentAnswer
	at     time.Time
}

// newConsumer assembles the consumption loop of one address over the loop that
// drives its decisions.
func newConsumer(addr event.Address, loop *Loop, deliver SegmentDelivery) *Consumer {
	return &Consumer{
		addr:           addr,
		loop:           loop,
		deliver:        deliver,
		wake:           make(chan struct{}, 1),
		done:           make(chan struct{}),
		consumedInputs: map[event.EventID]bool{},
		closedKeys:     map[event.EventID]bool{},
		lastOutputPos:  -1,
		read:           map[event.EventID]bool{},
		taken:          map[event.EventID]bool{},
		named:          map[event.EventID]bool{},
		answers:        map[event.EventID]*closedAnswer{},
		notify:         make(chan struct{}),
	}
}

// run is the resident loop: wait for a wake, consume everything that arrived,
// wait again. A cancelled context ends the loop, and the segment it still flies
// is closed by this loop before it returns (see abandonSegment), so a set that
// joins on this loop's done channel reads a segment that really ended.
//
// A set marked stopped ends this loop on its own, and only at rest: the mark
// cancels nothing, so the obligations the loop already holds are finished for
// real inside the budget of the close that marked the set, and a wake that
// already arrived outranks the mark because the pass it asks for is owed.
//
// - The turn of work one pass drives is registered as one writer of the run's writer ledger (see consume), so a close reads a loop that still consumes as a writer that has not stopped.
// - An abnormal exit settles the flying segment before done closes, so the address rests honestly beside ended work.
// - A fresh mount reads the chain once before it waits; a quiet mount or a chain that holds no fact gives the queued boot pass back.
func (c *Consumer) run(ctx context.Context) {
	defer close(c.done)
	defer c.abandonIfFlying()
	defer c.loop.forgetInstance(c)
	if !c.set.halted() && !c.quiet && c.chainHeldAtMount() {
		c.consume(ctx)
		if ctx.Err() != nil {
			c.abandonSegment()
			c.drainWake()
			return
		}
	} else {
		c.takePass()
	}
	for {
		select {
		case <-c.wake:
		default:
			select {
			case <-ctx.Done():
				c.abandonSegment()
				c.drainWake()
				return
			case <-c.set.haltSignal():
				if c.Resting() {
					return
				}
				select {
				case <-ctx.Done():
					c.abandonSegment()
					c.drainWake()
					return
				case <-c.wake:
				}
			case <-c.wake:
			}
		}
		c.consume(ctx)
		if ctx.Err() != nil {
			c.abandonSegment()
			c.drainWake()
			return
		}
		if c.set.halted() && c.Resting() {
			return
		}
	}
}

// chainHeldAtMount reports whether the chain of this address held any fact when
// the instance started: a chain beside no fact holds nothing a first read could
// consume, and the fact a producer commits beside the mount is woken on after
// its commit.
func (c *Consumer) chainHeldAtMount() bool {
	facts, err := c.syncChain()
	if err != nil {
		consumerWarn("tagent: consumer mount chain sync failed agent=%s session=%s err=%v", c.addr.AgentID, c.addr.SessionID, err)
		return false
	}
	if len(facts) > 0 {
		return true
	}
	if ledger := c.loop.taskLedgerOf(); ledger != nil && len(ledger.PendingReflow(c.addr)) > 0 {
		return true
	}
	return false
}

// drainWake drops the wakes still buffered on a loop that is ending: the
// material they ask for stays owed on the chain for the restart, and a dead loop
// must read resting instead of naming a pass it will never run. The queued
// passes leave the book with the wakes: no read will enter one of them, and a
// count kept past the loop would leave the address reading not resting forever.
func (c *Consumer) drainWake() {
	for {
		select {
		case <-c.wake:
		default:
			c.mu.Lock()
			c.pendingPass = 0
			c.mu.Unlock()
			return
		}
	}
}

// Wake signals the loop that events may have arrived: the signal merges, so a
// wake that lands while the loop consumes keeps it turning once more.
//
// - Only a wake the channel really accepted queues a pass: a merged wake asks for the pass an earlier token already owes, so it repeats no count.
// - The pass is queued before the token lands, so the loop that takes the token and has not entered the pass yet is never read as resting.
func (c *Consumer) Wake() {
	c.queuePass()
	select {
	case c.wake <- struct{}{}:
	default:
		c.takePass()
	}
}

// queuePass records one consumption pass this loop queued and will enter.
func (c *Consumer) queuePass() {
	c.mu.Lock()
	c.pendingPass++
	c.mu.Unlock()
}

// takePass records that a queued pass was entered, or given back beside a mount
// whose read is skipped. A pass that no wake or mount queued takes nothing: the
// explicit drive runs its segment on the caller's goroutine and owes no pass of
// the loop. The count never goes negative, so a pass queued later still covers
// the wake it belongs to.
func (c *Consumer) takePass() {
	c.mu.Lock()
	if c.pendingPass > 0 {
		c.pendingPass--
	}
	c.mu.Unlock()
}

// Drive names the facts that must drive the next pull of this address, whatever
// the closed segments of the chain present them as: the notification an entry
// still owes stands where the attempt that died left it, behind the answer that
// attempt closed on, and no position of the chain can tell it from material that
// closed segment already carried. The face that fires the attempt answers the
// judgment on itself and names the fact here.
//
// - A fact a segment of this process already pulled is never named: the material is driven here already, and a second segment over it would answer one notification twice.
// - The pull consumes the name it takes, so one name drives one segment and a segment that closed beside a failure leaves the next attempt free to name the fact again.
// - A name says the fact drives and never what it carries: the material of a fact behind the last closed answer stays the pull's judgment, so a fact the closed prefix already presents is never read as two.
func (c *Consumer) Drive(keys ...event.EventID) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, key := range keys {
		if key == "" || c.taken[key] {
			continue
		}
		c.named[key] = true
	}
}

// consume drives the address until no arrived event or unattempted task reflow
// drives it further: a closed segment hands the address to the next pull, and a
// failed segment stops this pass from re-driving the same unconsumed reflows in
// a tight loop.
func (c *Consumer) consume(ctx context.Context) {
	c.takePass()
	c.setBusy(true)
	defer c.setBusy(false)
	var confirm func()
	defer func() {
		if confirm != nil {
			confirm()
		}
	}()
	attemptedReflow := map[event.TaskID]bool{}
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		if c.flyingSegment() == nil {
			staged := c.loop.stageReflowEvents(ctx, Invocation{
				Address:  c.addr,
				Instance: c.loop.instance,
			}, attemptedReflow)
			pull, err := c.pullDriving()
			if err != nil {
				consumerWarn("tagent: consumer chain pull failed agent=%s session=%s err=%v", c.addr.AgentID, c.addr.SessionID, err)
				return
			}
			var closedReflow []event.TaskID
			var pendingReflow []stagedReflow
			for _, item := range staged {
				if pull.inClosedHistory(item.event) {
					closedReflow = append(closedReflow, item.taskID)
					continue
				}
				pendingReflow = append(pendingReflow, item)
			}
			if len(closedReflow) > 0 {
				failedClosed, consumeErr := c.loop.consumeReflowTasks(ctx, c.addr, closedReflow)
				if consumeErr != nil {
					for _, taskID := range failedClosed {
						attemptedReflow[taskID] = true
					}
				}
			}
			if !pull.drove() {
				if len(pendingReflow) == 0 {
					return
				}
				driving := make([]event.Event, 0, len(pendingReflow))
				material := make([]event.Event, 0, len(pendingReflow))
				for _, item := range pendingReflow {
					driving = append(driving, item.event)
					material = append(material, item.event)
				}
				if confirm == nil {
					confirm = c.loop.beginWriter(passWriterName(driving, c.addr))
				}
				seg := c.openSegment(ctx, driving, material)
				for _, item := range pendingReflow {
					seg.attachReflow(item.taskID)
					seg.markReflowKey(item.key)
					c.markRead(item.key)
				}
			} else {
				driving := pull.driving
				material := pull.material
				pulledKeys := eventKeySet(driving)
				for _, item := range pendingReflow {
					if pulledKeys[item.key] {
						continue
					}
					driving = append(driving, item.event)
					material = append(material, item.event)
					if item.key != "" {
						pulledKeys[item.key] = true
					}
				}
				if confirm == nil {
					confirm = c.loop.beginWriter(passWriterName(driving, c.addr))
				}
				seg := c.openSegment(ctx, driving, material)
				for _, item := range pendingReflow {
					seg.attachReflow(item.taskID)
					seg.markReflowKey(item.key)
					c.markRead(item.key)
				}
			}
		}
		advanced, failedReflow := c.driveSegment(ctx, c.flyingSegment())
		if len(failedReflow) > 0 {
			for _, taskID := range failedReflow {
				attemptedReflow[taskID] = true
			}
		}
		if !advanced {
			return
		}
	}
}

// markRead records key in the consumer's read set when non-empty.
func (c *Consumer) markRead(key event.EventID) {
	if key == "" {
		return
	}
	c.mu.Lock()
	c.read[key] = true
	c.mu.Unlock()
}

// eventKeySet returns the set of non-empty event keys in events.
func eventKeySet(events []event.Event) map[event.EventID]bool {
	out := make(map[event.EventID]bool, len(events))
	for _, evt := range events {
		if evt.Key != "" {
			out[evt.Key] = true
		}
	}
	return out
}

// passWriterName names the production one consumption pass runs: the drive of
// the entry invocation its driving material names — the whole wait of that
// invocation is the pass that consumes its input — or the consumption of the
// address alone beside material no invocation claims. The name is what a close
// reports the loop under when it has not confirmed its stop.
func passWriterName(driving []event.Event, addr event.Address) string {
	for _, evt := range driving {
		if evt.InvocationID != "" {
			return "drive:" + string(evt.InvocationID)
		}
	}
	return "consumer:" + string(addr.AgentID) + "/" + string(addr.SessionID)
}

// Resting reports whether this loop stands between segments: no segment flies, no
// consumption pass is running, no pass is owed, and no wake waits to open one.
// The loop is the writer of its own address, so a loop that rests writes nothing
// more at that site, and a close that reads it resting reads a writer stopped
// rather than one merely paused. A pass between its pull and the segment it
// opens is in that window, so the pass itself is what rests the loop, never the
// arrival of a segment to fly — and a wake the loop already took off its channel
// is still the pass it owes, never a loop between passes.
// - The first clause is the whole judgment of a dead loop: a loop whose run ended
// leaves the segment it flew closed (see abandonSegment), so an ended loop beside a
// segment still flying answers not resting here instead of reading its shutdown as
// rest.
func (c *Consumer) Resting() bool {
	if c == nil {
		return true
	}
	c.mu.Lock()
	busy, flying, pending := c.busy, c.flying, c.pendingPass
	c.mu.Unlock()
	if busy || flying != nil || pending > 0 {
		return false
	}
	return len(c.wake) == 0
}

// setBusy records whether this loop stands inside a consumption pass, so a read
// of Resting beside it answers a writer at work rather than a loop between
// segments.
func (c *Consumer) setBusy(busy bool) {
	c.mu.Lock()
	c.busy = busy
	c.mu.Unlock()
}

// flyingSegment reports the segment this address flies, or none.
func (c *Consumer) flyingSegment() *segment {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.flying
}

// pulledEvents splits one pull of the session chain into the facts that drive
// the loop and the material those facts carry: an input an entry committed and
// a notification an unattended follow-up lands are driving facts wherever they
// stand, while the material they carry belongs to the segment only while the
// request prefix presents none of it — a fact the prefix carries is already
// read by every request of this range, so presenting it again would read one
// fact as two, and a fact the prefix leaves out (behind the ended boundary of
// its chain, or replaced there by a summary, a ticket or a fold product) carries
// wherever it stands: the segment that pulled before it landed commits its
// answer after, so a boundary read off the chain alone would leave the body of
// that input behind an answer no request ever read.
// A loop beside no presentation face assembles no prefix and keeps the chain's
// own boundary: the material of a pull is what stands past the last
// agent_output the chain holds.
// The cursor is the identity of the last fact the chain held at the read, so a
// fold rewrite that hides it re-reads the chain head — the read set keeps each
// fact once by its own identity. A fact the face that fires an owed attempt
// named drives wherever it stands, and the read of the whole chain starts from
// the head while a name waits, because the fact it names stands behind the
// cursor the previous pull left.
type pulledEvents struct {
	// driving lists every driving fact the pull took, carrying or not.
	driving []event.Event
	// material lists the driving facts whose body the segment carries: the ones
	// the request prefix presents nowhere.
	material []event.Event
	// chain is the session chain the pull read, as the chain face answered it:
	// the very facts a judgment of this boundary is read from, so the drive reads
	// the chain once per pull instead of a second time for its round.
	chain          []event.Event
	closedKeys     map[event.EventID]bool
	consumedInputs map[event.EventID]bool
}

func (p pulledEvents) drove() bool { return len(p.driving) > 0 }

func (p pulledEvents) inClosedHistory(evt event.Event) bool {
	if evt.Key == "" || !p.closedKeys[evt.Key] {
		return false
	}
	if startsRange(evt) {
		return p.consumedInputs[evt.Key]
	}
	return true
}

func (c *Consumer) syncChain() ([]event.Event, error) {
	for {
		c.mu.Lock()
		offset, anchor := len(c.chain), c.anchor
		c.mu.Unlock()

		delta, reset, err := c.loop.sessionFactsSince(c.addr, offset, anchor)
		if err != nil {
			return nil, err
		}

		c.mu.Lock()
		if !reset && (len(c.chain) != offset || c.anchor != anchor) {
			c.mu.Unlock()
			continue
		}
		c.foldDeltaLocked(delta, reset)
		out := slices.Clone(c.chain)
		c.mu.Unlock()
		return out, nil
	}
}

func (c *Consumer) foldDeltaLocked(delta []event.Event, reset bool) {
	if reset {
		c.chain = nil
		c.anchor = ""
		c.scanPos = 0
		c.priorDriving = nil
		c.consumedInputs = map[event.EventID]bool{}
		c.closedKeys = map[event.EventID]bool{}
		c.lastOutputPos = -1
	}
	if len(delta) == 0 {
		return
	}
	prefix := string(c.addr.SessionID) + "#c"
	for _, evt := range delta {
		idx := len(c.chain)
		c.chain = append(c.chain, evt)
		if count, held := mintedRoundOf(prefix, evt.InvocationID); held && count > c.segCount {
			c.segCount = count
		}
		if evt.Key != "" && startsRange(evt) {
			c.priorDriving = append(c.priorDriving, evt.Key)
		}
		if evt.Type == event.TypeAgentOutput {
			for k := c.lastOutputPos + 1; k <= idx; k++ {
				if key := c.chain[k].Key; key != "" {
					c.closedKeys[key] = true
				}
			}
			c.lastOutputPos = idx
			if inputs, held := outputInputsOf(evt); held {
				for _, id := range inputs {
					c.consumedInputs[id] = true
					c.read[id] = true
				}
			} else {
				for _, id := range c.priorDriving {
					c.consumedInputs[id] = true
					c.read[id] = true
				}
			}
		}
	}
	c.anchor = c.chain[len(c.chain)-1].Key
}

func (c *Consumer) pullDriving() (pulledEvents, error) {
	for {
		c.mu.Lock()
		offset, anchor := len(c.chain), c.anchor
		c.mu.Unlock()

		delta, reset, err := c.loop.sessionFactsSince(c.addr, offset, anchor)
		if err != nil {
			return pulledEvents{}, err
		}

		c.mu.Lock()
		if !reset && (len(c.chain) != offset || c.anchor != anchor) {
			c.mu.Unlock()
			continue
		}
		c.foldDeltaLocked(delta, reset)
		if len(c.chain) == 0 {
			c.mu.Unlock()
			return pulledEvents{}, nil
		}
		from := c.scanPos
		if len(c.named) > 0 {
			from = 0
		}
		pull := pulledEvents{
			chain:          slices.Clone(c.chain),
			closedKeys:     maps.Clone(c.closedKeys),
			consumedInputs: maps.Clone(c.consumedInputs),
		}
		for at := from; at < len(c.chain); at++ {
			evt := c.chain[at]
			if evt.Key == "" {
				continue
			}
			named := c.named[evt.Key]
			if !startsRange(evt) && !(named && relatedToAddress(evt, c.addr)) {
				continue
			}
			if c.read[evt.Key] && !named {
				continue
			}
			delete(c.named, evt.Key)
			c.read[evt.Key] = true
			c.taken[evt.Key] = true
			pull.driving = append(pull.driving, evt)
			inClosed := c.closedKeys[evt.Key] && (!startsRange(evt) || c.consumedInputs[evt.Key])
			if !inClosed {
				pull.material = append(pull.material, evt)
			}
		}
		c.scanPos = len(c.chain)
		c.mu.Unlock()
		return pull, nil
	}
}

// relatedToAddress reports whether one committed fact belongs to the address it
// stands on: the ownership block names that address as the owner, the source or
// the target. A fact a wake names is read as driving only while it is related
// this way, so a name can never make a neighbour's fact drive this address.
func relatedToAddress(evt event.Event, addr event.Address) bool {
	return evt.Owner == addr || evt.Source == addr || evt.Target == addr
}

// lastAnswerIndex reports the position of the last agent_output fact one session
// chain holds: the boundary "the round the chain last answered" is read from, and
// the one place that boundary is computed, so a pull, a boot and the rest
// criterion of a run all measure it the same way.
func lastAnswerIndex(facts []event.Event) int {
	last := -1
	for at, evt := range facts {
		if evt.Type == event.TypeAgentOutput {
			last = at
		}
	}
	return last
}

// mintedRoundOf reports the round number one invocation identity names in the
// minted spelling of a session, and whether it names that session's range at
// all. An identity outside the spelling — a delegated site's own, or a range a
// producer named — carries no round of this session's counter.
func mintedRoundOf(prefix string, id event.InvocationID) (int, bool) {
	text := string(id)
	if !strings.HasPrefix(text, prefix) {
		return 0, false
	}
	count, err := strconv.Atoi(text[len(prefix):])
	if err != nil || count <= 0 {
		return 0, false
	}
	return count, true
}

// openSegment mints the range identity of one segment over the driving facts
// it opens on and the material those facts carry, and observes each driving fact
// once. The address now flies this segment until it closes.
func (c *Consumer) openSegment(ctx context.Context, driving, material []event.Event) *segment {
	return c.openSegmentFor(ctx, "", driving, material)
}

// openSegmentFor opens one segment under the invocation identity the caller
// names, or one this consumer mints beside an empty name. The driving facts are
// marked read beside the open so a chain carrying them does not pull them twice.
func (c *Consumer) openSegmentFor(ctx context.Context, invocationID event.InvocationID, driving, material []event.Event) *segment {
	c.mu.Lock()
	c.segCount++
	count := c.segCount
	c.mu.Unlock()
	id := invocationID
	if id == "" {
		id = event.InvocationID(fmt.Sprintf("%s#c%d", c.addr.SessionID, count))
	}
	inv := Invocation{
		InvocationID: id,
		Address:      c.addr,
		Instance:     c.loop.instance,
		Ready:        material,
	}
	c.loop.intakeFor(id).setAddress(c.addr)
	seg := &segment{
		inv:     inv,
		policy:  c.loop.finalRoundFor(c.addr.AgentID),
		started: time.Now(),
		dirty:   true,
		trigger: drivingTrigger(driving),
	}
	if ready, err := aggregateReady(material); err != nil {
		consumerWarn("tagent: the opening events of %s did not aggregate: %v", id, err)
	} else {
		seg.transcript = append(seg.transcript, ready...)
	}
	c.mu.Lock()
	for _, evt := range driving {
		if evt.Key != "" {
			c.read[evt.Key] = true
		}
	}
	c.mu.Unlock()
	for _, evt := range driving {
		if evt.Key != "" {
			seg.consumed = append(seg.consumed, evt.Key)
		}
		c.loop.observeFact(ctx, inv, evt)
	}
	c.mu.Lock()
	c.flying = seg
	c.mu.Unlock()
	consumerDebug("tagent: consumer segment open agent=%s session=%s invocation=%s ready=%d",
		c.addr.AgentID, c.addr.SessionID, id, len(driving))
	return seg
}

// drivingTrigger reports the trigger-source stamp of one batch of driving
// facts: the stamp of the first fact that carries one, so the answer a segment
// closes on leaves under the lineage of the entry that opened it. A batch beside
// no stamp at all answers the empty lineage, which the host reads as its own
// default.
func drivingTrigger(events []event.Event) string {
	for _, evt := range events {
		if stamp := evt.Meta[event.MetaKeyTriggerSource]; stamp != "" {
			return stamp
		}
	}
	return ""
}

// segmentDelegationAncestors extracts the ordered delegation ancestor chain
// recorded on the driving inputs of seg, reusing seg.inv.Ready and chain before
// falling back to point lookups through loop.
func segmentDelegationAncestors(seg *segment, loop *Loop, chain []event.Event) []string {
	if seg == nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	appendMeta := func(evt event.Event) {
		raw := strings.TrimSpace(evt.Meta[delegatedAncestorsMeta])
		if raw == "" {
			return
		}
		var decoded []string
		if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
			return
		}
		for _, item := range decoded {
			id := strings.TrimSpace(item)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, id)
		}
	}
	readySeen := make(map[event.EventID]bool, len(seg.inv.Ready))
	for _, evt := range seg.inv.Ready {
		if evt.Key != "" {
			readySeen[evt.Key] = true
		}
		appendMeta(evt)
	}
	if len(seg.consumed) > 0 {
		var missing []event.EventID
		for _, key := range seg.consumed {
			if key == "" || readySeen[key] {
				continue
			}
			missing = append(missing, key)
		}
		if len(missing) > 0 {
			if len(chain) > 0 {
				consumed := make(map[event.EventID]bool, len(missing))
				for _, key := range missing {
					consumed[key] = true
				}
				for _, evt := range chain {
					if consumed[evt.Key] {
						appendMeta(evt)
					}
				}
			} else if loop != nil {
				for _, evt := range loop.lookupFactsByID(seg.inv.Address, missing) {
					appendMeta(evt)
				}
			}
		}
	}
	return out
}

// mergeUniqueStrings combines string lists in order while dropping blanks and duplicates.
func mergeUniqueStrings(lists ...[]string) []string {
	var out []string
	seen := map[string]bool{}
	for _, list := range lists {
		for _, raw := range list {
			id := strings.TrimSpace(raw)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// driveSegment advances the flying segment by one model decision: staged task
// reflows and newly committed inputs join the transcript, tool-call admission
// receipts continue immediately into the next decision, and a terminal non-tool
// answer closes the segment. When closeSegment does not complete successfully,
// the segment's attached reflow tasks are returned so the caller stops retrying
// them within the same consumption pass.
func (c *Consumer) driveSegment(ctx context.Context, seg *segment) (bool, []event.TaskID) {
	staged := c.loop.stageReflowEvents(ctx, seg.inv, seg.reflowSeen)
	pull, err := c.pullDriving()
	if err != nil {
		failedReflow, _ := c.closeSegment(ctx, seg, Decision{}, model.Outcome{Kind: model.KindFailed}, decisionRound{}, fmt.Errorf("tagent: session chain pull failed: %w", err))
		return true, failedReflow
	}
	c.applyPull(ctx, seg, pull)
	pulledKeys := eventKeySet(pull.driving)
	var closedReflow []event.TaskID
	for _, item := range staged {
		if pull.inClosedHistory(item.event) {
			closedReflow = append(closedReflow, item.taskID)
			continue
		}
		if !seg.attachReflow(item.taskID) {
			continue
		}
		seg.markReflowKey(item.key)
		c.markRead(item.key)
		if !pulledKeys[item.key] {
			seg.transcript = append(seg.transcript, item.event.Message)
			if item.key != "" {
				seg.consumed = append(seg.consumed, item.key)
			}
			seg.dirty = true
		}
	}
	var failedClosed []event.TaskID
	if len(closedReflow) > 0 {
		failedClosed, _ = c.loop.consumeReflowTasks(ctx, c.addr, closedReflow)
	}
	if !seg.dirty {
		return false, failedClosed
	}
	round := closingRound(seg.policy, seg.rounds, time.Since(seg.started))
	transcript := append([]model.Message(nil), seg.transcript...)
	if ancestors := segmentDelegationAncestors(seg, c.loop, pull.chain); len(ancestors) > 0 {
		ctx = task.WithDelegationChain(ctx, mergeUniqueStrings(task.DelegationChainFromContext(ctx), ancestors)...)
	}
	if c.turnContext != nil {
		ctx = c.turnContext(ctx, seg.trigger)
	}
	decision, outcome, receipts, err := c.loop.decideOn(ctx, seg.inv, seg.consumed, transcript, round, c.binding())
	if err != nil {
		failedReflow, _ := c.closeSegment(ctx, seg, decision, outcome, round, err)
		return true, append(failedClosed, failedReflow...)
	}
	seg.dirty = false
	seg.decisions = append(seg.decisions, decision)
	if outcome.Kind == model.KindCompleted && outcome.Body != nil && outcome.Body.IsToolCallResponse() {
		seg.transcript = append(seg.transcript, assistantOf(outcome))
		seg.transcript = append(seg.transcript, receipts...)
		seg.rounds++
		if round.final {
			failedReflow, ok := c.closeSegment(ctx, seg, decision, outcome, round, nil)
			if !ok {
				return true, append(failedClosed, failedReflow...)
			}
			return true, failedClosed
		}
		seg.dirty = true
		return true, failedClosed
	}
	failedReflow, ok := c.closeSegment(ctx, seg, decision, outcome, round, nil)
	if !ok {
		return true, append(failedClosed, failedReflow...)
	}
	return true, failedClosed
}

// applyPull lands one pull on a segment: every driving fact is observed and
// counted as consumed, and the material the segment must read joins its
// transcript. The pull's own report is what says whether anything drove.
func (c *Consumer) applyPull(ctx context.Context, seg *segment, pull pulledEvents) {
	if pull.drove() {
		seg.dirty = true
	}
	for _, evt := range pull.driving {
		c.loop.observeFact(ctx, seg.inv, evt)
		if evt.Key != "" {
			seg.consumed = append(seg.consumed, evt.Key)
		}
	}
	if len(pull.material) == 0 {
		return
	}
	if msgs, err := aggregateReady(pull.material); err != nil {
		consumerWarn("tagent: the fresh input of %s did not aggregate: %v", seg.inv.InvocationID, err)
	} else {
		seg.transcript = append(seg.transcript, msgs...)
	}
}

// closeSegment commits the closing agent_output fact, consumes attached task
// reflows only after a KindCompleted close whose commitOutput succeeded,
// delivers the SegmentAnswer, and returns whether task reflows were eligible
// for consumption.
func (c *Consumer) closeSegment(ctx context.Context, seg *segment, decision Decision, outcome model.Outcome, round decisionRound, cause error) ([]event.TaskID, bool) {
	turn := Turn{
		InvocationID:  seg.inv.InvocationID,
		DecisionCount: len(seg.decisions),
		Terminal:      outcome.Kind,
	}
	if round.final {
		turn.FinalRound = round.reason
	}
	if outcome.Kind == model.KindFailed {
		if err := outcome.Cause(); err != nil {
			turn.Failure = strings.TrimSpace(err.Error())
		}
	}
	commitInputs := seg.consumed
	shouldCommitOutput := cause == nil
	if len(seg.reflowTasks) > 0 && outcome.Kind != model.KindCompleted {
		commitInputs = seg.nonReflowConsumed()
		if shouldCommitOutput {
			shouldCommitOutput = len(commitInputs) > 0
		}
	}
	var outputErr error
	if shouldCommitOutput {
		if err := c.loop.commitOutput(ctx, seg.inv, decision, outcome, commitInputs); err != nil {
			outputErr = err
			cause = fmt.Errorf("tagent: the output fact of the segment did not commit: %w", err)
		}
	}
	var failedReflow []event.TaskID
	consumedOK := cause == nil && outputErr == nil && outcome.Kind == model.KindCompleted
	if consumedOK {
		var consumeErr error
		failedReflow, consumeErr = c.loop.consumeReflowTasks(ctx, c.addr, seg.reflowTasks)
		if consumeErr != nil {
			consumedOK = false
			cause = fmt.Errorf("tagent: task reflow consume failed: %w", consumeErr)
		}
	} else if len(seg.reflowTasks) > 0 {
		failedReflow = append([]event.TaskID(nil), seg.reflowTasks...)
	}
	if cause != nil {
		turn.Terminal = model.KindFailed
		turn.Failure = strings.TrimSpace(cause.Error())
	}
	answerConsumed := seg.consumed
	if len(seg.reflowTasks) > 0 && outcome.Kind != model.KindCompleted {
		answerConsumed = commitInputs
	}
	answer := SegmentAnswer{
		Turn:     turn,
		Err:      cause,
		Trigger:  seg.trigger,
		Consumed: append([]event.EventID(nil), answerConsumed...),
		Body:     assistantOf(outcome).Content,
	}
	c.settleSegment(ctx, seg, answer, true)
	consumerDebug("tagent: consumer segment close invocation=%s decisions=%d terminal=%s consumed=%d",
		seg.inv.InvocationID, turn.DecisionCount, turn.Terminal, len(answerConsumed))
	return failedReflow, consumedOK
}

// abandonIfFlying settles the segment an abnormal exit left flying — a panic
// or a Goexit inside a model or plugin call — so Resting answers true beside
// ended work. The normal paths settle their own segments; this guard only
// answers the exits that skip them.
func (c *Consumer) abandonIfFlying() {
	if c.flyingSegment() != nil {
		c.abandonSegment()
	}
	c.drainWake()
}

// abandonSegment closes the segment this loop still flies when the loop itself is
// cancelled: no output fact commits, no task reflow is consumed, and waiting
// callers observe ErrSegmentCancelled.
func (c *Consumer) abandonSegment() {
	seg := c.flyingSegment()
	if seg == nil {
		return
	}
	answer := SegmentAnswer{
		Turn: Turn{
			InvocationID:  seg.inv.InvocationID,
			DecisionCount: len(seg.decisions),
			Terminal:      model.KindCancelled,
			Failure:       ErrSegmentCancelled.Error(),
		},
		Err:      ErrSegmentCancelled,
		Trigger:  seg.trigger,
		Consumed: append([]event.EventID(nil), seg.consumed...),
	}
	c.settleSegment(context.Background(), seg, answer, false)
	consumerDebug("tagent: consumer segment abandoned invocation=%s decisions=%d consumed=%d",
		seg.inv.InvocationID, len(seg.decisions), len(seg.consumed))
}

// settleSegment hands a committed answer to deliver, indexes the answer by its
// consumed input keys, clears flying, wakes waiters, and retires the intake.
func (c *Consumer) settleSegment(ctx context.Context, seg *segment, answer SegmentAnswer, committed bool) {
	if committed {
		if _, err := c.syncChain(); err != nil {
			consumerWarn("tagent: consumer chain sync after settle failed agent=%s session=%s err=%v", c.addr.AgentID, c.addr.SessionID, err)
		}
		if c.deliver != nil {
			c.deliver(ctx, c.addr, answer)
		}
	}
	c.mu.Lock()
	c.flying = nil
	c.indexAnswerLocked(answer)
	notify := c.notify
	c.notify = make(chan struct{})
	c.mu.Unlock()
	close(notify)
	c.loop.retireIntake(seg.inv.InvocationID)
}

// indexAnswerLocked records one closed answer by the key of every input its segment
// consumed and evicts the answers that no wait may read any more: the window keeps
// the most recent answerWindow answers the chain can rebuild whole, and an answer
// older than answerTTL is dropped by the read that finds it. An answer no output
// fact records is the only copy of its result, so neither bound drops it: evicting
// it would leave its wait with no answer at all, and only an explicit cleanup
// outside these bounds may still forget it.
func (c *Consumer) indexAnswerLocked(answer SegmentAnswer) {
	closed := &closedAnswer{answer: answer, at: time.Now()}
	for _, key := range answer.Consumed {
		if key == "" {
			continue
		}
		c.answers[key] = closed
	}
	c.order = append(c.order, closed)
	for len(c.order) > answerWindow {
		at := -1
		for index, held := range c.order {
			if c.evictableAnswerLocked(held) {
				at = index
				break
			}
		}
		if at < 0 {
			break
		}
		c.forgetAnswerLocked(c.order[at])
	}
}

// evictableAnswerLocked reports whether the window or the ttl may forget one indexed
// answer: an answer an output fact on the chain records as consuming its inputs is
// rebuildable acceleration, while an answer no fact records is the only copy of its
// result and neither bound may drop it.
func (c *Consumer) evictableAnswerLocked(closed *closedAnswer) bool {
	_, _, rebuildable := outputFactInChain(c.chain, closed.answer.Consumed)
	return rebuildable
}

// forgetAnswerLocked drops one retained answer from the index and from the order the
// window evicts by. A key that a later segment consumed keeps the answer of that
// later segment: only the keys that still name this answer are removed.
func (c *Consumer) forgetAnswerLocked(closed *closedAnswer) {
	for _, key := range closed.answer.Consumed {
		if held, ok := c.answers[key]; ok && held == closed {
			delete(c.answers, key)
		}
	}
	for at, held := range c.order {
		if held == closed {
			c.order = append(c.order[:at], c.order[at+1:]...)
			break
		}
	}
}

// SegmentDelivery is the face the host hands one closed segment's fresh answer
// to: the address whose chain the segment committed its output to, and the
// answer the entries waiting on that segment read. A consumer beside no face
// delivers nothing and leaves every answer on the chain, which is the shape a
// loop driven by tests keeps.
type SegmentDelivery func(ctx context.Context, addr event.Address, answer SegmentAnswer)

// SegmentAnswer is the closed-segment answer one waiting entry reads: the
// aggregated turn, the named cause of a failed segment, the trigger-source
// stamp the segment opened on, which names the lineage its answer leaves
// under, the keys of the inputs the segment consumed, so a face that
// delivers the answer knows which entries that segment answered, and the body
// its last decision produced, so the entry reads the answer of the segment it
// waited on rather than whatever the chain ended at meanwhile.
type SegmentAnswer struct {
	Turn     Turn
	Err      error
	Trigger  string
	Consumed []event.EventID
	// Body is the assistant text the closing decision of this segment produced,
	// or none beside a segment that produced no text or committed no turn.
	Body string
}

// ErrSegmentCancelled reports a wait that the end of the consumption loop answers
// instead of a segment: the loop that would have consumed the named inputs stopped,
// so the inputs stay owed on the chain for a restart and the entry reads the named
// cancellation instead of blocking on a driver that already returned.
var ErrSegmentCancelled = errors.New("agent: the consumption loop ended before it answered the segment")

// hasExpiredCachedAnswer reports whether any named input key holds an expired cached segment answer.
func (c *Consumer) hasExpiredCachedAnswer(keys []event.EventID) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, key := range keys {
		if closed, held := c.answers[key]; held && time.Since(closed.at) > answerTTL {
			return true
		}
	}
	return false
}

// WaitAnswer waits for the segment that consumed any of the named input keys
// and answers its aggregated turn. An input the flying segment already took
// answers when that segment closes; an input no segment took yet answers when
// the next pull drives one. An input whose segment closed before this wait
// began is found by its own key, so a late entry reads the answer of the
// segment that consumed it rather than the answer of a segment that closed
// beside it. A wait the end of the loop meets answers ErrSegmentCancelled.
//
// - The answer index and the notify channel are swapped under one lock, so an atomic miss waits on the channel the next settle closes.
func (c *Consumer) WaitAnswer(ctx context.Context, keys []event.EventID) (SegmentAnswer, error) {
	if c == nil {
		return SegmentAnswer{}, ErrSegmentCancelled
	}
	for {
		if c.hasExpiredCachedAnswer(keys) {
			if _, err := c.syncChain(); err != nil {
				return SegmentAnswer{}, err
			}
		}
		c.mu.Lock()
		cached, held := c.cachedAnswerLocked(keys)
		notify := c.notify
		c.mu.Unlock()
		if held {
			return cached, cached.Err
		}
		answer, ok, err := c.answerOfChain(keys)
		if err != nil {
			return SegmentAnswer{}, err
		}
		if ok {
			return answer, answer.Err
		}
		select {
		case <-notify:
		case <-c.done:
			answer, ok, err := c.answerFor(keys)
			if err != nil {
				return SegmentAnswer{}, err
			}
			if ok {
				return answer, answer.Err
			}
			return SegmentAnswer{}, ErrSegmentCancelled
		case <-ctx.Done():
			return SegmentAnswer{}, ctx.Err()
		}
	}
}

// answerFor reports the closed answer of the newest segment that consumed any of the
// named keys, and whether one stands readable at all: a rebuildable answer past
// answerTTL names a segment no entry may still be waiting on, and is dropped by the
// read that finds it rather than answered, while an answer the chain cannot rebuild
// stays readable. An answer the process does not index is read back from the
// output fact that closed its segment, so the cache only accelerates a wait the chain
// can satisfy and the only copy of an answer no fact records never leaves it.
func (c *Consumer) answerFor(keys []event.EventID) (SegmentAnswer, bool, error) {
	if c.hasExpiredCachedAnswer(keys) {
		if _, err := c.syncChain(); err != nil {
			return SegmentAnswer{}, false, err
		}
	}
	c.mu.Lock()
	cached, held := c.cachedAnswerLocked(keys)
	c.mu.Unlock()
	if held {
		return cached, true, nil
	}
	return c.answerOfChain(keys)
}

// cachedAnswerLocked reports the newest retained answer of the named keys, dropping
// the rebuildable answers past answerTTL that the read meets: the window and the ttl
// bound the acceleration of the answers the chain can rebuild, and an answer they
// drop stays readable on the chain. An answer no fact records stays readable here,
// because there is no chain copy to fall back to.
func (c *Consumer) cachedAnswerLocked(keys []event.EventID) (SegmentAnswer, bool) {
	var newest *closedAnswer
	for _, key := range keys {
		closed, held := c.answers[key]
		if !held {
			continue
		}
		if time.Since(closed.at) > answerTTL && c.evictableAnswerLocked(closed) {
			c.forgetAnswerLocked(closed)
			continue
		}
		if newest == nil || closed.at.After(newest.at) {
			newest = closed
		}
	}
	if newest == nil {
		return SegmentAnswer{}, false
	}
	return newest.answer, true
}

// answerOfChain rebuilds the answer of the closed segment that consumed one of the
// named keys from the output fact that closed it. The output fact records the input
// keys its segment actually consumed beside the range identity, the body it
// committed and the stable fields of the turn it closed, so a wait that starts after
// the process dropped its answer still reads the answer of its own segment instead of
// waiting on a cache that does not hold it. The relation is read, never guessed: an
// output whose metadata is missing, empty or unparseable names no input and answers
// no key, and a turn field the event does not carry stays at its zero value — the
// terminal unknown and the count zero — rather than defaulting to a completed word or
// inventing decisions the fact never recorded. The read adds no fact, starts no
// segment and leaves the cache as it stands.
func (c *Consumer) answerOfChain(keys []event.EventID) (SegmentAnswer, bool, error) {
	matched, consumed, rebuildable, err := c.outputFactOf(keys)
	if err != nil {
		return SegmentAnswer{}, false, err
	}
	if !rebuildable {
		return SegmentAnswer{}, false, nil
	}
	return SegmentAnswer{
		Turn:     turnOfOutput(matched),
		Trigger:  matched.Meta[outputMetaTrigger],
		Consumed: consumed,
		Body:     matched.Message.Content,
	}, true, nil
}

// turnOfOutput rebuilds the stable turn one agent_output fact records: the terminal
// the closing decision reduced to, the cause a failed turn reported, the closing
// round it ran and the number of decisions it drove. An entry the fact does not carry
// leaves its field at the zero value — KindUnknown and 0 — so an output that carries
// no such entry reads as the unknown turn it recorded instead of a completed one it never named.
func turnOfOutput(evt event.Event) Turn {
	turn := Turn{
		InvocationID: evt.InvocationID,
		Failure:      evt.Meta[outputMetaFailure],
		FinalRound:   FinalRoundReason(evt.Meta[outputMetaFinalRound]),
	}
	switch raw := evt.Meta[outputMetaTerminal]; raw {
	case model.KindCompleted.String():
		turn.Terminal = model.KindCompleted
	case model.KindFailed.String():
		turn.Terminal = model.KindFailed
	case model.KindCancelled.String():
		turn.Terminal = model.KindCancelled
	case model.KindPartialOnly.String():
		turn.Terminal = model.KindPartialOnly
	}
	if raw, held := evt.Meta[outputMetaDecisionCount]; held {
		if decisions, err := strconv.Atoi(raw); err == nil {
			turn.DecisionCount = decisions
		}
	}
	return turn
}

// outputFactOf reports the newest output fact whose recorded inputs include any of
// the named keys, beside the ordered keys it records. The relation is read, never
// guessed: an output whose metadata is missing, empty or unparseable names no input,
// and an output beside no invocation names no turn, so neither is an answer a key
// can rebuild.
func (c *Consumer) outputFactOf(keys []event.EventID) (event.Event, []event.EventID, bool, error) {
	facts, err := c.syncChain()
	if err != nil {
		return event.Event{}, nil, false, err
	}
	matched, consumed, ok := outputFactInChain(facts, keys)
	return matched, consumed, ok, nil
}

func outputFactInChain(facts []event.Event, keys []event.EventID) (event.Event, []event.EventID, bool) {
	wanted := make(map[event.EventID]bool, len(keys))
	for _, key := range keys {
		if key != "" {
			wanted[key] = true
		}
	}
	if len(wanted) == 0 {
		return event.Event{}, nil, false
	}
	var matched event.Event
	var consumed []event.EventID
	for _, evt := range facts {
		if evt.Type != event.TypeAgentOutput || evt.InvocationID == "" {
			continue
		}
		inputs, held := outputInputsOf(evt)
		if !held || !anyInputIn(inputs, wanted) {
			continue
		}
		matched = evt
		consumed = inputs
	}
	if matched.InvocationID == "" {
		return event.Event{}, nil, false
	}
	return matched, consumed, true
}

// outputInputsOf reports the input fact identities one agent_output records as the
// ones its segment consumed: the relation the commit wrote beside the output, read
// back as the ordered keys it stands for. A missing, empty or unparseable entry is
// not a relation at all, so it answers no key rather than every key.
func outputInputsOf(evt event.Event) ([]event.EventID, bool) {
	raw, held := evt.Meta[event.MetaKeyInputEvents]
	if !held {
		return nil, false
	}
	var inputs []event.EventID
	if err := json.Unmarshal([]byte(raw), &inputs); err != nil {
		return nil, false
	}
	kept := make([]event.EventID, 0, len(inputs))
	seen := make(map[event.EventID]bool, len(inputs))
	for _, key := range inputs {
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		kept = append(kept, key)
	}
	if len(kept) == 0 {
		return nil, false
	}
	return kept, true
}

// anyInputIn reports whether one output's consumed keys include any key a wait names.
func anyInputIn(consumed []event.EventID, wanted map[event.EventID]bool) bool {
	for _, key := range consumed {
		if wanted[key] {
			return true
		}
	}
	return false
}

// Consumers owns the resident consumption loops of a run: exactly one per
// complete agent address, each the only driver of the model decisions of its
// address. The set is address-blind — an instance mounts at the first activity
// of the address its material names, whether that address belongs to the entry
// agent or to any other agent the run declared, and no address is guessed from
// the entry the document names. The loops live as long as the context they were
// started under; a loop that ended is never restarted in place, the chain
// carries the position a restart resumes from, and a set stops mounting
// instances once the run it belongs to stopped. Every closed segment hands its
// fresh answer to the one delivery face of the set, so the answer of a segment
// no entry waits on leaves through the same path the answer of a waited segment
// does.
type Consumers struct {
	loop    *Loop
	base    context.Context
	deliver SegmentDelivery
	// turnContext decorates the decision context of every segment these loops
	// fly; nil leaves it as it is.
	turnContext func(ctx context.Context, trigger string) context.Context
	mu          sync.Mutex
	live        map[event.Address]*Consumer
	// stopped reports whether the run these loops belong to closed: a stopped
	// set mounts no instance, so the calls of a closing run never start a
	// driver beside the drain they are waiting on.
	stopped bool
	// stopping closes once, exactly when stopped is first set: it is the signal
	// every mounted loop parks beside, so a set marked from the outside ends
	// the loops it already holds without cancelling anything they fly.
	stopping chan struct{}
	// idleTTL is how long a resting address with no unsettled delivery keeps its
	// instance before the boundary sweep reclaims it; zero uses
	// defaultIdleAddressTTL and a negative value keeps every instance for the life
	// of the set.
	idleTTL time.Duration
	// idleSince records, per address, the first sweep that found the instance
	// resting: the TTL is counted from there, so a single sweep never reclaims a
	// loop that only paused.
	idleSince map[event.Address]time.Time
	// deliveryPending reports an address whose delivery account still owes a
	// target. The assembly registers the predicate; a nil predicate names no
	// unsettled delivery anywhere. The sweep reads it outside the set lock, so a
	// predicate that reads the run's ledger never nests under this one.
	deliveryPending func(event.Address) bool
}

// NewConsumers assembles the consumption loops of one run over the loop that
// drives its decisions, living as long as the named context does. The delivery
// face receives the fresh answer of every closed segment and may be nil, in
// which case the answers stay on the chain.
func NewConsumers(loop *Loop, base context.Context, deliver SegmentDelivery) *Consumers {
	cs := &Consumers{
		loop:      loop,
		base:      base,
		deliver:   deliver,
		live:      map[event.Address]*Consumer{},
		idleSince: map[event.Address]time.Time{},
		idleTTL:   defaultIdleAddressTTL,
		stopping:  make(chan struct{}),
	}
	return cs
}

// Ensure answers the resident instance of one address, assembling and starting
// it on first use. The address is the one the material itself names, so an
// instance mounts for every complete agent address the run drives, never for the
// entry agent alone.
//
// - Exactly one instance per address: the instance belongs to the loop, not to the
// set. A second Ensure of an address — from this set or from any other set mounted
// over the same loop — answers the instance the loop already carries, so one address
// never runs two drivers of its own decisions, however many sets were mounted.
// - The lifecycle is the run's: an instance lives as long as the context the set was built under, and a set that stopped mounts none, so a call arriving beside a drained run answers no instance instead of starting a driver beside the drain.
// - The loop resumes behind the last agent_output the chain carries — the inputs past it are the material a restart still owes — and a chain beside no agent_output at all resumes from its head, so an unanswered input stays owed instead of vanishing behind a restart.
// - The call is the input boundary of the set: it sweeps the addresses it already drives first, so an address that rested a full idle window ends here and the mount this call answers reads the chain from its own head instead of a parked driver.
func (cs *Consumers) Ensure(addr event.Address) *Consumer {
	if cs == nil || !addr.IsComplete() {
		return nil
	}
	cs.RecycleIdle(time.Now())
	return cs.loop.instanceFor(addr, cs, false, nil)
}

// mountLocked assembles and starts the instance one address of one loop runs on, and
// answers none beside a set that stopped. The caller holds the registry lock of the
// loop, so the instance it answers is the one the loop records for that address. A
// quiet mount marks a fresh instance for a delegated batch, whose first read waits
// for the wake that follows the whole batch (see Consumer.run).
//
// - The boot pass is queued before the instance is visible, so a close in that window reads a writer that owes a read.
func (cs *Consumers) mountLocked(l *Loop, addr event.Address, quiet bool, bound *state.AgentBinding) *Consumer {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if cs.stopped {
		return nil
	}
	if consumer, held := cs.live[addr]; held {
		return consumer
	}
	consumer := newConsumer(addr, l, cs.deliver)
	consumer.set = cs
	consumer.quiet = quiet
	consumer.bound = bound
	consumer.turnContext = cs.turnContext
	consumer.queuePass()
	ctx, cancel := context.WithCancel(cs.base)
	consumer.cancel = cancel
	cs.live[addr] = consumer
	go consumer.run(ctx)
	return consumer
}

// forget drops one ended instance from this set's live view, so a set that stopped
// answers resting instead of naming a driver that already returned. A set beside nil
// drops nothing.
func (cs *Consumers) forget(consumer *Consumer) {
	if cs == nil || consumer == nil {
		return
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if held, ok := cs.live[consumer.addr]; ok && held == consumer {
		delete(cs.live, consumer.addr)
	}
}

// binding reports the binding this address decides on, or nil while its material names
// none: the read is taken under the mutex the mounting writer holds.
func (c *Consumer) binding() *state.AgentBinding {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bound
}

// mount answers the resident instance of one address bound to the named binding: the
// second Ensure of the address answers the instance already mounted, and an instance
// mounted beside no binding of its own takes the binding this call names. The binding
// is the one the decisions of the address run on, so a delegated execution site decides
// on the assembled sub-agent's own material instead of a declared agent's generation.
//
// A fresh instance mounts quiet: the caller commits the delegated input batch after the
// mount and wakes the site once the batch is whole, so the mounted loop reads the batch
// as one material instead of meeting its first fact in a read of its own.
func (cs *Consumers) mount(addr event.Address, bound *state.AgentBinding) *Consumer {
	if cs == nil || !addr.IsComplete() {
		return nil
	}
	return cs.loop.instanceFor(addr, cs, true, bound)
}

// markStopped closes the terminal marker of this set once: no further instance
// mounts for any address, and every loop the set already holds ends its own life
// once the work it holds really ends. Marking cancels nothing — a segment in
// flight keeps its context, so the obligation it drives is finished for real or
// stays open on the chain, never answered by a cancellation the stop invented —
// which is why a close marks first and joins inside its own budget.
func (cs *Consumers) markStopped() {
	if cs == nil {
		return
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if cs.stopped {
		return
	}
	cs.stopped = true
	close(cs.stopping)
}

// halted reports whether the terminal marker of this set already closed.
func (cs *Consumers) halted() bool {
	if cs == nil {
		return false
	}
	select {
	case <-cs.stopping:
		return true
	default:
		return false
	}
}

// haltSignal answers the channel that closes once this set is marked stopped,
// so a loop parking between its passes observes the mark as an event instead of
// polling it. A set beside none answers a channel that never closes.
func (cs *Consumers) haltSignal() <-chan struct{} {
	if cs == nil {
		return make(chan struct{})
	}
	return cs.stopping
}

// awaitStopped waits until every loop this set mounted confirmed its own exit,
// or the named deadline arrived. Before the deadline nothing is cancelled, so a
// turn that finishes inside the budget runs to completion and exits on its own.
// Once the deadline arrives every loop whose done channel is still open has
// its context cancelled, is named unsettled in deterministic address order, and
// is awaited for up to settleCancelGrace so cancellation-aware loops exit
// before teardown without blocking indefinitely on a stuck stream. A zero
// deadline waits without a bound and cancels nothing.
func (cs *Consumers) awaitStopped(deadline time.Time) []string {
	if cs == nil {
		return nil
	}
	cs.mu.Lock()
	loops := make([]*Consumer, 0, len(cs.live))
	for _, consumer := range cs.live {
		loops = append(loops, consumer)
	}
	cs.mu.Unlock()
	if len(loops) == 0 {
		return nil
	}
	sort.Slice(loops, func(i, j int) bool {
		if loops[i].addr.AgentID != loops[j].addr.AgentID {
			return loops[i].addr.AgentID < loops[j].addr.AgentID
		}
		return loops[i].addr.SessionID < loops[j].addr.SessionID
	})
	var budget <-chan time.Time
	if !deadline.IsZero() {
		timer := time.NewTimer(time.Until(deadline))
		defer timer.Stop()
		budget = timer.C
	}
	for at, consumer := range loops {
		select {
		case <-consumer.done:
			continue
		default:
		}
		if budget == nil {
			<-consumer.done
			continue
		}
		select {
		case <-consumer.done:
			continue
		case <-budget:
			return cs.settleRemaining(loops[at:])
		}
	}
	return nil
}

const settleCancelGrace = 250 * time.Millisecond

func (cs *Consumers) settleRemaining(loops []*Consumer) []string {
	var flying []string
	var canceled []*Consumer
	for _, rest := range loops {
		select {
		case <-rest.done:
			continue
		default:
		}
		cs.mu.Lock()
		cancel := rest.cancel
		cs.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		canceled = append(canceled, rest)
		flying = append(flying, "consumer:"+string(rest.addr.AgentID)+"/"+string(rest.addr.SessionID))
	}
	if len(canceled) == 0 {
		return flying
	}
	graceTimer := time.NewTimer(settleCancelGrace)
	defer graceTimer.Stop()
	for _, rest := range canceled {
		select {
		case <-rest.done:
		case <-graceTimer.C:
			return flying
		}
	}
	return flying
}

// ErrShutdownRefused and ErrDrainUnsettled are the named refusals of the close:
// each one names the case it refuses instead of answering a silent default.
var (
	// ErrShutdownRefused reports new input offered to an agent whose close has
	// begun. The close refuses new input first and admits nothing beside the
	// drain.
	ErrShutdownRefused = errors.New("agent: the close of this agent refuses new input")
	// ErrDrainUnsettled reports a close that ended with obligations still open.
	// An honest close reports this named unsettled state beside the reasons of
	// what stayed open instead of a clean end.
	ErrDrainUnsettled = errors.New("agent: the close did not reach real termination")
)

// writer is one production a run started: the name a close reports it under.
// The registration itself is the confirmation — a writer is live from the moment
// its work began and stopped only at the moment that work really ended.
type writer struct {
	name string
}

// writers tracks the in-flight productions one loop started: the consumption pass,
// the model stream of each decision, and the tool production of each admitted call.
type writers struct {
	mu   sync.Mutex
	seq  int
	live map[int]writer
}

// newWriters returns the empty writer ledger one loop builds for itself.
func newWriters() *writers {
	return &writers{live: map[int]writer{}}
}

// Begin registers one writer that is starting now and answers the confirmation
// that closes its registration. The confirmation is idempotent and safe to call
// from a defer: a second call reports the same stop and drops no other writer.
// A ledger beside nil registers nothing and answers a confirmation that reports
// nothing, so a loop or a run without a ledger keeps running unregistered.
func (w *writers) Begin(name string) func() {
	if w == nil {
		return func() {}
	}
	w.mu.Lock()
	w.seq++
	slot := w.seq
	w.live[slot] = writer{name: name}
	w.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			w.mu.Lock()
			delete(w.live, slot)
			w.mu.Unlock()
		})
	}
}
