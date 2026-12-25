package dashboard

import (
	"encoding/csv"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/toolcall"
)

// usageRun stores a run of f's project and records skills as what it used. The
// run's usage is dated as the run was reported.
func (e *env) usageRun(f runFix, skills ...store.SkillUsage) string {
	e.t.Helper()
	id := e.addRun(f)
	if err := e.st.RecordUsage(ctx, id, skills); err != nil {
		e.t.Fatalf("RecordUsage: %v", err)
	}
	return id
}

// usageSkill is a skill's usage with every count reported.
func usageSkill(skill, verdict string, in, out int64) store.SkillUsage {
	zero := int64(0)
	return store.SkillUsage{Skill: skill, Verdict: verdict, In: in, Out: out, CacheRead: &zero, CacheWrite: &zero, Reasoning: &zero}
}

// usageFixture stores usage on three repositories: acme/widgets (on, two
// reviews, 1,160 tokens), acme/old (in no config, one review, 200 tokens) and
// acme/payments (on, nothing).
func (e *env) usageFixture() {
	e.t.Helper()
	now := e.clock.now()
	e.usageRun(runFix{project: "acme/widgets", number: 1, head: head('1'), at: now.Add(-48 * time.Hour), title: "Add login",
		webURL: "https://gitlab.example.com/acme/widgets/-/merge_requests/1", model: "m1", provider: "anthropic"},
		usageSkill("security", "no_blocking_issues", 800, 100), usageSkill("style", "no_blocking_issues", 200, 60))
	e.usageRun(runFix{project: "acme/widgets", number: 2, head: head('2'), at: now.Add(-2 * time.Hour), title: "Refactor",
		model: "m2", incremental: true},
		usageSkill("security", "failed", 0, 0))
	e.usageRun(runFix{project: "acme/old", projectID: 50, number: 3, head: head('3'), at: now.Add(-3 * time.Hour), model: "m1"},
		usageSkill("security", "no_blocking_issues", 150, 50))
}

func TestUsageOverviewForAdmins(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.usageFixture()
	got := getJSON[UsageOverviewView](e, e.operator(), "/api/admin/usage")

	if got.Days != 30 {
		t.Errorf("days = %d, want the default 30", got.Days)
	}
	if got.Reviews != 3 || got.Tokens.In != 1150 || got.Tokens.Out != 210 || got.Tokens.Unknown != 0 {
		t.Errorf("totals = %+v over %d reviews; want 1150 in, 210 out, 3 reviews", got.Tokens, got.Reviews)
	}
	if len(got.Repositories) != 2 {
		t.Fatalf("repositories = %+v; want the two with usage", got.Repositories)
	}
	first, second := got.Repositories[0], got.Repositories[1]
	if first.Instance != "main" || first.Project != "acme/widgets" || !first.SwitchedOn || first.Reviews != 2 || first.Tokens.In != 1000 || first.Tokens.Out != 160 {
		t.Errorf("first = %+v; want acme/widgets, switched on, busiest", first)
	}
	if second.Project != "acme/old" || second.SwitchedOn || second.Reviews != 1 {
		t.Errorf("second = %+v; want acme/old, not switched on", second)
	}
	wantDays(t, "overview", got.Daily, 30, 2)
}

// wantDays checks daily is every day of the period, oldest first, and that
// used of them have tokens.
func wantDays(t *testing.T, what string, daily []UsageDayView, days, used int) {
	t.Helper()
	n := 0
	for i, d := range daily {
		if i > 0 && daily[i-1].Day >= d.Day {
			t.Errorf("%s: daily is not oldest first at %s", what, d.Day)
		}
		if d.Tokens != (UsageTokensView{}) {
			n++
		}
	}
	if len(daily) != days || n != used {
		t.Errorf("%s: %d days, %d with tokens; want %d and %d", what, len(daily), n, days, used)
	}
}

// wantModelsAddUp checks the tokens of models add up to total: no model is left
// out or counted twice.
func wantModelsAddUp(t *testing.T, what string, models []UsageNamedView, total UsageTokensView) {
	t.Helper()
	var sum int64
	for _, m := range models {
		sum += m.Tokens.Total
	}
	if sum != total.Total {
		t.Errorf("%s: the models add up to %d tokens, the total is %d", what, sum, total.Total)
	}
}

// With nothing used, every list is an empty array.
func TestUsageOverviewIsEmptyWithNoUsage(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	rec := e.get(e.operator(), "/api/admin/usage")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/admin/usage = %d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), `"repositories":[]`) || !strings.Contains(rec.Body.String(), `"models":[]`) {
		t.Errorf("body %s lacks an empty repositories list", rec.Body)
	}
	wantDays(t, "overview", decode[UsageOverviewView](t, rec, "overview", http.StatusOK).Daily, 30, 0)
}

// A repository's switch is read by instance and the path ignoring case.
func TestUsageOverviewSwitchedOnIgnoresCase(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.usageRun(runFix{project: "Acme/Widgets", projectID: 77, number: 1, head: head('1')}, usageSkill("security", "no_blocking_issues", 1, 1))
	got := getJSON[UsageOverviewView](e, e.operator(), "/api/admin/usage")
	if len(got.Repositories) != 1 || !got.Repositories[0].SwitchedOn {
		t.Errorf("repositories = %+v; want Acme/Widgets switched on as acme/widgets is", got.Repositories)
	}
}

// Usage is for admins: anyone else gets the 404 of a path that is not there.
func TestUsageIsForAdmins(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.usageFixture()
	viewer := e.signInRole(store.RoleViewer)

	unknown := e.get(viewer, "/api/no-such-route")
	unknownRepo := e.get(viewer, "/api/repositories/main/acme/nothing/usage")
	for target, want := range map[string]string{
		"/api/admin/usage":                          unknown.Body.String(),
		"/api/repositories/main/acme/widgets/usage": unknownRepo.Body.String(),
	} {
		rec := e.get(viewer, target)
		if rec.Code != http.StatusNotFound || rec.Body.String() != want {
			t.Errorf("GET %s as a viewer = %d %s; want 404 %s", target, rec.Code, rec.Body, want)
		}
	}
}

func TestUsageBadDays(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	c := e.operator()
	for _, target := range []string{"/api/admin/usage", "/api/repositories/main/acme/widgets/usage"} {
		for _, q := range []string{"?days=0", "?days=91", "?days=x", "?days="} {
			rec := e.get(c, target+q)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "days must be a number from 1 to 90") {
				t.Errorf("GET %s%s = %d %s; want 400", target, q, rec.Code, rec.Body)
			}
		}
		for _, q := range []string{"", "?days=1", "?days=90"} {
			wantCode(t, e.get(c, target+q), "GET "+target+q, http.StatusOK)
		}
	}
}

