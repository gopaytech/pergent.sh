package toolcall

import "encoding/json"

// Usage is a number of tokens. The parts do not overlap: In leaves the cache
// out, and Out leaves the reasoning out. A part is nil when no answer had it.
type Usage struct {
	In, Out                          int64
	CacheRead, CacheWrite, Reasoning *int64
	// Missing says that the model may have used tokens that are not counted
	// here: it got a request whole, and no usage came back. An answer with an
	// error status does not count as such.
	Missing bool
}

// maxTokens is the most that one number of a provider counts for: an absurd one
// must not overflow a sum.
const maxTokens = 1 << 40

func (u *Usage) add(o Usage) {
	u.In += o.In
	u.Out += o.Out
	u.CacheRead = sum(u.CacheRead, o.CacheRead)
	u.CacheWrite = sum(u.CacheWrite, o.CacheWrite)
	u.Reasoning = sum(u.Reasoning, o.Reasoning)
	u.Missing = u.Missing || o.Missing
}

// sum changes neither number: a Usage that a caller got holds them.
func sum(a, b *int64) *int64 {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	n := *a + *b
	return &n
}

// count is a number of a provider, between 0 and maxTokens. It is 0 for nil.
func count(n *int64) int64 {
	if n == nil {
		return 0
	}
	return min(max(*n, 0), maxTokens)
}

// part is count for a number that may be left out.
func part(n *int64) *int64 {
	if n == nil {
		return nil
	}
	c := count(n)
	return &c
}

// openAIUsage reads the usage of an OpenAI answer. prompt_tokens includes the
// cached ones. completion_tokens includes the reasoning, but some servers count
// that on top, and then only the total shows it. Some of those give no count of
// the reasoning at all: it is then what the total has more.
func openAIUsage(data json.RawMessage) Usage {
	var r struct {
		Prompt     *int64 `json:"prompt_tokens"`
		Completion *int64 `json:"completion_tokens"`
		Total      *int64 `json:"total_tokens"`
		PromptOf   struct {
			Cached *int64 `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
		CompletionOf struct {
			Reasoning *int64 `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
	}
	if json.Unmarshal(data, &r) != nil || (r.Prompt == nil && r.Completion == nil) {
		return Usage{Missing: true}
	}
	prompt, completion := count(r.Prompt), count(r.Completion)
	if rest := count(r.Total) - prompt - completion; r.CompletionOf.Reasoning == nil && rest > 0 {
		r.CompletionOf.Reasoning = &rest
	}
	reasoning := count(r.CompletionOf.Reasoning)
	u := Usage{In: max(prompt-count(r.PromptOf.Cached), 0), Out: completion,
		CacheRead: part(r.PromptOf.Cached), Reasoning: part(r.CompletionOf.Reasoning)}
	if count(r.Total) < prompt+completion+reasoning {
		u.Out = max(completion-reasoning, 0)
	}
	return u
}

// anthropicUsage reads the usage of an Anthropic answer. input_tokens leaves
// the cache out, and output_tokens includes the thinking.
func anthropicUsage(data json.RawMessage) Usage {
	var r struct {
		Input      *int64 `json:"input_tokens"`
		Output     *int64 `json:"output_tokens"`
		CacheRead  *int64 `json:"cache_read_input_tokens"`
		CacheWrite *int64 `json:"cache_creation_input_tokens"`
		OutputOf   struct {
			Thinking *int64 `json:"thinking_tokens"`
		} `json:"output_tokens_details"`
	}
	if json.Unmarshal(data, &r) != nil || (r.Input == nil && r.Output == nil) {
		return Usage{Missing: true}
	}
	return Usage{In: count(r.Input), Out: max(count(r.Output)-count(r.OutputOf.Thinking), 0),
		CacheRead: part(r.CacheRead), CacheWrite: part(r.CacheWrite), Reasoning: part(r.OutputOf.Thinking)}
}
