// Package lease holds the term of a leader: one period of leadership. A term
// travels in the context of everything the leader does, so that once the term
// has ended, no new request leaves and a request under way is cancelled.
package lease

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ErrNotLeader is the error of everything that was stopped because the term ended.
var ErrNotLeader = errors.New("this pod is not the leader any more")

// Term is one period of leadership. It ends when End is called or when its
// deadline passes. An ended term never becomes valid again.
type Term struct {
	holder     string
	generation int64
	life       time.Duration

	mu    sync.Mutex
	done  chan struct{}
	ended bool
	// The deadline is kept twice. The monotonic one is safe against a wall
	// clock that jumps back; the wall one is safe against a pause of the
	// process or the machine, which the monotonic clock may not count.
	deadline time.Time
	wall     time.Time
	timer    *time.Timer
	hooks    map[uint64]func()
	nextHook uint64
}

// NewTerm starts a term. The deadline is sentAt+life: the time counts from the
// moment the renew was sent, not from the moment its answer came.
func NewTerm(holder string, generation int64, sentAt time.Time, life time.Duration) *Term {
	t := &Term{
		holder:     holder,
		generation: generation,
		life:       life,
		done:       make(chan struct{}),
		hooks:      map[uint64]func(){},
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.setDeadlineLocked(sentAt)
	return t
}

// Holder is the name of the pod that won the lease. The store compares it as
// well as the generation, because a failover to a standby database can roll
// the generation back.
func (t *Term) Holder() string { return t.holder }

// Generation is the number of the lease this term was won with.
func (t *Term) Generation() int64 { return t.generation }

// Renewed moves the deadline to sentAt+life. It does nothing on an ended term.
func (t *Term) Renewed(sentAt time.Time) {
	t.mu.Lock()
	if t.ended {
		t.mu.Unlock()
		return
	}
	// A deadline that already passed is the end, even if the timer has not
	// fired yet. A late renew must not bring the term back.
	if t.expiredLocked() {
		hooks := t.endLocked()
		t.mu.Unlock()
		runAll(hooks)
		return
	}
	t.setDeadlineLocked(sentAt)
	t.mu.Unlock()
}

// End ends the term for good. It is safe to call twice.
func (t *Term) End() {
	t.mu.Lock()
	hooks := t.endLocked()
	t.mu.Unlock()
	runAll(hooks)
}

// Done is closed when the term has ended.
func (t *Term) Done() <-chan struct{} { return t.done }

// Err is ErrNotLeader once the term has ended or its deadline has passed.
// A passed deadline ends the term, so the answer never changes back.
func (t *Term) Err() error {
	t.mu.Lock()
	if !t.ended && !t.expiredLocked() {
		t.mu.Unlock()
		return nil
	}
	hooks := t.endLocked()
	t.mu.Unlock()
	runAll(hooks)
	return ErrNotLeader
}

// setDeadlineLocked moves the deadline and the timer. The timer ends the term
// with nobody asking, so Done closes on time.
func (t *Term) setDeadlineLocked(sentAt time.Time) {
	t.deadline = sentAt.Add(t.life)
	t.wall = t.deadline.Round(0)
	wait := time.Until(t.deadline)
	if t.timer == nil {
		t.timer = time.AfterFunc(wait, t.fire)
		return
	}
	t.timer.Reset(wait)
}

// fire runs when a timer goes off. It looks at the deadline as it is now, not
// at the one the timer was set for: a renew that came in between must win.
func (t *Term) fire() {
	t.mu.Lock()
	if t.ended || !t.expiredLocked() {
		t.mu.Unlock()
		return
	}
	hooks := t.endLocked()
	t.mu.Unlock()
	runAll(hooks)
}

// deadlinePassed says whether the time of the term is over. A term can end before.
func (t *Term) deadlinePassed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.expiredLocked()
}

func (t *Term) expiredLocked() bool {
	now := time.Now()
	return !now.Before(t.deadline) || !now.Round(0).Before(t.wall)
}

// endLocked marks the term as ended and returns the hooks to run after the
// lock is released, because a hook may call back into the term.
func (t *Term) endLocked() []func() {
	if t.ended {
		return nil
	}
	t.ended = true
	close(t.done)
	if t.timer != nil {
		t.timer.Stop()
	}
	hooks := make([]func(), 0, len(t.hooks))
	for _, f := range t.hooks {
		hooks = append(hooks, f)
	}
	t.hooks = nil
	return hooks
}

// afterEnd runs f once, when the term ends, in the goroutine that ends it. If
// the term already ended, f runs at once. The returned stop removes f. It is
// the same idea as context.AfterFunc, but it starts no goroutine of its own,
// so a request that finishes in time leaks nothing.
func (t *Term) afterEnd(f func()) (stop func()) {
	t.mu.Lock()
	if t.ended {
		t.mu.Unlock()
		f()
		return func() {}
	}
	id := t.nextHook
	t.nextHook++
	t.hooks[id] = f
	t.mu.Unlock()
	return func() {
		t.mu.Lock()
		if t.hooks != nil {
			delete(t.hooks, id)
		}
		t.mu.Unlock()
	}
}

func runAll(hooks []func()) {
	for _, f := range hooks {
		f()
	}
}

type termKey struct{}

// With puts the term in the context.
func With(ctx context.Context, t *Term) context.Context {
	return context.WithValue(ctx, termKey{}, t)
}

// From is the term of the context, or nil when there is none.
func From(ctx context.Context) *Term {
	t, _ := ctx.Value(termKey{}).(*Term)
	return t
}

// Without hides the term. Use it only for a request that must go on after the
// term has ended, such as the revoke of a token that nobody else knows. A write to
// the store does not belong under it: with no term the store does not check the
// lease, so it would write next to another leader.
func Without(ctx context.Context) context.Context {
	return With(ctx, nil)
}

// Check is nil when the context has no term, else the answer of the term.
func Check(ctx context.Context) error {
	t := From(ctx)
	if t == nil {
		return nil
	}
	return t.Err()
}
