// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
package checkpoint

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/replay"
)

// DecodeAnchorProduct fetches and decodes a fold product anchor fact along with its survivor entries.
func DecodeAnchorProduct(
	ctx context.Context,
	key event.EventID,
	partition int,
	session event.SessionID,
	fetch func(context.Context, event.EventID, int) (ledger.StoredEvent, bool, error),
	decodeProduct func(event.Event) (event.CompressProduct, bool),
	warnf func(string, ...any),
) (event.Event, event.CompressProduct, []replay.ProjectionEntry, int, bool, error) {
	stored, held, err := fetch(ctx, key, partition)
	if err != nil {
		return event.Event{}, event.CompressProduct{}, nil, 0, false, err
	}
	if !held {
		if warnf != nil {
			warnf("tagent: the anchor %s of session %s is missing from the chain, falling back to the full replay", key, session)
		}
		return event.Event{}, event.CompressProduct{}, nil, 0, false, nil
	}
	body, err := memory.DecodeEventBody(stored.Body)
	if err != nil {
		return event.Event{}, event.CompressProduct{}, nil, 1, false, fmt.Errorf("tagent: replay the anchor %s: %w", stored.Key, err)
	}
	evt := body.Event()
	evt.Key = stored.Key
	product, stated := decodeProduct(evt)
	var raw []wireSurvivorEntry
	if stated {
		if err := json.Unmarshal(product.Checkpoint(), &raw); err != nil {
			stated = false
		}
	}
	if !stated || len(raw) == 0 {
		if warnf != nil {
			warnf("tagent: the anchor %s of session %s states no readable survivor payload, falling back to the full replay", key, session)
		}
		return evt, product, nil, 1, false, nil
	}
	entries := make([]replay.ProjectionEntry, len(raw))
	for i, item := range raw {
		entries[i] = replay.ProjectionEntry{
			Key:     item.Key,
			Type:    item.Type,
			Summary: item.Summary,
			Content: item.Content,
			Time:    time.UnixMilli(item.Time),
		}
	}
	return evt, product, entries, 1, true, nil
}

// ReplayFallbackSlot replays all indexed events of one slot in ascending sequence order when no cut or anchor applies.
func ReplayFallbackSlot(
	ctx context.Context,
	keys []event.EventID,
	seqs []int64,
	replayKey func(context.Context, event.EventID) (event.CompressProduct, bool, event.AgentID, error),
) ([]event.CompressProduct, event.AgentID, error) {
	type item struct {
		key event.EventID
		seq int64
	}
	walk := make([]item, len(keys))
	for i := range keys {
		walk[i] = item{key: keys[i], seq: seqs[i]}
	}
	sort.Slice(walk, func(i, j int) bool { return walk[i].seq < walk[j].seq })
	var products []event.CompressProduct
	agent := event.AgentID("")
	for _, entry := range walk {
		product, stated, owner, err := replayKey(ctx, entry.key)
		if err != nil {
			return nil, "", err
		}
		if agent == "" {
			agent = owner
		}
		if stated {
			products = append(products, product)
		}
	}
	return products, agent, nil
}
