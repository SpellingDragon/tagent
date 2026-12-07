// The address anchors of the fold: two agents that share one session id fold,
// judge, summarize, checkpoint and read notices over the chain their own agent
// address names, and one agent's binding change moves no other agent's chain.
//
// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
package assembly

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/replay"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// addressFoldSpecs renders the declaration of the two agents a case runs: every
// agent names the window the caller gives it, in agent order so one declaration
// renders one fingerprint.
func addressFoldSpecs(windows map[event.AgentID]int) []config.AgentSpec {
	specs := make([]config.AgentSpec, 0, len(windows))
	for _, id := range []event.AgentID{"agent-a", "agent-b"} {
		window, named := windows[id]
		if !named {
			continue
		}
		specs = append(specs, config.AgentSpec{ID: string(id), Model: "model-" + string(id), ContextWindow: window})
	}
	return specs
}

// addressFoldRun assembles the two-agent run a case reads: agent-a and agent-b
// each declare their own window and serve their own model, so one case reads what
// each agent's chain does under its own declaration.
func addressFoldRun(t *testing.T, ctx context.Context, windows map[event.AgentID]int, models map[event.AgentID]*snapshotTestModel, opts ...Option) (*Run, map[event.AgentID]NativeAgent) {
	t.Helper()
	natives := make(map[event.AgentID]NativeAgent, len(windows))
	for id := range windows {
		served := models[id]
		if served == nil {
			t.Fatalf("the fixture names no model for %s", id)
		}
		natives[id] = NativeAgent{Model: served}
	}
	options := append([]Option{WithGovernance(snapshotTestGovernance{})}, opts...)
	run, err := Assemble(ctx, &config.Declaration{Entry: "agent-a", Agents: addressFoldSpecs(windows)}, natives, options...)
	if err != nil {
		t.Fatalf("assemble the two-agent run: %v", err)
	}
	return run, natives
}

// addressFoldGistModel answers every request with one fixed text, so a case tells
// which agent's model answered a band summary by the text the chain records.
func addressFoldGistModel(answer string) *snapshotTestModel {
	return &snapshotTestModel{answer: func(*model.Request) *model.Response {
		return &model.Response{Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: answer}}}, Done: true}
	}}
}

// addressFoldGistModels answers the two models one assembled run serves.
func addressFoldGistModels() map[event.AgentID]*snapshotTestModel {
	return map[event.AgentID]*snapshotTestModel{
		"agent-a": addressFoldGistModel("the band of agent-a"),
		"agent-b": addressFoldGistModel("the band of agent-b"),
	}
}

// addressFoldMoveWindow publishes one declaration whose windows differ from the
// one in service and files the binding change the publication made, which is the
// route a hot reload drives: the publication puts the declaration in service and
// the committed change re-windows the chains the named agent already holds.
func addressFoldMoveWindow(t *testing.T, ctx context.Context, run *Run, natives map[event.AgentID]NativeAgent, windows map[event.AgentID]int, moved event.Address) {
	t.Helper()
	outcome, err := run.Publish(ctx, &config.Declaration{Entry: "agent-a", Agents: addressFoldSpecs(windows)}, natives)
	if err != nil {
		t.Fatalf("publish the declaration that moves the window of %s: %v", moved.AgentID, err)
	}
	if outcome.Result != state.PublishApplied {
		t.Fatalf("publication of the moved window = %+v, want the moved binding field applied", outcome)
	}
	change := event.ConfigChangeFor(moved.AgentID, event.ConfigChangeDimensionBinding, outcome.Publication.Generation,
		"the context window of agent "+string(moved.AgentID)+" moved")
	if _, err := run.CommitToSession(ctx, moved, change.Event(time.Now().UTC())); err != nil {
		t.Fatalf("file the binding change of %s: %v", moved.AgentID, err)
	}
}

// addressFoldFactsOfType lists the facts of one frozen type on one agent chain,
// as the run holds them.
func addressFoldFactsOfType(t *testing.T, run *Run, addr event.Address, typ string) []event.Event {
	t.Helper()
	out := make([]event.Event, 0, 4)
	for _, fact := range run.SessionFacts(addr) {
		if fact.Type == typ {
			out = append(out, fact)
		}
	}
	return out
}

