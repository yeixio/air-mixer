package airplay

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/textproto"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yeixio/air-mixer/internal/audio"
	"github.com/yeixio/air-mixer/internal/audio/alac"
	"github.com/yeixio/air-mixer/internal/protocols"
)

// ErrAirPlay2Required is returned when a device refuses classic AirPlay and
// expects an AirPlay 2 session with HomeKit pairing: add it as an airplay2
// output instead.
var ErrAirPlay2Required = fmt.Errorf("airplay: device requires AirPlay 2; add it as an AirPlay 2 output instead: %w", protocols.ErrUnsupportedDevice)

const (
	defaultPort    = 5000
	defaultPort2   = 7000 // AirPlay 2 receivers' RTSP port
	framesPerPkt   = 352  // samples per channel in each RTP packet
	defaultLatency = 2 * time.Second
	// handshakeTimeout bounds Connect when ctx has no deadline.
	handshakeTimeout = 10 * time.Second

	// prebuffer is how far ahead of the moment it is sent audio should
	// reach the sender, absorbing jitter in the source.
	prebuffer = 100 * time.Millisecond
	// maxCatchUp is how many packets are sent at once after a stall.
	maxCatchUp = 32
	// historySize is how many sent packets are kept for retransmission.
	historySize = 1024
	// defaultIdleTimeout is the silence after which the session is closed.
	defaultIdleTimeout = time.Minute
	// defaultKeepAlive is how often a classic session is checked.
	defaultKeepAlive = 10 * time.Second
	// requestTimeout bounds a request made while streaming.
	requestTimeout = 5 * time.Second
	// silent is the level below which a buffer counts as silence.
	silent float32 = 1.0 / 32768
)

// ClientOptions configures an AirPlay sender.
type ClientOptions struct {
	ID      string
	Name    string
	Address string // host or host:port of the receiver's RTSP service
	// Latency is the playback delay requested from the receiver. Defaults
	// to 2 seconds, like iTunes.
	Latency time.Duration
	// DisableEncryption sends audio in the clear. Receivers accept both.
	// It does not apply to AirPlay 2, which is always encrypted.
	DisableEncryption bool
	// AirPlay2 speaks AirPlay 2 instead of classic AirPlay: transient
	// HomeKit pairing, an encrypted control connection and realtime
	// audio, for HomePods, Apple TVs and other receivers that refuse
	// classic AirPlay. Experimental.
	AirPlay2 bool
	// Pairing is what pairing with the receiver by code left behind (see
	// StartPairing). With it an AirPlay 2 session opens with pair-verify
	// instead of transient pairing, which Apple TVs require.
	Pairing *Pairing
	// IdleTimeout is how long the output may be silent before its session
	// is closed, so the speaker can sleep and other senders can use it.
	// The session opens again when sound arrives. Defaults to a minute;
	// negative keeps the session open.
	IdleTimeout time.Duration
	// KeepAlive is how often a classic AirPlay session is checked.
	// Defaults to ten seconds. AirPlay 2 sessions send feedback instead.
	KeepAlive time.Duration
	Logger    *slog.Logger
}

// Client streams audio to an AirPlay (RAOP) receiver such as an AirPort
// Express, a shairport-sync speaker or most AirPlay-capable AV receivers.
type Client struct {
	opts ClientOptions
	log  *slog.Logger

	// sessMu serialises opening and closing the session with the receiver:
	// Connect, Disconnect, the release after a silence and the resume.
	sessMu    sync.Mutex
	watchStop chan struct{}

	mu        sync.Mutex
	connected bool // between Connect and Disconnect
	live      bool // a session is open; false while released for silence
	resuming  bool
	lost      atomic.Bool
	lastSound atomic.Int64  // UnixNano of the last buffer that held sound
	volume    atomic.Uint32 // float32 bits of the device volume, 0 to 1
	hasVolume atomic.Bool

	rtspMu  sync.Mutex // serialises requests on conn, and guards it
	conn    net.Conn
	rtsp    *bufio.Reader
	cseq    int
	uri     string
	session string
	headers textproto.MIMEHeader
	input   chan audio.Timed
	stop    chan struct{}
	wg      sync.WaitGroup
	udp     []*net.UDPConn
	events  net.Conn

	stream *stream
}

