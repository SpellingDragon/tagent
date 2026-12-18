package assembly

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/search"
	"github.com/SpellingDragon/tagent/runtime/state"
	tagentexec "github.com/SpellingDragon/tagent/tool/exec"
	tagentfile "github.com/SpellingDragon/tagent/tool/file"
	"github.com/SpellingDragon/tagent/tool/knowledge"
	"github.com/SpellingDragon/tagent/tool/recall"
	specpkg "github.com/SpellingDragon/tagent/tool/spec"
	"github.com/SpellingDragon/tagent/tool/subagent"

	"trpc.group/trpc-go/trpc-agent-go/skill"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// skillRepository is the declared skill repository of one agent beside the
// skill names it indexes.
type skillRepository struct {
	Repository skill.Repository
	Names      []string
}

// skillRepositoryOf opens the skill repository of one declared agent from its
// declared skill roots and skill file references.
func skillRepositoryOf(cfg *assemblyConfig, promptDir string, spec config.AgentSpec) (skillRepository, error) {
	var roots []string
	seen := map[string]bool{}
	addRoot := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(promptDir, dir)
		}
		dir = filepath.Clean(dir)
		if seen[dir] {
			return
		}
		seen[dir] = true
		roots = append(roots, dir)
	}
	if cfg != nil && cfg.doc != nil {
		if agent, ok := cfg.doc.Agents[spec.ID]; ok {
			for _, dir := range agent.SkillDirs {
				addRoot(dir)
			}
		}
	}
	for _, ref := range spec.Files {
		if ref.Kind == config.FileKindSkill {
			addRoot(filepath.Dir(ref.Path))
		}
	}
	if len(roots) == 0 {
		return skillRepository{}, nil
	}
	repository, err := skill.NewFSRepository(roots...)
	if err != nil {
		return skillRepository{}, fmt.Errorf("tagent: open the skill repository of agent %q: %w", spec.ID, err)
	}
	names := make([]string, 0)
	for _, summary := range repository.Summaries() {
		if strings.TrimSpace(summary.Name) != "" {
			names = append(names, summary.Name)
		}
	}
	sort.Strings(names)
	return skillRepository{Repository: repository, Names: names}, nil
}

// guardedSkillLoad wraps the knowledge skill_load tool so a load records its
// body into the instance-scoped skill ledger carried by the call context.
type guardedSkillLoad struct {
	inner trpctool.CallableTool
	repo  skill.Repository
}

var _ trpctool.CallableTool = (*guardedSkillLoad)(nil)

// Declaration reports the wrapped skill_load declaration unchanged.
func (t *guardedSkillLoad) Declaration() *trpctool.Declaration {
	return t.inner.Declaration()
}

// Call runs the wrapped load and records the loaded body in the request's
// instance skill ledger.
func (t *guardedSkillLoad) Call(ctx context.Context, jsonArgs []byte) (any, error) {
	var in struct {
		Skill string `json:"skill"`
	}
	if err := json.Unmarshal(jsonArgs, &in); err != nil || strings.TrimSpace(in.Skill) == "" {
		return t.inner.Call(ctx, jsonArgs)
	}
	got, err := skill.GetForContext(ctx, t.repo, in.Skill)
	if err != nil {
		return t.inner.Call(ctx, jsonArgs)
	}
	answer, err := t.inner.Call(ctx, jsonArgs)
	if err != nil {
		return answer, err
	}
	sum := sha256.Sum256([]byte(got.Body))
	if err := state.RecordLoadedSkill(ctx, state.LoadedSkill{
		Name:    in.Skill,
		Body:    got.Body,
		Version: hex.EncodeToString(sum[:]),
	}); err != nil {
		return nil, fmt.Errorf("tagent: record loaded skill %q: %w", in.Skill, err)
	}
	return answer, nil
}

