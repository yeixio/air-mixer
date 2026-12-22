package airplay

import (
	"fmt"
	"net"
	"net/textproto"
	"slices"
	"testing"
	"time"

	"github.com/yeixio/air-mixer/internal/audio"
)

var t0 = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

const testDelay = 100 * time.Millisecond

// at is the time a packet n packets into a stream of 352-frame packets
// would arrive on time.
func at(n int) time.Time {
	return t0.Add(time.Duration(n) * 352 * time.Second / 44100)
}

func released(out []jitterOut) []string {
	var s []string
	for _, o := range out {
		if o.Silence > 0 {
			s = append(s, fmt.Sprintf("silence %d", o.Silence))
		} else {
			s = append(s, fmt.Sprint(o.Seq))
		}
	}
	return s
}

func push(jb *jitterBuffer, now time.Time, seq uint16) []seqRange {
	return jb.push(now, seq, uint32(seq)*352, []byte{byte(seq)})
}

func TestJitterHoldsForItsDelay(t *testing.T) {
	jb := newJitterBuffer(testDelay, 44100)
	for n := range 3 {
		if asks := push(jb, at(n), uint16(n)); asks != nil {
			t.Fatalf("asked for %v with nothing missing", asks)
		}
	}
	out, _, wake := jb.pop(at(2))
	if len(out) != 0 || !wake.Equal(t0.Add(testDelay)) {
		t.Fatalf("before the delay: out %v, wake %v", released(out), wake.Sub(t0))
	}
	out, _, wake = jb.pop(at(1).Add(testDelay))
	if got := released(out); !slices.Equal(got, []string{"0", "1"}) {
		t.Fatalf("released %v, want [0 1]", got)
	}
	if !wake.Equal(at(2).Add(testDelay)) {
		t.Errorf("wake %v, want packet 2's time", wake.Sub(t0))
	}
}

func TestJitterReorders(t *testing.T) {
	jb := newJitterBuffer(testDelay, 44100)
	push(jb, at(0), 0)
	asks := push(jb, at(2), 2)
	if !slices.Equal(asks, []seqRange{{First: 1, Count: 1}}) {
		t.Fatalf("asks = %v, want packet 1", asks)
	}
	push(jb, at(2).Add(time.Millisecond), 1) // late, but in time
	out, _, _ := jb.pop(at(2).Add(testDelay))
	if got := released(out); !slices.Equal(got, []string{"0", "1", "2"}) {
		t.Fatalf("released %v, want [0 1 2]", got)
	}
	if jb.stats.Recovered != 1 || jb.stats.Lost != 0 {
		t.Errorf("stats %+v", jb.stats)
	}
	push(jb, at(3), 1) // after it was released
	if jb.stats.Late != 1 {
		t.Errorf("late = %d, want 1", jb.stats.Late)
	}
}

func TestJitterAsksAgainThenGivesUp(t *testing.T) {
	const delay = 300 * time.Millisecond
	ms := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Millisecond) }
	jb := newJitterBuffer(delay, 44100)
	push(jb, t0, 0)
	if asks := push(jb, ms(10), 4); !slices.Equal(asks, []seqRange{{First: 1, Count: 3}}) {
		t.Fatalf("asks = %v, want 1-3", asks)
	}
	push(jb, ms(10), 2) // one of the three comes back

	out, asks, wake := jb.pop(ms(20))
	if len(out) != 0 || asks != nil || !wake.Equal(ms(10).Add(resendAfter)) {
		t.Fatalf("released %v, asks %v, wake %v", released(out), asks, wake.Sub(t0))
	}
	_, asks, wake = jb.pop(wake)
	if want := []seqRange{{First: 1, Count: 1}, {First: 3, Count: 1}}; !slices.Equal(asks, want) {
		t.Errorf("asked again for %v, want %v", asks, want)
	}
	if _, asks, _ = jb.pop(wake); len(asks) != 2 {
		t.Errorf("third ask = %v", asks)
	}
	if _, asks, _ = jb.pop(ms(200)); asks != nil {
		t.Errorf("asked a fourth time: %v", asks)
	}

	// Packet 2 is due: 1 is given up on. Then 4 is due: 3 is.
	out, _, _ = jb.pop(at(4).Add(delay))
	want := []string{"0", "silence 352", "2", "silence 352", "4"}
	if got := released(out); !slices.Equal(got, want) {
		t.Fatalf("released %v, want %v", got, want)
	}
	if jb.stats.Lost != 2 || jb.stats.Recovered != 1 {
		t.Errorf("stats %+v", jb.stats)
	}
}

