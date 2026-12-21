package rl_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/features/rl"
)

// TestLineCodecRoundTripAndRejections verifies versioned JSONL round-trips and rejects malformed or invalid lines.
// - episode, decision, attempt and observation lines round-trip through MarshalLine and ParseLine
// - self-contained decision and attempt fields preserve input events, sampling, tools, messages and response
// - missing schema, unknown schema, legacy capture shapes, kind mismatches and missing declarations fail by named error
func TestLineCodecRoundTripAndRejections(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	temp := 0.25
	maxTokens := 256
	thinking := true
	effort := "high"
	sampling := &rl.SamplingSnapshot{
		Temperature:     &temp,
		MaxTokens:       &maxTokens,
		ThinkingEnabled: &thinking,
		ReasoningEffort: &effort,
		Stop:            []string{"END"},
	}
	tools := []rl.ToolSummary{{
		Name:        "lookup",
		Description: "lookup fact",
		InputSchema: json.RawMessage(`{"type":"object"}`),
	}}
	messages := []model.Message{{Role: model.RoleUser, Content: "hello"}}
	inputEvents := []event.EventID{"evt-1", "evt-2"}

	cases := []struct {
		name string
		line rl.Line
	}{
		{
			name: "episode",
			line: rl.NewEpisodeLine(rl.EpisodeRecord{
				ID:        "ep-1",
				ParentID:  "ep-root",
				RootID:    "ep-root",
				Sessions:  []event.SessionID{"s-1"},
				Lineage:   rl.LineageKnown,
				Timestamp: now,
			}),
		},
		{
			name: "decision",
			line: rl.NewDecisionLine(rl.DecisionRecord{
				ID:            "dec-1",
				InvocationID:  "inv-1",
				EpisodeID:     "ep-1",
				AgentID:       "bot",
				SessionID:     "s-1",
				InputEvents:   inputEvents,
				Model:         "model-a",
				ModelVersion:  "model-a-v1",
				PromptVersion: "pv-1",
				Tools:         tools,
				Sampling:      sampling,
				Messages:      messages,
				ModelView: rl.ModelViewRef{
					Model:         "model-a",
					ModelVersion:  "model-a-v1",
					PromptVersion: "pv-1",
					VisibleTools:  []rl.VersionedName{{Name: "lookup"}},
				},
				Timestamp: now,
			}),
		},
		{
			name: "attempt",
			line: rl.NewAttemptLine(rl.AttemptRecord{
				ID:            "att-1",
				DecisionID:    "dec-1",
				InvocationID:  "inv-1",
				EpisodeID:     "ep-1",
				AgentID:       "bot",
				SessionID:     "s-1",
				InputEvents:   inputEvents,
				Model:         "model-a",
				ModelVersion:  "model-a-v1",
				PromptVersion: "pv-1",
				Tools:         tools,
				Sampling:      sampling,
				Messages:      messages,
				Response: model.Response{
					Model: "model-a-v1",
					Choices: []model.Choice{{
						Message: model.Message{Role: model.RoleAssistant, Content: "world"},
					}},
				},
				Terminal:       model.KindCompleted,
				Usage:          model.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
				Logprobs:       rl.LogprobsUnsupported,
				LogprobsSource: "provider:declared-none",
				LatencyMS:      42,
				Timestamp:      now,
			}),
		},
		{
			name: "observation",
			line: rl.NewObservationLine(rl.ChainObservationRecord{
				Scope:         event.Address{AgentID: "bot", SessionID: "s-1"},
				EventID:       "evt-2",
				Seq:           7,
				Type:          event.TypeAgentOutput,
				AgentID:       "bot",
				SessionID:     "s-1",
				DecisionID:    "dec-1",
				PromptVersion: "pv-1",
				ToolOrder:     1,
				CallID:        "call-1",
				ToolName:      "lookup",
				PayloadSHA256: "abc123",
				Timestamp:     now,
			}),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := rl.MarshalLine(tc.line)
			if err != nil {
				t.Fatalf("MarshalLine(%s): %v", tc.name, err)
			}
			got, err := rl.ParseLine(raw)
			if err != nil {
				t.Fatalf("ParseLine(%s): %v", tc.name, err)
			}
			if !reflect.DeepEqual(got, tc.line) {
				t.Fatalf("round-trip mismatch for %s:\ngot:  %+v\nwant: %+v", tc.name, got, tc.line)
			}
		})
	}

	t.Run("rejections", func(t *testing.T) {
		rejects := []struct {
			name string
			raw  string
			want error
		}{
			{
				name: "missing schema",
				raw:  `{"kind":"decision","decision":{"decision_id":"d1"}}`,
				want: rl.ErrSchemaMissing,
			},
			{
				name: "unknown schema",
				raw:  `{"schema":"tagent.record.v99","kind":"decision","decision":{"decision_id":"d1"}}`,
				want: rl.ErrSchemaUnknown,
			},
			{
				name: "legacy schema line",
				raw:  `{"schema_version":2,"call_id":"c1"}`,
				want: rl.ErrLegacySchemaLine,
			},
			{
				name: "schema misuse over legacy fields",
				raw:  `{"schema":"tagent.record.v1","call_id":"c1","kind":"decision"}`,
				want: rl.ErrSchemaMisuse,
			},
			{
				name: "kind mismatch",
				raw:  `{"schema":"tagent.record.v1","kind":"attempt","decision":{"decision_id":"d1"}}`,
				want: rl.ErrLineShape,
			},
			{
				name: "unsupported logprobs without source",
				raw:  `{"schema":"tagent.record.v1","kind":"attempt","attempt":{"attempt_id":"a1","decision_id":"d1","logprobs":"unsupported"}}`,
				want: rl.ErrLogprobsSourceMissing,
			},
			{
				name: "observation without decision id",
				raw:  `{"schema":"tagent.record.v1","kind":"observation","observation":{"event_id":"e1","tool_order":0}}`,
				want: rl.ErrObservationDecisionMissing,
			},
		}
		for _, tc := range rejects {
			if _, err := rl.ParseLine([]byte(tc.raw)); !errors.Is(err, tc.want) {
				t.Fatalf("%s: ParseLine err = %v, want %v", tc.name, err, tc.want)
			}
		}
		if _, err := rl.MarshalLine(rl.NewAttemptLine(rl.AttemptRecord{
			ID:         "a1",
			DecisionID: "d1",
			Logprobs:   rl.LogprobsUnsupported,
		})); !errors.Is(err, rl.ErrLogprobsSourceMissing) {
			t.Fatalf("MarshalLine unsupported without source err = %v, want ErrLogprobsSourceMissing", err)
		}
		if _, err := rl.MarshalLine(rl.NewObservationLine(rl.ChainObservationRecord{EventID: "e1"})); !errors.Is(err, rl.ErrObservationDecisionMissing) {
			t.Fatalf("MarshalLine observation without decision err = %v, want ErrObservationDecisionMissing", err)
		}
	})
}
