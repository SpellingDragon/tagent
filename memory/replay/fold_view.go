// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
package replay

import (
	"context"
	"encoding/json"

	"github.com/SpellingDragon/tagent/api/event"
)

// survivorEntry states one projection entry inside an opaque fold survivor checkpoint.
type survivorEntry struct {
	Key     event.EventID
	Type    string
	Summary string
	Content string `json:",omitempty"`
	Time    int64
}

// ProjectionWithoutType derives a projection copy omitting entries of excludedType.
func ProjectionWithoutType(ctx context.Context, projection *ReplayProjection, excludedType string) *ReplayProjection {
	if projection == nil {
		return nil
	}
	entries := projection.Entries()
	folded := NewReplayProjection()
	for _, entry := range entries {
		if excludedType != "" && entry.Type == excludedType {
			continue
		}
		folded.Append(ctx, entry)
	}
	return folded
}

// CoverEntriesOfType extends a history summary product so entries of entryType standing inside its covered span are consumed with the band.
func CoverEntriesOfType(product FoldProduct, projection *ReplayProjection, entryType string) FoldProduct {
	if projection == nil || entryType == "" || product.Entry.Type != ProjectionTypeHistorySummary {
		return product
	}
	entries := projection.Entries()
	position := make(map[event.EventID]int, len(entries))
	for at, entry := range entries {
		position[entry.Key] = at
	}
	low, high := len(entries), -1
	for _, key := range product.Covered {
		at, held := position[key]
		if !held {
			continue
		}
		if at < low {
			low = at
		}
		if at > high {
			high = at
		}
	}
	if high < low {
		return product
	}
	extra := make([]event.EventID, 0, 2)
	for at := low; at <= high; at++ {
		if entries[at].Type != entryType {
			continue
		}
		extra = append(extra, entries[at].Key)
	}
	if len(extra) == 0 {
		return product
	}
	product.Covered = append(append([]event.EventID{}, product.Covered...), extra...)
	return product
}

// CarriedTextOf reports the fold-minted text a checkpoint must carry for entry, or empty for entries readable from chain facts.
func CarriedTextOf(entry ProjectionEntry) string {
	switch entry.Type {
	case ProjectionTypeSegmentFold, ProjectionTypeHistorySummary:
		return entry.Content
	default:
		return ""
	}
}

// EncodeAnchorSurvivors serializes projection entries into an opaque fold survivor checkpoint payload.
func EncodeAnchorSurvivors(entries []ProjectionEntry) []byte {
	out := make([]survivorEntry, 0, len(entries))
	for _, entry := range entries {
		out = append(out, survivorEntry{
			Key:     entry.Key,
			Type:    entry.Type,
			Summary: entry.Summary,
			Content: CarriedTextOf(entry),
			Time:    entry.Time.UnixMilli(),
		})
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return nil
	}
	return encoded
}

// ValidAnchorSurvivors reports whether raw decodes cleanly as an encoded fold survivor list.
func ValidAnchorSurvivors(raw []byte) bool {
	var parsed []survivorEntry
	return json.Unmarshal(raw, &parsed) == nil
}
