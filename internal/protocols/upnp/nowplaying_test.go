package upnp

import "testing"

func TestDIDLNowPlaying(t *testing.T) {
	const didl = `<DIDL-Lite xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/">` +
		`<item id="1" parentID="0" restricted="1"><dc:title>Song &amp; Dance</dc:title><upnp:artist role="Performer">Band</upnp:artist>` +
		`<dc:creator>Someone else</dc:creator><upnp:album>Record</upnp:album><upnp:albumArtURI>http://nas.local/cover.jpg</upnp:albumArtURI>` +
		`<res duration="0:03:20.000">http://nas.local/song.flac</res></item></DIDL-Lite>`
	n := didlNowPlaying(didl)
	if n.Title != "Song & Dance" || n.Artist != "Band" || n.Album != "Record" || n.Artwork != "http://nas.local/cover.jpg" {
		t.Errorf("%+v", n)
	}
	if n := didlNowPlaying("&lt;DIDL-Lite&gt;&lt;item&gt;&lt;dc:title&gt;Twice&lt;/dc:title&gt;&lt;/item&gt;&lt;/DIDL-Lite&gt;"); n.Title != "Twice" {
		t.Errorf("escaped: %+v", n)
	}
	for _, bad := range []string{"", "not xml", "<DIDL-Lite><item><dc:title>"} {
		if n := didlNowPlaying(bad); !n.Empty() {
			t.Errorf("%q: %+v", bad, n)
		}
	}
}
