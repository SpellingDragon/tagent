// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
//
// Cold-boot dormant session filtering and on-demand single-session hydration.
// When a clean framework checkpoint records session WAL and history byte
// watermarks, cold boot opens only the framework range and dirty or active
// session ranges while keeping untouched dormant session ranges unopened until
// an access path names one.
package assembly

import (
	"context"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/replay"
	pkgcheckpoint "github.com/SpellingDragon/tagent/runtime/checkpoint"
)

// discoverBootCuts locates the newest framework cut inside the framework range
// first and skips opening session WALs whose byte watermarks match the cut and
// hold no open cross-session work.
func (r *Run) discoverBootCuts(ctx context.Context, tier *ledger.Tier) ([]sessionCheckpointRef, anchorRef, bool, error) {
	var ordered []sessionCheckpointRef
	fwKey, fwPart, fwSeq, stated, err := pkgcheckpoint.DiscoverFilteredBootCuts(
		ctx,
		tier,
		func(dormant map[string]bool, active []string, byPart map[int]map[event.SessionID]string) {
			slotRanges := map[anchorSlot]string{}
			for partition, sessions := range byPart {
				for session, rangeKey := range sessions {
					slotRanges[anchorSlot{partition: partition, session: session}] = rangeKey
				}
			}
			r.mu.Lock()
			r.bootFilterActive = true
			r.dormantRanges = dormant
			r.activeBootRanges = active
			r.slotRangeKeys = slotRanges
			r.mu.Unlock()
		},
		func(partition int, session event.SessionID, key event.EventID, seq int64, rangeKey string) {
			slot := anchorSlot{partition: partition, session: session}
			ordered = append(ordered, sessionCheckpointRef{
				slot: slot,
				ref:  anchorRef{key: key, partition: partition, seq: seq, typ: event.TypeCheckpoint, session: session, rangeKey: rangeKey},
			})
		},
	)
	if err != nil {
		return nil, anchorRef{}, false, err
	}
	return ordered, anchorRef{key: fwKey, partition: fwPart, seq: fwSeq, typ: event.TypeCheckpoint}, stated, nil
}

// hasBootFilter reports whether cold boot activated dormant session filtering.
func (r *Run) hasBootFilter() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.bootFilterActive
}

// isDormantRangeLocked reports whether rangeKey is currently an unopened dormant
// session range under r.mu.
func (r *Run) isDormantRangeLocked(rangeKey string) bool {
	return r != nil && r.dormantRanges != nil && r.dormantRanges[rangeKey]
}

// isDormantSession reports whether addr still stands in the unopened dormant set.
func (r *Run) isDormantSession(addr event.Address) bool {
	if r == nil || !addr.IsComplete() {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.dormantSeeds != nil {
		if _, ok := r.dormantSeeds[addr]; ok {
			return true
		}
	}
	return r.isDormantRangeLocked(ledger.SessionRangeKey(addr))
}

// bootActiveRangesSnapshot copies the active non-dormant session range list.
func (r *Run) bootActiveRangesSnapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.activeBootRanges...)
}

// dormantAddressesSnapshot returns all currently dormant session addresses in
// canonical address order.
func (r *Run) dormantAddressesSnapshot() []event.Address {
	r.mu.Lock()
	var addrs []event.Address
	for addr := range r.dormantSeeds {
		addrs = append(addrs, addr)
	}
	r.mu.Unlock()
	sortAddresses(addrs)
	return addrs
}

// noteSlotRange records the storage range key backing one partition+session slot.
func (r *Run) noteSlotRange(slot anchorSlot, rangeKey string) {
	if r == nil || rangeKey == "" || slot.session == "" {
		return
	}
	r.mu.Lock()
	if r.slotRangeKeys == nil {
		r.slotRangeKeys = map[anchorSlot]string{}
	}
	r.slotRangeKeys[slot] = rangeKey
	r.mu.Unlock()
}

