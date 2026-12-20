package file_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SpellingDragon/tagent/tool/file"
	"github.com/SpellingDragon/tagent/tool/knowledge"
	"trpc.group/trpc-go/trpc-agent-go/skill"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// TestUnifiedReadFileMultiRootSandboxAndPureSkillKnowledgeSurface verifies multi-root read_file reads and the skill-only knowledge surface.
func TestUnifiedReadFileMultiRootSandboxAndPureSkillKnowledgeSurface(t *testing.T) {
	ctx := context.Background()
	parent := t.TempDir()
	baseDir := filepath.Join(parent, "base")
	rootA := filepath.Join(parent, "rootA")
	rootB := filepath.Join(parent, "rootB")
	skillRoot := filepath.Join(parent, "skills")
	writeFixtureFile(t, filepath.Join(baseDir, "local.txt"), "BASE-CONTENT\n")
	writeFixtureFile(t, filepath.Join(rootA, "a.txt"), "ROOT-A-CONTENT\n")
	writeFixtureFile(t, filepath.Join(rootB, "b.txt"), "ROOT-B-CONTENT\n")
	writeFixtureFile(t, filepath.Join(skillRoot, "demo", skill.SkillFile), "---\nname: demo\ndescription: \"demo skill\"\n---\n\nbody\n")
	if err := os.Symlink(filepath.Join(rootA, "a.txt"), filepath.Join(baseDir, "authorized_link.txt")); err != nil {
		t.Fatalf("symlink authorized rootA file: %v", err)
	}
	t.Chdir(parent)

	names := file.Names()
	if len(names) != 7 || !containsName(names, file.ReadFileToolName) {
		t.Fatalf("file.Names() = %v, want 7 names containing %q", names, file.ReadFileToolName)
	}

	surface, err := file.New(file.Options{
		BaseDir:   baseDir,
		ReadRoots: []string{"./rootA", rootB},
		Tools:     []string{file.ReadFileToolName},
	})
	if err != nil {
		t.Fatalf("file.New: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := surface.Close(); closeErr != nil {
			t.Fatalf("surface.Close: %v", closeErr)
		}
	})

	if got := namesFrom(surface.Tools(ctx)); strings.Join(got, ",") != file.ReadFileToolName {
		t.Fatalf("file surface tools = %v, want [%s]", got, file.ReadFileToolName)
	}

	assertRepeatedRead := func(label, path, want string) {
		t.Helper()
		first := callReadFileText(t, surface, path)
		second := callReadFileText(t, surface, path)
		if !strings.Contains(first, want) {
			t.Fatalf("%s: read_file(%q) = %q, want substring %q", label, path, first, want)
		}
		if first != second {
			t.Fatalf("%s: repeated read_file(%q) mismatch: %q != %q", label, path, first, second)
		}
	}
	assertRepeatedRead("base relative", "local.txt", "BASE-CONTENT")
	assertRepeatedRead("base absolute", filepath.Join(baseDir, "local.txt"), "BASE-CONTENT")
	assertRepeatedRead("relative read rootA absolute path", filepath.Join(rootA, "a.txt"), "ROOT-A-CONTENT")
	assertRepeatedRead("read rootB absolute path", filepath.Join(rootB, "b.txt"), "ROOT-B-CONTENT")
	assertRepeatedRead("symlink to authorized read rootA", "authorized_link.txt", "ROOT-A-CONTENT")

	repo, err := skill.NewFSRepository(skillRoot)
	if err != nil {
		t.Fatalf("skill.NewFSRepository: %v", err)
	}
	knowledgeTools, err := knowledge.New(ctx, knowledge.Options{Skills: repo})
	if err != nil {
		t.Fatalf("knowledge.New(skills): %v", err)
	}
	gotKnowledge := namesFrom(knowledgeTools)
	wantKnowledge := []string{knowledge.SkillSearchToolName, knowledge.SkillLoadToolName}
	if strings.Join(gotKnowledge, ",") != strings.Join(wantKnowledge, ",") {
		t.Fatalf("knowledge.New(skills) = %v, want %v", gotKnowledge, wantKnowledge)
	}
	emptyTools, err := knowledge.New(ctx, knowledge.Options{})
	if err != nil {
		t.Fatalf("knowledge.New(empty): %v", err)
	}
	if len(emptyTools) != 0 {
		t.Fatalf("knowledge.New(empty) = %d tools, want 0", len(emptyTools))
	}
}

