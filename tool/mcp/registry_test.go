package mcp

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// TestServerRegistryKeepsOneReleasePerRegistration pins the live table: a name owns one tool set and that tool set is closed exactly once.
// - a blank name and a server without a tool set are refused before the table changes
// - a duplicate name is refused by name and the first registration stays in place
// - names and the tool set list read in ascending name order
// - removing a name runs the tool set close exactly once and a second removal is refused by name
// - a borrow keeps the connection alive after removal until its release, and the release closes it exactly once
// - a repeated release runs nothing a second time
// - close is idempotent and releases every server exactly once
// - close joins every release error onto its ledger and a later close reads them back
// - a registration after close is refused by name
// - a release performed after close keeps its error readable through the next close
// - concurrent borrows and releases close the connection exactly once
// - a registry without a borrow face is read through get and pins nothing of its own
func TestServerRegistryKeepsOneReleasePerRegistration(t *testing.T) {
	ctx := context.Background()

	t.Run("add refuses every incomplete registration", func(t *testing.T) {
		registry := NewServerRegistry()
		if err := registry.Add(ctx, "", &fakeToolSet{name: "s"}); !errors.Is(err, ErrNameMissing) {
			t.Fatalf("registration under no name = %v, want ErrNameMissing", err)
		}
		if err := registry.Add(ctx, "   ", &fakeToolSet{name: "s"}); !errors.Is(err, ErrNameMissing) {
			t.Fatalf("registration under a blank name = %v, want ErrNameMissing", err)
		}
		if err := registry.Add(ctx, "s", nil); err == nil || !strings.Contains(err.Error(), "carries no tool set") {
			t.Fatalf("registration without a tool set = %v, want a named refusal", err)
		}
		if names := registry.Names(ctx); len(names) != 0 {
			t.Fatalf("refused registrations left %v in the table", names)
		}
	})

	t.Run("duplicate name keeps the first registration", func(t *testing.T) {
		registry := NewServerRegistry()
		first := &fakeToolSet{name: "server"}
		second := &fakeToolSet{name: "server"}
		if err := registry.Add(ctx, "server", first); err != nil {
			t.Fatalf("registration = %v", err)
		}
		if err := registry.Add(ctx, "server", second); !errors.Is(err, ErrServerExists) {
			t.Fatalf("duplicate registration = %v, want ErrServerExists", err)
		}
		held, ok := registry.Get(ctx, "server")
		if !ok || held != first {
			t.Fatalf("duplicate registration replaced the first tool set: %v", held)
		}
	})

	t.Run("names and tools read in ascending order", func(t *testing.T) {
		registry := NewServerRegistry()
		beta, alpha := &fakeToolSet{name: "beta"}, &fakeToolSet{name: "alpha"}
		for _, entry := range []struct {
			name string
			set  *fakeToolSet
		}{{"beta", beta}, {"alpha", alpha}} {
			if err := registry.Add(ctx, entry.name, entry.set); err != nil {
				t.Fatalf("registration of %q = %v", entry.name, err)
			}
		}
		names := registry.Names(ctx)
		if len(names) != 2 || names[0] != "alpha" || names[1] != "beta" {
			t.Fatalf("names = %v, want [alpha beta]", names)
		}
		toolsets := registry.List(ctx)
		if len(toolsets) != 2 || toolsets[0] != alpha || toolsets[1] != beta {
			t.Fatalf("tool sets = %v, want them in the name order [alpha beta]", toolsets)
		}
		if _, ok := registry.Get(ctx, "missing"); ok {
			t.Fatalf("get of an unregistered name reported a tool set")
		}
	})

	t.Run("remove closes exactly once", func(t *testing.T) {
		registry := NewServerRegistry()
		toolset := &fakeToolSet{name: "removed"}
		if err := registry.Add(ctx, "removed", toolset); err != nil {
			t.Fatalf("registration = %v", err)
		}
		if err := registry.Remove(ctx, "removed"); err != nil {
			t.Fatalf("removal = %v", err)
		}
		if got := toolset.closeCount(); got != 1 {
			t.Fatalf("close count after removal = %d, want 1", got)
		}
		if err := registry.Remove(ctx, "removed"); !errors.Is(err, ErrServerUnknown) {
			t.Fatalf("second removal = %v, want ErrServerUnknown", err)
		}
		if got := toolset.closeCount(); got != 1 {
			t.Fatalf("second removal closed the tool set again: %d", got)
		}
	})

	t.Run("borrow outlives removal until release", func(t *testing.T) {
		registry := NewServerRegistry()
		toolset := &fakeToolSet{name: "borrowed"}
		if err := registry.Add(ctx, "borrowed", toolset); err != nil {
			t.Fatalf("registration = %v", err)
		}
		held, release, ok := registry.Borrow(ctx, "borrowed")
		if !ok || held != toolset || release == nil {
			t.Fatalf("borrow = (held %v, ok %v), want the registered tool set", held, ok)
		}
		if err := registry.Remove(ctx, "borrowed"); err != nil {
			t.Fatalf("removal beside a borrow = %v", err)
		}
		if _, ok := registry.Get(ctx, "borrowed"); ok {
			t.Fatalf("a server pending release is still readable through get")
		}
		if got := toolset.closeCount(); got != 0 {
			t.Fatalf("removal closed a borrowed connection: %d", got)
		}
		if names := registry.Names(ctx); len(names) != 0 {
			t.Fatalf("names after removal = %v, want none", names)
		}
		release()
		if got := toolset.closeCount(); got != 1 {
			t.Fatalf("release closed the tool set %d times, want 1", got)
		}
		release()
		if got := toolset.closeCount(); got != 1 {
			t.Fatalf("repeated release closed the tool set %d times, want 1", got)
		}
		if _, _, ok := registry.Borrow(ctx, "borrowed"); ok {
			t.Fatalf("borrow of a removed name reported a tool set")
		}
	})

	t.Run("close is idempotent and joins the ledger", func(t *testing.T) {
		registry := NewServerRegistry()
		firstErr := errors.New("first connection refused to close")
		secondErr := errors.New("second connection refused to close")
		first := &fakeToolSet{name: "first", closeErr: firstErr}
		second := &fakeToolSet{name: "second", closeErr: secondErr}
		if err := registry.Add(ctx, "first", first); err != nil {
			t.Fatalf("registration = %v", err)
		}
		if err := registry.Add(ctx, "second", second); err != nil {
			t.Fatalf("registration = %v", err)
		}
		err := registry.Close()
		if !errors.Is(err, firstErr) || !errors.Is(err, secondErr) {
			t.Fatalf("close = %v, want both release errors on the ledger", err)
		}
		if first.closeCount() != 1 || second.closeCount() != 1 {
			t.Fatalf("close counts = %d and %d, want one each", first.closeCount(), second.closeCount())
		}
		again := registry.Close()
		if !errors.Is(again, firstErr) || !errors.Is(again, secondErr) {
			t.Fatalf("repeated close = %v, want the same ledger", again)
		}
		if first.closeCount() != 1 || second.closeCount() != 1 {
			t.Fatalf("repeated close released a tool set again: %d and %d", first.closeCount(), second.closeCount())
		}
		if err := registry.Add(ctx, "late", &fakeToolSet{name: "late"}); !errors.Is(err, ErrRegistryClosed) {
			t.Fatalf("registration after close = %v, want ErrRegistryClosed", err)
		}
	})

	t.Run("release after close stays readable", func(t *testing.T) {
		registry := NewServerRegistry()
		lateErr := errors.New("the connection closed late")
		toolset := &fakeToolSet{name: "late", closeErr: lateErr}
		if err := registry.Add(ctx, "late", toolset); err != nil {
			t.Fatalf("registration = %v", err)
		}
		_, release, ok := registry.Borrow(ctx, "late")
		if !ok {
			t.Fatalf("borrow reported no tool set")
		}
		if err := registry.Close(); err != nil {
			t.Fatalf("close beside an in-flight borrow = %v, want no error yet", err)
		}
		if got := toolset.closeCount(); got != 0 {
			t.Fatalf("close shut down a borrowed connection: %d", got)
		}
		release()
		if got := toolset.closeCount(); got != 1 {
			t.Fatalf("release after close = %d closes, want 1", got)
		}
		if err := registry.Close(); !errors.Is(err, lateErr) {
			t.Fatalf("later close = %v, want the late release error", err)
		}
	})

	t.Run("concurrent borrows close once", func(t *testing.T) {
		registry := NewServerRegistry()
		toolset := &fakeToolSet{name: "shared"}
		if err := registry.Add(ctx, "shared", toolset); err != nil {
			t.Fatalf("registration = %v", err)
		}
		const callers = 16
		var wg sync.WaitGroup
		for i := 0; i < callers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, release, ok := registry.Borrow(ctx, "shared")
				if !ok {
					t.Errorf("concurrent borrow reported no tool set")
					return
				}
				release()
			}()
		}
		wg.Wait()
		if err := registry.Remove(ctx, "shared"); err != nil {
			t.Fatalf("removal after concurrent borrows = %v", err)
		}
		if got := toolset.closeCount(); got != 1 {
			t.Fatalf("close count after concurrent borrows = %d, want 1", got)
		}
	})

	t.Run("read-only registry is read through get", func(t *testing.T) {
		toolset := &fakeToolSet{name: "read-only"}
		registry := &getOnlyRegistry{entries: map[string]trpctool.ToolSet{"read-only": toolset}}
		held, release, ok := borrowServer(ctx, registry, "read-only")
		if !ok || held != toolset {
			t.Fatalf("borrow over a read-only registry = (held %v, ok %v)", held, ok)
		}
		release()
		release()
		if got := toolset.closeCount(); got != 0 {
			t.Fatalf("the read-only path closed the tool set: %d", got)
		}
		if _, _, ok := borrowServer(ctx, registry, "missing"); ok {
			t.Fatalf("borrow over an unregistered name reported a tool set")
		}
		if _, _, ok := borrowServer(ctx, nil, "read-only"); ok {
			t.Fatalf("borrow over no registry reported a tool set")
		}
	})
}

