package dashboard

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/policy"
	"github.com/gopaytech/pergent.sh/internal/result"
)

// The note pergent writes when the context was full is in the dashboard's view
// of the review and in the posted comment. The skill's other notes are in the
// comment only.
func TestReviewShowsCompactionNote(t *testing.T) {
	t.Parallel()
	const (
		one    = "The context was full 1 time, so the model continued from a summary."
		full   = "The context was full 2 times, so the model continued from a summary."
		unread = "pergent could not check if the context was compacted."
		other  = "Verification skipped: less than 1m of the review budget was left."
	)
	for _, tc := range []struct {
		name        string
		notes, want []string
	}{
		{"compacted", []string{full}, []string{full}},
		{"compacted 1 time", []string{one}, []string{one}},
		{"text after the note", []string{full + " And more."}, []string{}},
		{"text before the note", []string{"Note: " + full}, []string{}},
		{"both, with another note", []string{other, full, unread}, []string{full, unread}},
		{"another note only", []string{other}, []string{}},
		{"no note", nil, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(map[string]any{
				"schema_version": 1, "status": "completed", "base": baseSHA, "head": head('a'),
				"skills": []any{map[string]any{"name": "code-review", "verdict": "no_blocking_issues", "findings": []any{},
					"files": map[string]any{"reviewed": []string{"a.go"}}, "notes": tc.notes}},
				"comment": map[string]any{"markdown": "x"},
			})
			if err != nil {
				t.Fatal(err)
			}
			res, err := result.Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			var view RunDetailView
			fillSkills(&view, res, raw, nil, nil, nil)
			if got := view.Skills[0].CompactionNotes; got == nil || !slices.Equal(got, tc.want) {
				t.Errorf("view notes = %#v; want %q", got, tc.want)
			}
			comment := policy.Decide(policy.Outcome{Result: res}, config.FailureStatusFailed, config.BlockingStatusFailed).Comment
			for _, n := range tc.notes {
				if strings.Count(comment, n) != 1 {
					t.Errorf("the comment does not have %q once:\n%s", n, comment)
				}
			}
		})
	}
}
