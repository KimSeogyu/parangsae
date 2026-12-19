# 3-Pillar 2-Year One-Shot Holdout Pre-Registration (`2025-01-01..2026-12-17`)

- **Freeze Timestamp (UTC)**: `2026-12-19T04:29:00Z`
- **Holdout Evaluation Window**: **`2025-01-01..2026-12-17`** (`716` calendar days, ~`492` US equity trading days, `2,148` 8h crypto funding settlements — 100% UNTOUCHED across all 3 Dev caches, `holdout_rows == 0` verified across `90` CSVs / `327,985` rows)
- **Independent Verification Status**: `VERIFIED_UNLOCK_ALL_3_FOR_2YR_HOLDOUT` (`0` defects; `4/4` `regime_detector`, `5/5` `pm_carry_expansion`, `7/7` `macro_rp_portfolio` `-race` PASS)
- **Isolated Holdout Directory (Created Only After Freeze)**: `/home/agent/.gemini/antigravity/scratch/parangsae/data/regime_portfolio_holdout/holdout_2025_2026/`

## 1. Frozen Dev Source & Cache Anchors (SHA-256)

| Component / File | SHA-256 |
| --- | --- |
| `regime_detector/detector.go` | `ca144c2c6fd5cc2bc7c720237f6e94140be38e45d948a7062f966f43e3678054` |
| `regime_detector/dev_cache/manifest.json` | `7fadcde950cd619f4fcf9eb5047bd423d5850f33f3943127e91824b529a72dbb` |
| `regime_detector/regime_dev_validation.json` | `c5af2ad431de661569bea4ae6001c691569999a06738e176c5afc1289fdad600` |
| `pm_carry_expansion/sim.go` | `11eb508411240fe5e33da1853dd05b85acd144e84fbd9d1fc26a90da84e682c3` |
| `pm_carry_expansion/dev_cache/manifest.json` | `38817f325744e31cba25e461a349c5dd764bfacd0e67d361bfbdaaebeb783d9a` |
| `pm_carry_expansion/pm_carry_results.json` | `b0ea530c87e069817ef8f3a5c193cffba2ec2a6290f3c35500105a00be584de7` |
| `macro_rp_portfolio/sleeves.go` | `f5ef046cf212e8d4883dc5727eb8429e0b20e3e9451696679f99acb381256408` |
| `macro_rp_portfolio/pm_carry.go` | `741e932a48a778b58071cf184b5d794e80736665911f15022e930f2e99d74175` |
| `macro_rp_portfolio/portfolio.go` | `5b2f93f42199fc1a5eb4d263febe39a30d3d7f13034875c0324f6874a46b7e89` |
| `macro_rp_portfolio/hrp.go` | `dfd5669b18ab4540b6fd844adc11cd1b81869198efab8178a2ad4b52117c9403` |
| `macro_rp_portfolio/dev_cache/manifest.json` | `ae66058661e6dc5d0b8d709f047e595faa8c81ec27dbc1415b170082d8c22b53` |
| `macro_rp_portfolio/portfolio_dev_results.json` | `0612f1f9fde72204ebb635b9b938b8b07df9e7530c66df36b4fa573a4d4b0289` |

## 2. Continuous-Book Protocol (Zero Warmup Reset, Zero Dev Leakage)

1. Concatenate frozen Dev cache (`<= 2024-12-31`) with newly fetched Holdout bars (`2025-01-01..2026-12-17`) in memory only (NEVER mutate any file under `data/regime_portfolio/*/dev_cache/`!).
2. Run each frozen engine from its Dev start date through `2026-12-17`, verifying **exact Dev prefix parity (`<= 1e-12`)** against `<= 2024-12-31` results (proving zero lookahead from appending Holdout!).
3. Extract Holdout metrics strictly over **`2025-01-01..2026-12-17`**, rebasing equity to `1.0` at `2024-12-31` close (Option A continuous-book slice, preserving 252d TSMOM, 120d HRP, Hamilton vol filter, and open carry legs without synthetic day-1 churn).
4. BIS US policy rate (`rf_bis_us.csv`): fetch live BIS series up to `2026-12`, applying exact 1-month causal lag (`<= ts`) and logging direct vs carry-forward months explicitly.

## 3. Binding 2-Year One-Shot Holdout Gates (`2025-01-01..2026-12-17`)

