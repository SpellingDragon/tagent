package ledger

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
)

// StorageType names one storage tier of the memory axis.
type StorageType string

const (
	// StorageMemory is the in-process tier: it holds only what the process holds
	// and declares no recovery across process exit.
	StorageMemory StorageType = "memory"
	// StorageLocalFile is the retired name of the durable local tier. The build
	// opens it as the single-layer frame-log store StorageJournal names; the
	// name stays because deployments and checks still carry it.
	StorageLocalFile StorageType = "localfile"
	// StorageJournal is the durable local tier: one single-layer frame log per
	// Scope under a root directory, with an exclusive write lock on the root.
	StorageJournal StorageType = "journal"
)

// StorageConfig locates one storage tier: the tier name, the root directory the
// persistent tier persists under, and whether this open carries write rights.
type StorageConfig struct {
	// Type names the tier to open.
	Type StorageType
	// Root is the directory the durable tier persists under.
	Root string
	// WriteRights declares that this open writes the root it names: it holds the
	// root's exclusive write lock for as long as the view lives, so a second such
	// open, in this process or another, answers durable.ErrRootWriteLocked. An
	// open that declares none is a read view: it holds no exclusive lock and a
	// mutating operation answers durable.ErrReadWithoutWriteRights.
	WriteRights bool
}

// StoreCapabilities names what one opened tier guarantees.
type StoreCapabilities struct {
	// Tier is the tier the capabilities describe.
	Tier StorageType
	// Durable reports whether a successful commit outlives the process that made it.
	Durable bool
	// AtomicBatch reports whether a commit carrying several records lands whole
	// or not at all.
	AtomicBatch bool
}

// Tier is one opened storage tier: the single-layer FactStore of its backend,
// the capabilities that backend guarantees and the close handle both share.
type Tier struct {
	// Store is the single-layer FactStore this tier opens.
	Store durable.FactStore
	// Capabilities names what the backend guarantees.
	Capabilities StoreCapabilities
	// mu makes Close one event across concurrent callers.
	mu sync.Mutex
	// closed reports whether Close already ended this tier.
	closed bool
}

// ScopeLister answers the scopes a store holds without opening their logs.
type ScopeLister interface {
	// ListScopes answers every scope the store currently holds.
	ListScopes(ctx context.Context) ([]durable.Scope, error)
}

// ErrUnknownTier reports a storage config whose tier name matches no known tier.
var ErrUnknownTier = errors.New("memory: unknown storage tier")

// ErrRootRequired reports a persistent tier opened without the directory it persists under.
var ErrRootRequired = errors.New("memory: persistent tiers require a root directory")

// ErrJournalLegacyLayout and its sibling error aliases mirror the durable
// contract sentinels they report, so a caller matching either name sees one
// error.
var (
	// ErrJournalLegacyLayout reports a root holding the retired multi-key layout.
	ErrJournalLegacyLayout = durable.ErrJournalLegacyLayout
	// ErrRootWriteLocked reports a second write-rights open of a held root.
	ErrRootWriteLocked = durable.ErrRootWriteLocked
	// ErrArchiveCorrupt reports a frame or archive that fails its checks.
	ErrArchiveCorrupt = durable.ErrArchiveCorrupt
	// ErrConflict reports one fact identity stored with different content.
	ErrConflict = durable.ErrConflict
	// ErrEventKeyRequired reports a fact operation without an identity.
	ErrEventKeyRequired = durable.ErrEventKeyRequired
	// ErrClosed reports an operation on a closed store.
	ErrClosed = durable.ErrClosed
	// ErrReadWithoutWriteRights reports a mutating call on a read-only view.
	ErrReadWithoutWriteRights = durable.ErrReadWithoutWriteRights
)

