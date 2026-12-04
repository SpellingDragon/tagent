// Package retention holds the symptom anchors of checkpoint-driven retention.
// An anchor boots the real host over a document a default deployment carries — a
// journal memory tier and no archive key — drives it through Invoke, and reads
// the result the way an operator does: the directories beside the data path, and
// the facts a tier reopened over the root answers by identity.
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
package retention

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/assembly"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
)

const (
	// anchorAgent, anchorModel and anchorSession name the entry agent, its model
	// and the session the anchors drive.
	anchorAgent   = event.AgentID("user")
	anchorModel   = "model-chat"
	anchorSession = event.SessionID("session-symptom-anchor")

	// journalDirName, journalFileName, segmentDirName, segmentNamePrefix,
	// segmentNameSuffix and archiveDirSuffix spell the on-disk names of one
	// journal root as the storage contract states them: the open log under
	// <path>/kv/journal.log, a sealed interval under <path>/kv/segments/seg-<id>.log,
	// and the archive of the root under the sibling directory <path>.archive
	// holding the same segments directory.
	journalDirName    = "kv"
	journalFileName   = "journal.log"
	segmentDirName    = "segments"
	segmentNamePrefix = "seg-"
	segmentNameSuffix = ".log"
	archiveDirSuffix  = ".archive"

	// anchorProductKeyMeta is the metadata key a compress product fact states its
	// product key under, as the durable chain spells it, and a history summary
	// states a product key that opens with anchorHistoryKeyPrefix.
	anchorProductKeyMeta   = "compress_key"
	anchorHistoryKeyPrefix = "-hist-"

	// anchorContextWindow is the window anchorFoldWindowBlock declares for the entry
	// agent, and the one the anchors state for the plan their reads open: small enough
	// that a few turns carry the projection over the fold threshold.
	anchorContextWindow = 64

	// anchorFolds is the number of folds the retention anchor drives the session
	// through before it reads the root.
	anchorFolds = 2
	// anchorMaxTurns bounds the turns the anchor drives while it waits for its
	// folds.
	anchorMaxTurns = 12
	// anchorFoldWait bounds the wait for a fold that lands after a turn returned.
	anchorFoldWait = 10 * time.Second

	// anchorQuietWindowBlock declares a window the session never folds under
	// inside the quiet anchor's run.
	anchorQuietWindowBlock = "    context_window: 1000000\n"
	// anchorQuietTurns and anchorQuietTurnEvery pace the quiet anchor's turns:
	// one turn every three seconds for thirty-six seconds.
	anchorQuietTurns     = 13
	anchorQuietTurnEvery = 3 * time.Second
	// anchorQuietCheckpointWait bounds the wait for a checkpoint written beside
	// the last turn.
	anchorQuietCheckpointWait = 5 * time.Second
)

// anchorFoldWindowBlock declares the entry agent's window lines: the window
// anchorContextWindow names for the plan the anchors read the root through, beside
// the share of it the projection may fill before the age fold runs.
var anchorFoldWindowBlock = fmt.Sprintf("    context_window: %d\n    compress_threshold: 0.2\n", anchorContextWindow)

// bandReadAnchor matches one rendered provenance anchor, the form every read a
// fold product carries opens with: [MM-DD HH:MM|gen:<generation>].
var bandReadAnchor = regexp.MustCompile(`\[\d\d-\d\d \d\d:\d\d\|gen:[^\]]*\]`)

