package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/runtime/state"
)

// RequestChain is the causal chain identity one assembled request belongs to: the
// agent session chain the projected facts were replayed under, stated as the one
// address it is. One user's session chain is never joined into another's, and one
// agent's chain is never joined into the chain of another agent that shares the
// session id, because the address names both.
//
// The address is the whole identity: the partition a chain is filed under is
// derived from its agent, so no second field restates what the address answers.
type RequestChain struct {
	// Address is the agent session chain the request replays.
	Address event.Address
}

// ErrRequestChainSessionRequired reports a request assembly under a chain that
// names no session: assembling one would join every user of the partition into
// one transcript.
var ErrRequestChainSessionRequired = errors.New("agent: projected request assembly needs a named session chain")

// RequestBoundary is the material one request boundary assembles its prefix
// from: the agent whose request it is, the causal chain the replay is read
// under, the borrowed binding the fixed file contents are read for and whether
// the request is the closing round of its drive.
type RequestBoundary struct {
	// Agent is the agent whose request is being assembled.
	Agent event.AgentID
	// Chain is the causal chain the projected replay belongs to.
	Chain RequestChain
	// Binding is the borrowed binding generation the request runs on.
	Binding state.AgentBinding
	// FinalRound marks the request of a drive's closing round: the round the
	// model delivers in after its budget is spent, whose tool calls are admitted
	// nowhere. It stands false for every ordinary request.
	FinalRound bool
}

// BoundaryView is what the request boundary settled on: the prefix messages
// the request carries in front of the transcript, in the fixed layout the
// request face assembles, the dynamic environment block the request closes
// with, the content version the request runs on, and the skill names that
// material makes visible. An empty PromptVersion keeps the version the binding
// already carries: a binding that names no files fixes no content version of
// its own.
type BoundaryView struct {
	// Messages are the prefix messages of the request, in fixed layout order.
	Messages []model.Message
	// DynamicSystem is the dynamic system section the request closes with: the
	// bodies the skill loads published beside the environment block an agent
	// declares, rendered as one system message the loop appends as the last
	// message of the request. Each body carries its own trailing blank line and
	// the appended section loses exactly the one final newline, so every body
	// keeps its framing byte for byte. The stable prefix ahead of it keeps the
	// provider cache; an empty section appends nothing.
	DynamicSystem string
	// PromptVersion is the content version the request boundary fixed.
	PromptVersion string
	// VisibleSkills lists the skill names the boundary material makes visible to
	// the request, in name order and once each: the skill bodies it fixed into
	// the prefix beside the bodies the binding already loaded. A boundary that
	// names no skill reports none, and the names carry no version of their own.
	VisibleSkills []string
}

// WithDynamicSkills appends the skill bodies a load published to the dynamic
// section.
func (v BoundaryView) WithDynamicSkills(body string) BoundaryView {
	v.DynamicSystem += body
	return v
}

// WithEnvironmentBlock appends the environment block to the dynamic section.
func (v BoundaryView) WithEnvironmentBlock(body string) BoundaryView {
	v.DynamicSystem += body
	return v
}

// RequestFace assembles the request-boundary material of one decision: the
// fixed file contents read fresh at this boundary, the skill bodies already
// loaded on the binding beside them and the replayed projection of the named
// session chain. The prefix follows one fixed layout: the fixed file contents
// first — the prompt and skill bodies the binding names, in the structural
// order the binding carries — then the skill bodies already loaded on the
// binding's tool resources beside them (skill-name order, once each), then
// the replayed projection of the session chain (each presented entry under
// the frozen event-type→role table), then the transcript the drive
// accumulates behind the prefix. An agent declaring the environment block
// receives the block itself, and the loop appends it as the last message
// behind the transcript, so the dynamic material trails the request instead
// of entering the prefix. The boundary material enters the actual
// GenerateContent request at the loop, and no projection entry shape is
// mirrored into this package: the face crosses built-in, event, model and
// state types only, so the composition root attaches it with no package edge
// into the projection layer, the same stitching the recording face uses. A
// chain that names no session is refused by name through
// ErrRequestChainSessionRequired; a nil face keeps the request at its
// transcript alone.
// The redline list (3 rules):
// MUST assemble the prefix in the fixed layout from contents read fresh at this boundary.
// MUST refuse a chain that names no session by name.
// MUST NOT cross any package edge into the projection layer.
//
// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
type RequestFace func(ctx context.Context, boundary RequestBoundary) (BoundaryView, error)

