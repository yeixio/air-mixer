// Package auth is Air-Mixer's optional sign-in: one password for the web
// UI, and API tokens for other programs such as Home Assistant.
//
// Sign-in is off until a password is set, in the web UI or with
// server.password in the configuration. Once it is on, every API request
// needs a session (the cookie the web UI gets when someone signs in) or an
// API token. Passwords are stored as bcrypt hashes and sessions and tokens
// as SHA-256 hashes, so the database never holds anything that signs in.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/yeixio/air-mixer/internal/db"
)

const (
	// MinPassword is the shortest password accepted.
	MinPassword = 8
	// maxPassword is bcrypt's limit.
	maxPassword = 72
	// SessionLifetime is how long a session lasts after it was last used.
	SessionLifetime = 30 * 24 * time.Hour
	// touchEvery is how often a token's last use is written down.
	touchEvery = time.Hour
	// maxFailures wrong passwords from one address within failureWindow
	// lock that address out until the window has passed.
	maxFailures   = 5
	failureWindow = time.Minute

	passwordKey = "auth.password"

	// tokenPrefix marks API tokens, so they are recognisable in configs
	// and secret scanners.
	tokenPrefix = "amx_"
)

var (
	// ErrManaged is returned when the password comes from the
	// configuration and so cannot be changed through the API.
	ErrManaged = errors.New("auth: the password is set in the configuration")
	// ErrTooShort is returned for passwords under MinPassword characters.
	ErrTooShort = errors.New("auth: password too short")
	// ErrTooLong is returned for passwords over 72 bytes.
	ErrTooLong = errors.New("auth: password too long")
	// ErrWrongPassword is returned when the password does not match.
	ErrWrongPassword = errors.New("auth: wrong password")
	// ErrLockedOut is returned after too many wrong passwords.
	ErrLockedOut = errors.New("auth: too many attempts")
)

// Store is the part of the database auth uses.
type Store interface {
	Setting(ctx context.Context, key string) (string, error)
	SetSetting(ctx context.Context, key, value string) error
	DeleteSetting(ctx context.Context, key string) error
	CreateAuthToken(ctx context.Context, t *db.AuthToken) error
	AuthTokenByHash(ctx context.Context, hash string) (*db.AuthToken, error)
	ListAuthTokens(ctx context.Context, kind string) ([]*db.AuthToken, error)
	TouchAuthToken(ctx context.Context, id string, at time.Time) error
	DeleteAuthToken(ctx context.Context, id string) error
	DeleteAuthTokens(ctx context.Context, kind string) error
}

// Service checks passwords and tokens.
type Service struct {
	store Store
	// configPassword is server.password; when set it is the password and
	// the stored one is ignored.
	configPassword string
	now            func() time.Time

	mu       sync.Mutex
	hash     string // stored bcrypt hash, or ""
	failures map[string][]time.Time
}

// New returns the sign-in service. configPassword is server.password, or
// empty.
func New(ctx context.Context, store Store, configPassword string) (*Service, error) {
	s := &Service{store: store, configPassword: configPassword, now: time.Now, failures: make(map[string][]time.Time)}
	hash, err := store.Setting(ctx, passwordKey)
	if err != nil && !errors.Is(err, db.ErrNotFound) {
		return nil, err
	}
	s.hash = hash
	return s, nil
}

