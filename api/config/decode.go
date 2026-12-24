// The strict mapping face of the declaration layer: it maps a decoded source
// tree onto the declaration vocabulary in config.go, rejecting every key the
// surface does not name, every repeated key and every value of the wrong shape,
// and it names the offending source, line and field path in the error.
package config

import (
	"fmt"
	"math"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/SpellingDragon/tagent/resources/prompts"
)

// LoadDeclaration reads path and decodes it through ParseDeclaration.
func LoadDeclaration(path string) (*Declaration, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("config: %s: %w", path, err)
	}
	return ParseDeclaration(path, data)
}

// ParseDeclaration decodes data according to the extension of source, applies
// strict schema validation, and runs default normalization.
func ParseDeclaration(source string, data []byte) (*Declaration, error) {
	root, err := decodeSource(source, data)
	if err != nil {
		return nil, err
	}
	d, err := decodeDeclaration(source, root)
	if err != nil {
		return nil, err
	}
	applyDefaults(d)
	return d, nil
}

// decodeDeclaration maps the decoded source tree onto the declaration types,
// rejecting every key the declaration surface does not name. An empty or null
// document maps onto the zero declaration.
func decodeDeclaration(source string, root *sourceNode) (*Declaration, error) {
	d := &Declaration{}
	if root == nil || (root.kind == sourceScalar && root.scalar == nil) {
		return d, nil
	}
	if root.kind != sourceMap {
		return nil, &decodeError{source: source, line: root.line, reason: "expected a mapping"}
	}
	d.Raw = rawDocument(root)
	fields, err := mapFields(
		source, "", root,
		"entry", "provider", "model", "prompt_dir", "providers",
		"request_timeout_seconds", "agents", "plugins", "mcp_servers", "app",
	)
	if err != nil {
		return nil, err
	}
	if d.Entry, err = stringField(source, "entry", fields["entry"]); err != nil {
		return nil, err
	}
	if d.Provider, err = stringField(source, "provider", fields["provider"]); err != nil {
		return nil, err
	}
	if d.Model, err = stringField(source, "model", fields["model"]); err != nil {
		return nil, err
	}
	if d.PromptDir, err = stringField(source, "prompt_dir", fields["prompt_dir"]); err != nil {
		return nil, err
	}
	if d.Providers, err = providersField(source, "providers", fields["providers"]); err != nil {
		return nil, err
	}
	if d.RequestTimeoutSeconds, err = countField(source, "request_timeout_seconds", fields["request_timeout_seconds"]); err != nil {
		return nil, err
	}
	if d.Agents, err = agentsField(source, fields["agents"]); err != nil {
		return nil, err
	}
	if d.Plugins, err = pluginsField(source, "plugins", fields["plugins"]); err != nil {
		return nil, err
	}
	if d.Servers, err = mcpServersField(source, "mcp_servers", fields["mcp_servers"]); err != nil {
		return nil, err
	}
	if d.App, err = appField(source, "app", fields["app"]); err != nil {
		return nil, err
	}
	return d, nil
}

// providersField maps a free-form providers mapping onto ProviderSpec entries.
func providersField(source, field string, e *sourceEntry) (map[string]ProviderSpec, error) {
	if isAbsent(e) {
		return nil, nil
	}
	if e.value.kind != sourceMap {
		return nil, &decodeError{source: source, line: entryLine(e), field: field, reason: "expected a mapping"}
	}
	entries, err := mapEntryFields(source, field, e.value)
	if err != nil {
		return nil, err
	}
	out := make(map[string]ProviderSpec, len(entries))
	for name, ent := range entries {
		spec, err := providerField(source, joinField(field, name), ent)
		if err != nil {
			return nil, err
		}
		out[name] = spec
	}
	return out, nil
}

// providerField maps one provider connection entry onto ProviderSpec.
func providerField(source, field string, e *sourceEntry) (ProviderSpec, error) {
	spec := ProviderSpec{}
	if isAbsent(e) || e.value.kind != sourceMap {
		return spec, &decodeError{source: source, line: entryLine(e), field: field, reason: "expected a mapping"}
	}
	fields, err := mapFields(source, field, e.value, "provider", "api_endpoint", "api_key_env")
	if err != nil {
		return spec, err
	}
	if spec.Provider, err = stringField(source, joinField(field, "provider"), fields["provider"]); err != nil {
		return spec, err
	}
	if spec.APIEndpoint, err = stringField(source, joinField(field, "api_endpoint"), fields["api_endpoint"]); err != nil {
		return spec, err
	}
	if spec.APIKeyEnv, err = stringField(source, joinField(field, "api_key_env"), fields["api_key_env"]); err != nil {
		return spec, err
	}
	return spec, nil
}

