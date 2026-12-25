package store

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/knowledge"
)

// knowledgeSource is a source of team (0: a global one) with one tool, made at
// at.
func knowledgeSource(team int64, name string, at time.Time) KnowledgeSource {
	return KnowledgeSource{TeamID: team, Name: name, URL: "https://docs.example.com/mcp",
		HeaderName: "Authorization", HeaderSealed: []byte("sealed " + name),
		Tools: []knowledge.Tool{{Name: "read_doc", Patterns: []string{"https://docs.example.com/d/{id}"},
			Inputs: map[string]knowledge.Input{"id": {Text: "{id}", Type: "string"}}}},
		CreatedAt: at, UpdatedAt: at}
}

func newKnowledgeSource(t *testing.T, s *Store, k KnowledgeSource) string {
	t.Helper()
	id, err := s.CreateKnowledgeSource(ctx, k)
	if err != nil {
		t.Fatalf("CreateKnowledgeSource(%s): %v", k.Name, err)
	}
	return id
}

func knowledgeSourceByID(t *testing.T, s *Store, id string) KnowledgeSource {
	t.Helper()
	k, found, err := s.KnowledgeSource(ctx, id)
	if err != nil || !found {
		t.Fatalf("KnowledgeSource(%s) = %v, %v; want found", id, found, err)
	}
	return k
}

func knowledgeNames(ks []KnowledgeSource) []string {
	var out []string
	for _, k := range ks {
		out = append(out, k.Name)
	}
	return out
}

// wantRunKnowledge checks a run's rows and note. A time is compared with
// Equal: what Postgres returns has another zone.
func wantRunKnowledge(t *testing.T, s *Store, runID string, want []knowledge.Row, wantNote string) {
	t.Helper()
	got, note, err := s.RunKnowledge(ctx, runID)
	if err != nil {
		t.Fatalf("RunKnowledge: %v", err)
	}
	if note != wantNote {
		t.Errorf("note = %q, want %q", note, wantNote)
	}
	wantKnowledgeRows(t, "run "+runID, got, want)
}

func wantKnowledgeRows(t *testing.T, what string, got, want []knowledge.Row) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: rows = %+v, want %+v", what, got, want)
	}
	for i := range got {
		if !got[i].ReadAt.Equal(want[i].ReadAt) {
			t.Errorf("%s: row %d read at %v, want %v", what, i, got[i].ReadAt, want[i].ReadAt)
		}
		got[i].ReadAt = want[i].ReadAt
		if got[i] != want[i] {
			t.Errorf("%s: row %d = %+v, want %+v", what, i, got[i], want[i])
		}
	}
}

// Open gives a read the source with the header value opened, and says when the
// value can't be opened. It needs no database.
func TestKnowledgeSourceOpen(t *testing.T) {
	t.Parallel()
	k := knowledgeSource(0, "Docs", t0)
	k.ID, k.Description = "source-1", "Pages of a team"
	want := knowledge.Source{ID: "source-1", Name: "Docs", Description: "Pages of a team", URL: k.URL, HeaderName: "Authorization", Tools: k.Tools}

	opened := want
	opened.HeaderValue = "Bearer docs-token"
	got := k.Open(func(sealed []byte) ([]byte, error) {
		if !bytes.Equal(sealed, k.HeaderSealed) {
			t.Errorf("open got %q, want the sealed value", sealed)
		}
		return []byte("Bearer docs-token"), nil
	})
	if !reflect.DeepEqual(got, opened) {
		t.Errorf("Open = %+v, want %+v", got, opened)
	}

	broken := want
	broken.HeaderBroken = true
	got = k.Open(func([]byte) ([]byte, error) { return []byte("half"), errors.New("another key") })
	if !reflect.DeepEqual(got, broken) {
		t.Errorf("Open with a value that can't be opened = %+v, want %+v", got, broken)
	}
}

