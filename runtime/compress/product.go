package compress

import (
	"strings"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory/replay"
)

// coveredSeparator separates the covered keys one product fact states.
const coveredSeparator = "\n"

// ProductEvent encodes one compression product into its committed event shape.
func ProductEvent(addr event.Address, product event.CompressProduct, at time.Time) event.Event {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	covered := make([]string, 0, len(product.Covered))
	for _, key := range product.Covered {
		covered = append(covered, string(key))
	}
	survivors := product.Checkpoint()
	return event.Event{
		Key:       product.ID,
		Type:      product.FactType(),
		Timestamp: at,
		Meta: map[string]string{
			event.MetaKeyEventSummary: "compress product " + string(product.Key),
			MetaKeyRequest:            string(product.Answers.Request),
			MetaKeyProducer:           product.Answers.Producer,
			MetaKeyKey:                string(product.Key),
			MetaKeyCovered:            strings.Join(covered, coveredSeparator),
			MetaKeyText:               product.Text,
			MetaKeySurvivors:          string(survivors),
		},
		Owner: addr,
	}
}

// ProductOf decodes and verifies a committed compression product fact.
func ProductOf(evt event.Event) (event.CompressProduct, bool) {
	key := event.EventID(evt.Meta[MetaKeyKey])
	request := event.EventID(evt.Meta[MetaKeyRequest])
	if key == "" || request == "" {
		return event.CompressProduct{}, false
	}
	product := event.CompressProductFor(request, evt.Meta[MetaKeyProducer], key, coveredOf(evt.Meta[MetaKeyCovered]), evt.Meta[MetaKeyText])
	if product.ID != evt.Key {
		return event.CompressProduct{}, false
	}
	if carried := evt.Meta[MetaKeySurvivors]; carried != "" {
		if !replay.ValidAnchorSurvivors([]byte(carried)) {
			return event.CompressProduct{}, false
		}
		product = product.WithCheckpoint([]byte(carried))
	}
	return product, true
}

// coveredOf parses newline-separated covered fact keys in recorded order.
func coveredOf(covered string) []event.EventID {
	if covered == "" {
		return nil
	}
	parts := strings.Split(covered, coveredSeparator)
	out := make([]event.EventID, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			out = append(out, event.EventID(part))
		}
	}
	return out
}
