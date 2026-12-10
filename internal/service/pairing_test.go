package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/yeixio/air-mixer/internal/db"
	"github.com/yeixio/air-mixer/internal/protocols/airplay"
)

// fakePairing stands in for a receiver that shows the code 2018.
type fakePairing struct {
	closed   bool
	finished bool
}

func (p *fakePairing) Finish(code string) (*airplay.Pairing, error) {
	p.finished = true
	if code != "2018" {
		return nil, airplay.ErrPairingCode
	}
	return &airplay.Pairing{ID: "mixer", Key: make([]byte, 32), PeerID: "tv", PeerKey: make([]byte, 32)}, nil
}

func (p *fakePairing) Close() { p.closed = true }

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var invalid *InvalidError
	if !errors.As(err, &invalid) || invalid.Code != code {
		t.Fatalf("error = %v, want %s", err, code)
	}
}

func TestPairing(t *testing.T) {
	var sessions []*fakePairing
	var asked []string
	orig := startPairing
	startPairing = func(_ context.Context, address, _ string) (pairer, error) {
		if address == "down:7000" {
			return nil, errors.New("connection refused")
		}
		asked = append(asked, address)
		sessions = append(sessions, &fakePairing{})
		return sessions[len(sessions)-1], nil
	}
	t.Cleanup(func() { startPairing = orig })

	e := newEnv(t, "")
	ctx := context.Background()
	plain := &db.Client{Name: "Kitchen", Protocol: "fake", Enabled: true}
	tv := &db.Client{Name: "Office TV", Protocol: "airplay2", Address: "tv:7000", Enabled: true}
	down := &db.Client{Name: "Den TV", Protocol: "airplay2", Address: "down:7000", Enabled: true}
	for _, c := range []*db.Client{plain, tv, down} {
		if err := e.svc.CreateClient(ctx, c); err != nil {
			t.Fatal(err)
		}
	}

	// Only AirPlay 2 speakers pair, and a code needs a pairing to go with.
	_, err := e.svc.StartPairing(ctx, plain.ID)
	wantCode(t, err, "pairing_not_supported")
	wantCode(t, e.svc.FinishPairing(ctx, tv.ID, "2018"), "pairing_not_started")
	_, err = e.svc.StartPairing(ctx, down.ID)
	wantCode(t, err, "pairing_failed")
	if _, err := e.svc.StartPairing(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown speaker: %v", err)
	}

	// Starting shows a code; starting again replaces it.
	st, err := e.svc.StartPairing(ctx, tv.ID)
	if err != nil || !st.Waiting || st.Until == nil || st.Paired {
		t.Fatalf("StartPairing = %+v, %v", st, err)
	}
	if len(asked) != 1 || asked[0] != "tv:7000" {
		t.Fatalf("paired with %v", asked)
	}
	if _, err := e.svc.StartPairing(ctx, tv.ID); err != nil {
		t.Fatal(err)
	}
	if !sessions[0].closed || sessions[1].closed {
		t.Error("starting again did not replace the first pairing")
	}

	// A wrong code ends the pairing and stores nothing.
	wantCode(t, e.svc.FinishPairing(ctx, tv.ID, "0000"), "pairing_wrong_code")
	wantCode(t, e.svc.FinishPairing(ctx, tv.ID, "2018"), "pairing_not_started")
	if got, _ := e.db.GetClient(ctx, tv.ID); got.Paired {
		t.Fatal("a wrong code left a pairing behind")
	}

	// The right one stores the keys and starts the speaker with them.
	if _, err := e.svc.StartPairing(ctx, tv.ID); err != nil {
		t.Fatal(err)
	}
	before := e.factory.client(tv.ID)
	if err := e.svc.FinishPairing(ctx, tv.ID, " 2018 "); err != nil {
		t.Fatal(err)
	}
	got, _ := e.db.GetClient(ctx, tv.ID)
	if !got.Paired || storedPairing(got) == nil || storedPairing(got).PeerID != "tv" {
		t.Fatalf("stored pairing = %q", got.Pairing)
	}
	if e.factory.client(tv.ID) == before {
		t.Error("the speaker was not started again with its keys")
	}
	if st, _ := e.svc.PairingState(ctx, tv.ID); st.Waiting || !st.Paired {
		t.Errorf("state after pairing = %+v", st)
	}

	// The keys never leave: not in the client's JSON, and an edit that
	// comes back without them keeps them.
	b, _ := json.Marshal(got)
	if strings.Contains(string(b), "peer_key") || !strings.Contains(string(b), `"paired":true`) {
		t.Errorf("client JSON = %s", b)
	}
	edit := &db.Client{ID: tv.ID, Name: "Office", Protocol: "airplay2", Address: "tv:7000", Enabled: true}
	if err := e.svc.UpdateClient(ctx, edit); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.db.GetClient(ctx, tv.ID); !got.Paired || got.Name != "Office" {
		t.Errorf("after an edit: paired %v, name %q", got.Paired, got.Name)
	}

	// Forgetting drops them, and gives up a pairing in progress.
	if _, err := e.svc.StartPairing(ctx, tv.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Unpair(ctx, tv.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.db.GetClient(ctx, tv.ID); got.Paired || got.Pairing != "" {
		t.Error("Unpair left the keys")
	}
	if last := sessions[len(sessions)-1]; !last.closed {
		t.Error("Unpair left the pairing in progress open")
	}
}
