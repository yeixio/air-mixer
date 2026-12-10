package audio

import (
	"errors"
	"sync"
	"time"
)

// ErrInputExists is returned when adding an input whose ID is already in use.
var ErrInputExists = errors.New("audio: mixer input already exists")

// ErrInputNotFound is returned when an input ID is unknown.
var ErrInputNotFound = errors.New("audio: mixer input not found")

// ErrInvalidVolume is returned for volumes outside [0, 1].
var ErrInvalidVolume = errors.New("audio: volume must be between 0 and 1")

// Mixer sums any number of input streams into one output stream.
//
// Inputs rarely deliver buffers in lockstep, so the mixer queues samples per
// input and emits as many samples as every input has ready. If an input falls
// more than maxLag samples behind the others it is treated as silent for the
// gap, so one stalled source never blocks the rest. With a single input the
// mixer passes buffers through unchanged apart from volume. When several
// inputs together go over full scale, a Limiter turns the mix down for a
// moment instead of clipping it. When an input's
// channel closes, the samples it already delivered are still played.
//
// Buffers that come with a time keep it: each mixed buffer carries the time
// of the input that leads, which is the one that has been playing longest
// among those that don't merely follow. See AddTimedInput.
//
// All inputs must share one sample format, and every buffer must hold whole
// frames.
type Mixer struct {
	maxLag int
	// limiter keeps the sum of several inputs from clipping.
	limiter *Limiter
	ramp    int // samples a full-scale volume change takes; 0 is immediate
	out     chan Timed
	events  chan mixerEvent
	done    chan struct{}
	exited  chan struct{}

	mu     sync.Mutex
	inputs map[string]*mixerInput
	closed bool
	added  int // inputs added so far, to tell which came first
}

type mixerInput struct {
	volume  float32 // target volume
	gain    float32 // current volume, moving towards volume
	pending []float32
	// at is the time of the first pending frame; zero when the input's
	// audio comes without times.
	at      time.Time
	follows bool // its times only count when no other input has any
	seq     int
	ended   bool // the input's channel closed; remove once drained
	stop    chan struct{}
}

type mixerEvent struct {
	id      string
	in      *mixerInput
	samples []float32
	at      time.Time
	eof     bool
}

// limiterRelease is how long the mixer's limiter takes to bring the level
// back after a peak, in samples of internal audio (a quarter second).
const limiterRelease = 44100 * 2 / 4

// NewMixer starts a mixer. maxLag is in samples (not frames); a quarter
// second of internal audio is a reasonable value.
func NewMixer(maxLag int) *Mixer {
	m := &Mixer{
		maxLag: maxLag,
		// A quarter second, the same stretch maxLag is usually set to.
		limiter: NewLimiter(limiterRelease),
		out:     make(chan Timed, 16),
		events:  make(chan mixerEvent),
		done:    make(chan struct{}),
		exited:  make(chan struct{}),
		inputs:  make(map[string]*mixerInput),
	}
	go m.loop()
	return m
}

// Output returns the mixed stream. It is closed after Close.
func (m *Mixer) Output() <-chan Timed { return m.out }

// AddInput starts mixing samples from ch at the given volume. The input is
// removed automatically when ch is closed.
func (m *Mixer) AddInput(id string, ch <-chan []float32, volume float32) error {
	return addInput(m, id, ch, volume, false, func(s []float32) Timed { return Timed{Samples: s} })
}

// AddTimedInput is AddInput for audio that comes with times. The mixed
// stream takes its times from such an input. With follows set, it only
// does so while no other input has times: an announcement played over
// music must not move the music's times.
func (m *Mixer) AddTimedInput(id string, ch <-chan Timed, volume float32, follows bool) error {
	return addInput(m, id, ch, volume, follows, func(b Timed) Timed { return b })
}

func addInput[T any](m *Mixer, id string, ch <-chan T, volume float32, follows bool, timed func(T) Timed) error {
	if volume < 0 || volume > 1 {
		return ErrInvalidVolume
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("audio: mixer is closed")
	}
	if _, ok := m.inputs[id]; ok {
		return ErrInputExists
	}
	m.added++
	in := &mixerInput{volume: volume, gain: volume, follows: follows, seq: m.added, stop: make(chan struct{})}
	m.inputs[id] = in
	go readInput(m, id, in, ch, timed)
	return nil
}

// RemoveInput stops mixing an input and discards its queued samples.
func (m *Mixer) RemoveInput(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	in, ok := m.inputs[id]
	if !ok {
		return ErrInputNotFound
	}
	delete(m.inputs, id)
	close(in.stop)
	return nil
}

