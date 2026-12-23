// The declaration normalization and native model construction helpers shared by
// Boot and Assemble over the single api/config.Declaration model.
package assembly

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/resources/prompts"
	"github.com/SpellingDragon/tagent/tool/exec"
	tagentfile "github.com/SpellingDragon/tagent/tool/file"
	"github.com/SpellingDragon/tagent/tool/knowledge"
	mcpgw "github.com/SpellingDragon/tagent/tool/mcp"
	"github.com/SpellingDragon/tagent/tool/recall"
	"github.com/SpellingDragon/tagent/tool/spec"
	"github.com/SpellingDragon/tagent/tool/subagent"

	"github.com/openai/openai-go/option"
	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"
	trpcopenai "trpc.group/trpc-go/trpc-agent-go/model/openai"
)

// ErrUnknownAgentReference reports an agent reference that names no declared agent.
var ErrUnknownAgentReference = errors.New("tagent: the agent reference names no declared agent")

// ErrUnknownHostTool reports a declared tool id this host does not contribute.
var ErrUnknownHostTool = errors.New("tagent: the declared tool is not contributed by this host")

// ErrSkillDirInvalid reports a declared skill directory that does not exist or is not a directory.
var ErrSkillDirInvalid = errors.New("tagent: the declared skill directory is invalid")

// hostAPIEndpointEnv names the environment variable overriding the entry provider endpoint.
const hostAPIEndpointEnv = "TAGENT_API_ENDPOINT"

// hostToolIDs lists the tool ids the host assembly accepts in a declaration.
var hostToolIDs = append(append([]string{
	recall.QueryToolName,
	recall.GetToolName,
	recall.RecentToolName,
	knowledge.SkillSearchToolName,
	knowledge.SkillLoadToolName,
	spec.ToolName,
}, tagentfile.Names()...),
	exec.PresetName,
	subagent.CallSubagentRef,
	mcpgw.ToolNameMCPCall,
	mcpgw.ToolNameMCPDiscover,
)

// hostContributes reports whether the host assembly accepts one tool id.
func hostContributes(id string) bool {
	for _, name := range hostToolIDs {
		if name == id {
			return true
		}
	}
	return false
}

// sortAgentSpecs returns declared agents with entry first and the rest sorted by ID.
func sortAgentSpecs(entry string, agents []config.AgentSpec) []config.AgentSpec {
	out := make([]config.AgentSpec, 0, len(agents))
	var rest []config.AgentSpec
	for _, spec := range agents {
		if spec.ID == entry {
			out = append(out, spec)
			continue
		}
		rest = append(rest, spec)
	}
	sort.Slice(rest, func(i, j int) bool { return rest[i].ID < rest[j].ID })
	return append(out, rest...)
}

// anchorPath converts relative paths to clean absolute paths anchored at base.
func anchorPath(base, raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	native := filepath.FromSlash(trimmed)
	if filepath.IsAbs(native) {
		return filepath.Clean(native)
	}
	return filepath.Clean(filepath.Join(base, native))
}

