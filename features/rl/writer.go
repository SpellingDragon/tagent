package rl

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"time"
)

// LockFileName is the exclusive lock file held while one writer owns a capture directory.
const LockFileName = "capture.lock"

// SealFileName is the file one writer persists its confirmed seal under.
//
// - The durable write point of one capture: the single writer the queue drains into, the seal that writer confirms and the capture state a restarted reader reads back.
// - The writer reports what reached storage and never what was merely handed to it: a file digest covers the bytes on disk, a sync result is the writer's own, and an existing file is never deleted or rotated to make room for new data.
// - A capture without a writer seal is read back partial with its reason, and the counts of such a capture are unknown rather than zero: missing evidence is never reported as an intact account.
const SealFileName = "seal.json"

// MaxOpenFilesCap is the hard cap on the files one writer holds open: a bound
// above the cap is clamped to the cap rather than obeyed.
const MaxOpenFilesCap = 16

// DefaultMaxOpenFiles is the open file bound one writer takes when its
// construction names none.
const DefaultMaxOpenFiles = MaxOpenFilesCap

// ErrWriterSealed and the other named errors of the durable write point: each names the way a write or a
// seal was refused, so a caller routes it by name.
var (
	// ErrWriterSealed reports an append offered to a writer that already sealed.
	ErrWriterSealed = errors.New("rl: the capture writer already sealed")
	// ErrWriterUnsealed reports a seal commit offered to a writer that has not
	// sealed yet: the persisted seal states what the writer confirmed, and there
	// is nothing confirmed to persist before the seal.
	ErrWriterUnsealed = errors.New("rl: the capture writer was offered a seal commit before it sealed")
	// ErrWriterFileName reports a file name that is not a plain file name: the
	// writer persists inside its own directory and refuses any name that would
	// reach out of it.
	ErrWriterFileName = errors.New("rl: the capture writer file name is not a plain file name")
	// ErrWriterOpenBound reports a file the writer refuses to open because its
	// open file bound is held. The refusal is a write loss and is never met by
	// closing another file's history.
	ErrWriterOpenBound = errors.New("rl: the capture writer open file bound is reached")
	// ErrWriterLocked reports a capture directory already held by another active writer.
	ErrWriterLocked = errors.New("rl: the capture directory is locked by another writer")
	// ErrWriterPriorSeal reports a prior seal that failed integrity validation on reopen.
	ErrWriterPriorSeal = errors.New("rl: the prior capture seal is invalid")
)

// CaptureWriter is the single durable write point of one capture: the queue
// drains its record lines into it and the seal of the capture is what this
// writer confirms.
//
// The writer contract holds four rules: the digest entry of every file it
// actually wrote is reported in file name order; its own sync result is reported
// at seal time; no sync result is inferred from record counts or file digests;
// and a bound is not satisfied by removing or rotating what is already stored.
type CaptureWriter interface {
	// Append persists one record line under the named file. A line the writer
	// cannot persist is reported as an error and counted as a write loss by the
	// caller, and a bound reached on the way is refused rather than satisfied by
	// removing or rotating what is already stored.
	Append(name string, line []byte) error
	// Seal closes and syncs every file the writer holds and reports the seal
	// evidence of its own: the per-file digest entries of the bytes actually
	// written, in file name order, and the sync result the writer observed.
	Seal() ([]CaptureFileDigest, WriterSyncResult)
	// Commit persists the confirmed manifest so a restarted reader reads the
	// capture's state back instead of guessing it.
	Commit(manifest CaptureManifest) error
}

// FileCaptureWriter is the real durable writer of one capture: it appends
// record lines to files under its directory, closes and syncs those files at
// seal time and persists the confirmed seal there. Every digest it reports is
// the digest of the bytes it wrote to storage, and no path it opens escapes its
// own directory.
type FileCaptureWriter struct {
	dir        string
	maxOpen    int
	files      map[string]*writerFile
	priorFiles map[string]CaptureFileDigest
	lockFile   *os.File
	sealed     bool
}

// writerFile is one open file of a FileCaptureWriter: its handle, the digest of
// the bytes written through it and the byte and record counts of those writes.
type writerFile struct {
	file    *os.File
	digest  hash.Hash
	bytes   int64
	records int64
}

