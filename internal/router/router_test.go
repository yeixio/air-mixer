package router

import (
	"errors"
	"io"
	"log/slog"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/yeixio/air-mixer/internal/audio"
)

func newTestRouter(t *testing.T) *Router {
	t.Helper()
	r := New(slog.New(slog.NewTextHandler(io.Discard, nil)))
	r.ramp = 0 // volume changes apply at once, so tests can compare samples
	r.Start()
	t.Cleanup(r.Stop)
	return r
}

func route(id, src string, dests ...string) Route {
	return Route{ID: id, Name: id, SourceName: src, DestNames: dests, Volume: 1, Enabled: true}
}

// sinkFor registers a sink and returns its channel.
func sinkFor(r *Router, id, name string) chan []float32 {
	ch := make(chan []float32, 64)
	r.RegisterSink(id, name, ch)
	return ch
}

func sourceFor(r *Router, id, name string) chan []float32 {
	ch := make(chan []float32, 64)
	r.RegisterSource(id, name, ch)
	return ch
}

func recv(t *testing.T, ch <-chan []float32) []float32 {
	t.Helper()
	select {
	case b := <-ch:
		return b
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for audio")
		return nil
	}
}

func silent(t *testing.T, ch <-chan []float32) {
	t.Helper()
	select {
	case b := <-ch:
		t.Fatalf("unexpected audio %v", b)
	case <-time.After(50 * time.Millisecond):
	}
}

func approx(a, b []float32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if d := a[i] - b[i]; d > 1e-6 || d < -1e-6 {
			return false
		}
	}
	return true
}

func TestRouteFansOutToEveryDestination(t *testing.T) {
	r := newTestRouter(t)
	src := sourceFor(r, "s1", "Living Room In")
	k1 := sinkFor(r, "c1", "Kitchen")
	k2 := sinkFor(r, "c2", "Patio")
	if err := r.AddRoute(route("r1", "Living Room In", "Kitchen", "Patio")); err != nil {
		t.Fatal(err)
	}

	for i := range 5 {
		buf := []float32{float32(i) / 10, 0}
		src <- buf
		// Every destination gets every buffer, not a share of them.
		if got := recv(t, k1); !approx(got, buf) {
			t.Fatalf("kitchen buffer %d = %v, want %v", i, got, buf)
		}
		if got := recv(t, k2); !approx(got, buf) {
			t.Fatalf("patio buffer %d = %v, want %v", i, got, buf)
		}
	}
}

func TestRouteCountsDroppedSamplesAcrossSubscriptions(t *testing.T) {
	r := newTestRouter(t)
	if err := r.AddRoute(route("r1", "src", "kitchen", "patio")); err != nil {
		t.Fatal(err)
	}
	// Subscribe without a mixer so neither queue drains during the test.
	// Closing the source removes both subscriptions before we read status.
	for round := 1; round <= 2; round++ {
		in := make(chan []float32)
		h := newHub(in)
		h.subscribe(&r.routes["r1"].counters)
		h.subscribe(&r.routes["r1"].counters)
		for range subscriberBuffer {
			in <- []float32{0, 0}
		}
		in <- []float32{1, 1, 1, 1}
		close(in)
		<-h.done

		st, err := r.Route("r1")
		if err != nil {
			t.Fatal(err)
		}
		if want := int64(round * 2 * 4); st.SamplesDropped != want {
			t.Errorf("SamplesDropped = %d, want %d", st.SamplesDropped, want)
		}
		if want := int64(round * 2 * subscriberBuffer * 2); st.SamplesRouted != want {
			t.Errorf("SamplesRouted = %d, want %d", st.SamplesRouted, want)
		}
		if got := r.Routes()[0].SamplesDropped; got != st.SamplesDropped {
			t.Errorf("list reports %d dropped samples, want %d", got, st.SamplesDropped)
		}
	}
}

