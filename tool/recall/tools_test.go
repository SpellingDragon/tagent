package recall

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/search"
)

// keywordEmbedder maps texts carrying the retrieval word onto one axis and every
// other text onto the orthogonal axis, so the hybrid vector leg matches the same
// candidates the keyword leg does.
type keywordEmbedder struct{}

// Embed returns the deterministic vector of text.
func (keywordEmbedder) Embed(_ context.Context, text string) ([]float32, error) {
	if strings.Contains(strings.ToLower(text), "needle") {
		return []float32{1, 0}, nil
	}
	return []float32{0, 1}, nil
}

// TestRecallRecentQueriesAuthorizedScopes pages recent events newest first over exact authorized scopes.
func TestRecallRecentQueriesAuthorizedScopes(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	alpha := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	beta := event.Address{AgentID: "agent-b", SessionID: "session-b"}
	facts := newRecallTestFacts()
	facts.add(t, alpha, "a-1", event.TypeExternalInput, at, "first", "alpha one")
	facts.add(t, alpha, "a-2", event.TypeAgentOutput, at.Add(time.Second), "second", "alpha two")
	facts.add(t, beta, "b-1", event.TypeExternalInput, at.Add(2*time.Second), "secret", "beta only")
	recent := findTool(t, New(Reads{Facts: facts}, []string{"agent-a"}), RecentToolName)
	raw, err := recent.Call(ctx, []byte(`{"limit":1}`))
	if err != nil {
		t.Fatalf("recall_recent(limit 1): %v", err)
	}
	var answer recentAnswer
	if err := json.Unmarshal([]byte(raw.(string)), &answer); err != nil {
		t.Fatalf("decode recall_recent answer: %v", err)
	}
	if answer.Count != 1 || len(answer.Items) != 1 || answer.Items[0].Key != "a-2" {
		t.Fatalf("recall_recent(limit 1) answered %+v, want the newest authorized event", answer)
	}
	if !answer.Truncated {
		t.Fatalf("recall_recent(limit 1) truncated=false, want true with more events behind the page")
	}
	full, err := recent.Call(ctx, []byte(`{"limit":10}`))
	if err != nil {
		t.Fatalf("recall_recent(limit 10): %v", err)
	}
	if err := json.Unmarshal([]byte(full.(string)), &answer); err != nil {
		t.Fatalf("decode full recall_recent answer: %v", err)
	}
	if answer.Count != 2 || answer.Items[0].Key != "a-2" || answer.Items[1].Key != "a-1" || answer.Truncated {
		t.Fatalf("recall_recent(limit 10) = %+v, want the two authorized events newest first and no truncation", answer)
	}
	if facts.scans() == 0 {
		t.Fatal("recall_recent enumerated no scope through FactReader.Scan")
	}
}

// TestRecallQueryUsesStoreIndex answers query hits hydrated from exact authorized scopes via MemoryIndex.
func TestRecallQueryUsesStoreIndex(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	alpha := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	beta := event.Address{AgentID: "agent-b", SessionID: "session-b"}
	facts := newRecallTestFacts()
	facts.add(t, alpha, "a-needle", event.TypeAgentOutput, at, "needle summary", "needle content")
	facts.add(t, alpha, "a-other", event.TypeAgentOutput, at.Add(time.Second), "other", "other content")
	facts.add(t, beta, "b-needle", event.TypeAgentOutput, at.Add(2*time.Second), "needle", "needle secret")
	index := search.NewStoreIndex(facts, keywordEmbedder{}, nil)
	tools := New(Reads{Index: index, Facts: facts}, []string{"agent-a"})
	query := findTool(t, tools, QueryToolName)
	raw, err := query.Call(ctx, []byte(`{"text":"needle"}`))
	if err != nil {
		t.Fatalf("recall_query: %v", err)
	}
	var answer queryAnswer
	if err := json.Unmarshal([]byte(raw.(string)), &answer); err != nil {
		t.Fatalf("decode recall_query answer: %v", err)
	}
	if answer.Count != 1 || len(answer.Items) != 1 || answer.Items[0].Key != "a-needle" {
		t.Fatalf("recall_query answered %+v, want the one authorized needle hit", answer)
	}
	if answer.Dropped != 0 {
		t.Fatalf("recall_query dropped=%d, want 0", answer.Dropped)
	}
	get := findTool(t, tools, GetToolName)
	raw, err = get.Call(ctx, []byte(`{"key":"b-needle"}`))
	if err != nil {
		t.Fatalf("recall_get outside granted scope: %v", err)
	}
	var got getAnswer
	if err := json.Unmarshal([]byte(raw.(string)), &got); err != nil {
		t.Fatalf("decode recall_get answer: %v", err)
	}
	if got.Found || got.Reason != reasonMissing {
		t.Fatalf("recall_get outside granted scope answered %+v, want missing", got)
	}
	if calls := facts.getsInScope(durable.Session(beta)); calls != 0 {
		t.Fatalf("recall_get read unauthorized beta scope %d time(s), want 0", calls)
	}
}

