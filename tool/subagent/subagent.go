// Package subagent turns one explicit sub-agent declaration into the resolved
// assembly the runtime builder binds, under static target allowlist, cycle
// detection, and monotonic tool narrowing guards. The package holds no live
// object: a refused declaration yields no assembly.
package subagent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Definition is one explicit sub-agent declaration.
//
// Prompt holds literal instruction text and is never resolved as a file path.
// Skills, Tools and MCP hold the reference names the builder resolves into live
// instances; an empty string field is undeclared and inherits the base value,
// while an explicitly empty list clears it.
type Definition struct {
	// Name identifies the sub-agent; a definition without one is refused.
	Name string
	// Description describes the sub-agent to its caller.
	Description string
	// Model names the model the sub-agent runs on.
	Model string
	// Prompt is the literal instruction text of the sub-agent.
	Prompt string
	// Skills lists the skill names the sub-agent may load.
	Skills []string
	// Tools lists the tool names the sub-agent may call.
	Tools []string
	// MCP lists the MCP server names the sub-agent may use.
	MCP []string
	// Temperature is the sampling temperature every request of the sub-agent
	// carries. Nil declares none, so the model default stands; a declared zero
	// is the deterministic sampling zero names.
	Temperature *float64
	// ThinkingEnabled states whether the model's extended reasoning runs for
	// every request of the sub-agent. Nil declares no switch, so the model
	// default stands; a declared false is the explicit off.
	ThinkingEnabled *bool
	// ReasoningEffort names the reasoning effort every request of the sub-agent
	// carries. Empty declares none, so the model default stands.
	ReasoningEffort string
	// MaxTokens bounds generated tokens when positive; zero keeps the model default.
	MaxTokens int
}

// Source wraps the explicit parameter declaration of one sub-agent assembly.
type Source struct {
	// Explicit holds the explicit parameter declaration.
	Explicit *Definition
}

// Error is one refused declaration carrying the source, field, reason, and
// sentinel kind readable through errors.Is.
type Error struct {
	// Source names the parameter set the declaration came from.
	Source string
	// Field is the dotted field path of the refusal; empty for a source-level refusal.
	Field string
	// Kind is the refusal sentinel errors.Is reads.
	Kind error
	// Reason states the refusal in words.
	Reason string
}

// Error renders the refusal as source, field, and reason.
func (e *Error) Error() string {
	switch {
	case e.Source != "" && e.Field != "":
		return fmt.Sprintf("subagent: %s: %s: %s", e.Source, e.Field, e.Reason)
	case e.Source != "":
		return fmt.Sprintf("subagent: %s: %s", e.Source, e.Reason)
	case e.Field != "":
		return fmt.Sprintf("subagent: %s: %s", e.Field, e.Reason)
	default:
		return "subagent: " + e.Reason
	}
}

// Unwrap exposes the refusal kind to errors.Is.
func (e *Error) Unwrap() error { return e.Kind }

// ErrSourceMissing reports a call naming no assembly source.
var ErrSourceMissing = errors.New("no assembly source was given")

// ErrNameMissing reports a definition that declares no name.
var ErrNameMissing = errors.New("the name is required")

// ErrTargetUnauthorized reports a delegation target absent from the parent
// static tools allowlist or declared target table.
var ErrTargetUnauthorized = errors.New("the target agent is not authorized by the parent static allowlist")

// ErrDelegationCycle reports a static or dynamic delegation cycle.
var ErrDelegationCycle = errors.New("the delegation forms a cycle")

// ErrToolEscalation reports requested dynamic tools outside target_tools.
var ErrToolEscalation = errors.New("the requested tools exceed the target tool allowlist")

// ErrSkillEscalation reports requested dynamic skills outside the target skill allowlist.
var ErrSkillEscalation = errors.New("subagent: requested skills exceed target skill allowlist")

// ErrMCPEscalation reports requested dynamic MCP servers outside the target MCP allowlist.
var ErrMCPEscalation = errors.New("subagent: requested mcp servers exceed target mcp allowlist")

// ErrModelEscalation reports a requested model outside the target model allowlist.
var ErrModelEscalation = errors.New("subagent: requested model is not authorized for target")

// ErrMaxTokensEscalation reports a requested max_tokens bound exceeding the target limit.
var ErrMaxTokensEscalation = errors.New("subagent: requested max_tokens exceeds target bound")

// explicitLabel names the parameter set in a refusal that came from explicit input.
const explicitLabel = "params"

