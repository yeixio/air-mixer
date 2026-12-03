package api

import (
	"net/http"

	"github.com/yeixio/air-mixer/internal/db"
)

// sceneRequest is the body of POST and PUT /api/scenes.
type sceneRequest struct {
	Name string `json:"name"`
	// Clients limits the scene to these speakers, by client ID.
	Clients []string `json:"clients"`
	// Capture, on PUT, replaces what the scene holds with what plays now.
	Capture bool `json:"capture"`
}

func (a *API) listScenes(w http.ResponseWriter, r *http.Request) {
	list, err := a.svc.Scenes(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (a *API) createScene(w http.ResponseWriter, r *http.Request) {
	var req sceneRequest
	if !decode(w, r, &req) {
		return
	}
	v, err := a.svc.SaveScene(r.Context(), req.Name, req.Clients)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, v)
}

func (a *API) getScene(w http.ResponseWriter, r *http.Request) {
	v, err := a.svc.Scene(r.Context(), r.PathValue("id"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (a *API) updateScene(w http.ResponseWriter, r *http.Request) {
	var req sceneRequest
	if !decode(w, r, &req) {
		return
	}
	v, err := a.svc.UpdateScene(r.Context(), r.PathValue("id"), req.Name, req.Capture, req.Clients)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (a *API) deleteScene(w http.ResponseWriter, r *http.Request) {
	if err := a.svc.DeleteScene(r.Context(), r.PathValue("id")); err != nil {
		a.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) applyScene(w http.ResponseWriter, r *http.Request) {
	res, err := a.svc.ApplyScene(r.Context(), r.PathValue("id"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *API) setSceneSchedule(w http.ResponseWriter, r *http.Request) {
	var req db.SceneSchedule
	if !decode(w, r, &req) {
		return
	}
	v, err := a.svc.SetSceneSchedule(r.Context(), r.PathValue("id"), &req)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (a *API) clearSceneSchedule(w http.ResponseWriter, r *http.Request) {
	v, err := a.svc.SetSceneSchedule(r.Context(), r.PathValue("id"), nil)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}
