package audio

import "time"

// Timed is a buffer of audio with the time it belongs to. Between a source
// and the mixers, At is when the buffer's first frame was captured, on the
// source's Clock. On its way to an output, At is when that frame should be
// heard. The zero time means the buffer has no time of its own and is
// played as soon as possible.
type Timed struct {
	Samples []float32
	At      time.Time
}

// FramesDuration returns how long frames of audio in the internal format
// last.
func FramesDuration(frames int64) time.Duration {
	return time.Duration(frames * int64(time.Second) / SampleRate)
}

// Frames returns the number of frames in d of audio in the internal
// format, rounded to the nearest. It is negative when d is.
func Frames(d time.Duration) int {
	n := int64(d) * SampleRate
	if n < 0 {
		return -int((-n + int64(time.Second)/2) / int64(time.Second))
	}
	return int((n + int64(time.Second)/2) / int64(time.Second))
}

const (
	// clockRise is how fast a Clock moves later when audio arrives after
	// its time, and clockFall how fast it moves earlier while audio
	// arrives before it, both as a fraction of the audio stamped. They
	// are small enough for an output to follow without being heard.
	clockRise = 0.002
	clockFall = 0.0005
	// clockLate is how far behind its time audio may arrive before the
	// Clock stops slewing and starts again from now: the source paused
	// or stalled. clockEarly is the same for audio arriving ahead of
	// its time, which is a source sending faster than it plays.
	clockLate  = 100 * time.Millisecond
	clockEarly = 500 * time.Millisecond
)

// Clock gives the buffers of one stream their times. It counts the frames
// that went by instead of looking at the clock for each buffer, so audio
// that arrives in bursts still gets evenly spaced times, and it leans
// towards the buffers that arrive latest, so that audio has nearly always
// arrived by the time it is stamped with. Every listener of the stream sees
// the same times, which is what lets several outputs play it together.
//
// A Clock is not safe for concurrent use.
type Clock struct {
	base   time.Time // when frame 0 counts as captured
	frames int64     // frames stamped since base
}

// Stamp returns the time of a buffer of samples that arrived at now, and
// counts it.
func (c *Clock) Stamp(now time.Time, samples int) time.Time {
	n := int64(samples / Channels)
	span := FramesDuration(n)
	arrived := now.Add(-FramesDuration(c.frames)) // where this buffer puts frame 0
	switch late := arrived.Sub(c.base); {
	case c.base.IsZero() || late > clockLate || late < -clockEarly:
		c.base, c.frames = now, 0
	case late > 0:
		c.base = c.base.Add(min(late, time.Duration(float64(span)*clockRise)+1))
	default:
		c.base = c.base.Add(-min(-late, time.Duration(float64(span)*clockFall)))
	}
	at := c.base.Add(FramesDuration(c.frames))
	c.frames += n
	return at
}
