package assembly

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/features/evolution/meditation"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/resources/prompts"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/compress"
	"github.com/SpellingDragon/tagent/runtime/query"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
	mcpgw "github.com/SpellingDragon/tagent/tool/mcp"
)

// eventFormat names the committed event body schema.
const eventFormat = "tagent.event.v1"

// runEventCacheLimit bounds the in-process event cache so long runs stay memory bounded.
const runEventCacheLimit = 4096

// moduleEnv builds the base runtime directories handed to plugin modules at startup.
func (r *Run) moduleEnv(agentID event.AgentID) plugin.ModuleEnv {
	promptDir := r.workDir
	if r.decl != nil && r.decl.PromptDir != "" {
		promptDir = r.decl.PromptDir
	}
	return plugin.ModuleEnv{
		AgentID:   agentID,
		WorkDir:   r.workDir,
		PromptDir: promptDir,
	}
}

// foldWindowOf returns the declared fold window for one agent when context_window is positive.
func (r *Run) foldWindowOf(agentID event.AgentID) (compress.FoldWindow, bool) {
	if r == nil || r.decl == nil {
		return compress.FoldWindow{}, false
	}
	spec, ok := specOf(r.decl, agentID)
	if !ok || spec.ContextWindow <= 0 {
		return compress.FoldWindow{}, false
	}
	threshold := spec.CompressThreshold
	if threshold <= 0 {
		threshold = config.DefaultCompressThreshold
	}
	keep := spec.KeepRecentTasks
	if keep <= 0 {
		keep = config.DefaultKeepRecentTasks
	}
	return compress.FoldWindow{
		ContextWindow:     spec.ContextWindow,
		CompressThreshold: threshold,
		KeepRecentTasks:   keep,
	}, true
}

// meditationPortsOf builds the host-authorized ports bound to one exact agent identity.
func (r *Run) meditationPortsOf(agentID event.AgentID) (meditation.AgentPorts, bool) {
	if r == nil || r.decl == nil {
		return meditation.AgentPorts{}, false
	}
	spec, ok := specOf(r.decl, agentID)
	if !ok {
		return meditation.AgentPorts{}, false
	}
	namespaces := memory.PartitionsOf(spec.ID, spec.Memory.ReadNamespaces)
	allowedAgents := make(map[event.AgentID]bool, len(namespaces))
	for _, ns := range namespaces {
		allowedAgents[event.AgentID(ns)] = true
	}
	return meditation.AgentPorts{
		ReadNamespaces: namespaces,
		Facts:          &meditationFacts{run: r, allowedAgents: allowedAgents},
		Sessions:       r,
		CommitFact:     r.commitFactForModule,
		InjectInput:    r.injectInputForModule,
		Lifecycle:      r.ctx,
		Ready:          r.ready,
	}, true
}

// meditationFacts adapts the run's fact store and read index to meditation.ObservedFacts.
type meditationFacts struct {
	run           *Run
	allowedAgents map[event.AgentID]bool
}

// QueryEvents scans only the authorized agent identities and partitions requested by opts.
func (m *meditationFacts) QueryEvents(ctx context.Context, opts memory.QueryOptions) ([]memory.EventReference, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	if m == nil || m.run == nil || m.run.store == nil {
		return nil, ErrHostStorageMissing
	}
	partitions := opts.ResolvePartitions()
	if len(partitions) == 0 {
		return []memory.EventReference{}, nil
	}
	allowed := make(map[int]bool, len(partitions))
	for _, part := range partitions {
		allowed[part] = true
	}
	keyword := strings.ToLower(strings.TrimSpace(opts.Keyword))
	matched := make([]memory.EventReference, 0)
	for _, addr := range m.run.trackedAddresses(ctx) {
		if !m.allowedAgents[addr.AgentID] {
			continue
		}
		partID := memory.PartitionIDFromName(string(addr.AgentID))
		if !allowed[partID] {
			continue
		}
		records, err := m.run.store.Scan(ctx, durable.ScanQuery{Scope: durable.Session(addr)})
		if err != nil {
			return nil, err
		}
		for _, rec := range records {
			if rec.Header.Type == event.TypeCheckpoint {
				continue
			}
			ref := memory.EventReference{
				Key:         rec.Header.ID,
				PartitionID: partID,
				Type:        rec.Header.Type,
				Summary:     rec.Header.Summary,
				Timestamp:   rec.Header.Timestamp.UnixMilli(),
			}
			if !opts.MatchesReference(ref) {
				continue
			}
			if keyword != "" {
				haystack := strings.ToLower(ref.Summary)
				if !strings.Contains(haystack, keyword) {
					if evt, ok := eventOfRecord(rec); !ok || !strings.Contains(strings.ToLower(evt.Message.Content), keyword) {
						continue
					}
				}
			}
			matched = append(matched, ref)
		}
	}
	return opts.OrderAndPage(matched), nil
}

