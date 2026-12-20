// Package config defines the pure declaration layer of the runtime: the
// organization declaration read from a configuration source, together with the
// agent, tool, prompt and file references that declaration names.
//
// The package depends only on the Go standard library, gopkg.in/yaml.v3 and the
// embedded template leaf resources/prompts; it imports no runtime or assembly
// package. It describes data and holds no live objects (no model, tool or
// plugin instances, no connections, no locks). Turning a Declaration into live
// bindings belongs to the composition root and to the state owner, not here.
//
//   - config.go states the declaration vocabulary every host shares;
//   - decode.go maps a decoded source tree onto it, rejecting every key the surface does not name;
//   - source.go decodes the source syntax, while defaults.go, clone.go, plugin_mount.go and fingerprint.go hold the default pass, deep copy, mount merge and content fingerprint.
package config

import "time"

// Declaration is the complete organization declaration parsed from a
// configuration source.
//
// A Declaration describes an organization in terms of data only: the entry
// agent, optional provider and prompt defaults, the declared agent graph,
// plugin mounts, MCP servers and optional host application section.
// Applying defaults and normalizing content happens in the decode path that
// produces it.
type Declaration struct {
	// Entry is the name of the entry agent that receives application input.
	Entry string
	// Provider names the default provider alias when an agent names none.
	Provider string
	// Model names the default model when an agent names none.
	Model string
	// PromptDir names the base directory for relative prompt paths.
	PromptDir string
	// Providers declares named provider connections keyed by provider alias.
	Providers map[string]ProviderSpec
	// RequestTimeoutSeconds sets the default request timeout in seconds.
	RequestTimeoutSeconds int
	// Agents lists the declared agents in declaration order.
	Agents []AgentSpec
	// Plugins lists the plugin mounts the organization declares at the top
	// level: each entry names a registered module beside its optional disabled
	// switch and its with parameters.
	Plugins []PluginMount
	// Servers declares the MCP servers the organization binds by name: each
	// entry sets the transport, the endpoint and the environment variable
	// holding the key. An empty map binds no server, so the MCP gateways
	// answer the named empty state instead of reaching anything.
	Servers map[string]MCPServerSpec
	// App holds host-specific application configuration untouched by this layer.
	App map[string]any
	// Raw is the decoded source document before defaults and normalization are
	// applied.
	Raw map[string]any
}

// ProviderSpec names one provider connection entry in a declaration.
type ProviderSpec struct {
	// Provider names the protocol adapter, such as openai.
	Provider string `yaml:"provider"`
	// APIEndpoint overrides the default endpoint for this connection.
	APIEndpoint string `yaml:"api_endpoint"`
	// APIKeyEnv names the environment variable holding the API key.
	APIKeyEnv string `yaml:"api_key_env"`
}

// PromptSpec holds an agent system prompt as ordered file references or inline
// text. Setting both files and text in one block is rejected at decode time.
type PromptSpec struct {
	// Files lists prompt file paths or builtin:<name> references in order.
	Files []string `yaml:"files"`
	// Text carries an inline system prompt string.
	Text string `yaml:"text"`
}

