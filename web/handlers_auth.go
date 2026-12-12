package web

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	htmxds "github.com/lrgalego/htmx-ds"
	"github.com/lrgalego/htmx-ds/layout"
	"golang.org/x/crypto/bcrypt"

	"github.com/lrgalego/pictura/internal/blob"
	"github.com/lrgalego/pictura/internal/store"
	"github.com/lrgalego/pictura/web/views"
)

func (s *server) home(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	render(w, r, views.Shell(s.shell(r, "Turn a script into a comic"), views.Home(u != nil && u.Enabled)))
}

func (s *server) loginPage(w http.ResponseWriter, r *http.Request) {
	if u := userFrom(r.Context()); u != nil {
		http.Redirect(w, r, landing(u, ""), http.StatusSeeOther)
		return
	}
	render(w, r, views.Shell(s.shell(r, "Log in"), views.Login(views.AuthForm{Next: r.URL.Query().Get("next")})))
}

func (s *server) signupPage(w http.ResponseWriter, r *http.Request) {
	if u := userFrom(r.Context()); u != nil {
		http.Redirect(w, r, landing(u, ""), http.StatusSeeOther)
		return
	}
	render(w, r, views.Shell(s.shell(r, "Create your account"), views.Signup(views.AuthForm{})))
}

var usernameRe = regexp.MustCompile(`^[a-z0-9_.-]{3,32}$`)

func (s *server) signup(w http.ResponseWriter, r *http.Request) {
	f := views.AuthForm{
		Username:    strings.ToLower(field(r, "username")),
		DisplayName: field(r, "display_name"),
		Password:    r.FormValue("password"),
	}
	f.Errors = map[string]string{}
	if !usernameRe.MatchString(f.Username) {
		f.Errors["username"] = "3 to 32 characters: lowercase letters, numbers, dots, dashes or underscores."
	}
	if f.DisplayName == "" {
		f.DisplayName = f.Username
	}
	if len(f.Password) < 8 {
		f.Errors["password"] = "At least 8 characters."
	}
	if len(f.Errors) == 0 {
		hash, err := bcrypt.GenerateFromPassword([]byte(f.Password), bcrypt.DefaultCost)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		u, err := s.st.CreateUser(r.Context(), f.Username, f.DisplayName, string(hash))
		if err != nil {
			f.Errors["username"] = "That username is taken. Pick another."
		} else {
			if err := s.setSession(w, r, u.ID); err != nil {
				s.fail(w, r, err)
				return
			}
			redirect(w, r, landing(u, "/stories/new"))
			return
		}
	}
	f.Password = ""
	if layout.IsFragment(r) {
		layout.FragmentsStatus(w, r, http.StatusUnprocessableEntity, views.SignupFields(f, true))
		return
	}
	w.WriteHeader(http.StatusUnprocessableEntity)
	render(w, r, views.Shell(s.shell(r, "Create your account"), views.Signup(f)))
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	f := views.AuthForm{Username: strings.ToLower(field(r, "username")), Password: r.FormValue("password"), Next: field(r, "next")}
	f.Errors = map[string]string{}
	// Before the lookup and the bcrypt check, so a refused attempt costs
	// nothing and tells nothing about the account. One attempt is spent for
	// the caller's address and one for the username being tried.
	if !s.loginIPLimiter.allow(clientIP(r)) || !s.loginUserLimiter.allow(f.Username) {
		s.tooManyLogins(w, r, f)
		return
	}
	u, err := s.st.UserByUsername(r.Context(), f.Username)
	if err != nil || bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(f.Password)) != nil {
		f.Errors["password"] = "Wrong username or password."
	} else {
		if err := s.setSession(w, r, u.ID); err != nil {
			s.fail(w, r, err)
			return
		}
		redirect(w, r, landing(u, f.Next))
		return
	}
	f.Password = ""
	if layout.IsFragment(r) {
		layout.FragmentsStatus(w, r, http.StatusUnprocessableEntity, views.LoginFields(f, true))
		return
	}
	w.WriteHeader(http.StatusUnprocessableEntity)
	render(w, r, views.Shell(s.shell(r, "Log in"), views.Login(f)))
}

// tooManyLogins answers a sign-in attempt past the limit: 429 with a
// Retry-After, as the design system's error for an htmx request and as the
// form with a message otherwise.
func (s *server) tooManyLogins(w http.ResponseWriter, r *http.Request, f views.AuthForm) {
	const msg = "Too many sign-in attempts. Wait a minute and try again."
	w.Header().Set("Retry-After", "60")
	if layout.IsFragment(r) {
		htmxds.ErrorWith(w, http.StatusTooManyRequests, htmxds.Failure{Title: "Too many attempts", Message: msg, NoRetry: true})
		return
	}
	f.Password = ""
	f.Errors["password"] = msg
	w.WriteHeader(http.StatusTooManyRequests)
	render(w, r, views.Shell(s.shell(r, "Log in"), views.Login(f)))
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		_ = s.st.DeleteSession(r.Context(), c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1})
	redirect(w, r, "/")
}

// pending is the parking page for an account nobody has enabled yet.
func (s *server) pending(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	switch {
	case u == nil:
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	case u.Enabled:
		http.Redirect(w, r, "/stories", http.StatusSeeOther)
	default:
		render(w, r, views.Shell(s.shell(r, "Almost there"), views.Pending(u)))
	}
}

// media serves a generated image, only to the story's owner. When the blob
// store can hand out a direct URL (R2), the browser is sent there so the
// bytes never cross the VM; otherwise the app streams them.
func (s *server) media(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !s.ownsImage(r, name) {
		http.NotFound(w, r)
		return
	}
	s.serveBlob(w, r, name, func() ([]byte, string, error) {
		b, err := s.st.ReadImage(r.Context(), name)
		return b, name, err
	})
}

// thumb serves the grid-sized JPEG of an image.
func (s *server) thumb(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !s.ownsImage(r, name) {
		http.NotFound(w, r)
		return
	}
	s.serveBlob(w, r, store.ThumbName(name), func() ([]byte, string, error) {
		return s.st.ReadThumb(r.Context(), name)
	})
}

func (s *server) ownsImage(r *http.Request, name string) bool {
	storyID, err := s.st.ImageOwner(r.Context(), name)
	if err != nil {
		return false
	}
	st, err := s.st.Story(r.Context(), storyID)
	return err == nil && st.UserID == userFrom(r.Context()).ID
}

func (s *server) serveBlob(w http.ResponseWriter, r *http.Request, name string, read func() ([]byte, string, error)) {
	if url, err := s.st.Blobs().URL(r.Context(), name); err == nil && url != "" {
		// The signed URL is the same until the signing window ends and is
		// valid well past it, so the browser may keep this redirect until
		// then; what it points at is cached for good (blob.Immutable).
		left := int(time.Until(blob.WindowEnd(time.Now())).Seconds())
		w.Header().Set("Cache-Control", fmt.Sprintf("private, max-age=%d", max(left, 60)))
		http.Redirect(w, r, url, http.StatusFound)
		return
	}
	b, served, err := read()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", blob.ContentType(served))
	w.Header().Set("Cache-Control", blob.Immutable)
	_, _ = w.Write(b)
}

var _ = store.ErrNotFound