func TestKnowledgeSourceCRUD(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	team := newTeam(t, s, "Payments")
	other := newTeam(t, s, "Platform")

	k := knowledgeSource(0, "Docs", t0)
	k.Description, k.ServerName, k.ServerVersion = "Design docs", "docs-server", "1.2.0"
	k.Tools = []knowledge.Tool{{Name: "read_doc", Description: "Read one doc", Checked: true,
		Patterns: []string{"https://docs.example.com/d/{id}"},
		Inputs:   map[string]knowledge.Input{"id": {Text: "{id}", Type: "string", Header: "Doc-Id"}}}}
	k.Teams = []int64{other, team}
	id := newKnowledgeSource(t, s, k)

	want := k
	want.ID, want.Teams = id, []int64{team, other}
	check := func(what string, got KnowledgeSource) {
		t.Helper()
		if !got.CreatedAt.Equal(want.CreatedAt) || !got.UpdatedAt.Equal(want.UpdatedAt) {
			t.Errorf("%s: times = %v, %v; want %v, %v", what, got.CreatedAt, got.UpdatedAt, want.CreatedAt, want.UpdatedAt)
		}
		got.CreatedAt, got.UpdatedAt = want.CreatedAt, want.UpdatedAt
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %+v, want %+v", what, got, want)
		}
	}
	check("read", knowledgeSourceByID(t, s, id))
	list, err := s.KnowledgeSources(ctx, 0)
	if err != nil || len(list) != 1 {
		t.Fatalf("KnowledgeSources(0) = %+v, %v; want the one", list, err)
	}
	check("list", list[0])
	if list, err := s.KnowledgeSources(ctx, team); err != nil || len(list) != 0 {
		t.Errorf("KnowledgeSources(team) = %+v, %v; want none: it is assigned, not the team's", list, err)
	}
	headers := func() []string {
		t.Helper()
		sealed, err := s.KnowledgeHeaders(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, h := range sealed {
			out = append(out, h.Source+": "+string(h.Sealed))
		}
		slices.Sort(out)
		return out
	}

	// A change with no header value keeps the stored one. The creation time
	// is kept too.
	change := want
	change.Name, change.Description, change.URL, change.HeaderName = "Docs 2", "All docs", "https://docs2.example.com/mcp", "X-Token"
	change.ServerName, change.ServerVersion = "docs-two", "2.0.0"
	change.Tools = []knowledge.Tool{{Name: "search", Patterns: []string{"https://docs2.example.com/*"},
		Inputs: map[string]knowledge.Input{"q": {Text: "{url}", Type: "string"}}}}
	change.Teams = []int64{other}
	change.CreatedAt, change.UpdatedAt = t0.Add(30*time.Minute), t0.Add(time.Hour)
	for _, none := range [][]byte{nil, {}} {
		change.HeaderSealed = none
		if ok, err := s.UpdateKnowledgeSource(ctx, change); err != nil || !ok {
			t.Fatalf("UpdateKnowledgeSource = %v, %v", ok, err)
		}
		want = change
		want.HeaderSealed, want.CreatedAt = []byte("sealed Docs"), t0
		check(fmt.Sprintf("changed with the value %#v", none), knowledgeSourceByID(t, s, id))
	}

	change.HeaderSealed = []byte("sealed again")
	if ok, err := s.UpdateKnowledgeSource(ctx, change); err != nil || !ok {
		t.Fatalf("UpdateKnowledgeSource with a value = %v, %v", ok, err)
	}
	want.HeaderSealed = []byte("sealed again")
	check("new value", knowledgeSourceByID(t, s, id))

	// A name is taken ignoring case, among the global sources and in each
	// team on its own.
	wiki := newKnowledgeSource(t, s, knowledgeSource(team, "Wiki", t0))
	if _, err := s.CreateKnowledgeSource(ctx, knowledgeSource(team, "WIKI", t0)); !errors.Is(err, ErrNameTaken) {
		t.Errorf("the same name in the team = %v; want ErrNameTaken", err)
	}
	newKnowledgeSource(t, s, knowledgeSource(other, "WIKI", t0))
	newKnowledgeSource(t, s, knowledgeSource(0, "wiki", t0))
	if _, err := s.CreateKnowledgeSource(ctx, knowledgeSource(0, "DOCS 2", t0)); !errors.Is(err, ErrNameTaken) {
		t.Errorf("the name of a global source = %v; want ErrNameTaken", err)
	}
	second := newKnowledgeSource(t, s, knowledgeSource(team, "Runbooks", t0))
	rename := knowledgeSource(team, "wiki", t0)
	rename.ID = second
	if ok, err := s.UpdateKnowledgeSource(ctx, rename); !errors.Is(err, ErrNameTaken) || ok {
		t.Errorf("rename to a taken name = %v, %v; want ErrNameTaken", ok, err)
	}
	if got := knowledgeSourceByID(t, s, wiki); got.TeamID != team || len(got.Teams) != 0 {
		t.Errorf("the team's source = team %d, teams %v; want %d and none", got.TeamID, got.Teams, team)
	}
	wantHeaders := []string{"Docs 2: sealed again", "Runbooks: sealed Runbooks", "WIKI: sealed WIKI", "Wiki: sealed Wiki", "wiki: sealed wiki"}
	if got := headers(); !slices.Equal(got, wantHeaders) {
		t.Errorf("KnowledgeHeaders = %q, want %q", got, wantHeaders)
	}

	gone := rename
	gone.ID, gone.Name = "no-such-source", "Gone"
	if ok, err := s.UpdateKnowledgeSource(ctx, gone); err != nil || ok {
		t.Errorf("change of an unknown source = %v, %v; want not found", ok, err)
	}
	if ok, err := s.DeleteKnowledgeSource(ctx, id); err != nil || !ok {
		t.Fatalf("DeleteKnowledgeSource = %v, %v", ok, err)
	}
	if ok, err := s.DeleteKnowledgeSource(ctx, id); err != nil || ok {
		t.Errorf("delete again = %v, %v; want not found", ok, err)
	}
	if _, found, err := s.KnowledgeSource(ctx, id); err != nil || found {
		t.Errorf("KnowledgeSource after the delete = %v, %v; want not found", found, err)
	}
}

