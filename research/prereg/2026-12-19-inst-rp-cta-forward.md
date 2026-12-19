# 기관 멀티에셋 포워드 페이퍼 사전등록 (`inst_rp_cta_forward`)

- 등록 기준일 `2026-12-19` (최신 시장 종가 기준일 `2026-12-18`)
- 미관측 포워드 평가 기간 `2026-12-21`부터 `2027-06-30`까지 (약 6개월, 평가 기간 중 파라미터 변경 전면 금지)
- 독립 검증 상태 `VERIFIED_SAFE` (검증자 `f396bdf4`, `FATAL 0`건, `MAJOR 0`건, Stage 1A 보강으로 `MINOR` 운영 유의사항 2건 개장 전 해소, 진단 유의사항 1건 Gate B 이관, 단위·레이스 테스트 `11/11 PASS`)
- 홀드아웃 격리 원칙 `2025..2026` 홀드아웃 백테스트 손익(PnL) 계산 및 파라미터 튜닝은 단 한 건도 수행하지 않았음 (`holdout_rows=0`)

> [!IMPORTANT]
> 본 문서에 기록된 소스 코드 해시, 7권 기반 규칙, Day-0 배분 원장, 그리고 6개월 평가 게이트는 평가 창(`2026-12-21..2027-06-30`) 종료 시점까지 동결한다. 평가 기간 중 임계치, 비중 상한, 리스크 렌즈 배수를 수정하면 본 사전등록은 즉시 무효화된다.

---

## 1. 동결 엔진 소스 SHA-256 앵커

엔진 모듈 경로는 [inst_rp_cta_forward](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/scratch/inst_rp_cta_forward)이며, 7개 Go 소스 파일의 결합 해시는 `ac04f6187387d2b69f6f716ea3eb71fb82d070c65bb2a27349ca7a43e64dbd67`이다. 외부 레짐 탐지기 의존 파일은 [detector.go](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/scratch/regime_portfolio/regime_detector/detector.go)이다.

| 구성 요소 | 파일 | SHA-256 |
| --- | --- | --- |
| 결합 소스 해시 | `inst_rp_cta_forward` (7개 `.go` 파일 결합) | `ac04f6187387d2b69f6f716ea3eb71fb82d070c65bb2a27349ca7a43e64dbd67` |
| CLI 진입점 | [main.go](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/scratch/inst_rp_cta_forward/cmd/inst_rp_cta/main.go) | `066d223e77874e936bcb30d460810150a54fb2614c27a427d6ba774946656b1e` |
| 데이터 적재 및 펜스 감사 | [data.go](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/scratch/inst_rp_cta_forward/data.go) | `968f27ed94cc309e7ae5d5a34575196b90572f7b31fec2ce145a99713ceee087` |
| 시뮬레이션 및 라이브 엔진 | [engine.go](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/scratch/inst_rp_cta_forward/engine.go) | `459bbc811cb1503e0e6341dbd6bbdd6a34d144f3e9caf8266b49c202e8e4b9ee` |
| 단위 및 불변식 테스트 | [engine_test.go](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/scratch/inst_rp_cta_forward/engine_test.go) | `1eae2d00a295dc0d35cb22262d7558f3c7f2127ac45feb202f5ff75204ec0715` |
| 통계 및 구조변화 계산 | [math_stats.go](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/scratch/inst_rp_cta_forward/math_stats.go) | `677e3792fbd3a862cd5b4cebb93d8bb5d4d28dd6f62e9000203970271bbd23c1` |
| 3개 슬리브 구현 | [sleeves.go](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/scratch/inst_rp_cta_forward/sleeves.go) | `2db03e9e6c9486f95d8562d52e02ceebf7c2762a12197b0970a5c20be7b7c2b3` |
| 도메인 타입 및 설정 | [types.go](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/scratch/inst_rp_cta_forward/types.go) | `6fb603bcfeb786aa864137d3640d5c640219fc725637ac751de4a554208818e3` |
| 4축 레짐 탐지기 | [detector.go](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/scratch/regime_portfolio/regime_detector/detector.go) | `ca144c2c6fd5cc2bc7c720237f6e94140be38e45d948a7062f966f43e3678054` |

운영 실행 스크립트와 산출물은 [run-daily-forward.sh](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/inst_rp_cta_forward/run-daily-forward.sh), [dev_verification_2015_2024.json](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/inst_rp_cta_forward/dev_verification_2015_2024.json), [dev_summary.csv](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/inst_rp_cta_forward/dev_summary.csv), [forward_ledger.jsonl](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/inst_rp_cta_forward/forward_ledger.jsonl)에 저장한다.

---

## 2. 7권 플래그십 아키텍처 근거

