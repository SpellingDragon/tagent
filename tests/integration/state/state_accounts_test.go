// Package state holds integration tests over the static uniform kernel.
package state

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/runtime/state"
	trpcopenai "trpc.group/trpc-go/trpc-agent-go/model/openai"
)

// TestStaticBindingsAndAuthorityRefusals checks the immutable binding table and read authority gates.
func TestStaticBindingsAndAuthorityRefusals(t *testing.T) {
	native := trpcopenai.New("model-entry", trpcopenai.WithAPIKey("test-key"))
	bindings, err := state.NewBindings(map[event.AgentID]state.AgentBinding{
		"user": {Model: native},
	})
	if err != nil {
		t.Fatalf("NewBindings failed: %v", err)
	}
	if bindings.Len() != 1 || len(bindings.AgentIDs()) != 1 || bindings.AgentIDs()[0] != "user" {
		t.Fatalf("bindings summary = (%d, %+v), want one user binding", bindings.Len(), bindings.AgentIDs())
	}
	if _, err := bindings.Get("ghost"); !errors.Is(err, state.ErrAgentUnknown) {
		t.Fatalf("unknown agent error = %v, want ErrAgentUnknown", err)
	}
	if _, err := state.NewBindings(nil); !errors.Is(err, state.ErrBindingsEmpty) {
		t.Fatalf("empty bindings error = %v, want ErrBindingsEmpty", err)
	}
	if _, err := state.NewBindings(map[event.AgentID]state.AgentBinding{"user": {}}); !errors.Is(err, state.ErrBindingIncomplete) {
		t.Fatalf("nil model binding error = %v, want ErrBindingIncomplete", err)
	}
	ctx := context.Background()
	authority := state.NewAuthority()
	addr := event.Address{AgentID: "user", SessionID: "state-session"}
	reader := state.Subject("reader")
	if err := authority.CheckRead(ctx, reader, addr); !errors.Is(err, state.ErrReadNotAllowed) {
		t.Fatalf("check before grant = %v, want ErrReadNotAllowed", err)
	}
	if err := authority.GrantRead(ctx, reader, addr); err != nil {
		t.Fatalf("GrantRead failed: %v", err)
	}
	if err := authority.CheckRead(ctx, reader, addr); err != nil {
		t.Fatalf("check after grant = %v, want nil", err)
	}
	other := event.Address{AgentID: "user", SessionID: "other-session"}
	if err := authority.CheckRead(ctx, reader, other); !errors.Is(err, state.ErrReadNotAllowed) {
		t.Fatalf("check on ungranted target = %v, want ErrReadNotAllowed", err)
	}
}

// TestDurableCommitAndMailboxEstablish checks durable commit snapshots and mailbox site establishment.
func TestDurableCommitAndMailboxEstablish(t *testing.T) {
	ctx := context.Background()
	native := trpcopenai.New("model-entry", trpcopenai.WithAPIKey("test-key"))
	var _ model.Model = native
	store, err := openMemoryStore(ctx)
	if err != nil {
		t.Fatalf("open fact store: %v", err)
	}
	defer store.Close()
	commit := state.NewEmptyDurableCommit(store, nil)
	if commit.Name() != state.DurableCommitConsumerName {
		t.Fatalf("commit consumer name = %q, want %q", commit.Name(), state.DurableCommitConsumerName)
	}
	snapshot, err := commit.Snapshot(ctx, event.Address{})
	if err != nil || !json.Valid(snapshot) {
		t.Fatalf("commit Snapshot = (%q, %v), want valid JSON", snapshot, err)
	}
	fresh := state.NewEmptyDurableCommit(store, nil)
	if err := fresh.Restore(ctx, event.Address{}, snapshot); err != nil {
		t.Fatalf("commit Restore failed: %v", err)
	}
	authority := state.NewAuthority()
	mailbox := state.NewMemoryStore(authority, commit)
	addr := event.Address{AgentID: "user", SessionID: "mailbox-session"}
	instance := event.InstanceID("instance-1")
	session, err := mailbox.Establish(ctx, addr, instance)
	if err != nil || session == nil {
		t.Fatalf("Establish = (%+v, %v), want a session", session, err)
	}
	if _, err := mailbox.Establish(ctx, event.Address{AgentID: "user"}, instance); !errors.Is(err, state.ErrIncompleteAddress) {
		t.Fatalf("incomplete address Establish error = %v, want ErrIncompleteAddress", err)
	}
}
