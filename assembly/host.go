package assembly

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/delivery"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
)

// withWorkDir sets the working directory relative declaration paths anchor to.
func withWorkDir(dir string) HostOption {
	return func(c *assemblyConfig) { c.workDir = dir }
}

// Host is one assembled host document beside the outbound message face supplied by the deployment.
type Host struct {
	run   *Run
	entry event.AgentID

	once        sync.Once
	closed      bool
	mu          sync.Mutex
	closeReport agent.DrainReport
	closeErr    error
}

// Boot loads configPath through api/config, anchors relative paths once to its
// directory, constructs native models from declared providers, and assembles the host.
func Boot(configPath string, opts ...HostOption) (*Host, error) {
	if strings.TrimSpace(configPath) == "" {
		return nil, ErrHostConfigMissing
	}
	absPath, err := filepath.Abs(configPath)
	if err != nil {
		return nil, err
	}
	baseDir := filepath.Dir(absPath)
	decl, err := config.LoadDeclaration(absPath)
	if err != nil {
		return nil, err
	}
	prepared, _, err := normalizeDeclaration(decl, baseDir)
	if err != nil {
		return nil, err
	}
	models, err := nativeModelsFor(context.Background(), prepared)
	if err != nil {
		return nil, err
	}
	natives := make(map[event.AgentID]NativeAgent, len(prepared.Agents))
	for _, spec := range prepared.Agents {
		id := event.AgentID(spec.ID)
		natives[id] = NativeAgent{Model: models[id]}
	}
	options := append([]HostOption(nil), opts...)
	options = append(options, withWorkDir(baseDir))
	run, err := Assemble(context.Background(), prepared, natives, options...)
	if err != nil {
		return nil, err
	}
	return &Host{
		run:   run,
		entry: event.AgentID(prepared.Entry),
	}, nil
}

// Invoke drives one invocation at the explicit address and waits for its first consumed segment.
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

// Approvals returns the shared approval manager of this host, or nil when approval is not enabled.
func (h *Host) Approvals() *approval.ApprovalManager {
	if h == nil || h.run == nil {
		return nil
	}
	return h.run.Approvals()
}

// EntryAgent reports the entry agent identity the document declares.
func (h *Host) EntryAgent() event.AgentID {
	if h == nil {
		return ""
	}
	return h.entry
}

// closeOnceWith runs the single shutdown of h under req and caches its drain report and error.
func (h *Host) closeOnceWith(ctx context.Context, req agent.CloseRequest) (agent.DrainReport, error) {
	if h == nil || h.run == nil {
		return agent.DrainReport{}, ErrHostClosed
	}
	if _, err := req.Resolve(); err != nil {
		return agent.DrainReport{}, err
	}
	h.once.Do(func() {
		if ctx == nil {
			ctx = context.Background()
		}
		report, err := h.run.Close(ctx, req)
		h.mu.Lock()
		h.closed = true
		h.closeReport = report
		h.closeErr = err
		h.mu.Unlock()
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.closeReport, h.closeErr
}

// Quiesce drains the run inside the budget the request names.
func (h *Host) Quiesce(ctx context.Context, req agent.CloseRequest) (agent.DrainReport, error) {
	return h.closeOnceWith(ctx, req)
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

// Close drains every consumer, writes final checkpoints, closes composed flows and releases storage.
func (h *Host) Close(ctx context.Context) error {
	if h == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	deadline := time.Now().Add(10 * time.Second)
	if ctxDeadline, ok := ctx.Deadline(); ok {
		deadline = ctxDeadline
	}
	_, err := h.closeOnceWith(ctx, agent.CloseRequest{Timeout: deadline})
	return err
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

// ErrHostSenderMissing reports a host that admits an invocation beside no outbound message sender.
var ErrHostSenderMissing = errors.New("tagent: the host carries no outbound message sender")
