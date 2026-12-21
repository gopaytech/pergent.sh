package engine

import (
	"strings"
	"testing"
)

// A run on a model entry that needs no key holds an empty key: its Secret's
// key, the run's secrets and the judge plan all carry "". An empty value is
// never redacted, which would put a marker between every 2 characters of
// a text; the other secrets still are. This needs no database.
func TestEmptyKeyIsNeverRedacted(t *testing.T) {
	text := "a review log with tok-SECRET-1 in it"
	want := "a review log with " + redacted + " in it"
	if got := redactAll(text, "", "tok-SECRET-1", ""); got != want {
		t.Errorf("redactAll = %q, want %q", got, want)
	}
	d := &dispatcher{secrets: []string{"git-token", "", "tok-SECRET-1"}}
	if got := d.redact(text); got != "a review log with *** in it" {
		t.Errorf("dispatcher.redact = %q", got)
	}
	got, err := readRedacted([]string{"", "tok-SECRET-1"}, 1024, func(int) (string, error) { return text, nil })
	if err != nil || got != want {
		t.Errorf("readRedacted = %q, %v; want %q", got, err, want)
	}
	if strings.Contains(redactAll("abc", ""), redacted) {
		t.Error("an empty secret was redacted")
	}
	if key := (judgePlan{}).key(); key != "" {
		t.Errorf("judge key with no entry key = %q", key)
	}
}
