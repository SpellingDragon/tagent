// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
package assembly

import (
	"context"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory/ledger"
	pkgcheckpoint "github.com/SpellingDragon/tagent/runtime/checkpoint"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
)

type tasksStateSlice struct {
	run      *Run
	registry *task.MemoryRegistry
	receipts task.SettleAccount
	account  *state.DurableCommit
	tier     *ledger.Tier
}

func (s tasksStateSlice) StateName() string { return checkpointSliceTasks }

func (s tasksStateSlice) SnapshotState(ctx context.Context) ([]byte, error) {
	return pkgcheckpoint.SnapshotTasksSlice(ctx, s.registry, s.receipts)
}

func (s tasksStateSlice) RestoreState(ctx context.Context, payload []byte) error {
	return pkgcheckpoint.RestoreTasksSlice(ctx, s.registry, s.receipts, payload)
}

func (s tasksStateSlice) SeatRestore(ctx context.Context, slices []event.CheckpointSlice) error {
	return pkgcheckpoint.SeatTasksRestore(ctx, s.StateName(), s.account, slices, func(callCtx context.Context) (map[string]struct{}, error) {
		return s.run.tailFactKeys(callCtx, s.tier)
	}, assemblyInfo)
}