const (
	// sessionRangeDirName names the directory session scopes are filed under.
	sessionRangeDirName = "sessions"
	// frameworkRangeDirName names the directory of the framework scope.
	frameworkRangeDirName = "framework"
	// activeLogFileName names the active frame log of one scope directory.
	activeLogFileName = "active.log"
	// historyLogFileName names the append-only history log of one scope directory.
	historyLogFileName = "history.log"
	// activeLogSwitchFileName names the temporary file one rotation writes the
	// retained active frames into before it replaces active.log.
	activeLogSwitchFileName = "active.log.switch"
	// rotateIntentFileName names the manifest written before appending history.log during rotation.
	rotateIntentFileName = "rotate.intent"
	// rotateIntentTempFileName names the staging file atomically renamed to rotate.intent.
	rotateIntentTempFileName = "rotate.intent.tmp"
	// rootWriteLockFileName names the zero-byte marker carrying the root flock.
	rootWriteLockFileName = ".write-lock"
	// rangeEmptyPart is the directory name one empty address part is written as.
	rangeEmptyPart = "_"
	// rangeHexDigits is the alphabet one escaped byte is written in.
	rangeHexDigits = "0123456789abcdef"
)

// retiredRootEntries names the entries of the retired layouts that a new open
// refuses without touching them.
var retiredRootEntries = map[string]bool{
	"journal":  true,
	"kv":       true,
	"segments": true,
}

// SessionRangeKey answers the storage range key one complete session address
// maps to, relative to the storage root with forward slashes.
func SessionRangeKey(addr event.Address) string {
	return sessionRangeKey(addr)
}

// sessionRangeKey answers the directory one session scope is filed under.
func sessionRangeKey(addr event.Address) string {
	return sessionRangeDirName + "/" + rangePartOf(string(addr.AgentID)) + "/" + rangePartOf(string(addr.SessionID))
}

// rangePartOf escapes one address part into one directory name: every byte a
// file name may carry as itself is kept and every other byte is written as an
// underscore beside two hex digits, so a part holding a separator, a parent
// directory or an escape character states one child of the directory it is
// filed under and no part reaches a directory above the root.
func rangePartOf(part string) string {
	if part == "" {
		return rangeEmptyPart
	}
	var out strings.Builder
	out.Grow(len(part))
	for at := 0; at < len(part); at++ {
		c := part[at]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-':
			out.WriteByte(c)
		default:
			out.WriteByte('_')
			out.WriteByte(rangeHexDigits[c>>4])
			out.WriteByte(rangeHexDigits[c&0x0f])
		}
	}
	return out.String()
}

// unrangePartOf reverses rangePartOf, reporting false for a segment that does
// not decode to one address part.
func unrangePartOf(part string) (string, bool) {
	if part == rangeEmptyPart {
		return "", true
	}
	out := make([]byte, 0, len(part))
	for at := 0; at < len(part); {
		c := part[at]
		if c != '_' {
			out = append(out, c)
			at++
			continue
		}
		if at+2 >= len(part) {
			return "", false
		}
		hi, okHi := hexNibble(part[at+1])
		lo, okLo := hexNibble(part[at+2])
		if !okHi || !okLo {
			return "", false
		}
		out = append(out, hi<<4|lo)
		at += 3
	}
	return string(out), true
}

// hexNibble decodes one hex digit.
func hexNibble(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	default:
		return 0, false
	}
}

// scopeRangeKey answers the relative log directory key one scope maps to.
func scopeRangeKey(scope durable.Scope) (string, error) {
	if err := scope.Validate(); err != nil {
		return "", err
	}
	if addr, session := scope.Address(); session {
		return sessionRangeKey(addr), nil
	}
	return frameworkRangeDirName, nil
}

// rejectLegacyLayout refuses a root that still holds the retired multi-key
// journal layout: the shared journal directory, the root journal directory, the
// sealed-segment directory or a sharded snapshot file. The refused root is left
// exactly as it was: nothing is migrated, cleaned or overwritten.
func rejectLegacyLayout(root string) error {
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(root, name)
		if retiredRootEntries[name] {
			return fmt.Errorf("%w: %s holds a retired multi-key journal layout", durable.ErrJournalLegacyLayout, path)
		}
		if strings.HasPrefix(name, "shard_") && strings.HasSuffix(name, ".json") {
			return fmt.Errorf("%w: %s holds a retired sharded snapshot layout", durable.ErrJournalLegacyLayout, path)
		}
	}
	return nil
}

// rootWriteLock is the exclusive lock one write-rights open holds on a storage
// root for as long as that view lives.
type rootWriteLock struct {
	root string
	file *os.File
}

