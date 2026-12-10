package audio

import (
	"fmt"
	"math"
)

// RemixChannels converts interleaved samples between channel counts. Mono is
// copied to every output channel; downmixing to mono averages all channels;
// other conversions keep the first channels and pad the rest with silence.
func RemixChannels(samples []float32, from, to int) ([]float32, error) {
	if from <= 0 || to <= 0 {
		return nil, fmt.Errorf("audio: invalid channel counts %d -> %d", from, to)
	}
	if len(samples)%from != 0 {
		return nil, fmt.Errorf("audio: %d samples is not a multiple of %d channels", len(samples), from)
	}
	if from == to {
		return samples, nil
	}
	frames := len(samples) / from
	out := make([]float32, frames*to)
	for i := range frames {
		in := samples[i*from : (i+1)*from]
		dst := out[i*to : (i+1)*to]
		switch {
		case from == 1:
			for c := range dst {
				dst[c] = in[0]
			}
		case to == 1:
			var sum float32
			for _, s := range in {
				sum += s
			}
			dst[0] = sum / float32(from)
		default:
			copy(dst, in)
		}
	}
	return out, nil
}

// Resampler converts interleaved audio between sample rates with a
// windowed-sinc filter: each output sample is a weighted sum of the input
// samples around it, which keeps high frequencies that straight-line
// interpolation dulls and, when the rate goes down, removes what the new
// rate can't hold instead of folding it back as noise.
//
// It keeps state between calls, so a stream processed in chunks comes out
// the same as in one piece, and it delays the audio by Delay input frames,
// a fraction of a millisecond. It is not safe for concurrent use.
type Resampler struct {
	from, to, channels int
	half               int       // input frames the filter reaches each way
	table              []float32 // (resamplerPhases+1) rows of 2*half weights
	buf                []float32 // input frames still needed, interleaved
	// The next output frame sits at frame idx + num/to of buf. Whole
	// numbers keep a long stream from drifting.
	idx, num int
}

const (
	// resamplerZeros is how many zero crossings of the sinc the filter
	// keeps on each side: more is sharper and slower.
	resamplerZeros = 16
	// resamplerRolloff puts the filter's edge a little under half the
	// lower rate, so its slope ends before aliasing starts.
	resamplerRolloff = 0.92
	// resamplerBeta shapes the Kaiser window: about 80 dB down outside
	// the passband.
	resamplerBeta = 8.0
	// resamplerPhases is how finely positions between two input frames
	// are tabulated; in between, the weights are interpolated.
	resamplerPhases = 512
)

// NewResampler returns a resampler from one rate to another.
func NewResampler(from, to, channels int) (*Resampler, error) {
	if from <= 0 || to <= 0 || channels <= 0 {
		return nil, fmt.Errorf("audio: invalid resampler parameters %d Hz -> %d Hz, %d channels", from, to, channels)
	}
	r := &Resampler{from: from, to: to, channels: channels}
	if from == to {
		return r, nil
	}
	// The filter's edge is a little under half the lower rate.
	r.half, r.table = sincTable(resamplerRolloff * math.Min(1, float64(to)/float64(from)))
	taps := 2 * r.half
	// Silence stands in for what came before the stream.
	r.buf = make([]float32, (taps-1)*channels)
	r.idx = r.half - 1
	return r, nil
}

// sincTable tabulates a Kaiser-windowed sinc low-pass filter whose edge is
// cutoff, as a fraction of the Nyquist frequency. It returns how many
// input frames the filter reaches each way and resamplerPhases+1 rows of
// twice that many weights: row p is for an output sitting p/resamplerPhases
// of the way from one input frame to the next, and the weight of the
// input frame just before it is at index half-1.
func sincTable(cutoff float64) (half int, table []float32) {
	half = int(math.Ceil(resamplerZeros / cutoff))
	taps := 2 * half
	table = make([]float32, (resamplerPhases+1)*taps)
	i0beta := bessel0(resamplerBeta)
	row := make([]float64, taps)
	for p := 0; p <= resamplerPhases; p++ {
		frac := float64(p) / resamplerPhases
		var sum float64
		for k := range taps {
			// d is how far the output sits from tap k, in input frames.
			d := frac + float64(half-1-k)
			w := 0.0
			if x := d / float64(half); x > -1 && x < 1 {
				w = bessel0(resamplerBeta*math.Sqrt(1-x*x)) / i0beta
			}
			row[k] = sinc(cutoff*d) * w
			sum += row[k]
		}
		for k, v := range row {
			table[p*taps+k] = float32(v / sum) // a steady level stays that level
		}
	}
	return half, table
}

// Delay returns how many input frames the resampler holds audio back by.
func (r *Resampler) Delay() int { return r.half }

func sinc(x float64) float64 {
	if x == 0 {
		return 1
	}
	return math.Sin(math.Pi*x) / (math.Pi * x)
}

// bessel0 is the modified Bessel function of the first kind, order zero,
// by its power series.
func bessel0(x float64) float64 {
	sum, term := 1.0, 1.0
	for k := 1.0; k < 60; k++ {
		term *= (x / (2 * k)) * (x / (2 * k))
		sum += term
		if term < 1e-12*sum {
			break
		}
	}
	return sum
}

// Process resamples one chunk of interleaved samples.
func (r *Resampler) Process(samples []float32) ([]float32, error) {
	if len(samples)%r.channels != 0 {
		return nil, fmt.Errorf("audio: %d samples is not a multiple of %d channels", len(samples), r.channels)
	}
	if r.from == r.to {
		return samples, nil
	}
	if len(samples) == 0 {
		return nil, nil
	}
	ch, taps := r.channels, 2*r.half
	r.buf = append(r.buf, samples...)
	frames := len(r.buf) / ch
	out := make([]float32, 0, (len(samples)/ch*r.to/r.from+2)*ch)
	for r.idx+r.half < frames {
		phase := float64(r.num) * resamplerPhases / float64(r.to)
		p := int(phase)
		mix := float32(phase - float64(p))
		w0 := r.table[p*taps : (p+1)*taps]
		w1 := r.table[(p+1)*taps : (p+2)*taps]
		in := r.buf[(r.idx-r.half+1)*ch:]
		for c := range ch {
			var v float32
			for k := range taps {
				v += in[k*ch+c] * (w0[k] + (w1[k]-w0[k])*mix)
			}
			out = append(out, v)
		}
		r.num += r.from
		r.idx += r.num / r.to
		r.num %= r.to
	}
	// Keep only the frames the next output still reaches back to.
	if drop := min(r.idx-r.half+1, frames); drop > 0 {
		r.buf = r.buf[:copy(r.buf, r.buf[drop*ch:])]
		r.idx -= drop
	}
	return out, nil
}

// Converter adapts a stream from one Format to another.
type Converter struct {
	from, to  Format
	resampler *Resampler
}

// NewConverter returns a converter from one format to another.
func NewConverter(from, to Format) (*Converter, error) {
	if !from.Valid() || !to.Valid() {
		return nil, fmt.Errorf("audio: invalid conversion %+v -> %+v", from, to)
	}
	c := &Converter{from: from, to: to}
	if from.SampleRate != to.SampleRate {
		var err error
		c.resampler, err = NewResampler(from.SampleRate, to.SampleRate, to.Channels)
		if err != nil {
			return nil, err
		}
	}
	return c, nil
}

// Process converts one chunk of samples.
func (c *Converter) Process(samples []float32) ([]float32, error) {
	out, err := RemixChannels(samples, c.from.Channels, c.to.Channels)
	if err != nil || c.resampler == nil {
		return out, err
	}
	return c.resampler.Process(out)
}
