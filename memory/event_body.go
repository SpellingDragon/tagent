// The body schema one committed event carries through the single-layer fact
// store: the canonical identity and every field the event itself carries — the
// metadata projection, the native payload and the lineage identifiers — and
// the owner and format the reference beside it is registered under. The
// light fields a query filters and matches on are not stored beside those: the
// summary is read out of the metadata projection and the content out of the
// native payload when the record is built, so no field of a committed event is
// held twice and no second copy of it can drift from the event it names. A
// stored body is self-describing: it decodes back into the query record, the
// recall reference and the very event that committed, so a committed body
// becomes queryable and readable without a second registry and a fact restored
// across a restart keeps every field it committed with. One body format exists:
// bytes an earlier writer committed under another identity field carry no
// identity under this schema and are refused by name, because that state is
// rebuilt cold instead of migrated. The original text behind the event is the
// content of this body: the FactStore keeps the payload digest in the frame
// header beside these very bytes, so no copy of the text is stored beside the
// event that already carries it.
package memory

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"trpc.group/trpc-go/trpc-agent-go/model"
)

// EventBody is the body schema of one committed event: the fields a query
// filters and orders on together with the reference scope the recall of the
// event runs under.
type EventBody struct {
	// Key is the canonical identity of the event, in its hex form.
	Key event.EventID `json:"key"`
	// Type is the frozen event type of the event.
	Type string `json:"type"`
	// Timestamp is the event time in Unix milliseconds.
	Timestamp int64 `json:"timestamp"`
	// Owner is the address the reference of the body is registered for.
	Owner event.Address `json:"owner"`
	// Format is the original format the reference is registered in.
	Format string `json:"format"`

	// Meta carries the metadata projection the event committed with: every
	// entry kept whole, so a restored fact reads its summary, its trigger
	// source and its audit entries exactly as it committed them.
	Meta map[string]string `json:"meta,omitempty"`
	// Message is the native model payload the event carries, kept whole: the
	// role, the content, the tool calls and the reasoning a fact commits with
	// are what it says, and no projection of them stands for them.
	Message model.Message `json:"message"`
	// Source is the address the event came from.
	Source event.Address `json:"source"`
	// Target is the address the event is delivered to.
	Target event.Address `json:"target"`
	// InvocationID is the responsibility range the event is scoped to.
	InvocationID event.InvocationID `json:"invocation_id,omitempty"`
	// TaskID is the task the event belongs to.
	TaskID event.TaskID `json:"task_id,omitempty"`
	// InstanceID is the runtime instance the event belongs to.
	InstanceID event.InstanceID `json:"instance_id,omitempty"`
	// EpisodeID is the application level episode the event belongs to.
	EpisodeID event.EpisodeID `json:"episode_id,omitempty"`
	// DecisionID is the model decision the event is scoped to.
	DecisionID event.DecisionID `json:"decision_id,omitempty"`
	// AttemptID is the model attempt the event is scoped to.
	AttemptID event.AttemptID `json:"attempt_id,omitempty"`
	// CallID is the native provider call identifier the event records.
	CallID string `json:"call_id,omitempty"`
	// ApprovalID is the approval ticket identity of the call the event records.
	ApprovalID string `json:"approval_id,omitempty"`
}

// ErrEventBody reports a committed body that does not decode under the body
// schema, so no query record and no reference can be derived from its bytes.
var ErrEventBody = errors.New("memory: event body does not decode under the body schema")

// ErrBodyKeyMismatch reports a committed body whose canonical key disagrees
// with the key it is stored under, so the body cannot stand for that event.
var ErrBodyKeyMismatch = errors.New("memory: event body key disagrees with the stored event key")

