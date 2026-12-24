// call_subagent is the model-visible face of one explicit sub-agent delegation:
// a call validates the static target allowlist and delegation cycle guards,
// admits the turn as a task, and answers with its admission receipt.
package subagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"

	trpclog "trpc.group/trpc-go/trpc-agent-go/log"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// ToolName is the tool name the declaration and the configuration reference share.
const ToolName = "call_subagent"

// CallSubagentRef is the reference resolving onto the call_subagent tool.
const CallSubagentRef = ToolName

// deniedMarker heads every refusal the tool answers with.
const deniedMarker = "[call_subagent_denied]"

// ErrDelegationMissing reports a tool constructed with no delegation face.
var ErrDelegationMissing = errors.New("call_subagent: no delegation face is attached")

// ErrPipelineMissing reports a delegated round asked for from a delegation face that
// carries no resident-instance face: nothing would run the round the call admitted.
var ErrPipelineMissing = errors.New("call_subagent: the delegation face carries no resident instance")

// ErrAddressIncomplete reports a call whose frame names no complete agent session.
var ErrAddressIncomplete = errors.New("call_subagent: the call frame names no complete session")

// ErrArguments reports arguments the declaration does not name.
var ErrArguments = errors.New("call_subagent: the arguments do not match the declaration")

// ErrToolClosed reports a delegation call refused because the tool was closed or
// its lifecycle was cancelled.
var ErrToolClosed = errors.New("subagent: the delegation tool is closed")

// errDelegationAbandoned reports a settlement attempt rejected after close timed out.
var errDelegationAbandoned = errors.New("subagent: delegation lifecycle abandoned after close timeout")

// settlementFailure pairs one delegated task whose terminal settlement write
// failed with the cause the settlement returned.
type settlementFailure struct {
	taskID event.TaskID
	err    error
}

// Delegation is the task face one sub-agent call is admitted through: the admission that
// answers the caller with a receipt, and the terminal report of that same task once the
// delegated turn ends.
//
// 红线清单（2 条）：
// MUST answer the caller with the admission receipt and report the terminal as a notice of the same task
// MUST NOT create a private writable history for the delegated turn, nor replace a notice identity with the fact it points at
type Delegation interface {
	// Delegate admits one sub-agent call as a task and reports its admission receipt.
	Delegate(ctx context.Context, req agent.Delegation) (task.AdmissionReceipt, error)
	// Complete reports the terminal of one admitted call, so its notification carries
	// the outcome to the session that issued the call.
	Complete(ctx context.Context, taskID event.TaskID, status task.Status, fact event.EventID) (task.Notice, error)
}

// ResultDelegation is the optional extension of the delegation face that carries the
// settled result body into the terminal notification: a delegation that implements it
// is asked for the body the delegated turn produced, and one that does not is settled
// exactly as before. The body is what the consumer of a task nobody drives reads.
type ResultDelegation interface {
	// CompleteWithResult reports the terminal of one admitted call beside the result
	// body the delegated turn produced.
	CompleteWithResult(ctx context.Context, taskID event.TaskID, status task.Status, fact event.EventID, text string) (task.Notice, error)
}

// delegatedPipeline is the resident-instance face a delegation ledger carries when the
// turns it admits run on the instances of their own execution sites: one round is handed
// to the site's resident instance and answered by the segment that consumed its input.
//
// 红线清单（2 条）：
// MUST run the round on the resident instance of the execution site the call names
// MUST NOT admit a second task of its own, nor settle the task this tool admitted
type delegatedPipeline interface {
	// Submit hands one round to the resident instance of its execution site and
	// reports the terminal it ended at beside the body it produced.
	Submit(ctx context.Context, in agent.DelegatedInput) (agent.DelegatedAnswer, error)
}

// startedPipeline is the optional extension of the delegated pipeline that reports the first
// commit of a round before the round ends: the pipeline hears its own input land, so a caller
// that answers a delivery receipt answers it for a body that arrived instead of for a round it
// merely handed over. A pipeline that does not carry the extension is read through Submit
// alone, and the caller's receipt is then answered when the round ends instead.
type startedPipeline interface {
	// SubmitBeside hands one round to the resident instance of its execution site and
	// reports the round's first commit to started.
	SubmitBeside(ctx context.Context, in agent.DelegatedInput, started func(error)) (agent.DelegatedAnswer, error)
}

var (
	_ Delegation        = (*agent.Delegator)(nil)
	_ ResultDelegation  = (*agent.Delegator)(nil)
	_ delegatedPipeline = (*agent.Delegator)(nil)
	_ startedPipeline   = (*agent.Delegator)(nil)
)

