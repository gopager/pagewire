# Changelog

## [1.0.0](https://github.com/gopager/pagewire/compare/v0.3.0...v1.0.0) (2026-12-09)


### ⚠ BREAKING CHANGES

* **calibrate:** calibrate drops --step-time. --duration is now the longest time of a ppm pass, which ends earlier once --ppm-bursts transmissions are seen.

### Features

* **calibrate:** find the gain from the noise floor; fast, normal and precise modes ([871222d](https://github.com/gopager/pagewire/commit/871222d83d343d8047103029e1cf5f9667b723a7))


### Bug Fixes

* **calibrate:** count idle clipping only in blocks without signal ([912de95](https://github.com/gopager/pagewire/commit/912de95dffe6e7a3896fee013f04f7483cd60416))
* **config:** check only the receiving side for calibrate and record ([24a8fc8](https://github.com/gopager/pagewire/commit/24a8fc8b7b0e1d0d7c282eeee3cf698c9c5482c9))

## [0.3.0](https://github.com/gopager/pagewire/compare/v0.2.0...v0.3.0) (2026-12-08)


### Features

* **dashboard:** choose each panel's view by the question it answers ([6d89ad4](https://github.com/gopager/pagewire/commit/6d89ad4aefdb0fa7d52303326f1e589cfd5cf67b))
* **metrics:** per-transmission power and offset, idle power; dashboard without sampled gauges ([40e7238](https://github.com/gopager/pagewire/commit/40e72389f91cf2c09cb468bd5a27ad9bfa8fce9b))
* **metrics:** per-transmission power and offset, idle power; dashboard without sampled gauges ([d1ec437](https://github.com/gopager/pagewire/commit/d1ec4372a97cfb94a961ee7a171cdee81bd356a7))

## [0.2.0](https://github.com/gopager/pagewire/compare/v0.1.0...v0.2.0) (2026-12-08)


### Features

* **metrics:** per-transmission SNR, duty cycle and counter-based load/clipping ([#4](https://github.com/gopager/pagewire/issues/4)) ([729fd11](https://github.com/gopager/pagewire/commit/729fd117b4c070f3d466a773fbe126a2ebab4280))


### Bug Fixes

* **dsp:** the noise floor now averages an idle block only once the next ([729fd11](https://github.com/gopager/pagewire/commit/729fd117b4c070f3d466a773fbe126a2ebab4280))
* **pocsag:** count BCH errors only for codewords decoded in sync ([#3](https://github.com/gopager/pagewire/issues/3)) ([83f0787](https://github.com/gopager/pagewire/commit/83f078753ac27f18da8dbf5bec9ff7a738097894))

## 0.1.0 (2026-11-18)


### Features

* pagewire, a radio-to-network gateway for pager protocols ([2670c31](https://github.com/gopager/pagewire/commit/2670c31b25a23aa73ac41f82dc5754c51b88ee8e))