// normalizeDeclaration clones decl, anchors relative paths once against baseDir, and verifies prompt readability.
func normalizeDeclaration(decl *config.Declaration, baseDir string) (*config.Declaration, map[event.AgentID]string, error) {
	if decl == nil {
		return nil, nil, ErrHostConfigMissing
	}
	cloned := decl.Clone()
	entry := strings.TrimSpace(cloned.Entry)
	if entry == "" || len(cloned.Agents) == 0 {
		return nil, nil, ErrDeclarationInvalid
	}
	cloned.Entry = entry
	declaredIDs := make(map[string]bool, len(cloned.Agents))
	for _, spec := range cloned.Agents {
		id := strings.TrimSpace(spec.ID)
		if id == "" {
			return nil, nil, ErrDeclarationInvalid
		}
		if declaredIDs[id] {
			return nil, nil, fmt.Errorf("%w: duplicate agent %q", ErrDeclarationInvalid, id)
		}
		declaredIDs[id] = true
	}
	if !declaredIDs[entry] {
		return nil, nil, fmt.Errorf("%w: entry %q not declared", ErrDeclarationInvalid, entry)
	}

	if strings.TrimSpace(baseDir) == "" {
		baseDir = "."
	}
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return nil, nil, fmt.Errorf("tagent: resolve base dir %q: %w", baseDir, err)
	}
	promptBase := absBase
	if strings.TrimSpace(cloned.PromptDir) != "" {
		promptBase = anchorPath(absBase, cloned.PromptDir)
	}
	cloned.PromptDir = promptBase
	cloned.Agents = sortAgentSpecs(entry, cloned.Agents)

	inlinePrompts := map[event.AgentID]string{}
	defaultProvider := strings.TrimSpace(cloned.Provider)
	defaultModel := strings.TrimSpace(cloned.Model)
	for i := range cloned.Agents {
		spec := &cloned.Agents[i]
		spec.ID = strings.TrimSpace(spec.ID)
		if strings.TrimSpace(spec.Provider) == "" {
			spec.Provider = defaultProvider
		}
		if strings.TrimSpace(spec.Model) == "" {
			spec.Model = defaultModel
		}
		if len(spec.SystemPrompt.Files) > 0 && spec.SystemPrompt.Text != "" {
			return nil, nil, fmt.Errorf("%w: agent %q sets both system_prompt.files and system_prompt.text", ErrDeclarationInvalid, spec.ID)
		}
		if spec.SystemPrompt.Text != "" {
			inlinePrompts[event.AgentID(spec.ID)] = spec.SystemPrompt.Text
		}
		files, err := normalizePromptFiles(spec.ID, promptBase, absBase, spec.SystemPrompt.Files, spec.Files)
		if err != nil {
			return nil, nil, err
		}
		spec.Files = files

		if len(spec.SkillDirs) > 0 {
			dirs := make([]string, 0, len(spec.SkillDirs))
			seenDir := map[string]bool{}
			for _, dir := range spec.SkillDirs {
				anchored := anchorPath(absBase, dir)
				if anchored == "" {
					continue
				}
				info, statErr := os.Stat(anchored)
				if statErr != nil {
					return nil, nil, fmt.Errorf("%w: agent %q skill_dir %q: %w", ErrSkillDirInvalid, spec.ID, dir, statErr)
				}
				if !info.IsDir() {
					return nil, nil, fmt.Errorf("%w: agent %q skill_dir %q is not a directory", ErrSkillDirInvalid, spec.ID, dir)
				}
				if !seenDir[anchored] {
					seenDir[anchored] = true
					dirs = append(dirs, anchored)
				}
			}
			spec.SkillDirs = dirs
		}
		if strings.TrimSpace(spec.Memory.Path) != "" {
			spec.Memory.Path = anchorPath(absBase, spec.Memory.Path)
		}
		if strings.TrimSpace(spec.File.BaseDir) != "" {
			spec.File.BaseDir = anchorPath(absBase, spec.File.BaseDir)
		}
		if len(spec.File.ReadRoots) > 0 {
			roots := make([]string, 0, len(spec.File.ReadRoots))
			for _, root := range spec.File.ReadRoots {
				if anchored := anchorPath(absBase, root); anchored != "" {
					roots = append(roots, anchored)
				}
			}
			spec.File.ReadRoots = roots
		}
		if spec.FinalRound.Prompt != "" && strings.TrimSpace(spec.FinalRound.PromptFile) != "" {
			return nil, nil, fmt.Errorf("%w: agent %q sets both final_round.prompt and final_round.prompt_file", ErrDeclarationInvalid, spec.ID)
		}
		if pf := strings.TrimSpace(spec.FinalRound.PromptFile); pf != "" {
			if name, isBuiltin := prompts.ParseBuiltin(pf); isBuiltin {
				body, ok := prompts.Lookup(name)
				if !ok {
					return nil, nil, fmt.Errorf("%w: agent %q unknown builtin template %q", ErrPromptFileUnreadable, spec.ID, pf)
				}
				spec.FinalRound.Prompt = body
				spec.FinalRound.PromptFile = ""
			} else {
				anchored := anchorPath(promptBase, pf)
				body, err := os.ReadFile(anchored)
				if err != nil {
					return nil, nil, fmt.Errorf("%w: agent %q final_round.prompt_file %q: %w", ErrPromptFileUnreadable, spec.ID, pf, err)
				}
				spec.FinalRound.Prompt = string(body)
				spec.FinalRound.PromptFile = ""
			}
		}
		refs, err := normalizeToolRefs(spec.ID, promptBase, declaredIDs, spec.Tools)
		if err != nil {
			return nil, nil, err
		}
		spec.Tools = refs
	}
	return cloned, inlinePrompts, nil
}

