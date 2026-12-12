package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lrgalego/pictura/internal/pipeline"
	"github.com/lrgalego/pictura/internal/usage"
)

const answer = `{"choices":[{"message":{"content":"{\"lines\":[{\"text\":\"Hello!\"}]}"}}],
"usage":{"prompt_tokens":3333,"completion_tokens":1164,"completion_tokens_details":{"reasoning_tokens":215},"prompt_tokens_details":{"cached_tokens":7,"cache_write_tokens":0}}}`

// server answers each request with the next reply in turn (the last one
// repeats) and keeps what it was sent.
type server struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []map[string]any
	auth   string
}

type reply struct {
	status int
	body   string
}

func serve(t *testing.T, replies ...reply) *server {
	t.Helper()
	s := &server{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(data, &body)
		s.mu.Lock()
		n := len(s.bodies)
		s.bodies, s.auth = append(s.bodies, body), r.Header.Get("Authorization")
		s.mu.Unlock()
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		rp := replies[min(n, len(replies)-1)]
		w.WriteHeader(rp.status)
		_, _ = io.WriteString(w, rp.body)
	}))
	t.Cleanup(s.Close)
	return s
}

func client(s *server) (*Client, *[]usage.Call) {
	c := New("sk-test")
	c.BaseURL = s.URL
	c.Backoff = []time.Duration{time.Millisecond, time.Millisecond}
	var calls []usage.Call
	c.Record = func(_ context.Context, call usage.Call) { calls = append(calls, call) }
	return c, &calls
}

type lettering struct {
	Lines []struct {
		Text string `json:"text"`
	} `json:"lines"`
}

func TestNewDefaults(t *testing.T) {
	c := New("k")
	if c.BaseURL != DefaultBaseURL || c.Model != "gpt-6-luna" || c.Effort != "low" || c.HTTP == nil || len(c.Backoff) == 0 {
		t.Fatalf("defaults: %+v", c)
	}
}

func TestChatJSONReadsAPage(t *testing.T) {
	s := serve(t, reply{200, answer})
	c, calls := client(s)
	var out lettering
	schema := map[string]any{"type": "object"}
	err := c.ChatJSON(context.Background(), "You are a letterer.", "Read the page.", []pipeline.Image{{Label: "The comic page", PNG: []byte("png")}}, "lettering", schema, &out)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Lines) != 1 || out.Lines[0].Text != "Hello!" {
		t.Fatalf("decoded: %+v", out)
	}
	body := s.bodies[0]
	if s.auth != "Bearer sk-test" || body["model"] != "gpt-6-luna" || body["reasoning_effort"] != "low" {
		t.Fatalf("request: auth %q body %v", s.auth, body)
	}
	// The page is read once: nothing may be written to the prompt cache.
	if pc, _ := body["prompt_cache_options"].(map[string]any); pc["mode"] != "explicit" {
		t.Fatalf("prompt cache: %v", body["prompt_cache_options"])
	}
	msgs := body["messages"].([]any)
	if len(msgs) != 2 || msgs[0].(map[string]any)["role"] != "developer" || msgs[0].(map[string]any)["content"] != "You are a letterer." {
		t.Fatalf("messages: %v", msgs)
	}
	parts := msgs[1].(map[string]any)["content"].([]any)
	if len(parts) != 3 || parts[0].(map[string]any)["text"] != "Read the page." || parts[1].(map[string]any)["text"] != "The comic page" {
		t.Fatalf("parts: %v", parts)
	}
	if url := parts[2].(map[string]any)["image_url"].(map[string]any)["url"].(string); url != "data:image/png;base64,cG5n" {
		t.Fatalf("image: %s", url)
	}
	rf := body["response_format"].(map[string]any)
	js := rf["json_schema"].(map[string]any)
	if rf["type"] != "json_schema" || js["name"] != "lettering" || js["strict"] != false || js["schema"] == nil {
		t.Fatalf("response format: %v", rf)
	}
	if len(*calls) != 1 {
		t.Fatalf("calls: %+v", *calls)
	}
	got := (*calls)[0]
	if got.Provider != usage.OpenAI || got.Kind != usage.Chat || got.Model != "gpt-6-luna" || got.Op != "lettering" || !got.OK ||
		got.InputTokens != 3333 || got.OutputTokens != 1164 || got.ReasoningTokens != 215 || got.CachedTokens != 7 {
		t.Fatalf("recorded: %+v", got)
	}
}

