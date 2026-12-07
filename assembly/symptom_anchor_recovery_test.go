// 契约: docs/wiki/memory/memory-architecture.md#overview
package assembly

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// bootQuantities is the four real quantities one boot of the recovery fixture
// pays, and the four faces a bounded recovery is stated against:
//   - journalBytes is the journal the open replayed, read from the engine's own open measure: never the depth the log grew to, which is a property of the writes and not of the boot
//   - indexEntries is the resident index the load published, read from the store: never EventCount, which is the whole committed history and answers the same number for a bounded load as for an unbounded one
//   - durableLoadCount is the durable prefix keys the task load scanned, read from the load stats the commit already keeps
//   - wallClock is the time the assemble that did all three took
//   - indexWalkVisits and indexWalkValueBytes are the fourth face: the entries the boot's commit-order walks named and the value bytes they read to name them, which is what tells a walk reading a value per held key apart from one reading the index family alone
//   - integrityBytesScanned is the log span the open's integrity pass verified, read from the engine's own measure: the whole log whatever the watermark states, the declared intrinsic O(history) of the open, never the context window journalBytes states
//   - slotTableBytesScanned is the slot table bytes the boot's enumerations read, read from the engine's own measure: a boot that addresses its own keys reads none, and a boot that enumerates pays the table capacity whatever the prefix answers
//   - addressedValueReads is the values the boot read back by address, read from the engine's own measure: one per key a lookup answers, so a boot that walks a chain's every fact pays the chain, and a boot that reads only what it serves pays the keys it serves
//
// None of them is a decoded-body count: a body count states how much material a
// rebuild presented, never how much the boot had to read to present it.
type bootQuantities struct {
	journalBytes          int64
	indexEntries          int
	durableLoadCount      int
	wallClock             time.Duration
	indexWalkVisits       int
	indexWalkValueBytes   int64
	indexWalkValueReads   int
	integrityBytesScanned int64
	slotTableBytesScanned int64
	addressedValueReads   int64
}

// bootQuantitySeries renders the four quantities of every generation beside the
// wall clock of the generation each boot opened, so a failed bound names the whole
// series beside the quantity that broke it.
//   - the account is rendered as the count each generation seats, and the history beside it as the one count of the whole chain, so a bounded account is read beside the history it leaves behind
//   - the framework scope of the root is rendered apart from the session scope: the framework range's WAL and the entries it states are the baseline every generation that closed a process grows, and the session scope is the chain's own work
func bootQuantitySeries(observed []generationBoot, history []event.TaskID) string {
	journal := make([]int64, 0, len(observed))
	index := make([]int, 0, len(observed))
	durable := make([]int, 0, len(observed))
	wall := make([]time.Duration, 0, len(observed))
	generation := make([]time.Duration, 0, len(observed))
	account := make([]int, 0, len(observed))
	log := make([]int64, 0, len(observed))
	visits := make([]int, 0, len(observed))
	valueBytes := make([]int64, 0, len(observed))
	valueReads := make([]int, 0, len(observed))
	integrity := make([]int64, 0, len(observed))
	slotScan := make([]int64, 0, len(observed))
	addressed := make([]int64, 0, len(observed))
	frameworkBytes := make([]int64, 0, len(observed))
	historyBytes := make([]int64, 0, len(observed))
	frameworkEntries := make([]int, 0, len(observed))
	sessionEntries := make([]int, 0, len(observed))
	for _, entry := range observed {
		journal = append(journal, entry.quantities.journalBytes)
		index = append(index, entry.quantities.indexEntries)
		durable = append(durable, entry.quantities.durableLoadCount)
		wall = append(wall, entry.quantities.wallClock)
		generation = append(generation, entry.generationWallClock)
		account = append(account, len(entry.accounted))
		log = append(log, entry.journalLogBytes)
		visits = append(visits, entry.quantities.indexWalkVisits)
		valueBytes = append(valueBytes, entry.quantities.indexWalkValueBytes)
		valueReads = append(valueReads, entry.quantities.indexWalkValueReads)
		integrity = append(integrity, entry.quantities.integrityBytesScanned)
		slotScan = append(slotScan, entry.quantities.slotTableBytesScanned)
		addressed = append(addressed, entry.quantities.addressedValueReads)
		frameworkBytes = append(frameworkBytes, entry.frameworkBytes)
		historyBytes = append(historyBytes, entry.historyBytes)
		frameworkEntries = append(frameworkEntries, entry.scope.frameworkEntries)
		sessionEntries = append(sessionEntries, entry.scope.sessionEntries)
	}
	return fmt.Sprintf("journalBytes=%v indexEntries=%v durableLoadCount=%v wallClock=%v generationWallClock=%v durableAccount=%v historyTasks=%d journalLogBytes=%v indexWalkVisits=%v indexWalkValueBytes=%v indexWalkValueReads=%v integrityBytesScanned=%v slotTableBytesScanned=%v addressedValueReads=%v frameworkWALBytes=%v sessionHistoryBytes=%v frameworkEntries=%v sessionEntries=%v",
		journal, index, durable, wall, generation, account, len(history), log, visits, valueBytes, valueReads, integrity, slotScan, addressed, frameworkBytes, historyBytes, frameworkEntries, sessionEntries)
}

// generationBoot is what one generation of the boot fixture measured before it
// worked: the four quantities its boot paid, the chain index the boot opened over
// as the denominator those quantities are held against, the tasks it settled
// through the registry and the tasks the account it seated holds.
//   - generationWallClock is the time the whole generation took: its boot beside the turns it committed, the tasks it settled, the checkpoints it filed and the process it closed
//   - the reads a growing history charges are paid on that span as well as at the boot, because a commit reads the journal to answer a duplicate
//   - journalLogBytes is the whole log the boot opened over and verified, read from the active WAL of every range before the boot opens it: the root's own log, the framework range's WAL and every session's WAL
//   - frameworkBytes is the framework range's one WAL, the baseline every generation that closes a process grows by one checkpoint
//   - historyBytes is the session scope of the history behind the boot: every session's active WAL beside the history log its switch files
//   - frameworkEntries and sessionEntries are the index entries the root states in each scope, read through a view that holds no write rights: the framework range's append-only WAL accumulates one checkpoint per generation, while a session's active WAL is bounded by the switch that moves its superseded records to the history log
//   - accounted is the tasks the account seats at that generation: the open work the checkpoint states beside the tasks its cut left past
//   - the tasks the generations before it settled stand on their chains and no account holds them
//   - so this set never grows with the history, and HistoryTaskIDs is the read that names those tasks
type generationBoot struct {
	quantities          bootQuantities
	generationWallClock time.Duration
	journalLogBytes     int64
	frameworkBytes      int64
	historyBytes        int64
	scope               indexScope
	indexed             int
	settled             []event.TaskID
	accounted           []event.TaskID
}

// journalBytesOf answers the journal bytes one boot's open replayed, read from the
// engine's own measure through the structural interface it states. An engine that
// keeps no journal answers the named failure, never a zero a flat bound would read
// as a boot that read nothing.
func journalBytesOf(tier *ledger.Tier) (int64, error) {
	if tier == nil {
		return 0, fmt.Errorf("the boot holds no storage tier, so the probe read no journal byte of the boot")
	}
	probe, held := tier.Store.(interface{ JournalBytesOpen() int64 })
	if !held {
		return 0, fmt.Errorf("the tier holds the engine %T, which states no journal open measure, so the probe read no journal byte of the boot", tier.Store)
	}
	return probe.JournalBytesOpen(), nil
}

// indexEntriesOf answers the index entries one boot's load enumerated.
func indexEntriesOf(tier *ledger.Tier) (int, error) {
	if tier == nil || tier.Segments == nil {
		return 0, fmt.Errorf("the boot holds no segment store, so the probe read no entry of the resident index")
	}
	return tier.Segments.IndexEntriesRead(), nil
}

// integrityBytesScannedOf answers the log span one boot's open verified, read from
// the engine's own measure through the structural interface it states. An engine
// that keeps no journal answers the named failure, never a zero a linear reading
// would read as a pass that verified nothing.
func integrityBytesScannedOf(tier *ledger.Tier) (int64, error) {
	if tier == nil {
		return 0, fmt.Errorf("the boot holds no storage tier, so the probe read no integrity byte of the boot")
	}
	probe, held := tier.Store.(interface{ IntegrityBytesScanned() int64 })
	if !held {
		return 0, fmt.Errorf("the tier holds the engine %T, which states no integrity scan measure, so the probe read no integrity byte of the boot", tier.Store)
	}
	return probe.IntegrityBytesScanned(), nil
}

// slotTableBytesScannedOf answers the slot table bytes one boot's enumerations
// read, read from the engine's own measure through the structural interface it
// states. An engine that keeps no slot table answers the named failure, never a
// zero a flat bound would read as a boot that enumerated nothing.
func slotTableBytesScannedOf(tier *ledger.Tier) (int64, error) {
	if tier == nil {
		return 0, fmt.Errorf("the boot holds no storage tier, so the probe read no slot scan byte of the boot")
	}
	probe, held := tier.Store.(interface{ SlotTableBytesScanned() int64 })
	if !held {
		return 0, fmt.Errorf("the tier holds the engine %T, which states no slot scan measure, so the probe read no slot scan byte of the boot", tier.Store)
	}
	return probe.SlotTableBytesScanned(), nil
}

// indexWalkReadsOf answers what the commit-order walks of one boot cost: the index
// entries they named, the value bytes they read to name them and how many values
// those bytes were.
func indexWalkReadsOf(tier *ledger.Tier) (int, int64, int, error) {
	if tier == nil || tier.Segments == nil {
		return 0, 0, 0, fmt.Errorf("the boot holds no segment store, so the probe read no walk of the index")
	}
	visits, valueBytes, valueReads := tier.Segments.IndexWalkReads()
	return visits, valueBytes, valueReads, nil
}

// addressedValueReadsOf answers the values one boot read back by address, read from
// the engine's own measure through the structural interface it states. An engine
// that keeps no addressable log answers the named failure, never a zero a flat
// bound would read as a boot that read no value.
func addressedValueReadsOf(tier *ledger.Tier) (int64, error) {
	if tier == nil {
		return 0, fmt.Errorf("the boot holds no storage tier, so the probe read no addressed value of the boot")
	}
	probe, held := tier.Store.(interface{ ValueReads() int64 })
	if !held {
		return 0, fmt.Errorf("the tier holds the engine %T, which states no value read measure, so the probe read no addressed value of the boot", tier.Store)
	}
	return probe.ValueReads(), nil
}

// durableLoadCountOf answers the durable prefix keys one boot's task load scanned,
// read from the load stats the commit already keeps. A commit that keeps no
// durable record answers the named failure instead of a zero.
func durableLoadCountOf(commit task.Commit) (int, error) {
	durable, held := commit.(*state.DurableCommit)
	if !held {
		return 0, fmt.Errorf("the booted run holds the commit %T, which answers no load stats, so the probe read no durable load scan", commit)
	}
	count := 0
	for _, scan := range durable.LoadStats().Scans {
		count += scan.Keys
	}
	return count, nil
}

// durableRootFiles answers the byte count of every file one durable root states under a
// name the per-range layout gives it, keyed by the path relative to the root: the active
// WAL of the root's own log and of every range, the history log a session's switch
// appends to, and the derived index files beside them. A name the root does not carry is
// absent from the answer, so a reading never states a file no writer created.
func durableRootFiles(t *testing.T, root string) map[string]int64 {
	t.Helper()
	files := map[string]int64{}
	if _, statErr := os.Stat(root); errors.Is(statErr, os.ErrNotExist) {
		return files
	}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		switch entry.Name() {
		case "journal.log", "framework.log", "history.log", "order.log", "order.line", "slots":
			info, err := entry.Info()
			if err != nil {
				return err
			}
			files[filepath.ToSlash(rel)] = info.Size()
		}
		return nil
	})
	if err != nil {
		t.Fatalf("state the files of %s: %v", root, err)
	}
	return files
}

// activeWALBytesOf answers the active WAL bytes one durable root states across every
// range it holds: the root's own log, the framework range's WAL and every session's WAL.
// It is the whole log a boot opens over and verifies, and never a session's history log,
// which the switch files beside the WAL and no open replays or verifies. The sum is the
// denominator the engine's integrity measure tracks one to one.
func activeWALBytesOf(t *testing.T, root string) int64 {
	t.Helper()
	total := int64(0)
	for rel, size := range durableRootFiles(t, root) {
		name := filepath.Base(rel)
		if name == "journal.log" || name == "framework.log" {
			total += size
		}
	}
	return total
}

// frameworkWALBytesOf answers the bytes of the framework range's one WAL, which is the
// baseline a boot over a root that closed a process per generation pays: the framework
// range keeps one append-only WAL with no history log beside it, so every generation's
// framework checkpoint stays in it.
func frameworkWALBytesOf(t *testing.T, root string) int64 {
	t.Helper()
	return durableRootFiles(t, root)["framework/framework.log"]
}

