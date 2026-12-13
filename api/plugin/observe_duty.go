// 契约: docs/wiki/plugin/plugin-architecture.md#overview
//
// This file names the two failure outcomes one fact->observation face may land
// and the sentinel error a retained obligation wraps. An observer-only face
// declares RecordGap; a driver face declares PreserveObligation because the work
// its observation starts stays owed in its own durable account.
package plugin

import (
	"errors"
	"fmt"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/view"
)

// ErrObservationObligationRetained reports one post-commit observation that failed
// while the work it owed stays owed: the driver keeps that obligation in its own
// durable account, so the After pass reports the failure beside this error and
// never as a delivered observation. The cause is wrapped beside it, so a reader
// learns from one error what failed and what stayed owed.
var ErrObservationObligationRetained = errors.New("plugin: the observation failed with its obligation retained")

// observedFace is one registered fact->observation face beside the material it
// declared, so one face set dispatches both duties and each failure is answered by
// the strategy that face stated.
type observedFace struct {
	served[PostCommitObserver]
	material Material
}

// gap reports the one failed observation of this face beside the committed fact it
// failed on, answering the failure semantics the face declared.
func (f observedFace) gap(fact event.EventID, err error) view.ObservationGap {
	if f.material.Failure == PreserveObligation {
		err = fmt.Errorf("%w: %w", ErrObservationObligationRetained, err)
	}
	return view.ObservationGap{Plugin: f.name, Fact: fact, Err: err}
}
