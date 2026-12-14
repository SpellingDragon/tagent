// 契约: docs/wiki/platform/platform-subsystems.md#framework-checkpoint
package checkpoint

import (
	"context"
	"errors"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/state"
)

func repoRootForLayerAnchor(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("locate go.mod from %s", dir)
		}
		dir = parent
	}
}

func scanReverseImports(t *testing.T, root, subdir, forbiddenPrefix string) []string {
	t.Helper()
	var violations []string
	fset := token.NewFileSet()
	base := filepath.Join(root, subdir)
	err := filepath.WalkDir(base, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			rel = path
		}
		for _, imp := range file.Imports {
			impPath, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			if impPath == forbiddenPrefix || strings.HasPrefix(impPath, forbiddenPrefix+"/") {
				violations = append(violations, rel+" -> "+impPath)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", base, err)
	}
	return violations
}

func TestLayerUnidirectionalityZeroReverseImports(t *testing.T) {
	if err := SeatGovernanceSlice(context.Background(), nil, nil, nil, nil); err != nil {
		t.Fatalf("SeatGovernanceSlice(nil) = %v, want nil", err)
	}
	root := repoRootForLayerAnchor(t)
	memViolations := scanReverseImports(t, root, "memory", "github.com/SpellingDragon/tagent/runtime")
	rtViolations := scanReverseImports(t, root, "runtime", "github.com/SpellingDragon/tagent/features")
	if len(memViolations) > 0 || len(rtViolations) > 0 {
		t.Fatalf("reverse layer imports found: memory->runtime=%v runtime->features=%v", memViolations, rtViolations)
	}
}

type anchorGovernanceSeat struct {
	restored bool
	bound    bool
	bindErr  error
}

func (s *anchorGovernanceSeat) StateName() string { return "governance" }

func (s *anchorGovernanceSeat) SnapshotState(context.Context) ([]byte, error) {
	return []byte("null"), nil
}

func (s *anchorGovernanceSeat) RestoreState(context.Context, []byte) error {
	s.restored = true
	return nil
}

func (s *anchorGovernanceSeat) Bind(context.Context, durable.FactLog) error {
	s.bound = true
	return s.bindErr
}

func TestSeatGovernanceSliceRefusesBindFailureCleanly(t *testing.T) {
	fnType := reflect.TypeOf(SeatGovernanceSlice)
	if fnType.NumIn() != 5 {
		t.Fatalf("SeatGovernanceSlice arity = %d, want 5", fnType.NumIn())
	}
	if fnType.In(4).Kind() != reflect.Interface {
		t.Fatalf("SeatGovernanceSlice param 4 kind = %s (%s), want interface", fnType.In(4).Kind(), fnType.In(4))
	}
	fn, ok := any(SeatGovernanceSlice).(func(
		context.Context,
		*ledger.Tier,
		*state.StateRegistry,
		func(state.Stateful) (func() error, error),
		interface {
			state.Stateful
			Bind(context.Context, durable.FactLog) error
		},
	) error)
	if !ok {
		t.Fatalf("SeatGovernanceSlice signature = %s, want narrow governanceSeat interface parameter", fnType)
	}
	sentinelErr := errors.New("anchor governance bind failed")
	seat := &anchorGovernanceSeat{bindErr: sentinelErr}
	registry := &state.StateRegistry{}
	register := func(state.Stateful) (func() error, error) { return nil, nil }
	err := fn(context.Background(), nil, registry, register, seat)
	if !errors.Is(err, sentinelErr) {
		t.Fatalf("SeatGovernanceSlice error = %v, want %v", err, sentinelErr)
	}
	if !seat.restored || !seat.bound {
		t.Fatalf("seat lifecycle flags restored=%t bound=%t, want both true", seat.restored, seat.bound)
	}
}