// addressFoldBoundary answers the position the ended material of one chain ends
// at, read from the registration that chain holds.
func addressFoldBoundary(t *testing.T, run *Run, addr event.Address) int {
	t.Helper()
	run.mu.Lock()
	held, carried := run.replays[addr]
	run.mu.Unlock()
	if !carried {
		t.Fatalf("the chain %v registered no replay slot", addr)
	}
	return held.endedPrefix()
}

// addressFoldCuts lists the session checkpoints the live chain filed for one full
// address, newest first. The index names the position and the body names the
// owner, so a cut of another agent that shares the session id answers nothing.
func addressFoldCuts(t *testing.T, ctx context.Context, run *Run, addr event.Address) []event.Event {
	t.Helper()
	cuts := make([]event.Event, 0, 1)
	if err := run.tier.Segments.EachIndexNewestFirst(ctx, func(key event.EventID, partition int, _ int64, typ string, _ event.SessionID) error {
		if typ != event.TypeCheckpoint {
			return nil
		}
		stored, held, err := run.tier.Segments.GetEventInPartition(ctx, key, partition)
		if err != nil {
			return err
		}
		if !held {
			return ledger.ErrSegmentBodyMissing
		}
		body, err := memory.DecodeEventBody(stored.Body)
		if err != nil {
			return err
		}
		cut := body.Event()
		cut.Key = key
		if cut.Owner == addr {
			cuts = append(cuts, cut)
		}
		return nil
	}); err != nil {
		t.Fatalf("walk the index for the cuts of %v: %v", addr, err)
	}
	return cuts
}

