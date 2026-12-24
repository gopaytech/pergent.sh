package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/gopaytech/pergent/render"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/forge"
	"github.com/gopaytech/pergent.sh/internal/inputs"
	"github.com/gopaytech/pergent.sh/internal/settings"
	"github.com/gopaytech/pergent.sh/internal/store"
)

const (
	// availablePerPage is the most repositories one page of the picker
	// holds; maxAvailablePage the highest page asked for.
	availablePerPage = 50
	maxAvailablePage = 10000
	// listLimit is the most repositories read from a review bot or App that
	// can't search and page on the platform (GitHub), for the picker.
	listLimit = 5000
	// AvailableBudget bounds the whole GET /api/repositories/available, so
	// that even a truncated answer is written well before the server's 60 s
	// WriteTimeout and the 60 s proxy timeout in front of it.
	AvailableBudget = 45 * time.Second
	// listBudget bounds the bot's listing for the picker, within
	// AvailableBudget; each request of it has platformTimeout. What was read
	// when it runs out is used.
	listBudget = 20 * time.Second
	// maxSearch is the longest picker search.
	maxSearch = 100
	// catalogTTL is how long the review side's list is kept.
	catalogTTL = 5 * time.Minute
	// maxWriteBody bounds a write's body.
	maxWriteBody = 64 << 10

	minJobTimeout = time.Minute
	maxJobTimeout = 2 * time.Hour

	msgBadPage        = "page must be a whole number from 1 to 10000"
	msgListFailed     = "could not list the repositories on the platform, please try again"
	msgConfigManaged  = "this repository is managed by the config file; change it there"
	msgAlreadyOn      = "this repository is switched on already"
	msgBadEnabled     = `the body must be {"enabled": true or false}`
	msgGraphsOff      = "this install keeps no code graphs (the chart's graphs.enabled is off)"
	msgPaused         = "the repository is paused"
	msgWriteFailed    = "could not save the change, please try again"
	msgUserLookup     = "could not look the user up on the platform, please try again"
	msgBadProjectBody = `the body must be {"project": "<path>"}`
	msgBadSettings    = "the body must be a JSON object of settings: approve, reviewDrafts, inlineFindings, commandsAuthorAndMaintainersOnly, incrementalReviews, learnFromDismissals, quietReviews, checkDeleted, commentLayout, ciJobs, linkedReposEnabled, linkedRepos, failureStatus, blockingStatus, skills, jobTimeoutSeconds, maxTurns, jobMemory, rerunLimitPerMR, rerunLimitPerRepo, trustedAuthorsOnly, trustedAuthors, monthlyTokenQuota, ruleSets, builtInRules, runBackend"
	msgNameInstance   = `name the instance: {"instance": "<name>", "project": "<path>"}`
	msgNeedsAdminCaps = "only admins can change its re-run caps"
	msgNeedsRole      = "only maintainers of this repository and admins can change its settings"
	msgNeedsRoleScan  = "only maintainers of this repository and admins can scan it"
)

var (
	minJobMemory = resource.MustParse("256Mi")
	maxJobMemory = resource.MustParse("32Gi")
)

// writeRoutes adds the write API to mux: every route behind a session
// (Auth.Require checks X-CSRF-Token); switching on, pausing, resuming and
// removing and the picker are team routes (teamRoute: admins, and the
// maintainers of an owner team where an instance lets teams onboard; each
// handler gates its non-admins), a repository's settings are for its maintainers and admins (403
// otherwise).
func (d *Dashboard) writeRoutes(mux *http.ServeMux) {
	d.teamRoute(mux, "GET /api/repositories/available", d.available)
	d.adminRoute(mux, "GET /api/admin/linkable", d.linkable)
	d.teamRoute(mux, "POST /api/repositories", d.switchOn)
	d.teamRoute(mux, "PUT /api/admin/repositories/{instance}/{rest...}", d.setEnabled)
	d.teamRoute(mux, "DELETE /api/repositories/{instance}/{rest...}", d.removeRepo)
	mux.Handle("PUT /api/repositories/{instance}/{rest...}", d.Auth.Require(http.HandlerFunc(d.repositoryPut)))
	mux.Handle("POST /api/repositories/{instance}/{rest...}", d.Auth.Require(http.HandlerFunc(d.repositoryPost)))
	// The instance alone is 404, not a redirect to the {rest...} routes.
	none := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { notFound(w) })
	for _, method := range []string{"DELETE", "PUT", "POST"} {
		mux.Handle(method+" /api/repositories/{instance}", d.Auth.Require(none))
	}
	mux.Handle("PUT /api/admin/repositories/{instance}", d.Auth.Require(none))
}

// --- GET /api/repositories/available ---

func (d *Dashboard) available(w http.ResponseWriter, r *http.Request) {
	instance := r.URL.Query().Get("instance")
	if instance == "" {
		writeError(w, http.StatusBadRequest, msgNameInstance)
		return
	}
	if !session(r).Admin {
		// The picker lists every repository with its state and owner; a
		// maintainer of any team sees it, the owner check is at onboarding.
		if !d.maintainerGate(w, r, instance) {
			return
		}
	}
	d.listAvailable(w, r, instance)
}

// errOutOfBudget is the cause of a picker listing cut short by its budget
// or the request's (AvailableBudget), not by the request going away.
var errOutOfBudget = errors.New("the listing ran out of time")

// withinBudget runs a listing under d.listBudget and whatever is left of
// ctx's budget. When it stops early after something was read (a budget ran
// out, or a page failed) while the request is still there, what was read is
// the answer, truncated, and the failure is logged; an error with nothing
// read is an error.
func (d *Dashboard) withinBudget(ctx context.Context, side string, list func(ctx context.Context) ([]string, bool, error)) ([]string, bool, error) {
	bctx, cancel := context.WithTimeoutCause(ctx, d.listBudget, errOutOfBudget)
	defer cancel()
	repos, truncated, err := list(bctx)
	if err != nil {
		if len(repos) > 0 && (bctx.Err() == nil || errors.Is(context.Cause(bctx), errOutOfBudget)) {
			d.Log.Warn("dashboard: a picker listing stopped early; showing what was read",
				"side", side, "read", len(repos), "error", err.Error())
			return repos, true, nil
		}
		return nil, false, err
	}
	return repos, truncated, nil
}

// catalogCache keeps each instance's review-side lists, by search (and by
// page, on a platform that pages), for catalogTTL, and the listings in
// progress, so requests share one.
type catalogCache struct {
	mu      sync.Mutex
	entries map[string]catalogEntry
	flights map[string]*catalogFlight
}

// catalogEntry is what one listing read. hasMore is a page's: the platform
// has a later one. truncated is a whole list's: it was cut short.
type catalogEntry struct {
	repos     []string
	hasMore   bool
	truncated bool
	at        time.Time
}

type catalogFlight struct {
	done chan struct{}
	res  catalogEntry
	err  error
}

// cached returns the listing kept under key if it is younger than 5 minutes,
// the one being made, or a new one from fetch, made within the request's
// budget but not cut short by the request that started it going away
// (others may wait for it). Failures aren't kept.
func (d *Dashboard) cached(ctx context.Context, key string, fetch func(ctx context.Context) (catalogEntry, error)) (catalogEntry, error) {
	c := d.catalog
	c.mu.Lock()
	now := d.now()
	if e, ok := c.entries[key]; ok && now.Sub(e.at) < catalogTTL && !now.Before(e.at) {
		c.mu.Unlock()
		return e, nil
	}
	if f, ok := c.flights[key]; ok {
		c.mu.Unlock()
		select {
		case <-f.done:
			return f.res, f.err
		case <-ctx.Done():
			return catalogEntry{}, ctx.Err()
		}
	}
	f := &catalogFlight{done: make(chan struct{})}
	c.flights[key] = f
	c.mu.Unlock()

	f.res, f.err = fetch(context.WithoutCancel(ctx))

	c.mu.Lock()
	delete(c.flights, key)
	if f.err == nil {
		now := d.now()
		for k, e := range c.entries {
			if now.Sub(e.at) >= catalogTTL {
				delete(c.entries, k)
			}
		}
		f.res.at = now
		c.entries[key] = f.res
	}
	c.mu.Unlock()
	close(f.done)
	return f.res, f.err
}

