package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fixtureModule = "fixture.local/gate"

// TestEventOwnership pins the frozen ownership gate against the mirrored fixture.
func TestEventOwnership(t *testing.T) {
	t.Run("positive_legal_assembly_passes", func(t *testing.T) {
		fixture := newOwnershipFixture(t, baseFixtureFiles(), nil)
		report, code := executeEventOwnership(ownershipOptions{Golden: fixture.golden, RepoRoot: fixture.root})
		if code != 0 || !report.OK {
			t.Fatalf("legal assembly must pass, code=%d violations=%+v notes=%+v", code, report.Violations, report.Notes)
		}
		if report.Counts.Forbidden != 0 || report.Counts.Unowned != 0 || report.Counts.Unregistered != 0 {
			t.Fatalf("legal assembly reported findings: %+v", report.Counts)
		}
		if report.Counts.Allowed == 0 {
			t.Fatal("legal assembly counted no allowed direct call; the gate would be vacuous")
		}
		if report.Counts.Uncovered == 0 {
			t.Fatalf("expected the wiring method value to be listed as uncovered, got %+v", report.Counts)
		}
	})

	t.Run("negative_forbidden_call_is_rejected", func(t *testing.T) {
		files := baseFixtureFiles()
		files["assembly/run.go"] = strings.Replace(files["assembly/run.go"],
			"\tif err := r.store.TrackDelivery(ctx, notice); err != nil {\n\t\treturn err\n\t}",
			"\tif err := r.store.TrackDelivery(ctx, notice); err != nil {\n\t\treturn err\n\t}\n\tif err := r.store.Claim(ctx, notice); err != nil {\n\t\treturn err\n\t}", 1)
		fixture := newOwnershipFixture(t, files, nil)
		report, code := executeEventOwnership(ownershipOptions{Golden: fixture.golden, RepoRoot: fixture.root})
		if code == 0 || report.OK {
			t.Fatalf("a host claiming a notification must fail the gate: %+v", report.Counts)
		}
		finding := findViolation(report, "forbidden")
		if finding == nil || finding.Symbol != "mailbox.claim" || finding.Owner != "host" {
			t.Fatalf("expected forbidden mailbox.claim for host, got %+v", report.Violations)
		}
	})

	t.Run("unregistered_edge_is_rejected", func(t *testing.T) {
		table, _, err := loadOwnershipTable(filepath.Join("..", "..", "golden", "runtime", "architecture.json"))
		if err != nil {
			t.Fatal(err)
		}
		for index := range table.Owners {
			if table.Owners[index].ID != "host" {
				continue
			}
			kept := make([]string, 0, len(table.Owners[index].Forbidden))
			for _, id := range table.Owners[index].Forbidden {
				if id != "consume.feed-notices-from" {
					kept = append(kept, id)
				}
			}
			table.Owners[index].Forbidden = kept
		}
		files := baseFixtureFiles()
		files["assembly/run.go"] = strings.Replace(files["assembly/run.go"],
			"\tloop  *agent.Loop", "\tloop  *agent.Loop\n\tfeed  agent.NoticeFeed", 1)
		files["assembly/run.go"] = strings.Replace(files["assembly/run.go"],
			"\t_ = r.store.Release(ctx, seat)", "\t_, _, _ = r.feed.NoticesFrom(\"chain\", 0)\n\t_ = r.store.Release(ctx, seat)", 1)
		fixture := newOwnershipFixture(t, files, table)
		report, code := executeEventOwnership(ownershipOptions{Golden: fixture.golden, RepoRoot: fixture.root})
		if code == 0 || report.OK {
			t.Fatalf("an edge the table never ruled on must fail: %+v", report.Counts)
		}
		finding := findViolation(report, "unregistered")
		if finding == nil || finding.Symbol != "consume.feed-notices-from" || finding.Owner != "host" {
			t.Fatalf("expected unregistered consume.feed-notices-from for host, got %+v", report.Violations)
		}
	})

	t.Run("unowned_call_site_is_rejected", func(t *testing.T) {
		files := baseFixtureFiles()
		files["runtime/orphan/orphan.go"] = "package orphan\n\nimport (\n\t\"context\"\n\n\t\"" + fixtureModule + "/runtime/state\"\n)\n\n" +
			"func drain(store *state.MemoryStore) error {\n\treturn store.Consume(context.Background(), state.WorkSeat{})\n}\n"
		fixture := newOwnershipFixture(t, files, nil)
		report, code := executeEventOwnership(ownershipOptions{Golden: fixture.golden, RepoRoot: fixture.root})
		if code == 0 || report.OK {
			t.Fatalf("a call site no owner covers must fail: %+v", report.Counts)
		}
		if findViolation(report, "unowned") == nil {
			t.Fatalf("expected an unowned call-site finding, got %+v", report.Violations)
		}
	})

	t.Run("same_name_non_target_is_not_misjudged", func(t *testing.T) {
		files := baseFixtureFiles()
		files["assembly/misc.go"] = "package assembly\n\nimport \"context\"\n\n" +
			"type AnchorStore struct{}\n\nfunc (a *AnchorStore) Advance(ctx context.Context, moment int) error { return nil }\n\n" +
			"type toolbox struct{ sink func(string) }\n\n" +
			"func drive(anchor *AnchorStore, box toolbox) error {\n\tbox.sink(\"material\")\n\treturn anchor.Advance(context.Background(), 1)\n}\n"
		fixture := newOwnershipFixture(t, files, nil)
		report, code := executeEventOwnership(ownershipOptions{Golden: fixture.golden, RepoRoot: fixture.root})
		if code != 0 || !report.OK {
			t.Fatalf("same-name calls with another signature are not frozen targets: %+v", report.Violations)
		}
		if report.Counts.SameNameNonTarget < 1 {
			t.Fatalf("expected both same-name calls counted as non-targets, got %+v", report.Counts)
		}
	})

	t.Run("uncovered_is_listed_and_not_counted", func(t *testing.T) {
		base := newOwnershipFixture(t, baseFixtureFiles(), nil)
		baseline, code := executeEventOwnership(ownershipOptions{Golden: base.golden, RepoRoot: base.root})
		if code != 0 {
			t.Fatalf("baseline fixture must pass: %+v", baseline.Violations)
		}
		files := baseFixtureFiles()
		files["runtime/state/indirect.go"] = "package state\n\nimport (\n\t\"context\"\n\t\"reflect\"\n\n\t\"" +
			fixtureModule + "/runtime/task\"\n)\n\n" +
			"type Mailbox interface {\n\tConsume(ctx context.Context, notice task.Notice) error\n}\n\n" +
			"func drain(box Mailbox, notice task.Notice) error {\n\treturn box.Consume(context.Background(), notice)\n}\n\n" +
			"func reflectDrain(store *MemoryStore) reflect.Value {\n\treturn reflect.ValueOf(store).MethodByName(\"Consume\")\n}\n\n" +
			"func consumeCallback(store *MemoryStore) func(context.Context, WorkSeat) error {\n\treturn store.Consume\n}\n"
		fixture := newOwnershipFixture(t, files, nil)
		report, code := executeEventOwnership(ownershipOptions{Golden: fixture.golden, RepoRoot: fixture.root})
		if code != 0 || !report.OK {
			t.Fatalf("uncovered call sites are reported, not failures: %+v", report.Violations)
		}
		if report.Counts.Uncovered != baseline.Counts.Uncovered+2 {
			t.Fatalf("expected two more uncovered sites, got %d (baseline %d): %+v",
				report.Counts.Uncovered, baseline.Counts.Uncovered, report.Uncovered)
		}
		if report.Counts.Allowed != baseline.Counts.Allowed {
			t.Fatalf("uncovered sites must not be counted as covered: allowed %d -> %d",
				baseline.Counts.Allowed, report.Counts.Allowed)
		}
		for _, uncovered := range report.Uncovered {
			if strings.TrimSpace(uncovered.Reason) == "" {
				t.Fatalf("every uncovered site needs a reason: %+v", uncovered)
			}
		}
	})

	t.Run("unresolved_frozen_symbol_fails", func(t *testing.T) {
		table, _, err := loadOwnershipTable(filepath.Join("..", "..", "golden", "runtime", "architecture.json"))
		if err != nil {
			t.Fatal(err)
		}
		table.Symbols = append(table.Symbols, ownershipSymbol{ID: "mailbox.retire", Pkg: "runtime/state",
			Receivers: []string{"MemoryStore"}, Method: "Retire", Role: "mailbox-time-point",
			Reason: "fixture: a frozen symbol the tree does not declare"})
		fixture := newOwnershipFixture(t, baseFixtureFiles(), table)
		report, code := executeEventOwnership(ownershipOptions{Golden: fixture.golden, RepoRoot: fixture.root})
		if code == 0 || report.OK {
			t.Fatalf("a frozen symbol the tree cannot resolve must fail the gate: %+v", report.Counts)
		}
		if findViolation(report, "symbol-unresolved") == nil {
			t.Fatalf("expected symbol-unresolved, got %+v", report.Violations)
		}
	})

	t.Run("real_tree_passes", func(t *testing.T) {
		repo, err := filepath.Abs(filepath.Join("..", ".."))
		if err != nil {
			t.Fatal(err)
		}
		report, code := executeEventOwnership(ownershipOptions{
			Golden: filepath.Join(repo, "golden", "runtime", "architecture.json"), RepoRoot: repo,
		})
		if code != 0 || !report.OK {
			t.Fatalf("the real tree must satisfy its frozen table: %+v", report.Violations)
		}
		if report.Counts.Allowed == 0 {
			t.Fatal("the real tree counted no allowed call; the gate would be vacuous")
		}
		for _, uncovered := range report.Uncovered {
			if strings.TrimSpace(uncovered.Reason) == "" {
				t.Fatalf("every uncovered site needs a reason: %+v", uncovered)
			}
		}
	})
}

