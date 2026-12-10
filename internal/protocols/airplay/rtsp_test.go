package airplay

import (
	"net/textproto"
	"strings"
	"testing"
)

// Apple TVs read some header names by their exact letters: a pair-setup
// whose X-Apple-HKP header is spelled the way Go canonicalises it is
// answered 470, as if the header were missing.
func TestRequestHeaderSpellings(t *testing.T) {
	h := textproto.MIMEHeader{}
	h.Set("CSeq", "2")
	h.Set("X-Apple-HKP", "3")
	h.Set("DACP-ID", "ab")
	h.Set("RTP-Info", "seq=1")
	h.Set("X-Apple-Client-Name", "Air-Mixer")
	var b strings.Builder
	req := &request{Method: "POST", URI: "/pair-setup", Header: h, Body: []byte{0, 1, 0}}
	if err := req.write(&b); err != nil {
		t.Fatal(err)
	}
	got := b.String()
	for _, want := range []string{
		"POST /pair-setup RTSP/1.0\r\nCSeq: 2\r\n",
		"\r\nX-Apple-HKP: 3\r\n",
		"\r\nDACP-ID: ab\r\n",
		"\r\nRTP-Info: seq=1\r\n",
		"\r\nX-Apple-Client-Name: Air-Mixer\r\n",
		"\r\nContent-Length: 3\r\n\r\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("request lacks %q:\n%s", want, got)
		}
	}
}
