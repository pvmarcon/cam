package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// PTZPreset stores a named camera position relative to calibrated origin (in milliseconds).
type PTZPreset struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	PanMs  int    `json:"panMs"`
	TiltMs int    `json:"tiltMs"`
}

// AlertConfig stores motion detection and notification settings.
type AlertConfig struct {
	Enabled          bool   `json:"enabled"`
	Sensitivity      int    `json:"sensitivity"` // 1..100 (higher = more sensitive)
	CooldownSec      int    `json:"cooldownSec"` // minimum seconds between alerts
	AttachClip       bool   `json:"attachClip"`  // attach saved MP4 clip to Discord/Telegram
	DiscordWebhook   string `json:"discordWebhook"`
	TelegramBotToken string `json:"telegramBotToken"`
	TelegramChatID   string `json:"telegramChatId"`
	WebhookURL       string `json:"webhookUrl"`
}

// CustomSound stores metadata for a user-saved soundboard clip.
type CustomSound struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Builtin     bool    `json:"builtin"`
	DurationSec float64 `json:"durationSec"`
}

type persistedConfig struct {
	Presets []PTZPreset   `json:"presets"`
	Alerts  AlertConfig   `json:"alerts"`
	Sounds  []CustomSound `json:"sounds"`
}

// Store manages persistent JSON config, custom soundboard clips, and saved MP4 clips.
type Store struct {
	mu        sync.RWMutex
	dir       string
	clipsDir  string
	soundsDir string
	cfgPath   string
	cfg       persistedConfig
}

func New(dataDir string) *Store {
	if dataDir == "" {
		dataDir = "./data"
	}
	s := &Store{
		dir:       dataDir,
		clipsDir:  filepath.Join(dataDir, "clips"),
		soundsDir: filepath.Join(dataDir, "sounds"),
		cfgPath:   filepath.Join(dataDir, "config.json"),
		cfg: persistedConfig{
			Presets: []PTZPreset{
				{ID: "home", Name: "Centro", PanMs: 0, TiltMs: 0},
			},
			Alerts: AlertConfig{
				Enabled:     false,
				Sensitivity: 60,
				CooldownSec: 45,
				AttachClip:  true,
			},
		},
	}

	_ = os.MkdirAll(s.clipsDir, 0o755)
	_ = os.MkdirAll(s.soundsDir, 0o755)
	s.load()
	return s
}

func (s *Store) ClipsDir() string  { return s.clipsDir }
func (s *Store) SoundsDir() string { return s.soundsDir }

func (s *Store) load() {
	raw, err := os.ReadFile(s.cfgPath)
	if err != nil {
		return
	}
	var loaded persistedConfig
	if json.Unmarshal(raw, &loaded) == nil {
		if loaded.Alerts.Sensitivity <= 0 {
			loaded.Alerts.Sensitivity = 60
		}
		if loaded.Alerts.CooldownSec <= 0 {
			loaded.Alerts.CooldownSec = 45
		}
		s.cfg = loaded
	}
}

func (s *Store) saveLocked() error {
	_ = os.MkdirAll(s.dir, 0o755)
	raw, err := json.MarshalIndent(s.cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.cfgPath, raw, 0o644)
}

func newID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Presets CRUD.

func (s *Store) ListPresets() []PTZPreset {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]PTZPreset, len(s.cfg.Presets))
	copy(out, s.cfg.Presets)
	return out
}

func (s *Store) GetPreset(id string) (PTZPreset, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.cfg.Presets {
		if p.ID == id {
			return p, true
		}
	}
	return PTZPreset{}, false
}

func (s *Store) SavePreset(name string, panMs, tiltMs int) (PTZPreset, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return PTZPreset{}, errors.New("preset name required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	// Overwrite if same name exists (case-insensitive).
	for i := range s.cfg.Presets {
		if strings.EqualFold(s.cfg.Presets[i].Name, name) {
			s.cfg.Presets[i].PanMs = panMs
			s.cfg.Presets[i].TiltMs = tiltMs
			_ = s.saveLocked()
			return s.cfg.Presets[i], nil
		}
	}

	p := PTZPreset{
		ID:     newID(),
		Name:   name,
		PanMs:  panMs,
		TiltMs: tiltMs,
	}
	s.cfg.Presets = append(s.cfg.Presets, p)
	_ = s.saveLocked()
	return p, nil
}

func (s *Store) DeletePreset(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, p := range s.cfg.Presets {
		if p.ID == id {
			s.cfg.Presets = append(s.cfg.Presets[:i], s.cfg.Presets[i+1:]...)
			_ = s.saveLocked()
			return true
		}
	}
	return false
}

// Alerts config.

func (s *Store) GetAlertConfig() AlertConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.Alerts
}

func (s *Store) SetAlertConfig(ac AlertConfig) AlertConfig {
	if ac.Sensitivity < 1 {
		ac.Sensitivity = 1
	} else if ac.Sensitivity > 100 {
		ac.Sensitivity = 100
	}
	if ac.CooldownSec < 5 {
		ac.CooldownSec = 5
	} else if ac.CooldownSec > 3600 {
		ac.CooldownSec = 3600
	}
	s.mu.Lock()
	s.cfg.Alerts = ac
	_ = s.saveLocked()
	s.mu.Unlock()
	return ac
}

// Custom Soundboard Clips.

func (s *Store) ListCustomSounds() []CustomSound {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]CustomSound, len(s.cfg.Sounds))
	copy(out, s.cfg.Sounds)
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

func (s *Store) AddCustomSound(name string, g711a []byte) (CustomSound, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "Áudio"
	}
	if len(g711a) == 0 {
		return CustomSound{}, errors.New("empty audio")
	}

	id := "snd-" + newID()
	_ = os.MkdirAll(s.soundsDir, 0o755)
	if err := os.WriteFile(filepath.Join(s.soundsDir, id+".g711a"), g711a, 0o644); err != nil {
		return CustomSound{}, err
	}

	snd := CustomSound{
		ID:          id,
		Name:        name,
		Builtin:     false,
		DurationSec: float64(len(g711a)) / 8000.0,
	}

	s.mu.Lock()
	s.cfg.Sounds = append(s.cfg.Sounds, snd)
	_ = s.saveLocked()
	s.mu.Unlock()
	return snd, nil
}

func (s *Store) LoadCustomSound(id string) (CustomSound, []byte, error) {
	if strings.ContainsAny(id, `/\..`) {
		return CustomSound{}, nil, errors.New("invalid sound id")
	}
	s.mu.RLock()
	var found *CustomSound
	for i := range s.cfg.Sounds {
		if s.cfg.Sounds[i].ID == id {
			cp := s.cfg.Sounds[i]
			found = &cp
			break
		}
	}
	s.mu.RUnlock()
	if found == nil {
		return CustomSound{}, nil, os.ErrNotExist
	}
	data, err := os.ReadFile(filepath.Join(s.soundsDir, id+".g711a"))
	if err != nil {
		return CustomSound{}, nil, err
	}
	return *found, data, nil
}

func (s *Store) DeleteCustomSound(id string) bool {
	if strings.ContainsAny(id, `/\..`) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, snd := range s.cfg.Sounds {
		if snd.ID == id {
			s.cfg.Sounds = append(s.cfg.Sounds[:i], s.cfg.Sounds[i+1:]...)
			_ = os.Remove(filepath.Join(s.soundsDir, id+".g711a"))
			_ = s.saveLocked()
			return true
		}
	}
	return false
}
