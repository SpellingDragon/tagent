// Embedder generates the embedding of one query or one candidate's original
// text on demand. No runtime vector table is retained between calls.
package memory

import "context"

// Embedder generates one text vector under the deployment's binding.
//
// Embed fails by name instead of pretending an empty vector is an embedding,
// and it holds no runtime vector table and precomputes nothing on startup or
// commit.
type Embedder interface {
	// Embed returns the embedding vector of text, or a named failure.
	Embed(ctx context.Context, text string) ([]float32, error)
}