// appField maps the optional free-form application section.
func appField(source, field string, e *sourceEntry) (map[string]any, error) {
	if isAbsent(e) {
		return nil, nil
	}
	if e.value.kind != sourceMap {
		return nil, &decodeError{source: source, line: entryLine(e), field: field, reason: "expected a mapping"}
	}
	if err := validateUniqueSourceMap(source, field, e.value); err != nil {
		return nil, err
	}
	return rawDocument(e.value), nil
}

// validateUniqueSourceMap rejects duplicate keys anywhere inside a free-form
// source subtree.
func validateUniqueSourceMap(source, path string, n *sourceNode) error {
	if n == nil {
		return nil
	}
	switch n.kind {
	case sourceMap:
		seen := make(map[string]int, len(n.entries))
		for i := range n.entries {
			e := &n.entries[i]
			childPath := joinField(path, e.key)
			if _, dup := seen[e.key]; dup {
				return &decodeError{source: source, line: e.line, field: childPath, reason: "duplicate field"}
			}
			seen[e.key] = e.line
			if err := validateUniqueSourceMap(source, childPath, e.value); err != nil {
				return err
			}
		}
	case sourceSeq:
		for i, item := range n.seq {
			if err := validateUniqueSourceMap(source, indexPath(path, i), item); err != nil {
				return err
			}
		}
	}
	return nil
}

// mcpServersField maps one free-form mapping of server names onto the server
// declarations it binds; an absent or null field binds no server.
func mcpServersField(source, field string, e *sourceEntry) (map[string]MCPServerSpec, error) {
	if isAbsent(e) {
		return nil, nil
	}
	if e.value.kind != sourceMap {
		return nil, &decodeError{source: source, line: entryLine(e), field: field, reason: "expected a mapping"}
	}
	entries, err := mapEntryFields(source, field, e.value)
	if err != nil {
		return nil, err
	}
	out := make(map[string]MCPServerSpec, len(entries))
	for name, ent := range entries {
		server, err := mcpServerField(source, joinField(field, name), ent)
		if err != nil {
			return nil, err
		}
		out[name] = server
	}
	return out, nil
}

// mcpServerField maps one MCP server declaration onto its spec.
func mcpServerField(source, field string, e *sourceEntry) (MCPServerSpec, error) {
	spec := MCPServerSpec{}
	if isAbsent(e) {
		return spec, &decodeError{source: source, line: entryLine(e), field: field, reason: "expected a mapping"}
	}
	if e.value.kind != sourceMap {
		return spec, &decodeError{source: source, line: entryLine(e), field: field, reason: "expected a mapping"}
	}
	fields, err := mapFields(source, field, e.value, "transport", "url", "api_key_env")
	if err != nil {
		return spec, err
	}
	if spec.Transport, err = stringField(source, joinField(field, "transport"), fields["transport"]); err != nil {
		return spec, err
	}
	if spec.URL, err = requiredStringField(source, field, e.value, "url", fields["url"]); err != nil {
		return spec, err
	}
	if spec.APIKeyEnv, err = stringField(source, joinField(field, "api_key_env"), fields["api_key_env"]); err != nil {
		return spec, err
	}
	return spec, nil
}

// mapFields indexes the entries of one fixed-shape mapping by key, rejecting
// keys outside the declared field set and repeated keys by name.
func mapFields(source, path string, n *sourceNode, allowed ...string) (map[string]*sourceEntry, error) {
	known := make(map[string]bool, len(allowed))
	for _, name := range allowed {
		known[name] = true
	}
	fields := make(map[string]*sourceEntry, len(n.entries))
	for i := range n.entries {
		e := &n.entries[i]
		if !known[e.key] {
			return nil, &decodeError{source: source, line: e.line, field: joinField(path, e.key), reason: "unknown field", cause: ErrUnknownConfigKey}
		}
		if _, dup := fields[e.key]; dup {
			return nil, &decodeError{source: source, line: e.line, field: joinField(path, e.key), reason: "duplicate field"}
		}
		fields[e.key] = e
	}
	return fields, nil
}

// mapEntryFields indexes the entries of one free-form mapping by key, rejecting
// repeated keys by name.
func mapEntryFields(source, path string, n *sourceNode) (map[string]*sourceEntry, error) {
	fields := make(map[string]*sourceEntry, len(n.entries))
	for i := range n.entries {
		e := &n.entries[i]
		if _, dup := fields[e.key]; dup {
			return nil, &decodeError{source: source, line: e.line, field: joinField(path, e.key), reason: "duplicate field"}
		}
		fields[e.key] = e
	}
	return fields, nil
}

