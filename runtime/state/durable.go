package state

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	trpclog "trpc.group/trpc-go/trpc-agent-go/log"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// factPrefix, specPrefix, consumePrefix, attemptPrefix and rejectPrefix locate
// the five durable record kinds the commit keeps on one log: the commit facts,
// the admission material of their tasks, the receipt of each logical
// consumption a notification completed, the attempt the follow-up turn of one
// notification is, and the feedback fact of each notification a target refused.
// Each reuses the existing persistent identity material (the task_spawned
// record, the settle records and the notice identity), so the durable commit
// needs no other database and no second consumption state.
const (
	factPrefix    = "tagent/task/v1/fact:"
	specPrefix    = "tagent/task/v1/spec:"
	consumePrefix = "tagent/task/v1/consume:"
	attemptPrefix = "tagent/task/v1/attempt:"
	rejectPrefix  = "tagent/task/v1/reject:"
	// sourcePrefix locates the derived index that files one task under the session
	// its declaration names. It is a cache of the declaration in that session and
	// never the authority: a missing entry answers no source, and the read that needs
	// one repairs the entry from the declaration it finds.
	sourcePrefix = "tagent/task/v1/source:"
	// unknownSourceLimit bounds the tasks one process remembers as declarations it
	// repaired the index for and found none of: a read of such a task pays no second
	// scan, and the memory stops growing once the limit is reached, oldest first.
	unknownSourceLimit = 128
)

// RecordTypeTaskFact and the sibling record types name the durable task account
// records in the scoped fact store: each record's identity is the logical key it
// stores under, so one key keeps one identity across retries and scopes.
const (
	// RecordTypeTaskFact marks one task commit record link.
	RecordTypeTaskFact = "tagent.task.fact"
	// RecordTypeTaskSpec marks one task admission material record.
	RecordTypeTaskSpec = "tagent.task.spec"
	// RecordTypeTaskConsume marks one consumption receipt record.
	RecordTypeTaskConsume = "tagent.task.consume"
	// RecordTypeTaskAttempt marks one follow-up turn attempt record.
	RecordTypeTaskAttempt = "tagent.task.attempt"
	// RecordTypeTaskReject marks one delivery refusal record.
	RecordTypeTaskReject = "tagent.task.reject"
	// RecordTypeTaskSource marks one derived task source index record.
	RecordTypeTaskSource = "tagent.task.source"
)

// ErrFactStoreMissing reports a durable commit constructed with no FactStore.
var ErrFactStoreMissing = errors.New("state: the durable commit carries no fact store")

// recordTypeOf answers the record type one logical task ledger key carries.
func recordTypeOf(key string) string {
	switch {
	case strings.HasPrefix(key, factPrefix):
		return RecordTypeTaskFact
	case strings.HasPrefix(key, specPrefix):
		return RecordTypeTaskSpec
	case strings.HasPrefix(key, consumePrefix):
		return RecordTypeTaskConsume
	case strings.HasPrefix(key, attemptPrefix):
		return RecordTypeTaskAttempt
	case strings.HasPrefix(key, rejectPrefix):
		return RecordTypeTaskReject
	case strings.HasPrefix(key, sourcePrefix):
		return RecordTypeTaskSource
	default:
		return "tagent.task.record"
	}
}

// mutationKey is the idempotency identity of one mutation: the task it changes
// and the mutation identifier the record carries.
type mutationKey struct {
	task     event.TaskID
	mutation task.MutationID
}

// consumeRecord is the durable receipt of one completed logical consumption: the
// four-part notice identity it confirms beside the committed fact the notice
// points at. The identity alone decides which notice the receipt is about; the
// event reference stays content beside it.
type consumeRecord struct {
	TaskID event.TaskID    `json:"task_id"`
	Round  int64           `json:"round"`
	Kind   task.NoticeKind `json:"kind"`
	Seq    int64           `json:"seq"`
	Event  event.EventID   `json:"event,omitempty"`
}

// SettleAttempt is the durable record of the one follow-up turn a notification
// started: the terminal that turn ended on, and empty while the turn is in
// flight. The record answers one question for the settle pump — whether a turn
// already drove this notification to its terminal — so a process that starts
// over the same log closes the entry beside the landed turn instead of driving a
// second one. It says nothing about delivery: the consumption receipt is the
// record of a delivered answer, and the two records are read as one account.
type SettleAttempt struct {
	// Terminal is the terminal the driven turn ended on, empty while the turn
	// is in flight.
	Terminal string `json:"terminal,omitempty"`
}

// attemptRecorder is the durable record of the attempt one notification's
// follow-up turn is: it is staged beside the consumption receipts, so a mailbox
// restored over the same log reads the attempt the stopped process left.
type attemptRecorder interface {
	// recordAttempt stages one attempt record behind the sync barrier, and a
	// repeated record of the same content stages no second pair.
	recordAttempt(ctx context.Context, notice task.Notice, attempt SettleAttempt) error
	// attemptOf reports the attempt record of one notification and whether the
	// log holds one at all; a record the log could not reach is named.
	attemptOf(ctx context.Context, notice task.Notice) (SettleAttempt, bool, error)
}

// Rejection is the durable feedback fact of one notification a target refused:
// the identity of the notification it answers, the routing the delivery was
// offered to, and the reason the target gave. The record is the consumption
// result of that notification, so a DurableCommit opened over the same log reads the
// refusal back and owes the notification no delivery a second time.
type Rejection struct {
	Notice   task.Notice      `json:"notice"`
	Target   event.Address    `json:"target"`
	Instance event.InstanceID `json:"instance"`
	Reason   string           `json:"reason"`
	At       time.Time        `json:"at"`
}

// rejectionRecorder is the durable record of the notifications a target refused:
// it is staged beside the consumption receipts, so a mailbox restored over the
// same log reads the refusals the stopped process landed.
type rejectionRecorder interface {
	// recordRejection stages one refusal behind the sync barrier, and a repeated
	// refusal of the same notification stages no second one.
	recordRejection(ctx context.Context, rejection Rejection) error
	// refusalOf reports the refusal of one notification and whether the log
	// holds one at all.
	refusalOf(notice task.Notice) (Rejection, bool)
	// refusals reports every refusal the log holds.
	refusals() []Rejection
}

// ErrNoticeNotOwed reports an acceptance of a notification the commit holds no
// delivery obligation for, so there is no delivery state to advance.
var ErrNoticeNotOwed = errors.New("state: the notification carries no delivery obligation")

// ErrSpecConflict reports a declaration that would replace the admission
// material of a task with other content than the material already stored.
var ErrSpecConflict = errors.New("state: the task's admission material is already declared with other content")

// ErrSpecSourceMissing reports a declaration whose Spec.Source names no complete
// (agent, session) address: the task manager slices a task by the session its
// admission names, so a declaration stating none owns no slice and is refused by
// name instead of guessed into the framework range or the session of the caller.
var ErrSpecSourceMissing = errors.New("state: the task's admission material names no complete source session")

// ErrSeatRefused reports a checkpoint whose task entry cannot state the account
// of a commit: an entry of no identity, a receipt filed under another task than
// the one it answers, or a record of another task than the entry names. The boot
// refuses such a checkpoint by name instead of seating an account it would answer
// with a silently dropped receipt.
var ErrSeatRefused = errors.New("state: the task checkpoint states an account this commit cannot hold")

// DurableCommit is the durable implementation of the task commit port: it stores
// one self-contained record per mutation identity through a durable fact log behind the
// sync barrier, and holds every committed notification as an open delivery
// obligation. A repeated record of a mutation identity already stored returns
// the fact already stored and records no second one — and never advances a
// delivery state, because an idempotent hit reports a stored fact and not a
// delivered notification. Only an explicit acceptance by the target moves a
// delivery, through Accept. It also keeps the receipt of each logical
// consumption a notification completed, so a DurableCommit opened over the same log
// owes no delivery for a notice the log confirms as consumed.
//
// DurableCommit holds no wrapper, binding or lease: the log it stores through is
// supplied at construction and nothing an earlier run captured is revived.
type DurableCommit struct {
	mu        sync.Mutex
	store     durable.FactStore
	uncertain task.UncertainProbe
	revisions map[event.TaskID]int64
	facts     map[event.TaskID][]task.CommitRecord
	specs     map[event.TaskID]task.Spec
	mutations map[mutationKey]task.CommitRecord
	owed      map[noticeKey]task.OutboxNotice
	// consumed is the receipt of each logical consumption a notification completed,
	// beside the committed fact the notice pointed at: the receipt is what answers
	// the delivery, and the fact identity is content the checkpoint states beside it.
	consumed map[noticeKey]event.EventID
	attempts map[noticeKey]SettleAttempt
	rejected map[noticeKey]Rejection
	// receiptsByTask files each receipt identity under the task it answers, so one
	// task's settle account costs its own receipts and never the receipts of the
	// tasks the account holds beside it. It is written by the one function every
	// receipt write goes through, and read by ReceiptsOf alone.
	receiptsByTask map[event.TaskID]map[noticeKey]struct{}
	// sources files each task the account learned the session of, so a read by task
	// identity opens that one session and never the sessions beside it. The entries
	// come from a declaration this process committed, from the slice a checkpoint
	// stated and from the framework index a repair wrote back; the declaration in the
	// source session stays the authority.
	sources map[event.TaskID]event.Address
	// unknown holds the tasks a repair scan found no declaration of, so naming one
	// again pays no second scan. It is bounded by unknownSourceLimit, oldest first,
	// and a declaration of the same task forgets the entry.
	unknown      map[event.TaskID]struct{}
	unknownOrder []event.TaskID
	loadStats    LoadStats
	// seated reports that Seat read the account of this commit, so the whole-log
	// fallback reads once and a boot that seats a cut beside no payload reads no
	// second time.
	seated bool
}

// LoadScan is the read cost of one prefix scan made while rebuilding
// DurableCommit at startup — the store this port writes through, never the
// framework checkpoint. Keys is the number of pairs returned, Bytes their total
// value length, and Elapsed the wall time of the read alone — folding the
// pairs into the commit tables happens after the measurement and is covered
// by the restore observation instead. It is a measurement, not a durable
// record.
type LoadScan struct {
	Prefix  string
	Keys    int
	Bytes   int64
	Elapsed time.Duration
}

// LoadStats is the per-prefix read cost of the last load. The five entries
// appear in scan order; a load that returned early holds fewer entries.
type LoadStats struct {
	Scans []LoadScan
}

// LoadStats reports the measured read cost of the load that built this
// DurableCommit. It is read-only; the caller cannot mutate the commit through it.
func (d *DurableCommit) LoadStats() LoadStats {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := LoadStats{Scans: make([]LoadScan, len(d.loadStats.Scans))}
	copy(out.Scans, d.loadStats.Scans)
	return out
}

