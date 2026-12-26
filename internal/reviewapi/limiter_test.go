package reviewapi

import (
	"net/http"
	"slices"
	"testing"
	"time"
)

func TestRateLimit429(t *testing.T) {
	_, fs, key, mux := newHandler(t)
	prefix, _ := ParseKey(key)
	k := fs.keys[prefix]
	k.client.Limits.RequestsPerHour = 2
	fs.keys[prefix] = k
	left := 2
	fs.take = func() (bool, time.Duration, error) {
		if left == 0 {
			return false, 30 * time.Minute, nil
		}
		left--
		return true, 0, nil
	}

	// Every authenticated route counts, whatever it answers.
	if rec := call(mux, "GET", "/v1/client", "Bearer "+key); rec.Code != http.StatusOK {
		t.Fatalf("first call: status %d", rec.Code)
	}
	if rec := call(mux, "GET", "/v1/nope", "Bearer "+key); rec.Code != http.StatusNotFound {
		t.Fatalf("second call: status %d", rec.Code)
	}
	// A refused key never reaches the limit.
	if rec := call(mux, "GET", "/v1/client", "Bearer nonsense"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a bad key: status %d", rec.Code)
	}
	if want := [][2]int64{{7, 2}, {7, 2}}; !slices.Equal(fs.taken, want) {
		t.Errorf("asked the limit for %v, want key 7 at 2 an hour twice", fs.taken)
	}

	touched := len(fs.touched)
	rec := call(mux, "GET", "/v1/client", "Bearer "+key)
	wantError(t, rec, http.StatusTooManyRequests, CodeRateLimited, "too many requests for this key")
	// 2 an hour: the next one is due in 30 minutes.
	if got := rec.Header().Get("Retry-After"); got != "1800" {
		t.Errorf("Retry-After %q, want 1800", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control %q, want no-store", got)
	}
	if len(fs.touched) != touched {
		t.Errorf("a refused call was recorded as the key's use")
	}
	if rec := post(mux, key, goodBody); rec.Code != http.StatusTooManyRequests || len(fs.enqueued) != 0 {
		t.Errorf("POST over the limit: status %d, %d enqueued; want 429 and none", rec.Code, len(fs.enqueued))
	}
}

func TestRetryAfterSeconds(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0:                       "1",
		time.Millisecond:        "1",
		time.Second:             "1",
		time.Second + 1:         "2",
		20 * time.Minute:        "1200",
		20*time.Minute - 1:      "1200",
		-5 * time.Second:        "1",
		90*time.Second + 999999: "91",
	} {
		if got := retryAfter(d); got != want {
			t.Errorf("retryAfter(%v) = %q, want %q", d, got, want)
		}
	}
}
