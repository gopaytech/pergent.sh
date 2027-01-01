package dashboard

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/gopaytech/pergent.sh/internal/store"
)

// storeProjects stores the projects of main at paths, as reconcile would,
// so a session's repositories get their project IDs.
func (e *env) storeProjects(paths ...string) {
	e.t.Helper()
	for _, p := range paths {
		if err := e.st.UpsertProject(ctx, store.Project{Instance: "main", ProjectID: testID(p), Path: p}); err != nil {
			e.t.Fatal(err)
		}
	}
}

// scanLines are items as "project #number state", in order.
func scanLines(items []SecurityScanListItem) []string {
	var out []string
	for _, it := range items {
		out = append(out, fmt.Sprintf("%s #%d %s", it.Project, it.Scan.Number, it.Scan.State))
	}
	return out
}

// partialResult is a partial result that finds nothing.
func partialResult() store.SecurityResult {
	res := securityResult()
	res.Status, res.Reason = store.SecurityPartial, "cancelled"
	return res
}

// GET /api/security-scans lists the scans of every repository the session
// sees, by the Reviews list's rule, newest first. State, project, days and
// team narrow it, as on the Reviews list; bad values are 400.
func TestSecurityScansAcross(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.storeProjects("acme/widgets", "acme/payments")
	ops := e.team("ops", nil, store.TeamRepo{Instance: "main", Project: "acme/payments", Owner: true})

	old := e.securityScanDone("acme/widgets", securityResult())
	e.exec(`UPDATE security_scans SET queued_at = $2 WHERE id = $1::uuid`, old.ID, e.clock.now().Add(-100*day))
	res := securityResult("w1")
	res.Usage = []store.ScanModelUsage{{Provider: "p", Model: "m", Usage: store.SkillUsage{Skill: "security-scan", In: 100, Out: 1}}}
	widgets := e.securityScanDone("acme/widgets", res)
	e.securityScanDone("acme/payments", partialResult())

	alice := e.userOnMain(false, "acme/widgets")
	admin := e.sessionFor(e.ssoAdmin("boss@example.com"))
	list := func(c *http.Cookie, query string) []string {
		v := getJSON[SecurityScanListView](e, c, "/api/security-scans"+query)
		if v.Items == nil || v.NextCursor != "" {
			t.Errorf("GET %s: items %v, cursor %q; want a list and no cursor", query, v.Items, v.NextCursor)
		}
		return scanLines(v.Items)
	}
	const (
		w1 = "acme/widgets #1 complete"
		w2 = "acme/widgets #2 complete"
		p1 = "acme/payments #1 partial"
	)
	for _, c := range []struct {
		name   string
		cookie *http.Cookie
		query  string
		want   []string
	}{
		{"alice", alice, "", []string{w2}},
		{"admin", admin, "", []string{p1, w2}},
		{"alice, a year", alice, "?days=365", []string{w2, w1}},
		{"admin, a year", admin, "?days=365", []string{p1, w2, w1}},
		{"admin, partial", admin, "?state=partial", []string{p1}},
		{"admin, complete", admin, "?state=complete", []string{w2}},
		{"alice, partial", alice, "?state=partial", nil},
		{"admin, payments", admin, "?project=acme/payments", []string{p1}},
		{"admin, payments on main", admin, "?project=ACME/Payments&instance=main", []string{p1}},
		{"admin, payments on gh", admin, "?project=acme/payments&instance=gh", nil},
		{"alice, payments", alice, "?project=acme/payments", nil},
		{"alice, widgets", alice, "?project=ACME/widgets", []string{w2}},
		{"admin, ops", admin, fmt.Sprintf("?team=%d", ops), []string{p1}},
		{"admin, no owner", admin, "?team=none", []string{w2}},
		{"alice, ops", alice, fmt.Sprintf("?team=%d", ops), nil},
		{"alice, no owner", alice, "?team=none", []string{w2}},
		{"alice, ops and widgets", alice, fmt.Sprintf("?team=%d&project=acme/widgets", ops), nil},
	} {
		if got := list(c.cookie, c.query); !slices.Equal(got, c.want) {
			t.Errorf("%s: scans = %v; want %v", c.name, got, c.want)
		}
	}

	for _, c := range []struct{ query, msg string }{
		{"?state=bogus", "state must be queued, running, complete, partial or failed"},
		{"?state=open", "state must be queued, running, complete, partial or failed"},
		{"?days=0", "days must be a number from 1 to 365"},
		{"?days=366", "days must be a number from 1 to 365"},
		{"?days=x", "days must be a number from 1 to 365"},
		{"?team=abc", msgTeamFilter},
		{"?team=999999", msgNoTeam},
		{"?cursor=@@@", "malformed cursor"},
		{"?cursor=" + url.QueryEscape("eyJ4IjoxfQ"), "malformed cursor"},
	} {
		if rec := e.get(admin, "/api/security-scans"+c.query); rec.Code != http.StatusBadRequest || errorOf(t, rec) != c.msg {
			t.Errorf("GET %s = %d %s; want 400 %q", c.query, rec.Code, rec.Body, c.msg)
		}
	}
	e.wantStatus(nil, "/api/security-scans", http.StatusUnauthorized)

	// Each item says its repository, the scan with its tokens, and the open
	// findings the scan found last.
	rec := e.get(alice, "/api/security-scans")
	for _, key := range []string{`"instance":"main"`, `"project":"acme/widgets"`, `"scan":{`, `"tokens":{`, `"open":{`} {
		if !strings.Contains(rec.Body.String(), key) {
			t.Errorf("the list has no %s: %s", key, rec.Body)
		}
	}
	v := getJSON[SecurityScanListView](e, alice, "/api/security-scans")
	if len(v.Items) != 1 {
		t.Fatalf("items = %+v; want 1", v.Items)
	}
	it := v.Items[0]
	if it.Instance != "main" || it.Project != "acme/widgets" || it.Scan.ID != widgets.ID || it.Scan.Tokens == nil ||
		it.Scan.Tokens.In != 100 || it.Open != (SecurityCountsView{High: 1}) {
		t.Errorf("item = %+v; want widgets scan 2 with 100 tokens in and 1 high", it)
	}
	if v := getJSON[SecurityScanListView](e, admin, "/api/security-scans?state=partial"); len(v.Items) != 1 ||
		v.Items[0].Scan.Tokens != nil || v.Items[0].Open != (SecurityCountsView{}) {
		t.Errorf("partial item = %+v; want no tokens and nothing open", v.Items)
	}

	// The list pages by 50, and Load more never brings a scan of a
	// repository the session cannot see.
	t.Run("pages", func(t *testing.T) {
		t.Parallel()
		securityScansPages(t)
	})
}

