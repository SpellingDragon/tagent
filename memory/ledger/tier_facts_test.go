// 契约: docs/wiki/reliability/durable-delivery.md#envelope-states
package ledger

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// TestTierFactsUsesTaskSourceSession requires the source address of a task record to reach its physical WAL.
func TestTierFactsUsesTaskSourceSession(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	tier, err := OpenTier(ctx, StorageConfig{Type: StorageJournal, Root: root, WriteRights: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tier.Close()
	var log durable.FactLog = TierFactLog(tier)
	for _, addr := range []event.Address{{AgentID: "agent-a", SessionID: "session-a"}, {AgentID: "agent-a", SessionID: "session-b"}} {
		body, err := task.EncodeTaskRecord(task.TaskRecord{Spec: task.Spec{Source: addr}})
		if err != nil {
			t.Fatal(err)
		}
		if err := log.Put(ctx, durable.Session(addr), "task-"+string(addr.SessionID), body); err != nil {
			t.Fatalf("commit the task of %v: %v", addr, err)
		}
	}
	logs := 0
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && entry.Name() == "journal.log" {
			logs++
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if logs != 2 {
		t.Fatalf("two task sources produced %d WAL file(s), want one per source session", logs)
	}
}
