// 契约: docs/adr/0007-generation-scoped-runtime-plugin-lifecycle.md
package state

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
)

type stubGenFaces struct {
	faces map[Generation]map[event.AgentID]string
}

func (s stubGenFaces) Face(gen Generation) (map[event.AgentID]string, bool) {
	held, ok := s.faces[gen]
	return held, ok
}

func TestGenRegistryConsumersAndFaces(t *testing.T) {
	reg := NewGenRegistry()
	if err := reg.Register(GenRegistration{}); err == nil {
		t.Fatal("Register accepted empty consumer name")
	}
	if err := reg.Register(GenRegistration{Name: "alpha"}); err == nil {
		t.Fatal("Register accepted nil builder")
	}

	var order []string
	if err := reg.Register(GenRegistration{
		Name: "alpha",
		BuildGen: func(_ context.Context, _ *config.Declaration, _ Generation) (GenResources, error) {
			order = append(order, "build:alpha")
			leases := NewLeases()
			leases.Register(GenLeaseKind, "alpha-res", func(context.Context) error {
				order = append(order, "release:alpha")
				return nil
			})
			return GenResources{
				Resources: leases,
				Restore:   func() { order = append(order, "restore:alpha") },
			}, nil
		},
	}); err != nil {
		t.Fatalf("Register alpha: %v", err)
	}
	if err := reg.Register(GenRegistration{
		Name: "alpha",
		BuildGen: func(_ context.Context, _ *config.Declaration, _ Generation) (GenResources, error) {
			return GenResources{}, nil
		},
	}); err == nil {
		t.Fatal("Register accepted duplicate consumer name")
	}
	if err := reg.Register(GenRegistration{
		Name: "beta",
		BuildGen: func(_ context.Context, _ *config.Declaration, gen Generation) (GenResources, error) {
			if gen == 2 {
				return GenResources{}, errors.New("refused beta")
			}
			order = append(order, "build:beta")
			return GenResources{
				Restore: func() { order = append(order, "restore:beta") },
			}, nil
		},
	}); err != nil {
		t.Fatalf("Register beta: %v", err)
	}

	reg.LockPublish()
	built, err := reg.Build(context.Background(), &config.Declaration{Entry: "a"}, 1)
	reg.UnlockPublish()
	if err != nil {
		t.Fatalf("Build generation 1: %v", err)
	}
	if len(built) != 2 {
		t.Fatalf("built len = %d, want 2", len(built))
	}

	leases := []LeaseRef{
		{Kind: GenLeaseKind, Key: GenLeaseKey(1, "alpha"), Ref: "r1"},
	}
	consumers := reg.Consumers(1, leases)
	want := []GenerationConsumer{
		{Name: "alpha", Exclusive: "gen:1:alpha", Registered: true},
		{Name: "beta", Exclusive: "gen:1:beta", Registered: false},
	}
	if !slices.Equal(consumers, want) {
		t.Fatalf("Consumers = %+v, want %+v", consumers, want)
	}

	order = nil
	if _, err := reg.Build(context.Background(), &config.Declaration{Entry: "a"}, 2); err == nil {
		t.Fatal("Build generation 2 succeeded beside failing beta builder")
	}
	wantRollback := []string{"build:alpha", "restore:alpha", "release:alpha"}
	if !slices.Equal(order, wantRollback) {
		t.Fatalf("rollback order = %v, want %v", order, wantRollback)
	}

	var faces GenerationFaces[string] = stubGenFaces{
		faces: map[Generation]map[event.AgentID]string{
			1: {"a": "face-a"},
		},
	}
	if got, ok := faces.Face(1); !ok || got["a"] != "face-a" {
		t.Fatalf("Face(1) = (%v, %v), want face-a", got, ok)
	}
	if _, ok := faces.Face(2); ok {
		t.Fatal("Face(2) reported present for unregistered generation")
	}
}
