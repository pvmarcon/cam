package web

import (
	"context"
	"embed"
	"encoding/json"
	"io"
	"io/fs"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pvmarcon/cam/daemon/internal/audio"
	"github.com/pvmarcon/cam/daemon/internal/fmp4"
	"github.com/pvmarcon/cam/daemon/internal/ppcs"
)

//go:embed static/*
var staticFS embed.FS

var upgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 256 * 1024,
	CheckOrigin: func(r *http.Request) bool {
		return true // LAN personal daemon
	},
}

// Server serves the Linear-inspired web UI, REST API, and live media WebSockets.
type Server struct {
	mgr        *ppcs.Manager
	cameraName string
	mux        *http.ServeMux
}

func NewServer(mgr *ppcs.Manager, cameraName string) *Server {
	if cameraName == "" {
		cameraName = "Porta da frente"
	}
	s := &Server{
		mgr:        mgr,
		cameraName: cameraName,
		mux:        http.NewServeMux(),
	}
	s.routes()
	return s
}

func (s *Server) Handler() http.Handler {
	return s.mux
}

func (s *Server) routes() {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		panic(err)
	}
	fileServer := http.FileServer(http.FS(sub))

	s.mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	s.mux.HandleFunc("/api/status", s.handleStatus)
	s.mux.HandleFunc("/api/discover", s.handleDiscover)
	s.mux.HandleFunc("/api/connect", s.handleConnect)
	s.mux.HandleFunc("/api/disconnect", s.handleDisconnect)
	s.mux.HandleFunc("/api/reconnect", s.handleReconnect)
	s.mux.HandleFunc("/api/ptz", s.handlePTZ)
	s.mux.HandleFunc("/api/audio", s.handleAudioToggle)
	s.mux.HandleFunc("/api/audio/play", s.handleAudioPlay)
	s.mux.HandleFunc("/api/audio/honk", s.handleAudioHonk)
	s.mux.HandleFunc("/api/audio/stop", s.handleAudioStop)
	s.mux.HandleFunc("/api/settings/volume", s.handleVolume)
	s.mux.HandleFunc("/api/settings/motion", s.handleMotion)

	s.mux.HandleFunc("/ws/video", s.handleWSVideo)
	s.mux.HandleFunc("/ws/audio", s.handleWSAudio)

	s.mux.Handle("/", fileServer)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	type resp struct {
		Name string `json:"name"`
		ppcs.StatusSnapshot
	}
	writeJSON(w, http.StatusOK, resp{
		Name:           s.cameraName,
		StatusSnapshot: s.mgr.Status(),
	})
}

func (s *Server) handleDiscover(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	cams, err := s.mgr.ScanLAN(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cameras": cams})
}

func (s *Server) handleConnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	s.mgr.Connect()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true, "paused": false})
}

func (s *Server) handleDisconnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	s.mgr.Disconnect()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true, "paused": true})
}

