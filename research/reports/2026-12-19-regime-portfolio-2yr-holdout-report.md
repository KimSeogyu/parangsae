# 레짐판독기 + Binance PM 펀딩 캐리 + 멀티 리스크 프리미엄 포트폴리오 2년 Holdout 단판 보고서

> [!CAUTION]
> **최종 판결 (Binding One-Shot 2-Year Holdout `2025-01-01..2026-12-17`)**: 사전등록([prereg-regime-portfolio-2yr-holdout-2026-12-19.md](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/prereg-regime-portfolio-2yr-holdout-2026-12-19.md), SHA-256 `ef693251...`) 기준 **3개 1차 본선 게이트 전부 `PERMANENT_KILL`**입니다. 기준 완화나 파라미터 재튜닝은 금지되며, 원인과 실제 작동한 축(TradFi 리스크 패리티 및 변동성 레짐 탐지)을 분리해 다음 행동을 정리합니다.

---

## 1. 핵심 요약 (1차 본선 게이트 최종 판결)

모든 숫자는 미개봉 2년 Holdout 실데이터(`2025-01-01..2026-12-17`, `54` CSV / `76,449`행, 경계 외 행 `0`건)에서 연속 장부(Option A, `2024-12-31` 종가 기준 리베이스, Dev 구간 차이 `0.0`, 회계 보존 오차 `<= 6.0e-16`, 최대 `5.9501e-16`)로 단 1회 실행해 검증한 관찰값([holdout_2yr_results.json](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/regime_portfolio_holdout/holdout_2025_2026/holdout_2yr_results.json))입니다.

| 본선 게이트 | 대상 | 10년/4년 Dev 성과 | 2년 Holdout (`2025..2026`, BIS `Rf 4.06%`) | 판결 |
| --- | --- | --- | --- | --- |
| **Gate 1** | `REGIME_DETECTOR_2YR_OOS` (4축 인과형 레짐판독기) | SPY Fwd20 RV `+15.9%p`, Carry `+27.7%p`, 2018/2020/2022/FTX 포착 | **조건 1 PASS** (`+14.76%p`, `13.04 < 16.33 < 27.79%`), **조건 2 FAIL** (`CARRY_RICH` 발생 `0`일), **조건 3 PASS** (2025/2026 변동성 충격 + 2026 크립토 하락 포착) | **`PERMANENT_KILL`** (2/3) |
| **Gate 2** | `C3B_PM7_2021_EXISTING` (`STRESS_20BP`, `AutoRepay=true`, `RealizedOnly`) | `7.61%` (`ExRf +4.58%`, `SR 6.05`, `MDD 0.08%`, 총수익 4/4년 플러스, `ExRf` 3/4년) | **`CAGR 3.08%`** (`ExRf -0.98%` FAIL, `SR(Rf) -11.31` FAIL, `MDD 0.0154%` PASS, `ExTop3 ExRf -1.03%` FAIL) | **`PERMANENT_KILL`** (1/4) |
| **Gate 3A** | `PORT_IVP_PM10` (`1.0x`, `20 bps RT`) | `5.39%` (`ExRf +3.58%`, `SR 0.74`, `MDD -8.00%`, `t_NW 2.26`) | **`CAGR 3.97%`** (`ExRf -0.09%` FAIL, `SR(Rf) 0.00` FAIL, `MDD -4.29%` PASS, `ExTop3 +2.49%` PASS) | **`PERMANENT_KILL`** (2/4) |
| **Gate 3B** | `PORT_REGIME_HRP_PM10` (`1.0x`, `20 bps RT`) | `4.96%` (`ExRf +3.15%`, `SR 0.69`, `MDD -7.47%`, `t_NW 2.11`) | **`CAGR 3.92%`** (`ExRf -0.13%` FAIL, `SR(Rf) -0.02` FAIL, `MDD -3.75%` PASS, `ExTop3 +2.54%` PASS) | **`PERMANENT_KILL`** (2/4) |

### 시간 순서 및 무결성 증명 (Observed)

