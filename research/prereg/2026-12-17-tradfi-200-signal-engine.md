# Binance TradFi 200-Signal Hierarchical Engine Specification and Pre-Registration

- Status: `DRAFT_PREREG_UNFROZEN` (ready to freeze with `chmod 444` and SHA-256 ledger entry before first `RunStarted`).
- Date: `2026-12-17`.
- Target repository: `parangsae` (`crates/core`, `crates/signals`, `crates/regime`, `crates/strategies`, `crates/backtest`).
- Holdout status: Locked TradFi Holdout (`>= 2026-11-01T00:00:00Z`) and Locked Crypto Holdout (`>= 2025-10-01T00:00:00Z`) were never read (`holdout_files = 0`).
- Prior Dev diagnostics referenced (read-only): `docs/data/tokenized-stock-strategy-arena.md`, `docs/data/new-strategy-exploration.md`, `research/strategy-queue-v2.md`, `research/sweep-runner-inputs-v2.md`.

## 0. Goal and Reframing (`reframe` + `principle-attack-the-premise`)

**Goal.** Build a pure-Rust, zero-unsafe, strictly causal, fixed-point-aggregated **200-generator Binance TradFi signal engine** that collapses 184 directional alpha generators across **7 orthogonal families** plus **16 non-voting `RuleFilter` interlocks** into a single conflict-damped, deadband-stabilized position target, and evaluate it honestly within `parangsae`'s `trials.jsonl` budget (`N_global <= 202`) without touching locked Holdout.

### Problem Disambiguation (`reframe`)

"Build 200 trading signals" can name two structurally opposite problems:

1. **Multiple-Testing Grid Search** (sign: optimizing weights or selecting the top-K of 200 generators in-sample). This blows up `N_global`, pushes the Deflated Sharpe Ratio hurdle past achievable levels, and causes out-of-sample collapse.
2. **Hierarchical Signal Taxonomy with Effective-Rank Collapse** (sign: a fixed, pre-registered 200-feature bank collapsed by equal-cluster intra-family averaging into 7 orthogonal risk-premia families, gated by 16 non-voting safety interlocks, tested as `<= 3` fixed structural configs).

This specification builds **Problem 2**.

### Expert Vocabulary and Cross-Field Anchors

| Term | Plain Meaning | Part of System Named | Literature / Reference |
| --- | --- | --- | --- |
| **Effective Rank ($r_{\text{eff}}$)** | Exponential Shannon entropy of eigenvalue shares, $\exp(-\sum p_i \ln p_i)$, measuring true independent degrees of freedom. | Audit proving 184 correlated generators collapse cleanly into 7 orthogonal family factors. | Roy & Vetterli (2007), *The Effective Rank*. |
| **Intra-Cluster Deduplication** | Averaging collinear sub-signals within each economic cluster before cross-cluster combination so lookback density cannot hijack portfolio weight. | Stage 1 aggregation (`184 -> 7` via equal sub-cluster averaging + family cap). | López de Prado (2016), *Hierarchical Risk Parity*. |
| **Deflated Sharpe Ratio (DSR) & PBO (CSCV)** | Multiple-testing adjusted Sharpe probability and Probability of Backtest Overfitting across symmetric block splits. | `trials.jsonl` budget (`N_gate = max(202, N_ledger)`) and `S = 16` CSCV evaluation. | Bailey & López de Prado (2014); Bailey et al. (2017). |
| **Combinatorial Purged Cross-Validation (CPCV)** | All $\binom{N}{k}$ contiguous test-block paths with boundary label purging and post-test embargoing. | Yahoo multi-year RTH pre-validation (`N = 6, k = 2` -> 15 OOS paths). | López de Prado (2018), *AFML* Ch. 12. |
| **Fixed-Width Fractional Differentiation (FFD)** | Minimal fractional differencing order $d \in [0.3, 0.5]$ restoring stationarity while retaining price-level memory. | Family 0D (`KernelKind::FfdSlope`, `K = 16` const weights). | López de Prado (2018), *AFML* Ch. 5. |
| **Intrinsic Time / Directional Changes (DC)** | Event clock triggered when price moves by threshold $\theta$ from its local extremum, replacing physical wall-clock bars. | Family 5C (`KernelKind::DirectionalChangeEvent`). | Guillaume et al. (1997); Tsang (2017). |
| **Range Volatility Estimators (Parkinson / Garman-Klass)** | OHLC range-based variance estimators with 5.2x to 7.4x higher statistical efficiency than close-to-close returns. | `FeatureSlab` volatility block and Family 1 / `parangsae-regime`. | Parkinson (1980); Garman & Klass (1980). |
| **Kaufman Efficiency Ratio (ER)** | Ratio of net price displacement to total path length, separating directional trends from choppy mean-reversion regimes. | Family 1B trend continuation and Family 6 hard regime gate (`ER < er_max`). | Kaufman (1995), *Smarter Trading*. |
| **Schmitt-Trigger Hysteresis Deadband** | Separate entry (`0.20`) and exit (`0.10`) thresholds plus minimum resize delta (`0.15`) suppressing chattering around zero. | Stage 4 fixed-point state machine in `parangsae-strategies`. | Control Theory (relay hysteresis / anti-chattering). |
| **Non-Voting Safety Interlock** | Predicate layer emitting `Pass / Dampen / Veto` that can only shrink or zero actuator output and never command direction. | Family 7 `RuleFilter` (`SignalId(184)..SignalId(199)`). | Safety-Critical Control Systems / Avionics interlocks. |

Neighboring fields that carry over:
- **Control Theory (Schmitt triggers, safety interlocks):** Carries over directly to Stage 2 (`RuleFilter` veto dominance) and Stage 4 (hysteresis anti-chattering). Breaks down where market dynamics are non-stationary and adversarial rather than fixed physical plants.
- **Sensor Fusion (multi-rate Kalman/consensus weighting):** Carries over to handling asynchronous feeds (4h vs 8h funding, missing Yahoo funding via explicit `Abstain`, agreement-ratio consensus `|N|/G`). Breaks down if abstaining sensors are mistakenly treated as `0.0` directional votes rather than excluded from denominators.

### Premises Attacked and Replaced (`principle-attack-the-premise`)

1. **Rejected Premise A (Attempt 1 BTC failures & naive 200-signal voting):** *"Combining 200 raw indicators by equal vote adds diversification."*
   - **Observed falsification:** Attempt 1 trend/breakout families lost their gross edge to `120x-165x` annual turnover fees (`strategy-queue-v2.md` §0). 30 correlated momentum lookbacks have effective rank ~2 to 4 and overwhelm funding or microstructure votes by 10:1 while triggering constant chattering.
   - **Structural fix:** Sub-cluster deduplication into 7 capped families, conflict floor (`agreement_bps < 3_000 -> Flat(SignalConflict)`), and one single Schmitt-trigger deadband (`entry 0.20 / exit 0.10 / delta 0.15`) at the strategy boundary.
2. **Rejected Premise B (Binance `TRADIFI_PERPETUAL` = 24/7 Crypto Perp):** *"Standard 24/7 UTC-clock crypto signals (`last_f <= 0`, hardcoded `20:00Z`, 8h-only funding, equal-weight equity rank) transfer directly to Binance TradFi."*
   - **Observed falsification (`tokenized-stock-strategy-arena.md`, `new-strategy-exploration.md`):**
     - `47.5%-71.4%` of single-stock funding settlements are `0.00%` plateaus; `last_f <= 0` caused 56 churn entries (`-1.05%` vs `+1.12%` fixed).
     - `NVDAUSDT`, `GOOGLUSDT`, `MUUSDT`, `QQQUSDT` emitted `interval=1` `SpecialDividend` rows 1 second past the hour; commodities settle every `4h`, equities every `8h`.
     - Weekend TradFi oracle closure drove `-312.5 bps` `XAU - PAXG` basis shocks; US DST ends `2026-11-01`, shifting `16:00 EDT` from `20:00Z` to `21:00Z`.
     - Four crypto-proxy stocks (`COIN`, `CRCL`, `HOOD`, `MSTR`) generated `109.3%` of `TS-XSEC-REV` Dev return while the other 15 equities lost `-1.39%`.
   - **Structural fix:** Active-only non-zero funding z-scores, typed `FundingCadence` (`Hours1SpecialDividend | Hours4 | Hours8`), integer-UTC DST-aware `TradFiSession`, weekend/reopen/basis `RuleFilter` vetoes, and a hard `25%` `CryptoProxy` sleeve cap (`SignalId(198)`).

---

## 1. Domain Model & Compile-Time Invariants (`principle-model-the-domain`)

- **`parangsae-core` (zero floats, `forbid(unsafe_code)`, `deny(clippy::float_arithmetic)`):**
  - `SignalId(pub u16)` covering `0..=199`.
  - `SignalFamily`: `RthTrendMomentum` (0), `VolatilityRegime` (1), `CrossAssetRelative` (2), `FundingBasisCarry` (3), `TradFiSessionMicro` (4), `VolumeFlowEvent` (5), `RegimeMeanReversion` (6), `RuleFilter` (7).
  - `AlphaVote`: `Vote(i64)` (guaranteed `[-100_000_000, +100_000_000]`) | `Abstain(AbstainReason)` (`Warmup`, `RegimeMismatch`, `SessionClosed`, `NoFundingFeed`, `NoOrderFlowFeed`, `NoSpotPair`, `InsufficientActiveFunding`, `SpecialDividendMasked`, `ZeroVolumeBar`, `NotApplicableAssetClass`, `InsufficientBreadth`, `InvalidFeature`).
  - `RuleOutput`: `Pass` | `Dampen { scale_bps: u16 }` (`0..=10_000`) | `Veto(VetoReason)` (`UnderlyingClosed`, `PreReopenAuction`, `GapShock`, `ExtremeVolatility`, `DispersionShock`, `SpecialDividendWindow`, `IlliquidBar`, `BasisDislocation`, `StaleFeed`, `ExcludedInstrument`).
  - **Type-Safety Barrier:** `RuleFilter` generators (`SignalId(184)..=SignalId(199)`) return `RuleOutput` exclusively. There is NO conversion from `RuleOutput` or unsigned `FeatureSlab` volatility scalars into `AlphaVote` or `Target`.
  - `SignalBundle`: Fixed-point boundary emitted by `parangsae-signals` and consumed by `parangsae-strategies`, holding `[AlphaVote; 184]`, `[RuleOutput; 16]`, and unsigned fixed-point `RegimeMetrics` for `parangsae-regime`.
  - `TradFiSession`: `RthLiquid`, `ExtendedHours`, `UnderlyingClosed`, `PreReopenAuction`, `SpecialDividendWindow`.
  - `FundingCadence`: `Hours1SpecialDividend`, `Hours4`, `Hours8`.

