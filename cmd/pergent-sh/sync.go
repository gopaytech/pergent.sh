package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/engine"
	"github.com/gopaytech/pergent.sh/internal/forge/githubforge"
	"github.com/gopaytech/pergent.sh/internal/instances"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// connectTimeout is how long Sync gives each instance to be connected, so one
// that never answers ends too. It is a variable only for the tests.
var connectTimeout = 30 * time.Second

// staleUnreachable is the age from which an "unreachable" item of an instance
// that works here is deleted. A pod that fails on the instance records the item
// again at every Sync, and each reload is followed by one. So the next record
// comes reloadEvery after the last reload ended, plus the time of that next reload
// (reloadReadLimit for each read) and up to connectTimeout for the try. The last
// Sync has ended by then (reloadConnectLimit). That is about 2 minutes, so no item
// of a pod that still runs, still fails and reaches the database gets as old as 3
// minutes.
const staleUnreachable = 3 * time.Minute

// lateItemTimeout is the time a failure gets to be recorded after the limit of
// the whole Sync ended.
const lateItemTimeout = 5 * time.Second

// connection is what the connector remembers of an instance. Every attempt to
// connect takes a number, and only the attempt with the newest number may
// change anything: an old one can end late, with secrets that were replaced.
type connection struct {
	last int64 // the number of the newest attempt

	// connected is set while a platform is in use. version, secrets and target
	// are those that platform was connected with. version is the store's digest
	// of the secrets, "" for none. A nil version is not known: the dashboard
	// connects without one.
	connected bool
	version   *string
	secrets   instances.Secrets
	target    string

	// failure is set while the last attempt that ended had failed, and unopened
	// names the secrets that couldn't be opened then. Sync tries again and
	// again, and each is logged once and not at every try.
	failure  *failure
	unopened string
}

// failure is what a failed attempt tried. Its message is not a part of it: the
// same failure can have another text at every try, with a local port or the ID
// of a request in it.
type failure struct {
	version *string // nil: tried by the dashboard, which doesn't know it
	target  string
}

// sameAs reports whether next is the same failure again: the same secrets on
// the same target. After a failure of the dashboard, which logs its own, the
// next one counts as the same.
func (f *failure) sameAs(next failure) bool {
	return f != nil && f.target == next.target &&
		(f.version == nil || next.version == nil || *f.version == *next.version)
}

// connectorData is what the connector reads and writes in the database.
type connectorData interface {
	InstanceSecretVersions(ctx context.Context) (map[string]string, error)
	Secrets(ctx context.Context, name string) (s instances.Secrets, unopened []string, err error)
	SetAttention(ctx context.Context, instance, project, kind, message string) error
	ClearAttention(ctx context.Context, instance, project, kind string) error
	ClearStaleAttention(ctx context.Context, instances []string, kind string, age time.Duration) error
}

// storedData is the connectorData of the store. The registry opens the
// secrets.
type storedData struct {
	*store.Store
	reg *instances.Registry
}

func (d storedData) Secrets(ctx context.Context, name string) (instances.Secrets, []string, error) {
	return d.reg.Secrets(ctx, name)
}

// db is the connector's data, nil without a store.
func (c *connector) db() connectorData {
	switch {
	case c.data != nil:
		return c.data
	case c.store != nil:
		return storedData{c.store, c.reg}
	}
	return nil
}

// targetOf is everything that connecting reads from inst besides its secrets:
// its platform, its address and who approves.
func targetOf(inst instances.Instance) string {
	switch {
	case inst.GitLab != nil:
		return fmt.Sprintf("%s %q one_bot=%t", config.PlatformGitLab, inst.GitLab.URL, inst.GitLab.ApproveWithReviewBot)
	case inst.GitHub != nil:
		var approveApp int64
		if inst.GitHub.ApproveApp != nil {
			approveApp = inst.GitHub.ApproveApp.AppID
		}
		return fmt.Sprintf("%s %q review_app=%d approver=%s approve_app=%d", config.PlatformGitHub,
			inst.GitHub.APIURL, inst.GitHub.ReviewApp.AppID, inst.GitHub.Approver(), approveApp)
	}
	return ""
}

