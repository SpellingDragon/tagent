package state

import (
	"errors"
	"fmt"
	"sync"

	"github.com/SpellingDragon/tagent/api/event"
)

var (
	// ErrDecisionIdentityMissing reports an occupancy entry that carries no
	// invocation identity or no decision identity, so no decision slot could be
	// held for it.
	ErrDecisionIdentityMissing = errors.New("state: occupancy entry carries no decision identity")
	// ErrSlotHeld reports a session decision slot another invocation already
	// holds, so the second effective model decision is refused instead of
	// running beside the first.
	ErrSlotHeld = errors.New("state: the session decision slot is already held")
	// ErrSlotNotHeld reports a vacating of the session decision slot by an
	// invocation that does not hold it.
	ErrSlotNotHeld = errors.New("state: the named invocation holds no decision slot of the session")
)

// siteKey is one site's identity: the explicit address it serves and the
// runtime instance that owns it. The same address under another instance names
// another site.
type siteKey struct {
	addr     event.Address
	instance event.InstanceID
}

// occupant is the invocation whose effective model decision holds one session
// decision slot, beside the identity of that decision.
type occupant struct {
	invocation event.InvocationID
	decision   event.DecisionID
}

// Occupancy holds the execution occupancy of the session sites: the one model
// decision each site may have in flight.
type Occupancy struct {
	mu    sync.Mutex
	slots map[siteKey]occupant
}

// NewOccupancy returns an empty execution occupancy ledger: no session holds a
// decision slot.
func NewOccupancy() *Occupancy {
	return &Occupancy{
		slots: map[siteKey]occupant{},
	}
}

// Occupy takes the session decision slot of one site for the named invocation
// decision, so at most one effective model decision runs per session. A slot
// another invocation already holds refuses the second occupant by name.
func (o *Occupancy) Occupy(addr event.Address, instance event.InstanceID, invocation event.InvocationID, decision event.DecisionID) error {
	if invocation == "" || decision == "" {
		return ErrDecisionIdentityMissing
	}
	key, err := occupancyKey(addr, instance)
	if err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if held, ok := o.slots[key]; ok {
		return fmtSlotHeld(held)
	}
	o.slots[key] = occupant{invocation: invocation, decision: decision}
	return nil
}

// Vacate releases the session decision slot of one site, so the queued inputs
// of the session take their turn. The invocation named must be the one holding
// the slot; any other name is refused.
func (o *Occupancy) Vacate(addr event.Address, instance event.InstanceID, invocation event.InvocationID) error {
	key, err := occupancyKey(addr, instance)
	if err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	held, ok := o.slots[key]
	if !ok || held.invocation != invocation {
		return ErrSlotNotHeld
	}
	delete(o.slots, key)
	return nil
}

// Slot reports the invocation and decision holding the session decision slot of
// one site, or that no decision is in flight there.
func (o *Occupancy) Slot(addr event.Address, instance event.InstanceID) (event.InvocationID, event.DecisionID, bool) {
	key, err := occupancyKey(addr, instance)
	if err != nil {
		return "", "", false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	held, ok := o.slots[key]
	if !ok {
		return "", "", false
	}
	return held.invocation, held.decision, true
}

// occupancyKey returns the site identity one occupancy operation names, or the
// error naming why no site identity answers.
func occupancyKey(addr event.Address, instance event.InstanceID) (siteKey, error) {
	if !addr.IsComplete() {
		return siteKey{}, ErrIncompleteAddress
	}
	if instance == "" {
		return siteKey{}, ErrInstanceMissing
	}
	return siteKey{addr: addr, instance: instance}, nil
}

// fmtSlotHeld returns the named refusal of a second occupant beside the
// identity of the decision already in flight.
func fmtSlotHeld(held occupant) error {
	return fmt.Errorf("%w: %s holds it as decision %s", ErrSlotHeld, held.invocation, held.decision)
}