// CommittedFact returns the committed event for id when owned by an authorized agent.
func (m *meditationFacts) CommittedFact(ctx context.Context, id event.EventID) (event.Event, error) {
	if m == nil || m.run == nil {
		return event.Event{}, ErrHostClosed
	}
	evt, err := m.run.CommittedEvent(ctx, id)
	if err != nil {
		return event.Event{}, err
	}
	if evt.Owner.AgentID == "" || !m.allowedAgents[evt.Owner.AgentID] {
		return event.Event{}, fmt.Errorf("%w: %s", ErrCommittedFactMissing, id)
	}
	return evt, nil
}

// commitFactForModule commits one module-authored fact into its explicit scope.
func (r *Run) commitFactForModule(ctx context.Context, addr event.Address, evt event.Event) (event.EventID, error) {
	scope := durable.Framework()
	if addr.IsComplete() {
		scope = durable.Session(addr)
		if evt.Owner == (event.Address{}) {
			evt.Owner = addr
		}
	}
	return r.commitEvent(ctx, evt, scope)
}

// injectInputForModule commits an injected input into target and awaits its consumption.
func (r *Run) injectInputForModule(ctx context.Context, target event.Address, evt event.Event) (meditation.ReflectionReceipt, error) {
	if r == nil || r.loop == nil || r.bindings == nil || r.isClosing() {
		return meditation.ReflectionReceipt{}, ErrHostClosed
	}
	if err := ctx.Err(); err != nil {
		return meditation.ReflectionReceipt{}, err
	}
	if !target.IsComplete() {
		return meditation.ReflectionReceipt{}, ErrHostAddressMissing
	}
	if _, err := r.bindings.Get(target.AgentID); err != nil {
		return meditation.ReflectionReceipt{}, fmt.Errorf("%w: %q", ErrHostAgentUndeclared, target.AgentID)
	}
	if err := r.establish(ctx, target); err != nil {
		return meditation.ReflectionReceipt{}, err
	}
	evt.Owner = target
	evt.Source = target
	evt.Target = target
	if evt.Type == "" {
		evt.Type = event.TypeExternalInput
	}
	if evt.Timestamp.IsZero() {
		evt.Timestamp = time.Now().UTC()
	}
	if evt.InstanceID == "" {
		evt.InstanceID = r.instance
	}
	if evt.InvocationID == "" {
		evt.InvocationID = event.InvocationID(fmt.Sprintf("%s#inject-%d", target.SessionID, r.invSeq.Add(1)))
	}
	if evt.Key == "" {
		evt.Key = event.EventID(fmt.Sprintf("input-%s", evt.InvocationID))
	}
	key, err := r.commitEvent(ctx, evt, durable.Session(target))
	if err != nil {
		return meditation.ReflectionReceipt{}, err
	}
	if r.isClosing() {
		return meditation.ReflectionReceipt{Key: key, Outcome: meditation.ReflectionDeferred, At: time.Now().UTC(), Reason: "host closing"}, nil
	}
	consumer := r.loop.WakeAddress(target)
	if consumer == nil {
		return meditation.ReflectionReceipt{Key: key, Outcome: meditation.ReflectionDeferred, At: time.Now().UTC(), Reason: "host closing"}, nil
	}
	if _, err := consumer.WaitAnswer(ctx, []event.EventID{key}); err != nil {
		if r.isClosing() || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return meditation.ReflectionReceipt{Key: key, Outcome: meditation.ReflectionDeferred, At: time.Now().UTC(), Reason: err.Error()}, nil
		}
		return meditation.ReflectionReceipt{Key: key, Outcome: meditation.ReflectionDeferred, At: time.Now().UTC(), Reason: err.Error()}, err
	}
	return meditation.ReflectionReceipt{Key: key, Outcome: meditation.ReflectionConsumed, At: time.Now().UTC()}, nil
}

// delegationProxy forwards the subagent delegation face to the ledger built
// once the static binding table stands.
type delegationProxy struct {
	delegate *agent.Delegator
}

// Delegate forwards one delegation request to the ledger.
func (p *delegationProxy) Delegate(ctx context.Context, req agent.Delegation) (task.AdmissionReceipt, error) {
	if p == nil || p.delegate == nil {
		return task.AdmissionReceipt{}, agent.ErrDelegationUnwired
	}
	return p.delegate.Delegate(ctx, req)
}

