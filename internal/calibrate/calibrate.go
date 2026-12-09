// Package calibrate measures the frequency correction and the tuner gain a
// source should use, from real transmissions on the configured channels or
// from a reference carrier.
package calibrate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"time"

	"github.com/gopager/pagewire/internal/config"
	"github.com/gopager/pagewire/internal/decoder"
	"github.com/gopager/pagewire/internal/pipeline"
	"github.com/gopager/pagewire/internal/sdr"
)

// Burst is one transmission seen on a channel.
type Burst struct {
	Channel  string
	Start    time.Duration
	Blocks   int
	OffsetHz float64 // mean carrier offset over the burst
	SNRdB    float64 // mean SNR over the burst
	Clipping float64 // mean share of clipped ADC samples over the burst
	// PowerDBFS is the mean channel power over the burst; the gain
	// calibration relates it to the noise floor of its own gain step.
	PowerDBFS float64
}

// OffsetResult is the outcome of the frequency measurement.
type OffsetResult struct {
	Bursts         []Burst
	MedianOffsetHz float64
	SpreadHz       float64 // median absolute deviation of the burst offsets
	// PPMDelta is the correction to add to the configured ppm. A positive
	// ppm raises the frequency the dongle actually receives at, so a
	// carrier seen below its nominal frequency needs a larger ppm.
	PPMDelta float64
	// ReferenceHz is the frequency the offsets refer to.
	ReferenceHz float64
}

// observer collects per-block channel status from the pipeline.
type observer struct {
	start  time.Time
	blocks map[string]*chanState
	// want, when positive, ends the measurement once that many bursts are
	// complete; wantIdle, when positive, once every channel has that many
	// idle blocks. With both set, both must be met. stop is set by run.
	want     int
	wantIdle int
	stop     context.CancelFunc
	nBurst   int
	// Clipping in blocks without signal, summed over all channels.
	idleClipSum float64
	idleBlocks  int
}

// warmupBlocks are skipped before idle blocks count towards the noise
// floor, so filters and the tuner have settled after a restart.
const warmupBlocks = 4

type chanState struct {
	bursts  []Burst
	cur     *Burst
	offSum  float64
	snrSum  float64
	clipSum float64
	powSum  float64
	blocks  int
	// idle holds the power of blocks without signal after the warm-up.
	idle []float64
}

func newObserver() *observer { return &observer{start: time.Now(), blocks: map[string]*chanState{}} }

// Audio implements pipeline.AudioSink.
func (o *observer) Audio(*pipeline.Channel, []float32) {}

// Block implements pipeline.BlockObserver.
func (o *observer) Block(ch *pipeline.Channel, audio []float32, open bool) {
	st := o.blocks[ch.Name]
	if st == nil {
		st = &chanState{}
		o.blocks[ch.Name] = st
	}
	s := ch.Status()
	st.blocks++
	// A burst spans the held gate; only blocks that carry signal themselves
	// contribute to the offset and SNR averages.
	switch {
	case open && st.cur == nil:
		st.cur = &Burst{Channel: ch.Name, Start: time.Since(o.start)}
		st.offSum, st.snrSum, st.clipSum, st.powSum = 0, 0, 0, 0
		fallthrough
	case open:
		if s.Signal {
			st.cur.Blocks++
			st.offSum += s.FreqOffsetHz
			st.snrSum += s.SNRdB
			st.clipSum += s.Clipping
			st.powSum += s.RSSIdBFS
		}
	case !open && st.cur != nil:
		o.closeBurst(st)
	}
	// Idle means neither a transmission nor the edge of one in the block,
	// for the clipping as for the noise floor.
	if !open && !s.Signal {
		o.idleClipSum += s.Clipping
		o.idleBlocks++
		if st.blocks > warmupBlocks {
			st.idle = append(st.idle, s.RSSIdBFS)
		}
	}
	o.checkDone()
}

// checkDone ends the measurement once its burst and idle targets are met
// and no burst is in progress.
func (o *observer) checkDone() {
	if o.stop == nil || (o.want <= 0 && o.wantIdle <= 0) {
		return
	}
	if o.nBurst < o.want {
		return
	}
	for _, st := range o.blocks {
		if st.cur != nil || len(st.idle) < o.wantIdle {
			return
		}
	}
	o.stop()
}

// idleClipping returns the mean share of clipped ADC samples in blocks
// without a transmission (0-1).
func (o *observer) idleClipping() float64 {
	if o.idleBlocks == 0 {
		return 0
	}
	return o.idleClipSum / float64(o.idleBlocks)
}

func (o *observer) closeBurst(st *chanState) {
	b := st.cur
	st.cur = nil
	if b.Blocks < 2 {
		return // too short to trust
	}
	b.OffsetHz = st.offSum / float64(b.Blocks)
	b.SNRdB = st.snrSum / float64(b.Blocks)
	b.Clipping = st.clipSum / float64(b.Blocks)
	b.PowerDBFS = st.powSum / float64(b.Blocks)
	st.bursts = append(st.bursts, *b)
	o.nBurst++
}

func (o *observer) finish() {
	for _, st := range o.blocks {
		if st.cur != nil {
			o.closeBurst(st)
		}
	}
}

