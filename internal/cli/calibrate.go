package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"sort"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/gopager/pagewire/internal/calibrate"
	"github.com/gopager/pagewire/internal/config"
	_ "github.com/gopager/pagewire/internal/decoder/mmng"
	"github.com/gopager/pagewire/internal/observe"
	"github.com/gopager/pagewire/internal/source"
)

// CalibrateCmd measures ppm and gain for an SDR source.
type CalibrateCmd struct {
	Source       string        `help:"Source to calibrate (default: the only one)."`
	PPM          bool          `help:"Measure the frequency correction."`
	Gain         bool          `help:"Find the tuner gain from the noise floor and check it with transmissions."`
	All          bool          `help:"Measure everything (default when nothing is selected)."`
	Mode         string        `help:"How thoroughly to measure. fast: few transmissions per ppm pass; gain from the noise floor, only checked for clipping. normal: gain checked against a higher step. precise: more transmissions, every noise step, then each step down to the lowest still as good. Flags marked 'default from --mode' override single settings; the combinations of the modes are the tested ones." enum:"fast,normal,precise" default:"normal"`
	PPMBursts    int           `name:"ppm-bursts" help:"Transmissions that end a ppm measurement pass (default from --mode)."`
	Duration     time.Duration `help:"Longest listening time per ppm measurement pass (default from --mode)."`
	Passes       int           `help:"Most ppm measurement passes; the correction is applied between passes until the residual is small (default from --mode)."`
	NoiseTime    time.Duration `help:"Idle time per gain step for measuring the noise floor (default from --mode)."`
	MaxLoss      float64       `help:"SNR loss to the receiver's own noise that the chosen gain may still have, in dB." default:"1"`
	StepBursts   int           `help:"Transmissions per gain step when comparing steps (default from --mode)."`
	MaxStepTime  time.Duration `help:"Longest wait for one transmission while checking the gain (default from --mode)."`
	SNRTolerance float64       `help:"How far below a higher gain step the SNR may be and still count as equally good, in dB." default:"1"`
	ReferenceHz  uint32        `help:"Use an unmodulated carrier at this frequency instead of the channels (ppm only)."`
	GSM          string        `help:"Measure ppm against GSM base stations in this band instead (gsm850, gsm900, egsm900, dcs1800, pcs1900); needs 2G service in reach." enum:",gsm850,gsm900,egsm900,dcs1800,pcs1900" default:""`
	GSMChannels  int           `help:"How many GSM carriers to measure." default:"3"`
	MaxClipping  float64       `help:"Reject gain steps with a higher share of clipped samples." default:"0.001"`
	Apply        bool          `help:"Write the results into the configuration file."`
}