// begin starts an attempt to connect the instance called name and returns its
// number. The numbers come from one counter for all instances, so they never go
// back, also when an instance is removed and added again.
func (c *connector) begin(name string) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conns == nil {
		c.conns = map[string]*connection{}
	}
	conn := c.conns[name]
	if conn == nil {
		conn = &connection{}
		c.conns[name] = conn
	}
	c.lastAttempt++
	conn.last = c.lastAttempt
	return conn.last
}

// newest is the connection of name while attempt n is its newest one, and nil
// when a newer attempt or a Disconnect came after it. c.mu is held.
func (c *connector) newest(name string, n int64) *connection {
	if conn := c.conns[name]; conn != nil && conn.last == n {
		return conn
	}
	return nil
}

// attempt is attempt n to put inst in use: first its webhook secret, then its
// platform. installed is false when it failed or is not the newest any more.
// version is that of the secrets, nil when the caller doesn't know it.
func (c *connector) attempt(ctx context.Context, n int64, inst instances.Instance, s instances.Secrets, version *string) (installed bool, err error) {
	if !c.takeHook(n, inst, s) {
		return false, nil
	}
	plat, err := c.build(ctx, inst, s)
	if err != nil {
		return false, err
	}
	// A token approver tells the dashboard when its token is about to expire.
	if a, ok := plat.Approver.(*githubforge.Approver); ok && tracksTokenExpiry(inst.GitHub) && c.store != nil {
		a.OnTokenExpiry(engine.TokenExpiryRecorder(c.store, inst.Name, c.log.With("instance", inst.Name)))
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	conn := c.newest(inst.Name, n)
	if conn == nil {
		return false, nil
	}
	c.platforms.Set(inst.Name, plat)
	c.serveDashboard(inst.Name, plat)
	conn.connected, conn.version, conn.secrets, conn.target, conn.failure = true, version, s, targetOf(inst), nil
	return true, nil
}

// takeHook puts the webhook secret of attempt n in use; ok is false when the
// attempt is not the newest any more. An instance's address never changes, so a
// platform in use with another target belongs to an instance of that name that
// was removed: it is taken out here, whether the new one can be reached or not.
func (c *connector) takeHook(n int64, inst instances.Instance, s instances.Secrets) (ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	conn := c.newest(inst.Name, n)
	if conn == nil {
		return false
	}
	if conn.connected && conn.target != targetOf(inst) {
		c.takeOut(inst.Name)
		*conn = connection{last: n}
	}
	c.setHook(inst, s)
	return true
}

// failed notes that attempt n failed, and what it tried. newest is false when it
// is not the newest any more; news is true when this is not the same failure as
// at the last try.
func (c *connector) failed(name string, n int64, f failure) (newest, news bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	conn := c.newest(name, n)
	if conn == nil {
		return false, false
	}
	news = !conn.failure.sameAs(f)
	conn.failure = &f
	return true, news
}

// drop is Disconnect as long as n is still the newest attempt of name. It
// reports whether that attempt had failed.
func (c *connector) drop(name string, n int64) (hadFailed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	conn := c.newest(name, n)
	if conn == nil {
		return false
	}
	c.takeOut(name)
	delete(c.conns, name)
	return conn.failure != nil
}

// takeOut removes everything of name that is in use. c.mu is held.
func (c *connector) takeOut(name string) {
	c.platforms.Delete(name)
	c.gitlabHooks.Delete(name)
	c.githubHooks.Delete(name)
	if c.sources != nil {
		c.sources.Delete(name)
	}
	if c.catalogs != nil {
		c.catalogs.Delete(name)
	}
}

// Sync makes the instances of the dashboard that are in use in this process
// those in the registry, with the secrets that are stored now: the dashboard of
// another pod may have changed them. A connected instance with nothing new is left
// alone, one that failed is tried again, and one being removed stays as it is, for
// the engine still needs its platform. The config file's instances are never
// touched.
//
// The caller loads the registry first, and never runs two Syncs at the same time.
// The registry may be loaded again while Sync runs. Sync can miss that change, so
// the caller runs it once more after every load.
//
// An instance that can't be connected is logged and recorded as an "unreachable"
// item, at every Sync, and the old items of those that work are deleted. The
// caller can limit the time of ctx: an instance not connected by then failed, and
// what is in use stays. Only that and a failed read of the versions are errors.
func (c *connector) Sync(ctx context.Context) error {
	// Read before the registry: an instance that is added meanwhile is then
	// never taken for one that is gone.
	known := c.attempts()
	all := c.reg.All()
	registered, fromConfig := map[string]bool{}, map[string]bool{}
	for _, inst := range all {
		registered[inst.Name] = true
		if inst.Source == instances.SourceConfig {
			fromConfig[inst.Name] = true
		}
	}
	for name, n := range known {
		if !registered[name] {
			c.forget(ctx, name, n)
		}
	}

	db := c.db()
	if db == nil {
		return nil
	}
	// The versions are read before the secrets. If the secrets change in
	// between, the old version is noted with the new secrets, and the next Sync
	// only looks at them once more.
	versions, err := db.InstanceSecretVersions(ctx)
	if err != nil {
		return fmt.Errorf("read the versions of the instances' secrets: %w", err)
	}
	var wg sync.WaitGroup
	for _, inst := range all {
		if inst.Source != instances.SourceDashboard || fromConfig[inst.Name] || inst.Removing ||
			c.unchanged(inst, versions[inst.Name]) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.connectFromDashboard(ctx, inst.Name, versions[inst.Name])
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		if stopping(ctx) {
			return nil // the next pod does the rest
		}
		return fmt.Errorf("the time was over before every instance was done: %w", err)
	}
	c.clearStale(ctx, db, all, fromConfig)
	return nil
}

// stopping reports whether ctx ended because the pod stops, and not because its
// time was over.
func stopping(ctx context.Context) bool { return errors.Is(ctx.Err(), context.Canceled) }

// clearStale deletes the old "unreachable" items of the instances of the
// dashboard among all that work here. Connecting clears the item, but another
// pod can record it again before it stops, the dashboard can record it late, and
// the clear itself can fail.
func (c *connector) clearStale(ctx context.Context, db connectorData, all []instances.Instance, fromConfig map[string]bool) {
	var names []string
	for _, inst := range all {
		if inst.Source == instances.SourceDashboard && !fromConfig[inst.Name] && c.wanted(inst.Name) && c.working(inst.Name) {
			names = append(names, inst.Name)
		}
	}
	if len(names) == 0 {
		return
	}
	if err := db.ClearStaleAttention(ctx, names, attInstanceUnreachable, staleUnreachable); err != nil {
		c.log.Warn("couldn't clear the old unreachable instance items", "error", err.Error())
	}
}

// attempts is the number of the newest attempt of every instance known here.
func (c *connector) attempts() map[string]int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]int64, len(c.conns))
	for name, conn := range c.conns {
		out[name] = conn.last
	}
	return out
}

