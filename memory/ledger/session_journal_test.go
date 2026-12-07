// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
package ledger_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// sessionWALKey names one fixture fact: a checkpoint under the key the
// coordinator files it with, any other event under its own id.
func sessionWALKey(addr event.Address, id event.EventID, typ string, seq int64) event.EventID {
	if typ == event.TypeCheckpoint {
		return event.EventID(event.CheckpointKey(memory.PartitionIDFromName(string(addr.AgentID)), seq-1))
	}
	return id
}

// sessionWALFact commits one event through the production whole-fact entry and
// answers the outcome the entry reported.
func sessionWALFact(t *testing.T, ctx context.Context, tier *ledger.Tier, addr event.Address, id event.EventID, typ string, seq int64) (ledger.FactCommitOutcome, error) {
	t.Helper()
	payload := []byte("state of " + id)
	if typ == event.TypeCheckpoint {
		checkpoint, err := event.CheckpointFor(event.CheckpointOffset{memory.PartitionIDFromName(string(addr.AgentID)): seq - 1}, []event.CheckpointSlice{{Name: "session", Payload: []byte(`{"ready":true}`)}})
		if err != nil {
			t.Fatal(err)
		}
		payload, err = event.CheckpointPayloadOf(checkpoint)
		if err != nil {
			t.Fatal(err)
		}
	}
	body, err := memory.BodyFromEvent(event.Event{Key: id, Type: typ, Timestamp: time.UnixMilli(seq), Owner: addr, Message: model.Message{Content: string(payload)}}, "text/plain", "keep")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := body.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return ledger.CommitFact(ctx, tier, ledger.FactCommit{Record: ledger.SegmentRecord{
		PartitionID: memory.PartitionIDFromName(string(addr.AgentID)), WindowTS: seq, Seq: seq, EventKey: sessionWALKey(addr, id, typ, seq), EventTime: seq, Body: encoded,
	}.WithChain(typ, addr.SessionID), Ref: body.Ref(), Body: []byte(body.Message.Content)})
}

// sessionWALTestFact commits one event through the production whole-fact entry.
func sessionWALTestFact(t *testing.T, ctx context.Context, tier *ledger.Tier, addr event.Address, id event.EventID, typ string, seq int64) {
	t.Helper()
	outcome, err := sessionWALFact(t, ctx, tier, addr, id, typ, seq)
	if err != nil || outcome != ledger.FactCommitted {
		t.Fatalf("commit %s = (%v, %v)", id, outcome, err)
	}
}