// TestRecallQueryBlocksUnauthorizedIndexHits verifies HydrateAuthorizedHits drops forged, ghost, and mismatched-header hits without reading unauthorized scopes.
func TestRecallQueryBlocksUnauthorizedIndexHits(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	alpha := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	beta := event.Address{AgentID: "agent-b", SessionID: "session-b"}
	alphaScope := durable.Session(alpha)
	betaScope := durable.Session(beta)
	facts := newRecallTestFacts()
	facts.add(t, alpha, "a-ok", event.TypeAgentOutput, at, "ok summary", "ok body")
	facts.add(t, alpha, "a-mismatch", event.TypeAgentOutput, at.Add(time.Second), "bad header", "mismatch body")
	facts.add(t, beta, "b-secret", event.TypeAgentOutput, at.Add(2*time.Second), "secret", "beta secret")
	facts.mu.Lock()
	facts.overrideScope["a-mismatch"] = betaScope
	facts.mu.Unlock()
	index := &stubMemoryIndex{
		hits: []search.IndexHit{
			{Scope: betaScope, EventID: "b-secret", Score: 1.0},
			{Scope: alphaScope, EventID: "ghost-id", Score: 0.9},
			{Scope: alphaScope, EventID: "a-mismatch", Score: 0.8},
			{Scope: alphaScope, EventID: "a-ok", Score: 0.7},
		},
		cursor: "next-page",
	}
	query := findTool(t, New(Reads{Index: index, Facts: facts}, []string{"agent-a"}), QueryToolName)
	raw, err := query.Call(ctx, []byte(`{"text":"secret"}`))
	if err != nil {
		t.Fatalf("recall_query: %v", err)
	}
	var answer queryAnswer
	if err := json.Unmarshal([]byte(raw.(string)), &answer); err != nil {
		t.Fatalf("decode recall_query answer: %v", err)
	}
	if answer.Count != 1 || len(answer.Items) != 1 || answer.Items[0].Key != "a-ok" {
		t.Fatalf("recall_query answered %+v, want only a-ok", answer)
	}
	if answer.Dropped != 3 {
		t.Fatalf("recall_query dropped=%d, want 3", answer.Dropped)
	}
	if answer.NextCursor != "next-page" {
		t.Fatalf("recall_query next_cursor=%q, want next-page", answer.NextCursor)
	}
	if calls := facts.getsInScope(betaScope); calls != 0 {
		t.Fatalf("recall_query read unauthorized beta scope %d time(s), want 0", calls)
	}
}

