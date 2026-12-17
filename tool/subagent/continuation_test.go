package subagent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// gatedDelegation parks its round until the gate opens, so a re-entry arriving
// inside the running round is read against a truly in-flight slot.
type gatedDelegation struct {
	c8Delegation
	started chan struct{}
	gate    chan struct{}
	once    sync.Once
}

// Submit parks until the gate opens and then answers the settled round.
func (g *gatedDelegation) Submit(_ context.Context, in agent.DelegatedInput) (agent.DelegatedAnswer, error) {
	g.mu.Lock()
	g.rounds = append(g.rounds, in)
	g.mu.Unlock()
	g.once.Do(func() { close(g.started) })
	<-g.gate
	return agent.DelegatedAnswer{Body: "gated answer", Status: task.StatusSettled}, nil
}

// TestSubagentServesSecondRound serves the next round of one delegated task and refuses retries by name.
func TestSubagentServesSecondRound(t *testing.T) {
	ctx := context.Background()
	delegation := &c8Delegation{}
	tool, table := c8Tool(t, delegation, c8PlainBuilder())
	out, err := tool.Call(c8FrameContext("call-cont"), []byte(`{"name":"reviewer","model":"model-reviewer","prompt":"p","input":"first round"}`))
	if err != nil {
		t.Fatalf("call_subagent = %v", err)
	}
	receipt, ok := out.(task.AdmissionReceipt)
	if !ok {
		t.Fatalf("call_subagent answered %#v, want an admission receipt", out)
	}
	c8Wait(t, func() bool { return delegation.terminalCount() >= 1 }, "the first round settlement")
	if err := table.Reenter(ctx, receipt.TaskID, "second round input"); err != nil {
		t.Fatalf("re-enter the served task = %v", err)
	}
	c8Wait(t, func() bool { return delegation.terminalCount() >= 2 }, "the second round settlement")
	if got := delegation.admissionCount(); got != 1 {
		t.Fatalf("delegations = %d, want the one task the re-entry serves beside", got)
	}
	statuses := []task.Status{delegation.terminalAt(0), delegation.terminalAt(1)}
	if statuses[0] != task.StatusSettled || statuses[1] != task.StatusSettled {
		t.Fatalf("terminals = %v, want both rounds settled", statuses)
	}
	rounds := delegation.roundsCopy()
	if len(rounds) != 2 || rounds[1].Request != "second round input" {
		t.Fatalf("rounds = %+v, want the second round carrying the re-entry input", rounds)
	}
	if err := table.Serve(ctx, receipt.TaskID, "unclaimed", nil); !errors.Is(err, ErrContinuationUnclaimed) {
		t.Fatalf("serve of an unclaimed round = %v, want %v", err, ErrContinuationUnclaimed)
	}
	table.Release(receipt.TaskID)
	if table.Served(receipt.TaskID) {
		t.Fatal("a released task is still reported as served")
	}
	if err := table.Reenter(ctx, receipt.TaskID, "after release"); !errors.Is(err, ErrContinuationMissing) {
		t.Fatalf("re-entry after release = %v, want %v", err, ErrContinuationMissing)
	}
	if err := newContinuations().Reenter(ctx, "task-nowhere", "x"); !errors.Is(err, ErrContinuationMissing) {
		t.Fatalf("re-entry of an unknown task = %v, want %v", err, ErrContinuationMissing)
	}
}

// TestSubagentRejectsReentryWhileRoundInFlight refuses re-entry during a running round while the first round settles.
func TestSubagentRejectsReentryWhileRoundInFlight(t *testing.T) {
	ctx := context.Background()
	delegation := &gatedDelegation{started: make(chan struct{}), gate: make(chan struct{})}
	tool, table := c8Tool(t, delegation, c8PlainBuilder())
	if _, err := tool.Call(c8FrameContext("call-gated"), []byte(`{"name":"reviewer","model":"model-reviewer","prompt":"p"}`)); err != nil {
		t.Fatalf("call_subagent = %v", err)
	}
	select {
	case <-delegation.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the held round never reached the delegation face")
	}
	if err := table.Reenter(ctx, "c8-task-1", "again"); !errors.Is(err, ErrContinuationBusy) {
		t.Fatalf("re-entry inside the running round = %v, want %v", err, ErrContinuationBusy)
	}
	close(delegation.gate)
	c8Wait(t, func() bool { return delegation.terminalCount() >= 1 }, "the gated round settlement")
	if got := delegation.terminalAt(0); got != task.StatusSettled {
		t.Fatalf("gated round terminal = %v, want settled", got)
	}
}