// addressFoldAwaitCut waits for the filer of one run to file the session
// checkpoint a fold asked for and answers that cut: the request is a signal the
// filer takes on its own goroutine, so the case waits for the fact the production
// filer lands instead of taking a cut of its own.
func addressFoldAwaitCut(t *testing.T, ctx context.Context, run *Run, addr event.Address) event.Event {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		if cuts := addressFoldCuts(t, ctx, run, addr); len(cuts) > 0 {
			return cuts[0]
		}
		if time.Now().After(deadline) {
			t.Fatalf("the fold of %v asked for a session checkpoint and the filer filed none", addr)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// addressFoldCutChains reads the chains one cut's projection slice states.
func addressFoldCutChains(t *testing.T, cut event.Event) []projectionSliceSession {
	t.Helper()
	checkpoint, stated := event.CheckpointOf(cut)
	if !stated {
		t.Fatalf("the cut %s states no readable checkpoint", cut.Key)
	}
	payload := slicePayloadOf(t, checkpoint, checkpointSliceProjection)
	if payload == "" {
		t.Fatalf("the cut %s states no projection slice", cut.Key)
	}
	var wire projectionSliceWire
	if err := json.Unmarshal([]byte(payload), &wire); err != nil {
		t.Fatalf("decode the projection slice of %s: %v", cut.Key, err)
	}
	return wire.Sessions
}

// TestSharedSessionAgentsFoldTheirOwnChains pins the owner of every artifact two agents sharing one session produce.
//
// - two agents share one session id, each under its own window and its own model
// - the binding change of agent-b narrows its window alone
// - the products of agent-b are owned by agent-b, and its history summary is the text its own model answered
// - the session checkpoint agent-b's fold asked for is owned by agent-b and states agent-b's chain alone
// - negative: agent-a files no product, carries no fold product, owes no judgment and its model is never asked
//
// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
func TestSharedSessionAgentsFoldTheirOwnChains(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 240*time.Second)
	defer cancel()
	const (
		wideWindow   = 8000
		narrowWindow = 60
	)
	shared := event.SessionID("session-shared-address-fold")
	a := event.Address{AgentID: "agent-a", SessionID: shared}
	b := event.Address{AgentID: "agent-b", SessionID: shared}
	gistA, gistB := "the band agent-a holds", "the band agent-b holds"
	modelA, modelB := addressFoldGistModel(gistA), addressFoldGistModel(gistB)
	run, natives := addressFoldRun(t, ctx,
		map[event.AgentID]int{a.AgentID: wideWindow, b.AgentID: wideWindow},
		map[event.AgentID]*snapshotTestModel{a.AgentID: modelA, b.AgentID: modelB},
		WithStorage(ledger.StorageConfig{Type: ledger.StorageJournal, Root: t.TempDir()}))
	defer func() {
		run.stopCheckpointFiler()
		_ = run.tier.Close()
	}()

	commitWindowTurns(t, ctx, run, a, 6)
	commitWindowTurns(t, ctx, run, b, 6)
	for _, addr := range []event.Address{a, b} {
		if got := heldReplayWindow(t, run, addr); got.ContextWindow != wideWindow {
			t.Fatalf("the chain %v registered the %+v window, want the %d both agents declared", addr, got, wideWindow)
		}
		if products := addressFoldFactsOfType(t, run, addr, event.CompressProductType); len(products) != 0 {
			t.Fatalf("the chain %v filed %d product(s) inside its own window, want the fold to wait", addr, len(products))
		}
	}

	addressFoldMoveWindow(t, ctx, run, natives, map[event.AgentID]int{a.AgentID: wideWindow, b.AgentID: narrowWindow}, b)
	if got := heldReplayWindow(t, run, b); got.ContextWindow != narrowWindow {
		t.Fatalf("the held window of %v = %+v, want the %d the binding change published", b, got, narrowWindow)
	}
	if got := heldReplayWindow(t, run, a); got.ContextWindow != wideWindow {
		t.Fatalf("the held window of %v = %+v, want the %d it registered: the binding change of agent-b re-windowed another agent's chain", a, got, wideWindow)
	}

	commitWindowTurnsFrom(t, ctx, run, b, 6, 24)
	commitWindowTurnsFrom(t, ctx, run, a, 6, 24)

	products := addressFoldFactsOfType(t, run, b, event.CompressProductType)
	if len(products) < 2 {
		t.Fatalf("the chain %v filed %d product(s) after its window narrowed, want the folds of its own material", b, len(products))
	}
	for _, product := range products {
		if product.Owner != b {
			t.Fatalf("the product %s is owned by %v, want the address whose material folded %v", product.Key, product.Owner, b)
		}
	}
	if filed := addressFoldFactsOfType(t, run, a, event.CompressProductType); len(filed) != 0 {
		t.Fatalf("the chain %v filed %d product(s) beside the fold of agent-b's chain: the judgment reached another agent's material", a, len(filed))
	}
	if summary := historySummaryEntryOf(t, ctx, run, b); summary.Content != gistB {
		t.Fatalf("the summary of %v reads %q, want the %q the model of agent-b answered", b, summary.Content, gistB)
	}
	if asked := askedBandSummaries(modelB); len(asked) == 0 {
		t.Fatal("the model of agent-b was never asked for the band summary of its own chain")
	}
	if asked := askedBandSummaries(modelA); len(asked) != 0 {
		t.Fatalf("the model of agent-a was asked %d time(s) for a band summary, want the address to name the model of the chain it summarizes", len(asked))
	}
	if pending := pendingIdentities(run.compress, a); len(pending) != 0 {
		t.Fatalf("the chain %v owes %d judgment(s), want none: no fold of it fired", a, len(pending))
	}
	projection, window, carried := run.compress.sessions.ProjectionOf(ctx, a)
	if !carried {
		t.Fatalf("the chain %v registered no projection", a)
	}
	if window.ContextWindow != wideWindow {
		t.Fatalf("the projection of %v reads the %+v window, want the %d its declaration names", a, window, wideWindow)
	}
	if volume := len(replay.RenderProjection(projection.Entries())); volume >= window.VolumeThresholdBytes() {
		t.Fatalf("the chain %v renders %d bytes against the %d-byte threshold of its window: the case must keep agent-a inside its own window", a, volume, window.VolumeThresholdBytes())
	}
	for _, entry := range projection.Entries() {
		if entry.Type == replay.ProjectionTypeSegmentFold || entry.Type == replay.ProjectionTypeHistorySummary {
			t.Fatalf("the projection of %v carries the fold product %s of another chain", a, entry.Key)
		}
	}

	cut := addressFoldAwaitCut(t, ctx, run, b)
	if cut.Owner != b {
		t.Fatalf("the session checkpoint %s is owned by %v, want the chain %v whose fold asked for it", cut.Key, cut.Owner, b)
	}
	stated := addressFoldCutChains(t, cut)
	if len(stated) != 1 || stated[0].Agent != string(b.AgentID) || stated[0].Session != string(shared) {
		t.Fatalf("the projection slice of the cut %s states %+v, want the chain %v alone", cut.Key, stated, b)
	}
	if cuts := addressFoldCuts(t, ctx, run, a); len(cuts) != 0 {
		t.Fatalf("the chain %v owns %d session checkpoint(s), want none: no fold of it asked for a cut", a, len(cuts))
	}
}

// TestBindingChangeDuringFoldUsesOneWindowGeneration pins the window an execution folds under after a binding change.
//
// - the fold judges a 60-token window and files the judgments beside the declaration that made them
// - a binding change publishes a wide window before any judgment executes
// - the judgments execute under the window they were judged under
// - negative: the window in effect names no product over that material, so an execution reading it would file nothing
//
// 契约: docs/wiki/platform/org-hot-reload.md#fingerprint
func TestBindingChangeDuringFoldUsesOneWindowGeneration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 240*time.Second)
	defer cancel()
	const (
		judging   = 60
		published = 8000
	)
	addr := event.Address{AgentID: "agent-a", SessionID: "session-binding-generation"}
	run, natives := addressFoldRun(t, ctx,
		map[event.AgentID]int{"agent-a": judging, "agent-b": judging},
		addressFoldGistModels(),
		WithStorage(ledger.StorageConfig{Type: ledger.StorageMemory}))
	defer run.stopCheckpointFiler()

	sessions := run.compress.sessions
	run.compress.sessions = nil
	run.ageFold.setExecutor(nil)
	commitWindowTurns(t, ctx, run, addr, 12)
	judged := pendingIdentities(run.compress, addr)
	if len(judged) == 0 {
		t.Fatalf("the fold filed no judgment over 12 turns of a %d-token window", judging)
	}
	if filed := addressFoldFactsOfType(t, run, addr, event.CompressProductType); len(filed) != 0 {
		t.Fatalf("the run filed %d product(s) beside no executor, want the judgments left for the execution", len(filed))
	}
	judgingWindow := heldReplayWindow(t, run, addr)
	if judgingWindow.ContextWindow != judging {
		t.Fatalf("the judgments were filed under the %+v window, want the %d the declaration named", judgingWindow, judging)
	}
	for _, judgment := range run.compress.pending(addr) {
		if !judgment.windowed {
			t.Fatalf("the judgment %s carries no window: the %+v declaration the fold judged under never reached the consumer, so the execution reads whatever window is in effect instead",
				judgment.request.ID, judgingWindow)
		}
		if judgment.window != judgingWindow {
			t.Fatalf("the judgment %s carries the %+v window, want the %+v it was judged under", judgment.request.ID, judgment.window, judgingWindow)
		}
	}

	addressFoldMoveWindow(t, ctx, run, natives, map[event.AgentID]int{"agent-a": published, "agent-b": judging}, addr)
	if got := heldReplayWindow(t, run, addr); got.ContextWindow != published {
		t.Fatalf("the held window of %v = %+v, want the %d the binding change published", addr, got, published)
	}

	run.compress.sessions = sessions
	projection, current, carried := run.compress.sessions.ProjectionOf(ctx, addr)
	if !carried {
		t.Fatalf("the chain %v registered no projection", addr)
	}
	if current.ContextWindow != published {
		t.Fatalf("the chain %v reads the %+v window, want the %d the binding change published", addr, current, published)
	}
	folded := foldProjectionOf(ctx, projection)
	if named := run.compress.planProducts(ctx, folded, current); len(named) != 0 {
		t.Fatalf("the window in effect now names %d product(s) over the judged material, so the case cannot tell it from the judging window", len(named))
	}
	named := run.compress.planProducts(ctx, folded, judgingWindow)
	for id := range judged {
		if _, stands := named[id]; !stands {
			t.Fatalf("the sequence the execution folds under the %d-token generation names no product for the judgment %s", judging, id)
		}
	}

	if err := run.compress.Execute(ctx, addr); err != nil {
		t.Fatalf("execute the judgments of the %d-token generation: %v", judging, err)
	}
	answered := productsByRequest(t, ctx, run)
	for id := range judged {
		if answered[id] != 1 {
			t.Fatalf("the judgment %s of the %d-token generation is answered by %d product(s), want the one its own window names", id, judging, answered[id])
		}
	}
	if pending := pendingIdentities(run.compress, addr); len(pending) != 0 {
		t.Fatalf("the chain %v still owes %d judgment(s) after the execution", addr, len(pending))
	}
	if filed := len(addressFoldFactsOfType(t, run, addr, event.CompressProductType)); filed == 0 {
		t.Fatal("the execution filed no product: it read the window in effect now, which names none over the judged material")
	}
}