// Run implements the command.
func (c CalibrateCmd) Run(cctx *Context, root *CLI) error {
	cfg, err := config.LoadReceiver(root.Config)
	if err != nil {
		return err
	}
	log := observe.NewLogger(cfg.Observability.Log, cfg.Instance, cctx.Stderr)
	src, err := pickSource(cfg, c.Source)
	if err != nil {
		return err
	}
	if src.Type == config.SourceAudio {
		return fmt.Errorf("source %s is an audio source; nothing to calibrate", src.Name)
	}
	if !c.PPM && !c.Gain {
		c.All = true
	}
	preset, err := c.preset()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	dev, err := source.OpenSDR(ctx, *src)
	if err != nil {
		return err
	}
	defer dev.Close()
	info := dev.Info()
	fmt.Fprintf(cctx.Stdout, "calibrating source %s (%s, tuner %s, serial %s)\n", src.Name, info.Driver, info.Tuner, info.Serial)

	var newPPM *int
	var newGain *config.Gain
	if c.All || c.PPM {
		switch {
		case c.GSM != "":
			band := calibrate.Bands[c.GSM]
			fmt.Fprintf(cctx.Stdout, "\nfrequency correction against %s base stations (current ppm %d)\n", band.Name, src.RTLSDRPPM())
			chans, err := calibrate.ScanGSM(ctx, dev, band, c.GSMChannels, log)
			if err != nil {
				return err
			}
			if len(chans) == 0 {
				fmt.Fprintln(cctx.Stdout, "  no GSM carriers with FCCH found in this band; try another band, the channel method, or --reference-hz")
			} else {
				tw := tabwriter.NewWriter(cctx.Stdout, 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "  ARFCN\tCARRIER MHz\tPOWER dB\tFCCH BURSTS\tOFFSET Hz\tPPM DELTA")
				deltas := make([]float64, 0, len(chans))
				for _, g := range chans {
					fmt.Fprintf(tw, "  %d\t%.1f\t%.1f\t%d\t%+.0f\t%+.2f\n", g.ARFCN, g.CarrierHz/1e6, g.PowerDB, g.Bursts, g.OffsetHz, g.PPMDelta)
					deltas = append(deltas, g.PPMDelta)
				}
				tw.Flush()
				sort.Float64s(deltas)
				delta := deltas[len(deltas)/2]
				v := src.RTLSDRPPM() + int(math.Round(delta))
				newPPM = &v
				fmt.Fprintf(cctx.Stdout, "  median ppm delta %+.2f, recommended ppm: %d\n", delta, v)
			}
		default:
			fmt.Fprintf(cctx.Stdout, "\nfrequency correction (%s): up to %d passes of %d transmissions or %s", c.Mode, preset.PPM.Passes, preset.PPM.Bursts, preset.PPM.MaxPassTime)
			if c.ReferenceHz != 0 {
				fmt.Fprintf(cctx.Stdout, " on the reference carrier at %d Hz", c.ReferenceHz)
			} else {
				fmt.Fprint(cctx.Stdout, " on the configured channels")
			}
			fmt.Fprintf(cctx.Stdout, " (current ppm %d)\n", src.RTLSDRPPM())
			res, ppm, err := calibrate.MeasureOffsetIterative(ctx, *src, cfg.Channels, dev, src.RTLSDRPPM(), c.ReferenceHz, preset.PPM, log)
			if err != nil {
				return err
			}
			if res != nil {
				tw := tabwriter.NewWriter(cctx.Stdout, 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "  BURST\tCHANNEL\tAT\tBLOCKS\tOFFSET Hz\tSNR dB")
				for i, b := range res.Bursts {
					fmt.Fprintf(tw, "  %d\t%s\t%s\t%d\t%+.0f\t%.1f\n", i+1, b.Channel, b.Start.Round(time.Second), b.Blocks, b.OffsetHz, b.SNRdB)
				}
				tw.Flush()
			}
			switch {
			case res == nil || len(res.Bursts) == 0:
				fmt.Fprintln(cctx.Stdout, "  no transmissions seen in the last pass; extend --duration, use --reference-hz or --gsm")
			default:
				conf := "ok"
				if len(res.Bursts) < 3 {
					conf = "low confidence, few bursts"
				} else if math.Abs(res.MedianOffsetHz) > calibrate.MaxTrustedOffsetHz {
					conf = "residual still large, run again"
				}
				fmt.Fprintf(cctx.Stdout, "  last pass: %d bursts, median offset %+.0f Hz (spread ±%.0f Hz); recommended ppm: %d (%s)\n", len(res.Bursts), res.MedianOffsetHz, res.SpreadHz, ppm, conf)
				newPPM = &ppm
			}
		}
	}
	if c.All || c.Gain {
		gains := dev.Gains()
		if len(gains) == 0 {
			fmt.Fprintln(cctx.Stdout, "\ngain: the device reports no manual gain steps; keep auto")
		} else {
			fmt.Fprintf(cctx.Stdout, "\ngain (%s): noise floor over %d steps, then checking with transmissions\n", c.Mode, len(gains))
			res, err := calibrate.CalibrateGain(ctx, *src, cfg.Channels, dev, gains, preset.Gain, log)
			if res != nil {
				printGain(cctx.Stdout, res)
			}
			if err != nil {
				return err
			}
			if res.Chosen >= 0 {
				g := config.Gain{TenthDB: res.Steps[res.Chosen].TenthDB}
				newGain = &g
				state := "verified with transmissions"
				if !res.Verified {
					state = "not verified with transmissions"
				}
				fmt.Fprintf(cctx.Stdout, "  recommended gain: %s dB (%s; %s)\n", g, state, res.Reason)
			} else {
				fmt.Fprintf(cctx.Stdout, "  no gain recommended: %s\n", res.Reason)
			}
		}
	}

	fmt.Fprintln(cctx.Stdout, "\nconfiguration:")
	fmt.Fprintf(cctx.Stdout, "  sources[%s].rtlsdr:\n", src.Name)
	if newPPM != nil {
		fmt.Fprintf(cctx.Stdout, "    ppm: %d\n", *newPPM)
	}
	if newGain != nil {
		fmt.Fprintf(cctx.Stdout, "    gain: %s\n", newGain)
	}
	if !c.Apply || (newPPM == nil && newGain == nil) {
		if !c.Apply {
			fmt.Fprintln(cctx.Stdout, "  (run with --apply to write these values)")
		}
		return nil
	}
	if newPPM != nil {
		if err := config.SetSourceRTLSDR(root.Config, src.Name, "ppm", *newPPM); err != nil {
			return err
		}
	}
	if newGain != nil {
		if err := config.SetSourceRTLSDR(root.Config, src.Name, "gain", newGain.String()); err != nil {
			return err
		}
	}
	fmt.Fprintf(cctx.Stdout, "  written to %s\n", root.Config)
	return nil
}

