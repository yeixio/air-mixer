package audio

import "time"

const (
	// timedLimit is the most audio a Playout queues ahead of its time,
	// in samples. It has to cover the slowest speaker everything else
	// waits for, plus a delay set by hand.
	timedLimit = 8 * SampleRate * Channels
	// timedGap is how far the time of new audio may be from where the
	// queue ends before the two no longer count as one stretch of
	// audio. A later time then leaves silence in between; an earlier
	// one starts the queue again.
	timedGap = 20 * time.Millisecond
	// timedSlack is how far, in frames, playing may be from its time,
	// averaged over a window, before the speed changes: one millisecond.
	timedSlack = SampleRate / 1000
	// timedOver is how long being off its time takes to play out, in
	// frames. It is shorter than for audio without times, because here
	// the measure is steadier.
	timedOver = 4 * SampleRate
	// timedCalm is how long no audio must have come for what was learned
	// about audio arriving late to be forgotten.
	timedCalm = 10 * time.Second
	// timedOff is how far off the average may be before the queue is
	// lined up afresh instead of played faster or slower, and timedJump
	// the same for a single Fill, which catches a device that stalled.
	timedOff  = 40 * time.Millisecond
	timedJump = 250 * time.Millisecond
	// timedSlip is how much later everything is played each time the
	// queue runs dry while audio is arriving, and maxTimedSlip the most.
	timedSlip    = 10 * time.Millisecond
	maxTimedSlip = 200 * time.Millisecond
	// timedMisses is how many times the queue may run dry, or hold
	// nothing but late audio, without a calm window in between before
	// everything is played later.
	timedMisses = 3

	// TimedMargin is how far ahead of the time it is due audio should
	// reach a Playout, to cover the device taking audio in lumps and the
	// audio arriving in lumps. Outputs add it to the latency they
	// report.
	TimedMargin = 40 * time.Millisecond
)

// SetLatency tells the Playout how long the device takes to play what
// Fill hands it, and returns the Playout. Audio pushed with PushAt is
// handed over that much ahead of its time.
func (p *Playout) SetLatency(d time.Duration) *Playout {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.latency = max(0, d)
	return p
}

// PushAt queues samples whose first frame should be heard at the given
// time, plus the Playout's delay. The Playout then plays to the clock
// instead of as soon as it can: silence until the time comes, and audio
// that is already late is skipped. With FollowDevice it also plays a touch
// faster or slower to stay on time as the device's clock drifts. That is
// what keeps several outputs together: each plays the same frame at the
// same moment, whatever its own device does.
//
// A zero time is the same as Push. PushAt reports false, and queues
// nothing, when the queue is full.
func (p *Playout) PushAt(samples []float32, at time.Time) bool {
	if at.IsZero() {
		return p.Push(samples)
	}
	return p.pushAt(samples, at, time.Now())
}

func (p *Playout) pushAt(samples []float32, at, now time.Time) bool {
	samples = samples[:len(samples)-len(samples)%Channels]
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.timed {
		p.timed = true
		p.restart()
	}
	at = at.Add(FramesDuration(int64(p.delay / Channels)))
	if len(p.queue) > 0 {
		switch gap := at.Sub(p.tail); {
		case gap < -timedGap:
			p.restart() // the times moved back: what is queued is in the way
		case gap > timedGap:
			silence := Frames(gap) * Channels
			if len(p.queue)+silence+len(samples) > timedLimit {
				p.restart()
				break
			}
			p.queue = append(p.queue, make([]float32, silence)...)
		}
	}
	if len(p.queue)+len(samples) > timedLimit {
		return false
	}
	if now.Sub(p.lastPush) > timedCalm {
		p.slip, p.missed = 0, 0
	}
	p.queue = append(p.queue, samples...)
	p.tail = at.Add(FramesDuration(int64(len(samples) / Channels)))
	p.lastPush = now
	return true
}

// FillAt is Fill for a caller that knows better than the clock when dst
// is handed to the device, such as a sender that works in fixed slots.
func (p *Playout) FillAt(dst []float32, now time.Time) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.timed {
		return p.fill(dst)
	}
	return p.fillTimed(dst, now)
}

// fillTimed fills dst with the audio due when the device plays it. The
// caller holds p.mu.
func (p *Playout) fillTimed(dst []float32, now time.Time) int {
	dst = dst[:len(dst)-len(dst)%Channels]
	if len(p.queue) == 0 {
		clear(dst)
		p.ranDry(now)
		return 0
	}
	// early is how long after dst's first frame the queue's first one is
	// due: positive when playing it now would be too soon.
	head := p.tail.Add(p.slip - FramesDuration(int64(len(p.queue)/Channels)))
	early := head.Sub(now.Add(p.latency))
	pos := 0
	if !p.running || early > timedJump || early < -timedJump {
		// Line the queue up with the device: wait in silence for audio
		// that isn't due yet, or skip what is already late.
		queue := p.queue
		p.restart()
		p.queue = queue
		switch n := Frames(early) * Channels; {
		case n > 0:
			pos = min(n, len(dst))
			clear(dst[:pos])
		case n < 0:
			p.queue = p.queue[min(-n, len(p.queue)):]
		}
		if pos == len(dst) {
			return 0
		}
		if len(p.queue) == 0 {
			// All of it was late. When that keeps happening, audio
			// arrives too late for this output.
			p.queue = nil
			clear(dst[pos:])
			if p.missed++; p.missed >= timedMisses {
				p.missed = 0
				p.slip = min(p.slip+timedSlip, maxTimedSlip)
			}
			return 0
		}
		p.running = true
	} else {
		p.offSum += float64(early) * SampleRate / float64(time.Second)
		p.offN++
	}

	var n int
	if p.follow && (p.ratio != 1 || p.frac != 0) {
		n = p.stretch(dst[pos:])
	} else {
		n = copy(dst[pos:], p.queue)
		p.remember(p.queue[:n])
		p.queue = p.queue[n:]
	}
	if pos+n < len(dst) {
		clear(dst[pos+n:])
		p.queue = nil
		p.ranDry(now)
		return n
	}
	if p.played += len(dst) / Channels; p.played < followWindow {
		return n
	}
	// A window has gone by: see how far off its time playing has been.
	early = 0
	if p.offN > 0 {
		early = time.Duration(p.offSum / float64(p.offN) * float64(time.Second) / SampleRate)
	}
	p.offSum, p.offN, p.played, p.steady = 0, 0, 0, true
	p.missed = 0
	switch {
	case early > timedOff || early < -timedOff:
		p.running = false // too far to make up: line up afresh
	case p.follow:
		// Early means the queue holds less than it should.
		p.setSpeed(-Frames(early), timedSlack, timedOver)
	}
	return n
}

// ranDry notes that the queue ran out at its time. If that keeps
// happening while audio is arriving, it arrives too late for this output,
// and everything is played a little later from here on.
func (p *Playout) ranDry(now time.Time) {
	if p.running && now.Sub(p.lastPush) < followGap {
		if p.missed++; p.missed >= timedMisses {
			p.missed = 0
			p.slip = min(p.slip+timedSlip, maxTimedSlip)
		}
	}
	queue := p.queue
	p.restart()
	p.queue = queue
}

// Slip returns how much later than asked the Playout plays, which it does
// when audio keeps arriving too late to be played on time.
func (p *Playout) Slip() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.slip
}