// TestRecallAuthorizationIgnoresPartitionHashCollisions verifies exact AgentID authorization.
//   - a distinct agent colliding on the partition hash is denied across recall_recent, recall_query, and recall_get
//   - an empty granted list authorizes zero scopes without touching the store or index
func TestRecallAuthorizationIgnoresPartitionHashCollisions(t *testing.T) {
	ctx := context.Background()
	colliding := findCollidingAgentID(t, "agent-a")
	at := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	alpha := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	peer := event.Address{AgentID: event.AgentID(colliding), SessionID: "session-p"}
	facts := newRecallTestFacts()
	facts.add(t, alpha, "a-only", event.TypeExternalInput, at, "alpha", "alpha content")
	facts.add(t, peer, "p-secret", event.TypeExternalInput, at.Add(time.Second), "peer", "needle secret")
	index := search.NewStoreIndex(facts, keywordEmbedder{}, nil)
	tools := New(Reads{Index: index, Facts: facts}, []string{"agent-a"})

	recentRaw, err := findTool(t, tools, RecentToolName).Call(ctx, []byte(`{"limit":10}`))
	if err != nil {
		t.Fatalf("recall_recent: %v", err)
	}
	var recent queryAnswer
	if err := json.Unmarshal([]byte(recentRaw.(string)), &recent); err != nil {
		t.Fatalf("decode recall_recent answer: %v", err)
	}
	if recent.Count != 1 || recent.Items[0].Key != "a-only" {
		t.Fatalf("recall_recent leaked colliding agent scope: %+v", recent)
	}

	queryRaw, err := findTool(t, tools, QueryToolName).Call(ctx, []byte(`{"text":"needle"}`))
	if err != nil {
		t.Fatalf("recall_query: %v", err)
	}
	var queried queryAnswer
	if err := json.Unmarshal([]byte(queryRaw.(string)), &queried); err != nil {
		t.Fatalf("decode recall_query answer: %v", err)
	}
	if queried.Count != 0 {
		t.Fatalf("recall_query leaked colliding agent scope: %+v", queried)
	}

	getRaw, err := findTool(t, tools, GetToolName).Call(ctx, []byte(`{"key":"p-secret"}`))
	if err != nil {
		t.Fatalf("recall_get on colliding agent: %v", err)
	}
	var got getAnswer
	if err := json.Unmarshal([]byte(getRaw.(string)), &got); err != nil {
		t.Fatalf("decode recall_get answer: %v", err)
	}
	if got.Found || got.Reason != reasonMissing {
		t.Fatalf("recall_get on colliding agent answered %+v, want missing", got)
	}
	if calls := facts.getsInScope(durable.Session(peer)); calls != 0 {
		t.Fatalf("recall_get read unauthorized colliding scope %d time(s), want 0", calls)
	}

	emptyFacts := newRecallTestFacts()
	emptyFacts.add(t, alpha, "a-only", event.TypeExternalInput, at, "alpha", "alpha content")
	emptyIndex := &stubMemoryIndex{hits: []search.IndexHit{{Scope: durable.Session(alpha), EventID: "a-only", Score: 1}}}
	emptyTools := New(Reads{Index: emptyIndex, Facts: emptyFacts}, nil)
	if _, err := findTool(t, emptyTools, RecentToolName).Call(ctx, []byte(`{"limit":10}`)); err != nil {
		t.Fatalf("recall_recent with empty granted: %v", err)
	}
	if _, err := findTool(t, emptyTools, QueryToolName).Call(ctx, []byte(`{"text":"alpha"}`)); err != nil {
		t.Fatalf("recall_query with empty granted: %v", err)
	}
	emptyGetRaw, err := findTool(t, emptyTools, GetToolName).Call(ctx, []byte(`{"key":"a-only"}`))
	if err != nil {
		t.Fatalf("recall_get with empty granted: %v", err)
	}
	var emptyGot getAnswer
	if err := json.Unmarshal([]byte(emptyGetRaw.(string)), &emptyGot); err != nil {
		t.Fatalf("decode empty recall_get answer: %v", err)
	}
	if emptyGot.Found || emptyGot.Reason != reasonOutOfScope {
		t.Fatalf("recall_get with empty granted answered %+v, want out_of_scope", emptyGot)
	}
	if emptyFacts.listScopesCount() != 0 || emptyFacts.scans() != 0 || emptyIndex.searchCalls() != 0 {
		t.Fatalf("empty granted still touched store or index: listScopes=%d scans=%d searches=%d",
			emptyFacts.listScopesCount(), emptyFacts.scans(), emptyIndex.searchCalls())
	}
}