// TestNoticeBoundaryUsesTheFullAddress pins the chain a notice read answers under one shared session.
//
// - two agents share one session id and commit different amounts of material beside their own notice facts
// - each chain reads its own ended-material boundary, and the two positions differ
// - the notice of agent-b is read from agent-b's chain under agent-b's range prefix
// - negative: agent-b's read under agent-a's prefix answers nothing, so the read never falls back to the session's first agent
//
// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
func TestNoticeBoundaryUsesTheFullAddress(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	shared := event.SessionID("session-notice-address")
	a := event.Address{AgentID: "agent-a", SessionID: shared}
	b := event.Address{AgentID: "agent-b", SessionID: shared}
	run, _ := addressFoldRun(t, ctx,
		map[event.AgentID]int{a.AgentID: 8000, b.AgentID: 8000},
		addressFoldGistModels(),
		WithStorage(ledger.StorageConfig{Type: ledger.StorageMemory}))
	defer run.stopCheckpointFiler()

	commitWindowTurns(t, ctx, run, a, 12)
	commitWindowTurns(t, ctx, run, b, 3)

	invA, invB := event.InvocationID("inv-notice-address-a"), event.InvocationID("inv-notice-address-b")
	noticeA := task.Notice{TaskID: "task-notice-address-a", Round: 1, Kind: task.NoticeProgress, Seq: 1}
	noticeB := task.Notice{TaskID: "task-notice-address-b", Round: 1, Kind: task.NoticeProgress, Seq: 1}
	textA, textB := "the notice agent-a recorded", "the notice agent-b recorded"
	keyA, err := run.CommitToSession(ctx, a, addressFoldNotice(a, invA, noticeA, textA))
	if err != nil {
		t.Fatalf("commit the notice of agent-a: %v", err)
	}
	keyB, err := run.CommitToSession(ctx, b, addressFoldNotice(b, invB, noticeB, textB))
	if err != nil {
		t.Fatalf("commit the notice of agent-b: %v", err)
	}

	feed := noticeProjection{run: run}
	boundaryA, held := feed.NoticeBoundary(agent.RequestChain{Address: a})
	if !held {
		t.Fatalf("the chain %v answers no notice read face", a)
	}
	boundaryB, held := feed.NoticeBoundary(agent.RequestChain{Address: b})
	if !held {
		t.Fatalf("the chain %v answers no notice read face", b)
	}
	if boundaryA == boundaryB {
		t.Fatalf("both chains end at the position %d, so the case cannot tell one chain's boundary from the other's", boundaryA)
	}
	if own := addressFoldBoundary(t, run, a); boundaryA != own {
		t.Fatalf("the boundary of %v = %d, want the %d its own chain records", a, boundaryA, own)
	}
	if own := addressFoldBoundary(t, run, b); boundaryB != own {
		t.Fatalf("the boundary of %v = %d, want the %d its own chain records", b, boundaryB, own)
	}

	views, _, carried := feed.NoticesFrom(agent.RequestChain{Address: b}, agent.NoticeFactPrefix(invB), 0)
	if !carried {
		t.Fatalf("the chain %v answers no notice read face", b)
	}
	if len(views) != 1 || views[0].Key != keyB || views[0].Text != textB {
		t.Fatalf("the notice read of %v answered %+v, want the one notice %s of its own chain", b, views, keyB)
	}
	if leaked, _, _ := feed.NoticesFrom(agent.RequestChain{Address: b}, agent.NoticeFactPrefix(invA), 0); len(leaked) != 0 {
		t.Fatalf("the notice read of %v answered %+v under the range of agent-a: the read fell back to another agent's projection", b, leaked)
	}
	own, _, _ := feed.NoticesFrom(agent.RequestChain{Address: a}, agent.NoticeFactPrefix(invA), 0)
	if len(own) != 1 || own[0].Key != keyA || own[0].Text != textA {
		t.Fatalf("the notice read of %v answered %+v, want the one notice %s of its own chain", a, own, keyA)
	}
}

