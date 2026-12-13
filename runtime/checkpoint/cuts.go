// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
package checkpoint

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
)

// CheckpointEvent formats a checkpoint value into its durable committed event representation.
func CheckpointEvent(cp event.Checkpoint, owner event.Address) event.Event {
	payload, err := event.CheckpointPayloadOf(cp)
	if err != nil {
		payload = nil
	}
	evt := event.Event{
		Key:       event.EventID(cp.Key),
		Type:      event.TypeCheckpoint,
		Timestamp: time.Now().UTC(),
		Owner:     event.Address{AgentID: owner.AgentID, SessionID: owner.SessionID},
		Meta:      cp.MetaEntries(),
	}
	evt.Meta[event.MetaKeyEventSummary] = "framework checkpoint"
	evt.Message.Content = string(payload)
	return evt
}

// SelectOwner returns the lexicographically smallest non-empty agent address across active and dormant addresses.
func SelectOwner(activeAddrs, dormantAddrs []event.Address) event.Address {
	seen := make(map[event.AgentID]bool, len(activeAddrs)+len(dormantAddrs))
	agents := make([]event.AgentID, 0, len(activeAddrs)+len(dormantAddrs))
	for _, addr := range activeAddrs {
		if addr.AgentID != "" && !seen[addr.AgentID] {
			seen[addr.AgentID] = true
			agents = append(agents, addr.AgentID)
		}
	}
	for _, addr := range dormantAddrs {
		if addr.AgentID != "" && !seen[addr.AgentID] {
			seen[addr.AgentID] = true
			agents = append(agents, addr.AgentID)
		}
	}
	if len(agents) == 0 {
		return event.Address{}
	}
	sort.Slice(agents, func(i, j int) bool { return agents[i] < agents[j] })
	return event.Address{AgentID: agents[0]}
}

// CopyOffset clones a partition-to-sequence checkpoint watermark map.
func CopyOffset(offset event.CheckpointOffset) event.CheckpointOffset {
	if len(offset) == 0 {
		return nil
	}
	out := make(event.CheckpointOffset, len(offset))
	for partition, seq := range offset {
		out[partition] = seq
	}
	return out
}

// PastCut reports whether (partition, seq) landed strictly after offset's recorded watermark.
func PastCut(offset event.CheckpointOffset, partition int, seq int64) bool {
	covered, named := offset[partition]
	if !named {
		return true
	}
	return seq > covered
}

// DecodeFrameworkCheckpoint reads, decodes, and verifies a framework checkpoint fact in framework scope.
func DecodeFrameworkCheckpoint(ctx context.Context, tier *ledger.Tier, key event.EventID, partition int) (event.Event, event.Checkpoint, error) {
	stored, held, err := tier.Segments.GetEventInScope(ctx, durable.Framework(), key, partition)
	if err != nil {
		return event.Event{}, event.Checkpoint{}, err
	}
	if !held {
		return event.Event{}, event.Checkpoint{}, fmt.Errorf("%w: %s", ledger.ErrSegmentBodyMissing, key)
	}
	body, err := memory.DecodeEventBody(stored.Body)
	if err != nil {
		return event.Event{}, event.Checkpoint{}, err
	}
	evt := body.Event()
	evt.Key = key
	cp, stated := event.CheckpointOf(evt)
	if !stated {
		return event.Event{}, event.Checkpoint{}, fmt.Errorf("%w: %s", ErrUnreadable, key)
	}
	return evt, cp, nil
}

// DecodeSessionCheckpoint reads, decodes, and verifies a session checkpoint fact from rangeKey or partition storage.
func DecodeSessionCheckpoint(ctx context.Context, tier *ledger.Tier, rangeKey string, key event.EventID, partition int) (event.Event, event.Checkpoint, error) {
	var (
		stored ledger.StoredEvent
		held   bool
		err    error
	)
	if rangeKey != "" {
		stored, held, err = ledger.GetEventInRange(ctx, tier, rangeKey, key, partition)
	} else {
		stored, held, err = tier.Segments.GetEventInPartition(ctx, key, partition)
	}
	if err != nil {
		return event.Event{}, event.Checkpoint{}, err
	}
	if !held {
		return event.Event{}, event.Checkpoint{}, fmt.Errorf("%w: %s", ledger.ErrSegmentBodyMissing, key)
	}
	body, err := memory.DecodeEventBody(stored.Body)
	if err != nil {
		return event.Event{}, event.Checkpoint{}, err
	}
	evt := body.Event()
	evt.Key = key
	cp, stated := event.CheckpointOf(evt)
	if !stated {
		return event.Event{}, event.Checkpoint{}, fmt.Errorf("%w: %s", ErrUnreadable, key)
	}
	return evt, cp, nil
}

