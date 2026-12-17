// Package checkpoint folds event chains into recoverable checkpoint state.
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

// ActivateBootFilter records cold-boot dormant range sets, active ranges, and known partition+session slots.
func (c *Consumer) ActivateBootFilter(dormant map[string]bool, active []string, byPart map[int]map[event.SessionID]string) {
	if c == nil {
		return
	}
	slotRanges := map[slotKey]string{}
	for partition, sessions := range byPart {
		for session, rangeKey := range sessions {
			slotRanges[slotKey{partition: partition, session: session}] = rangeKey
		}
	}
	c.stateMu.Lock()
	c.bootFilterActive = true
	c.dormantRanges = dormant
	c.activeBootRanges = active
	c.slotRangeKeys = slotRanges
	c.stateMu.Unlock()
}

// HasBootFilter reports whether cold-boot dormant range filtering is active.
func (c *Consumer) HasBootFilter() bool {
	if c == nil {
		return false
	}
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return c.bootFilterActive
}

// IsDormantSession reports whether addr is registered as a dormant seed or belongs to a dormant range.
func (c *Consumer) IsDormantSession(addr event.Address, rangeKey string) bool {
	if c == nil || !addr.IsComplete() {
		return false
	}
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	if _, ok := c.dormantSeeds[addr]; ok {
		return true
	}
	return c.dormantRanges != nil && c.dormantRanges[rangeKey]
}

// BootActiveRanges returns a copy of non-dormant session ranges discovered on boot.
func (c *Consumer) BootActiveRanges() []string {
	if c == nil {
		return nil
	}
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return append([]string(nil), c.activeBootRanges...)
}

// DormantAddresses returns all currently dormant session addresses in canonical order.
func (c *Consumer) DormantAddresses() []event.Address {
	if c == nil {
		return nil
	}
	c.stateMu.Lock()
	addrs := make([]event.Address, 0, len(c.dormantSeeds))
	for addr := range c.dormantSeeds {
		addrs = append(addrs, addr)
	}
	c.stateMu.Unlock()
	SortAddresses(addrs)
	return addrs
}

// MatchingDormantAddresses returns dormant addresses targeting sessionID in canonical order.
func (c *Consumer) MatchingDormantAddresses(session event.SessionID) []event.Address {
	if c == nil || session == "" {
		return nil
	}
	c.stateMu.Lock()
	var targets []event.Address
	for addr := range c.dormantSeeds {
		if addr.SessionID == session {
			targets = append(targets, addr)
		}
	}
	c.stateMu.Unlock()
	SortAddresses(targets)
	return targets
}

// VisitDormantAddresses invokes visit for each currently dormant address snapshot.
func (c *Consumer) VisitDormantAddresses(visit func(event.Address)) {
	if c == nil || visit == nil {
		return
	}
	for _, addr := range c.DormantAddresses() {
		visit(addr)
	}
}

// NoteSlotRange records the storage range key backing one partition+session slot.
func (c *Consumer) NoteSlotRange(partition int, session event.SessionID, rangeKey string) {
	if c == nil || rangeKey == "" || session == "" {
		return
	}
	c.stateMu.Lock()
	if c.slotRangeKeys == nil {
		c.slotRangeKeys = map[slotKey]string{}
	}
	c.slotRangeKeys[slotKey{partition: partition, session: session}] = rangeKey
	c.stateMu.Unlock()
}

// RangeKeyOfSlot resolves the recorded storage range key of one partition+session slot.
func (c *Consumer) RangeKeyOfSlot(partition int, session event.SessionID) (string, bool) {
	if c == nil || session == "" {
		return "", false
	}
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	key, ok := c.slotRangeKeys[slotKey{partition: partition, session: session}]
	return key, ok && key != ""
}

// SelectCheckpointOwner chooses the checkpoint owner address across active and dormant addresses.
func (c *Consumer) SelectCheckpointOwner(active []event.Address) event.Address {
	return SelectOwner(active, c.DormantAddresses())
}

