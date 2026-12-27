package router

import (
	"cmp"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yeixio/air-mixer/internal/audio"
)

// defaultMaxLag is how far, in samples, one route into a destination may run
// ahead of another before the late one is treated as silent: 250 ms.
const defaultMaxLag = audio.SampleRate * audio.Channels / 4

// volumeRamp is how long, in samples, a full-scale volume change takes, so
// that ducking fades rather than clicks: 250 ms.
const volumeRamp = audio.SampleRate * audio.Channels / 4

// Router routes audio from registered sources to registered sinks. All
// audio is in the internal format (see package audio). Methods are safe for
// concurrent use.
type Router struct {
	log *slog.Logger

	mu      sync.Mutex
	running bool
	routes  map[string]*routeState
	sources map[string]*source
	sinks   map[string]*sink
	gains   map[string]float32       // sink ID -> the speaker's own volume
	delays  map[string]time.Duration // sink ID -> how long its audio is held back
	// latencies is how long each sink's output takes to turn audio into
	// sound, by sink ID, for the outputs that know. See align.
	latencies map[string]time.Duration
	// noAlign turns lining sinks up by their latencies off.
	noAlign  bool
	maxLag   int
	ramp     int
	sequence int64 // registration order, to resolve duplicate names
	// soundHold is how long a source still counts as having sound after
	// it goes quiet, so the gap between two tracks doesn't end a
	// takeover.
	soundHold time.Duration
	watchStop chan struct{}
	watchDone chan struct{}
}

const (
	defaultSoundHold = 3 * time.Second
	// soundPoll is how often sources are checked for sound starting or
	// stopping.
	soundPoll = 200 * time.Millisecond
)

type routeState struct {
	route    Route
	counters routeCounters
}

type source struct {
	id, name string
	seq      int64
	hub      *hub
	// soundSince is when the source last went from silence to sound;
	// zero while it is silent. Kept by watchSound.
	soundSince time.Time
}

type sink struct {
	id, name string
	seq      int64
	// A sink takes its audio on ch, or on timed when it can play audio
	// at a given time.
	ch      chan<- []float32
	timed   chan<- audio.Timed
	mixer   *audio.Mixer
	fwdDone chan struct{}
	links   map[string]*link // by route ID
	// delay is how long forward holds this sink's audio back, in
	// nanoseconds: the delay it was given plus align.
	delay atomic.Int64
	// lead is used instead of delay for a sink that plays audio at a
	// given time: how long after its time on the source's clock audio is
	// to be heard, in nanoseconds. Zero when the sink is held back by
	// delay instead.
	lead atomic.Int64
	// align is the part of delay that lines the sink up with slower
	// sinks playing the same source. Kept by reconcile.
	align time.Duration
}

type link struct {
	sourceID string
	hub      *hub
	sub      *subscription
	volume   float32
}

// New returns a stopped router.
func New(logger *slog.Logger) *Router {
	if logger == nil {
		logger = slog.Default()
	}
	return &Router{
		log:       logger.With("component", "router"),
		routes:    make(map[string]*routeState),
		sources:   make(map[string]*source),
		sinks:     make(map[string]*sink),
		gains:     make(map[string]float32),
		delays:    make(map[string]time.Duration),
		latencies: make(map[string]time.Duration),
		maxLag:    defaultMaxLag,
		ramp:      volumeRamp,

		soundHold: defaultSoundHold,
	}
}

// Start activates routes.
func (r *Router) Start() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.running = true
	if r.watchStop == nil {
		r.watchStop, r.watchDone = make(chan struct{}), make(chan struct{})
		go r.watchSound(r.watchStop, r.watchDone)
	}
	r.reconcile()
}

// watchSound follows which sources have sound, for exclusive routes, and
// reconciles when one starts or stops.
func (r *Router) watchSound(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	tick := time.NewTicker(soundPoll)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return
		case <-tick.C:
		}
		r.mu.Lock()
		if r.updateSound(time.Now()) {
			r.reconcile()
		}
		r.mu.Unlock()
	}
}

// updateSound refreshes every source's soundSince and reports whether a
// source started or stopped. The caller holds r.mu.
func (r *Router) updateSound(now time.Time) bool {
	changed := false
	for _, src := range r.sources {
		last := src.hub.lastSound.Load()
		sounding := last != 0 && now.Sub(time.Unix(0, last)) < r.soundHold
		if sounding == !src.soundSince.IsZero() {
			continue
		}
		changed = true
		if sounding {
			src.soundSince = now
		} else {
			src.soundSince = time.Time{}
		}
	}
	return changed
}

