// builder resolves one sub-agent assembly into the live binding that the
// runtime/agent loop executes delegated turns on.
package subagent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"

	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"
	"trpc.group/trpc-go/trpc-agent-go/skill"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
	toolskill "trpc.group/trpc-go/trpc-agent-go/tool/skill"
)

// ModelResolver resolves one model reference name into the model it names.
type ModelResolver func(ctx context.Context, name string) (trpcmodel.Model, error)

// SkillResolver resolves one skill reference list into the repository holding them.
type SkillResolver func(ctx context.Context, names []string) (skill.Repository, error)

// ToolResolver resolves one tool reference list into the tools they name.
type ToolResolver func(ctx context.Context, names []string) ([]trpctool.Tool, error)

// ToolSetResolver resolves one MCP server reference list into the tool sets they name.
type ToolSetResolver func(ctx context.Context, names []string) ([]trpctool.ToolSet, error)

// Builder resolves one assembly into the live binding the runtime/agent loop
// runs on. Every resolver is injected: this package holds no model registry, no
// skill repository and no tool store of its own.
type Builder struct {
	// Model resolves the model reference an assembly names; an assembly that names a
	// model with no resolver attached is refused by name.
	Model ModelResolver
	// Skills resolves the skill references into the repository holding them.
	Skills SkillResolver
	// Tools resolves the tool references into the tools they name.
	Tools ToolResolver
	// MCP resolves the MCP server references into the tool sets they name.
	MCP ToolSetResolver
	// Flow is the composed request/call/delivery/observer pipeline the bound
	// sub-agent decisions are governed by through the isomorphic kernel
	// dispatch. Nil leaves the binding flow empty so the delegated binding
	// inherits the flow of its declared target or issuer.
	Flow *plugin.Flow
	// PromptSource is the default prompt source of every assembly that declares
	// none.
	PromptSource state.PromptSource
	// FileSource reads the prompt files the binding names at each request
	// boundary; nil leaves the boundary reading PromptSource.Root when stated.
	FileSource *state.FileSource
	// Facts reads the committed fact one handoff reference names: the delegated
	// round resolves the references of its call into the materials it commits. A
	// builder beside no reader resolves no material and keeps the round runnable.
	Facts FactReader
}

// ErrAssemblyMissing reports a bind asked for without an assembly.
var ErrAssemblyMissing = errors.New("subagent: no assembly was given")

// ErrModelMissing reports an assembly that names no model a turn could run on.
var ErrModelMissing = errors.New("subagent: the assembly names no model")

// ErrModelUnresolved reports a model reference a resolver resolved to no model.
var ErrModelUnresolved = errors.New("subagent: the model reference resolved to no model")

// ErrResolverMissing reports a declared reference list the builder holds no resolver for.
var ErrResolverMissing = errors.New("subagent: no resolver is attached for the declared references")

// ErrMCPUnresolved reports an MCP reference list that did not resolve to one
// tool set per declared reference: a missing, nil or short resolution is
// refused by name instead of silently dropping the MCP face.
var ErrMCPUnresolved = errors.New("subagent: the mcp reference resolved to no tool set")

// Bind resolves the live material one assembly binds a delegated turn to: the model the
// assembly names, wrapped with the declared sampling every request of that turn carries,
// beside the tools the assembly declares, the skill and MCP faces it declares, the flow
// the builder fixes (nil when the assembly inherits the target or issuer flow) and the
// prompt source the assembly carries. The binding is what the resident instance of the
// delegated execution site decides on, so the turn runs on the sub-agent's own material
// rather than on a generation a declared agent holds.
//
// The declared skill repository and MCP tool sets ride the binding's tool-set connection:
// a delegated turn assembles its own requests from the binding, so the skill load tool
// fixes the body it read on the same resources the request assembly publishes, and the
// tools of a resolved MCP server are registered beside them. A declared face the builder
// holds no resolver for, and an MCP reference resolving to no tool set, is refused by
// name; any tool set resolved before a refusal is closed so no connection outlives the
// refused bind.
func (b Builder) Bind(ctx context.Context, a *Assembly) (state.AgentBinding, error) {
	if a == nil {
		return state.AgentBinding{}, ErrAssemblyMissing
	}
	model, err := b.resolveModel(ctx, a)
	if err != nil {
		return state.AgentBinding{}, err
	}
	promptSource := a.PromptSource
	if strings.TrimSpace(a.Instruction) == "" {
		promptSource = mergePromptSource(b.PromptSource, a.PromptSource)
	}
	bound := state.AgentBinding{
		Model:        withSampling(model, a.Definition),
		Flow:         b.Flow,
		PromptSource: promptSource,
		FileSource:   b.FileSource,
	}
	if a.Tools != nil {
		if len(a.Tools) == 0 {
			bound.Tools = []trpctool.Tool{}
		} else {
			tools, err := b.resolveTools(ctx, a.Tools)
			if err != nil {
				return state.AgentBinding{}, err
			}
			if tools == nil {
				tools = []trpctool.Tool{}
			}
			bound.Tools = tools
		}
	}
	face, err := b.bindFaces(ctx, a)
	if err != nil {
		return state.AgentBinding{}, err
	}
	if face != nil {
		bound.Set = face
	}
	return bound, nil
}

