package policy

import (
	"strings"
	"testing"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/knowledge"
)

// The note of the linked docs is render's summary note, and the names in it,
// which come from outside, stay code spans in the finished comment.
func TestRenderOptionsKnowledge(t *testing.T) {
	t.Parallel()
	decide := func(o Outcome) string {
		return Decide(o, config.FailureStatusFailed, config.BlockingStatusFailed).Comment
	}
	clean := completed(skill("security", "no_blocking_issues", "a.go"))
	without := decide(Outcome{Result: clean})

	for name, c := range map[string]struct {
		names []string
		want  string // the names as the comment shows them
	}{
		"what pergent would act on": {[]string{"#12", "cost $5", "a_b_c", "x`y"},
			"read 4 docs: `#12`, `cost 5`, `a_b_c`, `xy`."},
		"a mention, a link and HTML": {[]string{"@all", "[a](https://docs.example.com)", "<img src=x>"},
			"read 3 docs: `@all`, `[a](https://docs.example.com)`, `<img src=x>`."},
		// pergent writes these as entities, inside the span too.
		"a comment and a fold": {[]string{"<!-- pergent", "</details>"},
			"read 2 docs: `&lt;!-- pergent`, `&lt;/details>`."},
		"2 lines": {[]string{"a\n/approve"}, "read 1 doc: `a /approve`."},
	} {
		var rows []knowledge.Row
		for _, n := range c.names {
			rows = append(rows, knowledge.Row{Name: n, Result: knowledge.ResultRead})
		}
		note := knowledge.CommentLine(rows)
		line := "_Knowledge base: " + c.want + "_\n\n"
		for _, quiet := range []bool{false, true} {
			got := decide(Outcome{Result: clean, KnowledgeNote: note, Quiet: quiet})
			if strings.Count(got, "\n"+line) != 1 {
				t.Errorf("%s (quiet %v): want the line %q once in:\n%s", name, quiet, line, got)
			}
		}
		// The line is all that a note adds.
		if got := decide(Outcome{Result: clean, KnowledgeNote: note}); strings.Replace(got, line, "", 1) != without {
			t.Errorf("%s: more than the line changed:\n%s\nwithout a note:\n%s", name, got, without)
		}
	}

	if opts := renderOptions(Outcome{KnowledgeNote: "a note"}, clean, nil); opts.SummaryNote != "a note" {
		t.Errorf("SummaryNote = %q", opts.SummaryNote)
	}
	if opts := renderOptions(Outcome{}, clean, nil); opts.SummaryNote != "" {
		t.Errorf("SummaryNote with no note = %q", opts.SummaryNote)
	}
}