func TestJitterFollowsALateSender(t *testing.T) {
	jb := newJitterBuffer(testDelay, 44100)
	push(jb, at(0), 0)
	if out, _, _ := jb.pop(at(0).Add(testDelay)); len(out) != 1 {
		t.Fatalf("packet 0 not released on time")
	}
	stall := 300 * time.Millisecond
	push(jb, at(1).Add(stall), 1) // Wi-Fi held it back
	out, _, wake := jb.pop(at(1).Add(stall))
	if len(out) != 0 {
		t.Fatalf("released %v at once", released(out))
	}
	// Packet 1 now waits the full delay, and so does every later one.
	if want := at(1).Add(stall + testDelay); !wake.Equal(want) {
		t.Errorf("packet 1 due %v, want %v", wake.Sub(t0), want.Sub(t0))
	}

	// Once packets arrive on time again for a while, it catches up.
	n := 2
	for ; at(n).Sub(at(1).Add(stall)) <= shrinkEvery+10*time.Millisecond; n++ {
		push(jb, at(n), uint16(n))
		jb.pop(at(n))
	}
	if slack := jb.due(uint32(n-1) * 352).Sub(at(n - 1)); slack > testDelay+shrinkSlack {
		t.Errorf("still holding %v after %v on time", slack, shrinkEvery)
	}
}

func TestJitterStartsAgain(t *testing.T) {
	jb := newJitterBuffer(testDelay, 44100)
	push(jb, at(0), 0)
	push(jb, at(1), 1)
	jb.reset() // FLUSH
	push(jb, at(2), 500)
	out, _, _ := jb.pop(at(2).Add(testDelay))
	if got := released(out); !slices.Equal(got, []string{"500"}) {
		t.Fatalf("after reset released %v, want [500]", got)
	}

	// A jump in time without a FLUSH: the timing starts from the new
	// packet instead of holding it for minutes.
	jb.push(at(3), 501, 500*352+44100*120, []byte{1})
	if out, _, _ := jb.pop(at(3).Add(testDelay)); len(out) != 1 {
		t.Errorf("packet after a jump in time not released: %v", released(out))
	}

	// Sequence numbers wrap.
	jb = newJitterBuffer(testDelay, 44100)
	push(jb, at(0), 65535)
	jb.push(at(1), 0, 65536*352, []byte{0})
	if out, _, _ := jb.pop(at(1).Add(testDelay)); len(out) != 2 {
		t.Errorf("across the wrap released %v", released(out))
	}
}

// The receiver puts packets back in order and asks the sender's control
// port for a missing one, which the sender answers with a retransmission.
func TestServerReordersAndAsksForLostPackets(t *testing.T) {
	srv := startServer(t)
	c := dialRTSP(t, srv)
	control, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close()
	if resp := c.do("ANNOUNCE", nil, "v=0\r\na=rtpmap:96 L16/44100/2\r\n"); resp.StatusCode != 200 {
		t.Fatalf("ANNOUNCE = %d", resp.StatusCode)
	}
	h := textproto.MIMEHeader{}
	h.Set("Transport", fmt.Sprintf("RTP/AVP/UDP;unicast;mode=record;control_port=%d", udpPort(control)))
	resp := c.do("SETUP", h, "")
	tp := transportParams(resp.Header.Get("Transport"))
	if resp.StatusCode != 200 {
		t.Fatalf("SETUP = %d", resp.StatusCode)
	}
	c.do("RECORD", nil, "")

	udp, err := net.Dial("udp", "127.0.0.1:"+tp["server_port"])
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	packet := func(seq uint16) []byte {
		pkt := rtpHeader{PayloadType: ptAudio, Seq: seq, Timestamp: uint32(seq)}.append(nil)
		v := byte(seq) // left channel carries the sequence number
		return append(pkt, v, 0, 0, 0)
	}
	udp.Write(packet(20))
	udp.Write(packet(23))
	time.Sleep(20 * time.Millisecond)
	udp.Write(packet(21))

	// Packets 21 and 22 are asked for; 21 then turns up by itself.
	control.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 64)
	n, from, err := control.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("no retransmission request: %v", err)
	}
	if n != 8 || buf[1] != 0x80|ptRetransmitReq || buf[4] != 0 || buf[5] != 21 || buf[7] != 2 {
		t.Fatalf("request = % x, want packets 21-22", buf[:n])
	}
	if want := tp["control_port"]; fmt.Sprint(from.Port) != want {
		t.Errorf("asked from port %d, the control port is %s", from.Port, want)
	}
	answer := append([]byte{0x80, 0x80 | ptRetransmitAnswer, 0, 22}, packet(22)...)
	control.WriteToUDP(answer, from)

	for _, seq := range []byte{20, 21, 22, 23} {
		select {
		case p := <-srv.Audio():
			if want := audio.Int16ToFloat(int16(uint16(seq) << 8)); p.Samples[0] != want {
				t.Fatalf("got sample %v, want packet %d", p.Samples[0], seq)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("packet %d not delivered", seq)
		}
	}
}
