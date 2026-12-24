// Package durabletest provides the public black-box contract suite for
// durable.FactStore implementations.
package durabletest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
)

var (
	baseTimestamp = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	addrAlpha = event.Address{AgentID: "agent-alpha", SessionID: "session-alpha"}
	addrBeta  = event.Address{AgentID: "agent-beta", SessionID: "session-beta"}
)

// VerifyFactStore exercises a FactStore implementation against the mandatory
// ADR-0010 durable ledger and checkpoint contract. Each call to open must
// return a fresh, empty FactStore instance together with its cleanup hook.
func VerifyFactStore(t testing.TB, open func() (durable.FactStore, func())) {
	t.Helper()
	if open == nil {
		t.Fatalf("durabletest: open callback is nil")
	}

	verifyMonotonicSeq(t, open)
	verifySeqOrderUnderClockSkew(t, open)
	verifyIdempotencyAndConflict(t, open)
	verifyScopeIsolationAndScan(t, open)
	verifyListScopes(t, open)
	verifyCheckpoint(t, open)
	verifyDigestGuard(t, open)
	verifyInputAndClose(t, open)
}

func openFresh(t testing.TB, open func() (durable.FactStore, func())) (durable.FactStore, func()) {
	t.Helper()
	store, cleanup := open()
	if store == nil {
		if cleanup != nil {
			cleanup()
		}
		t.Fatalf("durabletest: open returned a nil FactStore")
	}
	if cleanup == nil {
		cleanup = func() {}
	}
	return store, cleanup
}