func (s *Server) handleReconnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	s.mgr.Reconnect()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handlePTZ(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	var req struct {
		Direction string `json:"direction"`
		Speed     byte   `json:"speed"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if req.Direction == "origin" {
		if err := s.mgr.SendOrigin(); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	dir, err := ppcs.ParseDirection(req.Direction)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := s.mgr.SendPTZ(dir, req.Speed); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAudioToggle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if err := s.mgr.SetAudioEnabled(req.Enabled); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true, "enabled": req.Enabled})
}

func (s *Server) handleAudioPlay(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	// Limit upload size to 16 MB (supports long WAVs or ~34 minutes of 8kHz G.711A).
	body, err := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read body"})
		return
	}
	if len(body) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "empty audio payload"})
		return
	}

	g711a := body
	if audio.IsWAV(body) {
		g711a, err = audio.WAVToG711A(body)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid WAV: " + err.Error()})
			return
		}
	}

	name := r.URL.Query().Get("name")
	if name == "" {
		name = "audio"
	}
	if err := s.mgr.PlayG711A(name, g711a); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	durationSec := float64(len(g711a)) / float64(audio.TargetSampleRate)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"name":        name,
		"bytes":       len(g711a),
		"durationSec": durationSec,
	})
}

func (s *Server) handleAudioHonk(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	honk := audio.GenerateHonkG711A()
	if err := s.mgr.PlayG711A("honk", honk); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"bytes":       len(honk),
		"durationSec": float64(len(honk)) / float64(audio.TargetSampleRate),
	})
}

func (s *Server) handleAudioStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	s.mgr.StopAudioPlayback()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleVolume(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	var req struct {
		In  uint32 `json:"in"`
		Out uint32 `json:"out"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if err := s.mgr.SetVolume(req.In, req.Out); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleMotion(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	var req struct {
		Sensitivity uint32 `json:"sensitivity"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if err := s.mgr.SetMotionDetect(req.Sensitivity); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleWSVideo streams live H.264 packaged as MSE-ready fragmented MP4 segments.
func (s *Server) handleWSVideo(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	// Drain client messages so ping/close frames are handled cleanly.
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()

	videoCh, unsub := s.mgr.SubscribeVideo()
	defer unsub()

	status := s.mgr.Status()
	width, height := uint16(1280), uint16(720)
	if status.Stream != nil && status.Stream.Width > 0 && status.Stream.Height > 0 {
		width = uint16(status.Stream.Width)
		height = uint16(status.Stream.Height)
	}

	muxer := fmp4.NewMuxer(width, height)
	sentInit := false

	pingTicker := time.NewTicker(15 * time.Second)
	defer pingTicker.Stop()

	for {
		select {
		case <-done:
			return
		case <-pingTicker.C:
			_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if err := conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		case frame := <-videoCh:
			if !sentInit && !frame.IsKeyframe {
				continue
			}
			initSeg, mediaSeg := muxer.WriteFrame(frame.Data, frame.PTS)
			if len(initSeg) > 0 {
				meta, _ := json.Marshal(map[string]any{
					"type":   "init",
					"codec":  muxer.CodecString(),
					"mime":   `video/mp4; codecs="` + muxer.CodecString() + `"`,
					"width":  width,
					"height": height,
				})
				_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
				if err := conn.WriteMessage(websocket.TextMessage, meta); err != nil {
					return
				}
				if err := conn.WriteMessage(websocket.BinaryMessage, initSeg); err != nil {
					return
				}
				sentInit = true
			}
			if sentInit && len(mediaSeg) > 0 {
				_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
				if err := conn.WriteMessage(websocket.BinaryMessage, mediaSeg); err != nil {
					return
				}
			}
		}
	}
}

// handleWSAudio streams camera G.711A audio to the browser and accepts G.711A talkback audio from browser.
func (s *Server) handleWSAudio(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	var writeMu sync.Mutex
	done := make(chan struct{})

	// Read loop for push-to-talk control JSON & binary G.711A frames from browser.
	go func() {
		defer close(done)
		talkStarted := false
		defer func() {
			if talkStarted {
				_ = s.mgr.StopTalk()
			}
		}()

		for {
			msgType, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			switch msgType {
			case websocket.TextMessage:
				var ctrl struct {
					Action string `json:"action"`
				}
				if json.Unmarshal(data, &ctrl) == nil {
					switch ctrl.Action {
					case "talk_start":
						if err := s.mgr.StartTalk(); err == nil {
							talkStarted = true
						}
					case "talk_stop":
						talkStarted = false
						_ = s.mgr.StopTalk()
					}
				}
			case websocket.BinaryMessage:
				if talkStarted && len(data) > 0 {
					if err := s.mgr.SendTalkG711A(data); err != nil {
						log.Printf("[audio] talk write err: %v", err)
					}
				}
			}
		}
	}()

	audioCh, unsub := s.mgr.SubscribeAudio()
	defer unsub()

	for {
		select {
		case <-done:
			return
		case af := <-audioCh:
			writeMu.Lock()
			_ = conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
			err := conn.WriteMessage(websocket.BinaryMessage, af.Data)
			writeMu.Unlock()
			if err != nil {
				return
			}
		}
	}
}
