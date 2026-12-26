package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gopaytech/pergent.sh/internal/instances"
	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/metrics"
	"github.com/gopaytech/pergent.sh/internal/result"
	"github.com/gopaytech/pergent.sh/internal/security"
	"github.com/gopaytech/pergent.sh/internal/settings"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// The labels that stand for what a metric must not name. A repository
// switched off, or a skill nobody lists any more, would otherwise stay in the
// page for as long as the database keeps its usage, and the number of series
// would only grow.
const (
	labelSwitchedOff = "(switched off)"
	labelOtherSkill  = "(other)"
	// labelOtherVerdict stands for a verdict this code does not know: the
	// result is the pergent job's own content, so its text is not a label.
	labelOtherVerdict = "(other)"
	// labelOtherStep stands for a failure before any Job existed (no step)
	// and for a step this code does not know.
	labelOtherStep = "other"
)

// metricsStore is the part of the store the metrics read.
type metricsStore interface {
	MetricsTotals(ctx context.Context) (store.MetricsTotals, error)
	LibrarySkills(ctx context.Context, sc store.SkillScope) ([]store.LibrarySkill, error)
}

// repoLister lists the repositories switched on, from the config and the
// dashboard: the list the usage page calls switched on.
type repoLister interface {
	List(ctx context.Context) ([]settings.Effective, error)
}

// metricsSource returns what a scrape reads: the totals from the database
// with the repository and skill names bounded to what is listed now, and the
// model entries named as entries (nil: none known) names them.
func metricsSource(st metricsStore, repos repoLister, entries func() []instances.Model) func(context.Context) (metrics.Snapshot, error) {
	return func(ctx context.Context) (metrics.Snapshot, error) {
		totals, err := st.MetricsTotals(ctx)
		if err != nil {
			return metrics.Snapshot{}, fmt.Errorf("read the totals: %w", err)
		}
		on, err := repos.List(ctx)
		if err != nil {
			return metrics.Snapshot{}, fmt.Errorf("list the repositories: %w", err)
		}
		library, err := st.LibrarySkills(ctx, store.GlobalLibrary)
		if err != nil {
			return metrics.Snapshot{}, fmt.Errorf("list the skill library: %w", err)
		}
		snap := snapshotOf(totals, on, library)
		var known []instances.Model
		if entries != nil {
			known = entries()
		}
		modelMetrics(&snap, totals, known)
		return snap, nil
	}
}

// podMetrics returns what a scrape of this pod reads: the leader gauge, and on
// the pod that leads also what source returns. So a sum over the pods counts
// nothing twice, and the others ask the database for nothing. Only after a lost
// lease can two pods export them, until the work of the old leader has ended.
func podMetrics(leads func() bool, source func(context.Context) (metrics.Snapshot, error)) func(context.Context) (metrics.Snapshot, error) {
	return func(ctx context.Context) (metrics.Snapshot, error) {
		if !leads() {
			return metrics.Snapshot{Metrics: []metrics.Metric{metrics.Leader(false)}}, nil
		}
		snap, err := source(ctx)
		if err != nil {
			return metrics.Snapshot{}, err
		}
		snap.Metrics = append(snap.Metrics, metrics.Leader(true))
		return snap, nil
	}
}

// The labels of the model chains' metrics for what they must not name.
const (
	labelNoEntry      = "(none)"
	labelRemovedEntry = "(removed)"
	labelOther        = "(other)"
)

// modelMetrics adds the fallbacks and the marked entries to snap. An entry is
// named by its name: a marked entry the store has no row for is named as
// entries names it (the config's), or labelRemovedEntry, never by its ID.
// Class and source are one of the values pergent.sh writes, or labelOther.
func modelMetrics(snap *metrics.Snapshot, t store.MetricsTotals, entries []instances.Model) {
	names := make(map[store.EntryRef]string, len(entries))
	for _, m := range entries {
		src := store.SourceGlobal
		if m.Source == instances.SourceTeam {
			src = store.SourceTeam
		}
		names[store.EntryRef{Source: src, ID: m.ID}] = m.Name
	}
	class := func(v string) string {
		switch v {
		case store.ClassQuota, store.ClassBilling, store.ClassAuth:
			return v
		}
		return labelOther
	}
	source := func(v string) string {
		switch v {
		case store.SourceGlobal, store.SourceTeam:
			return v
		}
		return labelOther
	}
	named := func(v string) string {
		if v == "" {
			return labelNoEntry
		}
		return v
	}
	label := func(name, value string) metrics.Label { return metrics.Label{Name: name, Value: value} }
	for _, u := range t.Fallbacks {
		snap.Add(metrics.ModelFallbackTotal, u.Count, label("from_model", named(u.From)), label("to_model", named(u.To)),
			label("class", class(u.Class)), label("source", source(u.Source)))
	}
	for _, u := range t.Exhausted {
		name := u.Name
		if n, ok := names[store.EntryRef{Source: u.Source, ID: u.ID}]; ok && n != "" {
			name = n
		} else if u.Name == u.ID {
			name = labelRemovedEntry
		}
		snap.Add(metrics.ModelEntryExhausted, 1, label("model", name), label("source", source(u.Source)), label("class", class(u.Class)))
	}
}