// agentsField maps either an ordered agents mapping or an agents sequence onto
// agent specs in declaration order, rejecting duplicate agent IDs.
func agentsField(source string, e *sourceEntry) ([]AgentSpec, error) {
	if isAbsent(e) {
		return nil, nil
	}
	switch e.value.kind {
	case sourceMap:
		seen := make(map[string]bool, len(e.value.entries))
		agents := make([]AgentSpec, 0, len(e.value.entries))
		for i := range e.value.entries {
			ent := &e.value.entries[i]
			id := strings.TrimSpace(ent.key)
			if id == "" {
				return nil, &decodeError{source: source, line: ent.line, field: "agents", reason: "agent id is empty"}
			}
			if seen[id] {
				return nil, &decodeError{source: source, line: ent.line, field: joinField("agents", id), reason: "duplicate field"}
			}
			seen[id] = true
			if isAbsent(ent) {
				agents = append(agents, AgentSpec{ID: id})
				continue
			}
			agent, err := decodeAgent(source, joinField("agents", id), ent.value, false)
			if err != nil {
				return nil, err
			}
			agent.ID = id
			agents = append(agents, *agent)
		}
		return agents, nil
	case sourceSeq:
		seen := make(map[string]bool, len(e.value.seq))
		agents := make([]AgentSpec, 0, len(e.value.seq))
		for i, item := range e.value.seq {
			agent, err := decodeAgent(source, indexPath("agents", i), item, true)
			if err != nil {
				return nil, err
			}
			if seen[agent.ID] {
				return nil, &decodeError{source: source, line: nodeLine(item), field: joinField(indexPath("agents", i), "id"), reason: fmt.Sprintf("duplicate agent id %q", agent.ID)}
			}
			seen[agent.ID] = true
			agents = append(agents, *agent)
		}
		return agents, nil
	default:
		return nil, &decodeError{source: source, line: entryLine(e), field: "agents", reason: "expected a mapping or sequence"}
	}
}

// agentKeys are the generic agent keys the declaration surface accepts in host
// declarations.
var agentKeys = []string{
	"provider", "model", "system_prompt", "tools", "skill_dirs",
	"final_round", "memory", "file", "exec", "plugins",
	"temperature", "thinking_enabled", "reasoning_effort",
	"max_tokens", "max_calls_per_response", "context_window",
}

// decodeAgent maps one agent mapping onto an agent spec. Sequence items permit
// an explicit id field while map entries take the map key as their ID.
func decodeAgent(source, path string, n *sourceNode, allowID bool) (*AgentSpec, error) {
	if n == nil || n.kind != sourceMap {
		return nil, &decodeError{source: source, line: nodeLine(n), field: path, reason: "expected a mapping"}
	}
	allowed := agentKeys
	if allowID {
		allowed = make([]string, 0, len(agentKeys)+1)
		allowed = append(allowed, "id")
		allowed = append(allowed, agentKeys...)
	}
	fields, err := mapFields(source, path, n, allowed...)
	if err != nil {
		return nil, err
	}
	a := &AgentSpec{}
	if allowID {
		if a.ID, err = requiredStringField(source, path, n, "id", fields["id"]); err != nil {
			return nil, err
		}
	}
	if a.Provider, err = stringField(source, joinField(path, "provider"), fields["provider"]); err != nil {
		return nil, err
	}
	if a.Model, err = stringField(source, joinField(path, "model"), fields["model"]); err != nil {
		return nil, err
	}
	if a.SystemPrompt, err = promptField(source, joinField(path, "system_prompt"), fields["system_prompt"]); err != nil {
		return nil, err
	}
	if a.SkillDirs, err = stringSeqField(source, joinField(path, "skill_dirs"), fields["skill_dirs"]); err != nil {
		return nil, err
	}
	if a.Tools, err = toolRefsField(source, joinField(path, "tools"), fields["tools"]); err != nil {
		return nil, err
	}
	if a.Plugins, err = pluginsField(source, joinField(path, "plugins"), fields["plugins"]); err != nil {
		return nil, err
	}
	if a.FinalRound, err = finalRoundField(source, joinField(path, "final_round"), fields["final_round"]); err != nil {
		return nil, err
	}
	if a.ContextWindow, err = countField(source, joinField(path, "context_window"), fields["context_window"]); err != nil {
		return nil, err
	}
	if a.Temperature, err = optionalFloatField(source, joinField(path, "temperature"), fields["temperature"]); err != nil {
		return nil, err
	}
	if a.ThinkingEnabled, err = optionalBoolField(source, joinField(path, "thinking_enabled"), fields["thinking_enabled"]); err != nil {
		return nil, err
	}
	if a.ReasoningEffort, err = stringField(source, joinField(path, "reasoning_effort"), fields["reasoning_effort"]); err != nil {
		return nil, err
	}
	if a.MaxTokens, err = countField(source, joinField(path, "max_tokens"), fields["max_tokens"]); err != nil {
		return nil, err
	}
	if a.MaxCallsPerResponse, err = countField(source, joinField(path, "max_calls_per_response"), fields["max_calls_per_response"]); err != nil {
		return nil, err
	}
	if a.Memory, err = memoryField(source, joinField(path, "memory"), fields["memory"]); err != nil {
		return nil, err
	}
	if a.File, err = fileField(source, joinField(path, "file"), fields["file"]); err != nil {
		return nil, err
	}
	if a.Exec, err = execField(source, joinField(path, "exec"), fields["exec"]); err != nil {
		return nil, err
	}
	return a, nil
}

