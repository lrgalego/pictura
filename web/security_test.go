package web

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lrgalego/pictura/internal/jobs"
	"github.com/lrgalego/pictura/internal/pipeline"
	"github.com/lrgalego/pictura/internal/store"
)

func TestSecurityHeadersAndCacheControl(t *testing.T) {
	e := newEnv(t)
	e.signup("headers")

	req, _ := http.NewRequest(http.MethodGet, e.srv.URL+"/stories", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	wantHeaders := map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "strict-origin-when-cross-origin",
		"Cache-Control":          "private, no-store",
	}
	for k, want := range wantHeaders {
		if got := resp.Header.Get(k); got != want {
			t.Errorf("header %s = %q, want %q", k, got, want)
		}
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "object-src 'none'") {
		t.Errorf("unexpected CSP: %q", csp)
	}
	if pp := resp.Header.Get("Permissions-Policy"); !strings.Contains(pp, "camera=()") {
		t.Errorf("unexpected Permissions-Policy: %q", pp)
	}
	if hsts := resp.Header.Get("Strict-Transport-Security"); !strings.Contains(hsts, "max-age=") {
		t.Errorf("missing HSTS over HTTPS: %q", hsts)
	}
}

func TestRequireSameOriginCSRF(t *testing.T) {
	e := newEnv(t)
	e.signup("csrfuser")

	postWith := func(headers map[string]string) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/stories/draft", nil)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := e.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}

	u, _ := url.Parse(e.srv.URL)
	sameOrigin := u.Scheme + "://" + u.Host

	cases := []struct {
		name    string
		headers map[string]string
		want    int
	}{
		{"cross-site Sec-Fetch-Site", map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"same-site subdomain Sec-Fetch-Site", map[string]string{"Sec-Fetch-Site": "same-site"}, http.StatusForbidden},
		{"foreign Origin", map[string]string{"Origin": "https://evil.example"}, http.StatusForbidden},
		{"null Origin", map[string]string{"Origin": "null"}, http.StatusForbidden},
		{"non-http Origin", map[string]string{"Origin": "javascript://evil.example"}, http.StatusForbidden},
		{"foreign Referer", map[string]string{"Referer": "https://evil.example/page"}, http.StatusForbidden},
		{"same-origin Sec-Fetch-Site + Origin", map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": sameOrigin}, http.StatusNoContent},
		{"same-origin Referer", map[string]string{"Referer": sameOrigin + "/stories/new"}, http.StatusNoContent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := postWith(tc.headers); got != tc.want {
				t.Fatalf("status = %d, want %d", got, tc.want)
			}
		})
	}
	if sameOriginHost("https://example.com", "", false) {
		t.Fatal("empty host must be rejected")
	}
	if sameOriginHost("http://pictura.fun", "pictura.fun", true) {
		t.Fatal("http origin on HTTPS request must be rejected")
	}
	if !sameOriginHost("https://pictura.fun", "pictura.fun", true) {
		t.Fatal("https same-origin on HTTPS request must be allowed")
	}
	// Scheme downgrade header check through middleware.
	if got := postWith(map[string]string{"X-Forwarded-Proto": "https", "Origin": "http://" + u.Host}); got != http.StatusForbidden {
		t.Fatalf("http origin over X-Forwarded-Proto: https = %d, want 403", got)
	}
}

