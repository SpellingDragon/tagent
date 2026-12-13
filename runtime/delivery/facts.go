// 契约: docs/FACT-VOCABULARY.md#families
package delivery

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// ErrDeliveryNotFound reports an approval or refusal naming no held obligation.
var ErrDeliveryNotFound = errors.New("tagent: no held delivery names that identity")

// CheckpointSliceName is the state slice key storing unsettled delivery obligations and retry attempts.
const CheckpointSliceName = "delivery"

// SettlementType names the committed fact type recording delivery obligation transitions.
const SettlementType = "delivery.settlement"

// deliveryFactPrefix prefixes every content-addressed delivery settlement fact key.
const deliveryFactPrefix = "delivery."

// FactPrefix exports the settlement key prefix for callers outside runtime/delivery.
const FactPrefix = deliveryFactPrefix

// deliveryRetryPrefix prefixes per-attempt retry state tokens inside settlement fact keys.
const deliveryRetryPrefix = "retry."

// RetryPrefix exports the retry attempt state prefix.
const RetryPrefix = deliveryRetryPrefix

// hostDeliveryPrefix prefixes prior KV delivery records read during one-way migration.
const hostDeliveryPrefix = "tagent/task/v1/delivery:"

// RetiredRecordPrefix exports the prior KV delivery record scan prefix.
const RetiredRecordPrefix = hostDeliveryPrefix

// hostDeliveryFreshPrefix prefixes obligation identities derived from fresh assistant output facts.
const hostDeliveryFreshPrefix = "delivery-fresh-"

// FreshPrefix exports the fresh assistant obligation identity prefix.
const FreshPrefix = hostDeliveryFreshPrefix

// FailureNoticeMaxBytes caps outbound failure notice text before UTF-8 rune boundary truncation.
const FailureNoticeMaxBytes = 2 << 10

// FailureNoticeTruncated marks a failure notice shortened at FailureNoticeMaxBytes.
const FailureNoticeTruncated = "（已截断）"

// FailureNoticeSummary prefixes the event summary recorded on a failure notice feedback fact.
const FailureNoticeSummary = "failure-notice"

// RetryLimit is the maximum number of automatic redrive attempts before retry-exhausted hold.
const RetryLimit = 3

// BackoffUnit is the base retry delay unit before exponential shift.
const BackoffUnit = time.Second

// SettlementSummary is the event summary recorded on every committed settlement fact.
const SettlementSummary = "delivery settlement"

// DelayedNoticeRetrying announces an in-progress automatic redelivery when a turn ends without new output.
const DelayedNoticeRetrying = "上一条回复的发送正在重试，稍后会自动补送。"

// DelayedNoticeManual announces a manually held obligation when a turn ends without new output.
const DelayedNoticeManual = "上一条回复的发送遇到阻碍，已转人工处置。"

// StateOwed names an obligation declared on the chain before a terminal send or hold.
const StateOwed = "owed"

// StateHeld names the base prefix of obligations parked for manual review or retry.
const StateHeld = "held"

// StateSent names an obligation whose outbound send and receipt succeeded.
const StateSent = "sent"

// StateRefused names an obligation explicitly refused by review or operator action.
const StateRefused = "refused"

// StateHeadlessRetired names an obligation retired without send on a headless address.
const StateHeadlessRetired = "headless-retired"

// ReasonApproval names a hold awaiting manual approval.
const ReasonApproval = "approval"

// ReasonRetrying names a hold scheduled for automatic redrive.
const ReasonRetrying = "retrying"

// ReasonRetryExhausted names a hold that exhausted RetryLimit automatic attempts.
const ReasonRetryExhausted = "retry-exhausted"

// ReasonUnknown names a hold caused by a non-retryable or unclassified send error.
const ReasonUnknown = "unknown"

// RetiredStatusOwed names the prior KV status mapped to StateOwed.
const RetiredStatusOwed = "owed"

// RetiredStatusHeld names the prior KV status mapped to held.approval.
const RetiredStatusHeld = "held"

// RetiredStatusRetry names the prior KV status mapped to held.retry-exhausted.
const RetiredStatusRetry = "retry"

// RetiredStatusSent names the prior KV status mapped to StateSent.
const RetiredStatusSent = "sent"

// RetiredStatusRefused names the prior KV status mapped to StateRefused.
const RetiredStatusRefused = "refused"

// RetiredStatusHeadless names the prior KV status mapped to StateHeadlessRetired.
const RetiredStatusHeadless = "headless"

// MetaTargetAgent stores the target agent id on a settlement or declared output fact.
const MetaTargetAgent = event.MetaPrefix + "delivery_target_agent"

