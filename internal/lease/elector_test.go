package lease

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// patience is how long a test waits for something that must happen. It is far
// more than needed, because the machines that run the tests can be very slow.
const patience = 30 * time.Second

var errDown = errors.New("the database is down")

// fakeStore is the lease row in memory. It keeps the rules of the real one and
// a list of everything that happened, in order.
type fakeStore struct {
	t *testing.T

	mu         sync.Mutex
	holder     string
	generation int64
	expires    time.Time
	ttl        time.Duration
	limit      time.Duration // the time the last statement got
	events     []string
	changed    chan struct{}

	// Each runs before its statement, when it is set. An error is the answer.
	onAcquire, onRenew, onRelease func(ctx context.Context) error
}

func newFakeStore(t *testing.T) *fakeStore {
	return &fakeStore{t: t, changed: make(chan struct{})}
}

func (f *fakeStore) noteLocked(format string, args ...any) {
	f.events = append(f.events, fmt.Sprintf(format, args...))
	close(f.changed)
	f.changed = make(chan struct{})
}

func (f *fakeStore) note(format string, args ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.noteLocked(format, args...)
}

func (f *fakeStore) list() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.events)
}

func (f *fakeStore) count(event string) int {
	return countOf(f.list(), event)
}

func countOf(events []string, event string) int {
	n := 0
	for _, e := range events {
		if e == event {
			n++
		}
	}
	return n
}

// wait returns when the event has happened n times. Only the goroutine of the
// test may call it.
func (f *fakeStore) wait(event string, n int) {
	f.t.Helper()
	if !f.reach(event, n) {
		f.t.FailNow()
	}
}

// reach is wait for any goroutine, such as the one of lead. It returns false
// when the event did not happen n times.
func (f *fakeStore) reach(event string, n int) bool {
	f.t.Helper()
	limit := time.After(patience)
	for {
		f.mu.Lock()
		got, changed := countOf(f.events, event), f.changed
		f.mu.Unlock()
		if got >= n {
			return true
		}
		select {
		case <-changed:
		case <-limit:
			f.t.Errorf("%q happened %d times, want %d", event, got, n)
			return false
		}
	}
}

// begin checks what every lease statement needs from its context.
func (f *fakeStore) begin(ctx context.Context, name string, hook func(context.Context) error) error {
	if From(ctx) != nil {
		f.t.Errorf("%s: the context has a term", name)
	}
	if err := ctx.Err(); err != nil {
		f.t.Errorf("%s: the context is done before the statement: %v", name, err)
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		f.t.Errorf("%s: the statement has no time limit", name)
	}
	f.mu.Lock()
	f.limit = time.Until(deadline)
	f.mu.Unlock()
	if hook == nil {
		return nil
	}
	return hook(ctx)
}

func (f *fakeStore) AcquireLease(ctx context.Context, holder string, ttl time.Duration) (int64, bool, error) {
	f.note("acquire")
	if err := f.begin(ctx, "acquire", f.onAcquire); err != nil {
		f.note("acquire failed")
		return 0, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ttl = ttl
	if time.Now().Before(f.expires) {
		f.noteLocked("acquire refused")
		return 0, false, nil
	}
	f.holder, f.expires = holder, time.Now().Add(ttl)
	f.generation++
	f.noteLocked("won %d", f.generation)
	return f.generation, true, nil
}

func (f *fakeStore) RenewLease(ctx context.Context, holder string, generation int64, ttl time.Duration) (bool, error) {
	if err := f.begin(ctx, "renew", f.onRenew); err != nil {
		f.note("renew %d failed", generation)
		return false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.holder != holder || f.generation != generation || !time.Now().Before(f.expires) {
		f.noteLocked("renew %d refused", generation)
		return false, nil
	}
	f.expires = time.Now().Add(ttl)
	f.noteLocked("renew %d", generation)
	return true, nil
}

func (f *fakeStore) ReleaseLease(ctx context.Context, holder string, generation int64) error {
	f.note("release %d", generation)
	if err := f.begin(ctx, "release", f.onRelease); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.holder == holder && f.generation == generation {
		f.expires = time.Now()
	}
	return nil
}

// steal gives the lease to another pod that is gone at once, so the old leader
// loses it and can win it again.
func (f *fakeStore) steal() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.holder, f.expires = "other", time.Now()
	f.generation++
	f.noteLocked("stolen")
}

// logBuffer is a log that a test can read while the elector writes to it.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logBuffer) count(text string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Count(l.buf.String(), text)
}