// TestRecallNamesMissingCapabilities names missing capabilities with ErrRecallUnwired and omits the retired tool.
func TestRecallNamesMissingCapabilities(t *testing.T) {
	tools := New(Reads{}, []string{"agent-a"})
	if len(tools) != 3 {
		t.Fatalf("recall.New returned %d tools, want 3", len(tools))
	}
	for _, tool := range tools {
		if tool.Declaration().Name == retiredTraceTool {
			t.Fatalf("recall.New still registers %q", retiredTraceTool)
		}
	}
	for _, name := range []string{QueryToolName, GetToolName, RecentToolName} {
		tool := findTool(t, tools, name)
		raw, err := tool.Call(context.Background(), []byte(`{"key":"k","text":"t"}`))
		if !errors.Is(err, ErrRecallUnwired) || raw != nil {
			t.Fatalf("%s beside no wired face answered (%v, %v), want ErrRecallUnwired", name, raw, err)
		}
	}
	facts := newRecallTestFacts()
	noIndex := New(Reads{Facts: facts}, []string{"agent-a"})
	if raw, err := findTool(t, noIndex, QueryToolName).Call(context.Background(), []byte(`{"text":"t"}`)); !errors.Is(err, ErrRecallUnwired) || raw != nil {
		t.Fatalf("recall_query without Index answered (%v, %v), want ErrRecallUnwired", raw, err)
	}
}

// TestRecallStoreFailuresStayNamed keeps archive failures named through recall_get, recall_recent, and recall_query.
func TestRecallStoreFailuresStayNamed(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	addr := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	facts := newRecallTestFacts()
	facts.add(t, addr, "k-1", event.TypeExternalInput, at, "ask", "content")
	facts.failScan = durable.ErrArchiveCorrupt
	facts.failGetOn("k-1", durable.ErrArchiveCorrupt)
	index := search.NewStoreIndex(facts, keywordEmbedder{}, nil)
	tools := New(Reads{Index: index, Facts: facts}, []string{"agent-a"})
	if _, err := findTool(t, tools, GetToolName).Call(ctx, []byte(`{"key":"k-1"}`)); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Fatalf("recall_get under an archive failure = %v, want %v", err, durable.ErrArchiveCorrupt)
	}
	if _, err := findTool(t, tools, RecentToolName).Call(ctx, []byte(`{"limit":5}`)); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Fatalf("recall_recent under an archive failure = %v, want %v", err, durable.ErrArchiveCorrupt)
	}
	if _, err := findTool(t, tools, QueryToolName).Call(ctx, []byte(`{"text":"content"}`)); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Fatalf("recall_query under an archive failure = %v, want %v", err, durable.ErrArchiveCorrupt)
	}
	facts.mu.Lock()
	facts.failGet["k-1"] = nil
	facts.failScan = nil
	facts.failListScopes = durable.ErrArchiveCorrupt
	facts.mu.Unlock()
	if _, err := findTool(t, tools, RecentToolName).Call(ctx, []byte(`{"limit":5}`)); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Fatalf("recall_recent under a ListScopes failure = %v, want %v", err, durable.ErrArchiveCorrupt)
	}
}

