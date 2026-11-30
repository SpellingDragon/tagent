// Package assemblyexample shows how a host satisfies the SessionFolds port.
//
// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
package assemblyexample

import (
	"context"
	"fmt"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/assembly"
	"github.com/SpellingDragon/tagent/memory/replay"
)

type demoFolds struct {
	projections map[event.Address]*replay.ReplayProjection
	windows     map[event.Address]assembly.FoldWindow
	owners      map[event.EventID]event.Address
	filed       []event.CompressRequest
	requested   []event.Address
}

func (f *demoFolds) SessionOf(_ context.Context, id event.EventID) (event.Address, bool) {
	addr, held := f.owners[id]
	return addr, held
}

func (f *demoFolds) ProjectionOf(_ context.Context, addr event.Address) (*replay.ReplayProjection, assembly.FoldWindow, bool) {
	projection, held := f.projections[addr]
	if !held {
		return nil, assembly.FoldWindow{}, false
	}
	return projection, f.windows[addr], true
}

func (f *demoFolds) RequestCheckpoint(_ context.Context, addr event.Address) {
	f.requested = append(f.requested, addr)
}

func (f *demoFolds) FileCompressRequest(_ context.Context, _ event.Address, request event.CompressRequest, _ assembly.FoldWindow) error {
	f.filed = append(f.filed, request)
	return nil
}

// ExampleSessionFolds demonstrates the face a host fills for the age fold
// plugin: the chain of one commit, the projection and window that chain
// registered, the checkpoint request a reached threshold asks for, and the
// filing of the judgment a fold answered — the plugin holds no chain and no
// ledger of its own.
func ExampleSessionFolds() {
	addr := event.Address{AgentID: "agent-a", SessionID: "chat-a"}
	folds := &demoFolds{
		projections: map[event.Address]*replay.ReplayProjection{addr: replay.NewReplayProjection()},
		windows:     map[event.Address]assembly.FoldWindow{addr: {ContextWindow: 1000}},
		owners:      map[event.EventID]event.Address{"evt-1": addr},
	}
	var face assembly.SessionFolds = folds
	plugin := assembly.NewAgeFoldPlugin(face)
	_ = plugin.ObserveCommit(context.Background(), "evt-1")
	fmt.Println(plugin.Name())
}
