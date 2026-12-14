// 契约: docs/wiki/memory/memory-architecture.md#local-file-kv
package history_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/memory/ledger"
)

func repoRootForHistoryAnchor(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("locate go.mod from %s", dir)
		}
		dir = parent
	}
}

func TestRegisteredPersistentBackendsGuaranteeAtomicBatchAndDirSync(t *testing.T) {
	ctx := context.Background()

	for _, st := range []ledger.StorageType{ledger.StorageLocalFile, ledger.StorageJournal} {
		root := t.TempDir()
		tier, err := ledger.OpenTier(ctx, ledger.StorageConfig{
			Type:        st,
			Root:        root,
			WriteRights: true,
		})
		if err != nil {
			t.Fatalf("OpenTier(%q): %v", st, err)
		}
		if !tier.Capabilities.Durable || !tier.Capabilities.AtomicBatch {
			t.Fatalf("Capabilities(%q) = %+v, want Durable=true AtomicBatch=true", st, tier.Capabilities)
		}
		batch := ledger.Batch{
			Owner: durable.Framework(),
			Puts: []ledger.Pair{
				{Key: fmt.Sprintf("%s:k1", st), Value: []byte("alpha")},
				{Key: fmt.Sprintf("%s:k2", st), Value: []byte("beta")},
			},
		}
		if err := tier.Store.Commit(ctx, batch); err != nil {
			t.Fatalf("Commit(%q): %v", st, err)
		}
		if err := tier.Close(); err != nil {
			t.Fatalf("Close(%q): %v", st, err)
		}

		reopened, err := ledger.OpenTier(ctx, ledger.StorageConfig{Type: st, Root: root})
		if err != nil {
			t.Fatalf("reopen OpenTier(%q): %v", st, err)
		}
		for _, pair := range batch.Puts {
			got, err := reopened.Store.Read(ctx, ledger.Fetch{Key: pair.Key})
			if err != nil || len(got) != 1 || !bytes.Equal(got[0].Value, pair.Value) {
				t.Fatalf("Read(%q, %q) after reopen = (%+v, %v), want %q", st, pair.Key, got, err, pair.Value)
			}
		}
		if err := reopened.Close(); err != nil {
			t.Fatalf("Close reopened(%q): %v", st, err)
		}
	}

	repoRoot := repoRootForHistoryAnchor(t)
	positioningBytes, err := os.ReadFile(filepath.Join(repoRoot, "docs", "storage-durability-positioning.md"))
	if err != nil {
		t.Fatalf("read docs/storage-durability-positioning.md: %v", err)
	}
	positioning := string(positioningBytes)
	for _, stale := range []string{"rustviking", "不承诺 fsync", "不宣称抗掉电", "不是掉电安全", "无 fsync 旋钮"} {
		if strings.Contains(positioning, stale) {
			t.Errorf("docs/storage-durability-positioning.md still contains %q", stale)
		}
	}

	wizardBytes, err := os.ReadFile(filepath.Join(repoRoot, "examples", "wechat-bot", "wizard.sh"))
	if err != nil {
		t.Fatalf("read examples/wechat-bot/wizard.sh: %v", err)
	}
	wizard := string(wizardBytes)
	for _, stale := range []string{"rustviking", "memory.type: file"} {
		if strings.Contains(wizard, stale) {
			t.Errorf("examples/wechat-bot/wizard.sh still contains %q", stale)
		}
	}
}

func TestStorageCapabilitiesExcludeRemovedSingleKeyCLIBridge(t *testing.T) {
	ctx := context.Background()
	repoRoot := repoRootForHistoryAnchor(t)

	if _, err := os.Stat(filepath.Join(repoRoot, "memory", "ledger", "rustviking_kv.go")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("memory/ledger/rustviking_kv.go still exists")
	}

	for _, st := range []ledger.StorageType{ledger.StorageType("file"), ledger.StorageType("rustviking")} {
		_, err := ledger.OpenTier(ctx, ledger.StorageConfig{
			Type: st,
			Root: t.TempDir(),
		})
		if err == nil || !errors.Is(err, ledger.ErrUnknownTier) {
			t.Errorf("OpenTier(%q) = %v, want ErrUnknownTier", st, err)
		}
	}
}
