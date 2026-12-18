// Package plugin states the uniform extension pipeline of tagent: one Verdict
// vocabulary shared by every phase, isomorphic PreHook and PostHook chains over
// request, call, delivery and committed-fact payloads, and the parameterized
// Module and Bundle registry that composes them into one Flow.
package plugin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

const (
	defaultUnwiredHoldReason = "call held for approval without an approval module mounted"
	defaultUnwiredHoldRule   = "approval.unwired"
)

type diagnosticEntry struct {
	name string
	fn   DiagnosticsFunc
}

// Flow is the composed pipeline one set of module bundles answers: the chained
// hooks of the request, call and delivery stages, the chained post-commit
// observer, the stateful consumers, the module tools, the optional module
// diagnostics and a Close that runs the bundle close functions in reverse build
// order once.
type Flow struct {
	Request   RequestHook
	Call      CallHook
	Delivery  DeliveryHook
	Observe   FactObserver
	Consumers []StatefulConsumer
	Tools     []trpctool.Tool

	composed      bool
	requestHooks  []RequestHook
	callHooks     []CallHook
	deliveryHooks []DeliveryHook
	observers     []FactObserver
	diagnostics   []diagnosticEntry

	once     sync.Once
	closers  []func(context.Context) error
	closeErr error
}

// Pipeline names the composed flow under the domain interface vocabulary.
type Pipeline = Flow

// composeGuardedCall chains call hooks and turns any unconsumed delegated hold
// marker into a fail-closed denial at the tail of the call pipeline.
func composeGuardedCall(hooks ...CallHook) CallHook {
	composed := ComposePre(hooks...)
	return func(ctx context.Context, in CallPayload) (CallPayload, Verdict, error) {
		out, verdict, err := composed(ctx, in)
		if err != nil {
			return out, verdict, err
		}
		if verdict.Kind == VerdictAllow && out.Meta[MetaHoldRequested] == "true" {
			reason := strings.TrimSpace(out.Meta[MetaHoldReason])
			if reason == "" {
				reason = defaultUnwiredHoldReason
			}
			rule := strings.TrimSpace(out.Meta[MetaHoldRule])
			if rule == "" {
				rule = defaultUnwiredHoldRule
			}
			return out, Deny(reason, rule), nil
		}
		return out, verdict, nil
	}
}

// NewFlow composes the bundles into one flow in bundle order. An empty bundle
// name, a duplicate bundle name, a nil hook and a nil consumer each refuse the
// flow by name; when any check fails no flow is returned.
func NewFlow(bundles ...Bundle) (*Flow, error) {
	names := make(map[string]bool, len(bundles))
	var (
		requestHooks  []RequestHook
		callHooks     []CallHook
		deliveryHooks []DeliveryHook
		observers     []FactObserver
		consumers     []StatefulConsumer
		tools         []trpctool.Tool
		diagnostics   []diagnosticEntry
		closers       []func(context.Context) error
	)
	for i, bundle := range bundles {
		if bundle.Name == "" {
			return nil, fmt.Errorf("%w: bundle %d carries no name", ErrInvalidBundle, i)
		}
		if names[bundle.Name] {
			return nil, fmt.Errorf("%w: %q", ErrDuplicateBundle, bundle.Name)
		}
		names[bundle.Name] = true
		for j, hook := range bundle.RequestHooks {
			if hook == nil {
				return nil, fmt.Errorf("%w: bundle %q request hook %d", ErrHookNil, bundle.Name, j)
			}
			requestHooks = append(requestHooks, hook)
		}
		for j, hook := range bundle.CallHooks {
			if hook == nil {
				return nil, fmt.Errorf("%w: bundle %q call hook %d", ErrHookNil, bundle.Name, j)
			}
			callHooks = append(callHooks, hook)
		}
		for j, hook := range bundle.DeliveryHooks {
			if hook == nil {
				return nil, fmt.Errorf("%w: bundle %q delivery hook %d", ErrHookNil, bundle.Name, j)
			}
			deliveryHooks = append(deliveryHooks, hook)
		}
		for j, hook := range bundle.FactObservers {
			if hook == nil {
				return nil, fmt.Errorf("%w: bundle %q fact observer %d", ErrHookNil, bundle.Name, j)
			}
			observers = append(observers, hook)
		}
		for j, consumer := range bundle.Consumers {
			if consumer == nil {
				return nil, fmt.Errorf("%w: bundle %q consumer %d", ErrInvalidBundle, bundle.Name, j)
			}
			consumers = append(consumers, consumer)
		}
		for j, tool := range bundle.Tools {
			if tool == nil {
				return nil, fmt.Errorf("%w: bundle %q tool %d", ErrInvalidBundle, bundle.Name, j)
			}
			tools = append(tools, tool)
		}
		if bundle.Diagnostics != nil {
			diagnostics = append(diagnostics, diagnosticEntry{name: bundle.Name, fn: bundle.Diagnostics})
		}
		if bundle.Close != nil {
			closers = append(closers, bundle.Close)
		}
	}
	flow := &Flow{
		Request:       ComposePre(requestHooks...),
		Call:          composeGuardedCall(callHooks...),
		Delivery:      ComposePre(deliveryHooks...),
		Observe:       ComposePost(observers...),
		Consumers:     consumers,
		Tools:         tools,
		composed:      true,
		requestHooks:  requestHooks,
		callHooks:     callHooks,
		deliveryHooks: deliveryHooks,
		observers:     observers,
		diagnostics:   diagnostics,
		closers:       closers,
	}
	return flow, nil
}

