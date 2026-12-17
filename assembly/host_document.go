// The host document dialect one Boot call decodes: the declared agents, their
// prompts, tools and providers, and the model each agent samples through. The
// document maps onto the shared declaration vocabulary; the optional feature
// declarations (governance, telemetry, meditation and plugins) normalize into
// plugin mounts that the single Module registry builds.
package assembly

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/document"
	"github.com/SpellingDragon/tagent/api/plugin"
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

// ErrUnknownAgentReference reports an agent reference that names no declared
// agent.
var ErrUnknownAgentReference = errors.New("tagent: the agent reference names no declared agent")

// ErrUnknownHostTool reports a declared tool id this host does not contribute.
var ErrUnknownHostTool = errors.New("tagent: the declared tool is not contributed by this host")

// ErrConflictingFeatureMount reports a feature declared through both a
// dedicated document field and an explicit plugin mount of the same name.
var ErrConflictingFeatureMount = errors.New("tagent: the feature is declared twice in one scope")

// hostDocument is the host document dialect one Boot call decodes.
type hostDocument struct {
	Entry          string                          `yaml:"entry"`
	Provider       string                          `yaml:"provider"`
	Model          string                          `yaml:"model"`
	PromptDir      string                          `yaml:"prompt_dir"`
	Providers      map[string]hostProvider         `yaml:"providers"`
	Agents         map[string]hostAgent            `yaml:"agents"`
	Storage        hostStorage                     `yaml:"storage"`
	TimeoutSeconds int                             `yaml:"request_timeout_seconds"`
	MCPServers     map[string]config.MCPServerSpec `yaml:"mcp_servers"`
	Governance     map[string]any                  `yaml:"governance"`
	Telemetry      config.TelemetrySpec            `yaml:"telemetry"`
	Meditation     config.MeditationSpec           `yaml:"meditation"`
	Plugins        []config.PluginMount            `yaml:"plugins"`
	App            map[string]any                  `yaml:"app"`
}

// hostStorage is the top-level storage section of a host document.
type hostStorage struct {
	Type string `yaml:"type"`
	Root string `yaml:"root"`
}

// hostProvider is one entry of the provider registry.
type hostProvider struct {
	Provider    string `yaml:"provider"`
	APIEndpoint string `yaml:"api_endpoint"`
	APIKeyEnv   string `yaml:"api_key_env"`
}

// hostAgent is one agent section of a host document.
type hostAgent struct {
	Provider          string                `yaml:"provider"`
	Model             string                `yaml:"model"`
	SystemPrompt      hostPrompt            `yaml:"system_prompt"`
	Tools             []hostToolRef         `yaml:"tools"`
	SkillDirs         []string              `yaml:"skill_dirs"`
	ReadRoot          string                `yaml:"read_root"`
	FinalRound        *hostFinalRound       `yaml:"final_round"`
	Memory            config.MemorySpec     `yaml:"memory"`
	Meditation        config.MeditationSpec `yaml:"meditation"`
	File              config.FileSpec       `yaml:"file"`
	Exec              config.ExecSpec       `yaml:"exec"`
	Governance        map[string]any        `yaml:"governance"`
	Telemetry         config.TelemetrySpec  `yaml:"telemetry"`
	Plugins           []config.PluginMount  `yaml:"plugins"`
	Temperature       *float64              `yaml:"temperature"`
	ThinkingEnabled   *bool                 `yaml:"thinking_enabled"`
	ReasoningEffort   string                `yaml:"reasoning_effort"`
	MaxTokens         int                   `yaml:"max_tokens"`
	MaxToolIterations int                   `yaml:"max_tool_iterations"`
	MaxCallsPerResp   int                   `yaml:"max_calls_per_response"`
	ContextWindow     *int                  `yaml:"context_window"`
	CompressThreshold float64               `yaml:"compress_threshold"`
	KeepRecentTasks   int                   `yaml:"keep_recent_tasks"`
}

// hostPrompt is the prompt section of one agent.
type hostPrompt struct {
	Files []string `yaml:"files"`
}

// hostFinalRound is the watchdog budget one agent declares.
type hostFinalRound struct {
	MaxRounds      int     `yaml:"max_rounds"`
	BudgetSeconds  float64 `yaml:"budget_seconds"`
	TimeoutSeconds float64 `yaml:"timeout_seconds"`
	Prompt         string  `yaml:"prompt"`
}