// addressFoldNotice renders one notification as the fact the range commits: the
// identity the notification's own four-tuple names beside the material it records,
// owned by the address whose range read it.
func addressFoldNotice(addr event.Address, inv event.InvocationID, notice task.Notice, text string) event.Event {
	return event.Event{
		Key:       agent.NoticeFactKey(inv, notice),
		Type:      event.TypeFeedback,
		Timestamp: time.Date(2026, 11, 6, 12, 30, 0, 0, time.UTC),
		Meta: map[string]string{
			event.MetaKeyEventSummary: string(notice.Kind),
			event.MetaKeyNoticeKind:   string(notice.Kind),
			event.MetaKeyTaskID:       string(notice.TaskID),
		},
		Message: model.Message{Role: model.RoleUser, Content: text},
		Owner:   addr,
		Source:  addr,
		Target:  addr,
	}
}

// TestRecoveredJudgmentUsesCurrentWindowOrIsSkipped pins the execution a judgment a checkpoint restored is owed.
//
// - a run judges material beside no executor, so its judgments stand on the chain unanswered
// - the process closes and the next one opens the same root under its own declaration
// - the recovered judgments state no window: the cut records the judgment, not the declaration behind it
// - a recovery whose declaration still folds the material answers each judgment with the one product it names
// - negative: a recovery whose declaration names no product over that material leaves every judgment owed
// - the cut of a still chain is held still, so the products this fixture files are read from the active WAL and not from the history log
//
// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
func TestRecoveredJudgmentUsesCurrentWindowOrIsSkipped(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()
	const judging = 60
	for _, c := range []struct {
		name      string
		session   event.SessionID
		recovered int
		executes  bool
	}{
		{"the recovery folds the material under the window it declares now", "session-recovered-judgment", 200, true},
		{"the recovery leaves the judgment owed beside a window that names no product", "session-recovered-skip", 8000, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			addr := event.Address{AgentID: "agent-a", SessionID: c.session}
			judged := addressFoldJudgedChain(t, ctx, root, judging, addr)
			recovered, _ := addressFoldRun(t, ctx,
				map[event.AgentID]int{"agent-a": c.recovered, "agent-b": c.recovered},
				addressFoldGistModels(),
				WithStorage(ledger.StorageConfig{Type: ledger.StorageJournal, Root: root}))
			defer func() {
				recovered.stopCheckpointFiler()
				_ = recovered.tier.Close()
			}()
			recovered.stopCheckpointFiler()

			pending := recovered.compress.pending(addr)
			if len(pending) != len(judged) {
				t.Fatalf("the recovered process owes %d judgment(s), want the %d the judging process filed", len(pending), len(judged))
			}
			for _, judgment := range pending {
				if judgment.windowed {
					t.Fatalf("the recovered judgment %s states the window it was judged under, want the cut to record the judgment alone", judgment.request.ID)
				}
				if !judged[judgment.request.ID] {
					t.Fatalf("the recovered process owes the judgment %s the judging process never filed", judgment.request.ID)
				}
			}

			projection, current, carried := recovered.compress.sessions.ProjectionOf(ctx, addr)
			if !carried {
				t.Fatalf("the recovered chain %v registered no projection", addr)
			}
			if current.ContextWindow != c.recovered {
				t.Fatalf("the recovered chain %v reads the %+v window, want the %d its own declaration names", addr, current, c.recovered)
			}
			folded := foldProjectionOf(ctx, projection)
			namedNow := recovered.compress.planProducts(ctx, folded, current)
			namedJudged := recovered.compress.planProducts(ctx, folded, normalizedWindowOf(judging))
			if c.executes {
				if len(namedNow) != len(judged) {
					t.Fatalf("the recovered declaration names %d product(s) over the judged material, want the %d the judgments answer: the case must open where the declaration still folds", len(namedNow), len(judged))
				}
			} else {
				if len(namedNow) != 0 {
					t.Fatalf("the recovered declaration names %d product(s) over the judged material, want none: the case must open where the declaration names no product", len(namedNow))
				}
				if len(namedJudged) == 0 {
					t.Fatalf("the %d-token generation the judgments were made under names no product either, so the case proves nothing about the window it executes under", judging)
				}
			}

			if err := recovered.compress.Execute(ctx, addr); err != nil {
				t.Fatalf("execute the judgments the recovered chain owes: %v", err)
			}
			answered := productsByRequest(t, ctx, recovered)
			if c.executes {
				for id := range judged {
					if answered[id] != 1 {
						t.Fatalf("the recovered judgment %s is answered by %d product(s), want the one the recovered declaration names", id, answered[id])
					}
				}
				if still := recovered.compress.pending(addr); len(still) != 0 {
					t.Fatalf("the recovered chain still owes %d judgment(s) after the execution", len(still))
				}
				return
			}
			if len(answered) != 0 {
				t.Fatalf("the recovered process answered the judgments beside a declaration that names no product: %v", answered)
			}
			still := recovered.compress.pending(addr)
			if len(still) != len(judged) {
				t.Fatalf("the recovered chain owes %d judgment(s) after the execution, want the %d it owes unanswered", len(still), len(judged))
			}
		})
	}
}