// newElector makes an elector that acts every few ms, with a lease so long
// that a slow machine does not lose it.
func newElector(f *fakeStore) (*Elector, *logBuffer) {
	logs := &logBuffer{}
	return &Elector{
		Store:       f,
		Holder:      "me",
		Log:         slog.New(slog.NewTextHandler(logs, nil)),
		ttl:         10 * time.Minute,
		stopAfter:   5 * time.Minute,
		renewEvery:  2 * time.Millisecond,
		tryEvery:    2 * time.Millisecond,
		callTimeout: time.Minute,
		waitWarn:    time.Hour,
		returnWarn:  time.Hour,
	}, logs
}

// start runs the elector until stop is called, and stop waits for Run. The
// events "lead N" and "left N" are the start and the end of lead.
func start(t *testing.T, f *fakeStore, e *Elector, ctx context.Context, lead func(ctx context.Context)) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	returned := make(chan struct{})
	var leading atomic.Int32
	go func() {
		defer close(returned)
		e.Run(ctx, func(ctx context.Context) {
			if leading.Add(1) != 1 {
				t.Error("lead runs twice at once")
			}
			generation := From(ctx).Generation()
			f.note("lead %d", generation)
			lead(ctx)
			f.note("left %d", generation)
			leading.Add(-1)
		})
	}()
	stop = func() {
		t.Helper()
		cancel()
		receive(t, returned, "Run did not return")
	}
	t.Cleanup(stop)
	return stop
}

// receive waits until c is closed.
func receive(t *testing.T, c <-chan struct{}, problem string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(patience):
		t.Fatal(problem)
	}
}

func untilDone(ctx context.Context) { <-ctx.Done() }

func deadlineOf(t *Term) time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.deadline
}

// shorten ends the term in a few ms when no good renew comes. The tests use it
// and not a short stopAfter: with that, a slow machine could be too late to
// start lead at all.
func shorten(t *Term) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.life = 10 * time.Millisecond
	t.setDeadlineLocked(time.Now())
}

// keepsRenewing checks, from inside lead, that renews go on and move the
// deadline of the term.
func (f *fakeStore) keepsRenewing(term *Term) {
	f.t.Helper()
	before := deadlineOf(term)
	event := fmt.Sprintf("renew %d", term.Generation())
	if !f.reach(event, f.count(event)+5) {
		return
	}
	if err := term.Err(); err != nil {
		f.t.Errorf("the term ended while renews work: %v", err)
	}
	if !deadlineOf(term).After(before) {
		f.t.Error("the renews did not move the deadline")
	}
}

// soonAfter passes when one of the gaps is shorter than limit. An elector that
// waits too long has no such gap at all, and a slow machine makes only some of
// them long.
func soonAfter(t *testing.T, gaps <-chan time.Duration, limit time.Duration) {
	t.Helper()
	for range 5 {
		select {
		case gap := <-gaps:
			if gap < limit {
				return
			}
		case <-time.After(patience):
			t.Fatal("no more renews")
		}
	}
	t.Fatalf("5 times the next renew came %v or more after the failed one", limit)
}

