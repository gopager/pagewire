package pipeline

import (
	"context"
	"log/slog"
	"math"
	"math/cmplx"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"

	"github.com/gopager/pagewire/internal/config"
	"github.com/gopager/pagewire/internal/observe"
	"github.com/gopager/pagewire/internal/sdr/mock"
)

// TestTransmissionMetrics feeds noise, one second of an FM carrier and noise
// again, and checks that the transmission is reported once with its SNR,
// power and offset, that idle blocks give the noise level and that the
// active time covers the transmission.
func TestTransmissionMetrics(t *testing.T) {
	const chanFreq = 150000000
	const rate, center = 22050 * 11, chanFreq + 60000
	chCfg := []config.ChannelConfig{{Name: "t", Source: "s", Frequency: chanFreq, Squelch: config.Level{Auto: true},
		Decoders: []config.DecoderConfig{{Protocol: "pocsag1200"}}}}
	seed := uint32(7)
	var phase float64
	dev := mock.NewReplay(func(dst []byte, start int64) bool {
		if start >= 4*rate {
			return false
		}
		off := float64(chanFreq) - float64(center)
		for i := 0; i < len(dst)/2; i++ {
			n := start + int64(i)
			seed = seed*1664525 + 1013904223
			re, im := float64(seed>>29)-3.5, float64((seed>>26)&7)-3.5
			if n >= rate && n < 2*rate {
				phase += 2 * math.Pi * (off + 3000*math.Sin(2*math.Pi*1000*float64(n)/rate)) / rate
				z := cmplx.Rect(60, phase)
				re, im = re+real(z), im+imag(z)
			}
			dst[2*i] = byte(127.5 + re)
			dst[2*i+1] = byte(127.5 + im)
		}
		return true
	}, rate, center)
	reg := prometheus.NewRegistry()
	m := observe.NewMetrics(reg)
	src, err := NewSource(config.SourceConfig{Name: "s", Type: config.SourceRTLSDR}, chCfg, dev, 22050, nil, m, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if err := src.Run(context.Background()); err != nil {
		t.Fatal(err)
	}

	snrN, snr := histogram(t, m.SignalSNR, "t")
	if snrN != 1 {
		t.Fatalf("transmissions = %d, want 1", snrN)
	}
	// Carrier 60 against ±3.5 uniform noise, of which the channel filter
	// keeps about a tenth: about 37 dB. A floor lifted by the first block
	// of the transmission gave 20 dB.
	if snr < 30 {
		t.Errorf("transmission SNR = %.1f dB, want above 30 dB", snr)
	}
	// Carrier amplitude 60 of 127.5 full scale: about -6.5 dBFS.
	if _, p := histogram(t, m.SignalPower, "t"); math.Abs(p+6.5) > 1 {
		t.Errorf("transmission power = %.1f dBFS, want about -6.5", p)
	}
	// The carrier sits exactly on the channel frequency.
	if _, off := histogram(t, m.SignalOffset, "t"); math.Abs(off) > 100 {
		t.Errorf("transmission offset = %.0f Hz, want about 0", off)
	}
	// Idle blocks average to the noise floor, about 37 dB below the signal.
	idleN, idle := histogram(t, m.IdlePower, "t")
	if idleN == 0 || math.Abs(idle+44) > 2 {
		t.Errorf("idle power = %.1f dBFS over %d blocks, want about -44", idle, idleN)
	}
	// One second of signal plus the squelch hold time.
	if active := testutil.ToFloat64(m.ChannelActive.WithLabelValues("t")); active < 0.9 || active > 2 {
		t.Errorf("active seconds = %.2f, want about 1", active)
	}
	blocks := testutil.ToFloat64(m.IQBlocks.WithLabelValues("s"))
	if samples := testutil.ToFloat64(m.IQSamples.WithLabelValues("s")); samples != blocks*2*BlockSamples {
		t.Errorf("ADC values = %.0f, want %.0f", samples, blocks*2*BlockSamples)
	}
	if busy := testutil.ToFloat64(m.PipelineBusy.WithLabelValues("s")); busy <= 0 {
		t.Errorf("busy seconds = %v, want > 0", busy)
	}
}

// histogram returns the observation count and mean of one series of vec.
func histogram(t *testing.T, vec *prometheus.HistogramVec, label string) (uint64, float64) {
	t.Helper()
	var h dto.Metric
	if err := vec.WithLabelValues(label).(prometheus.Histogram).Write(&h); err != nil {
		t.Fatal(err)
	}
	n := h.GetHistogram().GetSampleCount()
	if n == 0 {
		return 0, math.NaN()
	}
	return n, h.GetHistogram().GetSampleSum() / float64(n)
}
