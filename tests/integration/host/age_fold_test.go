package host

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/assembly"
	"github.com/SpellingDragon/tagent/memory/replay"
)

// TestRebuildRefoldsIdempotent checks deterministic refolding across restarts.
func TestRebuildRefoldsIdempotent(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	mock := newCompressMockServer(t)
	root := t.TempDir()
	dataDir := filepath.Join(root, "journal")
	cfgPath := writeCompressHostConfig(t, root, dataDir, mock.endpoint(), 260, 2, 0.75)
	addr := event.Address{AgentID: "user", SessionID: "age-fold-idempotent-session"}

	turnText := func(turn int) string {
		return fmt.Sprintf("FOLD-%02d-HEAD %s FOLD-%02d-TAIL-VERBATIM", turn, strings.Repeat("history ", 26), turn)
	}

	host1, err := assembly.Boot(cfgPath, assembly.WithSender(&hostRecordingSender{}))
	if err != nil {
		t.Fatalf("initial assembly.Boot failed: %v", err)
	}
	for turn := 1; turn <= 4; turn++ {
		if _, err := host1.Invoke(ctx, assembly.InvokeRequest{
			InvocationID: event.InvocationID(fmt.Sprintf("inv-seed-%02d", turn)),
			Address:      addr,
			Input:        []model.Message{{Role: model.RoleUser, Content: turnText(turn)}},
		}); err != nil {
			_ = host1.Close(ctx)
			t.Fatalf("seed turn %d Invoke failed: %v", turn, err)
		}
	}
	if err := host1.Close(ctx); err != nil {
		t.Fatalf("host1.Close failed: %v", err)
	}

	probeMessages := func(label string, invID event.InvocationID) []capturedChatMessage {
		t.Helper()
		booted, bootErr := assembly.Boot(cfgPath, assembly.WithSender(&hostRecordingSender{}))
		if bootErr != nil {
			t.Fatalf("%s assembly.Boot failed: %v", label, bootErr)
		}
		defer func() {
			if closeErr := booted.Close(ctx); closeErr != nil {
				t.Errorf("%s Close failed: %v", label, closeErr)
			}
		}()
		res, invErr := booted.Invoke(ctx, assembly.InvokeRequest{
			InvocationID: invID,
			Address:      addr,
			Input:        []model.Message{{Role: model.RoleUser, Content: "PROBE-TURN-INPUT"}},
		})
		if invErr != nil {
			t.Fatalf("%s Invoke failed: %v", label, invErr)
		}
		if res.Terminal != model.KindCompleted {
			t.Fatalf("%s terminal = %v, want completed", label, res.Terminal)
		}
		return mock.lastMessages(t)
	}

	firstRestart := probeMessages("first-restart", "inv-probe-1")
	firstBody := nonSystemContents(firstRestart)
	if len(firstBody) < 2 {
		t.Fatalf("first restart messages too short: %+v", firstBody)
	}
	if containsSubstring(firstBody, "FOLD-01-TAIL-VERBATIM") || containsSubstring(firstBody, "FOLD-02-TAIL-VERBATIM") {
		t.Fatalf("first restart failed to fold older turns 1..2: %+v", firstBody)
	}
	for _, kept := range []string{"FOLD-03-TAIL-VERBATIM", "FOLD-04-TAIL-VERBATIM", "PROBE-TURN-INPUT"} {
		if !containsSubstring(firstBody, kept) {
			t.Fatalf("first restart missing recent/in-flight content %q: %+v", kept, firstBody)
		}
	}

	secondRestart := probeMessages("second-restart", "inv-probe-2")
	secondBody := nonSystemContents(secondRestart)
	if !containsSubstring(secondBody, "FOLD-04-TAIL-VERBATIM") || !containsSubstring(secondBody, "PROBE-TURN-INPUT") {
		t.Fatalf("second restart missing expected kept turns: %+v", secondBody)
	}
	if containsSubstring(secondBody, "FOLD-01-TAIL-VERBATIM") || containsSubstring(secondBody, "FOLD-02-TAIL-VERBATIM") || containsSubstring(secondBody, "FOLD-03-TAIL-VERBATIM") {
		t.Fatalf("second restart leaked folded older turn verbatim tail: %+v", secondBody)
	}

	host3, err := assembly.Boot(cfgPath, assembly.WithSender(&hostRecordingSender{}))
	if err != nil {
		t.Fatalf("third assembly.Boot failed: %v", err)
	}
	defer func() {
		if closeErr := host3.Close(ctx); closeErr != nil {
			t.Errorf("host3.Close failed: %v", closeErr)
		}
	}()
	facts := host3.Run().SessionFacts(addr)
	if len(facts) == 0 {
		t.Fatal("restarted host reported empty session facts")
	}
	foldOnce := func() []replay.ProjectionEntry {
		proj := replay.NewReplayProjection()
		for _, evt := range facts {
			proj.Append(ctx, replay.ProjectionEntry{
				Key:     evt.Key,
				Type:    evt.Type,
				Summary: evt.Meta[event.MetaKeyEventSummary],
				Content: evt.Message.Content,
				Time:    evt.Timestamp.UTC(),
			})
		}
		plan := replay.AgeFoldPlan{KeepRecent: 2, VolumeThreshold: 1}
		for range 2 {
			rep, foldErr := proj.FoldByAge(ctx, plan)
			if foldErr != nil {
				t.Fatalf("FoldByAge failed: %v", foldErr)
			}
			if !rep.Triggered {
				break
			}
		}
		return proj.Entries()
	}
	entriesA := foldOnce()
	entriesB := foldOnce()
	if !reflect.DeepEqual(entriesA, entriesB) {
		t.Fatalf("repeated projection refold diverged:\nfirst=%+v\nsecond=%+v", entriesA, entriesB)
	}
}
