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
	"sync"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/search"
	"github.com/SpellingDragon/tagent/resources/prompts"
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
// declared skill directories and skill file references, anchored at baseDir.
func skillRepositoryOf(baseDir string, spec config.AgentSpec) (skillRepository, error) {
	var roots []string
	seen := map[string]bool{}
	addRoot := func(dir string) {
		anchored := anchorPath(baseDir, dir)
		if anchored == "" || seen[anchored] {
			return
		}
		seen[anchored] = true
		roots = append(roots, anchored)
	}
	for _, dir := range spec.SkillDirs {
		addRoot(dir)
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
	if err := state.RecordLoadedSkill(ctx, state.LoadedSkill{Name: in.Skill, Body: got.Body, Version: hex.EncodeToString(sum[:])}); err != nil {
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

	var needsKnowledge, needsFile, needsRecall, needsSpec, needsExec, needsSubagent bool
	for _, ref := range spec.Tools {
		if agentRef(ref) != "" {
			continue
		}
		switch ref.Name {
		case knowledge.SkillSearchToolName, knowledge.SkillLoadToolName:
			needsKnowledge = true
		case specpkg.ToolName:
			needsSpec = true
		case tagentexec.PresetName:
			needsExec = true
		case subagent.CallSubagentRef:
			needsSubagent = true
		case "mcp_call", "mcp_discover":
		case recall.QueryToolName, recall.GetToolName, recall.RecentToolName:
			needsRecall = true
		default:
			if isFileToolName(ref.Name) {
				needsFile = true
			}
		}
	}

	if (needsFile || needsSpec) && tagentexec.IsCrossAccountUser(spec.Exec.User) {
		return nil, fmt.Errorf("%w: agent %q with cross-account exec.user %q cannot mount in-process file or spec tools", ErrDeclarationInvalid, spec.ID, strings.TrimSpace(spec.Exec.User))
	}

	named := map[string]trpctool.Tool{}
	addNamed := func(src map[string]trpctool.Tool) {
		for k, v := range src {
			named[k] = v
		}
	}
	if needsKnowledge {
		built, err := buildKnowledgeTools(ctx, spec, repos[id])
		if err != nil {
			return nil, err
		}
		addNamed(built)
	}
	if needsFile {
		built, err := r.buildFileTools(ctx, spec)
		if err != nil {
			return nil, err
		}
		addNamed(built)
	}
	if needsRecall {
		addNamed(r.buildRecallTools(string(id), spec))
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
		case specpkg.ToolName:
			appendToolUnique(&tools, specTool)
		case tagentexec.PresetName:
			for _, tool := range execTools {
				appendToolUnique(&tools, tool)
			}
		case subagent.CallSubagentRef:
			needsSubagent = true
		case "mcp_call", "mcp_discover":
			if r.mcpGateways == nil {
				return nil, fmt.Errorf("%w: %s", ErrUnknownHostTool, ref.Name)
			}
			if ref.Name == "mcp_call" {
				appendToolUnique(&tools, r.mcpGateways.CallTool())
			} else {
				appendToolUnique(&tools, r.mcpGateways.DiscoverTool())
			}
		default:
			if tool, ok := named[ref.Name]; ok {
				appendToolUnique(&tools, tool)
				continue
			}
			return nil, fmt.Errorf("%w: agent %q tool %q", ErrUnknownHostTool, spec.ID, ref.Name)
		}
	}
	if needsSubagent {
		parentAssembly, err := r.assemblyOf(spec, repos[id])
		if err != nil {
			return nil, err
		}
		builder := r.builderFor(id, decl, agents, modelTable, byModelName, repos, next, false, parentAssembly.MCP, []string{spec.Model})
		targets, err := r.targetAssembliesOf(decl, spec, repos)
		if err != nil {
			return nil, err
		}
		graph := delegationGraphOf(decl)
		fallback, err := subagent.NewTool(subagent.ToolOptions{
			Parent: parentAssembly, Targets: targets, DelegationGraph: graph,
			Builder: builder, Delegation: proxy, Lifecycle: r.ctx,
		})
		if err != nil {
			return nil, err
		}
		wrapper := &declaredSubagentTool{
			fallback: fallback, parent: parentAssembly, targets: targets, graph: graph,
			run: r, decl: decl, agents: agents, proxy: proxy, modelTable: modelTable,
			byModelName: byModelName, repos: repos, declared: map[event.AgentID]*subagent.Tool{},
		}
		r.addSubagentCloser(wrapper.Close)
		appendToolUnique(&tools, wrapper)
	}

	r.toolsMu.Lock()
	if r.toolCache == nil {
		r.toolCache = map[event.AgentID][]trpctool.Tool{}
	}
	r.toolCache[id] = tools
	r.toolsMu.Unlock()
	return tools, nil
}

// addSubagentCloser appends one subagent close callback under r.toolsMu.
func (r *Run) addSubagentCloser(fn func(context.Context) error) {
	if fn == nil {
		return
	}
	r.toolsMu.Lock()
	r.subagentClosers = append(r.subagentClosers, fn)
	r.toolsMu.Unlock()
}

// errAgentReferenceCycle reports an agent reference that closes a cycle.
var errAgentReferenceCycle = errors.New("tagent: the agent reference closes a cycle")

// ErrPromptFileUnreadable reports a declared prompt file that cannot be read; an
// assembly carrying one is refused before any agent binds.
var ErrPromptFileUnreadable = errors.New("tagent: the declared prompt file cannot be read")

// execPresetTools builds the declared execution preset of one agent under its monitor rhythm and OS user.
func (r *Run) execPresetTools(spec config.AgentSpec) []trpctool.Tool {
	norm := strings.TrimSpace(spec.Exec.User)
	manager := r.ensureExecManager(norm)
	m := spec.Exec.Monitor
	rhythm := tagentexec.MonitorConfigFromBase(m.Interval, m.StableDuration, m.InteractiveStableDuration, m.FakeDeadDuration)
	if norm != "" {
		return tagentexec.NewPreset(manager, rhythm, tagentexec.WithRunUser(norm))
	}
	return tagentexec.NewPreset(manager, rhythm)
}

// agentRef reports the declared agent one reference authorizes, or "".
func agentRef(ref config.ToolRef) string {
	if param := strings.TrimSpace(ref.Params[subagent.ParamAgent]); param != "" {
		return param
	}
	return strings.TrimSpace(ref.Agent)
}

// refAlias returns the trimmed Name, ID, or fallback of ref.
func refAlias(ref config.ToolRef, fallback string) string {
	if name := strings.TrimSpace(ref.Name); name != "" {
		return name
	}
	if id := strings.TrimSpace(ref.ID); id != "" {
		return id
	}
	return fallback
}

// trimmedSet converts non-empty trimmed entries of items into a lookup set.
func trimmedSet(items []string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, raw := range items {
		if name := strings.TrimSpace(raw); name != "" {
			out[name] = true
		}
	}
	return out
}

// agentHasMCPCall reports whether spec declares the executable mcp_call gateway tool.
func agentHasMCPCall(spec config.AgentSpec) bool {
	for _, ref := range spec.Tools {
		if agentRef(ref) != "" {
			continue
		}
		if refAlias(ref, "") == "mcp_call" {
			return true
		}
	}
	return false
}

// declaredMCPServers returns the sorted names of MCP servers declared by decl.
func declaredMCPServers(decl *config.Declaration) []string {
	if decl == nil || len(decl.Servers) == 0 {
		return []string{}
	}
	names := make([]string, 0, len(decl.Servers))
	for name := range decl.Servers {
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			names = append(names, trimmed)
		}
	}
	sort.Strings(names)
	return names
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

// buildKnowledgeTools builds the knowledge skill surface of one agent and wraps
// skill_load with the instance ledger recorder.
func buildKnowledgeTools(ctx context.Context, spec config.AgentSpec, repo skillRepository) (map[string]trpctool.Tool, error) {
	opts := knowledge.Options{}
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
	baseDir := r.workDir
	if strings.TrimSpace(baseDir) == "" {
		baseDir = "."
	}
	hasWrite := seen[tagentfile.SaveFileToolName] || seen[tagentfile.ReplaceContentToolName]
	base := baseDir
	if strings.TrimSpace(spec.File.BaseDir) != "" {
		base = anchorPath(baseDir, spec.File.BaseDir)
	} else if hasWrite {
		return nil, fmt.Errorf("%w: agent %q file write tools require explicit file.base_dir", ErrDeclarationInvalid, spec.ID)
	}
	surface, err := tagentfile.New(tagentfile.Options{BaseDir: base, Tools: granted})
	if err != nil {
		return nil, fmt.Errorf("tagent: construct the file surface of agent %q: %w", spec.ID, err)
	}
	r.toolsMu.Lock()
	r.fileClosers = append(r.fileClosers, surface)
	r.toolsMu.Unlock()
	out := map[string]trpctool.Tool{}
	for _, candidate := range surface.Tools(ctx) {
		if declaration := candidate.Declaration(); declaration != nil && declaration.Name != "" {
			out[declaration.Name] = candidate
		}
	}
	return out, nil
}

// scopedRecallReader restricts durable fact reads to authorized agent partitions
// and excludes internal reflection sessions from recall tools.
type scopedRecallReader struct {
	store    durable.FactStore
	allowed  map[string]bool
	internal map[event.Address]bool
}

var (
	_ recall.FactReader     = (*scopedRecallReader)(nil)
	_ search.FactScanReader = (*scopedRecallReader)(nil)
)

func (s *scopedRecallReader) admits(scope durable.Scope) bool {
	if s == nil || s.store == nil {
		return false
	}
	addr, ok := scope.Address()
	return ok && addr.IsComplete() && s.allowed[string(addr.AgentID)] && !s.internal[addr]
}

func (s *scopedRecallReader) ListScopes(ctx context.Context) ([]durable.Scope, error) {
	if s == nil || s.store == nil {
		return nil, nil
	}
	all, err := s.store.ListScopes(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]durable.Scope, 0, len(all))
	for _, scope := range all {
		if s.admits(scope) {
			out = append(out, scope)
		}
	}
	return out, nil
}