// Complete forwards one terminal settlement to the ledger.
func (p *delegationProxy) Complete(ctx context.Context, taskID event.TaskID, status task.Status, fact event.EventID) (task.Notice, error) {
	if p == nil || p.delegate == nil {
		return task.Notice{}, agent.ErrDelegationUnwired
	}
	return p.delegate.Complete(ctx, taskID, status, fact)
}

// CompleteWithResult forwards one terminal settlement beside its result body.
func (p *delegationProxy) CompleteWithResult(ctx context.Context, taskID event.TaskID, status task.Status, fact event.EventID, text string) (task.Notice, error) {
	if p == nil || p.delegate == nil {
		return task.Notice{}, agent.ErrDelegationUnwired
	}
	return p.delegate.CompleteWithResult(ctx, taskID, status, fact, text)
}

// Submit forwards one delegated round to the resident loop of its execution site.
func (p *delegationProxy) Submit(ctx context.Context, in agent.DelegatedInput) (agent.DelegatedAnswer, error) {
	if p == nil || p.delegate == nil {
		return agent.DelegatedAnswer{}, agent.ErrDelegationUnwired
	}
	return p.delegate.Submit(ctx, in)
}

// SubmitBeside forwards one delegated round and reports its first commit.
func (p *delegationProxy) SubmitBeside(ctx context.Context, in agent.DelegatedInput, started func(error)) (agent.DelegatedAnswer, error) {
	if p == nil || p.delegate == nil {
		if started != nil {
			started(agent.ErrDelegationUnwired)
		}
		return agent.DelegatedAnswer{}, agent.ErrDelegationUnwired
	}
	return p.delegate.SubmitBeside(ctx, in, started)
}

// taskDelegation joins the task registry transition face with the manager's
// admission, obligation and flush faces into one DelegationTasks port.
type taskDelegation struct {
	run      *Run
	registry *task.MemoryRegistry
	manager  *task.MemoryManager
}

var _ agent.DelegationTasks = (*taskDelegation)(nil)

type taskFlushPlanKey struct{}

type stagedTaskNotice struct {
	ctx context.Context
	env task.Envelope
}

type taskFlushOutcome struct {
	outcome task.DeliveryAcceptance
	err     error
}

type taskFlushPlan struct {
	collect  bool
	pending  []stagedTaskNotice
	outcomes map[string]taskFlushOutcome
}

// Admit admits one delegated call through the task manager.
func (t *taskDelegation) Admit(ctx context.Context, spec task.Spec) (task.AdmissionReceipt, error) {
	return t.manager.Admit(ctx, spec)
}

// Advance moves one task transition through the registry commit port.
func (t *taskDelegation) Advance(ctx context.Context, taskID event.TaskID, to task.Status, mutation task.MutationID, outbox []task.Envelope) (task.CommitResult, error) {
	return t.registry.Advance(ctx, taskID, to, mutation, outbox)
}

// Obligations reports the obligations the manager still holds for one task.
func (t *taskDelegation) Obligations(ctx context.Context, taskID event.TaskID) (task.Obligations, error) {
	return t.manager.Obligations(ctx, taskID)
}

// Flush stages open notifications under the registry lock, delivers them outside that lock to preserve the durable write lock order, and replays their outcomes.
func (t *taskDelegation) Flush(ctx context.Context, taskID event.TaskID) error {
	if t.run == nil {
		return t.manager.Flush(ctx, taskID)
	}
	plan := &taskFlushPlan{collect: true}
	plannedCtx := context.WithValue(ctx, taskFlushPlanKey{}, plan)
	if err := t.manager.Flush(plannedCtx, taskID); err != nil {
		return err
	}
	if len(plan.pending) == 0 {
		return nil
	}
	plan.collect = false
	plan.outcomes = make(map[string]taskFlushOutcome, len(plan.pending))
	for _, item := range plan.pending {
		outcome, err := t.run.deliverTaskNoticeNow(item.ctx, item.env)
		plan.outcomes[item.env.Notice.FactKey()] = taskFlushOutcome{outcome: outcome, err: err}
	}
	return t.manager.Flush(plannedCtx, taskID)
}

// commitEvent lands one event through the checkpoint fenced commit channel and returns its assigned key.
func (r *Run) commitEvent(ctx context.Context, evt event.Event, scope durable.Scope) (event.EventID, error) {
	committed, err := r.commitEventRecord(ctx, evt, scope)
	if err != nil {
		return "", err
	}
	return committed.Header.ID, nil
}

