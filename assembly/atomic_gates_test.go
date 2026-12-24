package assembly_test

import (
	"bytes"
	"encoding/json"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

func gatesRepoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate test file path")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), ".."))
	if _, err := os.Stat(filepath.Join(root, "golden", "runtime", "architecture.json")); err != nil {
		t.Fatalf("architecture golden missing under %s: %v", root, err)
	}
	return root
}

func runGateCommandSplit(t *testing.T, dir, name string, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return exitErr.ExitCode(), stdout.String(), stderr.String()
		}
		t.Fatalf("run %s %v: %v\nstdout:\n%s\nstderr:\n%s", name, args, err, stdout.String(), stderr.String())
	}
	return 0, stdout.String(), stderr.String()
}

func runGateCommand(t *testing.T, dir, name string, args ...string) (int, string) {
	t.Helper()
	code, stdout, stderr := runGateCommandSplit(t, dir, name, args...)
	return code, stdout + stderr
}

func writeGateFixtureFile(t *testing.T, root, rel, body string) {
	t.Helper()
	target := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", rel, err)
	}
	if err := os.WriteFile(target, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

// TestGatesPassOnCleanRepositoryWithZeroStaleEdgesAndZeroDeadProducers runs every static gate and validates all gate registries.
func TestGatesPassOnCleanRepositoryWithZeroStaleEdgesAndZeroDeadProducers(t *testing.T) {
	root := gatesRepoRoot(t)
	checks := [][]string{
		{"scripts/gates/check_dead_producers.py"},
		{"scripts/gates/check_runtime_architecture.py", "--check-policy", "--json"},
		{"scripts/gates/check_runtime_architecture.py", "--implementation", "--json"},
		{"scripts/gates/check_feature_boundary.py"},
		{"scripts/gates/check_plugin_mounting.py"},
		{"scripts/gates/check_schema_allowlist.py"},
		{"scripts/gates/check_durable_truth_registry.py"},
		{"scripts/gates/check_assembly_symbols.py"},
	}
	for _, args := range checks {
		code, out := runGateCommand(t, root, "python3", args...)
		if code != 0 {
			t.Errorf("gate %v failed with exit %d:\n%s", args, code, out)
		}
	}

	registries := []struct {
		rel   string
		field string
	}{
		{"golden/runtime/assembly_symbols.json", "symbols"},
		{"golden/runtime/schema_allowlist.json", "exceptions"},
		{"golden/runtime/plugin_mounts.json", "exceptions"},
	}
	for _, reg := range registries {
		data, err := os.ReadFile(filepath.Join(root, reg.rel))
		if err != nil {
			t.Fatalf("read %s: %v", reg.rel, err)
		}
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Fatalf("parse %s: %v", reg.rel, err)
		}
		var items []json.RawMessage
		if err := json.Unmarshal(doc[reg.field], &items); err != nil {
			t.Fatalf("parse %s#%s: %v", reg.rel, reg.field, err)
		}
		if len(items) != 0 {
			t.Errorf("%s#%s has %d entries, want 0", reg.rel, reg.field, len(items))
		}
	}

	deadData, err := os.ReadFile(filepath.Join(root, "golden/runtime/dead_producers.json"))
	if err != nil {
		t.Fatalf("read golden/runtime/dead_producers.json: %v", err)
	}
	var deadDoc map[string]json.RawMessage
	if err := json.Unmarshal(deadData, &deadDoc); err != nil {
		t.Fatalf("parse golden/runtime/dead_producers.json: %v", err)
	}
	var deadADR string
	if err := json.Unmarshal(deadDoc["adr"], &deadADR); err != nil || strings.TrimSpace(deadADR) == "" {
		t.Fatalf("parse golden/runtime/dead_producers.json#adr = (%q, %v), want non-empty path", deadADR, err)
	}
	if _, err := os.Stat(filepath.Join(root, deadADR)); err != nil {
		t.Fatalf("golden/runtime/dead_producers.json#adr %q not found: %v", deadADR, err)
	}
	var exemptions []struct {
		Package  string `json:"package"`
		Producer string `json:"producer"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal(deadDoc["exemptions"], &exemptions); err != nil {
		t.Fatalf("parse golden/runtime/dead_producers.json#exemptions: %v", err)
	}
	for i, ex := range exemptions {
		parts := strings.Split(ex.Producer, ".")
		exported := len(parts) == 1 || len(parts) == 2
		for _, part := range parts {
			if !token.IsIdentifier(part) || !token.IsExported(part) {
				exported = false
				break
			}
		}
		if !exported {
			t.Errorf("golden/runtime/dead_producers.json#exemptions[%d] (%s/%s): producer is not an exported symbol", i, ex.Package, ex.Producer)
		}
		if n := utf8.RuneCountInString(strings.TrimSpace(ex.Reason)); n < 20 {
			t.Errorf("golden/runtime/dead_producers.json#exemptions[%d] (%s/%s): trimmed reason length %d, want >= 20", i, ex.Package, ex.Producer, n)
		}
	}
}

// TestGatesRejectTestOnlyProducersAndStaleArchitectureAllowEdges verifies dead producer isolation and stale non-root allow edge rejection in temp sandboxes.
func TestGatesRejectTestOnlyProducersAndStaleArchitectureAllowEdges(t *testing.T) {
	root := gatesRepoRoot(t)

	deadSandbox := t.TempDir()
	writeGateFixtureFile(t, deadSandbox, "go.mod", "module example.com/sandbox\n\ngo 1.22\n")
	writeGateFixtureFile(t, deadSandbox, "docs/adr/0010-minimal-open-kernel.md", "# ADR 0010\n")
	writeGateFixtureFile(t, deadSandbox, "golden/runtime/dead_producers.json", `{
  "schema_version": 1,
  "adr": "docs/adr/0010-minimal-open-kernel.md",
  "user_ruling": "sandbox test",
  "review_by": "2999-12-31",
  "reason": "sandbox dead producer gate test",
  "packages": ["alpha", "parent"],
  "exemptions": []
}
`)
	writeGateFixtureFile(t, deadSandbox, "alpha/alpha.go", `package alpha

type liveReceiver struct{}

func (l *liveReceiver) Run() {}

type deadReceiver struct{}

func (d *deadReceiver) Run() {}

func testOnlyHelper() {}

func foreignNameHelper() {}

func UnimportedExported() {}

func TestOnlyExported() {}

func ExportedEntry() {
	l := &liveReceiver{}
	l.Run()
}
`)
	writeGateFixtureFile(t, deadSandbox, "alpha/alpha_test.go", `package alpha

import "testing"

func TestAlpha(t *testing.T) {
	testOnlyHelper()
	TestOnlyExported()
	ExportedEntry()
}
`)
	writeGateFixtureFile(t, deadSandbox, "beta/beta.go", `package beta

func foreignNameHelper() {}

func UnimportedExported() {}

func UseBeta() {
	foreignNameHelper()
	UnimportedExported()
}
`)
	writeGateFixtureFile(t, deadSandbox, "parent/parent.go", `package parent

func helper() {}

func KeepParent() {}
`)
	writeGateFixtureFile(t, deadSandbox, "parent/child/child.go", `package child

func init() {
	helper()
}

func helper() {}
`)
	writeGateFixtureFile(t, deadSandbox, "caller/caller.go", `package caller

import (
	"example.com/sandbox/alpha"
	"example.com/sandbox/beta"
	"example.com/sandbox/parent"
)

func main() {
	alpha.ExportedEntry()
	beta.UseBeta()
	parent.KeepParent()
}
`)

	deadScript := filepath.Join(root, "scripts", "gates", "check_dead_producers.py")
	deadCode, deadStdout, deadStderr := runGateCommandSplit(t, root, "python3", deadScript, "--root", deadSandbox, "--json")
	deadOut := deadStdout + deadStderr
	if deadCode == 0 {
		t.Fatalf("check_dead_producers.py unexpectedly passed on dead sandbox:\n%s", deadOut)
	}
	wantDead := []struct {
		pkg  string
		name string
	}{
		{"alpha", "testOnlyHelper"},
		{"alpha", "foreignNameHelper"},
		{"alpha", "UnimportedExported"},
		{"alpha", "TestOnlyExported"},
		{"alpha", "deadReceiver"},
		{"parent", "helper"},
	}
	for _, want := range wantDead {
		if !strings.Contains(deadOut, want.pkg) || !strings.Contains(deadOut, want.name) {
			t.Errorf("check_dead_producers.py output missing %s/%s:\n%s", want.pkg, want.name, deadOut)
		}
	}
	var deadPayload struct {
		Dead []struct {
			Package  string `json:"package"`
			Producer string `json:"producer"`
		} `json:"dead"`
	}
	if err := json.Unmarshal([]byte(deadStdout), &deadPayload); err == nil {
		for _, want := range wantDead {
			found := false
			for _, row := range deadPayload.Dead {
				if row.Package == want.pkg && strings.Contains(row.Producer, want.name) {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("dead JSON missing package=%s producer containing %s: %+v", want.pkg, want.name, deadPayload.Dead)
			}
		}
		for _, row := range deadPayload.Dead {
			if row.Package == "alpha" && strings.Contains(row.Producer, "liveReceiver") {
				t.Errorf("liveReceiver.Run was falsely reported dead: %+v", row)
			}
			if row.Package == "alpha" && row.Producer == "ExportedEntry" {
				t.Errorf("ExportedEntry was falsely reported dead: %+v", row)
			}
			if row.Package == "parent/child" && strings.Contains(row.Producer, "helper") {
				t.Errorf("parent/child helper was falsely reported dead: %+v", row)
			}
		}
	} else {
		t.Errorf("parse check_dead_producers.py json: %v\nstdout:\n%s\nstderr:\n%s", err, deadStdout, deadStderr)
	}

	archSandbox := t.TempDir()
	writeGateFixtureFile(t, archSandbox, "architecture.json", `{
  "schema_version": 1,
  "module_path": "example.com/sandbox",
  "root_package": "root",
  "scope": {"exclude_dir_names": []},
  "external": {"known_prefixes": ["std"], "reason": "sandbox"},
  "packages": [
    {"pattern": "root", "role": "composition", "required": true, "reason": "root"},
    {"pattern": "sub", "role": "sub", "required": true, "reason": "sub"},
    {"pattern": "dep", "role": "dep", "required": true, "reason": "dep"}
  ],
  "edges": [
    {"from": "root", "allow": ["sub", "dep"], "forbidden": [], "reason": "root registry"},
    {"from": "sub", "allow": ["dep"], "forbidden": [], "reason": "stale allow"},
    {"from": "dep", "allow": [], "forbidden": [], "reason": "leaf"}
  ],
  "event_ownership": {
    "schema_version": 1,
    "frozen_by": "sandbox",
    "statement": "sandbox",
    "symbols": [
      {"id": "s.op", "pkg": "dep", "symbol": "Op", "role": "delivery", "reason": "sandbox"}
    ],
    "owners": [
      {"id": "sub", "packages": ["sub"], "allowed": ["s.op"], "forbidden": [], "reason": "sandbox"}
    ]
  }
}
`)
	writeGateFixtureFile(t, archSandbox, "go-list.json", `{"ImportPath":"example.com/sandbox/root","Name":"root","Dir":"/fake/root","Module":{"Path":"example.com/sandbox"},"Imports":["example.com/sandbox/sub","example.com/sandbox/dep"]}
{"ImportPath":"example.com/sandbox/sub","Name":"sub","Dir":"/fake/sub","Module":{"Path":"example.com/sandbox"},"Imports":[]}
{"ImportPath":"example.com/sandbox/dep","Name":"dep","Dir":"/fake/dep","Module":{"Path":"example.com/sandbox"},"Imports":[]}
`)
	writeGateFixtureFile(t, archSandbox, "event-ownership.json", `{
  "ok": true,
  "counts": {
    "owners": 1,
    "symbols": 1,
    "packages_scanned": 3,
    "candidates": 1,
    "direct_calls": 1,
    "allowed": 1,
    "forbidden": 0,
    "unregistered": 0,
    "unowned": 0,
    "ambiguous": 0,
    "uncovered": 0,
    "same_name_non_target": 0
  },
  "violations": [],
  "uncovered": [],
  "non_target": [],
  "notes": []
}
`)
	archScript := filepath.Join(root, "scripts", "gates", "check_runtime_architecture.py")
	archCode, archOut := runGateCommand(
		t,
		root,
		"python3",
		archScript,
		"--golden", filepath.Join(archSandbox, "architecture.json"),
		"--implementation",
		"--repo-root", archSandbox,
		"--go-list-json", filepath.Join(archSandbox, "go-list.json"),
		"--event-ownership-json", filepath.Join(archSandbox, "event-ownership.json"),
		"--json",
	)
	if archCode == 0 {
		t.Fatalf("check_runtime_architecture.py unexpectedly passed on stale allow edge:\n%s", archOut)
	}
	if !strings.Contains(archOut, "stale allow edge: sub -> dep") {
		t.Errorf("check_runtime_architecture.py missing stale allow edge message:\n%s", archOut)
	}
}