// sessionWALTestFiles lists the actual WAL artifacts, not test-specific derived index files.
func sessionWALTestFiles(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && entry.Name() == "journal.log" {
			files = append(files, path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return files
}

// sessionDigest states the digest of one file body as text.
func sessionDigest(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// sessionRootDigests states every file under the given roots with its digest, so
// a check names the files a maintenance added.
func sessionRootDigests(t *testing.T, roots ...string) map[string]string {
	t.Helper()
	digests := map[string]string{}
	for _, root := range roots {
		if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return nil
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			digests[path] = sessionDigest(body)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	return digests
}

// TestBatchDeletesNameTheirRange requires a delete batch to state the range it changes.
//   - a delete under no range is refused by name and the key still reads back
//   - the same delete under the framework range drops the key
func TestBatchDeletesNameTheirRange(t *testing.T) {
	ctx := context.Background()
	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: t.TempDir(), WriteRights: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tier.Close()
	log := ledger.TierFactLog(tier)
	if err := log.Put(ctx, durable.Framework(), "config:1", []byte("kept")); err != nil {
		t.Fatalf("stage the framework fact: %v", err)
	}
	if err := tier.Store.Commit(ctx, ledger.Batch{Deletes: []string{"config:1"}}); !errors.Is(err, durable.ErrScopeMissing) {
		t.Fatalf("the unscoped delete answered %v, want the named missing scope", err)
	}
	if value, held, err := log.Get(ctx, "config:1"); err != nil || !held || string(value) != "kept" {
		t.Fatalf("the refused delete left (%q, %t, %v), want the key untouched", value, held, err)
	}
	if err := tier.Store.Commit(ctx, ledger.Batch{Owner: durable.Framework(), Deletes: []string{"config:1"}}); err != nil {
		t.Fatalf("drop the framework key under its range: %v", err)
	}
	if _, held, err := log.Get(ctx, "config:1"); err != nil || held {
		t.Fatalf("the framework delete left the key: held=%t err=%v", held, err)
	}
}

// TestSessionEventsLandInSeparateWALFiles is the physical-isolation symptom before the new layout exists.
//   - two sessions of one agent and the session of another agent that reuses a session name each hold their own WAL
//   - a checkpoint of one session rewrites no other session's WAL
func TestSessionEventsLandInSeparateWALFiles(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tier.Close()
	a := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	b := event.Address{AgentID: "agent-a", SessionID: "session-b"}
	c := event.Address{AgentID: "agent-b", SessionID: "session-a"}
	sessions := []struct {
		addr event.Address
		key  event.EventID
	}{{a, "session-a-input"}, {b, "session-b-input"}, {c, "session-c-input"}}
	for at, session := range sessions {
		sessionWALTestFact(t, ctx, tier, session.addr, session.key, event.TypeExternalInput, int64(at+1))
	}
	before := map[string][]byte{}
	for _, path := range sessionWALTestFiles(t, root) {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		before[path] = body
	}
	if len(before) != len(sessions) {
		t.Fatalf("the root holds %d WAL file(s), want one per session of the %d complete addresses", len(before), len(sessions))
	}
	for path, body := range before {
		held := 0
		for _, session := range sessions {
			if bytes.Contains(body, []byte(session.key)) {
				held++
			}
		}
		if held != 1 {
			t.Fatalf("%s states the events of %d session(s), want the events of one complete address alone", path, held)
		}
	}
	sessionWALTestFact(t, ctx, tier, a, "session-a-checkpoint", event.TypeCheckpoint, 9)
	for path, old := range before {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(old, []byte("session-a-input")) && sha256.Sum256(body) != sha256.Sum256(old) {
			t.Fatalf("A's checkpoint rewrote the WAL %s of another session", path)
		}
	}
}

// TestSessionWALSwitchKeepsOneActiveFile requires a checkpoint that supersedes the previous one to add no file.
//   - two checkpoints of one session settle its history beside a session that holds still
//   - the checkpoint after them moves the superseded one out without adding a file, and it leaves the active WAL
//   - a later process reads every fact back by identity
func TestSessionWALSwitchKeepsOneActiveFile(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatal(err)
	}
	a := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	b := event.Address{AgentID: "agent-a", SessionID: "session-b"}
	sessionWALTestFact(t, ctx, tier, b, "stable-b", event.TypeExternalInput, 1)
	sessionWALTestFact(t, ctx, tier, a, "early-a", event.TypeExternalInput, 2)
	sessionWALTestFact(t, ctx, tier, a, "cut-a-1", event.TypeCheckpoint, 3)
	sessionWALTestFact(t, ctx, tier, a, "cut-a-2", event.TypeCheckpoint, 4)
	settled := sessionRootDigests(t, root, root+".archive")
	superseded := sessionWALKey(a, "", event.TypeCheckpoint, 4)
	sessionWALTestFact(t, ctx, tier, a, "cut-a-3", event.TypeCheckpoint, 5)
	var added []string
	for path := range sessionRootDigests(t, root, root+".archive") {
		if _, held := settled[path]; !held {
			added = append(added, path)
		}
	}
	if len(added) != 0 {
		t.Fatalf("a checkpoint that supersedes the previous one added %v, want the file set of one active WAL per session", added)
	}
	held := 0
	for _, path := range sessionWALTestFiles(t, root) {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(body, []byte(superseded)) {
			held++
		}
	}
	if held != 0 {
		t.Fatalf("the superseded checkpoint %s still stands in %d active WAL file(s), want the history alone", superseded, held)
	}
	if err := tier.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	for _, key := range []event.EventID{"stable-b", "early-a", sessionWALKey(a, "", event.TypeCheckpoint, 3), sessionWALKey(a, "", event.TypeCheckpoint, 4), sessionWALKey(a, "", event.TypeCheckpoint, 5)} {
		if _, held, err := reopened.Segments.GetEvent(ctx, key); err != nil || !held {
			t.Fatalf("read %s back after the switches: held=%t err=%v", key, held, err)
		}
	}
}

// TestSessionWALSwitchPartialHistoryAppendKeepsFacts requires a partly landed history append to be cut before the retry appends behind it.
//   - positive: the next checkpoint of the same session retries the switch and every moved fact reads back
//   - positive: the history log ends at a whole frame and a write-rights reopen reads every committed fact
//   - negative: the switch stopped at the partial history step answers the uncertain outcome and keeps the last good WAL
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestSessionWALSwitchPartialHistoryAppendKeepsFacts(t *testing.T) {
	ctx := context.Background()
	a := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	firstCut := sessionWALKey(a, "", event.TypeCheckpoint, 3)
	stoppedCut := sessionWALKey(a, "", event.TypeCheckpoint, 4)
	retryCut := sessionWALKey(a, "", event.TypeCheckpoint, 5)
	root := t.TempDir()
	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tier.Close()
	sessionWALTestFact(t, ctx, tier, a, "old-a", event.TypeExternalInput, 2)
	sessionWALTestFact(t, ctx, tier, a, firstCut, event.TypeCheckpoint, 3)
	if !ledger.SetSessionWALSwitchFault(tier.Store, "partial-history") {
		t.Fatal("the engine states no session WAL switch seam")
	}
	outcome, err := sessionWALFact(t, ctx, tier, a, stoppedCut, event.TypeCheckpoint, 4)
	if !errors.Is(err, ledger.ErrCommitUncertain) || outcome != ledger.FactUncertain {
		t.Fatalf("the checkpoint stopped at the partial history step = (%v, %v), want the uncertain outcome", outcome, err)
	}
	if !ledger.SetSessionWALSwitchFault(tier.Store, "") {
		t.Fatal("the seam states no clear step")
	}
	if _, err := sessionWALFact(t, ctx, tier, a, retryCut, event.TypeCheckpoint, 5); err != nil {
		t.Fatalf("the next checkpoint retried the switch behind the torn tail: %v", err)
	}
	for _, key := range []event.EventID{"old-a", firstCut, stoppedCut, retryCut} {
		if _, held, err := tier.Segments.GetEvent(ctx, key); err != nil || !held {
			t.Fatalf("the retried switch read %s = held=%t err=%v, want the fact the torn tail must not lose", key, held, err)
		}
	}
	if err := tier.Close(); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash("sessions/agent-a/session-a"), "history.log"))
	if err != nil || len(body) == 0 {
		t.Fatalf("the history log after the retry = (%d byte(s), %v), want the confirmed records behind the cut tail", len(body), err)
	}
	if complete := ledger.HistoryWholeBytes(body); complete != int64(len(body)) {
		t.Fatalf("the history log ends in a torn frame at the byte %d of %d, want the whole frame the retry appended behind", complete, len(body))
	}
	reopened, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	for _, key := range []event.EventID{"old-a", firstCut, stoppedCut, retryCut} {
		if _, held, err := reopened.Segments.GetEvent(ctx, key); err != nil || !held {
			t.Fatalf("the write-rights reopen read %s = held=%t err=%v, want every committed fact", key, held, err)
		}
	}
}

// uncertainStore lets one commit land whole and then answers the uncertain
// outcome, the report an engine gives when it cannot name what reached the disk.
type uncertainStore struct {
	ledger.AtomicStore
	armed bool
}

func (s *uncertainStore) Commit(ctx context.Context, batch ledger.Batch) error {
	if !s.armed || len(batch.Puts) == 0 {
		return s.AtomicStore.Commit(ctx, batch)
	}
	s.armed = false
	if err := s.AtomicStore.Commit(ctx, batch); err != nil {
		return err
	}
	return ledger.ErrCommitUncertain
}

// TestSessionWALSwitchFailureKeepsOldFile requires a checkpoint whose durable outcome the engine could not name to keep the last good WAL.
//   - the facts before the uncertain checkpoint read back from a process that took no part in it
//   - the retry under the same identity publishes nothing a second time
//   - the session beside the failed checkpoint keeps its WAL as it was
func TestSessionWALSwitchFailureKeepsOldFile(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	open := func(engine ledger.AtomicStore) *ledger.Tier {
		t.Helper()
		tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, Engine: engine})
		if err != nil {
			t.Fatal(err)
		}
		return tier
	}
	view := func() *ledger.Tier {
		t.Helper()
		tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root})
		if err != nil {
			t.Fatal(err)
		}
		return tier
	}
	engine, err := ledger.OpenAtomicStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatal(err)
	}
	store := &uncertainStore{AtomicStore: engine}
	tier := open(store)
	a := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	b := event.Address{AgentID: "agent-a", SessionID: "session-b"}
	sessionWALTestFact(t, ctx, tier, b, "stable-b", event.TypeExternalInput, 1)
	sessionWALTestFact(t, ctx, tier, a, "old-a", event.TypeExternalInput, 2)
	sessionWALTestFact(t, ctx, tier, a, "cut-a-1", event.TypeCheckpoint, 3)
	store.armed = true
	if _, err := sessionWALFact(t, ctx, tier, a, "cut-a-2", event.TypeCheckpoint, 4); !errors.Is(err, ledger.ErrCommitUncertain) {
		t.Fatalf("the armed barrier answered %v, want the named uncertain outcome", err)
	}
	observer := view()
	for _, key := range []event.EventID{"stable-b", "old-a", sessionWALKey(a, "", event.TypeCheckpoint, 3)} {
		if _, held, err := observer.Segments.GetEvent(ctx, key); err != nil || !held {
			t.Fatalf("the last good WAL was lost behind the uncertain checkpoint: read %s = held=%t err=%v", key, held, err)
		}
	}
	if err := observer.Close(); err != nil {
		t.Fatal(err)
	}
	count := tier.Segments.EventCount()
	outcome, err := sessionWALFact(t, ctx, tier, a, "cut-a-2", event.TypeCheckpoint, 4)
	if err != nil || (outcome != ledger.FactAlreadyPresent && outcome != ledger.FactCommitted) {
		t.Fatalf("the retry of the uncertain checkpoint = (%v, %v), want the one fact under its identity", outcome, err)
	}
	if got := tier.Segments.EventCount(); got != count {
		t.Fatalf("the retry moved the event count from %d to %d, want the one fact stated once", count, got)
	}
	observer = view()
	for _, key := range []event.EventID{"old-a", sessionWALKey(a, "", event.TypeCheckpoint, 3), sessionWALKey(a, "", event.TypeCheckpoint, 4)} {
		if _, held, err := observer.Segments.GetEvent(ctx, key); err != nil || !held {
			t.Fatalf("read %s back from a view that took no part in the retry: held=%t err=%v", key, held, err)
		}
	}
	if err := observer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tier.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestSessionIdentityRead locates an EventID in the session that committed it.
