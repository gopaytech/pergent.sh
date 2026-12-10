package dashboard

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/gopaytech/pergent.sh/internal/inputs"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// libScope is the library a skill handler works on: the global library, or
// a team's own skills (team is the zero Team for the global library).
type libScope struct {
	sc   store.SkillScope
	team store.Team
}

// globalScope is the global library's libScope.
var globalScope = libScope{sc: store.GlobalLibrary}

func (ls libScope) isTeam() bool { return ls.sc.Team != 0 }

// showRepo says whether se sees the repository an installed skill of ls was
// read from: admins always, and every member for a team's own skills (the
// team installs only from repositories it owns).
func (ls libScope) showRepo(se Session) bool { return se.Admin || ls.isTeam() }

// audited is how a skill of ls is named in an audit entry's detail: a team's
// skill is led by `team=<team name> `.
func (ls libScope) audited(name string) string {
	if ls.isTeam() {
		return "team=" + ls.team.Name + " " + name
	}
	return name
}

// logAttrs is a log line's attributes for a write of ls: a team's carries
// the team's ID too.
func (ls libScope) logAttrs(attrs ...any) []any {
	if ls.isTeam() {
		return append(attrs, "team", ls.team.ID)
	}
	return attrs
}

// globalLib serves h on the global library: the admin and read routes of
// /api/skills and /api/admin/skills.
func (d *Dashboard) globalLib(h func(http.ResponseWriter, *http.Request, libScope)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { h(w, r, globalScope) }
}

// libraryDefaults is the default skill list when ls is the global library; a
// team's skills are never on it (nil).
func (d *Dashboard) libraryDefaults(w http.ResponseWriter, r *http.Request, ls libScope) (names []string, ok bool) {
	if ls.isTeam() {
		return nil, true
	}
	def, err := d.Store.RepoDefaults(r.Context())
	if err != nil {
		d.failed(w, r, "reading the defaults", err)
		return nil, false
	}
	return def.Skills, true
}

// --- GET /api/skills, /api/skills/{name} and /api/skills/{name}/versions/{v} ---
//
// Every signed-in user reads the library and its history (D11); who wrote
// each version shows to admins only. A skill's text is for a <pre> or a
// <textarea>, never HTML. A team's skills are read the same way, by its
// members and admins, on /api/teams/{id}/skills.

func (d *Dashboard) skills(w http.ResponseWriter, r *http.Request, ls libScope) {
	ctx, se := r.Context(), session(r)
	list, err := d.Store.LibrarySkills(ctx, ls.sc)
	if err != nil {
		d.failed(w, r, "listing the skill library", err)
		return
	}
	def, ok := d.libraryDefaults(w, r, ls)
	if !ok {
		return
	}
	out := make([]LibrarySkillView, 0, len(list))
	for _, sk := range list {
		out = append(out, skillView(se, sk, slices.Contains(def, sk.Name), ls.showRepo(se)))
	}
	writeJSON(w, http.StatusOK, out)
}

func (d *Dashboard) skill(w http.ResponseWriter, r *http.Request, ls libScope) {
	ctx, se := r.Context(), session(r)
	name := r.PathValue("name")
	if !inputs.ValidName(name) {
		notFound(w)
		return
	}
	sk, versions, err := d.Store.LibrarySkill(ctx, ls.sc, name)
	if errors.Is(err, store.ErrSkillNotFound) {
		notFound(w)
		return
	}
	if err != nil {
		d.failed(w, r, "reading a skill", err)
		return
	}
	def, ok := d.libraryDefaults(w, r, ls)
	if !ok {
		return
	}
	view := SkillDetailView{LibrarySkillView: skillView(se, sk, slices.Contains(def, name), ls.showRepo(se)),
		Content: sk.Content, Versions: make([]SkillVersionView, 0, len(versions))}
	for _, v := range versions {
		view.Versions = append(view.Versions, versionView(se, v))
	}
	writeJSON(w, http.StatusOK, view)
}

