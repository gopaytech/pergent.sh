package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/instances"
	"github.com/gopaytech/pergent.sh/internal/metrics"
	"github.com/gopaytech/pergent.sh/internal/settings"
	"github.com/gopaytech/pergent.sh/internal/store"
)

func metricsTestLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// startMetrics serves src on 127.0.0.1:0 and returns its address; the server
// is stopped when the test ends.
func startMetrics(t *testing.T, src func(context.Context) (metrics.Snapshot, error)) (addr string, done <-chan struct{}, stop func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() {
		serveMetrics(ln, metricsHandler(src, metricsTestLog()), metricsTestLog())(ctx)
		close(finished)
	}()
	t.Cleanup(func() { cancel(); <-finished })
	return ln.Addr().String(), finished, cancel
}

func metricsGet(t *testing.T, method, url string) (int, string, http.Header) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

// The metrics port answers GET /metrics and nothing else.
func TestMetricsServerServesOnlyMetrics(t *testing.T) {
	addr, _, _ := startMetrics(t, func(context.Context) (metrics.Snapshot, error) {
		s := metrics.New()
		s.Add(metrics.ReviewsNoResultTotal, 3, metrics.Label{Name: "platform_instance", Value: "main"}, metrics.Label{Name: "repository", Value: "acme/widgets"})
		return s, nil
	})
	code, body, header := metricsGet(t, http.MethodGet, "http://"+addr+"/metrics")
	if code != http.StatusOK {
		t.Fatalf("GET /metrics = %d", code)
	}
	if got := header.Get("Content-Type"); got != "text/plain; version=0.0.4; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
	if !strings.Contains(body, "# TYPE pergent_reviews_no_result_total counter\n") ||
		!strings.Contains(body, `pergent_reviews_no_result_total{platform_instance="main",repository="acme/widgets"} 3`+"\n") {
		t.Errorf("body = %q", body)
	}
	for _, p := range []string{"/healthz", "/api/me", "/api/", "/", "/metrics/", "/runs/1/result", "/webhooks/gitlab/main"} {
		if code, _, _ := metricsGet(t, http.MethodGet, "http://"+addr+p); code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, code)
		}
	}
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		if code, _, _ := metricsGet(t, m, "http://"+addr+"/metrics"); code != http.StatusMethodNotAllowed {
			t.Errorf("%s /metrics = %d, want 405", m, code)
		}
	}
}

// A source that fails gives a 500 with nothing in the body.
func TestMetricsServerErrorIs500(t *testing.T) {
	addr, _, _ := startMetrics(t, func(context.Context) (metrics.Snapshot, error) {
		return metrics.Snapshot{}, errors.New("relation run_usage does not exist")
	})
	code, body, _ := metricsGet(t, http.MethodGet, "http://"+addr+"/metrics")
	if code != http.StatusInternalServerError || body != "" {
		t.Errorf("GET /metrics = %d %q, want 500 with no body", code, body)
	}
}

// The loop returns, and the port is released, when its context ends.
func TestMetricsServerStopsWithItsContext(t *testing.T) {
	addr, done, stop := startMetrics(t, func(context.Context) (metrics.Snapshot, error) { return metrics.New(), nil })
	if code, _, _ := metricsGet(t, http.MethodGet, "http://"+addr+"/metrics"); code != http.StatusOK {
		t.Fatalf("GET /metrics = %d", code)
	}
	stop()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the metrics loop did not return after its context ended")
	}
	if _, err := http.Get("http://" + addr + "/metrics"); err == nil {
		t.Error("the metrics port still answers after shutdown")
	}
}

// A port that is taken stops start-up with an error that names metrics_listen.
func TestListenMetricsPortTaken(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	_, err = listenMetrics(taken.Addr().String())
	if err == nil || !strings.Contains(err.Error(), "metrics_listen") {
		t.Errorf("listenMetrics on a taken port = %v, want an error naming metrics_listen", err)
	}
	if ln, err := listenMetrics(""); ln != nil || err != nil {
		t.Errorf("listenMetrics(\"\") = %v, %v; want nil, nil", ln, err)
	}
}

func metricsEff(instance, project string, skills, repoSkills []string) settings.Effective {
	return settings.Effective{Instance: instance, Project: project, Skills: skills, RepoSkills: repoSkills}
}

