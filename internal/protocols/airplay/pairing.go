package airplay

// Pairing with a code, for receivers that won't take transient pairing:
// Apple TVs show a four-digit code the first time a sender connects. This
// is HomeKit's ordinary pair-setup and pair-verify. Pair-setup proves both
// sides know the code (SRP, as in transient pairing) and then swaps
// long-term Ed25519 keys under the SRP session key. From then on every
// connection starts with pair-verify: a Curve25519 exchange that each side
// signs with its long-term key, whose shared secret takes the place of
// the transient pairing's.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha512"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/textproto"
	"strconv"
	"sync"
	"time"

	"golang.org/x/crypto/chacha20poly1305"

	"github.com/yeixio/air-mixer/internal/protocols"
)

const (
	tlvIdentifier = 0x01
	tlvEncrypted  = 0x05
	tlvSignature  = 0x0a
)

// Pairing is what Air-Mixer and a receiver keep about each other after
// pairing with a code. It is a secret: whoever has it can play to the
// receiver as Air-Mixer.
type Pairing struct {
	// ID names Air-Mixer to the receiver, and Key is the seed of the
	// Ed25519 key it signs with.
	ID  string `json:"id"`
	Key []byte `json:"key"`
	// PeerID and PeerKey are the receiver's name and public key.
	PeerID  string `json:"peer_id"`
	PeerKey []byte `json:"peer_key"`
}

// Valid reports whether p holds everything pair-verify needs.
func (p *Pairing) Valid() bool {
	return p != nil && p.ID != "" && len(p.Key) == ed25519.SeedSize && len(p.PeerKey) == ed25519.PublicKeySize
}

var (
	// ErrPairingCode means the receiver did not accept the code.
	ErrPairingCode = errors.New("airplay2: the receiver did not accept the code")
	// ErrPairingForgotten means the receiver no longer knows the pairing
	// it is shown, for example after it was reset.
	ErrPairingForgotten = fmt.Errorf("airplay2: the receiver no longer accepts this pairing; pair with it again: %w", protocols.ErrPairingRequired)
	// ErrPairingBackoff means the receiver is refusing pairing attempts
	// for a while, after too many or too quick ones.
	ErrPairingBackoff = errors.New("airplay2: the receiver is refusing new pairing attempts for now; wait a little and try again")
)

// HomeKit error codes a receiver answers a pairing message with.
const (
	hapErrAuthentication = 2
	hapErrBackoff        = 3
	hapErrMaxTries       = 5
	hapErrBusy           = 7
)

func hapError(step string, code byte) error {
	switch code {
	case hapErrAuthentication:
		return fmt.Errorf("%s: %w", step, ErrPairingCode)
	case hapErrBackoff, hapErrMaxTries:
		return fmt.Errorf("%s: %w (error %d)", step, ErrPairingBackoff, code)
	case hapErrBusy:
		return fmt.Errorf("%s: the receiver is busy pairing with something else (error %d)", step, code)
	}
	return fmt.Errorf("%s: receiver reported error %d", step, code)
}

func hapKey(secret []byte, salt, info string) ([]byte, error) {
	return hkdf.Key(sha512.New, secret, []byte(salt), info, chacha20poly1305.KeySize)
}

// hapNonce is the 12-byte nonce HomeKit writes as an 8-character name.
func hapNonce(name string) []byte {
	return append(make([]byte, 4), name...)
}

func hapSeal(key []byte, nonce string, plain []byte) ([]byte, error) {
	a, err := chacha20poly1305.New(key)
	if err != nil {
		return nil, err
	}
	return a.Seal(nil, hapNonce(nonce), plain, nil), nil
}

func hapOpen(key []byte, nonce string, sealed []byte) ([]byte, error) {
	a, err := chacha20poly1305.New(key)
	if err != nil {
		return nil, err
	}
	return a.Open(nil, hapNonce(nonce), sealed, nil)
}

// exchange posts one pairing message and decodes the answer, which must be
// in the given state and carry no error.
func exchange(post func([]byte) ([]byte, error), step string, state byte, items ...tlvItem) (tlv8, error) {
	raw, err := post(encodeTLV8(items...))
	if err != nil {
		return nil, err
	}
	m, err := decodeTLV8(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", step, err)
	}
	if e := m[tlvError]; len(e) > 0 {
		return nil, hapError(step, e[0])
	}
	if !bytes.Equal(m[tlvState], []byte{state}) {
		return nil, fmt.Errorf("%s: unexpected answer", step)
	}
	return m, nil
}

// pairSetup pairs with the code the receiver shows and returns the keys
// to keep. post sends one pair-setup message and returns the answer; all
// of them must travel on one connection.
func pairSetup(post func(body []byte) ([]byte, error), code func() string, random io.Reader) (*Pairing, error) {
	s, err := beginPairSetup(post)
	if err != nil {
		return nil, err
	}
	return s.finish(code(), random)
}

// setupState is a pair-setup that waits for its code: the receiver has
// answered the first message and is showing the code.
type setupState struct {
	post    func(body []byte) ([]byte, error)
	salt, b []byte
}