func (d *Dashboard) skillVersion(w http.ResponseWriter, r *http.Request, ls libScope) {
	name := r.PathValue("name")
	n, err := strconv.Atoi(r.PathValue("v"))
	if !inputs.ValidName(name) || err != nil || n < 1 {
		notFound(w)
		return
	}
	v, err := d.Store.LibrarySkillVersion(r.Context(), ls.sc, name, n)
	if errors.Is(err, store.ErrSkillNotFound) {
		notFound(w)
		return
	}
	if err != nil {
		d.failed(w, r, "reading a skill version", err)
		return
	}
	writeJSON(w, http.StatusOK, SkillVersionDetailView{SkillVersionView: versionView(session(r), v), Content: v.Content})
}

// skillView is sk as se may see it: who last wrote it only for admins (D11),
// the source repository's path only when showRepo.
func skillView(se Session, sk store.LibrarySkill, inDefaults, showRepo bool) LibrarySkillView {
	v := LibrarySkillView{Name: sk.Name, Version: sk.Version, Size: sk.Size, UpdatedAt: sk.UpdatedAt.UTC(),
		InDefaults: inDefaults, Source: sourceView(sk.Source, showRepo)}
	if se.Admin {
		v.UpdatedBy = sk.UpdatedBy
	}
	return v
}

func versionView(se Session, v store.LibrarySkillVersion) SkillVersionView {
	out := SkillVersionView{Version: v.Version, At: v.At.UTC(), Commit: v.Commit}
	if se.Admin {
		out.Actor = v.Actor
	}
	return out
}

// sourceView hides the repository an instance skill was read from from
// everyone but admins (showRepo): the page says it is "a private repository
// on <instance>". A URL is public.
func sourceView(s *store.SkillSource, showRepo bool) *SkillSourceView {
	if s == nil {
		return nil
	}
	v := &SkillSourceView{Kind: s.Kind, Ref: s.Ref, Commit: s.Commit}
	switch s.Kind {
	case store.SourceKindInstance:
		v.Instance = s.Instance
		if showRepo {
			v.Repo, v.Path = s.Repo, s.Path
		} else {
			v.Hidden = true
		}
	case store.SourceKindURL:
		v.URL, v.Path = s.URL, s.Path
	}
	return v
}

// --- the library's limits on a save of a skill list ---

// msgSkillMissing is the 400 for a list entry that can't be had, when there
// is no store error to say whether the repository has an owner team.
func msgSkillMissing(name string) string {
	return store.MissingSkillMessage(name, false)
}

// skillMissing maps the store's "not in the library" error, from any save
// that names skills, to the 400's message naming the skill.
func skillMissing(err error) (string, bool) {
	if !errors.Is(err, store.ErrSkillNotFound) {
		return "", false
	}
	var missing *store.MissingSkillError
	if errors.As(err, &missing) {
		return store.MissingSkillMessage(missing.Name, missing.NoOwner), true
	}
	return "the skill is not in the skill library", true
}

// checkSkillBudget says (as the 400's message) when the texts of the named
// library skills alone are over what a review takes; "" when they fit. A
// name the library lacks counts for nothing: the save names it. An empty
// list picks nothing and always fits: the store reads a nil list as "the
// default list", which is not what clearing one means. repo is the
// repository whose list it is (its owner team's skills are what its team:
// entries name), nil for the default list.
func (d *Dashboard) checkSkillBudget(r *http.Request, repo *store.RepoRef, names []string) (msg string, err error) {
	if len(names) == 0 {
		return "", nil
	}
	total, err := d.Store.LibrarySize(r.Context(), repo, names)
	if err != nil {
		return "", err
	}
	return budgetMessage(total), nil
}

// budgetMessage is the 400's message for total bytes of library skills, ""
// when they fit.
func budgetMessage(total int) string {
	if total <= inputs.ConfigMapLimit {
		return ""
	}
	return fmt.Sprintf("the library skills come to %d KiB; a review takes at most %d KiB",
		(total+1023)/1024, inputs.ConfigMapLimit/1024)
}