---

## 2. Exact 20 `KernelKind` Mathematical & Rule Primitives

All numerical kernels live in `parangsae-signals` (`FloatAllowed`), use **`libm` soft-floats exclusively** (`libm::log`, `libm::sqrt`, `libm::fabs`, `libm::tanh`, `libm::exp`), operate in **O(1)** over precomputed `FeatureSlab` fields, reject any non-finite intermediate (`NaN`/`Inf` -> `Abstain(InvalidFeature)` or `SignalError`), and quantize via `Target::from_f64` (`SCALE = 100_000_000`).

| # | `KernelKind` | Exact Mathematical / Rule Formula | Primary Families |
| --- | --- | --- | --- |
| 1 | `TsmomVolScaled` | `tanh((ret_n / (vol_ref * sqrt(n))) / scale)` over RTH-valid bars | 0A |
| 2 | `EmaDemaCross` | `tanh(((ma_fast - ma_slow) / atr_ref) / scale)` (or `ma_slope / atr_ref`) | 0B |
| 3 | `ChannelBreakout` | `clamp((2*C - hi - lo) / (hi - lo), -1, 1)` (Donchian) or `tanh((C - mid) / (k * atr_ref))` (Keltner) | 0C |
| 4 | `FfdSlope` | Fixed `K=16` const weight dot-product $x_t = \sum_{k=0}^{15} w_k \ln C_{t-k}$, $w_k = -w_{k-1}(d-k+1)/k$; `tanh(z(x_t, W) / scale)` | 0D |
| 5 | `VolRatioBreakout` | Signed vol-regime overlay: `sign(r_k) * tanh((vol_short/vol_long - 1.0)/s)` or panic fade `-sign(r_k) * max(0, (vov_z - th)/s)` | 1A, 1C |
| 6 | `EfficiencyRegimeDrift` | `sign(C_t - C_{t-n}) * clamp((ER_n - er_min)/(1 - er_min), 0, 1)` or semivariance skew `(rv_up - rv_dn)/(rv_up + rv_dn)` | 1B |
| 7 | `BetaResidualDrift` | Rolling OLS beta residual `e_n = r_i,n - beta_i * r_bench,n`; `sign_mode * tanh((e_n / sigma_e) / scale)` | 2A |
| 8 | `PairSpreadZ` | Log-ratio `s_t = ln(P_A / P_B)`; `sign_mode * tanh(z(s_t, W) / scale)` (`+` on leg A, `-` on leg B; `NotApplicableAssetClass` otherwise) | 2B |
| 9 | `CrossSectionalRank` | Cluster-demeaned rank score in `[-1, 1]` with `CryptoProxy` aggregate share capped `<= 25%`; abstains if cluster breadth `< 4` | 2C, 3B(95) |
| 10 | `FundingCarryNormalized` | Annualized regular funding `f_ann = f * (24/cadence_h) * 365` (skips `Hours1SpecialDividend`); `sign_mode * tanh(f_ann / scale)` | 3A |
| 11 | `ActiveFundingZ` | Z-score strictly over active non-zero regular rows (`rate != 0 && Regular`), requiring `n_active >= min_active`; `-tanh(z / scale)` | 3B |
| 12 | `BasisPremiumImpulse` | Basis `b = (mark - index)/index` or `(last - mark)/mark`; z-score/impulse/band `-tanh(z / scale)` gated to active session | 3C |
| 13 | `SessionOpenCloseDrift` | DST-aware `America/New_York` RTH ORB, power-hour CLV, IBS `-(2*IBS-1)`, RTH-vs-overnight spread, multi-session handoff | 4A, 4C |
| 14 | `GapMagnitudeFill` | Overnight/weekend gap `g = ln(O_rth / C_prev_rth) / atr_d`; gap-go, extreme gap-fade, intraday fill ratio, weekend perp drift fade | 4B |
| 15 | `TakerFlowImbalance` | Volume-weighted `tbr = taker_buy_quote_vol / quote_vol - 0.5` (`count > 0`); z-score, acceleration, or `z(tbr) - z(r)` divergence | 5A |
| 16 | `ObvVwapDeviation` | Session/rolling VWAP deviation `(C - vwap)/scale`, OBV slope/divergence, volume-surprise `clamp(ln(V/smaV), 0, 2)*sign(r)`, Amihud tilt | 5B |
| 17 | `DirectionalChangeEvent` | Intrinsic-time DC state machine (fixed `%` or `k*ATR` threshold $\theta$): confirmation decay, overshoot fade ($OS/\theta > 2$), DC speed, TMV asymmetry | 5C |
| 18 | `RegimeGatedMeanRev` | **Hard gate:** requires `ER_ref < er_max && session == RthLiquid` (else `Abstain(RegimeMismatch)`); RSI, Stoch %K, BB %B, close/return z-score | 6B, 6C |
| 19 | `FailedBreakoutFade` | **Hard gate:** `ER_ref < er_max && session == RthLiquid`; detects prior bar outside Donchian/Keltner/ORB channel closing back inside, or >60% rejection wick | 6A |
| 20 | `RuleGuard` | Pure deterministic predicate over `FeatureSlab` returning `RuleOutput::{Pass, Dampen { scale_bps }, Veto(VetoReason)}` ONLY | 7 |

---

## 3. Complete 200-Generator Catalog (`SignalId(0)..SignalId(199)`)

**Exact Family Sum Verification:** `30 + 24 + 26 + 28 + 24 + 28 + 24 + 16 = 200`.

### Family 0: `RthTrendMomentum` (`SignalId(0)..SignalId(29)`, 30 generators, 4 sub-clusters)

| ID | Name | Sub | `KernelKind` | Bar | Parameters | `FeatureSlab` Inputs | Gate / Abstain |
| ---: | --- | --- | --- | --- | --- | --- | --- |
| 0 | `tsmom_rth_4h` | 0A | `TsmomVolScaled` | H1 | `n=4, scale=2.0` | `ret_h1[4], gk_h1[20]` | RTH/active, warmup |
| 1 | `tsmom_rth_1d` | 0A | `TsmomVolScaled` | H1 | `n=7, scale=2.0` | `ret_h1[7], gk_h1[20]` | RTH/active, warmup |
| 2 | `tsmom_rth_3d` | 0A | `TsmomVolScaled` | H1 | `n=21, scale=2.0` | `ret_h1[21], gk_h1[20]` | RTH/active, warmup |
| 3 | `tsmom_rth_5d` | 0A | `TsmomVolScaled` | D1 | `n=5, scale=2.0` | `ret_d1[5], gk_d1[20]` | warmup |
| 4 | `tsmom_rth_10d` | 0A | `TsmomVolScaled` | D1 | `n=10, scale=2.0` | `ret_d1[10], gk_d1[20]` | warmup |
| 5 | `tsmom_rth_20d` | 0A | `TsmomVolScaled` | D1 | `n=20, scale=2.0` | `ret_d1[20], gk_d1[20]` | warmup |
| 6 | `tsmom_rth_60d` | 0A | `TsmomVolScaled` | D1 | `n=60, scale=2.0` | `ret_d1[60], gk_d1[60]` | warmup |
| 7 | `tsmom_rth_120d` | 0A | `TsmomVolScaled` | D1 | `n=120, scale=2.0` | `ret_d1[120], gk_d1[60]` | warmup |
| 8 | `ema_cross_5_20_d1` | 0B | `EmaDemaCross` | D1 | `f=5, s=20, sc=1.5` | `ema[5,20], atr[14]` | warmup |
| 9 | `ema_cross_10_40_d1` | 0B | `EmaDemaCross` | D1 | `f=10, s=40, sc=1.5` | `ema[10,40], atr[14]` | warmup |
| 10 | `ema_cross_20_60_d1` | 0B | `EmaDemaCross` | D1 | `f=20, s=60, sc=1.5` | `ema[20,60], atr[20]` | warmup |
| 11 | `ema_cross_50_120_d1` | 0B | `EmaDemaCross` | D1 | `f=50, s=120, sc=2.0` | `ema[50,120], atr[20]` | warmup |
| 12 | `dema_cross_8_21_h1` | 0B | `EmaDemaCross` | H1 | `f=8, s=21, sc=1.5` | `dema_h1[8,21], atr_h1[14]` | RTH/active |
| 13 | `dema_cross_12_36_h4` | 0B | `EmaDemaCross` | H4 | `f=12, s=36, sc=1.5` | `dema_h4[12,36], atr_h4[14]` | active |
| 14 | `dema_cross_10_30_d1` | 0B | `EmaDemaCross` | D1 | `f=10, s=30, sc=1.5` | `dema[10,30], atr[14]` | warmup |
| 15 | `ema_slope_20_d1` | 0B | `EmaDemaCross` | D1 | `p=20, lag=5, sc=1.0` | `ema_20_slope_5, atr[14]` | warmup |
| 16 | `donchian_10_d1` | 0C | `ChannelBreakout` | D1 | `n=10, mode=Pos` | `close, don_hi[10], don_lo[10]` | `hi > lo` |
| 17 | `donchian_20_d1` | 0C | `ChannelBreakout` | D1 | `n=20, mode=Pos` | `close, don_hi[20], don_lo[20]` | `hi > lo` |
| 18 | `donchian_55_d1` | 0C | `ChannelBreakout` | D1 | `n=55, mode=Pos` | `close, don_hi[55], don_lo[55]` | `hi > lo` |
| 19 | `donchian_21_h1` | 0C | `ChannelBreakout` | H1 | `n=21, mode=Pos` | `close, don_h1_hi[21], lo[21]` | RTH/active |
| 20 | `keltner_20_15_d1` | 0C | `ChannelBreakout` | D1 | `ema=20, k=1.5` | `close, ema[20], atr[14]` | warmup |
| 21 | `keltner_20_25_d1` | 0C | `ChannelBreakout` | D1 | `ema=20, k=2.5` | `close, ema[20], atr[14]` | warmup |
| 22 | `keltner_14_20_h4` | 0C | `ChannelBreakout` | H4 | `ema=14, k=2.0` | `close, ema_h4[14], atr_h4[14]` | active |
| 23 | `donchian_asym_20_10_d1` | 0C | `ChannelBreakout` | D1 | `entry=20, exit=10` | `close, don_hi[20,10], lo[20,10]` | `hi > lo` |
| 24 | `ffd_d03_z20_d1` | 0D | `FfdSlope` | D1 | `d=0.3, K=16, W=20` | `ffd_z_20[0.3]` | warmup(36) |
| 25 | `ffd_d04_z20_d1` | 0D | `FfdSlope` | D1 | `d=0.4, K=16, W=20` | `ffd_z_20[0.4]` | warmup(36) |
| 26 | `ffd_d05_z20_d1` | 0D | `FfdSlope` | D1 | `d=0.5, K=16, W=20` | `ffd_z_20[0.5]` | warmup(36) |
| 27 | `ffd_d04_z60_d1` | 0D | `FfdSlope` | D1 | `d=0.4, K=16, W=60` | `ffd_z_60_d04` | warmup(76) |
| 28 | `ffd_d04_slope5_d1` | 0D | `FfdSlope` | D1 | `d=0.4, lag=5` | `ffd_slope5_d04` | warmup(36) |
| 29 | `ffd_d04_z21_h1` | 0D | `FfdSlope` | H1 | `d=0.4, K=16, W=21` | `ffd_h1_z21_d04` | RTH/active |

