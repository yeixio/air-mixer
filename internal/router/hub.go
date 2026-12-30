package router

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/yeixio/air-mixer/internal/audio"
)

// subscriberBuffer is the number of buffers a subscriber may fall behind
// before the hub starts dropping audio for it.
const subscriberBuffer = 64

// hub copies every buffer from one source to all of its subscribers.
// Buffers are shared, never modified. A slow subscriber loses buffers rather
// than delaying the others.
//
// Each buffer is given its time on the source's clock before it is copied,
// so every subscriber sees the same time for the same audio. That shared
// time is what outputs line up on.
type hub struct {
	mu     sync.Mutex
	subs   map[*subscription]struct{}
	closed bool
	done   chan struct{}
	// lastSound is when audio that isn't silence last came in, in Unix
	// nanoseconds; zero before any has.
	lastSound atomic.Int64
}

// soundFloor is the level under which audio counts as silence: -80 dBFS.
// Some senders keep a stream of zeros, or of dither, going while paused.
const soundFloor = 1e-4

// audible reports whether a buffer holds anything above the sound floor.
func audible(buf []float32) bool {
	for _, v := range buf {
		if v > soundFloor || v < -soundFloor {
			return true
		}
	}
	return false
}

// routeCounters outlives individual subscriptions and is shared by all
// destinations of a route, including those on a reconnected source.
type routeCounters struct {
	routed  atomic.Int64
	dropped atomic.Int64
}

type subscription struct {
	ch       chan audio.Timed
	counters *routeCounters
}

func newHub(in <-chan []float32) *hub {
	h := &hub{subs: make(map[*subscription]struct{}), done: make(chan struct{})}
	go h.run(in)
	return h
}

func (h *hub) run(in <-chan []float32) {
	defer close(h.done)
	var clock audio.Clock
	for buf := range in {
		now := time.Now()
		if audible(buf) {
			h.lastSound.Store(now.UnixNano())
		}
		timed := audio.Timed{Samples: buf, At: clock.Stamp(now, len(buf))}
		h.mu.Lock()
		for s := range h.subs {
			select {
			case s.ch <- timed:
				s.counters.routed.Add(int64(len(buf)))
			default:
				s.counters.dropped.Add(int64(len(buf)))
			}
		}
		h.mu.Unlock()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for s := range h.subs {
		close(s.ch)
		delete(h.subs, s)
	}
}

// subscribe returns a new subscription. If the source has ended, its
// channel is already closed.
func (h *hub) subscribe(counters *routeCounters) *subscription {
	s := &subscription{ch: make(chan audio.Timed, subscriberBuffer), counters: counters}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		close(s.ch)
	} else {
		h.subs[s] = struct{}{}
	}
	return s
}

func (h *hub) unsubscribe(s *subscription) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.subs[s]; ok {
		delete(h.subs, s)
		close(s.ch)
	}
}