// commitEventRecord appends one event once via CommitFact, remembers it for reads, and triggers outbound delivery for fresh outputs.
func (r *Run) commitEventRecord(ctx context.Context, evt event.Event, scope durable.Scope) (durable.CommittedFact, error) {
	if r == nil || r.store == nil {
		return durable.CommittedFact{}, ErrHostStorageMissing
	}
	if err := ctx.Err(); err != nil {
		return durable.CommittedFact{}, err
	}
	if evt.Key == "" {
		evt.Key = mintEventKey(evt)
	}
	if evt.Timestamp.IsZero() {
		evt.Timestamp = time.Now().UTC()
	}
	if evt.Meta == nil {
		evt.Meta = map[string]string{}
	}
	if scope.IsZero() {
		if evt.Owner.IsComplete() {
			scope = durable.Session(evt.Owner)
		} else {
			scope = durable.Framework()
		}
	}
	if err := scope.Matches(evt.Owner); err != nil {
		return durable.CommittedFact{}, err
	}
	body, err := memory.BodyFromEvent(evt, eventFormat)
	if err != nil {
		return durable.CommittedFact{}, err
	}
	encoded, err := body.Encode()
	if err != nil {
		return durable.CommittedFact{}, err
	}
	sum := sha256.Sum256(encoded)
	record := durable.FactRecord{
		Header: durable.FactHeader{
			ID:            evt.Key,
			Scope:         scope,
			Timestamp:     evt.Timestamp,
			Type:          evt.Type,
			PayloadSHA256: hex.EncodeToString(sum[:]),
			BodyLen:       int64(len(encoded)),
			Summary:       evt.Meta[event.MetaKeyEventSummary],
			Meta:          evt.Meta,
		},
		Body: encoded,
	}
	var committed durable.CommittedFact
	if r.checkpoint != nil {
		committed, err = r.checkpoint.CommitFact(ctx, record)
		if err != nil {
			return durable.CommittedFact{}, err
		}
	} else {
		results, appendErr := ledger.AppendCommitted(ctx, r.store, record)
		if appendErr != nil {
			return durable.CommittedFact{}, appendErr
		}
		if len(results) != 1 {
			return durable.CommittedFact{}, fmt.Errorf("tagent: append returned %d facts, want 1", len(results))
		}
		committed = results[0]
	}
	if addr, isSession := scope.Address(); isSession && addr.IsComplete() && !r.reflectionSessions[addr] {
		r.mu.Lock()
		if r.sites == nil {
			r.sites = map[event.Address]struct{}{}
		}
		r.sites[addr] = struct{}{}
		r.mu.Unlock()
	}
	evt.Key = committed.Header.ID
	if !committed.Header.Timestamp.IsZero() {
		evt.Timestamp = committed.Header.Timestamp
	}
	if committed.Fresh {
		r.rememberEvent(evt)
		if evt.Type == event.TypeAgentOutput {
			r.triggerDelivery(ctx, evt)
		}
	}
	return committed, nil
}

// mintEventKey derives one deterministic event identity for an event that
// arrives without a key.
func mintEventKey(evt event.Event) event.EventID {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%s|%d",
		evt.Type, evt.Owner.AgentID, evt.Owner.SessionID, evt.Message.Content, evt.Timestamp.UnixNano())))
	return event.EventID("evt-" + hex.EncodeToString(sum[:8]))
}

// rememberEvent records one committed event in the bounded in-process read index.
func (r *Run) rememberEvent(evt event.Event) {
	if evt.Key == "" {
		return
	}
	r.mu.Lock()
	if r.events == nil {
		r.events = map[event.EventID]event.Event{}
	}
	if _, exists := r.events[evt.Key]; !exists {
		r.eventOrder = append(r.eventOrder, evt.Key)
	}
	r.events[evt.Key] = evt
	for len(r.events) > runEventCacheLimit && len(r.eventOrder) > 0 {
		oldest := r.eventOrder[0]
		r.eventOrder = r.eventOrder[1:]
		delete(r.events, oldest)
	}
	r.mu.Unlock()
}

// lookupEvent answers one committed event from the in-process index or the
// session scopes of the store.
func (r *Run) lookupEvent(id event.EventID) (event.Event, bool) {
	if id == "" {
		return event.Event{}, false
	}
	r.mu.Lock()
	evt, ok := r.events[id]
	r.mu.Unlock()
	if ok {
		return evt, true
	}
	if r.store == nil {
		return event.Event{}, false
	}
	for _, addr := range r.trackedAddresses(context.Background()) {
		rec, found, err := r.store.Get(context.Background(), durable.Session(addr), id)
		if err == nil && found {
			if decoded, ok := eventOfRecord(rec); ok {
				return decoded, true
			}
		}
	}
	if rec, found, err := r.store.Get(context.Background(), durable.Framework(), id); err == nil && found {
		if decoded, ok := eventOfRecord(rec); ok {
			return decoded, true
		}
	}
	return event.Event{}, false
}

