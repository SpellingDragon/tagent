package embedder

import (
	"context"
	"math"
	"testing"
)

// TestHashEmbedderIsDeterministic pins fixed width, unit norm and deterministic vectors.
func TestHashEmbedderIsDeterministic(t *testing.T) {
	ctx := context.Background()
	embedder := NewHashEmbedder(16)
	first, err := embedder.Embed(ctx, "retrieval mechanism")
	if err != nil {
		t.Fatalf("embed text: %v", err)
	}
	second, err := embedder.Embed(ctx, "retrieval mechanism")
	if err != nil || len(first) != 16 || len(second) != 16 {
		t.Fatalf("vectors = (%d, %d, %v), want 16 components", len(first), len(second), err)
	}
	var norm float64
	for i := range first {
		if first[i] != second[i] {
			t.Fatalf("component %d = (%v, %v), want identical vectors", i, first[i], second[i])
		}
		norm += float64(first[i]) * float64(first[i])
	}
	if math.Abs(norm-1) > 1e-5 {
		t.Fatalf("squared norm = %v, want a unit vector", norm)
	}
	defaultEmbedder := NewHashEmbedder(0)
	got, err := defaultEmbedder.Embed(ctx, "x")
	if err != nil || len(got) != DefaultHashDimensions {
		t.Fatalf("default vector = (%d, %v), want %d components", len(got), err, DefaultHashDimensions)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := embedder.Embed(cancelled, "x"); err == nil {
		t.Fatal("cancelled embed = nil error, want cancellation")
	}
}
