package web

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/wigy/shipwerk/internal/instrument"
	"github.com/wigy/shipwerk/internal/store"
)

// Auth turns on Google sign-in. Without it the server has no login and
// everything is done by its default actor, who is an admin.
type Auth struct {
	GoogleClientID     string
	GoogleClientSecret string
	// PublicURL is where browsers reach the server, e.g.
	// https://shipwerk.example.com; Google redirects to its
	// /auth/google/callback.
	PublicURL string
	// Admins may change global settings; Allowed may sign in (admins
	// always may). Emails, compared without case.
	Admins, Allowed []string
	// ClaimActor is the name of the human actor the first admin to sign in
	// takes over (the seeded default), so its earlier work stays theirs.
	ClaimActor string
	// SessionDays is how long a sign-in lasts (default 30).
	SessionDays int

	// Google's endpoints; tests replace them.
	AuthURL, TokenURL, UserInfoURL string
	// Now is the clock (tests replace it).
	Now func() time.Time
}

const (
	sessionCookie = "shipwerk_session"
	stateCookie   = "shipwerk_oauth"
)

func (a *Auth) setDefaults() {
	if a.AuthURL == "" {
		a.AuthURL = "https://accounts.google.com/o/oauth2/v2/auth"
	}
	if a.TokenURL == "" {
		a.TokenURL = "https://oauth2.googleapis.com/token"
	}
	if a.UserInfoURL == "" {
		a.UserInfoURL = "https://openidconnect.googleapis.com/v1/userinfo"
	}
	if a.SessionDays <= 0 {
		a.SessionDays = 30
	}
	if a.Now == nil {
		a.Now = time.Now
	}
	a.PublicURL = strings.TrimRight(a.PublicURL, "/")
	for _, list := range []*[]string{&a.Admins, &a.Allowed} {
		var out []string
		for _, e := range *list {
			if e = strings.ToLower(strings.TrimSpace(e)); e != "" {
				out = append(out, e)
			}
		}
		*list = out
	}
}

// SplitEmails reads a comma- or space-separated list of emails.
func SplitEmails(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' })
}

func contains(list []string, email string) bool {
	for _, e := range list {
		if e == email {
			return true
		}
	}
	return false
}

// IsAdmin reports whether the email may change global settings.
func (a *Auth) IsAdmin(email string) bool { return contains(a.Admins, strings.ToLower(email)) }

func (a *Auth) mayEnter(email string) bool {
	email = strings.ToLower(email)
	return contains(a.Admins, email) || contains(a.Allowed, email)
}

func (a *Auth) secure() bool { return strings.HasPrefix(a.PublicURL, "https://") }

// user is who makes a request.
type user struct {
	store.Actor
	Admin bool
}

type userKey struct{}

// who is the actor a request acts as: the signed-in person, or the
// server's default actor when there is no login.
func (s *Server) who(ctx context.Context) store.Actor {
	if u, ok := ctx.Value(userKey{}).(user); ok {
		return u.Actor
	}
	return s.actor
}

// currentUser is the request's user; without login, the default actor as
// an admin.
func (s *Server) currentUser(ctx context.Context) user {
	if u, ok := ctx.Value(userKey{}).(user); ok {
		return u
	}
	if s.opts.Auth != nil {
		return user{} // not signed in
	}
	return user{Actor: s.actor, Admin: true}
}

// requireAdmin refuses a request from a non-admin with 403.
func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	if s.currentUser(r.Context()).Admin {
		return true
	}
	http.Error(w, "only admins can change global settings", http.StatusForbidden)
	return false
}

// public paths need no sign-in: the sign-in itself, static files, the
// health check and the local development model (which serves only
// loopback callers).
func public(path string) bool {
	for _, p := range []string{"/static/", "/local-llm/"} {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	switch path {
	case "/login", "/logout", "/auth/google", "/auth/google/callback", "/healthz":
		return true
	}
	return false
}

// withAuth lets signed-in people through, with their user in the context.
func (s *Server) withAuth(next http.Handler) http.Handler {
	a := s.opts.Auth
	if a == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(sessionCookie); err == nil {
			if actor, err := s.store.SessionActor(r.Context(), c.Value, a.Now()); err == nil {
				if !a.mayEnter(actor.Email) { // removed from the lists since
					s.clearCookie(w, sessionCookie)
				} else {
					u := user{Actor: actor, Admin: a.IsAdmin(actor.Email)}
					next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey{}, u)))
					return
				}
			}
		}
		if public(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
			return
		}
		http.Error(w, "sign in first", http.StatusUnauthorized)
	})
}

func (s *Server) setCookie(w http.ResponseWriter, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true,
		Secure: s.opts.Auth.secure(), SameSite: http.SameSiteLaxMode})
}

func (s *Server) clearCookie(w http.ResponseWriter, name string) { s.setCookie(w, name, "", -1) }

