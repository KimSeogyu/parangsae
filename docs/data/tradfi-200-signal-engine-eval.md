# TradFi 200-Signal Hierarchical Engine Dev Evaluation Report

- Date: `2026-12-17`
- Branch: `feat/tradfi-200-signal-engine`
- Pre-registration spec: [2026-12-17-tradfi-200-signal-engine.md](../../research/prereg/2026-12-17-tradfi-200-signal-engine.md)
- Reproducible lever: [tradfi200_eval.sh](../../research/tools/tradfi200_eval.sh) (`crates/backtest/src/bin/tradfi200_eval.rs`) and `crates/backtest/src/bin/tradfi200_bench.rs`
- Holdout audit: `holdout_files = 0`, `max_ts_us = 1793491140000000 < 1793491200000000` (`2026-11-01T00:00:00Z`)

## 1. Summary and claim boundary

이 보고서는 200-신호 Binance TradFi 계층형 엔진(`184 alpha -> 7 families + 16 RuleFilter`)의 Dev 데이터 실측 결과와 성능 벤치마크를 기록한다.

핵심 결론은 세 가지다.

1. 아키텍처 검증은 통과했다. 실시간 스트리밍, 배치, 고속 스윕은 0-tick 비트 일치했고, 200개 신호 전체의 미래 열 변조 불변성, 크래시/재시작 멱등성, TLA+ TLC 트레이스 수용(`TRACE ACCEPTED`), 릴리스 파이프라인 레이턴시(e2e p50 `70.5 us`, 14,708 symbol-bars/s)가 실측으로 확인됐다.
2. 구조적 억제는 실측으로 효과가 컸다. 184-신호 단순 동등투표 대비 4단계 집계(충돌 감쇠 + Schmitt 데드밴드)는 92일 Binance 주식 퍼프 Dev에서 연간 회전율을 `1,096.3x`에서 `53.5x`로 20.5배 낮췄고, MDD를 `19.38%`에서 `3.43%`로, 수수료+슬리피지 비용을 `17.30%`에서 `0.92%`로 줄였다. Family 7 `RuleFilter`는 3x 레버리지 ETF(`SOXL/SOXS/KORU`)를 `6,624`건 전수 거부(`trades = 0`)했고, 일반 종목 MDD를 `5.29%`에서 `3.43%`로 낮췄다.
3. 실전 수익성 엣지는 현재 기본 가중치에서 검증되지 않았다. Stage A Yahoo 핵심 주식 12종목(2016~2026-10, `T = 2,471d`)은 Headline Sharpe `+0.46`, Stress `+0.35`, CPCV 15/15 경로 양수를 기록했으나 `DSR(N=202) = 0.002`로 통계 기준(`0.95`)에 크게 못 미친다. Stage A Yahoo 매크로/원자재 12종목(`T = 3,732d`, 펀딩 없음)은 Sharpe `-0.33`으로 비용에 잠식됐고, Stage B Binance 주식 퍼프 19종목 H1(`T = 92d`)은 Sharpe `-4.52`로 손실이었다. Stage B Binance 원자재 8종목 D1(`T = 304d`, 실측 4h 펀딩 포함)이 Headline `+9.04%` (Sharpe `+1.51`, MDD `1.60%`, Stress Sharpe `+1.45`)로 가장 양호했으나, `DSR(N=202) = 0.569`이고 금속 제외 시 거래 8건에 집중되어 표본이 작다.

**Claim boundary.** 이 저장소는 라이브 준비 판정을 내리지 않는다. 잠긴 Holdout(`>= 2026-11-01` TradFi, `>= 2025-10-01` 크립토)은 단 한 파일도 읽지 않았다(`holdout_files = 0`). 모든 Dev 결과는 구조 진단과 리서치 근거일 뿐 라이브 수익을 보장하지 않는다.

---

## 2. Held constants and methodology