func metricsText(t *testing.T, s metrics.Snapshot) string {
	t.Helper()
	var b strings.Builder
	if err := metrics.Write(&b, s); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// A review with no result is counted by the step it failed at; one that
// failed before a Job existed has no step and is "other", and so is any step
// pergent.sh does not write.
func TestNoResultMetricHasStep(t *testing.T) {
	on := []settings.Effective{metricsEff("main", "acme/widgets", []string{"security"}, nil)}
	totals := store.MetricsTotals{NoResult: []store.NoResultTotal{
		{Instance: "main", Project: "acme/widgets", Step: "", Reviews: 1},
		{Instance: "main", Project: "acme/widgets", Step: "clone", Reviews: 2},
		{Instance: "main", Project: "acme/widgets", Step: "starting", Reviews: 3},
		{Instance: "main", Project: "acme/widgets", Step: "review", Reviews: 4},
		{Instance: "main", Project: "acme/widgets", Step: "delivery", Reviews: 5},
		{Instance: "main", Project: "acme/widgets", Step: "unknown", Reviews: 6},
		{Instance: "main", Project: "acme/widgets", Step: "made up by a bug", Reviews: 7},
	}}
	out := metricsText(t, snapshotOf(totals, on, nil))
	for _, want := range []string{
		`pergent_reviews_no_result_total{platform_instance="main",repository="acme/widgets",step="clone"} 2`,
		`pergent_reviews_no_result_total{platform_instance="main",repository="acme/widgets",step="starting"} 3`,
		`pergent_reviews_no_result_total{platform_instance="main",repository="acme/widgets",step="review"} 4`,
		`pergent_reviews_no_result_total{platform_instance="main",repository="acme/widgets",step="delivery"} 5`,
		`pergent_reviews_no_result_total{platform_instance="main",repository="acme/widgets",step="unknown"} 6`,
		// "" and the step nobody writes are one series.
		`pergent_reviews_no_result_total{platform_instance="main",repository="acme/widgets",step="other"} 8`,
	} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("missing %s\nin:\n%s", want, out)
		}
	}
	if strings.Contains(out, "made up") {
		t.Errorf("the page carries a step pergent.sh does not write:\n%s", out)
	}
}