func TestOpenRedirectPrevented(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"/stories", "/stories"},
		{"/stories/1/book?x=1", "/stories/1/book?x=1"},
		{"//evil.com", ""},
		{"/\\evil.com", ""},
		{"https://evil.com", ""},
		{"/stories\r\nLocation: https://evil.com", ""},
		{"/stories\x7f", ""},
	}
	for _, tc := range cases {
		if got := safeNext(tc.in); got != tc.want {
			t.Errorf("safeNext(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	e := newEnv(t)
	e.signup("redir")
	e.post("/logout", nil, false)

	// GET /login?next=//evil.com must not embed the unsafe redirect target.
	_, body := e.get("/login?next=//evil.com")
	if strings.Contains(body, "//evil.com") {
		t.Fatalf("unsafe next reflected into login form")
	}

	// POST /login with next=//evil.com must land on /stories, not //evil.com.
	resp, _ := e.post("/login", url.Values{"username": {"redir"}, "password": {"correct-horse"}, "next": {"//evil.com"}}, false)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/stories" {
		t.Fatalf("login redirect = %d %q, want 303 /stories", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestSignupRateLimitAndPasswordBounds(t *testing.T) {
	e := newEnv(t)

	// Password over 72 bytes returns 422, not 500.
	resp, body := e.post("/signup", url.Values{
		"username":     {"longpass"},
		"display_name": {strings.Repeat("A", 120)},
		"password":     {strings.Repeat("p", 73)},
	}, false)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "72") {
		t.Fatalf("overlong password = %d, want 422 mentioning 72", resp.StatusCode)
	}

	// Per-IP signup limiter kicks in after 5 attempts from one IP.
	signupFrom := func(ip, user string, hx bool) (*http.Response, string) {
		form := url.Values{"username": {user}, "password": {"password123"}}
		req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/signup", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("CF-Connecting-IP", ip)
		e.hx(req, hx)
		r, err := e.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		return r, string(b)
	}
	for i := 1; i <= 5; i++ {
		r, _ := signupFrom("198.51.100.9", fmt.Sprintf("flood%d", i), false)
		if r.StatusCode == http.StatusTooManyRequests {
			t.Fatalf("attempt %d rate limited too early", i)
		}
	}
	r, body := signupFrom("198.51.100.9", "flood6", false)
	if r.StatusCode != http.StatusTooManyRequests || r.Header.Get("Retry-After") == "" || !strings.Contains(body, "Too many sign-up attempts") {
		t.Fatalf("attempt 6 = %d %q", r.StatusCode, r.Header.Get("Retry-After"))
	}
	rhx, _ := signupFrom("198.51.100.9", "flood7", true)
	if rhx.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("htmx signup 429 = %d", rhx.StatusCode)
	}

	// Display name is trimmed to maxDisplayRunes on signup.
	r, _ = signupFrom("198.51.100.10", "trimuser", false)
	if r.StatusCode != http.StatusSeeOther {
		t.Fatalf("fresh IP signup = %d", r.StatusCode)
	}
	if got := trimRunes(strings.Repeat("é", 100), maxDisplayRunes); len([]rune(got)) != maxDisplayRunes {
		t.Fatalf("trimRunes len = %d, want %d", len([]rune(got)), maxDisplayRunes)
	}
}

func TestLogoutCookieAttributes(t *testing.T) {
	e := newEnv(t)
	e.signup("logouter")

	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/logout", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	var cleared *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookie {
			cleared = c
		}
	}
	if cleared == nil || !cleared.HttpOnly || !cleared.Secure || cleared.SameSite != http.SameSiteLaxMode || cleared.MaxAge >= 0 {
		t.Fatalf("logout cookie flags incomplete: %+v", cleared)
	}
}

func TestBodyLimitAndScriptSizeCap(t *testing.T) {
	e := newEnv(t)
	e.signup("bigbody")

	// Script over 100 KB returns 422.
	huge := strings.Repeat("word ", 25_000)
	resp, body := e.post("/stories", url.Values{"title": {"Big"}, "script": {huge}}, false)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "100 KB") {
		t.Fatalf("oversized script = %d, want 422", resp.StatusCode)
	}

	// Non-upload body over 2 MB is truncated/rejected by MaxBytesReader.
	over2MB := "title=x&script=" + strings.Repeat("a", maxRequestBody+1024)
	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/stories", strings.NewReader(over2MB))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if r.StatusCode == http.StatusSeeOther {
		t.Fatal("over-2MB non-upload body should not succeed")
	}

	if !isUploadPath("/stories/1/characters/2/refs") || !isUploadPath("/stories/1/characters/2/sheet") || !isUploadPath("/stories/1/characters/2/adjust") || isUploadPath("/stories") {
		t.Fatal("isUploadPath mismatch")
	}
}

func TestSanitizedErrors(t *testing.T) {
	st, err := store.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s := &server{st: st}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/stories", nil)
	s.fail(rec, req, errors.New("sqlite: secret schema detail"))
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret schema detail") {
		t.Fatalf("fail leaked internal error: %d %s", rec.Code, rec.Body.String())
	}

	var buf bytes.Buffer
	_ = errorToast(errors.New("raw db constraint")).Render(context.Background(), &buf)
	if strings.Contains(buf.String(), "raw db constraint") {
		t.Fatalf("errorToast leaked internal error: %s", buf.String())
	}

	buf.Reset()
	_ = errorToast(jobs.ErrQueueFull).Render(context.Background(), &buf)
	if !strings.Contains(buf.String(), jobs.ErrQueueFull.Error()) {
		t.Fatalf("errorToast should keep user-facing ErrQueueFull: %s", buf.String())
	}
}

