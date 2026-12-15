package ppcs

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"log"
	"sync"
	"sync/atomic"
	"time"
)

// VideoFrame represents a complete H.264 Annex-B video access unit from the camera.
type VideoFrame struct {
	Data       []byte
	PTS        uint32
	IsKeyframe bool
	CodecID    uint32
	ReceivedAt time.Time
}

// AudioFrame represents a G.711A (PCMA) 8kHz audio frame from the camera.
type AudioFrame struct {
	Data       []byte
	PTS        uint32
	ReceivedAt time.Time
}

// StatusSnapshot is serialized to JSON for the web UI and API.
type StatusSnapshot struct {
	Connected    bool               `json:"connected"`
	Paused       bool               `json:"paused"`
	State        string             `json:"state"`
	LastError    string             `json:"lastError,omitempty"`
	CameraIP     string            `json:"cameraIp"`
	CameraPort   int               `json:"cameraPort"`
	DID          string            `json:"did"`
	DeviceInfo   *DeviceInfo       `json:"deviceInfo,omitempty"`
	Stream       *LiveStartInfo    `json:"stream,omitempty"`
	FPS          float64           `json:"fps"`
	BitrateKbps  float64           `json:"bitrateKbps"`
	Viewers      int               `json:"viewers"`
	DroppedPkts  uint64            `json:"droppedPkts"`
	UptimeSec    int64             `json:"uptimeSec"`
	AudioEnabled  bool               `json:"audioEnabled"`
	TalkActive    bool               `json:"talkActive"`
	AudioPlaying  bool               `json:"audioPlaying"`
	AudioFile     string             `json:"audioFile,omitempty"`
	AudioProgress float64            `json:"audioProgress"`
	PanMs         int                `json:"panMs"`
	TiltMs        int                `json:"tiltMs"`
	Discovered    []DiscoveredCamera `json:"discovered,omitempty"`
}

// Config configures the camera Manager daemon.
type Config struct {
	BindIP    string
	CameraIP  string
	CameraDID string
	Password  string
	UserID    uint32
}

// Manager runs as a persistent daemon maintaining the local PPCS connection and fanning out media.
type Manager struct {
	cfg Config

	mu          sync.RWMutex
	session     *Session
	paused      bool
	state       string
	lastErr     string
	deviceInfo  *DeviceInfo
	streamInfo  *LiveStartInfo
	connectedAt time.Time
	audioOn     bool
	talkOn      bool
	discovered  []DiscoveredCamera

	// Stream parsers (protected by parserMu).
	parserMu sync.Mutex
	cmdBuf   []byte
	liveBuf  []byte

	// Subscribers.
	subMu     sync.RWMutex
	videoSubs map[chan VideoFrame]struct{}
	audioSubs map[chan AudioFrame]struct{}
	lastKey   *VideoFrame

	// Telemetry counters.
	framesWin  atomic.Uint64
	bytesWin   atomic.Uint64
	dropped    atomic.Uint64
	fpsVal     atomic.Uint64 // stored as fixed-point * 100
	bitrateVal atomic.Uint64 // stored as fixed-point * 100

	reconnectCh chan struct{}
	powerCh     chan struct{}
	talkPTS     atomic.Uint32

	playMu     sync.Mutex
	playCancel context.CancelFunc
	playActive bool
	playFile   string
	playProg   float64

	// PTZ dead-reckoning tracker for position presets & alert suppression.
	ptzMu      sync.Mutex
	panMs      int
	tiltMs     int
	moveDir    Direction
	moveSince  time.Time
	gotoCancel context.CancelFunc
	onPTZMove  func(suppress time.Duration)
}

func NewManager(cfg Config) *Manager {
	return &Manager{
		cfg:         cfg,
		state:       "starting",
		videoSubs:   make(map[chan VideoFrame]struct{}),
		audioSubs:   make(map[chan AudioFrame]struct{}),
		reconnectCh: make(chan struct{}, 1),
		powerCh:     make(chan struct{}, 1),
		audioOn:     true,
	}
}

