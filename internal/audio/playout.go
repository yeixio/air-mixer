package audio

import (
	"sync"
	"time"
)

// Playout is the queue between the router and an output device that pulls
// audio at its own pace. Push adds audio without blocking; Fill hands it
// to the device and pads with silence when the queue runs dry.
//
// A Playout can hold audio back by a fixed delay, so outputs with
// different latencies, such as several Bluetooth speakers in one room, can
// be lined up. The delay is applied as silence each time playback starts
// from an empty queue, so it holds after every gap in the audio.
//
// A device's clock is never quite the rate audio arrives at. Left alone,
// the queue of a device that runs slow grows until audio is dropped, and
// one that runs fast keeps running dry; either way how late the device
// plays wanders by up to the whole queue. After FollowDevice the Playout
// keeps the queue at a steady small margin instead, by playing a few
// tenths of a percent faster or slower, which is too little to hear.
type Playout struct {
	mu      sync.Mutex
	queue   []float32
	limit   int // samples Push may queue beyond the delay
	delay   int // samples of silence inserted when playback starts
	playing bool

	// The rest is for following the device's clock.
	follow bool
	margin int // samples kept queued on top of the delay
	// ratio is how many queued frames one played frame uses up: 1 plays
	// the queue as it is. frac is how far past the queue's first frame
	// the next played frame sits when ratio has been other than 1.
	ratio, frac float64
	// settling is set while the position is nudged back onto a whole
	// frame, where playing is a plain copy again.
	settling bool
	// trim is the part of ratio that has built up from the queue being
	// off the same way window after window: the device's own drift.
	trim float64
	hist []float32 // the frames played last, which the filter reaches back into
	// A window is followWindow of playing: low is the fewest samples
	// left queued after any Fill in it, played the frames it has run
	// for, and steady whether a whole window has passed since the queue
	// last ran dry.
	low, played int
	steady      bool
	lastPush    time.Time

	// The rest is for audio that comes with the time to play it at; see
	// PushAt.
	timed   bool
	latency time.Duration // how long the device takes to play what Fill hands it
	tail    time.Time     // when the frame after the last queued one is due
	running bool          // the queue's first frame has been lined up with the device
	// slip is how much later than asked everything is played, because
	// the queue kept running dry at the time it was asked for.
	slip time.Duration
	// offSum adds up how many frames early each Fill of a window was,
	// and offN counts them.
	offSum float64
	offN   int
	missed int // times the queue ran dry since the last calm window
}

const (
	// PlayoutMargin is the audio a Playout that follows its device
	// keeps queued, to ride out audio arriving unevenly. A Playout whose
	// queue still runs dry while audio is arriving doubles its own
	// margin, up to maxPlayoutMargin.
	PlayoutMargin    = 20 * time.Millisecond
	maxPlayoutMargin = 200 * time.Millisecond

	// followWindow is how often the playing speed is set again.
	followWindow = 2 * SampleRate // frames
	// followSlack is how far the queue may be off its margin before the
	// speed changes: inside it the audio is played untouched.
	followSlack = 2 * SampleRate / 1000 // frames
	// followOver is how long an error in the queue takes to play out,
	// in frames, and followMax the most the speed is ever changed by.
	followOver = 8 * SampleRate
	followMax  = 0.003
	// followTrim is how slowly an error that stays builds up into trim.
	followTrim = 64 * SampleRate
	// followSettle is the speed change used to get back onto a whole
	// frame once the queue is at its margin.
	followSettle = 1e-4
	// followGap is how recently audio must have arrived for a dry queue
	// to count as audio arriving unevenly instead of the source stopping.
	followGap = 100 * time.Millisecond
)

// The filter that plays between frames passes everything up to half the
// sample rate: at a speed this close to 1 there is nothing to remove.
var (
	followOnce  sync.Once
	followHalf  int
	followTable []float32
)

// FollowDevice makes the Playout follow the clock of the device that calls
// Fill, and returns it. Call it before the first Push.
func (p *Playout) FollowDevice() *Playout {
	followOnce.Do(func() { followHalf, followTable = sincTable(1) })
	p.mu.Lock()
	defer p.mu.Unlock()
	p.follow, p.ratio, p.low = true, 1, -1
	p.margin = Samples(PlayoutMargin)
	p.hist = make([]float32, (followHalf-1)*Channels)
	return p
}

// NewPlayout returns a Playout that queues at most limit samples on top of
// delay samples of silence.
func NewPlayout(limit, delay int) *Playout {
	delay -= delay % Channels // keep channels interleaved correctly
	return &Playout{limit: limit, delay: max(0, delay)}
}

// Push queues samples. It reports false, and queues nothing, when they do
// not fit; the caller drops them.
func (p *Playout) Push(samples []float32) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.timed {
		p.timed = false
		p.restart()
	}
	lead := 0
	if !p.playing && len(p.queue) == 0 {
		lead = p.delay + p.margin
	}
	if lead+len(p.queue)+len(samples) > p.limit+p.delay+p.margin {
		return false
	}
	if p.follow {
		p.lastPush = time.Now()
	}
	if lead > 0 {
		p.queue = make([]float32, lead, lead+len(samples))
	}
	p.queue = append(p.queue, samples...)
	p.playing = true
	return true
}

// Fill copies queued audio into dst and pads the rest with silence. It
// returns how many samples were real audio.
func (p *Playout) Fill(dst []float32) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.timed {
		return p.fillTimed(dst, time.Now())
	}
	return p.fill(dst)
}

