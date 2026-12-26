package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/lease"
)

// waitLong is how long a test waits for something that must happen. It is
// shorter than shutdownTimeout, so what waits for the drain to time out fails.
const waitLong = 10 * time.Second

// waitShort is how long a test looks for something that must not happen. A
// slow machine can only hide a fault here, never fail a good server.
const waitShort = 100 * time.Millisecond

// waitFor fails the test when c is not closed in time.
func waitFor(t *testing.T, c <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(waitLong):
		t.Fatalf("timed out: %s", what)
	}
}

// untilDone is a loop that does nothing until it is stopped.
func untilDone(ctx context.Context) { <-ctx.Done() }

// fakeTerm is the engine of leadWith, and has no loop of its own.
type fakeTerm struct {
	start func(ctx context.Context)
	end   func()
}

func (f fakeTerm) StartTerm(ctx context.Context) { f.start(ctx) }
func (f fakeTerm) EndTerm()                      { f.end() }

// StartTerm returns before a loop starts, the loops run side by side, and
// EndTerm runs after the last of them returned. All of them get the context of
// the term.
func TestLeadWithOrder(t *testing.T) {
	type key struct{}
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), key{}, "term"))
	defer cancel()
	var starting, returned, ends atomic.Int32
	checkCtx := func(who string, ctx context.Context) {
		if ctx.Value(key{}) != "term" {
			t.Errorf("%s did not get the context of the term", who)
		}
	}
	firstUp, secondUp := make(chan struct{}), make(chan struct{})
	firstReturned, letSecondReturn := make(chan struct{}), make(chan struct{})
	ended := make(chan struct{})
	eng := fakeTerm{
		start: func(ctx context.Context) {
			checkCtx("StartTerm", ctx)
			starting.Store(1)
			defer starting.Store(0)
			// A loop that does not wait for StartTerm comes up in this time.
			select {
			case <-firstUp:
			case <-secondUp:
			case <-time.After(waitShort):
			}
		},
		end: func() {
			if n := returned.Load(); n != 2 {
				t.Errorf("EndTerm ran after %d loops returned, want 2", n)
			}
			ends.Add(1)
			close(ended)
		},
	}
	loop := func(name string, up, other chan struct{}, last func()) func(context.Context) {
		return func(ctx context.Context) {
			if starting.Load() != 0 {
				t.Errorf("the %s loop started before StartTerm returned", name)
			}
			checkCtx("the "+name+" loop", ctx)
			close(up)
			select {
			case <-other:
			case <-time.After(waitLong):
				t.Errorf("the %s loop runs alone; the loops must run side by side", name)
			}
			<-ctx.Done()
			last()
		}
	}
	lead := leadWith(eng,
		loop("first", firstUp, secondUp, func() { returned.Add(1); close(firstReturned) }),
		loop("second", secondUp, firstUp, func() { <-letSecondReturn; returned.Add(1) }))
	done := make(chan struct{})
	go func() { defer close(done); lead(ctx) }()

	waitFor(t, firstUp, "the first loop did not start")
	waitFor(t, secondUp, "the second loop did not start")
	cancel()
	waitFor(t, firstReturned, "the first loop was not stopped")
	select {
	case <-ended:
		t.Error("EndTerm ran while a loop still ran")
	case <-done:
		t.Error("lead returned while a loop still ran")
	case <-time.After(waitShort):
	}
	close(letSecondReturn)
	waitFor(t, done, "lead did not return")
	if n := ends.Load(); n != 1 {
		t.Errorf("EndTerm ran %d times, want 1", n)
	}
}