// mergePromptSource overlays the declared prompt source over the builder default,
// copying file references so later edits reach neither side.
func mergePromptSource(base, declared state.PromptSource) state.PromptSource {
	out := base
	if len(declared.Files) > 0 {
		out.Files = slices.Clone(declared.Files)
	} else {
		out.Files = slices.Clone(base.Files)
	}
	if declared.Root != "" {
		out.Root = declared.Root
	}
	if declared.Version != "" {
		out.Version = declared.Version
	}
	return out
}

// resolveModel settles the model one assembly runs on.
func (b Builder) resolveModel(ctx context.Context, a *Assembly) (trpcmodel.Model, error) {
	if strings.TrimSpace(a.Model) == "" {
		return nil, ErrModelMissing
	}
	if b.Model == nil {
		return nil, fmt.Errorf("%w: model %q", ErrResolverMissing, a.Model)
	}
	model, err := b.Model(ctx, a.Model)
	if err != nil {
		return nil, fmt.Errorf("subagent: model %q: %w", a.Model, err)
	}
	if model == nil {
		return nil, fmt.Errorf("%w: %q", ErrModelUnresolved, a.Model)
	}
	return model, nil
}

// resolveSkills settles the repository holding the declared skills.
func (b Builder) resolveSkills(ctx context.Context, names []string) (skill.Repository, error) {
	if b.Skills == nil {
		return nil, fmt.Errorf("%w: skills %v", ErrResolverMissing, names)
	}
	repository, err := b.Skills(ctx, names)
	if err != nil {
		return nil, fmt.Errorf("subagent: skills %v: %w", names, err)
	}
	if repository == nil {
		return nil, fmt.Errorf("%w: skills %v resolved to no repository", ErrResolverMissing, names)
	}
	return repository, nil
}

// resolveTools settles the tools the declared references name.
func (b Builder) resolveTools(ctx context.Context, names []string) ([]trpctool.Tool, error) {
	if b.Tools == nil {
		return nil, fmt.Errorf("%w: tools %v", ErrResolverMissing, names)
	}
	tools, err := b.Tools(ctx, names)
	if err != nil {
		return nil, fmt.Errorf("subagent: tools %v: %w", names, err)
	}
	return tools, nil
}

// resolveToolSets settles the tool sets the declared MCP servers name. A partial
// resolution returned beside an error is handed back too, so the caller closes
// every set that was opened before the refusal.
func (b Builder) resolveToolSets(ctx context.Context, names []string) ([]trpctool.ToolSet, error) {
	if b.MCP == nil {
		return nil, fmt.Errorf("%w: mcp %v", ErrResolverMissing, names)
	}
	sets, err := b.MCP(ctx, names)
	if err != nil {
		return sets, fmt.Errorf("subagent: mcp %v: %w", names, err)
	}
	return sets, nil
}