// NewClient returns an AirPlay sender. Call Connect before sending audio.
func NewClient(opts ClientOptions) *Client {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Latency <= 0 {
		opts.Latency = defaultLatency
	}
	if opts.IdleTimeout == 0 {
		opts.IdleTimeout = defaultIdleTimeout
	}
	if opts.KeepAlive <= 0 {
		opts.KeepAlive = defaultKeepAlive
	}
	component := "airplay-client"
	if opts.AirPlay2 {
		component = "airplay2-client"
	}
	return &Client{opts: opts, log: opts.Logger.With("component", component, "client", opts.ID)}
}

func (c *Client) ID() string   { return c.opts.ID }
func (c *Client) Name() string { return c.opts.Name }

// Latency is the playback delay the receiver is asked to keep, which
// AirPlay receivers hold to closely.
func (c *Client) Latency() time.Duration { return c.opts.Latency + prebuffer }

func (c *Client) Protocol() string {
	if c.opts.AirPlay2 {
		return "airplay2"
	}
	return "airplay"
}

// Connected reports whether a session is established.
func (c *Client) Connected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connected
}

// Connect performs the RTSP handshake and starts streaming. Until audio
// arrives the receiver is sent silence, and after IdleTimeout of silence
// the session is closed until sound comes back.
func (c *Client) Connect(ctx context.Context) error {
	c.sessMu.Lock()
	defer c.sessMu.Unlock()
	c.mu.Lock()
	connected := c.connected
	c.mu.Unlock()
	if connected {
		return nil
	}
	c.lost.Store(false)
	if err := c.open(ctx); err != nil {
		return err
	}
	c.watchStop = make(chan struct{})
	c.mu.Lock()
	c.connected = true
	c.mu.Unlock()
	go c.watch(c.watchStop)
	return nil
}