// buildAgentTools resolves the complete tool surface of one declared agent,
// caching the result per agent.
func (r *Run) buildAgentTools(ctx context.Context, decl *config.Declaration, agents map[event.AgentID]NativeAgent, spec config.AgentSpec, proxy *delegationProxy, modelTable map[event.AgentID]model.Model, byModelName map[string]model.Model, repos map[event.AgentID]skillRepository, chain map[event.AgentID]bool) ([]trpctool.Tool, error) {
	id := event.AgentID(spec.ID)
	r.toolsMu.Lock()
	if cached, ok := r.toolCache[id]; ok {
		r.toolsMu.Unlock()
		return cached, nil
	}
	r.toolsMu.Unlock()
	if chain[id] {
		return nil, fmt.Errorf("%w: %q", errAgentReferenceCycle, id)
	}
	next := make(map[event.AgentID]bool, len(chain)+1)
	for key, value := range chain {
		next[key] = value
	}
	next[id] = true

	var tools []trpctool.Tool
	for _, native := range agents[id].Tools {
		if native == nil {
			continue
		}
		appendToolUnique(&tools, native)
	}

	needsKnowledge := false
	needsFile := false
	needsRecall := false
	needsSpec := false
	needsExec := false
	needsSubagent := false
	for _, ref := range spec.Tools {
		if agentRef(ref) != "" {
			continue
		}
		switch ref.Name {
		case knowledge.SkillSearchToolName, knowledge.SkillLoadToolName, knowledge.ReadFileToolName:
			needsKnowledge = true
		case specpkg.ToolName:
			needsSpec = true
		case tagentexec.PresetName:
			needsExec = true
		case subagent.CallSubagentRef:
			needsSubagent = true
		case "mcp_call", "mcp_discover":
		case recall.QueryToolName, recall.GetToolName, recall.RecentToolName, recall.TraceToolName:
			needsRecall = true
		default:
			if isFileToolName(ref.Name) {
				needsFile = true
			}
		}
	}

	knowledgeTools := map[string]trpctool.Tool{}
	if needsKnowledge {
		built, err := buildKnowledgeTools(ctx, spec, repos[id], readRootOf(r, spec))
		if err != nil {
			return nil, err
		}
		knowledgeTools = built
	}
	fileTools := map[string]trpctool.Tool{}
	if needsFile {
		built, err := r.buildFileTools(ctx, spec)
		if err != nil {
			return nil, err
		}
		fileTools = built
	}
	recallTools := map[string]trpctool.Tool{}
	if needsRecall {
		built := r.buildRecallTools(spec)
		recallTools = built
	}
	var specTool *specpkg.Tool
	if needsSpec {
		specTool = specpkg.NewTool(specpkg.NewOpenSpecBackend(specpkg.WithWorkDir(r.workDir)))
	}
	var execTools []trpctool.Tool
	if needsExec {
		execTools = r.execPresetTools(spec)
	}

	for _, ref := range spec.Tools {
		if target := agentRef(ref); target != "" {
			tool, err := r.buildTargetTool(ctx, decl, agents, id, ref, target, proxy, modelTable, byModelName, repos, next)
			if err != nil {
				return nil, err
			}
			appendToolUnique(&tools, tool)
			continue
		}
		switch ref.Name {
		case knowledge.SkillSearchToolName, knowledge.SkillLoadToolName, knowledge.ReadFileToolName:
			tool, ok := knowledgeTools[ref.Name]
			if !ok {
				return nil, fmt.Errorf("%w: agent %q tool %q", ErrUnknownHostTool, spec.ID, ref.Name)
			}
			appendToolUnique(&tools, tool)
		case specpkg.ToolName:
			appendToolUnique(&tools, specTool)
		case tagentexec.PresetName:
			for _, tool := range execTools {
				appendToolUnique(&tools, tool)
			}
		case subagent.CallSubagentRef:
			needsSubagent = true
		case "mcp_call":
			if r.mcpGateways == nil {
				return nil, fmt.Errorf("%w: %s", ErrUnknownHostTool, ref.Name)
			}
			appendToolUnique(&tools, r.mcpGateways.CallTool())
		case "mcp_discover":
			if r.mcpGateways == nil {
				return nil, fmt.Errorf("%w: %s", ErrUnknownHostTool, ref.Name)
			}
			appendToolUnique(&tools, r.mcpGateways.DiscoverTool())
		case recall.QueryToolName, recall.GetToolName, recall.RecentToolName, recall.TraceToolName:
			tool, ok := recallTools[ref.Name]
			if !ok {
				return nil, fmt.Errorf("%w: agent %q tool %q", ErrUnknownHostTool, spec.ID, ref.Name)
			}
			appendToolUnique(&tools, tool)
		default:
			if isFileToolName(ref.Name) {
				tool, ok := fileTools[ref.Name]
				if !ok {
					return nil, fmt.Errorf("%w: agent %q tool %q", ErrUnknownHostTool, spec.ID, ref.Name)
				}
				appendToolUnique(&tools, tool)
				continue
			}
			return nil, fmt.Errorf("%w: agent %q tool %q", ErrUnknownHostTool, spec.ID, ref.Name)
		}
	}
	if needsSubagent {
		builder := r.builderFor(id, decl, agents, modelTable, byModelName, repos, next)
		parentAssembly, err := r.assemblyOf(spec, repos[id])
		if err != nil {
			return nil, err
		}
		tool, err := subagent.NewTool(subagent.ToolOptions{
			Parent:     parentAssembly,
			Builder:    builder,
			Delegation: proxy,
			Lifecycle:  r.ctx,
		})
		if err != nil {
			return nil, err
		}
		r.fileClosers = append(r.fileClosers, subagentCloser{close: tool.Close})
		appendToolUnique(&tools, tool)
	}

	r.toolsMu.Lock()
	if r.toolCache == nil {
		r.toolCache = map[event.AgentID][]trpctool.Tool{}
	}
	r.toolCache[id] = tools
	r.toolsMu.Unlock()
	return tools, nil
}

