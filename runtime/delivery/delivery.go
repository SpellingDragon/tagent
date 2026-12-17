// Package delivery records outbound delivery obligations as committed facts,
// runs the unified delivery hook pipeline before a channel is called, and
// exposes a standard plugin stateful consumer and module for the runtime
// registry.
package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

const (
	// ConsumerName is the stateful consumer name the delivery ledger answers.
	ConsumerName = "delivery"
	// ModuleName is the plugin registry name the delivery module answers.
	ModuleName = "delivery"
	// CheckpointSliceName is the state slice key of the delivery consumer.
	CheckpointSliceName = ConsumerName
	// SettlementType is the committed fact type of delivery state transitions.
	SettlementType = "delivery.settlement"
	// RetryLimit is the default number of automatic redelivery attempts.
	RetryLimit = 3
	// BackoffUnit is the default base delay before the first redelivery attempt.
	BackoffUnit = time.Second
	// SettlementSummary prefixes the summary of every settlement fact.
	SettlementSummary = "delivery settlement"

	// StateOwed names an obligation declared before any terminal settlement.
	StateOwed = "owed"
	// StateHeld names the base prefix of obligations parked by a hook or retry.
	StateHeld = "held"
	// StateSent names an obligation whose outbound send and receipt landed.
	StateSent = "sent"
	// StateRefused names an obligation refused by an operator.
	StateRefused = "refused"
	// StateDenied names an obligation denied by the delivery pipeline.
	StateDenied = "denied"
	// StateHeadlessRetired names an obligation retired without a send.
	StateHeadlessRetired = "headless-retired"

	// ReasonApproval names a hold awaiting an approval decision.
	ReasonApproval = "approval"
	// ReasonRetrying names a hold scheduled for automatic redelivery.
	ReasonRetrying = "retrying"
	// ReasonRetryExhausted names a hold that spent its retry budget.
	ReasonRetryExhausted = "retry-exhausted"
	// ReasonUnknown names a hold with an unclassified cause.
	ReasonUnknown = "unknown"

	// OutcomeSent reports an obligation delivered to the outbound channel.
	OutcomeSent = 0
	// OutcomeHeld reports an obligation parked for approval or redelivery.
	OutcomeHeld = 1
	// OutcomeRefused reports an obligation blocked without a send.
	OutcomeRefused = 2

	// MetaIdentity stores the obligation identity on a settlement fact header.
	MetaIdentity = event.MetaPrefix + "delivery_identity"
	// MetaState stores the state token on a settlement fact header.
	MetaState = event.MetaPrefix + "delivery_state"
	// MetaReason stores the hold or denial reason on a settlement fact header.
	MetaReason = event.MetaPrefix + "delivery_reason"
	// MetaTargetAgent stores the target agent id on a settlement fact header.
	MetaTargetAgent = event.MetaPrefix + "delivery_target_agent"
	// MetaTargetSession stores the target session id on a settlement fact header.
	MetaTargetSession = event.MetaPrefix + "delivery_target_session"
)

var (
	// ErrDeliveryNotFound reports a lookup naming no known obligation.
	ErrDeliveryNotFound = errors.New("delivery: no obligation names that identity")
	// ErrCorruptRecord reports a settlement fact body that cannot be decoded.
	ErrCorruptRecord = errors.New("delivery: corrupt settlement fact")
	// ErrCorruptSnapshot reports a snapshot payload that cannot be restored.
	ErrCorruptSnapshot = errors.New("delivery: corrupt snapshot payload")
	// ErrInvalidParams reports module parameters outside the declared fields.
	ErrInvalidParams = errors.New("delivery: invalid module params")
	// ErrNoStore reports a module built without a fact store.
	ErrNoStore = errors.New("delivery: no fact store is attached")
	// ErrNoSender reports a module built without an outbound sender.
	ErrNoSender = errors.New("delivery: no outbound sender is attached")
	// ErrUnexpectedFact reports a record whose type is not a settlement fact.
	ErrUnexpectedFact = errors.New("delivery: fact is not a delivery settlement")
)

// Delivery is the outbound payload the delivery hook pipeline rules and transforms.
type Delivery = plugin.DeliveryPayload

// Sender is the outbound channel port the delivery path hands allowed bodies to.
type Sender interface {
	// Send hands one allowed body to target and reports the channel refusal.
	Send(ctx context.Context, addr event.Address, content string) error
}

// SenderFunc adapts a function to Sender.
type SenderFunc func(ctx context.Context, addr event.Address, content string) error

// Send hands one body to the adapted sender function.
func (f SenderFunc) Send(ctx context.Context, addr event.Address, content string) error {
	if f == nil {
		return ErrNoSender
	}
	return f(ctx, addr, content)
}

// SettlementRecord is the committed body of one delivery state transition.
type SettlementRecord struct {
	Obligation    string            `json:"obligation"`
	State         string            `json:"state"`
	Reason        string            `json:"reason,omitempty"`
	Rule          string            `json:"rule,omitempty"`
	Ref           string            `json:"ref,omitempty"`
	Target        event.Address     `json:"target"`
	Content       string            `json:"content,omitempty"`
	TriggerSource string            `json:"trigger_source,omitempty"`
	Meta          map[string]string `json:"meta,omitempty"`
	Attempt       int               `json:"attempt,omitempty"`
}