// acquireRootWriteLock takes the exclusive write lock of root and answers the
// lock the caller releases when its view ends.
func acquireRootWriteLock(root string) (*rootWriteLock, error) {
	_, statErr := os.Stat(root)
	createdRoot := errors.Is(statErr, os.ErrNotExist)
	if statErr != nil && !createdRoot {
		return nil, statErr
	}
	if createdRoot {
		if err := mkdirAllSynced(root); err != nil {
			return nil, err
		}
	}
	file, err := os.OpenFile(filepath.Join(root, rootWriteLockFileName), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("ledger: open the write lock of %s: %w", root, err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, fmt.Errorf("%w: %s", durable.ErrRootWriteLocked, root)
		}
		return nil, fmt.Errorf("ledger: take the write lock of %s: %w", root, err)
	}
	return &rootWriteLock{root: root, file: file}, nil
}

// release gives root up to a later writer and repeats as a no-op.
func (l *rootWriteLock) release() error {
	if l == nil || l.file == nil {
		return nil
	}
	file := l.file
	l.file = nil
	return file.Close()
}

// OpenFactStore opens the single-layer FactStore the config names. The memory
// tier answers an in-memory store, and the durable tiers answer the single-layer
// frame-log store over cfg.Root.
func OpenFactStore(ctx context.Context, cfg StorageConfig) (durable.FactStore, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch cfg.Type {
	case StorageMemory:
		return NewMemoryFactStore(), nil
	case StorageJournal, StorageLocalFile:
		if cfg.Root == "" {
			return nil, ErrRootRequired
		}
		return openFileFactStore(cfg)
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnknownTier, cfg.Type)
	}
}

// openFileFactStore opens the single-layer frame-log store over one root. A
// root holding any retired layout is refused by name before any lock file or
// directory is created under it.
func openFileFactStore(cfg StorageConfig) (*fileFactStore, error) {
	if err := rejectLegacyLayout(cfg.Root); err != nil {
		return nil, err
	}
	var lock *rootWriteLock
	if cfg.WriteRights {
		held, err := acquireRootWriteLock(cfg.Root)
		if err != nil {
			return nil, err
		}
		lock = held
	}
	return newFileFactStore(cfg.Root, cfg.WriteRights, lock), nil
}

// OpenTier opens one storage tier over its backend: the memory tier holds only
// what the process holds, while the durable tiers open the single-layer
// frame-log store under Root. A durable open that declares WriteRights holds
// the root's exclusive write lock and a second such open is refused by name
// with durable.ErrRootWriteLocked, while an open that declares none is a read
// view; each call opens its own store over the same backend, so a caller reads
// exactly what an earlier process committed, and Close releases the store and
// its root write lock and repeats as a no-op.
func OpenTier(ctx context.Context, cfg StorageConfig) (*Tier, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	store, err := OpenFactStore(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &Tier{
		Store:        store,
		Capabilities: StoreCapabilities{Tier: cfg.Type, Durable: cfg.Type != StorageMemory, AtomicBatch: true},
	}, nil
}

// ListScopes answers the scopes the tier's store holds without opening their
// logs, when the backend supports scope listing.
func (t *Tier) ListScopes(ctx context.Context) ([]durable.Scope, error) {
	if t == nil || t.Store == nil {
		return nil, nil
	}
	if lister, ok := t.Store.(ScopeLister); ok {
		return lister.ListScopes(ctx)
	}
	return nil, nil
}

// Close ends this tier's view of its backend: the store closes, the root's
// write rights leave with this close, and a repeated Close ends nothing twice
// and answers nil. A nil tier closes as a no-op.
func (t *Tier) Close() error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil
	}
	t.closed = true
	if t.Store == nil {
		return nil
	}
	return t.Store.Close()
}

// StatSessionWatermarks inspects every session scope directory under tier's
// root via os.Stat alone, answering [2]int64{activeBytes, historyBytes} keyed
// by range key without opening any log or reading file contents. Non-file
// stores answer nil, nil.
func StatSessionWatermarks(tier *Tier) (map[string][2]int64, error) {
	if tier == nil || tier.Store == nil {
		return nil, nil
	}
	store, ok := tier.Store.(*fileFactStore)
	if !ok {
		return nil, nil
	}
	return store.statSessionWatermarks()
}
