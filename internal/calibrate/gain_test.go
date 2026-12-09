package calibrate

import (
	"context"
	"log/slog"
	"math"
	"testing"
	"time"

	"github.com/gopager/pagewire/internal/config"
	"github.com/gopager/pagewire/internal/sdr/mock"
)

// r820t is the gain table of the R820T tuner in tenths of a dB.
var r820t = []int{0, 9, 14, 27, 37, 77, 87, 125, 144, 157, 166, 197, 207, 229, 254, 280,
	297, 328, 338, 364, 372, 386, 402, 421, 434, 439, 445, 480, 496}

// Noise floors measured with the R820T at two sites on 2026-12-08, in the
// order of r820t. They exercise the search on real curves; the other cases
// cover shapes other hardware may show.
var (
	floorSiteT = []float64{-58.7, -58.7, -58.6, -58.6, -58.6, -58.5, -58.4, -58.3, -58.1, -58.0, -57.8, -57.4, -57.1,
		-56.3, -55.5, -53.7, -52.5, -50.2, -48.9, -46.8, -45.3, -44.1, -42.8, -41.6, -40.4, -38.6, -38.6, -37.1, -36.3}
	floorSiteB = []float64{-58.3, -58.3, -58.3, -58.2, -58.1, -57.8, -57.9, -58.0, -57.5, -57.3, -57.5, -56.6, -56.3,
		-54.4, -53.6, -51.2, -50.1, -47.5, -46.0, -44.2, -42.2, -41.5, -40.1, -39.2, -38.0, -36.1, -36.0, -34.6, -34.0}
)

// fakeRx simulates measurements per step index: noise floor, burst SNR and
// clipping, and transmissions that happen to arrive during noise
// measurements.
type fakeRx struct {
	steps      []GainStep
	floor      func(i int) float64
	snr        func(i int) float64
	burstClip  func(i int) float64
	idleClip   func(i int) float64
	noBursts   bool        // no traffic at all
	noiseBurst map[int]int // transmissions arriving while measuring noise at step i
	noiseCalls []int
}

func newFake(gains []int, floor func(int) float64) *fakeRx {
	f := &fakeRx{floor: floor, steps: make([]GainStep, len(gains)), noiseBurst: map[int]int{},
		snr: func(int) float64 { return 19 }, burstClip: func(int) float64 { return 0 }, idleClip: func(int) float64 { return 0 }}
	for i, g := range gains {
		f.steps[i].TenthDB = g
	}
	return f
}

func (f *fakeRx) measure(i int, idle time.Duration, bursts int, _ time.Duration) error {
	o := newObserver()
	st := &chanState{}
	o.blocks["c"] = st
	for k := 0; k < 5; k++ {
		st.idle = append(st.idle, f.floor(i))
	}
	o.idleBlocks, o.idleClipSum = 5, 5*f.idleClip(i)
	n := bursts
	if idle > 0 {
		f.noiseCalls = append(f.noiseCalls, i)
		n = f.noiseBurst[i]
	}
	if !f.noBursts {
		for k := 0; k < n; k++ {
			st.bursts = append(st.bursts, Burst{Channel: "c", Blocks: 10, PowerDBFS: f.floor(i) + f.snr(i), Clipping: f.burstClip(i)})
		}
	}
	f.steps[i].merge(o)
	return nil
}

func (f *fakeRx) search() *gainSearch {
	opt := GainOptions{NoiseTime: time.Second, MaxLossDB: 1, StepBursts: 3,
		MaxStepTime: time.Minute, SNRToleranceDB: 1, MaxClipping: 0.001}
	return newGainSearch(f.steps, opt, f.measure, slog.New(slog.DiscardHandler))
}

// runFrom checks candidate c as run does after locating it.
func (g *gainSearch) runFrom(ctx context.Context, c int) (*GainResult, error) {
	res := &GainResult{Steps: g.steps, BaseDBFS: g.base, Candidate: c, Chosen: c}
	return g.check(ctx, res, c)
}

func gainAt(f *fakeRx, i int) float64 { return float64(f.steps[i].TenthDB) / 10 }

