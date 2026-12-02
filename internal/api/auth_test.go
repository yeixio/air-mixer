package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yeixio/air-mixer/internal/auth"
	"github.com/yeixio/air-mixer/internal/db"
	"github.com/yeixio/air-mixer/internal/protocols"
	"github.com/yeixio/air-mixer/internal/router"
	"github.com/yeixio/air-mixer/internal/service"
)

// authServer runs the API with sign-in, as an HTTP server.
type authServer struct {
	t   *testing.T
	url string
}

func newAuthServer(t *testing.T, configPassword string) *authServer {
	t.Helper()
	store, err := db.Open(context.Background(), filepath.Join(t.TempDir(), "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	r := router.New(quiet)
	r.Start()
	m := protocols.NewManager(r, quiet)
	signIn, err := auth.New(context.Background(), store, configPassword)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(Options{Service: service.New(store, r, m, factory{}, quiet), Discovery: stubDiscovery{}, Logger: quiet, Auth: signIn}))
	t.Cleanup(func() { srv.Close(); m.Close(); r.Stop(); store.Close() })
	return &authServer{t: t, url: srv.URL}
}

// browser is a client that keeps cookies, like one browser.
func browser(t *testing.T) *http.Client {
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Jar: jar}
}

// call sends a request and returns the status and the decoded answer.
func (s *authServer) call(c *http.Client, method, path, body string, header ...string) (int, map[string]any) {
	s.t.Helper()
	req, err := http.NewRequest(method, s.url+path, strings.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	res, err := c.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return res.StatusCode, out
}

func (s *authServer) want(c *http.Client, status int, method, path, body string, header ...string) map[string]any {
	s.t.Helper()
	got, out := s.call(c, method, path, body, header...)
	if got != status {
		s.t.Errorf("%s %s = %d %v, want %d", method, path, got, out, status)
	}
	return out
}

func TestSignIn(t *testing.T) {
	s := newAuthServer(t, "")
	me, stranger := browser(t), browser(t)

	// Open until a password is set.
	if st := s.want(stranger, 200, "GET", "/api/auth", ""); st["required"] != false || st["signed_in"] != true {
		t.Errorf("state before a password = %v", st)
	}
	s.want(stranger, 200, "GET", "/api/servers", "")
	if out := s.want(me, 400, "PUT", "/api/auth/password", `{"password":"short"}`); out["code"] != "password_length" {
		t.Errorf("short password = %v", out)
	}
	s.want(me, 204, "PUT", "/api/auth/password", `{"password":"correct horse"}`)

	// Whoever set it stays signed in; everyone else is shut out.
	if st := s.want(me, 200, "GET", "/api/auth", ""); st["required"] != true || st["signed_in"] != true {
		t.Errorf("my state = %v", st)
	}
	s.want(me, 200, "GET", "/api/servers", "")
	if st := s.want(stranger, 200, "GET", "/api/auth", ""); st["required"] != true || st["signed_in"] != false {
		t.Errorf("stranger's state = %v", st)
	}
	if out := s.want(stranger, 401, "GET", "/api/servers", ""); out["code"] != "unauthorized" {
		t.Errorf("unauthorized = %v", out)
	}
	s.want(stranger, 401, "GET", "/api/events", "")
	s.want(stranger, 401, "POST", "/api/servers", `{"name":"x","protocol":"fake"}`)
	s.want(stranger, 401, "PUT", "/api/auth/password", `{"password":""}`)
	s.want(stranger, 401, "GET", "/api/auth/tokens", "")
	// The page, health checks and speakers' streams need no sign-in.
	s.want(stranger, 200, "GET", "/", "")
	s.want(stranger, 200, "GET", "/health", "")
	s.want(stranger, 404, "GET", "/api/clients/nope/stream", "")

	// Signing in.
	if out := s.want(stranger, 401, "POST", "/api/auth/login", `{"password":"wrong"}`); out["code"] != "wrong_password" {
		t.Errorf("wrong password = %v", out)
	}
	s.want(stranger, 204, "POST", "/api/auth/login", `{"password":"correct horse"}`)
	s.want(stranger, 200, "GET", "/api/servers", "")
	s.want(stranger, 204, "POST", "/api/auth/logout", "")
	s.want(stranger, 401, "GET", "/api/servers", "")

	// Another site cannot act with my session.
	s.want(me, 403, "POST", "/api/servers", `{"name":"x","protocol":"fake"}`, "Origin", "http://evil.example")
	s.want(me, 201, "POST", "/api/servers", `{"name":"x","protocol":"fake"}`, "Origin", s.url)

	// API tokens.
	if out := s.want(me, 400, "POST", "/api/auth/tokens", `{"name":" "}`); out["code"] != "name_required" {
		t.Errorf("unnamed token = %v", out)
	}
	tok := s.want(me, 201, "POST", "/api/auth/tokens", `{"name":"Home Assistant"}`)
	secret, _ := tok["token"].(string)
	id, _ := tok["id"].(string)
	if !strings.HasPrefix(secret, "amx_") || id == "" || tok["name"] != "Home Assistant" {
		t.Fatalf("token = %v", tok)
	}
	plain := &http.Client{}
	s.want(plain, 200, "GET", "/api/servers", "", "Authorization", "Bearer "+secret)
	s.want(plain, 401, "GET", "/api/servers", "", "Authorization", "Bearer amx_nope")
	// A token uses the API but cannot change who gets in.
	if out := s.want(plain, 403, "GET", "/api/auth/tokens", "", "Authorization", "Bearer "+secret); out["code"] != "session_required" {
		t.Errorf("token managing tokens = %v", out)
	}
	s.want(plain, 403, "PUT", "/api/auth/password", `{"current":"correct horse","password":""}`, "Authorization", "Bearer "+secret)
	s.want(me, 204, "DELETE", "/api/auth/tokens/"+id, "")
	s.want(me, 404, "DELETE", "/api/auth/tokens/"+id, "")
	s.want(plain, 401, "GET", "/api/servers", "", "Authorization", "Bearer "+secret)

	// Changing the password needs the current one and signs others out.
	s.want(stranger, 204, "POST", "/api/auth/login", `{"password":"correct horse"}`)
	s.want(me, 401, "PUT", "/api/auth/password", `{"current":"nope","password":"another one"}`)
	s.want(me, 204, "PUT", "/api/auth/password", `{"current":"correct horse","password":"another one"}`)
	s.want(me, 200, "GET", "/api/servers", "")
	s.want(stranger, 401, "GET", "/api/servers", "")

	// Removing it opens the API again.
	s.want(me, 204, "PUT", "/api/auth/password", `{"current":"another one","password":""}`)
	s.want(stranger, 200, "GET", "/api/servers", "")
}

func TestSignInLockout(t *testing.T) {
	s := newAuthServer(t, "")
	c := browser(t)
	s.want(c, 204, "PUT", "/api/auth/password", `{"password":"correct horse"}`)
	guesser := browser(t)
	for range 5 {
		s.want(guesser, 401, "POST", "/api/auth/login", `{"password":"guess"}`)
	}
	if out := s.want(guesser, 429, "POST", "/api/auth/login", `{"password":"correct horse"}`); out["code"] != "too_many_attempts" {
		t.Errorf("locked out = %v", out)
	}
}

func TestSignInFromConfig(t *testing.T) {
	s := newAuthServer(t, "from the config")
	c := browser(t)
	if st := s.want(c, 200, "GET", "/api/auth", ""); st["required"] != true || st["managed"] != true || st["signed_in"] != false {
		t.Errorf("state = %v", st)
	}
	s.want(c, 401, "GET", "/api/servers", "")
	s.want(c, 204, "POST", "/api/auth/login", `{"password":"from the config"}`)
	s.want(c, 200, "GET", "/api/servers", "")
	if out := s.want(c, 403, "PUT", "/api/auth/password", `{"current":"from the config","password":"something else"}`); out["code"] != "password_managed" {
		t.Errorf("changing a configured password = %v", out)
	}
}
