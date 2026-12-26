// Command pergent-sh runs pergent code reviews on GitLab merge requests and
// GitHub pull requests as Kubernetes Jobs.
//
//	pergent-sh serve [--config /etc/pergent-sh/config.yaml]
//	pergent-sh admin reset-password <username>
//	pergent-sh fetch-skills --dir <clone> --path <folder> --commit-file <file> --error-file <file> --result-url <url>
//	pergent-sh scan-repo --dir <clone> --commit-file <file> --error-file <file> --input-file <file> --result-url <url>
//	pergent-sh post-graph --work <dir> --out <dir> --result-url <url>
//	pergent-sh get-graph --url <url> --out <file>
//	pergent-sh get-reviewers --base-url <url> --reviewers <n,n,...> --dir <dir>
//
// serve needs DATABASE_URL and PERGENT_SH_SECRET_KEY in the environment, plus
// the LLM key, the GitLab tokens, the GitHub App private keys (or approve
// token) and the webhook secrets the config file names. With dashboard.url
// set it also serves the dashboard.
//
// admin reset-password gives a dashboard password account a new random
// password, printed on stdout, which must be changed at the next sign-in. It
// needs only DATABASE_URL.
//
// fetch-skills runs in a skill fetch Job, not in the pergent.sh pod: it
// posts the skills of a clone of a public URL back to pergent.sh. It needs
// only PERGENT_SH_FETCH_TOKEN.
//
// scan-repo runs in a readiness scan Job, likewise: it scans a clone of one
// repository's default branch and posts what it found back to pergent.sh. It
// needs only PERGENT_SH_SCAN_TOKEN; its input is the file --input-file names.
//
// post-graph runs in a graph build Job and posts the code graph it built; it
// needs only PERGENT_SH_GRAPH_TOKEN. get-graph runs in a review Job and
// downloads the run's code graph; it needs only PERGENT_RESULT_TOKEN.
// get-reviewers runs in a multi review's judge Job and downloads the
// reviewers' results; it needs only PERGENT_RESULT_TOKEN too.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/gopaytech/pergent.sh/internal/callback"
	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/dashboard"
	"github.com/gopaytech/pergent.sh/internal/engine"
	"github.com/gopaytech/pergent.sh/internal/forge/githubforge"
	"github.com/gopaytech/pergent.sh/internal/instances"
	"github.com/gopaytech/pergent.sh/internal/knowledge"
	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/lease"
	"github.com/gopaytech/pergent.sh/internal/mcp"
	"github.com/gopaytech/pergent.sh/internal/reviewapi"
	"github.com/gopaytech/pergent.sh/internal/secretbox"
	"github.com/gopaytech/pergent.sh/internal/server"
	"github.com/gopaytech/pergent.sh/internal/settings"
	"github.com/gopaytech/pergent.sh/internal/skillfetch"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/syncmap"
	"github.com/gopaytech/pergent.sh/internal/toolcall"
	tokenusage "github.com/gopaytech/pergent.sh/internal/usage"
	"github.com/gopaytech/pergent.sh/internal/webhook"
)

