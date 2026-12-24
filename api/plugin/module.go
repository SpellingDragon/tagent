package plugin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"

	"github.com/SpellingDragon/tagent/api/event"
)

// ErrUnknownModule reports a mount naming a module the registry does not hold.
var ErrUnknownModule = errors.New("plugin: unknown module")

// ErrDuplicateModule reports a second registration under one module name.
var ErrDuplicateModule = errors.New("plugin: module registered twice")

// ErrDuplicateMount reports a mount list naming one module twice.
var ErrDuplicateMount = errors.New("plugin: module mounted twice")

// ErrInvalidModule reports a module registration outside the declared contract,
// such as a nil module or an empty module name.
var ErrInvalidModule = errors.New("plugin: invalid module")

// ErrInvalidMount reports a mount naming no module.
var ErrInvalidMount = errors.New("plugin: mount names no module")

// ErrMountDisabled reports a direct build of a mount carrying the disabled
// switch; BuildAll skips disabled mounts and never builds them.
var ErrMountDisabled = errors.New("plugin: mount is disabled")

// ErrInvalidBundle reports a bundle outside the declared bundle contract.
var ErrInvalidBundle = errors.New("plugin: invalid bundle")

// ErrDuplicateBundle reports two bundles carrying one name.
var ErrDuplicateBundle = errors.New("plugin: bundle declared twice")

// ErrScopeUnauthorized reports a fact read, fact commit or wake request whose
// target scope lies outside the agent's static authorization boundary.
var ErrScopeUnauthorized = errors.New("plugin: target scope outside static authorization")

// DiagnosticsFunc answers a read-only diagnostic reading for one mounted module.
type DiagnosticsFunc func(ctx context.Context) (any, error)

// FactFilter narrows a read-only fact scan within one authorized session address.
type FactFilter struct {
	Types       []string
	Since       time.Time
	Until       time.Time
	Offset      int
	Limit       int
	HeadersOnly bool
}

// ScopedFactReader grants read-only access to facts within the static
// authorization boundary (self + memory.read_namespaces) of one mounted agent.
type ScopedFactReader interface {
	ListSessions(ctx context.Context, agentID event.AgentID) ([]event.Address, error)
	Get(ctx context.Context, session event.Address, id event.EventID) (CommittedFact, bool, error)
	Scan(ctx context.Context, session event.Address, filter FactFilter) ([]CommittedFact, error)
}

// PendingFact carries one fact an authorized module requests to commit outside
// StatefulConsumer in-memory folding. A zero Target commits to the framework
// scope; a complete Target commits to that session scope.
type PendingFact struct {
	ID        event.EventID
	Target    event.Address
	Timestamp time.Time
	Type      string
	Summary   string
	Meta      map[string]string
	Body      []byte
}

// ScopedFactCommitter commits facts through the coordinator fence within one
// mounted agent's static authorization boundary.
type ScopedFactCommitter interface {
	CommitFact(ctx context.Context, fact PendingFact) (CommittedFact, error)
}

// WakeInput carries one governed wake request routed through the target agent's full Loop.
type WakeInput struct {
	Target        event.Address
	Prompt        string
	TriggerSource string
	Meta          map[string]string
}

// ScopedWaker waits for host readiness and wakes an authorized session
// (self + deliver_to) through the full governed agent Loop.
type ScopedWaker interface {
	WaitReady(ctx context.Context) error
	Wake(ctx context.Context, req WakeInput) error
}

// FlowSubscriber is implemented by a StatefulConsumer that observes the
// composed Flow built for each agent mounting its bundle.
type FlowSubscriber interface {
	SubscribeFlow(agentID event.AgentID, flow *Flow)
}

// ModuleEnv is the set of base dependencies and statically scoped capability
// handles the composition root hands every module at startup: the agent the
// module is mounted for, its working and prompt directories, its context window
// size, its read-only fact reader, its governed waker and its scoped fact
// committer.
type ModuleEnv struct {
	AgentID       event.AgentID
	WorkDir       string
	PromptDir     string
	ContextWindow int
	Facts         ScopedFactReader
	Waker         ScopedWaker
	Committer     ScopedFactCommitter
}

// Bundle is the capability set one module Build answers: the bundle name,
// declared phase order and background sessions, the hooks of the three pipeline
// stages, the post-commit and model observers, the stateful consumers, the
// tools, the optional diagnostics reader and the close hook that releases
// module resources.
type Bundle struct {
	Name               string
	Order              int
	BackgroundSessions []event.SessionID
	RequestHooks       []RequestHook
	CallHooks          []CallHook
	DeliveryHooks      []DeliveryHook
	FactObservers      []FactObserver
	ModelObservers     []ModelObserver
	Consumers          []StatefulConsumer
	Tools              []trpctool.Tool
	Diagnostics        DiagnosticsFunc
	Close              func(context.Context) error
}

// Module is one statically mounted plugin: the stable name the registry keys it
// under and the factory that validates its parameters and answers the bundle it
// contributes.
type Module interface {
	Name() string
	Build(ctx context.Context, env ModuleEnv, params map[string]any) (Bundle, error)
}

// ModuleFunc adapts a build function beside its module name into a Module.
type ModuleFunc struct {
	ModuleName string
	BuildFunc  func(ctx context.Context, env ModuleEnv, params map[string]any) (Bundle, error)
}

// Name answers the module name the adapter was declared under.
func (f ModuleFunc) Name() string { return f.ModuleName }