// errAgentReferenceCycle reports an agent reference that closes a cycle.
var errAgentReferenceCycle = errors.New("tagent: the agent reference closes a cycle")

// ErrPromptFileUnreadable reports a declared prompt file that cannot be read; an
// assembly carrying one is refused before any agent binds.
var ErrPromptFileUnreadable = errors.New("tagent: the declared prompt file cannot be read")

// subagentCloseTimeout bounds the wait one run close spends on a subagent tool.
const subagentCloseTimeout = 2 * time.Second

// subagentCloser adapts a subagent tool's Close to the run's closer ledger.
type subagentCloser struct {
	close func(context.Context) error
}

// Close closes the wrapped subagent tool inside the bounded budget.
func (c subagentCloser) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), subagentCloseTimeout)
	defer cancel()
	return c.CloseContext(ctx)
}

// CloseContext closes the wrapped subagent tool inside the caller context.
func (c subagentCloser) CloseContext(ctx context.Context) error {
	if c.close == nil {
		return nil
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), subagentCloseTimeout)
		defer cancel()
	}
	return c.close(ctx)
}

// execPresetTools builds the declared execution preset of one agent under its
// monitor rhythm.
func (r *Run) execPresetTools(spec config.AgentSpec) []trpctool.Tool {
	manager := r.ensureExecManager()
	monitor := spec.Exec.Monitor
	rhythm := tagentexec.MonitorConfigFromBase(
		monitor.Interval, monitor.StableDuration, monitor.InteractiveStableDuration, monitor.FakeDeadDuration,
	)
	return tagentexec.NewPreset(manager, rhythm)
}

// agentRef reports the declared agent one reference authorizes, or the empty
// string when the reference names no agent.
func agentRef(ref config.ToolRef) string {
	return strings.TrimSpace(ref.Params[subagent.ParamAgent])
}

// isFileToolName reports whether one tool id names a file surface tool.
func isFileToolName(name string) bool {
	for _, candidate := range tagentfile.Names() {
		if candidate == name {
			return true
		}
	}
	return false
}

// appendToolUnique appends one tool when its declaration name is new.
func appendToolUnique(tools *[]trpctool.Tool, tool trpctool.Tool) {
	if tool == nil {
		return
	}
	name := ""
	if declaration := tool.Declaration(); declaration != nil {
		name = declaration.Name
	}
	for _, existing := range *tools {
		if existing == nil {
			continue
		}
		if declaration := existing.Declaration(); declaration != nil && name != "" && declaration.Name == name {
			return
		}
	}
	*tools = append(*tools, tool)
}

