package agent

import (
	"context"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// DelegateRequest is the clean direct port one caller hands the loop to run a
// delegated sub-agent turn through the same kernel dispatch, request assembly,
// governance hook chain and observation pass as a main turn.
type DelegateRequest struct {
	// Site is the execution address the delegated turn runs in.
	Site event.Address
	// Issuer is the responsibility scope the call was issued from; empty names
	// the site itself.
	Issuer event.Address
	// Binding optionally names the sub-agent binding; nil resolves the site's
	// agent binding from the loop's static table.
	Binding *state.AgentBinding
	// InvocationID scopes the delegated turn's facts. Empty is allowed.
	InvocationID event.InvocationID
	// DecisionID scopes the delegated turn's decisions. Empty is allowed.
	DecisionID event.DecisionID
	// CallID is the native call identity that issued the delegation.
	CallID string
	// Instruction is the system instruction the delegated turn runs under.
	Instruction string
	// Request is the direct user request that opens the delegated round.
	Request string
	// Materials are source events projected as the delegated turn's material.
	Materials []event.Event
	// TriggerSource stamps the delegated input facts.
	TriggerSource string
	// Declaration is optional opaque JSON the caller resolved for the turn.
	Declaration []byte
}

// DelegateResult is the outcome of one direct delegated round.
type DelegateResult struct {
	// Answer is the delegated round's full answer.
	Answer DelegatedAnswer
	// Body is the assistant text the round closed on.
	Body string
	// Status is the terminal status of the delegated round.
	Status task.Status
	// Failure names the cause a failed round ended at.
	Failure string
}

// Delegate runs one delegated sub-agent turn through the same kernel loop: the
// input facts commit with one observation pass, the mounted site's consumer
// runs the turn through the same dispatch and request assembly, and the answer
// is read from the segment that closed.
func (l *Loop) Delegate(ctx context.Context, req DelegateRequest) (DelegateResult, error) {
	if !req.Site.IsComplete() {
		return DelegateResult{Status: task.StatusFailed, Failure: ErrDelegatedSiteIncomplete.Error()}, ErrDelegatedSiteIncomplete
	}
	var binding state.AgentBinding
	if req.Binding != nil {
		binding = *req.Binding
	} else {
		var err error
		if l == nil || l.bindings == nil {
			err = state.ErrBindingHolderMissing
		} else if _, err = l.bindings.Get(req.Site.AgentID); err != nil && req.Issuer.AgentID != "" && req.Issuer.AgentID != req.Site.AgentID {
			_, err = l.bindings.Get(req.Issuer.AgentID)
		}
		if err != nil {
			return DelegateResult{Status: task.StatusFailed, Failure: err.Error()}, err
		}
	}
	if l != nil {
		binding = l.resolveDelegatedBinding(req.Site, req.Issuer.AgentID, binding)
	}
	in := DelegatedInput{
		Site:        req.Site,
		Binding:     binding,
		Instruction: req.Instruction,
		Request:     req.Request,
		Materials:   append([]event.Event(nil), req.Materials...),
	}
	if len(req.Declaration) > 0 {
		in = in.WithDeclaration(req.Declaration)
	}
	answer, err := l.SubmitDelegated(ctx, in)
	if err != nil {
		return DelegateResult{Answer: answer, Body: answer.Body, Status: answer.Status, Failure: answer.Failure}, err
	}
	return DelegateResult{Answer: answer, Body: answer.Body, Status: answer.Status, Failure: answer.Failure}, nil
}