// sessionHistoryBytesOf answers the bytes every session range of one durable root states
// beside its WAL: each session's active WAL and the history log its switch appends the
// superseded records to. It is the session scope of the history a boot opens over, the
// scope the per-generation readings are held against; the framework range's WAL is the
// baseline recorded beside it.
func sessionHistoryBytesOf(t *testing.T, root string) int64 {
	t.Helper()
	total := int64(0)
	for rel, size := range durableRootFiles(t, root) {
		if !strings.HasPrefix(rel, "sessions/") {
			continue
		}
		name := filepath.Base(rel)
		if name == "journal.log" || name == "history.log" {
			total += size
		}
	}
	return total
}

// indexScope is what one durable root states on the two scopes a boot's index walks
// name: the framework range's entries beside the session scope, and the value bytes the
// framework entries carry.
//   - The framework scope is the baseline a boot pays for the framework range's append-only WAL: one framework checkpoint per generation that closed a process.
//   - The session scope is the chain's own work: the facts its active WAL retained past its newest cut, which the switch bounds.
//   - frameworkValueBytes is the sum of the position records the framework entries state, which is what a walk reads back to name them: the byte counterpart of the entry count, so a byte reading is held to the baseline the same way the count is.
type indexScope struct {
	frameworkEntries    int
	sessionEntries      int
	frameworkValueBytes int64
}

// indexScopesOf answers the index scopes one durable root states, read through a view
// that holds no write rights beside the boot it is compared with, so the reading states
// the root the boot opened and changes nothing of it.
func indexScopesOf(t *testing.T, ctx context.Context, root string) indexScope {
	t.Helper()
	if _, statErr := os.Stat(root); errors.Is(statErr, os.ErrNotExist) {
		return indexScope{}
	}
	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: root})
	if err != nil {
		t.Fatalf("open the view that states the index scopes of %s: %v", root, err)
	}
	defer func() {
		if err := tier.Close(); err != nil {
			t.Fatalf("close the view that stated the index scopes of %s: %v", root, err)
		}
	}()
	type frameworkIndex struct {
		partition int
		key       event.EventID
	}
	scope := indexScope{}
	frameworkKeys := make([]frameworkIndex, 0, 8)
	err = tier.Segments.EachHotIndexNewestFirst(ctx, func(key event.EventID, partition int, _ int64, _ string, held event.SessionID) error {
		if held == "" {
			scope.frameworkEntries++
			frameworkKeys = append(frameworkKeys, frameworkIndex{partition: partition, key: key})
			return nil
		}
		scope.sessionEntries++
		return nil
	})
	if err != nil {
		t.Fatalf("walk the index of %s: %v", root, err)
	}
	for _, entry := range frameworkKeys {
		pairs, err := tier.Store.Read(ctx, ledger.Fetch{Key: frameworkIndexKeySpelling(entry.partition, entry.key)})
		if err != nil {
			t.Fatalf("read the framework index entry of %s: %v", entry.key, err)
		}
		for _, pair := range pairs {
			scope.frameworkValueBytes += int64(len(pair.Value))
		}
	}
	return scope
}

// journalLogBytesOf answers the active WAL bytes one durable root states, which is the
// whole log one boot opens over and verifies: every range's own WAL and never a session's
// history log, which no open reads. A root no writer has created holds no log and answers
// zero.
func journalLogBytesOf(t *testing.T, root string) int64 {
	t.Helper()
	return activeWALBytesOf(t, root)
}

// orderLineBytesOf answers the bytes of the derived order-line index the framework range
// of one durable root states: one word per slot the slot table addresses, so the size is
// the capacity that table holds and never the commits the log carries. The shape fixture
// commits its keys under the framework range, which is the range this index files beside.
// A root no writer has opened states no such file and answers zero.
func orderLineBytesOf(t *testing.T, root string) int64 {
	t.Helper()
	return durableRootFiles(t, root)["framework/order.line"]
}

// judgeSeatedHistory answers why the history a boot could name its tasks from is
// no evidence of a bounded recovery, and nil for a chain that holds tasks.
//   - A boot that pays no durable prefix key is the bound this domain states, and that zero is a claim about recovery only beside a chain something was seated on: over a store nothing was seated on the same zero states that there was nothing to read.
//   - The history is the read that answers it, because the tasks a boot settled before its newest cut are named on their chains and by no account.
func judgeSeatedHistory(held int, where string) error {
	if held == 0 {
		return fmt.Errorf("the chain holds no task %s, so a boot that reads no durable prefix key is a store nothing was seated over, never a recovery that stayed bounded", where)
	}
	return nil
}

// measureBootQuantities measures the four quantities of one booted run: the three
// reads the boot paid beside the wall clock the fixture took around the assemble
// that produced it. Every face answers the failure of the probe that could not
// read it, so a zero never stands for a boot that paid nothing.
func measureBootQuantities(tier *ledger.Tier, commit task.Commit, wallClock time.Duration) (bootQuantities, error) {
	quantities := bootQuantities{wallClock: wallClock}
	journal, err := journalBytesOf(tier)
	if err != nil {
		return bootQuantities{}, err
	}
	index, err := indexEntriesOf(tier)
	if err != nil {
		return bootQuantities{}, err
	}
	durable, err := durableLoadCountOf(commit)
	if err != nil {
		return bootQuantities{}, err
	}
	visits, valueBytes, valueReads, err := indexWalkReadsOf(tier)
	if err != nil {
		return bootQuantities{}, err
	}
	integrity, err := integrityBytesScannedOf(tier)
	if err != nil {
		return bootQuantities{}, err
	}
	slotScan, err := slotTableBytesScannedOf(tier)
	if err != nil {
		return bootQuantities{}, err
	}
	addressed, err := addressedValueReadsOf(tier)
	if err != nil {
		return bootQuantities{}, err
	}
	quantities.journalBytes = journal
	quantities.indexEntries = index
	quantities.durableLoadCount = durable
	quantities.indexWalkVisits = visits
	quantities.indexWalkValueBytes = valueBytes
	quantities.indexWalkValueReads = valueReads
	quantities.integrityBytesScanned = integrity
	quantities.slotTableBytesScanned = slotScan
	quantities.addressedValueReads = addressed
	return quantities, nil
}

// judgeBootFixture answers why the boot fixture proves nothing, and nil beside a
// fixture that settled its tasks across every generation over a chain that grew.
// The judgements are the fixture's own: a flat boot quantity is only a claim about
// recovery if the tasks the boot reads really accumulated and the chain behind them
// really grew.
//   - The durable face is judged where a boot pays it, and a boot pays the durable families of the tasks a checkpoint does not cover: this fixture files its checkpoint last, so the account it restores is stated whole by that checkpoint and costs no durable prefix key. That is the bound this domain states, so the fixture judges the probes that must pay every generation — the journal tail and the resident index — and leaves the durable face to the anchors that settle tasks past a cut (TestTaskRestoreBoundedByCheckpoint).
//   - The history that face is judged over holds tasks at every generation (judgeSeatedHistory): a boot that pays no durable prefix key is the bound, and that zero is a claim about recovery only beside a chain something was seated on.
//   - the account each generation seats holds the tasks that generation settled and none the generations before it settled, because a task settled before the newest cut stands on its chain alone
//   - the chain holds every task the fixture settled, read through HistoryTaskIDs, so a task no account seats is still stated and read back by identity
//   - the history the boot faces is judged by the length of the log, never by the journal bytes its open read
//   - a settled root states a watermark at the log's end, so a correct open reads none of those bytes
//   - the log's own length is what states there was something behind it
func judgeBootFixture(observed []generationBoot, history []event.TaskID, generations, perGeneration int) error {
	if len(observed) != generations {
		return fmt.Errorf("the fixture booted %d generation(s), want the %d it was asked for", len(observed), generations)
	}
	seen := make(map[event.TaskID]int, generations*perGeneration)
	for generation, entry := range observed {
		if len(entry.settled) == 0 {
			return fmt.Errorf("the fixture settled no task, so the durable load face is not measured (generation %d)", generation)
		}
		if len(entry.settled) != perGeneration {
			return fmt.Errorf("generation %d settled %d task(s), want the %d the fixture admits, so the durable load face is measured", generation, len(entry.settled), perGeneration)
		}
		if !sameTaskSet(entry.accounted, entry.settled) {
			return fmt.Errorf("generation %d seats %d task(s), want the %d it settled and none the generations before it settled: the account is the open work a checkpoint states beside the tasks its cut left past",
				generation, len(entry.accounted), len(entry.settled))
		}
		for _, taskID := range entry.settled {
			if prior, held := seen[taskID]; held {
				return fmt.Errorf("generation %d settled the task %s generation %d already settled, want the fixture to settle a new task rather than rewrite one", generation, taskID, prior)
			}
			seen[taskID] = generation
		}
	}
	if want := generations * perGeneration; len(seen) != want {
		return fmt.Errorf("the fixture settled %d distinct task(s), want the %d it admits", len(seen), want)
	}
	if len(history) != len(seen) {
		return fmt.Errorf("the chain holds %d task(s), want the %d the fixture settled: a task the account leaves behind is stated on its chain and read back by identity", len(history), len(seen))
	}
	if seated := len(observed[generations-1].accounted); len(history) <= seated {
		return fmt.Errorf("the chain holds %d task(s) beside the %d the last boot seats, want a history that grew past the account so a bounded account is a claim about recovery", len(history), seated)
	}
	if observed[generations-1].journalLogBytes == 0 {
		return fmt.Errorf("the active WAL of the last generation holds no byte, so the window its open leaves unstated is measured over no history and the boot quantities claim nothing about recovery")
	}
	if last, second := observed[generations-1].historyBytes, observed[1].historyBytes; last <= second {
		return fmt.Errorf("the session scope of the history grew from %d to %d byte(s) between the second generation and the last, want the session scope to grow so the window a boot leaves unstated is held beside a history that grew behind it", second, last)
	}
	if last, second := observed[generations-1].frameworkBytes, observed[1].frameworkBytes; last <= second {
		return fmt.Errorf("the framework range's WAL grew from %d to %d byte(s) between the second generation and the last, want the baseline a boot pays to grow with the framework checkpoints the generations filed", second, last)
	}
	for generation, entry := range observed {
		if entry.scope.frameworkEntries != generation {
			return fmt.Errorf("generation %d boots over %d framework index entr(ies), want the %d its predecessors closed, so the baseline the framework range's append-only WAL states is the one this fixture records",
				generation, entry.scope.frameworkEntries, generation)
		}
	}
	if last, second := observed[generations-1].scope.sessionEntries, observed[1].scope.sessionEntries; last != second {
		return fmt.Errorf("the session scope of the index states %d entr(ies) at the last generation and %d at the second, want the session's active WAL bounded by the switch that moved its superseded records to the history log: a session scope that grows is not the bounded scope this fixture holds its reads against",
			last, second)
	}
	if last, second := observed[generations-1].indexed, observed[1].indexed; last <= second {
		return fmt.Errorf("the chain indexed %d facts at the last generation and %d at the second, want a chain that grew so the boot quantities are held against a growing history", last, second)
	}
	return nil
}

// sameTaskSet reports whether two statements of task identities name the same
// tasks, with the order they were stated in left outside the comparison: an
// account is read in identity order and a settle answers in admission order.
func sameTaskSet(left, right []event.TaskID) bool {
	if len(left) != len(right) {
		return false
	}
	one := append([]event.TaskID(nil), left...)
	two := append([]event.TaskID(nil), right...)
	sort.Slice(one, func(i, j int) bool { return one[i] < one[j] })
	sort.Slice(two, func(i, j int) bool { return two[i] < two[j] })
	for at := range one {
		if one[at] != two[at] {
			return false
		}
	}
	return true
}

// storelessBootRun assembles one run beside no storage tier, so the boot holds the
// in-memory commit and the engine that keeps no journal: the pair a probe that
// reads no quantity is stated against.
func storelessBootRun(t *testing.T, ctx context.Context) *Run {
	t.Helper()
	provider := &snapshotTestModel{answer: func(*model.Request) *model.Response {
		return &model.Response{Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: factWindowAnswer}}}, Done: true}
	}}
	run, err := assemble(ctx, &config.Declaration{
		Entry:  "agent-a",
		Agents: []config.AgentSpec{{ID: "agent-a", Model: "model-a"}},
	}, map[event.AgentID]NativeAgent{"agent-a": {Model: provider}}, false, WithGovernance(snapshotTestGovernance{}))
	if err != nil {
		t.Fatalf("assemble the run beside no storage tier: %v", err)
	}
	return run
}