func (s *scopedRecallReader) Get(ctx context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error) {
	if !s.admits(scope) {
		return durable.FactRecord{}, false, fmt.Errorf("%w: scope %s", plugin.ErrScopeUnauthorized, scope)
	}
	return s.store.Get(ctx, scope, id)
}

func (s *scopedRecallReader) Scan(ctx context.Context, query durable.ScanQuery) ([]durable.FactRecord, error) {
	if !s.admits(query.Scope) {
		return nil, fmt.Errorf("%w: scope %s", plugin.ErrScopeUnauthorized, query.Scope)
	}
	return s.store.Scan(ctx, query)
}

// buildRecallTools builds the recall surface of one declared agent.
func (r *Run) buildRecallTools(agentID string, spec config.AgentSpec) map[string]trpctool.Tool {
	own := strings.TrimSpace(spec.ID)
	if own == "" {
		own = strings.TrimSpace(agentID)
	}
	partitions := memory.PartitionsOf(own, spec.Memory.ReadNamespaces)
	var facts recall.FactReader
	memIndex := r.memIndex
	if r.store != nil {
		scopedReader := &scopedRecallReader{store: r.store, allowed: trimmedSet(partitions), internal: r.reflectionSessions}
		facts = scopedReader
		if memIndex == nil {
			memIndex = search.NewStoreIndex(scopedReader, r.embedder(), search.NewRRFFusion())
		}
	}
	out := map[string]trpctool.Tool{}
	for _, candidate := range recall.New(recall.Reads{Index: memIndex, Facts: facts}, partitions) {
		if decl := candidate.Declaration(); decl != nil && decl.Name != "" {
			out[decl.Name] = candidate
		}
	}
	return out
}

