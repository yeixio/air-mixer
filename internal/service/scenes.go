package service

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/yeixio/air-mixer/internal/db"
)

// maxSceneName bounds a scene's name.
const maxSceneName = 100

// SceneResult says what recalling a scene did.
type SceneResult struct {
	Scene *db.Scene `json:"scene"`
	// Applied counts the speakers put back the way the scene has them.
	Applied int `json:"applied"`
	// Skipped names the client IDs left alone, because the speaker or its
	// source no longer exists.
	Skipped []string `json:"skipped"`
}

// Scenes returns every saved scene, by name.
func (s *Service) Scenes(ctx context.Context) ([]*db.Scene, error) { return s.db.ListScenes(ctx) }

// Scene returns the scene with this ID, or failing that this name, so that
// automations can name a scene the way people do.
func (s *Service) Scene(ctx context.Context, idOrName string) (*db.Scene, error) {
	v, err := s.db.GetScene(ctx, idOrName)
	if !errors.Is(err, db.ErrNotFound) {
		return v, err
	}
	list, err := s.db.ListScenes(ctx)
	if err != nil {
		return nil, err
	}
	for _, v := range list {
		if strings.EqualFold(v.Name, idOrName) {
			return v, nil
		}
	}
	return nil, ErrNotFound
}

func sceneName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > maxSceneName {
		return "", invalidCode("name_required", nil)
	}
	return name, nil
}

// SaveScene stores, under a name, what speakers play now and how loud:
// the speakers with these client IDs, or every speaker that is switched on
// when none are given.
func (s *Service) SaveScene(ctx context.Context, name string, clientIDs []string) (*db.Scene, error) {
	name, err := sceneName(name)
	if err != nil {
		return nil, err
	}
	speakers, err := s.captureSpeakers(ctx, clientIDs)
	if err != nil {
		return nil, err
	}
	v := &db.Scene{ID: NewID("scene"), Name: name, Speakers: speakers}
	if err := s.db.CreateScene(ctx, v); err != nil {
		if errors.Is(err, db.ErrConflict) {
			return nil, invalidCode("scene_name_taken", map[string]any{"name": name})
		}
		return nil, err
	}
	return v, nil
}

// UpdateScene renames a scene when name is not empty, and when capture is
// set replaces what it holds with what its speakers (or clientIDs, when
// given) play now.
func (s *Service) UpdateScene(ctx context.Context, id, name string, capture bool, clientIDs []string) (*db.Scene, error) {
	v, err := s.db.GetScene(ctx, id)
	if err != nil {
		return nil, err
	}
	if name != "" {
		if v.Name, err = sceneName(name); err != nil {
			return nil, err
		}
	}
	if capture {
		if len(clientIDs) == 0 {
			for _, sp := range v.Speakers {
				clientIDs = append(clientIDs, sp.ClientID)
			}
		}
		if v.Speakers, err = s.captureSpeakers(ctx, clientIDs); err != nil {
			return nil, err
		}
	}
	if err := s.db.UpdateScene(ctx, v); err != nil {
		if errors.Is(err, db.ErrConflict) {
			return nil, invalidCode("scene_name_taken", map[string]any{"name": v.Name})
		}
		return nil, err
	}
	return v, nil
}

// DeleteScene removes a scene. What plays is not changed.
func (s *Service) DeleteScene(ctx context.Context, id string) error {
	return s.db.DeleteScene(ctx, id)
}

// captureSpeakers reads what the chosen speakers play now. A speaker
// mixing several sources is saved with the first, as the web UI shows it.
func (s *Service) captureSpeakers(ctx context.Context, clientIDs []string) ([]db.SceneSpeaker, error) {
	clients, err := s.db.ListClients(ctx)
	if err != nil {
		return nil, err
	}
	servers, err := s.db.ListServers(ctx)
	if err != nil {
		return nil, err
	}
	routes, err := s.db.ListRoutes(ctx)
	if err != nil {
		return nil, err
	}
	out := []db.SceneSpeaker{}
	for _, c := range clients {
		if len(clientIDs) == 0 && !c.Enabled || len(clientIDs) > 0 && !slices.Contains(clientIDs, c.ID) {
			continue
		}
		sp := db.SceneSpeaker{ClientID: c.ID, Volume: c.Volume}
		for _, r := range routes {
			if !r.Enabled || !slices.Contains(r.DestNames, c.Name) {
				continue
			}
			if i := slices.IndexFunc(servers, func(v *db.Server) bool { return v.Name == r.SourceName }); i >= 0 {
				sp.ServerID = servers[i].ID
				break
			}
		}
		out = append(out, sp)
	}
	if len(out) == 0 {
		return nil, invalidCode("scene_empty", nil)
	}
	return out, nil
}

// ApplyScene puts every speaker of a scene back on its source and volume.
// Speakers outside the scene are left as they are, and a speaker or source
// that has since been deleted is skipped.
func (s *Service) ApplyScene(ctx context.Context, idOrName string) (*SceneResult, error) {
	v, err := s.Scene(ctx, idOrName)
	if err != nil {
		return nil, err
	}
	servers, err := s.db.ListServers(ctx)
	if err != nil {
		return nil, err
	}
	res := &SceneResult{Scene: v, Skipped: []string{}}
	for _, sp := range v.Speakers {
		source := ""
		if sp.ServerID != "" {
			i := slices.IndexFunc(servers, func(v *db.Server) bool { return v.ID == sp.ServerID })
			if i < 0 {
				res.Skipped = append(res.Skipped, sp.ClientID)
				continue
			}
			source = servers[i].Name
		}
		err := s.SetClientSource(ctx, sp.ClientID, source)
		if err == nil {
			err = s.SetClientVolume(ctx, sp.ClientID, min(max(sp.Volume, 0), 1))
		}
		switch {
		case errors.Is(err, db.ErrNotFound):
			res.Skipped = append(res.Skipped, sp.ClientID)
		case err != nil:
			return nil, err
		default:
			res.Applied++
		}
	}
	return res, nil
}