// A term that ends before it began still starts and ends: what StartTerm
// forgets and what EndTerm stops does not depend on how long the term was.
func TestLeadWithAnEndedContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var mu sync.Mutex
	var got []string
	note := func(s string) { mu.Lock(); defer mu.Unlock(); got = append(got, s) }
	leadWith(fakeTerm{start: func(context.Context) { note("start") }, end: func() { note("end") }},
		func(ctx context.Context) { <-ctx.Done(); note("loop") })(ctx)
	if want := []string{"start", "loop", "end"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// The holder of the lease names the pod, and two processes on one host are
// still two holders.
func TestHolderName(t *testing.T) {
	a, b := holderName(), holderName()
	if a == b {
		t.Errorf("two names are the same: %s", a)
	}
	host, err := os.Hostname()
	if err != nil {
		t.Skip("this machine has no hostname")
	}
	for _, name := range []string{a, b} {
		id, ok := strings.CutPrefix(name, host+"-")
		if !ok || !regexp.MustCompile(`^[0-9a-f]{8}$`).MatchString(id) {
			t.Errorf("holderName = %q, want %s- and 8 hex characters", name, host)
		}
	}
}

// running is a server started by startServer.
type running struct {
	addr string
	ln   net.Listener
	stop context.CancelFunc // SIGTERM
	// draining is closed when serveUntilDone ended the long requests.
	draining chan struct{}
	done     chan struct{} // closed when serveUntilDone returned
	err      error         // what it returned; read it after done
}

// startServer runs serveUntilDone with no shutdown delay.
func startServer(t *testing.T, handler http.Handler, elect, loops func(context.Context)) *running {
	t.Helper()
	return startServerWithDelay(t, 0, handler, elect, loops)
}

func startServerWithDelay(t *testing.T, delay time.Duration, handler http.Handler, elect, loops func(context.Context)) *running {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r := &running{addr: "http://" + ln.Addr().String(), ln: ln, stop: cancel,
		draining: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(r.done)
		r.err = serveUntilDone(ctx, ln, handler, elect, loops, delay, func() { close(r.draining) }, slog.New(slog.DiscardHandler))
	}()
	return r
}

// A shutdown stops the election while a request is still answered, so the
// engine stops at once. The loops of every pod go on until the drain is over.
func TestShutdownStopsTheElectionAtOnce(t *testing.T) {
	inHandler, answer := make(chan struct{}), make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(inHandler)
		<-answer
		_, _ = io.WriteString(w, "stored")
	})
	electionStopped, loopsStopped := make(chan struct{}), make(chan struct{})
	r := startServer(t, handler,
		func(ctx context.Context) { <-ctx.Done(); close(electionStopped) },
		func(ctx context.Context) { <-ctx.Done(); close(loopsStopped) })

	type result struct {
		body string
		err  error
	}
	got := make(chan result, 1)
	go func() {
		resp, err := http.Get(r.addr)
		if err != nil {
			got <- result{err: err}
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		got <- result{string(body), err}
	}()
	waitFor(t, inHandler, "the request did not arrive")

	r.stop()
	waitFor(t, electionStopped, "the election still runs while the drain waits")
	waitFor(t, r.draining, "the drain waits for long requests that were not told to end")
	select {
	case <-loopsStopped:
		t.Error("the loops of every pod stopped before the drain was over")
	case <-r.done:
		t.Error("serveUntilDone returned with a request in flight")
	case <-time.After(waitShort):
	}

	close(answer)
	if res := <-got; res.err != nil || res.body != "stored" {
		t.Errorf("the request in flight got %q, %v; want its answer", res.body, res.err)
	}
	waitFor(t, r.done, "serveUntilDone did not return after the drain")
	if r.err != nil {
		t.Errorf("serveUntilDone = %v, want nil", r.err)
	}
	waitFor(t, loopsStopped, "the loops of every pod were not stopped")
}

// serveUntilDone returns only after the election returned: the process exits
// next, and the lease must be released before that.
func TestShutdownWaitsForTheElection(t *testing.T) {
	stopping, letReturn := make(chan struct{}), make(chan struct{})
	loopsStopped := make(chan struct{})
	var returned atomic.Bool
	r := startServer(t, http.NotFoundHandler(),
		func(ctx context.Context) {
			<-ctx.Done()
			close(stopping)
			<-letReturn
			returned.Store(true)
		},
		func(ctx context.Context) { <-ctx.Done(); close(loopsStopped) })

	r.stop()
	waitFor(t, stopping, "the election was not stopped")
	// The drain and the loops are over now, so only the election is left.
	waitFor(t, loopsStopped, "the loops of every pod were not stopped")
	select {
	case <-r.done:
		t.Fatal("serveUntilDone returned before the election")
	case <-time.After(waitShort):
	}
	close(letReturn)
	waitFor(t, r.done, "serveUntilDone did not return after the election")
	if !returned.Load() {
		t.Error("serveUntilDone returned before the election")
	}
	if r.err != nil {
		t.Errorf("serveUntilDone = %v, want nil", r.err)
	}
}