// lookupFact answers the native message of one recorded result fact.
func (r *Run) lookupFact(id event.EventID) (model.Message, bool) {
	evt, ok := r.lookupEvent(id)
	if !ok {
		return model.Message{}, false
	}
	return evt.Message, true
}

// eventOfRecord decodes one fact record as an event; task, checkpoint and
// settlement records decode as no event body.
func eventOfRecord(rec durable.FactRecord) (event.Event, bool) {
	if rec.Header.Type == event.TypeCheckpoint {
		return event.Event{}, false
	}
	body, err := memory.DecodeEventBody(rec.Body)
	if err != nil {
		return event.Event{}, false
	}
	if body.Key != rec.Header.ID {
		return event.Event{}, false
	}
	evt := body.Event()
	if evt.Timestamp.IsZero() {
		evt.Timestamp = rec.Header.Timestamp
	}
	return evt, true
}

// SessionHistory reports no separate history face: the session chain read back
// from the fact store is the one history of the session.
func (r *Run) SessionHistory(event.Address) []model.Message { return nil }

// CommitHistory keeps no transcript copy beside the chain.
func (r *Run) CommitHistory(event.Address, []model.Message) {}

// sessionEvents reads every committed event of one address scope in commit
// order.
func (r *Run) sessionEvents(addr event.Address) []event.Event {
	if r == nil || r.store == nil {
		return nil
	}
	var scopes []durable.Scope
	switch {
	case addr.IsComplete():
		scopes = []durable.Scope{durable.Session(addr)}
	default:
		scopes = r.matchingScopes(addr)
	}
	var out []event.Event
	for _, scope := range scopes {
		records, err := r.store.Scan(context.Background(), durable.ScanQuery{Scope: scope})
		if err != nil {
			continue
		}
		sort.SliceStable(records, func(i, j int) bool {
			if records[i].Header.Seq != records[j].Header.Seq {
				return records[i].Header.Seq < records[j].Header.Seq
			}
			return records[i].Header.ID < records[j].Header.ID
		})
		for _, rec := range records {
			if evt, ok := eventOfRecord(rec); ok {
				out = append(out, evt)
			}
		}
	}
	return out
}

// matchingScopes answers the session scopes matching a partial address.
func (r *Run) matchingScopes(addr event.Address) []durable.Scope {
	lister, ok := r.store.(ledger.ScopeLister)
	if !ok {
		return nil
	}
	scopes, err := lister.ListScopes(context.Background())
	if err != nil {
		return nil
	}
	var out []durable.Scope
	for _, scope := range scopes {
		sessionAddr, isSession := scope.Address()
		if !isSession {
			continue
		}
		if addr.AgentID != "" && sessionAddr.AgentID != addr.AgentID {
			continue
		}
		if addr.SessionID != "" && sessionAddr.SessionID != addr.SessionID {
			continue
		}
		out = append(out, scope)
	}
	return out
}

// delegatedInstructionOf returns the explicit instruction committed for a delegated sub-session, if any.
func (r *Run) delegatedInstructionOf(ctx context.Context, addr event.Address) (string, bool) {
	if r == nil || r.store == nil || !addr.IsComplete() {
		return "", false
	}
	if !strings.Contains(string(addr.SessionID), "#sub:") {
		return "", false
	}
	key := event.EventID("delegated-" + string(addr.AgentID) + "@" + string(addr.SessionID) + "-instruction")
	rec, found, err := r.store.Get(ctx, durable.Session(addr), key)
	if err != nil || !found {
		return "", false
	}
	evt, decoded := eventOfRecord(rec)
	if !decoded || evt.Message.Role != model.RoleSystem || strings.TrimSpace(evt.Message.Content) == "" {
		return "", false
	}
	if evt.Meta["delegated_part"] != "instruction" {
		return "", false
	}
	return evt.Message.Content, true
}

