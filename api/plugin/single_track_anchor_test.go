// 契约: docs/wiki/agent/governance-enforcement.md#disposition-and-risk
package plugin

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"testing"

	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"

	"github.com/SpellingDragon/tagent/api/event"
)

type anchorGovernor struct {
	calls int
}

func (g *anchorGovernor) Name() string { return "anchor-governor" }

func (g *anchorGovernor) Material() Material {
	return Material{Reads: PortCallRuling, Timing: TimingPreSideEffect, Failure: FailClosed}
}

func (g *anchorGovernor) Judge(pass CallPass) (Decision, error) {
	g.calls++
	return Decision{
		Disposition: DispositionAllow,
		Risk:        pass.Risk,
		Rule:        "anchor-deny",
		Reason:      "refused by anchor governor",
		Denial: &Denial{
			CallID: pass.Final.ID,
			Tool:   pass.Final.Function.Name,
			Risk:   pass.Risk,
			Rule:   "anchor-deny",
		},
	}, nil
}

type anchorDeliveryRuler struct {
	calls int
}

func (r *anchorDeliveryRuler) Name() string { return "anchor-delivery-ruler" }

func (r *anchorDeliveryRuler) Material() Material {
	return Material{Reads: Port("delivery->ruling"), Timing: TimingPreSideEffect, Failure: FailClosed}
}

func (r *anchorDeliveryRuler) Rule(_ context.Context, _ Delivery) (Disposition, error) {
	r.calls++
	return DispositionHold, nil
}

type anchorDeliveryRulerWithMaterial struct {
	name     string
	material Material
}

func (r anchorDeliveryRulerWithMaterial) Name() string { return r.name }

func (r anchorDeliveryRulerWithMaterial) Material() Material { return r.material }

func (r anchorDeliveryRulerWithMaterial) Rule(context.Context, Delivery) (Disposition, error) {
	return DispositionAllow, nil
}

type anchorMissingDeliveryFace struct {
	name     string
	material Material
}

func (r anchorMissingDeliveryFace) Name() string { return r.name }

func (r anchorMissingDeliveryFace) Material() Material { return r.material }

func invokeJudgeCall(t *testing.T, flow Pipeline, ctx context.Context, pass CallPass) (Decision, bool) {
	t.Helper()
	if judger, ok := any(flow).(interface {
		JudgeCall(context.Context, CallPass) (Decision, error)
	}); ok {
		decision, err := judger.JudgeCall(ctx, pass)
		if err != nil {
			t.Fatalf("JudgeCall returned error: %v", err)
		}
		return decision, true
	}
	if judger, ok := any(flow).(interface {
		JudgeCall(CallPass) (Decision, error)
	}); ok {
		decision, err := judger.JudgeCall(pass)
		if err != nil {
			t.Fatalf("JudgeCall returned error: %v", err)
		}
		return decision, true
	}
	return Decision{}, false
}

func TestPipelineConsumesGovernorAndDeliveryRulerViaMaterial(t *testing.T) {
	ctx := context.Background()
	gov := &anchorGovernor{}
	ruler := &anchorDeliveryRuler{}

	govFlow, err := NewFlow([]Instance{gov})
	if err != nil {
		t.Fatalf("NewFlow(governor) = %v, want nil", err)
	}
	callPass := CallPass{
		Final: trpcmodel.ToolCall{
			ID:       "call-anchor-1",
			Function: trpcmodel.FunctionDefinitionParam{Name: "exec"},
		},
		Risk: RiskHigh,
	}
	decision, hasJudgeCall := invokeJudgeCall(t, govFlow, ctx, callPass)
	if !hasJudgeCall {
		t.Errorf("Pipeline lacks JudgeCall method to consume p.governors")
	} else if !decision.Refused() || gov.calls != 1 {
		t.Errorf("JudgeCall = (refused=%t, calls=%d), want (true, 1)", decision.Refused(), gov.calls)
	}

	gov.calls = 0
	flow, err := NewFlow([]Instance{gov, ruler})
	if err != nil {
		t.Fatalf("NewFlow(governor, delivery->ruling) = %v, want nil", err)
	}

	decision, hasJudgeCall = invokeJudgeCall(t, flow, ctx, callPass)
	if !hasJudgeCall {
		t.Fatalf("Pipeline lacks JudgeCall method")
	}
	if !decision.Refused() || gov.calls != 1 {
		t.Fatalf("Pipeline.JudgeCall = (refused=%t, calls=%d), want (true, 1)", decision.Refused(), gov.calls)
	}

	deliveryJudger, hasJudgeDelivery := any(flow).(interface {
		JudgeDelivery(context.Context, Delivery) (Disposition, error)
	})
	if !hasJudgeDelivery {
		t.Fatalf("Pipeline lacks JudgeDelivery(context.Context, Delivery) (Disposition, error) method")
	}
	disp, err := deliveryJudger.JudgeDelivery(ctx, Delivery{
		Content: "outbound",
		Lineage: "task",
		Target:  event.Address{AgentID: "user", SessionID: "s1"},
	})
	if err != nil {
		t.Fatalf("JudgeDelivery error: %v", err)
	}
	if disp != DispositionHold || ruler.calls != 1 {
		t.Fatalf("Pipeline.JudgeDelivery = (%s, calls=%d), want (%s, 1)", disp, ruler.calls, DispositionHold)
	}
}

func TestNewFlowRefusesRemovedObservationSourceAndInvalidDeliveryRuling(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "observe.go", nil, 0)
	if err != nil {
		t.Fatalf("parse observe.go: %v", err)
	}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gen.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if ok && ts.Name.Name == "ObservationSource" {
				t.Errorf("observe.go still declares unused ObservationSource interface")
			}
		}
	}

	invalidCases := []struct {
		name     string
		instance Instance
	}{
		{
			name: "delivery->ruling with TimingPostCommit",
			instance: anchorDeliveryRulerWithMaterial{
				name:     "bad-timing-delivery",
				material: Material{Reads: Port("delivery->ruling"), Timing: TimingPostCommit, Failure: FailClosed},
			},
		},
		{
			name: "delivery->ruling with RecordGap",
			instance: anchorDeliveryRulerWithMaterial{
				name:     "bad-failure-record-gap",
				material: Material{Reads: Port("delivery->ruling"), Timing: TimingPreSideEffect, Failure: RecordGap},
			},
		},
		{
			name: "delivery->ruling with degrade failure",
			instance: anchorDeliveryRulerWithMaterial{
				name:     "bad-failure-degrade",
				material: Material{Reads: Port("delivery->ruling"), Timing: TimingPreSideEffect, Failure: Failure("degrade")},
			},
		},
		{
			name: "delivery->ruling without DeliveryRuler face",
			instance: anchorMissingDeliveryFace{
				name:     "missing-delivery-face",
				material: Material{Reads: Port("delivery->ruling"), Timing: TimingPreSideEffect, Failure: FailClosed},
			},
		},
		{
			name: "unknown port",
			instance: anchorDeliveryRulerWithMaterial{
				name:     "unknown-port",
				material: Material{Reads: Port("unknown->port"), Timing: TimingPreSideEffect, Failure: FailClosed},
			},
		},
	}

	for _, tc := range invalidCases {
		if _, err := NewFlow([]Instance{tc.instance}); err == nil {
			t.Errorf("NewFlow(%s) succeeded, want error", tc.name)
		}
	}
}
