package knowledge

import (
	"encoding/json"
	"errors"

	"github.com/gopaytech/pergent.sh/internal/mcp"
)

// maxQuoteChars is the most characters of a value that an error quotes: a model
// can write a huge one.
const maxQuoteChars = 80

// Tool is one offered tool of a source.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Schema      json.RawMessage `json:"schema,omitempty"`  // the input schema, as saved
	Checked     bool            `json:"checked,omitempty"` // a person says it only reads
	// Patterns and Inputs are of a tool that v0.38.0 saved. They have no use here.
	// They stay in the database until a Save asks the server, for a rollback.
	Patterns []string         `json:"patterns"`
	Inputs   map[string]Input `json:"inputs"`
}

// Input is what one input of a tool of v0.38.0 gets.
type Input struct {
	Text   string `json:"text"`
	Type   string `json:"type"`
	Header string `json:"header,omitempty"`
}

// Ready reports whether the tool has a stored input schema, which a model needs
// to call it. A tool that an older release saved has none.
func (t Tool) Ready() bool { return len(t.Schema) > 0 }

// offerable says why the server's tool can't be offered, or nil. checked is the
// person's tick that it only reads.
func offerable(server mcp.Tool, checked bool) error {
	switch {
	case server.Destructive:
		return errors.New("this tool can change or delete data")
	case server.Problem != "":
		return errors.New(server.Problem)
	case !server.ReadOnly && !checked:
		return errors.New(`tick "I checked that this tool only reads"`)
	}
	return nil
}

// Choose returns the server's tool as a Save stores it. The error text is shown
// to the person who saves the source.
func Choose(t mcp.Tool, checked bool) (Tool, error) {
	if err := offerable(t, checked); err != nil {
		return Tool{}, err
	}
	return Tool{Name: t.Name, Description: t.Description, Schema: t.Schema, Checked: checked}, nil
}
