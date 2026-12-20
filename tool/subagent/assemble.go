// assemble resolves one sub-agent declaration against its parent into the plain
// data the subagent builder binds.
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
	// Instruction is the prompt text the sub-agent runs on.
	Instruction string
	// PromptSource is the structural prompt source of the sub-agent: the declared
	// files read at every request boundary by the binding the turn runs on.
	PromptSource state.PromptSource
}

// Assemble resolves one declaration against its parent: a declared field overrides
// the parent's field of the same name and an undeclared field inherits it.
//
// Name is never inherited, a definition without one is refused, and a refused
// declaration returns no assembly.
func Assemble(ctx context.Context, parent *Assembly, src Source) (*Assembly, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	def, err := LoadDefinition(ctx, src)
	if err != nil {
		return nil, err
	}
	a := &Assembly{Definition: *def}
	if err := resolveInstruction(a); err != nil {
		return nil, err
	}
	inherit(a, parent)
	return a, nil
}

// resolveInstruction settles the instruction a declared prompt carries: a resolved
// prompt is already text and every other one is read as text or as a file reference.
func resolveInstruction(a *Assembly) error {
	if a.Prompt == "" {
		return nil
	}
	if a.promptText {
		a.Instruction = a.Prompt
		return nil
	}
	text, err := readPrompt(explicitLabel, "", a.Prompt)
	if err != nil {
		return err
	}
	a.Instruction = text
	return nil
}

// inherit fills every field the declaration left unset from the parent assembly.
func inherit(a *Assembly, parent *Assembly) {
	if parent == nil {
		return
	}
	if a.Description == "" {
		a.Description = parent.Description
	}
	if a.Model == "" {
		a.Model = parent.Model
	}
	if a.Skills == nil {
		a.Skills = cloneStrings(parent.Skills)
	}
	if a.Tools == nil {
		a.Tools = cloneStrings(parent.Tools)
	}
	if a.MCP == nil {
		a.MCP = cloneStrings(parent.MCP)
	}
	if a.Temperature == nil {
		a.Temperature = cloneFloat64(parent.Temperature)
	}
	if a.ThinkingEnabled == nil {
		a.ThinkingEnabled = cloneBool(parent.ThinkingEnabled)
	}
	if a.ReasoningEffort == "" {
		a.ReasoningEffort = parent.ReasoningEffort
	}
	if a.MaxTokens <= 0 {
		a.MaxTokens = parent.MaxTokens
	}
	if a.Instruction == "" {
		a.Instruction = parent.Instruction
	}
	if a.Instruction == "" && len(a.PromptSource.Files) == 0 {
		a.PromptSource.Root = parent.PromptSource.Root
		a.PromptSource.Files = slices.Clone(parent.PromptSource.Files)
		a.PromptSource.Version = parent.PromptSource.Version
	}
}
