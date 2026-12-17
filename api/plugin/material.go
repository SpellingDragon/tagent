// Package plugin states the uniform extension pipeline of tagent: one Verdict
// vocabulary shared by every phase, isomorphic PreHook and PostHook chains over
// request, call, delivery and committed-fact payloads, and the parameterized
// Module and Bundle registry that composes them into one Flow.
package plugin

import (
	"context"
	"errors"
	"fmt"
	"sync"

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// Flow is the composed pipeline one set of module bundles answers: the chained
// hooks of the request, call and delivery stages, the chained post-commit
// observer, the stateful consumers, the module tools and a Close that runs the
// bundle close functions in reverse build order once.
type Flow struct {
	Request   RequestHook
	Call      CallHook
	Delivery  DeliveryHook
	Observe   FactObserver
	Consumers []StatefulConsumer
	Tools     []trpctool.Tool

	once     sync.Once
	closers  []func(context.Context) error
	closeErr error
}

// Pipeline names the composed flow under the domain interface vocabulary.
type Pipeline = Flow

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
		if bundle.Close != nil {
			closers = append(closers, bundle.Close)
		}
	}
	flow := &Flow{
		Request:   ComposePre(requestHooks...),
		Call:      ComposePre(callHooks...),
		Delivery:  ComposePre(deliveryHooks...),
		Observe:   ComposePost(observers...),
		Consumers: consumers,
		Tools:     tools,
		closers:   closers,
	}
	return flow, nil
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