// A shorter period leaves out what is older.
func TestUsageOverviewDays(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.usageFixture()
	got := getJSON[UsageOverviewView](e, e.operator(), "/api/admin/usage?days=1")
	if got.Days != 1 || got.Reviews != 2 || got.Tokens.In != 150 {
		t.Errorf("days=1: days %d, reviews %d, tokens %+v; want the two reviews of the last day", got.Days, got.Reviews, got.Tokens)
	}
}

func TestUsageOfARepository(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.usageFixture()
	now := e.clock.now()
	// Three small reviews and one far above their median: an outlier.
	for i, n := range []int64{10, 10, 10, 1000} {
		e.usageRun(runFix{project: "acme/payments", number: int64(20 + i), head: head(byte('a' + i)), at: now.Add(-time.Hour), title: "Payments " + string(rune('A'+i)),
			webURL: "javascript:alert(1)", model: "m1"},
			usageSkill("security", "no_blocking_issues", n, 0))
	}
	// A review with no result: counted as wasted, its tokens unknown.
	e.addRun(runFix{project: "acme/payments", number: 30, head: head('9'), failure: "the Job ran out of memory", outcome: OutcomeFailed, at: now.Add(-time.Hour)})

	c := e.operator()
	got := getJSON[UsageRepositoryView](e, c, "/api/repositories/main/acme/widgets/usage")
	if got.Days != 30 {
		t.Errorf("days %d; want 30", got.Days)
	}
	// The run of !2 on the last day used no tokens.
	wantDays(t, "repository", got.Daily, 30, 1)
	// acme/widgets: !1 has 2 skills and !2 has 1 (of 0 tokens): 2 runs.
	if got.Platform != "gitlab" || got.Reviews != 2 || !strings.HasSuffix(got.WebURL, "/acme/widgets") || got.MoreMergeRequests {
		t.Errorf("platform %q, reviews %d, webURL %q, more %v; want gitlab, 2, an address of acme/widgets, false",
			got.Platform, got.Reviews, got.WebURL, got.MoreMergeRequests)
	}
	if len(got.Skills) != 2 || got.Skills[0].Name != "security" || got.Skills[0].Tokens.In != 800 || got.Skills[0].Runs != 2 || got.Skills[0].Failed != 1 {
		t.Errorf("skills = %+v; want security first with 2 runs, 1 failed", got.Skills)
	}
	if len(got.Models) != 2 || got.Models[0].Name != "m1" || got.Models[0].Runs != 1 || got.Models[1].Name != "m2" {
		t.Errorf("models = %+v; want m1 then m2", got.Models)
	}
	if got.Models[0].Provider != "anthropic" || got.Models[1].Provider != "" || got.Skills[0].Provider != "" {
		t.Errorf("providers = %q, %q, skill %q; want anthropic, none for a run without one, none for a skill",
			got.Models[0].Provider, got.Models[1].Provider, got.Skills[0].Provider)
	}
	if len(got.MergeRequests) != 2 || got.MergeRequests[0].IID != 1 || got.MergeRequests[0].Title != "Add login" ||
		got.MergeRequests[0].WebURL == "" || got.MergeRequests[0].Reviews != 1 {
		t.Errorf("mergeRequests = %+v; want !1 first, with its title and address", got.MergeRequests)
	}
	if m := got.MergeRequests[0].Models; len(m) != 1 || m[0] != (UsageModelView{Provider: "anthropic", Model: "m1"}) {
		t.Errorf("!1 models = %+v; want anthropic's m1", m)
	}
	if m := got.MergeRequests[1].Models; len(m) != 1 || m[0] != (UsageModelView{Model: "m2"}) {
		t.Errorf("!2 models = %+v; want m2 with no provider", m)
	}
	if got.Wasted.Failed.In != 0 || got.Wasted.RerunCount != 0 || got.Wasted.NoResult != 0 {
		t.Errorf("wasted = %+v; want no waste on acme/widgets", got.Wasted)
	}
	if got.FullMedian == nil || *got.FullMedian != 1160 || got.IncrementalMedian == nil || *got.IncrementalMedian != 0 {
		t.Errorf("medians = %v, %v; want 1160 for the full review and 0 for the incremental one", got.FullMedian, got.IncrementalMedian)
	}
	if got.Outliers == nil || len(got.Outliers) != 0 {
		t.Errorf("outliers = %+v; want an empty list", got.Outliers)
	}

	pay := getJSON[UsageRepositoryView](e, c, "/api/repositories/main/acme/payments/usage")
	if pay.FullMedian == nil || *pay.FullMedian != 10 || pay.IncrementalMedian != nil {
		t.Errorf("payments medians = %v, %v; want a full one of 10", pay.FullMedian, pay.IncrementalMedian)
	}
	if len(pay.Outliers) != 1 || pay.Outliers[0].Total != 1000 || pay.Outliers[0].IID != 23 || pay.Outliers[0].Incremental || pay.Outliers[0].RunID == "" {
		t.Fatalf("payments outliers = %+v; want the review of 1000 tokens on !23", pay.Outliers)
	}
	if _, err := time.Parse(time.RFC3339, pay.Outliers[0].At); err != nil {
		t.Errorf("outlier at = %q: %v", pay.Outliers[0].At, err)
	}
	if pay.Wasted.NoResult != 1 {
		t.Errorf("payments wasted = %+v; want 1 review with no result", pay.Wasted)
	}
	for _, mr := range pay.MergeRequests {
		if mr.WebURL != "" {
			t.Errorf("merge request %+v: an address that is not http(s) must be empty", mr)
		}
	}
}

// A repository that is not switched on has no page, whatever it used; one
// with no usage has empty lists.
func TestUsageOfARepositoryWithNone(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.usageFixture()
	c := e.operator()
	wantCode(t, e.get(c, "/api/repositories/main/acme/old/usage"), "a repository that is not switched on", http.StatusNotFound)

	rec := e.get(c, "/api/repositories/gh/acme/widgets/usage")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET usage of gh/acme/widgets = %d %s", rec.Code, rec.Body)
	}
	wantDays(t, "no project", decode[UsageRepositoryView](t, rec, "no project", http.StatusOK).Daily, 30, 0)
	for _, want := range []string{`"skills":[]`, `"models":[]`, `"mergeRequests":[]`, `"outliers":[]`, `"fullMedian":null`, `"incrementalMedian":null`, `"reviews":0`, `"platform":"github"`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("body %s lacks %s", rec.Body, want)
		}
	}
}