엔진은 기존 2년 홀드아웃에서 드러난 저변동성 핀닝, VIX 채찍질, 5대1 주식 편향 문제를 구조적으로 제거하기 위해 7권의 기관 정량 도서 원리를 단일 파이프라인으로 통합했다.

| 순서 | 출처 도서 | 적용 모듈 및 역할 | 핵심 메커니즘 |
| --- | --- | --- | --- |
| 1 | Roncalli (*Introduction to Risk Parity and Budgeting*) | `RP_ERC` 슬리브 | 5개 자산(`SPY`, `TLT`, `IEF`, `GLD`, `DBC`) 동일 리스크 기여도(ERC) 최적화와 인플레이션 충격 시 예산 조정 (`erc_max_rc_err <= 1e-12`) |
| 2 | Kaminski (*Trend Following with Managed Futures*) | `CTA_SYM_TREND` 슬리브 | 대칭 롱/숏 멀티스피드 추세추종과 100일 시장 발산 지수(`MDI`) 계측 |
| 3 | Gray & Vogel (*Quantitative Momentum*) | `QM_12_1M_SECTOR` 슬리브 | 12-1개월 섹터 모멘텀, Frog-in-the-Pan(`FIP`) 경로 매끄러움 필터, 무위험금리(`Rf`) 게이트 적용 |
| 4 | Kakushadze & Tulchinsky (*Finding Alphas*) | 신호 감쇠 및 꼬리위험 검정 | CTA 신호 20일 감쇠(`20d decay`)로 회전율 억제, 블록 부트스트랩 90% 최대낙폭(`Boot90 MDD`) 산출 |
| 5 | Paleologo (*Advanced Portfolio Management*) | 슬리브 결합 및 낙폭 제어 | 3개 직교 슬리브 `1/sigma` 리스크 패리티 결합과 Stop-and-Restart(`SAR`) 프로포마 드로다운 스로틀링 |
| 6 | López de Prado (*Advances in Financial Machine Learning*, Ch.17) | 구조변화 탐지 | `SPY` 로그가격 기반 폭발적 구조변화 통계량 `SMT` (`QADF`, `CADF`, `SADF`) 산출 |
| 7 | Jansen (*Machine Learning for Trading - Third Edition*) | 리스크 렌즈 및 현금/캐리 분리 | 인과적 `Risk Lens` 비중 조절과 포트폴리오 최적화기에서 완전 분리된 `T-Bill`(`SGOV/SHV`) 및 크립토 `Carry Overlay` 게이트 |

---

## 3. Dev (`2015-01-02..2024-12-31`) 건전성 검증 요약

Dev 검증은 오직 읽기 전용 캐시(`26`개 파일, `81,495`행, 최대 일자 `2024-12-31`)에서만 수행했다. `holdout_rows=0`을 코드 레벨 펜스 감사로 확인했으며, `2025..2026` 홀드아웃 구간의 백테스트 손익(PnL) 계산이나 파라미터 조정은 일절 수행하지 않았다.

### 주요 전략 성과 비교 (Stress `20 bps` 왕복 비용, `2,516` 거래일, `Rf CAGR 1.81%`)

| 전략 | CAGR | ExRf | 연변동성 | Sharpe(Rf) | MDD | Boot90 MDD | `t_NW` | 연간 회전율 | 2022년 수익률 |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `INST_RP_CTA` (주력) | `4.48%` | `+2.67%` | `5.87%` | `0.47` | `-8.19%` | `-15.31%` | `1.54` | `13.97x` | `-0.92%` |
| `INST_RP_CTA_NO_RISK_LENS` | `5.78%` | `+3.97%` | `7.17%` | `0.57` | `-9.60%` | `-18.16%` | `1.84` | `10.19x` | `+0.36%` |
| `EQUAL_WEIGHT_3_SLEEVE` | `5.96%` | `+4.15%` | `7.37%` | `0.58` | `-12.96%` | `-19.61%` | `1.96` | `5.84x` | `+1.18%` |
| `60_40_BENCHMARK` | `8.28%` | `+6.47%` | `10.28%` | `0.65` | `-21.18%` | `-28.91%` | `2.16` | `0.33x` | `-16.61%` |

### 수치 불변식, 비용 민감도 및 슬리브 직교성

