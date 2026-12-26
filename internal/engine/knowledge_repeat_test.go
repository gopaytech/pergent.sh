package engine

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/forge"
	"github.com/gopaytech/pergent.sh/internal/gitlab"
	"github.com/gopaytech/pergent.sh/internal/knowledge"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// readAgain is a repeat of docs that all worked.
func readAgain(docs []knowledge.Row) knowledge.Outcome {
	out := knowledge.Outcome{Ended: true, Note: knowledge.NoteSame}
	for _, r := range docs {
		r.Result, r.Chars, r.ReadAt = knowledge.ResultRead, len(docText), time.Date(2026, 12, 25, 8, 0, 0, 0, time.UTC)
		out.Rows, out.Docs = append(out.Rows, r), append(out.Docs, knowledge.Doc{Row: r, Text: docText})
	}
	return out
}

// lastFails is a repeat of docs whose last call failed.
func lastFails(docs []knowledge.Row) knowledge.Outcome {
	out, last := readAgain(docs), len(docs)-1
	out.Rows[last].Result, out.Rows[last].Reason = knowledge.ResultFailed, "the server said: no such issue"
	out.Docs, out.Ended, out.Note = out.Docs[:last], false, ""
	return out
}

// issueRow is the row of issue key that a review read at source.
func issueRow(source, key string) knowledge.Row {
	return knowledge.Row{SourceID: source, Source: "Tracker", Tool: "getIssue", Arguments: `{"key":"` + key + `"}`, Name: key,
		Result: knowledge.ResultRead, Chars: 10, Reason: docReason, ReadAt: time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)}
}

// calledFor are the calls of rows, with their names and reasons.
func calledFor(rows []knowledge.Row) []string {
	var out []string
	for _, r := range rows {
		out = append(out, strings.Join([]string{r.SourceID, r.Tool, r.Arguments, r.Name, r.Reason}, " "))
	}
	return out
}

// wantRepeats checks which docs the lookup was told to read again: one list for
// each repeat.
func wantRepeats(t *testing.T, lookup *fakeLookup, want ...[]knowledge.Row) {
	t.Helper()
	got := lookup.repeats()
	if !slices.EqualFunc(got, want, func(a, b []knowledge.Row) bool { return slices.Equal(calledFor(a), calledFor(b)) }) {
		t.Errorf("read again %+v\nwant %+v", got, want)
	}
}

// ---------------------------------------------------------------------------
// Without a database

// A review that a person asked for is told by its trigger or by QuotaChecked.
// pergent.sh starts a full review itself when the results of 2 can't be merged.
// [no database]
func TestAskedFor(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		run  store.Run
		want bool
	}{
		{"a push", store.Run{Trigger: store.TriggerPush}, false},
		{"a push that a command landed on", store.Run{Trigger: store.TriggerPush, QuotaChecked: true}, true},
		{"a re-run", store.Run{Trigger: store.TriggerRerun, QuotaChecked: true}, true},
		{"a re-run by pergent.sh", store.Run{Trigger: store.TriggerRerun}, false},
		{"a re-run of the failed skills", store.Run{Trigger: store.TriggerRerunFailed, QuotaChecked: true}, true},
		{"a start", store.Run{Trigger: store.TriggerStart, QuotaChecked: true}, true},
		{"a start of an older release", store.Run{Trigger: store.TriggerStart}, true},
	} {
		if got := (&dispatcher{run: c.run}).askedFor(); got != c.want {
			t.Errorf("%s: askedFor = %v, want %v", c.name, got, c.want)
		}
	}
}

