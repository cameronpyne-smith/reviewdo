package review

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/cameronpyne-smith/reviewdo/internal/ollama"
)

type Repo interface {
	ReadFile(ctx context.Context, path string) (string, error)
	Outline(ctx context.Context, path string) (string, error)
}

type Stats struct {
	ollama.Usage
	Rounds int
}

func (s *Stats) Merge(o Stats) {
	s.Usage.Add(o.Usage)
	s.Rounds += o.Rounds
}

func extractJSON(raw string) string {
	s := strings.TrimSpace(raw)
	if i := strings.Index(s, "</think>"); i >= 0 {
		s = strings.TrimSpace(s[i+len("</think>"):])
	}
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '{'); i > 0 {
		s = s[i:]
	}
	return s
}

func RunSingle(ctx context.Context, llm *ollama.Client, system, user string, schema json.RawMessage) (json.RawMessage, Stats, error) {
	var st Stats
	messages := []ollama.Message{
		{Role: "system", Content: system},
		{Role: "user", Content: user},
	}
	var raw json.RawMessage
	for _, client := range []*ollama.Client{llm, llm.WithLowThink(), llm.WithThink(false)} {
		msg, u, err := client.Chat(ctx, messages, nil, schema)
		if err != nil {
			return nil, st, err
		}
		st.Usage.Add(u)
		st.Rounds++
		raw = json.RawMessage(extractJSON(msg.Content))
		if !u.Truncated && json.Valid(raw) {
			break
		}
	}
	return raw, st, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