const (
	defaultConfigPath = "/etc/pergent-sh/config.yaml"
	// shutdownTimeout is how long the requests in flight get at a stop, and after
	// them those of the metrics server.
	shutdownTimeout = 20 * time.Second
	// shutdownDelayEnv names the variable with the shutdown delay (shutdownDelay).
	// With the longest one, a stop takes up to 15 + 20 + 20 = 55 s, and the chart
	// gives a pod 60 s (terminationGracePeriodSeconds).
	shutdownDelayEnv = "PERGENT_SH_SHUTDOWN_DELAY"
	maxShutdownDelay = 15 * time.Second
	// writeTimeout bounds writing a response. It must leave room above the
	// longest dashboard request (dashboard.AvailableBudget). A Test of the
	// knowledge base takes longer and moves its own deadline.
	writeTimeout = 60 * time.Second
	// sessionPruneEvery is how often the dashboard's expired sessions are
	// deleted.
	sessionPruneEvery = time.Hour
	// auditPruneEvery is how often the audit entries older than
	// auditRetention are deleted.
	auditPruneEvery = time.Hour
	auditRetention  = 90 * 24 * time.Hour
	// commandPruneEvery is how often the finished comment commands older
	// than commandRetention are deleted.
	commandPruneEvery = time.Hour
	commandRetention  = 90 * 24 * time.Hour
	// loginPruneEvery is how often the password attempts that count no more are
	// deleted. They hold client addresses, so they don't stay for long.
	loginPruneEvery = 5 * time.Minute
	// fetchSweepEvery is how often skill fetches that never ended are failed
	// and expired ones deleted.
	fetchSweepEvery = time.Minute
	usage           = "usage: pergent-sh serve [--config <path>]\n       pergent-sh admin reset-password <username>\n" +
		"       pergent-sh fetch-skills --dir <clone> [--path <folder>] --commit-file <file> --error-file <file> --result-url <url>\n" +
		"       pergent-sh scan-repo --dir <clone> --commit-file <file> --error-file <file> --input-file <file> --result-url <url>\n" +
		"       pergent-sh post-graph --work <dir> --out <dir> --result-url <url>\n" +
		"       pergent-sh get-graph --url <url> --out <file>\n" +
		"       pergent-sh get-reviewers --base-url <url> --reviewers <n,n,...> --dir <dir>"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	cmd, err := parseArgs(os.Args[1:], os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	switch cmd.name {
	case "reset-password":
		os.Exit(resetPassword(ctx, cmd.username, os.Stdout, os.Stderr))
	case "fetch-skills":
		os.Exit(runFetchSkills(ctx, cmd.fetch, os.Stderr))
	case "scan-repo":
		os.Exit(runScanRepo(ctx, cmd.scan, os.Stderr))
	case "post-graph":
		os.Exit(runPostGraph(ctx, cmd.postGraph, os.Stderr))
	case "get-graph":
		os.Exit(runGetGraph(ctx, cmd.getGraph, os.Stderr))
	case "get-reviewers":
		os.Exit(runGetReviewers(ctx, *cmd.getReviewers, os.Stderr))
	}
	if err := serve(ctx, cmd.configPath, log); err != nil {
		log.Error("pergent-sh stopped", "error", err.Error())
		os.Exit(1)
	}
}

// command is what the arguments ask for: name "serve", with configPath,
// "reset-password", with username, "fetch-skills", with fetch, or "scan-repo",
// with scan.
type command struct {
	name       string
	configPath string
	username   string
	fetch      fetchOptions
	scan       scanOptions
	postGraph  postGraphOptions
	getGraph   getGraphOptions

	// getReviewers is a pointer: its slice would make command not comparable.
	getReviewers *getReviewersOptions
}

// parseArgs reads "serve [--config <path>]", "admin reset-password
// <username>", "fetch-skills <flags>" or "scan-repo <flags>".
func parseArgs(args []string, stderr io.Writer) (cmd command, err error) {
	if len(args) == 0 {
		return command{}, errors.New(usage)
	}
	switch args[0] {
	case "serve":
		fs := flag.NewFlagSet("serve", flag.ContinueOnError)
		fs.SetOutput(stderr)
		path := fs.String("config", defaultConfigPath, "path to the config file")
		if err := fs.Parse(args[1:]); err != nil {
			return command{}, err
		}
		if fs.NArg() > 0 {
			return command{}, fmt.Errorf("unexpected argument %q\n%s", fs.Arg(0), usage)
		}
		return command{name: "serve", configPath: *path}, nil
	case "admin":
		if len(args) != 3 || args[1] != "reset-password" || args[2] == "" {
			return command{}, errors.New(usage)
		}
		return command{name: "reset-password", username: args[2]}, nil
	case "fetch-skills":
		o, err := parseFetchArgs(args[1:], stderr)
		if err != nil {
			return command{}, err
		}
		return command{name: "fetch-skills", fetch: o}, nil
	case "scan-repo":
		o, err := parseScanArgs(args[1:], stderr)
		if err != nil {
			return command{}, err
		}
		return command{name: "scan-repo", scan: o}, nil
	case "post-graph":
		o, err := parsePostGraphArgs(args[1:], stderr)
		if err != nil {
			return command{}, err
		}
		return command{name: "post-graph", postGraph: o}, nil
	case "get-graph":
		o, err := parseGetGraphArgs(args[1:], stderr)
		if err != nil {
			return command{}, err
		}
		return command{name: "get-graph", getGraph: o}, nil
	case "get-reviewers":
		o, err := parseGetReviewersArgs(args[1:], stderr)
		if err != nil {
			return command{}, err
		}
		return command{name: "get-reviewers", getReviewers: &o}, nil
	}
	return command{}, errors.New(usage)
}

// warnTimeouts logs, once each, the timeouts in cfg that are short for their
// step limit, and the config keys that are ignored now (the instances' OAuth
// client). They are not errors: the review may still finish in time, and an
// old config must not stop reviews.
func warnTimeouts(cfg *config.Config, log *slog.Logger) {
	for _, w := range config.TimeoutWarnings(cfg) {
		log.Warn("job timeout may be too short", "config", w)
	}
	for _, w := range config.DeprecatedWarnings(cfg) {
		log.Warn("config key is ignored", "config", w)
	}
}

// setupID names the config file and the image that a pod runs with. Pods that
// agree on both have the same one (engine.Engine.Setup). The zero byte marks
// where the config ends.
func setupID(config []byte, image string) string {
	h := sha256.New()
	h.Write(config)
	h.Write([]byte{0})
	h.Write([]byte(image))
	return hex.EncodeToString(h.Sum(nil))
}

// serve starts pergent.sh and runs it until ctx is done. Anything wrong with
// the config, the secrets, the database, or a GitLab token or GitHub App or
// token of an instance in the config stops it before it serves; secrets are
// never part of the error. An instance added in the dashboard that can't be
// connected is logged and shown in "Needs attention" instead.
func serve(ctx context.Context, configPath string, log *slog.Logger) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	warnTimeouts(cfg, log)
	configFile, err := os.ReadFile(configPath)
	if err != nil {
		return fmt.Errorf("read config: %w", err)
	}

	dbURL, err := requireEnv("DATABASE_URL")
	if err != nil {
		return err
	}
	key, err := requireEnv("PERGENT_SH_SECRET_KEY")
	if err != nil {
		return err
	}
	box, err := secretbox.New(key)
	if err != nil {
		return fmt.Errorf("PERGENT_SH_SECRET_KEY: %w", err)
	}
	delay, err := shutdownDelay()
	if err != nil {
		return err
	}
	// The config's llm: block must have its key; an LLM set in the dashboard
	// is read from the database below.
	if _, err := readLLMKey(cfg); err != nil {
		return err
	}
	// So is the OIDC client secret of a dashboard.sign_in in the file: with the
	// variable unset every sign-in would fail at the token endpoint.
	if err := checkSignInSecret(cfg); err != nil {
		return err
	}

	st, err := store.Open(ctx, dbURL)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		return err
	}
	leaseStore, err := store.OpenForLease(ctx, dbURL)
	if err != nil {
		return err
	}
	defer leaseStore.Close()
	// Dismissals made before their finding's details were stored get them
	// from the stored results. Not a migration: a result of an odd shape
	// must not keep the server from starting, and neither may a slow one: it
	// is given 2 minutes, and one that does not finish is tried again at the next start.
	backfillCtx, cancelBackfill := context.WithTimeout(ctx, 2*time.Minute)
	n, err := st.BackfillDismissals(backfillCtx, time.Now().AddDate(0, 0, -90))
	cancelBackfill()
	if err != nil {
		log.Error("filling in the details of earlier dismissals failed", "error", err.Error())
	} else if n > 0 {
		log.Info("filled in the details of earlier dismissals", "count", n)
	}
	if err := checkSkills(ctx, cfg, st, log); err != nil {
		return err
	}
	if cfg.DashboardEnabled() {
		if err := dashboard.Bootstrap(ctx, st, cfg, time.Now(), log); err != nil {
			return err
		}
	}

	reg := instances.New(cfg, st, box)
	reg.SetLog(log)
	if err := reg.LoadLLM(ctx); err != nil {
		return err
	}
	conn := &connector{
		reg: reg, store: st, log: log,
		platforms:   syncmap.New[engine.Platform](nil),
		gitlabHooks: syncmap.New[string](nil),
		githubHooks: syncmap.New[string](nil),
		githubRepos: func(instance string) githubforge.Repos { return engine.GitHubRepos(st, instance) },
	}
	if cfg.DashboardEnabled() {
		conn.sources = syncmap.New[dashboard.RepoSource](nil)
		conn.catalogs = syncmap.New[dashboard.RepoCatalog](nil)
	}
	restCfg, err := kubeConfig()
	if err != nil {
		return err
	}
	clientset, dyn, err := kubeClients(restCfg)
	if err != nil {
		return err
	}

	launcher := &kube.Launcher{Client: clientset, Namespace: cfg.Jobs.Namespace}
	// Always there, also with the switch off or the dashboard off: a run that
	// started on Substrate is watched and ended there.
	substrateRunner, substrateChecks := newSubstrate(cfg, clientset, dyn, st, log)
	// One client for every request to the MCP servers of the knowledge base.
	mcpClient := mcp.NewClient(version())
	// And one for the requests to the models that look up docs.
	models := toolcall.NewClient()
	// draining ends the long requests of the dashboard when the server shuts down.
	draining, drain := context.WithCancel(context.WithoutCancel(ctx))
	defer drain()
	// The name tells the engine its own signals from those of the other pods.
	pod := holderName()
	started, err := st.Now(ctx)
	if err != nil {
		return fmt.Errorf("read the clock of the database: %w", err)
	}
	eng := &engine.Engine{
		Pod:            pod,
		Started:        started,
		Setup:          setupID(configFile, os.Getenv("PERGENT_SH_IMAGE")),
		Store:          st,
		Config:         cfg,
		Instances:      reg,
		Platforms:      conn.platforms,
		WebhookSecrets: conn.gitlabHooks,
		Launcher:       launcher,
		Substrate:      substrateRunner,
		Box:            box,
		Knowledge: func(redact func(string) string) engine.KnowledgeLookup {
			return &knowledge.Lookup{Models: models, MCP: mcpClient, Redact: redact, Log: log}
		},
		Log: log,
		// An instance removed in the dashboard is taken out of use once the
		// engine has finished removing it.
		OnInstanceRemoved: conn.Disconnect,
	}
	// A request can come to any pod, and only the leader runs the loops. What
	// HTTP asks of a loop goes through front, which reaches the leader.
	front := engine.NewFront(ctx, eng)
	var (
		fetcher      *skillfetch.Fetcher
		fetchResults callback.FetchResults
		scanResults  callback.ScanResults
		secResults   callback.SecurityResults
		secSources   callback.SecuritySources
		graphs       callback.GraphResults
		api          *reviewapi.Handler
	)
	if cfg.DashboardEnabled() {
		// The readiness scans need the dashboard too (it shows and asks for
		// them), and the same image to send their result back.
		eng.Scans = true
		eng.ScanImage = os.Getenv("PERGENT_SH_IMAGE")
		// true means the chart set securityJobEgress.cidrs: scan Jobs may
		// reach the network, so security scans can be turned on.
		eng.SecurityEgress = os.Getenv("PERGENT_SH_SECURITY_EGRESS") == "true"
		eng.SecurityImage = cfg.Jobs.SecurityImage
		// A scan Job downloads its source through pergent.sh, read with the
		// instance's review bot or App, and posts its result back.
		eng.Archives = conn.archiveReader
		secResults, secSources = eng, eng
		scanResults = eng
		// Code graphs need the graphs volume and the graph image (the chart's
		// graphs.enabled sets both); a repository turns them on in the
		// dashboard.
		eng.GraphDir, eng.GraphImage = os.Getenv("PERGENT_SH_GRAPHS_DIR"), os.Getenv("PERGENT_SH_GRAPH_IMAGE")
		if eng.GraphsOn() {
			graphs = eng
		}
		// Skills are installed from a connected instance's repositories with
		// its review bot or App, the reader the dashboard has for it, and
		// from a public URL by a Job, which needs pergent.sh's own image
		// (PERGENT_SH_IMAGE, set by the chart) to send them back.
		fetcher = &skillfetch.Fetcher{Store: st, Readers: conn.sourceReader, Secrets: reg.HeldSecrets,
			CallbackBase: cfg.CallbackURL, Now: time.Now, Log: log,
			Launcher: launcher, Namespace: cfg.Jobs.Namespace, GitImage: cfg.Jobs.Image, Image: os.Getenv("PERGENT_SH_IMAGE")}
		fetchResults = fetcher
		// The review API is on with the dashboard: its clients are made there.
		api = &reviewapi.Handler{Store: st, Box: box, Models: reg, Wake: front.Wake, Log: log}
	}
	dash, err := newDashboard(dashboard.Options{
		Config: cfg, Instances: reg, Connector: conn, Store: st, SecretKey: key, Log: log,
		Sources: conn.sources, Catalogs: conn.catalogs, ReconcileSoon: front.ReconcileSoon,
		ReconcileReposSoon: front.ReconcileReposSoon,
		// The engine queues the readiness scans (eng.Scans is on whenever
		// the dashboard is) and rechecks them after a skill setting is saved.
		Wake: front.Wake, Fetcher: fetcher, Readiness: front, Graphs: front,
		// Start scan and Cancel on the Security tab.
		SecurityScans: eng,
		// Connect, Test and Save of a knowledge source.
		MCP: mcpClient,
		// A Test also asks a model.
		Models: models, Stopping: draining,
		// The Substrate switch in Global settings asks this what stops it.
		// Nothing is checked at startup.
		SubstrateProblems: substrateChecks.problems,
		// Removing an API client ends its live reviews: their Jobs go, or their
		// actors.
		DeleteJob: eng.DeleteAgentJob,
		// Send test callback goes the way a real callback does: the engine's
		// sender and client, which never follows a redirect.
		SendCallback: func(ctx context.Context, url string, body []byte, delivery string, secrets ...string) store.CallbackAttempt {
			return engine.SendCallback(ctx, eng.CallbackClient, url, body, delivery, secrets...)
		},
	})
	if err != nil {
		return err
	}
	// A change of sign-in in the config file, or a rollback, shows only now:
	// end the OIDC and JWT sessions the settings in force no longer vouch for
	// before anything is served.
	// A database that hangs must not hang startup with it: the sweep gets 30
	// seconds, and a failure stops startup.
	if dash != nil {
		sweepCtx, cancel := context.WithTimeout(ctx, endStaleSessionsTimeout)
		err := endStaleSSOSessions(sweepCtx, dash.EndStaleSSOSessions, log)
		cancel()
		if err != nil {
			return err
		}
	}
	// Connecting reaches GitLab and GitHub: a config instance that doesn't
	// work stops startup; one added in the dashboard is recorded instead.
	if err := conn.connectAll(ctx); err != nil {
		return err
	}
	handler := server.Routes(server.Deps{
		Config: cfg, Instances: reg, WebhookSecrets: conn.gitlabHooks, GitHubWebhookSecrets: conn.githubHooks,
		Store: st, Reviewers: st, Bots: commandBots(conn.platforms), Wake: front.Wake, CI: eng, Dashboard: dashboardHandler(dash), Pages: dashboardPages(dash),
		SkillFetches: fetchResults, ReadinessScans: scanResults, Graphs: graphs, ReviewAPI: api, Log: log,
		SecurityScans: secResults, SecuritySources: secSources, SecuritySourceLimit: cfg.Security.MaxSourceBytes,
		Actors: substrateRunner,
		// On the normal pool: a pod that gets no connection of it can't serve
		// requests either.
		Ready: st.Ping,
	})
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.Listen, err)
	}
	// The metrics port is opened here too, so a port that is taken stops
	// start-up. Its handler is its own: /metrics is never on the main one.
	metricsLn, err := listenMetrics(cfg.MetricsListen)
	if err != nil {
		_ = ln.Close()
		return err
	}
	log.Info("pergent-sh serving", "listen", cfg.Listen, "repositories", len(cfg.Repositories),
		"dashboard", cfg.DashboardEnabled())
	// leaderLoops run only on the pod that holds the lease.
	// Engine.Run reconciles first, in its own goroutine, so a slow GitLab
	// at startup never keeps the routes down.
	leaderLoops := []func(context.Context){eng.Run}
	// The API reviews' callbacks have a loop of their own, so a slow
	// callback URL never holds up a review.
	leaderLoops = append(leaderLoops, eng.RunCallbacks)
	// loops run on every pod. Two pods that delete the same old rows do no harm.
	var loops []func(context.Context)
	// The audit log is kept 90 days, whether the dashboard is on or not
	// (the reset-password command records there too).
	pruneOld := pruneAudit(st.PruneAudit, time.Now, log)
	loops = append(loops, func(ctx context.Context) { every(ctx, auditPruneEvery, pruneOld) })
	pruneCmds := pruneCommands(st.PruneCommands, time.Now, log)
	loops = append(loops, func(ctx context.Context) { every(ctx, commandPruneEvery, pruneCmds) })
	pruneHooks := pruneDeliveries(st.PruneDeliveries, time.Now, log)
	loops = append(loops, func(ctx context.Context) { every(ctx, commandPruneEvery, pruneHooks) })
	// Also with no dashboard: it can have been on before.
	pruneLogins := pruneLoginAttempts(st.PruneLoginAttempts, log)
	loops = append(loops, func(ctx context.Context) { every(ctx, loginPruneEvery, pruneLogins) })
	// What the other pods store and ask for. The first reload comes when the pod
	// listens: a change can come between connectAll and then.
	follow := &podSync{listen: st.Listen, hear: eng.Hear, wakeAll: eng.WakeAll,
		reload: newReloader(reg, dash, log).run, connect: newConnecter(reg, conn, log).run,
		every: reloadEvery, retry: listenRetry, log: log}
	loops = append(loops, follow.run)
	// Results stored before usage was recorded are read here, after the
	// server listens: parsing each (up to 10 MB) must never hold up startup.
	// It runs again in each term, which is harmless: each step takes only the
	// rows that are still left, and marks them in the same transaction.
	leaderLoops = append(leaderLoops, func(ctx context.Context) {
		// A review panel a main build left in flight is queued again as a
		// single review first, so the fill below never reads its members.
		eng.RecoverLegacyPanels(ctx)
		if n := tokenusage.Backfill(ctx, st, log); n > 0 {
			log.Info("recorded the usage of earlier reviews", "runs", n)
		}
		if n := tokenusage.BackfillReviewMembers(ctx, st, log); n > 0 {
			log.Info("recorded the usage of earlier multi review reviewers", "members", n)
		}
	})
	if eng.Scans {
		leaderLoops = append(leaderLoops, eng.RunScans)
		// The security scans have a loop of their own. It runs whenever the
		// dashboard is on, so scans queued or running still end after Start
		// scan is turned off.
		leaderLoops = append(leaderLoops, eng.RunSecurityScans)
	}
	if eng.GraphsOn() {
		log.Info("code graphs on", "dir", eng.GraphDir, "image", eng.GraphImage)
		leaderLoops = append(leaderLoops, eng.RunGraphs)
	}
	if metricsLn != nil {
		log.Info("serving metrics", "listen", cfg.MetricsListen)
		source := metricsSource(st, &settings.Resolver{Config: cfg, Store: st, Instances: reg}, reg.AllModels)
		loops = append(loops, serveMetrics(metricsLn, metricsHandler(podMetrics(eng.Leads, source), log), log))
	}
	if dash != nil {
		prune := pruneSessions(dash.Auth.PruneSessions, time.Now, log)
		loops = append(loops, func(ctx context.Context) { every(ctx, sessionPruneEvery, prune) })
		sweep := sweepFetches(fetcher.Sweep, log)
		loops = append(loops, func(ctx context.Context) { every(ctx, fetchSweepEvery, sweep) })
	}
	// Also with one replica: the engine writes only under a lease.
	elector := &lease.Elector{Store: leaseStore, Holder: pod, Log: log}
	lead := leadWith(eng, leaderLoops...)
	elect := func(ctx context.Context) { elector.Run(ctx, lead) }
	return serveUntilDone(ctx, ln, handler, elect, together(loops...), delay, drain, log)
}