// Run starts the daemon supervisor loop until ctx is canceled.
func (m *Manager) Run(ctx context.Context) {
	go m.metricsLoop(ctx)

	backoff := 1 * time.Second
	for {
		if ctx.Err() != nil {
			m.closeCurrentSession()
			return
		}

		if m.isPaused() {
			m.setState("paused", "")
			select {
			case <-ctx.Done():
				return
			case <-m.powerCh:
				backoff = 1 * time.Second
			}
			continue
		}

		m.setState("discovering", "")
		sess, err := ConnectLAN(ctx, m.cfg.BindIP, m.cfg.CameraIP, m.cfg.CameraDID, 3*time.Second)
		if err != nil {
			if m.isPaused() {
				continue
			}
			m.setState("offline", err.Error())
			select {
			case <-ctx.Done():
				return
			case <-m.powerCh:
				backoff = 1 * time.Second
			case <-m.reconnectCh:
				backoff = 1 * time.Second
			case <-time.After(backoff):
				if backoff < 8*time.Second {
					backoff *= 2
				}
			}
			continue
		}

		if m.isPaused() {
			sess.Close()
			continue
		}

		backoff = 1 * time.Second
		m.attachSession(sess)
		log.Printf("[ppcs] connected LAN-direct to %s (%s:%d)", sess.Camera.ID, sess.Camera.IP, sess.Camera.Port)

		// Kick off login + device info + live stream + audio.
		if err := sess.WriteChannel(ChannelCommand, BuildLoginFrame(m.cfg.Password, false, m.cfg.UserID)); err != nil {
			log.Printf("[ppcs] login send error: %v", err)
			sess.Close()
		}

		select {
		case <-ctx.Done():
			sess.Close()
			return
		case <-m.powerCh:
			_ = sess.WriteChannel(ChannelCommand, BuildLiveStopFrame())
			sess.Close()
		case <-m.reconnectCh:
			_ = sess.WriteChannel(ChannelCommand, BuildLiveStopFrame())
			sess.Close()
		case <-sess.Done():
			if !m.isPaused() {
				log.Printf("[ppcs] session closed, reconnecting...")
			}
		}
		m.detachSession(sess)
	}
}

func (m *Manager) attachSession(sess *Session) {
	m.parserMu.Lock()
	m.cmdBuf = m.cmdBuf[:0]
	m.liveBuf = m.liveBuf[:0]
	m.parserMu.Unlock()

	m.mu.Lock()
	m.session = sess
	m.state = "handshaking"
	m.lastErr = ""
	m.connectedAt = time.Now()
	m.mu.Unlock()

	sess.Start(m.onChannelData, func(ch byte, dropped uint64) {
		m.dropped.Add(dropped)
	})
}

func (m *Manager) detachSession(sess *Session) {
	m.mu.Lock()
	if m.session == sess {
		m.session = nil
		if m.paused {
			m.state = "paused"
		} else {
			m.state = "reconnecting"
		}
		m.talkOn = false
	}
	m.mu.Unlock()
}

func (m *Manager) isPaused() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.paused
}

// Disconnect cleanly closes the camera PPCS session and keeps the daemon idle until Connect() is called.
func (m *Manager) Disconnect() {
	m.StopAudioPlayback()
	m.mu.Lock()
	m.paused = true
	m.state = "paused"
	m.lastErr = ""
	m.talkOn = false
	sess := m.session
	m.mu.Unlock()

	m.subMu.Lock()
	m.lastKey = nil
	m.subMu.Unlock()

	m.fpsVal.Store(0)
	m.bitrateVal.Store(0)

	if sess != nil {
		_ = sess.WriteChannel(ChannelCommand, BuildLiveStopFrame())
		sess.Close()
	}
	select {
	case m.powerCh <- struct{}{}:
	default:
	}
	log.Printf("[ppcs] disconnected by user (idle)")
}

// Connect resumes camera discovery and live streaming after Disconnect().
func (m *Manager) Connect() {
	m.mu.Lock()
	m.paused = false
	m.state = "discovering"
	m.lastErr = ""
	m.mu.Unlock()

	select {
	case m.powerCh <- struct{}{}:
	default:
	}
	log.Printf("[ppcs] connect requested by user")
}

func (m *Manager) closeCurrentSession() {
	m.mu.RLock()
	sess := m.session
	m.mu.RUnlock()
	if sess != nil {
		_ = sess.WriteChannel(ChannelCommand, BuildLiveStopFrame())
		sess.Close()
	}
}

func (m *Manager) setState(state, errMsg string) {
	m.mu.Lock()
	m.state = state
	m.lastErr = errMsg
	m.mu.Unlock()
}

