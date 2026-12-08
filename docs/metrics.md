# Metrics and health

Prometheus metrics are served on `observability.listen` at `/metrics`;
`/healthz` answers while the process runs and `/readyz` once the sources
stream. Labels are limited to `source`, `channel`, `protocol`, `kind`,
`target`, `outcome` and `event`.

| metric | type | meaning |
|---|---|---|
| `pagewire_build_info{version,commit,instance}` | gauge | build information |
| `pagewire_source_info{source,driver,tuner,serial,usb,center_hz,sample_rate}` | gauge | static source description |
| `pagewire_source_up{source}` | gauge | 1 while the source streams, 0 while it is reopened |
| `pagewire_source_restarts_total{source}` | counter | reopens after a failure (USB disconnect, stall) |
| `pagewire_iq_blocks_total{source}` | counter | IQ blocks received |
| `pagewire_iq_dropped_blocks_total{source}` | counter | blocks dropped because processing fell behind |
| `pagewire_iq_clipping_ratio{source}` | gauge | share of ADC samples at full scale in the last block |
| `pagewire_iq_samples_total{source}` | counter | ADC values received (two per IQ sample) |
| `pagewire_iq_clipped_samples_total{source}` | counter | ADC values at full scale; clipping ratio = rate of this / rate of `pagewire_iq_samples_total` |
| `pagewire_pipeline_load_ratio{source}` | gauge | processing time of the last block over its real-time duration |
| `pagewire_pipeline_busy_seconds_total{source}` | counter | processing time; its rate is the mean load |
| `pagewire_channel_rssi_dbfs{channel}` | gauge | channel power of the last block |
| `pagewire_channel_noise_dbfs{channel}` | gauge | current noise floor estimate (learnt while idle) |
| `pagewire_channel_snr_db{channel}` | gauge | power above the floor in the last block |
| `pagewire_channel_signal_snr_db{channel}` | histogram | mean SNR of each transmission (squelch open to close) |
| `pagewire_channel_signal_power_dbfs{channel}` | histogram | mean power of each transmission |
| `pagewire_channel_signal_offset_hz{channel}` | histogram | mean carrier offset of each transmission |
| `pagewire_channel_idle_power_dbfs{channel}` | histogram | power of every block while the squelch is closed; mean = noise floor, upper quantiles = interference below the squelch |
| `pagewire_channel_gate_open{channel}` | gauge | 1 while the squelch is open (last block) |
| `pagewire_channel_active_seconds_total{channel}` | counter | time the squelch was open; its rate is the duty cycle |
| `pagewire_channel_freq_offset_hz{channel}` | gauge | carrier offset of the last signal block |
| `pagewire_decoder_messages_total{channel,protocol,kind}` | counter | decoded messages |
| `pagewire_decoder_events_total{channel,protocol,event}` | counter | sync_acquired, sync_lost, bits_corrected, uncorrectable, invalid_frame |
| `pagewire_queue_depth{target}` | gauge | messages waiting |
| `pagewire_queue_dead_letters{target}` | gauge | messages that exhausted their attempts |
| `pagewire_queue_dropped_total{target}` | counter | discarded because the bound was exceeded |
| `pagewire_sink_deliveries_total{target,outcome}` | counter | delivered, duplicate, filtered, skipped, rejected, error, dead |
| `pagewire_sink_latency_seconds{target}` | histogram | delivery attempt duration |
| `pagewire_sink_healthy{target}` | gauge | 1 while the last attempt succeeded |

### POCSAG error events

`bits_corrected` and `uncorrectable` count only codewords decoded while the
decoder is in sync; the BCH attempts of the sync search on noise are left
out. Every sync phase still ends with two uncorrectable words (that is how
the decoder notices the end of a transmission), and noise words that happen
to be correctable before that add a few bits. A clean channel therefore
shows about `2 × sync_lost` uncorrectable words; words where a page broke
are the excess: `uncorrectable - 2 × sync_lost`.

### Gauges versus counters

The channel and source gauges (`rssi`, `noise`, `snr`, `gate_open`,
`freq_offset`, `clipping_ratio`, `load_ratio`) hold the value of the last
block. A channel processes 15 to 60 blocks per second, so a scrape samples
one block out of hundreds: on a mostly idle channel the RSSI equals the
noise floor and the SNR reads about 0 dB, and transmissions lasting a second
fall between scrapes. They remain for compatibility and quick checks. For
anything over time use the counters and histograms, which include every
block and every transmission: means are `rate(…_sum) / rate(…_count)`.

## Grafana dashboard

`deploy/grafana/pagewire.json` visualises all metrics above plus the
Go/process collectors (CPU, RSS, goroutines). Import it via
Dashboards > New > Import, or provision it from a file.

Every release carries it as the asset `pagewire-grafana-dashboard.json`
(listed in `SHA256SUMS`), so the dashboard can be fetched in the version
matching the deployed binaries:

    https://github.com/gopager/pagewire/releases/download/vX.Y.Z/pagewire-grafana-dashboard.json
    https://github.com/gopager/pagewire/releases/latest/download/pagewire-grafana-dashboard.json

- Layout: the top rows show the essentials; the two collapsed "Details" rows hold the
  remaining metrics.
- Filters: host, instance (Prometheus `instance` label = scrape target
  `host:port`), source, channel and target. All allow multi-selection.
- The Prometheus data source is a hidden variable (`datasource`), so it is
  not shown in the filter bar. Change it under Dashboard settings >
  Variables.
- The gateway name from `instance:` in the config is exported as
  `exported_instance` unless Prometheus scrapes with `honor_labels: true`.