// ToolOptions is what the composition root fixes when it registers the tool: the
// parent assembly whose static tools allowlist governs delegation, optional
// declared target assemblies, optional static delegation graph, the builder, and
// the delegation face.
type ToolOptions struct {
	// Parent is the caller assembly whose static tools list authorizes delegation
	// targets and supplies fallback defaults when Targets is unset.
	Parent *Assembly
	// Targets maps static authorized target names to their declared assemblies.
	// When non-empty, delegated names must exist in both Parent.Tools and Targets,
	// and undeclared fields inherit the matched target assembly.
	Targets map[string]*Assembly
	// DelegationGraph is the optional static delegation graph validated for cycles
	// at construction time alongside edges derived from Parent and Targets.
	DelegationGraph map[string][]string
	// Builder turns one assembly into the live agent the delegated turn runs on.
	Builder Builder
	// Delegation is the task face the call is admitted through.
	Delegation Delegation
	// Lifecycle is the parent context of every delegated round of this tool: its
	// cancellation cancels the rounds, and nil leaves the tool with its own
	// background lifetime closed by Close.
	Lifecycle context.Context
	// OnSettlementError observes one delegated settlement write that failed.
	OnSettlementError func(event.TaskID, error)
}

// Tool is the call_subagent tool enforcing static target allowlist and
// delegation cycle guards over explicit sub-agent calls.
type Tool struct {
	parent  *Assembly
	targets map[string]*Assembly
	builder Builder
	faces   delegationFaces
}

// delegationFaces is what every delegating tool of this package admits a turn through:
// the task face a round is admitted and settled through beside the lifecycle that
// cancels and tracks the delegated goroutines of that round.
type delegationFaces struct {
	delegation Delegation
	lifecycle  *delegationLifecycle
}

// newDelegationFaces builds the shared delegation faces of one tool over the
// lifecycle parent and optional settlement observer.
func newDelegationFaces(delegation Delegation, parent context.Context, onSettlementError func(event.TaskID, error)) delegationFaces {
	return delegationFaces{
		delegation: delegation,
		lifecycle:  newDelegationLifecycle(parent, onSettlementError),
	}
}

// delegationLifecycle bounds the delegated goroutines of one tool: Close refuses
// new delegations, cancels the in-flight rounds and waits for the tracked goroutines
// inside its budget, while the parent context cancels every round when it ends.
type delegationLifecycle struct {
	mu                sync.Mutex
	ctx               context.Context
	cancel            context.CancelFunc
	settleCtx         context.Context
	settleCancel      context.CancelFunc
	closed            bool
	abandoned         bool
	wg                sync.WaitGroup
	onSettlementError func(event.TaskID, error)
	settlementErrors  []settlementFailure
}

// newDelegationLifecycle returns the lifecycle of one tool over the parent context.
func newDelegationLifecycle(parent context.Context, onSettlementError func(event.TaskID, error)) *delegationLifecycle {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	settleCtx, settleCancel := context.WithCancel(context.Background())
	return &delegationLifecycle{
		ctx:               ctx,
		cancel:            cancel,
		settleCtx:         settleCtx,
		settleCancel:      settleCancel,
		onSettlementError: onSettlementError,
	}
}

// accepting reports whether the lifecycle admits a new delegation.
func (l *delegationLifecycle) accepting() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.ctx.Err() != nil {
		return ErrToolClosed
	}
	return nil
}

// begin reserves one tracked delegated goroutine and returns the context it runs
// under beside the release that marks the goroutine done.
func (l *delegationLifecycle) begin(callCtx context.Context) (context.Context, func(), error) {
	if l == nil {
		if callCtx == nil {
			callCtx = context.Background()
		}
		return callCtx, func() {}, nil
	}
	l.mu.Lock()
	if l.closed || l.ctx.Err() != nil {
		l.mu.Unlock()
		return nil, nil, ErrToolClosed
	}
	l.wg.Add(1)
	l.mu.Unlock()
	if callCtx == nil {
		callCtx = context.Background()
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(callCtx))
	stop := context.AfterFunc(l.ctx, cancel)
	var once sync.Once
	release := func() {
		once.Do(func() {
			stop()
			cancel()
			l.wg.Done()
		})
	}
	return runCtx, release, nil
}

