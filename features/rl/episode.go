package rl

import "github.com/SpellingDragon/tagent/api/event"

// DependencyKind classifies why one episode's records depend on another's: a
// sub-call inside a parent episode, a handoff to another receiver, or a stored
// history that two episodes both read.
type DependencyKind string

const (
	// DependencyChildCall marks a child call whose data cannot be split away from
	// the episode that made it.
	DependencyChildCall DependencyKind = "child_call"
	// DependencyHandoff marks a handoff, where the receiving episode continues the
	// work of the episode that handed it over.
	DependencyHandoff DependencyKind = "handoff"
	// DependencySharedHistory marks two episodes reading one stored history, so
	// their records stay on the same side of a split.
	DependencySharedHistory DependencyKind = "shared_history"
)

// EpisodeDependency declares that one episode's records share data with another's
// and must therefore not be split away from it.
//
// A dependency that could not be established is marked unknown rather than
// dropped, because a missing dependency is what a leakage free split is decided
// on.
type EpisodeDependency struct {
	// EpisodeID names the episode that depends on another.
	EpisodeID event.EpisodeID `json:"episode_id"`
	// DependsOn names the episode it depends on.
	DependsOn event.EpisodeID `json:"depends_on"`
	// Kind classifies the dependency.
	Kind DependencyKind `json:"kind"`
	// Lineage states how certain the declared dependency is.
	Lineage Lineage `json:"lineage"`
}
