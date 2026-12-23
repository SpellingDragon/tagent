// Final-round request fact decoding: reads committed final_round.request facts
// from a session chain so the closing round consumes the recorded judgment.
package agent

import (
	"strconv"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
)

// finalRoundRangeKey, finalRoundReasonKey, finalRoundRoundsKey and
// finalRoundElapsedKey are the metadata keys a final round request fact states its
// judgment under: the reading half quotes the keys the filing side lands, so both
// halves name one judgment.
const (
	finalRoundRangeKey   = "final_round_range"
	finalRoundReasonKey  = "final_round_reason"
	finalRoundRoundsKey  = "final_round_rounds"
	finalRoundElapsedKey = "final_round_elapsed"
)

// finalRoundRequestOf reads the final round judgment the chain of one session
// already filed for one range: the request fact the range is named by, or no
// request while the chain carries none.
//
// The redline list (3 rules):
// MUST read the range off the judgment's own range field, never off a position.
// MUST answer the first request the chain carries for the range and read no later one.
// MUST report a request beside an address or a chain that cannot be read as none.
func finalRoundRequestOf(facts []event.Event, rangeID event.InvocationID) (event.FinalRoundRequest, bool) {
	if rangeID == "" {
		return event.FinalRoundRequest{}, false
	}
	for _, evt := range facts {
		if evt.Type != event.FinalRoundRequestType || finalRoundRangeOf(evt) != rangeID {
			continue
		}
		return finalRoundRequestFrom(evt), true
	}
	return event.FinalRoundRequest{}, false
}

// finalRoundRangeOf reports the range one request fact judged: the field the
// filing side states it under, falling back to the range the fact belongs to.
func finalRoundRangeOf(evt event.Event) event.InvocationID {
	if stated := evt.Meta[finalRoundRangeKey]; stated != "" {
		return event.InvocationID(stated)
	}
	return evt.InvocationID
}

// finalRoundRequestFrom reads one request fact back as the judgment it states.
// A field the fact left unreadable answers as its zero value: the judgment is
// still the one the chain carries, and a reason it names is what the closing
// round runs from.
func finalRoundRequestFrom(evt event.Event) event.FinalRoundRequest {
	request := event.FinalRoundRequest{
		ID:     event.EventID(evt.Key),
		Range:  finalRoundRangeOf(evt),
		Reason: evt.Meta[finalRoundReasonKey],
	}
	if rounds, err := strconv.Atoi(evt.Meta[finalRoundRoundsKey]); err == nil {
		request.Rounds = rounds
	}
	if elapsed, err := time.ParseDuration(evt.Meta[finalRoundElapsedKey]); err == nil {
		request.Elapsed = elapsed
	}
	return request
}