type fakeToolSet struct {
	name     string
	tools    []trpctool.Tool
	closes   atomic.Int32
	closeErr error
	initErr  error
}

func (f *fakeToolSet) Tools(context.Context) []trpctool.Tool { return f.tools }

func (f *fakeToolSet) Close() error {
	f.closes.Add(1)
	return f.closeErr
}

func (f *fakeToolSet) Name() string { return f.name }

func (f *fakeToolSet) Init(context.Context) error { return f.initErr }

func (f *fakeToolSet) closeCount() int { return int(f.closes.Load()) }

type fakeTool struct {
	decl   *trpctool.Declaration
	callFn func(ctx context.Context, args []byte) (any, error)
}

func (f *fakeTool) Declaration() *trpctool.Declaration { return f.decl }

func (f *fakeTool) Call(ctx context.Context, args []byte) (any, error) {
	if f.callFn == nil {
		return "called", nil
	}
	return f.callFn(ctx, args)
}

type declarationOnlyTool struct {
	decl *trpctool.Declaration
}

func (f *declarationOnlyTool) Declaration() *trpctool.Declaration { return f.decl }

type getOnlyRegistry struct {
	entries map[string]trpctool.ToolSet
}

func (r *getOnlyRegistry) Get(_ context.Context, name string) (trpctool.ToolSet, bool) {
	toolset, ok := r.entries[name]
	return toolset, ok
}

