// Package knowledge finds the docs that a change refers to: a model reads the
// change's description and calls the tools of the knowledge sources, and
// pergent.sh checks and makes these calls through MCP. It needs no database.
package knowledge

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/gopaytech/pergent.sh/internal/mcp"
	"github.com/gopaytech/pergent.sh/internal/modelcheck"
	"github.com/gopaytech/pergent.sh/internal/toolcall"
)

const (
	maxRequests = 6 // to the model
	// maxAnswerCalls is how many calls of one answer are looked at. A hostile
	// provider can send thousands. The model reads "no result" for the others.
	maxAnswerCalls = 32
)

// The notes of a lookup that gave the review no doc, and of a repeated one. The
// other notes are noDoc and one of the errors of package toolcall. For the entry of
// a team, NoteNoAnswer is also the note when the exact one would tell what runs
// inside the network.
const (
	NoteNothing   = "The lookup found nothing to read in the description"
	NoteNoDoc     = "The lookup found no doc to give to the review"
	NoteSame      = "Same docs as the review before, read again"
	NoteLimit     = noDoc + "the 120-second limit was reached"
	NoteRequests  = noDoc + "the model did not finish in 6 requests"
	NoteNoAddress = noDoc + "pergent.sh can't call this model's provider without a base URL"
	NoteInternal  = noDoc + reasonInternal
	NoteNoAnswer  = noDoc + "the model did not answer"

	noDoc = "No doc was read: "
)

// Lookup finds the docs that a change refers to. A model picks the calls, and
// pergent.sh checks and makes them. The model only points at answers: the text of
// a doc always comes from an MCP server.
type Lookup struct {
	Models *toolcall.Client
	MCP    *mcp.Client
	Now    func() time.Time // nil is time.Now
	// View is whose error texts the rows get; a review uses the zero value.
	View mcp.View
	// Redact removes the secrets that the caller knows. Several goroutines call
	// it. Nil changes nothing.
	Redact func(string) string
	// Log gets the stack of a panic. Nil is slog.Default.
	Log *slog.Logger
}

// Outcome is what a lookup found.
type Outcome struct {
	Rows []Row // every MCP call, in order
	Docs []Doc // for the review, in the order of the model
	Note string
	// Admin is for admins only: the exact text when Note can hide it. Then nobody
	// else may see the tokens either, because they tell that something answered.
	Admin string
	// Ended says that the model ended the lookup, or that every repeated call
	// worked: a later push can repeat the calls of these docs.
	Ended bool
	Usage toolcall.Usage
	Asked bool // a request went to the model
}

// Ask lets the model m find the docs that t refers to. teamEntry says that m is
// of a team. ctx carries the time limit; closing the sessions can then take 2
// seconds more. A panic gives NoteInternal and the rows so far.
func (l *Lookup) Ask(ctx context.Context, t Text, o Offered, m toolcall.Target, teamEntry bool) (out Outcome) {
	var talk *toolcall.Conversation
	var c *calls
	defer func() {
		if recover() != nil {
			l.logPanic()
			out = c.panicked()
		}
		if talk != nil { // the tokens count, however it ended
			out.Usage, out.Asked = talk.Usage(), talk.Asked()
		}
	}()
	talk, err := l.Models.Start(m, systemPrompt, t.message(), o.request())
	if err != nil {
		return modelFailed(err, teamEntry)
	}
	c = l.newCalls(o, m.Key)
	defer c.close()

	var results []toolcall.Result // of the last answer's calls
	for request := 1; ; request++ {
		wanted, err := talk.Next(ctx, results)
		switch {
		case err != nil && ctx.Err() != nil:
			out := outOfTime(err, teamEntry, request > 1)
			out.Rows = c.rows
			return out
		case err != nil:
			out := modelFailed(err, teamEntry)
			out.Rows = c.rows
			return out
		case len(wanted) == 0:
			return c.ended(nil)
		}
		wanted = wanted[:min(len(wanted), maxAnswerCalls)]
		results = nil
		// First, because the calls beside a hand_over are not made.
		for _, w := range wanted {
			if w.Name != handOverTool {
				continue
			}
			docs, problem := c.handOver(w.Arguments)
			if problem == "" {
				return c.ended(docs)
			}
			results = append(results, toolcall.Result{ID: w.ID, Text: problem, Failed: true})
		}
		if request == maxRequests { // nobody would read the answers
			return Outcome{Rows: c.rows, Note: NoteRequests}
		}
		made, ok := c.answer(ctx, wanted)
		if !ok {
			return c.panicked()
		}
		results = append(results, made...)
	}
}

// ended is the outcome of a lookup that the model ended with these docs.
func (c *calls) ended(docs []Doc) Outcome {
	out := Outcome{Rows: c.rows, Docs: docs, Ended: true}
	switch {
	case len(docs) > 0:
	case len(c.rows) == 0:
		out.Note = NoteNothing
	default:
		out.Note = NoteNoDoc
	}
	return out
}

// modelFailed is the outcome after an error of package toolcall.
func modelFailed(err error, teamEntry bool) Outcome {
	if errors.Is(err, modelcheck.ErrNoAddress) {
		return Outcome{Note: NoteNoAddress}
	}
	exact := NoteNoAnswer // for a base URL with a query or a fragment
	var e *toolcall.Error
	if errors.As(err, &e) {
		exact = noDoc + e.Text
	}
	return hidden(exact, err, teamEntry)
}

// outOfTime is the outcome when the time was over before the model answered.
// answered says that it did answer an earlier request: people then know that a
// model is there.
func outOfTime(err error, teamEntry, answered bool) Outcome {
	return hidden(NoteLimit, err, teamEntry && !answered)
}

// hidden is the outcome with the note exact. A team can type any address for its
// entry: unless err comes from a public one, only an admin reads exact, and
// everybody else the same note for whatever is there. Admin is set also when
// exact is that same note, or it would tell that nobody listens.
func hidden(exact string, err error, teamEntry bool) Outcome {
	var e *toolcall.Error
	if teamEntry && !(errors.As(err, &e) && e.Public) {
		return Outcome{Note: NoteNoAnswer, Admin: exact}
	}
	return Outcome{Note: exact}
}

func (l *Lookup) now() time.Time {
	if l.Now == nil {
		return time.Now()
	}
	return l.Now()
}