type kindCount struct {
	kind string
	n    int64
}

// tokenKinds are the token counts of rows run and skill rows, by kind. Cache
// and reasoning counts are unknown, not zero, for results from an older
// pergent and for a lookup whose provider reported no usage: when no row
// reported them the series are left out. When some did, their sum stands. A
// row is unknown when it lacks one of the three, so a sum above 0 stands also
// when every row is.
func tokenKinds(t store.TokenSum, rows int64) []kindCount {
	kinds := []kindCount{{"input", t.In}, {"output", t.Out}}
	for _, k := range []kindCount{{"reasoning", t.Reasoning}, {"cache_read", t.CacheRead}, {"cache_write", t.CacheWrite}} {
		if t.Unknown < rows || k.n > 0 {
			kinds = append(kinds, k)
		}
	}
	return kinds
}

// snapshotOf turns the totals into the metrics. A repository is named only if
// it is in on (matched ignoring case, as the platforms do, and spelled as on
// has it), and a skill only if the library or a switched-on repository's own
// lists name it, or it is the impact check, a security scan or a knowledge base
// lookup; everything else gets labelSwitchedOff or labelOtherSkill and is added
// to the others with the same labels. A verdict is one of the three pergent
// writes, or labelOtherVerdict. A step is one of the five a failed review
// records, or labelOtherStep.
// No merge request number, title or other text a person wrote is a label.
func snapshotOf(t store.MetricsTotals, on []settings.Effective, library []store.LibrarySkill) metrics.Snapshot {
	type repoKey struct{ instance, project string }
	repos := make(map[repoKey]string, len(on))
	skills := map[string]bool{result.ImpactSkill: true, security.UsageSkill: true, store.KnowledgeLookupSkill: true}
	for _, s := range library {
		skills[s.Name] = true
	}
	for _, e := range on {
		repos[repoKey{e.Instance, strings.ToLower(e.Project)}] = e.Project
		for _, name := range e.Skills {
			skills[name] = true
		}
		for _, name := range e.RepoSkills {
			skills[name] = true
		}
	}
	repo := func(instance, project string) string {
		if name, ok := repos[repoKey{instance, strings.ToLower(project)}]; ok {
			return name
		}
		return labelSwitchedOff
	}
	skill := func(name string) string {
		// A scan's other models are security-scan@provider/model rows: one label.
		if strings.HasPrefix(name, security.UsageSkill+"@") {
			return security.UsageSkill
		}
		if skills[name] {
			return name
		}
		return labelOtherSkill
	}
	verdict := func(v string) string {
		switch v {
		case "no_blocking_issues", "has_blocking_issues", "failed":
			return v
		}
		return labelOtherVerdict
	}
	// result is what an API review ended in: the recorded outcome of a v1
	// verdict, or superseded.
	result := func(v string) string {
		switch v {
		case store.OutcomeNoBlocking, store.OutcomeBlocking, store.OutcomeNothingReviewed, store.OutcomeFailed, store.OutcomeSuperseded:
			return v
		}
		return labelOtherVerdict
	}
	callbackOutcome := func(v string) string {
		switch v {
		case store.CallbackOutcomeDelivered, store.CallbackOutcomeFailedAttempt, store.CallbackOutcomeGaveUp:
			return v
		}
		return labelOtherVerdict
	}
	step := func(v string) string {
		switch v {
		case kube.StepStarting, kube.StepClone, kube.StepReview, kube.StepDelivery, kube.StepUnknown:
			return v
		}
		return labelOtherStep
	}
	label := func(name, value string) metrics.Label { return metrics.Label{Name: name, Value: value} }

	snap := metrics.New()
	for _, u := range t.Tokens {
		base := []metrics.Label{label("platform_instance", u.Instance), label("repository", repo(u.Instance, u.Project)),
			label("skill", skill(u.Skill)), label("model", u.Model)}
		kinds := tokenKinds(u.Tokens, u.Rows)
		for _, k := range kinds {
			snap.Add(metrics.TokensTotal, k.n, append(base[:4:4], label("kind", k.kind))...)
		}
	}
	for _, u := range t.Reviews {
		snap.Add(metrics.ReviewsTotal, u.Reviews, label("platform_instance", u.Instance), label("repository", repo(u.Instance, u.Project)),
			label("trigger", u.Trigger), label("incremental", strconv.FormatBool(u.Incremental)))
	}
	for _, u := range t.NoResult {
		snap.Add(metrics.ReviewsNoResultTotal, u.Reviews, label("platform_instance", u.Instance), label("repository", repo(u.Instance, u.Project)),
			label("step", step(u.Step)))
	}
	for _, u := range t.Unfinished {
		snap.Add(metrics.ReviewsSupersededTotal, u.Superseded, label("platform_instance", u.Instance), label("repository", repo(u.Instance, u.Project)))
	}
	for _, u := range t.SkillRuns {
		snap.Add(metrics.SkillRunsTotal, u.Runs, label("platform_instance", u.Instance), label("repository", repo(u.Instance, u.Project)),
			label("skill", skill(u.Skill)), label("verdict", verdict(u.Verdict)))
	}
	for _, u := range t.Findings {
		base := []metrics.Label{label("platform_instance", u.Instance), label("repository", repo(u.Instance, u.Project)), label("skill", skill(u.Skill))}
		snap.Add(metrics.FindingsTotal, u.Blocking, append(base[:3:3], label("severity", "blocking"))...)
		snap.Add(metrics.FindingsTotal, u.Suggestions, append(base[:3:3], label("severity", "suggestion"))...)
	}
	for _, u := range t.Dismissals {
		snap.Add(metrics.FindingsDismissed, u.Dismissals, label("platform_instance", u.Instance), label("repository", repo(u.Instance, u.Project)),
			label("skill", skill(u.Skill)))
	}
	// An API client's name is its own label: clients are few and only an admin
	// makes one. No tenant, subject or key is a label.
	for _, u := range t.APIReviews {
		snap.Add(metrics.APIReviewsTotal, u.Reviews, label("client", u.Client), label("result", result(u.Result)))
	}
	for _, u := range t.APITokens {
		kinds := tokenKinds(u.Tokens, u.Rows)
		for _, k := range kinds {
			snap.Add(metrics.APITokensTotal, k.n, label("client", u.Client), label("kind", k.kind))
		}
	}
	for _, u := range t.APICallbacks {
		snap.Add(metrics.APICallbacksTotal, u.Count, label("client", u.Client), label("outcome", callbackOutcome(u.Outcome)))
	}
	// A scan's status and a finding's severity are fixed words; a repository
	// is named only while it is switched on, like the review metrics.
	for _, u := range t.SecurityScans {
		snap.Add(metrics.SecurityScansTotal, u.Count, label("platform_instance", u.Instance), label("repository", repo(u.Instance, u.Project)),
			label("status", oneOf(u.Status, store.SecurityComplete, store.SecurityPartial, store.SecurityFailed)),
			label("scope", oneOf(u.Scope, "full", "scoped")))
	}
	for _, u := range t.SecurityOpen {
		snap.Add(metrics.SecurityFindingsOpen, u.Count, label("platform_instance", u.Instance), label("repository", repo(u.Instance, u.Project)),
			label("severity", oneOf(u.Severity, "critical", "high", "medium", "low")))
	}
	// The sweep's reviews are counted by instance only, so no repository is
	// named.
	for _, u := range t.MissedPushes {
		snap.Add(metrics.MissedPushesTotal, u.Count, label("platform_instance", u.Instance))
	}
	return snap
}