// catalogRepos returns the repositories holding search that the review bot
// or App of instance reaches, read whole (up to d.listLimit) within the
// listing budget; see cached.
func (d *Dashboard) catalogRepos(ctx context.Context, instance, search string) ([]string, bool, error) {
	cat, ok := d.catalogs.Get(instance)
	if !ok || cat == nil {
		return nil, false, errors.New("no repository list for the instance")
	}
	res, err := d.cached(ctx, "list\x00"+instance+"\x00"+strings.ToLower(search), func(ctx context.Context) (catalogEntry, error) {
		repos, truncated, err := d.withinBudget(ctx, "review", func(ctx context.Context) ([]string, bool, error) {
			return cat.ReachableRepos(ctx, search, d.listLimit)
		})
		return catalogEntry{repos: repos, truncated: truncated}, err
	})
	return res.repos, res.truncated, err
}

// catalogPage returns the page (1-based) of availablePerPage repositories
// holding search that the review bot of instance reaches, asked of the
// platform alone, and whether it has a later page; see cached. An error
// leaves nothing read to show: a page is all or nothing.
func (d *Dashboard) catalogPage(ctx context.Context, cat PagedRepoCatalog, instance, search string, page int) ([]string, bool, error) {
	key := "page\x00" + instance + "\x00" + strings.ToLower(search) + "\x00" + strconv.Itoa(page)
	res, err := d.cached(ctx, key, func(ctx context.Context) (catalogEntry, error) {
		ctx, cancel := context.WithTimeoutCause(ctx, d.listBudget, errOutOfBudget)
		defer cancel()
		repos, hasMore, err := cat.ReachablePage(ctx, search, page, availablePerPage)
		return catalogEntry{repos: repos, hasMore: hasMore}, err
	})
	return res.repos, res.hasMore, err
}

// --- POST /api/repositories ---

func (d *Dashboard) switchOn(w http.ResponseWriter, r *http.Request) {
	ctx, se := r.Context(), session(r)
	var body struct {
		Project  string `json:"project"`
		Instance string `json:"instance"`
		// OwnerTeam, when set, is the team made the repository's owner in
		// the same transaction.
		OwnerTeam *int64 `json:"ownerTeam"`
		// The review setup saved with the row, each as the Settings tab
		// takes it; one left out is left as it is.
		Skills       json.RawMessage `json:"skills"`
		RuleSets     json.RawMessage `json:"ruleSets"`
		BuiltInRules json.RawMessage `json:"builtInRules"`
	}
	if err := decodeStrict(r, &body); err != nil || strings.TrimSpace(body.Project) == "" || len(body.Project) > 1024 {
		writeError(w, http.StatusBadRequest, msgBadProjectBody)
		return
	}
	instance := body.Instance
	if instance == "" {
		writeError(w, http.StatusBadRequest, msgNameInstance)
		return
	}
	var ownerName string // a maintainer's chosen team
	if !se.Admin {
		if !d.maintainerGate(w, r, instance) {
			return
		}
		if body.OwnerTeam == nil {
			writeError(w, http.StatusBadRequest, msgNoTeam)
			return
		}
		teams, err := d.maintainedTeams(ctx, se)
		if err != nil {
			d.failed(w, r, "reading the teams", err)
			return
		}
		i := slices.IndexFunc(teams, func(t store.Team) bool { return t.ID == *body.OwnerTeam })
		if i < 0 {
			writeError(w, http.StatusForbidden, msgNotOwnerMaintainer)
			return
		}
		ownerName = teams[i].Name
	}
	if !d.knownInstance(instance) {
		notFound(w)
		return
	}
	if body.OwnerTeam != nil && se.Admin {
		// Before the platform is asked: a team that isn't there is the
		// client's mistake, whatever the bot reaches.
		_, found, err := d.Store.Team(ctx, *body.OwnerTeam)
		if err != nil {
			d.failed(w, r, "reading the team", err)
			return
		}
		if !found {
			writeError(w, http.StatusBadRequest, msgNoTeam)
			return
		}
	}
	// The setup is checked as the Settings tab checks it, before the
	// platform is asked: a bad name refuses the whole Switch on.
	edit, setupKeys, msg := parseSwitchOnSetup(body.Skills, body.RuleSets, body.BuiltInRules)
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	if slices.Contains(setupKeys, "skills") {
		var probe store.DashboardRepo
		edit(&probe)
		msg, err := d.checkSkillBudget(r, &store.RepoRef{Instance: instance, Project: body.Project}, probe.Skills)
		if err != nil {
			d.failed(w, r, "checking the skill budget", err)
			return
		}
		if msg != "" {
			writeError(w, http.StatusBadRequest, msg)
			return
		}
	}

	// The client's word isn't taken: the review bot or App must reach the
	// repository now. This comes before anything about whether it is on, so a
	// repository it can't reach is 404 the same way, after the same calls,
	// on or off.
	name, ok, err := d.switchOnAvailable(ctx, instance, body.Project)
	if err != nil {
		d.Log.Warn("dashboard: checking a repository to switch on failed",
			"instance", instance, "user", se.Username, "error", err.Error())
		writeError(w, http.StatusBadGateway, msgListFailed)
		return
	}
	if !ok {
		notFound(w)
		return
	}
	if d.Repos.InConfig(instance, name) {
		writeError(w, http.StatusConflict, msgConfigManaged)
		return
	}
	row := store.DashboardRepo{Instance: instance, Project: name, CreatedBy: se.Username}
	if edit != nil {
		edit(&row)
	}
	// A library skill or rule set removed since the checks is the save's
	// error: the same 400 as the Settings tab's, and nothing is on.
	setupMissing := func(err error) bool {
		if msg, ok := skillMissing(err); ok {
			writeError(w, http.StatusBadRequest, msg)
			return true
		}
		if msg, ok := ruleSetMissing(err); ok {
			writeError(w, http.StatusBadRequest, msg)
			return true
		}
		return false
	}
	var created, resumed bool
	var owned *store.SwitchOnResult
	inherit := false
	if !se.Admin {
		// A maintainer never resumes or takes over: a row, on or paused, is
		// for Claim. Every check comes before the write.
		if _, found, err := d.Store.AnyDashboardRepo(ctx, instance, name); err != nil {
			d.failed(w, r, "reading the repository", err)
			return
		} else if found {
			writeError(w, http.StatusConflict, msgUseClaim)
			return
		}
		byPath, instanceOwner, err := d.Store.InstanceOwners(ctx, instance)
		if err != nil {
			d.failed(w, r, "reading the owners", err)
			return
		}
		// A stale tick of its own beats the instance's owner: another
		// team's repository is not taken over.
		if own := byPath[strings.ToLower(name)]; own != "" && !strings.EqualFold(own, ownerName) {
			writeError(w, http.StatusForbidden, "owned by "+own)
			return
		}
		// A tick of its own for the chosen team settles it: the instance's
		// owner is not asked, and SwitchOnOwned keeps the tick.
		ownTick := strings.EqualFold(byPath[strings.ToLower(name)], ownerName)
		if instanceOwner != "" && !ownTick {
			// Team names are unique ignoring case.
			if !strings.EqualFold(instanceOwner, ownerName) {
				writeError(w, http.StatusForbidden, "owned by "+instanceOwner)
				return
			}
			// The instance's owner is already the repository's: no tick of
			// its own, so it inherits.
			inherit = true
		}
	}
	if inherit {
		var err error
		if created, err = d.Store.InsertDashboardRepo(ctx, row); err != nil {
			if setupMissing(err) {
				return
			}
			d.Log.Error("dashboard: switching a repository on failed", "instance", instance, "project", name,
				"error", err.Error())
			writeError(w, http.StatusInternalServerError, msgWriteFailed)
			return
		}
	} else if body.OwnerTeam != nil {
		// Switched on (or resumed) and owned in one transaction: a refused
		// owner leaves a paused repository paused.
		res, err := d.Store.SwitchOnOwned(ctx, row, *body.OwnerTeam, edit)
		if setupMissing(err) {
			return
		}
		var taken *store.OwnerTakenError
		switch {
		case errors.As(err, &taken):
			writeError(w, http.StatusConflict, taken.Error())
			return
		case errors.Is(err, store.ErrUnknownTeam):
			// Removed since it was checked.
			writeError(w, http.StatusBadRequest, msgNoTeam)
			return
		case err != nil:
			d.Log.Error("dashboard: switching a repository on with its owner team failed", "instance", instance,
				"project", name, "team", *body.OwnerTeam, "error", err.Error())
			writeError(w, http.StatusInternalServerError, msgWriteFailed)
			return
		}
		created, resumed, owned = res.Created, res.Resumed, &res
	} else {
		var err error
		if created, err = d.Store.InsertDashboardRepo(ctx, row); err != nil {
			if setupMissing(err) {
				return
			}
			d.Log.Error("dashboard: switching a repository on failed", "instance", instance, "project", name,
				"error", err.Error())
			writeError(w, http.StatusInternalServerError, msgWriteFailed)
			return
		}
		if !created {
			// A paused repository is resumed, with its settings; the setup
			// sent replaces its own, in the same transaction.
			if _, resumed, err = d.Store.ResumeDashboardRepo(ctx, instance, name, edit); err != nil {
				if setupMissing(err) {
					return
				}
				d.Log.Error("dashboard: resuming a repository failed", "instance", instance, "project", name,
					"error", err.Error())
				writeError(w, http.StatusInternalServerError, msgWriteFailed)
				return
			}
		}
	}
	if !created && !resumed {
		writeError(w, http.StatusConflict, msgAlreadyOn)
		return
	}
	status := http.StatusCreated
	// The audit entry names the setup sent, by key, as a settings change
	// does.
	detail := ""
	if len(setupKeys) > 0 {
		detail = "setup: " + strings.Join(setupKeys, ", ")
	}
	if resumed {
		status = http.StatusOK
		d.Log.Info("dashboard: repository resumed", "instance", instance, "project", name, "by", se.Username)
		d.audit(ctx, se, "repository_resumed", instance, name, detail)
	} else {
		d.Log.Info("dashboard: repository switched on", "instance", instance, "project", name, "by", se.Username)
		d.audit(ctx, se, "repository_on", instance, name, detail)
	}
	if len(setupKeys) > 0 {
		d.inputs.invalidate()
		if slices.Contains(setupKeys, "skills") {
			d.recheck(instance, name)
		}
	}
	if owned != nil {
		// As a change on the team page: the entries, then the owner tick.
		if !sameEntries(owned.Before.Repos, owned.After.Repos) {
			d.Log.Info("dashboard: team changed", "team", owned.After.Name, "changed", "repos", "by", se.Username)
			d.audit(ctx, se, "team_updated", instance, name, owned.After.Name+": repos")
		}
		d.auditOwners(ctx, se, owned.Before, owned.After)
		d.inputs.invalidate() // a resumed repository may have a new owner
	}
	d.reconcileSoon(instance, name)
	repo, ok, err := d.Repos.Get(ctx, instance, name)
	if err == nil && !ok {
		err = errors.New("the repository switched on isn't there")
	}
	if err != nil {
		d.failed(w, r, "loading a repository", err)
		return
	}
	if !se.Admin {
		// The session was read before the owner tick: the new owner's
		// maintainer sees and runs the repository it just onboarded.
		k := repoKey(instance, name)
		visible, roles := maps.Clone(se.Visible), maps.Clone(se.Roles)
		if visible == nil {
			visible = map[RepoKey]int64{}
		}
		if roles == nil {
			roles = map[RepoKey]Role{}
		}
		if _, ok := visible[k]; !ok {
			visible[k] = 0
		}
		roles[k] = max(roles[k], RoleMaintainer)
		se.Visible, se.Roles = visible, roles
	}
	view, err := d.detailView(ctx, se, repo)
	if err != nil {
		d.failed(w, r, "loading a repository", err)
		return
	}
	writeJSON(w, status, view)
}

