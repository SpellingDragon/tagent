package event_test

import (
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
)

func TestFileFactCarriesStaticIdentityAndNoGenerationFields(t *testing.T) {
	base := event.FileFactFor("agent-a", "prompts/system.md", "prompt", "v1", "file \"prompts/system.md\" kind=prompt version=v1\nhello")
	if base.ID == "" {
		t.Fatal("FileFactFor answered an empty identity")
	}
	if !strings.HasPrefix(string(base.ID), "file-") {
		t.Fatalf("FileFactFor identity = %q, want the static file fact prefix", base.ID)
	}
	if repeat := event.FileFactFor("agent-a", "prompts/system.md", "prompt", "v1", "file \"prompts/system.md\" kind=prompt version=v1\nhello"); repeat.ID != base.ID {
		t.Fatalf("repeated FileFactFor identity = %q, want %q", repeat.ID, base.ID)
	}
	for name, other := range map[string]event.FileFact{
		"another agent":       event.FileFactFor("agent-b", "prompts/system.md", "prompt", "v1", base.Description),
		"another path":        event.FileFactFor("agent-a", "prompts/other.md", "prompt", "v1", base.Description),
		"another kind":        event.FileFactFor("agent-a", "prompts/system.md", "skill", "v1", base.Description),
		"another version":     event.FileFactFor("agent-a", "prompts/system.md", "prompt", "v2", base.Description),
		"another description": event.FileFactFor("agent-a", "prompts/system.md", "prompt", "v1", "file \"prompts/system.md\" kind=prompt version=v1\nother"),
	} {
		if other.ID == base.ID {
			t.Errorf("%s answered the same identity %q", name, other.ID)
		}
	}

	committed := base.Event(time.Unix(1700000000, 0).UTC())
	if committed.Key != base.ID || committed.Type != event.TypeFileFact {
		t.Fatalf("committed event = (%q, %q), want (%q, %q)", committed.Key, committed.Type, base.ID, event.TypeFileFact)
	}
	if got := committed.FactType(); got != event.TypeFileFact {
		t.Fatalf("FactType() = %q, want %q", got, event.TypeFileFact)
	}
	if got := base.FactKey(); got != string(base.ID) {
		t.Fatalf("FactKey() = %q, want %q", got, base.ID)
	}
	if committed.Owner.AgentID != "agent-a" {
		t.Fatalf("owner agent = %q, want agent-a", committed.Owner.AgentID)
	}
	if committed.Message.Content != base.Description {
		t.Fatalf("message content = %q, want the description", committed.Message.Content)
	}
	if got := committed.Meta[event.MetaKeyTriggerSource]; got != event.FileFactSourceFile {
		t.Fatalf("trigger source = %q, want %q", got, event.FileFactSourceFile)
	}
	if got := committed.Meta[event.MetaKeyFileFactPath]; got != "prompts/system.md" {
		t.Fatalf("file fact path = %q, want prompts/system.md", got)
	}
	if got := committed.Meta[event.MetaKeyFileFactKind]; got != "prompt" {
		t.Fatalf("file fact kind = %q, want prompt", got)
	}
	if got := committed.Meta[event.MetaKeyFileFactVersion]; got != "v1" {
		t.Fatalf("file fact version = %q, want v1", got)
	}
	for _, retired := range []string{"config_change_dimension", "config_change_generation", "model_from_version", "model_to_version", "model_replacement_result"} {
		if _, held := committed.Meta[retired]; held {
			t.Errorf("file fact carries retired hot reload metadata key %q", retired)
		}
	}
	_, content, found := strings.Cut(committed.Message.Content, "\n")
	if !found || content != "hello" {
		t.Fatalf("file fact content = %q, found=%v, want hello after the header line", content, found)
	}
}