func (r *getOnlyRegistry) List(context.Context) []trpctool.ToolSet {
	sets := make([]trpctool.ToolSet, 0, len(r.entries))
	for _, toolset := range r.entries {
		sets = append(sets, toolset)
	}
	return sets
}

func (r *getOnlyRegistry) Names(context.Context) []string {
	names := make([]string, 0, len(r.entries))
	for name := range r.entries {
		names = append(names, name)
	}
	return names
}

func (r *getOnlyRegistry) Add(context.Context, string, trpctool.ToolSet) error { return nil }

func (r *getOnlyRegistry) Remove(context.Context, string) error { return nil }

// TestServerRegistryZeroValueLazyInit verifies safe zero-value registry operations.
func TestServerRegistryZeroValueLazyInit(t *testing.T) {
	ctx := context.Background()

	t.Run("zero value serves reads and lazily initializes on add", func(t *testing.T) {
		var registry ServerRegistry
		if _, ok := registry.Get(ctx, "missing"); ok {
			t.Fatalf("get on zero-value registry reported a tool set")
		}
		if got := registry.List(ctx); len(got) != 0 {
			t.Fatalf("list on zero-value registry = %v, want empty", got)
		}
		if got := registry.Names(ctx); len(got) != 0 {
			t.Fatalf("names on zero-value registry = %v, want empty", got)
		}
		if _, _, ok := registry.Borrow(ctx, "missing"); ok {
			t.Fatalf("borrow on zero-value registry reported a tool set")
		}
		if err := registry.Remove(ctx, "missing"); !errors.Is(err, ErrServerUnknown) {
			t.Fatalf("remove on zero-value registry = %v, want ErrServerUnknown", err)
		}

		closeErr := errors.New("zero-value lazy close error")
		toolset := &fakeToolSet{name: "lazy", closeErr: closeErr}
		if err := registry.Add(ctx, "lazy", toolset); err != nil {
			t.Fatalf("add on zero-value registry = %v", err)
		}
		if held, ok := registry.Get(ctx, "lazy"); !ok || held != toolset {
			t.Fatalf("get after lazy add = (%v, %v), want registered tool set", held, ok)
		}
		if names := registry.Names(ctx); len(names) != 1 || names[0] != "lazy" {
			t.Fatalf("names after lazy add = %v, want [lazy]", names)
		}
		if sets := registry.List(ctx); len(sets) != 1 || sets[0] != toolset {
			t.Fatalf("list after lazy add = %v, want [lazy]", sets)
		}
		held, release, ok := registry.Borrow(ctx, "lazy")
		if !ok || held != toolset {
			t.Fatalf("borrow after lazy add = (%v, %v), want registered tool set", held, ok)
		}
		release()
		if err := registry.Close(); !errors.Is(err, closeErr) {
			t.Fatalf("close on zero-value registry = %v, want %v", err, closeErr)
		}
		if got := toolset.closeCount(); got != 1 {
			t.Fatalf("close count = %d, want 1", got)
		}
	})

	t.Run("zero value close prevents subsequent add", func(t *testing.T) {
		var registry ServerRegistry
		if err := registry.Close(); err != nil {
			t.Fatalf("close on empty zero-value registry = %v, want nil", err)
		}
		if err := registry.Add(ctx, "late", &fakeToolSet{name: "late"}); !errors.Is(err, ErrRegistryClosed) {
			t.Fatalf("add after zero-value close = %v, want ErrRegistryClosed", err)
		}
	})
}