func TestElectorLeadsAndStepsDown(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, logs := newElector(f)
	stop := start(t, f, e, context.Background(), func(ctx context.Context) {
		if err := Check(ctx); err != nil {
			t.Errorf("a new leader: %v", err)
		}
		if h := From(ctx).Holder(); h != "me" {
			t.Errorf("holder: %q", h)
		}
		<-ctx.Done()
		if From(ctx).Generation() == 1 && !errors.Is(Check(ctx), ErrNotLeader) {
			t.Error("the lease is lost, but the term goes on")
		}
	})
	f.wait("renew 1", 2)
	f.steal()
	f.wait("lead 3", 1) // 2 is the other pod
	stop()

	if f.count("renew 1 refused") != 1 {
		t.Fatalf("a lost lease was renewed again: %v", f.list())
	}
	if f.count("release 1") != 0 {
		t.Fatal("a lost lease was released")
	}
	for _, text := range []string{
		`level=INFO msg="this pod leads" generation=1`,
		`level=INFO msg="this pod stopped leading" generation=1`,
		`level=INFO msg="this pod leads" generation=3`,
		`level=INFO msg="this pod stopped leading" generation=3`,
		`level=WARN msg="the lease is lost: it ran out in Postgres, or another pod took it" generation=1`,
	} {
		if logs.count(text) != 1 {
			t.Errorf("the log has %q %d times, want 1", text, logs.count(text))
		}
	}
	if logs.count("level=WARN") != 1 {
		t.Error("a warning that is not about the lost lease")
	}
}

func TestElectorNeverLeadsTwiceAtOnce(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, _ := newElector(f)
	stopped, finish := make(chan struct{}), make(chan struct{})
	start(t, f, e, context.Background(), func(ctx context.Context) {
		<-ctx.Done()
		if From(ctx).Generation() == 1 {
			close(stopped)
			<-finish
		}
	})
	f.wait("renew 1", 1)
	f.steal()
	receive(t, stopped, "lead was not stopped")
	// The lease is free. Many tries would fit in this time.
	time.Sleep(50 * e.tryEvery)
	if n := f.count("acquire"); n != 1 {
		t.Errorf("%d acquires while lead still runs, want only the first", n)
	}
	close(finish)
	f.wait("lead 3", 1)
}

// One pass of lead can be longer than the lease. It must not stop the renews.
func TestElectorKeepsALongPass(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, _ := newElector(f)
	passed := make(chan struct{})
	start(t, f, e, context.Background(), func(ctx context.Context) {
		if From(ctx).Generation() != 1 {
			return
		}
		defer close(passed)
		f.keepsRenewing(From(ctx))
		if err := ctx.Err(); err != nil {
			t.Errorf("lead was cancelled in a long pass: %v", err)
		}
	})
	receive(t, passed, "lead did not finish its pass")
}

func TestElectorRidesOutAShortOutage(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, logs := newElector(f)
	var renews atomic.Int32
	f.onRenew = func(context.Context) error {
		if renews.Add(1) == 2 {
			return errDown
		}
		return nil
	}
	led := make(chan context.Context, 1)
	stop := start(t, f, e, context.Background(), func(ctx context.Context) {
		led <- ctx
		<-ctx.Done()
	})
	f.wait("renew 1", 5)
	if ctx := <-led; ctx.Err() != nil || Check(ctx) != nil {
		t.Errorf("one failed renew ended the term: %v, %v", ctx.Err(), Check(ctx))
	}
	stop()
	if f.count("renew 1 failed") != 1 || f.count("lead 1") != 1 || f.count("acquire") != 1 {
		t.Fatalf("not the same term: %v", f.list())
	}
	if logs.count("level=WARN") != 1 || logs.count("the lease works again") != 1 {
		t.Fatalf("want one warning and one all-clear, got %d and %d", logs.count("level=WARN"), logs.count("the lease works again"))
	}
}

// The next try after a failed renew comes after tryEvery, not after renewEvery.
func TestElectorTriesAFailedRenewAgainSoon(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, _ := newElector(f)
	e.renewEvery = 3 * time.Second
	gaps := make(chan time.Duration, 5)
	var last time.Time
	f.onRenew = func(context.Context) error {
		if !last.IsZero() {
			select {
			case gaps <- time.Since(last):
			default:
			}
		}
		last = time.Now()
		return errDown
	}
	start(t, f, e, context.Background(), untilDone)
	soonAfter(t, gaps, e.renewEvery)
}

