package engine

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/forge"
	"github.com/gopaytech/pergent.sh/internal/inputs"
	"github.com/gopaytech/pergent.sh/internal/knowledge"
	"github.com/gopaytech/pergent.sh/internal/mcp"
	"github.com/gopaytech/pergent.sh/internal/mcp/mcptest"
	"github.com/gopaytech/pergent.sh/internal/policy"
	"github.com/gopaytech/pergent.sh/internal/result"
	"github.com/gopaytech/pergent.sh/internal/settings"
	"github.com/gopaytech/pergent.sh/internal/store"
)

const (
	docLink   = "https://tracker.example.com/browse/PROJ-7"
	docText   = "The export must keep the old order of the columns."
	docHeader = "Bearer docs-header-example"
	// docAuthor is the GitLab user that writes the merge requests here.
	docAuthor = int64(9)
	// docsImage is the first pergent that reads knowledge-base.md.
	docsImage = "ghcr.io/gopaytech/pergent:v0.17.0"
)

// ---------------------------------------------------------------------------
// Without a database

// readerFunc is a KnowledgeReader of a test.
type readerFunc func(ctx context.Context, p *knowledge.Plan) []knowledge.Doc

func (f readerFunc) Read(ctx context.Context, p *knowledge.Plan) []knowledge.Doc { return f(ctx, p) }

// docsForge answers the two checks before a read at once, from memory.
type docsForge struct {
	forge.Forge
	visibility    func() (forge.Visibility, error)
	access        forge.Access
	accessErr     error
	accessChecked bool
}

func (f *docsForge) Visibility(context.Context, string) (forge.Visibility, error) {
	return f.visibility()
}

func (f *docsForge) AccessLevel(context.Context, int64, string, int64) (forge.Access, error) {
	f.accessChecked = true
	return f.access, f.accessErr
}

func isVisible(v forge.Visibility) func() (forge.Visibility, error) {
	return func() (forge.Visibility, error) { return v, nil }
}

// docPlan is a plan that reads docLink.
func docPlan() *knowledge.Plan {
	return knowledge.NewPlan([]string{docLink}, []knowledge.Source{{ID: "s", Name: "Tracker", Tools: []knowledge.Tool{docTool()}}}, nil)
}

func docTool() knowledge.Tool {
	return knowledge.Tool{
		Name: "getIssue", Patterns: []string{"https://tracker.example.com/browse/{key}"},
		Inputs: map[string]knowledge.Input{"key": {Text: "{key}", Type: "string"}},
	}
}

// docsDispatcher is a dispatcher of run-1 on an engine with no database.
func docsDispatcher(logs *strings.Builder, r KnowledgeReader) *dispatcher {
	now := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	e := &Engine{Config: &config.Config{}, Knowledge: r, Now: func() time.Time { return now }, Log: slog.New(slog.NewTextHandler(logs, nil))}
	return &dispatcher{e: e, run: store.Run{ID: "run-1", ProjectPath: testProjectPath}, log: e.Log, secrets: []string{testDeployToken}}
}

// Who waits holds a slot until the release or the deadline, and a read that is
// not done at its deadline ends there for good. [no database]
func TestKnowledgeReads(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	deadline := now.Add(65 * time.Second)
	var k knowledgeReads
	held := func(at time.Time, want int) {
		t.Helper()
		if got := k.held(at); got != want {
			t.Errorf("held = %d, want %d", got, want)
		}
	}
	if r, wait := k.take("run-1", "run-1", now); r != nil || !wait.IsZero() {
		t.Fatalf("take of nothing = %v, %v", r, wait)
	}

	slow, multi := k.add("run-1", deadline), k.add("run-2", deadline)
	k.wait(slow, "run-1", "run-1")
	k.wait(multi, "member-1", "run-2")
	k.wait(multi, "member-2", "run-2")
	k.wait(multi, "member-2", "run-2") // put back twice, but one slot
	held(now, 3)
	if due := k.due(); len(due) != 0 {
		t.Errorf("due before a read is done: %v", due)
	}

	// Claimed early, it takes a slot of its own, and waits on to the same time.
	if r, wait := k.take("run-1", "run-1", now); r != slow || !wait.Equal(deadline) {
		t.Errorf("take of a read in progress = %v, %v; want it, to wait to %v", r, wait, deadline)
	}
	held(now, 2)
	k.wait(slow, "run-1", "run-1")

	// Done, the reviewers go on, and hold their slots until they are released.
	k.finish(multi, knowledgeResult{file: []byte("docs")}, now)
	due := k.due()
	if len(due) != 1 || !slices.Equal(due[multi], []string{"run-2"}) {
		t.Errorf("due = %v; want run-2 once", due)
	}
	held(now, 3)
	k.released(multi)
	held(now, 1)
	if due := k.due(); len(due) != 0 {
		t.Errorf("due after the release: %v", due)
	}
	if r, wait := k.take("run-2", "member-1", now); r != multi || !wait.IsZero() || string(k.reviewerFile(r)) != "docs" {
		t.Errorf("a reviewer got %v, %v, %q", r, wait, k.reviewerFile(multi))
	}
	// A reviewer gets only what its run records and has.
	k.recorded(multi, false)
	if f := k.reviewerFile(multi); f != nil {
		t.Errorf("a reviewer got %q that its run could not record", f)
	}
	k.recorded(multi, true)
	if f := k.reviewerFile(multi); string(f) != "docs" {
		t.Errorf("a reviewer got %q after its run recorded the docs", f)
	}
	k.dropped("run-2")
	if f := k.reviewerFile(multi); f != nil {
		t.Errorf("a reviewer got %q that its run had no room for", f)
	}
	k.dropped("no-such-run")
	// A later attempt records the read again, and may have the room.
	k.recorded(multi, true)
	if f := k.reviewerFile(multi); string(f) != "docs" {
		t.Errorf("a reviewer got %q after a later attempt recorded the docs", f)
	}

	// At the deadline the slot is free, and what comes later is not used.
	held(deadline, 0)
	if r, wait := k.take("run-1", "run-1", deadline); r != slow || !wait.IsZero() {
		t.Errorf("take at the deadline = %v, %v; want it, with no wait", r, wait)
	}
	k.finish(slow, knowledgeResult{file: []byte("late")}, deadline)
	if got := k.resultOf(slow); got.file != nil || got.note != "No doc was read: the 60-second limit was reached" {
		t.Errorf("after the deadline: %+v", got)
	}

	// Each is forgotten an hour after its end, also one that nobody took.
	k.add("run-3", now.Add(time.Minute)) // never ends
	there := func(at time.Time, want ...string) {
		t.Helper()
		k.dropOld(at)
		for _, id := range []string{"run-1", "run-2", "run-3"} {
			if got := k.byReview[id] != nil; got != slices.Contains(want, id) {
				t.Errorf("at %s: %s there = %v; want only %v", at.Format(time.TimeOnly), id, got, want)
			}
		}
	}
	there(now.Add(time.Hour-time.Second), "run-1", "run-2", "run-3")
	there(now.Add(time.Hour), "run-1", "run-3")
	there(now.Add(time.Hour+time.Minute), "run-1")
	there(deadline.Add(time.Hour))

	k.add("run-4", deadline)
	k.forget()
	if r, _ := k.take("run-4", "run-4", now); r != nil {
		t.Error("a read outlived its term")
	}
}