// DurableCommit satisfies the task commit port.
var _ task.Commit = (*DurableCommit)(nil)

// NewEmptyDurableCommit answers the commit of one fact log with no record read
// into it: every table is empty and the caller states the account afterwards
// through Seat, which reads the account a checkpoint states instead of the
// durable prefixes of the whole history. A boot that holds a checkpoint reads it
// that way; a boot that holds none seats beside no payload, and that fallback
// reads the whole log.
func NewEmptyDurableCommit(store durable.FactStore, uncertain task.UncertainProbe) *DurableCommit {
	d := newDurableCommit(store)
	d.uncertain = uncertain
	return d
}

// newDurableCommit answers one empty durable commit over the named fact store.
func newDurableCommit(store durable.FactStore) *DurableCommit {
	return &DurableCommit{
		store:          store,
		revisions:      map[event.TaskID]int64{},
		facts:          map[event.TaskID][]task.CommitRecord{},
		specs:          map[event.TaskID]task.Spec{},
		mutations:      map[mutationKey]task.CommitRecord{},
		owed:           map[noticeKey]task.OutboxNotice{},
		consumed:       map[noticeKey]event.EventID{},
		attempts:       map[noticeKey]SettleAttempt{},
		rejected:       map[noticeKey]Rejection{},
		receiptsByTask: map[event.TaskID]map[noticeKey]struct{}{},
		sources:        map[event.TaskID]event.Address{},
		unknown:        map[event.TaskID]struct{}{},
	}
}

// taskScope answers the range one task's facts land in.
//   - A declared task lands in the session its admission named, because the task manager restores a task by slicing that source session: the fact states where the admission came from, never the address of the process writing beside it
//   - A declaration whose source names only an agent or only a session states no session at all, so the write is refused by name instead of guessed into the framework range
//   - A task whose declaration this process has not read lands in the source the account learned for it the same way — from the slice a checkpoint stated or the framework index a repair wrote back
//   - A task this account holds neither a declaration nor a learned source for states no source. Its facts land in the framework range, where the account's own records of the task already live: a chain that carries no admission material is read back by the task manager's global pass, and no session is asked to own a fact whose source it never named
//
// The caller holds the lock.
func (d *DurableCommit) taskScope(taskID event.TaskID) durable.Scope {
	if spec, declared := d.specs[taskID]; declared {
		return durable.Session(spec.Source)
	}
	if source, learned := d.sources[taskID]; learned {
		return durable.Session(source)
	}
	return durable.Framework()
}

// appendRecord stores one task ledger record in scope behind the store's own
// durable append barrier. The record identity is the logical key, so a repeated
// write of the same content stays idempotent and other content answers a
// conflict.
func (d *DurableCommit) appendRecord(ctx context.Context, scope durable.Scope, key string, body []byte) error {
	if d == nil || d.store == nil {
		return ErrFactStoreMissing
	}
	if err := scope.Validate(); err != nil {
		return err
	}
	record := durable.FactRecord{
		Header: durable.FactHeader{
			ID:        event.EventID(key),
			Scope:     scope,
			Timestamp: time.Now().UTC(),
			Type:      recordTypeOf(key),
			BodyLen:   int64(len(body)),
			Summary:   key,
		},
		Body: append([]byte(nil), body...),
	}
	return d.store.Append(ctx, record)
}

// scopeList answers every scope the attached store exposes. A store that
// enumerates no scopes answers the framework range alone, which is the one
// range a whole-account scan reads.
func (d *DurableCommit) scopeList(ctx context.Context) []durable.Scope {
	if d == nil || d.store == nil {
		return nil
	}
	if lister, ok := d.store.(ledger.ScopeLister); ok {
		if scopes, err := lister.ListScopes(ctx); err == nil && len(scopes) > 0 {
			return scopes
		}
	}
	return []durable.Scope{durable.Framework()}
}

// scanScope reads one prefix of one scope through the store and records its
// read cost in the load stats.
func (d *DurableCommit) scanScope(ctx context.Context, scope durable.Scope, prefix string) (map[string][]byte, error) {
	if d == nil || d.store == nil {
		return nil, ErrFactStoreMissing
	}
	started := time.Now()
	records, err := d.store.Scan(ctx, durable.ScanQuery{Scope: scope})
	if err != nil {
		return nil, err
	}
	pairs := make(map[string][]byte)
	var bytes int64
	for _, rec := range records {
		key := string(rec.Header.ID)
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		pairs[key] = append([]byte(nil), rec.Body...)
		bytes += int64(len(rec.Body))
	}
	d.loadStats.Scans = append(d.loadStats.Scans, LoadScan{
		Prefix: prefix, Keys: len(pairs), Bytes: bytes, Elapsed: time.Since(started),
	})
	return pairs, nil
}

// scanAll reads one prefix across every scope the store exposes, merging the
// matches in deterministic scope and key order.
func (d *DurableCommit) scanAll(ctx context.Context, prefix string) (map[string][]byte, error) {
	if d == nil || d.store == nil {
		return nil, ErrFactStoreMissing
	}
	started := time.Now()
	pairs := make(map[string][]byte)
	var bytes int64
	for _, scope := range d.scopeList(ctx) {
		records, err := d.store.Scan(ctx, durable.ScanQuery{Scope: scope})
		if err != nil {
			return nil, err
		}
		for _, rec := range records {
			key := string(rec.Header.ID)
			if !strings.HasPrefix(key, prefix) {
				continue
			}
			pairs[key] = append([]byte(nil), rec.Body...)
			bytes += int64(len(rec.Body))
		}
	}
	d.loadStats.Scans = append(d.loadStats.Scans, LoadScan{
		Prefix: prefix, Keys: len(pairs), Bytes: bytes, Elapsed: time.Since(started),
	})
	return pairs, nil
}

// getRecord reads one record by identity in one scope.
func (d *DurableCommit) getRecord(ctx context.Context, scope durable.Scope, key string) ([]byte, bool, error) {
	if d == nil || d.store == nil {
		return nil, false, ErrFactStoreMissing
	}
	record, found, err := d.store.Get(ctx, scope, event.EventID(key))
	if err != nil || !found {
		return nil, found, err
	}
	return append([]byte(nil), record.Body...), true, nil
}

// findRecord reads one record by identity in the preferred scope and, when the
// caller's scope carries no learned preference, walks every exposed scope.
func (d *DurableCommit) findRecord(ctx context.Context, preferred durable.Scope, known bool, key string) ([]byte, bool, error) {
	if known {
		return d.getRecord(ctx, preferred, key)
	}
	for _, scope := range d.scopeList(ctx) {
		body, found, err := d.getRecord(ctx, scope, key)
		if err != nil || found {
			return body, found, err
		}
	}
	return nil, false, nil
}

// learnSourceLocked files the session one task's declaration names, so a later
// read of the task opens that one session. An incomplete address states no
// session a read could address, so it files nothing. The caller holds the lock.
func (d *DurableCommit) learnSourceLocked(taskID event.TaskID, source event.Address) {
	if !source.IsComplete() {
		return
	}
	d.sources[taskID] = source
}

// rememberUnknownLocked files one task whose declaration a repair scan found none
// of, so a reader that names it again pays no second scan. The memory is bounded:
// past unknownSourceLimit the oldest entry leaves, so a process naming unbounded
// unknown identities keeps a fixed-size record instead of a growing one. The
// caller holds the lock.
func (d *DurableCommit) rememberUnknownLocked(taskID event.TaskID) {
	if _, held := d.unknown[taskID]; held {
		return
	}
	if len(d.unknownOrder) >= unknownSourceLimit {
		oldest := d.unknownOrder[0]
		d.unknownOrder = d.unknownOrder[1:]
		delete(d.unknown, oldest)
	}
	d.unknown[taskID] = struct{}{}
	d.unknownOrder = append(d.unknownOrder, taskID)
}

// forgetUnknownLocked drops the negative answer of one task, which a declaration
// of that task makes stale: the task the scan found no declaration of holds one
// now. The caller holds the lock.
func (d *DurableCommit) forgetUnknownLocked(taskID event.TaskID) {
	if _, held := d.unknown[taskID]; !held {
		return
	}
	delete(d.unknown, taskID)
	kept := d.unknownOrder[:0]
	for _, remembered := range d.unknownOrder {
		if remembered != taskID {
			kept = append(kept, remembered)
		}
	}
	d.unknownOrder = kept
}

// load folds every record the log already holds back into DurableCommit's
// tables.
// A committed notification is loaded owed and pending again unless the log holds
// the receipt of its logical consumption: the storage layer records no
// acceptance, so only the target's explicit acceptance moves one and an
// unconfirmed delivery is replayed rather than trusted, while a consumption the
// log confirms is never owed a second time.
func (d *DurableCommit) load(ctx context.Context) error {
	specs, err := d.scan(ctx, specPrefix)
	if err != nil {
		return err
	}
	for key, body := range specs {
		var spec task.Spec
		if err := json.Unmarshal(body, &spec); err != nil {
			return err
		}
		taskID := event.TaskID(key[len(specPrefix):])
		d.specs[taskID] = spec
		d.learnSourceLocked(taskID, spec.Source)
	}
	receipts, err := d.scan(ctx, consumePrefix)
	if err != nil {
		return err
	}
	for _, body := range receipts {
		var receipt consumeRecord
		if err := json.Unmarshal(body, &receipt); err != nil {
			return err
		}
		notice := noticeKey{task: receipt.TaskID, round: receipt.Round,
			kind: receipt.Kind, seq: receipt.Seq}
		d.consumed[notice] = receipt.Event
		d.holdReceiptLocked(notice)
	}
	attempts, err := d.scan(ctx, attemptPrefix)
	if err != nil {
		return err
	}
	for _, body := range attempts {
		var record attemptRecord
		if err := json.Unmarshal(body, &record); err != nil {
			return err
		}
		notice := noticeKey{task: record.TaskID, round: record.Round,
			kind: record.Kind, seq: record.Seq}
		d.attempts[notice] = record.Attempt
		d.holdReceiptLocked(notice)
	}
	rejections, err := d.scan(ctx, rejectPrefix)
	if err != nil {
		return err
	}
	for _, body := range rejections {
		var rejection Rejection
		if err := json.Unmarshal(body, &rejection); err != nil {
			return err
		}
		notice := noticeKeyOf(rejection.Notice)
		d.rejected[notice] = rejection
		d.holdReceiptLocked(notice)
	}
	facts, err := d.scan(ctx, factPrefix)
	if err != nil {
		return err
	}
	byTask := map[event.TaskID][]task.CommitRecord{}
	for _, body := range facts {
		record, err := task.DecodeTaskRecord(body)
		if err != nil {
			return err
		}
		byTask[record.Fact.TaskID] = append(byTask[record.Fact.TaskID], record.Fact)
	}
	for _, records := range byTask {
		sort.Slice(records, func(i, j int) bool {
			return records[i].ExpectedRevision < records[j].ExpectedRevision
		})
		for _, record := range records {
			d.applyRecordLocked(record)
		}
	}
	return nil
}

