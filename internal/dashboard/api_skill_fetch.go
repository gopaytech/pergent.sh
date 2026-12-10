package dashboard

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/gopaytech/pergent.sh/internal/inputs"
	"github.com/gopaytech/pergent.sh/internal/skillfetch"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// --- installing and updating library skills from a git source (D13-D19) ---
//
//   - POST /api/admin/skill-fetches: {instance, repo} or {url}, with ref,
//     and path, purpose ("install" or "update") and fromRef when wanted:
//     starts a read (202 {id}) of any repository the instance's review bot
//     or App reaches, or of a public URL.
//   - GET /api/admin/skill-fetches/{id}: the read (SkillFetchView).
//   - POST /api/admin/skill-fetches/{id}/install: {names, addToDefaults}.
//   - POST /api/admin/skill-fetches/{id}/update: {names}, for a check for
//     updates.
//
// A read is the requester's alone: 404 for anyone else. Installs and
// updates check each skill again (the skill checks and the held secrets,
// failing closed), are audited by the skill's name, version, ref and commit
// and never its text or a private repository's path, and drop the kept
// inputs views.
//
// A team's maintainers (and admins) do the same for the team's own skills on
// /api/teams/{id}/skill-fetches[/{fid}[/install|/update]] (teamSkillRoutes),
// with an install body of {names} alone. A read of a team belongs to the
// team too: 404 on another team's routes and on the admin routes, and a
// read for the global library is 404 on a team's. A team reads only a
// repository it owns that is switched on, or a public URL (teamMayRead):
// checked when the read starts and again on each install and update, so a
// moved owner tick stops them.

const (
	msgBadFetchBody   = `the body must be {"instance": ..., "repo": ...} or {"url": ...}, with "ref", and "path", "purpose" and "fromRef" when wanted`
	msgBadNamesBody   = `the body must be {"names": [the skills to install], "addToDefaults": true or false}`
	msgBadUpdateBody  = `the body must be {"names": [the skills to update]}`
	msgNotConnected   = "the instance is not connected to pergent.sh"
	msgNoFetcher      = "installing skills is not set up"
	msgFetchRunning   = "the source is still being read"
	msgFetchFailed    = "reading the source failed; read it again"
	msgNotUpdateCheck = "this read is not a check for updates"
	msgNotInRead      = "not found in this read"
	msgNotInstalled   = "not installed from this source and ref"
	msgRemovedAtSrc   = "removed at the source"
	msgRenamedAtSrc   = "renamed at the source"
	msgSkillGone      = "the skill is no longer in the library"
	// msgBadTeamNamesBody is a team install's: a team skill is never on
	// the default list, so there is no addToDefaults.
	msgBadTeamNamesBody = `the body must be {"names": [the skills to install]}`
	// msgTeamSource is the 403 of a team read of a repository the team does
	// not own, or one not switched on.
	msgTeamSource = "a team installs only from repositories it owns, or a public URL"
	// msgTeamReadsBusy is the 429 of a team's read while maxTeamReads of its
	// reads run.
	msgTeamReadsBusy = "this team has 2 skill reads running: try again when one is done"
)

// maxTeamReads is how many reads, of an instance or a URL, a team may have
// running at once. A URL read is a Job, and any maintainer of any team may
// start one, so a team gets few. msgTeamReadsBusy names the number.
const maxTeamReads = 2

// The states of an installed skill in a check for updates.
const (
	updateChanged = "changed"
	updateSame    = "same"
)

func (d *Dashboard) skillFetchRoutes(mux *http.ServeMux) {
	d.adminRoute(mux, "POST /api/admin/skill-fetches", d.globalLib(d.startSkillFetch))
	d.adminRoute(mux, "GET /api/admin/skill-fetches/{id}", d.globalLib(d.skillFetch))
	d.adminRoute(mux, "POST /api/admin/skill-fetches/{id}/install", d.globalLib(d.installSkills))
	d.adminRoute(mux, "POST /api/admin/skill-fetches/{id}/update", d.globalLib(d.updateSkills))
}

