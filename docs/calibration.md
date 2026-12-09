# Calibration

RTL-SDR dongles have a cheap crystal; the error is a few to a few dozen ppm
and drifts with temperature. At 150 MHz one ppm is 150 Hz. The channel
filter is ±8 kHz wide and the decoders tolerate a few hundred Hz, so the
correction only has to be good to about one ppm.

    pagewire calibrate [--source NAME] [--ppm] [--gain] [--mode MODE] [--apply]

Without `--ppm` or `--gain` both are measured, ppm first: the gain is then
measured with the corrected frequency. Only the source and its channels
have to be configured; targets may still be incomplete.

## Modes

`--mode` trades time for confidence. The flags in the table override single
settings of the mode; `--max-loss`, `--snr-tolerance` and `--max-clipping`
define a good result and are the same in every mode.

| | `fast` | `normal` (default) | `precise` |
|---|---|---|---|
| ppm pass ends after (`--ppm-bursts`) | 3 transmissions | 8 | 20 |
| … or at the latest (`--duration`) | 1 min | 3 min | 10 min |
| ppm passes at most (`--passes`) | 2 | 3 | 3 |
| noise floor | bisection | bisection | every step |
| idle time per step (`--noise-time`) | 1 s | 1.5 s | 3 s |
| gain check | clipping only | plateau | plateau, then down to its edge |
| transmissions per step (`--step-bursts`) | 1 | 3 | 5 |
| wait for one transmission (`--max-step-time`) | 1 min | 3 min | 5 min |

How long a run takes depends mostly on the traffic. For the gain, `fast`
needs about eight short noise measurements and one transmission, but does
not compare SNRs and so relies on the noise model; `normal` needs a few
transmissions at two steps; `precise` also measures every step from the
candidate down to the plateau's edge and takes correspondingly longer.

## Frequency correction (ppm)

Three references are available; the first works everywhere:

1. **The configured channels** (default). Every transmission the gateway
   hears is measured: the mean discriminator output while the signal is
   present is the carrier offset. The median over all bursts of a pass gives
   the correction; the correction is applied and the pass repeated (up to
   `--passes`) until the residual is under 1 kHz, because a larger offset
   lets the channel filter edge bias the estimate. Needs traffic on the
   channel; a pass ends after `--ppm-bursts` transmissions or after
   `--duration`, whichever comes first.
2. **A reference carrier** (`--reference-hz`): any unmodulated carrier of
   known frequency in reach, measured the same way; each pass listens for
   the whole `--duration`.
3. **GSM base stations** (`--gsm gsm850|gsm900|egsm900|dcs1800|pcs1900`),
   the classic kalibrate-rtl method: the FCCH burst is a pure tone exactly
   67.7083 kHz above the carrier, and base stations are accurate to
   0.05 ppm. The band is scanned for the strongest carriers and their FCCH
   bursts are measured. Whether 2G is still on air depends on the country;
   PCS 1900 lies above the range of the R820T tuner.

Sign convention: a positive ppm raises the frequency
the dongle receives at, so a carrier seen below its nominal frequency needs
a larger ppm.

## Gain

The goal is a gain at which the receiver's own noise no longer limits
reception and nothing clips, with as much headroom as possible: the lowest
gain on the SNR plateau. The calibration gets there mostly from the noise
floor, which needs no traffic, and uses transmissions only to confirm.

**Why the noise floor tells.** Noise from behind the adjustable gain (the
ADC and later stages) does not change with the gain; it forms the flat
bottom of the noise-floor curve at low gain. Noise from in front of it
(antenna, first amplifier) rises with the gain. More gain only improves the
SNR while the noise behind the gain still contributes. When the floor has
risen by *R* dB above its flat bottom, that noise costs at most

    L = 10·log10(1 + 1 / (10^(R/10) − 1))   dB of SNR

(the relation is symmetric: *L* of a loss gives the rise it needs). With
`--max-loss 1` (default) the floor has to rise about 6.9 dB. On real
receivers the loss tends to be smaller than this bound, so the choice errs
towards a little more gain.

**Steps.**

1. *Noise floor.* The lowest three steps give the flat bottom; then a
   bisection over the remaining steps finds the lowest one that has risen
   enough. Floor and clipping only grow with the gain, so about eight
   measurements of `--noise-time` idle time each suffice instead of all
   steps. `precise` measures every step instead and takes the lowest one
   from which on every step has risen enough, so a single stray reading
   cannot move the result. Only blocks without a transmission count, after a
   short settling time. Transmissions that arrive meanwhile are kept and
   count in step 2, with their SNR taken against the floor of their own
   step.
2. *Verification.* The candidate is compared with a step 6 to 12 dB above
   it (preferably one that already has transmissions), each with
   `--step-bursts` transmissions, measured in turn. If the candidate's SNR
   is within `--snr-tolerance` (default 1 dB) of the higher step, it is on
   the plateau. Otherwise the verdict is confirmed with at least eight
   transmissions per step (twice `--step-bursts` if that is more) and the
   gain raised a step. If transmissions already seen lower down are just
   as good, the lowest of those steps wins: measurements beat the model.
   `precise` then measures the steps below one by one, down to the lowest
   one still on the plateau; it stops after two steps in a row below it.
   `fast` skips the comparison and only makes sure `--step-bursts`
   transmissions do not clip at the candidate; its result is reported as
   not verified.
3. *Clipping* bounds everything: a step whose ADC clips while idle, or at
   which a single transmission clips (`--max-clipping`), excludes itself
   and every higher step for the rest of the run, in every phase.

Edge cases: if the floor already rises at the lowest gains, received noise
dominates there and the lowest gain is chosen; if it never rises enough,
the receiver is limited by its own noise up to the highest gain without
clipping, which is chosen. Without any transmission within
`--max-step-time` the noise-floor candidate is reported as
not verified. The table lists every step measured with its floor, rise,
loss, clipping and transmissions.

These rules follow from how noise adds up in a receiver chain, not from one
tuner; they were checked against measurements with the R820T and simulated
for other gain tables and curve shapes. `auto` (tuner AGC) remains the
default and is fine for most installations.

## Applying

`--apply` writes `ppm` and `gain` under the source's `rtlsdr` block of the
configuration file, keeping comments. The carrier offset is also tracked at
run time (`pagewire_channel_freq_offset_hz`); a drift of more than about 500 Hz
is a hint to calibrate again.