// buildKnowledgeTools builds the knowledge surface of one agent and wraps its
// skill_load tool with the instance ledger recorder.
func buildKnowledgeTools(ctx context.Context, spec config.AgentSpec, repo skillRepository, readRoot string) (map[string]trpctool.Tool, error) {
	opts := knowledge.Options{ReadRoot: readRoot}
	if repo.Repository != nil {
		opts.Skills = repo.Repository
	}
	surface, err := knowledge.New(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("tagent: build the knowledge surface of agent %q: %w", spec.ID, err)
	}
	out := make(map[string]trpctool.Tool, len(surface))
	for _, candidate := range surface {
		declaration := candidate.Declaration()
		if declaration == nil || declaration.Name == "" {
			continue
		}
		if declaration.Name == knowledge.SkillLoadToolName && repo.Repository != nil {
			out[declaration.Name] = &guardedSkillLoad{inner: candidate, repo: repo.Repository}
			continue
		}
		out[declaration.Name] = candidate
	}
	return out, nil
}

// readRootOf reports the directory knowledge reads of one agent are confined to.
func readRootOf(r *Run, spec config.AgentSpec) string {
	if root := strings.TrimSpace(spec.File.BaseDir); root != "" {
		return root
	}
	if r != nil && r.hostDoc() != nil {
		if agent, ok := r.hostDoc().Agents[spec.ID]; ok {
			if root := strings.TrimSpace(agent.ReadRoot); root != "" {
				return root
			}
		}
	}
	return "."
}

// hostDoc exposes the host document of a Boot-assembled run.
func (r *Run) hostDoc() *hostDocument {
	if r == nil || r.cfg == nil {
		return nil
	}
	return r.cfg.doc
}

// buildFileTools builds the declared file tool surface of one agent.
func (r *Run) buildFileTools(ctx context.Context, spec config.AgentSpec) (map[string]trpctool.Tool, error) {
	var granted []string
	seen := map[string]bool{}
	for _, ref := range spec.Tools {
		if !isFileToolName(ref.Name) || seen[ref.Name] {
			continue
		}
		seen[ref.Name] = true
		granted = append(granted, ref.Name)
	}
	base := strings.TrimSpace(spec.File.BaseDir)
	if r.hostDoc() != nil {
		if agent, ok := r.hostDoc().Agents[spec.ID]; ok && strings.TrimSpace(agent.File.BaseDir) != "" {
			base = agent.File.BaseDir
		}
	}
	if base == "" {
		base = "."
	}
	readRoots := make([]string, 0, len(spec.File.ReadRoots))
	for _, root := range spec.File.ReadRoots {
		trimmed := strings.TrimSpace(root)
		if trimmed == "" {
			continue
		}
		absolute, err := filepath.Abs(trimmed)
		if err != nil {
			return nil, fmt.Errorf("tagent: resolve the read root %q: %w", trimmed, err)
		}
		readRoots = append(readRoots, absolute)
	}
	surface, err := tagentfile.New(tagentfile.Options{BaseDir: base, ReadRoots: readRoots, Tools: granted})
	if err != nil {
		return nil, fmt.Errorf("tagent: construct the file surface of agent %q: %w", spec.ID, err)
	}
	r.fileClosers = append(r.fileClosers, surface)
	out := map[string]trpctool.Tool{}
	for _, candidate := range surface.Tools(ctx) {
		if declaration := candidate.Declaration(); declaration != nil && declaration.Name != "" {
			out[declaration.Name] = candidate
		}
	}
	return out, nil
}

// buildRecallTools builds the recall surface of one declared agent.
func (r *Run) buildRecallTools(spec config.AgentSpec) map[string]trpctool.Tool {
	searcher := search.NewStoreSearcher(r.store, r.embedder(), search.NewRRFFusion())
	reads := recall.Reads{
		Searcher: searcher,
		Embedder: r.embedder(),
		Facts:    r.store,
	}
	partitions := memory.PartitionsOf(spec.ID, spec.Memory.ReadNamespaces)
	out := map[string]trpctool.Tool{}
	for _, candidate := range recall.New(reads, partitions) {
		if declaration := candidate.Declaration(); declaration != nil && declaration.Name != "" {
			out[declaration.Name] = candidate
		}
	}
	return out
}

