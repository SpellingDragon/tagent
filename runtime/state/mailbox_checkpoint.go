// The mailbox stateful consumer: the notifications the mailbox still owes a
// delivery for, stated as explicit JSON per scope and restored as one whole
// replacement of that scope's mailbox.
package state

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// StateSliceMailbox is the name the mailbox consumer is keyed by.
const StateSliceMailbox = "mailbox"

// MailboxConsumer is the mailbox's recoverable state under the standard
// plugin.StatefulConsumer contract.
type MailboxConsumer struct {
	store *MemoryStore
}

var _ plugin.StatefulConsumer = (*MailboxConsumer)(nil)

// NewMailboxConsumer returns the mailbox stateful consumer over one store.
func NewMailboxConsumer(store *MemoryStore) *MailboxConsumer {
	return &MailboxConsumer{store: store}
}

// mailboxSliceWire is the payload of the mailbox slice: every notification the
// mailbox still owes, with the routing it froze. Owed is always encoded as a
// list, so an empty mailbox states an explicit empty list rather than null.
type mailboxSliceWire struct {
	Owed []task.OutboxNotice `json:"owed"`
}

// Name reports the consumer name the mailbox slice is keyed by.
func (c *MailboxConsumer) Name() string { return StateSliceMailbox }

// Apply accepts one committed fact of the scope. Mailbox state is restored
// from its explicit snapshot and the durable delivery account; ordinary
// business facts carry no mailbox delta.
func (c *MailboxConsumer) Apply(ctx context.Context, scope event.Address, record plugin.CommittedFact) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_ = scope
	_ = record
	return nil
}

// Snapshot states every notification the mailbox still owes a delivery for in
// the named scope. A framework scope states every owed notification; a session
// scope states the notifications routed to that address. An empty mailbox
// always answers a non-null JSON payload carrying an empty list.
func (c *MailboxConsumer) Snapshot(ctx context.Context, scope event.Address) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	wire := mailboxSliceWire{Owed: []task.OutboxNotice{}}
	if c.store != nil && c.store.consumptions != nil {
		for _, notice := range c.store.consumptions.OwedNotices() {
			if scope.IsComplete() && notice.Notice.Target != scope {
				continue
			}
			wire.Owed = append(wire.Owed, notice)
		}
	}
	return json.Marshal(wire)
}

// Restore replaces the whole mailbox state of one scope with the stated
// obligations and the obligations the durable account still owes for that
// scope. Notifications the account already answered (consumed or refused) are
// not seated again.
func (c *MailboxConsumer) Restore(ctx context.Context, scope event.Address, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var wire mailboxSliceWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return fmt.Errorf("state: decode the mailbox slice: %w", err)
	}
	if c.store == nil {
		return nil
	}
	owed, err := c.owedOfWork(ctx, scope, wire.Owed)
	if err != nil {
		return err
	}
	c.store.resetMailboxScope(scope)
	return c.store.foldOwed(ctx, owed)
}

// owedOfWork answers the obligations one restore seats: the stated entries and
// the account's owed entries for the scope, deduplicated by notice identity and
// skipping every notification already settled by the durable account.
func (c *MailboxConsumer) owedOfWork(ctx context.Context, scope event.Address, stated []task.OutboxNotice) ([]task.OutboxNotice, error) {
	owed := make([]task.OutboxNotice, 0, len(stated))
	seen := make(map[noticeKey]bool, len(stated))
	fold := func(entry task.OutboxNotice) error {
		if scope.IsComplete() && entry.Notice.Target != scope {
			return nil
		}
		key := noticeKeyOf(entry.Notice.Notice)
		if seen[key] {
			return nil
		}
		seen[key] = true
		if c.store != nil && c.store.consumptions != nil {
			settled, err := c.store.consumptions.settled(ctx, entry.Notice.Notice)
			if err != nil {
				return err
			}
			if settled {
				return nil
			}
		}
		owed = append(owed, entry)
		return nil
	}
	for _, entry := range stated {
		if err := fold(entry); err != nil {
			return nil, err
		}
	}
	if c.store != nil && c.store.consumptions != nil {
		for _, entry := range c.store.consumptions.OwedNotices() {
			if err := fold(entry); err != nil {
				return nil, err
			}
		}
	}
	return owed, nil
}