// TestSymptomAnchorDefaultDeploymentKeepsOneSealedInterval anchors the hot log of a default deployment after two folds:
// - the document declares a journal memory tier under the temp root and names no archive key
// - real turns fold the session twice, and every fold files the session checkpoint of its own accord
// - the session checkpoints name the anchored session, and one covers every fold product position
// - folds served by one filer wake may share that cut
// - no fold files a run-scoped checkpoint: the run-scoped cut is the one a close takes
// - the anchor waits for a persisted session cut that covers the products before close stops the filer
// - the sibling archive directory <path>.archive exists and holds at least one archived segment
// - the hot data directory holds exactly one sealed segment beside the open log
// - a tier reopened over the root through the memory plan the document states reads the earliest fact of the session back by identity
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestSymptomAnchorDefaultDeploymentKeepsOneSealedInterval(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	provider := newAnchorProvider(t)
	root := t.TempDir()
	dataPath := filepath.Join(root, "data")
	archivePath := dataPath + archiveDirSuffix
	if derived := anchorTierConfig(t, dataPath).ArchiveRoot; filepath.Clean(derived) != filepath.Clean(archivePath) {
		t.Fatalf("the memory plan of the anchor document derives the archive root %s beside the root %s, want the default %s the anchor reads", derived, dataPath, archivePath)
	}
	host := bootAnchor(t, anchorDocument(dataPath, provider.endpoint(), anchorFoldWindowBlock))
	addr := event.Address{AgentID: anchorAgent, SessionID: anchorSession}
	run := host.Run()

	var earliest event.Event
	folds := 0
	for turn := 0; turn < anchorMaxTurns && folds < anchorFolds; turn++ {
		input := anchorTurnInput(turn)
		invokeAnchorTurn(t, ctx, host, addr, input)
		if turn == 0 {
			earliest = anchorEarliestInput(t, ctx, run, addr, input)
		}
		folds = anchorFoldCount(t, ctx, run, addr)
	}
	for deadline := time.Now().Add(anchorFoldWait); folds < anchorFolds && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
		folds = anchorFoldCount(t, ctx, run, addr)
	}
	if folds < anchorFolds {
		t.Fatalf("the session folded %d time(s), want %d: the hot log was never read beside two fold moments", folds, anchorFolds)
	}
	filed := anchorAwaitFoldCoverage(t, ctx, dataPath, addr)
	if runScoped := anchorRunScopedCuts(filed.cuts); len(runScoped) > 0 {
		t.Fatalf("automatic session checkpoint wiring: the %d fold(s) filed %d run-scoped checkpoint fact(s) %v beside the %d session cut(s), want every fold to file the session cut of its own chain and the run-scoped cut to wait for the close", folds, len(runScoped), anchorCutKeys(runScoped), len(anchorOwnedCuts(filed.cuts, addr)))
	}
	closeAnchor(t, ctx, host)

	hotDir := filepath.Join(dataPath, journalDirName)
	hotSegmentsDir := filepath.Join(hotDir, segmentDirName)
	archiveHeld, err := isDirectory(archivePath)
	if err != nil {
		t.Fatalf("stat the archive directory %s: %v", archivePath, err)
	}
	archived, err := sealedSegments(filepath.Join(archivePath, segmentDirName))
	if err != nil {
		t.Fatalf("read the archived segments of %s: %v", archivePath, err)
	}
	hot, err := sealedSegments(hotSegmentsDir)
	if err != nil {
		t.Fatalf("read the hot segments of %s: %v", hotSegmentsDir, err)
	}
	_, openErr := os.Stat(filepath.Join(hotDir, journalFileName))

	reopened, err := ledger.OpenTier(ctx, anchorTierConfig(t, dataPath))
	if err != nil {
		t.Fatalf("reopen the tier over %s through the memory plan the document states: %v", dataPath, err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	committed := anchorStoreOf(t, ctx, reopened)
	if len(committed.products) < folds {
		t.Fatalf("the store holds %d fold product(s) %v for the %d fold(s) the chain states, want one product for every fold", len(committed.products), anchorPositions(committed.products), folds)
	}
	if !anchorCovered(committed.cuts, addr, committed.products) {
		t.Fatalf("automatic session checkpoint %s", anchorCoverageFault(committed, addr))
	}

	sessionCuts := len(anchorOwnedCuts(committed.cuts, addr))
	if !archiveHeld {
		t.Errorf("the archive directory %s does not exist after %d fold(s) and %d session cut(s): a deployment that names no archive key keeps every interval in the hot log", archivePath, folds, sessionCuts)
	} else if len(archived) == 0 {
		t.Errorf("the archive directory %s holds no archived segment, want at least one earlier interval beside %d session cut(s)", archivePath, sessionCuts)
	}
	if len(hot) != 1 {
		t.Errorf("the hot data directory %s holds %d sealed segment(s) %v, want exactly one beside the open log", hotSegmentsDir, len(hot), hot)
	}
	if openErr != nil {
		t.Errorf("the open log %s is missing: %v", filepath.Join(hotDir, journalFileName), openErr)
	}
	assertAnchorFactReadable(t, ctx, reopened, addr, earliest)
}

// TestSymptomAnchorNoFoldNoCheckpoint anchors a session that keeps committing without folding or closing:
// - the document declares a journal memory tier and a window the session never folds under
// - the session takes one real turn every three seconds for thirty-six seconds, and neither folds nor closes
// - the chain carries no checkpoint fact beyond the ones it held when the turns began
//
// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
func TestSymptomAnchorNoFoldNoCheckpoint(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	provider := newAnchorProvider(t)
	dataPath := filepath.Join(t.TempDir(), "data")
	host := bootAnchor(t, anchorDocument(dataPath, provider.endpoint(), anchorQuietWindowBlock))
	addr := event.Address{AgentID: anchorAgent, SessionID: anchorSession}
	run := host.Run()

	before := anchorCheckpointsOnDisk(t, ctx, dataPath)
	started := time.Now()
	for turn := 0; turn < anchorQuietTurns; turn++ {
		if err := waitUntil(ctx, started.Add(time.Duration(turn)*anchorQuietTurnEvery)); err != nil {
			t.Fatalf("pace the quiet turns: %v", err)
		}
		invokeAnchorTurn(t, ctx, host, addr, anchorTurnInput(turn))
	}
	after := anchorCheckpointsOnDisk(t, ctx, dataPath)
	for deadline := time.Now().Add(anchorQuietCheckpointWait); after == before && time.Now().Before(deadline); {
		time.Sleep(50 * time.Millisecond)
		after = anchorCheckpointsOnDisk(t, ctx, dataPath)
	}
	folds := anchorFoldCount(t, ctx, run, addr)
	if folds != 0 {
		t.Fatalf("the session folded %d time(s) under the window %q, want a session that never folds", folds, anchorQuietWindowBlock)
	}
	if after > before {
		t.Fatalf("the session folded %d time(s) and never closed, yet the chain carries %d new checkpoint fact(s) after %s of turns: %d checkpoint fact(s) when the turns began, %d after",
			folds, after-before, time.Since(started).Round(time.Second), before, after)
	}
}

// waitUntil parks the anchor until the given moment, inside the test's context.
func waitUntil(ctx context.Context, until time.Time) error {
	delay := time.Until(until)
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// anchorCheckpointsOnDisk reports the checkpoint facts the root carries, read
// through a view opened beside the running host over the tier the anchor document
// declares: the count an operator reads off the data path while the process still
// holds it. The view is closed before the answer returns, so the next read opens the
// root as it stands then.
func anchorCheckpointsOnDisk(t *testing.T, ctx context.Context, dataPath string) int {
	t.Helper()
	tier, err := ledger.OpenTier(ctx, anchorTierConfig(t, dataPath))
	if err != nil {
		t.Fatalf("open the tier over %s beside the running host: %v", dataPath, err)
	}
	defer func() { _ = tier.Close() }()
	return anchorCheckpointCount(t, ctx, tier)
}

// anchorStore is one read of the durable store as the anchor reads it: the fold
// products the folds filed, at the position each committed at, beside every
// checkpoint cut the store holds.
type anchorStore struct {
	// products lists the position of every compress product stating a history
	// summary, in commit order.
	products []anchorPosition
	// cuts lists every checkpoint fact the store holds, in commit order.
	cuts []anchorCut
}

// anchorPosition is one fact's place in the durable store: the partition it was
// filed in beside the sequence slot that partition stood at. It is the axis a
// checkpoint's watermark states, so a cut covers the facts its offset stands at or
// past.
type anchorPosition struct {
	// partition is the partition the fact landed in.
	partition int
	// seq is the sequence slot the partition advanced to for the fact.
	seq int64
}

// anchorCut is one checkpoint fact the durable store holds, read the way a boot
// reads one: the index entry beside the body. The fact states the owner the cut was
// filed under beside its metadata, and the offset is the watermark the payload
// states — the coverage the cut answers.
type anchorCut struct {
	event.Event
	// offset is the partition-sequence watermark the checkpoint states.
	offset event.CheckpointOffset
}

// anchorTierConfig states the storage tier a document declaring the journal tier
// under dataPath maps to: the one memory plan such a declaration resolves to, whose
// archive root is the default the ledger derives beside the root. The anchors read the
// root through the plan instead of filling the archive key in by hand, so a read
// answers through the directory a default deployment opens and never one the test
// names. The window the declaration states is the one anchorContextWindow names, which
// a tier-declaring agent must carry and which decides no part of the tier.
func anchorTierConfig(t *testing.T, dataPath string) ledger.StorageConfig {
	t.Helper()
	declaration := &config.Declaration{Agents: []config.AgentSpec{{
		ID:            string(anchorAgent),
		ContextWindow: anchorContextWindow,
		Memory:        config.MemorySpec{Type: string(ledger.StorageJournal), Path: dataPath},
	}}}
	plan, err := assembly.MemoryPlanOf(declaration, "", "")
	if err != nil {
		t.Fatalf("resolve the memory plan of a document declaring the journal tier under %s: %v", dataPath, err)
	}
	storage := plan.Storage()
	if storage == nil {
		t.Fatalf("the memory plan of a document declaring the journal tier under %s states no storage tier", dataPath)
	}
	return *storage
}

// anchorReadStore reports the fold products and the checkpoint cuts the durable
// store under dataPath holds, read through the tier the anchor document declares. The
// view opens beside the running host and closes before the answer returns, so the
// read answers the root as it stands then instead of a copy the anchor keeps.
func anchorReadStore(t *testing.T, ctx context.Context, dataPath string) anchorStore {
	t.Helper()
	tier, err := ledger.OpenTier(ctx, anchorTierConfig(t, dataPath))
	if err != nil {
		t.Fatalf("open the tier over %s beside the running host: %v", dataPath, err)
	}
	defer func() { _ = tier.Close() }()
	return anchorStoreOf(t, ctx, tier)
}

// anchorStoreOf reports the fold products and the checkpoint cuts one opened tier
// holds, read in one walk of the index: the position each fact committed at beside
// the body it states. A cut is read the way a boot reads one — the index entry beside
// the body — and never from the session chain: a checkpoint names the chain it states
// without entering it, so the chain a read face streams leaves every cut out. The
// walk reads the archive the tier names, so a cut or a product the maintenance moved
// out of the hot log still answers.
func anchorStoreOf(t *testing.T, ctx context.Context, tier *ledger.Tier) anchorStore {
	t.Helper()
	var read anchorStore
	if err := tier.Segments.EachIndexNewestFirst(ctx, func(key event.EventID, partition int, seq int64, typ string, _ event.SessionID) error {
		switch typ {
		case event.TypeCheckpoint:
			body, err := anchorReadBody(ctx, tier, key, partition)
			if err != nil {
				return fmt.Errorf("read the checkpoint %s: %w", key, err)
			}
			fact := body.Event()
			stated, ok := event.CheckpointOf(fact)
			if !ok {
				return fmt.Errorf("read the checkpoint %s of partition %d: the payload states no checkpoint this build reads back", key, partition)
			}
			read.cuts = append(read.cuts, anchorCut{Event: fact, offset: stated.Offset})
		case event.CompressProductType:
			body, err := anchorReadBody(ctx, tier, key, partition)
			if err != nil {
				return fmt.Errorf("read the compress product %s: %w", key, err)
			}
			if !strings.HasPrefix(body.Meta[anchorProductKeyMeta], anchorHistoryKeyPrefix) {
				return nil
			}
			read.products = append(read.products, anchorPosition{partition: partition, seq: seq})
		}
		return nil
	}); err != nil {
		t.Fatalf("walk the index of the opened tier: %v", err)
	}
	return read
}

// anchorReadBody reads one committed event body back by the identity and partition
// the index states.
func anchorReadBody(ctx context.Context, tier *ledger.Tier, key event.EventID, partition int) (memory.EventBody, error) {
	stored, held, err := tier.Segments.GetEventInPartition(ctx, key, partition)
	if err != nil {
		return memory.EventBody{}, fmt.Errorf("partition %d: %w", partition, err)
	}
	if !held {
		return memory.EventBody{}, fmt.Errorf("partition %d: %w", partition, ledger.ErrSegmentBodyMissing)
	}
	body, err := memory.DecodeEventBody(stored.Body)
	if err != nil {
		return memory.EventBody{}, err
	}
	return body, nil
}

// anchorAwaitFoldCoverage waits, bounded, for one cut of the anchored chain to cover
// every fold product the store holds, and answers the read that held. The filer cuts
// on its own goroutine after the product landed, so the read is made again rather
// than once; the wait is what keeps the close that follows from reading its stop
// before the wake of a cut the folds filed.
func anchorAwaitFoldCoverage(t *testing.T, ctx context.Context, dataPath string, addr event.Address) anchorStore {
	t.Helper()
	deadline := time.Now().Add(anchorFoldWait)
	for {
		read := anchorReadStore(t, ctx, dataPath)
		if anchorCovered(read.cuts, addr, read.products) {
			return read
		}
		if time.Now().After(deadline) {
			t.Fatalf("automatic session checkpoint %s after %s of waiting", anchorCoverageFault(read, addr), anchorFoldWait)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// anchorCovered reports whether one cut of the anchored chain covers every position.
// The folds are counted by what a cut covers and never by how many cuts they filed:
// one filer wake serves every chain it owes a cut of, so the folds a wake served share
// the one cut, and a count of cuts would fault that shared cut as a reuse while the
// coverage names what the contract states. A read holding no product covers nothing:
// the empty set is what a store that folded nothing holds, and reading it as covered
// would pass the anchor on a chain that never folded.
func anchorCovered(cuts []anchorCut, addr event.Address, products []anchorPosition) bool {
	if len(products) == 0 {
		return false
	}
	for _, cut := range cuts {
		if cut.Owner != addr {
			continue
		}
		covered := true
		for _, product := range products {
			if cut.offset[product.partition] < product.seq {
				covered = false
				break
			}
		}
		if covered {
			return true
		}
	}
	return false
}

// anchorCoverageFault names why no cut of the anchored chain covers the fold products
// a read holds, so a fault states the defect the store shows instead of a verdict
// alone: the store filed no product at all, the store filed no cut of the chain, or
// every cut of the chain states a watermark behind a product.
func anchorCoverageFault(read anchorStore, addr event.Address) string {
	owned := anchorOwnedCuts(read.cuts, addr)
	switch {
	case len(read.products) == 0:
		return fmt.Sprintf("product missing: the store holds no compress product stating a history summary of session %s, want the product every fold files", addr.SessionID)
	case len(owned) == 0:
		return fmt.Sprintf("owner mismatch: the store holds %d checkpoint fact(s) %v and none states %s/%s (owners %v), want the session cut of the fold", len(read.cuts), anchorCutKeys(read.cuts), addr.AgentID, addr.SessionID, anchorCutOwners(read.cuts))
	default:
		return fmt.Sprintf("coverage short: the %d cut(s) of session %s state %v and none covers the fold product(s) %v, want a cut taken after the last fold", len(owned), addr.SessionID, anchorCutOffsets(owned), anchorPositions(read.products))
	}
}

// anchorOwnedCuts reports the cuts filed for the anchored chain.
func anchorOwnedCuts(cuts []anchorCut, addr event.Address) []anchorCut {
	owned := make([]anchorCut, 0, len(cuts))
	for _, cut := range cuts {
		if cut.Owner == addr {
			owned = append(owned, cut)
		}
	}
	return owned
}

// anchorRunScopedCuts reports the cuts that state the run alone: the checkpoint a
// fold must not file, because a fold states the chain it dropped material from and
// the run-scoped cut is the one a close takes.
func anchorRunScopedCuts(cuts []anchorCut) []anchorCut {
	scoped := make([]anchorCut, 0, len(cuts))
	for _, cut := range cuts {
		if cut.Owner.SessionID == "" {
			scoped = append(scoped, cut)
		}
	}
	return scoped
}

// anchorCutKeys reports the identities of the cuts a read answered, so a fault
// names the facts it judged.
func anchorCutKeys(cuts []anchorCut) []event.EventID {
	keys := make([]event.EventID, 0, len(cuts))
	for _, cut := range cuts {
		keys = append(keys, cut.Key)
	}
	return keys
}

// anchorCutOwners renders the owners of the cuts a read answered, so a fault names
// who the store filed the cuts it holds for.
func anchorCutOwners(cuts []anchorCut) []event.Address {
	owners := make([]event.Address, 0, len(cuts))
	for _, cut := range cuts {
		owners = append(owners, cut.Owner)
	}
	return owners
}

// anchorCutOffsets renders the watermarks the cuts of a read state, so a fault names
// where a cut stands against the products it was judged by.
func anchorCutOffsets(cuts []anchorCut) []string {
	offsets := make([]string, 0, len(cuts))
	for _, cut := range cuts {
		offsets = append(offsets, cut.offset.String())
	}
	return offsets
}

// anchorPositions renders the positions a read judged, so a fault names the products
// it found.
func anchorPositions(products []anchorPosition) []string {
	positions := make([]string, 0, len(products))
	for _, product := range products {
		positions = append(positions, fmt.Sprintf("%d:%d", product.partition, product.seq))
	}
	return positions
}

// anchorProvider is the OpenAI-compatible endpoint the anchors boot against: a
// decision is answered with one terminal completion, and the band summary the
// fold asks for is answered with the anchored reads it was handed, so a summary
// stands for the material the mechanical form stood for. Nothing below the
// endpoint is scripted: the host, the loop, the fold, the checkpoints and the
// storage tier are the ones a deployment runs.
type anchorProvider struct {
	server *httptest.Server
}

// newAnchorProvider starts the endpoint and closes it with the test.
func newAnchorProvider(t *testing.T) *anchorProvider {
	t.Helper()
	provider := &anchorProvider{}
	provider.server = httptest.NewServer(http.HandlerFunc(provider.serve))
	t.Cleanup(provider.server.Close)
	return provider
}

// endpoint reports the base URL the document's provider entry names.
func (p *anchorProvider) endpoint() string { return p.server.URL + "/v1" }

// serve answers one chat completion. The fold's band summary is told apart from
// a decision by its one user message carrying anchored reads behind the
// instruction paragraph and no tool surface.
func (p *anchorProvider) serve(w http.ResponseWriter, r *http.Request) {
	if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	var body struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
		Tools []json.RawMessage `json:"tools"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body)
	answer := "ok"
	if len(body.Tools) == 0 && len(body.Messages) == 1 && body.Messages[0].Role == "user" {
		if _, material, asked := strings.Cut(body.Messages[0].Content, "\n\n"); asked && bandReadAnchor.MatchString(material) {
			answer = strings.TrimSpace(material)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, anchorAnswer(answer))
}

// anchorAnswer renders the terminal completion body whose assistant text is the
// given content.
func anchorAnswer(content string) string {
	encoded, err := json.Marshal(content)
	if err != nil {
		panic("retention: encode the scripted answer: " + err.Error())
	}
	return `{"id":"retention","object":"chat.completion","created":1699200000,"choices":[{"index":0,"message":{"role":"assistant","content":` +
		string(encoded) + `},"finish_reason":"stop"}]}`
}

// anchorSender is the outbound message face of the anchors: it accepts every
// body and keeps nothing, because an anchor reads the storage root and never
// what the user received.
type anchorSender struct{}

// Send accepts one delivered body.
func (anchorSender) Send(context.Context, event.Address, string) error { return nil }

// anchorDocument renders the host document the anchors boot: the entry agent at
// the scripted provider, the window lines the anchor declares, and a journal
// memory tier under dataPath. The document names no archive key.
func anchorDocument(dataPath, endpoint, windowBlock string) string {
	return "entry: " + string(anchorAgent) + "\n" +
		"provider: local\n" +
		"model: " + anchorModel + "\n" +
		"providers:\n" +
		"  local: { provider: openai, api_endpoint: \"" + endpoint + "\", api_key_env: TAGENT_TEST_API_KEY }\n" +
		"agents:\n" +
		"  " + string(anchorAgent) + ":\n" +
		windowBlock +
		"    memory:\n" +
		"      type: journal\n" +
		"      path: \"" + dataPath + "\"\n"
}

// bootAnchor writes the document over a temp root, boots the real host over it
// and registers a close for the test's end; an anchor that closes the host
// itself reads the close as a wait point, and the repeated close answers the
// first result and runs no second quiesce.
func bootAnchor(t *testing.T, document string) *assembly.Host {
	t.Helper()
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_HTTP_PORT", "0")
	t.Setenv("TAGENT_RL_AUTH_TOKEN", "")
	configPath := filepath.Join(t.TempDir(), "tagent.yaml")
	if err := os.WriteFile(configPath, []byte(document), 0o644); err != nil {
		t.Fatalf("write the host document: %v", err)
	}
	host, err := assembly.Boot(configPath, assembly.WithSender(anchorSender{}))
	if err != nil {
		t.Fatalf("boot the host: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = host.Close(ctx)
	})
	return host
}

// closeAnchor stops the host and requires the close to succeed: the closing
// checkpoint is the last fact the process files, and a close that fails to file
// it fails the anchor beside its cause.
func closeAnchor(t *testing.T, ctx context.Context, host *assembly.Host) {
	t.Helper()
	if err := host.Close(ctx); err != nil {
		t.Fatalf("close the host: %v", err)
	}
}

// anchorTurnInput is the user text one committed turn carries, distinct per
// turn so the earliest fact is told from the later ones.
func anchorTurnInput(turn int) string {
	return fmt.Sprintf("symptom anchor turn %02d: the user asks and the assistant answers", turn)
}

// invokeAnchorTurn drives one user turn through the host and requires the
// completed terminal.
func invokeAnchorTurn(t *testing.T, ctx context.Context, host *assembly.Host, addr event.Address, input string) {
	t.Helper()
	turn, err := host.Invoke(ctx, assembly.InvokeRequest{
		Address:       addr,
		Input:         []model.Message{{Role: model.RoleUser, Content: input}},
		TriggerSource: "user",
	})
	if err != nil {
		t.Fatalf("invoke the user turn %q: %v", input, err)
	}
	if turn.Terminal != model.KindCompleted {
		t.Fatalf("the user turn %q ended at terminal %v (failure %q), want the completed turn", input, turn.Terminal, turn.Failure)
	}
}

// anchorChainFacts reports the durable chain of one session in commit order,
// read from the chain itself rather than from the resident window a fold
// narrows.
func anchorChainFacts(t *testing.T, ctx context.Context, run *assembly.Run, addr event.Address) []event.Event {
	t.Helper()
	facts, err := run.DurableFactReader().SessionFacts(ctx, addr)
	if err != nil {
		t.Fatalf("read the durable chain of session %s: %v", addr.SessionID, err)
	}
	return facts
}

// anchorFoldCount reports how many times the session folded: the history
// summaries its durable chain carries. One fold files at most one summary, and
// the chain is append-only, so the count states every fold the run performed
// beside the ones a later fold replaced in the projection. A fold runs beside
// the commit that grew the projection and may land after Invoke returned, so
// the count is read again under a bounded wait before the root is judged.
func anchorFoldCount(t *testing.T, ctx context.Context, run *assembly.Run, addr event.Address) int {
	t.Helper()
	folds := 0
	for _, fact := range anchorChainFacts(t, ctx, run, addr) {
		if fact.Type == event.CompressProductType && strings.HasPrefix(fact.Meta[anchorProductKeyMeta], anchorHistoryKeyPrefix) {
			folds++
		}
	}
	return folds
}

// anchorEarliestInput reports the fact the first turn committed as the earliest
// material of the session: the user input the chain carries under its identity.
func anchorEarliestInput(t *testing.T, ctx context.Context, run *assembly.Run, addr event.Address, input string) event.Event {
	t.Helper()
	for _, fact := range anchorChainFacts(t, ctx, run, addr) {
		if fact.Type == event.TypeExternalInput && fact.Message.Content == input {
			return fact
		}
	}
	t.Fatalf("the chain of session %s carries no %s fact with the text %q", addr.SessionID, event.TypeExternalInput, input)
	return event.Event{}
}

// anchorCheckpointCount reports the checkpoint facts the chain of one opened
// tier carries, read from the index alone.
func anchorCheckpointCount(t *testing.T, ctx context.Context, tier *ledger.Tier) int {
	t.Helper()
	count := 0
	if err := tier.Segments.EachIndexNewestFirst(ctx, func(_ event.EventID, _ int, _ int64, typ string, _ event.SessionID) error {
		if typ == event.TypeCheckpoint {
			count++
		}
		return nil
	}); err != nil {
		t.Fatalf("walk the index of the reopened tier: %v", err)
	}
	return count
}

// assertAnchorFactReadable requires one fact of the session to read back by
// identity from the reopened tier with the text it committed.
func assertAnchorFactReadable(t *testing.T, ctx context.Context, tier *ledger.Tier, addr event.Address, fact event.Event) {
	t.Helper()
	partition := memory.PartitionIDFromName(string(addr.AgentID))
	stored, held, err := tier.Segments.GetEventInPartition(ctx, fact.Key, partition)
	if err != nil || !held {
		t.Errorf("the earliest fact %s of session %s does not read back by identity after the restart (held=%t): %v", fact.Key, addr.SessionID, held, err)
		return
	}
	body, err := memory.DecodeEventBody(stored.Body)
	if err != nil {
		t.Errorf("the earliest fact %s reads back as bytes no event body decodes from: %v", fact.Key, err)
		return
	}
	if content := body.Event().Message.Content; content != fact.Message.Content {
		t.Errorf("the earliest fact %s reads back as %q, want the text it committed %q", fact.Key, content, fact.Message.Content)
	}
}

// sealedSegments reports the sealed segment files one segment directory holds,
// in name order. A directory the root does not hold answers no segment and no
// error.
func sealedSegments(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if strings.HasPrefix(entry.Name(), segmentNamePrefix) && strings.HasSuffix(entry.Name(), segmentNameSuffix) {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

// isDirectory reports whether path is a directory, and the fault of a path the
// stat cannot read.
func isDirectory(path string) (bool, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return info.IsDir(), nil
}