모든 백테스트는 순수 고정소수점 정수(`i128` / `10^8` ticks)로 동작하는 `parangsae_backtest::tradfi200` 엔진과 `MultiSymbolRiskGate`를 통과했다.

- 초기 자본: `100,000 USDT` (`10_000_000_000_000` ticks)
- 체결 시점: 결정 시각 이후 다음 거래 가능 봉 시가(`open_time >= decision_ts && count > 0`, 룩어헤드 0)
- 비용 모델(`Costs` 명시, `Default` 없음): Headline `5 bps` taker fee + `2 bps` slippage per side (`14 bps` RT), Stress `5 + 5 bps` (`20 bps` RT), Binance 퍼프는 실측 `fundingRate`를 `funding_time + 60s` 가시성 지연으로 정산
- 포트폴리오 캡(`PortfolioCapConfig::tradfi_v1`): 총 Gross `<= 100%`, `CryptoProxy <= 25%`, `UsEquityBeta <= 40%`, `Commodities <= 40%`, `BroadIndex <= 100%`
- 사전 등록 3개 설정(파라미터 튜닝 없음): `C0_db020` (`entry = 0.20, exit = 0.10, delta = 0.15`), `C1_db015` (`0.15 / 0.075 / 0.15`), `C2_db025` (`0.25 / 0.125 / 0.15`)
- DSR 계산 기준: `N_gate = 202`, `V_ann = max(V, 0.25)`

---

## 3. Stage A: Yahoo RTH multi-year pre-validation (`< 2026-11-01`)

분모는 `"daily RTH close-to-close net, ddof1, sqrt252, T=<days_scored>"`이며 초기 `252` 거래일은 워밍업으로 제외했다. Yahoo 일봉에는 퍼프 펀딩과 테이커 오더플로우가 없으므로 Family 3(`NoFundingFeed`)과 Sub-cluster 5A(`NoOrderFlowFeed`)는 0 투표가 아니라 `Abstain`으로 제외된다.

### 3.1 Stage A1: Macro / Commodity / Index 12 (`2011-01..2026-10-30`, raw `3,984d`, scored `T = 3,732d`)

대상 종목: `SPY, QQQ, EWY, EWJ, GC_F, SI_F, CL_F, BZ_F, NG_F, HG_F, PL_F, PA_F`.

| Config | T (days) | Net Return | Sharpe (`sqrt252`) | MDD | Ann Turnover | Trades | Fees | Slippage | DSR (`N=202`) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `C0_db020_headline` (`5+2 bps`) | 3,732 | -27.35% | -0.33 | 36.90% | 31.5x | 4,898 | 20.25% | 8.10% | 0.000 |
| `C1_db015_headline` (`5+2 bps`) | 3,732 | -21.96% | -0.26 | 31.74% | 30.5x | 5,296 | 19.40% | 7.76% | 0.000 |
| `C2_db025_headline` (`5+2 bps`) | 3,732 | -19.82% | -0.26 | 28.47% | 23.8x | 3,335 | 16.80% | 6.72% | 0.000 |
| `C0_db020_stress` (`5+5 bps`) | 3,732 | -36.69% | -0.48 | 44.06% | 31.5x | 4,899 | 18.90% | 18.90% | 0.000 |

- **CPCV (`N = 6, k = 2`, 15 splits, purge `10d`, embargo `5d`):** primary median Sharpe `-0.31`, mean `-0.34`, min `-1.04`, IQR `[-0.61, +0.03]`, positive paths `26.7%` (4/15), worst-path MDD `28.41%`, train-selected median Sharpe `-0.27`.
- **Exact CSCV (`S = 16`, 12,870 splits, 3 configs, purge `10d`, embargo `5d`):** `PBO = 0.9459`, median logit `-1.099`, OOS negative fraction `94.0%`.
- **Primary limiter:** 15년간 누적 수수료+슬리피지 `28.35%`가 순손실(`-27.35%`)의 대부분을 설명한다. 펀딩 캐리(F3)가 없는 현물 매크로/원자재 일봉에서는 연 `24x~32x` 회전율을 상쇄할 총수익이 나오지 않았다.

