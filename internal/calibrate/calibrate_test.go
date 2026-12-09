package calibrate

import (
	"context"
	"log/slog"
	"math"
	"math/cmplx"
	"testing"
	"time"

	"github.com/gopager/pagewire/internal/config"
	"github.com/gopager/pagewire/internal/sdr/mock"
)

// fmBurstDevice simulates a channel at chanFreq whose carrier sits offHz
// away from nominal, keyed on for burstS seconds every periodS seconds with
// a 1200 baud square FSK of ±4.5 kHz, and noise otherwise.
func fmBurstDevice(chanFreq uint32, offHz float64, burstS, periodS float64) *mock.Replay {
	return fmBurstDeviceAmp(chanFreq, offHz, burstS, periodS, 0.4)
}

// fmBurstDeviceAmp is fmBurstDevice with the burst amplitude as a share of
// ADC full scale; above 1 the samples clip.
func fmBurstDeviceAmp(chanFreq uint32, offHz float64, burstS, periodS, amp float64) *mock.Replay {
	const rate = 22050.0 * 11
	center := chanFreq + 60000
	var phase float64
	seed := uint32(5)
	return mock.NewReplay(func(dst []byte, start int64) bool {
		base := float64(chanFreq) - float64(center) + offHz
		for i := 0; i < len(dst)/2; i++ {
			n := start + int64(i)
			t := float64(n) / rate
			seed = seed*1664525 + 1013904223
			noise := (float64(seed>>8)/float64(1<<24) - 0.5) * 0.02
			var re, im float64
			if math.Mod(t, periodS) < burstS {
				bit := int(t*1200) % 2
				dev := 4500.0
				if bit == 1 {
					dev = -4500
				}
				phase += 2 * math.Pi * (base + dev) / rate
				z := cmplx.Rect(amp, phase)
				re, im = real(z), imag(z)
			}
			dst[2*i] = adc(re + noise)
			dst[2*i+1] = adc(im + noise)
		}
		return true
	}, uint32(rate), center)
}

// adc quantises v (full scale ±1) like the RTL2832 ADC, saturating at the
// rails.
func adc(v float64) byte {
	return byte(math.Max(0, math.Min(255, math.Round(127.5+127.5*v))))
}

func TestMeasureOffsetFindsCarrier(t *testing.T) {
	const f = 150000000
	dev := fmBurstDevice(f, 1500, 0.8, 2.0)
	src := config.SourceConfig{Name: "s", Type: config.SourceRTLSDR}
	chans := []config.ChannelConfig{{Name: "c", Source: "s", Frequency: f, Decoders: []config.DecoderConfig{{Protocol: "pocsag1200"}}}}
	// The mock streams as fast as it can; a wall-clock budget of a few
	// seconds covers many simulated bursts.
	res, err := MeasureOffset(context.Background(), src, chans, dev, 0, 0, 3*time.Second, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Bursts) < 3 {
		t.Fatalf("only %d bursts", len(res.Bursts))
	}
	if math.Abs(res.MedianOffsetHz-1500) > 150 {
		t.Errorf("median offset = %.0f Hz, want about 1500", res.MedianOffsetHz)
	}
	// The carrier is seen 1500 Hz too high, so the ppm must go down.
	if want := -1500.0 / f * 1e6; math.Abs(res.PPMDelta-want) > 1 {
		t.Errorf("ppm delta = %.2f, want about %.2f", res.PPMDelta, want)
	}
}

// ppmRecorder remembers the last ppm set on the device.
type ppmRecorder struct {
	*mock.Replay
	ppm int
}

func (p *ppmRecorder) SetPPM(v int) error { p.ppm = v; return p.Replay.SetPPM(v) }

// TestMeasureOffsetIterativeEndsPassesEarly checks that a pass ends after
// the wanted transmissions rather than its whole time, and that the device
// is left at the ppm it reports. The replay ignores the ppm, so every pass
// sees the same offset and all passes run.
func TestMeasureOffsetIterativeEndsPassesEarly(t *testing.T) {
	const f = 150000000
	dev := &ppmRecorder{Replay: fmBurstDevice(f, 1500, 0.3, 2.0)}
	src := config.SourceConfig{Name: "s", Type: config.SourceRTLSDR}
	chans := []config.ChannelConfig{{Name: "c", Source: "s", Frequency: f, Decoders: []config.DecoderConfig{{Protocol: "pocsag1200"}}}}
	start := time.Now()
	res, ppm, err := MeasureOffsetIterative(context.Background(), src, chans, dev, 0, 0,
		PPMOptions{Bursts: 3, MaxPassTime: time.Minute, Passes: 2}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Errorf("took %s, want the passes to end after three transmissions", d)
	}
	if n := len(res.Bursts); n < 3 || n > 4 {
		t.Errorf("last pass saw %d transmissions, want about 3", n)
	}
	// Two passes of about -10 ppm each, from three transmissions apiece.
	if ppm < -22 || ppm > -18 || dev.ppm != ppm {
		t.Errorf("ppm %d, device at %d, want both about -20", ppm, dev.ppm)
	}
}

// TestBurstClipping checks that clipping is measured within the bursts: a
// short overdriven burst every few seconds clips heavily while it lasts,
// although its share of all samples stays far below the usual limit.
func TestBurstClipping(t *testing.T) {
	const f = 150000000
	dev := fmBurstDeviceAmp(f, 0, 0.3, 6.0, 1.5)
	src := config.SourceConfig{Name: "s", Type: config.SourceRTLSDR}
	chans := []config.ChannelConfig{{Name: "c", Source: "s", Frequency: f, Decoders: []config.DecoderConfig{{Protocol: "pocsag1200"}}}}
	obs := newObserver()
	ps, err := run(context.Background(), src, chans, dev, obs, 3*time.Second, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	bursts := obs.allBursts()
	if len(bursts) == 0 {
		t.Fatal("no bursts")
	}
	for _, b := range bursts {
		if b.Clipping < 0.1 {
			t.Errorf("burst at %s: clipping %.4f, want above 0.1", b.Start, b.Clipping)
		}
	}
	// A block in which a burst starts too late to count as signal may still
	// carry a few clipped samples; idle clipping must stay far below the
	// bursts' own.
	if idle := obs.idleClipping(); idle > bursts[0].Clipping/20 {
		t.Errorf("idle clipping %.4f, want far below the burst's %.4f", idle, bursts[0].Clipping)
	}
	if all := ps.ClippingRatio(); all >= bursts[0].Clipping/2 {
		t.Errorf("clipping over all blocks %.4f not diluted against burst %.4f", all, bursts[0].Clipping)
	}
}

// TestRunStopsAfterBursts checks that a measurement ends once enough bursts
// are complete instead of running for its whole time budget.
func TestRunStopsAfterBursts(t *testing.T) {
	const f = 150000000
	dev := fmBurstDevice(f, 0, 0.8, 2.0)
	src := config.SourceConfig{Name: "s", Type: config.SourceRTLSDR}
	chans := []config.ChannelConfig{{Name: "c", Source: "s", Frequency: f, Decoders: []config.DecoderConfig{{Protocol: "pocsag1200"}}}}
	obs := newObserver()
	obs.want = 3
	start := time.Now()
	if _, err := run(context.Background(), src, chans, dev, obs, time.Minute, slog.Default()); err != nil {
		t.Fatal(err)
	}
	if n := len(obs.allBursts()); n < 3 {
		t.Errorf("bursts = %d, want at least 3", n)
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Errorf("ran %s, want an early stop", d)
	}
}
