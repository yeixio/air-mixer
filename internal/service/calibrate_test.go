package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/yeixio/air-mixer/internal/audio"
	"github.com/yeixio/air-mixer/internal/db"
)

func TestSetClientDelay(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	c := &db.Client{Name: "Kitchen", Protocol: "fake", Enabled: true, Config: `{"sink":"x"}`}
	if err := e.svc.CreateClient(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.SetClientDelay(ctx, c.ID, 120); err != nil {
		t.Fatal(err)
	}
	if d := e.router.SinkDelay(c.ID); d != 120*time.Millisecond {
		t.Errorf("the router holds audio back by %v, want 120ms", d)
	}
	if got, _ := e.db.GetClient(ctx, c.ID); got.Config != `{"delay_ms":120,"sink":"x"}` {
		t.Errorf("stored config = %s", got.Config)
	}
	// Zero takes the key out again and keeps the rest.
	if err := e.svc.SetClientDelay(ctx, c.ID, 0); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.db.GetClient(ctx, c.ID); got.Config != `{"sink":"x"}` || e.router.SinkDelay(c.ID) != 0 {
		t.Errorf("after zero: config %s, delay %v", got.Config, e.router.SinkDelay(c.ID))
	}
	for _, bad := range []int{-1, MaxDelayMS + 1} {
		if err := e.svc.SetClientDelay(ctx, c.ID, bad); !isInvalid(err) {
			t.Errorf("a delay of %d ms = %v, want invalid", bad, err)
		}
	}
	if err := e.svc.SetClientDelay(ctx, "nope", 10); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown speaker = %v", err)
	}
}

func TestClick(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	ids := speakers(t, e, nil, "Kitchen", "Den")

	if _, err := e.svc.StartClick(ctx, nil); !isInvalid(err) {
		t.Errorf("a click on no speakers = %v, want invalid", err)
	}
	if _, err := e.svc.StartClick(ctx, []string{"nope"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("a click on an unknown speaker = %v", err)
	}
	st, err := e.svc.StartClick(ctx, []string{ids["Kitchen"], ids["Den"]})
	if err != nil {
		t.Fatal(err)
	}
	if !st.Playing || len(st.Clients) != 2 || st.Until == nil {
		t.Fatalf("state = %+v", st)
	}
	r, err := e.router.Route(clickID)
	if err != nil || !r.Transient || len(r.DestNames) != 2 {
		t.Fatalf("click route = %+v, %v", r, err)
	}
	// Both speakers get the tick.
	for _, name := range []string{"Kitchen", "Den"} {
		fc := e.factory.clients[ids[name]]
		deadline := time.After(5 * time.Second)
		for heard := false; !heard; {
			select {
			case p := <-fc.sent:
				for _, v := range p {
					if v > 0.1 {
						heard = true
					}
				}
			case <-deadline:
				t.Fatalf("%s never played the click", name)
			}
		}
	}
	// Starting again replaces it; stopping removes the route.
	if _, err := e.svc.StartClick(ctx, []string{ids["Den"]}); err != nil {
		t.Fatal(err)
	}
	if r, _ := e.router.Route(clickID); len(r.DestNames) != 1 {
		t.Errorf("restarted click plays on %v", r.DestNames)
	}
	e.svc.StopClick()
	e.svc.StopClick()
	if _, err := e.router.Route(clickID); err == nil {
		t.Error("the click route is still there after stopping")
	}
	if st := e.svc.ClickState(); st.Playing {
		t.Errorf("state after stopping = %+v", st)
	}
}

func TestClickSamples(t *testing.T) {
	// The tick sits at the start of each second, and nowhere else.
	first := clickSamples(audio.SampleRate, 882)
	var peak float32
	for _, v := range first {
		peak = max(peak, v)
	}
	if peak < 0.2 || first[0] != 0 {
		t.Errorf("tick peaks at %v and starts at %v", peak, first[0])
	}
	for _, v := range clickSamples(audio.SampleRate/2, 882) {
		if v != 0 {
			t.Fatal("sound between ticks")
		}
	}
}

func TestSpeakersOnOneSourceAreLinedUp(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	if err := e.svc.CreateServer(ctx, &db.Server{Name: "Radio", Protocol: "fake", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	slow := &db.Client{Name: "AirPlay", Protocol: "fake", Address: "2s", Enabled: true}
	quick := &db.Client{Name: "Desk", Protocol: "fake", Address: "50ms", Enabled: true}
	for _, c := range []*db.Client{slow, quick} {
		if err := e.svc.CreateClient(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if st := e.svc.Status(); len(st.Alignment) != 0 {
		t.Fatalf("held back before anything plays: %v", st.Alignment)
	}
	for _, c := range []*db.Client{slow, quick} {
		if err := e.svc.SetClientSource(ctx, c.ID, "Radio"); err != nil {
			t.Fatal(err)
		}
	}
	if st := e.svc.Status(); len(st.Alignment) != 1 || st.Alignment[quick.ID] != 1950 {
		t.Errorf("alignment = %v, want the quick speaker held back 1950 ms", st.Alignment)
	}
	// The click lines speakers up too, even when they share no source.
	if err := e.svc.SetClientSource(ctx, quick.ID, ""); err != nil {
		t.Fatal(err)
	}
	if st := e.svc.Status(); len(st.Alignment) != 0 {
		t.Errorf("alignment after leaving the source = %v", st.Alignment)
	}
	if _, err := e.svc.StartClick(ctx, []string{slow.ID, quick.ID}); err != nil {
		t.Fatal(err)
	}
	if st := e.svc.Status(); st.Alignment[quick.ID] != 1950 {
		t.Errorf("alignment during the click = %v", st.Alignment)
	}
	e.svc.StopClick()
	// A deleted speaker's latency is forgotten.
	if err := e.svc.DeleteClient(ctx, slow.ID); err != nil {
		t.Fatal(err)
	}
	if st := e.svc.Status(); len(st.Alignment) != 0 {
		t.Errorf("alignment after deleting the slow speaker = %v", st.Alignment)
	}
}