// hostToolRef is one tool reference of an agent declaration.
type hostToolRef struct {
	Kind            string   `yaml:"kind"`
	ID              string   `yaml:"id"`
	Agent           string   `yaml:"agent"`
	DescriptionFile string   `yaml:"description_file"`
	EventParams     []string `yaml:"event_params"`
}

// loadHostDocument reads and strictly decodes the configuration source one Boot
// call starts with.
func loadHostDocument(path string) (*hostDocument, error) {
	if strings.TrimSpace(path) == "" {
		return nil, ErrHostConfigMissing
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("tagent: read %s: %w", path, err)
	}
	doc := &hostDocument{}
	if err := config.DecodeStrict(path, raw, doc); err != nil {
		return nil, fmt.Errorf("tagent: %w", err)
	}
	if strings.TrimSpace(doc.PromptDir) == "" {
		doc.PromptDir = "."
	}
	return doc, nil
}

// Declaration maps the host document onto the shared organization declaration
// with all feature declarations normalized into plugin mounts.
func (d *hostDocument) Declaration() (*config.Declaration, error) {
	agents := make(map[string]config.AgentSpec, len(d.Agents))
	for id := range d.Agents {
		entry := d.Agents[id]
		mounts, err := mergeMounts(entry.Plugins, derivedAgentMounts(entry))
		if err != nil {
			return nil, fmt.Errorf("tagent: agent %q plugins: %w", id, err)
		}
		spec := config.AgentSpec{
			ID:                  id,
			Model:               d.modelName(id),
			FinalRound:          entry.finalRound(),
			Temperature:         entry.Temperature,
			ThinkingEnabled:     entry.ThinkingEnabled,
			ReasoningEffort:     entry.ReasoningEffort,
			MaxTokens:           entry.MaxTokens,
			MaxToolIterations:   entry.MaxToolIterations,
			MaxCallsPerResponse: entry.MaxCallsPerResp,
			ContextWindow:       derefInt(entry.ContextWindow),
			CompressThreshold:   entry.CompressThreshold,
			KeepRecentTasks:     entry.KeepRecentTasks,
			Memory:              entry.Memory,
			Meditation:          entry.Meditation,
			File:                entry.File,
			Exec:                entry.Exec,
			Plugins:             mounts,
		}
		files, err := d.promptFiles(id)
		if err != nil {
			return nil, err
		}
		spec.Files = files
		refs, err := d.toolRefs(id)
		if err != nil {
			return nil, err
		}
		spec.Tools = refs
		agents[id] = spec
	}
	topMounts, err := mergeMounts(d.Plugins, derivedTopMounts(*d))
	if err != nil {
		return nil, fmt.Errorf("tagent: document plugins: %w", err)
	}
	mapped := document.Document{Entry: d.Entry, Agents: agents, Servers: d.MCPServers, Plugins: topMounts}
	return mapped.Declaration()
}

// derivedTopMounts normalizes the top-level feature declarations of a document.
func derivedTopMounts(d hostDocument) []config.PluginMount {
	var mounts []config.PluginMount
	if len(d.Governance) > 0 {
		mounts = append(mounts, config.PluginMount{Name: "governance", With: cloneMap(d.Governance)})
	}
	if d.Telemetry.OTelEnabled || strings.TrimSpace(d.Telemetry.Endpoint) != "" {
		mounts = append(mounts, config.PluginMount{Name: "telemetry", With: telemetryParams(d.Telemetry)})
	}
	if !zeroMeditation(d.Meditation) {
		mounts = append(mounts, config.PluginMount{Name: "meditation", With: meditationParams(d.Meditation)})
	}
	return mounts
}

// derivedAgentMounts normalizes the agent-level feature declarations.
func derivedAgentMounts(a hostAgent) []config.PluginMount {
	var mounts []config.PluginMount
	if len(a.Governance) > 0 {
		mounts = append(mounts, config.PluginMount{Name: "governance", With: cloneMap(a.Governance)})
	}
	if a.Telemetry.OTelEnabled || strings.TrimSpace(a.Telemetry.Endpoint) != "" {
		mounts = append(mounts, config.PluginMount{Name: "telemetry", With: telemetryParams(a.Telemetry)})
	}
	if !zeroMeditation(a.Meditation) {
		mounts = append(mounts, config.PluginMount{Name: "meditation", With: meditationParams(a.Meditation)})
	}
	return mounts
}

