[English](README.md) · **Русский** · [简体中文](README.zh-CN.md) · [Español](README.es.md) · [Português (Brasil)](README.pt-BR.md) · [Deutsch](README.de.md) · [Français](README.fr.md)

# WHIPtoHLS

[![Go 1.26.0](https://img.shields.io/badge/Go-1.26.0-007d9c)](go.mod) [![MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

[Руководство](doc/guide.md) · [API](doc/api.md) · [Конфигурация](config.json) · [Compose](doc/compose.yaml) · [Сборка из исходников](go.mod)

**Путь медиаданных** · WHIP → HLS · H.264 · Opus

Публикуйте из браузера или OBS. Для низкой задержки задайте part_duration.

WHIP-клиент публикует поток, браузеры смотрят его по HLS. Один небольшой
бинарный файл на Go, без ffmpeg, без GStreamer и без перекодирования:
H.264 и Opus, которые OBS или браузер шлют по WebRTC, перепаковываются в
fMP4 HLS как есть.

<p align="center">
  <img src="doc/img/desktop-player.jpg" alt="Плеер в браузере на компьютере" width="74%">
  &nbsp;
  <img src="doc/img/mobile-player.jpg" alt="Плеер на телефоне" width="22%">
</p>

- **Любой WHIP-клиент.** OBS 30+, вкладка браузера (встроенная страница
  публикации), GStreamer `whipsink` — всё, что говорит на
  [RFC 9725](https://www.rfc-editor.org/rfc/rfc9725).
- **Любой HLS-плеер.** Safari и iOS нативно, остальные браузеры через
  встроенный плеер на hls.js, VLC, ffplay, Smart TV, CDN.
- **Веб-интерфейс.** Список потоков с индикаторами live, плеер, все потоки
  на одной странице и страница публикации камеры или экрана из браузера.
- **Low-Latency HLS** с `part_duration`, обычный HLS без него.
- **Токен на каждый поток.** `Authorization: Bearer` на WHIP POST и DELETE.
- **Маленький.** Один статический бинарник со встроенным интерфейсом, без cgo.

| Руководство | API |
|---|---|
| [OBS, браузер, GStreamer, веб-интерфейс, сеть, проблемы](doc/guide.ru.md) | [WHIP и HLS с примерами](doc/api.md) |

## Быстрый старт

Нужен Go 1.26 или новее.

```bash
git clone https://github.com/deepch/WHIPtoHLS
cd WHIPtoHLS
go run .
```

Откройте <http://127.0.0.1:8083/stream/publish/demo>, нажмите **Start
publishing** и разрешите камеру, затем откройте
<http://127.0.0.1:8083/stream/player/demo> в другой вкладке.

Из OBS: *Настройки → Трансляция → Сервис: WHIP*, сервер
`http://127.0.0.1:8083/whip/demo`, Bearer-токен пустой (или `token`
потока). В *Выводе* выберите x264 или аппаратный кодер H.264.

Плейлист `http://127.0.0.1:8083/hls/demo/index.m3u8` играет любой
HLS-плеер.

Веб-интерфейс встроен в бинарный файл, поэтому собранный бинарник
запускается из любого каталога:

```bash
CGO_ENABLED=0 go build -o whiptohls .
./whiptohls -config /etc/whiptohls.json
```

Docker:

```bash
docker build -t whiptohls .
docker run --network host -v $PWD/config.json:/app/config.json whiptohls
```

Медиа WebRTC приходит на UDP-порты, выбираемые во время работы, поэтому в
Docker используйте `--network host` или переведите всех публикующих на один
порт через `webrtc_port`, опубликуйте его
(`-p 8443:8443/udp -p 8443:8443/tcp`) и укажите IP хоста в `ice_candidates`.

## Как это работает

```mermaid
flowchart LR
    obs["OBS / браузер<br/>WHIP-клиент"] -- "POST /whip/{name}<br/>SDP offer → answer" --> whip["vdk format/whip<br/>WebRTC → av.Packet"]
    obs -- "RTP по SRTP" --> whip
    whip --> hls["vdk format/hls<br/>fMP4-сегменты"]
    hls -- "GET /hls/{name}/index.m3u8" --> b1["браузер"]
    hls --> b2["плеер / CDN"]
```

1. Публикующий отправляет SDP offer на `POST /whip/{name}`. Сервер
   проверяет имя и токен и отвечает `201 Created` с SDP answer и
   `Location` сессии.
2. Когда ICE соединился и первый ключевой кадр принёс SPS и PPS, для потока
   создаётся HLS-муксер, и поток становится live.
3. Каждый пакет уходит в муксер без изменений. Сегмент заканчивается на
   первом ключевом кадре после `segment_duration`. Сервер раз в сегмент
   просит у публикующего ключевой кадр (RTCP PLI) — браузерам это нужно;
   OBS шлёт их и сам по *Интервалу ключевых кадров*.
4. Если публикующий меняет разрешение (новый SPS), запускается новый
   муксер с новым init-сегментом, и плееры перезагружают поток.
5. Плееры загружают `/hls/{name}/index.m3u8`. Пока никто не публикует,
   плейлист отвечает `404`.
6. DELETE на URL сессии, закрытая вкладка или оборванное соединение
   завершают публикацию; имя снова свободно.

Код состоит из трёх пакетов:

| Пакет | Задача |
|---|---|
| `internal/config` | `config.json`: разбор, значения по умолчанию, проверка |
| `internal/stream` | один публикующий на поток, пакеты → муксер vdk `format/hls`, новый муксер при смене кодека |
| `internal/server` | страницы, маршруты WHIP и токены (vdk `format/whip`), маршруты HLS, CORS |
| `web` | шаблоны, JS плеера и публикации, Tailwind CSS (исходник в `tools/tailwind`) |

`main.go` связывает их вместе и обрабатывает флаги и завершение работы.
vdk `format/whip` превращает WebRTC в `av.Packet`, vdk `format/hls` —
пакеты в fMP4 HLS и LL-HLS.

## Настройка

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

| Ключ | Значение |
|---|---|
| `http_port` | адрес, `":8083"` или `"127.0.0.1:8083"` |
| `ice_servers` | STUN/TURN-серверы для сбора кандидатов; список целиком |
| `ice_candidates` | публичные IP вместо локальных (1:1 NAT, Docker, облачная VM) |
| `webrtc_port` | все публикующие на одном порту, UDP и TCP (ICE-TCP); исключает диапазон |
| `webrtc_port_min/max` | диапазон UDP-портов для медиа |
| `segment_duration` | минимальная длина сегмента, секунды (0.5–30) |
| `part_duration` | длина части LL-HLS, секунды; 0 — обычный HLS |
| `cross_origin_domains` | разрешённые CORS-источники; пусто — любые |
| `any_stream` | принимать любое имя, а не только из `streams`; их защищает `token` |
| `streams.{name}.token` | Bearer-токен потока; пусто — открыт |

Имена: буквы, цифры, `-`, `_` и `.`. О неизвестных ключах сообщается при
запуске. Без файла конфигурации бинарник берёт флаги (`-listen`, `-token`,
`-ice_server`) и принимает любое имя потока.

## Ограничения

- Видео только H.264: HLS не переносит VP8. Страница публикации в браузере
  просит H.264 и постоянное разрешение; в OBS выберите кодер H.264. Opus проходит как есть, G.711
  отбрасывается (fMP4 HLS его не переносит).
- Один публикующий на имя; второй получает `409 Conflict`, пока первый не
  уйдёт.
- Без trickle ICE; это поддерживает любой WHIP-клиент.
- Без записи и без перекодирования: одно качество, как шлёт публикующий.

В `web/static/js` встроен hls.js (Apache-2.0).

## Лицензия

MIT

## Локальный запуск · Go 1.26.0+

Используйте свой тестовый источник. Храните пароли вне рабочей копии. Запускайте по одному серверу. Передавайте H.264 через страницу публикации или OBS.

```sh
git clone https://github.com/deepch/WHIPtoHLS.git
cd WHIPtoHLS
go run . -config config.json
```

### Конфигурация · [config.json](config.json)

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

Откройте страницу ниже. Если нет изображения, проверьте первый ключевой кадр, поддержку кодека и правила брандмауэра.

<http://127.0.0.1:8083/stream/publish/demo> · [API](doc/api.md) `POST /whip/demo`

Выберите H.264 с коротким интервалом ключевых кадров. Для WebRTC проверьте ICE, даже если HTTP работает.

<http://127.0.0.1:8083/stream/player/demo> · `GET /hls/demo/index.m3u8`

### Docker Compose · Linux

Соберите образ локально. Пример Compose использует сеть хоста в Linux. Работайте в частной сети.

```sh
docker compose -f doc/compose.yaml up --build
```

В контейнере локальный адрес ведёт в сам контейнер. Для источника на хосте укажите доступный адрес в отдельной копии конфигурации.

Для сети bridge задайте эти поля в server и укажите доступный адрес хоста в ice_candidates. `webrtc_port=8443`.

```sh
docker build -t whiptohls:local .
docker run --rm -p 8083:8083 -p 8443:8443/udp -p 8443:8443/tcp -v "$PWD/config.json:/app/config.json:ro" whiptohls:local
```

### Разработка

```sh
go test -short ./...
python3 .github/check_docs.py
```

Связанные проекты · [RTSPtoWeb](https://github.com/deepch/RTSPtoWeb) · [RTSPtoWebRTC](https://github.com/deepch/RTSPtoWebRTC) · [vdk](https://github.com/deepch/vdk) · [MIT](LICENSE)
