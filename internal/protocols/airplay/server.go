package airplay

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/libp2p/zeroconf/v2"

	"github.com/yeixio/air-mixer/internal/audio"
	"github.com/yeixio/air-mixer/internal/audio/alac"
	"github.com/yeixio/air-mixer/internal/protocols"
)

// ServerOptions configures an AirPlay receiver.
type ServerOptions struct {
	ID   string
	Name string // shown to senders
	// Address is the RTSP listen address, for example ":49152".
	Address string
	// LastPort, if above Address's port, lets the receiver take the next
	// free port up to it when that one is taken, so receivers without a
	// port of their own share a predictable range.
	LastPort int
	// Interface is the network interface to advertise on, or "auto".
	Interface string
	// DisableAdvertising turns off mDNS; senders must be pointed at the
	// address directly. Used in tests.
	DisableAdvertising bool
	// JitterDelay is how long received audio is held so that packets
	// that arrive out of order, or are sent again after being lost, still
	// play in order. Zero means DefaultJitterDelay.
	JitterDelay time.Duration
	Logger      *slog.Logger
}

// Server is an AirPlay (RAOP) receiver. Senders such as iPhones and Macs see
// it as an AirPlay speaker; the audio they play is decoded and delivered on
// Audio().
//
// Only one sender streams at a time: a new session takes over from the
// previous one, as on a real AirPlay speaker.
type Server struct {
	opts  ServerOptions
	log   *slog.Logger
	audio chan protocols.Packet

	mu       sync.Mutex
	listener net.Listener
	mdns     *zeroconf.Server
	// mac is the hardware address this receiver advertises and signs
	// Apple-Responses with, set before the first connection is accepted.
	mac      net.HardwareAddr
	active   *session
	sessions map[*session]struct{}
	stopped  bool
	wg       sync.WaitGroup
}

// NewServer returns an AirPlay receiver. Call Start to begin listening.
func NewServer(opts ServerOptions) *Server {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.JitterDelay <= 0 {
		opts.JitterDelay = DefaultJitterDelay
	}
	return &Server{
		opts:     opts,
		log:      opts.Logger.With("component", "airplay-server", "server", opts.ID),
		audio:    make(chan protocols.Packet, 256),
		sessions: make(map[*session]struct{}),
	}
}

func (s *Server) ID() string                     { return s.opts.ID }
func (s *Server) Name() string                   { return s.opts.Name }
func (s *Server) Protocol() string               { return "airplay" }
func (s *Server) Audio() <-chan protocols.Packet { return s.audio }

// Addr returns the RTSP listen address once started.
func (s *Server) Addr() net.Addr {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener == nil {
		return nil
	}
	return s.listener.Addr()
}

// Start listens for RTSP connections and advertises the receiver.
func (s *Server) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener != nil || s.stopped {
		return errors.New("airplay: server already started")
	}
	ln, err := s.listen(ctx)
	if err != nil {
		return fmt.Errorf("airplay: listen: %w", err)
	}
	if !s.opts.DisableAdvertising {
		s.mdns, err = s.advertise(ln.Addr().(*net.TCPAddr).Port)
		if err != nil {
			ln.Close()
			return err
		}
	}
	s.listener = ln
	s.wg.Add(1)
	go s.accept(ln)
	s.log.Info("AirPlay receiver listening", "name", s.opts.Name, "addr", ln.Addr())
	return nil
}

func (s *Server) listen(ctx context.Context) (net.Listener, error) {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", s.opts.Address)
	if err == nil || s.opts.LastPort == 0 || !errors.Is(err, syscall.EADDRINUSE) {
		return ln, err
	}
	host, p, serr := net.SplitHostPort(s.opts.Address)
	port, perr := strconv.Atoi(p)
	if serr != nil || perr != nil || port == 0 {
		return nil, err
	}
	for next := port + 1; next <= s.opts.LastPort; next++ {
		ln, lerr := lc.Listen(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(next)))
		if lerr == nil {
			return ln, nil
		}
		if !errors.Is(lerr, syscall.EADDRINUSE) {
			return nil, lerr
		}
	}
	return nil, fmt.Errorf("every port from %d to %d is in use: %w", port, s.opts.LastPort, err)
}