### Family 1: `VolatilityRegime` (`SignalId(30)..SignalId(53)`, 24 generators, 3 sub-clusters)

| ID | Name | Sub | `KernelKind` | Bar | Parameters | `FeatureSlab` Inputs | Gate / Abstain |
| ---: | --- | --- | --- | --- | --- | --- | --- |
| 30 | `parkinson_ratio_5_20_exp` | 1A | `VolRatioBreakout` | D1 | `s=5, l=20, sc=0.5` | `pk[5,20], ret_d1[5]` | `pk[20] > 0` |
| 31 | `parkinson_ratio_10_60_exp` | 1A | `VolRatioBreakout` | D1 | `s=10, l=60, sc=0.5` | `pk[10,60], ret_d1[10]` | `pk[60] > 0` |
| 32 | `gk_ratio_5_20_exp` | 1A | `VolRatioBreakout` | D1 | `s=5, l=20, sc=0.5` | `gk[5,20], ret_d1[5]` | `gk[20] > 0` |
| 33 | `gk_ratio_10_60_exp` | 1A | `VolRatioBreakout` | D1 | `s=10, l=60, sc=0.5` | `gk[10,60], ret_d1[10]` | `gk[60] > 0` |
| 34 | `atr_ratio_5_20_exp` | 1A | `VolRatioBreakout` | D1 | `s=5, l=20, sc=0.5` | `atr[5,20], ret_d1[5]` | `atr[20] > 0` |
| 35 | `atr_ratio_14_60_exp` | 1A | `VolRatioBreakout` | D1 | `s=14, l=60, sc=0.5` | `atr[14,60], ret_d1[10]` | `atr[60] > 0` |
| 36 | `squeeze_release_bb_kc_d1` | 1A | `VolRatioBreakout` | D1 | `n=20, bb=2.0, kc=1.5` | `std_c[20], atr[20], close, ema[20]` | warmup |
| 37 | `squeeze_release_h4` | 1A | `VolRatioBreakout` | H4 | `s=6, l=42` | `atr_h4[6,42], ret_h4[6]` | active |
| 38 | `er_trend_7_h1` | 1B | `EfficiencyRegimeDrift` | H1 | `n=7, er_min=0.35` | `er_h1[7], ret_h1[7]` | RTH/active |
| 39 | `er_trend_21_h1` | 1B | `EfficiencyRegimeDrift` | H1 | `n=21, er_min=0.30` | `er_h1[21], ret_h1[21]` | RTH/active |
| 40 | `er_trend_10_d1` | 1B | `EfficiencyRegimeDrift` | D1 | `n=10, er_min=0.35` | `er_d1[10], ret_d1[10]` | warmup |
| 41 | `er_trend_20_d1` | 1B | `EfficiencyRegimeDrift` | D1 | `n=20, er_min=0.30` | `er_d1[20], ret_d1[20]` | warmup |
| 42 | `er_trend_40_d1` | 1B | `EfficiencyRegimeDrift` | D1 | `n=40, er_min=0.25` | `er_d1[40], ret_d1[20]` | warmup |
| 43 | `er_accel_10_20_d1` | 1B | `EfficiencyRegimeDrift` | D1 | `s=10, l=20` | `er_d1[10,20], ret_d1[10]` | warmup |
| 44 | `semivar_skew_10_d1` | 1B | `EfficiencyRegimeDrift` | D1 | `n=10, mode=SemiVar` | `rv_up[10], rv_dn[10]` | `sum > 0` |
| 45 | `semivar_skew_20_d1` | 1B | `EfficiencyRegimeDrift` | D1 | `n=20, mode=SemiVar` | `rv_up[20], rv_dn[20]` | `sum > 0` |
| 46 | `vov_spike_fade_20_d1` | 1C | `VolRatioBreakout` | D1 | `W=20, th=1.5, sc=2.0` | `vov_z[20], ret_d1[1]` | warmup |
| 47 | `vov_spike_fade_60_d1` | 1C | `VolRatioBreakout` | D1 | `W=60, th=1.5, sc=2.0` | `vov_z[60], ret_d1[3]` | warmup |
| 48 | `pk_cc_gap_ratio_20_d1` | 1C | `VolRatioBreakout` | D1 | `n=20, mode=PkOverCc` | `pk[20], cc_vol[20], ret_d1[1]` | `cc_vol > 0` |
| 49 | `gk_cc_efficiency_20_d1` | 1C | `VolRatioBreakout` | D1 | `n=20, mode=CcOverGk` | `cc_vol[20], gk[20], ret_d1[5]` | `gk > 0` |
| 50 | `range_pct_rank_20_d1` | 1C | `VolRatioBreakout` | D1 | `W=20, hi=0.85` | `range_rank[20], open, close` | warmup |
| 51 | `range_pct_rank_60_d1` | 1C | `VolRatioBreakout` | D1 | `W=60, lo=0.15` | `range_rank[60], close, ema[10]` | warmup |
| 52 | `atr_vol_target_sign_20_d1` | 1C | `VolRatioBreakout` | D1 | `n=20, vt=0.15` | `ret_d1[20], atr[20], gk[20]` | `gk > 0` |
| 53 | `downside_vol_delever_20_d1` | 1C | `VolRatioBreakout` | D1 | `n=20, th=1.5` | `rv_dn[20], rv_up[20]` | `rv_up > 0` |

### Family 2: `CrossAssetRelative` (`SignalId(54)..SignalId(79)`, 26 generators, 3 sub-clusters)

| ID | Name | Sub | `KernelKind` | Bar | Parameters | `FeatureSlab` / `CrossAssetView` Inputs | Gate / Abstain |
| ---: | --- | --- | --- | --- | --- | --- | --- |
| 54 | `beta_resid_mom_5d_bench` | 2A | `BetaResidualDrift` | D1 | `beta_W=60, n=5, +1` | `beta_resid_bench[5]` | benchmark present |
| 55 | `beta_resid_mom_10d_bench` | 2A | `BetaResidualDrift` | D1 | `beta_W=60, n=10, +1` | `beta_resid_bench[10]` | benchmark present |
| 56 | `beta_resid_mom_20d_bench` | 2A | `BetaResidualDrift` | D1 | `beta_W=60, n=20, +1` | `beta_resid_bench[20]` | benchmark present |
| 57 | `beta_resid_mom_60d_bench` | 2A | `BetaResidualDrift` | D1 | `beta_W=120, n=60, +1` | `beta_resid_bench[60]` | benchmark present |
| 58 | `beta_resid_rev_1d_bench` | 2A | `BetaResidualDrift` | D1 | `beta_W=60, n=1, -1` | `beta_resid_bench[1]` | benchmark present |
| 59 | `beta_resid_rev_3d_bench` | 2A | `BetaResidualDrift` | D1 | `beta_W=60, n=3, -1` | `beta_resid_bench[3]` | benchmark present |
| 60 | `beta_resid_mom_20d_qqq` | 2A | `BetaResidualDrift` | D1 | `beta_W=60, n=20, +1` | `beta_resid_qqq[20]` | equity cluster only |
| 61 | `beta_resid_rev_3d_qqq` | 2A | `BetaResidualDrift` | D1 | `beta_W=60, n=3, -1` | `beta_resid_qqq[3]` | equity cluster only |
| 62 | `beta_resid_mom_21h_h1` | 2A | `BetaResidualDrift` | H1 | `beta_W=140, n=21, +1` | `beta_resid_bench_h1[21]` | RTH/active |
| 63 | `crypto_beta_hedge_resid_5d` | 2A | `BetaResidualDrift` | D1 | `beta_W=60 vs BTC, n=5, +1` | `beta_resid_btc[5]` | `CryptoProxy` only |
| 64 | `metal_ratio_xag_xau_mr20` | 2B | `PairSpreadZ` | D1 | `XAG/XAU, W=20, -1` | `pair_z[xag_xau_20]` | `XAG`/`XAU` only |
| 65 | `metal_ratio_xag_xau_mr60` | 2B | `PairSpreadZ` | D1 | `XAG/XAU, W=60, -1` | `pair_z[xag_xau_60]` | `XAG`/`XAU` only |
| 66 | `metal_ratio_xag_xau_mom20` | 2B | `PairSpreadZ` | D1 | `XAG/XAU, W=20, +1` | `pair_z[xag_xau_mom20]` | `XAG`/`XAU` only |
| 67 | `crude_spread_cl_bz_mr10` | 2B | `PairSpreadZ` | D1 | `CL/BZ, W=10, -1` | `pair_z[cl_bz_10]` | `CL`/`BZ` only |
| 68 | `crude_spread_cl_bz_mr30` | 2B | `PairSpreadZ` | D1 | `CL/BZ, W=30, -1` | `pair_z[cl_bz_30]` | `CL`/`BZ` only |
| 69 | `energy_ratio_ng_cl_mr20` | 2B | `PairSpreadZ` | D1 | `NG/CL, W=20, -1` | `pair_z[ng_cl_20]` | `NG`/`CL` only |
| 70 | `metal_ratio_xpt_xau_mr30` | 2B | `PairSpreadZ` | D1 | `XPT/XAU, W=30, -1` | `pair_z[xpt_xau_30]` | `XPT`/`XAU` only |
| 71 | `index_ratio_qqq_spy_mom20` | 2B | `PairSpreadZ` | D1 | `QQQ/SPY, W=20, +1` | `pair_z[qqq_spy_mom20]` | equity/index only |
| 72 | `xsec_mom_5d_cluster` | 2C | `CrossSectionalRank` | D1 | `n=5, vol_scaled, +1` | `xsec_rank[mom5]` | `breadth >= 4` |
| 73 | `xsec_mom_20d_cluster` | 2C | `CrossSectionalRank` | D1 | `n=20, vol_scaled, +1` | `xsec_rank[mom20]` | `breadth >= 4` |
| 74 | `xsec_mom_60d_cluster` | 2C | `CrossSectionalRank` | D1 | `n=60, vol_scaled, +1` | `xsec_rank[mom60]` | `breadth >= 4` |
| 75 | `xsec_mom_20d_ex5d` | 2C | `CrossSectionalRank` | D1 | `20d-5d skip-week, +1` | `xsec_rank[mom20_ex5]` | `breadth >= 4` |
| 76 | `xsec_rev_1d_cluster` | 2C | `CrossSectionalRank` | D1 | `1d resid rev, -1` | `xsec_rank[rev1]` | `breadth >= 4`, RTH |
| 77 | `xsec_rev_3d_cluster` | 2C | `CrossSectionalRank` | D1 | `3d resid rev, -1, cp_cap` | `xsec_rank[rev3]` | `breadth >= 4`, RTH |
| 78 | `xsec_er_mom_20d` | 2C | `CrossSectionalRank` | D1 | `rank(r_20 * ER_20), +1` | `xsec_rank[er_mom20]` | `breadth >= 4` |
| 79 | `xsec_lowvol_tilt_20d` | 2C | `CrossSectionalRank` | D1 | `rank(-gk_20)*sign(r_20)` | `xsec_rank[lowvol20]` | `breadth >= 4` |

