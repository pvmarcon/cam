package recorder

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pvmarcon/cam/daemon/internal/fmp4"
	"github.com/pvmarcon/cam/daemon/internal/ppcs"
)

// ClipInfo describes a saved MP4 video clip on disk.
type ClipInfo struct {
	Name        string    `json:"name"`
	SizeBytes   int64     `json:"sizeBytes"`
	DurationSec float64   `json:"durationSec"`
	CreatedAt   time.Time `json:"createdAt"`
	Reason      string    `json:"reason"`
}

// RingStats reports live memory & duration of the 30-second H.264 ring buffer.
type RingStats struct {
	WindowSec   int     `json:"windowSec"`
	DurationSec float64 `json:"durationSec"`
	Frames      int     `json:"frames"`
	Bytes       int64   `json:"bytes"`
	ClipsCount  int     `json:"clipsCount"`
}

// RingBuffer keeps a rolling window (e.g. 30 seconds) of raw H.264 frames in RAM
// and writes instant, browser/VLC-playable MP4 clips with zero FFmpeg dependency.
type RingBuffer struct {
	mu       sync.RWMutex
	window   time.Duration
	clipsDir string
	maxClips int
	frames   []ppcs.VideoFrame
	bytes    int64
}

func NewRingBuffer(clipsDir string, window time.Duration, maxClips int) *RingBuffer {
	if window <= 0 {
		window = 30 * time.Second
	}
	if maxClips <= 0 {
		maxClips = 50
	}
	_ = os.MkdirAll(clipsDir, 0o755)
	return &RingBuffer{
		window:   window,
		clipsDir: clipsDir,
		maxClips: maxClips,
		frames:   make([]ppcs.VideoFrame, 0, 512),
	}
}

// Push appends a live H.264 frame and evicts expired frames outside the rolling window.
func (r *RingBuffer) Push(f ppcs.VideoFrame) {
	// Defensive copy of frame slice so buffer owns its bytes cleanly.
	cp := f
	cp.Data = append([]byte(nil), f.Data...)

	r.mu.Lock()
	r.frames = append(r.frames, cp)
	r.bytes += int64(len(cp.Data))

	cutoff := cp.ReceivedAt.Add(-r.window)
	// Evict old frames while trying to keep cut aligned at a keyframe when possible.
	drop := 0
	for drop < len(r.frames)-1 && r.frames[drop].ReceivedAt.Before(cutoff) {
		drop++
	}
	if drop > 0 {
		for i := 0; i < drop; i++ {
			r.bytes -= int64(len(r.frames[i].Data))
		}
		r.frames = append([]ppcs.VideoFrame(nil), r.frames[drop:]...)
	}
	r.mu.Unlock()
}

// Clear empties the ring buffer (e.g. on disconnect).
func (r *RingBuffer) Clear() {
	r.mu.Lock()
	r.frames = r.frames[:0]
	r.bytes = 0
	r.mu.Unlock()
}

func (r *RingBuffer) Stats() RingStats {
	r.mu.RLock()
	n := len(r.frames)
	b := r.bytes
	var dur float64
	if n >= 2 {
		dur = r.frames[n-1].ReceivedAt.Sub(r.frames[0].ReceivedAt).Seconds()
	}
	r.mu.RUnlock()

	clips := r.ListClips()
	return RingStats{
		WindowSec:   int(r.window.Seconds()),
		DurationSec: dur,
		Frames:      n,
		Bytes:       b,
		ClipsCount:  len(clips),
	}
}

// SaveClip muxes the current ring buffer contents (starting at the earliest keyframe)
// into a playable fragmented MP4 file on disk.
func (r *RingBuffer) SaveClip(reason string, width, height uint16) (ClipInfo, error) {
	if reason == "" {
		reason = "manual"
	}
	reason = sanitizeToken(reason)

	r.mu.RLock()
	snapshot := make([]ppcs.VideoFrame, len(r.frames))
	copy(snapshot, r.frames)
	r.mu.RUnlock()

	if len(snapshot) == 0 {
		return ClipInfo{}, errors.New("ring buffer is empty (no frames yet)")
	}

	// Find earliest keyframe so MP4 starts cleanly.
	startIdx := -1
	for i, f := range snapshot {
		if f.IsKeyframe {
			startIdx = i
			break
		}
	}
	if startIdx < 0 {
		return ClipInfo{}, errors.New("no keyframe in ring buffer yet")
	}
	slice := snapshot[startIdx:]

	muxer := fmp4.NewMuxer(width, height)
	var out []byte
	gotInit := false
	written := 0
	for _, f := range slice {
		initSeg, mediaSeg := muxer.WriteFrame(f.Data, f.PTS)
		if !gotInit && len(initSeg) > 0 {
			out = append(out, initSeg...)
			gotInit = true
		}
		if gotInit && len(mediaSeg) > 0 {
			out = append(out, mediaSeg...)
			written++
		}
	}
	if !gotInit || written == 0 {
		return ClipInfo{}, errors.New("could not build MP4 from buffered frames")
	}

	_ = os.MkdirAll(r.clipsDir, 0o755)
	now := time.Now()
	name := fmt.Sprintf("clip-%s-%s.mp4", now.Format("20060102-150405"), reason)
	fullPath := filepath.Join(r.clipsDir, name)
	if err := os.WriteFile(fullPath, out, 0o644); err != nil {
		return ClipInfo{}, err
	}

	r.pruneOldClips()

	var dur float64
	if len(slice) >= 2 {
		dur = slice[len(slice)-1].ReceivedAt.Sub(slice[0].ReceivedAt).Seconds()
	}

	return ClipInfo{
		Name:        name,
		SizeBytes:   int64(len(out)),
		DurationSec: dur,
		CreatedAt:   now,
		Reason:      reason,
	}, nil
}

func (r *RingBuffer) ListClips() []ClipInfo {
	entries, err := os.ReadDir(r.clipsDir)
	if err != nil {
		return nil
	}
	var out []ClipInfo
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".mp4") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		reason := "manual"
		if strings.Contains(e.Name(), "-motion.") {
			reason = "motion"
		} else if strings.Contains(e.Name(), "-test.") {
			reason = "test"
		}
		out = append(out, ClipInfo{
			Name:      e.Name(),
			SizeBytes: info.Size(),
			CreatedAt: info.ModTime(),
			Reason:    reason,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}

func (r *RingBuffer) ClipPath(name string) (string, error) {
	clean := filepath.Base(name)
	if clean != name || !strings.HasSuffix(strings.ToLower(clean), ".mp4") {
		return "", errors.New("invalid clip filename")
	}
	p := filepath.Join(r.clipsDir, clean)
	if _, err := os.Stat(p); err != nil {
		return "", err
	}
	return p, nil
}

func (r *RingBuffer) DeleteClip(name string) error {
	p, err := r.ClipPath(name)
	if err != nil {
		return err
	}
	return os.Remove(p)
}

func (r *RingBuffer) pruneOldClips() {
	clips := r.ListClips()
	if len(clips) <= r.maxClips {
		return
	}
	for _, old := range clips[r.maxClips:] {
		_ = os.Remove(filepath.Join(r.clipsDir, old.Name))
	}
}

func sanitizeToken(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "clip"
	}
	return b.String()
}