// A server that fails ends the process, so the election stops too and the next
// pod does not have to wait for the lease to run out.
func TestAServerErrorStopsTheElection(t *testing.T) {
	started, stopped := make(chan struct{}), make(chan struct{})
	r := startServer(t, http.NotFoundHandler(),
		func(ctx context.Context) { close(started); <-ctx.Done(); close(stopped) }, untilDone)
	waitFor(t, started, "the election did not start")

	_ = r.ln.Close() // Serve fails
	waitFor(t, stopped, "the election was not stopped")
	waitFor(t, r.done, "serveUntilDone did not return")
	if !errors.Is(r.err, net.ErrClosed) || !strings.Contains(r.err.Error(), "http server") {
		t.Errorf("serveUntilDone = %v, want the error of the server", r.err)
	}
}

// The port stays open in the shutdown delay, for the nodes that still send
// requests here. The election has stopped by then. A server that fails ends the
// delay early, which is also how this test ends its delay of an hour.
func TestTheShutdownDelayStillServes(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "stored") })
	electionStopped, loopsStopped := make(chan struct{}), make(chan struct{})
	r := startServerWithDelay(t, time.Hour, handler,
		func(ctx context.Context) { <-ctx.Done(); close(electionStopped) },
		func(ctx context.Context) { <-ctx.Done(); close(loopsStopped) })
	client := &http.Client{Transport: &http.Transport{}, Timeout: waitLong}
	defer client.CloseIdleConnections()
	// get sends a request and says whether it went over the connection of the last
	// one, and whether the server closes the connection after it.
	get := func() (reused, closes bool) {
		t.Helper()
		trace := &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) { reused = i.Reused }}
		req, err := http.NewRequestWithContext(httptrace.WithClientTrace(context.Background(), trace), http.MethodGet, r.addr, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("a request got no answer: %v", err)
		}
		defer resp.Body.Close()
		if body, err := io.ReadAll(resp.Body); err != nil || string(body) != "stored" {
			t.Fatalf("a request got %q, %v; want its answer", body, err)
		}
		return reused, resp.Close
	}
	if _, closes := get(); closes {
		t.Error("the server closes connections before the shutdown")
	}

	r.stop()
	waitFor(t, electionStopped, "the election still runs in the delay")
	reused, closes := get()
	if !reused {
		t.Error("the server cut an idle connection; a request on its way there is lost")
	}
	if !closes {
		t.Error("the server keeps the connection open, so its client stays with this pod")
	}
	if reused, _ := get(); reused {
		t.Error("the connection was used again after the server had announced its end")
	}
	select {
	case <-loopsStopped:
		t.Error("the loops of every pod stopped in the delay")
	case <-r.done:
		t.Error("serveUntilDone returned in the delay")
	case <-r.draining:
		t.Error("the long requests were ended in the delay, when the server still takes new ones")
	default:
	}

	_ = r.ln.Close() // Serve fails
	waitFor(t, r.done, "the delay went on after the server had failed")
	if !errors.Is(r.err, net.ErrClosed) {
		t.Errorf("serveUntilDone = %v, want the error of the server", r.err)
	}
}

// The delay ends by itself, and the shutdown goes on. With 0 there is none.
func TestTheShutdownDelayEnds(t *testing.T) {
	for delay, most := range map[time.Duration]time.Duration{0: 3 * time.Second, 50 * time.Millisecond: waitLong} {
		r := startServerWithDelay(t, delay, http.NotFoundHandler(), untilDone, untilDone)
		began := time.Now()
		r.stop()
		waitFor(t, r.done, "serveUntilDone did not return after the delay")
		if took := time.Since(began); took < delay || took > most {
			t.Errorf("the shutdown took %v, want from %v to %v", took, delay, most)
		}
		if r.err != nil {
			t.Errorf("serveUntilDone = %v, want nil", r.err)
		}
	}
}