// DiscoverNewestCuts scans hot indexes for the newest framework cut and any session cuts strictly newer than it.
func DiscoverNewestCuts(
	ctx context.Context,
	tier *ledger.Tier,
	yieldSession func(partition int, session event.SessionID, key event.EventID, seq int64),
) (event.EventID, int, int64, bool, error) {
	if tier == nil {
		return "", 0, 0, false, nil
	}
	type slotKey struct {
		partition int
		session   event.SessionID
	}
	type refVal struct {
		key event.EventID
		seq int64
	}
	held := map[slotKey]refVal{}
	var fwKey event.EventID
	var fwPart int
	var fwSeq int64
	stated := false
	err := tier.Segments.EachHotIndexNewestFirstUntil(ctx, func(key event.EventID, partition int, seq int64, typ string, session event.SessionID) (bool, error) {
		if typ != event.TypeCheckpoint {
			return true, nil
		}
		if session == "" {
			if !stated {
				fwKey, fwPart, fwSeq, stated = key, partition, seq, true
			}
			return true, nil
		}
		sk := slotKey{partition: partition, session: session}
		if _, seen := held[sk]; !seen {
			held[sk] = refVal{key: key, seq: seq}
		}
		return true, nil
	})
	if err != nil {
		return "", 0, 0, false, err
	}
	if stated && len(held) > 0 {
		_, cp, err := DecodeFrameworkCheckpoint(ctx, tier, fwKey, fwPart)
		if err != nil {
			return "", 0, 0, false, err
		}
		for sk, rv := range held {
			if !PastCut(cp.Offset, sk.partition, rv.seq) {
				delete(held, sk)
			}
		}
	}
	if len(held) > 0 && yieldSession != nil {
		keys := make([]slotKey, 0, len(held))
		for sk := range held {
			keys = append(keys, sk)
		}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i].partition != keys[j].partition {
				return keys[i].partition < keys[j].partition
			}
			return keys[i].session < keys[j].session
		})
		for _, sk := range keys {
			rv := held[sk]
			yieldSession(sk.partition, sk.session, rv.key, rv.seq)
		}
	}
	return fwKey, fwPart, fwSeq, stated, nil
}

// FileClosing files a closing framework checkpoint within budget, treating deadline expiry as non-fatal degradation.
func FileClosing(
	ctx context.Context,
	budget time.Time,
	file func(context.Context) (event.EventID, bool, error),
	warnf func(string, ...any),
) error {
	if file == nil {
		return nil
	}
	cutCtx := context.WithoutCancel(ctx)
	if !budget.IsZero() {
		var cancel context.CancelFunc
		cutCtx, cancel = context.WithDeadline(cutCtx, budget)
		defer cancel()
	}
	if _, _, err := file(cutCtx); err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			if warnf != nil {
				warnf("tagent: the close reached its budget before the final checkpoint was filed: %v", err)
			}
			return nil
		}
		return fmt.Errorf("tagent: file the checkpoint the close owes: %w", err)
	}
	return nil
}

