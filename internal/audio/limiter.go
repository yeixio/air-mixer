package audio

// Limiter keeps a stream inside [-1, 1] without the harsh distortion of
// clipping. When a sample would go over, the limiter turns the whole stream
// down just enough at once, then lets the level come back over the release
// time. Audio that never goes over passes through untouched.
//
// The same gain applies to every sample, so the channels of an interleaved
// stream stay balanced.
type Limiter struct {
	gain    float32 // current gain, at most 1
	release float32 // share of the remaining reduction given back per sample
}

// NewLimiter returns a limiter whose gain recovers over about release
// samples (not frames). Zero or less recovers at once, which clips softly
// sample by sample.
func NewLimiter(release int) *Limiter {
	l := &Limiter{gain: 1, release: 1}
	if release > 1 {
		// After `release` samples about 95% of the reduction is given back.
		l.release = 3 / float32(release)
	}
	return l
}

// Active reports whether the limiter is still turning the stream down.
func (l *Limiter) Active() bool { return l.gain < 1 }

// Process limits buf in place.
func (l *Limiter) Process(buf []float32) {
	g := l.gain
	for i, s := range buf {
		a := s
		if a < 0 {
			a = -a
		}
		if a*g > 1 {
			g = 1 / a
		} else if g < 1 {
			g += (1 - g) * l.release
			if g > 0.999 { // inaudibly close, and float32 steps run out here
				g = 1
			}
			if a*g > 1 {
				g = 1 / a
			}
		}
		if g < 1 {
			buf[i] = Clamp(s * g)
		}
	}
	l.gain = g
}