// TestServerRegistryConcurrentLifecycleRaceAndCloseLedger verifies race-free lifecycle ops.
//   - Exercises concurrent Add, Borrow, Get, List, Names, Remove, and Close calls.
//   - Verifies close-error ledger integrity when ToolSet.Close fails under -race.
func TestServerRegistryConcurrentLifecycleRaceAndCloseLedger(t *testing.T) {
	ctx := context.Background()

	t.Run("close and concurrent deferred release do not race or duplicate errors", func(t *testing.T) {
		for round := 0; round < 200; round++ {
			registry := NewServerRegistry()
			errDeferred := errors.New("deferred close error")
			errPending := errors.New("pending close error")
			deferred := &fakeToolSet{name: "deferred", closeErr: errDeferred}
			pending := &fakeToolSet{name: "pending", closeErr: errPending}
			clean := &fakeToolSet{name: "clean"}

			if err := registry.Add(ctx, "deferred", deferred); err != nil {
				t.Fatalf("round %d add deferred = %v", round, err)
			}
			if err := registry.Add(ctx, "pending", pending); err != nil {
				t.Fatalf("round %d add pending = %v", round, err)
			}
			if err := registry.Add(ctx, "clean", clean); err != nil {
				t.Fatalf("round %d add clean = %v", round, err)
			}

			_, releaseDeferred, ok := registry.Borrow(ctx, "deferred")
			if !ok {
				t.Fatalf("round %d borrow deferred failed", round)
			}
			if err := registry.Remove(ctx, "deferred"); err != nil {
				t.Fatalf("round %d remove deferred = %v", round, err)
			}
			if got := deferred.closeCount(); got != 0 {
				t.Fatalf("round %d deferred closed while borrowed: %d", round, got)
			}

			start := make(chan struct{})
			var wg sync.WaitGroup
			for i := 0; i < 4; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					releaseDeferred()
				}()
			}
			for i := 0; i < 4; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					if err := registry.Close(); err != nil {
						assertUniqueErrors(t, err, map[error]bool{
							errDeferred: true,
							errPending:  true,
						})
					}
				}()
			}
			close(start)
			wg.Wait()

			if deferred.closeCount() != 1 || pending.closeCount() != 1 || clean.closeCount() != 1 {
				t.Fatalf("round %d close counts = (%d, %d, %d), want (1, 1, 1)",
					round, deferred.closeCount(), pending.closeCount(), clean.closeCount())
			}
			finalErr := registry.Close()
			assertExactUniqueErrors(t, finalErr, []error{errDeferred, errPending})
		}
	})

	t.Run("remove ledger and multiple pending close errors stay ordered and unique", func(t *testing.T) {
		registry := NewServerRegistry()
		errRemoved := errors.New("removed close error")
		errAlpha := errors.New("alpha close error")
		errGamma := errors.New("gamma close error")

		removed := &fakeToolSet{name: "r0", closeErr: errRemoved}
		alpha := &fakeToolSet{name: "alpha", closeErr: errAlpha}
		beta := &fakeToolSet{name: "beta"}
		gamma := &fakeToolSet{name: "gamma", closeErr: errGamma}

		if err := registry.Add(ctx, "r0", removed); err != nil {
			t.Fatalf("add r0 = %v", err)
		}
		if err := registry.Remove(ctx, "r0"); !errors.Is(err, errRemoved) {
			t.Fatalf("remove r0 = %v, want %v", err, errRemoved)
		}
		for _, item := range []struct {
			name string
			set  *fakeToolSet
		}{{"gamma", gamma}, {"beta", beta}, {"alpha", alpha}} {
			if err := registry.Add(ctx, item.name, item.set); err != nil {
				t.Fatalf("add %s = %v", item.name, err)
			}
		}

		gotErr := registry.Close()
		assertExactUniqueErrors(t, gotErr, []error{errRemoved, errAlpha, errGamma})
		leaves := leafErrors(gotErr)
		if len(leaves) != 3 || leaves[0] != errRemoved || leaves[1] != errAlpha || leaves[2] != errGamma {
			t.Fatalf("close ledger leaves = %v, want [errRemoved errAlpha errGamma]", leaves)
		}
		again := registry.Close()
		assertExactUniqueErrors(t, again, []error{errRemoved, errAlpha, errGamma})
	})

	t.Run("re-add under same name isolates deferred borrow error", func(t *testing.T) {
		registry := NewServerRegistry()
		errV1 := errors.New("v1 close error")
		errV2 := errors.New("v2 close error")
		v1 := &fakeToolSet{name: "svc-v1", closeErr: errV1}
		v2 := &fakeToolSet{name: "svc-v2", closeErr: errV2}

		if err := registry.Add(ctx, "svc", v1); err != nil {
			t.Fatalf("add v1 = %v", err)
		}
		heldV1, releaseV1, ok := registry.Borrow(ctx, "svc")
		if !ok || heldV1 != v1 {
			t.Fatalf("borrow v1 = (%v, %v), want v1", heldV1, ok)
		}
		if err := registry.Remove(ctx, "svc"); err != nil {
			t.Fatalf("remove v1 = %v", err)
		}
		if err := registry.Add(ctx, "svc", v2); err != nil {
			t.Fatalf("add v2 = %v", err)
		}
		if got := v1.closeCount(); got != 0 {
			t.Fatalf("v1 closed before borrow released: %d", got)
		}
		if held, ok := registry.Get(ctx, "svc"); !ok || held != v2 {
			t.Fatalf("get svc = (%v, %v), want v2", held, ok)
		}
		firstClose := registry.Close()
		assertExactUniqueErrors(t, firstClose, []error{errV2})
		if v1.closeCount() != 0 || v2.closeCount() != 1 {
			t.Fatalf("close counts before v1 release = (%d, %d), want (0, 1)", v1.closeCount(), v2.closeCount())
		}
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				releaseV1()
			}()
		}
		wg.Wait()
		if v1.closeCount() != 1 || v2.closeCount() != 1 {
			t.Fatalf("close counts after v1 release = (%d, %d), want (1, 1)", v1.closeCount(), v2.closeCount())
		}
		assertExactUniqueErrors(t, registry.Close(), []error{errV1, errV2})
	})

	t.Run("heavy mixed concurrent operations preserve invariants", func(t *testing.T) {
		registry := NewServerRegistry()
		const (
			slots      = 6
			workers    = 12
			iterations = 120
		)
		names := make([]string, slots)
		for i := 0; i < slots; i++ {
			names[i] = fmt.Sprintf("srv-%02d", i)
		}

		var (
			stateMu      sync.Mutex
			registered   []*fakeToolSet
			rejected     []*fakeToolSet
			possibleErrs = map[error]bool{}
			requiredErrs = map[error]bool{}
			idSeq        atomic.Int64
		)

		start := make(chan struct{})
		closeTrigger := make(chan struct{})
		var closeOnce sync.Once
		var wg sync.WaitGroup

		for w := 0; w < workers; w++ {
			w := w
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for iter := 0; iter < iterations; iter++ {
					if w == 0 && iter == iterations/2 {
						closeOnce.Do(func() { close(closeTrigger) })
					}
					name := names[(w+iter)%slots]
					switch (w + iter) % 5 {
					case 0:
						id := idSeq.Add(1)
						var closeErr error
						if id%2 == 0 {
							closeErr = fmt.Errorf("close failure %d", id)
						}
						ts := &fakeToolSet{name: fmt.Sprintf("%s#%d", name, id), closeErr: closeErr}
						if closeErr != nil {
							stateMu.Lock()
							possibleErrs[closeErr] = true
							stateMu.Unlock()
						}
						err := registry.Add(ctx, name, ts)
						stateMu.Lock()
						if err == nil {
							registered = append(registered, ts)
							if closeErr != nil {
								requiredErrs[closeErr] = true
							}
						} else {
							rejected = append(rejected, ts)
							if !errors.Is(err, ErrServerExists) && !errors.Is(err, ErrRegistryClosed) {
								t.Errorf("unexpected add error: %v", err)
							}
						}
						stateMu.Unlock()
					case 1:
						held, release, ok := registry.Borrow(ctx, name)
						if ok {
							ts := held.(*fakeToolSet)
							if got := ts.closeCount(); got != 0 {
								t.Errorf("toolset %s closed immediately after borrow: %d", ts.name, got)
							}
							runtime.Gosched()
							if got := ts.closeCount(); got != 0 {
								t.Errorf("toolset %s closed while borrow still active: %d", ts.name, got)
							}
							// Call the same release concurrently multiple times.
							var relWG sync.WaitGroup
							for r := 0; r < 3; r++ {
								relWG.Add(1)
								go func() {
									defer relWG.Done()
									release()
								}()
							}
							relWG.Wait()
						}
					case 2:
						_, _ = registry.Get(ctx, name)
						gotNames := registry.Names(ctx)
						if !sort.StringsAreSorted(gotNames) {
							t.Errorf("names not sorted ascending: %v", gotNames)
						}
						_ = registry.List(ctx)
					case 3:
						if err := registry.Remove(ctx, name); err != nil && !errors.Is(err, ErrServerUnknown) {
							stateMu.Lock()
							allowed := possibleErrs[err]
							stateMu.Unlock()
							if !allowed {
								t.Errorf("unexpected remove error: %v", err)
							}
						}
					case 4:
						held, release, ok := registry.Borrow(ctx, name)
						if ok {
							ts := held.(*fakeToolSet)
							if got := ts.closeCount(); got != 0 {
								t.Errorf("toolset %s closed before release: %d", ts.name, got)
							}
							release()
						}
					}
				}
			}()
		}

		for c := 0; c < 6; c++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-closeTrigger
				for k := 0; k < 5; k++ {
					err := registry.Close()
					if err != nil {
						stateMu.Lock()
						assertUniqueErrors(t, err, possibleErrs)
						stateMu.Unlock()
					}
					runtime.Gosched()
				}
			}()
		}

		close(start)
		wg.Wait()

		finalErr := registry.Close()
		wantList := make([]error, 0, len(requiredErrs))
		for err := range requiredErrs {
			wantList = append(wantList, err)
		}
		assertExactUniqueErrors(t, finalErr, wantList)

		for _, ts := range registered {
			if got := ts.closeCount(); got != 1 {
				t.Fatalf("registered toolset %s closed %d times, want 1", ts.name, got)
			}
		}
		for _, ts := range rejected {
			if got := ts.closeCount(); got != 0 {
				t.Fatalf("rejected toolset %s closed %d times, want 0", ts.name, got)
			}
		}
		if names := registry.Names(ctx); len(names) != 0 {
			t.Fatalf("names after final close = %v, want empty", names)
		}
		if sets := registry.List(ctx); len(sets) != 0 {
			t.Fatalf("list after final close = %v, want empty", sets)
		}
	})
}

