package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/security"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// Security scans in the engine: a person's Start reads the default branch and
// its head and queues the scan; the loop claims up to security.max_running,
// picks the chain's entry and the token budget, and starts the Job; the sweep
// ends scans whose Job failed, went or ran past the deadline, and cancelled
// scans that never posted.

const testSecurityImage = "ghcr.io/gopaytech/pergent-security:v0.0.0-test"

// secOn turns security scans on for env (the chart gave the scan Jobs a way
// out, one runs at a time) and serves acme/widgets' default branch main at
// sha('c').
func secOn(env *testEnv) {
	env.Engine.SecurityEgress = true
	env.Engine.SecurityImage = testSecurityImage
	env.Engine.Config.Security.MaxRunning = 1
	serveScanRepo(env, testProjectID, testProjectPath, sha('c'))
}

// newSecurityEnv is a test environment with security scans on.
func newSecurityEnv(t *testing.T) *testEnv {
	t.Helper()
	env := newTestEnv(t)
	secOn(env)
	return env
}

// secQueue queues a scan of project (projectID) at sha('c'), with a 1 hour
// timeout, at the engine's clock plus after.
func secQueue(t *testing.T, env *testEnv, project string, projectID int64, after time.Duration) store.SecurityScan {
	t.Helper()
	sc, err := env.Store.QueueSecurityScan(env.ctx, store.SecurityScanRequest{
		Instance: testInstance, Project: project, ProjectID: projectID, Branch: "main", Commit: sha('c'),
		StartedBy: "maya", TimeoutSeconds: 3600,
	}, env.Now().Add(after))
	if err != nil {
		t.Fatalf("QueueSecurityScan(%s): %v", project, err)
	}
	return sc
}

func secScan(t *testing.T, env *testEnv, id string) store.SecurityScan {
	t.Helper()
	sc, err := env.Store.SecurityScan(env.ctx, id)
	if err != nil {
		t.Fatalf("SecurityScan(%s): %v", id, err)
	}
	return sc
}

// secJobs returns the security scan Jobs in the namespace.
func secJobs(t *testing.T, env *testEnv) []batchv1.Job {
	t.Helper()
	l, err := env.Kube.BatchV1().Jobs(testNamespace).List(env.ctx, metav1.ListOptions{LabelSelector: kube.LabelSecurityScan})
	if err != nil {
		t.Fatal(err)
	}
	return l.Items
}

// secJob returns the Job of scan id; nil when there is none.
func secJob(t *testing.T, env *testEnv, id string) *batchv1.Job {
	t.Helper()
	j, err := env.Kube.BatchV1().Jobs(testNamespace).Get(env.ctx, kube.SecurityJobName(id), metav1.GetOptions{})
	if err != nil {
		return nil
	}
	return j
}

func secSecret(t *testing.T, env *testEnv, id string) *corev1.Secret {
	t.Helper()
	s, err := env.Kube.CoreV1().Secrets(testNamespace).Get(env.ctx, kube.SecurityJobName(id)+"-secrets", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Secret of scan %s: %v", id, err)
	}
	return s
}

// secEnvOf is the value of the env var name in the Job's container; ok is
// false when it is not set.
func secEnvOf(j *batchv1.Job, name string) (string, bool) {
	for _, v := range j.Spec.Template.Spec.Containers[0].Env {
		if v.Name == name {
			return v.Value, true
		}
	}
	return "", false
}

// secFinish ends a running scan with status, as its Job's post would.
func secFinish(t *testing.T, env *testEnv, sc store.SecurityScan, res store.SecurityResult) {
	t.Helper()
	res.Commit = sc.Commit
	if ok, err := env.Store.FinishSecurityScan(env.ctx, sc.ID, nil, res, env.Now()); err != nil || !ok {
		t.Fatalf("FinishSecurityScan(%s) = %v, %v", sc.ID, ok, err)
	}
}

func secLaunch(env *testEnv) { env.Engine.launchSecurityScans(env.ctx) }
func secSweep(env *testEnv)  { env.Engine.sweepSecurityScans(env.ctx) }

func secMaintainer(project string) security.Start {
	return security.Start{Instance: testInstance, Project: project, Actor: "maya"}
}

func secAdmin(project string) security.Start {
	return security.Start{Instance: testInstance, Project: project, Actor: "root", Admin: true}
}

// A scan checks jobs.security_image against the version gate, not jobs.image.
func TestSecurityScanModelWindowImage(t *testing.T) {
	for _, c := range []struct {
		name, floor, image string
		want               bool
	}{
		// jobs.image (v0.5.2) passes, the scan image (v0.0.0-test) does not.
		{"scan image below", "v0.5.0", "", false},
		// jobs.image is below, the scan image is above.
		{"scan image above", "v1.0.0", "ghcr.io/x/pergent-security:v9.9.9", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			modelWindowFloor(t, c.floor)
			env := newSecurityEnv(t)
			env.Engine.Config.LLM.ContextWindow, env.Engine.Config.LLM.MaxOutput = 1_000_000, 64_000
			if c.image != "" {
				env.Engine.SecurityImage = c.image
			}
			sc := secQueue(t, env, testProjectPath, testProjectID, time.Minute)
			secLaunch(env)
			j := secJob(t, env, sc.ID)
			if j == nil {
				t.Fatalf("no Job\n%s", env.Logs())
			}
			ctx, okC := secEnvOf(j, "PERGENT_CONTEXT_LIMIT")
			out, okO := secEnvOf(j, "PERGENT_OUTPUT_LIMIT")
			if okC != c.want || okO != c.want {
				t.Fatalf("context %q (%v), output %q (%v); want set = %v", ctx, okC, out, okO, c.want)
			}
			if c.want && (ctx != "1000000" || out != "64000") {
				t.Errorf("context %q, output %q", ctx, out)
			}
		})
	}
}

// With no way out for the scan Jobs, no scan starts and nothing is asked of
// the platform.
func TestSecurityStartOffWithoutEgress(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	serveScanRepo(env, testProjectID, testProjectPath, sha('c'))
	if _, err := env.Engine.RequestSecurityScan(env.ctx, secAdmin(testProjectPath)); !errors.Is(err, security.ErrOff) {
		t.Fatalf("RequestSecurityScan = %v; want ErrOff", err)
	}
	if got, err := env.Engine.StartOff(env.ctx); err != nil || got != "Start scan is off: an admin must set securityJobEgress.cidrs, or networkPolicy.enabled: false, in the Helm values first" {
		t.Errorf("StartOff = %q, %v", got, err)
	}
	if active, err := env.Store.ActiveSecurityScan(env.ctx, testInstance, testProjectPath); err != nil || active != nil {
		t.Errorf("active scan = %+v, %v; want none", active, err)
	}
	if n := len(env.GitLab.Requests(http.MethodGet, projectPath())); n != 0 {
		t.Errorf("%d project reads; want none", n)
	}
	env.Engine.SecurityEgress = true
	if got, err := env.Engine.StartOff(env.ctx); err != nil || got != "" {
		t.Errorf("StartOff with egress = %q, %v; want empty", got, err)
	}
}