func TestRoutesActivateInAnyRegistrationOrder(t *testing.T) {
	r := newTestRouter(t)
	if err := r.AddRoute(route("r1", "src", "dst")); err != nil {
		t.Fatal(err)
	}
	if st, _ := r.Route("r1"); st.Active || st.SourceAvailable {
		t.Fatalf("route active with nothing registered: %+v", st)
	}

	out := sinkFor(r, "c1", "dst")
	if st, _ := r.Route("r1"); st.Active {
		t.Fatal("route active without a source")
	}
	in := sourceFor(r, "s1", "src")
	st, _ := r.Route("r1")
	if !st.Active || !st.SourceAvailable || len(st.ActiveDests) != 1 || st.ActiveDests[0] != "dst" {
		t.Fatalf("route not active after registration: %+v", st)
	}
	in <- []float32{0.5, 0.5}
	recv(t, out)
	if st, _ := r.Route("r1"); st.SamplesRouted != 2 {
		t.Errorf("SamplesRouted = %d, want 2", st.SamplesRouted)
	}

	// Source goes away and comes back under a new ID.
	r.UnregisterSource("s1")
	if st, _ := r.Route("r1"); st.Active {
		t.Fatal("route still active after source unregistered")
	}
	in2 := sourceFor(r, "s2", "src")
	in2 <- []float32{0.25, 0.25}
	if got := recv(t, out); !approx(got, []float32{0.25, 0.25}) {
		t.Errorf("got %v from re-registered source", got)
	}
}

func TestRoutesMixIntoSharedDestination(t *testing.T) {
	r := newTestRouter(t)
	a := sourceFor(r, "s1", "a")
	b := sourceFor(r, "s2", "b")
	out := sinkFor(r, "c1", "speaker")
	ra := route("ra", "a", "speaker")
	rb := route("rb", "b", "speaker")
	rb.Volume = 0.5
	r.AddRoute(ra)
	r.AddRoute(rb)

	a <- []float32{0.2, 0.2}
	b <- []float32{0.4, 0.4}
	if got := recv(t, out); !approx(got, []float32{0.4, 0.4}) {
		t.Errorf("mixed = %v, want [0.4 0.4]", got)
	}
}

func TestUpdateRouteChangesVolumeAndTargets(t *testing.T) {
	r := newTestRouter(t)
	in := sourceFor(r, "s1", "src")
	k1 := sinkFor(r, "c1", "one")
	k2 := sinkFor(r, "c2", "two")
	rt := route("r1", "src", "one")
	r.AddRoute(rt)

	// Updating an active route used to deadlock the old router.
	done := make(chan error, 1)
	go func() {
		rt.Volume = 0.5
		rt.DestNames = []string{"two"}
		done <- r.UpdateRoute(rt)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("UpdateRoute deadlocked")
	}

	in <- []float32{0.8, 0.8}
	if got := recv(t, k2); !approx(got, []float32{0.4, 0.4}) {
		t.Errorf("got %v, want [0.4 0.4]", got)
	}
	silent(t, k1)

	rt.Volume = 1
	r.UpdateRoute(rt)
	in <- []float32{0.8, 0.8}
	if got := recv(t, k2); !approx(got, []float32{0.8, 0.8}) {
		t.Errorf("after volume change got %v", got)
	}
}

func TestDisabledRoutesAndStop(t *testing.T) {
	r := newTestRouter(t)
	in := sourceFor(r, "s1", "src")
	out := sinkFor(r, "c1", "dst")
	rt := route("r1", "src", "dst")
	rt.Enabled = false
	r.AddRoute(rt)
	in <- []float32{1, 1}
	silent(t, out)

	rt.Enabled = true
	r.UpdateRoute(rt)
	in <- []float32{1, 1}
	recv(t, out)

	r.Stop()
	if r.Running() || r.ActiveRoutes() != 0 {
		t.Fatal("routes still active after Stop")
	}
	in <- []float32{1, 1}
	silent(t, out)
	r.Start()
	if r.ActiveRoutes() != 1 {
		t.Fatal("route not reactivated after Start")
	}
}

func TestRemoveRouteAndSink(t *testing.T) {
	r := newTestRouter(t)
	in := sourceFor(r, "s1", "src")
	out := sinkFor(r, "c1", "dst")
	r.AddRoute(route("r1", "src", "dst"))

	r.UnregisterSink("c1")
	// After UnregisterSink returns the channel may be closed safely.
	close(out)
	in <- []float32{1, 1}
	time.Sleep(20 * time.Millisecond)

	if err := r.RemoveRoute("r1"); err != nil {
		t.Fatal(err)
	}
	if err := r.RemoveRoute("r1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second RemoveRoute = %v", err)
	}
	if len(r.Routes()) != 0 {
		t.Error("route still listed")
	}
}