// MetaTargetSession stores the target session id on a settlement or declared output fact.
const MetaTargetSession = event.MetaPrefix + "delivery_target_session"

// MetaIdentity stores the obligation identity on a settlement fact.
const MetaIdentity = event.MetaPrefix + "delivery_identity"

// MetaState stores the state token on a settlement fact.
const MetaState = event.MetaPrefix + "delivery_state"

// MetaReason stores the hold reason on a held settlement fact.
const MetaReason = event.MetaPrefix + "delivery_reason"

// MetaHeldAt stores the RFC3339Nano hold timestamp on a settlement fact.
const MetaHeldAt = event.MetaPrefix + "delivery_held_at"

// MetaLineage stores the trigger lineage on a settlement or declared output fact.
const MetaLineage = event.MetaPrefix + "delivery_lineage"

// MetaBody stores the outbound content on unsettled or headless-retired settlement facts.
const MetaBody = event.MetaPrefix + "delivery_body"

// MetaMigrated stores the source prior KV key on a migrated settlement fact.
const MetaMigrated = event.MetaPrefix + "delivery_migrated_record"

// MetaAction stores an optional settlement action annotation.
const MetaAction = event.MetaPrefix + "delivery_action"

// MetaOwed marks an agent output fact that declares a delivery obligation.
const MetaOwed = event.MetaPrefix + "delivery_owed"

// OutcomeSent reports an obligation delivered to the outbound channel.
const OutcomeSent = 0

// OutcomeHeld reports an obligation parked for review or policy hold.
const OutcomeHeld = 1

// OutcomeRefused reports an obligation refused by sender absence or channel error.
const OutcomeRefused = 2