// applyRecordLocked folds one committed record into the tables a recovery reads:
// the fact chain of its task, the mutation identity it may be repeated under, the
// revision its successor expects and the notifications it opened beside the ones
// a receipt already closed.
//
// One record is applied here whichever path read it — a runtime commit, a
// checkpoint that covered the record, and the tail a boot replays past that
// checkpoint — so the account a restart restores is the account the process
// committed, never a second derivation of it. A record of a mutation identity the
// tables already hold applies nothing: a checkpoint that states it beside the tail
// that repeats it seats the record once. The caller holds the lock.
func (d *DurableCommit) applyRecordLocked(record task.CommitRecord) {
	key := mutationKey{task: record.TaskID, mutation: record.MutationID}
	if _, held := d.mutations[key]; held {
		return
	}
	d.facts[record.TaskID] = append(d.facts[record.TaskID], record)
	d.mutations[key] = record
	if revision := record.ExpectedRevision + 1; revision > d.revisions[record.TaskID] {
		d.revisions[record.TaskID] = revision
	}
	d.oweLocked(record)
}

// settledLocked reports whether one notification identity is already answered: a
// consumption receipt or a refusal is that notification's consumption result, so
// neither leaves a delivery obligation open. The caller holds the lock.
func (d *DurableCommit) settledLocked(notice noticeKey) bool {
	if _, consumed := d.consumed[notice]; consumed {
		return true
	}
	_, rejected := d.rejected[notice]
	return rejected
}

// holdReceiptLocked files one receipt identity under the task it answers. Every
// write of the three receipt families goes through it, so a task holds a receipt
// of the account exactly when ReceiptsOf answers it. The caller holds the lock.
func (d *DurableCommit) holdReceiptLocked(notice noticeKey) {
	held, known := d.receiptsByTask[notice.task]
	if !known {
		held = map[noticeKey]struct{}{}
		d.receiptsByTask[notice.task] = held
	}
	held[notice] = struct{}{}
}

// oweLocked opens the delivery obligations one committed record carries: every
// notification of its outbox no receipt and no refusal has already closed. The
// runtime commit and the recovery seat of the same record both fold it through
// here, so one account answers one owed set whichever path built it — a record
// committing a notification the account already settled re-owes nothing. The
// caller holds the lock.
func (d *DurableCommit) oweLocked(record task.CommitRecord) {
	for _, envelope := range record.Outbox {
		notice := noticeKeyOf(envelope.Notice)
		if d.settledLocked(notice) {
			continue
		}
		d.owed[notice] = task.OutboxNotice{Notice: envelope, Delivery: task.DeliveryPending}
	}
}

// settled reports whether the account already answered one notification: the consumption receipt or the refusal the log holds for it.
//   - a restore reads the account through it, so a payload stating a notice the account settled past the cut opens no delivery for it
//   - a notification whose task this account never seated is answered by the notice's own receipt keys, because a task that finished before the cut states no checkpoint entry and names no tail key
//   - its chain stays on the log and the account holds no identity of it until a reader names it: asking the tables alone answers "not settled" for a consumption the log confirms
//   - so the restore owes that notification one more delivery beside the answer it already landed
//   - the read is the two keys of the one notice identity, a receipt read per notification the restore states and never a scan of the families
//   - it files nothing, so the account still answers only what its own sources seated
//   - a read of those keys the storage could not complete is reported by name rather than answered as no receipt
//   - a consumption the reader could not reach is not a notification still owed, and a restore that opened it again would deliver work the account already settled
func (d *DurableCommit) settled(ctx context.Context, notice task.Notice) (bool, error) {
	if d == nil {
		return false, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	key := noticeKeyOf(notice)
	if d.settledLocked(key) {
		return true, nil
	}
	if !d.unseatedTaskLocked(notice) {
		return false, nil
	}
	scope, known := d.receiptScopeLocked(notice)
	if _, held, err := d.readReceiptLocked(ctx, notice, consumeKey(notice), scope, known); err != nil {
		return false, err
	} else if held {
		return true, nil
	}
	_, held, err := d.readReceiptLocked(ctx, notice, rejectKey(notice), scope, known)
	return held, err
}

// receiptScopeLocked answers the range one notification's receipt was written in:
// the source session the account learned for its task, and the whole log for a
// task whose source the account never learned — a task that finished before the
// cut states no entry, so the account holds no source of it and the point read of
// the one receipt key answers from the range that holds it. The read never scans:
// a receipt of a task the account names is one point read, whatever range states
// it. The caller holds the lock.
func (d *DurableCommit) receiptScopeLocked(notice task.Notice) (durable.Scope, bool) {
	if source, learned := d.sources[notice.TaskID]; learned {
		return durable.Session(source), true
	}
	return durable.Framework(), false
}

// Seat reads the account this commit holds from the tasks one checkpoint states
// beside the records the storage committed past that cut, and states it without
// scanning the durable prefixes of a history those tasks already settled.
//
//   - The covered part is seated from the entries themselves: the admission material, the mutation identities a repeat resolves against, the revision the next record expects and the consumption receipts, attempts and refusals the task holds, so a task a checkpoint states costs no durable key of any family and the load does not grow with the tasks the storage already settled. A task that finished before the cut states no entry, so the account holds no identity of it until a reader names it.
//   - The increment is what the storage committed past the cut for the tasks the entries name: beside a tail that names keys, each stated task is read by its own identity from the session its declaration names, so a link that landed past the cut folds without reading the chain the entry covers. `tail` is what the storage committed past the cut — the keys the framework index and the facts of younger tasks landed under — and each task it names is read by its own identity in the session the index files it under. A tail that names no key states that nothing landed past the cut, so the entries cost no read at all.
//   - The read is per session and never per store: an entry states the session its admission named, and the framework index answers the session of a task only the tail named, so one task costs the session it belongs to and the sessions beside it are opened by no read here. A tail task whose index the storage holds none of is resolved by the named repair scan, which is the read that pays the sessions it opens.
//   - `tail` beside no cut is nil, and nil is not the empty set, because nil is a storage that states no cut at all: the account then reads the whole log, which is the boot with no cut to read from. An entry that states no receipt family is read back from its chain the same way, because a checkpoint written before those families existed cannot state the account of one — reading its missing keys as "no receipt" would owe every consumption it completed a second time.
//   - A repeated Seat merges into the account the earlier one seated instead of replacing it: two session checkpoints each state the tasks of their own chain, so the second seat adds its tasks beside the first. A repeated seat of one cut states every task once, because a task identity is stated by the entry and by the record that repeats it.
func (d *DurableCommit) Seat(ctx context.Context, stated []byte, tail map[string]struct{}) error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(stated) == 0 || tail == nil {
		if d.seated {
			return nil
		}
		if err := d.load(ctx); err != nil {
			durableError("tagent: durable commit load failed err=%v", err)
			return err
		}
		d.seated = true
		return nil
	}
	var wire task.RegistryCheckpoint
	if err := json.Unmarshal(stated, &wire); err != nil {
		return fmt.Errorf("%w: the checkpoint states no readable task account: %w", ErrSeatRefused, err)
	}
	young := tailTaskIDs(tail)
	for _, entry := range wire.Tasks {
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.Consumed == nil || entry.Attempts == nil || entry.Rejected == nil {
			durableWarn("tagent: durable seat found a task slice that states no settle account task=%s reading its chain instead", entry.TaskID)
			d.learnSourceLocked(entry.TaskID, entry.Spec.Source)
			young[entry.TaskID] = struct{}{}
			continue
		}
		if err := d.seatTaskLocked(entry); err != nil {
			return err
		}
		d.learnSourceLocked(entry.TaskID, entry.Spec.Source)
		if err := d.readIncrementLocked(ctx, entry, len(tail) > 0); err != nil {
			return err
		}
	}
	for _, taskID := range sortedTaskIDs(young) {
		if err := d.readTaskLocked(ctx, taskID); err != nil {
			return err
		}
	}
	d.seated = true
	return nil
}

// readIncrementLocked folds the links one stated task committed past the cut: the
// entry covers the chain up to the revision it states, and the facts the storage
// committed after that revision are read by the task's own identity from the
// session its declaration names. A tail that names no key states that nothing
// landed past the cut, so the entry costs no read; a tail that names keys costs
// the one chain of the task the entry states. The read is the task's own families,
// never the session's history beside them. The caller holds the lock.
func (d *DurableCommit) readIncrementLocked(ctx context.Context, entry task.StatedTask, landed bool) error {
	if !landed {
		return nil
	}
	taskID := entry.TaskID
	source, held, err := d.sourceOfLocked(ctx, taskID)
	if err != nil {
		return err
	}
	if !held {
		if !entry.Spec.Source.IsComplete() {
			return fmt.Errorf("%w: the entry states the task %s and the tail names work past its cut, but the entry names no complete source session",
				ErrSpecSourceMissing, taskID)
		}
		source = entry.Spec.Source
	}
	_, err = d.readSessionTaskLocked(ctx, source, taskID)
	return err
}

