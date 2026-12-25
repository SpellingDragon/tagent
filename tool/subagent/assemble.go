// assemble resolves one explicit sub-agent declaration against its base
// assembly with literal prompt handling and explicit inheritance.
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

// assembleWithBase resolves src against base: undeclared fields inherit base
// values, Prompt is kept verbatim as literal text, an explicit empty list clears
// inherited entries, and pinnedName overrides the resolved Name when non-empty.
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
	zeroTools := a.Tools != nil && len(a.Tools) == 0
	if a.Description == "" {
		a.Description = base.Description
	}
	if a.Model == "" {
		a.Model = base.Model
	}
	if a.Skills == nil {
		if zeroTools {
			a.Skills = []string{}
		} else {
			a.Skills = cloneStrings(base.Skills)
		}
	}
	if a.MCP == nil {
		if zeroTools {
			a.MCP = []string{}
		} else {
			a.MCP = cloneStrings(base.MCP)
		}
	}
	if a.Tools == nil {
		if len(base.Tools) > 0 || (len(a.MCP) == 0 && len(a.Skills) == 0) {
			a.Tools = cloneStrings(base.Tools)
		}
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
