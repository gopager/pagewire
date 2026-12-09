package calibrate

import (
	"fmt"
	"time"
)

// Mode trades calibration time for confidence in the result.
type Mode string

// The modes; ModeNormal is the default.
const (
	// ModeFast ends ppm passes after a few transmissions and takes the gain
	// from the noise floor, only checking one transmission for clipping.
	ModeFast Mode = "fast"
	// ModeNormal confirms the gain from the noise floor against a step well
	// above it with a few transmissions each.
	ModeNormal Mode = "normal"
	// ModePrecise measures the whole noise curve, compares with more
	// transmissions and then walks down step by step to the lowest gain
	// still on the SNR plateau.
	ModePrecise Mode = "precise"
)

// Preset holds the settings a mode stands for. The limits that define a
// good result (MaxLossDB, SNRToleranceDB, MaxClipping) are the same in
// every mode and left zero here; callers set them.
type Preset struct {
	PPM  PPMOptions
	Gain GainOptions
}

// Preset returns the settings of mode m, or an error for an unknown mode.
func (m Mode) Preset() (Preset, error) {
	switch m {
	case ModeFast:
		return Preset{
			PPM:  PPMOptions{Bursts: 3, MaxPassTime: time.Minute, Passes: 2},
			Gain: GainOptions{NoiseTime: time.Second, StepBursts: 1, MaxStepTime: time.Minute, Check: CheckClipping},
		}, nil
	case ModeNormal, "":
		return Preset{
			PPM:  PPMOptions{Bursts: 8, MaxPassTime: 3 * time.Minute, Passes: 3},
			Gain: GainOptions{NoiseTime: 1500 * time.Millisecond, StepBursts: 3, MaxStepTime: 3 * time.Minute, Check: CheckPlateau},
		}, nil
	case ModePrecise:
		return Preset{
			PPM: PPMOptions{Bursts: 20, MaxPassTime: 10 * time.Minute, Passes: 3},
			Gain: GainOptions{NoiseTime: 3 * time.Second, FullNoise: true, StepBursts: 5, MaxStepTime: 5 * time.Minute,
				Check: CheckEdge},
		}, nil
	}
	return Preset{}, fmt.Errorf("unknown calibration mode %q (want %s, %s or %s)", m, ModeFast, ModeNormal, ModePrecise)
}