1. **사전등록 고정 시각**: `2026-12-19 04:28:40Z` ([prereg-regime-portfolio-2yr-holdout-2026-12-19.md](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/prereg-regime-portfolio-2yr-holdout-2026-12-19.md), SHA-256 `ef6932519c97b56e622a0e774bf4c93f3eed96b4c646bb646077f4fa96ec38a4`).
2. **Holdout 수집 완료 시각**: `2026-12-19 04:39:49Z` (사전등록 후 `+11분 9초`, [manifest.json](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/regime_portfolio_holdout/holdout_2025_2026/manifest.json), SHA-256 `c76be478...`).
3. **단판 실행 완료 시각**: `2026-12-19 04:40:18Z` ([holdout_2yr_results.json](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/regime_portfolio_holdout/holdout_2025_2026/holdout_2yr_results.json), SHA-256 `37825d9d...`), 2차 재실행 시 exit code `2` 원샷 락 거부 확인.
4. **Dev 구간 무결성**: 3개 `dev_cache/manifest.json` 해시 실행 전후 100% 동일, 연속 장부 내 `<= 2024-12-31` 구간 최대 오차 `0.0`, Go `-race` 단위 테스트 `6/6 PASS` (`TestZeroComments`, `TestFrozenAnchorsMatch`, `TestOneShotRefusal`, `TestDevParityExact`, `TestNoLookahead_FutureMutation`, `TestAccountingConservation`).

---

## 2. Pillar 1: 4축 인과형 레짐판독기 (`regime_detector`)

### 2.1 Holdout 2년 OOS 성과 (`2025-01-02..2026-12-17`, `492` 거래일)

| Axis 1 변동성 상태 | 일수 | 비중 | SPY Fwd20 RV | SPY Fwd20 연환산 | TLT Fwd20 연환산 | GLD Fwd20 연환산 | BTC Fwd20 연환산 | Carry Fwd20 연환산 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `VOL_CALM` | 277 | 56.30% | **13.04%** | +4.08% | +8.50% | +20.00% | -58.22% | +2.97% |
| `VOL_ELEVATED` | 167 | 33.94% | **16.33%** | +18.23% | -6.99% | +13.46% | +5.28% | +2.11% |
| `VOL_CRISIS` | 48 | 9.76% | **27.79%** | +46.93% | -20.06% | +32.05% | +127.70% | +1.28% |

- **작동한 부분 (Observed)**:
  - 변동성 축은 미개봉 2년에서도 미래 20일 변동성을 **`+14.76%p`** (`27.79% - 13.04%`) 단조 분리했습니다.
  - 2025년 상반기 관세/변동성 충격(`2025-03-05..20`, `2025-04-07..30`, 피크 `VIX 52.33`), 2026년 3월/11월/12월 변동성 충격(`VIX 30.61 / 35.89 / 25.40`)을 미래참조 없이 실시간 포착했습니다.
  - 상관 축은 `INFLATION_CORR_SHOCK` `206`일(`41.9%`), `RISKOFF_CONVERGENCE` `185`일(`37.6%`), `DIVERSIFIED` `101`일(`20.5%`)로 분할되었고, 캐리 축은 2025년 `174`일 + 2026년 `200`일 = 총 `374`일(`76.02%`)을 `CARRY_COMPRESSED`로 경보했습니다.
- **실패 원인 (Observed)**:
  - `CARRY_NEUTRAL` (`118`일, Fwd20 `+3.45%`) > `CARRY_COMPRESSED` (`374`일, Fwd20 `+2.26%`) 순서는 맞았으나, **`CARRY_RICH` (`7d >= 12% APR` 3거래일 연속)가 2년 동안 단 하루(`0`일)도 발생하지 않아** 사전등록 조건 2가 공식 실패(`PERMANENT_KILL`)했습니다.
  - 이는 판독기 버그가 아니라 **2025~2026년 크립토 펀딩 시장의 구조적 압축(ETF 베이시스 차익거래 포화 + 2026년 약세장)**을 그대로 드러낸 결과입니다.

### 2.2 현재 실시간 시장 진단 (`2026-12-19T04:03:41Z` 스냅샷)

출처: [live_regime_2026_12_19.json](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/regime_portfolio/regime_detector/live_regime_2026_12_19.json) (주식 종가 기준일 `2026-12-18`, 크립토 기준일 `2026-12-19`).