// A cell a spreadsheet would read as a formula is written as text.
func TestCSVCell(t *testing.T) {
	for in, want := range map[string]string{"": "", "acme/widgets": "acme/widgets", "=cmd": "'=cmd", "+1": "'+1", "-x": "'-x", "@a": "'@a",
		"\tx": "'\tx", "\rx": "'\rx", "a=b": "a=b"} {
		if got := csvCell(in); got != want {
			t.Errorf("csvCell(%q) = %q, want %q", in, got, want)
		}
	}
}

const csvHeader = "reported_at,instance,repository,merge_request,trigger,incremental,model,skill,verdict," +
	"tokens_in,tokens_out,cache_read,cache_write,reasoning,findings,blocking,provider,source,tokens"

func csvRows(t *testing.T, rec *httptest.ResponseRecorder) [][]string {
	t.Helper()
	rows, err := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	if err != nil {
		t.Fatalf("body %q is not CSV: %v", rec.Body, err)
	}
	return rows
}

func TestUsageCSV(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.usageFixture()
	// A skill whose pergent reported no cache counts, and a name that a
	// spreadsheet would read as a formula.
	e.usageRun(runFix{project: "acme/widgets", number: 4, head: head('4'), at: e.clock.now().Add(-time.Hour), title: "=HYPERLINK(\"x\")", model: "=m", provider: "=p"},
		store.SkillUsage{Skill: "+skill", Verdict: "has_blocking_issues", In: 7, Out: 3, Findings: 2, Blocking: 1})
	rec := e.get(e.operator(), "/api/admin/usage.csv?days=30")

	if rec.Code != http.StatusOK {
		t.Fatalf("GET usage.csv = %d %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/csv; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); cd != `attachment; filename="pergent-usage-30d.csv"` {
		t.Errorf("Content-Disposition = %q", cd)
	}
	rows := csvRows(t, rec)
	if got := strings.Join(rows[0], ","); got != csvHeader {
		t.Errorf("header = %s, want %s", got, csvHeader)
	}
	// Three runs and four skills in the fixture, and the new one.
	if len(rows) != 1+5 {
		t.Fatalf("%d rows, want the header and 5: %v", len(rows), rows)
	}
	for _, r := range rows[1:] {
		if len(r) != 19 || r[17] != store.SourceGlobal {
			t.Errorf("row %v has %d cells, want 19 and source global", r, len(r))
		}
	}
	// Oldest first: the first review of acme/widgets, two days ago.
	first := rows[1]
	if first[1] != "main" || first[2] != "acme/widgets" || first[3] != "1" || first[4] != "push" || first[5] != "false" ||
		first[6] != "m1" || first[7] != "security" || first[9] != "800" || first[10] != "100" || first[11] != "0" {
		t.Errorf("first row = %v", first)
	}
	if _, err := time.Parse(time.RFC3339, first[0]); err != nil || !strings.HasSuffix(first[0], "Z") {
		t.Errorf("reported_at = %q, want RFC 3339 in UTC", first[0])
	}
	last := rows[5]
	if last[16] != "'=p" {
		t.Errorf("last provider = %q, want the formula as text", last[16])
	}
	if first[16] != "anthropic" {
		t.Errorf("first provider = %q, want anthropic", first[16])
	}
	if last[6] != "'=m" || last[7] != "'+skill" || last[11] != "" || last[12] != "" || last[13] != "" || last[14] != "2" || last[15] != "1" {
		t.Errorf("last row = %v; want the formulas as text and empty cache and reasoning counts", last)
	}
	if strings.Contains(rec.Body.String(), "HYPERLINK") || strings.Contains(rec.Body.String(), "Add login") {
		t.Errorf("the body holds a title: %s", rec.Body)
	}
}

// A new column goes last, provider, source and then tokens, so a script reading the
// others by position keeps working.
func TestUsageCSVAddsColumnsLast(t *testing.T) {
	old := []string{"reported_at", "instance", "repository", "merge_request", "trigger", "incremental", "model",
		"skill", "verdict", "tokens_in", "tokens_out", "cache_read", "cache_write", "reasoning", "findings", "blocking"}
	want := append(slices.Clone(old), "provider", "source", "tokens")
	if !slices.Equal(usageCSVHeader, want) {
		t.Errorf("header = %v; want %v", usageCSVHeader, want)
	}
}

func TestUsageCSVOfARepository(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.usageFixture()
	c := e.operator()

	rows := csvRows(t, e.get(c, "/api/admin/usage.csv?instance=main&project=acme/widgets"))
	if len(rows) != 1+3 {
		t.Errorf("acme/widgets: %d rows, want the header and 3: %v", len(rows), rows)
	}
	for _, r := range rows[1:] {
		if r[2] != "acme/widgets" {
			t.Errorf("row %v is of another repository", r)
		}
	}
	// A repository without usage, or not stored, is a header alone.
	if rows := csvRows(t, e.get(c, "/api/admin/usage.csv?instance=gh&project=acme/widgets")); len(rows) != 1 {
		t.Errorf("gh/acme/widgets: %v, want the header alone", rows)
	}
	// The period leaves out what is older.
	if rows := csvRows(t, e.get(c, "/api/admin/usage.csv?days=1")); len(rows) != 1+2 {
		t.Errorf("days=1: %v, want the header and 2 rows", rows)
	}
}

// A repository switched off loses its project row but keeps its usage, and
// its export is still its rows.
func TestUsageCSVOfASwitchedOffRepository(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.usageFixture()
	e.exec(`DELETE FROM projects WHERE instance = 'main' AND lower(path) = 'acme/old'`)

	rows := csvRows(t, e.get(e.operator(), "/api/admin/usage.csv?instance=main&project=acme/old"))
	if len(rows) != 1+1 || rows[1][2] != "acme/old" || rows[1][9] != "150" {
		t.Errorf("acme/old: %v, want the header and its one row", rows)
	}
}

func TestUsageCSVBadQuery(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	c := e.operator()
	for _, q := range []string{"?days=0", "?days=91", "?days=x", "?instance=main", "?project=acme/widgets", "?instance=&project=acme/widgets"} {
		wantCode(t, e.get(c, "/api/admin/usage.csv"+q), "usage.csv"+q, http.StatusBadRequest)
	}
}

func TestUsageCSVIsForAdmins(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.usageFixture()
	viewer := e.signInRole(store.RoleViewer)
	unknown := e.get(viewer, "/api/no-such-route")
	rec := e.get(viewer, "/api/admin/usage.csv")
	if rec.Code != http.StatusNotFound || rec.Body.String() != unknown.Body.String() {
		t.Errorf("usage.csv as a viewer = %d %s; want 404 %s", rec.Code, rec.Body, unknown.Body)
	}
}

// usageAPIReview asks for a review of subject under tenant for the client and
// records what it used, reported an hour before the clock.
func (e *env) usageAPIReview(client, tenant, subject string, skills ...store.SkillUsage) string {
	e.t.Helper()
	return e.usageAPIReviewAt(e.clock.now().Add(-time.Hour), client, tenant, subject, skills...)
}

// usageAPIReviewAt is usageAPIReview with its usage reported at at.
func (e *env) usageAPIReviewAt(at time.Time, client, tenant, subject string, skills ...store.SkillUsage) string {
	e.t.Helper()
	id := e.askAPIReview(client, tenant, subject)
	e.exec(`UPDATE runs SET created_at = $2::timestamptz, reported_at = $2::timestamptz WHERE id = $1::uuid`, id, at)
	if err := e.st.RecordUsage(ctx, id, skills); err != nil {
		e.t.Fatalf("RecordUsage: %v", err)
	}
	return id
}

// The overview lists the API clients with their tenants, and its totals are the
// repositories plus the clients: the daily chart's.
func TestUsageOverviewAddsClients(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	c := e.signInOperator()
	e.addAPIClient(c, goodClient(nil))
	e.addAPIClient(c, goodClient(func(m map[string]any) { m["name"] = "quiet" }))
	// Repositories (usageFixture): 3 reviews. In: widgets !1 800+200, widgets !2 0,
	// old !3 150 = 1,150. Out: 100+60, 0, 50 = 210.
	e.usageFixture()
	// fastgateway: acme s1 is 400+100 = 500 in and 50+10 = 60 out, acme s2 is
	// 40 in, beta s1 is 10 in.
	e.usageAPIReview("fastgateway", "acme", "s1", usageSkill("gateway", "no_blocking_issues", 400, 50), usageSkill("style", "no_blocking_issues", 100, 10))
	e.usageAPIReview("fastgateway", "acme", "s2", usageSkill("gateway", "no_blocking_issues", 40, 0))
	e.usageAPIReview("fastgateway", "beta", "s1", usageSkill("gateway", "no_blocking_issues", 10, 0))

	got := getJSON[UsageOverviewView](e, c, "/api/admin/usage")
	// Total: reviews 3 + 3 = 6; in 1,150 + (500+40+10 = 550) = 1,700; out 210 + 60 = 270.
	if got.Reviews != 6 || got.Tokens.In != 1700 || got.Tokens.Out != 270 {
		t.Errorf("totals = %+v over %d reviews; want the repositories' plus the client's: 1700 in, 270 out, 6 reviews", got.Tokens, got.Reviews)
	}
	if len(got.Repositories) != 2 {
		t.Errorf("repositories = %+v, want only the two merge-request ones", got.Repositories)
	}
	if len(got.Clients) != 1 {
		t.Fatalf("clients = %+v, want fastgateway only: a client with no usage is not listed", got.Clients)
	}
	fg := got.Clients[0]
	// Client: 3 reviews; in 500+40+10 = 550; out 60.
	if fg.Name != "fastgateway" || fg.Reviews != 3 || fg.Tokens.In != 550 || fg.Tokens.Out != 60 || fg.MoreTenants != 0 {
		t.Errorf("client = %+v, want fastgateway: 3 reviews, 550 in, 60 out", fg)
	}
	// Tenants: acme 2 reviews, 500+40 = 540 in (550 total tokens beats beta's 10);
	// beta 1 review, 10 in.
	if len(fg.Tenants) != 2 || fg.Tenants[0].Tenant != "acme" || fg.Tenants[0].Reviews != 2 || fg.Tenants[0].Tokens.In != 540 ||
		fg.Tenants[1].Tenant != "beta" || fg.Tenants[1].Reviews != 1 || fg.Tenants[1].Tokens.In != 10 {
		t.Errorf("tenants = %+v, want acme (2 reviews, 540 in) then beta (1 review, 10 in)", fg.Tenants)
	}

	// The models: (anthropic, m1) is !1 of widgets, 800+100+200+60 = 1,160; the
	// rest is old's !3 (200), !2 (0) and the API reviews with no model
	// (500+60 + 40 + 10 = 610). All: 1,970 = 1,700 in + 270 out.
	wantModelsAddUp(t, "overview", got.Models, got.Tokens)
	if len(got.Models) == 0 || got.Models[0].Provider != "anthropic" || got.Models[0].Name != "m1" || got.Models[0].Tokens.Total != 1160 {
		t.Errorf("models = %+v; want anthropic's m1 first, with 1,160", got.Models)
	}

	var in, out int64
	for _, d := range got.Daily {
		in, out = in+d.Tokens.In, out+d.Tokens.Out
	}
	if in != got.Tokens.In || out != got.Tokens.Out {
		t.Errorf("the daily chart adds up to %d in, %d out; the total says %d, %d", in, out, got.Tokens.In, got.Tokens.Out)
	}
}

// With no API usage the clients are an empty array, and a client with more
// tenants than the page lists says how many are left out.
func TestUsageOverviewClientsEmptyAndCapped(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	c := e.signInOperator()
	if body := e.get(c, "/api/admin/usage").Body.String(); !strings.Contains(body, `"clients":[]`) {
		t.Errorf("body %s lacks an empty clients list", body)
	}
	e.addAPIClient(c, goodClient(nil))
	for i := range usageTenantLimit + 3 {
		e.usageAPIReview("fastgateway", fmt.Sprintf("tenant-%03d", i), "s1", usageSkill("gateway", "no_blocking_issues", int64(1000-i), 0))
	}
	got := getJSON[UsageOverviewView](e, c, "/api/admin/usage")
	if len(got.Clients) != 1 || len(got.Clients[0].Tenants) != usageTenantLimit || got.Clients[0].MoreTenants != 3 {
		t.Fatalf("clients = %+v, want one client with %d tenants listed and 3 more", got.Clients, usageTenantLimit)
	}
	if got.Clients[0].Reviews != usageTenantLimit+3 || got.Clients[0].Tenants[0].Tenant != "tenant-000" {
		t.Errorf("client = %+v, want every review counted and the busiest tenant first", got.Clients[0])
	}
}

// Usage tells apart tokens spent on global keys and on teams' keys, per
// repository.
func TestUsageSplitsSource(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	c := e.operator()
	team := e.team("Payments", nil)
	now := e.clock.now()
	global := e.addRun(runFix{project: "acme/widgets", number: 1, head: head('1'), at: now.Add(-2 * time.Hour)})
	teamRun := e.addRun(runFix{project: "acme/widgets", number: 2, head: head('2'), at: now.Add(-time.Hour)})
	e.exec(`UPDATE runs SET model_source = 'team', model_team_id = $2 WHERE id = $1::uuid`, teamRun, team)
	for id, n := range map[string]int64{global: 100, teamRun: 40} {
		if err := e.st.RecordUsage(ctx, id, []store.SkillUsage{usageSkill("security", "no_blocking_issues", n, n/10)}); err != nil {
			t.Fatal(err)
		}
	}
	v := getJSON[UsageOverviewView](e, c, "/api/admin/usage")
	if len(v.Repositories) != 1 || v.Repositories[0].GlobalTokens != 110 || v.Repositories[0].TeamTokens != 44 {
		t.Errorf("repositories = %+v", v.Repositories)
	}
	// The repository's page has the same split, and each CSV row its source.
	if r := getJSON[UsageRepositoryView](e, c, "/api/repositories/main/acme/widgets/usage"); r.GlobalTokens != 110 || r.TeamTokens != 44 {
		t.Errorf("repository usage = %d global, %d team; want 110 and 44", r.GlobalTokens, r.TeamTokens)
	}
	rows := csvRows(t, e.get(c, "/api/admin/usage.csv"))
	if len(rows) != 3 || rows[1][17] != store.SourceGlobal || rows[2][17] != store.SourceTeam {
		t.Errorf("CSV = %v; want the global row, then the team row", rows)
	}
}

// A team's usage is for its maintainers and admins: a viewer of the team gets
// 403, anyone else 404. It counts only the rows the team owned, and
// partialRange says the range starts before the oldest row with an owner team.
func TestTeamUsageAccess(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	now := te.clock.now()
	te.usageRun(runFix{project: "acme/payments", number: 1, head: head('1'), at: now.Add(-10 * day), model: "m1", provider: "anthropic"},
		usageSkill("security", "no_blocking_issues", 5, 1))
	te.usageRun(runFix{project: "acme/payments", number: 2, head: head('2'), at: now.Add(-2 * time.Hour), model: "m2", provider: "openai"},
		usageSkill("security", "no_blocking_issues", 100, 10))
	// Widgets owns acme/widgets; Payments only covers it.
	te.usageRun(runFix{project: "acme/widgets", number: 3, head: head('3'), at: now.Add(-time.Hour), model: "m1", provider: "anthropic"},
		usageSkill("security", "no_blocking_issues", 999, 0))
	usageURL := teamURL(te.payments, "/usage")

	for _, c := range []struct {
		name   string
		cookie *http.Cookie
	}{{"other viewer", te.other}, {"other maintainer", te.otherMaintainer}} {
		t.Run(c.name, func(t *testing.T) {
			wantCode(t, te.get(c.cookie, usageURL), c.name, http.StatusNotFound)
		})
	}
	t.Run("viewer", func(t *testing.T) {
		rec := te.get(te.viewer, usageURL)
		wantCode(t, rec, "viewer", http.StatusForbidden)
		if got := errorOf(t, rec); got != msgTeamUsageRead {
			t.Errorf("viewer: error = %q", got)
		}
	})
	for _, c := range []struct {
		name   string
		cookie *http.Cookie
	}{{"maintainer", te.maintainer}, {"admin", te.admin}} {
		t.Run(c.name, func(t *testing.T) {
			v := decode[TeamUsageView](t, te.get(c.cookie, usageURL), c.name, http.StatusOK)
			if v.Days != 30 {
				t.Errorf("days = %d; want the default 30", v.Days)
			}
			// Widgets' 999 tokens on acme/widgets are not in Payments' answer.
			if v.Tokens.In != 105 || v.Tokens.Out != 11 || v.Reviews != 2 {
				t.Errorf("totals = %+v over %d reviews; want 105 in, 11 out, 2 reviews", v.Tokens, v.Reviews)
			}
			if len(v.Repositories) != 1 || v.Repositories[0] != (TeamUsageRepoView{Instance: "main", Project: "acme/payments",
				Tokens: usageTokens(store.TokenSum{In: 105, Out: 11}), Reviews: 2}) {
				t.Errorf("repositories = %+v; want acme/payments only", v.Repositories)
			}
			if len(v.Models) != 2 || v.Models[0].Name != "m2" || v.Models[1].Name != "m1" || v.Models[1].Tokens.In != 5 {
				t.Errorf("models = %+v; want m2, then m1 with Payments' 5 tokens only", v.Models)
			}
			wantDays(t, "team", v.Daily, 30, 2)
		})
	}
	for _, q := range []string{"?days=0", "?days=91"} {
		t.Run("days"+q, func(t *testing.T) {
			rec := te.get(te.maintainer, usageURL+q)
			wantCode(t, rec, q, http.StatusBadRequest)
			if got := errorOf(t, rec); got != msgBadUsageDays {
				t.Errorf("%s: error = %q", q, got)
			}
		})
	}
	t.Run("partial range", func(t *testing.T) {
		// The oldest owned row is 10 days old.
		if v := decode[TeamUsageView](t, te.get(te.maintainer, usageURL+"?days=90"), "days=90", http.StatusOK); !v.PartialRange || v.Days != 90 {
			t.Errorf("days=90: partialRange = %v, days = %d; want true, 90", v.PartialRange, v.Days)
		}
		v := decode[TeamUsageView](t, te.get(te.maintainer, usageURL+"?days=7"), "days=7", http.StatusOK)
		if v.PartialRange || v.Tokens.In != 100 {
			t.Errorf("days=7: partialRange = %v, tokens %+v; want false and the last row only", v.PartialRange, v.Tokens)
		}
	})
}

// fiveParts is a skill that used all 5 token parts: prompt 600,042, output
// 4,500, total 604,542.
func fiveParts(skill string) store.SkillUsage {
	return store.SkillUsage{Skill: skill, Verdict: "no_blocking_issues", In: 42, Out: 2500,
		CacheRead: ptr(int64(525000)), CacheWrite: ptr(int64(75000)), Reasoning: ptr(int64(2000))}
}

func TestUsageTokensViewComputed(t *testing.T) {
	t.Parallel()
	got := usageTokens(store.TokenSum{In: 42, CacheRead: 525000, CacheWrite: 75000, Out: 2500, Reasoning: 2000})
	if got.Prompt != 600042 || got.Output != 4500 || got.Total != 604542 {
		t.Errorf("prompt %d, output %d, total %d; want 600042, 4500, 604542", got.Prompt, got.Output, got.Total)
	}
	if got.In != 42 || got.Out != 2500 || got.CacheRead != 525000 || got.CacheWrite != 75000 || got.Reasoning != 2000 {
		t.Errorf("the parts = %+v", got)
	}
}

// The usage total and the CSV's last column count all 5 parts.
func TestUsageTotalCountsAllFiveParts(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.usageRun(runFix{project: "acme/widgets", number: 1, head: head('1'), at: e.clock.now().Add(-time.Hour), model: "m1"}, fiveParts("security"))

	c := e.operator()
	got := getJSON[UsageOverviewView](e, c, "/api/admin/usage")
	if got.Tokens.Total != 604542 || got.Tokens.Prompt != 600042 || got.Tokens.Output != 4500 {
		t.Errorf("tokens = %+v; want total 604542", got.Tokens)
	}
	rows := csvRows(t, e.get(c, "/api/admin/usage.csv"))
	if len(rows) != 2 || rows[0][len(rows[0])-1] != "tokens" || rows[1][len(rows[1])-1] != "604542" {
		t.Errorf("csv = %v; want a last column tokens with 604542", rows)
	}
}

// usageNow is the clock of TestUsagePeriodDates.
var usageNow = time.Date(2026, 10, 31, 9, 0, 0, 0, time.UTC)

func TestUsageSince(t *testing.T) {
	t.Parallel()
	for _, clock := range []string{"2026-10-31T00:00:00Z", "2026-10-31T12:00:00Z", "2026-10-31T23:59:59Z", "2026-11-01T06:59:59+07:00"} {
		now, _ := time.Parse(time.RFC3339, clock)
		for days, want := range map[int]string{1: "2026-10-31", 7: "2026-10-25", 30: "2026-10-02", 90: "2026-08-03"} {
			if got := usageSince(now, days).Format(time.RFC3339); got != want+"T00:00:00Z" {
				t.Errorf("usageSince(%s, %d) = %s, want midnight of %s", clock, days, got, want)
			}
		}
	}
}

func TestUsageDaysFillsEmptyDays(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	rows := []store.DayUsage{{Day: since, Tokens: store.TokenSum{In: 5}}, {Day: since.AddDate(0, 0, 6), Tokens: store.TokenSum{Out: 7}}}
	got := usageDays(rows, since, 7)
	if len(got) != 7 || got[0].Day != "2026-10-25" || got[6].Day != "2026-10-31" || got[0].Tokens.In != 5 || got[6].Tokens.Out != 7 {
		t.Fatalf("days = %+v; want 7, 2026-10-25 to 2026-10-31, with both rows", got)
	}
	for _, d := range got[1:6] {
		if d.Tokens != (UsageTokensView{}) {
			t.Errorf("%s has tokens %+v; want none", d.Day, d.Tokens)
		}
	}
	if empty := usageDays(nil, since, 7); len(empty) != 7 || empty[3].Tokens != (UsageTokensView{}) {
		t.Errorf("no rows: %+v; want 7 zero days", empty)
	}
}

func TestUsagePeriodDates(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		query, since, until, problem string
		days                         int
	}{
		{query: "from=2026-10-01&to=2026-10-15", since: "2026-10-01", until: "2026-10-16", days: 15},
		{query: "from=2026-10-31&to=2026-10-31", since: "2026-10-31", until: "2026-11-01", days: 1},
		{query: "from=2025-01-01&to=2025-03-31", since: "2025-01-01", until: "2025-04-01", days: 90},
		{query: "from=2025-01-01&to=2025-04-01", problem: "choose at most 90 days"},
		{query: "from=2026-10-15&to=2026-10-01", problem: "from must be on or before to"},
		{query: "from=2026-10-30&to=2026-11-01", problem: "to cannot be after today (UTC)"},
		{query: "from=2026-10-01", problem: "from and to go together: give both or neither"},
		{query: "to=2026-10-01", problem: "from and to go together: give both or neither"},
		{query: "from=2026-02-30&to=2026-03-01", problem: "from and to must be dates as YYYY-MM-DD"},
		{query: "from=1/10/2026&to=2026-10-15", problem: "from and to must be dates as YYYY-MM-DD"},
		{query: "from=0000-12-31&to=0000-12-31", problem: "from and to must be dates as YYYY-MM-DD"},
		{query: "from=1969-12-31&to=1970-01-01", problem: "from and to must be dates as YYYY-MM-DD"},
		{query: "from=1970-01-01&to=1970-01-01", since: "1970-01-01", until: "1970-01-02", days: 1},
		{query: "days=7&from=2026-10-01&to=2026-10-15", problem: "give days, or from and to, not both"},
		{query: "days=91", problem: msgBadUsageDays},
		{query: "", since: "2026-10-02", until: "2026-11-01", days: 30},
		{query: "days=7", since: "2026-10-25", until: "2026-11-01", days: 7},
	} {
		t.Run(c.query, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/x?"+c.query, nil)
			p, days, problem := usagePeriod(r, usageNow)
			if problem != c.problem {
				t.Fatalf("problem = %q, want %q", problem, c.problem)
			}
			if c.problem != "" {
				return
			}
			if got, want := p.Since.Format(time.DateTime)+" "+p.Until.Format(time.DateTime), c.since+" 00:00:00 "+c.until+" 00:00:00"; got != want || days != c.days {
				t.Errorf("period = %s over %d days, want %s over %d", got, days, want, c.days)
			}
		})
	}
}

