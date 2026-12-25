package knowledge

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/gopaytech/pergent.sh/internal/mcp"
)

// maxQuoteChars is the most characters of a value that an error quotes. A
// value can come from a link, and anyone can write a huge one.
const maxQuoteChars = 80

// Input is what one input of a tool gets.
type Input struct {
	Text   string `json:"text"`             // as typed: {url}, {name} or a fixed value
	Type   string `json:"type"`             // the input's JSON Schema type when it was saved
	Header string `json:"header,omitempty"` // its x-mcp-header name
}

// placeholder returns the name of a text that is exactly {name}. Any other text
// is a fixed value.
func (i Input) placeholder() (name string, ok bool) {
	name, ok = strings.CutPrefix(i.Text, "{")
	if !ok {
		return "", false
	}
	name, ok = strings.CutSuffix(name, "}")
	return name, ok && isName(name)
}

// takesJSON reports whether the input is an array or an object. It gets its
// JSON text from a fixed value only.
func (i Input) takesJSON() bool { return i.Type == "array" || i.Type == "object" }

// needsJSON is the error of such an input without JSON text of its kind.
func (i Input) needsJSON() error {
	example := `["a", "b"]`
	if i.Type == "object" {
		example = `{"a": 1}`
	}
	return fmt.Errorf("this input needs JSON text, such as %s", example)
}

// Value is the argument that the tool gets for a link: {url} is the link, {name}
// is the text of that placeholder, and both are converted to the input's type,
// as a fixed value is. An array or object input takes neither of the two. The
// error text is shown to people.
func (i Input) Value(link string, values map[string]string) (json.RawMessage, error) {
	text := i.Text
	name, fromLink := i.placeholder()
	switch {
	// A link never gives the shape of an argument: its author could ask for
	// much more than the one doc.
	case fromLink && i.takesJSON():
		return nil, i.needsJSON()
	case fromLink && name == "url":
		text = link
	case fromLink:
		var ok bool
		if text, ok = values[name]; !ok {
			return nil, fmt.Errorf("the link has no {%s}", name)
		}
	}
	switch i.Type {
	case "integer":
		n, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%q is not a whole number", mcp.Shorten(text, maxQuoteChars))
		}
		return strconv.AppendInt(nil, n, 10), nil
	case "number":
		// A float takes null too, and keeps its value.
		var f float64
		if text == "null" || json.Unmarshal([]byte(text), &f) != nil {
			return nil, fmt.Errorf("%q is not a number", mcp.Shorten(text, maxQuoteChars))
		}
	case "boolean":
		if text != "true" && text != "false" {
			return nil, fmt.Errorf("%q is not true or false", mcp.Shorten(text, maxQuoteChars))
		}
	case "array", "object":
		open := "["
		if i.Type == "object" {
			open = "{"
		}
		if !strings.HasPrefix(strings.TrimSpace(text), open) || !json.Valid([]byte(text)) {
			return nil, i.needsJSON()
		}
	default:
		return json.Marshal(text)
	}
	return json.RawMessage(text), nil
}

// Tool is one offered tool of a source.
type Tool struct {
	Name        string           `json:"name"`
	Description string           `json:"description,omitempty"`
	Schema      json.RawMessage  `json:"schema,omitempty"` // the input schema, as saved
	Patterns    []string         `json:"patterns"`
	Inputs      map[string]Input `json:"inputs"`
	Checked     bool             `json:"checked,omitempty"` // a person says it only reads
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

// Choose returns the server's tool as a Save stores it. A model writes its
// arguments, so it has no pattern and no input. The error text is shown to the
// person who saves the source.
func Choose(t mcp.Tool, checked bool) (Tool, error) {
	if err := offerable(t, checked); err != nil {
		return Tool{}, err
	}
	return Tool{Name: t.Name, Description: t.Description, Schema: t.Schema, Checked: checked}, nil
}

// Offer checks t against the server's tool and returns it as it is stored,
// with the description, the types and the header names the server gave. The
// error text is shown to the person who saves the source.
func Offer(t Tool, server mcp.Tool) (Tool, error) {
	if err := offerable(server, t.Checked); err != nil {
		return Tool{}, err
	}
	out := Tool{Name: server.Name, Description: server.Description, Inputs: map[string]Input{}, Checked: t.Checked}

	var patterns []Pattern
	for _, text := range t.Patterns {
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		if strings.ContainsFunc(text, unicode.IsControl) {
			return Tool{}, errors.New("the link pattern has a control character")
		}
		p, err := ParsePattern(text)
		if err != nil {
			return Tool{}, err
		}
		patterns = append(patterns, p)
		out.Patterns = append(out.Patterns, p.String())
	}
	if len(patterns) == 0 {
		return Tool{}, errors.New("add a link pattern")
	}

	// An input with no text is left out, so it may be one the server lost.
	for _, name := range slices.Sorted(maps.Keys(t.Inputs)) {
		known := slices.ContainsFunc(server.Inputs, func(in mcp.Input) bool { return in.Name == name })
		if t.Inputs[name].Text != "" && !known {
			return Tool{}, fmt.Errorf("the server has no input %q", name)
		}
	}

	for _, in := range server.Inputs {
		input := Input{Text: t.Inputs[in.Name].Text, Type: in.Type, Header: in.Header}
		if input.Text == "" {
			if in.Required {
				return Tool{}, fmt.Errorf("the input %q needs a value", in.Name)
			}
			continue
		}
		// The database refuses a NUL, and no other control character has a use.
		if strings.ContainsFunc(input.Text, isOddControl) {
			return Tool{}, fmt.Errorf("the input %q has a control character", in.Name)
		}
		if name, ok := input.placeholder(); !ok || input.takesJSON() {
			// A fixed value is the same for every link, so it is checked now.
			// And no link can fill an array or an object.
			if _, err := input.Value("", nil); err != nil {
				return Tool{}, fmt.Errorf("the input %q: %w", in.Name, err)
			}
		} else if name != "url" {
			for _, p := range patterns {
				if !slices.Contains(p.Names(), name) {
					return Tool{}, fmt.Errorf("the link pattern %s has no {%s}", p, name)
				}
			}
		}
		out.Inputs[in.Name] = input
	}
	return out, nil
}

// isOddControl reports whether r is a control character other than a tab or a
// line end.
func isOddControl(r rune) bool {
	return unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r'
}

// Distinct is an error that names two tools whose patterns can match one link.
// The patterns of one tool may overlap: the first one that matches wins.
func Distinct(tools []Tool) error {
	parsed := make([][]Pattern, len(tools))
	for i, t := range tools {
		for _, text := range t.Patterns {
			p, err := ParsePattern(text)
			if err != nil {
				return err
			}
			for j := range i {
				if slices.ContainsFunc(parsed[j], p.Overlaps) {
					return fmt.Errorf("%q and %q can read the same link", tools[j].Name, t.Name)
				}
			}
			parsed[i] = append(parsed[i], p)
		}
	}
	return nil
}
