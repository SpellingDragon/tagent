package assembly

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"github.com/SpellingDragon/tagent/memory"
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

// moduleEnv builds the base runtime directories, context window, and statically
// authorized capability handles handed to plugin modules at startup.
func (r *Run) moduleEnv(agentID event.AgentID) plugin.ModuleEnv {
	promptDir := r.workDir
	if r.decl != nil && r.decl.PromptDir != "" {
		promptDir = r.decl.PromptDir
	}
	spec, hasSpec := specOf(r.decl, agentID)
	contextWindow := 0
	var readNamespaces []string
	if hasSpec {
		contextWindow = spec.ContextWindow
		readNamespaces = spec.Memory.ReadNamespaces
	}
	allowedRead := make(map[event.AgentID]bool)
	for _, ns := range memory.PartitionsOf(string(agentID), readNamespaces) {
		allowedRead[event.AgentID(ns)] = true
	}
	allowedWake := map[event.AgentID]bool{agentID: true}
	if r.wakeTargets != nil {
		for target, permitted := range r.wakeTargets[agentID] {
			if permitted {
				allowedWake[target] = true
			}
		}
	}
	return plugin.ModuleEnv{
		AgentID:       agentID,
		WorkDir:       r.workDir,
		PromptDir:     promptDir,
		ContextWindow: contextWindow,
		Facts:         &scopedFactReader{run: r, allowed: allowedRead},
		Waker:         &scopedWaker{run: r, allowed: allowedWake},
	}
}

// wakeTargetsOf resolves each agent's static wake allowlist: itself plus any
// declared agent named in an enabled meditation mount's deliver_to parameter.
func wakeTargetsOf(decl *config.Declaration, mergedByAgent map[event.AgentID][]config.PluginMount) map[event.AgentID]map[event.AgentID]bool {
	declared := make(map[event.AgentID]bool, len(decl.Agents))
	for _, spec := range decl.Agents {
		declared[event.AgentID(spec.ID)] = true
	}
	out := make(map[event.AgentID]map[event.AgentID]bool, len(decl.Agents))
	for _, spec := range decl.Agents {
		id := event.AgentID(spec.ID)
		allowed := map[event.AgentID]bool{id: true}
		for _, mount := range mergedByAgent[id] {
			if mount.Disabled || strings.TrimSpace(mount.Name) != moduleMeditation {
				continue
			}
			for _, target := range stringListParam(mount.With["deliver_to"]) {
				targetID := event.AgentID(target)
				if declared[targetID] {
					allowed[targetID] = true
				}
			}
		}
		out[id] = allowed
	}
	return out
}

// stringListParam extracts trimmed non-empty strings from a []string or []any mount parameter.
func stringListParam(raw any) []string {
	switch values := raw.(type) {
	case []string:
		out := make([]string, 0, len(values))
		for _, v := range values {
			if trimmed := strings.TrimSpace(v); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(values))
		for _, v := range values {
			if text, ok := v.(string); ok {
				if trimmed := strings.TrimSpace(text); trimmed != "" {
					out = append(out, trimmed)
				}
			}
		}
		return out
	default:
		return nil
	}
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
	run     *Run
	allowed map[event.AgentID]bool
}

var _ plugin.ScopedFactReader = (*scopedFactReader)(nil)

// ListSessions enumerates non-reflection session addresses owned by an authorized agent.
func (s *scopedFactReader) ListSessions(ctx context.Context, agentID event.AgentID) ([]event.Address, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s == nil || s.run == nil || s.run.store == nil {
		return nil, ErrHostStorageMissing
	}
	if !s.allowed[agentID] {
		return nil, fmt.Errorf("%w: agent %q", plugin.ErrScopeUnauthorized, agentID)
	}
	return s.run.activeSessions(ctx, agentID), nil
}

