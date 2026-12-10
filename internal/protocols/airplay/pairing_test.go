package airplay

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/yeixio/air-mixer/internal/audio"
	"github.com/yeixio/air-mixer/internal/protocols"
)

// accessory is the receiver's side of pairing with a code: what an Apple
// TV does. It remembers the senders that paired with it.
type accessory struct {
	id   string
	pub  ed25519.PublicKey
	priv ed25519.PrivateKey

	mu      sync.Mutex
	senders map[string]ed25519.PublicKey
}

func newAccessory() *accessory {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	return &accessory{id: "AA:BB:CC:DD:EE:FF", pub: pub, priv: priv, senders: map[string]ed25519.PublicKey{}}
}

// forget drops every pairing, as resetting the receiver does.
func (a *accessory) forget() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.senders = map[string]ed25519.PublicKey{}
}

// accessorySession is one connection's pairing state.
type accessorySession struct {
	a    *accessory
	srp  *srpServer
	key  []byte // the SRP session key, once the code was proven
	priv *ecdh.PrivateKey
	peer []byte // the sender's Curve25519 key
	enc  []byte
	// shared is the pair-verify secret.
	shared []byte
}

func (a *accessory) session(code string) *accessorySession {
	return &accessorySession{a: a, srp: newSRPServer(code)}
}

func tlvErr(state, code byte) []byte {
	return encodeTLV8(tlvItem{tlvState, []byte{state}}, tlvItem{tlvError, []byte{code}})
}

// setup answers one pair-setup message.
func (s *accessorySession) setup(body []byte) []byte {
	m, _ := decodeTLV8(body)
	switch m[tlvState][0] {
	case 1:
		return encodeTLV8(tlvItem{tlvState, []byte{2}}, tlvItem{tlvSalt, s.srp.salt}, tlvItem{tlvPublicKey, s.srp.B})
	case 3:
		key, proof, err := s.srp.verify(m[tlvPublicKey], m[tlvProof])
		if err != nil {
			return tlvErr(4, hapErrAuthentication)
		}
		s.key = key
		return encodeTLV8(tlvItem{tlvState, []byte{4}}, tlvItem{tlvProof, proof})
	case 5:
		encKey, _ := hapKey(s.key, "Pair-Setup-Encrypt-Salt", "Pair-Setup-Encrypt-Info")
		plain, err := hapOpen(encKey, "PS-Msg05", m[tlvEncrypted])
		if err != nil {
			return tlvErr(6, hapErrAuthentication)
		}
		sub, _ := decodeTLV8(plain)
		sign, _ := hapKey(s.key, "Pair-Setup-Controller-Sign-Salt", "Pair-Setup-Controller-Sign-Info")
		if !ed25519.Verify(sub[tlvPublicKey], bytes.Join([][]byte{sign, sub[tlvIdentifier], sub[tlvPublicKey]}, nil), sub[tlvSignature]) {
			return tlvErr(6, hapErrAuthentication)
		}
		s.a.mu.Lock()
		s.a.senders[string(sub[tlvIdentifier])] = sub[tlvPublicKey]
		s.a.mu.Unlock()
		mine, _ := hapKey(s.key, "Pair-Setup-Accessory-Sign-Salt", "Pair-Setup-Accessory-Sign-Info")
		sealed, _ := hapSeal(encKey, "PS-Msg06", encodeTLV8(
			tlvItem{tlvIdentifier, []byte(s.a.id)},
			tlvItem{tlvPublicKey, s.a.pub},
			tlvItem{tlvSignature, ed25519.Sign(s.a.priv, bytes.Join([][]byte{mine, []byte(s.a.id), s.a.pub}, nil))},
		))
		return encodeTLV8(tlvItem{tlvState, []byte{6}}, tlvItem{tlvEncrypted, sealed})
	}
	return tlvErr(0, 1)
}

// verify answers one pair-verify message. With the last one it returns the
// secret the connection is encrypted with from then on.
func (s *accessorySession) verify(body []byte) (answer, secret []byte) {
	m, _ := decodeTLV8(body)
	switch m[tlvState][0] {
	case 1:
		s.priv, _ = ecdh.X25519().GenerateKey(rand.Reader)
		peer, err := ecdh.X25519().NewPublicKey(m[tlvPublicKey])
		if err != nil {
			return tlvErr(2, hapErrAuthentication), nil
		}
		s.peer = peer.Bytes()
		s.shared, _ = s.priv.ECDH(peer)
		s.enc, _ = hapKey(s.shared, "Pair-Verify-Encrypt-Salt", "Pair-Verify-Encrypt-Info")
		pub := s.priv.PublicKey().Bytes()
		sealed, _ := hapSeal(s.enc, "PV-Msg02", encodeTLV8(
			tlvItem{tlvIdentifier, []byte(s.a.id)},
			tlvItem{tlvSignature, ed25519.Sign(s.a.priv, bytes.Join([][]byte{pub, []byte(s.a.id), s.peer}, nil))},
		))
		return encodeTLV8(tlvItem{tlvState, []byte{2}}, tlvItem{tlvPublicKey, pub}, tlvItem{tlvEncrypted, sealed}), nil
	case 3:
		plain, err := hapOpen(s.enc, "PV-Msg03", m[tlvEncrypted])
		if err != nil {
			return tlvErr(4, hapErrAuthentication), nil
		}
		sub, _ := decodeTLV8(plain)
		s.a.mu.Lock()
		key, known := s.a.senders[string(sub[tlvIdentifier])]
		s.a.mu.Unlock()
		signed := bytes.Join([][]byte{s.peer, sub[tlvIdentifier], s.priv.PublicKey().Bytes()}, nil)
		if !known || !ed25519.Verify(key, signed, sub[tlvSignature]) {
			return tlvErr(4, hapErrAuthentication), nil
		}
		return encodeTLV8(tlvItem{tlvState, []byte{4}}), s.shared
	}
	return tlvErr(0, 1), nil
}