### 3.2 Stage A2: Core Equities 12 (`2016-01..2026-10-30`, raw `2,723d`, scored `T = 2,471d`)

대상 종목: `AAPL, NVDA, TSLA, MSFT, GOOGL, AMZN, META, AMD, MU, INTC, XOM, XLE` (`SPY/QQQ` 벤치마크 참조).

| Config | T (days) | Net Return | Sharpe (`sqrt252`) | MDD | Ann Turnover | Trades | Fees | Slippage | DSR (`N=202`) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `C0_db020_headline` (`5+2 bps`) | 2,471 | +26.51% | +0.46 | 8.45% | 21.4x | 3,516 | 13.10% | 5.24% | 0.002 |
| `C1_db015_headline` (`5+2 bps`) | 2,471 | +2.62% | +0.07 | 20.09% | 30.0x | 5,608 | 16.17% | 6.47% | 0.000 |
| `C2_db025_headline` (`5+2 bps`) | 2,471 | +7.76% | +0.19 | 11.22% | 13.7x | 1,889 | 7.92% | 3.17% | 0.000 |
| `C0_db020_stress` (`5+5 bps`) | 2,471 | +18.92% | +0.35 | 8.77% | 21.5x | 3,516 | 12.62% | 12.62% | 0.001 |

- **CPCV (`N = 6, k = 2`, 15 splits, purge `10d`, embargo `5d`):** primary median Sharpe `+0.45`, mean `+0.47`, min `+0.03`, IQR `[+0.37, +0.52]`, positive paths `100.0%` (15/15), worst-path MDD `9.98%`, train-selected median Sharpe `+0.45`.
- **Exact CSCV (`S = 16`, 12,870 splits, 3 configs, purge `10d`, embargo `5d`):** `PBO = 0.2850`, median logit `+1.099`, OOS negative fraction `16.0%`.
- **Diagnosis:** `C0`는 10년 15개 CPCV 경로 모두 양수 Sharpe와 낮은 MDD(`8.45%`)를 유지했다. 그러나 데드밴드 `0.15`에서 수익과 MDD가 크게 흔들렸고(`+2.62%`, MDD `20.09%`), `PBO = 0.2850`은 목표(`<= 0.20`)를 넘겼다. 수수료+슬리피지 `18.34%`를 감안하면 순 Sharpe `+0.46`은 `N_gate = 202` DSR 기준에 미달한다.

### 3.3 Collinearity collapse audit (`184 -> 7` Effective Rank)

Jacobi 대칭 고유값 분해로 활성 원시 알파 신호 행렬과 Stage-1 축약 패밀리 행렬의 스펙트럼을 비교했다. Yahoo에서는 F3이 전부 `Abstain`이므로 활성 패밀리는 `d = 6`이다.

| Universe | Obs | Raw Active `d` | Raw `r_eff` (`r_eff/d`) | Raw `PR` | Raw `|corr|` (mean / med / p95) | Fam `d` | Fam `r_eff` (`r_eff/d`) | Fam `PR` | Fam `|corr|` (mean / med / p95) |
| --- | ---: | ---: | ---: | ---: | --- | ---: | ---: | ---: | --- |
| Stage A1 Macro 12 | 4,065 | 109 | 26.55 (24.4%) | 9.23 | 0.229 / 0.152 / 0.684 | 6 | 3.97 (66.1%) | 3.02 | 0.350 / 0.397 / 0.736 |
| Stage A2 Equities 12 | 4,236 | 100 | 20.46 (20.5%) | 7.53 | 0.270 / 0.205 / 0.710 | 6 | 3.64 (60.6%) | 2.71 | 0.398 / 0.513 / 0.799 |

