package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/instances"
	"github.com/gopaytech/pergent.sh/internal/secretbox"
)

// Tokens and webhook secrets of the instances in these tests. None of them is
// a real secret.
const (
	oldReview    = "glpat-old-review-example"
	newReview    = "glpat-new-review-example"
	approveToken = "glpat-approve-example"
	oldHook      = "old-hook-secret-example"
	newHook      = "new-hook-secret-example"
)

var (
	oldSecrets = instances.Secrets{ReviewToken: oldReview, ApproveToken: approveToken, WebhookSecret: oldHook}
	newSecrets = instances.Secrets{ReviewToken: newReview, ApproveToken: approveToken, WebhookSecret: newHook}
)

// memoryData is the connector's part of the database, in memory.
type memoryData struct {
	mu       sync.Mutex
	versions map[string]string
	secrets  map[string]instances.Secrets
	unopened map[string][]string
	items    map[string]string // the "unreachable" item by instance
	sets     int               // how often an item was recorded
	err      error             // what InstanceSecretVersions fails with
	clearErr error             // what ClearAttention and ClearStaleAttention fail with
	stale    [][]string        // the instances of each ClearStaleAttention
	// onSecrets is called before the secrets of an instance are read, and
	// onSet before an item is recorded.
	onSecrets func(name string)
	onSet     func(name string)
}

func newMemoryData() *memoryData {
	return &memoryData{versions: map[string]string{}, secrets: map[string]instances.Secrets{},
		unopened: map[string][]string{}, items: map[string]string{}}
}

func (d *memoryData) InstanceSecretVersions(context.Context) (map[string]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return maps.Clone(d.versions), d.err
}

func (d *memoryData) Secrets(_ context.Context, name string) (instances.Secrets, []string, error) {
	if d.onSecrets != nil {
		d.onSecrets(name)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.secrets[name], d.unopened[name], nil
}

func (d *memoryData) SetAttention(ctx context.Context, instance, _, _, message string) error {
	if d.onSet != nil {
		d.onSet(instance)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.items[instance] = message
	d.sets++
	return nil
}

func (d *memoryData) ClearAttention(_ context.Context, instance, _, _ string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.clearErr == nil {
		delete(d.items, instance)
	}
	return d.clearErr
}

func (d *memoryData) ClearStaleAttention(_ context.Context, names []string, kind string, age time.Duration) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if kind != attInstanceUnreachable || age != 3*time.Minute {
		return fmt.Errorf("asked to clear %q older than %v", kind, age)
	}
	d.stale = append(d.stale, slices.Clone(names))
	return d.clearErr
}

func (d *memoryData) put(name string, s instances.Secrets, version string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.secrets[name], d.versions[name] = s, version
}

func (d *memoryData) item(name string) (string, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	msg, ok := d.items[name]
	return msg, ok
}

// fakeGitLab answers who a token belongs to and counts the requests. A token
// that is held gets no answer until it is released.
type fakeGitLab struct {
	*httptest.Server
	mu       sync.Mutex
	users    map[string]int64
	requests int
	held     map[string]chan struct{}
	arrived  chan string // the held tokens that were asked about
}

func newFakeGitLab(t *testing.T) *fakeGitLab {
	t.Helper()
	g := &fakeGitLab{users: map[string]int64{oldReview: 11, newReview: 11, approveToken: 12},
		held: map[string]chan struct{}{}, arrived: make(chan string, 16)}
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := r.Header.Get("PRIVATE-TOKEN")
		g.mu.Lock()
		g.requests++
		held := g.held[token]
		g.mu.Unlock()
		if held != nil {
			g.arrived <- token
			select {
			case <-held:
			case <-r.Context().Done():
				return
			}
		}
		g.mu.Lock()
		id, ok := g.users[token]
		g.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "username": "bot"})
	}))
	t.Cleanup(g.Close)
	return g
}

// hold keeps the answers for token back until the returned func is called.
func (g *fakeGitLab) hold(token string) (release func()) {
	ch := make(chan struct{})
	g.mu.Lock()
	defer g.mu.Unlock()
	g.held[token] = ch
	return func() {
		g.mu.Lock()
		delete(g.held, token)
		g.mu.Unlock()
		close(ch)
	}
}

// know makes token the one of user id; 0 makes it unknown.
func (g *fakeGitLab) know(token string, id int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if id == 0 {
		delete(g.users, token)
		return
	}
	g.users[token] = id
}

func (g *fakeGitLab) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.requests
}

