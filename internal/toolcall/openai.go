package toolcall

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/gopaytech/pergent.sh/internal/jsonlist"
)

// openAI is the format of /chat/completions.
type openAI struct {
	used map[string]bool // the IDs of all calls so far
	made int             // how many of them pergent.sh numbered
}

// head sets no limit for the answer: providers have two names for it, and each
// one refuses the other.
func (*openAI) head(t Target, system, text string, tools []Tool) ([]field, []json.RawMessage) {
	fields := []field{{"model", encode(t.Model)}}
	var list []json.RawMessage
	for _, tool := range tools {
		list = append(list, object(field{"type", encode("function")}, field{"function", object(
			field{"name", encode(tool.Name)},
			field{"description", encode(tool.Description)},
			field{"parameters", wireSchema(tool.Schema)},
		)}))
	}
	if len(list) > 0 { // an empty list is refused
		fields = append(fields, field{"tools", array(list)})
	}
	return fields, []json.RawMessage{
		object(field{"role", encode("system")}, field{"content", encode(system)}),
		object(field{"role", encode("user")}, field{"content", encode(text)}),
	}
}

// openAIChoice is one item of the choices.
type openAIChoice struct {
	FinishReason string `json:"finish_reason"`
	Message      *struct {
		Content          json.RawMessage `json:"content"`
		ReasoningContent json.RawMessage `json:"reasoning_content"`
		ReasoningDetails json.RawMessage `json:"reasoning_details"`
		ExtraContent     json.RawMessage `json:"extra_content"`
		Refusal          json.RawMessage `json:"refusal"`
		ToolCalls        json.RawMessage `json:"tool_calls"`
	} `json:"message"`
}

// blocked reports whether the choice says that the provider held the answer
// back. An unknown reason does not count: an odd local server must not fail every
// lookup. Some providers write 2 words, so the first one and the last one count:
// "content_filter: RECITATION", "function_call_filter: MALFORMED_FUNCTION_CALL".
func (c openAIChoice) blocked() bool {
	const between = " :"
	first, last := c.FinishReason, c.FinishReason[strings.LastIndexAny(c.FinishReason, between)+1:]
	if end := strings.IndexAny(first, between); end >= 0 {
		first = first[:end]
	}
	for _, reason := range []string{"content_filter", "refusal", "error", "malformed_function_call"} {
		if strings.EqualFold(first, reason) || strings.EqualFold(last, reason) {
			return true
		}
	}
	var refusal string
	return c.Message != nil && json.Unmarshal(c.Message.Refusal, &refusal) == nil && refusal != ""
}

func (o *openAI) read(data []byte) (answer, string) {
	var r struct {
		Choices json.RawMessage `json:"choices"`
		Usage   json.RawMessage `json:"usage"`
	}
	err := json.Unmarshal(data, &r)
	a := answer{usage: openAIUsage(r.Usage)}
	if err != nil {
		return a, unread
	}
	// No request asks for more than one choice.
	var first openAIChoice
	err = jsonlist.Each(r.Choices, func(c openAIChoice) bool { first = c; return false })
	if err != nil {
		return a, unread
	}
	if first.Message == nil {
		if first.blocked() {
			return a, blocked
		}
		return a, unread
	}
	if first.FinishReason == "length" {
		return a, cutOff
	}
	m := first.Message
	toolCalls, calls, ok := o.calls(m.ToolCalls)
	if !ok {
		return a, unread
	}
	if len(calls) == 0 && first.blocked() {
		return a, blocked
	}
	a.calls = calls

	// Some servers want these back: without its reasoning or its signature, the
	// next request is refused. Others refuse a field that they don't know, so
	// nothing else goes back.
	if isNull(m.Content) {
		m.Content = json.RawMessage("null")
	}
	fields := []field{{"role", encode("assistant")}, {"content", m.Content}}
	for _, f := range []field{
		{"reasoning_content", m.ReasoningContent},
		{"reasoning_details", m.ReasoningDetails},
		{"extra_content", m.ExtraContent},
		{"tool_calls", toolCalls},
	} {
		if !isNull(f.value) {
			fields = append(fields, f)
		}
	}
	a.message = object(fields...)
	return a, ""
}

// calls reads the calls of an answer, and returns them as they go back too.
// That is as received, unless an ID is empty, too long or was there before: then
// all calls of the answer get new ones, because a result names its call by the
// ID.
// ok is false for a list that can't be read or has more than maxCalls items.
func (o *openAI) calls(data json.RawMessage) (back json.RawMessage, calls []Call, ok bool) {
	if isNull(data) {
		return nil, nil, true
	}
	if !jsonlist.AtMost(data, maxCalls) {
		return nil, nil, false
	}
	var list []struct {
		ID       string `json:"id"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	}
	if json.Unmarshal(data, &list) != nil {
		return nil, nil, false
	}
	if len(list) == 0 {
		return nil, nil, true
	}
	seen, unique := map[string]bool{}, true
	for _, c := range list {
		unique = unique && c.ID != "" && len(c.ID) <= maxID && !seen[c.ID] && !o.used[c.ID]
		seen[c.ID] = true
		calls = append(calls, Call{ID: c.ID, Name: c.Function.Name, Arguments: c.Function.Arguments})
	}
	if !unique {
		var renamed []json.RawMessage
		err := jsonlist.Each(data, func(call json.RawMessage) bool {
			if ok = string(call) != "null"; !ok {
				return false
			}
			id := o.newID()
			calls[len(renamed)].ID = id
			renamed = append(renamed, withID(call, id))
			return true
		})
		if err != nil || !ok {
			return nil, nil, false
		}
		data = array(renamed)
	}
	for _, c := range calls {
		o.used[c.ID] = true
	}
	return data, calls, true
}

// withID is call, a JSON object, with this ID. All else stays byte for byte: a
// call that is decoded and encoded again can be 6 times as long.
func withID(call json.RawMessage, id string) json.RawMessage {
	var b bytes.Buffer
	b.Grow(len(call) + len(id) + len(`"id":"",`))
	b.WriteString(`{"id":`)
	b.Write(encode(id))
	// No error can come: the call was decoded before.
	d := json.NewDecoder(bytes.NewReader(call))
	_, _ = d.Token()
	var value json.RawMessage
	for d.More() {
		start := d.InputOffset()
		name, err := d.Token()
		if err != nil || d.Decode(&value) != nil {
			break
		}
		if name != "id" {
			b.WriteByte(',')
			b.Write(bytes.TrimLeft(call[start:d.InputOffset()], ", \t\r\n"))
		}
	}
	b.WriteByte('}')
	return b.Bytes()
}

// newID is an ID that no call of the conversation has.
func (o *openAI) newID() string {
	for {
		o.made++
		if id := "call_" + strconv.Itoa(o.made); !o.used[id] {
			return id
		}
	}
}

// results leaves Failed out: the format has no field for it.
func (*openAI) results(results []Result) []json.RawMessage {
	var out []json.RawMessage
	for _, r := range results {
		out = append(out, object(field{"role", encode("tool")}, field{"tool_call_id", encode(r.ID)}, field{"content", encode(r.Text)}))
	}
	return out
}