// txtRecord is what shairport-sync advertises for a classic AirPlay (RAOP)
// receiver: ALAC or PCM, optional RSA-wrapped AES, 44.1 kHz 16-bit stereo.
var txtRecord = []string{
	"txtvers=1", "ch=2", "cn=0,1", "et=0,1", "sv=false", "da=true",
	"sr=44100", "ss=16", "pw=false", "vn=65537", "tp=UDP", "vs=130.14",
	"am=AirMixer", "sm=false", "ek=1",
	// Metadata the sender may send: text, artwork and progress.
	"md=0,1,2",
}

func (s *Server) advertise(port int) (*zeroconf.Server, error) {
	iface, err := resolveInterface(s.opts.Interface)
	if err != nil {
		return nil, err
	}
	// RAOP instance names are "<MAC>@<name>". Senders treat receivers with
	// the same MAC as one device and show only one of them, so each
	// receiver gets an address of its own.
	key := s.opts.ID
	if key == "" {
		key = s.opts.Name
	}
	s.mac = receiverMAC(iface.HardwareAddr, key)
	mac := strings.ToUpper(hex.EncodeToString(s.mac))
	srv, err := zeroconf.Register(mac+"@"+s.opts.Name, "_raop._tcp", "local.", port, txtRecord, []net.Interface{*iface})
	if err != nil {
		return nil, fmt.Errorf("airplay: mDNS advertisement on %s: %w", iface.Name, err)
	}
	s.log.Info("advertising AirPlay receiver", "interface", iface.Name)
	return srv, nil
}

// Stop closes the listener and every session and withdraws the mDNS
// advertisement.
func (s *Server) Stop() error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil
	}
	s.stopped = true
	if s.mdns != nil {
		s.mdns.Shutdown()
	}
	if s.listener != nil {
		s.listener.Close()
	}
	for ss := range s.sessions {
		ss.close()
	}
	s.mu.Unlock()
	s.wg.Wait()
	s.log.Info("AirPlay receiver stopped")
	return nil
}

func (s *Server) accept(ln net.Listener) {
	defer s.wg.Done()
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		ss := &session{srv: s, conn: conn, log: s.log.With("peer", conn.RemoteAddr().String())}
		ss.gain.Store(math.Float32bits(1))
		s.mu.Lock()
		if s.stopped {
			s.mu.Unlock()
			conn.Close()
			return
		}
		s.sessions[ss] = struct{}{}
		s.wg.Add(1)
		s.mu.Unlock()
		go func() {
			defer s.wg.Done()
			ss.serve()
			s.mu.Lock()
			delete(s.sessions, ss)
			if s.active == ss {
				s.active = nil
			}
			s.mu.Unlock()
		}()
	}
}

// activate makes ss the session whose audio is delivered, ending any other.
func (s *Server) activate(ss *session) {
	s.mu.Lock()
	prev := s.active
	s.active = ss
	s.mu.Unlock()
	if prev != nil && prev != ss {
		prev.log.Info("session preempted by a new sender")
		prev.close()
	}
}

func (s *Server) deliver(ss *session, samples []float32, format audio.Format) {
	s.mu.Lock()
	active := s.active == ss
	s.mu.Unlock()
	if !active {
		return
	}
	select {
	case s.audio <- protocols.Packet{Samples: samples, Format: format}:
	default:
		ss.log.Debug("audio buffer full, dropping packet")
	}
}

// session is one RTSP connection from a sender.
type session struct {
	srv  *Server
	conn net.Conn
	log  *slog.Logger

	gain  atomic.Uint32 // float32 bits, from SET_PARAMETER volume
	db    atomic.Uint64 // float64 bits, the volume the sender last set
	heard atomic.Bool   // set by the first audio packet

	mu        sync.Mutex
	format    audio.Format
	decode    func([]byte) ([]float32, error)
	cipher    *aesCipher
	udp       []*net.UDPConn
	jitter    *jitterBuffer        // audio of the current SETUP, in order
	kick      chan struct{}        // wakes the playout of jitter
	stop      chan struct{}        // closed with udp
	control   *net.UDPConn         // where retransmissions are asked for from
	sender    *net.UDPAddr         // the sender's control port, nil if unknown
	asked     uint16               // sequence number of retransmission requests
	playing   protocols.NowPlaying // from SET_PARAMETER
	closeOnce sync.Once
}

func (ss *session) close() {
	ss.closeOnce.Do(func() {
		ss.conn.Close()
		ss.closeUDP()
	})
}

