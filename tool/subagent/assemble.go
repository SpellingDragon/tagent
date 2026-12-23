// assemble resolves one explicit sub-agent declaration against its base
// assembly with literal prompt handling and monotonic capability narrowing.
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
// list clears inherited entries, and non-empty Tools and MaxTokens must stay
// within parent bounds when parent is non-nil.
func Assemble(ctx context.Context, parent *Assembly, src Source) (*Assembly, error) {
	return assembleWithBase(ctx, parent, "", src)
}

// EnforceTargetSubset verifies that def narrows target tools, skills, MCP servers, and max_tokens within target bounds.
func EnforceTargetSubset(target *Assembly, def *Definition) error {
	if target == nil || def == nil {
		return nil
	}
	if len(def.Tools) > 0 {
		if err := enforceToolSubset(def.Tools, target.Tools); err != nil {
			return err
		}
	}
	if len(def.Skills) > 0 {
		if err := enforceSubset(def.Skills, target.Skills, ErrSkillEscalation); err != nil {
			return err
		}
	}
	if len(def.MCP) > 0 {
		if err := enforceSubset(def.MCP, target.MCP, ErrMCPEscalation); err != nil {
			return err
		}
	}
	return enforceMaxTokens(def.MaxTokens, target.MaxTokens)
}

// assembleWithBase resolves src against base, enforcing capability subset and
// max_tokens bounds when base is non-nil and optionally pinning the resolved Name.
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
	if base != nil {
		if len(def.Tools) > 0 {
			if err := enforceToolSubset(def.Tools, base.Tools); err != nil {
				return nil, err
			}
		}
		if err := enforceMaxTokens(def.MaxTokens, base.MaxTokens); err != nil {
			return nil, err
		}
		if pinnedName != "" && base.Skills != nil && len(def.Skills) > 0 {
			if err := enforceSubset(def.Skills, base.Skills, ErrSkillEscalation); err != nil {
				return nil, err
			}
		}
		if pinnedName != "" && base.MCP != nil && len(def.MCP) > 0 {
			if err := enforceSubset(def.MCP, base.MCP, ErrMCPEscalation); err != nil {
				return nil, err
			}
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