| 축 | 현재 확정 상태 | 핵심 관측 지표 | 의미 |
| --- | --- | --- | --- |
| **Axis 1 (변동성)** | `VOL_CRISIS` | `RV20 30.12%`, `RV120 17.74%` (`ratio 1.70x`), `hamilton_high_vol_prob 0.985`, `VIX 17.39 / VIX3M 20.29` | 12월 14~17일 충격 후 실현변동성 고점 유지 (3일 확정 히스테리시스 해제 전) |
| **Axis 2 (추세)** | `TREND_DOWN` | `SPY 60d -4.88%`, `SPY 252d DD -6.33%`, `BTC 252d DD -53.81%` | 주식 조정 + 크립토 깊은 하락 추세 |
| **Axis 3 (상관)** | `RISKOFF_CONVERGENCE` | `corr60(SPY, BTC) +0.533`, `corr60(SPY, TLT) -0.306` | 크립토-주식 동반 위험회피, 채권 분산 기능 일부 회복 |
| **Axis 4 (캐리)** | `CARRY_COMPRESSED` | `7d funding 3.79% APR`, `30d 3.08%`, 라이브 베이시스 `-3.69 bps` (`BTC -3.60`, `ETH -3.86`, `SOL -3.61`) | 펀딩비 < `2026-12` BIS 현물 정책금리(`4.125%`, 2년 복리 `Rf 4.06%`) + 역베이시스 -> 진입 금지 |

> **실시간 권장 노출 (참고용 지표)**: 현금/단기채 `60.7%`, 금/원자재 `21.4%`, 채권 `17.8%`, 주식 추세 `0%`, 크립토 모멘텀 `0%`, 크립토 캐리 `0%`.

---

## 3. Pillar 2: 라이브 `pm_paper_live` 감사 + Binance PM 펀딩 캐리 2년 Holdout

### 3.1 라이브 `pm_paper_live` 정지 원인 감사 (Observed)

출처: [pm_paper_live_audit.json](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/regime_portfolio/pm_carry_expansion/pm_paper_live_audit.json) (실행 중인 데몬 `PID 2533209`, `PID 2541038` 무접촉 읽기 전용 감사).

1. **근본 원인**: `2026-12-19T00:05:51.232Z` (`runner_local_tick 12151`, `session_tick 23408`)에 필터 없는 REST 폴링(`/fapi/v1/premiumIndex` weight 10 + `/fapi/v1/ticker/bookTicker` weight 5를 5초마다 호출, 백오프/Retry-After 없음)이 `HTTP 429`를 3회 연속 맞으면서 `15s` staleness watchdog이 `paper.wal`에 영구 고정 상태 `Halted(ExternalWatchdog)` (`halt_epoch=1`)를 기록했습니다.
2. **현재 포지션**: 100% 현금(`20,000 USDT`, 포지션 `0`, `26,036` 틱 동안 체결 `0`건). 설령 정지되지 않았더라도 현재 `BTC/ETH/SOL` 72시간 펀딩(`4.4..5.6 bps` < 허들 `7.91 bps`)과 베이시스(`-4..-7 bps` < `0 bps`) 조건 때문에 어차피 진입 불가(`Idle`)입니다.
3. **감시 스크립트 한계**: `parangsae-paper-live-watch.sh`는 읽기 전용 텔레그램 경보만 수행하며 자동 복구 기능이 없습니다.

### 3.2 2년 Holdout (`2025-01-01..2026-12-17`, BIS `Rf 4.06%`) 전체 매트릭스

출처: [holdout_2yr_summary.csv](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/regime_portfolio_holdout/holdout_2025_2026/holdout_2yr_summary.csv). **모든 변형, 모든 수수료 구간에서 미국 단기국채(`4.06%`)에 패배했습니다.**

