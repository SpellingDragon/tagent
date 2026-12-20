package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

// Fingerprint returns the canonical organization fingerprint of d: a stable
// string derived solely from the declaration surface, namely the entry agent,
// optional provider and prompt defaults, the declared agent graph with its
// model selection, prompt sources, skill directories, tool declarations and
// sampling/guardrail settings. Live objects (model handles, tool instances,
// connections and locks) contribute nothing to the fingerprint.
//
// The fingerprint is the SHA-256 of the canonical JSON encoding of the
// declaration with defaults applied: omitted collections encode as empty ones,
// map keys encode in order, shorthand and explicit spellings normalize to one
// form and the decoded source document is left out. The declaration d is not
// modified.
func Fingerprint(d Declaration) (string, error) {
	normalized := d.Clone()
	applyDefaults(normalized)
	data, err := json.Marshal(canonicalOf(normalized))
	if err != nil {
		return "", fmt.Errorf("config: fingerprint: %w", err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// canonicalDeclaration is the declaration surface in canonical field order.
type canonicalDeclaration struct {
	Entry                 string                        `json:"entry"`
	Provider              string                        `json:"provider,omitempty"`
	Model                 string                        `json:"model,omitempty"`
	PromptDir             string                        `json:"prompt_dir,omitempty"`
	Providers             map[string]canonicalProvider  `json:"providers,omitempty"`
	RequestTimeoutSeconds int                           `json:"request_timeout_seconds,omitempty"`
	Agents                []canonicalAgent              `json:"agents"`
	Plugins               []canonicalPluginMount        `json:"plugins,omitempty"`
	Servers               map[string]canonicalMCPServer `json:"mcp_servers,omitempty"`
	App                   map[string]any                `json:"app,omitempty"`
}

// canonicalProvider is one provider connection in canonical field order.
type canonicalProvider struct {
	Provider    string `json:"provider,omitempty"`
	APIEndpoint string `json:"api_endpoint,omitempty"`
	APIKeyEnv   string `json:"api_key_env,omitempty"`
}

// canonicalPrompt is one system prompt declaration in canonical field order.
type canonicalPrompt struct {
	Files []string `json:"files,omitempty"`
	Text  string   `json:"text,omitempty"`
}

// canonicalPluginMount is one plugin mount in canonical field order: the bare
// name form and the parameterized mapping form of one plugin normalize onto
// the same entry.
type canonicalPluginMount struct {
	Name     string         `json:"name"`
	Disabled bool           `json:"disabled,omitempty"`
	With     map[string]any `json:"with,omitempty"`
}

// canonicalMCPServer is one declared MCP server in canonical field order.
type canonicalMCPServer struct {
	Transport string `json:"transport,omitempty"`
	URL       string `json:"url"`
	APIKeyEnv string `json:"api_key_env,omitempty"`
}

// canonicalAgentCore is the core of one agent spec in canonical field order.
type canonicalAgentCore struct {
	ID                  string                 `json:"id"`
	Provider            string                 `json:"provider,omitempty"`
	Model               string                 `json:"model"`
	SystemPrompt        *canonicalPrompt       `json:"system_prompt,omitempty"`
	SkillDirs           []string               `json:"skill_dirs,omitempty"`
	Tools               []canonicalToolRef     `json:"tools"`
	Plugins             []canonicalPluginMount `json:"plugins"`
	Files               []canonicalFileRef     `json:"files"`
	FinalRound          *canonicalFinalRound   `json:"final_round,omitempty"`
	CompressThreshold   float64                `json:"compress_threshold,omitempty"`
	KeepRecentTasks     int                    `json:"keep_recent_tasks,omitempty"`
	ContextWindow       int                    `json:"context_window"`
	Temperature         *float64               `json:"temperature,omitempty"`
	ThinkingEnabled     *bool                  `json:"thinking_enabled,omitempty"`
	ReasoningEffort     string                 `json:"reasoning_effort,omitempty"`
	MaxTokens           int                    `json:"max_tokens,omitempty"`
	MaxCallsPerResponse int                    `json:"max_calls_per_response,omitempty"`
}

// canonicalAgent is one agent spec in canonical field order: the core fields
// followed by the three domain sections, each encoded only while the agent
// declares it.
type canonicalAgent struct {
	canonicalAgentCore
	Memory *canonicalMemory `json:"memory,omitempty"`
	File   *canonicalFile   `json:"file,omitempty"`
	Exec   *canonicalExec   `json:"exec,omitempty"`
}

// canonicalMemory is one memory declaration in canonical field order.
type canonicalMemory struct {
	Type           string           `json:"type"`
	Path           string           `json:"path"`
	ReadNamespaces []string         `json:"read_namespaces"`
	Engine         *canonicalEngine `json:"engine,omitempty"`
}

// canonicalEngine is one semantic engine in canonical field order.
type canonicalEngine struct {
	Backend   string              `json:"backend"`
	Embedding *canonicalEmbedding `json:"embedding,omitempty"`
}

// canonicalEmbedding is one embedding connection in canonical field order.
type canonicalEmbedding struct {
	Provider    string `json:"provider"`
	Model       string `json:"model"`
	APIKeyEnv   string `json:"api_key_env"`
	Dimensions  int    `json:"dimensions,omitempty"`
	APIEndpoint string `json:"api_endpoint,omitempty"`
}

// canonicalFile is one file face in canonical field order.
type canonicalFile struct {
	BaseDir   string   `json:"base_dir"`
	ReadRoots []string `json:"read_roots"`
}

// canonicalExec is one execution face in canonical field order.
type canonicalExec struct {
	Monitor *canonicalMonitor `json:"monitor,omitempty"`
}

// canonicalMonitor is one monitor rhythm in canonical field order.
type canonicalMonitor struct {
	IntervalNS                  int64 `json:"interval_ns,omitempty"`
	StableDurationNS            int64 `json:"stable_duration_ns,omitempty"`
	InteractiveStableDurationNS int64 `json:"interactive_stable_duration_ns,omitempty"`
	FakeDeadDurationNS          int64 `json:"fake_dead_duration_ns,omitempty"`
}

// canonicalFinalRound is one agent's watchdog budget in canonical field order.
type canonicalFinalRound struct {
	MaxRounds      int     `json:"max_rounds,omitempty"`
	BudgetSeconds  float64 `json:"budget_seconds,omitempty"`
	TimeoutSeconds float64 `json:"timeout_seconds,omitempty"`
	Prompt         string  `json:"prompt,omitempty"`
	PromptFile     string  `json:"prompt_file,omitempty"`
}

// canonicalToolRef is one normalized tool or delegation reference in canonical field order.
type canonicalToolRef struct {
	Kind            string            `json:"kind"`
	Name            string            `json:"name"`
	Agent           string            `json:"agent,omitempty"`
	Params          map[string]string `json:"params"`
	Description     string            `json:"description,omitempty"`
	DescriptionFile string            `json:"description_file,omitempty"`
	EventParams     []string          `json:"event_params,omitempty"`
}

// canonicalFileRef is one file ref in canonical field order.
type canonicalFileRef struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
}

// canonicalOf maps a normalized declaration onto its canonical form.
func canonicalOf(d *Declaration) canonicalDeclaration {
	return canonicalDeclaration{
		Entry:                 d.Entry,
		Provider:              d.Provider,
		Model:                 d.Model,
		PromptDir:             d.PromptDir,
		Providers:             canonicalProviders(d.Providers),
		RequestTimeoutSeconds: d.RequestTimeoutSeconds,
		Agents:                canonicalAgents(d.Agents),
		Plugins:               canonicalPluginMounts(d.Plugins),
		Servers:               canonicalMCPServers(d.Servers),
		App:                   canonicalRawMap(d.App),
	}
}

// canonicalProviders maps provider specs onto canonical forms.
func canonicalProviders(in map[string]ProviderSpec) map[string]canonicalProvider {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]canonicalProvider, len(in))
	for name, spec := range in {
		out[name] = canonicalProvider{
			Provider:    spec.Provider,
			APIEndpoint: spec.APIEndpoint,
			APIKeyEnv:   spec.APIKeyEnv,
		}
	}
	return out
}

