package task

import (
	"errors"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
)

// Notice is the stable identity of one task notification delivered back to the
// originating session.
type Notice struct {
	// TaskID is the task the notification belongs to.
	TaskID event.TaskID
	// Round is the execution round the notification belongs to.
	Round int64
	// Kind is the notification category within the round.
	Kind NoticeKind
	// Seq is the stable sequence number of the notification within its kind.
	Seq int64
	// Event is the identity of the committed fact the notification points at.
	Event event.EventID
	// Text is the optional result material carried beside a terminal notification.
	Text string
}

// NoticeKind identifies the category of a task notification.
type NoticeKind string

const (
	// NoticeAccepted reports that the task was admitted.
	NoticeAccepted NoticeKind = "accepted"
	// NoticeProgress reports in-flight progress of a running task.
	NoticeProgress NoticeKind = "progress"
	// NoticeSettled reports a task that settled successfully.
	NoticeSettled NoticeKind = "settled"
	// NoticeFailed reports a task whose execution ended in failure.
	NoticeFailed NoticeKind = "failed"
	// NoticeCancelled reports a task cancelled by its caller.
	NoticeCancelled NoticeKind = "cancelled"
	// NoticeInterrupted reports a task settled as interrupted on crash recovery.
	NoticeInterrupted NoticeKind = "interrupted"
)

// ErrTaskNotFound reports a task identity the registry holds no record of.
var ErrTaskNotFound = errors.New("task: no task with that identity")

// ErrConcurrencyLimit reports an admission exceeding the configured active-task cap.
var ErrConcurrencyLimit = errors.New("task: the concurrency limit is reached")

// ErrTerminalState reports an attempt to move a task that already holds a terminal status.
var ErrTerminalState = errors.New("task: the task already holds its terminal fact")

// ErrStatusUnknown reports an attempt to record StatusUnknown on a task.
var ErrStatusUnknown = errors.New("task: the unknown status is never recorded")

// ErrIllegalTransition reports a lifecycle transition outside the task state machine.
var ErrIllegalTransition = errors.New("task: the status change is outside the state machine")

// ErrSpecMissing reports an admission fact carrying no complete owning Source address.
var ErrSpecMissing = errors.New("task: the admission fact carries no owning source address")

// DefaultTerminalTTL is the default retention duration for consumed terminal task entries.
const DefaultTerminalTTL = 2 * time.Hour

// TaskEntry is a read-only value snapshot of one task owned by Spec.Source.
type TaskEntry struct {
	// TaskID identifies the task.
	TaskID event.TaskID `json:"task_id"`
	// Spec is the admission declaration whose Source uniquely owns this entry.
	Spec Spec `json:"spec"`
	// Status is the current lifecycle status of the task.
	Status Status `json:"status"`
	// ResultText holds optional terminal result text from TransitionSettled.
	ResultText string `json:"result_text,omitempty"`
	// ResultEvent holds the optional result event identity from TransitionSettled.
	ResultEvent event.EventID `json:"result_event,omitempty"`
	// Consumed reports whether the originating session has consumed the reflow.
	Consumed bool `json:"consumed,omitempty"`
	// ConsumedEvent holds the optional reflow event identity from TransitionConsumed.
	ConsumedEvent event.EventID `json:"consumed_event,omitempty"`
	// AdmittedAt records the timestamp of the admitted fact.
	AdmittedAt time.Time `json:"admitted_at,omitzero"`
	// SettledAt records the timestamp of the settled fact.
	SettledAt time.Time `json:"settled_at,omitzero"`
	// ConsumedAt records the timestamp of the consumed fact.
	ConsumedAt time.Time `json:"consumed_at,omitzero"`
	// LastSeq records the highest committed fact sequence folded for this task.
	LastSeq int64 `json:"last_seq,omitempty"`
}

// RegistryOption configures a MemoryRegistry at construction.
type RegistryOption func(*MemoryRegistry)

// WithConcurrencyLimit caps the number of non-terminal tasks allowed per source session.
func WithConcurrencyLimit(limit int) RegistryOption {
	return func(r *MemoryRegistry) { r.limit = limit }
}

// WithTerminalTTL bounds how long consumed terminal entries stay in memory during SweepExpired.
func WithTerminalTTL(ttl time.Duration) RegistryOption {
	return func(r *MemoryRegistry) { r.terminalTTL = ttl }
}

// MemoryRegistry is a pure in-memory task state projection implementing
// plugin.StatefulConsumer. Every TaskEntry belongs exclusively to its
// Spec.Source session address; no cross-session target index or store handle
// is held.
type MemoryRegistry struct {
	mu          sync.RWMutex
	limit       int
	terminalTTL time.Duration
	tasks       map[event.Address]map[event.TaskID]TaskEntry
}

// NewMemoryRegistry constructs an empty pure in-memory MemoryRegistry.
func NewMemoryRegistry(opts ...RegistryOption) *MemoryRegistry {
	r := &MemoryRegistry{
		tasks: make(map[event.Address]map[event.TaskID]TaskEntry),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(r)
		}
	}
	return r
}