// HeldDelivery describes one obligation currently parked for operator review or retry.
type HeldDelivery struct {
	// ID is the stable obligation identity across attempts and restarts.
	ID string
	// Delivery is the outbound payload, lineage, and target address.
	Delivery plugin.Delivery
	// HeldAt is the timestamp when the obligation entered the held table.
	HeldAt time.Time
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

// StateKeepsBody reports whether settlement facts in state persist outbound message text.
func StateKeepsBody(state string) bool {
	return StateUnsettled(state) || state == StateHeadlessRetired
}

// StateUnsettled reports whether state represents an obligation not yet terminally settled.
func StateUnsettled(state string) bool {
	if state == StateOwed {
		return true
	}
	_, held := HeldReasonOf(state)
	return held
}

// StateSettled reports whether state is a terminal delivery state.
func StateSettled(state string) bool {
	switch state {
	case StateSent, StateRefused, StateHeadlessRetired:
		return true
	}
	return false
}

// SettlementStates returns the ordered set of non-retry settlement state tokens.
func SettlementStates() []string {
	return []string{
		StateOwed,
		HeldStateOf(ReasonApproval),
		HeldStateOf(ReasonRetrying),
		HeldStateOf(ReasonRetryExhausted),
		HeldStateOf(ReasonUnknown),
		StateSent,
		StateRefused,
		StateHeadlessRetired,
	}
}

// SettlementKey formats the deterministic event key of identity at state.
func SettlementKey(identity, state string) event.EventID {
	return event.EventID(deliveryFactPrefix + identity + "." + state)
}

// RetryState formats the state token of zero-based retry attempt.
func RetryState(attempt int) string {
	return deliveryRetryPrefix + strconv.Itoa(attempt)
}

// RetryAttemptOf decodes the obligation identity and attempt index from a retry settlement fact.
func RetryAttemptOf(evt event.Event) (string, int, bool) {
	if evt.Type != SettlementType {
		return "", 0, false
	}
	identity, state, ok := IdentityOfSettlementKey(evt.Key)
	if !ok || !strings.HasPrefix(state, deliveryRetryPrefix) {
		return "", 0, false
	}
	attempt, err := strconv.Atoi(strings.TrimPrefix(state, deliveryRetryPrefix))
	if err != nil || attempt < 0 {
		return "", 0, false
	}
	return identity, attempt, true
}

// IdentityOfSettlementKey splits a settlement event key into obligation identity and state suffix.
func IdentityOfSettlementKey(key event.EventID) (string, string, bool) {
	text := string(key)
	if !strings.HasPrefix(text, deliveryFactPrefix) {
		return "", "", false
	}
	rest := strings.TrimPrefix(text, deliveryFactPrefix)
	at := strings.IndexByte(rest, '.')
	if at <= 0 || at == len(rest)-1 {
		return "", "", false
	}
	return rest[:at], rest[at+1:], true
}

// SettlementLine renders the human-readable projection content line of a settlement fact.
func SettlementLine(identity, state string, d plugin.Delivery) string {
	line := "delivery " + strings.ReplaceAll(state, ".", " ") + ": " + identity
	if d.Target.IsComplete() {
		line += " -> " + string(d.Target.AgentID) + "@" + string(d.Target.SessionID)
	}
	line += fmt.Sprintf(" (%d bytes)", len(d.Content))
	if reason, held := HeldReasonOf(state); held {
		line += " reason=" + reason
	}
	return line
}

// ParseSettlement extracts non-retry settlement metadata and payload from evt.
func ParseSettlement(evt event.Event) (string, string, plugin.Delivery, time.Time, bool) {
	if evt.Type != SettlementType {
		return "", "", plugin.Delivery{}, time.Time{}, false
	}
	identity, state, ok := IdentityOfSettlementKey(evt.Key)
	if !ok || strings.HasPrefix(state, deliveryRetryPrefix) {
		return "", "", plugin.Delivery{}, time.Time{}, false
	}
	target := event.Address{
		AgentID:   event.AgentID(evt.Meta[MetaTargetAgent]),
		SessionID: event.SessionID(evt.Meta[MetaTargetSession]),
	}
	if target.IsZero() {
		target = evt.Owner
	}
	heldAt, _ := time.Parse(time.RFC3339Nano, evt.Meta[MetaHeldAt])
	return identity, state, plugin.Delivery{
		Content: evt.Meta[MetaBody],
		Lineage: evt.Meta[MetaLineage],
		Target:  target,
	}, heldAt, true
}

// ParseDeclaredObligation extracts an owed delivery declaration from an agent output fact.
func ParseDeclaredObligation(evt event.Event) (string, plugin.Delivery, bool) {
	if evt.Type != event.TypeAgentOutput || evt.Meta[MetaOwed] != "1" {
		return "", plugin.Delivery{}, false
	}
	identity, ok := FreshObligationID(evt.Key)
	if !ok {
		return "", plugin.Delivery{}, false
	}
	target := event.Address{
		AgentID:   event.AgentID(evt.Meta[MetaTargetAgent]),
		SessionID: event.SessionID(evt.Meta[MetaTargetSession]),
	}
	if target.IsZero() {
		target = evt.Owner
	}
	_, content, _ := assistantBody(evt)
	return identity, plugin.Delivery{
		Content: content,
		Lineage: evt.Meta[MetaLineage],
		Target:  target,
	}, true
}

// assistantBody extracts non-empty final assistant text without tool calls from evt.
func assistantBody(evt event.Event) (event.EventID, string, bool) {
	msg := evt.Message
	if msg.Role != model.RoleAssistant || len(msg.ToolCalls) > 0 {
		return "", "", false
	}
	content := strings.TrimSpace(msg.Content)
	if content == "" {
		return "", "", false
	}
	return evt.Key, content, true
}

// GeneratedBodies collects deduplicated assistant output fact keys and texts linked to invocation.
func GeneratedBodies(facts []event.Event, invocation event.InvocationID) ([]event.EventID, []string) {
	if invocation == "" {
		return nil, nil
	}
	inputs := map[event.EventID]bool{}
	for _, evt := range facts {
		if evt.InvocationID == invocation && evt.Type != event.TypeAgentOutput && evt.Key != "" {
			inputs[evt.Key] = true
		}
	}
	var keys []event.EventID
	var contents []string
	seen := map[event.EventID]bool{}
	for _, evt := range facts {
		related := evt.InvocationID == invocation
		if evt.Type == event.TypeAgentOutput {
			var consumed []event.EventID
			if err := json.Unmarshal([]byte(evt.Meta[event.MetaKeyInputEvents]), &consumed); err == nil {
				for _, key := range consumed {
					related = related || inputs[key]
				}
			}
		}
		if !related || (evt.Key != "" && seen[evt.Key]) {
			continue
		}
		if key, content, ok := assistantBody(evt); ok {
			keys = append(keys, key)
			contents = append(contents, content)
			if key != "" {
				seen[key] = true
			}
		}
	}
	return keys, contents
}

// FreshObligationID formats the deterministic obligation identity of a fresh assistant output fact.
func FreshObligationID(factKey event.EventID) (string, bool) {
	if factKey == "" {
		return "", false
	}
	return hostDeliveryFreshPrefix + string(factKey), true
}

// HeldSeqOf parses the numeric sequence suffix of a host-minted delivery-<N> obligation identity.
func HeldSeqOf(id string) uint64 {
	seq, err := strconv.ParseUint(strings.TrimPrefix(id, "delivery-"), 10, 64)
	if err != nil {
		return 0
	}
	return seq
}
