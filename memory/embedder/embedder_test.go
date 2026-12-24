// embedder_test 钉住 语义嵌入装配的红线：声明面的 provider/model/宽度/端点就是装配出的连接，
// 缺 key 与半声明在装配期具名拒绝，向量宽度不符或空向量不被当作可存储的向量。
package embedder

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/SpellingDragon/tagent/api/config"
)

func connectionOf(e *Embedder) config.EmbeddingSpec {
	if e == nil {
		return config.EmbeddingSpec{}
	}
	return config.EmbeddingSpec{
		Provider:    e.provider,
		Model:       e.model,
		Dimensions:  e.dimensions,
		APIEndpoint: e.endpoint,
	}
}

// TestValidateRefusesHalfNamedConnections pins each named refusal of an incomplete declaration.
func TestValidateRefusesHalfNamedConnections(t *testing.T) {
	complete := config.EmbeddingSpec{
		Provider:   "zhipu",
		Model:      "embedding-3",
		APIKeyEnv:  "ZAI_API_KEY",
		Dimensions: 512,
	}
	if err := Validate(complete); err != nil {
		t.Fatalf("validate the complete connection: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*config.EmbeddingSpec)
	}{
		{name: "no provider", mutate: func(s *config.EmbeddingSpec) { s.Provider = " " }},
		{name: "unknown provider", mutate: func(s *config.EmbeddingSpec) { s.Provider = "other" }},
		{name: "no model", mutate: func(s *config.EmbeddingSpec) { s.Model = "" }},
		{name: "no key variable", mutate: func(s *config.EmbeddingSpec) { s.APIKeyEnv = "" }},
		{name: "no vector width", mutate: func(s *config.EmbeddingSpec) { s.Dimensions = 0 }},
		{name: "relative endpoint", mutate: func(s *config.EmbeddingSpec) { s.APIEndpoint = "/v1" }},
		{name: "non-http endpoint", mutate: func(s *config.EmbeddingSpec) { s.APIEndpoint = "ftp://example/v1" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := complete
			tc.mutate(&spec)
			if err := Validate(spec); !errors.Is(err, ErrEmbeddingDeclaration) {
				t.Fatalf("validate %+v: error %v, want ErrEmbeddingDeclaration", spec, err)
			}
		})
	}
}

// TestNewResolvesTheProviderDefaultEndpoint pins the connection a declaration assembles.
func TestNewResolvesTheProviderDefaultEndpoint(t *testing.T) {
	t.Setenv("ZAI_API_KEY", "test-key")
	embedded, err := New(config.EmbeddingSpec{
		Provider:   "zhipu",
		Model:      "embedding-3",
		APIKeyEnv:  "ZAI_API_KEY",
		Dimensions: 512,
	})
	if err != nil {
		t.Fatalf("assemble the declared connection: %v", err)
	}
	connection := connectionOf(embedded)
	if connection.Provider != "zhipu" || connection.Model != "embedding-3" || connection.Dimensions != 512 {
		t.Fatalf("connection = %+v, want the declared zhipu embedding-3 binding", connection)
	}
	if want := "https://open.bigmodel.cn/api/paas/v4"; connection.APIEndpoint != want {
		t.Fatalf("endpoint = %q, want the zhipu default %q", connection.APIEndpoint, want)
	}
}

// TestNewRefusesWithoutTheKey pins the named refusal of an empty key variable.
func TestNewRefusesWithoutTheKey(t *testing.T) {
	t.Setenv("ZAI_API_KEY", "")
	_, err := New(config.EmbeddingSpec{
		Provider:   "zhipu",
		Model:      "embedding-3",
		APIKeyEnv:  "ZAI_API_KEY",
		Dimensions: 512,
	})
	if !errors.Is(err, ErrEmbeddingKey) {
		t.Fatalf("assemble beside an empty key: error %v, want ErrEmbeddingKey", err)
	}
	if !strings.Contains(err.Error(), "ZAI_API_KEY") {
		t.Fatalf("the refusal %q does not name the empty variable", err)
	}
}

// TestEmbedConvertsAndRefusesUnusableVectors pins the seam conversion and its refusals.
func TestEmbedConvertsAndRefusesUnusableVectors(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name   string
		vector []float64
		err    error
		want   []float32
		refuse bool
	}{
		{name: "converts", vector: []float64{0.5, -1}, want: []float32{0.5, -1}},
		{name: "empty", vector: nil, refuse: true},
		{name: "wrong width", vector: []float64{1, 2, 3}, refuse: true},
		{name: "provider failure", err: errors.New("provider down"), refuse: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			embedded := &Embedder{provider: "zhipu", model: "embedding-3", dimensions: 2,
				source: vectorSourceFunc(func(context.Context, string) ([]float64, error) {
					return tc.vector, tc.err
				})}
			got, err := embedded.Embed(ctx, "text")
			if tc.refuse {
				if err == nil {
					t.Fatalf("embed returned %v, want a named refusal", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("embed: %v", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("vector = %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("vector = %v, want %v", got, tc.want)
				}
			}
		})
	}

	var zero *Embedder
	if _, err := zero.Embed(ctx, "text"); !errors.Is(err, ErrEmbeddingUnwired) {
		t.Fatalf("embed beside no connection: error %v, want ErrEmbeddingUnwired", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := zeroEmbedded().Embed(cancelled, "text"); !errors.Is(err, context.Canceled) {
		t.Fatalf("embed beside a cancelled context: error %v, want context.Canceled", err)
	}
}

// vectorSourceFunc adapts one function to the provider call seam.
type vectorSourceFunc func(context.Context, string) ([]float64, error)

// GetEmbedding answers the vector the function returns.
func (f vectorSourceFunc) GetEmbedding(ctx context.Context, text string) ([]float64, error) {
	return f(ctx, text)
}

// zeroEmbedded returns an embedder carrying a source, so the cancellation
// check is the context's answer rather than the unwired refusal.
func zeroEmbedded() *Embedder {
	return &Embedder{dimensions: 1, source: vectorSourceFunc(func(context.Context, string) ([]float64, error) {
		return []float64{1}, nil
	})}
}

// TestEmbedRefusesEmptyTextByName 验证空文本在请求前被具名拒绝。
func TestEmbedRefusesEmptyTextByName(t *testing.T) {
	e := &Embedder{}
	if _, err := e.Embed(context.Background(), ""); !errors.Is(err, ErrEmptyText) {
		t.Fatalf("embed of empty text: err = %v, want ErrEmptyText", err)
	}
}

// TestProviderInheritanceResolvesProtocolEndpointAndKeyEnv pins alias resolution and inheritance.
func TestProviderInheritanceResolvesProtocolEndpointAndKeyEnv(t *testing.T) {
	t.Run("inherits protocol endpoint and key variable from alias", func(t *testing.T) {
		t.Setenv("CORP_EMBED_KEY", "corp-secret")
		providers := map[string]config.ProviderSpec{
			"corp-openai": {
				Provider:    "openai",
				APIEndpoint: "https://embed.corp.internal/v1",
				APIKeyEnv:   "CORP_EMBED_KEY",
			},
		}
		spec := config.EmbeddingSpec{
			Provider:   "corp-openai",
			Model:      "text-embedding-3-small",
			Dimensions: 1536,
		}
		if err := Validate(spec, providers); err != nil {
			t.Fatalf("validate inherited spec: %v", err)
		}
		embedded, err := New(spec, providers)
		if err != nil {
			t.Fatalf("new inherited embedder: %v", err)
		}
		got := connectionOf(embedded)
		want := config.EmbeddingSpec{
			Provider:    "openai",
			Model:       "text-embedding-3-small",
			Dimensions:  1536,
			APIEndpoint: "https://embed.corp.internal/v1",
		}
		if got != want {
			t.Fatalf("connection = %+v, want %+v", got, want)
		}
	})

	t.Run("does not resolve resolved protocol a second time", func(t *testing.T) {
		t.Setenv("CORP_EMBED_KEY", "corp-secret")
		t.Setenv("GLOBAL_OPENAI_KEY", "")
		providers := map[string]config.ProviderSpec{
			"corp-openai": {
				Provider:  "openai",
				APIKeyEnv: "CORP_EMBED_KEY",
			},
			"openai": {
				APIEndpoint: "https://wrong.internal/v1",
				APIKeyEnv:   "GLOBAL_OPENAI_KEY",
			},
		}
		spec := config.EmbeddingSpec{
			Provider:   "corp-openai",
			Model:      "text-embedding-3-small",
			Dimensions: 1536,
		}
		embedded, err := New(spec, providers)
		if err != nil {
			t.Fatalf("new alias embedder: %v", err)
		}
		got := connectionOf(embedded)
		if got.Provider != "openai" || got.APIEndpoint != "" {
			t.Fatalf("connection = %+v, want protocol openai with empty endpoint", got)
		}
	})

	t.Run("keeps alias when ProviderSpec omits protocol and merges later tables over earlier ones", func(t *testing.T) {
		t.Setenv("FIRST_ZHIPU_KEY", "")
		t.Setenv("SECOND_ZHIPU_KEY", "second-secret")
		first := map[string]config.ProviderSpec{
			"zhipu": {
				APIEndpoint: "https://first.example/v1",
				APIKeyEnv:   "FIRST_ZHIPU_KEY",
			},
		}
		second := map[string]config.ProviderSpec{
			"zhipu": {
				APIEndpoint: "https://second.example/v1",
				APIKeyEnv:   "SECOND_ZHIPU_KEY",
			},
		}
		spec := config.EmbeddingSpec{
			Provider:   "zhipu",
			Model:      "embedding-3",
			Dimensions: 512,
		}
		embedded, err := New(spec, first, second)
		if err != nil {
			t.Fatalf("new merged embedder: %v", err)
		}
		got := connectionOf(embedded)
		want := config.EmbeddingSpec{
			Provider:    "zhipu",
			Model:       "embedding-3",
			Dimensions:  512,
			APIEndpoint: "https://second.example/v1",
		}
		if got != want {
			t.Fatalf("connection = %+v, want %+v", got, want)
		}
	})

	t.Run("falls back to protocol default endpoint when both spec and ProviderSpec omit it", func(t *testing.T) {
		t.Setenv("CORP_ZHIPU_KEY", "corp-zhipu-secret")
		providers := map[string]config.ProviderSpec{
			"corp-zhipu": {
				Provider:  "zhipu",
				APIKeyEnv: "CORP_ZHIPU_KEY",
			},
		}
		spec := config.EmbeddingSpec{
			Provider:   "corp-zhipu",
			Model:      "embedding-3",
			Dimensions: 512,
		}
		embedded, err := New(spec, providers)
		if err != nil {
			t.Fatalf("new alias zhipu embedder: %v", err)
		}
		got := connectionOf(embedded)
		if got.Provider != "zhipu" || got.APIEndpoint != "https://open.bigmodel.cn/api/paas/v4" {
			t.Fatalf("connection = %+v, want zhipu default endpoint", got)
		}
	})
}

// TestExplicitEmbeddingFieldsOverrideProviderDefaults pins explicit field precedence over defaults.
func TestExplicitEmbeddingFieldsOverrideProviderDefaults(t *testing.T) {
	providers := map[string]config.ProviderSpec{
		"zhipu": {
			APIEndpoint: "https://provider.example/v1",
			APIKeyEnv:   "PROVIDER_KEY",
		},
	}

	cases := []struct {
		name         string
		specEndpoint string
		specKeyEnv   string
		providerKey  string
		overrideKey  string
		wantEndpoint string
	}{
		{
			name:         "both explicit",
			specEndpoint: "https://override.example/v1",
			specKeyEnv:   "OVERRIDE_KEY",
			providerKey:  "",
			overrideKey:  "override-secret",
			wantEndpoint: "https://override.example/v1",
		},
		{
			name:         "explicit endpoint inherits key variable",
			specEndpoint: "https://override.example/v1",
			specKeyEnv:   "",
			providerKey:  "provider-secret",
			overrideKey:  "",
			wantEndpoint: "https://override.example/v1",
		},
		{
			name:         "explicit key variable inherits endpoint",
			specEndpoint: "",
			specKeyEnv:   "OVERRIDE_KEY",
			providerKey:  "",
			overrideKey:  "override-secret",
			wantEndpoint: "https://provider.example/v1",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PROVIDER_KEY", tc.providerKey)
			t.Setenv("OVERRIDE_KEY", tc.overrideKey)
			spec := config.EmbeddingSpec{
				Provider:    "zhipu",
				Model:       "embedding-3",
				Dimensions:  512,
				APIEndpoint: tc.specEndpoint,
				APIKeyEnv:   tc.specKeyEnv,
			}
			embedded, err := New(spec, providers)
			if err != nil {
				t.Fatalf("new embedder with %+v: %v", spec, err)
			}
			got := connectionOf(embedded)
			if got.Provider != "zhipu" || got.APIEndpoint != tc.wantEndpoint {
				t.Fatalf("connection = %+v, want zhipu with endpoint %q", got, tc.wantEndpoint)
			}
		})
	}
}

// TestProviderInheritanceRefusesInvalidDeclarationsAndMissingKey pins named inheritance refusals.
func TestProviderInheritanceRefusesInvalidDeclarationsAndMissingKey(t *testing.T) {
	declCases := []struct {
		name     string
		provider config.ProviderSpec
	}{
		{
			name: "unknown mapped protocol",
			provider: config.ProviderSpec{
				Provider:    "anthropic",
				APIEndpoint: "https://embed.corp.internal/v1",
				APIKeyEnv:   "CORP_EMBED_KEY",
			},
		},
		{
			name: "missing key variable after inheritance",
			provider: config.ProviderSpec{
				Provider:    "openai",
				APIEndpoint: "https://embed.corp.internal/v1",
			},
		},
		{
			name: "inherited relative endpoint",
			provider: config.ProviderSpec{
				Provider:    "openai",
				APIEndpoint: "/v1",
				APIKeyEnv:   "CORP_EMBED_KEY",
			},
		},
		{
			name: "inherited non-http endpoint",
			provider: config.ProviderSpec{
				Provider:    "openai",
				APIEndpoint: "ftp://embed.corp.internal/v1",
				APIKeyEnv:   "CORP_EMBED_KEY",
			},
		},
	}

	spec := config.EmbeddingSpec{
		Provider:   "corp-openai",
		Model:      "text-embedding-3-small",
		Dimensions: 1536,
	}

	for _, tc := range declCases {
		t.Run(tc.name, func(t *testing.T) {
			providers := map[string]config.ProviderSpec{"corp-openai": tc.provider}
			if err := Validate(spec, providers); !errors.Is(err, ErrEmbeddingDeclaration) {
				t.Fatalf("validate error = %v, want ErrEmbeddingDeclaration", err)
			}
			if _, err := New(spec, providers); !errors.Is(err, ErrEmbeddingDeclaration) {
				t.Fatalf("new error = %v, want ErrEmbeddingDeclaration", err)
			}
		})
	}

	t.Run("empty inherited key variable", func(t *testing.T) {
		t.Setenv("CORP_EMPTY_KEY", "")
		providers := map[string]config.ProviderSpec{
			"corp-openai": {
				Provider:    "openai",
				APIEndpoint: "https://embed.corp.internal/v1",
				APIKeyEnv:   "CORP_EMPTY_KEY",
			},
		}
		if err := Validate(spec, providers); err != nil {
			t.Fatalf("validate with valid declaration: %v", err)
		}
		_, err := New(spec, providers)
		if !errors.Is(err, ErrEmbeddingKey) {
			t.Fatalf("new error = %v, want ErrEmbeddingKey", err)
		}
		if !strings.Contains(err.Error(), "CORP_EMPTY_KEY") {
			t.Fatalf("error %q does not name CORP_EMPTY_KEY", err)
		}
	})

	t.Run("unset inherited key variable", func(t *testing.T) {
		t.Setenv("CORP_UNSET_KEY", "placeholder")
		if err := os.Unsetenv("CORP_UNSET_KEY"); err != nil {
			t.Fatalf("unset CORP_UNSET_KEY: %v", err)
		}
		providers := map[string]config.ProviderSpec{
			"corp-openai": {
				Provider:    "openai",
				APIEndpoint: "https://embed.corp.internal/v1",
				APIKeyEnv:   "CORP_UNSET_KEY",
			},
		}
		if err := Validate(spec, providers); err != nil {
			t.Fatalf("validate with valid declaration: %v", err)
		}
		_, err := New(spec, providers)
		if !errors.Is(err, ErrEmbeddingKey) {
			t.Fatalf("new error = %v, want ErrEmbeddingKey", err)
		}
		if !strings.Contains(err.Error(), "CORP_UNSET_KEY") {
			t.Fatalf("error %q does not name CORP_UNSET_KEY", err)
		}
	})
}