// open runs the handshake and starts the session's goroutines. sessMu is
// held.
func (c *Client) open(ctx context.Context) (err error) {
	addr := c.opts.Address
	if _, _, err := net.SplitHostPort(addr); err != nil {
		port := defaultPort
		if c.opts.AirPlay2 {
			port = defaultPort2
		}
		addr = net.JoinHostPort(addr, strconv.Itoa(port))
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("airplay: connect to %s: %w", addr, err)
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(handshakeTimeout)
	}
	conn.SetDeadline(deadline)
	c.rtspMu.Lock()
	c.conn, c.rtsp, c.cseq = conn, bufio.NewReader(conn), 0
	c.rtspMu.Unlock()
	defer func() {
		if err != nil {
			c.teardownLocked()
		}
	}()

	local := conn.LocalAddr().(*net.TCPAddr)
	remote := conn.RemoteAddr().(*net.TCPAddr)
	sessionID := randUint32()
	c.uri = fmt.Sprintf("rtsp://%s/%d", local.IP, sessionID)
	c.headers = textproto.MIMEHeader{}
	c.headers.Set("User-Agent", "AirMixer/1.0")
	c.headers.Set("Client-Instance", hex.EncodeToString(randBytes(8)))
	c.headers.Set("DACP-ID", hex.EncodeToString(randBytes(8)))
	c.headers.Set("Active-Remote", strconv.FormatUint(uint64(randUint32()), 10))

	if c.opts.AirPlay2 {
		return c.connectAirPlay2(local, remote, sessionID, addr)
	}
	if err := c.options(); err != nil {
		return err
	}

	enc, err := alac.NewEncoder(alac.DefaultConfig())
	if err != nil {
		return err
	}
	st := &stream{
		log:     c.log,
		enc:     enc,
		ssrc:    randUint32(),
		seq:     uint16(randUint32()),
		rtpTime: randUint32(),
		latency: uint32(c.opts.Latency.Seconds() * audio.SampleRate),
	}
	var rsaKey, iv string
	if !c.opts.DisableEncryption {
		key, ivb := randBytes(16), randBytes(16)
		if st.cipher, err = newAESCipher(key, ivb); err != nil {
			return err
		}
		if rsaKey, err = wrapAESKey(key); err != nil {
			return err
		}
		iv = encodeBase64(ivb)
	}
	sdp := announceSDP(sessionID, local.String(), remote.String(), enc.Config().Fmtp(), rsaKey, iv)
	h := textproto.MIMEHeader{}
	h.Set("Content-Type", "application/sdp")
	if err := c.expectOK(c.roundTrip("ANNOUNCE", h, sdp)); err != nil {
		return err
	}

	// Local control and timing ports, then SETUP to learn the receiver's.
	for range 2 {
		u, err := net.ListenUDP("udp", udpOn(local, 0))
		if err != nil {
			return fmt.Errorf("airplay: open UDP port: %w", err)
		}
		c.udp = append(c.udp, u)
	}
	st.control, st.timing = c.udp[0], c.udp[1]
	h = textproto.MIMEHeader{}
	h.Set("Transport", fmt.Sprintf("RTP/AVP/UDP;unicast;interleaved=0-1;mode=record;control_port=%d;timing_port=%d",
		udpPort(st.control), udpPort(st.timing)))
	resp, err := c.roundTrip("SETUP", h, nil)
	if err := c.expectOK(resp, err); err != nil {
		return err
	}
	c.session = resp.Header.Get("Session")
	tp := transportParams(resp.Header.Get("Transport"))
	serverPort, err := strconv.Atoi(tp["server_port"])
	if err != nil {
		return fmt.Errorf("airplay: SETUP response has no server_port: %q", resp.Header.Get("Transport"))
	}
	if cp, err := strconv.Atoi(tp["control_port"]); err == nil {
		st.remoteControl = udpOn(remote, cp)
	}
	st.audio, err = net.DialUDP("udp", udpOn(local, 0), udpOn(remote, serverPort))
	if err != nil {
		return fmt.Errorf("airplay: open audio socket: %w", err)
	}
	c.udp = append(c.udp, st.audio)

	h = textproto.MIMEHeader{}
	h.Set("Range", "npt=0-")
	h.Set("RTP-Info", fmt.Sprintf("seq=%d;rtptime=%d", st.seq, st.rtpTime))
	if err := c.expectOK(c.roundTrip("RECORD", h, nil)); err != nil {
		return err
	}

	conn.SetDeadline(time.Time{})
	c.start(st, func(stop <-chan struct{}) { c.keepAlive(stop, "OPTIONS", "*", c.opts.KeepAlive) })
	c.log.Info("connected to AirPlay receiver", "addr", addr, "encrypted", st.cipher != nil)
	return nil
}

// start runs the session's goroutines, lets Send queue audio and sets the
// receiver's volume. keepAlive runs until its channel closes.
func (c *Client) start(st *stream, keepAlive func(stop <-chan struct{})) {
	input := make(chan audio.Timed, 64)
	stop := make(chan struct{})
	c.stop, c.stream = stop, st
	c.wg.Add(3)
	go func() { defer c.wg.Done(); st.run(input, stop) }()
	go func() { defer c.wg.Done(); st.serveControl() }()
	if !st.timed {
		st.timed = true
		c.wg.Add(1)
		go func() { defer c.wg.Done(); st.serveTiming() }()
	}
	go func() { defer c.wg.Done(); keepAlive(stop) }()
	c.lastSound.Store(time.Now().UnixNano())
	c.mu.Lock()
	c.input, c.live = input, true
	c.mu.Unlock()
	if err := c.sendVolume(); err != nil {
		c.log.Debug("set volume", "err", err)
	}
}

// keepAlive sends a request every interval. Two failures in a row mark the
// connection lost, so the Manager reconnects: a speaker that was switched
// off or left the network is noticed and picked up again when it returns.
func (c *Client) keepAlive(stop <-chan struct{}, method, uri string, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	failures := 0
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		resp, err := c.requestWithin(requestTimeout, method, uri, nil, nil)
		if err == nil && resp.StatusCode == 200 {
			failures = 0
			continue
		}
		select {
		case <-stop:
			return
		default:
		}
		failures++
		c.log.Debug("keep-alive failed", "method", method, "err", err, "failures", failures)
		if failures >= 2 {
			c.log.Warn("AirPlay receiver stopped answering")
			c.lost.Store(true)
			return
		}
	}
}