// Stop deactivates every route. Routes and registrations are kept.
func (r *Router) Stop() {
	r.mu.Lock()
	stop, done := r.watchStop, r.watchDone
	r.watchStop, r.watchDone = nil, nil
	r.running = false
	r.reconcile()
	r.mu.Unlock()
	if stop != nil {
		close(stop)
		<-done
	}
}

// Running reports whether the router is started.
func (r *Router) Running() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running
}

// AddRoute adds a route. It becomes active once its source and at least one
// destination are registered.
func (r *Router) AddRoute(route Route) error {
	if err := route.Validate(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.routes[route.ID]; ok {
		return ErrExists
	}
	r.routes[route.ID] = &routeState{route: route.clone()}
	r.reconcile()
	return nil
}

// UpdateRoute replaces the route with the same ID.
func (r *Router) UpdateRoute(route Route) error {
	if err := route.Validate(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.routes[route.ID]
	if !ok {
		return ErrNotFound
	}
	st.route = route.clone()
	r.reconcile()
	return nil
}

// RemoveRoute deletes a route and stops its audio.
func (r *Router) RemoveRoute(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.routes[id]; !ok {
		return ErrNotFound
	}
	delete(r.routes, id)
	r.reconcile()
	return nil
}

// SetSinkVolume sets a destination's own volume, 0 to 1, which scales
// every route playing on it. It may be set before the sink registers and
// is kept while the sink comes and goes. 1, the default, clears it.
func (r *Router) SetSinkVolume(id string, volume float32) {
	volume = max(0, min(1, volume))
	r.mu.Lock()
	defer r.mu.Unlock()
	if volume == 1 {
		delete(r.gains, id)
	} else {
		r.gains[id] = volume
	}
	r.reconcile()
}

// Route returns the route with the given ID.
func (r *Router) Route(id string) (RouteStatus, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.routes[id]
	if !ok {
		return RouteStatus{}, ErrNotFound
	}
	return r.status(st), nil
}

// Routes returns every route with its status, highest priority first.
func (r *Router) Routes() []RouteStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]RouteStatus, 0, len(r.routes))
	for _, st := range r.routes {
		out = append(out, r.status(st))
	}
	slices.SortFunc(out, func(a, b RouteStatus) int {
		return cmp.Or(cmp.Compare(b.Priority, a.Priority), cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	return out
}

// ActiveRoutes returns the number of routes currently delivering audio.
func (r *Router) ActiveRoutes() int {
	n := 0
	for _, st := range r.Routes() {
		if st.Active {
			n++
		}
	}
	return n
}

func (r *Router) status(st *routeState) RouteStatus {
	s := RouteStatus{
		Route:          st.route.clone(),
		ActiveDests:    []string{},
		SamplesRouted:  st.counters.routed.Load(),
		SamplesDropped: st.counters.dropped.Load(),
	}
	s.SourceAvailable = r.sourceByName(st.route.SourceName) != nil
	for _, sk := range r.sinks {
		if _, ok := sk.links[st.route.ID]; ok {
			s.ActiveDests = append(s.ActiveDests, sk.name)
		}
	}
	slices.Sort(s.ActiveDests)
	s.Active = len(s.ActiveDests) > 0
	return s
}

// RegisterSource makes a source stream available under a name. The router
// stops reading when the channel is closed.
func (r *Router) RegisterSource(id, name string, stream <-chan []float32) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if old, ok := r.sources[id]; ok {
		r.log.Warn("source registered twice, replacing", "source", id)
		r.dropSource(old)
	}
	r.sequence++
	r.sources[id] = &source{id: id, name: name, seq: r.sequence, hub: newHub(stream)}
	r.log.Debug("source registered", "source", id, "name", name)
	r.reconcile()
}

// UnregisterSource removes a source. Routes from it become inactive.
func (r *Router) UnregisterSource(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if src, ok := r.sources[id]; ok {
		r.dropSource(src)
		r.reconcile()
	}
}

func (r *Router) dropSource(src *source) {
	delete(r.sources, src.id)
	for _, sk := range r.sinks {
		for routeID, l := range sk.links {
			if l.sourceID == src.id {
				r.unlink(sk, routeID)
			}
		}
	}
}

// RegisterSink makes a destination channel available under a name. The
// router never blocks on ch: when it is full, audio is dropped.
func (r *Router) RegisterSink(id, name string, ch chan<- []float32) {
	r.registerSink(id, name, ch, nil)
}

// RegisterTimedSink is RegisterSink for a destination that can play audio
// at a given time. While its latency is known (see SetSinkLatency) and
// lining up is on, its audio is not held back; each buffer says when it is
// to be heard instead, and every such destination playing the same source
// is told the same time. Otherwise buffers carry no time and are held back
// as for RegisterSink.
func (r *Router) RegisterTimedSink(id, name string, ch chan<- audio.Timed) {
	r.registerSink(id, name, nil, ch)
}

func (r *Router) registerSink(id, name string, ch chan<- []float32, timed chan<- audio.Timed) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if old, ok := r.sinks[id]; ok {
		r.log.Warn("sink registered twice, replacing", "sink", id)
		r.dropSink(old)
	}
	r.sequence++
	sk := &sink{id: id, name: name, seq: r.sequence, ch: ch, timed: timed, links: make(map[string]*link)}
	r.sinks[id] = sk
	r.log.Debug("sink registered", "sink", id, "name", name)
	r.reconcile()
}

