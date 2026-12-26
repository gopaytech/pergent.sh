package dashboard

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gopaytech/pergent.sh/internal/chain"
	"github.com/gopaytech/pergent.sh/internal/knowledge"
	"github.com/gopaytech/pergent.sh/internal/mcp"
	"github.com/gopaytech/pergent.sh/internal/quota"
	"github.com/gopaytech/pergent.sh/internal/settings"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/toolcall"
)

// The Test of the knowledge base: a person types what an MR description would
// say, and the model looks up the docs of it as before a review, with the same
// code (knowledge.Lookup). It is on a repository, with its sources, its switches
// and its review models, or on the form of a source. It uses tokens of a model,
// so it is refused when a limit is reached, and it counts toward them all.

const (
	// knowledgeTestLimit is the time of a whole Test, as a review's lookup has it.
	knowledgeTestLimit = 120 * time.Second
	// knowledgeTestConnection is how long the connection of a Test lives. The
	// rest is for closing the sessions, storing the tokens and the answer.
	knowledgeTestConnection = 130 * time.Second
	// testTokensLimit is the time to store the tokens of a Test.
	testTokensLimit = 5 * time.Second

	maxTestText = 16 << 10
	// maxRepoTestBody has room for a text of which JSON writes each byte with 6.
	maxRepoTestBody = 6*maxTestText + 1<<10

	msgTestText       = "type what an MR description would say, at most 16 KiB"
	msgTestNoTool     = "tick at least one tool to test"
	msgNoTestEntry    = "there is no model entry to test with"
	msgTestOverLimit  = "the test needs the model, and a limit is reached: "
	msgTestNotStored  = "this repository is not set up yet: switch it on, or try again in a minute"
	msgTestStopped    = "pergent.sh is restarting: run the test again in a minute"
	noteNoSource      = "This repository has no source"
	noteNoTool        = "No tool can be used here: switch one on, or connect and save its source again"
	repoQuotaUsed     = "repository quota used up"
	instanceQuotaUsed = "instance quota used up"
)

// checkTestText is why text can't be tested, or "".
func checkTestText(text string) string {
	if strings.TrimSpace(text) == "" || len(text) > maxTestText {
		return msgTestText
	}
	return ""
}

// longTest is r with the time of a Test, which also ends when pergent.sh stops:
// its tokens must be stored before the process is gone. It moves the deadlines
// of the connection: the server's WriteTimeout would cut the answer at 60
// seconds, and its ReadTimeout would cancel the request.
func (d *Dashboard) longTest(w http.ResponseWriter, r *http.Request) (*http.Request, context.CancelFunc) {
	deadline := time.Now().Add(knowledgeTestConnection)
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(deadline)
	_ = rc.SetReadDeadline(deadline)
	ctx, cancel := context.WithTimeout(r.Context(), knowledgeTestLimit)
	stop := context.AfterFunc(d.stopping, cancel)
	return r.WithContext(ctx), func() { stop(); cancel() }
}

// --- which entry, and for whom ---

// testModel is the model of a Test. usage says for whom the Test is made: the
// repository, or the team of a source.
type testModel struct {
	entry chain.Decision
	usage store.LookupUsage
}

// testEntry is the first entry of the chain of in that is there and works.
// refusal is why there is none, or "". Unlike a review, a Test does not go past
// an entry that a limit stops.
func testEntry(in chain.Input) (entry chain.Decision, refusal string) {
	entry = chain.Resolve(in)
	for _, skip := range entry.Skips {
		switch skip.Reason {
		case chain.ReasonInstanceQuota:
			return entry, msgTestOverLimit + instanceQuotaUsed
		case chain.ReasonModelLimit, chain.ReasonTeamLimit:
			return entry, msgTestOverLimit + chain.ReasonWords(skip.Reason)
		}
	}
	if !entry.Runs() {
		return entry, msgNoTestEntry
	}
	return entry, ""
}