- **Finding:** 원시 신호의 유효 차원 비율은 `20.5%~24.4%`로 높은 공선성을 보였다. Stage-1 서브클러스터 평균 축약 후 유효 차원 비율은 `60.6%~66.1%`로 약 `2.7x~3.0x` 개선됐다.
- **Honest gap:** 축약 후 패밀리 간 중앙값 `|corr|`는 `0.397`(매크로)과 `0.513`(주식)으로 사전 기대치(`< 0.35`)보다 높았다. 추세(F0), 변동성 방향성 오버레이(F1), 방향성 거래량/DC(F5)가 강한 추세 구간에서 같은 부호를 공유하기 때문이다.

---

## 4. Stage B: Binance TradFi Dev validation (`<= 2026-10-31`)

분모는 `"daily 00:00Z net, ddof1, sqrt365, T=<days_scored>"`이며 실측 `fundingRate`를 정산한다.

### 4.1 Stage B1: 19 tokenized-stock perpetuals (`2026-08-01..2026-10-31`, `T = 92d`, H1 primary)

대상: `data/ts_arena/raw/` 19개 단일주식 퍼프(`AAPL, AMD, AMZN, AVGO, COIN, CRCL, GOOGL, HOOD, INTC, META, MSFT, MSTR, MU, NVDA, ORCL, PLTR, SNDK, SPCX, TSLA`) + 매칭 `*BUSDT` 현물 페어 + 8h 펀딩. 1분봉 원본에서 H1/H4/D1으로 리샘플링했다.

| Config | T (days) | Net Return | Sharpe (`sqrt365`) | MDD | Ann Turnover | Trades | Fees | Slippage | Funding | DSR (`N=202`) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `B1_C0_db020_headline` | 92 | -3.43% | -4.52 | 3.43% | 53.5x | 160 | 0.66% | 0.26% | +0.01% | 0.000 |
| `B1_C1_db015_headline` | 92 | -2.66% | -3.17 | 3.85% | 112.3x | 458 | 1.40% | 0.56% | +0.01% | 0.005 |
| `B1_C2_db025_headline` | 92 | -0.55% | -1.44 | 0.73% | 26.7x | 55 | 0.34% | 0.13% | +0.01% | 0.085 |
| `B1_C0_db020_stress` | 92 | -3.81% | -4.82 | 3.81% | 53.6x | 160 | 0.65% | 0.65% | +0.01% | 0.000 |

- **3x Leveraged ETF exclusion (`SignalId(199)`):** `SOXLUSDT, SOXSUSDT, KORUUSDT` 92일 H1 평가에서 **`vetoes = 6,624`, `trades = 0`**으로 100% 차단됐다.

### 4.2 Stage B1 mandatory ablations (vs `B1_C0_db020_headline`)

| Ablation | Net Return | Delta Ret | Sharpe (`sqrt365`) | Delta SR | MDD | Ann Turnover | Trades | Fees+Slip |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Baseline `B1_C0_db020_headline` | -3.43% | 0.00% | -4.52 | 0.00 | 3.43% | 53.5x | 160 | 0.92% |
| `LCPO` (drop `COIN/CRCL/HOOD/MSTR`) | -2.54% | +0.89% | -4.81 | -0.29 | 2.54% | 50.5x | 158 | 0.87% |
| `LOCO` (drop Tech/Semi) | -0.60% | +2.83% | -1.99 | +2.53 | 0.60% | 1.8x | 2 | 0.03% |
| `LOCO` (drop Non-Tech `TSLA/SPCX`) | -2.19% | +1.24% | -4.81 | -0.29 | 2.19% | 51.9x | 157 | 0.90% |
| `Ex-Top-3-Day` | -3.74% | -0.31% | -5.02 | -0.50 | 3.74% | 0.0x | 160 | 0.92% |
| `RuleFilter OFF` (Family 7 disabled) | -4.00% | -0.57% | -4.72 | -0.20 | 5.29% | 108.5x | 403 | 1.86% |
| `Raw 184-Vote` (No Conflict/Deadband) | -15.77% | -12.34% | -4.17 | +0.35 | 19.38% | 1,096.3x | 20,936 | 17.30% |
| `FillDelay +1m` (real 1m open shift) | -2.63% | +0.80% | -4.74 | -0.22 | 2.63% | 53.1x | 156 | 0.92% |
| `FillDelay +5m` (real 1m open shift) | -2.85% | +0.58% | -4.51 | +0.01 | 2.85% | 51.0x | 153 | 0.88% |
| `FillDelay +15m` (real 1m open shift) | -1.93% | +1.50% | -3.86 | +0.66 | 1.94% | 43.1x | 131 | 0.74% |