// canonicalPromptOf maps a system prompt spec onto its canonical form.
func canonicalPromptOf(s PromptSpec) *canonicalPrompt {
	if s.isZero() {
		return nil
	}
	return &canonicalPrompt{
		Files: canonicalOptionalStrings(s.Files),
		Text:  s.Text,
	}
}

// canonicalAgents maps agent specs onto canonical agent forms in declaration order.
func canonicalAgents(in []AgentSpec) []canonicalAgent {
	out := make([]canonicalAgent, 0, len(in))
	for _, a := range in {
		out = append(out, canonicalAgent{
			canonicalAgentCore: canonicalAgentCore{
				ID:                  a.ID,
				Provider:            a.Provider,
				Model:               a.Model,
				SystemPrompt:        canonicalPromptOf(a.SystemPrompt),
				SkillDirs:           canonicalOptionalStrings(a.SkillDirs),
				Tools:               canonicalToolRefs(a.Tools),
				Plugins:             canonicalPluginMounts(a.Plugins),
				Files:               canonicalFileRefs(a.Files),
				FinalRound:          canonicalFinalRoundOf(a.FinalRound),
				CompressThreshold:   a.CompressThreshold,
				KeepRecentTasks:     a.KeepRecentTasks,
				ContextWindow:       a.ContextWindow,
				Temperature:         a.Temperature,
				ThinkingEnabled:     a.ThinkingEnabled,
				ReasoningEffort:     strings.TrimSpace(a.ReasoningEffort),
				MaxTokens:           a.MaxTokens,
				MaxCallsPerResponse: a.MaxCallsPerResponse,
			},
			Memory: a.Memory.canonical(),
			File:   a.File.canonical(),
			Exec:   a.Exec.canonical(),
		})
	}
	return out
}

