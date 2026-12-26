package store

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/gopaytech/pergent.sh/internal/knowledge"
	"github.com/gopaytech/pergent.sh/internal/toolcall"
)

// lookupRows are the rows of a lookup that searched, read one doc, failed once
// and made one call whose arguments held a key.
func lookupRows(source string, at time.Time) []knowledge.Row {
	row := func(tool, arguments string, result knowledge.Result) knowledge.Row {
		return knowledge.Row{SourceID: source, Source: "Docs", Tool: tool, Arguments: arguments, Result: result, ReadAt: at}
	}
	search := row("search", `{"query":"PROJ-123 \u0000","limit":5}`, knowledge.Searched)
	search.Chars = 900
	read := row("get_issue", `{"key":"PROJ-123"}`, knowledge.ResultRead)
	read.Name, read.Chars, read.Reason = "PROJ-123", 42, "The title names this ticket."
	failed := row("get_page", `{"id":"9"}`, knowledge.ResultFailed)
	failed.Reason = "not finished in time"
	hidden := row("search", `{"query":"***"}`, knowledge.Searched)
	hidden.Redacted = true
	return []knowledge.Row{search, read, failed, hidden}
}

// wantLookup checks the lookup of a run; nil: it has none.
func wantLookup(t *testing.T, s *Store, runID string, want *LookupRecord) {
	t.Helper()
	got, found, err := s.RunLookup(ctx, runID)
	if err != nil {
		t.Fatalf("RunLookup: %v", err)
	}
	if want == nil {
		want = &LookupRecord{}
		if found {
			t.Errorf("RunLookup = %+v, want none", got)
		}
	} else if !found {
		t.Errorf("RunLookup found none, want %+v", *want)
	}
	if !sameLookup(got, *want) {
		t.Errorf("RunLookup = %+v, want %+v", got, *want)
	}
}

// sameLookup compares the times with Equal: what Postgres returns has another
// zone.
func sameLookup(a, b LookupRecord) bool {
	return a.Key == b.Key && a.Ended == b.Ended && a.AdminNote == b.AdminNote && a.At.Equal(b.At)
}

// The calls of a lookup come back as they were stored, beside a row of a link
// from before. The record of the lookup is replaced with the rows.
func TestRunKnowledgeCalls(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	source := newKnowledgeSource(t, s, knowledgeSource(0, "Docs", t0))
	run := enqueue(t, s, mr1, "a1")
	wantLookup(t, s, run, nil)

	rows := append(lookupRows(source, t0), knowledge.Row{Link: "https://docs.example.com/d/1", SourceID: source,
		Source: "Docs", Tool: "read_doc", Name: "1", Result: knowledge.ResultRead, Chars: 7, ReadAt: t0})
	first := LookupRecord{Key: "key-1", Ended: true, At: t0}
	if err := s.SetRunKnowledge(ctx, run, rows, "", &first); err != nil {
		t.Fatal(err)
	}
	wantRunKnowledge(t, s, run, rows, "")
	wantLookup(t, s, run, &first)

	second := LookupRecord{Key: "key-2", AdminNote: "the model refused the key (HTTP 401)", At: t0.Add(time.Minute)}
	if err := s.SetRunKnowledge(ctx, run, nil, "No doc was read: the model did not answer", &second); err != nil {
		t.Fatal(err)
	}
	wantRunKnowledge(t, s, run, nil, "No doc was read: the model did not answer")
	wantLookup(t, s, run, &second)

	// A row that can't be stored changes nothing, the record included.
	if err := s.SetRunKnowledge(ctx, run, []knowledge.Row{{Tool: "search"}}, "lost", &first); err == nil {
		t.Error("a row with no result was stored")
	}
	wantLookup(t, s, run, &second)

	// A dispatch with no lookup leaves nothing of the one before.
	if err := s.SetRunKnowledge(ctx, run, nil, "", nil); err != nil {
		t.Fatal(err)
	}
	wantRunKnowledge(t, s, run, nil, "")
	wantLookup(t, s, run, nil)

	for _, id := range []string{"00000000-0000-0000-0000-000000000000", "not-a-run"} {
		if err := s.SetRunKnowledge(ctx, id, nil, "", &first); err == nil {
			t.Errorf("SetRunKnowledge(%s) of no run = nil; want an error", id)
		}
		wantLookup(t, s, id, nil)
	}
}

