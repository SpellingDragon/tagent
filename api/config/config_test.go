// The three domain sections the agent declaration spells out decode from one
// document and leave no trace when absent.
package config

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

// loadSections decodes one declaration source through the package pipeline.
func loadSections(t *testing.T, name, content string) *Declaration {
	t.Helper()
	declaration, err := decodeConfigFile(context.Background(), writeConfigSource(t, name, content))
	if err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
	return declaration
}

// TestRegisteredSectionsLoadOneDocument pins the end-to-end section surface.
func TestRegisteredSectionsLoadOneDocument(t *testing.T) {
	declaration := loadSections(t, "sections.yaml", sectionsCanonical)
	agent := declaration.Agents[0]

	memory := agent.Memory
	if memory.Type != "localfile" || memory.Path != "/var/lib/tagent/memory" {
		t.Fatalf("memory tier = (%q, %q), want the declared tier", memory.Type, memory.Path)
	}
	if memory.Engine.Backend != "semantic" {
		t.Fatalf("memory engine = %+v, want the declared semantic engine", memory.Engine)
	}
	if memory.Engine.Embedding.Provider != "openai" || memory.Engine.Embedding.Model != "text-embedding-3-small" {
		t.Fatalf("memory embedding = %+v, want the declared connection", memory.Engine.Embedding)
	}

	files := agent.File
	if files.BaseDir != "/srv/workspace" {
		t.Fatalf("file section = %+v, want the declared base directory", files)
	}

	if agent.Exec.User != "tagent-worker" {
		t.Fatalf("exec user = %q, want %q", agent.Exec.User, "tagent-worker")
	}
	monitor := agent.Exec.Monitor
	if monitor.Interval != 2*time.Second || monitor.StableDuration != 3*time.Second {
		t.Fatalf("exec monitor = %+v, want the declared rhythm", monitor)
	}
}

// TestRegisteredSectionsLeaveNoTraceWhenAbsent pins the zero declaration.
func TestRegisteredSectionsLeaveNoTraceWhenAbsent(t *testing.T) {
	bare := loadSections(t, "bare.yaml", "entry: main\nagents:\n  - id: main\n    model: m1\n")
	empty := loadSections(t, "empty.yaml", `entry: main
agents:
  - id: main
    model: m1
    memory: {}
    file: {}
    exec: {}
`)
	if !reflect.DeepEqual(*empty, *bare) {
		t.Fatalf("empty section mappings diverged from bare declaration: %+v vs %+v", *empty, *bare)
	}
}

// TestRegisteredSectionsRefuseAnUnknownSectionKey pins the strict boundary.
// - a key no agent section names is refused by full field path
func TestRegisteredSectionsRefuseAnUnknownSectionKey(t *testing.T) {
	_, err := decodeConfigFile(context.Background(), writeConfigSource(t, "unknown.yaml", "entry: main\nagents:\n  - id: main\n    memori: {}\n"))
	if err == nil {
		t.Fatalf("decode over an unregistered section = nil error, want a refusal")
	}
	for _, want := range []string{"agents[0].memori", "unknown field"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal %q does not name %q", err, want)
		}
	}

	_, err = decodeConfigFile(context.Background(), writeConfigSource(t, "meditation.yaml", "entry: main\nagents:\n  - id: main\n    meditation: {}\n"))
	if !errors.Is(err, ErrUnknownConfigKey) {
		t.Fatalf("decode over retired meditation section = %v, want ErrUnknownConfigKey", err)
	}
}

// sectionsCanonical is one declaration naming all three agent sections.
const sectionsCanonical = `entry: main
agents:
  - id: main
    model: m1
    memory:
      type: localfile
      path: /var/lib/tagent/memory
      read_namespaces:
        - team
      engine:
        backend: semantic
        embedding:
          provider: openai
          model: text-embedding-3-small
          api_key_env: OPENAI_API_KEY
    file:
      base_dir: /srv/workspace
    exec:
      user: tagent-worker
      monitor:
        interval: 2s
        stable_duration: 3s
`

// TestRequestBudgetFieldsDecodeAndValidate pins the two optional budget fields end to end.
func TestRequestBudgetFieldsDecodeAndValidate(t *testing.T) {
	declaration := loadSections(t, "request-budget.yaml", "entry: main\n"+
		"agents:\n"+
		"  - id: main\n"+
		"    model: m1\n"+
		"    context_window: 128000\n"+
		"    max_tokens: 4096\n")
	agent := declaration.Agents[0]
	if agent.ContextWindow != 128000 {
		t.Fatalf("session context window = %d, want 128000", agent.ContextWindow)
	}
	if agent.MaxTokens != 4096 {
		t.Fatalf("output limit = %d, want 4096", agent.MaxTokens)
	}

	bare := loadSections(t, "bare-budget.yaml", "entry: main\nagents:\n  - id: main\n    model: m1\n")
	if reflect.DeepEqual(*declaration, *bare) {
		t.Fatal("a declaration naming context capacity matched one that names none")
	}

	for _, body := range []string{
		"entry: main\nagents:\n  - id: main\n    model: m1\n    context_window: -1\n",
		"entry: main\nagents:\n  - id: main\n    model: m1\n    max_tokens: -1\n",
	} {
		_, err := decodeConfigFile(context.Background(), writeConfigSource(t, "negative-budget.yaml", body))
		if err == nil {
			t.Fatalf("decode %q = nil error, want the negative budget refused", body)
		}
		if !strings.Contains(err.Error(), "expected a non-negative whole number") {
			t.Fatalf("negative budget refusal = %q, want the non-negative whole-number reason", err)
		}
	}
}