### Family 3: `FundingBasisCarry` (`SignalId(80)..SignalId(107)`, 28 generators, 3 sub-clusters)

All Family 3 generators return `Abstain(NoFundingFeed)` when funding/basis streams are absent (e.g., Yahoo RTH pre-validation) and `Abstain(SpecialDividendMasked)` during `SpecialDividendWindow`.

| ID | Name | Sub | `KernelKind` | Bar | Parameters | `FeatureSlab` Inputs | Gate / Abstain |
| ---: | --- | --- | --- | --- | --- | --- | --- |
| 80 | `fund_ann_level_24h_carry` | 3A | `FundingCarryNormalized` | H1 | `W=24h, th=4%, sc=15%, -1` | `fund_ann[24h]` | regular slots only |
| 81 | `fund_ann_level_72h_carry` | 3A | `FundingCarryNormalized` | H1 | `W=72h, th=4%, sc=12%, -1` | `fund_ann[72h]` | regular slots only |
| 82 | `fund_ann_level_7d_carry` | 3A | `FundingCarryNormalized` | H4 | `W=7d, th=3%, sc=10%, -1` | `fund_ann[7d]` | regular slots only |
| 83 | `fund_ann_level_14d_carry` | 3A | `FundingCarryNormalized` | D1 | `W=14d, th=3%, sc=8%, -1` | `fund_ann[14d]` | regular slots only |
| 84 | `fund_ann_slope_24h_7d` | 3A | `FundingCarryNormalized` | H1 | `(24h-7d)/10%, -1` | `fund_ann[24h,7d]` | regular slots only |
| 85 | `fund_ann_slope_72h_30d` | 3A | `FundingCarryNormalized` | H4 | `(72h-30d)/10%, -1` | `fund_ann[72h,30d]` | regular slots only |
| 86 | `fund_strict_neg_streak` | 3A | `FundingCarryNormalized` | H1 | `streak(rate<0), ignores 0` | `fund_strict_neg_streak` | excludes `0.00%` |
| 87 | `fund_trend_confirm_72h` | 3A | `FundingCarryNormalized` | H4 | `under-crowded trend` | `ret_d1[5], fund_ann[72h]` | regular slots only |
| 88 | `fund_active_z_15_fade` | 3B | `ActiveFundingZ` | H1 | `M=15, min=10, sc=2.5, -1` | `fund_active_z[15]` | `active >= 10` |
| 89 | `fund_active_z_30_fade` | 3B | `ActiveFundingZ` | H1 | `M=30, min=15, sc=2.5, -1` | `fund_active_z[30]` | `active >= 15` |
| 90 | `fund_active_z_60_fade` | 3B | `ActiveFundingZ` | H4 | `M=60, min=25, sc=2.5, -1` | `fund_active_z[60]` | `active >= 25` |
| 91 | `fund_active_z_30_ema3` | 3B | `ActiveFundingZ` | H1 | `ema3 vs 30 active, sc=2.0` | `fund_active_ema3_z30` | `active >= 15` |
| 92 | `fund_active_pct_rank_60` | 3B | `ActiveFundingZ` | H4 | `rank over 60 active, -1` | `fund_active_pct_rank[60]` | `active >= 25` |
| 93 | `fund_active_extreme_90` | 3B | `ActiveFundingZ` | H1 | `|z30|>1.75 threshold, -1` | `fund_active_z[30]` | `active >= 15` |
| 94 | `fund_nonzero_density_7d` | 3B | `ActiveFundingZ` | H4 | `density*sign(mean_act), -1` | `fund_nonzero_density_7d` | regular slots only |
| 95 | `fund_xsec_active_rank` | 3B | `CrossSectionalRank` | H4 | `xsec 72h active fund, -1` | `xsec_rank[fund72h]` | `breadth >= 4` |
| 96 | `basis_level_1h_z` | 3C | `BasisPremiumImpulse` | H1 | `W=7d, sc=2.5, -1` | `basis_z[1h]` | RTH/active |
| 97 | `basis_level_4h_z` | 3C | `BasisPremiumImpulse` | H4 | `W=14d, sc=2.5, -1` | `basis_z[4h]` | RTH/active |
| 98 | `basis_level_24h_z` | 3C | `BasisPremiumImpulse` | D1 | `W=30d, sc=2.5, -1` | `basis_z[24h]` | RTH/active |
| 99 | `basis_impulse_1h_24h` | 3C | `BasisPremiumImpulse` | H1 | `(b1h-b24h)/sd7d, -1` | `basis_impulse_1h_24h` | RTH/active |
| 100 | `basis_impulse_4h_7d` | 3C | `BasisPremiumImpulse` | H4 | `(b4h-b7d)/sd14d, -1` | `basis_impulse_4h_7d` | RTH/active |
| 101 | `mark_last_div_1h` | 3C | `BasisPremiumImpulse` | H1 | `(last-mark)/atr14_h1, -1` | `mark_last_div_bps, atr_h1` | RTH/active |
| 102 | `mark_last_div_z24` | 3C | `BasisPremiumImpulse` | H1 | `24h z(last-mark), -1` | `mark_last_div_z24` | RTH/active |
| 103 | `basis_carry_ann_72h` | 3C | `BasisPremiumImpulse` | H4 | `basis_ann - f_ann, -1` | `basis_bps_72h, fund_ann[72h]` | RTH/active |
| 104 | `premium_ema_cross_6_24_h1` | 3C | `BasisPremiumImpulse` | H1 | `EMA6 vs EMA24 prem, -1` | `premium_ema_cross_6_24` | RTH/active |
| 105 | `premium_extreme_band_h1` | 3C | `BasisPremiumImpulse` | H1 | `|b| > max(25bp, 2*sd), -1` | `basis_bps_1h, basis_sd_7d` | clears 22.6bp RT |
| 106 | `basis_vol_adj_carry_d1` | 3C | `BasisPremiumImpulse` | D1 | `-basis_24h / gk_20` | `basis_bps_24h, gk[20]` | RTH/active |
| 107 | `spot_perp_basis_z24` | 3C | `BasisPremiumImpulse` | H1 | `(perp-spot)/spot 24h z` | `spot_perp_basis_z24` | matched `*BUSDT` only |

### Family 4: `TradFiSessionMicro` (`SignalId(108)..SignalId(131)`, 24 generators, 3 sub-clusters)

All session boundaries use integer-UTC `America/New_York` DST rules (2nd Sunday of March 02:00 EST -> EDT; 1st Sunday of November 02:00 EDT -> EST).

