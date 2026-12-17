# TradFi 200-Signal Hierarchical Engine Dev Evaluation Report

- Date: `2026-12-17`
- Branch: `feat/hardening-recovery-jitter-live`
- Pre-registration spec: [2026-12-17-tradfi-200-signal-engine.md](../../research/prereg/2026-12-17-tradfi-200-signal-engine.md)
- Reproducible lever: [tradfi200_eval.sh](../../research/tools/tradfi200_eval.sh) (`crates/backtest/src/bin/tradfi200_eval.rs`) and `crates/backtest/src/bin/tradfi200_bench.rs`
- Holdout audit: `holdout_files = 0`, `max_ts_us = 1793491140000000 < 1793491200000000` (`2026-11-01T00:00:00Z`)

## 1. Summary and claim boundary

이 보고서는 200-신호 Binance TradFi 계층형 엔진(`184 alpha -> 7 families + 16 RuleFilter`)의 Dev 데이터 실측 결과와 성능 벤치마크를 기록한다. 이번 재측정은 `tradfi200_eval.rs`의 교차자산 지름길을 제거하고 실제 인과 `cluster_dispersion_ratio_bps`(`SignalId(191)`), 9개 구별된 `xsec_rank_ticks[0..9]`(`er_mom20`, `lowvol20`, `SignalId(95)` 활성 72h 펀딩 랭크 포함), 8개 구별된 `pair_spread_z_ticks[0..8]`(`mr` 레벨 z-score와 `mom20` 모멘텀 z-score 분리)을 반영했다.

핵심 결론은 다음과 같다.

1. 아키텍처 검증은 통과했다. 실시간 스트리밍, 배치, 고속 스윕은 0-tick 비트 일치했고, 200개 신호 전체와 교차자산 스냅샷의 미래 열 변조 불변성, 크래시/재시작 멱등성, TLA+ TLC 트레이스 수용(`TRACE ACCEPTED`), 릴리스 파이프라인 레이턴시(e2e p50 `69.9 us`, 14,815 symbol-bars/s)가 실측으로 확인됐다.
2. 구조적 억제는 실측으로 효과가 컸다. 184-신호 단순 동등투표 대비 4단계 집계(충돌 감쇠 + Schmitt 데드밴드)는 92일 Binance 주식 퍼프 Dev에서 연간 회전율을 `1,100.7x`에서 `56.6x`로 19.4배 낮췄고, MDD를 `19.05%`에서 `3.69%`로, 수수료+슬리피지 비용을 `17.39%`에서 `0.97%`로 줄였다. Family 7 `RuleFilter`는 3x 레버리지 ETF(`SOXL/SOXS/KORU`)를 `6,624`건 전수 거부(`trades = 0`)했고, 일반 종목 MDD를 `4.90%`에서 `3.69%`로 낮췄다.
3. 실전 수익성 엣지는 현재 기본 가중치에서 검증되지 않았다. Stage A Yahoo 핵심 주식 12종목(2016~2026-10, `T = 2,471d`)은 Headline Sharpe `+0.44`, Stress `+0.32`, CPCV 14/15 경로 양수를 기록했으나 `DSR(N=202) = 0.001`로 통계 기준(`0.95`)에 크게 못 미친다. Stage A Yahoo 매크로/원자재 12종목(`T = 3,732d`, 펀딩 없음)은 교차자산 수정 후 손실이 `-27.35%`에서 `-3.00%`(Sharpe `-0.04`, MDD `12.42%`)로 크게 줄었으나 여전히 비용(`16.98%`)을 넘지 못했다. Stage B Binance 주식 퍼프 19종목 H1(`T = 92d`)은 Sharpe `-4.15`로 손실이었다. Stage B Binance 원자재 8종목 D1(`T = 304d`, 실측 4h 펀딩과 `SignalId(95)` 포함)이 Headline `+11.37%` (Sharpe `+1.81`, MDD `1.60%`, Stress Sharpe `+1.75`)로 가장 양호했으나 `DSR(N=202) = 0.733 < 0.95`이고 에너지/구리 거래 15건에 수익이 집중되어 표본이 작다.

**Claim boundary.** 이 저장소는 라이브 준비 판정을 내리지 않는다. 잠긴 Holdout(`>= 2026-11-01` TradFi, `>= 2025-10-01` 크립토)은 단 한 파일도 읽지 않았다(`holdout_files = 0`). 모든 Dev 결과는 구조 진단과 리서치 근거일 뿐 라이브 수익을 보장하지 않는다.