func (ss *session) closeUDP() {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	for _, c := range ss.udp {
		c.Close()
	}
	ss.udp = nil
	if ss.stop != nil {
		close(ss.stop)
		ss.stop = nil
	}
}

// jitterStats returns what the jitter buffer of the current SETUP did.
func (ss *session) jitterStats() jitterStats {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if ss.jitter == nil {
		return jitterStats{}
	}
	return ss.jitter.stats
}

func (ss *session) serve() {
	defer ss.close()
	r := bufio.NewReader(ss.conn)
	last := "none"
	for {
		req, err := readRequest(r)
		if err != nil {
			// Says where a sender gave up, which nothing else does.
			st := ss.jitterStats()
			ss.log.Info("sender left", "after", last, "err", err,
				"recovered", st.Recovered, "lost", st.Lost, "late", st.Late)
			return
		}
		resp := ss.handle(req)
		last = fmt.Sprintf("%s %d", req.Method, resp.StatusCode)
		resp.Header.Set("CSeq", req.Header.Get("CSeq"))
		resp.Header.Set("Server", "AirMixer/1.0")
		if ch := req.Header.Get("Apple-Challenge"); ch != "" {
			local := ss.conn.LocalAddr().(*net.TCPAddr).IP
			mac := ss.srv.mac
			if mac == nil {
				mac = hardwareAddrFor(local)
			}
			if ar, err := appleResponse(ch, local, mac); err == nil {
				resp.Header.Set("Apple-Response", ar)
			} else {
				ss.log.Warn("cannot answer Apple-Challenge", "err", err)
			}
		}
		if err := resp.write(ss.conn); err != nil {
			return
		}
		if req.Method == "TEARDOWN" {
			return
		}
	}
}

func (ss *session) handle(req *request) *response {
	ss.log.Debug("RTSP request", "method", req.Method, "uri", req.URI)
	switch req.Method {
	case "OPTIONS":
		resp := newResponse(200)
		resp.Header.Set("Public", "ANNOUNCE, SETUP, RECORD, PAUSE, FLUSH, TEARDOWN, OPTIONS, GET_PARAMETER, SET_PARAMETER")
		return resp
	case "ANNOUNCE":
		if err := ss.announce(req.Body); err != nil {
			ss.log.Warn("rejecting stream", "err", err)
			return newResponse(415)
		}
		return newResponse(200)
	case "SETUP":
		return ss.setup(req)
	case "RECORD":
		ss.srv.activate(ss)
		ss.log.Info("sender started the stream")
		resp := newResponse(200)
		resp.Header.Set("Audio-Latency", "11025")
		return resp
	case "FLUSH":
		ss.mu.Lock()
		if ss.jitter != nil {
			ss.jitter.reset()
		}
		ss.mu.Unlock()
		return newResponse(200)
	case "SET_PARAMETER":
		ss.setParameter(req)
		return newResponse(200)
	case "GET_PARAMETER":
		return ss.getParameter(req)
	case "PAUSE", "TEARDOWN":
		return newResponse(200)
	}
	return newResponse(501)
}

// announce configures the codec and encryption from the sender's SDP.
func (ss *session) announce(body []byte) error {
	attrs := sdpAttributes(body)
	codec := strings.Fields(attrs["rtpmap"])
	if len(codec) < 2 {
		return errors.New("SDP has no rtpmap")
	}

	var (
		decode func([]byte) ([]float32, error)
		format audio.Format
	)
	switch {
	case codec[1] == "AppleLossless":
		cfg, err := alac.ParseFmtp(attrs["fmtp"])
		if err != nil {
			return err
		}
		dec, err := alac.NewDecoder(cfg)
		if err != nil {
			return err
		}
		decode = dec.DecodeFloat
		format = audio.Format{SampleRate: int(cfg.SampleRate), Channels: int(cfg.NumChannels)}
	case strings.HasPrefix(codec[1], "L16/"):
		// L16/<rate>/<channels>, big-endian signed 16-bit PCM.
		parts := strings.Split(codec[1], "/")
		rate, channels := 44100, 2
		if len(parts) > 1 {
			rate, _ = strconv.Atoi(parts[1])
		}
		if len(parts) > 2 {
			channels, _ = strconv.Atoi(parts[2])
		}
		format = audio.Format{SampleRate: rate, Channels: channels}
		decode = decodeL16
	default:
		return fmt.Errorf("unsupported codec %q", codec[1])
	}
	if !format.Valid() {
		return fmt.Errorf("invalid audio format %+v", format)
	}

	var c *aesCipher
	if k := attrs["rsaaeskey"]; k != "" {
		key, err := unwrapAESKey(k)
		if err != nil {
			return err
		}
		iv, err := decodeBase64(attrs["aesiv"])
		if err != nil {
			return fmt.Errorf("decode aesiv: %w", err)
		}
		if c, err = newAESCipher(key, iv); err != nil {
			return err
		}
	}

	ss.mu.Lock()
	ss.decode, ss.format, ss.cipher = decode, format, c
	ss.mu.Unlock()
	ss.log.Info("sender announced stream", "codec", codec[1], "encrypted", c != nil)
	return nil
}

