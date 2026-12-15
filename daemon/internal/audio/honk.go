package audio

import "math"

// GenerateHonkG711A synthesizes a punchy dual-tone car horn ("HONK HONK!")
// at 8000 Hz mono G.711A, shaped with brassy harmonics that cut clearly
// through small IP camera speakers.
func GenerateHonkG711A() []byte {
	const sr = float64(TargetSampleRate)
	type segment struct {
		durSec float64
		silent bool
	}
	pattern := []segment{
		{durSec: 0.26, silent: false},
		{durSec: 0.11, silent: true},
		{durSec: 0.42, silent: false},
	}

	totalSamples := 0
	for _, seg := range pattern {
		totalSamples += int(math.Round(seg.durSec * sr))
	}

	pcm := make([]int16, 0, totalSamples)
	for _, seg := range pattern {
		n := int(math.Round(seg.durSec * sr))
		if seg.silent {
			for i := 0; i < n; i++ {
				pcm = append(pcm, 0)
			}
			continue
		}
		attack := int(0.012 * sr)
		release := int(0.025 * sr)
		for i := 0; i < n; i++ {
			t := float64(i) / sr
			// Classic dual-tone horn: 400 Hz + 500 Hz (major third) with brassy harmonics.
			base := 0.55*math.Sin(2*math.Pi*400*t) +
				0.55*math.Sin(2*math.Pi*500*t) +
				0.30*math.Sin(2*math.Pi*800*t) +
				0.28*math.Sin(2*math.Pi*1000*t) +
				0.20*math.Sin(2*math.Pi*1200*t) +
				0.18*math.Sin(2*math.Pi*1500*t) +
				0.12*math.Sin(2*math.Pi*2000*t) +
				0.08*math.Sin(2*math.Pi*2500*t)

			// Soft brass saturation via tanh for authentic horn timbre.
			shaped := math.Tanh(base * 1.35)

			env := 1.0
			if i < attack {
				env = float64(i) / float64(attack)
			} else if i > n-release {
				env = float64(n-i) / float64(release)
			}
			sample := shaped * env * 29000.0
			if sample > 32767 {
				sample = 32767
			} else if sample < -32768 {
				sample = -32768
			}
			pcm = append(pcm, int16(sample))
		}
	}
	return EncodePCM16ToALaw(pcm)
}