// TestSubagentSharesOneContinuationAccount shares one continuation account across tools and targets built beside it.
func TestSubagentSharesOneContinuationAccount(t *testing.T) {
	ctx := context.Background()
	_, shared, err := NewTool(ToolOptions{
		Parent:     &Assembly{Definition: Definition{Name: "caller", Description: "caller", Model: "model-caller"}},
		Builder:    Builder{},
		Delegation: &c8Delegation{},
	})
	if err != nil {
		t.Fatalf("construct the first tool: %v", err)
	}
	if shared == nil {
		t.Fatal("the first tool minted no continuation account")
	}
	delegation := &c8Delegation{}
	tool, second, err := NewTool(ToolOptions{
		Parent:     &Assembly{Definition: Definition{Name: "caller", Description: "caller", Model: "model-caller"}},
		Builder:    c8PlainBuilder(),
		Delegation: delegation,
	}, shared)
	if err != nil {
		t.Fatalf("construct the sharing tool: %v", err)
	}
	if second != shared {
		t.Fatal("the later tool minted an account of its own, want the shared one")
	}
	target, err := NewTarget(TargetOptions{
		Name:       "shared_target",
		Assembly:   &Assembly{Definition: Definition{Name: "target-sub", Model: "model-target", Prompt: "p"}},
		Builder:    c8PlainBuilder(),
		Delegation: delegation,
	}, shared)
	if err != nil {
		t.Fatalf("construct the sharing target: %v", err)
	}
	if target.Continuations() != shared {
		t.Fatal("the target minted an account of its own, want the shared one")
	}
	out, err := target.Call(c8FrameContext("call-shared"), []byte(`{"input":"shared input"}`))
	if err != nil {
		t.Fatalf("call the shared target: %v", err)
	}
	receipt, ok := out.(task.AdmissionReceipt)
	if !ok {
		t.Fatalf("target call answered %#v, want an admission receipt", out)
	}
	c8Wait(t, func() bool { return delegation.terminalCount() >= 1 }, "the shared target settlement")
	if err := second.Reenter(ctx, receipt.TaskID, "through the shared account"); err != nil {
		t.Fatalf("re-enter through the shared account = %v", err)
	}
	c8Wait(t, func() bool { return delegation.terminalCount() >= 2 }, "the shared second round settlement")
	if got := delegation.admissionCount(); got != 1 {
		t.Fatalf("delegations = %d, want the one task the shared account serves", got)
	}
	if got := tool.Continuations(); got != shared {
		t.Fatal("the sharing tool reports another continuation account")
	}
}

