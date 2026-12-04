// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
//
// The semantic summary of one oldest band: the model face behind the history
// summary a fold files. The mechanical reads of the band are handed to the model
// of the session's agent, and the answer becomes the summary fact's text, so what
// the model reads for the oldest material is a gist of it rather than one line per
// consumed entry. The answer carries no byte bound of its own: the sampling the
// agent declared bounds the model's output, and the projection truncates the
// mapped line it presents. A session whose agent holds no model answers no gist at
// all: the consumer keeps the mechanical form instead of inventing one.
package assembly

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/features/rl"
)

// ErrNoSummaryModel reports a band summary asked of a session whose agent holds
// no model: the consumer reads it as the degradation the mechanical form stands
// for, never as a failed fold.
var ErrNoSummaryModel = errors.New("assembly: the session names no model for a band summary")

// summaryGists is the face the compression consumer asks for the gist of one
// oldest band: the semantic summary of the material a history summary stands for.
// The face answers the text to record, or an error the consumer degrades on. The
// face is asked by the full address of the chain whose band is summarized, so two
// agents sharing one session id each summarize under the model their own agent
// holds and never under the other agent's.
type summaryGists interface {
	// SummaryGist answers the summary of one band's mechanical reads.
	SummaryGist(ctx context.Context, addr event.Address, material string) (string, error)
}

// bandSummaryInstruction opens the one user message a band summary request
// carries: the anchored reads of the band follow it after a blank line, so the
// model compresses the text after each anchor and keeps the anchors themselves.
func bandSummaryInstruction() string {
	return "Compress the task-turn reads below into one summary. " +
		"Keep every line's leading [MM-DD HH:MM|gen:...] anchor exactly as it stands and shorten only the text after it. " +
		"Keep the decisions, the results and anything still open; drop repetition and step-by-step detail. " +
		"Answer with the summary lines only."
}

// bandSummaries is the gist face of one run: the model of the agent the address
// names, read beside the run so a chain that named no agent answers the model of
// the bare chain exactly as its facts were mapped.
type bandSummaries struct{ run *Run }

// The face satisfies the port the compression consumer reads.
var _ summaryGists = bandSummaries{}

// SummaryGist asks the model of the addressed agent for the bounded gist of one
// band. A run naming no model for the address answers ErrNoSummaryModel, and a
// request that failed, never completed or answered no text is answered as an
// error, so the consumer degrades to the mechanical form instead of recording an
// empty summary.
//
// The model is read the way the suppliers of the same agent read theirs: an
// agent holding a lease asks the version in effect when the request begins, and
// a run beside no lease asks the model the host contributed. Either face carries
// the sampling the agent declared, filled only where the request names none.
func (s bandSummaries) SummaryGist(ctx context.Context, addr event.Address, material string) (string, error) {
	if s.run == nil || addr.SessionID == "" || strings.TrimSpace(material) == "" {
		return "", ErrNoSummaryModel
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	s.run.mu.Lock()
	native, held := s.run.natives[addr.AgentID]
	lease := s.run.leases[addr.AgentID]
	s.run.mu.Unlock()
	spec := s.run.agentSpecOf(addr.AgentID)
	var serving model.Model
	switch {
	case lease != nil:
		serving = rl.NewLeaseModel(lease.lease)
	case held && native.Model != nil:
		serving = native.Model
	default:
		return "", ErrNoSummaryModel
	}
	stream, err := withHostModelParams(serving, spec).GenerateContent(ctx, bandSummaryRequest(material))
	if err != nil {
		return "", fmt.Errorf("tagent: the band summary request of session %s failed: %w", addr.SessionID, err)
	}
	outcome := model.ReduceChannel(ctx, stream, nil)
	if outcome.Kind != model.KindCompleted {
		return "", fmt.Errorf("tagent: the band summary of session %s reached terminal %s", addr.SessionID, outcome.Kind)
	}
	text := strings.TrimSpace(modelTextOf(outcome))
	if text == "" {
		return "", fmt.Errorf("tagent: the band summary of session %s answered no text", addr.SessionID)
	}
	return text, nil
}

// bandSummaryRequest states the one request a band summary is asked under: the
// instruction beside the mechanical reads the fold already produced.
func bandSummaryRequest(material string) *model.Request {
	return &model.Request{
		Messages: []model.Message{{
			Role:    model.RoleUser,
			Content: bandSummaryInstruction() + "\n\n" + material,
		}},
	}
}

// modelTextOf reads the answer text one reduced outcome carries.
func modelTextOf(outcome model.Outcome) string {
	if outcome.Body == nil {
		return ""
	}
	parts := make([]string, 0, len(outcome.Body.Choices))
	for _, choice := range outcome.Body.Choices {
		if choice.Message.Content != "" {
			parts = append(parts, choice.Message.Content)
		}
	}
	return strings.Join(parts, "\n")
}