// sourceTestModel is the model for a source of team, or with 0 for a global one:
// the first of the team's review models, or else the first global one. A source
// has no repository, so no quota of one applies, nor one of an instance.
func (d *Dashboard) sourceTestModel(ctx context.Context, team int64) (m testModel, refusal string, err error) {
	in, err := d.chainEntries(ctx)
	if err != nil {
		return m, "", err
	}
	in.OwnerTeam = team
	if team != 0 {
		c, _, err := d.Store.ChainOf(ctx, store.ChainA, store.ScopeTeam, team, "", "")
		if err != nil {
			return m, "", err
		}
		in.Scope, in.Refs = store.ScopeTeam, c.Entries
	}
	if len(in.Refs) == 0 {
		in.Scope = store.ScopeGlobal
		if in.Refs, err = chain.GlobalChain(ctx, d.Store, d.registry); err != nil {
			return m, "", err
		}
	}
	if err := d.chainViewLimits(ctx, &in, team); err != nil {
		return m, "", err
	}
	m.usage.Team = team
	m.entry, refusal = testEntry(in)
	return m, refusal, nil
}

// repoTestModel is the first model of the review chain of repo.
func (d *Dashboard) repoTestModel(ctx context.Context, se Session, repo settings.Effective) (m testModel, refusal string, err error) {
	projectID, found, err := d.projectID(ctx, se, repo.Instance, repo.Project)
	if err != nil {
		return m, "", err
	}
	if !found { // the quota of the repository could not count the tokens
		return m, msgTestNotStored, nil
	}
	m.usage.MR, m.usage.ProjectPath = store.MRKey{Instance: repo.Instance, ProjectID: projectID}, repo.Project
	now := d.now()
	repoUsedUp, instanceUsedUp, err := quota.Check(ctx, d.Store, now, repo.Instance, projectID, repo)
	if err != nil {
		return m, "", err
	}
	if repoUsedUp {
		return m, msgTestOverLimit + repoQuotaUsed, nil
	}
	in, err := chain.Load(ctx, d.Store, d.registry, now, store.Run{}, repo)
	if err != nil {
		return m, "", err
	}
	in.InstanceQuotaUsedUp = instanceUsedUp
	m.entry, refusal = testEntry(in)
	return m, refusal, nil
}

// --- the lookup ---

// askTest lets the model of entry find the docs that text refers to, as in the
// description of a change. view is whose error texts the calls get.
func (d *Dashboard) askTest(ctx context.Context, text string, offered knowledge.Offered, entry chain.Decision, view mcp.View) knowledge.Outcome {
	lookup := &knowledge.Lookup{Models: d.models, MCP: d.mcp, Now: d.now, View: view, Redact: d.registry.Redact, Log: d.Log}
	return lookup.Ask(ctx, knowledge.Text{Description: text}, offered, entry.Entry.LookupTarget(), entry.Ref.Source == store.SourceTeam)
}

// storeTestTokens stores what a Test used of m. ctx can have ended, because the
// browser went away or the time was over, and the tokens count all the same.
func (d *Dashboard) storeTestTokens(ctx context.Context, m testModel, used toolcall.Usage) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), testTokensLimit)
	defer cancel()
	u, entry := m.usage, m.entry.Entry
	u.Entry, u.Provider, u.Model, u.EntryTeam = m.entry.Ref, entry.LLM.Provider, entry.LLM.Model, entry.TeamID
	u.At, u.Usage = d.now(), used
	if err := d.addLookupUsage(ctx, u); err != nil {
		d.Log.Error("dashboard: the tokens of a knowledge test can't be stored, so no quota or limit counts them",
			"instance", u.MR.Instance, "project", u.ProjectPath, "team", u.Team, "error", d.registry.Redact(err.Error()))
	}
}

// usedTokens is u as a sum of the rows that are stored for it: a kind that the
// provider did not name is 0, and not known only when a report is missing
// (Store.AddLookupUsage).
func usedTokens(u toolcall.Usage) store.TokenSum {
	t := store.TokenSum{In: u.In, Out: u.Out}
	for _, kind := range []struct {
		from *int64
		to   *int64
	}{{u.CacheRead, &t.CacheRead}, {u.CacheWrite, &t.CacheWrite}, {u.Reasoning, &t.Reasoning}} {
		if kind.from != nil {
			*kind.to = *kind.from
		} else if u.Missing {
			t.Unknown = 1
		}
	}
	return t
}