// usageReportedAt stores a run of project whose usage is reported exactly at
// at (addRun alone reports it 2 minutes and 10 seconds after at), with a
// security skill that used in and out tokens, on the model m1. A team other
// than 0 paid with its own key.
func (e *env) usageReportedAt(project string, number int64, at time.Time, in, out, team int64) string {
	e.t.Helper()
	id := e.addRun(runFix{project: project, number: number, head: head(byte('a' + number)), at: at, model: "m1"})
	e.exec(`UPDATE runs SET reported_at = $2::timestamptz WHERE id = $1::uuid`, id, at)
	if team != 0 {
		e.exec(`UPDATE runs SET model_source = 'team', model_team_id = $2 WHERE id = $1::uuid`, id, team)
	}
	if err := e.st.RecordUsage(ctx, id, []store.SkillUsage{usageSkill("security", "no_blocking_issues", in, out)}); err != nil {
		e.t.Fatalf("RecordUsage: %v", err)
	}
	return id
}

// A period starts at midnight UTC of its first day, so the whole first day is
// in it.
func TestUsagePeriodKeepsTheWholeFirstDay(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.usageReportedAt("acme/widgets", 1, time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC), 10, 1, 0)
	e.usageReportedAt("acme/widgets", 2, time.Date(2026, 10, 24, 23, 59, 59, 0, time.UTC), 10, 1, 0)
	c := e.operator()
	if got := getJSON[UsageOverviewView](e, c, "/api/admin/usage?days=7"); got.Reviews != 1 || got.Tokens.In != 10 {
		t.Errorf("overview: %d reviews, %+v; want the run at midnight only", got.Reviews, got.Tokens)
	}
	got := getJSON[UsageRepositoryView](e, c, "/api/repositories/main/acme/widgets/usage?days=7")
	if len(got.Skills) != 1 || got.Skills[0].Runs != 1 {
		t.Errorf("repository: skills %+v; want 1 run", got.Skills)
	}
	if rows := csvRows(t, e.get(c, "/api/admin/usage.csv?days=7")); len(rows) != 2 {
		t.Errorf("csv: %v; want the header and 1 row", rows)
	}
}