// canonical maps one memory declaration onto its canonical form.
func (s MemorySpec) canonical() *canonicalMemory {
	if s.isZero() {
		return nil
	}
	return &canonicalMemory{
		Type:           s.Type,
		Path:           s.Path,
		ReadNamespaces: canonicalStrings(s.ReadNamespaces),
		Engine:         s.Engine.canonical(),
	}
}

// isZero reports whether the memory declaration names no binding at all.
func (s MemorySpec) isZero() bool {
	return s.Type == "" && s.Path == "" && len(s.ReadNamespaces) == 0 && s.Engine.isZero()
}

// canonical maps one semantic engine onto its canonical form.
func (s EngineSpec) canonical() *canonicalEngine {
	if s.isZero() {
		return nil
	}
	return &canonicalEngine{
		Backend:   s.Backend,
		Embedding: s.Embedding.canonical(),
	}
}

// isZero reports whether the engine declaration names no engine at all.
func (s EngineSpec) isZero() bool {
	return s == EngineSpec{}
}

// canonical maps one embedding connection onto its canonical form.
func (s EmbeddingSpec) canonical() *canonicalEmbedding {
	if s.isZero() {
		return nil
	}
	return &canonicalEmbedding{
		Provider:    s.Provider,
		Model:       s.Model,
		APIKeyEnv:   s.APIKeyEnv,
		Dimensions:  s.Dimensions,
		APIEndpoint: s.APIEndpoint,
	}
}

// isZero reports whether the embedding declaration names no connection at all.
func (s EmbeddingSpec) isZero() bool {
	return s == EmbeddingSpec{}
}

// canonical maps one file face onto its canonical form.
func (s FileSpec) canonical() *canonicalFile {
	if s.isZero() {
		return nil
	}
	return &canonicalFile{BaseDir: s.BaseDir, ReadRoots: canonicalStrings(s.ReadRoots)}
}

// isZero reports whether the file declaration names no face at all.
func (s FileSpec) isZero() bool {
	return s.BaseDir == "" && len(s.ReadRoots) == 0
}

// canonical maps one execution face onto its canonical form.
func (s ExecSpec) canonical() *canonicalExec {
	if s.isZero() {
		return nil
	}
	return &canonicalExec{Monitor: s.Monitor.canonical()}
}

// isZero reports whether the execution face names no rhythm at all.
func (s ExecSpec) isZero() bool { return s.Monitor == MonitorSpec{} }

