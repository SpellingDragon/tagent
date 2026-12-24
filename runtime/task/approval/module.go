package approval

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

type routedApprovalCommitter struct {
	mu      sync.Mutex
	store   durable.FactStore
	byAgent map[event.AgentID]plugin.ScopedFactCommitter
}

func (r *routedApprovalCommitter) bind(agentID event.AgentID, committer plugin.ScopedFactCommitter) {
	if agentID == "" || committer == nil {
		return
	}
	r.mu.Lock()
	r.byAgent[agentID] = committer
	r.mu.Unlock()
}

func (r *routedApprovalCommitter) hasAny() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.byAgent) > 0
}

func (r *routedApprovalCommitter) commit(ctx context.Context, record durable.FactRecord) (durable.CommittedFact, error) {
	var targetAddr event.Address
	var target plugin.ScopedFactCommitter
	r.mu.Lock()
	if record.Header.Scope.IsFramework() {
		for _, candidate := range r.byAgent {
			if candidate != nil {
				target = candidate
				break
			}
		}
	} else if addr, ok := record.Header.Scope.Address(); ok && addr.IsComplete() {
		targetAddr = addr
		target = r.byAgent[addr.AgentID]
	} else {
		r.mu.Unlock()
		return durable.CommittedFact{}, durable.ErrScopeIncomplete
	}
	store := r.store
	r.mu.Unlock()

	if target != nil {
		committed, err := target.CommitFact(ctx, plugin.PendingFact{
			ID:        record.Header.ID,
			Target:    targetAddr,
			Timestamp: record.Header.Timestamp,
			Type:      record.Header.Type,
			Summary:   record.Header.Summary,
			Meta:      record.Header.Meta,
			Body:      record.Body,
		})
		if err != nil {
			return durable.CommittedFact{}, err
		}
		return durable.CommittedFact{
			Header: durable.FactHeader{
				ID:        committed.ID,
				Scope:     record.Header.Scope,
				Seq:       committed.Seq,
				Timestamp: committed.Timestamp,
				Type:      committed.Type,
				BodyLen:   committed.BodyLen,
				Summary:   committed.Summary,
				Meta:      committed.Meta,
			},
		}, nil
	}
	if store == nil {
		return durable.CommittedFact{}, fmt.Errorf("%w: scope %s", plugin.ErrScopeUnauthorized, record.Header.Scope)
	}
	res, err := store.AppendCommitted(ctx, record.Header.Scope, record)
	if err != nil {
		return durable.CommittedFact{}, err
	}
	if len(res) == 0 {
		return durable.CommittedFact{}, nil
	}
	return res[0], nil
}

// Module is the standard plugin module registered under the approval name.
type Module struct {
	store durable.FactStore

	mu      sync.Mutex
	router  *routedApprovalCommitter
	manager *ApprovalManager
	ttl     time.Duration
}

// NewModule constructs the standard approval module over one fact store.
func NewModule(store durable.FactStore) *Module {
	return &Module{
		store:  store,
		router: &routedApprovalCommitter{store: store, byAgent: map[event.AgentID]plugin.ScopedFactCommitter{}},
	}
}

// Name answers the plugin registry name of the approval module.
func (m *Module) Name() string { return ModuleName }

// Build validates params and builds the approval bundle sharing one ApprovalManager across agents.
func (m *Module) Build(ctx context.Context, env plugin.ModuleEnv, params map[string]any) (plugin.Bundle, error) {
	if err := ctx.Err(); err != nil {
		return plugin.Bundle{}, err
	}
	ttl, required, err := decodeApprovalParams(params)
	if err != nil {
		return plugin.Bundle{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if env.Committer != nil {
		m.router.bind(env.AgentID, env.Committer)
	}
	if m.manager != nil {
		if ttl != m.ttl {
			return plugin.Bundle{}, fmt.Errorf("%w: conflicting approval ttl (%s vs %s)", ErrInvalidParams, m.ttl, ttl)
		}
		if m.router.hasAny() {
			m.manager.BindFactCommitter(m.router.commit)
		}
	} else {
		opts := []ApprovalOption{WithApprovalStore(m.store)}
		if m.router.hasAny() {
			opts = append(opts, WithApprovalFactCommitter(m.router.commit))
		}
		m.manager = NewApprovalManager(ttl, opts...)
		m.ttl = ttl
	}
	hook := m.manager.CallHook()
	if len(required) > 0 {
		baseHook := hook
		hook = func(callCtx context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
			out, verdict, callErr := baseHook(callCtx, in)
			if callErr != nil || !verdict.IsAllow() {
				return out, verdict, callErr
			}
			if required[in.ToolName] {
				return out, plugin.Hold("call requires approval", "approval.required", ""), nil
			}
			return out, verdict, nil
		}
	}
	return plugin.Bundle{
		Name:      ModuleName,
		CallHooks: []plugin.CallHook{hook},
		Consumers: []plugin.StatefulConsumer{m.manager},
	}, nil
}

func decodeApprovalParams(params map[string]any) (time.Duration, map[string]bool, error) {
	var ttl time.Duration
	var required map[string]bool
	for key, raw := range params {
		switch key {
		case "ttl":
			switch value := raw.(type) {
			case string:
				parsed, err := time.ParseDuration(value)
				if err != nil {
					return 0, nil, fmt.Errorf("%w: ttl: %v", ErrInvalidParams, err)
				}
				ttl = parsed
			case time.Duration:
				ttl = value
			default:
				return 0, nil, fmt.Errorf("%w: ttl expects a duration", ErrInvalidParams)
			}
			if ttl < 0 {
				return 0, nil, fmt.Errorf("%w: ttl cannot be negative", ErrInvalidParams)
			}
		case "required_tools":
			parsed, err := decodeRequiredTools(raw)
			if err != nil {
				return 0, nil, err
			}
			required = parsed
		default:
			return 0, nil, fmt.Errorf("%w: unknown approval parameter %q", ErrInvalidParams, key)
		}
	}
	return ttl, required, nil
}

func decodeRequiredTools(raw any) (map[string]bool, error) {
	out := map[string]bool{}
	switch list := raw.(type) {
	case []string:
		for _, item := range list {
			if name := strings.TrimSpace(item); name != "" {
				out[name] = true
			}
		}
	case []any:
		for _, item := range list {
			str, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("%w: required_tools expects strings", ErrInvalidParams)
			}
			if name := strings.TrimSpace(str); name != "" {
				out[name] = true
			}
		}
	default:
		return nil, fmt.Errorf("%w: required_tools expects a string list", ErrInvalidParams)
	}
	return out, nil
}
