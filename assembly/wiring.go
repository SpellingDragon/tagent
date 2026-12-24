package assembly

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/replay"
	"github.com/SpellingDragon/tagent/resources/prompts"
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

// runHistoryCacheLimit bounds the per-session incremental replay cache.
const runHistoryCacheLimit = 256

type cachedHistoryItem struct {
	key       event.EventID
	isDriving bool
	isOutput  bool
	msg       model.Message
}

// sessionHistoryCache holds incrementally replayed closed conversational messages for one session.
type sessionHistoryCache struct {
	recordCount   int
	lastSeq       int64
	proj          *replay.ReplayProjection
	items         []cachedHistoryItem
	priorDriving  []event.EventID
	consumedKeys  map[event.EventID]bool
	lastOutputIdx int
	builtAtOutput int
	builtConsumed int
	closed        []model.Message
}

// moduleEnv builds the default agent ModuleEnv without mount-specific wake grants.
func (r *Run) moduleEnv(agentID event.AgentID) plugin.ModuleEnv {
	return r.moduleEnvForMount(agentID, config.PluginMount{})
}

// moduleEnvForMount builds the runtime directories, context window, and per-mount authorized capability handles.
func (r *Run) moduleEnvForMount(agentID event.AgentID, mount config.PluginMount) plugin.ModuleEnv {
	promptDir := r.workDir
	if r.decl != nil && r.decl.PromptDir != "" {
		promptDir = r.decl.PromptDir
	}
	spec, hasSpec := specOf(r.decl, agentID)
	contextWindow := 0
	var readNamespaces []string
	if hasSpec {
		contextWindow, readNamespaces = spec.ContextWindow, spec.Memory.ReadNamespaces
	}
	allowedRead := make(map[event.AgentID]bool)
	allowedList := make(map[event.AgentID]bool)
	for _, ns := range memory.PartitionsOf(string(agentID), readNamespaces) {
		id := event.AgentID(ns)
		allowedRead[id], allowedList[id] = true, true
	}
	allowedWake := map[event.AgentID]bool{agentID: true}
	allowedList[agentID] = true
	if !mount.Disabled && r.decl != nil {
		for _, target := range stringListParam(mount.With["deliver_to"]) {
			if targetID := event.AgentID(target); r.hasDeclaredAgent(targetID) {
				allowedWake[targetID], allowedList[targetID] = true, true
			}
		}
	}
	return plugin.ModuleEnv{
		AgentID: agentID, WorkDir: r.workDir, PromptDir: promptDir, ContextWindow: contextWindow,
		Facts:     &scopedFactReader{run: r, allowed: allowedRead, allowedList: allowedList},
		Waker:     &scopedWaker{run: r, allowed: allowedWake},
		Committer: &scopedFactCommitter{run: r, allowed: map[event.AgentID]bool{agentID: true}},
	}
}

func (r *Run) hasDeclaredAgent(id event.AgentID) bool {
	_, ok := specOf(r.decl, id)
	return ok
}

// stringListParam extracts trimmed non-empty strings from a []string or []any mount parameter.
func stringListParam(raw any) []string {
	var out []string
	switch values := raw.(type) {
	case []string:
		for _, v := range values {
			if t := strings.TrimSpace(v); t != "" {
				out = append(out, t)
			}
		}
	case []any:
		for _, v := range values {
			if s, ok := v.(string); ok {
				if t := strings.TrimSpace(s); t != "" {
					out = append(out, t)
				}
			}
		}
	}
	return out
}

