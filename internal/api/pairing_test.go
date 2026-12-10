package api

import (
	"testing"

	"github.com/yeixio/air-mixer/internal/service"
)

func TestPairingEndpoints(t *testing.T) {
	a := newTestAPI(t, nil)
	a.expect("POST", "/api/clients", `{"id":"k","name":"Kitchen","protocol":"fake"}`, 201, nil)

	var st service.PairingState
	a.expect("GET", "/api/clients/k/pairing", "", 200, &st)
	if st.Waiting || st.Paired {
		t.Errorf("state = %+v", st)
	}
	var e errorResponse
	a.expect("POST", "/api/clients/k/pairing", "", 400, &e)
	if e.Code != "pairing_not_supported" {
		t.Errorf("start on a speaker that can't pair: %+v", e)
	}
	a.expect("PUT", "/api/clients/k/pairing", `{"code":"1234"}`, 400, &e)
	if e.Code != "pairing_not_started" {
		t.Errorf("code without a pairing: %+v", e)
	}
	a.expect("PUT", "/api/clients/k/pairing", `{}`, 400, nil)
	a.expect("DELETE", "/api/clients/k/pairing", "", 200, nil)
	a.expect("GET", "/api/clients/nope/pairing", "", 404, nil)
	a.expect("POST", "/api/clients/nope/pairing", "", 404, nil)
}