// Repositories not switched on and skills nobody lists collapse into one
// label each, series that collapse are added, and nothing a person wrote
// reaches a label.
func TestSnapshotOfBoundsTheLabels(t *testing.T) {
	zero := store.TokenSum{}
	totals := store.MetricsTotals{
		Tokens: []store.TokenTotal{
			{Instance: "main", Project: "Acme/Widgets", Skill: "security", Model: "m", Tokens: store.TokenSum{In: 10, Out: 2, CacheRead: 5, Reasoning: 1}, Rows: 1},
			// The same repository under another spelling and an older path: one series each way.
			{Instance: "main", Project: "acme/widgets", Skill: "security", Model: "m", Tokens: store.TokenSum{In: 1, Out: 1}, Rows: 1},
			{Instance: "main", Project: "acme/gone", Skill: "security", Model: "m", Tokens: store.TokenSum{In: 100}, Rows: 1},
			{Instance: "main", Project: "acme/old-name", Skill: "security", Model: "m", Tokens: store.TokenSum{In: 200}, Rows: 1},
			{Instance: "main", Project: "acme/widgets", Skill: "typo-skill", Model: "m", Tokens: store.TokenSum{In: 3}, Rows: 1},
			{Instance: "main", Project: "acme/widgets", Skill: "another-skill", Model: "m", Tokens: store.TokenSum{In: 4}, Rows: 1},
			{Instance: "main", Project: "acme/widgets", Skill: "own", Model: "m", Tokens: store.TokenSum{Out: 6}, Rows: 1},
			{Instance: "main", Project: "acme/widgets", Skill: "from-repo", Model: "m", Tokens: store.TokenSum{Out: 7}, Rows: 1},
			{Instance: "other", Project: "acme/widgets", Skill: "security", Model: "m", Tokens: zero, Rows: 1}, // another instance's repository
		},
		Reviews: []store.ReviewTotal{
			{Instance: "main", Project: "acme/widgets", Trigger: "push", Incremental: true, Reviews: 2},
			{Instance: "main", Project: "acme/gone", Trigger: "push", Incremental: true, Reviews: 1},
			{Instance: "main", Project: "acme/old-name", Trigger: "push", Incremental: true, Reviews: 4},
		},
		NoResult: []store.NoResultTotal{
			{Instance: "main", Project: "acme/gone", Step: "clone", Reviews: 2},
			{Instance: "main", Project: "acme/gone", Step: "", Reviews: 1},
		},
		Unfinished: []store.UnfinishedTotal{{Instance: "main", Project: "acme/gone", Superseded: 1}},
		SkillRuns: []store.SkillRunTotal{
			{Instance: "main", Project: "acme/widgets", Skill: "security", Verdict: "failed", Runs: 5},
			// Verdicts that are not pergent's own are one series, whatever the text; so is the fixed impact check's skill name.
			{Instance: "main", Project: "acme/widgets", Skill: "security", Verdict: "maybe", Runs: 2},
			{Instance: "main", Project: "acme/widgets", Skill: "security", Verdict: "see https://evil.example/x", Runs: 3},
			{Instance: "main", Project: "acme/widgets", Skill: "impact", Verdict: "has_blocking_issues", Runs: 4},
		},
		Findings: []store.FindingTotal{{Instance: "main", Project: "acme/widgets", Skill: "security", Blocking: 1, Suggestions: 3}},
		Dismissals: []store.DismissalTotal{
			{Instance: "main", Project: "acme/widgets", Skill: "security", Dismissals: 2},
			{Instance: "main", Project: "", Skill: "", Dismissals: 1},
		},
	}
	on := []settings.Effective{
		metricsEff("main", "acme/Widgets", []string{"security"}, []string{"from-repo"}),
		metricsEff("main", "acme/other", []string{"own"}, nil),
	}
	library := []store.LibrarySkill{{Name: "security"}, {Name: "another-skill"}}
	// "another-skill" is in the library, "own" is a repository's own list,
	// "typo-skill" is in neither.
	out := metricsText(t, snapshotOf(totals, on, library))

	for _, want := range []string{
		// Two spellings of one switched-on repository are one series; the label is the spelling of the list.
		`pergent_tokens_total{platform_instance="main",repository="acme/Widgets",skill="security",model="m",kind="input"} 11`,
		`pergent_tokens_total{platform_instance="main",repository="acme/Widgets",skill="security",model="m",kind="output"} 3`,
		`pergent_tokens_total{platform_instance="main",repository="acme/Widgets",skill="security",model="m",kind="cache_read"} 5`,
		`pergent_tokens_total{platform_instance="main",repository="acme/Widgets",skill="security",model="m",kind="reasoning"} 1`,
		`pergent_tokens_total{platform_instance="main",repository="acme/Widgets",skill="security",model="m",kind="cache_write"} 0`,
		// Two repositories not switched on are one.
		`pergent_tokens_total{platform_instance="main",repository="(switched off)",skill="security",model="m",kind="input"} 300`,
		`pergent_tokens_total{platform_instance="main",repository="acme/Widgets",skill="(other)",model="m",kind="input"} 3`,
		`pergent_tokens_total{platform_instance="main",repository="acme/Widgets",skill="another-skill",model="m",kind="input"} 4`,
		`pergent_tokens_total{platform_instance="main",repository="acme/Widgets",skill="own",model="m",kind="output"} 6`,
		`pergent_tokens_total{platform_instance="main",repository="acme/Widgets",skill="from-repo",model="m",kind="output"} 7`,
		// The same path on another instance is not switched on there.
		`pergent_tokens_total{platform_instance="other",repository="(switched off)",skill="security",model="m",kind="input"} 0`,
		`pergent_reviews_total{platform_instance="main",repository="acme/Widgets",trigger="push",incremental="true"} 2`,
		`pergent_reviews_total{platform_instance="main",repository="(switched off)",trigger="push",incremental="true"} 5`,
		`pergent_reviews_no_result_total{platform_instance="main",repository="(switched off)",step="clone"} 2`,
		`pergent_reviews_no_result_total{platform_instance="main",repository="(switched off)",step="other"} 1`,
		`pergent_reviews_superseded_total{platform_instance="main",repository="(switched off)"} 1`,
		`pergent_skill_runs_total{platform_instance="main",repository="acme/Widgets",skill="security",verdict="failed"} 5`,
		`pergent_skill_runs_total{platform_instance="main",repository="acme/Widgets",skill="security",verdict="(other)"} 5`,
		`pergent_skill_runs_total{platform_instance="main",repository="acme/Widgets",skill="impact",verdict="has_blocking_issues"} 4`,
		`pergent_findings_total{platform_instance="main",repository="acme/Widgets",skill="security",severity="blocking"} 1`,
		`pergent_findings_total{platform_instance="main",repository="acme/Widgets",skill="security",severity="suggestion"} 3`,
		`pergent_findings_dismissed{platform_instance="main",repository="acme/Widgets",skill="security"} 2`,
		`pergent_findings_dismissed{platform_instance="main",repository="(switched off)",skill="(other)"} 1`,
	} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("missing %s\nin:\n%s", want, out)
		}
	}
	for _, bad := range []string{"acme/gone", "acme/old-name", "typo-skill", "evil.example", "maybe", `repository="acme/widgets"`} {
		if strings.Contains(out, bad) {
			t.Errorf("the page names %q:\n%s", bad, out)
		}
	}
	// A series is listed once: no line repeats.
	seen := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "pergent_") {
			continue
		}
		series := line[:strings.LastIndex(line, " ")]
		if seen[series] {
			t.Errorf("series listed twice: %s", series)
		}
		seen[series] = true
	}
}

