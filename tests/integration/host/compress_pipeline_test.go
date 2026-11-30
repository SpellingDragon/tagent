// The compression pipeline anchors: judgment, execution and restore are three
// facts of one chain. A producer judges material over its bound and files a
// compress request; a consumer executes the judgment and files the compress
// product; the projection restores the product from the chain instead of
// folding the material again. The first anchor is the producer alone: a host
// that mounts no consumer reads every judgment and gets no product, and no
// error either.
//
// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
package host

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/assembly"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/replay"
	"github.com/SpellingDragon/tagent/runtime/agent"
)

// productFactRequest, productFactKey and productFactText are the metadata keys a
// compress product fact states its fields under, as the durable chain spells them:
// the restore path reads a product back from exactly these keys, so a green anchor
// here proves the fact the restart reads.
const (
	productFactRequest = "compress_request"
	productFactKey     = "compress_key"
	productFactText    = "compress_text"
	productFactCovered = "compress_covered"
)

// productFactCoveredSeparator separates the covered keys one product fact states,
// as the durable chain spells the list.
const productFactCoveredSeparator = "\n"

// firstCompressTurnInput is the entry the first task turn of a compress anchor
// opens with: the material a product that folded the turn away stands for.
const firstCompressTurnInput = event.EventID("00-0-in")

// compressProductFact is one compress product fact as the chain states it.
type compressProductFact struct {
	// Request is the judgment the product answers.
	Request event.EventID
	// Key is the product key the projection carries the entry under.
	Key event.EventID
	// Text is the product text the projection presents.
	Text string
}

// compressTurnLegs reports the four legs one task turn commits: the input that
// opens it, the process detail a fold consumes and the output that closes it.
func compressTurnLegs(turn int) []struct {
	position string
	typ      string
	summary  string
} {
	return []struct {
		position string
		typ      string
		summary  string
	}{
		{"0-in", event.TypeExternalInput, fmt.Sprintf("ask %02d", turn)},
		{"1-plan", event.TypeThinkingPlan, fmt.Sprintf("plan %02d", turn)},
		{"2-call", event.TypeActionCommand, fmt.Sprintf("call %02d", turn)},
		{"3-out", event.TypeAgentOutput, fmt.Sprintf("answer %02d", turn)},
	}
}

// compressBody reports the original text one leg carries: long enough that a few
// turns fill a small window, and distinct per leg so a body the fold consumed is
// recognisable on the wire.
func compressBody(turn int, position string) string {
	return strings.Repeat(fmt.Sprintf("compress 正文 %s %02d。", position, turn), 12)
}

// commitCompressTurn commits one task turn under the run, in commit order.
func commitCompressTurn(t *testing.T, ctx context.Context, run *assembly.Run, addr event.Address, turn int) {
	t.Helper()
	base := time.Date(2026, 10, 20, 8, 0, 0, 0, time.UTC)
	for position, leg := range compressTurnLegs(turn) {
		if _, err := run.CommitToSession(ctx, addr, event.Event{
			Key:       event.EventID(fmt.Sprintf("%02d-%s", turn, leg.position)),
			Type:      leg.typ,
			Timestamp: base.Add(time.Duration(turn*10+position) * time.Minute),
			Meta:      map[string]string{event.MetaKeyEventSummary: leg.summary},
			Message:   model.Message{Role: model.RoleUser, Content: compressBody(turn, leg.position)},
		}); err != nil {
			t.Fatalf("commit turn %d leg %s: %v", turn, leg.position, err)
		}
	}
}

// compressFactsOf reports the facts of one frozen type one session chain holds,
// in commit order.
func compressFactsOf(run *assembly.Run, session event.SessionID, factType string) []event.Event {
	var out []event.Event
	for _, evt := range run.SessionFacts(event.Address{SessionID: session}) {
		if evt.Type == factType {
			out = append(out, evt)
		}
	}
	return out
}