// version is the version Go recorded in this binary, which an MCP server sees.
// It is "(devel)" in a build that knows no tag.
func version() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "(devel)"
}

// newDashboard builds the dashboard when dashboard.url is set, and returns
// nil, nil when it isn't. Its Skills & instructions view and "add
// repository" picker use each instance's review bot or review App (the
// platform's Forge), which the connector gives it as instances connect;
// switching a repository on or off asks the engine for a reconcile of that
// repository (o.ReconcileSoon).
func newDashboard(o dashboard.Options) (*dashboard.Dashboard, error) {
	if !o.Config.DashboardEnabled() {
		return nil, nil
	}
	return dashboard.New(o)
}

// dashboardHandler is d's routes, or nil (no dashboard) when d is nil.
func dashboardHandler(d *dashboard.Dashboard) http.Handler {
	if d == nil {
		return nil
	}
	return d.Handler()
}

// dashboardPages is d's wrapper for the web app's pages (JWT sign-in), or nil
// when d is nil.
func dashboardPages(d *dashboard.Dashboard) func(http.Handler) http.Handler {
	if d == nil {
		return nil
	}
	return d.Pages
}

// pruneSessions returns a pass that deletes the dashboard sessions that can
// no longer be used (prune is dashboard.Auth.PruneSessions). It only
// touches the database; a failure is logged and tried again next time.
func pruneSessions(prune func(context.Context, time.Time) (int, error), now func() time.Time, log *slog.Logger) func(context.Context) {
	return func(ctx context.Context) {
		n, err := prune(ctx, now())
		switch {
		case err != nil && ctx.Err() == nil:
			log.Warn("couldn't prune dashboard sessions", "error", err.Error())
		case n > 0:
			log.Info("pruned dashboard sessions", "sessions", n)
		}
	}
}

