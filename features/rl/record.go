// Package rl is the training observation surface of the runtime: it declares the
// versioned records emitted through the three plugin hooks, the episode and
// dependency vocabulary those records split on, and the open streaming Sink port
// backed by a single append-only JSONL file.
//
// Record identities come from the event package, the observed response is the
// native model response, and no type here derives a second identity or owns a
// generation directory state machine.
package rl

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
)

// SchemaVersion names the record schema a line was written with. A reader selects
// its parse path from this value, and a version it does not recognise is reported
// as an unknown version rather than read under a known one.
type SchemaVersion string

const (
	// SchemaCurrent is the record schema version this package writes: the
	// versioned episode, decision, attempt and observation records.
	SchemaCurrent SchemaVersion = "tagent.record.v1"
	// SchemaLegacyV2 names the legacy capture v2 record schema.
	SchemaLegacyV2 SchemaVersion = "capture.v2"
	// SchemaLegacyV1 names the legacy v1 trajectory dump schema.
	SchemaLegacyV1 SchemaVersion = "trajectory.v1"
	// SchemaUnknown names a line whose schema version is not recognised.
	SchemaUnknown SchemaVersion = "unknown"
)

// Lineage states how certain a record's lineage is.
type Lineage int

const (
	// LineageUnknown is the zero value: the record's origin could not be read.
	LineageUnknown Lineage = iota
	// LineageKnown is a lineage read from the application's own episode boundary.
	LineageKnown
)

var lineageNames = map[Lineage]string{
	LineageUnknown: "unknown",
	LineageKnown:   "known",
}

// MarshalJSON writes one lineage as its explicit wire name.
func (l Lineage) MarshalJSON() ([]byte, error) {
	name, ok := lineageNames[l]
	if !ok {
		return nil, errUnknownState("lineage", int(l))
	}
	return json.Marshal(name)
}

// UnmarshalJSON reads one lineage from its explicit wire name.
func (l *Lineage) UnmarshalJSON(data []byte) error {
	var name string
	if err := json.Unmarshal(data, &name); err != nil {
		return err
	}
	for state, known := range lineageNames {
		if known == name {
			*l = state
			return nil
		}
	}
	return errUnknownState("lineage", name)
}

// LogprobsState states how the logprobs of one attempt are known.
type LogprobsState int

const (
	// LogprobsUnknown is the zero value: no returned logprobs and no provider
	// declaration were observed for the attempt.
	LogprobsUnknown LogprobsState = iota
	// LogprobsPresent marks logprobs the response actually returned.
	LogprobsPresent
	// LogprobsUnsupported marks a provider that declared the logprobs capability
	// unsupported; LogprobsSource names that declaration.
	LogprobsUnsupported
)

var logprobsNames = map[LogprobsState]string{
	LogprobsUnknown:     "unknown",
	LogprobsPresent:     "present",
	LogprobsUnsupported: "unsupported",
}

// MarshalJSON writes one logprobs state as its explicit wire name.
func (s LogprobsState) MarshalJSON() ([]byte, error) {
	name, ok := logprobsNames[s]
	if !ok {
		return nil, errUnknownState("logprobs state", int(s))
	}
	return json.Marshal(name)
}

// UnmarshalJSON reads one logprobs state from its explicit wire name.
func (s *LogprobsState) UnmarshalJSON(data []byte) error {
	var name string
	if err := json.Unmarshal(data, &name); err != nil {
		return err
	}
	for state, known := range logprobsNames {
		if known == name {
			*s = state
			return nil
		}
	}
	return errUnknownState("logprobs state", name)
}

func errUnknownState(what string, got any) error {
	return fmt.Errorf("rl: unknown %s %v", what, got)
}

// VersionedName names one member of a request's visible set together with its
// optional definition version.
type VersionedName struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// ToolSummary carries one visible tool declaration name, description and input
// schema snapshot captured before the model call starts.
type ToolSummary struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
}

// SamplingSnapshot carries the effective generation parameters captured from a
// model request before dispatch.
type SamplingSnapshot struct {
	MaxTokens        *int     `json:"max_tokens,omitempty"`
	Temperature      *float64 `json:"temperature,omitempty"`
	TopP             *float64 `json:"top_p,omitempty"`
	Stream           bool     `json:"stream,omitempty"`
	Stop             []string `json:"stop,omitempty"`
	PresencePenalty  *float64 `json:"presence_penalty,omitempty"`
	FrequencyPenalty *float64 `json:"frequency_penalty,omitempty"`
	Logprobs         *bool    `json:"logprobs,omitempty"`
	TopLogprobs      *int     `json:"top_logprobs,omitempty"`
	ReasoningEffort  *string  `json:"reasoning_effort,omitempty"`
	ThinkingEnabled  *bool    `json:"thinking_enabled,omitempty"`
	ThinkingTokens   *int     `json:"thinking_tokens,omitempty"`
	ThinkingLevel    *string  `json:"thinking_level,omitempty"`
}

