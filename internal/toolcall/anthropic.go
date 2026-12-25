package toolcall

import (
	"encoding/json"
	"strings"

	"github.com/gopaytech/pergent.sh/internal/jsonlist"
)

// anthropicOutput is the most tokens of an answer, thinking included. The
// format requires a limit.
const anthropicOutput = 16000

// anthropic is the format of /v1/messages.
type anthropic struct{}

func (anthropic) head(t Target, system, text string, tools []Tool) ([]field, []json.RawMessage) {
	limit := anthropicOutput
	if t.MaxOutput > 0 {
		limit = min(limit, t.MaxOutput)
	}
	fields := []field{{"model", encode(t.Model)}, {"max_tokens", encode(limit)}, {"system", encode(system)}}
	var list []json.RawMessage
	for _, tool := range tools {
		list = append(list, object(
			field{"name", encode(tool.Name)},
			field{"description", encode(tool.Description)},
			field{"input_schema", wireSchema(tool.Schema)},
		))
	}
	if len(list) > 0 {
		fields = append(fields, field{"tools", array(list)})
	}
	return fields, []json.RawMessage{object(field{"role", encode("user")}, field{"content", encode(text)})}
}

func (anthropic) read(data []byte) (answer, string) {
	var r struct {
		Content    json.RawMessage `json:"content"`
		StopReason string          `json:"stop_reason"`
		Usage      json.RawMessage `json:"usage"`
	}
	err := json.Unmarshal(data, &r)
	a := answer{usage: anthropicUsage(r.Usage)}
	refused := err == nil && strings.EqualFold(r.StopReason, "refusal")
	if refused && isNull(r.Content) {
		return a, blocked
	}
	var blocks []struct {
		Type  string          `json:"type"`
		ID    string          `json:"id"`
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	}
	if err != nil || isNull(r.Content) || !jsonlist.AtMost(r.Content, maxCalls) || json.Unmarshal(r.Content, &blocks) != nil {
		return a, unread
	}
	if r.StopReason == "max_tokens" || r.StopReason == "model_context_window_exceeded" {
		return a, cutOff
	}
	seen := map[string]bool{}
	for _, b := range blocks {
		if b.Type != "tool_use" {
			continue
		}
		// The content goes back unchanged, so a bad ID can't be replaced.
		if b.ID == "" || len(b.ID) > maxID || seen[b.ID] {
			return a, unread
		}
		seen[b.ID] = true
		a.calls = append(a.calls, Call{ID: b.ID, Name: b.Name, Arguments: string(b.Input)})
	}
	if refused && len(a.calls) == 0 {
		return a, blocked
	}
	// Byte for byte: a thinking block has a signature.
	a.message = object(field{"role", encode("assistant")}, field{"content", r.Content})
	return a, ""
}

// results is one message for all results: the format wants them together.
func (anthropic) results(results []Result) []json.RawMessage {
	var blocks []json.RawMessage
	for _, r := range results {
		block := []field{{"type", encode("tool_result")}, {"tool_use_id", encode(r.ID)}, {"content", encode(r.Text)}}
		if r.Failed {
			block = append(block, field{"is_error", encode(true)})
		}
		blocks = append(blocks, object(block...))
	}
	return []json.RawMessage{object(field{"role", encode("user")}, field{"content", array(blocks)})}
}
