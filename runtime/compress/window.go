package compress

import (
	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/memory/replay"
)

// SettlementEntryType names delivery settlement entries excluded from fold volume accounting.
const SettlementEntryType = "delivery.settlement"

// FoldWindow is the context window and fold policy one session chain registered under.
type FoldWindow struct {
	// ContextWindow is the session context size the chain presents, in tokens.
	ContextWindow int `json:"context_window,omitempty"`
	// CompressThreshold is the share of that window the replayed projection may fill before the age fold runs.
	CompressThreshold float64 `json:"compress_threshold,omitempty"`
	// KeepRecentTasks is the number of recent task turns the age fold keeps whole.
	KeepRecentTasks int `json:"keep_recent_tasks,omitempty"`
}

// Normalized fills unset or out-of-range fold shares and recent-turn counts from declaration defaults.
func (w FoldWindow) Normalized() FoldWindow {
	if w.CompressThreshold <= 0 || w.CompressThreshold > 1 {
		w.CompressThreshold = config.DefaultCompressThreshold
	}
	if w.KeepRecentTasks <= 0 {
		w.KeepRecentTasks = config.DefaultKeepRecentTasks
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