// rangeKeyOfSlot resolves the known storage range key of one partition+session slot.
func (r *Run) rangeKeyOfSlot(slot anchorSlot) (string, bool) {
	if r == nil || slot.session == "" {
		return "", false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key, ok := r.slotRangeKeys[slot]
	return key, ok && key != ""
}

// getBootSlotEvent reads one committed event inside the known range of slot without
// enumerating dormant sibling session ranges.
func (r *Run) getBootSlotEvent(ctx context.Context, tier *ledger.Tier, slot anchorSlot, key event.EventID, partition int) (ledger.StoredEvent, bool, error) {
	if slot.session == "" {
		stored, held, err := tier.Segments.GetEventInScope(ctx, durable.Framework(), key, partition)
		if err != nil || held || r.hasBootFilter() {
			return stored, held, err
		}
		return tier.Segments.GetEventInPartition(ctx, key, partition)
	}
	if rangeKey, ok := r.rangeKeyOfSlot(slot); ok {
		return ledger.GetEventInRange(ctx, tier, rangeKey, key, partition)
	}
	return tier.Segments.GetEventInPartition(ctx, key, partition)
}

// eachBootHotIndexNewestFirstUntil walks the hot index of the framework range and
// every non-dormant session range when dormant filtering is active.
func (r *Run) eachBootHotIndexNewestFirstUntil(ctx context.Context, tier *ledger.Tier, visit func(key event.EventID, partition int, seq int64, typ string, session event.SessionID) (bool, error)) error {
	if !r.hasBootFilter() {
		return tier.Segments.EachHotIndexNewestFirstUntil(ctx, visit)
	}
	stopped := false
	wrap := func(rangeKey string) func(event.EventID, int, int64, string, event.SessionID) (bool, error) {
		return func(key event.EventID, partition int, seq int64, typ string, session event.SessionID) (bool, error) {
			if rangeKey != "" && session != "" {
				r.noteSlotRange(anchorSlot{partition: partition, session: session}, rangeKey)
			}
			more, err := visit(key, partition, seq, typ, session)
			if !more || err != nil {
				stopped = true
			}
			return more, err
		}
	}
	if err := tier.Segments.EachHotIndexInScopeNewestFirstUntil(ctx, durable.Framework(), wrap("")); err != nil || stopped {
		return err
	}
	for _, rangeKey := range r.bootActiveRangesSnapshot() {
		if err := ledger.EachHotIndexInRangeNewestFirstUntil(ctx, tier, rangeKey, wrap(rangeKey)); err != nil || stopped {
			return err
		}
	}
	return nil
}

// ensureSessionAddressRestored wakes every dormant session matching addr, resolving
// session-only addresses against the recorded dormant session set.
func (r *Run) ensureSessionAddressRestored(ctx context.Context, addr event.Address) error {
	if r == nil || addr.SessionID == "" {
		return nil
	}
	if addr.AgentID != "" {
		return r.ensureSessionRestored(ctx, addr)
	}
	r.mu.Lock()
	var targets []event.Address
	for candidate := range r.dormantSeeds {
		if candidate.SessionID == addr.SessionID {
			targets = append(targets, candidate)
		}
	}
	r.mu.Unlock()
	sortAddresses(targets)
	for _, target := range targets {
		if err := r.ensureSessionRestored(ctx, target); err != nil {
			return err
		}
	}
	return nil
}

// ensureSessionRestored idempotently opens and hydrates one dormant session range
// on its first runtime access without touching other dormant sessions.
func (r *Run) ensureSessionRestored(ctx context.Context, addr event.Address) error {
	if r == nil || !addr.IsComplete() {
		return nil
	}
	rangeKey := ledger.SessionRangeKey(addr)
	r.mu.Lock()
	if wait, inflight := r.wakingSessions[addr]; inflight {
		r.mu.Unlock()
		select {
		case <-wait:
			r.mu.Lock()
			err := r.wakeErrors[addr]
			r.mu.Unlock()
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	seedChain, hasSeed := r.dormantSeeds[addr]
	isDormant := r.isDormantRangeLocked(rangeKey)
	tier := r.tier
	if !hasSeed && !isDormant {
		r.mu.Unlock()
		return nil
	}
	if r.wakingSessions == nil {
		r.wakingSessions = map[event.Address]chan struct{}{}
	}
	if r.wakeErrors == nil {
		r.wakeErrors = map[event.Address]error{}
	}
	done := make(chan struct{})
	r.wakingSessions[addr] = done
	delete(r.wakeErrors, addr)
	r.mu.Unlock()

	wakeErr := r.hydrateDormantSession(ctx, tier, addr, rangeKey, seedChain)

	r.mu.Lock()
	if wakeErr == nil {
		delete(r.dormantSeeds, addr)
		delete(r.dormantRanges, rangeKey)
		delete(r.wakeErrors, addr)
	} else {
		r.wakeErrors[addr] = wakeErr
	}
	delete(r.wakingSessions, addr)
	close(done)
	r.mu.Unlock()
	return wakeErr
}

// hydrateDormantSession opens one dormant session's WAL and rebuilds its replay
// projection and resident facts strictly within durable.Session(addr).
func (r *Run) hydrateDormantSession(ctx context.Context, tier *ledger.Tier, addr event.Address, rangeKey string, seedChain *restoredChain) error {
	if tier == nil || tier.Segments == nil {
		return nil
	}
	partition := memory.PartitionIDFromName(string(addr.AgentID))
	slot := anchorSlot{partition: partition, session: addr.SessionID}
	r.noteSlotRange(slot, rangeKey)
	scope := durable.Session(addr)
	var refs []anchorRef
	if err := tier.Segments.EachHotIndexInScopeNewestFirstUntil(ctx, scope, func(key event.EventID, part int, seq int64, typ string, session event.SessionID) (bool, error) {
		if part == partition && session == addr.SessionID {
			refs = append(refs, anchorRef{key: key, partition: part, seq: seq, typ: typ, session: session, rangeKey: rangeKey})
		}
		return true, nil
	}); err != nil {
		return err
	}
	seed := &sessionSeed{
		window:     r.foldWindowOfAgent(addr.AgentID),
		projection: replay.NewReplayProjection(),
	}
	var report seedReport
	if seedChain != nil {
		boundary, err := r.restoreSurvivorsInSlot(ctx, tier, slot, seed, seedChain.survivors, partition, &report)
		if err != nil {
			return err
		}
		if err := r.seatChainFactsThePayloadOmits(ctx, tier, refs, slot, seedChain.survivors, boundary, &report); err != nil {
			return err
		}
		seed.projection = trimReplayProjection(ctx, seed.projection, seed.window)
		tailProducts, err := r.replayChainPastCut(ctx, tier, refs, slot, seed, boundary, "", &report)
		if err != nil {
			return err
		}
		seed.projection.RestoreProducts(tailProducts)
	} else {
		products, err := r.replayChainPastCut(ctx, tier, refs, slot, seed, -1, "", &report)
		if err != nil {
			return err
		}
		seed.projection.RestoreProducts(products)
	}
	if err := r.attachScopedReplay(addr, seed.window, seed.projection); err != nil {
		return err
	}
	r.attachNoticeFeed()
	return nil
}