// A renew that hangs uses its whole time limit. The wait for the next try
// counts from the send, so it is over by then. Counted from the answer, every
// next try would come a whole tryEvery later, when the term may be over.
func TestElectorTriesAgainAfterARenewThatHangs(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, _ := newElector(f)
	e.callTimeout, e.tryEvery = 3*time.Second, 3*time.Second
	gaps, enough := make(chan time.Duration, 5), make(chan struct{})
	var answered time.Time
	f.onRenew = func(ctx context.Context) error {
		if !answered.IsZero() {
			select {
			case gaps <- time.Since(answered):
			default:
			}
		}
		select {
		case <-ctx.Done():
		case <-enough:
		}
		answered = time.Now()
		return errDown
	}
	start(t, f, e, context.Background(), untilDone)
	defer close(enough)
	soonAfter(t, gaps, e.tryEvery)
}

// The wait after a renew that hung is over at once, so the timer and the end of
// lead are both there. select picks one at random, so the test tries often.
func TestElectorSendsNoRenewAfterLeadReturned(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, _ := newElector(f)
	e.tryEvery = time.Nanosecond
	for range 100 {
		returned := make(chan struct{})
		renews := 0
		f.onRenew = func(context.Context) error {
			if renews++; renews == 1 {
				close(returned) // lead returns while the renew hangs
			}
			return errDown
		}
		term := NewTerm("me", 1, time.Now(), time.Hour)
		if lost := e.renew(context.Background(), term, time.Now(), returned); lost {
			t.Fatal("a failed renew counts as a lost lease")
		}
		term.End()
		if renews != 1 {
			t.Fatalf("%d renews after lead returned", renews-1)
		}
	}
}

// Failed renews do not end the term early, and they do not make it longer.
func TestElectorStopsInALongOutage(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, _ := newElector(f)
	f.onRenew = func(context.Context) error { return errDown }
	// The acquire is sent between these two.
	started, asked := time.Now(), time.Time{}
	f.onAcquire = func(context.Context) error {
		if asked.IsZero() {
			asked = time.Now()
		}
		return nil
	}
	stop := start(t, f, e, context.Background(), func(ctx context.Context) {
		if term := From(ctx); term.Generation() == 1 {
			before := deadlineOf(term)
			if before.Before(started.Add(e.stopAfter)) || before.After(asked.Add(e.stopAfter)) {
				t.Errorf("the term ends %v after the start, want %v after the send", before.Sub(started), e.stopAfter)
			}
			f.reach("renew 1 failed", f.count("renew 1 failed")+3)
			if err := term.Err(); err != nil {
				t.Errorf("the term ended before its time was over: %v", err)
			}
			if !deadlineOf(term).Equal(before) {
				t.Error("a failed renew moved the deadline")
			}
			shorten(term)
			<-ctx.Done()
			if !errors.Is(Check(ctx), ErrNotLeader) {
				t.Error("lead was cancelled, but the term goes on")
			}
		}
		<-ctx.Done()
	})
	// The database may be back for the release, so the pod tries it.
	f.wait("release 1", 1)
	stop()
	if f.count("release 1") != 1 {
		t.Fatalf("release 1 happened %d times, want 1", f.count("release 1"))
	}
}

// The end of the term must not wait for the answer to a renew, and an answer
// that comes after the end must not bring the term back.
func TestElectorStopsWhileARenewHangs(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, _ := newElector(f)
	hangs, stopped := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.onRenew = func(context.Context) error {
		once.Do(func() { close(hangs) })
		select {
		case <-stopped:
		case <-time.After(patience):
			t.Error("lead goes on while the renew hangs")
		}
		return nil
	}
	stop := start(t, f, e, context.Background(), func(ctx context.Context) {
		if term := From(ctx); term.Generation() == 1 {
			<-hangs
			shorten(term)
			<-ctx.Done()
			close(stopped)
		}
		<-ctx.Done()
	})
	f.wait("release 1", 1)
	stop()
	if f.count("renew 1") != 1 || f.count("release 1") != 1 {
		t.Fatalf("want the late renew and one release: %v", f.list())
	}
}