// mergeMounts joins explicit plugin mounts with normalized feature mounts and
// refuses one module named twice.
func mergeMounts(explicit, derived []config.PluginMount) ([]config.PluginMount, error) {
	out := make([]config.PluginMount, 0, len(explicit)+len(derived))
	seen := make(map[string]bool, len(explicit))
	for _, mount := range explicit {
		name := strings.TrimSpace(mount.Name)
		if seen[name] {
			return nil, fmt.Errorf("%w: module %q", plugin.ErrDuplicateMount, name)
		}
		seen[name] = true
		out = append(out, mount)
	}
	for _, mount := range derived {
		name := strings.TrimSpace(mount.Name)
		if seen[name] {
			return nil, fmt.Errorf("%w: module %q", ErrConflictingFeatureMount, name)
		}
		seen[name] = true
		out = append(out, mount)
	}
	return out, nil
}

// zeroMeditation reports whether one meditation section declares nothing.
func zeroMeditation(spec config.MeditationSpec) bool {
	return !spec.Enabled && spec.Interval == 0 && spec.MinGap == 0 && spec.PromptFile == "" &&
		len(spec.ObservedNamespaces) == 0 && len(spec.DeliverTo) == 0
}

// meditationParams maps one declaration section onto module parameters.
func meditationParams(spec config.MeditationSpec) map[string]any {
	params := map[string]any{}
	if spec.Interval > 0 {
		params["interval"] = spec.Interval.String()
	}
	if spec.MinGap > 0 {
		params["min_gap"] = spec.MinGap.String()
	}
	if strings.TrimSpace(spec.PromptFile) != "" {
		params["prompt_file"] = spec.PromptFile
	}
	if len(spec.DeliverTo) > 0 {
		params["deliver_to"] = append([]string(nil), spec.DeliverTo...)
	}
	if len(spec.ObservedNamespaces) > 0 {
		params["observed_namespaces"] = append([]string(nil), spec.ObservedNamespaces...)
	}
	return params
}

// telemetryParams maps one telemetry section onto module parameters.
func telemetryParams(spec config.TelemetrySpec) map[string]any {
	return map[string]any{"otel_enabled": spec.OTelEnabled, "endpoint": spec.Endpoint}
}

// cloneMap copies one free-form parameter map.
func cloneMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

// promptFiles reads the prompt files one declared agent is assembled from.
func (d *hostDocument) promptFiles(id string) ([]config.FileRef, error) {
	files, _, err := document.PromptFiles(d.PromptDir, d.Agents[id].SystemPrompt.Files)
	if err != nil {
		return nil, fmt.Errorf("tagent: %w", err)
	}
	return files, nil
}

// modelName reports the model one agent runs against.
func (d *hostDocument) modelName(id string) string {
	if name := strings.TrimSpace(d.Agents[id].Model); name != "" {
		return name
	}
	return strings.TrimSpace(d.Model)
}

// finalRound reports the watchdog budget of one agent section.
func (a hostAgent) finalRound() config.FinalRoundSpec {
	if a.FinalRound == nil {
		return config.FinalRoundSpec{}
	}
	return config.FinalRoundSpec{
		MaxRounds:      a.FinalRound.MaxRounds,
		BudgetSeconds:  a.FinalRound.BudgetSeconds,
		TimeoutSeconds: a.FinalRound.TimeoutSeconds,
		Prompt:         a.FinalRound.Prompt,
	}
}