// beginPairSetup sends the first pair-setup message, which makes the
// receiver show its code.
func beginPairSetup(post func(body []byte) ([]byte, error)) (*setupState, error) {
	m2, err := exchange(post, "pair-setup M2", 2,
		tlvItem{tlvMethod, []byte{0}},
		tlvItem{tlvState, []byte{1}},
	)
	if err != nil {
		return nil, err
	}
	if len(m2[tlvSalt]) == 0 || len(m2[tlvPublicKey]) == 0 {
		return nil, errors.New("pair-setup M2: missing salt or public key")
	}
	// Numbers are hashed without leading zeros, as pair_ap does.
	return &setupState{
		post: post,
		salt: new(big.Int).SetBytes(m2[tlvSalt]).Bytes(),
		b:    new(big.Int).SetBytes(m2[tlvPublicKey]).Bytes(),
	}, nil
}

// finish completes the pair-setup with the code the receiver shows.
func (s *setupState) finish(code string, random io.Reader) (*Pairing, error) {
	post := s.post
	srp, err := newSRPClient(random)
	if err != nil {
		return nil, err
	}
	if err := srp.challenge(s.salt, s.b, srpUser, code); err != nil {
		return nil, err
	}
	m4, err := exchange(post, "pair-setup M4", 4,
		tlvItem{tlvState, []byte{3}},
		tlvItem{tlvPublicKey, srp.A},
		tlvItem{tlvProof, srp.M1},
	)
	if err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare(m4[tlvProof], srp.proof) != 1 {
		return nil, errors.New("pair-setup M4: receiver proof does not match")
	}

	// Both sides know the code. Swap long-term keys under the session key.
	pub, priv, err := ed25519.GenerateKey(random)
	if err != nil {
		return nil, err
	}
	idBytes := make([]byte, 16)
	if _, err := io.ReadFull(random, idBytes); err != nil {
		return nil, err
	}
	p := &Pairing{ID: uuidString(idBytes), Key: priv.Seed()}
	sign, err := hapKey(srp.key, "Pair-Setup-Controller-Sign-Salt", "Pair-Setup-Controller-Sign-Info")
	if err != nil {
		return nil, err
	}
	encKey, err := hapKey(srp.key, "Pair-Setup-Encrypt-Salt", "Pair-Setup-Encrypt-Info")
	if err != nil {
		return nil, err
	}
	info := bytes.Join([][]byte{sign, []byte(p.ID), pub}, nil)
	sealed, err := hapSeal(encKey, "PS-Msg05", encodeTLV8(
		tlvItem{tlvIdentifier, []byte(p.ID)},
		tlvItem{tlvPublicKey, pub},
		tlvItem{tlvSignature, ed25519.Sign(priv, info)},
	))
	if err != nil {
		return nil, err
	}
	m6, err := exchange(post, "pair-setup M6", 6,
		tlvItem{tlvState, []byte{5}},
		tlvItem{tlvEncrypted, sealed},
	)
	if err != nil {
		return nil, err
	}
	plain, err := hapOpen(encKey, "PS-Msg06", m6[tlvEncrypted])
	if err != nil {
		return nil, errors.New("pair-setup M6: cannot read the receiver's keys")
	}
	peer, err := decodeTLV8(plain)
	if err != nil {
		return nil, fmt.Errorf("pair-setup M6: %w", err)
	}
	p.PeerID, p.PeerKey = string(peer[tlvIdentifier]), peer[tlvPublicKey]
	if len(p.PeerKey) != ed25519.PublicKeySize {
		return nil, errors.New("pair-setup M6: the receiver sent no public key")
	}
	// Receivers sign their key the way accessories do; one that sends a
	// signature must have made it with the key it claims.
	if sig := peer[tlvSignature]; len(sig) > 0 {
		accessory, err := hapKey(srp.key, "Pair-Setup-Accessory-Sign-Salt", "Pair-Setup-Accessory-Sign-Info")
		if err != nil {
			return nil, err
		}
		if !ed25519.Verify(p.PeerKey, bytes.Join([][]byte{accessory, []byte(p.PeerID), p.PeerKey}, nil), sig) {
			return nil, errors.New("pair-setup M6: the receiver's signature does not match its key")
		}
	}
	return p, nil
}

