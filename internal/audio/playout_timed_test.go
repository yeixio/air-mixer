package audio

import (
	"testing"
	"time"
)

// timedRun describes a simulated output that is given audio with times.
type timedRun struct {
	speed   float64       // how fast the device's clock runs against real time
	pull    int           // frames the device takes at a time
	latency time.Duration // what the device adds
	lead    time.Duration // how far ahead of its capture audio is asked to play
	seconds int
	// shift moves the times of all audio from shiftAt seconds on.
	shiftAt int
	shift   time.Duration
	// lag is how long after its capture audio reaches the output.
	lag time.Duration
}

// timedResult is what the device played.
type timedResult struct {
	worst   time.Duration // furthest from its time a frame was heard, in the last half
	mean    time.Duration // the average, signed: positive is late
	silent  int           // frames of silence in the last half
	refused int
}

// rampStep makes frame i of the test signal (i+1)*rampStep, so a played
// sample says which frame it is, also between two frames.
const rampStep = 1.0 / (1 << 21)

// runTimed plays a ramp through p the way a device with its own clock
// would, and measures when each frame is heard against when it was due.
func runTimed(p *Playout, r timedRun) (res timedResult) {
	const chunk = SampleRate / 100
	base := time.Unix(1_700_000_000, 0)
	at := func(frames float64) time.Time {
		return base.Add(time.Duration(frames / SampleRate * float64(time.Second)))
	}
	due := func(frame float64) time.Duration { // since base
		d := time.Duration(frame/SampleRate*float64(time.Second)) + r.lead
		if r.shiftAt > 0 && frame >= float64(r.shiftAt*SampleRate) {
			d += r.shift
		}
		return d
	}
	if r.pull == 0 {
		r.pull = 512
	}
	dst := make([]float32, r.pull*Channels)
	sent := 0
	var sum float64
	var counted int
	for k := 0; ; k++ {
		// The device asks for its k-th buffer when its own clock says so.
		now := float64(k*r.pull) / r.speed // in real frames since base
		if now >= float64(r.seconds*SampleRate) {
			break
		}
		arrived := now - r.lag.Seconds()*SampleRate
		for float64(sent+chunk) <= arrived {
			buf := make([]float32, chunk*Channels)
			for i := range chunk {
				v := float32(sent+i+1) * rampStep
				buf[2*i], buf[2*i+1] = v, v
			}
			if !p.pushAt(buf, base.Add(due(float64(sent))), at(float64(sent+chunk)+r.lag.Seconds()*SampleRate)) {
				res.refused++
			}
			sent += chunk
		}
		p.FillAt(dst, at(now))
		if now < float64(r.seconds*SampleRate)/2 {
			continue
		}
		for j := 0; j < r.pull; j += 64 {
			v := float64(dst[2*j])
			if v == 0 {
				res.silent += 64
				continue
			}
			frame := v/rampStep - 1
			heard := time.Duration((now+float64(j)/r.speed)/SampleRate*float64(time.Second)) + r.latency
			off := heard - due(frame)
			sum += float64(off)
			counted++
			if off < 0 {
				off = -off
			}
			res.worst = max(res.worst, off)
		}
	}
	if counted > 0 {
		res.mean = time.Duration(sum / float64(counted))
	}
	return res
}

func newTimed(latency time.Duration) *Playout {
	return NewPlayout(SampleRate, 0).FollowDevice().SetLatency(latency)
}

func TestPlayoutPlaysAtItsTime(t *testing.T) {
	const latency = 50 * time.Millisecond
	res := runTimed(newTimed(latency), timedRun{speed: 1, latency: latency, lead: 80 * time.Millisecond, seconds: 10})
	if res.worst > 50*time.Microsecond || res.silent > 0 || res.refused > 0 {
		t.Errorf("a device in step: %+v, want every frame within a frame of its time", res)
	}

	// The margin outputs ask for covers a device that takes audio in
	// bigger lumps than it arrives in.
	p := newTimed(latency)
	res = runTimed(p, timedRun{speed: 1, pull: 1024, latency: latency, lead: latency + TimedMargin, seconds: 10})
	if res.worst > 50*time.Microsecond || res.silent > 0 || p.Slip() != 0 {
		t.Errorf("with only the margin in hand: %+v, slipped %v", res, p.Slip())
	}

	// Asked to wait for a slow speaker, it holds two seconds of audio.
	p = newTimed(latency)
	res = runTimed(p, timedRun{speed: 1, pull: 1024, latency: latency, lead: 2100 * time.Millisecond, seconds: 10})
	if res.worst > 50*time.Microsecond || res.silent > 0 || res.refused > 0 {
		t.Errorf("waiting for a slow speaker: %+v", res)
	}
	if got := p.Len() / Channels; got < 2*SampleRate-2048 || got > 2*SampleRate+4096 {
		t.Errorf("it holds %d frames, want about two seconds", got)
	}
}