// syncConnector is a connector on data in memory, and its logs.
func syncConnector(t *testing.T, cfg *config.Config) (*connector, *memoryData, *lockedLog) {
	t.Helper()
	c, d, logs := newConnector(t, cfg, nil, nil), newMemoryData(), &lockedLog{}
	c.data = d
	c.log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return c, d, logs
}

// lockedLog is a log that many goroutines write.
type lockedLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func mustSync(t *testing.T, c *connector) {
	t.Helper()
	if err := c.Sync(context.Background()); err != nil {
		t.Fatalf("Sync: %v", err)
	}
}

// inUse checks that name is connected with the webhook secret hook, and with
// the readers of the dashboard.
func inUse(t *testing.T, c *connector, name, hook string) {
	t.Helper()
	if _, ok := c.platforms.Get(name); !ok {
		t.Errorf("%s has no platform", name)
	}
	if got, _ := c.gitlabHooks.Get(name); got != hook {
		t.Errorf("webhook secret of %s = %q, want %q", name, got, hook)
	}
	if _, ok := c.sources.Get(name); !ok {
		t.Errorf("%s has no source", name)
	}
	if _, ok := c.catalogs.Get(name); !ok {
		t.Errorf("%s has no catalog", name)
	}
}

// notInUse checks that nothing of name is left.
func notInUse(t *testing.T, c *connector, name string) {
	t.Helper()
	_, plat := c.platforms.Get(name)
	_, gl := c.gitlabHooks.Get(name)
	_, gh := c.githubHooks.Get(name)
	_, src := c.sources.Get(name)
	_, cat := c.catalogs.Get(name)
	if plat || gl || gh || src || cat {
		t.Errorf("%s is still there: platform %v, hooks %v %v, source %v, catalog %v", name, plat, gl, gh, src, cat)
	}
}

func receive[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(20 * time.Second):
		t.Fatalf("no %s after 20 s", what)
	}
}

// Two pods on one database: what is stored through one reaches the other with
// Load and Sync.
func TestSyncFollowsTheStore(t *testing.T) {
	_, st := testDatabaseURL(t)
	ctx := context.Background()
	gl := newFakeGitLab(t)
	cfg := gitlabConfig(t, gl.URL)
	gl.know("glpat-review-example", 11)
	a, b := newConnector(t, cfg, nil, st), newConnector(t, cfg, nil, st)
	for _, c := range []*connector{a, b} {
		if err := c.connectAll(ctx); err != nil {
			t.Fatal(err)
		}
	}
	fromConfig, _ := b.platforms.Get("corp")
	follow := func() {
		t.Helper()
		if err := b.reg.Load(ctx); err != nil {
			t.Fatal(err)
		}
		mustSync(t, b)
		if p, ok := b.platforms.Get("corp"); !ok || p.Forge != fromConfig.Forge {
			t.Error("the instance of the config file was touched")
		}
		if hook, _ := b.gitlabHooks.Get("corp"); hook != "hook-secret-example" {
			t.Errorf("webhook secret of the config file's instance = %q", hook)
		}
	}

	// The dashboard of a stores an instance and connects it there.
	addInstance(t, st, "lab", gl.URL, oldSecrets.Fields())
	a.reg.Put(dashboardGitLab("lab", gl.URL))
	if err := a.Connect(ctx, dashboardGitLab("lab", gl.URL), oldSecrets); err != nil {
		t.Fatal(err)
	}
	follow()
	inUse(t, b, "lab", oldHook)

	box, err := secretbox.New(testSecretKey)
	if err != nil {
		t.Fatal(err)
	}
	// The pod that saves has a clock that is behind.
	if found, err := st.UpdateInstance(ctx, "lab", nil,
		map[string][]byte{instances.FieldWebhookSecret: box.Seal([]byte(newHook))}, time.Now().Add(-time.Hour)); err != nil || !found {
		t.Fatalf("UpdateInstance = %v, %v", found, err)
	}
	follow()
	inUse(t, b, "lab", newHook)

	if err := st.DeleteInstance(ctx, "lab"); err != nil {
		t.Fatal(err)
	}
	follow()
	notInUse(t, b, "lab")
}