// close refuses new delegations, cancels the lifecycle context and waits for every
// tracked delegated goroutine inside the ctx budget, cancelling the settlement fence
// on drain or timeout and returning the wait error beside every recorded settlement failure.
func (l *delegationLifecycle) close(ctx context.Context) error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
	l.cancel()
	if ctx == nil {
		ctx = context.Background()
	}
	done := make(chan struct{})
	go func() {
		l.wg.Wait()
		close(done)
	}()
	var errs []error
	select {
	case <-done:
		l.mu.Lock()
		if l.settleCancel != nil {
			l.settleCancel()
		}
		l.mu.Unlock()
	case <-ctx.Done():
		l.mu.Lock()
		l.abandoned = true
		if l.settleCancel != nil {
			l.settleCancel()
		}
		l.mu.Unlock()
		errs = append(errs, fmt.Errorf("subagent: close timed out waiting for in-flight delegated rounds: %w", ctx.Err()))
	}
	l.mu.Lock()
	for _, failure := range l.settlementErrors {
		errs = append(errs, fmt.Errorf("subagent: settlement of delegated task %s failed: %w", failure.taskID, failure.err))
	}
	l.mu.Unlock()
	return errors.Join(errs...)
}

// beginSettlement derives a bounded settlement context under the lifecycle fence,
// refusing settlement once a timed-out close has abandoned the lifecycle.
func (l *delegationLifecycle) beginSettlement(ctx context.Context) (context.Context, context.CancelFunc, error) {
	if l == nil {
		if ctx == nil || ctx.Err() != nil {
			settleCtx, cancel := context.WithTimeout(context.Background(), delegationSettleTimeout)
			return settleCtx, cancel, nil
		}
		return ctx, func() {}, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.abandoned {
		return nil, nil, errDelegationAbandoned
	}
	base := l.settleCtx
	if base == nil {
		base = context.Background()
	}
	if base.Err() != nil {
		return nil, nil, errDelegationAbandoned
	}
	settleCtx, cancel := context.WithTimeout(base, delegationSettleTimeout)
	return settleCtx, cancel, nil
}

// isAbandoned reports whether a bounded close returned before this lifecycle's
// tracked rounds drained.
func (l *delegationLifecycle) isAbandoned() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.abandoned
}

// recordSettlementError reports one failed settlement write through the log and
// observer and keeps the failure readable on Close.
func (l *delegationLifecycle) recordSettlementError(taskID event.TaskID, err error) {
	if err == nil {
		return
	}
	if l == nil {
		reportDelegatedFailure(taskID, err)
		return
	}
	l.mu.Lock()
	l.settlementErrors = append(l.settlementErrors, settlementFailure{taskID: taskID, err: err})
	observer := l.onSettlementError
	l.mu.Unlock()
	reportDelegatedFailure(taskID, err)
	if observer != nil {
		observer(taskID, err)
	}
}

// The tool satisfies the native callable tool port.
var _ trpctool.CallableTool = (*Tool)(nil)

// NewTool returns the call_subagent tool after cloning static guards and
// validating the static delegation graph for cycles.
func NewTool(opts ToolOptions) (*Tool, error) {
	if opts.Delegation == nil {
		return nil, ErrDelegationMissing
	}
	parent := cloneAssembly(opts.Parent)
	var targets map[string]*Assembly
	if len(opts.Targets) > 0 {
		targets = make(map[string]*Assembly, len(opts.Targets))
		for rawName, asm := range opts.Targets {
			name := strings.TrimSpace(rawName)
			if name == "" {
				continue
			}
			targets[name] = cloneAssembly(asm)
		}
	}
	graph := buildStaticDelegationGraph(parent, targets, opts.DelegationGraph)
	if err := ValidateDelegationGraph(graph); err != nil {
		return nil, err
	}
	return &Tool{
		parent:  parent,
		targets: targets,
		builder: opts.Builder,
		faces:   newDelegationFaces(opts.Delegation, opts.Lifecycle, opts.OnSettlementError),
	}, nil
}

// Close refuses new delegations, cancels every in-flight delegated round and waits
// for the tracked rounds inside the ctx budget.
func (t *Tool) Close(ctx context.Context) error {
	if t == nil || t.faces.lifecycle == nil {
		return nil
	}
	return t.faces.lifecycle.close(ctx)
}