// promptField decodes a system_prompt entry from either a scalar inline string
// or a mapping over files and text, rejecting simultaneous files and text.
func promptField(source, field string, e *sourceEntry) (PromptSpec, error) {
	spec := PromptSpec{}
	if isAbsent(e) {
		return spec, nil
	}
	switch e.value.kind {
	case sourceScalar:
		text, err := stringNode(source, field, e.value)
		if err != nil {
			return spec, err
		}
		spec.Text = text
		return spec, nil
	case sourceMap:
		fields, err := mapFields(source, field, e.value, "files", "text")
		if err != nil {
			return spec, err
		}
		if spec.Files, err = stringSeqField(source, joinField(field, "files"), fields["files"]); err != nil {
			return spec, err
		}
		if spec.Text, err = stringField(source, joinField(field, "text"), fields["text"]); err != nil {
			return spec, err
		}
		if len(spec.Files) > 0 && spec.Text != "" {
			return spec, &decodeError{source: source, line: entryLine(fields["text"]), field: field, reason: "files and text are mutually exclusive"}
		}
		for i, ref := range spec.Files {
			if err := validateBuiltinRef(source, nodeLine(e.value), indexPath(joinField(field, "files"), i), ref); err != nil {
				return spec, err
			}
		}
		return spec, nil
	default:
		return spec, &decodeError{source: source, line: entryLine(e), field: field, reason: "expected a string or a mapping"}
	}
}

// validateBuiltinRef verifies that any builtin:<name> reference resolves to an
// embedded template in resources/prompts.
func validateBuiltinRef(source string, line int, field, ref string) error {
	name, isBuiltin := prompts.ParseBuiltin(ref)
	if !isBuiltin {
		return nil
	}
	if _, ok := prompts.Lookup(name); !ok {
		return &decodeError{source: source, line: line, field: field, reason: fmt.Sprintf("unknown builtin template %q", ref)}
	}
	return nil
}

// sectionFields reads one optional section mapping.
func sectionFields(source, field string, e *sourceEntry, keys ...string) (map[string]*sourceEntry, bool, error) {
	if isAbsent(e) {
		return nil, false, nil
	}
	if e.value.kind != sourceMap {
		return nil, false, &decodeError{source: source, line: entryLine(e), field: field, reason: "expected a mapping"}
	}
	fields, err := mapFields(source, field, e.value, keys...)
	if err != nil {
		return nil, false, err
	}
	return fields, true, nil
}

// memoryField maps one memory section mapping onto its declaration.
func memoryField(source, field string, e *sourceEntry) (MemorySpec, error) {
	spec := MemorySpec{}
	fields, declared, err := sectionFields(source, field, e, "type", "path", "read_namespaces", "engine")
	if err != nil || !declared {
		return spec, err
	}
	if spec.Type, err = stringField(source, joinField(field, "type"), fields["type"]); err != nil {
		return MemorySpec{}, err
	}
	if spec.Path, err = stringField(source, joinField(field, "path"), fields["path"]); err != nil {
		return MemorySpec{}, err
	}
	if spec.ReadNamespaces, err = stringSeqField(source, joinField(field, "read_namespaces"), fields["read_namespaces"]); err != nil {
		return MemorySpec{}, err
	}
	if spec.Engine, err = engineField(source, joinField(field, "engine"), fields["engine"]); err != nil {
		return MemorySpec{}, err
	}
	return spec, nil
}

// engineField maps one semantic engine section onto its declaration.
func engineField(source, field string, e *sourceEntry) (EngineSpec, error) {
	spec := EngineSpec{}
	fields, declared, err := sectionFields(source, field, e, "backend", "embedding")
	if err != nil || !declared {
		return spec, err
	}
	if spec.Backend, err = stringField(source, joinField(field, "backend"), fields["backend"]); err != nil {
		return EngineSpec{}, err
	}
	if spec.Embedding, err = embeddingField(source, joinField(field, "embedding"), fields["embedding"]); err != nil {
		return EngineSpec{}, err
	}
	return spec, nil
}

