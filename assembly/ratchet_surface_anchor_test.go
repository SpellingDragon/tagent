// 契约: docs/EXTENSIONS.md#reduction-map
package assembly

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/SpellingDragon/tagent/api/plugin"
)

type ratchetAnchorArchitecture struct {
	ConceptRatchet struct {
		ExportedInterfacesMax int `json:"exported_interfaces_max"`
		NewMax                int `json:"new_max"`
	} `json:"concept_ratchet"`
}

type ratchetAnchorSurfaceBaseline struct {
	TestOnlyExportedFuncs []string `json:"test_only_exported_funcs"`
}

func TestConceptAndSurfaceRatchetsTightenAfterPurification(t *testing.T) {
	t.Setenv("TAGENT_TEST_API_KEY", "test-key")
	t.Setenv("TAGENT_HTTP_PORT", "0")
	t.Setenv("TAGENT_RL_AUTH_TOKEN", "")

	provider := newGenerationTestProvider(t)
	root := t.TempDir()
	configPath := filepath.Join(root, "tagent.yaml")
	if err := os.WriteFile(configPath, []byte(generationDocument(root, provider.URL+"/v1", "")), 0o644); err != nil {
		t.Fatalf("write tagent.yaml: %v", err)
	}
	host, err := Boot(configPath, WithPlugins(func(*Run) ([]plugin.Instance, error) {
		return nil, nil
	}))
	if err != nil {
		t.Fatalf("Boot failed: %v", err)
	}
	closeLiveness(t, host)

	repo := repoRootFromAssemblyTest(t)
	archRaw, err := os.ReadFile(filepath.Join(repo, "golden", "runtime", "architecture.json"))
	if err != nil {
		t.Fatalf("read golden/runtime/architecture.json: %v", err)
	}
	var arch ratchetAnchorArchitecture
	if err := json.Unmarshal(archRaw, &arch); err != nil {
		t.Fatalf("parse golden/runtime/architecture.json: %v", err)
	}
	if arch.ConceptRatchet.ExportedInterfacesMax > 78 {
		t.Errorf("concept_ratchet.exported_interfaces_max = %d, want <= 78", arch.ConceptRatchet.ExportedInterfacesMax)
	}
	if arch.ConceptRatchet.NewMax > 59 {
		t.Errorf("concept_ratchet.new_max = %d, want <= 59", arch.ConceptRatchet.NewMax)
	}

	baselineRaw, err := os.ReadFile(filepath.Join(repo, "scripts", "gates", "product_surface_baseline.json"))
	if err != nil {
		t.Fatalf("read scripts/gates/product_surface_baseline.json: %v", err)
	}
	var baseline ratchetAnchorSurfaceBaseline
	if err := json.Unmarshal(baselineRaw, &baseline); err != nil {
		t.Fatalf("parse product_surface_baseline.json: %v", err)
	}
	if slices.Contains(baseline.TestOnlyExportedFuncs, "WithDeliveryRuler") {
		t.Error("product_surface_baseline.json test_only_exported_funcs still contains WithDeliveryRuler")
	}
}

func TestRetiredBypassAndObservationFacesStayAbsentFromPublicSurface(t *testing.T) {
	repo := repoRootFromAssemblyTest(t)
	fset := token.NewFileSet()

	pluginDir := filepath.Join(repo, "api", "plugin")
	pluginEntries, err := os.ReadDir(pluginDir)
	if err != nil {
		t.Fatalf("read api/plugin: %v", err)
	}
	retiredPluginTypes := map[string]bool{
		"ObservationSource": true,
		"ObservationSink":   true,
		"Observer":          true,
	}
	for _, entry := range pluginEntries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, filepath.Join(pluginDir, entry.Name()), nil, 0)
		if err != nil {
			t.Fatalf("parse api/plugin/%s: %v", entry.Name(), err)
		}
		for _, declNode := range parsed.Decls {
			genDecl, ok := declNode.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range genDecl.Specs {
				if ts, ok := spec.(*ast.TypeSpec); ok && retiredPluginTypes[ts.Name.Name] {
					t.Errorf("api/plugin/%s still declares retired type %q", entry.Name(), ts.Name.Name)
				}
			}
		}
	}

	assemblyDir := filepath.Join(repo, "assembly")
	assemblyEntries, err := os.ReadDir(assemblyDir)
	if err != nil {
		t.Fatalf("read assembly: %v", err)
	}
	retiredAssemblyFuncs := map[string]bool{
		"WithPolicy":        true,
		"WithDeliveryRuler": true,
		"WithObserver":      true,
	}
	for _, entry := range assemblyEntries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, filepath.Join(assemblyDir, entry.Name()), nil, 0)
		if err != nil {
			t.Fatalf("parse assembly/%s: %v", entry.Name(), err)
		}
		for _, declNode := range parsed.Decls {
			if fn, ok := declNode.(*ast.FuncDecl); ok && retiredAssemblyFuncs[fn.Name.Name] {
				t.Errorf("assembly/%s still declares retired func %q", entry.Name(), fn.Name.Name)
			}
		}
	}

	queryDir := filepath.Join(repo, "memory", "query")
	if queryEntries, err := os.ReadDir(queryDir); err == nil {
		for _, entry := range queryEntries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".go") {
				t.Errorf("memory/query still holds Go file %q", entry.Name())
			}
		}
	}

	rustVikingPath := filepath.Join(repo, "memory", "ledger", "rustviking_kv.go")
	if _, err := os.Stat(rustVikingPath); !os.IsNotExist(err) {
		t.Errorf("memory/ledger/rustviking_kv.go still exists (stat err=%v)", err)
	}
}
