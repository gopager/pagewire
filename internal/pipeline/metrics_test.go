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
// again, and checks that the transmission is reported once with its SNR and
// that the active time covers it.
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

	var h dto.Metric
	if err := m.SignalSNR.WithLabelValues("t").(prometheus.Histogram).Write(&h); err != nil {
		t.Fatal(err)
	}
	if n := h.GetHistogram().GetSampleCount(); n != 1 {
		t.Fatalf("transmissions = %d, want 1", n)
	}
	// Carrier 60 against ±3.5 uniform noise, of which the channel filter
	// keeps about a tenth: about 37 dB. A floor lifted by the first block
	// of the transmission gave 20 dB.
	if snr := h.GetHistogram().GetSampleSum(); snr < 30 {
		t.Errorf("transmission SNR = %.1f dB, want above 30 dB", snr)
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