// embeddingField maps one embedding connection onto its declaration.
func embeddingField(source, field string, e *sourceEntry) (EmbeddingSpec, error) {
	spec := EmbeddingSpec{}
	fields, declared, err := sectionFields(source, field, e, "provider", "model", "api_key_env", "dimensions", "api_endpoint")
	if err != nil || !declared {
		return spec, err
	}
	if spec.Provider, err = stringField(source, joinField(field, "provider"), fields["provider"]); err != nil {
		return EmbeddingSpec{}, err
	}
	if spec.Model, err = stringField(source, joinField(field, "model"), fields["model"]); err != nil {
		return EmbeddingSpec{}, err
	}
	if spec.APIKeyEnv, err = stringField(source, joinField(field, "api_key_env"), fields["api_key_env"]); err != nil {
		return EmbeddingSpec{}, err
	}
	if spec.Dimensions, err = countField(source, joinField(field, "dimensions"), fields["dimensions"]); err != nil {
		return EmbeddingSpec{}, err
	}
	if spec.APIEndpoint, err = stringField(source, joinField(field, "api_endpoint"), fields["api_endpoint"]); err != nil {
		return EmbeddingSpec{}, err
	}
	return spec, nil
}

// maxExecUserLen caps an operating-system account name or numeric UID accepted
// in exec.user.
const maxExecUserLen = 64

// execUserPattern matches a valid POSIX-style operating-system account name
// (optional trailing $ for machine accounts) or a decimal numeric UID, rejecting
// whitespace, path separators, colons and leading hyphens.
var execUserPattern = regexp.MustCompile(`\A(?:[a-zA-Z_][a-zA-Z0-9_.-]*\$?|[0-9]+)\z`)

// fileField maps one file section mapping onto its declaration.
func fileField(source, field string, e *sourceEntry) (FileSpec, error) {
	spec := FileSpec{}
	fields, declared, err := sectionFields(source, field, e, "base_dir")
	if err != nil || !declared {
		return spec, err
	}
	if spec.BaseDir, err = stringField(source, joinField(field, "base_dir"), fields["base_dir"]); err != nil {
		return FileSpec{}, err
	}
	return spec, nil
}

// execField maps one exec section mapping onto its declaration.
func execField(source, field string, e *sourceEntry) (ExecSpec, error) {
	spec := ExecSpec{}
	fields, declared, err := sectionFields(source, field, e, "user", "monitor")
	if err != nil || !declared {
		return spec, err
	}
	userField := joinField(field, "user")
	rawUser, err := stringField(source, userField, fields["user"])
	if err != nil {
		return ExecSpec{}, err
	}
	user := strings.TrimSpace(rawUser)
	if user != "" && (len(user) > maxExecUserLen || !execUserPattern.MatchString(user)) {
		return ExecSpec{}, &decodeError{
			source: source,
			line:   entryLine(fields["user"]),
			field:  userField,
			reason: fmt.Sprintf("invalid operating-system user %q", user),
		}
	}
	spec.User = user
	if spec.Monitor, err = monitorField(source, joinField(field, "monitor"), fields["monitor"]); err != nil {
		return ExecSpec{}, err
	}
	return spec, nil
}

// monitorField maps one monitor rhythm onto its declaration.
func monitorField(source, field string, e *sourceEntry) (MonitorSpec, error) {
	spec := MonitorSpec{}
	fields, declared, err := sectionFields(source, field, e, "interval", "stable_duration", "interactive_stable_duration", "fake_dead_duration")
	if err != nil || !declared {
		return spec, err
	}
	if spec.Interval, err = durationField(source, joinField(field, "interval"), fields["interval"]); err != nil {
		return MonitorSpec{}, err
	}
	if spec.StableDuration, err = durationField(source, joinField(field, "stable_duration"), fields["stable_duration"]); err != nil {
		return MonitorSpec{}, err
	}
	if spec.InteractiveStableDuration, err = durationField(source, joinField(field, "interactive_stable_duration"), fields["interactive_stable_duration"]); err != nil {
		return MonitorSpec{}, err
	}
	if spec.FakeDeadDuration, err = durationField(source, joinField(field, "fake_dead_duration"), fields["fake_dead_duration"]); err != nil {
		return MonitorSpec{}, err
	}
	return spec, nil
}

// optionalFloatField reads one optional number field into a pointer.
func optionalFloatField(source, field string, e *sourceEntry) (*float64, error) {
	if isAbsent(e) {
		return nil, nil
	}
	value, err := numberNode(source, field, e.value)
	if err != nil {
		return nil, err
	}
	return &value, nil
}

// optionalBoolField reads one optional boolean field into a pointer.
func optionalBoolField(source, field string, e *sourceEntry) (*bool, error) {
	if isAbsent(e) {
		return nil, nil
	}
	if e.value.kind != sourceScalar {
		return nil, &decodeError{source: source, line: nodeLine(e.value), field: field, reason: "expected a boolean"}
	}
	value, ok := e.value.scalar.(bool)
	if !ok {
		return nil, &decodeError{source: source, line: entryLine(e), field: field, reason: "expected a boolean"}
	}
	return &value, nil
}

