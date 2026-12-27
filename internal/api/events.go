package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/yeixio/air-mixer/internal/playback"
	"github.com/yeixio/air-mixer/internal/router"
)

const (
	// eventInterval is how often an event stream looks for changes.
	eventInterval = 500 * time.Millisecond
	// eventPing is how often an idle event stream sends a comment, so
	// proxies keep it open and a dead connection is noticed.
	eventPing = 15 * time.Second
	// flowWindow is the shortest stretch over which a route's sample
	// counter is compared to say whether audio is moving.
	flowWindow = 400 * time.Millisecond
)

// routeView is a route as the API lists it: its status plus whether audio
// is moving through it right now.
type routeView struct {
	router.RouteStatus
	// Flowing is true while the route's source is producing audio, not
	// just connected: its sample counter grew over the last moment.
	Flowing bool `json:"flowing"`
}

// flowTracker turns the routes' sample counters into "audio is moving".
// Every reader of the route list shares it, so polling clients and event
// streams agree.
type flowTracker struct {
	mu     sync.Mutex
	routes map[string]*flowState
}

type flowState struct {
	samples int64
	at      time.Time
	flowing bool
}

func (f *flowTracker) view(routes []router.RouteStatus) []routeView {
	now := time.Now()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.routes == nil {
		f.routes = make(map[string]*flowState)
	}
	out := make([]routeView, len(routes))
	seen := make(map[string]bool, len(routes))
	for i, r := range routes {
		seen[r.ID] = true
		st := f.routes[r.ID]
		switch {
		case st == nil:
			st = &flowState{samples: r.SamplesRouted, at: now}
			f.routes[r.ID] = st
		case now.Sub(st.at) >= flowWindow:
			st.flowing = r.SamplesRouted > st.samples
			st.samples, st.at = r.SamplesRouted, now
		}
		out[i] = routeView{RouteStatus: r, Flowing: st.flowing && r.Active}
	}
	for id := range f.routes {
		if !seen[id] {
			delete(f.routes, id)
		}
	}
	return out
}

// events streams the server's state as server-sent events: one event per
// list, named after it, with the same JSON its GET returns. Every list is
// sent when the stream opens and again whenever it changes, so a client
// never has to poll.
func (a *API) events(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no") // nginx: pass events through as they come
	w.WriteHeader(http.StatusOK)

	last := make(map[string][]byte)
	// send writes the event for every list whose comparable form changed.
	send := func() error {
		wrote := false
		for _, ev := range a.snapshot(r) {
			if bytes.Equal(last[ev.name], ev.key) {
				continue
			}
			last[ev.name] = ev.key
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.name, ev.data); err != nil {
				return err
			}
			wrote = true
		}
		if wrote {
			return rc.Flush()
		}
		return nil
	}
	if err := send(); err != nil {
		return
	}
	interval := a.eventInterval
	if interval <= 0 {
		interval = eventInterval
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	ping := time.NewTicker(eventPing)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
			if err := send(); err != nil {
				return
			}
		case <-ping.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
		}
	}
}

// event is one list ready to send. key is the list without the fields
// that change all the time (counters, positions, the clock), so an event
// goes out only when something a person would notice changed.
type event struct {
	name      string
	data, key []byte
}

func (a *API) snapshot(r *http.Request) []event {
	var out []event
	add := func(name string, data, key any) {
		d, err := json.Marshal(data)
		if err != nil {
			return
		}
		k := d
		if key != nil {
			if k, err = json.Marshal(key); err != nil {
				return
			}
		}
		out = append(out, event{name: name, data: d, key: k})
	}
	if scenes, err := a.svc.Scenes(r.Context()); err == nil {
		add("scenes", scenes, nil)
	}
	if servers, err := a.svc.Servers(r.Context()); err == nil {
		add("servers", servers, nil)
	}
	if clients, err := a.svc.Clients(r.Context()); err == nil {
		add("clients", clients, nil)
	}
	routes := a.flow.view(a.svc.Routes())
	steady := make([]routeView, len(routes))
	for i, rt := range routes {
		rt.SamplesRouted = 0
		rt.SamplesDropped = 0
		steady[i] = rt
	}
	add("routes", routes, steady)
	st := a.liveStatus()
	add("status", st, st.Status)
	if a.player != nil {
		items := a.player.List()
		still := make([]playback.Item, len(items))
		for i, it := range items {
			it.Position = 0
			still[i] = it
		}
		add("playback", playbackList{Playback: items}, still)
	}
	return out
}
