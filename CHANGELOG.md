# Changelog

Notable changes to Air-Mixer. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project
uses [semantic versioning](https://semver.org/). Each release on
[GitHub](https://github.com/yeixio/air-mixer/releases) also has notes
generated from its pull requests.

## [Unreleased]

### Added

- `GET /api/config/export` and `POST /api/config/import` back up and
  restore servers, clients and routes. Imports validate every record before
  changing anything, upsert by ID, and `?replace=true` deletes stored
  records missing from the document. Pairing keys and sleep timers are not
  exported, and existing ones are kept on import.
- `airmixer server --data-dir` overrides the state directory set in the
  environment or config file and leaves an explicit `database.path` alone.
- Route status reports `samples_dropped` across all destinations, including
  those that have since disconnected.
- Pairing with a code for AirPlay 2 speakers. An Apple TV refuses a
  sender it hasn't been paired with, whatever its "Allow Access" setting.
  Such a speaker now shows a "Pair" button: the TV displays a four-digit
  code, you type it into Air-Mixer once, and the keys the two swap are
  kept with the speaker and used on every connect. They never leave the
  server. Over the API: `POST`, `PUT`, `GET` and `DELETE
  /api/clients/{id}/pairing`. A speaker waiting to be paired is no longer
  retried every few seconds, and says what it needs instead of telling
  you to change a setting that doesn't help.

- Speakers that play the same source are lined up by themselves where
  Air-Mixer knows how late each plays: AirPlay, AirPlay 2, local and
  PulseAudio outputs. The quicker ones are held back to meet the slowest,
  so a wired speaker next to an AirPlay one no longer needs a two-second
  delay typed in. `GET /api/status` shows it as `alignment`, and the
  "Line up speakers" dialog says how much each speaker is held back.
- One timeline for AirPlay, AirPlay 2, local and PulseAudio outputs.
  Every buffer of a source is given a time on that source's clock, and
  each of these outputs is told when it is to be heard instead of being
  handed it "about now": the same moment for every speaker on the source.
  The AirPlay sender picks the audio for each packet by that time and its
  sync packets say exactly which sample is playing, where it used to send
  whatever was next in a queue that could be 100 to 500 ms deep. Local
  and PulseAudio outputs wait in silence for audio that isn't due, skip
  what is late, and play up to 0.3% faster or slower to stay within about
  a millisecond of the time. Speakers that started together used to stay
  only as close as their queues happened to be; now they start together
  and stay there. It has been checked in simulation and end to end in
  tests, not yet on real speakers: how long a sound card takes to play
  what it is handed is still an estimate.
- Local and PulseAudio outputs follow their sound card's clock. A card
  that runs slightly fast or slow used to drift: its lag wandered by up
  to half a second, with a dropout each time the queue filled or ran
  dry. Now the audio is played up to 0.3% faster or slower to hold a
  steady 20 ms queue, and untouched while card and source agree. Turn
  it off with `server.follow_devices: false`.

### Changed

- The AirPlay receiver now holds audio for 100 ms in a jitter buffer.
  Packets that busy Wi-Fi delivers late or out of order are put back in
  order instead of dropped, and lost ones are asked for again from the
  sender. A packet that never comes is played as silence of its length,
  so the stream keeps its timing. When a sender leaves, the log says how
  many packets were recovered, lost and late.
- AirPlay speakers play 2.1 s after the audio comes in, always; local
  outputs 90 ms and PulseAudio outputs 190 ms when on their own. Before,
  AirPlay was between 2.1 and 2.5 s and the other two 20 ms quicker.
- If you had given a local or PulseAudio speaker a `delay_ms` to match an
  AirPlay speaker, that delay now comes on top of the automatic one: set
  it back to 0, or to the small rest that is still needed. To keep the
  old behaviour, set `server.auto_align: false`.

### Fixed

- The web UI now retries if its first refresh fails. A temporary outage
  could leave the page stuck until you reloaded it.
- iPhones connected to an Air-Mixer AirPlay source but showed "Unable
  to Connect" on play. Between SETUP and RECORD iOS asks the receiver for
  its volume, and an answer without one made it hang up. The receiver now
  answers with the volume the sender last set (full until then).
- Apple TVs refused every AirPlay 2 pairing request with "470 Connection
  Authorization Required", so pressing "Pair" showed the code on the TV
  and closed the dialog at once. The `X-Apple-HKP` header was sent as
  `X-Apple-Hkp`, and an Apple TV reads that name by its exact letters.
- The sender's timing port is answered from before the first AirPlay 2
  `SETUP`, not only once the whole session is up. A receiver may ask it
  for the time while it handles that request and hold its answer until it
  is told; a paired Apple TV left the first `SETUP` unanswered for ten
  seconds. The two `SETUP` steps also say which one failed.
- The "Pair" button stayed on a speaker's card after it was paired.
- An iPhone could not play to an AirPlay source ("Unable to Connect")
  when it reached Air-Mixer over a link-local IPv6 address, which it
  prefers. The session's UDP ports were opened on that address without
  its interface, which the system refuses. The interface is kept now, on
  the sending side as well.
- An AirPlay source asks the sender for the time every three seconds,
  as an AirPort Express does; before, it never asked. The log now also
  says when a sender sets up and starts a stream, when its audio first
  arrives, and after which request it left.

## [0.1.0] - 2026-12-09

The first release.

### Changed

- A speaker's volume is now sent to AirPlay and AirPlay 2 speakers, the
  way an iPhone does it, instead of scaling the audio: the speaker itself
  turns up or down. Other speakers are scaled as before.
- When several sources play on one speaker and their sum is too loud, a
  limiter turns the mix down for a moment instead of clipping it.
- Sources that are not at 44.1 kHz are converted with a windowed-sinc
  filter instead of straight-line interpolation: treble stays clear, and
  what a lower rate can't hold is filtered out rather than folded back as
  noise.

### Removed

- The AirPlay pairing dialog in the web UI and `POST
  /api/clients/{id}/pair`, which only ever answered 501.

### Fixed

- An AirPlay speaker that is switched off or leaves the network is now
  noticed within seconds and picked up again when it returns. Before, the
  output kept reporting "connected" and stayed silent.
- AirPlay speakers are released after a minute of silence, so they can
  sleep and other apps can play on them, and are taken again when sound
  starts.
- Speaker discovery no longer lists Air-Mixer's own sources (its AirPlay
  and DLNA inputs, from this or any other Air-Mixer instance, and
  shairport-sync inputs on the same host) as speakers.
- Several AirPlay inputs on one host all showed up on iPhones and Macs as
  only the newest one, because they advertised the same MAC address. Each
  receiver now advertises a stable address of its own.

### Added

- "Line up speakers" in the web UI: it plays a tick on the speakers you
  pick, and a slider per speaker moves its delay while the tick plays,
  until the ticks land together. In the API: `PUT /api/clients/{id}/delay`
  and `/api/calibration/click`.
- A delay for every kind of speaker. `delay_ms`, until now only for local
  and PulseAudio outputs, works on AirPlay, Cast, DLNA, Snapcast and the
  rest, and every speaker's form has the field.
- Exclusive routes. A route with "Take over the speakers" ticked
  (`"mix_mode": "exclusive"`) plays alone on its speakers while its source
  has sound, and what played before comes back a few seconds after it
  stops. Handy for a phone that should interrupt the radio.
- Home Assistant follows Air-Mixer's event stream, so a change shows in
  Home Assistant at once instead of up to five seconds later. It polls
  only while the stream is down, or against an older Air-Mixer.
- Scheduled scenes. The clock on a scene sets a time of day, and the days
  of the week, at which it turns itself on (`PUT
  /api/scenes/{id}/schedule`), such as the radio in the kitchen on weekday
  mornings. Times go by the clock where Air-Mixer runs; set `TZ` in a
  container.
- Sleep timers. Each speaker card has a timer, from 15 minutes to two
  hours, after which the speaker stops playing (`PUT
  /api/clients/{id}/sleep`). Timers survive a restart.
- Scenes. Save which source each speaker plays, and how loud, under a
  name, and bring it back with one tap from the Speakers page, with `POST
  /api/scenes/{id}/apply`, or from Home Assistant, where every scene is a
  scene entity. Select speakers first to save only those.
- Home Assistant controls each speaker: its media player has a volume, a
  source picker, on and off, and grouping (join makes other speakers play
  the same source), and shows the track and cover its source is playing
  and a playing state that follows the audio.
- Now playing. Sources show the track they are playing: the title, artist,
  album and cover an iPhone or Mac sends over AirPlay, the song a radio
  station announces, the track a DLNA controller describes, and the title
  of a Matinee item. It is in the web UI on each source and on the speakers playing it, in `GET
  /api/status` and the `status` event as `now_playing`, and the cover is
  at `GET /api/servers/{id}/artwork`.
- A "full" container image, tagged like the default one with `-full` on
  the end, that includes `librespot` and an AirPlay 2 build of
  `shairport-sync` with `nqptp`, so the Spotify Connect and AirPlay 2
  inputs work in Docker.
- Optional sign-in. Set a password in the web UI under Settings, or with
  `server.password` (`AIRMIXER_SERVER_PASSWORD`), and the web UI and the
  API ask for it; other programs use API tokens made on the same page
  (`Authorization: Bearer amx_...`). Without a password everything works
  as before. See "Sign-in" in docs/API.md.
- The Home Assistant integration takes an API token, and asks for one if
  Air-Mixer gets a password later.
- `GET /api/events`, a server-sent event stream of the servers, clients,
  routes, status and playback lists, each sent when it changes. The web
  UI follows it instead of polling every three seconds, so a speaker
  that connects or starts playing shows within half a second.
- Routes in `GET /api/routes` carry `flowing`: whether audio is moving
  through the route right now.
- A speaker-first web UI: a card for each speaker shows what it's playing
  and lets you pick its source and volume, or select several speakers and
  play one source on all of them. Routes moved to an Advanced tab and the
  Matinee connection to a Settings tab, sources, speakers and routes can
  be edited in place, and the UI says "sources" and "speakers" for servers
  and clients.
- `PUT /api/clients/{id}/source` and `PUT /api/clients/{id}/volume`: pick
  what a speaker plays (the routes are edited for you) and set a speaker's
  own volume, which scales every route into it.
- Each master build is also published as `sha-<short commit>`, and an
  `edge` branch follows the newest published build, so an Argo CD app can
  roll out every new build by itself (see "Following the latest build" in
  docs/KUBERNETES.md).
- `GET /api/protocols`, listing each protocol with the fields it takes;
  the web UI builds its protocol menus and settings from it, so PipeWire
  and Bluetooth outputs can be set up there now.
- An internet radio input: a station, playlist, HLS stream or audio file
  from a URL, kept playing and reconnected when it drops.
- A PulseAudio/PipeWire input that records a line-in, a USB interface, a
  sink's monitor, or a phone playing to the host over Bluetooth.
- A Google Cast output for Chromecast, Nest and Google Home speakers,
  speaker groups and Cast TVs, with discovery.
- UPnP/DLNA in both directions: an output for Sonos (MP3 through its
  radio scheme), AV receivers, smart TVs and other renderers, found with
  SSDP; and an input that is a DLNA media renderer apps can play to.
- AirPlay inputs without their own address take the first free port in
  `server.airplay_port_range` (default 49152-49199), so several can run
  side by side; the web UI also lets an input set its own port. Before,
  a second input failed with "address already in use".
- An experimental AirPlay 2 output for HomePods, Apple TVs and other
  receivers that refuse classic AirPlay: HomeKit transient pairing, an
  encrypted control channel and ChaCha20-Poly1305 audio, with discovery
  over `_airplay._tcp`. Untested on Apple hardware.
- A Bluetooth input: Air-Mixer shows up as a Bluetooth speaker that
  phones pair with, accepting pairings through BlueZ and recording
  through PipeWire or PulseAudio.
- A Spotify Connect input through librespot and an AirPlay 2 input
  through shairport-sync; the web UI greys them out until the program is
  installed.
- `controller.hostAudio` in the Helm chart, mounting the host's
  PipeWire/PulseAudio socket and D-Bus system bus for line-in and
  Bluetooth inputs.
- Streams take `?raw=1` (close-delimited, DLNA headers) and
  `?format=mp3` (through ffmpeg).
- A Snapcast output that feeds a snapserver TCP source, and discovery of
  Snapcast servers.
- AAC, Ogg, Opus and FLAC through ffmpeg for playback and radio, when
  ffmpeg is installed; the Docker image includes it.
- A PulseAudio/PipeWire output that can drive paired Bluetooth speakers,
  with a per-output delay, and declarative setup from the config file.
- A Helm chart with a per-room speaker agent, and multi-arch images on
  `ghcr.io/yeixio/air-mixer`.
- Release automation: every `v*` tag publishes binaries for Linux (amd64,
  arm64, armv7), macOS (amd64, arm64) and Windows (amd64) with checksums.
- A logo, a web UI screenshot and a social preview image.
- A device compatibility issue form, `SUPPORT.md` and `CODEOWNERS`.
- Playback of MP3 and WAV URLs on chosen outputs (`/api/play`), ducking or
  silencing other audio and restoring it afterwards, for announcements,
  text-to-speech and alarms.
- A Home Assistant integration: a media player per output plus "All
  outputs", with `airmixer.announce` and `airmixer.stop` actions.
- Matinee in both directions: a Matinee input shows up in Matinee and
  Home Assistant as a player and plays what it's sent, and a Matinee output
  plays on a Matinee player such as a TV. Sign in once with a code
  approved on Matinee's /link page.
- A stream output: any output as a live WAV at `/api/clients/{id}/stream`,
  and `server.public_url` for the address other machines use to reach it.

### Changed

- Discovery falls back to IPv4 alone on hosts and pods without IPv6.
- The web UI wears Matinee's look: its warm dark theme with the coral
  accent, or its Light theme when the system asks for light, Inter and
  Fraunces (served by Air-Mixer, no internet needed), Matinee's cards,
  buttons, toggles and dialogs, and Box Office's ticket edge under the
  top bar.
- Rewrote Air-Mixer as a single CGO-free Go binary with an embedded web UI,
  SQLite storage, a documented REST API, classic AirPlay in both
  directions and local playback. AirPlay 2 pairing, which never worked,
  was removed until it can be done properly.

[Unreleased]: https://github.com/yeixio/air-mixer/compare/v0.1.0...master
[0.1.0]: https://github.com/yeixio/air-mixer/releases/tag/v0.1.0
