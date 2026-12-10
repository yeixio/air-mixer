package api

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"time"

	"github.com/yeixio/air-mixer/internal/db"
	"github.com/yeixio/air-mixer/internal/service"
)

// config accepts a protocol config either as a JSON string, which is how
// the database stores it and the web UI sends it, or as a JSON object.
type config struct {
	set   bool
	value string
}

func (c *config) UnmarshalJSON(b []byte) error {
	c.set = true
	b = bytes.TrimSpace(b)
	switch {
	case bytes.Equal(b, []byte("null")):
		c.value = ""
	case len(b) > 0 && b[0] == '"':
		return json.Unmarshal(b, &c.value)
	default:
		var buf bytes.Buffer
		if err := json.Compact(&buf, b); err != nil {
			return err
		}
		c.value = buf.String()
	}
	return nil
}

// deviceRequest is the body of a create or update request for a server or
// client. Omitted fields keep their current value on update; on create,
// enabled defaults to true.
type deviceRequest struct {
	ID       string  `json:"id"`
	Name     *string `json:"name"`
	Protocol *string `json:"protocol"`
	Address  *string `json:"address"` // clients only
	Enabled  *bool   `json:"enabled"`
	Config   config  `json:"config"`
}

func (d *deviceRequest) applyServer(v *db.Server) {
	if d.Name != nil {
		v.Name = *d.Name
	}
	if d.Protocol != nil {
		v.Protocol = *d.Protocol
	}
	if d.Enabled != nil {
		v.Enabled = *d.Enabled
	}
	if d.Config.set {
		v.Config = d.Config.value
	}
}

func (d *deviceRequest) applyClient(v *db.Client) {
	if d.Name != nil {
		v.Name = *d.Name
	}
	if d.Protocol != nil {
		v.Protocol = *d.Protocol
	}
	if d.Address != nil {
		v.Address = *d.Address
	}
	if d.Enabled != nil {
		v.Enabled = *d.Enabled
	}
	if d.Config.set {
		v.Config = d.Config.value
	}
}