### Gate 1: `REGIME_DETECTOR_2YR_OOS`
Evaluates forward 20d (`t+1..t+20`) separation strictly over `2025-01-01..2026-12-17`:
1. `SPY` forward 20d realized volatility in `VOL_CRISIS` exceeds `VOL_CALM` by `>= +5.0%p` (or strictly ordered `VOL_CALM < VOL_ELEVATED < VOL_CRISIS`).
2. `CRYPTO_CARRY` forward 20d annualized return in `CARRY_RICH` strictly exceeds `CARRY_COMPRESSED`.
3. Causally detects the `2025..2026` major equity volatility shock(s) and `2026` crypto bear/compressed-carry regime without backward smoothing.

### Gate 2: `PM_CARRY_2YR_HOLDOUT` (Primary: `C3B_PM7_2021_EXISTING` at `STRESS_20BP`, `AutoRepay=true`, `RealizedOnly`)
ALL 4 conditions must hold simultaneously over `2025-01-01..2026-12-17`:
1. `Holdout Net CAGR > Holdout BIS Rf CAGR` (`ExRf > 0.0%`)
2. `Holdout Sharpe(Rf) >= 1.00`
3. `Holdout Max Drawdown <= 5.0%`
4. `Holdout ExTop3Days ExRf > 0.0%`
- **Pass**: `HOLDOUT_PASS`; **Any 1 Fail**: `PERMANENT_KILL`.
- **Pre-Registered Secondary Carry Diagnostics** (same single run; cannot rescue Primary):
  - `C3B_PM7_2021_EXISTING` at `MAKER_6BP`, `HYBRID_12BP`, `SEVERE_40BP`, AND under **`AutoRepay=true + IncludeUnrealizedInInt=true`** (`Band=$1,000` and `Band=$0`!)
  - `C2_PM3_TBILL_PARK`, `C3_PM10_TBILL_PARK`, `C1_PM3_NO_PARK` across `MAKER_6BP / HYBRID_12BP / STRESS_20BP` + `UnrealizedInt` stress, plus `2025` vs `2026` yearly breakdown.

### Gate 3: `MACRO_RP_PORTFOLIO_2YR_HOLDOUT` (Primary: `PORT_IVP_PM10` & `PORT_REGIME_HRP_PM10`, `1.0x` Unleveraged, Stress `20 bps RT` on ALL Sleeves)
Evaluated independently on BOTH `PORT_IVP_PM10` and `PORT_REGIME_HRP_PM10`; ALL 4 conditions must hold simultaneously over `2025-01-01..2026-12-17`:
1. `Holdout Stress CAGR > Holdout BIS Rf CAGR` (`ExRf > 0.0%`)
2. `Holdout Stress Sharpe(Rf) >= 0.60`
3. `Holdout Daily MDD <= 12.0%` (`|MDD| <= 12.0%`)
4. `Holdout ExTop3Days CAGR > 0.0%`
- **Pass**: `HOLDOUT_PASS`; **Any 1 Fail**: `PERMANENT_KILL`.
- **Pre-Registered Secondary Portfolio Diagnostics** (same single run; cannot rescue Primary):
  - `PORT_EW`, `PORT_IVP` (PM3), `PORT_HRP` (PM3 & PM10), `PORT_REGIME_HRP` (PM3), `PORT_PURE_TRADFI_HRP`, `PORT_PURE_TRADFI_REGIME_HRP`, `40bp Stress`, `1.25x`/`1.50x` sensitivity.
  - All 6 individual sleeves (`S1..S5`, `S6_PM3_REAL`, `S6_PM10_REAL`, `S2_STATIC_RP`) on `2025..2026`, `6x6` Holdout correlation matrix, exact `2025` vs `2026` yearly breakdown, and `Option B` fresh-cash `2025-01-01` sensitivity.

## 4. Operational Integrity Rules

1. Prove `TestDevParityExact <= 1e-12` against all 3 Dev result JSONs BEFORE fetching Holdout.
2. Fetch Holdout data (`2025-01-01..2026-12-17`) strictly into `/home/agent/.gemini/antigravity/scratch/parangsae/data/regime_portfolio_holdout/holdout_2025_2026/` with `manifest.json` SHA-256 verification and `0` warnings.
3. Verify this pre-registration SHA-256 and all 3 Dev manifest SHA-256s both pre-run and post-run.
4. Execute Holdout evaluation **ONCE** (refuse to re-run if `holdout_2yr_results.json` exists).
5. Never modify `parangsae` `main`, live daemons (`PID 2533209`, `PID 2541038`), any `dev_cache/`, `data/stock_tokens_*`, or `alpha_hunt*`.