// finalRoundField maps one watchdog budget mapping onto its declaration,
// rejecting simultaneous prompt and prompt_file declarations.
func finalRoundField(source, field string, e *sourceEntry) (FinalRoundSpec, error) {
	spec := FinalRoundSpec{}
	if isAbsent(e) {
		return spec, nil
	}
	if e.value.kind != sourceMap {
		return spec, &decodeError{source: source, line: entryLine(e), field: field, reason: "expected a mapping"}
	}
	fields, err := mapFields(source, field, e.value, "max_rounds", "budget_seconds", "timeout_seconds", "prompt", "prompt_file")
	if err != nil {
		return spec, err
	}
	if spec.MaxRounds, err = roundField(source, joinField(field, "max_rounds"), fields["max_rounds"]); err != nil {
		return spec, err
	}
	if spec.BudgetSeconds, err = secondsField(source, joinField(field, "budget_seconds"), fields["budget_seconds"]); err != nil {
		return spec, err
	}
	if spec.TimeoutSeconds, err = secondsField(source, joinField(field, "timeout_seconds"), fields["timeout_seconds"]); err != nil {
		return spec, err
	}
	if spec.Prompt, err = stringField(source, joinField(field, "prompt"), fields["prompt"]); err != nil {
		return spec, err
	}
	if spec.PromptFile, err = stringField(source, joinField(field, "prompt_file"), fields["prompt_file"]); err != nil {
		return spec, err
	}
	if spec.Prompt != "" && spec.PromptFile != "" {
		return spec, &decodeError{source: source, line: entryLine(fields["prompt_file"]), field: joinField(field, "prompt_file"), reason: "prompt and prompt_file are mutually exclusive"}
	}
	if err := validateBuiltinRef(source, entryLine(fields["prompt_file"]), joinField(field, "prompt_file"), spec.PromptFile); err != nil {
		return spec, err
	}
	return spec, nil
}

// countField reads one optional non-negative whole number.
func countField(source, field string, e *sourceEntry) (int, error) {
	if isAbsent(e) {
		return 0, nil
	}
	value, err := numberNode(source, field, e.value)
	if err != nil {
		return 0, err
	}
	if value < 0 {
		return 0, &decodeError{source: source, line: entryLine(e), field: field, reason: "expected a non-negative whole number"}
	}
	if value != math.Trunc(value) {
		return 0, &decodeError{source: source, line: entryLine(e), field: field, reason: "expected a whole number"}
	}
	return int(value), nil
}

// durationField reads one optional Go duration string.
func durationField(source, field string, e *sourceEntry) (time.Duration, error) {
	if isAbsent(e) {
		return 0, nil
	}
	text, err := stringNode(source, field, e.value)
	if err != nil {
		return 0, err
	}
	value, err := time.ParseDuration(text)
	if err != nil {
		return 0, &decodeError{source: source, line: entryLine(e), field: field, reason: fmt.Sprintf("expected a duration such as 30m: %v", err)}
	}
	return value, nil
}

// roundField reads one optional round count.
func roundField(source, field string, e *sourceEntry) (int, error) {
	if isAbsent(e) {
		return 0, nil
	}
	value, err := numberNode(source, field, e.value)
	if err != nil {
		return 0, err
	}
	if value < 0 {
		return 0, &decodeError{source: source, line: entryLine(e), field: field, reason: "expected a non-negative count of rounds"}
	}
	if value != math.Trunc(value) {
		return 0, &decodeError{source: source, line: entryLine(e), field: field, reason: "expected a whole count of rounds"}
	}
	return int(value), nil
}

// secondsField reads one optional count of seconds.
func secondsField(source, field string, e *sourceEntry) (float64, error) {
	if isAbsent(e) {
		return 0, nil
	}
	value, err := numberNode(source, field, e.value)
	if err != nil {
		return 0, err
	}
	if value < 0 {
		return 0, &decodeError{source: source, line: entryLine(e), field: field, reason: "expected a non-negative count of seconds"}
	}
	return value, nil
}

// toolRefsField maps one references sequence onto normalized ToolRef values.
func toolRefsField(source, field string, e *sourceEntry) ([]ToolRef, error) {
	items, err := seqField(source, field, e)
	if err != nil {
		return nil, err
	}
	if items == nil {
		return nil, nil
	}
	refs := make([]ToolRef, 0, len(items))
	for i, item := range items {
		ref, err := decodeToolRef(source, indexPath(field, i), item)
		if err != nil {
			return nil, err
		}
		refs = append(refs, *ref)
	}
	return refs, nil
}