// ErrProjectionTypeUnmapped reports a projection entry whose frozen type the
// role table does not declare: the table routes the declared types onto roles
// deterministically — every declared type names exactly one role, and several
// types may share one role — so a type outside that table is refused by name
// instead of rendering under a role no declaration gave it.
var ErrProjectionTypeUnmapped = errors.New("agent: the projection type maps to no message role")

// projectionTypeRecoveryHint, projectionTypeSegmentFold and
// projectionTypeHistorySummary are the projection product words the replay layer
// mints for the material it renders itself: a recovery hint answering a budget
// cut, the folded process detail of the newest band, and the history summary of
// the older bands. They name presented entries of the projection, never a frozen
// event type, and they are spelled here as the frozen words they are so this
// package stays clear of the projection layer.
const (
	projectionTypeRecoveryHint   = "recovery_hint"
	projectionTypeSegmentFold    = "segment_fold"
	projectionTypeHistorySummary = "history_summary"
	// projectionTypeDeliverySettlement is the frozen event type of the delivery
	// settlement fact family (F13). It is spelled here as the frozen word it is
	// so this package stays clear of the composition root: the family is defined
	// by assembly/host_delivery.go (deliverySettlementType), and the two spellings
	// must stay byte-identical or a settlement fact is refused by the projection
	// instead of presented. Only the settlement type is mapped for the family:
	// the owed declaration rides on the agent_output fact itself and takes the
	// assistant role that fact already has, so it has no visible face of its own.
	projectionTypeDeliverySettlement = "delivery.settlement"
)

// finalRequestMessages renders the wire request one assembly sends: the
// prefix, the transcript, the closing prompt of a final round and the dynamic
// section as the one trailing system message the boundary documents.
func finalRequestMessages(prefix []model.Message, transcript []model.Message, round decisionRound, dynamicSystem string) []model.Message {
	messages := make([]model.Message, 0, len(prefix)+len(transcript)+2)
	messages = append(messages, prefix...)
	messages = append(messages, transcript...)
	if round.final {
		messages = append(messages, model.Message{Role: model.RoleUser, Content: round.prompt})
	}
	if body := strings.TrimSuffix(dynamicSystem, "\n"); body != "" {
		messages = append(messages, model.Message{Role: model.RoleSystem, Content: body})
	}
	return messages
}

// RoleOf reports the native message role one presented projection entry renders
// as on the replay path, keeping the transcript shape the event loop speaks. The
// table is the whole of the routing and it is deterministic: every declared entry
// type names exactly one role, several types may name the same role, and a type
// the table does not declare is refused by ErrProjectionTypeUnmapped rather than
// rendered under a fallback role. The table routes what one consumption reads and
// binds the reading side only: the core logic of a consumption may mint several
// events from the one projection it read — the calls it admits beside the answer it
// gives — and those products owe no traceability, because a new fact is its own
// source.
//
// The settled result and the replay products each render under the one role their
// entry type declares:
// - a replayed settled fact is history replayed as it stood, so it renders under the tool role its result fact answered a call with
// - the live settled observation a dispatch feeds the next decision is input of the range, and it renders under its call identity (see observationOf)
// - the recovery hint, the folded segment and the history summary render as user input material, the history a range reads
func RoleOf(eventType string) (model.Role, error) {
	switch eventType {
	case event.TypeExternalInput, event.TypeContextCompress, event.TypeFeedback, event.TypeGovernance,
		projectionTypeRecoveryHint, projectionTypeSegmentFold, projectionTypeHistorySummary,
		projectionTypeDeliverySettlement:
		return model.RoleUser, nil
	case event.TypeThinkingPlan, event.TypeAgentOutput:
		return model.RoleAssistant, nil
	case event.TypeActionCommand, event.TypeTaskSettled:
		return model.RoleTool, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrProjectionTypeUnmapped, eventType)
	}
}