| ID | Name | Sub | `KernelKind` | Bar | Parameters | `FeatureSlab` Inputs | Gate / Abstain |
| ---: | --- | --- | --- | --- | --- | --- | --- |
| 108 | `orb_15m_breakout` | 4A | `SessionOpenCloseDrift` | M15 | `09:30-09:45 ET ORB` | `close, orb_hi/lo[15m], atr` | `RthLiquid` intraday |
| 109 | `orb_30m_breakout` | 4A | `SessionOpenCloseDrift` | M15 | `09:30-10:00 ET ORB` | `close, orb_hi/lo[30m], atr` | `RthLiquid` intraday |
| 110 | `orb_60m_breakout` | 4A | `SessionOpenCloseDrift` | H1 | `09:30-10:30 ET ORB` | `close, orb_hi/lo[60m], atr` | `RthLiquid` intraday |
| 111 | `open_drive_vs_atr` | 4A | `SessionOpenCloseDrift` | H1 | `1st-hour ret / atr_d1` | `open_drive_ret, atr[14]` | `RthLiquid` intraday |
| 112 | `midday_drift_confirm` | 4A | `SessionOpenCloseDrift` | H1 | `11:30-14:00 ET align` | `midday_ret, open_drive_ret` | `RthLiquid` intraday |
| 113 | `power_hour_imbalance` | 4A | `SessionOpenCloseDrift` | H1 | `15:00-16:00 ET CLV*vol` | `power_hour_clv, vol_ratio` | `RthLiquid` intraday |
| 114 | `rth_ibs_1d_mr` | 4A | `SessionOpenCloseDrift` | D1 | `-(2*IBS_1d - 1)` | `ibs_1d` | `H > L` |
| 115 | `rth_ibs_3d_mr` | 4A | `SessionOpenCloseDrift` | D1 | `-(2*IBS_3d - 1)` | `ibs_3d` | warmup(3) |
| 116 | `intraday_vs_overnight_5d` | 4A | `SessionOpenCloseDrift` | D1 | `(rth_5d - ovn_5d)/atr` | `rth_minus_overnight_5d` | warmup(5) |
| 117 | `intraday_vs_overnight_20d` | 4A | `SessionOpenCloseDrift` | D1 | `(rth_20d - ovn_20d)/atr` | `rth_minus_overnight_20d` | warmup(20) |
| 118 | `overnight_gap_go_small` | 4B | `GapMagnitudeFill` | D1 | `0.5<=|g/atr|<=1.5, +1` | `overnight_gap_ret, atr[14]` | RTH open |
| 119 | `overnight_gap_fade_ext` | 4B | `GapMagnitudeFill` | D1 | `|g/atr|>2.0, -1` | `overnight_gap_ret, atr[14]` | RTH open |
| 120 | `overnight_gap_fill_1h` | 4B | `GapMagnitudeFill` | H1 | `10:30 ET fill<0.25 go` | `gap_fill_ratio, overnight_gap` | `RthLiquid` intraday |
| 121 | `overnight_gap_fill_3h` | 4B | `GapMagnitudeFill` | H1 | `12:30 ET hold confirm` | `gap_fill_ratio, overnight_gap` | `RthLiquid` intraday |
| 122 | `weekend_reopen_drift_fade` | 4B | `GapMagnitudeFill` | H1 | `Mon/Sun reopen fade` | `weekend_perp_drift, atr[14]` | post-reopen window |
| 123 | `weekend_perp_prem_reconcile` | 4B | `GapMagnitudeFill` | H1 | `-(O_reopen - C_fri)/atr` | `weekend_perp_drift, atr[14]` | post-reopen window |
| 124 | `gap_cum_5d_mom` | 4B | `GapMagnitudeFill` | D1 | `5d sum(gap)/(atr*sqrt5)` | `overnight_gap_cum_5d, atr` | warmup(5) |
| 125 | `gap_cum_20d_mom` | 4B | `GapMagnitudeFill` | D1 | `20d sum(gap)/(atr*sqrt20)` | `overnight_gap_cum_20d, atr` | warmup(20) |
| 126 | `premarket_move_confirm` | 4B | `GapMagnitudeFill` | H1 | `08:00-09:30 ET confirm` | `premarket_ret, open_drive_ret` | `RthLiquid` intraday |
| 127 | `rth_range_exp_vs_ext` | 4B | `GapMagnitudeFill` | H1 | `rth_rng / ext_rng * dir` | `rth_vs_ext_range, ret_h1[1]` | `RthLiquid` intraday |
| 128 | `close_auction_mom_5d` | 4C | `SessionOpenCloseDrift` | D1 | `5d cum 15-16 ET ret/vol` | `close_auction_cum_5d` | intraday feed |
| 129 | `london_ny_overlap_drift` | 4C | `SessionOpenCloseDrift` | H1 | `08-12 ET overlap drift` | `london_ny_ret, atr_h1[14]` | metals/energy |
| 130 | `asia_to_ny_handoff` | 4C | `SessionOpenCloseDrift` | H1 | `00-08 ET handoff` | `asia_ret, atr_h1[14]` | metals/energy |
| 131 | `turn_of_week_rth_balance` | 4C | `SessionOpenCloseDrift` | D1 | `Fri 16ET -> Tue open` | `ret_d1[1,3], day_of_week_et` | DST-anchored ET |

### Family 5: `VolumeFlowEvent` (`SignalId(132)..SignalId(159)`, 28 generators, 3 sub-clusters)

All volume generators exclude `count == 0` / `volume == 0` bars (`Abstain(ZeroVolumeBar)`). Sub-cluster 5A returns `Abstain(NoOrderFlowFeed)` when `taker_buy_quote_volume` is `None` (Yahoo daily).

| ID | Name | Sub | `KernelKind` | Bar | Parameters | `FeatureSlab` Inputs | Gate / Abstain |
| ---: | --- | --- | --- | --- | --- | --- | --- |
| 132 | `tbr_imbalance_4h` | 5A | `TakerFlowImbalance` | H1 | `n=4, W=24, sc=2.0` | `tbr_z[4h]` | `taker_buy_quote` |
| 133 | `tbr_imbalance_12h` | 5A | `TakerFlowImbalance` | H1 | `n=12, W=72, sc=2.0` | `tbr_z[12h]` | `taker_buy_quote` |
| 134 | `tbr_imbalance_24h` | 5A | `TakerFlowImbalance` | H1 | `n=24, W=168, sc=2.0` | `tbr_z[24h]` | `taker_buy_quote` |
| 135 | `tbr_imbalance_5d` | 5A | `TakerFlowImbalance` | D1 | `n=5, W=30, sc=2.0` | `tbr_z[5d]` | `taker_buy_quote` |
| 136 | `tbr_delta_4h_24h` | 5A | `TakerFlowImbalance` | H1 | `(tbr4-tbr24)/sd72` | `tbr_delta_4h_24h` | `taker_buy_quote` |
| 137 | `tbr_price_div_12h` | 5A | `TakerFlowImbalance` | H1 | `z(tbr12) - z(r12)` | `tbr_price_div_12h` | `taker_buy_quote` |
| 138 | `tbr_price_div_5d` | 5A | `TakerFlowImbalance` | D1 | `z(tbr5d) - z(r5d)` | `tbr_price_div_5d` | `taker_buy_quote` |
| 139 | `tbr_climax_fade_1h` | 5A | `TakerFlowImbalance` | H1 | `|z(tbr1h)|>2.5, -1` | `tbr_z[1h]` | `taker_buy_quote` |
| 140 | `vwap_dev_session_h1` | 5B | `ObvVwapDeviation` | H1 | `-(C-svwap)/sd, sc=2.0` | `vwap_dev_session` | `count > 0` |
| 141 | `vwap_dev_5d_d1` | 5B | `ObvVwapDeviation` | D1 | `-(C-vwap5)/atr14, sc=2` | `vwap_dev_5d` | `vol > 0` |
| 142 | `vwap_dev_20d_d1` | 5B | `ObvVwapDeviation` | D1 | `+(C-vwap20)/atr20, sc=2` | `vwap_dev_20d` | `vol > 0` |
| 143 | `obv_slope_10d` | 5B | `ObvVwapDeviation` | D1 | `dOBV_10 / (10*smaV20)` | `obv_slope_10` | `smaV20 > 0` |
| 144 | `obv_slope_20d` | 5B | `ObvVwapDeviation` | D1 | `dOBV_20 / (20*smaV20)` | `obv_slope_20` | `smaV20 > 0` |
| 145 | `obv_price_div_20d` | 5B | `ObvVwapDeviation` | D1 | `z(dOBV_20) - z(r_20)` | `obv_price_div_20` | `smaV20 > 0` |
| 146 | `vol_surprise_mom_1d` | 5B | `ObvVwapDeviation` | D1 | `clamp(ln(V/V20),0,2)*sgn` | `vol_ratio_sma20, ret_d1[1]` | `vol > 0` |
| 147 | `vol_surprise_mom_5d` | 5B | `ObvVwapDeviation` | D1 | `(V5/V20-1)*tanh(r5/atr)` | `vol_ratio_5_20, ret_d1[5]` | `vol > 0` |
| 148 | `vol_surprise_h1` | 5B | `ObvVwapDeviation` | H1 | `clamp(ln(V/V21),0,2)*sgn` | `vol_ratio_h1_21, ret_h1[1]` | `count > 0` |
| 149 | `amihud_illiq_tilt_20d` | 5B | `ObvVwapDeviation` | D1 | `-ln(am5/am20)*sign(r5)` | `amihud_5_20_ratio, ret_d1[5]` | `vol > 0` |
| 150 | `dc_confirm_05pct_h1` | 5C | `DirectionalChangeEvent` | H1 | `theta=0.5%, cont` | `dc_state[0.5%]` | RTH/active |
| 151 | `dc_confirm_10pct_h1` | 5C | `DirectionalChangeEvent` | H1 | `theta=1.0%, cont` | `dc_state[1.0%]` | RTH/active |
| 152 | `dc_confirm_20pct_d1` | 5C | `DirectionalChangeEvent` | D1 | `theta=2.0%, cont` | `dc_state[2.0%]` | warmup |
| 153 | `dc_confirm_35pct_d1` | 5C | `DirectionalChangeEvent` | D1 | `theta=3.5%, cont` | `dc_state[3.5%]` | warmup |
| 154 | `dc_confirm_15atr_d1` | 5C | `DirectionalChangeEvent` | D1 | `theta=1.5*ATR20/C, cont` | `dc_state[1.5atr]` | warmup |
| 155 | `dc_confirm_25atr_d1` | 5C | `DirectionalChangeEvent` | D1 | `theta=2.5*ATR20/C, cont` | `dc_state[2.5atr]` | warmup |
| 156 | `dc_overshoot_fade_10pct_h1` | 5C | `DirectionalChangeEvent` | H1 | `theta=1.0%, OS/th>2 fade` | `dc_state[1.0%]` | RTH/active |
| 157 | `dc_overshoot_fade_20pct_d1` | 5C | `DirectionalChangeEvent` | D1 | `theta=2.0%, OS/th>2 fade` | `dc_state[2.0%]` | warmup |
| 158 | `dc_velocity_15atr_d1` | 5C | `DirectionalChangeEvent` | D1 | `theta=1.5ATR, speed` | `dc_state[1.5atr].speed` | warmup |
| 159 | `dc_tmv_asymmetry_20pct_d1` | 5C | `DirectionalChangeEvent` | D1 | `theta=2.0%, 6-event TMV` | `dc_state[2.0%].tmv_asym` | warmup |

