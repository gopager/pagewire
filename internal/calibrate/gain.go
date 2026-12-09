package calibrate

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"time"

	"github.com/gopager/pagewire/internal/config"
	"github.com/gopager/pagewire/internal/sdr"
)

// The gain calibration rests on how noise adds up in a receiver chain:
// noise from behind the adjustable gain (ADC, later stages) does not change
// with the gain and forms the flat bottom of the noise-floor curve; noise
// from in front of it (antenna, first amplifier) rises with the gain. More
// gain only improves the SNR while the noise behind the gain still
// contributes noticeably. How far the floor has risen above its flat bottom
// therefore tells how much SNR the noise behind the gain still costs, and
// the floor can be measured quickly because a channel is idle most of the
// time. A few transmissions then confirm the choice.

// GainOptions controls CalibrateGain.
type GainOptions struct {
	// NoiseTime is the idle time collected per gain step for the noise
	// floor.
	NoiseTime time.Duration
	// FullNoise measures the noise floor of every step instead of
	// bisecting, and takes the lowest step from which on every step has
	// risen enough, so a single stray measurement cannot mislead it.
	FullNoise bool
	// MaxLossDB is the SNR loss to noise behind the gain that the chosen
	// step may still have.
	MaxLossDB float64
	// StepBursts is the number of transmissions per step a comparison
	// needs; a verdict that would raise the gain is confirmed with more
	// (see confirmBursts).
	StepBursts int
	// MaxStepTime bounds the wait for one transmission.
	MaxStepTime time.Duration
	// SNRToleranceDB is how far below a higher step a step's SNR may be
	// and still count as being on the plateau.
	SNRToleranceDB float64
	// MaxClipping is the largest accepted share of clipped ADC samples,
	// while idle or within transmissions.
	MaxClipping float64
	// Check selects how transmissions confirm the noise floor's choice.
	Check GainCheck
}

// GainCheck says how transmissions confirm the gain the noise floor
// suggests.
type GainCheck int

const (
	// CheckPlateau compares the candidate with a step well above it and
	// raises the gain until both are equally good.
	CheckPlateau GainCheck = iota
	// CheckClipping only makes sure transmissions do not clip at the
	// candidate, lowering the gain if they do.
	CheckClipping
	// CheckEdge does CheckPlateau, then measures the steps below one by
	// one down to the lowest one still on the plateau.
	CheckEdge
)

// Reference span for the verification: the candidate is compared with a
// step this far above it, far enough that a flat SNR means a plateau.
const (
	refMinTenthDB = 60
	refMaxTenthDB = 120
)

// noiseSlack extends a noise measurement so a transmission in progress can
// end and its step still collect enough idle time.
const noiseSlack = 30 * time.Second

// confirmBursts is the least number of transmissions per step behind a
// verdict that raises the gain: a few weak repeat copies among three
// transmissions must not decide it.
const confirmBursts = 8

// flatSpanDB is the largest spread of the lowest steps' noise floors that
// still counts as the flat, gain-independent bottom of the curve.
const flatSpanDB = 1.0

// GainStep is everything measured at one tuner gain.
type GainStep struct {
	TenthDB int
	// Bursts are the transmissions seen at this gain, in any phase.
	Bursts []Burst
	// idle holds the power of idle blocks per channel in dBFS.
	idle        map[string][]float64
	idleClipSum float64
	idleClipN   int
}

// NoiseDBFS returns the noise floor of the step: the median idle block
// power, over channels the median of their floors; NaN without idle blocks.
func (s *GainStep) NoiseDBFS() float64 {
	var floors []float64
	for ch := range s.idle {
		if f := s.floor(ch); !math.IsNaN(f) {
			floors = append(floors, f)
		}
	}
	return median(floors)
}

func (s *GainStep) floor(ch string) float64 { return median(s.idle[ch]) }

// IdleClipping returns the mean share of clipped ADC samples while idle.
func (s *GainStep) IdleClipping() float64 {
	if s.idleClipN == 0 {
		return 0
	}
	return s.idleClipSum / float64(s.idleClipN)
}

// SNRs returns the SNR of every burst against the noise floor of its
// channel at this step, skipping bursts on channels without a floor.
func (s *GainStep) SNRs() []float64 {
	var out []float64
	for _, b := range s.Bursts {
		if f := s.floor(b.Channel); !math.IsNaN(f) {
			out = append(out, b.PowerDBFS-f)
		}
	}
	return out
}

