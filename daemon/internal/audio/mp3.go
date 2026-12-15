package audio

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"

	mp3 "github.com/hajimehoshi/go-mp3"
)

// IsMP3 reports whether data starts with an ID3 tag or MPEG audio frame sync.
func IsMP3(data []byte) bool {
	if len(data) < 3 {
		return false
	}
	if data[0] == 'I' && data[1] == 'D' && data[2] == '3' {
		return true
	}
	return data[0] == 0xFF && (data[1]&0xE0) == 0xE0
}

// MP3ToG711A decodes an MP3 payload in pure Go, downmixes to mono,
// resamples to 8000 Hz, applies gain, and encodes to G.711A.
func MP3ToG711A(data []byte, gain float64) ([]byte, error) {
	if len(data) < 4 {
		return nil, errors.New("empty MP3 data")
	}
	if gain <= 0 {
		gain = 1.0
	}

	dec, err := mp3.NewDecoder(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("mp3 decode init: %w", err)
	}
	rawPCM, err := io.ReadAll(dec)
	if err != nil {
		return nil, fmt.Errorf("mp3 decode read: %w", err)
	}
	sampleRate := dec.SampleRate()
	if sampleRate <= 0 || len(rawPCM) < 4 {
		return nil, errors.New("mp3 decoded no samples")
	}

	// go-mp3 always outputs 16-bit signed little-endian stereo (4 bytes per frame).
	nFrames := len(rawPCM) / 4
	mono := make([]float64, nFrames)
	for i := 0; i < nFrames; i++ {
		l := int16(binary.LittleEndian.Uint16(rawPCM[i*4 : i*4+2]))
		r := int16(binary.LittleEndian.Uint16(rawPCM[i*4+2 : i*4+4]))
		mono[i] = (float64(l) + float64(r)) / (2.0 * 32768.0)
	}

	outLen := int(math.Round(float64(nFrames) * float64(TargetSampleRate) / float64(sampleRate)))
	if outLen <= 0 {
		return nil, errors.New("mp3 audio too short")
	}
	ratio := float64(sampleRate) / float64(TargetSampleRate)
	out := make([]byte, outLen)
	lastIdx := nFrames - 1

	for i := 0; i < outLen; i++ {
		srcPos := float64(i) * ratio
		idx := int(srcPos)
		frac := srcPos - float64(idx)
		var s float64
		if idx >= lastIdx {
			s = mono[lastIdx]
		} else {
			s = mono[idx]*(1.0-frac) + mono[idx+1]*frac
		}
		s *= gain
		if s > 1.0 {
			s = 1.0
		} else if s < -1.0 {
			s = -1.0
		}
		out[i] = EncodeSampleALaw(int16(math.Round(s * 32767.0)))
	}
	return out, nil
}