// AgentSpec is the declaration of a single agent inside an organization: the
// core every host shares and the three domain sections it may declare (memory,
// file and exec). Every section is a plain field, so one file names
// every key of an agent declaration and a reader reaches a section by reading
// the field instead of going through a registration mechanism.
type AgentSpec struct {
	// ID identifies the agent within its declaration.
	ID string
	// Provider names the provider alias this agent uses, overriding the top-level default.
	Provider string
	// Model references the model the agent uses. The reference is a name that
	// the composition root resolves; this package never resolves it.
	Model string
	// SystemPrompt declares the agent system prompt as ordered files or inline text.
	SystemPrompt PromptSpec
	// SkillDirs lists skill directories made available to this agent.
	SkillDirs []string
	// Tools lists the agent's tool and sub-agent references. The list is the
	// configured face, the most the agent may see: the face a request carries
	// is a subset of it, the full list by default, and the host narrows it at
	// run time without republishing the binding.
	Tools []ToolRef
	// Plugins lists the agent's plugin mounts: a bare name mounts the plugin,
	// a "-" prefix disables it, and the mapping form names the module beside
	// its disabled switch and its with parameters. An empty list adds no
	// business plugin mounts of its own; MergePluginMounts combines top-level
	// and agent mounts and injects compress when context_window is positive
	// unless disabled with "-compress".
	Plugins []PluginMount
	// Files lists resolved prompt and skill files supplied to runtime state.
	Files []FileRef
	// FinalRound is the watchdog budget the invocations of this agent run
	// under. Every field of the zero budget is zero, which places no bound on
	// any invocation.
	FinalRound FinalRoundSpec
	// CompressThreshold is the share of the context window the replayed
	// projection may fill before the age fold runs, as a ratio of the window.
	// Zero reads the declaration default of 0.8 when context_window is positive.
	CompressThreshold float64
	// KeepRecentTasks is the number of recent task turns the age fold keeps
	// whole while it folds the older ones. Zero reads the declaration default
	// of 2 when context_window is positive.
	KeepRecentTasks int
	// ContextWindow is the session context size this agent presents, in tokens:
	// the capacity the declaration names for that session context. It is the
	// fold denominator — the projection may fill ContextWindow × CompressThreshold
	// before the age fold runs — and the assembly bound the request presents its
	// projected material under, so history past it degrades to tickets. Zero
	// declares no capacity, so nothing degrades and no fold is due.
	ContextWindow int
	// Temperature is the sampling temperature every request of this agent
	// carries. Nil declares no temperature, so the model default stands; a
	// declared zero is the deterministic sampling zero names, which is why the
	// field is a pointer instead of a value.
	Temperature *float64
	// ThinkingEnabled states whether the model's extended reasoning runs for
	// every request of this agent. Nil declares no switch, so the model default
	// stands; a declared false is the explicit off.
	ThinkingEnabled *bool
	// ReasoningEffort names the reasoning effort every request of this agent
	// carries. Empty declares no effort, so the model default stands.
	ReasoningEffort string
	// MaxTokens is the output limit every request of this agent carries: the
	// most tokens the model may generate, served as the provider's
	// GenerationConfig.MaxTokens. It bounds the answer alone and is distinct
	// from ContextWindow, the session input capacity.
	MaxTokens int
	// MaxCallsPerResponse bounds the tool calls one model response may admit.
	// A response above the bound parks its whole batch on the approval book as
	// one request. Zero declares no bound of its own.
	MaxCallsPerResponse int

	// Memory is the memory section this agent declares: the storage tier its
	// facts persist through, the namespaces it may read across partitions and
	// the semantic engine its recall vocabulary embeds with. The zero value
	// declares no memory binding.
	Memory MemorySpec
	// File is the file surface this agent declares: the root every relative
	// path of its file tools resolves under and the extra roots an absolute
	// read path may name. The zero value declares no file surface.
	File FileSpec
	// Exec is the execution face this agent declares: the monitor rhythm every
	// run of its execution tools starts from. The zero value declares no
	// rhythm, which is the runtime default.
	Exec ExecSpec
}

// MemorySpec is the memory declaration of one agent: the storage tier its facts
// persist through, the namespaces it is authorized to read across partitions,
// and the semantic engine its recall vocabulary generates its embeddings with.
type MemorySpec struct {
	// Type names the storage tier kind, or is empty for no tier.
	Type string `yaml:"type"`
	// Path is the root the storage tier opens, or is empty for no tier.
	Path string `yaml:"path"`
	// ReadNamespaces lists the namespaces this agent may read across
	// partitions, beside its own namespace.
	ReadNamespaces []string `yaml:"read_namespaces"`
	// Engine is the semantic engine the recall retrieval runs under; its zero
	// value names no engine, which is the keyword-only retrieval.
	Engine EngineSpec `yaml:"engine"`
}

// EngineSpec is the semantic engine behind one memory declaration: the
// retrieval backend and the embedding connection the vector leg embeds through.
type EngineSpec struct {
	// Backend names the retrieval backend.
	Backend string `yaml:"backend"`
	// Embedding is the connection the vector leg embeds through.
	Embedding EmbeddingSpec `yaml:"embedding"`
}

// EmbeddingSpec is one embedding connection: the protocol provider, the model,
// the environment variable holding the key, the vector width, and the optional
// endpoint that overrides the provider default.
type EmbeddingSpec struct {
	// Provider names the embedding protocol provider.
	Provider string `yaml:"provider"`
	// Model names the embedding model of that provider.
	Model string `yaml:"model"`
	// APIKeyEnv names the environment variable holding the key.
	APIKeyEnv string `yaml:"api_key_env"`
	// Dimensions is the vector width the connection declares.
	Dimensions int `yaml:"dimensions"`
	// APIEndpoint overrides the provider default endpoint when it is set.
	APIEndpoint string `yaml:"api_endpoint"`
}