// requestBoundary fixes the prompt files at the request boundary, files every
// static file fact into the fact store and answers the trailing dynamic system
// section of the request. A file fact that cannot land refuses the request
// before any model call.
func (r *Run) requestBoundary(ctx context.Context, boundary agent.RequestBoundary) (agent.BoundaryView, error) {
	if boundary.Chain.Address.SessionID == "" {
		return agent.BoundaryView{}, agent.ErrRequestChainSessionRequired
	}
	var segments []string
	var visibleSkills []string
	version := ""
	if customPrompt, hasCustom := r.delegatedInstructionOf(ctx, boundary.Chain.Address); hasCustom {
		sum := sha256.Sum256([]byte(customPrompt))
		version = hex.EncodeToString(sum[:])
	} else {
		if inline := r.inlinePrompts[boundary.Agent]; inline != "" && len(boundary.Binding.PromptSource.Files) == 0 {
			sum := sha256.Sum256([]byte(inline))
			version = hex.EncodeToString(sum[:])
			if strings.TrimSpace(inline) != "" {
				segments = append(segments, inline)
			}
		}
		var fileVersions []string
		for _, ref := range boundary.Binding.PromptSource.Files {
			content, fileVersion, err := r.fixateFile(ctx, boundary.Agent, ref)
			if err != nil {
				return agent.BoundaryView{}, err
			}
			if strings.TrimSpace(content) != "" {
				segments = append(segments, content)
			}
			fileVersions = append(fileVersions, fileVersion)
		}
		switch len(fileVersions) {
		case 0:
		case 1:
			if version == "" {
				version = fileVersions[0]
			}
		default:
			hasher := sha256.New()
			for _, fv := range fileVersions {
				_, _ = hasher.Write([]byte(fv))
				_, _ = hasher.Write([]byte{'\n'})
			}
			version = hex.EncodeToString(hasher.Sum(nil))
		}
	}
	if resources, ok := boundary.Binding.Set.(*state.ToolResources); ok {
		for _, load := range resources.SkillLoads() {
			if !load.Loaded || strings.TrimSpace(load.Body) == "" {
				continue
			}
			segments = append(segments, fmt.Sprintf("## Skill: %s\n%s", load.Skill, load.Body))
			visibleSkills = append(visibleSkills, load.Skill)
		}
	}
	view := agent.BoundaryView{PromptVersion: version, VisibleSkills: visibleSkills}
	if len(segments) > 0 {
		view = view.WithDynamicPrompt(strings.Join(segments, "\n\n"))
	}
	return view, nil
}

// fixateFile reads one declared file at the request boundary and returns its
// content and content version after the static file fact landed in the store.
func (r *Run) fixateFile(ctx context.Context, agentID event.AgentID, ref config.FileRef) (string, string, error) {
	kind := string(ref.Kind)
	if kind == "" {
		kind = string(config.FileKindPrompt)
	}
	rel := ref.Path
	var content string
	if name, isBuiltin := prompts.ParseBuiltin(rel); isBuiltin {
		body, ok := prompts.Lookup(name)
		if !ok {
			return "", "", fmt.Errorf("%w: agent %q unknown builtin template %q", ErrPromptFileUnreadable, agentID, rel)
		}
		content = body
	} else {
		baseDir := r.workDir
		if r.decl != nil && r.decl.PromptDir != "" {
			baseDir = r.decl.PromptDir
		}
		path := anchorPath(baseDir, rel)
		raw, err := os.ReadFile(path)
		if err != nil {
			return "", "", fmt.Errorf("tagent: read the declared prompt file %q: %w", rel, err)
		}
		content = string(raw)
	}
	sum := sha256.Sum256([]byte(content))
	version := hex.EncodeToString(sum[:])
	header := "file " + strconv.Quote(rel) + " kind=" + kind + " version=" + version
	description := header + "\n" + content
	fact := event.FileFactFor(agentID, rel, kind, version, description)
	if rec, ok, err := r.store.Get(ctx, durable.Framework(), fact.ID); err != nil {
		return "", "", fmt.Errorf("%w: read file fact %s: %v", ErrFileFactCommit, fact.ID, err)
	} else if ok {
		evt, decoded := eventOfRecord(rec)
		if !decoded || evt.Type != event.TypeFileFact || evt.Message.Content != description {
			return "", "", fmt.Errorf("%w: file fact %s carries other content", ErrFileFactCommit, fact.ID)
		}
		return content, version, nil
	}
	evt := fact.Event(time.Now().UTC())
	evt.Meta[event.MetaKeyEventSummary] = header
	if _, err := r.commitEvent(ctx, evt, durable.Framework()); err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrFileFactCommit, err)
	}
	return content, version, nil
}

// triggerDelivery hands one deliverable agent output to the delivery consumer.
// A delegated execution site or an agent without delivery enabled is never sent.
func (r *Run) triggerDelivery(ctx context.Context, evt event.Event) {
	if r == nil || r.deliveryConsumer == nil || !evt.Owner.IsComplete() {
		return
	}
	if r.deliveryAgents != nil && evt.Owner.AgentID != "" && !r.deliveryAgents[evt.Owner.AgentID] {
		return
	}
	if strings.Contains(string(evt.Owner.SessionID), "#sub:") {
		return
	}
	if strings.TrimSpace(evt.Message.Content) == "" {
		return
	}
	if evt.Meta[event.MetaPrefix+"delivery_owed"] != "1" {
		return
	}
	obligation := "delivery-" + string(evt.Key)
	payload := plugin.DeliveryPayload{
		ObligationID:  obligation,
		Target:        evt.Owner,
		Content:       evt.Message.Content,
		TriggerSource: evt.Meta[event.MetaPrefix+"delivery_lineage"],
		Meta:          map[string]string{"event_key": string(evt.Key)},
	}
	_, _ = r.deliveryConsumer.Deliver(ctx, obligation, payload)
}