// DiscoverFilteredBootCuts locates the newest framework cut in framework scope and filters unopened dormant session ranges by byte watermarks, falling back to full cut discovery when watermarks are absent.
func DiscoverFilteredBootCuts(
	ctx context.Context,
	tier *ledger.Tier,
	noteFilter func(dormant map[string]bool, active []string, slotRanges map[int]map[event.SessionID]string),
	yieldSession func(partition int, session event.SessionID, key event.EventID, seq int64, rangeKey string),
) (event.EventID, int, int64, bool, error) {
	if tier == nil || tier.Segments == nil {
		return "", 0, 0, false, nil
	}
	fallback := func() (event.EventID, int, int64, bool, error) {
		return DiscoverNewestCuts(ctx, tier, func(partition int, session event.SessionID, key event.EventID, seq int64) {
			if yieldSession != nil {
				yieldSession(partition, session, key, seq, "")
			}
		})
	}
	var fwKey event.EventID
	var fwPart int
	var fwSeq int64
	stated := false
	err := tier.Segments.EachHotIndexInScopeNewestFirstUntil(ctx, durable.Framework(), func(key event.EventID, partition int, seq int64, typ string, session event.SessionID) (bool, error) {
		if typ == event.TypeCheckpoint && session == "" {
			fwKey, fwPart, fwSeq, stated = key, partition, seq, true
			return false, nil
		}
		return true, nil
	})
	if err != nil {
		return "", 0, 0, false, err
	}
	if !stated {
		return fallback()
	}
	stored, held, err := tier.Segments.GetEventInScope(ctx, durable.Framework(), fwKey, fwPart)
	if err != nil {
		return "", 0, 0, false, err
	}
	if !held {
		return fallback()
	}
	body, err := memory.DecodeEventBody(stored.Body)
	if err != nil {
		return "", 0, 0, false, err
	}
	evt := body.Event()
	evt.Key = fwKey
	cp, ok := event.CheckpointOf(evt)
	if !ok {
		return "", 0, 0, false, fmt.Errorf("%w: %s", ErrUnreadable, fwKey)
	}
	projAt, hasProj := findSliceNamed(cp.Slices, SliceProjection)
	if !hasProj {
		return fallback()
	}
	var projWire projectionWire
	if err := json.Unmarshal(cp.Slices[projAt].Payload, &projWire); err != nil {
		return "", 0, 0, false, fmt.Errorf("%w: %s", ErrUnreadable, fwKey)
	}
	if projWire.RangeWatermarks == nil {
		return fallback()
	}
	currMarks, err := ledger.StatSessionWatermarks(tier)
	if err != nil {
		return "", 0, 0, false, err
	}
	if currMarks == nil {
		return fallback()
	}
	covered := make(map[string]bool, len(projWire.Sessions))
	for _, s := range projWire.Sessions {
		addr := event.Address{AgentID: event.AgentID(s.Agent), SessionID: event.SessionID(s.Session)}
		if addr.IsComplete() {
			covered[ledger.SessionRangeKey(addr)] = true
		}
	}
	busy := busySessionRangesOf(cp.Slices)
	rangeKeys := make([]string, 0, len(currMarks))
	for key := range currMarks {
		rangeKeys = append(rangeKeys, key)
	}
	sort.Strings(rangeKeys)
	dormant := map[string]bool{}
	var active []string
	for _, key := range rangeKeys {
		recorded, hadWatermark := projWire.RangeWatermarks[key]
		if hadWatermark && covered[key] && recorded == currMarks[key] && !busy[key] {
			dormant[key] = true
			continue
		}
		active = append(active, key)
	}
	type slotKey struct {
		partition int
		session   event.SessionID
	}
	type cutRef struct {
		key      event.EventID
		seq      int64
		rangeKey string
	}
	slotRanges := map[int]map[event.SessionID]string{}
	heldCuts := map[slotKey]cutRef{}
	for _, rangeKey := range active {
		if err := ledger.EachHotIndexInRangeNewestFirstUntil(ctx, tier, rangeKey, func(key event.EventID, partition int, seq int64, typ string, session event.SessionID) (bool, error) {
			if session != "" {
				bySession := slotRanges[partition]
				if bySession == nil {
					bySession = map[event.SessionID]string{}
					slotRanges[partition] = bySession
				}
				bySession[session] = rangeKey
				if typ == event.TypeCheckpoint {
					sk := slotKey{partition: partition, session: session}
					if _, seen := heldCuts[sk]; !seen {
						heldCuts[sk] = cutRef{key: key, seq: seq, rangeKey: rangeKey}
					}
				}
			}
			return true, nil
		}); err != nil {
			return "", 0, 0, false, err
		}
	}
	for sk, ref := range heldCuts {
		if !PastCut(cp.Offset, sk.partition, ref.seq) {
			delete(heldCuts, sk)
		}
	}
	if noteFilter != nil {
		noteFilter(dormant, active, slotRanges)
	}
	if len(heldCuts) > 0 && yieldSession != nil {
		keys := make([]slotKey, 0, len(heldCuts))
		for sk := range heldCuts {
			keys = append(keys, sk)
		}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i].partition != keys[j].partition {
				return keys[i].partition < keys[j].partition
			}
			return keys[i].session < keys[j].session
		})
		for _, sk := range keys {
			ref := heldCuts[sk]
			yieldSession(sk.partition, sk.session, ref.key, ref.seq, ref.rangeKey)
		}
	}
	return fwKey, fwPart, fwSeq, true, nil
}

