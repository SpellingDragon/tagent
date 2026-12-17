package telemetry

import (
	"context"
	"errors"

	"github.com/SpellingDragon/tagent/api/plugin"
)

// FactSink is the outbound observation face a committed fact lands in.
type FactSink interface {
	// Observe receives one committed fact observation.
	Observe(ctx context.Context, fact plugin.FactObservation) error
}

// FactSinkFunc adapts one function into a FactSink.
type FactSinkFunc func(ctx context.Context, fact plugin.FactObservation) error

// Observe runs the adapted sink function.
func (f FactSinkFunc) Observe(ctx context.Context, fact plugin.FactObservation) error {
	return f(ctx, fact)
}

// ErrCommitObserverUnwired reports an observation attempted with no sink wired.
var ErrCommitObserverUnwired = errors.New("telemetry: the commit observer is not wired")

// CommitObserver adapts one observation sink into the standard FactObserver face.
type CommitObserver struct {
	sink FactSink
}

// NewCommitObserver wires one observation sink behind the post-commit face.
func NewCommitObserver(sink FactSink) *CommitObserver {
	return &CommitObserver{sink: sink}
}

// Observe hands one committed fact observation unchanged to the wired sink.
func (o *CommitObserver) Observe(ctx context.Context, fact plugin.FactObservation) error {
	if o == nil || o.sink == nil {
		return ErrCommitObserverUnwired
	}
	return o.sink.Observe(ctx, fact)
}

// FactObserver answers the standard PostHook[FactObservation] face of the observer.
func (o *CommitObserver) FactObserver() plugin.FactObserver {
	return func(ctx context.Context, fact plugin.FactObservation) error {
		return o.Observe(ctx, fact)
	}
}
