package rl

import (
	"encoding/json"
	"errors"
	"fmt"
)

// RecordKind names which of the record kinds one line carries.
type RecordKind string

const (
	// RecordKindEpisode names a line carrying one EpisodeRecord.
	RecordKindEpisode RecordKind = "episode"
	// RecordKindDecision names a line carrying one DecisionRecord.
	RecordKindDecision RecordKind = "decision"
	// RecordKindAttempt names a line carrying one AttemptRecord.
	RecordKindAttempt RecordKind = "attempt"
	// RecordKindObservation names a line carrying one ChainObservationRecord.
	RecordKindObservation RecordKind = "observation"
)

// legacyMarkerFields are the top-level fields that belong to a legacy capture
// record and are rejected under the current schema parse path.
var legacyMarkerFields = []string{
	"schema_version",
	"capture_scope",
	"run_id",
	"call_id",
	"llm_call",
	"tool_calls",
	"tool_results",
	"missing_reasons",
	"binding_status",
}

// ErrSchemaMissing and the other named errors of the line codec name the exact
// reason a record line was refused.
var (
	// ErrSchemaMissing reports a line that carries no schema version at all.
	ErrSchemaMissing = errors.New("rl: the record line carries no schema version")
	// ErrSchemaUnknown reports a line whose schema version this package does not
	// recognise.
	ErrSchemaUnknown = errors.New("rl: the record line carries an unknown schema version")
	// ErrLegacySchemaLine reports a legacy line offered to the current parse path.
	ErrLegacySchemaLine = errors.New("rl: the record line carries a legacy schema")
	// ErrSchemaMisuse reports a line that declares the current schema while
	// carrying legacy capture fields.
	ErrSchemaMisuse = errors.New("rl: the record line declares the current schema over a legacy capture shape")
	// ErrLineShape reports a line whose kind and payload do not agree.
	ErrLineShape = errors.New("rl: the record line kind and payload do not agree")
	// ErrObservationDecisionMissing reports a chain observation that carries no
	// decision identity.
	ErrObservationDecisionMissing = errors.New("rl: the chain observation carries no decision identity")
)

// Line is one versioned record line carrying the schema version, record kind and
// exactly one record payload.
type Line struct {
	Schema      SchemaVersion   `json:"schema"`
	Kind        RecordKind      `json:"kind"`
	Episode     *EpisodeRecord  `json:"episode,omitempty"`
	Decision    *DecisionRecord `json:"decision,omitempty"`
	Attempt     *AttemptRecord  `json:"attempt,omitempty"`
	observation *ChainObservationRecord
}

type lineWire struct {
	Schema      SchemaVersion           `json:"schema"`
	Kind        RecordKind              `json:"kind"`
	Episode     *EpisodeRecord          `json:"episode,omitempty"`
	Decision    *DecisionRecord         `json:"decision,omitempty"`
	Attempt     *AttemptRecord          `json:"attempt,omitempty"`
	Observation *ChainObservationRecord `json:"observation,omitempty"`
}

// MarshalJSON encodes the line including its unexported observation payload.
func (l Line) MarshalJSON() ([]byte, error) {
	return json.Marshal(lineWire{
		Schema:      l.Schema,
		Kind:        l.Kind,
		Episode:     l.Episode,
		Decision:    l.Decision,
		Attempt:     l.Attempt,
		Observation: l.observation,
	})
}

// UnmarshalJSON decodes the line into its exported and unexported payloads.
func (l *Line) UnmarshalJSON(data []byte) error {
	var wire lineWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*l = Line{
		Schema:      wire.Schema,
		Kind:        wire.Kind,
		Episode:     wire.Episode,
		Decision:    wire.Decision,
		Attempt:     wire.Attempt,
		observation: wire.Observation,
	}
	return nil
}

// Observation reports the chain observation of an observation line, or nil for
// another record kind.
func (l Line) Observation() *ChainObservationRecord {
	return l.observation
}

// NewEpisodeLine builds a versioned episode line.
func NewEpisodeLine(record EpisodeRecord) Line {
	record.Schema = SchemaCurrent
	return Line{Schema: SchemaCurrent, Kind: RecordKindEpisode, Episode: &record}
}

// NewDecisionLine builds a versioned decision line.
func NewDecisionLine(record DecisionRecord) Line {
	record.Schema = SchemaCurrent
	return Line{Schema: SchemaCurrent, Kind: RecordKindDecision, Decision: &record}
}