// A run finds the newest lookup before it on its merge request, also the one of
// an earlier attempt of its own review.
func TestLastLookup(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	source := newKnowledgeSource(t, s, knowledgeSource(0, "Docs", t0))
	at := func(minute int) time.Time { return t0.Add(time.Duration(minute) * time.Minute) }
	// run is a run made at minute. With a key it has a lookup.
	run := func(mr MRKey, head string, minute int, key string, ended bool, rows []knowledge.Row) string {
		t.Helper()
		id := enqueue(t, s, mr, head)
		setRun(t, s, id, `created_at = $2`, at(minute))
		var rec *LookupRecord
		if key != "" {
			rec = &LookupRecord{Key: key, Ended: ended, At: at(minute)}
		}
		if err := s.SetRunKnowledge(ctx, id, rows, "a note", rec); err != nil {
			t.Fatal(err)
		}
		return id
	}
	attemptOf := func(id, root string) string {
		t.Helper()
		setRun(t, s, id, `attempt_of = $2::uuid`, root)
		return id
	}
	calls := lookupRows(source, t0)
	link := []knowledge.Row{{Link: "https://docs.example.com/d/1", SourceID: source, Source: "Docs", Tool: "read_doc",
		Name: "1", Result: knowledge.ResultRead, ReadAt: t0}}

	first := run(mr1, "a1", 1, "first", true, calls)
	failed := run(mr1, "a2", 3, "failed", false, nil)
	// Newer lookups of other merge requests: another number, another project
	// and another instance.
	other := run(mr2, "b1", 4, "other", true, calls)
	run(MRKey{Instance: mr1.Instance, ProjectID: 8, IID: mr1.IID}, "c1", 4, "other project", true, calls)
	run(MRKey{Instance: "https://git.example.com", ProjectID: mr1.ProjectID, IID: mr1.IID}, "d1", 4, "other instance", true, calls)
	old := run(mr1, "a3", 5, "", false, link) // of v0.38.0
	root := run(mr1, "a4", 6, "review", true, calls[:2])
	attempt := attemptOf(run(mr1, "a5", 7, "attempt", false, nil), root)
	sibling := attemptOf(run(mr1, "a6", 8, "", false, nil), root)
	next := run(mr1, "a7", 9, "next", true, calls)
	// 2 runs made at one time: their IDs, which are random, give the order. The
	// key of each is its own ID.
	twins := []string{run(mr3, "e1", 1, "", false, nil), run(mr3, "e2", 1, "", false, nil)}
	slices.Sort(twins)
	for _, id := range twins {
		if err := s.SetRunKnowledge(ctx, id, nil, "a note", &LookupRecord{Key: id, Ended: true, At: at(1)}); err != nil {
			t.Fatal(err)
		}
	}
	afterTwins := run(mr3, "e3", 2, "", false, nil)

	for _, c := range []struct {
		what, id string
		key      string // "": none is found
		ended    bool
		rows     []knowledge.Row
	}{
		{"the first run", first, "", false, nil},
		{"the second run", failed, "first", true, calls},
		{"after a lookup that failed", old, "failed", false, nil},
		{"after a run with no lookup", root, "failed", false, nil},
		{"an attempt of a review with a lookup", attempt, "review", true, calls[:2]},
		{"an attempt after one whose lookup failed", sibling, "attempt", false, nil},
		{"after that review", next, "attempt", false, nil},
		{"the first of 2 runs made at one time", twins[0], "", false, nil},
		{"the second of them", twins[1], twins[0], true, nil},
		{"after both", afterTwins, twins[1], true, nil},
		{"another merge request", other, "", false, nil},
		{"an unknown run", "00000000-0000-0000-0000-000000000000", "", false, nil},
		{"no run ID", "not-a-run", "", false, nil},
	} {
		rec, rows, found, err := s.LastLookup(ctx, c.id)
		if err != nil || found != (c.key != "") || rec.Key != c.key || rec.Ended != c.ended {
			t.Errorf("%s: LastLookup = %+v, %v, %v; want key %q, ended %v", c.what, rec, found, err, c.key, c.ended)
			continue
		}
		wantKnowledgeRows(t, c.what, rows, c.rows)
	}

	// All of the record, and a source that was removed since.
	full := LookupRecord{Key: "full", AdminNote: "the model refused the key (HTTP 401)", At: at(10)}
	if err := s.SetRunKnowledge(ctx, first, calls, "", &full); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.DeleteKnowledgeSource(ctx, source); err != nil || !ok {
		t.Fatalf("DeleteKnowledgeSource = %v, %v", ok, err)
	}
	rec, rows, found, err := s.LastLookup(ctx, failed)
	if err != nil || !found || !sameLookup(rec, full) {
		t.Errorf("LastLookup = %+v, %v, %v; want %+v", rec, found, err, full)
	}
	gone := lookupRows("", t0)
	wantKnowledgeRows(t, "a removed source", rows, gone)
}