// With no server there is nothing to wait for.
func TestAServerErrorSkipsTheShutdownDelay(t *testing.T) {
	r := startServerWithDelay(t, time.Hour, http.NotFoundHandler(), untilDone, untilDone)
	_ = r.ln.Close() // Serve fails
	waitFor(t, r.done, "serveUntilDone waited after the server had failed")
	if !errors.Is(r.err, net.ErrClosed) {
		t.Errorf("serveUntilDone = %v, want the error of the server", r.err)
	}
}

// The longest delay fits in the time that the chart gives a pod to stop, next to
// the requests in flight and the metrics server, with a few seconds left.
func TestTheLongestStopFits(t *testing.T) {
	chart, err := os.ReadFile("../../charts/pergent-sh/templates/deployment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`terminationGracePeriodSeconds: (\d+)`).FindSubmatch(chart)
	if m == nil {
		t.Fatal("the chart sets no terminationGracePeriodSeconds")
	}
	grace, err := time.ParseDuration(string(m[1]) + "s")
	if err != nil {
		t.Fatal(err)
	}
	if longest := maxShutdownDelay + 2*shutdownTimeout; longest+5*time.Second > grace {
		t.Errorf("a stop can take %v of the %v, want 5s left", longest, grace)
	}
}

func TestShutdownDelay(t *testing.T) {
	for value, want := range map[string]time.Duration{
		"": 0, "0": 0, "0s": 0, "5s": 5 * time.Second, "1500ms": 1500 * time.Millisecond, "15s": 15 * time.Second,
	} {
		t.Setenv(shutdownDelayEnv, value)
		if got, err := shutdownDelay(); err != nil || got != want {
			t.Errorf("%q: %v, %v; want %v", value, got, err, want)
		}
	}
	for _, value := range []string{"5", "five", " ", "-1s", "15001ms", "1h"} {
		t.Setenv(shutdownDelayEnv, value)
		if got, err := shutdownDelay(); err == nil || !strings.Contains(err.Error(), "PERGENT_SH_SHUTDOWN_DELAY") {
			t.Errorf("%q: %v, %v; want an error that names the variable", value, got, err)
		}
	}
}

// leaseRow is a free lease that notes each call.
type leaseRow struct{ note func(string) }

func (l leaseRow) AcquireLease(context.Context, string, time.Duration) (int64, bool, error) {
	l.note("acquire")
	return 1, true, nil
}

func (l leaseRow) RenewLease(context.Context, string, int64, time.Duration) (bool, error) {
	return true, nil
}

func (l leaseRow) ReleaseLease(context.Context, string, int64) error {
	l.note("release")
	return nil
}

// One pod with a free lease, as serve wires it: it leads at once, and at a
// shutdown it ends the term, then releases the lease, then returns.
func TestShutdownReleasesTheLeaseAfterTheTerm(t *testing.T) {
	var mu sync.Mutex
	var got []string
	note := func(s string) { mu.Lock(); defer mu.Unlock(); got = append(got, s) }
	leads := make(chan struct{})
	lead := leadWith(fakeTerm{start: func(context.Context) { note("start term") }, end: func() { note("end term") }},
		func(ctx context.Context) { close(leads); <-ctx.Done(); note("loop returned") })
	elector := &lease.Elector{Store: leaseRow{note}, Holder: holderName(), Log: slog.New(slog.DiscardHandler)}
	r := startServer(t, http.NotFoundHandler(), func(ctx context.Context) { elector.Run(ctx, lead) }, untilDone)

	waitFor(t, leads, "the pod does not lead with a free lease")
	r.stop()
	waitFor(t, r.done, "serveUntilDone did not return")
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"acquire", "start term", "loop returned", "end term", "release"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