type fakeMetricsStore struct {
	totals  store.MetricsTotals
	library []store.LibrarySkill
	err     error
}

func (f fakeMetricsStore) MetricsTotals(context.Context) (store.MetricsTotals, error) {
	return f.totals, f.err
}
func (f fakeMetricsStore) LibrarySkills(context.Context, store.SkillScope) ([]store.LibrarySkill, error) {
	return f.library, f.err
}

type fakeRepos struct {
	on  []settings.Effective
	err error
}

func (f fakeRepos) List(context.Context) ([]settings.Effective, error) { return f.on, f.err }

func TestMetricsSourceReadsAllThree(t *testing.T) {
	st := fakeMetricsStore{
		totals:  store.MetricsTotals{Dismissals: []store.DismissalTotal{{Instance: "main", Project: "acme/widgets", Skill: "security", Dismissals: 1}}},
		library: []store.LibrarySkill{{Name: "security"}},
	}
	snap, err := metricsSource(st, fakeRepos{on: []settings.Effective{metricsEff("main", "acme/widgets", nil, nil)}}, nil)(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if out := metricsText(t, snap); !strings.Contains(out, `pergent_findings_dismissed{platform_instance="main",repository="acme/widgets",skill="security"} 1`+"\n") {
		t.Errorf("page = %s", out)
	}
	boom := errors.New("boom")
	if _, err := metricsSource(fakeMetricsStore{err: boom}, fakeRepos{}, nil)(context.Background()); !errors.Is(err, boom) {
		t.Errorf("a failing store gave %v, want its error", err)
	}
	if _, err := metricsSource(st, fakeRepos{err: boom}, nil)(context.Background()); !errors.Is(err, boom) {
		t.Errorf("a failing repository list gave %v, want its error", err)
	}
}

// The cache and reasoning counts are unknown, never zero: with no row of a
// group reporting them their series are absent, and with some rows reporting
// them the sum of those stands. A count that is known stands also when its row
// lacks another one.
func TestSnapshotOfLeavesOutUnknownCounts(t *testing.T) {
	on := []settings.Effective{metricsEff("main", "acme/widgets", []string{"security", "style", "docs"}, nil)}
	totals := store.MetricsTotals{Tokens: []store.TokenTotal{
		// Two rows, both from an older pergent.
		{Instance: "main", Project: "acme/widgets", Skill: "security", Model: "m", Tokens: store.TokenSum{In: 10, Out: 2, Unknown: 2}, Rows: 2},
		// Three rows, one of which did not report.
		{Instance: "main", Project: "acme/widgets", Skill: "style", Model: "m", Tokens: store.TokenSum{In: 30, Out: 3, CacheRead: 8, CacheWrite: 4, Reasoning: 2, Unknown: 1}, Rows: 3},
		// A row that reported zeros: the series are there, with 0.
		{Instance: "main", Project: "acme/widgets", Skill: "docs", Model: "m", Tokens: store.TokenSum{In: 1, Out: 1}, Rows: 1},
		// A row with cache_read alone: the other two are not known.
		{Instance: "main", Project: "acme/widgets", Skill: "knowledge-lookup", Model: "m", Tokens: store.TokenSum{In: 9, Out: 1, CacheRead: 6, Unknown: 1}, Rows: 1},
	}}
	out := metricsText(t, snapshotOf(totals, on, nil))
	series := func(skill, kind string) string {
		return `pergent_tokens_total{platform_instance="main",repository="acme/widgets",skill="` + skill + `",model="m",kind="` + kind + `"}`
	}
	for _, kind := range []string{"input", "output"} {
		if !strings.Contains(out, series("security", kind)) {
			t.Errorf("security: %s is missing:\n%s", kind, out)
		}
	}
	for _, kind := range []string{"reasoning", "cache_read", "cache_write"} {
		if strings.Contains(out, series("security", kind)) {
			t.Errorf("security: %s is written though no row reported it:\n%s", kind, out)
		}
	}
	for kind, n := range map[string]string{"input": "30", "output": "3", "reasoning": "2", "cache_read": "8", "cache_write": "4"} {
		if want := series("style", kind) + " " + n + "\n"; !strings.Contains(out, want) {
			t.Errorf("style: missing %q in:\n%s", want, out)
		}
	}
	for _, kind := range []string{"reasoning", "cache_read", "cache_write"} {
		if want := series("docs", kind) + " 0\n"; !strings.Contains(out, want) {
			t.Errorf("docs: a reported zero must be written, missing %q in:\n%s", want, out)
		}
	}
	if want := series("knowledge-lookup", "cache_read") + " 6\n"; !strings.Contains(out, want) {
		t.Errorf("knowledge-lookup: missing %q in:\n%s", want, out)
	}
	for _, kind := range []string{"reasoning", "cache_write"} {
		if strings.Contains(out, series("knowledge-lookup", kind)) {
			t.Errorf("knowledge-lookup: %s is written though no row reported it:\n%s", kind, out)
		}
	}
}

// An API client's metrics carry the client's name and one more label, and
// never a tenant: a tenant is the caller's own customer, and the number of
// them is the caller's to grow.
func TestAPIMetricsHaveClientLabel(t *testing.T) {
	totals := store.MetricsTotals{
		APIReviews: []store.APIReviewTotal{
			{Client: "fastgateway", Result: "no_blocking", Reviews: 5},
			{Client: "fastgateway", Result: "blocking", Reviews: 2},
			{Client: "fastgateway", Result: "nothing_reviewed", Reviews: 1},
			{Client: "fastgateway", Result: "failed", Reviews: 3},
			{Client: "fastgateway", Result: "superseded", Reviews: 4},
			// A result this code does not know is one series, whatever the text.
			{Client: "fastgateway", Result: "see https://evil.example/x", Reviews: 1},
			{Client: "fastgateway", Result: "approved", Reviews: 2},
			{Client: "other", Result: "failed", Reviews: 1},
		},
		APITokens: []store.APITokenTotal{
			{Client: "fastgateway", Tokens: store.TokenSum{In: 100, Out: 20, CacheRead: 5, Reasoning: 1}, Rows: 2},
			// Rows that did not report the apart counts leave those series out.
			{Client: "other", Tokens: store.TokenSum{In: 7, Out: 3, Unknown: 1}, Rows: 1},
		},
		APICallbacks: []store.APICallbackTotal{
			{Client: "fastgateway", Outcome: "delivered", Count: 9},
			{Client: "fastgateway", Outcome: "failed_attempt", Count: 4},
			{Client: "fastgateway", Outcome: "gave_up", Count: 1},
			{Client: "fastgateway", Outcome: "made up by a bug", Count: 6},
		},
	}
	snap := snapshotOf(totals, nil, nil)

	allowed := map[string]string{
		metrics.APIReviewsTotal:   "result",
		metrics.APITokensTotal:    "kind",
		metrics.APICallbacksTotal: "outcome",
	}
	for _, m := range snap.Metrics {
		second, isAPI := allowed[m.Name]
		if !isAPI {
			continue
		}
		if len(m.Samples) == 0 {
			t.Errorf("%s has no samples", m.Name)
		}
		for _, s := range m.Samples {
			if len(s.Labels) != 2 || s.Labels[0].Name != "client" || s.Labels[1].Name != second {
				t.Errorf("%s sample has labels %+v, want exactly client and %s", m.Name, s.Labels, second)
			}
		}
	}
	for _, name := range []string{metrics.APIReviewsTotal, metrics.APITokensTotal, metrics.APICallbacksTotal} {
		if _, ok := allowed[name]; !ok {
			t.Fatalf("test does not know %s", name)
		}
	}

	out := metricsText(t, snap)
	for _, want := range []string{
		`pergent_api_reviews_total{client="fastgateway",result="no_blocking"} 5`,
		`pergent_api_reviews_total{client="fastgateway",result="blocking"} 2`,
		`pergent_api_reviews_total{client="fastgateway",result="nothing_reviewed"} 1`,
		`pergent_api_reviews_total{client="fastgateway",result="failed"} 3`,
		`pergent_api_reviews_total{client="fastgateway",result="superseded"} 4`,
		`pergent_api_reviews_total{client="fastgateway",result="(other)"} 3`,
		`pergent_api_reviews_total{client="other",result="failed"} 1`,
		`pergent_api_tokens_total{client="fastgateway",kind="input"} 100`,
		`pergent_api_tokens_total{client="fastgateway",kind="output"} 20`,
		`pergent_api_tokens_total{client="fastgateway",kind="reasoning"} 1`,
		`pergent_api_tokens_total{client="fastgateway",kind="cache_read"} 5`,
		`pergent_api_tokens_total{client="fastgateway",kind="cache_write"} 0`,
		`pergent_api_tokens_total{client="other",kind="input"} 7`,
		`pergent_api_tokens_total{client="other",kind="output"} 3`,
		`pergent_api_callbacks_total{client="fastgateway",outcome="delivered"} 9`,
		`pergent_api_callbacks_total{client="fastgateway",outcome="failed_attempt"} 4`,
		`pergent_api_callbacks_total{client="fastgateway",outcome="gave_up"} 1`,
		`pergent_api_callbacks_total{client="fastgateway",outcome="(other)"} 6`,
	} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("missing %s\nin:\n%s", want, out)
		}
	}
	for _, bad := range []string{"tenant", "evil.example", "made up", `client="other",kind="reasoning"`, `client="other",kind="cache`} {
		if strings.Contains(out, bad) {
			t.Errorf("the page has %q:\n%s", bad, out)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "# TYPE pergent_api_") && !strings.HasSuffix(line, " counter") {
			t.Errorf("%s: an API metric only goes up", line)
		}
	}
}