// --- the library writes: POST/PUT/DELETE /api/admin/skills... ---
//
// Any admin writes the library (D3); a team's maintainers and admins write
// the team's own skills, through the same handlers on /api/teams/{id}/skills.
// Every write is checked as CheckSkill says and against the secrets
// pergent.sh holds (D7), is audited by the skill's name and version and
// never by its text (D10), and drops the kept inputs views, which list
// skills and their state.

const (
	// maxSkillBody bounds a skill write's body: a skill may be MaxSkillBytes,
	// and JSON can spell each byte in up to 6 (\u00XX). A skill over its own
	// limit is answered with the skill checks' message, not "too large".
	maxSkillBody = 1 << 20

	msgBadSkillBody     = `the body must be {"name": ..., "content": ..., "addToDefaults": true or false}`
	msgBadTeamSkillBody = `the body must be {"name": ..., "content": ...}`
	msgBadSkillEdit     = `the body must be {"content": ..., "version": the version you opened}`
	msgBadSkillCopy     = `the body must be {"name": the new name}`
	msgSkillNoText      = "the skill has no text"
	msgSkillSecret      = "the skill contains a secret pergent.sh holds"
	msgSkillExists      = "name already in the library"
	msgSkillStale       = "this skill changed since you opened it"
	msgSkillInstalled   = "an installed skill can't be edited; copy it"
	msgSkillInUse       = "the skill is in use: take it off the repositories and the default list that name it first"
	// msgTeamSkillInUse is a team skill's: the default list can't name one.
	msgTeamSkillInUse = "the skill is in use: take it off the repositories that name it first"
)

func msgLibraryFull() string {
	return fmt.Sprintf("the library holds %d skills, the most it can", inputs.MaxLibrarySkills)
}

func msgTeamLibraryFull() string {
	return fmt.Sprintf("this team holds %d skills, the most it can", inputs.MaxLibrarySkills)
}

func (d *Dashboard) skillWriteRoutes(mux *http.ServeMux) {
	d.adminRoute(mux, "POST /api/admin/skills", d.globalLib(d.createSkill))
	d.adminRoute(mux, "PUT /api/admin/skills/{name}", d.globalLib(d.updateSkill))
	d.adminRoute(mux, "POST /api/admin/skills/{name}/copy", d.globalLib(d.copySkill))
	d.adminRoute(mux, "DELETE /api/admin/skills/{name}", d.globalLib(d.deleteSkill))
}

// auditSkill records a library write: the skill's name leads the detail,
// and the entry names no instance or project, so every admin sees it. A
// team's skill is named by ls.audited, so its detail starts `team=<name> `.
func (d *Dashboard) auditSkill(r *http.Request, action, name, detail string) {
	if detail != "" {
		name += ": " + detail
	}
	d.audit(r.Context(), session(r), action, "", "", name)
}

// skillActor is who a version is recorded as written by.
func skillActor(se Session) string {
	return actorLabel(se.Kind, se.Username)
}

// recheckTeamRepos asks readiness to re-judge the repositories a team owns
// whose list names a team: entry: a write of the team's skills changes what
// they resolve to. A failure to list them is logged; the write stands.
func (d *Dashboard) recheckTeamRepos(r *http.Request, ls libScope) {
	repos, err := d.Store.TeamSkillUsers(r.Context(), ls.sc.Team, "")
	if err != nil {
		d.Log.Error("dashboard: listing the repositories that name a team's skills failed", "team", ls.team.ID, "error", err.Error())
		return
	}
	for _, repo := range repos {
		d.recheck(repo.Instance, repo.Project)
	}
}

// refuseSkill answers 400 with why name and content can't be a library
// skill, and reports whether it did: the skill checks first, then the held
// secrets. The answer names no secret.
func (d *Dashboard) refuseSkill(w http.ResponseWriter, r *http.Request, name, content string) bool {
	if strings.TrimSpace(content) == "" {
		writeError(w, http.StatusBadRequest, msgSkillNoText)
		return true
	}
	if err := inputs.CheckSkill(name, []byte(content)); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return true
	}
	held, err := d.heldSecrets(r.Context())
	if err != nil {
		// Fail closed: with the secrets unknown nothing is saved. The answer
		// names no instance or field.
		d.Log.Error("dashboard: reading the held secrets for a skill check failed", "path", r.URL.Path, "error", err.Error())
		writeError(w, http.StatusInternalServerError, msgWriteFailed)
		return true
	}
	if inputs.ContainsSecret([]byte(content), held) {
		writeError(w, http.StatusBadRequest, msgSkillSecret)
		return true
	}
	return false
}