// embedder answers the optional embedding binding of this assembly.
func (r *Run) embedder() memory.Embedder {
	if r == nil || r.cfg == nil {
		return nil
	}
	return r.cfg.embedder
}

// ensureExecManager opens the execution resource manager on first use.
func (r *Run) ensureExecManager() *tagentexec.Manager {
	if r.execManager == nil {
		r.execManager = tagentexec.NewManager(tagentexec.NewDeferredTmuxExecutor())
	}
	return r.execManager
}

// buildTargetTool resolves one declared agent reference into a target tool.
func (r *Run) buildTargetTool(ctx context.Context, decl *config.Declaration, agents map[event.AgentID]NativeAgent, caller event.AgentID, ref config.ToolRef, target string, proxy *delegationProxy, modelTable map[event.AgentID]model.Model, byModelName map[string]model.Model, repos map[event.AgentID]skillRepository, chain map[event.AgentID]bool) (*subagent.Target, error) {
	targetID := event.AgentID(target)
	targetSpec, ok := specOf(decl, targetID)
	if !ok {
		return nil, fmt.Errorf("%w: %q referenced by %q", ErrUnknownAgentReference, target, caller)
	}
	if chain[targetID] {
		return nil, fmt.Errorf("%w: %q referenced by %q", errAgentReferenceCycle, target, caller)
	}
	if _, err := r.buildAgentTools(ctx, decl, agents, targetSpec, proxy, modelTable, byModelName, repos, chain); err != nil {
		return nil, err
	}
	builder := r.builderFor(targetID, decl, agents, modelTable, byModelName, repos, chain)
	assembly, err := r.assemblyOf(targetSpec, repos[targetID])
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(ref.Name)
	if name == "" {
		name = target
	}
	targetTool, err := subagent.NewTarget(subagent.TargetOptions{
		Name:            name,
		Description:     targetDescription(name),
		DescriptionFile: strings.TrimSpace(ref.Params[subagent.ParamDescriptionFile]),
		Assembly:        assembly,
		Builder:         builder,
		Delegation:      proxy,
		EventParams:     splitList(ref.Params[subagent.ParamEventParams]),
		Lifecycle:       r.ctx,
	})
	if err != nil {
		return nil, err
	}
	r.fileClosers = append(r.fileClosers, subagentCloser{close: targetTool.Close})
	return targetTool, nil
}

