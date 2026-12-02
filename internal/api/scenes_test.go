package api

import (
	"testing"

	"github.com/yeixio/air-mixer/internal/db"
	"github.com/yeixio/air-mixer/internal/service"
)

func TestScenes(t *testing.T) {
	a := newTestAPI(t, nil)
	a.expect("POST", "/api/servers", `{"id":"radio","name":"Radio","protocol":"fake"}`, 201, nil)
	a.expect("POST", "/api/servers", `{"id":"phone","name":"Phone","protocol":"fake"}`, 201, nil)
	a.expect("POST", "/api/clients", `{"id":"kitchen","name":"Kitchen","protocol":"fake"}`, 201, nil)
	a.expect("POST", "/api/clients", `{"id":"den","name":"Den","protocol":"fake"}`, 201, nil)
	a.expect("POST", "/api/clients", `{"id":"attic","name":"Attic","protocol":"fake","enabled":false}`, 201, nil)

	var list []db.Scene
	a.expect("GET", "/api/scenes", "", 200, &list)
	if list == nil || len(list) != 0 {
		t.Errorf("empty list = %v; want []", list)
	}

	// Morning: the radio in the kitchen at 30%, the den silent.
	a.expect("PUT", "/api/clients/kitchen/source", `{"source":"Radio"}`, 200, nil)
	a.expect("PUT", "/api/clients/kitchen/volume", `{"volume":0.3}`, 200, nil)
	var morning db.Scene
	a.expect("POST", "/api/scenes", `{"name":" Morning "}`, 201, &morning)
	want := []db.SceneSpeaker{{ClientID: "den", ServerID: "", Volume: 1}, {ClientID: "kitchen", ServerID: "radio", Volume: 0.3}}
	if morning.Name != "Morning" || len(morning.Speakers) != 2 {
		t.Fatalf("saved %+v", morning)
	}
	for _, w := range want {
		found := false
		for _, sp := range morning.Speakers {
			found = found || sp == w
		}
		if !found {
			t.Errorf("scene lacks %+v: %+v", w, morning.Speakers)
		}
	}
	a.expect("POST", "/api/scenes", `{"name":"morning"}`, 400, nil) // the name is taken, whatever its case
	a.expect("POST", "/api/scenes", `{"name":""}`, 400, nil)
	a.expect("POST", "/api/scenes", `{"name":"Nobody","clients":["nope"]}`, 400, nil)

	// Party: the phone everywhere, loud. Then go back to the morning.
	a.expect("PUT", "/api/clients/kitchen/source", `{"source":"Phone"}`, 200, nil)
	a.expect("PUT", "/api/clients/den/source", `{"source":"Phone"}`, 200, nil)
	a.expect("PUT", "/api/clients/kitchen/volume", `{"volume":0.9}`, 200, nil)
	var party db.Scene
	a.expect("POST", "/api/scenes", `{"name":"Party","clients":["kitchen","den"]}`, 201, &party)

	var res service.SceneResult
	a.expect("POST", "/api/scenes/"+morning.ID+"/apply", "", 200, &res)
	if res.Applied != 2 || len(res.Skipped) != 0 {
		t.Errorf("apply = %+v", res)
	}
	plays := func() map[string]string {
		var routes []struct {
			SourceName string   `json:"source_name"`
			DestNames  []string `json:"dest_names"`
			Enabled    bool     `json:"enabled"`
		}
		a.expect("GET", "/api/routes", "", 200, &routes)
		out := map[string]string{}
		for _, r := range routes {
			for _, d := range r.DestNames {
				if r.Enabled {
					out[d] = r.SourceName
				}
			}
		}
		return out
	}
	if p := plays(); p["Kitchen"] != "Radio" || p["Den"] != "" {
		t.Errorf("after Morning: %v", p)
	}
	var kitchen db.Client
	a.expect("GET", "/api/clients/kitchen", "", 200, &kitchen)
	if kitchen.Volume != 0.3 {
		t.Errorf("kitchen volume = %v", kitchen.Volume)
	}

	// Scenes can be recalled by name, and survive a rename of what they use.
	a.expect("PUT", "/api/servers/phone", `{"name":"My phone"}`, 200, nil)
	a.expect("POST", "/api/scenes/party/apply", "", 200, &res)
	if p := plays(); p["Kitchen"] != "My phone" || p["Den"] != "My phone" {
		t.Errorf("after Party: %v", p)
	}

	// A deleted speaker or source is skipped; the rest still applies.
	a.expect("DELETE", "/api/clients/den", "", 204, nil)
	a.expect("POST", "/api/scenes/"+morning.ID+"/apply", "", 200, &res)
	if res.Applied != 1 || len(res.Skipped) != 1 || res.Skipped[0] != "den" {
		t.Errorf("apply without the den = %+v", res)
	}
	a.expect("DELETE", "/api/servers/radio", "", 204, nil)
	a.expect("POST", "/api/scenes/"+morning.ID+"/apply", "", 200, &res)
	if res.Applied != 0 || len(res.Skipped) != 2 {
		t.Errorf("apply without the radio = %+v", res)
	}

	// Rename, and save again over a scene.
	var renamed db.Scene
	a.expect("PUT", "/api/scenes/"+party.ID, `{"name":"Evening"}`, 200, &renamed)
	if renamed.Name != "Evening" || len(renamed.Speakers) != 2 {
		t.Errorf("renamed %+v", renamed)
	}
	a.expect("PUT", "/api/scenes/"+party.ID, `{"name":"Morning"}`, 400, nil)
	a.expect("PUT", "/api/clients/kitchen/source", `{"source":"My phone"}`, 200, nil)
	a.expect("PUT", "/api/clients/kitchen/volume", `{"volume":0.5}`, 200, nil)
	a.expect("PUT", "/api/scenes/"+party.ID, `{"capture":true}`, 200, &renamed)
	if len(renamed.Speakers) != 1 || renamed.Speakers[0] != (db.SceneSpeaker{ClientID: "kitchen", ServerID: "phone", Volume: 0.5}) {
		t.Errorf("captured again: %+v", renamed.Speakers)
	}

	a.expect("GET", "/api/scenes", "", 200, &list)
	if len(list) != 2 || list[0].Name != "Evening" || list[1].Name != "Morning" {
		t.Errorf("list = %+v", list)
	}
	a.expect("GET", "/api/scenes/evening", "", 200, nil)
	a.expect("DELETE", "/api/scenes/"+party.ID, "", 204, nil)
	a.expect("DELETE", "/api/scenes/"+party.ID, "", 404, nil)
	a.expect("POST", "/api/scenes/nope/apply", "", 404, nil)
	a.expect("PUT", "/api/scenes/nope", `{"name":"x"}`, 404, nil)
}