func TestSessionIdentityRead(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatal(err)
	}
	a := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	b := event.Address{AgentID: "agent-a", SessionID: "session-b"}
	sessionWALTestFact(t, ctx, tier, a, "identity-a", event.TypeExternalInput, 1)
	sessionWALTestFact(t, ctx, tier, b, "identity-b", event.TypeExternalInput, 2)
	if err := tier.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	for _, tc := range []struct {
		key  event.EventID
		addr event.Address
	}{{"identity-a", a}, {"identity-b", b}} {
		stored, held, err := reopened.Segments.GetEvent(ctx, tc.key)
		if err != nil || !held {
			t.Fatalf("read %s after reopen: held=%t err=%v", tc.key, held, err)
		}
		body, err := memory.DecodeEventBody(stored.Body)
		if err != nil || body.Owner != tc.addr {
			t.Fatalf("the identity %s resolved to %v, want %v", tc.key, body.Owner, tc.addr)
		}
	}
	for _, addr := range []event.Address{a, b} {
		body, err := memory.BodyFromEvent(event.Event{Key: "identity-a", Type: event.TypeExternalInput, Timestamp: time.UnixMilli(9), Owner: addr, Message: model.Message{Content: "conflict"}}, "text/plain", "keep")
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := body.Encode()
		if err != nil {
			t.Fatal(err)
		}
		outcome, err := ledger.CommitFact(ctx, reopened, ledger.FactCommit{Record: ledger.SegmentRecord{PartitionID: 1, WindowTS: 9, Seq: 9, EventKey: "identity-a", EventTime: 9, Body: encoded}.WithChain(event.TypeExternalInput, addr.SessionID), Ref: body.Ref(), Body: []byte("conflict")})
		if outcome != ledger.FactConflict || err == nil {
			t.Fatalf("the same identity under %v returned (%v, %v), want a named conflict", addr, outcome, err)
		}
	}
	if got := reopened.Segments.EventCount(); got != 2 {
		t.Fatalf("the reopened count is %d after duplicate/conflicting submissions, want 2", got)
	}
}