// Only the comment of a review has the line about the linked docs, so a failure
// does not ask the store for the rows: there is none here to ask. [no database]
func TestKnowledgeLineWithoutAReview(t *testing.T) {
	t.Parallel()
	var e Engine
	run := store.Run{ID: "00000000-0000-0000-0000-000000000001"}
	for name, o := range map[string]policy.Outcome{
		"no result":       {},
		"a failed run":    {FailureReason: "the Job died"},
		"an error result": {Result: &result.Result{Status: "error", Skills: []result.Skill{{}}}},
		"unknown status":  {Result: &result.Result{Status: "new", Skills: []result.Skill{{}}}},
		"no skills":       {Result: &result.Result{Status: "completed"}},
	} {
		if got := e.knowledgeLine(context.Background(), run, o, slog.Default()); got != "" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// The file of the docs goes to the Job and the model. A heading is a name that
// was cut, so no redaction of the whole file finds a part of a key there.
// [no database]
func TestKnowledgeFileHidesKeys(t *testing.T) {
	t.Parallel()
	key := "not-a-real-key-" + strings.Repeat("example-", 12)
	const browse = "https://tracker.example.com/browse/"
	var logs strings.Builder
	d := docsDispatcher(&logs, readerFunc(func(_ context.Context, p *knowledge.Plan) []knowledge.Doc {
		var docs []knowledge.Doc
		for _, row := range p.Rows() {
			docs = append(docs, knowledge.Doc{Row: row, Text: docText})
		}
		return docs
	}))
	// The run knows one key as its clone token, the engine the other as a
	// model's (TestMain sets the variable).
	d.secrets = []string{key}
	d.e.Config.LLM = config.LLM{APIKeyEnv: "OPENCODE_API_KEY"}
	plan := knowledge.NewPlan([]string{browse + key, browse + testLLMKey},
		[]knowledge.Source{{ID: "s", Name: "Tracker", Tools: []knowledge.Tool{docTool()}}}, nil)
	may := &docsForge{visibility: isVisible(forge.VisPrivate), access: forge.AccessWrite}

	file := string(d.readKnowledge(context.Background(), time.Minute, Platform{Forge: may},
		forge.Change{AuthorID: docAuthor}, plan).file)

	if strings.Contains(file, "example-example-") || strings.Contains(file, testLLMKey) {
		t.Errorf("a key or a part of it is in the file:\n%s", file)
	}
	for _, want := range []string{"\n## ***\n", "\nLink: " + browse + "***\n", docText} {
		if n := strings.Count(file, want); n != 2 {
			t.Errorf("%q is %d times in the file, want 2:\n%s", want, n, file)
		}
	}
}

// The goroutine checks who may see a doc before it reads one, always leaves a
// result and wakes the loop. No text of a panic reaches the log. [no database]
func TestKnowledgeGoroutine(t *testing.T) {
	t.Parallel()
	doc := []knowledge.Doc{{Row: knowledge.Row{Name: "PROJ-7"}, Text: docText}}
	refused := errors.New("refused, token " + testDeployToken)
	for name, c := range map[string]struct {
		visibility func() (forge.Visibility, error)
		author     int64
		access     forge.Access
		accessErr  error
		read       readerFunc // nil gives doc
		note       string
		log        string
	}{
		"internal": {visibility: isVisible(forge.VisInternal), author: 9, access: forge.AccessWrite},
		"private":  {visibility: isVisible(forge.VisPrivate), author: 9, access: forge.AccessMaintain},
		"public":   {visibility: isVisible(forge.VisPublic), author: 9, access: forge.AccessWrite, note: "Knowledge base is off for public repositories"},
		"no visibility": {visibility: isVisible(""), author: 9, access: forge.AccessWrite,
			note: "No doc was read: could not check the repository's visibility"},
		"visibility error": {visibility: func() (forge.Visibility, error) { return "", refused }, author: 9, access: forge.AccessWrite,
			note: "No doc was read: could not check the repository's visibility", log: "visibility can't be read"},
		"no author":   {visibility: isVisible(forge.VisPrivate), access: forge.AccessWrite, note: "No doc was read: the author has no write access"},
		"read access": {visibility: isVisible(forge.VisPrivate), author: 9, access: forge.AccessRead, note: "No doc was read: the author has no write access"},
		"access error": {visibility: isVisible(forge.VisPrivate), author: 9, access: forge.AccessWrite, accessErr: refused,
			note: "No doc was read: could not check the author's access", log: "access can't be read"},
		"a check panics": {visibility: func() (forge.Visibility, error) { panic(docText) }, author: 9, access: forge.AccessWrite,
			note: "No doc was read: pergent.sh had an internal error", log: "panicked"},
		"the read panics": {visibility: isVisible(forge.VisPrivate), author: 9, access: forge.AccessWrite,
			read: func(context.Context, *knowledge.Plan) []knowledge.Doc { panic(docText) },
			note: "No doc was read: pergent.sh had an internal error", log: "panicked"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var logs strings.Builder
			reads := 0
			d := docsDispatcher(&logs, readerFunc(func(ctx context.Context, p *knowledge.Plan) []knowledge.Doc {
				reads++
				if c.read != nil {
					return c.read(ctx, p)
				}
				return doc
			}))
			f := &docsForge{visibility: c.visibility, access: c.access, accessErr: c.accessErr}
			read := d.e.knowledgeReads.add("run-1", d.e.now().Add(time.Minute))

			d.startKnowledge(t.Context(), read, time.Minute, Platform{Forge: f}, forge.Change{Author: "dev", AuthorID: c.author}, docPlan())
			d.e.knowledgeReads.running.Wait()

			got := d.e.knowledgeReads.resultOf(read)
			if got.note != c.note {
				t.Errorf("note = %q, want %q", got.note, c.note)
			}
			if c.note == "" {
				if !strings.Contains(string(got.file), docText) || len(got.rows) != 1 {
					t.Errorf("result = %q, %+v; want the doc and a row", got.file, got.rows)
				}
			} else if got.file != nil || got.rows != nil {
				t.Errorf("result = %q, %+v; want only the note", got.file, got.rows)
			}
			if want := c.note == "" || c.read != nil; (reads == 1) != want {
				t.Errorf("read %d times; want a read: %v", reads, want)
			}
			if f.accessChecked && strings.Contains(c.note, "public") {
				t.Error("the access was checked for a public repository")
			}
			if !read.done || !woken(&testEnv{Engine: d.e}) {
				t.Errorf("done = %v, and the loop must be woken", read.done)
			}
			if text := logs.String(); !strings.Contains(text, c.log) || strings.Contains(text, docText) || strings.Contains(text, testDeployToken) {
				t.Errorf("want %q and no secret or doc in the log:\n%s", c.log, text)
			}
		})
	}
}

// The checks and the read share one limit, and EndTerm returns only after the
// read did, whose context ends with the term. [no database]
func TestKnowledgeGoroutineEnds(t *testing.T) {
	t.Parallel()
	f := &docsForge{visibility: isVisible(forge.VisPrivate), access: forge.AccessWrite}
	change := forge.Change{Author: "dev", AuthorID: 9}
	for name, c := range map[string]struct {
		limit   time.Duration
		endTerm bool
		want    error
	}{
		"limit":       {limit: 10 * time.Millisecond, want: context.DeadlineExceeded},
		"end of term": {limit: time.Hour, endTerm: true, want: context.Canceled},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			started := make(chan struct{})
			var ended error
			d := docsDispatcher(&strings.Builder{}, readerFunc(func(ctx context.Context, _ *knowledge.Plan) []knowledge.Doc {
				close(started)
				<-ctx.Done()
				ended = ctx.Err()
				return nil
			}))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			read := d.e.knowledgeReads.add("run-1", d.e.now().Add(time.Minute))
			forgeOf := *f

			d.startKnowledge(ctx, read, c.limit, Platform{Forge: &forgeOf}, change, docPlan())
			<-started
			if c.endTerm {
				cancel()
			}
			d.e.EndTerm()

			if !errors.Is(ended, c.want) {
				t.Errorf("EndTerm returned while the context of the read was at %v; want %v", ended, c.want)
			}
		})
	}
}