// Declaration implements the native callable tool port using only explicit
// parameters constrained by the parent static allowlist and cycle guards.
func (t *Tool) Declaration() *trpctool.Declaration {
	return &trpctool.Declaration{
		Name: ToolName,
		Description: "delegate one sub-agent call as an asynchronous task and answer with its admission receipt: " +
			"the receipt is a bare ok; the terminal of that task arrives as a notification in a follow-up turn of this session. " +
			"only explicit parameters (name/description/prompt/model/skills/tools/mcp and optional sampling temperature/thinking_enabled/reasoning_effort) are accepted; " +
			"name must appear in the parent static tools allowlist, delegation cycles are rejected, and prompt is strictly literal instruction text with no disk reads. " +
			"passing [] for tools grants zero tools; undeclared fields inherit the resolved target or parent defaults, and undeclared sampling is omitted. " +
			"a call may declare a structured handoff beside the request: the intent it serves, the acceptance constraints its result is held to, " +
			"the decisions it may not take on its own and the stored facts it starts from, while its grants are the tool, skill and MCP references the assembled sub-agent declares. " +
			"every refusal - an unknown field, an unauthorized target, a delegation cycle, a missing name, an unresolvable model or reference list, a refused delegation, " +
			"a handoff naming no intent or no acceptance constraint - " +
			"answers " + deniedMarker + " beside no task.",
		InputSchema: &trpctool.Schema{
			Type: "object",
			Properties: map[string]*trpctool.Schema{
				"name": {
					Type:        "string",
					Description: "the authorized sub-agent name listed in the parent static tools allowlist",
				},
				"description": {
					Type:        "string",
					Description: "what the sub-agent does",
				},
				"prompt": {
					Type:        "string",
					Description: "the literal instruction text of the sub-agent; never read as a file path",
				},
				"model": {
					Type:        "string",
					Description: "the model reference the sub-agent runs on",
				},
				"skills": {
					Type:        "array",
					Items:       &trpctool.Schema{Type: "string"},
					Description: "the skill references the sub-agent may load",
				},
				"tools": {
					Type:        "array",
					Items:       &trpctool.Schema{Type: "string"},
					Description: "the tool references the sub-agent may call; passing [] grants zero tools",
				},
				"mcp": {
					Type:        "array",
					Items:       &trpctool.Schema{Type: "string"},
					Description: "the MCP server references the sub-agent may use",
				},
				"input": {
					Type:        "string",
					Description: "the request the delegated turn starts from; empty runs the assembled instruction alone",
				},
				"temperature": {
					Type:        "number",
					Description: "the sampling temperature the sub-agent's model requests carry; undeclared keeps the model default",
				},
				"thinking_enabled": {
					Type:        "boolean",
					Description: "whether extended reasoning runs for the sub-agent's model requests; undeclared keeps the model default",
				},
				"reasoning_effort": {
					Type:        "string",
					Description: "the reasoning effort the sub-agent's model requests carry; undeclared keeps the model default",
				},
				"handoff": handoffSchema(),
			},
		},
	}
}

// delegationChainMerged combines the active delegation ancestor chain from the
// cross-layer task context and the package-local context in order without duplicates.
func delegationChainMerged(ctx context.Context) []string {
	taskChain := task.DelegationChainFromContext(ctx)
	localChain := delegationChainFrom(ctx)
	if len(taskChain) == 0 && len(localChain) == 0 {
		return nil
	}
	out := make([]string, 0, len(taskChain)+len(localChain))
	seen := make(map[string]bool, len(taskChain)+len(localChain))
	for _, list := range [][]string{taskChain, localChain} {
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

// checkDelegationCycle merges the active ancestor chain across context keys,
// rejects direct or multi-hop cycles, and propagates the updated chain on both keys.
func checkDelegationCycle(ctx context.Context, caller, target string) (context.Context, error) {
	merged := delegationChainMerged(ctx)
	if len(merged) > 0 {
		ctx = WithDelegationChain(ctx, merged...)
	}
	nextCaller := strings.TrimSpace(caller)
	if nextCaller != "" && slices.Contains(merged, nextCaller) {
		nextCaller = ""
	}
	nextCtx, err := checkDynamicCycle(ctx, nextCaller, target)
	if err != nil {
		return nil, err
	}
	nextChain := delegationChainFrom(nextCtx)
	if len(nextChain) > 0 {
		nextCtx = task.WithDelegationChain(nextCtx, nextChain...)
	}
	return nextCtx, nil
}

// withoutTool returns a copy of names excluding drop and CallSubagentRef.
func withoutTool(names []string, drop string) []string {
	out := make([]string, 0, len(names))
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" || name == drop || name == CallSubagentRef {
			continue
		}
		out = append(out, raw)
	}
	return out
}