// compressProductsOf reports the product facts one session chain holds, in
// commit order, beside the request identities they answer.
func compressProductsOf(t *testing.T, run *assembly.Run, session event.SessionID) ([]compressProductFact, map[event.EventID]int) {
	t.Helper()
	facts := compressFactsOf(run, session, event.CompressProductType)
	products := make([]compressProductFact, 0, len(facts))
	answers := map[event.EventID]int{}
	for _, evt := range facts {
		request := event.EventID(evt.Meta[productFactRequest])
		key := event.EventID(evt.Meta[productFactKey])
		if request == "" || key == "" {
			t.Fatalf("the product fact %s states no judgment or no product key: %v", evt.Key, evt.Meta)
		}
		products = append(products, compressProductFact{Request: request, Key: key, Text: evt.Meta[productFactText]})
		answers[request]++
	}
	return products, answers
}

// compressChainProductsOf reports the product facts the durable chain of one
// session holds, in commit order: every product the folds filed, including the
// ones a later fold promoted, which the projection reads through the summary that
// covers them rather than under their own key.
func compressChainProductsOf(t *testing.T, root string, session event.SessionID) []compressProductFact {
	t.Helper()
	facts := compressChainFactsOf(t, root, session)
	products := make([]compressProductFact, 0, len(facts))
	for _, evt := range facts {
		if evt.Type != event.CompressProductType {
			continue
		}
		key := event.EventID(evt.Meta[productFactKey])
		if key == "" {
			t.Fatalf("the product fact %s of the chain states no product key: %v", evt.Key, evt.Meta)
		}
		products = append(products, compressProductFact{
			Request: event.EventID(evt.Meta[productFactRequest]),
			Key:     key,
			Text:    evt.Meta[productFactText],
		})
	}
	return products
}