// Fallbacks are counted by the entries' names, the class and the source of
// the entry that was dropped.
func TestMetricsFallbackTotal(t *testing.T) {
	totals := store.MetricsTotals{Fallbacks: []store.FallbackTotal{
		{From: "Main", To: "Backup", Class: store.ClassQuota, Source: store.SourceGlobal, Count: 2},
		{From: "team-a", To: "none", Class: store.ClassAuth, Source: store.SourceTeam, Count: 1},
		{From: "", To: "none", Class: "made up", Source: "", Count: 1},
	}}
	snap := snapshotOf(totals, nil, nil)
	modelMetrics(&snap, totals, nil)
	out := metricsText(t, snap)
	for _, want := range []string{
		`pergent_model_fallback_total{from_model="Main",to_model="Backup",class="quota",source="global"} 2`,
		`pergent_model_fallback_total{from_model="team-a",to_model="none",class="auth",source="team"} 1`,
		`pergent_model_fallback_total{from_model="(none)",to_model="none",class="(other)",source="(other)"} 1`,
	} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("missing %s\nin:\n%s", want, out)
		}
	}
}

// Each entry with a live mark is one series of 1: a config entry by its name,
// a removed one as "(removed)".
func TestMetricsEntryExhaustedGauge(t *testing.T) {
	totals := store.MetricsTotals{Exhausted: []store.ExhaustedEntry{
		{ID: "11111111-2222-3333-4444-555555555555", Name: "Main", Source: store.SourceGlobal, Class: store.ClassQuota},
		{ID: "config-1", Name: "config-1", Source: store.SourceGlobal, Class: store.ClassBilling},
		{ID: "66666666-7777-8888-9999-000000000000", Name: "66666666-7777-8888-9999-000000000000", Source: store.SourceTeam, Class: store.ClassAuth},
	}}
	entries := []instances.Model{{ID: "config-1", Name: "openai/gpt-fallback", Source: instances.SourceConfig}}
	snap := snapshotOf(totals, nil, nil)
	modelMetrics(&snap, totals, entries)
	out := metricsText(t, snap)
	for _, want := range []string{
		`pergent_model_entry_exhausted{model="Main",source="global",class="quota"} 1`,
		`pergent_model_entry_exhausted{model="openai/gpt-fallback",source="global",class="billing"} 1`,
		`pergent_model_entry_exhausted{model="(removed)",source="team",class="auth"} 1`,
	} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("missing %s\nin:\n%s", want, out)
		}
	}
}

