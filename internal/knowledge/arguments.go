package knowledge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/gopaytech/pergent.sh/internal/mcp"
)

// maxArguments is the most bytes of the arguments of one call.
const maxArguments = 4 << 10

// parse reads the arguments that a model wrote for the tool: each value as it is
// written, and the ones that the server also wants as headers. problem says why
// the call can't be made; the model reads it.
func (t offeredCall) parse(text string) (args map[string]json.RawMessage, headers map[string]string, problem string) {
	if len(text) > maxArguments {
		return nil, nil, "the arguments are larger than 4 KiB"
	}
	const notObject = "the arguments are not a JSON object"
	if !json.Valid([]byte(text)) {
		return nil, nil, notObject
	}
	// Not a decode into a map: it hides a name that is there twice, and a server
	// may take the other value than the one that was checked.
	d := json.NewDecoder(strings.NewReader(text))
	if start, _ := d.Token(); start != json.Delim('{') {
		return nil, nil, notObject
	}
	args, headers = map[string]json.RawMessage{}, map[string]string{}
	for d.More() {
		token, _ := d.Token()
		name, _ := token.(string)
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return nil, nil, notObject
		}
		i := slices.IndexFunc(t.inputs, func(in mcp.Input) bool { return in.Name == name })
		if i < 0 {
			return nil, nil, fmt.Sprintf("the tool has no input %q", mcp.Shorten(name, maxQuoteChars))
		}
		if _, there := args[name]; there {
			return nil, nil, fmt.Sprintf("the input %q is there twice", mcp.Shorten(name, maxQuoteChars))
		}
		args[name] = value
		if header := t.inputs[i].Header; header != "" && string(value) != "null" {
			headers[header] = headerText(value)
		}
	}
	for _, in := range t.inputs {
		if _, there := args[in.Name]; in.Required && !there {
			return nil, nil, fmt.Sprintf("the input %q is missing", mcp.Shorten(in.Name, maxQuoteChars))
		}
	}
	return args, headers, ""
}

// redactJSON applies redact to a JSON text, and to each string in it as it reads
// without its escapes: an escape must not hide a key. The rest stays as it is
// written. found says that redact changed something.
func redactJSON(text string, redact func(string) string) (out string, found bool) {
	var b strings.Builder
	for i := 0; i < len(text); {
		if text[i] != '"' {
			b.WriteByte(text[i])
			i++
			continue
		}
		end := i + 1
		for end < len(text) && text[end] != '"' {
			if text[end] == '\\' {
				end++
			}
			end++
		}
		end = min(end+1, len(text))
		literal := text[i:end]
		var s string
		if json.Unmarshal([]byte(literal), &s) == nil {
			if clean := redact(s); clean != s {
				literal = quoteJSON(clean)
			}
		}
		b.WriteString(literal)
		i = end
	}
	out = redact(b.String())
	return out, out != text
}

// quoteJSON is s as a JSON string, with <, > and & as they are.
func quoteJSON(s string) string {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(s) // a string always encodes
	return strings.TrimSuffix(b.String(), "\n")
}