// switchOnAvailable checks that the review bot or App of instance reaches
// project, and returns the name to switch it on under: as the platform
// spells it when it says (GitLab, whatever case the client sent), otherwise as
// given (trimmed). An admin has no platform account to ask, so the bot's access
// is the only check.
func (d *Dashboard) switchOnAvailable(ctx context.Context, instance, project string) (string, bool, error) {
	project = strings.TrimSpace(project)
	cat, ok := d.catalogs.Get(instance)
	if !ok || cat == nil {
		return "", false, errors.New("no repository list for the instance")
	}
	if sp, ok := cat.(SpellingRepoCatalog); ok {
		name, reached, err := sp.ReachableName(ctx, project)
		if err != nil || !reached {
			return "", false, err
		}
		return name, true, nil
	}
	reached, err := cat.CanReach(ctx, project)
	if err != nil || !reached {
		return "", false, err
	}
	return project, true, nil
}

// parseSwitchOnSetup reads the review setup a Switch on may send: skills,
// rule sets and built-in rules, each checked as the Settings tab checks it
// (null is the default). A field left out (empty raw) is not a key and is
// left as it is. It returns the edit, nil when nothing was sent, and the
// keys sent, sorted, or the message of a 400.
func parseSwitchOnSetup(skills, ruleSets, builtInRules json.RawMessage) (edit func(*store.DashboardRepo), keys []string, msg string) {
	var edits []func(*store.DashboardRepo)
	for _, f := range []struct {
		key   string
		raw   json.RawMessage
		parse func(json.RawMessage, bool) (func(*store.DashboardRepo), string)
	}{
		{"builtInRules", builtInRules, builtInRulesSetting},
		{"ruleSets", ruleSets, ruleSetsSetting},
		{"skills", skills, switchOnSkillsSetting},
	} {
		if len(f.raw) == 0 {
			continue
		}
		e, msg := f.parse(f.raw, string(bytes.TrimSpace(f.raw)) == "null")
		if msg != "" {
			return nil, nil, msg
		}
		edits = append(edits, e)
		keys = append(keys, f.key)
	}
	if len(edits) == 0 {
		return nil, nil, ""
	}
	sort.Strings(keys)
	return func(row *store.DashboardRepo) {
		for _, e := range edits {
			e(row)
		}
	}, keys, ""
}

// decodeStrict reads one JSON value of at most maxWriteBody bytes into v;
// unknown fields and anything after the value are errors.
func decodeStrict(r *http.Request, v any) error { return decodeStrictLimit(r, v, maxWriteBody) }

// decodeStrictLimit is decodeStrict for a body of at most limit bytes.
func decodeStrictLimit(r *http.Request, v any, limit int64) error {
	data, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return err
	}
	if int64(len(data)) > limit {
		return errors.New("body too large")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("more than one JSON value")
	}
	return nil
}

// --- the writes to one repository ---

// target returns the repository the request's {instance}/{rest...} names
// once suffix is cut from rest: switched on or paused, seen by the session (404
// otherwise, as for one that doesn't exist), on which the session's role is
// need or above (403) and not managed by config (409).
func (d *Dashboard) target(w http.ResponseWriter, r *http.Request, suffix string, need Role) (settings.Effective, bool) {
	return d.targetRepo(w, r, suffix, need, false, msgNeedsRole)
}

// targetAny is target without the 409 for a repository managed by config: a
// review's buttons work on every repository switched on, wherever it is set
// up.
func (d *Dashboard) targetAny(w http.ResponseWriter, r *http.Request, suffix string, need Role) (settings.Effective, bool) {
	return d.targetRepo(w, r, suffix, need, true, msgNeedsRoleReview)
}

// targetRepo is target and targetAny: denied is the 403's message.
func (d *Dashboard) targetRepo(w http.ResponseWriter, r *http.Request, suffix string, need Role, allowConfig bool, denied string) (settings.Effective, bool) {
	ctx, se := r.Context(), session(r)
	instance := r.PathValue("instance")
	project, ok := strings.CutSuffix(r.PathValue("rest"), suffix)
	if !ok || project == "" {
		notFound(w)
		return settings.Effective{}, false
	}
	repos, err := d.visibleRepos(ctx, se)
	if err != nil {
		d.failed(w, r, "listing repositories", err)
		return settings.Effective{}, false
	}
	for _, repo := range repos {
		if repo.Instance != instance || !strings.EqualFold(repo.Project, project) {
			continue
		}
		if se.Role(repo.Instance, repo.Project) < need {
			writeError(w, http.StatusForbidden, denied)
			return settings.Effective{}, false
		}
		if repo.Source == settings.SourceConfig && !allowConfig {
			writeError(w, http.StatusConflict, msgConfigManaged)
			return settings.Effective{}, false
		}
		return repo, true
	}
	notFound(w)
	return settings.Effective{}, false
}

// --- PUT /api/admin/repositories/{instance}/{project...} ---