// TestRecallSkipsNonMemoryFactsAndOmitsPartitionField verifies internal non-EventBody facts are skipped and recall JSON omits partition.
func TestRecallSkipsNonMemoryFactsAndOmitsPartitionField(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	alpha := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	alphaScope := durable.Session(alpha)
	facts := newRecallTestFacts()
	facts.add(t, alpha, "a-dialogue", event.TypeExternalInput, at, "dialogue summary", "needle dialogue body")

	nonMemoryFacts := []struct {
		id  event.EventID
		typ string
		raw string
	}{
		{id: "task-fact-1", typ: "tagent.task.fact", raw: `{"task_id":"t-1","status":"settled"}`},
		{id: "settlement-1", typ: "delivery.settlement", raw: `{"delivery_id":"d-1","state":"delivered"}`},
		{id: "approval-fact-1", typ: "tagent.approval.fact", raw: `{"approval_id":"ap-1","verdict":"allow"}`},
		{id: "approval-req-1", typ: "tagent.approval.request", raw: `{"request_id":"req-1","tool":"exec"}`},
		{id: "checkpoint-1", typ: "checkpoint.slice", raw: `{"slice_id":"sl-1","seq":1}`},
		{id: "compress-req-1", typ: "compress.request", raw: `{"judgment":"j-1"}`},
		{id: "compress-prod-1", typ: "compress.product", raw: `{"product":"p-1"}`},
		{id: "file-fact-1", typ: "file_fact", raw: `{"path":"/tmp/a.txt"}`},
		{id: "final-round-1", typ: "final_round.request", raw: `{"reason":"done"}`},
	}
	for i, item := range nonMemoryFacts {
		body := []byte(item.raw)
		facts.addRaw(alphaScope, durable.FactRecord{
			Header: durable.FactHeader{
				ID:        item.id,
				Scope:     alphaScope,
				Timestamp: at.Add(time.Duration(i+1) * time.Second),
				Type:      item.typ,
				Summary:   item.typ,
				BodyLen:   int64(len(body)),
			},
			Body: body,
		})
	}

	assertNoPartitionKey := func(t *testing.T, label string, obj map[string]any) {
		t.Helper()
		if _, exists := obj["partition"]; exists {
			t.Fatalf("%s JSON unexpectedly contains partition field: %v", label, obj)
		}
	}

	index := search.NewStoreIndex(facts, keywordEmbedder{}, nil)
	tools := New(Reads{Index: index, Facts: facts}, []string{"agent-a"})

	recentRaw, err := findTool(t, tools, RecentToolName).Call(ctx, []byte(`{"limit":10}`))
	if err != nil {
		t.Fatalf("recall_recent with mixed internal facts: %v", err)
	}
	var recent recentAnswer
	if err := json.Unmarshal([]byte(recentRaw.(string)), &recent); err != nil {
		t.Fatalf("decode recall_recent answer: %v", err)
	}
	if recent.Count != 1 || len(recent.Items) != 1 || recent.Items[0].Key != "a-dialogue" {
		t.Fatalf("recall_recent answered %+v, want only a-dialogue", recent)
	}
	var recentObj map[string]any
	if err := json.Unmarshal([]byte(recentRaw.(string)), &recentObj); err != nil {
		t.Fatalf("decode recall_recent map: %v", err)
	}
	if items, ok := recentObj["items"].([]any); !ok || len(items) != 1 {
		t.Fatalf("recall_recent items JSON = %#v, want 1 item", recentObj["items"])
	} else {
		assertNoPartitionKey(t, "recall_recent item", items[0].(map[string]any))
	}

	queryRaw, err := findTool(t, tools, QueryToolName).Call(ctx, []byte(`{"text":"needle"}`))
	if err != nil {
		t.Fatalf("recall_query with mixed internal facts: %v", err)
	}
	var queried queryAnswer
	if err := json.Unmarshal([]byte(queryRaw.(string)), &queried); err != nil {
		t.Fatalf("decode recall_query answer: %v", err)
	}
	if queried.Count != 1 || len(queried.Items) != 1 || queried.Items[0].Key != "a-dialogue" {
		t.Fatalf("recall_query answered %+v, want only a-dialogue", queried)
	}
	var queryObj map[string]any
	if err := json.Unmarshal([]byte(queryRaw.(string)), &queryObj); err != nil {
		t.Fatalf("decode recall_query map: %v", err)
	}
	if items, ok := queryObj["items"].([]any); !ok || len(items) != 1 {
		t.Fatalf("recall_query items JSON = %#v, want 1 item", queryObj["items"])
	} else {
		assertNoPartitionKey(t, "recall_query item", items[0].(map[string]any))
	}

	stubIdx := &stubMemoryIndex{
		hits: []search.IndexHit{
			{Scope: alphaScope, EventID: "task-fact-1", Score: 1.0},
			{Scope: alphaScope, EventID: "settlement-1", Score: 0.9},
			{Scope: alphaScope, EventID: "a-dialogue", Score: 0.8},
		},
	}
	stubTools := New(Reads{Index: stubIdx, Facts: facts}, []string{"agent-a"})
	stubQueryRaw, err := findTool(t, stubTools, QueryToolName).Call(ctx, []byte(`{"text":"needle"}`))
	if err != nil {
		t.Fatalf("recall_query over stub index with non-memory hits: %v", err)
	}
	var stubQueried queryAnswer
	if err := json.Unmarshal([]byte(stubQueryRaw.(string)), &stubQueried); err != nil {
		t.Fatalf("decode stub recall_query answer: %v", err)
	}
	if stubQueried.Count != 1 || len(stubQueried.Items) != 1 || stubQueried.Items[0].Key != "a-dialogue" || stubQueried.Dropped != 2 {
		t.Fatalf("recall_query over stub index answered %+v, want a-dialogue with dropped=2", stubQueried)
	}

	get := findTool(t, tools, GetToolName)
	for _, hidden := range []event.EventID{"task-fact-1", "settlement-1", "checkpoint-1"} {
		hiddenRaw, err := get.Call(ctx, []byte(`{"key":"`+string(hidden)+`"}`))
		if err != nil {
			t.Fatalf("recall_get(%s): %v", hidden, err)
		}
		var hiddenGot getAnswer
		if err := json.Unmarshal([]byte(hiddenRaw.(string)), &hiddenGot); err != nil {
			t.Fatalf("decode recall_get(%s): %v", hidden, err)
		}
		if hiddenGot.Found || hiddenGot.Reason != reasonMissing {
			t.Fatalf("recall_get(%s) answered %+v, want found=false reason=missing", hidden, hiddenGot)
		}
		var hiddenObj map[string]any
		if err := json.Unmarshal([]byte(hiddenRaw.(string)), &hiddenObj); err != nil {
			t.Fatalf("decode recall_get(%s) map: %v", hidden, err)
		}
		assertNoPartitionKey(t, "recall_get hidden", hiddenObj)
	}

	dialogueRaw, err := get.Call(ctx, []byte(`{"key":"a-dialogue"}`))
	if err != nil {
		t.Fatalf("recall_get(a-dialogue): %v", err)
	}
	var dialogueGot getAnswer
	if err := json.Unmarshal([]byte(dialogueRaw.(string)), &dialogueGot); err != nil {
		t.Fatalf("decode recall_get(a-dialogue): %v", err)
	}
	if !dialogueGot.Found || dialogueGot.Key != "a-dialogue" {
		t.Fatalf("recall_get(a-dialogue) answered %+v, want found=true", dialogueGot)
	}
	var dialogueObj map[string]any
	if err := json.Unmarshal([]byte(dialogueRaw.(string)), &dialogueObj); err != nil {
		t.Fatalf("decode recall_get(a-dialogue) map: %v", err)
	}
	assertNoPartitionKey(t, "recall_get found", dialogueObj)
}