// walkBootGenerations boots the named number of independent chains of one shape,
// each a durable root of its own under root, the named number of generations. Each
// generation measures what its boot paid, then commits the turns of the session,
// settles the tasks through the registry, files the session cut and closes the
// process, whose close files the framework cut, so the next generation opens over a
// storage that grew by one generation of facts and tasks.
//   - the two cuts are the session cut and the closing framework cut: the session
//     cut is filed by the fixture because the chain's own automatic cut is the one the
//     stopped filer takes, and the framework cut is the close's own
//     (fileClosingCheckpoint), because a run-level cut is taken automatically by the
//     close alone, so a generation that filed one beside the close would state a cut
//     no automatic path states and pay a second account for the same position
//   - the wall clock of a generation is the middle of the trials' generations, because one generation caught by a scheduler hiccup states neither the cost of a generation at that depth nor the growth between two depths
//   - a generation is timed from the assemble that boots it to the close that ends it, so the span judges the boot beside the commits which read the journal
//   - a bound over the boot alone reads the axis the boot bounded rather than the cost it carries
//   - the three read quantities are the boot of the first trial, which states the same number on every chain of the shape
//   - the history is read once after the walk, over the root its last generation closed, so the read that names every settled task is never paid inside a generation a bound judges
func walkBootGenerations(t *testing.T, ctx context.Context, root string, addr event.Address, trials, generations, turns, perGeneration int) ([]generationBoot, []event.TaskID) {
	t.Helper()
	observed := make([]generationBoot, generations)
	boots := make([][]time.Duration, generations)
	walked := make([][]time.Duration, generations)
	for trial := 0; trial < trials; trial++ {
		durableRoot := filepath.Join(root, fmt.Sprintf("trial-%d", trial))
		storage := WithStorage(ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: durableRoot})
		for generation := 0; generation < generations; generation++ {
			logBytes := journalLogBytesOf(t, durableRoot)
			frameworkBytes := frameworkWALBytesOf(t, durableRoot)
			historyBytes := sessionHistoryBytesOf(t, durableRoot)
			scope := indexScopesOf(t, ctx, durableRoot)
			started := time.Now()
			boot := noTrimChainRun(t, ctx, storage)
			wallClock := time.Since(started)
			boot.stopCheckpointFiler()
			quantities, err := measureBootQuantities(boot.tier, boot.commit.inner, wallClock)
			if err != nil {
				t.Fatalf("measure the quantities of the boot of generation %d of trial %d: %v", generation, trial, err)
			}
			entry := generationBoot{
				quantities:      quantities,
				journalLogBytes: logBytes,
				frameworkBytes:  frameworkBytes,
				historyBytes:    historyBytes,
				scope:           scope,
				indexed:         chainIndexSize(t, ctx, boot),
			}
			commitSessionTurns(t, ctx, boot, addr, fmt.Sprintf("gen-%d", generation), turns)
			entry.settled = settleTasks(t, ctx, boot, taskCheckpointCalls(fmt.Sprintf("gen-%d", generation), perGeneration))
			if durable, held := boot.commit.inner.(*state.DurableCommit); held {
				entry.accounted = durable.TaskIDs()
			}
			if _, _, err := boot.CheckpointSession(ctx, addr); err != nil {
				t.Fatalf("file the session checkpoint of generation %d of trial %d: %v", generation, trial, err)
			}
			if _, err := boot.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(2 * time.Second)}); err != nil {
				t.Fatalf("close the process of generation %d of trial %d: %v", generation, trial, err)
			}
			entry.generationWallClock = time.Since(started)
			boots[generation] = append(boots[generation], wallClock)
			walked[generation] = append(walked[generation], entry.generationWallClock)
			if trial == 0 {
				observed[generation] = entry
			}
		}
	}
	for generation := range observed {
		observed[generation].quantities.wallClock = medianDuration(boots[generation])
		observed[generation].generationWallClock = medianDuration(walked[generation])
	}
	closed := WithStorage(ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: filepath.Join(root, "trial-0")})
	return observed, historyTasksOf(t, ctx, closed)
}

// historyTasksOf answers every task identity the chain of one root states, read
// through the face a boot seats and then names the whole history through. The boot
// it takes is measured by no bound: the read is O(history) and the price of naming
// the tasks an account leaves behind.
func historyTasksOf(t *testing.T, ctx context.Context, storage Option) []event.TaskID {
	t.Helper()
	boot := noTrimChainRun(t, ctx, storage)
	boot.stopCheckpointFiler()
	durable, held := boot.commit.inner.(*state.DurableCommit)
	if !held {
		t.Fatalf("the boot that reads the history holds the commit %T, which keeps no durable record to name", boot.commit.inner)
	}
	history, err := durable.HistoryTaskIDs(ctx)
	if err != nil {
		t.Fatalf("read the history of the chain by identity: %v", err)
	}
	if _, err := boot.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(2 * time.Second)}); err != nil {
		t.Fatalf("close the boot that read the history: %v", err)
	}
	return history
}

// medianDuration answers the middle of the measured wall clocks, so the growth an
// anchor judges is the cost of the walk rather than the slowest hiccup a scheduler
// dealt to one of its steps.
func medianDuration(samples []time.Duration) time.Duration {
	if len(samples) == 0 {
		return 0
	}
	ordered := append([]time.Duration(nil), samples...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i] < ordered[j] })
	return ordered[len(ordered)/2]
}

// TestBootFixtureGrowsTasksAcrossGenerations pins the fixture the boot anchors are measured on.
//   - every generation settles its tasks through the registry and the chain keeps every task the fixture ever settled
//   - the account a generation seats holds the tasks that generation settled and none the generations before it settled
//   - the task identities of one generation never repeat another's, so the chain is a growing history rather than one task rewritten
//   - the durable load face is measured at all: a boot that scanned no durable prefix key fails by name
//   - the chain index grows across the generations, the denominator the boot quantities are held against
//   - an anchor that reads flat therefore never reads flat because the fixture did nothing
//
// 契约: docs/wiki/memory/memory-architecture.md#overview
func TestBootFixtureGrowsTasksAcrossGenerations(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	addr := event.Address{AgentID: "agent-a", SessionID: "session-boot-fixture"}
	const trials, generations, turns, perGeneration = 1, 5, 6, 4
	observed, history := walkBootGenerations(t, ctx, t.TempDir(), addr, trials, generations, turns, perGeneration)
	t.Logf("the fixture booted %d generations over %s", generations, bootQuantitySeries(observed, history))
	if err := judgeBootFixture(observed, history, generations, perGeneration); err != nil {
		t.Fatalf("the boot fixture proves nothing: %v", err)
	}
	quiet := make([]generationBoot, generations)
	for at := range quiet {
		quiet[at] = generationBoot{}
	}
	if err := judgeBootFixture(quiet, nil, generations, perGeneration); err == nil {
		t.Fatal("the fixture judgement accepted a fixture that settled no task, want it refused by name, so the anchors measured over this fixture are never green because nothing happened")
	} else if !strings.Contains(err.Error(), "the fixture settled no task") {
		t.Fatalf("the fixture judgement refused the empty fixture with %v, want the settled count named", err)
	}
}

// orderLineShape is what one durable root states on the two axes the derived
// order-line table is read along: the bytes of the table, one word per slot, beside
// the bytes of the log, which is the whole committed history.
type orderLineShape struct {
	orderLine int64
	journal   int64
}

// commitsOfShape commits the named number of keys through one durable root of root
// in the named number of commits, every commit rewriting every key, so the history
// grows by the commits while the held-key set stands still.
func commitsOfShape(t *testing.T, ctx context.Context, root string, keys, commits int) orderLineShape {
	t.Helper()
	store, err := ledger.OpenAtomicStore(ctx, ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("open the engine of %s: %v", root, err)
	}
	for commit := 0; commit < commits; commit++ {
		puts := make([]ledger.Pair, 0, keys)
		for at := 0; at < keys; at++ {
			puts = append(puts, ledger.Pair{Key: fmt.Sprintf("0:bound:%06d", at), Value: []byte(fmt.Sprintf("v%d", commit))})
		}
		if err := store.Commit(ctx, ledger.Batch{Owner: durable.Framework(), Puts: puts}); err != nil {
			t.Fatalf("commit %d of %s: %v", commit, root, err)
		}
	}
	if closer, held := store.(interface{ Close() error }); held {
		if err := closer.Close(); err != nil {
			t.Fatalf("close the engine of %s: %v", root, err)
		}
	}
	return orderLineShape{orderLine: orderLineBytesOf(t, root), journal: journalLogBytesOf(t, root)}
}

// TestBootIndexEntriesBoundedAcrossGenerations pins that the index a boot opens grows with the slots its chain holds, not its history.
//   - every later generation's boot enumerates at most twice the second generation's entries, though the chain behind it grows every generation
//   - the entries a boot enumerates stay under half the facts the chain indexes, so a load that fell back to the index answers the whole chain
//   - the order-line table states one word per slot: the same held keys under one commit and under fifty state the same bytes
//   - a wider held-key set states more of them, so the table grows along the slots a chain holds and not along its commits
//   - the generations are the real boot entry over a durable root, read through the same probes the symptom anchors read
//
// 契约: docs/wiki/memory/memory-architecture.md#overview
func TestBootIndexEntriesBoundedAcrossGenerations(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	addr := event.Address{AgentID: "agent-a", SessionID: "session-boot-index-bound"}
	const trials, generations, turns, perGeneration = 1, 5, 6, 4
	root := t.TempDir()
	observed, history := walkBootGenerations(t, ctx, root, addr, trials, generations, turns, perGeneration)
	series := bootQuantitySeries(observed, history)
	t.Logf("the generations paid %s", series)
	if err := judgeBootFixture(observed, history, generations, perGeneration); err != nil {
		t.Fatalf("the boot fixture proves nothing, so no bound below is a claim about recovery: %v", err)
	}

	// The entries a bounded load publishes are the surviving key set beside the tail
	// its newest cut leaves past: both are the generation's own work and neither grows
	// with the history behind them.
	const indexBound = 2
	for generation := 1; generation < generations; generation++ {
		held := observed[generation].quantities.indexEntries
		if bound := observed[1].quantities.indexEntries * indexBound; held > bound {
			t.Fatalf("the boot of generation %d enumerated %d index entr(ies) beside the %d of generation 1, over the bound %d: the load reads the index of the history instead of the seat that states the account and the partitions (%s)",
				generation, held, observed[1].quantities.indexEntries, bound, series)
		}
		if held*indexBound >= observed[generation].indexed {
			t.Fatalf("the boot of generation %d enumerated %d index entr(ies) beside the %d facts the chain indexes, want at most half: a load that fell back to the index answers the whole chain, and a bounded one answers the account its newest cut leaves (%s)",
				generation, held, observed[generation].indexed, series)
		}
	}

	// The order-line table is keyed by the slot a key addresses and never by the
	// commit that stated it, so the same held keys state the same bytes whatever the
	// number of commits, and a wider held-key set states more of them.
	const heldKeys, rewrites, wideKeys = 100, 50, 5000
	narrow := commitsOfShape(t, ctx, filepath.Join(root, "order-line-narrow"), heldKeys, 1)
	rewritten := commitsOfShape(t, ctx, filepath.Join(root, "order-line-rewritten"), heldKeys, rewrites)
	wide := commitsOfShape(t, ctx, filepath.Join(root, "order-line-wide"), wideKeys, 1)
	t.Logf("the order-line table states %d byte(s) beside %d journal byte(s) for %d keys under one commit, %d byte(s) beside %d journal byte(s) for the same keys under %d commits, and %d byte(s) for %d keys",
		narrow.orderLine, narrow.journal, heldKeys, rewritten.orderLine, rewritten.journal, rewrites, wide.orderLine, wideKeys)
	if narrow.orderLine == 0 {
		t.Fatalf("the root holding %d keys states no order-line byte, so the readings below stand beside an unmeasured table", heldKeys)
	}
	if rewritten.journal <= narrow.journal {
		t.Fatalf("the root rewritten under %d commit(s) holds %d journal byte(s) beside the %d of the one-commit root, want a longer history so the equal table below is a claim about the axis",
			rewrites, rewritten.journal, narrow.journal)
	}
	if rewritten.orderLine != narrow.orderLine {
		t.Fatalf("the root rewritten under %d commit(s) states %d order-line byte(s) beside the %d of the one-commit root holding the same %d keys, want the table sized by the slots the chain addresses and never by the commits it carries",
			rewrites, rewritten.orderLine, narrow.orderLine, heldKeys)
	}
	if wide.orderLine <= narrow.orderLine {
		t.Fatalf("the root holding %d keys states %d order-line byte(s) beside the %d of the root holding %d keys, want a table that grows with the held-key set it addresses",
			wideKeys, wide.orderLine, narrow.orderLine, heldKeys)
	}
}