// The answer to a renew comes late. The new deadline counts from the send.
func TestElectorCountsARenewFromTheSend(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, _ := newElector(f)
	var acquired, sent time.Time
	f.onAcquire = func(context.Context) error {
		if acquired.IsZero() {
			acquired = time.Now()
		}
		return nil
	}
	f.onRenew = func(context.Context) error {
		if !sent.IsZero() {
			return errDown // only the first renew counts
		}
		sent = time.Now()
		time.Sleep(50 * time.Millisecond)
		return nil
	}
	led := make(chan *Term, 1)
	stop := start(t, f, e, context.Background(), func(ctx context.Context) {
		led <- From(ctx)
		<-ctx.Done()
	})
	f.wait("renew 1 failed", 1)
	stop()
	deadline := deadlineOf(<-led)
	if !deadline.After(acquired.Add(e.stopAfter)) {
		t.Error("the renew did not move the deadline")
	}
	if late := deadline.Sub(sent.Add(e.stopAfter)); late > 0 {
		t.Errorf("the deadline is %v too late: it does not count from the send", late)
	}
}

// After a pause of the machine only the wall clock shows that the term is over,
// and no timer has fired. The pod must step down, not renew.
func TestElectorStepsDownAfterAPause(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, _ := newElector(f)
	led := make(chan *Term, 1)
	paused := false
	// The pause comes in the first renew, so it is always before the next one.
	f.onRenew = func(context.Context) error {
		if paused {
			return nil
		}
		paused = true
		term := <-led
		term.mu.Lock()
		defer term.mu.Unlock()
		term.wall = time.Now().Round(0).Add(-time.Second)
		return errDown
	}
	start(t, f, e, context.Background(), func(ctx context.Context) {
		if From(ctx).Generation() == 1 {
			led <- From(ctx)
		}
		<-ctx.Done()
	})
	f.wait("release 1", 1)
	if f.count("renew 1") != 0 || f.count("renew 1 failed") != 1 {
		t.Fatalf("a renew went out after the pause: %v", f.list())
	}
}

func TestElectorRenewsWhileItShutsDown(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, logs := newElector(f)
	var term *Term
	f.onRelease = func(context.Context) error {
		if !errors.Is(term.Err(), ErrNotLeader) {
			t.Error("the lease is released before the term ended")
		}
		return nil
	}
	stop := start(t, f, e, context.Background(), func(ctx context.Context) {
		term = From(ctx)
		<-ctx.Done()
		f.keepsRenewing(term)
	})
	f.wait("lead 1", 1)
	stop()

	events := f.list()
	if countOf(events, "release 1") != 1 || countOf(events, "acquire") != 1 {
		t.Fatalf("want one release and no new acquire: %v", events)
	}
	if slices.Index(events, "release 1") < slices.Index(events, "left 1") {
		t.Fatalf("the lease is released before lead returned: %v", events)
	}
	if logs.count("level=WARN") != 0 {
		t.Error("a clean shutdown logged a warning")
	}
}

// lead returns by itself: the pod gives the lease back and takes part again.
func TestElectorGoesOnWhenLeadReturns(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, logs := newElector(f)
	var first *Term
	f.onRelease = func(context.Context) error {
		if !errors.Is(first.Err(), ErrNotLeader) {
			t.Error("the lease is released before the term ended")
		}
		return nil
	}
	left := make(chan context.Context, 1)
	stop := start(t, f, e, context.Background(), func(ctx context.Context) {
		if From(ctx).Generation() == 1 {
			first = From(ctx)
			left <- ctx
			return
		}
		<-ctx.Done()
	})
	f.wait("lead 2", 1)
	// A goroutine that lead left behind has this context.
	if ctx := <-left; ctx.Err() == nil {
		t.Error("the context of the old term is not cancelled")
	}
	stop()
	if f.count("release 1") != 1 || f.count("release 2") != 1 {
		t.Fatalf("want one release for each term: %v", f.list())
	}
	if logs.count("level=WARN") != 1 {
		t.Fatalf("%d warnings, want 1 for the first term only", logs.count("level=WARN"))
	}
}