// compressSyntheticKeysOf reports the synthetic product keys one session's
// projection carries, sorted.
func compressSyntheticKeysOf(t *testing.T, run *assembly.Run, session event.SessionID) []event.EventID {
	t.Helper()
	entries, held := run.ReplayEntries(session)
	if !held {
		t.Fatalf("session %q registered no projection", session)
	}
	keys := make([]event.EventID, 0, len(entries))
	for _, entry := range entries {
		if replay.SyntheticKey(entry.Key) {
			keys = append(keys, entry.Key)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	return keys
}

// compressRequestIDsOf reports the judgment identities one session chain holds.
func compressRequestIDsOf(run *assembly.Run, session event.SessionID) map[event.EventID]bool {
	ids := map[event.EventID]bool{}
	for _, evt := range compressFactsOf(run, session, event.CompressRequestType) {
		ids[evt.Key] = true
	}
	return ids
}

// compressChainFactsOf reads the compress facts one storage root holds for one
// session chain, in commit order: the judgments and the products the chain
// recorded, read from the durable chain itself rather than from the resident
// window.
func compressChainFactsOf(t *testing.T, root string, session event.SessionID) []event.Event {
	t.Helper()
	tier, err := ledger.OpenTier(context.Background(), ledger.StorageConfig{
		Type: ledger.StorageLocalFile,
		Root: root,
	})
	if err != nil {
		t.Fatalf("open the storage tier of %s: %v", root, err)
	}
	defer tier.Close()
	stored, err := tier.Segments.Events(context.Background())
	if err != nil {
		t.Fatalf("read the event chain of %s: %v", root, err)
	}
	out := make([]event.Event, 0, len(stored))
	for _, one := range stored {
		body, err := memory.DecodeEventBody(one.Body)
		if err != nil {
			t.Fatalf("decode the committed event %s of %s: %v", one.Key, root, err)
		}
		evt := body.Event()
		evt.Key = one.Key
		if evt.Type != event.CompressRequestType && evt.Type != event.CompressProductType {
			continue
		}
		if sessionOfEvent(evt) != session {
			continue
		}
		out = append(out, evt)
	}
	return out
}

// compressChainIdentities renders the compress facts of one chain for a
// comparison: the frozen type beside the fact key, sorted, so two reads of the
// same chain compare entry for entry.
func compressChainIdentities(facts []event.Event) []string {
	out := make([]string, 0, len(facts))
	for _, fact := range facts {
		out = append(out, fact.Type+" "+string(fact.Key))
	}
	sort.Strings(out)
	return out
}

// compressProductKeysOf reports the product entry keys the compress product
// facts name, which is the key the projection presents the product under.
func compressProductKeysOf(facts []event.Event) map[event.EventID]bool {
	out := map[event.EventID]bool{}
	for _, fact := range facts {
		if fact.Type != event.CompressProductType {
			continue
		}
		if key := event.EventID(fact.Meta[productFactKey]); key != "" {
			out[key] = true
		}
	}
	return out
}

// sessionOfEvent reports the session chain one event states, read from the
// addresses the event carries in the order the chain records them.
func sessionOfEvent(evt event.Event) event.SessionID {
	for _, addr := range []event.Address{evt.Owner, evt.Target, evt.Source} {
		if addr.SessionID != "" {
			return addr.SessionID
		}
	}
	return ""
}

// compressDigestOf reports a stable digest of one projection's entries, so an
// anchor reads whether a judgment rewrote the material at all.
func compressDigestOf(entries []replay.ProjectionEntry) string {
	var out strings.Builder
	for _, entry := range entries {
		out.WriteString(string(entry.Key))
		out.WriteByte('=')
		out.WriteString(entry.Content)
		out.WriteByte('\n')
	}
	return out.String()
}

// foldFace is the address face one test hands the age fold plugin directly: the
// projection and window of one chain beside the judgments and the checkpoint
// requests the plugin files.
type foldFace struct {
	projection map[event.Address]*replay.ReplayProjection
	window     assembly.FoldWindow
	owners     map[event.EventID]event.Address
	filed      []event.CompressRequest
	requested  []event.Address
}

// SessionOf reports the agent session chain one committed fact belongs to.
func (f *foldFace) SessionOf(_ context.Context, id event.EventID) (event.Address, bool) {
	addr, held := f.owners[id]
	return addr, held
}

// ProjectionOf reports the projection and window one chain registered.
func (f *foldFace) ProjectionOf(_ context.Context, addr event.Address) (*replay.ReplayProjection, assembly.FoldWindow, bool) {
	projection, held := f.projection[addr]
	return projection, f.window, held
}

// RequestCheckpoint records one checkpoint request the fold answered.
func (f *foldFace) RequestCheckpoint(_ context.Context, addr event.Address) {
	f.requested = append(f.requested, addr)
}

// FileCompressRequest files one judgment the fold answered.
func (f *foldFace) FileCompressRequest(_ context.Context, _ event.Address, request event.CompressRequest, _ assembly.FoldWindow) error {
	f.filed = append(f.filed, request)
	return nil
}

// TestCompressRequestIsFiledWithoutExecution is the negative anchor of the three-stage split: a host mounting no consumer files no product.
//   - the producer files one compress request per product the fold would mint
//   - the producer folds nothing itself: the projection stands exactly as it stood
//   - no consumer is mounted, so no product is filed and the observation answers no error
//
// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
func TestCompressRequestIsFiledWithoutExecution(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	projection := replay.NewReplayProjection()
	for turn := 0; turn < 4; turn++ {
		for _, leg := range compressTurnLegs(turn) {
			projection.Append(ctx, replay.ProjectionEntry{
				Key:     event.EventID(fmt.Sprintf("%02d-%s", turn, leg.position)),
				Type:    leg.typ,
				Summary: leg.summary,
				Content: compressBody(turn, leg.position),
				Time:    time.Date(2026, 10, 20, 8, turn, 0, 0, time.UTC),
			})
		}
	}
	before := compressDigestOf(projection.Entries())
	face := &foldFace{
		projection: map[event.Address]*replay.ReplayProjection{{SessionID: "session-compat"}: projection},
		window: assembly.FoldWindow{
			ContextWindow:     100,
			CompressThreshold: config.DefaultCompressThreshold,
			KeepRecentTasks:   config.DefaultKeepRecentTasks,
		},
		owners: map[event.EventID]event.Address{"evt-compat": {SessionID: "session-compat"}},
	}
	plugin := assembly.NewAgeFoldPlugin(face)
	if err := plugin.ObserveCommit(ctx, "evt-compat"); err != nil {
		t.Fatalf("the producer refused the commit although no consumer is mounted: %v", err)
	}
	if len(face.filed) == 0 {
		t.Fatalf("the producer filed no judgment although the projection carries %d entries over the window", len(projection.Entries()))
	}
	if after := compressDigestOf(projection.Entries()); after != before {
		t.Fatalf("the producer folded the material itself: the projection changed under a host that mounts no consumer")
	}
	t.Logf("[compress 1] negative: a producer beside no consumer filed %d judgment(s) and left the %d-entry projection untouched", len(face.filed), len(projection.Entries()))
}

// TestCompressPipelineJudgesThenExecutes anchors the three stages of compression over the public commit entry.
//   - the age fold files a compress request for every product the material is due
//   - the consumer executes each judgment and files the compress product beside it
//   - the chain is append-only, so its whole account holds both product kinds, while the projection presents the products the last fold minted
//   - every synthetic entry of the projection is answered by a product fact, so no stage mints a product of its own
//   - one request answers exactly one product, and a later commit files no second one
//   - the window after the later commits is what this anchor judges: a fold that re-summarizes earlier products releases the facts behind it
//
// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
func TestCompressPipelineJudgesThenExecutes(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	storage := ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: t.TempDir()}
	provider := &entryModel{name: "model-a", answer: func(*model.Request) *model.Response {
		return entryFinalTurn("the compress answer")
	}}
	decl := &config.Declaration{
		Entry: "agent-a",
		Agents: []config.AgentSpec{{
			ID:            "agent-a",
			Model:         "model-a",
			ContextWindow: 100,
		}},
	}
	run, err := assembly.Assemble(ctx, decl, map[event.AgentID]assembly.NativeAgent{
		"agent-a": {Model: provider},
	}, assembly.WithGovernance(passPolicy{}), assembly.WithStorage(storage))
	if err != nil {
		t.Fatalf("assemble the runtime: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := run.Close(ctx, agent.CloseRequest{Deadline: time.Now().Add(20 * time.Second)}); err != nil {
			t.Errorf("close the compress runtime: %v", err)
		}
	})
	addr := event.Address{AgentID: "agent-a", SessionID: "session-compress-pipeline"}
	const turns = 6
	for turn := 0; turn < turns; turn++ {
		commitCompressTurn(t, ctx, run, addr, turn)
	}
	products, answers := compressProductsOf(t, run, addr.SessionID)
	if len(products) == 0 {
		t.Fatalf("the executed judgments filed no compress product after %d turn(s), so consumption never ran", turns)
	}
	requests := compressRequestIDsOf(run, addr.SessionID)
	if len(requests) == 0 {
		t.Fatal("the fold filed no compress request, so no product could have answered one")
	}
	for _, product := range products {
		if !requests[product.Request] {
			t.Fatalf("the product %s answers the judgment %s the chain never filed", product.Key, product.Request)
		}
	}
	for request, answered := range answers {
		if answered != 1 {
			t.Fatalf("the judgment %s answers %d product(s), want at most one", request, answered)
		}
	}
	synthetic := compressSyntheticKeysOf(t, run, addr.SessionID)
	if len(synthetic) == 0 {
		t.Fatal("the executed judgments left the projection unfolded: it carries no synthetic entry")
	}
	answered := map[event.EventID]bool{}
	for _, product := range products {
		answered[product.Key] = true
	}
	for _, key := range synthetic {
		if !answered[key] {
			t.Fatalf("the projection carries the synthetic entry %s that no product fact answers: a stage minted a product of its own: %v", key, synthetic)
		}
	}
	filedProducts, filedRequests := len(products), len(requests)
	for turn := turns; turn < turns+2; turn++ {
		commitCompressTurn(t, ctx, run, addr, turn)
	}
	afterProducts, afterAnswers := compressProductsOf(t, run, addr.SessionID)
	if len(afterProducts) == 0 {
		t.Fatalf("the later commits left the resident window holding no product at all, so the fold form stopped presenting")
	}
	seen := map[event.EventID]bool{}
	for _, product := range afterProducts {
		if seen[product.Key] {
			t.Fatalf("the later commits filed the product %s twice, want one line per product", product.Key)
		}
		seen[product.Key] = true
	}
	for request, answered := range afterAnswers {
		if answered != 1 {
			t.Fatalf("the judgment %s answers %d product(s) after further commits, want at most one", request, answered)
		}
	}
	before := map[event.EventID]bool{}
	for _, product := range products {
		before[product.Key] = true
	}
	for _, product := range afterProducts {
		if before[product.Key] {
			continue
		}
		if _, reobserved := answers[product.Request]; reobserved {
			t.Fatalf("the later commits re-answered the judgment %s with the product %s, want the one product it already had", product.Request, product.Key)
		}
	}
	if report, closeErr := run.Close(ctx, agent.CloseRequest{Deadline: time.Now().Add(20 * time.Second)}); closeErr != nil {
		t.Fatalf("close the compress runtime before reading its chain: %v", closeErr)
	} else if report.Outcome != agent.CloseQuiesced {
		t.Fatalf("close of the compress runtime = (%+v), want the run at rest before the chain read", report)
	}
	onChain := compressChainProductsOf(t, storage.Root, addr.SessionID)
	if len(onChain) < 2 {
		t.Fatalf("the chain carries %d product(s) after %d turn(s), want the segment fold and the history summary both executed", len(onChain), turns)
	}
	if !compressCoversBothKinds(onChain) {
		t.Fatalf("the products %v the chain holds state no segment fold and no history summary: one product kind never reached the chain", keysOfProducts(onChain))
	}
	t.Logf("[compress 2] chain: %d request(s) -> %d product(s) -> %d synthetic entr(ies); later commits filed no second product for any existing judgment",
		filedRequests, filedProducts, len(synthetic))
}