func randomToken() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// safeNext keeps a post-sign-in redirect on this server.
func safeNext(next string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.Contains(next, "\\") {
		return "/"
	}
	return next
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok\n") }

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	if s.opts.Auth == nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if _, ok := r.Context().Value(userKey{}).(user); ok {
		http.Redirect(w, r, safeNext(r.URL.Query().Get("next")), http.StatusSeeOther)
		return
	}
	msg := map[string]string{
		"denied":  "That Google account may not use this server. Ask an admin to add it.",
		"failed":  "Signing in failed. Try again.",
		"expired": "The sign-in took too long or was started in another tab. Try again.",
		"out":     "You are signed out.",
	}[r.URL.Query().Get("m")]
	s.renderStatus(w, http.StatusOK, "login", map[string]any{"Next": safeNext(r.URL.Query().Get("next")), "Message": msg})
}

// googleStart sends the browser to Google with a state that the callback
// checks against a cookie.
func (s *Server) googleStart(w http.ResponseWriter, r *http.Request) {
	a := s.opts.Auth
	if a == nil {
		http.NotFound(w, r)
		return
	}
	state := randomToken()
	s.setCookie(w, stateCookie, state+"|"+safeNext(r.URL.Query().Get("next")), 600)
	q := url.Values{"client_id": {a.GoogleClientID}, "redirect_uri": {a.PublicURL + "/auth/google/callback"},
		"response_type": {"code"}, "scope": {"openid email profile"}, "state": {state}, "prompt": {"select_account"}}
	http.Redirect(w, r, a.AuthURL+"?"+q.Encode(), http.StatusSeeOther)
}

func (s *Server) googleCallback(w http.ResponseWriter, r *http.Request) {
	a := s.opts.Auth
	if a == nil {
		http.NotFound(w, r)
		return
	}
	c, err := r.Cookie(stateCookie)
	s.clearCookie(w, stateCookie)
	state, next, _ := strings.Cut(func() string {
		if err != nil {
			return ""
		}
		return c.Value
	}(), "|")
	if state == "" || r.URL.Query().Get("state") != state {
		http.Redirect(w, r, "/login?m=expired", http.StatusSeeOther)
		return
	}
	if r.URL.Query().Get("error") != "" {
		http.Redirect(w, r, "/login?m=failed", http.StatusSeeOther)
		return
	}
	email, err := a.exchange(r.Context(), r.URL.Query().Get("code"))
	if err != nil {
		log.Printf("google sign-in: %v", err)
		http.Redirect(w, r, "/login?m=failed", http.StatusSeeOther)
		return
	}
	if !a.mayEnter(email) {
		log.Printf("google sign-in refused for %s", email)
		http.Redirect(w, r, "/login?m=denied", http.StatusSeeOther)
		return
	}
	claim := ""
	if a.IsAdmin(email) {
		claim = a.ClaimActor
	}
	actor, err := s.store.SignInActor(r.Context(), email, claim)
	if err != nil {
		s.fail(w, err)
		return
	}
	instrument.Event(r.Context(), "user.signed_in", instrument.KV{Key: "admin", Value: a.IsAdmin(email)})
	token := randomToken()
	days := a.SessionDays
	if err := s.store.CreateSession(r.Context(), token, actor.ID, a.Now().Add(time.Duration(days)*24*time.Hour)); err != nil {
		s.fail(w, err)
		return
	}
	s.setCookie(w, sessionCookie, token, days*24*3600)
	http.Redirect(w, r, safeNext(next), http.StatusSeeOther)
}

// exchange trades the code for tokens and returns the account's verified
// email.
func (a *Auth) exchange(ctx context.Context, code string) (string, error) {
	if code == "" {
		return "", errors.New("no code")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	form := url.Values{"code": {code}, "client_id": {a.GoogleClientID}, "client_secret": {a.GoogleClientSecret},
		"redirect_uri": {a.PublicURL + "/auth/google/callback"}, "grant_type": {"authorization_code"}}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, a.TokenURL, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if err := getJSON(req, &tok); err != nil {
		return "", fmt.Errorf("token: %w", err)
	}
	req, _ = http.NewRequestWithContext(ctx, http.MethodGet, a.UserInfoURL, nil)
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	var info struct {
		Email         string `json:"email"`
		EmailVerified bool   `json:"email_verified"`
	}
	if err := getJSON(req, &info); err != nil {
		return "", fmt.Errorf("userinfo: %w", err)
	}
	if info.Email == "" || !info.EmailVerified {
		return "", errors.New("no verified email")
	}
	return strings.ToLower(info.Email), nil
}

func getJSON(req *http.Request, v any) error {
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %.200s", res.Status, body)
	}
	return json.Unmarshal(body, v)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if s.opts.Auth == nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.store.DeleteSession(r.Context(), c.Value, s.opts.Auth.Now())
	}
	s.clearCookie(w, sessionCookie)
	http.Redirect(w, r, "/login?m=out", http.StatusSeeOther)
}