// BodyFromEvent derives the body of one event: its canonical key, frozen type,
// its event time on the millisecond axis, the whole metadata projection, native
// payload and lineage identifiers the event carries, and the owner and format
// the reference beside it is registered under. Nothing the event already
// carries is copied into a light field of its own, so the body keeps one copy
// of every field and the record of a query derives the rest. An event carrying
// no key is refused by name.
func BodyFromEvent(ev event.Event, format string) (EventBody, error) {
	if ev.Key == "" {
		return EventBody{}, durable.ErrEventKeyRequired
	}
	meta := make(map[string]string, len(ev.Meta))
	for key, value := range ev.Meta {
		meta[key] = value
	}
	return EventBody{
		Key:          ev.Key,
		Type:         ev.Type,
		Timestamp:    ev.Timestamp.UnixMilli(),
		Owner:        ev.Owner,
		Format:       format,
		Meta:         meta,
		Message:      ev.Message,
		Source:       ev.Source,
		Target:       ev.Target,
		InvocationID: ev.InvocationID,
		TaskID:       ev.TaskID,
		InstanceID:   ev.InstanceID,
		EpisodeID:    ev.EpisodeID,
		DecisionID:   ev.DecisionID,
		AttemptID:    ev.AttemptID,
		CallID:       ev.CallID,
		ApprovalID:   ev.ApprovalID,
	}, nil
}

// Encode returns the committed bytes of the body under the body schema.
func (b EventBody) Encode() ([]byte, error) {
	return json.Marshal(b)
}

// DecodeEventBody decodes one committed body under the body schema, or names
// the refusal for bytes that carry no body of this schema.
//
// One body format exists, and the shape of it is decided by the keys the bytes
// carry, never by the values a decode leaves behind. Bytes an earlier writer
// committed spell their identity as event_key beside event_type and
// event_summary, which is no identity under this schema: they are refused by
// name so an event key can never be invented from the bytes beside it. Bytes of
// the same earlier writer's other shape carry key, content and summary instead,
// and are refused by the same rule at the other end: a body whose top level
// carries no message key is not this schema and is refused by name, so its
// content is refused rather than decoded into an empty payload beside a key
// that reads back as if it committed nothing. The judgment is made on the raw
// top-level keys because the message field of this schema has no way to say
// "absent": an audit fact that commits an empty message is a legal body and its
// zero value is the very thing the bytes of the older shape would decode to, so
// a zero-value judgment would refuse a fact this schema holds. Such state is not
// migrated — a store holding it is rebuilt cold (the kv.json precedent), so the
// refusal names the bytes that must be dropped rather than standing in for a
// migration path.
func DecodeEventBody(body []byte) (EventBody, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return EventBody{}, fmt.Errorf("%w: %w", ErrEventBody, err)
	}
	var decoded EventBody
	if err := json.Unmarshal(body, &decoded); err != nil {
		return EventBody{}, fmt.Errorf("%w: %w", ErrEventBody, err)
	}
	if decoded.Key == "" {
		return EventBody{}, fmt.Errorf("%w: the body carries no event key", ErrEventBody)
	}
	if _, carried := fields["message"]; !carried {
		return EventBody{}, fmt.Errorf("%w: the body is not this schema: it carries no message", ErrEventBody)
	}
	return decoded, nil
}

// Ref returns the reference of the body: the key it names and the owner and
// format its reference is registered under. The single-layer FactStore records
// the payload digest over the bytes it stores, so a derived reference carries
// no completeness claim of its own.
func (b EventBody) Ref() ledger.OriginalRef {
	return ledger.OriginalRef{Key: b.Key, Owner: b.Owner, Format: b.Format}
}

// Event restores the very event the body carries: every field it committed
// with — the whole metadata projection, the native payload and the lineage
// identifiers — read back exactly as it stands. Nothing is backfilled into it:
// the body keeps no light field beside the event, so the summary stays the one
// entry of the metadata projection and the content the one text of the native
// payload, and a field the bytes never carried stays empty instead of an
// invented one.
func (b EventBody) Event() event.Event {
	meta := make(map[string]string, len(b.Meta))
	for key, value := range b.Meta {
		meta[key] = value
	}
	return event.Event{
		Key:          b.Key,
		Type:         b.Type,
		Timestamp:    time.UnixMilli(b.Timestamp),
		Meta:         meta,
		Message:      b.Message,
		Owner:        b.Owner,
		Source:       b.Source,
		Target:       b.Target,
		InvocationID: b.InvocationID,
		TaskID:       b.TaskID,
		InstanceID:   b.InstanceID,
		EpisodeID:    b.EpisodeID,
		DecisionID:   b.DecisionID,
		AttemptID:    b.AttemptID,
		CallID:       b.CallID,
		ApprovalID:   b.ApprovalID,
	}
}