// watch closes the session after IdleTimeout of silence.
func (c *Client) watch(stop <-chan struct{}) {
	idle := c.opts.IdleTimeout
	if idle < 0 {
		return
	}
	t := time.NewTicker(min(time.Second, max(idle/4, time.Millisecond)))
	defer t.Stop()
	quiet := func() bool { return time.Since(time.Unix(0, c.lastSound.Load())) > idle }
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		if !quiet() {
			continue
		}
		c.sessMu.Lock()
		select {
		case <-stop:
			c.sessMu.Unlock()
			return
		default:
		}
		c.mu.Lock()
		live := c.live
		c.mu.Unlock()
		if live && quiet() && !c.lost.Load() {
			c.log.Info("silent for a while, releasing the AirPlay receiver")
			c.closeSession()
		}
		c.sessMu.Unlock()
	}
}

// resume opens the session again after a release, in the background.
func (c *Client) resume() {
	c.mu.Lock()
	if c.resuming || c.live || !c.connected {
		c.mu.Unlock()
		return
	}
	c.resuming = true
	c.mu.Unlock()
	go func() {
		defer func() {
			c.mu.Lock()
			c.resuming = false
			c.mu.Unlock()
		}()
		c.sessMu.Lock()
		defer c.sessMu.Unlock()
		c.mu.Lock()
		ok := c.connected && !c.live
		c.mu.Unlock()
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), handshakeTimeout)
		defer cancel()
		if err := c.open(ctx); err != nil {
			// Let the Manager reconnect with its backoff.
			c.log.Warn("could not reopen the AirPlay session", "err", err)
			c.lost.Store(true)
		}
	}()
}

// SetVolume sets the receiver's own volume, 0 to 1, now if a session is
// open and whenever one opens.
func (c *Client) SetVolume(v float32) error {
	c.volume.Store(math.Float32bits(max(0, min(1, v))))
	c.hasVolume.Store(true)
	c.mu.Lock()
	live := c.live
	c.mu.Unlock()
	if !live {
		return nil
	}
	return c.sendVolume()
}

// sendVolume sends the stored volume, if one was set.
func (c *Client) sendVolume() error {
	if !c.hasVolume.Load() {
		return nil
	}
	h := textproto.MIMEHeader{}
	h.Set("Content-Type", "text/parameters")
	body := fmt.Sprintf("volume: %.6f\r\n", volumeDB(math.Float32frombits(c.volume.Load())))
	resp, err := c.requestWithin(requestTimeout, "SET_PARAMETER", c.uri, h, []byte(body))
	if err != nil {
		return err
	}
	if resp.StatusCode != 200 {
		return fmt.Errorf("airplay: receiver answered %d %s to a volume change", resp.StatusCode, resp.Reason)
	}
	return nil
}

// volumeDB converts a volume of 0 to 1 to AirPlay's scale: -30 dB to 0 dB,
// and -144 for mute. It is the inverse of what the volume slider on an
// iPhone sends.
func volumeDB(v float32) float64 {
	if v <= 0 {
		return -144
	}
	return -30 + 30*float64(min(1, v))
}

// options sends OPTIONS with an Apple-Challenge. Receivers that require
// AirPlay 2 pairing refuse it. The Apple-Response signature is not checked:
// it covers the receiver's MAC address, which a sender cannot know, and it
// only proves the receiver holds the widely published AirPort key anyway.
func (c *Client) options() error {
	challenge := randBytes(16)
	h := textproto.MIMEHeader{}
	h.Set("Apple-Challenge", encodeBase64(challenge))
	resp, err := c.roundTrip("OPTIONS", h, nil)
	if err != nil {
		return err
	}
	if resp.StatusCode == 403 || resp.StatusCode == 401 || resp.StatusCode == 470 {
		return ErrAirPlay2Required
	}
	return c.expectOK(resp, nil)
}

