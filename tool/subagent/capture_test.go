package subagent

import (
	"context"
	"errors"
	"testing"

	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/runtime/agent"
)

// TestCaptureWrapsEveryDelegateModelCall wraps every delegated model call with one decision view and attempt.
func TestCaptureWrapsEveryDelegateModelCall(t *testing.T) {
	ctx := context.Background()
	provider := newC8ScriptModel("model-reviewer",
		func(model.Request) model.Message { return model.Message{Role: model.RoleAssistant, Content: "first"} },
		func(model.Request) model.Message { return model.Message{Role: model.RoleAssistant, Content: "second"} },
	)
	capture := &recordingCapture{}
	builder := Builder{
		Model:   func(context.Context, string) (model.Model, error) { return provider, nil },
		Capture: capture,
	}
	bound, err := builder.Bind(ctx, &Assembly{Definition: Definition{Name: "reviewer", Model: "model-reviewer"}})
	if err != nil {
		t.Fatalf("bind with a capture = %v", err)
	}
	for i := 0; i < 2; i++ {
		request := &model.Request{}
		stream, err := bound.Model.GenerateContent(ctx, request)
		if err != nil {
			t.Fatalf("call %d through the captured model: %v", i, err)
		}
		drainStream(t, stream)
	}
	capture.mu.Lock()
	snapshots := append([]string(nil), snapshotsOf(capture)...)
	records := append([]string(nil), recordsOf(capture)...)
	capture.mu.Unlock()
	if len(snapshots) != 2 || len(records) != 2 {
		t.Fatalf("snapshots=%d records=%d, want one of each per model call", len(snapshots), len(records))
	}
	for i := range records {
		if records[i] != "attempt-"+snapshots[i] {
			t.Fatalf("record %d = %q, want the attempt of decision %q", i, records[i], snapshots[i])
		}
	}
	if snapshots[0] == snapshots[1] {
		t.Fatalf("two calls shared the decision %q, want distinct decisions", snapshots[0])
	}
}

// snapshotsOf renders the recorded decision identities as strings.
func snapshotsOf(c *recordingCapture) []string {
	out := make([]string, 0, len(c.snapshots))
	for _, id := range c.snapshots {
		out = append(out, string(id))
	}
	return out
}

// recordsOf renders the recorded attempt identities as strings.
func recordsOf(c *recordingCapture) []string {
	out := make([]string, 0, len(c.records))
	for _, id := range c.records {
		out = append(out, string(id))
	}
	return out
}

// iterOnlyModel implements only the iterator model path, so the captured
// wrapper is checked to preserve the iterator capability of the wrapped model.
type iterOnlyModel struct {
	name    string
	answers []string
}

// GenerateContent refuses the channel path, which this model does not carry.
func (m *iterOnlyModel) GenerateContent(context.Context, *model.Request) (<-chan *model.Response, error) {
	return nil, errors.New("the iterator model carries no channel stream")
}

// Info reports the model descriptor.
func (m *iterOnlyModel) Info() model.Info { return model.Info{Name: m.name} }

// GenerateContentIter yields the scripted answers one by one.
func (m *iterOnlyModel) GenerateContentIter(_ context.Context, _ *model.Request) (model.Seq[*model.Response], error) {
	return func(yield func(*model.Response) bool) {
		for _, answer := range m.answers {
			if !yield(&model.Response{Done: true, Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: answer}}}}) {
				return
			}
		}
	}, nil
}

// TestCapturePreservesTheIteratorModel keeps the iterating model capability and records every yielded attempt.
func TestCapturePreservesTheIteratorModel(t *testing.T) {
	ctx := context.Background()
	capture := &recordingCapture{}
	inner := &iterOnlyModel{name: "model-iter", answers: []string{"iterated answer"}}
	captured := withCapture(inner, "worker", capture)
	iterator, ok := captured.(model.IterModel)
	if !ok {
		t.Fatal("the captured iterator model lost its iterating capability")
	}
	seq, err := iterator.GenerateContentIter(ctx, &model.Request{})
	if err != nil {
		t.Fatalf("iterate through the captured model: %v", err)
	}
	seen := 0
	seq(func(response *model.Response) bool {
		if response != nil && len(response.Choices) == 1 && response.Choices[0].Message.Content == "iterated answer" {
			seen++
		}
		return true
	})
	if seen != 1 {
		t.Fatalf("yielded %d answers, want the one scripted answer relayed unchanged", seen)
	}
	if got := capture.recordCount(); got != 1 {
		t.Fatalf("capture records = %d, want 1 attempt for the iterated call", got)
	}
	var _ agent.Capture = capture
}
