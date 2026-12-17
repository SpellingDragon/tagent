package replay

import (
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
