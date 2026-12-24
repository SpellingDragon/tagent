package file_test

import (
	"context"
	"encoding/json"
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

// TestUnifiedReadFileAndPureSkillKnowledgeSurface verifies unified read_file reads and the skill-only knowledge surface.
// - file.Options exposes BaseDir and Tools without ReadRoots
// - read_file reads relative paths, absolute paths, symlinks, and external readable files consistently
// - tool/knowledge exposes only skill_search and skill_load without read_file
func TestUnifiedReadFileAndPureSkillKnowledgeSurface(t *testing.T) {
	ctx := context.Background()
	parent := t.TempDir()
	baseDir := filepath.Join(parent, "base")
	externalDir := filepath.Join(parent, "external")
	skillRoot := filepath.Join(parent, "skills")

	writeFixtureFile(t, filepath.Join(baseDir, "local.txt"), "LINE-1\nBASE-CONTENT\nLINE-3\n")
	writeFixtureFile(t, filepath.Join(externalDir, "ext.txt"), "EXTERNAL-CONTENT\n")
	writeFixtureFile(t, filepath.Join(skillRoot, "demo", skill.SkillFile), "---\nname: demo\ndescription: \"demo skill\"\n---\n\nbody\n")
	if err := os.Symlink(filepath.Join(externalDir, "ext.txt"), filepath.Join(baseDir, "linked.txt")); err != nil {
		t.Fatalf("symlink external file: %v", err)
	}

	if field, ok := reflect.TypeOf(file.Options{}).FieldByName("ReadRoots"); ok {
		t.Fatalf("file.Options exposes unexpected ReadRoots field (%s)", field.Type)
	}
	if field, ok := reflect.TypeOf(knowledge.Options{}).FieldByName("ReadRoot"); ok {
		t.Fatalf("knowledge.Options exposes unexpected ReadRoot field (%s)", field.Type)
	}

	names := file.Names()
	if len(names) != 7 || !containsName(names, file.ReadFileToolName) {
		t.Fatalf("file.Names() = %v, want 7 names containing %q", names, file.ReadFileToolName)
	}

	surface, err := file.New(file.Options{
		BaseDir: baseDir,
		Tools:   []string{file.ReadFileToolName},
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

	assertRepeatedRead := func(label string, args map[string]any, want string) {
		t.Helper()
		first := callReadFileText(t, surface, args)
		second := callReadFileText(t, surface, args)
		if !strings.Contains(first, want) {
			t.Fatalf("%s: read_file(%v) = %q, want substring %q", label, args, first, want)
		}
		if first != second {
			t.Fatalf("%s: repeated read_file(%v) mismatch: %q != %q", label, args, first, second)
		}
	}
	assertRepeatedRead("base relative", map[string]any{"file_name": "local.txt"}, "BASE-CONTENT")
	assertRepeatedRead("base relative line slice", map[string]any{"file_name": "local.txt", "start_line": 2, "num_lines": 1}, "BASE-CONTENT")
	assertRepeatedRead("base absolute", map[string]any{"file_name": filepath.Join(baseDir, "local.txt")}, "BASE-CONTENT")
	assertRepeatedRead("external absolute", map[string]any{"file_name": filepath.Join(externalDir, "ext.txt")}, "EXTERNAL-CONTENT")
	assertRepeatedRead("symlink to external file", map[string]any{"file_name": "linked.txt"}, "EXTERNAL-CONTENT")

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
	if containsName(gotKnowledge, file.ReadFileToolName) {
		t.Fatalf("knowledge.New exposes %q", file.ReadFileToolName)
	}
	emptyTools, err := knowledge.New(ctx, knowledge.Options{})
	if err != nil {
		t.Fatalf("knowledge.New(empty): %v", err)
	}
	if len(emptyTools) != 0 {
		t.Fatalf("knowledge.New(empty) = %d tools, want 0", len(emptyTools))
	}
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

// callReadFileText invokes read_file and extracts its decoded Contents field.
func callReadFileText(t *testing.T, surface *file.Surface, args map[string]any) string {
	t.Helper()
	rawArgs, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	var callable trpctool.CallableTool
	for _, item := range surface.Tools(context.Background()) {
		if item.Declaration().Name != file.ReadFileToolName {
			continue
		}
		var ok bool
		callable, ok = item.(trpctool.CallableTool)
		if !ok {
			t.Fatalf("tool %q is not callable", file.ReadFileToolName)
		}
		break
	}
	if callable == nil {
		t.Fatalf("surface carries no %q tool", file.ReadFileToolName)
	}
	result, err := callable.Call(context.Background(), rawArgs)
	if err != nil {
		t.Fatalf("read_file(%v) failed: %v", args, err)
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