---

## 2. Held constants and methodology

모든 백테스트는 순수 고정소수점 정수(`i128` / `10^8` ticks)로 동작하는 `parangsae_backtest::tradfi200` 엔진과 `MultiSymbolRiskGate`를 통과했다.

- 초기 자본: `100,000 USDT` (`10_000_000_000_000` ticks)
- 체결 시점: 결정 시각 이후 다음 거래 가능 봉 시가(`open_time >= decision_ts && count > 0`, 룩어헤드 0)
- 비용 모델(`Costs` 명시, `Default` 없음): Headline `5 bps` taker fee + `2 bps` slippage per side (`14 bps` RT), Stress `5 + 5 bps` (`20 bps` RT), Binance 퍼프는 실측 `fundingRate`를 `funding_time + 60s` 가시성 지연으로 정산
- 포트폴리오 캡(`PortfolioCapConfig::tradfi_v1`): 총 Gross `<= 100%`, `CryptoProxy <= 25%`, `UsEquityBeta <= 40%`, `Commodities <= 40%`, `BroadIndex <= 100%`
- 사전 등록 3개 설정(파라미터 튜닝 없음): `C0_db020` (`entry = 0.20, exit = 0.10, delta = 0.15`), `C1_db015` (`0.15 / 0.075 / 0.15`), `C2_db025` (`0.25 / 0.125 / 0.15`)
- 교차자산 스냅샷(`attach_causal_cross_asset_d1`): 모든 지표는 `available_ts <= close_ts_us` 조건으로만 계산한다. `cluster_dispersion_ratio_bps`는 당일 활성 1d 로그수익률 횡단면 표준편차를 직전 20~60일 중앙값으로 나눈 비율(bps)이다. `xsec_rank_ticks[0..9]`는 `[mom5, mom20, mom60, mom20_ex5, rev1, rev3, er_mom20, lowvol20, fund72h]`를 각각 독립 계산하며, `fund72h`는 `0.00%` 정체와 `SpecialDividend`(`interval=1` 또는 시 정각 `+0.5s..=+2.5s` 음수 펀딩)를 제외한 활성 연환산 펀딩 평균을 랭크한다. `pair_spread_z_ticks[0..8]`는 `mr` 슬롯에 레벨 z-score, `mom20` 슬롯(`[2]`, `[7]`)에 20일 스프레드 변화율 RMS 정규화 모멘텀 z-score를 공급한다.
- DSR 계산 기준: `N_gate = 202`, `V_ann = max(V, 0.25)`

---

## 3. Stage A: Yahoo RTH multi-year pre-validation (`< 2026-11-01`)

분모는 `"daily RTH close-to-close net, ddof1, sqrt252, T=<days_scored>"`이며 초기 `252` 거래일은 워밍업으로 제외했다. Yahoo 일봉에는 퍼프 펀딩과 테이커 오더플로우가 없으므로 Family 3(`NoFundingFeed`, `SignalId(95)` 포함)과 Sub-cluster 5A(`NoOrderFlowFeed`)는 0 투표가 아니라 `Abstain`으로 제외된다.

### 3.1 Stage A1: Macro / Commodity / Index 12 (`2011-01..2026-10-30`, raw `3,984d`, scored `T = 3,732d`)

대상 종목: `SPY, QQQ, EWY, EWJ, GC_F, SI_F, CL_F, BZ_F, NG_F, HG_F, PL_F, PA_F`.

| Config | T (days) | Net Return | Sharpe (`sqrt252`) | MDD | Ann Turnover | Trades | Fees | Slippage | DSR (`N=202`) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `C0_db020_headline` (`5+2 bps`) | 3,732 | -3.00% | -0.04 | 12.42% | 17.3x | 2,645 | 12.13% | 4.85% | 0.000 |
| `C1_db015_headline` (`5+2 bps`) | 3,732 | -29.32% | -0.32 | 41.06% | 38.3x | 6,782 | 25.01% | 10.00% | 0.000 |
| `C2_db025_headline` (`5+2 bps`) | 3,732 | -15.40% | -0.20 | 22.87% | 23.2x | 3,203 | 16.51% | 6.61% | 0.000 |
| `C0_db020_stress` (`5+5 bps`) | 3,732 | -9.36% | -0.18 | 13.97% | 17.6x | 2,649 | 11.66% | 11.66% | 0.000 |

