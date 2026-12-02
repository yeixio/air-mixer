package api

import (
	"testing"
	"time"

	"github.com/yeixio/air-mixer/internal/db"
)

func TestSleepTimer(t *testing.T) {
	a := newTestAPI(t, nil)
	a.expect("POST", "/api/servers", `{"id":"radio","name":"Radio","protocol":"fake"}`, 201, nil)
	a.expect("POST", "/api/clients", `{"id":"bed","name":"Bedroom","protocol":"fake"}`, 201, nil)
	a.expect("PUT", "/api/clients/bed/source", `{"source":"Radio"}`, 200, nil)
	playing := func() bool {
		var routes []struct {
			DestNames []string `json:"dest_names"`
		}
		a.expect("GET", "/api/routes", "", 200, &routes)
		return len(routes) == 1 && len(routes[0].DestNames) == 1
	}

	var c db.Client
	a.expect("PUT", "/api/clients/bed/sleep", `{"minutes":30}`, 200, &c)
	if c.SleepAt == nil || time.Until(*c.SleepAt) < 29*time.Minute || time.Until(*c.SleepAt) > 31*time.Minute {
		t.Fatalf("sleep_at = %v", c.SleepAt)
	}
	a.expect("GET", "/api/clients/bed", "", 200, &c)
	if c.SleepAt == nil {
		t.Error("the timer is not stored")
	}

	// Cancelled: nothing happens.
	c = db.Client{}
	a.expect("PUT", "/api/clients/bed/sleep", `{"minutes":0}`, 200, &c)
	if c.SleepAt != nil || !playing() {
		t.Errorf("after cancelling: sleep_at %v, playing %v", c.SleepAt, playing())
	}

	// Running out: the speaker stops playing, stays on, and the timer is gone.
	a.expect("PUT", "/api/clients/bed/sleep", `{"minutes":0.001}`, 200, nil)
	deadline := time.Now().Add(5 * time.Second)
	for playing() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if playing() {
		t.Fatal("the speaker still plays after its sleep timer ran out")
	}
	for time.Now().Before(deadline) {
		c = db.Client{}
		a.expect("GET", "/api/clients/bed", "", 200, &c)
		if c.SleepAt == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if c.SleepAt != nil || !c.Enabled {
		t.Errorf("after running out: %+v", c)
	}

	a.expect("PUT", "/api/clients/bed/sleep", `{"minutes":-1}`, 400, nil)
	a.expect("PUT", "/api/clients/bed/sleep", `{"minutes":1441}`, 400, nil)
	a.expect("PUT", "/api/clients/bed/sleep", `{}`, 400, nil)
	a.expect("PUT", "/api/clients/nope/sleep", `{"minutes":5}`, 404, nil)

	// Deleting a speaker drops its timer.
	a.expect("PUT", "/api/clients/bed/sleep", `{"minutes":5}`, 200, nil)
	a.expect("DELETE", "/api/clients/bed", "", 204, nil)
}