// TestBootQuantityProbesReadTheRealBoot pins the four probes a boot cost is measured with, on one real boot.
//   - the journal probe answers the journal bytes the open replayed: the window past the watermark, never the length of the log
//   - beside a root the writing view closed that watermark stands at the log's end, so the probe answers nothing although the log holds bytes
//   - beside a root whose index files state no watermark the open replays every frame, and the probe answers exactly the log the open read
//   - the two readings keep the probe lit: one that answered the log length fails the closed root, and one that answered nothing fails the root no index states
//   - a probe reading the append offset instead would answer the same number only by coincidence
//   - the index probe answers the resident index the load published, so it states the commits a boot keeps in memory rather than the history it committed
//   - the control the zero rests on walks the range index of the same root: the framework range and the session range each state entries
//   - the load reads the seat of each range instead of enumerating one of them
//   - a range stating no seat publishes no event family, so there is no index a load could derive the count from
//   - the zero is bounded by the entries the load left unread rather than by an empty store
//   - the load answers the count the seat of every range states and enumerates no entry of the index behind them
//   - the durable probe answers the load stats the commit already keeps, and the boot scanned the prefixes of the tasks it held
//   - the wall clock is the assemble the fixture timed
//   - the integrity probe answers the whole log the open verified beside the zero context window, so a probe answering one measure for the other fails
//   - the slot scan probe answers zero for the boot and moves beside a real prefix enumeration, so the zero is a claim about the boot and never a dead face
//   - the addressed value probe answers the boot's reads and moves by one beside a point read on a fresh view, so a flat face is never a dead counter
//   - that point read is taken on a key the open left cold, because the values the open read back stay resident
//   - a lookup of a resident key answers from memory and moves no value, so it states nothing about the addressed face
//   - a key the archive carries answers from its segment and moves no value read of the hot index
//   - one point read answers one value: a step of any other size is refused by name
//   - a listing whose every point read moved no value leaves the face unmeasured, so that is refused too
//   - the durable face is paid only for the tasks a checkpoint does not cover, and this fixture checkpoints last, so the measured boot pays no durable prefix key
//   - that face is pinned by the negative below and by TestTaskRestoreBoundedByCheckpoint, whose boot reads the chains that landed past its cut by identity
//   - the zero that face pays is a claim about recovery only over a chain something was seated on, so the probe reads the tasks that chain states
//   - the account the checkpoint covers states none of them, and the history names them all, which is the pair the two readings below pin
//   - a chain that holds no task is refused by name, which is the third negative below
//   - the negatives: every probe that cannot read its face answers the failure by name, so a zero is never mistaken for a boot that paid nothing
//   - the tier of a memory run holds an engine that keeps no journal and a commit that answers no load stats, which is exactly the pair these failures name
//   - a durable root nothing was seated on is the third, and the seated judgement refuses it by name
//
// 契约: docs/wiki/memory/memory-architecture.md#overview
func TestBootQuantityProbesReadTheRealBoot(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	root := t.TempDir()
	storage := WithStorage(ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: root})
	addr := event.Address{AgentID: "agent-a", SessionID: "session-boot-quantity-probes"}
	source := noTrimChainRun(t, ctx, storage)
	source.stopCheckpointFiler()
	commitSessionTurns(t, ctx, source, addr, "probe", 3)
	settleTasks(t, ctx, source, taskCheckpointCalls("probe", 2))
	if _, _, err := source.Checkpoint(ctx); err != nil {
		t.Fatalf("file the checkpoint of the probes fixture: %v", err)
	}
	if _, err := source.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(2 * time.Second)}); err != nil {
		t.Fatalf("close the probes fixture: %v", err)
	}
	logBytes := journalLogBytesOf(t, root)
	if logBytes == 0 {
		t.Fatalf("the probes fixture states no active WAL byte under %s, so the boot it measures opened over no log", root)
	}

	started := time.Now()
	boot := noTrimChainRun(t, ctx, storage)
	wallClock := time.Since(started)
	boot.stopCheckpointFiler()
	quantities, err := measureBootQuantities(boot.tier, boot.commit.inner, wallClock)
	if err != nil {
		t.Fatalf("measure the quantities of the probe boot: %v", err)
	}
	t.Logf("the probe boot paid journalBytes=%d indexEntries=%d durableLoadCount=%d wallClock=%s",
		quantities.journalBytes, quantities.indexEntries, quantities.durableLoadCount, quantities.wallClock)
	if quantities.journalBytes != 0 {
		t.Fatalf("the probe read %d journal byte(s) of a boot over a %d byte log its writing view closed, want none: the read states the window past the watermark the index files state, and that watermark stands at the log's end",
			quantities.journalBytes, logBytes)
	}
	degraded := t.TempDir()
	degradedSource := noTrimChainRun(t, ctx, WithStorage(ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: degraded}))
	degradedSource.stopCheckpointFiler()
	commitSessionTurns(t, ctx, degradedSource, addr, "probe-degraded", 3)
	if _, err := degradedSource.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(2 * time.Second)}); err != nil {
		t.Fatalf("close the degraded root of the probes fixture: %v", err)
	}
	degradedLog := journalLogBytesOf(t, degraded)
	dropDerivedSlotTable(t, degraded)
	degradedBoot := noTrimChainRun(t, ctx, WithStorage(ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: degraded}))
	degradedBoot.stopCheckpointFiler()
	degradedRead, err := journalBytesOf(degradedBoot.tier)
	if err != nil {
		t.Fatalf("measure the journal bytes of the boot over the degraded root: %v", err)
	}
	if degradedRead != degradedLog {
		t.Fatalf("the probe read %d journal byte(s) of a boot over a %d byte log whose index files state no watermark, want the whole log: an index nobody stated costs the read and never the answer",
			degradedRead, degradedLog)
	}
	if _, err := degradedBoot.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(2 * time.Second)}); err != nil {
		t.Fatalf("close the boot over the degraded root: %v", err)
	}
	if quantities.indexEntries != 0 {
		t.Fatalf("the probe enumerated %d index entr(ies) of a chain stating its seat, want none: the seat states the count, the commit sequence and the partitions in one key, so the load reads no index entry whatever the history behind it",
			quantities.indexEntries)
	}
	indexed := indexScopesOf(t, ctx, root)
	t.Logf("the range index of the probe root states frameworkEntries=%d sessionEntries=%d beside the %d entries the load enumerated",
		indexed.frameworkEntries, indexed.sessionEntries, quantities.indexEntries)
	if indexed.frameworkEntries == 0 || indexed.sessionEntries == 0 {
		t.Fatalf("the root the probe booted states %d framework and %d session index entr(ies) of its ranges, want both: the zero above is a bound over the index the load left unread, never a reading of a store holding no entry",
			indexed.frameworkEntries, indexed.sessionEntries)
	}
	if quantities.wallClock <= 0 {
		t.Fatalf("the fixture timed %s around the assemble, want a measured wall clock", quantities.wallClock)
	}
	if quantities.indexWalkVisits == 0 {
		t.Fatal("the boot's index walks named no entry, so the fourth face measured no walk of the chain it opened over")
	}
	if quantities.indexWalkValueBytes == 0 {
		t.Fatalf("the boot's index walks read no value byte beside the %d entries they named, so the byte face of the walk is not measured", quantities.indexWalkVisits)
	}
	if quantities.integrityBytesScanned != logBytes {
		t.Fatalf("the probe boot verified %d integrity byte(s) of a %d byte log its writer closed, want the whole log: the integrity pass reads the history behind the watermark, and the zero journal face above is the context window alone",
			quantities.integrityBytesScanned, logBytes)
	}
	if quantities.slotTableBytesScanned != 0 {
		t.Fatalf("the probe boot enumerated %d slot table byte(s), want none: the boot addresses the keys it names and reads no table whatever the history behind it", quantities.slotTableBytesScanned)
	}
	if _, err := boot.tier.Store.Read(ctx, ledger.Fetch{Prefix: "0:evt:"}); err != nil {
		t.Fatalf("read the event prefix of the probe boot: %v", err)
	}
	if lit, err := slotTableBytesScannedOf(boot.tier); err != nil || lit == 0 {
		t.Fatalf("the slot scan probe read %d byte(s) (err=%v) after a prefix enumeration, want the table the enumeration walked: the zero above is a claim about the boot only beside a probe a real scan moves", lit, err)
	}
	if quantities.addressedValueReads == 0 {
		t.Fatalf("the probe boot read no value by address, want the values a boot reads back: the flat bound on that face is a claim only beside a measured read")
	}
	reader, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: root})
	if err != nil {
		t.Fatalf("open the reading tier of the probes root: %v", err)
	}
	named, err := reader.Store.Keys(ctx, configChainPrefix)
	if err != nil || len(named) == 0 {
		t.Fatalf("name the configuration chain keys of the probes root: %d key(s) (err=%v), want the facts the fixture committed", len(named), err)
	}
	held, err := reader.Store.Keys(ctx, "")
	if err != nil || len(held) == 0 {
		t.Fatalf("name every held key of the probes root: %d key(s) (err=%v), want the keys the fixture committed", len(held), err)
	}
	openReads, err := addressedValueReadsOf(reader)
	if err != nil {
		t.Fatalf("measure the values the reading view read at its open: %v", err)
	}
	cold := ""
	for _, key := range held {
		before := openReads
		if _, err := reader.Store.Read(ctx, ledger.Fetch{Key: key}); err != nil {
			t.Fatalf("read the value of %q by the key the index names: %v", key, err)
		}
		after, err := addressedValueReadsOf(reader)
		if err != nil {
			t.Fatalf("measure the values the reading view read after the point read of %q: %v", key, err)
		}
		openReads = after
		switch growth := after - before; growth {
		case 0:
			continue
		case 1:
			cold = key
		default:
			t.Fatalf("the reading view read %d value(s) to answer the point read of %q, want the one value a lookup reads back: the count states the values a lookup answers, and a step of any other size states a read no lookup of this key paid", growth, key)
		}
		break
	}
	if cold == "" {
		t.Fatalf("a point read of each of the %d held key(s) the index names moved the reading view's value count by no value, want the one value the cold key of that listing answers: the boot reading above is a measured count only beside a probe a real lookup moves", len(held))
	}
	if err := reader.Close(); err != nil {
		t.Fatalf("close the reading tier of the probes root: %v", err)
	}
	seated, keeps := boot.commit.inner.(*state.DurableCommit)
	if !keeps {
		t.Fatalf("the probe boot holds the commit %T, which keeps no durable record, so the account its boot reads is not measured", boot.commit.inner)
	}
	if held := len(seated.TaskIDs()); held != 0 {
		t.Fatalf("the probe boot seats %d task(s), want none: the checkpoint covers every task the probe settled, so the account is the open work past its cut and those tasks stand on their chains alone", held)
	}
	seatedHistory, err := seated.HistoryTaskIDs(ctx)
	if err != nil {
		t.Fatalf("read the history of the probe boot by identity: %v", err)
	}
	if err := judgeSeatedHistory(len(seatedHistory), "of the probe boot"); err != nil {
		t.Fatalf("the durable face of the probe boot proves nothing: %v", err)
	}

	storeless := storelessBootRun(t, ctx)
	storeless.stopCheckpointFiler()
	if _, err := journalBytesOf(storeless.tier); err == nil {
		t.Fatal("the journal probe answered a boot whose engine keeps no journal, want the failure named")
	} else if !strings.Contains(err.Error(), "read no journal byte") {
		t.Fatalf("the journal probe refused the memory engine with %v, want the missing journal byte named", err)
	}
	if _, err := durableLoadCountOf(storeless.commit.inner); err == nil {
		t.Fatal("the durable probe answered a commit that keeps no durable record, want the failure named")
	} else if !strings.Contains(err.Error(), "read no durable load scan") {
		t.Fatalf("the durable probe refused the memory commit with %v, want the missing load scan named", err)
	}
	if entries, err := indexEntriesOf(storeless.tier); err == nil {
		t.Fatalf("the index probe answered %d entry(ies) of a boot that holds no segment store, want the failure named", entries)
	} else if !strings.Contains(err.Error(), "read no entry of the resident index") {
		t.Fatalf("the index probe refused the store-less boot with %v, want the missing resident index entry named", err)
	}
	if visits, _, _, err := indexWalkReadsOf(storeless.tier); err == nil {
		t.Fatalf("the walk probe answered %d visit(s) of a boot that holds no segment store, want the failure named", visits)
	} else if !strings.Contains(err.Error(), "read no walk of the index") {
		t.Fatalf("the walk probe refused the store-less boot with %v, want the missing index walk named", err)
	}
	if _, err := integrityBytesScannedOf(storeless.tier); err == nil {
		t.Fatal("the integrity probe answered a boot whose engine keeps no journal, want the failure named")
	} else if !strings.Contains(err.Error(), "read no integrity byte") {
		t.Fatalf("the integrity probe refused the memory engine with %v, want the missing integrity byte named", err)
	}
	if _, err := slotTableBytesScannedOf(storeless.tier); err == nil {
		t.Fatal("the slot scan probe answered a boot whose engine keeps no slot table, want the failure named")
	} else if !strings.Contains(err.Error(), "read no slot scan byte") {
		t.Fatalf("the slot scan probe refused the memory engine with %v, want the missing slot scan byte named", err)
	}
	if _, err := addressedValueReadsOf(storeless.tier); err == nil {
		t.Fatal("the addressed value probe answered a boot whose engine keeps no addressable log, want the failure named")
	} else if !strings.Contains(err.Error(), "read no addressed value") {
		t.Fatalf("the addressed value probe refused the memory engine with %v, want the missing addressed value named", err)
	}
	unseated := noTrimChainRun(t, ctx, WithStorage(ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: t.TempDir()}))
	unseated.stopCheckpointFiler()
	empty, keeps := unseated.commit.inner.(*state.DurableCommit)
	if !keeps {
		t.Fatalf("the boot over a root nothing was seated on holds the commit %T, which keeps no durable record", unseated.commit.inner)
	}
	emptyHistory, err := empty.HistoryTaskIDs(ctx)
	if err != nil {
		t.Fatalf("read the history of a root nothing was seated on by identity: %v", err)
	}
	if err := judgeSeatedHistory(len(emptyHistory), "of a root nothing was seated on"); err == nil {
		t.Fatalf("a durable root nothing was seated on states %d task(s) and the seated judgement accepted it, want it refused by name, so the zero the durable probe answers is never read as a bounded recovery", len(emptyHistory))
	} else if !strings.Contains(err.Error(), "nothing was seated over") {
		t.Fatalf("the seated judgement refused an empty chain with %v, want the empty chain named", err)
	}
}

