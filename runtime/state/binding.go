package state

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

var (
	// ErrBindingsEmpty reports a static binding table built over no agent entry.
	ErrBindingsEmpty = errors.New("state: the binding table carries no agent binding")
	// ErrAgentIDMissing reports a binding entry whose agent identity is empty.
	ErrAgentIDMissing = errors.New("state: a binding entry names no agent identity")
	// ErrBindingIncomplete reports a binding entry that carries no model, so no
	// request could ever execute on it.
	ErrBindingIncomplete = errors.New("state: the agent binding carries no model")
	// ErrAgentUnknown reports a lookup of an agent the binding table does not hold.
	ErrAgentUnknown = errors.New("state: no binding is held for the named agent")
	// ErrBindingHolderMissing reports an owner resolution built beside no binding
	// table.
	ErrBindingHolderMissing = errors.New("state: the binding holder is missing")
)

// AgentBinding is the live binding of one agent: the native model, tools and
// ordered plugin pipeline a request executes with, together with the prompt
// source and the tool-set connection.
//
// The binding is constructed once at process startup and served read-only for
// the whole process lifetime; no request mutates the table or swaps a binding
// underneath another request.
type AgentBinding struct {
	// Model is the native model the agent runs against.
	Model model.Model
	// Tools lists the native tools visible to the agent.
	Tools []trpctool.Tool
	// Flow is the composed request/call/delivery/observer pipeline of the agent.
	Flow *plugin.Flow
	// PromptSource is the prompt source of the agent.
	PromptSource PromptSource
	// FileSource reads the prompt files the binding names at each request
	// boundary; nil leaves the boundary reading PromptSource.Root when stated.
	FileSource *FileSource
	// Set is the tool-set connection of the agent.
	Set trpctool.ToolSet
	// scoped carries the session-scoped tool face of a self-reflecting host.
	// It stays unexported so the binding keeps its closed exported field set;
	// WithScopedFace sets it and ToolFace reads it.
	scoped scopedFace
}

// scopedFace names the dedicated reflection session of a self-reflecting host
// and the tools only that session may see. It is one unexported field on the
// binding, so a request scopes the tool face without widening the exported
// surface of the binding.
type scopedFace struct {
	session event.SessionID
	only    []string
}

// PromptSource is the prompt source of one agent: the structural binding that
// names which files the prompt is assembled from, in order, and the content
// version fixed for one request.
type PromptSource struct {
	// Root is the directory the prompt files are read under at the request
	// boundary. An empty root leaves prompt reads to the binding's FileSource.
	Root string
	// Files is the ordered structural binding of prompt and skill files.
	Files []config.FileRef
	// Version is the content version fixed at the request boundary.
	Version string
}

// Bindings is the static, read-only agent binding table assembled once at
// process startup and served for the whole process lifetime.
//
// The table carries no lock and no write path: its map and every binding it
// serves are fixed at construction, so concurrent readers never contend and
// no caller observes a partial table. A lookup of an agent the table does not
// hold is refused by name with ErrAgentUnknown.
type Bindings struct {
	agents map[event.AgentID]AgentBinding
	order  []event.AgentID
	skills *SkillLedger
}

