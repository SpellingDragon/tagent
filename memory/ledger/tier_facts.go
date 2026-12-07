// 契约: docs/wiki/reliability/durable-delivery.md#envelope-states
//
// TierFacts is the durable fact surface of one opened tier: put, prefix scan,
// the point read of one key and the sync barrier a commit reports its success
// behind. It commits through the same atomic
// store engine the tier's segment store uses, so the replay and the durable task
// commit share one database with the events already stored there. Its fact-log
// signatures carry the shared durable scope beside built-in types, so it matches
// the durable fact-log port of api/durable structurally: a caller names the range
// of one fact — the session it belongs to or the framework range — and this tier
// carries it to the engine unchanged instead of deriving one from the key.
package ledger

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/SpellingDragon/tagent/api/durable"
)

// TierFacts is the durable fact surface of one opened tier.
type TierFacts struct {
	kv AtomicStore
}

// TierFactLog returns the durable fact surface of one opened tier, so a durable
// commit and a replay run on the same engine the tier's events are committed
// through — no second database is introduced for either.
func TierFactLog(tier *Tier) *TierFacts {
	return &TierFacts{kv: tier.Segments.kv}
}

// In returns the fact surface of this tier bound to one range: every write it
// admits and every read it answers states that range alone, so a global consumer
// — the configuration chain, governance, the attention chain and the approval
// records — pays its own range's WAL instead of every session's.
//   - The bound face answers the prefix subset its own range holds, and a key held by another range is answered as absent, because that key's range is the one this face does not read
//   - A write whose scope is another range is refused by name before any key is staged, so a face never carries a fact its readers do not ask it for
//   - An engine that is not a storage root — the in-memory tier, the file tier, or an engine a caller wrapped at the seam — states one range of its own, so the face answers that engine's own read
func (l TierFacts) In(scope durable.Scope) durable.FactLog {
	return boundFacts{kv: l.kv, scope: scope}
}

// ErrBoundScopeMismatch reports a write whose scope is not the range one bound
// fact face answers: the face states one range, so a fact of another range is
// refused by name before any key is staged instead of landing where no reader of
// this face asks for it.
var ErrBoundScopeMismatch = errors.New("memory: the write names another scope than the range this fact face is bound to")

// boundFacts is the fact surface of one opened tier bound to one range: a put
// carries exactly that range, a scan and a point read answer only that range's
// WAL, and the barrier covers everything staged through the face.
type boundFacts struct {
	kv    AtomicStore
	scope durable.Scope
}

// boundFacts fills the durable fact-log port of api/durable.
var _ durable.FactLog = boundFacts{}

// Put stages one key and its value under the one scope this face answers, and
// refuses by name a scope that names no range, an incomplete session, or another
// range than the bound one before the key is staged.
func (b boundFacts) Put(ctx context.Context, scope durable.Scope, key string, value []byte) error {
	if err := b.scope.Validate(); err != nil {
		return err
	}
	if err := scope.Validate(); err != nil {
		return err
	}
	if !sameRange(scope, b.scope) {
		return fmt.Errorf("%w: the face answers %s, the write states %s", ErrBoundScopeMismatch, b.scope, scope)
	}
	return b.kv.Commit(ctx, Batch{Owner: scope, Puts: []Pair{{Key: key, Value: value}}})
}

// Scan returns the pairs of this face's own range under the key prefix, and
// answers no pair of another range: the range's WAL is the one this read opens,
// so a consumer that folds one range never pays the WALs of every session.
func (b boundFacts) Scan(ctx context.Context, prefix string) (map[string][]byte, error) {
	view, err := b.readRange(ctx)
	if err != nil {
		return nil, err
	}
	if view == nil {
		return map[string][]byte{}, nil
	}
	pairs, err := view.Read(ctx, Fetch{Prefix: prefix})
	if err != nil {
		return nil, err
	}
	found := make(map[string][]byte, len(pairs))
	for _, pair := range pairs {
		found[pair.Key] = pair.Value
	}
	return found, nil
}

