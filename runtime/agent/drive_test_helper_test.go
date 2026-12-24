package agent

import (
	"context"
	"sort"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"

	trpclog "trpc.group/trpc-go/trpc-agent-go/log"
)

// factCommitterOf adapts a single-event commit function onto FactCommitter for package tests.
func factCommitterOf(commit func(event.Event) (event.EventID, error)) FactCommitter {
	if commit == nil {
		return nil
	}
	return func(_ context.Context, evt event.Event, scope durable.Scope) (durable.CommittedFact, error) {
		if !scope.IsZero() {
			return durable.CommittedFact{}, nil
		}
		id, err := commit(evt)
		if err != nil || id == "" {
			return durable.CommittedFact{}, err
		}
		return durable.CommittedFact{
			Header: durable.FactHeader{ID: id},
			Fresh:  true,
		}, nil
	}
}

// swapFrameworkLogger replaces trpclog.Default under logSwapLock and returns its restore function.
func swapFrameworkLogger(observer trpclog.Logger) func() {
	logSwapLock.Lock()
	defer logSwapLock.Unlock()
	original := trpclog.Default
	trpclog.Default = observer
	return func() {
		logSwapLock.Lock()
		defer logSwapLock.Unlock()
		trpclog.Default = original
	}
}

// recordingLosses returns a copy of the loop's bounded recording loss ledger for package tests.
func (l *Loop) recordingLosses() []RecordingLoss {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]RecordingLoss(nil), l.losses...)
}

// stopped reports whether every registered writer confirmed its stop and lists any still open.
func (w *writers) stopped() (bool, []string) {
	if w == nil {
		return true, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.live) == 0 {
		return true, nil
	}
	slots := make([]int, 0, len(w.live))
	for slot := range w.live {
		slots = append(slots, slot)
	}
	sort.Ints(slots)
	names := make([]string, 0, len(slots))
	for _, slot := range slots {
		names = append(names, w.live[slot].name)
	}
	return false, names
}

// stopConsumersAndJoin marks cs stopped, cancels any running loops via awaitStopped, and waits for all mounted loops to exit.
func stopConsumersAndJoin(cs *Consumers) {
	if cs == nil {
		return
	}
	cs.markStopped()
	cs.mu.Lock()
	loops := make([]*Consumer, 0, len(cs.live))
	for _, consumer := range cs.live {
		loops = append(loops, consumer)
	}
	cs.mu.Unlock()
	cs.awaitStopped(time.Now().Add(-time.Second))
	for _, consumer := range loops {
		<-consumer.done
	}
}

// stopLoopAndJoin stops the loop's current resident set through StopResidentsWithin and waits for all mounted loops to exit.
func stopLoopAndJoin(loop *Loop) {
	if loop == nil {
		return
	}
	resident := loop.residentOf()
	resident.markStopped()
	resident.mu.Lock()
	loops := make([]*Consumer, 0, len(resident.live))
	for _, consumer := range resident.live {
		loops = append(loops, consumer)
	}
	resident.mu.Unlock()
	loop.StopResidentsWithin(time.Now().Add(-time.Second))
	for _, consumer := range loops {
		<-consumer.done
	}
}

// drive runs one explicit invocation on an unmounted Consumer for test suites.
func (l *Loop) drive(ctx context.Context, inv Invocation) (Turn, error) {
	var closed *SegmentAnswer
	consumer := newConsumer(inv.Address, l, func(_ context.Context, _ event.Address, answer SegmentAnswer) {
		copied := answer
		closed = &copied
	})
	return consumer.driveInvocation(ctx, inv, &closed)
}

// driveInvocation flies one explicit invocation and returns the settled turn.
func (c *Consumer) driveInvocation(ctx context.Context, inv Invocation, closed **SegmentAnswer) (turn Turn, err error) {
	turn = Turn{InvocationID: inv.InvocationID, Terminal: model.KindUnknown}
	started := time.Now()
	consumerDebug("tagent: consumer drive start agent=%s session=%s invocation=%s ready=%d",
		inv.Address.AgentID, inv.Address.SessionID, inv.InvocationID, len(inv.Ready))
	defer func() {
		consumerDebug("tagent: consumer drive end invocation=%s decisions=%d terminal=%s elapsed=%s failed=%t",
			inv.InvocationID, turn.DecisionCount, turn.Terminal, time.Since(started).Round(time.Microsecond), err != nil)
	}()
	production := c.loop.beginWriter("drive:" + string(inv.InvocationID))
	defer production()
	c.openSegmentFor(ctx, inv.InvocationID, inv.Ready, inv.Ready)
	for c.flyingSegment() != nil {
		if ctx.Err() != nil {
			break
		}
		advanced, _ := c.driveSegment(ctx, c.flyingSegment())
		if !advanced {
			break
		}
	}
	if *closed == nil {
		c.abandonSegment()
	}
	answer := SegmentAnswer{}
	if *closed != nil {
		answer = **closed
	}
	turn = answer.Turn
	if turn.InvocationID == "" {
		turn.InvocationID = inv.InvocationID
	}
	return turn, answer.Err
}
