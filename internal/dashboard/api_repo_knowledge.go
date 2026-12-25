package dashboard

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/forge"
	"github.com/gopaytech/pergent.sh/internal/knowledge"
	"github.com/gopaytech/pergent.sh/internal/mcp"
	"github.com/gopaytech/pergent.sh/internal/settings"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// The knowledge base of one repository: which sources and tools of its owner
// team are on, and a Test with a link, which reads as a review would. Anyone
// who sees the repository reads the switches, and nothing of a source's URL or
// header. A switch and a Test are for admins and maintainers of the owner team.

const (
	// repoVisibilityTimeout is how long the platform has to say who may read a
	// repository.
	repoVisibilityTimeout = 5 * time.Second

	msgRepoKnowledgeWrite   = "only admins and maintainers of the repository's owner team change its knowledge base"
	msgBadRepoKnowledge     = `the body must be {"source": ..., "tool": ..., "on": ...}`
	msgBadRepoKnowledgeTest = `the body must be {"link": ...}`
	msgSwitchGone           = "reload the page: this source or tool is gone"

	// Why nothing is read in a repository; knowledge.NotePublic is one more.
	noteNoOwner      = "This repository has no owner team, so it uses no source."
	noteNoVisibility = "could not check the repository's visibility"
)

// visibilityReader is a RepoSource that also says who may read a repository;
// the forge of an instance is one.
type visibilityReader interface {
	Visibility(ctx context.Context, repo string) (forge.Visibility, error)
}

// knowledgeVisibilityNote is why the visibility of repo lets nothing be read,
// or "": only a private or an internal repository is read. What the platform
// does not say reads nothing.
func (d *Dashboard) knowledgeVisibilityNote(ctx context.Context, repo settings.Effective) string {
	src, _ := d.sources.Get(repo.Instance)
	reader, ok := src.(visibilityReader)
	if !ok {
		return noteNoVisibility
	}
	ctx, cancel := context.WithTimeout(ctx, repoVisibilityTimeout)
	defer cancel()
	vis, err := reader.Visibility(ctx, repo.Project)
	if err != nil {
		d.Log.Warn("dashboard: reading a repository's visibility failed", "instance", repo.Instance, "project", repo.Project,
			"error", d.registry.Redact(err.Error()))
		return noteNoVisibility
	}
	switch vis {
	case forge.VisPrivate, forge.VisInternal:
		return ""
	case forge.VisPublic:
		return knowledge.NotePublic
	}
	return noteNoVisibility
}

// editsRepoKnowledge reports whether se may switch and test the knowledge base
// of a repository that team owner owns (0: none): an admin, or a maintainer of
// that team, as for the repository's review models.
func (d *Dashboard) editsRepoKnowledge(ctx context.Context, se Session, owner int64) (bool, error) {
	if se.Admin {
		return true, nil
	}
	return d.maintainsTeam(ctx, se, owner)
}

// repoSources is what the knowledge base of a repository is made of: its owner
// team, the sources that the team's repositories use, the team's own first,
// and what this repository switched off. With no owner team, team.ID is 0 and
// there is no source.
type repoSources struct {
	team    store.Team
	sources []store.KnowledgeSource
	off     knowledge.Off
}

// repoSources reads them for repo, which team owner owns (0: none).
func (d *Dashboard) repoSources(ctx context.Context, repo settings.Effective, owner int64) (repoSources, error) {
	if owner == 0 {
		return repoSources{}, nil
	}
	team, found, err := d.Store.Team(ctx, owner)
	if err != nil || !found { // else removed meanwhile
		return repoSources{}, err
	}
	sources, err := d.Store.KnowledgeSourcesFor(ctx, owner)
	if err != nil {
		return repoSources{}, err
	}
	off, err := d.Store.KnowledgeOff(ctx, repo.Instance, repo.Project)
	if err != nil {
		return repoSources{}, err
	}
	return repoSources{team: team, sources: sources, off: off}, nil
}

// --- GET .../knowledge ---

