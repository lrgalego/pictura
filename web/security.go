package web

import (
	"net/http"
	"net/url"
	"path"
	"strings"
)

const (
	// maxRequestBody caps non-upload request bodies (login, signup, scripts,
	// feedback forms). Upload endpoints (/refs, /sheet, /adjust) get
	// maxUploadTotal + 1 MB for multipart framing overhead.
	maxRequestBody = 2 << 20

	// Content-Security-Policy for all HTML/API responses.
	// 'unsafe-inline' and 'unsafe-eval' in script-src are currently required by
	// htmx-ds's components.Editor (inline toolbar onclick + hx-vals="js:...");
	// external scripts are still locked to 'self'. R2 presigned media redirects
	// are allowed in img-src, media-src, and connect-src.
	contentSecurityPolicy = "default-src 'self'; " +
		"script-src 'self' 'unsafe-inline' 'unsafe-eval'; " +
		"style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; " +
		"font-src 'self' https://fonts.gstatic.com; " +
		"img-src 'self' data: blob: https://*.r2.cloudflarestorage.com; " +
		"media-src 'self' data: blob: https://*.r2.cloudflarestorage.com; " +
		"connect-src 'self' https://*.r2.cloudflarestorage.com; " +
		"manifest-src 'self'; " +
		"worker-src 'self'; " +
		"object-src 'none'; " +
		"base-uri 'self'; " +
		"form-action 'self'; " +
		"frame-ancestors 'none'"
)

// securityHeaders attaches standard browser defense-in-depth headers to every
// response, plus HSTS whenever the request arrived over HTTPS.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()")
		if secureRequest(r) {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

// requireSameOrigin rejects cross-site state-changing requests (CSRF) using
// Sec-Fetch-Site, Origin, and Referer. Safe methods pass through; requests
// carrying none of those headers (non-browser clients / unit tests) pass
// through and remain protected by SameSite=Lax in browsers.
func requireSameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		if sfs := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); sfs != "" {
			if !strings.EqualFold(sfs, "same-origin") && !strings.EqualFold(sfs, "none") {
				http.Error(w, "cross-origin request blocked", http.StatusForbidden)
				return
			}
		}
		requireHTTPS := secureRequest(r)
		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
			if !sameOriginHost(origin, r.Host, requireHTTPS) {
				http.Error(w, "cross-origin request blocked", http.StatusForbidden)
				return
			}
		} else if ref := strings.TrimSpace(r.Header.Get("Referer")); ref != "" {
			if !sameOriginHost(ref, r.Host, requireHTTPS) {
				http.Error(w, "cross-origin request blocked", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func sameOriginHost(rawURL, host string, requireHTTPS bool) bool {
	if host == "" {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return false
	}
	if requireHTTPS {
		if u.Scheme != "https" {
			return false
		}
	} else if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	return strings.EqualFold(u.Host, host)
}

// limitBody caps request body sizes globally so no endpoint can buffer an
// unbounded payload in memory. Upload routes keep the 20 MB upload ceiling
// (+1 MB for multipart framing); all other routes are capped at 2 MB.
func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			limit := int64(maxRequestBody)
			if isUploadPath(r.URL.Path) {
				limit = maxUploadTotal + (1 << 20)
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		next.ServeHTTP(w, r)
	})
}

func isUploadPath(path string) bool {
	return strings.HasSuffix(path, "/refs") ||
		strings.HasSuffix(path, "/sheet") ||
		strings.HasSuffix(path, "/adjust")
}

// safeNext validates a post-login redirect target so it can only point to a
// relative path on this origin — rejecting protocol-relative ("//evil.com"),
// backslash ("/\evil.com"), and control-character tricks.
func safeNext(next string) string {
	next = strings.TrimSpace(next)
	if next == "" || !strings.HasPrefix(next, "/") {
		return ""
	}
	if strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") {
		return ""
	}
	for i := 0; i < len(next); i++ {
		if next[i] < 0x20 || next[i] == 0x7f {
			return ""
		}
	}
	return next
}

// cleanFilename normalizes an uploaded multipart filename for storage and
// display: removes directory prefixes, strips control characters, and bounds
// its length.
func cleanFilename(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	name = path.Base(name)
	var b strings.Builder
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	out := trimRunes(strings.TrimSpace(b.String()), 120)
	if out == "" || out == "." || out == ".." {
		return "upload"
	}
	return out
}