// oneOf returns v when it is one of known, else labelOther.
func oneOf(v string, known ...string) string {
	for _, k := range known {
		if v == k {
			return v
		}
	}
	return labelOther
}

// metricsHandler serves GET /metrics and nothing else: any other path is a
// 404, any other method on /metrics a 405. It shares no route with the main
// handler.
func metricsHandler(source func(context.Context) (metrics.Snapshot, error), log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", metrics.Handler(source, log))
	return mux
}

// listenMetrics opens the metrics port before anything is served, so a port
// that is taken stops start-up. An empty addr means metrics are off.
func listenMetrics(addr string) (net.Listener, error) {
	if addr == "" {
		return nil, nil
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen on metrics_listen %s: %w", addr, err)
	}
	return ln, nil
}

// serveMetrics returns a loop that serves handler on ln until ctx is done,
// then shuts down (20 s for requests in flight), as serveUntilDone does. A
// metrics server that fails is logged and ends its loop; it never takes the
// reviews down with it.
func serveMetrics(ln net.Listener, handler http.Handler, log *slog.Logger) func(context.Context) {
	return func(ctx context.Context) {
		srv := &http.Server{
			Handler:           handler,
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       10 * time.Second,
			WriteTimeout:      30 * time.Second,
			ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
		}
		served := make(chan error, 1)
		go func() { served <- srv.Serve(ln) }()
		select {
		case <-ctx.Done():
		case err := <-served:
			log.Error("the metrics server stopped", "error", err.Error())
			return
		}
		sctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := srv.Shutdown(sctx); err != nil {
			log.Warn("metrics server didn't shut down cleanly", "error", err.Error())
		}
	}
}