// bindFaces resolves the skill and MCP faces one assembly declares into the tool-set
// connection a delegated binding carries, and reports no connection when the assembly
// declares neither. The resources hold the load tool of the declared skills beside the
// tools of the declared MCP servers, and the request assembly reads the bodies a load
// fixed off exactly these resources: a delegated turn mounts no tRPC agent, so the load
// state flows back through the binding rather than through a state delta.
//
// Every declared MCP reference must resolve to one non-nil tool set carrying its tools;
// a nil set, a missing set or a resolver error refuses the bind by name and closes every
// set opened so far, so no MCP connection is silently dropped or leaked.
func (b Builder) bindFaces(ctx context.Context, a *Assembly) (*state.ToolResources, error) {
	if len(a.Skills) == 0 && len(a.MCP) == 0 {
		return nil, nil
	}
	var sets []trpctool.ToolSet
	if len(a.MCP) > 0 {
		resolved, err := b.resolveToolSets(ctx, a.MCP)
		if err != nil {
			closeToolSets(resolved)
			return nil, err
		}
		if len(resolved) != len(a.MCP) {
			closeToolSets(resolved)
			return nil, fmt.Errorf("%w: mcp %v resolved %d tool set(s), want %d",
				ErrMCPUnresolved, a.MCP, len(resolved), len(a.MCP))
		}
		for i, set := range resolved {
			if set == nil {
				closeToolSets(resolved)
				return nil, fmt.Errorf("%w: mcp %q resolved to no tool set", ErrMCPUnresolved, a.MCP[i])
			}
		}
		sets = resolved
	}
	face := state.NewToolResources(a.Name, sets...)
	for _, set := range sets {
		face.Register(state.ToolKindFunction, set.Name(), set.Tools(ctx)...)
	}
	if len(a.Skills) > 0 {
		repository, err := b.resolveSkills(ctx, a.Skills)
		if err != nil {
			return nil, errors.Join(err, face.Close())
		}
		loader := &skillLoadTool{inner: toolskill.NewLoadTool(repository), repo: repository, resources: face}
		face.Register(state.ToolKindSkill, strings.Join(a.Skills, ","), loader)
	}
	return face, nil
}

// closeToolSets closes every non-nil tool set of one refused resolution, so no
// connection outlives the bind that opened it.
func closeToolSets(sets []trpctool.ToolSet) {
	for _, set := range sets {
		if set == nil {
			continue
		}
		_ = set.Close()
	}
}

// skillLoadTool is the request-boundary glue of the framework skill load tool on a
// delegated binding: the framework declaration beside the read that goes through the
// skill repository and fixes what it read on the binding's tool resources. The scanner
// and the parsing stay inside the framework, and the body a load fixed reaches the next
// decision of the delegated turn as system material of its request.
type skillLoadTool struct {
	inner     *toolskill.LoadTool
	repo      skill.Repository
	resources *state.ToolResources
}

// Declaration returns the declaration of the framework skill load tool.
func (t *skillLoadTool) Declaration() *trpctool.Declaration {
	return t.inner.Declaration()
}

// Call fixes the named skill at the request boundary it is called on and answers with
// the load it recorded: the first load of one skill in a request reads and fixes the
// body, the loads that follow in the same request answer from that fixed view, and the
// next request reads anew.
func (t *skillLoadTool) Call(ctx context.Context, jsonArgs []byte) (any, error) {
	var in struct {
		Skill string `json:"skill"`
	}
	if err := json.Unmarshal(jsonArgs, &in); err != nil {
		return nil, fmt.Errorf("invalid args: %w", err)
	}
	if in.Skill == "" {
		return nil, errors.New("skill is required")
	}
	requestID, agent := "", ""
	if frame, ok := task.CallFrameFrom(ctx); ok {
		requestID = string(frame.Identity.DecisionID)
		agent = string(frame.Address.AgentID)
	}
	load, err := t.resources.FixateSkillLoad(requestID, agent, in.Skill, t.read)
	if err != nil {
		return nil, err
	}
	return fmt.Sprintf("loaded: %s", load.Skill), nil
}

// read reads one skill body through the framework skill repository at the request
// boundary and reports the content version it fixes.
func (t *skillLoadTool) read(name string) (state.SkillLoad, error) {
	if refreshable, ok := t.repo.(skill.RefreshableRepository); ok {
		if err := refreshable.Refresh(); err != nil {
			return state.SkillLoad{}, fmt.Errorf("refresh the skill repository: %w", err)
		}
	}
	got, err := t.repo.Get(name)
	if err != nil {
		return state.SkillLoad{}, fmt.Errorf("unknown skill: %s", name)
	}
	return state.SkillLoad{Body: got.Body, Version: skillContentVersion(got.Body)}, nil
}

// skillContentVersion reports the content version of one skill body fixed at a request
// boundary: the version names exactly that body and never a structural generation.
func skillContentVersion(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}