func decodeL16(b []byte) ([]float32, error) {
	if len(b)%2 != 0 {
		return nil, errors.New("odd-length L16 payload")
	}
	out := make([]float32, len(b)/2)
	for i := range out {
		out[i] = audio.Int16ToFloat(int16(binary.BigEndian.Uint16(b[2*i:])))
	}
	return out, nil
}

// setup opens the UDP ports for audio, control and timing.
func (ss *session) setup(req *request) *response {
	ss.mu.Lock()
	ready := ss.decode != nil
	ss.mu.Unlock()
	if !ready {
		return newResponse(455) // SETUP before ANNOUNCE
	}
	ss.closeUDP()
	host := ss.conn.LocalAddr().(*net.TCPAddr)
	var conns []*net.UDPConn
	for range 3 {
		c, err := net.ListenUDP("udp", udpOn(host, 0))
		if err != nil {
			for _, c := range conns {
				c.Close()
			}
			ss.log.Error("open UDP port", "err", err)
			return newResponse(500)
		}
		conns = append(conns, c)
	}
	audioConn, controlConn, timingConn := conns[0], conns[1], conns[2]
	remote := ss.conn.RemoteAddr().(*net.TCPAddr)
	tp := transportParams(req.Header.Get("Transport"))
	var sender *net.UDPAddr
	if p, err := strconv.Atoi(tp["control_port"]); err == nil && p > 0 {
		sender = udpOn(remote, p)
	}

	ss.mu.Lock()
	ss.udp = conns
	jb := newJitterBuffer(ss.srv.opts.JitterDelay, ss.format.SampleRate)
	kick, stop := make(chan struct{}, 1), make(chan struct{})
	ss.jitter, ss.kick, ss.stop = jb, kick, stop
	ss.control, ss.sender = controlConn, sender
	ss.mu.Unlock()

	go ss.playout(jb, kick, stop)
	go ss.readAudio(audioConn, false)
	go ss.readAudio(controlConn, true)
	go drain(timingConn)
	// A sender tells where it answers timing requests. iOS waits to be
	// asked before it plays, as an AirPort Express asks it.
	if p, err := strconv.Atoi(tp["timing_port"]); err == nil && p > 0 {
		go askTiming(timingConn, udpOn(remote, p))
	}
	ss.log.Info("sender set up the stream", "transport", req.Header.Get("Transport"))

	port := func(c *net.UDPConn) int { return c.LocalAddr().(*net.UDPAddr).Port }
	resp := newResponse(200)
	resp.Header.Set("Transport", fmt.Sprintf("RTP/AVP/UDP;unicast;mode=record;server_port=%d;control_port=%d;timing_port=%d",
		port(audioConn), port(controlConn), port(timingConn)))
	resp.Header.Set("Session", "1")
	resp.Header.Set("Audio-Jack-Status", "connected; type=analog")
	return resp
}

