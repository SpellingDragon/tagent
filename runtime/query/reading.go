// The read-only diagnostic projection reads the runtime through one port in
// three semantic units — configured agents, tracked session sites and
// single-ledger tasks — so an assembly supplies one reading per runtime.
package query

import (
	"context"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// Reading is the single read port the runtime inventory gathers through: the
// agents the static binding table configures, the tracked session sites and the
// tasks the task owner holds. Every method reads facts the owner already holds.
//   - Reading is the owner read port the assembly supplies once
//   - NewInventory(reads) gathers the runtime dimensions from that port at read time
//   - NewInventorySource(inventory) is the production ReadingSource over that inventory
//   - ReadingSource.Freeze answers one DetailSource beside the per-source watermarks of the same gathering
//   - DetailSource serves one frozen view: Order and DetailOf answer one identity at a time
//   - NewProjection(inventory, window) and NewBoundedProjection(source, window, budget) are the Projection over that source
//   - Projection.Snapshot, List and Detail read only frozen readings and never re-read the owners
//   - a frozen reading is immutable: later owner changes never reach it
//
// 红线清单（4 条）：
// MUST 每次调用都从持有该事实的 owner 现读，逐项如实返回或具名失败
// MUST 让源不可读的维度以具名拒绝回答，绝不以空明细冒充可读
// MUST NOT 记录、缓存或合成任何事实：读口自身不是第二个真源
// MUST NOT 放宽授权：越权对象被排除而非被改写
type Reading interface {
	// Agents reads the agent identities the static binding table configures.
	Agents(ctx context.Context) ([]event.AgentID, error)
	// Sites reads every tracked session site beside the call currently holding
	// the site's execution slot.
	Sites(ctx context.Context) ([]SiteReading, error)
	// Tasks reads every task the task owner holds: its declaration, status,
	// reflow consumption flag and settled result event identity.
	Tasks(ctx context.Context) ([]TaskReading, error)
}

// SiteReading is one session site's residency and occupancy reading, keeping
// the site address, owning instance and held execution slot together in one
// reading.
type SiteReading struct {
	// Address is the explicit agent session the site serves.
	Address event.Address
	// Instance is the runtime instance that owns the site.
	Instance event.InstanceID
	// Invocation names the invocation whose call holds the site's execution
	// slot; it is empty when nobody holds the slot.
	Invocation event.InvocationID
	// Decision names the decision holding the site's execution slot; it is
	// empty when nobody holds the slot.
	Decision event.DecisionID
	// Held reports whether anyone holds the site's execution slot at all.
	Held bool
}

// TaskReading is one single-ledger task as its owner holds it: the admission
// declaration, current lifecycle status, reflow consumption flag and settled
// result event identity.
type TaskReading struct {
	// TaskID names the task the reading describes.
	TaskID event.TaskID
	// Spec is the admission declaration of the task.
	Spec task.Spec
	// Status is the status the task currently stands in.
	Status task.Status
	// Consumed reports whether the originating session consumed the task's reflow.
	Consumed bool
	// ResultEvent names the result event recorded when the task settled.
	ResultEvent event.EventID
}
