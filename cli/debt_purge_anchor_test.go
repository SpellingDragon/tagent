package cli

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SpellingDragon/tagent/runtime/query"
)

func TestNonADRDocsAndShapeRatchetsPurgedWithADR0008Present(t *testing.T) {
	repoRoot := filepath.Clean("..")

	adrPath := filepath.Join(repoRoot, "docs", "adr", "0008-static-assembly-and-uniform-contracts.md")
	adrRaw, err := os.ReadFile(adrPath)
	if err != nil {
		t.Fatalf("read %s: %v", adrPath, err)
	}
	adr := string(adrRaw)
	for _, token := range []string{
		"ADR-0008",
		"ADR-0007",
		"ADR-0004",
		"FactStore",
		"PreHook",
		"PostHook",
		"Verdict",
		"StatefulConsumer",
		"PluginMount",
		"tool/spec",
	} {
		if !strings.Contains(adr, token) {
			t.Errorf("ADR-0008 does not state %q", token)
		}
	}

	for _, requiredRel := range []string{
		"docs/adr/0001-dev-reverse-sync.md",
		"docs/adr/0002-delivery-obligations-as-chain-facts.md",
		"docs/adr/0003-meditation-trigger-is-a-state-machine.md",
		"docs/adr/0004-feature-mounting-is-a-plugin-registry.md",
		"docs/adr/0005-reflection-subject-is-the-host-itself.md",
		"docs/adr/0006-three-hooks-is-the-core-iteration-principle.md",
		"docs/adr/0007-generation-scoped-runtime-plugin-lifecycle.md",
		"README.md",
		"tool/spec/spec.go",
		"examples/wechat-bot/resources/prompts",
	} {
		if _, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(requiredRel))); err != nil {
			t.Errorf("required artifact %s is missing: %v", requiredRel, err)
		}
	}

	readmeRaw, err := os.ReadFile(filepath.Join(repoRoot, "README.md"))
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	readmeLines := strings.Split(strings.TrimRight(string(readmeRaw), "\n"), "\n")
	if len(readmeLines) > 100 {
		t.Errorf("README.md has %d lines, want <= 100", len(readmeLines))
	}

	for _, retiredRel := range []string{
		"docs/wiki",
		"docs/api",
		"docs/demos",
		"docs/notes",
		"docs/archive",
		"docs/FACT-VOCABULARY.md",
		"docs/SMOKE-RESULTS.md",
		"docs/comment-gate-tooling.md",
		"openspec/specs",
		"GLOSSARY.md",
		"CHANGELOG.md",
		"CONTRIBUTING.md",
		"README.en.md",
	} {
		if _, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(retiredRel))); err == nil {
			t.Errorf("retired non-ADR debt path %s still exists", retiredRel)
		}
	}

	archiveDir := filepath.Join(repoRoot, "openspec", "changes", "archive")
	if archiveEntries, err := os.ReadDir(archiveDir); err == nil {
		for _, entry := range archiveEntries {
			if entry.Name() < "2026-12-17-kernel-nirvana-and-uniform-contracts" {
				t.Errorf("retired pre-nirvana archive %s still exists under openspec/changes/archive", entry.Name())
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read %s: %v", archiveDir, err)
	}

	for _, retiredRel := range []string{
		"scripts/gates/check_doc_budget.py",
		"scripts/gates/check_doc_links.py",
		"scripts/gates/check_spec_hygiene.py",
		"scripts/gates/gen_godoc.sh",
		"scripts/gates/check_concept_budget.py",
		"scripts/gates/check_vocabulary_alignment.py",
		"scripts/gates/check_product_surface.py",
		"scripts/gates/check_window_bounds.py",
		"scripts/codetools/package_layout.go",
	} {
		if _, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(retiredRel))); err == nil {
			t.Errorf("retired shape/doc ratchet script %s still exists", retiredRel)
		}
	}

	spacedChainPrefix := "//" + " 契约: docs/"
	tightChainPrefix := "//" + "契约: docs/"
	var skeletonFiles []string
	var chainFiles []string
	walkErr := filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "openspec", ".wechat-config", ".dev":
				return filepath.SkipDir
			}
			return nil
		}
		rel, relErr := filepath.Rel(repoRoot, path)
		if relErr != nil {
			return relErr
		}
		relSlash := filepath.ToSlash(rel)
		if d.Name() == "skeleton_assert.go" {
			skeletonFiles = append(skeletonFiles, relSlash)
		}
		if strings.HasSuffix(d.Name(), ".go") &&
			relSlash != "assembly/nirvana_coherence_anchor_test.go" &&
			relSlash != "cli/debt_purge_anchor_test.go" {
			raw, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			text := string(raw)
			if strings.Contains(text, spacedChainPrefix) || strings.Contains(text, tightChainPrefix) {
				chainFiles = append(chainFiles, relSlash)
			}
		}
		return nil
	})
	if walkErr != nil {
		t.Fatalf("walk repo root %s: %v", repoRoot, walkErr)
	}
	if len(skeletonFiles) > 0 {
		t.Errorf("found %d retired skeleton_assert.go files (sample: %v)", len(skeletonFiles), skeletonFiles[:min(5, len(skeletonFiles))])
	}
	if len(chainFiles) > 0 {
		t.Errorf("found %d Go files with retired doc contract-chain comments (sample: %v)", len(chainFiles), chainFiles[:min(5, len(chainFiles))])
	}

	shell := NewCLI(nil, query.AuthorizationScope{})
	var stdout, stderr bytes.Buffer
	if code := shell.Main(context.Background(), []string{"bogus"}, &stdout, &stderr); code != 2 {
		t.Fatalf("Main exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "unknown command") {
		t.Fatalf("Main stderr = %q, want named unknown-command refusal", stderr.String())
	}
}

