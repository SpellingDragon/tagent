package agent

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/SpellingDragon/tagent/api/event"
	tagentmodel "github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// effectiveRequestModel is the model stand-in that declares generation
// parameters beside the request its provider receives: the loop reads the
// declared values as the effective configuration, and the request the model was
// handed is kept so one test can compare what the two sides really carry.
type effectiveRequestModel struct {
	*invariantLoopModel
	declared tagentmodel.GenerationConfig
	mu       sync.Mutex
	served   tagentmodel.GenerationConfig
}

// EffectiveGenerationConfig reports the declared configuration as the one the
// provider runs under.
func (m *effectiveRequestModel) EffectiveGenerationConfig(*tagentmodel.Request) tagentmodel.GenerationConfig {
	return m.declared
}

// GenerateContent keeps the configuration the request reached the provider with
// and serves the scripted answer.
func (m *effectiveRequestModel) GenerateContent(ctx context.Context, request *tagentmodel.Request) (<-chan *tagentmodel.Response, error) {
	m.mu.Lock()
	m.served = request.GenerationConfig
	m.mu.Unlock()
	return m.invariantLoopModel.GenerateContent(ctx, request)
}

// servedConfig reports the configuration the provider received.
func (m *effectiveRequestModel) servedConfig() tagentmodel.GenerationConfig {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.served
}

// plainRequestModel records the generation config received by a model that
// declares no effective configuration of its own.
type plainRequestModel struct {
	*invariantLoopModel
	mu     sync.Mutex
	served tagentmodel.GenerationConfig
}

func (m *plainRequestModel) GenerateContent(ctx context.Context, request *tagentmodel.Request) (<-chan *tagentmodel.Response, error) {
	m.mu.Lock()
	m.served = request.GenerationConfig
	m.mu.Unlock()
	return m.invariantLoopModel.GenerateContent(ctx, request)
}

func (m *plainRequestModel) servedConfig() tagentmodel.GenerationConfig {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.served
}

// TestLoopRequestEvidenceCarriesEffectiveConfig pins request hook evidence and the effective configuration the provider receives.
//   - a model that reports declared parameters delivers those exact values to the provider while RequestHook receives model metadata
//   - a model that reports none leaves the provider request naming no invented parameter
func TestLoopRequestEvidenceCarriesEffectiveConfig(t *testing.T) {
	temperature, effort, outputLimit := 0.3, "high", 8000
	declared := tagentmodel.GenerationConfig{Temperature: &temperature, ReasoningEffort: &effort, MaxTokens: &outputLimit}
	drive := func(t *testing.T, serving tagentmodel.Model) []plugin.RequestPayload {
		t.Helper()
		var mu sync.Mutex
		var payloads []plugin.RequestPayload
		flow, err := plugin.NewFlow(plugin.Bundle{
			Name: "effective-config-test",
			RequestHooks: []plugin.RequestHook{
				func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
					mu.Lock()
					payloads = append(payloads, in)
					mu.Unlock()
					return in, plugin.Allow(), nil
				},
			},
		})
		if err != nil {
			t.Fatalf("NewFlow: %v", err)
		}
		loop, _, _ := invariantLoopWithFlow(t, serving, flow)
		turn, err := loop.drive(context.Background(), Invocation{
			InvocationID: "invocation-evidence",
			Address:      invariantLoopAddress,
			Instance:     "instance-a",
			Ready:        []event.Event{{Key: "event-evidence", Message: tagentmodel.Message{Role: tagentmodel.RoleUser, Content: "hello"}}},
		})
		if err != nil {
			t.Fatalf("drive one decision: %v", err)
		}
		if turn.DecisionCount != 1 {
			t.Fatalf("decisions = %d, want the one decision of the turn", turn.DecisionCount)
		}
		mu.Lock()
		defer mu.Unlock()
		return append([]plugin.RequestPayload(nil), payloads...)
	}

	t.Run("declared parameters reach the provider and request hook observes model metadata", func(t *testing.T) {
		serving := &effectiveRequestModel{invariantLoopModel: newInvariantLoopModel("answer-a", nil), declared: declared}
		payloads := drive(t, serving)
		if len(payloads) != 1 {
			t.Fatalf("request hook payloads = %d, want 1", len(payloads))
		}
		if payloads[0].Meta["model"] != "loop-model" || payloads[0].Meta["prompt_version"] != "v1" {
			t.Fatalf("request hook meta = %+v, want model=loop-model and prompt_version=v1", payloads[0].Meta)
		}
		served := serving.servedConfig()
		if served.Temperature == nil || *served.Temperature != temperature {
			t.Fatalf("provider temperature = %v, want the declared %v", served.Temperature, temperature)
		}
		if served.ReasoningEffort == nil || *served.ReasoningEffort != effort {
			t.Fatalf("provider reasoning effort = %v, want the declared %q", served.ReasoningEffort, effort)
		}
		if served.MaxTokens == nil || *served.MaxTokens != outputLimit {
			t.Fatalf("provider output limit = %v, want the declared %d", served.MaxTokens, outputLimit)
		}
	})

	t.Run("a model reporting no declaration leaves the provider config naming none", func(t *testing.T) {
		serving := &plainRequestModel{invariantLoopModel: newInvariantLoopModel("answer-b", nil)}
		payloads := drive(t, serving)
		if len(payloads) != 1 {
			t.Fatalf("request hook payloads = %d, want 1", len(payloads))
		}
		encoded, err := json.Marshal(serving.servedConfig())
		if err != nil {
			t.Fatalf("encode served config: %v", err)
		}
		var held map[string]any
		if err := json.Unmarshal(encoded, &held); err != nil {
			t.Fatalf("decode served config %s: %v", encoded, err)
		}
		for _, invented := range []string{"temperature", "reasoning_effort", "thinking_enabled", "max_tokens"} {
			if _, present := held[invented]; present {
				t.Fatalf("served parameters = %s, want no %s invented beside a request that declares none", encoded, invented)
			}
		}
	})
}
