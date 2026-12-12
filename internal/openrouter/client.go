// Package openrouter is a small client for OpenRouter
// (https://openrouter.ai/api/v1), which serves many makers' models from
// whichever host has them: chat completions with structured output, which
// Pictura uses as the stand-in when OpenAI cannot plan a storyboard or
// read a page.
package openrouter

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/lrgalego/pictura/internal/pipeline"
	"github.com/lrgalego/pictura/internal/usage"
)

const (
	DefaultBaseURL = "https://openrouter.ai/api/v1"
	// DefaultModel at DefaultEffort, asked for its word boxes in pixels
	// (pipeline.Letterer.Pixels), read 36 drawn pages three times as well
	// as GPT-6 Luna: 0 to 2 lines of 172 missed, 96% of the lines on the
	// right balloon, in about 6.5 seconds a page and with no failed page.
	// On 16 denser pages it missed 5 short shouts of 122 lines. Gemma 4,
	// the cheaper candidate, lost whole pages to its hosts now and then.
	DefaultModel  = "anthropic/claude-haiku-5.5"
	DefaultEffort = "low"

	// NoReasoning as the effort turns the model's reasoning off.
	NoReasoning = "none"
)

// Client talks to OpenRouter. It answers ChatJSON only.
type Client struct {
	APIKey  string
	BaseURL string
	Model   string
	Effort  string // reasoning effort, or NoReasoning; empty leaves it to the model
	// Strict asks the host to hold the answer to the schema, sends the
	// schema with its fields in the order the answer is to be written in
	// (pipeline.OrderedSchema), and keeps to hosts that take every setting
	// of the request.
	Strict bool
	// MaxTokens is the most a host may write, reasoning included; zero
	// leaves it to the host, and some stop a long answer short.
	MaxTokens int
	HTTP      *http.Client
	// Backoff is the wait before each retry; its length is how many
	// retries a transient failure (rate limit, overload) gets.
	Backoff []time.Duration
	// Record, when set, is told about every request and its token usage.
	Record usage.Recorder
}

// New returns a client with the default model and effort. The slowest of
// some 200 pages took 26 seconds; the timeout cuts a hung request off so
// the retry can reach another host.
func New(apiKey string) *Client {
	return &Client{
		APIKey:  apiKey,
		BaseURL: DefaultBaseURL,
		Model:   DefaultModel,
		Effort:  DefaultEffort,
		HTTP:    &http.Client{Timeout: time.Minute},
		Backoff: []time.Duration{3 * time.Second},
	}
}

type message struct {
	Role    string `json:"role"`
	Content any    `json:"content"` // string, or []part for multimodal turns
}

type part struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *imageURL `json:"image_url,omitempty"`
}

type imageURL struct {
	URL string `json:"url"`
}

type chatRequest struct {
	Model          string          `json:"model"`
	Messages       []message       `json:"messages"`
	Reasoning      map[string]any  `json:"reasoning,omitempty"`
	MaxTokens      int             `json:"max_tokens,omitempty"`
	ResponseFormat map[string]any  `json:"response_format"`
	Provider       map[string]any  `json:"provider"`
	Usage          map[string]bool `json:"usage"`
}

