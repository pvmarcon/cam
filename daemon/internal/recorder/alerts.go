package recorder

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/pvmarcon/cam/daemon/internal/ppcs"
	"github.com/pvmarcon/cam/daemon/internal/store"
)

// AlertEvent records a motion detection or test notification event.
type AlertEvent struct {
	Timestamp time.Time `json:"timestamp"`
	Kind      string    `json:"kind"` // "motion" | "test"
	Score     float64   `json:"score"`
	ClipName  string    `json:"clipName,omitempty"`
	Delivered []string  `json:"delivered,omitempty"`
	Errors    []string  `json:"errors,omitempty"`
}

// AlertManager analyzes live H.264 P-frame bitrate spikes (zero-CPU VBR motion detection),
// saves post-trigger ring buffer MP4 clips, and dispatches Discord / Telegram / Webhook alerts.
type AlertManager struct {
	st         *store.Store
	ring       *RingBuffer
	cameraName string

	mu            sync.RWMutex
	baselineBytes float64
	warmupFrames  int
	streak        int
	lastAlert     time.Time
	suppressUntil time.Time
	events        []AlertEvent

	// Current video size for MP4 muxing.
	width  uint16
	height uint16
}

func NewAlertManager(st *store.Store, ring *RingBuffer, cameraName string) *AlertManager {
	if cameraName == "" {
		cameraName = "Porta da frente"
	}
	return &AlertManager{
		st:         st,
		ring:       ring,
		cameraName: cameraName,
		width:      1280,
		height:     720,
	}
}

func (a *AlertManager) SetVideoSize(w, h uint16) {
	if w == 0 || h == 0 {
		return
	}
	a.mu.Lock()
	a.width = w
	a.height = h
	a.mu.Unlock()
}

// SuppressFor pauses motion triggers while PTZ motors move so panning doesn't cause false alerts.
func (a *AlertManager) SuppressFor(d time.Duration) {
	a.mu.Lock()
	until := time.Now().Add(d)
	if until.After(a.suppressUntil) {
		a.suppressUntil = until
	}
	a.streak = 0
	a.mu.Unlock()
}

// ResetBaseline clears the rolling P-frame baseline (e.g. after reconnect).
func (a *AlertManager) ResetBaseline() {
	a.mu.Lock()
	a.baselineBytes = 0
	a.warmupFrames = 0
	a.streak = 0
	a.mu.Unlock()
}

func (a *AlertManager) RecentEvents() []AlertEvent {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]AlertEvent, len(a.events))
	copy(out, a.events)
	return out
}

// ObserveFrame feeds one H.264 frame into the VBR motion detector.
func (a *AlertManager) ObserveFrame(f ppcs.VideoFrame) {
	if f.IsKeyframe {
		return // Keyframes are always large; motion signal lives in P-frames.
	}

	cfg := a.st.GetAlertConfig()
	if !cfg.Enabled {
		return
	}

	size := float64(len(f.Data))
	now := time.Now()

	a.mu.Lock()
	if now.Before(a.suppressUntil) {
		a.mu.Unlock()
		return
	}

	// Warmup first 45 P-frames (~3s) to establish static scene baseline.
	if a.warmupFrames < 45 {
		if a.baselineBytes == 0 {
			a.baselineBytes = size
		} else {
			a.baselineBytes = a.baselineBytes*0.90 + size*0.10
		}
		a.warmupFrames++
		a.mu.Unlock()
		return
	}

	// Sensitivity 1..100 maps to spike multiplier 4.2x (low sens) down to 1.6x (high sens).
	sens := float64(cfg.Sensitivity)
	if sens < 1 {
		sens = 1
	} else if sens > 100 {
		sens = 100
	}
	multiplier := 4.2 - (sens/100.0)*2.6
	minFloor := 2200.0 // ignore tiny noise spikes in total darkness

	ratio := 0.0
	if a.baselineBytes > 0 {
		ratio = size / a.baselineBytes
	}

	triggered := false
	if size >= minFloor && ratio >= multiplier {
		a.streak++
		if a.streak >= 4 && now.Sub(a.lastAlert) >= time.Duration(cfg.CooldownSec)*time.Second {
			a.lastAlert = now
			a.streak = 0
			triggered = true
		}
	} else {
		a.streak = 0
		// Slowly adapt baseline to lighting changes (day/night/IR).
		a.baselineBytes = a.baselineBytes*0.97 + size*0.03
	}
	w, h := a.width, a.height
	a.mu.Unlock()

	if triggered {
		log.Printf("[alerts] motion detected (ratio=%.2fx, baseline=%.0fB, frame=%.0fB)", ratio, a.baselineBytes, size)
		go a.handleTrigger("motion", ratio, cfg, w, h)
	}
}

// SendTest triggers an immediate test alert (optionally attaching current ring buffer clip).
func (a *AlertManager) SendTest(ctx context.Context) AlertEvent {
	cfg := a.st.GetAlertConfig()
	a.mu.Lock()
	w, h := a.width, a.height
	a.mu.Unlock()
	return a.dispatchAlert(ctx, "test", 1.0, cfg, w, h)
}