// createFailed answers a failed create of a skill: a taken name is 409, a
// full library (or team) 400, a team that is gone 404, anything else 500.
func (d *Dashboard) createFailed(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrSkillExists):
		writeError(w, http.StatusConflict, msgSkillExists)
	case errors.Is(err, store.ErrTeamLibraryFull):
		writeError(w, http.StatusBadRequest, msgTeamLibraryFull())
	case errors.Is(err, store.ErrLibraryFull):
		writeError(w, http.StatusBadRequest, msgLibraryFull())
	case errors.Is(err, store.ErrSkillNotFound):
		notFound(w)
	default:
		d.Log.Error("dashboard: creating a skill failed", "error", err.Error())
		writeError(w, http.StatusInternalServerError, msgWriteFailed)
	}
}

// createBody decodes a create's body: a team's has no addToDefaults (its
// skills are never on the default list), so the field is refused there.
func createBody(r *http.Request, ls libScope) (name, content string, addToDefaults bool, msg string) {
	if ls.isTeam() {
		var in struct {
			Name    string `json:"name"`
			Content string `json:"content"`
		}
		if decodeStrictLimit(r, &in, maxSkillBody) != nil {
			return "", "", false, msgBadTeamSkillBody
		}
		return in.Name, in.Content, false, ""
	}
	var in struct {
		Name          string `json:"name"`
		Content       string `json:"content"`
		AddToDefaults bool   `json:"addToDefaults"`
	}
	if decodeStrictLimit(r, &in, maxSkillBody) != nil {
		return "", "", false, msgBadSkillBody
	}
	return in.Name, in.Content, in.AddToDefaults, ""
}

func (d *Dashboard) createSkill(w http.ResponseWriter, r *http.Request, ls libScope) {
	ctx, se := r.Context(), session(r)
	name, content, addToDefaults, msg := createBody(r, ls)
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	if d.refuseSkill(w, r, name, content) {
		return
	}
	var defaults store.RepoDefaults
	if addToDefaults {
		// Over the budget the create is refused whole: nothing is written, and
		// the skill goes in with the box unticked.
		var err error
		if defaults, err = d.Store.RepoDefaults(ctx); err != nil {
			d.failed(w, r, "reading the defaults", err)
			return
		}
		var total int // an empty list is nil to LibrarySize, which would read the default list: also empty, but say so
		if len(defaults.Skills) > 0 {
			if total, err = d.Store.LibrarySize(ctx, nil, defaults.Skills); err != nil {
				d.failed(w, r, "checking the skill budget", err)
				return
			}
		}
		if msg := budgetMessage(total + len(content)); msg != "" {
			writeError(w, http.StatusBadRequest, msg)
			return
		}
	}
	version, err := d.Store.CreateLibrarySkill(ctx, ls.sc, store.NewSkill{Name: name, Content: content,
		Actor: skillActor(se), At: d.now()})
	if err != nil {
		d.createFailed(w, err)
		return
	}
	d.inputs.invalidate()
	d.Log.Info("dashboard: skill created", ls.logAttrs("skill", name, "version", version, "by", se.Username)...)
	d.auditSkill(r, "skill_created", ls.audited(name), "v"+strconv.Itoa(version))
	if ls.isTeam() {
		d.recheckTeamRepos(r, ls)
	}
	if addToDefaults {
		if err := d.Store.AddDefaultSkills(ctx, []string{name}); err != nil {
			// The skill is in the library already; it can be added from Settings.
			d.Log.Error("dashboard: adding a new skill to the default skills failed", "skill", name, "error", err.Error())
			writeError(w, http.StatusInternalServerError, msgWriteFailed)
			return
		}
		d.inputs.invalidate()
		d.Log.Info("dashboard: defaults updated", "fields", []string{"skills"}, "by", se.Username)
		d.audit(ctx, se, "defaults_updated", "", "", "skills")
		d.recheck("", "")
	}
	writeJSON(w, http.StatusCreated, SkillWrittenView{Version: version})
}

