package store

import (
	"testing"
	"time"
)

// SecurityStats counts the scans queued in the period and the findings first
// found or fixed in it, and the findings open now whatever the period, of
// the visible projects only.
func TestSecurityStats(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	// res is a result whose f1 is critical and f3 medium; the others are high.
	res := func(status string, fps ...string) SecurityResult {
		r := secResult(status, "aaa", fps...)
		for i := range r.Findings {
			switch r.Findings[i].Fingerprint {
			case "f1":
				r.Findings[i].Severity = SeverityCritical
			case "f3":
				r.Findings[i].Severity = SeverityMedium
			}
		}
		return r
	}
	// Scan n of a repository is queued at t0 + n minutes and ends 30 s later.
	api, web := newSecRepo(s, "acme/api"), newSecRepo(s, "acme/web")
	api.run(t, res(SecurityComplete, "f1", "f2", "f3", "f4"))
	api.run(t, res(SecurityComplete, "f1", "f3", "f4")) // fixes f2
	api.run(t, res(SecurityPartial, "f1"))
	api.run(t, res(SecurityFailed))
	api.dismiss(t, api.findings(t)["f4"].ID)
	webReq := scanRequest("main", "acme/web")
	webReq.ProjectID = 8
	web.runWith(t, webReq, res(SecurityComplete, "w1"))
	web.startWith(t, webReq) // still running: in Scans only

	all := Visibility{All: true}
	on := func(path string, id int64) Visibility {
		return Visibility{Projects: []VisibleProject{{Instance: "main", Path: path, ID: id}}}
	}
	check := func(name string, v Visibility, since time.Time, want SecurityStats) {
		t.Helper()
		got, err := s.SecurityStats(ctx, v, since)
		if err != nil || got != want {
			t.Errorf("%s: SecurityStats = %+v, %v; want %+v", name, got, err, want)
		}
	}
	check("all", all, t0, SecurityStats{Scans: 6, Complete: 3, Partial: 1, Failed: 1,
		Open: 3, OpenCritical: 1, OpenHigh: 1, New: 5, Fixed: 1})
	check("one repository", on("ACME/api", 7), t0, SecurityStats{Scans: 4, Complete: 2, Partial: 1, Failed: 1,
		Open: 2, OpenCritical: 1, New: 4, Fixed: 1})
	check("after the first scan", on("acme/api", 7), t0.Add(2*time.Minute), SecurityStats{Scans: 3, Complete: 1,
		Partial: 1, Failed: 1, Open: 2, OpenCritical: 1, Fixed: 1})
	check("after the fix", on("acme/api", 7), t0.Add(3*time.Minute), SecurityStats{Scans: 2, Partial: 1, Failed: 1,
		Open: 2, OpenCritical: 1})
	check("after every scan", on("acme/api", 7), t0.Add(time.Hour), SecurityStats{Open: 2, OpenCritical: 1})
	check("the same path, another ID", on("acme/api", 99), t0, SecurityStats{})
	check("nothing visible", Visibility{}, t0, SecurityStats{})

	// f2 is found again: it is open, and no longer counts as fixed or new.
	api.run(t, res(SecurityComplete, "f1", "f2", "f3", "f4"))
	check("found again", on("acme/api", 7), t0.Add(2*time.Minute), SecurityStats{Scans: 4, Complete: 2, Partial: 1,
		Failed: 1, Open: 3, OpenCritical: 1, OpenHigh: 1})
}