// seatTaskLocked seats one task a checkpoint states: its admission material, its
// settle account beside it, and the records it committed. A receipt the entry
// files under another task than the one it answers, and a record of another task,
// refuse the seat by name: an account seated with a silently dropped receipt owes
// the notification it closed a second delivery. The account holds the identity
// whether or not the entry carried a record, so a task the checkpoint states is
// answered by this account and never read by identity as one it never seated. The
// caller holds the lock.
func (d *DurableCommit) seatTaskLocked(entry task.StatedTask) error {
	taskID := entry.TaskID
	if taskID == "" {
		return fmt.Errorf("%w: an entry states no task identity", ErrSeatRefused)
	}
	if entry.Revision < 0 {
		return fmt.Errorf("%w: the task %s is stated at revision %d", ErrSeatRefused, taskID, entry.Revision)
	}
	d.specs[taskID] = entry.Spec
	d.learnSourceLocked(taskID, entry.Spec.Source)
	if entry.Revision > d.revisions[taskID] {
		d.revisions[taskID] = entry.Revision
	}
	for _, consumed := range entry.Consumed {
		if consumed.Notice.TaskID != taskID {
			return fmt.Errorf("%w: the task %s states a consumption receipt of the task %s",
				ErrSeatRefused, taskID, consumed.Notice.TaskID)
		}
		notice := noticeKeyOf(consumed.Notice)
		d.consumed[notice] = consumed.Event
		d.holdReceiptLocked(notice)
	}
	for _, attempt := range entry.Attempts {
		if attempt.Notice.TaskID != taskID {
			return fmt.Errorf("%w: the task %s states an attempt of the task %s",
				ErrSeatRefused, taskID, attempt.Notice.TaskID)
		}
		notice := noticeKeyOf(attempt.Notice)
		d.attempts[notice] = SettleAttempt{Terminal: attempt.Terminal}
		d.holdReceiptLocked(notice)
	}
	for _, refusal := range entry.Rejected {
		if refusal.Notice.TaskID != taskID {
			return fmt.Errorf("%w: the task %s states a refusal of the task %s",
				ErrSeatRefused, taskID, refusal.Notice.TaskID)
		}
		notice := noticeKeyOf(refusal.Notice)
		d.rejected[notice] = Rejection{
			Notice: refusal.Notice, Target: refusal.Target, Instance: refusal.Instance,
			Reason: refusal.Reason, At: refusal.At,
		}
		d.holdReceiptLocked(notice)
	}
	records := make([]task.CommitRecord, len(entry.Mutations))
	copy(records, entry.Mutations)
	sort.SliceStable(records, func(i, j int) bool {
		if records[i].ExpectedRevision != records[j].ExpectedRevision {
			return records[i].ExpectedRevision < records[j].ExpectedRevision
		}
		return records[i].MutationID < records[j].MutationID
	})
	for _, record := range records {
		if record.TaskID != taskID {
			return fmt.Errorf("%w: the task %s states the record %s of the task %s",
				ErrSeatRefused, taskID, record.MutationID, record.TaskID)
		}
		if record.MutationID == "" {
			return fmt.Errorf("%w: the task %s states a record of no mutation identity", ErrSeatRefused, taskID)
		}
		d.applyRecordLocked(record)
	}
	if _, held := d.facts[taskID]; !held {
		d.facts[taskID] = nil
	}
	return nil
}

// readTaskLocked reads one task by its own identity: the source session the
// framework index files it under, and inside that session the admission key, the
// fact prefix of that task and the three receipt prefixes of its notifications. It
// is the read a chain younger than the cut costs, and it is recorded in the load
// stats beside every other read this commit pays.
//
//   - The session is the one the index names, never every session the store holds: a task whose entry the index holds is read from that one session alone, which is what keeps the read of one task independent of the sessions beside it.
//   - An index the store holds none of, and one that names a session stating nothing of the task, is repaired by one named scan of the declaration family: the scan is triggered by the miss, reported by name, and writes the entry back only beside the declaration it found, which stays the authority.
//   - A task no session declares states no source: its chain, if any, lives in the framework range, which is where the facts of a task whose admission material this account never held land. That read is the task's own families in the one framework range.
//   - A task the repair confirmed the store declares nowhere answers no chain and is remembered as unknown, so a reader naming it again pays no second scan.
//
// The caller holds the lock.
func (d *DurableCommit) readTaskLocked(ctx context.Context, taskID event.TaskID) error {
	source, held, err := d.sourceOfLocked(ctx, taskID)
	if err != nil {
		return err
	}
	if !held {
		return d.readFrameworkTaskLocked(ctx, taskID)
	}
	found, err := d.readSessionTaskLocked(ctx, source, taskID)
	if err != nil {
		return err
	}
	if found {
		return nil
	}
	repaired, held, err := d.repairSourceLocked(ctx, taskID)
	if err != nil {
		return err
	}
	if !held || repaired == source {
		return nil
	}
	_, err = d.readSessionTaskLocked(ctx, repaired, taskID)
	return err
}

// sourceOfLocked answers the session one task's declaration names: the one this
// process learned first, then the one the framework index files the task under,
// and otherwise the one a repair scan finds the declaration in. A task the repair
// confirmed declares nowhere answers no source, which the caller reads as a chain
// the framework range may hold. The caller holds the lock.
func (d *DurableCommit) sourceOfLocked(ctx context.Context, taskID event.TaskID) (event.Address, bool, error) {
	if source, held := d.sources[taskID]; held {
		return source, true, nil
	}
	if source, held, err := d.indexedSourceLocked(ctx, taskID); err != nil {
		return event.Address{}, false, err
	} else if held {
		d.learnSourceLocked(taskID, source)
		return source, true, nil
	}
	if _, unknown := d.unknown[taskID]; unknown {
		return event.Address{}, false, nil
	}
	return d.repairSourceLocked(ctx, taskID)
}

// indexedSourceLocked reads the framework index entry of one task, and reports
// whether the index holds one at all: one point read of one key in the framework
// range, never a scan of the family. An entry the storage holds and no reader
// decodes is reported by name, because the source it would name is the one the
// read needs and a decode failure folded into "no entry" would turn a damaged
// cache into a repair scan on every read. The caller holds the lock.
func (d *DurableCommit) indexedSourceLocked(ctx context.Context, taskID event.TaskID) (event.Address, bool, error) {
	value, held, err := d.getRecord(ctx, durable.Framework(), sourcePrefix+string(taskID))
	if err != nil {
		durableError("tagent: durable task source read failed task=%s err=%v", taskID, err)
		return event.Address{}, false, err
	}
	if !held {
		return event.Address{}, false, nil
	}
	var source event.Address
	if err := json.Unmarshal(value, &source); err != nil {
		return event.Address{}, false, fmt.Errorf("tagent: decode the source index entry of task %s: %w", taskID, err)
	}
	if !source.IsComplete() {
		return event.Address{}, false, fmt.Errorf("tagent: the source index entry of task %s names no complete session", taskID)
	}
	return source, true, nil
}

// repairSourceLocked answers the session the declaration of one task is found in,
// and writes the index entry back beside it: the declaration in the session is the
// authority and the index is the cache, so the scan runs only where the index left
// a miss, names the task it repairs, pays the declaration families of the store,
// and files an entry only for a declaration the session it names really holds. A
// task the scan finds no declaration of is remembered as unknown instead of filed
// under a guessed session, and a declaration the session it names does not hold is
// refused by name rather than cached: an entry filed from a declaration of another
// range would answer every later read with a session that states nothing of the
// task. The caller holds the lock.
//   - The declaration is the authority and the entry is the cache: a failed write-back costs the next read one repair scan and loses no task
func (d *DurableCommit) repairSourceLocked(ctx context.Context, taskID event.TaskID) (event.Address, bool, error) {
	declarations, err := d.scanAll(ctx, specPrefix+string(taskID))
	if err != nil {
		return event.Address{}, false, err
	}
	body, held := declarations[specPrefix+string(taskID)]
	if !held {
		durableWarn("tagent: the task source index holds no entry for task=%s and no session declares it, answering the task as unknown", taskID)
		d.rememberUnknownLocked(taskID)
		return event.Address{}, false, nil
	}
	var spec task.Spec
	if err := json.Unmarshal(body, &spec); err != nil {
		return event.Address{}, false, fmt.Errorf("tagent: decode the declaration of task %s found by the repair scan: %w", taskID, err)
	}
	if !spec.Source.IsComplete() {
		durableWarn("tagent: the declaration of task=%s the repair scan found names no complete source session", taskID)
		d.rememberUnknownLocked(taskID)
		return event.Address{}, false, nil
	}
	inSource, err := d.scanScope(ctx, durable.Session(spec.Source), specPrefix+string(taskID))
	if err != nil {
		return event.Address{}, false, err
	}
	if stated, held := inSource[specPrefix+string(taskID)]; !held || !bytes.Equal(stated, body) {
		durableError("tagent: the declaration of task=%s found by the repair scan is not the one its named session %s holds", taskID, spec.Source)
		return event.Address{}, false, fmt.Errorf("tagent: the declaration of task %s the repair scan found is not the one its source session %s holds",
			taskID, spec.Source)
	}
	d.learnSourceLocked(taskID, spec.Source)
	if err := d.writeIndexLocked(ctx, taskID, spec.Source); err != nil {
		durableWarn("tagent: the repaired task source index entry did not land task=%s err=%v", taskID, err)
	}
	return spec.Source, true, nil
}

// writeIndexLocked files one task under the session its declaration names, in a
// batch of its own in the framework range: the declaration this entry caches has
// already landed and synced in its session, so a failure here leaves the index
// missing and never a task mapped to a session no declaration names. The caller
// holds the lock.
func (d *DurableCommit) writeIndexLocked(ctx context.Context, taskID event.TaskID, source event.Address) error {
	body, err := json.Marshal(source)
	if err != nil {
		return err
	}
	return d.appendRecord(ctx, durable.Framework(), sourcePrefix+string(taskID), body)
}

// readSessionTaskLocked reads one task's own families inside one session, and
// reports whether that session states the task at all. A source that names no
// complete session states no such session, so the read answers nothing. The caller
// holds the lock.
func (d *DurableCommit) readSessionTaskLocked(ctx context.Context, source event.Address, taskID event.TaskID) (bool, error) {
	if !source.IsComplete() {
		return false, nil
	}
	return d.readTaskFamiliesLocked(ctx, durable.Session(source), taskID)
}