// StoreRestoredSeed records a decoded session projection seed as either dormant or eagerly restored.
func (c *Consumer) StoreRestoredSeed(addr event.Address, maxTokens int, entries []replay.ProjectionEntry, rangeKey string) {
	if c == nil {
		return
	}
	seed := &chainSeed{maxTokens: maxTokens, survivors: append([]replay.ProjectionEntry(nil), entries...)}
	c.stateMu.Lock()
	if c.dormantRanges[rangeKey] {
		if c.dormantSeeds == nil {
			c.dormantSeeds = map[event.Address]*chainSeed{}
		}
		c.dormantSeeds[addr] = seed
	} else {
		if c.restoredProj == nil {
			c.restoredProj = map[event.Address]*chainSeed{}
		}
		c.restoredProj[addr] = seed
	}
	c.stateMu.Unlock()
}

// TakeRestoredProjection drains eagerly restored projection seeds and yields each one.
func (c *Consumer) TakeRestoredProjection(visit func(addr event.Address, maxTokens int, entries []replay.ProjectionEntry)) {
	if c == nil {
		return
	}
	c.stateMu.Lock()
	seeds := c.restoredProj
	c.restoredProj = nil
	c.stateMu.Unlock()
	if visit == nil {
		return
	}
	for addr, seed := range seeds {
		if seed != nil {
			visit(addr, seed.maxTokens, seed.survivors)
		}
	}
}

// VisitDormantProjectionSeeds yields dormant seeds not shadowed by keys in live.
func (c *Consumer) VisitDormantProjectionSeeds(live map[event.Address]bool, visit func(addr event.Address, maxTokens int, entries []replay.ProjectionEntry)) {
	if c == nil || visit == nil {
		return
	}
	type item struct {
		addr      event.Address
		maxTokens int
		survivors []replay.ProjectionEntry
	}
	c.stateMu.Lock()
	var list []item
	for addr, seed := range c.dormantSeeds {
		if seed == nil || live[addr] {
			continue
		}
		list = append(list, item{addr: addr, maxTokens: seed.maxTokens, survivors: append([]replay.ProjectionEntry(nil), seed.survivors...)})
	}
	c.stateMu.Unlock()
	for _, it := range list {
		visit(it.addr, it.maxTokens, it.survivors)
	}
}

// BeginWake claims or joins in-flight hydration for a dormant session address.
func (c *Consumer) BeginWake(addr event.Address, rangeKey string) (inflight bool, wait <-chan struct{}, needWake bool, maxTokens int, hasSeed bool, seedEntries []replay.ProjectionEntry) {
	if c == nil || !addr.IsComplete() {
		return false, nil, false, 0, false, nil
	}
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	if w, ok := c.wakingSessions[addr]; ok {
		return true, w, false, 0, false, nil
	}
	seed, ok := c.dormantSeeds[addr]
	isDormant := c.dormantRanges != nil && c.dormantRanges[rangeKey]
	if !ok && !isDormant {
		return false, nil, false, 0, false, nil
	}
	if c.wakingSessions == nil {
		c.wakingSessions = map[event.Address]chan struct{}{}
	}
	if c.wakeErrors == nil {
		c.wakeErrors = map[event.Address]error{}
	}
	c.wakingSessions[addr] = make(chan struct{})
	delete(c.wakeErrors, addr)
	if seed != nil {
		return false, nil, true, seed.maxTokens, true, append([]replay.ProjectionEntry(nil), seed.survivors...)
	}
	return false, nil, true, 0, false, nil
}

// EndWake completes an in-flight wake attempt, releasing waiters and clearing or recording wakeErr.
func (c *Consumer) EndWake(addr event.Address, rangeKey string, wakeErr error) {
	if c == nil {
		return
	}
	c.stateMu.Lock()
	if wakeErr == nil {
		delete(c.dormantSeeds, addr)
		delete(c.dormantRanges, rangeKey)
		delete(c.wakeErrors, addr)
	} else {
		if c.wakeErrors == nil {
			c.wakeErrors = map[event.Address]error{}
		}
		c.wakeErrors[addr] = wakeErr
	}
	done := c.wakingSessions[addr]
	delete(c.wakingSessions, addr)
	c.stateMu.Unlock()
	if done != nil {
		close(done)
	}
}

// WakeError returns the error recorded for the latest failed wake of addr, if any.
func (c *Consumer) WakeError(addr event.Address) error {
	if c == nil {
		return nil
	}
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return c.wakeErrors[addr]
}