// cloneMeta shallow-copies a string metadata map.
func cloneMeta(src map[string]string) map[string]string {
	if src == nil {
		return nil
	}
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// scopedFactReader restricts read-only fact access to an agent's static namespace allowlist.
type scopedFactReader struct {
	run         *Run
	allowed     map[event.AgentID]bool
	allowedList map[event.AgentID]bool
}

var _ plugin.ScopedFactReader = (*scopedFactReader)(nil)

func (s *scopedFactReader) check(ctx context.Context, agentID event.AgentID, allow map[event.AgentID]bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s == nil || s.run == nil || s.run.store == nil {
		return ErrHostStorageMissing
	}
	if !allow[agentID] {
		return fmt.Errorf("%w: agent %q", plugin.ErrScopeUnauthorized, agentID)
	}
	return nil
}

func (s *scopedFactReader) ListSessions(ctx context.Context, agentID event.AgentID) ([]event.Address, error) {
	if err := s.check(ctx, agentID, s.allowedList); err != nil {
		return nil, err
	}
	return s.run.activeSessions(ctx, agentID), nil
}

func (s *scopedFactReader) Get(ctx context.Context, session event.Address, id event.EventID) (plugin.CommittedFact, bool, error) {
	if err := s.check(ctx, session.AgentID, s.allowed); err != nil {
		return plugin.CommittedFact{}, false, err
	}
	if !session.IsComplete() {
		return plugin.CommittedFact{}, false, durable.ErrScopeIncomplete
	}
	rec, ok, err := s.run.store.Get(ctx, durable.Session(session), id)
	if err != nil || !ok {
		return plugin.CommittedFact{}, ok, err
	}
	return checkpoint.CommittedFactOf(rec), true, nil
}

func (s *scopedFactReader) Scan(ctx context.Context, session event.Address, filter plugin.FactFilter) ([]plugin.CommittedFact, error) {
	if err := s.check(ctx, session.AgentID, s.allowed); err != nil {
		return nil, err
	}
	if !session.IsComplete() {
		return nil, durable.ErrScopeIncomplete
	}
	records, err := s.run.store.Scan(ctx, durable.ScanQuery{
		Scope: durable.Session(session), Types: append([]string(nil), filter.Types...),
		Since: filter.Since, Until: filter.Until, Offset: filter.Offset, Limit: filter.Limit, HeadersOnly: filter.HeadersOnly,
	})
	if err != nil {
		return nil, err
	}
	out := make([]plugin.CommittedFact, 0, len(records))
	for _, rec := range records {
		out = append(out, checkpoint.CommittedFactOf(rec))
	}
	return out, nil
}

// scopedWaker waits for host readiness and routes wakes for authorized agents through Run.Invoke.
type scopedWaker struct {
	run     *Run
	allowed map[event.AgentID]bool
}

var _ plugin.ScopedWaker = (*scopedWaker)(nil)

func (w *scopedWaker) WaitReady(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if w == nil || w.run == nil {
		return ErrHostClosed
	}
	select {
	case <-w.run.ready:
		return nil
	case <-w.run.ctx.Done():
		return w.run.ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *scopedWaker) Wake(ctx context.Context, req plugin.WakeInput) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if w == nil || w.run == nil {
		return ErrHostClosed
	}
	if !req.Target.IsComplete() {
		return fmt.Errorf("%w: wake target address is incomplete", plugin.ErrScopeUnauthorized)
	}
	if !w.allowed[req.Target.AgentID] {
		return fmt.Errorf("%w: wake target agent %q", plugin.ErrScopeUnauthorized, req.Target.AgentID)
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return ErrHostInputMissing
	}
	var inputMeta []map[string]string
	if len(req.Meta) > 0 {
		inputMeta = []map[string]string{cloneMeta(req.Meta)}
	}
	_, err := w.run.Invoke(ctx, InvokeRequest{
		Address: req.Target, TriggerSource: req.TriggerSource,
		Input: []model.Message{{Role: model.RoleUser, Content: req.Prompt}}, InputMeta: inputMeta,
	})
	return err
}

// scopedFactCommitter restricts plugin fact commits through the coordinator fence to framework or authorized agents.
type scopedFactCommitter struct {
	run     *Run
	allowed map[event.AgentID]bool
}

var _ plugin.ScopedFactCommitter = (*scopedFactCommitter)(nil)

// CommitFact validates target scope authorization and commits fact through Run.appendFact.
func (s *scopedFactCommitter) CommitFact(ctx context.Context, fact plugin.PendingFact) (plugin.CommittedFact, error) {
	if err := ctx.Err(); err != nil {
		return plugin.CommittedFact{}, err
	}
	if s == nil || s.run == nil || s.run.store == nil {
		return plugin.CommittedFact{}, ErrHostStorageMissing
	}
	if fact.ID == "" {
		return plugin.CommittedFact{}, durable.ErrEventKeyRequired
	}
	var scope durable.Scope
	switch {
	case fact.Target.IsZero():
		scope = durable.Framework()
	case fact.Target.IsComplete():
		if !s.allowed[fact.Target.AgentID] {
			return plugin.CommittedFact{}, fmt.Errorf("%w: agent %q", plugin.ErrScopeUnauthorized, fact.Target.AgentID)
		}
		scope = durable.Session(fact.Target)
	default:
		return plugin.CommittedFact{}, durable.ErrScopeIncomplete
	}
	body := append([]byte(nil), fact.Body...)
	sum := sha256.Sum256(body)
	ts := fact.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	record := durable.FactRecord{
		Header: durable.FactHeader{
			ID: fact.ID, Scope: scope, Timestamp: ts, Type: fact.Type,
			PayloadSHA256: hex.EncodeToString(sum[:]), BodyLen: int64(len(body)),
			Summary: fact.Summary, Meta: cloneMeta(fact.Meta),
		},
		Body: body,
	}
	committed, err := s.run.appendFact(ctx, scope, record)
	if err != nil {
		return plugin.CommittedFact{}, err
	}
	if fact.Target.IsComplete() && !s.run.reflectionSessions[fact.Target] {
		s.run.trackSite(fact.Target)
	}
	record.Header = committed.Header
	return checkpoint.CommittedFactOf(record), nil
}

// indexCommittedFact forwards each fresh committed fact into the configured MemoryIndex, recording failures as loss.
func (r *Run) indexCommittedFact(ctx context.Context, obs plugin.FactObservation) error {
	if r == nil || r.memIndex == nil {
		return nil
	}
	noteLoss := func(err error) {
		if r.loop != nil {
			r.loop.NoteRecordingLoss("memory_index", string(obs.Record.ID), err)
		}
	}
	scope, err := checkpoint.ScopeOfAddress(obs.Scope)
	if err != nil {
		noteLoss(err)
		return nil
	}
	rec := durable.FactRecord{
		Header: durable.FactHeader{
			ID: obs.Record.ID, Scope: scope, Seq: obs.Record.Seq, Timestamp: obs.Record.Timestamp,
			Type: obs.Record.Type, PayloadSHA256: obs.Record.PayloadSHA256, BodyLen: obs.Record.BodyLen,
			Summary: obs.Record.Summary, Meta: cloneMeta(obs.Record.Meta),
		},
		Body: append([]byte(nil), obs.Record.Body...),
	}
	if err := r.memIndex.Index(ctx, scope, rec); err != nil {
		noteLoss(err)
		slog.Warn("tagent: derived memory index failed", "fact_id", obs.Record.ID, "scope", scope.String(), "err", err)
	}
	return nil
}

// observeCommittedFact dispatches one committed fact observation to its owning agent flow.
func (r *Run) observeCommittedFact(ctx context.Context, obs plugin.FactObservation) error {
	if r == nil {
		return nil
	}
	agentID := obs.AgentID
	if agentID == "" {
		agentID = obs.Scope.AgentID
	}
	if flow := r.combinedFlows[agentID]; flow != nil && flow.Observe != nil {
		if err := flow.Observe(ctx, obs); err != nil && r.loop != nil {
			r.loop.NoteRecordingLoss("fact", string(obs.Record.ID), err)
		}
	}
	return nil
}

// appendFact commits one record through checkpoint when attached, or directly to store.
func (r *Run) appendFact(ctx context.Context, scope durable.Scope, record durable.FactRecord, meta ...checkpoint.CommitMeta) (durable.CommittedFact, error) {
	if r.checkpoint != nil {
		return r.checkpoint.CommitFact(ctx, scope, record, meta...)
	}
	results, err := r.store.AppendCommitted(ctx, scope, record)
	if err != nil {
		return durable.CommittedFact{}, err
	}
	if len(results) != 1 {
		return durable.CommittedFact{}, fmt.Errorf("tagent: append returned %d facts, want 1", len(results))
	}
	return results[0], nil
}

// trackSite records one complete session address in the active site map.
func (r *Run) trackSite(addr event.Address) {
	r.mu.Lock()
	if r.sites == nil {
		r.sites = map[event.Address]struct{}{}
	}
	r.sites[addr] = struct{}{}
	r.mu.Unlock()
}

// commitTaskFact persists one encoded task lifecycle fact on Session(source) via checkpoint.CommitFact.
func (r *Run) commitTaskFact(ctx context.Context, source event.Address, id event.EventID, factType string, body []byte) (plugin.CommittedFact, error) {
	if r == nil || r.store == nil {
		return plugin.CommittedFact{}, ErrHostStorageMissing
	}
	if err := ctx.Err(); err != nil {
		return plugin.CommittedFact{}, err
	}
	if !source.IsComplete() {
		return plugin.CommittedFact{}, task.ErrSpecMissing
	}
	scope := durable.Session(source)
	sum := sha256.Sum256(body)
	meta := map[string]string{}
	var (
		decodedTask task.TaskFact
		hasTaskFact bool
	)
	if factType == task.TaskRecordFactType {
		if fact, decErr := task.DecodeTaskFact(body); decErr == nil {
			decodedTask, hasTaskFact = fact, true
			meta[event.MetaKeyTaskID] = string(fact.TaskID)
			meta["transition"] = string(fact.Transition)
			if fact.Transition == task.TransitionAdmitted {
				if desc := strings.TrimSpace(fact.Spec.Description); desc != "" && meta["tool"] == "" {
					meta["tool"] = desc
				}
			}
		}
	}
	record := durable.FactRecord{
		Header: durable.FactHeader{
			ID: id, Scope: scope, Timestamp: time.Now().UTC(), Type: factType,
			PayloadSHA256: hex.EncodeToString(sum[:]), BodyLen: int64(len(body)),
			Summary: factType + " " + string(id), Meta: meta,
		},
		Body: append([]byte(nil), body...),
	}
	committed, err := r.appendFact(ctx, scope, record)
	if err != nil {
		return plugin.CommittedFact{}, err
	}
	record.Header = committed.Header
	r.trackSite(source)
	if committed.Fresh && hasTaskFact && decodedTask.Transition == task.TransitionSettled && r.loop != nil && !r.isClosing() {
		r.loop.WakeAddress(source)
	}
	return checkpoint.CommittedFactOf(record), nil
}

// settleInterruptedTasks appends TaskSettled(StatusInterrupted) for every non-terminal task restored on cold boot
// and returns the deduplicated originating session addresses to wake once the loop stands.
func (r *Run) settleInterruptedTasks(ctx context.Context) ([]event.Address, error) {
	if r == nil || r.taskRegistry == nil || r.checkpoint == nil {
		return nil, nil
	}
	var sources []event.Address
	seen := map[event.Address]bool{}
	for _, entry := range r.taskRegistry.UnsettledTasks() {
		if !entry.Spec.Source.IsComplete() {
			return nil, fmt.Errorf("%w: unsettled task %s has incomplete source %v", task.ErrSpecMissing, entry.TaskID, entry.Spec.Source)
		}
		reason := "interrupted by host cold restart"
		body, err := task.EncodeSettledFact(entry.TaskID, task.StatusInterrupted, reason, "")
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(body)
		scope := durable.Session(entry.Spec.Source)
		record := durable.FactRecord{
			Header: durable.FactHeader{
				ID: event.EventID("task-settled-" + string(entry.TaskID)), Scope: scope, Timestamp: time.Now().UTC(),
				Type: task.TaskRecordFactType, PayloadSHA256: hex.EncodeToString(sum[:]), BodyLen: int64(len(body)),
				Summary: "task " + string(entry.TaskID) + " " + reason,
				Meta:    map[string]string{event.MetaKeyTaskID: string(entry.TaskID), "transition": string(task.TransitionSettled)},
			},
			Body: body,
		}
		if _, err := r.checkpoint.CommitFact(ctx, scope, record); err != nil {
			return nil, err
		}
		r.mu.Lock()
		r.sites[entry.Spec.Source] = struct{}{}
		r.recoveredTasks = append(r.recoveredTasks, DiagnosticRecovery{
			TaskID: entry.TaskID, Owner: entry.Spec.Source.AgentID, Status: task.StatusInterrupted, Recovered: true, Refusal: reason,
		})
		r.mu.Unlock()
		if !seen[entry.Spec.Source] {
			seen[entry.Spec.Source] = true
			sources = append(sources, entry.Spec.Source)
		}
	}
	for _, entry := range r.taskRegistry.AllTasks() {
		if !entry.Status.IsTerminal() || entry.Consumed || !entry.Spec.Source.IsComplete() {
			continue
		}
		r.trackSite(entry.Spec.Source)
		if !seen[entry.Spec.Source] {
			seen[entry.Spec.Source] = true
			sources = append(sources, entry.Spec.Source)
		}
	}
	sort.Slice(sources, func(i, j int) bool {
		if sources[i].AgentID != sources[j].AgentID {
			return sources[i].AgentID < sources[j].AgentID
		}
		return sources[i].SessionID < sources[j].SessionID
	})
	return sources, nil
}

// delegationProxy forwards the subagent delegation face to the ledger built once the static binding table stands.
type delegationProxy struct {
	delegate *agent.Delegator
}

func (p *delegationProxy) Delegate(ctx context.Context, req agent.Delegation) (task.AdmissionReceipt, error) {
	if p == nil || p.delegate == nil {
		return task.AdmissionReceipt{}, agent.ErrDelegationUnwired
	}
	return p.delegate.Delegate(ctx, req)
}

func (p *delegationProxy) Complete(ctx context.Context, taskID event.TaskID, status task.Status, fact event.EventID) (task.Notice, error) {
	if p == nil || p.delegate == nil {
		return task.Notice{}, agent.ErrDelegationUnwired
	}
	return p.delegate.Complete(ctx, taskID, status, fact)
}

func (p *delegationProxy) CompleteWithResult(ctx context.Context, taskID event.TaskID, status task.Status, fact event.EventID, text string) (task.Notice, error) {
	if p == nil || p.delegate == nil {
		return task.Notice{}, agent.ErrDelegationUnwired
	}
	return p.delegate.CompleteWithResult(ctx, taskID, status, fact, text)
}

func (p *delegationProxy) Submit(ctx context.Context, in agent.DelegatedInput) (agent.DelegatedAnswer, error) {
	if p == nil || p.delegate == nil {
		return agent.DelegatedAnswer{}, agent.ErrDelegationUnwired
	}
	return p.delegate.Submit(ctx, in)
}

func (p *delegationProxy) SubmitBeside(ctx context.Context, in agent.DelegatedInput, started func(error)) (agent.DelegatedAnswer, error) {
	if p == nil || p.delegate == nil {
		if started != nil {
			started(agent.ErrDelegationUnwired)
		}
		return agent.DelegatedAnswer{}, agent.ErrDelegationUnwired
	}
	return p.delegate.SubmitBeside(ctx, in, started)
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
			ID: evt.Key, Scope: scope, Timestamp: evt.Timestamp, Type: evt.Type,
			PayloadSHA256: hex.EncodeToString(sum[:]), BodyLen: int64(len(encoded)),
			Summary: evt.Meta[event.MetaKeyEventSummary], Meta: evt.Meta,
		},
		Body: encoded,
	}
	meta := checkpoint.CommitMeta{DecisionID: evt.DecisionID, PromptVersion: evt.Meta["prompt_version"]}
	if raw := strings.TrimSpace(evt.Meta["tool_order"]); raw != "" {
		if order, convErr := strconv.Atoi(raw); convErr == nil {
			meta.ToolOrder = order
		}
	}
	committed, err := r.appendFact(ctx, scope, record, meta)
	if err != nil {
		return durable.CommittedFact{}, err
	}
	if addr, isSession := scope.Address(); isSession && addr.IsComplete() && !r.reflectionSessions[addr] {
		r.trackSite(addr)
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

// lookupCachedEvent answers one committed event from the in-process cache only.
func (r *Run) lookupCachedEvent(id event.EventID) (event.Event, bool) {
	if r == nil || id == "" {
		return event.Event{}, false
	}
	r.mu.Lock()
	evt, ok := r.events[id]
	r.mu.Unlock()
	return evt, ok
}

// lookupEvent answers one committed event from the in-process index or the store.
func (r *Run) lookupEvent(id event.EventID) (event.Event, bool) {
	if evt, ok := r.lookupCachedEvent(id); ok {
		return evt, true
	}
	if r == nil || id == "" || r.store == nil {
		return event.Event{}, false
	}
	ctx := context.Background()
	for _, addr := range r.trackedAddresses(ctx) {
		if rec, found, err := r.store.Get(ctx, durable.Session(addr), id); err == nil && found {
			if decoded, ok := eventOfRecord(rec); ok {
				return decoded, true
			}
		}
	}
	if rec, found, err := r.store.Get(ctx, durable.Framework(), id); err == nil && found {
		if decoded, ok := eventOfRecord(rec); ok {
			return decoded, true
		}
	}
	return event.Event{}, false
}

// SessionFact reads one committed event in addr by identity without scanning the whole chain.
func (r *Run) SessionFact(addr event.Address, id event.EventID) (event.Event, bool) {
	if r == nil || id == "" {
		return event.Event{}, false
	}
	if evt, ok := r.lookupCachedEvent(id); ok && (!addr.IsComplete() || evt.Owner == addr) {
		return evt, true
	}
	if r.store != nil && addr.IsComplete() {
		if rec, found, err := r.store.Get(context.Background(), durable.Session(addr), id); err == nil && found {
			return eventOfRecord(rec)
		}
		return event.Event{}, false
	}
	return r.lookupEvent(id)
}

// SessionFactHeader reads the committed durable FactHeader of id within addr.
func (r *Run) SessionFactHeader(addr event.Address, id event.EventID) (durable.FactHeader, bool) {
	if r == nil || r.store == nil || id == "" {
		return durable.FactHeader{}, false
	}
	scope := durable.Framework()
	if addr.IsComplete() {
		scope = durable.Session(addr)
	}
	rec, found, err := r.store.Get(context.Background(), scope, id)
	if err != nil || !found {
		return durable.FactHeader{}, false
	}
	return rec.Header, true
}

// eventOfRecord decodes one fact record as an event; non-event records decode as false.
func eventOfRecord(rec durable.FactRecord) (event.Event, bool) {
	if rec.Header.Type == task.TaskRecordFactType {
		return event.Event{}, false
	}
	body, err := memory.DecodeEventBody(rec.Body)
	if err != nil || body.Key != rec.Header.ID {
		return event.Event{}, false
	}
	evt := body.Event()
	if evt.Timestamp.IsZero() {
		evt.Timestamp = rec.Header.Timestamp
	}
	return evt, true
}

type chainScanAnchor struct {
	eventCount int
	rawOffset  int
	anchor     event.EventID
}

func (r *Run) rememberChainAnchorLocked(addr event.Address, next chainScanAnchor) {
	if r.chainAnchors == nil {
		r.chainAnchors = map[event.Address]chainScanAnchor{}
	}
	if _, existed := r.chainAnchors[addr]; !existed {
		r.chainOrder = append(r.chainOrder, addr)
	}
	r.chainAnchors[addr] = next
	for len(r.chainAnchors) > runHistoryCacheLimit && len(r.chainOrder) > 0 {
		delete(r.chainAnchors, r.chainOrder[0])
		r.chainOrder = r.chainOrder[1:]
	}
}

func sortFactRecords(records []durable.FactRecord) {
	sort.SliceStable(records, func(i, j int) bool {
		if records[i].Header.Seq != records[j].Header.Seq {
			return records[i].Header.Seq < records[j].Header.Seq
		}
		return records[i].Header.ID < records[j].Header.ID
	})
}

// SessionFactsSince incrementally scans facts of addr past (offset, anchor)
// when anchor matches the committed event at offset-1, falling back to a full
// scan with reset=true only on initial load or chain rewrite.
func (r *Run) SessionFactsSince(addr event.Address, offset int, anchor event.EventID) ([]event.Event, bool) {
	if r == nil || r.store == nil {
		return nil, offset > 0
	}
	if !addr.IsComplete() {
		return r.sessionEvents(addr), true
	}
	scope := durable.Session(addr)
	if offset > 0 && anchor != "" {
		rawStart := offset - 1
		r.historyMu.Lock()
		if saved, ok := r.chainAnchors[addr]; ok && saved.eventCount == offset && saved.anchor == anchor && saved.rawOffset > 0 {
			rawStart = saved.rawOffset - 1
		}
		r.historyMu.Unlock()

		if records, err := r.store.Scan(context.Background(), durable.ScanQuery{Scope: scope, Offset: rawStart}); err == nil && len(records) > 0 {
			sortFactRecords(records)
			if firstEvt, ok := eventOfRecord(records[0]); ok && firstEvt.Key == anchor {
				delta := make([]event.Event, 0, len(records)-1)
				lastKey := anchor
				for _, rec := range records[1:] {
					if evt, ok := eventOfRecord(rec); ok {
						delta = append(delta, evt)
						if evt.Key != "" {
							lastKey = evt.Key
						} else {
							lastKey = ""
						}
					}
				}
				r.historyMu.Lock()
				r.rememberChainAnchorLocked(addr, chainScanAnchor{
					eventCount: offset + len(delta),
					rawOffset:  rawStart + len(records),
					anchor:     lastKey,
				})
				r.historyMu.Unlock()
				return delta, false
			}
		}
	}

	records, err := r.store.Scan(context.Background(), durable.ScanQuery{Scope: scope})
	if err != nil {
		return nil, offset > 0
	}
	sortFactRecords(records)
	all := make([]event.Event, 0, len(records))
	for _, rec := range records {
		if evt, ok := eventOfRecord(rec); ok {
			all = append(all, evt)
		}
	}
	if len(all) > 0 {
		r.historyMu.Lock()
		r.rememberChainAnchorLocked(addr, chainScanAnchor{
			eventCount: len(all),
			rawOffset:  len(records),
			anchor:     all[len(all)-1].Key,
		})
		r.historyMu.Unlock()
	}
	if offset > 0 && anchor != "" && len(all) >= offset && all[offset-1].Key == anchor {
		return append([]event.Event(nil), all[offset:]...), false
	}
	return all, true
}

// sessionEvents reads every committed event of one address scope in commit order.
func (r *Run) sessionEvents(addr event.Address) []event.Event {
	if r == nil || r.store == nil {
		return nil
	}
	scopes := r.matchingScopes(addr)
	if addr.IsComplete() {
		scopes = []durable.Scope{durable.Session(addr)}
	}
	var out []event.Event
	for _, scope := range scopes {
		records, err := r.store.Scan(context.Background(), durable.ScanQuery{Scope: scope})
		if err != nil {
			continue
		}
		sortFactRecords(records)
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
	if r == nil || r.store == nil {
		return nil
	}
	scopes, err := r.store.ListScopes(context.Background())
	if err != nil {
		return nil
	}
	var out []durable.Scope
	for _, scope := range scopes {
		sessionAddr, isSession := scope.Address()
		if !isSession || (addr.AgentID != "" && sessionAddr.AgentID != addr.AgentID) || (addr.SessionID != "" && sessionAddr.SessionID != addr.SessionID) {
			continue
		}
		out = append(out, scope)
	}
	return out
}

// delegatedInstructionOf returns the explicit instruction committed for a delegated sub-session, if any.
func (r *Run) delegatedInstructionOf(ctx context.Context, addr event.Address) (string, bool, error) {
	if r == nil || r.store == nil || !addr.IsComplete() {
		return "", false, nil
	}
	if !strings.Contains(string(addr.SessionID), "#sub:") {
		return "", false, nil
	}
	key := event.EventID("delegated-" + string(addr.AgentID) + "@" + string(addr.SessionID) + "-instruction")
	rec, found, err := r.store.Get(ctx, durable.Session(addr), key)
	if err != nil {
		return "", false, err
	}
	if !found {
		return "", false, nil
	}
	evt, decoded := eventOfRecord(rec)
	if !decoded || evt.Message.Role != model.RoleSystem || strings.TrimSpace(evt.Message.Content) == "" {
		return "", false, nil
	}
	if evt.Meta["delegated_part"] != "instruction" {
		return "", false, nil
	}
	return evt.Message.Content, true, nil
}

// isInternalFactType reports internal mechanism facts excluded from conversational replay.
func isInternalFactType(typ string) bool {
	switch typ {
	case "compress.request", "compress.product", "checkpoint.slice", task.TaskRecordFactType,
		"delivery.settlement", "tagent.approval.fact", "tagent.approval.request", event.TypeFileFact, "final_round.request":
		return true
	}
	return false
}

func isDrivingHistoryEvent(evt event.Event) bool {
	if evt.Type == event.TypeExternalInput {
		switch evt.Meta["delegated_part"] {
		case "instruction", "material":
			return false
		}
		return true
	}
	return evt.Type == event.TypeFeedback && evt.Meta[event.MetaKeyTriggerSource] == "task"
}

func parseConsumedInputIDs(meta map[string]string) ([]event.EventID, bool) {
	raw, ok := meta[event.MetaKeyInputEvents]
	if !ok {
		return nil, false
	}
	var ids []event.EventID
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		return nil, false
	}
	out := make([]event.EventID, 0, len(ids))
	seen := make(map[event.EventID]bool, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

func rebuildClosedHistory(entry *sessionHistoryCache) {
	if entry.lastOutputIdx < 0 {
		entry.closed = nil
		entry.builtAtOutput = -1
		entry.builtConsumed = len(entry.consumedKeys)
		return
	}
	if entry.builtAtOutput == entry.lastOutputIdx && entry.builtConsumed == len(entry.consumedKeys) {
		return
	}
	closed := make([]model.Message, 0, entry.lastOutputIdx+1)
	for _, item := range entry.items[:entry.lastOutputIdx+1] {
		if item.isDriving && item.key != "" && !entry.consumedKeys[item.key] {
			continue
		}
		if item.isOutput && strings.TrimSpace(item.msg.Content) == "" && len(item.msg.ToolCalls) == 0 {
			continue
		}
		closed = append(closed, item.msg)
	}
	entry.closed = closed
	entry.builtAtOutput = entry.lastOutputIdx
	entry.builtConsumed = len(entry.consumedKeys)
}

// appendHistoryRecord folds one ordered fact record into the incremental session history cache.
func appendHistoryRecord(entry *sessionHistoryCache, rec durable.FactRecord) {
	isOutput := rec.Header.Type == event.TypeAgentOutput
	var decodedEvt event.Event
	var decodedOK bool
	if isOutput || (!isInternalFactType(rec.Header.Type) && rec.Header.Meta["delegated_part"] != "instruction") {
		decodedEvt, decodedOK = eventOfRecord(rec)
	}
	if decodedOK && isDrivingHistoryEvent(decodedEvt) && decodedEvt.Key != "" {
		entry.priorDriving = append(entry.priorDriving, decodedEvt.Key)
	}
	if decodedOK && !isInternalFactType(rec.Header.Type) && rec.Header.Meta["delegated_part"] != "instruction" &&
		!isInternalFactType(decodedEvt.Type) && decodedEvt.Meta["delegated_part"] != "instruction" &&
		!(rec.Header.Type == event.TypeGovernance && rec.Header.Meta["subtype"] == "audit") &&
		!(decodedEvt.Type == event.TypeGovernance && decodedEvt.Meta["subtype"] == "audit") {
		msg := decodedEvt.Message
		if msg.Role == "" {
			switch decodedEvt.Type {
			case event.TypeThinkingPlan, event.TypeAgentOutput:
				msg.Role = model.RoleAssistant
			case event.TypeActionCommand, event.TypeTaskSettled:
				msg.Role = model.RoleTool
			default:
				msg.Role = model.RoleUser
			}
		}
		projEntry := replay.ProjectionEntry{Key: decodedEvt.Key, Type: decodedEvt.Type, Summary: rec.Header.Summary, Content: msg.Content, Time: decodedEvt.Timestamp}
		if entry.proj.Append(context.Background(), projEntry) && msg.Role != model.RoleSystem {
			entry.items = append(entry.items, cachedHistoryItem{
				key:       decodedEvt.Key,
				isDriving: isDrivingHistoryEvent(decodedEvt),
				isOutput:  decodedEvt.Type == event.TypeAgentOutput,
				msg:       msg,
			})
		}
	}
	if isOutput {
		meta := rec.Header.Meta
		if decodedOK && len(decodedEvt.Meta) > 0 {
			meta = decodedEvt.Meta
		}
		if ids, ok := parseConsumedInputIDs(meta); ok {
			for _, id := range ids {
				entry.consumedKeys[id] = true
			}
		} else {
			for _, id := range entry.priorDriving {
				entry.consumedKeys[id] = true
			}
		}
		entry.lastOutputIdx = len(entry.items) - 1
	}
	if rec.Header.Seq > entry.lastSeq {
		entry.lastSeq = rec.Header.Seq
	}
	entry.recordCount++
}

// replayClosedHistory incrementally replays closed conversational turns of addr in commit Seq order, failing closed on store errors.
func (r *Run) replayClosedHistory(ctx context.Context, addr event.Address) ([]model.Message, error) {
	if r == nil || r.store == nil || !addr.IsComplete() {
		return nil, nil
	}
	scope := durable.Session(addr)
	for {
		r.historyMu.Lock()
		offset, lastSeq := 0, int64(0)
		if cached := r.historyCache[addr]; cached != nil {
			offset, lastSeq = cached.recordCount, cached.lastSeq
		}
		r.historyMu.Unlock()

		records, err := r.store.Scan(ctx, durable.ScanQuery{Scope: scope, Offset: offset})
		if err != nil {
			return nil, err
		}
		reset := false
		if offset > 0 && len(records) > 0 && records[0].Header.Seq <= lastSeq {
			if records, err = r.store.Scan(ctx, durable.ScanQuery{Scope: scope}); err != nil {
				return nil, err
			}
			reset = true
		}
		sort.SliceStable(records, func(i, j int) bool { return records[i].Header.Seq < records[j].Header.Seq })

		r.historyMu.Lock()
		if r.historyCache == nil {
			r.historyCache = map[event.Address]*sessionHistoryCache{}
		}
		entry := r.historyCache[addr]
		if !reset && ((entry == nil && offset != 0) || (entry != nil && entry.recordCount != offset)) {
			r.historyMu.Unlock()
			continue
		}
		if entry == nil || reset {
			entry = &sessionHistoryCache{
				proj:          replay.NewReplayProjection(),
				consumedKeys:  map[event.EventID]bool{},
				lastOutputIdx: -1,
				builtAtOutput: -1,
			}
			if _, existed := r.historyCache[addr]; !existed {
				r.historyOrder = append(r.historyOrder, addr)
			}
			r.historyCache[addr] = entry
			for len(r.historyCache) > runHistoryCacheLimit && len(r.historyOrder) > 0 {
				delete(r.historyCache, r.historyOrder[0])
				r.historyOrder = r.historyOrder[1:]
			}
		}
		for _, rec := range records {
			appendHistoryRecord(entry, rec)
		}
		rebuildClosedHistory(entry)
		out := slices.Clone(entry.closed)
		r.historyMu.Unlock()
		return out, nil
	}
}

// requestBoundary fixes prompt files, replays closed session turns, and returns the boundary view.
func (r *Run) requestBoundary(ctx context.Context, boundary agent.RequestBoundary) (agent.BoundaryView, error) {
	if boundary.Chain.Address.SessionID == "" {
		return agent.BoundaryView{}, agent.ErrRequestChainSessionRequired
	}
	var segments, visibleSkills []string
	version := ""
	customPrompt, hasCustom, err := r.delegatedInstructionOf(ctx, boundary.Chain.Address)
	if err != nil {
		return agent.BoundaryView{}, err
	}
	if hasCustom {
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
		if len(fileVersions) == 1 && version == "" {
			version = fileVersions[0]
		} else if len(fileVersions) > 1 {
			hasher := sha256.New()
			for _, fv := range fileVersions {
				_, _ = hasher.Write([]byte(fv + "\n"))
			}
			version = hex.EncodeToString(hasher.Sum(nil))
		}
	}
	if resources, ok := boundary.Binding.Set.(*state.ToolResources); ok {
		for _, load := range resources.SkillLoads() {
			if load.Loaded && strings.TrimSpace(load.Body) != "" {
				segments = append(segments, fmt.Sprintf("## Skill: %s\n%s", load.Skill, load.Body))
				visibleSkills = append(visibleSkills, load.Skill)
			}
		}
	}
	history, err := r.replayClosedHistory(ctx, boundary.Chain.Address)
	if err != nil {
		return agent.BoundaryView{}, err
	}
	view := agent.BoundaryView{
		Messages:      history,
		PromptVersion: version,
		VisibleSkills: visibleSkills,
	}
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
func (r *Run) triggerDelivery(ctx context.Context, evt event.Event) {
	if r == nil || r.deliveryConsumer == nil || !evt.Owner.IsComplete() ||
		(r.deliveryAgents != nil && evt.Owner.AgentID != "" && !r.deliveryAgents[evt.Owner.AgentID]) ||
		strings.Contains(string(evt.Owner.SessionID), "#sub:") ||
		strings.TrimSpace(evt.Message.Content) == "" || evt.Meta[event.MetaPrefix+"delivery_owed"] != "1" {
		return
	}
	obligation := "delivery-" + string(evt.Key)
	_, _ = r.deliveryConsumer.Deliver(ctx, obligation, plugin.DeliveryPayload{
		ObligationID: obligation, Target: evt.Owner, Content: evt.Message.Content,
		TriggerSource: evt.Meta[event.MetaPrefix+"delivery_lineage"],
		Meta:          map[string]string{"event_key": string(evt.Key)},
	})
}

// deliveryPending reports whether the delivery account still owes one address.
func (r *Run) deliveryPending(addr event.Address) bool {
	if r == nil || r.deliveryConsumer == nil || !addr.IsComplete() {
		return false
	}
	for _, ob := range r.deliveryConsumer.Obligations() {
		if target := ob.Delivery.Target; target == addr || (target.SessionID == addr.SessionID && addr.AgentID == "") {
			return true
		}
	}
	return false
}

// finalRoundPolicies maps every declared watchdog budget onto the loop policy table.
func finalRoundPolicies(decl *config.Declaration) map[event.AgentID]agent.FinalRoundPolicy {
	out := make(map[event.AgentID]agent.FinalRoundPolicy)
	if decl == nil {
		return out
	}
	for _, spec := range decl.Agents {
		if spec.FinalRound == (config.FinalRoundSpec{}) {
			continue
		}
		policy := agent.FinalRoundPolicy{MaxRounds: spec.FinalRound.MaxRounds, Prompt: spec.FinalRound.Prompt}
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

// runReading answers the runtime inventory from the owners that hold the facts.
type runReading struct{ run *Run }

var _ query.Reading = runReading{}

func (q runReading) Agents(context.Context) ([]event.AgentID, error) {
	if q.run == nil || q.run.bindings == nil {
		return nil, ErrHostClosed
	}
	return q.run.bindings.AgentIDs(), nil
}

func (q runReading) Sites(ctx context.Context) ([]query.SiteReading, error) {
	if q.run == nil {
		return nil, ErrHostClosed
	}
	addresses := q.run.trackedAddresses(ctx)
	out := make([]query.SiteReading, 0, len(addresses))
	for _, addr := range addresses {
		invocation, decision, held := q.run.loop.InFlightModel(addr)
		out = append(out, query.SiteReading{Address: addr, Instance: q.run.instance, Invocation: invocation, Decision: decision, Held: held})
	}
	return out, nil
}

func (q runReading) Tasks(_ context.Context) ([]query.TaskReading, error) {
	if q.run == nil || q.run.taskRegistry == nil {
		return nil, ErrHostClosed
	}
	entries := q.run.taskRegistry.AllTasks()
	out := make([]query.TaskReading, 0, len(entries))
	for _, e := range entries {
		out = append(out, query.TaskReading{TaskID: e.TaskID, Spec: e.Spec, Status: e.Status, Consumed: e.Consumed, ResultEvent: e.ResultEvent})
	}
	return out, nil
}