// readTaskFamiliesLocked reads one task's own families through one face: the
// admission key, the fact prefix of the task and the three receipt prefixes of its
// notifications. The read is the task's chain and never the history of the range
// beside it. The caller holds the lock.
func (d *DurableCommit) readTaskFamiliesLocked(ctx context.Context, scope durable.Scope, taskID event.TaskID) (bool, error) {
	specs, err := d.scanScope(ctx, scope, specPrefix+string(taskID))
	if err != nil {
		return false, err
	}
	body, stated := specs[specPrefix+string(taskID)]
	if stated {
		var spec task.Spec
		if err := json.Unmarshal(body, &spec); err != nil {
			return false, err
		}
		if _, seated := d.specs[taskID]; !seated {
			d.specs[taskID] = spec
		}
		d.learnSourceLocked(taskID, spec.Source)
	}
	receipts, err := d.scanScope(ctx, scope, consumePrefix+string(taskID)+"\x00")
	if err != nil {
		return false, err
	}
	for _, body := range receipts {
		var receipt consumeRecord
		if err := json.Unmarshal(body, &receipt); err != nil {
			return false, err
		}
		notice := noticeKey{task: receipt.TaskID, round: receipt.Round,
			kind: receipt.Kind, seq: receipt.Seq}
		d.consumed[notice] = receipt.Event
		d.holdReceiptLocked(notice)
	}
	attempts, err := d.scanScope(ctx, scope, attemptPrefix+string(taskID)+"\x00")
	if err != nil {
		return false, err
	}
	for _, body := range attempts {
		var record attemptRecord
		if err := json.Unmarshal(body, &record); err != nil {
			return false, err
		}
		notice := noticeKey{task: record.TaskID, round: record.Round,
			kind: record.Kind, seq: record.Seq}
		d.attempts[notice] = record.Attempt
		d.holdReceiptLocked(notice)
	}
	rejections, err := d.scanScope(ctx, scope, rejectPrefix+string(taskID)+"\x00")
	if err != nil {
		return false, err
	}
	for _, body := range rejections {
		var rejection Rejection
		if err := json.Unmarshal(body, &rejection); err != nil {
			return false, err
		}
		notice := noticeKeyOf(rejection.Notice)
		d.rejected[notice] = rejection
		d.holdReceiptLocked(notice)
	}
	facts, err := d.scanScope(ctx, scope, factPrefix+string(taskID)+"\x00")
	if err != nil {
		return false, err
	}
	records := make([]task.CommitRecord, 0, len(facts))
	for _, body := range facts {
		record, err := task.DecodeTaskRecord(body)
		if err != nil {
			return false, err
		}
		records = append(records, record.Fact)
	}
	sort.SliceStable(records, func(i, j int) bool {
		return records[i].ExpectedRevision < records[j].ExpectedRevision
	})
	for _, record := range records {
		d.applyRecordLocked(record)
	}
	return stated || len(records) > 0 || len(receipts) > 0 || len(attempts) > 0 || len(rejections) > 0, nil
}

// readFrameworkTaskLocked reads one task's own families in the framework range,
// where a chain that carries no admission material landed: the account holds no
// declaration naming a session for it, so the task's own facts are the work this
// range states. A task that range states nothing of answers no chain and is
// remembered as unknown, so a reader naming it again pays no second read. The
// caller holds the lock.
func (d *DurableCommit) readFrameworkTaskLocked(ctx context.Context, taskID event.TaskID) error {
	found, err := d.readTaskFamiliesLocked(ctx, durable.Framework(), taskID)
	if err != nil {
		return err
	}
	if !found {
		d.rememberUnknownLocked(taskID)
	}
	return nil
}

// tailTaskIDs answers the tasks the tail keys belong to: the identities a
// storage names past its cut, one per key of the five durable families and of the
// derived source index. The index key names its task for the same reason the fact
// keys do — a declaration that landed past the cut files one — so a task
// registered after the cut is named by the index entry the registration wrote, and
// the seat resolves its session from that entry instead of walking the sessions.
// A key of no task family names no task, because a tail is read for the work it
// carries and never as a source of task identities.
func tailTaskIDs(tail map[string]struct{}) map[event.TaskID]struct{} {
	ids := make(map[event.TaskID]struct{}, len(tail))
	for key := range tail {
		if rest, held := strings.CutPrefix(key, specPrefix); held {
			ids[event.TaskID(rest)] = struct{}{}
			continue
		}
		if rest, held := strings.CutPrefix(key, sourcePrefix); held {
			ids[event.TaskID(rest)] = struct{}{}
			continue
		}
		for _, prefix := range []string{factPrefix, consumePrefix, attemptPrefix, rejectPrefix} {
			rest, held := strings.CutPrefix(key, prefix)
			if !held {
				continue
			}
			if at := strings.Index(rest, "\x00"); at > 0 {
				ids[event.TaskID(rest[:at])] = struct{}{}
			}
			break
		}
	}
	return ids
}

// sortedTaskIDs answers the identities of one set in a stable order, so a seat
// reads the same tail in the same order whatever the map walked.
func sortedTaskIDs(ids map[event.TaskID]struct{}) []event.TaskID {
	out := make([]event.TaskID, 0, len(ids))
	for id := range ids {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// scan reads one prefix across every scope and records its cost into the
// load stats.
func (d *DurableCommit) scan(ctx context.Context, prefix string) (map[string][]byte, error) {
	return d.scanAll(ctx, prefix)
}

// attemptRecord is the durable form of one attempt: the four-part notice
// identity it belongs to beside the terminal the driven turn ended on.
type attemptRecord struct {
	TaskID  event.TaskID    `json:"task_id"`
	Round   int64           `json:"round"`
	Kind    task.NoticeKind `json:"kind"`
	Seq     int64           `json:"seq"`
	Attempt SettleAttempt   `json:"attempt"`
}

// recordAttempt stores the attempt of one notification's follow-up turn behind
// the sync barrier, so a DurableCommit opened over the same log reads the terminal the
// stopped process's turn ended on. The record is keyed by the notice's
// four-part identity and a repeated record of the same content stages no second
// pair. A barrier that did not complete reports the write failure and confirms
// nothing, so the caller never reports an attempt the log does not hold.
func (d *DurableCommit) recordAttempt(ctx context.Context, notice task.Notice, attempt SettleAttempt) error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if notice.TaskID == "" {
		return ErrNoticeIdentityMissing
	}
	key := noticeKeyOf(notice)
	if held, done := d.attempts[key]; done && held == attempt {
		return nil
	}
	body, err := json.Marshal(attemptRecord{TaskID: notice.TaskID, Round: notice.Round,
		Kind: notice.Kind, Seq: notice.Seq, Attempt: attempt})
	if err != nil {
		durableError("tagent: durable attempt encode failed task=%s notice=%s err=%v",
			notice.TaskID, notice.FactKey(), err)
		return err
	}
	if err := d.appendRecord(ctx, d.taskScope(notice.TaskID), attemptKey(notice), body); err != nil {
		durableError("tagent: durable attempt write failed task=%s notice=%s err=%v",
			notice.TaskID, notice.FactKey(), err)
		return err
	}
	d.attempts[key] = attempt
	d.holdReceiptLocked(key)
	return nil
}

// attemptOf reports the attempt record of one notification, and whether the
// commit holds one at all: no record means no turn ever started for the
// notification, and a record beside an empty terminal means the turn started
// and has not reported a terminal yet.
//
// A notification whose task this account never seated is read back by its own
// attempt key, for the reason settled reads the receipt keys: the turn a stopped
// process drove landed on the log beside a task that finished before the cut, and
// the attempt is the fence a restart closes that entry beside instead of driving
// the notification a second time. A record the read could not reach — a refused
// scan, bytes no reader decodes — is reported by name instead of answered as no
// attempt: the pump records a second attempt and drives the turn again on that
// answer, and one notification may start one turn however often a process reads
// the account.
func (d *DurableCommit) attemptOf(ctx context.Context, notice task.Notice) (SettleAttempt, bool, error) {
	if d == nil {
		return SettleAttempt{}, false, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	key := noticeKeyOf(notice)
	if attempt, held := d.attempts[key]; held {
		return attempt, true, nil
	}
	if !d.unseatedTaskLocked(notice) {
		return SettleAttempt{}, false, nil
	}
	scope, known := d.receiptScopeLocked(notice)
	body, held, err := d.readReceiptLocked(ctx, notice, attemptKey(notice), scope, known)
	if err != nil || !held {
		return SettleAttempt{}, false, err
	}
	var record attemptRecord
	if err := json.Unmarshal(body, &record); err != nil {
		durableError("tagent: durable attempt read failed task=%s notice=%s err=%v",
			notice.TaskID, notice.FactKey(), err)
		return SettleAttempt{}, false, fmt.Errorf("tagent: read the attempt record of task %s notice %s: %w",
			notice.TaskID, notice.FactKey(), err)
	}
	return record.Attempt, true, nil
}

// unseatedTaskLocked reports whether one notification belongs to a task this
// account holds no record of, which is the task a receipt read answers for: a task
// a checkpoint entry or a tail key named is seated here — with the empty fact list
// when it committed none — beside all three receipt families of its chain, so the
// tables answer for it and a read of its keys would pay for an answer they hold.
// A notification of no task is answered by no record, because the identity a
// receipt is filed under begins with the task it belongs to. The caller holds the
// lock.
func (d *DurableCommit) unseatedTaskLocked(notice task.Notice) bool {
	if d.store == nil || notice.TaskID == "" {
		return false
	}
	_, held := d.facts[notice.TaskID]
	return !held
}

// readReceiptLocked reads one durable record back by its own key, and reports
// whether the store holds it. A preferred scope that the account learned is
// read alone; a notice whose task source the account never learned is read
// across the exposed scopes. A failed read reports the failure by name and
// answers no record, so a read error never reads as an absent receipt.
func (d *DurableCommit) readReceiptLocked(ctx context.Context, notice task.Notice, key string, scope durable.Scope, known bool) ([]byte, bool, error) {
	body, held, err := d.findRecord(ctx, scope, known, key)
	if err != nil {
		durableError("tagent: durable receipt read failed task=%s notice=%s err=%v",
			notice.TaskID, notice.FactKey(), err)
		return nil, false, err
	}
	return body, held, nil
}

// recordConsumption stores the receipt of one completed logical consumption
// behind the sync barrier, so a DurableCommit opened over the same log reads that
// notice as consumed and owes it no delivery. The receipt is keyed by the
// notice's four-part identity: a repeated receipt of the same identity stages no
// second pair and reports success. A receipt whose barrier did not complete
// reports the write failure and confirms nothing, so the caller keeps the
// notice owed rather than closing it on an unconfirmed write.
func (d *DurableCommit) recordConsumption(ctx context.Context, notice task.Notice) error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if notice.TaskID == "" {
		return ErrNoticeIdentityMissing
	}
	key := noticeKeyOf(notice)
	if _, done := d.consumed[key]; done {
		return nil
	}
	body, err := json.Marshal(consumeRecord{TaskID: notice.TaskID, Round: notice.Round,
		Kind: notice.Kind, Seq: notice.Seq, Event: notice.Event})
	if err != nil {
		durableError("tagent: durable consumption encode failed task=%s notice=%s err=%v",
			notice.TaskID, notice.FactKey(), err)
		return err
	}
	if err := d.appendRecord(ctx, d.taskScope(notice.TaskID), consumeKey(notice), body); err != nil {
		durableError("tagent: durable consumption write failed task=%s notice=%s result=unconsumed err=%v",
			notice.TaskID, notice.FactKey(), err)
		return err
	}
	d.consumed[key] = notice.Event
	d.holdReceiptLocked(key)
	delete(d.owed, key)
	return nil
}

// recordRejection stores the feedback fact of one notification a target refused
// behind the sync barrier, so a DurableCommit opened over the same log reads that
// refusal and owes the notification no delivery a second time. The refusal is
// keyed by the notice's four-part identity: a repeated refusal of the same
// identity stages no second fact and reports success. A barrier that did not
// complete reports the write failure and confirms nothing, so the caller keeps
// the notification owed rather than closing it on an unconfirmed write.
func (d *DurableCommit) recordRejection(ctx context.Context, rejection Rejection) error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	notice := rejection.Notice
	if notice.TaskID == "" {
		return ErrNoticeIdentityMissing
	}
	key := noticeKeyOf(notice)
	if _, done := d.rejected[key]; done {
		return nil
	}
	body, err := json.Marshal(rejection)
	if err != nil {
		durableError("tagent: durable refusal encode failed task=%s notice=%s err=%v",
			notice.TaskID, notice.FactKey(), err)
		return err
	}
	if err := d.appendRecord(ctx, d.taskScope(notice.TaskID), rejectKey(notice), body); err != nil {
		durableError("tagent: durable refusal write failed task=%s notice=%s result=owed err=%v",
			notice.TaskID, notice.FactKey(), err)
		return err
	}
	d.rejected[key] = rejection
	d.holdReceiptLocked(key)
	delete(d.owed, key)
	return nil
}