// The same without a database: added, changed, deleted.
func TestSyncFollowsWhatIsStored(t *testing.T) {
	gl := newFakeGitLab(t)
	gl.know("glpat-review-example", 11)
	c, d, _ := syncConnector(t, gitlabConfig(t, gl.URL))
	if err := c.connectAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	fromConfig, _ := c.platforms.Get("corp")

	c.reg.Put(dashboardGitLab("lab", gl.URL))
	d.put("lab", oldSecrets, "v1")
	mustSync(t, c)
	inUse(t, c, "lab", oldHook)

	// A version has no order: any other one is a change.
	d.put("lab", newSecrets, "v0")
	mustSync(t, c)
	inUse(t, c, "lab", newHook)

	c.reg.Remove("lab")
	mustSync(t, c)
	notInUse(t, c, "lab")
	if len(c.conns) != 1 {
		t.Errorf("%d instances remembered, want only the config file's", len(c.conns))
	}
	if p, ok := c.platforms.Get("corp"); !ok || p.Forge != fromConfig.Forge {
		t.Error("the instance of the config file was touched")
	}
}

// An instance of the config file is never touched, also when the dashboard has
// one of the same name.
func TestSyncNeverTouchesAConfigInstance(t *testing.T) {
	gl := newFakeGitLab(t)
	gl.know("glpat-review-example", 11)
	c, d, _ := syncConnector(t, gitlabConfig(t, gl.URL))
	if err := c.connectAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	before, _ := c.platforms.Get("corp")
	n := gl.count()
	for _, removing := range []bool{false, true} {
		clash := dashboardGitLab("corp", "https://gitlab.example.com")
		clash.Removing = removing
		c.reg.Put(clash)
		d.put("corp", newSecrets, "v1")
		mustSync(t, c)
	}
	c.reg.Remove("corp")
	mustSync(t, c)
	inUse(t, c, "corp", "hook-secret-example")
	if p, _ := c.platforms.Get("corp"); p.Forge != before.Forge || gl.count() != n {
		t.Error("the instance of the config file was connected again")
	}
}

func TestSyncLeavesAnUnchangedInstanceAlone(t *testing.T) {
	gl := newFakeGitLab(t)
	c, d, _ := syncConnector(t, &config.Config{})
	ctx := context.Background()
	alone := func(what string) {
		t.Helper()
		before, _ := c.platforms.Get("lab")
		n := gl.count()
		mustSync(t, c)
		mustSync(t, c)
		if got := gl.count(); got != n {
			t.Errorf("%s: Sync made %d requests, want none", what, got-n)
		}
		if p, ok := c.platforms.Get("lab"); !ok || p.Forge != before.Forge {
			t.Errorf("%s: Sync replaced the platform", what)
		}
	}

	c.reg.Put(dashboardGitLab("lab", gl.URL))
	d.put("lab", oldSecrets, "v1")
	if err := c.connectAll(ctx); err != nil {
		t.Fatal(err)
	}
	inUse(t, c, "lab", oldHook)
	alone("after the start")

	// Stored, then connected by the dashboard, which does not know the version.
	d.put("lab", newSecrets, "v2")
	if err := c.Connect(ctx, dashboardGitLab("lab", gl.URL), newSecrets); err != nil {
		t.Fatal(err)
	}
	alone("after the dashboard's Connect")
	inUse(t, c, "lab", newHook)

	// The same secrets were stored again: sealing them anew changes the version.
	d.put("lab", newSecrets, "v3")
	alone("after a new version of the same secrets")
}

func TestSyncTriesAFailedInstanceAgain(t *testing.T) {
	gl := newFakeGitLab(t)
	gl.know(oldReview, 0)
	c, d, logs := syncConnector(t, &config.Config{})
	c.reg.Put(dashboardGitLab("lab", gl.URL))
	d.put("lab", oldSecrets, "v1")
	d.unopened["lab"] = []string{instances.FieldOAuthClientSecret}
	for range 3 {
		mustSync(t, c)
		if msg, ok := d.item("lab"); !ok || !strings.Contains(msg, "the review token doesn't work") {
			t.Fatalf("item = %q, %v", msg, ok)
		}
		// Another pod clears it: the next Sync records it again.
		_ = d.ClearAttention(context.Background(), "lab", "", attInstanceUnreachable)
	}
	if _, ok := c.platforms.Get("lab"); ok {
		t.Error("an instance that failed is connected")
	}
	if hook, _ := c.gitlabHooks.Get("lab"); hook != oldHook {
		t.Errorf("webhook secret = %q; an instance not connected takes its webhooks", hook)
	}
	d.items["lab"] = "an old failure"
	gl.know(oldReview, 11)
	mustSync(t, c)
	inUse(t, c, "lab", oldHook)
	if msg, ok := d.item("lab"); ok {
		t.Errorf("the item is still there: %q", msg)
	}
	out := logs.String()
	if n := strings.Count(out, "level=ERROR"); n != 1 {
		t.Errorf("%d Error lines, want 1:\n%s", n, out)
	}
	if n := strings.Count(out, "level=WARN"); n != 1 {
		t.Errorf("%d warnings about the unopened secret, want 1:\n%s", n, out)
	}
	for _, secret := range []string{oldReview, approveToken, oldHook} {
		if strings.Contains(out, secret) {
			t.Errorf("the logs hold a secret:\n%s", out)
		}
	}
}