- **CPCV (`N = 6, k = 2`, 15 splits, purge `10d`, embargo `5d`).** primary median Sharpe `-0.07`, mean `-0.06`, min `-0.56`, IQR `[-0.42, +0.23]`, positive paths `33.3%` (5/15), worst-path MDD `16.40%`, train-selected median Sharpe `-0.36`.
- **Exact CSCV (`S = 16`, 12,870 splits, 3 configs, purge `10d`, embargo `5d`).** `PBO = 0.6733`, median logit `+0.000`, OOS negative fraction `83.2%`.
- **Primary limiter.** 실제 분산 충격 차단과 페어/횡단면 랭크 분리로 `C0` 연간 회전율이 `31.5x`에서 `17.3x`로 줄고 손실이 `-27.35%`에서 `-3.00%`로 개선됐지만, 15년 누적 수수료+슬리피지 `16.98%`를 상쇄할 총수익이 부족했다.

### 3.2 Stage A2: Core Equities 12 (`2016-01..2026-10-30`, raw `2,723d`, scored `T = 2,471d`)

대상 종목: `AAPL, NVDA, TSLA, MSFT, GOOGL, AMZN, META, AMD, MU, INTC, XOM, XLE` (`SPY/QQQ` 벤치마크 참조).

| Config | T (days) | Net Return | Sharpe (`sqrt252`) | MDD | Ann Turnover | Trades | Fees | Slippage | DSR (`N=202`) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `C0_db020_headline` (`5+2 bps`) | 2,471 | +23.32% | +0.44 | 8.32% | 21.5x | 3,395 | 12.76% | 5.10% | 0.001 |
| `C1_db015_headline` (`5+2 bps`) | 2,471 | +12.29% | +0.21 | 11.57% | 30.2x | 5,370 | 17.33% | 6.93% | 0.000 |
| `C2_db025_headline` (`5+2 bps`) | 2,471 | +13.33% | +0.31 | 7.36% | 14.3x | 2,000 | 8.12% | 3.25% | 0.000 |
| `C0_db020_stress` (`5+5 bps`) | 2,471 | +15.92% | +0.32 | 8.94% | 21.6x | 3,395 | 12.30% | 12.30% | 0.000 |

- **CPCV (`N = 6, k = 2`, 15 splits, purge `10d`, embargo `5d`).** primary median Sharpe `+0.50`, mean `+0.45`, min `-0.04`, IQR `[+0.19, +0.59]`, positive paths `93.3%` (14/15), worst-path MDD `8.32%`, train-selected median Sharpe `+0.49`.
- **Exact CSCV (`S = 16`, 12,870 splits, 3 configs, purge `10d`, embargo `5d`).** `PBO = 0.7016`, median logit `+0.000`, OOS negative fraction `15.5%`.
- **Diagnosis.** `C0`, `C1`, `C2` 세 설정 모두 양수 수익과 `7.36%~11.57%`의 낮은 MDD를 기록했다. 그러나 세 설정 간 성과 차이가 좁혀지면서 분할별 상대 순위 역전이 잦아져 `PBO = 0.7016`이 목표(`<= 0.20`)를 넘겼다. 수수료+슬리피지 `17.86%`를 감안하면 순 Sharpe `+0.44`는 `N_gate = 202` DSR 기준(`0.95`)에 미달한다.

### 3.3 Collinearity collapse audit (`184 -> 7` Effective Rank)

Jacobi 대칭 고유값 분해로 활성 원시 알파 신호 행렬과 Stage-1 축약 패밀리 행렬의 스펙트럼을 비교했다. Yahoo에서는 F3이 전부 `Abstain`이므로 활성 패밀리는 `d = 6`이다.

| Universe | Obs | Raw Active `d` | Raw `r_eff` (`r_eff/d`) | Raw `PR` | Raw `|corr|` (mean / med / p95) | Fam `d` | Fam `r_eff` (`r_eff/d`) | Fam `PR` | Fam `|corr|` (mean / med / p95) |
| --- | ---: | ---: | ---: | ---: | --- | ---: | ---: | ---: | --- |
| Stage A1 Macro 12 | 4,065 | 109 | 27.45 (25.2%) | 9.41 | 0.224 / 0.145 / 0.681 | 6 | 3.99 (66.5%) | 3.06 | 0.341 / 0.367 / 0.736 |
| Stage A2 Equities 12 | 4,236 | 100 | 21.01 (21.0%) | 7.65 | 0.266 / 0.197 / 0.709 | 6 | 3.64 (60.7%) | 2.72 | 0.396 / 0.513 / 0.799 |