// teamMayRead reports whether team may install skills from a source: a
// public URL always; a repository of an instance only when it is switched on
// in pergent.sh (in the config, or in the dashboard, paused too) and team is
// its owner team. An instance-wide owner tick answers for every path on the
// instance, so the switched-on check is what keeps a team to repositories
// pergent.sh knows.
func (d *Dashboard) teamMayRead(ctx context.Context, team int64, kind, instance, repo string) (bool, error) {
	if kind == store.SourceKindURL {
		return true, nil
	}
	if _, on, err := d.Repos.GetAny(ctx, instance, repo); err != nil || !on {
		return false, err
	}
	owner, ok, err := d.Store.OwnerTeam(ctx, instance, repo)
	if err != nil {
		return false, err
	}
	return ok && owner == team, nil
}

// sourceAllowed answers 403 msgTeamSource when ls is a team that may not
// read the source (teamMayRead), or 500 when that can't be told, and reports
// whether it may. The global library reads any source.
func (d *Dashboard) sourceAllowed(w http.ResponseWriter, r *http.Request, ls libScope, kind, instance, repo string) bool {
	if !ls.isTeam() {
		return true
	}
	ok, err := d.teamMayRead(r.Context(), ls.sc.Team, kind, instance, repo)
	switch {
	case err != nil:
		d.failed(w, r, "checking the team's skill source", err)
		return false
	case !ok:
		writeError(w, http.StatusForbidden, msgTeamSource)
		return false
	}
	return true
}