// frameworkIndexKeySpelling states the key the segment store files one event's identity
// index entry under, so a reading names the record the walk named instead of opening a
// key the store holds no body for.
func frameworkIndexKeySpelling(partition int, key event.EventID) string {
	return fmt.Sprintf("%d:idx:%s", partition, key)
}

// journalWindowBoundBytes is the journal bytes one boot replays: the window one
// barrier covers of the log bytes the index files leave unstated.
//   - the value is the log budget of memory/ledger (journalLogSyncBytes, one chunk) and not a number chosen here
//   - its trigger rule is what bounds the window: a commit that crosses either budget states the watermark behind itself
//   - at a commit boundary the bytes a later open replays therefore stay below that budget
//   - the engine derives the budget from the widest window the index budget leaves: 41,500 bytes beside five 40-byte values a commit, 49,608 beside thirty-six
//   - the engine states the budget to its own package alone, so the value is restated here with the constant it restates named
//   - TestJournalWindowStaysWithinTheLogBudget holds the engine to that symbol itself, so a budget that moves leaves a red anchor behind
const journalWindowBoundBytes = 64 << 10

// bootIndexWalks is how many index walks one boot runs: the newest cuts it restores
// (newestCuts) and the facts each chain still owes past them (eachFactPastItsChainsCut).
// Each walk names every index entry the root states, so one entry the framework range's
// append-only WAL retains is named once per walk and costs one value read per walk. The
// count is a property of the boot entry this fixture drives and of no machine, so the
// readings below state it and take its product out of the aggregate the engine reports.
const bootIndexWalks = 2

// sessionValueWidthDrift is how many bytes one walked session index value may grow by
// past the width the reference generation read, stated per value the walk read.
//   - The value a walk reads back to name an entry is `<window>:<seq>:<json>`, and the commit sequence the json carries is a decimal integer: the same entry costs one byte more once that sequence reaches a further digit, so a chain that commits more facts widens the values it already held without reading one value more
//   - That is encoding width and not history-following: a walk that read the history behind the chain would name further entries and read further values, which the counts held strictly equal below refuse by name
//   - The allowance is per value read, so it grows with the work the walk really did and never with the depth of the chain: a four digit commit sequence and a two digit window slot are the widest this fixture reaches, and the reading of generation 3 grew by two bytes where the allowance is four
const sessionValueWidthDrift = 4

// journalRootWriter opens one root as the view that holds its write rights.
func journalRootWriter(t *testing.T, ctx context.Context, root string) *ledger.Tier {
	t.Helper()
	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: root, WriteRights: true})
	if err != nil {
		t.Fatalf("open the writing tier of %s: %v", root, err)
	}
	return tier
}

// journalRootCommits writes one batch through the writing tier of one root.
func journalRootCommits(t *testing.T, ctx context.Context, tier *ledger.Tier, puts ...ledger.Pair) {
	t.Helper()
	if err := tier.Store.Commit(ctx, ledger.Batch{Owner: durable.Framework(), Puts: puts}); err != nil {
		t.Fatalf("commit %d pair(s) of the window fixture: %v", len(puts), err)
	}
}

// journalReadFaceOpen answers the journal bytes the open of one root read, through the
// measure the engine states and the face that holds no write rights: the face the
// recovery tool reads beside a writer, which creates nothing and cuts nothing.
func journalReadFaceOpen(t *testing.T, ctx context.Context, root string) int64 {
	t.Helper()
	tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: root})
	if err != nil {
		t.Fatalf("open the reading tier of %s: %v", root, err)
	}
	defer func() {
		if err := tier.Close(); err != nil {
			t.Fatalf("close the reading tier of %s: %v", root, err)
		}
	}()
	read, err := journalBytesOf(tier)
	if err != nil {
		t.Fatalf("measure the journal bytes of %s: %v", root, err)
	}
	return read
}

// TestJournalOpenReadStatesTheWindowPastTheWatermark pins the journal one boot reads on the three roots a recovery meets.
//   - settled root: a writer committed and closed, so the watermark stands at the log's end and the boot reads none of the bytes that log holds
//   - header behind: a commit crossed the log budget and stated the watermark, then two frames landed past it, so the boot reads exactly those frames
//   - the log behind that window holds far more than the window, which is what states the read is the bytes past the watermark rather than the history
//   - large history: a root of megabytes read after its writer closed answers nothing, the reading that states this cost is a window
//   - the header-behind window stays below journalWindowBoundBytes, the budget whose crossing states a watermark
//   - all three are read through the face that holds no write rights, which is the production read face of a root a writer owns
func TestJournalOpenReadStatesTheWindowPastTheWatermark(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	settled := t.TempDir()
	settledWriter := journalRootWriter(t, ctx, settled)
	journalRootCommits(t, ctx, settledWriter, ledger.Pair{Key: "0:evt:settled", Value: []byte("settled")})
	if err := settledWriter.Close(); err != nil {
		t.Fatalf("close the writing tier of the settled root: %v", err)
	}
	settledLog := journalLogBytesOf(t, settled)
	settledRead := journalReadFaceOpen(t, ctx, settled)
	if settledRead != 0 {
		t.Fatalf("the boot over the %d byte log its writer closed reads %d journal byte(s), want none: the watermark the index files state stands at the log's end",
			settledLog, settledRead)
	}

	behind := t.TempDir()
	behindWriter := journalRootWriter(t, ctx, behind)
	journalRootCommits(t, ctx, behindWriter, ledger.Pair{Key: "0:evt:big", Value: make([]byte, journalWindowBoundBytes+8<<10)})
	journalRootCommits(t, ctx, behindWriter, ledger.Pair{Key: "0:evt:small-1", Value: []byte("small")})
	journalRootCommits(t, ctx, behindWriter, ledger.Pair{Key: "0:evt:small-2", Value: []byte("small")})
	behindLog := journalLogBytesOf(t, behind)
	behindRead := journalReadFaceOpen(t, ctx, behind)
	if behindRead <= 0 {
		t.Fatalf("the boot beside a writer that committed past the watermark it stated reads %d journal byte(s), want the frames it left unstated", behindRead)
	}
	if behindRead >= journalWindowBoundBytes {
		t.Fatalf("the boot reads %d journal byte(s) beside a %d byte log, over the %d a barrier covers of the bytes the index files leave unstated",
			behindRead, behindLog, int64(journalWindowBoundBytes))
	}
	if behindRead >= behindLog {
		t.Fatalf("the boot reads %d journal byte(s) of a %d byte log, want fewer than the log holds: the window is the bytes past the watermark and never the history",
			behindRead, behindLog)
	}
	if err := behindWriter.Close(); err != nil {
		t.Fatalf("close the writing tier of the header-behind root: %v", err)
	}
	if closedRead := journalReadFaceOpen(t, ctx, behind); closedRead != 0 {
		t.Fatalf("the boot over the header-behind root reads %d journal byte(s) after its writer closed, want none: the close states the watermark at the log's end", closedRead)
	}

	large := t.TempDir()
	largeWriter := journalRootWriter(t, ctx, large)
	for at := 0; at < 18; at++ {
		journalRootCommits(t, ctx, largeWriter, ledger.Pair{Key: fmt.Sprintf("0:evt:large-%02d", at), Value: make([]byte, 300<<10)})
	}
	if err := largeWriter.Close(); err != nil {
		t.Fatalf("close the writing tier of the large root: %v", err)
	}
	largeLog := journalLogBytesOf(t, large)
	largeRead := journalReadFaceOpen(t, ctx, large)
	if largeLog < 3<<20 {
		t.Fatalf("the large root holds %d byte(s), want the megabytes the reading is stated over", largeLog)
	}
	if largeRead != 0 {
		t.Fatalf("the boot over the %d byte log its writer closed reads %d journal byte(s), want none: the open cost is the window past the watermark and never the history",
			largeLog, largeRead)
	}
	t.Logf("openBytes settled=%d behind=%d beside=%d large=%d largeLog=%d bound=%d", settledRead, behindRead, behindLog, largeRead, largeLog, int64(journalWindowBoundBytes))
}

