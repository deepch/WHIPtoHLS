**English** · [Русский](guide.ru.md)

# Guide

## Publish

### OBS Studio 30 or newer

1. *Settings → Stream*: Service **WHIP**, Server
   `http://your-host:8083/whip/studio`, Bearer Token = the stream's `token`.
2. *Settings → Output*, Advanced mode: encoder **x264** or a hardware
   **H.264** encoder (not AV1, not HEVC), *Keyframe Interval* =
   `segment_duration` (2 s by default), profile baseline or main, no
   B-frames for the lowest latency.
3. *Start Streaming*. The stream list at `/` turns the name **LIVE** after
   the first key frame.

### A browser

Open `/publish/{name}`, pick the camera or the screen, enter the token if
the stream has one and press *Start publishing*. The page asks the browser
for H.264. Camera access needs `https://` or `localhost`.

### GStreamer

```bash
gst-launch-1.0 videotestsrc is-live=true ! videoconvert ! x264enc tune=zerolatency key-int-max=50 \
  ! rtph264pay ! 'application/x-rtp,media=video,encoding-name=H264,payload=96' \
  ! whip.sink_0 audiotestsrc is-live=true ! audioconvert ! opusenc ! rtpopuspay \
  ! 'application/x-rtp,media=audio,encoding-name=OPUS,payload=111' ! whip.sink_1 \
  whipclientsink name=whip signaller::whip-endpoint=http://127.0.0.1:8083/whip/demo
```

## Play

- In a browser: `/play/{name}`. Safari and iOS play HLS natively, other
  browsers use the embedded hls.js. The page waits for the publisher and
  reconnects when the stream restarts.
- Anywhere else: `http://your-host:8083/hls/{name}/index.m3u8` in VLC,
  ffplay, a smart TV, `<video>` on iOS, or as the origin of a CDN.

## Latency

Plain HLS is about three segments behind: 6–8 s with 2 s segments.
For lower latency:

```json
"segment_duration": 1,
"part_duration": 0.2
```

and a key frame every second at the encoder. hls.js and Safari then play
1.5–3 s behind. A segment cannot end before the next key frame, so a long
encoder GOP makes long segments whatever `segment_duration` says.

## Network

The WHIP POST is plain HTTP; the media is WebRTC (UDP) from the publisher
to the server.

| Setup | Config |
|---|---|
| LAN | defaults |
| server behind NAT with port forwarding | `webrtc_port_min`/`webrtc_port_max`, forward that UDP range, public IP in `ice_candidates` |
| Docker | `--network host`, or a published UDP range plus `ice_candidates` |
| publisher behind a strict firewall | a TURN server in `ice_servers` with `ice_username`/`ice_credential` |

Put the server behind a TLS reverse proxy (Caddy, nginx) for `https://`:
browsers publish only from secure pages, and OBS sends the token in clear
over `http://`.

## Troubleshooting

| Symptom | Cause |
|---|---|
| `400` on publish, "no supported track" | the publisher offers VP8/VP9/AV1 only: pick H.264 |
| `409` on publish | the previous session is still open; it ends once WebRTC notices the publisher is gone, or send DELETE |
| connects, never turns live | no key frame or no SPS/PPS: set a keyframe interval; ICE failed: check UDP, `ice_candidates` |
| player waits forever | playlist `404`: nobody publishes to that name |
| picture stalls every few seconds | encoder key frame interval much longer than `segment_duration` |
| no sound | audio is G.711 (dropped); use Opus |