// TestCompressProductRestoresAfterRestart is the restore anchor: a restarted run presents the products the chain holds and folds nothing again.
//   - the commits under a budgeted window fold the projection and file the products they executed
//   - a second assembly over the same storage restores the same product keys, key for key
//   - the restart files no judgment and no product: the fold form is read, never re-derived
//   - both claims are read from the chain, not the window: the resident ledger holds only the band the projection presents
//   - the next real request names the restored product by key, which stands for the first turn, and carries none of the raw detail the product consumed
//
// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
func TestCompressProductRestoresAfterRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	storage := ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: t.TempDir()}
	decl := &config.Declaration{
		Entry:  "agent-a",
		Agents: []config.AgentSpec{{ID: "agent-a", Model: "model-a", ContextWindow: 200}},
	}
	newAgents := func(provider *entryModel) map[event.AgentID]assembly.NativeAgent {
		return map[event.AgentID]assembly.NativeAgent{"agent-a": {Model: provider}}
	}
	first := &entryModel{name: "model-a", answer: func(req *model.Request) *model.Response {
		return compressAnswerOf(*req, "the first-boot answer")
	}}
	run, err := assembly.Assemble(ctx, decl, newAgents(first), assembly.WithGovernance(passPolicy{}), assembly.WithStorage(storage))
	if err != nil {
		t.Fatalf("assemble the durable runtime: %v", err)
	}
	addr := event.Address{AgentID: "agent-a", SessionID: "session-compress-restore"}
	const turns = 6
	for turn := 0; turn < turns; turn++ {
		commitCompressTurn(t, ctx, run, addr, turn)
	}
	online := compressSyntheticKeysOf(t, run, addr.SessionID)
	if len(online) == 0 {
		t.Fatalf("the commits folded nothing under the 100-token window, so there is no product to restore")
	}
	products, _ := compressProductsOf(t, run, addr.SessionID)
	if len(products) == 0 {
		t.Fatal("the fold filed its judgment but no consumer product reached the chain, so a restart has nothing to restore")
	}
	backed := map[event.EventID]bool{}
	for _, product := range products {
		backed[product.Key] = true
	}
	for _, key := range online {
		if !backed[key] {
			t.Fatalf("the projection carries the synthetic entry %s that no product fact answers: the fold form was minted without a product", key)
		}
	}

	probe := &entryModel{name: "model-a", answer: func(req *model.Request) *model.Response {
		return compressAnswerOf(*req, "the restarted answer")
	}}
	if report, closeErr := run.Close(ctx, agent.CloseRequest{Deadline: time.Now().Add(20 * time.Second)}); closeErr != nil {
		t.Fatalf("close the first assembly before the restart: %v", closeErr)
	} else if report.Outcome != agent.CloseQuiesced {
		t.Fatalf("close of the first assembly = (%+v), want the run at rest so the root it wrote reaches the restart", report)
	}
	chainBefore := compressChainFactsOf(t, storage.Root, addr.SessionID)
	restarted, err := assembly.Assemble(ctx, decl, newAgents(probe), assembly.WithGovernance(passPolicy{}), assembly.WithStorage(storage))
	if err != nil {
		t.Fatalf("restart over the same storage: %v", err)
	}
	restored := compressSyntheticKeysOf(t, restarted, addr.SessionID)
	if strings.Join(keysOfEventIDs(restored), "|") != strings.Join(keysOfEventIDs(online), "|") {
		t.Fatalf("the restart restored the products %v, want the %v the chain holds: the fold form is read from the facts, never re-folded", restored, online)
	}
	chainAfter := compressChainFactsOf(t, storage.Root, addr.SessionID)
	backedOnChain := compressProductKeysOf(chainAfter)
	for _, key := range restored {
		if !backedOnChain[key] {
			t.Fatalf("the restarted projection presents %s, which no compress product fact of the chain answers: the fold form was minted by the restore", key)
		}
	}
	if got, want := compressChainIdentities(chainAfter), compressChainIdentities(chainBefore); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("the restart recorded the compress facts %v, want the %v the process before it filed: a restore re-derives no judgment and mints no second product", got, want)
	}

	if _, err := restarted.Invoke(ctx, assembly.InvokeRequest{
		InvocationID: "inv-compress-probe",
		Address:      addr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "the compress probe input"}},
	}); err != nil {
		t.Fatalf("drive the probe turn after the restart: %v", err)
	}
	if _, err := restarted.Close(ctx, agent.CloseRequest{Deadline: time.Now().Add(20 * time.Second)}); err != nil {
		t.Fatalf("close the restarted assembly before reading its chain: %v", err)
	}
	recorded := probe.recorded()
	request := compressFormalRequestOf(t, recorded)
	wire := compressWireOf(request)
	covered := compressCoveredKeysOf(t, storage.Root, addr.SessionID)
	named := make([]event.EventID, 0, len(products))
	for _, product := range products {
		if strings.Contains(wire, string(product.Key)) {
			named = append(named, product.Key)
		}
	}
	if len(named) == 0 {
		t.Fatalf("the request after the restart names none of the %d restored product(s), so the restore never reached the wire: %v", len(products), wire)
	}
	reachesFirst := false
	for _, key := range named {
		if compressStandsFor(covered, key, firstCompressTurnInput) {
			reachesFirst = true
		}
	}
	if !reachesFirst {
		t.Fatalf("the request after the restart names the product(s) %v and none of them stands for the first turn, so the restored form is incomplete: %v", named, keysOfEventIDs(restored))
	}
	if strings.Contains(wire, compressBody(0, "1-plan")) {
		t.Fatalf("the request after the restart carries the raw process detail %q the fold consumed, so the projection was re-folded or never restored", compressBody(0, "1-plan"))
	}
	t.Logf("[compress 3] consumer: %d product(s) restored key for key (%v); the probe request names %d of them and stands for the first turn, with no raw detail", len(restored), restored, len(named))
}