// Required reports whether requests must sign in.
func (s *Service) Required() bool {
	if s.configPassword != "" {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hash != ""
}

// Managed reports whether the password comes from the configuration.
func (s *Service) Managed() bool { return s.configPassword != "" }

func (s *Service) matches(password string) bool {
	if s.configPassword != "" {
		return subtle.ConstantTimeCompare([]byte(password), []byte(s.configPassword)) == 1
	}
	s.mu.Lock()
	hash := s.hash
	s.mu.Unlock()
	return hash != "" && bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

// Login checks the password and starts a session, returning its secret
// for the cookie. from identifies who is asking, for the lockout.
func (s *Service) Login(ctx context.Context, password, from string) (string, error) {
	if s.lockedOut(from) {
		return "", ErrLockedOut
	}
	if !s.matches(password) {
		s.failed(from)
		return "", ErrWrongPassword
	}
	s.mu.Lock()
	delete(s.failures, from)
	s.mu.Unlock()
	_, secret, err := s.issue(ctx, db.AuthSession, "", "")
	return secret, err
}

func (s *Service) lockedOut(from string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	cut := s.now().Add(-failureWindow)
	recent := s.failures[from][:0]
	for _, at := range s.failures[from] {
		if at.After(cut) {
			recent = append(recent, at)
		}
	}
	if len(recent) == 0 {
		delete(s.failures, from)
	} else {
		s.failures[from] = recent
	}
	return len(recent) >= maxFailures
}

func (s *Service) failed(from string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures[from] = append(s.failures[from], s.now())
}

// SetPassword sets the password, or with an empty one turns sign-in off.
// When a password is already set, current must match it. Removing or
// changing the password ends every session.
func (s *Service) SetPassword(ctx context.Context, current, password string) error {
	if s.Managed() {
		return ErrManaged
	}
	if s.Required() && !s.matches(current) {
		return ErrWrongPassword
	}
	if password == "" {
		if err := s.store.DeleteSetting(ctx, passwordKey); err != nil && !errors.Is(err, db.ErrNotFound) {
			return err
		}
		s.mu.Lock()
		s.hash = ""
		s.mu.Unlock()
		return s.store.DeleteAuthTokens(ctx, db.AuthSession)
	}
	switch {
	case len([]rune(password)) < MinPassword:
		return ErrTooShort
	case len(password) > maxPassword:
		return ErrTooLong
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	if err := s.store.SetSetting(ctx, passwordKey, string(hash)); err != nil {
		return err
	}
	s.mu.Lock()
	s.hash = string(hash)
	s.mu.Unlock()
	return s.store.DeleteAuthTokens(ctx, db.AuthSession)
}

// NewSession starts a session without a password check, for the caller
// that just set the password.
func (s *Service) NewSession(ctx context.Context) (string, error) {
	_, secret, err := s.issue(ctx, db.AuthSession, "", "")
	return secret, err
}

// NewToken creates an API token and returns it with its secret, which is
// not stored and cannot be shown again.
func (s *Service) NewToken(ctx context.Context, name string) (*db.AuthToken, string, error) {
	return s.issue(ctx, db.AuthAPI, strings.TrimSpace(name), tokenPrefix)
}

func (s *Service) issue(ctx context.Context, kind, name, prefix string) (*db.AuthToken, string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, "", err
	}
	id := make([]byte, 8)
	if _, err := rand.Read(id); err != nil {
		return nil, "", err
	}
	secret := prefix + base64.RawURLEncoding.EncodeToString(raw)
	now := s.now().UTC()
	t := &db.AuthToken{ID: "token-" + hex.EncodeToString(id), Kind: kind, Name: name, Hash: hashSecret(secret), CreatedAt: now, LastUsedAt: now}
	if err := s.store.CreateAuthToken(ctx, t); err != nil {
		return nil, "", err
	}
	return t, secret, nil
}

func hashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// Check returns the session or token that secret belongs to, or nil.
func (s *Service) Check(ctx context.Context, secret string) *db.AuthToken {
	if secret == "" {
		return nil
	}
	t, err := s.store.AuthTokenByHash(ctx, hashSecret(secret))
	if err != nil {
		return nil
	}
	now := s.now().UTC()
	if t.Kind == db.AuthSession && now.Sub(t.LastUsedAt) > SessionLifetime {
		_ = s.store.DeleteAuthToken(ctx, t.ID)
		return nil
	}
	if now.Sub(t.LastUsedAt) > touchEvery {
		_ = s.store.TouchAuthToken(ctx, t.ID, now)
		t.LastUsedAt = now
	}
	return t
}

// Tokens lists the API tokens, oldest first.
func (s *Service) Tokens(ctx context.Context) ([]*db.AuthToken, error) {
	return s.store.ListAuthTokens(ctx, db.AuthAPI)
}

// Revoke deletes an API token.
func (s *Service) Revoke(ctx context.Context, id string) error {
	t, err := s.store.ListAuthTokens(ctx, db.AuthAPI)
	if err != nil {
		return err
	}
	for _, v := range t {
		if v.ID == id {
			return s.store.DeleteAuthToken(ctx, id)
		}
	}
	return db.ErrNotFound
}

// EndSession deletes the session that secret belongs to.
func (s *Service) EndSession(ctx context.Context, secret string) {
	if t := s.Check(ctx, secret); t != nil && t.Kind == db.AuthSession {
		_ = s.store.DeleteAuthToken(ctx, t.ID)
	}
}