func (c *Client) roundTrip(method string, h textproto.MIMEHeader, body []byte) (*response, error) {
	return c.request(method, c.uri, h, body)
}

// request sends one RTSP request to uri and reads the answer.
func (c *Client) request(method, uri string, h textproto.MIMEHeader, body []byte) (*response, error) {
	c.rtspMu.Lock()
	defer c.rtspMu.Unlock()
	return c.requestLocked(method, uri, h, body)
}

// requestWithin is request with a deadline of its own, for requests made
// while streaming, when the connection has none.
func (c *Client) requestWithin(d time.Duration, method, uri string, h textproto.MIMEHeader, body []byte) (*response, error) {
	c.rtspMu.Lock()
	defer c.rtspMu.Unlock()
	if c.conn == nil {
		return nil, protocols.ErrNotConnected
	}
	c.conn.SetDeadline(time.Now().Add(d))
	defer c.conn.SetDeadline(time.Time{})
	return c.requestLocked(method, uri, h, body)
}

func (c *Client) requestLocked(method, uri string, h textproto.MIMEHeader, body []byte) (*response, error) {
	c.cseq++
	req := &request{Method: method, URI: uri, Header: textproto.MIMEHeader{}, Body: body}
	for k, v := range c.headers {
		req.Header[k] = v
	}
	for k, v := range h {
		req.Header[k] = v
	}
	req.Header.Set("CSeq", strconv.Itoa(c.cseq))
	if c.session != "" {
		req.Header.Set("Session", c.session)
	}
	if err := req.write(c.conn); err != nil {
		return nil, fmt.Errorf("airplay: %s: %w", method, err)
	}
	resp, err := readResponse(c.rtsp)
	if err != nil {
		return nil, fmt.Errorf("airplay: %s: %w", method, err)
	}
	if resp.StatusCode != 200 {
		c.log.Debug("RTSP error", "method", method, "status", resp.StatusCode)
	}
	return resp, nil
}

func (c *Client) expectOK(resp *response, err error) error {
	switch {
	case err != nil:
		return err
	case c.opts.AirPlay2 && resp.StatusCode != 200:
		return fmt.Errorf("airplay2: receiver answered %d %s", resp.StatusCode, resp.Reason)
	case resp.StatusCode == 403 || resp.StatusCode == 401:
		return ErrAirPlay2Required
	case resp.StatusCode != 200:
		return fmt.Errorf("airplay: receiver answered %d %s", resp.StatusCode, resp.Reason)
	}
	return nil
}

// Disconnect stops streaming and ends the session.
func (c *Client) Disconnect() error {
	c.sessMu.Lock()
	defer c.sessMu.Unlock()
	c.mu.Lock()
	connected := c.connected
	c.connected = false
	c.mu.Unlock()
	if !connected {
		return nil
	}
	close(c.watchStop)
	c.closeSession()
	c.log.Info("disconnected from AirPlay receiver")
	return nil
}

// closeSession ends the session with the receiver, if one is open. sessMu
// is held.
func (c *Client) closeSession() {
	c.mu.Lock()
	live := c.live
	c.live, c.input = false, nil
	c.mu.Unlock()
	if !live {
		return
	}
	close(c.stop)
	if _, err := c.requestWithin(2*time.Second, "TEARDOWN", c.uri, nil, nil); err != nil {
		c.log.Debug("TEARDOWN failed", "err", err)
	}
	c.teardownLocked()
	c.wg.Wait()
}

func (c *Client) teardownLocked() {
	c.rtspMu.Lock()
	if c.conn != nil {
		c.conn.Close()
	}
	c.session = ""
	c.rtspMu.Unlock()
	if c.events != nil {
		c.events.Close()
		c.events = nil
	}
	for _, u := range c.udp {
		u.Close()
	}
	c.udp = nil
}