// TestSymptomAnchorBootCostFlatAcrossGenerations is the recovery-cost symptom anchor: what one generation of a growing chain costs stays flat.
//   - fixture: five independent chains of one shape, each a session over its own durable root booted five generations (walkBootGenerations)
//   - each generation reopens the process, measures what its boot paid, then commits its turns, settles its tasks, files its checkpoints and closes
//   - the wall clock of a generation is the middle of the five chains' generations, so a reading states the cost of a generation, not one hiccup
//   - positive: the two index faces stay bounded beside the second generation, and the journal face under the budget
//   - that bound is a claim about recovery whatever the chain behind them, which is what the fixture judgement checked before any bound ran
//   - those three are the journal bytes the open replays, the index entries the load enumerates and the durable prefix keys the task load scans
//   - the index face is judged at zero rather than at a multiple of the second generation
//   - the seat of the chain states the count, the commit sequence and the partitions in one key, so an open that reads no index entry is the bound itself
//   - a multiple of zero instead would accept any reading
//   - TestBootQuantityProbesReadTheRealBoot holds that zero beside the root that pays it: a chain stating no seat enumerates its whole index
//   - wall clock: reported as an observation and never judged, so a generation past the candidate bound is logged under the face it read rather than refused
//   - the verdict here is the counted faces below: the entries and the value bytes the index walks named
//   - the values those walks read and the durable prefix keys the task load scanned are counted faces too, each judged on a bound of its own
//   - a count moves only when the work behind it moves, where a clock reading carries the machine's own noise beside that work
//   - that bound is 2x, an uncalibrated candidate and not a frozen ruling, and no definition of done names a threshold here
//   - leaf 09.R2 fixes a threshold by same-condition calibration with a regression counter-example, and this observation is the reading it would decide
//   - the observation is taken on the whole generation as well as on the boot alone: a commit reads the journal to answer a duplicate
//   - the reads a growing history charges therefore land on the commits a generation carries
//   - a reading over the boot alone measures the axis the boot bounded — the one open of a rebuilt process — and says nothing about those commits
//   - so the two readings are reported apart and neither decides, which keeps a red anchor about counted work rather than about the machine
//   - negative: the open that replays the history behind the watermark, the load that publishes the whole history, the task load that scans every prefix
//   - so those grow in step with the history and the bound fails with the quantity, the generation and the whole series named
//   - the journal face is judged against the window one barrier covers, not against a multiple of a generation
//   - a settled root states a watermark at the log's end, so a boot over it reads no journal byte and a bound relative to that zero accepts any reading
//   - that window is bounded by the trigger of the index files: a commit that crosses either budget states the watermark behind itself
//   - a later open therefore replays less than that budget, which is journalWindowBoundBytes
//   - proxy: the decoded-body count cannot be the judgement, because a boot that reads the whole history still decodes its checkpoint and its tail alone
//   - the body count states what a rebuild presented and never what a boot had to read
//   - TestSymptomAnchorSessionBootCostFlatAcrossGenerations keeps measuring that proxy, and it stays green over the same growth this anchor turns red on
//   - self-evidence: the indexed chain grows and the tasks settle through the registry, so a red anchor claims recovery cost
//   - seated history: the fixture judgement holds the chain to every task it settled while the account a generation seats stays that generation's own
//   - so the zero that face pays is bounded recovery and never a store nothing was seated on
//   - over a chain nothing was seated on the same zero states that there was nothing to read, which is why judgeSeatedHistory refuses it by name
//   - assertion: each bound names the quantity it judged, the generation that broke it and the series it stands in, and each observation names the face it read
//   - consumer: every boot goes through the real boot entry (restoreCheckpointState → seedAnchoredReplay) of noTrimChainRun
//   - the commits go through CommitToSession, the task registry and the two checkpoints of the run
//   - the journal face is the engine's own open measure, the index face the index the load published
//   - the durable face is the load stats the commit already keeps, and the walk face the entries and value bytes the commit-order walks read
//   - the walk face is held flat beside the second generation: the boot stops its walk at the cut its newest checkpoint states, so it names the work past it
//   - the values the walk reads are held to the entries it named, which is where a value per held key is told apart from the index family alone
//   - the framework range's append-only WAL gains one checkpoint per closed generation, so that baseline is taken out of the reading
//   - what is judged is the session scope the switch bounds: the same entries at every depth, and the same values read to name them
//   - the byte reading of those values is held to the width of the encoding instead of to equality
//   - the commit sequence a session index value carries is a decimal integer, so the same entries cost a further byte per digit and the chain reads no value more
//   - the counts stay equal and only the bytes carry that allowance, so a walk that named further entries or read further values is still refused by name
//   - the integrity face tracks the log one to one and grows with it: the declared intrinsic O(history) of the open, pinned linear, never pretended bounded
//   - the slot scan face is held at zero from the first seated generation: a boot that enumerates the table pays the capacity and fails by name
//   - the addressed value face is held flat beside the second generation, and a boot that walks a chain reads one value per fact it walks
//   - the framework baseline is one value read per framework checkpoint the append-only WAL retains, taken out of the reading
//   - the reference generation must have read a session value at all, because a flat face of zero accepts any reading
//   - the history above grew, so a flat face here is a claim about the boot and not about a chain that stopped growing
//   - the empty-root generation states no seat and rederives its index, the fallback the probe test pins, so the zero face is judged past it
func TestSymptomAnchorBootCostFlatAcrossGenerations(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	addr := event.Address{AgentID: "agent-a", SessionID: "session-boot-cost-real"}
	const trials, generations, turns, perGeneration = 5, 5, 6, 4
	observed, history := walkBootGenerations(t, ctx, t.TempDir(), addr, trials, generations, turns, perGeneration)
	series := bootQuantitySeries(observed, history)
	t.Logf("the generations paid %s", series)

	if last, second := observed[generations-1].indexed, observed[1].indexed; last <= second {
		t.Fatalf("the chain indexed %d facts at the last generation and %d at the second, want a chain that grew so the flat cost is a claim about recovery rather than about a chain that stood still: the index is the denominator the recovery is measured against",
			last, second)
	}
	if err := judgeBootFixture(observed, history, generations, perGeneration); err != nil {
		t.Fatalf("the boot fixture proves nothing, so no bound below is a claim about recovery: %v", err)
	}
	if observed[1].journalLogBytes == 0 {
		t.Fatalf("the log holds no byte at the second boot, want a durable root whose history the boot leaves a window over: %s", series)
	}
	if last, second := observed[generations-1].journalLogBytes, observed[1].journalLogBytes; last <= second {
		t.Fatalf("the log grew from %d to %d byte(s) between the second boot and the last, want a history that grew so the window a boot leaves unstated is held beside the bytes behind it: %s",
			second, last, series)
	}

	held := observed[1]
	sessionVisits := held.quantities.indexWalkVisits - bootIndexWalks*held.scope.frameworkEntries
	sessionValueBytes := held.quantities.indexWalkValueBytes - int64(bootIndexWalks)*held.scope.frameworkValueBytes
	sessionValueReads := held.quantities.indexWalkValueReads - bootIndexWalks*held.scope.frameworkEntries
	sessionAddressed := held.quantities.addressedValueReads - int64(held.scope.frameworkEntries)
	if sessionVisits == 0 || sessionValueBytes == 0 || sessionAddressed == 0 || held.scope.sessionEntries == 0 {
		t.Fatalf("the boot of generation 1 named %d session entr(ies), read %d session value byte(s) and %d value(s) by address beside %d session index entr(ies), want every session face measured: the equality below is taken beside a session scope a boot really read (%s)",
			sessionVisits, sessionValueBytes, sessionAddressed, held.scope.sessionEntries, series)
	}
	for generation := 2; generation < generations; generation++ {
		held := observed[generation]
		at := held.quantities.indexWalkVisits - bootIndexWalks*held.scope.frameworkEntries
		if at != sessionVisits {
			t.Fatalf("the boot of generation %d named %d session index entr(ies) in its walks beside the %d generation 1 named, want the same count: the walk follows the history the chain holds instead of naming the entries its session scope retains past the newest cut, and the chain indexed %d facts behind it (%s)",
				generation, at, sessionVisits, observed[generation].indexed, series)
		}
		mirrored := int64(bootIndexWalks*held.scope.sessionEntries) * sessionValueWidthDrift
		if at := held.quantities.indexWalkValueBytes - int64(bootIndexWalks)*held.scope.frameworkValueBytes; at < sessionValueBytes || at > sessionValueBytes+mirrored {
			t.Fatalf("the boot of generation %d read %d session value byte(s) in its walks beside the %d generation 1 read, over the %d byte(s) the %d value(s) it names may grow by as the chain commits further facts: the walk reads the values of the history instead of the values of the entries its session scope states (%s)",
				generation, at, sessionValueBytes, mirrored, bootIndexWalks*held.scope.sessionEntries, series)
		}
		if at := held.quantities.indexWalkValueReads - bootIndexWalks*held.scope.frameworkEntries; at != sessionValueReads {
			t.Fatalf("the boot of generation %d read %d session value(s) to name its session index entr(ies) beside the %d generation 1 read, want the same count: the walk reads the value of a key it never names, which is the event, window-meta, seat and original families committed beside the index (%s)",
				generation, at, sessionValueReads, series)
		}
		if at := held.quantities.addressedValueReads - int64(held.scope.frameworkEntries); at != sessionAddressed {
			t.Fatalf("the boot of generation %d read %d value(s) by address beside the %d generation 1 read, want the same count: the boot reads the facts of the history behind it instead of the facts of the chain it serves, and the log holds %d byte(s) at that generation (%s)",
				generation, at, sessionAddressed, held.journalLogBytes, series)
		}
		if bound := held.quantities.indexWalkVisits; held.quantities.indexWalkValueReads > bound+bootIndexWalks*held.scope.frameworkEntries {
			t.Fatalf("the boot of generation %d read %d value(s) to name at most %d entry naming(s), want no more values than the entries its walks named (%s)",
				generation, held.quantities.indexWalkValueReads, held.quantities.indexWalkVisits, series)
		}
	}

	// The wall clock of the generation is reported beside the same 2x candidate and
	// never judged: it states the cost of a whole step of the walk, where the work
	// the fixture does beside the boot is bounded, and the machine's own noise rides
	// on that reading. The counted faces above stay the verdict.
	const generationCostBound = 2
	for generation := 2; generation < generations; generation++ {
		secondGenerationWallClock := observed[1].generationWallClock
		heldGenerationWallClock := observed[generation].generationWallClock
		if bound := secondGenerationWallClock * generationCostBound; heldGenerationWallClock > bound {
			t.Logf("observation of the whole generation, never the verdict: the generation of %d — its boot, its commits, its settlements, its checkpoints and its close — took %s beside the %s of generation 1, over the candidate bound %s of %d times the second generation; the counted faces above decide this anchor (%s)",
				generation, heldGenerationWallClock, secondGenerationWallClock, bound, generationCostBound, series)
		}
	}

	// The boot alone is reported beside it at the same candidate: the assemble of a
	// process is the axis the boot bounded, and the generation is where the cost
	// beside it is paid. It is an observation too, for the same reason.
	const wallClockBound = 2
	for generation := 2; generation < generations; generation++ {
		secondWallClock := observed[1].quantities.wallClock
		heldWallClock := observed[generation].quantities.wallClock
		if bound := secondWallClock * wallClockBound; heldWallClock > bound {
			t.Logf("observation of the boot, never the verdict: the assemble of generation %d took %s beside the %s of generation 1, over the candidate bound %s of %d times the second boot; the counted faces above decide this anchor (%s)",
				generation, heldWallClock, secondWallClock, bound, wallClockBound, series)
		}
	}

	// The durable face is judged beside the same 2x over a seated history: the
	// fixture judgement above holds the chain to every settled task while the account
	// each generation seats stays that generation's own, so the zero this boot pays by
	// identity is bounded recovery and never an empty store.
	const durableLoadBound = 2
	for generation := 2; generation < generations; generation++ {
		held := observed[generation].quantities
		if held.journalBytes > journalWindowBoundBytes {
			t.Fatalf("the boot of generation %d replays %d journal bytes, over the %d one barrier covers of the log bytes the index files leave unstated: the open reads the history behind the watermark instead of the window past it (the log holds %d byte(s) at that generation) (%s)",
				generation, held.journalBytes, int64(journalWindowBoundBytes), observed[generation].journalLogBytes, series)
		}
		if held.indexEntries != 0 {
			t.Fatalf("the boot of generation %d enumerates %d index entr(ies) beside the %d of a store that opens over a chain stating its seat and its partitions: the load reads no index entry whatever the history, and the chain indexed %d facts behind it (%s)",
				generation, held.indexEntries, observed[0].quantities.indexEntries, observed[generation].indexed, series)
		}
		if bound := observed[1].quantities.durableLoadCount * durableLoadBound; held.durableLoadCount > bound {
			t.Fatalf("the boot of generation %d scans %d durable prefix keys beside the %d of generation 1, over the bound %d: the task load scans the history instead of the account (%s)",
				generation, held.durableLoadCount, observed[1].quantities.durableLoadCount, bound, series)
		}
	}

	for generation := 1; generation < generations; generation++ {
		held := observed[generation].quantities
		if held.integrityBytesScanned != observed[generation].journalLogBytes {
			t.Fatalf("the boot of generation %d verified %d integrity byte(s) beside a log of %d byte(s), want the whole log one to one: the integrity pass is the declared O(history) of the open, and a reading that tracks neither the log nor the window states no cost (%s)",
				generation, held.integrityBytesScanned, observed[generation].journalLogBytes, series)
		}
		if held.slotTableBytesScanned != 0 {
			t.Fatalf("the boot of generation %d enumerated %d slot table byte(s), want none: the boot reads the keys it names by address, and a full-table scan pays the capacity of every family the log stores whatever the chain holds (%s)",
				generation, held.slotTableBytesScanned, series)
		}
	}
	if last, second := observed[generations-1].quantities.integrityBytesScanned, observed[1].quantities.integrityBytesScanned; last <= second {
		t.Fatalf("the integrity pass verified %d byte(s) at the last generation beside the %d of the second, want a pass that follows the growing log: the linear reading is a claim about the open only beside a history that grew (%s)",
			last, second, series)
	}

}

// bootStageSample is one stage of one boot as the call that owns it states it: the
// stage, the account the call gave for itself, the call, and the two clock reads that
// call took. A pass of the address table names which pass it was, and a stage that ran
// outside the table leaves it empty.
type bootStageSample struct {
	stage  string
	pass   string
	parent string
	call   int
	begin  time.Time
	end    time.Time
}

// span answers how long the stage of the sample ran, as the two reads of its own call
// state it.
func (s bootStageSample) span() time.Duration {
	return s.end.Sub(s.begin)
}

// stageGeneration and the stages beside it name one stage of a boot each, for the call
// that owns it: the fold restores what the storage holds, the open verifies the log, and
// the address table maintains itself inside the call that needed the maintenance.
const (
	stageGeneration = "generation"
	stageBoot       = "boot"
	stageRebind     = "rebind"
	stageIntegrity  = "integrity"
	stagePointRead  = "pointRead"
	stageCommit     = "commit"
	stageDirectory  = "directory"
)

// bootStageOrder is the stages one boot is judged in, so a walk that charges none of
// one of them is refused by name instead of read as a stage that did not happen.
var bootStageOrder = []string{
	stageGeneration, stageBoot, stageRebind, stageIntegrity, stagePointRead, stageCommit, stageDirectory,
}

// stageExclusiveStages are the stages that stand beside each other inside one
// generation: the boot, the point read and the commit overlap nothing, so what the
// generation carries past them is the cost no stage of this set states.
var stageExclusiveStages = []string{stageBoot, stagePointRead, stageCommit}

// bootStageSet is what one generation's stages answer: one sample per stage per call
// that ran it, beside the number of calls the fixture drove. The counts are the
// independent side the samples are judged against, so a stage the walk drove and the
// set charges no sample for is a stage the set does not state.
type bootStageSet struct {
	samples []bootStageSample
	calls   map[string]int
}

// stageSampleParent answers the stage one recorded parent label names, which is the
// stage a sample nests inside: a rebuild is a pass of the table that a reset of it runs
// inside, and every other label states a stage of the generation already.
//   - The storage engine names the operation the address table was doing and never the
//     call of the generation that asked for it, because every range opens its table on
//     the first call that names the range: the fixture states the call from its own
//     clock reads in stageCallHolding, and the engine's rebuild label is the one nesting
//     it states itself
func stageSampleParent(label string) string {
	if label == "rebuild" {
		return stageDirectory
	}
	return label
}

// stageCallHolding answers the stage of one generation that ran a maintenance pass: the
// innermost call the fixture timed whose span holds the pass, and the generation itself
// beside a pass no timed call holds.
//   - The boot, the point read and the commit are the calls this fixture times; the settlement and the two checkpoints of a generation carry passes as well, and they are the remainder the generation states rather than a stage of the set
//   - The span is the engine's own pair, read through the pass it recorded, so the stage a pass is charged to is decided by when the table really ran and never by a label the caller passed down
func stageCallHolding(set bootStageSet, begin, end time.Time) string {
	held := stageGeneration
	heldSpan := time.Duration(0)
	for _, sample := range set.samples {
		switch sample.stage {
		case stageBoot, stagePointRead, stageCommit:
		default:
			continue
		}
		if begin.Before(sample.begin) || end.After(sample.end) {
			continue
		}
		if width := sample.span(); held == stageGeneration || width < heldSpan {
			held, heldSpan = sample.stage, width
		}
	}
	return held
}

// judgeBootStageWalk answers why the stage samples of one walk state no stage of a
// boot, and nil beside a walk whose every generation states every call it drove once,
// with a pair of its own endpoints, inside the stage it nests in.
//   - every generation is judged: the stages it charges are exactly the calls the fixture drove, so a dropped sample fails as a stage the set does not state and a repeated one as a call charged twice
//   - every stage of a boot is charged somewhere in the walk: a stage no generation states is a stage the anchor says nothing about, whatever the generations it did state
//   - the sum of the stages is never the judgement: two stages inside each other add up to more than the stage they nest in, and one stage dropped leaves that sum untouched
func judgeBootStageWalk(sets []bootStageSet) error {
	if len(sets) == 0 {
		return fmt.Errorf("the walk answers no generation, so the sample set states no stage of a boot")
	}
	for generation, set := range sets {
		if err := judgeBootStageSet(set); err != nil {
			return fmt.Errorf("generation %d: %w", generation, err)
		}
	}
	for _, stage := range bootStageOrder {
		charged := 0
		for _, set := range sets {
			for _, sample := range set.samples {
				if sample.stage == stage {
					charged++
				}
			}
		}
		if charged == 0 {
			return fmt.Errorf("the walk charges no %s stage in any generation, so the anchor states nothing about that stage of the boot", stage)
		}
	}
	return nil
}

