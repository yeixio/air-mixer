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
| Receiver jitter buffer | M | Reorder late packets and request retransmission (the sender side already answers requests), instead of dropping anything out of order. Fixes clicks on busy Wi-Fi. |

Done from this list: sign-in for the API and web UI, the event stream,
device volume and health checks for AirPlay outputs, idle release, a
limiter in the mixer, and the receiver programs in a "full" Docker image.

## Next: a real controller

| Feature | Size | Notes |
|---------|------|-------|
| Now playing, the rest | S | AirPlay, radio, DLNA and Matinee sources now report their track. Still to do: pass it on to Cast and DLNA speakers' displays, and AirPlay 2 inputs (from shairport-sync's metadata pipe). |
| Matinee "Play on" picker | M | Choose an Air-Mixer player from Matinee's web player, and transport controls on the speaker card when the source is Matinee. Mostly in Matinee. |

Done from this list: scenes, sleep timers, scheduled scenes, push
updates for Home Assistant and exclusive routes.

## Then: rooms in step

Done from this list: a delay for every speaker type, setting it by ear
with a tick and a slider, a windowed-sinc resampler, lining speakers up by
their known latency (AirPlay, local and PulseAudio outputs), clock-drift
compensation for local and PulseAudio outputs, and one timeline that
AirPlay, local and PulseAudio outputs all play to: every buffer says when
it is to be heard, AirPlay sync packets carry that to the speaker, and
each output plays a touch faster or slower to stay on it.

| Feature | Size | Notes |
|---------|------|-------|
| Measured device latency | M | The timeline is exact, but how long a sound card or Bluetooth sink takes to play what it is handed is still a fixed figure per type (50 ms local, 150 ms PulseAudio). Ask PulseAudio for the sink's real latency, and check the AirPlay figures against real speakers. |
| Timeline for Snapcast and Cast | M | Snapcast chunks carry a play time of their own and Cast reports its buffer; both could be scheduled like AirPlay instead of lined up by hand. |

## Later

| Feature | Size | Notes |
|---------|------|-------|
| AirPlay 2 output, beyond experimental | L | The `airplay2` output does transient pairing, the encrypted channel and realtime audio with NTP timing. Receivers that ask for a code, such as Apple TVs, can be paired with from the web UI. Still to do: confirm it on HomePods and Apple TVs, PTP timing (needed by some receivers), and buffered audio for multi-room sync. |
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
