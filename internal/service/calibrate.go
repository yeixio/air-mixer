package service

import (
	"context"
	"encoding/json"
	"math"
	"time"

	"github.com/yeixio/air-mixer/internal/audio"
	"github.com/yeixio/air-mixer/internal/router"
)

// SetClientDelay sets how long a speaker's audio is held back, in
// milliseconds, and stores it as the speaker's delay_ms. Most speakers
// take the new delay at once, without a gap; local and PulseAudio outputs
// hold audio back themselves and are restarted to pick it up.
func (s *Service) SetClientDelay(ctx context.Context, id string, ms int) error {
	if ms < 0 || ms > MaxDelayMS {
		return invalidCode("delay_range", map[string]any{"max": MaxDelayMS})
	}
	v, err := s.db.GetClient(ctx, id)
	if err != nil {
		return err
	}
	// Edit the one key and keep the rest of the config as it was stored.
	cfg := map[string]json.RawMessage{}
	if v.Config != "" {
		if err := json.Unmarshal([]byte(v.Config), &cfg); err != nil {
			return invalidCode("invalid_config", map[string]any{"detail": err.Error()})
		}
	}
	if ms == 0 {
		delete(cfg, "delay_ms")
	} else {
		cfg["delay_ms"], _ = json.Marshal(ms)
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	v.Config = string(b)
	if err := s.db.UpdateClient(ctx, v); err != nil {
		return err
	}
	if !v.Enabled {
		return nil
	}
	if v.Protocol == "local" || v.Protocol == "pulse" {
		s.stopClient(id)
		return s.startClient(v)
	}
	s.router.SetSinkDelay(id, routerDelay(v))
	return nil
}

// The calibration click is a short tick once a second, played on a few
// speakers at once. Speakers that are in step play it as one tick; a
// speaker that is early or late plays it apart from the others, and its
// delay can be moved until the ticks land together.
const (
	clickID = "calibration-click"
	// ClickDuration is how long the click runs before it stops by
	// itself, so a forgotten one doesn't tick all night.
	ClickDuration = 3 * time.Minute

	clickChunk = 20 * time.Millisecond   // audio sent to the router at a time
	clickLead  = 60 * time.Millisecond   // how far ahead of real time to stay
	clickTone  = 2000.0                  // Hz
	clickFade  = 1500 * time.Microsecond // the tick dies away this fast
	clickLevel = 0.6
)

// Click is the state of the calibration click.
type Click struct {
	Playing bool `json:"playing"`
	// Clients are the IDs of the speakers it plays on.
	Clients []string `json:"clients"`
	// Until is when it stops by itself.
	Until *time.Time `json:"until,omitempty"`
}

type clicker struct {
	state Click
	stop  chan struct{}
	done  chan struct{}
}

// StartClick plays the calibration click on the given speakers, replacing
// a click that is already running. It plays over whatever the speakers
// are playing, without turning it down.
func (s *Service) StartClick(ctx context.Context, ids []string) (Click, error) {
	if len(ids) == 0 {
		return Click{}, invalidCode("click_needs_speakers", nil)
	}
	names := make([]string, 0, len(ids))
	for _, id := range ids {
		v, err := s.db.GetClient(ctx, id)
		if err != nil {
			return Click{}, err
		}
		names = append(names, v.Name)
	}
	s.clickStart.Lock() // one start at a time
	defer s.clickStart.Unlock()
	s.StopClick()

	s.clickMu.Lock()
	defer s.clickMu.Unlock()
	until := time.Now().Add(ClickDuration).UTC()
	c := &clicker{
		state: Click{Playing: true, Clients: append([]string(nil), ids...), Until: &until},
		stop:  make(chan struct{}),
		done:  make(chan struct{}),
	}
	stream := make(chan []float32, 8)
	s.router.RegisterSource(clickID, clickID, stream)
	one := float32(1) // an announcement that turns nothing down
	err := s.router.AddRoute(router.Route{
		ID: clickID, Name: "Calibration click", SourceName: clickID, DestNames: names,
		MixMode: router.MixModeMix, Volume: 1, Enabled: true, Duck: &one, Transient: true, Aligns: true,
	})
	if err != nil {
		close(stream)
		s.router.UnregisterSource(clickID)
		return Click{}, err
	}
	s.click = c
	go s.runClick(c, stream)
	return c.state, nil
}

// StopClick stops the calibration click, if it is playing.
func (s *Service) StopClick() {
	s.clickMu.Lock()
	c := s.click
	s.click = nil
	s.clickMu.Unlock()
	if c != nil {
		close(c.stop)
		<-c.done
	}
}

// ClickState reports whether the calibration click is playing, and where.
func (s *Service) ClickState() Click {
	s.clickMu.Lock()
	defer s.clickMu.Unlock()
	if s.click == nil {
		return Click{Clients: []string{}}
	}
	return s.click.state
}

func (s *Service) runClick(c *clicker, out chan<- []float32) {
	defer close(c.done)
	s.streamClick(c, out)
	if err := s.router.RemoveRoute(clickID); err != nil {
		s.log.Debug("remove click route", "err", err)
	}
	s.router.UnregisterSource(clickID)
	close(out)
	// Forget it, unless StopClick already has.
	s.clickMu.Lock()
	if s.click == c {
		s.click = nil
	}
	s.clickMu.Unlock()
}

// streamClick feeds the click to the router in real time until it is
// stopped or has run for ClickDuration.
func (s *Service) streamClick(c *clicker, out chan<- []float32) {
	frames := audio.SampleRate * int(clickChunk/time.Millisecond) / 1000
	start := time.Now()
	timer := time.NewTimer(0)
	defer timer.Stop()
	for n := 0; ; n += frames {
		at := time.Duration(n) * time.Second / audio.SampleRate
		if at >= ClickDuration {
			return
		}
		timer.Reset(max(0, at-time.Since(start)-clickLead))
		select {
		case <-c.stop:
			return
		case <-timer.C:
		}
		select {
		case out <- clickSamples(n, frames):
		case <-c.stop:
			return
		}
	}
}

// clickSamples is frames frames of the click track from frame first on:
// silence with a tick at the start of every second.
func clickSamples(first, frames int) []float32 {
	buf := make([]float32, frames*audio.Channels)
	for i := range frames {
		t := float64((first+i)%audio.SampleRate) / audio.SampleRate // seconds into this tick
		if t > 10*clickFade.Seconds() {
			continue
		}
		v := float32(clickLevel * math.Sin(2*math.Pi*clickTone*t) * math.Exp(-t/clickFade.Seconds()))
		for c := range audio.Channels {
			buf[i*audio.Channels+c] = v
		}
	}
	return buf
}