// securityScansPages is TestSecurityScansAcross's paging part, on its own
// env: 51 ended scans of acme/widgets and 5 of acme/payments.
func securityScansPages(t *testing.T) {
	e := newEnv(t, nil)
	e.storeProjects("acme/widgets", "acme/payments")
	for i := 1; i <= 51; i++ {
		e.securityScanDone("acme/widgets", securityResult())
		if i%10 == 0 {
			e.securityScanDone("acme/payments", securityResult())
		}
	}
	alice := e.userOnMain(false, "acme/widgets")
	admin := e.sessionFor(e.ssoAdmin("boss@example.com"))

	pages := func(c *http.Cookie) [][]SecurityScanListItem {
		var out [][]SecurityScanListItem
		cursor := ""
		for {
			v := getJSON[SecurityScanListView](e, c, "/api/security-scans?cursor="+url.QueryEscape(cursor))
			out = append(out, v.Items)
			if cursor = v.NextCursor; cursor == "" || len(out) > 5 {
				return out
			}
		}
	}

	got := pages(alice)
	if len(got) != 2 || len(got[0]) != 50 || len(got[1]) != 1 {
		t.Fatalf("alice's pages = %d; want 50 then 1", len(got))
	}
	for i, it := range append(got[0], got[1]...) {
		if it.Project != "acme/widgets" || it.Scan.Number != int64(51-i) {
			t.Fatalf("alice's item %d = %s #%d; want acme/widgets #%d", i, it.Project, it.Scan.Number, 51-i)
		}
	}

	got = pages(admin)
	if len(got) != 2 || len(got[0]) != 50 || len(got[1]) != 6 {
		t.Fatalf("admin's pages = %v; want 50 then 6", got)
	}
	all := append(got[0], got[1]...)
	if last := all[len(all)-1]; last.Project != "acme/widgets" || last.Scan.Number != 1 {
		t.Errorf("admin's last item = %s #%d; want acme/widgets #1", last.Project, last.Scan.Number)
	}
	payments := 0
	for i := 1; i < len(all); i++ {
		if !all[i].Scan.QueuedAt.Before(all[i-1].Scan.QueuedAt) {
			t.Errorf("item %d is not older than the one before it", i)
		}
		if all[i].Project == "acme/payments" {
			payments++
		}
	}
	if payments != 5 {
		t.Errorf("admin sees %d payments scans; want 5", payments)
	}
}

