package ollama

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

type Client struct {
	url         string
	model       string
	numCtx      int
	numPredict  int
	temperature float64
	think       any
	http        *http.Client
}

func New(url, model string, numCtx, numPredict int, temperature float64, think any, timeout time.Duration) *Client {
	return &Client{
		url:         url,
		model:       model,
		numCtx:      numCtx,
		numPredict:  numPredict,
		temperature: temperature,
		think:       think,
		http:        &http.Client{Timeout: timeout},
	}
}

func (c *Client) Model() string { return c.model }

func (c *Client) NumCtx() int { return c.numCtx }

func (c *Client) WithThink(think any) *Client {
	cp := *c
	cp.think = think
	return &cp
}

func (c *Client) WithTemperature(t float64) *Client {
	cp := *c
	cp.temperature = t
	return &cp
}

func (c *Client) WithModel(model string, think any) *Client {
	cp := *c
	cp.model = model
	if think != nil {
		cp.think = think
	}
	return &cp
}

func (c *Client) WithPredict(n int) *Client {
	cp := *c
	cp.numPredict = n
	return &cp
}

func (c *Client) WithNumCtx(n int) *Client {
	cp := *c
	cp.numCtx = n
	return &cp
}

func (c *Client) WithMinPredict(n int) *Client {
	if c.numPredict >= n {
		return c
	}
	cp := *c
	cp.numPredict = n
	return &cp
}

func (c *Client) WithLowThink() *Client {
	if s, ok := c.think.(string); ok && s != "" {
		return c.WithThink("low")
	}
	return c.WithThink(false)
}

type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	Thinking   string     `json:"thinking,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolName   string     `json:"tool_name,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type ToolCall struct {
	ID       string `json:"id,omitempty"`
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

type Tool struct {
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
}

type ToolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type chatRequest struct {
	Model     string          `json:"model"`
	Messages  []Message       `json:"messages"`
	Tools     []Tool          `json:"tools,omitempty"`
	Stream    bool            `json:"stream"`
	Format    json.RawMessage `json:"format,omitempty"`
	Think     any             `json:"think,omitempty"`
	KeepAlive string          `json:"keep_alive"`
	Options   map[string]any  `json:"options"`
}

type chatResponse struct {
	Message            Message `json:"message"`
	Done               bool    `json:"done"`
	DoneReason         string  `json:"done_reason"`
	Error              string  `json:"error"`
	PromptEvalCount    int     `json:"prompt_eval_count"`
	EvalCount          int     `json:"eval_count"`
	TotalDuration      int64   `json:"total_duration"`
	LoadDuration       int64   `json:"load_duration"`
	PromptEvalDuration int64   `json:"prompt_eval_duration"`
	EvalDuration       int64   `json:"eval_duration"`
}

type Usage struct {
	PromptTokens int
	OutputTokens int
	Duration     time.Duration
	Load         time.Duration
	Truncated    bool
}

func (u *Usage) Add(o Usage) {
	u.PromptTokens = max(u.PromptTokens, o.PromptTokens)
	u.OutputTokens += o.OutputTokens
	u.Duration += o.Duration
	u.Load += o.Load
	u.Truncated = o.Truncated
}

type Call struct {
	Pass         string        `json:"pass"`
	Model        string        `json:"model"`
	Start        time.Time     `json:"start"`
	Wall         time.Duration `json:"wall"`
	Total        time.Duration `json:"total"`
	Load         time.Duration `json:"load"`
	PromptEval   time.Duration `json:"prompt_eval"`
	Eval         time.Duration `json:"eval"`
	PromptTokens int           `json:"prompt_tokens"`
	OutputTokens int           `json:"output_tokens"`
	Truncated    bool          `json:"truncated,omitempty"`
	Error        string        `json:"error,omitempty"`
}

type Recorder struct {
	mu    sync.Mutex
	calls []Call
}

func (r *Recorder) add(c Call) {
	r.mu.Lock()
	r.calls = append(r.calls, c)
	r.mu.Unlock()
}

func (r *Recorder) Calls() []Call {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Call{}, r.calls...)
}

type recorderKey struct{}

type passKey struct{}

func WithRecorder(ctx context.Context, r *Recorder) context.Context {
	return context.WithValue(ctx, recorderKey{}, r)
}

func WithPass(ctx context.Context, pass string) context.Context {
	return context.WithValue(ctx, passKey{}, pass)
}

func record(ctx context.Context, c Call) {
	r, _ := ctx.Value(recorderKey{}).(*Recorder)
	if r == nil {
		return
	}
	c.Pass, _ = ctx.Value(passKey{}).(string)
	r.add(c)
}

func (c *Client) Chat(ctx context.Context, messages []Message, tools []Tool, format json.RawMessage) (Message, Usage, error) {
	start := time.Now()
	msg, u, out, err := c.chat(ctx, messages, tools, format)
	call := Call{Model: c.model, Start: start, Wall: time.Since(start), Total: u.Duration, Load: u.Load, PromptTokens: u.PromptTokens, OutputTokens: u.OutputTokens, Truncated: u.Truncated}
	if out != nil {
		call.PromptEval, call.Eval = time.Duration(out.PromptEvalDuration), time.Duration(out.EvalDuration)
	}
	if err != nil {
		call.Error = err.Error()
	}
	record(ctx, call)
	return msg, u, err
}

func (c *Client) chat(ctx context.Context, messages []Message, tools []Tool, format json.RawMessage) (Message, Usage, *chatResponse, error) {
	req := chatRequest{
		Model:     c.model,
		Messages:  messages,
		Tools:     tools,
		Format:    format,
		Think:     c.think,
		KeepAlive: "15m",
		Options: map[string]any{
			"num_ctx":     c.numCtx,
			"num_predict": c.numPredict,
			"temperature": c.temperature,
		},
	}
	body, err := json.Marshal(req)
	if err != nil {
		return Message{}, Usage{}, nil, err
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url+"/api/chat", bytes.NewReader(body))
	if err != nil {
		return Message{}, Usage{}, nil, err
	}
	hr.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(hr)
	if err != nil {
		return Message{}, Usage{}, nil, fmt.Errorf("ollama: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 50<<20))
	if err != nil {
		return Message{}, Usage{}, nil, err
	}
	var out chatResponse
	if err := json.Unmarshal(data, &out); err != nil {
		return Message{}, Usage{}, nil, fmt.Errorf("ollama: %d %s", resp.StatusCode, truncate(string(data), 300))
	}
	if out.Error != "" {
		return Message{}, Usage{}, nil, fmt.Errorf("ollama: %s", out.Error)
	}
	if resp.StatusCode >= 300 {
		return Message{}, Usage{}, nil, fmt.Errorf("ollama: status %d", resp.StatusCode)
	}
	u := Usage{
		PromptTokens: out.PromptEvalCount,
		OutputTokens: out.EvalCount,
		Duration:     time.Duration(out.TotalDuration),
		Load:         time.Duration(out.LoadDuration),
		Truncated:    out.DoneReason == "length",
	}
	return out.Message, u, &out, nil
}

func (c *Client) Models(ctx context.Context) ([]string, error) {
	hr, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url+"/api/tags", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(hr)
	if err != nil {
		return nil, fmt.Errorf("ollama: %w", err)
	}
	defer resp.Body.Close()
	var out struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("ollama: %w", err)
	}
	names := make([]string, 0, len(out.Models))
	for _, m := range out.Models {
		names = append(names, m.Name)
	}
	return names, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