func TestKnowledgeSourcesFor(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	team := newTeam(t, s, "Payments")
	other := newTeam(t, s, "Platform")
	add := func(owner int64, name string, hours int, teams ...int64) {
		t.Helper()
		k := knowledgeSource(owner, name, t0.Add(time.Duration(hours)*time.Hour))
		k.Teams = teams
		newKnowledgeSource(t, s, k)
	}
	// Made in another order than their times.
	add(0, "global new", 4, team, other)
	add(team, "own new", 3)
	add(team, "own old", 2)
	add(0, "global old", 0, team)
	add(0, "global of none", 5)
	add(0, "global of the other", 6, other)
	add(other, "theirs", 1)

	for _, c := range []struct {
		what string
		list func() ([]KnowledgeSource, error)
		want []string
	}{
		{"for the team", func() ([]KnowledgeSource, error) { return s.KnowledgeSourcesFor(ctx, team) },
			[]string{"own old", "own new", "global old", "global new"}},
		{"the team's own", func() ([]KnowledgeSource, error) { return s.KnowledgeSources(ctx, team) },
			[]string{"own old", "own new"}},
		{"global", func() ([]KnowledgeSource, error) { return s.KnowledgeSources(ctx, 0) },
			[]string{"global old", "global new", "global of none", "global of the other"}},
	} {
		got, err := c.list()
		if err != nil || !slices.Equal(knowledgeNames(got), c.want) {
			t.Errorf("%s = %q, %v; want %q", c.what, knowledgeNames(got), err, c.want)
		}
	}
}