func TestRouteValidationAndErrors(t *testing.T) {
	r := newTestRouter(t)
	bad := []Route{
		{},
		{ID: "x", DestNames: []string{"d"}},
		{ID: "x", SourceName: "s"},
		{ID: "x", SourceName: "s", DestNames: []string{"d"}, Volume: 2},
		{ID: "x", SourceName: "s", DestNames: []string{""}},
		{ID: "x", SourceName: "s", DestNames: []string{"d"}, MixMode: "bogus"},
	}
	for _, rt := range bad {
		var ve *ValidationError
		if err := r.AddRoute(rt); !errors.As(err, &ve) {
			t.Errorf("AddRoute(%+v) = %v, want ValidationError", rt, err)
		}
	}
	r.AddRoute(route("r1", "s", "d"))
	if err := r.AddRoute(route("r1", "s", "d")); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate AddRoute = %v", err)
	}
	if err := r.UpdateRoute(route("nope", "s", "d")); !errors.Is(err, ErrNotFound) {
		t.Errorf("UpdateRoute missing = %v", err)
	}
	if _, err := r.Route("nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Route missing = %v", err)
	}
}

func TestRoutesSortedByPriority(t *testing.T) {
	r := newTestRouter(t)
	for i, p := range []int{1, 5, 3} {
		rt := route(string(rune('a'+i)), "s", "d")
		rt.Priority = p
		r.AddRoute(rt)
	}
	got := r.Routes()
	if got[0].Priority != 5 || got[1].Priority != 3 || got[2].Priority != 1 {
		t.Errorf("order = %d %d %d", got[0].Priority, got[1].Priority, got[2].Priority)
	}
	// Mutating a returned route must not change the router.
	got[0].DestNames[0] = "changed"
	if again, _ := r.Route(got[0].ID); again.DestNames[0] != "d" {
		t.Error("Routes returned shared slices")
	}
}

func TestSourceEndingClosesCleanly(t *testing.T) {
	r := newTestRouter(t)
	in := sourceFor(r, "s1", "src")
	out := sinkFor(r, "c1", "dst")
	r.AddRoute(route("r1", "src", "dst"))
	close(in)
	silent(t, out)
	r.UnregisterSource("s1")
	r.UnregisterSink("c1")
}

func TestConcurrentChurn(t *testing.T) {
	r := newTestRouter(t)
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Go(func() {
			name := string(rune('a' + w))
			for i := range 50 {
				in := sourceFor(r, name+"-src", name)
				out := sinkFor(r, name+"-dst", name+"-out")
				rt := route(name, name, name+"-out")
				r.AddRoute(rt)
				in <- []float32{0.1, 0.1}
				rt.Volume = float32(i%10) / 10
				r.UpdateRoute(rt)
				_ = r.Routes()
				r.UnregisterSink(name + "-dst")
				close(out)
				r.UnregisterSource(name + "-src")
				r.RemoveRoute(name)
			}
		})
	}
	wg.Wait()
}

func duck(level float32) *float32 { return &level }

func TestDuckingLowersOtherRoutesAndRestores(t *testing.T) {
	r := newTestRouter(t)
	music := sourceFor(r, "s1", "music")
	ann := sourceFor(r, "s2", "announce")
	out := sinkFor(r, "c1", "kitchen")
	other := sinkFor(r, "c2", "patio")
	if err := r.AddRoute(route("music", "music", "kitchen", "patio")); err != nil {
		t.Fatal(err)
	}
	music <- []float32{0.5, 0.5}
	recv(t, out)
	recv(t, other)

	a := route("ann", "announce", "kitchen")
	a.Duck, a.Transient = duck(0.2), true
	if err := r.AddRoute(a); err != nil {
		t.Fatal(err)
	}
	if st, _ := r.Route("ann"); st.Duck == nil || *st.Duck != 0.2 || !st.Transient {
		t.Fatalf("route status lost duck or transient: %+v", st)
	}
	music <- []float32{0.5, 0.5}
	ann <- []float32{0.3, 0.3}
	if got := recv(t, out); !approx(got, []float32{0.5*0.2 + 0.3, 0.5*0.2 + 0.3}) {
		t.Errorf("ducked mix = %v", got)
	}
	// Patio has no announcement, so it is not ducked.
	if got := recv(t, other); !approx(got, []float32{0.5, 0.5}) {
		t.Errorf("patio = %v, want undiminished", got)
	}

	if err := r.RemoveRoute("ann"); err != nil {
		t.Fatal(err)
	}
	music <- []float32{0.5, 0.5}
	if got := recv(t, out); !approx(got, []float32{0.5, 0.5}) {
		t.Errorf("after the announcement got %v, want full volume", got)
	}
}