// Nothing is looked up for a judge, without a reader and without a link, and a
// panic before the read leaves the docs out: the store here has no database, so
// any use of it panics. [no database]
func TestKnowledgeWithoutARead(t *testing.T) {
	t.Parallel()
	reader := readerFunc(func(context.Context, *knowledge.Plan) []knowledge.Doc { return nil })
	for name, c := range map[string]struct {
		reader      KnowledgeReader
		stage       stage
		description string
		panics      bool
	}{
		"judge":     {reader: reader, stage: stageJudge, description: docLink},
		"no reader": {stage: stageMember, description: docLink},
		"no link":   {reader: reader, stage: stageReview, description: "Nothing to see."},
		"panic":     {reader: reader, stage: stageMember, description: docLink, panics: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var logs strings.Builder
			d := docsDispatcher(&logs, c.reader)
			d.run.ID = "11111111-1111-1111-1111-111111111111" // the store looks up no other form
			d.stage, d.member = c.stage, store.ReviewMember{ID: "member-1", RunID: d.run.ID}
			file, waiting, err := d.knowledge(t.Context(), Platform{}, settings.Effective{}, forge.Change{Description: c.description})
			if file != nil || waiting || err != nil {
				t.Errorf("knowledge = %q, %v, %v; want the review to go on without docs", file, waiting, err)
			}
			if got := strings.Contains(logs.String(), "panicked"); got != c.panics {
				t.Errorf("panicked = %v, want %v:\n%s", got, c.panics, logs.String())
			}
		})
	}
}

// A run with nothing to read takes back what an earlier dispatch of it
// recorded, and only then uses the store. A reviewer and the judge leave the
// rows of their run alone. The store knows no run-1, so it refuses the write
// before it needs a database: the warning shows that the write was tried, and
// the review goes on without it. [no database]
func TestKnowledgeOldRowsWithoutADatabase(t *testing.T) {
	t.Parallel()
	reader := readerFunc(func(context.Context, *knowledge.Plan) []knowledge.Doc { return nil })
	for name, c := range map[string]struct {
		recorded bool
		stage    stage
		clears   bool
	}{
		"recorded before":    {recorded: true, stage: stageReview, clears: true},
		"nothing recorded":   {stage: stageReview},
		"a reviewer":         {recorded: true, stage: stageMember},
		"the judge of a run": {recorded: true, stage: stageJudge},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var logs strings.Builder
			d := docsDispatcher(&logs, reader)
			d.run.KnowledgeRecorded = c.recorded
			d.stage, d.member = c.stage, store.ReviewMember{ID: "member-1", RunID: d.run.ID}
			file, waiting, err := d.knowledge(t.Context(), Platform{}, settings.Effective{}, forge.Change{Description: "No link here."})
			if file != nil || waiting || err != nil {
				t.Errorf("knowledge = %q, %v, %v; want the review to go on without docs", file, waiting, err)
			}
			if got := strings.Contains(logs.String(), "what an earlier dispatch recorded of them can't be cleared"); got != c.clears {
				t.Errorf("tried to clear = %v, want %v:\n%s", got, c.clears, logs.String())
			}
			if !c.clears && logs.Len() > 0 {
				t.Errorf("the log is not empty:\n%s", logs.String())
			}
		})
	}
}

// ---------------------------------------------------------------------------
// With a database

// docsEnv is an environment where a team owns acme/widgets and has one source,
// the MCP server it returns. The repository is internal and docAuthor is a
// Developer.
func docsEnv(t *testing.T) (*testEnv, *mcptest.Server) {
	t.Helper()
	env := newTestEnv(t)
	server := serveDocs(t, env)
	addDocs(t, env, teamOwning(t, env, "Payments"), server, docHeader)
	return env, server
}

// serveDocs makes the engine read docs, with nothing to read them from yet, and
// returns a server that has a doc for every key. The doc quotes a secret of
// pergent.sh.
func serveDocs(t *testing.T, env *testEnv) *mcptest.Server {
	t.Helper()
	env.Engine.Knowledge = &knowledge.Reader{MCP: mcp.NewClient("test"), Now: env.Now}
	env.Engine.Config.Jobs.Image = docsImage
	env.Engine.Config.Jobs.MaxRunning = 20
	serveVisibility(env, "internal")
	serveAccess(env, 30)
	return &mcptest.Server{Current: true, Token: docHeader, Tools: []mcptest.Tool{{
		Name: "getIssue", Text: func(map[string]any) (string, bool) { return docText + " " + testDeployToken, false },
	}}}
}