func (m *Manager) Reconnect() {
	m.mu.Lock()
	m.paused = false
	m.mu.Unlock()
	select {
	case m.powerCh <- struct{}{}:
	default:
	}
	select {
	case m.reconnectCh <- struct{}{}:
	default:
	}
}

func (m *Manager) ScanLAN(ctx context.Context) ([]DiscoveredCamera, error) {
	cams, err := Discover(ctx, m.cfg.BindIP, 2*time.Second)
	if err == nil {
		m.mu.Lock()
		m.discovered = cams
		m.mu.Unlock()
	}
	return cams, err
}

func (m *Manager) Status() StatusSnapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()

	m.subMu.RLock()
	viewers := len(m.videoSubs)
	m.subMu.RUnlock()

	m.playMu.Lock()
	audioPlaying := m.playActive
	audioFile := m.playFile
	audioProg := m.playProg
	m.playMu.Unlock()

	panMs, tiltMs := m.PTZPosition()

	snap := StatusSnapshot{
		Connected:     m.session != nil && m.state == "streaming" && !m.paused,
		Paused:        m.paused,
		State:         m.state,
		LastError:     m.lastErr,
		DeviceInfo:    m.deviceInfo,
		Stream:        m.streamInfo,
		FPS:           float64(m.fpsVal.Load()) / 100.0,
		BitrateKbps:   float64(m.bitrateVal.Load()) / 100.0,
		Viewers:       viewers,
		DroppedPkts:   m.dropped.Load(),
		AudioEnabled:  m.audioOn,
		TalkActive:    m.talkOn,
		AudioPlaying:  audioPlaying,
		AudioFile:     audioFile,
		AudioProgress: audioProg,
		PanMs:         panMs,
		TiltMs:        tiltMs,
		Discovered:    m.discovered,
	}
	if m.session != nil {
		snap.CameraIP = m.session.Camera.IP
		snap.CameraPort = m.session.Camera.Port
		snap.DID = m.session.Camera.ID
		snap.UptimeSec = int64(time.Since(m.connectedAt).Seconds())
	}
	return snap
}

// SubscribeVideo registers a channel for live H.264 frames and replays the latest keyframe if available.
func (m *Manager) SubscribeVideo() (chan VideoFrame, func()) {
	ch := make(chan VideoFrame, 32)
	m.subMu.Lock()
	m.videoSubs[ch] = struct{}{}
	key := m.lastKey
	m.subMu.Unlock()

	if key != nil {
		select {
		case ch <- *key:
		default:
		}
	}

	unsub := func() {
		m.subMu.Lock()
		delete(m.videoSubs, ch)
		m.subMu.Unlock()
	}
	return ch, unsub
}

// SubscribeAudio registers a channel for live G.711A camera audio frames.
func (m *Manager) SubscribeAudio() (chan AudioFrame, func()) {
	ch := make(chan AudioFrame, 64)
	m.subMu.Lock()
	m.audioSubs[ch] = struct{}{}
	m.subMu.Unlock()

	unsub := func() {
		m.subMu.Lock()
		delete(m.audioSubs, ch)
		m.subMu.Unlock()
	}
	return ch, unsub
}

// SetOnPTZMove registers a callback invoked whenever PTZ motors move (used to suppress false motion alerts).
func (m *Manager) SetOnPTZMove(fn func(suppress time.Duration)) {
	m.ptzMu.Lock()
	m.onPTZMove = fn
	m.ptzMu.Unlock()
}

// PTZPosition returns the current estimated (panMs, tiltMs) offset from calibrated origin.
func (m *Manager) PTZPosition() (int, int) {
	m.ptzMu.Lock()
	defer m.ptzMu.Unlock()
	m.flushPTZLocked()
	return m.panMs, m.tiltMs
}

func (m *Manager) flushPTZLocked() {
	if m.moveDir == DirStop || m.moveSince.IsZero() {
		return
	}
	now := time.Now()
	dt := int(now.Sub(m.moveSince).Milliseconds())
	if dt > 0 {
		if dt > 15000 {
			dt = 15000
		}
		switch m.moveDir {
		case DirRight:
			m.panMs += dt
		case DirLeft:
			m.panMs -= dt
		case DirUp:
			m.tiltMs += dt
		case DirDown:
			m.tiltMs -= dt
		case DirUpRight:
			m.panMs += dt
			m.tiltMs += dt
		case DirUpLeft:
			m.panMs -= dt
			m.tiltMs += dt
		case DirDownRight:
			m.panMs += dt
			m.tiltMs -= dt
		case DirDownLeft:
			m.panMs -= dt
			m.tiltMs -= dt
		}
	}
	m.moveSince = now
}

