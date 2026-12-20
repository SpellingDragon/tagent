// The knowledge surface over the deployment's skill repository.
package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"trpc.group/trpc-go/trpc-agent-go/skill"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// TestNewSurface checks that New returns [skill_search, skill_load] when Skills is wired and an empty slice when Skills is nil.
func TestNewSurface(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	repository := knowledgeRepository(t, dir)

	t.Run("skills wired", func(t *testing.T) {
		surface, err := New(ctx, Options{Skills: repository})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		got := make([]string, 0, len(surface))
		for _, tool := range surface {
			got = append(got, tool.Declaration().Name)
		}
		want := []string{SkillSearchToolName, SkillLoadToolName}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("surface = %v, want %v", got, want)
		}
	})

	t.Run("no skill repository", func(t *testing.T) {
		surface, err := New(ctx, Options{})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if len(surface) != 0 {
			t.Fatalf("surface = %d tools, want 0 beside no skill repository", len(surface))
		}
	})
}

// TestSkillSearch checks case-insensitive matching, empty listing, limit clamping, and missing-repository refusal.
func TestSkillSearch(t *testing.T) {
	ctx := context.Background()
	surface := knowledgeSurface(t, ctx)
	search := surface[SkillSearchToolName]

	t.Run("a query matches name and description", func(t *testing.T) {
		answer := searchAnswerOf(t, search, `{"query":"DEPLOY"}`)
		if answer.Count != 1 || len(answer.Skills) != 1 || answer.Skills[0].Name != "deploy-runbook" {
			t.Fatalf("answer = %+v, want the deploy runbook the description matches", answer)
		}
		if answer.Tool != SkillSearchToolName {
			t.Fatalf("answer tool = %q, want %q", answer.Tool, SkillSearchToolName)
		}
	})

	t.Run("an empty query lists the repository", func(t *testing.T) {
		answer := searchAnswerOf(t, search, `{}`)
		if answer.Count != 2 {
			t.Fatalf("answer = %+v, want both skills of the repository", answer)
		}
	})

	t.Run("the page bound clamps", func(t *testing.T) {
		answer := searchAnswerOf(t, search, `{"limit":1}`)
		if answer.Count != 1 {
			t.Fatalf("answer = %+v, want the one skill the page bound names", answer)
		}
		answer = searchAnswerOf(t, search, `{"limit":500}`)
		if answer.Count != 2 {
			t.Fatalf("answer = %+v, want the ceiling to carry every match instead of refusing the call", answer)
		}
	})

	t.Run("a surface beside no repository refuses by name", func(t *testing.T) {
		_, err := (&skillSearchTool{}).Call(ctx, []byte(`{}`))
		if !errors.Is(err, ErrSkillsMissing) {
			t.Fatalf("search beside no repository = %v, want the named refusal", err)
		}
	})
}

// TestSkillLoad checks that skill_load answers the loaded receipt and refuses unknown skill names.
func TestSkillLoad(t *testing.T) {
	ctx := context.Background()
	load := knowledgeSurface(t, ctx)[SkillLoadToolName]

	answer, err := load.Call(ctx, []byte(`{"skill":"deploy-runbook"}`))
	if err != nil {
		t.Fatalf("skill_load(deploy-runbook): %v", err)
	}
	if text := renderAnswer(t, answer); !strings.Contains(text, "loaded: deploy-runbook") {
		t.Fatalf("skill_load answered %q, want the loaded skill named back", text)
	}

	if _, err := load.Call(ctx, []byte(`{"skill":"no-such-skill"}`)); err == nil {
		t.Fatal("skill_load of a name the repository does not hold answered without a refusal")
	}
}

// knowledgeSurface assembles the two-tool skill surface over a temporary repository.
func knowledgeSurface(t *testing.T, ctx context.Context) map[string]trpctool.CallableTool {
	t.Helper()
	dir := t.TempDir()
	repository := knowledgeRepository(t, dir)
	surface, err := New(ctx, Options{Skills: repository})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	out := make(map[string]trpctool.CallableTool, len(surface))
	for _, tool := range surface {
		out[tool.Declaration().Name] = tool
	}
	return out
}

// knowledgeRepository writes two skills under the given root and returns the
// repository over them.
func knowledgeRepository(t *testing.T, root string) skill.Repository {
	t.Helper()
	writeKnowledgeSkill(t, root, "deploy-runbook", "the deployment runbook", "run the deploy\n")
	writeKnowledgeSkill(t, root, "greet", "greet the user", "say hello\n")
	repository, err := skill.NewFSRepository(filepath.Join(root, "skills"))
	if err != nil {
		t.Fatalf("open the skill repository: %v", err)
	}
	return repository
}

// writeKnowledgeSkill writes one skill folder under the root.
func writeKnowledgeSkill(t *testing.T, root, name, description, body string) {
	t.Helper()
	dir := filepath.Join(root, "skills", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create the skill directory %s: %v", dir, err)
	}
	content := "---\nname: " + name + "\ndescription: \"" + description + "\"\n---\n\n" + body
	if err := os.WriteFile(filepath.Join(dir, skill.SkillFile), []byte(content), 0o644); err != nil {
		t.Fatalf("write the skill file %s: %v", filepath.Join(dir, skill.SkillFile), err)
	}
}

// searchAnswerOf runs one search call and decodes its answer.
func searchAnswerOf(t *testing.T, tool trpctool.CallableTool, args string) searchAnswer {
	t.Helper()
	answer, err := tool.Call(context.Background(), []byte(args))
	if err != nil {
		t.Fatalf("skill_search(%s): %v", args, err)
	}
	text := renderAnswer(t, answer)
	var decoded searchAnswer
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		t.Fatalf("skill_search(%s) answered unparsable JSON %q: %v", args, text, err)
	}
	return decoded
}

// renderAnswer reports the text one tool answered with: the string it returned,
// or the JSON rendering of the structured answer the tRPC tools hand back.
func renderAnswer(t *testing.T, answer any) string {
	t.Helper()
	if text, ok := answer.(string); ok {
		return text
	}
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatalf("encode the answer %T: %v", answer, err)
	}
	return string(encoded)
}