// With the admin switch off, no scan starts, whatever the egress is.
func TestSecurityStartDisabled(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	serveScanRepo(env, testProjectID, testProjectPath, sha('c'))
	if _, _, err := env.Store.SetSecurityScansEnabled(env.ctx, false, security.ErrDisabled.Error(), env.Now()); err != nil {
		t.Fatal(err)
	}
	if got, err := env.Engine.StartOff(env.ctx); err != nil || got != security.ErrDisabled.Error() {
		t.Errorf("StartOff = %q, %v; want the disabled message", got, err)
	}
	if _, err := env.Engine.RequestSecurityScan(env.ctx, secAdmin(testProjectPath)); !errors.Is(err, security.ErrDisabled) {
		t.Errorf("RequestSecurityScan = %v; want ErrDisabled", err)
	}
	// A scoped or Continue start is refused for the switch first, not for its scope.
	for name, st := range map[string]security.Start{
		"categories": {Instance: testInstance, Project: testProjectPath, Actor: "maya", Categories: []string{"injection"}},
		"continue": {Instance: testInstance, Project: testProjectPath, Actor: "maya",
			Mode: store.SecurityModeContinue, ContinueFrom: "00000000-0000-4000-8000-000000000001"},
	} {
		if _, err := env.Engine.RequestSecurityScan(env.ctx, st); !errors.Is(err, security.ErrDisabled) {
			t.Errorf("%s start = %v; want ErrDisabled", name, err)
		}
	}
	if active, err := env.Store.ActiveSecurityScan(env.ctx, testInstance, testProjectPath); err != nil || active != nil {
		t.Errorf("active scan = %+v, %v; want none", active, err)
	}
	env.Engine.SecurityEgress = false
	if got, err := env.Engine.StartOff(env.ctx); err != nil || got != security.ErrDisabled.Error() {
		t.Errorf("StartOff without egress = %q, %v; want the disabled message first", got, err)
	}
	if _, _, err := env.Store.SetSecurityScansEnabled(env.ctx, true, "", env.Now()); err != nil {
		t.Fatal(err)
	}
	env.Engine.SecurityEgress = true
	if got, err := env.Engine.StartOff(env.ctx); err != nil || got != "" {
		t.Errorf("StartOff after switching on = %q, %v; want empty", got, err)
	}
}

// A scan queued, then claimed, after an admin switched scans off is failed
// at launch and never gets a Job.
func TestSecurityLaunchWhileDisabled(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	if _, _, err := env.Store.SetSecurityScansEnabled(env.ctx, false, security.ErrDisabled.Error(), env.Now()); err != nil {
		t.Fatal(err)
	}
	sc := secQueue(t, env, testProjectPath, testProjectID, 0)
	claimed, ok, err := env.Store.ClaimSecurityScan(env.ctx, 1, env.Now(), env.Now().Add(time.Minute))
	if err != nil || !ok || claimed.ID != sc.ID {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	env.Engine.startSecurityScan(env.ctx, claimed)
	if got := secScan(t, env, sc.ID); got.State != store.SecurityFailed || got.Reason != security.ErrDisabled.Error() {
		t.Errorf("scan = %s %q; want failed, %q", got.State, got.Reason, security.ErrDisabled.Error())
	}
	if secJob(t, env, sc.ID) != nil {
		t.Errorf("a scan launched while disabled got a Job")
	}
}

// Start stores the default branch, its head, the repository's ID and its
// settings; the launch asks the platform nothing and runs on that commit.
func TestSecurityStartReadsCommit(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	steps, timeout := 50, 1200
	if err := env.Store.PutSecurityScanSettings(env.ctx, testInstance, testProjectPath,
		store.SecurityScanSettings{MaxSteps: &steps, TimeoutSeconds: &timeout}, env.Now()); err != nil {
		t.Fatal(err)
	}
	sc, err := env.Engine.RequestSecurityScan(env.ctx, secMaintainer(testProjectPath))
	if err != nil {
		t.Fatalf("RequestSecurityScan: %v\n%s", err, env.Logs())
	}
	if sc.State != store.SecurityQueued || sc.Branch != "main" || sc.Commit != sha('c') || sc.ProjectID != testProjectID ||
		sc.StartedBy != "maya" || sc.PastQuota || sc.TimeoutSeconds != 1200 || sc.MaxSteps == nil || *sc.MaxSteps != 50 ||
		sc.SubagentMaxSteps != nil {
		t.Fatalf("queued scan = %+v", sc)
	}

	// The platform moves on: the scan still runs on the commit read at Start.
	env.GitLab.Reply(http.MethodGet, projectPath()+"/repository/commits/main", http.StatusOK, map[string]any{"id": sha('d')})
	reads := len(env.GitLab.Requests(http.MethodGet, projectPath())) +
		len(env.GitLab.Requests(http.MethodGet, projectPath()+"/repository/commits/main"))
	secLaunch(env)
	j := secJob(t, env, sc.ID)
	if j == nil {
		t.Fatalf("no Job\n%s", env.Logs())
	}
	if after := len(env.GitLab.Requests(http.MethodGet, projectPath())) +
		len(env.GitLab.Requests(http.MethodGet, projectPath()+"/repository/commits/main")); after != reads {
		t.Errorf("the launch read the platform %d times", after-reads)
	}
	args := j.Spec.Template.Spec.Containers[0].Args
	for _, want := range []string{"--head=" + sha('c'), "--max-turns=50", "--timeout=20m0s"} {
		if !slices.Contains(args, want) {
			t.Errorf("args %v; want %s", args, want)
		}
	}
	if slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--max-subagent-turns") }) {
		t.Errorf("args %v; want the skill's own sub-agent steps", args)
	}
	if d := *j.Spec.ActiveDeadlineSeconds; d != int64((20*time.Minute+securityDeadlineGrace)/time.Second) {
		t.Errorf("Job deadline = %d s", d)
	}
}

// Each refusal of Start: paused, a default branch the platform can't give, a
// scan already queued, a used-up repository quota (an admin goes past it), and
// a team's own limit (an admin doesn't).
func TestSecurityStartRefusals(t *testing.T) {
	t.Parallel()
	env := quotaPushEnv(t, 1000, 0)
	secOn(env)
	dashboardRepo(t, env, store.DashboardRepo{Instance: testInstance, Project: "acme/gadgets", CreatedBy: "alice"})
	pause(t, env, "acme/gadgets", false)
	dashboardRepo(t, env, store.DashboardRepo{Instance: testInstance, Project: "acme/broken", CreatedBy: "alice"})
	env.SeedProject(func(p *store.Project) { p.ProjectID, p.Path = 8, "acme/broken" })

	// cancel ends the queued scan sc, so the next case may queue.
	cancel := func(t *testing.T, sc store.SecurityScan) {
		t.Helper()
		if _, ok, err := env.Store.RequestSecurityCancel(env.ctx, sc.ID, env.Now()); err != nil || !ok {
			t.Fatalf("cancel = %v, %v", ok, err)
		}
	}

	t.Run("paused", func(t *testing.T) {
		if _, err := env.Engine.RequestSecurityScan(env.ctx, secAdmin("acme/gadgets")); !errors.Is(err, security.ErrPaused) {
			t.Fatalf("RequestSecurityScan = %v; want ErrPaused", err)
		}
	})
	t.Run("default branch unread", func(t *testing.T) {
		_, err := env.Engine.RequestSecurityScan(env.ctx, secMaintainer("acme/broken"))
		var refused *security.RefusedError
		if !errors.As(err, &refused) || refused.Reason != errDefaultBranch.Error() {
			t.Fatalf("RequestSecurityScan = %v; want refused with %q", err, errDefaultBranch)
		}
		if active, err := env.Store.ActiveSecurityScan(env.ctx, testInstance, "acme/broken"); err != nil || active != nil {
			t.Errorf("active scan = %+v, %v; want none", active, err)
		}
	})
	t.Run("busy", func(t *testing.T) {
		first, err := env.Engine.RequestSecurityScan(env.ctx, secMaintainer(testProjectPath))
		if err != nil {
			t.Fatalf("first start: %v", err)
		}
		again, err := env.Engine.RequestSecurityScan(env.ctx, secMaintainer(testProjectPath))
		if !errors.Is(err, security.ErrBusy) || again.ID != first.ID {
			t.Fatalf("second start = %s, %v; want ErrBusy with %s", again.ID, err, first.ID)
		}
		cancel(t, first)
	})
	t.Run("quota used up, maintainer", func(t *testing.T) {
		seedQuotaUsage(t, env, 1000)
		if _, err := env.Engine.RequestSecurityScan(env.ctx, secMaintainer(testProjectPath)); !errors.Is(err, security.ErrQuota) {
			t.Fatalf("RequestSecurityScan = %v; want ErrQuota", err)
		}
		if active, err := env.Store.ActiveSecurityScan(env.ctx, testInstance, testProjectPath); err != nil || active != nil {
			t.Errorf("active scan = %+v, %v; want none", active, err)
		}
	})
	t.Run("quota used up, admin", func(t *testing.T) {
		sc, err := env.Engine.RequestSecurityScan(env.ctx, secAdmin(testProjectPath))
		if err != nil || sc.State != store.SecurityQueued || !sc.PastQuota || sc.StartedBy != "root" {
			t.Fatalf("RequestSecurityScan = %+v, %v; want queued past the quota", sc, err)
		}
		cancel(t, sc)
	})
	t.Run("team's own limit, admin", func(t *testing.T) {
		team := teamOwning(t, env, "Payments")
		a := addTeamModel(t, env, team, "team-a", "gpt-a", "key-team-a")
		saveChain(t, env, store.Chain{Scope: store.ScopeTeam, TeamID: team, Entries: []store.EntryRef{a}})
		seedEntryUsage(t, env, a, 10)
		setLimit(t, env, a, team, 10)
		_, err := env.Engine.RequestSecurityScan(env.ctx, secAdmin(testProjectPath))
		var tl *security.TeamLimitError
		if !errors.As(err, &tl) || tl.Team != "Payments" {
			t.Fatalf("RequestSecurityScan = %v; want the team limit of Payments", err)
		}
	})
}

