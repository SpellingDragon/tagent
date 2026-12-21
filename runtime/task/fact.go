package task

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/SpellingDragon/tagent/api/event"
)

// TaskRecordFactType is the committed fact type carrying one TaskFact frame
// folded by MemoryRegistry through plugin.StatefulConsumer.Apply.
const TaskRecordFactType = "tagent.task.fact"

// TransitionKind identifies the lifecycle transition recorded in one TaskFact.
type TransitionKind string

const (
	// TransitionAdmitted records that a task was admitted under its Spec.
	TransitionAdmitted TransitionKind = "admitted"
	// TransitionSettled records that a task reached a terminal Status.
	TransitionSettled TransitionKind = "settled"
	// TransitionConsumed records that the originating session consumed the
	// settled task's reflow.
	TransitionConsumed TransitionKind = "consumed"
)

// TaskFact is the JSON payload stored under TaskRecordFactType on the single
// causal fact chain of a task's originating session.
type TaskFact struct {
	// Transition names which of the three lifecycle transitions this fact records.
	Transition TransitionKind `json:"transition"`
	// TaskID identifies the task this fact belongs to.
	TaskID event.TaskID `json:"task_id"`
	// Spec carries the task declaration on TransitionAdmitted facts.
	Spec Spec `json:"spec,omitzero"`
	// Status carries the task status ordinal on admitted and settled facts.
	Status Status `json:"status,omitempty"`
	// StatusName carries the canonical lowercase status string so serialized
	// payloads directly name terminal outcomes such as "interrupted".
	StatusName string `json:"status_name,omitempty"`
	// ResultText carries optional terminal result summary text on settled facts.
	ResultText string `json:"result_text,omitempty"`
	// ResultEvent carries the optional result event identity on settled facts.
	ResultEvent event.EventID `json:"result_event,omitempty"`
	// ConsumedEvent carries the optional reflow event identity on consumed facts.
	ConsumedEvent event.EventID `json:"consumed_event,omitempty"`
}

// EncodeAdmittedFact encodes one TransitionAdmitted fact payload. When
// spec.TaskID is empty, taskID is filled in; mismatched non-empty IDs fail.
func EncodeAdmittedFact(taskID event.TaskID, spec Spec) ([]byte, error) {
	if taskID == "" {
		return nil, errors.New("task: admitted fact carries no task identity")
	}
	if spec.TaskID != "" && spec.TaskID != taskID {
		return nil, fmt.Errorf("task: admitted fact task_id %q does not match spec.TaskID %q", taskID, spec.TaskID)
	}
	if spec.TaskID == "" {
		spec.TaskID = taskID
	}
	if !spec.Source.IsComplete() {
		return nil, ErrSpecMissing
	}
	fact := TaskFact{
		Transition: TransitionAdmitted,
		TaskID:     taskID,
		Spec:       spec,
		Status:     StatusAccepted,
		StatusName: StatusAccepted.String(),
	}
	return json.Marshal(fact)
}

// EncodeSettledFact encodes one TransitionSettled fact payload. Non-terminal
// statuses are refused with ErrIllegalTransition.
func EncodeSettledFact(taskID event.TaskID, status Status, resultText string, resultEvent event.EventID) ([]byte, error) {
	if taskID == "" {
		return nil, errors.New("task: settled fact carries no task identity")
	}
	if !status.IsTerminal() {
		return nil, fmt.Errorf("%w: settled fact status %s is not terminal", ErrIllegalTransition, status)
	}
	fact := TaskFact{
		Transition:  TransitionSettled,
		TaskID:      taskID,
		Status:      status,
		StatusName:  status.String(),
		ResultText:  resultText,
		ResultEvent: resultEvent,
	}
	return json.Marshal(fact)
}

// EncodeConsumedFact encodes one TransitionConsumed fact payload recording
// parent-session consumption of a settled task.
func EncodeConsumedFact(taskID event.TaskID, consumedEvent event.EventID) ([]byte, error) {
	if taskID == "" {
		return nil, errors.New("task: consumed fact carries no task identity")
	}
	fact := TaskFact{
		Transition:    TransitionConsumed,
		TaskID:        taskID,
		ConsumedEvent: consumedEvent,
	}
	return json.Marshal(fact)
}

// DecodeTaskFact decodes and validates one JSON TaskFact payload.
func DecodeTaskFact(data []byte) (TaskFact, error) {
	var fact TaskFact
	if err := json.Unmarshal(data, &fact); err != nil {
		return TaskFact{}, fmt.Errorf("task: decode task fact: %w", err)
	}
	if fact.TaskID == "" {
		return TaskFact{}, errors.New("task: task fact carries no task identity")
	}
	switch fact.Transition {
	case TransitionAdmitted:
		if fact.Spec.TaskID != "" && fact.Spec.TaskID != fact.TaskID {
			return TaskFact{}, fmt.Errorf("task: admitted fact task_id %q does not match spec.TaskID %q", fact.TaskID, fact.Spec.TaskID)
		}
		if fact.Spec.TaskID == "" {
			fact.Spec.TaskID = fact.TaskID
		}
		if !fact.Spec.Source.IsComplete() {
			return TaskFact{}, ErrSpecMissing
		}
		fact.Status = StatusAccepted
		fact.StatusName = StatusAccepted.String()
		return fact, nil
	case TransitionSettled:
		if fact.Status == StatusUnknown && fact.StatusName != "" {
			parsed, ok := parseStatusName(fact.StatusName)
			if !ok {
				return TaskFact{}, fmt.Errorf("%w: unknown settled status name %q", ErrStatusUnknown, fact.StatusName)
			}
			fact.Status = parsed
		}
		if !fact.Status.IsTerminal() {
			return TaskFact{}, fmt.Errorf("%w: settled fact status %s is not terminal", ErrIllegalTransition, fact.Status)
		}
		if fact.StatusName != "" && fact.StatusName != fact.Status.String() {
			return TaskFact{}, fmt.Errorf("%w: settled fact status %s mismatches status_name %q", ErrIllegalTransition, fact.Status, fact.StatusName)
		}
		fact.StatusName = fact.Status.String()
		return fact, nil
	case TransitionConsumed:
		return fact, nil
	default:
		return TaskFact{}, fmt.Errorf("%w: unknown task transition %q", ErrIllegalTransition, fact.Transition)
	}
}

// FactKey returns the notice's canonical four-part identity "%s:%d:%s:%d".
func (n Notice) FactKey() string {
	return fmt.Sprintf("%s:%d:%s:%d", n.TaskID, n.Round, n.Kind, n.Seq)
}

// FactType returns the notification category as the fact type.
func (n Notice) FactType() string { return string(n.Kind) }

// Notice satisfies the event.Fact contract.
var _ event.Fact = Notice{}
