// Package openai is a small client for the OpenAI API
// (https://api.openai.com/v1): chat completions with structured output,
// which Pictura uses to plan the storyboard and to read the lettering off
// a drawn page.
package openai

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
	DefaultBaseURL = "https://api.openai.com/v1"
	// DefaultModel at DefaultEffort read 36 drawn pages as well as Muse
	// Spark did (every bubble and caption, the same speakers, the same
	// balloons) in about 9 seconds a page and for a tenth of a cent.
	// Medium effort read no better and took a third longer; with no
	// reasoning at all the word boxes started to slip.
	DefaultModel  = "gpt-6-luna"
	DefaultEffort = "low"
)

// Client talks to the OpenAI API. It answers ChatJSON only: it draws
// nothing and finds no balloons.
type Client struct {
	APIKey  string
	BaseURL string
	Model   string
	Effort  string // reasoning effort; empty leaves it to the model
	// Strict has OpenAI hold the answer to the schema, and sends the schema
	// with its fields in the order the answer is to be written in
	// (pipeline.OrderedSchema). The schema must then require every field.
	Strict bool
	HTTP   *http.Client
	// Backoff is the wait before each retry; its length is how many
	// retries a transient failure (rate limit, overload) gets.
	Backoff []time.Duration
	// Record, when set, is told about every request and its token usage.
	Record usage.Recorder
}

// New returns a client with the default model and effort. A page is read
// in seconds (the slowest of 180 took 24), so the timeout is short: a
// request that hangs should give way to a retry.
func New(apiKey string) *Client {
	return &Client{
		APIKey:  apiKey,
		BaseURL: DefaultBaseURL,
		Model:   DefaultModel,
		Effort:  DefaultEffort,
		HTTP:    &http.Client{Timeout: time.Minute},
		Backoff: []time.Duration{2 * time.Second, 6 * time.Second},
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

type cacheOptions struct {
	Mode string `json:"mode"`
}

type chatRequest struct {
	Model           string         `json:"model"`
	Messages        []message      `json:"messages"`
	ReasoningEffort string         `json:"reasoning_effort,omitempty"`
	ResponseFormat  map[string]any `json:"response_format"`
	PromptCache     cacheOptions   `json:"prompt_cache_options"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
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

// ChatJSON runs one developer+user exchange with a JSON schema response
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
	if c.Strict {
		answer = pipeline.OrderedSchema(schema)
	}
	req := chatRequest{
		Model: c.Model,
		Messages: []message{
			{Role: "developer", Content: system},
			{Role: "user", Content: turn},
		},
		ReasoningEffort: c.Effort,
		ResponseFormat: map[string]any{
			"type": "json_schema",
			"json_schema": map[string]any{
				"name":   schemaName,
				"strict": c.Strict,
				"schema": answer,
			},
		},
		// OpenAI writes every new prompt to its cache and bills that input
		// a quarter more. A page is read once and a script planned once, so
		// nothing would ever read it back: explicit mode with no breakpoint
		// set writes nothing.
		PromptCache: cacheOptions{Mode: "explicit"},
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
		return errors.New("openai: empty completion")
	}
	content := stripFence(resp.Choices[0].Message.Content)
	if err := json.Unmarshal([]byte(content), out); err != nil {
		return fmt.Errorf("openai: model answer is not the expected JSON: %w\n%s", err, truncate(content, 400))
	}
	return nil
}

// transient marks a failure worth another try: the network, a rate limit,
// an overloaded server.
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
		return transient{fmt.Errorf("openai: %w", err)}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return transient{fmt.Errorf("openai: %w", err)}
	}
	if resp.StatusCode >= 300 {
		return failure(resp.StatusCode, data)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("openai: unreadable answer: %w", err)
	}
	return nil
}

// failure turns an HTTP refusal into an error, marking the ones worth
// another try. A 429 for want of credits is not: no retry tops it up.
func failure(status int, data []byte) error {
	var ae struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"error"`
	}
	err := fmt.Errorf("openai: HTTP %d: %s", status, truncate(string(data), 300))
	if json.Unmarshal(data, &ae) == nil && ae.Error.Message != "" {
		err = fmt.Errorf("openai: %s (HTTP %d %s)", ae.Error.Message, status, strings.TrimSpace(ae.Error.Type+" "+ae.Error.Code))
	}
	if ae.Error.Code == "insufficient_quota" || ae.Error.Type == "insufficient_quota" {
		return err
	}
	if status == http.StatusTooManyRequests || status >= 500 {
		return transient{err}
	}
	return err
}

func (c *Client) record(ctx context.Context, call usage.Call, start time.Time, resp *chatResponse, err error) {
	if c.Record == nil {
		return
	}
	call.Provider, call.Duration, call.OK = usage.OpenAI, time.Since(start), err == nil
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