// delegationChainKey carries the immutable ancestor chain through context.Context.
type delegationChainKey struct{}

// LoadDefinition reads the explicit definition named by src.
func LoadDefinition(ctx context.Context, src Source) (*Definition, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if src.Explicit == nil {
		return nil, &Error{Kind: ErrSourceMissing, Reason: ErrSourceMissing.Error()}
	}
	d := cloneDefinition(src.Explicit)
	if err := requireName(explicitLabel, d); err != nil {
		return nil, err
	}
	return d, nil
}

// WithDelegationChain returns a context carrying an immutable copy of chain as
// the active delegation ancestor path.
func WithDelegationChain(ctx context.Context, chain ...string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	cleaned := make([]string, 0, len(chain))
	for _, raw := range chain {
		if id := strings.TrimSpace(raw); id != "" {
			cleaned = append(cleaned, id)
		}
	}
	return context.WithValue(ctx, delegationChainKey{}, cleaned)
}

// delegationChainFrom returns a copy of the ancestor path carried by ctx.
func delegationChainFrom(ctx context.Context) []string {
	if ctx == nil {
		return nil
	}
	raw, _ := ctx.Value(delegationChainKey{}).([]string)
	if len(raw) == 0 {
		return nil
	}
	return slices.Clone(raw)
}

// checkDynamicCycle rejects direct self-delegation and ancestor revisits, and
// returns a derived context carrying the updated immutable ancestor path.
func checkDynamicCycle(ctx context.Context, caller, target string) (context.Context, error) {
	caller = strings.TrimSpace(caller)
	target = strings.TrimSpace(target)
	ancestors := delegationChainFrom(ctx)
	path := make([]string, 0, len(ancestors)+2)
	path = append(path, ancestors...)
	if caller != "" && (len(path) == 0 || path[len(path)-1] != caller) {
		path = append(path, caller)
	}
	if target != "" {
		for _, ancestor := range path {
			if ancestor == target {
				cycle := append(slices.Clone(path), target)
				return nil, fmt.Errorf("%w: %s", ErrDelegationCycle, strings.Join(cycle, " -> "))
			}
		}
		path = append(path, target)
	}
	return WithDelegationChain(ctx, path...), nil
}

// ValidateDelegationGraph deterministically verifies that edges contains no
// self-delegation or multi-hop cycle.
func ValidateDelegationGraph(edges map[string][]string) error {
	if len(edges) == 0 {
		return nil
	}
	normalized := make(map[string][]string, len(edges))
	nodes := make([]string, 0, len(edges))
	for rawFrom, rawTargets := range edges {
		from := strings.TrimSpace(rawFrom)
		if from == "" {
			continue
		}
		seen := make(map[string]bool, len(rawTargets))
		list := make([]string, 0, len(rawTargets))
		for _, rawTo := range rawTargets {
			to := strings.TrimSpace(rawTo)
			if to == "" || seen[to] {
				continue
			}
			seen[to] = true
			list = append(list, to)
		}
		sort.Strings(list)
		if existing, exists := normalized[from]; exists {
			list = mergeSortedUnique(existing, list)
		} else {
			nodes = append(nodes, from)
		}
		normalized[from] = list
	}
	sort.Strings(nodes)
	color := make(map[string]uint8, len(nodes))
	stack := make([]string, 0, len(nodes))
	var visit func(string) error
	visit = func(node string) error {
		color[node] = 1
		stack = append(stack, node)
		for _, next := range normalized[node] {
			if next == node {
				return fmt.Errorf("%w: %s -> %s", ErrDelegationCycle, node, next)
			}
			if color[next] == 1 {
				start := 0
				for i, entry := range stack {
					if entry == next {
						start = i
						break
					}
				}
				cycle := append(slices.Clone(stack[start:]), next)
				return fmt.Errorf("%w: %s", ErrDelegationCycle, strings.Join(cycle, " -> "))
			}
			if color[next] == 0 {
				if err := visit(next); err != nil {
					return err
				}
			}
		}
		stack = stack[:len(stack)-1]
		color[node] = 2
		return nil
	}
	for _, node := range nodes {
		if color[node] == 0 {
			if err := visit(node); err != nil {
				return err
			}
		}
	}
	return nil
}

