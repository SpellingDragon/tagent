// Package plugin states the uniform extension pipeline of tagent: one Verdict
// vocabulary shared by every phase, isomorphic PreHook and PostHook chains over
// request, call, delivery and committed-fact payloads, and the parameterized
// Module and Bundle registry that composes them into one Flow.
package plugin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"

	"github.com/SpellingDragon/tagent/api/event"
)

type diagnosticEntry struct {
	name string
	fn   DiagnosticsFunc
}

// Flow is the composed pipeline one set of module bundles answers: the chained
// hooks of the request, call and delivery stages, the chained post-commit and
// model observers, the stateful consumers, the module tools, the deduplicated
// background sessions, the optional module diagnostics and a Close that runs
// the bundle close functions in reverse composed order once.
type Flow struct {
	Request            RequestHook
	Call               CallHook
	Delivery           DeliveryHook
	Observe            FactObserver
	ModelObserve       ModelObserver
	Consumers          []StatefulConsumer
	Tools              []trpctool.Tool
	BackgroundSessions []event.SessionID

	diagnostics []diagnosticEntry

	once     sync.Once
	closers  []func(context.Context) error
	closeErr error
}

// Pipeline names the composed flow under the domain interface vocabulary.
type Pipeline = Flow

// NewFlow validates the bundles in declaration order, then composes them into
// one flow sorted stably by ascending Bundle.Order. An empty bundle name, a
// duplicate bundle name, a nil hook, a nil consumer and a nil tool each refuse
// the flow by name; when any check fails no flow is returned.
func NewFlow(bundles ...Bundle) (*Flow, error) {
	names := make(map[string]bool, len(bundles))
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
		}
		for j, hook := range bundle.CallHooks {
			if hook == nil {
				return nil, fmt.Errorf("%w: bundle %q call hook %d", ErrHookNil, bundle.Name, j)
			}
		}
		for j, hook := range bundle.DeliveryHooks {
			if hook == nil {
				return nil, fmt.Errorf("%w: bundle %q delivery hook %d", ErrHookNil, bundle.Name, j)
			}
		}
		for j, hook := range bundle.FactObservers {
			if hook == nil {
				return nil, fmt.Errorf("%w: bundle %q fact observer %d", ErrHookNil, bundle.Name, j)
			}
		}
		for j, hook := range bundle.ModelObservers {
			if hook == nil {
				return nil, fmt.Errorf("%w: bundle %q model observer %d", ErrHookNil, bundle.Name, j)
			}
		}
		for j, consumer := range bundle.Consumers {
			if consumer == nil {
				return nil, fmt.Errorf("%w: bundle %q consumer %d", ErrInvalidBundle, bundle.Name, j)
			}
		}
		for j, tool := range bundle.Tools {
			if tool == nil {
				return nil, fmt.Errorf("%w: bundle %q tool %d", ErrInvalidBundle, bundle.Name, j)
			}
		}
	}

	ordered := slices.Clone(bundles)
	slices.SortStableFunc(ordered, func(a, b Bundle) int {
		return cmp.Compare(a.Order, b.Order)
	})

	var (
		requestHooks       []RequestHook
		callHooks          []CallHook
		deliveryHooks      []DeliveryHook
		observers          []FactObserver
		modelObservers     []ModelObserver
		consumers          []StatefulConsumer
		tools              []trpctool.Tool
		backgroundSessions []event.SessionID
		seenBG             = make(map[event.SessionID]bool)
		diagnostics        []diagnosticEntry
		closers            []func(context.Context) error
	)
	for _, bundle := range ordered {
		requestHooks = append(requestHooks, bundle.RequestHooks...)
		callHooks = append(callHooks, bundle.CallHooks...)
		deliveryHooks = append(deliveryHooks, bundle.DeliveryHooks...)
		observers = append(observers, bundle.FactObservers...)
		modelObservers = append(modelObservers, bundle.ModelObservers...)
		consumers = append(consumers, bundle.Consumers...)
		tools = append(tools, bundle.Tools...)
		backgroundSessions = appendUniqueSessions(backgroundSessions, seenBG, bundle.BackgroundSessions)
		if bundle.Diagnostics != nil {
			diagnostics = append(diagnostics, diagnosticEntry{name: bundle.Name, fn: bundle.Diagnostics})
		}
		if bundle.Close != nil {
			closers = append(closers, bundle.Close)
		}
	}
	flow := &Flow{
		Request:            ComposePre(requestHooks...),
		Call:               ComposePre(callHooks...),
		Delivery:           ComposePre(deliveryHooks...),
		Observe:            ComposePost(observers...),
		ModelObserve:       ComposePost(modelObservers...),
		Consumers:          consumers,
		Tools:              tools,
		BackgroundSessions: backgroundSessions,
		diagnostics:        diagnostics,
		closers:            closers,
	}
	return flow, nil
}

func appendUniqueSessions(dst []event.SessionID, seen map[event.SessionID]bool, src []event.SessionID) []event.SessionID {
	for _, sid := range src {
		trimmed := event.SessionID(strings.TrimSpace(string(sid)))
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		dst = append(dst, trimmed)
	}
	return dst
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