// The text of a failure can differ at every try: a reset connection names the
// local port, and an answer can hold the ID of the request. It is one failure
// all the same, and so one Error line.
func TestSyncLogsAFailureOnceWhateverItsText(t *testing.T) {
	for _, tc := range []struct {
		name   string
		limit  time.Duration
		answer func(w http.ResponseWriter, n int64)
	}{
		// The client waits a second before it tries again after a reset. The limit
		// ends one of its waits, and the error is still the reset.
		{"connection reset", 2 * time.Second, func(w http.ResponseWriter, _ int64) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = conn.(*net.TCPConn).SetLinger(0) // closing sends a reset
			_ = conn.Close()
		}},
		{"request ID", connectTimeout, func(w http.ResponseWriter, n int64) {
			http.Error(w, fmt.Sprintf("denied, request %d", n), http.StatusUnauthorized)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setConnectTimeout(t, tc.limit)
			var requests atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				tc.answer(w, requests.Add(1))
			}))
			t.Cleanup(srv.Close)
			c, d, logs := syncConnector(t, &config.Config{})
			c.reg.Put(dashboardGitLab("lab", srv.URL))
			d.put("lab", oldSecrets, "v1")
			errorLines := func(want int) {
				t.Helper()
				if n := strings.Count(logs.String(), "level=ERROR"); n != want {
					t.Errorf("%d Error lines, want %d:\n%s", n, want, logs)
				}
			}
			messages := map[string]bool{}
			for range 3 {
				mustSync(t, c)
				msg, _ := d.item("lab")
				messages[msg] = true
			}
			if len(messages) != 3 {
				t.Fatalf("the messages do not differ, so this test shows nothing: %v", messages)
			}
			errorLines(1)

			// New secrets that fail too are news.
			d.put("lab", newSecrets, "v2")
			mustSync(t, c)
			mustSync(t, c)
			errorLines(2)

			// So is another address.
			c.reg.Put(dashboardGitLab("lab", srv.URL+"/other"))
			mustSync(t, c)
			mustSync(t, c)
			errorLines(3)
		})
	}
}

// The dashboard logs the failure of its own Connect. The next Sync that fails
// is the same failure, and a change after that is not.
func TestSyncAfterTheDashboardsFailedConnect(t *testing.T) {
	gl := newFakeGitLab(t)
	gl.know(newReview, 0)
	c, d, logs := syncConnector(t, &config.Config{})
	lab := dashboardGitLab("lab", gl.URL)
	c.reg.Put(lab)
	d.put("lab", oldSecrets, "v1")
	mustSync(t, c)

	d.put("lab", newSecrets, "v2")
	if err := c.Connect(context.Background(), lab, newSecrets); err == nil {
		t.Fatal("Connect with a token that doesn't work succeeded")
	}
	mustSync(t, c)
	mustSync(t, c)
	if out := logs.String(); strings.Contains(out, "level=ERROR") {
		t.Errorf("the dashboard's failure is logged again:\n%s", out)
	}
	d.put("lab", newSecrets, "v3")
	mustSync(t, c)
	if n := strings.Count(logs.String(), "level=ERROR"); n != 1 {
		t.Errorf("%d Error lines after new secrets that fail, want 1:\n%s", n, logs)
	}
}

// Every Sync asks to clear old items of the instances that work here: another
// pod may have recorded one and stopped, and an earlier clear may have failed.
func TestSyncClearsStaleItems(t *testing.T) {
	gl := newFakeGitLab(t)
	gl.know("glpat-review-example", 11)
	gl.know(newReview, 0)
	c, d, logs := syncConnector(t, gitlabConfig(t, gl.URL))
	d.clearErr = errors.New("the database is away")
	if err := c.connectAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(d.stale) != 0 {
		t.Errorf("asked for %v with no instance of the dashboard", d.stale)
	}

	for _, name := range []string{"lab-a", "lab-b", "changed", "removing"} {
		c.reg.Put(dashboardGitLab(name, gl.URL))
		d.put(name, oldSecrets, "v1")
	}
	mustSync(t, c)
	c.reg.SetRemoving("removing")
	d.put("changed", newSecrets, "v2") // fails, and its old platform stays in use
	c.reg.Put(dashboardGitLab("broken", gl.URL))
	d.put("broken", newSecrets, "v1")
	c.reg.Put(dashboardGitLab("corp", gl.URL)) // the config file's name
	mustSync(t, c)
	mustSync(t, c)
	want := [][]string{{"changed", "lab-a", "lab-b", "removing"}, {"lab-a", "lab-b"}, {"lab-a", "lab-b"}}
	if !slices.EqualFunc(d.stale, want, slices.Equal[[]string]) {
		t.Errorf("asked for %v, want %v", d.stale, want)
	}
	if !strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("no warning for a clear that failed:\n%s", logs)
	}
}

