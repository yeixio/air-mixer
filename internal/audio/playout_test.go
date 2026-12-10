package audio

import (
	"math"
	"testing"
	"time"
)

func TestPlayout(t *testing.T) {
	p := NewPlayout(4, 0)
	dst := make([]float32, 3)
	if n := p.Fill(dst); n != 0 || dst[0] != 0 {
		t.Fatalf("empty Fill = %d %v", n, dst)
	}
	if !p.Push([]float32{1, 2}) || !p.Push([]float32{3, 4}) {
		t.Fatal("Push within the limit refused")
	}
	if p.Push([]float32{5}) {
		t.Error("Push past the limit accepted")
	}
	if n := p.Fill(dst); n != 3 || dst[2] != 3 {
		t.Errorf("Fill = %d %v", n, dst)
	}
	if n := p.Fill(dst); n != 1 || dst[0] != 4 || dst[1] != 0 {
		t.Errorf("Fill = %d %v, want the remainder then silence", n, dst)
	}
	p.Push([]float32{1, 1})
	p.Reset()
	if p.Len() != 0 {
		t.Error("Reset left audio")
	}
}

func TestPlayoutDelay(t *testing.T) {
	p := NewPlayout(4, 3) // rounded down to whole frames: 2 samples
	if !p.Push([]float32{1, 1, 1, 1}) {
		t.Fatal("Push refused")
	}
	if p.Len() != 6 {
		t.Fatalf("Len = %d, want the delay plus the audio", p.Len())
	}
	dst := make([]float32, 6)
	p.Fill(dst)
	if dst[0] != 0 || dst[1] != 0 || dst[2] != 1 {
		t.Errorf("Fill = %v, want silence first", dst)
	}

	// Playing on without a gap adds no more delay.
	p.Push([]float32{2, 2})
	if p.Len() != 2 {
		t.Errorf("Len while playing = %d, want no extra delay", p.Len())
	}
	// After running dry, the delay applies again.
	p.Fill(make([]float32, 4))
	p.Push([]float32{3, 3})
	if p.Len() != 4 {
		t.Errorf("Len after a gap = %d, want the delay again", p.Len())
	}

	// A Push that does not fit does not leave the delay behind.
	q := NewPlayout(2, 2)
	if q.Push([]float32{1, 1, 1}) || q.Len() != 0 {
		t.Errorf("oversized Push: Len = %d", q.Len())
	}
}

func TestSamples(t *testing.T) {
	if got := Samples(time.Second); got != SampleRate*Channels {
		t.Errorf("Samples(1s) = %d", got)
	}
	if got := Samples(0); got != 0 {
		t.Errorf("Samples(0) = %d", got)
	}
}

// deviceRun is what runDevice saw.
type deviceRun struct {
	refused int     // pushes that did not fit
	dry     int     // times the queue ran out after the first second
	dryLate int     // of those, the ones in the last half of the run
	low     int     // the queue's lowest level after a Fill in the last half, in frames
	high    int     // and its highest
	jump    float32 // the biggest step between two played samples after the first second
}

// runDevice plays a 1 kHz tone through a Playout for seconds of device
// time. The source makes audio drift times as fast as the device plays
// it and hands it over burst 10 ms buffers at a time, and the device
// takes 512 frames at a time.
func runDevice(p *Playout, drift float64, burst, seconds int) (run deviceRun) {
	const pull, chunk = 512, SampleRate / 100
	var made float64 // source frames owed to the queue
	sent := 0        // source frames pushed so far
	dst := make([]float32, pull*Channels)
	var last float32
	run.low = 1 << 30
	total := seconds * SampleRate
	for at := 0; at < total; at += pull {
		for made += pull * drift; made >= float64(burst*chunk); made -= float64(burst * chunk) {
			for range burst {
				buf := make([]float32, chunk*Channels)
				for i := range chunk {
					v := float32(0.5 * math.Sin(2*math.Pi*1000*float64(sent+i)/SampleRate))
					buf[2*i], buf[2*i+1] = v, v
				}
				if !p.Push(buf) {
					run.refused++
				}
				sent += chunk
			}
		}
		n := p.Fill(dst)
		if at < SampleRate {
			last = dst[len(dst)-Channels]
			continue
		}
		late := at > total/2
		if n < len(dst) {
			run.dry++
			if late {
				run.dryLate++
			}
		}
		for i := 0; i < len(dst); i += Channels {
			d := dst[i] - last
			run.jump = max(run.jump, d, -d)
			last = dst[i]
		}
		if late {
			run.low, run.high = min(run.low, p.Len()/Channels), max(run.high, p.Len()/Channels)
		}
	}
	return run
}

