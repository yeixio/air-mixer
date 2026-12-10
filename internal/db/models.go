package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// Server is an audio input: a receiver that devices play to.
type Server struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Protocol  string    `json:"protocol"`
	Enabled   bool      `json:"enabled"`
	Config    string    `json:"config"` // protocol-specific JSON
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Client is an audio output: a speaker Air-Mixer plays to.
type Client struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	Address  string `json:"address"`
	Enabled  bool   `json:"enabled"`
	Config   string `json:"config"` // protocol-specific JSON
	// Volume is the speaker's own level, 0 to 1, applied on top of every
	// route that plays on it. UpdateClient leaves it alone; SetClientVolume
	// changes it.
	Volume float64 `json:"volume"`
	// SleepAt is when the speaker's sleep timer runs out and it stops
	// playing; nil without a timer. SetClientSleep changes it.
	SleepAt *time.Time `json:"sleep_at,omitempty"`
	// Pairing is the JSON of the keys the speaker and Air-Mixer swapped
	// when they were paired with a code; empty when they weren't. It is
	// a secret and never leaves the server: Paired says whether there is
	// one. UpdateClient leaves it alone; SetClientPairing changes it.
	Pairing   string    `json:"-"`
	Paired    bool      `json:"paired"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Route connects a server to clients, by name.
type Route struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	SourceName string    `json:"source_name"`
	DestNames  []string  `json:"dest_names"`
	MixMode    string    `json:"mix_mode"`
	Volume     float64   `json:"volume"`
	Enabled    bool      `json:"enabled"`
	Priority   int       `json:"priority"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

func now() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }

type scanner interface{ Scan(...any) error }

// Servers

const serverCols = `id, name, protocol, enabled, COALESCE(config, ''), created_at, updated_at`

func scanServer(s scanner) (*Server, error) {
	v := &Server{}
	err := s.Scan(&v.ID, &v.Name, &v.Protocol, &v.Enabled, &v.Config, &v.CreatedAt, &v.UpdatedAt)
	return v, err
}

