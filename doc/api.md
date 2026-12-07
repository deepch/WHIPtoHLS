# API

All paths are relative to the server, `http://host:8083` by default.
`{name}` is a stream name from `config.json` (or any valid name with
`any_stream`).

## WHIP

### `POST /whip/{name}`

Publish. Body is the SDP offer with every ICE candidate in it.

```
POST /whip/studio HTTP/1.1
Content-Type: application/sdp
Authorization: Bearer change-me

v=0
...
```

| Status | When |
|---|---|
| `201 Created` | body is the SDP answer, `Location` is the session URL |
| `400` | the offer is not usable (no H.264 or supported audio, bad SDP) |
| `401` | wrong or missing token |
| `404` | the name is not configured |
| `409` | someone already publishes to this name |
| `415` | `Content-Type` is not `application/sdp` |

```bash
curl -i -X POST -H 'Content-Type: application/sdp' \
  -H 'Authorization: Bearer change-me' \
  --data-binary @offer.sdp http://127.0.0.1:8083/whip/studio
```

### `DELETE /whip/{name}/{id}`

Stop publishing. `{id}` is the last element of `Location`. Needs the same
token as the POST. `200` on success, `404` for an unknown session.

### `PATCH /whip/{name}/{id}`

Trickle ICE and ICE restart are not supported: `405`.

### `OPTIONS`

CORS preflight, `204`. `Location` is exposed to scripts.

## HLS

| Path | Content |
|---|---|
| `GET /hls/{name}/index.m3u8` | media playlist |
| `GET /hls/{name}/init.mp4` | fMP4 init segment |
| `GET /hls/{name}/seg/{n}.m4s` | segment `n` |
| `GET /hls/{name}/part/{n}.{p}.m4s` | LL-HLS part `p` of segment `n` |

Everything answers `404` while the stream is not live. The first playlist
request after a publisher connects waits for the first complete segment.
With `part_duration` the playlist supports blocking reloads
(`?_HLS_msn=&_HLS_part=`) and preload hints.

```bash
ffplay http://127.0.0.1:8083/hls/studio/index.m3u8
```

## Status

### `GET /api/streams`

```json
[
  {"name": "demo", "live": false, "hls": "/hls/demo/index.m3u8", "whip": "/whip/demo"},
  {"name": "studio", "live": true, "codecs": "avc1.42e01f,opus",
   "since": "2026-12-06T21:00:00Z", "hls": "/hls/studio/index.m3u8", "whip": "/whip/studio"}
]
```

`codecs` is ready for a master playlist's `CODECS` or
`MediaSource.isTypeSupported`.

## Pages

| Path | Page |
|---|---|
| `/` | redirects to the first stream's player |
| `/stream/player/{name}` | HLS player (native HLS in Safari, hls.js elsewhere); `?embed=1` for an iframe |
| `/stream/publish/{name}` | browser WHIP publisher (camera or screen) |
| `/grid` | all streams on one page |
