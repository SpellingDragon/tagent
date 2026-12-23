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
// with parameters. It also classifies empty or duplicate mounts within one layer.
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

// MergePluginMounts merges top-level and agent-level plugin mounts in order.
// A "-name" entry disables that plugin across layers until a later enabled
// mount re-enables it, a matching enabled agent mount replaces the top-level
// mount in place with its own With map, distinct enabled agent mounts append,
// and positive contextWindow injects "compress" unless already present or disabled.
func MergePluginMounts(top, agent []PluginMount, contextWindow int) ([]PluginMount, error) {
	if err := validateMountLayer("top-level", top); err != nil {
		return nil, err
	}
	if err := validateMountLayer("agent", agent); err != nil {
		return nil, err
	}

	merged := make([]PluginMount, 0, len(top)+len(agent)+1)
	indexByName := make(map[string]int, len(top)+len(agent))
	disabled := make(map[string]bool)
	for _, m := range top {
		name := strings.TrimSpace(m.Name)
		if m.Disabled {
			disabled[name] = true
			continue
		}
		disabled[name] = false
		indexByName[name] = len(merged)
		merged = append(merged, PluginMount{Name: name, With: cloneRawMap(m.With)})
	}

	for _, m := range agent {
		name := strings.TrimSpace(m.Name)
		if m.Disabled {
			disabled[name] = true
			if idx, ok := indexByName[name]; ok {
				merged = append(merged[:idx], merged[idx+1:]...)
				delete(indexByName, name)
				for i := idx; i < len(merged); i++ {
					indexByName[merged[i].Name] = i
				}
			}
			continue
		}
		disabled[name] = false
		copyMount := PluginMount{Name: name, With: cloneRawMap(m.With)}
		if idx, ok := indexByName[name]; ok {
			merged[idx] = copyMount
			continue
		}
		indexByName[name] = len(merged)
		merged = append(merged, copyMount)
	}

	if contextWindow > 0 {
		if _, exists := indexByName["compress"]; !exists && !disabled["compress"] {
			merged = append(merged, PluginMount{Name: "compress"})
		}
	}
	return merged, nil
}

