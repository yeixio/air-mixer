package service

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/yeixio/air-mixer/internal/db"
	"github.com/yeixio/air-mixer/internal/router"
)

func seedConfigEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t, "")
	ctx := context.Background()
	for _, v := range []*db.Server{
		{ID: "s1", Name: "Living Room", Protocol: "fake", Enabled: true, Config: `{"x":1}`},
		{ID: "s2", Name: "Den", Protocol: "fake", Enabled: false},
	} {
		if err := e.svc.CreateServer(ctx, v); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []*db.Client{
		{ID: "c1", Name: "Kitchen", Protocol: "fake", Address: "10.0.0.5:7000", Enabled: true, Config: `{"delay_ms":40}`},
		{ID: "c2", Name: "Patio", Protocol: "fake", Address: "10.0.0.6:7000", Enabled: true, Config: `{"delay_ms":80}`},
	} {
		if err := e.svc.CreateClient(ctx, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.svc.SetClientVolume(ctx, "c1", 0.6); err != nil {
		t.Fatal(err)
	}
	for _, r := range []router.Route{
		{ID: "r1", Name: "Main", SourceName: "Living Room", DestNames: []string{"Kitchen", "Patio"}, MixMode: router.MixModeMix, Volume: 0.8, Enabled: true, Priority: 2},
		{ID: "r2", Name: "Backup", SourceName: "Den", DestNames: []string{"Kitchen"}, MixMode: router.MixModeReplace, Volume: 0.5, Enabled: true},
	} {
		if _, err := e.svc.CreateRoute(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func TestExportConfig(t *testing.T) {
	e := seedConfigEnv(t)
	ctx := context.Background()
	if err := e.db.SetClientPairing(ctx, "c1", `{"secret":"do-not-export"}`); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Hour).UTC()
	if err := e.db.SetClientSleep(ctx, "c1", &until); err != nil {
		t.Fatal(err)
	}

	cfg, err := e.svc.ExportConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Version != ConfigVersion {
		t.Errorf("version = %d, want %d", cfg.Version, ConfigVersion)
	}
	if len(cfg.Servers) != 2 || len(cfg.Clients) != 2 || len(cfg.Routes) != 2 {
		t.Fatalf("export sizes = %d servers, %d clients, %d routes", len(cfg.Servers), len(cfg.Clients), len(cfg.Routes))
	}
	// Sorted by ID, so exports are stable.
	if cfg.Servers[0].ID != "s1" || cfg.Servers[1].ID != "s2" ||
		cfg.Clients[0].ID != "c1" || cfg.Clients[1].ID != "c2" ||
		cfg.Routes[0].ID != "r1" || cfg.Routes[1].ID != "r2" {
		t.Errorf("export is not sorted by ID: %+v", cfg)
	}
	if cfg.Servers[0].Config != `{"x":1}` || !cfg.Servers[0].Enabled || cfg.Servers[1].Enabled {
		t.Errorf("servers = %+v", cfg.Servers)
	}
	if c := cfg.Clients[0]; c.Name != "Kitchen" || c.Address != "10.0.0.5:7000" ||
		c.Config != `{"delay_ms":40}` || c.Volume != 0.6 || !c.Enabled {
		t.Errorf("client = %+v", c)
	}
	if r := cfg.Routes[0]; r.SourceName != "Living Room" || !reflect.DeepEqual(r.DestNames, []string{"Kitchen", "Patio"}) ||
		r.MixMode != "mix" || r.Volume != 0.8 || r.Priority != 2 {
		t.Errorf("route = %+v", r)
	}

	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"pairing", "paired", "sleep_at", "created_at", "updated_at", "do-not-export"} {
		if strings.Contains(string(raw), forbidden) {
			t.Errorf("export contains %q: %s", forbidden, raw)
		}
	}
}

func TestImportConfigRoundTrip(t *testing.T) {
	ctx := context.Background()
	source := seedConfigEnv(t)
	if err := source.db.SetClientPairing(ctx, "c1", `{"secret":"old-machine"}`); err != nil {
		t.Fatal(err)
	}
	before, err := source.svc.ExportConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}

	target := newEnv(t, "")
	res, err := target.svc.ImportConfig(ctx, before, false)
	if err != nil {
		t.Fatal(err)
	}
	if *res != (ImportResult{Servers: 2, Clients: 2, Routes: 2}) {
		t.Errorf("result = %+v", res)
	}
	after, err := target.svc.ExportConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Errorf("round trip changed the document:\n before: %+v\n after:  %+v", before, after)
	}

	st := target.svc.Status()
	if len(st.Adapters) != 3 { // s2 is disabled
		t.Errorf("adapters = %+v", st.Adapters)
	}
	if len(target.svc.Routes()) != 2 {
		t.Errorf("routes = %+v", target.svc.Routes())
	}
	if c, err := target.svc.Client(ctx, "c1"); err != nil || c.Volume != 0.6 || c.Paired {
		t.Errorf("client c1 = %+v, %v", c, err)
	}
	if s, err := target.svc.Server(ctx, "s2"); err != nil || s.Enabled {
		t.Errorf("server s2 = %+v, %v", s, err)
	}

	// Importing the same document again restarts nothing.
	serverStarts := target.factory.starts("s1")
	clientConnects := target.factory.connects("c1")
	if _, err := target.svc.ImportConfig(ctx, before, false); err != nil {
		t.Fatal(err)
	}
	if target.factory.starts("s1") != serverStarts || target.factory.connects("c1") != clientConnects {
		t.Error("unchanged import restarted an adapter")
	}
}

func TestImportConfigRejectsInvalidDocumentWithoutChanges(t *testing.T) {
	e := seedConfigEnv(t)
	ctx := context.Background()
	before, err := e.svc.ExportConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	valid := func() *Config {
		return &Config{
			Version: ConfigVersion,
			Servers: []ConfigServer{{ID: "s1", Name: "Living Room", Protocol: "fake", Enabled: true, Config: `{"x":1}`}},
			Clients: []ConfigClient{{ID: "c1", Name: "Kitchen", Protocol: "fake", Address: "10.0.0.5:7000", Enabled: true, Config: `{"delay_ms":40}`, Volume: 0.6}},
			Routes:  []ConfigRoute{{ID: "r1", Name: "Main", SourceName: "Living Room", DestNames: []string{"Kitchen"}, MixMode: "mix", Volume: 0.8, Enabled: true, Priority: 2}},
		}
	}
	cases := map[string]*Config{
		"bad version":     func() *Config { c := valid(); c.Version = 2; return c }(),
		"missing servers": func() *Config { c := valid(); c.Servers = nil; return c }(),
		"null clients":    func() *Config { c := valid(); c.Clients = nil; return c }(),
		"duplicate server id": func() *Config {
			c := valid()
			c.Servers = append(c.Servers, c.Servers[0])
			return c
		}(),
		"same id for server and client": func() *Config {
			c := valid()
			c.Clients[0].ID = "s1"
			return c
		}(),
		"unsupported server protocol": func() *Config {
			c := valid()
			c.Servers[0].Protocol = "nope"
			return c
		}(),
		"missing server name": func() *Config {
			c := valid()
			c.Servers[0].Name = ""
			return c
		}(),
		"client volume out of range": func() *Config {
			c := valid()
			c.Clients[0].Volume = 1.5
			return c
		}(),
		"route volume out of range": func() *Config {
			c := valid()
			c.Routes[0].Volume = 2
			return c
		}(),
		"route without destination": func() *Config {
			c := valid()
			c.Routes[0].DestNames = nil
			return c
		}(),
		"valid record before invalid record": func() *Config {
			c := valid()
			c.Servers = []ConfigServer{
				{ID: "s9", Name: "New", Protocol: "fake", Enabled: true},
				c.Servers[0],
			}
			c.Servers[1].Protocol = "nope"
			return c
		}(),
	}
	serverStarts := e.factory.starts("s1")
	clientConnects := e.factory.connects("c1")
	adaptersBefore := len(e.svc.Status().Adapters)
	for name, cfg := range cases {
		t.Run(name, func(t *testing.T) {
			for _, replace := range []bool{false, true} {
				if _, err := e.svc.ImportConfig(ctx, cfg, replace); !isInvalid(err) {
					t.Errorf("ImportConfig(replace=%v) = %v, want InvalidError", replace, err)
				}
			}
			after, err := e.svc.ExportConfig(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, after) {
				t.Errorf("invalid import changed configuration:\n before: %+v\n after:  %+v", before, after)
			}
			if len(e.svc.Status().Adapters) != adaptersBefore || e.factory.starts("s1") != serverStarts || e.factory.connects("c1") != clientConnects {
				t.Error("invalid import changed running adapters")
			}
			if len(e.svc.Routes()) != 2 {
				t.Errorf("invalid import changed routes: %+v", e.svc.Routes())
			}
		})
	}
}

func TestImportConfigUpsertAndReplace(t *testing.T) {
	e := seedConfigEnv(t)
	ctx := context.Background()
	if err := e.db.SetClientPairing(ctx, "c1", `{"secret":"paired"}`); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	if err := e.db.SetClientSleep(ctx, "c1", &until); err != nil {
		t.Fatal(err)
	}
	oldClient, err := e.svc.Client(ctx, "c1")
	if err != nil {
		t.Fatal(err)
	}
	serverStarts := e.factory.starts("s1")
	clientConnects := e.factory.connects("c1")

	doc := &Config{
		Version: ConfigVersion,
		Servers: []ConfigServer{{ID: "s1", Name: "Living Room", Protocol: "fake", Enabled: true, Config: `{"x":1}`}},
		Clients: []ConfigClient{{ID: "c1", Name: "Kitchen", Protocol: "fake", Address: "10.0.0.5:7000", Enabled: true, Config: `{"delay_ms":40}`, Volume: 0.25}},
		Routes:  []ConfigRoute{{ID: "r1", Name: "Main", SourceName: "Living Room", DestNames: []string{"Kitchen", "Patio"}, MixMode: "mix", Volume: 0.5, Enabled: true, Priority: 2}},
	}

	// Without replace, records absent from the document stay.
	if _, err := e.svc.ImportConfig(ctx, doc, false); err != nil {
		t.Fatal(err)
	}
	for kind, id := range map[string]string{"server": "s2", "client": "c2", "route": "r2"} {
		var err error
		switch kind {
		case "server":
			_, err = e.svc.Server(ctx, id)
		case "client":
			_, err = e.svc.Client(ctx, id)
		case "route":
			_, err = e.svc.Route(id)
		}
		if err != nil {
			t.Errorf("%s %s was deleted without replace: %v", kind, id, err)
		}
	}
	if e.factory.starts("s1") != serverStarts {
		t.Error("unchanged server was restarted")
	}
	if e.factory.connects("c1") != clientConnects {
		t.Error("volume-only change restarted the client")
	}
	got, err := e.svc.Client(ctx, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Volume != 0.25 {
		t.Errorf("volume = %v, want 0.25", got.Volume)
	}
	if got.Pairing != `{"secret":"paired"}` || !got.Paired {
		t.Error("import lost pairing keys")
	}
	if got.SleepAt == nil || !got.SleepAt.Equal(until) {
		t.Errorf("sleep timer = %v, want %v", got.SleepAt, until)
	}
	if !got.CreatedAt.Equal(oldClient.CreatedAt) {
		t.Errorf("created_at changed from %v to %v", oldClient.CreatedAt, got.CreatedAt)
	}
	if r, _ := e.svc.Route("r1"); r.Volume != 0.5 {
		t.Errorf("route volume = %v, want 0.5", r.Volume)
	}
	if len(e.svc.Status().Adapters) != 3 {
		t.Errorf("adapters = %+v", e.svc.Status().Adapters)
	}

	// With replace, absent records are deleted and stop running.
	if _, err := e.svc.ImportConfig(ctx, doc, true); err != nil {
		t.Fatal(err)
	}
	for kind, id := range map[string]string{"server": "s2", "client": "c2", "route": "r2"} {
		var err error
		switch kind {
		case "server":
			_, err = e.svc.Server(ctx, id)
		case "client":
			_, err = e.svc.Client(ctx, id)
		case "route":
			_, err = e.svc.Route(id)
		}
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s %s survived replace: %v", kind, id, err)
		}
	}
	if len(e.svc.Status().Adapters) != 2 {
		t.Errorf("adapters after replace = %+v", e.svc.Status().Adapters)
	}
	if len(e.svc.Routes()) != 1 || e.svc.Routes()[0].ID != "r1" {
		t.Errorf("routes after replace = %+v", e.svc.Routes())
	}
	if e.factory.starts("s1") != serverStarts || e.factory.connects("c1") != clientConnects {
		t.Error("replace restarted an unchanged adapter")
	}
	if got, _ := e.svc.Client(ctx, "c1"); !got.Paired || got.SleepAt == nil {
		t.Error("replace lost pairing keys or sleep timer of a retained client")
	}
}

func TestImportConfigRuntimeFailureRollsBack(t *testing.T) {
	e := seedConfigEnv(t)
	ctx := context.Background()
	if err := e.db.SetClientPairing(ctx, "c1", `{"secret":"paired"}`); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	if err := e.db.SetClientSleep(ctx, "c1", &until); err != nil {
		t.Fatal(err)
	}
	before, err := e.svc.ExportConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// The document removes everything and adds one server whose start fails.
	doc := &Config{
		Version: ConfigVersion,
		Servers: []ConfigServer{
			{ID: "s1", Name: "Living Room", Protocol: "fake", Enabled: true, Config: `{"x":1}`},
			{ID: "s3", Name: "Broken", Protocol: "fake", Enabled: true},
		},
		Clients: []ConfigClient{},
		Routes:  []ConfigRoute{},
	}
	e.factory.startErr = errors.New("address in use")
	e.factory.startErrID = "s3"
	if _, err := e.svc.ImportConfig(ctx, doc, true); err == nil || isInvalid(err) {
		t.Fatalf("ImportConfig = %v, want runtime error", err)
	}

	after, err := e.svc.ExportConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Errorf("failed import was not rolled back in the database:\n before: %+v\n after:  %+v", before, after)
	}
	got, err := e.svc.Client(ctx, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Pairing != `{"secret":"paired"}` || got.SleepAt == nil || !got.SleepAt.Equal(until) {
		t.Errorf("rollback lost client secrets/timer: %+v", got)
	}
	st := e.svc.Status()
	if len(st.Adapters) != 3 {
		t.Errorf("adapters after rollback = %+v", st.Adapters)
	}
	for _, a := range st.Adapters {
		if a.ID == "s3" {
			t.Error("failed import left s3 running")
		}
	}
	if routes := e.svc.Routes(); len(routes) != 2 {
		t.Errorf("routes after rollback = %+v", routes)
	}
	e.svc.sleepMu.Lock()
	timer := e.svc.sleepers["c1"]
	e.svc.sleepMu.Unlock()
	if timer == nil {
		t.Error("rollback did not restore the sleep timer")
	}
}

func TestImportConfigCrossKindIDConflict(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	if err := e.svc.CreateServer(ctx, &db.Server{ID: "shared", Name: "Server", Protocol: "fake"}); err != nil {
		t.Fatal(err)
	}
	doc := &Config{
		Version: ConfigVersion,
		Servers: []ConfigServer{},
		Clients: []ConfigClient{{ID: "shared", Name: "Client", Protocol: "fake", Address: "10.0.0.9:7000", Enabled: false, Volume: 1}},
		Routes:  []ConfigRoute{},
	}
	if _, err := e.svc.ImportConfig(ctx, doc, false); !isInvalid(err) {
		t.Fatalf("import without replace = %v, want InvalidError", err)
	}
	if _, err := e.svc.Server(ctx, "shared"); err != nil {
		t.Errorf("conflicting import removed the server: %v", err)
	}
	if _, err := e.svc.ImportConfig(ctx, doc, true); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Client(ctx, "shared"); err != nil {
		t.Errorf("client not imported: %v", err)
	}
	if _, err := e.svc.Server(ctx, "shared"); !errors.Is(err, ErrNotFound) {
		t.Errorf("old server not replaced: %v", err)
	}
}