// TestRecallSkipsCustomNonEventBodyAndRejectsMismatchedKeyOrUnknownFields verifies:
// - custom plugin facts outside EventBody are skipped cleanly
// - decoded bodies with mismatched key or owner still fail closed
// - recall_query and recall_recent reject unknown JSON fields and trailing tokens
func TestRecallSkipsCustomNonEventBodyAndRejectsMismatchedKeyOrUnknownFields(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	alpha := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	beta := event.Address{AgentID: "agent-b", SessionID: "session-b"}
	alphaScope := durable.Session(alpha)
	facts := newRecallTestFacts()
	facts.add(t, alpha, "a-ok", event.TypeExternalInput, at, "ok summary", "needle body")

	customBody := []byte(`"raw-non-object-custom-schema-payload"`)
	facts.addRaw(alphaScope, durable.FactRecord{
		Header: durable.FactHeader{
			ID:        "custom-metric-1",
			Scope:     alphaScope,
			Timestamp: at.Add(time.Second),
			Type:      "custom.plugin.metric",
			Summary:   "metric",
			BodyLen:   int64(len(customBody)),
		},
		Body: customBody,
	})

	index := &stubMemoryIndex{
		hits: []search.IndexHit{
			{Scope: alphaScope, EventID: "custom-metric-1", Score: 1.0},
			{Scope: alphaScope, EventID: "a-ok", Score: 0.9},
		},
	}
	tools := New(Reads{Index: index, Facts: facts}, []string{"agent-a"})

	recentRaw, err := findTool(t, tools, RecentToolName).Call(ctx, []byte(`{"limit":10}`))
	if err != nil {
		t.Fatalf("recall_recent with custom plugin fact failed: %v", err)
	}
	var recent recentAnswer
	if err := json.Unmarshal([]byte(recentRaw.(string)), &recent); err != nil {
		t.Fatalf("decode recent: %v", err)
	}
	if recent.Count != 1 || recent.Items[0].Key != "a-ok" {
		t.Fatalf("recall_recent = %+v, want only a-ok", recent)
	}

	queryRaw, err := findTool(t, tools, QueryToolName).Call(ctx, []byte(`{"text":"needle"}`))
	if err != nil {
		t.Fatalf("recall_query with custom plugin fact failed: %v", err)
	}
	var queried queryAnswer
	if err := json.Unmarshal([]byte(queryRaw.(string)), &queried); err != nil {
		t.Fatalf("decode query: %v", err)
	}
	if queried.Count != 1 || queried.Items[0].Key != "a-ok" || queried.Dropped != 1 {
		t.Fatalf("recall_query = %+v, want a-ok with dropped=1", queried)
	}

	getRaw, err := findTool(t, tools, GetToolName).Call(ctx, []byte(`{"key":"custom-metric-1"}`))
	if err != nil {
		t.Fatalf("recall_get on custom plugin fact failed: %v", err)
	}
	var got getAnswer
	if err := json.Unmarshal([]byte(getRaw.(string)), &got); err != nil {
		t.Fatalf("decode get: %v", err)
	}
	if got.Found || got.Reason != reasonMissing {
		t.Fatalf("recall_get(custom-metric-1) = %+v, want missing", got)
	}

	forgedKeyBody, err := memory.BodyFromEvent(event.Event{
		Key:       "other-id",
		Type:      "custom.plugin.note",
		Timestamp: at,
		Owner:     alpha,
		Source:    alpha,
		Target:    alpha,
	}, "text")
	if err != nil {
		t.Fatalf("BodyFromEvent(forged key): %v", err)
	}
	rawForgedKey, _ := forgedKeyBody.Encode()
	if _, _, err := decodeAuthorizedRecord(alphaScope, durable.FactRecord{
		Header: durable.FactHeader{ID: "stored-id", Scope: alphaScope, Type: "custom.plugin.note"},
		Body:   rawForgedKey,
	}); !errors.Is(err, memory.ErrBodyKeyMismatch) {
		t.Fatalf("mismatched key error = %v, want ErrBodyKeyMismatch", err)
	}
	forgedOwnerBody, err := memory.BodyFromEvent(event.Event{
		Key:       "stored-owner-id",
		Type:      "custom.plugin.note",
		Timestamp: at,
		Owner:     beta,
		Source:    beta,
		Target:    beta,
	}, "text")
	if err != nil {
		t.Fatalf("BodyFromEvent(forged owner): %v", err)
	}
	rawForgedOwner, _ := forgedOwnerBody.Encode()
	if _, _, err := decodeAuthorizedRecord(alphaScope, durable.FactRecord{
		Header: durable.FactHeader{ID: "stored-owner-id", Scope: alphaScope, Type: "custom.plugin.note"},
		Body:   rawForgedOwner,
	}); !errors.Is(err, memory.ErrBodyKeyMismatch) {
		t.Fatalf("mismatched owner error = %v, want ErrBodyKeyMismatch", err)
	}

	if _, err := findTool(t, tools, QueryToolName).Call(ctx, []byte(`{"text":"needle","unknown_flag":true}`)); err == nil {
		t.Fatal("recall_query accepted unknown JSON field")
	}
	if _, err := findTool(t, tools, QueryToolName).Call(ctx, []byte(`{"text":"needle"}{"extra":1}`)); err == nil {
		t.Fatal("recall_query accepted trailing JSON token")
	}
	if _, err := findTool(t, tools, RecentToolName).Call(ctx, []byte(`{"limit":1,"bogus":123}`)); err == nil {
		t.Fatal("recall_recent accepted unknown JSON field")
	}
	if _, err := findTool(t, tools, RecentToolName).Call(ctx, []byte(`{"limit":1}{"extra":1}`)); err == nil {
		t.Fatal("recall_recent accepted trailing JSON token")
	}
}
