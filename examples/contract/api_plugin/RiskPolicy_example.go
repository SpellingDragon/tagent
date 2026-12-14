package pluginexample

import (
	"context"

	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"

	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/features/evolution/governance"
)

// sizeAndRuling is the element that serves both faces of the risk port: it grades one
// call and renders the one pre-execution ruling over that same grade.
type sizeAndRuling struct{}

// Name reports the stable name of the element.
func (sizeAndRuling) Name() string { return "size-and-ruling" }

// Material reports the call->ruling material declaration this element serves.
func (sizeAndRuling) Material() plugin.Material {
	return plugin.Material{Reads: plugin.PortCallRuling, Timing: plugin.TimingPreSideEffect, Failure: plugin.FailClosed}
}

// AssessRisk renders the grade of one call before its side effect.
func (sizeAndRuling) AssessRisk(_ context.Context, call *trpcmodel.ToolCall) plugin.RiskLevel {
	if call.Function.Name == "rm" {
		return plugin.RiskCritical
	}
	return plugin.RiskMedium
}

// Judge renders the one ruling over the grade the Before pass carries; it never renders
// a second grade of its own.
func (sizeAndRuling) Judge(pass plugin.CallPass) (plugin.Decision, error) {
	return plugin.Decision{Disposition: plugin.DispositionRecord, Risk: pass.Risk}, nil
}

var (
	_ plugin.Instance     = sizeAndRuling{}
	_ plugin.RiskAssessor = sizeAndRuling{}
	_ plugin.Governor     = sizeAndRuling{}
)

// ExamplePort_riskPolicy drives the two faces of the risk port beside each other: one
// element grades a call and renders the ruling over that grade, and a pass that carries
// no grade is ruled as an ordinary mutating call instead of passing ungraded.
//
// 契约: docs/wiki/agent/governance-enforcement.md#disposition-and-risk
func ExamplePort_riskPolicy() {
	element := sizeAndRuling{}
	pipeline, err := plugin.NewFlow([]plugin.Instance{element})
	if err != nil {
		return
	}
	pass, err := pipeline.Before(context.Background(), trpcmodel.ToolCall{
		ID:       "call-1",
		Function: trpcmodel.FunctionDefinitionParam{Name: "write", Arguments: []byte(`{"path":"a"}`)},
	})
	if err != nil || pass.Risk != plugin.RiskMedium {
		return
	}
	graded, err := pipeline.JudgeCall(context.Background(), pass)
	if err != nil || graded.Risk != pass.Risk {
		return
	}
	gatePipeline, err := plugin.NewFlow([]plugin.Instance{governance.Open()})
	if err != nil {
		return
	}
	ungraded, err := gatePipeline.JudgeCall(context.Background(), plugin.CallPass{
		Final: trpcmodel.ToolCall{ID: "call-2", Function: trpcmodel.FunctionDefinitionParam{Name: "write"}},
	})
	if err != nil || ungraded.Risk != plugin.RiskMedium {
		return
	}
	_ = graded.Disposition
	_ = ungraded.Disposition
}