func (m *Manager) notifyPTZActivity(suppress time.Duration) {
	m.ptzMu.Lock()
	fn := m.onPTZMove
	m.ptzMu.Unlock()
	if fn != nil {
		fn(suppress)
	}
}

func (m *Manager) SendPTZ(dir Direction, speed byte) error {
	return m.sendPTZInternal(dir, speed, true)
}

func (m *Manager) sendPTZInternal(dir Direction, speed byte, cancelGoto bool) error {
	m.mu.RLock()
	sess := m.session
	m.mu.RUnlock()
	if sess == nil {
		return errors.New("camera offline")
	}

	m.ptzMu.Lock()
	if cancelGoto && m.gotoCancel != nil {
		m.gotoCancel()
		m.gotoCancel = nil
	}
	m.flushPTZLocked()
	m.moveDir = dir
	if dir == DirStop {
		m.moveSince = time.Time{}
	} else {
		m.moveSince = time.Now()
	}
	m.ptzMu.Unlock()

	m.notifyPTZActivity(4 * time.Second)
	return sess.WriteChannel(ChannelCommand, BuildPTZFrame(dir, speed, 0))
}

func (m *Manager) SendOrigin() error {
	m.mu.RLock()
	sess := m.session
	m.mu.RUnlock()
	if sess == nil {
		return errors.New("camera offline")
	}
	m.ptzMu.Lock()
	if m.gotoCancel != nil {
		m.gotoCancel()
		m.gotoCancel = nil
	}
	m.panMs = 0
	m.tiltMs = 0
	m.moveDir = DirStop
	m.moveSince = time.Time{}
	m.ptzMu.Unlock()

	m.notifyPTZActivity(8 * time.Second)
	return sess.WriteChannel(ChannelCommand, BuildOriginFrame())
}