// UnregisterSink removes a destination. When it returns, the router will
// not send on the sink's channel again, so the caller may close it.
func (r *Router) UnregisterSink(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if sk, ok := r.sinks[id]; ok {
		r.dropSink(sk)
	}
}

func (r *Router) dropSink(sk *sink) {
	for routeID := range sk.links {
		r.unlink(sk, routeID)
	}
	delete(r.sinks, sk.id)
}

// sourceByName returns the most recently registered source with name.
func (r *Router) sourceByName(name string) *source {
	var found *source
	for _, s := range r.sources {
		if s.name == name && (found == nil || s.seq > found.seq) {
			found = s
		}
	}
	return found
}

func (r *Router) sinkByName(name string) *sink {
	var found *sink
	for _, s := range r.sinks {
		if s.name == name && (found == nil || s.seq > found.seq) {
			found = s
		}
	}
	return found
}

// reconcile makes the active links match the routes and registrations. The
// caller holds r.mu.
func (r *Router) reconcile() {
	type want struct {
		src      *source
		volume   float32
		priority int
		duck     *float32
		// exclusive is set for an exclusive route whose source has
		// sound; since is when that sound started.
		exclusive bool
		since     time.Time
	}
	desired := make(map[string]map[string]want) // sink ID -> route ID -> link
	if r.running {
		for _, st := range r.routes {
			rt := st.route
			if !rt.Enabled {
				continue
			}
			src := r.sourceByName(rt.SourceName)
			if src == nil {
				continue
			}
			for _, name := range rt.DestNames {
				sk := r.sinkByName(name)
				if sk == nil {
					continue
				}
				if desired[sk.id] == nil {
					desired[sk.id] = make(map[string]want)
				}
				volume := rt.Volume
				if g, ok := r.gains[sk.id]; ok {
					volume *= g
				}
				w := want{src: src, volume: volume, priority: rt.Priority, duck: rt.Duck}
				if rt.MixMode == MixModeExclusive && rt.Duck == nil && !src.soundSince.IsZero() {
					w.exclusive, w.since = true, src.soundSince
				}
				desired[sk.id][rt.ID] = w
			}
		}
	}
	// Apply ducking: a route that ducks lowers every other route on the
	// same sink that does not itself duck, or ducks at a lower priority.
	for sinkID, links := range desired {
		for id, w := range links {
			factor := float32(1)
			for otherID, d := range links {
				if otherID == id || d.duck == nil {
					continue
				}
				if w.duck == nil || w.priority < d.priority {
					factor = min(factor, *d.duck)
				}
			}
			if factor != 1 {
				w.volume *= factor
				desired[sinkID][id] = w
			}
		}
	}

	// Apply takeovers: on each sink the winning exclusive route with sound
	// silences every other route but the announcements.
	for sinkID, links := range desired {
		winner := ""
		for id, w := range links {
			if !w.exclusive {
				continue
			}
			if b, ok := links[winner]; !ok || w.priority > b.priority ||
				w.priority == b.priority && (w.since.After(b.since) || w.since.Equal(b.since) && id > winner) {
				winner = id
			}
		}
		if winner == "" {
			continue
		}
		for id, w := range links {
			if id != winner && w.duck == nil && w.volume != 0 {
				w.volume = 0
				desired[sinkID][id] = w
			}
		}
	}

	// Line sinks up: sinks that play the same source form a group, and
	// each sink whose output latency is known is held back by what the
	// slowest known one in its group is behind it. Announcements don't
	// group sinks, or every speaker's audio would jump when one starts.
	group := make(map[string]string) // sink ID -> a sink ID standing for its group
	var find func(string) string
	find = func(id string) string {
		if p, ok := group[id]; ok && p != id {
			group[id] = find(p)
			return group[id]
		}
		group[id] = id
		return id
	}
	if !r.noAlign {
		first := make(map[string]string) // source ID -> one sink it plays on
		for sinkID, links := range desired {
			for routeID, w := range links {
				if rt := r.routes[routeID].route; rt.Transient && !rt.Aligns {
					continue
				}
				if other, ok := first[w.src.id]; ok {
					group[find(sinkID)] = find(other)
				} else {
					first[w.src.id] = sinkID
				}
			}
		}
	}
	slowest := make(map[string]time.Duration) // group -> its longest known latency
	for id := range group {
		if l, ok := r.latencies[id]; ok {
			g := find(id)
			slowest[g] = max(slowest[g], l)
		}
	}
	for _, sk := range r.sinks {
		sk.align = 0
		if l, ok := r.latencies[sk.id]; ok && !r.noAlign {
			if _, grouped := group[sk.id]; grouped {
				sk.align = slowest[find(sk.id)] - l
			}
		}
		r.setTiming(sk)
	}

	for _, sk := range r.sinks {
		for routeID, l := range sk.links {
			w, ok := desired[sk.id][routeID]
			switch {
			case !ok || w.src.id != l.sourceID:
				r.unlink(sk, routeID)
			case w.volume != l.volume:
				l.volume = w.volume
				if err := sk.mixer.SetVolume(routeID, w.volume); err != nil {
					r.log.Debug("set volume", "route", routeID, "sink", sk.id, "err", err)
				}
			}
		}
		for routeID, w := range desired[sk.id] {
			if _, ok := sk.links[routeID]; !ok {
				r.link(sk, routeID, w.src, w.volume)
			}
		}
	}
}