// A save replaces the switches it names, and says what was off before it and
// is off after it.
func TestKnowledgeOff(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a := newKnowledgeSource(t, s, knowledgeSource(0, "A", t0))
	b := newKnowledgeSource(t, s, knowledgeSource(0, "B", t0))
	whole, search, read := knowledge.Switch{Source: a}, knowledge.Switch{Source: a, Tool: "search"}, knowledge.Switch{Source: a, Tool: "read_doc"}
	other := knowledge.Switch{Source: b, Tool: "search"}
	off := func(switches ...knowledge.Switch) knowledge.Off {
		out := knowledge.Off{}
		for _, sw := range switches {
			out[sw] = true
		}
		return out
	}
	wantOff := func(instance, project string, want knowledge.Off) {
		t.Helper()
		got, err := s.KnowledgeOff(ctx, instance, project)
		if err != nil || !maps.Equal(got, want) {
			t.Errorf("KnowledgeOff(%s, %s) = %v, %v; want %v", instance, project, got, err, want)
		}
	}
	set := func(project string, shown []knowledge.Switch, to, wantBefore, wantAfter knowledge.Off) {
		t.Helper()
		before, after, err := s.SetKnowledgeOff(ctx, "main", project, shown, to)
		if err != nil {
			t.Fatalf("SetKnowledgeOff: %v", err)
		}
		if !maps.Equal(before, wantBefore) || !maps.Equal(after, wantAfter) {
			t.Errorf("SetKnowledgeOff(%v, %v) = %v, %v; want %v, %v", shown, to, before, after, wantBefore, wantAfter)
		}
	}
	wantOff("main", "acme/widgets", off())

	on := knowledge.Switch{Source: a, Tool: "is on"}
	to := off(whole, other)
	to[on] = false
	set("Acme/Widgets", []knowledge.Switch{whole, on, other, other}, to, off(), off(whole, other))
	wantOff("main", "acme/widgets", off(whole, other))
	wantOff("main", "acme/gadgets", off())
	wantOff("lab", "acme/widgets", off())

	// Only the switches shown are replaced, also when more are given. The one
	// of a tool that is not shown now stays.
	set("ACME/WIDGETS", []knowledge.Switch{whole, search}, off(search, knowledge.Switch{Source: b, Tool: "not shown"}),
		off(whole, other), off(search, other))
	set("acme/widgets", []knowledge.Switch{whole, read}, off(read), off(search, other), off(search, read, other))
	set("acme/widgets", []knowledge.Switch{whole, read}, nil, off(search, read, other), off(search, other))
	wantOff("main", "acme/widgets", off(search, other))

	// A source that was removed meanwhile is left out.
	gone := knowledge.Switch{Source: "no-such-source"}
	set("acme/widgets", []knowledge.Switch{whole, gone}, off(whole, gone), off(search, other), off(whole, search, other))

	// Saves of one repository run one after the other: each one finds what the
	// one before it left, so they make one chain from the state they met.
	const saves = 8
	shown := make([]knowledge.Switch, saves)
	for i := range shown {
		shown[i] = knowledge.Switch{Source: a, Tool: fmt.Sprintf("tool%d", i)}
	}
	var before, after [saves]knowledge.Off
	var errs [saves]error
	var wg sync.WaitGroup
	for i := range saves {
		wg.Add(1)
		go func() {
			defer wg.Done()
			before[i], after[i], errs[i] = s.SetKnowledgeOff(ctx, "main", "acme/busy", shown, off(shown[i]))
		}()
	}
	wg.Wait()
	seen := off() // what some save found, by its one switch
	starts := 0
	for i := range saves {
		if errs[i] != nil || !maps.Equal(after[i], off(shown[i])) || len(before[i]) > 1 {
			t.Fatalf("save %d = %v, %v, %v", i, before[i], after[i], errs[i])
		}
		if len(before[i]) == 0 {
			starts++
		}
		maps.Copy(seen, before[i])
	}
	last, err := s.KnowledgeOff(ctx, "main", "acme/busy")
	if err != nil || starts != 1 || len(seen) != saves-1 || len(last) != 1 {
		t.Fatalf("%d saves found no switch, %d switches were found, last %v, %v", starts, len(seen), last, err)
	}
	for sw := range last {
		if seen[sw] {
			t.Errorf("the switch left, %v, was also replaced", sw)
		}
	}
}

