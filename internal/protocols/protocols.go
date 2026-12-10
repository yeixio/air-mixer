// Package protocols defines the interfaces protocol adapters implement and
// the Manager that connects running adapters to the router.
//
// A Server is an audio input: a receiver other devices play to, such as an
// AirPlay receiver. A Client is an audio output: a speaker Air-Mixer plays
// to. Adapters live in subpackages, one per protocol.
package protocols

import (
	"context"
	"errors"
	"time"

	"github.com/yeixio/air-mixer/internal/audio"
)

// Packet is a buffer of interleaved float32 samples in [-1, 1].
type Packet struct {
	Samples []float32
	Format  audio.Format
	// PlayAt is when the first frame should be heard, for a Client that
	// reports its latency (see Latent). Every such Client playing the
	// same audio is given the same time, so they play together. Zero
	// means as soon as possible. Servers leave it zero.
	PlayAt time.Time
}

// Server is an audio input.
type Server interface {
	ID() string
	Name() string
	Protocol() string
	// Start begins accepting connections. ctx bounds startup only.
	Start(ctx context.Context) error
	// Stop releases all resources. The server may not be restarted.
	Stop() error
	// Audio delivers decoded audio. It is never closed while the server is
	// registered; consumers stop reading when they unregister it.
	Audio() <-chan Packet
}

// Client is an audio output.
type Client interface {
	ID() string
	Name() string
	Protocol() string
	// Connect opens the output. ctx bounds the connection attempt.
	Connect(ctx context.Context) error
	// Disconnect closes the output. It is safe to call more than once.
	Disconnect() error
	// Send queues audio for playback without blocking. When the output is
	// behind, it drops audio and returns ErrBufferFull.
	Send(Packet) error
	Connected() bool
}

// NowPlaying is what a source is playing, as far as its sender says.
type NowPlaying struct {
	Title  string `json:"title,omitempty"`
	Artist string `json:"artist,omitempty"`
	Album  string `json:"album,omitempty"`
	// Artwork is where the cover is: a URL the sender gave, or, once the
	// API has filled it in, the path that serves Image.
	Artwork string `json:"artwork,omitempty"`
	// Image is the cover itself when the sender sent one, and ImageType
	// its media type.
	Image     []byte `json:"-"`
	ImageType string `json:"-"`
}

// Empty reports whether there is nothing to show.
func (n NowPlaying) Empty() bool {
	return n.Title == "" && n.Artist == "" && n.Album == "" && n.Artwork == "" && len(n.Image) == 0
}

// NowPlayer is a Server that knows what it is playing: the track an
// iPhone sends with its audio, or the song a radio station announces.
type NowPlayer interface {
	// NowPlaying returns what is playing. It is empty when nothing is, or
	// when the sender doesn't say. The Image must not be modified.
	NowPlaying() NowPlaying
}

// VolumeSetter is a Client whose device has a volume of its own that
// Air-Mixer can set, such as an AirPlay speaker. The Manager sends a
// speaker's volume there instead of scaling its audio, which keeps the full
// resolution at low volume and shows on the device.
type VolumeSetter interface {
	// SetVolume sets the device's volume, 0 to 1. It may be called before
	// Connect; the client then applies it when it connects.
	SetVolume(volume float32) error
}

// Latent is a Client that knows about how long its device takes to turn
// audio it was sent into sound, and plays a Packet at its PlayAt. Speakers
// that play the same source are lined up by it: each is asked to play at
// the time the slowest can make. Outputs that can't tell, such as Cast
// devices, don't implement it and are lined up by hand with their delay.
type Latent interface {
	// Latency is the soonest after getting a Packet the Client can have
	// it heard: what the device takes plus what the Client needs in
	// hand to play without gaps.
	Latency() time.Duration
}

var (
	// ErrBufferFull is returned by Client.Send when audio was dropped.
	ErrBufferFull = errors.New("output buffer full")
	// ErrNotConnected is returned by Client.Send before Connect.
	ErrNotConnected = errors.New("not connected")
	// ErrConnectionLost is wrapped by Client.Send errors after the device
	// went away. The Manager then disconnects the client and connects it
	// again, so a speaker that drops off comes back by itself.
	ErrConnectionLost = errors.New("connection lost")
	// ErrUnsupportedDevice is wrapped by Connect errors that retrying will
	// not fix, such as a device that needs a protocol version Air-Mixer
	// does not speak.
	ErrUnsupportedDevice = errors.New("unsupported device")
	// ErrPairingRequired is wrapped by Connect errors from a device that
	// wants to be paired with first, such as an Apple TV that shows a
	// code. Retrying will not fix it; pairing will.
	ErrPairingRequired = errors.New("pairing required")
)