// normalizedWindowOf renders the window one context-window declaration names, with
// the fold settings it left unset read as their declaration defaults.
func normalizedWindowOf(tokens int) FoldWindow {
	return foldWindowOf(config.AgentSpec{ID: "agent-a", ContextWindow: tokens})
}

// addressFoldJudgedChain commits one windowed chain whose fold judged material
// beside no executor, so the judgments stand on the chain unanswered, and closes
// the process: the batch the cut states is what the next process owes. It answers
// the identities of the judgments it filed.
func addressFoldJudgedChain(t *testing.T, ctx context.Context, root string, window int, addr event.Address) map[event.EventID]bool {
	t.Helper()
	run, _ := addressFoldRun(t, ctx,
		map[event.AgentID]int{"agent-a": window, "agent-b": window},
		addressFoldGistModels(),
		WithStorage(ledger.StorageConfig{Type: ledger.StorageJournal, Root: root}))
	sessions := run.compress.sessions
	run.compress.sessions = nil
	run.ageFold.setExecutor(nil)
	commitWindowTurns(t, ctx, run, addr, 12)
	judged := pendingIdentities(run.compress, addr)
	if len(judged) == 0 {
		t.Fatalf("the fold filed no judgment over 12 turns of a %d-token window", window)
	}
	if filed := addressFoldFactsOfType(t, run, addr, event.CompressProductType); len(filed) != 0 {
		t.Fatalf("the judging process filed %d product(s) beside no executor, want the judgments left for the next process", len(filed))
	}
	run.compress.sessions = sessions
	if _, err := run.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(10 * time.Second)}); err != nil {
		t.Fatalf("close the judging process: %v", err)
	}
	return judged
}