func (d *Dashboard) updateSkill(w http.ResponseWriter, r *http.Request, ls libScope) {
	ctx, se := r.Context(), session(r)
	name := r.PathValue("name")
	if !inputs.ValidName(name) {
		notFound(w)
		return
	}
	var in struct {
		Content string `json:"content"`
		Version int    `json:"version"`
	}
	if decodeStrictLimit(r, &in, maxSkillBody) != nil || in.Version < 1 {
		writeError(w, http.StatusBadRequest, msgBadSkillEdit)
		return
	}
	if d.refuseSkill(w, r, name, in.Content) {
		return
	}
	version, err := d.Store.UpdateLibrarySkill(ctx, ls.sc, name, in.Content, skillActor(se), in.Version, d.now())
	switch {
	case errors.Is(err, store.ErrSkillNotFound):
		notFound(w)
		return
	case errors.Is(err, store.ErrStaleVersion):
		writeError(w, http.StatusConflict, msgSkillStale)
		return
	case errors.Is(err, store.ErrSkillInstalled):
		writeError(w, http.StatusConflict, msgSkillInstalled)
		return
	case err != nil:
		d.Log.Error("dashboard: saving a skill failed", "skill", name, "error", err.Error())
		writeError(w, http.StatusInternalServerError, msgWriteFailed)
		return
	}
	d.inputs.invalidate()
	d.Log.Info("dashboard: skill updated", ls.logAttrs("skill", name, "version", version, "by", se.Username)...)
	d.auditSkill(r, "skill_updated", ls.audited(name), fmt.Sprintf("v%d -> v%d", in.Version, version))
	if ls.isTeam() {
		d.recheckTeamRepos(r, ls)
	} else {
		d.recheckAll()
	}
	writeJSON(w, http.StatusOK, SkillWrittenView{Version: version})
}

// copySkill copies a skill of ls into ls under a new name.
func (d *Dashboard) copySkill(w http.ResponseWriter, r *http.Request, ls libScope) {
	d.copyInto(w, r, ls, ls.sc)
}

// copyFromLibrary copies a skill of the global library into the team ls
// under a new name: a skill the team writes and edits, whatever the
// original's source.
func (d *Dashboard) copyFromLibrary(w http.ResponseWriter, r *http.Request, ls libScope) {
	d.copyInto(w, r, ls, store.GlobalLibrary)
}