// TestContinuationSettlementErrorKeepsInputOwed keeps the input owed and releases the slot after settlement failure.
func TestContinuationSettlementErrorKeepsInputOwed(t *testing.T) {
	ctx := context.Background()
	delegation := &c8Delegation{}
	tool, table := c8Tool(t, delegation, c8PlainBuilder())
	out, err := tool.Call(c8FrameContext("call-owed"), []byte(`{"name":"reviewer","model":"model-reviewer","prompt":"p","input":"first"}`))
	if err != nil {
		t.Fatalf("call_subagent = %v", err)
	}
	receipt := out.(task.AdmissionReceipt)
	c8Wait(t, func() bool { return delegation.terminalCount() >= 1 }, "the first round settlement")
	settleErr := errors.New("the ledger refused the terminal")
	delegation.setSettleErr(settleErr)
	if err := table.Claim(receipt.TaskID); err != nil {
		t.Fatalf("claim the continuation round: %v", err)
	}
	ended := make(chan error, 1)
	if err := table.Serve(ctx, receipt.TaskID, "second", func(err error) { ended <- err }); err != nil {
		t.Fatalf("serve the failing continuation round: %v", err)
	}
	select {
	case err := <-ended:
		if !errors.Is(err, settleErr) {
			t.Fatalf("continuation settlement failure = %v, want %v", err, settleErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the failing continuation round never reported its settlement")
	}
	if err := table.Claim(receipt.TaskID); err != nil {
		t.Fatalf("the slot was not given back after the failed settlement: %v", err)
	}
	table.Abandon(receipt.TaskID)
	delegation.setSettleErr(nil)
	if err := table.Reenter(ctx, receipt.TaskID, "third"); err != nil {
		t.Fatalf("re-enter after the failure was fixed: %v", err)
	}
	c8Wait(t, func() bool { return delegation.terminalCount() >= 3 }, "the retried round settlement")
	rounds := delegation.roundsCopy()
	if len(rounds) != 3 {
		t.Fatalf("rounds served = %d, want first, failed and retried", len(rounds))
	}
	if last := rounds[2].Request; !strings.Contains(last, "second") || !strings.Contains(last, "third") {
		t.Fatalf("retried round request = %q, want the owed input ahead of the handed input", last)
	}
}

// TestContinuationSeedServesTheRecordedDeclaration seeds a round from the recorded delegated declaration and refuses unnamed ones.
func TestContinuationSeedServesTheRecordedDeclaration(t *testing.T) {
	ctx := context.Background()
	delegation := &c8Delegation{}
	builder := c8PlainBuilder()
	_, table, err := NewTool(ToolOptions{
		Parent:     &Assembly{Definition: Definition{Name: "caller", Description: "caller", Model: "model-caller"}},
		Builder:    builder,
		Delegation: delegation,
	})
	if err != nil {
		t.Fatalf("construct the delegated tool: %v", err)
	}
	declaration, err := encodeDelegatedDeclaration(&Assembly{
		Definition:  Definition{Name: "reviewer", Model: "model-reviewer"},
		Instruction: "review under the recorded instruction",
	})
	if err != nil {
		t.Fatalf("encode the declaration: %v", err)
	}
	session := DelegatedSiteSession("session-caller", "call-after-restart")
	if err := table.Seed("task-after-restart", declaration, session, builder); err != nil {
		t.Fatalf("seed the continuation = %v", err)
	}
	if !table.Served("task-after-restart") {
		t.Fatal("the seeded task is not reported as served")
	}
	if err := table.Seed("task-after-restart", declaration, session, builder); err != nil {
		t.Fatalf("repeat the seed = %v", err)
	}
	if err := table.Reenter(ctx, "task-after-restart", "the body after the restart"); err != nil {
		t.Fatalf("serve the recorded round = %v", err)
	}
	c8Wait(t, func() bool { return delegation.terminalCount() >= 1 }, "the seeded round settlement")
	rounds := delegation.roundsCopy()
	if len(rounds) != 1 {
		t.Fatalf("rounds served after seed = %d, want 1", len(rounds))
	}
	served := rounds[0]
	wantSite := event.Address{AgentID: "reviewer", SessionID: session}
	if served.Site != wantSite {
		t.Fatalf("served site = %+v, want %+v", served.Site, wantSite)
	}
	if served.Instruction != "review under the recorded instruction" {
		t.Fatalf("served instruction = %q, want the recorded instruction", served.Instruction)
	}
	if served.Request != "the body after the restart" {
		t.Fatalf("served request = %q, want the re-entry input", served.Request)
	}
	if served.Binding.Model == nil {
		t.Fatal("served binding carries no model, want the one the builder resolved")
	}
	unnamed, err := encodeDelegatedDeclaration(&Assembly{Definition: Definition{Model: "model-reviewer"}})
	if err != nil {
		t.Fatalf("encode the unnamed declaration: %v", err)
	}
	if err := table.Seed("task-unnamed", unnamed, session, builder); !errors.Is(err, errDeclarationMissing) {
		t.Fatalf("seed of an unnamed declaration = %v, want %v", err, errDeclarationMissing)
	}
	if table.Served("task-unnamed") {
		t.Fatal("the unnamed declaration left a served continuation")
	}
}
