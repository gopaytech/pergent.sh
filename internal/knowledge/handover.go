package knowledge

import (
	"encoding/json"
	"slices"

	"github.com/gopaytech/pergent.sh/internal/jsonlist"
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
	const badList = `the arguments need the list "documents", each with an answer, a name and a reason as texts`
	var in struct{ Documents json.RawMessage }
	if json.Unmarshal([]byte(arguments), &in) != nil || len(in.Documents) == 0 || string(in.Documents) == "null" {
		return nil, badList
	}
	type choice struct {
		row          int
		name, reason string
	}
	var chosen []choice
	// It ends at the first problem, so a huge list is never held decoded.
	err := jsonlist.Each(in.Documents, func(d struct{ Answer, Name, Reason string }) bool {
		row := labelled(len(c.rows), answerLabel, d.Answer)
		switch {
		case row < 0:
			problem = "there is no answer " + mcp.Shorten(d.Answer, maxQuoteChars)
			return false
		case c.rows[row].Result == ResultFailed:
			problem = d.Answer + " failed, so a review can't read it"
			return false
		case slices.ContainsFunc(chosen, func(o choice) bool { return o.row == row }):
			return true
		}
		redact := c.redactor(c.offered.sources[c.tools[row].source])
		o := choice{row, words(d.Name, maxDocName, redact), words(d.Reason, maxDocReason, redact)}
		if o.name == "" {
			problem = d.Answer + " has no name"
			return false
		}
		chosen = append(chosen, o)
		return true
	})
	switch {
	case err != nil:
		return nil, badList
	case problem != "":
		return nil, problem
	case len(chosen) > maxDocs:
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