// validateMountLayer rejects empty names, names with a leading "-", and duplicate module names within one layer.
func validateMountLayer(layer string, mounts []PluginMount) error {
	seen := make(map[string]bool, len(mounts))
	for _, m := range mounts {
		name := strings.TrimSpace(m.Name)
		if name == "" {
			return fmt.Errorf("%w: %s plugin name is empty", ErrInvalidPluginMount, layer)
		}
		if strings.HasPrefix(name, "-") {
			return fmt.Errorf("%w: %s plugin name %q cannot start with \"-\"", ErrInvalidPluginMount, layer, name)
		}
		if seen[name] {
			return fmt.Errorf("%w: duplicate %s plugin mount %q", ErrInvalidPluginMount, layer, name)
		}
		seen[name] = true
	}
	return nil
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
	if strings.HasPrefix(name, "-") {
		return PluginMount{}, fmt.Errorf("%w: plugin name %q cannot start with \"-\"", ErrInvalidPluginMount, name)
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
			return fmt.Errorf("%w: the entry expects a string or a mapping", ErrInvalidPluginMount)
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
				return fmt.Errorf("%w: mapping keys expect strings", ErrInvalidPluginMount)
			}
			key := keyNode.Value
			if seen[key] {
				return fmt.Errorf("%w: duplicate field %q", ErrInvalidPluginMount, key)
			}
			seen[key] = true
			switch key {
			case "name":
				if valueNode.Kind != yaml.ScalarNode || valueNode.Tag != "!!str" {
					return fmt.Errorf("%w: field name expects a string", ErrInvalidPluginMount)
				}
				mount.Name = strings.TrimSpace(valueNode.Value)
				if strings.HasPrefix(mount.Name, "-") {
					return fmt.Errorf("%w: field name %q cannot start with \"-\"; use disabled: true", ErrInvalidPluginMount, mount.Name)
				}
			case "disabled":
				if valueNode.Kind != yaml.ScalarNode || valueNode.Tag != "!!bool" {
					return fmt.Errorf("%w: field disabled expects a boolean", ErrInvalidPluginMount)
				}
				var disabled bool
				if err := valueNode.Decode(&disabled); err != nil {
					return fmt.Errorf("%w: field disabled expects a boolean", ErrInvalidPluginMount)
				}
				mount.Disabled = disabled
			case "with":
				if valueNode.Kind == yaml.ScalarNode && valueNode.Tag == "!!null" {
					continue
				}
				if valueNode.Kind != yaml.MappingNode {
					return fmt.Errorf("%w: field with expects a mapping", ErrInvalidPluginMount)
				}
				if err := validatePluginWithYAMLNode("with", valueNode); err != nil {
					return err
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
		return fmt.Errorf("%w: the entry expects a string or a mapping", ErrInvalidPluginMount)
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
			reason := strings.TrimPrefix(err.Error(), ErrInvalidPluginMount.Error()+": ")
			return PluginMount{}, &decodeError{source: source, line: n.line, field: path, reason: reason, cause: ErrInvalidPluginMount}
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
		if strings.HasPrefix(mount.Name, "-") {
			return PluginMount{}, &decodeError{
				source: source,
				line:   entryLine(nameField),
				field:  joinField(path, "name"),
				reason: fmt.Sprintf("plugin name %q cannot start with \"-\"; use disabled: true", mount.Name),
				cause:  ErrInvalidPluginMount,
			}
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
			if err := validatePluginWithSourceNode(source, joinField(path, "with"), withField.value); err != nil {
				return PluginMount{}, err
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

// validatePluginWithYAMLNode rejects duplicate mapping keys anywhere under a plugin mount's with tree.
func validatePluginWithYAMLNode(path string, node *yaml.Node) error {
	visited := make(map[*yaml.Node]bool)
	var walk func(curPath string, cur *yaml.Node) error
	walk = func(curPath string, cur *yaml.Node) error {
		if cur == nil {
			return nil
		}
		for cur.Kind == yaml.AliasNode {
			if cur.Alias == nil || visited[cur] {
				return nil
			}
			visited[cur] = true
			cur = cur.Alias
		}
		if visited[cur] {
			return nil
		}
		visited[cur] = true
		switch cur.Kind {
		case yaml.DocumentNode:
			for _, item := range cur.Content {
				if err := walk(curPath, item); err != nil {
					return err
				}
			}
		case yaml.MappingNode:
			seen := make(map[string]bool, len(cur.Content)/2)
			for i := 0; i+1 < len(cur.Content); i += 2 {
				keyNode, valNode := cur.Content[i], cur.Content[i+1]
				if keyNode != nil && keyNode.Kind == yaml.AliasNode {
					seenKeyAlias := make(map[*yaml.Node]bool)
					for keyNode != nil && keyNode.Kind == yaml.AliasNode && keyNode.Alias != nil && !seenKeyAlias[keyNode] {
						seenKeyAlias[keyNode] = true
						keyNode = keyNode.Alias
					}
				}
				entryPath := curPath
				if keyNode != nil && keyNode.Kind == yaml.ScalarNode {
					key := keyNode.Value
					entryPath = joinField(curPath, key)
					if seen[key] {
						return fmt.Errorf("%w: duplicate field %q", ErrInvalidPluginMount, entryPath)
					}
					seen[key] = true
				}
				if err := walk(entryPath, valNode); err != nil {
					return err
				}
			}
		case yaml.SequenceNode:
			for i, item := range cur.Content {
				if err := walk(indexPath(curPath, i), item); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return walk(path, node)
}

// validatePluginWithSourceNode rejects duplicate mapping keys anywhere under a decoded plugin mount's with tree.
func validatePluginWithSourceNode(source, path string, n *sourceNode) error {
	if n == nil {
		return nil
	}
	switch n.kind {
	case sourceMap:
		seen := make(map[string]bool, len(n.entries))
		for i := range n.entries {
			e := &n.entries[i]
			entryPath := joinField(path, e.key)
			if seen[e.key] {
				return &decodeError{
					source: source,
					line:   e.line,
					field:  entryPath,
					reason: "duplicate field",
					cause:  ErrInvalidPluginMount,
				}
			}
			seen[e.key] = true
			if err := validatePluginWithSourceNode(source, entryPath, e.value); err != nil {
				return err
			}
		}
	case sourceSeq:
		for i, item := range n.seq {
			if err := validatePluginWithSourceNode(source, indexPath(path, i), item); err != nil {
				return err
			}
		}
	}
	return nil
}