// The Overview lists the 5 newest scans the session sees, of any age; with
// no scan, an empty list.
func TestOverviewRecentScans(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.storeProjects("acme/widgets", "acme/payments")
	alice := e.userOnMain(false, "acme/widgets")
	admin := e.sessionFor(e.ssoAdmin("boss@example.com"))

	if rec := e.get(alice, "/api/overview"); !strings.Contains(rec.Body.String(), `"recentScans":[]`) {
		t.Errorf("no scan: overview = %s; want recentScans []", rec.Body)
	}

	for range 6 {
		e.securityScanDone("acme/widgets", securityResult())
	}
	e.securityScanDone("acme/payments", partialResult())
	// Of any age: older than every period of the page.
	e.exec(`UPDATE security_scans SET queued_at = queued_at - interval '400 days'`)

	recent := func(c *http.Cookie) []string {
		return scanLines(getJSON[OverviewView](e, c, "/api/overview").RecentScans)
	}
	if got, want := recent(alice), []string{"acme/widgets #6 complete", "acme/widgets #5 complete",
		"acme/widgets #4 complete", "acme/widgets #3 complete", "acme/widgets #2 complete"}; !slices.Equal(got, want) {
		t.Errorf("alice's recent scans = %v; want %v", got, want)
	}
	if got, want := recent(admin), []string{"acme/payments #1 partial", "acme/widgets #6 complete",
		"acme/widgets #5 complete", "acme/widgets #4 complete", "acme/widgets #3 complete"}; !slices.Equal(got, want) {
		t.Errorf("admin's recent scans = %v; want %v", got, want)
	}
	// The review numbers stay review-only.
	if ov := getJSON[OverviewView](e, admin, "/api/overview"); ov.Stats != (StatsView{}) {
		t.Errorf("stats = %+v; want none: a scan is no review", ov.Stats)
	}
}

// The Overview counts the scans and findings of the repositories the session
// sees, over the page's days; the open findings are those of now.
func TestOverviewScanStats(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.storeProjects("acme/widgets", "acme/payments")
	alice := e.userOnMain(false, "acme/widgets")
	admin := e.sessionFor(e.ssoAdmin("boss@example.com"))

	old := e.securityScanDone("acme/widgets", securityResult("w1", "w2"))
	e.exec(`UPDATE security_scans SET queued_at = queued_at - interval '10 days',
		finished_at = finished_at - interval '10 days' WHERE id = $1::uuid`, old.ID)
	e.securityScanDone("acme/widgets", securityResult("w2", "w3")) // fixes w1
	e.securityScanDone("acme/payments", partialResult())

	for _, c := range []struct {
		name   string
		cookie *http.Cookie
		query  string
		want   ScanStatsView
	}{
		{"alice", alice, "", ScanStatsView{Scans: 1, Complete: 1, Open: 2, OpenHigh: 2, New: 1, Fixed: 1}},
		{"alice, 30 days", alice, "?days=30", ScanStatsView{Scans: 2, Complete: 2, Open: 2, OpenHigh: 2, New: 3, Fixed: 1}},
		{"admin", admin, "", ScanStatsView{Scans: 2, Complete: 1, Partial: 1, Open: 2, OpenHigh: 2, New: 1, Fixed: 1}},
	} {
		if got := getJSON[OverviewView](e, c.cookie, "/api/overview"+c.query).ScanStats; got != c.want {
			t.Errorf("%s: scanStats = %+v; want %+v", c.name, got, c.want)
		}
	}
}
