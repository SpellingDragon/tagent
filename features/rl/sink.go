package rl

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// SinkRecordsFile is the single JSONL stream file name written inside the
// configured output directory.
const SinkRecordsFile = "attempts.jsonl"

// DefaultMaxRecordBytes is the default per-record byte bound when no explicit
// limit is configured.
const DefaultMaxRecordBytes int64 = 1 << 20

var (
	// ErrNegativeBound reports a negative byte bound passed to a sink or module
	// parameter decoder.
	ErrNegativeBound = errors.New("rl: the capture bound is negative")
	// ErrCaptureRefused reports a record line refused by the sink bounds or a
	// closed sink state.
	ErrCaptureRefused = errors.New("rl: the capture refused the record at admission")
)

// Sink is the open streaming destination receiving versioned RL record lines
// emitted through the three plugin hooks.
type Sink interface {
	Emit(ctx context.Context, line Line) error
	Close() error
}

// FileSink appends versioned record lines as single-line UTF-8 JSONL to one
// file under mutual exclusion.
type FileSink struct {
	mu             sync.Mutex
	path           string
	maxRecordBytes int64
	maxBytes       int64
	bytesWritten   int64
	file           *os.File
	closed         bool
}

// NewFileSink creates parent directories and opens path in append-only mode
// without locking or blocking on prior files in the directory.
func NewFileSink(path string, maxRecordBytes int64) (*FileSink, error) {
	if maxRecordBytes < 0 {
		return nil, ErrNegativeBound
	}
	if maxRecordBytes == 0 {
		maxRecordBytes = DefaultMaxRecordBytes
	}
	cleanPath := strings.TrimSpace(path)
	if cleanPath == "" {
		return nil, fmt.Errorf("%w: sink file path is empty", ErrModuleParams)
	}
	if err := os.MkdirAll(filepath.Dir(cleanPath), 0o755); err != nil {
		return nil, fmt.Errorf("%w: create directory for %s: %v", ErrModuleOpen, cleanPath, err)
	}
	file, err := os.OpenFile(cleanPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("%w: open %s: %v", ErrModuleOpen, cleanPath, err)
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("%w: stat %s: %v", ErrModuleOpen, cleanPath, err)
	}
	return &FileSink{
		path:           cleanPath,
		maxRecordBytes: maxRecordBytes,
		bytesWritten:   info.Size(),
		file:           file,
	}, nil
}

// Emit serializes line as one UTF-8 JSONL row and appends it to the backing
// file, returning ErrCaptureRefused when bounds reject the record or the sink
// is closed.
func (s *FileSink) Emit(ctx context.Context, line Line) error {
	if s == nil {
		return fmt.Errorf("%w: sink is nil", ErrCaptureRefused)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	encoded, err := MarshalLine(line)
	if err != nil {
		return err
	}
	payload := make([]byte, len(encoded)+1)
	copy(payload, encoded)
	payload[len(encoded)] = '\n'
	if int64(len(payload)) > s.maxRecordBytes {
		return fmt.Errorf("%w: record size %d exceeds max_record_bytes %d", ErrCaptureRefused, len(payload), s.maxRecordBytes)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.file == nil {
		return fmt.Errorf("%w: sink is closed", ErrCaptureRefused)
	}
	if s.maxBytes > 0 && (s.bytesWritten >= s.maxBytes || int64(len(payload)) > s.maxBytes-s.bytesWritten) {
		return fmt.Errorf("%w: record size %d exceeds max_bytes %d (written %d)", ErrCaptureRefused, len(payload), s.maxBytes, s.bytesWritten)
	}
	n, err := s.file.Write(payload)
	if err != nil {
		return fmt.Errorf("%w: write %s: %v", ErrModuleOpen, s.path, err)
	}
	if n != len(payload) {
		return fmt.Errorf("%w: short write %s: %d of %d bytes", ErrModuleOpen, s.path, n, len(payload))
	}
	s.bytesWritten += int64(n)
	return nil
}

// Close closes the underlying file handle idempotently.
func (s *FileSink) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if s.file == nil {
		return nil
	}
	err := s.file.Close()
	s.file = nil
	return err
}
