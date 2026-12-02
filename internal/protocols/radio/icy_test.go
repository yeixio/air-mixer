package radio

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func icyBlock(text string) []byte {
	n := (len(text) + 15) / 16
	b := make([]byte, 1+n*16)
	b[0] = byte(n)
	copy(b[1:], text)
	return b
}

func TestICYReader(t *testing.T) {
	audio := bytes.Repeat([]byte("0123456789"), 10) // 100 bytes, blocks every 32
	var stream []byte
	blocks := [][]byte{
		icyBlock("StreamTitle='Band - Song';StreamUrl='';"),
		{0}, // nothing new
		icyBlock("StreamTitle='It's Late';"),
	}
	for i := 0; i < len(audio); i += 32 {
		stream = append(stream, audio[i:min(i+32, len(audio))]...)
		if j := i / 32; j < len(blocks) {
			stream = append(stream, blocks[j]...)
		}
	}
	var titles []string
	r := &icyReader{r: iotest.OneByteReader(bytes.NewReader(stream)), interval: 32, left: 32, onTitle: func(s string) { titles = append(titles, s) }}
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, audio) {
		t.Errorf("audio = %q", got)
	}
	if strings.Join(titles, "|") != "Band - Song|It's Late" {
		t.Errorf("titles = %q", titles)
	}
}

func TestNowPlayingSplitsArtist(t *testing.T) {
	s := New(Options{ID: "r", Name: "R"})
	if !s.NowPlaying().Empty() {
		t.Error("playing before any title")
	}
	s.setTitle("Band - Song - Live")
	if n := s.NowPlaying(); n.Artist != "Band" || n.Title != "Song - Live" {
		t.Errorf("%+v", n)
	}
	s.setTitle("News at nine")
	if n := s.NowPlaying(); n.Artist != "" || n.Title != "News at nine" {
		t.Errorf("%+v", n)
	}
}