func TestKnowledgeRemovals(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	team := newTeam(t, s, "Payments")
	own := newKnowledgeSource(t, s, knowledgeSource(team, "Team docs", t0))
	k := knowledgeSource(0, "Global docs", t0)
	k.Teams = []int64{team}
	global := newKnowledgeSource(t, s, k)
	k = knowledgeSource(0, "Wiki", t0)
	k.Teams = []int64{team}
	wiki := newKnowledgeSource(t, s, k)

	for _, repo := range [][2]string{{"main", "acme/widgets"}, {"main", "acme/gadgets"}, {"lab", "acme/widgets"}, {"lab", "acme/other"}} {
		if _, _, err := s.SetKnowledgeOff(ctx, repo[0], repo[1], []knowledge.Switch{{Source: own}, {Source: global}, {Source: wiki}},
			knowledge.Off{{Source: own}: true, {Source: global}: true}); err != nil {
			t.Fatal(err)
		}
	}
	switches := func(instance, project string) int {
		t.Helper()
		off, err := s.KnowledgeOff(ctx, instance, project)
		if err != nil {
			t.Fatal(err)
		}
		return len(off)
	}

	if err := s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/widgets"}); err != nil {
		t.Fatal(err)
	}
	if found, err := s.RemoveDashboardRepo(ctx, "main", "ACME/Widgets"); err != nil || !found {
		t.Fatalf("RemoveDashboardRepo = %v, %v", found, err)
	}
	if got := switches("main", "acme/widgets"); got != 0 {
		t.Errorf("the removed repository has %d switches, want 0", got)
	}
	if got := switches("main", "acme/gadgets"); got != 2 {
		t.Errorf("another repository has %d switches, want 2", got)
	}

	if err := s.DeleteInstanceData(ctx, "lab"); err != nil {
		t.Fatal(err)
	}
	if got := switches("lab", "acme/widgets") + switches("lab", "acme/other"); got != 0 {
		t.Errorf("the removed instance has %d switches, want 0", got)
	}
	if got := switches("main", "acme/gadgets"); got != 2 {
		t.Errorf("another instance has %d switches, want 2", got)
	}

	// A removed source takes its switches, and a run's row keeps its name.
	run := enqueue(t, s, mr1, "a1")
	row := knowledge.Row{Link: "https://docs.example.com/d/1", SourceID: global, Source: "Global docs",
		Tool: "read_doc", Name: "1", Result: knowledge.ResultRead, Chars: 10, ReadAt: t0}
	if err := s.SetRunKnowledge(ctx, run, []knowledge.Row{row}, "", nil); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.DeleteKnowledgeSource(ctx, global); err != nil || !ok {
		t.Fatalf("DeleteKnowledgeSource = %v, %v", ok, err)
	}
	row.SourceID = ""
	wantRunKnowledge(t, s, run, []knowledge.Row{row}, "")
	if off, err := s.KnowledgeOff(ctx, "main", "acme/gadgets"); err != nil || !reflect.DeepEqual(off, knowledge.Off{{Source: own}: true}) {
		t.Errorf("switches after the source went = %v, %v; want only those of the team's source", off, err)
	}

	// A removed team takes its sources, and leaves the global ones.
	if ok, err := s.DeleteTeam(ctx, team, nil); err != nil || !ok {
		t.Fatalf("DeleteTeam = %v, %v", ok, err)
	}
	if _, found, err := s.KnowledgeSource(ctx, own); err != nil || found {
		t.Errorf("the removed team's source = %v, %v; want gone", found, err)
	}
	if got := knowledgeSourceByID(t, s, wiki); len(got.Teams) != 0 {
		t.Errorf("the global source's teams = %v, want none", got.Teams)
	}
	if got := switches("main", "acme/gadgets"); got != 0 {
		t.Errorf("%d switches of the removed team's source are left", got)
	}
}