// embedder answers the optional embedding binding of this assembly.
func (r *Run) embedder() memory.Embedder {
	if r == nil {
		return nil
	}
	if r.emb != nil {
		return r.emb
	}
	if r.cfg != nil {
		return r.cfg.embedder
	}
	return nil
}

// ensureExecManager opens and caches the execution manager bucketed by OS user under r.toolsMu.
func (r *Run) ensureExecManager(user string) *tagentexec.Manager {
	norm := strings.TrimSpace(user)
	r.toolsMu.Lock()
	defer r.toolsMu.Unlock()
	if r.execManagers == nil {
		r.execManagers = map[string]*tagentexec.Manager{}
	}
	if manager := r.execManagers[norm]; manager != nil {
		return manager
	}
	executor := tagentexec.NewDeferredTmuxExecutor()
	if norm != "" {
		executor = tagentexec.NewDeferredTmuxExecutorForUser(norm)
	}
	manager := tagentexec.NewManager(executor)
	r.execManagers[norm] = manager
	return manager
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
	assembly, err := r.assemblyOf(targetSpec, repos[targetID])
	if err != nil {
		return nil, err
	}
	builder := r.builderFor(targetID, decl, agents, modelTable, byModelName, repos, chain, true, assembly.MCP, []string{targetSpec.Model})
	callerSpec, hasCaller := specOf(decl, caller)
	var parentAssembly *subagent.Assembly
	if hasCaller {
		parentAssembly, err = r.assemblyOf(callerSpec, repos[caller])
		if err != nil {
			return nil, err
		}
	}
	name := refAlias(ref, target)
	targetTool, err := subagent.NewTarget(subagent.TargetOptions{
		Name: name, Description: targetDescriptionOr(name, ref.Description),
		DescriptionFile: strings.TrimSpace(ref.Params[subagent.ParamDescriptionFile]),
		Parent:          parentAssembly, Assembly: assembly, DelegationGraph: delegationGraphOf(decl),
		Builder: builder, Delegation: proxy, EventParams: splitList(ref.Params[subagent.ParamEventParams]), Lifecycle: r.ctx,
	})
	if err != nil {
		return nil, err
	}
	r.addSubagentCloser(targetTool.Close)
	return targetTool, nil
}