// TestUnifiedReadFileRefusesOutOfReadRootsAndRemovedKnowledgeReadTool verifies sandbox refusals and removal of read_file from tool/knowledge.
func TestUnifiedReadFileRefusesOutOfReadRootsAndRemovedKnowledgeReadTool(t *testing.T) {
	ctx := context.Background()
	parent := t.TempDir()
	baseDir := filepath.Join(parent, "base")
	rootA := filepath.Join(parent, "rootA")
	outsideDir := filepath.Join(parent, "outside")
	secretFile := filepath.Join(outsideDir, "secret.txt")
	readonlyFile := filepath.Join(rootA, "ro.txt")
	writeFixtureFile(t, filepath.Join(baseDir, "ok.txt"), "SAFE-LOCAL\n")
	writeFixtureFile(t, readonlyFile, "READ-ONLY-ORIGIN\n")
	writeFixtureFile(t, secretFile, "TOP-SECRET-OUTSIDE\n")

	if err := os.Symlink(secretFile, filepath.Join(baseDir, "escape.txt")); err != nil {
		t.Fatalf("symlink escape file: %v", err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(baseDir, "linkdir")); err != nil {
		t.Fatalf("symlink outside dir: %v", err)
	}
	if err := os.Symlink(secretFile, filepath.Join(rootA, "escape_ro.txt")); err != nil {
		t.Fatalf("symlink escape in rootA: %v", err)
	}
	if err := os.Symlink(readonlyFile, filepath.Join(baseDir, "ro_link.txt")); err != nil {
		t.Fatalf("symlink readonly file: %v", err)
	}
	if err := os.Symlink(filepath.Join(rootA, "new_in_ro.txt"), filepath.Join(baseDir, "ro_dangling.txt")); err != nil {
		t.Fatalf("symlink dangling readonly target: %v", err)
	}
	if err := os.Symlink(filepath.Join(outsideDir, "new_outside.txt"), filepath.Join(baseDir, "out_dangling.txt")); err != nil {
		t.Fatalf("symlink dangling outside target: %v", err)
	}

	if field, ok := reflect.TypeOf(knowledge.Options{}).FieldByName("ReadRoot"); ok {
		t.Errorf("knowledge.Options still exposes ReadRoot field (%s)", field.Type)
	}
	knowledgeTools, err := knowledge.New(ctx, knowledge.Options{})
	if err != nil {
		t.Fatalf("knowledge.New: %v", err)
	}
	if containsName(namesFrom(knowledgeTools), file.ReadFileToolName) {
		t.Errorf("knowledge.New still exposes %q", file.ReadFileToolName)
	}

	if _, missingErr := file.New(file.Options{
		BaseDir:   baseDir,
		ReadRoots: []string{filepath.Join(parent, "missing-root")},
		Tools:     []string{file.ReadFileToolName},
	}); missingErr == nil {
		t.Errorf("file.New accepted a missing read root without error")
	}

	surface, err := file.New(file.Options{
		BaseDir:   baseDir,
		ReadRoots: []string{rootA},
		Tools: []string{
			file.ReadFileToolName,
			file.ReadMultipleFilesToolName,
			file.SaveFileToolName,
			file.ReplaceContentToolName,
		},
	})
	if err != nil {
		t.Fatalf("file.New: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := surface.Close(); closeErr != nil {
			t.Fatalf("surface.Close: %v", closeErr)
		}
	})

	assertReadRefused := func(label, path string) {
		t.Helper()
		rawArgs := marshalArgs(t, map[string]any{"file_name": path})
		result, callErr := invokeTool(t, surface, file.ReadFileToolName, rawArgs)
		if callErr == nil {
			t.Errorf("%s: read_file(%q) succeeded with %v, want named refusal", label, path, result)
		}
		if encoded, mErr := json.Marshal(result); mErr == nil && strings.Contains(string(encoded), "TOP-SECRET-OUTSIDE") {
			t.Errorf("%s: read_file(%q) leaked outside bytes: %s", label, path, encoded)
		}
	}
	assertReadRefused("read_file outside absolute", secretFile)
	assertReadRefused("read_file relative dotdot traversal", "../outside/secret.txt")
	assertReadRefused("read_file relative symlink escape", "escape.txt")
	assertReadRefused("read_file absolute symlink escape in base", filepath.Join(baseDir, "escape.txt"))
	assertReadRefused("read_file symlink directory escape", "linkdir/secret.txt")
	assertReadRefused("read_file symlink escape inside read root", filepath.Join(rootA, "escape_ro.txt"))

	assertMultiRefused := func(label string, patterns []string) {
		t.Helper()
		rawArgs := marshalArgs(t, map[string]any{"patterns": patterns})
		result, callErr := invokeTool(t, surface, file.ReadMultipleFilesToolName, rawArgs)
		if callErr == nil {
			t.Errorf("%s: read_multiple_files(%v) succeeded with %v, want named refusal", label, patterns, result)
		}
		if encoded, mErr := json.Marshal(result); mErr == nil && strings.Contains(string(encoded), "TOP-SECRET-OUTSIDE") {
			t.Errorf("%s: read_multiple_files(%v) leaked outside bytes: %s", label, patterns, encoded)
		}
	}
	assertMultiRefused("read_multiple_files outside absolute", []string{secretFile})
	assertMultiRefused("read_multiple_files symlink escape direct", []string{"escape.txt"})
	assertMultiRefused("read_multiple_files symlink escape glob", []string{"*.txt"})
	assertMultiRefused("read_multiple_files symlink dir glob", []string{"linkdir/*.txt"})

	assertWriteRefused := func(label, toolName string, args map[string]any) {
		t.Helper()
		result, callErr := invokeTool(t, surface, toolName, marshalArgs(t, args))
		if callErr == nil {
			t.Errorf("%s: %s(%v) succeeded with %v, want named refusal", label, toolName, args, result)
		}
	}
	assertWriteRefused("save_file into readonly absolute", file.SaveFileToolName, map[string]any{"file_name": filepath.Join(rootA, "pwn.txt"), "contents": "PWN", "overwrite": true})
	assertWriteRefused("save_file via symlink into readonly", file.SaveFileToolName, map[string]any{"file_name": "ro_link.txt", "contents": "PWN", "overwrite": true})
	assertWriteRefused("save_file via dangling symlink into readonly", file.SaveFileToolName, map[string]any{"file_name": "ro_dangling.txt", "contents": "PWN", "overwrite": true})
	assertWriteRefused("save_file via dangling symlink outside", file.SaveFileToolName, map[string]any{"file_name": "out_dangling.txt", "contents": "PWN", "overwrite": true})
	assertWriteRefused("replace_content via symlink into readonly", file.ReplaceContentToolName, map[string]any{"file_name": "ro_link.txt", "old_string": "READ-ONLY-ORIGIN", "new_string": "PWN"})
	assertWriteRefused("replace_content via symlink outside", file.ReplaceContentToolName, map[string]any{"file_name": "escape.txt", "old_string": "TOP-SECRET-OUTSIDE", "new_string": "PWN"})

	assertFileContent(t, readonlyFile, "READ-ONLY-ORIGIN\n")
	assertFileContent(t, secretFile, "TOP-SECRET-OUTSIDE\n")
	assertAbsent(t, filepath.Join(rootA, "pwn.txt"))
	assertAbsent(t, filepath.Join(rootA, "new_in_ro.txt"))
	assertAbsent(t, filepath.Join(outsideDir, "new_outside.txt"))
}