// MoveToPosition glides the PTZ camera from its current tracked position to (targetPanMs, targetTiltMs).
func (m *Manager) MoveToPosition(targetPanMs, targetTiltMs int) error {
	m.mu.RLock()
	sess := m.session
	m.mu.RUnlock()
	if sess == nil {
		return errors.New("camera offline")
	}

	m.ptzMu.Lock()
	if m.gotoCancel != nil {
		m.gotoCancel()
	}
	m.flushPTZLocked()
	dPan := targetPanMs - m.panMs
	dTilt := targetTiltMs - m.tiltMs
	ctx, cancel := context.WithCancel(context.Background())
	m.gotoCancel = cancel
	m.ptzMu.Unlock()

	clamp := func(v int) int {
		if v > 12000 {
			return 12000
		}
		if v < -12000 {
			return -12000
		}
		return v
	}
	dPan = clamp(dPan)
	dTilt = clamp(dTilt)

	totalMs := absInt(dPan) + absInt(dTilt)
	m.notifyPTZActivity(time.Duration(totalMs)*time.Millisecond + 4*time.Second)

	go func() {
		defer func() {
			_ = m.sendPTZInternal(DirStop, 0, false)
			m.ptzMu.Lock()
			m.gotoCancel = nil
			m.ptzMu.Unlock()
		}()

		step := func(dir Direction, ms int) bool {
			if ms < 60 {
				return true
			}
			if err := m.sendPTZInternal(dir, 0, false); err != nil {
				return false
			}
			select {
			case <-ctx.Done():
				return false
			case <-time.After(time.Duration(ms) * time.Millisecond):
			}
			_ = m.sendPTZInternal(DirStop, 0, false)
			select {
			case <-ctx.Done():
				return false
			case <-time.After(120 * time.Millisecond):
			}
			return true
		}

		if dPan > 0 {
			if !step(DirRight, dPan) {
				return
			}
		} else if dPan < 0 {
			if !step(DirLeft, -dPan) {
				return
			}
		}

		if dTilt > 0 {
			if !step(DirUp, dTilt) {
				return
			}
		} else if dTilt < 0 {
			if !step(DirDown, -dTilt) {
				return
			}
		}

		// Snap tracked coordinates to exact preset target upon clean completion.
		m.ptzMu.Lock()
		m.panMs = targetPanMs
		m.tiltMs = targetTiltMs
		m.moveDir = DirStop
		m.moveSince = time.Time{}
		m.ptzMu.Unlock()
	}()
	return nil
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func (m *Manager) SetVolume(inVol, outVol uint32) error {
	m.mu.RLock()
	sess := m.session
	m.mu.RUnlock()
	if sess == nil {
		return errors.New("camera offline")
	}
	return sess.WriteChannel(ChannelCommand, BuildSetVolumeFrame(inVol, outVol))
}

func (m *Manager) SetMotionDetect(sensitivity uint32) error {
	m.mu.RLock()
	sess := m.session
	m.mu.RUnlock()
	if sess == nil {
		return errors.New("camera offline")
	}
	return sess.WriteChannel(ChannelCommand, BuildSetMotionDetectFrame(0, sensitivity))
}

func (m *Manager) SetAudioEnabled(enabled bool) error {
	m.mu.Lock()
	m.audioOn = enabled
	sess := m.session
	m.mu.Unlock()
	if sess == nil {
		return nil
	}
	if enabled {
		return sess.WriteChannel(ChannelCommand, BuildAudioStartFrame(0))
	}
	return sess.WriteChannel(ChannelCommand, BuildAudioStopFrame(0))
}

func (m *Manager) StartTalk() error {
	m.mu.Lock()
	sess := m.session
	if sess == nil {
		m.mu.Unlock()
		return errors.New("camera offline")
	}
	m.talkOn = true
	m.mu.Unlock()
	return sess.WriteChannel(ChannelCommand, BuildSpeakerStartFrame())
}

func (m *Manager) StopTalk() error {
	m.mu.Lock()
	sess := m.session
	m.talkOn = false
	m.mu.Unlock()
	if sess == nil {
		return nil
	}
	return sess.WriteChannel(ChannelCommand, BuildSpeakerStopFrame())
}

func (m *Manager) SendTalkG711A(g711a []byte) error {
	m.mu.RLock()
	sess := m.session
	active := m.talkOn
	m.mu.RUnlock()
	if sess == nil || !active {
		return nil
	}
	pts := m.talkPTS.Add(40)
	return sess.WriteChannel(ChannelTalk, BuildTalkAudioFrame(g711a, pts))
}

// StopAudioPlayback cancels any in-progress audio file playback on the camera speaker.
func (m *Manager) StopAudioPlayback() {
	m.playMu.Lock()
	cancel := m.playCancel
	m.playCancel = nil
	m.playActive = false
	m.playProg = 0
	m.playMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// PlayG711A streams 8kHz G.711A audio bytes in real-time (320 bytes / 40ms) to the camera speaker,
// emulating the microphone talk channel.
func (m *Manager) PlayG711A(name string, g711a []byte) error {
	if len(g711a) == 0 {
		return errors.New("empty audio payload")
	}
	m.mu.RLock()
	sess := m.session
	paused := m.paused
	m.mu.RUnlock()
	if sess == nil || paused {
		return errors.New("camera offline")
	}

	m.StopAudioPlayback()

	ctx, cancel := context.WithCancel(context.Background())
	m.playMu.Lock()
	m.playCancel = cancel
	m.playActive = true
	m.playFile = name
	m.playProg = 0
	m.playMu.Unlock()

	go func() {
		defer func() {
			_ = m.StopTalk()
			m.playMu.Lock()
			if m.playActive {
				m.playActive = false
				m.playProg = 0
				m.playCancel = nil
			}
			m.playMu.Unlock()
		}()

		if err := m.StartTalk(); err != nil {
			log.Printf("[audio] speaker start failed: %v", err)
			return
		}
		// Give camera speaker amplifier a brief moment to open cleanly.
		select {
		case <-ctx.Done():
			return
		case <-time.After(80 * time.Millisecond):
		}

		const chunkSize = 320 // 40ms @ 8000 Hz G.711A
		const alawSilence = 0xD5
		total := len(g711a)
		ticker := time.NewTicker(40 * time.Millisecond)
		defer ticker.Stop()

		chunk := make([]byte, chunkSize)
		for off := 0; off < total; off += chunkSize {
			end := off + chunkSize
			if end > total {
				copy(chunk, g711a[off:total])
				for i := total - off; i < chunkSize; i++ {
					chunk[i] = alawSilence
				}
			} else {
				copy(chunk, g711a[off:end])
			}

			if err := m.SendTalkG711A(chunk); err != nil {
				log.Printf("[audio] playback chunk err: %v", err)
				return
			}

			prog := float64(end) / float64(total)
			if prog > 1 {
				prog = 1
			}
			m.playMu.Lock()
			m.playProg = prog
			m.playMu.Unlock()

			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
		// Let final audio buffer drain before SPEAKER_STOP.
		select {
		case <-ctx.Done():
		case <-time.After(120 * time.Millisecond):
		}
	}()

	return nil
}

// Internal protocol parsers.

func (m *Manager) onChannelData(ch byte, data []byte) {
	switch ch {
	case ChannelCommand:
		m.parseCommandStream(data)
	case ChannelLive:
		m.parseLiveStream(data)
	}
}

func (m *Manager) parseCommandStream(data []byte) {
	m.parserMu.Lock()
	defer m.parserMu.Unlock()

	m.cmdBuf = append(m.cmdBuf, data...)
	magicBytes := []byte{0x88, 0x88, 0x76, 0x76} // 0x76768888 LE

	for len(m.cmdBuf) >= 24 {
		idx := bytes.Index(m.cmdBuf, magicBytes)
		if idx < 0 {
			m.cmdBuf = m.cmdBuf[:0]
			return
		}
		if idx > 0 {
			m.cmdBuf = m.cmdBuf[idx:]
		}
		if len(m.cmdBuf) < 24 {
			return
		}
		hdr, err := ParseCommandHeader(m.cmdBuf[:24])
		if err != nil {
			m.cmdBuf = m.cmdBuf[4:]
			continue
		}
		total := 24 + int(hdr.PayloadLen)
		if total > 1024*1024 {
			m.cmdBuf = m.cmdBuf[4:]
			continue
		}
		if len(m.cmdBuf) < total {
			return
		}
		payload := make([]byte, hdr.PayloadLen)
		copy(payload, m.cmdBuf[24:total])
		m.cmdBuf = m.cmdBuf[total:]

		go m.handleCommandResponse(hdr.CmdID, payload)
	}
}

func (m *Manager) handleCommandResponse(cmdID uint32, payload []byte) {
	switch cmdID {
	case CmdLogin:
		log.Printf("[ppcs] login OK (len=%d)", len(payload))
		m.mu.RLock()
		sess := m.session
		audioOn := m.audioOn
		m.mu.RUnlock()
		if sess != nil {
			_ = sess.WriteChannel(ChannelCommand, BuildGetDeviceInfoFrame())
			_ = sess.WriteChannel(ChannelCommand, BuildLiveStartFrame(1, 2, 0))
			if audioOn {
				_ = sess.WriteChannel(ChannelCommand, BuildAudioStartFrame(0))
			}
		}
	case CmdDeviceInfoResp:
		info, err := ParseDeviceInfo(payload)
		if err == nil {
			m.mu.Lock()
			m.deviceInfo = &info
			m.mu.Unlock()
			log.Printf("[ppcs] device info: %s/%s fw=%s", info.Model, info.Vendor, info.Firmware)
		}
	case CmdLiveStartResp:
		info, err := ParseLiveStartResp(payload)
		if err == nil {
			m.mu.Lock()
			m.streamInfo = &info
			m.state = "streaming"
			m.mu.Unlock()
			log.Printf("[ppcs] live stream started: %dx%d video_codec=%d audio_codec=%d", info.Width, info.Height, info.VideoCodec, info.AudioCodec)
		}
	}
}

var liveHeaderFlags = [][]byte{
	{0x18, 0x05, 0x86, 0x19}, // StartFrameFlag (428213528)
	{0x01, 0x10, 0x86, 0x19}, // VideoFrameFlag (428216305)
	{0x02, 0x10, 0x86, 0x19}, // AudioFrameFlag (428216306)
	{0x20, 0x05, 0x86, 0x19}, // TargetFrameFlag (428213536)
	{0x18, 0xFB, 0xFF, 0x20}, // EndFrameFlag (553649432)
}

func findNextLiveFlag(buf []byte) int {
	best := -1
	for _, pat := range liveHeaderFlags {
		if idx := bytes.Index(buf, pat); idx >= 0 {
			if best < 0 || idx < best {
				best = idx
			}
		}
	}
	return best
}

func isValidLiveFlag(flag uint32) bool {
	return flag == StartFrameFlag || flag == VideoFrameFlag || flag == AudioFrameFlag || flag == TargetFrameFlag || flag == EndFrameFlag
}

func (m *Manager) parseLiveStream(data []byte) {
	m.parserMu.Lock()
	defer m.parserMu.Unlock()

	m.liveBuf = append(m.liveBuf, data...)
	// Guard against runaway memory if stream corrupts.
	if len(m.liveBuf) > 4*1024*1024 {
		m.liveBuf = m.liveBuf[len(m.liveBuf)-256*1024:]
	}

	for len(m.liveBuf) >= 32 {
		flag := binary.LittleEndian.Uint32(m.liveBuf[0:4])
		if !isValidLiveFlag(flag) {
			idx := findNextLiveFlag(m.liveBuf[1:])
			if idx < 0 {
				if len(m.liveBuf) > 3 {
					m.liveBuf = m.liveBuf[len(m.liveBuf)-3:]
				}
				return
			}
			m.liveBuf = m.liveBuf[1+idx:]
			if len(m.liveBuf) < 32 {
				return
			}
		}

		hdr, err := ParseLiveAVHeader(m.liveBuf[:32])
		if err != nil || hdr.Length == 0 || hdr.Length > 2*1024*1024 {
			m.liveBuf = m.liveBuf[4:]
			continue
		}

		total := 32 + int(hdr.Length)
		if len(m.liveBuf) < total {
			return
		}

		payload := make([]byte, hdr.Length)
		copy(payload, m.liveBuf[32:total])
		m.liveBuf = m.liveBuf[total:]

		m.bytesWin.Add(uint64(hdr.Length))

		if hdr.IsVideo() && !hdr.IsAudio() {
			m.framesWin.Add(1)
			vf := VideoFrame{
				Data:       payload,
				PTS:        hdr.PTS,
				IsKeyframe: hdr.IsKeyframe() || containsIDR(payload),
				CodecID:    hdr.CodecID,
				ReceivedAt: time.Now(),
			}
			m.dispatchVideo(vf)
		} else if hdr.IsAudio() {
			af := AudioFrame{
				Data:       payload,
				PTS:        hdr.PTS,
				ReceivedAt: time.Now(),
			}
			m.dispatchAudio(af)
		}
	}
}

func containsIDR(annexB []byte) bool {
	// Quick scan for H.264 NAL type 5 (IDR) or 7 (SPS).
	for i := 0; i+4 < len(annexB); i++ {
		if annexB[i] == 0 && annexB[i+1] == 0 {
			var nal byte
			if annexB[i+2] == 1 {
				nal = annexB[i+3] & 0x1F
			} else if annexB[i+2] == 0 && annexB[i+3] == 1 && i+4 < len(annexB) {
				nal = annexB[i+4] & 0x1F
			} else {
				continue
			}
			if nal == 5 || nal == 7 {
				return true
			}
		}
	}
	return false
}

func (m *Manager) dispatchVideo(vf VideoFrame) {
	m.subMu.RLock()
	if vf.IsKeyframe {
		m.subMu.RUnlock()
		m.subMu.Lock()
		cp := vf
		m.lastKey = &cp
		for ch := range m.videoSubs {
			select {
			case ch <- vf:
			default:
				// Drop oldest frame for slow client so latency stays minimal.
				select {
				case <-ch:
				default:
				}
				select {
				case ch <- vf:
				default:
				}
			}
		}
		m.subMu.Unlock()
		return
	}
	for ch := range m.videoSubs {
		select {
		case ch <- vf:
		default:
		}
	}
	m.subMu.RUnlock()
}

func (m *Manager) dispatchAudio(af AudioFrame) {
	m.subMu.RLock()
	for ch := range m.audioSubs {
		select {
		case ch <- af:
		default:
		}
	}
	m.subMu.RUnlock()
}

func (m *Manager) metricsLoop(ctx context.Context) {
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			f := m.framesWin.Swap(0)
			b := m.bytesWin.Swap(0)
			m.fpsVal.Store(f * 100)
			kbps := (float64(b) * 8.0) / 1000.0
			m.bitrateVal.Store(uint64(kbps * 100))
		}
	}
}