// Get reads one committed fact when its session belongs to an authorized agent.
func (s *scopedFactReader) Get(ctx context.Context, session event.Address, id event.EventID) (plugin.CommittedFact, bool, error) {
	if err := ctx.Err(); err != nil {
		return plugin.CommittedFact{}, false, err
	}
	if s == nil || s.run == nil || s.run.store == nil {
		return plugin.CommittedFact{}, false, ErrHostStorageMissing
	}
	if !s.allowed[session.AgentID] {
		return plugin.CommittedFact{}, false, fmt.Errorf("%w: agent %q", plugin.ErrScopeUnauthorized, session.AgentID)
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

// Scan reads committed facts in one authorized session matching filter.
func (s *scopedFactReader) Scan(ctx context.Context, session event.Address, filter plugin.FactFilter) ([]plugin.CommittedFact, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s == nil || s.run == nil || s.run.store == nil {
		return nil, ErrHostStorageMissing
	}
	if !s.allowed[session.AgentID] {
		return nil, fmt.Errorf("%w: agent %q", plugin.ErrScopeUnauthorized, session.AgentID)
	}
	if !session.IsComplete() {
		return nil, durable.ErrScopeIncomplete
	}
	records, err := s.run.store.Scan(ctx, durable.ScanQuery{
		Scope:       durable.Session(session),
		Types:       append([]string(nil), filter.Types...),
		Since:       filter.Since,
		Until:       filter.Until,
		Offset:      filter.Offset,
		Limit:       filter.Limit,
		HeadersOnly: filter.HeadersOnly,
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

// WaitReady blocks until the host finishes startup recovery or closes.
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

// Wake drives one governed invocation on an authorized target session through Run.Invoke.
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
		Address:       req.Target,
		TriggerSource: req.TriggerSource,
		Input:         []model.Message{{Role: model.RoleUser, Content: req.Prompt}},
		InputMeta:     inputMeta,
	})
	return err
}

// indexCommittedFact forwards each fresh committed fact into the configured MemoryIndex.
func (r *Run) indexCommittedFact(ctx context.Context, obs plugin.FactObservation) error {
	if r == nil || r.memIndex == nil {
		return nil
	}
	scope, err := checkpoint.ScopeOfAddress(obs.Scope)
	if err != nil {
		return err
	}
	rec := durable.FactRecord{
		Header: durable.FactHeader{
			ID:            obs.Record.ID,
			Scope:         scope,
			Seq:           obs.Record.Seq,
			Timestamp:     obs.Record.Timestamp,
			Type:          obs.Record.Type,
			PayloadSHA256: obs.Record.PayloadSHA256,
			BodyLen:       obs.Record.BodyLen,
			Summary:       obs.Record.Summary,
			Meta:          cloneMeta(obs.Record.Meta),
		},
		Body: append([]byte(nil), obs.Record.Body...),
	}
	return r.memIndex.Index(ctx, scope, rec)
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
	record := durable.FactRecord{
		Header: durable.FactHeader{
			ID:            id,
			Scope:         scope,
			Timestamp:     time.Now().UTC(),
			Type:          factType,
			PayloadSHA256: hex.EncodeToString(sum[:]),
			BodyLen:       int64(len(body)),
			Summary:       factType + " " + string(id),
			Meta:          map[string]string{},
		},
		Body: append([]byte(nil), body...),
	}
	var (
		committed durable.CommittedFact
		err       error
	)
	if r.checkpoint != nil {
		committed, err = r.checkpoint.CommitFact(ctx, scope, record)
		if err != nil {
			return plugin.CommittedFact{}, err
		}
	} else {
		results, appendErr := r.store.AppendCommitted(ctx, scope, record)
		if appendErr != nil {
			return plugin.CommittedFact{}, appendErr
		}
		if len(results) != 1 {
			return plugin.CommittedFact{}, fmt.Errorf("tagent: append returned %d facts, want 1", len(results))
		}
		committed = results[0]
	}
	record.Header = committed.Header
	r.mu.Lock()
	if r.sites == nil {
		r.sites = map[event.Address]struct{}{}
	}
	r.sites[source] = struct{}{}
	r.mu.Unlock()
	if committed.Fresh && factType == task.TaskRecordFactType && r.loop != nil && !r.isClosing() {
		if fact, decodeErr := task.DecodeTaskFact(body); decodeErr == nil && fact.Transition == task.TransitionSettled {
			r.loop.WakeAddress(source)
		}
	}
	return checkpoint.CommittedFactOf(record), nil
}

// settleInterruptedTasks appends TaskSettled(StatusInterrupted) for every non-terminal task restored on cold boot.
func (r *Run) settleInterruptedTasks(ctx context.Context) error {
	if r == nil || r.taskRegistry == nil || r.checkpoint == nil {
		return nil
	}
	unsettled := r.taskRegistry.UnsettledTasks()
	for _, entry := range unsettled {
		if !entry.Spec.Source.IsComplete() {
			return fmt.Errorf("%w: unsettled task %s has incomplete source %v", task.ErrSpecMissing, entry.TaskID, entry.Spec.Source)
		}
		reason := "interrupted by host cold restart"
		body, err := task.EncodeSettledFact(entry.TaskID, task.StatusInterrupted, reason, "")
		if err != nil {
			return err
		}
		sum := sha256.Sum256(body)
		scope := durable.Session(entry.Spec.Source)
		record := durable.FactRecord{
			Header: durable.FactHeader{
				ID:            event.EventID("task-settled-" + string(entry.TaskID)),
				Scope:         scope,
				Timestamp:     time.Now().UTC(),
				Type:          task.TaskRecordFactType,
				PayloadSHA256: hex.EncodeToString(sum[:]),
				BodyLen:       int64(len(body)),
				Summary:       "task " + string(entry.TaskID) + " " + reason,
				Meta:          map[string]string{event.MetaKeyTaskID: string(entry.TaskID)},
			},
			Body: body,
		}
		if _, err := r.checkpoint.CommitFact(ctx, scope, record); err != nil {
			return err
		}
		r.mu.Lock()
		r.sites[entry.Spec.Source] = struct{}{}
		r.recoveredTasks = append(r.recoveredTasks, DiagnosticRecovery{
			TaskID:    entry.TaskID,
			Owner:     entry.Spec.Source.AgentID,
			Status:    task.StatusInterrupted,
			Recovered: true,
			Refusal:   reason,
		})
		r.mu.Unlock()
	}
	return nil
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
		committed, err = r.checkpoint.CommitFact(ctx, scope, record)
		if err != nil {
			return durable.CommittedFact{}, err
		}
	} else {
		results, appendErr := r.store.AppendCommitted(ctx, scope, record)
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

// eventOfRecord decodes one fact record as an event; task and non-event
// records decode as no event body.
func eventOfRecord(rec durable.FactRecord) (event.Event, bool) {
	if rec.Header.Type == task.TaskRecordFactType {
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
		invocation, decision, held := q.run.loop.InFlightModel(addr)
		out = append(out, query.SiteReading{
			Address:    addr,
			Instance:   q.run.instance,
			Invocation: invocation,
			Decision:   decision,
			Held:       held,
		})
	}
	return out, nil
}

// Tasks reports every task held by the single-ledger task registry.
func (q runReading) Tasks(_ context.Context) ([]query.TaskReading, error) {
	if q.run == nil || q.run.taskRegistry == nil {
		return nil, ErrHostClosed
	}
	entries := q.run.taskRegistry.AllTasks()
	out := make([]query.TaskReading, 0, len(entries))
	for _, entry := range entries {
		out = append(out, query.TaskReading{
			TaskID:      entry.TaskID,
			Spec:        entry.Spec,
			Status:      entry.Status,
			Consumed:    entry.Consumed,
			ResultEvent: entry.ResultEvent,
		})
	}
	return out, nil
}
