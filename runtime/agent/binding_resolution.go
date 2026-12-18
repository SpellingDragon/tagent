package agent

import (
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/runtime/state"
)

// instanceBinding is the binding summary one mounted consumer lends to the
// observation pass: the instance-level flow and prompt version its facts
// belong to. It stays readable after the consumer leaves the live registry, so
// a late fact of the address still resolves the same flow.
type instanceBinding struct {
	flow          *plugin.Flow
	promptVersion string
}

// inheritDeclaredBinding fills every field a delegated binding left empty from
// the static binding of the declared target agent; a field the binding already
// carries stays its own.
func inheritDeclaredBinding(binding, declared state.AgentBinding) state.AgentBinding {
	if binding.Model == nil {
		binding.Model = declared.Model
	}
	if binding.Flow == nil {
		binding.Flow = declared.Flow
	}
	if len(binding.Tools) == 0 {
		binding.Tools = declared.Tools
	}
	binding.PromptSource = inheritPromptSource(binding.PromptSource, declared.PromptSource)
	if binding.FileSource == nil {
		binding.FileSource = declared.FileSource
	}
	if binding.Set == nil {
		binding.Set = declared.Set
	}
	return binding
}

// inheritPromptSource fills each prompt source field the delegated binding left
// empty from the declared binding.
func inheritPromptSource(current, declared state.PromptSource) state.PromptSource {
	if len(current.Files) == 0 {
		current.Files = declared.Files
	}
	if current.Root == "" {
		current.Root = declared.Root
	}
	if current.Version == "" {
		current.Version = declared.Version
	}
	return current
}

// inheritIssuerBinding fills only the faces an ad-hoc sub-agent may inherit
// from its issuer: a missing model, flow or tool-set connection, and the file
// source when the binding names its own prompt files. The issuer's tool list
// and prompt files stay with the issuer.
func inheritIssuerBinding(binding, issuer state.AgentBinding) state.AgentBinding {
	if binding.Model == nil {
		binding.Model = issuer.Model
	}
	if binding.Flow == nil {
		binding.Flow = issuer.Flow
	}
	if len(binding.PromptSource.Files) > 0 && binding.FileSource == nil {
		binding.FileSource = issuer.FileSource
	}
	if binding.Set == nil {
		binding.Set = issuer.Set
	}
	return binding
}

// resolveDelegatedBinding resolves one delegated binding against the static
// table: a declared target receives every missing field of its own binding, an
// ad-hoc target inherits only what its issuer lends, and a still-missing flow
// reads the pipeline face of the site.
func (l *Loop) resolveDelegatedBinding(site event.Address, issuer event.AgentID, binding state.AgentBinding) state.AgentBinding {
	if l == nil || !site.IsComplete() {
		return binding
	}
	if l.bindings != nil {
		if declared, err := l.bindings.Get(site.AgentID); err == nil {
			binding = inheritDeclaredBinding(binding, declared)
		} else if issuer != "" && issuer != site.AgentID {
			if declared, err := l.bindings.Get(issuer); err == nil {
				binding = inheritIssuerBinding(binding, declared)
			}
		}
	}
	if binding.Flow == nil {
		if flow := l.pipelineFlow(site.AgentID); flow != nil {
			binding.Flow = flow
		}
	}
	return binding
}

// pipelineFlow reads the pipeline face of one agent, or nil beside no face or
// a refused assembly.
func (l *Loop) pipelineFlow(agentID event.AgentID) *plugin.Flow {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	pipelines := l.pipelines
	l.mu.Unlock()
	if pipelines == nil {
		return nil
	}
	flow, err := pipelines(agentID)
	if err != nil {
		return nil
	}
	return flow
}

// flowForAgent answers the flow of one agent from the static binding table with
// the pipeline face as fallback, so a decision never runs without the flow the
// agent declares.
func (l *Loop) flowForAgent(agentID event.AgentID) *plugin.Flow {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	bindings := l.bindings
	pipelines := l.pipelines
	l.mu.Unlock()
	if bindings != nil {
		if binding, err := bindings.Get(agentID); err == nil && binding.Flow != nil {
			return binding.Flow
		}
	}
	if pipelines != nil {
		if flow, err := pipelines(agentID); err == nil {
			return flow
		}
	}
	return nil
}

// rememberInstanceBinding records the flow and prompt version one mounted
// consumer lends to its address. The record is bounded with FIFO eviction, so
// late facts of forgotten addresses stay readable without growing the loop
// forever.
func (l *Loop) rememberInstanceBinding(addr event.Address, bound *state.AgentBinding) {
	if l == nil || bound == nil || !addr.IsComplete() {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.instanceBindings == nil {
		l.instanceBindings = map[event.Address]instanceBinding{}
	}
	entry := instanceBinding{flow: bound.Flow, promptVersion: bound.PromptSource.Version}
	if _, held := l.instanceBindings[addr]; held {
		l.instanceBindings[addr] = entry
		return
	}
	if len(l.instanceBindingOrder) < instanceBindingWindow {
		l.instanceBindingOrder = append(l.instanceBindingOrder, addr)
	} else {
		if l.instanceBindingNext >= len(l.instanceBindingOrder) {
			l.instanceBindingNext = 0
		}
		delete(l.instanceBindings, l.instanceBindingOrder[l.instanceBindingNext])
		l.instanceBindingOrder[l.instanceBindingNext] = addr
		l.instanceBindingNext = (l.instanceBindingNext + 1) % instanceBindingWindow
	}
	l.instanceBindings[addr] = entry
}