// NewFileCaptureWriter returns the real writer rooted at dir while holding an
// exclusive directory lock and validating any prior seal.json before appending.
func NewFileCaptureWriter(dir string, maxOpenFiles int) (*FileCaptureWriter, error) {
	if maxOpenFiles < 0 {
		return nil, ErrNegativeBound
	}
	if maxOpenFiles == 0 {
		maxOpenFiles = DefaultMaxOpenFiles
	}
	if maxOpenFiles > MaxOpenFilesCap {
		maxOpenFiles = MaxOpenFilesCap
	}
	lockPath := filepath.Join(dir, LockFileName)
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("%w: open lock %s: %v", ErrWriterLocked, lockPath, err)
	}
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lockFile.Close()
		return nil, fmt.Errorf("%w: %s: %v", ErrWriterLocked, dir, err)
	}
	w := &FileCaptureWriter{
		dir:        dir,
		maxOpen:    maxOpenFiles,
		files:      make(map[string]*writerFile),
		priorFiles: make(map[string]CaptureFileDigest),
		lockFile:   lockFile,
	}
	if err := w.loadAndVerifyPriorSeal(); err != nil {
		_ = w.Close()
		return nil, err
	}
	return w, nil
}

func (w *FileCaptureWriter) loadAndVerifyPriorSeal() error {
	sealPath := filepath.Join(w.dir, SealFileName)
	if _, err := os.Stat(sealPath); errors.Is(err, os.ErrNotExist) {
		return w.refuseUnsealedResidue(nil)
	} else if err != nil {
		return fmt.Errorf("%w: stat %s: %v", ErrWriterPriorSeal, sealPath, err)
	}
	prev, err := ReadCaptureSeal(w.dir)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrWriterPriorSeal, err)
	}
	if !prev.Sealed || prev.Partial {
		return fmt.Errorf("%w: sealed=%t partial=%t reasons=%v", ErrWriterPriorSeal, prev.Sealed, prev.Partial, prev.Reasons)
	}
	for _, entry := range prev.Files {
		if entry.Name == "" || entry.Name == "." || entry.Name == ".." || entry.Name != filepath.Base(entry.Name) {
			return fmt.Errorf("%w: invalid prior file %q", ErrWriterPriorSeal, entry.Name)
		}
		digest, size, records, err := scanExistingFile(filepath.Join(w.dir, entry.Name))
		if err != nil {
			return fmt.Errorf("%w: verify %q: %v", ErrWriterPriorSeal, entry.Name, err)
		}
		gotHex := hex.EncodeToString(digest.Sum(nil))
		if gotHex != entry.SHA256 || size != entry.Bytes || records != entry.Records {
			return fmt.Errorf("%w: %q digest/bytes/records mismatch", ErrWriterPriorSeal, entry.Name)
		}
		w.priorFiles[entry.Name] = entry
	}
	return w.refuseUnsealedResidue(w.priorFiles)
}

func (w *FileCaptureWriter) refuseUnsealedResidue(known map[string]CaptureFileDigest) error {
	entries, err := os.ReadDir(w.dir)
	if err != nil {
		return fmt.Errorf("%w: read dir %s: %v", ErrWriterPriorSeal, w.dir, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == LockFileName || name == SealFileName {
			continue
		}
		if entry.IsDir() {
			if known == nil && name == "snapshots" {
				snapEntries, err := os.ReadDir(filepath.Join(w.dir, name))
				if err != nil {
					return fmt.Errorf("%w: read dir %s: %v", ErrWriterPriorSeal, filepath.Join(w.dir, name), err)
				}
				for _, snap := range snapEntries {
					if !snap.IsDir() {
						return fmt.Errorf("%w: unsealed snapshot residue %q without %s", ErrWriterPriorSeal, filepath.Join(name, snap.Name()), SealFileName)
					}
				}
			}
			continue
		}
		if filepath.Ext(name) != ".jsonl" {
			continue
		}
		if known == nil {
			return fmt.Errorf("%w: unsealed residue file %q without %s", ErrWriterPriorSeal, name, SealFileName)
		}
		if _, ok := known[name]; !ok {
			return fmt.Errorf("%w: unsealed residue file %q absent from prior %s", ErrWriterPriorSeal, name, SealFileName)
		}
	}
	return nil
}

func scanExistingFile(path string) (hash.Hash, int64, int64, error) {
	digest := sha256.New()
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return digest, 0, 0, nil
	}
	if err != nil {
		return nil, 0, 0, err
	}
	defer func() { _ = file.Close() }()
	reader := bufio.NewReaderSize(file, 64*1024)
	buf := make([]byte, 32*1024)
	var totalBytes int64
	var records int64
	for {
		n, readErr := reader.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			_, _ = digest.Write(chunk)
			totalBytes += int64(n)
			for _, b := range chunk {
				if b == '\n' {
					records++
				}
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return nil, 0, 0, readErr
		}
	}
	return digest, totalBytes, records, nil
}

// Close releases the exclusive directory lock held by this writer.
func (w *FileCaptureWriter) Close() error {
	if w == nil || w.lockFile == nil {
		return nil
	}
	lockFile := w.lockFile
	w.lockFile = nil
	unlockErr := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
	closeErr := lockFile.Close()
	return errors.Join(unlockErr, closeErr)
}