// compressCoveredKeysOf reports the entry keys each compress product of one
// session's chain covers, read from the product facts themselves: a summary
// stands for the material it covers by key and never re-carries its text, so
// this is how a check reads what a product the wire names stands for.
func compressCoveredKeysOf(t *testing.T, root string, session event.SessionID) map[event.EventID][]event.EventID {
	t.Helper()
	covered := map[event.EventID][]event.EventID{}
	for _, evt := range compressChainFactsOf(t, root, session) {
		if evt.Type != event.CompressProductType {
			continue
		}
		key := event.EventID(evt.Meta[productFactKey])
		if key == "" {
			continue
		}
		keys := make([]event.EventID, 0, 4)
		for _, part := range strings.Split(evt.Meta[productFactCovered], productFactCoveredSeparator) {
			if part == "" {
				continue
			}
			keys = append(keys, event.EventID(part))
		}
		covered[key] = keys
	}
	return covered
}

// compressStandsFor reports whether one product key stands for the named entry,
// following the covered keys through the products a later fold promoted.
func compressStandsFor(covered map[event.EventID][]event.EventID, key, want event.EventID) bool {
	seen := map[event.EventID]bool{}
	pending := []event.EventID{key}
	for len(pending) > 0 {
		at := pending[0]
		pending = pending[1:]
		if at == want {
			return true
		}
		if seen[at] {
			continue
		}
		seen[at] = true
		pending = append(pending, covered[at]...)
	}
	return false
}