| 전략 | 비용/회계 조건 | CAGR | ExRf (`4.06%`) | SR(Rf) | MDD | 활성 자본 | T-Bill 파킹 | 2025 | 2026 |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `C3B_PM7_2021_EXISTING` | `MAKER_6BP` | 3.23% | -0.83% | -11.17 | 0.0098% | 15.4% | 72.7% | +3.51% | +2.82% |
| `C3B_PM7_2021_EXISTING` | `HYBRID_12BP` | 3.16% | -0.90% | -11.40 | 0.0101% | 15.4% | 72.7% | +3.45% | +2.75% |
| **`C3B_PM7_2021_EXISTING` (본선)** | **`STRESS_20BP`** | **3.08%** | **-0.98%** | **-11.31** | **0.0154%** | **15.4%** | **72.7%** | **+3.38%** | **+2.66%** |
| `C3B_PM7_2021_EXISTING` | `SEVERE_40BP` | 2.87% | -1.19% | -10.28 | 0.0312% | 15.4% | 72.7% | +3.20% | +2.43% |
| `C3B_PM7` (`UnrealInt B=$1k`) | `STRESS_20BP` | 2.83% | -1.23% | -13.32 | 0.0232% | 15.4% | 72.7% | (차입이자 `\$590`) | - |
| `C3B_PM7` (`UnrealInt B=$0`) | `STRESS_20BP` | 2.80% | -1.26% | -13.56 | 0.0240% | 15.4% | 72.7% | (차입이자 `\$678`) | - |
| `C2_PM3_TBILL_PARK` | `STRESS_20BP` | 3.29% | -0.77% | -14.57 | 0.0122% | 8.3% | 80.9% | +3.49% | +2.96% |
| `C3_PM10_TBILL_PARK` | `STRESS_20BP` | 3.01% | -1.05% | -10.16 | 0.0417% | 18.7% | 69.0% | +3.31% | +2.59% |
| `C1_PM3_NO_PARK` (현 `pm_paper_live`) | `STRESS_20BP` | **0.36%** | **-3.70%** | **-48.37** | 0.0509% | 13.3% | 0.0% | +0.59% | +0.12% |

- **1차 원리 실패 진단 (Observed + Inferred)**:
  1. 2년 동안 `C3B_PM7` (`STRESS_20BP`)의 실제 포지션 가동률은 **`15.4%`**에 불과했습니다(`C2_PM3`는 `8.3%`). 2년간 `STRESS_20BP` 기준 총 펀딩 수익 `\$1,391.34` + 베이시스 MTM `\$90.32`에서 진입 `22`회 / 청산 `28`회 왕복 수수료 `\$554.19`를 차감한 순 캐리 기여는 `+\$927.47` (`2024-12-31` 리베이스 자본 `\$134,139` 대비 2년 누적 `+0.69%`, 연 `+0.35%` 수준; 참고로 `SEVERE_40BP`에서는 펀딩 `\$1,374.68` + 베이시스 `\$89.16` - 수수료 `\$1,094.13` = `+\$369.71`)에 그쳤습니다.
  2. 거래소 내 즉시 진입용 USDT 대기 버퍼(`~10%`, 이자 `0%`)가 연 `-41 bps` 현금 드래그를 만들고, T-Bill 이동 마찰(`25 bps/yr`)까지 더해져 결과적으로 **단순 미국 단기국채 ETF(`SHV`/`SGOV`, `~4.06%`, 거래소/청산 리스크 0) 보유보다 연 `0.77~1.26%p` 낮았습니다.**
  3. 유휴 현금 파킹이 없는 현행 `pm_paper_live` 구조(`C1_PM3_NO_PARK`)는 2년간 연 **`0.36%`**로 사실상 현금 방치(`ExRf -3.70%`)였습니다.

---

## 4. Pillar 3: 멀티 리스크 프리미엄 포트폴리오 (`macro_rp_portfolio`)

### 4.1 2년 Holdout (`2025-01-02..2026-12-17`, `20 bps RT` Stress) 포트폴리오 결과

출처: [holdout_2yr_summary.csv](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/regime_portfolio_holdout/holdout_2025_2026/holdout_2yr_summary.csv).

