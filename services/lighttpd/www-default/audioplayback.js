(() => {
  const MIME = 'audio/mp4; codecs="flac"';
  // Resolve once while this script is executing, in both default and beta pages.
  const WORKER_URL = new URL('audio-ws-worker.js', document.currentScript.src).href;

  const MAX_QUEUE_BYTES     = 2 * 1024 * 1024;
  const DROP_ON_BYTES       = 1.6 * 1024 * 1024;
  const RESUME_ON_BYTES     = 0.8 * 1024 * 1024;

  const TRIM_INTERVAL_MS    = 5000;
  const KEEP_TAIL_SEC       = 0.20;
  const TRIM_AFTER_SEC      = 4.0;

  // Keep a steady reservoir instead of repeatedly speeding up or seeking near live.
  // Measure playable media time: initialization packets do not count as sound.
  const RESERVOIR_SEC       = 1.0;
  const MAX_BUFFER_SEC      = 2.0;

  let isAudioEnabled = true;
  let audioVolume = 1.0;

  let audioEl = null;
  let mediaSource = null;
  let sourceBuffer = null;

  let worker = null;
  let socketOpen = false;
  let queue = [];
  let queueBytes = 0;
  let appending = false;
  let dropRequested = false;

  let started = false;
  let trimmingTimer = null;
  let recoveryTimer = null;
  let generation = 0;
  let holding = true;
  let mediaURL = null;

  let audioCtx = null;

  function log(){ /* console.log.apply(console, ['[Audio]', ...arguments]); */ }

  window.setAudioEnabled = function(enabled) {
    isAudioEnabled = (typeof enabled === 'boolean') ? enabled : (enabled !== 'false');
  };
  window.setAudioVolume = function(volume) {
    audioVolume = Math.max(0, Math.min(1, Number(volume)));
    if (audioEl) audioEl.volume = audioVolume;
  };
  window.getAudioEnabled = function() { return isAudioEnabled; };

  window.primeAudioFromGesture = function primeAudioFromGesture() {
    try {
      ensureAudioEl();
      resumeAudioContextIfNeeded();
      audioEl.play().catch(()=>{});
      if (holding || !started) audioEl.pause();
    } catch(_) {}
  };

  window.startAudioPlayback = function () {
    if (started || !isAudioEnabled || !window.audioWebsocketUrl) return;
    started = true;
    startAudio();
  };

  window.stopAudioPlayback = function () {
    started = false;
    stopAudio();
  };

  function ensureAudioEl() {
    if (audioEl) return audioEl;

    audioEl = document.createElement('audio');
    audioEl.playsInline = true;
    audioEl.autoplay = false;
    audioEl.controls = false;
    audioEl.muted = false;
    audioEl.crossOrigin = "anonymous";
    audioEl.volume = audioVolume;
    document.body.appendChild(audioEl);

    window.__liveAudioEl = audioEl;
    try { window.dispatchEvent(new CustomEvent('audio-el-created')); } catch {}

    audioEl.addEventListener('waiting', () => {
      if (!started || audioEl.seeking || getBufferedRemain() > 0.1) return;
      holding = true;
      audioEl.pause();
    });
    audioEl.addEventListener('error', () => {
      recoverPipelineSoon();
    });

    return audioEl;
  }

  function ensureAudioContext() {
    if (audioCtx) return audioCtx;
    const Ctx = window.AudioContext || window.webkitAudioContext;
    if (!Ctx) return null;
    audioCtx = new Ctx();
    return audioCtx;
  }

  function resumeAudioContextIfNeeded() {
    const ctx = ensureAudioContext();
    if (ctx && ctx.state === 'suspended') {
      ctx.resume().catch(()=>{});
    }
  }

  function setupMSE() {
    holding = true;
    const ms = mediaSource = new MediaSource();
    const el = ensureAudioEl();
    el.pause();
    mediaURL = URL.createObjectURL(ms);
    el.src = mediaURL;
    el.load();

    ms.addEventListener('sourceopen', () => {
      if (!started || mediaSource !== ms || sourceBuffer) return;
      try { ms.duration = Infinity; } catch(_){}
      try {
        const sb = sourceBuffer = ms.addSourceBuffer(MIME);
        sb.mode = 'sequence';

        sb.addEventListener('updateend', () => {
          if (!started || sourceBuffer !== sb) return;
          maintainReservoir();
          processQueue();
          maybeTrimOld();
        });
        sb.addEventListener('error', (e) => {
          if (!started || sourceBuffer !== sb) return;
          log('SourceBuffer error', e);
          recoverPipelineSoon();
        });
      } catch (e) {
        log('addSourceBuffer failed', e);
        recoverPipelineSoon();
        return;
      }

      if (trimmingTimer) clearInterval(trimmingTimer);
      trimmingTimer = setInterval(() => {
        if (!started || mediaSource !== ms) return;
        maintainReservoir();
        maybeTrimOld();
      }, TRIM_INTERVAL_MS);
      processQueue();
    });

    mediaSource.addEventListener('sourceended', () => log('MediaSource ended'));
    mediaSource.addEventListener('sourceclose', () => log('MediaSource closed'));
  }

  function destroyMSE() {
    // Invalidate listener closures before abort/endOfStream can dispatch events.
    const oldSource = mediaSource;
    const oldBuffer = sourceBuffer;
    mediaSource = null;
    sourceBuffer = null;
    try {
      if (oldBuffer && oldSource && oldSource.readyState === 'open') {
        try { oldBuffer.abort(); } catch {}
        try { oldSource.removeSourceBuffer(oldBuffer); } catch {}
      }
      if (oldSource && oldSource.readyState === 'open') {
        try { oldSource.endOfStream(); } catch {}
      }
    } catch {}
    if (mediaURL) { URL.revokeObjectURL(mediaURL); mediaURL = null; }

    try {
      if (audioEl) {
        audioEl.pause();
        audioEl.removeAttribute('src');
        audioEl.load();
      }
    } catch {}
  }

  function startWorker(url) {
    if (worker) { try { worker.terminate(); } catch {} worker = null; }
    const activeWorker = worker = new Worker(WORKER_URL);
    let opened = false;
    worker.onmessage = (e) => {
      if (!started || worker !== activeWorker) return;
      const { type } = e.data || {};
      if (type === 'open') {
        socketOpen = true;
        if (opened) {
          // A reconnect brings a new initialization segment and sequence timeline.
          queue.length = 0;
          queueBytes = 0;
          appending = false;
          setWorkerDropMode(false);
          destroyMSE();
          setupMSE();
        }
        opened = true;
      } else if (type === 'close') {
        socketOpen = false;
        holding = true;
        audioEl?.pause();
      } else if (type === 'data') {
        const ab = e.data.buf;
        if (ab && ab.byteLength) enqueue(new Uint8Array(ab));
        processQueue();
      } else if (type === 'error') {
        log('WS worker error:', e.data.message);
      }
    };
    worker.postMessage({ type: 'start', url });
  }

  function stopWorker() {
    socketOpen = false;
    if (!worker) return;
    try { worker.postMessage({ type: 'stop' }); worker.terminate(); } catch {}
    worker = null;
  }

  function setWorkerDropMode(drop) {
    if (!worker) return;
    if (drop === dropRequested) return;
    dropRequested = drop;
    try { worker.postMessage({ type: 'drop', drop }); } catch {}
  }

  function enqueue(u8) {
    while (queueBytes + u8.byteLength > MAX_QUEUE_BYTES && queue.length) {
      const old = queue.shift();
      queueBytes -= old.byteLength;
    }
    if (u8.byteLength > MAX_QUEUE_BYTES) return;

    queue.push(u8);
    queueBytes += u8.byteLength;

    if (queueBytes >= DROP_ON_BYTES) setWorkerDropMode(true);
    else if (queueBytes <= RESUME_ON_BYTES) setWorkerDropMode(false);
  }

  function processQueue() {
    if (!sourceBuffer || sourceBuffer.updating || appending) return;
    if (queue.length === 0) return;
    appending = true;

    const seg = queue.shift();
    queueBytes -= seg.byteLength;

    try {
      sourceBuffer.appendBuffer(seg);
    } catch (e) {
      queue.unshift(seg);
      queueBytes += seg.byteLength;
      appending = false;
      log('appendBuffer failed:', e);
      recoverPipelineSoon();
      return;
    }
    appending = false;

    if (queueBytes <= RESUME_ON_BYTES) setWorkerDropMode(false);
  }

  function getBufferedRemain() {
    if (!sourceBuffer || !audioEl) return 0;
    const b = sourceBuffer.buffered;
    if (!b || b.length === 0) return 0;
    const ct = audioEl.currentTime;
    // A later disjoint range is not a reservoir available at the playhead.
    for (let i = 0; i < b.length; i++) {
      if (ct >= b.start(i) && ct <= b.end(i)) return b.end(i) - ct;
    }
    return 0;
  }

  function maybeTrimOld() {
    if (!sourceBuffer || sourceBuffer.updating || !audioEl) return;
    const b = sourceBuffer.buffered;
    if (!b || b.length === 0) return;

    // Removing keeps the buffer busy, so do it now and then rather than after every append.
    const ct = audioEl.currentTime;
    const start0 = b.start(0);
    if (ct - start0 <= TRIM_AFTER_SEC) return;

    const removeEnd = Math.max(ct - KEEP_TAIL_SEC, start0);
    if (removeEnd > start0 + 0.001) {
      try { sourceBuffer.remove(start0, removeEnd); } catch {}
    }
  }

  function maintainReservoir() {
    if (!started || !socketOpen || !sourceBuffer || !audioEl) return;
    const remain = getBufferedRemain();
    // Only an exceptional backlog warrants a jump; never chase ordinary jitter.
    if (remain > MAX_BUFFER_SEC) {
      try { audioEl.currentTime += remain - RESERVOIR_SEC; } catch {}
    }
    if (holding && remain >= RESERVOIR_SEC) {
      holding = false;
      audioEl.play().catch(()=>{});
    }
  }

  function recoverPipelineSoon() {
    if (!started || recoveryTimer !== null) return;
    const pendingGeneration = generation;
    recoveryTimer = setTimeout(() => {
      if (!started || pendingGeneration !== generation) return;
      recoveryTimer = null;
      stopAudio();
      startAudio();
    }, 800);
  }

  function startAudio() {
    if (!isAudioEnabled) { log('audio disabled'); return; }
    if (!window.audioWebsocketUrl) { log('no audioWebsocketUrl'); return; }

    resumeAudioContextIfNeeded();
    setupMSE();
    startWorker(window.audioWebsocketUrl);

    setupMediaSession();
  }

  function stopAudio() {
    generation++;
    if (recoveryTimer !== null) { clearTimeout(recoveryTimer); recoveryTimer = null; }
    holding = true;
    if (trimmingTimer) { clearInterval(trimmingTimer); trimmingTimer = null; }
    stopWorker();
    destroyMSE();

    queue.length = 0;
    queueBytes = 0;
    dropRequested = false;
    appending = false;

    teardownMediaSession();
  }

  let mediaRotateTimer = null;
  function setupMediaSession() {
    if (!('mediaSession' in navigator)) return;
    try {
      navigator.mediaSession.metadata = new MediaMetadata({
        title: 'Lossless Audio - Tesla Android',
        artist: 'Live',
        album: 'TeslaAndroid'
      });
      navigator.mediaSession.setActionHandler('play',  () => {
        if (started && !holding) audioEl?.play().catch(()=>{});
        navigator.mediaSession.playbackState = 'playing';
      });
      navigator.mediaSession.setActionHandler('pause', () => { audioEl?.pause(); navigator.mediaSession.playbackState = 'paused';  });
      navigator.mediaSession.playbackState = 'playing';

      if (mediaRotateTimer) clearInterval(mediaRotateTimer);
      mediaRotateTimer = setInterval(() => {
        navigator.mediaSession.metadata = new MediaMetadata({
          title: 'Lossless Audio | Tesla Android',
          artist: 'Live',
          album: 'TeslaAndroid'
        });
      }, 60000);
    } catch(_) {}
  }

  function teardownMediaSession() {
    if (!('mediaSession' in navigator)) return;
    try {
      navigator.mediaSession.playbackState = 'none';
      if (mediaRotateTimer) { clearInterval(mediaRotateTimer); mediaRotateTimer = null; }
    } catch(_) {}
  }
})();