// A chosen last day ends at midnight UTC after it, in every read the routes
// use: the runs at 23:59:59 are in, those at 00:00:00 are out.
func TestUsageDatesEnd(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	c := e.signInOperator()
	e.addAPIClient(c, goodClient(nil))
	team := e.team("Payments", nil)
	end := time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC)
	last := end.Add(-time.Second)
	// In: !1 is global (100 in, 10 out) and !2 is on a team's key (40 in, 4 out).
	// Out: !3 (global, 5,000 in) and !4 (team, 700 in) are at the end.
	e.usageReportedAt("acme/widgets", 1, last, 100, 10, 0)
	e.usageReportedAt("acme/widgets", 2, time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC), 40, 4, team)
	// !3 is a failed re-run: a read that lost its end would count its tokens as
	// failed and as a re-run.
	rerun := e.addRun(runFix{project: "acme/widgets", number: 3, head: head('3'), at: end, model: "m1"})
	e.exec(`UPDATE runs SET reported_at = $2::timestamptz, trigger = $3 WHERE id = $1::uuid`, rerun, end, store.TriggerRerun)
	if err := e.st.RecordUsage(ctx, rerun, []store.SkillUsage{usageSkill("security", "failed", 5000, 0)}); err != nil {
		t.Fatalf("RecordUsage: %v", err)
	}
	e.usageReportedAt("acme/widgets", 4, end, 700, 0, team)
	// A review with no result: one inside, one created at the end.
	e.addRun(runFix{project: "acme/widgets", number: 5, head: head('5'), failure: "out of memory", outcome: OutcomeFailed, at: last.Add(-time.Hour)})
	e.addRun(runFix{project: "acme/widgets", number: 6, head: head('6'), failure: "out of memory", outcome: OutcomeFailed, at: end})
	// An API client's review on each side.
	e.usageAPIReviewAt(last, "fastgateway", "acme", "in", usageSkill("gateway", "no_blocking_issues", 20, 0))
	e.usageAPIReviewAt(end, "fastgateway", "acme", "out", usageSkill("gateway", "no_blocking_issues", 3000, 0))
	q := "?from=2026-10-10&to=2026-10-15"

	t.Run("overview", func(t *testing.T) {
		got := getJSON[UsageOverviewView](e, c, "/api/admin/usage"+q)
		// 2 repository reviews and 1 API review; 100+40+20 in, 10+4 out.
		if got.Days != 6 || got.Reviews != 3 || got.Tokens.In != 160 || got.Tokens.Out != 14 {
			t.Errorf("%d days, %d reviews, %+v; want 6, 3, 160 in, 14 out", got.Days, got.Reviews, got.Tokens)
		}
		if len(got.Repositories) != 1 || got.Repositories[0].Tokens.In != 140 || got.Repositories[0].Reviews != 2 ||
			got.Repositories[0].GlobalTokens != 110 || got.Repositories[0].TeamTokens != 44 {
			t.Errorf("repositories = %+v; want widgets with 2 reviews, 110 global and 44 team", got.Repositories)
		}
		if len(got.Clients) != 1 || got.Clients[0].Reviews != 1 || got.Clients[0].Tokens.In != 20 {
			t.Errorf("clients = %+v; want 1 review of 20 in", got.Clients)
		}
		wantDays(t, "overview", got.Daily, 6, 2)
		// The models read with no repository: lost ends would add the runs at the end.
		wantModelsAddUp(t, "overview", got.Models, got.Tokens)
	})
	t.Run("repository", func(t *testing.T) {
		got := getJSON[UsageRepositoryView](e, c, "/api/repositories/main/acme/widgets/usage"+q)
		if len(got.Skills) != 1 || got.Skills[0].Runs != 2 || got.Skills[0].Tokens.In != 140 {
			t.Errorf("skills = %+v; want 2 runs of 140 in", got.Skills)
		}
		if len(got.Models) != 1 || got.Models[0].Runs != 2 || got.Models[0].Tokens.In != 140 {
			t.Errorf("models = %+v; want 2 runs of 140 in", got.Models)
		}
		if len(got.MergeRequests) != 2 || got.MergeRequests[0].IID != 1 || got.MergeRequests[1].IID != 2 ||
			len(got.MergeRequests[0].Models) != 1 {
			t.Errorf("mergeRequests = %+v; want !1 and !2 with one model each", got.MergeRequests)
		}
		if got.GlobalTokens != 110 || got.TeamTokens != 44 {
			t.Errorf("split = %d global, %d team; want 110 and 44", got.GlobalTokens, got.TeamTokens)
		}
		// Two full reviews of 110 and 44 tokens: the median is 77. Either run at
		// the end would move it. Neither is above 3 times it.
		if got.FullMedian == nil || *got.FullMedian != 77 || got.IncrementalMedian != nil || len(got.Outliers) != 0 {
			t.Errorf("medians = %v, %v, outliers %+v; want 77, none, none", got.FullMedian, got.IncrementalMedian, got.Outliers)
		}
		if got.Wasted.Failed.In != 0 || got.Wasted.Reruns.In != 0 || got.Wasted.RerunCount != 0 {
			t.Errorf("wasted = %+v; want no failed or re-run tokens: the failed re-run is at the end", got.Wasted)
		}
		if got.Wasted.NoResult != 1 {
			t.Errorf("noResult = %d; want the review before the end only", got.Wasted.NoResult)
		}
		// !1 and !2: the 2 runs at the end are not counted.
		if got.Reviews != 2 {
			t.Errorf("reviews = %d; want 2, not the runs at the end", got.Reviews)
		}
		wantDays(t, "repository", got.Daily, 6, 2)
	})
	t.Run("csv", func(t *testing.T) {
		rec := e.get(c, "/api/admin/usage.csv"+q)
		if rows := csvRows(t, rec); len(rows) != 3 || rows[1][3] != "2" || rows[2][3] != "1" {
			t.Errorf("csv = %v; want the header, then !2 and !1", rows)
		}
		if got := rec.Header().Get("Content-Disposition"); got != `attachment; filename="pergent-usage-2026-10-10-to-2026-10-15.csv"` {
			t.Errorf("Content-Disposition = %q; want it named by the dates", got)
		}
	})
}

