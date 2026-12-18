package assembly

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/checkpoint"
	"github.com/SpellingDragon/tagent/runtime/query"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
	mcpgw "github.com/SpellingDragon/tagent/tool/mcp"
)

// eventFormat names the committed event body schema.
const eventFormat = "tagent.event.v1"

// runEventCacheLimit bounds the in-process event cache so long runs stay memory bounded.
const runEventCacheLimit = 4096

// lockScope acquires the per-scope commit and checkpoint mutex.
func (r *Run) lockScope(scope durable.Scope) func() {
	r.scopeLockMu.Lock()
	if r.scopeLocks == nil {
		r.scopeLocks = map[durable.Scope]*sync.Mutex{}
	}
	mu, ok := r.scopeLocks[scope]
	if !ok {
		mu = &sync.Mutex{}
		r.scopeLocks[scope] = mu
	}
	r.scopeLockMu.Unlock()
	mu.Lock()
	return mu.Unlock
}

// moduleEnv builds the standard runtime ports handed to plugin modules at startup.
func (r *Run) moduleEnv(agentID event.AgentID) plugin.ModuleEnv {
	return plugin.ModuleEnv{
		AgentID:     agentID,
		WorkDir:     r.workDir,
		PromptDir:   r.promptDir,
		Lifecycle:   r.ctx,
		Ready:       r.ready,
		QueryFacts:  r.queryFactsForModule,
		ReadFact:    r.CommittedEvent,
		CommitFact:  r.commitFactForModule,
		InjectInput: r.injectInputForModule,
	}
}