type ownershipFixture struct {
	root   string
	golden string
}

func newOwnershipFixture(t *testing.T, files map[string]string, table *ownershipTable) ownershipFixture {
	t.Helper()
	if table == nil {
		loaded, _, err := loadOwnershipTable(filepath.Join("..", "..", "golden", "runtime", "architecture.json"))
		if err != nil {
			t.Fatal(err)
		}
		table = loaded
	}
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	document := map[string]interface{}{
		"module_path": fixtureModule,
		"scope": map[string]interface{}{
			"exclude_dir_names": []string{"scripts", "tests", "examples", "vendor", "node_modules",
				"docs", "resources", "testdata", ".git", ".github", ".agents", ".tagent-workspace",
				".pre-isolation-backup"},
		},
		"event_ownership": table,
	}
	encoded, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden := filepath.Join(root, "architecture.json")
	if err := os.WriteFile(golden, encoded, 0o644); err != nil {
		t.Fatal(err)
	}
	return ownershipFixture{root: root, golden: golden}
}

func findViolation(report *ownershipReport, rule string) *ownershipFinding {
	for index := range report.Violations {
		if report.Violations[index].Rule == rule {
			return &report.Violations[index]
		}
	}
	return nil
}

func baseFixtureFiles() map[string]string {
	return map[string]string{
		"go.mod": "module " + fixtureModule + "\n\ngo 1.21\n",
		"runtime/task/task.go": `package task

import "context"

type Notice struct {
	TaskID string
	Round  int64
	Kind   string
	Seq    int64
}

type Envelope struct {
	Notice Notice
}

type MemoryRegistry struct{}

func (r *MemoryRegistry) IssueNotice(ctx context.Context, taskID string, kind string) (Envelope, error) {
	return Envelope{}, nil
}

func (r *MemoryRegistry) Advance(ctx context.Context, taskID string, envelope Envelope) error {
	return nil
}

type Wrapper struct {
	registry *MemoryRegistry
}

func (w *Wrapper) execute(ctx context.Context, taskID string) {
	_, _ = w.registry.IssueNotice(ctx, taskID, "settled")
	_ = w.registry.Advance(ctx, taskID, Envelope{})
}
`,
		"runtime/state/state.go": `package state

import (
	"context"

	"` + fixtureModule + `/runtime/task"
)

type WorkSeat struct {
	Address   string
	Instance  string
	AcceptSeq int64
}

type MemoryStore struct{}

func (m *MemoryStore) TrackDelivery(ctx context.Context, notice task.Notice) error { return nil }

func (m *MemoryStore) AcceptNotice(ctx context.Context, notice task.Notice) error { return nil }

func (m *MemoryStore) AcceptNoticeClaimed(ctx context.Context, notice task.Notice) (WorkSeat, error) {
	return WorkSeat{}, nil
}

func (m *MemoryStore) Claim(ctx context.Context, notice task.Notice) error { return nil }

func (m *MemoryStore) Consume(ctx context.Context, seat WorkSeat) error { return nil }

func (m *MemoryStore) Reclaim(ctx context.Context, notice task.Notice) error { return nil }

func (m *MemoryStore) Release(ctx context.Context, seat WorkSeat) error { return nil }
`,
		"runtime/agent/agent.go": `package agent

import "` + fixtureModule + `/runtime/task"

type NoticeView struct {
	Key string
}

type NoticeFeed interface {
	NoticeBoundary(chain string) (int, bool)
	NoticesFrom(chain string, cursor int) ([]NoticeView, int, bool)
}

type Loop struct{}

func (l *Loop) Backflow(notice task.Notice) {}

func (l *Loop) read(feed NoticeFeed) {
	_, _ = feed.NoticeBoundary("chain")
	_, _, _ = feed.NoticesFrom("chain", 0)
}
`,
		"assembly/run.go": `package assembly

import (
	"context"

	"` + fixtureModule + `/runtime/agent"
	"` + fixtureModule + `/runtime/state"
	"` + fixtureModule + `/runtime/task"
)

type Run struct {
	store *state.MemoryStore
	loop  *agent.Loop
}

func (r *Run) triggerDelivery(ctx context.Context, notice task.Notice) {
	_ = r.store.TrackDelivery(ctx, notice)
}

func (r *Run) deliverTaskNotice(ctx context.Context, notice task.Notice) error {
	if err := r.store.TrackDelivery(ctx, notice); err != nil {
		return err
	}
	seat, err := r.store.AcceptNoticeClaimed(ctx, notice)
	if err != nil {
		return err
	}
	r.loop.Backflow(notice)
	_ = r.store.Release(ctx, seat)
	return r.store.Consume(ctx, seat)
}

func assemble(r *Run, register func(func(context.Context, task.Notice) error)) {
	register(r.deliverTaskNotice)
}

func dispatch(r *Run, notice task.Notice) {
	r.triggerDelivery(context.Background(), notice)
}
`,
	}
}
