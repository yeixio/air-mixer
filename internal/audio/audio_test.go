package audio

import (
	"errors"
	"math"
	"testing"
	"time"
)

func recv(t *testing.T, ch <-chan Timed) []float32 {
	t.Helper()
	select {
	case b, ok := <-ch:
		if !ok {
			t.Fatal("channel closed")
		}
		return b.Samples
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for samples")
	}
	return nil
}

func expectNothing(t *testing.T, ch <-chan Timed) {
	t.Helper()
	select {
	case b := <-ch:
		t.Fatalf("unexpected buffer %v", b.Samples)
	case <-time.After(50 * time.Millisecond):
	}
}

func equal(a, b []float32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if math.Abs(float64(a[i]-b[i])) > 1e-6 {
			return false
		}
	}
	return true
}

func TestMixerSingleInputPassesThrough(t *testing.T) {
	m := NewMixer(1000)
	defer m.Close()
	in := make(chan []float32, 1)
	if err := m.AddInput("a", in, 0.5); err != nil {
		t.Fatal(err)
	}
	in <- []float32{0.2, -0.4, 1, -1}
	if got, want := recv(t, m.Output()), []float32{0.1, -0.2, 0.5, -0.5}; !equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestMixerSumsAlignedInputs(t *testing.T) {
	m := NewMixer(1000)
	defer m.Close()
	a, b := make(chan []float32, 1), make(chan []float32, 1)
	m.AddInput("a", a, 1)
	m.AddInput("b", b, 0.5)

	a <- []float32{0.1, 0.2, 0.3, 0.4}
	expectNothing(t, m.Output()) // waits for b

	b <- []float32{0.2, 0.2}
	if got, want := recv(t, m.Output()), []float32{0.2, 0.3}; !equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	b <- []float32{0.4, 0.4}
	if got, want := recv(t, m.Output()), []float32{0.5, 0.6}; !equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestMixerClipsSum(t *testing.T) {
	m := NewMixer(1000)
	defer m.Close()
	a, b := make(chan []float32, 1), make(chan []float32, 1)
	m.AddInput("a", a, 1)
	m.AddInput("b", b, 1)
	a <- []float32{0.8, -0.8}
	b <- []float32{0.8, -0.8}
	if got, want := recv(t, m.Output()), []float32{1, -1}; !equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestMixerDoesNotWaitForStalledInput(t *testing.T) {
	m := NewMixer(4)
	defer m.Close()
	a := make(chan []float32, 2)
	m.AddInput("a", a, 1)
	m.AddInput("stalled", make(chan []float32), 1)

	a <- []float32{0.1, 0.1}
	expectNothing(t, m.Output())
	a <- []float32{0.2, 0.2}
	if got, want := recv(t, m.Output()), []float32{0.1, 0.1, 0.2, 0.2}; !equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestMixerRemoveAndEOF(t *testing.T) {
	m := NewMixer(1000)
	defer m.Close()
	a, b := make(chan []float32, 1), make(chan []float32, 1)
	m.AddInput("a", a, 1)
	m.AddInput("b", b, 1)

	if err := m.AddInput("a", a, 1); !errors.Is(err, ErrInputExists) {
		t.Errorf("duplicate AddInput error = %v", err)
	}
	if err := m.RemoveInput("b"); err != nil {
		t.Fatal(err)
	}
	if err := m.RemoveInput("b"); !errors.Is(err, ErrInputNotFound) {
		t.Errorf("second RemoveInput error = %v", err)
	}
	a <- []float32{0.3, 0.3}
	if got := recv(t, m.Output()); !equal(got, []float32{0.3, 0.3}) {
		t.Errorf("got %v after removing b", got)
	}

	close(a)
	deadline := time.Now().Add(2 * time.Second)
	for m.Len() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("input not removed after its channel closed")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestMixerVolume(t *testing.T) {
	m := NewMixer(1000)
	defer m.Close()
	a := make(chan []float32, 1)
	if err := m.AddInput("a", a, 2); !errors.Is(err, ErrInvalidVolume) {
		t.Errorf("AddInput volume 2 error = %v", err)
	}
	m.AddInput("a", a, 1)
	if err := m.SetVolume("a", 0.25); err != nil {
		t.Fatal(err)
	}
	if err := m.SetVolume("a", -1); !errors.Is(err, ErrInvalidVolume) {
		t.Errorf("SetVolume -1 error = %v", err)
	}
	if err := m.SetVolume("missing", 1); !errors.Is(err, ErrInputNotFound) {
		t.Errorf("SetVolume missing error = %v", err)
	}
	a <- []float32{1, 1}
	if got := recv(t, m.Output()); !equal(got, []float32{0.25, 0.25}) {
		t.Errorf("got %v", got)
	}
}

func TestMixerCloseClosesOutput(t *testing.T) {
	m := NewMixer(1000)
	m.AddInput("a", make(chan []float32), 1)
	m.Close()
	m.Close()
	if _, ok := <-m.Output(); ok {
		t.Error("output still open after Close")
	}
	if err := m.AddInput("b", make(chan []float32), 1); err == nil {
		t.Error("AddInput succeeded after Close")
	}
}

func TestGainDoesNotModifyInput(t *testing.T) {
	in := []float32{0.5, -0.5}
	out := Gain(in, 0.5)
	if !equal(in, []float32{0.5, -0.5}) || !equal(out, []float32{0.25, -0.25}) {
		t.Errorf("in=%v out=%v", in, out)
	}
}

func TestSampleConversions(t *testing.T) {
	for _, tc := range []struct {
		in   float32
		want int16
	}{{0, 0}, {0.5, 16384}, {-1, -32768}, {1, 32767}, {2, 32767}, {-2, -32768}} {
		if got := FloatToInt16(tc.in); got != tc.want {
			t.Errorf("FloatToInt16(%v) = %d, want %d", tc.in, got, tc.want)
		}
	}
	if got := Int16ToFloat(-32768); got != -1 {
		t.Errorf("Int16ToFloat(-32768) = %v", got)
	}
	if Clamp(1.5) != 1 || Clamp(-1.5) != -1 || Clamp(0.25) != 0.25 {
		t.Error("Clamp")
	}
}

func TestRemixChannels(t *testing.T) {
	cases := []struct {
		in       []float32
		from, to int
		want     []float32
	}{
		{[]float32{0.1, 0.2}, 1, 2, []float32{0.1, 0.1, 0.2, 0.2}},
		{[]float32{0.2, 0.4, -0.2, 0}, 2, 1, []float32{0.3, -0.1}},
		{[]float32{0.1, 0.2}, 2, 2, []float32{0.1, 0.2}},
		{[]float32{1, 2, 3, 4, 5, 6}, 3, 2, []float32{1, 2, 4, 5}},
		{[]float32{1, 2}, 2, 3, []float32{1, 2, 0}},
	}
	for _, tc := range cases {
		got, err := RemixChannels(tc.in, tc.from, tc.to)
		if err != nil || !equal(got, tc.want) {
			t.Errorf("RemixChannels(%v, %d, %d) = %v, %v; want %v", tc.in, tc.from, tc.to, got, err, tc.want)
		}
	}
	if _, err := RemixChannels([]float32{1, 2, 3}, 2, 1); err == nil {
		t.Error("expected misaligned input to fail")
	}
	if _, err := RemixChannels(nil, 0, 1); err == nil {
		t.Error("expected zero channels to fail")
	}
}

// tone is n frames of a sine at freq Hz, sampled at rate, on every channel.
func tone(freq float64, rate, n, channels int) []float32 {
	out := make([]float32, 0, n*channels)
	for i := range n {
		v := float32(0.5 * math.Sin(2*math.Pi*freq*float64(i)/float64(rate)))
		for range channels {
			out = append(out, v)
		}
	}
	return out
}

// settled is the first output frame whose filter no longer reaches back
// into the silence before the stream.
func settled(r *Resampler, from, to int) int {
	return 2*r.Delay()*to/from + 2
}

// level is the loudest sample of a channel-0 stretch, skipping the start,
// where the filter is still filling.
func level(samples []float32, channels, skip int) float32 {
	var peak float32
	for i := skip * channels; i < len(samples); i += channels {
		peak = max(peak, float32(math.Abs(float64(samples[i]))))
	}
	return peak
}

func TestResamplerKeepsATone(t *testing.T) {
	for _, rates := range [][2]int{{48000, 44100}, {44100, 48000}, {22050, 44100}, {96000, 44100}} {
		from, to := rates[0], rates[1]
		r, err := NewResampler(from, to, 2)
		if err != nil {
			t.Fatal(err)
		}
		const freq = 1000
		out, err := r.Process(tone(freq, from, from/2, 2))
		if err != nil {
			t.Fatal(err)
		}
		// Output frame n is the input at time n/to, held back by Delay.
		delay := float64(r.Delay()) / float64(from)
		var worst float64
		for n := settled(r, from, to); n < len(out)/2; n++ {
			want := 0.5 * math.Sin(2*math.Pi*freq*(float64(n)/float64(to)-delay))
			for c := range 2 {
				worst = max(worst, math.Abs(float64(out[2*n+c])-want))
			}
		}
		if worst > 1e-3 {
			t.Errorf("%d -> %d Hz: a 1 kHz tone is off by up to %g", from, to, worst)
		}
	}
}

func TestResamplerIsTheSameInChunks(t *testing.T) {
	in := tone(3000, 48000, 4800, 2)
	whole, _ := NewResampler(48000, 44100, 2)
	want, err := whole.Process(in)
	if err != nil {
		t.Fatal(err)
	}
	pieces, _ := NewResampler(48000, 44100, 2)
	var got []float32
	for len(in) > 0 {
		n := min(len(in), 2*(1+len(got)%97)) // uneven chunks, down to one frame
		out, err := pieces.Process(in[:n])
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, out...)
		in = in[n:]
	}
	if !equal(got, want) {
		t.Errorf("chunked output differs from one piece: %d and %d samples", len(got), len(want))
	}
}

func TestResamplerFiltersWhatTheNewRateCannotHold(t *testing.T) {
	// 12 kHz does not fit in 16 kHz audio. Left in, it would come out as
	// a loud false tone at 4 kHz.
	r, _ := NewResampler(48000, 16000, 1)
	out, err := r.Process(tone(12000, 48000, 24000, 1))
	if err != nil {
		t.Fatal(err)
	}
	if peak := level(out, 1, 4*r.Delay()); peak > 0.5/1000 { // 60 dB down
		t.Errorf("a 12 kHz tone leaks into 16 kHz audio at %g", peak)
	}
	// What fits passes at full level.
	r, _ = NewResampler(48000, 16000, 1)
	out, _ = r.Process(tone(3000, 48000, 24000, 1))
	if peak := level(out, 1, 4*r.Delay()); peak < 0.49 || peak > 0.51 {
		t.Errorf("a 3 kHz tone comes out at %g, want 0.5", peak)
	}
}

func TestResamplerSteadyLevelAndErrors(t *testing.T) {
	r, _ := NewResampler(44100, 48000, 2)
	in := make([]float32, 2*4410)
	for i := range in {
		in[i] = 0.25
	}
	out, err := r.Process(in)
	if err != nil {
		t.Fatal(err)
	}
	for i := 2 * settled(r, 44100, 48000); i < len(out); i++ {
		if d := out[i] - 0.25; d > 1e-5 || d < -1e-5 {
			t.Fatalf("a steady 0.25 came out as %v at sample %d", out[i], i)
		}
	}
	if _, err := r.Process([]float32{1}); err == nil {
		t.Error("expected misaligned input to fail")
	}
	if _, err := NewResampler(0, 1, 1); err == nil {
		t.Error("expected invalid rate to fail")
	}
	same, _ := NewResampler(44100, 44100, 2)
	if out, _ := same.Process([]float32{0.1, 0.2}); !equal(out, []float32{0.1, 0.2}) || same.Delay() != 0 {
		t.Errorf("equal rates changed the audio: %v", out)
	}
}

func TestResamplerLength(t *testing.T) {
	r, _ := NewResampler(48000, 44100, 2)
	total := 0
	for range 100 {
		out, _ := r.Process(make([]float32, 2*480))
		total += len(out) / 2
	}
	// 48000 input frames should become about 44100 output frames.
	if total < 44090 || total > 44110 {
		t.Errorf("resampled 48000 frames to %d, want about 44100", total)
	}
}

func TestConverter(t *testing.T) {
	c, err := NewConverter(Format{48000, 1}, Internal)
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.Process(make([]float32, 480))
	if err != nil {
		t.Fatal(err)
	}
	if len(out)%2 != 0 || len(out) == 0 {
		t.Errorf("converted to %d samples", len(out))
	}
	same, _ := NewConverter(Internal, Internal)
	in := []float32{0.1, 0.2}
	if out, _ := same.Process(in); !equal(out, in) {
		t.Errorf("identity conversion changed samples: %v", out)
	}
	if _, err := NewConverter(Format{}, Internal); err == nil {
		t.Error("expected invalid format to fail")
	}
}

func TestMixerPlaysTheTailOfAnEndedInput(t *testing.T) {
	m := NewMixer(1000)
	defer m.Close()
	music := make(chan []float32, 4)
	clip := make(chan []float32, 4)
	m.AddInput("music", music, 1)
	m.AddInput("clip", clip, 1)

	clip <- []float32{0.1, 0.1, 0.2, 0.2}
	close(clip)
	music <- []float32{0.5, 0.5}
	if got := recv(t, m.Output()); !equal(got, []float32{0.6, 0.6}) {
		t.Fatalf("got %v", got)
	}
	// The clip has ended but still holds samples; they are not dropped.
	music <- []float32{0.5, 0.5}
	if got := recv(t, m.Output()); !equal(got, []float32{0.7, 0.7}) {
		t.Fatalf("got %v, want the rest of the clip", got)
	}
	music <- []float32{0.5, 0.5}
	if got := recv(t, m.Output()); !equal(got, []float32{0.5, 0.5}) {
		t.Fatalf("got %v after the clip drained", got)
	}
	if m.Len() != 1 {
		t.Errorf("Len = %d after the clip drained, want 1", m.Len())
	}
}

func TestMixerDrainsWhenOnlyEndedInputsRemain(t *testing.T) {
	m := NewMixer(1000)
	defer m.Close()
	clip := make(chan []float32, 1)
	m.AddInput("clip", clip, 0.5)
	clip <- []float32{0.4, 0.4}
	if got := recv(t, m.Output()); !equal(got, []float32{0.2, 0.2}) {
		t.Fatalf("got %v", got)
	}
	close(clip)
	deadline := time.Now().Add(2 * time.Second)
	for m.Len() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("ended input not removed")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestLimiter(t *testing.T) {
	l := NewLimiter(20000)
	quiet := []float32{0.5, -0.25, 1, -1, 0}
	got := append([]float32(nil), quiet...)
	l.Process(got)
	for i := range quiet {
		if got[i] != quiet[i] {
			t.Fatalf("quiet audio changed: %v", got)
		}
	}
	if l.Active() {
		t.Fatal("active without a peak")
	}

	// A sine at twice full scale stays inside [-1, 1] and keeps its shape:
	// after the first peak the gain barely moves, so the output is still
	// close to a sine at full scale rather than a square wave.
	loud := make([]float32, 4000)
	for i := range loud {
		loud[i] = 2 * float32(math.Sin(float64(i)*2*math.Pi/100))
	}
	l.Process(loud)
	if !l.Active() {
		t.Fatal("not active after a peak")
	}
	flat := 0
	for i, s := range loud {
		if s > 1 || s < -1 {
			t.Fatalf("sample %d is %v", i, s)
		}
		if i > 200 && (s > 0.999 || s < -0.999) {
			flat++
		}
	}
	if flat > len(loud)/10 {
		t.Errorf("%d of %d samples sit at full scale; the limiter is clipping", flat, len(loud))
	}

	// The level comes back once the peak has passed.
	tail := make([]float32, 80000)
	for i := range tail {
		tail[i] = 0.5
	}
	l.Process(tail)
	if l.Active() || tail[len(tail)-1] != 0.5 {
		t.Errorf("gain did not recover: active %v, last %v", l.Active(), tail[len(tail)-1])
	}
	if tail[0] >= 0.5 {
		t.Errorf("gain jumped back at once: first %v", tail[0])
	}
}

func TestMixerKeepsTimes(t *testing.T) {
	m := NewMixer(1000)
	defer m.Close()
	next := func() Timed {
		t.Helper()
		select {
		case b := <-m.Output():
			return b
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for samples")
			return Timed{}
		}
	}
	t0 := time.Unix(1_700_000_000, 0)
	music, bell, plain := make(chan Timed, 4), make(chan Timed, 4), make(chan []float32, 4)

	// An announcement alone gives its own times.
	if err := m.AddTimedInput("bell", bell, 1, true); err != nil {
		t.Fatal(err)
	}
	bell <- Timed{[]float32{0.1, 0.1}, t0}
	if b := next(); !b.At.Equal(t0) {
		t.Errorf("announcement alone: at %v, want its own time", b.At.Sub(t0))
	}

	// Music joins: its times lead although it came second, and a buffer
	// that starts part way into one of its own is timed from there.
	if err := m.AddTimedInput("music", music, 1, false); err != nil {
		t.Fatal(err)
	}
	t1 := t0.Add(time.Hour)
	music <- Timed{[]float32{0.2, 0.2, 0.2, 0.2, 0.2, 0.2}, t1}
	bell <- Timed{[]float32{0.1, 0.1}, t0.Add(time.Second)}
	if b := next(); len(b.Samples) != 2 || !b.At.Equal(t1) {
		t.Errorf("music and announcement: %d samples at %v, want the music's time", len(b.Samples), b.At.Sub(t1))
	}
	bell <- Timed{[]float32{0.1, 0.1, 0.1, 0.1}, t0.Add(2 * time.Second)}
	if b := next(); len(b.Samples) != 4 || !b.At.Equal(t1.Add(FramesDuration(1))) {
		t.Errorf("second buffer: %d samples at %v, want one frame into the music", len(b.Samples), b.At.Sub(t1))
	}

	// Audio without times mixes in and changes nothing; alone it has none.
	if err := m.RemoveInput("bell"); err != nil {
		t.Fatal(err)
	}
	if err := m.AddInput("plain", plain, 1); err != nil {
		t.Fatal(err)
	}
	t2 := t1.Add(time.Minute)
	plain <- []float32{0.3, 0.3}
	music <- Timed{[]float32{0.2, 0.2}, t2}
	if b := next(); !b.At.Equal(t2) {
		t.Errorf("with untimed audio: at %v, want the music's time", b.At.Sub(t2))
	}
	if err := m.RemoveInput("music"); err != nil {
		t.Fatal(err)
	}
	plain <- []float32{0.3, 0.3}
	if b := next(); !b.At.IsZero() {
		t.Errorf("untimed audio alone: at %v, want no time", b.At)
	}
}

func TestClock(t *testing.T) {
	var c Clock
	t0 := time.Unix(1_700_000_000, 0)
	const n = SampleRate / 100 // 10 ms buffers
	buf := n * Channels
	span := FramesDuration(n)

	// Evenly arriving audio gets its arrival times.
	now := t0
	for i := range 100 {
		if at := c.Stamp(now, buf); at.Sub(now).Abs() > time.Microsecond {
			t.Fatalf("buffer %d stamped %v off its arrival", i, at.Sub(now))
		}
		now = now.Add(span)
	}
	// Bursts are spaced out evenly: five buffers at once are 10 ms apart.
	first := c.Stamp(now, buf)
	for i := 1; i < 5; i++ {
		if at := c.Stamp(now, buf); at.Sub(first)-time.Duration(i)*span > time.Microsecond {
			t.Fatalf("burst buffer %d is %v after the first", i, at.Sub(first))
		}
	}
	now = now.Add(5 * span)
	// One buffer 30 ms late barely moves the times, so nothing jumps.
	late := c.Stamp(now.Add(30*time.Millisecond), buf)
	if d := late.Sub(now); d < 0 || d > time.Millisecond {
		t.Errorf("a late buffer moved the times by %v, want a slow slew", d)
	}
	// Audio that keeps arriving late pulls the times after it.
	now = now.Add(span)
	var at time.Time
	for range 3000 {
		at = c.Stamp(now.Add(30*time.Millisecond), buf)
		now = now.Add(span)
	}
	if d := at.Sub(now.Add(-span)); d < 29*time.Millisecond || d > 31*time.Millisecond {
		t.Errorf("after 30s of late audio the times are %v behind arrival-free time, want the 30ms", d)
	}
	// A pause starts again from now.
	now = now.Add(10 * time.Second)
	if at := c.Stamp(now, buf); !at.Equal(now) {
		t.Errorf("after a pause stamped %v from now", at.Sub(now))
	}
	// A source that sends far faster than it plays is cut back to now.
	for range 200 {
		at = c.Stamp(now, buf)
	}
	if d := at.Sub(now); d > clockEarly+span {
		t.Errorf("a flood ran the times %v ahead", d)
	}
}