// CombineFlows joins multiple flows in order into one pipeline with a single
// tail call guard, merged diagnostics and combined closers.
func CombineFlows(flows ...*Flow) *Flow {
	var (
		nonNil        int
		requestHooks  []RequestHook
		callHooks     []CallHook
		deliveryHooks []DeliveryHook
		observers     []FactObserver
		consumers     []StatefulConsumer
		tools         []trpctool.Tool
		diagnostics   []diagnosticEntry
		diagIndex     = map[string]int{}
		closers       []func(context.Context) error
	)
	for _, flow := range flows {
		if flow == nil {
			continue
		}
		nonNil++
		if flow.composed {
			requestHooks = append(requestHooks, flow.requestHooks...)
			callHooks = append(callHooks, flow.callHooks...)
			deliveryHooks = append(deliveryHooks, flow.deliveryHooks...)
			observers = append(observers, flow.observers...)
		} else {
			if len(flow.requestHooks) > 0 {
				requestHooks = append(requestHooks, flow.requestHooks...)
			} else if flow.Request != nil {
				requestHooks = append(requestHooks, flow.Request)
			}
			if len(flow.callHooks) > 0 {
				callHooks = append(callHooks, flow.callHooks...)
			} else if flow.Call != nil {
				callHooks = append(callHooks, flow.Call)
			}
			if len(flow.deliveryHooks) > 0 {
				deliveryHooks = append(deliveryHooks, flow.deliveryHooks...)
			} else if flow.Delivery != nil {
				deliveryHooks = append(deliveryHooks, flow.Delivery)
			}
			if len(flow.observers) > 0 {
				observers = append(observers, flow.observers...)
			} else if flow.Observe != nil {
				observers = append(observers, flow.Observe)
			}
		}
		consumers = append(consumers, flow.Consumers...)
		tools = append(tools, flow.Tools...)
		for _, entry := range flow.diagnostics {
			if entry.fn == nil {
				continue
			}
			if idx, exists := diagIndex[entry.name]; exists {
				diagnostics[idx] = entry
			} else {
				diagIndex[entry.name] = len(diagnostics)
				diagnostics = append(diagnostics, entry)
			}
		}
		closers = append(closers, flow.closers...)
	}
	if nonNil == 0 {
		return nil
	}
	return &Flow{
		Request:       ComposePre(requestHooks...),
		Call:          composeGuardedCall(callHooks...),
		Delivery:      ComposePre(deliveryHooks...),
		Observe:       ComposePost(observers...),
		Consumers:     slices.Clone(consumers),
		Tools:         slices.Clone(tools),
		composed:      true,
		requestHooks:  slices.Clone(requestHooks),
		callHooks:     slices.Clone(callHooks),
		deliveryHooks: slices.Clone(deliveryHooks),
		observers:     slices.Clone(observers),
		diagnostics:   slices.Clone(diagnostics),
		closers:       slices.Clone(closers),
	}
}

// Diagnostics collects read-only diagnostic readings from mounted modules that
// declared a diagnostics function, keyed by bundle name.
func (f *Flow) Diagnostics(ctx context.Context) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f == nil {
		return map[string]any{}, nil
	}
	out := make(map[string]any, len(f.diagnostics))
	var errs []error
	for _, entry := range f.diagnostics {
		if entry.fn == nil {
			continue
		}
		reading, err := entry.fn(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("plugin: diagnostics %q: %w", entry.name, err))
			continue
		}
		out[entry.name] = reading
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return out, nil
}

// Close runs the bundle close functions in reverse build order and joins their
// errors. A repeated call answers the first result without running a closer
// again.
func (f *Flow) Close(ctx context.Context) error {
	if f == nil {
		return nil
	}
	f.once.Do(func() {
		var errs []error
		for i := len(f.closers) - 1; i >= 0; i-- {
			if err := f.closers[i](ctx); err != nil {
				errs = append(errs, fmt.Errorf("plugin: close bundle closer %d: %w", i, err))
			}
		}
		f.closeErr = errors.Join(errs...)
	})
	return f.closeErr
}