// SNRdB returns the median burst SNR, NaN without bursts.
func (s *GainStep) SNRdB() float64 { return median(s.SNRs()) }

// BurstClipping returns the median share of clipped ADC samples within
// the bursts, 0 without bursts.
func (s *GainStep) BurstClipping() float64 {
	if len(s.Bursts) == 0 {
		return 0
	}
	v := make([]float64, len(s.Bursts))
	for i, b := range s.Bursts {
		v[i] = b.Clipping
	}
	return median(v)
}

// Measured reports whether the step has been listened to at all.
func (s *GainStep) Measured() bool { return s.idleClipN > 0 || len(s.Bursts) > 0 }

// clips reports whether the step is known to clip: while idle, or within
// any single transmission, since a transmission that clips here clips at
// every higher gain too.
func (s *GainStep) clips(maxClipping float64) bool {
	if s.IdleClipping() > maxClipping {
		return true
	}
	for _, b := range s.Bursts {
		if b.Clipping > maxClipping {
			return true
		}
	}
	return false
}

func (s *GainStep) merge(o *observer) {
	if s.idle == nil {
		s.idle = map[string][]float64{}
	}
	for ch, st := range o.blocks {
		s.idle[ch] = append(s.idle[ch], st.idle...)
	}
	s.Bursts = append(s.Bursts, o.allBursts()...)
	s.idleClipSum += o.idleClipSum
	s.idleClipN += o.idleBlocks
}

// GainResult is the outcome of CalibrateGain.
type GainResult struct {
	// Steps are all gain steps in ascending order.
	Steps []GainStep
	// BaseDBFS is the flat bottom of the noise-floor curve, NaN when the
	// lowest steps are not flat.
	BaseDBFS float64
	// Candidate is the step the noise floor suggests, Chosen the result;
	// both index Steps and are -1 when nothing could be chosen.
	Candidate, Chosen int
	// Verified says whether transmissions confirmed the choice.
	Verified bool
	Reason   string
}

// RiseDB returns how far step i's noise floor lies above the flat bottom
// (NaN when step i has no noise floor or the bottom is not flat).
func (r *GainResult) RiseDB(i int) float64 { return r.Steps[i].NoiseDBFS() - r.BaseDBFS }

// LossDB returns the SNR a receiver loses to the noise behind its gain
// when the noise floor has risen riseDB above that noise alone: with the
// noise in front of the gain at 10^(rise/10)-1 times the noise behind it,
// the loss is 10·log10(1 + 1/that). The relation is symmetric, so LossDB
// of a loss also gives the rise needed for it.
func LossDB(riseDB float64) float64 {
	front := math.Pow(10, riseDB/10) - 1
	if front <= 0 {
		return math.Inf(1)
	}
	return 10 * math.Log10(1+1/front)
}

// measureFunc measures step i: it collects at least idle of idle time and
// at least bursts new transmissions, giving up after maxTime, and adds
// what it saw to the step.
type measureFunc func(i int, idle time.Duration, bursts int, maxTime time.Duration) error

// gainSearch runs the phases of the gain calibration over steps. Every
// measurement of every phase adds to what is known: a step that clips
// bounds the search from above for good, and transmissions seen while
// measuring noise count towards the verification.
type gainSearch struct {
	steps   []GainStep
	opt     GainOptions
	measure measureFunc
	log     *slog.Logger
	// bound is the lowest step known to clip; steps from here on are out.
	bound int
	base  float64
}

func newGainSearch(steps []GainStep, opt GainOptions, measure measureFunc, log *slog.Logger) *gainSearch {
	return &gainSearch{steps: steps, opt: opt, measure: measure, log: log, bound: len(steps), base: math.NaN()}
}

// do runs one measurement of step i and lowers the bound when the step
// turns out to clip.
func (g *gainSearch) do(i int, idle time.Duration, bursts int, maxTime time.Duration) error {
	if err := g.measure(i, idle, bursts, maxTime); err != nil {
		return err
	}
	if i < g.bound && g.steps[i].clips(g.opt.MaxClipping) {
		g.log.Info("gain step clips", "gain_db", g.db(i))
		g.bound = i
	}
	return nil
}

func (g *gainSearch) db(i int) float64 { return float64(g.steps[i].TenthDB) / 10 }

