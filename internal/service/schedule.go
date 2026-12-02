package service

import (
	"context"
	"slices"
	"time"

	"github.com/yeixio/air-mixer/internal/db"
)

// SetSceneSchedule makes a scene turn itself on at a time of day, on the
// given days of the week or on every day; nil removes its schedule. The
// scene is named by ID or by name.
func (s *Service) SetSceneSchedule(ctx context.Context, idOrName string, sch *db.SceneSchedule) (*db.Scene, error) {
	v, err := s.Scene(ctx, idOrName)
	if err != nil {
		return nil, err
	}
	if sch != nil {
		t, err := time.Parse("15:04", sch.Time)
		if err != nil {
			return nil, invalidCode("schedule_invalid", nil)
		}
		days := []int{}
		for _, d := range sch.Days {
			if d < 0 || d > 6 {
				return nil, invalidCode("schedule_invalid", nil)
			}
			if !slices.Contains(days, d) {
				days = append(days, d)
			}
		}
		slices.Sort(days)
		if len(days) == 7 {
			days = []int{} // every day
		}
		sch = &db.SceneSchedule{Time: t.Format("15:04"), Days: days}
	}
	if err := s.db.SetSceneSchedule(ctx, v.ID, sch); err != nil {
		return nil, err
	}
	return s.db.GetScene(ctx, v.ID)
}

// RunSchedules turns on every scene scheduled for the minute of now, on
// now's own clock, and returns how many it turned on.
func (s *Service) RunSchedules(ctx context.Context, now time.Time) (int, error) {
	scenes, err := s.db.ListScenes(ctx)
	if err != nil {
		return 0, err
	}
	clock, day, ran := now.Format("15:04"), int(now.Weekday()), 0
	for _, v := range scenes {
		sch := v.Schedule
		if sch == nil || sch.Time != clock || len(sch.Days) > 0 && !slices.Contains(sch.Days, day) {
			continue
		}
		res, err := s.ApplyScene(ctx, v.ID)
		if err != nil {
			s.log.Error("scheduled scene could not be turned on", "scene", v.Name, "err", err)
			continue
		}
		ran++
		s.log.Info("scheduled scene turned on", "scene", v.Name, "applied", res.Applied, "skipped", len(res.Skipped))
	}
	return ran, nil
}

// maxCatchUp is how far back the schedule loop makes up for minutes it
// slept through, such as a suspended machine. Older ones are dropped: a
// morning scene should not start in the afternoon.
const maxCatchUp = 5 * time.Minute

// startSchedules runs the scene schedules, minute by minute, until
// stopSchedules. Starting twice does nothing.
func (s *Service) startSchedules() {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	if s.schedStop != nil {
		return
	}
	stop, done := make(chan struct{}), make(chan struct{})
	s.schedStop, s.schedDone = stop, done
	go func() {
		defer close(done)
		last := time.Now().Truncate(time.Minute)
		for {
			next := time.Now().Truncate(time.Minute).Add(time.Minute)
			timer := time.NewTimer(time.Until(next))
			select {
			case <-stop:
				timer.Stop()
				return
			case <-timer.C:
			}
			// Wall-clock minutes only: Round(0) drops the monotonic
			// reading, which stands still while the machine sleeps.
			now := time.Now().Round(0).Truncate(time.Minute)
			if now.Sub(last) > maxCatchUp || now.Before(last) {
				last = now.Add(-time.Minute)
			}
			for m := last.Add(time.Minute); !m.After(now); m = m.Add(time.Minute) {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				if _, err := s.RunSchedules(ctx, m); err != nil {
					s.log.Error("scene schedules could not be read", "err", err)
				}
				cancel()
			}
			last = now
		}
	}()
}

func (s *Service) stopSchedules() {
	s.schedMu.Lock()
	stop, done := s.schedStop, s.schedDone
	s.schedStop, s.schedDone = nil, nil
	s.schedMu.Unlock()
	if stop != nil {
		close(stop)
		<-done
	}
}