// sweepFetches returns a pass that fails the skill fetches that never ended
// and deletes the expired ones (sweep is skillfetch.Fetcher.Sweep). It only
// touches the database; a failure is logged and tried again next time.
func sweepFetches(sweep func(context.Context) error, log *slog.Logger) func(context.Context) {
	return func(ctx context.Context) {
		if err := sweep(ctx); err != nil && ctx.Err() == nil {
			log.Warn("couldn't sweep the skill fetches", "error", err.Error())
		}
	}
}

// pruneCommands returns a pass that deletes the finished comment commands
// older than commandRetention (prune is store.Store.PruneCommands). It only
// touches the database; a failure is logged and tried again next time.
func pruneCommands(prune func(context.Context, time.Time) (int, error), now func() time.Time, log *slog.Logger) func(context.Context) {
	return func(ctx context.Context) {
		n, err := prune(ctx, now().Add(-commandRetention))
		switch {
		case err != nil && ctx.Err() == nil:
			log.Warn("couldn't prune the comment commands", "error", err.Error())
		case n > 0:
			log.Info("pruned the comment commands", "commands", n)
		}
	}
}

// pruneDeliveries returns a pass that deletes the webhook deliveries too old
// to be accepted (prune is store.Store.PruneDeliveries). It only touches the
// database; a failure is logged and tried again next time.
func pruneDeliveries(prune func(context.Context, time.Time) (int, error), now func() time.Time, log *slog.Logger) func(context.Context) {
	return func(ctx context.Context) {
		n, err := prune(ctx, now().Add(-webhook.DeliveryRetention))
		switch {
		case err != nil && ctx.Err() == nil:
			log.Warn("couldn't prune the webhook deliveries", "error", err.Error())
		case n > 0:
			log.Info("pruned the webhook deliveries", "deliveries", n)
		}
	}
}