// ModelViewRef summarizes the model view metadata a decision ran against.
type ModelViewRef struct {
	Model         string          `json:"model,omitempty"`
	ModelVersion  string          `json:"model_version,omitempty"`
	PromptVersion string          `json:"prompt_version,omitempty"`
	VisibleTools  []VersionedName `json:"visible_tools,omitempty"`
	VisibleSkills []VersionedName `json:"visible_skills,omitempty"`
}

// EpisodeRecord is one business process as data: its lineage, its parent and the
// dependencies that decide which records may be split apart from it.
type EpisodeRecord struct {
	Schema    SchemaVersion       `json:"schema"`
	ID        event.EpisodeID     `json:"episode_id"`
	ParentID  event.EpisodeID     `json:"parent_id,omitempty"`
	RootID    event.EpisodeID     `json:"root_id,omitempty"`
	Ancestors []event.EpisodeID   `json:"ancestors,omitempty"`
	Sessions  []event.SessionID   `json:"sessions,omitempty"`
	DependsOn []EpisodeDependency `json:"depends_on,omitempty"`
	Lineage   Lineage             `json:"lineage"`
	Timestamp time.Time           `json:"timestamp"`
}

// DecisionRecord is one self-contained model decision record aligned with its
// pre-request context, input event IDs, effective sampling configuration and
// ordered tool declarations.
type DecisionRecord struct {
	Schema        SchemaVersion      `json:"schema"`
	ID            event.DecisionID   `json:"decision_id"`
	InvocationID  event.InvocationID `json:"invocation_id,omitempty"`
	EpisodeID     event.EpisodeID    `json:"episode_id,omitempty"`
	AgentID       event.AgentID      `json:"agent_id,omitempty"`
	SessionID     event.SessionID    `json:"session_id,omitempty"`
	InputEvents   []event.EventID    `json:"input_events,omitempty"`
	Model         string             `json:"model,omitempty"`
	ModelVersion  string             `json:"model_version,omitempty"`
	PromptVersion string             `json:"prompt_version,omitempty"`
	Tools         []ToolSummary      `json:"tools,omitempty"`
	Sampling      *SamplingSnapshot  `json:"sampling,omitempty"`
	Messages      []model.Message    `json:"messages,omitempty"`
	ModelView     ModelViewRef       `json:"model_view"`
	Timestamp     time.Time          `json:"timestamp"`
}

// AttemptRecord is one self-contained observable model attempt record carrying
// the aligned request view, effective sampling parameters, native model response,
// terminal kind and token usage.
type AttemptRecord struct {
	Schema         SchemaVersion      `json:"schema"`
	ID             event.AttemptID    `json:"attempt_id"`
	DecisionID     event.DecisionID   `json:"decision_id"`
	InvocationID   event.InvocationID `json:"invocation_id,omitempty"`
	EpisodeID      event.EpisodeID    `json:"episode_id,omitempty"`
	AgentID        event.AgentID      `json:"agent_id,omitempty"`
	SessionID      event.SessionID    `json:"session_id,omitempty"`
	InputEvents    []event.EventID    `json:"input_events,omitempty"`
	Model          string             `json:"model,omitempty"`
	ModelVersion   string             `json:"model_version,omitempty"`
	PromptVersion  string             `json:"prompt_version,omitempty"`
	Tools          []ToolSummary      `json:"tools,omitempty"`
	Sampling       *SamplingSnapshot  `json:"sampling,omitempty"`
	Messages       []model.Message    `json:"messages,omitempty"`
	Response       model.Response     `json:"response"`
	Terminal       model.Kind         `json:"terminal"`
	Usage          model.Usage        `json:"usage"`
	Error          string             `json:"error,omitempty"`
	Logprobs       LogprobsState      `json:"logprobs"`
	LogprobsSource string             `json:"logprobs_source,omitempty"`
	LatencyMS      int64              `json:"latency_ms,omitempty"`
	Timestamp      time.Time          `json:"timestamp"`
}

// ChainObservationRecord is one committed chain fact observed through the
// post-commit FactObserver with its decision provenance and digest.
type ChainObservationRecord struct {
	Schema        SchemaVersion    `json:"schema"`
	Scope         event.Address    `json:"scope,omitempty"`
	EventID       event.EventID    `json:"event_id,omitempty"`
	Seq           int64            `json:"seq,omitempty"`
	Type          string           `json:"type,omitempty"`
	AgentID       event.AgentID    `json:"agent_id,omitempty"`
	SessionID     event.SessionID  `json:"session_id,omitempty"`
	DecisionID    event.DecisionID `json:"decision_id"`
	PromptVersion string           `json:"prompt_version,omitempty"`
	ToolOrder     int              `json:"tool_order"`
	CallID        string           `json:"call_id,omitempty"`
	ToolName      string           `json:"tool_name,omitempty"`
	PayloadSHA256 string           `json:"payload_sha256,omitempty"`
	Timestamp     time.Time        `json:"timestamp"`
}