// refusalOf reports the refusal one notification carries, and whether the log
// holds one at all: a notification with no refusal is still owed its delivery.
func (d *DurableCommit) refusalOf(notice task.Notice) (Rejection, bool) {
	if d == nil {
		return Rejection{}, false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	rejection, held := d.rejected[noticeKeyOf(notice)]
	return rejection, held
}

// refusals reports every refusal the commit holds, in the stable task, round,
// kind and sequence order of the notifications they answer.
func (d *DurableCommit) refusals() []Rejection {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	refusals := make([]Rejection, 0, len(d.rejected))
	for _, rejection := range d.rejected {
		refusals = append(refusals, rejection)
	}
	sort.Slice(refusals, func(i, j int) bool {
		left, right := refusals[i].Notice, refusals[j].Notice
		if left.TaskID != right.TaskID {
			return left.TaskID < right.TaskID
		}
		if left.Round != right.Round {
			return left.Round < right.Round
		}
		if left.Kind != right.Kind {
			return left.Kind < right.Kind
		}
		return left.Seq < right.Seq
	})
	return refusals
}

// Commit implements the task commit port. A record of a mutation identity the
// commit already stores returns the fact already stored and records no second
// fact — and advances no delivery state: the notifications of the stored fact
// stay owed and pending until their targets explicitly accept them. The same
// identity beside other content is refused by name, as is a record expecting
// another revision. The record opens a delivery obligation for each notification
// of its outbox no consumption receipt and no refusal has already closed, which
// is the obligation a recovery seat of the same record opens, so one account
// answers one owed set whichever path built it. A record is staged behind the
// sync barrier before the commit reports it committed, so a barrier that fails
// reports an uncertain outcome instead of a durable success.
func (d *DurableCommit) Commit(ctx context.Context, record task.CommitRecord) (task.CommitResult, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if record.MutationID == "" {
		return task.CommitNotCommitted, task.ErrMutationMissing
	}
	key := mutationKey{task: record.TaskID, mutation: record.MutationID}
	if prior, ok := d.mutations[key]; ok {
		if !sameRecord(prior, record) {
			return task.CommitNotCommitted, task.ErrMutationConflict
		}
		return task.CommitCommitted, nil
	}
	if d.uncertain != nil && d.uncertain(record) {
		return task.CommitUncertain, nil
	}
	if current := d.revisions[record.TaskID]; current != record.ExpectedRevision {
		return task.CommitNotCommitted, task.ErrRevisionConflict
	}
	body, err := task.EncodeTaskRecord(task.TaskRecord{Spec: d.specs[record.TaskID], Fact: record})
	if err != nil {
		durableError("tagent: durable commit encode failed task=%s mutation=%s err=%v", record.TaskID, record.MutationID, err)
		return task.CommitNotCommitted, err
	}
	if err := d.appendRecord(ctx, d.taskScope(record.TaskID), factKey(record.TaskID, record.MutationID), body); err != nil {
		durableError("tagent: durable commit write failed task=%s mutation=%s result=uncommitted err=%v",
			record.TaskID, record.MutationID, err)
		return task.CommitNotCommitted, err
	}
	d.revisions[record.TaskID] = record.ExpectedRevision + 1
	d.facts[record.TaskID] = append(d.facts[record.TaskID], record)
	d.mutations[key] = record
	d.oweLocked(record)
	return task.CommitCommitted, nil
}

// Declare stores the admission material of one task — the task_spawned record —
// beside the commit facts of the same log, so a restore rebuilds the task from
// material the chain already carries. The trigger-source stamp of the admission
// travels inside that material: a restore reads the stamp the admission
// recorded instead of deriving one again. The declaration is idempotent for the
// same content and refuses to replace stored material with other content. It
// lands in the session the admission names (`Spec.Source`), and an address that
// names only an agent or only a session is refused by name before any key lands.
//
// The declaration is committed in two batches, because two consumers read it from
// two ranges. The first batch stages the declaration in the session it names and
// completes its barrier, so the task the account admits is the fact its source
// session holds. The second stages the derived `taskID → Source` index in the
// framework range and completes a barrier of its own; a failure there leaves the
// declaration in place and only the index missing, because the index is a cache of
// the declaration and the read that needs it repairs it. A failure of the first
// batch reports the undeclared outcome and confirms nothing, so no caller is
// answered a declaration the session does not hold.
//   - The declaration is durable and the index is its cache: the task is admitted, and the read that needs the source repairs the entry
func (d *DurableCommit) Declare(ctx context.Context, taskID event.TaskID, spec task.Spec) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if prior, ok := d.specs[taskID]; ok && prior != spec {
		return ErrSpecConflict
	}
	if !spec.Source.IsComplete() {
		return fmt.Errorf("%w: task %s names agent %q session %q",
			ErrSpecSourceMissing, taskID, spec.Source.AgentID, spec.Source.SessionID)
	}
	body, err := json.Marshal(spec)
	if err != nil {
		durableError("tagent: durable declare encode failed task=%s err=%v", taskID, err)
		return err
	}
	if err := d.appendRecord(ctx, durable.Session(spec.Source), specPrefix+string(taskID), body); err != nil {
		durableError("tagent: durable declare write failed task=%s result=undeclared err=%v", taskID, err)
		return err
	}
	d.specs[taskID] = spec
	d.learnSourceLocked(taskID, spec.Source)
	d.forgetUnknownLocked(taskID)
	if err := d.writeIndexLocked(ctx, taskID, spec.Source); err != nil {
		durableWarn("tagent: the task source index entry did not land task=%s, the next read repairs it err=%v", taskID, err)
	}
	return nil
}

// Accept advances the delivery state of one notification to accepted. This is
// the only advance there is: a commit never moves a delivery, and an idempotent
// commit repeat leaves every notification owed and pending. A notification the
// commit holds no obligation for is refused by name.
func (d *DurableCommit) Accept(ctx context.Context, notice task.Notice) (task.DeliveryAcceptance, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	key := noticeKey{task: notice.TaskID, round: notice.Round, kind: notice.Kind, seq: notice.Seq}
	entry, ok := d.owed[key]
	if !ok {
		return task.DeliveryPending, ErrNoticeNotOwed
	}
	entry.Delivery = task.DeliveryAccepted
	d.owed[key] = entry
	return task.DeliveryAccepted, nil
}

// Facts returns the records the commit stored for one task, in commit order.
func (d *DurableCommit) Facts(taskID event.TaskID) []task.CommitRecord {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]task.CommitRecord(nil), d.facts[taskID]...)
}

// Revision returns the revision the task is at after the records stored for it.
func (d *DurableCommit) Revision(taskID event.TaskID) int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.revisions[taskID]
}

// Outbox returns the notifications one task still owes delivery, each paired
// with its delivery-layer state, ordered by round, kind and sequence.
func (d *DurableCommit) Outbox(taskID event.TaskID) []task.OutboxNotice {
	d.mu.Lock()
	defer d.mu.Unlock()
	var owed []task.OutboxNotice
	for key, entry := range d.owed {
		if key.task == taskID {
			owed = append(owed, entry)
		}
	}
	sort.Slice(owed, func(i, j int) bool {
		left, right := owed[i].Notice.Notice, owed[j].Notice.Notice
		if left.Round != right.Round {
			return left.Round < right.Round
		}
		if left.Kind != right.Kind {
			return left.Kind < right.Kind
		}
		return left.Seq < right.Seq
	})
	return owed
}

// OwedNotices reports every notification the commit still owes delivery on,
// in the stable task, round, kind and sequence order: the open obligations of
// the account, beside which the ones a consumption receipt confirms never
// appear again.
func (d *DurableCommit) OwedNotices() []task.OutboxNotice {
	d.mu.Lock()
	defer d.mu.Unlock()
	owed := make([]task.OutboxNotice, 0, len(d.owed))
	for _, entry := range d.owed {
		owed = append(owed, entry)
	}
	sort.Slice(owed, func(i, j int) bool {
		left, right := owed[i].Notice.Notice, owed[j].Notice.Notice
		if left.TaskID != right.TaskID {
			return left.TaskID < right.TaskID
		}
		if left.Round != right.Round {
			return left.Round < right.Round
		}
		if left.Kind != right.Kind {
			return left.Kind < right.Kind
		}
		return left.Seq < right.Seq
	})
	return owed
}

// TaskIDs returns every task this account holds, in identity order: the tasks a
// checkpoint stated beside the tasks the storage committed past its cut. The set
// is the open work of the account and costs no read of its own, so a boot asks it
// to name the chains it must fold and no chain of a task that finished before the
// cut appears in the answer. The whole history behind that account is
// HistoryTaskIDs, which is the read of a caller that asks for it.
func (d *DurableCommit) TaskIDs() []event.TaskID {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	ids := make([]event.TaskID, 0, len(d.facts))
	for taskID := range d.facts {
		ids = append(ids, taskID)
	}
	sort.Slice(ids, func(i, j int) bool {
		return ids[i] < ids[j]
	})
	return ids
}