// filteredSkillRepo exposes only the explicitly allowed subset of skills from inner.
type filteredSkillRepo struct {
	inner   skill.Repository
	allowed map[string]bool
}

var _ skill.Repository = (*filteredSkillRepo)(nil)

func (r *filteredSkillRepo) Summaries() []skill.Summary {
	if r == nil || r.inner == nil || len(r.allowed) == 0 {
		return nil
	}
	var out []skill.Summary
	for _, summary := range r.inner.Summaries() {
		if r.allowed[strings.TrimSpace(summary.Name)] {
			out = append(out, summary)
		}
	}
	return out
}

func (r *filteredSkillRepo) Get(name string) (*skill.Skill, error) {
	if key := strings.TrimSpace(name); r != nil && r.inner != nil && r.allowed[key] {
		return r.inner.Get(key)
	}
	return nil, fmt.Errorf("%w: skill %q", subagent.ErrResolverMissing, name)
}

func (r *filteredSkillRepo) Path(name string) (string, error) {
	if key := strings.TrimSpace(name); r != nil && r.inner != nil && r.allowed[key] {
		return r.inner.Path(key)
	}
	return "", fmt.Errorf("%w: skill %q", subagent.ErrResolverMissing, name)
}

// scopedCommittedEvent reads one committed event only within allowed agent namespaces, excluding background sessions.
func (r *Run) scopedCommittedEvent(ctx context.Context, allowed map[string]bool, id event.EventID) (event.Event, error) {
	if evt, ok := r.lookupCachedEvent(id); ok {
		if evt.Owner.IsComplete() && allowed[string(evt.Owner.AgentID)] && !r.reflectionSessions[evt.Owner] {
			return evt, nil
		}
		return event.Event{}, fmt.Errorf("%w: event %s", plugin.ErrScopeUnauthorized, id)
	}
	if r.store == nil {
		return event.Event{}, ErrRetrievalUnwired
	}
	for _, addr := range r.trackedAddresses(ctx) {
		if !allowed[string(addr.AgentID)] || r.reflectionSessions[addr] {
			continue
		}
		rec, ok, err := r.store.Get(ctx, durable.Session(addr), id)
		if err != nil {
			return event.Event{}, err
		}
		if ok {
			if evt, decoded := eventOfRecord(rec); decoded {
				return evt, nil
			}
		}
	}
	return event.Event{}, fmt.Errorf("%w: %s", ErrCommittedFactMissing, id)
}

