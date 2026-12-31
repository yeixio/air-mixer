package api

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/yeixio/air-mixer/internal/db"
	"github.com/yeixio/air-mixer/internal/service"
)

func TestConfigExportImport(t *testing.T) {
	a := newTestAPI(t, nil)
	a.expect("POST", "/api/servers", `{"id":"s1","name":"Living Room","protocol":"fake","config":{"x":1}}`, 201, nil)
	a.expect("POST", "/api/clients", `{"id":"c1","name":"Kitchen","protocol":"fake","address":"10.0.0.5:7000","config":{"delay_ms":40}}`, 201, nil)
	a.expect("PUT", "/api/clients/c1/volume", `{"volume":0.6}`, 200, nil)
	a.expect("POST", "/api/routes", `{"id":"r1","name":"Main","source_name":"Living Room","dest_names":["Kitchen"],"mix_mode":"mix","volume":0.8,"enabled":true,"priority":2}`, 201, nil)

	rec := a.do("GET", "/api/config/export", "", nil)
	if rec.Code != 200 {
		t.Fatalf("export = %d %s", rec.Code, rec.Body.String())
	}
	raw := rec.Body.String()
	for _, forbidden := range []string{"pairing", "paired", "sleep_at", "created_at", "updated_at"} {
		if strings.Contains(raw, forbidden) {
			t.Errorf("export contains %q: %s", forbidden, raw)
		}
	}
	var cfg service.Config
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Version != service.ConfigVersion || len(cfg.Servers) != 1 || len(cfg.Clients) != 1 || len(cfg.Routes) != 1 {
		t.Fatalf("export = %+v", cfg)
	}
	if cfg.Servers[0].Config != `{"x":1}` || !cfg.Servers[0].Enabled {
		t.Errorf("server = %+v", cfg.Servers[0])
	}
	if cfg.Clients[0].Volume != 0.6 || cfg.Clients[0].Address != "10.0.0.5:7000" {
		t.Errorf("client = %+v", cfg.Clients[0])
	}
	if cfg.Routes[0].Volume != 0.8 || cfg.Routes[0].Priority != 2 || cfg.Routes[0].MixMode != "mix" {
		t.Errorf("route = %+v", cfg.Routes[0])
	}

	// A fresh instance imports the document and exports it unchanged.
	b := newTestAPI(t, nil)
	var res service.ImportResult
	b.expect("POST", "/api/config/import", raw, 200, &res)
	if res != (service.ImportResult{Servers: 1, Clients: 1, Routes: 1}) {
		t.Errorf("result = %+v", res)
	}
	var imported service.Config
	b.expect("GET", "/api/config/export", "", 200, &imported)
	if !reflect.DeepEqual(cfg, imported) {
		t.Errorf("round trip changed document:\n before: %+v\n after:  %+v", cfg, imported)
	}
	if st := b.svc.Status(); len(st.Adapters) != 2 || len(b.svc.Routes()) != 1 {
		t.Errorf("imported runtime: adapters=%+v routes=%+v", st.Adapters, b.svc.Routes())
	}

	// Without replace, omitted records stay; with replace, they are deleted.
	trimmed := cfg
	trimmed.Clients = []service.ConfigClient{}
	trimmed.Routes = []service.ConfigRoute{}
	trimmedJSON, err := json.Marshal(trimmed)
	if err != nil {
		t.Fatal(err)
	}
	b.expect("POST", "/api/config/import?replace=false", string(trimmedJSON), 200, &res)
	if res != (service.ImportResult{Servers: 1, Clients: 0, Routes: 0}) {
		t.Errorf("result = %+v", res)
	}
	var clients []db.Client
	b.expect("GET", "/api/clients", "", 200, &clients)
	if len(clients) != 1 {
		t.Errorf("clients without replace = %+v", clients)
	}
	b.expect("POST", "/api/config/import?replace=true", string(trimmedJSON), 200, &res)
	b.expect("GET", "/api/clients", "", 200, &clients)
	if len(clients) != 0 {
		t.Errorf("clients after replace = %+v", clients)
	}
	var routes []map[string]any
	b.expect("GET", "/api/routes", "", 200, &routes)
	if len(routes) != 0 {
		t.Errorf("routes after replace = %+v", routes)
	}
	if len(b.svc.Status().Adapters) != 1 {
		t.Errorf("adapters after replace = %+v", b.svc.Status().Adapters)
	}
}

func TestConfigImportValidation(t *testing.T) {
	a := newTestAPI(t, nil)
	a.expect("POST", "/api/servers", `{"id":"s1","name":"Living Room","protocol":"fake"}`, 201, nil)
	a.expect("POST", "/api/clients", `{"id":"c1","name":"Kitchen","protocol":"fake","address":"10.0.0.5:7000"}`, 201, nil)
	a.expect("POST", "/api/routes", `{"id":"r1","name":"Main","source_name":"Living Room","dest_names":["Kitchen"]}`, 201, nil)
	var before service.Config
	a.expect("GET", "/api/config/export", "", 200, &before)

	for name, body := range map[string]string{
		"bad json":          `{"version":`,
		"bad version":       `{"version":99,"servers":[],"clients":[],"routes":[]}`,
		"missing arrays":    `{"version":1}`,
		"duplicate ids":     `{"version":1,"servers":[{"id":"x","name":"A","protocol":"fake"},{"id":"x","name":"B","protocol":"fake"}],"clients":[],"routes":[]}`,
		"bad protocol":      `{"version":1,"servers":[{"id":"x","name":"A","protocol":"nope"}],"clients":[],"routes":[]}`,
		"bad client volume": `{"version":1,"servers":[],"clients":[{"id":"c","name":"C","protocol":"fake","address":"a","volume":2}],"routes":[]}`,
		"bad route":         `{"version":1,"servers":[],"clients":[],"routes":[{"id":"r","name":"R","source_name":"S","dest_names":[]}]}`,
	} {
		if rec := a.do("POST", "/api/config/import?replace=true", body, nil); rec.Code != 400 {
			t.Errorf("%s: status = %d %s, want 400", name, rec.Code, rec.Body.String())
		}
	}
	var after service.Config
	a.expect("GET", "/api/config/export", "", 200, &after)
	if !reflect.DeepEqual(before, after) {
		t.Errorf("invalid import changed config:\n before: %+v\n after:  %+v", before, after)
	}
	if rec := a.do("POST", "/api/config/import?replace=maybe", `{}`, nil); rec.Code != 400 {
		t.Errorf("bad replace parameter = %d %s, want 400", rec.Code, rec.Body.String())
	}
	if len(a.svc.Status().Adapters) != 2 || len(a.svc.Routes()) != 1 {
		t.Errorf("invalid import changed runtime: adapters=%+v routes=%+v", a.svc.Status().Adapters, a.svc.Routes())
	}
}