// unchanged reports whether inst is connected with the secrets of version and
// nothing failed since.
func (c *connector) unchanged(inst instances.Instance, version string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	conn := c.conns[inst.Name]
	return conn != nil && conn.connected && conn.failure == nil && conn.target == targetOf(inst) &&
		conn.version != nil && *conn.version == version
}

// connectFromDashboard connects one instance of the dashboard with its stored
// secrets, recording a failure instead of returning it. version is that of the
// secrets, read before them.
func (c *connector) connectFromDashboard(ctx context.Context, name string, version string) {
	n := c.begin(name)
	// The secrets and the instance are read after the number was taken, so an
	// attempt with a newer number never has older ones. The instance may be gone
	// since Sync read the registry.
	inst, ok := c.reg.Get(name)
	if !ok {
		c.forget(ctx, name, n)
		return
	}
	if inst.Removing {
		return
	}

	connectCtx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	s, unopened, err := c.db().Secrets(connectCtx, name)
	installed := false
	if err == nil {
		if c.newlyUnopened(name, n, unopened) {
			c.log.Warn("secrets of an instance couldn't be opened with PERGENT_SH_SECRET_KEY; they count as not set",
				"instance", name, "fields", unopened)
		}
		if same, hadFailed := c.keep(n, inst, s, version); same {
			if hadFailed {
				c.clearUnreachable(ctx, name)
			}
			return
		}
		installed, err = c.attempt(connectCtx, n, inst, s, &version)
	}
	if installed {
		c.clearUnreachable(ctx, name)
	}
	// A pod that stops says nothing about the instance. After the limit of the
	// whole Sync the pod goes on without the instance, which is a failure.
	if err == nil || stopping(ctx) {
		return
	}
	msg := redactSecrets(err.Error(), s)
	newest, news := c.failed(name, n, failure{&version, targetOf(inst)})
	if !newest || !c.wanted(name) {
		return
	}
	logf := c.log.Debug
	if news {
		logf = c.log.Error
	}
	logf("couldn't connect an instance added in the dashboard; pergent.sh tries again",
		"instance", name, "error", msg)
	if ctx.Err() != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), lateItemTimeout)
		defer cancel()
	}
	// Recorded at every try: another pod may have cleared the item.
	if err := c.db().SetAttention(ctx, name, "", attInstanceUnreachable, msg); err != nil {
		c.log.Warn("couldn't record that an instance is unreachable", "instance", name, "error", redactSecrets(err.Error(), s))
	}
	// The write is outside the lock. If the instance was connected or removed
	// meanwhile, its item was cleared before this one came. clearStale would
	// delete that of a connected instance only minutes later, and that of a
	// removed one never.
	if !c.failing(name) || !c.wanted(name) {
		c.clearUnreachable(ctx, name)
	}
}

