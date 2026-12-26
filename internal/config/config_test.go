package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/gopaytech/pergent.sh/internal/store"
)

func loadValid(t *testing.T) *Config {
	t.Helper()
	cfg, err := Load("testdata/valid.yaml")
	if err != nil {
		t.Fatalf("Load valid.yaml: %v", err)
	}
	return cfg
}

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadValid(t *testing.T) {
	cfg := loadValid(t)

	if cfg.Listen != ":8080" {
		t.Errorf("Listen = %q, want :8080", cfg.Listen)
	}
	if cfg.CallbackURL != cfg.PublicURL {
		t.Errorf("CallbackURL = %q, want PublicURL %q", cfg.CallbackURL, cfg.PublicURL)
	}
	if cfg.Jobs.Image != "ghcr.io/gopaytech/pergent:v0.17.0@sha256:067ad159a7ff9c4074772edaff30274899edddc2f28fe4d634141d87104430be" {
		t.Errorf("Jobs.Image = %q", cfg.Jobs.Image)
	}
	if cfg.Jobs.MaxRunning != 5 {
		t.Errorf("Jobs.MaxRunning = %d, want 5", cfg.Jobs.MaxRunning)
	}
	if cfg.Jobs.Timeout != 30*time.Minute {
		t.Errorf("Jobs.Timeout = %v, want 30m", cfg.Jobs.Timeout)
	}
	if cfg.Jobs.Concurrency != 4 {
		t.Errorf("Jobs.Concurrency = %d, want 4", cfg.Jobs.Concurrency)
	}
	if got := cfg.Repositories[0].FailureStatus; got != "failed" {
		t.Errorf("FailureStatus = %q, want failed", got)
	}
	if got := cfg.Repositories[0].BlockingStatus; got != BlockingStatusFailed {
		t.Errorf("BlockingStatus = %q, want failed", got)
	}
	if cfg.LLM.APIKeyEnv != "OPENCODE_API_KEY" {
		t.Errorf("LLM.APIKeyEnv = %q", cfg.LLM.APIKeyEnv)
	}

	if got := cfg.Jobs.WorkSize.String(); got != "20Gi" {
		t.Errorf("Jobs.WorkSize = %q, want 20Gi", got)
	}

	res := cfg.Jobs.Resources
	for _, c := range []struct {
		list corev1.ResourceList
		name corev1.ResourceName
		want string
	}{
		{res.Requests, corev1.ResourceCPU, "500m"},
		{res.Requests, corev1.ResourceMemory, "1Gi"},
		{res.Limits, corev1.ResourceCPU, "2"},
		{res.Limits, corev1.ResourceMemory, "4Gi"},
	} {
		got := c.list[c.name]
		if got.Cmp(resource.MustParse(c.want)) != 0 {
			t.Errorf("default %s = %s, want %s", c.name, got.String(), c.want)
		}
	}

	if inst, ok := cfg.Instance("main"); !ok || inst.URL != "https://gitlab.example.com" {
		t.Errorf("Instance(main) = %+v, %v", inst, ok)
	}
	if _, ok := cfg.Instance("other"); ok {
		t.Error("Instance(other) found, want not found")
	}
	if repo, ok := cfg.Repository("main", "acme/widgets"); !ok || repo.Project != "acme/widgets" {
		t.Errorf("Repository = %+v, %v", repo, ok)
	}
	if _, ok := cfg.Repository("main", "acme/other"); ok {
		t.Error("Repository(acme/other) found, want not found")
	}
}

func TestValidateRejects(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(c *Config)
		wantErr string
	}{
		{"image without tag", func(c *Config) { c.Jobs.Image = "ghcr.io/gopaytech/pergent" }, "pinned"},
		{"image latest", func(c *Config) { c.Jobs.Image = "ghcr.io/gopaytech/pergent:latest" }, "pinned"},
		{"image registry port but no tag", func(c *Config) { c.Jobs.Image = "registry.example.com:5000/pergent" }, "pinned"},
		{"bad failure_status", func(c *Config) { c.Repositories[0].FailureStatus = "maybe" }, "failure_status"},
		{"bad blocking_status", func(c *Config) { c.Repositories[0].BlockingStatus = "maybe" }, "blocking_status"},
		{"blocking_status success", func(c *Config) { c.Repositories[0].BlockingStatus = "success" }, "blocking_status"},
		{"unknown instance", func(c *Config) { c.Repositories[0].GitLab = "nope" }, "unknown gitlab instance"},
		{"duplicate repository", func(c *Config) { c.Repositories = append(c.Repositories, c.Repositories[0]) }, "duplicate repository"},
		{"duplicate instance", func(c *Config) { c.GitLab = append(c.GitLab, c.GitLab[0]) }, "duplicate gitlab instance"},
		{"empty public_url", func(c *Config) { c.PublicURL = "" }, "public_url"},
		{"http public_url", func(c *Config) { c.PublicURL = "http://pergent.example.com" }, "https"},
		{"trailing slash public_url", func(c *Config) { c.PublicURL = "https://pergent.example.com/" }, "trailing slash"},
		{"http gitlab url", func(c *Config) { c.GitLab[0].URL = "http://gitlab.example.com" }, "https"},
		{"missing namespace", func(c *Config) { c.Jobs.Namespace = "" }, "namespace"},
		{"bad instance name", func(c *Config) { c.GitLab[0].Name = "Main_1" }, "instance name"},
		{"max_running zero", func(c *Config) { c.Jobs.MaxRunning = 0 }, "max_running"},
		{"concurrency zero", func(c *Config) { c.Jobs.Concurrency = 0 }, "concurrency"},
		{"empty skills list", func(c *Config) { c.Repositories[0].Skills = []string{} }, "skills"},
		{"team skill", func(c *Config) { c.Repositories[0].Skills = []string{"lint", "team:x"} },
			`repositories[0].skills: "team:x": a config file can't name a team skill`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := loadValid(t)
			tt.mutate(cfg)
			err := cfg.Validate()
			if err == nil {
				t.Fatalf("Validate() = nil, want error containing %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate() = %q, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

// TestConfigRefusesTeamSkill is the exact startup error for a team: entry.
func TestConfigRefusesTeamSkill(t *testing.T) {
	cfg := loadValid(t)
	cfg.Repositories[0].Skills = []string{"team:x"}
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), `repositories[0].skills: "team:x": a config file can't name a team skill`) {
		t.Fatalf("Validate() = %v, want the team skill refusal", err)
	}
}

func TestImageDigestAllowed(t *testing.T) {
	cfg := loadValid(t)
	cfg.Jobs.Image = "ghcr.io/gopaytech/pergent@sha256:" + strings.Repeat("a", 64)
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() with digest image: %v", err)
	}
	cfg.Jobs.Image = "registry.example.com:5000/pergent:v0.1.0"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() with registry port and tag: %v", err)
	}
}

func TestLoadRejectsExplicitZeroAndUnknownKeys(t *testing.T) {
	base, err := os.ReadFile("testdata/valid.yaml")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		extra   string
		wantErr string
	}{
		{"max_running 0", "\n  max_running: 0\n", "max_running"},
		{"concurrency 0", "\n  concurrency: 0\n", "concurrency"},
		{"unknown key in jobs", "\n  namespce: typo\n", "namespce"},
		{"bad timeout", "\n  timeout: soon\n", "timeout"},
		{"bad quantity", "\n  resources:\n    requests:\n      cpu: lots\n", "lots"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeConfig(t, string(base)+strings.TrimPrefix(tt.extra, "\n"))
			_, err := Load(path)
			if err == nil {
				t.Fatalf("Load() = nil, want error containing %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Load() = %q, want it to contain %q", err, tt.wantErr)
			}
		})
	}

	t.Run("unknown top-level key", func(t *testing.T) {
		_, err := Load(writeConfig(t, string(base)+"surprise: 1\n"))
		if err == nil || !strings.Contains(err.Error(), "surprise") {
			t.Fatalf("Load() = %v, want unknown-key error naming surprise", err)
		}
	})
}

func TestLoadJobsOverrides(t *testing.T) {
	base, err := os.ReadFile("testdata/valid.yaml")
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(string(base), "  namespace: pergent\n", `  namespace: pergent
  timeout: 25m
  max_running: 2
  concurrency: 1
  resources:
    requests:
      cpu: 250m
      memory: 512Mi
    limits:
      memory: 2Gi
`, 1)
	cfg, err := Load(writeConfig(t, body))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Jobs.Timeout != 25*time.Minute || cfg.Jobs.MaxRunning != 2 || cfg.Jobs.Concurrency != 1 {
		t.Errorf("overrides not applied: %+v", cfg.Jobs)
	}
	res := cfg.Jobs.Resources
	if q := res.Requests[corev1.ResourceCPU]; q.Cmp(resource.MustParse("250m")) != 0 {
		t.Errorf("requests cpu = %s", q.String())
	}
	if _, ok := res.Limits[corev1.ResourceCPU]; ok {
		t.Error("limits cpu set, want only the configured memory limit (no default merge)")
	}
	if q := res.Limits[corev1.ResourceMemory]; q.Cmp(resource.MustParse("2Gi")) != 0 {
		t.Errorf("limits memory = %s", q.String())
	}
}

func TestSecrets(t *testing.T) {
	inst := Instance{
		Name:             "main",
		ReviewTokenEnv:   "PERGENT_TEST_REVIEW",
		ApproveTokenEnv:  "PERGENT_TEST_APPROVE",
		WebhookSecretEnv: "PERGENT_TEST_WEBHOOK",
	}
	t.Setenv("PERGENT_TEST_REVIEW", "r")
	t.Setenv("PERGENT_TEST_APPROVE", "a")
	t.Setenv("PERGENT_TEST_WEBHOOK", "w")
	review, approve, webhook, err := inst.Secrets()
	if err != nil || review != "r" || approve != "a" || webhook != "w" {
		t.Fatalf("Secrets() = %q %q %q %v", review, approve, webhook, err)
	}
}

// With approve_with_review_bot there is no approve token to read.
func TestSecretsWithReviewBotApprover(t *testing.T) {
	t.Setenv("GL_REVIEW", "review")
	t.Setenv("GL_HOOK", "hook")
	inst := Instance{Name: "corp", ReviewTokenEnv: "GL_REVIEW", WebhookSecretEnv: "GL_HOOK", ApproveWithReviewBot: true}
	review, approve, webhook, err := inst.Secrets()
	if err != nil {
		t.Fatalf("Secrets: %v", err)
	}
	if review != "review" || approve != "" || webhook != "hook" {
		t.Errorf("Secrets = %q, %q, %q", review, approve, webhook)
	}
}

// approve_with_review_bot: true in the file loads without an approve token.
func TestLoadGitLabApproveWithReviewBot(t *testing.T) {
	base, err := os.ReadFile("testdata/valid.yaml")
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(string(base), "    approve_token_env: GITLAB_APPROVE_TOKEN\n", "    approve_with_review_bot: true\n", 1)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.GitLab[0]; !got.ApproveWithReviewBot || got.ApproveTokenEnv != "" {
		t.Errorf("gitlab[0] = %+v", got)
	}
}

func TestSecretsMissingEnv(t *testing.T) {
	t.Setenv("PERGENT_TEST_APPROVE", "a")
	t.Setenv("PERGENT_TEST_WEBHOOK", "w")
	inst := Instance{
		Name:             "main",
		ReviewTokenEnv:   "PERGENT_TEST_REVIEW_UNSET",
		ApproveTokenEnv:  "PERGENT_TEST_APPROVE",
		WebhookSecretEnv: "PERGENT_TEST_WEBHOOK",
	}
	_, _, _, err := inst.Secrets()
	if err == nil {
		t.Fatal("Secrets() = nil error, want error")
	}
	if !strings.Contains(err.Error(), "PERGENT_TEST_REVIEW_UNSET") {
		t.Fatalf("error %q does not name the env var", err)
	}
}

func loadGitHub(t *testing.T) *Config {
	t.Helper()
	cfg, err := Load("testdata/github.yaml")
	if err != nil {
		t.Fatalf("Load github.yaml: %v", err)
	}
	return cfg
}