// queryFactsForModule scans committed non-checkpoint facts across tracked session scopes.
func (r *Run) queryFactsForModule(ctx context.Context, q plugin.FactQuery) ([]plugin.FactReference, error) {
	if r == nil || r.store == nil {
		return nil, ErrHostStorageMissing
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var partFilter map[int]bool
	if len(q.PartitionIDs) > 0 {
		partFilter = make(map[int]bool, len(q.PartitionIDs))
		for _, id := range q.PartitionIDs {
			partFilter[id] = true
		}
	}
	addrs := r.trackedAddresses(ctx)
	refs := make([]plugin.FactReference, 0)
	for _, addr := range addrs {
		partID := memory.PartitionIDFromName(string(addr.AgentID))
		if len(partFilter) > 0 && !partFilter[partID] {
			continue
		}
		records, err := r.store.Scan(ctx, durable.ScanQuery{Scope: durable.Session(addr)})
		if err != nil {
			return nil, err
		}
		for _, rec := range records {
			if rec.Header.Type == event.TypeCheckpoint {
				continue
			}
			if !q.StartTime.IsZero() && rec.Header.Timestamp.Before(q.StartTime) {
				continue
			}
			refs = append(refs, plugin.FactReference{
				ID:          rec.Header.ID,
				PartitionID: partID,
				Type:        rec.Header.Type,
				Timestamp:   rec.Header.Timestamp,
			})
		}
	}
	sort.Slice(refs, func(i, j int) bool {
		if !refs[i].Timestamp.Equal(refs[j].Timestamp) {
			if q.Descending {
				return refs[i].Timestamp.After(refs[j].Timestamp)
			}
			return refs[i].Timestamp.Before(refs[j].Timestamp)
		}
		if q.Descending {
			return refs[i].ID > refs[j].ID
		}
		return refs[i].ID < refs[j].ID
	})
	if q.Limit > 0 && len(refs) > q.Limit {
		refs = refs[:q.Limit]
	}
	return refs, nil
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
func (r *Run) injectInputForModule(ctx context.Context, target event.Address, evt event.Event) (plugin.InjectReceipt, error) {
	if r == nil || r.loop == nil || r.bindings == nil || r.isClosing() {
		return plugin.InjectReceipt{}, ErrHostClosed
	}
	if err := ctx.Err(); err != nil {
		return plugin.InjectReceipt{}, err
	}
	if !target.IsComplete() {
		return plugin.InjectReceipt{}, ErrHostAddressMissing
	}
	if _, err := r.bindings.Get(target.AgentID); err != nil {
		return plugin.InjectReceipt{}, fmt.Errorf("%w: %q", ErrHostAgentUndeclared, target.AgentID)
	}
	if err := r.establish(ctx, target); err != nil {
		return plugin.InjectReceipt{}, err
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
		return plugin.InjectReceipt{}, err
	}
	if r.isClosing() {
		return plugin.InjectReceipt{Key: key, Outcome: "deferred", At: time.Now().UTC(), Reason: "host closing"}, nil
	}
	consumer := r.loop.WakeAddress(target)
	if consumer == nil {
		return plugin.InjectReceipt{Key: key, Outcome: "deferred", At: time.Now().UTC(), Reason: "host closing"}, nil
	}
	if _, err := consumer.WaitAnswer(ctx, []event.EventID{key}); err != nil {
		if r.isClosing() || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return plugin.InjectReceipt{Key: key, Outcome: "deferred", At: time.Now().UTC(), Reason: err.Error()}, nil
		}
		return plugin.InjectReceipt{Key: key, Outcome: "deferred", At: time.Now().UTC(), Reason: err.Error()}, err
	}
	return plugin.InjectReceipt{Key: key, Outcome: "consumed", At: time.Now().UTC()}, nil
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
	registry *task.MemoryRegistry
	manager  *task.MemoryManager
}

var _ agent.DelegationTasks = (*taskDelegation)(nil)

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

// Flush delivers the notifications of one task whose obligations are still open.
func (t *taskDelegation) Flush(ctx context.Context, taskID event.TaskID) error {
	return t.manager.Flush(ctx, taskID)
}

// commitEvent lands one event as a single-layer fact record, advances every
// registered stateful consumer in the fact's scope, remembers the event for
// in-process reads and triggers the outbound delivery of agent output whose
// declaration owes a body.
func (r *Run) commitEvent(ctx context.Context, evt event.Event, scope durable.Scope) (event.EventID, error) {
	if r == nil || r.store == nil {
		return "", ErrHostStorageMissing
	}
	if err := ctx.Err(); err != nil {
		return "", err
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
		return "", err
	}
	body, err := memory.BodyFromEvent(evt, eventFormat)
	if err != nil {
		return "", err
	}
	encoded, err := body.Encode()
	if err != nil {
		return "", err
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
	unlock := r.lockScope(scope)
	if err := r.store.Append(ctx, record); err != nil {
		unlock()
		return "", err
	}
	if stored, ok, err := r.store.Get(ctx, scope, evt.Key); err == nil && ok {
		record = stored
	}
	if r.checkpoint != nil {
		if err := r.checkpoint.ApplyFact(ctx, scope, checkpoint.CommittedFactOf(record)); err != nil {
			unlock()
			return "", err
		}
	}
	unlock()
	if addr, isSession := scope.Address(); isSession && addr.IsComplete() {
		r.mu.Lock()
		if r.sites == nil {
			r.sites = map[event.Address]struct{}{}
		}
		r.sites[addr] = struct{}{}
		r.mu.Unlock()
	}
	r.rememberEvent(evt)
	if evt.Type == event.TypeAgentOutput {
		r.triggerDelivery(ctx, evt)
	}
	return evt.Key, nil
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
	for _, ref := range boundary.Binding.PromptSource.Files {
		content, fileVersion, err := r.fixateFile(ctx, boundary.Agent, ref)
		if err != nil {
			return agent.BoundaryView{}, err
		}
		if strings.TrimSpace(content) != "" {
			segments = append(segments, content)
		}
		if version == "" {
			version = fileVersion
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
	path := rel
	if !filepath.IsAbs(path) {
		path = filepath.Join(r.promptDir, filepath.FromSlash(rel))
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", "", fmt.Errorf("tagent: read the declared prompt file %q: %w", rel, err)
	}
	content := string(raw)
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
// A delegated execution site owns no outbound channel and is never sent.
func (r *Run) triggerDelivery(ctx context.Context, evt event.Event) {
	if r == nil || r.deliveryConsumer == nil || !evt.Owner.IsComplete() {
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

// deliverTaskNotice accepts one task notification into the mailbox, hands its
// settled result back to the issuing invocation's range and consumes the
// mailbox entry once the backflow landed.
func (r *Run) deliverTaskNotice(ctx context.Context, env task.Envelope) (task.DeliveryAcceptance, error) {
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