func (d *Dashboard) repositoryKnowledge(w http.ResponseWriter, r *http.Request, se Session, repo settings.Effective) {
	view, err := d.repoKnowledgeView(r.Context(), se, repo)
	if err != nil {
		d.failed(w, r, "reading the knowledge base of a repository", err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// repoKnowledgeView is the knowledge base of repo as se sees it.
func (d *Dashboard) repoKnowledgeView(ctx context.Context, se Session, repo settings.Effective) (RepoKnowledgeView, error) {
	owner, _, err := d.Store.OwnerTeam(ctx, repo.Instance, repo.Project)
	if err != nil {
		return RepoKnowledgeView{}, err
	}
	canEdit, err := d.editsRepoKnowledge(ctx, se, owner)
	if err != nil {
		return RepoKnowledgeView{}, err
	}
	rs, err := d.repoSources(ctx, repo, owner)
	if err != nil {
		return RepoKnowledgeView{}, err
	}
	return d.describeRepoKnowledge(ctx, repo, rs, canEdit), nil
}

// openSources are the stored sources as a lookup takes them, with their header
// values: never log one.
func (d *Dashboard) openSources(stored []store.KnowledgeSource) []knowledge.Source {
	out := make([]knowledge.Source, len(stored))
	for i, k := range stored {
		out[i] = k.Open(d.Auth.box.Open)
	}
	return out
}

// repoKnowledgeNote is why no review of repo reads a doc of its sources, or "".
// Too many tools come first, as in a review. The platform is asked for the
// visibility only after that.
func (d *Dashboard) repoKnowledgeNote(ctx context.Context, repo settings.Effective, rs repoSources) string {
	if _, err := knowledge.NewOffered(d.openSources(rs.sources), rs.off); err != nil {
		return err.Error() // only ErrTooManyTools, whose text is the note
	}
	return d.knowledgeVisibilityNote(ctx, repo)
}

// describeRepoKnowledge is the view of what was read for repo. The tools are
// counted, the platform is asked and the Job image is checked only when there is
// a source to read.
func (d *Dashboard) describeRepoKnowledge(ctx context.Context, repo settings.Effective, rs repoSources, canEdit bool) RepoKnowledgeView {
	v := RepoKnowledgeView{CanEdit: canEdit, Sources: []RepoKnowledgeSourceView{}}
	if rs.team.ID == 0 {
		v.Note = noteNoOwner
		return v
	}
	v.Team = &TeamRef{ID: rs.team.ID, Name: rs.team.Name}
	if len(rs.sources) == 0 {
		return v
	}
	v.Note = d.repoKnowledgeNote(ctx, repo, rs)
	v.ImageNote = config.KnowledgeBaseImageNote(d.cfg.Jobs.Image)
	for _, k := range rs.sources {
		sv := RepoKnowledgeSourceView{ID: k.ID, Name: k.Name, Description: k.Description, Global: k.TeamID == 0,
			On: !rs.off[knowledge.Switch{Source: k.ID}], Reconnect: needsReconnect(k.Tools), Tools: make([]RepoKnowledgeToolView, 0, len(k.Tools))}
		for _, t := range k.Tools {
			sv.Tools = append(sv.Tools, RepoKnowledgeToolView{Name: t.Name, Description: t.Description,
				On: !rs.off[knowledge.Switch{Source: k.ID, Tool: t.Name}]})
		}
		v.Sources = append(v.Sources, sv)
	}
	return v
}

// --- the writes ---

// repoKnowledgeTarget is the repository of a switch or a Test, with its owner
// team (0: none): 404 when the session doesn't see it, 403 when it may not
// (editsRepoKnowledge). A repository of the config file is one too. ok is
// false when it answered.
func (d *Dashboard) repoKnowledgeTarget(w http.ResponseWriter, r *http.Request, suffix string) (repo settings.Effective, owner int64, ok bool) {
	ctx := r.Context()
	repo, ok = d.targetAny(w, r, suffix, RoleViewer)
	if !ok {
		return repo, 0, false
	}
	owner, _, err := d.Store.OwnerTeam(ctx, repo.Instance, repo.Project)
	if err != nil {
		d.failed(w, r, "reading the owner team", err)
		return repo, 0, false
	}
	may, err := d.editsRepoKnowledge(ctx, session(r), owner)
	if err != nil {
		d.failed(w, r, "reading the owner team", err)
		return repo, 0, false
	}
	if !may {
		msg := msgRepoKnowledgeWrite
		if owner == 0 {
			msg = noteNoOwner
		}
		writeError(w, http.StatusForbidden, msg)
		return repo, 0, false
	}
	return repo, owner, true
}

// --- PUT .../knowledge ---

// shownSwitches are the switches that the page of a repository with these
// sources shows: each source, and each tool that it offers now.
func shownSwitches(sources []store.KnowledgeSource) []knowledge.Switch {
	var out []knowledge.Switch
	for _, k := range sources {
		out = append(out, knowledge.Switch{Source: k.ID})
		for _, t := range k.Tools {
			out = append(out, knowledge.Switch{Source: k.ID, Tool: t.Name})
		}
	}
	return out
}

// switchInput is the switch that the body of a save names, and its new value.
// It is false when a field is missing or null.
func switchInput(in RepoKnowledgeInput) (sw knowledge.Switch, on, ok bool) {
	if in.Source == nil || in.Tool == nil || in.On == nil {
		return knowledge.Switch{}, false, false
	}
	return knowledge.Switch{Source: *in.Source, Tool: *in.Tool}, *in.On, true
}

// sourceLabel names a source that a repository of team uses, as the audit log
// of the sources does (knowledgeScope.label).
func sourceLabel(k store.KnowledgeSource, team store.Team) string {
	sc := knowledgeScope{}
	if k.TeamID != 0 {
		sc.team = team
	}
	return sc.label(k.Name)
}

// switchChanges names, for the audit log, what a save switched off and on of
// the sources and their tools, or "" when it changed nothing.
func switchChanges(sources []store.KnowledgeSource, team store.Team, before, after knowledge.Off) string {
	var off, on []string
	for _, k := range sources {
		change := func(tool, name string) {
			sw := knowledge.Switch{Source: k.ID, Tool: tool}
			switch {
			case before[sw] == after[sw]:
			case after[sw]:
				off = append(off, name)
			default:
				on = append(on, name)
			}
		}
		label := sourceLabel(k, team)
		change("", label)
		for _, t := range k.Tools {
			change(t.Name, label+" tool="+t.Name)
		}
	}
	var parts []string
	if len(off) > 0 {
		parts = append(parts, "off: "+strings.Join(off, ", "))
	}
	if len(on) > 0 {
		parts = append(parts, "on: "+strings.Join(on, ", "))
	}
	return strings.Join(parts, "; ")
}

// putRepoKnowledge switches one source or tool off or on: one that the page
// shows, of a source that applies to the repository now. Every other switch
// stays as it is stored, also one that another person changed since the page
// was read.
func (d *Dashboard) putRepoKnowledge(w http.ResponseWriter, r *http.Request) {
	ctx, se := r.Context(), session(r)
	repo, owner, ok := d.repoKnowledgeTarget(w, r, "/knowledge")
	if !ok {
		return
	}
	var in RepoKnowledgeInput
	err := decodeStrict(r, &in)
	sw, on, named := switchInput(in)
	if err != nil || !named {
		writeError(w, http.StatusBadRequest, msgBadRepoKnowledge)
		return
	}
	rs, err := d.repoSources(ctx, repo, owner)
	if err != nil {
		d.failed(w, r, "reading the knowledge base of a repository", err)
		return
	}
	if !slices.Contains(shownSwitches(rs.sources), sw) {
		writeError(w, http.StatusBadRequest, msgSwitchGone)
		return
	}
	before, after, err := d.Store.SetKnowledgeOff(ctx, repo.Instance, repo.Project, []knowledge.Switch{sw}, knowledge.Off{sw: !on})
	if err != nil {
		d.Log.Error("dashboard: switching knowledge sources failed", "instance", repo.Instance, "project", repo.Project, "error", err.Error())
		writeError(w, http.StatusInternalServerError, msgWriteFailed)
		return
	}
	// From what the store saw, as another save may have come first.
	if changes := switchChanges(rs.sources, rs.team, before, after); changes != "" {
		d.Log.Info("dashboard: knowledge switches changed", "instance", repo.Instance, "project", repo.Project, "by", se.Username)
		d.audit(ctx, se, "knowledge_repo_changed", repo.Instance, repo.Project, changes)
	}
	d.repositoryKnowledge(w, r, se, repo)
}

// --- POST .../knowledge/test ---

// testRepoKnowledge reads one link with the stored sources and switches of the
// repository. It stores nothing but an audit entry, without the text.
func (d *Dashboard) testRepoKnowledge(w http.ResponseWriter, r *http.Request) {
	ctx, se := r.Context(), session(r)
	repo, owner, ok := d.repoKnowledgeTarget(w, r, "/knowledge/test")
	if !ok {
		return
	}
	var in RepoKnowledgeTestInput
	if err := decodeStrict(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, msgBadRepoKnowledgeTest)
		return
	}
	link := strings.TrimSpace(in.Link)
	if !slices.Equal(knowledge.Links(link, ""), []string{link}) {
		writeError(w, http.StatusBadRequest, msgOneLink)
		return
	}
	release, ok := d.startModelTest(se.AccountID)
	if !ok {
		writeError(w, http.StatusTooManyRequests, msgTestRunning)
		return
	}
	defer release()
	rs, err := d.repoSources(ctx, repo, owner)
	if err != nil {
		d.failed(w, r, "reading the knowledge base of a repository", err)
		return
	}
	sources := d.openSources(rs.sources)
	note := ""
	if len(sources) > 0 {
		note = d.knowledgeVisibilityNote(ctx, repo)
	}
	view := mcp.ViewSaved
	if se.Admin {
		view = mcp.ViewAdmin
	}

	start := time.Now()
	row, text := d.testRepoLink(ctx, sources, rs.off, note, link, view)
	row = knowledge.Redact([]knowledge.Row{row}, d.registry.Redact)[0]

	detail := "link=" + row.Link + ", result=" + string(row.Result)
	if i := slices.IndexFunc(rs.sources, func(k store.KnowledgeSource) bool { return k.ID == row.SourceID }); i >= 0 {
		detail = sourceLabel(rs.sources[i], rs.team) + ", tool=" + row.Tool + ", " + detail
	}
	d.Log.Info("dashboard: knowledge tested on a repository", "instance", repo.Instance, "project", repo.Project,
		"source_id", row.SourceID, "result", string(row.Result), "by", se.Username)
	d.audit(ctx, se, "knowledge_tested", repo.Instance, repo.Project, detail)
	writeJSON(w, http.StatusOK, KnowledgeTestView{Result: string(row.Result), Reason: row.Reason, Source: row.Source, Tool: row.Tool,
		Name: row.Name, Chars: row.Chars, Text: d.registry.Redact(text), MS: time.Since(start).Milliseconds()})
}

// testRepoLink reads link as a review of a repository with these sources and
// switches would. With a note nothing is read there: the link is off for that
// reason, and no server is asked.
func (d *Dashboard) testRepoLink(ctx context.Context, sources []knowledge.Source, off knowledge.Off, note, link string, view mcp.View) (knowledge.Row, string) {
	links := []string{link}
	if note != "" {
		// A plan with no source cuts the link as a row keeps it.
		row := knowledge.NewPlan(links, nil, nil).Rows()[0]
		row.Result, row.Reason = knowledge.ResultOff, note
		return row, ""
	}
	ctx, cancel := context.WithTimeout(ctx, knowledgeTestLimit+knowledgeCloseGrace)
	defer cancel()
	return d.readPlan(ctx, knowledge.NewPlan(links, sources, off), view)
}

// readPlan reads the plan of one link, within the time of a Test.
func (d *Dashboard) readPlan(ctx context.Context, plan *knowledge.Plan, view mcp.View) (row knowledge.Row, text string) {
	reader := knowledge.Reader{MCP: d.mcp, Now: d.now, View: view, Limit: knowledgeTestLimit, Redact: d.registry.Redact}
	if docs := reader.Read(ctx, plan); len(docs) > 0 {
		text = docs[0].Text
	}
	return plan.Rows()[0], text
}

// --- what a review read ---

// runKnowledgeView is what a run's page shows of the knowledge base: nil for a
// run with neither a row nor a note.
func runKnowledgeView(rows []knowledge.Row, note string) *RunKnowledgeView {
	if len(rows) == 0 && note == "" {
		return nil
	}
	v := &RunKnowledgeView{Note: note, Calls: make([]RunKnowledgeCallView, 0, len(rows))}
	for _, r := range rows {
		v.Calls = append(v.Calls, RunKnowledgeCallView{Link: r.Link, Source: r.Source, Tool: r.Tool, Arguments: r.Arguments, Name: r.Name,
			Result: string(r.Result), Chars: r.Chars, Reason: r.Reason})
	}
	return v
}
