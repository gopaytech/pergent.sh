package knowledge

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/gopaytech/pergent.sh/internal/mcp"
)

const (
	maxDocChars = 10000
	cutNote     = "[The rest of this document was cut.]"

	reasonInternal = "pergent.sh had an internal error"
	reasonHeader   = "type the header value again"
)

// Doc is a doc that was read. Its text is never stored.
type Doc struct {
	Row  Row
	Text string
}

// callTool calls a tool and returns its text as a review gets it: without what
// redact removes, and cut (cutDoc).
func callTool(ctx context.Context, session *mcp.Session, tool string, args map[string]json.RawMessage, headers map[string]string, redact func(string) string) (text string, chars int, err error) {
	text, err = session.Call(ctx, tool, args, headers)
	if err != nil {
		return "", 0, err
	}
	text, chars = cutDoc(redact(clean(text)))
	return text, chars, nil
}

// cutDoc keeps the first 10,000 characters of a doc, and says so when it cut.
// chars is how many characters of the doc are left. The header value of the
// source (mcp) and the secrets that the caller knows are gone before the text
// comes here, so no cut leaves half of one.
func cutDoc(text string) (out string, chars int) {
	if n := utf8.RuneCountInString(text); n <= maxDocChars {
		return text, n
	}
	end := 0
	for range maxDocChars {
		_, size := utf8.DecodeRuneInString(text[end:])
		end += size
	}
	return text[:end] + "\n\n" + cutNote, maxDocChars
}

// File is knowledge-base.md, nil without a doc. It leaves out what a model wrote
// about a doc, but for its name: the arguments and the reason.
func File(docs []Doc) []byte {
	if len(docs) == 0 {
		return nil
	}
	var b strings.Builder
	b.WriteString("# Documents this change refers to\n")
	for _, d := range docs {
		b.WriteString("\n## " + d.Row.Name + "\n\n")
		b.WriteString("Source: " + d.Row.Source + "\n")
		b.WriteString("Tool: " + d.Row.Tool + "\n")
		b.WriteString("Read: " + d.Row.ReadAt.UTC().Format("2006-01-02 15:04") + " UTC\n\n")
		b.WriteString(strings.TrimRight(d.Text, "\n") + "\n")
	}
	return []byte(b.String())
}