// builderFor builds the subagent builder of one target agent.
func (r *Run) builderFor(agentID event.AgentID, decl *config.Declaration, agents map[event.AgentID]NativeAgent, modelTable map[event.AgentID]model.Model, byModelName map[string]model.Model, repos map[event.AgentID]skillRepository, chain map[event.AgentID]bool) subagent.Builder {
	targetSpec, _ := specOf(decl, agentID)
	targetModel := modelTable[agentID]
	repo := repos[agentID]
	builder := subagent.Builder{
		Facts: r.CommittedEvent,
		Flow:  r.combinedFlows[agentID],
		Model: func(_ context.Context, name string) (model.Model, error) {
			if strings.TrimSpace(name) == "" {
				return nil, subagent.ErrModelMissing
			}
			if targetModel != nil && targetSpec.Model == name {
				return targetModel, nil
			}
			if candidate, ok := byModelName[name]; ok && candidate != nil {
				return candidate, nil
			}
			for _, candidate := range modelTable {
				if candidate != nil && candidate.Info().Name == name {
					return candidate, nil
				}
			}
			return nil, fmt.Errorf("%w: %q", subagent.ErrModelUnresolved, name)
		},
		Tools: func(ctx context.Context, names []string) ([]trpctool.Tool, error) {
			surface, err := r.buildAgentTools(ctx, decl, agents, targetSpec, &delegationProxy{delegate: r.delegator}, modelTable, byModelName, repos, chain)
			if err != nil {
				return nil, err
			}
			byName := map[string]trpctool.Tool{}
			for _, tool := range surface {
				if declaration := tool.Declaration(); declaration != nil && declaration.Name != "" {
					byName[declaration.Name] = tool
				}
			}
			out := make([]trpctool.Tool, 0, len(names))
			seen := map[string]bool{}
			appendResolved := func(tool trpctool.Tool) {
				name := ""
				if declaration := tool.Declaration(); declaration != nil && declaration.Name != "" {
					name = declaration.Name
					if seen[name] {
						return
					}
					seen[name] = true
				}
				out = append(out, tool)
			}
			for _, name := range names {
				if name == tagentexec.PresetName {
					for _, presetTool := range r.execPresetTools(targetSpec) {
						declaration := presetTool.Declaration()
						if declaration == nil || declaration.Name == "" {
							continue
						}
						tool, found := byName[declaration.Name]
						if !found {
							return nil, fmt.Errorf("%w: tool reference %q", subagent.ErrResolverMissing, declaration.Name)
						}
						appendResolved(tool)
					}
					continue
				}
				tool, found := byName[name]
				if !found {
					return nil, fmt.Errorf("%w: tool reference %q", subagent.ErrResolverMissing, name)
				}
				appendResolved(tool)
			}
			return out, nil
		},
		MCP: func(ctx context.Context, names []string) ([]trpctool.ToolSet, error) {
			out := make([]trpctool.ToolSet, 0, len(names))
			for _, name := range names {
				set, ok := r.mcpRegistry.Get(ctx, name)
				if !ok {
					return out, fmt.Errorf("%w: mcp %q", subagent.ErrMCPUnresolved, name)
				}
				out = append(out, set)
			}
			return out, nil
		},
	}
	if repo.Repository != nil {
		builder.Skills = func(context.Context, []string) (skill.Repository, error) {
			return repo.Repository, nil
		}
	}
	return builder
}

// assemblyOf builds the subagent assembly of one declared agent after validating
// its declared prompt files.
func (r *Run) assemblyOf(spec config.AgentSpec, repo skillRepository) (*subagent.Assembly, error) {
	if err := r.checkPromptFiles(spec); err != nil {
		return nil, err
	}
	definition := subagent.Definition{
		Name:            spec.ID,
		Description:     targetDescription(spec.ID),
		Model:           spec.Model,
		Skills:          append([]string(nil), repo.Names...),
		Temperature:     spec.Temperature,
		ThinkingEnabled: spec.ThinkingEnabled,
		ReasoningEffort: spec.ReasoningEffort,
	}
	for _, ref := range spec.Tools {
		if agentRef(ref) != "" {
			name := strings.TrimSpace(ref.Name)
			if name != "" {
				definition.Tools = append(definition.Tools, name)
			}
			continue
		}
		if ref.Name == subagent.CallSubagentRef {
			continue
		}
		definition.Tools = append(definition.Tools, ref.Name)
	}
	return &subagent.Assembly{
		Definition:   definition,
		PromptSource: state.PromptSource{Files: append([]config.FileRef(nil), spec.Files...)},
	}, nil
}

// checkPromptFiles refuses an agent whose declared prompt files cannot be read,
// resolving relative paths against the run prompt directory.
func (r *Run) checkPromptFiles(spec config.AgentSpec) error {
	for _, ref := range spec.Files {
		path := ref.Path
		if !filepath.IsAbs(path) {
			dir := ""
			if r != nil {
				dir = r.promptDir
			}
			path = filepath.Join(dir, filepath.FromSlash(path))
		}
		if _, err := os.ReadFile(path); err != nil {
			return fmt.Errorf("%w: agent %q file %q: %w", ErrPromptFileUnreadable, spec.ID, ref.Path, err)
		}
	}
	return nil
}

// targetDescription renders the declared purpose of one agent target.
func targetDescription(name string) string {
	return "delegate one turn to the declared agent " + name
}

// splitList splits one comma separated parameter list.
func splitList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// specOf finds one declared agent specification by identity.
func specOf(decl *config.Declaration, id event.AgentID) (config.AgentSpec, bool) {
	if decl == nil {
		return config.AgentSpec{}, false
	}
	for _, spec := range decl.Agents {
		if spec.ID == string(id) {
			return spec, true
		}
	}
	return config.AgentSpec{}, false
}