// The checks come before a repeat as before a lookup, also when there is nothing
// to read again. A repeat never asks the model. [no database]
func TestRepeatChecksFirst(t *testing.T) {
	t.Parallel()
	one, two := issueRow("s", "PROJ-7"), issueRow("s", "PROJ-8")
	for name, c := range map[string]struct {
		visibility forge.Visibility // "" is private
		access     forge.Access     // 0 is write
		docs       []knowledge.Row
		partly     bool
		fails      bool // the last call does

		repeats bool
		note    string
		rows    []string
		ended   bool
	}{
		"allowed": {docs: []knowledge.Row{one, two}, repeats: true, note: "Same docs as the review before, read again",
			rows: []string{"read", "read"}, ended: true},
		"one call fails":             {docs: []knowledge.Row{one, two}, fails: true, repeats: true, rows: []string{"read", "failed"}},
		"not all docs of the review": {docs: []knowledge.Row{one}, partly: true, repeats: true, rows: []string{"read"}},
		"nothing was handed over":    {note: "The lookup found nothing to read in the description", ended: true},

		"public now":             {visibility: forge.VisPublic, docs: []knowledge.Row{one}, note: "Knowledge base is off for public repositories"},
		"no write access now":    {access: forge.AccessRead, docs: []knowledge.Row{one}, note: "No doc was read: the author has no write access"},
		"public, and no doc":     {visibility: forge.VisPublic, note: "Knowledge base is off for public repositories"},
		"no access, and no docs": {access: forge.AccessRead, note: "No doc was read: the author has no write access"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if c.visibility == "" {
				c.visibility = forge.VisPrivate
			}
			if c.access == 0 {
				c.access = forge.AccessWrite
			}
			lookup := &fakeLookup{}
			if c.fails {
				lookup.again = func(_ context.Context, docs []knowledge.Row) knowledge.Outcome { return lastFails(docs) }
			}
			var logs strings.Builder
			d := docsDispatcher(&logs, lookup)
			q := docQuestion(t, "https://docs.example.com/mcp")
			q.key, q.earlier = "key-0", &earlierLookup{key: "key-0", docs: c.docs, partly: c.partly}

			got := d.findKnowledge(t.Context(), Platform{Forge: &docsForge{visibility: isVisible(c.visibility), access: c.access}},
				forge.Change{Author: "dev", AuthorID: 9}, q)

			if n := len(lookup.asked()); n != 0 {
				t.Errorf("asked the model %d times", n)
			}
			if c.repeats {
				wantRepeats(t, lookup, c.docs)
			} else {
				wantRepeats(t, lookup)
			}
			var rows []string
			for _, r := range got.rows {
				rows = append(rows, string(r.Result))
			}
			if got.note != c.note || !slices.Equal(rows, c.rows) || strings.Contains(string(got.file), docText) != c.repeats {
				t.Errorf("note = %q, rows = %q, file = %q; want %q and %q", got.note, rows, got.file, c.note, c.rows)
			}
			// Tokens can't be stored here, and a try is a warning.
			if logs.Len() != 0 {
				t.Errorf("want an empty log:\n%s", logs.String())
			}
			checked := c.visibility == forge.VisPrivate && c.access == forge.AccessWrite
			if !checked {
				if got.lookup != nil {
					t.Errorf("record = %+v, but nothing was looked up", got.lookup)
				}
			} else if want := (store.LookupRecord{Key: "key-0", Ended: c.ended, At: d.e.now()}); got.lookup == nil || *got.lookup != want {
				t.Errorf("record = %+v, want %+v", got.lookup, want)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// With a database

// A push reads the docs of the lookup before it again, and asks the model only
// when that one can't be repeated or when a person asked for the review.
func TestPushRepeats(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	lookup := serveLookup(env)
	env.Engine.Config.Jobs.MaxRunning = 100
	page := issueTool()
	page.Name = "getPage"
	source := addDocs(t, env, teamOwning(t, env, "Payments"), issueTool(), page)

	doc := issueRow(source, "PROJ-7")
	searched := knowledge.Row{SourceID: source, Source: "Tracker", Tool: "search", Arguments: `{"query":"export"}`, Result: knowledge.Searched}
	with := func(r knowledge.Row, change func(*knowledge.Row)) knowledge.Row {
		change(&r)
		return r
	}
	dropped := with(doc, func(r *knowledge.Row) { r.Result = knowledge.ResultDropped })
	redacted := with(doc, func(r *knowledge.Row) { r.Arguments, r.Redacted = `{"key":"***"}`, true })
	linked := with(doc, func(r *knowledge.Row) { r.Link, r.Arguments = docLink, "" })

	var asks int
	var repeats [][]knowledge.Row
	// wantCalls checks the lookups since the last call of it.
	wantCalls := func(t *testing.T, asked bool, docs ...[]knowledge.Row) {
		t.Helper()
		if asked {
			asks++
		}
		repeats = append(repeats, docs...)
		if n := len(lookup.asked()); n != asks {
			t.Errorf("asked %d times, want %d", n, asks)
			asks = n
		}
		wantRepeats(t, lookup, repeats...)
		repeats = lookup.repeats()
	}
	// run dispatches the queued run id up to its Job.
	run := func(t *testing.T, id string) {
		t.Helper()
		dispatch(t, env)
		afterRead(t, env)
		if env.Job(id) == nil {
			t.Fatalf("no Job\n%s", env.Logs())
		}
	}

	// The whole way, twice: a repeat can be repeated.
	var key string
	t.Run("pushes one after the other", func(t *testing.T) {
		first := docsReview(t, env, 1, sha('a'))
		wantCalls(t, true)
		rec := lookupRecord(t, env, first)
		if rec == nil {
			t.Fatal("the first review has no record")
		}
		key = rec.Key
		read := docOutcome().Rows[1:]
		for _, head := range []byte{'c', 'd'} {
			id := docsReview(t, env, 1, sha(head))
			wantCalls(t, false, read)
			if file := jobDocs(t, env, id); !strings.Contains(file, docText) {
				t.Errorf("knowledge-base.md = %q", file)
			}
			wantKnowledge(t, env, id, "Same docs as the review before, read again", "read "+docReason)
			wantRecord(t, env, id, true, "")
			if got := lookupRecord(t, env, id); got != nil && got.Key != key {
				t.Error("the record has another key")
			}
			wantTokensOf(t, env, id)
		}
	})
	if key == "" {
		t.FailNow()
	}

	head := sha('c')
	// The runs after the one before. Each is of head.
	push := func(iid int64) string { return env.Enqueue(iid, head) }
	rerun := func(trigger string, skills []string, replace, asked bool) func(int64) string {
		return func(iid int64) string {
			id, _, err := env.Store.EnqueueRerun(env.ctx, env.MRKey(iid), testProjectPath, head, "main", trigger, skills, nil, replace, asked)
			if err != nil {
				t.Fatal(err)
			}
			return id
		}
	}
	// recorded is queue for a run that has this record, as after a restart.
	recorded := func(queue func(int64) string, row knowledge.Row, ended bool) func(int64) string {
		return func(iid int64) string {
			id := queue(iid)
			if err := env.Store.SetRunKnowledge(env.ctx, id, []knowledge.Row{row}, "", &store.LookupRecord{Key: key, Ended: ended, At: env.Now()}); err != nil {
				t.Fatal(err)
			}
			return id
		}
	}
	own := with(doc, func(r *knowledge.Row) { r.Name, r.Arguments = "PROJ-9", `{"key":"PROJ-9"}` })

	const ended, failed, none = "ended", "failed", "" // the record of the run before
	for i, c := range []struct {
		name   string
		rows   []knowledge.Row // of the run before
		record string
		change func(*gitlab.MergeRequest)
		queue  func(iid int64) string // nil is push
		want   []knowledge.Row        // read again; nil asks
	}{
		{name: "a search and a read", rows: []knowledge.Row{searched, doc}, record: ended, want: []knowledge.Row{doc}},
		{name: "dropped docs", rows: []knowledge.Row{searched, dropped}, record: ended, want: []knowledge.Row{doc}},
		{name: "nothing handed over", rows: []knowledge.Row{searched}, record: ended, want: []knowledge.Row{}},
		{name: "a lookup that did not end", rows: []knowledge.Row{searched, doc}, record: failed},
		{name: "a key in the arguments", rows: []knowledge.Row{doc, redacted}, record: ended},
		{name: "a review of v0.38.0", rows: []knowledge.Row{linked}, record: none},

		{name: "a new title", rows: []knowledge.Row{doc}, record: ended, change: func(mr *gitlab.MergeRequest) { mr.Title = "Import" }},
		{name: "a new description", rows: []knowledge.Row{doc}, record: ended, change: func(mr *gitlab.MergeRequest) { mr.Description += "8" }},
		{name: "a new branch", rows: []knowledge.Row{doc}, record: ended, change: func(mr *gitlab.MergeRequest) { mr.SourceBranch = "PROJ-8" }},

		{name: "a re-run", rows: []knowledge.Row{doc}, record: ended, queue: rerun(store.TriggerRerun, nil, true, true)},
		{name: "a re-run of the failed skills", rows: []knowledge.Row{doc}, record: ended,
			queue: rerun(store.TriggerRerunFailed, []string{"security"}, false, true)},
		{name: "a start", rows: []knowledge.Row{doc}, record: ended, queue: func(iid int64) string {
			id, _, err := env.Store.StartRun(env.ctx, env.MRKey(iid), testProjectPath, head, "main")
			if err != nil {
				t.Fatal(err)
			}
			return id
		}},
		{name: "a push that a command landed on", rows: []knowledge.Row{doc}, record: ended, queue: func(iid int64) string {
			id := push(iid)
			if got := rerun(store.TriggerRerun, nil, false, true)(iid); got != id {
				t.Errorf("the command made the run %s", got)
			}
			return id
		}},
		{name: "a full review that pergent.sh queued", rows: []knowledge.Row{doc}, record: ended,
			queue: rerun(store.TriggerRerun, nil, true, false), want: []knowledge.Row{doc}},

		{name: "after a restart, its own lookup", rows: []knowledge.Row{doc}, record: ended, queue: recorded(push, own, true), want: []knowledge.Row{own}},
		{name: "after a restart, its own lookup that a person asked for", rows: []knowledge.Row{doc}, record: ended,
			queue: recorded(rerun(store.TriggerRerun, nil, true, true), own, true), want: []knowledge.Row{own}},
		{name: "after a restart, its own lookup that did not end", rows: []knowledge.Row{doc}, record: ended, queue: recorded(push, own, false)},
	} {
		t.Run(c.name, func(t *testing.T) {
			iid := int64(i + 2)
			before := env.Enqueue(iid, sha('a'))
			var rec *store.LookupRecord
			if c.record != none {
				rec = &store.LookupRecord{Key: key, Ended: c.record == ended, At: env.Now()}
			}
			if err := env.Store.SetRunKnowledge(env.ctx, before, c.rows, "", rec); err != nil {
				t.Fatal(err)
			}
			mr := docsMR(iid, head)
			if c.change != nil {
				c.change(&mr)
			}
			env.GitLab.SetMR(mr)
			queue := c.queue
			if queue == nil {
				queue = push
			}

			id := queue(iid)
			run(t, id)

			switch {
			case c.want == nil:
				wantCalls(t, true)
				wantKnowledge(t, env, id, "", docRows...)
				wantTokensOf(t, env, id, usedByConfig(int(iid), 400, 100))
			case len(c.want) == 0:
				wantCalls(t, false)
				wantKnowledge(t, env, id, "The lookup found nothing to read in the description")
				wantTokensOf(t, env, id)
			default:
				wantCalls(t, false, c.want)
				wantKnowledge(t, env, id, "Same docs as the review before, read again", "read "+docReason)
				wantTokensOf(t, env, id)
			}
			wantRecord(t, env, id, true, "")
			if got := lookupRecord(t, env, id); got != nil && (got.Key == key) != (c.change == nil) {
				t.Errorf("the record has the old key: %v", got.Key == key)
			}
		})
	}

	t.Run("a repeat with a failed call", func(t *testing.T) {
		lookup.again = func(_ context.Context, docs []knowledge.Row) knowledge.Outcome { return lastFails(docs) }
		defer func() { lookup.again = nil }()
		before := env.Enqueue(50, sha('a'))
		if err := env.Store.SetRunKnowledge(env.ctx, before, []knowledge.Row{doc, own}, "",
			&store.LookupRecord{Key: key, Ended: true, At: env.Now()}); err != nil {
			t.Fatal(err)
		}
		id := docsReview(t, env, 50, head)
		wantCalls(t, false, []knowledge.Row{doc, own})
		if file := jobDocs(t, env, id); !strings.Contains(file, docText) {
			t.Errorf("the review lacks the doc that worked: %q", file)
		}
		wantKnowledge(t, env, id, "", "read "+docReason, "failed the server said: no such issue")
		wantRecord(t, env, id, false, "")

		docsReview(t, env, 50, sha('d'))
		wantCalls(t, true)
	})

	t.Run("a tool that is off now", func(t *testing.T) {
		before := docsReview(t, env, 51, sha('a'))
		wantCalls(t, true)
		off := knowledge.Switch{Source: source, Tool: "getPage"}
		if _, _, err := env.Store.SetKnowledgeOff(env.ctx, testInstance, testProjectPath, []knowledge.Switch{off}, knowledge.Off{off: true}); err != nil {
			t.Fatal(err)
		}
		id := docsReview(t, env, 51, head)
		wantCalls(t, true)
		was, is := lookupRecord(t, env, before), lookupRecord(t, env, id)
		if was == nil || is == nil || was.Key == is.Key {
			t.Errorf("records = %+v and %+v; want 2 keys", was, is)
		}
	})

	// Only the calls can't be read: the run's own record, which is read first, and
	// the claim work.
	t.Run("the last lookup can't be read", func(t *testing.T) {
		docsReview(t, env, 52, sha('a'))
		wantCalls(t, true)
		id := queueDocs(t, env, 52, head)
		restore := hideCalls(t, env)
		dispatch(t, env)
		restore() // or the review can't store what it finds now
		wantDocsWait(t, env, id)
		afterRead(t, env)
		wantCalls(t, true)
		if file := jobDocs(t, env, id); !strings.Contains(file, docText) {
			t.Errorf("knowledge-base.md = %q", file)
		}
		wantKnowledge(t, env, id, "", docRows...)
		if !strings.Contains(env.Logs(), "asking the model: the last lookup can't be read") {
			t.Errorf("no warning:\n%s", env.Logs())
		}
	})
}

// hideCalls makes every read and write of the calls of a review fail until
// restore. The claim of a run and the records of the lookups still work.
func hideCalls(t *testing.T, env *testEnv) (restore func()) {
	t.Helper()
	execSQL(t, env, "ALTER TABLE run_knowledge RENAME COLUMN redacted TO redacted_gone")
	return func() {
		t.Helper()
		execSQL(t, env, "ALTER TABLE run_knowledge RENAME COLUMN redacted_gone TO redacted")
	}
}

// A repeat waits as a lookup does: it holds the slot, ends after 128 seconds at
// most and is cancelled by a newer push. No model was asked, so its note about the
// time is the same for a team's entry.
func TestRepeatWaits(t *testing.T) {
	t.Parallel()
	env, lookup := docsEnv(t)
	team := ownerTeam(t, env)
	saveChain(t, env, store.Chain{Scope: store.ScopeTeam, TeamID: team,
		Entries: []store.EntryRef{addTeamModel(t, env, team, "team-a", "gpt-team-a", "key-team-a")}})
	started := make(chan struct{}, 10)
	lookup.again = func(ctx context.Context, docs []knowledge.Row) knowledge.Outcome {
		started <- struct{}{}
		select {
		case <-ctx.Done():
		case <-time.After(20 * time.Second):
			t.Error("nobody cancelled the repeat")
		}
		return lastFails(docs)
	}
	docsReview(t, env, 1, sha('a'))

	id := queueDocs(t, env, 1, sha('c'))
	dispatch(t, env)
	<-started
	wantDocsWait(t, env, id)
	if n := env.Engine.knowledgeReads.held(env.Now()); n != 1 {
		t.Errorf("%d slots are held, want 1", n)
	}
	env.SetNow(env.Now().Add(128 * time.Second))
	dispatch(t, env)
	if file := jobDocs(t, env, id); file != "" {
		t.Errorf("the Job got a file:\n%s", file)
	}
	wantKnowledge(t, env, id, "No doc was read: the 120-second limit was reached")
	wantRecord(t, env, id, false, "")
	// Nobody waits for it any more, so only the end of the term cancels it.
	env.Engine.knowledgeReads.mu.Lock()
	for _, r := range env.Engine.knowledgeReads.byReview {
		r.cancel()
	}
	env.Engine.knowledgeReads.mu.Unlock()
	env.Engine.knowledgeReads.running.Wait()

	docsReview(t, env, 2, sha('a'))
	older := queueDocs(t, env, 2, sha('c'))
	dispatch(t, env)
	<-started
	env.Enqueue(2, sha('d'))
	releaseDocs(t, env)
	env.Engine.knowledgeReads.running.Wait()
	if r := env.Run(older); r.State != store.Superseded {
		t.Errorf("run = %s, want superseded", r.State)
	}
	wantTokensOf(t, env, older)
}

// setRead replaces the calls of run id and keeps the key of its record.
func setRead(t *testing.T, env *testEnv, id, note, adminNote string, ended bool, rows ...knowledge.Row) store.LookupRecord {
	t.Helper()
	rec := lookupRecord(t, env, id)
	if rec == nil {
		t.Fatalf("run %s has no record\n%s", id, env.Logs())
	}
	rec.Ended, rec.AdminNote = ended, adminNote
	if err := env.Store.SetRunKnowledge(env.ctx, id, rows, note, rec); err != nil {
		t.Fatal(err)
	}
	return *rec
}

// A backup model that starts after a restart reads the docs of its review again.
// It never asks the model, also for a review that a person asked for. The next push
// asks when that lookup had not ended or when the attempt lacks one of its docs.
func TestAttemptRepeats(t *testing.T) {
	t.Parallel()
	e, _ := newFallbackE2E(t, "team-a", "team-b")
	env := e.env
	lookup := serveLookup(env)
	source := addDocs(t, env, ownerTeam(t, env), issueTool())
	searched := docOutcome().Rows[0]
	doc, redacted, dropped := issueRow(source, "PROJ-7"), issueRow(source, "PROJ-8"), issueRow(source, "PROJ-9")
	redacted.Redacted, dropped.Result = true, knowledge.ResultDropped
	failed := issueRow(source, "PROJ-6")
	failed.Result, failed.Reason = knowledge.ResultFailed, "the server said: no such issue"

	for i, c := range []struct {
		name            string
		note, adminNote string // of the first run
		ended           bool
		rows            []knowledge.Row
		hidden          bool // the store can't read the rows

		repeats   bool
		wantNote  string
		wantRows  []string
		wantEnded bool
		pushAsks  bool // the next push
	}{
		{name: "docs", ended: true, rows: []knowledge.Row{searched, doc, redacted},
			repeats: true, wantRows: []string{"read " + docReason}, pushAsks: true},
		{name: "docs of a repeat with a failed call", rows: []knowledge.Row{doc, failed},
			repeats: true, wantRows: []string{"read " + docReason}, pushAsks: true},
		{name: "only docs that can't be read again", ended: true, rows: []knowledge.Row{searched, redacted},
			wantNote: "The lookup found no doc to give to the review", wantRows: []string{"searched"}, pushAsks: true},
		{name: "a lookup that failed", note: knowledge.NoteNoAnswer, adminNote: knowledge.NoteLimit, rows: []knowledge.Row{searched},
			wantNote: knowledge.NoteNoAnswer, wantRows: []string{"searched"}, pushAsks: true},
		{name: "dropped docs", ended: true, rows: []knowledge.Row{dropped},
			wantRows: []string{"dropped " + docReason}, wantEnded: true},
		// The attempt has no record, so the push finds that of the first run.
		{name: "a store error", ended: true, rows: []knowledge.Row{doc}, hidden: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			iid, head := int64(i+1), sha("acdef1"[i])
			execSQL(t, env, "DELETE FROM model_entry_marks") // team-a is first again
			servePublish(env, iid, head)
			first := docsReview(t, env, iid, head)
			execSQL(t, env, "UPDATE runs SET quota_checked = true WHERE id = '"+first+"'")
			rec := setRead(t, env, first, c.note, c.adminNote, c.ended, c.rows...)
			asks, repeats := len(lookup.asked()), len(lookup.repeats())

			token := string(env.Secret(first).Data["result-token"])
			if code := e.postResult(t, first, token, failedOn(t, head, "quota")); code != http.StatusOK {
				t.Fatalf("status %d", code)
			}
			publish(t, env)
			wantFellBack(t, env, first, store.ClassQuota)
			env.Engine.forgetLastTerm()
			restore := func() {}
			if c.hidden {
				restore = hideCalls(t, env)
			}
			dispatch(t, env)
			restore()
			afterRead(t, env)

			attempts, err := env.Store.Attempts(env.ctx, first)
			if err != nil || len(attempts) != 2 {
				t.Fatalf("Attempts = %d, %v", len(attempts), err)
			}
			next := attempts[1].ID
			if file := jobDocs(t, env, next); strings.Contains(file, docText) != c.repeats {
				t.Errorf("knowledge-base.md = %q", file)
			}
			if n := len(lookup.asked()); n != asks {
				t.Errorf("asked %d times, want %d", n, asks)
			}
			if got := lookup.repeats()[repeats:]; c.repeats != (len(got) == 1) ||
				c.repeats && !slices.Equal(calledFor(got[0]), calledFor([]knowledge.Row{doc})) {
				t.Errorf("read again %+v", got)
			}
			wantKnowledge(t, env, next, c.wantNote, c.wantRows...)
			if c.hidden {
				if got := lookupRecord(t, env, next); got != nil {
					t.Errorf("record = %+v, want none", got)
				}
				if !strings.Contains(env.Logs(), "what the review read before can't be read") {
					t.Errorf("no warning:\n%s", env.Logs())
				}
			} else {
				wantRecord(t, env, next, c.wantEnded, c.adminNote)
				if got := lookupRecord(t, env, next); got != nil && got.Key != rec.Key {
					t.Error("the attempt has another key than its review")
				}
			}
			wantTokensOf(t, env, next)
			if got, _, err := env.Store.RunKnowledge(env.ctx, first); err != nil || len(got) != len(c.rows) {
				t.Errorf("the first run has %d rows now, %v", len(got), err)
			}

			docsReview(t, env, iid, sha('9'))
			if asked := len(lookup.asked()) > asks; asked != c.pushAsks {
				t.Errorf("the next push asked = %v, want %v", asked, c.pushAsks)
			}
		})
	}
}

// After a restart the reviewers read the docs that their run recorded as read,
// once for all of them. They never ask the model, and change nothing of the run.
// It sets config.PanelMinVersion, so it is not parallel.
func TestReviewerRepeats(t *testing.T) {
	e := newMultiReviewE2E(t, []string{"team-a"}, [][]string{{"team-b"}}, []string{"team-j"})
	env := e.env
	lookup := serveLookup(env)
	source := addDocs(t, env, ownerTeam(t, env), issueTool())
	searched := docOutcome().Rows[0]
	doc, redacted, dropped := issueRow(source, "PROJ-7"), issueRow(source, "PROJ-8"), issueRow(source, "PROJ-9")
	redacted.Redacted, dropped.Result = true, knowledge.ResultDropped

	for i, c := range []struct {
		name  string
		rows  []knowledge.Row
		reads bool // doc again
	}{
		{"docs", []knowledge.Row{searched, doc, redacted}, true},
		{"dropped docs", []knowledge.Row{searched, dropped}, false},
		{"no doc", []knowledge.Row{searched}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			id := docsReview(t, env, int64(i+1), sha("acd"[i]))
			execSQL(t, env, "UPDATE runs SET quota_checked = true WHERE id = '"+id+"'")
			rec := setRead(t, env, id, "a note", "", true, c.rows...)
			asks, repeats := len(lookup.asked()), len(lookup.repeats())
			env.Engine.forgetLastTerm()
			let := make(chan struct{}) // no repeat ends before both reviewers wait
			lookup.again = func(_ context.Context, docs []knowledge.Row) knowledge.Outcome {
				<-let
				return readAgain(docs)
			}

			dispatch(t, env)
			members := []store.ReviewMember{memberOf(t, env, id, 1), memberOf(t, env, id, 2)}
			for _, m := range members {
				if waits := env.Job(m.ID) == nil; waits != c.reads {
					t.Errorf("reviewer %d waits = %v, want %v", m.Reviewer, waits, c.reads)
				}
			}
			close(let)
			afterRead(t, env)

			for _, m := range members {
				if file := jobDocs(t, env, m.ID); strings.Contains(file, docText) != c.reads {
					t.Errorf("reviewer %d has knowledge-base.md = %q", m.Reviewer, file)
				}
			}
			if n := len(lookup.asked()); n != asks {
				t.Errorf("asked %d times, want %d", n, asks)
			}
			if got := lookup.repeats()[repeats:]; c.reads != (len(got) == 1) ||
				c.reads && !slices.Equal(calledFor(got[0]), calledFor([]knowledge.Row{doc})) {
				t.Errorf("read again %+v", got)
			}
			rows, note, err := env.Store.RunKnowledge(env.ctx, id)
			same := slices.EqualFunc(rows, c.rows, func(a, b knowledge.Row) bool { return a.Result == b.Result && a.Name == b.Name })
			if err != nil || note != "a note" || !same {
				t.Errorf("the run has the note %q and %+v now, %v", note, rows, err)
			}
			if got := lookupRecord(t, env, id); got == nil || got.Key != rec.Key || !got.Ended || !got.At.Equal(rec.At) {
				t.Errorf("record = %+v, want %+v", got, rec)
			}
		})
	}
}