// builderFor builds the subagent builder; dynamic call_subagent leaves Flow nil so declared target or issuer flow applies.
func (r *Run) builderFor(agentID event.AgentID, decl *config.Declaration, agents map[event.AgentID]NativeAgent, modelTable map[event.AgentID]model.Model, byModelName map[string]model.Model, repos map[event.AgentID]skillRepository, chain map[event.AgentID]bool, bindTargetFlow bool, allowedMCP []string, allowedModels []string) subagent.Builder {
	targetSpec, _ := specOf(decl, agentID)
	targetModel := modelTable[agentID]
	repo := repos[agentID]
	allowedSkillSet := trimmedSet(repo.Names)
	allowedMCPSet := trimmedSet(allowedMCP)
	allowedModelSet := trimmedSet(allowedModels)
	allowedNamespaces := trimmedSet(memory.PartitionsOf(string(agentID), targetSpec.Memory.ReadNamespaces))
	builder := subagent.Builder{
		Facts: func(ctx context.Context, id event.EventID) (event.Event, error) {
			return r.scopedCommittedEvent(ctx, allowedNamespaces, id)
		},
		Model: func(_ context.Context, name string) (model.Model, error) {
			trimmed := strings.TrimSpace(name)
			if trimmed == "" {
				return nil, subagent.ErrModelMissing
			}
			if len(allowedModelSet) > 0 && !allowedModelSet[trimmed] {
				return nil, fmt.Errorf("%w: %q", subagent.ErrModelUnresolved, name)
			}
			if targetModel != nil && targetSpec.Model == trimmed {
				return targetModel, nil
			}
			if candidate, ok := byModelName[trimmed]; ok && candidate != nil {
				return candidate, nil
			}
			for _, candidate := range modelTable {
				if candidate != nil && candidate.Info().Name == trimmed {
					return candidate, nil
				}
			}
			return nil, fmt.Errorf("%w: %q", subagent.ErrModelUnresolved, name)
		},
		Skills: func(_ context.Context, names []string) (skill.Repository, error) {
			if len(names) == 0 {
				return nil, nil
			}
			selected := make(map[string]bool, len(names))
			for _, raw := range names {
				name := strings.TrimSpace(raw)
				if name == "" || !allowedSkillSet[name] {
					return nil, fmt.Errorf("%w: skill %q", subagent.ErrResolverMissing, raw)
				}
				selected[name] = true
			}
			if repo.Repository == nil {
				return nil, fmt.Errorf("%w: skills %v", subagent.ErrResolverMissing, names)
			}
			return &filteredSkillRepo{inner: repo.Repository, allowed: selected}, nil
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
						appendToolUnique(&out, tool)
					}
					continue
				}
				tool, found := byName[name]
				if !found {
					return nil, fmt.Errorf("%w: tool reference %q", subagent.ErrResolverMissing, name)
				}
				appendToolUnique(&out, tool)
			}
			return out, nil
		},
		MCP: func(ctx context.Context, names []string) ([]trpctool.ToolSet, error) {
			for _, raw := range names {
				if name := strings.TrimSpace(raw); name == "" || !allowedMCPSet[name] {
					return nil, fmt.Errorf("%w: mcp %q", subagent.ErrMCPUnresolved, raw)
				}
			}
			out := make([]trpctool.ToolSet, 0, len(names))
			for _, raw := range names {
				name := strings.TrimSpace(raw)
				if r.mcpRegistry != nil {
					if set, release, ok := r.mcpRegistry.Borrow(ctx, name); ok {
						out = append(out, &borrowedToolSet{inner: set, release: release})
						continue
					}
				}
				for _, borrowed := range out {
					_ = borrowed.Close()
				}
				return nil, fmt.Errorf("%w: mcp %q", subagent.ErrMCPUnresolved, name)
			}
			return out, nil
		},
	}
	if bindTargetFlow {
		builder.Flow = r.combinedFlows[agentID]
	}
	return builder
}

// borrowedToolSet returns one borrowed shared MCP reference to the registry on Close without closing the server.
type borrowedToolSet struct {
	inner   trpctool.ToolSet
	release func()
	once    sync.Once
}

