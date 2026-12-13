// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
package checkpoint

import (
	"context"
	"fmt"
	"sort"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/replay"
)

// FullReplay scans every committed event in tier in commit order, seeding facts and rebuilding per-session projections.
func FullReplay(
	ctx context.Context,
	tier *ledger.Tier,
	seedFact func(context.Context, event.Event) error,
	addressOf func(event.Event) event.Address,
	agentOf func(event.Event) event.AgentID,
	decodeProduct func(event.Event) (event.CompressProduct, bool),
	noteProduct func(event.CompressProduct),
	mapEntry func(event.Event) (replay.ProjectionEntry, bool),
	foldEntry func(context.Context, event.Address, event.AgentID, replay.ProjectionEntry),
	warnf func(string, ...any),
) (map[event.Address][]event.CompressProduct, map[int]int64, int, error) {
	products := map[event.Address][]event.CompressProduct{}
	landed := map[int]int64{}
	decoded := 0
	err := EachCommittedEvent(ctx, tier, func(stored ledger.StoredEvent) error {
		decoded++
		if stored.Seq > landed[stored.PartitionID] {
			landed[stored.PartitionID] = stored.Seq
		}
		body, err := memory.DecodeEventBody(stored.Body)
		if err != nil {
			return fmt.Errorf("tagent: replay the committed event %s: %w", stored.Key, err)
		}
		evt := body.Event()
		evt.Key = stored.Key
		if seedFact != nil {
			if err := seedFact(ctx, evt); err != nil {
				return err
			}
		}
		addr := addressOf(evt)
		if addr.SessionID == "" {
			return nil
		}
		if evt.Type == event.CompressProductType {
			product, stated := decodeProduct(evt)
			if !stated {
				if warnf != nil {
					warnf("tagent: the compression product %s states no readable product and is not restored", evt.Key)
				}
				return nil
			}
			products[addr] = append(products[addr], product)
			if noteProduct != nil {
				noteProduct(product)
			}
			return nil
		}
		if mapEntry == nil || foldEntry == nil {
			return nil
		}
		entry, ok := mapEntry(evt)
		if !ok {
			return nil
		}
		foldEntry(ctx, addr, agentOf(evt), entry)
		return nil
	})
	if err != nil {
		return nil, nil, decoded, err
	}
	return products, landed, decoded, nil
}

// SeedConfigFacts decodes and seeds non-session configuration facts in commit order.
func SeedConfigFacts(
	ctx context.Context,
	keys []event.EventID,
	partitions []int,
	fetch func(context.Context, event.EventID, int) (ledger.StoredEvent, bool, error),
	seedFact func(context.Context, event.Event) error,
) (int, error) {
	decoded := 0
	for i := len(keys) - 1; i >= 0; i-- {
		stored, held, err := fetch(ctx, keys[i], partitions[i])
		if err != nil {
			return decoded, err
		}
		if !held {
			continue
		}
		decoded++
		body, err := memory.DecodeEventBody(stored.Body)
		if err != nil {
			return decoded, fmt.Errorf("tagent: replay the committed event %s: %w", stored.Key, err)
		}
		evt := body.Event()
		evt.Key = stored.Key
		if seedFact != nil {
			if err := seedFact(ctx, evt); err != nil {
				return decoded, err
			}
		}
	}
	return decoded, nil
}

// RestoreSlotSurvivors decodes available survivor bodies from storage, seeds them, and hydrates projection entries.
func RestoreSlotSurvivors(
	ctx context.Context,
	projection *replay.ReplayProjection,
	survivors []replay.ProjectionEntry,
	fetch func(context.Context, event.EventID) (ledger.StoredEvent, bool, error),
	seedFact func(context.Context, event.Event) error,
	mapEntry func(event.Event) (replay.ProjectionEntry, bool),
) (int64, int, error) {
	boundary := int64(0)
	decoded := 0
	folded := make(map[event.EventID]event.Event, len(survivors))
	for _, survivor := range survivors {
		stored, held, err := fetch(ctx, survivor.Key)
		if err != nil {
			return 0, decoded, err
		}
		if !held {
			continue
		}
		if stored.Seq > boundary {
			boundary = stored.Seq
		}
		decoded++
		body, err := memory.DecodeEventBody(stored.Body)
		if err != nil {
			return 0, decoded, fmt.Errorf("tagent: hydrate the survivor %s: %w", stored.Key, err)
		}
		evt := body.Event()
		evt.Key = stored.Key
		if seedFact != nil {
			if err := seedFact(ctx, evt); err != nil {
				return 0, decoded, err
			}
		}
		folded[survivor.Key] = evt
	}
	if err := HydrateSurvivorEntries(ctx, projection, survivors, folded, mapEntry); err != nil {
		return 0, decoded, err
	}
	return boundary, decoded, nil
}