// compressWireOf renders every message content of one served request in message
// order, so a presence check reads exactly what the wire carried.
func compressWireOf(request model.Request) string {
	var out strings.Builder
	for _, message := range request.Messages {
		out.WriteString(message.Content)
		out.WriteByte('\n')
	}
	return out.String()
}

// compressFormalRequestOf reports the first request one served sequence carries
// that is the decision of a turn rather than a band summary: the fold asks the
// session's own model for the gist of its oldest band, and that request reaches
// the same endpoint beside the decision the turn drives.
func compressFormalRequestOf(t *testing.T, recorded []model.Request) model.Request {
	t.Helper()
	if len(recorded) == 0 {
		t.Fatal("the restarted run served no model request, so the restored projection never reached the wire")
	}
	for _, request := range recorded {
		if _, summary := bandSummaryRequestMaterial(request); summary {
			continue
		}
		return request
	}
	t.Fatalf("the restarted run served %d band summary request(s) and no decision, so no turn reached the wire", len(recorded))
	return model.Request{}
}

// compressAnswerOf answers one native request of a compress anchor: a band
// summary is answered with the reads it was handed, and every other request is
// the decision the turn drives.
func compressAnswerOf(request model.Request, decision string) *model.Response {
	if material, summary := bandSummaryRequestMaterial(request); summary {
		return entryFinalTurn(bandSummaryGist(material))
	}
	return entryFinalTurn(decision)
}

// compressCoversBothKinds reports whether the products state both product kinds:
// the segment fold of a new-band turn and the history summary of the older bands.
func compressCoversBothKinds(products []compressProductFact) bool {
	segment, summary := false, false
	for _, product := range products {
		switch {
		case strings.HasPrefix(string(product.Key), "-seg-"):
			segment = true
		case strings.HasPrefix(string(product.Key), "-hist-"):
			summary = true
		}
	}
	return segment && summary
}

// keysOfProducts renders one product key sequence for a comparison message.
func keysOfProducts(products []compressProductFact) []string {
	out := make([]string, 0, len(products))
	for _, product := range products {
		out = append(out, string(product.Key))
	}
	return out
}

// keysOfEventIDs renders one key sequence for a comparison message.
func keysOfEventIDs(keys []event.EventID) []string {
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		out = append(out, string(key))
	}
	return out
}