func (s *borrowedToolSet) Tools(ctx context.Context) []trpctool.Tool { return s.inner.Tools(ctx) }
func (s *borrowedToolSet) Name() string                              { return s.inner.Name() }
func (s *borrowedToolSet) Close() error {
	s.once.Do(func() {
		if s.release != nil {
			s.release()
		}
	})
	return nil
}

// delegationGraphOf returns the static agent-to-agent delegation edges declared by decl.
func delegationGraphOf(decl *config.Declaration) map[string][]string {
	if decl == nil || len(decl.Agents) == 0 {
		return nil
	}
	graph := make(map[string][]string, len(decl.Agents))
	for _, spec := range decl.Agents {
		seen := map[string]bool{}
		for _, ref := range spec.Tools {
			target := agentRef(ref)
			if target == "" || seen[target] {
				continue
			}
			seen[target] = true
			graph[spec.ID] = append(graph[spec.ID], target)
		}
	}
	return graph
}

// targetAssembliesOf resolves every declared agent reference in spec.Tools to its target assembly.
func (r *Run) targetAssembliesOf(decl *config.Declaration, spec config.AgentSpec, repos map[event.AgentID]skillRepository) (map[string]*subagent.Assembly, error) {
	var targets map[string]*subagent.Assembly
	for _, ref := range spec.Tools {
		target := agentRef(ref)
		if target == "" {
			continue
		}
		targetID := event.AgentID(target)
		targetSpec, ok := specOf(decl, targetID)
		if !ok {
			return nil, fmt.Errorf("%w: %q referenced by %q", ErrUnknownAgentReference, target, spec.ID)
		}
		asm, err := r.assemblyOf(targetSpec, repos[targetID])
		if err != nil {
			return nil, err
		}
		if targets == nil {
			targets = map[string]*subagent.Assembly{}
		}
		targets[refAlias(ref, target)] = asm
	}
	return targets, nil
}

// declaredSubagentTool routes dynamic call_subagent calls naming an authorized declared agent to that agent's own assembly defaults.
type declaredSubagentTool struct {
	fallback    *subagent.Tool
	parent      *subagent.Assembly
	targets     map[string]*subagent.Assembly
	graph       map[string][]string
	run         *Run
	decl        *config.Declaration
	agents      map[event.AgentID]NativeAgent
	proxy       *delegationProxy
	modelTable  map[event.AgentID]model.Model
	byModelName map[string]model.Model
	repos       map[event.AgentID]skillRepository

	mu       sync.Mutex
	closed   bool
	declared map[event.AgentID]*subagent.Tool
}

var _ trpctool.CallableTool = (*declaredSubagentTool)(nil)

func (t *declaredSubagentTool) Declaration() *trpctool.Declaration {
	return t.fallback.Declaration()
}

func (t *declaredSubagentTool) Call(ctx context.Context, jsonArgs []byte) (any, error) {
	var header struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(jsonArgs, &header); err != nil || strings.TrimSpace(header.Name) == "" {
		return t.fallback.Call(ctx, jsonArgs)
	}
	targetAsm := t.targets[strings.TrimSpace(header.Name)]
	if targetAsm == nil {
		return t.fallback.Call(ctx, jsonArgs)
	}
	targetID := event.AgentID(strings.TrimSpace(targetAsm.Name))
	targetSpec, ok := specOf(t.decl, targetID)
	if !ok {
		return t.fallback.Call(ctx, jsonArgs)
	}
	targetTool, err := t.toolFor(targetID, targetSpec, targetAsm)
	if err != nil {
		return t.fallback.Call(ctx, jsonArgs)
	}
	return targetTool.Call(ctx, jsonArgs)
}

func (t *declaredSubagentTool) toolFor(targetID event.AgentID, targetSpec config.AgentSpec, targetAsm *subagent.Assembly) (*subagent.Tool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return t.fallback, nil
	}
	if existing, ok := t.declared[targetID]; ok {
		return existing, nil
	}
	var allowedMCP []string
	if targetAsm != nil {
		allowedMCP = targetAsm.MCP
	}
	targetBuilder := t.run.builderFor(targetID, t.decl, t.agents, t.modelTable, t.byModelName, t.repos, map[event.AgentID]bool{}, false, allowedMCP, []string{targetSpec.Model})
	created, err := subagent.NewTool(subagent.ToolOptions{
		Parent: t.parent, Targets: t.targets, DelegationGraph: t.graph,
		Builder: targetBuilder, Delegation: t.proxy, Lifecycle: t.run.ctx,
	})
	if err != nil {
		return nil, err
	}
	t.declared[targetID] = created
	return created, nil
}