// New secrets that don't work leave the old platform in use, with the new
// webhook secret. When the old ones are stored again, nothing is connected and
// the failure goes.
func TestSyncFailedChangeKeepsThePlatform(t *testing.T) {
	gl := newFakeGitLab(t)
	gl.know(newReview, 0)
	c, d, _ := syncConnector(t, &config.Config{})
	c.reg.Put(dashboardGitLab("lab", gl.URL))
	d.put("lab", oldSecrets, "v1")
	mustSync(t, c)
	before, _ := c.platforms.Get("lab")

	d.put("lab", newSecrets, "v2")
	for range 2 {
		n := gl.count()
		mustSync(t, c)
		if gl.count() == n {
			t.Error("the failed change was not tried again")
		}
		inUse(t, c, "lab", newHook)
		if p, _ := c.platforms.Get("lab"); p.Forge != before.Forge {
			t.Error("the platform in use was replaced")
		}
		if _, ok := d.item("lab"); !ok {
			t.Error("no item for the failure")
		}
	}

	d.put("lab", oldSecrets, "v3")
	n := gl.count()
	mustSync(t, c)
	inUse(t, c, "lab", oldHook)
	if _, ok := d.item("lab"); ok || gl.count() != n {
		t.Errorf("item %v, %d requests; want none of both", ok, gl.count()-n)
	}
}

// An instance that was removed and added again with another address, between
// two Syncs, never runs on the platform of the old address.
func TestSyncNewAddressDropsTheOldPlatform(t *testing.T) {
	old, now := newFakeGitLab(t), newFakeGitLab(t)
	c, d, _ := syncConnector(t, &config.Config{})
	c.reg.Put(dashboardGitLab("lab", old.URL))
	d.put("lab", oldSecrets, "v1")
	mustSync(t, c)
	inUse(t, c, "lab", oldHook)

	now.know(oldReview, 0)
	c.reg.Put(dashboardGitLab("lab", now.URL))
	d.put("lab", oldSecrets, "v2")
	mustSync(t, c)
	if _, ok := c.platforms.Get("lab"); ok {
		t.Error("the platform of the old address is still in use")
	}
	now.know(oldReview, 11)
	mustSync(t, c)
	inUse(t, c, "lab", oldHook)
}

func TestTargetOf(t *testing.T) {
	github := func(change func(*config.GitHubInstance)) instances.Instance {
		gh := &config.GitHubInstance{Name: "x", APIURL: "https://api.example.com", ReviewApp: config.App{AppID: 1}, ApproveApp: &config.App{AppID: 2}}
		change(gh)
		return instances.Instance{Name: "x", Platform: config.PlatformGitHub, GitHub: gh}
	}
	oneBot := dashboardGitLab("x", "https://gitlab.example.com")
	oneBot.GitLab.ApproveWithReviewBot = true
	seen := map[string]int{}
	for i, inst := range []instances.Instance{
		dashboardGitLab("x", "https://gitlab.example.com"),
		dashboardGitLab("x", "https://other.example.com"),
		oneBot,
		github(func(*config.GitHubInstance) {}),
		github(func(g *config.GitHubInstance) { g.APIURL = "https://other.example.com" }),
		github(func(g *config.GitHubInstance) { g.ReviewApp.AppID = 3 }),
		github(func(g *config.GitHubInstance) { g.ApproveApp.AppID = 3 }),
		github(func(g *config.GitHubInstance) { g.ApproveApp = nil }),
		github(func(g *config.GitHubInstance) { g.ApproveApp, g.ApproveWithReviewApp = nil, true }),
	} {
		if targetOf(inst) != targetOf(inst) {
			t.Errorf("the target of instance %d changes", i)
		}
		if j, ok := seen[targetOf(inst)]; ok {
			t.Errorf("instances %d and %d have one target %q", i, j, targetOf(inst))
		}
		seen[targetOf(inst)] = i
	}
}