// Without the wait, a lead that always returns would turn into a busy loop.
func TestElectorWaitsAfterLeadReturned(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, _ := newElector(f)
	e.tryEvery = time.Hour
	stop := start(t, f, e, context.Background(), func(context.Context) {})
	f.wait("release 1", 1)
	time.Sleep(50 * time.Millisecond)
	stop()
	if n := f.count("acquire"); n != 1 {
		t.Fatalf("%d acquires, want 1", n)
	}
}

func TestElectorGoesOnAfterAFailedRelease(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, logs := newElector(f)
	// The release fails, and then the lease runs out by itself.
	f.onRelease = func(context.Context) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.expires = time.Now()
		return errDown
	}
	start(t, f, e, context.Background(), func(context.Context) {})
	f.wait("lead 2", 1)
	if n := f.count("release 1"); n != 1 {
		t.Fatalf("release 1 happened %d times, want 1", n)
	}
	if logs.count("couldn't release the lease") == 0 {
		t.Fatal("the failed release is not in the log")
	}
}

// The answer to the acquire comes when the term it starts is already over.
func TestElectorDoesNotLeadOnALateAcquire(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, _ := newElector(f)
	e.stopAfter = 200 * time.Millisecond
	var acquires atomic.Int32
	f.onAcquire = func(context.Context) error {
		if acquires.Add(1) == 1 {
			time.Sleep(e.stopAfter + 10*time.Millisecond)
		}
		return nil
	}
	start(t, f, e, context.Background(), untilDone)
	f.wait("release 1", 1)
	if f.count("won 1") != 1 || f.count("lead 1") != 0 {
		t.Fatalf("lead started in a term that was over: %v", f.list())
	}
}

// The lease is won, but the pod began to shut down while it waited for the
// answer. The statement is not cut, so the pod knows what to give back.
func TestElectorGivesBackALeaseWonInAShutdown(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, _ := newElector(f)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.onAcquire = func(call context.Context) error {
		cancel()
		return call.Err()
	}
	stop := start(t, f, e, ctx, untilDone)
	f.wait("release 1", 1)
	stop()
	if f.count("lead 1") != 0 || f.count("acquire") != 1 {
		t.Fatalf("a pod that shuts down leads: %v", f.list())
	}
}

func TestElectorShutdownEndsTheWait(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	f.holder, f.expires = "other", time.Now().Add(time.Hour)
	e, _ := newElector(f)
	e.tryEvery = time.Hour
	stop := start(t, f, e, context.Background(), untilDone)
	f.wait("acquire refused", 1)
	stop()
	if n := f.count("acquire"); n != 1 {
		t.Fatalf("%d acquires, want 1: a pod that shuts down must not try", n)
	}
}

func TestElectorNeverAcquiresWhenDone(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, _ := newElector(f)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start(t, f, e, ctx, untilDone)()
	if events := f.list(); len(events) != 0 {
		t.Fatalf("a pod that shuts down did %v", events)
	}
}

// The store refuses every statement under an ended term, so a term in the
// context of Run must not reach it. fakeStore checks that.
func TestElectorHidesATermFromTheStore(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, _ := newElector(f)
	old := NewTerm("old", 99, time.Now(), time.Hour)
	old.End()
	stop := start(t, f, e, With(context.Background(), old), untilDone)
	f.wait("renew 1", 1)
	stop()
	if f.count("release 1") != 1 {
		t.Fatal("the lease is not released")
	}
}