// The team route ends a chosen period at midnight UTC after its last day too.
func TestTeamUsageDatesEnd(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	end := time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC)
	te.usageReportedAt("acme/payments", 1, end.Add(-time.Second), 7, 1, 0)
	te.usageReportedAt("acme/payments", 2, end, 900, 0, 0)
	v := decode[TeamUsageView](t, te.get(te.maintainer, teamURL(te.payments, "/usage")+"?from=2026-10-10&to=2026-10-15"), "dates", http.StatusOK)
	if v.Days != 6 || v.Tokens.In != 7 || v.Tokens.Out != 1 || v.Reviews != 1 || len(v.Models) != 1 || v.Models[0].Tokens.In != 7 ||
		len(v.Repositories) != 1 || v.Repositories[0].Tokens.In != 7 {
		t.Errorf("%d days, %+v, %d reviews, models %+v, repositories %+v; want the run before the end only", v.Days, v.Tokens, v.Reviews, v.Models, v.Repositories)
	}
	wantDays(t, "team dates", v.Daily, 6, 1)
}

// lookupUsage stores what a lookup of run used, or a Test when run is "", on
// the global entry m1. number is 0 for a Test, and project "" for one of a
// source of team.
func (e *env) lookupUsage(run, project string, number, team int64, u toolcall.Usage) {
	e.t.Helper()
	l := store.LookupUsage{RunID: run, ProjectPath: project, Entry: store.EntryRef{Source: store.SourceGlobal, ID: "m1"},
		Provider: "anthropic", Model: "lookup-m", Team: team, At: e.clock.now().Add(-time.Hour), Usage: u}
	if project != "" {
		l.MR = store.MRKey{Instance: "main", ProjectID: testID(project), IID: number}
	}
	if err := e.st.AddLookupUsage(ctx, l); err != nil {
		e.t.Fatalf("AddLookupUsage: %v", err)
	}
}