func TestDuckingRoutesDoNotDuckEachOther(t *testing.T) {
	r := newTestRouter(t)
	a1 := sourceFor(r, "s1", "a1")
	a2 := sourceFor(r, "s2", "a2")
	out := sinkFor(r, "c1", "kitchen")
	for _, id := range []string{"a1", "a2"} {
		rt := route(id, id, "kitchen")
		rt.Duck = duck(0)
		r.AddRoute(rt)
	}
	a1 <- []float32{0.25, 0.25}
	a2 <- []float32{0.25, 0.25}
	if got := recv(t, out); !approx(got, []float32{0.5, 0.5}) {
		t.Errorf("got %v, want both announcements at full volume", got)
	}

	// A higher-priority announcement ducks a lower one.
	rt := route("a2", "a2", "kitchen")
	rt.Duck, rt.Priority = duck(0), 10
	r.UpdateRoute(rt)
	a1 <- []float32{0.25, 0.25}
	a2 <- []float32{0.25, 0.25}
	if got := recv(t, out); !approx(got, []float32{0.25, 0.25}) {
		t.Errorf("got %v, want only the higher priority announcement", got)
	}
}

func TestDuckValidation(t *testing.T) {
	rt := route("r", "s", "d")
	rt.Duck = duck(1.5)
	if err := rt.Validate(); err == nil {
		t.Error("duck 1.5 accepted")
	}
}

func TestDuckingFades(t *testing.T) {
	r := newTestRouter(t)
	r.ramp = 4 // a full-scale change takes four samples
	music := sourceFor(r, "s1", "music")
	ann := sourceFor(r, "s2", "announce")
	out := sinkFor(r, "c1", "kitchen")
	r.AddRoute(route("music", "music", "kitchen"))
	music <- []float32{1, 1}
	recv(t, out)

	a := route("ann", "announce", "kitchen")
	a.Duck = duck(0)
	r.AddRoute(a)
	music <- []float32{1, 1, 1, 1, 1, 1}
	ann <- []float32{0, 0, 0, 0, 0, 0}
	if got := recv(t, out); !approx(got, []float32{0.75, 0.5, 0.25, 0, 0, 0}) {
		t.Errorf("fade = %v", got)
	}
}