### Family 6: `RegimeMeanReversion` (`SignalId(160)..SignalId(183)`, 24 generators, 3 sub-clusters)

**Hard Gate:** Every Family 6 generator checks `ER_ref < er_max && session == RthLiquid` (or active commodity session) FIRST and emits `Abstain(RegimeMismatch)` otherwise.

| ID | Name | Sub | `KernelKind` | Bar | Parameters | `FeatureSlab` Inputs | Hard Gate |
| ---: | --- | --- | --- | --- | --- | --- | --- |
| 160 | `fail_donchian_10_d1` | 6A | `FailedBreakoutFade` | D1 | `N=10, fade` | `close, don[10], prev_breach` | `ER_20 < 0.35`, RTH |
| 161 | `fail_donchian_20_d1` | 6A | `FailedBreakoutFade` | D1 | `N=20, fade` | `close, don[20], prev_breach` | `ER_20 < 0.35`, RTH |
| 162 | `fail_donchian_14_h1` | 6A | `FailedBreakoutFade` | H1 | `N=14, fade` | `close, don_h1[14], prev_br` | `ER_h1_14 < 0.35`, RTH |
| 163 | `fail_keltner_20_20_d1` | 6A | `FailedBreakoutFade` | D1 | `EMA20±2ATR, fade` | `close, ema[20], atr[14]` | `ER_20 < 0.35`, RTH |
| 164 | `fail_keltner_14_20_h4` | 6A | `FailedBreakoutFade` | H4 | `EMA14±2ATR, fade` | `close, ema_h4[14], atr_h4` | `ER_h4_14 < 0.35`, active |
| 165 | `fail_orb_60m_h1` | 6A | `FailedBreakoutFade` | H1 | `ORB 60m escape fade` | `close, orb_hi/lo[60m]` | `ER_h1_7 < 0.40`, RTH |
| 166 | `pinbar_wick_reject_d1` | 6A | `FailedBreakoutFade` | D1 | `wick > 60% at 10d ext` | `wick_up/lo, don[10]` | `ER_10 < 0.35`, RTH |
| 167 | `pinbar_wick_reject_h4` | 6A | `FailedBreakoutFade` | H4 | `wick > 60% at 14-bar` | `wick_h4, don_h4[14]` | `ER_h4_14 < 0.35`, active |
| 168 | `rsi2_mr_d1` | 6B | `RegimeGatedMeanRev` | D1 | `RSI(2) <15 or >85` | `rsi[2]` | `ER_10 < 0.35`, RTH |
| 169 | `rsi3_mr_d1` | 6B | `RegimeGatedMeanRev` | D1 | `RSI(3) <20 or >80` | `rsi[3]` | `ER_10 < 0.35`, RTH |
| 170 | `rsi7_mr_d1` | 6B | `RegimeGatedMeanRev` | D1 | `tanh((50-RSI7)/20)` | `rsi[7]` | `ER_20 < 0.35`, RTH |
| 171 | `rsi14_mr_d1` | 6B | `RegimeGatedMeanRev` | D1 | `tanh((50-RSI14)/18)` | `rsi[14]` | `ER_20 < 0.30`, RTH |
| 172 | `rsi5_mr_h1` | 6B | `RegimeGatedMeanRev` | H1 | `RSI(5) <20 or >80` | `rsi_h1[5]` | `ER_h1_14 < 0.35`, RTH |
| 173 | `rsi14_mr_h1` | 6B | `RegimeGatedMeanRev` | H1 | `tanh((50-RSI14)/18)` | `rsi_h1[14]` | `ER_h1_21 < 0.30`, RTH |
| 174 | `rsi7_mr_h4` | 6B | `RegimeGatedMeanRev` | H4 | `tanh((50-RSI7)/20)` | `rsi_h4[7]` | `ER_h4_14 < 0.35`, active |
| 175 | `stoch_k14_mr_d1` | 6B | `RegimeGatedMeanRev` | D1 | `StochK(14) <20 or >80` | `stoch_k_14` | `ER_20 < 0.30`, RTH |
| 176 | `bb_pctb_10_20_d1` | 6C | `RegimeGatedMeanRev` | D1 | `-(C-SMA10)/(2*sd10)` | `close, sma_c[10], std_c[10]` | `ER_10 < 0.35`, RTH |
| 177 | `bb_pctb_20_20_d1` | 6C | `RegimeGatedMeanRev` | D1 | `-(C-SMA20)/(2*sd20)` | `close, sma_c[20], std_c[20]` | `ER_20 < 0.35`, RTH |
| 178 | `bb_pctb_20_25_d1` | 6C | `RegimeGatedMeanRev` | D1 | `-(C-SMA20)/(2.5*sd20)` | `close, sma_c[20], std_c[20]` | `ER_20 < 0.40`, RTH |
| 179 | `bb_pctb_21_20_h1` | 6C | `RegimeGatedMeanRev` | H1 | `-(C-SMA21)/(2*sd21)` | `close, sma_h1[21], std_h1` | `ER_h1_21 < 0.35`, RTH |
| 180 | `zscore_close_5_d1` | 6C | `RegimeGatedMeanRev` | D1 | `-z(C, 5) / 2.0` | `close, sma_c[5], std_c[5]` | `ER_10 < 0.35`, RTH |
| 181 | `zscore_close_20_d1` | 6C | `RegimeGatedMeanRev` | D1 | `-z(C, 20) / 2.0` | `close, sma_c[20], std_c[20]` | `ER_20 < 0.30`, RTH |
| 182 | `zscore_ret_3d_d1` | 6C | `RegimeGatedMeanRev` | D1 | `-r3d / (gk20*sqrt3*2)` | `ret_d1[3], gk[20]` | `ER_20 < 0.35`, RTH |
| 183 | `ema_pullback_20_d1` | 6C | `RegimeGatedMeanRev` | D1 | `-(C-EMA20)/(2*ATR14)` | `close, ema[20], atr[14]` | `ER_20 < 0.35`, RTH |

### Family 7: `RuleFilter` (`SignalId(184)..SignalId(199)`, 16 generators, `RuleOutput` ONLY, NEVER `Target`)

| ID | Name | `RuleOutput` When Triggered | Exact Predicate |
| ---: | --- | --- | --- |
| 184 | `rule_underlying_closed_weekend` | `Veto(UnderlyingClosed)` | `session == TradFiSession::UnderlyingClosed` (US equity weekends/holidays/overnight halt; CME Fri 17:00 ET to Sun 18:00 ET) |
| 185 | `rule_extended_hours_dampen` | `Dampen { scale_bps: 5_000 }` | `session == TradFiSession::ExtendedHours` (US `04:00-09:30 ET` or `16:00-20:00 ET`) |
| 186 | `rule_pre_reopen_auction_veto` | `Veto(PreReopenAuction)` | `session == TradFiSession::PreReopenAuction` (15m pre-open through 5m post-reopen auction) |
| 187 | `rule_gap_shock_veto` | `Veto(GapShock)` | `|overnight_gap_ret| > 3.5 * (atr_14 / prev_close)` OR `|overnight_gap_ret| > 0.08` |
| 188 | `rule_gap_elevated_dampen` | `Dampen { scale_bps: 6_000 }` | `2.0 * (atr_14 / prev_close) < |overnight_gap_ret| <= 3.5 * (atr_14 / prev_close)` |
| 189 | `rule_extreme_vol_circuit_breaker` | `Veto(ExtremeVolatility)` | `gk_5 > 3.0 * gk_60` OR annualized `gk_5 > 1.50` (equities) / `> 1.00` (metals/indices) |
| 190 | `rule_vov_stress_dampen` | `Dampen { scale_bps: 5_000 }` | `vov_z_20 > 2.5` |
| 191 | `rule_xsec_dispersion_veto` | `Veto(DispersionShock)` | `cluster_dispersion_ratio > 4.0` (active cross-sectional dispersion > 4× 60d median) |
| 192 | `rule_special_dividend_mask` | `Veto(SpecialDividendWindow)` | `session == SpecialDividendWindow` OR `funding_cadence == Hours1SpecialDividend` (within ±24h of ex-dividend row) |
| 193 | `rule_zero_volume_bar_veto` | `Veto(IlliquidBar)` | `bar_count == 0` OR `is_zero_volume == true` (aligns with `sweep-runner-inputs-v2.md` C3/C6) |
| 194 | `rule_thin_liquidity_dampen` | `Dampen { scale_bps: 5_000 }` | `quote_vol_24h < 1_000_000 USDT` (when quote vol present) OR `vol_ratio_sma20 < 0.15` |
| 195 | `rule_basis_dislocation_veto` | `Veto(BasisDislocation)` | `|basis_bps_1h| > 150.0` (`1.5%` mark-vs-index dislocation) |
| 196 | `rule_mark_last_div_dampen` | `Dampen { scale_bps: 5_000 }` | `|mark_last_div_bps| > 50.0` (`0.5%` last-vs-mark divergence) |
| 197 | `rule_funding_stale_veto` | `Veto(StaleFeed)` | `has_gap == true` OR (when perp funding feed enabled: `fund_age_us > cadence_us + 60_000_000`) |
| 198 | `rule_crypto_proxy_cap` | `Dampen { scale_bps: cap }` | If `asset_cluster == CryptoProxyEquity` and `crypto_proxy_active_share_bps > 2_500`, `scale_bps = 2_500 * 10_000 / share_bps` |
| 199 | `rule_leveraged_etf_exclusion` | `Veto(ExcludedInstrument)` | `asset_cluster == LeveragedEtf` (`SOXL`, `SOXS`, `TQQQ`, `SQQQ`, `KORU`) |

---