// A later attempt of a judge run takes the rows, the note and the record of the
// lookup of the run before it, in place of its own.
func TestCopyKeepsLookup(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	source := newKnowledgeSource(t, s, knowledgeSource(0, "Docs", t0))
	rows := lookupRows(source, t0)
	stale := LookupRecord{Key: "stale", Ended: true, At: t0}
	for _, c := range []struct {
		what string
		mr   MRKey
		rows []knowledge.Row
		note string
		rec  *LookupRecord
	}{
		{"a review with a lookup", mr1, rows, "a note", &LookupRecord{Key: "key", Ended: true, AdminNote: "exact", At: t0.Add(time.Minute)}},
		{"a review with none", mr2, nil, "", nil},
	} {
		from := enqueue(t, s, c.mr, "a1")
		setRun(t, s, from, `created_at = $2`, t0)
		if err := s.SetRunKnowledge(ctx, from, c.rows, c.note, c.rec); err != nil {
			t.Fatal(err)
		}
		attempt := enqueue(t, s, c.mr, "a2")
		if err := s.SetRunKnowledge(ctx, attempt, rows[:1], "old", &stale); err != nil {
			t.Fatal(err)
		}
		setRun(t, s, attempt, `created_at = $2, attempt_of = $3::uuid, state = 'running'`, t0.Add(time.Hour), from)
		for range 2 { // again when it is claimed again
			if err := s.InheritMultiReviewSplit(ctx, attempt); err != nil {
				t.Fatalf("%s: InheritMultiReviewSplit: %v", c.what, err)
			}
			wantRunKnowledge(t, s, attempt, c.rows, c.note)
			wantLookup(t, s, attempt, c.rec)
		}
		wantRunKnowledge(t, s, from, c.rows, c.note)
		wantLookup(t, s, from, c.rec)
	}
}

// storedLookupUsage is one row of lookup_usage. The numbers are nil for NULL.
type storedLookupUsage struct {
	RunID                            *string
	Instance                         string
	ProjectID                        int64
	Path                             string
	IID                              int64
	Provider, Model, Source          string
	TeamID                           *int64
	EntryID                          string
	Owner                            *int64
	In, Out                          int64
	CacheRead, CacheWrite, Reasoning *int64
	Missing                          bool
}

