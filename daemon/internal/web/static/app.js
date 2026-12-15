(() => {
  "use strict";

  const $ = (id) => document.getElementById(id);

  const videoEl = $("video");
  const overlayEl = $("video-overlay");
  const overlaySpinner = $("overlay-spinner");
  const overlayMsg = $("overlay-msg");
  const btnOverlayConnect = $("btn-overlay-connect");
  const btnPower = $("btn-power");
  const powerLabel = $("power-label");
  const statusPill = $("status-pill");
  const statusText = $("status-text");
  const hudDot = $("hud-dot");
  const hudLatency = $("hud-latency");
  const toastEl = $("toast");

  let isPaused = false;
  let videoReconnectTimer = null;

  let toastTimer = null;
  function showToast(msg) {
    toastEl.textContent = msg;
    toastEl.classList.add("show");
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => toastEl.classList.remove("show"), 2000);
  }

  // Clock HUD
  setInterval(() => {
    const now = new Date();
    $("hud-clock").textContent = now.toLocaleTimeString("pt-BR", { hour12: false });
  }, 500);

  // =========================================================
  // 1. Live MSE fMP4 Video Stream over WebSocket (/ws/video)
  // =========================================================
  let videoWS = null;
  let mediaSource = null;
  let sourceBuffer = null;
  let appendQueue = [];
  let mseOpen = false;
  let currentMime = "";

  function resetMSE(mime) {
    appendQueue = [];
    sourceBuffer = null;
    mseOpen = false;
    currentMime = mime;

    if (mediaSource && mediaSource.readyState === "open") {
      try { mediaSource.endOfStream(); } catch (_) {}
    }

    if (!("MediaSource" in window) || !MediaSource.isTypeSupported(mime)) {
      overlayMsg.textContent = `Codec não suportado pelo navegador (${mime})`;
      overlayEl.classList.remove("hidden");
      return;
    }

    mediaSource = new MediaSource();
    videoEl.src = URL.createObjectURL(mediaSource);

    mediaSource.addEventListener("sourceopen", () => {
      try {
        sourceBuffer = mediaSource.addSourceBuffer(mime);
        sourceBuffer.mode = "segments";
        mseOpen = true;
        sourceBuffer.addEventListener("updateend", flushQueue);
        flushQueue();
      } catch (err) {
        console.error("MSE addSourceBuffer error:", err);
      }
    }, { once: true });
  }

  function flushQueue() {
    if (!sourceBuffer || sourceBuffer.updating || appendQueue.length === 0) {
      keepLiveEdge();
      return;
    }
    try {
      const chunk = appendQueue.shift();
      sourceBuffer.appendBuffer(chunk);
      keepLiveEdge();
    } catch (err) {
      console.warn("MSE appendBuffer error, resetting:", err);
      if (currentMime) resetMSE(currentMime);
    }
  }

  function keepLiveEdge() {
    if (!videoEl.buffered || videoEl.buffered.length === 0) return;
    const end = videoEl.buffered.end(videoEl.buffered.length - 1);
    const start = videoEl.buffered.start(0);
    const lag = end - videoEl.currentTime;

    hudLatency.textContent = `Buffer: ${Math.max(0, Math.round(lag * 1000))} ms`;

    // Trim old buffer so memory stays flat forever (daemon tab open 24/7).
    if (sourceBuffer && !sourceBuffer.updating && videoEl.currentTime - start > 12) {
      try {
        sourceBuffer.remove(start, videoEl.currentTime - 4);
      } catch (_) {}
    }

    // Jump to live edge if tab was backgrounded or buffer drifted > 1.2s.
    if (lag > 1.2) {
      videoEl.currentTime = Math.max(0, end - 0.15);
    }
    if (videoEl.paused) {
      videoEl.play().catch(() => {});
    }
    if (videoEl.readyState >= 2) {
      overlayEl.classList.add("hidden");
    }
  }

  function teardownVideoClient() {
    clearTimeout(videoReconnectTimer);
    videoReconnectTimer = null;
    if (videoWS) {
      videoWS.onclose = null;
      try { videoWS.close(); } catch (_) {}
      videoWS = null;
    }
    appendQueue = [];
    sourceBuffer = null;
    mseOpen = false;
    currentMime = "";
    if (mediaSource) {
      if (mediaSource.readyState === "open") {
        try { mediaSource.endOfStream(); } catch (_) {}
      }
      mediaSource = null;
    }
    if (videoEl.src) {
      try { URL.revokeObjectURL(videoEl.src); } catch (_) {}
      videoEl.removeAttribute("src");
      videoEl.load();
    }
    hudLatency.textContent = "Buffer: --";
  }

  function teardownAudioClient() {
    stopTalk();
    listenEnabled = false;
    $("btn-audio").classList.remove("active");
    $("audio-label").textContent = "Ouvir";
    if (audioWS) {
      audioWS.onclose = null;
      try { audioWS.close(); } catch (_) {}
      audioWS = null;
    }
    if (audioCtx) {
      try { audioCtx.close(); } catch (_) {}
      audioCtx = null;
    }
    nextPlayTime = 0;
  }

  function applyPausedUI(paused) {
    isPaused = paused;
    if (paused) {
      teardownVideoClient();
      teardownAudioClient();
      btnPower.classList.add("is-off");
      powerLabel.textContent = "Conectar";
      overlayEl.classList.remove("hidden");
      overlaySpinner.classList.add("hidden");
      overlayMsg.textContent = "Conexão desligada — recursos liberados";
      btnOverlayConnect.classList.remove("hidden");
      statusPill.classList.remove("live", "warn");
      statusPill.classList.add("offline");
      statusText.textContent = "Desligado";
      hudDot.classList.remove("on");
    } else {
      btnPower.classList.remove("is-off");
      powerLabel.textContent = "Desconectar";
      overlaySpinner.classList.remove("hidden");
      btnOverlayConnect.classList.add("hidden");
      if (!videoWS || videoWS.readyState === WebSocket.CLOSED) {
        connectVideoWS();
      }
    }
  }

  function connectVideoWS() {
    if (isPaused) return;
    clearTimeout(videoReconnectTimer);
    if (videoWS) {
      videoWS.onclose = null;
      try { videoWS.close(); } catch (_) {}
    }
    const proto = location.protocol === "https:" ? "wss" : "ws";
    videoWS = new WebSocket(`${proto}://${location.host}/ws/video`);
    videoWS.binaryType = "arraybuffer";

    videoWS.onopen = () => {
      if (!isPaused) overlayMsg.textContent = "Aguardando keyframe H.264…";
    };

    videoWS.onmessage = (ev) => {
      if (isPaused) return;
      if (typeof ev.data === "string") {
        try {
          const msg = JSON.parse(ev.data);
          if (msg.type === "init" && msg.mime) {
            $("hud-stream-info").textContent = `LAN DIRECT · H.264 · ${msg.width}×${msg.height}`;
            resetMSE(msg.mime);
          }
        } catch (_) {}
        return;
      }
      if (!mseOpen && !mediaSource) return;
      appendQueue.push(new Uint8Array(ev.data));
      if (appendQueue.length > 60) {
        // Drop backlog if browser paused decoding.
        appendQueue.splice(0, appendQueue.length - 10);
      }
      flushQueue();
    };

    videoWS.onclose = () => {
      if (isPaused) return;
      overlayEl.classList.remove("hidden");
      overlaySpinner.classList.remove("hidden");
      overlayMsg.textContent = "Reconectando stream…";
      videoReconnectTimer = setTimeout(connectVideoWS, 1500);
    };
  }

  // =========================================================
  // 2. G.711A (A-law) Audio Playback + Push-to-Talk (/ws/audio)
  // =========================================================
  const alawDecodeTable = new Float32Array(256);
  for (let i = 0; i < 256; i++) {
    let v = i ^ 0x55;
    let t = (v & 0x0f) << 4;
    const seg = (v & 0x70) >> 4;
    if (seg === 0) t += 8;
    else if (seg === 1) t += 0x108;
    else t = (t + 0x108) << (seg - 1);
    const sample = (v & 0x80) ? t : -t;
    alawDecodeTable[i] = sample / 32768.0;
  }

  function pcm16ToAlaw(sample) {
    let sign = 0;
    if (sample < 0) {
      sample = -sample;
      if (sample > 32767) sample = 32767;
    } else {
      sign = 0x80;
    }
    let exp = 7;
    for (let mask = 0x4000; (sample & mask) === 0 && exp > 0; exp--, mask >>= 1) {}
    const mantissa = (sample >> (exp === 0 ? 4 : exp + 3)) & 0x0f;
    return (sign | (exp << 4) | mantissa) ^ 0x55;
  }

  let audioWS = null;
  let audioCtx = null;
  let listenEnabled = false;
  let nextPlayTime = 0;

  function ensureAudioWS() {
    if (audioWS && audioWS.readyState === WebSocket.OPEN) return;
    const proto = location.protocol === "https:" ? "wss" : "ws";
    audioWS = new WebSocket(`${proto}://${location.host}/ws/audio`);
    audioWS.binaryType = "arraybuffer";
    audioWS.onmessage = (ev) => {
      if (!listenEnabled || !audioCtx || typeof ev.data === "string") return;
      const bytes = new Uint8Array(ev.data);
      const buf = audioCtx.createBuffer(1, bytes.length, 8000);
      const ch = buf.getChannelData(0);
      for (let i = 0; i < bytes.length; i++) {
        ch[i] = alawDecodeTable[bytes[i]];
      }
      const src = audioCtx.createBufferSource();
      src.buffer = buf;
      src.connect(audioCtx.destination);
      const now = audioCtx.currentTime;
      if (nextPlayTime < now || nextPlayTime > now + 0.35) {
        nextPlayTime = now + 0.04;
      }
      src.start(nextPlayTime);
      nextPlayTime += buf.duration;
    };
    audioWS.onclose = () => {
      if (listenEnabled) setTimeout(ensureAudioWS, 2000);
    };
  }

  function toggleListen() {
    listenEnabled = !listenEnabled;
    const btn = $("btn-audio");
    const lbl = $("audio-label");
    if (listenEnabled) {
      if (!audioCtx) audioCtx = new (window.AudioContext || window.webkitAudioContext)();
      if (audioCtx.state === "suspended") audioCtx.resume();
      ensureAudioWS();
      btn.classList.add("active");
      lbl.textContent = "Ouvindo";
      showToast("Áudio da câmera ativado");
    } else {
      btn.classList.remove("active");
      lbl.textContent = "Ouvir";
    }
  }
  $("btn-audio").addEventListener("click", toggleListen);

  // Push-to-Talk (requires HTTPS or localhost for browser mic API)
  let micStream = null;
  let micProcessor = null;
  let talking = false;

  async function startTalk() {
    if (talking) return;
    if (!navigator.mediaDevices || !navigator.mediaDevices.getUserMedia) {
      showToast("Microfone requer localhost ou HTTPS");
      return;
    }
    try {
      ensureAudioWS();
      if (!audioCtx) audioCtx = new (window.AudioContext || window.webkitAudioContext)();
      if (audioCtx.state === "suspended") await audioCtx.resume();
      micStream = await navigator.mediaDevices.getUserMedia({ audio: true });
      const src = audioCtx.createMediaStreamSource(micStream);
      micProcessor = audioCtx.createScriptProcessor(2048, 1, 1);

      const ratio = audioCtx.sampleRate / 8000;
      let alawBuf = [];

      micProcessor.onaudioprocess = (e) => {
        if (!talking || !audioWS || audioWS.readyState !== WebSocket.OPEN) return;
        const input = e.inputBuffer.getChannelData(0);
        for (let i = 0; i < input.length; i += ratio) {
          const s = Math.max(-1, Math.min(1, input[Math.floor(i)]));
          alawBuf.push(pcm16ToAlaw(Math.round(s * 32767)));
          if (alawBuf.length >= 320) {
            audioWS.send(new Uint8Array(alawBuf.splice(0, 320)));
          }
        }
      };

      src.connect(micProcessor);
      micProcessor.connect(audioCtx.destination);
      talking = true;
      $("btn-talk").classList.add("talking");
      $("talk-label").textContent = "Falando…";
      if (audioWS.readyState === WebSocket.OPEN) {
        audioWS.send(JSON.stringify({ action: "talk_start" }));
      }
    } catch (err) {
      showToast("Permissão de microfone negada");
    }
  }

  function stopTalk() {
    if (!talking) return;
    talking = false;
    $("btn-talk").classList.remove("talking");
    $("talk-label").textContent = "Segure p/ falar";
    if (audioWS && audioWS.readyState === WebSocket.OPEN) {
      audioWS.send(JSON.stringify({ action: "talk_stop" }));
    }
    if (micProcessor) {
      try { micProcessor.disconnect(); } catch (_) {}
      micProcessor = null;
    }
    if (micStream) {
      micStream.getTracks().forEach((t) => t.stop());
      micStream = null;
    }
  }

  const talkBtn = $("btn-talk");
  talkBtn.addEventListener("pointerdown", (e) => { e.preventDefault(); startTalk(); });
  window.addEventListener("pointerup", stopTalk);
  talkBtn.addEventListener("pointercancel", stopTalk);

  // =========================================================
  // 2b. Audio File -> 8kHz Mono G.711A Encoder & Camera Player
  // =========================================================
  const audioInput = $("audio-file-input");
  const audioDropzone = $("audio-dropzone");
  const audioFileNameEl = $("audio-file-name");
  const audioFileMetaEl = $("audio-file-meta");
  const audioGainEl = $("audio-gain");
  const audioGainValEl = $("audio-gain-val");
  const btnPlayFile = $("btn-play-file");
  const btnStopFile = $("btn-stop-file");
  const audioProgWrap = $("audio-progress-wrap");
  const audioProgBar = $("audio-progress-bar");

  let selectedAudioFile = null;
  let decodedMono8k = null; // Float32Array @ 8000 Hz

  audioGainEl.addEventListener("input", (e) => {
    audioGainValEl.textContent = `${Number(e.target.value).toFixed(1)}×`;
  });

  async function loadAudioFile(file) {
    if (!file) return;
    selectedAudioFile = file;
    decodedMono8k = null;
    btnPlayFile.disabled = true;
    audioFileNameEl.textContent = file.name;
    audioFileMetaEl.textContent = "Decodificando e reamostrando para 8kHz…";

    try {
      const arrayBuf = await file.arrayBuffer();
      const tmpCtx = new (window.AudioContext || window.webkitAudioContext)();
      const decoded = await tmpCtx.decodeAudioData(arrayBuf);
      try { await tmpCtx.close(); } catch (_) {}

      const targetLen = Math.max(1, Math.ceil(decoded.duration * 8000));
      const offline = new OfflineAudioContext(1, targetLen, 8000);
      const src = offline.createBufferSource();
      src.buffer = decoded;
      src.connect(offline.destination);
      src.start(0);
      const rendered = await offline.startRendering();
      decodedMono8k = rendered.getChannelData(0);

      btnPlayFile.disabled = false;
      const secs = (decodedMono8k.length / 8000).toFixed(1);
      audioFileMetaEl.textContent = `Pronto · ${secs}s · ${(decodedMono8k.length / 1024).toFixed(1)} KB (G.711A)`;
    } catch (err) {
      console.error("Audio decode error:", err);
      audioFileMetaEl.textContent = "Formato de áudio não suportado pelo navegador";
      showToast("Erro ao decodificar arquivo de áudio");
    }
  }

  audioInput.addEventListener("change", (e) => {
    const f = e.target.files && e.target.files[0];
    if (f) loadAudioFile(f);
  });

  audioDropzone.addEventListener("dragover", (e) => {
    e.preventDefault();
    audioDropzone.classList.add("dragover");
  });
  audioDropzone.addEventListener("dragleave", () => {
    audioDropzone.classList.remove("dragover");
  });
  audioDropzone.addEventListener("drop", (e) => {
    e.preventDefault();
    audioDropzone.classList.remove("dragover");
    const f = e.dataTransfer?.files?.[0];
    if (f) loadAudioFile(f);
  });

  btnPlayFile.addEventListener("click", async () => {
    if (!decodedMono8k || !selectedAudioFile) return;
    if (isPaused) {
      showToast("Conecte a câmera antes de reproduzir áudio");
      return;
    }
    const gain = Number(audioGainEl.value) || 1.0;
    const alaw = new Uint8Array(decodedMono8k.length);
    for (let i = 0; i < decodedMono8k.length; i++) {
      const s = Math.max(-1, Math.min(1, decodedMono8k[i] * gain));
      alaw[i] = pcm16ToAlaw(Math.round(s * 32767));
    }

    btnPlayFile.disabled = true;
    btnPlayFile.textContent = "Enviando…";
    try {
      const qs = encodeURIComponent(selectedAudioFile.name);
      const res = await fetch(`/api/audio/play?name=${qs}`, {
        method: "POST",
        headers: { "Content-Type": "application/octet-stream" },
        body: alaw,
      });
      const json = await res.json();
      if (!res.ok) {
        showToast(json.error || "Falha ao reproduzir áudio");
      } else {
        audioProgWrap.classList.remove("hidden");
        audioProgBar.style.width = "2%";
        showToast(`Tocando na câmera (${json.durationSec.toFixed(1)}s)`);
      }
    } catch (_) {
      showToast("Erro ao enviar áudio para o daemon");
    } finally {
      btnPlayFile.disabled = false;
      btnPlayFile.textContent = "Tocar na câmera";
    }
  });

  btnStopFile.addEventListener("click", async () => {
    await postJSON("/api/audio/stop");
    audioProgWrap.classList.add("hidden");
    audioProgBar.style.width = "0%";
    showToast("Reprodução interrompida");
  });

  async function triggerHonk() {
    if (isPaused) {
      showToast("Conecte a câmera antes de buzinar");
      return;
    }
    const btn = $("btn-honk");
    btn.classList.add("active");
    const res = await postJSON("/api/audio/honk");
    if (res && res.ok) {
      showToast("HONK! HONK!");
    } else {
      showToast((res && res.error) || "Câmera offline");
    }
    setTimeout(() => btn.classList.remove("active"), 800);
  }
  $("btn-honk").addEventListener("click", triggerHonk);

  // =========================================================
  // 3. PTZ, Settings, Snapshot, Fullscreen & Keyboard Shortcuts
  // =========================================================
  async function postJSON(url, body) {
    try {
      const r = await fetch(url, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body || {}),
      });
      return await r.json();
    } catch (_) {
      return null;
    }
  }

  let activePTZ = null;
  function sendPTZ(dir) {
    if (dir === activePTZ && dir !== "stop") return;
    activePTZ = dir === "stop" ? null : dir;
    postJSON("/api/ptz", { direction: dir, speed: 0 });
  }

  document.querySelectorAll(".ptz-btn[data-dir]").forEach((btn) => {
    const dir = btn.dataset.dir;
    btn.addEventListener("pointerdown", (e) => {
      e.preventDefault();
      btn.classList.add("pressed");
      sendPTZ(dir);
    });
    const stop = () => {
      btn.classList.remove("pressed");
      if (activePTZ) sendPTZ("stop");
    };
    btn.addEventListener("pointerup", stop);
    btn.addEventListener("pointerleave", stop);
    btn.addEventListener("pointercancel", stop);
  });

  $("btn-origin").addEventListener("click", () => {
    postJSON("/api/ptz", { direction: "origin" });
    showToast("Centralizando câmera…");
  });

  // Sliders (debounced)
  let volTimer = null;
  $("vol-out").addEventListener("input", (e) => {
    const val = Number(e.target.value);
    $("vol-out-val").textContent = `${val}%`;
    clearTimeout(volTimer);
    volTimer = setTimeout(() => postJSON("/api/settings/volume", { in: val, out: val }), 250);
  });

  let motionTimer = null;
  $("motion-sens").addEventListener("input", (e) => {
    const val = Number(e.target.value);
    $("motion-val").textContent = `${val}%`;
    clearTimeout(motionTimer);
    motionTimer = setTimeout(() => postJSON("/api/settings/motion", { sensitivity: val }), 250);
  });

  // Snapshot
  function takeSnapshot() {
    if (videoEl.videoWidth === 0) {
      showToast("Aguardando vídeo para capturar");
      return;
    }
    const canvas = document.createElement("canvas");
    canvas.width = videoEl.videoWidth;
    canvas.height = videoEl.videoHeight;
    canvas.getContext("2d").drawImage(videoEl, 0, 0);
    const a = document.createElement("a");
    const ts = new Date().toISOString().replace(/[:.]/g, "-").slice(0, 19);
    a.download = `cam-${ts}.png`;
    a.href = canvas.toDataURL("image/png");
    a.click();
    showToast("Foto salva");
  }
  $("btn-snapshot").addEventListener("click", takeSnapshot);

  async function togglePower() {
    if (isPaused) {
      applyPausedUI(false);
      overlayMsg.textContent = "Conectando câmera…";
      await postJSON("/api/connect");
      showToast("Conectando à câmera…");
    } else {
      applyPausedUI(true);
      await postJSON("/api/disconnect");
      showToast("Câmera desconectada");
    }
  }

  btnPower.addEventListener("click", togglePower);
  btnOverlayConnect.addEventListener("click", () => {
    if (isPaused) togglePower();
  });

  $("btn-reconnect").addEventListener("click", async () => {
    if (isPaused) applyPausedUI(false);
    showToast("Reconectando sessão PPCS…");
    await postJSON("/api/reconnect");
  });

  $("btn-scan").addEventListener("click", async () => {
    showToast("Buscando câmeras na LAN…");
    const res = await postJSON("/api/discover");
    if (res && Array.isArray(res.cameras)) {
      showToast(`${res.cameras.length} câmera(s) encontrada(s)`);
    }
  });

  function toggleFullscreen() {
    const frame = $("video-frame");
    if (!document.fullscreenElement) {
      frame.requestFullscreen?.().catch(() => {});
    } else {
      document.exitFullscreen?.();
    }
  }
  $("btn-fullscreen").addEventListener("click", toggleFullscreen);

  // Keyboard shortcuts (Linear style)
  const keyToDir = {
    w: "up", arrowup: "up",
    s: "down", arrowdown: "down",
    a: "left", arrowleft: "left",
    d: "right", arrowright: "right",
  };

  window.addEventListener("keydown", (e) => {
    if (e.target.tagName === "INPUT" || e.repeat) return;
    const k = e.key.toLowerCase();
    if (k === " ") { e.preventDefault(); sendPTZ("stop"); return; }
    if (k === "m") { toggleListen(); return; }
    if (k === "f") { toggleFullscreen(); return; }
    if (k === "x") { togglePower(); return; }
    if (k === "r") { if (isPaused) applyPausedUI(false); postJSON("/api/reconnect"); showToast("Reconectando…"); return; }
    if (k === "t") { startTalk(); return; }
    if (k === "h") { triggerHonk(); return; }
    if (k === "p") { takeSnapshot(); return; }
    if (keyToDir[k]) {
      e.preventDefault();
      sendPTZ(keyToDir[k]);
    }
  });

  window.addEventListener("keyup", (e) => {
    const k = e.key.toLowerCase();
    if (k === "t") { stopTalk(); return; }
    if (keyToDir[k]) sendPTZ("stop");
  });

  // =========================================================
  // 4. Status Polling (/api/status)
  // =========================================================
  function fmtUptime(sec) {
    if (!sec || sec < 0) return "--";
    const h = Math.floor(sec / 3600);
    const m = Math.floor((sec % 3600) / 60);
    const s = sec % 60;
    if (h > 0) return `${h}h ${m}m`;
    if (m > 0) return `${m}m ${s}s`;
    return `${s}s`;
  }

  async function pollStatus() {
    try {
      const res = await fetch("/api/status");
      const data = await res.json();
      $("cam-name").textContent = data.name || "Câmera";
      $("metric-fps").textContent = (data.fps || 0).toFixed(1);
      $("metric-kbps").textContent = Math.round(data.bitrateKbps || 0);
      $("info-ip").textContent = data.cameraIp ? `${data.cameraIp}:${data.cameraPort}` : "--";
      $("info-did").textContent = data.did || "--";
      $("info-uptime").textContent = fmtUptime(data.uptimeSec);
      $("info-viewers").textContent = String(data.viewers ?? 0);
      $("info-drops").textContent = String(data.droppedPkts ?? 0);

      if (data.deviceInfo) {
        $("info-chip").textContent = `${data.deviceInfo.vendor} (${data.deviceInfo.model})`;
        $("info-fw").textContent = data.deviceInfo.firmware;
      }
      if (data.stream && data.stream.width) {
        $("metric-res").textContent = `${data.stream.width}×${data.stream.height}`;
      }

      if (data.audioPlaying) {
        audioProgWrap.classList.remove("hidden");
        audioProgBar.style.width = `${Math.round((data.audioProgress || 0) * 100)}%`;
      } else {
        audioProgWrap.classList.add("hidden");
        audioProgBar.style.width = "0%";
      }

      if (data.paused) {
        if (!isPaused) applyPausedUI(true);
        return;
      } else if (isPaused) {
        applyPausedUI(false);
      }

      statusPill.classList.remove("live", "warn", "offline");
      if (data.connected) {
        statusPill.classList.add("live");
        statusText.textContent = "Ao vivo";
        hudDot.classList.add("on");
      } else if (data.state === "discovering" || data.state === "handshaking" || data.state === "reconnecting") {
        statusPill.classList.add("warn");
        statusText.textContent = "Conectando";
        hudDot.classList.remove("on");
      } else {
        statusPill.classList.add("offline");
        statusText.textContent = "Offline";
        hudDot.classList.remove("on");
        if (data.lastError) {
          overlayMsg.textContent = data.lastError;
        }
      }
    } catch (_) {
      statusPill.classList.remove("live", "warn");
      statusPill.classList.add("offline");
      statusText.textContent = "Daemon offline";
    }
  }

  pollStatus().then(() => {
    if (!isPaused) connectVideoWS();
  });
  setInterval(pollStatus, 1500);
})();
