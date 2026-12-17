package lease

import (
	"cmp"
	"context"
	"log/slog"
	"time"
)

// The times of the lease. They are constants and not config keys, because an
// older release refuses a key it does not know, and that breaks a rollback.
const (
	// leaseTTL is how long Postgres keeps the lease after a renew.
	leaseTTL = 15 * time.Second
	// leaseStopAfter is how long a pod leads after it sent its last good
	// renew. It is shorter than leaseTTL, so the term of the old leader is
	// over before another pod can start.
	leaseStopAfter = 10 * time.Second
	// leaseRenewEvery is the time from one good renew to the next.
	leaseRenewEvery = 5 * time.Second
	// leaseTryEvery is the time between two tries to take the lease, and from
	// the send of a failed renew to the next try.
	leaseTryEvery = 2 * time.Second
	// leaseCallTimeout is the limit of one lease statement.
	leaseCallTimeout = 3 * time.Second
	// leaseWaitWarn is how long a wait for the lease is normal. After a crash the
	// old lease runs out much sooner. With several replicas a long wait is normal
	// too, so the warning must change before they are allowed.
	leaseWaitWarn = time.Minute
	// leaseReturnWarn is how long the work of a lost term may take to end. Its
	// context is cancelled, so it ends in seconds.
	leaseReturnWarn = time.Minute
)

// Store is the lease row.
type Store interface {
	AcquireLease(ctx context.Context, holder string, ttl time.Duration) (int64, bool, error)
	RenewLease(ctx context.Context, holder string, generation int64, ttl time.Duration) (bool, error)
	ReleaseLease(ctx context.Context, holder string, generation int64) error
}

// Elector takes part in the election of the one pod that leads.
type Elector struct {
	Store  Store
	Holder string
	Log    *slog.Logger

	// The tests set shorter times. Zero means the constant.
	ttl, stopAfter, renewEvery, tryEvery, callTimeout, waitWarn, returnWarn time.Duration

	// Only the goroutine of Run uses the fields below.

	// failing is true from a failed statement to the next good one.
	failing bool
	// waitFrom is when the lease was refused for the first time since this pod
	// last won it, zero when it was not. waitWarned says that the log has the
	// warning about this wait.
	waitFrom   time.Time
	waitWarned bool
}

// Run takes part in the election until ctx is done. While this pod leads, lead
// runs with a context that carries the term and is cancelled when the term or
// ctx ends. Run waits for lead before it tries again or returns, so lead never
// runs twice at once. Call Run only once at a time.
func (e *Elector) Run(ctx context.Context, lead func(ctx context.Context)) {
	for ctx.Err() == nil {
		if term, sentAt := e.acquire(ctx); term != nil {
			e.serve(ctx, term, sentAt, lead)
		}
		select {
		case <-ctx.Done():
		case <-time.After(cmp.Or(e.tryEvery, leaseTryEvery)):
		}
	}
}

// acquire tries once to take the lease. The term is nil when this pod did not
// get it.
func (e *Elector) acquire(ctx context.Context) (term *Term, sentAt time.Time) {
	call, cancel := e.callContext(ctx)
	defer cancel()
	sentAt = time.Now()
	generation, ok, err := e.Store.AcquireLease(call, e.Holder, cmp.Or(e.ttl, leaseTTL))
	e.note(err)
	if err != nil {
		return nil, sentAt
	}
	if !ok {
		e.noteRefused()
		return nil, sentAt
	}
	e.waitFrom, e.waitWarned = time.Time{}, false
	return NewTerm(e.Holder, generation, sentAt, cmp.Or(e.stopAfter, leaseStopAfter)), sentAt
}

// serve leads for one term, from a won lease until lead has returned and the
// lease is given back.
func (e *Elector) serve(ctx context.Context, term *Term, sentAt time.Time, lead func(ctx context.Context)) {
	// The answer to the acquire can come after the term is over, or after the
	// shutdown began. Then lead must not start, but the lease is ours and
	// would block the other pods until it runs out.
	if ctx.Err() == nil && term.Err() == nil {
		if lost := e.runTerm(ctx, term, sentAt, lead); lost {
			return
		}
	}
	// The term ends before the release: a goroutine that lead left behind
	// must be stopped before another pod can lead.
	term.End()
	call, cancel := e.callContext(ctx)
	defer cancel()
	if err := e.Store.ReleaseLease(call, term.Holder(), term.Generation()); err != nil {
		e.Log.Warn("couldn't release the lease; it will run out by itself", "generation", term.Generation(), "error", err)
	}
}