// noise measures the noise floor of step i unless known already.
func (g *gainSearch) noise(ctx context.Context, i int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !math.IsNaN(g.steps[i].NoiseDBFS()) {
		return nil
	}
	if err := g.do(i, g.opt.NoiseTime, 0, 10*g.opt.NoiseTime+noiseSlack); err != nil {
		return err
	}
	s := &g.steps[i]
	g.log.Info("gain noise measured", "gain_db", g.db(i), "noise_dbfs", fmt.Sprintf("%.1f", s.NoiseDBFS()),
		"idle_clipping", fmt.Sprintf("%.4f", s.IdleClipping()), "bursts", len(s.Bursts))
	return nil
}

// locate finds the candidate from the noise floor alone: the lowest step
// whose floor has risen enough above the flat bottom that the noise behind
// the gain costs at most MaxLossDB, below any step known to clip. Floor
// and clipping only grow with the gain, so after the lowest steps a
// bisection over the remaining ones suffices.
func (g *gainSearch) locate(ctx context.Context) (int, string, error) {
	n := len(g.steps)
	if n == 0 {
		return -1, "the device reports no gain steps", nil
	}
	first := min(3, n)
	for i := 0; i < first; i++ {
		if err := g.noise(ctx, i); err != nil {
			return -1, "", err
		}
	}
	if g.bound == 0 {
		return 0, "the lowest gain already clips", nil
	}
	var low []float64
	for i := 0; i < min(first, g.bound); i++ {
		if f := g.steps[i].NoiseDBFS(); !math.IsNaN(f) {
			low = append(low, f)
		}
	}
	if len(low) == 0 {
		return 0, "no idle time to measure the noise floor in", nil
	}
	sort.Float64s(low)
	if low[len(low)-1]-low[0] > flatSpanDB {
		return 0, "the noise floor already rises at the lowest gains, so received noise dominates there", nil
	}
	g.base = median(low)
	need := LossDB(g.opt.MaxLossDB)
	risen := func(i int) bool { return g.steps[i].NoiseDBFS()-g.base >= need }
	for i := 0; i < min(first, g.bound); i++ {
		if risen(i) {
			return i, g.riseReason(i), nil
		}
	}
	if g.opt.FullNoise {
		for i := first; i < g.bound; i++ {
			if err := g.noise(ctx, i); err != nil {
				return -1, "", err
			}
		}
		hi := g.bound
		for hi > 0 && risen(hi-1) {
			hi--
		}
		return g.pick(hi)
	}
	// Invariant: lo neither clips nor has risen enough; hi does either, or
	// is one past the end.
	lo, hi := min(first, g.bound)-1, n
	for hi-lo > 1 {
		mid := (lo + hi) / 2
		if mid < g.bound {
			if err := g.noise(ctx, mid); err != nil {
				return -1, "", err
			}
		}
		if mid >= g.bound || risen(mid) {
			hi = mid
		} else {
			lo = mid
		}
	}
	return g.pick(hi)
}

// pick turns hi, the lowest step that clips or from which on the floor has
// risen enough, into the candidate: hi itself, or the step below it when
// hi clips or lies past the end.
func (g *gainSearch) pick(hi int) (int, string, error) {
	switch {
	case hi == len(g.steps):
		return hi - 1, "the highest gain; the receiver's own noise still costs SNR there", nil
	case hi >= g.bound:
		return hi - 1, fmt.Sprintf("the highest gain below clipping at %.1f dB; the receiver's own noise still costs SNR there", g.db(hi)), nil
	}
	return hi, g.riseReason(hi), nil
}

func (g *gainSearch) riseReason(i int) string {
	rise := g.steps[i].NoiseDBFS() - g.base
	return fmt.Sprintf("noise floor %.1f dB above the receiver's own noise, so at most %.1f dB SNR is lost to it", rise, LossDB(rise))
}

// reference returns the step to compare candidate i with, below the bound:
// among the steps refMinTenthDB to refMaxTenthDB above it the one with the
// most transmissions (the higher on a tie), else the next step at least
// refMinTenthDB above, else the highest one; -1 when there is none above.
func (g *gainSearch) reference(i int) int {
	base := g.steps[i].TenthDB
	best := -1
	for j := i + 1; j < g.bound; j++ {
		d := g.steps[j].TenthDB - base
		if d < refMinTenthDB || d > refMaxTenthDB {
			continue
		}
		if best < 0 || len(g.steps[j].Bursts) >= len(g.steps[best].Bursts) {
			best = j
		}
	}
	if best >= 0 {
		return best
	}
	for j := i + 1; j < g.bound; j++ {
		if g.steps[j].TenthDB-base >= refMinTenthDB {
			return j
		}
	}
	if i+1 < g.bound {
		return g.bound - 1
	}
	return -1
}