// Build runs the adapted build function over the environment and parameters.
func (f ModuleFunc) Build(ctx context.Context, env ModuleEnv, params map[string]any) (Bundle, error) {
	if f.BuildFunc == nil {
		return Bundle{}, fmt.Errorf("%w: module %q has no build function", ErrInvalidModule, f.ModuleName)
	}
	return f.BuildFunc(ctx, env, params)
}

// MountSpec is the pure value one plugin mount declaration resolves to: the
// module name, its disabled switch and its with parameters. The composition
// root maps config.PluginMount onto it field for field.
type MountSpec struct {
	Name     string
	Disabled bool
	With     map[string]any
}

// Registry maps module names onto their modules and builds the mounted bundles
// into one composed flow. A registry resolves each module once at startup.
type Registry struct {
	modules map[string]Module
	order   []string
}

// NewRegistry answers an empty module registry.
func NewRegistry() *Registry {
	return &Registry{modules: map[string]Module{}}
}

// Register adds one module under its name. A nil module, an empty module name
// and a name already registered are refused by name.
func (r *Registry) Register(module Module) error {
	if r == nil {
		return fmt.Errorf("%w: nil registry", ErrInvalidModule)
	}
	if module == nil {
		return fmt.Errorf("%w: nil module", ErrInvalidModule)
	}
	name := strings.TrimSpace(module.Name())
	if name == "" {
		return fmt.Errorf("%w: empty module name", ErrInvalidModule)
	}
	if _, taken := r.modules[name]; taken {
		return fmt.Errorf("%w: %q", ErrDuplicateModule, name)
	}
	if r.modules == nil {
		r.modules = map[string]Module{}
	}
	r.modules[name] = module
	r.order = append(r.order, name)
	return nil
}

// Build resolves one mount and builds its module bundle. A mount naming no
// registered module and a disabled mount each refuse the call by name.
func (r *Registry) Build(ctx context.Context, env ModuleEnv, mount MountSpec) (Bundle, error) {
	if r == nil {
		return Bundle{}, fmt.Errorf("%w: nil registry", ErrInvalidModule)
	}
	name := strings.TrimSpace(mount.Name)
	if name == "" {
		return Bundle{}, fmt.Errorf("%w: empty mount name", ErrInvalidMount)
	}
	module, found := r.modules[name]
	if !found {
		return Bundle{}, fmt.Errorf("%w: %q", ErrUnknownModule, name)
	}
	if mount.Disabled {
		return Bundle{}, fmt.Errorf("%w: %q", ErrMountDisabled, name)
	}
	if err := ctx.Err(); err != nil {
		return Bundle{}, err
	}
	bundle, err := module.Build(ctx, env, cloneParams(mount.With))
	if err != nil {
		return Bundle{}, fmt.Errorf("plugin: module %q: %w", name, err)
	}
	if bundle.Name == "" {
		return Bundle{}, fmt.Errorf("%w: module %q answered a bundle with no name", ErrInvalidBundle, name)
	}
	return bundle, nil
}

// BuildAll builds the enabled mounts in declaration order and composes their
// bundles into one flow. A mount naming no module, a duplicate mount, a failing
// module build and an invalid bundle each refuse the call by name; when any
// step fails, the bundles already built are closed before the error returns, so
// no partial flow is mounted.
func (r *Registry) BuildAll(ctx context.Context, env ModuleEnv, mounts []MountSpec) (*Flow, error) {
	if r == nil {
		return nil, fmt.Errorf("%w: nil registry", ErrInvalidModule)
	}
	seen := make(map[string]bool, len(mounts))
	bundles := make([]Bundle, 0, len(mounts))
	for _, mount := range mounts {
		name := strings.TrimSpace(mount.Name)
		if name == "" {
			return nil, errors.Join(fmt.Errorf("%w: empty mount name", ErrInvalidMount), closeBundles(ctx, bundles))
		}
		if seen[name] {
			return nil, errors.Join(fmt.Errorf("%w: %q", ErrDuplicateMount, name), closeBundles(ctx, bundles))
		}
		seen[name] = true
		if _, found := r.modules[name]; !found {
			return nil, errors.Join(fmt.Errorf("%w: %q", ErrUnknownModule, name), closeBundles(ctx, bundles))
		}
		if mount.Disabled {
			continue
		}
		bundle, err := r.Build(ctx, env, mount)
		if err != nil {
			return nil, errors.Join(err, closeBundles(ctx, bundles))
		}
		bundles = append(bundles, bundle)
	}
	flow, err := NewFlow(bundles...)
	if err != nil {
		return nil, errors.Join(err, closeBundles(ctx, bundles))
	}
	for _, consumer := range flow.Consumers {
		if sub, ok := consumer.(FlowSubscriber); ok {
			sub.SubscribeFlow(env.AgentID, flow)
		}
	}
	return flow, nil
}

// closeBundles runs the close hook of every bundle in reverse order and joins
// their errors.
func closeBundles(ctx context.Context, bundles []Bundle) error {
	var errs []error
	for i := len(bundles) - 1; i >= 0; i-- {
		if bundles[i].Close == nil {
			continue
		}
		if err := bundles[i].Close(ctx); err != nil {
			errs = append(errs, fmt.Errorf("plugin: close bundle %q: %w", bundles[i].Name, err))
		}
	}
	return errors.Join(errs...)
}

// cloneParams deep copies module parameters, so a module mutating its decoded
// values never reaches the caller's mount declaration.
func cloneParams(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for key, value := range in {
		out[key] = cloneParamValue(value)
	}
	return out
}

// cloneParamValue deep copies one parameter value.
func cloneParamValue(in any) any {
	switch v := in.(type) {
	case map[string]any:
		return cloneParams(v)
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = cloneParamValue(v[i])
		}
		return out
	default:
		return in
	}
}
