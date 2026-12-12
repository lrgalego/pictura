package openrouter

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
	c := New("sk-or-test")
	c.BaseURL = s.URL
	c.Backoff = []time.Duration{time.Millisecond}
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
	if c.BaseURL != DefaultBaseURL || c.Model != "anthropic/claude-haiku-5.5" || c.Effort != "low" || c.HTTP == nil || len(c.Backoff) != 1 {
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
	if s.auth != "Bearer sk-or-test" || body["model"] != "anthropic/claude-haiku-5.5" {
		t.Fatalf("request: auth %q body %v", s.auth, body)
	}
	if r, _ := body["reasoning"].(map[string]any); r["effort"] != "low" || len(r) != 1 {
		t.Fatalf("reasoning: %v", body["reasoning"])
	}
	// Only hosts that neither keep nor train on the page may read it.
	if p, _ := body["provider"].(map[string]any); p["data_collection"] != "deny" {
		t.Fatalf("provider: %v", body["provider"])
	}
	if u, _ := body["usage"].(map[string]any); u["include"] != true {
		t.Fatalf("usage: %v", body["usage"])
	}
	msgs := body["messages"].([]any)
	if len(msgs) != 2 || msgs[0].(map[string]any)["role"] != "system" || msgs[0].(map[string]any)["content"] != "You are a letterer." {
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
	if got.Provider != usage.OpenRouter || got.Kind != usage.Chat || got.Model != "anthropic/claude-haiku-5.5" || got.Op != "lettering" || !got.OK ||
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
	if _, set := body["reasoning"]; set {
		t.Errorf("no effort set, none sent: %v", body)
	}
	c.Effort = NoReasoning
	if err := c.ChatJSON(context.Background(), "sys", "user", nil, "lettering", nil, &out); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.bodies[1]["reasoning"].(map[string]any); r["enabled"] != false || len(r) != 1 {
		t.Errorf("no reasoning is asked for by switching it off: %v", s.bodies[1]["reasoning"])
	}
	if body["messages"].([]any)[1].(map[string]any)["content"] != "user" {
		t.Errorf("a turn without images is plain text: %v", body["messages"])
	}
}

func TestChatJSONRetriesTransientFailures(t *testing.T) {
	s := serve(t,
		reply{200, `{"error":{"message":"Rate limit reached upstream","code":429}}`},
		reply{200, answer})
	// A host that breaks off mid-answer is asked again too.
	s2 := serve(t, reply{200, `{"choices":[{"message":{"content":"{\"lines\":[{\"te"},"finish_reason":"error"}]}`}, reply{200, answer})
	c2, _ := client(s2)
	var again lettering
	if err := c2.ChatJSON(context.Background(), "sys", "user", nil, "lettering", nil, &again); err != nil || len(again.Lines) != 1 || len(s2.bodies) != 2 {
		t.Fatalf("broken-off answer: %v, %+v, %d requests", err, again, len(s2.bodies))
	}
	c, calls := client(s)
	var out lettering
	if err := c.ChatJSON(context.Background(), "sys", "user", nil, "lettering", nil, &out); err != nil {
		t.Fatal(err)
	}
	if len(s.bodies) != 2 || len(*calls) != 2 {
		t.Fatalf("requests %d, recorded %d", len(s.bodies), len(*calls))
	}
	if (*calls)[0].OK || !strings.Contains((*calls)[0].Error, "Rate limit reached upstream") || !(*calls)[1].OK {
		t.Fatalf("recorded: %+v", *calls)
	}
}

func TestChatJSONGivesUp(t *testing.T) {
	for name, tc := range map[string]struct {
		replies  []reply
		requests int
		want     string
	}{
		"still busy after the retry":    {[]reply{{502, `{"error":{"message":"The host had an error"}}`}}, 2, "The host had an error"},
		"out of credits is not retried": {[]reply{{402, `{"error":{"message":"Insufficient credits","code":402}}`}}, 1, "Insufficient credits"},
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
	if err := c.ChatJSON(context.Background(), "sys", "user", nil, "lettering", nil, &out); err == nil || !strings.Contains(err.Error(), "openrouter:") {
		t.Fatalf("error: %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("recorded: %+v", *calls)
	}
}

// A strict client asks the host to hold the answer to the schema, in the
// schema's own order, keeps to hosts that take every setting, and says how
// much may be written; an answer cut off at that length is no answer.
func TestChatJSONStrict(t *testing.T) {
	var raw []byte
	reply := `{"choices":[{"message":{"content":"{\"lines\":[]}"},"finish_reason":"stop"}]}`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ = io.ReadAll(r.Body)
		_, _ = io.WriteString(w, reply)
	}))
	defer ts.Close()
	c := New("sk-or-test")
	c.BaseURL, c.Strict, c.MaxTokens = ts.URL, true, 60000
	schema := map[string]any{"type": "object", "required": []string{"speakers", "dialogue"}, "additionalProperties": false, "properties": map[string]any{
		"dialogue": map[string]any{"type": "array"}, "speakers": map[string]any{"type": "array"},
	}}
	var out lettering
	if err := c.ChatJSON(context.Background(), "sys", "user", nil, "pages", schema, &out); err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	for _, want := range []string{`"strict":true`, `"properties":{"speakers":{"type":"array"},"dialogue":{"type":"array"}}`, `"max_tokens":60000`, `"provider":{"data_collection":"deny","require_parameters":true}`} {
		if !strings.Contains(body, want) {
			t.Fatalf("strict request misses %s: %s", want, body)
		}
	}

	c.Strict, c.MaxTokens = false, 0
	if err := c.ChatJSON(context.Background(), "sys", "user", nil, "lettering", schema, &out); err != nil {
		t.Fatal(err)
	}
	if body = string(raw); strings.Contains(body, "max_tokens") || strings.Contains(body, "require_parameters") || !strings.Contains(body, `"strict":false`) || !strings.Contains(body, `"provider":{"data_collection":"deny"}`) {
		t.Fatalf("a page is read as before: %s", body)
	}

	reply = `{"choices":[{"message":{"content":"{\"lines\":[{\"text\":\"Hel"},"finish_reason":"length"}]}`
	if err := c.ChatJSON(context.Background(), "sys", "user", nil, "pages", schema, &out); err == nil || !strings.Contains(err.Error(), "cut off") {
		t.Fatalf("a cut-off answer: %v", err)
	}
}
