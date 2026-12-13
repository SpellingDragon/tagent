// 契约: docs/EXTENSIONS.md#pipeline-phases
package plugin_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/SpellingDragon/tagent/api/plugin"
)

// anchorMaterialFace implements Instance and EnvironmentInject for contract checks.
type anchorMaterialFace struct {
	name     string
	material plugin.Material
}

func (f anchorMaterialFace) Name() string              { return f.name }
func (f anchorMaterialFace) Material() plugin.Material { return f.material }
func (f anchorMaterialFace) InjectEnvironment(_ context.Context, _ plugin.EnvironmentRequest) ([]string, error) {
	return []string{"## Injected\n- ready: true"}, nil
}

// TestInstanceContractConvergesOnSingleMaterialFace checks that plugin.Instance declares Name and Material only.
func TestInstanceContractConvergesOnSingleMaterialFace(t *testing.T) {
	iface := reflect.TypeOf((*plugin.Instance)(nil)).Elem()
	if _, hasPort := iface.MethodByName("Port"); hasPort {
		t.Fatalf("plugin.Instance still exposes legacy Port() method; want Name() and Material() only")
	}
	if _, hasMaterial := iface.MethodByName("Material"); !hasMaterial {
		t.Fatalf("plugin.Instance misses Material() method")
	}
	if iface.NumMethod() != 2 {
		t.Fatalf("plugin.Instance method count = %d, want 2 (Name, Material)", iface.NumMethod())
	}

	flow, err := plugin.NewFlow([]plugin.Instance{
		anchorMaterialFace{
			name: "env-face",
			material: plugin.Material{
				Reads:   plugin.PortRequestEnvironment,
				Timing:  plugin.TimingRead,
				Failure: plugin.FailClosed,
			},
		},
	})
	if err != nil {
		t.Fatalf("NewFlow over valid Material failed: %v", err)
	}
	blocks, err := flow.InjectEnvironment(context.Background(), plugin.EnvironmentRequest{Agent: "agent-a"})
	if err != nil || len(blocks) != 1 {
		t.Fatalf("InjectEnvironment = (%v, %v), want 1 block and nil error", blocks, err)
	}
}

// TestNewFlowRefusesUndeclaredMaterialStrategies checks that NewFlow refuses invalid Timing or Failure combinations on a Material face.
func TestNewFlowRefusesUndeclaredMaterialStrategies(t *testing.T) {
	_, err := plugin.NewFlow([]plugin.Instance{
		anchorMaterialFace{
			name: "bad-timing",
			material: plugin.Material{
				Reads:   plugin.PortRequestEnvironment,
				Timing:  plugin.TimingPostCommit,
				Failure: plugin.FailClosed,
			},
		},
	})
	if err == nil {
		t.Fatal("NewFlow accepted PortRequestEnvironment with TimingPostCommit, want refusal")
	}
}
