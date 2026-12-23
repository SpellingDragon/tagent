// The sampling wrapper shared by host and sub-agent declarations: declared
// temperature, thinking switch, reasoning effort and max token limits flow onto
// requests that leave them unset without modifying the caller's request value.
package subagent

import (
	"context"
	"slices"
	"strings"

	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"
)

// Sampling holds the optional sampling parameters injected onto model requests.
type Sampling struct {
	// Temperature is the declared sampling temperature; nil leaves the model default.
	Temperature *float64
	// ThinkingEnabled toggles extended reasoning; nil leaves the model default.
	ThinkingEnabled *bool
	// ReasoningEffort names the reasoning effort; empty leaves the model default.
	ReasoningEffort string
	// MaxTokens bounds generated output tokens when positive.
	MaxTokens int
}

// samplingOf reads the sampling one definition declares.
func samplingOf(d Definition) Sampling {
	return Sampling{
		Temperature:     cloneFloat64(d.Temperature),
		ThinkingEnabled: cloneBool(d.ThinkingEnabled),
		ReasoningEffort: strings.TrimSpace(d.ReasoningEffort),
		MaxTokens:       d.MaxTokens,
	}
}

// isZero reports whether no sampling field is declared.
func (s Sampling) isZero() bool {
	return s.Temperature == nil && s.ThinkingEnabled == nil && strings.TrimSpace(s.ReasoningEffort) == "" && s.MaxTokens <= 0
}

// WithSampling wraps inner so unset request fields receive the declared sampling.
func WithSampling(inner trpcmodel.Model, s Sampling) trpcmodel.Model {
	normalized := Sampling{
		Temperature:     cloneFloat64(s.Temperature),
		ThinkingEnabled: cloneBool(s.ThinkingEnabled),
		ReasoningEffort: strings.TrimSpace(s.ReasoningEffort),
		MaxTokens:       s.MaxTokens,
	}
	if inner == nil || normalized.isZero() {
		return inner
	}
	return &sampledModel{inner: inner, params: normalized}
}

// withSampling wraps one model with the sampling its sub-agent declaration names.
func withSampling(inner trpcmodel.Model, d Definition) trpcmodel.Model {
	return WithSampling(inner, samplingOf(d))
}

// sampledModel injects declared sampling onto requests without mutating inputs.
type sampledModel struct {
	inner  trpcmodel.Model
	params Sampling
}

var (
	_ trpcmodel.Model     = (*sampledModel)(nil)
	_ trpcmodel.IterModel = (*sampledModel)(nil)
)

// Info reports the descriptor of the wrapped model.
func (m *sampledModel) Info() trpcmodel.Info {
	return m.inner.Info()
}

// EffectiveGenerationConfig reports the generation configuration received by the wrapped model.
func (m *sampledModel) EffectiveGenerationConfig(request *trpcmodel.Request) trpcmodel.GenerationConfig {
	if m == nil {
		if request == nil {
			return trpcmodel.GenerationConfig{}
		}
		return cloneGenerationConfig(request.GenerationConfig)
	}
	base := request
	if base == nil {
		base = &trpcmodel.Request{}
	}
	decorated := m.decorate(base)
	if m.inner != nil {
		if reporting, ok := m.inner.(interface {
			EffectiveGenerationConfig(*trpcmodel.Request) trpcmodel.GenerationConfig
		}); ok {
			return cloneGenerationConfig(reporting.EffectiveGenerationConfig(decorated))
		}
	}
	return cloneGenerationConfig(decorated.GenerationConfig)
}

// GenerateContent serves one request with declared sampling filled in where unset.
func (m *sampledModel) GenerateContent(ctx context.Context, request *trpcmodel.Request) (<-chan *trpcmodel.Response, error) {
	return m.inner.GenerateContent(ctx, m.decorate(request))
}

// GenerateContentIter preserves iterator streaming while injecting declared sampling.
func (m *sampledModel) GenerateContentIter(ctx context.Context, request *trpcmodel.Request) (trpcmodel.Seq[*trpcmodel.Response], error) {
	if iterator, ok := m.inner.(trpcmodel.IterModel); ok {
		return iterator.GenerateContentIter(ctx, m.decorate(request))
	}
	stream, err := m.GenerateContent(ctx, request)
	if err != nil || stream == nil {
		return nil, err
	}
	return func(yield func(*trpcmodel.Response) bool) {
		for response := range stream {
			if !yield(response) {
				return
			}
		}
	}, nil
}

// decorate returns a shallow copy of request with unset declared sampling populated.
func (m *sampledModel) decorate(request *trpcmodel.Request) *trpcmodel.Request {
	if request == nil {
		return nil
	}
	out := *request
	if m.params.Temperature != nil && out.Temperature == nil {
		value := *m.params.Temperature
		out.Temperature = &value
	}
	if m.params.ThinkingEnabled != nil && out.ThinkingEnabled == nil {
		value := *m.params.ThinkingEnabled
		out.ThinkingEnabled = &value
	}
	if m.params.ReasoningEffort != "" && out.ReasoningEffort == nil {
		value := m.params.ReasoningEffort
		out.ReasoningEffort = &value
	}
	if m.params.MaxTokens > 0 && out.GenerationConfig.MaxTokens == nil {
		value := m.params.MaxTokens
		out.GenerationConfig.MaxTokens = &value
	}
	return &out
}

// cloneGenerationConfig copies the pointer and slice fields of a generation configuration.
func cloneGenerationConfig(in trpcmodel.GenerationConfig) trpcmodel.GenerationConfig {
	return trpcmodel.GenerationConfig{
		MaxTokens:        cloneInt(in.MaxTokens),
		Temperature:      cloneFloat64(in.Temperature),
		TopP:             cloneFloat64(in.TopP),
		Stream:           in.Stream,
		Stop:             slices.Clone(in.Stop),
		PresencePenalty:  cloneFloat64(in.PresencePenalty),
		FrequencyPenalty: cloneFloat64(in.FrequencyPenalty),
		Logprobs:         cloneBool(in.Logprobs),
		TopLogprobs:      cloneInt(in.TopLogprobs),
		ReasoningEffort:  cloneString(in.ReasoningEffort),
		ThinkingEnabled:  cloneBool(in.ThinkingEnabled),
		ThinkingTokens:   cloneInt(in.ThinkingTokens),
		ThinkingLevel:    cloneString(in.ThinkingLevel),
	}
}

// cloneFloat64 copies one optional float; nil stays nil.
func cloneFloat64(in *float64) *float64 {
	if in == nil {
		return nil
	}
	out := *in
	return &out
}

// cloneBool copies one optional bool; nil stays nil.
func cloneBool(in *bool) *bool {
	if in == nil {
		return nil
	}
	out := *in
	return &out
}

// cloneInt copies one optional int; nil stays nil.
func cloneInt(in *int) *int {
	if in == nil {
		return nil
	}
	out := *in
	return &out
}

// cloneString copies one optional string; nil stays nil.
func cloneString(in *string) *string {
	if in == nil {
		return nil
	}
	out := *in
	return &out
}