func TestLoadGitHubMixed(t *testing.T) {
	cfg := loadGitHub(t)

	gh, ok := cfg.GitHubInstance("gh")
	if !ok {
		t.Fatal("GitHubInstance(gh) not found")
	}
	if gh.APIURL != "https://api.github.com" {
		t.Errorf("APIURL default = %q", gh.APIURL)
	}
	if gh.ReviewApp.AppID != 1001 || gh.ReviewApp.PrivateKeyEnv != "GITHUB_REVIEW_APP_KEY" {
		t.Errorf("ReviewApp = %+v", gh.ReviewApp)
	}
	if gh.ApproveApp == nil || gh.ApproveApp.AppID != 1002 || gh.ApproveApp.PrivateKeyEnv != "GITHUB_APPROVE_APP_KEY" {
		t.Errorf("ApproveApp = %+v", gh.ApproveApp)
	}
	if gh.ApproveTokenEnv != "" || gh.WebhookSecretEnv != "GITHUB_WEBHOOK_SECRET" {
		t.Errorf("gh = %+v", gh)
	}

	tok, ok := cfg.GitHubInstance("gh-token")
	if !ok || tok.ApproveApp != nil || tok.ApproveTokenEnv != "GITHUB_APPROVE_TOKEN" ||
		tok.APIURL != "https://github.example.com/api/v3" {
		t.Errorf("gh-token = %+v, %v", tok, ok)
	}
	if _, ok := cfg.GitHubInstance("main"); ok {
		t.Error("GitHubInstance(main) found; main is a GitLab instance")
	}
	if _, ok := cfg.Instance("gh"); ok {
		t.Error("Instance(gh) found; Instance is GitLab-only")
	}

	for name, want := range map[string]string{"main": "gitlab", "gh": "github", "gh-token": "github"} {
		if got, ok := cfg.Platform(name); !ok || got != want {
			t.Errorf("Platform(%q) = %q, %v; want %q", name, got, ok, want)
		}
	}
	if got, ok := cfg.Platform("nope"); ok || got != "" {
		t.Errorf("Platform(nope) = %q, %v", got, ok)
	}

	repo := cfg.Repositories[1]
	if repo.GitHub != "gh" || repo.GitLab != "" || repo.Project != "acme/widgets" ||
		repo.FailureStatus != FailureStatusNeutral || repo.BlockingStatus != BlockingStatusNeutral {
		t.Errorf("github repository = %+v", repo)
	}
	if cfg.Repositories[0].FailureStatus != FailureStatusFailed {
		t.Errorf("gitlab repository default failure_status = %q", cfg.Repositories[0].FailureStatus)
	}
	// Repository stays GitLab-only: the same project path on GitHub is not it.
	if r, ok := cfg.Repository("gh", "acme/widgets"); ok {
		t.Errorf("Repository(gh, ...) = %+v, want not found", r)
	}
}