// copyInto saves the skill {name} of from as a new skill of ls named by the
// body, with its frontmatter name set to the new one. The copy is written in
// the dashboard (no source), so it can be edited.
func (d *Dashboard) copyInto(w http.ResponseWriter, r *http.Request, ls libScope, from store.SkillScope) {
	ctx, se := r.Context(), session(r)
	fromName := r.PathValue("name")
	if !inputs.ValidName(fromName) {
		notFound(w)
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if decodeStrict(r, &in) != nil {
		writeError(w, http.StatusBadRequest, msgBadSkillCopy)
		return
	}
	src, _, err := d.Store.LibrarySkill(ctx, from, fromName)
	if errors.Is(err, store.ErrSkillNotFound) {
		notFound(w)
		return
	}
	if err != nil {
		d.failed(w, r, "reading a skill", err)
		return
	}
	content := withFrontmatterName(src.Content, in.Name)
	if d.refuseSkill(w, r, in.Name, content) {
		return
	}
	version, err := d.Store.CreateLibrarySkill(ctx, ls.sc, store.NewSkill{Name: in.Name, Content: content,
		Actor: skillActor(se), At: d.now()})
	if err != nil {
		d.createFailed(w, err)
		return
	}
	d.inputs.invalidate()
	d.Log.Info("dashboard: skill copied", ls.logAttrs("skill", in.Name, "from", fromName, "by", se.Username)...)
	origin := "from " + fromName
	if from != ls.sc {
		origin = "from the library's " + fromName
	}
	d.auditSkill(r, "skill_copied", ls.audited(in.Name), origin)
	if ls.isTeam() {
		d.recheckTeamRepos(r, ls)
	}
	writeJSON(w, http.StatusCreated, SkillWrittenView{Version: version})
}

func (d *Dashboard) deleteSkill(w http.ResponseWriter, r *http.Request, ls libScope) {
	ctx, se := r.Context(), session(r)
	name := r.PathValue("name")
	if !inputs.ValidName(name) {
		notFound(w)
		return
	}
	// A config file can't name a team skill, so only the global library has
	// config repositories to count.
	var configRepos []store.RepoRef
	if !ls.isTeam() {
		configRepos = d.configReposNaming(name)
	}
	err := d.Store.DeleteLibrarySkill(ctx, ls.sc, name, configRepos)
	var inUse *store.SkillInUseError
	switch {
	case errors.As(err, &inUse):
		v := skillInUseView(inUse)
		if ls.isTeam() {
			v.Error = msgTeamSkillInUse
		}
		writeJSON(w, http.StatusConflict, v)
		return
	case errors.Is(err, store.ErrSkillNotFound):
		notFound(w)
		return
	case err != nil:
		d.Log.Error("dashboard: deleting a skill failed", "skill", name, "error", err.Error())
		writeError(w, http.StatusInternalServerError, msgWriteFailed)
		return
	}
	d.inputs.invalidate()
	d.Log.Info("dashboard: skill deleted", ls.logAttrs("skill", name, "by", se.Username)...)
	d.auditSkill(r, "skill_deleted", ls.audited(name), "")
	if ls.isTeam() {
		d.recheckTeamRepos(r, ls)
	}
	w.WriteHeader(http.StatusNoContent)
}

// configReposNaming lists the repositories of the config file whose own
// skills list names the skill. (The default list is the store's to say.)
func (d *Dashboard) configReposNaming(name string) []store.RepoRef {
	var out []store.RepoRef
	for _, repo := range d.cfg.Repositories {
		if !slices.Contains(repo.Skills, name) {
			continue
		}
		instance := repo.GitLab
		if repo.GitHub != "" {
			instance = repo.GitHub
		}
		out = append(out, store.RepoRef{Instance: instance, Project: repo.Project})
	}
	return out
}

// skillInUseView is the 409's body: every repository that names the skill,
// by instance and project. Only an admin deletes a global skill, and an
// admin sees every repository, so none is left out. A team skill's lists
// only the repositories the team owns, which its maintainers see.
func skillInUseView(e *store.SkillInUseError) SkillInUseView {
	v := SkillInUseView{Error: msgSkillInUse, Repositories: []SkillUserRepoView{}, InDefaults: e.InDefaults}
	for _, repo := range e.Repos {
		v.Repositories = append(v.Repositories, SkillUserRepoView{Instance: repo.Instance, Project: repo.Project})
	}
	slices.SortFunc(v.Repositories, func(a, b SkillUserRepoView) int {
		return strings.Compare(a.Instance+"\x00"+lower(a.Project), b.Instance+"\x00"+lower(b.Project))
	})
	return v
}

// withFrontmatterName is content with the `name` of its frontmatter set to
// name, quoted so a name like 1.5 stays text. Content without a frontmatter
// name is returned as it is: the name is optional (D4). A name line the
// skill checks still disagree with is caught by them, after.
func withFrontmatterName(content, name string) string {
	if !strings.HasPrefix(content, "---\n") && !strings.HasPrefix(content, "---\r\n") {
		return content
	}
	lines := strings.SplitAfter(content, "\n")
	for i := 1; i < len(lines); i++ {
		bare := strings.TrimRight(lines[i], "\r\n")
		if bare == "---" {
			break
		}
		if strings.HasPrefix(bare, "name:") {
			lines[i] = `name: "` + name + `"` + lines[i][len(bare):]
			return strings.Join(lines, "")
		}
	}
	return content
}