func (t *declaredSubagentTool) Close(ctx context.Context) error {
	t.mu.Lock()
	t.closed = true
	extras := make([]*subagent.Tool, 0, len(t.declared))
	for _, tool := range t.declared {
		extras = append(extras, tool)
	}
	t.mu.Unlock()
	errs := []error{t.fallback.Close(ctx)}
	for _, tool := range extras {
		errs = append(errs, tool.Close(ctx))
	}
	return errors.Join(errs...)
}

// assemblyOf builds the subagent assembly of one declared agent after validating its prompt sources.
func (r *Run) assemblyOf(spec config.AgentSpec, repo skillRepository) (*subagent.Assembly, error) {
	if err := r.checkPromptFiles(spec); err != nil {
		return nil, err
	}
	skills := append([]string(nil), repo.Names...)
	if skills == nil {
		skills = []string{}
	}
	mcpServers := []string{}
	if agentHasMCPCall(spec) && r != nil {
		mcpServers = declaredMCPServers(r.decl)
	}
	definition := subagent.Definition{
		Name: spec.ID, Description: targetDescriptionOr(spec.ID, ""), Model: spec.Model,
		Skills: skills, MCP: mcpServers, Temperature: spec.Temperature,
		ThinkingEnabled: spec.ThinkingEnabled, ReasoningEffort: spec.ReasoningEffort, MaxTokens: spec.MaxTokens,
	}
	for _, ref := range spec.Tools {
		if target := agentRef(ref); target != "" {
			definition.Tools = append(definition.Tools, refAlias(ref, target))
		} else if ref.Name != subagent.CallSubagentRef {
			definition.Tools = append(definition.Tools, ref.Name)
		}
	}
	var promptSource state.PromptSource
	hasInline := r != nil && r.inlinePrompts != nil && r.inlinePrompts[event.AgentID(spec.ID)] != ""
	if !hasInline && spec.SystemPrompt.Text == "" {
		promptSource = state.PromptSource{Files: append([]config.FileRef(nil), spec.Files...)}
	}
	return &subagent.Assembly{Definition: definition, PromptSource: promptSource}, nil
}

// checkPromptFiles refuses an agent whose declared prompt files or builtin templates cannot be read.
func (r *Run) checkPromptFiles(spec config.AgentSpec) error {
	baseDir := ""
	if r != nil {
		if r.decl != nil && r.decl.PromptDir != "" {
			baseDir = r.decl.PromptDir
		} else {
			baseDir = r.workDir
		}
	}
	for _, ref := range spec.Files {
		if name, isBuiltin := prompts.ParseBuiltin(ref.Path); isBuiltin {
			if _, ok := prompts.Lookup(name); !ok {
				return fmt.Errorf("%w: agent %q unknown builtin template %q", ErrPromptFileUnreadable, spec.ID, ref.Path)
			}
			continue
		}
		path := anchorPath(baseDir, ref.Path)
		if _, err := os.ReadFile(path); err != nil {
			return fmt.Errorf("%w: agent %q file %q: %w", ErrPromptFileUnreadable, spec.ID, ref.Path, err)
		}
	}
	return nil
}

// targetDescriptionOr returns custom when non-empty, otherwise the default target description.
func targetDescriptionOr(name, custom string) string {
	if trimmed := strings.TrimSpace(custom); trimmed != "" {
		return trimmed
	}
	return "delegate one turn to the declared agent " + name
}

// splitList splits one comma separated parameter list.
func splitList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// specOf finds one declared agent specification by identity.
func specOf(decl *config.Declaration, id event.AgentID) (config.AgentSpec, bool) {
	if decl != nil {
		for _, spec := range decl.Agents {
			if spec.ID == string(id) {
				return spec, true
			}
		}
	}
	return config.AgentSpec{}, false
}
