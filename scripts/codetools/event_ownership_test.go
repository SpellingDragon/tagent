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
			"\tr.triggerDelivery(ctx, \"out\")",
			"\t_, _ = r.tasks.Admit(ctx, task.Spec{TaskID: \"t1\"})\n\tr.triggerDelivery(ctx, \"out\")", 1)
		fixture := newOwnershipFixture(t, files, nil)
		report, code := executeEventOwnership(ownershipOptions{Golden: fixture.golden, RepoRoot: fixture.root})
		if code == 0 || report.OK {
			t.Fatalf("a host admitting a task directly must fail the gate: %+v", report.Counts)
		}
		finding := findViolation(report, "forbidden")
		if finding == nil || finding.Symbol != "ledger.admit" || finding.Owner != "host" {
			t.Fatalf("expected forbidden ledger.admit for host, got %+v", report.Violations)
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
				if id != "ledger.consume" {
					kept = append(kept, id)
				}
			}
			table.Owners[index].Forbidden = kept
		}
		files := baseFixtureFiles()
		files["assembly/run.go"] = strings.Replace(files["assembly/run.go"],
			"\tr.triggerDelivery(ctx, \"out\")",
			"\t_ = r.tasks.Consume(ctx, \"src\", \"t1\", \"e1\")\n\tr.triggerDelivery(ctx, \"out\")", 1)
		fixture := newOwnershipFixture(t, files, table)
		report, code := executeEventOwnership(ownershipOptions{Golden: fixture.golden, RepoRoot: fixture.root})
		if code == 0 || report.OK {
			t.Fatalf("an edge the table never ruled on must fail: %+v", report.Counts)
		}
		finding := findViolation(report, "unregistered")
		if finding == nil || finding.Symbol != "ledger.consume" || finding.Owner != "host" {
			t.Fatalf("expected unregistered ledger.consume for host, got %+v", report.Violations)
		}
	})

	t.Run("unowned_call_site_is_rejected", func(t *testing.T) {
		files := baseFixtureFiles()
		files["runtime/orphan/orphan.go"] = "package orphan\n\nimport (\n\t\"context\"\n\n\t\"" + fixtureModule + "/runtime/agent\"\n)\n\n" +
			"func drain(tasks agent.DelegationTasks) error {\n\treturn tasks.Consume(context.Background(), \"src\", \"t1\", \"e1\")\n}\n"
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
		files["assembly/misc.go"] = "package assembly\n\n" +
			"type Budget struct{}\n\nfunc (b *Budget) Admit(level int) error { return nil }\n\n" +
			"type toolbox struct{ sink func(string) }\n\n" +
			"func drive(budget *Budget, box toolbox) error {\n\tbox.sink(\"material\")\n\treturn budget.Admit(1)\n}\n"
		fixture := newOwnershipFixture(t, files, nil)
		report, code := executeEventOwnership(ownershipOptions{Golden: fixture.golden, RepoRoot: fixture.root})
		if code != 0 || !report.OK {
			t.Fatalf("same-name calls with another signature are not frozen targets: %+v", report.Violations)
		}
		if report.Counts.SameNameNonTarget < 1 {
			t.Fatalf("expected same-name non-target call counted, got %+v", report.Counts)
		}
	})

	t.Run("uncovered_is_listed_and_not_counted", func(t *testing.T) {
		base := newOwnershipFixture(t, baseFixtureFiles(), nil)
		baseline, code := executeEventOwnership(ownershipOptions{Golden: base.golden, RepoRoot: base.root})
		if code != 0 {
			t.Fatalf("baseline fixture must pass: %+v", baseline.Violations)
		}
		files := baseFixtureFiles()
		files["runtime/agent/indirect.go"] = "package agent\n\nimport (\n\t\"context\"\n\t\"reflect\"\n)\n\n" +
			"type OtherConsumer interface {\n\tConsume(ctx context.Context, key string) error\n}\n\n" +
			"func drain(c OtherConsumer) error {\n\treturn c.Consume(context.Background(), \"k\")\n}\n\n" +
			"func reflectDrain(tasks *LedgerTasks) reflect.Value {\n\treturn reflect.ValueOf(tasks).MethodByName(\"Consume\")\n}\n\n" +
			"func consumeCallback(tasks *LedgerTasks) func(context.Context, string, string, string) error {\n\treturn tasks.Consume\n}\n"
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
		table.Symbols = append(table.Symbols, ownershipSymbol{ID: "ledger.retire", Pkg: "runtime/agent",
			Receivers: []string{"LedgerTasks"}, Method: "Retire", Role: "logical-consumption-booking",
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

type Spec struct {
	TaskID string
	Source string
}

type TaskEntry struct {
	TaskID string
	Spec   Spec
}

type Notice struct {
	TaskID string
}

type MemoryRegistry struct{}

func NewMemoryRegistry() *MemoryRegistry { return &MemoryRegistry{} }

func EncodeAdmittedFact(taskID string, spec Spec) ([]byte, error) { return nil, nil }

func EncodeSettledFact(taskID string, status string, text string, ev string) ([]byte, error) {
	return nil, nil
}

func EncodeConsumedFact(taskID string, ev string) ([]byte, error) { return nil, nil }

func (r *MemoryRegistry) PendingReflow(source string) []TaskEntry { return nil }

func (r *MemoryRegistry) UnsettledTasks(source ...string) []TaskEntry { return nil }
`,
		"runtime/state/state.go": `package state

type Occupancy struct{}

func (o *Occupancy) Occupy(addr, instance, invocation, decision string) error { return nil }

func (o *Occupancy) Vacate(addr, instance, invocation string) error { return nil }
`,
		"runtime/agent/agent.go": `package agent

import (
	"context"

	"` + fixtureModule + `/runtime/state"
	"` + fixtureModule + `/runtime/task"
)

type TaskFactCommitter func(ctx context.Context, source, id, factType string, body []byte) error

type DelegationTasks interface {
	Admit(ctx context.Context, spec task.Spec) (string, error)
	Settle(ctx context.Context, source, taskID, status, text, ev string) error
	PendingReflow(source string) []task.TaskEntry
	Consume(ctx context.Context, source, taskID, ev string) error
	UnsettledTasks(source ...string) []task.TaskEntry
}

type LedgerTasks struct {
	registry *task.MemoryRegistry
	commit   TaskFactCommitter
}

func NewLedgerTasks(reg *task.MemoryRegistry, commit TaskFactCommitter) *LedgerTasks {
	return &LedgerTasks{registry: reg, commit: commit}
}

func (l *LedgerTasks) Admit(ctx context.Context, spec task.Spec) (string, error) {
	_, _ = task.EncodeAdmittedFact(spec.TaskID, spec)
	return spec.TaskID, nil
}

func (l *LedgerTasks) Settle(ctx context.Context, source, taskID, status, text, ev string) error {
	_, _ = task.EncodeSettledFact(taskID, status, text, ev)
	return nil
}

func (l *LedgerTasks) PendingReflow(source string) []task.TaskEntry {
	return l.registry.PendingReflow(source)
}

func (l *LedgerTasks) Consume(ctx context.Context, source, taskID, ev string) error {
	_, _ = task.EncodeConsumedFact(taskID, ev)
	return nil
}

func (l *LedgerTasks) UnsettledTasks(source ...string) []task.TaskEntry {
	return l.registry.UnsettledTasks(source...)
}

type Loop struct {
	slots  *state.Occupancy
	ledger DelegationTasks
}

func (l *Loop) Backflow(invocationID string, notice task.Notice) error { return nil }

func (l *Loop) step(ctx context.Context, source string) {
	_ = l.slots.Occupy(source, "inst", "inv", "dec")
	_, _ = l.ledger.Admit(ctx, task.Spec{TaskID: "t1", Source: source})
	_ = l.ledger.Settle(ctx, source, "t1", "settled", "ok", "e1")
	_ = l.ledger.PendingReflow(source)
	_ = l.ledger.Consume(ctx, source, "t1", "e2")
	_ = l.ledger.UnsettledTasks(source)
	_ = l.slots.Vacate(source, "inst", "inv")
}
`,
		"assembly/run.go": `package assembly

import (
	"context"

	"` + fixtureModule + `/runtime/agent"
	"` + fixtureModule + `/runtime/task"
)

type Run struct {
	reg   *task.MemoryRegistry
	tasks agent.DelegationTasks
	loop  *agent.Loop
}

func (r *Run) commitTaskFact(ctx context.Context, source, id, factType string, body []byte) error {
	return nil
}

func (r *Run) settleInterruptedTasks(ctx context.Context) error {
	for _, entry := range r.reg.UnsettledTasks() {
		_, _ = task.EncodeSettledFact(entry.TaskID, "interrupted", "restart", "")
	}
	return nil
}

func (r *Run) triggerDelivery(ctx context.Context, evt string) {}

func assemble(ctx context.Context, r *Run) error {
	r.reg = task.NewMemoryRegistry()
	r.tasks = agent.NewLedgerTasks(r.reg, r.commitTaskFact)
	if err := r.settleInterruptedTasks(ctx); err != nil {
		return err
	}
	_ = r.loop.Backflow("inv", task.Notice{TaskID: "t1"})
	r.triggerDelivery(ctx, "out")
	return nil
}
`,
	}
}
