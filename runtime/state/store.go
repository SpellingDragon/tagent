// Package state is the runtime's state owner: it establishes the agent and
// session sites an explicit address names, closes a session's own side, and
// accepts the notifications a task intends to deliver.
//
// The package holds the static read-only binding table and the session sites,
// and an executor reads a binding for one request rather than keeping a second
// writable source of its own. The store, the send seam and the durable commit
// are the behaviour behind the ports.
package state

import (
	"context"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// Store is the state owner's shared face: the composition root establishes the
// agent and session sites here, closes a session's own side, and forwards the
// notifications a task intends to deliver.
//
// The redline list (2 rules):
// MUST establish the shared face before any request reads a binding.
// MUST NOT default an address to a most-recent session or drop the accepted obligations of a closed site.
type Store interface {
	// Establish creates the session site for one explicit (agent, session)
	// address on the given runtime instance and returns it. The address is never
	// defaulted to a most-recent session, and rebuilding an agent under the same
	// name yields a different instance.
	Establish(ctx context.Context, addr event.Address, instance event.InstanceID) (*Session, error)

	// CloseSession closes the session's own side: new input is refused while the
	// accepted obligations of the site are kept for a recoverable path.
	CloseSession(ctx context.Context, addr event.Address) error

	// AcceptNotice accepts one notification into the mailbox of the target
	// session. Acceptance is idempotent by the notification's stable identity,
	// so a replayed delivery records no second fact, and acceptance never waits
	// for a slow model decision.
	AcceptNotice(ctx context.Context, notice task.Notice) error
}