// legacyJournalFixture is a valid version-two frame captured from the shared-journal baseline with one synthetic key.
const legacyJournalFixture = "0000006948c3a2237b2276657273696f6e223a322c22636f6d6d69747465645f61745f6e73223a313739363430363035373632343936393030302c2270757473223a5b7b226b6579223a226c65676163792d66616374222c2276616c7565223a22645735306233566a6147566b227d5d7d"

// TestSessionWALRejectsLegacyRoot rejects the shared journal instead of treating it as a fresh session root.
func TestSessionWALRejectsLegacyRoot(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "kv"), 0o700); err != nil {
		t.Fatal(err)
	}
	body, err := hex.DecodeString(legacyJournalFixture)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "kv", "journal.log")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	before := sha256.Sum256(body)
	_, err = ledger.OpenAtomicStore(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if !errors.Is(err, ledger.ErrJournalLegacyLayout) {
		t.Fatalf("the legacy root opened with %v, want the named legacy layout refusal", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(after) != before {
		t.Fatal("the refused shared journal was modified")
	}
}

// TestSessionWALRejectsOtherSessionFact refuses a record whose session declaration contradicts the event owner.
func TestSessionWALRejectsOtherSessionFact(t *testing.T) {
	ctx := context.Background()
	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: t.TempDir(), WriteRights: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tier.Close()
	a := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	b := event.Address{AgentID: "agent-a", SessionID: "session-b"}
	body, err := memory.BodyFromEvent(event.Event{Key: "mixed-session", Type: event.TypeExternalInput, Timestamp: time.UnixMilli(1), Owner: a}, "text/plain", "keep")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := body.Encode()
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := ledger.CommitFact(ctx, tier, ledger.FactCommit{Record: ledger.SegmentRecord{PartitionID: 1, WindowTS: 1, Seq: 1, EventKey: "mixed-session", EventTime: 1, Body: encoded}.WithChain(event.TypeExternalInput, b.SessionID), Ref: body.Ref(), Body: nil})
	if err == nil || outcome != ledger.FactRefused {
		t.Fatalf("the contradictory session record landed = (%v, %v), want a named refusal", outcome, err)
	}
}

// TestSessionCommitIsAtomic checks the whole event family of one session.
func TestSessionCommitIsAtomic(t *testing.T) {
	ctx := context.Background()
	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: t.TempDir(), WriteRights: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tier.Close()
	addr := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	sessionWALTestFact(t, ctx, tier, addr, "atomic-event", event.TypeExternalInput, 1)
	stored, held, err := tier.Segments.GetEvent(ctx, "atomic-event")
	if err != nil || !held {
		t.Fatalf("the event family is not intact: held=%t err=%v", held, err)
	}
	body, err := memory.DecodeEventBody(stored.Body)
	if err != nil || body.Key != "atomic-event" || body.Owner != addr {
		t.Fatalf("the committed event changed identity or ownership: %+v, %v", body, err)
	}
}

// sessionHistoryFiles lists the WAL artifacts and the history logs of one session
// directory, so a check states the steady file set a switch leaves.
func sessionHistoryFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			if entry.Name() == "segments" {
				t.Fatalf("%s holds a segments directory, want one active WAL and one history log", dir)
			}
			continue
		}
		files = append(files, entry.Name())
	}
	return files
}