func TestSyncSkipsAnInstanceBeingRemoved(t *testing.T) {
	gl := newFakeGitLab(t)
	c, d, _ := syncConnector(t, &config.Config{})
	for _, name := range []string{"new", "old"} {
		d.put(name, oldSecrets, "v1")
	}
	c.reg.Put(dashboardGitLab("old", gl.URL))
	mustSync(t, c)
	c.reg.Put(dashboardGitLab("new", gl.URL))
	c.reg.SetRemoving("new")
	c.reg.SetRemoving("old")
	d.put("old", newSecrets, "v2")
	n := gl.count()
	mustSync(t, c)
	notInUse(t, c, "new")
	inUse(t, c, "old", oldHook)
	if gl.count() != n {
		t.Error("an instance being removed was connected")
	}
}

// The instance goes while Sync works on it: Sync connects nothing and records
// nothing, whether Disconnect came already or not.
func TestSyncStopsForAnInstanceThatIsGone(t *testing.T) {
	for _, disconnected := range []bool{false, true} {
		gl := newFakeGitLab(t)
		c, d, logs := syncConnector(t, &config.Config{})
		c.reg.Put(dashboardGitLab("lab", gl.URL))
		d.put("lab", instances.Secrets{}, "v1") // deleted with the instance: it fails
		d.onSecrets = func(string) {
			c.reg.Remove("lab")
			if disconnected {
				c.Disconnect("lab")
			}
		}
		mustSync(t, c)
		notInUse(t, c, "lab")
		if d.sets != 0 || strings.Contains(logs.String(), "level=ERROR") {
			t.Errorf("disconnected %v: %d items recorded, logs:\n%s", disconnected, d.sets, logs)
		}
		mustSync(t, c)
		if len(c.conns) != 0 {
			t.Errorf("disconnected %v: the instance is still remembered", disconnected)
		}
	}
}

// Another pod removed the instance while this one was failing on it. The item
// goes when this pod learns of the removal.
func TestSyncClearsTheItemOfAGoneInstance(t *testing.T) {
	gl := newFakeGitLab(t)
	gl.know(oldReview, 0)
	c, d, _ := syncConnector(t, &config.Config{})
	c.reg.Put(dashboardGitLab("lab", gl.URL))
	d.put("lab", oldSecrets, "v1")
	mustSync(t, c)
	if _, ok := d.item("lab"); !ok {
		t.Fatal("no item for the failure")
	}
	c.reg.Remove("lab")
	mustSync(t, c)
	if msg, ok := d.item("lab"); ok {
		t.Errorf("a deleted instance has an item: %q", msg)
	}
}

// Sync starts with the old token, and the answer is held. What comes after it
// wins.
func TestTheNewerConnectionWins(t *testing.T) {
	for _, tc := range []struct {
		name  string
		known bool // GitLab accepts the old token in the end
		then  func(t *testing.T, c *connector, lab instances.Instance)
		check func(t *testing.T, c *connector)
	}{
		{"Connect", true, connectNew, newInUse},
		{"Connect, and the old token fails", false, connectNew, newInUse},
		{"Disconnect", true, func(_ *testing.T, c *connector, lab instances.Instance) {
			c.reg.Remove(lab.Name)
			c.Disconnect(lab.Name)
		}, func(t *testing.T, c *connector) { notInUse(t, c, "lab") }},
		{"Disconnect, and the old token fails", false, func(_ *testing.T, c *connector, lab instances.Instance) {
			c.reg.Remove(lab.Name)
			c.Disconnect(lab.Name)
		}, func(t *testing.T, c *connector) { notInUse(t, c, "lab") }},
		{"removed and added again", true, func(t *testing.T, c *connector, lab instances.Instance) {
			c.reg.Remove(lab.Name)
			c.Disconnect(lab.Name)
			c.reg.Put(lab)
			connectNew(t, c, lab)
		}, newInUse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gl := newFakeGitLab(t)
			release := gl.hold(oldReview)
			c, d, logs := syncConnector(t, &config.Config{})
			lab := dashboardGitLab("lab", gl.URL)
			c.reg.Put(lab)
			d.put("lab", oldSecrets, "v1")
			done := make(chan error, 1)
			go func() { done <- c.Sync(context.Background()) }()
			receive(t, gl.arrived, "request with the old token")

			tc.then(t, c, lab)
			before, _ := c.platforms.Get("lab")
			if !tc.known {
				gl.know(oldReview, 0)
			}
			release()
			receive(t, done, "end of Sync")
			tc.check(t, c)
			if p, _ := c.platforms.Get("lab"); p.Forge != before.Forge {
				t.Error("the old attempt replaced the platform")
			}
			if d.sets != 0 || strings.Contains(logs.String(), "level=ERROR") {
				t.Errorf("the old attempt recorded %d items, logs:\n%s", d.sets, logs)
			}
		})
	}
}

