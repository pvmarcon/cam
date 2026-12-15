package audio

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

const TargetSampleRate = 8000

// EncodeSampleALaw converts a single signed 16-bit PCM sample to ITU-T G.711 A-law.
func EncodeSampleALaw(sample int16) byte {
	s := int(sample)
	var sign int
	if s < 0 {
		s = -s
		if s > 32767 {
			s = 32767
		}
	} else {
		sign = 0x80
	}

	exp := 7
	for mask := 0x4000; (s&mask) == 0 && exp > 0; exp, mask = exp-1, mask>>1 {
	}
	var shift uint
	if exp == 0 {
		shift = 4
	} else {
		shift = uint(exp + 3)
	}
	mantissa := (s >> shift) & 0x0F
	return byte((sign | (exp << 4) | mantissa) ^ 0x55)
}

// EncodePCM16ToALaw encodes signed 16-bit PCM samples into G.711 A-law bytes.
func EncodePCM16ToALaw(pcm []int16) []byte {
	out := make([]byte, len(pcm))
	for i, s := range pcm {
		out[i] = EncodeSampleALaw(s)
	}
	return out
}

// IsWAV reports whether data begins with a RIFF/WAVE header.
func IsWAV(data []byte) bool {
	return len(data) >= 12 && bytes.Equal(data[0:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WAVE"))
}

// WAVToG711A parses a standard uncompressed PCM (8/16-bit) or A-law WAV file,
// downmixes to mono, resamples to 8000 Hz, and encodes to G.711A.
func WAVToG711A(data []byte) ([]byte, error) {
	if !IsWAV(data) {
		return nil, errors.New("not a valid RIFF/WAVE file")
	}

	var (
		audioFormat   uint16
		numChannels   uint16
		sampleRate    uint32
		bitsPerSample uint16
		fmtFound      bool
		rawAudio      []byte
	)

	off := 12
	for off+8 <= len(data) {
		chunkID := string(data[off : off+4])
		chunkSize := int(binary.LittleEndian.Uint32(data[off+4 : off+8]))
		off += 8
		if chunkSize < 0 || off+chunkSize > len(data) {
			chunkSize = len(data) - off
		}
		chunk := data[off : off+chunkSize]
		off += chunkSize
		if chunkSize%2 == 1 && off < len(data) {
			off++ // RIFF word alignment
		}

		switch chunkID {
		case "fmt ":
			if len(chunk) < 16 {
				return nil, errors.New("truncated WAV fmt chunk")
			}
			audioFormat = binary.LittleEndian.Uint16(chunk[0:2])
			numChannels = binary.LittleEndian.Uint16(chunk[2:4])
			sampleRate = binary.LittleEndian.Uint32(chunk[4:8])
			bitsPerSample = binary.LittleEndian.Uint16(chunk[14:16])
			fmtFound = true
		case "data":
			rawAudio = chunk
		}
	}

	if !fmtFound || len(rawAudio) == 0 {
		return nil, errors.New("WAV missing fmt or data chunk")
	}
	if numChannels == 0 || sampleRate == 0 {
		return nil, errors.New("invalid WAV channel count or sample rate")
	}

	// Already 8kHz mono A-law WAV (format code 6).
	if audioFormat == 6 && numChannels == 1 && sampleRate == TargetSampleRate {
		out := make([]byte, len(rawAudio))
		copy(out, rawAudio)
		return out, nil
	}

	if audioFormat != 1 {
		return nil, fmt.Errorf("unsupported WAV audio format %d (expected PCM=1 or A-law=6)", audioFormat)
	}

	var mono []float64
	ch := int(numChannels)
	switch bitsPerSample {
	case 16:
		frameBytes := 2 * ch
		nFrames := len(rawAudio) / frameBytes
		mono = make([]float64, nFrames)
		for i := 0; i < nFrames; i++ {
			var sum float64
			for c := 0; c < ch; c++ {
				s := int16(binary.LittleEndian.Uint16(rawAudio[i*frameBytes+c*2 : i*frameBytes+c*2+2]))
				sum += float64(s) / 32768.0
			}
			mono[i] = sum / float64(ch)
		}
	case 8:
		frameBytes := ch
		nFrames := len(rawAudio) / frameBytes
		mono = make([]float64, nFrames)
		for i := 0; i < nFrames; i++ {
			var sum float64
			for c := 0; c < ch; c++ {
				s := (float64(rawAudio[i*frameBytes+c]) - 128.0) / 128.0
				sum += s
			}
			mono[i] = sum / float64(ch)
		}
	default:
		return nil, fmt.Errorf("unsupported WAV bit depth: %d", bitsPerSample)
	}

	if len(mono) == 0 {
		return nil, errors.New("WAV contains no samples")
	}

	// Linear resample to 8000 Hz.
	outLen := int(math.Round(float64(len(mono)) * float64(TargetSampleRate) / float64(sampleRate)))
	if outLen <= 0 {
		return nil, errors.New("audio too short")
	}
	ratio := float64(sampleRate) / float64(TargetSampleRate)
	out := make([]byte, outLen)
	lastIdx := len(mono) - 1

	for i := 0; i < outLen; i++ {
		srcPos := float64(i) * ratio
		idx := int(srcPos)
		frac := srcPos - float64(idx)
		var sample float64
		if idx >= lastIdx {
			sample = mono[lastIdx]
		} else {
			sample = mono[idx]*(1.0-frac) + mono[idx+1]*frac
		}
		if sample > 1.0 {
			sample = 1.0
		} else if sample < -1.0 {
			sample = -1.0
		}
		out[i] = EncodeSampleALaw(int16(math.Round(sample * 32767.0)))
	}
	return out, nil
}