// sessionDirDigests states every file under one directory with its digest.
func sessionDirDigests(t *testing.T, dir string) map[string]string {
	t.Helper()
	return sessionRootDigests(t, dir)
}

// TestSessionWALSwitchFaultsKeepLastGoodWAL stops the session WAL switch at each of its five steps and requires the last good copy to serve.
//   - a view that took no part in the stopped commit reads every fact back
//   - a retry of the same checkpoint identity moves no count and publishes nothing twice
//   - the converged history states the superseded record once
//   - the session beside the stopped one holds byte for byte still
//   - the session ends on one active WAL and one history log, and no stopped step leaves a file behind
func TestSessionWALSwitchFaultsKeepLastGoodWAL(t *testing.T) {
	ctx := context.Background()
	a := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	b := event.Address{AgentID: "agent-a", SessionID: "session-b"}
	partition := memory.PartitionIDFromName(string(a.AgentID))
	firstCut := sessionWALKey(a, "", event.TypeCheckpoint, 3)
	stoppedCut := sessionWALKey(a, "", event.TypeCheckpoint, 4)
	for _, step := range []string{"history", "write", "sync", "rename", "dirsync"} {
		func(t *testing.T) {
			root := t.TempDir()
			tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
			if err != nil {
				t.Fatal(err)
			}
			defer tier.Close()
			sessionWALTestFact(t, ctx, tier, b, "stable-b", event.TypeExternalInput, 1)
			sessionWALTestFact(t, ctx, tier, a, "old-a", event.TypeExternalInput, 2)
			sessionWALTestFact(t, ctx, tier, a, firstCut, event.TypeCheckpoint, 3)
			beside := sessionDirDigests(t, filepath.Join(root, "sessions", "agent-a", "session-b"))
			if !ledger.SetSessionWALSwitchFault(tier.Store, step) {
				t.Fatal("the engine states no session WAL switch seam")
			}
			outcome, err := sessionWALFact(t, ctx, tier, a, stoppedCut, event.TypeCheckpoint, 4)
			if !errors.Is(err, ledger.ErrCommitUncertain) || outcome != ledger.FactUncertain {
				t.Fatalf("the checkpoint stopped at the %s step = (%v, %v), want the uncertain outcome", step, outcome, err)
			}
			observer, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root})
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range []event.EventID{"stable-b", "old-a", firstCut, stoppedCut} {
				if _, held, err := observer.Segments.GetEvent(ctx, key); err != nil || !held {
					t.Fatalf("the last good WAL read of %s = held=%t err=%v", key, held, err)
				}
			}
			if err := observer.Close(); err != nil {
				t.Fatal(err)
			}
			count := tier.Segments.EventCount()
			retried, err := sessionWALFact(t, ctx, tier, a, stoppedCut, event.TypeCheckpoint, 4)
			if err != nil || (retried != ledger.FactAlreadyPresent && retried != ledger.FactCommitted) {
				t.Fatalf("the retry of the stopped checkpoint = (%v, %v), want the one fact under its identity", retried, err)
			}
			if got := tier.Segments.EventCount(); got != count {
				t.Fatalf("the retry moved the event count from %d to %d, want the one fact stated once", count, got)
			}
			if !ledger.SetSessionWALSwitchFault(tier.Store, "") {
				t.Fatal("the engine states no session WAL switch seam")
			}
			sessionWALTestFact(t, ctx, tier, a, sessionWALKey(a, "", event.TypeCheckpoint, 5), event.TypeCheckpoint, 5)
			if after := sessionDirDigests(t, filepath.Join(root, "sessions", "agent-a", "session-b")); !sameSessionFiles(beside, after) {
				t.Fatalf("the session beside the switch moved from %v to %v, want it byte for byte still", beside, after)
			}
			if err := tier.Close(); err != nil {
				t.Fatal(err)
			}
			for _, key := range []event.EventID{firstCut, stoppedCut} {
				if frames := ledger.SessionHistoryFramesStatingKey(root, fmt.Sprintf("%d:idx:%s", partition, key)); frames > 1 {
					t.Fatalf("the history states %s in %d frames after the retry, want one", key, frames)
				}
			}
			reopened, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root})
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			for _, key := range []event.EventID{"stable-b", "old-a", firstCut, stoppedCut, sessionWALKey(a, "", event.TypeCheckpoint, 5)} {
				if _, held, err := reopened.Segments.GetEvent(ctx, key); err != nil || !held {
					t.Fatalf("the converged root read of %s = held=%t err=%v", key, held, err)
				}
			}
			files := sessionHistoryFiles(t, filepath.Join(root, "sessions", "agent-a", "session-a"))
			counts := map[string]int{}
			for _, name := range files {
				counts[name]++
			}
			if counts["journal.log"] != 1 || counts["history.log"] != 1 {
				t.Fatalf("the session ends with %v, want one active WAL and one history log", files)
			}
			for _, name := range files {
				switch name {
				case "journal.log", "history.log", "order.log", "slots", "order.line":
				default:
					t.Fatalf("the session holds %q, want no file beside its WAL, its history and their indexes", name)
				}
			}
		}(t)
	}
}

