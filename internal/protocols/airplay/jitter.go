package airplay

import (
	"time"
)

const (
	// DefaultJitterDelay is how long the receiver holds audio before
	// passing it on, so that packets Wi-Fi delivers late or out of order,
	// and packets it loses and the sender sends again, still go out in
	// order and on time.
	DefaultJitterDelay = 100 * time.Millisecond

	// jitterSlots bounds how far ahead of the next packet to release a
	// packet may be kept: about 8 s of AirPlay audio.
	jitterSlots = 1024
	// resendAfter is how long a missing packet waits before it is asked
	// for again, and maxAsks how many times it is asked for in all.
	resendAfter = 30 * time.Millisecond
	maxAsks     = 3
	// shrinkEvery is how often the buffer checks that it holds no more
	// than its delay: after a stall moved it later, audio that arrives on
	// time again lets it catch up.
	shrinkEvery = 2 * time.Second
	shrinkSlack = 20 * time.Millisecond
	// jumpAfter is how far off its time a packet in sequence may be
	// before the buffer starts its timing again from that packet: the
	// sender paused or skipped without a FLUSH.
	jumpAfter = time.Second
	// defaultStep is the frames in an AirPlay packet, until two packets
	// in a row show it.
	defaultStep = 352
)

// seqRange is a run of sequence numbers to ask the sender for again.
type seqRange struct {
	First uint16
	Count uint16
}

// jitterOut is what the buffer releases: a packet, or Silence frames of
// silence where packets were lost.
type jitterOut struct {
	Seq     uint16
	Data    []byte
	Silence int
}

type jitterSlot struct {
	seq     uint16
	full    bool
	data    []byte
	ts      uint32
	askedAt time.Time // when the sender was last asked for it
	asks    int       // set while the packet is missing
}

// jitterStats counts what a jitter buffer did.
type jitterStats struct {
	Recovered int // missing packets that arrived after all
	Lost      int // packets given up on and played as silence
	Late      int // packets that arrived after they were given up on, or twice
}

// jitterBuffer puts the audio packets of one stream back in order and
// releases each when it is due: delay after the time its RTP timestamp
// gives it, counted from the first packet. A missing packet is asked for
// again, and given up on when the packet after it is due.
//
// The time is passed in so tests can step it. A jitterBuffer is not safe
// for concurrent use.
type jitterBuffer struct {
	delay time.Duration
	rate  int

	slots   [jitterSlots]jitterSlot
	started bool
	next    uint16 // the next packet to release
	high    uint16 // the newest packet seen
	step    uint32 // frames per packet
	lastTs  uint32 // timestamp of the last packet released
	hadLast bool

	// due(ts) = base + (ts - tsBase) / rate
	base   time.Time
	tsBase uint32

	window   time.Time     // when the current shrink window began
	minSlack time.Duration // least time any packet waited in that window

	stats jitterStats
}

func newJitterBuffer(delay time.Duration, rate int) *jitterBuffer {
	if rate <= 0 {
		rate = 44100
	}
	return &jitterBuffer{delay: delay, rate: rate, step: defaultStep}
}

func (jb *jitterBuffer) slot(seq uint16) *jitterSlot { return &jb.slots[seq%jitterSlots] }

func (jb *jitterBuffer) due(ts uint32) time.Time {
	frames := int64(int32(ts - jb.tsBase))
	return jb.base.Add(time.Duration(frames * int64(time.Second) / int64(jb.rate)))
}

// anchor makes a packet with timestamp ts, arriving at now, due delay
// later.
func (jb *jitterBuffer) anchor(now time.Time, ts uint32) {
	jb.base, jb.tsBase = now.Add(jb.delay), ts
	jb.window, jb.minSlack = now, -1
}

// reset forgets every packet held, as after a FLUSH. The next packet
// starts the stream again.
func (jb *jitterBuffer) reset() {
	for i := range jb.slots {
		jb.slots[i] = jitterSlot{}
	}
	jb.started, jb.hadLast = false, false
}