// The total is the repositories, the API clients and the Tests of sources, and
// so are the days and the models. Such a Test is no repository, for the admins
// and for its team.
func TestUsageOverviewAddsUp(t *testing.T) {
	t.Parallel()
	te := newTeamsEnv(t)
	te.addAPIClient(te.admin, goodClient(nil))
	te.usageAPIReview("fastgateway", "acme", "s1", usageSkill("gateway", "no_blocking_issues", 400, 50))
	run := te.usageRun(runFix{project: "acme/payments", number: 1, head: head('1'), at: te.clock.now().Add(-2 * time.Hour), model: "m1"},
		usageSkill("security", "no_blocking_issues", 900, 100))
	te.lookupUsage(run, "acme/payments", 1, 0, toolcall.Usage{In: 70, Out: 30})
	te.lookupUsage("", "acme/payments", 0, 0, toolcall.Usage{In: 10})
	te.lookupUsage("", "", 0, te.payments, toolcall.Usage{In: 2, Out: 1})
	te.lookupUsage("", "", 0, 0, toolcall.Usage{In: 4}) // a global source's

	sum := func(repos, tests int64, days []UsageDayView, models []UsageNamedView, total UsageTokensView, what string) {
		t.Helper()
		var daily int64
		for _, d := range days {
			daily += d.Tokens.Total
		}
		if repos+tests != total.Total || daily != total.Total {
			t.Errorf("%s: the parts add up to %d and the days to %d; the total is %d", what, repos+tests, daily, total.Total)
		}
		wantModelsAddUp(t, what, models, total)
	}

	got := getJSON[UsageOverviewView](te.env, te.admin, "/api/admin/usage")
	if len(got.Repositories) != 1 || got.Repositories[0].Project != "acme/payments" || got.Repositories[0].Tokens.Total != 1110 || got.Repositories[0].Reviews != 1 {
		t.Fatalf("repositories = %+v; want acme/payments alone, with 1110 tokens and 1 review", got.Repositories)
	}
	if len(got.Clients) != 1 || got.Clients[0].Tokens.Total != 450 {
		t.Fatalf("clients = %+v; want fastgateway with 450 tokens", got.Clients)
	}
	if got.Tests.Total != 7 || got.Tokens.Total != 1567 || got.Reviews != 2 {
		t.Errorf("tests = %d, tokens = %d, reviews = %d; want 7, 1567 and 2", got.Tests.Total, got.Tokens.Total, got.Reviews)
	}
	sum(got.Repositories[0].Tokens.Total+got.Clients[0].Tokens.Total, got.Tests.Total, got.Daily, got.Models, got.Tokens, "overview")

	v := decode[TeamUsageView](t, te.get(te.maintainer, teamURL(te.payments, "/usage")), "the team", http.StatusOK)
	if len(v.Repositories) != 1 || v.Repositories[0].Project != "acme/payments" || v.Repositories[0].Tokens.Total != 1110 {
		t.Fatalf("the team's repositories = %+v; want acme/payments alone, with 1110 tokens", v.Repositories)
	}
	if v.Tests.Total != 3 || v.Tokens.Total != 1113 || v.Reviews != 1 {
		t.Errorf("the team's tests = %d, tokens = %d, reviews = %d; want 3, 1113 and 1", v.Tests.Total, v.Tokens.Total, v.Reviews)
	}
	sum(v.Repositories[0].Tokens.Total, v.Tests.Total, v.Daily, v.Models, v.Tokens, "the team")
}
