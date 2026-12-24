package config_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/resources/prompts"
)

// TestAtomicConfigShorthandBuiltinTemplatesAndPluginMerge checks atomic declarations, builtin templates, fingerprints, and plugin merges.
func TestAtomicConfigShorthandBuiltinTemplatesAndPluginMerge(t *testing.T) {
	names := prompts.Names()
	if !slices.Contains(names, "meditation.md") || !slices.Contains(names, "final_round.md") {
		t.Fatalf("prompts.Names() = %v, want meditation.md and final_round.md", names)
	}
	meditationBody, ok := prompts.Lookup("builtin:meditation")
	if !ok || strings.TrimSpace(meditationBody) == "" {
		t.Fatalf("prompts.Lookup(builtin:meditation) = (%d bytes, %v), want embedded body", len(meditationBody), ok)
	}
	if got := prompts.MustLookup("meditation.md"); got != meditationBody {
		t.Fatalf("prompts.MustLookup(meditation.md) diverged from builtin:meditation")
	}

	minimal, err := config.ParseDeclaration("minimal.yaml", []byte("entry: main\nagents:\n  main: {}\n"))
	if err != nil {
		t.Fatalf("ParseDeclaration(minimal) = %v, want nil error", err)
	}
	if minimal.Entry != "main" || len(minimal.Agents) != 1 || minimal.Agents[0].ID != "main" {
		t.Fatalf("minimal declaration = %+v, want entry main with single agent main", minimal)
	}

	cfgPath := filepath.Join(t.TempDir(), "tagent.yaml")
	fullDoc := `entry: main
provider: local
model: model-atomic
prompt_dir: resources/prompts
request_timeout_seconds: 120
providers:
  local:
    provider: openai
    api_endpoint: http://127.0.0.1:8080/v1
    api_key_env: TAGENT_API_KEY
mcp_servers:
  shared:
    transport: streamable-http
    url: http://127.0.0.1:9090/mcp
app:
  channel: demo
plugins:
  - telemetry
  - governance
  - rl
agents:
  main:
    system_prompt:
      files:
        - builtin:meditation
    skill_dirs:
      - skills
    max_calls_per_response: 3
    context_window: 4096
    final_round:
      max_rounds: 5
      prompt_file: builtin:final_round
    tools:
      - read_file
      - agent: worker
        as: ask_worker
        description_file: builtin:action_tool_desc
        event_params:
          - source_event
  zeta:
    system_prompt: inline instruction
  worker:
    provider: local
    model: model-worker
    plugins:
      - -rl
      - name: governance
        with:
          strict: true
`
	if err := os.WriteFile(cfgPath, []byte(fullDoc), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	loaded, err := config.LoadDeclaration(cfgPath)
	if err != nil {
		t.Fatalf("LoadDeclaration = %v, want nil error", err)
	}
	if got := []string{loaded.Agents[0].ID, loaded.Agents[1].ID, loaded.Agents[2].ID}; !slices.Equal(got, []string{"main", "zeta", "worker"}) {
		t.Fatalf("map-ordered agent ids = %v, want [main zeta worker]", got)
	}
	if loaded.Agents[1].SystemPrompt.Text != "inline instruction" {
		t.Fatalf("scalar system_prompt = %+v, want inline instruction", loaded.Agents[1].SystemPrompt)
	}
	if loaded.Agents[0].Tools[0].Kind != "tool" || loaded.Agents[0].Tools[0].Name != "read_file" {
		t.Fatalf("bare tool = %+v, want tool read_file", loaded.Agents[0].Tools[0])
	}
	if got := loaded.Agents[0].Tools[1]; got.Kind != "agent" || got.Agent != "worker" || got.Name != "ask_worker" || got.Params["agent"] != "worker" {
		t.Fatalf("delegation tool = %+v, want normalized agent delegation", got)
	}
	if loaded.Agents[0].FinalRound.PromptFile != "builtin:final_round" {
		t.Fatalf("final_round.prompt_file = %q, want builtin:final_round", loaded.Agents[0].FinalRound.PromptFile)
	}

	seqDoc, err := config.ParseDeclaration("seq.yaml", []byte("entry: main\nagents:\n  - id: main\n    tools:\n      - read_file\n"))
	if err != nil {
		t.Fatalf("ParseDeclaration(sequence agents) = %v, want nil error", err)
	}
	if len(seqDoc.Agents) != 1 || seqDoc.Agents[0].ID != "main" {
		t.Fatalf("sequence agents = %+v, want single agent main", seqDoc.Agents)
	}

	shorthandDoc := `entry: main
agents:
  main:
    system_prompt: hello
    tools:
      - read_file
      - agent: worker
  worker: {}
`
	explicitDoc := `entry: main
agents:
  main:
    system_prompt:
      text: hello
    tools:
      - kind: tool
        id: read_file
      - kind: agent
        agent: worker
        id: worker
  worker: {}
`
	dShort, err := config.ParseDeclaration("short.yaml", []byte(shorthandDoc))
	if err != nil {
		t.Fatalf("ParseDeclaration(short) = %v", err)
	}
	dExplicit, err := config.ParseDeclaration("explicit.yaml", []byte(explicitDoc))
	if err != nil {
		t.Fatalf("ParseDeclaration(explicit) = %v", err)
	}
	fpShort, err := config.Fingerprint(*dShort)
	if err != nil {
		t.Fatalf("Fingerprint(short) = %v", err)
	}
	fpExplicit, err := config.Fingerprint(*dExplicit)
	if err != nil {
		t.Fatalf("Fingerprint(explicit) = %v", err)
	}
	if fpShort != fpExplicit {
		t.Fatalf("shorthand fingerprint %q != explicit fingerprint %q", fpShort, fpExplicit)
	}

	for _, tc := range []struct {
		name   string
		mutate func(*config.Declaration)
	}{
		{name: "max_calls_per_response", mutate: func(d *config.Declaration) { d.Agents[0].MaxCallsPerResponse = 4 }},
		{name: "skill_dirs", mutate: func(d *config.Declaration) { d.Agents[0].SkillDirs = []string{"skills"} }},
		{name: "system_prompt", mutate: func(d *config.Declaration) { d.Agents[0].SystemPrompt.Text = "changed" }},
		{name: "provider", mutate: func(d *config.Declaration) { d.Provider = "alt" }},
		{name: "prompt_dir", mutate: func(d *config.Declaration) { d.PromptDir = "prompts" }},
		{name: "request_timeout_seconds", mutate: func(d *config.Declaration) { d.RequestTimeoutSeconds = 30 }},
		{name: "app", mutate: func(d *config.Declaration) { d.App = map[string]any{"k": "v"} }},
		{name: "agent_provider", mutate: func(d *config.Declaration) { d.Agents[0].Provider = "alt" }},
		{name: "final_round_prompt_file", mutate: func(d *config.Declaration) { d.Agents[0].FinalRound.PromptFile = "builtin:final_round" }},
		{name: "tool_description", mutate: func(d *config.Declaration) { d.Agents[0].Tools[1].Description = "helper" }},
		{name: "tool_event_params", mutate: func(d *config.Declaration) { d.Agents[0].Tools[1].EventParams = []string{"ev"} }},
	} {
		copyDecl := dShort.Clone()
		tc.mutate(copyDecl)
		fpChanged, err := config.Fingerprint(*copyDecl)
		if err != nil {
			t.Fatalf("Fingerprint(%s) = %v", tc.name, err)
		}
		if fpChanged == fpShort {
			t.Fatalf("Fingerprint did not move for %s", tc.name)
		}
	}

	cloned := loaded.Clone()
	cloned.Agents[0].SkillDirs[0] = "changed"
	cloned.Agents[0].SystemPrompt.Files[0] = "changed"
	cloned.Agents[0].Tools[1].EventParams[0] = "changed"
	cloned.App["channel"] = "changed"
	if loaded.Agents[0].SkillDirs[0] != "skills" || loaded.Agents[0].SystemPrompt.Files[0] != "builtin:meditation" || loaded.Agents[0].Tools[1].EventParams[0] != "source_event" || loaded.App["channel"] != "demo" {
		t.Fatalf("Clone leaked mutation back into loaded declaration")
	}

	merged, err := config.MergePluginMounts(
		[]config.PluginMount{{Name: "telemetry"}, {Name: "governance", With: map[string]any{"mode": "base"}}, {Name: "rl"}},
		[]config.PluginMount{{Name: "rl", Disabled: true}, {Name: "governance", With: map[string]any{"mode": "strict"}}, {Name: "audit"}, {Name: "ghost", Disabled: true}},
		4096,
	)
	if err != nil {
		t.Fatalf("MergePluginMounts = %v", err)
	}
	gotNames := make([]string, len(merged))
	for i, m := range merged {
		gotNames[i] = m.Name
	}
	if !slices.Equal(gotNames, []string{"telemetry", "governance", "audit", "compress"}) {
		t.Fatalf("merged plugins = %v, want [telemetry governance audit compress]", gotNames)
	}
	if merged[1].With["mode"] != "strict" {
		t.Fatalf("merged governance.with = %v, want mode=strict override", merged[1].With)
	}

	suppressed, err := config.MergePluginMounts(
		[]config.PluginMount{{Name: "telemetry"}},
		[]config.PluginMount{{Name: "compress", Disabled: true}},
		4096,
	)
	if err != nil {
		t.Fatalf("MergePluginMounts(suppress compress) = %v", err)
	}
	if len(suppressed) != 1 || suppressed[0].Name != "telemetry" {
		t.Fatalf("suppressed compress result = %+v, want only telemetry", suppressed)
	}

	noWindow, err := config.MergePluginMounts([]config.PluginMount{{Name: "telemetry"}}, nil, 0)
	if err != nil {
		t.Fatalf("MergePluginMounts(window=0) = %v", err)
	}
	if len(noWindow) != 1 || noWindow[0].Name != "telemetry" {
		t.Fatalf("no-window result = %+v, want only telemetry without compress", noWindow)
	}
}

// TestAtomicConfigRefusesRemovedGhostKeysAndMutuallyExclusivePrompts checks unknown keys, mutual exclusions, and bad builtins.
func TestAtomicConfigRefusesRemovedGhostKeysAndMutuallyExclusivePrompts(t *testing.T) {
	ghostCases := []struct {
		name string
		body string
	}{
		{name: "refs", body: "entry: main\nrefs: []\n"},
		{name: "parent_id", body: "entry: main\nagents:\n  main:\n    parent_id: root\n"},
		{name: "task_policy", body: "entry: main\nagents:\n  main:\n    task_policy: default\n"},
		{name: "endpoint", body: "entry: main\nagents:\n  main:\n    tools:\n      - name: read_file\n        endpoint: http://example\n"},
		{name: "max_tool_iterations", body: "entry: main\nagents:\n  main:\n    max_tool_iterations: 4\n"},
		{name: "read_root", body: "entry: main\nagents:\n  main:\n    read_root: /tmp\n"},
		{name: "file_read_roots", body: "entry: main\nagents:\n  main:\n    file:\n      read_roots: [/tmp]\n"},
		{name: "map_agent_id", body: "entry: main\nagents:\n  main:\n    id: main\n"},
		{name: "compress_threshold", body: "entry: main\nagents:\n  main:\n    compress_threshold: 0.8\n"},
		{name: "keep_recent_tasks", body: "entry: main\nagents:\n  main:\n    keep_recent_tasks: 2\n"},
		{name: "compress_threshold_with_window", body: "entry: main\nagents:\n  main:\n    context_window: 4096\n    compress_threshold: 0.8\n"},
		{name: "keep_recent_tasks_with_window", body: "entry: main\nagents:\n  main:\n    context_window: 4096\n    keep_recent_tasks: 2\n"},
	}
	for _, tc := range ghostCases {
		_, err := config.ParseDeclaration("ghost.yaml", []byte(tc.body))
		if !errors.Is(err, config.ErrUnknownConfigKey) {
			t.Fatalf("ParseDeclaration(%s) error = %v, want ErrUnknownConfigKey", tc.name, err)
		}
	}

	invalidCases := []struct {
		name    string
		body    string
		wantSub string
	}{
		{
			name:    "system_prompt_files_and_text",
			body:    "entry: main\nagents:\n  main:\n    system_prompt:\n      files: [AGENTS.md]\n      text: inline\n",
			wantSub: "files",
		},
		{
			name:    "final_round_prompt_and_prompt_file",
			body:    "entry: main\nagents:\n  main:\n    final_round:\n      prompt: bye\n      prompt_file: builtin:final_round\n",
			wantSub: "prompt_file",
		},
		{
			name:    "tool_description_and_description_file",
			body:    "entry: main\nagents:\n  main:\n    tools:\n      - agent: worker\n        description: inline\n        description_file: builtin:action_tool_desc\n  worker: {}\n",
			wantSub: "description_file",
		},
		{
			name:    "tool_kind_with_agent",
			body:    "entry: main\nagents:\n  main:\n    tools:\n      - kind: tool\n        id: read_file\n        agent: worker\n",
			wantSub: "agent",
		},
		{
			name:    "tool_kind_with_event_params",
			body:    "entry: main\nagents:\n  main:\n    tools:\n      - kind: tool\n        id: read_file\n        event_params: [ev]\n",
			wantSub: "event_params",
		},
		{
			name:    "agent_kind_missing_agent",
			body:    "entry: main\nagents:\n  main:\n    tools:\n      - kind: agent\n        id: ask\n",
			wantSub: "agent",
		},
		{
			name:    "duplicate_seq_agent_id",
			body:    "entry: main\nagents:\n  - id: main\n  - id: main\n",
			wantSub: "main",
		},
		{
			name:    "unknown_builtin_system_prompt",
			body:    "entry: main\nagents:\n  main:\n    system_prompt:\n      files: [builtin:no_such_template]\n",
			wantSub: "no_such_template",
		},
		{
			name:    "unknown_builtin_final_round",
			body:    "entry: main\nagents:\n  main:\n    final_round:\n      prompt_file: builtin:no_such_template\n",
			wantSub: "no_such_template",
		},
		{
			name:    "unknown_builtin_tool_description",
			body:    "entry: main\nagents:\n  main:\n    tools:\n      - agent: worker\n        description_file: builtin:no_such_template\n  worker: {}\n",
			wantSub: "no_such_template",
		},
	}
	for _, tc := range invalidCases {
		_, err := config.ParseDeclaration("bad.yaml", []byte(tc.body))
		if err == nil {
			t.Fatalf("ParseDeclaration(%s) unexpectedly succeeded", tc.name)
		}
		if !strings.Contains(err.Error(), tc.wantSub) {
			t.Fatalf("ParseDeclaration(%s) error = %q, want substring %q", tc.name, err.Error(), tc.wantSub)
		}
	}

	if _, err := config.MergePluginMounts([]config.PluginMount{{Name: "telemetry"}, {Name: "telemetry", Disabled: true}}, nil, 0); !errors.Is(err, config.ErrInvalidPluginMount) {
		t.Fatalf("duplicate top-level plugin error = %v, want ErrInvalidPluginMount", err)
	}
	if _, err := config.MergePluginMounts(nil, []config.PluginMount{{Name: " "}}, 0); !errors.Is(err, config.ErrInvalidPluginMount) {
		t.Fatalf("empty plugin name error = %v, want ErrInvalidPluginMount", err)
	}
}

// TestLoadDeclarationExecUserAndRetiredReadRoots checks exec.user decoding, validation, fingerprinting, and strict rejection of retired file.read_roots.
func TestLoadDeclarationExecUserAndRetiredReadRoots(t *testing.T) {
	dir := t.TempDir()

	validYAML := `entry: main
agents:
  - id: main
    model: m1
    file:
      base_dir: /srv/workspace
    exec:
      user: "  agent_worker-1.0  "
  - id: numeric
    model: m1
    exec:
      user: "1000"
  - id: host
    model: m1
    exec:
      user: "   "
`
	validPath := filepath.Join(dir, "valid.yaml")
	if err := os.WriteFile(validPath, []byte(validYAML), 0o600); err != nil {
		t.Fatalf("write valid yaml: %v", err)
	}
	decl, err := config.LoadDeclaration(validPath)
	if err != nil {
		t.Fatalf("LoadDeclaration(valid exec.user) = %v, want nil error", err)
	}
	if decl.Agents[0].Exec.User != "agent_worker-1.0" {
		t.Fatalf("agents[0].exec.user = %q, want %q", decl.Agents[0].Exec.User, "agent_worker-1.0")
	}
	if decl.Agents[1].Exec.User != "1000" {
		t.Fatalf("agents[1].exec.user = %q, want %q", decl.Agents[1].Exec.User, "1000")
	}
	if decl.Agents[2].Exec.User != "" {
		t.Fatalf("agents[2].exec.user = %q, want empty host account", decl.Agents[2].Exec.User)
	}

	other := decl.Clone()
	other.Agents[0].Exec.User = "other_worker"
	fp1, err := config.Fingerprint(*decl)
	if err != nil {
		t.Fatalf("Fingerprint(decl) = %v", err)
	}
	fp2, err := config.Fingerprint(*other)
	if err != nil {
		t.Fatalf("Fingerprint(other) = %v", err)
	}
	if fp1 == fp2 {
		t.Fatalf("distinct exec.user values yielded identical fingerprint %q", fp1)
	}

	for _, tc := range []struct {
		name string
		raw  string
	}{
		{name: "option_injection", raw: `"-u root"`},
		{name: "leading_hyphen", raw: `"-root"`},
		{name: "path_separator", raw: `"a/b"`},
		{name: "colon_uid_pair", raw: `"root:0"`},
		{name: "internal_whitespace", raw: `"agent worker"`},
		{name: "over_length_limit", raw: `"` + strings.Repeat("a", 65) + `"`},
	} {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			path := filepath.Join(dir, tc.name+".yaml")
			body := "entry: main\nagents:\n  - id: main\n    exec:\n      user: " + tc.raw + "\n"
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatalf("write invalid exec.user yaml: %v", err)
			}
			_, err := config.LoadDeclaration(path)
			if err == nil {
				t.Fatalf("LoadDeclaration(%s) unexpectedly succeeded", tc.name)
			}
			if errors.Is(err, config.ErrUnknownConfigKey) {
				t.Fatalf("LoadDeclaration(%s) error = %v, want value validation error rather than ErrUnknownConfigKey", tc.name, err)
			}
			if !strings.Contains(err.Error(), "agents[0].exec.user") {
				t.Fatalf("LoadDeclaration(%s) error = %q, want field path agents[0].exec.user", tc.name, err.Error())
			}
		})
	}

	for _, tc := range []struct {
		name string
		file string
		body string
	}{
		{
			name: "yaml_read_roots",
			file: "read_roots.yaml",
			body: "entry: main\nagents:\n  - id: main\n    file:\n      base_dir: /srv/workspace\n      read_roots:\n        - /srv/readonly\n",
		},
		{
			name: "json_read_roots",
			file: "read_roots.json",
			body: `{"entry":"main","agents":[{"id":"main","file":{"base_dir":"/srv/workspace","read_roots":["/srv/readonly"]}}]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(dir, tc.file)
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatalf("write %s: %v", tc.file, err)
			}
			_, err := config.LoadDeclaration(path)
			if !errors.Is(err, config.ErrUnknownConfigKey) {
				t.Fatalf("LoadDeclaration(%s) error = %v, want ErrUnknownConfigKey", tc.name, err)
			}
			if !strings.Contains(err.Error(), "file.read_roots") {
				t.Fatalf("LoadDeclaration(%s) error = %q, want field name file.read_roots", tc.name, err.Error())
			}
		})
	}
}
