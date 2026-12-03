package security

import (
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/gopaytech/pergent.sh/internal/security/category"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// NoModelMessage is the reason a scan fails when no model of its list can run.
// level is where the list came from ("repo", "team", "global"; anything else
// is the review models); team is the owner team's name, used for "team" only.
func NoModelMessage(level, team string) string {
	const tail = ". Check their keys and limits."
	switch level {
	case "repo":
		return "No usable model in the security scan models of this repository" + tail
	case "team":
		return "No usable model in the security scan models of team " + team + tail
	case "global":
		return "No usable model in the security scan models of the admin settings" + tail
	}
	return "No usable model in the review models" + tail
}

// Start is a person's request to scan a repository: who asks, and whether
// they are an admin, who may go past a used-up quota and the admin limits.
// The dashboard has checked that they are a maintainer or an admin.
type Start struct {
	Instance, Project, Actor string
	Admin                    bool
	// Categories limit the scan (empty: all). Mode is fresh or continue
	// (empty: fresh). ContinueFrom is the scan to continue from.
	Categories         []string
	Mode, ContinueFrom string
}

// Why a start, or a cancel, is refused. The dashboard answers each with its
// text.
var (
	// ErrOff: the chart did not give the scan Jobs a way to the network, so
	// no scan may start.
	ErrOff = errors.New("Start scan is off: an admin must set securityJobEgress.cidrs, or networkPolicy.enabled: false, in the Helm values first")
	// ErrDisabled: an admin turned security scans off for every repository.
	ErrDisabled = errors.New("Security scans are disabled. Ask your administrator to enable them.")
	// ErrPaused: the repository is paused.
	ErrPaused = errors.New("the repository is paused")
	// ErrNotOn: the repository is not switched on.
	ErrNotOn = errors.New("the repository is not switched on")
	// ErrBusy comes with the repository's queued or running scan.
	ErrBusy = errors.New("a security scan of the repository is already queued or running")
	// ErrQuota: a quota or a limit stops every model of the chain.
	ErrQuota = errors.New("the monthly token quota is used up")
	// ErrEnded comes with a scan that has already ended: it can't be
	// cancelled.
	ErrEnded = errors.New("the scan has already ended")
	// ErrNoContinue: there is no scan to continue from.
	ErrNoContinue = errors.New("there is no scan to continue from: start a Fresh scan")
	// ErrContinueGone: a newer scan keeps its state now.
	ErrContinueGone = errors.New("the scan to continue from is no longer the newest scan that keeps its state: open Start scan again")
)

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// CheckScope checks the scope of a start: the category keys (normalised, in
// contract order) and the mode ("" is fresh). continueFrom is the id of the
// scan to continue from, and only for mode continue.
func CheckScope(categories []string, mode, continueFrom string) (keys []string, m string, err error) {
	if mode == "" {
		mode = store.SecurityModeFresh
	}
	switch {
	case mode != store.SecurityModeFresh && mode != store.SecurityModeContinue:
		return nil, "", errors.New("mode must be fresh or continue")
	case mode == store.SecurityModeContinue && !uuidRe.MatchString(continueFrom):
		return nil, "", errors.New("continueFrom must be the id of the scan to continue from")
	case mode == store.SecurityModeFresh && continueFrom != "":
		return nil, "", errors.New("continueFrom is only for mode continue")
	}
	keys, err = category.Normalize(categories)
	if err != nil {
		return nil, "", err
	}
	return keys, mode, nil
}

// TeamLimitFormat is the text of an admin's start that a team's own limit
// refuses, with the team's name for %s. A review's Start review says the
// same (the dashboard's msgTeamLimitUsedUp is this constant).
const TeamLimitFormat = "every security scan model is at the team's own limit: a maintainer of %s can raise it on the team page"

// TeamLimitError refuses an admin's start: every model of the chain left is
// at the limit Team set on it, which an admin does not go past.
type TeamLimitError struct{ Team string }

func (e *TeamLimitError) Error() string { return fmt.Sprintf(TeamLimitFormat, e.Team) }

// RefusedError refuses a start for Reason, such as a default branch the
// platform did not give.
type RefusedError struct{ Reason string }

func (e *RefusedError) Error() string { return e.Reason }

// The ranges of a scan's step limits; MinTimeout and MaxTimeout are the
// timeout's.
const (
	MinSteps         = 5
	MaxMainSteps     = 1000
	MaxSubagentSteps = 300
)

// CheckLimits refuses step limits and a timeout out of their ranges. A nil
// step limit is the skill's own. The store and the dashboard check them too;
// this is the last check before a Job gets them.
func CheckLimits(maxSteps, subagentMaxSteps *int, timeout time.Duration) error {
	if maxSteps != nil && (*maxSteps < MinSteps || *maxSteps > MaxMainSteps) {
		return fmt.Errorf("the max steps of the main agent must be from %d to %d, not %d", MinSteps, MaxMainSteps, *maxSteps)
	}
	if subagentMaxSteps != nil && (*subagentMaxSteps < MinSteps || *subagentMaxSteps > MaxSubagentSteps) {
		return fmt.Errorf("the max steps of each sub-agent must be from %d to %d, not %d", MinSteps, MaxSubagentSteps,
			*subagentMaxSteps)
	}
	if timeout < MinTimeout || timeout > MaxTimeout {
		return fmt.Errorf("the scan timeout must be from %s to %s, not %s", MinTimeout, MaxTimeout, timeout)
	}
	return nil
}