// authorizeTarget verifies that targetKey is explicitly allowed by parent.Tools
// and, when Targets is configured, resolves its static target assembly.
func (t *Tool) authorizeTarget(targetKey string) (*Assembly, error) {
	if !targetAuthorized(t.parent, targetKey) {
		return nil, fmt.Errorf("%w: %q", ErrTargetUnauthorized, targetKey)
	}
	if t.targets != nil {
		targetAsm, ok := t.targets[targetKey]
		if !ok || targetAsm == nil {
			return nil, fmt.Errorf("%w: %q", ErrTargetUnauthorized, targetKey)
		}
		return targetAsm, nil
	}
	return nil, nil
}

// Call implements the native callable tool port: it validates explicit
// arguments strictly, checks the static allowlist and cycle guards, and admits
// the sub-agent as a task.
//   - refusals return a named denial text beside no task so the turn continues
//   - errors are reserved for missing call frames or malformed JSON
func (t *Tool) Call(ctx context.Context, jsonArgs []byte) (any, error) {
	frame, ok := task.CallFrameFrom(ctx)
	if !ok {
		return nil, task.ErrCallFrameMissing
	}
	if err := t.faces.lifecycle.accepting(); err != nil {
		return t.denied(err), nil
	}
	args, unknown, err := parseCallArgs(jsonArgs)
	if err != nil {
		if errors.Is(err, ErrHandoffArguments) {
			return t.denied(err), nil
		}
		return nil, err
	}
	if len(unknown) > 0 {
		return t.denied(fmt.Errorf("%w: %s", ErrArguments, joinNames(unknown))), nil
	}
	src := args.source()
	def, err := LoadDefinition(ctx, src)
	if err != nil {
		return t.denied(err), nil
	}
	targetKey := strings.TrimSpace(def.Name)
	targetAsm, err := t.authorizeTarget(targetKey)
	if err != nil {
		return t.denied(err), nil
	}
	targetID := targetNodeID(targetKey, targetAsm)
	nextCtx, err := checkDelegationCycle(ctx, string(frame.Address.AgentID), targetID)
	if err != nil {
		return t.denied(err), nil
	}
	base := t.parent
	pinnedName := targetKey
	if targetAsm != nil {
		base = targetAsm
		pinnedName = targetID
	} else if t.parent != nil {
		derived := cloneAssembly(t.parent)
		derived.Tools = withoutTool(t.parent.Tools, targetKey)
		base = derived
	}
	assembly, err := assembleWithBase(nextCtx, base, pinnedName, src)
	if err != nil {
		return t.denied(err), nil
	}
	envelope := args.envelope(assembly)
	var refs []event.EventID
	if envelope != nil {
		refs = envelope.Refs
	}
	receipt, err := t.faces.admit(nextCtx, t.builder, frame, assembly, args.Input, refs, envelope)
	if err != nil {
		return t.denied(err), nil
	}
	return receipt, nil
}

// subAddressOf reports the execution site one assembled call runs in: the address of the
// assembled sub-agent inside the session of the caller, keyed by the native call identity
// that issued it. The site is minted for the delegated turn itself, so the turn runs in a
// place of its own rather than in the caller's site, while the notification of its task
// returns to the caller that issued the call.
func subAddressOf(caller event.Address, assembly *Assembly, callID string) event.Address {
	agentID := event.AgentID(assembly.Name)
	if agentID == "" {
		agentID = caller.AgentID
	}
	return event.Address{
		AgentID:   agentID,
		SessionID: DelegatedSiteSession(caller.SessionID, callID),
	}
}

// DelegatedSiteSession reports the session of the execution site one delegated
// call runs in: the caller session the call was issued from beside the native
// call identity the site was minted for. The identity is the frozen one the tool
// mints the site under, never a stamp of the round.
func DelegatedSiteSession(caller event.SessionID, callID string) event.SessionID {
	if caller == "" || callID == "" {
		return ""
	}
	return event.SessionID(string(caller) + "#sub:" + callID)
}