// decodeToolRef maps a bare tool name, a delegation shorthand mapping, or an
// explicit tool/agent mapping onto one normalized ToolRef.
func decodeToolRef(source, path string, n *sourceNode) (*ToolRef, error) {
	if n == nil {
		return nil, &decodeError{source: source, field: path, reason: "expected a tool name or mapping"}
	}
	if n.kind == sourceScalar {
		name, err := stringNode(source, path, n)
		if err != nil {
			return nil, err
		}
		name = strings.TrimSpace(name)
		if name == "" {
			return nil, &decodeError{source: source, line: n.line, field: path, reason: "tool name is empty"}
		}
		return &ToolRef{Kind: "tool", ID: name, Name: name}, nil
	}
	if n.kind != sourceMap {
		return nil, &decodeError{source: source, line: n.line, field: path, reason: "expected a tool name or mapping"}
	}
	fields, err := mapFields(source, path, n, "kind", "id", "name", "agent", "as", "params", "description", "description_file", "event_params")
	if err != nil {
		return nil, err
	}
	kind, err := stringField(source, joinField(path, "kind"), fields["kind"])
	if err != nil {
		return nil, err
	}
	id, err := stringField(source, joinField(path, "id"), fields["id"])
	if err != nil {
		return nil, err
	}
	name, err := stringField(source, joinField(path, "name"), fields["name"])
	if err != nil {
		return nil, err
	}
	agent, err := stringField(source, joinField(path, "agent"), fields["agent"])
	if err != nil {
		return nil, err
	}
	as, err := stringField(source, joinField(path, "as"), fields["as"])
	if err != nil {
		return nil, err
	}
	params, err := stringMapField(source, joinField(path, "params"), fields["params"])
	if err != nil {
		return nil, err
	}
	description, err := stringField(source, joinField(path, "description"), fields["description"])
	if err != nil {
		return nil, err
	}
	descriptionFile, err := stringField(source, joinField(path, "description_file"), fields["description_file"])
	if err != nil {
		return nil, err
	}
	eventParams, err := stringSeqField(source, joinField(path, "event_params"), fields["event_params"])
	if err != nil {
		return nil, err
	}

	kind = strings.TrimSpace(kind)
	id = strings.TrimSpace(id)
	name = strings.TrimSpace(name)
	agent = strings.TrimSpace(agent)
	as = strings.TrimSpace(as)

	if description != "" && descriptionFile != "" {
		return nil, &decodeError{source: source, line: entryLine(fields["description_file"]), field: joinField(path, "description_file"), reason: "description and description_file are mutually exclusive"}
	}
	if err := validateBuiltinRef(source, entryLine(fields["description_file"]), joinField(path, "description_file"), descriptionFile); err != nil {
		return nil, err
	}

	alias, err := resolveToolAlias(source, path, n, id, name, as)
	if err != nil {
		return nil, err
	}

	if kind == "" {
		if agent != "" || as != "" || !isAbsent(fields["event_params"]) {
			kind = "agent"
		} else {
			kind = "tool"
		}
	}

	switch kind {
	case "tool":
		if agent != "" || !isAbsent(fields["agent"]) {
			return nil, &decodeError{source: source, line: entryLine(fields["agent"]), field: joinField(path, "agent"), reason: "agent is unsupported when kind is tool"}
		}
		if !isAbsent(fields["event_params"]) {
			return nil, &decodeError{source: source, line: entryLine(fields["event_params"]), field: joinField(path, "event_params"), reason: "event_params is unsupported when kind is tool"}
		}
		if as != "" || !isAbsent(fields["as"]) {
			return nil, &decodeError{source: source, line: entryLine(fields["as"]), field: joinField(path, "as"), reason: "as is unsupported when kind is tool"}
		}
		if alias == "" {
			return nil, &decodeError{source: source, line: n.line, field: joinField(path, "name"), reason: "required field missing"}
		}
		return &ToolRef{
			Kind:            "tool",
			ID:              alias,
			Name:            alias,
			Params:          params,
			Description:     description,
			DescriptionFile: descriptionFile,
		}, nil
	case "agent":
		if agent == "" {
			return nil, &decodeError{source: source, line: nodeLine(n), field: joinField(path, "agent"), reason: "required field missing"}
		}
		if alias == "" {
			alias = agent
		}
		if params == nil {
			params = map[string]string{"agent": agent}
		} else if existing, ok := params["agent"]; ok && strings.TrimSpace(existing) != agent {
			return nil, &decodeError{source: source, line: entryLine(fields["params"]), field: joinField(path, "params.agent"), reason: fmt.Sprintf("conflicts with agent %q", agent)}
		} else {
			params["agent"] = agent
		}
		return &ToolRef{
			Kind:            "agent",
			ID:              alias,
			Name:            alias,
			Agent:           agent,
			Params:          params,
			Description:     description,
			DescriptionFile: descriptionFile,
			EventParams:     eventParams,
		}, nil
	default:
		return nil, &decodeError{source: source, line: entryLine(fields["kind"]), field: joinField(path, "kind"), reason: fmt.Sprintf("unknown kind %q, want tool or agent", kind)}
	}
}