// pruneLoginAttempts returns a pass that deletes the password attempts that
// count no more (prune is store.Store.PruneLoginAttempts, on the clock of
// Postgres). It only touches the database; a failure is logged and tried again
// next time.
func pruneLoginAttempts(prune func(context.Context, time.Duration) (int, error), log *slog.Logger) func(context.Context) {
	return func(ctx context.Context) {
		n, err := prune(ctx, dashboard.LoginWindow)
		switch {
		case err != nil && ctx.Err() == nil:
			log.Warn("couldn't prune the password attempts", "error", err.Error())
		case n > 0:
			log.Info("pruned the password attempts", "attempts", n)
		}
	}
}

// pruneAudit returns a pass that deletes the audit entries older than
// auditRetention (prune is store.Store.PruneAudit). It only touches the
// database; a failure is logged and tried again next time.
func pruneAudit(prune func(context.Context, time.Time) (int, error), now func() time.Time, log *slog.Logger) func(context.Context) {
	return func(ctx context.Context) {
		n, err := prune(ctx, now().Add(-auditRetention))
		switch {
		case err != nil && ctx.Err() == nil:
			log.Warn("couldn't prune the audit log", "error", err.Error())
		case n > 0:
			log.Info("pruned the audit log", "entries", n)
		}
	}
}