// knowledgeTestView is the answer of a Test. The exact error of a model is for
// admins only. Where the note hides one, nobody else sees the tokens, because
// they would tell whether something answered: the rule of a review's page
// (lookupTokens).
func (d *Dashboard) knowledgeTestView(out knowledge.Outcome, entry string, admin bool) KnowledgeTestView {
	redact := d.registry.Redact
	v := KnowledgeTestView{Entry: entry, Note: out.Note, Calls: knowledgeCallViews(knowledge.Redact(out.Rows, redact)),
		Docs: make([]KnowledgeTestDocView, 0, len(out.Docs))}
	if admin && out.Admin != "" {
		v.Note = out.Admin
	}
	for _, doc := range out.Docs {
		row := knowledge.Redact([]knowledge.Row{doc.Row}, redact)[0]
		v.Docs = append(v.Docs, KnowledgeTestDocView{Name: row.Name, Source: row.Source, Tool: row.Tool, Text: redact(doc.Text)})
	}
	if out.Asked && (admin || out.Admin == "") {
		t := usageTokens(usedTokens(out.Usage))
		v.Tokens, v.TokensMissing = &t, out.Usage.Missing
	}
	return v
}

// testDetail is what the audit log keeps of the calls of a Test. label names a
// source by its ID. The arguments and the names of the docs are not in it: they
// can have words of the typed text or of a doc.
func testDetail(rows []knowledge.Row, label func(sourceID string) string) string {
	calls := make([]string, len(rows))
	for i, r := range rows {
		calls[i] = label(r.SourceID) + " tool=" + r.Tool + " result=" + string(r.Result)
	}
	return strings.Join(calls, ", ")
}

// knowledgeTest is a Test whose checks passed.
type knowledgeTest struct {
	started time.Time
	text    string
	offered knowledge.Offered
	note    string // why the model is not asked, or ""
	model   func(context.Context) (m testModel, refusal string, err error)
	view    mcp.View
	admin   bool
	// Of the audit entry: the repository, how it names a source, and what it
	// says when no tool was called.
	instance, project string
	label             func(sourceID string) string
	noCall            string
}

// lookUpTest asks the model of t, if t has no note, and stores the tokens. entry
// is the name of the model's entry. refusal is why it can't be asked, or "".
func (d *Dashboard) lookUpTest(ctx context.Context, t knowledgeTest) (out knowledge.Outcome, entry, refusal string, err error) {
	if t.note != "" {
		return knowledge.Outcome{Note: t.note}, "", "", nil
	}
	m, refusal, err := t.model(ctx)
	if err != nil || refusal != "" {
		return out, "", refusal, err
	}
	out = d.askTest(ctx, t.text, t.offered, m.entry, t.view)
	if out.Asked {
		d.storeTestTokens(ctx, m, out.Usage)
	}
	return out, entryLabel(m.entry.Entry), "", nil
}

// runKnowledgeTest makes the Test, stores the audit entry, and answers. A
// request that is refused has no entry.
func (d *Dashboard) runKnowledgeTest(w http.ResponseWriter, r *http.Request, t knowledgeTest) {
	ctx, se := r.Context(), session(r)
	out, entry, refusal, err := d.lookUpTest(ctx, t)
	if err != nil {
		d.failed(w, r, "reading the model of a knowledge test", err)
		return
	}
	if refusal != "" {
		writeError(w, http.StatusConflict, refusal)
		return
	}
	detail := t.noCall
	if len(out.Rows) > 0 {
		detail = testDetail(out.Rows, t.label)
	}
	d.Log.Info("dashboard: knowledge tested", "instance", t.instance, "project", t.project, "calls", len(out.Rows), "docs", len(out.Docs),
		"by", se.Username)
	d.audit(ctx, se, "knowledge_tested", t.instance, t.project, detail)
	if t.note == "" && !out.Ended && d.stopping.Err() != nil {
		writeError(w, http.StatusServiceUnavailable, msgTestStopped)
		return
	}
	v := d.knowledgeTestView(out, entry, t.admin)
	v.MS = time.Since(t.started).Milliseconds()
	writeJSON(w, http.StatusOK, v)
}

// --- POST .../knowledge/test of a source ---