// SetRamp makes volume changes fade over the given number of samples per
// full-scale change, instead of applying at once. Zero, the default, applies
// them at once.
func (m *Mixer) SetRamp(samples int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ramp = max(0, samples)
}

// SetVolume changes an input's volume, fading if a ramp is set.
func (m *Mixer) SetVolume(id string, volume float32) error {
	if volume < 0 || volume > 1 {
		return ErrInvalidVolume
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	in, ok := m.inputs[id]
	if !ok {
		return ErrInputNotFound
	}
	in.volume = volume
	if m.ramp == 0 {
		in.gain = volume
	}
	return nil
}

// Len returns the number of inputs.
func (m *Mixer) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.inputs)
}

// Close stops the mixer and closes the output channel. It is safe to call
// more than once.
func (m *Mixer) Close() {
	m.mu.Lock()
	if !m.closed {
		m.closed = true
		close(m.done)
	}
	m.mu.Unlock()
	<-m.exited
}

func readInput[T any](m *Mixer, id string, in *mixerInput, ch <-chan T, timed func(T) Timed) {
	for {
		var ev mixerEvent
		select {
		case <-in.stop:
			return
		case <-m.done:
			return
		case s, ok := <-ch:
			b := timed(s)
			ev = mixerEvent{id: id, in: in, samples: b.Samples, at: b.At, eof: !ok}
		}
		select {
		case m.events <- ev:
		case <-in.stop:
			return
		case <-m.done:
			return
		}
		if ev.eof {
			return
		}
	}
}

func (m *Mixer) loop() {
	defer close(m.exited)
	defer close(m.out)
	for {
		select {
		case <-m.done:
			return
		case ev := <-m.events:
			buf := m.handle(ev)
			if buf.Samples == nil {
				continue
			}
			select {
			case m.out <- buf:
			case <-m.done:
				return
			}
		}
	}
}

// handle queues an event's samples and returns the next mixed buffer; its
// Samples are nil when none is ready.
func (m *Mixer) handle(ev mixerEvent) Timed {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.inputs[ev.id] != ev.in {
		return Timed{} // removed or replaced since the event was read
	}
	if ev.eof {
		ev.in.ended = true
	} else {
		// The newest buffer's time is the best there is: count back
		// from it to the first frame still pending.
		ev.in.at = ev.at
		if !ev.at.IsZero() {
			ev.in.at = ev.at.Add(-FramesDuration(int64(len(ev.in.pending) / Channels)))
		}
		ev.in.pending = append(ev.in.pending, ev.samples...)
	}

	// Inputs that ended do not hold the others back; they are only
	// waited for when nothing else is playing.
	ready, most := -1, 0
	for id, in := range m.inputs {
		if in.ended && len(in.pending) == 0 {
			delete(m.inputs, id)
			continue
		}
		if !in.ended && (ready < 0 || len(in.pending) < ready) {
			ready = len(in.pending)
		}
		most = max(most, len(in.pending))
	}
	if len(m.inputs) == 0 {
		return Timed{}
	}
	n := ready
	switch {
	case ready < 0:
		n = most // only ended inputs are left: drain them
	case n == 0:
		if most < m.maxLag {
			return Timed{}
		}
		n = most // a lagging input is silent for this stretch
	}

	out := make([]float32, n)
	step := float32(1)
	if m.ramp > 0 {
		step = 1 / float32(m.ramp)
	}
	mixed := 0
	var lead *mixerInput
	var at time.Time
	for id, in := range m.inputs {
		k := min(n, len(in.pending))
		if k > 0 {
			mixed++
			if !in.at.IsZero() {
				if lead == nil || in.follows != lead.follows && lead.follows || in.follows == lead.follows && in.seq < lead.seq {
					lead, at = in, in.at
				}
				in.at = in.at.Add(FramesDuration(int64(k / Channels)))
			}
		}
		if in.gain == in.volume {
			for i, s := range in.pending[:k] {
				out[i] += s * in.gain
			}
		} else {
			for i, s := range in.pending[:k] {
				switch {
				case in.gain < in.volume:
					in.gain = min(in.volume, in.gain+step)
				case in.gain > in.volume:
					in.gain = max(in.volume, in.gain-step)
				}
				out[i] += s * in.gain
			}
		}
		in.pending = append(in.pending[:0], in.pending[k:]...)
		if in.ended && len(in.pending) == 0 {
			delete(m.inputs, id)
		}
	}
	// One input at a volume of 1 or less cannot go over; several can.
	if mixed > 1 || m.limiter.Active() {
		m.limiter.Process(out)
	}
	return Timed{Samples: out, At: at}
}