type blockingSpeaker struct {
	calls   atomic.Int32
	started chan struct{}
	release chan struct{}
}

func (b *blockingSpeaker) Speak(ctx context.Context, text, voiceID string) (*pipeline.Speech, error) {
	if b.calls.Add(1) == 1 {
		close(b.started)
	}
	select {
	case <-b.release:
		return &pipeline.Speech{Audio: []byte("ID3dedup"), Ext: "mp3"}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (b *blockingSpeaker) Sound(ctx context.Context, prompt string, seconds float64) (*pipeline.Speech, error) {
	return &pipeline.Speech{Audio: []byte("ID3"), Ext: "mp3"}, nil
}

func TestSampleCacheDeduplicatesConcurrentCallsAndVoiceRateLimit(t *testing.T) {
	var c sampleCache
	sp := &blockingSpeaker{started: make(chan struct{}), release: make(chan struct{})}
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			got, err := c.get(r, sp, "v", "tag", "hello world")
			if err != nil || string(got.Audio) != "ID3dedup" {
				errs <- fmt.Errorf("got=%v err=%v", got, err)
			}
		}()
	}
	<-sp.started
	time.Sleep(15 * time.Millisecond)
	close(sp.release)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if sp.calls.Load() != 1 {
		t.Fatalf("concurrent calls = %d, want 1", sp.calls.Load())
	}

	// Voice preview endpoint enforces per-user rate limit.
	e := newEnv(t)
	e.signup("voicelimit")
	base, _ := e.finished(t)
	u := base + "/voices/" + pipeline.DefaultNarrator + "/preview"
	got429 := false
	for i := 0; i < 35; i++ {
		resp, _ := e.get(u)
		if resp.StatusCode == http.StatusTooManyRequests {
			got429 = true
			break
		}
	}
	if !got429 {
		t.Fatal("expected 429 after exceeding voice preview burst")
	}
}

func parseStoryID(base string) int64 {
	id, _ := strconv.ParseInt(strings.TrimPrefix(base, "/stories/"), 10, 64)
	return id
}

func TestDownloadZipDeduplicatesCharacterNames(t *testing.T) {
	e := newEnv(t)
	e.signup("zipper")
	base, _ := e.finished(t)
	id := parseStoryID(base)
	chars, _ := e.st.Characters(context.Background(), id)
	if len(chars) < 2 {
		t.Fatalf("need at least 2 characters, got %d", len(chars))
	}
	// Give two characters the same display name so fileStem collides.
	chars[1].Name = chars[0].Name
	if err := e.st.UpdateCharacter(context.Background(), chars[1]); err != nil {
		t.Fatal(err)
	}
	resp, body := e.get(base + "/download.zip")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("download.zip = %d", resp.StatusCode)
	}
	zr, err := zip.NewReader(strings.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, f := range zr.File {
		if seen[f.Name] {
			t.Fatalf("duplicate zip entry: %s", f.Name)
		}
		seen[f.Name] = true
	}
}

// pngBombHeader builds a tiny valid PNG header declaring huge dimensions so
// DecodeConfig rejects it without allocating pixels.
func pngBombHeader(w, h uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	var ihdr [13]byte
	binary.BigEndian.PutUint32(ihdr[0:4], w)
	binary.BigEndian.PutUint32(ihdr[4:8], h)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 2 // RGB
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], 13)
	buf.Write(lenBuf[:])
	buf.WriteString("IHDR")
	buf.Write(ihdr[:])
	crc := crc32.NewIEEE()
	_, _ = crc.Write([]byte("IHDR"))
	_, _ = crc.Write(ihdr[:])
	var crcBuf [4]byte
	binary.BigEndian.PutUint32(crcBuf[:], crc.Sum32())
	buf.Write(crcBuf[:])
	return buf.Bytes()
}

