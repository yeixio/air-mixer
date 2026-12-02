package db

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// Scene is a saved arrangement: what each of its speakers plays, and how
// loud. Recalling it puts those speakers back that way and leaves every
// other speaker alone.
type Scene struct {
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Speakers  []SceneSpeaker `json:"speakers"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
}

// SceneSpeaker is one speaker's part in a scene. The client and server are
// kept by ID, so renaming them doesn't break the scene.
type SceneSpeaker struct {
	ClientID string `json:"client_id"`
	// ServerID is the source the speaker plays; empty for silence.
	ServerID string  `json:"server_id"`
	Volume   float64 `json:"volume"`
}

const sceneCols = `id, name, speakers, created_at, updated_at`

func scanScene(s scanner) (*Scene, error) {
	v := &Scene{}
	var speakers string
	if err := s.Scan(&v.ID, &v.Name, &speakers, &v.CreatedAt, &v.UpdatedAt); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(speakers), &v.Speakers); err != nil {
		return nil, fmt.Errorf("scene %s: %w", v.ID, err)
	}
	if v.Speakers == nil {
		v.Speakers = []SceneSpeaker{}
	}
	return v, nil
}

func sceneSpeakers(v *Scene) (string, error) {
	if v.Speakers == nil {
		v.Speakers = []SceneSpeaker{}
	}
	b, err := json.Marshal(v.Speakers)
	return string(b), err
}

// CreateScene stores a scene. A name already in use is ErrConflict.
func (db *DB) CreateScene(ctx context.Context, v *Scene) error {
	speakers, err := sceneSpeakers(v)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	v.CreatedAt, v.UpdatedAt = now, now
	_, err = db.conn.ExecContext(ctx, `INSERT INTO scenes (`+sceneCols+`) VALUES (?, ?, ?, ?, ?)`,
		v.ID, v.Name, speakers, v.CreatedAt, v.UpdatedAt)
	if isConstraint(err) {
		return ErrConflict
	}
	return err
}

// UpdateScene replaces a scene's name and speakers.
func (db *DB) UpdateScene(ctx context.Context, v *Scene) error {
	speakers, err := sceneSpeakers(v)
	if err != nil {
		return err
	}
	v.UpdatedAt = time.Now().UTC()
	res, err := db.conn.ExecContext(ctx, `UPDATE scenes SET name = ?, speakers = ?, updated_at = ? WHERE id = ?`,
		v.Name, speakers, v.UpdatedAt, v.ID)
	if isConstraint(err) {
		return ErrConflict
	}
	return affectedOne(res, err)
}

// GetScene returns one scene.
func (db *DB) GetScene(ctx context.Context, id string) (*Scene, error) {
	v, err := scanScene(db.conn.QueryRowContext(ctx, `SELECT `+sceneCols+` FROM scenes WHERE id = ?`, id))
	return v, notFound(err)
}

// ListScenes returns every scene, by name.
func (db *DB) ListScenes(ctx context.Context) ([]*Scene, error) {
	rows, err := db.conn.QueryContext(ctx, `SELECT `+sceneCols+` FROM scenes ORDER BY name COLLATE NOCASE, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Scene{}
	for rows.Next() {
		v, err := scanScene(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// DeleteScene removes a scene.
func (db *DB) DeleteScene(ctx context.Context, id string) error {
	return affectedOne(db.conn.ExecContext(ctx, `DELETE FROM scenes WHERE id = ?`, id))
}