// setEnabled pauses ({"enabled": false}) or resumes ({"enabled": true}) a
// repository of the dashboard: its row and settings stay either way, and
// reconcile takes its webhook and deploy token off the platform or sets them
// up again. The state it is in already changes nothing (no audit entry, no
// reconcile). A resume while its instance is being removed is 409.
func (d *Dashboard) setEnabled(w http.ResponseWriter, r *http.Request) {
	ctx, se := r.Context(), session(r)
	need := RoleAdmin
	if !se.Admin {
		// Pause works with the switch off: only the gate without it.
		if !d.maintainerGateAnySwitch(w, r, r.PathValue("instance")) {
			return
		}
		need = RoleViewer
	}
	repo, ok := d.target(w, r, "", need)
	if !ok {
		return
	}
	if !se.Admin && !d.requireOwnerMaintainer(w, r, repo) {
		return
	}
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeStrict(r, &body); err != nil || body.Enabled == nil {
		writeError(w, http.StatusBadRequest, msgBadEnabled)
		return
	}
	if !se.Admin && *body.Enabled && !d.teamsMayOnboard(repo.Instance) {
		writeError(w, http.StatusForbidden, msgTeamsMayNotOnboard)
		return
	}
	enabled := *body.Enabled
	if inst, ok := d.registry.Get(repo.Instance); enabled && (!ok || inst.Removing) {
		writeError(w, http.StatusConflict, msgInstanceRemoving)
		return
	}
	found, changed, err := d.Store.SetDashboardRepoEnabled(ctx, repo.Instance, repo.Project, enabled)
	if err != nil {
		d.Log.Error("dashboard: pausing or resuming a repository failed", "instance", repo.Instance, "project", repo.Project,
			"error", err.Error())
		writeError(w, http.StatusInternalServerError, msgWriteFailed)
		return
	}
	if !found {
		notFound(w)
		return
	}
	if changed {
		what, action := "paused", "repository_paused"
		if enabled {
			what, action = "resumed", "repository_resumed"
		}
		d.Log.Info("dashboard: repository "+what, "instance", repo.Instance, "project", repo.Project, "by", se.Username)
		d.audit(ctx, se, action, repo.Instance, repo.Project, "")
		d.reconcileSoon(repo.Instance, repo.Project)
	}
	now, ok, err := d.Repos.GetAny(ctx, repo.Instance, repo.Project)
	if err == nil && !ok {
		err = errors.New("the repository isn't there any more")
	}
	if err != nil {
		d.failed(w, r, "loading a repository", err)
		return
	}
	view, err := d.detailView(ctx, se, now)
	if err != nil {
		d.failed(w, r, "loading a repository", err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// refusePaused answers 409 msgPaused, and returns true, when repo is paused:
// nothing that starts a Job or acts on the platform runs for one. target
// finds a paused repository, so each such action calls it after target.
func refusePaused(w http.ResponseWriter, repo settings.Effective) bool {
	if !repo.Paused {
		return false
	}
	writeError(w, http.StatusConflict, msgPaused)
	return true
}

// --- DELETE /api/repositories/{instance}/{project...} ---

// removeRepo removes a repository of the dashboard for good, paused or not:
// its row, settings and team links. Reconcile then takes its webhook and
// deploy token off the platform and deletes its project's record.
func (d *Dashboard) removeRepo(w http.ResponseWriter, r *http.Request) {
	ctx, se := r.Context(), session(r)
	need := RoleAdmin
	if !se.Admin {
		if !d.maintainerGate(w, r, r.PathValue("instance")) {
			return
		}
		need = RoleViewer
	}
	repo, ok := d.target(w, r, "", need)
	if !ok {
		return
	}
	if !se.Admin && !d.requireOwnerMaintainer(w, r, repo) {
		return
	}
	found, err := d.Store.RemoveDashboardRepo(ctx, repo.Instance, repo.Project)
	if err != nil {
		d.Log.Error("dashboard: removing a repository failed", "instance", repo.Instance, "project", repo.Project,
			"error", err.Error())
		writeError(w, http.StatusInternalServerError, msgWriteFailed)
		return
	}
	if !found {
		notFound(w)
		return
	}
	d.Log.Info("dashboard: repository removed", "instance", repo.Instance, "project", repo.Project, "by", se.Username)
	d.audit(ctx, se, "repository_removed", repo.Instance, repo.Project, "")
	d.inputs.invalidate() // its owner tick went with it
	d.reconcileSoon(repo.Instance, repo.Project)
	repo.Paused = false // gone: neither on nor paused
	view, err := d.detailView(ctx, se, repo)
	if err != nil {
		d.failed(w, r, "loading a repository", err)
		return
	}
	view.Repo.On = false
	view.Actions = RepoActionsView{} // gone: nothing to act on
	def, err := d.Repos.BrowserDefaults(ctx, repo.Platform, repo.Instance)
	if err != nil {
		d.failed(w, r, "reading the defaults", err)
		return
	}
	view.Settings = settingViews(def)
	view.Model = d.defaultModelLabel()
	view.Attention = []AttentionView{}
	writeJSON(w, http.StatusOK, view)
}

// --- POST /api/repositories/{instance}/{project...}/... ---

// repositoryPost serves the POSTs to one repository: the security routes
// first (securityRoute: only when the part before /security is a repository
// the session sees), then .../claim (claimRepo), .../release (releaseRepo),
// .../chain/reset (resetRepoChain), .../readiness/scan (scanNow),
// .../past-dismissals/stop (stopUsing), .../knowledge/test
// (testRepoKnowledge) and .../settings/reset; any other is 404.
func (d *Dashboard) repositoryPost(w http.ResponseWriter, r *http.Request) {
	if d.securityRoute(w, r) {
		return
	}
	if strings.HasSuffix(r.PathValue("rest"), "/claim") {
		d.claimRepo(w, r)
		return
	}
	if strings.HasSuffix(r.PathValue("rest"), "/release") {
		d.releaseRepo(w, r)
		return
	}
	if strings.HasSuffix(r.PathValue("rest"), "/chain/reset") {
		d.resetRepoChain(w, r)
		return
	}
	if strings.HasSuffix(r.PathValue("rest"), "/readiness/scan") {
		d.scanNow(w, r)
		return
	}
	if strings.HasSuffix(r.PathValue("rest"), "/past-dismissals/stop") {
		d.stopUsing(w, r)
		return
	}
	if strings.HasSuffix(r.PathValue("rest"), "/knowledge/test") {
		d.testRepoKnowledge(w, r)
		return
	}
	d.resetSettings(w, r)
}

// --- PUT .../settings, PUT .../teams and POST .../settings/reset ---

// repositoryPut serves the PUTs to one repository: the security routes first
// (securityRoute, as for the POSTs), then .../teams (putRepositoryTeams,
// admins only), .../graph (putGraph), .../reviewers (putReviewers), .../chain
// (putRepoChain), .../knowledge (putRepoKnowledge) and .../settings
// (putSettings, which answers any other path 404).
func (d *Dashboard) repositoryPut(w http.ResponseWriter, r *http.Request) {
	if d.securityRoute(w, r) {
		return
	}
	if strings.HasSuffix(r.PathValue("rest"), "/teams") {
		d.putRepositoryTeams(w, r)
		return
	}
	if strings.HasSuffix(r.PathValue("rest"), "/graph") {
		d.putGraph(w, r)
		return
	}
	if strings.HasSuffix(r.PathValue("rest"), "/reviewers") {
		d.putReviewers(w, r)
		return
	}
	if strings.HasSuffix(r.PathValue("rest"), "/chain") {
		d.putRepoChain(w, r)
		return
	}
	if strings.HasSuffix(r.PathValue("rest"), "/knowledge") {
		d.putRepoKnowledge(w, r)
		return
	}
	d.putSettings(w, r)
}

// --- PUT /api/repositories/{instance}/{project...}/graph ---

// putGraph turns the repository's Code graph switch on ({"enabled": true})
// or off ({"enabled": false}), for its maintainers and admins. On asks for a
// head check, so the first graph is built without waiting for a review; it
// is 409 when the install keeps no graphs. Off deletes the stored graph and
// any build. The value it has already changes nothing (no audit entry).
func (d *Dashboard) putGraph(w http.ResponseWriter, r *http.Request) {
	ctx, se := r.Context(), session(r)
	repo, ok := d.target(w, r, "/graph", RoleMaintainer)
	if !ok {
		return
	}
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeStrict(r, &body); err != nil || body.Enabled == nil {
		writeError(w, http.StatusBadRequest, msgBadEnabled)
		return
	}
	on := *body.Enabled
	if on && !d.graphsOn() {
		writeError(w, http.StatusConflict, msgGraphsOff)
		return
	}
	found, changed, err := d.Store.SetDashboardRepoGraph(ctx, repo.Instance, repo.Project, on)
	if err != nil {
		d.Log.Error("dashboard: turning the code graph on or off failed", "instance", repo.Instance, "project", repo.Project,
			"error", err.Error())
		writeError(w, http.StatusInternalServerError, msgWriteFailed)
		return
	}
	if !found {
		notFound(w)
		return
	}
	if changed {
		action := "graph_off"
		if on {
			action = "graph_on"
		}
		d.Log.Info("dashboard: code graph "+strings.TrimPrefix(action, "graph_"), "instance", repo.Instance,
			"project", repo.Project, "by", se.Username)
		d.audit(ctx, se, action, repo.Instance, repo.Project, "")
	}
	// Off deletes whatever is left, also when the switch was off already: a
	// graph never outlives its switch.
	if d.graphs != nil {
		if on {
			d.graphs.WantGraph(repo.Instance, repo.Project)
		} else {
			d.graphs.DropGraph(ctx, repo.Instance, repo.Project)
		}
	}
	now, ok, err := d.Repos.GetAny(ctx, repo.Instance, repo.Project)
	if err == nil && !ok {
		err = errors.New("the repository isn't there any more")
	}
	if err != nil {
		d.failed(w, r, "loading a repository", err)
		return
	}
	view, err := d.detailView(ctx, se, now)
	if err != nil {
		d.failed(w, r, "loading a repository", err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (d *Dashboard) putSettings(w http.ResponseWriter, r *http.Request) {
	repo, ok := d.target(w, r, "/settings", RoleMaintainer)
	if !ok {
		return
	}
	edit, keys, msg := d.parseSettings(r)
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	// The caps are the admins' to change, even for a repository whose
	// maintainer may change the rest.
	if slices.ContainsFunc(keys, isRerunLimitKey) && session(r).Role(repo.Instance, repo.Project) < RoleAdmin {
		writeError(w, http.StatusForbidden, msgNeedsAdminCaps)
		return
	}
	// So are the linked repositories: a link lets a review read another
	// repository and quote it here.
	if slices.ContainsFunc(keys, isLinkedKey) && session(r).Role(repo.Instance, repo.Project) < RoleAdmin {
		writeError(w, http.StatusForbidden, msgNeedsAdminLinks)
		return
	}
	// So is who is trusted: turning it off, or a name on the list, lets a
	// stranger's change be reviewed, and approved, without anyone asking.
	if slices.ContainsFunc(keys, isTrustKey) && session(r).Role(repo.Instance, repo.Project) < RoleAdmin {
		writeError(w, http.StatusForbidden, msgNeedsAdminTrust)
		return
	}
	// So is the token quota: it stops the repository's reviews.
	if slices.ContainsFunc(keys, isQuotaKey) && session(r).Role(repo.Instance, repo.Project) < RoleAdmin {
		writeError(w, http.StatusForbidden, msgNeedsAdminQuota)
		return
	}
	// So are the two status settings: they decide whether pergent's status
	// can block a merge.
	if slices.ContainsFunc(keys, isStatusKey) && session(r).Role(repo.Instance, repo.Project) < RoleAdmin {
		writeError(w, http.StatusForbidden, msgNeedsAdminStatus)
		return
	}
	// ci.Validate needs the platform (GitHub's report needs an artifact).
	if slices.Contains(keys, "ciJobs") {
		var probe store.DashboardRepo
		edit(&probe)
		if msg := checkCIJobs(repo, probe.CIJobs); msg != "" {
			writeError(w, http.StatusBadRequest, msg)
			return
		}
	}
	// The rules for links that need the platform run before the save; a link
	// that fails them is never stored.
	if slices.Contains(keys, "linkedRepos") {
		var probe store.DashboardRepo
		edit(&probe)
		if p := d.checkLinks(r.Context(), repo, probe.LinkedRepos); p != nil {
			writeError(w, p.status, p.msg)
			return
		}
	}
	// The library skills the list names must fit a review (D6). The check
	// reads the library now; a skill that goes before the save is named by
	// the save.
	if slices.Contains(keys, "skills") {
		var probe store.DashboardRepo
		edit(&probe)
		msg, err := d.checkSkillBudget(r, &store.RepoRef{Instance: repo.Instance, Project: repo.Project}, probe.Skills)
		if err != nil {
			d.failed(w, r, "checking the skill budget", err)
			return
		}
		if msg != "" {
			writeError(w, http.StatusBadRequest, msg)
			return
		}
	}
	// The allowlist's new names are looked up on the platform before the
	// save, and stored by user ID; a name it doesn't know saves nothing.
	if slices.Contains(keys, "trustedAuthors") {
		var probe store.DashboardRepo
		edit(&probe)
		resolved, p := d.resolveTrusted(r.Context(), repo, probe.TrustedAuthors)
		if p != nil {
			writeError(w, p.status, p.msg)
			return
		}
		inner := edit
		edit = func(row *store.DashboardRepo) {
			inner(row)
			row.TrustedAuthors = resolved
		}
	}
	// Substrate can be set only while the switch is on. The switch is read
	// here; the guard reads the stored row inside the save, so a target that
	// has Substrate already is told from one that gets it now.
	var guard func(*store.DashboardRepo) error
	if slices.Contains(keys, "runBackend") {
		var probe store.DashboardRepo
		edit(&probe)
		sub, err := d.Store.SubstrateSettings(r.Context())
		if err != nil {
			d.failed(w, r, "reading the Substrate switch", err)
			return
		}
		guard = func(row *store.DashboardRepo) error {
			if substrateRefused(sub.Enabled, row.RunBackend, probe.RunBackend) {
				return errSubstrateOff
			}
			return nil
		}
	}
	// The audit detail names the quota and the statuses a change gives, not
	// only the key.
	details := slices.Clone(keys)
	var probe store.DashboardRepo
	edit(&probe)
	for i, key := range details {
		switch key {
		case "monthlyTokenQuota":
			details[i] = "monthlyTokenQuota=" + quotaText(probe.MonthlyTokenQuota)
		case "failureStatus":
			details[i] = statusDetail(key, probe.FailureStatus)
		case "blockingStatus":
			details[i] = statusDetail(key, probe.BlockingStatus)
		case "runBackend":
			details[i] = statusDetail(key, probe.RunBackend)
		}
	}
	d.updateSettingsGuarded(w, r, repo, edit, guard, "settings changed", "settings_updated", strings.Join(details, ", "))
}

// msgNeedsAdminStatus answers a non-admin's change of failureStatus or
// blockingStatus.
const msgNeedsAdminStatus = "only an admin changes the status settings"

// isStatusKey reports whether key is one of the status settings,
// failureStatus and blockingStatus, which only an admin changes.
func isStatusKey(key string) bool { return key == "failureStatus" || key == "blockingStatus" }

// statusDetail is a status setting's audit text: the key and its new value,
// "default" for null.
func statusDetail(key string, v *string) string {
	if v == nil {
		return key + "=default"
	}
	return key + "=" + *v
}

// isTrustKey reports whether key is one of the trusted-authors settings,
// which only an admin of the repository changes.
func isTrustKey(key string) bool { return key == "trustedAuthorsOnly" || key == "trustedAuthors" }

// maxTrustedAuthors is the most users a repository's allowlist holds.
const maxTrustedAuthors = 100

// trustModeSetting reads trustedAuthorsOnly: "on", "off" or null (the
// instance's).
func trustModeSetting(raw json.RawMessage, null bool) (func(*store.DashboardRepo), string) {
	var v *string
	if !null {
		var m string
		if json.Unmarshal(raw, &m) != nil || (m != config.TrustOn && m != config.TrustOff) {
			return nil, `trustedAuthorsOnly must be "on", "off" or null`
		}
		v = &m
	}
	return func(row *store.DashboardRepo) { row.TrustedAuthorsOnly = v }, ""
}

// trustedAuthorsSetting reads trustedAuthors: a list of {"id"?, "username"}
// (an entry without an id is looked up on save) or null (nobody).
func trustedAuthorsSetting(raw json.RawMessage, null bool) (func(*store.DashboardRepo), string) {
	const bad = `trustedAuthors must be a list of {"id"?: number, "username": string}, at most 100, or null`
	var as []store.TrustedAuthor
	if !null {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if dec.Decode(&as) != nil || len(as) > maxTrustedAuthors {
			return nil, bad
		}
		for i := range as {
			as[i].Username = strings.TrimSpace(as[i].Username)
			if as[i].ID < 0 || as[i].Username == "" || len(as[i].Username) > 255 {
				return nil, bad
			}
		}
	}
	if len(as) == 0 {
		as = nil
	}
	return func(row *store.DashboardRepo) { row.TrustedAuthors = as }, ""
}

// resolveTrusted looks up, on repo's platform, each entry of as without an ID,
// or with one that isn't the repository's stored entry, and drops later
// entries of an ID already listed. A name the platform doesn't
// know is a 400 naming it; a platform that can't answer is a 502.
func (d *Dashboard) resolveTrusted(ctx context.Context, repo settings.Effective, as []store.TrustedAuthor) ([]store.TrustedAuthor, *linkProblem) {
	if len(as) == 0 {
		return nil, nil
	}
	src, ok := d.sources.Get(repo.Instance)
	if !ok {
		return nil, &linkProblem{http.StatusBadGateway, msgUserLookup}
	}
	ctx, cancel := context.WithTimeout(ctx, platformTimeout)
	defer cancel()
	out := make([]store.TrustedAuthor, 0, len(as))
	seen := map[int64]bool{}
	for _, a := range as {
		// An entry with an ID is kept only as it is stored (one the page got
		// back); any other is looked up by its name, so a name is never
		// stored beside someone else's ID.
		if a.ID != 0 && !slices.Contains(repo.TrustedAuthors, a) {
			a.ID = 0
		}
		if a.ID == 0 {
			u, err := src.UserByName(ctx, repo.Project, a.Username)
			if errors.Is(err, forge.ErrNotFound) {
				return nil, &linkProblem{http.StatusBadRequest, "trustedAuthors: " + strconv.Quote(a.Username) + " is not a user on " + repo.Instance}
			}
			if err != nil {
				d.Log.Warn("dashboard: looking a user up failed", "instance", repo.Instance, "project", repo.Project,
					"error", d.registry.Redact(err.Error()))
				return nil, &linkProblem{http.StatusBadGateway, msgUserLookup}
			}
			a = store.TrustedAuthor{ID: u.ID, Username: u.Username}
		}
		if seen[a.ID] {
			continue
		}
		seen[a.ID] = true
		out = append(out, a)
	}
	return out, nil
}

func (d *Dashboard) resetSettings(w http.ResponseWriter, r *http.Request) {
	repo, ok := d.target(w, r, "/settings/reset", RoleMaintainer)
	if !ok {
		return
	}
	// A maintainer's reset leaves the caps, the links, who is trusted, the
	// token quota and the two status settings, which only an admin changes.
	// The model chain has its own reset (POST .../chain/reset).
	admin := session(r).Role(repo.Instance, repo.Project) >= RoleAdmin
	detail := ""
	d.updateSettings(w, r, repo, func(row *store.DashboardRepo) {
		row.Approve, row.ReviewDrafts, row.InlineFindings = nil, nil, nil
		row.CommandsAuthorAndMaintainersOnly, row.IncrementalReviews, row.LearnFromDismissals, row.QuietReviews = nil, nil, nil, nil
		row.CheckDeleted = nil
		row.CommentLayout = nil
		row.CIJobs = nil
		row.Skills, row.RepoSkills, row.JobTimeoutSeconds, row.MaxTurns, row.JobMemory = nil, nil, nil, nil, nil
		row.RuleSets, row.BuiltInRules = nil, nil
		row.RunBackend = nil
		if admin {
			row.RerunLimitPerMR, row.RerunLimitPerRepo = nil, nil
			row.LinkedReposEnabled, row.LinkedRepos = nil, nil
			row.TrustedAuthorsOnly, row.TrustedAuthors = nil, nil
			row.MonthlyTokenQuota = nil
			row.FailureStatus, row.BlockingStatus = nil, nil
		}
	}, "settings reset", "settings_reset", detail)
}

// errTeamSkillsDenied ends a settings save that changes the team: entries
// of a session that may not (teamEntriesCheck); nothing is written.
var errTeamSkillsDenied = errors.New("dashboard: the team: entries need a maintainer of the owner team")

// teamEntriesCheck is the rule for a settings save's change to the set of
// team: entries, against the stored row. An admin and a maintainer of the
// owner team may change them. With no owner team they can't resolve, so
// anyone who may edit the settings may remove them, and an added one is the
// 400 a review would fail with (needs an owner team). Otherwise a change is
// errTeamSkillsDenied (403): a team that only covers the repository may not.
func (d *Dashboard) teamEntriesCheck(ctx context.Context, se Session, instance, project string) (func(before, after []string) error, error) {
	if se.Admin {
		return func([]string, []string) error { return nil }, nil
	}
	owner, maintains, err := d.ownerMaintainer(ctx, se, instance, project)
	if err != nil {
		return nil, err
	}
	return func(before, after []string) error {
		was, now := teamEntries(before), teamEntries(after)
		switch {
		case maintains || maps.Equal(was, now):
			return nil
		case owner != 0:
			return errTeamSkillsDenied
		}
		for _, e := range after {
			if now[e] && !was[e] {
				return &store.MissingSkillError{Name: e, NoOwner: true}
			}
		}
		return nil // only removed
	}, nil
}

// teamEntries is the set of team: entries of a skill list.
func teamEntries(list []string) map[string]bool {
	out := map[string]bool{}
	for _, e := range list {
		if _, team := store.SplitEntry(e); team {
			out[e] = true
		}
	}
	return out
}

// updateSettings applies edit to repo's stored settings, records action
// with detail in the audit log and answers with its detail. A repository
// switched off meanwhile is 404 and stays off. A change of its skills or
// repository skills has its last readiness scan judged again. A change of
// the set of team: entries, against the stored row (a reset, or back to the
// default list, drops them), follows teamEntriesCheck: a refused one writes
// nothing.
func (d *Dashboard) updateSettings(w http.ResponseWriter, r *http.Request, repo settings.Effective, edit func(*store.DashboardRepo),
	what, action, detail string) {
	d.updateSettingsGuarded(w, r, repo, edit, nil, what, action, detail)
}

// updateSettingsGuarded is updateSettings with a guard, which reads the
// stored row before the edit and may refuse the save with errSubstrateOff
// (409); nothing is written then. A nil guard allows every save.
func (d *Dashboard) updateSettingsGuarded(w http.ResponseWriter, r *http.Request, repo settings.Effective, edit func(*store.DashboardRepo),
	guard func(*store.DashboardRepo) error, what, action, detail string) {
	ctx, se := r.Context(), session(r)
	checkTeam, err := d.teamEntriesCheck(ctx, se, repo.Instance, repo.Project)
	if err != nil {
		d.failed(w, r, "reading the owner team", err)
		return
	}
	var skillsChanged bool
	found, err := d.Store.UpdateDashboardRepoChecked(ctx, repo.Instance, repo.Project, func(row *store.DashboardRepo) error {
		skills, repoSkills := slices.Clone(row.Skills), slices.Clone(row.RepoSkills)
		if guard != nil {
			if err := guard(row); err != nil {
				return err
			}
		}
		edit(row)
		if err := checkTeam(skills, row.Skills); err != nil {
			return err
		}
		skillsChanged = !slices.Equal(skills, row.Skills) || !slices.Equal(repoSkills, row.RepoSkills)
		return nil
	})
	if errors.Is(err, errTeamSkillsDenied) {
		writeError(w, http.StatusForbidden, msgNotOwnerMaintainer)
		return
	}
	if errors.Is(err, errSubstrateOff) {
		writeError(w, http.StatusConflict, msgSubstrateOff)
		return
	}
	if msg, ok := skillMissing(err); ok {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	if msg, ok := ruleSetMissing(err); ok {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	if errors.Is(err, store.ErrModelNotFound) {
		writeError(w, http.StatusBadRequest, msgUnknownModel)
		return
	}
	if err != nil {
		d.Log.Error("dashboard: saving repository settings failed", "instance", repo.Instance, "project", repo.Project,
			"error", err.Error())
		writeError(w, http.StatusInternalServerError, msgWriteFailed)
		return
	}
	if !found {
		notFound(w)
		return
	}
	d.Log.Info("dashboard: repository "+what, "instance", repo.Instance, "project", repo.Project, "by", se.Username)
	d.audit(ctx, se, action, repo.Instance, repo.Project, detail)
	d.inputs.invalidate()
	if skillsChanged {
		d.recheck(repo.Instance, repo.Project)
	}
	now, ok, err := d.Repos.GetAny(ctx, repo.Instance, repo.Project)
	if err == nil && !ok {
		err = errors.New("the repository isn't there any more")
	}
	if err != nil {
		d.failed(w, r, "loading a repository", err)
		return
	}
	view, err := d.detailView(ctx, se, now)
	if err != nil {
		d.failed(w, r, "loading a repository", err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// parseSettings reads a settings change: a JSON object of some of the
// settings, each a valid value or null (back to the default). It returns
// the edit and the keys it changes, sorted, or the message of a 400.
func (d *Dashboard) parseSettings(r *http.Request) (func(*store.DashboardRepo), []string, string) {
	var fields map[string]json.RawMessage
	if err := decodeStrict(r, &fields); err != nil || fields == nil {
		return nil, nil, msgBadSettings
	}
	keys := make([]string, 0, len(fields))
	var edits []func(*store.DashboardRepo)
	for key, raw := range fields {
		null := string(bytes.TrimSpace(raw)) == "null"
		var edit func(*store.DashboardRepo)
		var msg string
		switch key {
		case "approve", "reviewDrafts", "inlineFindings", "commandsAuthorAndMaintainersOnly", "incrementalReviews", "learnFromDismissals", "quietReviews", "checkDeleted", "linkedReposEnabled":
			edit, msg = boolSetting(key, raw, null)
		case "ruleSets":
			edit, msg = ruleSetsSetting(raw, null)
		case "builtInRules":
			edit, msg = builtInRulesSetting(raw, null)
		case "commentLayout":
			edit, msg = commentLayoutSetting(raw, null, msgBadSettings)
		case "ciJobs":
			edit, msg = ciJobsSetting(raw, null)
		case "linkedRepos":
			edit, msg = linkedReposSetting(raw, null)
		case "failureStatus":
			edit, msg = failureStatusSetting(raw, null)
		case "blockingStatus":
			edit, msg = blockingStatusSetting(raw, null)
		case "runBackend":
			edit, msg = runBackendSetting(raw, null)
		case "skills":
			edit, msg = skillsSetting(raw, null)
		case "repoSkills":
			edit, msg = repoSkillsSetting(raw, null)
		case "jobTimeoutSeconds":
			edit, msg = timeoutSetting(raw, null)
		case "maxTurns":
			edit, msg = maxTurnsSetting(raw, null)
		case "jobMemory":
			edit, msg = d.memorySetting(raw, null)
		case "rerunLimitPerMR", "rerunLimitPerRepo":
			edit, msg = rerunLimitSetting(key, raw, null)
		case "trustedAuthorsOnly":
			edit, msg = trustModeSetting(raw, null)
		case "trustedAuthors":
			edit, msg = trustedAuthorsSetting(raw, null)
		case "model":
			// The model chain replaced it (PUT .../chain).
			msg = msgModelInChain
		case "monthlyTokenQuota":
			edit, msg = quotaSetting(raw)
		default:
			msg = msgBadSettings
		}
		if msg != "" {
			return nil, nil, msg
		}
		edits = append(edits, edit)
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return func(row *store.DashboardRepo) {
		for _, edit := range edits {
			edit(row)
		}
	}, keys, ""
}

// boolSettings are the settings that are true, false or null (the default),
// each by its key in the API, with the way it sets the repository field.
var boolSettings = map[string]func(row *store.DashboardRepo, v *bool){
	"approve":                          func(row *store.DashboardRepo, v *bool) { row.Approve = v },
	"reviewDrafts":                     func(row *store.DashboardRepo, v *bool) { row.ReviewDrafts = v },
	"inlineFindings":                   func(row *store.DashboardRepo, v *bool) { row.InlineFindings = v },
	"commandsAuthorAndMaintainersOnly": func(row *store.DashboardRepo, v *bool) { row.CommandsAuthorAndMaintainersOnly = v },
	"incrementalReviews":               func(row *store.DashboardRepo, v *bool) { row.IncrementalReviews = v },
	"learnFromDismissals":              func(row *store.DashboardRepo, v *bool) { row.LearnFromDismissals = v },
	"quietReviews":                     func(row *store.DashboardRepo, v *bool) { row.QuietReviews = v },
	"checkDeleted":                     func(row *store.DashboardRepo, v *bool) { row.CheckDeleted = v },
	"linkedReposEnabled":               func(row *store.DashboardRepo, v *bool) { row.LinkedReposEnabled = v },
}

// boolSetting reads the setting key, one of boolSettings, as true, false or
// null. A key that is not one of them is refused, not applied.
func boolSetting(key string, raw json.RawMessage, null bool) (func(*store.DashboardRepo), string) {
	var v *bool
	if !null {
		var b bool
		if json.Unmarshal(raw, &b) != nil {
			return nil, key + " must be true, false or null"
		}
		v = &b
	}
	set, ok := boolSettings[key]
	if !ok {
		return nil, key + " is not a setting"
	}
	return func(row *store.DashboardRepo) { set(row, v) }, ""
}

// commentLayoutSetting takes null (the default: for a repository the admin
// default, else the built-in layout; for the defaults, the built-in layout)
// or a list that render.ParseLayout accepts: block:state texts, each block at most once,
// findings among them. Anything else, an empty list included, is refused with
// bad, the message of the whole body, which names the key. The list is kept
// in the order given.
func commentLayoutSetting(raw json.RawMessage, null bool, bad string) (func(*store.DashboardRepo), string) {
	var v []string
	if !null {
		var entries []string
		if json.Unmarshal(raw, &entries) != nil {
			return nil, bad
		}
		blocks, err := render.ParseLayout(entries)
		if err != nil {
			return nil, bad
		}
		v = make([]string, len(blocks))
		for i, b := range blocks {
			v[i] = b.String()
		}
	}
	return func(row *store.DashboardRepo) { row.CommentLayout = v }, ""
}

func failureStatusSetting(raw json.RawMessage, null bool) (func(*store.DashboardRepo), string) {
	var v *string
	if !null {
		var s string
		if json.Unmarshal(raw, &s) != nil ||
			(s != string(config.FailureStatusFailed) && s != string(config.FailureStatusNeutral)) {
			return nil, `failureStatus must be "failed", "neutral" or null`
		}
		v = &s
	}
	return func(row *store.DashboardRepo) { row.FailureStatus = v }, ""
}

// blockingStatusSetting takes "failed", "neutral" or null (the default).
func blockingStatusSetting(raw json.RawMessage, null bool) (func(*store.DashboardRepo), string) {
	var v *string
	if !null {
		var s string
		if json.Unmarshal(raw, &s) != nil ||
			(s != string(config.BlockingStatusFailed) && s != string(config.BlockingStatusNeutral)) {
			return nil, `blockingStatus must be "failed", "neutral" or null`
		}
		v = &s
	}
	return func(row *store.DashboardRepo) { row.BlockingStatus = v }, ""
}

// Where a run goes. A stored "kubernetes" and null both mean Jobs.
const (
	runBackendKubernetes = "kubernetes"
	runBackendSubstrate  = "substrate"
	// msgSubstrateOff is the 409 for setting a repository or an API client to
	// Substrate while the switch is off.
	msgSubstrateOff = "Substrate is turned off: an admin turns it on in Global settings."
)

// msgBadRunBackend is the 400 for a runBackend that is not a backend, for a
// repository and for an API client.
const msgBadRunBackend = `runBackend must be "kubernetes", "substrate" or null`

// errSubstrateOff ends a save that sets Substrate while the switch is off;
// nothing is written.
var errSubstrateOff = errors.New("dashboard: Substrate is turned off")

// runBackendSetting takes "kubernetes", "substrate" or null (Jobs). Whether
// Substrate is on is not checked here: putSettings does that against the
// switch and the stored row.
func runBackendSetting(raw json.RawMessage, null bool) (func(*store.DashboardRepo), string) {
	var v *string
	if !null {
		var s string
		if json.Unmarshal(raw, &s) != nil || (s != runBackendKubernetes && s != runBackendSubstrate) {
			return nil, msgBadRunBackend
		}
		v = &s
	}
	return func(row *store.DashboardRepo) { row.RunBackend = v }, ""
}

// substrateRefused is whether a save that gives a run backend of next, to a
// target that has now, is the 409: it turns a target to Substrate while the
// switch is off. Keeping a value a target has is never refused, so a form
// that sends the whole card back still saves.
func substrateRefused(on bool, now, next *string) bool {
	return !on && next != nil && *next == runBackendSubstrate && (now == nil || *now != runBackendSubstrate)
}

const (
	// msgDefaultTeamSkill is the 400 for a team: entry on the default list,
	// which has no owner team to resolve it against.
	msgDefaultTeamSkill = "the default skill list can't name a team skill"
	// msgSwitchOnTeamSkill is the 400 for a team: entry sent with a Switch on.
	msgSwitchOnTeamSkill = "add team skills in the repository's settings once it is on"
)

// skillsSetting takes null (the default list) or a non-empty list of
// library skill names and team: entries (the owner team's skills). A name
// that can't be had is refused by the save, which locks the skills it names
// (see updateSettings); so is a change of the team: entries by someone who
// may not make it.
func skillsSetting(raw json.RawMessage, null bool) (func(*store.DashboardRepo), string) {
	return skillListSetting(raw, null, true, "")
}

// switchOnSkillsSetting is skillsSetting for a Switch on, which takes no
// team: entry: the repository's owner team is settled by the Switch on.
func switchOnSkillsSetting(raw json.RawMessage, null bool) (func(*store.DashboardRepo), string) {
	return skillListSetting(raw, null, false, msgSwitchOnTeamSkill)
}

// skillListSetting is skillsSetting, with team: entries allowed (allowTeam)
// or refused with refuseTeam.
func skillListSetting(raw json.RawMessage, null, allowTeam bool, refuseTeam string) (func(*store.DashboardRepo), string) {
	var v []string
	if !null {
		var names []string
		if json.Unmarshal(raw, &names) != nil || len(names) == 0 {
			return nil, "skills must be a non-empty list of skills from the library, or null for the default list"
		}
		var msg string
		if v, msg = skillNames(names, allowTeam, refuseTeam); msg != "" {
			return nil, msg
		}
	}
	return func(row *store.DashboardRepo) { row.Skills = v }, ""
}

// ruleSetsSetting takes null (the default list) or a non-empty list of
// library rule-set names, in match order. A name the library lacks is refused
// by the save, which locks the sets it names.
func ruleSetsSetting(raw json.RawMessage, null bool) (func(*store.DashboardRepo), string) {
	var v []string
	if !null {
		var names []string
		if json.Unmarshal(raw, &names) != nil || len(names) == 0 {
			return nil, "ruleSets must be a non-empty list of rule sets from the library, or null for the default list"
		}
		var msg string
		if v, msg = ruleSetNames(names); msg != "" {
			return nil, msg
		}
	}
	return func(row *store.DashboardRepo) { row.RuleSets = v }, ""
}

// msgBadBuiltInRules is the 400 for a builtInRules that is not a list of
// names, such as the switch it was before.
const msgBadBuiltInRules = "builtInRules must be a list of built-in rule names, such as [\"go\", \"yaml\"], or null for none"

// builtInRulesSetting takes null or [] (none) or a list of built-in rule
// names, stored once each in builtin.yaml order. A name the pinned pergent
// has no built-in rule of is refused, by name; so is true or false, which the
// setting was until the rules were chosen one by one.
func builtInRulesSetting(raw json.RawMessage, null bool) (func(*store.DashboardRepo), string) {
	var v []string
	if !null {
		var names []string
		if json.Unmarshal(raw, &names) != nil {
			return nil, msgBadBuiltInRules
		}
		var unknown []string
		if v, unknown = config.OrderBuiltInRules(names); len(unknown) > 0 {
			return nil, fmt.Sprintf("builtInRules: %q is not a built-in rule; the Rules page's Built-in tab lists them", unknown[0])
		}
	}
	return func(row *store.DashboardRepo) { row.BuiltInRules = v }, ""
}

// ruleSetNames drops repeats from names, keeping the order, and refuses a
// name that can't be a rule set's.
func ruleSetNames(names []string) ([]string, string) {
	var out []string
	seen := map[string]bool{}
	for _, n := range names {
		if !inputs.ValidName(n) {
			return nil, msgRuleSetMissing(n)
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out, ""
}

// ruleSetMissing is the 400's message for a save naming a rule set the
// library lacks.
func ruleSetMissing(err error) (string, bool) {
	var missing *store.MissingRuleSetError
	if errors.As(err, &missing) {
		return msgRuleSetMissing(missing.Name), true
	}
	return "", false
}

// skillNames drops repeats from names, keeping the order, and refuses a name
// that can't be a skill's with the message for a skill that can't be had. A
// team: entry is refused with refuseTeam unless allowTeam; when allowed, the
// name after the prefix must be a skill's, and a name listed both plainly
// and as a team: entry is refused (CollisionMessage): a review knows a skill
// by its plain name.
func skillNames(names []string, allowTeam bool, refuseTeam string) ([]string, string) {
	var out []string
	seen := map[string]bool{}
	for _, n := range names {
		name, team := store.SplitEntry(n)
		if team && !allowTeam {
			return nil, refuseTeam
		}
		if !inputs.ValidName(name) {
			return nil, msgSkillMissing(n)
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	for _, n := range out {
		if name, team := store.SplitEntry(n); !team && seen[store.TeamSkillPrefix+name] {
			return nil, store.CollisionMessage(name)
		}
	}
	return out, ""
}

// repoSkillsSetting takes the names of the detected repository skills to
// turn on: a list, which may be empty, or null. Either of those is none.
func repoSkillsSetting(raw json.RawMessage, null bool) (func(*store.DashboardRepo), string) {
	const msg = "repoSkills must be a list of skill names, or null"
	var v []string
	if !null {
		var names []string
		if json.Unmarshal(raw, &names) != nil {
			return nil, msg
		}
		for _, n := range names {
			if !inputs.ValidName(n) {
				return nil, msg
			}
		}
		v, _ = skillNames(names, false, msg)
	}
	return func(row *store.DashboardRepo) { row.RepoSkills = v }, ""
}

func timeoutSetting(raw json.RawMessage, null bool) (func(*store.DashboardRepo), string) {
	var v *int
	if !null {
		var n int64
		if json.Unmarshal(raw, &n) != nil || n < int64(minJobTimeout/time.Second) || n > int64(maxJobTimeout/time.Second) {
			return nil, "jobTimeoutSeconds must be a whole number of seconds from 60 to 7200, or null"
		}
		secs := int(n)
		v = &secs
	}
	return func(row *store.DashboardRepo) { row.JobTimeoutSeconds = v }, ""
}

// maxTurnsSetting takes a whole number from config.MinMaxTurns to
// config.MaxMaxTurns for the step limit of each opencode run.
func maxTurnsSetting(raw json.RawMessage, null bool) (func(*store.DashboardRepo), string) {
	var v *int
	if !null {
		var n int64
		if json.Unmarshal(raw, &n) != nil || n < config.MinMaxTurns || n > config.MaxMaxTurns {
			return nil, "maxTurns must be a whole number from 5 to 200, or null"
		}
		steps := int(n)
		v = &steps
	}
	return func(row *store.DashboardRepo) { row.MaxTurns = v }, ""
}

// memorySetting takes a Kubernetes quantity from 256Mi (or the Job's memory
// request, when higher: a limit below it makes a Job Kubernetes refuses) to
// 32Gi, stored in its canonical form.
func (d *Dashboard) memorySetting(raw json.RawMessage, null bool) (func(*store.DashboardRepo), string) {
	var v *string
	if !null {
		floor := minJobMemory.DeepCopy()
		if req, ok := d.cfg.Jobs.Resources.Requests[corev1.ResourceMemory]; ok && req.Cmp(floor) > 0 {
			floor = req.DeepCopy()
		}
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return nil, memoryMessage(floor)
		}
		q, err := resource.ParseQuantity(s)
		if err != nil || q.Cmp(floor) < 0 || q.Cmp(maxJobMemory) > 0 {
			return nil, memoryMessage(floor)
		}
		text := q.String()
		v = &text
	}
	return func(row *store.DashboardRepo) { row.JobMemory = v }, ""
}

// rerunLimitSetting takes a whole number from config.MinRerunLimit to
// config.MaxRerunLimit for one of the re-run caps.
func rerunLimitSetting(key string, raw json.RawMessage, null bool) (func(*store.DashboardRepo), string) {
	var v *int
	if !null {
		var n int64
		if json.Unmarshal(raw, &n) != nil || n < config.MinRerunLimit || n > config.MaxRerunLimit {
			return nil, fmt.Sprintf("%s must be a whole number from %d to %d, or null", key, config.MinRerunLimit, config.MaxRerunLimit)
		}
		limit := int(n)
		v = &limit
	}
	switch key {
	case "rerunLimitPerMR":
		return func(row *store.DashboardRepo) { row.RerunLimitPerMR = v }, ""
	case "rerunLimitPerRepo":
		return func(row *store.DashboardRepo) { row.RerunLimitPerRepo = v }, ""
	}
	return nil, key + " is not a re-run cap" // unreachable: the callers switch on the two keys
}

// isRerunLimitKey is whether key is one of the re-run caps.
func isRerunLimitKey(key string) bool { return key == "rerunLimitPerMR" || key == "rerunLimitPerRepo" }

func memoryMessage(floor resource.Quantity) string {
	return fmt.Sprintf(`jobMemory must be a size from %s to %s such as "6Gi", or null`, floor.String(), maxJobMemory.String())
}
