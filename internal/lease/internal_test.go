package lease

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func hookCount(t *Term) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.hooks)
}

// A late renew is the call that notices the passed deadline. It must run the
// hooks of the requests under way, or they go on after the term ended.
func TestRenewedOnAPassedDeadlineStopsRequests(t *testing.T) {
	term := NewTerm("a", 1, time.Now(), time.Hour)
	// Without the timer, nothing but Renewed can notice the deadline.
	term.timer.Stop()
	ran := make(chan struct{})
	term.afterEnd(func() { close(ran) })

	term.mu.Lock()
	term.deadline = time.Now().Add(-time.Second)
	term.wall = term.deadline.Round(0)
	term.mu.Unlock()

	term.Renewed(time.Now())
	select {
	case <-ran:
	default:
		t.Fatal("Renewed ended the term but did not run the hooks")
	}
	select {
	case <-term.Done():
	default:
		t.Fatal("the term is not ended")
	}
}

// A renew moves the deadline. The timer of the old one can go off in the same
// moment, and must not end the term. The timer of the new one must.
func TestRenewedTermSurvivesTheOldTimer(t *testing.T) {
	term := NewTerm("a", 1, time.Now().Add(-time.Minute), time.Hour)
	term.Renewed(time.Now())
	term.fire() // what the old timer does
	if err := term.Err(); err != nil {
		t.Fatalf("a renewed term ended: %v", err)
	}
	select {
	case <-term.Done():
		t.Fatal("the old timer ended a renewed term")
	default:
	}

	term.mu.Lock()
	term.life = time.Millisecond
	term.mu.Unlock()
	term.Renewed(time.Now())
	receive(t, term.Done(), "the timer did not move with the deadline")
}

type fakeBase struct {
	ctx  context.Context
	body string
	err  error
}

func (f *fakeBase) RoundTrip(req *http.Request) (*http.Response, error) {
	f.ctx = req.Context()
	if f.err != nil {
		return nil, f.err
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(f.body))}, nil
}

func TestTransportGivesBackWhatItHolds(t *testing.T) {
	cases := map[string]struct {
		base *fakeBase
		use  func(t *testing.T, resp *http.Response)
	}{
		"eof": {&fakeBase{body: "hello"}, func(t *testing.T, resp *http.Response) {
			if _, err := io.ReadAll(resp.Body); err != nil {
				t.Fatal(err)
			}
		}},
		"close without a full read": {&fakeBase{body: "hello"}, func(t *testing.T, resp *http.Response) {
			if err := resp.Body.Close(); err != nil {
				t.Fatal(err)
			}
		}},
		"failed round trip": {&fakeBase{err: errors.New("boom")}, nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			term := NewTerm("a", 1, time.Now(), time.Hour)
			defer term.End()
			req, err := http.NewRequestWithContext(With(context.Background(), term), http.MethodGet, "http://example.invalid/", nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := Transport(c.base).RoundTrip(req)
			if c.use == nil {
				if err == nil {
					t.Fatal("expected an error")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if hookCount(term) != 1 {
					t.Fatalf("a request under way holds %d hooks, want 1", hookCount(term))
				}
				c.use(t, resp)
			}
			if n := hookCount(term); n != 0 {
				t.Fatalf("%d hooks left on the term", n)
			}
			select {
			case <-c.base.ctx.Done():
			default:
				t.Fatal("the context given to the base transport is not done")
			}
		})
	}
}
