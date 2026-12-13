package acceptance

import (
	"context"
	"strings"
	"testing"

	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/memory/replay"
)

// scenarioS13Input is the input that opens the range the closed-set scenario
// measures, so the transcript part of its request is identifiable.
const scenarioS13Input = "闭合集场景的输入。"

// TestScenario13ContextClosedSet drives one request whose boundary carries every part of the single tail-dynamic layout.
// - the replayed projection leads without a leading system message or folded summary at this depth
// - the invocation's own transcript stands directly behind the replayed projection
// - the unified trailing dynamic system block closes the request with prompt, skill and environment sections in structural order
// - every message of the request belongs to exactly one part of the closed three-part set, and the set is whole
// 契约: docs/wiki/agent/event-flow.md#e2e-turn-sequence
func TestScenario13ContextClosedSet(t *testing.T) {
	ctx := context.Background()
	scenario, err := ScenarioOf("S13")
	if err != nil {
		t.Fatalf("read the scenario contract: %v", err)
	}

	projection := scenarioProjection(t, scenarioFourTurns())
	report, err := projection.FoldByAge(ctx, replay.AgeFoldPlan{KeepRecent: 1, VolumeThreshold: 600})
	if err != nil {
		t.Fatalf("fold the projection by age: %v", err)
	}
	if !report.Triggered {
		t.Fatalf("fold report = %+v, want the four turns to pass the volume threshold", report)
	}

	run, provider, promptBody, skillBody := scenarioContextRun(t, projection)
	got := scenarioInvokeOnce(t, run, provider, "inv-scenario-13", scenarioS13Input)
	if len(got) == 0 {
		t.Fatal("the request carries no message")
	}
	if got[0].Role == model.RoleSystem {
		t.Fatalf("leading message role = %q, want replayed projection ahead of trailing dynamic system", got[0].Role)
	}

	parts := scenarioParts(t, got, scenarioS13Input, promptBody, skillBody)
	tailOrder := scenarioTailOrder(got[len(got)-1], promptBody, skillBody)
	if len(tailOrder) != 3 || tailOrder[0] != "prompt" || tailOrder[1] != "skill" || tailOrder[2] != "environment" {
		t.Fatalf("dynamic tail section order = %v, want [prompt skill environment]", tailOrder)
	}
	environmentAt := scenarioIndex(parts, scenarioPartEnvironment)
	transcriptAt := scenarioIndex(parts, scenarioPartTranscript)
	if !(transcriptAt >= 0 && environmentAt > transcriptAt) {
		t.Fatalf("transcriptAt=%d environmentAt=%d, want trailing dynamic environment after transcript", transcriptAt, environmentAt)
	}

	observations := map[string]any{}
	observations["dynamic_tail_order"] = tailOrder
	observations["folded_summary_leads_projection"] = scenarioSummaryLeads(got, parts)
	observations["environment_block_before_transcript"] = environmentAt >= 0 && transcriptAt >= 0 && environmentAt < transcriptAt
	observations["part_count_closed"] = len(scenarioDistinct(parts))

	refs := []string{"inv-scenario-13"}
	for _, product := range report.Products {
		refs = append(refs, string(product.Key))
	}
	EmitScenarioRecord(t, scenario, refs, observations)
}

// scenarioSummaryLeads reports whether the folded history summary leads the
// projection material of one request: the first presented entry that is not the
// replay path's recovery marker is the summary the age fold minted.
func scenarioSummaryLeads(messages []model.Message, parts []string) bool {
	for index, part := range parts {
		if part != scenarioPartProjection && part != scenarioPartFoldedSummary {
			continue
		}
		if strings.HasPrefix(messages[index].Content, scenarioRecoveryPrefix) {
			continue
		}
		return part == scenarioPartFoldedSummary
	}
	return false
}

// scenarioTailOrder reports the section labels inside the closing RoleSystem
// message in appearance order: prompt, skill and environment.
func scenarioTailOrder(tail model.Message, promptBody, skillBody string) []string {
	if tail.Role != model.RoleSystem {
		return []string{}
	}
	type pos struct {
		label string
		at    int
	}
	var found []pos
	if idx := strings.Index(tail.Content, promptBody); idx >= 0 {
		found = append(found, pos{"prompt", idx})
	}
	if idx := strings.Index(tail.Content, skillBody); idx >= 0 {
		found = append(found, pos{"skill", idx})
	}
	if idx := strings.Index(tail.Content, scenarioEnvironmentPrefix); idx >= 0 {
		found = append(found, pos{"environment", idx})
	}
	for i := 0; i < len(found); i++ {
		for j := i + 1; j < len(found); j++ {
			if found[j].at < found[i].at {
				found[i], found[j] = found[j], found[i]
			}
		}
	}
	out := make([]string, 0, len(found))
	for _, item := range found {
		out = append(out, item.label)
	}
	return out
}
