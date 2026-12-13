// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
package compress

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
)

// ErrNoSummaryModel reports a band summary asked of a session whose agent holds no model.
var ErrNoSummaryModel = errors.New("assembly: the session names no model for a band summary")

// BandSummaryInstruction returns the system prompt prefix for semantic oldest-band compression.
func BandSummaryInstruction() string {
	return "Compress the task-turn reads below into one summary. " +
		"Keep every line's leading [MM-DD HH:MM|gen:...] anchor exactly as it stands and shorten only the text after it. " +
		"Keep the decisions, the results and anything still open; drop repetition and step-by-step detail. " +
		"Answer with the summary lines only."
}

// BandSummaryRequest constructs the model request asking for a semantic gist over mechanical band reads.
func BandSummaryRequest(material string) *model.Request {
	return &model.Request{
		Messages: []model.Message{{
			Role:    model.RoleUser,
			Content: BandSummaryInstruction() + "\n\n" + material,
		}},
	}
}

// SummarizeBand asks the addressed agent model resolved by resolveModel for one semantic summary of material.
func SummarizeBand(
	ctx context.Context,
	addr event.Address,
	material string,
	resolveModel func(event.AgentID) (model.Model, bool),
) (string, error) {
	if resolveModel == nil || addr.SessionID == "" || strings.TrimSpace(material) == "" {
		return "", ErrNoSummaryModel
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	serving, ok := resolveModel(addr.AgentID)
	if !ok || serving == nil {
		return "", ErrNoSummaryModel
	}
	stream, err := serving.GenerateContent(ctx, BandSummaryRequest(material))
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

// modelTextOf extracts the concatenated choice content from one reduced model outcome.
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
