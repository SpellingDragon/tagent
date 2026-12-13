// 契约: docs/wiki/agent/agent-architecture.md#context-management
package config

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// hostAgentEnvelope mirrors a caller-owned strict YAML agent document.
type hostAgentEnvelope struct {
	ID            string `yaml:"id"`
	Model         string `yaml:"model"`
	ContextWindow int    `yaml:"context_window"`
}

// TestAgentSpecOmitsEnvironmentBlockSwitch checks that AgentSpec omits the EnvironmentBlock switch while DecodeStrict accepts clean declarations.
func TestAgentSpecOmitsEnvironmentBlockSwitch(t *testing.T) {
	var env hostAgentEnvelope
	if err := DecodeStrict("clean.yaml", []byte("id: main\nmodel: local\ncontext_window: 8192\n"), &env); err != nil {
		t.Fatalf("DecodeStrict clean agent envelope: %v", err)
	}
	specType := reflect.TypeOf(AgentSpec{})
	if _, exists := specType.FieldByName("EnvironmentBlock"); exists {
		t.Fatalf("config.AgentSpec still exposes EnvironmentBlock field; tail dynamic context must be uniform without an opt-in switch")
	}
}

// TestStrictDecodeRejectsRemovedEnvironmentBlockField checks that DecodeStrict and declaration decoding refuse the retired environment_block key.
func TestStrictDecodeRejectsRemovedEnvironmentBlockField(t *testing.T) {
	var env hostAgentEnvelope
	errStrict := DecodeStrict("retired.yaml", []byte("id: main\nmodel: local\nenvironment_block: true\n"), &env)
	if !errors.Is(errStrict, ErrUnknownConfigKey) {
		t.Fatalf("DecodeStrict on environment_block = %v, want ErrUnknownConfigKey", errStrict)
	}

	doc := "entry: main\nagents:\n  - id: main\n    model: local\n    environment_block: true\n"
	_, errDecl := decodeConfigFile(context.Background(), writeConfigSource(t, "retired-decl.yaml", doc))
	if errDecl == nil || !strings.Contains(errDecl.Error(), "environment_block") {
		t.Fatalf("decodeConfigFile on retired environment_block = %v, want unknown field error naming environment_block", errDecl)
	}
}