// HistoryTaskIDs reports every task identity the log holds a fact for, across the
// whole history the storage carries: the tasks this account holds beside every
// task a checkpoint left on its chain.
//
// The read is the whole fact family of the log, so its cost is linear in the
// history — O(history) — and it belongs to a caller that asks for the history: a
// boot reads the account its checkpoint states and the tail past it and pays
// neither. A caller that names this set reads each task back by identity through
// Records, so the set alone costs the fact bodies the scan returns.
func (d *DurableCommit) HistoryTaskIDs(ctx context.Context) ([]event.TaskID, error) {
	if d == nil {
		return nil, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	facts, err := d.scan(ctx, factPrefix)
	if err != nil {
		return nil, err
	}
	seen := make(map[event.TaskID]struct{}, len(facts))
	for key := range facts {
		rest, held := strings.CutPrefix(key, factPrefix)
		if !held {
			continue
		}
		if at := strings.Index(rest, "\x00"); at > 0 {
			seen[event.TaskID(rest[:at])] = struct{}{}
		}
	}
	ids := make([]event.TaskID, 0, len(seen))
	for taskID := range seen {
		ids = append(ids, taskID)
	}
	sort.Slice(ids, func(i, j int) bool {
		return ids[i] < ids[j]
	})
	return ids, nil
}

// Records returns the durable fact chain of one task as restore links, in
// commit order: the admission link carries the stored task_spawned material,
// every later link carries its fact alone. A notification whose consumption
// receipt the log holds is left out of the outbox of its link, so a rebuild
// opens no delivery obligation for a notice already confirmed as consumed.
//
// A task this account does not hold is read by its own identity here, the first
// time a reader asks for its chain: a task that finished before the cut states no
// entry, so its record is answered on demand and no boot pays for a task nobody
// names. An identity the log holds no link for answers no chain.
func (d *DurableCommit) Records(ctx context.Context, taskID event.TaskID) ([]task.TaskRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, held := d.facts[taskID]; !held {
		if err := d.readTaskLocked(ctx, taskID); err != nil {
			return nil, err
		}
	}
	records := d.facts[taskID]
	chain := make([]task.TaskRecord, 0, len(records))
	for i, fact := range records {
		link := task.TaskRecord{Fact: d.unowedLocked(fact)}
		if i == 0 {
			link.Spec = d.specs[taskID]
		}
		chain = append(chain, link)
	}
	return chain, nil
}

// ReceiptsOf answers the settle account one task's durable record holds: the
// consumption receipts it completed, the attempts its follow-up turns are and the
// refusals its targets answered, each ordered by the notice identity it names. A
// checkpoint states the account through it, so a boot reads the receipts of the
// tasks the checkpoint covers instead of scanning the durable prefixes of every
// task the storage ever held. The answer is filed per task, so it costs the
// receipts of that task and never those of the tasks the account holds beside it.
// The answer is a copy: the caller cannot change the account through it.
func (d *DurableCommit) ReceiptsOf(taskID event.TaskID) task.Receipts {
	if d == nil {
		return task.Receipts{}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	receipts := task.Receipts{}
	for key := range d.receiptsByTask[taskID] {
		notice := task.Notice{TaskID: key.task, Round: key.round, Kind: key.kind, Seq: key.seq}
		if committed, consumed := d.consumed[key]; consumed {
			receipts.Consumed = append(receipts.Consumed, task.StatedConsumption{
				Notice: notice,
				Event:  committed,
			})
		}
		if attempt, held := d.attempts[key]; held {
			receipts.Attempts = append(receipts.Attempts, task.StatedAttempt{
				Notice:   notice,
				Terminal: attempt.Terminal,
			})
		}
		if rejection, refused := d.rejected[key]; refused {
			receipts.Rejected = append(receipts.Rejected, task.StatedRefusal{
				Notice: rejection.Notice, Target: rejection.Target, Instance: rejection.Instance,
				Reason: rejection.Reason, At: rejection.At,
			})
		}
	}
	sort.Slice(receipts.Consumed, func(i, j int) bool {
		return noticeBefore(receipts.Consumed[i].Notice, receipts.Consumed[j].Notice)
	})
	sort.Slice(receipts.Attempts, func(i, j int) bool {
		return noticeBefore(receipts.Attempts[i].Notice, receipts.Attempts[j].Notice)
	})
	sort.Slice(receipts.Rejected, func(i, j int) bool {
		return noticeBefore(receipts.Rejected[i].Notice, receipts.Rejected[j].Notice)
	})
	return receipts
}

// noticeBefore reports whether one notification identity stands before another in
// the stable task, round, kind and sequence order every receipt family is stated
// in.
func noticeBefore(left, right task.Notice) bool {
	if left.TaskID != right.TaskID {
		return left.TaskID < right.TaskID
	}
	if left.Round != right.Round {
		return left.Round < right.Round
	}
	if left.Kind != right.Kind {
		return left.Kind < right.Kind
	}
	return left.Seq < right.Seq
}

// unowedLocked returns one stored fact as a restore link: the notifications of
// its outbox whose consumption receipt the log holds are left out, so a rebuild
// opens no obligation for them; so is the notification a target refused, because
// the refusal the log holds is that notification's consumption result and a
// rebuild owes it no delivery a second time. The stored record itself keeps the
// outbox it committed, so a repeated commit compares against the content the
// transition carried.
func (d *DurableCommit) unowedLocked(fact task.CommitRecord) task.CommitRecord {
	if len(fact.Outbox) == 0 {
		return fact
	}
	outbox := make([]task.Envelope, 0, len(fact.Outbox))
	for _, envelope := range fact.Outbox {
		if d.settledLocked(noticeKeyOf(envelope.Notice)) {
			continue
		}
		outbox = append(outbox, envelope)
	}
	if len(outbox) == len(fact.Outbox) {
		return fact
	}
	fact.Outbox = outbox
	return fact
}

// sameRecord reports whether a stored record and a repeated one carry the same
// content: the same expected revision, the same status change and the same
// outbox.
func sameRecord(stored, record task.CommitRecord) bool {
	return stored.ExpectedRevision == record.ExpectedRevision &&
		stored.Status == record.Status &&
		equalOutbox(stored.Outbox, record.Outbox)
}

// equalOutbox reports whether two outboxes carry the same envelopes in the same
// order.
func equalOutbox(left, right []task.Envelope) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

// factKey locates one commit fact on the log by the task it changes and the
// mutation identity it carries.
func factKey(taskID event.TaskID, mutation task.MutationID) string {
	return factPrefix + string(taskID) + "\x00" + string(mutation)
}

// consumeKey locates the consumption receipt of one notification on the log by
// the four parts of the notice identity it confirms.
func consumeKey(notice task.Notice) string {
	return consumePrefix + string(notice.TaskID) + "\x00" + strconv.FormatInt(notice.Round, 10) +
		"\x00" + string(notice.Kind) + "\x00" + strconv.FormatInt(notice.Seq, 10)
}

// attemptKey locates the attempt of one notification's follow-up turn on the log
// by the same four parts, so the record and its receipt name one identity.
func attemptKey(notice task.Notice) string {
	return attemptPrefix + string(notice.TaskID) + "\x00" + strconv.FormatInt(notice.Round, 10) +
		"\x00" + string(notice.Kind) + "\x00" + strconv.FormatInt(notice.Seq, 10)
}

// rejectKey locates the feedback fact of one notification a target refused on the
// log by the same four parts, so the refusal names the notification it answers.
func rejectKey(notice task.Notice) string {
	return rejectPrefix + string(notice.TaskID) + "\x00" + strconv.FormatInt(notice.Round, 10) +
		"\x00" + string(notice.Kind) + "\x00" + strconv.FormatInt(notice.Seq, 10)
}

// durableError renders one line of the persistence face at ERROR: a write, a
// barrier or a load the durable commit could not complete, beside the task and
// the mutation it was about and the outcome the caller is answered with. A
// failure here changes what the process may claim to have stored, which is a
// semantic change nobody should have to grep for, so the level is ERROR and
// never a quieter one.
//
// The redline list (3 rules):
// MUST stay a bypass: a failing logger is a missing line, never a changed outcome.
// MUST write one line per failed write, failed barrier or failed load.
// MUST NOT render the record body, the arguments or the stored bytes.
func durableError(format string, args ...any) {
	if trpclog.Default == nil {
		return
	}
	defer func() { _ = recover() }()
	trpclog.Default.Errorf(format, args...)
}

// durableWarn renders one line at WARN: a recovery decision that keeps the
// account correct while costing a read a bounded path would have skipped — a task
// slice written before it stated a settle account, read back from its chain
// instead. It is written once per affected task and per boot, never per request,
// so the retrieval hint is bounded by the account rather than by traffic.
func durableWarn(format string, args ...any) {
	if trpclog.Default == nil {
		return
	}
	defer func() { _ = recover() }()
	trpclog.Default.Warnf(format, args...)
}

// DurableCommitConsumerName is the standard StatefulConsumer name of the
// durable task account.
const DurableCommitConsumerName = "state.durable-commit"

// DurableTaskState is the recoverable state of one task in the durable account:
// its admission material, revision and committed mutations beside its settle
// receipts.
type DurableTaskState struct {
	TaskID   event.TaskID             `json:"task_id"`
	Spec     task.Spec                `json:"spec"`
	Revision int64                    `json:"revision"`
	Facts    []task.CommitRecord      `json:"facts"`
	Consumed []task.StatedConsumption `json:"consumed"`
	Attempts []task.StatedAttempt     `json:"attempts"`
	Rejected []task.StatedRefusal     `json:"rejected"`
}

// DurableCommitState is the explicit JSON snapshot of the durable task account
// for one scope.
type DurableCommitState struct {
	Tasks []DurableTaskState `json:"tasks"`
}

var _ plugin.StatefulConsumer = (*DurableCommit)(nil)

// Name reports the consumer name the durable task account is keyed by.
func (d *DurableCommit) Name() string { return DurableCommitConsumerName }

// Apply folds one committed task ledger fact into the account. Facts of other
// families contribute nothing.
func (d *DurableCommit) Apply(ctx context.Context, scope event.Address, record plugin.CommittedFact) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d == nil {
		return nil
	}
	_ = scope
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.applyCommittedFactLocked(record)
}

// applyCommittedFactLocked applies one committed ledger fact already encoded
// as one of the task record types.
func (d *DurableCommit) applyCommittedFactLocked(record plugin.CommittedFact) error {
	key := string(record.ID)
	body := record.Body
	switch record.Type {
	case RecordTypeTaskSpec:
		var spec task.Spec
		if err := json.Unmarshal(body, &spec); err != nil {
			return fmt.Errorf("tagent: decode committed task spec %s: %w", key, err)
		}
		taskID := event.TaskID(strings.TrimPrefix(key, specPrefix))
		if taskID == "" {
			return nil
		}
		d.specs[taskID] = spec
		d.learnSourceLocked(taskID, spec.Source)
		d.forgetUnknownLocked(taskID)
	case RecordTypeTaskFact:
		decoded, err := task.DecodeTaskRecord(body)
		if err != nil {
			return fmt.Errorf("tagent: decode committed task fact %s: %w", key, err)
		}
		if decoded.Spec != (task.Spec{}) {
			if _, held := d.specs[decoded.Fact.TaskID]; !held {
				d.specs[decoded.Fact.TaskID] = decoded.Spec
				d.learnSourceLocked(decoded.Fact.TaskID, decoded.Spec.Source)
			}
		}
		d.applyRecordLocked(decoded.Fact)
	case RecordTypeTaskConsume:
		var receipt consumeRecord
		if err := json.Unmarshal(body, &receipt); err != nil {
			return fmt.Errorf("tagent: decode committed consumption %s: %w", key, err)
		}
		notice := noticeKey{task: receipt.TaskID, round: receipt.Round, kind: receipt.Kind, seq: receipt.Seq}
		d.consumed[notice] = receipt.Event
		d.holdReceiptLocked(notice)
		delete(d.owed, notice)
	case RecordTypeTaskAttempt:
		var record attemptRecord
		if err := json.Unmarshal(body, &record); err != nil {
			return fmt.Errorf("tagent: decode committed attempt %s: %w", key, err)
		}
		notice := noticeKey{task: record.TaskID, round: record.Round, kind: record.Kind, seq: record.Seq}
		d.attempts[notice] = record.Attempt
		d.holdReceiptLocked(notice)
	case RecordTypeTaskReject:
		var rejection Rejection
		if err := json.Unmarshal(body, &rejection); err != nil {
			return fmt.Errorf("tagent: decode committed refusal %s: %w", key, err)
		}
		notice := noticeKeyOf(rejection.Notice)
		d.rejected[notice] = rejection
		d.holdReceiptLocked(notice)
		delete(d.owed, notice)
	case RecordTypeTaskSource:
		taskID := event.TaskID(strings.TrimPrefix(key, sourcePrefix))
		if taskID == "" {
			return nil
		}
		var source event.Address
		if err := json.Unmarshal(body, &source); err != nil {
			return fmt.Errorf("tagent: decode committed task source %s: %w", key, err)
		}
		d.learnSourceLocked(taskID, source)
	}
	return nil
}

// Snapshot states the tasks the durable account holds in one scope as explicit
// JSON. A scope with no tasks answers {"tasks":[]}, never null.
func (d *DurableCommit) Snapshot(ctx context.Context, scope event.Address) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d == nil {
		return []byte(`{"tasks":[]}`), nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	ids := make(map[event.TaskID]struct{}, len(d.facts)+len(d.specs))
	for id := range d.facts {
		ids[id] = struct{}{}
	}
	for id := range d.specs {
		ids[id] = struct{}{}
	}
	for id := range d.receiptsByTask {
		ids[id] = struct{}{}
	}
	ordered := make([]event.TaskID, 0, len(ids))
	for id := range ids {
		ordered = append(ordered, id)
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i] < ordered[j] })
	wire := DurableCommitState{Tasks: []DurableTaskState{}}
	for _, taskID := range ordered {
		if !d.scopeHoldsTaskLocked(scope, taskID) {
			continue
		}
		receipts := d.receiptsOfLocked(taskID)
		wire.Tasks = append(wire.Tasks, DurableTaskState{
			TaskID:   taskID,
			Spec:     d.specs[taskID],
			Revision: d.revisions[taskID],
			Facts:    append(make([]task.CommitRecord, 0, len(d.facts[taskID])), d.facts[taskID]...),
			Consumed: nonNilConsumed(receipts.Consumed),
			Attempts: nonNilAttempts(receipts.Attempts),
			Rejected: nonNilRejected(receipts.Rejected),
		})
	}
	return json.Marshal(wire)
}

