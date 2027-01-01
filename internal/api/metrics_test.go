package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/yeixio/air-mixer/internal/router"
)

func TestMetricsSampleCounts(t *testing.T) {
	routes := []router.RouteStatus{{
		Route:         router.Route{ID: "1", Name: "Office"},
		SamplesRouted: 96000, SamplesDropped: 128,
	}}
	body := prometheusMetrics(routes, nil, "dev")
	if !strings.Contains(body, `air_mixer_samples_routed_total{route_id="1",route_name="Office"} 96000`+"\n") ||
		!strings.Contains(body, `air_mixer_samples_dropped_total{route_id="1",route_name="Office"} 128`+"\n") {
		t.Errorf("wrong sample counts:\n%s", body)
	}
}

func TestMetricsSkipTransientRoutes(t *testing.T) {
	routes := []router.RouteStatus{
		{Route: router.Route{ID: "tmp", Name: "Playback: announcement", Transient: true}},
		{Route: router.Route{ID: "1", Name: "Office"}},
	}
	body := prometheusMetrics(routes, nil, "dev")
	if strings.Contains(body, `route_id="tmp"`) || strings.Contains(body, "announcement") {
		t.Errorf("transient route in scrape:\n%s", body)
	}
	if strings.Count(body, `route_id="1"`) != 2 {
		t.Errorf("expected both counters for the saved route:\n%s", body)
	}
}

func TestMetricsWithSignIn(t *testing.T) {
	s := newAuthServer(t, "password")
	s.want(http.DefaultClient, 401, "GET", "/metrics", "")

	c := browser(t)
	s.want(c, 204, "POST", "/api/auth/login", `{"password":"password"}`)
	token := s.want(c, 201, "POST", "/api/auth/tokens", `{"name":"Prometheus"}`)
	secret, _ := token["token"].(string)
	req, err := http.NewRequest("GET", s.url+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain") {
		t.Fatalf("authenticated scrape returned %s %q", resp.Status, resp.Header.Get("Content-Type"))
	}
}

func TestMetrics(t *testing.T) {
	a := newTestAPI(t, nil)
	a.expect("POST", "/api/servers", `{"id":"s","name":"Phone","protocol":"fake"}`, 201, nil)
	var route router.Route
	a.expect("POST", "/api/routes", `{"name":"Kitchen \"A\"\\B\nC","source_name":"Phone","dest_names":["Den"]}`, 201, &route)

	resp := a.do("GET", "/metrics", "", nil)
	if resp.Code != 200 || resp.Header().Get("Content-Type") != "text/plain; version=0.0.4; charset=utf-8" {
		t.Fatalf("scrape returned %d %q", resp.Code, resp.Header().Get("Content-Type"))
	}
	body := resp.Body.String()
	labels := fmt.Sprintf(`{route_id="%s",route_name="Kitchen \"A\"\\B\nC"}`, route.ID)
	for _, line := range []string{
		"# TYPE air_mixer_samples_routed_total counter",
		"air_mixer_samples_routed_total" + labels + " 0",
		"# TYPE air_mixer_samples_dropped_total counter",
		"air_mixer_samples_dropped_total" + labels + " 0",
		"# TYPE air_mixer_adapter_state gauge",
		`air_mixer_adapter_state{id="s",protocol="fake",kind="server",state="running"} 1`,
		"# TYPE air_mixer_build_info gauge",
		`air_mixer_build_info{version="test"} 1`,
	} {
		if !strings.Contains(body, line+"\n") {
			t.Errorf("missing %q in scrape:\n%s", line, body)
		}
	}
	a.expect("DELETE", "/api/routes/"+route.ID, "", 204, nil)
	if next := a.do("GET", "/metrics", "", nil); strings.Contains(next.Body.String(), "route_id=") {
		t.Errorf("deleted route still present:\n%s", next.Body.String())
	}
	a.expect("DELETE", "/api/servers/s", "", 204, nil)
	if next := a.do("GET", "/metrics", "", nil); strings.Contains(next.Body.String(), "air_mixer_adapter_state{") {
		t.Errorf("deleted adapter still present:\n%s", next.Body.String())
	}
}