func connectNew(t *testing.T, c *connector, lab instances.Instance) {
	t.Helper()
	if err := c.Connect(context.Background(), lab, newSecrets); err != nil {
		t.Fatalf("Connect: %v", err)
	}
}

func newInUse(t *testing.T, c *connector) { t.Helper(); inUse(t, c, "lab", newHook) }

// A Connect of the dashboard that was overtaken is no failure: the newer one
// is what counts.
func TestConnectOvertakenReturnsNil(t *testing.T) {
	gl := newFakeGitLab(t)
	release := gl.hold(oldReview)
	c, _, _ := syncConnector(t, &config.Config{})
	lab := dashboardGitLab("lab", gl.URL)
	c.reg.Put(lab)
	done := make(chan error, 1)
	go func() { done <- c.Connect(context.Background(), lab, oldSecrets) }()
	receive(t, gl.arrived, "request with the old token")
	connectNew(t, c, lab)
	gl.know(oldReview, 0)
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("the overtaken Connect = %v, want nil", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Connect did not end")
	}
	newInUse(t, c)
}

// The item of a failure is written outside the lock, so a newer connection can
// clear it before it is there. It must not stay.
func TestSyncLateItemDoesNotStay(t *testing.T) {
	gl := newFakeGitLab(t)
	gl.know(oldReview, 0)
	c, d, _ := syncConnector(t, &config.Config{})
	lab := dashboardGitLab("lab", gl.URL)
	c.reg.Put(lab)
	d.put("lab", oldSecrets, "v1")
	d.onSet = func(string) { connectNew(t, c, lab) }
	mustSync(t, c)
	newInUse(t, c)
	if d.sets != 1 {
		t.Fatalf("%d items recorded, want 1", d.sets)
	}
	if msg, ok := d.item("lab"); ok {
		t.Errorf("a connected instance has an item: %q", msg)
	}
}

func setConnectTimeout(t *testing.T, d time.Duration) {
	old := connectTimeout
	connectTimeout = d
	t.Cleanup(func() { connectTimeout = old })
}

func TestAnInstanceThatHangsHoldsUpNoOther(t *testing.T) {
	gl := newFakeGitLab(t)
	gl.hold(oldReview)
	c, d, logs := syncConnector(t, &config.Config{})
	c.reg.Put(dashboardGitLab("a-hangs", gl.URL))
	d.put("a-hangs", oldSecrets, "v1")
	c.reg.Put(dashboardGitLab("b-works", gl.URL))
	d.put("b-works", newSecrets, "v1")

	// With no limit in sight, b-works is connected while a-hangs still waits.
	setConnectTimeout(t, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.Sync(ctx) }()
	receive(t, gl.arrived, "request of the instance that hangs")
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
		if _, ok := c.platforms.Get("b-works"); ok {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the other instance is not connected")
		}
	}
	// The pod stops: that says nothing about the instance.
	cancel()
	receive(t, done, "end of Sync")
	if d.sets != 0 || strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("a pod that stops recorded %d items, logs:\n%s", d.sets, logs)
	}

	// With the limit, Sync ends and the failure is recorded.
	connectTimeout = 200 * time.Millisecond
	mustSync(t, c)
	if _, ok := d.item("a-hangs"); !ok {
		t.Error("no item for the instance that hangs")
	}
	inUse(t, c, "b-works", newHook)
}

// A reload takes an instance out of the registry while Sync still connects it. Sync
// puts it in use, for it read the registry before, and the next Sync takes it out.
func TestSyncTakesOutAnInstanceThatWentMeanwhile(t *testing.T) {
	gl := newFakeGitLab(t)
	release := gl.hold(oldReview)
	c, d, _ := syncConnector(t, &config.Config{})
	setConnectTimeout(t, time.Hour)
	c.reg.Put(dashboardGitLab("lab", gl.URL))
	d.put("lab", oldSecrets, "v1")

	done := make(chan error, 1)
	go func() { done <- c.Sync(context.Background()) }()
	receive(t, gl.arrived, "request of the instance")
	c.reg.Remove("lab")
	release()
	receive(t, done, "end of Sync")
	inUse(t, c, "lab", oldHook)

	mustSync(t, c)
	notInUse(t, c, "lab")
	if msg, ok := d.item("lab"); ok {
		t.Errorf("the instance that is gone has an item: %q", msg)
	}
}