// Get answers the value this face's own range holds under one key and whether it
// holds one: a key another range holds is answered as absent, because this read
// opens that one range's WAL and never the ranges beside it.
func (b boundFacts) Get(ctx context.Context, key string) ([]byte, bool, error) {
	view, err := b.readRange(ctx)
	if err != nil || view == nil {
		return nil, false, err
	}
	if held, journal := view.(*journalKV); journal && !held.answersKey(key) {
		return nil, false, nil
	}
	pairs, err := view.Read(ctx, Fetch{Key: key})
	if err != nil || len(pairs) == 0 {
		return nil, false, err
	}
	return pairs[0].Value, true, nil
}

// Sync completes the write barrier over everything staged so far.
func (b boundFacts) Sync(ctx context.Context) error {
	return b.kv.Commit(ctx, Batch{})
}

// readRange answers the store this face reads, and nil when its range holds no
// WAL yet: the one range's own view of a storage root, and the engine itself
// beside an engine that states no ranges.
//   - The range's WAL is opened only when the storage root already holds one, so a
//     read of a range no commit wrote files no WAL a later reader would take as one
func (b boundFacts) readRange(ctx context.Context) (AtomicStore, error) {
	if err := b.scope.Validate(); err != nil {
		return nil, err
	}
	root, journal := b.kv.(*journalKV)
	if !journal || !root.holdsRanges() {
		return b.kv, nil
	}
	key, err := rangeKeyOfScope(b.scope)
	if err != nil {
		return nil, err
	}
	name := journalFileName
	if key == frameworkRangeKey {
		name = frameworkJournalFileName
	}
	if !rangeHoldsLog(filepath.Join(root.root, filepath.FromSlash(key)), name) {
		return nil, nil
	}
	return root.rangeView(ctx, key)
}

// rangeKeyOfScope answers the directory one scope's WAL is filed in, the same
// range a batch naming that scope commits under: the session leaf of one
// complete address, or the framework range.
func rangeKeyOfScope(scope durable.Scope) (string, error) {
	if err := scope.Validate(); err != nil {
		return "", err
	}
	if addr, session := scope.Address(); session {
		return sessionRangeKey(addr), nil
	}
	return frameworkRangeKey, nil
}

// sameRange reports whether two scopes name one range: the framework range for
// both, or the same complete session address for both.
func sameRange(left, right durable.Scope) bool {
	leftAddr, leftSession := left.Address()
	rightAddr, rightSession := right.Address()
	if leftSession != rightSession {
		return false
	}
	return !leftSession || leftAddr == rightAddr
}

// Put stages one key and its value under the scope the fact belongs to, refusing
// by name a scope that names no range or an incomplete session before the key is
// staged: a fact whose range cannot be stated is never answered with one the
// caller did not name.
func (l TierFacts) Put(ctx context.Context, scope durable.Scope, key string, value []byte) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	return l.kv.Commit(ctx, Batch{Owner: scope, Puts: []Pair{{Key: key, Value: value}}})
}

// Scan returns every stored pair under the key prefix as key and value. This
// surface carries no scope of its own, so the scan is the explicit cross-range
// read: it answers every range that holds the prefix, and a consumer that reads
// one range alone reads through the face In binds to it.
func (l TierFacts) Scan(ctx context.Context, prefix string) (map[string][]byte, error) {
	pairs, err := l.kv.Read(ctx, Fetch{Prefix: prefix})
	if err != nil {
		return nil, err
	}
	found := make(map[string][]byte, len(pairs))
	for _, pair := range pairs {
		found[pair.Key] = pair.Value
	}
	return found, nil
}

// Get answers the value held under one key, and whether the log holds it: the
// point read a caller that names its own keys pays instead of a prefix scan, so
// the read costs the one value and the probe that locates it.
func (l TierFacts) Get(ctx context.Context, key string) ([]byte, bool, error) {
	pairs, err := l.kv.Read(ctx, Fetch{Key: key})
	if err != nil || len(pairs) == 0 {
		return nil, false, err
	}
	return pairs[0].Value, true, nil
}

// Sync completes the write barrier over everything staged so far.
func (l TierFacts) Sync(ctx context.Context) error {
	return l.kv.Commit(ctx, Batch{})
}
