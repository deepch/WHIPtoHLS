**English** · [Русский](README.ru.md) · [简体中文](README.zh-CN.md) · [Español](README.es.md) · [Português (Brasil)](README.pt-BR.md) · [Deutsch](README.de.md) · [Français](README.fr.md)

# WHIPtoHLS

[![Go 1.26.0](https://img.shields.io/badge/Go-1.26.0-007d9c)](go.mod) [![MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

[Guide](doc/guide.md) · [API](doc/api.md) · [Configuration](config.json) · [Compose](doc/compose.yaml) · [Source build](go.mod)

**Media path** · WHIP → HLS · H.264 · Opus

Publish from a browser or OBS. Set part_duration for low-latency playback.

A WHIP client publishes in, browsers play HLS out. One small Go binary, no
ffmpeg, no GStreamer, no transcoding: the H.264 and Opus that OBS or a
browser sends over WebRTC are repackaged into fMP4 HLS as is.

<p align="center">
  <img src="doc/img/desktop-player.jpg" alt="Player in a desktop browser" width="74%">
  &nbsp;
  <img src="doc/img/mobile-player.jpg" alt="Player on a phone" width="22%">
</p>

- **Any WHIP client.** OBS 30+, a browser tab (built-in publish page),
  GStreamer `whipsink`, anything that speaks
  [RFC 9725](https://www.rfc-editor.org/rfc/rfc9725).
- **Any HLS player.** Safari and iOS natively, other browsers with the
  embedded hls.js player, VLC, ffplay, smart TVs, CDNs.
- **Web UI.** Stream list with live dots, player, all streams on one
  page, and a page that publishes your camera or screen from the browser.
- **Low-Latency HLS** with `part_duration`, plain HLS without it.
- **Token per stream.** `Authorization: Bearer` on the WHIP POST and DELETE.
- **Small.** One static binary with the UI inside, no cgo.

| Guide | API |
|---|---|
| [OBS, browser, GStreamer, web UI, network, troubleshooting](doc/guide.md) | [WHIP and HLS endpoints with examples](doc/api.md) |

## Quick start

Requires Go 1.26 or newer.

```bash
git clone https://github.com/deepch/WHIPtoHLS
cd WHIPtoHLS
go run .
```

Open <http://127.0.0.1:8083/stream/publish/demo>, press **Start publishing** and
allow the camera, then open <http://127.0.0.1:8083/stream/player/demo> in another
tab.

From OBS: *Settings → Stream → Service: WHIP*, server
`http://127.0.0.1:8083/whip/demo`, bearer token empty (or the stream's
`token`). In *Output* pick the x264 or a hardware H.264 encoder.

Play `http://127.0.0.1:8083/hls/demo/index.m3u8` in any HLS player.

The web UI is embedded into the binary, so a built binary runs from any
directory:

```bash
CGO_ENABLED=0 go build -o whiptohls .
./whiptohls -config /etc/whiptohls.json
```

Docker:

```bash
docker build -t whiptohls .
docker run --network host -v $PWD/config.json:/app/config.json whiptohls
```

WebRTC media comes in on UDP ports picked at runtime, so with Docker use
`--network host`, or put every publisher on one port with `webrtc_port`,
publish it (`-p 8443:8443/udp -p 8443:8443/tcp`) and put the host's IP into
`ice_candidates`.

## How it works

```mermaid
flowchart LR
    obs["OBS / browser<br/>WHIP client"] -- "POST /whip/{name}<br/>SDP offer → answer" --> whip["vdk format/whip<br/>WebRTC → av.Packet"]
    obs -- "RTP over SRTP" --> whip
    whip --> hls["vdk format/hls<br/>fMP4 segments"]
    hls -- "GET /hls/{name}/index.m3u8" --> b1["browser"]
    hls --> b2["player / CDN"]
```

1. The publisher POSTs its SDP offer to `/whip/{name}`. The server checks
   the name and token, answers `201 Created` with the SDP answer and a
   `Location` for the session.
2. Once ICE connects and the first key frame brings SPS and PPS, the
   stream gets an HLS muxer and turns live.
3. Every packet goes into the muxer unchanged. A segment ends at the first
   key frame after `segment_duration`. The server asks the publisher for a
   key frame (RTCP PLI) once per segment, which browsers need; OBS also
   sends them on its own *Keyframe Interval*.
4. If the publisher changes resolution (new SPS), a new muxer starts with a
   new init segment and players reload.
5. Players load `/hls/{name}/index.m3u8`. The playlist answers
   `404` while nobody publishes.
6. DELETE on the session URL, a closed tab or a failed connection ends the
   publish; the name is free again.

The code is three packages:

| Package | Job |
|---|---|
| `internal/config` | `config.json`: parse, defaults, validation |
| `internal/stream` | one publisher per stream, packets → vdk `format/hls` muxer, new muxer on a codec change |
| `internal/server` | pages, WHIP routing and tokens (vdk `format/whip`), HLS routing, CORS |
| `web` | templates, player and publisher JS, Tailwind CSS (source in `tools/tailwind`) |

`main.go` wires them together and handles flags and shutdown. vdk
`format/whip` turns WebRTC into `av.Packet`, vdk `format/hls` turns those
into fMP4 HLS and LL-HLS.

## Configuration

```json
{
  "server": {
    "http_port": ":8083",
    "ice_servers": ["stun:stun.l.google.com:19302"],
    "ice_username": "",
    "ice_credential": "",
    "ice_candidates": [],
    "webrtc_port": 0,
    "webrtc_port_min": 0,
    "webrtc_port_max": 0,
    "segment_duration": 2,
    "part_duration": 0,
    "cross_origin_domains": [],
    "any_stream": false,
    "token": ""
  },
  "streams": {
    "demo": { "token": "" },
    "studio": { "token": "change-me" }
  }
}
```

| Key | Meaning |
|---|---|
| `http_port` | listen address, `":8083"` or `"127.0.0.1:8083"` |
| `ice_servers` | STUN/TURN URLs the server gathers candidates with; the whole list |
| `ice_candidates` | public IPs announced instead of local ones (1:1 NAT, Docker, cloud VM) |
| `webrtc_port` | every publisher on this one port, UDP and TCP (ICE-TCP); excludes the range |
| `webrtc_port_min/max` | UDP port range for media |
| `segment_duration` | minimum segment length, seconds (0.5–30) |
| `part_duration` | LL-HLS part length, seconds; 0 is plain HLS |
| `cross_origin_domains` | CORS origins; empty allows any |
| `any_stream` | accept any name, not only those in `streams`; `token` guards them |
| `streams.{name}.token` | bearer token of that stream; empty is open |

Names use letters, digits, `-`, `_` and `.`. Unknown keys are reported at
start. Without a config file the binary runs from flags (`-listen`,
`-token`, `-ice_server`) and accepts any stream name.

## Limits

- Video must be H.264: HLS carries no VP8. The browser publish page asks for
  H.264 and a fixed resolution; in OBS pick an H.264 encoder. Opus audio is
  passed through; G.711 is dropped (fMP4 HLS cannot carry it).
- One publisher per name; a second one gets `409 Conflict` until the first
  leaves.
- No trickle ICE; every WHIP client handles that.
- No recording and no transcoding: one quality, as the publisher sends it.

hls.js (Apache-2.0) is embedded in `web/static/js`.

## License

MIT

## Local setup · Go 1.26.0+

Use a test source you control. Keep credentials outside the checkout. Run one server at a time. Use the browser publisher or OBS to send H.264.

```sh
git clone https://github.com/deepch/WHIPtoHLS.git
cd WHIPtoHLS
go run . -config config.json
```

### Local sample · [config.json](config.json)

```json
{
  "server": {
    "http_port": ":8083",
    "ice_servers": [
      "stun:stun.l.google.com:19302"
    ],
    "segment_duration": 2,
    "part_duration": 0,
    "any_stream": false
  },
  "streams": {
    "demo": {
      "token": ""
    }
  }
}
```

Open the page below. Check the first keyframe, codec support and firewall rules if the player stays blank.

<http://127.0.0.1:8083/stream/publish/demo> · [API](doc/api.md) `POST /whip/demo`

Use H.264 with a short keyframe interval. For WebRTC, check ICE connectivity even when HTTP works.

<http://127.0.0.1:8083/stream/player/demo> · `GET /hls/demo/index.m3u8`

### Docker Compose · Linux

Build the image locally. The Compose example uses host networking on Linux. Use a private network.

```sh
docker compose -f doc/compose.yaml up --build
```

In a container, loopback points to the container. For a source on the host, use a reachable address in a private copy of the configuration.

For bridge networking, set the following fields under server and advertise a reachable host address in ice_candidates. `webrtc_port=8443`.

```sh
docker build -t whiptohls:local .
docker run --rm -p 8083:8083 -p 8443:8443/udp -p 8443:8443/tcp -v "$PWD/config.json:/app/config.json:ro" whiptohls:local
```

### Verify the checkout

```sh
go test -short ./...
python3 .github/check_docs.py
```

Related projects · [RTSPtoWeb](https://github.com/deepch/RTSPtoWeb) · [RTSPtoWebRTC](https://github.com/deepch/RTSPtoWebRTC) · [vdk](https://github.com/deepch/vdk) · [MIT](LICENSE)