// addDocs starts server and adds it as a source of team, and returns its ID.
func addDocs(t *testing.T, env *testEnv, team int64, server *mcptest.Server, header string) string {
	t.Helper()
	id, err := env.Store.CreateKnowledgeSource(env.ctx, store.KnowledgeSource{
		TeamID: team, Name: "Tracker", URL: server.Start(t), HeaderName: "Authorization",
		HeaderSealed: env.Box.Seal([]byte(header)), Tools: []knowledge.Tool{docTool()},
		CreatedAt: env.Now(), UpdatedAt: env.Now(),
	})
	if err != nil {
		t.Fatalf("CreateKnowledgeSource: %v", err)
	}
	return id
}

func serveVisibility(env *testEnv, visibility string) {
	env.GitLab.Reply(http.MethodGet, "/projects/acme%2Fwidgets", http.StatusOK,
		map[string]any{"id": testProjectID, "path_with_namespace": testProjectPath, "visibility": visibility})
}

func serveAccess(env *testEnv, level int) {
	env.GitLab.Reply(http.MethodGet, "/projects/7/members/all/9", http.StatusOK,
		map[string]any{"id": docAuthor, "access_level": level, "state": "active"})
}

// queueDocs serves merge request iid with description and queues its run.
func queueDocs(t *testing.T, env *testEnv, iid int64, head, description string) string {
	t.Helper()
	mr := authoredBy(openMR(iid, head), docAuthor)
	mr.Title, mr.Description = "Export", description
	env.GitLab.SetMR(mr)
	env.GitLab.Reply(http.MethodPost, statusPath(head), http.StatusCreated, `{}`)
	return env.Enqueue(iid, head)
}

// afterRead waits for the reads that run, and does the first two steps of the
// pass that they woke.
func afterRead(t *testing.T, env *testEnv) {
	t.Helper()
	env.Engine.knowledgeReads.running.Wait()
	if err := env.Engine.releaseKnowledge(env.ctx); err != nil {
		t.Fatalf("releaseKnowledge: %v", err)
	}
	dispatch(t, env)
}

// docsReview runs a review of merge request iid up to its Job, and returns the
// run.
func docsReview(t *testing.T, env *testEnv, iid int64, head, description string) string {
	t.Helper()
	id := queueDocs(t, env, iid, head, description)
	dispatch(t, env)
	afterRead(t, env)
	return id
}

// wantDocsWait checks run id is back in the queue, with no Job.
func wantDocsWait(t *testing.T, env *testEnv, id string) {
	t.Helper()
	if r := env.Run(id); r.State != store.Queued || r.Attempts != 0 || env.Job(id) != nil {
		t.Fatalf("run = %s after %d attempts, Job %v; want queued with none\n%s", r.State, r.Attempts, env.Job(id) != nil, env.Logs())
	}
}

// jobDocs is knowledge-base.md of the Job of the run or reviewer id, "" without
// one. It fails without a Job.
func jobDocs(t *testing.T, env *testEnv, id string) string {
	t.Helper()
	if env.Job(id) == nil {
		t.Fatalf("no Job for %s\n%s", id, env.Logs())
	}
	file, ok := env.ConfigMap(id).Data["knowledge-base.md"]
	if path := jobEnv(env, id)["PERGENT_KNOWLEDGE_BASE"]; (path == "/in/knowledge-base.md") != ok {
		t.Errorf("file there = %v, but PERGENT_KNOWLEDGE_BASE = %q", ok, path)
	}
	return file
}