// admit hands one assembled call to the delegation face: the call is admitted under the
// identity of the decision that issued it, at the execution site minted for the delegated
// turn beside the caller it reports back to, and a fresh admission starts the delegated
// turn beside the receipt it already returned, carrying the source refs the call handed
// over.
//
// The structured handoff the call declared is held to Validate here — the quality gate of
// the call parameters, before any admission side effect — and is never threaded into the
// round: what the round carries is the material the source refs resolve to, committed as
// the material facts of the site's input batch.
func (d delegationFaces) admit(ctx context.Context, builder Builder, frame task.CallFrame, assembly *Assembly, input string, refs []event.EventID, handoff *agent.HandoffEnvelope) (task.AdmissionReceipt, error) {
	if handoff != nil {
		if err := handoff.Validate(); err != nil {
			return task.AdmissionReceipt{}, err
		}
	}
	if !frame.Address.IsComplete() {
		return task.AdmissionReceipt{}, ErrAddressIncomplete
	}
	site := subAddressOf(frame.Address, assembly, frame.Identity.CallID)
	if !site.IsComplete() {
		return task.AdmissionReceipt{}, ErrAddressIncomplete
	}
	runCtx, release, err := d.lifecycle.begin(ctx)
	if err != nil {
		return task.AdmissionReceipt{}, err
	}
	spawned := false
	defer func() {
		if !spawned {
			release()
		}
	}()
	bound, err := builder.Bind(runCtx, assembly)
	if err != nil {
		return task.AdmissionReceipt{}, err
	}
	receipt, err := d.delegation.Delegate(runCtx, agent.Delegation{
		InvocationID:  frame.Identity.InvocationID,
		DecisionID:    frame.Identity.DecisionID,
		CallID:        frame.Identity.CallID,
		Sites:         agent.DelegationSites{Target: site, Issuer: frame.Address},
		TriggerSource: event.LineageDelegation,
	})
	if err != nil {
		closeFace(bound.Set)
		return receipt, err
	}
	if !receipt.Accepted {
		closeFace(bound.Set)
		return receipt, agent.ErrDelegationAdmissionRefused
	}
	if receipt.Kind != task.AdmissionFresh {
		closeFace(bound.Set)
		return receipt, nil
	}
	spawned = true
	go func() {
		defer release()
		_ = d.serve(runCtx, builder, receipt.TaskID, assembly, site, &bound, input, refs)
	}()
	return receipt, nil
}

// delegationSettleTimeout bounds the detached settlement write of a round whose
// lifecycle context was cancelled while the round ran.
const delegationSettleTimeout = 2 * time.Second

// serve runs the delegated turn of one fresh admission at its own execution site and
// reports its terminal: a turn that ends settles its task and one that fails reports the
// failure. A settle the ledger refuses leaves the task where it is rather than inventing
// an outcome. Every score is recorded on the lifecycle beside the log line, so a
// settlement failure reaches the observer and Close beside the caller's log.
func (d delegationFaces) serve(ctx context.Context, builder Builder, taskID event.TaskID, assembly *Assembly, site event.Address, bound *state.AgentBinding, input string, refs []event.EventID) error {
	status, body := d.runRound(ctx, builder, assembly, site, bound, input, refs, nil)
	settleCtx, cancel, err := d.lifecycle.beginSettlement(ctx)
	if err != nil {
		return fmt.Errorf("subagent: task %s settlement skipped after close timeout", taskID)
	}
	defer cancel()
	if err := d.completeDelegation(settleCtx, taskID, status, body); err != nil {
		if d.lifecycle.isAbandoned() && settleCtx.Err() != nil {
			return fmt.Errorf("subagent: task %s settlement cancelled after close timeout: %w", taskID, err)
		}
		wrapped := fmt.Errorf("subagent: settle delegated task %s: %w", taskID, err)
		d.lifecycle.recordSettlementError(taskID, wrapped)
		return wrapped
	}
	return nil
}

// reportDelegatedFailure reports one background delegated round whose task
// settlement failed, at ERROR beside the named cause: a settlement write is the
// record the caller's task account answers from, so a failure that reaches no
// caller is never dropped in silence.
func reportDelegatedFailure(taskID event.TaskID, err error) {
	logger := trpclog.Default
	if logger == nil {
		return
	}
	defer func() { _ = recover() }()
	logger.Errorf("tagent: the settlement of delegated task %s failed: %v", taskID, err)
}

