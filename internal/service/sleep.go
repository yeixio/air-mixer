package service

import (
	"context"
	"errors"
	"time"

	"github.com/yeixio/air-mixer/internal/db"
)

// MaxSleep is the longest sleep timer.
const MaxSleep = 24 * time.Hour

// SetClientSleep starts a speaker's sleep timer: after d it stops playing,
// as if "nothing" were picked as its source, and stays on. Zero cancels
// the timer. The timer is stored, so it survives a restart.
func (s *Service) SetClientSleep(ctx context.Context, id string, d time.Duration) (*db.Client, error) {
	if d < 0 || d > MaxSleep {
		return nil, invalidCode("sleep_range", map[string]any{"max": int(MaxSleep / time.Minute)})
	}
	var at *time.Time
	if d > 0 {
		t := time.Now().Add(d).UTC()
		at = &t
	}
	if err := s.db.SetClientSleep(ctx, id, at); err != nil {
		return nil, err
	}
	s.scheduleSleep(id, at)
	return s.db.GetClient(ctx, id)
}

// scheduleSleep replaces the running timer of a speaker; nil just stops it.
func (s *Service) scheduleSleep(id string, at *time.Time) {
	s.sleepMu.Lock()
	defer s.sleepMu.Unlock()
	if sl := s.sleepers[id]; sl != nil {
		sl.timer.Stop()
		delete(s.sleepers, id)
	}
	if at == nil || s.sleepStopped {
		return
	}
	if s.sleepers == nil {
		s.sleepers = map[string]*sleeper{}
	}
	sl := &sleeper{}
	sl.timer = time.AfterFunc(time.Until(*at), func() { s.sleepNow(id, sl) })
	s.sleepers[id] = sl
}

// sleeper is one running sleep timer. Its timer is only touched under
// sleepMu; the pointer itself tells a timer that fires whether it is still
// the speaker's current one.
type sleeper struct{ timer *time.Timer }

// sleepNow is a sleep timer running out.
func (s *Service) sleepNow(id string, sl *sleeper) {
	s.sleepMu.Lock()
	current := s.sleepers[id] == sl && !s.sleepStopped
	if current {
		delete(s.sleepers, id)
	}
	s.sleepMu.Unlock()
	if !current {
		return // replaced or cancelled while it was firing
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := s.SetClientSource(ctx, id, "")
	if err == nil {
		err = s.db.SetClientSleep(ctx, id, nil)
	}
	switch {
	case errors.Is(err, db.ErrNotFound): // deleted meanwhile
	case err != nil:
		s.log.Error("sleep timer could not stop the speaker", "id", id, "err", err)
	default:
		s.log.Info("sleep timer ran out, speaker stopped", "id", id)
	}
}

// loadSleep picks the stored sleep timers up again after a restart. One
// that ran out while Air-Mixer was down runs out now.
func (s *Service) loadSleep(clients []*db.Client) {
	for _, c := range clients {
		if c.SleepAt != nil {
			s.scheduleSleep(c.ID, c.SleepAt)
		}
	}
}

// StopTimers stops every sleep timer, the scene schedules and the
// calibration click without
// changing what is stored, for shutting down.
func (s *Service) StopTimers() {
	s.stopSchedules()
	s.StopClick()
	s.sleepMu.Lock()
	defer s.sleepMu.Unlock()
	s.sleepStopped = true
	for id, sl := range s.sleepers {
		sl.timer.Stop()
		delete(s.sleepers, id)
	}
}
