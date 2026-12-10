package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/yeixio/air-mixer/internal/db"
	"github.com/yeixio/air-mixer/internal/protocols/airplay"
)

// Some AirPlay 2 receivers, Apple TVs above all, only play for a sender
// they were paired with: the receiver shows a four-digit code, the sender
// proves it knows it, and the two swap keys that stand in for the code
// from then on. StartPairing makes the receiver show the code and
// FinishPairing takes it. The keys are stored with the speaker and never
// leave the server.

// PairingWindow is how long a speaker's code is waited for before the
// pairing is given up.
const PairingWindow = 3 * time.Minute

// pairer is a pairing in progress; airplay.PairingSession is one.
type pairer interface {
	Finish(code string) (*airplay.Pairing, error)
	Close()
}

// startPairing opens a pairing with the receiver at address. Tests
// replace it.
var startPairing = func(ctx context.Context, address, name string) (pairer, error) {
	return airplay.StartPairing(ctx, address, name)
}

type pendingPairing struct {
	session pairer
	until   time.Time
	timer   *time.Timer
}

// PairingState says whether a speaker is showing a code.
type PairingState struct {
	// Waiting is set while the speaker shows a code, until Until.
	Waiting bool       `json:"waiting"`
	Until   *time.Time `json:"until,omitempty"`
	// Paired is whether keys from an earlier pairing are stored.
	Paired bool `json:"paired"`
}

// storedPairing returns the keys stored with a client, or nil.
func storedPairing(v *db.Client) *airplay.Pairing {
	if v.Pairing == "" {
		return nil
	}
	p := &airplay.Pairing{}
	if err := json.Unmarshal([]byte(v.Pairing), p); err != nil || !p.Valid() {
		return nil
	}
	return p
}

// pairable returns the address to pair with for a client, or an error when
// its kind of speaker isn't paired with a code.
func pairable(v *db.Client) (string, error) {
	if v.Protocol != "airplay2" {
		return "", invalidCode("pairing_not_supported", nil)
	}
	addr := v.Address
	if addr == "" {
		var cfg ClientConfig
		if err := parseConfig(v.Config, &cfg); err == nil {
			addr = cfg.Address
		}
	}
	if addr == "" {
		return "", invalidCode("airplay_needs_address", nil)
	}
	return addr, nil
}

// PairingState reports where a speaker's pairing stands.
func (s *Service) PairingState(ctx context.Context, id string) (PairingState, error) {
	v, err := s.db.GetClient(ctx, id)
	if err != nil {
		return PairingState{}, err
	}
	st := PairingState{Paired: v.Paired}
	s.pairMu.Lock()
	if p := s.pairings[id]; p != nil {
		until := p.until
		st.Waiting, st.Until = true, &until
	}
	s.pairMu.Unlock()
	return st, nil
}

// StartPairing asks a speaker to show its pairing code. The code is
// waited for until PairingWindow has passed; starting again shows a new
// one.
func (s *Service) StartPairing(ctx context.Context, id string) (PairingState, error) {
	v, err := s.db.GetClient(ctx, id)
	if err != nil {
		return PairingState{}, err
	}
	addr, err := pairable(v)
	if err != nil {
		return PairingState{}, err
	}
	s.CancelPairing(id)
	session, err := startPairing(ctx, addr, "Air-Mixer")
	if err != nil {
		return PairingState{}, invalidCode("pairing_failed", map[string]any{"detail": err.Error()})
	}
	p := &pendingPairing{session: session, until: time.Now().Add(PairingWindow)}
	s.pairMu.Lock()
	if s.pairings == nil {
		s.pairings = make(map[string]*pendingPairing)
	}
	if old := s.pairings[id]; old != nil { // started twice at once
		old.timer.Stop()
		old.session.Close()
	}
	p.timer = time.AfterFunc(PairingWindow, func() {
		s.pairMu.Lock()
		if s.pairings[id] == p {
			delete(s.pairings, id)
		}
		s.pairMu.Unlock()
		session.Close()
	})
	s.pairings[id] = p
	s.pairMu.Unlock()
	until := p.until
	return PairingState{Waiting: true, Until: &until, Paired: v.Paired}, nil
}

// takePairing removes and returns a speaker's pairing in progress.
func (s *Service) takePairing(id string) *pendingPairing {
	s.pairMu.Lock()
	defer s.pairMu.Unlock()
	p := s.pairings[id]
	if p != nil {
		delete(s.pairings, id)
		p.timer.Stop()
	}
	return p
}

// CancelPairing gives up a pairing in progress, if there is one.
func (s *Service) CancelPairing(id string) {
	if p := s.takePairing(id); p != nil {
		p.session.Close()
	}
}

// FinishPairing completes a pairing with the code the speaker shows,
// stores the keys and connects the speaker with them. After a wrong code
// the pairing is over: start again for a new code.
func (s *Service) FinishPairing(ctx context.Context, id, code string) error {
	code = strings.TrimSpace(code)
	if code == "" {
		return invalidCode("pairing_wrong_code", nil)
	}
	v, err := s.db.GetClient(ctx, id)
	if err != nil {
		return err
	}
	p := s.takePairing(id)
	if p == nil {
		return invalidCode("pairing_not_started", nil)
	}
	keys, err := p.session.Finish(code)
	p.session.Close()
	switch {
	case errors.Is(err, airplay.ErrPairingCode):
		return invalidCode("pairing_wrong_code", nil)
	case err != nil:
		return invalidCode("pairing_failed", map[string]any{"detail": err.Error()})
	}
	b, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	if err := s.db.SetClientPairing(ctx, id, string(b)); err != nil {
		return err
	}
	v.Pairing, v.Paired = string(b), true
	s.log.Info("speaker paired", "id", id, "name", v.Name)
	s.stopClient(id)
	if v.Enabled {
		return s.startClient(v)
	}
	return nil
}

// Unpair forgets the keys stored for a speaker and reconnects it without
// them. The speaker keeps its side until it is removed there.
func (s *Service) Unpair(ctx context.Context, id string) error {
	v, err := s.db.GetClient(ctx, id)
	if err != nil {
		return err
	}
	s.CancelPairing(id)
	if v.Pairing == "" {
		return nil
	}
	if err := s.db.SetClientPairing(ctx, id, ""); err != nil {
		return err
	}
	v.Pairing, v.Paired = "", false
	s.stopClient(id)
	if v.Enabled {
		return s.startClient(v)
	}
	return nil
}
