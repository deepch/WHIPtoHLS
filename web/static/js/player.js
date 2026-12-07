// WHIPtoHLS player. Plays /hls/{name}/index.m3u8 with hls.js, or natively
// in Safari. The playlist exists only while someone publishes, so the
// player polls until it does and goes back to waiting when it ends.
(() => {
  const $ = (id) => document.getElementById(id);
  const video = $('video');
  const stage = $('stage');
  const logBox = $('log');
  const name = window.STREAM;
  const src = '/hls/' + encodeURIComponent(name) + '/index.m3u8';
  let hls = null;
  let retry = null;

  const log = (msg) => {
    if (!logBox) return;
    logBox.textContent += new Date().toLocaleTimeString() + '  ' + msg + '\n';
    logBox.scrollTop = logBox.scrollHeight;
  };

  const pill = (id, text) => {
    $(id).textContent = text;
    $(id).classList.toggle('hidden', !text);
  };

  // state: waiting | loading | live
  const STATES = {
    waiting: { dot: 'bg-slate-400', text: 'OFFLINE' },
    loading: { dot: 'bg-amber-400', text: 'CONNECTING' },
    live: { dot: 'bg-red-500 animate-pulse', text: 'LIVE' },
  };
  const setState = (state) => {
    if (stage.dataset.state === state) return;
    stage.dataset.state = state;
    $('badge-dot').className = 'size-1.5 rounded-full ' + STATES[state].dot;
    $('badge-text').textContent = STATES[state].text;
    if (state !== 'live') { pill('latency', ''); pill('res', ''); }
  };

  const native = !(window.Hls && Hls.isSupported()) && video.canPlayType('application/vnd.apple.mpegurl');
  pill('engine', native ? 'native HLS' : 'hls.js');

  function stop() {
    if (hls) { hls.destroy(); hls = null; }
    video.removeAttribute('src');
    video.load();
  }

  async function waitLive() {
    clearTimeout(retry);
    try {
      const r = await fetch('/api/streams', { cache: 'no-store' });
      const s = (await r.json()).find((x) => x.name === name);
      if (s && s.live) {
        pill('codecs', s.codecs);
        return start();
      }
    } catch { /* server restarting */ }
    setState('waiting');
    retry = setTimeout(waitLive, 2000);
  }

  function ended(why) {
    log(why + ', waiting for the publisher');
    stop();
    setState('waiting');
    clearTimeout(retry);
    retry = setTimeout(waitLive, 1000);
  }

  function start() {
    setState('loading');
    log('publisher is live, loading ' + src);
    if (native) {
      video.src = src;
    } else if (window.Hls && Hls.isSupported()) {
      hls = new Hls({ lowLatencyMode: true, liveDurationInfinity: true, backBufferLength: 30 });
      hls.on(Hls.Events.MANIFEST_PARSED, (_, d) => log('playlist, ' + d.levels.length + ' level(s)'));
      hls.on(Hls.Events.ERROR, (_, d) => {
        if (d.fatal) ended('hls.js: ' + d.details);
      });
      hls.loadSource(src);
      hls.attachMedia(video);
    } else {
      log('this browser cannot play HLS');
      return;
    }
    video.play().catch(() => {});
  }

  for (const ev of ['playing', 'loadeddata']) video.addEventListener(ev, () => { setState('live'); });
  video.addEventListener('error', () => { if (native) ended('playback error'); });
  video.addEventListener('resize', () => {
    if (video.videoWidth) pill('res', video.videoWidth + '×' + video.videoHeight);
  });

  // Distance to the live edge, once a second.
  setInterval(() => {
    if (stage.dataset.state !== 'live') return;
    let lat = hls && hls.latency;
    if (!lat && video.seekable.length) lat = video.seekable.end(video.seekable.length - 1) - video.currentTime;
    if (lat > 0) pill('latency', lat.toFixed(1) + ' s behind live');
  }, 1000);

  $('btn-unmute').addEventListener('click', () => {
    video.muted = !video.muted;
    $('snd-on').classList.toggle('hidden', video.muted);
    $('snd-off').classList.toggle('hidden', !video.muted);
  });
  $('btn-full').addEventListener('click', () => {
    if (document.fullscreenElement) document.exitFullscreen();
    else if (stage.requestFullscreen) stage.requestFullscreen();
    else if (video.webkitEnterFullscreen) video.webkitEnterFullscreen(); // iOS Safari
  });
  $('btn-pip').addEventListener('click', () => {
    if (document.pictureInPictureElement) document.exitPictureInPicture();
    else if (video.requestPictureInPicture) video.requestPictureInPicture().catch((e) => log('pip: ' + e.message));
  });
  video.addEventListener('dblclick', () => $('btn-full').click());

  waitLive();
})();
