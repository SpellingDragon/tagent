// Cold-start replay: the projection is the pure replay of one fact chain.
//
// The projection holds no state outside the fact chain: a cold start replays the
// committed facts among them and reads the chain back in EventKey write order,
// never by a timestamp approximation.
package replay

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
)

// ProjectionEntry is one ordered item of a projection: the canonical identity of
// a committed fact, its type and summary, the original text it carries, and its
// time, in the same shape a recall card entry uses.
type ProjectionEntry struct {
	// Key is the canonical identity of the fact, in its hex form.
	Key event.EventID
	// Type is the frozen event type of the fact.
	Type string
	// Summary is the stored summary of the fact, which is not the full text.
	Summary string
	// Content is the original text of the fact: immutable input, never a view.
	// An assembly shapes the copy a request carries and leaves this text as the
	// fact stated it, so the same entry presents differently under different
	// budgets.
	Content string
	// inputEvents is the input_events metadata the fact carried: the JSON array
	// of the input identities an agent_output consumed. It stays private so the
	// entry's public shape remains the five fields of a projection record, and it
	// stays a string so the entry remains comparable; the segment rule reads it
	// through WithInputEvents and reads an empty or unreadable value as no
	// relation, so an output without the relation closes at the positional boundary.
	inputEvents string
	// messageRole is the role the fact's own message carried: the assembly
	// renders this role when the fact states one and fills the frozen type's
	// role only beside a message that carries none — one rule shared with the
	// consumption path. The field stays private so the entry's public shape
	// remains the five fields of a projection record.
	messageRole string
	// instanceID is the recorder generation the fact behind the entry was
	// written under: the runtime instance identity of the event envelope. It
	// stays private so the entry's public shape remains the five fields of a
	// projection record; the fact→projection mapping fills it through
	// WithInstanceID and the fold reads it through Generation, so a folded line
	// names the generation it came from without the envelope being copied beside
	// the entry or the identity being truncated to a shorter form.
	instanceID event.InstanceID
	// Time is the time the fact was recorded.
	Time time.Time
}

// SyntheticKey reports whether a ref key names a synthetic ref, whose full text
// the payload carries, rather than a fact the chain hydrates.
func SyntheticKey(key event.EventID) bool {
	return strings.HasPrefix(string(key), "-")
}

// renderEntryLine reports the canonical line RenderProjection writes for one
// entry: the JSON form of the entry, without the newline after it. An entry the
// encoder refuses answers false and adds nothing to the render.
func renderEntryLine(entry ProjectionEntry) ([]byte, bool) {
	line, err := json.Marshal(entry)
	if err != nil {
		return nil, false
	}
	return line, true
}

// renderedEntryVolume reports the bytes one entry adds to the rendered
// projection: its canonical line and the newline RenderProjection writes after
// it.
func renderedEntryVolume(entry ProjectionEntry) int {
	line, ok := renderEntryLine(entry)
	if !ok {
		return 0
	}
	return len(line) + 1
}

// RenderProjection renders the projection in its canonical form: one JSON line
// per entry, in order, carrying the entry's identity, type, summary, model view
// content and time. A rebuild that replays the same fact chain reproduces these
// bytes exactly — the byte-for-byte comparison a cold-start rebuild is judged
// by.
func RenderProjection(entries []ProjectionEntry) []byte {
	var out []byte
	for _, entry := range entries {
		line, ok := renderEntryLine(entry)
		if !ok {
			continue
		}
		out = append(out, line...)
		out = append(out, '\n')
	}
	return out
}

// Generation reports the recorder generation the fact behind the entry was
// written under: the envelope's runtime instance identity, verbatim and never
// truncated. An entry whose fact named no generation answers empty, which the
// fold renders as its explicit gen:? placeholder rather than inventing one.
func (e ProjectionEntry) Generation() event.InstanceID { return e.instanceID }

// WithInstanceID returns the entry beside the recorder generation its fact was
// written under: the one setter for the field the fact→projection mapping fills,
// so the entry's public shape stays closed and the generation is read back only
// through Generation.
func WithInstanceID(entry ProjectionEntry, generation event.InstanceID) ProjectionEntry {
	entry.instanceID = generation
	return entry
}