// toolRefs resolves the tool references one declared agent carries.
func (d *hostDocument) toolRefs(id string) ([]config.ToolRef, error) {
	refs := make([]config.ToolRef, 0, len(d.Agents[id].Tools))
	for _, ref := range d.Agents[id].Tools {
		kind := strings.TrimSpace(ref.Kind)
		if kind == "" && strings.TrimSpace(ref.Agent) != "" {
			kind = "agent"
		}
		switch kind {
		case "tool":
			if !hostContributes(ref.ID) {
				return nil, fmt.Errorf("%w: %q declared by %q", ErrUnknownHostTool, ref.ID, id)
			}
			refs = append(refs, config.ToolRef{Name: ref.ID})
		case "agent":
			target := strings.TrimSpace(ref.Agent)
			if _, ok := d.Agents[target]; target == "" || !ok {
				return nil, fmt.Errorf("%w: %q referenced by %q", ErrUnknownAgentReference, target, id)
			}
			params := map[string]string{subagent.ParamAgent: target}
			if file := strings.TrimSpace(ref.DescriptionFile); file != "" {
				params[subagent.ParamDescriptionFile] = filepath.Join(d.PromptDir, file)
			}
			if len(ref.EventParams) > 0 {
				params[subagent.ParamEventParams] = strings.Join(ref.EventParams, ",")
			}
			name := target
			if declared := strings.TrimSpace(ref.ID); declared != "" {
				name = declared
			}
			refs = append(refs, config.ToolRef{Name: name, Params: params})
		default:
			return nil, fmt.Errorf("tagent: agent %q declares tool kind %q, which this host does not wire", id, ref.Kind)
		}
	}
	return refs, nil
}

// hostToolIDs lists the tool ids the host assembly accepts in a declaration.
var hostToolIDs = append(append([]string{
	recall.QueryToolName,
	recall.GetToolName,
	recall.RecentToolName,
	recall.TraceToolName,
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

// modelFor constructs the native model of one declared agent from its provider
// entry.
func (d *hostDocument) modelFor(agentID, providerName, modelName string, client *http.Client) (trpcmodel.Model, error) {
	providerName = strings.TrimSpace(providerName)
	provider, ok := d.Providers[providerName]
	if !ok {
		return nil, fmt.Errorf("tagent: the host document declares no provider %q", providerName)
	}
	if protocol := strings.TrimSpace(provider.Provider); protocol != "" && protocol != "openai" {
		return nil, fmt.Errorf("tagent: provider %q runs protocol %q, which this host does not wire", providerName, protocol)
	}
	modelName = strings.TrimSpace(modelName)
	if modelName == "" {
		return nil, fmt.Errorf("tagent: agent %q declares no model", agentID)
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
	if agentID == strings.TrimSpace(d.Entry) {
		if override := os.Getenv(hostAPIEndpointEnv); override != "" {
			endpoint = override
		}
	}
	opts := []trpcopenai.Option{
		trpcopenai.WithAPIKey(key),
		trpcopenai.WithOptimizeForCache(false),
	}
	if agentID == strings.TrimSpace(d.Entry) {
		opts = append(opts, trpcopenai.WithChatTelemetry(true))
	}
	if endpoint != "" {
		opts = append(opts, trpcopenai.WithBaseURL(endpoint))
	}
	if client != nil {
		opts = append(opts, trpcopenai.WithOpenAIOptions(option.WithHTTPClient(client)))
	}
	return trpcopenai.New(modelName, opts...), nil
}

// hostAPIEndpointEnv names the environment variable that overrides the endpoint
// of the entry agent's provider.
const hostAPIEndpointEnv = "TAGENT_API_ENDPOINT"

// requestTimeout reports the HTTP timeout the models of this document run
// under.
func (d *hostDocument) requestTimeout() time.Duration {
	if d.TimeoutSeconds > 0 {
		return time.Duration(d.TimeoutSeconds) * time.Second
	}
	return 10 * time.Minute
}

// modelRef reports the provider registry key and model name one declared agent
// resolves in this document.
func (d *hostDocument) modelRef(id string) (string, string) {
	providerName := strings.TrimSpace(d.Agents[id].Provider)
	if providerName == "" {
		providerName = strings.TrimSpace(d.Provider)
	}
	return providerName, d.modelName(id)
}

// derefInt reports the pointed integer or zero.
func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// nativeModels builds the native model of every declared agent of this document.
func (d *hostDocument) nativeModels(ctx context.Context) (map[string]trpcmodel.Model, error) {
	client := &http.Client{Timeout: d.requestTimeout()}
	out := make(map[string]trpcmodel.Model, len(d.Agents))
	for id := range d.Agents {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		providerName, modelName := d.modelRef(id)
		native, err := d.modelFor(id, providerName, modelName, client)
		if err != nil {
			return nil, err
		}
		out[id] = native
	}
	return out, nil
}