func TestPlayoutFollowsTheDevice(t *testing.T) {
	// A 1 kHz tone at half scale never moves more than this per sample.
	const smooth = 0.075
	margin := Samples(PlayoutMargin) / Channels
	for _, drift := range []float64{1, 1.0002, 0.998} {
		p := NewPlayout(SampleRate*Channels/2, 0).FollowDevice()
		run := runDevice(p, drift, 1, 90)
		low, high, jump := run.low, run.high, run.jump
		if run.refused != 0 || run.dry != 0 {
			t.Errorf("drift %v: %d buffers dropped and the queue ran dry %d times", drift, run.refused, run.dry)
		}
		// After a Fill the queue holds the margin, give or take the
		// slack, plus up to one buffer that just arrived.
		if low < margin-3*followSlack || high > margin+3*followSlack+2*SampleRate/100 {
			t.Errorf("drift %v: the queue ranged from %d to %d frames, want it near %d", drift, low, high, margin)
		}
		if jump > smooth {
			t.Errorf("drift %v: the tone jumps by %v between samples, want it smooth", drift, jump)
		}
	}

	// Without following, the same drift fills the queue and drops audio.
	p := NewPlayout(SampleRate*Channels/10, 0)
	if run := runDevice(p, 1.002, 1, 80); run.refused == 0 {
		t.Error("a plain Playout kept up with a slow device; the test proves nothing")
	}
}

func TestPlayoutFollowingKeepsItsDelay(t *testing.T) {
	delay := Samples(100 * time.Millisecond)
	p := NewPlayout(SampleRate*Channels/2, delay).FollowDevice()
	run := runDevice(p, 1.0005, 1, 60)
	want := (delay + Samples(PlayoutMargin)) / Channels
	if run.dry != 0 || run.low < want-3*followSlack || run.high > want+3*followSlack+2*SampleRate/100 {
		t.Errorf("ran dry %d times and ranged from %d to %d frames, want it near %d", run.dry, run.low, run.high, want)
	}
}

func TestPlayoutFollowingIsExactWhenInStep(t *testing.T) {
	p := NewPlayout(SampleRate*Channels/2, 0).FollowDevice()
	in := tone(440, SampleRate, 3*SampleRate, Channels)
	var out []float32
	dst := make([]float32, 441*Channels)
	for i := 0; i < len(in); i += len(dst) {
		if !p.Push(in[i : i+len(dst)]) {
			t.Fatal("Push refused")
		}
		p.Fill(dst)
		out = append(out, dst...)
	}
	lead := Samples(PlayoutMargin)
	if !equal(out[lead:], in[:len(in)-lead]) {
		t.Error("a device in step with its source should play the audio untouched, after the margin")
	}
}

func TestPlayoutFollowingRidesOutUnevenAudio(t *testing.T) {
	// Audio that comes 60 ms at a time: the margin is kept under the
	// queue's lowest point, so the bursts never empty it.
	p := NewPlayout(SampleRate*Channels/2, 0).FollowDevice()
	run := runDevice(p, 1.0001, 6, 60)
	margin := Samples(PlayoutMargin) / Channels
	if run.dry != 0 || run.refused != 0 || run.low < margin-3*followSlack {
		t.Errorf("ran dry %d times, dropped %d buffers, and the queue fell to %d frames", run.dry, run.refused, run.low)
	}

	// A hiccup longer than the margin, while audio is still arriving,
	// doubles the margin for next time.
	hiccup := make([]float32, Samples(30*time.Millisecond))
	for range 5 {
		p.Fill(hiccup)
	}
	if got := p.margin; got != 2*Samples(PlayoutMargin) {
		t.Errorf("margin after a hiccup = %d samples, want it doubled to %d", got, 2*Samples(PlayoutMargin))
	}
	// A source that simply stopped doesn't.
	p = NewPlayout(SampleRate*Channels/2, 0).FollowDevice()
	runDevice(p, 1, 1, 10)
	p.lastPush = time.Now().Add(-time.Second)
	for range 10 {
		p.Fill(hiccup)
	}
	if got := p.margin; got != Samples(PlayoutMargin) {
		t.Errorf("margin after the source stopped = %d samples, want it unchanged", got)
	}
}