// fill measures the given steps in turn, one transmission at a time, until
// each has n transmissions with a known SNR or turns out to clip; negative
// indices are skipped. It reports false when a measurement saw no
// transmission within MaxStepTime.
func (g *gainSearch) fill(ctx context.Context, n int, idx ...int) (bool, error) {
	usable := func(i int) int { return len(g.steps[i].SNRs()) }
	for {
		next := -1
		for _, i := range idx {
			if i >= 0 && i < g.bound && usable(i) < n && (next < 0 || usable(i) < usable(next)) {
				next = i
			}
		}
		if next < 0 {
			return true, nil
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		before := len(g.steps[next].Bursts)
		if err := g.do(next, 0, 1, g.opt.MaxStepTime); err != nil {
			return false, err
		}
		if len(g.steps[next].Bursts) == before {
			return false, nil
		}
	}
}

// below returns the highest step under the bound when c has reached it.
func (g *gainSearch) below(c int) int { return min(c, g.bound-1) }

// checkClipping makes sure StepBursts transmissions do not clip at c,
// going down a step for every one that does. It never counts as verified:
// it says nothing about the SNR.
func (g *gainSearch) checkClipping(ctx context.Context, c int) (int, string, error) {
	for {
		if c = g.below(c); c < 0 {
			return 0, "transmissions clip even at the lowest gain", nil
		}
		ok, err := g.fill(ctx, g.opt.StepBursts, c)
		if err != nil || !ok {
			return c, "no transmissions within the waiting time to check for clipping", err
		}
		if c < g.bound {
			return c, fmt.Sprintf("only checked for clipping: %d transmission(s) at %.1f dB without", len(g.steps[c].Bursts), g.db(c)), nil
		}
	}
}

// verify confirms candidate c with transmissions: c holds when its SNR is
// within SNRToleranceDB of a step well above it; otherwise the gain goes
// up a step at a time, never to a step known to clip. It also returns the
// step compared with, -1 when there was none.
func (g *gainSearch) verify(ctx context.Context, c int) (int, int, bool, string, error) {
	for {
		if c = g.below(c); c < 0 {
			return 0, -1, true, "transmissions clip even at the lowest gain", nil
		}
		ref := g.reference(c)
		ok, err := g.fill(ctx, g.opt.StepBursts, c, ref)
		if err != nil || !ok {
			return c, -1, false, "no transmissions within the waiting time to verify with", err
		}
		if c >= g.bound || ref >= g.bound {
			continue // a step clipped meanwhile: look again below the bound
		}
		if ref < 0 {
			return c, -1, true, "no higher gain without clipping to compare with", nil
		}
		if g.onPlateau(c, ref) {
			return g.lowestEquivalent(c, ref), ref, true, g.plateauReason(c, ref), nil
		}
		// A verdict that raises the gain is confirmed first.
		if ok, err := g.fill(ctx, g.confirmBursts(), c, ref); err != nil || !ok {
			return c, -1, false, "too few transmissions to confirm a higher gain", err
		}
		if c >= g.bound || ref >= g.bound {
			continue
		}
		if g.onPlateau(c, ref) {
			return g.lowestEquivalent(c, ref), ref, true, g.plateauReason(c, ref), nil
		}
		g.log.Info("gain step below plateau", "gain_db", g.db(c), "snr_db", fmt.Sprintf("%.1f", g.steps[c].SNRdB()),
			"ref_gain_db", g.db(ref), "ref_snr_db", fmt.Sprintf("%.1f", g.steps[ref].SNRdB()))
		c++
	}
}

func (g *gainSearch) confirmBursts() int { return max(confirmBursts, 2*g.opt.StepBursts) }

// edge walks down from c, measuring step after step against ref, and
// returns the lowest step still on the plateau. Below the plateau the SNR
// only falls, so the walk stops once two steps in a row are below it, or
// when no transmission arrives.
func (g *gainSearch) edge(ctx context.Context, c, ref int) (int, string, error) {
	lowest, off := c, 0
	for j := c - 1; j >= 0 && off < 2; j-- {
		ok, err := g.fill(ctx, g.opt.StepBursts, j)
		if err != nil {
			return lowest, "", err
		}
		if !ok {
			return lowest, fmt.Sprintf("walking down stopped at %.1f dB without transmissions", g.db(j)), nil
		}
		if g.onPlateau(j, ref) {
			lowest, off = j, 0
		} else {
			off++
			g.log.Info("gain step below plateau", "gain_db", g.db(j), "snr_db", fmt.Sprintf("%.1f", g.steps[j].SNRdB()))
		}
	}
	if lowest == c {
		return c, "no lower step on the plateau", nil
	}
	return lowest, fmt.Sprintf("lowest step on the plateau: SNR %.1f dB at %.1f dB gain", g.steps[lowest].SNRdB(), g.db(lowest)), nil
}

func (g *gainSearch) onPlateau(c, ref int) bool {
	return g.steps[c].SNRdB() >= g.steps[ref].SNRdB()-g.opt.SNRToleranceDB
}

// lowestEquivalent returns the lowest step below c whose transmissions,
// already measured in passing, show it is as good as c: enough of them,
// within tolerance of ref. Measurements beat the noise model.
func (g *gainSearch) lowestEquivalent(c, ref int) int {
	for j := 0; j < c; j++ {
		if len(g.steps[j].SNRs()) >= g.opt.StepBursts && g.onPlateau(j, ref) {
			return j
		}
	}
	return c
}

func (g *gainSearch) plateauReason(c, ref int) string {
	return fmt.Sprintf("SNR %.1f dB, within %.1f dB of %.1f dB at %.1f dB gain",
		g.steps[c].SNRdB(), g.opt.SNRToleranceDB, g.steps[ref].SNRdB(), g.db(ref))
}

// run locates the candidate from the noise floor and checks it.
func (g *gainSearch) run(ctx context.Context) (*GainResult, error) {
	res := &GainResult{Steps: g.steps, BaseDBFS: math.NaN(), Candidate: -1, Chosen: -1}
	c, why, err := g.locate(ctx)
	res.BaseDBFS, res.Candidate, res.Chosen, res.Reason = g.base, c, c, why
	if err != nil || c < 0 {
		return res, err
	}
	g.log.Info("gain candidate", "gain_db", g.db(c), "reason", why)
	return g.check(ctx, res, c)
}

// check confirms candidate c with transmissions as opt.Check says and
// records the outcome in res.
func (g *gainSearch) check(ctx context.Context, res *GainResult, c int) (*GainResult, error) {
	why := res.Reason
	if g.opt.Check == CheckClipping {
		chosen, cwhy, err := g.checkClipping(ctx, c)
		res.Chosen, res.Reason = chosen, why+"; "+cwhy
		return res, err
	}
	chosen, ref, verified, vwhy, err := g.verify(ctx, c)
	res.Chosen, res.Verified, res.Reason = chosen, verified, why+"; "+vwhy
	if err != nil || !verified || ref < 0 || g.opt.Check != CheckEdge {
		return res, err
	}
	g.log.Info("gain on plateau, walking down", "gain_db", g.db(chosen), "ref_gain_db", g.db(ref))
	chosen, ewhy, err := g.edge(ctx, chosen, ref)
	res.Chosen, res.Reason = chosen, res.Reason+"; "+ewhy
	return res, err
}

// CalibrateGain finds a tuner gain at which the receiver's own noise no
// longer limits reception and nothing clips: it locates, from the noise
// floor, the lowest step whose floor has risen far enough above the
// gain-independent bottom, and checks it with transmissions as opt.Check
// says. gains are tenths of a dB in any order.
func CalibrateGain(ctx context.Context, src config.SourceConfig, channels []config.ChannelConfig, dev sdr.Device, gains []int, opt GainOptions, log *slog.Logger) (*GainResult, error) {
	chans := referenceChannels(src, channels, 0)
	if len(chans) == 0 {
		return nil, fmt.Errorf("source %s has no channels", src.Name)
	}
	sorted := append([]int(nil), gains...)
	sort.Ints(sorted)
	steps := make([]GainStep, len(sorted))
	for i, g := range sorted {
		steps[i].TenthDB = g
	}
	measure := func(i int, idle time.Duration, bursts int, maxTime time.Duration) error {
		if err := dev.SetGain(steps[i].TenthDB); err != nil {
			return fmt.Errorf("set gain %d: %w", steps[i].TenthDB, err)
		}
		obs := newObserver()
		obs.want = bursts
		if _, err := runIdle(ctx, src, chans, dev, obs, maxTime, idle, log); err != nil {
			return err
		}
		steps[i].merge(obs)
		return nil
	}
	return newGainSearch(steps, opt, measure, log).run(ctx)
}