// sameSessionFiles reports whether two digests name the same files with the same bytes.
func sameSessionFiles(left, right map[string]string) bool {
	if len(left) != len(right) {
		return false
	}
	for path, digest := range left {
		if right[path] != digest {
			return false
		}
	}
	return true
}

// TestSessionHistoryTailIsCutAndReported requires a history log whose tail its writer did not finish to serve the frames before it and to state the cut by name.
//   - the writing view cuts the tail and reports the byte it cut from
//   - the read view serves the whole frames and cuts nothing
//   - the facts the complete frames carry read back by identity
func TestSessionHistoryTailIsCutAndReported(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	a := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatal(err)
	}
	sessionWALTestFact(t, ctx, tier, a, "old-a", event.TypeExternalInput, 2)
	sessionWALTestFact(t, ctx, tier, a, sessionWALKey(a, "", event.TypeCheckpoint, 3), event.TypeCheckpoint, 3)
	sessionWALTestFact(t, ctx, tier, a, sessionWALKey(a, "", event.TypeCheckpoint, 4), event.TypeCheckpoint, 4)
	if err := tier.Close(); err != nil {
		t.Fatal(err)
	}
	history := filepath.Join(root, "sessions", "agent-a", "session-a", "history.log")
	whole := sessionHistoryFileSize(t, history)
	damaged := []byte{0, 0, 0, 9, 1, 2, 3}
	file, err := os.OpenFile(history, os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(damaged); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	observer, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if _, held, err := observer.Segments.GetEvent(ctx, "old-a"); err != nil || !held {
		t.Fatalf("the read view beside the torn history read old-a = held=%t err=%v", held, err)
	}
	if got := sessionHistoryFileSize(t, history); got != whole+int64(len(damaged)) {
		t.Fatalf("the read view cut the history to %d byte(s) beside the %d it states, want a read view that cuts nothing", got, whole+int64(len(damaged)))
	}
	if err := observer.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	for _, key := range []event.EventID{"old-a", sessionWALKey(a, "", event.TypeCheckpoint, 3), sessionWALKey(a, "", event.TypeCheckpoint, 4)} {
		if _, held, err := reopened.Segments.GetEvent(ctx, key); err != nil || !held {
			t.Fatalf("the cut history read of %s = held=%t err=%v", key, held, err)
		}
	}
	if got := sessionHistoryFileSize(t, history); got != whole {
		t.Fatalf("the writing view cut the history to %d byte(s), want the last complete frame at %d", got, whole)
	}
	notice, held := reopened.Store.(interface{ SessionHistoryNotice() string })
	if !held || !strings.Contains(notice.SessionHistoryNotice(), "last complete frame") {
		t.Fatalf("the writing view reports %q, want the named report of the history tail it cut", notice.SessionHistoryNotice())
	}
}