// findSliceNamed returns the index of the first checkpoint slice matching name.
func findSliceNamed(slices []event.CheckpointSlice, name string) (int, bool) {
	for at, slice := range slices {
		if slice.Name == name {
			return at, true
		}
	}
	return 0, false
}

// busyCompressWire decodes unanswered judgment counts per session from the compress checkpoint slice.
type busyCompressWire struct {
	Sessions []struct {
		Agent     string            `json:"agent"`
		Session   string            `json:"session"`
		Judgments []json.RawMessage `json:"judgments"`
	} `json:"sessions"`
}

// busyDeliveryWire decodes unsettled delivery entries per session from the delivery checkpoint slice.
type busyDeliveryWire struct {
	Attempts []struct {
		Agent   string `json:"agent"`
		Session string `json:"session"`
	} `json:"attempts"`
	Owed []struct {
		Agent   string `json:"agent"`
		Session string `json:"session"`
		State   string `json:"state"`
	} `json:"owed"`
}

// isSettledDeliveryState reports whether state names a terminal delivery receipt.
func isSettledDeliveryState(state string) bool {
	return state == "delivered" || state == "refused" || state == "retired"
}

// busySessionRangesOf returns session range keys carrying unsettled input rounds, pending compression judgments, or open deliveries in slices.
func busySessionRangesOf(slices []event.CheckpointSlice) map[string]bool {
	busy := map[string]bool{}
	if at, ok := findSliceNamed(slices, SliceInputs); ok {
		var wire inputsWire
		if json.Unmarshal(slices[at].Payload, &wire) == nil {
			for _, s := range wire.Sessions {
				addr := event.Address{AgentID: event.AgentID(s.Agent), SessionID: event.SessionID(s.Session)}
				if addr.IsComplete() && len(s.Inputs) > 0 {
					busy[ledger.SessionRangeKey(addr)] = true
				}
			}
		}
	}
	if at, ok := findSliceNamed(slices, SliceCompress); ok {
		var wire busyCompressWire
		if json.Unmarshal(slices[at].Payload, &wire) == nil {
			for _, s := range wire.Sessions {
				addr := event.Address{AgentID: event.AgentID(s.Agent), SessionID: event.SessionID(s.Session)}
				if addr.IsComplete() && len(s.Judgments) > 0 {
					busy[ledger.SessionRangeKey(addr)] = true
				}
			}
		}
	}
	if at, ok := findSliceNamed(slices, SliceDelivery); ok {
		var wire busyDeliveryWire
		if json.Unmarshal(slices[at].Payload, &wire) == nil {
			for _, s := range wire.Owed {
				addr := event.Address{AgentID: event.AgentID(s.Agent), SessionID: event.SessionID(s.Session)}
				if addr.IsComplete() && !isSettledDeliveryState(s.State) {
					busy[ledger.SessionRangeKey(addr)] = true
				}
			}
			for _, s := range wire.Attempts {
				addr := event.Address{AgentID: event.AgentID(s.Agent), SessionID: event.SessionID(s.Session)}
				if addr.IsComplete() {
					busy[ledger.SessionRangeKey(addr)] = true
				}
			}
		}
	}
	return busy
}
