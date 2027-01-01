package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/yeixio/air-mixer/internal/auth"
	"github.com/yeixio/air-mixer/internal/db"
)

// sessionCookie holds a signed-in browser's session.
const sessionCookie = "airmixer_session"

type authKey struct{}

// signedIn returns the session or token a request came with, or nil.
func signedIn(ctx context.Context) *db.AuthToken {
	t, _ := ctx.Value(authKey{}).(*db.AuthToken)
	return t
}

func (a *API) registerAuth(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/auth", a.authState)
	mux.HandleFunc("POST /api/auth/login", a.login)
	mux.HandleFunc("POST /api/auth/logout", a.logout)
	mux.HandleFunc("PUT /api/auth/password", a.setPassword)
	mux.HandleFunc("GET /api/auth/tokens", a.listTokens)
	mux.HandleFunc("POST /api/auth/tokens", a.createToken)
	mux.HandleFunc("DELETE /api/auth/tokens/{id}", a.revokeToken)
}

// open reports whether a request is answered without signing in: the web
// page and its files, health checks, the sign-in calls, and the audio
// streams that speakers fetch, since a Chromecast or a Sonos player cannot
// sign in. Metrics include route names and adapter IDs and need sign-in.
func open(r *http.Request) bool {
	p := r.URL.Path
	if !strings.HasPrefix(p, "/api/") {
		return p != "/metrics"
	}
	switch p {
	case "/api/auth", "/api/auth/login", "/api/auth/logout":
		return true
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		if rest, ok := strings.CutPrefix(p, "/api/clients/"); ok && strings.HasSuffix(rest, "/stream") {
			return true
		}
	}
	return false
}

