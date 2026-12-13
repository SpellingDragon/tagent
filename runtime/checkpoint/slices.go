// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
package checkpoint

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/features/evolution/governance"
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
	seat *governance.StateSeat,
) error {
	if seat == nil || registry == nil || register == nil {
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