## 4. Shared `FeatureSlab` Dependency List (Computed ONCE per Symbol-Bar)

All 200 generators read from one stack-resident `FeatureSlab` (plus read-only `CrossAssetView`) computed in a single causal pass over `CausalWindow`. Zero heap allocations occur inside the 200-generator evaluation loop.

| Group | # Fields | Exact Precomputed Base Features | Consumers |
| --- | ---: | --- | --- |
| 1. Context & Metadata | 4 | `session: TradFiSession`, `funding_cadence: FundingCadence`, `bar_count: u64`, `is_zero_volume / has_gap`, `asset_cluster: AssetCluster` | All families + RuleFilter (184 to 199) |
| 2. Log Returns | 2 | `ret_d1: [Option<f64>; 7]` (`1,3,5,10,20,60,120`), `ret_h1/h4: [Option<f64>; 5]` (`h1:1,4,7,21; h4:6`) | Families 0, 1, 3, 4, 5, 6 |
| 3. Moving Averages | 4 | `ema_d1[9]` (`5,8,10,14,20,40,50,60,120`), `dema[6]` (`8,10,12,21,30,36`), `ema_20_slope_5`, `sma_close/std_close[3]` (`5,10,20`) | Families 0B, 0C, 1A, 6C |
| 4. Channel Extrema | 2 | `donchian_hi/lo[5]` (`10,14,20,21,55`) + `prev_bar_breach_mask: u16` | Families 0C, 6A |
| 5. Fractional Diff | 2 | `ffd_z_20[3]` (`d=0.3,0.4,0.5`, `K=16` const weights), `ffd_z_60_d04`, `ffd_slope5_d04`, `ffd_h1_z21_d04` | Family 0D |
| 6. Volatility & ER | 7 | `atr[6]` (`5,6,14,20,42,60`), `parkinson[4]` (`5,10,20,60`), `garman_klass[4]` (`5,10,20,60`), `cc_vol[3]`, `semivar_up/dn[2]`, `efficiency_ratio[6]` (`7,10,14,20,21,40`), `vov_z[2]` + `range_pct_rank[2]` | Families 0, 1, 6, 7 + `parangsae-regime` |
| 7. Oscillators & Wicks | 2 | `rsi[5]` (`2,3,5,7,14`), `stoch_k_14`, `ibs_1d`, `ibs_3d`, `wick_upper/lower_ratio` | Families 4A, 6A, 6B |
| 8. Session & Gaps | 4 | `overnight_gap_ret`, `overnight_gap_cum[5d,20d]`, `gap_fill_ratio`, `orb_hi/lo[15m,30m,60m]`, `open_drive/midday/power_hour/premarket/weekend_perp_drift`, `rth_minus_overnight[5d,20d]` | Families 4, 6A, 7 |
| 9. Volume, Flow & DC | 5 | `vol_ratio[sma20,5_20,h1_21]`, `quote_vol_24h`, `amihud_5_20_ratio`, `obv_slope[10,20]` & `obv_price_div_20`, `vwap_dev[sess,5d,20d]`, `tbr_z[5]` + `tbr_delta/div`, `dc_state[6]` (O(1) incremental DC trackers) | Families 5, 7 |
| 10. Funding & Basis | 4 | `fund_ann[24h,72h,7d,14d,30d]`, `fund_active_z[15,30,60]` + `ema3/rank60/density7d/neg_streak`, `fund_age_us`, `basis_bps/z/impulse/mark_last_div/spot_perp_z` | Families 3, 7 |
| 11. `CrossAssetView` | 3 | `beta_resid[bench,qqq,btc]`, `pair_spread_z[8]`, `xsec_rank[9]`, `cluster_breadth`, `cluster_dispersion_ratio`, `crypto_proxy_active_share_bps` | Families 2, 3B(95), 7 |

Total: **39 compact field groups (~32 logical base features)** computed once per bar, giving O(1) lookup for all 200 generators.

---

## 5. Fixed-Point `i128` 4-Stage Aggregation Math (`parangsae-strategies`)

`parangsae-strategies` is strictly **zero-float** (`forbid(unsafe_code)`, `deny(clippy::float_arithmetic)`). Constants: `SCALE: i128 = 100_000_000`, `BPS: i128 = 10_000`. All divisions truncate toward zero using checked `i128` arithmetic.

### Stage 1: Intra-Family Sub-Cluster Deduplication & Family Cap (`184 -> 7`)

For each alpha family $f \in \{0..6\}$ with pre-defined sub-clusters $c \in C_f$:
1. Let $A_c = \{ g \in c \mid \text{vote}(g) = \text{Vote}(v_g) \}$. If $|A_c| == 0$, sub-cluster $c$ abstains.
2. Otherwise:
   $$s_c = \frac{\sum_{g \in A_c} \text{i128::from}(v_g)}{\text{i128::from}(|A_c|)} \in [-\text{SCALE}, +\text{SCALE}]$$
3. Let $K_f$ be the number of active sub-clusters in family $f$. If $K_f == 0$, family $f$ abstains (`family_active[f] = false`).
4. Otherwise, clamp equal-weighted sub-cluster mean to `family_cap_ticks` (default `100_000_000`):
   $$F_f = \text{clamp}\!\left(\frac{\sum_{c \text{ active}} s_c}{\text{i128::from}(K_f)},\; -\text{family\_cap},\; +\text{family\_cap}\right)$$

### Stage 2: RuleFilter Veto/Dampen & Regime Gating

1. **Veto Dominance:** Scan `rule_outputs[0..16]` in `SignalId` order (`184..=199`). If any rule emits `Veto(reason)` OR `regime.market_regime == MarketRegime::SessionClosed`, immediately return `StrategyDecision::Flat(DecisionFlatReason::RuleVeto(first_reason))` with `target_ticks = 0` and record all vetoing IDs in `DecisionAttribution`.
2. **Dampen Product:** Fold `dampen_bps` starting from `10_000`:
   $$\text{dampen\_bps} \leftarrow \frac{\text{dampen\_bps} \cdot \text{i128::from}(\text{scale\_bps}_r)}{10\_000}$$
   If `dampen_bps == 0`, return `StrategyDecision::Flat(DecisionFlatReason::RuleDampenedToZero)`.
3. **Regime-Weighted Contributions:** For each active family $f$ with `w_f = i128::from(regime.family_weights_bps[f]) > 0`:
   $$u_f = \frac{F_f \cdot w_f}{10\_000}$$
   If count of active weighted families `< config.min_active_families` (default `2`), return `StrategyDecision::Flat(DecisionFlatReason::InsufficientFamilies)`.

**Default Regime Family Weight Matrix (`family_weights_bps: [u16; 7]`):**

| `MarketRegime` | F0 Trend | F1 VolReg | F2 XAsset | F3 FundBasis | F4 Session | F5 VolFlow | F6 MeanRev | `vol_scale_bps` |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `TrendingLowVol` | `10_000` | `8_000` | `10_000` | `8_000` | `7_000` | `9_000` | `0` | `10_000` |
| `TrendingHighVol` | `8_000` | `10_000` | `8_000` | `7_000` | `5_000` | `8_000` | `0` | `6_500` |
| `MeanReverting` | `3_000` | `5_000` | `9_000` | `10_000` | `9_000` | `7_000` | `10_000` | `10_000` |
| `StressCrisis` | `0` | `5_000` | `4_000` | `5_000` | `0` | `4_000` | `0` | `3_500` |
| `SessionClosed` | `0` | `0` | `0` | `0` | `0` | `0` | `0` | `0` (Veto) |

### Stage 3: Agreement-Ratio Conflict Damping & `Flat(SignalConflict)`

Let $N = \sum_{f} u_f$, $G = \sum_{f} |u_f|$, and $W = \sum_{f} w_f$ over active weighted families.
1. If $G == 0$ or $W == 0$, return `StrategyDecision::Flat(DecisionFlatReason::ZeroSignal)`.
2. Integer **Agreement Ratio**:
   $$\text{agreement\_bps} = \frac{|N| \cdot 10\_000}{G} \in [0, 10\_000]$$
3. **Hard Conflict Gate:** If $\text{agreement\_bps} < \text{config.conflict\_floor\_bps}$ (default `3_000` = `0.30`), return `StrategyDecision::Flat(DecisionFlatReason::SignalConflict { agreement_bps })`.
4. **Damped & Vol-Scaled Candidate Target:**
   $$R_{\text{raw}} = \frac{N \cdot 10\_000}{W}, \quad R_{\text{damped}} = \frac{R_{\text{raw}} \cdot \text{agreement\_bps}}{10\_000}$$
   $$R_{\text{ruled}} = \frac{R_{\text{damped}} \cdot \text{dampen\_bps}}{10\_000}, \quad R_{\text{vol}} = \frac{R_{\text{ruled}} \cdot \text{i128::from}(\text{regime.vol\_scale\_bps})}{10\_000}$$
   $$T_{\text{cand}} = \text{clamp}(R_{\text{vol}},\; -\text{max\_target},\; +\text{max\_target})$$

### Stage 4: Single Deadband (`0.15` to `0.25`), Hysteresis & Caps

Defaults (`AggregationConfig`): `entry_deadband_ticks = 20_000_000` (`0.20`, pre-registered sweep band `0.15..=0.25`), `exit_hysteresis_ticks = 10_000_000` (`0.10`), `rebalance_delta_ticks = 15_000_000` (`0.15`), `conflict_floor_bps = 3_000`, `min_active_families = 2`, `family_cap_ticks = 100_000_000`, `max_target_ticks = 100_000_000`.

Given `prev = prev_target_ticks` and `cand = T_cand`:
- **If `prev == 0`:**
  - `|cand| < entry_deadband_ticks` -> emit `0` (`accept = false`, `HoldDeadband`).
  - else -> emit `cand` (`accept = true`, `Enter`).
- **If `prev != 0` and `sign(cand) != sign(prev)` (including `cand == 0`):**
  - `|cand| >= entry_deadband_ticks` -> emit `cand` (`accept = true`, `Flip`).
  - else -> emit `0` (`accept = true`, `ExitHysteresis`).
