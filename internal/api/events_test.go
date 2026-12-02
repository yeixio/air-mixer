package api

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/yeixio/air-mixer/internal/db"
	"github.com/yeixio/air-mixer/internal/router"
)

type sseEvent struct{ name, data string }

// readEvents parses a server-sent event stream into ch until it ends.
func readEvents(body *bufio.Reader, ch chan<- sseEvent) {
	defer close(ch)
	var ev sseEvent
	for {
		line, err := body.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\n")
		switch {
		case strings.HasPrefix(line, "event: "):
			ev.name = line[len("event: "):]
		case strings.HasPrefix(line, "data: "):
			ev.data = line[len("data: "):]
		case line == "" && ev.name != "":
			ch <- ev
			ev = sseEvent{}
		}
	}
}

func TestEvents(t *testing.T) {
	a := newTestAPI(t, nil)
	srv := httptest.NewServer(a.handler)
	defer srv.Close()
	res, err := http.Get(srv.URL + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if ct := res.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type = %q", ct)
	}
	events := make(chan sseEvent, 16)
	go readEvents(bufio.NewReader(res.Body), events)
	next := func() sseEvent {
		t.Helper()
		select {
		case ev, ok := <-events:
			if !ok {
				t.Fatal("stream ended")
			}
			return ev
		case <-time.After(5 * time.Second):
			t.Fatal("no event")
		}
		return sseEvent{}
	}

	// Every list arrives when the stream opens.
	first := map[string]string{}
	for range 6 {
		ev := next()
		first[ev.name] = ev.data
	}
	for _, name := range []string{"scenes", "servers", "clients", "routes", "status", "playback"} {
		if first[name] == "" {
			t.Errorf("no %s event on connect: %v", name, first)
		}
	}
	if first["servers"] != "[]" || first["routes"] != "[]" {
		t.Errorf("empty lists = %q, %q", first["servers"], first["routes"])
	}

	// Nothing more comes while nothing changes, then a change sends its
	// list alone.
	select {
	case ev := <-events:
		t.Fatalf("event %q with no change", ev.name)
	case <-time.After(2 * eventInterval):
	}
	a.expect("POST", "/api/servers", `{"id":"server-1","name":"Phone","protocol":"fake"}`, 201, nil)
	seen := map[string]string{}
	for seen["servers"] == "" {
		ev := next()
		seen[ev.name] = ev.data
	}
	var servers []db.Server
	if err := json.Unmarshal([]byte(seen["servers"]), &servers); err != nil || len(servers) != 1 || servers[0].Name != "Phone" {
		t.Errorf("servers event = %q (%v)", seen["servers"], err)
	}
	if seen["clients"] != "" || seen["routes"] != "" {
		t.Errorf("unchanged lists were sent again: %v", seen)
	}
}

func TestFlowTracker(t *testing.T) {
	var f flowTracker
	route := func(samples int64) []router.RouteStatus {
		return []router.RouteStatus{{Route: router.Route{ID: "r"}, Active: true, SamplesRouted: samples}}
	}
	if f.view(route(100))[0].Flowing {
		t.Error("flowing on first sight")
	}
	// Too soon to tell: the answer stays.
	if f.view(route(200))[0].Flowing {
		t.Error("flowing before the window passed")
	}
	time.Sleep(flowWindow + 50*time.Millisecond)
	if !f.view(route(300))[0].Flowing {
		t.Error("not flowing though the counter grew")
	}
	time.Sleep(flowWindow + 50*time.Millisecond)
	if f.view(route(300))[0].Flowing {
		t.Error("flowing though the counter stood still")
	}
	if len(f.view(nil)) != 0 || len(f.routes) != 0 {
		t.Error("a removed route is still tracked")
	}
}
