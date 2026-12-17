package state

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"

	"github.com/SpellingDragon/tagent/api/event"
)

// ErrSkillLedgerUnwired reports a skill loaded outside any request boundary:
// no ledger and address travelled on the context, so there is nowhere the load
// could be recorded.
var ErrSkillLedgerUnwired = errors.New("state: no skill ledger is carried on this context")

// ErrSkillNameMissing reports a skill load naming no skill.
var ErrSkillNameMissing = errors.New("state: the loaded skill names no skill")

// LoadedSkill is one skill body loaded into an instance-scoped skill ledger:
// the address whose session loaded it, the skill name, the body and its content
// version beside any free-form metadata the loader recorded.
type LoadedSkill struct {
	Address  event.Address     `json:"address"`
	Name     string            `json:"name"`
	Body     string            `json:"body"`
	Version  string            `json:"version,omitempty"`
	Metadata map[string]string `json:"metadata,omitempty"`
}

// SkillLedger keeps the skills loaded for each complete session address of one
// binding table. It is owned by one Bindings instance and keeps no package-level
// state, so two binding tables created for the same agent identities stay
// isolated.
type SkillLedger struct {
	mu      sync.RWMutex
	entries map[event.Address]map[string]LoadedSkill
}

// NewSkillLedger returns an empty instance-scoped skill ledger.
func NewSkillLedger() *SkillLedger {
	return &SkillLedger{entries: map[event.Address]map[string]LoadedSkill{}}
}

// cloneLoadedSkill copies one loaded skill so callers never share its map.
func cloneLoadedSkill(skill LoadedSkill) LoadedSkill {
	if skill.Metadata == nil {
		return skill
	}
	meta := make(map[string]string, len(skill.Metadata))
	for key, value := range skill.Metadata {
		meta[key] = value
	}
	skill.Metadata = meta
	return skill
}

// Record stores one loaded skill under its complete address and skill name,
// replacing the prior body of that same (address, name) pair.
func (l *SkillLedger) Record(addr event.Address, skill LoadedSkill) error {
	if l == nil {
		return ErrSkillLedgerUnwired
	}
	if !addr.IsComplete() {
		return fmt.Errorf("%w: agent %q session %q", ErrIncompleteAddress, addr.AgentID, addr.SessionID)
	}
	if skill.Name == "" {
		return ErrSkillNameMissing
	}
	skill.Address = addr
	skill = cloneLoadedSkill(skill)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.entries == nil {
		l.entries = map[event.Address]map[string]LoadedSkill{}
	}
	held := l.entries[addr]
	if held == nil {
		held = map[string]LoadedSkill{}
		l.entries[addr] = held
	}
	held[skill.Name] = skill
	return nil
}

// Get reports the loaded skill recorded for one address and name.
func (l *SkillLedger) Get(addr event.Address, name string) (LoadedSkill, bool) {
	if l == nil {
		return LoadedSkill{}, false
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	skill, ok := l.entries[addr][name]
	if !ok {
		return LoadedSkill{}, false
	}
	return cloneLoadedSkill(skill), true
}

// SkillsFor answers every skill loaded for one address in skill-name order.
func (l *SkillLedger) SkillsFor(addr event.Address) []LoadedSkill {
	if l == nil {
		return nil
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	held := l.entries[addr]
	if len(held) == 0 {
		return nil
	}
	names := make([]string, 0, len(held))
	for name := range held {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]LoadedSkill, 0, len(names))
	for _, name := range names {
		out = append(out, cloneLoadedSkill(held[name]))
	}
	return out
}

// Names answers the loaded skill names of one address in name order.
func (l *SkillLedger) Names(addr event.Address) []string {
	if l == nil {
		return nil
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	held := l.entries[addr]
	if len(held) == 0 {
		return nil
	}
	names := make([]string, 0, len(held))
	for name := range held {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// skillScope is the context-carried ledger and address one tool call runs
// under, so a skill load tool records its body into the request's own binding
// ledger without holding a package-level map.
type skillScope struct {
	ledger *SkillLedger
	addr   event.Address
}

type skillScopeKey struct{}

// WithSkillLedger carries the instance ledger and request address on ctx.
func WithSkillLedger(ctx context.Context, ledger *SkillLedger, addr event.Address) context.Context {
	return context.WithValue(ctx, skillScopeKey{}, skillScope{ledger: ledger, addr: addr})
}

// RecordLoadedSkill records the skill load carried by ctx into the ledger that
// ctx names. A tool that runs under a request boundary calls this after a
// successful skill load; it answers an error when no ledger travelled on ctx.
func RecordLoadedSkill(ctx context.Context, skill LoadedSkill) error {
	scope, ok := ctx.Value(skillScopeKey{}).(skillScope)
	if !ok || scope.ledger == nil {
		return ErrSkillLedgerUnwired
	}
	if skill.Address.IsZero() {
		skill.Address = scope.addr
	}
	return scope.ledger.Record(scope.addr, skill)
}
