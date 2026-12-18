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

// FactQuery filters committed fact references readable through ModuleEnv.
type FactQuery struct {
	PartitionIDs []int
	StartTime    time.Time
	Descending   bool
	Limit        int
}

// FactReference locates one committed fact returned by a module fact query.
type FactReference struct {
	ID          event.EventID
	PartitionID int
	Type        string
	Timestamp   time.Time
}

// InjectReceipt reports the admission outcome of an injected input event.
type InjectReceipt struct {
	Key     event.EventID
	Outcome string
	At      time.Time
	Reason  string
}

// DiagnosticsFunc answers a read-only diagnostic reading for one mounted module.
type DiagnosticsFunc func(ctx context.Context) (any, error)

// ModuleEnv is the small set of base dependencies the composition root hands
// every module at startup: the agent the module is mounted for, the working and
// prompt directories of that agent, the optional runtime ports and the
// free-form startup entries beside them.
type ModuleEnv struct {
	AgentID     event.AgentID
	WorkDir     string
	PromptDir   string
	Lifecycle   context.Context
	Ready       <-chan struct{}
	QueryFacts  func(ctx context.Context, query FactQuery) ([]FactReference, error)
	ReadFact    func(ctx context.Context, id event.EventID) (event.Event, error)
	CommitFact  func(ctx context.Context, scope event.Address, evt event.Event) (event.EventID, error)
	InjectInput func(ctx context.Context, target event.Address, evt event.Event) (InjectReceipt, error)
	Meta        map[string]any
}

// Bundle is the capability set one module Build answers: the hooks of the three
// pipeline stages, the post-commit observers, the stateful consumers, the tools,
// the optional diagnostics reader and the close hook that releases module
// resources.
type Bundle struct {
	Name          string
	RequestHooks  []RequestHook
	CallHooks     []CallHook
	DeliveryHooks []DeliveryHook
	FactObservers []FactObserver
	Consumers     []StatefulConsumer
	Tools         []trpctool.Tool
	Diagnostics   DiagnosticsFunc
	Close         func(context.Context) error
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