// fill is Fill for audio that is played as soon as possible. The caller
// holds p.mu.
func (p *Playout) fill(dst []float32) int {
	var n int
	whole := len(dst)%Channels == 0 && len(p.queue)%Channels == 0
	if p.follow && whole && (p.ratio != 1 || p.frac != 0) {
		n = p.stretch(dst)
	} else {
		n = copy(dst, p.queue)
		p.remember(p.queue[:n])
		p.queue = p.queue[n:]
	}
	if len(p.queue) == 0 {
		p.queue = nil // release the backing array after a long queue
		if n < len(dst) {
			p.playing = false // ran dry: the next audio starts after the delay again
		}
	}
	clear(dst[n:])
	if p.follow && whole {
		p.steer(len(dst)/Channels, n < len(dst))
	}
	return n
}

// remember keeps the end of what was just played for the filter to reach
// back into.
func (p *Playout) remember(played []float32) {
	if !p.follow {
		return
	}
	if len(played) >= len(p.hist) {
		copy(p.hist, played[len(played)-len(p.hist):])
		return
	}
	copy(p.hist, p.hist[len(played):])
	copy(p.hist[len(p.hist)-len(played):], played)
}

// stretch fills dst from the queue at the playing speed, and returns how
// many samples it filled before the queue ran out.
func (p *Playout) stretch(dst []float32) int {
	const ch = Channels
	half, taps := followHalf, 2*followHalf
	frames := len(p.queue) / ch
	idx, n := 0, 0 // the queue frame the next played frame sits at or just after
	for ; n < len(dst) && idx < frames; n += ch {
		phase := p.frac * resamplerPhases
		row := int(phase)
		mix := float32(phase - float64(row))
		w0 := followTable[row*taps : (row+1)*taps]
		w1 := followTable[(row+1)*taps : (row+2)*taps]
		var l, r float32
		if first := idx - half + 1; first >= 0 && idx+half < frames {
			in := p.queue[first*ch : (first+taps)*ch]
			for k := range taps {
				w := w0[k] + (w1[k]-w0[k])*mix
				l += in[k*ch] * w
				r += in[k*ch+1] * w
			}
		} else {
			// Near the queue's ends: frames before it are the ones
			// played last, and frames after it haven't come yet.
			for k := range taps {
				var in []float32
				switch j := first + k; {
				case j < 0:
					in = p.hist[(j+half-1)*ch:]
				case j < frames:
					in = p.queue[j*ch:]
				default:
					continue
				}
				w := w0[k] + (w1[k]-w0[k])*mix
				l += in[0] * w
				r += in[1] * w
			}
		}
		dst[n], dst[n+1] = l, r

		at := p.frac + p.ratio
		step := int(at)
		idx += step
		p.frac = at - float64(step)
		if p.settling && step != 1 {
			// Back on a whole frame: play the queue as it is again.
			p.frac, p.ratio, p.settling = 0, 1, false
			if rest := len(dst) - n - ch; rest > 0 && idx < frames {
				used := min(idx, frames) * ch
				p.remember(p.queue[:used])
				p.queue = p.queue[used:]
				m := copy(dst[n+ch:], p.queue)
				p.remember(p.queue[:m])
				p.queue = p.queue[m:]
				return n + ch + m
			}
		}
	}
	used := min(idx, frames) * ch
	p.remember(p.queue[:used])
	p.queue = p.queue[used:]
	return n
}

// steer sets the playing speed from how full the queue has been. frames
// is how much the device just took, and dry whether the queue ran out.
func (p *Playout) steer(frames int, dry bool) {
	if dry {
		// Start again from a plain copy. If audio was arriving all
		// along, the margin was too thin for how unevenly it arrives.
		if p.steady && time.Since(p.lastPush) < followGap {
			p.margin = min(2*p.margin, Samples(maxPlayoutMargin))
		}
		p.ratio, p.frac, p.settling = 1, 0, false
		p.low, p.played, p.steady = -1, 0, false
		return
	}
	if p.low < 0 || len(p.queue) < p.low {
		p.low = len(p.queue)
	}
	if p.played += frames; p.played < followWindow {
		return
	}
	off := (p.low - p.delay - p.margin) / Channels // frames over the margin
	p.low, p.played, p.steady = -1, 0, true
	p.setSpeed(off, followSlack, followOver)
}

// setSpeed sets the playing speed from how many frames more than it
// should the queue holds; within slack frames it is left alone. over is
// how many frames the difference is given to play out.
func (p *Playout) setSpeed(off, slack, over int) {
	switch {
	case off < -slack || off > slack:
		p.settling = false
		p.trim = max(-followMax, min(followMax, p.trim+float64(off)/followTrim))
		p.ratio = 1 + max(-followMax, min(followMax, float64(off)/float64(over)+p.trim))
	case p.trim > 1e-6 || p.trim < -1e-6:
		// Where it should be, at the speed that holds it there.
		p.settling = false
		p.ratio = 1 + p.trim
	case p.frac != 0:
		// In step with the device: get back onto a whole frame.
		p.ratio, p.settling = 1+followSettle, true
	default:
		p.ratio = 1
	}
}

// Reset empties the queue.
func (p *Playout) Reset() {
	p.mu.Lock()
	p.restart()
	p.slip, p.trim, p.missed = 0, 0, 0
	p.mu.Unlock()
}

// restart empties the queue and forgets what was learned about the
// device's speed.
func (p *Playout) restart() {
	p.queue, p.playing, p.running = nil, false, false
	p.offSum, p.offN = 0, 0
	p.played, p.steady = 0, false
	if p.follow {
		p.ratio, p.frac, p.settling = 1, 0, false
		p.low = -1
		clear(p.hist)
	}
}

// Len returns the number of queued samples, including any delay.
func (p *Playout) Len() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.queue)
}