func TestPairSetupAndVerify(t *testing.T) {
	acc := newAccessory()
	as := acc.session("2018")
	post := func(b []byte) ([]byte, error) { return as.setup(b), nil }
	p, err := pairSetup(post, func() string { return "2018" }, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Valid() || p.PeerID != acc.id || !bytes.Equal(p.PeerKey, acc.pub) {
		t.Fatalf("pairing = %+v", p)
	}

	// Every later connection proves itself with the keys, without a code.
	verify := func(p *Pairing) ([]byte, []byte, error) {
		vs := acc.session("")
		var theirs []byte
		secret, err := pairVerify(func(b []byte) ([]byte, error) {
			answer, s := vs.verify(b)
			if s != nil {
				theirs = s
			}
			return answer, nil
		}, p, rand.Reader)
		return secret, theirs, err
	}
	mine, theirs, err := verify(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(mine) != 32 || !bytes.Equal(mine, theirs) {
		t.Errorf("the two sides ended with different secrets")
	}

	// A wrong code is told apart from other failures.
	bad := acc.session("2018")
	_, err = pairSetup(func(b []byte) ([]byte, error) { return bad.setup(b), nil }, func() string { return "0000" }, rand.Reader)
	if !errors.Is(err, ErrPairingCode) {
		t.Errorf("wrong code: %v, want ErrPairingCode", err)
	}

	// A receiver that is not the one paired with is not trusted.
	other := newAccessory()
	other.senders[p.ID] = ed25519.NewKeyFromSeed(p.Key).Public().(ed25519.PublicKey)
	os := other.session("")
	if _, err := pairVerify(func(b []byte) ([]byte, error) { a, _ := os.verify(b); return a, nil }, p, rand.Reader); err == nil {
		t.Error("pair-verify trusted a receiver with another key")
	}

	// A receiver that forgot the pairing asks for a new one.
	acc.forget()
	if _, _, err := verify(p); !errors.Is(err, ErrPairingForgotten) || !errors.Is(err, protocols.ErrPairingRequired) {
		t.Errorf("forgotten pairing: %v, want ErrPairingForgotten", err)
	}
	if _, err := pairVerify(nil, &Pairing{}, rand.Reader); err == nil {
		t.Error("pair-verify ran without a pairing")
	}
}

func TestPairingBackoffIsReported(t *testing.T) {
	_, err := beginPairSetup(func([]byte) ([]byte, error) {
		return encodeTLV8(tlvItem{tlvError, []byte{hapErrBackoff}}, tlvItem{0x08, []byte{1}}, tlvItem{tlvState, []byte{2}}), nil
	})
	if !errors.Is(err, ErrPairingBackoff) {
		t.Errorf("back-off answer: %v", err)
	}
}

// TestAirPlay2WithACode plays to a receiver that behaves like an Apple TV:
// no transient pairing, a code the first time, keys from then on.
func TestAirPlay2WithACode(t *testing.T) {
	r := startReceiver2(t)
	r.mu.Lock()
	r.code, r.acc = "2018", newAccessory()
	r.mu.Unlock()
	addr := r.ln.Addr().String()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Unpaired, it is turned away, and says pairing is what it needs.
	c := NewClient(ClientOptions{Address: addr, AirPlay2: true, Logger: quiet})
	if err := c.Connect(ctx); !errors.Is(err, protocols.ErrPairingRequired) {
		t.Fatalf("Connect unpaired = %v, want ErrPairingRequired", err)
	}

	// A wrong code fails and ends the session.
	s, err := StartPairing(ctx, addr, "Air-Mixer")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Finish("1111"); !errors.Is(err, ErrPairingCode) {
		t.Fatalf("Finish with a wrong code = %v", err)
	}
	if _, err := s.Finish("2018"); err == nil {
		t.Fatal("a finished session took another code")
	}

	s, err = StartPairing(ctx, addr, "Air-Mixer")
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.Finish("2018")
	if err != nil {
		t.Fatal(err)
	}
	s.Close() // harmless after Finish

	// Paired, it connects and the receiver gets sound.
	c = NewClient(ClientOptions{Address: addr, AirPlay2: true, Pairing: p, Logger: quiet})
	if err := c.Connect(ctx); err != nil {
		t.Fatalf("Connect paired = %v", err)
	}
	defer c.Disconnect()
	signal := testSignal(framesPerPkt * 8)
	if err := c.Send(protocols.Packet{Samples: signal, Format: audio.Internal}); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2048)
	r.audio.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, err := r.audio.Read(buf); err != nil || n < rtpHeaderLen {
		t.Fatalf("no audio reached the receiver: %d, %v", n, err)
	}
	r.mu.Lock()
	stream := r.stream
	r.mu.Unlock()
	if shk, _ := stream["shk"].([]byte); len(shk) != 32 {
		t.Errorf("the audio key sent is %d bytes, want 32", len(shk))
	}
}