// resolveToolAlias reconciles id, name and as when more than one is supplied.
func resolveToolAlias(source, path string, n *sourceNode, id, name, as string) (string, error) {
	chosen := ""
	for _, candidate := range []struct {
		key string
		val string
	}{
		{key: "as", val: as},
		{key: "name", val: name},
		{key: "id", val: id},
	} {
		if candidate.val == "" {
			continue
		}
		if chosen == "" {
			chosen = candidate.val
			continue
		}
		if chosen != candidate.val {
			return "", &decodeError{source: source, line: nodeLine(n), field: joinField(path, candidate.key), reason: fmt.Sprintf("conflicts with %q", chosen)}
		}
	}
	return chosen, nil
}

// stringField reads one optional string field.
func stringField(source, field string, e *sourceEntry) (string, error) {
	if isAbsent(e) {
		return "", nil
	}
	return stringNode(source, field, e.value)
}

// requiredStringField reads one mandatory string field.
func requiredStringField(source, path string, n *sourceNode, key string, e *sourceEntry) (string, error) {
	field := joinField(path, key)
	if isAbsent(e) {
		return "", &decodeError{source: source, line: nodeLine(n), field: field, reason: "required field missing"}
	}
	s, err := stringNode(source, field, e.value)
	if err != nil {
		return "", err
	}
	if s == "" {
		return "", &decodeError{source: source, line: entryLine(e), field: field, reason: "required field missing"}
	}
	return s, nil
}

// stringNode reads one string scalar node.
func stringNode(source, field string, n *sourceNode) (string, error) {
	if n == nil || n.kind != sourceScalar {
		return "", &decodeError{source: source, line: nodeLine(n), field: field, reason: "expected a string"}
	}
	s, ok := n.scalar.(string)
	if !ok {
		return "", &decodeError{source: source, line: nodeLine(n), field: field, reason: "expected a string"}
	}
	return s, nil
}

// seqField reads one optional sequence field.
func seqField(source, field string, e *sourceEntry) ([]*sourceNode, error) {
	if isAbsent(e) {
		return nil, nil
	}
	if e.value.kind != sourceSeq {
		return nil, &decodeError{source: source, line: entryLine(e), field: field, reason: "expected a sequence"}
	}
	return e.value.seq, nil
}

// stringSeqField reads one optional sequence of strings.
func stringSeqField(source, field string, e *sourceEntry) ([]string, error) {
	items, err := seqField(source, field, e)
	if err != nil {
		return nil, err
	}
	if items == nil {
		return nil, nil
	}
	out := make([]string, 0, len(items))
	for i, item := range items {
		s, err := stringNode(source, indexPath(field, i), item)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// stringMapField reads one optional free-form map of strings.
func stringMapField(source, field string, e *sourceEntry) (map[string]string, error) {
	if isAbsent(e) {
		return nil, nil
	}
	if e.value.kind != sourceMap {
		return nil, &decodeError{source: source, line: entryLine(e), field: field, reason: "expected a mapping"}
	}
	entries, err := mapEntryFields(source, field, e.value)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(entries))
	for key, ent := range entries {
		s, err := stringNode(source, joinField(field, key), ent.value)
		if err != nil {
			return nil, err
		}
		out[key] = s
	}
	return out, nil
}

// numberNode reads one numeric scalar node.
func numberNode(source, field string, n *sourceNode) (float64, error) {
	if n != nil && n.kind == sourceScalar {
		switch v := n.scalar.(type) {
		case int64:
			return float64(v), nil
		case float64:
			return v, nil
		}
	}
	return 0, &decodeError{source: source, line: nodeLine(n), field: field, reason: "expected a number"}
}

// rawDocument copies the decoded document into an independent plain-value map.
func rawDocument(n *sourceNode) map[string]any {
	if n == nil {
		return nil
	}
	m, _ := rawValue(n).(map[string]any)
	return m
}

// rawValue copies one decoded node into an independent plain value.
func rawValue(n *sourceNode) any {
	if n == nil {
		return nil
	}
	switch n.kind {
	case sourceScalar:
		return n.scalar
	case sourceSeq:
		out := make([]any, 0, len(n.seq))
		for _, item := range n.seq {
			out = append(out, rawValue(item))
		}
		return out
	default:
		out := make(map[string]any, len(n.entries))
		for _, e := range n.entries {
			out[e.key] = rawValue(e.value)
		}
		return out
	}
}

// isAbsent reports whether an entry holds no value: no entry, an empty node or
// an explicit null.
func isAbsent(e *sourceEntry) bool {
	return e == nil || e.value == nil || (e.value.kind == sourceScalar && e.value.scalar == nil)
}

// entryLine returns the line the entry key sits on.
func entryLine(e *sourceEntry) int {
	if e == nil {
		return 0
	}
	return e.line
}

// nodeLine returns the line a node starts on, or zero for an absent node.
func nodeLine(n *sourceNode) int {
	if n == nil {
		return 0
	}
	return n.line
}

// joinField renders one field path segment onto its parent path.
func joinField(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// indexPath renders one sequence index onto its parent path.
func indexPath(path string, i int) string {
	return fmt.Sprintf("%s[%d]", path, i)
}
