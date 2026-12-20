package agent

import (
	"context"
	"time"

	"github.com/SpellingDragon/tagent/api/model"
)

// drive runs one explicit invocation on an unmounted Consumer for test suites.
func (l *Loop) drive(ctx context.Context, inv Invocation) (Turn, error) {
	consumer := newConsumer(inv.Address, l, nil)
	consumer.explicit = true
	return consumer.driveInvocation(ctx, inv)
}

// driveInvocation flies one explicit invocation and returns the settled turn.
func (c *Consumer) driveInvocation(ctx context.Context, inv Invocation) (turn Turn, err error) {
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
	c.openSegmentFor(ctx, inv.InvocationID, inv.Ready, inv.Ready, true)
	c.consume(ctx)
	answer, ok := c.closedAnswer()
	if !ok {
		c.abandonSegment()
		answer, _ = c.closedAnswer()
	}
	turn = answer.Turn
	if turn.InvocationID == "" {
		turn.InvocationID = inv.InvocationID
	}
	return turn, answer.Err
}

// closedAnswer reports the answer of the last segment this consumer settled.
func (c *Consumer) closedAnswer() (SegmentAnswer, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed == nil {
		return SegmentAnswer{}, false
	}
	return *c.closed, true
}