// runRound serves one round of one delegated task at the execution site the call minted
// for it and reports the terminal it ended at beside the body it produced: the round is
// handed to the resident instance of that site on the binding the assembly resolves, so
// the turn runs on the site's own loop and never as a drive of this goroutine. The source
// refs are resolved here into the materials the round hands over: the framework reads each
// committed fact the reference names and the delegated input carries those projections to
// the site, while the structured handoff stays a boundary concern of the admission.
//
// A round that cannot run reports the cause it could not run for as its body, so the
// settle notice of the task names what refused it instead of carrying an empty failure a
// reader would have to attribute on its own. started hears the round's first commit when the
// caller handed one over and the cause a round never reached that commit for: the pipeline
// that reports its own start is read through its extension, and one that does not is read
// through Submit alone and reports the start when the round returns. Every path reports
// exactly once, so the caller waiting on the report is never left waiting on a round that
// already failed.
func (d delegationFaces) runRound(ctx context.Context, builder Builder, assembly *Assembly, site event.Address, preset *state.AgentBinding, input string, refs []event.EventID, started func(error)) (task.Status, string) {
	report := roundStart(started)
	pipeline, ok := d.delegation.(delegatedPipeline)
	if !ok {
		report(ErrPipelineMissing)
		return task.StatusFailed, ErrPipelineMissing.Error()
	}
	var bound state.AgentBinding
	if preset != nil {
		bound = *preset
	} else {
		resolved, err := builder.Bind(ctx, assembly)
		if err != nil {
			report(err)
			return task.StatusFailed, named(err)
		}
		bound = resolved
	}
	defer closeFace(bound.Set)
	in := agent.DelegatedInput{
		Site:        site,
		Binding:     bound,
		Instruction: assembly.Instruction,
		Request:     input,
		Materials:   materialsOf(ctx, builder.Facts, refs),
		Ancestors:   delegationChainMerged(ctx),
	}
	var answer agent.DelegatedAnswer
	var err error
	if beside, carries := d.delegation.(startedPipeline); carries && started != nil {
		answer, err = beside.SubmitBeside(ctx, in, report)
	} else {
		answer, err = pipeline.Submit(ctx, in)
	}
	if err != nil {
		report(err)
		return task.StatusFailed, named(err)
	}
	report(nil)
	if answer.Status == task.StatusFailed && answer.Failure != "" {
		return answer.Status, answer.Failure
	}
	return answer.Status, answer.Body
}

// materialsOf resolves the source references one delegated call handed over into the
// committed facts they name, in the call's own order and once per source: the framework
// resolves the material and the consuming agent stays unaware. A reference the reader
// cannot answer — an identity the run did not commit, or a builder beside no reader — is
// noise a hallucination produced and simply does not materialize, so no failure is
// surfaced for it and the round still runs.
func materialsOf(ctx context.Context, read FactReader, refs []event.EventID) []event.Event {
	if read == nil || len(refs) == 0 {
		return nil
	}
	seen := make(map[event.EventID]bool, len(refs))
	materials := make([]event.Event, 0, len(refs))
	for _, ref := range refs {
		if ref == "" || seen[ref] {
			continue
		}
		seen[ref] = true
		fact, err := read(ctx, ref)
		if err != nil || fact.Key == "" {
			continue
		}
		materials = append(materials, fact)
	}
	return materials
}

// roundStart reports one round's first commit at most once, and reports nothing for a caller
// that reads only the round's terminal. The once is what keeps the two reports of a round —
// the pipeline's own start and this face's answer — from being two answers to one question.
func roundStart(started func(error)) func(error) {
	if started == nil {
		return func(error) {}
	}
	var once sync.Once
	return func(err error) {
		once.Do(func() { started(err) })
	}
}

// completeDelegation reports the terminal of one delegated round beside the body it
// produced: a delegation that carries result material is asked for it, and one that
// does not is settled through Complete alone. The refusal is returned so the caller
// records that the outcome it produced was not persisted.
func (d delegationFaces) completeDelegation(ctx context.Context, taskID event.TaskID, status task.Status, body string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("subagent: settle task %s: %w", taskID, err)
	}
	if result, ok := d.delegation.(ResultDelegation); ok {
		if _, err := result.CompleteWithResult(ctx, taskID, status, "", body); err != nil {
			return fmt.Errorf("subagent: settle task %s: %w", taskID, err)
		}
		return nil
	}
	if _, err := d.delegation.Complete(ctx, taskID, status, ""); err != nil {
		return fmt.Errorf("subagent: settle task %s: %w", taskID, err)
	}
	return nil
}

// denied renders one refusal as result text: the named case beside the source, field and
// reason it carries, and the statement that no task was admitted.
func (t *Tool) denied(reason error) string {
	return fmt.Sprintf("%s %s; no task was admitted", deniedMarker, named(reason))
}

// closeFace releases the tool-set connection one binding opened for the round it served:
// the MCP face a delegated binding resolved stays open exactly as long as the round that
// carries it, so the round that opened it closes it and no connection outlives its call.
func closeFace(set trpctool.ToolSet) {
	if set == nil {
		return
	}
	_ = set.Close()
}

// named renders one refusal with the kind it wraps, so the text names the case and not
// only the place it was refused at.
func named(reason error) string {
	text := reason.Error()
	kind := errors.Unwrap(reason)
	if kind == nil || strings.Contains(text, kind.Error()) {
		return text
	}
	return text + " (" + kind.Error() + ")"
}

