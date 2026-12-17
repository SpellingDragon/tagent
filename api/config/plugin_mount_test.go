package config

import (
	"errors"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestPluginMountUnmarshalYAMLDecodesBothSpellings pins the bare and parameterized mount forms.
func TestPluginMountUnmarshalYAMLDecodesBothSpellings(t *testing.T) {
	var bare PluginMount
	if err := yaml.Unmarshal([]byte("-delivery"), &bare); err != nil {
		t.Fatalf("unmarshal bare mount: %v", err)
	}
	if bare.Name != "delivery" || !bare.Disabled {
		t.Fatalf("bare mount = %+v, want disabled delivery mount", bare)
	}
	var mapped PluginMount
	if err := yaml.Unmarshal([]byte("name: telemetry\ndisabled: false\nwith:\n  otel_enabled: true\n"), &mapped); err != nil {
		t.Fatalf("unmarshal mapping mount: %v", err)
	}
	if mapped.Name != "telemetry" || mapped.Disabled || mapped.With["otel_enabled"] != true {
		t.Fatalf("mapping mount = %+v, want telemetry with parameters", mapped)
	}
	var direct PluginMount
	if err := direct.UnmarshalYAML(&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "governance"}); err != nil {
		t.Fatalf("direct UnmarshalYAML: %v", err)
	}
	if direct.Name != "governance" || direct.Disabled {
		t.Fatalf("direct mount = %+v, want governance mount", direct)
	}
	var bad PluginMount
	if err := yaml.Unmarshal([]byte("name: telemetry\nunknown: 1\n"), &bad); !errors.Is(err, ErrUnknownConfigKey) {
		t.Fatalf("unknown mapping key error = %v, want ErrUnknownConfigKey", err)
	}
}
