// Package server holds pergent.sh's HTTP routes, so the binary and the
// end-to-end test serve the same ones.
package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/gopaytech/pergent.sh/internal/callback"
	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/instances"
	"github.com/gopaytech/pergent.sh/internal/reviewapi"
	"github.com/gopaytech/pergent.sh/internal/settings"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/syncmap"
	"github.com/gopaytech/pergent.sh/internal/web"
	"github.com/gopaytech/pergent.sh/internal/webhook"
)

// Deps is what the routes need.
type Deps struct {
	Config *config.Config
	// Instances tells which instances exist, the config's and the
	// dashboard's.
	Instances *instances.Registry
	// WebhookSecrets maps a GitLab instance name to its webhook secret.
	WebhookSecrets *syncmap.Map[string]
	// GitHubWebhookSecrets maps a GitHub instance name to its review App's
	// webhook secret.
	GitHubWebhookSecrets *syncmap.Map[string]
	Store                *store.Store
	// Bots tells the webhooks, for a connected instance, the mention that
	// addresses its review bot and the bots whose comments are never
	// commands. Nil turns comment commands off.
	Bots webhook.Bots
	// Wake nudges the engine's loops. May be nil.
	Wake func()
	// CI is told of CI events of repositories that choose jobs: the engine.
	// May be nil.
	CI webhook.CINotifier
	// Now is the clock of the result callback; nil means time.Now.
	Now func() time.Time
	// Dashboard serves /auth/ and /api/. Nil turns the dashboard off.
	Dashboard http.Handler
	// Pages wraps the handler of the web app's pages (dashboard.Pages): with
	// JWT sign-in a page load by someone the proxy has logged in starts a
	// session. Nil serves the pages as they are.
	Pages func(http.Handler) http.Handler
	// SkillFetches records what a skill fetch Job read from a public URL
	// (skillfetch.Fetcher). Nil: no such Job runs, and the route is absent.
	SkillFetches callback.FetchResults
	// ReadinessScans records what a readiness scan Job found in a repository
	// (the engine). Nil, when the dashboard is off: no scan runs, and the
	// route is absent.
	ReadinessScans callback.ScanResults
	// SecurityScans takes a security scan Job's updates and result, and
	// SecuritySources serves the Job its source, at most SecuritySourceLimit
	// bytes (security.max_source_bytes): the engine. Nil, when the dashboard
	// is off: no scan runs, and the routes are absent.
	SecurityScans       callback.SecurityResults
	SecuritySources     callback.SecuritySources
	SecuritySourceLimit int64
	// Graphs takes a graph build Job's post and serves a review Job its
	// code graph (the engine). Nil, when the install keeps no graphs: the
	// routes are absent.
	Graphs callback.GraphResults
	// Reviewers serves a multi review's judge Job its reviewers' results:
	// GET /runs/{id}/reviewers/{n}. Nil leaves the route off.
	Reviewers callback.ReviewerResults
	// Actors serves the runs on Substrate (substrate.Runner). Nil: no run uses
	// Substrate, and both /actors/ routes answer 404.
	Actors ActorBackend
	// ReviewAPI serves /v1/, the review API. Nil, when the dashboard is off:
	// the paths are absent.
	ReviewAPI *reviewapi.Handler
	// Background, when set, counts the work the result callbacks start that
	// outlives its request (the usage writes), so the owner of the store can
	// wait for it before closing or dropping the store. May be nil.
	Background *sync.WaitGroup
	// Ready gives an error when this pod can't serve requests: it asks the
	// database. It is never called twice at the same time. GET /readyz logs the
	// error, so it must hold no secret. Nil: the pod is always ready.
	Ready func(context.Context) error
	Log   *slog.Logger
}

