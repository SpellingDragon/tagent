package delivery

import (
	"context"
	"fmt"
	"strings"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

type executeMode int

const (
	modeDirect executeMode = iota
	modeRetry
	modeApprove
)

// ExecuteObligation rules one outbound obligation through the unified delivery
// hook pipeline, sends it only when the pipeline allows, and records the
// resulting settlement fact.
func ExecuteObligation(ctx context.Context, c *Consumer, obligation string, d plugin.DeliveryPayload) (int, string) {
	return executeObligation(ctx, c, obligation, d, modeDirect)
}

// executeObligation runs one obligation under the given execution mode.
func executeObligation(ctx context.Context, c *Consumer, obligation string, d plugin.DeliveryPayload, mode executeMode) (int, string) {
	if c == nil {
		return OutcomeRefused, "the delivery consumer is nil"
	}
	if err := ctx.Err(); err != nil {
		return OutcomeRefused, err.Error()
	}
	if obligation == "" {
		obligation = d.ObligationID
	}
	if obligation == "" {
		return OutcomeRefused, "the delivery obligation carries no identity"
	}
	d.ObligationID = obligation
	if !d.Target.IsComplete() {
		return OutcomeRefused, "the delivery target is incomplete"
	}

	c.mu.Lock()
	if c.inflight == nil {
		c.inflight = map[string]chan struct{}{}
	}
	if _, busy := c.inflight[obligation]; busy {
		c.mu.Unlock()
		return OutcomeHeld, "the delivery obligation is already in flight"
	}
	existing := c.obligations[obligation]
	prevAttempt := 0
	if existing != nil {
		prevAttempt = existing.attempt
		switch {
		case existing.state == StateSent:
			c.mu.Unlock()
			return OutcomeSent, ""
		case existing.state == StateDenied || existing.state == StateRefused || existing.state == StateHeadlessRetired:
			c.mu.Unlock()
			return OutcomeRefused, ""
		case existing.state == HeldStateOf(ReasonApproval) && mode != modeApprove:
			cause := existing.reason
			if cause == "" {
				cause = "the delivery is held for approval"
			}
			c.mu.Unlock()
			return OutcomeHeld, cause
		}
		if d.Content == "" && existing.delivery.Content != "" {
			d.Content = existing.delivery.Content
		}
		if d.TriggerSource == "" {
			d.TriggerSource = existing.delivery.TriggerSource
		}
		if len(d.Meta) == 0 && len(existing.delivery.Meta) > 0 {
			d.Meta = cloneMeta(existing.delivery.Meta)
		}
	}
	done := make(chan struct{})
	c.inflight[obligation] = done
	c.mu.Unlock()
	defer c.releaseInflight(obligation, done)

	if state, ok, err := c.terminalStateInStore(ctx, d.Target, obligation); err != nil {
		return OutcomeRefused, "the delivery settlement state cannot be read: " + err.Error()
	} else if ok {
		c.markTerminalLocal(obligation, d, state)
		if state == StateSent {
			return OutcomeSent, ""
		}
		return OutcomeRefused, ""
	}

	hook := c.deliveryHookFor(d.Target)
	payload, verdict, hookErr := hook(ctx, d)
	if payload.ObligationID == "" {
		payload.ObligationID = obligation
	}
	if !payload.Target.IsComplete() {
		payload.Target = d.Target
	}
	if payload.Content == "" {
		payload.Content = d.Content
	}
	if payload.TriggerSource == "" {
		payload.TriggerSource = d.TriggerSource
	}

	switch {
	case hookErr != nil:
		cause := "the delivery pipeline failed: " + hookErr.Error()
		rec := SettlementRecord{
			Obligation:    obligation,
			State:         StateDenied,
			Reason:        cause,
			Rule:          "pipeline.error",
			Target:        payload.Target,
			Content:       payload.Content,
			TriggerSource: payload.TriggerSource,
			Meta:          cloneMeta(payload.Meta),
			Attempt:       prevAttempt,
		}
		if err := c.recordSettlement(ctx, rec); err != nil {
			cause += "; settlement record failed: " + err.Error()
		}
		return OutcomeRefused, cause
	case verdict.Kind == plugin.VerdictHold && mode != modeApprove:
		cause := strings.TrimSpace(verdict.Reason)
		if cause == "" {
			cause = "the delivery pipeline held the obligation"
		}
		rule := verdict.Rule
		if rule == "" {
			rule = "pipeline.hold"
		}
		rec := SettlementRecord{
			Obligation:    obligation,
			State:         HeldStateOf(ReasonApproval),
			Reason:        cause,
			Rule:          rule,
			Ref:           verdict.Ref,
			Target:        payload.Target,
			Content:       payload.Content,
			TriggerSource: payload.TriggerSource,
			Meta:          cloneMeta(payload.Meta),
			Attempt:       prevAttempt,
		}
		if err := c.recordSettlement(ctx, rec); err != nil {
			cause += "; settlement record failed: " + err.Error()
		}
		return OutcomeHeld, cause
	case verdict.Kind == plugin.VerdictDeny:
		cause := strings.TrimSpace(verdict.Reason)
		if cause == "" {
			cause = "the delivery pipeline denied the obligation"
		}
		rule := verdict.Rule
		if rule == "" {
			rule = "pipeline.deny"
		}
		rec := SettlementRecord{
			Obligation:    obligation,
			State:         StateDenied,
			Reason:        cause,
			Rule:          rule,
			Ref:           verdict.Ref,
			Target:        payload.Target,
			Content:       payload.Content,
			TriggerSource: payload.TriggerSource,
			Meta:          cloneMeta(payload.Meta),
			Attempt:       prevAttempt,
		}
		if err := c.recordSettlement(ctx, rec); err != nil {
			cause += "; settlement record failed: " + err.Error()
		}
		return OutcomeRefused, cause
	case verdict.Kind != plugin.VerdictAllow && !(verdict.Kind == plugin.VerdictHold && mode == modeApprove):
		cause := fmt.Sprintf("the delivery pipeline answered unknown verdict %q", verdict.Kind)
		rec := SettlementRecord{
			Obligation:    obligation,
			State:         StateDenied,
			Reason:        cause,
			Rule:          "pipeline.fail-closed",
			Target:        payload.Target,
			Content:       payload.Content,
			TriggerSource: payload.TriggerSource,
			Meta:          cloneMeta(payload.Meta),
			Attempt:       prevAttempt,
		}
		if err := c.recordSettlement(ctx, rec); err != nil {
			cause += "; settlement record failed: " + err.Error()
		}
		return OutcomeRefused, cause
	}

	if !payload.Target.IsComplete() {
		cause := "the delivery pipeline answered an incomplete target"
		rec := SettlementRecord{
			Obligation: obligation,
			State:      StateDenied,
			Reason:     cause,
			Rule:       "pipeline.fail-closed",
			Target:     d.Target,
			Content:    d.Content,
			Attempt:    prevAttempt,
		}
		_ = c.recordSettlement(ctx, rec)
		return OutcomeRefused, cause
	}
	if c.sender == nil {
		cause := "the delivery path carries no outbound sender"
		rec := SettlementRecord{
			Obligation:    obligation,
			State:         StateDenied,
			Reason:        cause,
			Rule:          "sender.missing",
			Target:        payload.Target,
			Content:       payload.Content,
			TriggerSource: payload.TriggerSource,
			Meta:          cloneMeta(payload.Meta),
			Attempt:       prevAttempt,
		}
		_ = c.recordSettlement(ctx, rec)
		return OutcomeRefused, cause
	}

	if err := c.sender.Send(ctx, payload.Target, payload.Content); err != nil {
		attempts := prevAttempt + 1
		state := HeldStateOf(ReasonRetrying)
		if attempts >= c.retryLimit {
			state = HeldStateOf(ReasonRetryExhausted)
		}
		cause := "the channel refused the delivery: " + err.Error()
		rec := SettlementRecord{
			Obligation:    obligation,
			State:         state,
			Reason:        cause,
			Target:        payload.Target,
			Content:       payload.Content,
			TriggerSource: payload.TriggerSource,
			Meta:          cloneMeta(payload.Meta),
			Attempt:       attempts,
		}
		if recordErr := c.recordSettlement(ctx, rec); recordErr != nil {
			cause += "; settlement record failed: " + recordErr.Error()
		}
		if state == HeldStateOf(ReasonRetrying) {
			cause += "; the delivery is being redelivered"
		}
		return OutcomeRefused, cause
	}

	sent := SettlementRecord{
		Obligation:    obligation,
		State:         StateSent,
		Target:        payload.Target,
		Content:       payload.Content,
		TriggerSource: payload.TriggerSource,
		Meta:          cloneMeta(payload.Meta),
		Attempt:       prevAttempt,
	}
	if err := c.recordSettlement(ctx, sent); err != nil {
		return OutcomeSent, "the delivery landed but its receipt did not: " + err.Error()
	}
	return OutcomeSent, ""
}

// terminalStateInStore answers an already stored terminal settlement state for one obligation.
func (c *Consumer) terminalStateInStore(ctx context.Context, target event.Address, obligation string) (string, bool, error) {
	if c.store == nil || !target.IsComplete() {
		return "", false, nil
	}
	scope := durable.Session(target)
	for _, state := range []string{StateSent, StateDenied, StateRefused, StateHeadlessRetired} {
		_, ok, err := c.store.Get(ctx, scope, SettlementKey(obligation, state))
		if err != nil {
			return "", false, err
		}
		if ok {
			return state, true, nil
		}
	}
	return "", false, nil
}

// markTerminalLocal records one stored terminal state in memory without writing another fact.
func (c *Consumer) markTerminalLocal(id string, d plugin.DeliveryPayload, state string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ob := c.obligations[id]
	if ob == nil {
		ob = &obligation{id: id, heldAt: c.now().UTC()}
		c.obligations[id] = ob
	}
	if StateSettled(ob.state) {
		return
	}
	ob.state = state
	ob.delivery = d
	delete(c.retries, id)
}