// NowPlaying returns the track the sender of the active session says it is
// playing.
func (s *Server) NowPlaying() protocols.NowPlaying {
	s.mu.Lock()
	ss := s.active
	s.mu.Unlock()
	if ss == nil {
		return protocols.NowPlaying{}
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return ss.playing
}

// maxArtwork bounds the cover a sender can leave in memory.
const maxArtwork = 4 << 20

// setParameter handles volume changes, track metadata and artwork.
// Progress is accepted and ignored.
func (ss *session) setParameter(req *request) {
	ct, _, _ := strings.Cut(strings.ToLower(req.Header.Get("Content-Type")), ";")
	switch ct = strings.TrimSpace(ct); {
	case ct == "application/x-dmap-tagged":
		tags := dmapStrings(req.Body)
		ss.mu.Lock()
		// A new track's text arrives before its cover; keep the old cover
		// only while the album is the same.
		if tags["asal"] != ss.playing.Album {
			ss.playing.Image, ss.playing.ImageType = nil, ""
		}
		ss.playing.Title, ss.playing.Artist, ss.playing.Album = tags["minm"], tags["asar"], tags["asal"]
		ss.mu.Unlock()
		return
	case ct == "image/none":
		ss.mu.Lock()
		ss.playing.Image, ss.playing.ImageType = nil, ""
		ss.mu.Unlock()
		return
	case strings.HasPrefix(ct, "image/"):
		if len(req.Body) == 0 || len(req.Body) > maxArtwork {
			return
		}
		ss.mu.Lock()
		ss.playing.Image, ss.playing.ImageType = req.Body, ct
		ss.mu.Unlock()
		return
	case !strings.HasPrefix(ct, "text/parameters"):
		return
	}
	for _, line := range strings.Split(string(req.Body), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok || strings.TrimSpace(k) != "volume" {
			continue
		}
		db, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			continue
		}
		ss.gain.Store(math.Float32bits(volumeGain(db)))
		ss.db.Store(math.Float64bits(db))
		ss.log.Debug("volume changed", "db", db)
	}
}

// getParameter answers a sender asking for the volume, which iOS does
// between SETUP and RECORD: an answer without it makes the iPhone hang up
// and say "Unable to Connect". Until a sender sets one, the volume is full
// (0 dB).
func (ss *session) getParameter(req *request) *response {
	ss.log.Info("sender asked for", "parameters", strings.TrimSpace(string(req.Body)))
	resp := newResponse(200)
	for _, line := range strings.Split(string(req.Body), "\n") {
		if strings.TrimSpace(line) != "volume" {
			continue
		}
		resp.Header.Set("Content-Type", "text/parameters")
		resp.Body = []byte(fmt.Sprintf("volume: %.6f\r\n", math.Float64frombits(ss.db.Load())))
		break
	}
	return resp
}

// dmapStrings returns the text items of a DMAP block, by their four-letter
// code: "minm" the title, "asar" the artist, "asal" the album. Containers
// are looked into.
func dmapStrings(b []byte) map[string]string {
	out := map[string]string{}
	var walk func(b []byte, depth int)
	walk = func(b []byte, depth int) {
		for len(b) >= 8 {
			code := string(b[:4])
			n := int(binary.BigEndian.Uint32(b[4:8]))
			b = b[8:]
			if n < 0 || n > len(b) {
				return
			}
			val := b[:n]
			b = b[n:]
			switch code {
			case "mlit", "mdcl", "mlcl":
				if depth < 4 {
					walk(val, depth+1)
				}
			case "minm", "asar", "asal":
				if utf8.Valid(val) {
					out[code] = strings.TrimSpace(string(val))
				}
			}
		}
	}
	walk(b, 0)
	return out
}

// volumeGain converts AirPlay volume (-30 dB to 0 dB, -144 for mute) to a
// linear gain.
func volumeGain(db float64) float32 {
	if db < -30 {
		return 0
	}
	return float32(math.Pow(10, min(db, 0)/20))
}

// timingEvery is how often a sender is asked for the time.
const timingEvery = 3 * time.Second

// askTiming sends NTP-style timing requests to the sender until c is
// closed. The answers are read and dropped: the receiver plays audio as
// it arrives.
func askTiming(c *net.UDPConn, to *net.UDPAddr) {
	req := make([]byte, 32)
	req[0], req[1] = 0x80, 0x80|ptTimingRequest
	binary.BigEndian.PutUint16(req[2:4], 7)
	for {
		binary.BigEndian.PutUint64(req[24:32], ntpTime(time.Now()))
		if _, err := c.WriteToUDP(req, to); err != nil && errors.Is(err, net.ErrClosed) {
			return
		}
		time.Sleep(timingEvery)
	}
}

func drain(c *net.UDPConn) {
	buf := make([]byte, 128)
	for {
		if _, _, err := c.ReadFromUDP(buf); err != nil {
			return
		}
	}
}

// readAudio reads audio packets from the audio port, or retransmitted ones
// from the control port.
func (ss *session) readAudio(c *net.UDPConn, control bool) {
	buf := make([]byte, 8192)
	for {
		n, _, err := c.ReadFromUDP(buf)
		if err != nil {
			return
		}
		pkt := buf[:n]
		if control {
			// A retransmission wraps the original packet in a 4-byte header.
			if n < 4 || pkt[1]&0x7f != ptRetransmitAnswer {
				continue
			}
			pkt = pkt[4:]
		}
		ss.handleAudio(pkt)
	}
}

