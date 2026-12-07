// The session history read path of one journal view: a key the active WAL states no
// entry for is located through the typed navigation of the session's history log, and the
// three failures of that read — no statement, an absent file, damaged bytes — stay
// distinct.
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
package ledger

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
)

// TestBatchRejectsCrossSessionOwner rejects every batch whose declared scope is not the scope of the records it carries, before it lands a key.
//   - a batch whose scope is one session and whose pairs carry a record of another session
//   - a batch that carries data and names no scope
//   - a session scope whose address names no agent
//   - a session scope whose address names no session
//   - Each case answers the named refusal and leaves the store holding no key of the refused batch.
func TestBatchRejectsCrossSessionOwner(t *testing.T) {
	ctx := context.Background()
	tier, err := OpenTier(ctx, StorageConfig{Type: StorageJournal, Root: t.TempDir(), WriteRights: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tier.Close()
	a := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	b := event.Address{AgentID: "agent-a", SessionID: "session-b"}
	plan := func(rec SegmentRecord) *segmentEventPlan {
		t.Helper()
		tier.Segments.mu.Lock()
		defer tier.Segments.mu.Unlock()
		planned, err := tier.Segments.planEventLocked(ctx, rec)
		if err != nil {
			t.Fatalf("plan the record %s: %v", rec.EventKey, err)
		}
		return planned
	}
	first := plan(SegmentRecord{PartitionID: 1, WindowTS: 1, Seq: 1, EventKey: "a", EventTime: 1, Body: []byte("a")}.WithChain(event.TypeExternalInput, a.SessionID))
	second := plan(SegmentRecord{PartitionID: 1, WindowTS: 1, Seq: 2, EventKey: "b", EventTime: 2, Body: []byte("b")}.WithChain(event.TypeExternalInput, b.SessionID))
	cases := []struct {
		name  string
		owner durable.Scope
		plans []*segmentEventPlan
		want  error
	}{
		{name: "another session's record under one scope", owner: durable.Session(a), plans: []*segmentEventPlan{first, second}, want: ErrBatchScopeMismatch},
		{name: "no scope", owner: durable.Scope{}, plans: []*segmentEventPlan{first}, want: durable.ErrScopeMissing},
		{name: "an address naming no agent", owner: durable.Session(event.Address{SessionID: a.SessionID}), plans: []*segmentEventPlan{first}, want: durable.ErrScopeIncomplete},
		{name: "an address naming no session", owner: durable.Session(event.Address{AgentID: a.AgentID}), plans: []*segmentEventPlan{first}, want: durable.ErrScopeIncomplete},
	}
	for _, tc := range cases {
		func(t *testing.T) {
			count := tier.Segments.EventCount()
			batch, err := planBatch(tc.owner, tc.plans...)
			if !errors.Is(err, tc.want) {
				t.Fatalf("the batch = %+v, %v, want the named refusal %v", batch, err, tc.want)
			}
			if len(batch.Puts) != 0 || !batch.Owner.IsZero() {
				t.Fatalf("the refused batch carries %d pair(s) under %v, want no key of a refused batch", len(batch.Puts), batch.Owner)
			}
			for _, key := range []event.EventID{"a", "b"} {
				if _, held, err := tier.Segments.GetEvent(ctx, key); err != nil || held {
					t.Fatalf("the refused batch left %s in the store: held=%t err=%v", key, held, err)
				}
			}
			if got := tier.Segments.EventCount(); got != count {
				t.Fatalf("the refused batch moved the event count from %d to %d", count, got)
			}
		}(t)
	}
}

// TestSessionNavigationDamageIsNotAbsence requires a damaged or withdrawn navigation entry to rebuild from the committed fact.
//   - an index entry the store cannot decode, a withdrawn index entry and a withdrawn window statement each name no absent fact
//   - the read answers the committed fact after each damage
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestSessionNavigationDamageIsNotAbsence(t *testing.T) {
	ctx := context.Background()
	tier := factProbeRoot(t, ctx, t.TempDir(), &factProbeEngine{})
	defer tier.Close()
	if outcome, err := CommitFact(ctx, tier, factProbeFact([]byte("the fact the navigation states"))); err != nil || outcome != FactCommitted {
		t.Fatalf("commit the fact = %v, %v, want the committed outcome", outcome, err)
	}
	damage := []struct {
		name  string
		batch Batch
	}{
		{name: "undecodable index entry", batch: Batch{Owner: durable.Session(factProbeOwner), Puts: []Pair{{Key: "1:idx:whole-fact", Value: []byte("unstated")}}}},
		{name: "withdrawn index entry", batch: Batch{Owner: durable.Session(factProbeOwner), Deletes: []string{"1:idx:whole-fact"}}},
		{name: "withdrawn window statement", batch: Batch{Owner: durable.Session(factProbeOwner), Deletes: []string{fmt.Sprintf("1:meta:%d", factProbeWindow)}}},
	}
	for _, step := range damage {
		func(t *testing.T) {
			if err := tier.Segments.kv.Commit(ctx, step.batch); err != nil {
				t.Fatalf("damage the navigation: %v", err)
			}
			if _, held, err := tier.Segments.GetEvent(ctx, "whole-fact"); err != nil || !held {
				t.Fatalf("the read beside a %s answered held=%t err=%v, want the committed fact: a damaged navigation names no absent fact", step.name, held, err)
			}
		}(t)
	}
}

// sessionProbeFact names one fact of one partition in the probe window, so two
// sessions of two agents commit through the production entry beside each other.
// A checkpoint states the payload of a real cut — the watermark its partition stands at
// beside one session slice — so the commit is the typed cut the session WAL switch
// recognises, and it takes the content identity of that cut as its key.
func sessionProbeFact(t *testing.T, partition int, seq int64, typ string, session event.SessionID) FactCommit {
	t.Helper()
	owner := event.Address{AgentID: event.AgentID(fmt.Sprintf("agent-%d", partition)), SessionID: session}
	key := event.EventID(fmt.Sprintf("fact-%d-%s-%d", partition, session, seq))
	content := []byte(fmt.Sprintf("the original of %s", key))
	if typ == event.TypeCheckpoint {
		offset := event.CheckpointOffset{partition: seq - 1}
		slices := []event.CheckpointSlice{{Name: "session", Payload: []byte(`{"ready":true}`)}}
		checkpoint, err := event.CheckpointFor(offset, slices)
		if err != nil {
			t.Fatalf("render the checkpoint of %v at %d: %v", owner, seq, err)
		}
		payload, err := event.CheckpointPayloadOf(checkpoint)
		if err != nil {
			t.Fatalf("dump the payload of the checkpoint of %v at %d: %v", owner, seq, err)
		}
		stated, err := event.CheckpointSessionKey(owner, offset, slices)
		if err != nil {
			t.Fatalf("name the checkpoint of %v at %d: %v", owner, seq, err)
		}
		key, content = event.EventID(stated), payload
	}
	return FactCommit{
		Record: SegmentRecord{
			PartitionID: partition, WindowTS: factProbeWindow, Seq: seq, EventKey: key, EventTime: factProbeWindow, Body: factProbeEventBody(content),
		}.WithChain(typ, session),
		Ref: OriginalRef{
			Key: key, Owner: owner,
			Format: "text/plain", RetentionPolicy: "keep",
		},
		Body: content,
	}
}

// historyResidenceOf answers what one history navigation holds of the generation it last
// read: the frames of that generation, the log bytes those frames span with every
// reference stamp counted as its field alone inside the encoding its frame states it in,
// and the key statements its reads filed.
func historyResidenceOf(navigation *historyNavigation) (entries int, frameBytes int64, statements int) {
	if navigation == nil || navigation.snapshot == nil {
		return 0, 0, 0
	}
	for _, frame := range navigation.snapshot.frames {
		frameBytes += sessionFrameStampsCounted(frame.payload) + journalFrameHeaderBytes
	}
	return len(navigation.snapshot.frames), frameBytes, len(navigation.statements)
}

// historyFramesOfTest answers how many whole frames the bytes of one history log state,
// walked from the frame headers alone so a located statement is checked against the
// bytes instead of the walk that reported it.
func historyFramesOfTest(t *testing.T, path string) int {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the history log %s: %v", path, err)
	}
	frames := 0
	for offset := int64(0); offset+journalFrameHeaderBytes <= int64(len(body)); {
		length := int64(binary.BigEndian.Uint32(body[offset : offset+4]))
		end := offset + journalFrameHeaderBytes + length
		if length > journalMaxFrameBytes || end > int64(len(body)) {
			break
		}
		frames++
		offset = end
	}
	return frames
}

// sessionStoredAtField matches the wall-clock stamp one stored reference carries. The
// digits of that stamp vary with the moment the commit landed: Go cuts the trailing
// zeroes of a stamped second's fraction, so two commits state fractions of different
// widths. A reading of the bytes a commit writes counts the stamp as its field alone, so
// what one session pays beside another session's events is stated by every other byte the
// file holds and by no part of a clock the test cannot set.
var sessionStoredAtField = regexp.MustCompile(`"stored_at":"[^"]*"`)

// sessionStoredAtPlaceholder is the form the stamp is counted in, so two readings of the
// same records state one number whatever moment they were written.
const sessionStoredAtPlaceholder = `"stored_at":""`

// sessionStampsCounted answers the length of the given bytes with each reference stamp
// counted as its field alone, and every other byte counted as it stands.
func sessionStampsCounted(body []byte) int64 {
	if len(sessionStoredAtField.FindAllIndex(body, -1)) == 0 {
		return int64(len(body))
	}
	return int64(len(sessionStoredAtField.ReplaceAllLiteral(body, []byte(sessionStoredAtPlaceholder))))
}

// sessionFrameStampsCounted answers the counted length of one frame payload. A frame
// states the values its commit wrote base64 encoded, so the stamp a value holds is
// reached through the record the payload is and never through a match on the file's
// bytes, and the width a stamp is counted with is the width its value takes in the frame:
// the base64 encoding of a value states four bytes per group of three, so one digit more
// or less of a stamp moves the counted payload by four bytes or by none.
func sessionFrameStampsCounted(payload []byte) int64 {
	var record journalRecord
	if err := json.Unmarshal(payload, &record); err != nil {
		return sessionStampsCounted(payload)
	}
	counted := int64(len(payload))
	for _, put := range record.Puts {
		stamped := sessionStampsCounted(put.Value)
		counted += int64(base64.StdEncoding.EncodedLen(int(stamped))) - int64(base64.StdEncoding.EncodedLen(len(put.Value)))
	}
	return counted
}

// sessionLogStampsCounted answers the counted length of one log of whole frames: the
// frame headers as they stand and every payload counted with its stamp as its field
// alone. The second answer reports whether the bytes state frames and nothing else, so a
// file of another layout is counted as its bytes stand.
func sessionLogStampsCounted(body []byte) (int64, bool) {
	counted, offset := int64(0), int64(0)
	for offset+journalFrameHeaderBytes <= int64(len(body)) {
		length := int64(binary.BigEndian.Uint32(body[offset : offset+4]))
		end := offset + journalFrameHeaderBytes + length
		if length > journalMaxFrameBytes || end > int64(len(body)) {
			return 0, false
		}
		counted += journalFrameHeaderBytes + sessionFrameStampsCounted(body[offset+journalFrameHeaderBytes:end])
		offset = end
	}
	if offset != int64(len(body)) {
		return 0, false
	}
	return counted, true
}

// sessionRootFiles states the counted size and digest of every file under the given roots.
// A log of frames is counted frame by frame, so the stamp of a value it carries is its
// field alone inside the encoding the frame states it in; every other file is counted as
// its bytes stand.
func sessionRootFiles(t *testing.T, roots ...string) map[string][2]any {
	t.Helper()
	files := map[string][2]any{}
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
			counted, frames := sessionLogStampsCounted(body)
			if !frames {
				counted = sessionStampsCounted(body)
			}
			files[path] = [2]any{counted, string(body)}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	return files
}

// TestSessionWALCostFollowsActiveWork compares the work one session pays while the session beside it grows.
//   - with the same history, A's checkpoint writes the same bytes beside 2 and beside 200 live events of B
//   - with the same live events, the first point read of A's historical event after a reopen retains the same navigation work
//   - that reading stands beside 2 and beside 12 history generations of B
//   - addressA is the address the probe fact of partition 1 commits under: the range whose history log states the fact the cut of A superseded
//   - the store-wide commit sequence is one number every frame states, so both volumes are read inside one decade of it
//   - B settles a fixed run of events first, and the live events the two cases differ in never move that number's digits
//   - the readings state the work A pays for B's events, not the length of a counter every session of the store shares
func TestSessionWALCostFollowsActiveWork(t *testing.T) {
	ctx := context.Background()
	const sessionA, sessionB = event.SessionID("session-cost-a"), event.SessionID("session-cost-b")
	const archived event.EventID = "fact-1-session-cost-a-1"
	// settledEvents is the run of B's events both cases commit before the reading, so
	// the store-wide commit sequence every frame states stands at the same digits.
	const settledEvents = 100
	addressA := event.Address{AgentID: "agent-1", SessionID: sessionA}
	type paid struct{ written, frames, frameBytes, statements int64 }
	cost := func(history, live int) paid {
		t.Helper()
		root := t.TempDir()
		writer, err := OpenTier(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
		if err != nil {
			t.Fatal(err)
		}
		commit := func(partition int, seq int64, typ string, session event.SessionID) {
			t.Helper()
			if outcome, err := CommitFact(ctx, writer, sessionProbeFact(t, partition, seq, typ, session)); err != nil || outcome != FactCommitted {
				t.Fatalf("commit the %s fact of partition %d at %d = %v, %v", typ, partition, seq, outcome, err)
			}
		}
		commit(1, 1, "fact", sessionA)
		commit(1, 2, event.TypeCheckpoint, sessionA)
		for at := 0; at < settledEvents; at++ {
			commit(2, int64(500+at), "fact", sessionB)
		}
		for generation := 1; generation <= history; generation++ {
			commit(2, int64(2*generation-1), "fact", sessionB)
			commit(2, int64(2*generation), event.TypeCheckpoint, sessionB)
		}
		for at := 0; at < live; at++ {
			commit(2, int64(1000+2*history+at), "fact", sessionB)
		}
		before := sessionRootFiles(t, root, root+".archive")
		commit(1, 3, event.TypeCheckpoint, sessionA)
		var out paid
		for path, after := range sessionRootFiles(t, root, root+".archive") {
			if prior, held := before[path]; !held || prior != after {
				out.written += after[0].(int64)
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		reader, err := OpenTier(ctx, StorageConfig{Type: StorageJournal, Root: root})
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		if _, held, err := reader.Segments.GetEvent(ctx, archived); err != nil || !held {
			t.Fatalf("read the historical fact of A beside %d history generations: held=%t err=%v", history, held, err)
		}
		view := sessionHistoryView(t, reader, addressA)
		if !view.history.stated {
			t.Fatalf("the cut of A moved no record out of its WAL beside %d history generations of B", history)
		}
		entries, frameBytes, statements := historyResidenceOf(view.history.navigation)
		out.frames, out.frameBytes, out.statements = int64(entries), frameBytes, int64(statements)
		return out
	}
	settled := cost(2, 2)
	moreLive := cost(2, 200)
	moreHistory := cost(12, 2)
	if settled.written == 0 || settled.frameBytes == 0 {
		t.Fatalf("the fixed work of A wrote %d byte(s) and retained %d navigation byte(s), so the comparison states no work", settled.written, settled.frameBytes)
	}
	if moreLive.written > settled.written {
		t.Errorf("A's checkpoint wrote %d byte(s) beside 2 live events of B and %d beside 200 with the same history, want the work of A's own session alone", settled.written, moreLive.written)
	}
	if moreHistory.frames > settled.frames || moreHistory.frameBytes > settled.frameBytes || moreHistory.statements > settled.statements {
		t.Errorf("A's first point read after a reopen retained %d history frame(s), %d navigation byte(s) and %d statement(s) beside 2 history generations of B, and %d, %d, %d beside 12 with the same live events, want the history of A's own session alone",
			settled.frames, settled.frameBytes, settled.statements, moreHistory.frames, moreHistory.frameBytes, moreHistory.statements)
	}
}

// historyProbe names the one address the history fixtures commit under: one agent and
// one session, so the records of a fixture move through one session WAL switch.
var historyProbe = event.Address{AgentID: "history-agent", SessionID: "history-session"}

// sessionHistoryRoot opens one write-rights storage root, so a fixture commits through
// the production entries that switch a session's WAL.
func sessionHistoryRoot(t *testing.T, root string) *Tier {
	t.Helper()
	tier, err := OpenTier(context.Background(), StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("open the storage root: %v", err)
	}
	return tier
}

// sessionHistoryView answers the view of one session's range, which is the view that
// locates a key in that session's history log.
func sessionHistoryView(t *testing.T, tier *Tier, addr event.Address) *journalKV {
	t.Helper()
	root, ok := tier.Store.(*journalKV)
	if !ok {
		t.Fatalf("the tier holds the engine %T, want its journal view", tier.Store)
	}
	view, err := root.rangeView(context.Background(), sessionRangeKey(addr))
	if err != nil {
		t.Fatalf("open the range of %v: %v", addr, err)
	}
	return view
}

// sessionHistoryPath answers the history log one session's range files its moved
// records in.
func sessionHistoryPath(root string, addr event.Address) string {
	return filepath.Join(root, filepath.FromSlash(sessionRangeKey(addr)), sessionHistoryFileName)
}

// sessionHistoryPut commits one plain key under one session through the production
// commit entry.
func sessionHistoryPut(t *testing.T, ctx context.Context, tier *Tier, addr event.Address, key, value string) {
	t.Helper()
	if err := tier.Store.Commit(ctx, Batch{Owner: durable.Session(addr), Puts: []Pair{{Key: key, Value: []byte(value)}}}); err != nil {
		t.Fatalf("commit %q under %v: %v", key, addr, err)
	}
}

// sessionHistoryPutAll commits many plain keys under one session in one batch, so the
// records of a fixture land in one frame of the session's WAL: the keys of a history
// frame are one entry of the navigation and never one entry each.
func sessionHistoryPutAll(t *testing.T, ctx context.Context, tier *Tier, addr event.Address, pair func(at int) (string, []byte), count int) {
	t.Helper()
	puts := make([]Pair, 0, count)
	for at := 0; at < count; at++ {
		key, value := pair(at)
		puts = append(puts, Pair{Key: key, Value: value})
	}
	if err := tier.Store.Commit(ctx, Batch{Owner: durable.Session(addr), Puts: puts}); err != nil {
		t.Fatalf("commit %d key(s) under %v: %v", count, addr, err)
	}
}

// sessionHistoryCut commits one session checkpoint through the production whole-fact
// entry. Its slices require no older fact, so every record of the session before it
// leaves the active WAL for the session's history log and the next cut keeps nothing
// of what it supersedes.
func sessionHistoryCut(t *testing.T, ctx context.Context, tier *Tier, addr event.Address, seq int64) event.EventID {
	t.Helper()
	const partition = 9
	checkpoint, err := event.CheckpointFor(event.CheckpointOffset{partition: seq - 1}, []event.CheckpointSlice{{
		Name: "session", Payload: []byte(`{"ready":true}`),
	}})
	if err != nil {
		t.Fatalf("render the checkpoint at %d: %v", seq, err)
	}
	payload, err := event.CheckpointPayloadOf(checkpoint)
	if err != nil {
		t.Fatalf("dump the checkpoint at %d: %v", seq, err)
	}
	key := event.EventID(event.CheckpointKey(partition, seq-1))
	outcome, err := CommitFact(ctx, tier, FactCommit{
		Record: SegmentRecord{
			PartitionID: partition, WindowTS: 1000 + seq, Seq: seq, EventKey: key, EventTime: 1000 + seq,
			Body: factProbeEventBody(payload),
		}.WithChain(event.TypeCheckpoint, addr.SessionID),
		Ref:  OriginalRef{Key: key, Owner: addr, Format: "text/plain", RetentionPolicy: "keep"},
		Body: payload,
	})
	if err != nil || outcome != FactCommitted {
		t.Fatalf("commit the checkpoint of %v at %d = (%v, %v), want FactCommitted", addr, seq, outcome, err)
	}
	return key
}

// historyFrameBeginOf answers the byte the given bytes state one key's frame at: it
// walks the frames of the file itself and answers the last of them that carries the
// key, so a located position is checked against the bytes instead of the walk that
// reported it.
func historyFrameBeginOf(t *testing.T, body []byte, key string) int64 {
	t.Helper()
	marked := []byte(`"key":"` + key + `"`)
	offset, found := int64(0), int64(-1)
	for offset+journalFrameHeaderBytes <= int64(len(body)) {
		length := int64(binary.BigEndian.Uint32(body[offset : offset+4]))
		end := offset + journalFrameHeaderBytes + length
		if length > journalMaxFrameBytes || end > int64(len(body)) {
			break
		}
		if bytes.Contains(body[offset+journalFrameHeaderBytes:end], marked) {
			found = offset
		}
		offset = end
	}
	if found < 0 {
		t.Fatalf("the bytes state no frame carrying %q", key)
	}
	return found
}

// TestSessionHistoryReadPreservesFacts reads one historical key through the typed history navigation.
//   - the read answers the bytes its commit wrote, at the frame the session's history log carries it in
func TestSessionHistoryReadPreservesFacts(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	tier := sessionHistoryRoot(t, root)
	defer tier.Close()
	sessionHistoryPut(t, ctx, tier, historyProbe, "old-001", "fact")
	sessionHistoryCut(t, ctx, tier, historyProbe, 1)
	view := sessionHistoryView(t, tier, historyProbe)
	active, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(sessionRangeKey(historyProbe)), journalFileName))
	if err != nil {
		t.Fatalf("read the active WAL: %v", err)
	}
	if bytes.Contains(active, []byte("old-001")) {
		t.Fatalf("the active WAL still carries the key the cut superseded")
	}
	location, stated, err := view.history.locate("old-001")
	if err != nil || !stated {
		t.Fatalf("the history location of the moved key = stated=%t err=%v, want the statement its commit wrote", stated, err)
	}
	if !bytes.Equal(location.value, []byte("fact")) {
		t.Fatalf("the located statement carries %q, want the bytes its commit wrote", location.value)
	}
	if want := sessionHistoryPath(root, historyProbe); location.path != want {
		t.Fatalf("the located statement names the file %q, want the history log %q", location.path, want)
	}
	history, err := os.ReadFile(location.path)
	if err != nil {
		t.Fatalf("read the history log: %v", err)
	}
	if want := historyFrameBeginOf(t, history, "old-001"); location.begin != want {
		t.Fatalf("the located frame begins at the byte %d, want the %d its record stands at in the history log", location.begin, want)
	}
	if location.end <= location.begin || location.end > int64(len(history)) {
		t.Fatalf("the located frame spans the bytes %d to %d of a %d-byte history log", location.begin, location.end, len(history))
	}
}

// TestSessionHistoryMissingAndCorruptAreDistinct distinguishes a key no statement carries, an absent history file and bytes that contradict their frame.
//   - A session that cut nothing states no history log, so a key it never wrote is ErrOriginalMissing
//   - A session that states a history log answers ErrArchiveMissing when the file is gone and ErrArchiveCorrupt when the bytes state no whole frame
//   - No state is answered as another, and none is answered as a key no statement carries
func TestSessionHistoryMissingAndCorruptAreDistinct(t *testing.T) {
	ctx := context.Background()
	movedHistory := func(t *testing.T) (*Tier, string, *journalKV) {
		t.Helper()
		root := t.TempDir()
		tier := sessionHistoryRoot(t, root)
		t.Cleanup(func() { _ = tier.Close() })
		sessionHistoryPut(t, ctx, tier, historyProbe, "old-001", "fact")
		sessionHistoryCut(t, ctx, tier, historyProbe, 1)
		view := sessionHistoryView(t, tier, historyProbe)
		if value, held := readOne(t, view, "old-001"); !held || !bytes.Equal(value, []byte("fact")) {
			t.Fatalf("the moved key = (%q, %t), want the bytes its commit wrote", value, held)
		}
		return tier, root, view
	}
	func(t *testing.T) {
		tier := sessionHistoryRoot(t, t.TempDir())
		t.Cleanup(func() { _ = tier.Close() })
		sessionHistoryPut(t, ctx, tier, historyProbe, "kept-001", "fact")
		view := sessionHistoryView(t, tier, historyProbe)
		if view.history.stated {
			t.Fatalf("a session that moved no record out states a history log")
		}
		if _, _, err := view.history.read("never-written"); !errors.Is(err, ErrOriginalMissing) {
			t.Fatalf("the never-written key answered %v, want ErrOriginalMissing", err)
		}
	}(t)
	func(t *testing.T) {
		_, _, view := movedHistory(t)
		if !view.history.stated {
			t.Fatalf("the session states no history log beside the file its cut wrote")
		}
		if err := os.Remove(view.history.path); err != nil {
			t.Fatalf("remove the history log: %v", err)
		}
		_, _, err := view.history.read("old-001")
		if !errors.Is(err, ErrArchiveMissing) {
			t.Fatalf("the stated but absent history log answered %v, want ErrArchiveMissing", err)
		}
		if errors.Is(err, ErrOriginalMissing) || errors.Is(err, ErrArchiveCorrupt) {
			t.Fatalf("the stated but absent history log answered %v, want the absent file named alone", err)
		}
	}(t)
	func(t *testing.T) {
		_, _, view := movedHistory(t)
		if err := os.WriteFile(view.history.path, []byte("unstated"), 0o600); err != nil {
			t.Fatalf("overwrite the history log: %v", err)
		}
		_, _, err := view.history.read("old-001")
		if !errors.Is(err, ErrArchiveCorrupt) {
			t.Fatalf("the overwritten history log answered %v, want ErrArchiveCorrupt", err)
		}
		if errors.Is(err, ErrOriginalMissing) || errors.Is(err, ErrArchiveMissing) {
			t.Fatalf("the overwritten history log answered %v, want the corruption named alone", err)
		}
	}(t)
}

// TestSessionNavigationResidentIsBounded rejects retaining one navigation entry per historical key, or one per generation read, after one point read.
//   - one point read of a moved key holds the frames of the one generation it read, never one entry per key the history states
//   - the key statements it files are the one key it asked for, never a table of every key the history holds
//   - the original of a fact the first cut superseded reads back through that navigation
//   - the reference, its index entry and the event body left the active WAL together
func TestSessionNavigationResidentIsBounded(t *testing.T) {
	const generations, keysPerGeneration = 6, 8
	ctx := context.Background()
	root := t.TempDir()
	tier := sessionHistoryRoot(t, root)
	t.Cleanup(func() { _ = tier.Close() })
	key := func(generation, slot int) string { return fmt.Sprintf("resident-%d-%02d", generation, slot) }
	value := func(generation, slot int) []byte { return []byte(fmt.Sprintf("value-%d-%02d", generation, slot)) }
	const body = "the original the first cut supersedes\nsecond line of the same text"
	original := FactCommit{
		Record: SegmentRecord{
			PartitionID: 1, WindowTS: factProbeWindow, Seq: 1, EventKey: "resident-original",
			EventTime: factProbeWindow, Body: factProbeEventBody([]byte(body)),
		}.WithChain("answer", historyProbe.SessionID),
		Ref:  OriginalRef{Key: "resident-original", Owner: historyProbe, Format: "text/plain", RetentionPolicy: "keep"},
		Body: []byte(body),
	}
	if outcome, err := CommitFact(ctx, tier, original); err != nil || outcome != FactCommitted {
		t.Fatalf("commit the original of the fixture = (%v, %v), want a committed fact", outcome, err)
	}
	for generation := 1; generation <= generations; generation++ {
		sessionHistoryPutAll(t, ctx, tier, historyProbe, func(at int) (string, []byte) {
			return key(generation, at), value(generation, at)
		}, keysPerGeneration)
		sessionHistoryCut(t, ctx, tier, historyProbe, int64(generation))
	}
	view := sessionHistoryView(t, tier, historyProbe)
	if !view.history.stated {
		t.Fatalf("the cut of the fixture moved no record out of its WAL")
	}
	if got, held := readOne(t, view, key(generations, 0)); !held || !bytes.Equal(got, value(generations, 0)) {
		t.Fatalf("the moved key = (%q, %t), want the bytes its commit wrote", got, held)
	}
	entries, frameBytes, statements := historyResidenceOf(view.history.navigation)
	frames := historyFramesOfTest(t, view.history.path)
	if keys := generations * keysPerGeneration; frames*2 > keys {
		t.Fatalf("the fixture states %d frame(s) beside %d key(s), want a history of whole frames holding many keys each: one entry per key would be the same number", frames, keys)
	}
	if entries != frames {
		t.Fatalf("one point read holds %d history frame(s), want the %d the generation it read states: a navigation that keeps an entry per key or per generation behind it is not bounded", entries, frames)
	}
	if size := fileSizeForTest(t, view.history.path); frameBytes > size {
		t.Fatalf("one point read holds %d history byte(s) beside the %d-byte log it read", frameBytes, size)
	}
	if statements > 1 {
		t.Fatalf("one point read files %d key statement(s), want the one key it asked for beside the %d the history states", statements, generations*keysPerGeneration)
	}
	active, err := os.ReadFile(view.log.path)
	if err != nil {
		t.Fatalf("read the active WAL of the fixture: %v", err)
	}
	if bytes.Contains(active, []byte(original.Ref.Key)) {
		t.Fatalf("the active WAL still carries the superseded original %q, so the read below states no historical one", original.Ref.Key)
	}
	if err := tier.Close(); err != nil {
		t.Fatalf("close the tier of the fixture: %v", err)
	}
	reopened, err := OpenTier(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("reopen the root of the fixture: %v", err)
	}
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Fatalf("close the reopened tier: %v", err)
		}
	}()
	scoped, held := reopened.Originals.(ScopedOriginalStore)
	if !held {
		t.Fatalf("the reopened root holds the originals %T, want the scoped read face", reopened.Originals)
	}
	if got := scoped.GetScoped(ctx, original.Ref.Key, original.Ref.ReadScope()); got.Outcome != RecallFound || !bytes.Equal(got.Body, []byte(body)) {
		t.Fatalf("the scoped read of the superseded original = %+v, want the committed text %q read through the history navigation", got, body)
	}
}
