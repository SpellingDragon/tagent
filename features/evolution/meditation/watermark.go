package meditation

import (
	"context"
	"time"
)

// Watermark is the execution watermark of the reflection loop.
type Watermark struct {
	// Moment is the moment the last consumed reflection turn advanced the
	// watermark to. Its zero value marks a start with no prior execution.
	Moment time.Time
}

// WatermarkGate is the reflection loop's freshness gate over the execution
// watermark. A watermark that cannot be established is reported as an error and
// keeps the gate closed.
type WatermarkGate interface {
	// Current returns the current execution watermark.
	Current(ctx context.Context) (Watermark, error)
	// Advance moves the watermark to the moment a consumed reflection turn was
	// injected at.
	Advance(ctx context.Context, moment time.Time) error
}