// testKnowledge tests the source of a form, with its values and its tools as
// they are now. Nothing of the form is stored. The server passes the checks of a
// Save first.
func (d *Dashboard) testKnowledge(w http.ResponseWriter, r *http.Request, sc knowledgeScope) {
	var in KnowledgeTestInput
	if err := decodeStrictLimit(r, &in, maxKnowledgeBody); err != nil {
		writeError(w, http.StatusBadRequest, msgBadKnowledgeTest)
		return
	}
	msg := in.check(sc)
	if msg == "" {
		msg = checkTestText(in.Text)
	}
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	before, ok := d.storedKnowledge(w, r, sc, in.ID)
	if !ok {
		return
	}
	typed := in.savedTools(before)
	if len(typed) == 0 {
		writeError(w, http.StatusBadRequest, msgTestNoTool)
		return
	}
	e, release, ok := d.startKnowledge(w, r, in.KnowledgeConnectInput, before)
	if !ok {
		return
	}
	defer release()
	started := time.Now()
	r, cancel := d.longTest(w, r)
	defer cancel()

	view := sc.errorView(in.URL, before)
	server, ok := d.askForForm(w, r, sc, "test", e, view)
	if !ok {
		return
	}
	tools, err := offerTools(typed, server.tools)
	if err != nil {
		d.logKnowledge(r, sc, "test", e.URL, "refused")
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	d.logKnowledge(r, sc, "test", e.URL, "ok")

	label := sc.label(in.Name)
	t := knowledgeTest{started: started, text: in.Text, view: view, admin: sc.role == RoleAdmin,
		model: func(ctx context.Context) (testModel, string, error) { return d.sourceTestModel(ctx, sc.team.ID) },
		label: func(string) string { return label }, noCall: label + ", no call"}
	t.offered, err = knowledge.NewOffered([]knowledge.Source{{ID: before.ID, Name: in.Name, Description: in.Description,
		URL: e.URL, HeaderName: e.HeaderName, HeaderValue: e.HeaderValue, Tools: tools}}, nil)
	if err != nil {
		t.note = err.Error() // only ErrTooManyTools, whose text is the note
	}
	d.runKnowledgeTest(w, r, t)
}

// --- POST .../knowledge/test of a repository ---

// repoTestOffer is what a Test in repo may call. note is why no model is asked,
// or "". As in a review, the platform is asked for the visibility last.
func (d *Dashboard) repoTestOffer(ctx context.Context, repo settings.Effective, rs repoSources) (offered knowledge.Offered, note string) {
	switch {
	case rs.team.ID == 0:
		return offered, noteNoOwner
	case len(rs.sources) == 0:
		return offered, noteNoSource
	}
	offered, err := knowledge.NewOffered(d.openSources(rs.sources), rs.off)
	switch {
	case err != nil:
		return offered, err.Error() // only ErrTooManyTools, whose text is the note
	case offered.Empty():
		return offered, noteNoTool
	}
	return offered, d.knowledgeVisibilityNote(ctx, repo)
}

// testRepoKnowledge tests the stored sources and switches of the repository. A
// review also needs a new enough Job image. A Test does not, so that a source
// can be set up before the image is changed.
func (d *Dashboard) testRepoKnowledge(w http.ResponseWriter, r *http.Request) {
	se := session(r)
	repo, owner, ok := d.repoKnowledgeTarget(w, r, "/knowledge/test")
	if !ok {
		return
	}
	var in RepoKnowledgeTestInput
	if err := decodeStrictLimit(r, &in, maxRepoTestBody); err != nil {
		writeError(w, http.StatusBadRequest, msgBadRepoKnowledgeTest)
		return
	}
	if msg := checkTestText(in.Text); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	release, ok := d.startModelTest(se.AccountID)
	if !ok {
		writeError(w, http.StatusTooManyRequests, msgTestRunning)
		return
	}
	defer release()
	started := time.Now()
	r, cancel := d.longTest(w, r)
	defer cancel()

	rs, err := d.repoSources(r.Context(), repo, owner)
	if err != nil {
		d.failed(w, r, "reading the knowledge base of a repository", err)
		return
	}
	t := knowledgeTest{started: started, text: in.Text, view: mcp.ViewSaved, admin: se.Admin,
		model:    func(ctx context.Context) (testModel, string, error) { return d.repoTestModel(ctx, se, repo) },
		instance: repo.Instance, project: repo.Project, noCall: "no call",
		label: func(id string) string { // of a call, so it is one of these sources
			i := slices.IndexFunc(rs.sources, func(k store.KnowledgeSource) bool { return k.ID == id })
			return sourceLabel(rs.sources[i], rs.team)
		}}
	if se.Admin {
		t.view = mcp.ViewAdmin
	}
	t.offered, t.note = d.repoTestOffer(r.Context(), repo, rs)
	d.runKnowledgeTest(w, r, t)
}
