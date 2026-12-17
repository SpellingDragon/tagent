package assembly

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/delivery"
)

// withHostDocument attaches the decoded host document to one assembly.
func withHostDocument(doc *hostDocument) HostOption {
	return func(c *assemblyConfig) { c.doc = doc }
}

// withPromptDir sets the directory declared prompt files resolve against.
func withPromptDir(dir string) HostOption {
	return func(c *assemblyConfig) { c.promptDir = dir }
}

// withWorkDir sets the working directory of the assembled run.
func withWorkDir(dir string) HostOption {
	return func(c *assemblyConfig) { c.workDir = dir }
}

// Host is one assembled host document: the static runtime the document
// declares beside the outbound message face the deployment supplies.
type Host struct {
	run   *Run
	entry event.AgentID

	once        sync.Once
	closed      bool
	mu          sync.Mutex
	closeReport agent.DrainReport
	closeErr    error
}

// Boot reads one host document and returns the assembled host: the declaration
// is resolved from the document, the native models are constructed from its
// providers, the single-layer fact store opens, the static binding table and
// the plugin registry pipelines are assembled, and the checkpoint coordinator
// restores the recorded state.
func Boot(configPath string, opts ...HostOption) (*Host, error) {
	doc, err := loadHostDocument(configPath)
	if err != nil {
		return nil, err
	}
	decl, err := doc.Declaration()
	if err != nil {
		return nil, err
	}
	models, err := doc.nativeModels(context.Background())
	if err != nil {
		return nil, err
	}
	natives := make(map[event.AgentID]NativeAgent, len(decl.Agents))
	for _, spec := range decl.Agents {
		natives[event.AgentID(spec.ID)] = NativeAgent{Model: models[spec.ID]}
	}
	workDir := filepath.Dir(configPath)
	options := append([]HostOption(nil), opts...)
	options = append(options, withHostDocument(doc), withPromptDir(doc.PromptDir), withWorkDir(workDir))
	if strings.TrimSpace(doc.Storage.Type) != "" {
		options = append(options, WithStorage(ledger.StorageConfig{
			Type: ledger.StorageType(strings.TrimSpace(doc.Storage.Type)),
			Root: doc.Storage.Root,
		}))
	}
	run, err := Assemble(context.Background(), decl, natives, options...)
	if err != nil {
		return nil, err
	}
	return &Host{
		run:   run,
		entry: event.AgentID(decl.Entry),
	}, nil
}

// Invoke drives one invocation at the explicit address and waits for its first
// consumed segment.
func (h *Host) Invoke(ctx context.Context, req InvokeRequest) (agent.Turn, error) {
	if h == nil || h.run == nil {
		return agent.Turn{}, ErrHostClosed
	}
	h.mu.Lock()
	closed := h.closed
	h.mu.Unlock()
	if closed {
		return agent.Turn{}, ErrHostClosed
	}
	return h.run.Invoke(ctx, req)
}

// Run returns the assembled runtime of this host.
func (h *Host) Run() *Run {
	if h == nil {
		return nil
	}
	return h.run
}

// EntryAgent reports the entry agent identity the document declares.
func (h *Host) EntryAgent() event.AgentID {
	if h == nil {
		return ""
	}
	return h.entry
}

// Quiesce drains the run inside the budget the request names.
func (h *Host) Quiesce(ctx context.Context, req agent.CloseRequest) (agent.DrainReport, error) {
	if h == nil || h.run == nil {
		return agent.DrainReport{}, ErrHostClosed
	}
	return h.run.Close(ctx, req)
}

// CloseReport reports the outcome of the close that already ran.
func (h *Host) CloseReport() agent.DrainReport {
	if h == nil {
		return agent.DrainReport{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.closeReport
}

// Close drains every consumer, writes the final session checkpoints, closes
// the composed flows and releases the fact store and its directory write lock.
func (h *Host) Close(ctx context.Context) error {
	if h == nil {
		return nil
	}
	h.once.Do(func() {
		if ctx == nil {
			ctx = context.Background()
		}
		deadline := time.Now().Add(10 * time.Second)
		if ctxDeadline, ok := ctx.Deadline(); ok {
			deadline = ctxDeadline
		}
		report, err := h.run.Close(ctx, agent.CloseRequest{Timeout: deadline})
		h.mu.Lock()
		h.closed = true
		h.closeReport = report
		h.closeErr = err
		h.mu.Unlock()
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.closeErr
}

// HeldDeliveries returns every obligation currently parked for operator review.
func (h *Host) HeldDeliveries() []HeldDelivery {
	if h == nil || h.run == nil || h.run.deliveryConsumer == nil {
		return nil
	}
	return h.run.deliveryConsumer.HeldDeliveries()
}

// ApproveDelivery dispatches one held obligation through the outbound sender.
func (h *Host) ApproveDelivery(ctx context.Context, id string) error {
	if h == nil || h.run == nil || h.run.deliveryConsumer == nil {
		return delivery.ErrDeliveryNotFound
	}
	return h.run.deliveryConsumer.Approve(ctx, id)
}

// RefuseDelivery settles one held obligation as refused.
func (h *Host) RefuseDelivery(ctx context.Context, id string) error {
	if h == nil || h.run == nil || h.run.deliveryConsumer == nil {
		return delivery.ErrDeliveryNotFound
	}
	return h.run.deliveryConsumer.Refuse(ctx, id)
}

// ErrHostSenderMissing reports a host that admits an invocation at the user
// address beside no outbound message sender.
var ErrHostSenderMissing = errors.New("tagent: the host carries no outbound message sender")
