package config

import (
	"errors"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// ErrInvalidPluginMount reports one plugin mount entry outside the two declared
// spellings: a bare plugin name (with an optional leading "-" that disables the
// plugin) or a mapping naming the plugin beside its disabled switch and its
// with parameters.
var ErrInvalidPluginMount = errors.New("config: invalid plugin mount")

// PluginMount declares one plugin a static composition mounts: the module name
// the registry resolves, whether the mount is disabled, and the parameters the
// module decodes for itself.
type PluginMount struct {
	// Name is the registered module name this mount addresses.
	Name string `yaml:"name"`
	// Disabled marks a mount stated as "-name" or with disabled: true.
	Disabled bool `yaml:"disabled"`
	// With holds the module parameters; the module decodes and validates them.
	With map[string]any `yaml:"with"`
}

// mountFromBare parses the bare string spelling: "name" mounts the plugin and
// "-name" disables it.
func mountFromBare(text string) (PluginMount, error) {
	name := text
	disabled := false
	if strings.HasPrefix(text, "-") {
		name = strings.TrimPrefix(text, "-")
		disabled = true
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return PluginMount{}, fmt.Errorf("%w: the plugin name is empty", ErrInvalidPluginMount)
	}
	return PluginMount{Name: name, Disabled: disabled}, nil
}

// UnmarshalYAML decodes one plugin mount entry from its bare string form or its
// parameterized mapping form, refusing every other node kind and every mapping
// key outside name, disabled and with.
func (m *PluginMount) UnmarshalYAML(node *yaml.Node) error {
	if node == nil {
		return fmt.Errorf("%w: the entry is empty", ErrInvalidPluginMount)
	}
	switch node.Kind {
	case yaml.ScalarNode:
		if node.Tag != "!!str" {
			return fmt.Errorf("%w: the entry must be a string or a mapping", ErrInvalidPluginMount)
		}
		mount, err := mountFromBare(node.Value)
		if err != nil {
			return err
		}
		*m = mount
		return nil
	case yaml.MappingNode:
		mount := PluginMount{}
		seen := map[string]bool{}
		for i := 0; i+1 < len(node.Content); i += 2 {
			keyNode, valueNode := node.Content[i], node.Content[i+1]
			if keyNode.Kind != yaml.ScalarNode || keyNode.Tag != "!!str" {
				return fmt.Errorf("%w: mapping keys must be strings", ErrInvalidPluginMount)
			}
			key := keyNode.Value
			if seen[key] {
				return fmt.Errorf("%w: duplicate field %q", ErrInvalidPluginMount, key)
			}
			seen[key] = true
			switch key {
			case "name":
				if valueNode.Kind != yaml.ScalarNode || valueNode.Tag != "!!str" {
					return fmt.Errorf("%w: field name must be a string", ErrInvalidPluginMount)
				}
				mount.Name = strings.TrimSpace(valueNode.Value)
			case "disabled":
				if valueNode.Kind != yaml.ScalarNode || valueNode.Tag != "!!bool" {
					return fmt.Errorf("%w: field disabled must be a boolean", ErrInvalidPluginMount)
				}
				var disabled bool
				if err := valueNode.Decode(&disabled); err != nil {
					return fmt.Errorf("%w: field disabled must be a boolean", ErrInvalidPluginMount)
				}
				mount.Disabled = disabled
			case "with":
				if valueNode.Kind == yaml.ScalarNode && valueNode.Tag == "!!null" {
					continue
				}
				if valueNode.Kind != yaml.MappingNode {
					return fmt.Errorf("%w: field with must be a mapping", ErrInvalidPluginMount)
				}
				with := map[string]any{}
				if err := valueNode.Decode(&with); err != nil {
					return fmt.Errorf("%w: field with: %v", ErrInvalidPluginMount, err)
				}
				mount.With = with
			default:
				return fmt.Errorf("%w: %q", ErrUnknownConfigKey, key)
			}
		}
		if mount.Name == "" {
			return fmt.Errorf("%w: required field name is missing", ErrInvalidPluginMount)
		}
		*m = mount
		return nil
	default:
		return fmt.Errorf("%w: the entry must be a string or a mapping", ErrInvalidPluginMount)
	}
}

// pluginsField maps one plugins sequence onto plugin mounts in declaration
// order; an absent or null field mounts no plugin.
func pluginsField(source, field string, e *sourceEntry) ([]PluginMount, error) {
	items, err := seqField(source, field, e)
	if err != nil {
		return nil, err
	}
	if items == nil {
		return nil, nil
	}
	mounts := make([]PluginMount, 0, len(items))
	for i, item := range items {
		mount, err := decodePluginMount(source, indexPath(field, i), item)
		if err != nil {
			return nil, err
		}
		mounts = append(mounts, mount)
	}
	return mounts, nil
}

// decodePluginMount maps one plugins sequence item onto a plugin mount: a bare
// string or a mapping over name, disabled and with.
func decodePluginMount(source, path string, n *sourceNode) (PluginMount, error) {
	if n == nil {
		return PluginMount{}, &decodeError{source: source, field: path, reason: "expected a plugin mount", cause: ErrInvalidPluginMount}
	}
	switch n.kind {
	case sourceScalar:
		text, ok := n.scalar.(string)
		if !ok {
			return PluginMount{}, &decodeError{source: source, line: n.line, field: path, reason: "expected a plugin name or a mapping", cause: ErrInvalidPluginMount}
		}
		mount, err := mountFromBare(text)
		if err != nil {
			return PluginMount{}, &decodeError{source: source, line: n.line, field: path, reason: "the plugin name is empty", cause: ErrInvalidPluginMount}
		}
		return mount, nil
	case sourceMap:
		fields, err := mapFields(source, path, n, "name", "disabled", "with")
		if err != nil {
			return PluginMount{}, err
		}
		mount := PluginMount{}
		nameField := fields["name"]
		if isAbsent(nameField) {
			return PluginMount{}, &decodeError{source: source, line: nodeLine(n), field: joinField(path, "name"), reason: "required field missing", cause: ErrInvalidPluginMount}
		}
		name, err := stringNode(source, joinField(path, "name"), nameField.value)
		if err != nil {
			return PluginMount{}, &decodeError{source: source, line: nodeLine(nameField.value), field: joinField(path, "name"), reason: "expected a string", cause: ErrInvalidPluginMount}
		}
		mount.Name = strings.TrimSpace(name)
		if mount.Name == "" {
			return PluginMount{}, &decodeError{source: source, line: entryLine(nameField), field: joinField(path, "name"), reason: "required field missing", cause: ErrInvalidPluginMount}
		}
		if disabledField := fields["disabled"]; !isAbsent(disabledField) {
			if disabledField.value.kind != sourceScalar {
				return PluginMount{}, &decodeError{source: source, line: nodeLine(disabledField.value), field: joinField(path, "disabled"), reason: "expected a boolean", cause: ErrInvalidPluginMount}
			}
			disabled, ok := disabledField.value.scalar.(bool)
			if !ok {
				return PluginMount{}, &decodeError{source: source, line: entryLine(disabledField), field: joinField(path, "disabled"), reason: "expected a boolean", cause: ErrInvalidPluginMount}
			}
			mount.Disabled = disabled
		}
		if withField := fields["with"]; !isAbsent(withField) {
			if withField.value.kind != sourceMap {
				return PluginMount{}, &decodeError{source: source, line: entryLine(withField), field: joinField(path, "with"), reason: "expected a mapping", cause: ErrInvalidPluginMount}
			}
			with, ok := rawValue(withField.value).(map[string]any)
			if !ok {
				return PluginMount{}, &decodeError{source: source, line: entryLine(withField), field: joinField(path, "with"), reason: "expected a mapping", cause: ErrInvalidPluginMount}
			}
			mount.With = with
		}
		return mount, nil
	default:
		return PluginMount{}, &decodeError{source: source, line: n.line, field: path, reason: "expected a plugin name or a mapping", cause: ErrInvalidPluginMount}
	}
}