// deliverTaskNotice defers delivery when called under a taskFlushPlan so mailbox durability commits run outside the registry mutex.
func (r *Run) deliverTaskNotice(ctx context.Context, env task.Envelope) (task.DeliveryAcceptance, error) {
	if plan, ok := ctx.Value(taskFlushPlanKey{}).(*taskFlushPlan); ok && plan != nil {
		if plan.collect {
			plan.pending = append(plan.pending, stagedTaskNotice{ctx: ctx, env: env})
			return task.DeliveryPending, nil
		}
		if res, decided := plan.outcomes[env.Notice.FactKey()]; decided {
			return res.outcome, res.err
		}
		return task.DeliveryPending, nil
	}
	return r.deliverTaskNoticeNow(ctx, env)
}

// deliverTaskNoticeNow accepts one task notification into the mailbox, hands its settled result back to the issuing invocation range, and consumes the mailbox entry once backflow lands.
func (r *Run) deliverTaskNoticeNow(ctx context.Context, env task.Envelope) (task.DeliveryAcceptance, error) {
	if r == nil || r.mailbox == nil || r.loop == nil {
		return task.DeliveryRejected, ErrHostClosed
	}
	notice := env.Notice
	if notice.TaskID == "" {
		return task.DeliveryRejected, task.ErrTaskNotFound
	}
	if err := r.mailbox.TrackDelivery(ctx, notice.TaskID, task.HandoffTarget{
		Target:         env.Target,
		TargetInstance: env.TargetInstance,
	}); err != nil {
		return task.DeliveryRejected, err
	}
	seat, err := r.mailbox.AcceptNoticeClaimed(ctx, notice)
	if err != nil {
		switch {
		case errors.Is(err, state.ErrClaimSettled):
			return task.DeliveryAccepted, nil
		case errors.Is(err, state.ErrClaimConflict):
			return task.DeliveryPending, nil
		default:
			return task.DeliveryRejected, err
		}
	}
	if r.delegator != nil {
		_ = r.delegator.Observe(ctx, notice)
	}
	if notice.Event == "" {
		body := strings.TrimSpace(notice.Text)
		if body == "" {
			body = "tagent: task " + string(notice.TaskID) + " " + string(notice.Kind)
		}
		key := event.EventID(fmt.Sprintf("notice-result-%s-%d-%s-%d", notice.TaskID, notice.Round, notice.Kind, notice.Seq))
		notice.Event = key
		r.rememberEvent(event.Event{
			Key:       key,
			Type:      event.TypeActionCommand,
			Timestamp: time.Now(),
			Message:   model.Message{Role: model.RoleAssistant, Content: body},
			Owner:     env.Target,
		})
	}
	invocation := r.invocationOfTask(ctx, notice.TaskID)
	if err := r.loop.Backflow(invocation, notice); err != nil {
		_ = r.mailbox.Release(ctx, seat.Address, seat.Instance, seat.AcceptSeq)
		return task.DeliveryPending, err
	}
	if err := r.mailbox.Consume(ctx, seat.Address, seat.Instance, seat.AcceptSeq); err != nil {
		return task.DeliveryPending, err
	}
	return task.DeliveryAccepted, nil
}

// invocationOfTask reads the responsibility range one task was admitted under
// from the durable admission material.
func (r *Run) invocationOfTask(ctx context.Context, taskID event.TaskID) event.InvocationID {
	if r == nil || r.durableCommit == nil {
		return ""
	}
	records, err := r.durableCommit.Records(ctx, taskID)
	if err != nil || len(records) == 0 {
		return ""
	}
	return records[0].Spec.InvocationID
}

// deliveryPending reports whether the delivery account still owes one address.
func (r *Run) deliveryPending(addr event.Address) bool {
	if r == nil || r.deliveryConsumer == nil || !addr.IsComplete() {
		return false
	}
	for _, ob := range r.deliveryConsumer.Obligations() {
		target := ob.Delivery.Target
		if target == addr {
			return true
		}
		if target.SessionID == addr.SessionID && addr.AgentID == "" {
			return true
		}
	}
	return false
}

