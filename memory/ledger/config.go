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
	// opens it with write rights enabled over the same frame-log store that
	// StorageJournal names.
	StorageLocalFile StorageType = "localfile"
	// StorageJournal is the durable local tier: one append-only frame log and
	// checkpoint file per Scope under a root directory, gated by WriteRights.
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

// Tier is one opened storage tier: the FactStore of its backend and the close
// handle both share.
type Tier struct {
	// Store is the FactStore this tier opens.
	Store durable.FactStore
	// mu makes Close one event across concurrent callers.
	mu sync.Mutex
	// closed reports whether Close already ended this tier.
	closed bool
}

// ErrUnknownTier reports a storage config whose tier name matches no known tier.
var ErrUnknownTier = errors.New("memory: unknown storage tier")

// ErrRootRequired reports a persistent tier opened without the directory it persists under.
var ErrRootRequired = errors.New("memory: persistent tiers require a root directory")

// ErrJournalLegacyLayout reports a root holding the retired multi-key layout.
var ErrJournalLegacyLayout = durable.ErrJournalLegacyLayout

const (
	sessionRangeDirName      = "sessions"
	frameworkRangeDirName    = "framework"
	activeLogFileName        = "active.log"
	checkpointFileName       = "checkpoint.json"
	checkpointTempFileName   = "checkpoint.json.tmp"
	rootWriteLockFileName    = ".write-lock"
	rangeEmptyPart           = "_"
	rangeHexDigits           = "0123456789abcdef"
	maxRangePartEncodedBytes = 255
)

// retiredRootEntries names the entries of the retired layouts that a new open
// refuses without touching them.
var retiredRootEntries = map[string]bool{
	"journal":  true,
	"kv":       true,
	"segments": true,
}

// sessionRangeKey answers the directory one session scope is filed under,
// refusing any encoded directory segment that exceeds POSIX NAME_MAX.
func sessionRangeKey(addr event.Address) (string, error) {
	agentPart := rangePartOf(string(addr.AgentID))
	if len(agentPart) > maxRangePartEncodedBytes {
		return "", fmt.Errorf("%w: agent %q encoded range segment (%d bytes) exceeds POSIX NAME_MAX (%d)",
			durable.ErrInvalidScope, addr.AgentID, len(agentPart), maxRangePartEncodedBytes)
	}
	sessionPart := rangePartOf(string(addr.SessionID))
	if len(sessionPart) > maxRangePartEncodedBytes {
		return "", fmt.Errorf("%w: session %q encoded range segment (%d bytes) exceeds POSIX NAME_MAX (%d)",
			durable.ErrInvalidScope, addr.SessionID, len(sessionPart), maxRangePartEncodedBytes)
	}
	return sessionRangeDirName + "/" + agentPart + "/" + sessionPart, nil
}

// isRangeLiteral reports whether byte c stays unescaped in a range directory name.
func isRangeLiteral(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-'
}

// rangePartOf escapes one address part into one lowercase-safe directory name:
// lowercase ASCII letters, digits and hyphens stay unescaped, and every other
// byte (including uppercase ASCII letters, path separators, dots and
// underscores) is written as an underscore beside two lowercase hex digits. An
// empty part encodes as a single underscore.
func rangePartOf(part string) string {
	if part == "" {
		return rangeEmptyPart
	}
	var out strings.Builder
	out.Grow(len(part))
	for at := 0; at < len(part); at++ {
		c := part[at]
		if isRangeLiteral(c) {
			out.WriteByte(c)
			continue
		}
		out.WriteByte('_')
		out.WriteByte(rangeHexDigits[c>>4])
		out.WriteByte(rangeHexDigits[c&0x0f])
	}
	return out.String()
}

// unrangePartOf reverses rangePartOf, reporting false for an empty segment, any
// unescaped byte outside the literal set (including bare uppercase ASCII
// letters), any malformed escape, or an escaped literal byte.
func unrangePartOf(part string) (string, bool) {
	if part == "" {
		return "", false
	}
	if part == rangeEmptyPart {
		return "", true
	}
	out := make([]byte, 0, len(part))
	for at := 0; at < len(part); {
		c := part[at]
		if c != '_' {
			if !isRangeLiteral(c) {
				return "", false
			}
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
		decoded := hi<<4 | lo
		if isRangeLiteral(decoded) {
			return "", false
		}
		out = append(out, decoded)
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
		return sessionRangeKey(addr)
	}
	return frameworkRangeDirName, nil
}

// rejectLegacyLayout refuses a root that still holds the retired multi-key
// journal layout or unescaped session directories under sessions/. The refused
// root is left exactly as it was: nothing is migrated, cleaned or overwritten.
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
	sessionsDir := filepath.Join(root, sessionRangeDirName)
	agents, err := os.ReadDir(sessionsDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, agentEntry := range agents {
		if !agentEntry.IsDir() {
			continue
		}
		agentID, ok := unrangePartOf(agentEntry.Name())
		if !ok || agentID == "" {
			return fmt.Errorf("%w: %s holds an unescaped or invalid session directory %q",
				durable.ErrJournalLegacyLayout, filepath.Join(sessionsDir, agentEntry.Name()), agentEntry.Name())
		}
		agentDir := filepath.Join(sessionsDir, agentEntry.Name())
		sessions, err := os.ReadDir(agentDir)
		if err != nil {
			return err
		}
		for _, sessionEntry := range sessions {
			if !sessionEntry.IsDir() {
				continue
			}
			sessionID, ok := unrangePartOf(sessionEntry.Name())
			if !ok || sessionID == "" {
				return fmt.Errorf("%w: %s holds an unescaped or invalid session directory %q",
					durable.ErrJournalLegacyLayout, filepath.Join(agentDir, sessionEntry.Name()), sessionEntry.Name())
			}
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

// OpenFactStore opens the FactStore the config names. StorageMemory answers an
// in-memory store, StorageJournal opens the frame-log store over cfg.Root under
// cfg.WriteRights, and StorageLocalFile opens the same frame-log store with
// write rights enabled.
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

func openFileFactStore(cfg StorageConfig) (*fileFactStore, error) {
	if err := rejectLegacyLayout(cfg.Root); err != nil {
		return nil, err
	}
	writeRights := cfg.WriteRights || cfg.Type == StorageLocalFile
	var lock *rootWriteLock
	if writeRights {
		held, err := acquireRootWriteLock(cfg.Root)
		if err != nil {
			return nil, err
		}
		lock = held
	}
	return newFileFactStore(cfg.Root, writeRights, lock), nil
}

// OpenTier opens one storage tier over its backend: the memory tier holds only
// what the process holds, while the durable tiers open the frame-log store
// under Root. A durable open with write rights holds the root's exclusive write
// lock and refuses a second writer with durable.ErrRootWriteLocked; a
// StorageJournal open without write rights is a read view.
func OpenTier(ctx context.Context, cfg StorageConfig) (*Tier, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	store, err := OpenFactStore(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &Tier{
		Store: store,
	}, nil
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