// guard lets a request through when sign-in is off, when it carries a
// session cookie or an API token, or when it needs neither.
func (a *API) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.auth == nil {
			next.ServeHTTP(w, r)
			return
		}
		var who *db.AuthToken
		if bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
			who = a.auth.Check(r.Context(), strings.TrimSpace(bearer))
		} else if c, err := r.Cookie(sessionCookie); err == nil {
			who = a.auth.Check(r.Context(), c.Value)
			// A page on another site must not act with this browser's
			// session. Browsers send Origin with every such request.
			if who != nil && !safeMethod(r.Method) && !sameOrigin(r) {
				writeCode(w, http.StatusForbidden, "unauthorized", nil)
				return
			}
		}
		if who != nil {
			r = r.WithContext(context.WithValue(r.Context(), authKey{}, who))
		}
		if who == nil && a.auth.Required() && !open(r) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="Air-Mixer"`)
			writeCode(w, http.StatusUnauthorized, "unauthorized", nil)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	return err == nil && u.Host == r.Host
}

type authStateResponse struct {
	// Required is true when a password is set.
	Required bool `json:"required"`
	// SignedIn is true when this request carries a session or token, or
	// when none is needed.
	SignedIn bool `json:"signed_in"`
	// Managed is true when the password comes from the configuration and
	// cannot be changed here.
	Managed     bool `json:"managed"`
	MinPassword int  `json:"min_password"`
}

func (a *API) authState(w http.ResponseWriter, r *http.Request) {
	st := authStateResponse{SignedIn: true, MinPassword: auth.MinPassword}
	if a.auth != nil {
		st.Required, st.Managed = a.auth.Required(), a.auth.Managed()
		st.SignedIn = !st.Required || signedIn(r.Context()) != nil
	}
	writeJSON(w, http.StatusOK, st)
}

func (a *API) authReady(w http.ResponseWriter) bool {
	if a.auth == nil {
		writeCode(w, http.StatusNotFound, "not_found", nil)
		return false
	}
	return true
}

// manages reports whether the request may change the password and the
// tokens: anyone while sign-in is off, and otherwise only a browser
// signed in with the password, not a program holding a token.
func (a *API) manages(w http.ResponseWriter, r *http.Request) bool {
	if !a.authReady(w) {
		return false
	}
	if who := signedIn(r.Context()); a.auth.Required() && (who == nil || who.Kind != db.AuthSession) {
		writeCode(w, http.StatusForbidden, "session_required", nil)
		return false
	}
	return true
}

func (a *API) setSession(w http.ResponseWriter, r *http.Request, secret string) {
	c := &http.Cookie{
		Name: sessionCookie, Value: secret, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
		MaxAge: int(auth.SessionLifetime / time.Second),
	}
	if secret == "" {
		c.MaxAge = -1
	}
	http.SetCookie(w, c)
}

func (a *API) authFail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, auth.ErrWrongPassword):
		writeCode(w, http.StatusUnauthorized, "wrong_password", nil)
	case errors.Is(err, auth.ErrLockedOut):
		writeCode(w, http.StatusTooManyRequests, "too_many_attempts", nil)
	case errors.Is(err, auth.ErrTooShort), errors.Is(err, auth.ErrTooLong):
		writeCode(w, http.StatusBadRequest, "password_length", map[string]any{"min": auth.MinPassword})
	case errors.Is(err, auth.ErrManaged):
		writeCode(w, http.StatusForbidden, "password_managed", nil)
	case errors.Is(err, db.ErrNotFound):
		writeCode(w, http.StatusNotFound, "not_found", nil)
	default:
		a.log.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

func (a *API) login(w http.ResponseWriter, r *http.Request) {
	if !a.authReady(w) {
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if !decode(w, r, &req) {
		return
	}
	from, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		from = r.RemoteAddr
	}
	secret, err := a.auth.Login(r.Context(), req.Password, from)
	if err != nil {
		if errors.Is(err, auth.ErrWrongPassword) {
			a.log.Warn("wrong password", "from", from)
		}
		a.authFail(w, r, err)
		return
	}
	a.setSession(w, r, secret)
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) logout(w http.ResponseWriter, r *http.Request) {
	if a.auth != nil {
		if c, err := r.Cookie(sessionCookie); err == nil {
			a.auth.EndSession(r.Context(), c.Value)
		}
	}
	a.setSession(w, r, "")
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) setPassword(w http.ResponseWriter, r *http.Request) {
	if !a.manages(w, r) {
		return
	}
	var req struct {
		Current  string `json:"current"`
		Password string `json:"password"`
	}
	if !decode(w, r, &req) {
		return
	}
	if err := a.auth.SetPassword(r.Context(), req.Current, req.Password); err != nil {
		a.authFail(w, r, err)
		return
	}
	// Changing the password ends every session; keep this browser in.
	secret := ""
	if req.Password != "" {
		var err error
		if secret, err = a.auth.NewSession(r.Context()); err != nil {
			a.authFail(w, r, err)
			return
		}
		a.log.Info("password set; sign-in is on")
	} else {
		a.log.Info("password removed; sign-in is off")
	}
	a.setSession(w, r, secret)
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) listTokens(w http.ResponseWriter, r *http.Request) {
	if !a.manages(w, r) {
		return
	}
	list, err := a.auth.Tokens(r.Context())
	if err != nil {
		a.authFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

type tokenResponse struct {
	*db.AuthToken
	// Token is the secret. It is only ever in the answer to its creation.
	Token string `json:"token"`
}

func (a *API) createToken(w http.ResponseWriter, r *http.Request) {
	if !a.manages(w, r) {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if !decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		writeCode(w, http.StatusBadRequest, "name_required", nil)
		return
	}
	t, secret, err := a.auth.NewToken(r.Context(), req.Name)
	if err != nil {
		a.authFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, tokenResponse{AuthToken: t, Token: secret})
}

func (a *API) revokeToken(w http.ResponseWriter, r *http.Request) {
	if !a.manages(w, r) {
		return
	}
	if err := a.auth.Revoke(r.Context(), r.PathValue("id")); err != nil {
		a.authFail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