type apiError struct {
	Code    any    `json:"code"` // a number, or a word
	Message string `json:"message"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	// Error can ride along with HTTP 200: the host behind OpenRouter failed.
	Error *apiError `json:"error"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		Completion       *struct {
			Reasoning int `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
		Prompt *struct {
			Cached int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
}

// ChatJSON runs one system+user exchange with a JSON schema response
// format and decodes the answer into out. Images (PNG) are appended to
// the user turn, each introduced by its label.
func (c *Client) ChatJSON(ctx context.Context, system, user string, images []pipeline.Image, schemaName string, schema map[string]any, out any) error {
	var turn any = user
	if len(images) > 0 {
		parts := []part{{Type: "text", Text: user}}
		for _, img := range images {
			parts = append(parts,
				part{Type: "text", Text: img.Label},
				part{Type: "image_url", ImageURL: &imageURL{URL: "data:image/png;base64," + base64.StdEncoding.EncodeToString(img.PNG)}},
			)
		}
		turn = parts
	}
	var answer any = schema
	// Only hosts that do not keep or train on what they are sent.
	provider := map[string]any{"data_collection": "deny"}
	if c.Strict {
		answer = pipeline.OrderedSchema(schema)
		provider["require_parameters"] = true
	}
	req := chatRequest{
		Model: c.Model,
		Messages: []message{
			{Role: "system", Content: system},
			{Role: "user", Content: turn},
		},
		ResponseFormat: map[string]any{
			"type": "json_schema",
			"json_schema": map[string]any{
				"name":   schemaName,
				"strict": c.Strict,
				"schema": answer,
			},
		},
		MaxTokens: c.MaxTokens,
		Provider:  provider,
		Usage:     map[string]bool{"include": true},
	}
	switch c.Effort {
	case "":
	case NoReasoning:
		req.Reasoning = map[string]any{"enabled": false}
	default:
		req.Reasoning = map[string]any{"effort": c.Effort}
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return err
	}
	var resp chatResponse
	for attempt := 0; ; attempt++ {
		resp = chatResponse{}
		err = c.post(ctx, payload, &resp, usage.Call{Kind: usage.Chat, Model: c.Model, Op: schemaName})
		var t transient
		if err == nil || !errors.As(err, &t) || attempt >= len(c.Backoff) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(c.Backoff[attempt]):
		}
	}
	if err != nil {
		return err
	}
	if len(resp.Choices) == 0 {
		return errors.New("openrouter: empty completion")
	}
	if resp.Choices[0].FinishReason == "length" {
		return errors.New("openrouter: the answer was cut off at the host's length limit")
	}
	content := stripFence(resp.Choices[0].Message.Content)
	if err := json.Unmarshal([]byte(content), out); err != nil {
		return fmt.Errorf("openrouter: model answer is not the expected JSON: %w\n%s", err, truncate(content, 400))
	}
	return nil
}

// transient marks a failure worth another try: the network, a rate limit,
// a host that is down.
type transient struct{ error }

func (t transient) Unwrap() error { return t.error }

// post sends one request and decodes the answer into out; every attempt is
// reported to Record with the tokens it was billed.
func (c *Client) post(ctx context.Context, payload []byte, out *chatResponse, call usage.Call) (err error) {
	start := time.Now()
	defer func() { c.record(ctx, call, start, out, err) }()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/chat/completions", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return transient{fmt.Errorf("openrouter: %w", err)}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return transient{fmt.Errorf("openrouter: %w", err)}
	}
	if resp.StatusCode >= 300 {
		return failure(resp.StatusCode, data)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("openrouter: unreadable answer: %w", err)
	}
	if out.Error != nil && len(out.Choices) == 0 {
		// The host behind OpenRouter failed; another may answer.
		return transient{fmt.Errorf("openrouter: %s (%v)", out.Error.Message, out.Error.Code)}
	}
	if len(out.Choices) > 0 && out.Choices[0].FinishReason == "error" {
		// The host broke off mid-answer, leaving half a reading.
		return transient{errors.New("openrouter: the host broke off mid-answer")}
	}
	return nil
}

// failure turns an HTTP refusal into an error, marking the ones worth
// another try. Out of credits (402) is not: no retry tops it up.
func failure(status int, data []byte) error {
	var ae struct {
		Error apiError `json:"error"`
	}
	err := fmt.Errorf("openrouter: HTTP %d: %s", status, truncate(string(data), 300))
	if json.Unmarshal(data, &ae) == nil && ae.Error.Message != "" {
		err = fmt.Errorf("openrouter: %s (HTTP %d)", ae.Error.Message, status)
	}
	if status == http.StatusTooManyRequests || status == http.StatusRequestTimeout || status >= 500 {
		return transient{err}
	}
	return err
}

func (c *Client) record(ctx context.Context, call usage.Call, start time.Time, resp *chatResponse, err error) {
	if c.Record == nil {
		return
	}
	call.Provider, call.Duration, call.OK = usage.OpenRouter, time.Since(start), err == nil
	if err != nil {
		call.Error = err.Error()
	}
	if u := resp.Usage; u != nil {
		call.InputTokens, call.OutputTokens = u.PromptTokens, u.CompletionTokens
		if u.Completion != nil {
			call.ReasoningTokens = u.Completion.Reasoning
		}
		if u.Prompt != nil {
			call.CachedTokens = u.Prompt.Cached
		}
	}
	c.Record(ctx, usage.Stamp(ctx, call))
}

func stripFence(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```") {
		s = strings.TrimPrefix(s, "```json")
		s = strings.TrimPrefix(s, "```")
		s = strings.TrimSuffix(strings.TrimSpace(s), "```")
	}
	return strings.TrimSpace(s)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