// FactID answers the deterministic fact identity of this settlement record.
func (r SettlementRecord) FactID() event.EventID {
	return settlementFactID(r.Obligation, r.State, r.Attempt)
}

// HeldStateOf formats the compound held state token for reason.
func HeldStateOf(reason string) string {
	if reason == "" {
		reason = ReasonApproval
	}
	return StateHeld + "." + reason
}

// HeldReasonOf extracts the hold reason from a compound held state token.
func HeldReasonOf(state string) (string, bool) {
	if !strings.HasPrefix(state, StateHeld+".") {
		return "", false
	}
	reason := strings.TrimPrefix(state, StateHeld+".")
	if reason == "" {
		return "", false
	}
	return reason, true
}

// StateUnsettled reports whether state names an obligation that still owes work.
func StateUnsettled(state string) bool {
	if state == StateOwed || state == "" {
		return true
	}
	_, held := HeldReasonOf(state)
	return held
}

// StateSettled reports whether state is a terminal delivery state.
func StateSettled(state string) bool {
	switch state {
	case StateSent, StateRefused, StateDenied, StateHeadlessRetired:
		return true
	}
	return false
}

// SettlementKey formats the deterministic fact key of identity at state.
func SettlementKey(identity, state string) event.EventID {
	return event.EventID("delivery/" + identity + "/" + state)
}

// settlementFactID includes the attempt suffix for redelivery transitions.
func settlementFactID(identity, state string, attempt int) event.EventID {
	base := string(SettlementKey(identity, state))
	if state == HeldStateOf(ReasonRetrying) && attempt > 0 {
		return event.EventID(base + "/" + strconv.Itoa(attempt))
	}
	return event.EventID(base)
}

// BackoffWait answers the delay before redelivery attempt index attempt.
func BackoffWait(unit time.Duration, attempt int) time.Duration {
	if unit <= 0 {
		unit = BackoffUnit
	}
	if attempt < 0 {
		attempt = 0
	}
	for i := 0; i < attempt; i++ {
		if unit > time.Duration(1<<58) {
			return time.Duration(1<<62) - 1
		}
		unit *= 4
	}
	return unit
}

// ParseSettlementRecord decodes one stored delivery settlement record.
func ParseSettlementRecord(record durable.FactRecord) (SettlementRecord, error) {
	if record.Header.Type != SettlementType {
		return SettlementRecord{}, fmt.Errorf("%w: %q", ErrUnexpectedFact, record.Header.Type)
	}
	var parsed SettlementRecord
	if err := json.Unmarshal(record.Body, &parsed); err != nil {
		return SettlementRecord{}, fmt.Errorf("%w: %v", ErrCorruptRecord, err)
	}
	if parsed.Obligation == "" {
		return SettlementRecord{}, fmt.Errorf("%w: settlement fact %q names no obligation", ErrCorruptRecord, record.Header.ID)
	}
	return parsed, nil
}

// decodeSettlementBody decodes one settlement record body.
func decodeSettlementBody(body []byte) (SettlementRecord, error) {
	var parsed SettlementRecord
	if err := json.Unmarshal(body, &parsed); err != nil {
		return SettlementRecord{}, fmt.Errorf("%w: %v", ErrCorruptRecord, err)
	}
	if parsed.Obligation == "" {
		return SettlementRecord{}, fmt.Errorf("%w: settlement body names no obligation", ErrCorruptRecord)
	}
	if parsed.State == "" {
		parsed.State = StateOwed
	}
	return parsed, nil
}

// Obligation describes one unsettled delivery obligation.
type Obligation struct {
	// ID is the stable obligation identity.
	ID string
	// State is the current obligation state token.
	State string
	// Reason carries the readable hold or denial reason.
	Reason string
	// Delivery is the outbound payload and target of the obligation.
	Delivery plugin.DeliveryPayload
	// Attempt is the number of failed redelivery attempts so far.
	Attempt int
	// HeldAt is the moment the obligation entered its held state.
	HeldAt time.Time
}

// HeldDelivery describes one obligation parked for operator review.
type HeldDelivery struct {
	// ID is the stable obligation identity.
	ID string
	// Delivery is the outbound payload and target of the obligation.
	Delivery plugin.DeliveryPayload
	// HeldAt is the moment the obligation entered its held state.
	HeldAt time.Time
}

// RetryEntry describes one queued automatic redelivery.
type RetryEntry struct {
	// ID is the obligation identity awaiting redelivery.
	ID string
	// Attempt is the number of failed attempts already recorded.
	Attempt int
	// Due is the earliest time the next attempt may run.
	Due time.Time
}

// sortObligations orders obligations by identity.
func sortObligations(items []Obligation) {
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
}

// sortRetries orders retry entries by identity.
func sortRetries(items []RetryEntry) {
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
}

// cloneMeta copies one metadata map.
func cloneMeta(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}