// normalizePromptFiles anchors prompt references and verifies readability before any storage directory is opened.
func normalizePromptFiles(agentID, promptBase, absBase string, declared []string, existing []config.FileRef) ([]config.FileRef, error) {
	if len(existing) == 0 && len(declared) == 0 {
		return nil, nil
	}
	source := existing
	if len(source) == 0 {
		source = make([]config.FileRef, 0, len(declared))
		for _, entry := range declared {
			source = append(source, config.FileRef{Path: entry, Kind: config.FileKindPrompt})
		}
	}
	out := make([]config.FileRef, 0, len(source))
	for _, ref := range source {
		kind := ref.Kind
		if kind == "" {
			kind = config.FileKindPrompt
		}
		rawPath := strings.TrimSpace(ref.Path)
		if rawPath == "" {
			continue
		}
		if name, isBuiltin := prompts.ParseBuiltin(rawPath); isBuiltin {
			if _, ok := prompts.Lookup(name); !ok {
				return nil, fmt.Errorf("%w: agent %q unknown builtin template %q", ErrPromptFileUnreadable, agentID, rawPath)
			}
			out = append(out, config.FileRef{Path: prompts.BuiltinPrefix + strings.TrimSpace(name), Kind: kind})
			continue
		}
		base := promptBase
		if kind == config.FileKindSkill {
			base = absBase
		}
		absPath := anchorPath(base, rawPath)
		if _, err := os.ReadFile(absPath); err != nil {
			return nil, fmt.Errorf("%w: agent %q file %q: %w", ErrPromptFileUnreadable, agentID, rawPath, err)
		}
		out = append(out, config.FileRef{Path: absPath, Kind: kind})
	}
	return out, nil
}

// normalizeToolRefs validates tool and delegation references, rejects shadowed or duplicate names, and anchors relative description files to baseDir.
func normalizeToolRefs(agentID, baseDir string, declaredIDs map[string]bool, refs []config.ToolRef) ([]config.ToolRef, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	out := make([]config.ToolRef, 0, len(refs))
	seen := make(map[string]bool, len(refs))
	for _, ref := range refs {
		kind := strings.TrimSpace(ref.Kind)
		explicitAgent := strings.TrimSpace(ref.Agent)
		paramAgent := agentRef(ref)
		target := explicitAgent
		if target == "" {
			target = paramAgent
		}
		if kind == "" {
			if target != "" {
				kind = "agent"
			} else {
				kind = "tool"
			}
		}
		switch kind {
		case "tool":
			name := strings.TrimSpace(ref.Name)
			if name == "" {
				name = strings.TrimSpace(ref.ID)
			}
			if _, has := ref.Params[subagent.ParamEventParams]; has || len(ref.EventParams) > 0 {
				return nil, fmt.Errorf("%w: agent %q tool %q sets event_params", ErrDeclarationInvalid, agentID, name)
			}
			if _, has := ref.Params[subagent.ParamAgent]; has || explicitAgent != "" {
				return nil, fmt.Errorf("%w: agent %q tool %q sets agent target %q", ErrDeclarationInvalid, agentID, name, target)
			}
			if _, has := ref.Params[subagent.ParamDescriptionFile]; has || strings.TrimSpace(ref.DescriptionFile) != "" {
				return nil, fmt.Errorf("%w: agent %q tool %q sets description_file", ErrDeclarationInvalid, agentID, name)
			}
			if !hostContributes(name) {
				return nil, fmt.Errorf("%w: %q declared by %q", ErrUnknownHostTool, name, agentID)
			}
			if seen[name] {
				return nil, fmt.Errorf("%w: agent %q declares duplicate tool %q", ErrDeclarationInvalid, agentID, name)
			}
			seen[name] = true
			ref.Kind = "tool"
			ref.ID = name
			ref.Name = name
			out = append(out, ref)
		case "agent":
			if explicitAgent != "" && paramAgent != "" && explicitAgent != paramAgent {
				return nil, fmt.Errorf("%w: agent %q delegation target %q conflicts with params.agent %q", ErrDeclarationInvalid, agentID, explicitAgent, paramAgent)
			}
			if target == "" || !declaredIDs[target] {
				return nil, fmt.Errorf("%w: %q referenced by %q", ErrUnknownAgentReference, target, agentID)
			}
			name := strings.TrimSpace(ref.Name)
			if name == "" {
				name = strings.TrimSpace(ref.ID)
			}
			if name == "" {
				name = target
			}
			if hostContributes(name) || name == "exec_run" || name == "exec_release" {
				return nil, fmt.Errorf("%w: agent %q delegation %q shadows host tool", ErrDeclarationInvalid, agentID, name)
			}
			if seen[name] {
				return nil, fmt.Errorf("%w: agent %q declares duplicate tool %q", ErrDeclarationInvalid, agentID, name)
			}
			seen[name] = true
			params := make(map[string]string, len(ref.Params)+3)
			for k, v := range ref.Params {
				params[k] = v
			}
			params[subagent.ParamAgent] = target
			descFile := strings.TrimSpace(ref.DescriptionFile)
			if descFile == "" {
				descFile = strings.TrimSpace(params[subagent.ParamDescriptionFile])
			}
			if descFile != "" {
				if builtinName, isBuiltin := prompts.ParseBuiltin(descFile); isBuiltin {
					body, ok := prompts.Lookup(builtinName)
					if !ok {
						return nil, fmt.Errorf("%w: agent %q unknown builtin template %q", ErrPromptFileUnreadable, agentID, descFile)
					}
					if ref.Description == "" {
						ref.Description = body
					}
					ref.DescriptionFile = ""
					delete(params, subagent.ParamDescriptionFile)
				} else {
					anchored := anchorPath(baseDir, descFile)
					if _, err := os.ReadFile(anchored); err != nil {
						return nil, fmt.Errorf("%w: agent %q description_file %q: %w", ErrPromptFileUnreadable, agentID, descFile, err)
					}
					if strings.TrimSpace(ref.DescriptionFile) != "" {
						ref.DescriptionFile = anchored
					}
					params[subagent.ParamDescriptionFile] = anchored
				}
			}
			if len(ref.EventParams) > 0 && strings.TrimSpace(params[subagent.ParamEventParams]) == "" {
				params[subagent.ParamEventParams] = strings.Join(ref.EventParams, ",")
			}
			ref.Kind = "agent"
			ref.ID = name
			ref.Name = name
			ref.Agent = target
			ref.Params = params
			out = append(out, ref)
		default:
			return nil, fmt.Errorf("%w: agent %q declares tool kind %q, which this host does not wire", ErrDeclarationInvalid, agentID, ref.Kind)
		}
	}
	return out, nil
}

