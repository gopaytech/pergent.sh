package knowledge

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	"github.com/gopaytech/pergent.sh/internal/mcp"
)

const (
	maxTools = 64
	// maxToolBytes is the most bytes of the names, the descriptions and the
	// schemas of all tools together. Each tool comes with the name and the
	// description of its source, so these count for each tool.
	maxToolBytes = 128 << 10
)

// ErrTooManyTools says that a repository has more tools on than a model may
// get. Its text is the note that people read.
var ErrTooManyTools = errors.New("Too many tools are on: switch some off")

// Offered is what the lookup of a repository may call: the tools that are on and
// Ready. It holds the header values of the sources, so never log one.
type Offered struct {
	sources []Source
	tools   []offeredCall
}

// offeredCall is one tool that a model may call.
type offeredCall struct {
	source            int // in the sources
	name, description string
	schema            json.RawMessage // compacted
	inputs            []mcp.Input
}

// NewOffered leaves out what off holds, and the tools without a schema. The only
// error is ErrTooManyTools.
func NewOffered(sources []Source, off Off) (Offered, error) {
	o := Offered{sources: sources}
	size := 0
	for i, s := range sources {
		if off[Switch{Source: s.ID}] {
			continue
		}
		for _, t := range s.Tools {
			// The database wrote the schema with spaces, which don't count.
			var schema bytes.Buffer
			if off[Switch{Source: s.ID, Tool: t.Name}] || !t.Ready() || json.Compact(&schema, t.Schema) != nil {
				continue
			}
			// Save checked the schema. A problem now can only be its size, which
			// the database can change a little.
			inputs, _ := mcp.ParseSchema(t.Schema)
			o.tools = append(o.tools, offeredCall{source: i, name: t.Name, description: t.Description,
				schema: schema.Bytes(), inputs: inputs})
			size += len(s.Name) + len(s.Description) + len(t.Name) + len(t.Description) + schema.Len()
		}
	}
	if len(o.tools) > maxTools || size > maxToolBytes {
		return Offered{}, ErrTooManyTools
	}
	return o, nil
}

// Empty reports whether there is nothing to call.
func (o Offered) Empty() bool { return len(o.tools) == 0 }

// Key is the hex SHA-256 of all that a model would read for t before its first
// call, and of the ID and the URL of each tool's source. As long as it is the
// same, the docs of an earlier lookup are still the right ones: arguments that
// were made for one server must not be repeated on another. The header value is
// left out: a new token reads the same docs.
func (o Offered) Key(t Text) string {
	servers := make([][2]string, len(o.tools)) // by tool
	for i, tool := range o.tools {
		source := o.sources[tool.source]
		servers[i] = [2]string{source.ID, source.URL}
	}
	data, _ := json.Marshal([]any{systemPrompt, t.message(), o.request(), servers}) // texts and valid JSON always encode
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// find returns the tool with this name at the source with this ID.
func (o Offered) find(sourceID, tool string) (offeredCall, bool) {
	i := slices.IndexFunc(o.tools, func(t offeredCall) bool {
		return t.name == tool && o.sources[t.source].ID == sourceID
	})
	if i < 0 {
		return offeredCall{}, false
	}
	return o.tools[i], true
}