| 포트폴리오 | 레버리지 | CAGR | ExRf (`4.06%`) | SR(Rf) | MDD | ExTop3 CAGR | 40bp SR | 2025 | 2026 | 비고 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| **`PORT_IVP_PM10` (본선 3A)** | 1.00x | **3.97%** | **-0.09%** | **0.00** | -4.29% | +2.49% | -0.17 | +7.04% | +0.84% | **`PERMANENT_KILL`** |
| **`PORT_REGIME_HRP_PM10` (본선 3B)** | 1.00x | **3.92%** | **-0.13%** | **-0.02** | **-3.75%** | +2.54% | -0.21 | +6.95% | +0.83% | **`PERMANENT_KILL`** |
| `PORT_REGIME_HRP` (PM3) | 1.00x | 4.23% | +0.18% | 0.06 | -3.75% | +2.86% | -0.15 | +7.32% | +1.08% | 2차 비교 |
| `PORT_PURE_TRADFI_HRP` | 1.00x | 5.70% | +1.65% | 0.27 | -6.56% | +3.42% | +0.13 | +9.57% | +1.75% | 2차 비교 (크립토 제외) |
| **`PORT_PURE_TRADFI_REGIME_HRP`** | 1.00x | **5.83%** | **+1.77%** | **0.28** | -6.59% | +3.54% | +0.14 | +9.67% | +1.90% | 2차 비교 (크립토 제외 최선) |
| `PORT_REGIME_HRP_PM10_1.25X` | 1.25x | 3.76% | -0.29% | -0.04 | -4.83% | +2.06% | -0.23 | +7.47% | +0.04% | 차입비용(`Rf+50bp`) 역효과 |
| `PORT_REGIME_HRP_PM10_1.50X` | 1.50x | 3.57% | -0.49% | -0.06 | -5.96% | +1.54% | -0.25 | +7.96% | -0.78% | 차입비용 역효과 |
| `OPTB_PORT_REGIME_HRP_PM10` | 1.00x | 3.70% | -0.36% | -0.08 | -3.79% | +2.54% | -0.25 | +7.22% | +0.16% | 신규 현금 진입(Option B) |

### 4.2 개별 슬리브 2년 Holdout 분해 (`20 bps RT` Stress)

| 슬리브 | 10년 Dev CAGR / SR | 2년 Holdout CAGR | ExRf (`4.06%`) | AnnVol | SR(Rf) | MDD | 2025 | 2026 | `REGIME_HRP_PM10` 평균 비중 |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `S1_TSMOM_MACRO` | 3.52% / 0.25 | **+6.21%** | **+2.16%** | 8.14% | 0.29 | -8.06% | +8.37% | +3.86% | 11.4% |
| **`S2_INFLATION_AWARE_RP`** | 4.19% / 0.39 | **+9.81%** | **+5.75%** | 7.21% | **0.79** | -6.17% | +16.51% | +3.12% | 15.9% |
| `S2_STATIC_RP` (벤치마크) | 4.09% / 0.37 | **+9.63%** | **+5.57%** | 6.21% | **0.88** | -5.20% | +15.66% | +3.55% | - |
| `S3_US_SECTOR_MOM_DEF` | 5.16% / 0.31 | +3.96% | -0.10% | 11.72% | 0.05 | -12.63% | +6.41% | +1.41% | 7.8% |
| `S4_VIX_CONTANGO_EQUITY` | 5.09% / 0.39 | -0.82% | -4.87% | 10.51% | -0.41 | -12.30% | +4.15% | -5.52% | 7.5% |
| `S5_CRYPTO_VOLTARGET_TREND` | 6.86% / 0.65 | +0.60% | -3.46% | 8.12% | -0.38 | -11.51% | +7.20% | -5.62% | 17.1% |
| `S6_PM10_REAL` | 3.68% / 2.76* | +3.01% | -1.05% | **0.15%** | -8.49 | -0.04% | +3.31% | +2.59% | **35.2%** |

*\*Dev 기간 `S6`는 2015~2020 현금(`Rf`) + 2021~2024 펀딩 캐리 합산 기준.*

### 4.3 포트폴리오 실패의 구조적 원인 (1차 원리 진단)