- `INST_RP_CTA` (`20 bps` RT) 수치 정합성 지표는 `max_conserve_err=6.66e-16`, `erc_max_rc_err=9.93e-13`, 단일 ETF 최대 총비중 `35.00%`, 평균 총노출 `75.29%`, `SAR` 발동 `1`회 및 재시작 `1`회(`30`일 스로틀)이다.
- `40 bps` RT 극한 비용 조건에서 `INST_RP_CTA`는 CAGR `2.97%`, ExRf `+1.16%`, Sharpe `0.23`, MDD `-8.79%`를 기록했고, `INST_RP_CTA_NO_RISK_LENS`는 CAGR `4.70%`, Sharpe `0.43`, MDD `-10.29%`를 기록했다.
- 단독 슬리브(`20 bps` RT) 성과는 `RP_ERC` (CAGR `4.42%`, SR `0.38`, MDD `-18.04%`), `CTA_SYM_TREND` (CAGR `2.11%`, SR `0.09`, MDD `-5.18%`, 2022년 `+3.00%`), `QM_12_1M_SECTOR` (CAGR `10.12%`, SR `0.53`, MDD `-31.32%`, 2022년 `+10.94%`)이다.
- 3개 슬리브 일별 수익률 상관계수는 `CTA_SYM_TREND`와 `RP_ERC` 사이 `+0.021`, `CTA_SYM_TREND`와 `QM_12_1M_SECTOR` 사이 `-0.130`, `RP_ERC`와 `QM_12_1M_SECTOR` 사이 `+0.454`로 확인되어 추세 슬리브의 분산 효과가 유지된다.

---

## 4. Day-0 라이브 포워드 배분 (`2026-12-19`)

[forward_ledger.jsonl](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/inst_rp_cta_forward/forward_ledger.jsonl) 1행(생성 시각 `2026-12-19T12:42:39Z`, 최신 시장 종가 `2026-12-18`, `forward_paper_day=0`, 원장 SHA-256 `53f225dfcf882c537f1e5a6112d91fe224b4e76666c04e915ce41f7662142c00`, 스냅샷 SHA-256 `2360b405c57449a1361fb968c74a36c6c4cacc053863df6f1b84a11d90f4136d`)에 기록된 최초 포워드 스냅샷 요약은 아래와 같다.

### 포트폴리오 상태 및 레짐 진단

| 항목 | 측정값 |
| --- | --- |
| 총노출 (`Gross`) / 순노출 (`Net`) | `53.39%` / `52.14%` |
| `T-Bill` 현금 비중 (`SGOV/SHV`) | `46.61%` |
| 4축 레짐 상태 | `VOL_CRISIS` / `TREND_DOWN` / `RISKOFF_CONVERGENCE` / `CARRY_COMPRESSED` |
| 세부 레짐 지표 | `CrisisProb 0.503`, `VIX 17.39`, `Corr(SPY, TLT, 60d) -0.306` |
| 추세 및 구조변화 지표 | `MDI(100d) 0.167`, `SMT 0.026` (`QADF -1.604`, `CADF -1.595`, `SADF -1.584`) |
| 리스크 스케일링 | `RiskLens 0.60x`, `VolTargetScalar 1.596x`, `ExAnteVol 5.01%`, `SAR 1.00x` |
| `SAR` 영속 상태 (`Day 0` 초기화) | `LiveEquity 1.0000`, `ShadowEquity 1.0000`, `LivePeak 1.0000`, `ShadowTrough 1.0000`, `Throttled false`, `ShadowTargetWeights` 저장 완료 |
| 슬리브 결합 비중 | `CTA_SYM_TREND 42.57%`, `RP_ERC 42.43%`, `QM_12_1M_SECTOR 15.00%` |
| 분리형 캐리 오버레이 (`CARRY_OVERLAY_GATE`) | `false` (`binance_7d_funding_apr 4.17%`, `BIS Rf 4.125%`, 스프레드 `+0.04%` < 최소 `4.00%`, `live_basis -1.72 bps`, 최적화기 미혼합) |

### Day-0 11개 ETF 목표 비중

| 티커 | 목표 비중 | 방향 | 주요 기여 슬리브 |
| --- | --- | --- | --- |
| `IEF` | `+14.13%` | 매수 | `RP_ERC` + `CTA_SYM_TREND` |
| `TLT` | `+9.86%` | 매수 | `RP_ERC` + `CTA_SYM_TREND` |
| `DBC` | `+6.55%` | 매수 | `RP_ERC` (매수) 상쇄 후 `CTA_SYM_TREND` (매도) |
| `SPY` | `+5.16%` | 매수 | `RP_ERC` (매수) 상쇄 후 `CTA_SYM_TREND` (매도) |
| `XLB` | `+4.79%` | 매수 | `QM_12_1M_SECTOR` (상위 3개 섹터 선정) |
| `XLE` | `+4.79%` | 매수 | `QM_12_1M_SECTOR` (상위 3개 섹터 선정) |
| `XLK` | `+4.79%` | 매수 | `QM_12_1M_SECTOR` (상위 3개 섹터 선정) |
| `GLD` | `+2.70%` | 매수 | `RP_ERC` (매수) 상쇄 후 `CTA_SYM_TREND` (매도) |
| `EEM` | `-0.17%` | 매도 | `CTA_SYM_TREND` |
| `EFA` | `-0.21%` | 매도 | `CTA_SYM_TREND` |
| `QQQ` | `-0.24%` | 매도 | `CTA_SYM_TREND` |
| `SGOV/SHV` (잔여 현금) | `+46.61%` | 현금성 | 미배분 총노출 잔여분 (`1 - Gross`) |