func (a *AlertManager) handleTrigger(kind string, score float64, cfg store.AlertConfig, w, h uint16) {
	// Wait 3s after trigger so the saved ring buffer clip includes post-event action!
	time.Sleep(3 * time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	a.dispatchAlert(ctx, kind, score, cfg, w, h)
}

func (a *AlertManager) dispatchAlert(ctx context.Context, kind string, score float64, cfg store.AlertConfig, w, h uint16) AlertEvent {
	ev := AlertEvent{
		Timestamp: time.Now(),
		Kind:      kind,
		Score:     score,
	}

	var clipPath string
	if cfg.AttachClip || kind == "motion" {
		if clip, err := a.ring.SaveClip(kind, w, h); err == nil {
			ev.ClipName = clip.Name
			if p, err := a.ring.ClipPath(clip.Name); err == nil {
				clipPath = p
			}
		}
	}

	msg := fmt.Sprintf("[%s] Movimento detectado (%s · %.1fx)", a.cameraName, ev.Timestamp.Format("15:04:05"), score)
	if kind == "test" {
		msg = fmt.Sprintf("[%s] Alerta de teste enviado (%s)", a.cameraName, ev.Timestamp.Format("15:04:05"))
	}

	attach := clipPath
	if !cfg.AttachClip {
		attach = ""
	}

	if cfg.DiscordWebhook != "" {
		if err := sendDiscord(ctx, cfg.DiscordWebhook, msg, attach); err != nil {
			ev.Errors = append(ev.Errors, "discord: "+err.Error())
		} else {
			ev.Delivered = append(ev.Delivered, "discord")
		}
	}

	if cfg.TelegramBotToken != "" && cfg.TelegramChatID != "" {
		if err := sendTelegram(ctx, cfg.TelegramBotToken, cfg.TelegramChatID, msg, attach); err != nil {
			ev.Errors = append(ev.Errors, "telegram: "+err.Error())
		} else {
			ev.Delivered = append(ev.Delivered, "telegram")
		}
	}

	if cfg.WebhookURL != "" {
		if err := sendGenericWebhook(ctx, cfg.WebhookURL, a.cameraName, ev); err != nil {
			ev.Errors = append(ev.Errors, "webhook: "+err.Error())
		} else {
			ev.Delivered = append(ev.Delivered, "webhook")
		}
	}

	a.mu.Lock()
	a.events = append([]AlertEvent{ev}, a.events...)
	if len(a.events) > 30 {
		a.events = a.events[:30]
	}
	a.mu.Unlock()
	return ev
}

func sendDiscord(ctx context.Context, webhookURL, content, clipPath string) error {
	client := &http.Client{Timeout: 15 * time.Second}
	if clipPath != "" {
		raw, err := os.ReadFile(clipPath)
		if err == nil && len(raw) < 9*1024*1024 { // Discord standard upload limit ~10MB
			var body bytes.Buffer
			mw := multipart.NewWriter(&body)
			payloadJSON, _ := json.Marshal(map[string]string{"content": content})
			_ = mw.WriteField("payload_json", string(payloadJSON))
			fw, err := mw.CreateFormFile("files[0]", filepath.Base(clipPath))
			if err == nil {
				_, _ = fw.Write(raw)
				_ = mw.Close()
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL, &body)
				if err != nil {
					return err
				}
				req.Header.Set("Content-Type", mw.FormDataContentType())
				resp, err := client.Do(req)
				if err != nil {
					return err
				}
				resp.Body.Close()
				if resp.StatusCode >= 200 && resp.StatusCode < 300 {
					return nil
				}
				return fmt.Errorf("HTTP %d", resp.StatusCode)
			}
		}
	}

	payload, _ := json.Marshal(map[string]string{"content": content})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

func sendTelegram(ctx context.Context, botToken, chatID, caption, clipPath string) error {
	client := &http.Client{Timeout: 18 * time.Second}
	if clipPath != "" {
		raw, err := os.ReadFile(clipPath)
		if err == nil && len(raw) < 45*1024*1024 {
			var body bytes.Buffer
			mw := multipart.NewWriter(&body)
			_ = mw.WriteField("chat_id", chatID)
			_ = mw.WriteField("caption", caption)
			fw, err := mw.CreateFormFile("video", filepath.Base(clipPath))
			if err == nil {
				_, _ = fw.Write(raw)
				_ = mw.Close()
				url := fmt.Sprintf("https://api.telegram.org/bot%s/sendVideo", botToken)
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, &body)
				if err != nil {
					return err
				}
				req.Header.Set("Content-Type", mw.FormDataContentType())
				resp, err := client.Do(req)
				if err != nil {
					return err
				}
				resp.Body.Close()
				if resp.StatusCode >= 200 && resp.StatusCode < 300 {
					return nil
				}
				return fmt.Errorf("HTTP %d", resp.StatusCode)
			}
		}
	}

	url := fmt.Sprintf("https://api.telegram.org/bot%s/sendMessage", botToken)
	payload, _ := json.Marshal(map[string]string{
		"chat_id": chatID,
		"text":    caption,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

func sendGenericWebhook(ctx context.Context, url, cameraName string, ev AlertEvent) error {
	payload, _ := json.Marshal(map[string]any{
		"event":     ev.Kind,
		"camera":    cameraName,
		"timestamp": ev.Timestamp.Format(time.RFC3339),
		"score":     ev.Score,
		"clipName":  ev.ClipName,
	})
	client := &http.Client{Timeout: 10 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}
