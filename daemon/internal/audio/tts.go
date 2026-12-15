package audio

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// SplitTTSText splits text cleanly into chunks of at most maxLen runes along sentence/word boundaries.
func SplitTTSText(text string, maxLen int) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if maxLen <= 0 {
		maxLen = 180
	}

	var chunks []string
	words := strings.Fields(text)
	var cur strings.Builder

	flush := func() {
		if cur.Len() > 0 {
			chunks = append(chunks, cur.String())
			cur.Reset()
		}
	}

	for _, w := range words {
		if cur.Len() > 0 && cur.Len()+1+len(w) > maxLen {
			flush()
		}
		if cur.Len() > 0 {
			cur.WriteByte(' ')
		}
		cur.WriteString(w)
		if strings.HasSuffix(w, ".") || strings.HasSuffix(w, "!") || strings.HasSuffix(w, "?") {
			if cur.Len() > maxLen/2 {
				flush()
			}
		}
	}
	flush()
	return chunks
}

// SynthesizeTTSG711A converts text to spoken 8kHz mono G.711A audio using public TTS + pure-Go MP3 decoding.
func SynthesizeTTSG711A(ctx context.Context, text, lang string, gain float64) ([]byte, error) {
	chunks := SplitTTSText(text, 180)
	if len(chunks) == 0 {
		return nil, errors.New("text is empty")
	}
	if lang == "" {
		lang = "pt-BR"
	}
	if gain <= 0 {
		gain = 1.4
	}

	client := &http.Client{Timeout: 10 * time.Second}
	var out []byte
	silenceGap := make([]byte, 800) // 100ms A-law silence between chunks
	for i := range silenceGap {
		silenceGap[i] = 0xD5
	}

	for idx, chunk := range chunks {
		endpoint := "https://translate.google.com/translate_tts?ie=UTF-8&client=tw-ob&tl=" +
			url.QueryEscape(lang) + "&q=" + url.QueryEscape(chunk)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "Mozilla/5.0")

		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("tts request failed: %w", err)
		}
		mp3Bytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("tts server returned HTTP %d", resp.StatusCode)
		}

		alaw, err := MP3ToG711A(mp3Bytes, gain)
		if err != nil {
			return nil, fmt.Errorf("tts mp3 decode failed: %w", err)
		}
		if idx > 0 {
			out = append(out, silenceGap...)
		}
		out = append(out, alaw...)
	}
	return out, nil
}