// sessionHistoryFileSize answers the byte count of one history log.
func sessionHistoryFileSize(t *testing.T, path string) int64 {
	t.Helper()
	stat, err := os.Stat(path)
	if err != nil {
		t.Fatalf("read the size of %s: %v", path, err)
	}
	return stat.Size()
}

// boundPointRead is the point read one bound fact face states beside the
// durable fact-log port: the read names one key, so a face bound to one range
// answers that key from its own range alone.
type boundPointRead interface {
	Get(ctx context.Context, key string) ([]byte, bool, error)
}

// TestFrameworkReadsStayInTheirRange requires a bound read face to answer the one range it is bound to.
//   - the framework face answers the framework key and answers the session key as absent
//   - the session face answers the session key and answers the framework key as absent
//   - a write naming another range than the face answers is refused by name and stages no key
//   - the framework face writes its own range and reads that write back
//   - the unbound TierFacts scan still answers both keys, because it is the explicit cross-range read
func TestFrameworkReadsStayInTheirRange(t *testing.T) {
	ctx := context.Background()
	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageJournal, Root: t.TempDir(), WriteRights: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tier.Close()
	addr := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	const (
		prefix       = "tagent/"
		sessionKey   = "tagent/task/v1/spec:session-task"
		frameworkKey = "tagent/config/v1/fact:00000000000000000001"
	)
	facts := ledger.TierFactLog(tier)
	if err := facts.Put(ctx, durable.Session(addr), sessionKey, []byte("session-body")); err != nil {
		t.Fatalf("commit the session fact: %v", err)
	}
	if err := facts.Put(ctx, durable.Framework(), frameworkKey, []byte("framework-body")); err != nil {
		t.Fatalf("commit the framework fact: %v", err)
	}

	framework := facts.In(durable.Framework())
	answered, err := framework.Scan(ctx, prefix)
	if err != nil {
		t.Fatalf("read the framework range: %v", err)
	}
	if len(answered) != 1 || string(answered[frameworkKey]) != "framework-body" {
		t.Fatalf("the framework face answered %d pair(s) %v, want the framework key alone", len(answered), answered)
	}
	frameworkRead, holdsPointRead := framework.(boundPointRead)
	if !holdsPointRead {
		t.Fatal("the framework face states no point read")
	}
	if _, held, err := frameworkRead.Get(ctx, sessionKey); err != nil || held {
		t.Fatalf("the framework face answered the session key: held=%t err=%v", held, err)
	}

	session := facts.In(durable.Session(addr))
	answered, err = session.Scan(ctx, prefix)
	if err != nil {
		t.Fatalf("read the session range: %v", err)
	}
	if len(answered) != 1 || string(answered[sessionKey]) != "session-body" {
		t.Fatalf("the session face answered %d pair(s) %v, want the session key alone", len(answered), answered)
	}
	sessionRead, holdsPointRead := session.(boundPointRead)
	if !holdsPointRead {
		t.Fatal("the session face states no point read")
	}
	if _, held, err := sessionRead.Get(ctx, frameworkKey); err != nil || held {
		t.Fatalf("the session face answered the framework key: held=%t err=%v", held, err)
	}

	if err := framework.Put(ctx, durable.Session(addr), sessionKey, []byte("refused")); !errors.Is(err, ledger.ErrBoundScopeMismatch) {
		t.Fatalf("the framework face wrote a session key: %v, want the named scope mismatch", err)
	}
	if err := session.Put(ctx, durable.Framework(), frameworkKey, []byte("refused")); !errors.Is(err, ledger.ErrBoundScopeMismatch) {
		t.Fatalf("the session face wrote a framework key: %v, want the named scope mismatch", err)
	}
	if value, held, err := facts.Get(ctx, sessionKey); err != nil || !held || string(value) != "session-body" {
		t.Fatalf("the refused write left (%q, %t, %v), want the session fact untouched", value, held, err)
	}
	if value, held, err := facts.Get(ctx, frameworkKey); err != nil || !held || string(value) != "framework-body" {
		t.Fatalf("the refused write left (%q, %t, %v), want the framework fact untouched", value, held, err)
	}

	crossRange, err := facts.Scan(ctx, prefix)
	if err != nil {
		t.Fatalf("read both ranges: %v", err)
	}
	if len(crossRange) != 2 || string(crossRange[sessionKey]) != "session-body" || string(crossRange[frameworkKey]) != "framework-body" {
		t.Fatalf("the unbound scan answered %d pair(s) %v, want both ranges", len(crossRange), crossRange)
	}

	const secondFrameworkKey = "tagent/config/v1/fact:00000000000000000002"
	if err := framework.Put(ctx, durable.Framework(), secondFrameworkKey, []byte("framework-second")); err != nil {
		t.Fatalf("the framework face wrote its own range: %v", err)
	}
	if value, held, err := frameworkRead.Get(ctx, secondFrameworkKey); err != nil || !held || string(value) != "framework-second" {
		t.Fatalf("the framework face read its own write back as (%q, %t, %v)", value, held, err)
	}
}