// setTiming works out how a sink's audio is timed from its delay, its
// latency and its align. The caller holds r.mu.
func (r *Router) setTiming(sk *sink) {
	if l, ok := r.latencies[sk.id]; ok && sk.timed != nil && !r.noAlign {
		// Heard when the slowest sink of its group can play it: its own
		// latency plus what it waits for the others.
		sk.delay.Store(0)
		sk.lead.Store(int64(max(l+sk.align+r.delays[sk.id], 1)))
		return
	}
	sk.lead.Store(0)
	sk.delay.Store(int64(r.delays[sk.id] + sk.align))
}

func (r *Router) link(sk *sink, routeID string, src *source, volume float32) {
	if sk.mixer == nil {
		sk.mixer = audio.NewMixer(r.maxLag)
		sk.mixer.SetRamp(r.ramp)
		sk.fwdDone = make(chan struct{})
		go forward(sk.mixer.Output(), sk.send, sk.fwdDone, &sk.delay, &sk.lead)
	}
	// An announcement over music must not move the music's times.
	rt := r.routes[routeID].route
	follows := rt.Transient && !rt.Aligns
	sub := src.hub.subscribe(&r.routes[routeID].counters)
	if err := sk.mixer.AddTimedInput(routeID, sub.ch, volume, follows); err != nil {
		src.hub.unsubscribe(sub)
		r.log.Error("link route", "route", routeID, "sink", sk.id, "err", err)
		return
	}
	sk.links[routeID] = &link{sourceID: src.id, hub: src.hub, sub: sub, volume: volume}
	r.log.Info("route active", "route", routeID, "source", src.name, "dest", sk.name)
}

func (r *Router) unlink(sk *sink, routeID string) {
	l := sk.links[routeID]
	delete(sk.links, routeID)
	l.hub.unsubscribe(l.sub)
	_ = sk.mixer.RemoveInput(routeID) // already gone if the source ended
	r.log.Info("route inactive", "route", routeID, "dest", sk.name)
	if len(sk.links) == 0 {
		sk.mixer.Close()
		<-sk.fwdDone
		sk.mixer, sk.fwdDone = nil, nil
	}
}