func nonNilConsumed(in []task.StatedConsumption) []task.StatedConsumption {
	if in == nil {
		return []task.StatedConsumption{}
	}
	return append([]task.StatedConsumption(nil), in...)
}

func nonNilAttempts(in []task.StatedAttempt) []task.StatedAttempt {
	if in == nil {
		return []task.StatedAttempt{}
	}
	return append([]task.StatedAttempt(nil), in...)
}

func nonNilRejected(in []task.StatedRefusal) []task.StatedRefusal {
	if in == nil {
		return []task.StatedRefusal{}
	}
	return append([]task.StatedRefusal(nil), in...)
}

// scopeHoldsTaskLocked reports whether one task belongs to the address scope:
// the zero address matches every task, a complete address matches the task's
// learned or declared source session.
func (d *DurableCommit) scopeHoldsTaskLocked(scope event.Address, taskID event.TaskID) bool {
	if !scope.IsComplete() {
		return true
	}
	if source, held := d.sources[taskID]; held {
		return source == scope
	}
	if spec, held := d.specs[taskID]; held {
		return spec.Source == scope
	}
	return false
}

// receiptsOfLocked answers the settle receipts of one task as the snapshot
// states them. The caller holds the lock.
func (d *DurableCommit) receiptsOfLocked(taskID event.TaskID) task.Receipts {
	receipts := task.Receipts{}
	for key := range d.receiptsByTask[taskID] {
		notice := task.Notice{TaskID: key.task, Round: key.round, Kind: key.kind, Seq: key.seq}
		if committed, consumed := d.consumed[key]; consumed {
			receipts.Consumed = append(receipts.Consumed, task.StatedConsumption{Notice: notice, Event: committed})
		}
		if attempt, held := d.attempts[key]; held {
			receipts.Attempts = append(receipts.Attempts, task.StatedAttempt{Notice: notice, Terminal: attempt.Terminal})
		}
		if rejection, refused := d.rejected[key]; refused {
			receipts.Rejected = append(receipts.Rejected, task.StatedRefusal{
				Notice: rejection.Notice, Target: rejection.Target, Instance: rejection.Instance,
				Reason: rejection.Reason, At: rejection.At,
			})
		}
	}
	sort.Slice(receipts.Consumed, func(i, j int) bool {
		return noticeBefore(receipts.Consumed[i].Notice, receipts.Consumed[j].Notice)
	})
	sort.Slice(receipts.Attempts, func(i, j int) bool {
		return noticeBefore(receipts.Attempts[i].Notice, receipts.Attempts[j].Notice)
	})
	sort.Slice(receipts.Rejected, func(i, j int) bool {
		return noticeBefore(receipts.Rejected[i].Notice, receipts.Rejected[j].Notice)
	})
	return receipts
}

// Restore replaces the whole state of one scope with the stated payload: every
// task belonging to the scope is dropped and the stated tasks are installed in
// its place. A malformed payload refuses the restore before any state moves.
func (d *DurableCommit) Restore(ctx context.Context, scope event.Address, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d == nil {
		return nil
	}
	var wire DurableCommitState
	if err := json.Unmarshal(data, &wire); err != nil {
		return fmt.Errorf("tagent: decode the durable task account: %w", err)
	}
	seen := make(map[event.TaskID]bool, len(wire.Tasks))
	for _, stated := range wire.Tasks {
		if stated.TaskID == "" {
			return fmt.Errorf("tagent: the durable task account states a task with no identity")
		}
		if seen[stated.TaskID] {
			return fmt.Errorf("tagent: the durable task account states task %s twice", stated.TaskID)
		}
		seen[stated.TaskID] = true
		if stated.Revision < 0 {
			return fmt.Errorf("tagent: the durable task account states task %s at negative revision %d", stated.TaskID, stated.Revision)
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	drop := make([]event.TaskID, 0)
	for taskID := range d.specs {
		if d.scopeHoldsTaskLocked(scope, taskID) {
			drop = append(drop, taskID)
		}
	}
	for taskID := range d.facts {
		if d.scopeHoldsTaskLocked(scope, taskID) {
			drop = append(drop, taskID)
		}
	}
	for taskID := range d.sources {
		if d.scopeHoldsTaskLocked(scope, taskID) {
			drop = append(drop, taskID)
		}
	}
	for taskID := range d.receiptsByTask {
		if d.scopeHoldsTaskLocked(scope, taskID) {
			drop = append(drop, taskID)
		}
	}
	uniqueDrop := make(map[event.TaskID]bool, len(drop))
	for _, taskID := range drop {
		if uniqueDrop[taskID] {
			continue
		}
		uniqueDrop[taskID] = true
		d.dropTaskLocked(taskID)
	}
	for _, stated := range wire.Tasks {
		if scope.IsComplete() && stated.Spec.Source != (event.Address{}) && stated.Spec.Source != scope {
			continue
		}
		d.specs[stated.TaskID] = stated.Spec
		d.learnSourceLocked(stated.TaskID, stated.Spec.Source)
		d.revisions[stated.TaskID] = stated.Revision
		d.forgetUnknownLocked(stated.TaskID)
		if _, held := d.facts[stated.TaskID]; !held {
			d.facts[stated.TaskID] = nil
		}
		for _, record := range stated.Facts {
			if record.TaskID == "" {
				record.TaskID = stated.TaskID
			}
			d.applyRecordLocked(record)
		}
		for _, consumed := range stated.Consumed {
			notice := noticeKeyOf(consumed.Notice)
			d.consumed[notice] = consumed.Event
			d.holdReceiptLocked(notice)
			delete(d.owed, notice)
		}
		for _, attempt := range stated.Attempts {
			notice := noticeKeyOf(attempt.Notice)
			d.attempts[notice] = SettleAttempt{Terminal: attempt.Terminal}
			d.holdReceiptLocked(notice)
		}
		for _, refusal := range stated.Rejected {
			notice := noticeKeyOf(refusal.Notice)
			d.rejected[notice] = Rejection{
				Notice: refusal.Notice, Target: refusal.Target, Instance: refusal.Instance,
				Reason: refusal.Reason, At: refusal.At,
			}
			d.holdReceiptLocked(notice)
			delete(d.owed, notice)
		}
	}
	return nil
}

// dropTaskLocked removes one task from every table of the durable account.
func (d *DurableCommit) dropTaskLocked(taskID event.TaskID) {
	delete(d.specs, taskID)
	delete(d.facts, taskID)
	delete(d.revisions, taskID)
	delete(d.sources, taskID)
	delete(d.unknown, taskID)
	for key := range d.mutations {
		if key.task == taskID {
			delete(d.mutations, key)
		}
	}
	for key := range d.receiptsByTask[taskID] {
		delete(d.receiptsByTask[taskID], key)
	}
	delete(d.receiptsByTask, taskID)
	for key := range d.consumed {
		if key.task == taskID {
			delete(d.consumed, key)
		}
	}
	for key := range d.attempts {
		if key.task == taskID {
			delete(d.attempts, key)
		}
	}
	for key := range d.rejected {
		if key.task == taskID {
			delete(d.rejected, key)
		}
	}
	for key := range d.owed {
		if key.task == taskID {
			delete(d.owed, key)
		}
	}
}