func TestValidateRejectsGitHub(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(c *Config)
		wantErr string
	}{
		{"name used by both platforms", func(c *Config) { c.GitHub[0].Name = "main" }, "both gitlab and github"},
		{"duplicate github instance", func(c *Config) { c.GitHub[1].Name = "gh" }, "duplicate github instance"},
		{"bad github instance name", func(c *Config) { c.GitHub[0].Name = "GH_1" }, "github[0]: instance name"},
		{"repository with both platforms", func(c *Config) { c.Repositories[1].GitLab = "main" }, "exactly one of gitlab and github"},
		{"repository with neither platform", func(c *Config) { c.Repositories[1].GitHub = "" }, "exactly one of gitlab and github"},
		{"unknown github instance", func(c *Config) { c.Repositories[1].GitHub = "nope" }, "unknown github instance"},
		{"github repository names a gitlab instance", func(c *Config) { c.Repositories[1].GitHub = "main" }, "unknown github instance"},
		{"gitlab repository names a github instance", func(c *Config) { c.Repositories[0].GitLab = "gh" }, "unknown gitlab instance"},
		{"project without owner", func(c *Config) { c.Repositories[1].Project = "widgets" }, "owner/name"},
		{"project with subgroup", func(c *Config) { c.Repositories[1].Project = "acme/team/widgets" }, "owner/name"},
		{"project with empty owner", func(c *Config) { c.Repositories[1].Project = "/widgets" }, "owner/name"},
		{"project with empty name", func(c *Config) { c.Repositories[1].Project = "acme/" }, "owner/name"},
		{"duplicate github repository", func(c *Config) { c.Repositories = append(c.Repositories, c.Repositories[1]) }, "duplicate repository"},
		{"duplicate github repository, other case", func(c *Config) {
			r := c.Repositories[1]
			r.Project = "Acme/Widgets"
			c.Repositories = append(c.Repositories, r)
		}, "duplicate repository"},
		{"duplicate gitlab repository, other case", func(c *Config) {
			r := c.Repositories[0]
			r.Project = "Acme/Widgets"
			c.Repositories = append(c.Repositories, r)
		}, "duplicate repository"},
		{"gitlab approve token and review bot", func(c *Config) { c.GitLab[0].ApproveWithReviewBot = true }, "exactly one of approve_token_env and approve_with_review_bot"},
		{"gitlab no approver", func(c *Config) { c.GitLab[0].ApproveTokenEnv = "" }, "exactly one of approve_token_env and approve_with_review_bot"},
		{"bad failure_status on github repository", func(c *Config) { c.Repositories[1].FailureStatus = "maybe" }, "failure_status"},
		{"http api_url", func(c *Config) { c.GitHub[0].APIURL = "http://api.github.com" }, "github[0].api_url"},
		{"api_url with trailing slash", func(c *Config) { c.GitHub[0].APIURL = "https://api.github.com/" }, "trailing slash"},
		{"api_url with userinfo", func(c *Config) { c.GitHub[0].APIURL = "https://user:pw@api.github.com" }, "credentials"},
		{"api_url not a url", func(c *Config) { c.GitHub[0].APIURL = "api.github.com" }, "api_url"},
		{"review app_id zero", func(c *Config) { c.GitHub[0].ReviewApp.AppID = 0 }, "review_app.app_id"},
		{"review app_id negative", func(c *Config) { c.GitHub[0].ReviewApp.AppID = -3 }, "review_app.app_id"},
		{"review private_key_env empty", func(c *Config) { c.GitHub[0].ReviewApp.PrivateKeyEnv = "" }, "review_app.private_key_env"},
		{"webhook_secret_env empty", func(c *Config) { c.GitHub[0].WebhookSecretEnv = "" }, "webhook_secret_env"},
		{"approve app_id zero", func(c *Config) { c.GitHub[0].ApproveApp.AppID = 0 }, "approve_app.app_id"},
		{"approve private_key_env empty", func(c *Config) { c.GitHub[0].ApproveApp.PrivateKeyEnv = "" }, "approve_app.private_key_env"},
		{"app and token approvers", func(c *Config) { c.GitHub[0].ApproveTokenEnv = "SOME_TOKEN" }, "exactly one of approve_app, approve_token_env and approve_with_review_app"},
		{"app and review app approvers", func(c *Config) { c.GitHub[0].ApproveWithReviewApp = true }, "exactly one of approve_app, approve_token_env and approve_with_review_app"},
		{"token and review app approvers", func(c *Config) {
			c.GitHub[1].ApproveWithReviewApp = true
		}, "exactly one of approve_app, approve_token_env and approve_with_review_app"},
		{"no approver", func(c *Config) { c.GitHub[0].ApproveApp = nil }, "exactly one of approve_app, approve_token_env and approve_with_review_app"},
		{"approve app is the review app", func(c *Config) { c.GitHub[0].ApproveApp.AppID = c.GitHub[0].ReviewApp.AppID }, "approve_app.app_id must differ from review_app.app_id"},
		{"approve app is the review app, hint", func(c *Config) { c.GitHub[0].ApproveApp.AppID = c.GitHub[0].ReviewApp.AppID }, "; to approve with the review App, set approve_with_review_app: true"},
		{"approve app shares the review key env", func(c *Config) {
			c.GitHub[0].ApproveApp.PrivateKeyEnv = c.GitHub[0].ReviewApp.PrivateKeyEnv
		}, "approve_app.private_key_env must differ from review_app.private_key_env"},
		{"approve app shares the review key env, hint", func(c *Config) {
			c.GitHub[0].ApproveApp.PrivateKeyEnv = c.GitHub[0].ReviewApp.PrivateKeyEnv
		}, "; to approve with the review App, set approve_with_review_app: true"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := loadGitHub(t)
			tt.mutate(cfg)
			err := cfg.Validate()
			if err == nil {
				t.Fatalf("Validate() = nil, want error containing %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate() = %q, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestLoadGitHubRejectsBadYAML(t *testing.T) {
	base, err := os.ReadFile("testdata/github.yaml")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, from, to, wantErr string
	}{
		{"unknown key in review_app", "      app_id: 1001\n", "      app_id: 1001\n      app_idd: 1\n", "app_idd"},
		{"unknown key in github instance", "    webhook_secret_env: GITHUB_WEBHOOK_SECRET\n", "    webhook_secret_env: GITHUB_WEBHOOK_SECRET\n    secret: x\n", "secret"},
		{"non-numeric app_id", "app_id: 1001", "app_id: abc", "app_id"},
		{"unknown key in repository", "    project: acme/widgets\n    skills", "    project: acme/widgets\n    nope: 1\n    skills", "nope"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := strings.Replace(string(base), tt.from, tt.to, 1)
			if body == string(base) {
				t.Fatal("test replacement did not apply")
			}
			_, err := Load(writeConfig(t, body))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Load() = %v, want error containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestGitHubSecretsWithApproveApp(t *testing.T) {
	inst := GitHubInstance{
		Name:             "gh",
		ReviewApp:        App{AppID: 1, PrivateKeyEnv: "PERGENT_TEST_GH_REVIEW_KEY"},
		ApproveApp:       &App{AppID: 2, PrivateKeyEnv: "PERGENT_TEST_GH_APPROVE_KEY"},
		WebhookSecretEnv: "PERGENT_TEST_GH_WEBHOOK",
	}
	t.Setenv("PERGENT_TEST_GH_REVIEW_KEY", "review-pem")
	t.Setenv("PERGENT_TEST_GH_APPROVE_KEY", "approve-pem")
	t.Setenv("PERGENT_TEST_GH_WEBHOOK", "hook")
	review, approve, webhook, err := inst.Secrets()
	if err != nil || review != "review-pem" || approve != "approve-pem" || webhook != "hook" {
		t.Fatalf("Secrets() = %q %q %q %v", review, approve, webhook, err)
	}
}

// One App is enough: with approve_with_review_app the review App's key is
// also the approver's, and no second env var is read.
func TestGitHubSecretsWithReviewAppApprover(t *testing.T) {
	inst := GitHubInstance{
		Name:                 "gh",
		ReviewApp:            App{AppID: 1, PrivateKeyEnv: "PERGENT_TEST_GH_REVIEW_KEY"},
		ApproveWithReviewApp: true,
		WebhookSecretEnv:     "PERGENT_TEST_GH_WEBHOOK",
	}
	t.Setenv("PERGENT_TEST_GH_REVIEW_KEY", "review-pem")
	t.Setenv("PERGENT_TEST_GH_WEBHOOK", "hook")
	review, approve, webhook, err := inst.Secrets()
	if err != nil || review != "review-pem" || approve != "review-pem" || webhook != "hook" {
		t.Fatalf("Secrets() = %q %q %q %v", review, approve, webhook, err)
	}
	both := inst
	both.ApproveTokenEnv = "PERGENT_TEST_GH_APPROVE_TOKEN"
	if _, _, _, err := both.Secrets(); err == nil {
		t.Error("Secrets() with a token and the review App approving = nil error, want error")
	}
}

func TestGitHubApprover(t *testing.T) {
	tests := []struct {
		name string
		inst GitHubInstance
		want string
	}{
		{"approve App", GitHubInstance{ApproveApp: &App{AppID: 2}}, ApproverApp},
		{"review App", GitHubInstance{ApproveWithReviewApp: true}, ApproverReviewApp},
		{"token", GitHubInstance{ApproveTokenEnv: "T"}, ApproverToken},
		{"nothing set counts as a token", GitHubInstance{}, ApproverToken},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.inst.Approver(); got != tt.want {
				t.Errorf("Approver() = %q, want %q", got, tt.want)
			}
		})
	}
	if ApproverApp != "app" || ApproverReviewApp != "review_app" || ApproverToken != "token" {
		t.Errorf("approver constants changed: %q %q %q", ApproverApp, ApproverReviewApp, ApproverToken)
	}
}

// approve_with_review_app: true in the file is the review App approving.
func TestLoadGitHubApproveWithReviewApp(t *testing.T) {
	base, err := os.ReadFile("testdata/github.yaml")
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(string(base), "    approve_app:\n      app_id: 1002\n      private_key_env: GITHUB_APPROVE_APP_KEY\n", "    approve_with_review_app: true\n", 1)
	if body == string(base) {
		t.Fatal("test replacement did not apply")
	}
	cfg, err := Load(writeConfig(t, body))
	if err != nil {
		t.Fatalf("Load() = %v", err)
	}
	if got := cfg.GitHub[0]; !got.ApproveWithReviewApp || got.ApproveApp != nil || got.Approver() != ApproverReviewApp {
		t.Errorf("github[0] = %+v", got)
	}
}

func TestGitHubSecretsWithApproveToken(t *testing.T) {
	inst := GitHubInstance{
		Name:             "gh",
		ReviewApp:        App{AppID: 1, PrivateKeyEnv: "PERGENT_TEST_GH_REVIEW_KEY"},
		ApproveTokenEnv:  "PERGENT_TEST_GH_APPROVE_TOKEN",
		WebhookSecretEnv: "PERGENT_TEST_GH_WEBHOOK",
	}
	t.Setenv("PERGENT_TEST_GH_REVIEW_KEY", "review-pem")
	t.Setenv("PERGENT_TEST_GH_APPROVE_TOKEN", "tok")
	t.Setenv("PERGENT_TEST_GH_WEBHOOK", "hook")
	review, approve, webhook, err := inst.Secrets()
	if err != nil || review != "review-pem" || approve != "tok" || webhook != "hook" {
		t.Fatalf("Secrets() = %q %q %q %v", review, approve, webhook, err)
	}
}

func TestGitHubSecretsMissingEnv(t *testing.T) {
	const secretValue = "super-secret-value"
	full := func() GitHubInstance {
		return GitHubInstance{
			Name:             "gh",
			ReviewApp:        App{AppID: 1, PrivateKeyEnv: "PERGENT_TEST_GH_REVIEW_KEY"},
			ApproveApp:       &App{AppID: 2, PrivateKeyEnv: "PERGENT_TEST_GH_APPROVE_KEY"},
			WebhookSecretEnv: "PERGENT_TEST_GH_WEBHOOK",
		}
	}
	tests := []struct {
		name    string
		inst    func() GitHubInstance
		unset   string
		wantVar string
	}{
		{"review key", full, "PERGENT_TEST_GH_REVIEW_KEY", "PERGENT_TEST_GH_REVIEW_KEY"},
		{"approve key", full, "PERGENT_TEST_GH_APPROVE_KEY", "PERGENT_TEST_GH_APPROVE_KEY"},
		{"webhook", full, "PERGENT_TEST_GH_WEBHOOK", "PERGENT_TEST_GH_WEBHOOK"},
		{"approve token", func() GitHubInstance {
			i := full()
			i.ApproveApp = nil
			i.ApproveTokenEnv = "PERGENT_TEST_GH_APPROVE_TOKEN"
			return i
		}, "PERGENT_TEST_GH_APPROVE_TOKEN", "PERGENT_TEST_GH_APPROVE_TOKEN"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, v := range []string{
				"PERGENT_TEST_GH_REVIEW_KEY", "PERGENT_TEST_GH_APPROVE_KEY",
				"PERGENT_TEST_GH_WEBHOOK", "PERGENT_TEST_GH_APPROVE_TOKEN",
			} {
				t.Setenv(v, secretValue)
			}
			t.Setenv(tt.unset, "")
			_, _, _, err := tt.inst().Secrets()
			if err == nil {
				t.Fatal("Secrets() = nil error, want error")
			}
			if !strings.Contains(err.Error(), tt.wantVar) {
				t.Errorf("error %q does not name %s", err, tt.wantVar)
			}
			if strings.Contains(err.Error(), secretValue) {
				t.Errorf("error %q leaks a secret value", err)
			}
		})
	}

	t.Run("no approver configured", func(t *testing.T) {
		inst := full()
		inst.ApproveApp = nil
		t.Setenv("PERGENT_TEST_GH_REVIEW_KEY", "k")
		t.Setenv("PERGENT_TEST_GH_WEBHOOK", "w")
		if _, _, _, err := inst.Secrets(); err == nil {
			t.Fatal("Secrets() = nil error, want error")
		}
	})
}

// GitHubRepository finds a repository listed under a github instance, with
// GitHub's case-insensitive owner/name; never a GitLab one.
func TestGitHubRepository(t *testing.T) {
	cfg := loadGitHub(t)
	for _, p := range []string{"acme/widgets", "Acme/Widgets"} {
		if r, ok := cfg.GitHubRepository("gh", p); !ok || r.GitHub != "gh" || r.Project != "acme/widgets" {
			t.Errorf("GitHubRepository(gh, %s) = %+v, %v", p, r, ok)
		}
	}
	if r, ok := cfg.GitHubRepository("main", "acme/widgets"); ok {
		t.Errorf("GitHubRepository(main, ...) = %+v; main is a GitLab instance", r)
	}
	if _, ok := cfg.GitHubRepository("gh", "acme/other"); ok {
		t.Error("GitHubRepository(acme/other) found")
	}
	if got := cfg.Repositories[1].Instance(); got != "gh" {
		t.Errorf("Instance() of the github repository = %q", got)
	}
	if got := cfg.Repositories[0].Instance(); got != "main" {
		t.Errorf("Instance() of the gitlab repository = %q", got)
	}
}

func TestLoadRepositorySettings(t *testing.T) {
	base, err := os.ReadFile("testdata/valid.yaml")
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(string(base), "    project: acme/widgets\n", `    project: acme/widgets
    approve: false
    review_drafts: false
    inline_findings: false
    commands_author_and_maintainers_only: false
    incremental_reviews: false
    learn_from_dismissals: false
    job_timeout: 20m
    job_memory: 6Gi
    rerun_limit_per_mr: 20
    rerun_limit_per_repo: 100
`, 1)
	cfg, err := Load(writeConfig(t, body))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	repo := cfg.Repositories[0]
	if repo.Approve == nil || *repo.Approve {
		t.Errorf("Approve = %v, want false", repo.Approve)
	}
	if repo.ReviewDrafts == nil || *repo.ReviewDrafts {
		t.Errorf("ReviewDrafts = %v, want false", repo.ReviewDrafts)
	}
	if repo.InlineFindings == nil || *repo.InlineFindings {
		t.Errorf("InlineFindings = %v, want false", repo.InlineFindings)
	}
	if repo.CommandsAuthorAndMaintainersOnly == nil || *repo.CommandsAuthorAndMaintainersOnly {
		t.Errorf("CommandsAuthorAndMaintainersOnly = %v, want false", repo.CommandsAuthorAndMaintainersOnly)
	}
	if repo.IncrementalReviews == nil || *repo.IncrementalReviews {
		t.Errorf("IncrementalReviews = %v, want false", repo.IncrementalReviews)
	}
	if repo.LearnFromDismissals == nil || *repo.LearnFromDismissals {
		t.Errorf("LearnFromDismissals = %v, want false", repo.LearnFromDismissals)
	}
	if repo.JobTimeout == nil || *repo.JobTimeout != 20*time.Minute {
		t.Errorf("JobTimeout = %v, want 20m", repo.JobTimeout)
	}
	if repo.JobMemory == nil || repo.JobMemory.Cmp(resource.MustParse("6Gi")) != 0 {
		t.Errorf("JobMemory = %v, want 6Gi", repo.JobMemory)
	}
	if repo.RerunLimitPerMR == nil || *repo.RerunLimitPerMR != 20 {
		t.Errorf("RerunLimitPerMR = %v, want 20", repo.RerunLimitPerMR)
	}
	if repo.RerunLimitPerRepo == nil || *repo.RerunLimitPerRepo != 100 {
		t.Errorf("RerunLimitPerRepo = %v, want 100", repo.RerunLimitPerRepo)
	}

	// Omitted, they stay unset: the resolver applies the defaults.
	plain := loadValid(t).Repositories[0]
	if plain.Approve != nil || plain.ReviewDrafts != nil || plain.InlineFindings != nil || plain.CommandsAuthorAndMaintainersOnly != nil || plain.IncrementalReviews != nil || plain.LearnFromDismissals != nil || plain.JobTimeout != nil || plain.JobMemory != nil ||
		plain.RerunLimitPerMR != nil || plain.RerunLimitPerRepo != nil {
		t.Errorf("omitted repository settings are set: %+v", plain)
	}
}

func TestQuietReviewsConfigKey(t *testing.T) {
	base, err := os.ReadFile("testdata/valid.yaml")
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(string(base), "    project: acme/widgets\n", "    project: acme/widgets\n    quiet_reviews: true\n", 1)
	cfg, err := Load(writeConfig(t, body))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.Repositories[0].QuietReviews; got == nil || !*got {
		t.Errorf("QuietReviews = %v, want true", got)
	}
	if got := loadValid(t).Repositories[0].QuietReviews; got != nil {
		t.Errorf("QuietReviews unset = %v, want nil", *got)
	}
}

func TestCheckDeletedConfigKey(t *testing.T) {
	base, err := os.ReadFile("testdata/valid.yaml")
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(string(base), "    project: acme/widgets\n", "    project: acme/widgets\n    check_deleted: true\n", 1)
	cfg, err := Load(writeConfig(t, body))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.Repositories[0].CheckDeleted; got == nil || !*got {
		t.Errorf("CheckDeleted = %v, want true", got)
	}
	if got := loadValid(t).Repositories[0].CheckDeleted; got != nil {
		t.Errorf("CheckDeleted unset = %v, want nil", *got)
	}
}

// withRepoKey loads valid.yaml with extra put under its repository.
func withRepoKey(t *testing.T, extra string) (*Config, error) {
	t.Helper()
	base, err := os.ReadFile("testdata/valid.yaml")
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(string(base), "    project: acme/widgets\n", "    project: acme/widgets\n"+extra, 1)
	return Load(writeConfig(t, body))
}

func TestCommentLayoutYAML(t *testing.T) {
	cfg, err := withRepoKey(t, "    comment_layout:\n      - summary: open\n      - findings: collapsed\n")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got, want := cfg.Repositories[0].CommentLayout, []string{"summary:open", "findings:collapsed"}; !slices.Equal(got, want) {
		t.Errorf("CommentLayout = %q, want %q", got, want)
	}
	if got := loadValid(t).Repositories[0].CommentLayout; got != nil {
		t.Errorf("CommentLayout unset = %q, want nil", got)
	}
	// A null value is the same as leaving the key out.
	cfg, err = withRepoKey(t, "    comment_layout:\n")
	if err != nil {
		t.Fatalf("Load with a null comment_layout: %v", err)
	}
	if got := cfg.Repositories[0].CommentLayout; got != nil {
		t.Errorf("null CommentLayout = %q, want nil", got)
	}

	for name, extra := range map[string]string{
		"two keys in one entry": "    comment_layout:\n      - summary: open\n        findings: open\n",
		"an entry that is text": "    comment_layout:\n      - summary:open\n",
		"an empty entry":        "    comment_layout:\n      - {}\n",
		"a state that is a map": "    comment_layout:\n      - findings: {a: b}\n",
		"a list that is a map":  "    comment_layout:\n      findings: open\n",
	} {
		if _, err := withRepoKey(t, extra); err == nil || !strings.Contains(err.Error(), "comment_layout") {
			t.Errorf("%s: Load() = %v, want an error naming comment_layout", name, err)
		}
	}
}

// Each of the five refusals fails the load and names the entry.
func TestCommentLayoutRefused(t *testing.T) {
	tests := []struct {
		name, extra, wantErr string
	}{
		{"unknown block", "    comment_layout:\n      - findings: open\n      - banner: open\n", `"banner"`},
		{"unknown state", "    comment_layout:\n      - findings: shut\n", `"shut"`},
		{"duplicate block", "    comment_layout:\n      - findings: open\n      - summary: open\n      - findings: collapsed\n", `listed twice`},
		{"empty list", "    comment_layout: []\n", "layout is empty"},
		{"no findings", "    comment_layout:\n      - summary: open\n", `"findings"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := withRepoKey(t, tt.extra)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Load() = %v, want error containing %q", err, tt.wantErr)
			}
			if !strings.Contains(err.Error(), "comment_layout") || !strings.Contains(err.Error(), "acme/widgets") {
				t.Errorf("Load() = %v, want the key and the repository named", err)
			}
		})
	}
}

func TestLoadRejectsBadRepositorySettings(t *testing.T) {
	base, err := os.ReadFile("testdata/valid.yaml")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, extra, wantErr string
	}{
		{"bad job_timeout", "    job_timeout: soon\n", "soon"},
		{"zero job_timeout", "    job_timeout: 0s\n", "job_timeout"},
		{"negative job_timeout", "    job_timeout: -1m\n", "job_timeout"},
		{"bad job_memory", "    job_memory: lots\n", "lots"},
		{"zero job_memory", "    job_memory: \"0\"\n", "job_memory"},
		// The default request is 1Gi: a lower limit makes an invalid Job.
		{"job_memory below the request", "    job_memory: 512Mi\n", "job_memory"},
		{"zero rerun_limit_per_mr", "    rerun_limit_per_mr: 0\n", "rerun_limit_per_mr must be from 1 to 1000, got 0"},
		{"negative rerun_limit_per_mr", "    rerun_limit_per_mr: -3\n", "rerun_limit_per_mr must be from 1 to 1000, got -3"},
		{"huge rerun_limit_per_mr", "    rerun_limit_per_mr: 1001\n", "rerun_limit_per_mr must be from 1 to 1000, got 1001"},
		{"zero rerun_limit_per_repo", "    rerun_limit_per_repo: 0\n", "rerun_limit_per_repo must be from 1 to 1000, got 0"},
		{"huge rerun_limit_per_repo", "    rerun_limit_per_repo: 5000\n", "rerun_limit_per_repo must be from 1 to 1000, got 5000"},
		{"rerun_limit_per_mr not a number", "    rerun_limit_per_mr: many\n", "rerun_limit_per_mr"},
		{"approve not a bool", "    approve: sometimes\n", "approve"},
		{"unknown repository key", "    aprove: false\n", "aprove"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := strings.Replace(string(base), "    project: acme/widgets\n", "    project: acme/widgets\n"+tt.extra, 1)
			_, err := Load(writeConfig(t, body))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Load() = %v, want error containing %q", err, tt.wantErr)
			}
		})
	}
}

// maxTurnsYAML sets jobs.max_turns and the first repository's max_turns in
// valid.yaml; an empty value leaves the key out.
func maxTurnsYAML(t *testing.T, jobs, repo string) string {
	t.Helper()
	base, err := os.ReadFile("testdata/valid.yaml")
	if err != nil {
		t.Fatal(err)
	}
	body := string(base)
	if jobs != "" {
		body = strings.Replace(body, "  namespace: pergent\n", "  namespace: pergent\n  max_turns: "+jobs+"\n", 1)
	}
	if repo != "" {
		body = strings.Replace(body, "    project: acme/widgets\n", "    project: acme/widgets\n    max_turns: "+repo+"\n", 1)
	}
	return body
}

func TestMaxTurnsDefault(t *testing.T) {
	cfg := loadValid(t)
	if cfg.Jobs.MaxTurns != 40 || DefaultMaxTurns != 40 {
		t.Errorf("Jobs.MaxTurns = %d, DefaultMaxTurns = %d, want 40", cfg.Jobs.MaxTurns, DefaultMaxTurns)
	}
	for _, repo := range cfg.Repositories {
		if repo.MaxTurns != nil {
			t.Errorf("repository %s: MaxTurns = %d, want unset", repo.Project, *repo.MaxTurns)
		}
	}
}

func TestMaxTurnsSet(t *testing.T) {
	cfg, err := Load(writeConfig(t, maxTurnsYAML(t, "60", "120")))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Jobs.MaxTurns != 60 {
		t.Errorf("Jobs.MaxTurns = %d, want 60", cfg.Jobs.MaxTurns)
	}
	if got := cfg.Repositories[0].MaxTurns; got == nil || *got != 120 {
		t.Errorf("Repositories[0].MaxTurns = %v, want 120", got)
	}
}

func TestMaxTurnsOutOfRange(t *testing.T) {
	tests := []struct {
		name, jobs, repo, wantErr string
	}{
		{"jobs below", "4", "", "jobs.max_turns must be from 5 to 200, got 4"},
		{"jobs above", "201", "", "jobs.max_turns must be from 5 to 200, got 201"},
		{"jobs zero", "0", "", "jobs.max_turns must be from 5 to 200, got 0"},
		{"repository below", "", "4", "repositories[0] (acme/widgets): max_turns must be from 5 to 200, got 4"},
		{"repository zero", "", "0", "repositories[0] (acme/widgets): max_turns must be from 5 to 200, got 0"},
		{"repository above", "", "201", "repositories[0] (acme/widgets): max_turns must be from 5 to 200, got 201"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(writeConfig(t, maxTurnsYAML(t, tt.jobs, tt.repo)))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Load() = %v, want error containing %q", err, tt.wantErr)
			}
		})
	}

	for _, n := range []int{MinMaxTurns, MaxMaxTurns} {
		cfg, err := Load(writeConfig(t, maxTurnsYAML(t, strconv.Itoa(n), strconv.Itoa(n))))
		if err != nil {
			t.Errorf("max_turns %d: %v", n, err)
			continue
		}
		if cfg.Jobs.MaxTurns != n || cfg.Repositories[0].MaxTurns == nil || *cfg.Repositories[0].MaxTurns != n {
			t.Errorf("max_turns %d: Jobs.MaxTurns = %d, repository = %v", n, cfg.Jobs.MaxTurns, cfg.Repositories[0].MaxTurns)
		}
	}
}

// dashboardYAML adds a dashboard to github.yaml, and OAuth env names to
// main and gh.
func dashboardYAML(t *testing.T) string {
	t.Helper()
	base, err := os.ReadFile("testdata/github.yaml")
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(string(base), "    webhook_secret_env: GITLAB_WEBHOOK_SECRET\n",
		"    webhook_secret_env: GITLAB_WEBHOOK_SECRET\n    oauth_client_id_env: GITLAB_OAUTH_ID\n    oauth_client_secret_env: GITLAB_OAUTH_SECRET\n", 1)
	body = strings.Replace(body, "    webhook_secret_env: GITHUB_WEBHOOK_SECRET\n",
		"    webhook_secret_env: GITHUB_WEBHOOK_SECRET\n    oauth_client_id_env: GITHUB_OAUTH_ID\n    oauth_client_secret_env: GITHUB_OAUTH_SECRET\n", 1)
	body += `
dashboard:
  url: https://pergent.example.com
`
	return body
}

func TestLoadDashboard(t *testing.T) {
	cfg, err := Load(writeConfig(t, dashboardYAML(t)))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.DashboardEnabled() || cfg.Dashboard.URL != "https://pergent.example.com" {
		t.Errorf("Dashboard = %+v", cfg.Dashboard)
	}
	if inst, _ := cfg.Instance("main"); inst.OAuthClientIDEnv != "GITLAB_OAUTH_ID" || inst.OAuthClientSecretEnv != "GITLAB_OAUTH_SECRET" {
		t.Errorf("gitlab OAuth envs = %+v", inst)
	}
	if gh, _ := cfg.GitHubInstance("gh"); gh.OAuthClientIDEnv != "GITHUB_OAUTH_ID" || gh.OAuthClientSecretEnv != "GITHUB_OAUTH_SECRET" {
		t.Errorf("github OAuth envs = %+v", gh)
	}

	// A bare host is the only form: the dashboard, its API and the OAuth
	// callbacks are served from / of that host.
	for _, ok := range []string{"https://pergent.example.com"} {
		cfg.Dashboard.URL = ok
		if err := cfg.Validate(); err != nil {
			t.Errorf("dashboard.url %s: %v", ok, err)
		}
	}

	// Without a dashboard section the dashboard is off.
	if loadGitHub(t).DashboardEnabled() {
		t.Error("DashboardEnabled() without dashboard.url")
	}
}

func TestValidateRejectsDashboard(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(c *Config)
		wantErr string
	}{
		{"http url", func(c *Config) { c.Dashboard.URL = "http://pergent.example.com" }, "dashboard.url"},
		{"url with trailing slash", func(c *Config) { c.Dashboard.URL = "https://pergent.example.com/" }, "trailing slash"},
		{"url not a url", func(c *Config) { c.Dashboard.URL = "pergent.example.com" }, "dashboard.url"},
		{"url with a path", func(c *Config) { c.Dashboard.URL = "https://pergent.example.com/dashboard" }, "dashboard.url"},
		{"url with a deeper path", func(c *Config) { c.Dashboard.URL = "https://pergent.example.com/a/b" }, "must have no path"},
		{"url with a query", func(c *Config) { c.Dashboard.URL = "https://pergent.example.com?x=1" }, "must have no path"},
		{"url with a fragment", func(c *Config) { c.Dashboard.URL = "https://pergent.example.com#x" }, "must have no path"},
		{"url with a port", func(c *Config) { c.Dashboard.URL = "https://pergent.example.com:8443" }, "must have no port"},
		{"url with the https port", func(c *Config) { c.Dashboard.URL = "https://pergent.example.com:443" }, "must have no port"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := Load(writeConfig(t, dashboardYAML(t)))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			tt.mutate(cfg)
			err = cfg.Validate()
			if err == nil {
				t.Fatalf("Validate() = nil, want error containing %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate() = %q, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

// dashboard.admins is gone: admins are teams in the dashboard. A config that
// still has it is refused, whatever it holds and with the dashboard on or
// off, pointing at teams.
func TestDashboardAdminsRefused(t *testing.T) {
	const want = `dashboard.admins was removed: admins are now teams in the dashboard (see the README, "Teams")`
	for name, body := range map[string]string{
		"a group":       dashboardYAML(t) + "  admins:\n    - instance: main\n      group: acme/platform\n",
		"an empty list": dashboardYAML(t) + "  admins: []\n",
		"no value":      dashboardYAML(t) + "  admins:\n",
		"dashboard off": minimalYAML + "dashboard:\n  admins:\n    - instance: main\n      group: acme/platform\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(writeConfig(t, body))
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("Load() = %v, want an error containing %q", err, want)
			}
		})
	}
	if _, err := Load(writeConfig(t, dashboardYAML(t))); err != nil {
		t.Fatalf("Load without admins: %v", err)
	}
}

func TestLoadRejectsUnknownDashboardKey(t *testing.T) {
	body := dashboardYAML(t) + "  next: /admin\n"
	if _, err := Load(writeConfig(t, body)); err == nil || !strings.Contains(err.Error(), "next") {
		t.Fatalf("Load() = %v, want an unknown key error", err)
	}
}

func TestOAuthClient(t *testing.T) {
	const secretValue = "oauth-secret-value"
	gl := Instance{Name: "main", OAuthClientIDEnv: "PERGENT_TEST_OAUTH_ID", OAuthClientSecretEnv: "PERGENT_TEST_OAUTH_SECRET"}
	gh := GitHubInstance{Name: "gh", OAuthClientIDEnv: "PERGENT_TEST_OAUTH_ID", OAuthClientSecretEnv: "PERGENT_TEST_OAUTH_SECRET"}
	t.Setenv("PERGENT_TEST_OAUTH_ID", "client-id")
	t.Setenv("PERGENT_TEST_OAUTH_SECRET", secretValue)
	for name, read := range map[string]func() (string, string, error){"gitlab": gl.OAuthClient, "github": gh.OAuthClient} {
		id, secret, err := read()
		if err != nil || id != "client-id" || secret != secretValue {
			t.Errorf("%s OAuthClient() = %q %q %v", name, id, secret, err)
		}
	}

	t.Setenv("PERGENT_TEST_OAUTH_ID", "")
	for name, read := range map[string]func() (string, string, error){"gitlab": gl.OAuthClient, "github": gh.OAuthClient} {
		_, _, err := read()
		if err == nil || !strings.Contains(err.Error(), "PERGENT_TEST_OAUTH_ID") || strings.Contains(err.Error(), secretValue) {
			t.Errorf("%s OAuthClient() with the id unset = %v", name, err)
		}
	}
	if (Instance{Name: "main"}).HasOAuth() || !gl.HasOAuth() || (GitHubInstance{}).HasOAuth() || !gh.HasOAuth() {
		t.Error("HasOAuth is wrong")
	}
}

// minimalYAML is a config with no instances, repositories or llm block.
const minimalYAML = `public_url: https://pergent.example.com
jobs:
  namespace: pergent
`

func TestDashboardNeedsNoOAuthInstance(t *testing.T) {
	// Password admins can sign in, so no instance has to carry OAuth.
	body := minimalYAML + "dashboard:\n  url: https://pergent.example.com\n"
	cfg, err := Load(writeConfig(t, body))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.DashboardEnabled() {
		t.Error("DashboardEnabled() = false")
	}

	// Instances without OAuth are fine too.
	base, err := os.ReadFile("testdata/valid.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Load(writeConfig(t, string(base)+"\ndashboard:\n  url: https://pergent.example.com\n")); err != nil {
		t.Fatalf("Load with an instance without OAuth: %v", err)
	}
}

func TestLLMOptionalWithDashboard(t *testing.T) {
	body := minimalYAML + "dashboard:\n  url: https://pergent.example.com\n"
	cfg, err := Load(writeConfig(t, body))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.HasLLM() {
		t.Error("HasLLM() = true without an llm block")
	}
	if cfg.LLM.APIKeyEnv != "" {
		t.Errorf("LLM.APIKeyEnv = %q, want no default without a provider", cfg.LLM.APIKeyEnv)
	}

	if !loadValid(t).HasLLM() {
		t.Error("HasLLM() = false with an llm block")
	}

	// A half-written llm block is still checked with the dashboard on.
	half := body + "llm:\n  provider: anthropic\n"
	if _, err := Load(writeConfig(t, half)); err == nil || !strings.Contains(err.Error(), "llm.model is required") {
		t.Fatalf("Load() = %v, want llm.model is required", err)
	}
}

// Any llm field counts as an llm block: with the dashboard on, a block
// without its provider is refused rather than ignored (the dashboard's LLM
// would otherwise replace what the file says without a word).
func TestLLMAnyFieldIsABlock(t *testing.T) {
	body := minimalYAML + "dashboard:\n  url: https://pergent.example.com\n"
	for _, tc := range []struct{ llm, want string }{
		{"llm:\n  model: claude-sonnet-4\n", "llm.provider is required"},
		{"llm:\n  base_url: https://llm.example.com/v1\n", "llm.provider is required"},
		{"llm:\n  api_key_env: MY_KEY\n", "llm.provider is required"},
		{"llm:\n  provider: anthropic\n  base_url: https://llm.example.com/v1\n", "llm.model is required"},
	} {
		if _, err := Load(writeConfig(t, body+tc.llm)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Load(%q) = %v; want %s", tc.llm, err, tc.want)
		}
	}
	// A complete block, with the key variable left to its default, is one.
	cfg, err := Load(writeConfig(t, body+"llm:\n  provider: anthropic\n  model: claude-sonnet-4\n"))
	if err != nil || !cfg.HasLLM() || cfg.LLM.APIKeyEnv == "" {
		t.Errorf("Load of a complete block = %+v, %v", cfg, err)
	}
	// An empty one (llm: {}) is none.
	cfg, err = Load(writeConfig(t, body+"llm: {}\n"))
	if err != nil || cfg.HasLLM() {
		t.Errorf("Load with llm: {} = %v, HasLLM %v; want no block", err, cfg != nil && cfg.HasLLM())
	}
}

func TestLLMRequiredWithoutDashboard(t *testing.T) {
	base, err := os.ReadFile("testdata/valid.yaml")
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(string(base), "llm:\n  provider: anthropic\n  model: claude-sonnet-4\n", "", 1)
	if body == string(base) {
		t.Fatal("llm block not found in valid.yaml")
	}
	if _, err := Load(writeConfig(t, body)); err == nil || !strings.Contains(err.Error(), "llm.provider is required") {
		t.Fatalf("Load() = %v, want llm.provider is required", err)
	}
}

func TestInstanceRequiredWithoutDashboard(t *testing.T) {
	body := minimalYAML + "llm:\n  provider: anthropic\n  model: claude-sonnet-4\n"
	_, err := Load(writeConfig(t, body))
	want := "at least one gitlab or github instance is required (or turn on the dashboard to add them there)"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Load() = %v, want %q", err, want)
	}
}

func TestAdminPasswordEnv(t *testing.T) {
	body := minimalYAML + "dashboard:\n  url: https://pergent.example.com\n  admin_password_env: PERGENT_ADMIN_PASSWORD\n"
	cfg, err := Load(writeConfig(t, body))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Dashboard.AdminPasswordEnv != "PERGENT_ADMIN_PASSWORD" {
		t.Errorf("AdminPasswordEnv = %q", cfg.Dashboard.AdminPasswordEnv)
	}

	for _, bad := range []string{"pergent-admin", "lower_case", "1ST", "HAS SPACE", "A.B"} {
		body := minimalYAML + "dashboard:\n  url: https://pergent.example.com\n  admin_password_env: " + strconv.Quote(bad) + "\n"
		if _, err := Load(writeConfig(t, body)); err == nil || !strings.Contains(err.Error(), "dashboard.admin_password_env") {
			t.Errorf("admin_password_env %q: Load() = %v, want an error naming dashboard.admin_password_env", bad, err)
		}
	}
}

// repo_skills names the detected repository skills to turn on; each must be a
// valid skill name.
func TestRepoSkillsConfig(t *testing.T) {
	base, err := os.ReadFile("testdata/valid.yaml")
	if err != nil {
		t.Fatal(err)
	}
	with := func(list string) string {
		body := strings.Replace(string(base), "    project: acme/widgets\n", "    project: acme/widgets\n    repo_skills: "+list+"\n", 1)
		if body == string(base) {
			t.Fatal("test replacement did not apply")
		}
		return body
	}

	cfg, err := Load(writeConfig(t, with("[a, team-rules]")))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.Repositories[0].RepoSkills; len(got) != 2 || got[0] != "a" || got[1] != "team-rules" {
		t.Errorf("RepoSkills = %v, want [a team-rules]", got)
	}
	if got := loadValid(t).Repositories[0].RepoSkills; got != nil {
		t.Errorf("RepoSkills = %v, want nil when not set", got)
	}

	for _, bad := range []string{"[../x]", `["a b"]`, `[""]`, "[.hidden]"} {
		_, err := Load(writeConfig(t, with(bad)))
		if err == nil || !strings.Contains(err.Error(), "repo_skills") {
			t.Errorf("Load with repo_skills %s = %v, want an error naming repo_skills", bad, err)
		}
	}
}

// skills_dir is gone: the library lives in the dashboard. A config that still
// has it is refused, whatever it holds, pointing at the README.
func TestSkillsDirRefused(t *testing.T) {
	const want = `skills_dir was removed: skills live in the dashboard (see the README, "Skills and instructions")`
	base, err := os.ReadFile("testdata/valid.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"a path": "/skills", "no value": "", "an empty string": `""`} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(writeConfig(t, string(base)+"skills_dir: "+value+"\n"))
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("Load() = %v, want an error containing %q", err, want)
			}
		})
	}
	// Without it, and with no dashboard, a config loads: nothing reads a directory.
	cfg, err := Load(writeConfig(t, string(base)))
	if err != nil {
		t.Fatalf("Load without skills_dir: %v", err)
	}
	if cfg.DashboardEnabled() {
		t.Error("the dashboard is on in a config that does not set dashboard.url")
	}
}

// A repository's skills is absent (the default list) or a non-empty list: an
// empty list is refused, as it would silently mean the default list.
func TestRepositorySkillsMustNotBeEmpty(t *testing.T) {
	base, err := os.ReadFile("testdata/valid.yaml")
	if err != nil {
		t.Fatal(err)
	}
	with := func(skills string) string {
		body := strings.Replace(string(base), "    project: acme/widgets\n", "    project: acme/widgets\n    skills:"+skills+"\n", 1)
		if body == string(base) {
			t.Fatal("test replacement did not apply")
		}
		return body
	}
	for _, empty := range []string{" []", " [ ]"} {
		_, err := Load(writeConfig(t, with(empty)))
		if err == nil || !strings.Contains(err.Error(), "skills") || !strings.Contains(err.Error(), "acme/widgets") {
			t.Errorf("Load with skills:%s = %v, want an error naming skills and the repository", empty, err)
		}
	}
	// Null and absent both mean the default list.
	for name, body := range map[string]string{"null": with(""), "absent": string(base)} {
		cfg, err := Load(writeConfig(t, body))
		if err != nil {
			t.Fatalf("Load with skills %s: %v", name, err)
		}
		if cfg.Repositories[0].Skills != nil {
			t.Errorf("skills %s = %v, want nil", name, cfg.Repositories[0].Skills)
		}
	}
	cfg, err := Load(writeConfig(t, with(" [security]")))
	if err != nil || len(cfg.Repositories[0].Skills) != 1 {
		t.Errorf("Load with one skill = %v, %v", cfg, err)
	}
}

func TestDefaultTimeoutIs30Minutes(t *testing.T) {
	cfg := loadValid(t)
	if cfg.Jobs.Timeout != 30*time.Minute {
		t.Errorf("Jobs.Timeout = %v, want 30m", cfg.Jobs.Timeout)
	}
}

func TestTimeoutWarnings(t *testing.T) {
	dur := func(d time.Duration) *time.Duration { return &d }
	num := func(n int) *int { return &n }
	tests := []struct {
		name string
		edit func(c *Config)
		want []string
	}{
		{"defaults", func(c *Config) {}, nil},
		{
			"short jobs timeout",
			func(c *Config) { c.Jobs.Timeout = 10 * time.Minute },
			[]string{"jobs.timeout 10m0s is short for jobs.max_turns 40: allow about 20m0s (30s a step)"},
		},
		{
			"repository timeout and steps",
			func(c *Config) {
				c.Repositories[0].JobTimeout = dur(5 * time.Minute)
				c.Repositories[0].MaxTurns = num(20)
			},
			[]string{"repositories[0] (acme/widgets): job_timeout 5m0s is short for max_turns 20: allow about 10m0s (30s a step)"},
		},
		{
			"repository steps only",
			func(c *Config) { c.Repositories[0].MaxTurns = num(100) },
			[]string{"repositories[0] (acme/widgets): job_timeout 30m0s is short for max_turns 100: allow about 50m0s (30s a step)"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := loadValid(t)
			tt.edit(cfg)
			got := TimeoutWarnings(cfg)
			if strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
				t.Errorf("TimeoutWarnings = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestWebhookURL(t *testing.T) {
	tests := []struct{ publicURL, platform, instance, want string }{
		{"https://pergent.example.com", PlatformGitLab, "main", "https://pergent.example.com/webhooks/gitlab/main"},
		{"https://pergent.example.com/", PlatformGitHub, "hub", "https://pergent.example.com/webhooks/github/hub"},
	}
	for _, tt := range tests {
		if got := WebhookURL(tt.publicURL, tt.platform, tt.instance); got != tt.want {
			t.Errorf("WebhookURL(%q, %q, %q) = %q, want %q", tt.publicURL, tt.platform, tt.instance, got, tt.want)
		}
	}
}

// The OAuth keys of an instance are read by nothing now: a config naming
// them loads, even half of a pair (it once was an error), and each instance
// that names one gets a warning.
func TestOldOAuthKeysWarn(t *testing.T) {
	cfg, err := Load(writeConfig(t, dashboardYAML(t)))
	if err != nil {
		t.Fatalf("Load with the old OAuth keys: %v", err)
	}
	warnings := DeprecatedWarnings(cfg)
	if len(warnings) != 2 {
		t.Fatalf("DeprecatedWarnings = %q, want one for gitlab and one for github", warnings)
	}
	for i, want := range []string{"gitlab[0] (main)", "github[0] (gh)"} {
		if !strings.Contains(warnings[i], want) || !strings.Contains(warnings[i], "oauth_client_id_env") {
			t.Errorf("warning %d = %q, want it to name %s and the key", i, warnings[i], want)
		}
	}
	// Half of a pair is not an error any more.
	cfg.GitLab[0].OAuthClientSecretEnv = ""
	cfg.GitHub[0].OAuthClientIDEnv = ""
	if err := cfg.Validate(); err != nil {
		t.Errorf("Validate with half a pair: %v", err)
	}
	if len(DeprecatedWarnings(cfg)) != 2 {
		t.Errorf("DeprecatedWarnings with half a pair = %q, want two", DeprecatedWarnings(cfg))
	}
	cfg.GitLab[0].OAuthClientIDEnv, cfg.GitHub[0].OAuthClientSecretEnv = "", ""
	if w := DeprecatedWarnings(cfg); len(w) != 0 {
		t.Errorf("DeprecatedWarnings with none = %q, want none", w)
	}
}

const signInYAML = `
  sign_in:
    mode: oidc
    label: Google
    issuer: https://accounts.google.com
    client_id: abc.apps.googleusercontent.com
    client_secret_env: GOOGLE_CLIENT_SECRET
    allowed_domains: [example.com]
    allowed_emails: [boss@example.org]
`

func TestLoadSignIn(t *testing.T) {
	cfg, err := Load(writeConfig(t, dashboardYAML(t)+signInYAML))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	s := cfg.Dashboard.SignIn
	if !s.Set() || s.Mode != SignInOIDC || s.Label != "Google" || s.Issuer != "https://accounts.google.com" ||
		s.ClientID != "abc.apps.googleusercontent.com" || s.ClientSecretEnv != "GOOGLE_CLIENT_SECRET" ||
		len(s.AllowedDomains) != 1 || s.AllowedDomains[0] != "example.com" || len(s.AllowedEmails) != 1 {
		t.Errorf("SignIn = %+v", s)
	}
	jwt := dashboardYAML(t) + `
  sign_in:
    mode: jwt
    header: X-Auth-Token
    issuer: https://proxy.example.com
    audience: pergent
    jwks_url: https://proxy.example.com/keys
    email_claim: email
`
	if _, err := Load(writeConfig(t, jwt)); err != nil {
		t.Errorf("Load of a jwt sign-in: %v", err)
	}
	// Teleport names its cluster as the issuer.
	teleport := strings.Replace(jwt, "issuer: https://proxy.example.com", "issuer: main", 1)
	if cfg, err := Load(writeConfig(t, teleport)); err != nil || cfg.Dashboard.SignIn.Issuer != "main" {
		t.Errorf("Load of a jwt sign-in with a plain issuer: %v", err)
	}
	if loadGitHub(t).Dashboard.SignIn.Set() {
		t.Error("SignIn.Set() without a sign_in block")
	}
}

func TestValidateRejectsSignIn(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(s *SignIn)
		wantErr string
	}{
		{"unknown mode", func(s *SignIn) { s.Mode = "saml" }, `mode must be "oidc"`},
		{"http issuer", func(s *SignIn) { s.Issuer = "http://accounts.google.com" }, "issuer must be an https URL"},
		{"issuer with credentials", func(s *SignIn) { s.Issuer = "https://u:p@accounts.google.com" }, "issuer must be an https URL"},
		{"issuer with a query", func(s *SignIn) { s.Issuer = "https://accounts.google.com?x=1" }, "or a query"},
		{"no issuer", func(s *SignIn) { s.Issuer = "" }, "issuer is required"},
		{"no client id", func(s *SignIn) { s.ClientID = "" }, "client_id is required"},
		{"no secret env", func(s *SignIn) { s.ClientSecretEnv = "" }, "client_secret_env is required"},
		{"secret env is not a name", func(s *SignIn) { s.ClientSecretEnv = "not a name" }, "must be an environment variable name"},
		{"http jwks", func(s *SignIn) { s.JWKSURL = "http://keys.example.com" }, "jwks_url must be an https URL"},
		{"bad domain", func(s *SignIn) { s.AllowedDomains = []string{"example.com/x"} }, "not a domain"},
		{"a domain with an at sign", func(s *SignIn) { s.AllowedDomains = []string{"@example.com"} }, "not a domain"},
		{"bad email", func(s *SignIn) { s.AllowedEmails = []string{"a@b@c.com"} }, "not an email"},
		{"label too long", func(s *SignIn) { s.Label = strings.Repeat("x", 65) }, "label"},
		{"bad header", func(s *SignIn) { s.Header = "X Auth" }, "header must be a header name"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := Load(writeConfig(t, dashboardYAML(t)+signInYAML))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			tt.mutate(&cfg.Dashboard.SignIn)
			err = cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate() = %v, want an error containing %q", err, tt.wantErr)
			}
		})
	}
	// A jwt sign-in must name its issuer, audience, keys and header.
	for _, missing := range []string{"issuer", "audience", "jwks_url", "header"} {
		body := dashboardYAML(t) + "\n  sign_in:\n    mode: jwt\n"
		for k, v := range map[string]string{"header": "X-Auth", "issuer": "https://p.example.com", "audience": "pergent", "jwks_url": "https://p.example.com/k"} {
			if k != missing {
				body += "    " + k + ": " + v + "\n"
			}
		}
		if _, err := Load(writeConfig(t, body)); err == nil || !strings.Contains(err.Error(), missing+" is required") {
			t.Errorf("jwt without %s: Load() = %v", missing, err)
		}
	}
	// Other settings without a mode are a mistake, not a silent off.
	body := dashboardYAML(t) + "\n  sign_in:\n    issuer: https://accounts.google.com\n"
	if _, err := Load(writeConfig(t, body)); err == nil || !strings.Contains(err.Error(), "mode is required") {
		t.Errorf("sign_in without a mode: Load() = %v", err)
	}
	// Without the dashboard there is nothing to sign in to.
	off := minimalYAML + "dashboard:\n  sign_in:\n    mode: oidc\n    issuer: https://accounts.google.com\n    client_id: x\n    client_secret_env: S\n"
	if _, err := Load(writeConfig(t, off)); err == nil || !strings.Contains(err.Error(), "needs dashboard.url") {
		t.Errorf("sign_in with the dashboard off: Load() = %v", err)
	}
}

// The same rules check what an admin saves in the dashboard, where the
// secret is stored, not named.
func TestSignInProblemsForTheDashboard(t *testing.T) {
	ok := SignIn{Mode: SignInOIDC, Issuer: "https://accounts.google.com", ClientID: "x"}
	if p := ok.Problems(false); len(p) != 0 {
		t.Errorf("Problems = %q, want none", p)
	}
	if p := (SignIn{}).Problems(false); len(p) != 0 {
		t.Errorf("Problems of nothing = %q, want none", p)
	}
	bad := SignIn{Mode: SignInOIDC, Issuer: "http://x.example.com", ClientID: "has space"}
	if p := bad.Problems(false); len(p) != 2 {
		t.Errorf("Problems = %q, want two", p)
	}
}

// In jwt mode the issuer is only compared with the token's iss, so it may be
// any plain string, such as a Teleport cluster name; OIDC needs discovery, so
// its issuer stays an https URL.
func TestSignInIssuerByMode(t *testing.T) {
	jwt := func(issuer string) SignIn {
		return SignIn{Mode: SignInJWT, Issuer: issuer, Audience: "https://pergent.example.com", JWKSURL: "https://proxy.example.com/.well-known/jwks.json",
			Header: "Teleport-Jwt-Assertion", EmailClaim: "username"}
	}
	for _, tt := range []struct {
		name    string
		s       SignIn
		wantErr string // "" for no problem
	}{
		{"jwt plain name", jwt("main"), ""},
		{"jwt https URL", jwt("https://proxy.example.com"), ""},
		{"jwt URL with a query", jwt("https://proxy.example.com/?tenant=1"), ""},
		{"jwt at the length limit", jwt(strings.Repeat("x", maxSignInField)), ""},
		{"jwt too long", jwt(strings.Repeat("x", maxSignInField+1)), "issuer must be at most 512 characters"},
		{"jwt with a space", jwt("my cluster"), "issuer must be at most 512 characters, with no spaces"},
		{"jwt with a control character", jwt("main\n"), "with no spaces or control characters"},
		{"oidc plain name", SignIn{Mode: SignInOIDC, Issuer: "main", ClientID: "x"}, "issuer must be an https URL"},
		{"no mode, plain name", SignIn{Issuer: "main"}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := strings.Join(tt.s.Problems(false), "; ")
			if tt.wantErr == "" && p != "" {
				t.Errorf("Problems = %q, want none", p)
			}
			if tt.wantErr != "" && !strings.Contains(p, tt.wantErr) {
				t.Errorf("Problems = %q, want one containing %q", p, tt.wantErr)
			}
		})
	}
}

// withGitHubRepoKey loads github.yaml with extra put under its GitHub
// repository, gh acme/widgets.
func withGitHubRepoKey(t *testing.T, extra string) (*Config, error) {
	t.Helper()
	base, err := os.ReadFile("testdata/github.yaml")
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(string(base), "    project: acme/widgets\n    skills: [security]\n", "    project: acme/widgets\n    skills: [security]\n"+extra, 1)
	if body == string(base) {
		t.Fatal("github.yaml has no repository to put the key under")
	}
	return Load(writeConfig(t, body))
}

func TestLinkedReposConfig(t *testing.T) {
	// The shape from the README: can_block defaults to true.
	cfg, err := withGitHubRepoKey(t, `    linked_repos_enabled: true
    linked_repos:
      - target: gopaytech/pergent.sh
        watched: ["render/**", "scope/**"]
        can_block: false
      - target: acme/docs
`)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	repo := cfg.Repositories[1]
	if repo.LinkedReposEnabled == nil || !*repo.LinkedReposEnabled {
		t.Errorf("LinkedReposEnabled = %v, want true", repo.LinkedReposEnabled)
	}
	want := []store.Link{
		{Target: "gopaytech/pergent.sh", Watched: []string{"render/**", "scope/**"}, CanBlock: false},
		{Target: "acme/docs", CanBlock: true},
	}
	if !reflect.DeepEqual(repo.LinkedRepos, want) {
		t.Errorf("LinkedRepos = %+v, want %+v", repo.LinkedRepos, want)
	}

	// Left out, the setting is nil (off by default) and there are no links.
	plain := loadGitHub(t).Repositories[1]
	if plain.LinkedReposEnabled != nil || plain.LinkedRepos != nil {
		t.Errorf("unset: enabled %v, links %+v; want nil, nil", plain.LinkedReposEnabled, plain.LinkedRepos)
	}

	// An empty list written out is allowed and means no links; so is a null one.
	for name, extra := range map[string]string{"empty": "    linked_repos: []\n", "null": "    linked_repos:\n"} {
		cfg, err := withGitHubRepoKey(t, extra)
		if err != nil {
			t.Fatalf("%s: Load: %v", name, err)
		}
		if got := cfg.Repositories[1].LinkedRepos; len(got) != 0 {
			t.Errorf("%s: LinkedRepos = %+v, want none", name, got)
		}
	}
	// The setting alone, with no links, is allowed too, and so is a GitLab
	// repository with an empty list.
	if _, err := withGitHubRepoKey(t, "    linked_repos_enabled: false\n"); err != nil {
		t.Errorf("Load with only the setting: %v", err)
	}
	if _, err := withRepoKey(t, "    linked_repos: []\n"); err != nil {
		t.Errorf("Load of a GitLab repository with an empty linked_repos: %v", err)
	}

	for _, tt := range []struct {
		name, extra, wantErr string
		gitlab               bool
	}{
		{"a GitLab repository with links", "    linked_repos:\n      - target: acme/docs\n", "GitHub only", true},
		{"four links", "    linked_repos:\n      - target: acme/a\n      - target: acme/b\n      - target: acme/c\n      - target: acme/d\n", "at most 3", false},
		{"itself", "    linked_repos:\n      - target: Acme/Widgets\n", "itself", false},
		{"a duplicate", "    linked_repos:\n      - target: acme/a\n      - target: acme/a\n", "twice", false},
		{"a bad glob", "    linked_repos:\n      - target: acme/a\n        watched: [\"render/[\"]\n", "acme/a", false},
		{"a directory glob", "    linked_repos:\n      - target: acme/a\n        watched: [\"render/\"]\n", "render/**", false},
		{"a target that is no owner/name", "    linked_repos:\n      - target: docs\n", "owner/name", false},
		{"no target", "    linked_repos:\n      - watched: [\"a/**\"]\n", "owner/name", false},
		{"an unknown link key", "    linked_repos:\n      - target: acme/a\n        canblock: false\n", "canblock", false},
		{"can_block that is no bool", "    linked_repos:\n      - target: acme/a\n        can_block: maybe\n", "can_block", false},
		{"linked_repos that is a map", "    linked_repos:\n      target: acme/a\n", "linked_repos", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			load := withGitHubRepoKey
			if tt.gitlab {
				load = withRepoKey
			}
			_, err := load(t, tt.extra)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Load() = %v, want an error containing %q", err, tt.wantErr)
			}
		})
	}
}

// withTrustKeys loads github.yaml with extra keys under the gitlab instance
// "main", the github instance "gh" and the github repository acme/widgets.
func withTrustKeys(t *testing.T, gitlabKey, githubKey, repoKey string) (*Config, error) {
	t.Helper()
	base, err := os.ReadFile("testdata/github.yaml")
	if err != nil {
		t.Fatal(err)
	}
	body := string(base)
	for _, r := range []struct{ anchor, extra string }{
		{"    webhook_secret_env: GITLAB_WEBHOOK_SECRET\n", gitlabKey},
		{"    webhook_secret_env: GITHUB_WEBHOOK_SECRET\n", githubKey},
		{"    project: acme/widgets\n    skills: [security]\n", repoKey},
	} {
		if !strings.Contains(body, r.anchor) {
			t.Fatalf("github.yaml has no %q", r.anchor)
		}
		body = strings.Replace(body, r.anchor, r.anchor+r.extra, 1)
	}
	return Load(writeConfig(t, body))
}

func TestTeamsMayOnboardKey(t *testing.T) {
	cfg, err := withTrustKeys(t, "    teams_may_onboard: true\n", "    teams_may_onboard: true\n", "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.GitLab[0].TeamsMayOnboard || !cfg.GitHub[0].TeamsMayOnboard {
		t.Errorf("teams_may_onboard: true parsed to gitlab %v, github %v", cfg.GitLab[0].TeamsMayOnboard, cfg.GitHub[0].TeamsMayOnboard)
	}
	cfg, err = withTrustKeys(t, "", "", "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.GitLab[0].TeamsMayOnboard || cfg.GitHub[0].TeamsMayOnboard {
		t.Error("an absent teams_may_onboard parsed to true")
	}
}

func TestTrustedAuthorsConfig(t *testing.T) {
	cfg, err := withTrustKeys(t, "    trusted_authors_only: off\n", "", `    trusted_authors_only: on
    trusted_authors:
      - id: 12
        username: alice
`)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.GitLab[0].TrustedAuthorsOnly; got != "off" {
		t.Errorf("gitlab mode = %q, want off", got)
	}
	if got := cfg.GitHub[0].TrustedAuthorsOnly; got != "" {
		t.Errorf("github mode = %q, want unset", got)
	}
	repo := cfg.Repositories[1]
	if repo.TrustedAuthorsOnly == nil || *repo.TrustedAuthorsOnly != "on" {
		t.Errorf("repository mode = %v, want on", repo.TrustedAuthorsOnly)
	}
	if want := []store.TrustedAuthor{{ID: 12, Username: "alice"}}; !slices.Equal(repo.TrustedAuthors, want) {
		t.Errorf("allowlist = %+v, want %+v", repo.TrustedAuthors, want)
	}
}

func TestTrustedAuthorsConfigInvalid(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		gitlab, github, repo string
		want                 string
	}{
		{"instance mode", "    trusted_authors_only: maybe\n", "", "", "gitlab[0] (main): trusted_authors_only"},
		{"github instance mode", "", "    trusted_authors_only: always\n", "", "github[0] (gh): trusted_authors_only"},
		{"repository follows visibility", "", "", "    trusted_authors_only: follow_visibility\n", "trusted_authors_only must be on or off"},
		{"author without id", "", "", "    trusted_authors:\n      - username: alice\n", "trusted_authors[0]: id"},
		{"author without username", "", "", "    trusted_authors:\n      - id: 3\n", "trusted_authors[0]: username"},
		{"author twice", "", "", "    trusted_authors:\n      - {id: 3, username: a}\n      - {id: 3, username: b}\n", "trusted_authors[1]: id 3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := withTrustKeys(t, tc.gitlab, tc.github, tc.repo)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Load error = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

// The monthly token quota is read from an instance and a repository entry.
func TestTokenQuotaConfig(t *testing.T) {
	const key = "    monthly_token_quota: 5000000\n"
	cfg, err := withTrustKeys(t, key, key, key)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for name, got := range map[string]*int64{
		"gitlab":     cfg.GitLab[0].MonthlyTokenQuota,
		"github":     cfg.GitHub[0].MonthlyTokenQuota,
		"repository": cfg.Repositories[1].MonthlyTokenQuota,
	} {
		if got == nil || *got != 5000000 {
			t.Errorf("%s quota = %v, want 5000000", name, got)
		}
	}
	cfg, err = withTrustKeys(t, "", "", "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.GitLab[0].MonthlyTokenQuota != nil || cfg.GitHub[0].MonthlyTokenQuota != nil || cfg.Repositories[1].MonthlyTokenQuota != nil {
		t.Error("a quota is set when the file names none")
	}
}

func TestTokenQuotaConfigInvalid(t *testing.T) {
	for _, v := range []string{"0", "-1", "1000000000000001", "9007199254740993"} {
		key := "    monthly_token_quota: " + v + "\n"
		for _, tc := range []struct {
			place                string
			gitlab, github, repo string
			want                 string
		}{
			{"gitlab", key, "", "", "gitlab[0] (main): monthly_token_quota must be from 1 to 1000000000000000, got " + v},
			{"github", "", key, "", "github[0] (gh): monthly_token_quota must be from 1 to 1000000000000000, got " + v},
			{"repository", "", "", key, "repositories[1] (acme/widgets): monthly_token_quota must be from 1 to 1000000000000000, got " + v},
		} {
			t.Run(tc.place+" "+v, func(t *testing.T) {
				_, err := withTrustKeys(t, tc.gitlab, tc.github, tc.repo)
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("Load error = %v, want one containing %q", err, tc.want)
				}
			})
		}
	}
	// The largest allowed value loads.
	if _, err := withTrustKeys(t, "    monthly_token_quota: 1000000000000000\n", "", ""); err != nil {
		t.Errorf("the largest quota was refused: %v", err)
	}
}

func TestMetricsListen(t *testing.T) {
	cfg := loadValid(t)
	if cfg.MetricsListen != "" {
		t.Errorf("MetricsListen = %q, want empty (off)", cfg.MetricsListen)
	}
	if err := cfg.Validate(); err != nil {
		t.Errorf("Validate with metrics off = %v", err)
	}

	path := writeConfig(t, mustRead(t, "testdata/valid.yaml")+"\nmetrics_listen: \":9090\"\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load with metrics_listen: %v", err)
	}
	if cfg.MetricsListen != ":9090" {
		t.Errorf("MetricsListen = %q, want :9090", cfg.MetricsListen)
	}
}

func TestMetricsListenRefused(t *testing.T) {
	for _, tt := range []struct {
		name, metrics, listen string
	}{
		{"no host and port", "9090", ""},
		{"same as listen", ":8080", ""},
		{"same as a custom listen", ":9000", ":9000"},
		{"a host and the listen wildcard", "127.0.0.1:8080", ""},
		{"the same host and port", "10.0.0.1:9000", "10.0.0.1:9000"},
		{"port is not a number", "x:y", ""},
		{"no port", "localhost:", ""},
		{"port too large", ":70000", ""},
		{"port zero", ":0", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := loadValid(t)
			cfg.MetricsListen = tt.metrics
			if tt.listen != "" {
				cfg.Listen = tt.listen
			}
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), "metrics_listen") {
				t.Fatalf("Validate() = %v, want an error naming metrics_listen", err)
			}
		})
	}
}

func TestMetricsListenAcceptedBesideListen(t *testing.T) {
	for _, tt := range []struct{ metrics, listen string }{
		{":9090", ":8080"},
		{"127.0.0.1:9090", ":8080"},
		{"127.0.0.1:8080", "10.0.0.1:8080"},
	} {
		cfg := loadValid(t)
		cfg.MetricsListen, cfg.Listen = tt.metrics, tt.listen
		if err := cfg.Validate(); err != nil {
			t.Errorf("metrics_listen %q with listen %q: %v", tt.metrics, tt.listen, err)
		}
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCIJobsConfig(t *testing.T) {
	cfg, err := withRepoKey(t, `    ci_jobs:
      wait: 30m
      jobs:
        - name: test
          read: log
          blocks_approval: true
        - name: cycode-scan
          read: report
          report:
            path: cycode.json
        - name: lint
          read: status
`)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := &store.CIJobs{WaitSeconds: 1800, Jobs: []store.CIJob{
		{Name: "test", Read: "log", BlocksApproval: true},
		{Name: "cycode-scan", Read: "report", Report: &store.CIReport{Path: "cycode.json"}},
		{Name: "lint", Read: "status"},
	}}
	if got := cfg.Repositories[0].CIJobs; !reflect.DeepEqual(got, want) {
		t.Errorf("CIJobs = %+v, want %+v", got, want)
	}

	// With no wait, the wait is 30m.
	cfg, err = withRepoKey(t, "    ci_jobs:\n      jobs:\n        - name: test\n          read: status\n")
	if err != nil {
		t.Fatalf("Load without wait: %v", err)
	}
	if got := cfg.Repositories[0].CIJobs; got == nil || got.WaitSeconds != 1800 {
		t.Errorf("default wait: CIJobs = %+v, want WaitSeconds 1800", got)
	}

	// Left out, the setting is nil. An empty jobs list is allowed.
	if got := loadGitHub(t).Repositories[1].CIJobs; got != nil {
		t.Errorf("unset: CIJobs = %+v, want nil", got)
	}
	if _, err := withRepoKey(t, "    ci_jobs:\n      jobs: []\n"); err != nil {
		t.Errorf("Load with empty jobs: %v", err)
	}

	// A GitHub report names its artifact.
	cfg, err = withGitHubRepoKey(t, "    ci_jobs:\n      jobs:\n        - name: scan\n          read: report\n          report:\n            artifact: a\n            path: r.json\n")
	if err != nil {
		t.Fatalf("Load GitHub: %v", err)
	}
	if got := cfg.Repositories[1].CIJobs; got == nil || got.Jobs[0].Report.Artifact != "a" {
		t.Errorf("GitHub CIJobs = %+v", got)
	}
}

func TestCIJobsRefused(t *testing.T) {
	for _, tt := range []struct {
		name, extra, wantErr string
		github               bool
	}{
		{"a bad read", "    ci_jobs:\n      jobs:\n        - name: a\n          read: logs\n", "repositories[0] (acme/widgets): ci_jobs.jobs[0].read", false},
		{"a bad path", "    ci_jobs:\n      jobs:\n        - name: a\n          read: report\n          report:\n            path: /etc/x\n", "repositories[0] (acme/widgets): ci_jobs.jobs[0].report.path must be relative", false},
		{"a wait of 4m", "    ci_jobs:\n      wait: 4m\n      jobs: []\n", "repositories[0] (acme/widgets): ci_jobs.wait", false},
		{"a wait of 0s", "    ci_jobs:\n      wait: 0s\n      jobs: []\n", "ci_jobs.wait", false},
		{"a GitHub report with no artifact", "    ci_jobs:\n      jobs:\n        - name: a\n          read: report\n          report:\n            path: r\n", "ci_jobs.jobs[0].report.artifact", true},
		{"an unknown ci_jobs key", "    ci_jobs:\n      waits: 10m\n", "waits", false},
		{"an unknown job key", "    ci_jobs:\n      jobs:\n        - name: a\n          read: log\n          block: true\n", "block", false},
		{"an unknown report key", "    ci_jobs:\n      jobs:\n        - name: a\n          read: report\n          report:\n            file: r\n", "file", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			load := withRepoKey
			if tt.github {
				load = withGitHubRepoKey
			}
			_, err := load(t, tt.extra)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Load() = %v, want an error containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestConfigFallbacks(t *testing.T) {
	body := minimalYAML + "dashboard:\n  url: https://pergent.example.com\n"
	main := "llm:\n  provider: anthropic\n  model: claude-sonnet-4\n"
	fb := func(n int) string {
		s := "  fallbacks:\n"
		for i := range n {
			s += fmt.Sprintf("    - provider: openai\n      model: gpt-%d\n      api_key_env: KEY_%d\n", i, i)
		}
		return s
	}
	cfg, err := Load(writeConfig(t, body+main+fb(2)+"    - provider: openai\n      model: gpt-x\n      base_url: https://llm.example.com/v1\n      api_key_env: KEY_X\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []LLM{
		{Provider: "openai", Model: "gpt-0", APIKeyEnv: "KEY_0"},
		{Provider: "openai", Model: "gpt-1", APIKeyEnv: "KEY_1"},
		{Provider: "openai", Model: "gpt-x", BaseURL: "https://llm.example.com/v1", APIKeyEnv: "KEY_X"},
	}
	if !slices.Equal(cfg.LLMFallbacks, want) || cfg.LLM.Model != "claude-sonnet-4" {
		t.Fatalf("LLM = %+v, LLMFallbacks = %+v", cfg.LLM, cfg.LLMFallbacks)
	}
	if !cfg.HasLLM() {
		t.Error("HasLLM is false with an llm: block and fallbacks")
	}

	for _, tc := range []struct{ yaml, want string }{
		{main + fb(5), "llm.fallbacks: at most 4 entries"},
		{main + "  fallbacks:\n    - model: gpt\n      api_key_env: K\n", "llm.fallbacks[0].provider is required"},
		{main + "  fallbacks:\n    - provider: openai\n      api_key_env: K\n", "llm.fallbacks[0].model is required"},
		// No default key variable: it would be the main entry's key.
		{main + "  fallbacks:\n    - provider: openai\n      model: gpt\n", "llm.fallbacks[0].api_key_env is required"},
		{"llm:\n" + fb(1), "llm.fallbacks needs the llm: entry it follows"},
	} {
		if _, err := Load(writeConfig(t, body+tc.yaml)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Load(%q) = %v; want %s", tc.yaml, err, tc.want)
		}
	}
	// Without fallbacks nothing changes.
	cfg, err = Load(writeConfig(t, body+main))
	if err != nil || cfg.LLMFallbacks != nil {
		t.Fatalf("Load without fallbacks = %+v, %v", cfg, err)
	}
}

func TestConfigModelWindow(t *testing.T) {
	body := minimalYAML + "dashboard:\n  url: https://pergent.example.com\n"
	main := "llm:\n  provider: anthropic\n  model: claude-sonnet-4\n"
	cfg, err := Load(writeConfig(t, body+main+"  context_window: 1000000\n  max_output: 64000\n"+
		"  fallbacks:\n    - provider: openai\n      model: gpt-a\n      api_key_env: K\n      context_window: 200000\n      max_output: 128000\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.LLM.ContextWindow != 1_000_000 || cfg.LLM.MaxOutput != 64_000 {
		t.Errorf("LLM = %+v", cfg.LLM)
	}
	if want := (LLM{Provider: "openai", Model: "gpt-a", APIKeyEnv: "K", ContextWindow: 200_000, MaxOutput: 128_000}); len(cfg.LLMFallbacks) != 1 || cfg.LLMFallbacks[0] != want {
		t.Errorf("LLMFallbacks = %+v, want %+v", cfg.LLMFallbacks, want)
	}
	for _, tc := range []struct{ yaml, want string }{
		{main + "  context_window: 4095\n  max_output: 1024\n", "llm.context_window must be from 4096 to 10000000, got 4095"},
		{main + "  context_window: 10000001\n  max_output: 1024\n", "llm.context_window must be from 4096 to 10000000"},
		{main + "  context_window: 0\n", "0 is not a token count"},
		{main + "  context_window: -1\n  max_output: 1024\n", "llm.context_window"},
		{main + "  context_window: 1.5e6\n  max_output: 1024\n", "whole number"},
		{main + "  context_window: 100000\n  max_output: 64000.5\n", "whole number"},
		{main + "  context_window: 100000\n  max_output: 1M\n", "whole number"},
		{main + "  context_window: 10000000\n  max_output: 1023\n", "llm.max_output must be from 1024 to 10000000 (the context window), got 1023"},
		{main + "  context_window: 100000\n  max_output: 100001\n", "llm.max_output must be from 1024 to 100000 (the context window), got 100001"},
		{main + "  context_window: 100000\n", "llm: set both context_window and max_output, or neither"},
		{main + "  max_output: 64000\n", "llm: set both context_window and max_output, or neither"},
		{main + "  fallbacks:\n    - {provider: o, model: a, api_key_env: K}\n    - {provider: o, model: b, api_key_env: K, max_output: 9000}\n", "llm.fallbacks[1]: set both context_window and max_output, or neither"},
		{main + "  fallbacks:\n    - {provider: o, model: a, api_key_env: K}\n    - {provider: o, model: b, api_key_env: K, context_window: 8192, max_output: 9000}\n",
			"llm.fallbacks[1].max_output must be from 1024 to 8192 (the context window), got 9000"},
	} {
		if _, err := Load(writeConfig(t, body+tc.yaml)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Load(%q) = %v; want %s", tc.yaml, err, tc.want)
		}
	}
	// Without the keys nothing changes.
	cfg, err = Load(writeConfig(t, body+main))
	if err != nil || cfg.LLM.ContextWindow != 0 || cfg.LLM.MaxOutput != 0 {
		t.Fatalf("Load without the keys = %+v, %v", cfg.LLM, err)
	}
}

func TestValidModelWindow(t *testing.T) {
	for _, tc := range []struct {
		cw, mo TokenCount
		want   string // "" means valid
	}{
		{0, 0, ""},
		{200_000, 64_000, ""},
		{8192, 8192, ""},
		{200_000, 0, "set both context_window and max_output, or neither"},
		{0, 64_000, "set both context_window and max_output, or neither"},
		{4095, 1024, "context_window must be from 4096 to 10000000, got 4095"},
		{10_000_001, 1024, "context_window must be from 4096 to 10000000, got 10000001"},
		{100_000, 1023, "max_output must be from 1024 to 100000 (the context window), got 1023"},
		{100_000, 100_001, "max_output must be from 1024 to 100000 (the context window), got 100001"},
	} {
		err := ValidModelWindow(tc.cw, tc.mo)
		if (tc.want == "") != (err == nil) || (err != nil && err.Error() != tc.want) {
			t.Errorf("ValidModelWindow(%d, %d) = %v, want %q", tc.cw, tc.mo, err, tc.want)
		}
	}
}

func TestModelWindowRanges(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  bool
		want bool
	}{
		{"window 4096", ValidContextWindow(4096), true},
		{"window 10M", ValidContextWindow(10_000_000), true},
		{"window 4095", ValidContextWindow(4095), false},
		{"window 0", ValidContextWindow(0), false},
		{"window 10M+1", ValidContextWindow(10_000_001), false},
		{"output 1024", ValidMaxOutput(1024, 0), true},
		{"output = window", ValidMaxOutput(200_000, 200_000), true},
		{"output 1023", ValidMaxOutput(1023, 0), false},
		{"output > window", ValidMaxOutput(200_001, 200_000), false},
		{"output 10M+1", ValidMaxOutput(10_000_001, 0), false},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %v, want %v", tc.name, tc.got, tc.want)
		}
	}
	if MaxOutputCeiling(0) != 10_000_000 || MaxOutputCeiling(200_000) != 200_000 {
		t.Errorf("MaxOutputCeiling = %d, %d", MaxOutputCeiling(0), MaxOutputCeiling(200_000))
	}
}

func TestConfigQuotaCooldown(t *testing.T) {
	body := minimalYAML + "dashboard:\n  url: https://pergent.example.com\n"
	cfg, err := Load(writeConfig(t, body))
	if err != nil || cfg.Fallback.QuotaCooldown != time.Hour {
		t.Fatalf("default = %v, %v; want 1h", cfg, err)
	}
	cfg, err = Load(writeConfig(t, body+"fallback:\n  quota_cooldown: 90m\n"))
	if err != nil || cfg.Fallback.QuotaCooldown != 90*time.Minute {
		t.Fatalf("90m = %v, %v", cfg, err)
	}
	if _, err := Load(writeConfig(t, body+"fallback:\n  quota_cooldown: 1m\n")); err != nil {
		t.Errorf("1m refused: %v", err)
	}
	for _, v := range []string{"30s", "0s"} {
		want := "fallback.quota_cooldown must be at least 1m, got " + v
		if _, err := Load(writeConfig(t, body+"fallback:\n  quota_cooldown: "+v+"\n")); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s = %v; want %s", v, err, want)
		}
	}
	// A Config built in code with none reads the default.
	if got := (Fallback{}).Cooldown(); got != time.Hour {
		t.Errorf("Cooldown() of none = %v", got)
	}
}

// The tag of the Jobs image, when it names a pergent version.
func TestImageTag(t *testing.T) {
	for image, want := range map[string]string{
		"ghcr.io/gopaytech/pergent:v0.5.0":               "v0.5.0",
		"ghcr.io/gopaytech/pergent:0.4.0":                "0.4.0",
		"ghcr.io/gopaytech/pergent:v0.4.0@sha256:abc123": "v0.4.0",
		"host:5000/pergent:v0.4.0":                       "v0.4.0",
		"ghcr.io/gopaytech/pergent@sha256:abc123":        "",
		"host:5000/pergent":                              "",
		"host:5000/pergent@sha256:abc123":                "",
		"pergent":                                        "",
		"ghcr.io/gopaytech/pergent:latest":               "latest",
		"ghcr.io/gopaytech/pergent:main-4f2a":            "main-4f2a",
		"":                                               "",
	} {
		if got := ImageTag(image); got != want {
			t.Errorf("ImageTag(%q) = %q, want %q", image, got, want)
		}
	}
}

func setPanelMin(t *testing.T, v string) {
	t.Helper()
	old := PanelMinVersion
	PanelMinVersion = v
	t.Cleanup(func() { PanelMinVersion = old })
}

// The shipped floor is pergent v0.12.0, the first release with
// agent --multi-review: the default review image passes, older ones don't.
func TestPanelImageShippedDefault(t *testing.T) {
	if PanelMinVersion != "v0.12.0" {
		t.Fatalf("PanelMinVersion = %q, want v0.12.0", PanelMinVersion)
	}
	if ok, reason := PanelImage(defaultImage); !ok {
		t.Errorf("the default image %s refused: %s", defaultImage, reason)
	}
	for _, image := range []string{"ghcr.io/gopaytech/pergent:v0.11.0", "ghcr.io/gopaytech/pergent:v0.10.0"} {
		if ok, _ := PanelImage(image); ok {
			t.Errorf("%s accepted", image)
		}
	}
}

// With no floor, no image passes; with one, only a tag that is a version at
// or above it does.
func TestPanelImage(t *testing.T) {
	const none = "no review image supports multi review yet"
	for _, tc := range []struct {
		min, image string
		ok         bool
		reason     string // a substring; "" means no refusal
	}{
		{"", "ghcr.io/x/pergent:v0.12.0", false, none},
		{"", "ghcr.io/x/pergent:v99.0.0", false, none},
		{"", "", false, none},
		{"v0.12.0", "ghcr.io/x/pergent:v0.12.0", true, ""},
		{"v0.12.0", "ghcr.io/x/pergent:v0.11.0", false, "v0.11.0"},
		{"v0.12.0", "ghcr.io/x/pergent:main", false, "not a version"},
		{"v0.12.0", "ghcr.io/x/pergent@sha256:abc123", false, "no tag"},
		{"v0.12.0", "host:5000/pergent:v0.12.0", true, ""},
		{"v0.12.0", "host:5000/pergent", false, "no tag"},
	} {
		setPanelMin(t, tc.min)
		ok, reason := PanelImage(tc.image)
		if ok != tc.ok || (tc.ok && reason != "") || (!tc.ok && !strings.Contains(reason, tc.reason)) {
			t.Errorf("PanelImage(%q) with floor %q = %v, %q; want %v, %q", tc.image, tc.min, ok, reason, tc.ok, tc.reason)
		}
	}
}

func TestSecurityConfigDefaults(t *testing.T) {
	t.Parallel()
	cfg := loadValid(t)
	if cfg.Jobs.SecurityImage != defaultSecurityImage {
		t.Errorf("Jobs.SecurityImage = %q, want %q", cfg.Jobs.SecurityImage, defaultSecurityImage)
	}
	want := Security{MaxRunning: 1, Proxy: "", MaxSourceBytes: 524288000}
	if cfg.Security != want {
		t.Errorf("Security = %+v, want %+v", cfg.Security, want)
	}
}

func TestSecurityConfigValidate(t *testing.T) {
	t.Parallel()
	base, err := os.ReadFile("testdata/valid.yaml")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		block   string
		wantErr string
	}{
		{"max_running 0", "security:\n  max_running: 0\n", "security.max_running"},
		{"max_running 21", "security:\n  max_running: 21\n", "security.max_running"},
		{"max_source_bytes 0", "security:\n  max_source_bytes: 0\n", "security.max_source_bytes"},
		{"max_source_bytes 11 GiB", "security:\n  max_source_bytes: 11811160064\n", "security.max_source_bytes"},
		{"max_source_bytes 500 MiB and 1 byte", "security:\n  max_source_bytes: 524288001\n", "(500 MiB)"},
		{"proxy ftp", "security:\n  proxy: ftp://p:3128\n", "security.proxy"},
		{"proxy with user info", "security:\n  proxy: http://u:p@p:3128\n", "security.proxy"},
		{"proxy no scheme", "security:\n  proxy: p:3128\n", "security.proxy"},
		{"proxy ok", "security:\n  proxy: http://proxy.example.com:3128\n  max_running: 20\n  max_source_bytes: 1048576\n", ""},
		{"max_source_bytes 500 MiB", "security:\n  proxy: http://proxy.example.com:3128\n  max_source_bytes: 524288000\n", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := Load(writeConfig(t, string(base)+tt.block))
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Load() = %v, want nil", err)
				}
				if cfg.Security.Proxy != "http://proxy.example.com:3128" {
					t.Errorf("Proxy = %q", cfg.Security.Proxy)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Load() = %v, want error containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestSecurityImageTagMatchesReviewImage(t *testing.T) {
	t.Parallel()
	if ImageTag(defaultSecurityImage) != ImageTag(defaultImage) {
		t.Errorf("security image tag %q != review image tag %q", ImageTag(defaultSecurityImage), ImageTag(defaultImage))
	}
	if !strings.HasPrefix(defaultSecurityImage, "ghcr.io/gopaytech/pergent-security:") {
		t.Errorf("defaultSecurityImage = %q", defaultSecurityImage)
	}
}

const jwtProvidersYAML = `
  sign_in:
    mode: jwt
    providers:
      - label: Proxy A
        header: X-Auth-A
        issuer: issuer-a
        audience: pergent
        jwks_url: https://a.example.com/keys
      - header: X-Auth-B
        issuer: issuer-b
        audience: pergent
        jwks_url: https://b.example.com/keys
        email_claim: mail
`

func TestSignInProvidersLoad(t *testing.T) {
	cfg, err := Load(writeConfig(t, dashboardYAML(t)+jwtProvidersYAML))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	got := cfg.Dashboard.SignIn.JWTProviders()
	want := []JWTProvider{
		{Label: "Proxy A", Header: "X-Auth-A", Issuer: "issuer-a", Audience: "pergent", JWKSURL: "https://a.example.com/keys", EmailClaim: "email"},
		{Label: "JWT 2", Header: "X-Auth-B", Issuer: "issuer-b", Audience: "pergent", JWKSURL: "https://b.example.com/keys", EmailClaim: "mail"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("JWTProviders() = %+v, want %+v", got, want)
	}
	if (SignIn{Mode: SignInOIDC}).JWTProviders() != nil {
		t.Error("JWTProviders() is not nil for oidc")
	}
}

func TestSignInFlatFieldsAreOneProvider(t *testing.T) {
	flat := dashboardYAML(t) + `
  sign_in:
    mode: jwt
    label: Teleport
    header: X-Auth-Token
    issuer: main
    audience: pergent
    jwks_url: https://proxy.example.com/keys
`
	cfg, err := Load(writeConfig(t, flat))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	got := cfg.Dashboard.SignIn.JWTProviders()
	want := []JWTProvider{{Label: "Teleport", Header: "X-Auth-Token", Issuer: "main", Audience: "pergent", JWKSURL: "https://proxy.example.com/keys", EmailClaim: "email"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("JWTProviders() = %+v, want %+v", got, want)
	}
	s := cfg.Dashboard.SignIn
	s.Label = ""
	if got := s.JWTProviders(); got[0].Label != "JWT 1" {
		t.Errorf("label = %q, want JWT 1", got[0].Label)
	}
}

func TestSignInProvidersProblems(t *testing.T) {
	prov := func(n int, issuer string) JWTProvider {
		return JWTProvider{Header: "X-Auth", Issuer: fmt.Sprintf("%s%d", issuer, n), Audience: "pergent", JWKSURL: "https://k.example.com/keys"}
	}
	two := func() SignIn {
		return SignIn{Mode: SignInJWT, Providers: []JWTProvider{prov(1, "i"), prov(2, "i")}}
	}
	tests := []struct {
		name string
		s    func() SignIn
		want string // empty: no problem at all
	}{
		{"valid", two, ""},
		{"same header, different issuers", func() SignIn {
			s := two()
			s.Providers[1].Header = s.Providers[0].Header
			return s
		}, ""},
		{"oidc with providers", func() SignIn {
			s := two()
			s.Mode = SignInOIDC
			return s
		}, "providers is only for jwt"},
		{"providers and a flat header", func() SignIn {
			s := two()
			s.Header = "X-Flat"
			return s
		}, "set providers or the single-provider fields, not both"},
		{"11 providers", func() SignIn {
			s := SignIn{Mode: SignInJWT}
			for i := 1; i <= 11; i++ {
				s.Providers = append(s.Providers, prov(i, "i"))
			}
			return s
		}, "providers takes 1 to 10 entries"},
		{"10 providers", func() SignIn {
			s := SignIn{Mode: SignInJWT}
			for i := 1; i <= 10; i++ {
				s.Providers = append(s.Providers, prov(i, "i"))
			}
			return s
		}, ""},
		{"empty list", func() SignIn { return SignIn{Mode: SignInJWT, Providers: []JWTProvider{}} }, "providers takes 1 to 10 entries"},
		{"same issuer", func() SignIn {
			s := two()
			s.Providers[1].Issuer = "i1"
			return s
		}, "providers[2].issuer is also used by providers[1]"},
		{"no jwks_url", func() SignIn {
			s := two()
			s.Providers[1].JWKSURL = ""
			return s
		}, "providers[2].jwks_url is required"},
		{"http jwks_url", func() SignIn {
			s := two()
			s.Providers[0].JWKSURL = "http://x"
			return s
		}, "providers[1].jwks_url must be an https URL"},
		{"bad header", func() SignIn {
			s := two()
			s.Providers[0].Header = "X Auth"
			return s
		}, "providers[1].header must be a header name"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.s().Problems(true)
			if tt.want == "" {
				if len(got) != 0 {
					t.Fatalf("Problems = %q, want none", got)
				}
				return
			}
			if !strings.Contains(strings.Join(got, "\n"), tt.want) {
				t.Fatalf("Problems = %q, want one containing %q", got, tt.want)
			}
		})
	}

	// An absent list keeps the single-provider messages; an explicit empty
	// list in the file is told apart from an absent one.
	if got := (SignIn{Mode: SignInJWT}).Problems(true); !strings.Contains(strings.Join(got, "\n"), "header is required for jwt") {
		t.Errorf("absent providers: Problems = %q", got)
	}
	empty := dashboardYAML(t) + "\n  sign_in:\n    mode: jwt\n    providers: []\n"
	if _, err := Load(writeConfig(t, empty)); err == nil || !strings.Contains(err.Error(), "providers takes 1 to 10 entries") {
		t.Errorf("Load with providers: [] = %v", err)
	}
}

// compaction is a key of the main entry and of each fallback. It needs no
// context window.
func TestLLMCompactionKey(t *testing.T) {
	body := minimalYAML + "dashboard:\n  url: https://pergent.example.com\n"
	main := "llm:\n  provider: anthropic\n  model: claude-sonnet-4\n"
	fallbacks := "  fallbacks:\n    - {provider: o, model: a, api_key_env: K, compaction: true}\n    - {provider: o, model: b, api_key_env: K}\n"

	cfg, err := Load(writeConfig(t, body+main+"  compaction: true\n"+fallbacks))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.LLM.Compaction || len(cfg.LLMFallbacks) != 2 || !cfg.LLMFallbacks[0].Compaction || cfg.LLMFallbacks[1].Compaction {
		t.Errorf("LLM = %+v, LLMFallbacks = %+v", cfg.LLM, cfg.LLMFallbacks)
	}
	if cfg, err = Load(writeConfig(t, body+main)); err != nil || cfg.LLM.Compaction {
		t.Fatalf("Load without the key = %+v, %v", cfg, err)
	}
	if _, err := Load(writeConfig(t, body+main+"  compaction: \"maybe\"\n")); err == nil || !strings.Contains(err.Error(), "into bool") {
		t.Errorf("Load with compaction maybe = %v; want a bool error", err)
	}
}