// every runs f at once and then every interval, until ctx is done.
func every(ctx context.Context, interval time.Duration, f func(context.Context)) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		f(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// together runs loops side by side and returns when all have returned.
func together(loops ...func(context.Context)) func(context.Context) {
	return func(ctx context.Context) {
		var wg sync.WaitGroup
		for _, loop := range loops {
			wg.Add(1)
			go func() {
				defer wg.Done()
				loop(ctx)
			}()
		}
		wg.Wait()
	}
}

// serveUntilDone serves handler on ln and runs elect and loops next to it until
// ctx is done or the server fails. Then elect, the election with the engine in
// it, is stopped at once: the sooner the lease is released, the sooner the next
// pod leads. Next to that, the server goes on for delay, because the nodes still
// send requests here until they know that this pod stops. There is no delay when
// the server failed, and it ends when the server fails in it. Then drain ends the
// requests that can take minutes, not before: until then new ones still come. And
// the server shuts down (20 s for requests in flight). A result received until then is
// stored, and the next leader publishes it. The loops, which need no lease, are
// stopped after the requests. It returns when elect and the loops have returned,
// so the lease is released before the process exits.
func serveUntilDone(ctx context.Context, ln net.Listener, handler http.Handler, elect, loops func(context.Context), delay time.Duration, drain func(), log *slog.Logger) error {
	// From the stop on, each answer asks the client to close its connection, so it
	// opens the next one to another pod. SetKeepAlivesEnabled(false) would also cut
	// the idle connections at once, and lose a request that is on its way on one.
	var stopping atomic.Bool
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if stopping.Load() {
				w.Header().Set("Connection", "close")
			}
			handler.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      writeTimeout,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()

	// Not a child of ctx: stopping must be set before the election stops.
	electCtx, stopElection := context.WithCancel(context.WithoutCancel(ctx))
	defer stopElection()
	electionDone := make(chan struct{})
	go func() {
		defer close(electionDone)
		elect(electCtx)
	}()
	loopCtx, stopLoops := context.WithCancel(context.WithoutCancel(ctx))
	defer stopLoops()
	loopsDone := make(chan struct{})
	go func() {
		loops(loopCtx)
		close(loopsDone)
	}()

	var serveErr error
	select {
	case <-ctx.Done():
		log.Info("shutting down")
	case err := <-served:
		serveErr = fmt.Errorf("http server: %w", err)
	}
	stopping.Store(true)
	stopElection()
	if serveErr == nil && delay > 0 {
		select {
		case <-time.After(delay):
		case err := <-served:
			serveErr = fmt.Errorf("http server: %w", err)
		}
	}
	drain()
	sctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		log.Warn("http server didn't shut down cleanly", "error", err.Error())
	}
	stopLoops()
	<-loopsDone
	<-electionDone
	return serveErr
}

