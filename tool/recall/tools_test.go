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
	if got.Found || got.Reason != reasonOutOfScope {
		t.Fatalf("recall_get outside granted scope answered %+v, want out_of_scope", got)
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
	if memory.PartitionIDFromName(colliding) != memory.PartitionIDFromName("agent-a") {
		t.Fatalf("expected colliding partition hash for %q and agent-a", colliding)
	}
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
	if got.Found || got.Reason != reasonOutOfScope {
		t.Fatalf("recall_get on colliding agent answered %+v, want out_of_scope", got)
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