// NewBindings builds one immutable binding table from the given entries. An
// empty or nil entry set, an empty agent identity and an entry carrying no
// model are each refused by name. The map and every slice of every binding are
// copied before the table is frozen, so mutating the caller's inputs later
// reaches neither the table nor any read from it.
func NewBindings(entries map[event.AgentID]AgentBinding) (*Bindings, error) {
	if len(entries) == 0 {
		return nil, ErrBindingsEmpty
	}
	ids := make([]event.AgentID, 0, len(entries))
	for id := range entries {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out := &Bindings{
		agents: make(map[event.AgentID]AgentBinding, len(entries)),
		order:  make([]event.AgentID, 0, len(entries)),
		skills: NewSkillLedger(),
	}
	for _, id := range ids {
		if id == "" {
			return nil, ErrAgentIDMissing
		}
		binding := entries[id]
		if binding.Model == nil {
			return nil, fmt.Errorf("%w: %s", ErrBindingIncomplete, id)
		}
		out.agents[id] = cloneAgentBinding(binding)
		out.order = append(out.order, id)
	}
	return out, nil
}

// cloneAgentBinding copies one binding's slices so the frozen table and every
// value it answers own their backing arrays.
func cloneAgentBinding(binding AgentBinding) AgentBinding {
	binding.Tools = slices.Clone(binding.Tools)
	binding.PromptSource.Files = slices.Clone(binding.PromptSource.Files)
	binding.scoped.only = slices.Clone(binding.scoped.only)
	return binding
}

// SkillLedger answers the instance-scoped skill ledger this binding table owns:
// loaded skill bodies are filed per complete (agent, session) address, so two
// binding tables holding the same agent identities never share a loaded skill.
func (b *Bindings) SkillLedger() *SkillLedger {
	if b == nil {
		return nil
	}
	return b.skills
}

// Get returns the binding held for the given agent, or ErrAgentUnknown when
// the table holds no entry for it. The returned binding carries its own slice
// copies, so a caller's edits never reach the table.
func (b *Bindings) Get(id event.AgentID) (AgentBinding, error) {
	binding, ok := b.Lookup(id)
	if !ok {
		return AgentBinding{}, fmt.Errorf("%w: %s", ErrAgentUnknown, id)
	}
	return binding, nil
}

// Lookup returns the binding held for the given agent and whether the table
// holds one. The returned binding carries its own slice copies.
func (b *Bindings) Lookup(id event.AgentID) (AgentBinding, bool) {
	if b == nil {
		return AgentBinding{}, false
	}
	binding, ok := b.agents[id]
	if !ok {
		return AgentBinding{}, false
	}
	return cloneAgentBinding(binding), true
}

// AgentIDs returns the agent identities the table holds in sorted order as a
// copy the caller owns.
func (b *Bindings) AgentIDs() []event.AgentID {
	if b == nil {
		return nil
	}
	return slices.Clone(b.order)
}

// Len reports how many agent bindings the table holds.
func (b *Bindings) Len() int {
	if b == nil {
		return 0
	}
	return len(b.order)
}

// ToolFace reports the native tools one binding's request carries beside the
// order their definitions are emitted in: the tools carried with the binding
// in name order first, then the tools registered on its resources after the
// binding was built, in registration order. Both the request's tool map and
// the environment block's tool list read this one face, so a model never reads
// a tool name it cannot call. Keeping the later-registered tools behind the
// binding's own ones also keeps the provider-side prefix cache valid for the
// larger stable part of the request.
// - A named session reads the session-scoped face: reflection-only tools are dropped for every session other than the binding's dedicated reflection session; a call that names no session reads the full face.
func ToolFace(binding AgentBinding, session ...event.SessionID) (map[string]trpctool.Tool, []string) {
	var visible []string
	var narrowed bool
	if resources, ok := binding.Set.(*ToolResources); ok {
		selection := resources.Visible()
		if selection.Tools != nil {
			visible = selection.Tools
			narrowed = true
		}
	}
	tools := make(map[string]trpctool.Tool, len(binding.Tools))
	stable := make([]string, 0, len(binding.Tools))
	for _, t := range binding.Tools {
		if t == nil || t.Declaration() == nil {
			continue
		}
		name := t.Declaration().Name
		if narrowed && !slices.Contains(visible, name) {
			continue
		}
		if _, held := tools[name]; held {
			continue
		}
		tools[name] = t
		stable = append(stable, name)
	}
	sort.Strings(stable)
	order := append([]string(nil), stable...)
	resources, ok := binding.Set.(*ToolResources)
	if ok {
		for _, t := range resources.Tools(context.Background()) {
			if t == nil || t.Declaration() == nil {
				continue
			}
			name := t.Declaration().Name
			if narrowed && !slices.Contains(visible, name) {
				continue
			}
			if _, held := tools[name]; held {
				continue
			}
			tools[name] = t
			order = append(order, name)
		}
	}
	return scopedToolFace(binding, tools, order, session)
}

// scopedToolFace applies the session-scoped reflection filter to one assembled
// face: reflection-only tools stay visible only to the binding's dedicated
// reflection session and are dropped for every other named session.
func scopedToolFace(binding AgentBinding, tools map[string]trpctool.Tool, order []string, session []event.SessionID) (map[string]trpctool.Tool, []string) {
	if len(session) == 0 || binding.scoped.session == "" || len(binding.scoped.only) == 0 || session[0] == binding.scoped.session {
		return tools, order
	}
	hidden := make(map[string]bool, len(binding.scoped.only))
	for _, name := range binding.scoped.only {
		hidden[name] = true
	}
	filtered := make(map[string]trpctool.Tool, len(tools))
	for name, tool := range tools {
		if !hidden[name] {
			filtered[name] = tool
		}
	}
	kept := make([]string, 0, len(order))
	for _, name := range order {
		if !hidden[name] {
			kept = append(kept, name)
		}
	}
	return filtered, kept
}
