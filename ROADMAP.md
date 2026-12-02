# Roadmap

Air-Mixer's goal is one place to control every speaker in a home,
whatever ecosystem it belongs to. This roadmap is a guide, not a promise;
priorities follow what users need. Comment on or open an issue to weigh
in, and see [CONTRIBUTING.md](CONTRIBUTING.md) to help build it.

Sizes are rough: **S** is a few days, **M** one to three weeks, **L**
longer.

## Now: finish the foundation

| Feature | Size | Notes |
|---------|------|-------|
| First release | S | Tag v0.1.0. The release pipeline (binaries, checksums, images) is in place and has never run. |
| Receivers in the Docker image | M | Ship `librespot` and an AirPlay 2 build of `shairport-sync` with `nqptp`, as a `-full` image, so the Spotify Connect and AirPlay 2 inputs work in containers. Alpine packages neither; AirPlay 2 also needs Avahi beside it. |
| Receiver jitter buffer | M | Reorder late packets and request retransmission (the sender side already answers requests), instead of dropping anything out of order. Fixes clicks on busy Wi-Fi. |

Done from this list: sign-in for the API and web UI, the event stream,
device volume and health checks for AirPlay outputs, idle release, and a
limiter in the mixer.

## Next: a real controller

| Feature | Size | Notes |
|---------|------|-------|
| Now playing | M | Carry title, artist, album and artwork from each source (AirPlay, Spotify Connect, radio, DLNA, Matinee) to the speaker cards and the API, and on to Cast and DLNA speakers' displays. |
| Home Assistant as a full controller | M | Volume, mute, a source picker and grouping on each speaker entity, real playing state with track info, and push updates from the event stream. |
| Scenes | M | Save "which source plays where, at what volume" under a name and recall it from the web UI, the API or Home Assistant. Includes named speaker groups. |
| Timers and schedules | S | A sleep timer per speaker, and scenes that start at a set time. |
| Matinee "Play on" picker | M | Choose an Air-Mixer player from Matinee's web player, and transport controls on the speaker card when the source is Matinee. Mostly in Matinee. |
| Exclusive mode | S | Make `mix_mode` mean something for stored routes: the newest or highest-priority source takes a speaker over instead of mixing. The router already ducks for playback (announcements). |

## Then: rooms in step

| Feature | Size | Notes |
|---------|------|-------|
| Per-speaker delay for every speaker type | M | Extend `delay_ms` from local and pulse outputs to AirPlay, Cast, DLNA and Snapcast, with a test click and a slider. |
| Shared clock and synchronised start | L | Schedule every output against one timeline, using AirPlay sync packets and per-device latency, so rooms play in step. |
| Clock-drift compensation | M | Resample very slightly to follow each output's real clock rate, so long sessions do not drift apart. |
| Better resampling | S | Replace linear interpolation with a windowed-sinc or polyphase resampler for sources not at 44.1 kHz. |

## Later

| Feature | Size | Notes |
|---------|------|-------|
| AirPlay 2 output, beyond experimental | L | The `airplay2` output does transient pairing, the encrypted channel and realtime audio with NTP timing. Still to do: confirm it on HomePods and Apple TVs, PTP timing (needed by some receivers), PIN pairing for receivers that require it, and buffered audio for multi-room sync. |
| First-run setup | M | On an empty install, find every speaker on the network, let the user tick the ones to add, and create one AirPlay source. |
| Per-speaker tone and loudness | M | Bass, treble and a level trim per speaker, and stereo pairs from two mono speakers. |
| Intercom and paging | M | Talk to chosen rooms from the web UI, on top of the announcement ducking, and a text-to-speech call that needs no Home Assistant. |
| Install as a phone app | S | A web app manifest and lock-screen media controls. |
| Cast and Sonos device volume, Sonos groups | M | Follow and set the device's own volume, and join Sonos players into groups. Air-Mixer scales the audio for these today, so it never overrides a volume set in the vendor's app. |
| Bluetooth pairing from the web UI | S | List and forget paired phones, and pair Bluetooth speakers for `pulse` outputs. |
| Spotify Connect metadata | S | Part of "Now playing": the track librespot is playing, and Spotify's volume. |
| Metrics | S | Prometheus metrics: packets, drops, underruns and latency per adapter. |
| Config import and export | S | Back up and restore servers, clients and routes as one file. |

Not planned for now: a plugin interface for third-party adapters (the
internals that synchronisation and now playing touch are still moving), a
built-in AirPlay 2 receiver (shairport-sync does it well), and separate
users with per-room permissions (one password and API tokens fit a
household).

## Good first issues

Small, self-contained tasks for a first contribution:

- Add a `--data-dir` flag that overrides `server.data_dir`.
- Add a Prometheus `/metrics` endpoint, starting with the dropped-audio
  counters the router already keeps per subscriber.
- Add config export: `GET /api/config` returning servers, clients and
  routes as one file.
