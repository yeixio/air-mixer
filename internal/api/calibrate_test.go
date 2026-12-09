package api

import (
	"testing"

	"github.com/yeixio/air-mixer/internal/db"
	"github.com/yeixio/air-mixer/internal/service"
)

func TestDelayAndClick(t *testing.T) {
	a := newTestAPI(t, nil)
	a.expect("POST", "/api/clients", `{"id":"k","name":"Kitchen","protocol":"fake"}`, 201, nil)
	a.expect("POST", "/api/clients", `{"id":"d","name":"Den","protocol":"fake"}`, 201, nil)

	var c db.Client
	a.expect("PUT", "/api/clients/k/delay", `{"delay_ms":85.4}`, 200, &c)
	if c.Config != `{"delay_ms":85}` {
		t.Errorf("config after setting the delay = %s", c.Config)
	}
	a.expect("PUT", "/api/clients/k/delay", `{}`, 400, nil)
	a.expect("PUT", "/api/clients/k/delay", `{"delay_ms":-5}`, 400, nil)
	a.expect("PUT", "/api/clients/k/delay", `{"delay_ms":999999}`, 400, nil)
	a.expect("PUT", "/api/clients/nope/delay", `{"delay_ms":5}`, 404, nil)

	var st service.Click
	a.expect("GET", "/api/calibration/click", "", 200, &st)
	if st.Playing {
		t.Errorf("a click plays before it is started: %+v", st)
	}
	a.expect("POST", "/api/calibration/click", `{"clients":[]}`, 400, nil)
	a.expect("POST", "/api/calibration/click", `{"clients":["nope"]}`, 404, nil)
	a.expect("POST", "/api/calibration/click", `{"clients":["k","d"]}`, 200, &st)
	if !st.Playing || len(st.Clients) != 2 {
		t.Errorf("started click = %+v", st)
	}
	st = service.Click{}
	a.expect("DELETE", "/api/calibration/click", "", 200, &st)
	if st.Playing {
		t.Errorf("stopped click = %+v", st)
	}
}
