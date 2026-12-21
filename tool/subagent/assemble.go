// assemble resolves one explicit sub-agent declaration against its base
// assembly with literal prompt handling and monotonic tool narrowing.
package subagent

import (
	"context"
	"slices"

	"github.com/SpellingDragon/tagent/runtime/state"
)

// Assembly is the resolved sub-agent definition the subagent builder binds.
//
// Name, Description and Instruction describe the bound sub-agent; Model,
// Skills, Tools and MCP are the reference names it resolves into a model, a
// skill repository and tool values.
type Assembly struct {
	// Definition is the declaration every field was resolved from.
	Definition
	// Instruction is the literal prompt text the sub-agent runs on.
	Instruction string
	// PromptSource is the structural prompt source of the sub-agent: the declared
	// files read at every request boundary by the binding the turn runs on.
	PromptSource state.PromptSource
}

// Assemble resolves one explicit declaration against parent: undeclared fields
// inherit parent values, Prompt is kept verbatim as literal text, an empty
// Tools slice clears all tools, and non-empty Tools must be a subset of
// parent.Tools when parent is non-nil.
func Assemble(ctx context.Context, parent *Assembly, src Source) (*Assembly, error) {
	return assembleWithBase(ctx, parent, "", src)
}

// assembleWithBase resolves src against base, enforcing child_tools subset of
// base.Tools when base is non-nil and optionally pinning the resolved Name.
func assembleWithBase(ctx context.Context, base *Assembly, pinnedName string, src Source) (*Assembly, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	def, err := LoadDefinition(ctx, src)
	if err != nil {
		return nil, err
	}
	if pinnedName != "" {
		def.Name = pinnedName
	}
	if base != nil && len(def.Tools) > 0 {
		if err := enforceToolSubset(def.Tools, base.Tools); err != nil {
			return nil, err
		}
	}
	a := &Assembly{Definition: *def}
	if a.Prompt != "" {
		a.Instruction = a.Prompt
	}
	inherit(a, base)
	return a, nil
}

// inherit fills every field the declaration left unset from base.
func inherit(a *Assembly, base *Assembly) {
	if base == nil {
		return
	}
	if a.Description == "" {
		a.Description = base.Description
	}
	if a.Model == "" {
		a.Model = base.Model
	}
	if a.Skills == nil {
		a.Skills = cloneStrings(base.Skills)
	}
	if a.Tools == nil {
		a.Tools = cloneStrings(base.Tools)
	}
	if a.MCP == nil {
		a.MCP = cloneStrings(base.MCP)
	}
	if a.Temperature == nil {
		a.Temperature = cloneFloat64(base.Temperature)
	}
	if a.ThinkingEnabled == nil {
		a.ThinkingEnabled = cloneBool(base.ThinkingEnabled)
	}
	if a.ReasoningEffort == "" {
		a.ReasoningEffort = base.ReasoningEffort
	}
	if a.MaxTokens <= 0 {
		a.MaxTokens = base.MaxTokens
	}
	if a.Instruction == "" {
		a.Instruction = base.Instruction
	}
	if a.Instruction == "" && len(a.PromptSource.Files) == 0 {
		a.PromptSource.Root = base.PromptSource.Root
		a.PromptSource.Files = slices.Clone(base.PromptSource.Files)
		a.PromptSource.Version = base.PromptSource.Version
	}
}
