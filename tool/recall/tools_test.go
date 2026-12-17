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

// TestRecallRecentQueriesSingleLayerFacts pages recent events newest first over authorized single-layer fact scopes.
func TestRecallRecentQueriesSingleLayerFacts(t *testing.T) {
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
		t.Fatalf("recall_recent(limit 1) answered %+v, want the newest event of the authorized partition", answer)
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
		t.Fatal("recall_recent enumerated no scope through FactStore.Scan")
	}
}

// TestRecallQueryUsesStoreSearcher answers query hits as rendered refs inside the granted partition scope.
func TestRecallQueryUsesStoreSearcher(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	alpha := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	beta := event.Address{AgentID: "agent-b", SessionID: "session-b"}
	facts := newRecallTestFacts()
	facts.add(t, alpha, "a-needle", event.TypeAgentOutput, at, "needle summary", "needle content")
	facts.add(t, alpha, "a-other", event.TypeAgentOutput, at.Add(time.Second), "other", "other content")
	facts.add(t, beta, "b-needle", event.TypeAgentOutput, at.Add(2*time.Second), "needle", "needle secret")
	embedder := keywordEmbedder{}
	searcher := search.NewStoreSearcher(facts, embedder, nil)
	tools := New(Reads{Searcher: searcher, Embedder: embedder, Facts: facts}, []string{"agent-a"})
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
		t.Fatalf("recall_get on an event outside the granted partition: %v", err)
	}
	var got getAnswer
	if err := json.Unmarshal([]byte(raw.(string)), &got); err != nil {
		t.Fatalf("decode recall_get answer: %v", err)
	}
	if got.Found || got.Reason != reasonOutOfScope {
		t.Fatalf("recall_get outside the granted partition answered %+v, want out_of_scope", got)
	}
}

// TestRecallNamesMissingCapabilities names missing capabilities with ErrRecallUnwired for every unwired tool.
func TestRecallNamesMissingCapabilities(t *testing.T) {
	tools := New(Reads{}, []string{"agent-a"})
	for _, name := range []string{QueryToolName, GetToolName, RecentToolName, TraceToolName} {
		tool := findTool(t, tools, name)
		raw, err := tool.Call(context.Background(), []byte(`{"key":"k","text":"t"}`))
		if !errors.Is(err, ErrRecallUnwired) || raw != nil {
			t.Fatalf("%s beside no wired face answered (%v, %v), want ErrRecallUnwired", name, raw, err)
		}
	}
}

// TestRecallStoreFailuresStayNamed keeps archive failures named through every recall read path.
func TestRecallStoreFailuresStayNamed(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	addr := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	facts := newRecallTestFacts()
	facts.add(t, addr, "k-1", event.TypeExternalInput, at, "ask", "content")
	facts.failScan = durable.ErrArchiveCorrupt
	facts.failGetOn("k-1", durable.ErrArchiveCorrupt)
	facts.mu.Lock()
	facts.failReadSlice["k-1"] = durable.ErrArchiveCorrupt
	facts.mu.Unlock()
	tools := New(Reads{Facts: facts, Trace: traceStub{}}, []string{"agent-a"})
	if _, err := findTool(t, tools, GetToolName).Call(ctx, []byte(`{"key":"k-1"}`)); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Fatalf("recall_get under an archive failure = %v, want %v", err, durable.ErrArchiveCorrupt)
	}
	if _, err := findTool(t, tools, RecentToolName).Call(ctx, []byte(`{"limit":5}`)); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Fatalf("recall_recent under an archive failure = %v, want %v", err, durable.ErrArchiveCorrupt)
	}
	if _, err := findTool(t, tools, TraceToolName).Call(ctx, []byte(`{"key":"k-1"}`)); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Fatalf("recall_trace under an archive failure = %v, want %v", err, durable.ErrArchiveCorrupt)
	}
	facts.mu.Lock()
	facts.failGet["k-1"] = nil
	facts.failReadSlice["k-1"] = durable.ErrArchiveCorrupt
	facts.mu.Unlock()
	if _, err := findTool(t, tools, GetToolName).Call(ctx, []byte(`{"key":"k-1"}`)); !errors.Is(err, durable.ErrArchiveCorrupt) {
		t.Fatalf("recall_get under a ReadSlice failure = %v, want %v", err, durable.ErrArchiveCorrupt)
	}
}
