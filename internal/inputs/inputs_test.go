package inputs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/gopaytech/pergent.sh/internal/gitlab"
)

// fakeSource serves files from a map of path → content; every ref is accepted
// except that the last ref seen is recorded.
type fakeSource struct {
	files   map[string]string
	refs    map[string]bool
	listErr error
}

func (f *fakeSource) GetFile(_ context.Context, _ int64, p, ref string) ([]byte, bool, error) {
	if f.refs == nil {
		f.refs = map[string]bool{}
	}
	f.refs[ref] = true
	c, ok := f.files[p]
	if !ok {
		return nil, false, nil
	}
	return []byte(c), true, nil
}

func (f *fakeSource) ListTree(_ context.Context, _ int64, dir, ref string) ([]gitlab.TreeEntry, error) {
	if f.refs == nil {
		f.refs = map[string]bool{}
	}
	f.refs[ref] = true
	if f.listErr != nil {
		return nil, f.listErr
	}
	seen := map[string]gitlab.TreeEntry{}
	for p := range f.files {
		if !strings.HasPrefix(p, dir+"/") {
			continue
		}
		rest := strings.TrimPrefix(p, dir+"/")
		first, _, nested := strings.Cut(rest, "/")
		e := gitlab.TreeEntry{Name: first, Path: dir + "/" + first, Type: "blob"}
		if nested {
			e.Type = "tree"
		}
		seen[first] = e
	}
	var out []gitlab.TreeEntry
	for _, e := range seen {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func names(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestSkillNameRejectsSlash(t *testing.T) {
	for _, n := range []string{"a/b", "../x", "", ".hidden", "-x", "a b"} {
		content := []byte("---\nname: \"" + n + "\"\n---\nbody")
		if n == "" {
			content = []byte("body")
		}
		if _, err := SkillName(content, n); err == nil {
			t.Errorf("SkillName(%q) accepted", n)
		}
	}
	if got, err := SkillName([]byte("---\nname: ok.name_1-x\n---\nbody"), "fallback"); err != nil || got != "ok.name_1-x" {
		t.Errorf("got %q, %v", got, err)
	}
	if got, err := SkillName([]byte("no frontmatter"), "fallback"); err != nil || got != "fallback" {
		t.Errorf("got %q, %v", got, err)
	}
	if _, err := SkillName([]byte("---\nname: [unclosed\n---\nbody"), "fallback"); err == nil {
		t.Error("bad yaml accepted")
	}
}

func TestInstructionsCombined(t *testing.T) {
	src := &fakeSource{files: map[string]string{
		"AGENTS.md":                "agents text",
		"CLAUDE.md":                "claude text",
		".pergent/instructions.md": "team text",
	}}
	in, err := ResolveSkills(context.Background(), src, libEntries(), nil, 7, "sha1", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "# Project instructions (AGENTS.md)\n\nagents text\n\n# Team review instructions (.pergent/instructions.md)\n\nteam text\n"
	if string(in.Instructions) != want {
		t.Errorf("instructions = %q", in.Instructions)
	}
}

func TestInstructionsClaudeFallback(t *testing.T) {
	src := &fakeSource{files: map[string]string{"CLAUDE.md": "claude text"}}
	in, err := ResolveSkills(context.Background(), src, libEntries(), nil, 7, "sha1", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "# Project instructions (CLAUDE.md)\n\nclaude text\n"
	if string(in.Instructions) != want {
		t.Errorf("instructions = %q", in.Instructions)
	}
}

func TestTeamInstructionsOnly(t *testing.T) {
	src := &fakeSource{files: map[string]string{".pergent/instructions.md": "team text"}}
	in, err := ResolveSkills(context.Background(), src, libEntries(), nil, 7, "sha1", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "\n# Team review instructions (.pergent/instructions.md)\n\nteam text\n"
	if string(in.Instructions) != want {
		t.Errorf("instructions = %q", in.Instructions)
	}
}

func TestNoInstructionsIsNil(t *testing.T) {
	in, err := ResolveSkills(context.Background(), &fakeSource{}, libEntries(), nil, 7, "sha1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if in.Instructions != nil {
		t.Errorf("instructions = %q", in.Instructions)
	}
	if in.Previous != nil {
		t.Errorf("previous = %q", in.Previous)
	}
}

func TestResolveStoresPrevious(t *testing.T) {
	in, err := ResolveSkills(context.Background(), &fakeSource{}, libEntries(), nil, 7, "sha1", []byte(`{"a":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(in.Previous) != `{"a":1}` {
		t.Errorf("previous = %q", in.Previous)
	}
}

func TestSize(t *testing.T) {
	in := &Inputs{
		Skills:       map[string][]byte{"a": []byte("123"), "b": []byte("45")},
		Instructions: []byte("678"),
		Previous:     []byte("90"),
		Carried:      []byte("1234"),
		Dismissals:   []byte("abc"),
	}
	if in.Size() != 17 {
		t.Errorf("size = %d", in.Size())
	}
}

func TestFitDropsPreviousFirst(t *testing.T) {
	in := &Inputs{Skills: map[string][]byte{"a": make([]byte, 60)}, Previous: make([]byte, 60)}
	if err := in.Fit(100); err != nil {
		t.Fatal(err)
	}
	if in.Previous != nil {
		t.Error("previous kept")
	}
	if len(in.Skills["a"]) != 60 {
		t.Error("skills changed")
	}

	in = &Inputs{Skills: map[string][]byte{"a": make([]byte, 40)}, Previous: make([]byte, 60)}
	if err := in.Fit(100); err != nil || in.Previous == nil {
		t.Errorf("fit within limit dropped previous: %v", err)
	}
}

// The carried files go with the previous result, which makes the review a
// full one.
func TestFitDropsCarriedWithPrevious(t *testing.T) {
	in := &Inputs{Skills: map[string][]byte{"a": make([]byte, 40)}, Previous: make([]byte, 40), Carried: make([]byte, 40)}
	if err := in.Fit(100); err != nil {
		t.Fatal(err)
	}
	if in.Previous != nil || in.Carried != nil {
		t.Errorf("previous %d bytes, carried %d bytes kept", len(in.Previous), len(in.Carried))
	}

	in = &Inputs{Skills: map[string][]byte{"a": make([]byte, 40)}, Previous: make([]byte, 20), Carried: make([]byte, 20)}
	if err := in.Fit(100); err != nil || in.Previous == nil || in.Carried == nil {
		t.Errorf("fit within limit dropped inputs: %v", err)
	}
}

func TestSizeCountsDismissals(t *testing.T) {
	in := &Inputs{Skills: map[string][]byte{"a": make([]byte, 10)}, Dismissals: make([]byte, 7)}
	if in.Size() != 17 {
		t.Errorf("size = %d, want 17", in.Size())
	}
}

// The dismissals go before the previous result: dropping them is enough when
// it can be, so a long list never turns an incremental review into a full one.
func TestFitDropsDismissalsFirst(t *testing.T) {
	in := &Inputs{
		Skills: map[string][]byte{"a": make([]byte, 40)}, Previous: make([]byte, 20), Carried: make([]byte, 20),
		Dismissals: make([]byte, 40),
	}
	if err := in.Fit(100); err != nil {
		t.Fatal(err)
	}
	if in.Dismissals != nil {
		t.Error("dismissals kept")
	}
	if in.Previous == nil || in.Carried == nil {
		t.Errorf("previous %d bytes, carried %d bytes; want both kept", len(in.Previous), len(in.Carried))
	}
}

func TestSizeCountsCIResults(t *testing.T) {
	in := &Inputs{Skills: map[string][]byte{"a": make([]byte, 10)}, CIResults: make([]byte, 7)}
	if in.Size() != 17 {
		t.Errorf("size = %d, want 17", in.Size())
	}
}

// The CI results go before the dismissals: they are the largest input and the
// least needed to keep the review incremental.
func TestFitDropsCIResultsFirst(t *testing.T) {
	in := &Inputs{
		Skills: map[string][]byte{"a": make([]byte, 40)}, Previous: make([]byte, 20), Carried: make([]byte, 20),
		Dismissals: make([]byte, 20), CIResults: make([]byte, 40),
	}
	if err := in.Fit(100); err != nil {
		t.Fatal(err)
	}
	if in.CIResults != nil {
		t.Error("ci results kept")
	}
	if in.Dismissals == nil || in.Previous == nil || in.Carried == nil {
		t.Errorf("dismissals %d, previous %d, carried %d bytes; want all kept",
			len(in.Dismissals), len(in.Previous), len(in.Carried))
	}
}

func TestFitDropsCIResultsThenDismissals(t *testing.T) {
	in := &Inputs{
		Skills: map[string][]byte{"a": make([]byte, 40)}, Previous: make([]byte, 20), Carried: make([]byte, 20),
		Dismissals: make([]byte, 40), CIResults: make([]byte, 40),
	}
	if err := in.Fit(100); err != nil {
		t.Fatal(err)
	}
	if in.CIResults != nil || in.Dismissals != nil {
		t.Errorf("ci results %d, dismissals %d bytes kept", len(in.CIResults), len(in.Dismissals))
	}
	if in.Previous == nil || in.Carried == nil {
		t.Errorf("previous %d, carried %d bytes; want both kept", len(in.Previous), len(in.Carried))
	}
}

func TestFitDropsDismissalsThenPrevious(t *testing.T) {
	in := &Inputs{
		Skills: map[string][]byte{"a": make([]byte, 40)}, Previous: make([]byte, 40), Carried: make([]byte, 40),
		Dismissals: make([]byte, 40),
	}
	if err := in.Fit(100); err != nil {
		t.Fatal(err)
	}
	if in.Dismissals != nil || in.Previous != nil || in.Carried != nil {
		t.Errorf("dismissals %d, previous %d, carried %d bytes kept", len(in.Dismissals), len(in.Previous), len(in.Carried))
	}
}

func TestFitTooLarge(t *testing.T) {
	in := &Inputs{Skills: map[string][]byte{"a": make([]byte, 150)}, Previous: make([]byte, 10)}
	err := in.Fit(100)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v", err)
	}
}

func TestOnly(t *testing.T) {
	in := &Inputs{
		Skills:       map[string][]byte{"a": []byte("A"), "b": []byte("B"), "c": []byte("C")},
		Sources:      map[string]string{"a": SourceLibrary, "b": SourceRepo, "c": SourceLibrary},
		Overridden:   []string{"b", "c"},
		Versions:     map[string]int{"a": 2, "c": 7},
		Instructions: []byte("rules"), Previous: []byte("prev"),
	}

	got := in.Only([]string{"b", "gone", "a"})

	if len(got.Skills) != 2 || string(got.Skills["a"]) != "A" || string(got.Skills["b"]) != "B" {
		t.Errorf("skills = %v", got.Skills)
	}
	if len(got.Sources) != 2 || got.Sources["b"] != SourceRepo {
		t.Errorf("sources = %v", got.Sources)
	}
	if len(got.Overridden) != 1 || got.Overridden[0] != "b" {
		t.Errorf("overridden = %v", got.Overridden)
	}
	if fmt.Sprint(got.Versions) != fmt.Sprint(map[string]int{"a": 2}) {
		t.Errorf("versions = %v, want only a", got.Versions)
	}
	if len(in.Versions) != 2 {
		t.Error("Only changed the original versions")
	}
	if string(got.Instructions) != "rules" || string(got.Previous) != "prev" {
		t.Errorf("instructions %q, previous %q", got.Instructions, got.Previous)
	}
	if len(in.Skills) != 3 {
		t.Error("Only changed the original")
	}
	if none := in.Only([]string{"gone"}); len(none.Skills) != 0 {
		t.Errorf("skills = %v, want none", none.Skills)
	}
}

func libEntries() map[string]LibraryEntry {
	return map[string]LibraryEntry{
		"code-review": {Content: []byte("# library review"), Version: 3},
		"lint":        {Content: []byte("# library lint"), Version: 5},
	}
}

func TestPrecedenceAcrossFolders(t *testing.T) {
	src := &fakeSource{files: map[string]string{
		".pergent/skills/lint.md": "# pergent",
		".agents/skills/lint.md":  "# agents",
		".claude/skills/lint.md":  "# claude",
		".github/skills/lint.md":  "# github",
	}}
	in, err := ResolveSkills(context.Background(), src, libEntries(), []string{"lint"}, 7, "sha1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if in.Sources["lint"] != ".pergent/skills" || string(in.Skills["lint"]) != "# pergent" {
		t.Errorf("lint = %q from %q", in.Skills["lint"], in.Sources["lint"])
	}
	if !equal(in.Overridden, []string{"lint"}) {
		t.Errorf("overridden = %v", in.Overridden)
	}

	// Without .pergent/skills the order continues: agents, claude, github, library.
	order := []struct{ drop, want string }{
		{".pergent/skills/lint.md", ".agents/skills"},
		{".agents/skills/lint.md", ".claude/skills"},
		{".claude/skills/lint.md", ".github/skills"},
		{".github/skills/lint.md", SourceLibrary},
	}
	for _, step := range order {
		delete(src.files, step.drop)
		in, err := ResolveSkills(context.Background(), src, libEntries(), []string{"lint"}, 7, "sha1", nil)
		if step.want == SourceLibrary {
			// turned on, but found nowhere in the repository
			var nf *NotFoundError
			if !errors.As(err, &nf) {
				t.Fatalf("err = %v, want NotFoundError", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if in.Sources["lint"] != step.want {
			t.Errorf("after dropping %s: source %q, want %q", step.drop, in.Sources["lint"], step.want)
		}
	}
}

func TestDetectedOnlyWhenOn(t *testing.T) {
	files := map[string]string{".claude/skills/a.md": "# detected a"}
	in, err := ResolveSkills(context.Background(), &fakeSource{files: files}, libEntries(), nil, 7, "sha1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := in.Skills["a"]; ok {
		t.Errorf("off skill ran: %v", names(in.Skills))
	}

	in, err = ResolveSkills(context.Background(), &fakeSource{files: files}, libEntries(), []string{"a"}, 7, "sha1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if in.Sources["a"] != ".claude/skills" || string(in.Skills["a"]) != "# detected a" {
		t.Errorf("a = %q from %q", in.Skills["a"], in.Sources["a"])
	}
	if len(in.Overridden) != 0 {
		t.Errorf("overridden = %v", in.Overridden)
	}
}

func TestOffMalformedDetectedSkillIgnored(t *testing.T) {
	src := &fakeSource{files: map[string]string{
		".agents/skills/bad.md":          "---\nname: [unclosed\n---\nx",
		".claude/skills/toolarge.md":     strings.Repeat("a", MaxSkillBytes+1),
		".github/skills/nofile/other.md": "# x",
	}}
	in, err := ResolveSkills(context.Background(), src, libEntries(), nil, 7, "sha1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(in.Skills); !equal(got, []string{"code-review", "lint"}) {
		t.Errorf("skills = %v", got)
	}
}

func TestOnMalformedDetectedSkillFails(t *testing.T) {
	src := &fakeSource{files: map[string]string{".agents/skills/bad.md": "---\nname: [unclosed\n---\nx"}}
	_, err := ResolveSkills(context.Background(), src, libEntries(), []string{"bad"}, 7, "sha1", nil)
	if err == nil || !strings.Contains(err.Error(), ".agents/skills/bad.md") {
		t.Fatalf("err = %v", err)
	}
	var nf *NotFoundError
	if errors.As(err, &nf) {
		t.Fatalf("a malformed skill is not a missing one: %v", err)
	}
}

func TestOnDetectedSkillMissing(t *testing.T) {
	src := &fakeSource{files: map[string]string{".claude/skills/other.md": "# other"}}
	_, err := ResolveSkills(context.Background(), src, libEntries(), []string{"x"}, 7, "sha1", nil)
	var nf *NotFoundError
	if !errors.As(err, &nf) || nf.Name != "x" {
		t.Fatalf("err = %v, want NotFoundError for x", err)
	}
	if want := `skill "x" is turned on but not found in the repository`; err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
	// A library skill of that name does not satisfy it.
	_, err = ResolveSkills(context.Background(), &fakeSource{}, libEntries(), []string{"lint"}, 7, "sha1", nil)
	if !errors.As(err, &nf) {
		t.Fatalf("err = %v, want NotFoundError", err)
	}
}

func TestPergentFolderProblemIsFatal(t *testing.T) {
	for label, files := range map[string]map[string]string{
		"bad yaml":         {".pergent/skills/x.md": "---\nname: [unclosed\n---\nx"},
		"bad name":         {".pergent/skills/x.md": "---\nname: a/b\n---\nx"},
		"too large":        {".pergent/skills/x.md": strings.Repeat("a", MaxSkillBytes+1)},
		"folder no skill":  {".pergent/skills/foo/other.md": "# x"},
		"paths not a list": {".pergent/skills/x.md": "---\npaths: x\n---\nx"},
		"paths directory":  {".pergent/skills/x.md": "---\npaths: [\"api/\"]\n---\nx"},
		"exclude bad glob": {".pergent/skills/x.md": "---\nexclude: [\"a/[x\"]\n---\nx"},
		"duplicate":        {".pergent/skills/a.md": "# a", ".pergent/skills/b/SKILL.md": "---\nname: a\n---\nb"},
	} {
		t.Run(label, func(t *testing.T) {
			_, err := ResolveSkills(context.Background(), &fakeSource{files: files}, libEntries(), nil, 7, "sha1", nil)
			if err == nil || !strings.Contains(err.Error(), ".pergent/skills/") {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestOffDetectedReplacesNothing(t *testing.T) {
	src := &fakeSource{files: map[string]string{".agents/skills/lint.md": "# repo lint"}}
	in, err := ResolveSkills(context.Background(), src, libEntries(), nil, 7, "sha1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(in.Skills["lint"]) != "# library lint" || in.Sources["lint"] != SourceLibrary || len(in.Overridden) != 0 {
		t.Errorf("lint = %q from %q, overridden %v", in.Skills["lint"], in.Sources["lint"], in.Overridden)
	}
}

func TestVersionsOnlyLibrary(t *testing.T) {
	src := &fakeSource{files: map[string]string{
		".pergent/skills/code-review.md": "# repo review",
		".claude/skills/extra.md":        "# extra",
	}}
	in, err := ResolveSkills(context.Background(), src, libEntries(), []string{"extra"}, 7, "sha1", []byte("prev"))
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(in.Versions) != fmt.Sprint(map[string]int{"lint": 5}) {
		t.Errorf("versions = %v", in.Versions)
	}
	want := map[string]string{"code-review": ".pergent/skills", "lint": SourceLibrary, "extra": ".claude/skills"}
	if fmt.Sprint(in.Sources) != fmt.Sprint(want) {
		t.Errorf("sources = %v, want %v", in.Sources, want)
	}
	if string(in.Previous) != "prev" {
		t.Errorf("previous = %q", in.Previous)
	}
}

func TestResolveSkillsInstructionsAndRef(t *testing.T) {
	src := &fakeSource{files: map[string]string{
		"AGENTS.md":                "agents text",
		".pergent/instructions.md": "team text",
	}}
	in, err := ResolveSkills(context.Background(), src, libEntries(), nil, 7, "sha1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(in.Instructions), "agents text") || !strings.Contains(string(in.Instructions), "team text") {
		t.Errorf("instructions = %q", in.Instructions)
	}
	if len(src.refs) != 1 || !src.refs["sha1"] {
		t.Errorf("refs = %v", src.refs)
	}
}

func TestResolveSkillsSourceError(t *testing.T) {
	_, err := ResolveSkills(context.Background(), &fakeSource{listErr: errors.New("boom")}, libEntries(), nil, 7, "sha1", nil)
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v", err)
	}
}

func TestSkillScope(t *testing.T) {
	paths, exclude, err := SkillScope([]byte("---\nname: go\npaths: [\"*.go\", \"cmd/**\"]\nexclude: [\"*_test.go\"]\n---\nbody"))
	if err != nil || !equal(paths, []string{"*.go", "cmd/**"}) || !equal(exclude, []string{"*_test.go"}) {
		t.Errorf("got %q, %q, %v", paths, exclude, err)
	}
	paths, exclude, err = SkillScope([]byte("no frontmatter"))
	if err != nil || paths != nil || exclude != nil {
		t.Errorf("no frontmatter: got %q, %q, %v", paths, exclude, err)
	}
	if _, _, err := SkillScope([]byte("---\npaths: \"*.go\"\n---\nbody")); err == nil || !strings.Contains(err.Error(), "paths") {
		t.Errorf("paths as a string: err = %v", err)
	}
}

func TestLoadInstructions(t *testing.T) {
	src := &fakeSource{files: map[string]string{
		"AGENTS.md":                "agents text",
		".pergent/instructions.md": "team text",
	}}
	got, err := LoadInstructions(context.Background(), src, 7, "sha1")
	want := "# Project instructions (AGENTS.md)\n\nagents text\n\n# Team review instructions (.pergent/instructions.md)\n\nteam text\n"
	if err != nil || string(got) != want {
		t.Errorf("got %q, %v", got, err)
	}
}

// wantQuietLine is the sentence a quiet review adds to its instructions, copied
// here word for word so a change to the constant fails a test.
const wantQuietLine = "When you raise a suggestion of your own, raise it only if it would change how the code behaves or clearly helps the next person who reads it, and leave out style, naming, formatting and other nitpicks. This applies to nothing else: it does not change what is blocking, how you report or judge a checklist item, or how you check findings another reviewer raised."

const wantQuietSection = "\n# Quiet review\n\n" + wantQuietLine + "\n"

func TestAddQuietLineAfterTeamText(t *testing.T) {
	src := &fakeSource{files: map[string]string{
		"AGENTS.md":                "agents text",
		".pergent/instructions.md": "team text",
	}}
	in, err := ResolveSkills(context.Background(), src, libEntries(), nil, 7, "sha1", nil)
	if err != nil {
		t.Fatal(err)
	}
	old := string(in.Instructions)
	in.AddQuietLine()
	if got, want := string(in.Instructions), old+wantQuietSection; got != want {
		t.Errorf("instructions = %q\nwant %q", got, want)
	}
}

func TestAddQuietLineWithNoInstructions(t *testing.T) {
	in := &Inputs{Skills: map[string][]byte{"a": []byte("x")}}
	in.AddQuietLine()
	if got := string(in.Instructions); got != wantQuietSection {
		t.Errorf("instructions = %q, want %q", got, wantQuietSection)
	}
}

// The line counts toward the limit: skills that fit without it and not with it
// are too large.
func TestAddQuietLineCountsInSize(t *testing.T) {
	in := &Inputs{Skills: map[string][]byte{"a": []byte("x")}, Instructions: []byte("team\n")}
	before := in.Size()
	in.AddQuietLine()
	if got := in.Size() - before; got != len(wantQuietSection) {
		t.Errorf("size grew by %d, want %d", got, len(wantQuietSection))
	}

	limit := 1000
	in = &Inputs{Skills: map[string][]byte{"a": make([]byte, limit-10)}}
	if err := in.Fit(limit); err != nil {
		t.Fatalf("fits without the line, got %v", err)
	}
	in.AddQuietLine()
	if err := in.Fit(limit); !errors.Is(err, ErrTooLarge) {
		t.Errorf("Fit with the line = %v, want ErrTooLarge", err)
	}
}

func TestAddQuietLineLeavesSkills(t *testing.T) {
	in := &Inputs{
		Skills:   map[string][]byte{"a": []byte("x"), "b": []byte("y")},
		Sources:  map[string]string{"a": SourceLibrary},
		Versions: map[string]int{"a": 2},
		Previous: []byte("p"), Carried: []byte("c"), Dismissals: []byte("d"),
	}
	in.AddQuietLine()
	if len(in.Skills) != 2 || string(in.Skills["a"]) != "x" || string(in.Skills["b"]) != "y" {
		t.Errorf("skills = %v", in.Skills)
	}
	if in.Sources["a"] != SourceLibrary || in.Versions["a"] != 2 ||
		string(in.Previous) != "p" || string(in.Carried) != "c" || string(in.Dismissals) != "d" {
		t.Errorf("something else changed: %+v", in)
	}
}

// The line's last sentence keeps the setting from reaching anything but a
// reviewer's own suggestions (Review Focus 5).
func TestQuietLineKeepsItsLastSentence(t *testing.T) {
	in := &Inputs{}
	in.AddQuietLine()
	if !strings.HasSuffix(string(in.Instructions), "how you check findings another reviewer raised.\n") {
		t.Errorf("instructions end %q", in.Instructions)
	}
}

// Only shares Instructions with its source, so AddQuietLine must not write
// into the shared bytes.
func TestAddQuietLineDoesNotWriteIntoSharedBytes(t *testing.T) {
	base := make([]byte, 5, 1000)
	copy(base, "team\n")
	in := &Inputs{Skills: map[string][]byte{"a": []byte("x")}, Instructions: base}
	only := in.Only([]string{"a"})
	in.AddQuietLine()
	if string(only.Instructions) != "team\n" {
		t.Errorf("shared instructions = %q", only.Instructions)
	}
	if string(base[:cap(base)][5:20]) != string(make([]byte, 15)) {
		t.Errorf("AddQuietLine wrote into the old backing array")
	}
}

func TestAddDescription(t *testing.T) {
	cases := []struct {
		name, title, description, want string
	}{
		{"both", "Fix it", "On purpose.", "Fix it\n\nOn purpose."},
		{"title only", "Fix it", "", "Fix it"},
		{"trimmed", " Fix it ", "\nOn purpose.\n", "Fix it \n\n\nOn purpose."},
		{"bad bytes", "Fix \xff it", "", "Fix � it"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := &Inputs{}
			in.AddDescription(c.title, c.description)
			if got := string(in.Description); got != c.want {
				t.Errorf("Description = %q, want %q", got, c.want)
			}
		})
	}
}

func TestAddDescriptionNone(t *testing.T) {
	in := &Inputs{}
	in.AddDescription(" ", "\n")
	if in.Description != nil {
		t.Errorf("Description = %q, want nil", in.Description)
	}
}

// GitLab allows a description of a megabyte: it must not take the ConfigMap's
// budget from the skills. Cutting inside a rune must still leave valid text.
func TestAddDescriptionIsBounded(t *testing.T) {
	in := &Inputs{}
	in.AddDescription(strings.Repeat("a", maxDescription-1)+"€", strings.Repeat("b", 1<<20))
	if !utf8.Valid(in.Description) {
		t.Error("the description is not valid UTF-8")
	}
	if n := len(in.Description); n > maxDescription+2 {
		t.Errorf("description is %d bytes, want about %d", n, maxDescription)
	}
}

func TestSizeCountsDescription(t *testing.T) {
	in := &Inputs{Skills: map[string][]byte{"a": make([]byte, 10)}, Description: make([]byte, 7)}
	if in.Size() != 17 {
		t.Errorf("size = %d, want 17", in.Size())
	}
}

// The description goes after the dismissals and before the previous result:
// it never turns an incremental review into a full one.
func TestFitDropsDescriptionBeforePrevious(t *testing.T) {
	in := &Inputs{
		Skills: map[string][]byte{"a": make([]byte, 40)}, Previous: make([]byte, 20), Carried: make([]byte, 20),
		Dismissals: make([]byte, 20), Description: make([]byte, 40),
	}
	if err := in.Fit(100); err != nil {
		t.Fatal(err)
	}
	if in.Dismissals != nil || in.Description != nil {
		t.Errorf("dismissals %d bytes, description %d bytes; want both dropped", len(in.Dismissals), len(in.Description))
	}
	if in.Previous == nil || in.Carried == nil {
		t.Errorf("previous %d bytes, carried %d bytes; want both kept", len(in.Previous), len(in.Carried))
	}
}

func TestFitKeepsDescriptionWhenDismissalsAreEnough(t *testing.T) {
	in := &Inputs{
		Skills: map[string][]byte{"a": make([]byte, 40)}, Dismissals: make([]byte, 40), Description: make([]byte, 40),
	}
	if err := in.Fit(100); err != nil {
		t.Fatal(err)
	}
	if in.Dismissals != nil || in.Description == nil {
		t.Errorf("dismissals %d bytes, description %d bytes; want only the dismissals dropped", len(in.Dismissals), len(in.Description))
	}
}

// linked-repos.json goes into the same ConfigMap, so it counts toward the
// budget; Fit never drops it (a dropped list would turn a failed check into a
// missing one).
func TestSizeCountsLinked(t *testing.T) {
	in := &Inputs{Skills: map[string][]byte{"a": []byte("12345")}, Linked: []byte("123")}
	if got := in.Size(); got != 8 {
		t.Errorf("Size = %d; want 8", got)
	}
	if err := in.Fit(100); err != nil || string(in.Linked) != "123" {
		t.Errorf("Fit = %v, linked = %q", err, in.Linked)
	}
}

// The open security findings go before the CI results: the review is as good
// without them as without a CI run, and they are only a hint.
func TestFitDropsSecurityFindingsFirst(t *testing.T) {
	in := &Inputs{
		Skills: map[string][]byte{"a": make([]byte, 40)}, CIResults: make([]byte, 20), SecurityFindings: make([]byte, 20),
	}
	if in.Size() != 80 {
		t.Fatalf("size = %d, want 80 (it counts the findings)", in.Size())
	}
	if err := in.Fit(70); err != nil {
		t.Fatal(err)
	}
	if in.SecurityFindings != nil || in.CIResults == nil {
		t.Errorf("findings %d bytes, CI results %d bytes; want the findings dropped alone", len(in.SecurityFindings), len(in.CIResults))
	}

	in = &Inputs{Skills: map[string][]byte{"a": make([]byte, 40)}, CIResults: make([]byte, 20), SecurityFindings: make([]byte, 20)}
	if err := in.Fit(50); err != nil {
		t.Fatal(err)
	}
	if in.SecurityFindings != nil || in.CIResults != nil {
		t.Error("both should go when the findings are not enough")
	}

	in = &Inputs{Skills: map[string][]byte{"a": make([]byte, 40)}, SecurityFindings: make([]byte, 20)}
	if err := in.Fit(100); err != nil || in.SecurityFindings == nil {
		t.Errorf("fit within limit dropped the findings: %v", err)
	}
}

// The knowledge base goes before everything else, then the security findings.
func TestFitDropsKnowledgeBaseFirst(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                    string
		limit                   int
		knowledge, security, ci bool // still there after Fit
	}{
		{"under the limit nothing goes", 100, true, true, true},
		{"the knowledge base goes alone when that is enough", 80, false, true, true},
		{"then the security findings", 70, false, false, true},
		{"then the CI results", 50, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := &Inputs{
				Skills: map[string][]byte{"a": make([]byte, 40)}, CIResults: make([]byte, 20),
				SecurityFindings: make([]byte, 20), KnowledgeBase: make([]byte, 20),
			}
			if in.Size() != 100 {
				t.Fatalf("size = %d, want 100 (it counts the knowledge base)", in.Size())
			}
			if err := in.Fit(tc.limit); err != nil {
				t.Fatal(err)
			}
			if (in.KnowledgeBase != nil) != tc.knowledge || (in.SecurityFindings != nil) != tc.security || (in.CIResults != nil) != tc.ci {
				t.Errorf("knowledge base %d bytes, findings %d bytes, CI results %d bytes",
					len(in.KnowledgeBase), len(in.SecurityFindings), len(in.CIResults))
			}
		})
	}
}

func TestResolveSkillsTeamSource(t *testing.T) {
	lib := map[string]LibraryEntry{"sec": {Content: []byte("# team sec"), Version: 2, Team: true}}

	in, err := ResolveSkills(context.Background(), &fakeSource{}, lib, nil, 7, "sha1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if in.Sources["sec"] != SourceTeam || in.Versions["sec"] != 2 || string(in.Skills["sec"]) != "# team sec" {
		t.Errorf("sec = %q from %q v%d, want the team skill at version 2", in.Skills["sec"], in.Sources["sec"], in.Versions["sec"])
	}

	// A skill file of the repository wins over it, as over a library skill.
	src := &fakeSource{files: map[string]string{".pergent/skills/sec.md": "# repo sec"}}
	in, err = ResolveSkills(context.Background(), src, lib, nil, 7, "sha1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if in.Sources["sec"] != ".pergent/skills" || string(in.Skills["sec"]) != "# repo sec" {
		t.Errorf("sec = %q from %q, want the repository file", in.Skills["sec"], in.Sources["sec"])
	}
	if _, ok := in.Versions["sec"]; ok {
		t.Errorf("Versions = %v, want none for a repository skill", in.Versions)
	}
	if !slices.Contains(in.Overridden, "sec") {
		t.Errorf("Overridden = %v, want sec", in.Overridden)
	}
}