// finalRoundPolicies maps every declared watchdog budget onto the loop policy
// table.
func finalRoundPolicies(decl *config.Declaration) map[event.AgentID]agent.FinalRoundPolicy {
	out := make(map[event.AgentID]agent.FinalRoundPolicy)
	if decl == nil {
		return out
	}
	for _, spec := range decl.Agents {
		if spec.FinalRound == (config.FinalRoundSpec{}) {
			continue
		}
		policy := agent.FinalRoundPolicy{
			MaxRounds: spec.FinalRound.MaxRounds,
			Prompt:    spec.FinalRound.Prompt,
		}
		if spec.FinalRound.BudgetSeconds > 0 {
			policy.Budget = time.Duration(spec.FinalRound.BudgetSeconds * float64(time.Second))
		}
		if spec.FinalRound.TimeoutSeconds > 0 {
			policy.Timeout = time.Duration(spec.FinalRound.TimeoutSeconds * float64(time.Second))
		}
		out[event.AgentID(spec.ID)] = policy
	}
	return out
}

// declaredServersOf maps the declared MCP servers in name order.
func declaredServersOf(decl *config.Declaration) []mcpgw.DeclaredServer {
	names := make([]string, 0, len(decl.Servers))
	for name := range decl.Servers {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]mcpgw.DeclaredServer, 0, len(names))
	for _, name := range names {
		spec := decl.Servers[name]
		out = append(out, mcpgw.DeclaredServer{Name: name, Transport: spec.Transport, URL: spec.URL, APIKeyEnv: spec.APIKeyEnv})
	}
	return out
}

// approverCallHook adapts one task approver onto the plugin call hook chain.
func approverCallHook(approve task.Approver) plugin.CallHook {
	return func(ctx context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
		ruling, err := approve(ctx, in.ToolName, in.Arguments)
		if err != nil {
			return in, plugin.Deny(err.Error(), "approver.error"), nil
		}
		switch ruling.Kind {
		case task.RulingRun:
			return in, plugin.Allow(), nil
		case task.RulingHold:
			reason := strings.TrimSpace(ruling.Reason)
			if reason == "" {
				reason = "the call awaits approval"
			}
			return in, plugin.Hold(reason, "approver", ""), nil
		case task.RulingDeny:
			reason := strings.TrimSpace(ruling.Reason)
			if reason == "" {
				reason = "the approver refused the call"
			}
			return in, plugin.Deny(reason, "approver"), nil
		default:
			return in, plugin.Deny("the approver answered no known ruling", "approver.fail-closed"), nil
		}
	}
}

// withCallHook prepends one call hook to a composed flow.
func withCallHook(flow *plugin.Flow, hook plugin.CallHook) *plugin.Flow {
	if hook == nil {
		return flow
	}
	return plugin.CombineFlows(&plugin.Flow{Call: hook}, flow)
}

// runReading answers the runtime inventory from the owners that hold the facts.
type runReading struct{ run *Run }

var _ query.Reading = runReading{}

// Agents reports the declared agent identities.
func (q runReading) Agents(context.Context) ([]event.AgentID, error) {
	if q.run == nil || q.run.bindings == nil {
		return nil, ErrHostClosed
	}
	return q.run.bindings.AgentIDs(), nil
}

// Sites reports the session sites this run established beside the model
// decision currently holding each site's slot.
func (q runReading) Sites(ctx context.Context) ([]query.SiteReading, error) {
	if q.run == nil {
		return nil, ErrHostClosed
	}
	addresses := q.run.trackedAddresses(ctx)
	out := make([]query.SiteReading, 0, len(addresses))
	for _, addr := range addresses {
		if err := q.run.authority.GrantRead(ctx, q.run.inspector, addr); err != nil {
			return nil, err
		}
		site, err := q.run.mailbox.Site(ctx, q.run.inspector, addr, q.run.instance)
		if err != nil {
			continue
		}
		invocation, decision, held := q.run.loop.InFlightModel(addr)
		out = append(out, query.SiteReading{
			Session:    *site,
			Invocation: invocation,
			Decision:   decision,
			Held:       held,
		})
	}
	return out, nil
}

// Tasks reports every task the durable account ever admitted beside the
// obligations its manager still holds and the notifications still owed.
func (q runReading) Tasks(ctx context.Context) ([]query.TaskReading, error) {
	if q.run == nil || q.run.durableCommit == nil {
		return nil, ErrHostClosed
	}
	ids, err := q.run.durableCommit.HistoryTaskIDs(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]query.TaskReading, 0, len(ids))
	for _, id := range ids {
		spec, status, err := q.run.taskRegistry.Lookup(ctx, id)
		if err != nil {
			continue
		}
		obligations, err := q.run.taskManager.Obligations(ctx, id)
		if err != nil {
			continue
		}
		out = append(out, query.TaskReading{
			TaskID:      id,
			Spec:        spec,
			Status:      status,
			Obligations: obligations,
			Outbox:      q.run.durableCommit.Outbox(id),
		})
	}
	return out, nil
}