func indexOf(gains []int, tenthDB int) int {
	for i, g := range gains {
		if g == tenthDB {
			return i
		}
	}
	return -1
}

func TestLossDB(t *testing.T) {
	for _, c := range []struct{ rise, loss float64 }{{3.01, 3.0}, {6.87, 1.0}, {9.64, 0.5}} {
		if got := LossDB(c.rise); math.Abs(got-c.loss) > 0.02 {
			t.Errorf("LossDB(%.2f) = %.3f, want %.2f", c.rise, got, c.loss)
		}
	}
	if !math.IsInf(LossDB(0), 1) {
		t.Errorf("LossDB(0) = %v, want +Inf", LossDB(0))
	}
	if got := LossDB(LossDB(1)); math.Abs(got-1) > 1e-9 {
		t.Errorf("LossDB is not its own inverse: %v", got)
	}
}

func TestLocateMeasuredCurves(t *testing.T) {
	for _, c := range []struct {
		name  string
		floor []float64
		want  float64
	}{{"site t", floorSiteT, 32.8}, {"site b", floorSiteB, 28.0}} {
		f := newFake(r820t, func(i int) float64 { return c.floor[i] })
		got, why, err := f.search().locate(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if gainAt(f, got) != c.want {
			t.Errorf("%s: candidate %.1f dB (%s), want %.1f", c.name, gainAt(f, got), why, c.want)
		}
		// Three for the flat bottom, then a bisection over the rest.
		if n := len(f.noiseCalls); n > 3+5 {
			t.Errorf("%s: %d noise measurements, want at most 8", c.name, n)
		}
	}
}

func TestLocateCurveShapes(t *testing.T) {
	e4000 := []int{-10, 15, 40, 65, 90, 115, 140, 165, 190, 215, 240, 290, 340, 420}
	for _, c := range []struct {
		name  string
		gains []int
		floor func(g float64) float64
		want  float64
	}{
		// Received noise dominates from the start: the floor rises with
		// every step, so the lowest gain is already on the plateau.
		{"rising from the start", r820t, func(g float64) float64 { return -50 + g }, 0},
		// Never leaves the ADC floor: more gain still helps up to the top.
		{"flat throughout", r820t, func(float64) float64 { return -58 }, 49.6},
		// A coarse table and a curve that starts rising late.
		{"coarse table", e4000, func(g float64) float64 { return -55 + 10*math.Log10(1+math.Pow(10, (g-30)/10)) }, 42.0},
	} {
		f := newFake(c.gains, func(i int) float64 { return c.floor(float64(c.gains[i]) / 10) })
		got, why, err := f.search().locate(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if gainAt(f, got) != c.want {
			t.Errorf("%s: candidate %.1f dB (%s), want %.1f", c.name, gainAt(f, got), why, c.want)
		}
	}
}

func TestLocateStopsBelowIdleClipping(t *testing.T) {
	clipFrom := indexOf(r820t, 402)
	f := newFake(r820t, func(i int) float64 { return floorSiteT[i] })
	f.idleClip = func(i int) float64 {
		if i >= clipFrom {
			return 0.01
		}
		return 0
	}
	g := f.search()
	g.opt.MaxLossDB = 0.1 // needs a rise of 16.4 dB, only reached above the clipping
	got, why, err := g.locate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := clipFrom - 1; got != want {
		t.Errorf("candidate %.1f dB (%s), want %.1f", gainAt(f, got), why, gainAt(f, want))
	}
}

// TestClippingBurstBoundsSearch checks that one clipping transmission seen
// while measuring noise excludes its step and all above for good.
func TestClippingBurstBoundsSearch(t *testing.T) {
	clipAt := indexOf(r820t, 297)
	f := newFake(r820t, func(i int) float64 { return floorSiteT[i] })
	f.burstClip = func(i int) float64 {
		if i >= clipAt {
			return 0.02
		}
		return 0
	}
	f.noiseBurst[clipAt] = 1
	g := f.search()
	got, _, err := g.locate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got >= clipAt {
		t.Errorf("candidate %.1f dB at or above the clipping step %.1f", gainAt(f, got), gainAt(f, clipAt))
	}
	seen := false
	for _, i := range f.noiseCalls {
		if seen && i > clipAt {
			t.Errorf("measured %.1f dB after the step at %.1f dB was known to clip", gainAt(f, i), gainAt(f, clipAt))
		}
		seen = seen || i == clipAt
	}
	if !seen {
		t.Fatal("the clipping step was never measured")
	}
	chosen, _, _, _, err := g.verify(context.Background(), got)
	if err != nil {
		t.Fatal(err)
	}
	if chosen >= clipAt {
		t.Errorf("chosen %.1f dB at or above the clipping step", gainAt(f, chosen))
	}
}

func TestVerify(t *testing.T) {
	cand := indexOf(r820t, 328)
	for _, c := range []struct {
		name       string
		plateau    int // first step index on the SNR plateau
		noiseBurst map[int]int
		noBursts   bool
		want       float64
		verified   bool
	}{
		{"candidate on the plateau", indexOf(r820t, 254), nil, false, 32.8, true},
		{"plateau starts higher", indexOf(r820t, 364), nil, false, 36.4, true},
		{"transmissions seen lower down", indexOf(r820t, 254), map[int]int{indexOf(r820t, 254): 3}, false, 25.4, true},
		{"no traffic", indexOf(r820t, 254), nil, true, 32.8, false},
	} {
		f := newFake(r820t, func(i int) float64 { return floorSiteT[i] })
		f.snr = func(i int) float64 {
			if i >= c.plateau {
				return 19
			}
			return 15
		}
		f.noBursts = c.noBursts
		for i, n := range c.noiseBurst {
			f.noiseBurst[i] = n
			if err := f.measure(i, time.Second, 0, 0); err != nil {
				t.Fatal(err)
			}
		}
		g := f.search()
		got, _, verified, why, err := g.verify(context.Background(), cand)
		if err != nil {
			t.Fatal(err)
		}
		if gainAt(f, got) != c.want || verified != c.verified {
			t.Errorf("%s: chose %.1f dB verified=%v (%s), want %.1f verified=%v", c.name, gainAt(f, got), verified, why, c.want, c.verified)
		}
	}
}

func TestVerifyLowersWhenTransmissionsClip(t *testing.T) {
	cand := indexOf(r820t, 328)
	f := newFake(r820t, func(i int) float64 { return floorSiteT[i] })
	f.burstClip = func(i int) float64 {
		if i >= cand {
			return 0.02
		}
		return 0
	}
	got, _, _, why, err := f.search().verify(context.Background(), cand)
	if err != nil {
		t.Fatal(err)
	}
	if got >= cand {
		t.Errorf("chose %.1f dB (%s), want below the clipping %.1f dB", gainAt(f, got), why, gainAt(f, cand))
	}
}

// TestLocateFullNoise checks that measuring the whole curve chooses the
// lowest step from which on every floor has risen, so one stray reading
// below it (here a transmission the idle filter missed) does not count.
func TestLocateFullNoise(t *testing.T) {
	stray := indexOf(r820t, 280)
	f := newFake(r820t, func(i int) float64 {
		if i == stray {
			return -50
		}
		return floorSiteT[i]
	})
	g := f.search()
	g.opt.FullNoise = true
	got, why, err := g.locate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if gainAt(f, got) != 32.8 {
		t.Errorf("candidate %.1f dB (%s), want 32.8", gainAt(f, got), why)
	}
	if len(f.noiseCalls) != len(r820t) {
		t.Errorf("%d noise measurements, want all %d steps", len(f.noiseCalls), len(r820t))
	}
}

func TestCheckClipping(t *testing.T) {
	cand := indexOf(r820t, 328)
	for _, c := range []struct {
		name     string
		clipFrom int
		want     float64
	}{{"no clipping", len(r820t), 32.8}, {"clips at the candidate", cand, 29.7}} {
		f := newFake(r820t, func(i int) float64 { return floorSiteT[i] })
		f.burstClip = func(i int) float64 {
			if i >= c.clipFrom {
				return 0.02
			}
			return 0
		}
		g := f.search()
		g.opt.Check, g.opt.StepBursts = CheckClipping, 1
		res, err := g.runFrom(context.Background(), cand)
		if err != nil {
			t.Fatal(err)
		}
		if gainAt(f, res.Chosen) != c.want || res.Verified {
			t.Errorf("%s: chose %.1f dB verified=%v (%s), want %.1f unverified", c.name, gainAt(f, res.Chosen), res.Verified, res.Reason, c.want)
		}
	}
}

// TestEdgeWalksDownToPlateau checks the precise mode's last phase: from a
// verified candidate it goes down to the lowest step on the plateau and
// stops two steps below it.
func TestEdgeWalksDownToPlateau(t *testing.T) {
	plateau := indexOf(r820t, 254)
	f := newFake(r820t, func(i int) float64 { return floorSiteT[i] })
	f.snr = func(i int) float64 {
		if i >= plateau {
			return 19
		}
		return 15
	}
	g := f.search()
	g.opt.Check = CheckEdge
	res, err := g.runFrom(context.Background(), indexOf(r820t, 328))
	if err != nil {
		t.Fatal(err)
	}
	if gainAt(f, res.Chosen) != 25.4 || !res.Verified {
		t.Errorf("chose %.1f dB verified=%v (%s), want 25.4 verified", gainAt(f, res.Chosen), res.Verified, res.Reason)
	}
	for i := 0; i < plateau-2; i++ {
		if len(f.steps[i].Bursts) > 0 {
			t.Errorf("measured %.1f dB, more than two steps below the plateau", gainAt(f, i))
		}
	}
}

func TestModePresets(t *testing.T) {
	var prev time.Duration
	for _, m := range []Mode{ModeFast, ModeNormal, ModePrecise} {
		p, err := m.Preset()
		if err != nil {
			t.Fatal(err)
		}
		if p.PPM.Passes < 1 || p.PPM.Bursts < 1 || p.Gain.StepBursts < 1 || p.Gain.NoiseTime <= 0 {
			t.Errorf("%s: incomplete preset %+v", m, p)
		}
		if p.Gain.MaxStepTime < prev {
			t.Errorf("%s waits less for a transmission than the faster mode before it", m)
		}
		prev = p.Gain.MaxStepTime
	}
	if _, err := Mode("slow").Preset(); err == nil {
		t.Error("unknown mode must fail")
	}
}

// TestRunCollectsIdleAndBursts checks the device measurement: a noise
// measurement ends once enough idle time is collected, keeps the
// transmissions it saw and gives them an SNR against the step's floor.
func TestRunCollectsIdleAndBursts(t *testing.T) {
	src, chans, dev := burstSetup(0.4)
	obs := newObserver()
	start := time.Now()
	if _, err := runIdle(context.Background(), src, chans, dev, obs, time.Minute, 3*time.Second, slog.Default()); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Errorf("ran %s, want an early stop once idle time is collected", d)
	}
	var s GainStep
	s.merge(obs)
	if math.IsNaN(s.NoiseDBFS()) {
		t.Fatal("no noise floor")
	}
	snrs := s.SNRs()
	if len(snrs) == 0 {
		t.Fatal("no transmissions kept")
	}
	// Amplitude 0.4 of full scale against uniform noise of ±0.01: far above
	// the floor.
	if m := median(snrs); m < 20 {
		t.Errorf("burst SNR %.1f dB against the step floor, want above 20", m)
	}
}

// burstSetup returns a source with one channel and a device that keys a
// burst of the given amplitude for 0.3 s every 2 s.
func burstSetup(amp float64) (config.SourceConfig, []config.ChannelConfig, *mock.Replay) {
	const f = 150000000
	src := config.SourceConfig{Name: "s", Type: config.SourceRTLSDR}
	chans := []config.ChannelConfig{{Name: "c", Source: "s", Frequency: f, Decoders: []config.DecoderConfig{{Protocol: "pocsag1200"}}}}
	return src, chans, fmBurstDeviceAmp(f, 0, 0.3, 2.0, amp)
}