// Send queues audio in the internal format.
func (c *Client) Send(p protocols.Packet) error {
	if p.Format != audio.Internal {
		return fmt.Errorf("airplay: expected %+v audio, got %+v", audio.Internal, p.Format)
	}
	c.mu.Lock()
	connected, live, input := c.connected, c.live, c.input
	c.mu.Unlock()
	if !connected {
		return protocols.ErrNotConnected
	}
	if c.lost.Load() {
		return protocols.ErrConnectionLost
	}
	sound := false
	for _, v := range p.Samples {
		if v > silent || v < -silent {
			sound = true
			break
		}
	}
	if sound {
		c.lastSound.Store(time.Now().UnixNano())
	}
	if !live {
		// Released after a silence: open the session again when there is
		// something to play. Audio is dropped until it is open.
		if sound {
			c.resume()
		}
		return nil
	}
	select {
	case input <- audio.Timed{Samples: p.Samples, At: p.PlayAt}:
		return nil
	default:
		return protocols.ErrBufferFull
	}
}

// stream paces audio to the receiver in real time.
type stream struct {
	log    *slog.Logger
	enc    *alac.Encoder
	cipher *aesCipher
	// chacha encrypts AirPlay 2 audio, with nonce a packet counter.
	chacha  aead
	nonce   uint64
	ssrc    uint32
	seq     uint16
	rtpTime uint32
	latency uint32

	audio, control, timing *net.UDPConn
	// timed is set once serveTiming runs.
	timed         bool
	remoteControl *net.UDPAddr

	historyMu sync.Mutex
	history   [historySize][]byte
}

// run sends a packet for every slot of real time. What goes in a packet is
// the audio due to be heard one latency after its slot, which is when the
// receiver plays it: the sync packets tell it so.
func (s *stream) run(input <-chan audio.Timed, stop <-chan struct{}) {
	const (
		frameLen   = framesPerPkt * audio.Channels
		pktPerSync = audio.SampleRate / framesPerPkt // about one per second
	)
	latency := audio.FramesDuration(int64(s.latency))
	var (
		// play holds audio until its slot, and plays a touch faster or
		// slower when the source's clock and this machine's differ.
		play = audio.NewPlayout(0, 0).FollowDevice().SetLatency(latency)
		// clock times audio that comes without a time: as soon as the
		// receiver can play it.
		clock  audio.Clock
		start  = time.Now()
		sent   int
		resync bool
		ticker = time.NewTicker(5 * time.Millisecond)
		frame  = make([]float32, frameLen)
	)
	defer ticker.Stop()

	enqueue := func(buf audio.Timed) {
		at := buf.At
		if at.IsZero() {
			at = clock.Stamp(time.Now(), len(buf.Samples)).Add(latency + prebuffer)
		}
		play.PushAt(buf.Samples, at) // when full, the audio is dropped
	}
	for {
		select {
		case <-stop:
			return
		case buf := <-input:
			enqueue(buf)
			continue
		case <-ticker.C:
		}
		// Take everything already waiting, so a tick never finds the queue
		// short while audio sits in the channel.
	drain:
		for {
			select {
			case buf := <-input:
				enqueue(buf)
			default:
				break drain
			}
		}

		due := int(time.Since(start).Seconds() * audio.SampleRate / framesPerPkt)
		if behind := due - sent; behind > maxCatchUp {
			// Stalled (for example the machine slept). Skip the gap rather
			// than bursting audio, and tell the receiver where playback
			// is now.
			sent = due - maxCatchUp
			resync = true
		}
		for ; sent < due; sent++ {
			slot := start.Add(audio.FramesDuration(int64(sent) * framesPerPkt))
			play.FillAt(frame, slot)
			if sent%pktPerSync == 0 || resync {
				s.sendSync(sent == 0, slot)
				resync = false
			}
			if err := s.sendFrame(frame, sent == 0); err != nil {
				s.log.Debug("send audio", "err", err)
			}
		}
	}
}

