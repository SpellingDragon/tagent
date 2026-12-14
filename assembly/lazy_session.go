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
			r.flight.fence().ActivateBootFilter(dormant, active, byPart)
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
	return r.flight.fence().HasBootFilter()
}

// isDormantSession reports whether addr still stands in the unopened dormant set.
func (r *Run) isDormantSession(addr event.Address) bool {
	if r == nil || !addr.IsComplete() {
		return false
	}
	return r.flight.fence().IsDormantSession(addr, ledger.SessionRangeKey(addr))
}

// bootActiveRangesSnapshot copies the active non-dormant session range list.
func (r *Run) bootActiveRangesSnapshot() []string {
	if r == nil {
		return nil
	}
	return r.flight.fence().BootActiveRanges()
}

// dormantAddressesSnapshot returns all currently dormant session addresses in
// canonical address order.
func (r *Run) dormantAddressesSnapshot() []event.Address {
	if r == nil {
		return nil
	}
	return r.flight.fence().DormantAddresses()
}

// noteSlotRange records the storage range key backing one partition+session slot.
func (r *Run) noteSlotRange(slot anchorSlot, rangeKey string) {
	if r == nil || rangeKey == "" || slot.session == "" {
		return
	}
	r.flight.fence().NoteSlotRange(slot.partition, slot.session, rangeKey)
}

// rangeKeyOfSlot resolves the known storage range key of one partition+session slot.
func (r *Run) rangeKeyOfSlot(slot anchorSlot) (string, bool) {
	if r == nil || slot.session == "" {
		return "", false
	}
	return r.flight.fence().RangeKeyOfSlot(slot.partition, slot.session)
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
	for _, target := range r.flight.fence().MatchingDormantAddresses(addr.SessionID) {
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
	inflight, wait, needWake, maxTokens, hasSeed, entries := r.flight.fence().BeginWake(addr, rangeKey)
	if inflight {
		select {
		case <-wait:
			return r.flight.fence().WakeError(addr)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if !needWake {
		return nil
	}
	var seedChain *restoredChain
	if hasSeed {
		surv := make([]anchorEntry, len(entries))
		for i, e := range entries {
			surv[i] = anchorEntry{Key: e.Key, Type: e.Type, Summary: e.Summary, Content: e.Content, Time: e.Time.UnixMilli()}
		}
		seedChain = &restoredChain{maxTokens: maxTokens, survivors: surv}
	}
	r.mu.Lock()
	tier := r.tier
	r.mu.Unlock()

	wakeErr := r.hydrateDormantSession(ctx, tier, addr, rangeKey, seedChain)
	r.flight.fence().EndWake(addr, rangeKey, wakeErr)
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
