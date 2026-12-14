// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
package checkpoint

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
)

// SnapshotTasksSlice captures the task registry checkpoint augmented with durable settlement receipts.
func SnapshotTasksSlice(ctx context.Context, registry *task.MemoryRegistry, receipts task.SettleAccount) ([]byte, error) {
	if registry == nil {
		return []byte("null"), nil
	}
	payload, err := registry.SnapshotCheckpoint(ctx)
	if err != nil {
		return nil, err
	}
	return task.StateSettleAccount(ctx, payload, receipts)
}

// RestoreTasksSlice restores task registry state from payload and binds its chain source when available.
func RestoreTasksSlice(ctx context.Context, registry *task.MemoryRegistry, receipts task.SettleAccount, payload []byte) error {
	if registry == nil {
		return nil
	}
	if chains, held := receipts.(task.ChainSource); held {
		registry.RestoreChainSource(chains)
	}
	return registry.RestoreCheckpoint(ctx, payload)
}

// SeatTasksRestore seats the durable task commit account from stated checkpoint slices and tail fact keys.
func SeatTasksRestore(
	ctx context.Context,
	sliceName string,
	account *state.DurableCommit,
	slices []event.CheckpointSlice,
	readTail func(context.Context) (map[string]struct{}, error),
	infof func(string, ...any),
) error {
	if account == nil {
		return nil
	}
	var stated json.RawMessage
	for _, slice := range slices {
		if slice.Name == sliceName {
			stated = slice.Payload
			break
		}
	}
	var tail map[string]struct{}
	if len(stated) > 0 && readTail != nil {
		var err error
		tail, err = readTail(ctx)
		if err != nil {
			return fmt.Errorf("tagent: walk the commit order of the task account: %w", err)
		}
	}
	if err := account.Seat(ctx, stated, tail); err != nil {
		return fmt.Errorf("tagent: seat the durable task account of the checkpoint: %w", err)
	}
	if infof != nil {
		scans := account.LoadStats().Scans
		keys := 0
		for _, scan := range scans {
			keys += scan.Keys
		}
		cut := "none"
		if tail != nil {
			cut = strconv.Itoa(len(tail))
		}
		infof("tagent: boot seated the task account tasks=%d tail=%s reads=%d keys=%d",
			len(account.TaskIDs()), cut, len(scans), keys)
	}
	return nil
}

// ApprovalSeatOptions returns the approval seat option slice when seated is enabled.
func ApprovalSeatOptions(seated bool) []approval.ApprovalOption {
	if !seated {
		return nil
	}
	return []approval.ApprovalOption{approval.WithApprovalSeat()}
}

// SeatGovernanceSlice registers the governance state seat, triggers empty restore when unstated, and binds framework durable facts.
func SeatGovernanceSlice(
	ctx context.Context,
	tier *ledger.Tier,
	registry *state.StateRegistry,
	register func(state.Stateful) (func() error, error),
	seat interface {
		state.Stateful
		Bind(context.Context, durable.FactLog) error
	},
) error {
	if seat == nil || (reflect.ValueOf(seat).Kind() == reflect.Ptr && reflect.ValueOf(seat).IsNil()) || registry == nil || register == nil {
		return nil
	}
	stated := false
	for _, pending := range registry.PendingRestore() {
		if pending == seat.StateName() {
			stated = true
			break
		}
	}
	if _, err := register(seat); err != nil {
		return err
	}
	if !stated {
		if err := seat.RestoreState(ctx, nil); err != nil {
			return err
		}
	}
	var log durable.FactLog
	if tier != nil {
		log = ledger.TierFactLog(tier).In(durable.Framework())
	}
	return seat.Bind(ctx, log)
}

func (c *Consumer) ensureFilerLocked() {
	if c.cpDue == nil {
		c.cpDue = make(chan struct{}, 1)
	}
	if c.cpStop == nil {
		c.cpStop = make(chan struct{})
	}
	if c.cpDone == nil {
		c.cpDone = make(chan struct{})
	}
}

// RequestSessionCheckpoint enqueues addr for asynchronous session checkpoint filing.
func (c *Consumer) RequestSessionCheckpoint(addr event.Address) {
	if c == nil || !addr.IsComplete() {
		return
	}
	c.stateMu.Lock()
	if c.filerStopped {
		c.stateMu.Unlock()
		return
	}
	c.ensureFilerLocked()
	due := c.cpDue
	if c.cpPending == nil {
		c.cpPending = map[event.Address]struct{}{}
	}
	c.cpPending[addr] = struct{}{}
	c.stateMu.Unlock()
	select {
	case due <- struct{}{}:
	default:
	}
}