- **Finding.** 중복 `xsec_rank`/`pair_spread_z` 슬롯을 분리한 결과 원시 유효 차원이 매크로 `26.55 -> 27.45` (`25.2%`), 주식 `20.46 -> 21.01` (`21.0%`)로 늘었다. Stage-1 서브클러스터 평균 축약 후 유효 차원 비율은 `60.7%~66.5%`로 약 `2.6x~2.9x` 개선됐다.
- **Honest gap.** 축약 후 패밀리 간 중앙값 `|corr|`는 `0.367`(매크로)과 `0.513`(주식)으로 사전 기대치(`< 0.35`)보다 높다. 추세(F0), 변동성 방향성 오버레이(F1), 방향성 거래량/DC(F5)가 강한 추세 구간에서 같은 부호를 공유하기 때문이다.

---

## 4. Stage B: Binance TradFi Dev validation (`<= 2026-10-31`)

분모는 `"daily 00:00Z net, ddof1, sqrt365, T=<days_scored>"`이며 실측 `fundingRate`를 정산한다.

### 4.1 Stage B1: 19 tokenized-stock perpetuals (`2026-08-01..2026-10-31`, `T = 92d`, H1 primary)

대상: `data/ts_arena/raw/` 19개 단일주식 퍼프(`AAPL, AMD, AMZN, AVGO, COIN, CRCL, GOOGL, HOOD, INTC, META, MSFT, MSTR, MU, NVDA, ORCL, PLTR, SNDK, SPCX, TSLA`) + 매칭 `*BUSDT` 현물 페어 + 8h 펀딩. 1분봉 원본에서 H1/H4/D1으로 리샘플링했다.

| Config | T (days) | Net Return | Sharpe (`sqrt365`) | MDD | Ann Turnover | Trades | Fees | Slippage | Funding | DSR (`N=202`) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `B1_C0_db020_headline` | 92 | -3.69% | -4.15 | 3.69% | 56.6x | 170 | 0.69% | 0.28% | +0.01% | 0.000 |
| `B1_C1_db015_headline` | 92 | -2.07% | -2.53 | 3.50% | 109.6x | 450 | 1.37% | 0.55% | +0.02% | 0.029 |
| `B1_C2_db025_headline` | 92 | -1.24% | -3.17 | 1.24% | 31.0x | 72 | 0.39% | 0.15% | +0.01% | 0.003 |
| `B1_C0_db020_stress` | 92 | -4.09% | -4.44 | 4.09% | 56.7x | 170 | 0.69% | 0.69% | +0.01% | 0.000 |

- **3x Leveraged ETF exclusion (`SignalId(199)`).** `SOXLUSDT, SOXSUSDT, KORUUSDT` 92일 H1 평가에서 **`vetoes = 6,624`, `trades = 0`**으로 100% 차단됐다.

### 4.2 Stage B1 mandatory ablations (vs `B1_C0_db020_headline`)

| Ablation | Net Return | Delta Ret | Sharpe (`sqrt365`) | Delta SR | MDD | Ann Turnover | Trades | Fees+Slip |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Baseline `B1_C0_db020_headline` | -3.69% | 0.00% | -4.15 | 0.00 | 3.69% | 56.6x | 170 | 0.97% |
| `LCPO` (drop `COIN/CRCL/HOOD/MSTR`) | -2.21% | +1.47% | -3.89 | +0.25 | 2.44% | 51.1x | 174 | 0.89% |
| `LOCO` (drop Tech/Semi) | -0.62% | +3.07% | -1.89 | +2.25 | 0.82% | 3.6x | 8 | 0.06% |
| `LOCO` (drop Non-Tech `TSLA/SPCX`) | -2.16% | +1.53% | -3.43 | +0.71 | 2.23% | 49.6x | 157 | 0.86% |
| `Ex-Top-3-Day` | -4.22% | -0.53% | -4.90 | -0.75 | 4.22% | 0.0x | 170 | 0.97% |
| `RuleFilter OFF` (Family 7 disabled) | -3.48% | +0.21% | -3.60 | +0.55 | 4.90% | 123.3x | 449 | 2.14% |
| `Raw 184-Vote` (No Conflict/Deadband) | -15.37% | -11.68% | -4.11 | +0.04 | 19.05% | 1,100.7x | 20,935 | 17.39% |
| `FillDelay +1m` (real 1m open shift) | -2.78% | +0.91% | -3.93 | +0.21 | 2.78% | 48.8x | 142 | 0.84% |
| `FillDelay +5m` (real 1m open shift) | -2.72% | +0.96% | -3.93 | +0.21 | 2.72% | 48.5x | 146 | 0.84% |
| `FillDelay +15m` (real 1m open shift) | -2.13% | +1.56% | -3.63 | +0.51 | 2.28% | 44.4x | 132 | 0.77% |