// buildStaticDelegationGraph combines explicit edges with parent-to-target and
// target-to-target edges derived from static declarations.
func buildStaticDelegationGraph(parent *Assembly, targets map[string]*Assembly, explicit map[string][]string) map[string][]string {
	graph := make(map[string][]string, len(explicit)+len(targets)+1)
	for from, list := range explicit {
		graph[from] = append(graph[from], list...)
	}
	targetNodes := make(map[string]string, len(targets))
	for alias, asm := range targets {
		trimmed := strings.TrimSpace(alias)
		if trimmed == "" {
			continue
		}
		targetNodes[trimmed] = targetNodeID(trimmed, asm)
	}
	if parent != nil {
		if parentID := strings.TrimSpace(parent.Name); parentID != "" {
			for alias, node := range targetNodes {
				if targetAuthorized(parent, alias) {
					graph[parentID] = append(graph[parentID], node)
				}
			}
		}
	}
	for alias, asm := range targets {
		if asm == nil {
			continue
		}
		from := targetNodeID(alias, asm)
		for _, toolName := range asm.Tools {
			trimmed := strings.TrimSpace(toolName)
			if subNode, ok := targetNodes[trimmed]; ok {
				graph[from] = append(graph[from], subNode)
			}
		}
	}
	return graph
}

// mergeSortedUnique merges two sorted string slices without duplicates.
func mergeSortedUnique(a, b []string) []string {
	merged := make([]string, 0, len(a)+len(b))
	merged = append(merged, a...)
	merged = append(merged, b...)
	sort.Strings(merged)
	return slices.Compact(merged)
}

// targetAuthorized reports whether name is explicitly allowed in parent.Tools.
func targetAuthorized(parent *Assembly, name string) bool {
	if parent == nil {
		return false
	}
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || trimmed == CallSubagentRef {
		return false
	}
	for _, toolName := range parent.Tools {
		if strings.TrimSpace(toolName) == trimmed {
			return true
		}
	}
	return false
}

// targetNodeID returns the canonical delegation graph identity for a target.
func targetNodeID(alias string, asm *Assembly) string {
	if asm != nil {
		if name := strings.TrimSpace(asm.Name); name != "" {
			return name
		}
	}
	return strings.TrimSpace(alias)
}

// enforceSubset rejects any requested entry absent from allowed, wrapping sentinel.
func enforceSubset(requested, allowed []string, sentinel error) error {
	if len(requested) == 0 {
		return nil
	}
	allowSet := make(map[string]bool, len(allowed))
	for _, raw := range allowed {
		if name := strings.TrimSpace(raw); name != "" {
			allowSet[name] = true
		}
	}
	for _, raw := range requested {
		name := strings.TrimSpace(raw)
		if name == "" || !allowSet[name] {
			return fmt.Errorf("%w: %q", sentinel, raw)
		}
	}
	return nil
}

// enforceToolSubset rejects any requested tool name absent from allowed.
func enforceToolSubset(requested, allowed []string) error {
	return enforceSubset(requested, allowed, ErrToolEscalation)
}

// enforceMaxTokens rejects negative token limits and values exceeding a positive bound.
func enforceMaxTokens(requested, limit int) error {
	if requested < 0 {
		return fmt.Errorf("%w: %d", ErrMaxTokensEscalation, requested)
	}
	if limit > 0 && requested > limit {
		return fmt.Errorf("%w: %d > %d", ErrMaxTokensEscalation, requested, limit)
	}
	return nil
}

// requireName refuses a definition that carries no name.
func requireName(source string, d *Definition) error {
	if strings.TrimSpace(d.Name) == "" {
		return &Error{Source: source, Field: "name", Kind: ErrNameMissing, Reason: "required field missing"}
	}
	return nil
}

// cloneDefinition copies a definition so later edits of the source cannot reach it.
func cloneDefinition(d *Definition) *Definition {
	out := *d
	out.Skills = cloneStrings(d.Skills)
	out.Tools = cloneStrings(d.Tools)
	out.MCP = cloneStrings(d.MCP)
	out.Temperature = cloneFloat64(d.Temperature)
	out.ThinkingEnabled = cloneBool(d.ThinkingEnabled)
	return &out
}

// cloneAssembly deep-copies an Assembly so caller mutations cannot alter static guards.
func cloneAssembly(a *Assembly) *Assembly {
	if a == nil {
		return nil
	}
	out := *a
	out.Definition = *cloneDefinition(&a.Definition)
	out.PromptSource.Files = slices.Clone(a.PromptSource.Files)
	return &out
}

// cloneStrings copies a name list; nil stays nil and an empty list stays empty.
func cloneStrings(in []string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}