// newlyUnopened notes the secrets that attempt n couldn't open and reports
// whether to warn about them: there are some, and they are not those of the
// last try.
func (c *connector) newlyUnopened(name string, n int64, fields []string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	conn := c.newest(name, n)
	if conn == nil {
		return false
	}
	joined := strings.Join(fields, " ")
	news := joined != "" && joined != conn.unopened
	conn.unopened = joined
	return news
}

// keep notes the version when inst is already connected with the secrets s, for
// the same secret sealed again has another version; same is then true and there
// is nothing to connect. The webhook secret is set again and a failure
// forgotten, for a change that failed may have come in between; hadFailed
// reports one. An attempt that is not the newest any more has nothing to connect
// either.
func (c *connector) keep(n int64, inst instances.Instance, s instances.Secrets, version string) (same, hadFailed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	conn := c.newest(inst.Name, n)
	if conn == nil {
		return true, false
	}
	if !conn.connected || conn.secrets != s || conn.target != targetOf(inst) {
		return false, false
	}
	hadFailed = conn.failure != nil
	c.setHook(inst, s)
	conn.version, conn.failure = &version, nil
	return true, hadFailed
}

// failing reports whether the last attempt of name that ended failed.
func (c *connector) failing(name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	conn := c.conns[name]
	return conn != nil && conn.failure != nil
}

// working reports whether name is connected and its last attempt did not fail.
func (c *connector) working(name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	conn := c.conns[name]
	return conn != nil && conn.connected && conn.failure == nil
}

// wanted reports whether the instance called name is still there and not being
// removed.
func (c *connector) wanted(name string) bool {
	inst, ok := c.reg.Get(name)
	return ok && !inst.Removing
}

// forget drops an instance that is not in the registry any more, unless a newer
// attempt than n came. The removal deleted its item, but a failure here may have
// recorded it again after that.
func (c *connector) forget(ctx context.Context, name string, n int64) {
	if c.drop(name, n) {
		c.clearUnreachable(ctx, name)
	}
}

// clearUnreachable clears the instance's "unreachable" item.
func (c *connector) clearUnreachable(ctx context.Context, name string) {
	db := c.db()
	if db == nil {
		return
	}
	if err := db.ClearAttention(ctx, name, "", attInstanceUnreachable); err != nil {
		c.log.Warn("couldn't clear the unreachable instance item", "instance", name, "error", err.Error())
	}
}