func (o *observer) allBursts() []Burst {
	var out []Burst
	for _, st := range o.blocks {
		out = append(out, st.bursts...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	return out
}

func median(v []float64) float64 {
	if len(v) == 0 {
		return math.NaN()
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	if n := len(s); n%2 == 1 {
		return s[n/2]
	} else {
		return (s[n/2-1] + s[n/2]) / 2
	}
}

// run streams the source for d (or until ctx ends, or until obs has seen
// obs.want bursts) with the given observer.
func run(ctx context.Context, src config.SourceConfig, channels []config.ChannelConfig, dev sdr.Device, obs *observer, d time.Duration, log *slog.Logger) (*pipeline.Source, error) {
	return runIdle(ctx, src, channels, dev, obs, d, 0, log)
}

// runIdle is run with an idle target: when idle is positive, the
// measurement also waits until every channel has collected that much idle
// time after the warm-up.
func runIdle(ctx context.Context, src config.SourceConfig, channels []config.ChannelConfig, dev sdr.Device, obs *observer, d, idle time.Duration, log *slog.Logger) (*pipeline.Source, error) {
	ps, err := pipeline.NewSource(src, channels, dev, decoder.DefaultRate, obs, nil, log)
	if err != nil {
		return nil, err
	}
	if idle > 0 {
		blockDur := float64(pipeline.BlockSamples) / float64(ps.Plan.SampleRate)
		obs.wantIdle = int(math.Ceil(idle.Seconds() / blockDur))
	}
	rctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	obs.stop = cancel
	err = ps.Run(rctx)
	obs.finish()
	if err != nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		return ps, err
	}
	return ps, nil
}

// referenceChannels returns the channel plan for the measurement: the
// configured channels, or a single channel on referenceHz.
func referenceChannels(src config.SourceConfig, channels []config.ChannelConfig, referenceHz uint32) []config.ChannelConfig {
	if referenceHz == 0 {
		var mine []config.ChannelConfig
		for _, ch := range channels {
			if ch.Source == src.Name {
				mine = append(mine, ch)
			}
		}
		return mine
	}
	return []config.ChannelConfig{{Name: "reference", Source: src.Name, Frequency: config.Frequency(referenceHz), Squelch: config.Level{Auto: true, Set: true},
		Decoders: []config.DecoderConfig{{Protocol: "pocsag1200"}}}}
}

// MeasureOffset listens until it has seen bursts transmissions, or for d,
// and estimates the remaining carrier offset from every transmission (or
// from the reference carrier, which is always listened to for d). The
// offset is the mean discriminator output while the squelch is open, so a
// balanced FSK burst or an unmodulated carrier both yield the carrier
// position.
func MeasureOffset(ctx context.Context, src config.SourceConfig, channels []config.ChannelConfig, dev sdr.Device, referenceHz uint32, bursts int, d time.Duration, log *slog.Logger) (*OffsetResult, error) {
	chans := referenceChannels(src, channels, referenceHz)
	if len(chans) == 0 {
		return nil, fmt.Errorf("source %s has no channels", src.Name)
	}
	obs := newObserver()
	if referenceHz == 0 {
		obs.want = bursts
	}
	if _, err := run(ctx, src, chans, dev, obs, d, log); err != nil {
		return nil, err
	}
	res := &OffsetResult{Bursts: obs.allBursts(), ReferenceHz: float64(chans[0].Frequency)}
	if len(res.Bursts) == 0 {
		return res, nil
	}
	offs := make([]float64, len(res.Bursts))
	for i, b := range res.Bursts {
		offs[i] = b.OffsetHz
	}
	res.MedianOffsetHz = median(offs)
	deviations := make([]float64, len(offs))
	for i, o := range offs {
		deviations[i] = math.Abs(o - res.MedianOffsetHz)
	}
	res.SpreadHz = median(deviations)
	res.PPMDelta = -res.MedianOffsetHz / res.ReferenceHz * 1e6
	return res, nil
}

// MaxTrustedOffsetHz bounds the carrier offset for which the burst method
// is unbiased: further out, the channel filter's edge attenuates one FSK
// tone more than the other and skews the discriminator mean.
const MaxTrustedOffsetHz = 1000

// PPMOptions controls MeasureOffsetIterative.
type PPMOptions struct {
	// Bursts ends a pass once that many transmissions are seen; 0 listens
	// for the whole MaxPassTime.
	Bursts int
	// MaxPassTime bounds one pass.
	MaxPassTime time.Duration
	// Passes bounds the number of passes.
	Passes int
}

// MeasureOffsetIterative repeats MeasureOffset, applying the estimate to
// the device's ppm between passes, until the remaining offset is within
// MaxTrustedOffsetHz or opt.Passes are exhausted. It returns the final
// result and the resulting ppm, and leaves the device at that ppm so that
// later measurements already use it.
func MeasureOffsetIterative(ctx context.Context, src config.SourceConfig, channels []config.ChannelConfig, dev sdr.Device, startPPM int, referenceHz uint32, opt PPMOptions, log *slog.Logger) (*OffsetResult, int, error) {
	ppm := startPPM
	var last *OffsetResult
	for pass := 1; pass <= opt.Passes; pass++ {
		res, err := MeasureOffset(ctx, src, channels, dev, referenceHz, opt.Bursts, opt.MaxPassTime, log)
		if err != nil {
			return last, ppm, err
		}
		last = res
		if len(res.Bursts) == 0 {
			break
		}
		step := int(math.Round(res.PPMDelta))
		log.Info("ppm pass", "pass", pass, "offset_hz", fmt.Sprintf("%.0f", res.MedianOffsetHz), "bursts", len(res.Bursts), "ppm", ppm, "delta", step)
		if step == 0 {
			break
		}
		ppm += step
		if err := dev.SetPPM(ppm); err != nil {
			return last, ppm, fmt.Errorf("set ppm %d: %w", ppm, err)
		}
		if math.Abs(res.MedianOffsetHz) <= MaxTrustedOffsetHz {
			break
		}
	}
	return last, ppm, nil
}