// judgeBootStageSet answers why the samples of one generation state no stage of its
// boot, and nil beside a set whose every stage is charged once per call it ran.
func judgeBootStageSet(set bootStageSet) error {
	charged := make(map[string][]bootStageSample, len(bootStageOrder))
	for _, sample := range set.samples {
		charged[sample.stage] = append(charged[sample.stage], sample)
	}
	if err := judgeStageUniqueness(charged); err != nil {
		return err
	}
	for _, stage := range bootStageOrder {
		want := set.calls[stage]
		if got := len(charged[stage]); got != want {
			return fmt.Errorf("the set charges %d %s stage(s) beside the %d call(s) the walk drove, so a stage the boot ran is unstated or charged for a call that did not run it",
				got, stage, want)
		}
	}
	if err := judgeStageEndpoints(set.samples); err != nil {
		return err
	}
	return judgeStageContainment(set, charged)
}

// judgeStageUniqueness answers why one call pays a stage more than once, and nil
// beside a set that charges every stage of every call it drove once.
func judgeStageUniqueness(charged map[string][]bootStageSample) error {
	for _, stage := range bootStageOrder {
		seen := make(map[int]bool, len(charged[stage]))
		for _, sample := range charged[stage] {
			if seen[sample.call] {
				return fmt.Errorf("the set charges the %s stage twice at call %d%s: one call pays one stage once",
					stage, sample.call, stagePassSuffix(sample))
			}
			seen[sample.call] = true
		}
	}
	return nil
}

// judgeStageEndpoints answers why the endpoints of one stage are not the pair its own
// call took, and nil beside a stage that closes after it opens and states a pair no
// other stage states.
func judgeStageEndpoints(samples []bootStageSample) error {
	for at, sample := range samples {
		if !sample.end.After(sample.begin) {
			return fmt.Errorf("the %s stage of call %d%s closes at %s beside its open at %s: a stage closes after it opens",
				sample.stage, sample.call, stagePassSuffix(sample), sample.end.Format(time.RFC3339Nano), sample.begin.Format(time.RFC3339Nano))
		}
		for other := 0; other < at; other++ {
			prior := samples[other]
			if prior.begin.Equal(sample.begin) && prior.end.Equal(sample.end) {
				return fmt.Errorf("the %s stage of call %d%s states the same pair as the %s stage of call %d: two stages of one boot are independently opened, never one from the pair of the other",
					sample.stage, sample.call, stagePassSuffix(sample), prior.stage, prior.call)
			}
		}
	}
	return nil
}

// judgeStageContainment answers why a stage runs outside the stage it nests in, and nil
// beside a set whose every nested stage sits inside a call the generation really drove.
func judgeStageContainment(set bootStageSet, charged map[string][]bootStageSample) error {
	for _, sample := range set.samples {
		if sample.parent == "" {
			continue
		}
		parent := stageSampleParent(sample.parent)
		if set.calls[parent] == 0 {
			return fmt.Errorf("the %s stage of call %d%s names the %s stage as the call that ran it, and this generation drove no %s stage: cost is accounted to a call the walk did not make",
				sample.stage, sample.call, stagePassSuffix(sample), parent, parent)
		}
		inside := false
		for _, held := range charged[parent] {
			if !sample.begin.Before(held.begin) && !sample.end.After(held.end) {
				inside = true
				break
			}
		}
		if !inside {
			return fmt.Errorf("the %s stage of call %d%s runs from %s to %s, outside every %s stage the set charges: a stage is paid inside the call that ran it",
				sample.stage, sample.call, stagePassSuffix(sample), sample.begin.Format(time.RFC3339Nano), sample.end.Format(time.RFC3339Nano), parent)
		}
	}
	return nil
}

// stagePassSuffix states which pass of the address table a sample is, and nothing
// beside a stage the table did not run.
func stagePassSuffix(sample bootStageSample) string {
	if sample.pass == "" {
		return ""
	}
	return " (" + sample.pass + ")"
}

// stageExclusiveSpan answers the span of one stage that stands beside the others of
// its generation, and the failure of a stage the set charges twice.
func stageExclusiveSpan(set bootStageSet, stage string) (time.Duration, error) {
	held := time.Duration(0)
	charged := false
	for _, sample := range set.samples {
		if sample.stage != stage {
			continue
		}
		if charged {
			return 0, fmt.Errorf("the set charges the %s stage twice, so the generation it stands in is stated once", stage)
		}
		held, charged = sample.span(), true
	}
	return held, nil
}

// stageExclusiveSum answers what the stages standing beside each other inside one
// generation add up to, which is the sum a judgement of cost must not rest on: a stage
// nested inside another is charged in both, and a stage of the set dropped leaves the
// sum unchanged.
func stageExclusiveSum(set bootStageSet) (time.Duration, error) {
	sum := time.Duration(0)
	for _, stage := range stageExclusiveStages {
		held, err := stageExclusiveSpan(set, stage)
		if err != nil {
			return 0, err
		}
		sum += held
	}
	return sum, nil
}

// stageSamplingUnattributed answers what one generation carries past the stages that
// stand beside each other: the whole generation less the boot, the point read and the
// commit it holds. The remainder is named for what it is, because it is the part no
// stage of this set states and it belongs to no stage by construction.
func stageSamplingUnattributed(set bootStageSet) (time.Duration, error) {
	total, err := stageExclusiveSpan(set, stageGeneration)
	if err != nil {
		return 0, err
	}
	sum, err := stageExclusiveSum(set)
	if err != nil {
		return 0, err
	}
	if sum > total {
		return 0, fmt.Errorf("the stages standing beside each other charge %s beside a generation of %s, so the spans they state do not stand inside it", sum, total)
	}
	return total - sum, nil
}

// integrityPassSpanOf answers the two clock reads one boot's open took around the
// verification of the log, read from the engine's own pair through the structural
// interface it states. An engine that keeps no journal answers the named failure,
// never a zero pair a walk would read as a pass that took no time.
func integrityPassSpanOf(tier *ledger.Tier) (time.Time, time.Time, error) {
	if tier == nil {
		return time.Time{}, time.Time{}, fmt.Errorf("the boot holds no storage tier, so the probe read no integrity pass of the boot")
	}
	probe, held := tier.Store.(interface{ IntegrityPassSpan() (time.Time, time.Time) })
	if !held {
		return time.Time{}, time.Time{}, fmt.Errorf("the tier holds the engine %T, which states no integrity pass span, so the probe read no endpoint of the verification", tier.Store)
	}
	begin, end := probe.IntegrityPassSpan()
	return begin, end, nil
}

// directoryPassesOf answers how many maintenance passes of the address table one boot
// opened, read from the engine's own count through the structural interface it states.
func directoryPassesOf(tier *ledger.Tier) (int, error) {
	if tier == nil {
		return 0, fmt.Errorf("the boot holds no storage tier, so the probe read no maintenance pass of the boot")
	}
	probe, held := tier.Store.(interface{ DirectoryMaintenancePasses() int })
	if !held {
		return 0, fmt.Errorf("the tier holds the engine %T, which states no maintenance pass count, so the probe read no pass of the address table", tier.Store)
	}
	return probe.DirectoryMaintenancePasses(), nil
}

// directoryPassOf answers one maintenance pass of the address table one boot opened:
// the pass, the account the call that ran it gave, and the two clock reads it took.
func directoryPassOf(tier *ledger.Tier, at int) (string, string, time.Time, time.Time, error) {
	if tier == nil {
		return "", "", time.Time{}, time.Time{}, fmt.Errorf("the boot holds no storage tier, so the probe read no maintenance pass of the boot")
	}
	probe, held := tier.Store.(interface {
		DirectoryMaintenancePass(int) (string, string, time.Time, time.Time, bool)
	})
	if !held {
		return "", "", time.Time{}, time.Time{}, fmt.Errorf("the tier holds the engine %T, which states no maintenance pass, so the probe read no pair of the address table", tier.Store)
	}
	pass, parent, begin, end, ok := probe.DirectoryMaintenancePass(at)
	if !ok {
		return "", "", time.Time{}, time.Time{}, fmt.Errorf("the engine states no maintenance pass %d, so the count and the passes of the address table disagree", at)
	}
	return pass, parent, begin, end, nil
}

// stageWalkGenerations is how many generations the stage anchors walk: the first
// commits the fact that grows the address table, the third boots over a root whose
// derived table was dropped and rebuilds it, and the two beside them boot, read and
// commit over a root the storage tier states.
const stageWalkGenerations = 4

// stageWalkRebuildGeneration is the generation that opens over a root whose derived
// address table is gone, which is the root a process that stopped before stating its
// table leaves behind: the open derives the table from the log again.
const stageWalkRebuildGeneration = 2

// stageWalkLongKey states more bytes than one slot of the address table holds, so the
// commit that files it grows the table: a key of the length a session identity of the
// host reaches, filed the way every other fact is filed.
var stageWalkLongKey = strings.Repeat("k", 120)

// dropDerivedSlotTable drops the address table of every range one durable root holds,
// which each range derives from its own log and the next open states again: the logs
// and the order statements beside them are left in place, so nothing but the tables'
// own statements is gone. A root that states no table was never opened by a writer and
// is refused by name.
func dropDerivedSlotTable(t *testing.T, root string) {
	t.Helper()
	dropped := 0
	for rel := range durableRootFiles(t, root) {
		if filepath.Base(rel) != "slots" {
			continue
		}
		if err := os.Remove(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("drop the derived address table %s of %s: %v", rel, root, err)
		}
		dropped++
	}
	if dropped == 0 {
		t.Fatalf("the root %s states no address table to drop, so the generation that opens over it pays no rebuild", root)
	}
}

// stageWalkFact builds one fact the stage walk commits: a distinct key, so the walk
// never rewrites a fact the chain holds, and the material one turn of the session
// carries.
func stageWalkFact(key string, addr event.Address, generation int) event.Event {
	return event.Event{
		Key:       event.EventID(key),
		Type:      event.TypeAgentOutput,
		Timestamp: time.Date(2026, 12, 1, 12, generation, 0, 0, time.UTC),
		Meta:      map[string]string{event.MetaKeyEventSummary: "answer"},
		Message:   model.Message{Role: model.RoleUser, Content: "the material of the stage walk"},
		Owner:     addr, Source: addr, Target: addr,
	}
}

