[English](README.md) · [Русский](README.ru.md) · [简体中文](README.zh-CN.md) · [Español](README.es.md) · [Português (Brasil)](README.pt-BR.md) · [Deutsch](README.de.md) · **Français**

# WHIPtoHLS

[![Go 1.26.0](https://img.shields.io/badge/Go-1.26.0-007d9c)](go.mod) [![MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

[Guide](doc/guide.md) · [API](doc/api.md) · [Configuration](config.json) · [Compose](doc/compose.yaml) · [Compilation locale](go.mod)

**Flux multimédia** · WHIP → HLS · H.264 · Opus

Publiez depuis le navigateur ou OBS. Réglez part_duration pour réduire la latence.

<p align="center">
  <img src="doc/img/desktop-player.jpg" alt="Player in a desktop browser" width="74%">
  &nbsp;
  <img src="doc/img/mobile-player.jpg" alt="Player on a phone" width="22%">
</p>

## Démarrage local · Go 1.26.0+

Utilisez votre propre source de test. Conservez les identifiants hors du dépôt. Lancez un seul serveur à la fois. Envoyez H.264 depuis le navigateur ou OBS.

```sh
git clone https://github.com/deepch/WHIPtoHLS.git
cd WHIPtoHLS
go run . -config config.json
```

### Configuration · [config.json](config.json)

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

Ouvrez la page ci-dessous. Si l’image reste noire, vérifiez la première image clé, le codec et le pare-feu.

<http://127.0.0.1:8083/stream/publish/demo> · [API](doc/api.md) `POST /whip/demo`

Utilisez H.264 avec des images clés fréquentes. Pour WebRTC, vérifiez ICE même si HTTP fonctionne.

<http://127.0.0.1:8083/stream/player/demo> · `GET /hls/demo/index.m3u8`

### Docker Compose · Linux

Construisez l’image localement. L’exemple Compose utilise le réseau de l’hôte sous Linux. Utilisez un réseau privé.

```sh
docker compose -f doc/compose.yaml up --build
```

Dans un conteneur, l’adresse de bouclage désigne le conteneur lui-même. Pour une source sur l’hôte, indiquez une adresse accessible dans une copie privée de la configuration.

En mode bridge, ajoutez ces champs dans server et indiquez une adresse accessible de l’hôte dans ice_candidates. `webrtc_port=8443`.

```sh
docker build -t whiptohls:local .
docker run --rm -p 8083:8083 -p 8443:8443/udp -p 8443:8443/tcp -v "$PWD/config.json:/app/config.json:ro" whiptohls:local
```

### Développement

```sh
go test -short ./...
python3 .github/check_docs.py
```

Projets associés · [RTSPtoWeb](https://github.com/deepch/RTSPtoWeb) · [RTSPtoWebRTC](https://github.com/deepch/RTSPtoWebRTC) · [vdk](https://github.com/deepch/vdk) · [MIT](LICENSE)
