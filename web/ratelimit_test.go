package web

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// A key gets its burst at once, then one more attempt per interval.
func TestLoginLimiterBurstThenRefill(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	l := newLoginLimiter(12*time.Second, 3)
	l.nowFn = func() time.Time { return now }

	for i := 1; i <= 3; i++ {
		if !l.allow("k") {
			t.Fatalf("attempt %d refused inside the burst", i)
		}
	}
	if l.allow("k") {
		t.Fatal("attempt 4 allowed with the burst spent")
	}
	if !l.allow("other") {
		t.Fatal("one key's spent burst refused a different key")
	}

	now = now.Add(11 * time.Second)
	if l.allow("k") {
		t.Fatal("allowed before a full interval had passed")
	}
	now = now.Add(2 * time.Second)
	if !l.allow("k") {
		t.Fatal("refused after an interval had passed")
	}
	if l.allow("k") {
		t.Fatal("one interval refilled more than one attempt")
	}
}

// An empty key (no username typed) and a nil limiter never refuse.
func TestLoginLimiterEmptyKeyAndNil(t *testing.T) {
	l := newLoginLimiter(time.Hour, 1)
	for i := 0; i < 5; i++ {
		if !l.allow("") {
			t.Fatal("empty key was limited")
		}
	}
	var none *loginLimiter
	if !none.allow("k") {
		t.Fatal("nil limiter refused")
	}
}

// The map is bounded: idle keys are dropped to make room, and when every
// key is active a new one is refused rather than stored.
func TestLoginLimiterIsBounded(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	l := newLoginLimiter(time.Second, 1)
	l.maxKeys = 3
	l.nowFn = func() time.Time { return now }

	for i := 0; i < 3; i++ {
		l.allow(fmt.Sprintf("k%d", i))
	}
	if l.allow("flood") {
		t.Fatal("a fourth active key was accepted past maxKeys")
	}
	if len(l.entries) != 3 {
		t.Fatalf("entries = %d, want 3", len(l.entries))
	}

	now = now.Add(l.idleTTL + time.Second)
	if !l.allow("later") {
		t.Fatal("idle keys were not pruned to make room")
	}
	if len(l.entries) != 1 {
		t.Fatalf("entries after prune = %d, want 1", len(l.entries))
	}
}

func TestClientIP(t *testing.T) {
	cases := []struct{ name, header, remote, want string }{
		{"cloudflare header wins", "203.0.113.9", "172.18.0.3:5555", "203.0.113.9"},
		{"header is trimmed", "  2001:db8::1 ", "172.18.0.3:5555", "2001:db8::1"},
		{"no header: remote host", "", "192.0.2.4:4321", "192.0.2.4"},
		{"no header: ipv6 remote", "", "[2001:db8::2]:443", "2001:db8::2"},
		{"remote without a port", "", "192.0.2.5", "192.0.2.5"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/login", nil)
			r.RemoteAddr = tc.remote
			if tc.header != "" {
				r.Header.Set("CF-Connecting-IP", tc.header)
			}
			if got := clientIP(r); got != tc.want {
				t.Errorf("clientIP = %q, want %q", got, tc.want)
			}
		})
	}
}

// loginFrom posts the login form as if it had come through Cloudflare from ip.
func (e *env) loginFrom(ip, username, password string, hx bool) (*http.Response, string) {
	e.t.Helper()
	form := url.Values{"username": {username}, "password": {password}}
	req, _ := http.NewRequest("POST", e.srv.URL+"/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("CF-Connecting-IP", ip)
	e.hx(req, hx)
	resp, err := e.client.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

// One address gets ten attempts, whatever usernames it tries; the eleventh
// is refused with 429 and a Retry-After, and another address is unaffected.
func TestLoginIsLimitedPerIP(t *testing.T) {
	e := newEnv(t)
	e.signup("lucas")
	e.post("/logout", nil, false)

	for i := 1; i <= 10; i++ {
		resp, _ := e.loginFrom("203.0.113.7", fmt.Sprintf("nobody%d", i), "x", false)
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("attempt %d = %d, want 422", i, resp.StatusCode)
		}
	}
	resp, body := e.loginFrom("203.0.113.7", "nobody11", "x", false)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("attempt 11 = %d, want 429", resp.StatusCode)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Error("429 without a Retry-After header")
	}
	if !strings.Contains(body, "Too many sign-in attempts") {
		t.Errorf("the page does not say why:\n%s", body)
	}

	// Even the right password is refused while the address is limited.
	resp, _ = e.loginFrom("203.0.113.7", "lucas", "correct-horse", false)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("correct login from a limited address = %d, want 429", resp.StatusCode)
	}
	// Someone else signs in as usual.
	resp, _ = e.loginFrom("198.51.100.20", "lucas", "correct-horse", false)
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("login from another address = %d, want 303", resp.StatusCode)
	}
}

// One account gets ten attempts no matter how many addresses they come
// from. The username is compared the way login compares it: lowercased.
func TestLoginIsLimitedPerUsername(t *testing.T) {
	e := newEnv(t)
	e.signup("lucas")
	e.post("/logout", nil, false)

	for i := 1; i <= 10; i++ {
		name := "Victim"
		if i%2 == 0 {
			name = " victim "
		}
		resp, _ := e.loginFrom(fmt.Sprintf("203.0.113.%d", i), name, "x", false)
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("attempt %d = %d, want 422", i, resp.StatusCode)
		}
	}
	resp, _ := e.loginFrom("203.0.113.200", "victim", "x", false)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("attempt 11 on one username = %d, want 429", resp.StatusCode)
	}
	// A different account from a fresh address is fine.
	resp, _ = e.loginFrom("203.0.113.201", "lucas", "correct-horse", false)
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("another account = %d, want 303", resp.StatusCode)
	}
}

// The login form posts through htmx. A refusal there is the design system's
// error (a toast with the message and no retry button), not a swapped form.
func TestLoginLimitAnswersHtmxWithAnError(t *testing.T) {
	e := newEnv(t)
	for i := 1; i <= 10; i++ {
		e.loginFrom("203.0.113.9", fmt.Sprintf("nobody%d", i), "x", true)
	}
	resp, _ := e.loginFrom("203.0.113.9", "nobody11", "x", true)
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("attempt 11 = %d (Retry-After %q), want 429", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	var said map[string]struct {
		Title, Message string
		NoRetry        bool
	}
	if err := json.Unmarshal([]byte(resp.Header.Get("HX-Trigger")), &said); err != nil {
		t.Fatalf("HX-Trigger is not the ds:error payload: %v (%q)", err, resp.Header.Get("HX-Trigger"))
	}
	if f := said["ds:error"]; !strings.Contains(f.Message, "Too many sign-in attempts") || !f.NoRetry {
		t.Errorf("ds:error = %+v", f)
	}
}