// Routes serves:
//   - POST /webhooks/gitlab/{instance}: GitLab merge request, note, pipeline and
//     job webhooks;
//   - POST /webhooks/github/{instance}: GitHub pull_request, issue_comment and
//     pull_request_review_comment webhooks;
//   - POST /runs/{id}/result: a review Job's result;
//   - POST /runs/{id}/members/{member}/result: a reviewer Job's result;
//   - POST /skill-fetches/{id}/result: the skills a fetch Job read, when
//     SkillFetches is set;
//   - POST /readiness-scans/{id}/result: what a readiness scan Job found,
//     when ReadinessScans is set;
//   - POST /security-scans/{id}/result: a security scan Job's result, and POST
//     /security-scans/{id}/update: the findings it has so far, when
//     SecurityScans is set, and GET /security-scans/{id}/source: the source
//     the Job scans, when SecuritySources is set (each answers another
//     method 405);
//   - POST /graphs/{id}/result: a graph build Job's graph, and GET
//     /runs/{id}/graph: a review Job's code graph, when Graphs is set;
//   - GET /runs/{id}/reviewers/{n}: reviewer n's result for the judge Job of a
//     multi review, when Reviewers is set (401 for a bad token, 404 for no
//     result);
//   - GET /actors/{name}/bundle and POST /actors/{name}/status: the work and the
//     reports of a run on Substrate (404 when Actors is not set);
//   - GET /healthz: 200 "ok";
//   - GET /readyz: 200 "ok", or 503 "not ready" when Ready gives an error;
//   - /v1/: the review API (reviewapi.Handler), when ReviewAPI is set and
//     dashboard.url is configured;
//   - when Dashboard is set and dashboard.url is configured: /auth/ and /api/
//     (the Dashboard handler) and everything else the embedded app. Without
//     them none of /, /api/ and /auth/ exist.
func Routes(d Deps) *http.ServeMux {
	mux := http.NewServeMux()
	// Webhooks accept repositories switched on in the config or the dashboard.
	repos := &settings.Resolver{Config: d.Config, Store: d.Store, Instances: d.Instances}
	var (
		commands   webhook.CommandStore
		projects   webhook.ProjectStore
		deliveries webhook.DeliveryStore
	)
	if d.Store != nil {
		commands, projects, deliveries = d.Store, d.Store, d.Store
	}
	mux.Handle("POST /webhooks/gitlab/{instance}", &webhook.Handler{
		Config: d.Config, Instances: d.Instances, Secrets: d.WebhookSecrets, Queue: d.Store, Repos: repos, Projects: projects, Commands: commands, Bots: d.Bots, Wake: d.Wake, CI: d.CI, Log: d.Log,
	})
	mux.Handle("POST /webhooks/github/{instance}", &webhook.GitHubHandler{
		Config: d.Config, Instances: d.Instances, Secrets: d.GitHubWebhookSecrets, Queue: d.Store, Repos: repos, Projects: projects, Deliveries: deliveries, Commands: commands, Bots: d.Bots, Wake: d.Wake, CI: d.CI, Log: d.Log,
	})
	mux.Handle("POST /runs/{id}/result", &callback.Handler{
		Results: d.Store, Now: d.Now, Wake: d.Wake, Background: d.Background, Log: d.Log,
	})
	mux.Handle("POST /runs/{id}/members/{member}/result", &callback.MemberHandler{
		Members: d.Store, Now: d.Now, Wake: d.Wake, Background: d.Background, Log: d.Log,
	})
	if d.SkillFetches != nil {
		mux.Handle("POST /skill-fetches/{id}/result", &callback.FetchHandler{Fetches: d.SkillFetches, Log: d.Log})
	}
	if d.ReadinessScans != nil {
		mux.Handle("POST /readiness-scans/{id}/result", &callback.ScanHandler{Scans: d.ReadinessScans, Log: d.Log})
	}
	// No method in the patterns: another method gets the handler's 405, not
	// the dashboard's app behind "/".
	if d.SecurityScans != nil {
		mux.Handle("/security-scans/{id}/result", &callback.SecurityHandler{Scans: d.SecurityScans, Log: d.Log})
		mux.Handle("/security-scans/{id}/update", &callback.SecurityUpdateHandler{Scans: d.SecurityScans, Log: d.Log})
	}
	if d.SecuritySources != nil {
		mux.Handle("/security-scans/{id}/source", &callback.SecuritySourceHandler{
			Sources: d.SecuritySources, Limit: d.SecuritySourceLimit, Log: d.Log,
		})
	}
	if d.Graphs != nil {
		mux.Handle("POST /graphs/{id}/result", &callback.GraphHandler{Graphs: d.Graphs, Log: d.Log})
		mux.Handle("GET /runs/{id}/graph", &callback.RunGraphHandler{Graphs: d.Graphs, Log: d.Log})
	}
	if d.Reviewers != nil {
		mux.Handle("GET /runs/{id}/reviewers/{n}", &callback.ReviewersHandler{Reviewers: d.Reviewers, Log: d.Log})
	}
	(&actorHandler{backend: d.Actors, store: d.Store, now: d.Now, log: d.Log}).routes(mux)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "ok")
	})
	mux.Handle("GET /readyz", &readyHandler{ready: d.Ready, log: d.Log})
	if d.ReviewAPI != nil && d.Config != nil && d.Config.DashboardEnabled() {
		d.ReviewAPI.Routes(mux)
	}
	if d.Dashboard != nil && d.Config != nil && d.Config.DashboardEnabled() {
		guarded := noStore(d.Dashboard)
		mux.Handle("/auth/", guarded)
		mux.Handle("/api/", guarded)
		app := web.Handler()
		if d.Pages != nil {
			app = d.Pages(app)
		}
		mux.Handle("/", app)
	}
	return mux
}

// noStore makes every response of h uncacheable and not content-sniffed:
// /api/ and /auth/ answers are per user. The headers are forced when the
// response starts, so a handler (or an error path) can't leave them out; a
// response with no Content-Type gets text/plain instead of being sniffed.
func noStore(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(&noStoreWriter{ResponseWriter: w}, r)
	})
}

type noStoreWriter struct {
	http.ResponseWriter
	started bool
}

func (w *noStoreWriter) start(code int) {
	if w.started {
		return
	}
	w.started = true
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if h.Get("Content-Type") == "" && code != http.StatusNoContent && code != http.StatusNotModified {
		h.Set("Content-Type", "text/plain; charset=utf-8")
	}
}

func (w *noStoreWriter) WriteHeader(code int) {
	// 1xx responses are informational; the real one follows.
	if code >= 200 || code == http.StatusSwitchingProtocols {
		w.start(code)
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *noStoreWriter) Write(b []byte) (int, error) {
	w.start(http.StatusOK)
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the real writer (Flush, etc.).
func (w *noStoreWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