func TestCLIRunRejectsInvalidConfigCleanlyAfterPurge(t *testing.T) {
	t.Chdir(t.TempDir())

	cases := []struct {
		name     string
		args     []string
		wantCode int
		wantErr  string
	}{
		{name: "empty arguments", args: nil, wantCode: 2, wantErr: "usage: tagent"},
		{name: "unknown subcommand", args: []string{"bogus"}, wantCode: 2, wantErr: `unknown command "bogus"`},
		{name: "unknown invoke flag", args: []string{"invoke", "-no-such-flag"}, wantCode: 2, wantErr: "flag provided but not defined"},
		{name: "missing invoke identity", args: []string{"invoke", "-agent", "a"}, wantCode: 2, wantErr: "usage: tagent invoke"},
		{name: "unknown query flag", args: []string{"query", "-no-such-flag"}, wantCode: 2, wantErr: "flag provided but not defined"},
		{name: "unknown start flag", args: []string{"start", "-no-such-flag"}, wantCode: 2, wantErr: "flag provided but not defined"},
	}
	for _, tc := range cases {
		shell := NewCLI(nil, query.AuthorizationScope{})
		var stdout, stderr bytes.Buffer
		code := shell.Main(context.Background(), tc.args, &stdout, &stderr)
		if code == 0 {
			t.Errorf("%s: Main exit code = 0, want non-zero refusal", tc.name)
			continue
		}
		if code != tc.wantCode {
			t.Errorf("%s: Main exit code = %d, want %d (stderr: %s)", tc.name, code, tc.wantCode, stderr.String())
			continue
		}
		if !strings.Contains(stderr.String(), tc.wantErr) {
			t.Errorf("%s: Main stderr = %q, want %q", tc.name, stderr.String(), tc.wantErr)
		}
	}

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read working directory: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("rejected CLI runs left files behind: %v", entries)
	}

	closed := NewCLI(nil, query.AuthorizationScope{})
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	if err := closed.authenticate(req); !errors.Is(err, ErrDiagnosticNotOpen) {
		t.Fatalf("authenticate without credential = %v, want ErrDiagnosticNotOpen", err)
	}

	opened := NewCLI(nil, query.AuthorizationScope{}, WithRequestCredential("secret-token"))
	req = httptest.NewRequest(http.MethodGet, "/healthz", nil)
	if err := opened.authenticate(req); !errors.Is(err, ErrRequestNotAuthenticated) {
		t.Fatalf("authenticate without bearer = %v, want ErrRequestNotAuthenticated", err)
	}
	rec := httptest.NewRecorder()
	opened.handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated diagnostic status = %d, want 401", rec.Code)
	}
}