// With security.max_running 1, one of 2 queued scans runs; the other starts
// once the first has ended.
func TestSecurityLaunchCap(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	dashboardRepo(t, env, store.DashboardRepo{Instance: testInstance, Project: "acme/gadgets", CreatedBy: "alice"})
	env.SeedProject(func(p *store.Project) { p.ProjectID, p.Path = 8, "acme/gadgets" })
	first := secQueue(t, env, testProjectPath, testProjectID, 0)
	second := secQueue(t, env, "acme/gadgets", 8, time.Second)

	secLaunch(env)
	secLaunch(env)
	if jobs := secJobs(t, env); len(jobs) != 1 || secJob(t, env, first.ID) == nil {
		t.Fatalf("%d Jobs after 2 passes; want the first scan's alone\n%s", len(jobs), env.Logs())
	}
	if sc := secScan(t, env, second.ID); sc.State != store.SecurityQueued {
		t.Fatalf("second scan = %s; want queued", sc.State)
	}
	secFinish(t, env, secScan(t, env, first.ID), store.SecurityResult{Status: store.SecurityComplete})
	secLaunch(env)
	if secJob(t, env, second.ID) == nil {
		t.Fatalf("no Job for the second scan\n%s", env.Logs())
	}
}

// The Job runs the security image on the chosen entry's model, with the
// smallest room left as its budget, the commit read at Start and the prior
// file: the last complete scan's state and the dismissed findings.
func TestSecurityLaunchJob(t *testing.T) {
	t.Parallel()
	env := quotaPushEnv(t, 1000, 0)
	secOn(env)
	seedEntryUsage(t, env, configRef(), 300) // the repository has 700 left
	setLimit(t, env, configRef(), 0, 400)    // the model has 100 left

	last := secQueue(t, env, testProjectPath, testProjectID, 0)
	if _, ok, err := env.Store.ClaimSecurityScan(env.ctx, 1, env.Now(), env.Now().Add(time.Hour)); err != nil || !ok {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	secFinish(t, env, last, store.SecurityResult{Status: store.SecurityComplete, SkillName: "security-review", SkillCommit: "v1",
		State: map[string]string{"plan.md": "the plan"},
		Findings: []store.SecurityFindingInput{{Fingerprint: "fp-1", Severity: "high", Title: "SQL injection", File: "db.go",
			StartLine: 3, RuleID: "injection"}}})
	fs, _, err := env.Store.SecurityFindings(env.ctx, testInstance, testProjectPath, store.SecurityFindingFilter{})
	if err != nil || len(fs) != 1 {
		t.Fatalf("findings = %d, %v", len(fs), err)
	}
	if ok, err := env.Store.DismissSecurityFinding(env.ctx, testInstance, testProjectPath, fs[0].ID, "false_positive",
		"test data", "maya", env.Now()); err != nil || !ok {
		t.Fatalf("dismiss = %v, %v", ok, err)
	}

	sc := secQueue(t, env, testProjectPath, testProjectID, time.Minute)
	launchedAt := env.Now()
	secLaunch(env)
	j := secJob(t, env, sc.ID)
	if j == nil {
		t.Fatalf("no Job\n%s", env.Logs())
	}
	c := j.Spec.Template.Spec.Containers[0]
	if c.Image != testSecurityImage || j.Labels[kube.LabelSecurityScan] != sc.ID {
		t.Errorf("Job image %q, label %q", c.Image, j.Labels[kube.LabelSecurityScan])
	}
	if v, _ := secEnvOf(j, "OPENCODE_MODEL"); v != "claude-sonnet-4" {
		t.Errorf("OPENCODE_MODEL = %q", v)
	}
	if v, ok := secEnvOf(j, "PERGENT_TOKEN_BUDGET"); !ok || v != "100" {
		t.Errorf("PERGENT_TOKEN_BUDGET = %q, %v; want 100", v, ok)
	}
	for _, want := range []string{"--head=" + sha('c'), "--prior=/in/prior.json", "--timeout=1h0m0s",
		"--source-url=" + testCallbackURL + "/security-scans/" + sc.ID + "/source",
		"--result-url=" + testCallbackURL + "/security-scans/" + sc.ID + "/result"} {
		if !slices.Contains(c.Args, want) {
			t.Errorf("args %v; want %s", c.Args, want)
		}
	}
	wantUpdate := testCallbackURL + "/security-scans/" + sc.ID + "/update"
	if v, _ := secEnvOf(j, "PERGENT_SCAN_UPDATE_URL"); v != wantUpdate {
		t.Errorf("PERGENT_SCAN_UPDATE_URL = %q, want %q", v, wantUpdate)
	}
	secret := secSecret(t, env, sc.ID)
	if got := string(secret.Data["llm-api-key"]); got != testLLMKey {
		t.Errorf("the Job's key = %q", got)
	}
	var prior struct {
		State     map[string]string `json:"state"`
		Dismissed []struct {
			Fingerprint, Reason, Comment, File string
		} `json:"dismissed"`
	}
	if err := json.Unmarshal(secret.Data["prior"], &prior); err != nil {
		t.Fatalf("prior file: %v", err)
	}
	if prior.State["plan.md"] != "the plan" || len(prior.Dismissed) != 1 || prior.Dismissed[0].Fingerprint != "fp-1" ||
		prior.Dismissed[0].Reason != "false_positive" || prior.Dismissed[0].Comment != "test data" {
		t.Errorf("prior file = %+v", prior)
	}

	got := secScan(t, env, sc.ID)
	if got.State != store.SecurityRunning || got.JobName != kube.SecurityJobName(sc.ID) || got.Model != "claude-sonnet-4" ||
		got.TokenBudget == nil || *got.TokenBudget != 100 {
		t.Errorf("scan = %+v", got)
	}
	if want := launchedAt.Add(time.Hour + securityDeadlineGrace + securityCancelGrace); got.Deadline == nil || !got.Deadline.Equal(want) {
		t.Errorf("deadline = %v, want %v", got.Deadline, want)
	}
	// The carrier run names the entry, so the model and team limits count
	// the scan's tokens.
	if r := env.Run(sc.RunID); r.ModelSource != store.SourceGlobal || r.ModelEntryID != store.ConfigModelID {
		t.Errorf("carrier run entry = %s/%s", r.ModelSource, r.ModelEntryID)
	}
}

// With no quota and no limit, the Job gets no budget; with no earlier scan,
// no prior file.
func TestSecurityLaunchNoBudgetWithoutLimits(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	sc := secQueue(t, env, testProjectPath, testProjectID, 0)
	secLaunch(env)
	j := secJob(t, env, sc.ID)
	if j == nil {
		t.Fatalf("no Job\n%s", env.Logs())
	}
	if v, ok := secEnvOf(j, "PERGENT_TOKEN_BUDGET"); ok {
		t.Errorf("PERGENT_TOKEN_BUDGET = %q; want none", v)
	}
	if slices.ContainsFunc(j.Spec.Template.Spec.Containers[0].Args, func(a string) bool { return strings.HasPrefix(a, "--prior") }) {
		t.Errorf("args %v; want no prior file", j.Spec.Template.Spec.Containers[0].Args)
	}
	if got := secScan(t, env, sc.ID); got.TokenBudget != nil {
		t.Errorf("token budget = %d; want none", *got.TokenBudget)
	}
}

// A team scan list whose only entry has no key fails the scan, and the reason
// names the list.
func TestSecurityNoModelNamesList(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	team := teamOwning(t, env, "Payments")
	m, err := env.Store.CreateTeamModel(env.ctx, store.TeamModel{TeamID: team, Name: "no-key", Provider: "openai", Model: "gpt-a"}, env.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := env.Engine.Instances.LoadLLM(env.ctx); err != nil {
		t.Fatal(err)
	}
	err = env.Store.SaveChainOf(env.ctx, store.ChainScan, store.Chain{Scope: store.ScopeTeam, TeamID: team,
		Entries: []store.EntryRef{{Source: store.SourceTeam, ID: m.ID}}}, env.Now())
	if err != nil {
		t.Fatal(err)
	}
	sc := secQueue(t, env, testProjectPath, testProjectID, 0)
	secLaunch(env)
	want := "No usable model in the security scan models of team Payments. Check their keys and limits."
	if got := secScan(t, env, sc.ID); got.State != store.SecurityFailed || got.Reason != want {
		t.Errorf("scan = %s %q; want failed, %q", got.State, got.Reason, want)
	}
}

// An entry with a live quota mark is passed over at launch; a failed scan is
// never tried again on another entry.
func TestSecurityNoFallback(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	_, first, _ := twoTeamEntries(t, env)
	until := env.Now().Add(time.Hour)
	setMark(t, env, first, store.ClassQuota, &until)
	sc := secQueue(t, env, testProjectPath, testProjectID, 0)
	secLaunch(env)
	if secJob(t, env, sc.ID) == nil {
		t.Fatalf("no Job\n%s", env.Logs())
	}
	if got := string(secSecret(t, env, sc.ID).Data["llm-api-key"]); got != "key-team-b" {
		t.Fatalf("the Job's key = %q; want entry 2's", got)
	}
	if got := secScan(t, env, sc.ID); got.EntryName != "team-b" {
		t.Errorf("entry = %q; want team-b", got.EntryName)
	}

	secFinish(t, env, secScan(t, env, sc.ID), store.SecurityResult{Status: store.SecurityFailed, Reason: "the provider's quota is used up"})
	secLaunch(env)
	secSweep(env)
	if n := len(secJobs(t, env)); n != 1 {
		t.Errorf("%d Jobs; want the first alone", n)
	}
	scans, err := env.Store.SecurityScans(env.ctx, testInstance, testProjectPath, 10)
	if err != nil || len(scans) != 1 || scans[0].State != store.SecurityFailed {
		t.Errorf("scans = %+v, %v; want the failed one alone", scans, err)
	}
}

// The sweep ends a scan whose Job never started, whose Job failed, or that
// ran past its deadline (its Job deleted); a cancelled scan with no post ends
// partial, cancelled, only after the grace.
func TestSecuritySweep(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	serveLog(env, "scanning\n")
	// launched queues a scan and starts its Job.
	launched := func(t *testing.T) store.SecurityScan {
		t.Helper()
		sc := secQueue(t, env, testProjectPath, testProjectID, 0)
		secLaunch(env)
		got := secScan(t, env, sc.ID)
		if got.State != store.SecurityRunning || secJob(t, env, sc.ID) == nil {
			t.Fatalf("scan = %s with no Job\n%s", got.State, env.Logs())
		}
		return got
	}
	wantEnded := func(t *testing.T, id, state, reason string) {
		t.Helper()
		if sc := secScan(t, env, id); sc.State != state || sc.Reason != reason {
			t.Fatalf("scan = %s %q; want %s %q", sc.State, sc.Reason, state, reason)
		}
	}

	t.Run("no Job past the deadline", func(t *testing.T) {
		sc := secQueue(t, env, testProjectPath, testProjectID, 0)
		if _, ok, err := env.Store.ClaimSecurityScan(env.ctx, 1, env.Now(), env.Now().Add(time.Minute)); err != nil || !ok {
			t.Fatalf("claim = %v, %v", ok, err)
		}
		secSweep(env)
		wantEnded(t, sc.ID, store.SecurityRunning, "")
		env.SetNow(env.Now().Add(2 * time.Minute))
		secSweep(env)
		wantEnded(t, sc.ID, store.SecurityFailed, "the scan stopped before its Job started; start it again")
	})
	t.Run("Job not created yet", func(t *testing.T) {
		sc := secQueue(t, env, testProjectPath, testProjectID, 0)
		claimed, ok, err := env.Store.ClaimSecurityScan(env.ctx, 1, env.Now(), env.Now().Add(time.Minute))
		if err != nil || !ok || claimed.ID != sc.ID {
			t.Fatalf("claim = %v, %v", ok, err)
		}
		// Its name is stored, and the launch has not created the Job yet.
		if err := env.Store.StartSecurityJob(env.ctx, sc.ID, store.SecurityJobStart{Runner: store.RunnerKubernetes, JobName: kube.SecurityJobName(sc.ID),
			TokenHash: hashToken("t"), Deadline: env.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		env.SetNow(claimed.StartedAt.Add(securityLaunchTimeout + time.Minute))
		secSweep(env)
		wantEnded(t, sc.ID, store.SecurityRunning, "")
		env.SetNow(env.Now().Add(time.Second))
		secSweep(env)
		wantEnded(t, sc.ID, store.SecurityFailed, "the scan Job ended without a result")
	})
	t.Run("failed Job", func(t *testing.T) {
		sc := launched(t)
		j := secJob(t, env, sc.ID)
		at := env.Now().Add(-5 * time.Minute)
		j.Status.Conditions = []batchv1.JobCondition{jobCond(batchv1.JobFailed, "BackoffLimitExceeded", at)}
		if _, err := env.Kube.BatchV1().Jobs(testNamespace).UpdateStatus(env.ctx, j, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: j.Name + "-abcde", Namespace: testNamespace,
				Labels: map[string]string{"job-name": j.Name}, CreationTimestamp: metav1.NewTime(at.Add(-time.Minute))},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{
				terminatedStatus("pergent", 137, "OOMKilled", at.Add(-time.Minute), at)}},
		}
		if _, err := env.Kube.CoreV1().Pods(testNamespace).Create(env.ctx, pod, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		secSweep(env)
		wantEnded(t, sc.ID, store.SecurityFailed, "the scan ran out of memory")
	})
	t.Run("past the deadline", func(t *testing.T) {
		sc := launched(t)
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: sc.JobName + "-abcde", Namespace: testNamespace,
			Labels: map[string]string{"job-name": sc.JobName}}}
		if _, err := env.Kube.CoreV1().Pods(testNamespace).Create(env.ctx, pod, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		env.SetNow(sc.Deadline.Add(-time.Second))
		secSweep(env)
		wantEnded(t, sc.ID, store.SecurityRunning, "")
		env.SetNow(sc.Deadline.Add(time.Second))
		secSweep(env)
		wantEnded(t, sc.ID, store.SecurityFailed, "the scan took longer than its timeout")
		if secJob(t, env, sc.ID) != nil {
			t.Errorf("the Job past its deadline was not deleted")
		}
		// Its log was taken before the Job went.
		if text, found, err := env.Store.RunLog(env.ctx, sc.RunID); err != nil || !found || text != "scanning\n" {
			t.Errorf("log of the timed-out scan = %q, %v, %v; want it stored", text, found, err)
		}
	})
	t.Run("Substrate not configured", func(t *testing.T) {
		sc := launched(t)
		rawExec(t, env, "UPDATE security_scans SET runner = 'substrate' WHERE id = '"+sc.ID+"'")
		// Before its deadline the scan waits: its Job may still post.
		env.SetNow(sc.Deadline.Add(-time.Second))
		secSweep(env)
		wantEnded(t, sc.ID, store.SecurityRunning, "")
		// After it no Job can be read, so the scan is lost.
		env.SetNow(sc.Deadline.Add(time.Second))
		secSweep(env)
		wantEnded(t, sc.ID, store.SecurityFailed, "the scan stopped before its Job started; start it again")
	})
	t.Run("cancel with no post", func(t *testing.T) {
		sc := launched(t)
		if _, err := env.Engine.CancelSecurityScan(env.ctx, testInstance, testProjectPath, sc.ID); err != nil {
			t.Fatalf("CancelSecurityScan: %v", err)
		}
		// Its Job is gone, but pergent may still post: the scan waits.
		env.SetNow(env.Now().Add(securityCancelGrace))
		secSweep(env)
		wantEnded(t, sc.ID, store.SecurityRunning, "")
		env.SetNow(env.Now().Add(time.Second))
		secSweep(env)
		wantEnded(t, sc.ID, store.SecurityPartial, "cancelled")
	})
}

// Cancel of a running scan takes its log, then deletes its Job; a queued scan
// ends at once; a scan that has ended can't be cancelled; a scan of another
// repository is not found.
func TestSecurityCancel(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	serveLog(env, "scan started with "+testLLMKey+"\n")

	t.Run("running", func(t *testing.T) {
		sc := secQueue(t, env, testProjectPath, testProjectID, 0)
		secLaunch(env)
		j := secJob(t, env, sc.ID)
		if j == nil {
			t.Fatalf("no Job\n%s", env.Logs())
		}
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: j.Name + "-abcde", Namespace: testNamespace,
			Labels: map[string]string{"job-name": j.Name}}}
		if _, err := env.Kube.CoreV1().Pods(testNamespace).Create(env.ctx, pod, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := env.Engine.CancelSecurityScan(env.ctx, testInstance, "Acme/Other", sc.ID); !errors.Is(err, store.ErrSecurityScanNotFound) {
			t.Errorf("cancel through another repository = %v; want not found", err)
		}
		got, err := env.Engine.CancelSecurityScan(env.ctx, testInstance, "ACME/widgets", sc.ID)
		if err != nil || got.State != store.SecurityRunning || got.CancelRequestedAt == nil {
			t.Fatalf("CancelSecurityScan = %+v, %v; want running with the cancel asked", got, err)
		}
		if secJob(t, env, sc.ID) != nil {
			t.Errorf("the Job was not deleted")
		}
		text, found, err := env.Store.RunLog(env.ctx, sc.RunID)
		if err != nil || !found || strings.Contains(text, testLLMKey) || !strings.Contains(text, "scan started with") {
			t.Errorf("stored log = %q, %v, %v; want it redacted", text, found, err)
		}
		secFinish(t, env, got, store.SecurityResult{Status: store.SecurityPartial, Reason: "cancelled"})
	})
	t.Run("queued", func(t *testing.T) {
		sc := secQueue(t, env, testProjectPath, testProjectID, 0)
		got, err := env.Engine.CancelSecurityScan(env.ctx, testInstance, testProjectPath, sc.ID)
		if err != nil || got.State != store.SecurityPartial || got.Reason != "cancelled" {
			t.Fatalf("CancelSecurityScan = %+v, %v; want partial, cancelled", got, err)
		}
	})
	t.Run("ended", func(t *testing.T) {
		scans, err := env.Store.SecurityScans(env.ctx, testInstance, testProjectPath, 1)
		if err != nil || len(scans) != 1 {
			t.Fatal(scans, err)
		}
		got, err := env.Engine.CancelSecurityScan(env.ctx, testInstance, testProjectPath, scans[0].ID)
		if !errors.Is(err, security.ErrEnded) || got.ID != scans[0].ID {
			t.Fatalf("CancelSecurityScan = %s, %v; want ErrEnded with the scan", got.ID, err)
		}
	})
}

// A repository switched off has its running scan cancelled (its Job
// deleted); the scan's rows stay.
func TestSecurityRemoveCancels(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	sc, err := env.Store.QueueSecurityScan(env.ctx, store.SecurityScanRequest{Instance: "gone", Project: "acme/old",
		ProjectID: 99, Branch: "main", Commit: sha('c'), StartedBy: "maya", TimeoutSeconds: 3600}, env.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := env.Store.ClaimSecurityScan(env.ctx, 1, env.Now(), env.Now().Add(time.Hour)); err != nil || !ok {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	name := kube.SecurityJobName(sc.ID)
	if err := env.Store.StartSecurityJob(env.ctx, sc.ID, store.SecurityJobStart{Runner: store.RunnerKubernetes, JobName: name, TokenHash: hashToken("t"),
		Deadline: env.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.Kube.BatchV1().Jobs(testNamespace).Create(env.ctx, &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Name: name, Namespace: testNamespace, Labels: map[string]string{kube.LabelSecurityScan: sc.ID}}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	if err := env.Engine.removeProject(env.ctx, store.Project{Instance: "gone", ProjectID: 99, Path: "acme/old"}); err != nil {
		t.Fatalf("removeProject: %v", err)
	}
	got := secScan(t, env, sc.ID)
	if got.State != store.SecurityRunning || got.CancelRequestedAt == nil {
		t.Errorf("scan = %s, cancel %v; want running with the cancel asked", got.State, got.CancelRequestedAt)
	}
	if secJob(t, env, sc.ID) != nil {
		t.Errorf("the Job of the removed repository was not deleted")
	}
	if scans, err := env.Store.SecurityScans(env.ctx, "gone", "acme/old", 10); err != nil || len(scans) != 1 {
		t.Errorf("scans = %d, %v; want the row kept", len(scans), err)
	}
}

// A cancel during the launch stops the scan: before the Job is recorded it
// gets no Job and ends partial, cancelled; while the Job is being created the
// cancel finds no Job to delete, so the launch deletes it once it exists.
func TestSecurityCancelDuringLaunch(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)

	t.Run("before the Job is recorded", func(t *testing.T) {
		secQueue(t, env, testProjectPath, testProjectID, 0)
		claimed, ok, err := env.Store.ClaimSecurityScan(env.ctx, 1, env.Now(), env.Now().Add(time.Minute))
		if err != nil || !ok {
			t.Fatalf("claim = %v, %v", ok, err)
		}
		if _, err := env.Engine.CancelSecurityScan(env.ctx, testInstance, testProjectPath, claimed.ID); err != nil {
			t.Fatalf("CancelSecurityScan: %v", err)
		}
		env.Engine.startSecurityScan(env.ctx, claimed)
		if sc := secScan(t, env, claimed.ID); sc.State != store.SecurityPartial || sc.Reason != "cancelled" || sc.JobName != "" {
			t.Errorf("scan = %s %q, Job %q; want partial, cancelled, no Job", sc.State, sc.Reason, sc.JobName)
		}
		if secJob(t, env, claimed.ID) != nil {
			t.Errorf("a cancelled scan got a Job")
		}
	})
	t.Run("while the Job is created", func(t *testing.T) {
		sc := secQueue(t, env, testProjectPath, testProjectID, 0)
		var once sync.Once
		env.Kube.PrependReactor("create", "jobs", func(a k8stesting.Action) (bool, runtime.Object, error) {
			if a.(k8stesting.CreateAction).GetObject().(*batchv1.Job).Name == kube.SecurityJobName(sc.ID) {
				once.Do(func() {
					// The dashboard's cancel: the scan has a Job name, but
					// no Job to delete yet.
					if _, ok, err := env.Store.RequestSecurityCancel(env.ctx, sc.ID, env.Now()); err != nil || !ok {
						t.Errorf("cancel = %v, %v", ok, err)
					}
				})
			}
			return false, nil, nil
		})
		secLaunch(env)
		got := secScan(t, env, sc.ID)
		if got.State != store.SecurityRunning || got.CancelRequestedAt == nil || got.JobName == "" {
			t.Fatalf("scan = %+v; want running with the cancel asked\n%s", got, env.Logs())
		}
		if secJob(t, env, sc.ID) != nil {
			t.Errorf("the Job of a scan cancelled during its launch was not deleted")
		}
	})
}

// An admin's start goes past the quota whether or not it had room then: a
// scan that waits while the quota fills still runs.
func TestSecurityAdminStartLaunchesPastQuota(t *testing.T) {
	t.Parallel()
	env := quotaPushEnv(t, 1000, 0)
	secOn(env)
	sc, err := env.Engine.RequestSecurityScan(env.ctx, secAdmin(testProjectPath))
	if err != nil || !sc.PastQuota {
		t.Fatalf("RequestSecurityScan = %+v, %v; want queued past the quota", sc, err)
	}
	seedQuotaUsage(t, env, 1000)
	secLaunch(env)
	if got := secScan(t, env, sc.ID); got.State != store.SecurityRunning || secJob(t, env, sc.ID) == nil {
		t.Fatalf("scan = %s %q; want running with a Job\n%s", got.State, got.Reason, env.Logs())
	}
}

// secSubstrate is newSecurityEnv with acme/widgets set to Substrate.
func secSubstrate(t *testing.T) (*testEnv, *fakeRunner) {
	t.Helper()
	env := newSecurityEnv(t)
	return env, substrateOn(t, env)
}

// A scan of a repository set to Substrate runs there, also in an engine with no
// cluster. Its log is kept once its actor is done, and then the actor goes.
func TestSecurityOnSubstrate(t *testing.T) {
	t.Parallel()
	env, f := secSubstrate(t)
	env.Engine.Launcher = nil
	sc := secQueue(t, env, testProjectPath, testProjectID, 0)
	secLaunch(env)
	got := secScan(t, env, sc.ID)
	name := kube.SecurityJobName(sc.ID)
	if got.State != store.SecurityRunning || got.Runner != store.RunnerSubstrate || got.JobName != name || len(f.Events("launch "+name)) != 1 {
		t.Fatalf("scan = %+v, launches %q; want it on Substrate\n%s", got, f.Events("launch"), env.Logs())
	}
	secFinish(t, env, got, store.SecurityResult{Status: store.SecurityComplete})
	secSweep(env)
	if got := f.Events("delete"); len(got) != 0 {
		t.Fatalf("deletes = %q; want none before the actor is done", got)
	}
	f.set(name, kube.Observation{Exists: true, Finished: true, FinishedAt: env.Now()})
	secSweep(env)
	if got := f.Events("delete"); !slices.Equal(got, []string{"delete " + name}) {
		t.Errorf("deletes = %q; want the actor's\n%s", got, env.Logs())
	}
	if text, found, err := env.Store.RunLog(env.ctx, got.RunID); err != nil || !found || !strings.Contains(text, "log of "+name) {
		t.Errorf("log = %q, %v, %v; want it kept", text, found, err)
	}
	secSweep(env)
	if n := len(f.Events("delete")); n != 1 {
		t.Errorf("%d deletes after one more sweep; want 1", n)
	}
}

// With no free worker a scan waits in the queue for 30 s, and the scan behind it
// runs meanwhile.
func TestSecurityNoCapacityRequeues(t *testing.T) {
	t.Parallel()
	env, f := secSubstrate(t)
	dashboardRepo(t, env, store.DashboardRepo{Instance: testInstance, Project: "acme/gadgets", CreatedBy: "alice"})
	f.launchErr = fmt.Errorf("start actor: %w", kube.ErrNoCapacity)
	first := secQueue(t, env, testProjectPath, testProjectID, 0)
	behind := secQueue(t, env, "acme/gadgets", 9, time.Second)
	secLaunch(env)
	if got := secScan(t, env, first.ID); got.State != store.SecurityQueued || got.JobName != "" || got.StartedAt != nil {
		t.Errorf("scan = %+v; want it queued again\n%s", got, env.Logs())
	}
	got := secScan(t, env, behind.ID)
	if got.State != store.SecurityRunning || got.Runner != store.RunnerKubernetes || secJob(t, env, behind.ID) == nil {
		t.Fatalf("the scan behind it = %s on %q; want it running as a Job\n%s", got.State, got.Runner, env.Logs())
	}
	secFinish(t, env, got, store.SecurityResult{Status: store.SecurityComplete})

	f.launchErr = nil
	env.SetNow(env.Now().Add(waitDelay - time.Second))
	secLaunch(env)
	if n := len(f.Events("launch")); n != 1 {
		t.Errorf("%d launches before the wait is over; want 1", n)
	}
	env.SetNow(env.Now().Add(time.Second))
	secLaunch(env)
	if got := secScan(t, env, first.ID); got.State != store.SecurityRunning || got.Runner != store.RunnerSubstrate {
		t.Errorf("scan = %s on %q; want it running on Substrate\n%s", got.State, got.Runner, env.Logs())
	}
}

// What an earlier launch of a scan left behind is deleted, and the scan waits in
// the queue.
func TestSecurityLeftoverActorRequeues(t *testing.T) {
	t.Parallel()
	env, f := secSubstrate(t)
	f.launchErr = fmt.Errorf("record actor: %w", kube.ErrAlreadyExists)
	sc := secQueue(t, env, testProjectPath, testProjectID, 0)
	secLaunch(env)
	name := kube.SecurityJobName(sc.ID)
	if got := f.Events(""); !slices.Equal(got, []string{"launch " + name, "delete " + name}) {
		t.Errorf("events = %q; want one launch, then the delete", got)
	}
	if got := secScan(t, env, sc.ID); got.State != store.SecurityQueued {
		t.Errorf("scan = %s %q; want it queued again", got.State, got.Reason)
	}
}

// A cancel during a launch on Substrate ends the scan as cancelled, whatever the
// launch says. The cancel is what stopped it.
func TestSecurityCancelDuringActorLaunch(t *testing.T) {
	t.Parallel()
	env, f := secSubstrate(t)
	for _, launchErr := range []error{errors.New("start actor: canceled"), kube.ErrNoCapacity} {
		sc := secQueue(t, env, testProjectPath, testProjectID, 0)
		f.launchErr = launchErr
		f.during = func(string) {
			if _, ok, err := env.Store.RequestSecurityCancel(env.ctx, sc.ID, env.Now()); err != nil || !ok {
				t.Errorf("cancel = %v, %v", ok, err)
			}
		}
		secLaunch(env)
		if got := secScan(t, env, sc.ID); got.State != store.SecurityPartial || got.Reason != "cancelled" {
			t.Errorf("%v: scan = %s %q; want partial, cancelled", launchErr, got.State, got.Reason)
		}
	}
}

// When Substrate does not answer, one launch finds out. That scan and the next
// one on Substrate wait in the queue, and a scan on Kubernetes runs meanwhile.
func TestSecuritySubstrateDown(t *testing.T) {
	t.Parallel()
	env, f := secSubstrate(t)
	backend := store.RunnerSubstrate
	dashboardRepo(t, env, store.DashboardRepo{Instance: testInstance, Project: "acme/gadgets", CreatedBy: "alice", RunBackend: &backend})
	dashboardRepo(t, env, store.DashboardRepo{Instance: testInstance, Project: "acme/tools", CreatedBy: "alice"})
	f.launchErr = fmt.Errorf("create actor: %w", status.Error(codes.DeadlineExceeded, "no answer"))
	first := secQueue(t, env, testProjectPath, testProjectID, 0)
	second := secQueue(t, env, "acme/gadgets", 9, time.Second)
	job := secQueue(t, env, "acme/tools", 10, 2*time.Second)
	secLaunch(env)
	if n := len(f.Events("launch")); n != 1 {
		t.Errorf("%d launches; want 1\n%s", n, env.Logs())
	}
	for _, sc := range []store.SecurityScan{first, second} {
		if got := secScan(t, env, sc.ID); got.State != store.SecurityQueued || got.JobName != "" {
			t.Errorf("scan of %s = %s %q; want it queued again", sc.Project, got.State, got.Reason)
		}
	}
	got := secScan(t, env, job.ID)
	if got.State != store.SecurityRunning || secJob(t, env, job.ID) == nil {
		t.Fatalf("the scan on Kubernetes = %s %q; want it running\n%s", got.State, got.Reason, env.Logs())
	}
	secFinish(t, env, got, store.SecurityResult{Status: store.SecurityComplete})

	f.launchErr = nil
	env.SetNow(env.Now().Add(launchPauseTime - time.Second))
	secLaunch(env)
	if n := len(f.Events("launch")); n != 1 {
		t.Errorf("%d launches before the pause is over; want 1", n)
	}
	env.SetNow(env.Now().Add(time.Second))
	secLaunch(env)
	if got := secScan(t, env, first.ID); got.State != store.SecurityRunning || got.Runner != store.RunnerSubstrate {
		t.Errorf("scan = %s on %q; want it running on Substrate\n%s", got.State, got.Runner, env.Logs())
	}
}

// The leader's loop ends a cancelled scan on Substrate once its actor is
// deleted: nothing is left to post a result. The request only records the
// cancel. A delete that fails is tried again by the sweep, and does not hold up
// the other scans.
func TestSecurityCancelEndsActorScan(t *testing.T) {
	t.Parallel()
	env, f := secSubstrate(t)
	env.Engine.Config.Security.MaxRunning = 2
	backend := store.RunnerSubstrate
	dashboardRepo(t, env, store.DashboardRepo{Instance: testInstance, Project: "acme/gadgets", CreatedBy: "alice", RunBackend: &backend})
	// The loop takes the oldest first, so the scan whose delete fails comes
	// before the other one.
	stuck := secQueue(t, env, testProjectPath, testProjectID, 0)
	other := secQueue(t, env, "acme/gadgets", 9, time.Second)
	secLaunch(env)
	f.deleteErr = map[string]error{kube.SecurityJobName(stuck.ID): errors.New("unavailable")}
	for _, sc := range []store.SecurityScan{stuck, other} {
		got, err := env.Engine.CancelSecurityScan(env.ctx, testInstance, sc.Project, sc.ID)
		if err != nil {
			t.Fatalf("CancelSecurityScan: %v", err)
		}
		if got.State != store.SecurityRunning || got.CancelRequestedAt == nil {
			t.Errorf("scan of %s = %s %q; want it running with the cancel asked\n%s", sc.Project, got.State, got.Reason, env.Logs())
		}
	}
	if d := f.Events("delete"); len(d) != 0 {
		t.Errorf("deletes = %q; want none in the request", d)
	}

	env.Engine.stopCancelledScans(env.ctx)
	if got := secScan(t, env, stuck.ID); got.State != store.SecurityRunning {
		t.Errorf("scan = %s %q; want it running until its actor is gone", got.State, got.Reason)
	}
	if got := secScan(t, env, other.ID); got.State != store.SecurityPartial || got.Reason != "cancelled" {
		t.Errorf("scan = %s %q; want partial, cancelled\n%s", got.State, got.Reason, env.Logs())
	}
	secSweep(env)
	if got := secScan(t, env, stuck.ID); got.State != store.SecurityRunning {
		t.Errorf("scan = %s %q after a second failed delete; want it running", got.State, got.Reason)
	}
	f.deleteErr = nil
	secSweep(env)
	if got := secScan(t, env, stuck.ID); got.State != store.SecurityPartial || got.Reason != "cancelled" {
		t.Errorf("scan = %s %q; want partial, cancelled", got.State, got.Reason)
	}
}

// A cancel that comes during the launch ends the scan after it, and the actor
// that the launch made is deleted.
func TestSecurityCancelBeforeActor(t *testing.T) {
	t.Parallel()
	env, f := secSubstrate(t)
	sc := secQueue(t, env, testProjectPath, testProjectID, 0)
	name := kube.SecurityJobName(sc.ID)
	f.during = func(string) {
		if _, err := env.Engine.CancelSecurityScan(env.ctx, testInstance, testProjectPath, sc.ID); err != nil {
			t.Errorf("CancelSecurityScan: %v", err)
		}
	}
	secLaunch(env)
	env.Engine.stopCancelledScans(env.ctx)
	if got := secScan(t, env, sc.ID); got.State != store.SecurityPartial || got.Reason != "cancelled" {
		t.Errorf("scan = %s %q; want partial, cancelled\n%s", got.State, got.Reason, env.Logs())
	}
	if a, found, err := env.Store.ActorRun(env.ctx, name); err != nil || !found || !a.Closed {
		t.Errorf("actor run = %+v, %v, %v; want it closed\n%s", a, found, err, env.Logs())
	}
}

// The cancel arrives on an engine that does not lead. It leaves the actor alone,
// and the loop of the engine that leads ends the scan. Not parallel: it changes a
// package variable.
func TestSecurityCancelOnAFollower(t *testing.T) {
	// The loop makes no pass of its own, so only the signal can end the scan.
	old := securityPassInterval
	securityPassInterval = time.Hour
	t.Cleanup(func() { securityPassInterval = old })
	env, f := secSubstrate(t)
	leader := env.Engine
	leader.Pod, leader.Scans = "a", true
	// Room for a second scan, whose launch shows that the loop is past its
	// first pass. That pass also ends cancelled scans, and here the wake must.
	leader.Config.Security.MaxRunning = 2
	follower := env.newEngine(leader.Config, leader.Launcher)
	follower.Pod = "b"
	followerRunner := &fakeRunner{store: env.Store}
	follower.Substrate = followerRunner

	sc := secQueue(t, env, testProjectPath, testProjectID, 0)
	secLaunch(env)
	backend := store.RunnerSubstrate
	dashboardRepo(t, env, store.DashboardRepo{Instance: testInstance, Project: "acme/gadgets", CreatedBy: "alice", RunBackend: &backend})
	secQueue(t, env, "acme/gadgets", 9, time.Second)
	launched := make(chan struct{})
	f.during = func(string) { close(launched) }

	startTerm(t, leader)
	hearing(t, env, leader)
	ctx, stop := context.WithCancel(env.ctx)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		leader.RunSecurityScans(ctx)
	}()
	t.Cleanup(func() {
		stop()
		<-ended
	})
	select {
	case <-launched:
	case <-time.After(10 * time.Second):
		t.Fatalf("the loop launched nothing\n%s", env.Logs())
	}

	got, err := follower.CancelSecurityScan(env.ctx, testInstance, testProjectPath, sc.ID)
	if err != nil {
		t.Fatalf("CancelSecurityScan: %v", err)
	}
	if got.State != store.SecurityRunning || got.CancelRequestedAt == nil {
		t.Errorf("scan = %s %q; want it running with the cancel asked", got.State, got.Reason)
	}
	// Sooner than the next sweep of the loop, which ends the scan too.
	for end := time.Now().Add(securitySweepInterval / 2); ; time.Sleep(10 * time.Millisecond) {
		if got = secScan(t, env, sc.ID); got.State != store.SecurityRunning {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("the leader did not end the scan\n%s", env.Logs())
		}
	}
	if got.State != store.SecurityPartial || got.Reason != "cancelled" {
		t.Errorf("scan = %s %q; want partial, cancelled", got.State, got.Reason)
	}
	if d := followerRunner.Events("delete"); len(d) != 0 {
		t.Errorf("the follower deleted %q", d)
	}
}

// A scan on Kubernetes: a follower deletes the Job itself.
func TestSecurityCancelOfAJobOnAFollower(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t)
	sc := secQueue(t, env, testProjectPath, testProjectID, 0)
	secLaunch(env)
	if secJob(t, env, sc.ID) == nil {
		t.Fatalf("no Job\n%s", env.Logs())
	}
	// It never starts a term, so it does not lead.
	follower := env.newEngine(env.Engine.Config, env.Engine.Launcher)

	got, err := follower.CancelSecurityScan(env.ctx, testInstance, testProjectPath, sc.ID)
	if err != nil {
		t.Fatalf("CancelSecurityScan: %v", err)
	}
	if got.State != store.SecurityRunning || got.CancelRequestedAt == nil {
		t.Errorf("scan = %s %q; want it running until pergent posts", got.State, got.Reason)
	}
	if secJob(t, env, sc.ID) != nil {
		t.Errorf("the Job is still there\n%s", env.Logs())
	}
}

// The actor of a scan with too much source stays until it exits, so its log is
// kept.
func TestSecuritySourceTooLargeKeepsActor(t *testing.T) {
	t.Parallel()
	env, f := secSubstrate(t)
	sc := secQueue(t, env, testProjectPath, testProjectID, 0)
	secLaunch(env)
	name := kube.SecurityJobName(sc.ID)
	if err := env.Engine.SecuritySourceTooLarge(env.ctx, sc.ID, f.tokens[name]); err != nil {
		t.Fatal(err)
	}
	if got := secScan(t, env, sc.ID); got.State != store.SecurityFailed || len(f.Events("delete"))+len(f.Events("log")) != 0 {
		t.Fatalf("scan = %s, events %q; want it failed and its actor left", got.State, f.Events(""))
	}
	f.set(name, kube.Observation{Exists: true, Finished: true, FinishedAt: env.Now()})
	secSweep(env)
	if got := append(f.Events("log"), f.Events("delete")...); !slices.Equal(got, []string{"log " + name, "delete " + name}) {
		t.Errorf("events = %q; want the log, then the delete", got)
	}
}

// A worker that is down holds one scan for 30 s, and starts no pause.
func TestSecurityWorkerDownRequeues(t *testing.T) {
	t.Parallel()
	env, f := secSubstrate(t)
	f.launchErr = fmt.Errorf("start actor: %w: %w", kube.ErrWorkerDown, status.Error(codes.Unavailable, "connection refused"))
	sc := secQueue(t, env, testProjectPath, testProjectID, 0)
	secLaunch(env)
	if got := secScan(t, env, sc.ID); got.State != store.SecurityQueued || got.JobName != "" {
		t.Errorf("scan = %s %q; want it queued again\n%s", got.State, got.Reason, env.Logs())
	}
	if _, paused := env.Engine.launchPause(store.RunnerSubstrate); paused {
		t.Error("one worker paused every launch")
	}
	f.launchErr = nil
	env.SetNow(env.Now().Add(waitDelay))
	secLaunch(env)
	if got := secScan(t, env, sc.ID); got.State != store.SecurityRunning || got.Runner != store.RunnerSubstrate {
		t.Errorf("scan = %s on %q; want it running on Substrate\n%s", got.State, got.Runner, env.Logs())
	}
}

// A scan whose launch fails shows a fixed reason. The log of pergent.sh has the
// text of Substrate.
func TestSecurityLaunchFailsOnSubstrate(t *testing.T) {
	t.Parallel()
	env, f := secSubstrate(t)
	f.launchErr = fmt.Errorf("create actor: %w", status.Error(codes.PermissionDenied, "atespace reviews at 10.0.0.9"))
	sc := secQueue(t, env, testProjectPath, testProjectID, 0)
	secLaunch(env)
	if got := secScan(t, env, sc.ID); got.State != store.SecurityFailed || got.Reason != msgSecurityStart {
		t.Errorf("scan = %s %q; want it failed with the fixed reason", got.State, got.Reason)
	}
	if !strings.Contains(env.Logs(), "10.0.0.9") {
		t.Errorf("log = %s; want the text", env.Logs())
	}
}

// The number an admin set counts instead of security.max_running, from the next
// pass on. A lower one stops no running scan.
func TestSecurityMaxRunningFromSettings(t *testing.T) {
	t.Parallel()
	env := newSecurityEnv(t) // security.max_running is 1
	ids := []string{secQueue(t, env, testProjectPath, testProjectID, 0).ID}
	// A repository has one active scan at most.
	for i, project := range []string{"acme/gadgets", "acme/tools", "acme/docs"} {
		dashboardRepo(t, env, store.DashboardRepo{Instance: testInstance, Project: project, CreatedBy: "alice"})
		ids = append(ids, secQueue(t, env, project, int64(8+i), time.Duration(i+1)*time.Second).ID)
	}
	running := func() (n int) {
		for _, id := range ids {
			if secScan(t, env, id).State == store.SecurityRunning {
				n++
			}
		}
		return n
	}
	for _, step := range []struct{ set, want int }{{0, 1}, {3, 3}, {2, 3}} {
		if _, err := env.Store.SetSecurityMaxRunning(env.ctx, step.set, env.Now()); err != nil {
			t.Fatal(err)
		}
		secLaunch(env)
		if got := running(); got != step.want {
			t.Errorf("with the setting %d: %d scans run, want %d\n%s", step.set, got, step.want, env.Logs())
		}
	}
}