1. **역변동성(IVP/HRP)의 초저변동성 함정 (Observed)**: `S6_PM10_REAL`은 대부분 기간을 현금/T-Bill로 보내며 실현변동성이 **`0.15%`**에 불과했습니다. 역변동성/HRP 배분기는 기대초과수익이 아니라 **변동성의 역수**만 보므로 `S6`를 매 리밸런싱마다 상한선(`35%`)에 고정했고(`35.2%`), 여기에 `S5_CRYPTO_VOLTARGET_TREND` (`17.1%`)가 합쳐져 **전체 자본의 `52.3%`가 초과수익 음수인 크립토 슬리브(`S6 -1.05%`, `S5 -3.46%`)에 묶였습니다.**
2. **`S4_VIX_CONTANGO_EQUITY` 휩소 (Observed)**: 2025년 4월 관세 충격(`VIX 52.33`)과 2026년 변동성 급등 구간에서 VIX 콘탱고 전환 타이밍이 엇갈리며 `-0.82%` (`ExRf -4.87%`) 손실을 냈습니다.
3. **실제로 버틴 축 (Observed, 단 2차 진단)**:
   - 크립토를 뺀 **`PORT_PURE_TRADFI_REGIME_HRP`**는 **`+5.83%`** (`ExRf +1.77%`, `SR 0.28`, `MDD -6.59%`)로 모든 크립토 혼합형보다 연 `+1.6~2.0%p` 높았고, `PORT_PURE_TRADFI_HRP` (`+5.70%`)도 앞섰습니다.
   - 개별 슬리브 중에서는 **`S2_INFLATION_AWARE_RP` (`+9.81%`, `ExRf +5.75%`, `SR 0.79`, `MDD -6.17%`)**와 **`S2_STATIC_RP` (`+9.63%`, `SR 0.88`, `MDD -5.20%`)**, **`S1_TSMOM_MACRO` (`+6.21%`, `ExRf +2.16%`, `SR 0.29`)**만 2년 연속 플러스 수익을 기록했습니다.
   - 주의: `S2` 단독은 사전등록 본선 통과 게이트가 아니므로 **사후 통과로 카운트하지 않으며**, 향후 전향 검증 후보의 구조적 단서로만 기록합니다.

---

## 5. 누적 검증 성적표 및 현실적 자본 배치 판단

| 캠페인 / 전략군 | 검증 결과 | 상태 |
| --- | --- | --- |
| `alpha_hunt` (250개) / `ST001..ST200` / `ST066` / `LEAD_1_V2` / `LEAD_2` / `ST154_SHORT_V2` | Holdout 통과 `0`개 | 전부 `KILL` / `PERMANENT_KILL` |
| `wknd_forward_paper` (3개 주말 롱 북, `2026-12-18+`) | 사전등록 완료(`sha256=901724aa`), 전향 페이퍼 대기 (`0`건 체결) | 전향 페이퍼 수집 대기 (미확정) |
| `regime_detector` / `pm_carry_expansion` / `macro_rp_portfolio` (2년 Holdout) | 3개 본선 게이트 전부 `PERMANENT_KILL` | 2025~2026 구간 영구 종결 |

### 지금 당장 돈을 잃지 않고 움직이기 위한 실행 우선순위

1. **즉시 하지 말아야 할 것 (손실 방지)**:
   - 현재 `pm_paper_live`를 **실계좌 자금으로 투입하지 마십시오.** 2025~2026 실데이터(`C1 0.36%`, `C3B 3.08%`)와 오늘 라이브 베이시스(`-3.69 bps`) 모두 미국 단기국채(`4.06~4.125%`)보다 낮습니다.
   - `2025..2026` Holdout 데이터로 파라미터를 다시 튜닝하지 마십시오(과적합 재생산).
2. **현금 대기 자본의 기준선 (Observed Baseline)**:
   - 현재처럼 크립토 캐리가 압축(`CARRY_COMPRESSED`)되고 변동성이 높은(`VOL_CRISIS`) 구간에서는, 복잡한 자동매매보다 **미국 단기국채 ETF(`SGOV`/`SHV`) 또는 원화/달러 MMF (`~4%`)** 자체가 2년 동안 거의 모든 테스트 전략을 이긴 최강 기준선입니다.
