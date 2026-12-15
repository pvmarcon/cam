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
  const alertArmedPill = $("alert-armed-pill");
  const hudDot = $("hud-dot");
  const hudLatency = $("hud-latency");
  const toastEl = $("toast");

  let isPaused = false;
  let videoReconnectTimer = null;
  let cachedPresets = [];

  let toastTimer = null;
  function showToast(msg) {
    toastEl.textContent = msg;
    toastEl.classList.add("show");
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => toastEl.classList.remove("show"), 2200);
  }

  async function api(url, opts) {
    try {
      const r = await fetch(url, opts);
      const data = await r.json().catch(() => ({}));
      return { ok: r.ok, status: r.status, data };
    } catch (_) {
      return { ok: false, status: 0, data: { error: "Erro de rede" } };
    }
  }

  function postJSON(url, body) {
    return api(url, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body || {}),
    });
  }

  // Segmented Inspector Tabs
  document.querySelectorAll(".tab-btn").forEach((btn) => {
    btn.addEventListener("click", () => {
      const target = btn.dataset.tab;
      document.querySelectorAll(".tab-btn").forEach((b) => b.classList.toggle("active", b === btn));
      document.querySelectorAll(".tab-pane").forEach((p) => p.classList.toggle("active", p.id === `tab-${target}`));
      if (target === "clips") loadClips();
      if (target === "alerts") loadAlerts();
      if (target === "audio") loadSoundboard();
      if (target === "control") loadPresets();
    });
  });

  // Clock HUD
  setInterval(() => {
    $("hud-clock").textContent = new Date().toLocaleTimeString("pt-BR", { hour12: false });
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
    } catch (_) {
      if (currentMime) resetMSE(currentMime);
    }
  }

  function keepLiveEdge() {
    if (!videoEl.buffered || videoEl.buffered.length === 0) return;
    const end = videoEl.buffered.end(videoEl.buffered.length - 1);
    const start = videoEl.buffered.start(0);
    const lag = end - videoEl.currentTime;

    hudLatency.textContent = `Buffer: ${Math.max(0, Math.round(lag * 1000))} ms`;

    if (sourceBuffer && !sourceBuffer.updating && videoEl.currentTime - start > 12) {
      try { sourceBuffer.remove(start, videoEl.currentTime - 4); } catch (_) {}
    }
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
      if (appendQueue.length > 60) appendQueue.splice(0, appendQueue.length - 10);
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
  // 2. G.711A Audio Playback + Push-to-Talk (/ws/audio)
  // =========================================================
  const alawDecodeTable = new Float32Array(256);
  for (let i = 0; i < 256; i++) {
    let v = i ^ 0x55;
    let t = (v & 0x0f) << 4;
    const seg = (v & 0x70) >> 4;
    if (seg === 0) t += 8;
    else if (seg === 1) t += 0x108;
    else t = (t + 0x108) << (seg - 1);
    alawDecodeTable[i] = ((v & 0x80) ? t : -t) / 32768.0;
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
      for (let i = 0; i < bytes.length; i++) ch[i] = alawDecodeTable[bytes[i]];
      const src = audioCtx.createBufferSource();
      src.buffer = buf;
      src.connect(audioCtx.destination);
      const now = audioCtx.currentTime;
      if (nextPlayTime < now || nextPlayTime > now + 0.35) nextPlayTime = now + 0.04;
      src.start(nextPlayTime);
      nextPlayTime += buf.duration;
    };
    audioWS.onclose = () => {
      if (listenEnabled && !isPaused) setTimeout(ensureAudioWS, 2000);
    };
  }

  function toggleListen() {
    if (isPaused) return;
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

  let micStream = null;
  let micProcessor = null;
  let talking = false;

  async function startTalk() {
    if (talking || isPaused) return;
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
          if (alawBuf.length >= 320) audioWS.send(new Uint8Array(alawBuf.splice(0, 320)));
        }
      };

      src.connect(micProcessor);
      micProcessor.connect(audioCtx.destination);
      talking = true;
      $("btn-talk").classList.add("talking");
      $("talk-label").textContent = "Falando…";
      if (audioWS.readyState === WebSocket.OPEN) audioWS.send(JSON.stringify({ action: "talk_start" }));
    } catch (_) {
      showToast("Permissão de microfone negada");
    }
  }

  function stopTalk() {
    if (!talking) return;
    talking = false;
    $("btn-talk").classList.remove("talking");
    $("talk-label").textContent = "Segure p/ falar";
    if (audioWS && audioWS.readyState === WebSocket.OPEN) audioWS.send(JSON.stringify({ action: "talk_stop" }));
    if (micProcessor) { try { micProcessor.disconnect(); } catch (_) {} micProcessor = null; }
    if (micStream) { micStream.getTracks().forEach((t) => t.stop()); micStream = null; }
  }

  const talkBtn = $("btn-talk");
  talkBtn.addEventListener("pointerdown", (e) => { e.preventDefault(); startTalk(); });
  window.addEventListener("pointerup", stopTalk);
  talkBtn.addEventListener("pointercancel", stopTalk);

  // =========================================================
  // 3. TTS + Soundboard + Audio File Encoder
  // =========================================================
  const audioProgWrap = $("audio-progress-wrap");
  const audioProgBar = $("audio-progress-bar");

  async function stopCameraAudio() {
    await postJSON("/api/audio/stop");
    audioProgWrap.classList.add("hidden");
    audioProgBar.style.width = "0%";
    showToast("Reprodução interrompida");
  }
  $("btn-stop-sb").addEventListener("click", stopCameraAudio);
  $("btn-stop-audio-tts").addEventListener("click", stopCameraAudio);

  async function speakTTS(text) {
    if (isPaused) { showToast("Conecte a câmera primeiro"); return; }
    const msg = (text || $("tts-text").value || "").trim();
    if (!msg) { showToast("Digite uma frase para falar"); return; }
    const btn = $("btn-tts-speak");
    btn.disabled = true;
    btn.textContent = "Sintetizando…";
    const { ok, data } = await postJSON("/api/audio/tts", {
      text: msg,
      lang: $("tts-lang").value,
      gain: Number($("audio-gain").value) || 1.4,
    });
    btn.disabled = false;
    btn.textContent = "Falar na câmera";
    if (!ok) {
      showToast(data.error || "Erro no TTS");
    } else {
      showToast(`Falando na câmera (${(data.durationSec || 0).toFixed(1)}s)`);
    }
  }
  $("btn-tts-speak").addEventListener("click", () => speakTTS());
  document.querySelectorAll(".chip-btn[data-tts]").forEach((btn) => {
    btn.addEventListener("click", () => {
      $("tts-text").value = btn.dataset.tts;
      speakTTS(btn.dataset.tts);
    });
  });

  async function loadSoundboard() {
    const { ok, data } = await api("/api/soundboard");
    if (!ok || !Array.isArray(data.sounds)) return;
    const grid = $("soundboard-grid");
    grid.innerHTML = "";
    data.sounds.forEach((snd) => {
      const btn = document.createElement("button");
      btn.className = "sb-btn";
      btn.innerHTML = `<span>${escapeHTML(snd.name)}</span><span class="sb-dur">${(snd.durationSec || 0).toFixed(1)}s</span>`;
      if (!snd.builtin) {
        const del = document.createElement("span");
        del.className = "sb-del";
        del.textContent = "×";
        del.title = "Remover do Soundboard";
        del.addEventListener("click", async (e) => {
          e.stopPropagation();
          await api(`/api/soundboard/${encodeURIComponent(snd.id)}`, { method: "DELETE" });
          loadSoundboard();
          showToast("Removido do Soundboard");
        });
        btn.appendChild(del);
      }
      btn.addEventListener("click", async () => {
        if (isPaused) { showToast("Conecte a câmera primeiro"); return; }
        const res = await postJSON(`/api/soundboard/${encodeURIComponent(snd.id)}/play`);
        if (res.ok) showToast(`Tocando: ${snd.name}`);
        else showToast(res.data.error || "Falha ao tocar");
      });
      grid.appendChild(btn);
    });
  }

  async function triggerHonk() {
    if (isPaused) { showToast("Conecte a câmera antes de buzinar"); return; }
    const btn = $("btn-honk");
    btn.classList.add("active");
    const res = await postJSON("/api/audio/honk");
    showToast(res.ok ? "HONK! HONK!" : (res.data.error || "Câmera offline"));
    setTimeout(() => btn.classList.remove("active"), 800);
  }
  $("btn-honk").addEventListener("click", triggerHonk);

  // Audio file uploader / encoder
  const audioInput = $("audio-file-input");
  const audioDropzone = $("audio-dropzone");
  const audioFileNameEl = $("audio-file-name");
  const audioFileMetaEl = $("audio-file-meta");
  const audioGainEl = $("audio-gain");
  const btnPlayFile = $("btn-play-file");
  const btnSaveSB = $("btn-save-sb");

  let selectedAudioFile = null;
  let decodedMono8k = null;

  audioGainEl.addEventListener("input", (e) => {
    $("audio-gain-val").textContent = `${Number(e.target.value).toFixed(1)}×`;
  });

  function encodeCurrentAlaw() {
    const gain = Number(audioGainEl.value) || 1.2;
    const alaw = new Uint8Array(decodedMono8k.length);
    for (let i = 0; i < decodedMono8k.length; i++) {
      const s = Math.max(-1, Math.min(1, decodedMono8k[i] * gain));
      alaw[i] = pcm16ToAlaw(Math.round(s * 32767));
    }
    return alaw;
  }

  async function loadAudioFile(file) {
    if (!file) return;
    selectedAudioFile = file;
    decodedMono8k = null;
    btnPlayFile.disabled = true;
    btnSaveSB.disabled = true;
    audioFileNameEl.textContent = file.name;
    audioFileMetaEl.textContent = "Decodificando para 8kHz…";
    try {
      const tmpCtx = new (window.AudioContext || window.webkitAudioContext)();
      const decoded = await tmpCtx.decodeAudioData(await file.arrayBuffer());
      try { await tmpCtx.close(); } catch (_) {}
      const offline = new OfflineAudioContext(1, Math.max(1, Math.ceil(decoded.duration * 8000)), 8000);
      const src = offline.createBufferSource();
      src.buffer = decoded;
      src.connect(offline.destination);
      src.start(0);
      decodedMono8k = (await offline.startRendering()).getChannelData(0);
      btnPlayFile.disabled = false;
      btnSaveSB.disabled = false;
      audioFileMetaEl.textContent = `Pronto · ${(decodedMono8k.length / 8000).toFixed(1)}s · ${(decodedMono8k.length / 1024).toFixed(1)} KB`;
    } catch (_) {
      audioFileMetaEl.textContent = "Formato não suportado pelo navegador";
      showToast("Erro ao decodificar áudio");
    }
  }

  audioInput.addEventListener("change", (e) => { if (e.target.files?.[0]) loadAudioFile(e.target.files[0]); });
  audioDropzone.addEventListener("dragover", (e) => { e.preventDefault(); audioDropzone.classList.add("dragover"); });
  audioDropzone.addEventListener("dragleave", () => audioDropzone.classList.remove("dragover"));
  audioDropzone.addEventListener("drop", (e) => {
    e.preventDefault();
    audioDropzone.classList.remove("dragover");
    if (e.dataTransfer?.files?.[0]) loadAudioFile(e.dataTransfer.files[0]);
  });

  btnPlayFile.addEventListener("click", async () => {
    if (!decodedMono8k || !selectedAudioFile) return;
    if (isPaused) { showToast("Conecte a câmera primeiro"); return; }
    btnPlayFile.disabled = true;
    const alaw = encodeCurrentAlaw();
    const res = await api(`/api/audio/play?name=${encodeURIComponent(selectedAudioFile.name)}`, {
      method: "POST",
      headers: { "Content-Type": "application/octet-stream" },
      body: alaw,
    });
    btnPlayFile.disabled = false;
    showToast(res.ok ? `Tocando (${res.data.durationSec.toFixed(1)}s)` : (res.data.error || "Erro"));
  });

  btnSaveSB.addEventListener("click", async () => {
    if (!decodedMono8k || !selectedAudioFile) return;
    const cleanName = selectedAudioFile.name.replace(/\.[^.]+$/, "").slice(0, 22);
    const alaw = encodeCurrentAlaw();
    const res = await api(`/api/soundboard?name=${encodeURIComponent(cleanName)}`, {
      method: "POST",
      headers: { "Content-Type": "application/octet-stream" },
      body: alaw,
    });
    if (res.ok) {
      showToast(`"${cleanName}" salvo no Soundboard`);
      loadSoundboard();
    } else {
      showToast(res.data.error || "Erro ao salvar");
    }
  });

  // =========================================================
  // 4. PTZ & Position Presets
  // =========================================================
  let activePTZ = null;
  function sendPTZ(dir) {
    if (dir === activePTZ && dir !== "stop") return;
    activePTZ = dir === "stop" ? null : dir;
    postJSON("/api/ptz", { direction: dir, speed: 0 });
  }

  document.querySelectorAll(".ptz-btn[data-dir]").forEach((btn) => {
    const dir = btn.dataset.dir;
    btn.addEventListener("pointerdown", (e) => { e.preventDefault(); btn.classList.add("pressed"); sendPTZ(dir); });
    const stop = () => { btn.classList.remove("pressed"); if (activePTZ) sendPTZ("stop"); };
    btn.addEventListener("pointerup", stop);
    btn.addEventListener("pointerleave", stop);
    btn.addEventListener("pointercancel", stop);
  });

  $("btn-origin").addEventListener("click", () => {
    postJSON("/api/ptz", { direction: "origin" });
    showToast("Calibrando origem (0, 0)…");
  });

  async function loadPresets() {
    const { ok, data } = await api("/api/presets");
    if (!ok) return;
    cachedPresets = data.presets || [];
    const list = $("preset-list");
    list.innerHTML = "";
    cachedPresets.forEach((p, idx) => {
      const chip = document.createElement("div");
      chip.className = "preset-chip";
      const keyLabel = idx < 9 ? `<span class="key-num">${idx + 1}</span>` : "";
      chip.innerHTML = `${keyLabel}<span>${escapeHTML(p.name)}</span>`;
      chip.addEventListener("click", async () => {
        if (isPaused) { showToast("Conecte a câmera primeiro"); return; }
        const res = await postJSON(`/api/presets/${encodeURIComponent(p.id)}/goto`);
        showToast(res.ok ? `Indo para "${p.name}"…` : (res.data.error || "Erro"));
      });
      if (p.id !== "home") {
        const del = document.createElement("span");
        del.className = "del-x";
        del.textContent = "×";
        del.title = "Remover preset";
        del.addEventListener("click", async (e) => {
          e.stopPropagation();
          await api(`/api/presets/${encodeURIComponent(p.id)}`, { method: "DELETE" });
          loadPresets();
        });
        chip.appendChild(del);
      }
      list.appendChild(chip);
    });
  }

  $("btn-save-preset").addEventListener("click", async () => {
    const input = $("preset-name-input");
    const name = input.value.trim();
    if (!name) { showToast("Digite um nome para o preset"); return; }
    const res = await postJSON("/api/presets", { name });
    if (res.ok) {
      input.value = "";
      showToast(`Posição "${name}" salva`);
      loadPresets();
    } else {
      showToast(res.data.error || "Erro ao salvar preset");
    }
  });

  // =========================================================
  // 5. Ring Buffer & MP4 Clips
  // =========================================================
  async function saveRingClip() {
    const res = await postJSON("/api/clips/save");
    if (res.ok) {
      showToast(`Clipe salvo: ${res.data.name} (${(res.data.sizeBytes / 1048576).toFixed(2)} MB)`);
      loadClips();
    } else {
      showToast(res.data.error || "Buffer vazio");
    }
  }
  $("btn-save-clip").addEventListener("click", saveRingClip);
  $("btn-save-clip-top").addEventListener("click", saveRingClip);
  $("btn-refresh-clips").addEventListener("click", loadClips);

  async function loadClips() {
    const { ok, data } = await api("/api/clips");
    if (!ok) return;
    const list = $("clip-list");
    const clips = data.clips || [];
    if (clips.length === 0) {
      list.innerHTML = `<p class="empty-state">Nenhum clipe salvo ainda.</p>`;
      return;
    }
    list.innerHTML = "";
    clips.forEach((c) => {
      const el = document.createElement("div");
      el.className = "clip-item";
      const mb = (c.sizeBytes / 1048576).toFixed(2);
      const dt = new Date(c.createdAt).toLocaleString("pt-BR", { day: "2-digit", month: "2-digit", hour: "2-digit", minute: "2-digit" });
      el.innerHTML = `
        <div class="clip-row-top">
          <span class="clip-name" title="${escapeHTML(c.name)}">${escapeHTML(c.name)}</span>
          <span class="badge ${c.reason === "motion" ? "motion" : ""}">${escapeHTML(c.reason)}</span>
        </div>
        <div class="clip-meta">
          <span>${dt} · ${mb} MB</span>
          <div class="clip-btns">
            <button class="link-btn btn-watch">Ver</button>
            <a class="link-btn" href="/api/clips/${encodeURIComponent(c.name)}?download=1" download>Baixar</a>
            <button class="link-btn btn-del" style="color:#e5484d">Excluir</button>
          </div>
        </div>`;
      el.querySelector(".btn-watch").addEventListener("click", () => openClipModal(c.name));
      el.querySelector(".btn-del").addEventListener("click", async () => {
        await api(`/api/clips/${encodeURIComponent(c.name)}`, { method: "DELETE" });
        loadClips();
      });
      list.appendChild(el);
    });
  }

  function openClipModal(name) {
    const url = `/api/clips/${encodeURIComponent(name)}`;
    $("clip-modal-title").textContent = name;
    $("clip-modal-dl").href = `${url}?download=1`;
    $("clip-modal-video").src = url;
    $("clip-modal").classList.remove("hidden");
  }
  function closeClipModal() {
    $("clip-modal").classList.add("hidden");
    const v = $("clip-modal-video");
    v.pause();
    v.removeAttribute("src");
    v.load();
  }
  $("clip-modal-close").addEventListener("click", closeClipModal);
  $("clip-modal").addEventListener("click", (e) => { if (e.target.id === "clip-modal") closeClipModal(); });

  // =========================================================
  // 6. Motion Alerts (Discord / Telegram / Webhook)
  // =========================================================
  $("alert-sens").addEventListener("input", (e) => {
    $("alert-sens-val").textContent = `${e.target.value}%`;
  });

  async function loadAlerts() {
    const { ok, data } = await api("/api/alerts");
    if (!ok) return;
    const cfg = data.config || {};
    $("alert-enabled").checked = !!cfg.enabled;
    $("alert-sens").value = cfg.sensitivity ?? 60;
    $("alert-sens-val").textContent = `${cfg.sensitivity ?? 60}%`;
    $("alert-cooldown").value = cfg.cooldownSec ?? 45;
    $("alert-attach").checked = cfg.attachClip !== false;
    $("alert-discord").value = cfg.discordWebhook || "";
    $("alert-tg-token").value = cfg.telegramBotToken || "";
    $("alert-tg-chat").value = cfg.telegramChatId || "";
    $("alert-webhook").value = cfg.webhookUrl || "";

    const evList = $("alert-event-list");
    const events = data.events || [];
    if (events.length === 0) {
      evList.innerHTML = `<p class="empty-state">Nenhum alerta disparado.</p>`;
      return;
    }
    evList.innerHTML = "";
    events.slice(0, 12).forEach((ev) => {
      const el = document.createElement("div");
      el.className = "event-item";
      const dt = new Date(ev.timestamp).toLocaleTimeString("pt-BR", { hour12: false });
      const delivered = (ev.delivered || []).join(", ") || "local";
      const errs = (ev.errors || []).join("; ");
      el.innerHTML = `
        <div class="clip-row-top">
          <span class="mono">${dt} · ${escapeHTML(ev.kind)} (${(ev.score || 0).toFixed(1)}×)</span>
          <span class="badge ${ev.kind === "motion" ? "motion" : ""}">${escapeHTML(delivered)}</span>
        </div>
        ${errs ? `<span style="color:#e5484d;font-size:11px">${escapeHTML(errs)}</span>` : ""}
        ${ev.clipName ? `<button class="link-btn" style="text-align:left">Ver clipe: ${escapeHTML(ev.clipName)}</button>` : ""}`;
      if (ev.clipName) {
        el.querySelector("button").addEventListener("click", () => openClipModal(ev.clipName));
      }
      evList.appendChild(el);
    });
  }

  $("btn-save-alerts").addEventListener("click", async () => {
    const res = await postJSON("/api/alerts", {
      enabled: $("alert-enabled").checked,
      sensitivity: Number($("alert-sens").value) || 60,
      cooldownSec: Number($("alert-cooldown").value) || 45,
      attachClip: $("alert-attach").checked,
      discordWebhook: $("alert-discord").value.trim(),
      telegramBotToken: $("alert-tg-token").value.trim(),
      telegramChatId: $("alert-tg-chat").value.trim(),
      webhookUrl: $("alert-webhook").value.trim(),
    });
    if (res.ok) {
      showToast("Configurações de alerta salvas");
      pollStatus();
    } else {
      showToast(res.data.error || "Erro ao salvar alertas");
    }
  });

  $("btn-test-alert").addEventListener("click", async () => {
    showToast("Enviando alerta de teste…");
    const res = await postJSON("/api/alerts/test");
    if (res.ok) {
      const del = (res.data.delivered || []).join(", ");
      const err = (res.data.errors || []).join("; ");
      if (err) showToast(`Erro: ${err}`);
      else showToast(del ? `Teste enviado (${del})` : "Teste registrado (sem canal configurado)");
      loadAlerts();
    }
  });

  // =========================================================
  // 7. Volume, Power, Snapshot, Fullscreen & Shortcuts
  // =========================================================
  let volTimer = null;
  $("vol-out").addEventListener("input", (e) => {
    const val = Number(e.target.value);
    $("vol-out-val").textContent = `${val}%`;
    clearTimeout(volTimer);
    volTimer = setTimeout(() => postJSON("/api/settings/volume", { in: val, out: val }), 250);
  });

  function takeSnapshot() {
    if (videoEl.videoWidth === 0) { showToast("Aguardando vídeo para capturar"); return; }
    const canvas = document.createElement("canvas");
    canvas.width = videoEl.videoWidth;
    canvas.height = videoEl.videoHeight;
    canvas.getContext("2d").drawImage(videoEl, 0, 0);
    const a = document.createElement("a");
    a.download = `cam-${new Date().toISOString().replace(/[:.]/g, "-").slice(0, 19)}.png`;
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
  btnOverlayConnect.addEventListener("click", () => { if (isPaused) togglePower(); });

  $("btn-reconnect").addEventListener("click", async () => {
    if (isPaused) applyPausedUI(false);
    showToast("Reconectando sessão PPCS…");
    await postJSON("/api/reconnect");
  });

  $("btn-scan").addEventListener("click", async () => {
    showToast("Buscando câmeras na LAN…");
    const res = await postJSON("/api/discover");
    if (res.ok && Array.isArray(res.data.cameras)) showToast(`${res.data.cameras.length} câmera(s) encontrada(s)`);
  });

  function toggleFullscreen() {
    const frame = $("video-frame");
    if (!document.fullscreenElement) frame.requestFullscreen?.().catch(() => {});
    else document.exitFullscreen?.();
  }
  $("btn-fullscreen").addEventListener("click", toggleFullscreen);

  const keyToDir = {
    w: "up", arrowup: "up",
    s: "down", arrowdown: "down",
    a: "left", arrowleft: "left",
    d: "right", arrowright: "right",
  };

  window.addEventListener("keydown", (e) => {
    const tag = e.target.tagName;
    if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || e.repeat) return;
    const k = e.key.toLowerCase();
    if (k === "escape") { closeClipModal(); return; }
    if (k === " ") { e.preventDefault(); sendPTZ("stop"); return; }
    if (k === "m") { toggleListen(); return; }
    if (k === "f") { toggleFullscreen(); return; }
    if (k === "x") { togglePower(); return; }
    if (k === "r") { if (isPaused) applyPausedUI(false); postJSON("/api/reconnect"); showToast("Reconectando…"); return; }
    if (k === "t") { startTalk(); return; }
    if (k === "h") { triggerHonk(); return; }
    if (k === "c") { saveRingClip(); return; }
    if (k === "p") { takeSnapshot(); return; }
    if (k >= "1" && k <= "9") {
      const preset = cachedPresets[Number(k) - 1];
      if (preset && !isPaused) {
        postJSON(`/api/presets/${encodeURIComponent(preset.id)}/goto`);
        showToast(`Preset ${k}: ${preset.name}`);
      }
      return;
    }
    if (keyToDir[k]) { e.preventDefault(); sendPTZ(keyToDir[k]); }
  });

  window.addEventListener("keyup", (e) => {
    const tag = e.target.tagName;
    if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT") return;
    const k = e.key.toLowerCase();
    if (k === "t") { stopTalk(); return; }
    if (keyToDir[k]) sendPTZ("stop");
  });

  // =========================================================
  // 8. Status Polling (/api/status)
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

  function escapeHTML(str) {
    return String(str).replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  }

  async function pollStatus() {
    const { ok, data } = await api("/api/status");
    if (!ok) {
      statusPill.classList.remove("live", "warn");
      statusPill.classList.add("offline");
      statusText.textContent = "Daemon offline";
      return;
    }

    $("cam-name").textContent = data.name || "Câmera";
    $("metric-fps").textContent = (data.fps || 0).toFixed(1);
    $("metric-kbps").textContent = Math.round(data.bitrateKbps || 0);
    $("info-ip").textContent = data.cameraIp ? `${data.cameraIp}:${data.cameraPort}` : "--";
    $("info-did").textContent = data.did || "--";
    $("info-uptime").textContent = fmtUptime(data.uptimeSec);
    $("info-viewers").textContent = String(data.viewers ?? 0);
    $("info-drops").textContent = String(data.droppedPkts ?? 0);
    $("ptz-coords").textContent = `${data.panMs || 0}ms, ${data.tiltMs || 0}ms`;
    alertArmedPill.classList.toggle("hidden", !data.alertsEnabled);

    if (data.ring) {
      const dur = Math.round(data.ring.durationSec || 0);
      const win = data.ring.windowSec || 30;
      const mb = ((data.ring.bytes || 0) / 1048576).toFixed(1);
      $("metric-ring").textContent = `REC ${dur}s`;
      $("ring-info").textContent = `${dur}/${win}s · ${mb} MB`;
      $("ring-meter-fill").style.width = `${Math.min(100, Math.round((dur / win) * 100))}%`;
    }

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
      if (data.lastError) overlayMsg.textContent = data.lastError;
    }
  }

  pollStatus().then(() => {
    if (!isPaused) connectVideoWS();
  });
  loadPresets();
  loadSoundboard();
  setInterval(pollStatus, 1500);
})();
