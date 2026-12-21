package rl

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
)

// TestFileSinkAppendIdempotentCloseAndBounds verifies FileSink appends cleanly without locks or seals, enforces size bounds and closes idempotently.
// - negative record bounds and empty paths are rejected at construction
// - pre-existing directory contents and dirty lines do not block opening or appending
// - concurrent Emit calls produce complete parseable JSONL lines with no extra metadata files
// - oversized records and writes after idempotent Close return ErrCaptureRefused
func TestFileSinkAppendIdempotentCloseAndBounds(t *testing.T) {
	ctx := context.Background()
	if _, err := NewFileSink(filepath.Join(t.TempDir(), SinkRecordsFile), -1); !errors.Is(err, ErrNegativeBound) {
		t.Fatalf("negative bound err = %v, want ErrNegativeBound", err)
	}
	if _, err := NewFileSink("   ", 0); !errors.Is(err, ErrModuleParams) {
		t.Fatalf("empty path err = %v, want ErrModuleParams", err)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, SinkRecordsFile)
	if err := os.WriteFile(path, []byte("{\"prior\":true}\n"), 0o644); err != nil {
		t.Fatalf("seed prior file: %v", err)
	}
	sink, err := NewFileSink(path, 4096)
	if err != nil {
		t.Fatalf("NewFileSink on existing dir failed: %v", err)
	}

	const writers = 8
	const perWriter = 10
	var wg sync.WaitGroup
	errCh := make(chan error, writers*perWriter)
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				line := NewDecisionLine(DecisionRecord{
					ID:        event.DecisionID("dec-" + strconv.Itoa(worker) + "-" + strconv.Itoa(i)),
					Model:     "model-a",
					Timestamp: time.Now().UTC(),
				})
				if emitErr := sink.Emit(ctx, line); emitErr != nil {
					errCh <- emitErr
				}
			}
		}(w)
	}
	wg.Wait()
	close(errCh)
	for emitErr := range errCh {
		t.Fatalf("concurrent Emit failed: %v", emitErr)
	}

	oversized := NewAttemptLine(AttemptRecord{
		ID:         "att-big",
		DecisionID: "dec-big",
		Error:      strings.Repeat("x", 5000),
		Timestamp:  time.Now().UTC(),
	})
	if err := sink.Emit(ctx, oversized); !errors.Is(err, ErrCaptureRefused) {
		t.Fatalf("oversized Emit err = %v, want ErrCaptureRefused", err)
	}

	if err := sink.Close(); err != nil {
		t.Fatalf("first Close failed: %v", err)
	}
	if err := sink.Close(); err != nil {
		t.Fatalf("second Close failed: %v", err)
	}
	if err := sink.Emit(ctx, NewDecisionLine(DecisionRecord{ID: "after-close"})); !errors.Is(err, ErrCaptureRefused) {
		t.Fatalf("Emit after Close err = %v, want ErrCaptureRefused", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != SinkRecordsFile {
		t.Fatalf("output dir entries = %v, want only %s", entries, SinkRecordsFile)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open records: %v", err)
	}
	defer func() { _ = f.Close() }()
	scanner := bufio.NewScanner(f)
	lineIdx := 0
	parsed := 0
	for scanner.Scan() {
		raw := scanner.Text()
		if lineIdx == 0 {
			if raw != "{\"prior\":true}" {
				t.Fatalf("first line = %q, want preserved prior line", raw)
			}
		} else {
			if _, err := ParseLine([]byte(raw)); err != nil {
				t.Fatalf("line %d failed ParseLine: %v (%s)", lineIdx, err, raw)
			}
			parsed++
		}
		lineIdx++
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan records: %v", err)
	}
	if parsed != writers*perWriter {
		t.Fatalf("parsed lines = %d, want %d", parsed, writers*perWriter)
	}
}

// TestModuleProductionImportsStayLeafOnly verifies production files depend only on leaf contracts and contain no retired capture machinery markers.
// - production Go files avoid api/durable, memory/* and runtime/* imports
// - production Go files omit gen-%06d, seal.json, capture.lock and swap_dir markers
func TestModuleProductionImportsStayLeafOnly(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	fset := token.NewFileSet()
	forbiddenPrefixes := []string{
		"github.com/SpellingDragon/tagent/api/durable",
		"github.com/SpellingDragon/tagent/memory",
		"github.com/SpellingDragon/tagent/runtime",
	}
	forbiddenMarkers := []string{"gen-%06d", "seal.json", "capture.lock", "swap_dir"}
	checked := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		file, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse imports of %s: %v", name, err)
		}
		for _, imp := range file.Imports {
			unquoted, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("unquote import in %s: %v", name, err)
			}
			for _, prefix := range forbiddenPrefixes {
				if unquoted == prefix || strings.HasPrefix(unquoted, prefix+"/") {
					t.Fatalf("production file %s imports forbidden package %s", name, unquoted)
				}
			}
		}
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		text := string(raw)
		for _, marker := range forbiddenMarkers {
			if strings.Contains(text, marker) {
				t.Fatalf("production file %s retains retired marker %s", name, fmt.Sprintf("%q", marker))
			}
		}
	}
	if checked == 0 {
		t.Fatal("checked zero production Go files in features/rl")
	}
}