func (s *stream) sendFrame(samples []float32, first bool) error {
	pcm := make([]int16, len(samples))
	for i, v := range samples {
		pcm[i] = audio.FloatToInt16(v)
	}
	payload, err := s.enc.Encode(pcm)
	if err != nil {
		return err
	}
	if s.cipher != nil {
		s.cipher.encrypt(payload, payload)
	}
	pkt := rtpHeader{Marker: first, PayloadType: ptAudio, Seq: s.seq, Timestamp: s.rtpTime, SSRC: s.ssrc}.append(make([]byte, 0, rtpHeaderLen+len(payload)+24))
	if s.chacha != nil {
		pkt = sealAudio(s.chacha, pkt, payload, s.nonce)
		s.nonce++
	} else {
		pkt = append(pkt, payload...)
	}

	s.historyMu.Lock()
	s.history[s.seq%historySize] = pkt
	s.historyMu.Unlock()

	s.seq++
	s.rtpTime += framesPerPkt
	_, err = s.audio.Write(pkt)
	return err
}

// sendSync tells the receiver which RTP timestamp is playing now, so it can
// schedule playback latency samples later. slot is when the next packet
// belongs; the sync packet usually leaves a little after that, and says so,
// which keeps the receiver's timing free of this loop's jitter.
func (s *stream) sendSync(first bool, slot time.Time) {
	if s.remoteControl == nil {
		return
	}
	b := make([]byte, 20)
	b[0] = 0x80
	if first {
		b[0] = 0x90
	}
	b[1] = 0x80 | ptSync
	binary.BigEndian.PutUint16(b[2:4], 7)
	now := time.Now()
	playing := s.rtpTime + uint32(int32(audio.Frames(now.Sub(slot)))) - s.latency
	binary.BigEndian.PutUint32(b[4:8], playing)
	binary.BigEndian.PutUint64(b[8:16], ntpTime(now))
	binary.BigEndian.PutUint32(b[16:20], s.rtpTime)
	if _, err := s.control.WriteToUDP(b, s.remoteControl); err != nil {
		s.log.Debug("send sync", "err", err)
	}
}

// serveControl answers retransmission requests from the receiver.
func (s *stream) serveControl() {
	buf := make([]byte, 64)
	for {
		n, from, err := s.control.ReadFromUDP(buf)
		if err != nil {
			return
		}
		if n < 8 || buf[1]&0x7f != ptRetransmitReq {
			continue
		}
		first := binary.BigEndian.Uint16(buf[4:6])
		count := binary.BigEndian.Uint16(buf[6:8])
		for i := range min(count, historySize) {
			seq := first + i
			s.historyMu.Lock()
			pkt := s.history[seq%historySize]
			s.historyMu.Unlock()
			if len(pkt) < rtpHeaderLen || binary.BigEndian.Uint16(pkt[2:4]) != seq {
				continue
			}
			out := append([]byte{0x80, 0x80 | ptRetransmitAnswer, byte(seq >> 8), byte(seq)}, pkt...)
			s.control.WriteToUDP(out, from)
		}
	}
}

// serveTiming answers NTP-style timing requests from the receiver.
func (s *stream) serveTiming() {
	buf := make([]byte, 64)
	for {
		n, from, err := s.timing.ReadFromUDP(buf)
		if err != nil {
			return
		}
		received := ntpTime(time.Now())
		if n < 32 || buf[1]&0x7f != ptTimingRequest {
			continue
		}
		resp := make([]byte, 32)
		resp[0], resp[1] = 0x80, 0x80|ptTimingResponse
		binary.BigEndian.PutUint16(resp[2:4], 7)
		copy(resp[8:16], buf[24:32]) // the request's send time
		binary.BigEndian.PutUint64(resp[16:24], received)
		binary.BigEndian.PutUint64(resp[24:32], ntpTime(time.Now()))
		s.timing.WriteToUDP(resp, from)
	}
}

// udpOn returns the UDP address on the same host as a TCP address. It
// keeps the zone: a link-local IPv6 address, which is what an iPhone
// connects from and to, is only usable together with its interface.
func udpOn(a *net.TCPAddr, port int) *net.UDPAddr {
	return &net.UDPAddr{IP: a.IP, Port: port, Zone: a.Zone}
}

func udpPort(c *net.UDPConn) int { return c.LocalAddr().(*net.UDPAddr).Port }

func randBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func randUint32() uint32 { return binary.BigEndian.Uint32(randBytes(4)) }