// sampleBootStageGenerations boots one durable root the named number of generations
// and answers the samples of every generation's stages, each read from the call that
// ran it.
//   - every generation boots through the assemble of a real run, commits one fact through CommitToSession and reads one fact of the generation before it through the segment store, so the boot, the commit and the point read are the calls the host makes
//   - the first generation commits a fact whose key states more bytes than a slot of the address table holds, so the table grows inside that commit and inside no call the test made
//   - the third generation opens over a root whose derived table was dropped, so the open rebuilds the table and resets it from the log
//   - a generation settles one task through the registry, files both checkpoints and closes the process inside the span the generation states, so the remainder that span carries past its stages is the work beside them
func sampleBootStageGenerations(t *testing.T, ctx context.Context, root string, addr event.Address, generations int) []bootStageSet {
	t.Helper()
	storage := WithStorage(ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: root})
	sets := make([]bootStageSet, 0, generations)
	committed := ""
	for generation := 0; generation < generations; generation++ {
		generationBegin := time.Now()
		set := bootStageSet{calls: map[string]int{stageGeneration: 1}}
		if generation == stageWalkRebuildGeneration {
			dropDerivedSlotTable(t, root)
		}
		bootBegin := time.Now()
		boot := noTrimChainRun(t, ctx, storage)
		bootEnd := time.Now()
		boot.stopCheckpointFiler()
		set.calls[stageBoot]++
		set.samples = append(set.samples, bootStageSample{stage: stageBoot, call: generation, begin: bootBegin, end: bootEnd})
		restored := boot.restoreStageSpan()
		if restored.begin.IsZero() != restored.end.IsZero() {
			t.Fatalf("the boot of generation %d states the recovery stage open at %v and closed at %v, want both reads or neither", generation, restored.begin, restored.end)
		}
		if !restored.begin.IsZero() {
			set.calls[stageRebind]++
			set.samples = append(set.samples, bootStageSample{stage: stageRebind, call: generation, parent: stageBoot, begin: restored.begin, end: restored.end})
		}
		verifiedBegin, verifiedEnd, err := integrityPassSpanOf(boot.tier)
		if err != nil {
			t.Fatalf("read the verification stage of the boot of generation %d: %v", generation, err)
		}
		if verifiedBegin.IsZero() != verifiedEnd.IsZero() {
			t.Fatalf("the boot of generation %d states the verification opened at %v and closed at %v, want both reads or neither", generation, verifiedBegin, verifiedEnd)
		}
		if !verifiedBegin.IsZero() {
			set.calls[stageIntegrity]++
			set.samples = append(set.samples, bootStageSample{stage: stageIntegrity, call: generation, parent: stageBoot, begin: verifiedBegin, end: verifiedEnd})
		}
		if committed != "" {
			readBegin := time.Now()
			stored, held, err := boot.tier.Segments.GetEvent(ctx, event.EventID(committed))
			readEnd := time.Now()
			if err != nil || !held {
				t.Fatalf("read the fact %s the generation before committed = held %t, %v, want the fact the storage tier holds", committed, held, err)
			}
			if len(stored.Body) == 0 {
				t.Fatalf("the fact %s the generation before committed reads back no body, want the material it landed", committed)
			}
			set.calls[stagePointRead]++
			set.samples = append(set.samples, bootStageSample{stage: stagePointRead, call: generation, begin: readBegin, end: readEnd})
		}
		key := fmt.Sprintf("gen-%d-answer", generation)
		if generation == 0 {
			key = stageWalkLongKey
		}
		commitBegin := time.Now()
		landed, err := boot.CommitToSession(ctx, addr, stageWalkFact(key, addr, generation))
		commitEnd := time.Now()
		if err != nil {
			t.Fatalf("commit the fact %s of generation %d: %v", key, generation, err)
		}
		set.calls[stageCommit]++
		set.samples = append(set.samples, bootStageSample{stage: stageCommit, call: set.calls[stageCommit], begin: commitBegin, end: commitEnd})
		committed = string(landed)
		passes, err := directoryPassesOf(boot.tier)
		if err != nil {
			t.Fatalf("read the maintenance passes of the boot of generation %d: %v", generation, err)
		}
		set.calls[stageDirectory] = passes
		for at := 0; at < passes; at++ {
			pass, account, begin, end, err := directoryPassOf(boot.tier, at)
			if err != nil {
				t.Fatalf("read the maintenance pass %d of the boot of generation %d: %v", at, generation, err)
			}
			if account != "rebuild" {
				account = stageCallHolding(set, begin, end)
			}
			set.samples = append(set.samples, bootStageSample{stage: stageDirectory, pass: pass, parent: account, call: at, begin: begin, end: end})
		}
		settleTasks(t, ctx, boot, taskCheckpointCalls(fmt.Sprintf("gen-%d", generation), 1))
		if _, _, err := boot.CheckpointSession(ctx, addr); err != nil {
			t.Fatalf("file the session checkpoint of generation %d: %v", generation, err)
		}
		if _, _, err := boot.Checkpoint(ctx); err != nil {
			t.Fatalf("file the framework checkpoint of generation %d: %v", generation, err)
		}
		if _, err := boot.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(2 * time.Second)}); err != nil {
			t.Fatalf("close the process of generation %d: %v", generation, err)
		}
		set.samples = append(set.samples, bootStageSample{stage: stageGeneration, call: generation, begin: generationBegin, end: time.Now()})
		sets = append(sets, set)
	}
	return sets
}

// copyBootStageWalk answers a copy of one walk's samples and counts, so an anchor that
// judges a broken set leaves the walk the fixture measured untouched.
func copyBootStageWalk(sets []bootStageSet) []bootStageSet {
	copied := make([]bootStageSet, len(sets))
	for at, set := range sets {
		calls := make(map[string]int, len(set.calls))
		for stage, count := range set.calls {
			calls[stage] = count
		}
		copied[at] = bootStageSet{samples: append([]bootStageSample(nil), set.samples...), calls: calls}
	}
	return copied
}

// stageSampleAt answers the position of the nth sample of one stage in a set, so an
// anchor breaks the sample it names rather than one it guessed.
func stageSampleAt(set bootStageSet, stage string, nth int) (int, error) {
	seen := 0
	for at, sample := range set.samples {
		if sample.stage != stage {
			continue
		}
		if seen == nth {
			return at, nil
		}
		seen++
	}
	return 0, fmt.Errorf("the set charges no %s sample %d, so the anchor has no stage of that name to break", stage, nth)
}

// dropStageSample answers a copy of a set without the sample at one position and with
// every count it states left as the fixture drove them, which is a set that charges one
// call fewer than the walk made.
func dropStageSample(set bootStageSet, at int) bootStageSet {
	dropped := set
	dropped.samples = append(append([]bootStageSample(nil), set.samples[:at]...), set.samples[at+1:]...)
	return dropped
}

// TestBootStageSamplesHaveIndependentEndpoints pins that one boot states each stage by the call that owns it.
//   - the walk drives every stage of a boot, and each stage is charged once per call the fixture made
//   - no two stages state the same pair, and every stage closes after it opens, so no stage is derived from another's endpoints
//   - every nested stage runs inside the stage it names as its parent: the recovery and the verification in the boot, a maintenance pass in its own call
//   - the generation carries a remainder past the stages beside each other, and that remainder is stated as what no stage of the set accounts for
func TestBootStageSamplesHaveIndependentEndpoints(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	addr := event.Address{AgentID: "agent-a", SessionID: "session-stage-samples"}
	sets := sampleBootStageGenerations(t, ctx, root, addr, stageWalkGenerations)
	if err := judgeBootStageWalk(sets); err != nil {
		t.Fatalf("the stage samples of one walk: %v", err)
	}
	for generation, set := range sets {
		unattributed, err := stageSamplingUnattributed(set)
		if err != nil {
			t.Fatalf("state the remainder of generation %d: %v", generation, err)
		}
		for _, stage := range bootStageOrder {
			if stage == stageGeneration {
				continue
			}
			charged := 0
			for _, sample := range set.samples {
				if sample.stage != stage {
					continue
				}
				charged++
				t.Logf("generation %d states the %s stage%s from its own call over %s",
					generation, stage, stagePassSuffix(sample), sample.span())
			}
			if charged == 0 {
				t.Logf("generation %d drove no %s stage", generation, stage)
			}
		}
		t.Logf("generation %d carries %s past the boot, the point read and the commit it states", generation, unattributed)
	}
}

// stagePassAt answers the position of the first maintenance pass of the address table
// one account ran in a set, so an anchor breaks the pass that call really paid for.
func stagePassAt(set bootStageSet, parent string) (int, error) {
	for at, sample := range set.samples {
		if sample.stage == stageDirectory && sample.parent == parent {
			return at, nil
		}
	}
	return 0, fmt.Errorf("the set charges no maintenance pass inside the %s stage, so the anchor has no pass of that account to break", parent)
}

// stageWalkPasses counts which maintenance passes one walk charges, so an anchor states
// that the stages it judges are the passes the storage tier ran rather than the ones a
// test asked for.
func stageWalkPasses(sets []bootStageSet) map[string]int {
	passes := make(map[string]int, 3)
	for _, set := range sets {
		for _, sample := range set.samples {
			if sample.stage == stageDirectory {
				passes[sample.pass]++
			}
		}
	}
	return passes
}

// stageWalkExclusiveSums answers the sum the stages standing beside each other charge
// in every generation of one walk: the arithmetic a judgement of cost must not rest on.
func stageWalkExclusiveSums(sets []bootStageSet) ([]time.Duration, error) {
	sums := make([]time.Duration, len(sets))
	for at, set := range sets {
		sum, err := stageExclusiveSum(set)
		if err != nil {
			return nil, err
		}
		sums[at] = sum
	}
	return sums, nil
}

// TestBootStageSamplesRejectDoubleChargeAndMissingSpan pins that a missing stage and a repeated one are refused by name.
//   - every broken set is judged beside the walk the fixture measured, which is green before it is broken
//   - a walk that states no verification stage is refused at the walk, because a stage no generation charges is the one hole a sum cannot show
//   - a set that charges one call fewer than the walk drove is refused at that generation, so a dropped sample never stands for a stage that did not happen
//   - a stage charged twice is refused by the call it names, and one whose endpoints are copied or that runs past its parent is refused as the stage it is
//   - the sum of the stages beside each other is unchanged by either injection, so a judgement resting on that sum accepts a set these refusals reject
func TestBootStageSamplesRejectDoubleChargeAndMissingSpan(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	addr := event.Address{AgentID: "agent-a", SessionID: "session-stage-refusals"}
	walk := sampleBootStageGenerations(t, ctx, root, addr, stageWalkGenerations)
	if err := judgeBootStageWalk(walk); err != nil {
		t.Fatalf("the walk the refusals are judged beside is not green itself: %v", err)
	}
	passes := stageWalkPasses(walk)
	for _, pass := range []string{"grow", "rebuild", "resetTable"} {
		if passes[pass] == 0 {
			t.Fatalf("the walk charges no %s pass of the address table, so the injection of a maintenance stage would be judged over no pass the storage tier ran", pass)
		}
	}
	before, err := stageWalkExclusiveSums(walk)
	if err != nil {
		t.Fatalf("state the sum of the stages standing beside each other: %v", err)
	}
	cases := []struct {
		name   string
		broken func([]bootStageSet) error
		want   string
	}{
		{
			name: "a walk that states no verification stage",
			broken: func(sets []bootStageSet) error {
				for at, set := range sets {
					for {
						position, err := stageSampleAt(set, stageIntegrity, 0)
						if err != nil {
							break
						}
						set = dropStageSample(set, position)
					}
					set.calls[stageIntegrity] = 0
					sets[at] = set
				}
				return nil
			},
			want: "charges no integrity stage",
		},
		{
			name: "a generation charging one call fewer than the walk drove",
			broken: func(sets []bootStageSet) error {
				position, err := stageSampleAt(sets[1], stageIntegrity, 0)
				if err != nil {
					return err
				}
				sets[1] = dropStageSample(sets[1], position)
				return nil
			},
			want: "charges 0 integrity stage(s) beside the 1 call(s)",
		},
		{
			name: "a stage charged twice for one call",
			broken: func(sets []bootStageSet) error {
				position, err := stageSampleAt(sets[1], stageRebind, 0)
				if err != nil {
					return err
				}
				repeated := sets[1].samples[position]
				sets[1].samples = append(sets[1].samples, repeated)
				return nil
			},
			want: "charges the rebind stage twice at call",
		},
		{
			name: "a stage stating the pair of another",
			broken: func(sets []bootStageSet) error {
				rebind, err := stageSampleAt(sets[1], stageRebind, 0)
				if err != nil {
					return err
				}
				boot, err := stageSampleAt(sets[1], stageBoot, 0)
				if err != nil {
					return err
				}
				sets[1].samples[rebind].begin = sets[1].samples[boot].begin
				sets[1].samples[rebind].end = sets[1].samples[boot].end
				return nil
			},
			want: "states the same pair as the boot stage",
		},
		{
			name: "a stage closing before it opens",
			broken: func(sets []bootStageSet) error {
				rebind, err := stageSampleAt(sets[1], stageRebind, 0)
				if err != nil {
					return err
				}
				sets[1].samples[rebind].end = sets[1].samples[rebind].begin
				return nil
			},
			want: "a stage closes after it opens",
		},
		{
			name: "a stage running past its parent",
			broken: func(sets []bootStageSet) error {
				rebind, err := stageSampleAt(sets[1], stageRebind, 0)
				if err != nil {
					return err
				}
				boot, err := stageSampleAt(sets[1], stageBoot, 0)
				if err != nil {
					return err
				}
				sets[1].samples[rebind].end = sets[1].samples[boot].end.Add(time.Millisecond)
				return nil
			},
			want: "outside every boot stage the set charges",
		},
		{
			name: "a maintenance pass running past the call that needed it",
			broken: func(sets []bootStageSet) error {
				pass, err := stagePassAt(sets[0], stageBoot)
				if err != nil {
					return err
				}
				boot, err := stageSampleAt(sets[0], stageBoot, 0)
				if err != nil {
					return err
				}
				sets[0].samples[pass].end = sets[0].samples[boot].end.Add(10 * time.Millisecond)
				return nil
			},
			want: "outside every boot stage the set charges",
		},
		{
			name: "a maintenance pass accounted to a call the walk did not make",
			broken: func(sets []bootStageSet) error {
				pass, err := stagePassAt(sets[0], stageBoot)
				if err != nil {
					return err
				}
				sets[0].samples[pass].parent = stagePointRead
				return nil
			},
			want: "this generation drove no pointRead stage",
		},
	}
	for _, held := range cases {
		broken := copyBootStageWalk(walk)
		if err := held.broken(broken); err != nil {
			t.Fatalf("%s: build the broken walk: %v", held.name, err)
		}
		err := judgeBootStageWalk(broken)
		if err == nil {
			t.Fatalf("%s: the walk is judged green, want a refusal naming what the set fails to state", held.name)
		}
		if !strings.Contains(err.Error(), held.want) {
			t.Fatalf("%s: the refusal states %q, want it to name %q", held.name, err.Error(), held.want)
		}
		if after, sumErr := stageWalkExclusiveSums(broken); sumErr == nil {
			for at := range after {
				if at < len(before) && after[at] != before[at] {
					t.Fatalf("%s: the sum of the stages standing beside each other moves from %s to %s at generation %d, want the injection to leave the sum alone so the refusal is the stages rather than the arithmetic",
						held.name, before[at], after[at], at)
				}
			}
		}
		t.Logf("%s: refused by name — %v", held.name, err)
	}
}