// No key, key prefix or entry ID reaches a label.
func TestMetricsNoKeyInLabels(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	totals := store.MetricsTotals{
		Fallbacks: []store.FallbackTotal{{From: "team-a", To: "team-b", Class: store.ClassQuota, Source: store.SourceTeam, Count: 1}},
		Exhausted: []store.ExhaustedEntry{{ID: id, Name: "team-a", Source: store.SourceTeam, Class: store.ClassQuota},
			{ID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", Name: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", Source: store.SourceGlobal, Class: store.ClassAuth}},
	}
	entries := []instances.Model{{ID: id, Name: "team-a", Key: "sk-team-secret-key", Source: instances.SourceTeam, TeamID: 7}}
	snap := snapshotOf(totals, nil, nil)
	modelMetrics(&snap, totals, entries)
	out := metricsText(t, snap)
	for _, leak := range []string{"sk-team-secret-key", "sk-", id, "aaaaaaaa-bbbb"} {
		if strings.Contains(out, leak) {
			t.Errorf("the page holds %q:\n%s", leak, out)
		}
	}
}

// A dropped attempt is no review: the counts of reviews come from the totals
// that leave them out, and only the fallback counter has them.
func TestMetricsFailureRateIgnoresFellBack(t *testing.T) {
	on := []settings.Effective{metricsEff("main", "acme/widgets", nil, nil)}
	totals := store.MetricsTotals{
		Reviews:   []store.ReviewTotal{{Instance: "main", Project: "acme/widgets", Trigger: "push", Reviews: 1}},
		Fallbacks: []store.FallbackTotal{{From: "a", To: "b", Class: store.ClassQuota, Source: store.SourceGlobal, Count: 3}},
	}
	snap := snapshotOf(totals, on, nil)
	modelMetrics(&snap, totals, nil)
	out := metricsText(t, snap)
	if !strings.Contains(out, `pergent_reviews_total{platform_instance="main",repository="acme/widgets",trigger="push",incremental="false"} 1`+"\n") ||
		strings.Contains(out, "pergent_reviews_no_result_total{") {
		t.Errorf("reviews counted the dropped attempts:\n%s", out)
	}
	if !strings.Contains(out, `pergent_model_fallback_total{from_model="a",to_model="b",class="quota",source="global"} 3`+"\n") {
		t.Errorf("fallbacks missing:\n%s", out)
	}
}