// attSkillMissing is the "Needs attention" kind of a repository that names a
// skill the library lacks (the engine records the same kind).
const attSkillMissing = "skill_missing"

// skillChecker is the part of the store checkSkills reads and writes.
type skillChecker interface {
	ResolveLibrary(ctx context.Context, repo *store.RepoRef, names []string) (store.ResolvedLibrary, error)
	SetAttention(ctx context.Context, instance, project, kind, message string) error
}

// checkSkills looks for a skill a config repository names that the library
// lacks and lists it under "Needs attention" (skill_missing, the reason the
// engine gives when a run fails for it). It never stops startup: the library
// is edited in the dashboard, so a skill can be added later, and a repository
// whose skill is missing fails its own runs. A store error is logged.
func checkSkills(ctx context.Context, cfg *config.Config, st skillChecker, log *slog.Logger) error {
	for _, repo := range cfg.Repositories {
		if repo.Skills == nil {
			continue // the default list is checked when the admin saves it
		}
		resolved, err := st.ResolveLibrary(ctx, nil, repo.Skills)
		if err != nil {
			log.Warn("couldn't check the skills of a repository", "instance", repo.Instance(), "project", repo.Project, "error", err.Error())
			continue
		}
		reason := resolved.Problem()
		if reason == "" {
			continue
		}
		log.Warn("a repository names a skill the library lacks", "instance", repo.Instance(), "project", repo.Project, "problem", reason)
		if err := st.SetAttention(ctx, repo.Instance(), repo.Project, attSkillMissing, reason); err != nil {
			log.Warn("couldn't record a missing skill for the dashboard", "instance", repo.Instance(), "project", repo.Project, "error", err.Error())
		}
	}
	return nil
}