// push adds a packet that arrived at now. It returns the packets to ask
// the sender for, when this one shows that some went missing.
func (jb *jitterBuffer) push(now time.Time, seq uint16, ts uint32, data []byte) []seqRange {
	if !jb.started {
		jb.started = true
		jb.next, jb.high = seq, seq
		jb.anchor(now, ts)
		jb.store(seq, ts, data)
		return nil
	}
	ahead := seq - jb.next
	if int16(ahead) < 0 {
		jb.stats.Late++ // already released or given up on
		return nil
	}
	if ahead >= jitterSlots {
		// Too far ahead to keep beside what is held: start again here.
		jb.reset()
		return jb.push(now, seq, ts, data)
	}
	s := jb.slot(seq)
	if s.full && s.seq == seq {
		jb.stats.Late++
		return nil
	}
	if s.seq == seq && s.asks > 0 {
		jb.stats.Recovered++
	}

	var asks []seqRange
	if d := int16(seq - jb.high); d > 0 {
		// A new packet, in sequence or past a gap.
		jb.follow(now, ts)
		if d > 1 {
			first := jb.high + 1
			for q := first; q != seq; q++ {
				*jb.slot(q) = jitterSlot{seq: q, askedAt: now, asks: 1}
			}
			asks = append(asks, seqRange{First: first, Count: uint16(d - 1)})
		}
		if p := jb.slot(seq - 1); d == 1 && p.full && p.seq == seq-1 {
			if step := ts - p.ts; step > 0 && step <= 4096 {
				jb.step = step
			}
		}
		jb.high = seq
	}
	jb.store(seq, ts, data)
	return asks
}

func (jb *jitterBuffer) store(seq uint16, ts uint32, data []byte) {
	*jb.slot(seq) = jitterSlot{seq: seq, full: true, data: data, ts: ts}
}

// follow keeps the buffer's timing on the sender's: a packet in sequence
// that arrives after it is due moves it and every later packet later, so
// it waits the full delay, and packets that all wait longer than the delay
// for a while let it catch up.
func (jb *jitterBuffer) follow(now time.Time, ts uint32) {
	slack := jb.due(ts).Sub(now)
	switch {
	case slack > jb.delay+jumpAfter || slack < -jumpAfter:
		jb.anchor(now, ts)
		return
	case slack < 0:
		// It came too late to be played on time, so whatever plays this
		// stream has run dry already: give it its full delay again, and
		// count the time held from here.
		jb.base = jb.base.Add(jb.delay - slack)
		jb.window, jb.minSlack = now, -1
		return
	}
	if jb.minSlack < 0 || slack < jb.minSlack {
		jb.minSlack = slack
	}
	if now.Sub(jb.window) >= shrinkEvery {
		if extra := jb.minSlack - jb.delay; extra > shrinkSlack {
			jb.base = jb.base.Add(-extra)
		}
		jb.window, jb.minSlack = now, -1
	}
}

// pop releases, in order, the packets that are due at now, with silence
// for the ones given up on. It returns the packets to ask the sender for
// again, and when to call pop next (zero when nothing is held).
func (jb *jitterBuffer) pop(now time.Time) (out []jitterOut, asks []seqRange, wake time.Time) {
	for jb.started && int16(jb.high-jb.next) >= 0 {
		s := jb.slot(jb.next)
		if s.full && s.seq == jb.next {
			due := jb.due(s.ts)
			if now.Before(due) {
				wake = due
				break
			}
			out = append(out, jitterOut{Seq: s.seq, Data: s.data})
			// Count from here on, so timestamps never get far apart.
			jb.base, jb.tsBase = due, s.ts
			jb.lastTs, jb.hadLast = s.ts, true
			*s = jitterSlot{}
			jb.next++
			continue
		}

		// The next packet is missing. The newest one is held, so some
		// packet after the gap is too.
		after := jb.next + 1
		for ; after != jb.high; after++ {
			if p := jb.slot(after); p.full && p.seq == after {
				break
			}
		}
		p := jb.slot(after)
		if giveUp := jb.due(p.ts); now.Before(giveUp) {
			wake = giveUp
			break
		}
		missing := int(after - jb.next)
		jb.stats.Lost += missing
		frames := missing * int(jb.step)
		if jb.hadLast {
			frames = int(int32(p.ts-jb.lastTs)) - int(jb.step)
		}
		frames = max(0, min(frames, jb.rate/2))
		out = append(out, jitterOut{Seq: jb.next, Silence: frames})
		for q := jb.next; q != after; q++ {
			*jb.slot(q) = jitterSlot{}
		}
		jb.next = after
	}
	if wake.IsZero() {
		return out, nil, wake
	}

	// Ask again for what is still missing, while there is time.
	soonest := func(t time.Time) {
		if t.Before(wake) {
			wake = t
		}
	}
	run := -1 // index in asks of the run q may extend
	for q := jb.next; q != jb.high; q++ {
		m := jb.slot(q)
		if m.seq != q || m.full || m.asks >= maxAsks {
			run = -1
			continue
		}
		if again := m.askedAt.Add(resendAfter); now.Before(again) {
			soonest(again)
			run = -1
			continue
		}
		m.askedAt, m.asks = now, m.asks+1
		if m.asks < maxAsks {
			soonest(now.Add(resendAfter))
		}
		if run >= 0 && asks[run].First+asks[run].Count == q {
			asks[run].Count++
		} else {
			asks = append(asks, seqRange{First: q, Count: 1})
			run = len(asks) - 1
		}
	}
	return out, asks, wake
}