- **Diagnosis:** 92일 H1 단일주식 퍼프 Dev에서는 순수 비용(`0.92%`)보다 시그널 자체의 방향성 휩쏘(`-2.5%`)가 손실의 주원인이었다. 반면 아키텍처 방어 계층의 효용은 극명했다. `Raw 184-Vote` 대비 4단계 집계는 회전율을 `20.5x` 낮추고 손실을 `12.34 pp`, MDD를 `15.95 pp` 줄였다. `RuleFilter`를 끄면 거래 횟수가 `2.5x`, MDD가 `+1.86 pp` 악화됐다.

### 4.3 Stage B2: Binance metals & energy Dev (`<= 2026-10-31`)

데이터 출처: `data/scout_probe/raw/` (`XAUUSDT` 1h + 4h 펀딩) 및 `data/paper_lab/vision/futures/um/monthly/` (`XAU, XAG, XPT, XPD, CL, BZ, NATGAS, COPPER` D1 + 4h 펀딩).

| Dataset / Ablation | T (days) | Net Return | Sharpe (`sqrt365`) | MDD | Ann Turnover | Trades | Fees+Slip | Funding | DSR (`N=202`) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `B2_XAU_1h_Full` (`2026-01..10`) | 304 | +0.19% | +0.20 | 1.12% | 10.6x | 114 | 0.62% | +0.06% | 0.142 |
| `B2_XAU_1h_Mature` (`2026-04..10`) | 214 | -0.43% | -0.54 | 1.11% | 11.2x | 111 | 0.46% | +0.04% | 0.066 |
| `B2_Commodities8_D1_Head` (`5+2 bps`) | 304 | +9.04% | +1.51 | 1.60% | 14.2x | 62 | 0.86% | +1.17% | 0.569 |
| `B2_Commodities8_D1_Stress` (`5+5 bps`) | 304 | +8.65% | +1.45 | 1.62% | 14.2x | 62 | 1.22% | +1.17% | 0.536 |
| `B2_LOCO_DropMetals` (Energy+Cu only) | 240 | +7.26% | +1.55 | 0.09% | 3.8x | 8 | 0.18% | +0.35% | 0.621 |
| `B2_LOCO_DropEnergy` (Metals only) | 304 | +1.23% | +0.54 | 1.60% | 9.1x | 40 | 0.53% | +0.40% | 0.230 |

- **Diagnosis:** 단일 종목 `XAUUSDT` 1h는 Q1 출시 구간 제거 후(`2026-04..10`) `-0.43%`로 엣지가 없었다. 반면 8종목 원자재 D1 바스켓은 실측 4h 펀딩(`+1.17%`)과 교차자산/페어 시그널이 결합되며 Headline `+9.04%` (Sharpe `+1.51`, MDD `1.60%`), Stress `+8.65%` (Sharpe `+1.45`)를 기록했다. 다만 LOCO 분해에서 수익의 상당 부분(`+7.26%`)이 에너지/구리 8건 거래에 집중됐고 `DSR(N=202) = 0.569 < 0.95`이므로, 현재 단계에서 Holdout 개봉이나 라이브 승격 근거로는 부족하다.

---

## 5. Release benchmark (`benchmark-checklist`)