3. **다음 실거래/전향 연구로 이어갈 유일한 실증 단서 (Inferred)**:
   - **전통 자산 리스크 패리티 + 매크로 추세 (`S2_INFLATION_AWARE_RP` / `S2_STATIC_RP` + `S1_TSMOM_MACRO`)**: 초저변동성 캐리 슬리브를 IVP/HRP에 섞어 `35%`를 빼앗기는 구조적 오류를 제거하고, 전통 자산 ETF(주식/국채/금/원자재/단기채)만으로 구성된 저회전 분산 포트폴리오를 **새로운 전향(Forward) 페이퍼 원장 (`2026-12-19+`)**으로 추적 검증.
   - **`pm_paper_live` 데몬 정비 (페이퍼 인프라 한정)**: 향후 펀딩비가 다시 `> 12% APR`로 돌아올 때를 대비해, 실자금 투입 없이 페이퍼 엔진만 (a) WebSocket 시세 전환 + `HTTP 429` 백오프, (b) 100% 플랫 상태 안전 자동 복구, (c) `Binance VIP 0` 미실현 손익 이자 규칙 소액 실측만 정비.
   - **주말 주식토큰 전향 페이퍼 (`wknd_forward_paper`)**: 이미 동결된 3개 롱 북을 `run-weekend-snapshot.sh`로 월요일 정산까지 무개입 기록.

---

## 6. 관찰 / 추론 / 미확인 구분

- **관찰 (Observed)**:
  - 사전등록(`04:28:40Z`, `ef693251...`) -> Holdout 수집(`04:39:49Z`, `c76be478...`) -> 단판 실행(`04:40:18Z`, `37825d9d...`) 시간 순서, Dev prefix 오차 `0.0`, 회계 오차 `<= 6.0e-16` (최대 `5.9501e-16`), 원샷 락 exit `2`, 3개 본선 게이트 `PERMANENT_KILL`.
  - `parangsae` `main` 브랜치 및 라이브 데몬(`PID 2533209`, `PID 2541038`), 3개 `dev_cache/manifest.json` 100% 무변경.
- **추론 (Inferred)**:
  - 2025~2026년 크립토 펀딩 압축(`CARRY_RICH 0`일)은 현물 ETF 기반 차익거래 자본 유입과 2026년 하락장이 맞물린 구조적 현상이며, T-Bill 금리가 `3.6~4.4%`인 환경에서는 거래소 유휴 현금 드래그 때문에 단일 거래소 PM 캐리가 T-Bill을 이기기 어렵습니다.
  - `IVP`/`HRP`에 초저변동성(`0.15%`) 현금성 슬리브를 동일 레벨로 넣으면 배분기가 리스크 예산을 캐리에 과집중시키는 설계 결함이 발생합니다(캐리는 독립 리스크 슬리브가 아니라 유휴 현금 오버레이로 분리해야 함).
- **미확인 (Unknown)**:
  - `S2_INFLATION_AWARE_RP` / `S2_STATIC_RP`가 `2027+` 미개봉 전향 구간에서도 `SR >= 0.7`을 유지할지 여부는 전향 페이퍼 실행 전까지 미확인입니다.
  - Binance VIP 0 실계좌에서 `AutoRepay=true` 시 미실현 선물 손실이 실제 이자 산정에 포함되는지 여부는 소액 실계좌 테스트 전까지 미확인입니다.

---

## 7. 핵심 산출물 및 의사결정 원장

- 의사결정 원장: [decisions-regime-portfolio.tsv](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/scratch/decisions-regime-portfolio.tsv)
- 사전등록서: [prereg-regime-portfolio-2yr-holdout-2026-12-19.md](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/prereg-regime-portfolio-2yr-holdout-2026-12-19.md)
- Holdout 원샷 엔진: [holdout_2yr](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/scratch/regime_portfolio/holdout_2yr/)
- Holdout 결과 JSON / CSV: [holdout_2yr_results.json](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/regime_portfolio_holdout/holdout_2025_2026/holdout_2yr_results.json), [holdout_2yr_summary.csv](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/regime_portfolio_holdout/holdout_2025_2026/holdout_2yr_summary.csv)
- 라이브 레짐 스냅샷: [live_regime_2026_12_19.json](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/regime_portfolio/regime_detector/live_regime_2026_12_19.json)
- 라이브 PM 감사 결과: [pm_paper_live_audit.json](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/regime_portfolio/pm_carry_expansion/pm_paper_live_audit.json)