// preset returns the settings of the selected mode with the flags that
// were given in place of the mode's values.
func (c CalibrateCmd) preset() (calibrate.Preset, error) {
	p, err := calibrate.Mode(c.Mode).Preset()
	if err != nil {
		return p, err
	}
	if c.PPMBursts < 0 || c.Duration < 0 || c.Passes < 0 || c.NoiseTime < 0 || c.StepBursts < 0 || c.MaxStepTime < 0 {
		return p, errors.New("counts and times of the calibration must not be negative")
	}
	override(&p.PPM.Bursts, c.PPMBursts)
	override(&p.PPM.MaxPassTime, c.Duration)
	override(&p.PPM.Passes, c.Passes)
	override(&p.Gain.NoiseTime, c.NoiseTime)
	override(&p.Gain.StepBursts, c.StepBursts)
	override(&p.Gain.MaxStepTime, c.MaxStepTime)
	p.Gain.MaxLossDB, p.Gain.SNRToleranceDB, p.Gain.MaxClipping = c.MaxLoss, c.SNRTolerance, c.MaxClipping
	return p, nil
}

// override sets *dst to v unless v is the zero value, which stands for
// "not given".
func override[T comparable](dst *T, v T) {
	var zero T
	if v != zero {
		*dst = v
	}
}

// printGain lists every gain step that was measured, marking the noise
// floor candidate and the chosen step.
func printGain(w io.Writer, res *calibrate.GainResult) {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "  GAIN dB\tNOISE dBFS\tRISE dB\tLOSS dB\tIDLE CLIP\tBURSTS\tSNR dB\tBURST CLIP\t")
	for i := range res.Steps {
		s := &res.Steps[i]
		if !s.Measured() {
			continue
		}
		mark := ""
		switch {
		case i == res.Chosen && i == res.Candidate:
			mark = "<- candidate, chosen"
		case i == res.Chosen:
			mark = "<- chosen"
		case i == res.Candidate:
			mark = "<- candidate"
		}
		rise, loss := "-", "-"
		if r := res.RiseDB(i); !math.IsNaN(r) {
			rise = fmt.Sprintf("%.1f", r)
			if l := calibrate.LossDB(r); !math.IsInf(l, 0) {
				loss = fmt.Sprintf("%.1f", l)
			}
		}
		fmt.Fprintf(tw, "  %.1f\t%s\t%s\t%s\t%.4f\t%d\t%s\t%.4f\t%s\n", float64(s.TenthDB)/10, num(s.NoiseDBFS()), rise, loss,
			s.IdleClipping(), len(s.Bursts), num(s.SNRdB()), s.BurstClipping(), mark)
	}
	tw.Flush()
}

// num formats v with one decimal, or "-" for NaN.
func num(v float64) string {
	if math.IsNaN(v) {
		return "-"
	}
	return fmt.Sprintf("%.1f", v)
}