// ListServers returns all servers, oldest first.
func (db *DB) ListServers(ctx context.Context) ([]*Server, error) {
	rows, err := db.conn.QueryContext(ctx, `SELECT `+serverCols+` FROM servers ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Server{}
	for rows.Next() {
		v, err := scanServer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// GetServer returns one server.
func (db *DB) GetServer(ctx context.Context, id string) (*Server, error) {
	v, err := scanServer(db.conn.QueryRowContext(ctx, `SELECT `+serverCols+` FROM servers WHERE id = ?`, id))
	return v, notFound(err)
}

// CreateServer inserts a server and, on success, sets its timestamps.
func (db *DB) CreateServer(ctx context.Context, v *Server) error {
	ts := now()
	_, err := db.conn.ExecContext(ctx,
		`INSERT INTO servers (id, name, protocol, enabled, config, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		v.ID, v.Name, v.Protocol, v.Enabled, v.Config, ts, ts)
	if isConstraint(err) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	v.CreatedAt, v.UpdatedAt = ts, ts
	return nil
}

// UpdateServer saves every field except the creation time.
func (db *DB) UpdateServer(ctx context.Context, v *Server) error {
	v.UpdatedAt = now()
	return affectedOne(db.conn.ExecContext(ctx,
		`UPDATE servers SET name = ?, protocol = ?, enabled = ?, config = ?, updated_at = ? WHERE id = ?`,
		v.Name, v.Protocol, v.Enabled, v.Config, v.UpdatedAt, v.ID))
}

// DeleteServer removes a server.
func (db *DB) DeleteServer(ctx context.Context, id string) error {
	return affectedOne(db.conn.ExecContext(ctx, `DELETE FROM servers WHERE id = ?`, id))
}

// Clients

const clientCols = `id, name, protocol, address, enabled, COALESCE(config, ''), volume, sleep_at, pairing, created_at, updated_at`

func scanClient(s scanner) (*Client, error) {
	v := &Client{}
	var sleep sql.NullTime
	err := s.Scan(&v.ID, &v.Name, &v.Protocol, &v.Address, &v.Enabled, &v.Config, &v.Volume, &sleep, &v.Pairing, &v.CreatedAt, &v.UpdatedAt)
	v.Paired = v.Pairing != ""
	if sleep.Valid {
		v.SleepAt = &sleep.Time
	}
	return v, err
}

// ListClients returns all clients, oldest first.
func (db *DB) ListClients(ctx context.Context) ([]*Client, error) {
	rows, err := db.conn.QueryContext(ctx, `SELECT `+clientCols+` FROM clients ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Client{}
	for rows.Next() {
		v, err := scanClient(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// GetClient returns one client.
func (db *DB) GetClient(ctx context.Context, id string) (*Client, error) {
	v, err := scanClient(db.conn.QueryRowContext(ctx, `SELECT `+clientCols+` FROM clients WHERE id = ?`, id))
	return v, notFound(err)
}

// CreateClient inserts a client and sets its timestamps.
func (db *DB) CreateClient(ctx context.Context, v *Client) error {
	ts := now()
	_, err := db.conn.ExecContext(ctx,
		`INSERT INTO clients (id, name, protocol, address, enabled, config, volume, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		v.ID, v.Name, v.Protocol, v.Address, v.Enabled, v.Config, v.Volume, ts, ts)
	if isConstraint(err) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	v.CreatedAt, v.UpdatedAt = ts, ts
	return nil
}

// UpdateClient saves every field except the creation time.
func (db *DB) UpdateClient(ctx context.Context, v *Client) error {
	v.UpdatedAt = now()
	return affectedOne(db.conn.ExecContext(ctx,
		`UPDATE clients SET name = ?, protocol = ?, address = ?, enabled = ?, config = ?, updated_at = ? WHERE id = ?`,
		v.Name, v.Protocol, v.Address, v.Enabled, v.Config, v.UpdatedAt, v.ID))
}

// SetClientVolume saves a client's own volume.
func (db *DB) SetClientVolume(ctx context.Context, id string, volume float64) error {
	return affectedOne(db.conn.ExecContext(ctx,
		`UPDATE clients SET volume = ?, updated_at = ? WHERE id = ?`, volume, now(), id))
}

// SetClientPairing saves the keys from pairing a client with a code; empty
// forgets them.
func (db *DB) SetClientPairing(ctx context.Context, id, pairing string) error {
	return affectedOne(db.conn.ExecContext(ctx,
		`UPDATE clients SET pairing = ?, updated_at = ? WHERE id = ?`, pairing, now(), id))
}

// SetClientSleep saves when a client's sleep timer runs out; nil clears it.
func (db *DB) SetClientSleep(ctx context.Context, id string, at *time.Time) error {
	var v any
	if at != nil {
		v = at.UTC()
	}
	return affectedOne(db.conn.ExecContext(ctx,
		`UPDATE clients SET sleep_at = ?, updated_at = ? WHERE id = ?`, v, now(), id))
}

// DeleteClient removes a client.
func (db *DB) DeleteClient(ctx context.Context, id string) error {
	return affectedOne(db.conn.ExecContext(ctx, `DELETE FROM clients WHERE id = ?`, id))
}

// Routes

const routeCols = `id, name, source_name, dest_names, mix_mode, volume, enabled, priority, created_at, updated_at`

func scanRoute(s scanner) (*Route, error) {
	v := &Route{}
	var dests string
	err := s.Scan(&v.ID, &v.Name, &v.SourceName, &dests, &v.MixMode, &v.Volume, &v.Enabled, &v.Priority, &v.CreatedAt, &v.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(dests), &v.DestNames); err != nil {
		return nil, fmt.Errorf("route %s: bad dest_names: %w", v.ID, err)
	}
	return v, nil
}

func encodeNames(names []string) (string, error) {
	if names == nil {
		names = []string{}
	}
	b, err := json.Marshal(names)
	return string(b), err
}

// ListRoutes returns all routes, highest priority first.
func (db *DB) ListRoutes(ctx context.Context) ([]*Route, error) {
	rows, err := db.conn.QueryContext(ctx, `SELECT `+routeCols+` FROM routes ORDER BY priority DESC, created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Route{}
	for rows.Next() {
		v, err := scanRoute(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// GetRoute returns one route.
func (db *DB) GetRoute(ctx context.Context, id string) (*Route, error) {
	v, err := scanRoute(db.conn.QueryRowContext(ctx, `SELECT `+routeCols+` FROM routes WHERE id = ?`, id))
	return v, notFound(err)
}

// CreateRoute inserts a route and sets its timestamps.
func (db *DB) CreateRoute(ctx context.Context, v *Route) error {
	dests, err := encodeNames(v.DestNames)
	if err != nil {
		return err
	}
	ts := now()
	_, err = db.conn.ExecContext(ctx,
		`INSERT INTO routes (`+routeCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		v.ID, v.Name, v.SourceName, dests, v.MixMode, v.Volume, v.Enabled, v.Priority, ts, ts)
	if isConstraint(err) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	v.CreatedAt, v.UpdatedAt = ts, ts
	return nil
}

// UpdateRoute saves every field except the creation time.
func (db *DB) UpdateRoute(ctx context.Context, v *Route) error {
	dests, err := encodeNames(v.DestNames)
	if err != nil {
		return err
	}
	v.UpdatedAt = now()
	return affectedOne(db.conn.ExecContext(ctx,
		`UPDATE routes SET name = ?, source_name = ?, dest_names = ?, mix_mode = ?, volume = ?, enabled = ?, priority = ?, updated_at = ? WHERE id = ?`,
		v.Name, v.SourceName, dests, v.MixMode, v.Volume, v.Enabled, v.Priority, v.UpdatedAt, v.ID))
}

// DeleteRoute removes a route.
func (db *DB) DeleteRoute(ctx context.Context, id string) error {
	return affectedOne(db.conn.ExecContext(ctx, `DELETE FROM routes WHERE id = ?`, id))
}

// Settings

// Setting returns a stored setting, or ErrNotFound.
func (db *DB) Setting(ctx context.Context, key string) (string, error) {
	var v string
	err := db.conn.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	return v, notFound(err)
}

// SetSetting stores a setting.
func (db *DB) SetSetting(ctx context.Context, key, value string) error {
	_, err := db.conn.ExecContext(ctx,
		`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, now())
	return err
}

// DeleteSetting removes a setting.
func (db *DB) DeleteSetting(ctx context.Context, key string) error {
	return affectedOne(db.conn.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, key))
}

// Sign-in

// Kinds of AuthToken.
const (
	// AuthSession is a browser signed in with the password.
	AuthSession = "session"
	// AuthAPI is a token made for another program.
	AuthAPI = "api"
)

// AuthToken is a session or an API token. Hash is the SHA-256 of its
// secret; the secret itself is never stored.
type AuthToken struct {
	ID         string    `json:"id"`
	Kind       string    `json:"-"`
	Name       string    `json:"name"`
	Hash       string    `json:"-"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at"`
}

const authTokenCols = `id, kind, name, hash, created_at, last_used_at`

func scanAuthToken(s scanner) (*AuthToken, error) {
	v := &AuthToken{}
	err := s.Scan(&v.ID, &v.Kind, &v.Name, &v.Hash, &v.CreatedAt, &v.LastUsedAt)
	return v, err
}

// CreateAuthToken stores a session or API token.
func (db *DB) CreateAuthToken(ctx context.Context, t *AuthToken) error {
	_, err := db.conn.ExecContext(ctx,
		`INSERT INTO auth_tokens (`+authTokenCols+`) VALUES (?, ?, ?, ?, ?, ?)`,
		t.ID, t.Kind, t.Name, t.Hash, t.CreatedAt, t.LastUsedAt)
	if isConstraint(err) {
		return ErrConflict
	}
	return err
}

// AuthTokenByHash finds a session or API token by its secret's hash.
func (db *DB) AuthTokenByHash(ctx context.Context, hash string) (*AuthToken, error) {
	v, err := scanAuthToken(db.conn.QueryRowContext(ctx, `SELECT `+authTokenCols+` FROM auth_tokens WHERE hash = ?`, hash))
	return v, notFound(err)
}

// ListAuthTokens returns the tokens of one kind, oldest first.
func (db *DB) ListAuthTokens(ctx context.Context, kind string) ([]*AuthToken, error) {
	rows, err := db.conn.QueryContext(ctx, `SELECT `+authTokenCols+` FROM auth_tokens WHERE kind = ? ORDER BY created_at, id`, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*AuthToken{}
	for rows.Next() {
		v, err := scanAuthToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// TouchAuthToken records when a token was last used.
func (db *DB) TouchAuthToken(ctx context.Context, id string, at time.Time) error {
	return affectedOne(db.conn.ExecContext(ctx, `UPDATE auth_tokens SET last_used_at = ? WHERE id = ?`, at, id))
}

// DeleteAuthToken removes one session or token.
func (db *DB) DeleteAuthToken(ctx context.Context, id string) error {
	return affectedOne(db.conn.ExecContext(ctx, `DELETE FROM auth_tokens WHERE id = ?`, id))
}

// DeleteAuthTokens removes every token of one kind.
func (db *DB) DeleteAuthTokens(ctx context.Context, kind string) error {
	_, err := db.conn.ExecContext(ctx, `DELETE FROM auth_tokens WHERE kind = ?`, kind)
	return err
}
