// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
//
// The file facts the read paths beside the active WALs share: the file one path held
// at an instant, and the two failures a file read names. A session's history log is
// read through them, so a statement this build cannot read is answered as damage and
// a file the range states and does not hold is answered as absent, and neither is
// answered as a key no statement carries.
package ledger

import (
	"errors"
	"fmt"
	"os"
)

// ErrArchiveCorrupt reports bytes this build cannot read as the statement a store
// recorded for them: a frame of a session's history log that holds no whole checksummed
// record this build reads, and a record whose stored value does not decode. The
// statement itself is damaged, so no read is served from a guess.
var ErrArchiveCorrupt = errors.New("memory: the stated record is not readable as one statement")

// ErrArchiveMissing reports a file a store records and does not hold: the history log of
// a session range that moved records out of its WAL whose file is gone. It is never
// answered as a key no statement carries.
var ErrArchiveMissing = errors.New("memory: a file the range states is absent")

// archiveFileSlot identifies the file one path held at an instant: the file the path
// named, the byte count it carried and the moment it was written.
//   - A file stated by a rename names another file at the path, so the file the slot names is what invalidates what a read before it held of that path.
//   - A file rewritten in place names the same file, so its byte count and write time are what invalidate that instead.
type archiveFileSlot struct {
	// file is the file the path held, nil beside a path the read does not hold.
	file os.FileInfo
	// size is the byte count the file stated.
	size int64
	// modTimeNano is the write time the file stated.
	modTimeNano int64
}

// holds reports whether the slot still holds the file it was read from: the same file
// of the same size, written at the same moment. A slot that held no file holds none.
func (s archiveFileSlot) holds(now archiveFileSlot) bool {
	if s.file == nil || now.file == nil {
		return s.file == nil && now.file == nil
	}
	return os.SameFile(s.file, now.file) && s.size == now.size && s.modTimeNano == now.modTimeNano
}

// archiveFileSlotAt answers the file one path names now, and no file beside a path the
// read does not hold.
func archiveFileSlotAt(path string) (archiveFileSlot, error) {
	file, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return archiveFileSlot{}, nil
	}
	if err != nil {
		return archiveFileSlot{}, err
	}
	return archiveFileSlot{file: file, size: file.Size(), modTimeNano: file.ModTime().UnixNano()}, nil
}

// archiveFaultOf answers the error one stored file raised: a file the statement names
// and the store does not hold is ErrArchiveMissing, and any other failure to read it is
// ErrArchiveCorrupt.
func archiveFaultOf(err error, path string) error {
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %s", ErrArchiveMissing, path)
	}
	return fmt.Errorf("%w: read %s: %w", ErrArchiveCorrupt, path, err)
}

// archiveCorruptOf answers the named corruption one statement carries, formatted with
// the given message.
func archiveCorruptOf(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrArchiveCorrupt}, args...)...)
}