- **If `prev != 0` and `sign(cand) == sign(prev)`:**
  - `|cand| < exit_hysteresis_ticks` -> emit `0` (`accept = true`, `ExitHysteresis`).
  - else if `|cand - prev| >= rebalance_delta_ticks` -> emit `cand` (`accept = true`, `Resize`).
  - else -> emit `prev` (`accept = false`, `HoldHysteresis`).

**Formal Invariants (verified by Kani + Proptest):**
1. Zero float arithmetic; zero integer overflow (`checked_mul` / `checked_add` / `checked_div`).
2. `|T_final| <= SCALE` for all inputs.
3. Veto dominance: any `RuleOutput::Veto` guarantees `T_final == 0`.
4. Exact antisymmetry when `prev == 0` and regime weights are unchanged.
5. Chattering suppression: sub-deadband noise from flat never sets `accept = true`.

---

## 6. Honest Quantitative Evaluation & Pre-Registration Protocol (`principle-explain-the-number` + `principle-build-the-lever`)

### 6.1 Trial Budget & Hard Holdout Fences

- **Trial Budget (`N_global <= 202`):** Zero per-generator selection or weight optimization on Dev. The entire 200-generator engine is pre-registered as **1 primary config** (`entry_deadband = 0.20`) plus **2 sensitivity configs** (`0.15`, `0.25`) = **3 trials total**. DSR is conservatively evaluated against `N_gate = max(202, N_ledger)` using the exact daily-unit formula in `sweep-runner-inputs-v2.md` §5.2 with `V_ann = max(V_measured, 0.25)`.
- **Dual Holdout Fences (Machine-Enforced):**
  - TradFi fence: refuse any file/partition/bar with `ts >= 2026-11-01T00:00:00Z` (`1_793_491_200_000_000` us). Note: `data/paper_lab/yahoo/BTC-USD.json` and `ETH-USD.json` extend to `2026-11-01` and MUST be strictly truncated `< 2026-11-01`.
  - Crypto fence: refuse any bar with `ts >= 2025-10-01T00:00:00Z` (`1_759_276_800_000_000` us) on legacy crypto stores.
  - Forbidden directories during Dev: `data/paper_lab/holdout_tradfi8_2026_11/`, `data/paper_lab/holdout_ts_pm2_2026_11/`, `data/paper_lab/holdout_ts_pm2_r2_2026_12/`, `data/holdout_2025_2026/`.
  - Every run log MUST emit `holdout_files=0` and `max_ts_us < HOLDOUT_START_US`.

### 6.2 Stage A: Multi-Year Yahoo RTH Pre-Validation (`T >= 2,400d`)

- **Universe (`data/paper_lab/yahoo/`, strictly `< 2026-11-01`):**
  - Macro / Commodity / Index (12 symbols, `2011-01-03 .. 2026-10-30`, `~3,981d` raw, `3,729d` scored after 252d warmup): `SPY`, `QQQ`, `EWY`, `EWJ`, `GC_F`, `SI_F`, `CL_F`, `BZ_F`, `NG_F`, `HG_F`, `PL_F`, `PA_F`.
  - Equities (12 core symbols, `2016-01-04 .. 2026-10-30`, `2,723d` raw, `2,471d` scored): `AAPL`, `NVDA`, `TSLA`, `MSFT`, `GOOGL`, `AMZN`, `META`, `AMD`, `MU`, `INTC`, `XOM`, `XLE` (plus `MSTR`, `COIN`, `HOOD` strictly for Crypto-Proxy cap ablation).
- **Denominator:** `"daily RTH close-to-close net, ddof1, sqrt252, T=<days_T>"`.
- **Costs:** Headline `5 bps fee + 2 bps slip` per side (`14 bps` RT); Stress `5 + 5 bps` (`20 bps` RT).
- **Required Audits:**
  1. **CPCV (`N = 6, k = 2` -> 15 OOS paths):** Purge `10` trading days at every block boundary + `5` trading days post-test embargo. Report median, mean, min, IQR annual Sharpe, fraction of positive paths, and worst-path MDD.
  2. **Exact CSCV (`S = 16` blocks -> all $\binom{16}{8} = 12,870$ splits):** Purge `10` trading days + `5` trading day embargo at block boundaries. Report exact PBO (`<= 0.20` target).
  3. **200 -> 7 Collinearity & Effective-Rank Audit:** Measure eigenvalue spectrum of active alpha generators ($\Sigma_{184}$) vs collapsed families ($\Sigma_{\text{fam}}$):
     - Effective Rank $r_{\text{eff}} = \exp(-\sum p_i \ln p_i)$ and normalized ratio $r_{\text{eff}} / d$.
     - Participation Ratio $PR = (\sum \lambda_i)^2 / \sum \lambda_i^2$.
     - Mean and p95 absolute pairwise correlation before vs after collapse (diagnostic expectation: cross-family median `|corr| < 0.35`, confirming genuine orthogonality).

### 6.3 Stage B: Binance TradFi Dev Validation (`<= 2026-10-31`, Full 200 Generators)

- **Verified Local Datasets (`holdout_files = 0`):**
  - Equities Dev (`data/ts_arena/raw/`, `2026-08-01 .. 2026-10-31`, 92 calendar days): 19 single-stock perps (`AAPL`, `AMD`, `AMZN`, `AVGO`, `COIN`, `CRCL`, `GOOGL`, `HOOD`, `INTC`, `META`, `MSFT`, `MSTR`, `MU`, `NVDA`, `ORCL`, `PLTR`, `SNDK`, `SPCX`, `TSLA`) + 9 `*BUSDT` spot pairs; 3x leveraged ETFs (`SOXL`, `SOXS`, `KORU`) vetoed by `SignalId(199)`.
  - Commodities/Metals Dev (`data/scout_probe/raw/` & `data/paper_lab/vision/`, `<= 2026-10-31`): `XAUUSDT` (`2026-01..10` full 304d AND mature post-Q1 `2026-04..10` 214d to isolate the Q1 launch anomaly), plus available verified commodity perps (`XAG`, `CL`, `BZ`, `NATGAS`, `COPPER`, `XPT`, `XPD`, `PAXG`, `XAUT`).
- **Execution & Cost Parity:** Strict next tradable bar open (`open_time >= decision_ts && count > 0`), funding visible at `funding_time + 60s`, Headline `5 bps fee + 2 bps slip` per side + real funding, Stress `5 + 5 bps` + real funding. Denominator: `"daily 00:00Z net, ddof1, sqrt365, T=<days_T>"`.
- **Mandatory Adversarial Ablations:**
  1. **Leave-One-Cluster-Out (LOCO):** Drop Tech/Semi, Non-Tech Equities, Crypto-Proxies, Metals, Energy one by one.
  2. **Leave-Crypto-Proxies-Out (LCPO):** Drop `{COIN, CRCL, HOOD, MSTR}` completely and report delta in net return, Sharpe, and MDD.
  3. **Ex-Top-3-Day Ablation:** Zero out the 3 best portfolio calendar days and recompute net return & Sharpe.
  4. **RuleFilter Ablation (On vs Off):** Quantify exact MDD, tail-bar, and turnover reduction from Family 7.
  5. **Conflict-Damping & Deadband Ablation:** Compare raw 184-vote vs 7-family + `agreement_bps` + `0.20/0.10` hysteresis on turnover and net Sharpe.
  6. **Execution Delay Sensitivity:** Shift fills `+1m`, `+5m`, `+15m` on 1m bars.
  7. **200-Generator Truncation Causality Proptest:** Assert bit-exact output invariance for all `SignalId(0)..=SignalId(199)` when future rows `> decision_ts` are truncated or mutated.

### 6.4 Explicit Claim Boundary and Deterministic Lever (`principle-build-the-lever`)

- **Claim Boundary:** Report honest empirical numbers with run count, spread across CPCV paths, and primary limiter (fees/turnover, funding noise, or sample size `T`). Explicitly state that `92d` Binance equity Dev cannot prove live profitability on its own, that Yahoo RTH pre-validation tests structural orthogonality and multi-regime durability without perpetual funding, and that locked Holdout (`>= 2026-11-01`) remains untouched until explicit operator approval.
- **Rerunnable Lever (Zero Python):** Phase 2 (`engine-ops`) commits a deterministic Rust binary (`parangsae-backtest` binary `tradfi200_eval`) plus a thin bash/jq wrapper (`research/tools/tradfi200_eval.sh`) that enforces both Holdout fences, runs Stage A (CPCV, exact CSCV S=16, effective-rank matrix), runs Stage B (Headline/Stress + all 6 ablations), and records benchmark latency (`ns/bar` for all 200 generators) in one reproducible command.

---

## 7. Principles Applied (Poteto Mode Audit)

- **`reframe`:** Disambiguated "200 signals" from a 200-trial data-mining grid into a fixed Hierarchical Signal Taxonomy with Effective-Rank Collapse (`184 -> 7` + 16 safety interlocks), anchoring each stage to established quant and control-theory mechanisms.
- **`principle-attack-the-premise`:** Named and rejected two failed premises from prior `parangsae` attempts (naive 200-way voting causing turnover blowup; treating Binance TradFi perps as 24/7 crypto perps) and replaced them with sub-cluster deduplication, active-only funding z-scores, `FundingCadence`, integer DST `TradFiSession`, and `CryptoProxy` capping.
- **`principle-model-the-domain`:** Separated directional `AlphaVote` (Families 0 to 6) from non-voting `RuleOutput` (Family 7) and unsigned `RegimeMetrics` at the type level, and encoded all 200 generators as a declarative table over 20 reusable `KernelKind` primitives reading one shared `FeatureSlab`.
- **`principle-explain-the-number`:** Locked exact Sharpe denominators (`sqrt(252)` Yahoo RTH vs `sqrt(365)` Binance 24/7), exact costs, `N_gate = max(202, N_ledger)` DSR math, the `200 -> 7` effective-rank audit, and mandatory LOCO/LCPO/ex-top-3-day ablations before any run starts.
- **`principle-build-the-lever`:** Specified one deterministic Rust + bash/jq evaluation lever (`tradfi200_eval` / `research/tools/tradfi200_eval.sh`) enforcing Holdout fences, causality checks, and all ablations reproducibly with zero Python.