func TestElectorLogsAnOutageOnce(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	f.holder, f.expires = "other", time.Now().Add(time.Hour)
	e, logs := newElector(f)
	var down atomic.Bool
	down.Store(true)
	f.onAcquire = func(context.Context) error {
		if down.Load() {
			return errDown
		}
		return nil
	}
	stop := start(t, f, e, context.Background(), untilDone)
	f.wait("acquire failed", 10)
	down.Store(false)
	f.wait("acquire refused", 10)
	down.Store(true)
	f.wait("acquire failed", f.count("acquire failed")+10)
	stop()
	if n := logs.count("level=WARN"); n != 2 {
		t.Errorf("%d warnings for 2 outages", n)
	}
	if n := logs.count("the lease works again"); n != 1 {
		t.Errorf("%d all-clears for 1 outage that ended", n)
	}
}

// Each lost lease has one line in the log that says how it was lost, whoever finds
// it first. A normal stop has none.
func TestElectorLogsALostLeaseOnce(t *testing.T) {
	t.Parallel()
	const (
		gone = `level=WARN msg="the lease is lost: it ran out in Postgres, or another pod took it" generation=1`
		late = `level=WARN msg="the lease is lost: no renew came through in time" generation=1`
	)
	for name, tc := range map[string]struct {
		// lose runs in the first term, in lead.
		lose func(f *fakeStore, ctx context.Context)
		down bool // no renew works
		want string
	}{
		"a renew finds it":       {func(f *fakeStore, _ context.Context) { f.steal() }, false, gone},
		"the store finds it":     {func(_ *fakeStore, ctx context.Context) { From(ctx).End() }, false, gone},
		"the deadline passed":    {func(_ *fakeStore, ctx context.Context) { shorten(From(ctx)) }, true, late},
		"pergent.sh stops":       {nil, false, ""},
		"lead returns by itself": {func(*fakeStore, context.Context) {}, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeStore(t)
			e, logs := newElector(f)
			if tc.down {
				f.onRenew = func(context.Context) error { return errDown }
			}
			stop := start(t, f, e, context.Background(), func(ctx context.Context) {
				if From(ctx).Generation() == 1 && tc.lose != nil {
					tc.lose(f, ctx)
					if tc.want == "" {
						return
					}
				}
				<-ctx.Done()
			})
			if tc.lose == nil {
				f.wait("renew 1", 1)
			} else {
				f.wait("left 1", 1)
			}
			stop()
			total := 0
			if tc.want != "" {
				total = 1
				if n := logs.count(tc.want); n != 1 {
					t.Errorf("the log has %q %d times, want 1", tc.want, n)
				}
			}
			if n := logs.count("the lease is lost"); n != total {
				t.Errorf("%d lines about a lost lease, want %d", n, total)
			}
		})
	}
}

// The work of a lost term that does not return blocks this pod for ever, and no
// other line of the log says so. One that returns in time gives no warning.
func TestElectorWarnsOfWorkThatDoesNotReturn(t *testing.T) {
	t.Parallel()
	const stuck = `level=WARN msg="the work of the lost term has not ended`
	for name, tc := range map[string]struct {
		after time.Duration
		want  int
	}{
		"it hangs":        {time.Millisecond, 1},
		"it ends in time": {time.Hour, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeStore(t)
			e, logs := newElector(f)
			e.returnWarn = tc.after
			finish := make(chan struct{})
			stop := start(t, f, e, context.Background(), func(ctx context.Context) {
				<-ctx.Done()
				if From(ctx).Generation() == 1 {
					<-finish
				}
			})
			f.wait("renew 1", 1)
			if n := logs.count(stuck); n != 0 {
				t.Errorf("%d warnings while this pod leads, want none", n)
			}
			f.steal()
			for limit := time.Now().Add(patience); logs.count(stuck) < tc.want; time.Sleep(time.Millisecond) {
				if time.Now().After(limit) {
					t.Error("no warning")
					break
				}
			}
			// Many more warnings would fit in this time.
			time.Sleep(20 * time.Millisecond)
			close(finish)
			f.wait("lead 3", 1) // the pod goes on as before
			stop()
			if n := logs.count(stuck); n != tc.want {
				t.Errorf("%d warnings, want %d", n, tc.want)
			}
		})
	}
}