// A reload can change the registry while Sync runs. This is for the race detector,
// and the Sync after the last change ends with what is there then. The registry has
// no store here, so its Load does nothing: Put and Remove make the changes, under
// the lock that Load takes too.
func TestSyncNextToAReload(t *testing.T) {
	gl := newFakeGitLab(t)
	c, d, _ := syncConnector(t, &config.Config{})
	for _, name := range []string{"comes-and-goes", "stays"} {
		c.reg.Put(dashboardGitLab(name, gl.URL))
		d.put(name, oldSecrets, "v1")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reloads, done := make(chan struct{}, 1), make(chan struct{})
	go func() {
		defer close(done)
		r := newReloader(c.reg, nil, c.log)
		for ctx.Err() == nil {
			c.reg.Remove("comes-and-goes")
			r.run(ctx)
			c.reg.Put(dashboardGitLab("comes-and-goes", gl.URL))
			select {
			case reloads <- struct{}{}:
			default:
			}
		}
		c.reg.Remove("comes-and-goes")
	}()
	conn := newConnecter(c.reg, c, c.log)
	for range 50 {
		receive(t, reloads, "reload")
		conn.run(ctx)
	}
	cancel()
	receive(t, done, "end of the reloads")
	mustSync(t, c)
	inUse(t, c, "stays", oldHook)
	notInUse(t, c, "comes-and-goes")
}

// The caller limits the whole Sync, and the pod goes on after it. An instance
// that was not connected by then failed, and Sync says that it did not end. What
// was connected before stays in use.
func TestSyncCutOffByItsLimit(t *testing.T) {
	gl := newFakeGitLab(t)
	c, d, logs := syncConnector(t, &config.Config{})
	for _, name := range []string{"changed", "same"} {
		c.reg.Put(dashboardGitLab(name, gl.URL))
		d.put(name, oldSecrets, "v1")
	}
	mustSync(t, c)
	before, _ := c.platforms.Get("changed")

	release := gl.hold(newReview)
	setConnectTimeout(t, time.Hour)
	d.put("changed", newSecrets, "v2")
	for range 2 {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		err := c.Sync(ctx)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Sync = %v, want that its time was over", err)
		}
		if _, ok := d.item("changed"); !ok {
			t.Error("no item for the instance that was cut off")
		}
		_ = d.ClearAttention(context.Background(), "changed", "", attInstanceUnreachable)
	}
	if n := strings.Count(logs.String(), "level=ERROR"); n != 1 {
		t.Errorf("%d Error lines, want 1:\n%s", n, logs)
	}
	inUse(t, c, "same", oldHook)
	inUse(t, c, "changed", newHook) // its webhook secret is taken first
	if p, _ := c.platforms.Get("changed"); p.Forge != before.Forge {
		t.Error("the platform in use was replaced")
	}

	release()
	mustSync(t, c)
	if p, _ := c.platforms.Get("changed"); p.Forge == before.Forge {
		t.Error("the next Sync did not connect the instance")
	}
	if msg, ok := d.item("changed"); ok {
		t.Errorf("the item is still there: %q", msg)
	}
}

// Only a failed read of the versions is an error of Sync, and it changes
// nothing that is in use.
func TestSyncVersionsUnreadable(t *testing.T) {
	gl := newFakeGitLab(t)
	c, d, _ := syncConnector(t, &config.Config{})
	c.reg.Put(dashboardGitLab("lab", gl.URL))
	d.put("lab", oldSecrets, "v1")
	mustSync(t, c)
	d.err = errors.New("the database is away")
	if err := c.Sync(context.Background()); !errors.Is(err, d.err) {
		t.Errorf("Sync = %v, want the error of the read", err)
	}
	inUse(t, c, "lab", oldHook)
}

// Without a store there is nothing to follow.
func TestSyncWithoutAStore(t *testing.T) {
	c := newConnector(t, &config.Config{}, nil, nil)
	c.sources, c.catalogs = nil, nil
	mustSync(t, c)
	gl := newFakeGitLab(t)
	if err := c.Connect(context.Background(), dashboardGitLab("lab", gl.URL), oldSecrets); err != nil {
		t.Fatal(err)
	}
	mustSync(t, c) // not in the registry
	if _, ok := c.platforms.Get("lab"); ok {
		t.Error("an instance that is not registered stays in use")
	}
}