// pairVerify proves to a receiver that this is the sender it paired with,
// checks the receiver in turn, and returns the 32-byte secret the two now
// share. All messages must travel on one connection.
func pairVerify(post func(body []byte) ([]byte, error), p *Pairing, random io.Reader) ([]byte, error) {
	if !p.Valid() {
		return nil, errors.New("pair-verify: no pairing")
	}
	priv, err := ecdh.X25519().GenerateKey(random)
	if err != nil {
		return nil, err
	}
	pub := priv.PublicKey().Bytes()
	m2, err := exchange(post, "pair-verify M2", 2,
		tlvItem{tlvState, []byte{1}},
		tlvItem{tlvPublicKey, pub},
	)
	if err != nil {
		return nil, err
	}
	peerPub, err := ecdh.X25519().NewPublicKey(m2[tlvPublicKey])
	if err != nil {
		return nil, errors.New("pair-verify M2: invalid public key")
	}
	shared, err := priv.ECDH(peerPub)
	if err != nil {
		return nil, fmt.Errorf("pair-verify M2: %w", err)
	}
	encKey, err := hapKey(shared, "Pair-Verify-Encrypt-Salt", "Pair-Verify-Encrypt-Info")
	if err != nil {
		return nil, err
	}
	plain, err := hapOpen(encKey, "PV-Msg02", m2[tlvEncrypted])
	if err != nil {
		return nil, errors.New("pair-verify M2: cannot read the receiver's proof")
	}
	proof, err := decodeTLV8(plain)
	if err != nil {
		return nil, fmt.Errorf("pair-verify M2: %w", err)
	}
	signed := bytes.Join([][]byte{peerPub.Bytes(), proof[tlvIdentifier], pub}, nil)
	if !ed25519.Verify(p.PeerKey, signed, proof[tlvSignature]) {
		return nil, errors.New("pair-verify M2: this is not the receiver that was paired with")
	}

	key := ed25519.NewKeyFromSeed(p.Key)
	sealed, err := hapSeal(encKey, "PV-Msg03", encodeTLV8(
		tlvItem{tlvIdentifier, []byte(p.ID)},
		tlvItem{tlvSignature, ed25519.Sign(key, bytes.Join([][]byte{pub, []byte(p.ID), peerPub.Bytes()}, nil))},
	))
	if err != nil {
		return nil, err
	}
	if _, err := exchange(post, "pair-verify M4", 4,
		tlvItem{tlvState, []byte{3}},
		tlvItem{tlvEncrypted, sealed},
	); err != nil {
		if errors.Is(err, ErrPairingCode) {
			// The receiver knows the code path's error for "I don't
			// know you": the pairing is gone on its side.
			return nil, ErrPairingForgotten
		}
		return nil, err
	}
	return shared, nil
}

// PairingSession is a pairing in progress: the receiver is showing its
// code and waits for Finish. It holds a connection open, so Close it when
// the code never comes.
type PairingSession struct {
	mu    sync.Mutex
	conn  net.Conn
	br    *bufio.Reader
	name  string
	cseq  int
	setup *setupState
}

// pairingAttempts is how often StartPairing asks a receiver that says it
// is still backing off from an earlier attempt, a second apart.
const pairingAttempts = 4

// StartPairing connects to an AirPlay 2 receiver and asks it to show its
// pairing code. name is what the receiver may show for this sender.
func StartPairing(ctx context.Context, address, name string) (*PairingSession, error) {
	if _, _, err := net.SplitHostPort(address); err != nil {
		address = net.JoinHostPort(address, strconv.Itoa(defaultPort2))
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, fmt.Errorf("airplay2: connect to %s: %w", address, err)
	}
	s := &PairingSession{conn: conn, br: bufio.NewReader(conn), name: name}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(handshakeTimeout)
	}
	conn.SetDeadline(deadline)
	// Receivers show the code on the first pair-setup message; asking
	// for it by name first is what Apple's senders do, and harmless
	// where it isn't known.
	if _, err := s.request("POST", "/pair-pin-start", nil, nil); err != nil {
		conn.Close()
		return nil, err
	}
	for attempt := 1; ; attempt++ {
		s.setup, err = beginPairSetup(pairingPost(s.request, "/pair-setup", "3"))
		if err == nil {
			break
		}
		if !errors.Is(err, ErrPairingBackoff) || attempt == pairingAttempts {
			conn.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			conn.Close()
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	conn.SetDeadline(time.Time{})
	return s, nil
}

func (s *PairingSession) request(method, uri string, h textproto.MIMEHeader, body []byte) (*response, error) {
	s.cseq++
	req := &request{Method: method, URI: uri, Header: textproto.MIMEHeader{}, Body: body}
	for k, v := range h {
		req.Header[k] = v
	}
	req.Header.Set("CSeq", strconv.Itoa(s.cseq))
	req.Header.Set("User-Agent", userAgent2)
	req.Header.Set("X-Apple-Client-Name", s.name)
	if err := req.write(s.conn); err != nil {
		return nil, fmt.Errorf("airplay2: %s %s: %w", method, uri, err)
	}
	resp, err := readResponse(s.br)
	if err != nil {
		return nil, fmt.Errorf("airplay2: %s %s: %w", method, uri, err)
	}
	return resp, nil
}

// Finish completes the pairing with the code the receiver shows and
// returns what to keep. A wrong code is ErrPairingCode; either way the
// session is over, and a new one shows a new code.
func (s *PairingSession) Finish(code string) (*Pairing, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.setup == nil {
		return nil, errors.New("airplay2: this pairing is over; start again")
	}
	setup := s.setup
	s.setup = nil
	defer s.conn.Close()
	s.conn.SetDeadline(time.Now().Add(handshakeTimeout))
	return setup.finish(code, rand.Reader)
}

// Close gives the pairing up. It is safe to call after Finish.
func (s *PairingSession) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setup = nil
	s.conn.Close()
}