// callArgs is the declared argument shape one call carries.
type callArgs struct {
	// Name names the authorized sub-agent.
	Name string `json:"name"`
	// Description describes the sub-agent.
	Description string `json:"description"`
	// Model names the model the sub-agent runs on.
	Model string `json:"model"`
	// Prompt carries the literal instruction text of the sub-agent.
	Prompt string `json:"prompt"`
	// Skills lists the skill references of the call.
	Skills []string `json:"skills"`
	// Tools lists the tool references of the call.
	Tools []string `json:"tools"`
	// MCP lists the MCP server references of the call.
	MCP []string `json:"mcp"`
	// Temperature is the sampling temperature the sub-agent's requests carry.
	Temperature *float64 `json:"temperature"`
	// ThinkingEnabled is the thinking switch the sub-agent's requests carry.
	ThinkingEnabled *bool `json:"thinking_enabled"`
	// ReasoningEffort is the reasoning effort the sub-agent's requests carry.
	ReasoningEffort string `json:"reasoning_effort"`
	// Input is the request the delegated turn starts from.
	Input string `json:"input"`
	// Handoff is the structured handoff the call declares beside that request; nil
	// when the call declares none.
	Handoff *handoffArgs `json:"handoff"`
}

// callArgFields is the closed argument key set the declaration names.
var callArgFields = map[string]bool{
	"name":             true,
	"description":      true,
	"model":            true,
	"prompt":           true,
	"skills":           true,
	"tools":            true,
	"mcp":              true,
	"temperature":      true,
	"thinking_enabled": true,
	"reasoning_effort": true,
	"input":            true,
	"handoff":          true,
}

// source returns the explicit assembly source carried by the call.
func (a callArgs) source() Source {
	return Source{Explicit: a.explicit()}
}

// explicit reports the parameter set the call declares, or nil when it declares none.
func (a callArgs) explicit() *Definition {
	if a.Name == "" && a.Description == "" && a.Model == "" && a.Prompt == "" &&
		a.Skills == nil && a.Tools == nil && a.MCP == nil &&
		a.Temperature == nil && a.ThinkingEnabled == nil && a.ReasoningEffort == "" {
		return nil
	}
	return &Definition{
		Name:            a.Name,
		Description:     a.Description,
		Model:           a.Model,
		Prompt:          a.Prompt,
		Skills:          a.Skills,
		Tools:           a.Tools,
		MCP:             a.MCP,
		Temperature:     a.Temperature,
		ThinkingEnabled: a.ThinkingEnabled,
		ReasoningEffort: a.ReasoningEffort,
	}
}

// parseCallArgs strictly decodes declared call arguments, reporting any unknown
// keys and rejecting trailing JSON values.
func parseCallArgs(jsonArgs []byte) (callArgs, []string, error) {
	var probe map[string]json.RawMessage
	probeDec := json.NewDecoder(bytes.NewReader(jsonArgs))
	if err := probeDec.Decode(&probe); err != nil {
		return callArgs{}, nil, fmt.Errorf("call_subagent: malformed arguments: %w", err)
	}
	var trailing any
	if err := probeDec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return callArgs{}, nil, fmt.Errorf("call_subagent: malformed arguments: unexpected trailing JSON value")
		}
		return callArgs{}, nil, fmt.Errorf("call_subagent: malformed arguments: %w", err)
	}
	unknown := make([]string, 0, len(probe))
	for key := range probe {
		if !callArgFields[key] {
			unknown = append(unknown, key)
		}
	}
	sort.Strings(unknown)
	if len(unknown) > 0 {
		return callArgs{}, unknown, nil
	}
	if raw, ok := probe["handoff"]; ok && string(bytes.TrimSpace(raw)) != "null" {
		if err := checkHandoffKeys(raw); err != nil {
			return callArgs{}, nil, err
		}
	}
	var args callArgs
	dec := json.NewDecoder(bytes.NewReader(jsonArgs))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return callArgs{}, nil, fmt.Errorf("call_subagent: malformed arguments: %w", err)
	}
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return callArgs{}, nil, fmt.Errorf("call_subagent: malformed arguments: unexpected trailing JSON value")
		}
		return callArgs{}, nil, fmt.Errorf("call_subagent: malformed arguments: %w", err)
	}
	return args, nil, nil
}

// joinNames renders one name list for a refusal, in its declared order.
func joinNames(names []string) string {
	out := ""
	for i, name := range names {
		if i > 0 {
			out += ", "
		}
		out += "'" + name + "'"
	}
	return out
}
