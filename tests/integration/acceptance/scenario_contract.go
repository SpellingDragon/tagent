package acceptance

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// defaultScenarioContract is the golden scenario contract read by the acceptance
// package: the path is resolved from the package directory at run time.
const defaultScenarioContract = "../../../golden/runtime/scenarios.json"

// ContractEnvVar names the environment variable that overrides the golden
// scenario contract path, so the scenario runner can hand the same file it
// reports against to the tests.
const ContractEnvVar = "TAGENT_SCENARIO_CONTRACT"

// ErrDanglingScenarioAnchor reports a scenario contract entry whose test
// package or top-level test function cannot be resolved in the repository AST.
var ErrDanglingScenarioAnchor = errors.New("acceptance: dangling scenario test anchor")

// ScenarioContract is the golden contract document: the scope registration plus
// the scenario entries every acceptance observation is reported against.
type ScenarioContract struct {
	SchemaVersion int        `json:"schema_version"`
	Scopes        ScopeBlock `json:"scopes"`
	Scenarios     []Scenario `json:"scenarios"`
}

// ScopeBlock is the unique scope registration of the contract: every scenario
// carries exactly one of these labels.
type ScopeBlock struct {
	Labels []string `json:"labels"`
}

// ContractPath reports the golden scenario contract path this package reads.
func ContractPath() string {
	if path := os.Getenv(ContractEnvVar); path != "" {
		return path
	}
	return filepath.FromSlash(defaultScenarioContract)
}

// LoadScenarioContract reads the golden scenario contract from the named path
// and verifies that every declared test and anchor symbol exists in Go test ASTs.
func LoadScenarioContract(path string) (ScenarioContract, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return ScenarioContract{}, fmt.Errorf("read the golden scenario contract %s: %w", path, err)
	}
	var contract ScenarioContract
	if err := json.Unmarshal(content, &contract); err != nil {
		return ScenarioContract{}, fmt.Errorf("parse the golden scenario contract %s: %w", path, err)
	}
	if len(contract.Scenarios) == 0 {
		return ScenarioContract{}, fmt.Errorf("the golden scenario contract %s carries no scenario", path)
	}
	if err := ValidateScenarioAnchors(path, contract); err != nil {
		return ScenarioContract{}, err
	}
	return contract, nil
}

// ValidateScenarioAnchors checks that every scenario's test_package:test_name
// and anchor_tests entries resolve to top-level Go test functions in the module.
func ValidateScenarioAnchors(contractPath string, contract ScenarioContract) error {
	repoRoot, err := resolveContractRepoRoot(contractPath)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrDanglingScenarioAnchor, err)
	}
	cache := make(map[string]map[string]bool)
	for _, scenario := range contract.Scenarios {
		primaryPkg := strings.TrimSpace(scenario.TestPackage)
		primaryName := strings.TrimSpace(scenario.TestName)
		if primaryPkg == "" || primaryName == "" {
			return fmt.Errorf("%w: scenario %s carries empty test_package or test_name", ErrDanglingScenarioAnchor, scenario.ID)
		}
		if err := verifyScenarioTestSymbol(repoRoot, cache, scenario.ID, primaryPkg+":"+primaryName); err != nil {
			return err
		}
		for _, anchor := range scenario.AnchorTests {
			if err := verifyScenarioTestSymbol(repoRoot, cache, scenario.ID, anchor); err != nil {
				return err
			}
		}
	}
	return nil
}

func resolveContractRepoRoot(contractPath string) (string, error) {
	if abs, err := filepath.Abs(contractPath); err == nil {
		if root, ok := findGoModRoot(filepath.Dir(abs)); ok {
			return root, nil
		}
	}
	if wd, err := os.Getwd(); err == nil {
		if root, ok := findGoModRoot(wd); ok {
			return root, nil
		}
	}
	if _, selfFile, _, ok := runtime.Caller(0); ok {
		if root, ok := findGoModRoot(filepath.Dir(selfFile)); ok {
			return root, nil
		}
	}
	return "", fmt.Errorf("cannot locate repository go.mod for %s", contractPath)
}

func findGoModRoot(start string) (string, bool) {
	dir := filepath.Clean(start)
	for {
		if info, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil && !info.IsDir() {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

func verifyScenarioTestSymbol(repoRoot string, cache map[string]map[string]bool, scenarioID, ref string) error {
	parts := strings.Split(ref, ":")
	if len(parts) != 2 {
		return fmt.Errorf("%w: scenario %s anchor %q must have pkg:FuncName form", ErrDanglingScenarioAnchor, scenarioID, ref)
	}
	pkgRel := strings.TrimSpace(parts[0])
	funcName := strings.TrimSpace(parts[1])
	if pkgRel == "" || funcName == "" || strings.Contains(pkgRel, "..") || filepath.IsAbs(pkgRel) {
		return fmt.Errorf("%w: scenario %s anchor %q has invalid package or symbol name", ErrDanglingScenarioAnchor, scenarioID, ref)
	}
	pkgDir := filepath.Join(repoRoot, filepath.FromSlash(pkgRel))
	funcs, ok := cache[pkgDir]
	if !ok {
		scanned, err := scanPackageTestFuncs(pkgDir)
		if err != nil {
			return fmt.Errorf("%w: scenario %s anchor %q: %v", ErrDanglingScenarioAnchor, scenarioID, ref, err)
		}
		cache[pkgDir] = scanned
		funcs = scanned
	}
	if !funcs[funcName] {
		return fmt.Errorf("%w: scenario %s anchor %q is not declared in %s", ErrDanglingScenarioAnchor, scenarioID, ref, pkgRel)
	}
	return nil
}

func scanPackageTestFuncs(pkgDir string) (map[string]bool, error) {
	entries, err := os.ReadDir(pkgDir)
	if err != nil {
		return nil, fmt.Errorf("read package dir %s: %w", pkgDir, err)
	}
	fset := token.NewFileSet()
	funcs := make(map[string]bool)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		filePath := filepath.Join(pkgDir, entry.Name())
		parsed, err := parser.ParseFile(fset, filePath, nil, 0)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", filePath, err)
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if ok && fn.Recv == nil && fn.Name != nil {
				funcs[fn.Name.Name] = true
			}
		}
	}
	return funcs, nil
}

// ScenarioByID reports the scenario entry filed under the named identity.
func (c ScenarioContract) ScenarioByID(id string) (Scenario, bool) {
	for _, scenario := range c.Scenarios {
		if scenario.ID == id {
			return scenario, true
		}
	}
	return Scenario{}, false
}

// ScenarioOf reads the contract this package reports against and reports the one
// scenario entry filed under the named identity. A contract that does not name
// the scenario refuses the run instead of accepting a self-declared entry.
func ScenarioOf(id string) (Scenario, error) {
	contract, err := LoadScenarioContract(ContractPath())
	if err != nil {
		return Scenario{}, err
	}
	scenario, ok := contract.ScenarioByID(id)
	if !ok {
		return Scenario{}, fmt.Errorf("the golden scenario contract %s names no scenario %s", ContractPath(), id)
	}
	return scenario, nil
}
