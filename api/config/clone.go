package config

// Clone returns a deep copy of the declaration. Mutating the copy does not
// change the original, and the copy owns its own raw document.
func (d *Declaration) Clone() *Declaration {
	if d == nil {
		return nil
	}
	out := &Declaration{
		Entry:                 d.Entry,
		Provider:              d.Provider,
		Model:                 d.Model,
		PromptDir:             d.PromptDir,
		Providers:             cloneProviderSpecs(d.Providers),
		RequestTimeoutSeconds: d.RequestTimeoutSeconds,
		Agents:                cloneAgents(d.Agents),
		Plugins:               clonePluginMounts(d.Plugins),
		Servers:               cloneServerSpecs(d.Servers),
		App:                   cloneRawMap(d.App),
		Raw:                   cloneRawMap(d.Raw),
	}
	return out
}

// AgentSpecs returns the declared agents as a deep copy, so callers may mutate
// the result without touching the declaration.
func (d *Declaration) AgentSpecs() []AgentSpec {
	return cloneAgents(d.Agents)
}

// RawDocument returns the decoded source document as a deep copy, so callers may
// mutate the result without touching the declaration.
func (d *Declaration) RawDocument() map[string]any {
	return cloneRawMap(d.Raw)
}

// cloneProviderSpecs deep copies declared provider connections.
func cloneProviderSpecs(in map[string]ProviderSpec) map[string]ProviderSpec {
	if in == nil {
		return nil
	}
	out := make(map[string]ProviderSpec, len(in))
	for name, spec := range in {
		out[name] = spec
	}
	return out
}

// cloneAgents deep copies a slice of agent specs.
func cloneAgents(in []AgentSpec) []AgentSpec {
	if in == nil {
		return nil
	}
	out := make([]AgentSpec, len(in))
	for i := range in {
		out[i] = cloneAgentSpec(in[i])
	}
	return out
}

// cloneAgentSpec deep copies one agent spec.
func cloneAgentSpec(in AgentSpec) AgentSpec {
	out := in
	out.SystemPrompt = PromptSpec{
		Files: cloneStrings(in.SystemPrompt.Files),
		Text:  in.SystemPrompt.Text,
	}
	out.SkillDirs = cloneStrings(in.SkillDirs)
	out.Tools = cloneToolRefs(in.Tools)
	out.Plugins = clonePluginMounts(in.Plugins)
	out.Files = cloneFileRefs(in.Files)
	out.Memory.ReadNamespaces = cloneStrings(in.Memory.ReadNamespaces)
	out.File.ReadRoots = cloneStrings(in.File.ReadRoots)
	out.Temperature = cloneFloat64(in.Temperature)
	out.ThinkingEnabled = cloneBool(in.ThinkingEnabled)
	return out
}

// cloneFloat64 deep copies one optional number, so a mutation through the copy
// does not reach the declaration it was cloned from.
func cloneFloat64(in *float64) *float64 {
	if in == nil {
		return nil
	}
	out := *in
	return &out
}

// cloneBool deep copies one optional switch, so a mutation through the copy
// does not reach the declaration it was cloned from.
func cloneBool(in *bool) *bool {
	if in == nil {
		return nil
	}
	out := *in
	return &out
}

// cloneServerSpecs deep copies the declared MCP servers.
func cloneServerSpecs(in map[string]MCPServerSpec) map[string]MCPServerSpec {
	if in == nil {
		return nil
	}
	out := make(map[string]MCPServerSpec, len(in))
	for name, spec := range in {
		out[name] = spec
	}
	return out
}

// cloneToolRefs deep copies a slice of tool refs.
func cloneToolRefs(in []ToolRef) []ToolRef {
	if in == nil {
		return nil
	}
	out := make([]ToolRef, len(in))
	for i := range in {
		out[i] = in[i]
		out[i].Params = cloneStringMap(in[i].Params)
		out[i].EventParams = cloneStrings(in[i].EventParams)
	}
	return out
}

// cloneFileRefs deep copies a slice of file refs.
func cloneFileRefs(in []FileRef) []FileRef {
	if in == nil {
		return nil
	}
	out := make([]FileRef, len(in))
	copy(out, in)
	return out
}

// clonePluginMounts deep copies a slice of plugin mounts, including every with
// parameter value.
func clonePluginMounts(in []PluginMount) []PluginMount {
	if in == nil {
		return nil
	}
	out := make([]PluginMount, len(in))
	for i := range in {
		out[i] = PluginMount{Name: in[i].Name, Disabled: in[i].Disabled, With: cloneRawMap(in[i].With)}
	}
	return out
}

// cloneStrings deep copies a slice of strings.
func cloneStrings(in []string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

// cloneStringMap deep copies a string map.
func cloneStringMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// cloneRawMap deep copies the decoded source document.
func cloneRawMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = cloneRawValue(v)
	}
	return out
}

// cloneRawValue deep copies one decoded plain value.
func cloneRawValue(in any) any {
	switch v := in.(type) {
	case map[string]any:
		return cloneRawMap(v)
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = cloneRawValue(v[i])
		}
		return out
	default:
		return in
	}
}
