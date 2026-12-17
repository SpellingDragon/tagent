package checkpoint

import (
	"context"
	"sync"

	"github.com/SpellingDragon/tagent/api/event"
)

// sessionSlot tracks in-flight commit units and idle notification for one session address.
type sessionSlot struct {
	inFlight int
	idle     chan struct{}
}

// Fence coordinates in-flight commit units globally and per session address, so a
// checkpoint taker can wait for a quiet point before snapshotting state.
type Fence struct {
	mu       sync.Mutex
	inFlight int
	idle     chan struct{}
	sessions map[event.Address]*sessionSlot
}

// NewFence constructs an idle commit fence.
func NewFence() *Fence {
	return &Fence{sessions: map[event.Address]*sessionSlot{}}
}

// Enter records the start of one global in-flight commit unit.
func (f *Fence) Enter() {
	if f == nil {
		return
	}
	f.mu.Lock()
	if f.inFlight == 0 {
		f.idle = make(chan struct{})
	}
	f.inFlight++
	f.mu.Unlock()
}

// Leave records the completion of one global in-flight commit unit and wakes idle waiters at zero.
func (f *Fence) Leave() {
	if f == nil {
		return
	}
	f.mu.Lock()
	f.inFlight--
	if f.inFlight <= 0 && f.idle != nil {
		close(f.idle)
		f.idle = nil
	}
	f.mu.Unlock()
}

// Await blocks until all global in-flight commit units drain or ctx ends.
func (f *Fence) Await(ctx context.Context) error {
	if f == nil {
		return nil
	}
	for {
		f.mu.Lock()
		idle := f.idle
		f.mu.Unlock()
		if idle == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-idle:
		}
	}
}

// EnterSession records the start of one commit unit scoped to addr.
func (f *Fence) EnterSession(addr event.Address) {
	if f == nil {
		return
	}
	f.mu.Lock()
	if f.inFlight == 0 {
		f.idle = make(chan struct{})
	}
	f.inFlight++
	if addr.SessionID != "" {
		if f.sessions == nil {
			f.sessions = map[event.Address]*sessionSlot{}
		}
		held := f.sessions[addr]
		if held == nil {
			held = &sessionSlot{}
			f.sessions[addr] = held
		}
		if held.inFlight == 0 {
			held.idle = make(chan struct{})
		}
		held.inFlight++
	}
	f.mu.Unlock()
}

// LeaveSession records completion of one session-scoped commit unit and releases idle waiters.
func (f *Fence) LeaveSession(addr event.Address) {
	if f == nil {
		return
	}
	f.mu.Lock()
	f.inFlight--
	if f.inFlight <= 0 && f.idle != nil {
		close(f.idle)
		f.idle = nil
	}
	if addr.SessionID != "" {
		if held := f.sessions[addr]; held != nil {
			held.inFlight--
			if held.inFlight <= 0 {
				if held.idle != nil {
					close(held.idle)
					held.idle = nil
				}
				delete(f.sessions, addr)
			}
		}
	}
	f.mu.Unlock()
}

// AwaitSession blocks until all in-flight commit units on addr drain or ctx ends.
func (f *Fence) AwaitSession(ctx context.Context, addr event.Address) error {
	if f == nil {
		return nil
	}
	if addr.SessionID == "" {
		return f.Await(ctx)
	}
	for {
		f.mu.Lock()
		var idle chan struct{}
		if held := f.sessions[addr]; held != nil {
			idle = held.idle
		}
		f.mu.Unlock()
		if idle == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-idle:
		}
	}
}