func TestSetRunKnowledge(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	source := newKnowledgeSource(t, s, knowledgeSource(0, "Docs", t0))
	run := enqueue(t, s, mr1, "a1")
	wantRunKnowledge(t, s, run, nil, "")

	at := time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC) // Postgres keeps microseconds
	first := []knowledge.Row{
		{Link: "https://docs.example.com/d/1", SourceID: source, Source: "Docs", Tool: "read_doc", Name: "1",
			Result: knowledge.ResultRead, Chars: 42, ReadAt: at},
		{Link: "https://other.example.com/x", Result: knowledge.ResultIgnored},
		{Link: "https://docs.example.com/d/2", SourceID: source, Source: "Docs", Tool: "read_doc", Name: "2",
			Result: knowledge.ResultOverLimit},
	}
	if err := s.SetRunKnowledge(ctx, run, first, "a note", nil); err != nil {
		t.Fatal(err)
	}
	wantRunKnowledge(t, s, run, first, "a note")

	second := []knowledge.Row{{Link: "https://docs.example.com/d/3", SourceID: source, Source: "Docs", Tool: "read_doc",
		Name: "3", Result: knowledge.ResultFailed, Reason: "the server said: no such doc", ReadAt: at.Add(time.Second)}}
	if err := s.SetRunKnowledge(ctx, run, second, "", nil); err != nil {
		t.Fatal(err)
	}
	wantRunKnowledge(t, s, run, second, "")

	// A row with no result is a mistake, and nothing changes.
	if err := s.SetRunKnowledge(ctx, run, []knowledge.Row{{Link: "https://docs.example.com/d/4"}}, "lost", nil); err == nil {
		t.Error("a row with no result was stored")
	}
	wantRunKnowledge(t, s, run, second, "")

	const note = "Knowledge base needs pergent v0.17.0 or newer"
	if err := s.SetRunKnowledge(ctx, run, nil, note, nil); err != nil {
		t.Fatal(err)
	}
	wantRunKnowledge(t, s, run, nil, note)

	if ok, err := s.DeleteKnowledgeSource(ctx, source); err != nil || !ok {
		t.Fatalf("DeleteKnowledgeSource = %v, %v", ok, err)
	}
	if err := s.SetRunKnowledge(ctx, run, first[:1], "", nil); err != nil {
		t.Fatalf("a row of a removed source: %v", err)
	}
	gone := first[0]
	gone.SourceID = ""
	wantRunKnowledge(t, s, run, []knowledge.Row{gone}, "")

	for _, id := range []string{"00000000-0000-0000-0000-000000000000", "not-a-run"} {
		if err := s.SetRunKnowledge(ctx, id, second, "", nil); err == nil {
			t.Errorf("SetRunKnowledge(%s) of no run = nil; want an error", id)
		}
		if rows, note, err := s.RunKnowledge(ctx, id); err != nil || len(rows) != 0 || note != "" {
			t.Errorf("RunKnowledge(%s) = %v, %q, %v; want nothing", id, rows, note, err)
		}
	}
}

