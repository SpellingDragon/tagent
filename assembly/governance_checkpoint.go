// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
package assembly

import (
	"context"

	"github.com/SpellingDragon/tagent/features/evolution/governance"
	pkgcheckpoint "github.com/SpellingDragon/tagent/runtime/checkpoint"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
)

func hostApprovalSeat(seated bool) []approval.ApprovalOption {
	return pkgcheckpoint.ApprovalSeatOptions(seated)
}

func (h *Host) seatGovernance(ctx context.Context, seat *governance.StateSeat) error {
	if h == nil || h.run == nil || seat == nil {
		return nil
	}
	return pkgcheckpoint.SeatGovernanceSlice(ctx, h.run.tier, h.run.StateRegistry(), h.run.RegisterStateSlice, seat)
}
