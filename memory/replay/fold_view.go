package replay

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"time"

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
		var ts int64
		if !entry.Time.IsZero() {
			if ms := entry.Time.UnixMilli(); ms > 0 {
				ts = ms
			}
		}
		out = append(out, survivorEntry{
			Key:     entry.Key,
			Type:    entry.Type,
			Summary: entry.Summary,
			Content: CarriedTextOf(entry),
			Time:    ts,
		})
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return nil
	}
	return encoded
}

// DecodeAnchorSurvivors decodes an encoded fold survivor checkpoint payload back into projection entries.
func DecodeAnchorSurvivors(raw []byte) ([]ProjectionEntry, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, errors.New("replay: anchor survivors payload is empty")
	}
	var parsed []survivorEntry
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return nil, fmt.Errorf("replay: decode anchor survivors: %w", err)
	}
	out := make([]ProjectionEntry, 0, len(parsed))
	for _, item := range parsed {
		if item.Time < 0 {
			return nil, fmt.Errorf("replay: anchor survivor %q carries negative timestamp %d", item.Key, item.Time)
		}
		var ts time.Time
		if item.Time > 0 {
			ts = time.UnixMilli(item.Time).UTC()
		}
		out = append(out, ProjectionEntry{
			Key:     item.Key,
			Type:    item.Type,
			Summary: item.Summary,
			Content: item.Content,
			Time:    ts,
		})
	}
	return out, nil
}

// ValidAnchorSurvivors reports whether raw decodes cleanly as an encoded fold survivor list.
func ValidAnchorSurvivors(raw []byte) bool {
	_, err := DecodeAnchorSurvivors(raw)
	return err == nil
}
