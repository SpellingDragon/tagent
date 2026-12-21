package compress

import (
	"math"

	"github.com/SpellingDragon/tagent/memory/replay"
)

const (
	// DefaultCompressThreshold is the default share of a context window that triggers an age fold.
	DefaultCompressThreshold = 0.75
	// DefaultKeepRecentTasks is the default number of recent task turns an age fold keeps whole.
	DefaultKeepRecentTasks = 2
	// SettlementEntryType names delivery settlement entries excluded from fold volume accounting.
	SettlementEntryType = "delivery.settlement"
)

// FoldWindow is the context window and fold policy one session chain registered under.
type FoldWindow struct {
	// ContextWindow is the session context size the chain presents, in tokens.
	ContextWindow int `json:"context_window,omitempty"`
	// CompressThreshold is the share of that window the replayed projection may fill before the age fold runs.
	CompressThreshold float64 `json:"compress_threshold,omitempty"`
	// KeepRecentTasks is the number of recent task turns the age fold keeps whole.
	KeepRecentTasks int `json:"keep_recent_tasks,omitempty"`
}

// Normalized fills unset or out-of-range fold shares and recent-turn counts from package defaults.
func (w FoldWindow) Normalized() FoldWindow {
	if math.IsNaN(w.CompressThreshold) || math.IsInf(w.CompressThreshold, 0) || w.CompressThreshold <= 0 || w.CompressThreshold > 1 {
		w.CompressThreshold = DefaultCompressThreshold
	}
	if w.KeepRecentTasks <= 0 {
		w.KeepRecentTasks = DefaultKeepRecentTasks
	}
	return w
}

// VolumeThresholdBytes reports the rendered byte volume a projection of this window may carry before an age fold is due.
func (w FoldWindow) VolumeThresholdBytes() int {
	if w.ContextWindow <= 0 {
		return 0
	}
	normalized := w.Normalized()
	return int(float64(normalized.ContextWindow*replay.BudgetCharsPerToken) * normalized.CompressThreshold)
}