// kubeConfig is the in-cluster config or, outside a cluster, the kubeconfig
// KUBECONFIG names (handy for running pergent-sh locally).
func kubeConfig() (*rest.Config, error) {
	cfg, err := rest.InClusterConfig()
	if err == nil {
		return cfg, nil
	}
	if errors.Is(err, rest.ErrNotInCluster) && os.Getenv("KUBECONFIG") != "" {
		cfg, kerr := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
			clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{}).ClientConfig()
		if kerr != nil {
			return nil, fmt.Errorf("kubernetes config from KUBECONFIG: %w", kerr)
		}
		return cfg, nil
	}
	return nil, fmt.Errorf("kubernetes config: %w", err)
}

// kubeClients makes the two Kubernetes clients of the server. Both send nothing
// for a pod whose term as the leader has ended.
func kubeClients(cfg *rest.Config) (*kubernetes.Clientset, *dynamic.DynamicClient, error) {
	cfg.Wrap(lease.Transport)
	clientset, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("kubernetes client: %w", err)
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("kubernetes dynamic client: %w", err)
	}
	return clientset, dyn, nil
}

// readLLMKey returns the key of the llm: block, or "" when the file has none
// (the LLM is then added in the dashboard).
func readLLMKey(cfg *config.Config) (string, error) {
	if !cfg.HasLLM() {
		return "", nil
	}
	key, err := requireEnv(cfg.LLM.APIKeyEnv)
	if err != nil {
		return "", fmt.Errorf("llm.api_key_env: %w", err)
	}
	return key, nil
}

// checkSignInSecret returns an error when the file sets OIDC sign-in and the
// variable named by dashboard.sign_in.client_secret_env is unset or empty. The
// secret itself is not kept: the dashboard reads it when a sign-in needs it.
func checkSignInSecret(cfg *config.Config) error {
	si := cfg.Dashboard.SignIn
	if si.Mode != config.SignInOIDC {
		return nil
	}
	if _, err := requireEnv(si.ClientSecretEnv); err != nil {
		return fmt.Errorf("dashboard.sign_in.client_secret_env: %w", err)
	}
	return nil
}

// endStaleSessionsTimeout bounds the start-up sweep of stale SSO sessions.
const endStaleSessionsTimeout = 30 * time.Second

// endStaleSSOSessions ends the sessions the sign-in settings in force no longer
// vouch for (end is dashboard.Dashboard.EndStaleSSOSessions) and logs how many.
// A failure stops startup: a session that should have ended must not be left to
// work because a query failed.
func endStaleSSOSessions(ctx context.Context, end func(context.Context) (int, error), log *slog.Logger) error {
	n, err := end(ctx)
	if err != nil {
		return fmt.Errorf("ending the sign-in sessions the settings no longer allow: %w", err)
	}
	if n > 0 {
		log.Info("ended sign-in sessions the sign-in settings no longer allow", "sessions", n)
	}
	return nil
}

// shutdownDelay reads how long the server goes on after the signal to stop
// (serveUntilDone). Unset or empty is 0.
func shutdownDelay() (time.Duration, error) {
	v := os.Getenv(shutdownDelayEnv)
	if v == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 || d > maxShutdownDelay {
		return 0, fmt.Errorf("environment variable %s must be a duration from 0s to %s, such as 5s", shutdownDelayEnv, maxShutdownDelay)
	}
	return d, nil
}

// requireEnv reads an environment variable that must be set and not empty.
func requireEnv(name string) (string, error) {
	if v := os.Getenv(name); v != "" {
		return v, nil
	}
	return "", fmt.Errorf("environment variable %s is not set or empty", name)
}