// A claim says which runs have something recorded, rows or a note, so that only
// those are cleared. A run that was cleared, and one that has nothing, do not.
func TestClaimQueuedKnowledge(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	rows, note, none := enqueue(t, s, mr1, "a1"), enqueue(t, s, mr2, "b1"), enqueue(t, s, mr3, "c1")
	read := []knowledge.Row{{Link: "https://docs.example.com/d/1", Result: knowledge.ResultRead}}
	if err := s.SetRunKnowledge(ctx, rows, read, "", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRunKnowledge(ctx, note, nil, "a note", nil); err != nil {
		t.Fatal(err)
	}
	claimAt := time.Now().Add(time.Hour)
	want := func(want map[string]bool) {
		t.Helper()
		runs, err := s.ClaimQueued(ctx, 10, claimAt)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, r := range runs {
			got[r.ID] = r.KnowledgeRecorded
			if r.State != Running || r.ProjectPath != "acme/widgets" {
				t.Errorf("claimed run = %+v", r)
			}
		}
		if !maps.Equal(got, want) {
			t.Errorf("claimed with something recorded: %v, want %v", got, want)
		}
	}
	want(map[string]bool{rows: true, note: true, none: false})

	for _, id := range []string{rows, note} {
		if err := s.SetRunKnowledge(ctx, id, nil, "", nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{rows, note, none} {
		if err := s.Postpone(ctx, id, claimAt); err != nil {
			t.Fatal(err)
		}
	}
	want(map[string]bool{rows: false, note: false, none: false})
}

func TestDropRunKnowledge(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	run := enqueue(t, s, mr1, "a1")
	other := enqueue(t, s, mr2, "b1")
	var rows []knowledge.Row
	for _, r := range []knowledge.Result{knowledge.ResultRead, knowledge.ResultFailed, knowledge.ResultOff,
		knowledge.ResultOverLimit, knowledge.ResultIgnored, knowledge.ResultRead} {
		rows = append(rows, knowledge.Row{Link: "https://docs.example.com/d/" + string(r), Result: r, Chars: 7})
	}
	for _, id := range []string{run, other} {
		if err := s.SetRunKnowledge(ctx, id, rows, "a note", nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DropRunKnowledge(ctx, run); err != nil {
		t.Fatal(err)
	}
	dropped := slices.Clone(rows)
	dropped[0].Result, dropped[5].Result = knowledge.ResultDropped, knowledge.ResultDropped
	wantRunKnowledge(t, s, run, dropped, "a note")
	wantRunKnowledge(t, s, other, rows, "a note")
}

func TestKnowledgeHealth(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a := newKnowledgeSource(t, s, knowledgeSource(0, "A", t0))
	b := newKnowledgeSource(t, s, knowledgeSource(0, "B", t0))
	c := newKnowledgeSource(t, s, knowledgeSource(0, "C", t0))
	row := func(source string, result knowledge.Result, at time.Time, reason string) knowledge.Row {
		return knowledge.Row{Link: "https://docs.example.com/d/1", SourceID: source, Result: result, ReadAt: at, Reason: reason}
	}
	since := t0
	// The newest failure is stored first, so the order of the rows does not
	// pick it.
	for _, run := range []struct {
		mr   MRKey
		head string
		rows []knowledge.Row
	}{
		{mr1, "a1", []knowledge.Row{
			row(a, knowledge.ResultFailed, t0.Add(3*time.Minute), "newest"),
			row(a, knowledge.ResultRead, t0.Add(-time.Second), ""),
			row(a, knowledge.ResultRead, t0, ""),
			row(a, knowledge.ResultDropped, t0.Add(time.Minute), ""),
			row(a, knowledge.ResultFailed, time.Time{}, "never sent"),
			row(a, knowledge.ResultOff, time.Time{}, ""),
			row(b, knowledge.ResultRead, t0.Add(-time.Hour), ""),
		}},
		{mr2, "b1", []knowledge.Row{
			row(a, knowledge.ResultFailed, t0.Add(2*time.Minute), "older"),
			row(a, knowledge.ResultFailed, t0.Add(-time.Hour), "before the time"),
			row(c, knowledge.ResultRead, t0.Add(time.Minute), ""),
		}},
	} {
		if err := s.SetRunKnowledge(ctx, enqueue(t, s, run.mr, run.head), run.rows, "", nil); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.KnowledgeHealth(ctx, []string{a, b}, since)
	want := map[string]KnowledgeHealth{a: {Read: 2, Failed: 2, LastError: "newest"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("KnowledgeHealth = %+v, %v; want %+v", got, err, want)
	}
	got, err = s.KnowledgeHealth(ctx, []string{c}, since)
	want = map[string]KnowledgeHealth{c: {Read: 1}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("a source with no failure = %+v, %v; want %+v", got, err, want)
	}
	if got, err := s.KnowledgeHealth(ctx, nil, since); err != nil || len(got) != 0 {
		t.Errorf("KnowledgeHealth of no source = %+v, %v", got, err)
	}

	// A later attempt and a backup model store the rows of one read again: it
	// counts once, also when one of the runs dropped the doc. Another link read
	// at the same time counts on its own, and so does the same link read again
	// at another time.
	d := newKnowledgeSource(t, s, knowledgeSource(0, "D", t0))
	linked := func(n string, result knowledge.Result, after time.Duration, reason string) knowledge.Row {
		r := row(d, result, t0.Add(after), reason)
		r.Link = "https://docs.example.com/d/" + n
		return r
	}
	first := []knowledge.Row{
		linked("1", knowledge.ResultRead, time.Minute, ""),
		linked("2", knowledge.ResultRead, time.Minute, ""),
		linked("3", knowledge.ResultFailed, time.Minute, "no such doc"),
	}
	again := []knowledge.Row{
		linked("1", knowledge.ResultRead, 5*time.Minute, ""),
		linked("3", knowledge.ResultFailed, 5*time.Minute, "gone"),
	}
	for i, rows := range [][]knowledge.Row{first, first, again} {
		id := enqueue(t, s, MRKey{Instance: mr1.Instance, ProjectID: 7, IID: int64(10 + i)}, "d1")
		if err := s.SetRunKnowledge(ctx, id, rows, "", nil); err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			if err := s.DropRunKnowledge(ctx, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	got, err = s.KnowledgeHealth(ctx, []string{d}, since)
	want = map[string]KnowledgeHealth{d: {Read: 3, Failed: 2, LastError: "gone"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("rows stored again = %+v, %v; want %+v", got, err, want)
	}
}

// A run that waits for docs, or for its reviewers, still needs them.
func TestEndedRuns(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	const gone = "11111111-1111-1111-1111-111111111111"
	ids, want := []string{gone}, []string{gone}
	for i, c := range []struct {
		state RunState
		ended bool
	}{{Queued, false}, {Running, false}, {Waiting, false}, {Superseded, true}, {Skipped, true}, {Published, true}} {
		id := enqueue(t, s, MRKey{Instance: mr1.Instance, ProjectID: 7, IID: int64(i + 1)}, "h1")
		setRun(t, s, id, `state = $2`, string(c.state))
		ids = append(ids, id)
		if c.ended {
			want = append(want, id)
		}
	}
	got, err := s.EndedRuns(ctx, ids)
	slices.Sort(got)
	slices.Sort(want)
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("EndedRuns = %q, %v; want %q", got, err, want)
	}
}

func TestReleaseKnowledgeWait(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	mr := func(iid int64) MRKey { return MRKey{Instance: mr1.Instance, ProjectID: 7, IID: iid} }
	now := t0.Add(time.Minute)
	later := now.Add(125 * time.Second)
	// The multi reviews first: multiRun claims every queued run.
	root := multiRun(t, s, mr(10), "m1", multiSplit(3, nil))
	otherRoot := multiRun(t, s, mr(11), "m2", multiSplit(2, nil))

	waiting := func(iid int64, state RunState, notBefore time.Time) string {
		t.Helper()
		id := enqueue(t, s, mr(iid), "h1")
		setRun(t, s, id, `state = $2, not_before = $3`, string(state), notBefore)
		return id
	}
	queued := waiting(1, Queued, later)
	early := waiting(2, Queued, t0)
	running := waiting(3, Running, later)
	other := waiting(4, Queued, later)

	due := reviewerOf(t, s, root, 1).ID
	dueBefore := reviewerOf(t, s, root, 2).ID
	claimed := reviewerOf(t, s, root, 3).ID
	others := reviewerOf(t, s, otherRoot, 1).ID
	for id, at := range map[string]time.Time{due: later, dueBefore: t0, claimed: later, others: later} {
		if err := s.PostponeReviewMember(ctx, id, at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.pool.Exec(ctx, `UPDATE review_members SET state = 'running' WHERE id = $1::uuid`, claimed); err != nil {
		t.Fatal(err)
	}

	if err := s.ReleaseKnowledgeWait(ctx, []string{queued, early, running, root}, now); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what, id string
		want     time.Time
	}{
		{"a queued run", queued, now},
		{"a run that is due already", early, t0},
		{"a running run", running, later},
		{"a run that is not named", other, later},
	} {
		if got := getRun(t, s, c.id).NotBefore; !got.Equal(c.want) {
			t.Errorf("%s: not before %v, want %v", c.what, got, c.want)
		}
	}
	for _, c := range []struct {
		what, root string
		reviewer   int
		want       time.Time
	}{
		{"a queued reviewer", root, 1, now},
		{"a reviewer that is due already", root, 2, t0},
		{"a running reviewer", root, 3, later},
		{"a reviewer of a run that is not named", otherRoot, 1, later},
	} {
		if got := reviewerOf(t, s, c.root, c.reviewer).NotBefore; !got.Equal(c.want) {
			t.Errorf("%s: not before %v, want %v", c.what, got, c.want)
		}
	}
	if err := s.ReleaseKnowledgeWait(ctx, nil, now); err != nil {
		t.Errorf("ReleaseKnowledgeWait of no run = %v", err)
	}
}
