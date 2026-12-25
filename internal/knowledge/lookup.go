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
// other notes are noDoc and one of the errors of package toolcall.
const (
	NoteNothing   = "The lookup found nothing to read in the description"
	NoteNoDoc     = "The lookup found no doc to give to the review"
	NoteSame      = "Same docs as the review before, read again"
	NoteLimit     = noDoc + "the 120-second limit was reached"
	NoteRequests  = noDoc + "the model did not finish in 6 requests"
	NoteNoAddress = noDoc + "pergent.sh can't call this model's provider without a base URL"
	NoteInternal  = noDoc + reasonInternal

	noDoc = "No doc was read: "
	// noteNoAnswer is also what people read when the exact error would tell what
	// runs inside the network.
	noteNoAnswer = noDoc + "the model did not answer"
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
	// Admin is the exact text when Note hides it, for admins only.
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
			return Outcome{Rows: c.rows, Note: NoteLimit}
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

// modelFailed is the outcome after an error of package toolcall. A team can type
// any address for its entry: unless the address is public, only an admin reads
// what answered there.
func modelFailed(err error, teamEntry bool) Outcome {
	if errors.Is(err, modelcheck.ErrNoAddress) {
		return Outcome{Note: NoteNoAddress}
	}
	var e *toolcall.Error
	if !errors.As(err, &e) { // a base URL with a query or a fragment
		return Outcome{Note: noteNoAnswer}
	}
	exact := noDoc + e.Text
	if teamEntry && !e.Public && exact != noteNoAnswer {
		return Outcome{Note: noteNoAnswer, Admin: exact}
	}
	return Outcome{Note: exact}
}

func (l *Lookup) now() time.Time {
	if l.Now == nil {
		return time.Now()
	}
	return l.Now()
}
