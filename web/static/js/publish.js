// WHIPtoHLS browser publisher: a minimal WHIP client. Sends the camera or
// the screen to POST /whip/{name} as H.264 (HLS carries no VP8) and Opus,
// and ends the session with DELETE.
(() => {
  const $ = (id) => document.getElementById(id);
  const stage = $('stage');
  const logBox = $('log');
  const endpoint = '/whip/' + encodeURIComponent(window.STREAM);
  let pc = null;
  let media = null;
  let session = null;
  let token = '';
  let stats = null;

  const log = (msg) => {
    logBox.textContent += new Date().toLocaleTimeString() + '  ' + msg + '\n';
    logBox.scrollTop = logBox.scrollHeight;
  };
  const pill = (id, text) => {
    $(id).textContent = text;
    $(id).classList.toggle('hidden', !text);
  };

  // state: idle | connecting | live | error
  const STATES = {
    idle: { dot: 'bg-slate-400', text: 'NOT PUBLISHING' },
    connecting: { dot: 'bg-amber-400', text: 'CONNECTING' },
    live: { dot: 'bg-red-500 animate-pulse', text: 'ON AIR' },
    error: { dot: 'bg-slate-400', text: 'NOT PUBLISHING' },
  };
  const setState = (state) => {
    stage.dataset.state = state;
    $('badge-dot').className = 'size-1.5 rounded-full ' + STATES[state].dot;
    $('badge-text').textContent = STATES[state].text;
    const busy = state === 'connecting' || state === 'live';
    $('btn-go').classList.toggle('hidden', busy);
    $('btn-stop').classList.toggle('hidden', !busy);
    $('btn-stop').disabled = !busy;
    $('source').disabled = busy;
  };

  const headers = (extra) => {
    const h = Object.assign({}, extra);
    if (token) h.Authorization = 'Bearer ' + token;
    return h;
  };

  // The offer carries every candidate: this client does not trickle.
  const gathered = (conn) => new Promise((resolve) => {
    if (conn.iceGatheringState === 'complete') return resolve();
    const t = setTimeout(resolve, 2000);
    conn.addEventListener('icegatheringstatechange', () => {
      if (conn.iceGatheringState === 'complete') { clearTimeout(t); resolve(); }
    });
  });

  // Outgoing bitrate and codec, once a second.
  function watchStats(conn) {
    clearInterval(stats);
    let last = null;
    stats = setInterval(async () => {
      if (conn !== pc) return clearInterval(stats);
      let bytes = 0;
      const report = await conn.getStats();
      report.forEach((r) => {
        if (r.type !== 'outbound-rtp' || r.kind !== 'video') return;
        bytes += r.bytesSent || 0;
        const c = r.codecId && report.get(r.codecId);
        if (c) pill('codec', c.mimeType.replace('video/', ''));
        if (r.frameWidth) pill('res', r.frameWidth + '×' + r.frameHeight);
      });
      const now = performance.now();
      if (last && now > last.t && bytes >= last.bytes) {
        const mbps = ((bytes - last.bytes) * 8) / ((now - last.t) * 1000);
        pill('rate', mbps >= 1 ? mbps.toFixed(1) + ' Mb/s' : Math.round(mbps * 1000) + ' kb/s');
      }
      last = { bytes, t: now };
    }, 1000);
  }

  // The HLS init segment has the first SPS only, so the picture size must
  // not change mid-stream: ask the encoder to drop frames, not pixels.
  function keepResolution(sender) {
    try {
      const p = sender.getParameters();
      p.degradationPreference = 'maintain-resolution';
      if (p.encodings && p.encodings[0]) p.encodings[0].maxBitrate = 2500000;
      sender.setParameters(p).catch((e) => log('encoder settings: ' + e.message));
    } catch (e) { log('encoder settings: ' + e.message); }
  }

  async function start() {
    token = $('token') ? $('token').value.trim() : '';
    const source = $('source').value;
    setState('connecting');
    try {
      log('opening the ' + source);
      media = source === 'screen'
        ? await navigator.mediaDevices.getDisplayMedia({ video: true, audio: true })
        : await navigator.mediaDevices.getUserMedia({ video: { width: 1280, height: 720 }, audio: true });
      $('preview').srcObject = media;

      const conn = new RTCPeerConnection();
      pc = conn;
      for (const track of media.getTracks()) {
        const tr = conn.addTransceiver(track, { direction: 'sendonly', streams: [media] });
        if (track.kind === 'video' && tr.setCodecPreferences && window.RTCRtpSender && RTCRtpSender.getCapabilities) {
          const caps = RTCRtpSender.getCapabilities('video').codecs;
          const h264 = caps.filter((c) => c.mimeType.toLowerCase() === 'video/h264');
          if (!h264.length) throw new Error('this browser cannot send H.264');
          tr.setCodecPreferences(h264);
        }
        if (track.kind === 'video') keepResolution(tr.sender);
        track.addEventListener('ended', () => stop('the ' + track.kind + ' source ended'));
      }
      conn.onconnectionstatechange = () => {
        if (conn !== pc) return;
        log('webrtc ' + conn.connectionState);
        if (conn.connectionState === 'connected') setState('live');
        if (conn.connectionState === 'failed') fail('WebRTC connection failed');
      };
      await conn.setLocalDescription(await conn.createOffer());
      await gathered(conn);

      log('POST ' + endpoint);
      const r = await fetch(endpoint, {
        method: 'POST',
        headers: headers({ 'Content-Type': 'application/sdp' }),
        body: conn.localDescription.sdp,
      });
      const body = await r.text();
      if (r.status !== 201) throw new Error(r.status + ' ' + body.trim());
      session = new URL(r.headers.get('Location'), location.href).href;
      log('201 Created, session ' + session.split('/').pop());
      await conn.setRemoteDescription({ type: 'answer', sdp: body });
      for (const s of conn.getSenders()) if (s.track && s.track.kind === 'video') keepResolution(s);
      watchStats(conn);
    } catch (e) {
      fail(String(e.message || e));
    }
  }

  function teardown() {
    if (session) {
      fetch(session, { method: 'DELETE', headers: headers(), keepalive: true }).catch(() => {});
      log('DELETE session');
      session = null;
    }
    clearInterval(stats);
    if (pc) { pc.close(); pc = null; }
    if (media) { media.getTracks().forEach((t) => t.stop()); media = null; }
    $('preview').srcObject = null;
    for (const id of ['res', 'codec', 'rate']) pill(id, '');
  }

  function stop(why) {
    if (why) log(why);
    teardown();
    setState('idle');
  }

  function fail(why) {
    log('error: ' + why);
    teardown();
    $('error-text').textContent = why;
    setState('error');
  }

  $('form').addEventListener('submit', (e) => { e.preventDefault(); start(); });
  $('btn-stop').addEventListener('click', () => stop('stopped'));
  addEventListener('pagehide', () => teardown());
  setState('idle');
})();