// Append persists one record line under the named file inside the writer's
// directory. A sealed writer refuses the line, a name that would reach out of
// the directory is refused, and a file beyond the open file bound is refused as
// a write loss with ErrWriterOpenBound.
func (w *FileCaptureWriter) Append(name string, line []byte) error {
	if w.sealed {
		return ErrWriterSealed
	}
	if name == "" || name == "." || name == ".." || name != filepath.Base(name) {
		return fmt.Errorf("%w: %q", ErrWriterFileName, name)
	}
	entry := w.files[name]
	if entry == nil {
		if len(w.files) >= w.maxOpen {
			return fmt.Errorf("%w: %d open files, refusing %q", ErrWriterOpenBound, w.maxOpen, name)
		}
		path := filepath.Join(w.dir, name)
		digest, existingBytes, existingRecords, err := scanExistingFile(path)
		if err != nil {
			return err
		}
		file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		entry = &writerFile{file: file, digest: digest, bytes: existingBytes, records: existingRecords}
		w.files[name] = entry
		delete(w.priorFiles, name)
	}
	payload := append(append([]byte(nil), line...), '\n')
	written, err := entry.file.Write(payload)
	if err == nil && written != len(payload) {
		err = fmt.Errorf("%w: %s wrote %d of %d bytes", ErrCaptureWrite, name, written, len(payload))
	}
	if err != nil {
		if truncated := entry.file.Truncate(entry.bytes); truncated != nil {
			err = fmt.Errorf("%v (truncate back to %d bytes: %w)", err, entry.bytes, truncated)
		}
		return err
	}
	entry.digest.Write(payload)
	entry.bytes += int64(len(payload))
	entry.records++
	return nil
}

// Seal closes and syncs every file the writer holds and reports the seal
// evidence of its own: the per-file digest entries of the bytes actually
// written, in file name order so the same capture seals to the same account,
// and the sync result the writer observed. A sync that did not complete is
// reported with its reason and is never presented as a completed sync.
func (w *FileCaptureWriter) Seal() ([]CaptureFileDigest, WriterSyncResult) {
	w.sealed = true
	names := make([]string, 0, len(w.files)+len(w.priorFiles))
	seen := make(map[string]bool, len(w.files)+len(w.priorFiles))
	for name := range w.files {
		names = append(names, name)
		seen[name] = true
	}
	for name := range w.priorFiles {
		if !seen[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	files := make([]CaptureFileDigest, 0, len(names))
	sync := WriterSyncResult{At: time.Now()}
	for _, name := range names {
		if entry, open := w.files[name]; open {
			if err := entry.file.Sync(); err != nil && sync.Reason == "" {
				sync.Reason = fmt.Sprintf("%s: %v", name, err)
			}
			if err := entry.file.Close(); err != nil && sync.Reason == "" {
				sync.Reason = fmt.Sprintf("%s: %v", name, err)
			}
			files = append(files, CaptureFileDigest{
				Name:    name,
				SHA256:  hex.EncodeToString(entry.digest.Sum(nil)),
				Bytes:   entry.bytes,
				Records: entry.records,
			})
			continue
		}
		files = append(files, w.priorFiles[name])
	}
	sync.Synced = sync.Reason == ""
	return files, sync
}

// Commit persists the confirmed manifest under SealFileName in the writer's
// directory and syncs it to storage. A seal that is not persisted leaves a
// restarted reader with the partial state of a capture whose writer never
// sealed, so the commit is part of the seal rather than an afterthought.
func (w *FileCaptureWriter) Commit(manifest CaptureManifest) error {
	if !w.sealed {
		return ErrWriterUnsealed
	}
	content, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(w.dir, SealFileName+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpPath, filepath.Join(w.dir, SealFileName)); err != nil {
		cleanup()
		return err
	}
	return nil
}

// ReadCaptureSeal reads the state of one capture back from the writer's
// directory: the persisted writer seal when there is one, and the explicit
// partial state of a capture whose writer never sealed when there is not. A
// capture read back without a seal is partial with its reason and its counts
// reported unknown, never complete and never zero-loss.
func ReadCaptureSeal(dir string) (CaptureManifest, error) {
	content, err := os.ReadFile(filepath.Join(dir, SealFileName))
	if errors.Is(err, os.ErrNotExist) {
		return CaptureManifest{
			Sealed:  false,
			Partial: true,
			Reasons: []string{"no writer seal: the capture was read back without a writer-confirmed seal, and its record counts are unknown"},
		}, nil
	}
	if err != nil {
		return CaptureManifest{}, err
	}
	var manifest CaptureManifest
	if err := json.Unmarshal(content, &manifest); err != nil {
		return CaptureManifest{}, fmt.Errorf("rl: read back the capture seal under %s: %w", dir, err)
	}
	return manifest, nil
}