// send hands a buffer to the sink, or drops it when the sink is behind.
func (sk *sink) send(buf audio.Timed) {
	if sk.timed != nil {
		select {
		case sk.timed <- buf:
		default:
		}
		return
	}
	select {
	case sk.ch <- buf.Samples:
	default:
	}
}

// forward copies mixed audio to a sink without ever blocking the mixer.
// With a lead, each buffer goes on at once, saying when it is to be heard:
// lead after its time on the source's clock. Otherwise it is held back by
// delay and goes on without a time.
func forward(in <-chan audio.Timed, out func(audio.Timed), done chan<- struct{}, delay, lead *atomic.Int64) {
	defer close(done)
	type held struct {
		buf []float32
		due time.Time
	}
	var queue []held
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	send := func(buf []float32) { out(audio.Timed{Samples: buf}) }
	for {
		var wait <-chan time.Time
		if len(queue) > 0 {
			timer.Reset(time.Until(queue[0].due))
			wait = timer.C
		}
		select {
		case buf, ok := <-in:
			if !ok {
				return
			}
			if wait != nil && !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			if l := time.Duration(lead.Load()); l > 0 && !buf.At.IsZero() {
				// Anything still held was meant to play before this.
				for _, h := range queue {
					send(h.buf)
				}
				queue = nil
				out(audio.Timed{Samples: buf.Samples, At: buf.At.Add(l)})
				continue
			}
			d := time.Duration(delay.Load())
			if d <= 0 && len(queue) == 0 {
				send(buf.Samples)
				continue
			}
			// Held audio keeps its order: a buffer is never due
			// before the one ahead of it, even if the delay was just
			// made shorter.
			due := time.Now().Add(d)
			if n := len(queue); n > 0 && due.Before(queue[n-1].due) {
				due = queue[n-1].due
			}
			if len(queue) >= maxHeld {
				queue = queue[1:] // far behind: drop the oldest
			}
			queue = append(queue, held{buf.Samples, due})
		case <-wait:
			now := time.Now()
			for len(queue) > 0 && !queue[0].due.After(now) {
				send(queue[0].buf)
				queue = queue[1:]
			}
		}
	}
}

// SinkDelay returns how long a destination's audio is held back.
func (r *Router) SinkDelay(id string) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.delays[id]
}

// maxHeld bounds the buffers a delayed sink holds back. Buffers are a few
// milliseconds each, so this is far more than MaxSinkDelay of audio.
const maxHeld = 4096

// MaxSinkDelay is the longest delay a sink can be given.
const MaxSinkDelay = 5 * time.Second

// SetSinkDelay holds a destination's audio back by d, to line it up with
// destinations that play later. It may be set before the sink registers
// and is kept while the sink comes and goes. Zero, the default, clears it.
func (r *Router) SetSinkDelay(id string, d time.Duration) {
	d = max(0, min(MaxSinkDelay, d))
	r.mu.Lock()
	defer r.mu.Unlock()
	if d == 0 {
		delete(r.delays, id)
	} else {
		r.delays[id] = d
	}
	if sk := r.sinks[id]; sk != nil {
		r.setTiming(sk)
	}
}

// SetSinkLatency tells the router how long a destination's output takes to
// turn audio into sound, such as the two seconds an AirPlay speaker
// buffers. Destinations that play the same source are then lined up: each
// one with a known latency is held back by what the slowest of them is
// behind it, on top of its SetSinkDelay. One registered with
// RegisterTimedSink is told when to play instead of being held back, which
// lines it up exactly. known false forgets the latency;
// such a destination is neither held back nor waited for. Like the delay,
// it may be set before the sink registers.
func (r *Router) SetSinkLatency(id string, d time.Duration, known bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if known {
		r.latencies[id] = max(0, d)
	} else {
		delete(r.latencies, id)
	}
	r.reconcile()
}

// SinkAlignment returns how long a destination is being held back to line
// it up with slower destinations playing the same source.
func (r *Router) SinkAlignment(id string) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	if sk := r.sinks[id]; sk != nil {
		return sk.align
	}
	return 0
}

// SetAutoAlign turns lining destinations up by their latencies on, the
// default, or off.
func (r *Router) SetAutoAlign(on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.noAlign = !on
	r.reconcile()
}