// runTerm runs lead and renews the lease until lead has returned. It returns
// true when the lease was lost, so there is nothing to release.
func (e *Elector) runTerm(ctx context.Context, term *Term, sentAt time.Time, lead func(ctx context.Context)) (lost bool) {
	leadCtx, cancel := context.WithCancel(With(ctx, term))
	defer cancel()
	// The store ends the term too, when its check finds that the lease is gone, and
	// so does the timer. This hook sees each of them. It logs before it cancels, so
	// the line comes before the one that this pod stopped.
	stop := term.afterEnd(func() {
		e.noteLost(term)
		cancel()
	})

	e.Log.Info("this pod leads", "generation", term.Generation())
	defer e.Log.Info("this pod stopped leading", "generation", term.Generation())

	// lead has its own goroutine, so a long pass never delays a renew.
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		// After this the term is ended on purpose (serve), and that is no loss.
		defer stop()
		lead(leadCtx)
	}()

	lost = e.renew(ctx, term, sentAt, returned)
	e.awaitReturn(term, returned)
	if ctx.Err() == nil && term.Err() == nil {
		e.Log.Warn("the leader's work ended by itself; giving the lease back", "generation", term.Generation())
	}
	return lost
}

// awaitReturn waits until lead has returned. Work that hangs after its term is
// lost keeps this pod from leading again, so the log gets one warning about it.
func (e *Elector) awaitReturn(term *Term, returned <-chan struct{}) {
	if term.Err() != nil {
		after := cmp.Or(e.returnWarn, leaseReturnWarn)
		timer := time.NewTimer(after)
		defer timer.Stop()
		select {
		case <-returned:
			return
		case <-timer.C:
		}
		e.Log.Warn("the work of the lost term has not ended, so this pod can't lead again: restart it if this goes on",
			"generation", term.Generation(), "waited", after)
	}
	<-returned
}

// renew keeps the lease until lead has returned or the term has ended. It does
// not stop when ctx is done: lead may still settle a step that is half done,
// and that needs a valid term. It returns true when the lease was lost.
func (e *Elector) renew(ctx context.Context, term *Term, sentAt time.Time, returned <-chan struct{}) (lost bool) {
	wait := cmp.Or(e.renewEvery, leaseRenewEvery)
	for {
		// The wait counts from the send. A renew that hangs until its time limit
		// would otherwise leave no time for another try before the term ends.
		timer := time.NewTimer(time.Until(sentAt.Add(wait)))
		select {
		case <-returned:
			timer.Stop()
			return false
		case <-term.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
		// After a renew that hung, the wait is over at once, and select picks
		// at random when lead has returned too. One more renew could hang again
		// and delay the release.
		select {
		case <-returned:
			return false
		default:
		}
		// After a pause of the machine the deadline can be over with Done still
		// open. A renew could then succeed for a term that is dead.
		if term.Err() != nil {
			return false
		}

		sentAt = time.Now()
		ok, err := e.renewOnce(ctx, term)
		e.note(err)
		switch {
		case err != nil:
			wait = cmp.Or(e.tryEvery, leaseTryEvery)
		case !ok:
			term.End()
			return true
		default:
			term.Renewed(sentAt)
			wait = cmp.Or(e.renewEvery, leaseRenewEvery)
		}
	}
}

func (e *Elector) renewOnce(ctx context.Context, term *Term) (bool, error) {
	call, cancel := e.callContext(ctx)
	defer cancel()
	return e.Store.RenewLease(call, term.Holder(), term.Generation(), cmp.Or(e.ttl, leaseTTL))
}

// callContext is the context of one lease statement. It goes on in a shutdown:
// the lease is still needed then, and an acquire that is cut off could win the
// lease with nobody knowing. It has no term, because the store refuses every
// statement under an ended one.
func (e *Elector) callContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(Without(ctx)), cmp.Or(e.callTimeout, leaseCallTimeout))
}

// note logs the first error of a row of failures, and the end of the row. A
// database that is down would otherwise fill the log with a line every 2 s.
func (e *Elector) note(err error) {
	switch {
	case err != nil && !e.failing:
		e.Log.Warn("couldn't take or renew the lease; will try again", "error", err)
	case err == nil && e.failing:
		e.Log.Info("the lease works again")
	}
	e.failing = err != nil
}

// noteLost logs that term ended while lead still ran.
func (e *Elector) noteLost(term *Term) {
	why := "it ran out in Postgres, or another pod took it"
	if term.deadlinePassed() {
		why = "no renew came through in time"
	}
	e.Log.Warn("the lease is lost: "+why, "generation", term.Generation())
}

// noteRefused logs that this pod waits for the lease: once when the wait begins,
// and once more when it is too long. A pod with no lease starts no review, and
// nothing else in its log says why. A failed try does not end the wait.
func (e *Elector) noteRefused() {
	if e.waitFrom.IsZero() {
		e.waitFrom = time.Now()
		e.Log.Info("the lease is not free; waiting for it")
		return
	}
	waited := time.Since(e.waitFrom)
	if e.waitWarned || waited <= cmp.Or(e.waitWarn, leaseWaitWarn) {
		return
	}
	e.waitWarned = true
	e.Log.Warn("still waiting for the lease, so this pod starts no review: look for another pod that leads, "+
		"and check the row in engine_lease and the clock of Postgres", "waited", waited.Round(time.Second))
}