func (d *Dashboard) startSkillFetch(w http.ResponseWriter, r *http.Request, ls libScope) {
	ctx, se := r.Context(), session(r)
	var in struct {
		Instance string `json:"instance"`
		Repo     string `json:"repo"`
		URL      string `json:"url"`
		Ref      string `json:"ref"`
		Path     string `json:"path"`
		Purpose  string `json:"purpose"`
		FromRef  string `json:"fromRef"`
	}
	if decodeStrict(r, &in) != nil {
		writeError(w, http.StatusBadRequest, msgBadFetchBody)
		return
	}
	if d.fetcher == nil {
		writeError(w, http.StatusServiceUnavailable, msgNoFetcher)
		return
	}
	req, err := skillfetch.Normalize(skillfetch.Request{Instance: in.Instance, Repo: in.Repo, URL: in.URL, Ref: in.Ref,
		FromRef: in.FromRef, Path: in.Path, Purpose: in.Purpose, Actor: skillActor(se), ActorID: se.AccountID,
		Team: ls.sc.Team})
	var bad skillfetch.RequestError
	if err != nil {
		msg := msgBadFetchBody
		if errors.As(err, &bad) {
			msg = bad.Error()
		}
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	kind := store.SourceKindInstance
	if req.URL != "" {
		kind = store.SourceKindURL
	}
	if !d.sourceAllowed(w, r, ls, kind, req.Instance, req.Repo) {
		return
	}
	if ls.isTeam() {
		// Counted, then started: 2 starts at the same moment may both see 1
		// running and let a third read in. That is rare, and bounded by the
		// team's maintainers; the limit is to stop a steady stream of Jobs.
		running, err := d.Store.RunningTeamSkillFetches(ctx, ls.sc.Team, d.now())
		if err != nil {
			d.failed(w, r, "counting the team's skill reads", err)
			return
		}
		if running >= maxTeamReads {
			writeError(w, http.StatusTooManyRequests, msgTeamReadsBusy)
			return
		}
	}
	id, err := d.fetcher.Start(ctx, req)
	switch {
	case errors.As(err, &bad):
		writeError(w, http.StatusBadRequest, bad.Error())
		return
	case errors.Is(err, skillfetch.ErrNotConnected):
		writeError(w, http.StatusBadGateway, msgNotConnected)
		return
	case err != nil:
		d.Log.Error("dashboard: starting a skill fetch failed", "error", err.Error())
		writeError(w, http.StatusInternalServerError, msgWriteFailed)
		return
	}
	d.Log.Info("dashboard: skill fetch started", ls.logAttrs("fetch", id, "instance", req.Instance, "ref", req.Ref,
		"purpose", req.Purpose, "by", se.Username)...)
	writeJSON(w, http.StatusAccepted, SkillFetchStartedView{ID: id})
}

// ownFetch reads the fetch the path names ({id} on the admin routes, {fid}
// on a team's), for its requester only, while it is kept, and only on the
// routes of the library it was read for (ls): a team's read on that team's,
// a global read on the admin routes. Anything else is answered 404 (or 500)
// and ok is false.
func (d *Dashboard) ownFetch(w http.ResponseWriter, r *http.Request, ls libScope) (store.SkillFetch, bool) {
	id := r.PathValue("id")
	if ls.isTeam() {
		id = r.PathValue("fid")
	}
	if !uuidPattern.MatchString(id) {
		notFound(w)
		return store.SkillFetch{}, false
	}
	f, err := d.Store.SkillFetch(r.Context(), id)
	if errors.Is(err, store.ErrSkillFetchNotFound) {
		notFound(w)
		return store.SkillFetch{}, false
	}
	if err != nil {
		d.failed(w, r, "reading a skill fetch", err)
		return store.SkillFetch{}, false
	}
	if se := session(r); f.RequestedByID != se.AccountID || f.Team != ls.sc.Team || !f.ExpiresAt.After(d.now()) {
		notFound(w)
		return store.SkillFetch{}, false
	}
	return f, true
}

// fetchReady answers 409 for a fetch not done and reports whether it was.
func fetchReady(w http.ResponseWriter, f store.SkillFetch) bool {
	switch f.Status {
	case store.FetchDone:
		return true
	case store.FetchRunning:
		writeError(w, http.StatusConflict, msgFetchRunning)
	default:
		writeError(w, http.StatusConflict, msgFetchFailed)
	}
	return false
}

func (d *Dashboard) skillFetch(w http.ResponseWriter, r *http.Request, ls libScope) {
	f, ok := d.ownFetch(w, r, ls)
	if !ok {
		return
	}
	ctx := r.Context()
	view := SkillFetchView{ID: f.ID, Status: f.Status, Commit: f.Commit, Error: f.Error, Purpose: f.Purpose,
		Instance: f.Instance, Repo: f.Repo, URL: f.URL, Ref: f.Ref, FromRef: f.FromRef, Path: f.Path,
		Skills: []FetchedSkillView{}, Updates: []SkillUpdateView{}}
	if f.Status != store.FetchDone {
		writeJSON(w, http.StatusOK, view)
		return
	}
	library, err := d.Store.LibrarySkills(ctx, ls.sc)
	if err != nil {
		d.failed(w, r, "listing the skill library", err)
		return
	}
	taken := map[string]bool{}
	for _, sk := range library {
		taken[sk.Name] = true
	}
	for _, file := range f.Files {
		view.Skills = append(view.Skills, FetchedSkillView{Name: file.Name, Path: file.Path, Size: len(file.Content),
			Problem: file.Problem, Taken: taken[file.Name]})
	}
	if f.Purpose == store.FetchUpdate {
		updates, err := d.Store.InstalledFrom(ctx, ls.sc, installedSource(f))
		if err != nil {
			d.failed(w, r, "reading the installed skills", err)
			return
		}
		for _, u := range matchUpdates(f, updates) {
			view.Updates = append(view.Updates, u.view)
		}
	}
	writeJSON(w, http.StatusOK, view)
}

// installedSource is the source and ref the skills a check for updates
// compares with were installed from: the fetch's, at its from-ref.
func installedSource(f store.SkillFetch) store.SkillSource {
	ref := f.FromRef
	if ref == "" {
		ref = f.Ref
	}
	return store.SkillSource{Kind: f.Kind, Instance: f.Instance, Repo: f.Repo, URL: f.URL, Ref: ref}
}

// fetchedSource is the source a skill read by f from its file at path is
// recorded with.
func fetchedSource(f store.SkillFetch, path string) store.SkillSource {
	return store.SkillSource{Kind: f.Kind, Instance: f.Instance, Repo: f.Repo, URL: f.URL, Ref: f.Ref, Path: path, Commit: f.Commit}
}

// skillUpdate is one installed skill in a check for updates, with the file
// it matched (none when removed at the source).
type skillUpdate struct {
	view      SkillUpdateView
	installed store.LibrarySkill
	file      store.FetchedFile
}

// matchUpdates matches each installed skill whose file the fetch's folder
// holds with the file read at its path (D16): gone is "removed at the
// source"; a file that names another skill is "renamed at the source"; else
// "same" or "changed", with the file's problem if it has one.
func matchUpdates(f store.SkillFetch, installed []store.LibrarySkill) []skillUpdate {
	byPath := map[string]store.FetchedFile{}
	for _, file := range f.Files {
		byPath[file.Path] = file
	}
	var out []skillUpdate
	for _, sk := range installed {
		if sk.Source == nil || !inFolder(sk.Source.Path, f.Path) {
			continue
		}
		u := skillUpdate{installed: sk, view: SkillUpdateView{Name: sk.Name, Path: sk.Source.Path, Version: sk.Version,
			Current: sk.Content}}
		file, found := byPath[sk.Source.Path]
		u.file = file
		switch {
		case !found:
			u.view.State = msgRemovedAtSrc
		case file.Problem == "" && file.Name != sk.Name:
			u.view.State, u.view.Fetched = msgRenamedAtSrc, file.Content
		default:
			u.view.Fetched, u.view.Problem = file.Content, file.Problem
			u.view.State = updateChanged
			if file.Problem == "" && file.Content == sk.Content {
				u.view.State = updateSame
			}
		}
		out = append(out, u)
	}
	return out
}

// inFolder reports whether a scan of folder ("" for the top) reads a skill
// file at p: folder/<name>.md or folder/<name>/SKILL.md.
func inFolder(p, folder string) bool {
	rel := p
	if folder != "" {
		var ok bool
		if rel, ok = strings.CutPrefix(p, folder+"/"); !ok {
			return false
		}
	}
	parts := strings.Split(rel, "/")
	return len(parts) == 1 || (len(parts) == 2 && parts[1] == "SKILL.md")
}

// fetchNames reads a body's names: one at least, no more than a fetch
// holds, each once in the order given. ok is false for a bad body.
func fetchNames(names []string) ([]string, bool) {
	if len(names) == 0 || len(names) > skillfetch.MaxFetchFiles {
		return nil, false
	}
	var out []string
	for _, n := range names {
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out, true
}

// fileNamed is the fetch's file of the skill called name: one with no
// problem first. found is false when there is none.
func fileNamed(f store.SkillFetch, name string) (file store.FetchedFile, found bool) {
	for _, file := range f.Files {
		if file.Name == name && file.Problem == "" {
			return file, true
		}
	}
	for _, file := range f.Files {
		if file.Name == name {
			return file, true
		}
	}
	return store.FetchedFile{}, false
}

// skillRefusal says why file's text can't be saved as the skill name, ""
// when it can: its problem from the read, then the skill checks and the held
// secrets again (they may have changed since).
func skillRefusal(file store.FetchedFile, name string, held []string) string {
	content := []byte(file.Content)
	switch {
	case file.Problem != "":
		return file.Problem
	case strings.TrimSpace(file.Content) == "":
		return msgSkillNoText
	case inputs.CheckSkill(name, content) != nil:
		return inputs.CheckSkill(name, content).Error()
	case inputs.ContainsSecret(content, held):
		return msgSkillSecret
	}
	return ""
}

// readHeld reads the held secrets for a skill check; on an error it answers
// 500, naming nothing, and ok is false: nothing is saved with them unknown.
func (d *Dashboard) readHeld(w http.ResponseWriter, r *http.Request) ([]string, bool) {
	held, err := d.heldSecrets(r.Context())
	if err != nil {
		d.Log.Error("dashboard: reading the held secrets for a skill check failed", "path", r.URL.Path, "error", err.Error())
		writeError(w, http.StatusInternalServerError, msgWriteFailed)
		return nil, false
	}
	return held, true
}

// fetchOrigin names where f read, for the audit log: a URL is public, a
// repository of an instance is named by its instance only (its path is for
// those who can see it, D11). Then the ref and the short commit.
func fetchOrigin(f store.SkillFetch) string {
	where := "a repository on " + f.Instance
	if f.Kind == store.SourceKindURL {
		where = f.URL
	}
	return fmt.Sprintf("%s at %s (%s)", where, f.Ref, shortCommit(f.Commit))
}

func shortCommit(c string) string {
	if len(c) > 7 {
		return c[:7]
	}
	return c
}

// installBody decodes an install's body: a team's has no addToDefaults (its
// skills are never on the default list), so the field is refused there. msg
// is the 400's text for a bad body.
func installBody(r *http.Request, ls libScope) (names []string, addToDefaults bool, msg string) {
	if ls.isTeam() {
		var in struct {
			Names []string `json:"names"`
		}
		if decodeStrict(r, &in) != nil {
			return nil, false, msgBadTeamNamesBody
		}
		if names, ok := fetchNames(in.Names); ok {
			return names, false, ""
		}
		return nil, false, msgBadTeamNamesBody
	}
	var in struct {
		Names         []string `json:"names"`
		AddToDefaults bool     `json:"addToDefaults"`
	}
	if decodeStrict(r, &in) != nil {
		return nil, false, msgBadNamesBody
	}
	if names, ok := fetchNames(in.Names); ok {
		return names, in.AddToDefaults, ""
	}
	return nil, false, msgBadNamesBody
}

func (d *Dashboard) installSkills(w http.ResponseWriter, r *http.Request, ls libScope) {
	ctx, se := r.Context(), session(r)
	f, ok := d.ownFetch(w, r, ls)
	if !ok {
		return
	}
	// The owner tick may have moved since the read started.
	if !d.sourceAllowed(w, r, ls, f.Kind, f.Instance, f.Repo) {
		return
	}
	names, addToDefaults, msg := installBody(r, ls)
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	if !fetchReady(w, f) {
		return
	}
	held, ok := d.readHeld(w, r)
	if !ok {
		return
	}
	var defaults store.RepoDefaults
	total := 0
	if addToDefaults {
		var err error
		if defaults, err = d.Store.RepoDefaults(ctx); err != nil {
			d.failed(w, r, "reading the defaults", err)
			return
		}
		if len(defaults.Skills) > 0 { // an empty list is nil to LibrarySize: the stored default list
			if total, err = d.Store.LibrarySize(ctx, nil, defaults.Skills); err != nil {
				d.failed(w, r, "checking the skill budget", err)
				return
			}
		}
	}

	out := make([]SkillFetchResultView, 0, len(names))
	var added []string
	installed := 0
	for _, name := range names {
		res := SkillFetchResultView{Name: name}
		file, found := fileNamed(f, name)
		switch {
		case !found:
			res.Error = msgNotInRead
		default:
			res.Error = skillRefusal(file, name, held)
		}
		if res.Error == "" && addToDefaults {
			// Over the budget this name is refused whole, as a written skill
			// would be: it goes in with the box unticked.
			res.Error = budgetMessage(total + len(file.Content))
		}
		if res.Error != "" {
			out = append(out, res)
			continue
		}
		src := fetchedSource(f, file.Path)
		version, err := d.Store.CreateLibrarySkill(ctx, ls.sc, store.NewSkill{Name: name, Content: file.Content,
			Actor: skillActor(se), Source: &src, At: d.now()})
		switch {
		case errors.Is(err, store.ErrSkillExists):
			res.Error = msgSkillExists
		case errors.Is(err, store.ErrTeamLibraryFull):
			res.Error = msgTeamLibraryFull()
		case errors.Is(err, store.ErrLibraryFull):
			res.Error = msgLibraryFull()
		case err != nil:
			d.Log.Error("dashboard: installing a skill failed", ls.logAttrs("skill", name, "error", err.Error())...)
			res.Error = msgWriteFailed
		default:
			res.OK = true
			installed++
			d.Log.Info("dashboard: skill installed", ls.logAttrs("skill", name, "version", version, "fetch", f.ID, "by", se.Username)...)
			d.auditSkill(r, "skill_installed", ls.audited(name), fmt.Sprintf("installed from %s, v%d", fetchOrigin(f), version))
			if addToDefaults {
				total += len(file.Content)
				added = append(added, name)
			}
		}
		out = append(out, res)
	}
	if installed > 0 {
		d.inputs.invalidate()
		if ls.isTeam() {
			d.recheckTeamRepos(r, ls)
		}
	}
	if len(added) > 0 {
		if err := d.Store.AddDefaultSkills(ctx, added); err != nil {
			// The skills are in the library already; they can be added from
			// Settings.
			d.Log.Error("dashboard: adding installed skills to the default skills failed", "skills", added, "error", err.Error())
			writeError(w, http.StatusInternalServerError, msgWriteFailed)
			return
		}
		d.inputs.invalidate()
		d.Log.Info("dashboard: defaults updated", "fields", []string{"skills"}, "by", se.Username)
		d.audit(ctx, se, "defaults_updated", "", "", "skills")
		d.recheck("", "")
	}
	writeJSON(w, http.StatusOK, out)
}

func (d *Dashboard) updateSkills(w http.ResponseWriter, r *http.Request, ls libScope) {
	ctx, se := r.Context(), session(r)
	f, ok := d.ownFetch(w, r, ls)
	if !ok {
		return
	}
	// The owner tick may have moved since the read started.
	if !d.sourceAllowed(w, r, ls, f.Kind, f.Instance, f.Repo) {
		return
	}
	var in struct {
		Names []string `json:"names"`
	}
	if decodeStrict(r, &in) != nil {
		writeError(w, http.StatusBadRequest, msgBadUpdateBody)
		return
	}
	names, ok := fetchNames(in.Names)
	if !ok {
		writeError(w, http.StatusBadRequest, msgBadUpdateBody)
		return
	}
	if !fetchReady(w, f) {
		return
	}
	if f.Purpose != store.FetchUpdate {
		writeError(w, http.StatusConflict, msgNotUpdateCheck)
		return
	}
	held, ok := d.readHeld(w, r)
	if !ok {
		return
	}
	installed, err := d.Store.InstalledFrom(ctx, ls.sc, installedSource(f))
	if err != nil {
		d.failed(w, r, "reading the installed skills", err)
		return
	}
	byName := map[string]skillUpdate{}
	for _, u := range matchUpdates(f, installed) {
		byName[u.view.Name] = u
	}

	out := make([]SkillFetchResultView, 0, len(names))
	updated := 0
	for _, name := range names {
		res := SkillFetchResultView{Name: name}
		u, found := byName[name]
		switch {
		case !found:
			res.Error = msgNotInstalled
		case u.view.State == msgRemovedAtSrc || u.view.State == msgRenamedAtSrc:
			res.Error = u.view.State
		default:
			res.Error = skillRefusal(u.file, name, held)
		}
		if res.Error != "" {
			out = append(out, res)
			continue
		}
		src := fetchedSource(f, u.file.Path)
		if u.view.State == updateSame && *u.installed.Source == src {
			res.OK = true // nothing to save: same text, ref and commit
			out = append(out, res)
			continue
		}
		version, err := d.Store.UpdateInstalledSkill(ctx, ls.sc, name, u.file.Content, skillActor(se), src, d.now())
		switch {
		case errors.Is(err, store.ErrSkillNotFound):
			res.Error = msgSkillGone
		case err != nil:
			d.Log.Error("dashboard: updating a skill failed", ls.logAttrs("skill", name, "error", err.Error())...)
			res.Error = msgWriteFailed
		default:
			res.OK = true
			updated++
			d.Log.Info("dashboard: skill updated from its source", ls.logAttrs("skill", name, "version", version, "fetch", f.ID, "by", se.Username)...)
			d.auditSkill(r, "skill_source_updated", ls.audited(name),
				fmt.Sprintf("v%d -> v%d from %s", u.installed.Version, version, fetchOrigin(f)))
		}
		out = append(out, res)
	}
	if updated > 0 {
		d.inputs.invalidate()
		if ls.isTeam() {
			d.recheckTeamRepos(r, ls)
		} else {
			d.recheckAll()
		}
	}
	writeJSON(w, http.StatusOK, out)
}