// What the log says about a wait for the lease, and how often.
const (
	waitBegins  = `level=INFO msg="the lease is not free; waiting for it"`
	waitTooLong = `level=WARN msg="still waiting for the lease`
)

func TestElectorLogsAWaitOnce(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	f.holder, f.expires = "other", time.Now().Add(time.Hour)
	e, logs := newElector(f)
	// A failed try does not end the wait, so no second line follows it.
	tries := 0
	f.onAcquire = func(context.Context) error {
		if tries++; tries == 5 {
			return errDown
		}
		return nil
	}
	stop := start(t, f, e, context.Background(), untilDone)
	f.wait("acquire refused", 20)
	stop()
	if f.count("acquire failed") != 1 {
		t.Fatalf("no try failed, so the test proves less: %v", f.list())
	}
	if n := logs.count(waitBegins); n != 1 {
		t.Errorf("%d lines for the start of one wait, want 1", n)
	}
	if n := logs.count(waitTooLong); n != 0 {
		t.Errorf("%d warnings about a wait that is not too long", n)
	}
}

// Each wait that is too long gives one warning. A won lease ends the wait, so the
// next one is logged again.
func TestElectorWarnsOfALongWait(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	f.holder, f.expires = "other", time.Now().Add(time.Hour)
	e, logs := newElector(f)
	e.waitWarn = time.Nanosecond // every try after the first is too late
	stop := start(t, f, e, context.Background(), untilDone)
	f.wait("acquire refused", 10)
	if b, w := logs.count(waitBegins), logs.count(waitTooLong); b != 1 || w != 1 {
		t.Errorf("first wait: %d lines for its start and %d warnings, want 1 and 1", b, w)
	}

	f.mu.Lock()
	f.expires = time.Now()
	f.mu.Unlock()
	f.wait("lead 1", 1)
	f.mu.Lock()
	f.holder, f.expires = "other", time.Now().Add(time.Hour)
	f.mu.Unlock()
	f.wait("acquire refused", f.count("acquire refused")+10)
	stop()
	if b, w := logs.count(waitBegins), logs.count(waitTooLong); b != 2 || w != 2 {
		t.Errorf("after the second wait: %d lines for a start and %d warnings, want 2 and 2", b, w)
	}
}

// Not parallel: it counts the goroutines of the whole process.
func TestElectorLeaksNoGoroutine(t *testing.T) {
	f := newFakeStore(t)
	e, _ := newElector(f)
	e.tryEvery = time.Microsecond
	before := runtime.NumGoroutine()
	var last atomic.Pointer[Term]
	start(t, f, e, context.Background(), func(ctx context.Context) {
		last.Store(From(ctx))
		if From(ctx).Generation() > 100 {
			<-ctx.Done()
		}
	})
	f.wait("lead 101", 1)
	// Run and lead are still there, so a few more than before is right.
	limit := time.Now().Add(patience)
	for runtime.NumGoroutine() > before+10 {
		if time.Now().After(limit) {
			t.Fatalf("%d goroutines after 100 terms, %d before", runtime.NumGoroutine(), before)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestElectorDefaultTimes(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e := &Elector{Store: f, Holder: "me", Log: slog.New(slog.DiscardHandler)}
	var term *Term
	before := time.Now()
	stop := start(t, f, e, context.Background(), func(ctx context.Context) {
		term = From(ctx)
		<-ctx.Done()
	})
	f.wait("lead 1", 1)
	after := time.Now()
	stop()
	if f.ttl != 15*time.Second {
		t.Errorf("ttl: %v", f.ttl)
	}
	if f.limit <= 0 || f.limit > 3*time.Second {
		t.Errorf("time limit of a statement: %v", f.limit)
	}
	if term.deadline.Before(before.Add(10*time.Second)) || term.deadline.After(after.Add(10*time.Second)) {
		t.Errorf("the term ends %v after the start, want 10s", term.deadline.Sub(before))
	}
}
