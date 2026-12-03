package security

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestStartErrorTexts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		err  error
		want string
	}{
		{ErrOff, "Start scan is off: an admin must set securityJobEgress.cidrs, or networkPolicy.enabled: false, in the Helm values first"},
		{ErrPaused, "the repository is paused"},
		{ErrQuota, "the monthly token quota is used up"},
		{&TeamLimitError{Team: "Payments"},
			"every security scan model is at the team's own limit: a maintainer of Payments can raise it on the team page"},
		{&RefusedError{Reason: "couldn't read the default branch"}, "couldn't read the default branch"},
	}
	for _, c := range cases {
		if got := c.err.Error(); got != c.want {
			t.Errorf("Error() = %q, want %q", got, c.want)
		}
	}
	var tl *TeamLimitError
	if !errors.As(error(&TeamLimitError{Team: "x"}), &tl) || tl.Team != "x" {
		t.Errorf("errors.As(*TeamLimitError) = %v", tl)
	}
}

func TestNoModelMessage(t *testing.T) {
	t.Parallel()
	cases := []struct{ level, team, want string }{
		{"repo", "", "No usable model in the security scan models of this repository. Check their keys and limits."},
		{"team", "payments", "No usable model in the security scan models of team payments. Check their keys and limits."},
		{"global", "", "No usable model in the security scan models of the admin settings. Check their keys and limits."},
		{"review", "", "No usable model in the review models. Check their keys and limits."},
	}
	for _, c := range cases {
		if got := NoModelMessage(c.level, c.team); got != c.want {
			t.Errorf("NoModelMessage(%q, %q) = %q, want %q", c.level, c.team, got, c.want)
		}
	}
}

func ptr(n int) *int { return &n }

func TestCheckLimits(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		steps, sub    *int
		timeout       time.Duration
		wantErr, word string
	}{
		{name: "the skill's own steps", timeout: DefaultTimeout},
		{name: "the ends of each range", steps: ptr(5), sub: ptr(300), timeout: MinTimeout},
		{name: "the top ends", steps: ptr(1000), sub: ptr(5), timeout: MaxTimeout},
		{name: "main steps too few", steps: ptr(4), timeout: DefaultTimeout, word: "max steps of the main agent"},
		{name: "main steps too many", steps: ptr(1001), timeout: DefaultTimeout, word: "max steps of the main agent"},
		{name: "sub-agent steps too many", sub: ptr(301), timeout: DefaultTimeout, word: "max steps of each sub-agent"},
		{name: "sub-agent steps too few", sub: ptr(4), timeout: DefaultTimeout, word: "max steps of each sub-agent"},
		{name: "timeout too short", timeout: MinTimeout - time.Second, word: "timeout"},
		{name: "timeout too long", timeout: MaxTimeout + time.Second, word: "timeout"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := CheckLimits(c.steps, c.sub, c.timeout)
			switch {
			case c.word == "" && err != nil:
				t.Fatalf("CheckLimits = %v, want nil", err)
			case c.word != "" && (err == nil || !strings.Contains(err.Error(), c.word)):
				t.Fatalf("CheckLimits = %v, want an error naming %q", err, c.word)
			}
		})
	}
}

func TestCheckScope(t *testing.T) {
	t.Parallel()
	const id = "123e4567-e89b-12d3-a456-426614174000"
	tests := []struct {
		name       string
		cats       []string
		mode, from string
		wantErr    string
	}{
		{"bad mode", nil, "later", "", "mode must be fresh or continue"},
		{"continue with a bad id", nil, "continue", "not-a-uuid", "continueFrom must be the id of the scan to continue from"},
		{"continue with no id", nil, "continue", "", "continueFrom must be the id of the scan to continue from"},
		{"from on fresh", nil, "fresh", id, "continueFrom is only for mode continue"},
		{"from on empty mode", nil, "", id, "continueFrom is only for mode continue"},
		{"bad key", []string{"nope"}, "fresh", "", `"nope" is not a category key`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, _, err := CheckScope(tc.cats, tc.mode, tc.from)
			if err == nil || err.Error() != tc.wantErr {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
		})
	}
	keys, m, err := CheckScope([]string{" obvious", "injection"}, "continue", id)
	if err != nil || m != "continue" || len(keys) != 2 || keys[0] != "injection" || keys[1] != "obvious" {
		t.Fatalf("got %v %q %v", keys, m, err)
	}
	if keys, m, err := CheckScope(nil, "", ""); err != nil || m != "fresh" || keys != nil {
		t.Fatalf("empty: %v %q %v", keys, m, err)
	}
}
