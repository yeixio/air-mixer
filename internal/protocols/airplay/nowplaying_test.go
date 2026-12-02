package airplay

import (
	"encoding/binary"
	"net"
	"net/textproto"
	"testing"
)

func dmapItem(code, val string) []byte {
	b := append([]byte(code), 0, 0, 0, 0)
	binary.BigEndian.PutUint32(b[4:], uint32(len(val)))
	return append(b, val...)
}

func param(ct string, body []byte) *request {
	h := textproto.MIMEHeader{}
	h.Set("Content-Type", ct)
	return &request{Method: "SET_PARAMETER", Header: h, Body: body}
}

func TestNowPlayingFromSender(t *testing.T) {
	srv := NewServer(ServerOptions{ID: "s", Name: "S"})
	c1, c2 := net.Pipe()
	defer c2.Close()
	ss := &session{srv: srv, log: srv.log, conn: c1}
	if !srv.NowPlaying().Empty() {
		t.Error("something is playing with no session")
	}
	srv.activate(ss)

	track := func(title, artist, album string) []byte {
		items := append(dmapItem("mikd", "\x02"), dmapItem("minm", title)...)
		items = append(items, dmapItem("asar", artist)...)
		items = append(items, dmapItem("asal", album)...)
		return dmapItem("mlit", string(items))
	}
	ss.setParameter(param("application/x-dmap-tagged", track("Song", "Band", "Record")))
	ss.setParameter(param("image/jpeg", []byte("jpeg")))
	n := srv.NowPlaying()
	if n.Title != "Song" || n.Artist != "Band" || n.Album != "Record" || string(n.Image) != "jpeg" || n.ImageType != "image/jpeg" {
		t.Errorf("now playing = %+v", n)
	}

	// The next track of the same album keeps the cover; another album
	// drops it until its own arrives.
	ss.setParameter(param("application/x-dmap-tagged", track("Next", "Band", "Record")))
	if n := srv.NowPlaying(); n.Title != "Next" || len(n.Image) == 0 {
		t.Errorf("same album: %+v", n)
	}
	ss.setParameter(param("application/x-dmap-tagged", track("Other", "Singer", "Single")))
	if n := srv.NowPlaying(); n.Title != "Other" || len(n.Image) != 0 {
		t.Errorf("new album: %+v", n)
	}
	ss.setParameter(param("image/png", []byte("png")))
	ss.setParameter(param("image/none", nil))
	if n := srv.NowPlaying(); len(n.Image) != 0 {
		t.Errorf("after image/none: %+v", n)
	}

	// Volume still works, and damaged metadata changes nothing it can't read.
	ss.setParameter(param("text/parameters", []byte("volume: -15.0\r\n")))
	ss.setParameter(param("application/x-dmap-tagged", []byte("minm\xff\xff\xff\xffoops")))

	// Another sender taking over starts with nothing.
	srv.activate(&session{srv: srv, log: srv.log, conn: c2})
	if !srv.NowPlaying().Empty() {
		t.Errorf("a new session shows the old track: %+v", srv.NowPlaying())
	}
}