func leafErrors(err error) []error {
	if err == nil {
		return nil
	}
	if multi, ok := err.(interface{ Unwrap() []error }); ok {
		var out []error
		for _, inner := range multi.Unwrap() {
			out = append(out, leafErrors(inner)...)
		}
		return out
	}
	return []error{err}
}

func assertUniqueErrors(t *testing.T, err error, allowed map[error]bool) {
	t.Helper()
	seen := map[error]int{}
	for _, leaf := range leafErrors(err) {
		if !allowed[leaf] {
			t.Errorf("unexpected error in close ledger: %v", leaf)
		}
		seen[leaf]++
		if seen[leaf] > 1 {
			t.Errorf("duplicate error instance in close ledger: %v (count=%d)", leaf, seen[leaf])
		}
	}
}

func assertExactUniqueErrors(t *testing.T, err error, want []error) {
	t.Helper()
	leaves := leafErrors(err)
	seen := map[error]int{}
	wantSet := make(map[error]bool, len(want))
	for _, w := range want {
		wantSet[w] = true
	}
	for _, leaf := range leaves {
		if !wantSet[leaf] {
			t.Fatalf("unexpected error in close ledger: %v (all=%v)", leaf, leaves)
		}
		seen[leaf]++
		if seen[leaf] > 1 {
			t.Fatalf("duplicate error instance in close ledger: %v (count=%d, all=%v)", leaf, seen[leaf], leaves)
		}
	}
	for _, w := range want {
		if seen[w] != 1 {
			t.Fatalf("missing expected error %v in close ledger (all=%v)", w, leaves)
		}
	}
}

var (
	_ Registry         = (*ServerRegistry)(nil)
	_ Registry         = (*getOnlyRegistry)(nil)
	_ trpctool.ToolSet = (*fakeToolSet)(nil)
)