func TestChatJSONPlainTurnAndFencedAnswer(t *testing.T) {
	s := serve(t, reply{200, "{\"choices\":[{\"message\":{\"content\":\"```json\\n{\\\"lines\\\":[]}\\n```\"}}]}"})
	c, _ := client(s)
	c.Effort = ""
	var out lettering
	if err := c.ChatJSON(context.Background(), "sys", "user", nil, "lettering", nil, &out); err != nil {
		t.Fatal(err)
	}
	body := s.bodies[0]
	if _, set := body["reasoning_effort"]; set {
		t.Errorf("no effort set, none sent: %v", body)
	}
	if body["messages"].([]any)[1].(map[string]any)["content"] != "user" {
		t.Errorf("a turn without images is plain text: %v", body["messages"])
	}
}

func TestChatJSONRetriesTransientFailures(t *testing.T) {
	s := serve(t,
		reply{429, `{"error":{"message":"Rate limit reached","type":"requests","code":"rate_limit_exceeded"}}`},
		reply{503, `overloaded`},
		reply{200, answer})
	c, calls := client(s)
	var out lettering
	if err := c.ChatJSON(context.Background(), "sys", "user", nil, "lettering", nil, &out); err != nil {
		t.Fatal(err)
	}
	if len(s.bodies) != 3 || len(*calls) != 3 {
		t.Fatalf("requests %d, recorded %d", len(s.bodies), len(*calls))
	}
	if (*calls)[0].OK || !strings.Contains((*calls)[0].Error, "Rate limit reached") || !(*calls)[2].OK {
		t.Fatalf("recorded: %+v", *calls)
	}
}

func TestChatJSONGivesUp(t *testing.T) {
	for name, tc := range map[string]struct {
		replies  []reply
		requests int
		want     string
	}{
		"still busy after every retry":  {[]reply{{500, `{"error":{"message":"The server had an error"}}`}}, 3, "The server had an error"},
		"out of credits is not retried": {[]reply{{429, `{"error":{"message":"You exceeded your current quota","type":"insufficient_quota","code":"insufficient_quota"}}`}}, 1, "exceeded your current quota"},
		"a bad request is not retried":  {[]reply{{400, `{"error":{"message":"Invalid schema","code":"invalid_request"}}`}}, 1, "Invalid schema"},
		"an unreadable refusal":         {[]reply{{404, `nope`}}, 1, "HTTP 404: nope"},
		"no choices":                    {[]reply{{200, `{"choices":[]}`}}, 1, "empty completion"},
		"not the expected JSON":         {[]reply{{200, `{"choices":[{"message":{"content":"sorry, no"}}]}`}}, 1, "not the expected JSON"},
		"an unreadable answer":          {[]reply{{200, `<html>`}}, 1, "unreadable answer"},
	} {
		t.Run(name, func(t *testing.T) {
			s := serve(t, tc.replies...)
			c, _ := client(s)
			var out lettering
			err := c.ChatJSON(context.Background(), "sys", "user", nil, "lettering", nil, &out)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error: %v", err)
			}
			if len(s.bodies) != tc.requests {
				t.Fatalf("requests: %d, want %d", len(s.bodies), tc.requests)
			}
		})
	}
}

func TestChatJSONStopsWhenCancelled(t *testing.T) {
	s := serve(t, reply{503, `busy`})
	c, _ := client(s)
	c.Backoff = []time.Duration{time.Hour}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	var out lettering
	if err := c.ChatJSON(ctx, "sys", "user", nil, "lettering", nil, &out); err != context.Canceled {
		t.Fatalf("error: %v", err)
	}
}

func TestChatJSONNetworkFailure(t *testing.T) {
	s := serve(t, reply{200, answer})
	c, calls := client(s)
	s.Close()
	c.Record = nil // unrecorded clients work too
	var out lettering
	if err := c.ChatJSON(context.Background(), "sys", "user", nil, "lettering", nil, &out); err == nil || !strings.Contains(err.Error(), "openai:") {
		t.Fatalf("error: %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("recorded: %+v", *calls)
	}
}

// A strict client has OpenAI hold the answer to the schema and sends it
// with its fields in the order the answer is to be written in.
func TestChatJSONStrictKeepsTheSchemaOrder(t *testing.T) {
	var raw []byte
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ = io.ReadAll(r.Body)
		_, _ = io.WriteString(w, answer)
	}))
	defer ts.Close()
	c := New("sk-test")
	c.BaseURL, c.Strict = ts.URL, true
	schema := map[string]any{"type": "object", "required": []string{"speakers", "dialogue"}, "additionalProperties": false, "properties": map[string]any{
		"dialogue": map[string]any{"type": "array"}, "speakers": map[string]any{"type": "array"},
	}}
	var out lettering
	if err := c.ChatJSON(context.Background(), "sys", "user", nil, "pages", schema, &out); err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	if !strings.Contains(body, `"strict":true`) || !strings.Contains(body, `"properties":{"speakers":{"type":"array"},"dialogue":{"type":"array"}}`) {
		t.Fatalf("strict request: %s", body)
	}
}