func (a *API) listServers(w http.ResponseWriter, r *http.Request) {
	list, err := a.svc.Servers(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (a *API) getServer(w http.ResponseWriter, r *http.Request) {
	v, err := a.svc.Server(r.Context(), r.PathValue("id"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (a *API) createServer(w http.ResponseWriter, r *http.Request) {
	var req deviceRequest
	if !decode(w, r, &req) {
		return
	}
	v := &db.Server{ID: req.ID, Enabled: true}
	req.applyServer(v)
	if err := a.svc.CreateServer(r.Context(), v); err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, v)
}

func (a *API) updateServer(w http.ResponseWriter, r *http.Request) {
	var req deviceRequest
	if !decode(w, r, &req) {
		return
	}
	v, err := a.svc.Server(r.Context(), r.PathValue("id"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	req.applyServer(v)
	if err := a.svc.UpdateServer(r.Context(), v); err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (a *API) deleteServer(w http.ResponseWriter, r *http.Request) {
	if err := a.svc.DeleteServer(r.Context(), r.PathValue("id")); err != nil {
		a.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) listClients(w http.ResponseWriter, r *http.Request) {
	list, err := a.svc.Clients(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (a *API) getClient(w http.ResponseWriter, r *http.Request) {
	v, err := a.svc.Client(r.Context(), r.PathValue("id"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (a *API) createClient(w http.ResponseWriter, r *http.Request) {
	var req deviceRequest
	if !decode(w, r, &req) {
		return
	}
	v := &db.Client{ID: req.ID, Enabled: true}
	req.applyClient(v)
	if err := a.svc.CreateClient(r.Context(), v); err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, v)
}

func (a *API) updateClient(w http.ResponseWriter, r *http.Request) {
	var req deviceRequest
	if !decode(w, r, &req) {
		return
	}
	v, err := a.svc.Client(r.Context(), r.PathValue("id"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	req.applyClient(v)
	if err := a.svc.UpdateClient(r.Context(), v); err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (a *API) deleteClient(w http.ResponseWriter, r *http.Request) {
	if err := a.svc.DeleteClient(r.Context(), r.PathValue("id")); err != nil {
		a.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// setClientSleep starts a speaker's sleep timer: {"minutes": 30}, or 0 to
// cancel it.
func (a *API) setClientSleep(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Minutes *float64 `json:"minutes"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.Minutes == nil {
		writeCode(w, http.StatusBadRequest, "sleep_range", map[string]any{"max": int(service.MaxSleep / time.Minute)})
		return
	}
	v, err := a.svc.SetClientSleep(r.Context(), r.PathValue("id"), time.Duration(*req.Minutes*float64(time.Minute)))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// setClientVolume sets a speaker's own volume: {"volume": 0.6}.
func (a *API) setClientVolume(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Volume *float64 `json:"volume"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.Volume == nil {
		writeCode(w, http.StatusBadRequest, "volume_required", nil)
		return
	}
	if err := a.svc.SetClientVolume(r.Context(), r.PathValue("id"), *req.Volume); err != nil {
		a.fail(w, r, err)
		return
	}
	a.getClient(w, r)
}

// setClientDelay sets how long a speaker's audio is held back, without
// reconnecting it where the protocol allows: {"delay_ms": 120}.
func (a *API) setClientDelay(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DelayMS *float64 `json:"delay_ms"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.DelayMS == nil {
		writeCode(w, http.StatusBadRequest, "delay_range", map[string]any{"max": service.MaxDelayMS})
		return
	}
	if err := a.svc.SetClientDelay(r.Context(), r.PathValue("id"), int(math.Round(*req.DelayMS))); err != nil {
		a.fail(w, r, err)
		return
	}
	a.getClient(w, r)
}

// pairingState reports whether a speaker is paired or showing a code.
func (a *API) pairingState(w http.ResponseWriter, r *http.Request) {
	st, err := a.svc.PairingState(r.Context(), r.PathValue("id"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// startPairing makes a speaker show its pairing code.
func (a *API) startPairing(w http.ResponseWriter, r *http.Request) {
	st, err := a.svc.StartPairing(r.Context(), r.PathValue("id"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// finishPairing completes a pairing with the code the speaker shows:
// {"code": "1234"}.
func (a *API) finishPairing(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"code"`
	}
	if !decode(w, r, &req) {
		return
	}
	if err := a.svc.FinishPairing(r.Context(), r.PathValue("id"), req.Code); err != nil {
		a.fail(w, r, err)
		return
	}
	a.getClient(w, r)
}

// unpair forgets a speaker's pairing, and gives up one in progress.
func (a *API) unpair(w http.ResponseWriter, r *http.Request) {
	if err := a.svc.Unpair(r.Context(), r.PathValue("id")); err != nil {
		a.fail(w, r, err)
		return
	}
	a.getClient(w, r)
}

// clickState reports the calibration click.
func (a *API) clickState(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, a.svc.ClickState())
}

// startClick plays a tick once a second on some speakers at once, to set
// their delays by ear: {"clients": ["c1", "c2"]}. It stops by itself
// after a few minutes.
func (a *API) startClick(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Clients []string `json:"clients"`
	}
	if !decode(w, r, &req) {
		return
	}
	c, err := a.svc.StartClick(r.Context(), req.Clients)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// stopClick stops the calibration click.
func (a *API) stopClick(w http.ResponseWriter, _ *http.Request) {
	a.svc.StopClick()
	writeJSON(w, http.StatusOK, a.svc.ClickState())
}

// setClientSource makes a speaker play one source, by the server's name,
// or nothing: {"source": "Jazz FM"} or {"source": ""}. It answers with
// the routes as they now are.
func (a *API) setClientSource(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Source *string `json:"source"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.Source == nil {
		writeCode(w, http.StatusBadRequest, "source_required", nil)
		return
	}
	if err := a.svc.SetClientSource(r.Context(), r.PathValue("id"), *req.Source); err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, a.svc.Routes())
}

// listProtocols lists the protocols inputs and outputs can use, with the
// fields each takes, so a client can build its forms.
func (a *API) listProtocols(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, service.Protocols())
}