- Command: `sto-heavy -- cargo run --release -p parangsae-backtest --bin tradfi200_bench`
- Build profile: `--release` with `overflow-checks = true` (workspace `Cargo.toml`)
- Host environment: `8` CPU cores, load average `0.24, 0.44, 0.56`
- Workload: 10 symbols (`NVDA, AAPL, MSFT, AMZN, TSLA, COIN, MSTR, XAU, XAG, CL`), 160 warmup bars + 300 measured bars = `3,010` symbol-bars per run, 1 unmeasured warmup round + 5 alternating rounds (`A, B, A, B, ...`).

| Suite | p50 (ns/sym-bar) | p50 Range (5 runs) | p99 (ns) | p99.9 (ns) | Throughput (sym-bars/s) | Errors | Deterministic Checksum |
| --- | ---: | --- | ---: | ---: | ---: | ---: | --- |
| `micro_signals_regime` (`evaluate_all_200_into` + `RthRegimeClassifier`) | 63,495 ns | 63,466..63,595 ns | 72,738 ns | 78,894 ns | 16,386 (16,365..16,392) | 0 | `0xd8503429453d6d56` |
| `e2e_full_pipeline` (`CausalFrame` -> 200 signals -> Regime -> Strategy -> Portfolio -> `MultiSymbolRiskGate`) | 69,851 ns | 69,771..69,930 ns | 76,197 ns | 76,788 ns | 14,815 (14,791..14,827) | 0 | `0x02e4770c1d457a56` |

- **Work verification:** 매 라운드 `active_votes = 318,397`, `abstain_votes = 235,443`, `vetoes = 933`, `conflicts = 1,023`, `trades = 50`, `errors = 0`, 5라운드 체크섬 비트 일치.
- **Limiter (`Why not double?`):** `micro_signals_regime`이 전체 e2e 레이턴시의 **90%**(`63.5 us / 69.9 us`, 신호당 약 `317 ns`)를 차지한다. 병목은 단일 코어 CPU의 `FeatureSlab` 롤링 윈도우 추출(`libm::log`, `libm::sqrt`, `libm::tanh` over 256-bar windows)이다. Stage 1-4 정수 집계, SHA-256 `decision_key`, 포트폴리오 캡, `MultiSymbolRiskGate`, 체결 회계의 합산 오버헤드는 `6.4 us` (`10%`)에 불과하다.

---

## 6. Formal verification and invariant tests

- **TLA+ Trace Validation (`crates/backtest/tests/signal_agg_tlc_trace.rs` -> `specs/tla/signals/signal-trace-check.sh`):**
  - 9-scenario real `TradFi200Engine` trace (`Commit`, `DuplicateReplay`, `RuleVeto`, `SessionClosed`, `RegimeStandDown`, `InsufficientFamilies`, `SignalConflict`, `HoldDeadband`, `CommitHoldAck` + `CrashReplayAfterCommit`): **`TRACE ACCEPTED`** (`lines = 37`, `distinct_states = 13,096`, `max_seq = 8`).
  - Live 15-bar 200-signal streaming engine trace: **`TRACE ACCEPTED`** (`lines = 61`, `distinct_states = 21,858`, `max_seq = 15`).
  - Planted veto-bypass negative trace: **`TRACE REJECTED`** (exit `1`, able-to-fail confirmed).
- **Parity, causality, idempotency, WAL (`crates/backtest/tests/tradfi200_parity_and_invariants.rs`):**
  - Live streaming vs `run_batch` vs fast multi-config `run_sweep`: 0-tick bit-exact parity across all 200 signals, `RegimeVerdict`, `StrategyDecision`, `decision_key`, portfolio allocations, fills, and equity.
  - Full-column future-mutation prefix invariance across all 200 signals through risk/execution.
  - `TradFi200PaperSession` crash/restart WAL recovery + duplicate bar replay (`duplicate_suppressed == true`, `0` duplicate orders, `0` duplicate WAL rows).
  - `AsyncWalSink` ordering, explicit `flush()`, `Drop` drain, and non-blocking `try_write_line` drop accounting.
  - Dual Holdout path and timestamp fence refusal.