// FileSpec is the file face one agent declares: the root every relative path of
// its file tools resolves under and the extra roots an absolute read path may
// name.
type FileSpec struct {
	// BaseDir is the directory every relative path resolves under; empty takes
	// the working directory when the face is declared some other way.
	BaseDir string `yaml:"base_dir"`
	// ReadRoots lists the extra roots an absolute read path may name beside the
	// base directory itself.
	ReadRoots []string `yaml:"read_roots"`
}

// ExecSpec is the execution face one agent declares: the monitor rhythm every
// run of its execution tools starts from.
type ExecSpec struct {
	// Monitor is the rhythm a run starts from; its zero fields take the
	// runtime defaults.
	Monitor MonitorSpec `yaml:"monitor"`
}

// MonitorSpec is one monitor rhythm: the cadence the run is observed at, the
// span it stays unchanged to count as stable, the span an interactive run
// stays unchanged to count as stable and the span after which a silent run
// is suspected dead. Every zero field takes the runtime default.
type MonitorSpec struct {
	// Interval is the observation cadence.
	Interval time.Duration `yaml:"interval"`
	// StableDuration is the span a run stays unchanged to count as stable.
	StableDuration time.Duration `yaml:"stable_duration"`
	// InteractiveStableDuration is the span an interactive run stays
	// unchanged to count as stable.
	InteractiveStableDuration time.Duration `yaml:"interactive_stable_duration"`
	// FakeDeadDuration is the span after which a silent run is suspected dead.
	FakeDeadDuration time.Duration `yaml:"fake_dead_duration"`
}

// MCPServerSpec is one MCP server the declaration binds: the transport, the
// endpoint and the environment variable holding the call key.
type MCPServerSpec struct {
	// Transport names the connection transport; empty takes the remote default.
	Transport string `yaml:"transport"`
	// URL is the endpoint the connection is opened against.
	URL string `yaml:"url"`
	// APIKeyEnv names the environment variable holding the call key.
	APIKeyEnv string `yaml:"api_key_env"`
}

// FinalRoundSpec is the declaration of one agent's watchdog budget: how many
// tool rounds one invocation may run and how long it may spend before its next
// decision becomes the closing round, the instruction that round carries and
// the timeout it runs under.
type FinalRoundSpec struct {
	// MaxRounds bounds the tool rounds one invocation may run; 0 removes the
	// bound.
	MaxRounds int
	// BudgetSeconds bounds the time one invocation may spend, in seconds; 0
	// removes the bound.
	BudgetSeconds float64
	// TimeoutSeconds bounds the closing round itself, in seconds; 0 takes the
	// runtime default timeout.
	TimeoutSeconds float64
	// Prompt is the closing instruction handed to the model; "" takes the
	// runtime default instruction or PromptFile.
	Prompt string
	// PromptFile references a prompt file or builtin:<name> template for the
	// closing round. Setting both Prompt and PromptFile is rejected at decode time.
	PromptFile string
}

// isZero reports whether the budget places no bound at all: every field is the
// zero of its kind, so the declaration states no watchdog.
func (s FinalRoundSpec) isZero() bool {
	return s == FinalRoundSpec{}
}

// isZero reports whether the prompt carries neither files nor inline text.
func (s PromptSpec) isZero() bool {
	return len(s.Files) == 0 && s.Text == ""
}

// ToolRef is a declaration-time reference to a tool or a sub-agent delegation
// target.
type ToolRef struct {
	// Kind classifies the reference as "tool" or "agent".
	Kind string
	// ID is the alias or tool identifier exposed to the model.
	ID string
	// Name is the normalized tool or delegation name exposed to the model.
	Name string
	// Agent names the target agent when Kind is "agent".
	Agent string
	// Params holds the reference's declaration-time parameters.
	Params map[string]string
	// Description holds inline tool description text.
	Description string
	// DescriptionFile names a file or builtin:<name> template holding the description.
	DescriptionFile string
	// EventParams lists call arguments forwarded as event references.
	EventParams []string
}

// FileRef references a prompt or skill file whose content is read at request
// boundaries.
type FileRef struct {
	// Path is the source-relative path of the referenced file.
	Path string
	// Kind identifies the role the file plays in request assembly.
	Kind FileKind
}

// FileKind identifies the role a referenced file plays in request assembly.
type FileKind string

const (
	// FileKindPrompt marks a file whose content is the agent's system prompt.
	FileKindPrompt FileKind = "prompt"
	// FileKindSkill marks a file whose content is a skill made available to the
	// agent.
	FileKindSkill FileKind = "skill"
)
