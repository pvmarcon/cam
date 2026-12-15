package audio

import (
	"math"
	"math/rand"
)

// BuiltinSound describes a synthesized built-in soundboard effect.
type BuiltinSound struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Builtin     bool    `json:"builtin"`
	DurationSec float64 `json:"durationSec"`
}

// BuiltinSounds lists all synthesized soundboard effects available out of the box.
func BuiltinSounds() []BuiltinSound {
	return []BuiltinSound{
		{ID: "honk", Name: "Buzina (Honk)", Builtin: true, DurationSec: 0.79},
		{ID: "siren", Name: "Sirene", Builtin: true, DurationSec: 2.40},
		{ID: "bark", Name: "Latido", Builtin: true, DurationSec: 1.45},
		{ID: "chime", Name: "Campainha", Builtin: true, DurationSec: 1.30},
	}
}

// GenerateBuiltinG711A synthesizes one of the built-in soundboard effects by ID.
func GenerateBuiltinG711A(id string) ([]byte, bool) {
	switch id {
	case "honk":
		return GenerateHonkG711A(), true
	case "siren":
		return GenerateSirenG711A(), true
	case "bark":
		return GenerateBarkG711A(), true
	case "chime":
		return GenerateChimeG711A(), true
	default:
		return nil, false
	}
}

// GenerateSirenG711A synthesizes a 3-cycle rising/falling alarm siren (650 Hz <-> 1450 Hz).
func GenerateSirenG711A() []byte {
	const sr = float64(TargetSampleRate)
	const durSec = 2.4
	n := int(durSec * sr)
	pcm := make([]int16, n)

	phase := 0.0
	for i := 0; i < n; i++ {
		t := float64(i) / sr
		// 1.25 Hz sweep cycle -> 3 full wails in 2.4s.
		mod := 0.5 - 0.5*math.Cos(2*math.Pi*1.25*t)
		freq := 650.0 + 800.0*mod
		phase += 2 * math.Pi * freq / sr

		// Slight 2nd/3rd harmonic cuts clearly through small speaker.
		sig := 0.7*math.Sin(phase) + 0.25*math.Sin(2*phase) + 0.12*math.Sin(3*phase)
		shaped := math.Tanh(sig * 1.4)

		env := 1.0
		if i < 200 {
			env = float64(i) / 200.0
		} else if i > n-300 {
			env = float64(n-i) / 300.0
		}
		pcm[i] = clampPCM16(shaped * env * 29000.0)
	}
	return EncodePCM16ToALaw(pcm)
}

// GenerateBarkG711A synthesizes 3 punchy dog barks using resonant formant bursts + throat noise.
func GenerateBarkG711A() []byte {
	const sr = float64(TargetSampleRate)
	rng := rand.New(rand.NewSource(42))

	type burst struct {
		dur    float64
		silent bool
		f0     float64
	}
	seq := []burst{
		{dur: 0.22, silent: false, f0: 155},
		{dur: 0.14, silent: true},
		{dur: 0.24, silent: false, f0: 145},
		{dur: 0.18, silent: true},
		{dur: 0.28, silent: false, f0: 135},
		{dur: 0.10, silent: true},
	}

	var pcm []int16
	for _, b := range seq {
		n := int(b.dur * sr)
		if b.silent {
			for i := 0; i < n; i++ {
				pcm = append(pcm, 0)
			}
			continue
		}
		phase := 0.0
		lpNoise := 0.0
		for i := 0; i < n; i++ {
			u := float64(i) / float64(n)
			// Pitch rises sharply on attack then drops (classic "WOOF!").
			pitch := b.f0 * (1.28 - 0.45*u)
			phase += 2 * math.Pi * pitch / sr

			// Saw-like glottal pulse filtered around dog vocal formants (~450Hz + ~1050Hz).
			glottal := 0.55*math.Sin(phase) +
				0.48*math.Sin(2*phase) +
				0.42*math.Sin(3*phase) +
				0.30*math.Sin(5*phase) +
				0.22*math.Sin(7*phase)

			// Low-passed breath/growl noise.
			white := rng.Float64()*2 - 1
			lpNoise = 0.72*lpNoise + 0.28*white

			// Sharp bark envelope.
			env := math.Sin(math.Pi*math.Pow(u, 0.55)) * math.Exp(-1.2*u)
			sig := math.Tanh((glottal*0.75 + lpNoise*0.55) * 1.5)
			pcm = append(pcm, clampPCM16(sig*env*31000.0))
		}
	}
	return EncodePCM16ToALaw(pcm)
}

// GenerateChimeG711A synthesizes a clean two-tone doorbell chime (E5 -> C5).
func GenerateChimeG711A() []byte {
	const sr = float64(TargetSampleRate)
	notes := []struct {
		freq float64
		dur  float64
	}{
		{freq: 659.25, dur: 0.48}, // E5 ("Ding")
		{freq: 523.25, dur: 0.82}, // C5 ("Dong")
	}

	var pcm []int16
	for _, note := range notes {
		n := int(note.dur * sr)
		for i := 0; i < n; i++ {
			t := float64(i) / sr
			env := math.Exp(-3.4 * t)
			if i < 60 {
				env *= float64(i) / 60.0
			}
			sig := 0.72*math.Sin(2*math.Pi*note.freq*t) +
				0.22*math.Sin(2*math.Pi*note.freq*2*t)*math.Exp(-5.0*t) +
				0.08*math.Sin(2*math.Pi*note.freq*3*t)*math.Exp(-7.0*t)
			pcm = append(pcm, clampPCM16(sig*env*28000.0))
		}
	}
	return EncodePCM16ToALaw(pcm)
}

func clampPCM16(v float64) int16 {
	if v > 32767 {
		return 32767
	}
	if v < -32768 {
		return -32768
	}
	return int16(v)
}
