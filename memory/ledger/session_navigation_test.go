// 契约: docs/OPERATION.md#storage-root-prerequisite
package ledger_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
)

// buildSessionWithHistory creates one session carrying three moved history frames
// beside an active WAL fact so point reads and corruption checks face real frames.
func buildSessionWithHistory(t *testing.T, ctx context.Context, root string, addr event.Address, prefix string, baseSeq int64) (event.EventID, event.EventID, string) {
	t.Helper()
	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("open storage tier: %v", err)
	}
	earlyID := event.EventID(prefix + "-early")
	hotID := event.EventID(prefix + "-hot")
	sessionWALTestFact(t, ctx, tier, addr, earlyID, event.TypeExternalInput, baseSeq+1)
	sessionWALTestFact(t, ctx, tier, addr, event.EventID(prefix+"-cut-1"), event.TypeCheckpoint, baseSeq+2)
	sessionWALTestFact(t, ctx, tier, addr, event.EventID(prefix+"-mid"), event.TypeExternalInput, baseSeq+3)
	sessionWALTestFact(t, ctx, tier, addr, event.EventID(prefix+"-cut-2"), event.TypeCheckpoint, baseSeq+4)
	sessionWALTestFact(t, ctx, tier, addr, event.EventID(prefix+"-cut-3"), event.TypeCheckpoint, baseSeq+5)
	sessionWALTestFact(t, ctx, tier, addr, hotID, event.TypeExternalInput, baseSeq+6)
	if err := tier.Close(); err != nil {
		t.Fatalf("close storage tier: %v", err)
	}
	historyPath := filepath.Join(root, "sessions", string(addr.AgentID), string(addr.SessionID), "history.log")
	return earlyID, hotID, historyPath
}

// flipMiddleByte flips one byte inside the first frame body of history.log so
// the frame CRC breaks while trailing whole frames remain behind it on disk.
func flipMiddleByte(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read history file %s: %v", path, err)
	}
	if len(raw) < 48 {
		t.Fatalf("history file %s len = %d, want multi-frame history payload", path, len(raw))
	}
	corrupted := append([]byte(nil), raw...)
	corrupted[24] ^= 0xff
	if err := os.WriteFile(path, corrupted, 0o644); err != nil {
		t.Fatalf("write corrupted history file %s: %v", path, err)
	}
	return corrupted
}

// TestHistoryMiddleCorruptionPreservesBytesAndRefuses checks that middle-frame CRC damage in history.log is preserved intact and returns ErrArchiveCorrupt.
func TestHistoryMiddleCorruptionPreservesBytesAndRefuses(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	addr := event.Address{AgentID: "agent-corrupt", SessionID: "session-corrupt"}
	earlyID, _, historyPath := buildSessionWithHistory(t, ctx, root, addr, "corrupt", 10)
	expectedBytes := flipMiddleByte(t, historyPath)

	tier, openErr := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	var readErr error
	if openErr == nil {
		_, _, readErr = tier.Segments.GetEvent(ctx, earlyID)
		_ = tier.Close()
	}

	afterBytes, err := os.ReadFile(historyPath)
	if err != nil {
		t.Fatalf("stat/read history after reopen: %v", err)
	}
	if !bytes.Equal(afterBytes, expectedBytes) {
		t.Fatalf("history.log bytes mutated on middle-frame CRC corruption: len=%d want=%d (must never truncate damaged frames)", len(afterBytes), len(expectedBytes))
	}
	combined := openErr
	if combined == nil {
		combined = readErr
	}
	if !errors.Is(combined, ledger.ErrArchiveCorrupt) {
		t.Fatalf("reading middle-corrupt history = %v, want ErrArchiveCorrupt", combined)
	}
}

// TestHistoryOpenReadsZeroBytesAndStreamsPointRead checks that opening a tier skips reading history.log and streams historical point reads in bounded buffers.
func TestHistoryOpenReadsZeroBytesAndStreamsPointRead(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	cleanAddr := event.Address{AgentID: "agent-clean", SessionID: "session-clean"}
	cleanEarly, cleanHot, cleanHistory := buildSessionWithHistory(t, ctx, root, cleanAddr, "clean", 100)

	damagedAddr := event.Address{AgentID: "agent-lazy", SessionID: "session-lazy"}
	_, damagedHot, damagedHistory := buildSessionWithHistory(t, ctx, root, damagedAddr, "lazy", 200)
	expectedDamaged := flipMiddleByte(t, damagedHistory)

	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("OpenTier failed because history.log was read eagerly at open: %v", err)
	}
	defer tier.Close()

	if _, held, err := tier.Segments.GetEvent(ctx, damagedHot); err != nil || !held {
		t.Fatalf("read hot WAL fact on session with untouched corrupt history: held=%t err=%v", held, err)
	}
	afterDamaged, err := os.ReadFile(damagedHistory)
	if err != nil {
		t.Fatalf("read damaged history file: %v", err)
	}
	if !bytes.Equal(afterDamaged, expectedDamaged) {
		t.Fatalf("opening range for hot read touched or truncated history.log: len=%d want=%d", len(afterDamaged), len(expectedDamaged))
	}

	if _, held, err := tier.Segments.GetEvent(ctx, cleanHot); err != nil || !held {
		t.Fatalf("read clean hot fact: held=%t err=%v", held, err)
	}
	cleanInfo, err := os.Stat(cleanHistory)
	if err != nil {
		t.Fatalf("stat clean history: %v", err)
	}
	stored, held, err := tier.Segments.GetEventInPartition(ctx, cleanEarly, memory.PartitionIDFromName(string(cleanAddr.AgentID)))
	if err != nil || !held {
		t.Fatalf("point-read historical fact %s: held=%t err=%v", cleanEarly, held, err)
	}
	if int64(cap(stored.Body)) >= cleanInfo.Size() {
		t.Fatalf("historical point read backing slice cap = %d >= history.log size %d, want bounded single-record buffer", cap(stored.Body), cleanInfo.Size())
	}
}

// TestScopedWriteIsolatesCorruptSiblingHistory checks that committing a fact to session A leaves sibling session B's damaged history.log untouched.
func TestScopedWriteIsolatesCorruptSiblingHistory(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	siblingB := event.Address{AgentID: "agent-a", SessionID: "session-sibling-b"}
	earlyB, _, historyB := buildSessionWithHistory(t, ctx, root, siblingB, "sib-b", 300)
	expectedB := flipMiddleByte(t, historyB)

	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("open tier beside sibling B: %v", err)
	}
	defer tier.Close()

	activeA := event.Address{AgentID: "agent-a", SessionID: "session-active-a"}
	outcome, err := sessionWALFact(t, ctx, tier, activeA, "brand-new-a-fact", event.TypeExternalInput, 401)
	if err != nil || outcome != ledger.FactCommitted {
		t.Fatalf("CommitFact on active session A failed due to sibling B scan: outcome=%v err=%v", outcome, err)
	}

	afterB, err := os.ReadFile(historyB)
	if err != nil {
		t.Fatalf("read sibling B history: %v", err)
	}
	if !bytes.Equal(afterB, expectedB) {
		t.Fatalf("active session A commit mutated sibling B history.log: len=%d want=%d", len(afterB), len(expectedB))
	}
	if _, _, err := tier.Segments.GetEvent(ctx, earlyB); !errors.Is(err, ledger.ErrArchiveCorrupt) {
		t.Fatalf("direct historical read on damaged sibling B = %v, want ErrArchiveCorrupt", err)
	}
}