// canonical maps one monitor rhythm onto its canonical form.
func (s MonitorSpec) canonical() *canonicalMonitor {
	if s == (MonitorSpec{}) {
		return nil
	}
	return &canonicalMonitor{
		IntervalNS:                  int64(s.Interval),
		StableDurationNS:            int64(s.StableDuration),
		InteractiveStableDurationNS: int64(s.InteractiveStableDuration),
		FakeDeadDurationNS:          int64(s.FakeDeadDuration),
	}
}

// canonicalMCPServers maps declared servers onto their canonical forms.
func canonicalMCPServers(in map[string]MCPServerSpec) map[string]canonicalMCPServer {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]canonicalMCPServer, len(in))
	for name, spec := range in {
		out[name] = canonicalMCPServer{Transport: spec.Transport, URL: spec.URL, APIKeyEnv: spec.APIKeyEnv}
	}
	return out
}

// canonicalFinalRoundOf maps one watchdog budget onto its canonical form.
func canonicalFinalRoundOf(s FinalRoundSpec) *canonicalFinalRound {
	if s.isZero() {
		return nil
	}
	return &canonicalFinalRound{
		MaxRounds:      s.MaxRounds,
		BudgetSeconds:  s.BudgetSeconds,
		TimeoutSeconds: s.TimeoutSeconds,
		Prompt:         s.Prompt,
		PromptFile:     s.PromptFile,
	}
}

// normalizeToolRef maps shorthand and explicit spellings of one tool or delegation ref onto one canonical value.
func normalizeToolRef(r ToolRef) canonicalToolRef {
	kind := strings.TrimSpace(r.Kind)
	agent := strings.TrimSpace(r.Agent)
	name := strings.TrimSpace(r.Name)
	id := strings.TrimSpace(r.ID)
	if kind == "" && agent != "" {
		kind = "agent"
	}
	if kind == "" {
		kind = "tool"
	}
	params := canonicalStringMap(r.Params)
	if kind == "agent" {
		if name == "" {
			name = id
		}
		if name == "" {
			name = agent
		}
		if agent != "" {
			params["agent"] = agent
		}
	} else {
		if name == "" {
			name = id
		}
	}
	return canonicalToolRef{
		Kind:            kind,
		Name:            name,
		Agent:           agent,
		Params:          params,
		Description:     r.Description,
		DescriptionFile: r.DescriptionFile,
		EventParams:     canonicalOptionalStrings(r.EventParams),
	}
}

// canonicalToolRefs maps tool refs onto canonical tool ref forms.
func canonicalToolRefs(in []ToolRef) []canonicalToolRef {
	out := make([]canonicalToolRef, 0, len(in))
	for _, r := range in {
		out = append(out, normalizeToolRef(r))
	}
	return out
}

// canonicalFileRefs maps file refs onto canonical file ref forms.
func canonicalFileRefs(in []FileRef) []canonicalFileRef {
	out := make([]canonicalFileRef, 0, len(in))
	for _, f := range in {
		out = append(out, canonicalFileRef{Path: f.Path, Kind: string(f.Kind)})
	}
	return out
}

// canonicalStrings maps a string slice onto its canonical form.
func canonicalStrings(in []string) []string {
	out := make([]string, 0, len(in))
	out = append(out, in...)
	return out
}

// canonicalOptionalStrings returns nil for empty slices so omitempty drops them.
func canonicalOptionalStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

// canonicalPluginMounts maps plugin mounts onto canonical forms, preserving declared order.
func canonicalPluginMounts(in []PluginMount) []canonicalPluginMount {
	out := make([]canonicalPluginMount, 0, len(in))
	for _, m := range in {
		out = append(out, canonicalPluginMount{Name: m.Name, Disabled: m.Disabled, With: cloneRawMap(m.With)})
	}
	return out
}

// canonicalStringMap maps a string map onto its canonical form.
func canonicalStringMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// canonicalRawMap returns nil for empty maps so omitempty drops them.
func canonicalRawMap(in map[string]any) map[string]any {
	if len(in) == 0 {
		return nil
	}
	return cloneRawMap(in)
}
