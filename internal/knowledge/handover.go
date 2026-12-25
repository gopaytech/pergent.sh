package knowledge

import (
	"encoding/json"
	"slices"

	"github.com/gopaytech/pergent.sh/internal/mcp"
)

const (
	maxDocs      = 5   // that a review gets
	maxDocName   = 100 // characters of the name that a model gave a doc
	maxDocReason = 300 // characters of its reason
)

// handOver reads the arguments of a hand_over and returns the docs that it
// names, in its order. The rows of these docs become read ones. problem says why
// it takes nothing; the model reads it.
func (c *calls) handOver(arguments string) (docs []Doc, problem string) {
	var in struct {
		Documents []struct{ Answer, Name, Reason string } `json:"documents"`
	}
	if json.Unmarshal([]byte(arguments), &in) != nil || in.Documents == nil {
		return nil, `the arguments need the list "documents", each with an answer, a name and a reason as texts`
	}
	type choice struct {
		row          int
		name, reason string
	}
	var chosen []choice
	for _, d := range in.Documents {
		row := labelled(len(c.rows), answerLabel, d.Answer)
		switch {
		case row < 0:
			return nil, "there is no answer " + mcp.Shorten(d.Answer, maxQuoteChars)
		case c.rows[row].Result == ResultFailed:
			return nil, d.Answer + " failed, so a review can't read it"
		case slices.ContainsFunc(chosen, func(o choice) bool { return o.row == row }):
			continue
		}
		redact := c.redactor(c.offered.sources[c.tools[row].source])
		o := choice{row, words(d.Name, maxDocName, redact), words(d.Reason, maxDocReason, redact)}
		if o.name == "" {
			return nil, d.Answer + " has no name"
		}
		chosen = append(chosen, o)
	}
	if len(chosen) > maxDocs {
		return nil, "a review reads at most 5 documents, so name fewer"
	}
	for _, o := range chosen {
		row := &c.rows[o.row]
		row.Result, row.Name, row.Reason = ResultRead, o.name, o.reason
		docs = append(docs, Doc{Row: *row, Text: c.texts[o.row]})
	}
	return docs, ""
}

// words is a text of a model as one line of at most n characters (cleanName).
// The secrets go after the characters that are not seen, which can hide one, and
// before the cut, which can leave a part of one.
func words(text string, n int, redact func(string) string) string {
	return cleanName(redact(cleanName(text, len(text))), n)
}