// NewAttemptLine builds a versioned attempt line.
func NewAttemptLine(record AttemptRecord) Line {
	record.Schema = SchemaCurrent
	return Line{Schema: SchemaCurrent, Kind: RecordKindAttempt, Attempt: &record}
}

// NewObservationLine builds a versioned chain observation line.
func NewObservationLine(record ChainObservationRecord) Line {
	record.Schema = SchemaCurrent
	return Line{Schema: SchemaCurrent, Kind: RecordKindObservation, observation: &record}
}

// MarshalLine encodes one versioned record line after checking schema, kind and
// payload invariants.
func MarshalLine(line Line) ([]byte, error) {
	if line.Schema == "" {
		return nil, fmt.Errorf("%w: an empty schema is never written", ErrSchemaMissing)
	}
	if line.Schema != SchemaCurrent {
		return nil, fmt.Errorf("%w: %q is not the schema this package writes", ErrSchemaUnknown, line.Schema)
	}
	payloads := linePayloads(line)
	if payloads != 1 {
		return nil, fmt.Errorf("%w: a line carries exactly one record payload, this one carries %d", ErrLineShape, payloads)
	}
	switch {
	case line.Kind == RecordKindEpisode && line.Episode != nil,
		line.Kind == RecordKindDecision && line.Decision != nil,
		line.Kind == RecordKindAttempt && line.Attempt != nil,
		line.Kind == RecordKindObservation && line.observation != nil:
	default:
		return nil, fmt.Errorf("%w: kind %q", ErrLineShape, line.Kind)
	}
	if line.Attempt != nil {
		if err := ValidateAttempt(*line.Attempt); err != nil {
			return nil, err
		}
	}
	if line.observation != nil {
		if err := ValidateObservation(*line.observation); err != nil {
			return nil, err
		}
	}
	return json.Marshal(line)
}

// ParseLine decodes one versioned record line, rejecting missing, unknown and
// legacy schema shapes.
func ParseLine(data []byte) (Line, error) {
	var head map[string]json.RawMessage
	if err := json.Unmarshal(data, &head); err != nil {
		return Line{}, fmt.Errorf("%w: %v", ErrLineShape, err)
	}
	raw, hasSchema := head["schema"]
	if marker := legacyMarker(head); marker != "" {
		if hasSchema {
			return Line{}, fmt.Errorf("%w: it declares a schema while carrying legacy capture field %q", ErrSchemaMisuse, marker)
		}
		return Line{}, fmt.Errorf("%w: it carries legacy capture field %q", ErrLegacySchemaLine, marker)
	}
	if !hasSchema {
		return Line{}, ErrSchemaMissing
	}
	var schema SchemaVersion
	if err := json.Unmarshal(raw, &schema); err != nil || schema == "" {
		return Line{}, fmt.Errorf("%w: %s", ErrSchemaUnknown, raw)
	}
	if schema != SchemaCurrent {
		return Line{}, fmt.Errorf("%w: %q", ErrSchemaUnknown, schema)
	}
	var line Line
	if err := json.Unmarshal(data, &line); err != nil {
		return Line{}, fmt.Errorf("%w: %v", ErrLineShape, err)
	}
	payloads := linePayloads(line)
	if payloads != 1 {
		return Line{}, fmt.Errorf("%w: a line carries exactly one record payload, this one carries %d", ErrLineShape, payloads)
	}
	switch {
	case line.Kind == RecordKindEpisode && line.Episode != nil,
		line.Kind == RecordKindDecision && line.Decision != nil:
		return line, nil
	case line.Kind == RecordKindAttempt && line.Attempt != nil:
		if err := ValidateAttempt(*line.Attempt); err != nil {
			return Line{}, err
		}
		return line, nil
	case line.Kind == RecordKindObservation && line.observation != nil:
		if err := ValidateObservation(*line.observation); err != nil {
			return Line{}, err
		}
		return line, nil
	default:
		return Line{}, fmt.Errorf("%w: kind %q", ErrLineShape, line.Kind)
	}
}

// ValidateObservation reports whether a chain observation record carries the
// required decision identity.
func ValidateObservation(record ChainObservationRecord) error {
	if record.DecisionID == "" {
		return ErrObservationDecisionMissing
	}
	return nil
}

func linePayloads(line Line) int {
	payloads := 0
	for _, present := range []bool{line.Episode != nil, line.Decision != nil, line.Attempt != nil, line.observation != nil} {
		if present {
			payloads++
		}
	}
	return payloads
}

func legacyMarker(head map[string]json.RawMessage) string {
	for _, field := range legacyMarkerFields {
		if _, ok := head[field]; ok {
			return field
		}
	}
	return ""
}