func (c *Consumer) takeSessionDue() []event.Address {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	if len(c.cpPending) == 0 {
		return nil
	}
	pending := make([]event.Address, 0, len(c.cpPending))
	for addr := range c.cpPending {
		pending = append(pending, addr)
	}
	c.cpPending = nil
	SortAddresses(pending)
	return pending
}

// StartFiler launches the asynchronous session checkpoint filer loop once.
func (c *Consumer) StartFiler(ctx context.Context, file func(context.Context, event.Address) error, onErr func(event.Address, error)) {
	if c == nil || file == nil {
		return
	}
	c.stateMu.Lock()
	if c.filerStarted || c.filerStopped {
		c.stateMu.Unlock()
		return
	}
	c.filerStarted = true
	c.ensureFilerLocked()
	due := c.cpDue
	stop := c.cpStop
	done := c.cpDone
	c.stateMu.Unlock()

	go func() {
		defer c.cpDoneOnce.Do(func() { close(done) })
		bg := context.WithoutCancel(ctx)
		for {
			select {
			case <-stop:
				return
			default:
			}
			select {
			case <-stop:
				return
			case <-due:
			}
			for _, addr := range c.takeSessionDue() {
				if err := file(bg, addr); err != nil && onErr != nil {
					onErr(addr, err)
				}
			}
		}
	}()
}

// StopFiler halts any running session checkpoint filer loop and awaits exit.
func (c *Consumer) StopFiler() {
	if c == nil {
		return
	}
	c.stateMu.Lock()
	c.ensureFilerLocked()
	started := c.filerStarted
	c.filerStopped = true
	stop := c.cpStop
	done := c.cpDone
	c.stateMu.Unlock()
	c.cpStopOnce.Do(func() { close(stop) })
	if started {
		<-done
	}
}

// NoteFiled records the latest framework checkpoint key, watermark offset, and slice set.
func (c *Consumer) NoteFiled(key event.EventID, offset event.CheckpointOffset, presentSlices []string) {
	if c == nil {
		return
	}
	c.stateMu.Lock()
	c.filed = key
	c.offset = CopyOffset(offset)
	if presentSlices != nil {
		present := make(map[string]bool, len(presentSlices))
		for _, name := range presentSlices {
			present[name] = true
		}
		c.checkpointSlices = present
	}
	c.stateMu.Unlock()
}

// Filed returns the latest recorded framework checkpoint key and watermark offset.
func (c *Consumer) Filed() (event.EventID, event.CheckpointOffset) {
	if c == nil {
		return "", nil
	}
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return c.filed, CopyOffset(c.offset)
}

// CheckpointCut returns a copy of the framework checkpoint watermark when slice participated.
func (c *Consumer) CheckpointCut(slice string) event.CheckpointOffset {
	if c == nil {
		return nil
	}
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	if len(c.offset) == 0 || !c.checkpointSlices[slice] {
		return nil
	}
	return CopyOffset(c.offset)
}

// CopyLandedOffsets raises each partition entry in dst to at least the restored framework offset.
func (c *Consumer) CopyLandedOffsets(dst map[int]int64) {
	if c == nil || dst == nil {
		return
	}
	c.stateMu.Lock()
	for part, seq := range c.offset {
		if seq > dst[part] {
			dst[part] = seq
		}
	}
	c.stateMu.Unlock()
}

// RecordSessionCut records a restored per-session checkpoint offset for a partition+session slot.
func (c *Consumer) RecordSessionCut(partition int, session event.SessionID, offset event.CheckpointOffset) {
	if c == nil || len(offset) == 0 {
		return
	}
	c.stateMu.Lock()
	if c.sessionCuts == nil {
		c.sessionCuts = map[slotKey]event.CheckpointOffset{}
	}
	c.sessionCuts[slotKey{partition: partition, session: session}] = CopyOffset(offset)
	c.stateMu.Unlock()
}

// SessionCut looks up a recorded per-session checkpoint offset for a partition+session slot.
func (c *Consumer) SessionCut(partition int, session event.SessionID) (event.CheckpointOffset, bool) {
	if c == nil || session == "" {
		return nil, false
	}
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	off, ok := c.sessionCuts[slotKey{partition: partition, session: session}]
	if !ok {
		return nil, false
	}
	return CopyOffset(off), true
}