- **Diagnosis.** 92일 H1 단일주식 퍼프 Dev에서는 순수 비용(`0.97%`)보다 시그널 자체의 방향성 휩쏘(`-2.7%`)가 손실의 주원인이다. 반면 아키텍처 방어 계층의 억제 효과는 일관적이다. `Raw 184-Vote` 대비 4단계 집계는 회전율을 `19.4x` 낮추고 손실을 `11.68 pp`, MDD를 `15.36 pp` 줄였다. `RuleFilter`를 끄면 거래 횟수가 `2.6x`(`170 -> 449`), 회전율이 `2.2x`(`56.6x -> 123.3x`), MDD가 `+1.21 pp`(`3.69% -> 4.90%`) 악화됐다.

### 4.3 Stage B2: Binance metals & energy Dev (`<= 2026-10-31`)

데이터 출처: `data/scout_probe/raw/` (`XAUUSDT` 1h + 4h 펀딩) 및 `data/paper_lab/vision/futures/um/monthly/` (`XAU, XAG, XPT, XPD, CL, BZ, NATGAS, COPPER` D1 + 4h 펀딩).

| Dataset / Ablation | T (days) | Net Return | Sharpe (`sqrt365`) | MDD | Ann Turnover | Trades | Fees+Slip | Funding | DSR (`N=202`) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `B2_XAU_1h_Full` (`2026-01..10`) | 304 | +0.19% | +0.20 | 1.12% | 10.6x | 114 | 0.62% | +0.06% | 0.142 |
| `B2_XAU_1h_Mature` (`2026-04..10`) | 214 | -0.43% | -0.54 | 1.11% | 11.2x | 111 | 0.46% | +0.04% | 0.066 |
| `B2_Commodities8_D1_Head` (`5+2 bps`) | 304 | +11.37% | +1.81 | 1.60% | 14.4x | 61 | 0.89% | +1.11% | 0.733 |
| `B2_Commodities8_D1_Stress` (`5+5 bps`) | 304 | +10.97% | +1.75 | 1.62% | 14.4x | 61 | 1.27% | +1.11% | 0.701 |
| `B2_LOCO_DropMetals` (Energy+Cu only) | 240 | +8.18% | +1.71 | 0.60% | 4.7x | 15 | 0.23% | +0.72% | 0.730 |
| `B2_LOCO_DropEnergy` (Metals only) | 304 | +3.02% | +1.04 | 1.60% | 10.8x | 46 | 0.64% | +0.39% | 0.377 |

- **Diagnosis.** 단일 종목 `XAUUSDT` 1h는 Q1 출시 구간 제거 후(`2026-04..10`) `-0.43%`로 엣지가 없었다. 반면 8종목 원자재 D1 바스켓은 실측 4h 펀딩(`+1.11%`), 활성 펀딩 횡단면 랭크(`SignalId(95)`), 구별된 페어 스프레드(`mr` / `mom20`)가 결합되며 Headline `+11.37%` (Sharpe `+1.81`, MDD `1.60%`), Stress `+10.97%` (Sharpe `+1.75`)로 개선됐고, 금속 단독 LOCO도 `+1.23%`(Sharpe `+0.54`)에서 `+3.02%`(Sharpe `+1.04`)로 개선됐다. 다만 에너지/구리 15건 거래에 `+8.18%`가 집중되어 있고 `DSR(N=202) = 0.733 < 0.95`이므로, 현재 단계에서 Holdout 개봉이나 라이브 승격 근거로는 부족하다.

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
