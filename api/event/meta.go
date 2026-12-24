package event

// TypeExternalInput, TypeAgentOutput, TypeActionCommand, TypeThinkingPlan,
// TypeContextCompress, TypeTaskSettled, TypeFeedback, TypeGovernance and the
// three TypeAttention roles are the frozen event type strings.
//
// LineageDelegation is the trigger-source stamp a delegated call carries on its
// admission record: the delegated turn is traffic the agent manages for itself.
// Every value except TypeTaskSettled is kept from the stored event vocabulary, so
// events already stored stay readable; TypeTaskSettled raises the settled task
// notification to a first-class event type and carries its own name.
const (
	TypeExternalInput   = "external_input"
	TypeAgentOutput     = "agent_output"
	TypeActionCommand   = "action_command"
	TypeThinkingPlan    = "thinking_plan"
	TypeContextCompress = "context_compress"
	TypeTaskSettled     = "task_settled"
	TypeFeedback        = "feedback"
	TypeGovernance      = "governance"

	// TypeAttentionQuestion is the frozen type of a question put to a target
	// thread or person: the opening fact of one attention lifecycle.
	TypeAttentionQuestion = "attention.question"
	// TypeAttentionAnswer is the frozen type of the ruling a question is
	// answered with.
	TypeAttentionAnswer = "attention.answer"
	// TypeAttentionClearance is the frozen type of the fact that removes a
	// question from the presence read.
	TypeAttentionClearance = "attention.clearance"

	// LineageDelegation is the trigger-source stamp of a delegated call: the
	// delegated turn is traffic the agent manages for itself, so the stamp
	// opens no host-facing gate and is never a freshness fact.
	LineageDelegation = "delegation"
)

// MetaKeyEventKey, MetaKeyPartitionID, MetaKeyEventType, MetaKeyEventSummary,
// MetaKeyTriggerSource, MetaKeySettleTriggerSource, MetaKeyBundleID,
// MetaKeyNoticeKind, MetaKeyTaskID, MetaKeyNoticeSource, the five
// MetaKeyDelivery entries and the five MetaKeyAttention entries name the frozen
// metadata keys: the event identity, its partition, its type and summary, the
// trigger source, the settle trigger lineage, the bundle attribution, the kind of
// the notification a notice fact reports, the task it reports on, the source one
// notice message came from, the five entries that account one delivery, and the
// kind, target, lineage, validity and clearance word an attention fact carries.
// MetaKeyInputEvents and MetaKeyDelegation name the two facts an event carries
// beyond its own account: the input relation its output consumed and the resolved
// declaration its delegated round runs on.
const (
	MetaKeyEventKey            = "event_key"
	MetaKeyPartitionID         = "partition_id"
	MetaKeyEventType           = "event_type"
	MetaKeyEventSummary        = "event_summary"
	MetaKeyTriggerSource       = "trigger_source"
	MetaKeySettleTriggerSource = "settle_trigger_source"
	MetaKeyBundleID            = "bundle_id"
	MetaKeyNoticeKind          = "kind"
	MetaKeyTaskID              = "task_id"

	// MetaKeyNoticeSource names the source one notice message came from: the
	// reincarnation notice, the system alert, a delivery receipt and the like.
	// It is the per-message key the round-level trigger source is read beside —
	// the input of one turn may mix both, so "where this message came from" and
	// "who triggered this turn" are two entries and neither overwrites the
	// other. A notice fact is queryable by source without reading its body.
	MetaKeyNoticeSource = "notice_source"

	// MetaKeyInputEvents names the ordered input fact identities an agent_output
	// actually consumed. It is a causal relation on the existing output fact, not
	// a second answer ledger; the value is a JSON array of event.EventID strings.
	MetaKeyInputEvents = "input_events"

	// MetaKeyDelegation names the resolved declaration one delegated input fact
	// carries: the assembly the delegated round runs on — its name, model,
	// instruction, skill, tool and MCP references and the sampling its requests
	// carry — rendered as JSON. The declaration travels on the fact, so a re-entry
	// after a restart rebuilds the assembly from the site's own chain instead of
	// holding a second durable copy of it in process memory. The key is read on the
	// task fact that closes one delegated input batch; the instruction and material
	// facts of that batch carry none.
	MetaKeyDelegation = "delegation"

	// MetaKeyDeliveryTarget names the one address a delivery reached: the site whose
	// chain took the body. Both delivery families stamp it, so the account of a
	// delivery is read from the same entry whichever path carried it.
	MetaKeyDeliveryTarget = "delivery.target"
	// MetaKeyDeliveryIdentity names the identity one delivery is deduplicated
	// under: the call frame of the sender for an agent's own body, the notification
	// identity for a framework state change. A repeated delivery of one identity
	// lands no second record.
	MetaKeyDeliveryIdentity = "delivery.identity"
	// MetaKeyDeliveryReceipt names the receipt a delivery stands at: the body
	// reached the chain of the target.
	MetaKeyDeliveryReceipt = "delivery.receipt"
	// MetaKeyDeliverySource names the source event one delivery is filed under, so
	// the deliveries of one source event are read as one account beside the
	// identity of the delivery itself.
	MetaKeyDeliverySource = "delivery.source"
	// MetaKeyDeliveryDenial names the category one refused delivery was turned away
	// under: the gate that refused it, or the stage of the round that never landed
	// it. A receipt that stands at delivery or at a sent body carries no category,
	// so the entry is read as the reason word of a refusal and of nothing else.
	MetaKeyDeliveryDenial = "delivery.denial"
	// MetaKeyDeliverySilent marks an internal session input whose resulting
	// agent_output declares no external delivery obligation when set to "1".
	MetaKeyDeliverySilent = "delivery.silent"

	// MetaKeyAttentionKind names the kind a question is asked under: approval,
	// notice or summary, an absent entry reading as approval.
	MetaKeyAttentionKind = "attention.kind"
	// MetaKeyAttentionTarget names the thread or person a question is put to.
	MetaKeyAttentionTarget = "attention.target"
	// MetaKeyAttentionLineage names the context a question came from: a call
	// identity, a task identity or a reflection source.
	MetaKeyAttentionLineage = "attention.lineage"
	// MetaKeyAttentionExpiresMs names the validity of a question as an absolute
	// millisecond stamp; zero reads as cleared when the work ends.
	MetaKeyAttentionExpiresMs = "attention.expires_ms"
	// MetaKeyAttentionClearance names the word a clearance carries: answer,
	// expiry or work-end.
	MetaKeyAttentionClearance = "attention.clearance"
)

// MetaPrefix marks a pass-through business metadata key: any key carrying this
// prefix is forwarded verbatim, and a pass-through key is never read as a
// business field.
const MetaPrefix = "meta_"

// IsSilentDelivery reports whether an input event suppresses outbound delivery obligations.
func IsSilentDelivery(evt Event) bool {
	return evt.Meta[MetaKeyDeliverySilent] == "1"
}

// WithSilentDelivery returns a cloned metadata map marked with MetaKeyDeliverySilent set to "1".
func WithSilentDelivery(meta map[string]string) map[string]string {
	out := make(map[string]string, len(meta)+1)
	for key, value := range meta {
		out[key] = value
	}
	out[MetaKeyDeliverySilent] = "1"
	return out
}