func TestUploadRejectsDecompressionBomb(t *testing.T) {
	e := newEnv(t)
	e.signup("bomber")
	base, _ := e.finished(t)
	chars, _ := e.st.Characters(context.Background(), parseStoryID(base))

	var bodyBuf bytes.Buffer
	mw := multipart.NewWriter(&bodyBuf)
	fw, err := mw.CreateFormFile("sheet", "bomb.png")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(pngBombHeader(20000, 20000))
	mw.Close()

	req, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("%s%s/characters/%d/sheet", e.srv.URL, base, chars[0].ID), &bodyBuf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	e.hx(req, true)
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(b), "not a readable image") {
		t.Fatalf("bomb upload should be rejected cleanly: %d %s", resp.StatusCode, string(b))
	}
}

func TestAuthenticatedFragmentsAndDownloadsNotCached(t *testing.T) {
	e := newEnv(t)
	e.signup("nocache")
	base, _ := e.finished(t)

	for _, path := range []string{base + "/characters/panel", base + "/download.pdf", base + "/download.zip"} {
		resp, _ := e.get(path)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s = %d", path, resp.StatusCode)
		}
		if got := resp.Header.Get("Cache-Control"); got != "private, no-store" {
			t.Errorf("%s Cache-Control = %q, want private, no-store", path, got)
		}
	}
}

func TestLoginRejectsOverlongPasswordAndRotatesSession(t *testing.T) {
	e := newEnv(t)
	exact72 := strings.Repeat("a", 72)
	resp, _ := e.post("/signup", url.Values{"username": {"pw72"}, "password": {exact72}}, false)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("signup 72-byte pw = %d", resp.StatusCode)
	}
	_ = e.st.SetUserEnabled(context.Background(), "pw72", true)
	var firstTok string
	u, _ := url.Parse(e.srv.URL)
	for _, c := range e.client.Jar.Cookies(u) {
		if c.Name == sessionCookie {
			firstTok = c.Value
		}
	}
	if firstTok == "" {
		t.Fatal("missing session cookie")
	}
	// A 73-byte password sharing the 72-byte prefix must NOT authenticate.
	resp, _ = e.post("/login", url.Values{"username": {"pw72"}, "password": {exact72 + "X"}}, false)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("73-byte login = %d, want 422", resp.StatusCode)
	}
	// Logging in while holding an old session deletes the old session row.
	resp, _ = e.post("/login", url.Values{"username": {"pw72"}, "password": {exact72}}, false)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("valid 72-byte login = %d", resp.StatusCode)
	}
	if _, err := e.st.UserBySession(context.Background(), firstTok); err != store.ErrNotFound {
		t.Fatalf("old session should be revoked on re-login, got %v", err)
	}
}

func TestCleanFilenameAndScriptHTMLCapAndFieldCaps(t *testing.T) {
	cases := []struct{ in, want string }{
		{"../../etc/passwd", "passwd"},
		{"C:\\fakepath\\cat\r\n.png", "cat.png"},
		{"", "upload"},
		{"..", "upload"},
	}
	for _, tc := range cases {
		if got := cleanFilename(tc.in); got != tc.want {
			t.Errorf("cleanFilename(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if got := cleanFilename(strings.Repeat("x", 200) + ".png"); len([]rune(got)) != 120 {
		t.Errorf("long filename len = %d, want 120", len([]rune(got)))
	}

	e := newEnv(t)
	e.signup("capsuser")
	// Script HTML over 250 KB is rejected even when plain text is short.
	paddedHTML := "<p>" + strings.Repeat("word ", 40) + "</p>" + strings.Repeat("<p></p>", 40_000)
	resp, body := e.post("/stories", url.Values{"title": {"HTML Bomb"}, "script_html": {paddedHTML}}, false)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "100 KB") {
		t.Fatalf("oversized script_html = %d, want 422", resp.StatusCode)
	}

	// safeRefError keeps ErrInvalidImage user-facing and hides internal errors.
	if got := safeRefError(fmt.Errorf("bad.png: %w", store.ErrInvalidImage)); !strings.Contains(got, "bad.png") {
		t.Errorf("safeRefError(ErrInvalidImage) = %q", got)
	}
	if got := safeRefError(errors.New("sqlite disk full")); strings.Contains(got, "sqlite") {
		t.Errorf("safeRefError leaked internal error: %q", got)
	}
}