// requestTimeoutOf reports the HTTP timeout configured for provider clients.
func requestTimeoutOf(decl *config.Declaration) time.Duration {
	if decl != nil && decl.RequestTimeoutSeconds > 0 {
		return time.Duration(decl.RequestTimeoutSeconds) * time.Second
	}
	return 10 * time.Minute
}

// nativeModelsFor constructs the native model of every declared agent from decl.Providers.
func nativeModelsFor(ctx context.Context, decl *config.Declaration) (map[event.AgentID]trpcmodel.Model, error) {
	client := &http.Client{Timeout: requestTimeoutOf(decl)}
	entry := strings.TrimSpace(decl.Entry)
	out := make(map[event.AgentID]trpcmodel.Model, len(decl.Agents))
	for _, spec := range decl.Agents {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		providerName := strings.TrimSpace(spec.Provider)
		if providerName == "" {
			providerName = strings.TrimSpace(decl.Provider)
		}
		provider, ok := decl.Providers[providerName]
		if !ok {
			return nil, fmt.Errorf("tagent: the host document declares no provider %q", providerName)
		}
		if protocol := strings.TrimSpace(provider.Provider); protocol != "" && protocol != "openai" {
			return nil, fmt.Errorf("tagent: provider %q runs protocol %q, which this host does not wire", providerName, protocol)
		}
		modelName := strings.TrimSpace(spec.Model)
		if modelName == "" {
			modelName = strings.TrimSpace(decl.Model)
		}
		if modelName == "" {
			return nil, fmt.Errorf("tagent: agent %q declares no model", spec.ID)
		}
		keyEnv := strings.TrimSpace(provider.APIKeyEnv)
		if keyEnv == "" {
			return nil, fmt.Errorf("tagent: provider %q names no api_key_env", providerName)
		}
		key := os.Getenv(keyEnv)
		if key == "" {
			return nil, fmt.Errorf("tagent: provider %q requires %s in the environment", providerName, keyEnv)
		}
		endpoint := strings.TrimSpace(provider.APIEndpoint)
		if spec.ID == entry {
			if override := os.Getenv(hostAPIEndpointEnv); override != "" {
				endpoint = override
			}
		}
		opts := []trpcopenai.Option{
			trpcopenai.WithAPIKey(key),
			trpcopenai.WithOptimizeForCache(false),
		}
		if spec.ID == entry {
			opts = append(opts, trpcopenai.WithChatTelemetry(true))
		}
		if endpoint != "" {
			opts = append(opts, trpcopenai.WithBaseURL(endpoint))
		}
		if client != nil {
			opts = append(opts, trpcopenai.WithOpenAIOptions(option.WithHTTPClient(client)))
		}
		out[event.AgentID(spec.ID)] = trpcopenai.New(modelName, opts...)
	}
	return out, nil
}
