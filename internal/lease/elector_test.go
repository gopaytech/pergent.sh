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

// wait returns when the event has happened n times.
func (f *fakeStore) wait(event string, n int) {
	f.t.Helper()
	limit := time.After(patience)
	for {
		f.mu.Lock()
		got, changed := countOf(f.events, event), f.changed
		f.mu.Unlock()
		if got >= n {
			return
		}
		select {
		case <-changed:
		case <-limit:
			f.t.Fatalf("%q happened %d times, want %d", event, got, n)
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
	} {
		if logs.count(text) != 1 {
			t.Errorf("the log has %q %d times, want 1", text, logs.count(text))
		}
	}
	if logs.count("level=WARN") != 0 {
		t.Error("a warning with nothing wrong")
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

func TestElectorKeepsALongPass(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, _ := newElector(f)
	e.ttl, e.stopAfter, e.renewEvery = time.Second, 900*time.Millisecond, 10*time.Millisecond
	passed := make(chan struct{})
	start(t, f, e, context.Background(), func(ctx context.Context) {
		if From(ctx).Generation() != 1 {
			return
		}
		defer close(passed)
		time.Sleep(5 * e.ttl)
		if ctx.Err() != nil || Check(ctx) != nil {
			t.Errorf("the term ended in a long pass: %v, %v", ctx.Err(), Check(ctx))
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

// With a retry only after renewEvery, 10 failures would take 10 s.
func TestElectorTriesAFailedRenewAgainSoon(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, _ := newElector(f)
	e.renewEvery = time.Second
	var first atomic.Int64
	f.onRenew = func(context.Context) error {
		first.CompareAndSwap(0, time.Now().UnixNano())
		return errDown
	}
	start(t, f, e, context.Background(), untilDone)
	f.wait("renew 1 failed", 11)
	if took := time.Since(time.Unix(0, first.Load())); took > 5*time.Second {
		t.Fatalf("10 more tries took %v", took)
	}
}

// A renew that hangs uses its whole time limit. The wait for the next try
// counts from the send, so there is still time for one before the term ends.
func TestElectorTriesAgainAfterARenewThatHangs(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, _ := newElector(f)
	e.callTimeout, e.tryEvery, e.stopAfter = 2*time.Second, 2*time.Second, 3500*time.Millisecond
	var renews atomic.Int32
	f.onRenew = func(ctx context.Context) error {
		if renews.Add(1) == 1 {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}
	start(t, f, e, context.Background(), untilDone)
	f.wait("renew 1", 1)
	if f.count("renew 1 failed") != 1 {
		t.Fatalf("the first renew did not hang: %v", f.list())
	}
}

func TestElectorStopsInALongOutage(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, _ := newElector(f)
	e.stopAfter = time.Second
	f.onRenew = func(context.Context) error { return errDown }
	before := time.Now()
	stop := start(t, f, e, context.Background(), func(ctx context.Context) {
		<-ctx.Done()
		if From(ctx).Generation() != 1 {
			return
		}
		if !errors.Is(Check(ctx), ErrNotLeader) {
			t.Error("lead was cancelled, but the term goes on")
		}
		if took := time.Since(before); took < e.stopAfter {
			t.Errorf("the term ended after %v, want %v", took, e.stopAfter)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if !time.Now().Before(f.expires) {
			t.Error("the lease ran out before the term ended")
		}
	})
	// The database may be back for the release, so the pod tries it.
	f.wait("lead 2", 1)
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
	e.stopAfter = time.Second
	stopped := make(chan struct{})
	var once sync.Once
	f.onRenew = func(context.Context) error {
		select {
		case <-stopped:
		case <-time.After(patience):
			t.Error("lead goes on while the renew hangs")
		}
		return nil
	}
	start(t, f, e, context.Background(), func(ctx context.Context) {
		<-ctx.Done()
		once.Do(func() { close(stopped) })
	})
	f.wait("lead 2", 1)
	if f.count("release 1") != 1 {
		t.Fatalf("release 1 happened %d times, want 1", f.count("release 1"))
	}
}

// The answer to the only good renew comes 2 s late. The term must end 3 s
// after that renew was sent, so 1 s after its answer and not 3 s.
func TestElectorCountsARenewFromTheSend(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, _ := newElector(f)
	e.stopAfter = 3 * time.Second
	var renews atomic.Int32
	var answered atomic.Int64
	f.onRenew = func(context.Context) error {
		if renews.Add(1) > 1 {
			return errDown
		}
		time.Sleep(2 * time.Second)
		answered.Store(time.Now().UnixNano())
		return nil
	}
	ended := make(chan struct{})
	start(t, f, e, context.Background(), func(ctx context.Context) {
		<-ctx.Done()
		if From(ctx).Generation() != 1 {
			return
		}
		if left := time.Since(time.Unix(0, answered.Load())); left > 2500*time.Millisecond {
			t.Errorf("the term went on for %v after the late answer", left)
		}
		close(ended)
	})
	receive(t, ended, "the term did not end")
}

// After a pause of the machine only the wall clock shows that the term is over,
// and no timer has fired. The pod must step down, not renew.
func TestElectorStepsDownAfterAPause(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, _ := newElector(f)
	e.renewEvery = 2 * time.Second
	start(t, f, e, context.Background(), func(ctx context.Context) {
		if term := From(ctx); term.Generation() == 1 {
			term.mu.Lock()
			term.wall = time.Now().Round(0).Add(-time.Second)
			term.mu.Unlock()
		}
		<-ctx.Done()
	})
	f.wait("lead 2", 1)
	if f.count("renew 1") != 0 || f.count("release 1") != 1 {
		t.Fatalf("want a release and no renew: %v", f.list())
	}
}

func TestElectorRenewsWhileItShutsDown(t *testing.T) {
	t.Parallel()
	f := newFakeStore(t)
	e, logs := newElector(f)
	e.ttl, e.stopAfter, e.renewEvery = time.Second, 900*time.Millisecond, 10*time.Millisecond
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
		time.Sleep(3 * e.ttl)
		if err := Check(ctx); err != nil {
			t.Errorf("the term ended before lead returned: %v", err)
		}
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
	e.ttl = 100 * time.Millisecond
	f.onRelease = func(context.Context) error { return errDown }
	// Nobody gives the lease back, so it must run out before 2 can win it.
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
	e.stopAfter = 2 * time.Second
	var acquires atomic.Int32
	f.onAcquire = func(context.Context) error {
		if acquires.Add(1) == 1 {
			time.Sleep(e.stopAfter + 10*time.Millisecond)
		}
		return nil
	}
	start(t, f, e, context.Background(), untilDone)
	f.wait("lead 2", 1)
	if f.count("won 1") != 1 || f.count("lead 1") != 0 {
		t.Fatalf("lead started in a term that was over: %v", f.list())
	}
	if f.count("release 1") != 1 {
		t.Fatalf("the lease nobody uses is not given back: %v", f.list())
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