// writeFixtureFile creates parent directories and writes one test fixture file.
func writeFixtureFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// namesFrom collects declaration names from any tool slice.
func namesFrom[T trpctool.Tool](tools []T) []string {
	names := make([]string, 0, len(tools))
	for _, item := range tools {
		names = append(names, item.Declaration().Name)
	}
	return names
}

// containsName reports whether target appears in names.
func containsName(names []string, target string) bool {
	for _, name := range names {
		if name == target {
			return true
		}
	}
	return false
}

// marshalArgs encodes one JSON tool argument object.
func marshalArgs(t *testing.T, args map[string]any) []byte {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	return raw
}

// invokeTool calls one named tool on the surface.
func invokeTool(t *testing.T, surface *file.Surface, name string, args []byte) (any, error) {
	t.Helper()
	for _, item := range surface.Tools(context.Background()) {
		if item.Declaration().Name != name {
			continue
		}
		callable, ok := item.(trpctool.CallableTool)
		if !ok {
			t.Fatalf("tool %q is not callable", name)
		}
		return callable.Call(context.Background(), args)
	}
	t.Fatalf("surface carries no %q tool", name)
	return nil, nil
}

// callReadFileText invokes read_file and extracts its decoded Contents field.
func callReadFileText(t *testing.T, surface *file.Surface, path string) string {
	t.Helper()
	result, err := invokeTool(t, surface, file.ReadFileToolName, marshalArgs(t, map[string]any{"file_name": path}))
	if err != nil {
		t.Fatalf("read_file(%q) failed: %v", path, err)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	var payload struct {
		Contents string `json:"contents"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal result %s: %v", raw, err)
	}
	return payload.Contents
}

// assertFileContent checks that path holds exact expected bytes.
func assertFileContent(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if string(data) != want {
		t.Fatalf("file %s = %q, want %q", path, string(data), want)
	}
}

// assertAbsent checks that path does not exist.
func assertAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("path %s exists or failed unexpectedly: %v", path, err)
	}
}