// A scan's tokens are labelled skill="security-scan", for its own model and
// for the other models (security-scan@provider/model), not "(other)".
func TestMetricsScanSkillLabel(t *testing.T) {
	on := []settings.Effective{metricsEff("main", "acme/widgets", []string{"security"}, nil)}
	totals := store.MetricsTotals{Tokens: []store.TokenTotal{
		{Instance: "main", Project: "acme/widgets", Skill: "security-scan", Model: "m", Tokens: store.TokenSum{In: 7}, Rows: 1},
		{Instance: "main", Project: "acme/widgets", Skill: "security-scan@q/sub", Model: "sub", Tokens: store.TokenSum{In: 3}, Rows: 1},
	}}
	out := metricsText(t, snapshotOf(totals, on, nil))
	for _, want := range []string{
		`skill="security-scan",model="m",kind="input"} 7`,
		`skill="security-scan",model="sub",kind="input"} 3`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("metrics lack %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, `skill="(other)"`) || strings.Contains(out, "@q/sub") {
		t.Errorf("a scan's tokens are labelled with another skill:\n%s", out)
	}
}

// A lookup's tokens are labelled skill="knowledge-lookup", not "(other)".
func TestMetricsLookupSkillLabel(t *testing.T) {
	on := []settings.Effective{metricsEff("main", "acme/widgets", []string{"security"}, nil)}
	totals := store.MetricsTotals{Tokens: []store.TokenTotal{
		{Instance: "main", Project: "acme/widgets", Skill: "knowledge-lookup", Model: "m", Tokens: store.TokenSum{In: 7}, Rows: 1},
	}}
	out := metricsText(t, snapshotOf(totals, on, nil))
	if want := `skill="knowledge-lookup",model="m",kind="input"} 7`; !strings.Contains(out, want) {
		t.Errorf("metrics lack %q:\n%s", want, out)
	}
}

// A scan is counted by the status it ended in, an open finding by its
// severity, each under the repository's name; a repository that is switched
// off is "(switched off)", and a status or severity this code does not know
// is "(other)". Rows with the same labels are added.
func TestSnapshotSecurity(t *testing.T) {
	on := []settings.Effective{metricsEff("main", "acme/widgets", nil, nil)}
	totals := store.MetricsTotals{
		SecurityScans: []store.SecurityScanTotal{
			{Instance: "main", Project: "acme/widgets", Status: "complete", Scope: "full", Count: 2},
			{Instance: "main", Project: "acme/widgets", Status: "complete", Scope: "scoped", Count: 3},
			{Instance: "main", Project: "acme/widgets", Status: "failed", Scope: "full", Count: 1},
			{Instance: "main", Project: "acme/gone", Status: "partial", Scope: "full", Count: 4},
			{Instance: "main", Project: "acme/widgets", Status: "queued", Scope: "odd", Count: 5},
		},
		SecurityOpen: []store.SecurityOpenTotal{
			{Instance: "main", Project: "acme/widgets", Severity: "high", Count: 3},
			{Instance: "main", Project: "acme/gone", Severity: "low", Count: 1},
			{Instance: "main", Project: "acme/widgets", Severity: "odd", Count: 2},
		},
	}
	out := metricsText(t, snapshotOf(totals, on, nil))
	for _, want := range []string{
		`pergent_security_scans_total{platform_instance="main",repository="acme/widgets",status="complete",scope="full"} 2`,
		`pergent_security_scans_total{platform_instance="main",repository="acme/widgets",status="complete",scope="scoped"} 3`,
		`pergent_security_scans_total{platform_instance="main",repository="acme/widgets",status="failed",scope="full"} 1`,
		`pergent_security_scans_total{platform_instance="main",repository="(switched off)",status="partial",scope="full"} 4`,
		`pergent_security_scans_total{platform_instance="main",repository="acme/widgets",status="(other)",scope="(other)"} 5`,
		`pergent_security_findings_open{platform_instance="main",repository="acme/widgets",severity="high"} 3`,
		`pergent_security_findings_open{platform_instance="main",repository="(switched off)",severity="low"} 1`,
		`pergent_security_findings_open{platform_instance="main",repository="acme/widgets",severity="(other)"} 2`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("metrics lack %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "acme/gone") {
		t.Errorf("a switched-off repository is named:\n%s", out)
	}
}

// The reviews the sweep queued are counted by instance only: the count names
// no repository, so a switched-off one needs no label of its own.
func TestSnapshotMissedPushes(t *testing.T) {
	totals := store.MetricsTotals{MissedPushes: []store.MissedPushTotal{
		{Instance: "main", Count: 2},
		{Instance: "other", Count: 1},
	}}
	out := metricsText(t, snapshotOf(totals, nil, nil))
	for _, want := range []string{
		`pergent_missed_pushes_total{platform_instance="main"} 2` + "\n",
		`pergent_missed_pushes_total{platform_instance="other"} 1` + "\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("metrics lack %q:\n%s", want, out)
		}
	}
}

// Only the leader reads the database for a scrape. The other pods say that they
// do not lead, and nothing else.
func TestPodMetrics(t *testing.T) {
	leads, calls, boom := false, 0, error(nil)
	page := podMetrics(func() bool { return leads }, func(context.Context) (metrics.Snapshot, error) {
		calls++
		s := metrics.New()
		s.Add(metrics.MissedPushesTotal, 3, metrics.Label{Name: "platform_instance", Value: "main"})
		return s, boom
	})

	snap, err := page(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	text := metricsText(t, snap)
	if !strings.HasSuffix(text, "\npergent_sh_engine_leader 0\n") || strings.Count(text, "# TYPE") != 1 {
		t.Errorf("the page of a pod that does not lead =\n%s\nwant only the leader gauge, with 0", text)
	}
	if calls != 0 {
		t.Errorf("a pod that does not lead read the metrics %d times, want 0", calls)
	}

	leads = true
	if snap, err = page(context.Background()); err != nil {
		t.Fatal(err)
	}
	text = metricsText(t, snap)
	for _, want := range []string{"\npergent_sh_engine_leader 1\n", "\npergent_missed_pushes_total{platform_instance=\"main\"} 3\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("the page of the leader has no %q:\n%s", want, text)
		}
	}
	if got, want := strings.Count(text, "# TYPE"), len(metrics.New().Metrics)+1; got != want {
		t.Errorf("the page of the leader has %d metrics, want %d", got, want)
	}

	boom = errors.New("boom")
	if _, err := page(context.Background()); !errors.Is(err, boom) {
		t.Errorf("the error of the source = %v, want %v", err, boom)
	}
}