---

## 5. 구속력 있는 미관측 포워드 평가 게이트 (`2026-12-21..2027-06-30`)

평가 기간 6개월 동안 코드와 파라미터를 동결한 채 매일 장 마감 후 [run-daily-forward.sh](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/inst_rp_cta_forward/run-daily-forward.sh)를 실행하여 [forward_ledger.jsonl](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/inst_rp_cta_forward/forward_ledger.jsonl)에 기록한다. 종료 시점에 아래 두 게이트로 합격 여부를 판정한다.

### Gate A (주력 `INST_RP_CTA`, `20 bps` RT 비용 차감 후)

1. 무위험 초과수익률 `ExRf > 0%`
2. 무위험 차감 샤프비율 `Sharpe(Rf) >= 0.50`
3. 최대낙폭 `MDD <= 10.0%` (절댓값 기준)
4. 자금 보존 오차 `max_conserve_err <= 1e-12`
5. 거래일 기준 원장 누락 일수 `0`일

### Gate B (진단 대조군 비교 `INST_RP_CTA_NO_RISK_LENS` 및 `60/40`)

- `INST_RP_CTA`의 실전 포워드 성과를 `INST_RP_CTA_NO_RISK_LENS` 및 `60/40` 벤치마크와 나란히 기록한다.
- Dev 구간에서 관찰된 `SMT > 2.0` (`0.60x`) 강세장 추세 드래그가 미관측 외표본에서도 반복되는지 먼저 실측으로 판정한다.
- 해당 진단이 완료되기 전에는 `SMT` 임계치나 `RiskLens` 배수를 변경하지 않는다.

---

## 6. 독립 검증 유의사항 및 Day-1 개장 전 해소 현황 (검증자 `f396bdf4`)

1. **[해소 완료 — Stage 1A] 동일 일자 스냅샷 덮어쓰기 차단 및 원장 일치 보장** `RunForwardLive`와 `RunForwardLiveFromMarket`에서 [forward_ledger.jsonl](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/inst_rp_cta_forward/forward_ledger.jsonl)의 기존 `as_of_date`를 선행 검사하고, `appended == true`이거나 `latest_allocation_YYYY_MM_DD.json`이 아직 없을 때만 스냅샷을 기록하도록 수정했다. `TestForwardSameDaySnapshotNotOverwritten` 및 `run-daily-forward.sh 2026-12-19` 2회 연속 실행(`ledger_appended=false`, 두 파일 SHA-256 완전 일치)으로 검증했다.
2. **[해소 완료 — Stage 1A] Day 1+ Stop-and-Restart(`SAR`) 상태 영속화 완료** `LiveAllocationSnapshot`에 `LiveEquity`, `ShadowEquity`, `ShadowTargetWeights`, `SARState`(`LivePeak`, `ShadowTrough`, `Throttled`, `TriggerCount`, `RestartCount`, `ThrottledDay`)를 추가해 [forward_ledger.jsonl](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/inst_rp_cta_forward/forward_ledger.jsonl)에 매일 영속화한다. `Day k >= 1`(`prev.LastMarketBarDate < currBarDate`) 실행 시 직전 보유 비중 기준 시가평가 수익률, 유휴 `Rf` 이자, `20 bps` RT 회전율 비용을 반영해 라이브 및 섀도우 에쿼티를 갱신하고 `-8.0%` 낙폭 시 `0.50x` 스로틀링, 섀도우 저점 대비 `+3.0%` 회복 시 `1.00x` 자동 복구를 수행한다(`TestForwardLiveDay1PlusSARPersistence` 통과).
3. **[진단 유지 — Gate B 이관] Dev 구간의 `SMT > 2.0` 강세장 추세 드래그** Dev `2015..2024`에서 `SMT > 2.0` 조건이 `571`거래일 발동하면서 강세장 추세 구간에서도 비중을 `0.60x`로 축소했다. 이로 인해 `INST_RP_CTA` (CAGR `4.48%`, SR `0.47`)가 `INST_RP_CTA_NO_RISK_LENS` (CAGR `5.78%`, SR `0.57`) 대비 수익률과 샤프가 낮게 나타났으며, 이 현상의 외표본 재현 여부는 Gate B에서 검증한다.
