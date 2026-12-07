package durableexample

import (
	"context"
	"strings"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
)

// stagedLog is the canonical durable fact surface: it stages keys under the range they
// belong to, answers one key's point read and every prefix scan in full, and only reports
// durable success behind a completed barrier.
type stagedLog struct {
	staged   map[string][]byte
	barriers int
}

// Put stages one key and its value under the scope the fact belongs to, without
// claiming it durable. A scope that names no range or an incomplete session is
// refused before the key is staged.
func (l *stagedLog) Put(_ context.Context, scope durable.Scope, key string, value []byte) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if l.staged == nil {
		l.staged = map[string][]byte{}
	}
	l.staged[key] = append([]byte(nil), value...)
	return nil
}

// Get answers one key's staged value and whether the log holds it.
func (l *stagedLog) Get(_ context.Context, key string) ([]byte, bool, error) {
	value, held := l.staged[key]
	if !held {
		return nil, false, nil
	}
	return append([]byte(nil), value...), true, nil
}

// Scan returns every staged pair under the key prefix.
func (l *stagedLog) Scan(_ context.Context, prefix string) (map[string][]byte, error) {
	found := map[string][]byte{}
	for key, value := range l.staged {
		if strings.HasPrefix(key, prefix) {
			found[key] = append([]byte(nil), value...)
		}
	}
	return found, nil
}

// Sync completes the write barrier over everything staged so far.
func (l *stagedLog) Sync(context.Context) error {
	l.barriers++
	return nil
}

var _ durable.FactLog = (*stagedLog)(nil)

// ExampleFactLog stages two keys of one session, reads one back by its own key, scans
// them all in full and completes the barrier before anything is reported durable. The
// range each write belongs to is the caller's statement, so a fact of the framework's
// global fold is staged under durable.Framework() instead.
//
// 契约: docs/wiki/reliability/durable-delivery.md#canonical-fact-resolution
func ExampleFactLog() {
	ctx := context.Background()
	log := &stagedLog{}
	session := durable.Session(event.Address{AgentID: "agent-a", SessionID: "session-a"})

	if err := log.Put(ctx, session, "task/1/fact", []byte("committed")); err != nil {
		return
	}
	if err := log.Put(ctx, session, "task/1/notice", []byte("delivered")); err != nil {
		return
	}
	if body, held, err := log.Get(ctx, "task/1/fact"); err != nil || !held || string(body) != "committed" {
		return
	}
	pairs, err := log.Scan(ctx, "task/1/")
	if err != nil || len(pairs) != 2 {
		return
	}
	if err := log.Sync(ctx); err != nil || log.barriers != 1 {
		return
	}
}
