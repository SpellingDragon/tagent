package durable // import "github.com/SpellingDragon/tagent/api/durable"

Package durable holds the durable fact surface every fact ledger is written
through and replayed from: one key stages one fact under the range that fact
belongs to, a prefix scan replays the facts a log already holds, and the
sync barrier is where a caller may report durable success. The surface is a
write-and-read obligation, not a fact family and not an engine: it names no fact
it stores, offers no delete and no key order, and so a ledger of task facts,
of governance events and of approval attention facts all speak it alike.
Its signatures carry Scope beside built-in types, so every ledger that fills it
states the range of what it writes, and the memory tier's key-value port fills
it by carrying the same Scope.

A log that also answers one key by name states that read through its own method,
and a caller naming its own keys asks for it through the narrow capability its
consumer declares, so this surface stays the obligation every backend satisfies
while a point read costs the one key where the log states it. A point read that
crosses the active WAL and the history log answers in one order — the chain's
newest statement first — and names its failures apart: ErrOriginalMissing for
a key no statement carries, ErrArchiveMissing for a stated history file the
storage does not hold, and ErrArchiveCorrupt for bytes that contradict their
frame. A storage that cannot be read is never answered as a fact that does not
exist.

VARIABLES

var ErrScopeIncomplete = errors.New("durable: the write names an incomplete session scope")
    ErrScopeIncomplete reports a session scope whose address names only an agent
    or only a session, so the range it states is not a session any read could
    address.

var ErrScopeMissing = errors.New("durable: the write names no scope")
    ErrScopeMissing reports a write that names no range: the zero Scope reached
    a log, so the caller stated neither a session nor the framework range.

var ErrScopeOwnerMismatch = errors.New("durable: the fact states another range than its owner names")
    ErrScopeOwnerMismatch reports a fact whose stated scope and its original's
    owner disagree: a session scope must name the owner's exact address,
    and a framework scope must not name a session at all.

TYPES

type FactLog interface {
	// Put stages one key and its value under the scope the fact belongs to.
	Put(ctx context.Context, scope Scope, key string, value []byte) error
	// Scan returns every stored pair under the key prefix as key and value. A
	// scan bound to one scope answers the prefix subset that scope's range holds
	// and never a pair another range holds; a scan carrying no scope is the
	// explicit cross-range read, billed by the ranges that hold the prefix.
	Scan(ctx context.Context, prefix string) (map[string][]byte, error)
	// Sync completes the write barrier over everything staged so far, so a
	// caller reports durable success only behind a barrier that returned.
	Sync(ctx context.Context) error
}
    FactLog is the durable fact surface a ledger stores facts through: put,
    prefix scan and the sync barrier a commit reports its success behind.

    The redline list (4 rules): MUST stage one key and its value under the
    scope the caller names, without claiming it durable. MUST refuse a scope
    that names no range or an incomplete session before it stages a key.
    MUST complete the write barrier over everything staged before anyone reports
    durable success. MUST NOT report staged bytes as stored, nor answer a
    prefix scan with a subset of the pairs the range it answers holds under that
    prefix.

type Scope struct {
	// Has unexported fields.
}
    Scope names the one range of facts a write belongs to: the session range of
    one complete address, or the framework range every global consumer folds.

    A Scope carries exactly the two values its constructors state. The zero
    Scope names no range at all, so a caller that forgot to name one is refused
    by validating it, never answered with a default range of its own.

func Framework() Scope
    Framework names the framework range: the facts whose consumers fold them
    globally — the configuration chain, governance events, approval attention
    facts and approval request records — held apart from every session's facts
    because no session's maintenance may rewrite them.

func Session(addr event.Address) Scope
    Session names the range of one session: the facts its own recovery reads,
    written under the complete (agent, session) address that owns them.
    An address that names no agent or no session states an incomplete range:
    the write refuses it by name, because neither a default nor a most-recent
    session stands in for the one the caller meant.

func (s Scope) Address() (event.Address, bool)
    Address answers the session address a session scope names, and whether the
    scope names a session at all: the framework range and the zero Scope name
    none.

func (s Scope) IsZero() bool
    IsZero reports whether the scope names no range, which is the state a write
    refuses as ErrScopeMissing.

func (s Scope) Matches(owner event.Address) error
    Matches answers nil when the original owner a fact carries belongs to the
    range the scope names, and otherwise the named mismatch.

func (s Scope) String() string
    String names the range as text, so a log's refusal or report states it.

func (s Scope) Validate() error
    Validate answers nil for a scope a write may use, and otherwise the named
    refusal of one that names no range or an incomplete session.
