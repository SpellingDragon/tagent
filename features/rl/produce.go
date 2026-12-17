package rl

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
)

// Recorder is the face one production point writes its versioned records
// through. The three methods cover the three record kinds, one call per record
// written at the point that record actually originates.
//
// The recorder face holds four rules: each record is written at the point that
// record actually originates; a record it cannot accept is reported as an error;
// the fields of a record it persists or projects stay as observed; and a record
// it could not accept is never dropped without reporting it.
//
// - The production face of the versioned records: one episode boundary, one model decision, one observable model attempt each write their record through this face, exactly as the production point observed them.
// - A production point records what it observed and derives nothing: the terminal comes from the single model reduction, the response is the native response the attempt saw, and no record here re-classifies a state of its own.
// - A recorder error never reaches the model decision: recording is observation, not execution.
// - The telemetry observation sink shares only the word: it consumes committed events, while this face writes remembered records.
type Recorder interface {
	// RecordEpisode writes the episode record of one business process at the
	// point that process starts.
	RecordEpisode(ctx context.Context, record EpisodeRecord) error
	// RecordDecision writes the decision record of one model decision at the
	// point that decision produced its terminal.
	RecordDecision(ctx context.Context, record DecisionRecord) error
	// RecordAttempt writes the attempt record of one observable model attempt at
	// the point that attempt produced its response.
	RecordAttempt(ctx context.Context, record AttemptRecord) error
}

// LogprobsStateOf reports how the logprobs of one observed response are known:
// logprobs the response actually returned stand present, and a response that
// returned none stands unknown with no source, because a plain absence of
// logprobs is never reported as a provider declaration of unsupported. A
// LogprobsUnsupported state rests on a declaration the caller names and is
// never derived here.
func LogprobsStateOf(resp *model.Response) (LogprobsState, string) {
	if resp == nil {
		return LogprobsUnknown, ""
	}
	for _, choice := range resp.Choices {
		if choice.Logprobs != nil {
			return LogprobsPresent, ""
		}
	}
	return LogprobsUnknown, ""
}

// ErrLogprobsSourceMissing reports an attempt carrying a LogprobsUnsupported
// state with no declaration named: an unsupported state rests on a provider
// declaration and is never written or read without naming it.
var ErrLogprobsSourceMissing = errors.New("rl: the logprobs unsupported state carries no declaration source")

// ErrAnnexIdentityMissing reports an annex line carrying no sample identity: an
// annex joins on the attempt and the bench task together, so a line without
// either is refused rather than written as an annex no sample aggregates from.
var ErrAnnexIdentityMissing = errors.New("rl: the annex record carries no sample identity")

// ValidateAttempt reports whether one attempt record may be written and read
// back. It holds exactly one rule: a LogprobsUnsupported state is valid only
// beside the declaration it rests on. A present state rests on the values the
// response returned and needs no source, and an unknown state is never forced
// into either of the other two.
func ValidateAttempt(record AttemptRecord) error {
	if record.Logprobs == LogprobsUnsupported && record.LogprobsSource == "" {
		return ErrLogprobsSourceMissing
	}
	return nil
}

// ValidateAnnex reports whether one annex record may be written and read back.
// It holds exactly one rule: the sample identity is the attempt and the bench
// task together, so an annex carrying neither, or only one of them, is refused.
// The verdict is data: an unrated record is a valid annex that says no verdict
// exists, and this rule never invents one.
func ValidateAnnex(record AnnexRecord) error {
	if record.AttemptID == "" || record.TaskID == "" {
		return fmt.Errorf("%w: attempt %q, bench task %q", ErrAnnexIdentityMissing, record.AttemptID, record.TaskID)
	}
	return nil
}

// AttemptOf is the single observation face of one observable model attempt:
// the record of what the reduction actually produced. The terminal is the Kind
// the model reduction derived — it is never re-derived here — the response is
// the native response body the attempt observed, and the logprobs state is read
// from that body through LogprobsStateOf so a value the response never returned
// is never reported as present.
//
// The model version is read from the response's serving identity: a response
// naming no version identity is recorded unversioned.
func AttemptOf(id event.AttemptID, decisionID event.DecisionID, episodeID event.EpisodeID, outcome model.Outcome) AttemptRecord {
	logprobs, source := LogprobsStateOf(outcome.Body)
	response := model.Response{}
	modelVersion := ""
	if outcome.Body != nil {
		response = *outcome.Body
	}
	return AttemptRecord{
		Schema:         SchemaCurrent,
		ID:             id,
		DecisionID:     decisionID,
		EpisodeID:      episodeID,
		ModelVersion:   modelVersion,
		Response:       response,
		Terminal:       outcome.Kind,
		Usage:          outcome.Usage,
		Error:          AttemptError(outcome),
		Logprobs:       logprobs,
		LogprobsSource: source,
		Timestamp:      time.Now(),
	}
}

// AttemptError reports the error text one observed attempt carries: the same
// cause the reduction reports, read through the one accessor every face shares
// so the attempt record and the observation line can never name two causes for
// one request. It is empty for an attempt that observed no error, and it reports
// what was observed without judging a terminal.
func AttemptError(outcome model.Outcome) string {
	if cause := outcome.Cause(); cause != nil {
		return cause.Error()
	}
	return ""
}