// wantKnowledge checks the note of run id and its rows, each as "result reason".
func wantKnowledge(t *testing.T, env *testEnv, id, note string, want ...string) []knowledge.Row {
	t.Helper()
	rows, gotNote, err := env.Store.RunKnowledge(env.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range rows {
		got = append(got, strings.TrimSpace(string(r.Result)+" "+r.Reason))
	}
	if gotNote != note || !slices.Equal(got, want) {
		t.Errorf("run has the note %q and the rows %q; want %q and %q", gotNote, got, note, want)
	}
	return rows
}

// toolCalls is how many docs server was asked for.
func toolCalls(server *mcptest.Server) int {
	n := 0
	for _, r := range server.Requests() {
		if r.Tool != "" {
			n++
		}
	}
	return n
}

// A review waits in the queue while its doc is read, and its Job then has the
// doc. The text stays out of the store and the log, and so does the header
// value.
func TestKnowledgeReview(t *testing.T) {
	t.Parallel()
	env, server := docsEnv(t)
	id := queueDocs(t, env, 1, sha('a'), "See "+docLink)
	dispatch(t, env)
	wantDocsWait(t, env, id)

	afterRead(t, env)

	file := jobDocs(t, env, id)
	for _, want := range []string{"## PROJ-7\n", "Source: Tracker\n", "Link: " + docLink + "\n", docText + " ***"} {
		if !strings.Contains(file, want) {
			t.Errorf("knowledge-base.md has no %q:\n%s", want, file)
		}
	}
	if strings.Contains(file, testDeployToken) {
		t.Error("a secret of pergent.sh is in the file")
	}
	rows := wantKnowledge(t, env, id, "", "read")
	if len(rows) == 1 && (rows[0].Link != docLink || rows[0].Source != "Tracker" || rows[0].Tool != "getIssue" ||
		rows[0].Chars != len(docText+" "+testDeployToken) || !rows[0].ReadAt.Equal(env.Now())) {
		t.Errorf("row = %+v", rows[0])
	}
	if n := toolCalls(server); n != 1 {
		t.Errorf("%d calls of the tool, want 1", n)
	}
	kept := allRows(t, env)
	kept["the log"] = env.Logs()
	for where, text := range kept {
		if strings.Contains(text, docText) || strings.Contains(text, "docs-header-example") {
			t.Errorf("the doc or the header value is in %s", where)
		}
	}

	// A key in a link: the tool gets the link, and no part of the key is
	// stored or logged, also not in a name that was cut. The run knows one key
	// as its clone token, the engine the other as a model's.
	key := "not-a-real-key-" + strings.Repeat("example-", 12)
	env.SeedProject(func(p *store.Project) { p.DeployTokenSealed = env.Box.Seal([]byte(key)) })
	const browse = "https://tracker.example.com/browse/"
	keyed := docsReview(t, env, 2, sha('c'), browse+key+" "+browse+testLLMKey)
	for _, r := range wantKnowledge(t, env, keyed, "", "read", "read") {
		if r.Link != browse+"***" || r.Name != "***" {
			t.Errorf("row = %+v", r)
		}
	}
	if !slices.ContainsFunc(server.Requests(), func(r mcptest.Request) bool { return strings.Contains(string(r.Params), key) }) {
		t.Error("the tool did not get the real link")
	}
	kept = allRows(t, env)
	kept["the log"] = env.Logs()
	kept["knowledge-base.md"] = jobDocs(t, env, keyed)
	for where, text := range kept {
		if strings.Contains(text, "example-example-") || strings.Contains(text, testLLMKey) {
			t.Errorf("a key or a part of it is in %s", where)
		}
	}
}

// With nothing to read, a review starts at its first dispatch.
func TestKnowledgeNothingToRead(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	server := serveDocs(t, env)
	at := func(iid int64, head byte, description string, rows ...string) {
		t.Helper()
		id := queueDocs(t, env, iid, sha(head), description)
		dispatch(t, env)
		if file := jobDocs(t, env, id); file != "" {
			t.Errorf("merge request %d got a file:\n%s", iid, file)
		}
		wantKnowledge(t, env, id, "", rows...)
	}

	at(1, '1', docLink) // no owner team
	team := teamOwning(t, env, "Payments")
	at(2, '2', docLink) // no source
	source := addDocs(t, env, team, server, docHeader)
	at(3, '3', "No link here.")
	at(4, '4', "See https://other.example.com/a", string(knowledge.ResultIgnored))
	issues := knowledge.Switch{Source: source, Tool: "getIssue"}
	if _, _, err := env.Store.SetKnowledgeOff(env.ctx, testInstance, testProjectPath, []knowledge.Switch{issues},
		knowledge.Off{issues: true}); err != nil {
		t.Fatal(err)
	}
	at(5, '6', docLink, string(knowledge.ResultOff))

	if n := len(server.Requests()); n != 0 {
		t.Errorf("the server got %d requests, want none", n)
	}
}

// A run whose docs an earlier dispatch read, and that is back in the queue with
// nothing in memory, as after a restart, has none of what that one recorded when
// this dispatch reads no doc. The cases build on each other: first no team owns
// the repository.
func TestKnowledgeOldRows(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	server := serveDocs(t, env)
	read := []knowledge.Row{{Link: docLink, Source: "Tracker", Tool: "getIssue", Name: "PROJ-7", Result: knowledge.ResultRead, ReadAt: env.Now()}}
	// at dispatches a run that has rows and note, and returns it.
	at := func(iid int64, head byte, description string, rows []knowledge.Row, note string) string {
		t.Helper()
		id := queueDocs(t, env, iid, sha(head), description)
		if err := env.Store.SetRunKnowledge(env.ctx, id, rows, note); err != nil {
			t.Fatal(err)
		}
		dispatch(t, env)
		if file := jobDocs(t, env, id); file != "" {
			t.Errorf("merge request %d got a file:\n%s", iid, file)
		}
		return id
	}

	wantKnowledge(t, env, at(1, '1', docLink, read, ""), "") // no owner team
	team := teamOwning(t, env, "Payments")
	wantKnowledge(t, env, at(2, '2', docLink, read, ""), "") // no source
	addDocs(t, env, team, server, docHeader)
	wantKnowledge(t, env, at(3, '3', "No link here.", read, ""), "")
	wantKnowledge(t, env, at(4, '4', "No link here.", nil, knowledgeNoteLimit), "")
	if logs := env.Logs(); strings.Contains(logs, "reviewing without the linked docs") {
		t.Errorf("a warning about nothing:\n%s", logs)
	}

	execSQL(t, env, "ALTER TABLE knowledge_repo_off RENAME TO knowledge_repo_off_gone")
	wantKnowledge(t, env, at(5, '6', docLink, read, ""), "")
	if !strings.Contains(env.Logs(), "what the repository switched off can't be read") {
		t.Errorf("no warning about the lookup:\n%s", env.Logs())
	}

	// The store refuses to clear them: the review goes on, and the log says it.
	execSQL(t, env, `CREATE FUNCTION fail_clear() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'refused'; END $$;
		CREATE TRIGGER fail_clear BEFORE DELETE ON run_knowledge FOR EACH ROW EXECUTE FUNCTION fail_clear()`)
	wantKnowledge(t, env, at(6, '7', "No link here.", read, ""), "", "read")
	if !strings.Contains(env.Logs(), "what an earlier dispatch recorded of them can't be cleared") {
		t.Errorf("no warning about the rows:\n%s", env.Logs())
	}
	if n := len(server.Requests()); n != 0 {
		t.Errorf("the server got %d requests, want none", n)
	}
}

// A review that may not read, or can't find out, says why and goes on.
func TestKnowledgeGates(t *testing.T) {
	t.Parallel()
	env, server := docsEnv(t)
	forbid := func(path string) { env.GitLab.Reply(http.MethodGet, path, http.StatusForbidden, `{}`) }
	for i, c := range []struct {
		name, note string
		change     func()
	}{
		{"public", "Knowledge base is off for public repositories", func() { serveVisibility(env, "public") }},
		{"visibility error", "No doc was read: could not check the repository's visibility", func() { forbid("/projects/acme%2Fwidgets") }},
		{"Reporter", "No doc was read: the author has no write access", func() { serveAccess(env, 20) }},
		{"access error", "No doc was read: could not check the author's access", func() { forbid("/projects/7/members/all/9") }},
		{"old image", "Knowledge base needs pergent v0.17.0 or newer", func() { env.Engine.Config.Jobs.Image = "ghcr.io/gopaytech/pergent:v0.16.0" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			env.Engine.Config.Jobs.Image = docsImage
			serveVisibility(env, "internal")
			serveAccess(env, 30)
			c.change()

			id := docsReview(t, env, int64(i+1), sha("12346"[i]), docLink)

			if file := jobDocs(t, env, id); file != "" {
				t.Errorf("the Job got a file:\n%s", file)
			}
			wantKnowledge(t, env, id, c.note)
		})
	}
	if n := len(server.Requests()); n != 0 {
		t.Errorf("the server got %d requests, want none", n)
	}
}

// A read that fails costs the review only the doc.
func TestKnowledgeFailedRead(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	addDocs(t, env, teamOwning(t, env, "Payments"), serveDocs(t, env), "Bearer old-value")

	id := docsReview(t, env, 1, sha('a'), docLink)

	if file := jobDocs(t, env, id); file != "" {
		t.Errorf("the Job got a file:\n%s", file)
	}
	wantKnowledge(t, env, id, "", "failed the server refused the header value (HTTP 401)")
}

// quickForge answers the checks before a read at once, so that a short limit is
// never over before the read starts.
type quickForge struct{ forge.Forge }

func (quickForge) Visibility(context.Context, string) (forge.Visibility, error) {
	return forge.VisInternal, nil
}

func (quickForge) AccessLevel(context.Context, int64, string, int64) (forge.Access, error) {
	return forge.AccessWrite, nil
}

// heldReader is inner that starts to read only after release, whatever its
// context says. started gets a value for each read.
func heldReader(t *testing.T, inner KnowledgeReader) (r KnowledgeReader, started <-chan struct{}, release func()) {
	t.Helper()
	begun, let := make(chan struct{}, 10), make(chan struct{})
	release = sync.OnceFunc(func() { close(let) })
	t.Cleanup(release)
	return readerFunc(func(ctx context.Context, p *knowledge.Plan) []knowledge.Doc {
		begun <- struct{}{}
		<-let
		return inner.Read(ctx, p)
	}), begun, release
}

// No server holds a review longer than the limit.
func TestKnowledgeStuckRead(t *testing.T) {
	t.Parallel()
	env, server := docsEnv(t)
	plat, _ := env.Engine.Platforms.Get(testInstance)
	plat.Forge = quickForge{plat.Forge}
	env.Engine.Platforms.Set(testInstance, plat)

	t.Run("a server that never answers", func(t *testing.T) {
		server.Answer = func(_ http.ResponseWriter, r *http.Request) bool {
			<-r.Context().Done()
			return true
		}
		env.Engine.knowledgeLimit = 50 * time.Millisecond

		id := docsReview(t, env, 1, sha('a'), docLink)

		if file := jobDocs(t, env, id); file != "" {
			t.Errorf("the Job got a file:\n%s", file)
		}
		wantKnowledge(t, env, id, "", "failed not read: the 60-second limit was reached")
	})

	t.Run("a read that never ends", func(t *testing.T) {
		env.Engine.knowledgeLimit = 0
		reader, started, release := heldReader(t, readerFunc(func(context.Context, *knowledge.Plan) []knowledge.Doc { return nil }))
		env.Engine.Knowledge = reader
		deadline := env.Now().Add(65 * time.Second)
		id := queueDocs(t, env, 2, sha('c'), docLink)
		dispatch(t, env)
		<-started
		wantDocsWait(t, env, id)
		// Something makes it due too early: it waits on, to the same time.
		env.SetNow(env.Now().Add(30 * time.Second))
		execSQL(t, env, "UPDATE runs SET not_before = NULL WHERE state = 'queued'")
		dispatch(t, env)
		wantDocsWait(t, env, id)
		if got := env.Run(id).NotBefore; !got.Equal(deadline) {
			t.Errorf("the run waits to %s, want %s", got, deadline)
		}

		env.SetNow(deadline)
		dispatch(t, env)

		if file := jobDocs(t, env, id); file != "" {
			t.Errorf("the Job got a file:\n%s", file)
		}
		wantKnowledge(t, env, id, "No doc was read: the 60-second limit was reached")
		release()
		env.Engine.knowledgeReads.running.Wait()
	})
}

// A panic in a read does not reach the process, and the review goes on.
func TestKnowledgeReadPanics(t *testing.T) {
	t.Parallel()
	env, _ := docsEnv(t)
	env.Engine.Knowledge = readerFunc(func(context.Context, *knowledge.Plan) []knowledge.Doc { panic(docText) })

	id := docsReview(t, env, 1, sha('a'), docLink)

	if file := jobDocs(t, env, id); file != "" {
		t.Errorf("the Job got a file:\n%s", file)
	}
	wantKnowledge(t, env, id, "No doc was read: pergent.sh had an internal error")
	if strings.Contains(env.Logs(), docText) {
		t.Errorf("the text of the panic is in the log:\n%s", env.Logs())
	}
}

// A younger review does not take the place of one that waits for its docs.
func TestKnowledgeWaitHoldsTheSlot(t *testing.T) {
	t.Parallel()
	env, _ := docsEnv(t)
	env.Engine.Config.Jobs.MaxRunning = 1
	reader, started, release := heldReader(t, env.Engine.Knowledge)
	env.Engine.Knowledge = reader
	older := queueDocs(t, env, 1, sha('a'), docLink)
	younger := queueDocs(t, env, 2, sha('c'), "No link here.")
	dispatch(t, env)
	<-started

	dispatch(t, env)
	wantDocsWait(t, env, older)
	wantDocsWait(t, env, younger)

	release()
	afterRead(t, env)
	if file := jobDocs(t, env, older); !strings.Contains(file, docText) {
		t.Errorf("knowledge-base.md = %q", file)
	}
	wantDocsWait(t, env, younger)
}

// After a restart nothing is in memory, so the docs are read again.
func TestKnowledgeRestart(t *testing.T) {
	t.Parallel()
	env, server := docsEnv(t)
	id := queueDocs(t, env, 1, sha('a'), docLink)
	dispatch(t, env)
	env.Engine.knowledgeReads.running.Wait()
	env.Engine.forgetLastTerm()
	afterRead(t, env)
	wantDocsWait(t, env, id) // to the deadline of the lost read

	env.SetNow(env.Now().Add(65 * time.Second))
	dispatch(t, env)
	wantDocsWait(t, env, id)
	afterRead(t, env)

	if file := jobDocs(t, env, id); !strings.Contains(file, docText) {
		t.Errorf("knowledge-base.md = %q", file)
	}
	wantKnowledge(t, env, id, "", "read")
	if n := toolCalls(server); n != 2 {
		t.Errorf("%d calls of the tool, want 2", n)
	}
}

// The reviewers of a multi review share the read of their run, and the judge
// gets no docs. The judge's next attempt is the run people see, so it names the
// docs too. It sets config.PanelMinVersion, so it is not parallel.
func TestKnowledgeMultiReview(t *testing.T) {
	e := newMultiReviewE2E(t, []string{"team-a"}, [][]string{{"team-b"}}, []string{"team-j", "team-j2"})
	env := e.env
	server := serveDocs(t, env)
	addDocs(t, env, ownerTeam(t, env), server, docHeader)
	head := sha('a')
	servePublish(env, 1, head)
	id := docsReview(t, env, 1, head, docLink)
	if r := env.Run(id); r.State != store.Waiting || r.SkipReason != store.WaitReviewers {
		t.Fatalf("run = %s/%q; want a multi review\n%s", r.State, r.SkipReason, env.Logs())
	}
	wantKnowledge(t, env, id, "", "read")

	dispatch(t, env)
	ms := []store.ReviewMember{memberOf(t, env, id, 1), memberOf(t, env, id, 2)}
	for _, m := range ms {
		if file := jobDocs(t, env, m.ID); !strings.Contains(file, docText) {
			t.Errorf("reviewer %d has knowledge-base.md = %q", m.Reviewer, file)
		}
	}

	releaseReviewers(t, e, id, ms, clean(t, head), clean(t, head))
	dispatch(t, env)
	judgeJob(t, env, id)
	if file := jobDocs(t, env, id); file != "" {
		t.Errorf("the judge got a file:\n%s", file)
	}
	wantKnowledge(t, env, id, "", "read")

	e.postJudge(t, id, withRoleError(t, clean(t, head), "quota", roleJudge))
	publish(t, env)
	wantFellBack(t, env, id, store.ClassQuota)
	dispatch(t, env)
	next := e.nextJudge(t, id)
	judgeJob(t, env, next)
	if file := jobDocs(t, env, next); file != "" {
		t.Errorf("the second judge got a file:\n%s", file)
	}
	wantKnowledge(t, env, next, "", "read")
	if n := toolCalls(server); n != 1 {
		t.Errorf("%d calls of the tool, want 1", n)
	}

	e.postJudge(t, next, clean(t, head))
	publish(t, env)
	if body := createdComment(t, env, 1); strings.Count(body, "_Knowledge base: read 1 doc: `PROJ-7`._") != 1 ||
		strings.Count(body, "Knowledge base") != 1 {
		t.Errorf("want the line once in the judge's comment:\n%s", body)
	}
}

// After a restart the reviewers read again only what their run says it read:
// not what failed or was left out, and not a link that came later. It sets
// config.PanelMinVersion, so it is not parallel.
func TestKnowledgeReviewersAfterRestart(t *testing.T) {
	e := newMultiReviewE2E(t, []string{"team-a"}, [][]string{{"team-b"}}, []string{"team-j"})
	env := e.env
	server := serveDocs(t, env)
	addDocs(t, env, ownerTeam(t, env), server, docHeader)
	link := func(key string) string { return "https://tracker.example.com/browse/" + key }
	row := func(link string, result knowledge.Result) knowledge.Row {
		return knowledge.Row{Link: link, Source: "Tracker", Tool: "getIssue", Result: result, ReadAt: env.Now()}
	}
	// split is a run whose review was split with no link, so nothing is in
	// memory. It then gets rows and a description with links.
	split := func(iid int64, head string, rows ...knowledge.Row) (string, []store.ReviewMember) {
		t.Helper()
		id := queueDocs(t, env, iid, head, "No link here.")
		dispatch(t, env)
		if r := env.Run(id); r.State != store.Waiting || r.SkipReason != store.WaitReviewers {
			t.Fatalf("run = %s/%q; want a multi review\n%s", r.State, r.SkipReason, env.Logs())
		}
		if err := env.Store.SetRunKnowledge(env.ctx, id, rows, ""); err != nil {
			t.Fatal(err)
		}
		mr := authoredBy(openMR(iid, head), docAuthor)
		mr.Title, mr.Description = "Export", strings.Join([]string{link("PROJ-1"), link("PROJ-2"), link("PROJ-3"), link("PROJ-4")}, " ")
		env.GitLab.SetMR(mr)
		return id, []store.ReviewMember{memberOf(t, env, id, 1), memberOf(t, env, id, 2)}
	}

	// Nothing that the run read can be read now: its reviewers start at once.
	_, ms := split(1, sha('a'), row(link("PROJ-2"), knowledge.ResultFailed), row("https://gone.example.com/7", knowledge.ResultRead))
	dispatch(t, env)
	for _, m := range ms {
		if file := jobDocs(t, env, m.ID); file != "" {
			t.Errorf("reviewer %d got a file:\n%s", m.Reviewer, file)
		}
	}
	if n := len(server.Requests()); n != 0 {
		t.Errorf("the server got %d requests, want none", n)
	}

	id, ms := split(2, sha('c'), row(link("PROJ-1"), knowledge.ResultRead), row(link("PROJ-2"), knowledge.ResultFailed),
		row(link("PROJ-3"), knowledge.ResultDropped))
	dispatch(t, env)
	afterRead(t, env)
	for _, m := range ms {
		file := jobDocs(t, env, m.ID)
		if !strings.Contains(file, "## PROJ-1\n") || strings.Count(file, "\n## ") != 1 {
			t.Errorf("reviewer %d has knowledge-base.md = %q; want PROJ-1 alone", m.Reviewer, file)
		}
	}
	if n := toolCalls(server); n != 1 {
		t.Errorf("%d calls of the tool, want 1", n)
	}
	wantKnowledge(t, env, id, "", "read", "failed", "dropped")
}

// The next attempt of a review, on a backup model, uses the read of the first.
func TestKnowledgeBackupModel(t *testing.T) {
	t.Parallel()
	e, _ := newFallbackE2E(t, "team-a", "team-b")
	env := e.env
	server := serveDocs(t, env)
	addDocs(t, env, ownerTeam(t, env), server, docHeader)
	head := sha('a')
	servePublish(env, 1, head)
	first := docsReview(t, env, 1, head, docLink)
	wantDocs := func(id string) {
		t.Helper()
		if file := jobDocs(t, env, id); !strings.Contains(file, docText) {
			t.Errorf("run %s has knowledge-base.md = %q", id, file)
		}
		wantKnowledge(t, env, id, "", "read")
	}
	wantDocs(first)

	if got := e.attempt(t, "key-team-a", failedOn(t, head, "quota")); got != first {
		t.Fatalf("the Job is of run %s, want %s", got, first)
	}
	wantFellBack(t, env, first, store.ClassQuota)
	dispatch(t, env)
	wantDocs(e.newJob(t, first))
	if n := toolCalls(server); n != 1 {
		t.Errorf("%d calls of the tool, want 1", n)
	}
}

// Docs that the review could not name on its page are not given to it.
func TestKnowledgeRowsNotWritten(t *testing.T) {
	t.Parallel()
	env, _ := docsEnv(t)
	execSQL(t, env, "ALTER TABLE run_knowledge ADD CHECK (false)")

	id := docsReview(t, env, 1, sha('a'), docLink)

	if file := jobDocs(t, env, id); file != "" {
		t.Errorf("the Job got a file:\n%s", file)
	}
	if !strings.Contains(env.Logs(), "reviewing without the linked docs: what was read can't be stored") {
		t.Errorf("no warning:\n%s", env.Logs())
	}
}

// Docs that do not fit are the first input to go, and their rows say so.
func TestKnowledgeDropped(t *testing.T) {
	t.Parallel()
	// room makes a library skill the only one, which leaves n bytes for the
	// other inputs.
	room := func(t *testing.T, env *testEnv, n int) {
		t.Helper()
		env.AddSkill("huge", string(bytes.Repeat([]byte("x"), inputs.ConfigMapLimit-n)))
		env.SetDefaultSkills("huge")
	}
	check := func(t *testing.T, env *testEnv, id string) {
		t.Helper()
		if file := jobDocs(t, env, id); file != "" {
			t.Errorf("the Job got a file of %d bytes", len(file))
		}
		wantKnowledge(t, env, id, "", "dropped")
		if !strings.Contains(env.Logs(), knowledgeDroppedMsg) {
			t.Errorf("no warning:\n%s", env.Logs())
		}
		if got := env.ConfigMap(id).Data["change-description.md"]; got != "Export\n\n"+docLink {
			t.Errorf("change-description.md = %q; want it still there", got)
		}
	}

	t.Run("by Fit", func(t *testing.T) {
		t.Parallel()
		env, _ := docsEnv(t)
		room(t, env, 100) // the description needs 49 bytes, the doc over 200
		check(t, env, docsReview(t, env, 1, sha('a'), docLink))
	})

	t.Run("for the linked repositories", func(t *testing.T) {
		t.Parallel()
		env, gh := linkedGitHub(t)
		server := serveDocs(t, env)
		// Longer than linked-repos.json, so that dropping it makes the room.
		text := strings.Repeat("A long doc. ", 200)
		server.Tools[0].Text = func(map[string]any) (string, bool) { return text, false }
		addDocs(t, env, teamOwningRepo(t, env, "Payments", ghInstance, ghRepoPath), server, docHeader)
		head := sha('a')
		pr := ghPR(3, head)
		pr["title"], pr["body"], pr["user"] = "Export", docLink, map[string]any{"id": docAuthor, "login": "dev"}
		gh.ServePR(3, pr)
		gh.Reply(http.MethodGet, ghRepoAPI+"/collaborators/dev/permission", http.StatusOK,
			map[string]any{"permission": "write", "role_name": "write"})
		gh.Reply(http.MethodPost, ghRepoAPI+"/check-runs", http.StatusCreated, map[string]any{"id": 1})
		serveCompare(gh, sha('b'), head, "render/comment.go")
		file := knowledge.File([]knowledge.Doc{{Row: knowledge.Row{
			Name: "PROJ-7", Source: "Tracker", Tool: "getIssue", Link: docLink, ReadAt: env.Now(),
		}, Text: text}})
		// Everything fits until linked-repos.json comes.
		room(t, env, len("Export\n\n"+docLink)+len(file)+10)
		id := ghEnqueue(t, env, 3, head)

		dispatch(t, env)
		afterRead(t, env)

		check(t, env, id)
		if len(linkedEntries(t, env, id)) != 1 {
			t.Error("the Job has no linked repository")
		}
	})
}

// The comment of a review has one line about the docs it read, also when it is
// written again. Rows that can't be read cost the line, not the review.
func TestPublishKnowledgeLine(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	pad := strings.Repeat("a", 55)
	report := func(iid int64, head string) string {
		t.Helper()
		id := env.Report(iid, head, resultFor(t, head, skillWithFinding(t, "has_blocking_issues", "blocking")))
		servePublish(env, iid, head)
		rows := []knowledge.Row{
			{Link: docLink, Source: "Tracker", Tool: "getIssue", Name: "PROJ-7", Result: knowledge.ResultRead},
			{Link: docLink + "0", Source: "Tracker", Tool: "getIssue", Name: "PROJ-70", Result: knowledge.ResultFailed},
			// Stored with a key that the engine got to know later: the line
			// would cut it in two.
			{Link: docLink + "1", Source: "Tracker", Tool: "getIssue", Name: pad + testLLMKey, Result: knowledge.ResultRead},
		}
		if err := env.Store.SetRunKnowledge(env.ctx, id, rows, ""); err != nil {
			t.Fatal(err)
		}
		return id
	}
	line := "\n_Knowledge base: read 2 docs: `PROJ-7`, `" + pad + "***`. 1 failed._\n\n"

	report(1, sha('a'))
	publish(t, env)
	body := createdComment(t, env, 1)
	if strings.Count(body, line) != 1 || strings.Count(body, "Knowledge base") != 1 {
		t.Errorf("want the line %q once in:\n%s", line, body)
	}

	// Written again, as after a dismissal.
	// An unchanged comment is not written, so the one on the change differs.
	serveNote(env, 1, createdNote, "something else")
	env.GitLab.Reply(http.MethodPut, notePath(1, createdNote), http.StatusOK, `{}`)
	if ok, err := env.Store.RepublishNewest(env.ctx, env.MRKey(1)); err != nil || !ok {
		t.Fatalf("RepublishNewest = %v, %v", ok, err)
	}
	publish(t, env)
	puts := env.GitLab.Requests(http.MethodPut, notePath(1, createdNote))
	if len(puts) != 1 {
		t.Fatalf("got %d note updates, want 1\n%s", len(puts), env.Logs())
	}
	if again, _ := puts[0].JSON(t)["body"].(string); strings.Count(again, line) != 1 {
		t.Errorf("written again without the line:\n%s", again)
	}

	id := report(2, sha('c'))
	execSQL(t, env, "ALTER TABLE run_knowledge RENAME TO run_knowledge_gone")
	publish(t, env)
	if body := createdComment(t, env, 2); strings.Contains(body, "Knowledge base") {
		t.Errorf("a line with no rows to read:\n%s", body)
	}
	wantPublished(t, env, id)
	if !strings.Contains(env.Logs(), "couldn't read which linked docs the review read") {
		t.Errorf("no warning:\n%s", env.Logs())
	}
}

// EndTerm returns once the context of the term ended, also with a read that no
// server answers.
func TestKnowledgeEndTerm(t *testing.T) {
	t.Parallel()
	env, server := docsEnv(t)
	started := make(chan struct{}, 10)
	server.Answer = func(_ http.ResponseWriter, r *http.Request) bool {
		started <- struct{}{}
		<-r.Context().Done()
		return true
	}
	id := queueDocs(t, env, 1, sha('a'), docLink)
	ctx, cancel := context.WithCancel(env.ctx)
	defer cancel()
	if err := env.Engine.DispatchOnce(ctx); err != nil {
		t.Fatal(err)
	}
	<-started

	cancel()
	env.Engine.EndTerm()

	wantDocsWait(t, env, id)
}