func sha256Hex(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func cloneBytes(src []byte) []byte {
	if src == nil {
		return nil
	}
	dst := make([]byte, len(src))
	copy(dst, src)
	return dst
}

func cloneMeta(src map[string]string) map[string]string {
	if src == nil {
		return nil
	}
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func makeRecord(scope durable.Scope, id event.EventID, typ string, ts time.Time, summary string, body []byte, meta map[string]string) durable.FactRecord {
	copied := cloneBytes(body)
	return durable.FactRecord{
		Header: durable.FactHeader{
			ID:            id,
			Scope:         scope,
			Timestamp:     ts,
			Type:          typ,
			PayloadSHA256: sha256Hex(copied),
			BodyLen:       int64(len(copied)),
			Summary:       summary,
			Meta:          cloneMeta(meta),
		},
		Body: copied,
	}
}

func verifyMonotonicSeq(t testing.TB, open func() (durable.FactStore, func())) {
	t.Helper()
	store, cleanup := openFresh(t, open)
	defer cleanup()

	ctx := context.Background()
	scopeA := durable.Session(addrAlpha)
	scopeB := durable.Session(addrBeta)
	scopeF := durable.Framework()

	recA1 := makeRecord(scopeA, "evt-a-first", event.TypeExternalInput, baseTimestamp, "a1", []byte(`{"n":1}`), nil)
	recA2 := makeRecord(scopeA, "evt-a-second", event.TypeAgentOutput, baseTimestamp.Add(time.Second), "a2", []byte(`{"n":2}`), nil)
	recA3 := makeRecord(scopeA, "evt-a-third", event.TypeActionCommand, baseTimestamp.Add(2*time.Second), "a3", []byte(`{"n":3}`), nil)

	firstBatch, err := store.AppendCommitted(ctx, scopeA, recA1, recA2)
	if err != nil {
		t.Fatalf("monotonic-seq: append batch to scopeA failed: %v", err)
	}
	assertCommittedBatch(t, "monotonic-seq/scopeA-batch", scopeA, []durable.FactRecord{recA1, recA2}, firstBatch, []int64{1, 2}, []bool{true, true})

	secondBatch, err := store.AppendCommitted(ctx, scopeA, recA3)
	if err != nil {
		t.Fatalf("monotonic-seq: append follow-up to scopeA failed: %v", err)
	}
	assertCommittedBatch(t, "monotonic-seq/scopeA-next", scopeA, []durable.FactRecord{recA3}, secondBatch, []int64{3}, []bool{true})

	recB1 := makeRecord(scopeB, "evt-b-first", event.TypeExternalInput, baseTimestamp.Add(3*time.Second), "b1", []byte(`{"scope":"b"}`), nil)
	batchB, err := store.AppendCommitted(ctx, scopeB, recB1)
	if err != nil {
		t.Fatalf("monotonic-seq: append to scopeB failed: %v", err)
	}
	assertCommittedBatch(t, "monotonic-seq/scopeB", scopeB, []durable.FactRecord{recB1}, batchB, []int64{1}, []bool{true})

	recF1 := makeRecord(scopeF, "evt-f-first", event.TypeGovernance, baseTimestamp.Add(4*time.Second), "f1", []byte(`{"scope":"framework"}`), nil)
	batchF, err := store.AppendCommitted(ctx, scopeF, recF1)
	if err != nil {
		t.Fatalf("monotonic-seq: append to framework failed: %v", err)
	}
	assertCommittedBatch(t, "monotonic-seq/framework", scopeF, []durable.FactRecord{recF1}, batchF, []int64{1}, []bool{true})
}

func assertCommittedBatch(
	t testing.TB,
	label string,
	scope durable.Scope,
	inputs []durable.FactRecord,
	got []durable.CommittedFact,
	wantSeqs []int64,
	wantFresh []bool,
) {
	t.Helper()
	if len(got) != len(inputs) {
		t.Fatalf("%s: got %d committed records, want %d", label, len(got), len(inputs))
	}
	for i, c := range got {
		wantSHA := sha256Hex(inputs[i].Body)
		if c.Header.Scope != scope {
			t.Errorf("%s[%d]: scope = %s, want %s", label, i, c.Header.Scope, scope)
		}
		if c.Header.ID != inputs[i].Header.ID {
			t.Errorf("%s[%d]: id = %q, want %q", label, i, c.Header.ID, inputs[i].Header.ID)
		}
		if c.Header.Seq != wantSeqs[i] {
			t.Errorf("%s[%d]: seq = %d, want %d", label, i, c.Header.Seq, wantSeqs[i])
		}
		if c.Fresh != wantFresh[i] {
			t.Errorf("%s[%d]: fresh = %v, want %v", label, i, c.Fresh, wantFresh[i])
		}
		if c.Header.PayloadSHA256 == "" || c.Header.PayloadSHA256 != wantSHA {
			t.Errorf("%s[%d]: payload_sha256 = %q, want %q", label, i, c.Header.PayloadSHA256, wantSHA)
		}
	}
}

func verifySeqOrderUnderClockSkew(t testing.TB, open func() (durable.FactStore, func())) {
	t.Helper()
	store, cleanup := openFresh(t, open)
	defer cleanup()

	ctx := context.Background()
	scope := durable.Session(addrAlpha)

	recFirst := makeRecord(scope, "evt-skew-z-first", event.TypeExternalInput, baseTimestamp.Add(10*time.Second), "first-future", []byte(`{"order":1}`), nil)
	recSecond := makeRecord(scope, "evt-skew-a-second", event.TypeAgentOutput, baseTimestamp.Add(-10*time.Second), "second-past", []byte(`{"order":2}`), nil)
	recThird := makeRecord(scope, "evt-skew-m-third", event.TypeActionCommand, baseTimestamp, "third-mid", []byte(`{"order":3}`), nil)

	firstBatch, err := store.AppendCommitted(ctx, scope, recFirst, recSecond)
	if err != nil {
		t.Fatalf("clock-skew: append first batch failed: %v", err)
	}
	assertCommittedBatch(t, "clock-skew/batch-1", scope, []durable.FactRecord{recFirst, recSecond}, firstBatch, []int64{1, 2}, []bool{true, true})

	secondBatch, err := store.AppendCommitted(ctx, scope, recThird)
	if err != nil {
		t.Fatalf("clock-skew: append second batch failed: %v", err)
	}
	assertCommittedBatch(t, "clock-skew/batch-2", scope, []durable.FactRecord{recThird}, secondBatch, []int64{3}, []bool{true})

	wantOrder := []durable.FactRecord{recFirst, recSecond, recThird}
	scanned, err := store.Scan(ctx, durable.ScanQuery{Scope: scope})
	if err != nil {
		t.Fatalf("clock-skew: full scan failed: %v", err)
	}
	if len(scanned) != len(wantOrder) {
		t.Fatalf("clock-skew: full scan len = %d, want %d", len(scanned), len(wantOrder))
	}
	for i, want := range wantOrder {
		assertFullRecord(t, "clock-skew/scan-all", scope, want, int64(i+1), scanned[i])
	}

	headers, err := store.Scan(ctx, durable.ScanQuery{Scope: scope, HeadersOnly: true})
	if err != nil {
		t.Fatalf("clock-skew: headers-only scan failed: %v", err)
	}
	if len(headers) != len(wantOrder) {
		t.Fatalf("clock-skew: headers-only scan len = %d, want %d", len(headers), len(wantOrder))
	}
	for i, want := range wantOrder {
		if headers[i].Header.Seq != int64(i+1) || headers[i].Header.ID != want.Header.ID {
			t.Errorf("clock-skew/headers[%d] = (seq=%d, id=%q), want (seq=%d, id=%q)",
				i, headers[i].Header.Seq, headers[i].Header.ID, i+1, want.Header.ID)
		}
	}

	firstPage, err := store.Scan(ctx, durable.ScanQuery{Scope: scope, Offset: 0, Limit: 1})
	if err != nil {
		t.Fatalf("clock-skew: first page scan failed: %v", err)
	}
	if len(firstPage) != 1 {
		t.Fatalf("clock-skew: first page len = %d, want 1", len(firstPage))
	}
	assertFullRecord(t, "clock-skew/page-0", scope, recFirst, 1, firstPage[0])

	tailPage, err := store.Scan(ctx, durable.ScanQuery{Scope: scope, Offset: 1, Limit: 2})
	if err != nil {
		t.Fatalf("clock-skew: tail page scan failed: %v", err)
	}
	if len(tailPage) != 2 {
		t.Fatalf("clock-skew: tail page len = %d, want 2", len(tailPage))
	}
	assertFullRecord(t, "clock-skew/page-1", scope, recSecond, 2, tailPage[0])
	assertFullRecord(t, "clock-skew/page-2", scope, recThird, 3, tailPage[1])

	windowed, err := store.Scan(ctx, durable.ScanQuery{
		Scope: scope,
		Since: baseTimestamp,
		Until: baseTimestamp.Add(10 * time.Second),
	})
	if err != nil {
		t.Fatalf("clock-skew: windowed scan failed: %v", err)
	}
	if len(windowed) != 2 {
		t.Fatalf("clock-skew: windowed scan len = %d, want 2", len(windowed))
	}
	assertFullRecord(t, "clock-skew/window-0", scope, recFirst, 1, windowed[0])
	assertFullRecord(t, "clock-skew/window-1", scope, recThird, 3, windowed[1])
}

func verifyIdempotencyAndConflict(t testing.TB, open func() (durable.FactStore, func())) {
	t.Helper()
	store, cleanup := openFresh(t, open)
	defer cleanup()

	ctx := context.Background()
	scopeA := durable.Session(addrAlpha)
	meta := map[string]string{"source": "contract"}

	orig := makeRecord(scopeA, "evt-idem-target", event.TypeExternalInput, baseTimestamp, "orig", []byte(`{"payload":"original"}`), meta)
	other := makeRecord(scopeA, "evt-idem-other", event.TypeAgentOutput, baseTimestamp.Add(time.Second), "other", []byte(`{"payload":"second"}`), nil)

	initial, err := store.AppendCommitted(ctx, scopeA, orig, other)
	if err != nil {
		t.Fatalf("idempotency: initial append failed: %v", err)
	}
	assertCommittedBatch(t, "idempotency/initial", scopeA, []durable.FactRecord{orig, other}, initial, []int64{1, 2}, []bool{true, true})

	dupInput := makeRecord(scopeA, "evt-idem-target", event.TypeExternalInput, baseTimestamp, "orig", []byte(`{"payload":"original"}`), meta)
	dupOut, err := store.AppendCommitted(ctx, scopeA, dupInput)
	if err != nil {
		t.Fatalf("idempotency: duplicate append failed: %v", err)
	}
	assertCommittedBatch(t, "idempotency/duplicate", scopeA, []durable.FactRecord{dupInput}, dupOut, []int64{1}, []bool{false})

	conflictBody := makeRecord(scopeA, "evt-idem-target", event.TypeExternalInput, baseTimestamp, "orig", []byte(`{"payload":"mutated"}`), meta)
	if _, err := store.AppendCommitted(ctx, scopeA, conflictBody); !errors.Is(err, durable.ErrConflict) {
		t.Fatalf("idempotency: conflicting body append got err = %v, want ErrConflict", err)
	}

	conflictType := makeRecord(scopeA, "evt-idem-target", event.TypeAgentOutput, baseTimestamp, "orig", []byte(`{"payload":"original"}`), meta)
	if _, err := store.AppendCommitted(ctx, scopeA, conflictType); !errors.Is(err, durable.ErrConflict) {
		t.Fatalf("idempotency: conflicting type append with identical body got err = %v, want ErrConflict", err)
	}

	conflictMetaValue := makeRecord(scopeA, "evt-idem-target", event.TypeExternalInput, baseTimestamp, "orig", []byte(`{"payload":"original"}`), map[string]string{"source": "mutated"})
	if _, err := store.AppendCommitted(ctx, scopeA, conflictMetaValue); !errors.Is(err, durable.ErrConflict) {
		t.Fatalf("idempotency: conflicting meta value append with identical body got err = %v, want ErrConflict", err)
	}

	conflictMetaExtra := makeRecord(scopeA, "evt-idem-target", event.TypeExternalInput, baseTimestamp, "orig", []byte(`{"payload":"original"}`), map[string]string{"source": "contract", "extra": "unexpected"})
	if _, err := store.AppendCommitted(ctx, scopeA, conflictMetaExtra); !errors.Is(err, durable.ErrConflict) {
		t.Fatalf("idempotency: conflicting extra meta key append with identical body got err = %v, want ErrConflict", err)
	}

	conflictMetaMissing := makeRecord(scopeA, "evt-idem-target", event.TypeExternalInput, baseTimestamp, "orig", []byte(`{"payload":"original"}`), nil)
	if _, err := store.AppendCommitted(ctx, scopeA, conflictMetaMissing); !errors.Is(err, durable.ErrConflict) {
		t.Fatalf("idempotency: conflicting missing meta append with identical body got err = %v, want ErrConflict", err)
	}

	got, ok, err := store.Get(ctx, scopeA, orig.Header.ID)
	if err != nil || !ok {
		t.Fatalf("idempotency: get original after conflict got ok=%v err=%v", ok, err)
	}
	if !bytes.Equal(got.Body, orig.Body) {
		t.Errorf("idempotency: stored body changed after conflict: got %q, want %q", got.Body, orig.Body)
	}
	if got.Header.Type != orig.Header.Type {
		t.Errorf("idempotency: stored type changed after conflict: got %q, want %q", got.Header.Type, orig.Header.Type)
	}
	if len(got.Header.Meta) != len(orig.Header.Meta) || got.Header.Meta["source"] != orig.Header.Meta["source"] {
		t.Errorf("idempotency: stored meta changed after conflict: got %v, want %v", got.Header.Meta, orig.Header.Meta)
	}

	scanned, err := store.Scan(ctx, durable.ScanQuery{Scope: scopeA})
	if err != nil {
		t.Fatalf("idempotency: scan failed: %v", err)
	}
	if len(scanned) != 2 {
		t.Fatalf("idempotency: scan len = %d, want 2 (no duplicate or conflict overwrite)", len(scanned))
	}
	if scanned[0].Header.Seq != 1 || scanned[1].Header.Seq != 2 {
		t.Errorf("idempotency: scan seqs = [%d, %d], want [1, 2]", scanned[0].Header.Seq, scanned[1].Header.Seq)
	}
}

func verifyScopeIsolationAndScan(t testing.TB, open func() (durable.FactStore, func())) {
	t.Helper()
	store, cleanup := openFresh(t, open)
	defer cleanup()

	ctx := context.Background()
	scopeA := durable.Session(addrAlpha)
	scopeB := durable.Session(addrBeta)

	recsA := []durable.FactRecord{
		makeRecord(scopeA, "evt-scan-a-one", event.TypeExternalInput, baseTimestamp, "a1", []byte(`{"msg":"a1"}`), nil),
		makeRecord(scopeA, "evt-scan-a-two", event.TypeAgentOutput, baseTimestamp.Add(time.Second), "a2", []byte(`{"msg":"a2"}`), nil),
		makeRecord(scopeA, "evt-scan-a-three", event.TypeExternalInput, baseTimestamp.Add(2*time.Second), "a3", []byte(`{"msg":"a3"}`), nil),
		makeRecord(scopeA, "evt-scan-a-four", event.TypeActionCommand, baseTimestamp.Add(3*time.Second), "a4", []byte(`{"msg":"a4"}`), nil),
	}
	recsB := []durable.FactRecord{
		makeRecord(scopeB, "evt-scan-b-one", event.TypeExternalInput, baseTimestamp.Add(4*time.Second), "b1", []byte(`{"msg":"b1"}`), nil),
		makeRecord(scopeB, "evt-scan-b-two", event.TypeAgentOutput, baseTimestamp.Add(5*time.Second), "b2", []byte(`{"msg":"b2"}`), nil),
	}

	if _, err := store.AppendCommitted(ctx, scopeA, recsA...); err != nil {
		t.Fatalf("scope-isolation: append scopeA failed: %v", err)
	}
	if _, err := store.AppendCommitted(ctx, scopeB, recsB...); err != nil {
		t.Fatalf("scope-isolation: append scopeB failed: %v", err)
	}

	target := recsA[1]
	got, ok, err := store.Get(ctx, scopeA, target.Header.ID)
	if err != nil || !ok {
		t.Fatalf("scope-isolation: get existing in scopeA got ok=%v err=%v", ok, err)
	}
	assertFullRecord(t, "scope-isolation/get-hit", scopeA, target, 2, got)

	if leaked, ok, err := store.Get(ctx, scopeB, target.Header.ID); err != nil || ok {
		t.Fatalf("scope-isolation: cross-scope get returned ok=%v err=%v rec=%+v, want false,nil", ok, err, leaked.Header)
	}
	if missing, ok, err := store.Get(ctx, scopeA, "evt-does-not-exist"); err != nil || ok {
		t.Fatalf("scope-isolation: missing get returned ok=%v err=%v rec=%+v, want false,nil", ok, err, missing.Header)
	}

	allA, err := store.Scan(ctx, durable.ScanQuery{Scope: scopeA})
	if err != nil {
		t.Fatalf("scope-isolation: scan scopeA failed: %v", err)
	}
	if len(allA) != len(recsA) {
		t.Fatalf("scope-isolation: scan scopeA len = %d, want %d", len(allA), len(recsA))
	}
	for i, rec := range allA {
		assertFullRecord(t, "scope-isolation/scan-all", scopeA, recsA[i], int64(i+1), rec)
	}

	byType, err := store.Scan(ctx, durable.ScanQuery{
		Scope: scopeA,
		Types: []string{event.TypeExternalInput},
	})
	if err != nil {
		t.Fatalf("scope-isolation: scan by type failed: %v", err)
	}
	wantByType := []struct {
		rec durable.FactRecord
		seq int64
	}{
		{rec: recsA[0], seq: 1},
		{rec: recsA[2], seq: 3},
	}
	if len(byType) != len(wantByType) {
		t.Fatalf("scope-isolation: type filter len = %d, want %d", len(byType), len(wantByType))
	}
	for i, want := range wantByType {
		assertFullRecord(t, "scope-isolation/scan-type", scopeA, want.rec, want.seq, byType[i])
	}

	paged, err := store.Scan(ctx, durable.ScanQuery{
		Scope:  scopeA,
		Offset: 1,
		Limit:  2,
	})
	if err != nil {
		t.Fatalf("scope-isolation: scan paged failed: %v", err)
	}
	if len(paged) != 2 {
		t.Fatalf("scope-isolation: paged len = %d, want 2", len(paged))
	}
	assertFullRecord(t, "scope-isolation/scan-paged-first", scopeA, recsA[1], 2, paged[0])
	assertFullRecord(t, "scope-isolation/scan-paged-second", scopeA, recsA[2], 3, paged[1])

	headers, err := store.Scan(ctx, durable.ScanQuery{
		Scope:       scopeA,
		HeadersOnly: true,
	})
	if err != nil {
		t.Fatalf("scope-isolation: scan headers-only failed: %v", err)
	}
	if len(headers) != len(recsA) {
		t.Fatalf("scope-isolation: headers-only len = %d, want %d", len(headers), len(recsA))
	}
	for i, rec := range headers {
		wantSHA := sha256Hex(recsA[i].Body)
		if rec.Header.Scope != scopeA {
			t.Errorf("scope-isolation/headers[%d]: scope = %s, want %s", i, rec.Header.Scope, scopeA)
		}
		if rec.Header.ID != recsA[i].Header.ID {
			t.Errorf("scope-isolation/headers[%d]: id = %q, want %q", i, rec.Header.ID, recsA[i].Header.ID)
		}
		if rec.Header.Seq != int64(i+1) {
			t.Errorf("scope-isolation/headers[%d]: seq = %d, want %d", i, rec.Header.Seq, i+1)
		}
		if rec.Header.BodyLen != int64(len(recsA[i].Body)) {
			t.Errorf("scope-isolation/headers[%d]: body_len = %d, want %d", i, rec.Header.BodyLen, len(recsA[i].Body))
		}
		if rec.Header.PayloadSHA256 != wantSHA {
			t.Errorf("scope-isolation/headers[%d]: payload_sha256 = %q, want %q", i, rec.Header.PayloadSHA256, wantSHA)
		}
		if len(rec.Body) != 0 {
			t.Errorf("scope-isolation/headers[%d]: body len = %d, want 0 for HeadersOnly", i, len(rec.Body))
		}
	}
}

func assertFullRecord(t testing.TB, label string, wantScope durable.Scope, want durable.FactRecord, wantSeq int64, got durable.FactRecord) {
	t.Helper()
	wantSHA := sha256Hex(want.Body)
	if got.Header.Scope != wantScope {
		t.Errorf("%s: scope = %s, want %s", label, got.Header.Scope, wantScope)
	}
	if got.Header.ID != want.Header.ID {
		t.Errorf("%s: id = %q, want %q", label, got.Header.ID, want.Header.ID)
	}
	if got.Header.Seq != wantSeq {
		t.Errorf("%s: seq = %d, want %d", label, got.Header.Seq, wantSeq)
	}
	if got.Header.Type != want.Header.Type {
		t.Errorf("%s: type = %q, want %q", label, got.Header.Type, want.Header.Type)
	}
	if got.Header.BodyLen != int64(len(want.Body)) {
		t.Errorf("%s: body_len = %d, want %d", label, got.Header.BodyLen, len(want.Body))
	}
	if got.Header.PayloadSHA256 != wantSHA {
		t.Errorf("%s: payload_sha256 = %q, want %q", label, got.Header.PayloadSHA256, wantSHA)
	}
	if !bytes.Equal(got.Body, want.Body) {
		t.Errorf("%s: body = %q, want %q", label, got.Body, want.Body)
	}
	if gotSHA := sha256Hex(got.Body); gotSHA != wantSHA {
		t.Errorf("%s: computed body sha256 = %q, want %q", label, gotSHA, wantSHA)
	}
}

func verifyListScopes(t testing.TB, open func() (durable.FactStore, func())) {
	t.Helper()
	store, cleanup := openFresh(t, open)
	defer cleanup()

	ctx := context.Background()
	scopeA := durable.Session(addrAlpha)
	scopeB := durable.Session(addrBeta)
	scopeF := durable.Framework()

	for _, item := range []struct {
		scope durable.Scope
		id    event.EventID
		body  string
	}{
		{scope: scopeA, id: "evt-list-a", body: `{"s":"a"}`},
		{scope: scopeB, id: "evt-list-b", body: `{"s":"b"}`},
		{scope: scopeF, id: "evt-list-f", body: `{"s":"f"}`},
	} {
		rec := makeRecord(item.scope, item.id, event.TypeExternalInput, baseTimestamp, "list", []byte(item.body), nil)
		if _, err := store.AppendCommitted(ctx, item.scope, rec); err != nil {
			t.Fatalf("list-scopes: append to %s failed: %v", item.scope, err)
		}
	}

	scopes, err := store.ListScopes(ctx)
	if err != nil {
		t.Fatalf("list-scopes: ListScopes failed: %v", err)
	}
	seen := make(map[durable.Scope]bool, len(scopes))
	for _, s := range scopes {
		if err := s.Validate(); err != nil {
			t.Errorf("list-scopes: invalid scope %s returned: %v", s, err)
		}
		if seen[s] {
			t.Errorf("list-scopes: duplicate scope %s returned", s)
		}
		seen[s] = true
	}
	for _, want := range []durable.Scope{scopeA, scopeB, scopeF} {
		if !seen[want] {
			t.Errorf("list-scopes: missing scope %s in %v", want, scopes)
		}
	}
}

func verifyCheckpoint(t testing.TB, open func() (durable.FactStore, func())) {
	t.Helper()
	store, cleanup := openFresh(t, open)
	defer cleanup()

	ctx := context.Background()
	scopeA := durable.Session(addrAlpha)
	scopeB := durable.Session(addrBeta)

	if snap, ok, err := store.LoadCheckpoint(ctx, scopeA); err != nil || ok {
		t.Fatalf("checkpoint: empty load for scopeA got ok=%v err=%v snap=%+v, want false,nil", ok, err, snap)
	}

	recsA := []durable.FactRecord{
		makeRecord(scopeA, "evt-cp-a-one", event.TypeExternalInput, baseTimestamp, "a1", []byte(`{"n":1}`), nil),
		makeRecord(scopeA, "evt-cp-a-two", event.TypeAgentOutput, baseTimestamp.Add(time.Second), "a2", []byte(`{"n":2}`), nil),
		makeRecord(scopeA, "evt-cp-a-three", event.TypeActionCommand, baseTimestamp.Add(2*time.Second), "a3", []byte(`{"n":3}`), nil),
	}
	recB := makeRecord(scopeB, "evt-cp-b-one", event.TypeExternalInput, baseTimestamp, "b1", []byte(`{"n":1}`), nil)

	if _, err := store.AppendCommitted(ctx, scopeA, recsA...); err != nil {
		t.Fatalf("checkpoint: append scopeA failed: %v", err)
	}
	if _, err := store.AppendCommitted(ctx, scopeB, recB); err != nil {
		t.Fatalf("checkpoint: append scopeB failed: %v", err)
	}

	payloadOne := []byte(`{"state":"cut-at-two"}`)
	if err := store.SaveCheckpoint(ctx, scopeA, 2, payloadOne); err != nil {
		t.Fatalf("checkpoint: save first checkpoint failed: %v", err)
	}

	snapOne, ok, err := store.LoadCheckpoint(ctx, scopeA)
	if err != nil || !ok {
		t.Fatalf("checkpoint: load first checkpoint got ok=%v err=%v, want true,nil", ok, err)
	}
	if snapOne.CutSeq != 2 || !bytes.Equal(snapOne.Payload, payloadOne) {
		t.Errorf("checkpoint: first snapshot got cut=%d payload=%q, want cut=2 payload=%q",
			snapOne.CutSeq, snapOne.Payload, payloadOne)
	}

	scanAfterFirst, err := store.Scan(ctx, durable.ScanQuery{Scope: scopeA})
	if err != nil {
		t.Fatalf("checkpoint: scan scopeA after save failed: %v", err)
	}
	if len(scanAfterFirst) != len(recsA) {
		t.Fatalf("checkpoint: scan scopeA len = %d after checkpoint save, want %d (checkpoint must stay off the fact chain)",
			len(scanAfterFirst), len(recsA))
	}
	for i, rec := range scanAfterFirst {
		if rec.Header.Seq != int64(i+1) || rec.Header.ID != recsA[i].Header.ID {
			t.Errorf("checkpoint: scan[%d] = (seq=%d, id=%q), want (seq=%d, id=%q)",
				i, rec.Header.Seq, rec.Header.ID, i+1, recsA[i].Header.ID)
		}
	}

	if snapB, ok, err := store.LoadCheckpoint(ctx, scopeB); err != nil || ok {
		t.Fatalf("checkpoint: scopeB load before save got ok=%v err=%v snap=%+v, want false,nil", ok, err, snapB)
	}

	payloadB := []byte(`{"state":"scope-b"}`)
	if err := store.SaveCheckpoint(ctx, scopeB, 1, payloadB); err != nil {
		t.Fatalf("checkpoint: save scopeB checkpoint failed: %v", err)
	}

	payloadTwo := []byte(`{"state":"cut-at-three"}`)
	if err := store.SaveCheckpoint(ctx, scopeA, 3, payloadTwo); err != nil {
		t.Fatalf("checkpoint: overwrite scopeA checkpoint failed: %v", err)
	}

	snapTwo, ok, err := store.LoadCheckpoint(ctx, scopeA)
	if err != nil || !ok {
		t.Fatalf("checkpoint: load overwritten checkpoint got ok=%v err=%v, want true,nil", ok, err)
	}
	if snapTwo.CutSeq != 3 || !bytes.Equal(snapTwo.Payload, payloadTwo) {
		t.Errorf("checkpoint: overwritten snapshot got cut=%d payload=%q, want cut=3 payload=%q",
			snapTwo.CutSeq, snapTwo.Payload, payloadTwo)
	}

	snapBAfter, ok, err := store.LoadCheckpoint(ctx, scopeB)
	if err != nil || !ok {
		t.Fatalf("checkpoint: load scopeB checkpoint got ok=%v err=%v, want true,nil", ok, err)
	}
	if snapBAfter.CutSeq != 1 || !bytes.Equal(snapBAfter.Payload, payloadB) {
		t.Errorf("checkpoint: scopeB snapshot changed after scopeA overwrite: got cut=%d payload=%q, want cut=1 payload=%q",
			snapBAfter.CutSeq, snapBAfter.Payload, payloadB)
	}

	scanAfterOverwrite, err := store.Scan(ctx, durable.ScanQuery{Scope: scopeA})
	if err != nil {
		t.Fatalf("checkpoint: scan scopeA after overwrite failed: %v", err)
	}
	if len(scanAfterOverwrite) != len(recsA) {
		t.Fatalf("checkpoint: scan scopeA len = %d after overwrite, want %d", len(scanAfterOverwrite), len(recsA))
	}
}

func verifyDigestGuard(t testing.TB, open func() (durable.FactStore, func())) {
	t.Helper()
	store, cleanup := openFresh(t, open)
	defer cleanup()

	ctx := context.Background()
	scopeA := durable.Session(addrAlpha)
	guarded := durable.GuardFactStore(store)

	body := []byte(`{"digest":"bound"}`)
	withoutDigest := durable.FactRecord{
		Header: durable.FactHeader{
			ID:        "evt-digest-bind",
			Scope:     scopeA,
			Timestamp: baseTimestamp,
			Type:      event.TypeExternalInput,
			BodyLen:   int64(len(body)),
			Summary:   "bind",
		},
		Body: cloneBytes(body),
	}
	committed, err := guarded.AppendCommitted(ctx, scopeA, withoutDigest)
	if err != nil {
		t.Fatalf("digest-guard: append without preset sha256 failed: %v", err)
	}
	assertCommittedBatch(t, "digest-guard/bind", scopeA, []durable.FactRecord{withoutDigest}, committed, []int64{1}, []bool{true})

	badBody := []byte(`{"digest":"corrupt"}`)
	corrupt := durable.FactRecord{
		Header: durable.FactHeader{
			ID:            "evt-digest-bad",
			Scope:         scopeA,
			Timestamp:     baseTimestamp.Add(time.Second),
			Type:          event.TypeExternalInput,
			PayloadSHA256: "0000000000000000000000000000000000000000000000000000000000000000",
			BodyLen:       int64(len(badBody)),
			Summary:       "bad",
		},
		Body: badBody,
	}
	if _, err := guarded.AppendCommitted(ctx, scopeA, corrupt); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Fatalf("digest-guard: append with mismatched sha256 got err = %v, want ErrArchiveCorrupt", err)
	}

	presetSeq := makeRecord(scopeA, "evt-seq-preset", event.TypeExternalInput, baseTimestamp.Add(2*time.Second), "preset-seq", []byte(`{"seq":5}`), nil)
	presetSeq.Header.Seq = 5
	if _, err := guarded.AppendCommitted(ctx, scopeA, presetSeq); err == nil {
		t.Fatalf("digest-guard: append with preset positive seq succeeded, want refusal")
	}
	if _, err := store.AppendCommitted(ctx, scopeA, presetSeq); err == nil {
		t.Fatalf("digest-guard: raw store append with preset positive seq succeeded, want refusal")
	}

	negativeSeq := makeRecord(scopeA, "evt-seq-negative", event.TypeExternalInput, baseTimestamp.Add(3*time.Second), "negative-seq", []byte(`{"seq":-1}`), nil)
	negativeSeq.Header.Seq = -1
	if _, err := guarded.AppendCommitted(ctx, scopeA, negativeSeq); err == nil {
		t.Fatalf("digest-guard: append with negative seq succeeded, want refusal")
	}
	if _, err := store.AppendCommitted(ctx, scopeA, negativeSeq); err == nil {
		t.Fatalf("digest-guard: raw store append with negative seq succeeded, want refusal")
	}

	scanned, err := guarded.Scan(ctx, durable.ScanQuery{Scope: scopeA})
	if err != nil {
		t.Fatalf("digest-guard: scan after refusals failed: %v", err)
	}
	if len(scanned) != 1 || scanned[0].Header.ID != withoutDigest.Header.ID || scanned[0].Header.Seq != 1 {
		t.Fatalf("digest-guard: scan after refusals = %+v, want only seq 1 record %q", scanned, withoutDigest.Header.ID)
	}
}

func verifyInputAndClose(t testing.TB, open func() (durable.FactStore, func())) {
	t.Helper()
	store, cleanup := openFresh(t, open)
	defer cleanup()

	ctx := context.Background()
	scopeA := durable.Session(addrAlpha)
	incompleteOwner := event.Address{AgentID: "agent-only"}
	incomplete := durable.Session(incompleteOwner)
	validRec := makeRecord(scopeA, "evt-close-seed", event.TypeExternalInput, baseTimestamp, "seed", []byte(`{"ok":true}`), nil)

	if err := (durable.Scope{}).Matches(event.Address{}); !errors.Is(err, durable.ErrInvalidScope) {
		t.Errorf("guard-and-close: zero Scope.Matches(zero Address) got err = %v, want ErrInvalidScope", err)
	}
	if err := incomplete.Matches(incompleteOwner); !errors.Is(err, durable.ErrInvalidScope) {
		t.Errorf("guard-and-close: incomplete Scope.Matches(same incomplete Address) got err = %v, want ErrInvalidScope", err)
	}

	if _, err := store.AppendCommitted(ctx, durable.Scope{}, validRec); err == nil {
		t.Errorf("guard-and-close: AppendCommitted with zero scope succeeded, want error")
	}
	if _, _, err := store.Get(ctx, durable.Scope{}, validRec.Header.ID); err == nil {
		t.Errorf("guard-and-close: Get with zero scope succeeded, want error")
	}
	if _, err := store.Scan(ctx, durable.ScanQuery{Scope: durable.Scope{}}); err == nil {
		t.Errorf("guard-and-close: Scan with zero scope succeeded, want error")
	}
	if err := store.SaveCheckpoint(ctx, durable.Scope{}, 1, []byte("cp")); err == nil {
		t.Errorf("guard-and-close: SaveCheckpoint with zero scope succeeded, want error")
	}
	if _, _, err := store.LoadCheckpoint(ctx, durable.Scope{}); err == nil {
		t.Errorf("guard-and-close: LoadCheckpoint with zero scope succeeded, want error")
	}

	if _, err := store.AppendCommitted(ctx, incomplete, validRec); err == nil {
		t.Errorf("guard-and-close: AppendCommitted with incomplete scope succeeded, want error")
	}
	if _, _, err := store.Get(ctx, incomplete, validRec.Header.ID); err == nil {
		t.Errorf("guard-and-close: Get with incomplete scope succeeded, want error")
	}
	if _, err := store.Scan(ctx, durable.ScanQuery{Scope: incomplete}); err == nil {
		t.Errorf("guard-and-close: Scan with incomplete scope succeeded, want error")
	}

	emptyID := makeRecord(scopeA, "", event.TypeExternalInput, baseTimestamp, "empty-id", []byte(`{}`), nil)
	if _, err := store.AppendCommitted(ctx, scopeA, emptyID); err == nil {
		t.Errorf("guard-and-close: AppendCommitted with empty EventID succeeded, want error")
	}
	if _, _, err := store.Get(ctx, scopeA, ""); err == nil {
		t.Errorf("guard-and-close: Get with empty EventID succeeded, want error")
	}

	if _, err := store.AppendCommitted(ctx, scopeA, validRec); err != nil {
		t.Fatalf("guard-and-close: seed append failed: %v", err)
	}

	if err := store.Close(); err != nil {
		t.Fatalf("guard-and-close: first Close failed: %v", err)
	}
	_ = store.Close()

	afterCloseRec := makeRecord(scopeA, "evt-after-close", event.TypeExternalInput, baseTimestamp.Add(time.Second), "after", []byte(`{}`), nil)
	if _, err := store.AppendCommitted(ctx, scopeA, afterCloseRec); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("guard-and-close: AppendCommitted after Close got err = %v, want ErrClosed", err)
	}
	if _, _, err := store.Get(ctx, scopeA, validRec.Header.ID); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("guard-and-close: Get after Close got err = %v, want ErrClosed", err)
	}
	if _, err := store.Scan(ctx, durable.ScanQuery{Scope: scopeA}); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("guard-and-close: Scan after Close got err = %v, want ErrClosed", err)
	}
	if err := store.SaveCheckpoint(ctx, scopeA, 1, []byte("cp")); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("guard-and-close: SaveCheckpoint after Close got err = %v, want ErrClosed", err)
	}
	if _, _, err := store.LoadCheckpoint(ctx, scopeA); !errors.Is(err, durable.ErrClosed) {
		t.Errorf("guard-and-close: LoadCheckpoint after Close got err = %v, want ErrClosed", err)
	}
}