func TestPlayoutStaysOnTimeAsTheDeviceDrifts(t *testing.T) {
	const latency = 50 * time.Millisecond
	for _, speed := range []float64{1.0005, 0.9995, 1.002, 0.998} {
		res := runTimed(newTimed(latency), timedRun{speed: speed, latency: latency, lead: 80 * time.Millisecond, seconds: 120})
		if res.worst > 3*time.Millisecond || res.silent > 0 || res.refused > 0 {
			t.Errorf("device at %v: %+v, want it within 3ms of its time", speed, res)
		}
	}
	// Without following, the drift is taken out in steps instead.
	p := NewPlayout(SampleRate, 0).SetLatency(latency)
	res := runTimed(p, timedRun{speed: 1.001, latency: latency, lead: 80 * time.Millisecond, seconds: 120})
	if res.worst > 60*time.Millisecond || res.silent > SampleRate {
		t.Errorf("fixed speed: %+v, want it lined up again before it is far off", res)
	}
}

func TestPlayoutFollowsItsTimesMoving(t *testing.T) {
	const latency = 50 * time.Millisecond
	// Later: a slower speaker joined. Earlier: it left again.
	for _, shift := range []time.Duration{300 * time.Millisecond, -300 * time.Millisecond} {
		res := runTimed(newTimed(latency), timedRun{
			speed: 1, latency: latency, lead: 500 * time.Millisecond, seconds: 20,
			shiftAt: 5, shift: shift,
		})
		if res.worst > 50*time.Microsecond || res.silent > 0 {
			t.Errorf("times moved by %v: %+v, want it on the new times", shift, res)
		}
	}
}

func TestPlayoutSlipsWhenAudioArrivesLate(t *testing.T) {
	const latency = 50 * time.Millisecond
	// Audio reaches the output 45 ms after capture but is asked for 20
	// ms after it: it can't be on time.
	p := newTimed(latency)
	res := runTimed(p, timedRun{speed: 1, latency: latency, lead: latency + 20*time.Millisecond, lag: 45 * time.Millisecond, seconds: 30})
	if res.silent > 0 {
		t.Errorf("%d frames of silence in the last half, want it to settle on playing late", res.silent)
	}
	slip := p.Slip()
	if slip < 30*time.Millisecond || slip > 80*time.Millisecond {
		t.Errorf("it slipped %v, want a little more than the 25ms it was short", slip)
	}
	if d := res.mean - slip; d < -time.Millisecond || d > time.Millisecond {
		t.Errorf("played %v late with a slip of %v, want the two to agree", res.mean, slip)
	}
}

func TestPlayoutTimedAndUntimed(t *testing.T) {
	p := newTimed(0)
	now := time.Unix(1_700_000_000, 0)
	one := []float32{1, 1, 1, 1}
	// Due in ten frames: silence first.
	if !p.pushAt(one, now.Add(FramesDuration(10)), now) {
		t.Fatal("push refused")
	}
	dst := make([]float32, 16)
	if n := p.FillAt(dst, now); n != 0 || dst[15] != 0 {
		t.Fatalf("Fill before its time = %d %v", n, dst)
	}
	if n := p.FillAt(dst, now.Add(FramesDuration(8))); n != 4 || dst[3] != 0 || dst[4] != 1 || dst[7] != 1 || dst[8] != 0 {
		t.Fatalf("Fill across its time = %d %v, want two frames of silence, then the audio", n, dst)
	}
	// Late by a frame: that frame is skipped.
	late := now.Add(time.Second)
	p.pushAt([]float32{1, 1, 2, 2}, late.Add(-FramesDuration(1)), late)
	if n := p.FillAt(dst, late); n != 2 || dst[0] != 2 {
		t.Errorf("Fill of late audio = %d %v, want only the frame still due", n, dst)
	}
	// A gap in the times is silence of the same length.
	t0 := now.Add(2 * time.Second)
	p.pushAt(one, t0, t0)
	p.pushAt([]float32{3, 3}, t0.Add(FramesDuration(2)+time.Second), t0)
	if got, want := p.Len(), 4+SampleRate*Channels+2; got != want {
		t.Errorf("Len after a gap = %d, want %d", got, want)
	}
	// Audio without a time goes back to as soon as possible.
	if !p.PushAt([]float32{5, 5}, time.Time{}) {
		t.Fatal("untimed push refused")
	}
	if p.Len() != 2+Samples(PlayoutMargin) {
		t.Errorf("Len after switching back = %d, want only the new audio behind its margin", p.Len())
	}
}