// SeatOmittedSlotFacts seeds non-checkpoint slot facts at or below boundary that were omitted from survivorKeys.
func SeatOmittedSlotFacts(
	ctx context.Context,
	survivorKeys []event.EventID,
	refKeys []event.EventID,
	refSeqs []int64,
	boundary int64,
	seedAt func(context.Context, event.EventID) (event.Event, error),
) error {
	stated := make(map[event.EventID]struct{}, len(survivorKeys))
	for _, k := range survivorKeys {
		stated[k] = struct{}{}
	}
	for i := len(refKeys) - 1; i >= 0; i-- {
		if refSeqs[i] > boundary {
			continue
		}
		if _, held := stated[refKeys[i]]; held {
			continue
		}
		if _, err := seedAt(ctx, refKeys[i]); err != nil {
			return err
		}
	}
	return nil
}

// ReplaySlotTail replays slot events strictly past boundary in ascending sequence order and collects restored fold products.
func ReplaySlotTail(
	ctx context.Context,
	refKeys []event.EventID,
	refSeqs []int64,
	boundary int64,
	skip event.EventID,
	replayKey func(context.Context, event.EventID) (event.CompressProduct, bool, error),
) ([]event.CompressProduct, error) {
	type item struct {
		key event.EventID
		seq int64
	}
	var tail []item
	for i := range refKeys {
		if refKeys[i] == skip || refSeqs[i] <= boundary {
			continue
		}
		tail = append(tail, item{key: refKeys[i], seq: refSeqs[i]})
	}
	sort.Slice(tail, func(i, j int) bool { return tail[i].seq < tail[j].seq })
	products := make([]event.CompressProduct, 0, len(tail))
	for _, entry := range tail {
		product, stated, err := replayKey(ctx, entry.key)
		if err != nil {
			return nil, err
		}
		if stated {
			products = append(products, product)
		}
	}
	return products, nil
}

// SeedSlotAnchor seeds survivor and gap facts in commit sequence order and hydrates projection entries.
func SeedSlotAnchor(
	ctx context.Context,
	projection *replay.ReplayProjection,
	survivors []replay.ProjectionEntry,
	positions map[event.EventID]int64,
	refKeys []event.EventID,
	refSeqs []int64,
	seamBoundary, anchorBoundary int64,
	skip event.EventID,
	seedAt func(context.Context, event.EventID) (event.Event, error),
	mapEntry func(event.Event) (replay.ProjectionEntry, bool),
) error {
	type point struct {
		key event.EventID
		seq int64
	}
	stream := make([]point, 0, len(survivors)+len(refKeys))
	stated := make(map[event.EventID]struct{}, len(survivors))
	for _, survivor := range survivors {
		stated[survivor.Key] = struct{}{}
		if seq, held := positions[survivor.Key]; held {
			stream = append(stream, point{key: survivor.Key, seq: seq})
		}
	}
	for i := range refKeys {
		if refKeys[i] == skip {
			continue
		}
		if _, survivor := stated[refKeys[i]]; survivor {
			continue
		}
		if refSeqs[i] > seamBoundary && refSeqs[i] <= anchorBoundary {
			stream = append(stream, point{key: refKeys[i], seq: refSeqs[i]})
		}
	}
	sort.SliceStable(stream, func(i, j int) bool { return stream[i].seq < stream[j].seq })
	folded := make(map[event.EventID]event.Event, len(stream))
	for _, item := range stream {
		if _, held := folded[item.key]; held {
			continue
		}
		evt, err := seedAt(ctx, item.key)
		if err != nil {
			return err
		}
		folded[item.key] = evt
	}
	return HydrateSurvivorEntries(ctx, projection, survivors, folded, mapEntry)
}