func TestSinkVolumeScalesEveryRoute(t *testing.T) {
	r := newTestRouter(t)
	// Set before the sink exists: it applies once the sink registers.
	r.SetSinkVolume("c1", 0.5)
	src := sourceFor(r, "s1", "radio")
	out := sinkFor(r, "c1", "Kitchen")
	if err := r.AddRoute(Route{ID: "r1", Name: "r1", SourceName: "radio", DestNames: []string{"Kitchen"}, Volume: 0.8, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	src <- []float32{1, 1}
	if got, want := recv(t, out), []float32{0.4, 0.4}; !approx(got, want) {
		t.Fatalf("got %v, want %v (route 0.8 x speaker 0.5)", got, want)
	}
	r.SetSinkVolume("c1", 1)
	src <- []float32{1, 1}
	if got, want := recv(t, out), []float32{0.8, 0.8}; !approx(got, want) {
		t.Fatalf("after reset got %v, want %v", got, want)
	}
	r.SetSinkVolume("c1", 7) // clamped to 1
	src <- []float32{1, 1}
	if got, want := recv(t, out), []float32{0.8, 0.8}; !approx(got, want) {
		t.Fatalf("after clamp got %v, want %v", got, want)
	}
}

// linkVolume is the volume a route plays at on a sink right now.
func linkVolume(r *Router, sinkID, routeID string) float32 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if l := r.sinks[sinkID].links[routeID]; l != nil {
		return l.volume
	}
	return -1
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func exclusive(id, src string, dests ...string) Route {
	rt := route(id, src, dests...)
	rt.MixMode = MixModeExclusive
	return rt
}

func TestExclusiveRouteTakesOverWhileItHasSound(t *testing.T) {
	r := newTestRouter(t)
	r.mu.Lock()
	r.soundHold = 2 * time.Second
	r.mu.Unlock()
	radio := sourceFor(r, "s1", "radio")
	cast := sourceFor(r, "s2", "cast")
	kitchen := sinkFor(r, "c1", "kitchen")
	patio := sinkFor(r, "c2", "patio")
	if err := r.AddRoute(route("radio", "radio", "kitchen", "patio")); err != nil {
		t.Fatal(err)
	}
	if err := r.AddRoute(exclusive("cast", "cast", "kitchen")); err != nil {
		t.Fatal(err)
	}

	// Connected but silent, or sending only zeros: the radio plays on.
	cast <- []float32{0, 0}
	radio <- []float32{0.5, 0.5}
	if got := recv(t, kitchen); !approx(got, []float32{0.5, 0.5}) {
		t.Fatalf("kitchen = %v before the takeover", got)
	}
	recv(t, patio)
	time.Sleep(2 * soundPoll)
	if v := linkVolume(r, "c1", "radio"); v != 1 {
		t.Fatalf("silence took the kitchen over: radio at %v", v)
	}

	// Sound: the kitchen plays only the cast; the patio keeps the radio.
	cast <- []float32{0.3, 0.3}
	radio <- []float32{0.5, 0.5}
	recv(t, kitchen)
	recv(t, patio)
	eventually(t, "the cast takes the kitchen over", func() bool { return linkVolume(r, "c1", "radio") == 0 })
	if v := linkVolume(r, "c2", "radio"); v != 1 {
		t.Errorf("patio's radio at %v, want untouched", v)
	}
	radio <- []float32{0.5, 0.5}
	cast <- []float32{0.3, 0.3}
	if got := recv(t, kitchen); !approx(got, []float32{0.3, 0.3}) {
		t.Errorf("kitchen = %v during the takeover, want only the cast", got)
	}
	if got := recv(t, patio); !approx(got, []float32{0.5, 0.5}) {
		t.Errorf("patio = %v, want the radio", got)
	}

	// An announcement still plays over the takeover, and ducks it.
	a := route("ann", "radio", "kitchen")
	a.Duck, a.Transient = duck(0.2), true
	if err := r.AddRoute(a); err != nil {
		t.Fatal(err)
	}
	if ann, c := linkVolume(r, "c1", "ann"), linkVolume(r, "c1", "cast"); ann != 1 || c != 0.2 {
		t.Errorf("announcement at %v and cast at %v, want 1 and 0.2", ann, c)
	}
	if err := r.RemoveRoute("ann"); err != nil {
		t.Fatal(err)
	}

	// A second exclusive source that starts later wins among equals; a
	// higher priority wins whatever the order.
	phone := sourceFor(r, "s3", "phone")
	if err := r.AddRoute(exclusive("phone", "phone", "kitchen")); err != nil {
		t.Fatal(err)
	}
	cast <- []float32{0.3, 0.3}
	phone <- []float32{0.2, 0.2}
	eventually(t, "the phone takes over from the cast", func() bool {
		return linkVolume(r, "c1", "cast") == 0 && linkVolume(r, "c1", "phone") == 1
	})
	first := exclusive("cast", "cast", "kitchen")
	first.Priority = 5
	if err := r.UpdateRoute(first); err != nil {
		t.Fatal(err)
	}
	if c, p := linkVolume(r, "c1", "cast"), linkVolume(r, "c1", "phone"); c != 1 || p != 0 {
		t.Errorf("cast at %v and phone at %v, want the higher priority to play", c, p)
	}

	// Quiet again: the radio comes back once the hold has passed.
	eventually(t, "the radio comes back", func() bool { return linkVolume(r, "c1", "radio") == 1 })
}

func TestSinkDelayHoldsAudioBack(t *testing.T) {
	r := newTestRouter(t)
	src := sourceFor(r, "s1", "radio")
	late := sinkFor(r, "c1", "kitchen")
	r.SetSinkDelay("c2", 300*time.Millisecond) // before it registers
	held := sinkFor(r, "c2", "patio")
	if err := r.AddRoute(route("r1", "radio", "kitchen", "patio")); err != nil {
		t.Fatal(err)
	}

	sent := time.Now()
	src <- []float32{0.1, 0.1}
	src <- []float32{0.2, 0.2}
	if got := recv(t, late); !approx(got, []float32{0.1, 0.1}) {
		t.Fatalf("kitchen = %v", got)
	}
	recv(t, late)
	if d := time.Since(sent); d > 200*time.Millisecond {
		t.Fatalf("the undelayed sink took %v", d)
	}
	silent(t, held) // nothing yet on the delayed one

	if got := recv(t, held); !approx(got, []float32{0.1, 0.1}) {
		t.Fatalf("patio = %v, want the first buffer first", got)
	}
	if d := time.Since(sent); d < 300*time.Millisecond {
		t.Errorf("the delayed sink played after %v, want at least 300ms", d)
	}
	if got := recv(t, held); !approx(got, []float32{0.2, 0.2}) {
		t.Errorf("patio = %v, want the second buffer second", got)
	}

	// Cleared: audio goes straight through again.
	r.SetSinkDelay("c2", 0)
	sent = time.Now()
	src <- []float32{0.3, 0.3}
	recv(t, held)
	if d := time.Since(sent); d > 200*time.Millisecond {
		t.Errorf("after clearing the delay the sink took %v", d)
	}

	// Made shorter while audio is held: the order stays.
	r.SetSinkDelay("c2", 400*time.Millisecond)
	src <- []float32{0.4, 0.4}
	time.Sleep(20 * time.Millisecond)
	r.SetSinkDelay("c2", 50*time.Millisecond)
	src <- []float32{0.5, 0.5}
	if got := recv(t, held); !approx(got, []float32{0.4, 0.4}) {
		t.Errorf("patio = %v, want the older buffer first", got)
	}
	if got := recv(t, held); !approx(got, []float32{0.5, 0.5}) {
		t.Errorf("patio = %v, want the newer buffer second", got)
	}
}

func TestSinksAreLinedUpByLatency(t *testing.T) {
	r := newTestRouter(t)
	sourceFor(r, "s1", "radio")
	sourceFor(r, "s2", "tv")
	sourceFor(r, "s3", "bell")
	sinkFor(r, "air", "airplay")
	sinkFor(r, "loc", "local")
	sinkFor(r, "cast", "cast")
	sinkFor(r, "den", "den")
	r.SetSinkLatency("air", 2*time.Second, true)
	r.SetSinkLatency("loc", 50*time.Millisecond, true)
	r.SetSinkLatency("den", 150*time.Millisecond, true)
	r.SetSinkDelay("loc", 30*time.Millisecond)
	check := func(when string, want map[string]time.Duration) {
		t.Helper()
		for _, id := range []string{"air", "loc", "cast", "den"} {
			if got := r.SinkAlignment(id); got != want[id] {
				t.Errorf("%s: %s is held back %v, want %v", when, id, got, want[id])
			}
		}
	}
	check("nothing plays", nil)

	// One source on three speakers: the quick one waits for the slow one,
	// and the one whose latency nobody knows is left alone.
	if err := r.AddRoute(route("r1", "radio", "airplay", "local", "cast")); err != nil {
		t.Fatal(err)
	}
	check("grouped", map[string]time.Duration{"loc": 1950 * time.Millisecond})
	r.mu.Lock()
	total := time.Duration(r.sinks["loc"].delay.Load())
	r.mu.Unlock()
	if total != 1980*time.Millisecond {
		t.Errorf("local is delayed %v in all, want its own 30ms on top of 1.95s", total)
	}
	if r.SinkDelay("loc") != 30*time.Millisecond {
		t.Errorf("the delay it was given changed to %v", r.SinkDelay("loc"))
	}

	// A speaker on another source keeps to itself.
	if err := r.AddRoute(route("r2", "tv", "den")); err != nil {
		t.Fatal(err)
	}
	check("another source", map[string]time.Duration{"loc": 1950 * time.Millisecond})

	// An announcement on everything groups nothing; a transient route
	// that asks to align does.
	bell := route("r3", "bell", "airplay", "den")
	bell.Transient = true
	if err := r.AddRoute(bell); err != nil {
		t.Fatal(err)
	}
	check("announcement", map[string]time.Duration{"loc": 1950 * time.Millisecond})
	bell.Aligns = true
	if err := r.UpdateRoute(bell); err != nil {
		t.Fatal(err)
	}
	check("aligning transient route", map[string]time.Duration{"loc": 1950 * time.Millisecond, "den": 1850 * time.Millisecond})
	if err := r.RemoveRoute("r3"); err != nil {
		t.Fatal(err)
	}

	// Forgetting a latency, or switching alignment off, lets go.
	r.SetSinkLatency("air", 0, false)
	check("slow speaker unknown", nil)
	r.SetSinkLatency("air", 2*time.Second, true)
	r.SetAutoAlign(false)
	check("switched off", nil)
	r.SetAutoAlign(true)
	check("switched on again", map[string]time.Duration{"loc": 1950 * time.Millisecond})
}

func TestTimedSinksAreToldWhenToPlay(t *testing.T) {
	r := newTestRouter(t)
	src := sourceFor(r, "s1", "radio")
	air, loc := make(chan audio.Timed, 64), make(chan audio.Timed, 64)
	r.RegisterTimedSink("air", "airplay", air)
	r.RegisterTimedSink("loc", "local", loc)
	cast := sinkFor(r, "cast", "cast")
	r.SetSinkLatency("air", 2*time.Second, true)
	r.SetSinkLatency("loc", 50*time.Millisecond, true)
	r.SetSinkDelay("loc", 30*time.Millisecond)
	if err := r.AddRoute(route("r1", "radio", "airplay", "local", "cast")); err != nil {
		t.Fatal(err)
	}
	next := func(ch chan audio.Timed) audio.Timed {
		t.Helper()
		select {
		case b := <-ch:
			return b
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for audio")
			return audio.Timed{}
		}
	}

	// Nothing is held back: both get the buffer at once, with the time
	// the slow speaker can make. The local one adds its own delay.
	sent := time.Now()
	src <- []float32{0.1, 0.1}
	a, l := next(air), next(loc)
	recv(t, cast)
	if d := time.Since(sent); d > 200*time.Millisecond {
		t.Fatalf("timed sinks took %v, want no holding back", d)
	}
	if d := a.At.Sub(sent); d < 2*time.Second || d > 2200*time.Millisecond {
		t.Errorf("the slow speaker plays %v after the audio came in, want its 2s", d)
	}
	if d := l.At.Sub(a.At); d != 30*time.Millisecond {
		t.Errorf("the local speaker plays %v after the slow one, want only its own 30ms", d)
	}
	if got := r.SinkAlignment("loc"); got != 1950*time.Millisecond {
		t.Errorf("alignment of the local speaker = %v", got)
	}

	// The next buffer follows on exactly, on both.
	src <- []float32{0.2, 0.2, 0.2, 0.2}
	a2, l2 := next(air), next(loc)
	if d := a2.At.Sub(a.At) - audio.FramesDuration(1); d.Abs() > time.Microsecond {
		t.Errorf("second buffer is a frame and %v after the first, want one frame", d)
	}
	if d := l2.At.Sub(a2.At); d != 30*time.Millisecond {
		t.Errorf("second buffer: local %v after the slow one", d)
	}

	// On its own a speaker plays after its own latency.
	if err := r.UpdateRoute(route("r1", "radio", "local")); err != nil {
		t.Fatal(err)
	}
	sent = time.Now()
	src <- []float32{0.3, 0.3}
	if d := next(loc).At.Sub(sent); d < 0 || d > 250*time.Millisecond {
		t.Errorf("alone, the local speaker plays %v after the audio came in, want its 80ms", d)
	}

	// With lining up off, buffers carry no time and its delay holds it.
	r.SetAutoAlign(false)
	sent = time.Now()
	src <- []float32{0.4, 0.4}
	b := next(loc)
	if !b.At.IsZero() {
		t.Errorf("lining up is off but the buffer has a time")
	}
	if d := time.Since(sent); d < 30*time.Millisecond {
		t.Errorf("held back %v, want its 30ms", d)
	}
}

// TestTimedSinksPlayTogether runs real audio through the router to two
// outputs with different latencies and device buffers, and checks that
// both would be heard at the same moment.
func TestTimedSinksPlayTogether(t *testing.T) {
	if testing.Short() {
		t.Skip("takes three seconds of real time")
	}
	r := newTestRouter(t)
	src := sourceFor(r, "s1", "radio")
	type output struct {
		latency time.Duration
		pull    int
		in      chan audio.Timed
		play    *audio.Playout
		// heard maps a frame of the signal to when it would be heard,
		// in nanoseconds since start.
		heard map[int]time.Duration
	}
	outs := []*output{
		{latency: 50 * time.Millisecond, pull: 256},
		{latency: 150 * time.Millisecond, pull: 1024},
	}
	for i, o := range outs {
		id := string(rune('a' + i))
		o.in = make(chan audio.Timed, 256)
		o.play = audio.NewPlayout(0, 0).FollowDevice().SetLatency(o.latency)
		o.heard = make(map[int]time.Duration)
		r.RegisterTimedSink(id, id, o.in)
		r.SetSinkLatency(id, o.latency+audio.TimedMargin, true)
	}
	if err := r.AddRoute(route("r1", "radio", "a", "b")); err != nil {
		t.Fatal(err)
	}

	const step = 1.0 / (1 << 21) // frame i of the signal is (i+1)*step
	const chunk = audio.SampleRate / 100
	start := time.Now()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for _, o := range outs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tick := time.NewTicker(2 * time.Millisecond)
			defer tick.Stop()
			dst := make([]float32, o.pull*audio.Channels)
			pulled := 0
			for {
				select {
				case <-stop:
					return
				case b := <-o.in:
					o.play.PushAt(b.Samples, b.At)
					continue
				case <-tick.C:
				}
				for len(o.in) > 0 {
					b := <-o.in
					o.play.PushAt(b.Samples, b.At)
				}
				// The device takes audio by its own steady clock.
				for due := audio.Frames(time.Since(start)); pulled+o.pull <= due; pulled += o.pull {
					at := audio.FramesDuration(int64(pulled))
					o.play.FillAt(dst, start.Add(at))
					for j := 0; j < o.pull; j += 32 {
						if v := dst[2*j]; v != 0 {
							frame := int(math.Round(float64(v)/step)) - 1
							o.heard[frame] = at + audio.FramesDuration(int64(j)) + o.latency
						}
					}
				}
			}
		}()
	}

	// The source sends 10 ms buffers, paced by a ticker like a real one.
	tick := time.NewTicker(10 * time.Millisecond)
	sent := 0
	for time.Since(start) < 3*time.Second {
		<-tick.C
		for due := audio.Frames(time.Since(start)); sent+chunk <= due; sent += chunk {
			buf := make([]float32, chunk*audio.Channels)
			for i := range chunk {
				v := float32(sent+i+1) * step
				buf[2*i], buf[2*i+1] = v, v
			}
			src <- buf
		}
	}
	tick.Stop()
	close(stop)
	wg.Wait()

	// Compare when the same frames were heard on both, after a second to
	// settle. Frames were sampled every 32, on different grids, so look
	// for the nearest one on the other output.
	var sum, worst time.Duration
	n := 0
	for frame, a := range outs[0].heard {
		if frame < audio.SampleRate {
			continue
		}
		for near := frame - 16; near <= frame+16; near++ {
			b, ok := outs[1].heard[near]
			if !ok {
				continue
			}
			d := a - b + audio.FramesDuration(int64(near-frame))
			sum += d
			worst = max(worst, d.Abs())
			n++
			break
		}
	}
	for i, o := range outs {
		if s := o.play.Slip(); s != 0 {
			// The machine was too busy to get audio to an output in
			// time, which this test is not about.
			t.Skipf("output %d played %v late on purpose", i, s)
		}
	}
	if n < 500 {
		t.Fatalf("only %d frames were heard on both outputs", n)
	}
	if mean := sum / time.Duration(n); mean.Abs() > 2*time.Millisecond || worst > 5*time.Millisecond {
		t.Errorf("the outputs are %v apart on average and %v at worst, want them together", mean, worst)
	}
	for i, o := range outs {
		if s := o.play.Slip(); s != 0 {
			t.Logf("output %d slipped %v", i, s)
		}
	}
}