func TestAddLookupUsage(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	team, other := newTeam(t, s, "Payments"), newTeam(t, s, "Platform")
	ownRepo(t, s, team, mr1.Instance, "acme/widgets")
	run, unused := enqueue(t, s, mr1, "a1"), enqueue(t, s, mr2, "b1")
	n := func(v int64) *int64 { return &v }
	add := func(u LookupUsage) {
		t.Helper()
		if err := s.AddLookupUsage(ctx, u); err != nil {
			t.Fatalf("AddLookupUsage(%+v): %v", u, err)
		}
	}
	stored := func() []storedLookupUsage {
		t.Helper()
		rows, err := s.pool.Query(ctx, `SELECT run_id::text, instance, project_id, project_path, mr_iid, provider, model, source,
				team_id, entry_id, owner_team_id, tokens_in, tokens_out, cache_read, cache_write, reasoning, missing
			FROM lookup_usage ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[storedLookupUsage])
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	ofRun := LookupUsage{RunID: run, MR: mr1, ProjectPath: "Acme/Widgets", Entry: EntryRef{SourceTeam, "m1"}, Provider: "openai",
		Model: "gpt", EntryTeam: other, At: t0,
		Usage: toolcall.Usage{In: 100, Out: 20, CacheRead: n(3), CacheWrite: n(0), Reasoning: n(5)}}
	add(ofRun)
	// The repository moves: the next row has its new owner, the first keeps
	// the old one.
	if err := setOwner(t, s, team); err != nil {
		t.Fatal(err)
	}
	ownRepo(t, s, other, mr1.Instance, "acme/widgets")
	again := ofRun
	again.Usage = toolcall.Usage{In: 7, Out: 1, CacheRead: n(4), Missing: true}
	add(again)
	add(LookupUsage{MR: MRKey{Instance: mr1.Instance, ProjectID: mr1.ProjectID}, ProjectPath: "acme/widgets", Entry: EntryRef{SourceGlobal, "m2"},
		Provider: "anthropic", Model: "claude", At: t0, Usage: toolcall.Usage{In: 10}})
	add(LookupUsage{Entry: EntryRef{SourceTeam, "m3"}, Provider: "openai", Model: "gpt", EntryTeam: team, Team: team, At: t0,
		Usage: toolcall.Usage{In: 1, Out: 2}})
	add(LookupUsage{Entry: EntryRef{SourceGlobal, "m2"}, Provider: "anthropic", Model: "claude", At: t0, Usage: toolcall.Usage{Missing: true}})

	// A count that the provider did not name is 0, and NULL only when it reported
	// no usage for a request.
	tests := []storedLookupUsage{
		{nil, mr1.Instance, 7, "acme/widgets", 0, "anthropic", "claude", "global", nil, "m2", &other, 10, 0, n(0), n(0), n(0), false},
		{nil, "", 0, "", 0, "openai", "gpt", "team", &team, "m3", &team, 1, 2, n(0), n(0), n(0), false},
		{nil, "", 0, "", 0, "anthropic", "claude", "global", nil, "m2", nil, 0, 0, nil, nil, nil, true},
	}
	want := append([]storedLookupUsage{
		{&run, mr1.Instance, 7, "Acme/Widgets", 3, "openai", "gpt", "team", &other, "m1", &team, 100, 20, n(3), n(0), n(5), false},
		{&run, mr1.Instance, 7, "Acme/Widgets", 3, "openai", "gpt", "team", &other, "m1", &other, 7, 1, n(4), nil, nil, true},
	}, tests...)
	if got := stored(); !reflect.DeepEqual(got, want) {
		t.Errorf("lookup_usage = %+v, want %+v", got, want)
	}
	var times int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM lookup_usage WHERE reported_at = $1`, t0).Scan(&times); err != nil || times != len(want) {
		t.Errorf("%d rows are at the time of the lookup, %v; want %d", times, err, len(want))
	}

	sum, missing, found, err := s.RunLookupUsage(ctx, run)
	if want := (TokenSum{In: 107, Out: 21, CacheRead: 7, Reasoning: 5, Unknown: 1}); err != nil || !found || !missing || sum != want {
		t.Errorf("RunLookupUsage = %+v, missing %v, found %v, %v; want %+v, missing and found", sum, missing, found, err, want)
	}
	for _, id := range []string{unused, "not-a-run"} {
		if sum, missing, found, err := s.RunLookupUsage(ctx, id); err != nil || found || missing || sum != (TokenSum{}) {
			t.Errorf("RunLookupUsage(%s) = %+v, %v, %v, %v; want none", id, sum, missing, found, err)
		}
	}

	// A run that went during the lookup stores nothing and is no error.
	goneRun := ofRun
	goneRun.RunID = "00000000-0000-0000-0000-000000000000"
	add(goneRun)
	goneRun.RunID = "not-a-run"
	if err := s.AddLookupUsage(ctx, goneRun); err == nil {
		t.Error("AddLookupUsage of a malformed run ID = nil; want an error")
	}
	if got := stored(); len(got) != len(want) {
		t.Errorf("%d rows after a run that is gone, want %d", len(got), len(want))
	}

	if _, err := s.pool.Exec(ctx, `DELETE FROM runs WHERE id = $1::uuid`, run); err != nil {
		t.Fatal(err)
	}
	if got := stored(); !reflect.DeepEqual(got, tests) {
		t.Errorf("after the run went: %+v, want the Tests only: %+v", got, tests)
	}
}

// The health of a source counts each call once, also when an attempt stored it
// again, and a search that worked counts as a read.
func TestKnowledgeHealthCalls(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	source := newKnowledgeSource(t, s, knowledgeSource(0, "Docs", t0))
	call := func(tool, arguments string, result knowledge.Result, reason string) knowledge.Row {
		return knowledge.Row{SourceID: source, Tool: tool, Arguments: arguments, Result: result, Reason: reason, ReadAt: t0}
	}
	// All at one time: the calls of one answer start together.
	rows := []knowledge.Row{
		call("search", `{"query":"a"}`, knowledge.Searched, ""),
		call("search", `{"query":"b"}`, knowledge.Searched, ""),
		call("get_issue", `{"query":"a"}`, knowledge.ResultRead, ""),
		call("get_page", `{"id":"1"}`, knowledge.ResultFailed, "no such page"),
		call("get_page", `{"id":"2"}`, knowledge.ResultFailed, "no such page"),
	}
	for i, mr := range []MRKey{mr1, mr2, mr3} {
		id := enqueue(t, s, mr, "a1")
		stored := slices.Clone(rows)
		if i == 1 { // a doc that only the run that drops its docs read
			stored = append(stored, call("get_issue", `{"query":"b"}`, knowledge.ResultRead, ""))
		}
		if err := s.SetRunKnowledge(ctx, id, stored, "", &LookupRecord{Key: "key", Ended: true, At: t0}); err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			if err := s.DropRunKnowledge(ctx, id); err != nil {
				t.Fatal(err)
			}
			stored[2].Result, stored[5].Result = knowledge.ResultDropped, knowledge.ResultDropped
			wantRunKnowledge(t, s, id, stored, "")
		}
	}
	got, err := s.KnowledgeHealth(ctx, []string{source}, t0)
	want := map[string]KnowledgeHealth{source: {Read: 4, Failed: 2, LastError: "no such page"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("KnowledgeHealth = %+v, %v; want %+v", got, err, want)
	}
}

// 0070 keeps the rows of v0.38.0, and v0.38.0 can still write, read and count
// on the new schema.
func TestMigration0070KeepsRows(t *testing.T) {
	t.Parallel()
	s := newStoreAt(t, 69)
	source := newKnowledgeSource(t, s, knowledgeSource(0, "Docs", t0))
	run := enqueue(t, s, mr1, "a1")
	insert := func(position int, link string, result knowledge.Result) error {
		_, err := s.pool.Exec(ctx, `INSERT INTO run_knowledge (run_id, position, link, source_id, source, tool, name,
				result, chars, reason, read_at)
			VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
			run, position, link, source, "Docs", "read_doc", "1", string(result), 7, "a reason", t0)
		return err
	}
	var rows []knowledge.Row
	add := func(result knowledge.Result) {
		t.Helper()
		link := "https://docs.example.com/d/" + string(result)
		if err := insert(len(rows), link, result); err != nil {
			t.Fatalf("insert %s: %v", result, err)
		}
		rows = append(rows, knowledge.Row{Link: link, SourceID: source, Source: "Docs", Tool: "read_doc", Name: "1",
			Result: result, Chars: 7, Reason: "a reason", ReadAt: t0})
	}
	old := []knowledge.Result{knowledge.ResultRead, knowledge.ResultFailed, knowledge.ResultOff, knowledge.ResultOverLimit,
		knowledge.ResultIgnored, knowledge.ResultDropped}
	for _, result := range old {
		add(result)
	}
	if err := insert(len(rows), "", knowledge.Searched); err == nil {
		t.Fatal("0069 already takes the result searched")
	}

	applyUpTo(t, s, 70)
	wantRunKnowledge(t, s, run, rows, "")
	wantLookup(t, s, run, nil)
	for _, result := range old {
		add(result)
	}
	wantRunKnowledge(t, s, run, rows, "")
	if err := insert(len(rows), "", "something else"); err == nil {
		t.Error("0070 takes any result")
	}

	// The calls of the new release have no link: v0.38.0 reads and counts them.
	if err := s.SetRunKnowledge(ctx, run, lookupRows(source, t0), "", &LookupRecord{Key: "key", At: t0}); err != nil {
		t.Fatal(err)
	}
	var links, read, failed int
	if err := s.pool.QueryRow(ctx, `SELECT count(link), count(DISTINCT (link, read_at)) FILTER (WHERE result IN ('read', 'dropped')),
			count(DISTINCT (link, read_at)) FILTER (WHERE result = 'failed')
		FROM run_knowledge WHERE source_id = $1`, source).Scan(&links, &read, &failed); err != nil || links != 4 || read != 1 || failed != 1 {
		t.Errorf("v0.38.0 counts %d links, %d read, %d failed, %v; want 4, 1, 1", links, read, failed, err)
	}
}
