package knowledge

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/mcp/mcptest"
)

var readTime = time.Date(2026, 12, 24, 9, 30, 0, 0, time.UTC)

// count returns how often each method came.
func count(s *mcptest.Server) map[string]int {
	n := map[string]int{}
	for _, r := range s.Requests() {
		n[r.Method]++
	}
	return n
}

// hold waits until the client gives up, and never for long.
func hold(r *http.Request) {
	select {
	case <-r.Context().Done():
	case <-time.After(5 * time.Second):
	}
}

// A doc is cut by characters, not by bytes, and it has no text that a database
// or a file can't take.
func TestLookupCutsDocs(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		text, want string
		chars      int
	}{
		"at the limit": {strings.Repeat("é", 10000), strings.Repeat("é", 10000), 10000},
		"one more":     {strings.Repeat("é", 10001), strings.Repeat("é", 10000) + "\n\n[The rest of this document was cut.]", 10000},
		"a NUL":        {"page\x00one", "page\uFFFDone", 8},
	} {
		e := newLookup(t, wants(issue("A-1")), wants(handOver("a1")))
		e.docs.Tools[0].Text = func(map[string]any) (string, bool) { return c.text, false }
		got := e.ask(t.Context(), t)
		if len(got.Docs) != 1 || got.Docs[0].Text != c.want || got.Docs[0].Row.Chars != c.chars {
			t.Errorf("%s: %.200q", name, fmt.Sprintf("%+v", got))
		}
	}
}

func TestFile(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 24, 9, 30, 0, 0, time.UTC)
	got := string(File([]Doc{{Row: Row{Name: "PROJ-1", Source: "Jira", Tool: "getIssue",
		Arguments: `{"key":"PROJ-1"}`, Reason: "words of a model", ReadAt: at}, Text: "Retry 3 times."}}))
	want := `# Documents this change refers to

## PROJ-1

Source: Jira
Tool: getIssue
Read: 2026-12-24 09:30 UTC

Retry 3 times.
`
	if got != want || File(nil) != nil {
		t.Errorf("File =\n%s", got)
	}
	// Each doc is its own section, and the time is shown in UTC.
	two := string(File([]Doc{
		{Row: Row{Name: "a", ReadAt: at}, Text: "one\n\n"},
		{Row: Row{Name: "b", ReadAt: at.In(time.FixedZone("x", 3600))}, Text: "two"},
	}))
	if !strings.Contains(two, "\n\none\n\n## b\n\n") || !strings.HasSuffix(two, "Read: 2026-12-24 09:30 UTC\n\ntwo\n") {
		t.Errorf("two docs =\n%s", two)
	}
}
