package audio

import (
	"encoding/binary"
	"math"
	"testing"
)

func buildTestWAV(sampleRate uint32, channels uint16, samples []int16) []byte {
	dataLen := uint32(len(samples) * 2)
	buf := make([]byte, 44+dataLen)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], 36+dataLen)
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1) // PCM
	binary.LittleEndian.PutUint16(buf[22:24], channels)
	binary.LittleEndian.PutUint32(buf[24:28], sampleRate)
	binary.LittleEndian.PutUint32(buf[28:32], sampleRate*uint32(channels)*2)
	binary.LittleEndian.PutUint16(buf[32:34], channels*2)
	binary.LittleEndian.PutUint16(buf[34:36], 16)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], dataLen)
	for i, s := range samples {
		binary.LittleEndian.PutUint16(buf[44+i*2:46+i*2], uint16(s))
	}
	return buf
}

func TestWAVToG711A(t *testing.T) {
	// 0.5 seconds of 440Hz sine wave at 44100 Hz stereo -> should resample to 4000 bytes of 8kHz G.711A.
	nFrames := 22050
	pcm := make([]int16, nFrames*2)
	for i := 0; i < nFrames; i++ {
		v := int16(math.Sin(2*math.Pi*440*float64(i)/44100.0) * 16000)
		pcm[i*2] = v
		pcm[i*2+1] = v
	}
	wav := buildTestWAV(44100, 2, pcm)
	alaw, err := WAVToG711A(wav)
	if err != nil {
		t.Fatalf("WAVToG711A failed: %v", err)
	}
	if len(alaw) != 4000 {
		t.Fatalf("expected 4000 G.711A bytes for 0.5s @ 8kHz, got %d", len(alaw))
	}
}

func TestGenerateHonkG711A(t *testing.T) {
	for _, id := range []string{"honk", "siren", "bark", "chime"} {
		data, ok := GenerateBuiltinG711A(id)
		if !ok || len(data) < 4000 {
			t.Fatalf("builtin sound %q failed: ok=%v len=%d", id, ok, len(data))
		}
	}
}

func TestSplitTTSText(t *testing.T) {
	chunks := SplitTTSText("Olá mundo. Pode deixar a encomenda no portão por favor, obrigado!", 30)
	if len(chunks) < 2 {
		t.Fatalf("expected multiple chunks, got %v", chunks)
	}
	for _, c := range chunks {
		if len(c) > 40 {
			t.Fatalf("chunk unexpectedly long: %q", c)
		}
	}
}