// handleAudio puts an audio packet in the jitter buffer, and asks the
// sender again for any packets it shows went missing.
func (ss *session) handleAudio(pkt []byte) {
	h, payload, err := parseRTP(pkt)
	if err != nil || h.PayloadType != ptAudio || len(payload) == 0 {
		return
	}
	if ss.heard.CompareAndSwap(false, true) {
		ss.log.Info("audio is arriving from the sender")
	}
	data := make([]byte, len(payload))
	copy(data, payload)

	ss.mu.Lock()
	jb, kick := ss.jitter, ss.kick
	if jb == nil {
		ss.mu.Unlock()
		return
	}
	asks := jb.push(time.Now(), h.Seq, h.Timestamp, data)
	ss.askAgain(asks)
	ss.mu.Unlock()
	select {
	case kick <- struct{}{}:
	default:
	}
}

// askAgain asks the sender to send packets again, on its control port.
// ss.mu must be held.
func (ss *session) askAgain(asks []seqRange) {
	if ss.sender == nil || ss.control == nil {
		return
	}
	for _, a := range asks {
		ss.log.Debug("asking the sender to resend", "first", a.First, "count", a.Count)
		ss.asked++
		b := []byte{0x80, 0x80 | ptRetransmitReq, byte(ss.asked >> 8), byte(ss.asked),
			byte(a.First >> 8), byte(a.First), byte(a.Count >> 8), byte(a.Count)}
		if _, err := ss.control.WriteToUDP(b, ss.sender); err != nil {
			ss.log.Debug("ask to resend", "err", err)
		}
	}
}

// playout releases the audio in jb as it falls due, until stop is closed.
func (ss *session) playout(jb *jitterBuffer, kick, stop chan struct{}) {
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		ss.mu.Lock()
		out, asks, wake := jb.pop(time.Now())
		ss.askAgain(asks)
		decode, format, c := ss.decode, ss.format, ss.cipher
		var batches [][]float32
		for _, o := range out {
			if o.Silence > 0 {
				ss.log.Debug("packets lost, playing silence", "seq", o.Seq, "frames", o.Silence)
				batches = append(batches, make([]float32, o.Silence*format.Channels))
				continue
			}
			if o.Data == nil {
				continue
			}
			if c != nil {
				c.decrypt(o.Data, o.Data)
			}
			samples, err := decode(o.Data)
			if err != nil {
				ss.log.Debug("dropping undecodable packet", "seq", o.Seq, "err", err)
				continue
			}
			batches = append(batches, samples)
		}
		ss.mu.Unlock()

		g := math.Float32frombits(ss.gain.Load())
		for _, samples := range batches {
			if g != 1 {
				for i := range samples {
					samples[i] *= g
				}
			}
			ss.srv.deliver(ss, samples, format)
		}

		wait := time.Hour
		if !wake.IsZero() {
			wait = max(time.Until(wake), 0)
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(wait)
		select {
		case <-stop:
			return
		case <-kick:
		case <-timer.C:
		}
	}
}

// resolveInterface picks the interface to advertise on. "auto" (or empty)
// chooses the first interface that is up, not loopback, has an IPv4
// address and does not look virtual.
func resolveInterface(name string) (*net.Interface, error) {
	if name != "" && name != "auto" {
		iface, err := net.InterfaceByName(name)
		if err != nil {
			return nil, fmt.Errorf("airplay: interface %q: %w", name, err)
		}
		return iface, nil
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var fallback *net.Interface
	for i := range ifaces {
		iface := &ifaces[i]
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 || !hasIPv4(iface) {
			continue
		}
		if isVirtual(iface.Name) {
			if fallback == nil {
				fallback = iface
			}
			continue
		}
		return iface, nil
	}
	if fallback != nil {
		return fallback, nil
	}
	return nil, errors.New("airplay: no network interface with an IPv4 address")
}

func hasIPv4(iface *net.Interface) bool {
	addrs, err := iface.Addrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
			return true
		}
	}
	return false
}

func isVirtual(name string) bool {
	for _, p := range []string{"veth", "docker", "br-", "virbr", "vmnet", "vboxnet", "utun", "tun", "tap", "zt", "tailscale", "wg"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}
