# 사전등록서: `lft_qv_qm_forward` 전향 페이퍼 (`2026-12-21..2027-12-31`)

## 1. 동결 메타데이터 (2026-12-19 사전 고정)

- **전략명**: Track L (`2-A`) 미국 대형주 `50/50 QV + QM + FIP + Smart Quarterly` (고유변동성 역수 가중 + 동일가중 기준선 + 12개월 SMA 추세 필터 그림자 곡선)
- **전향 관측 구간**: `2026-12-21` ~ `2027-12-31` (1차 중간 점검 `2027-06-30`, 파라미터 변경 금지)
- **모듈 경로**: `/home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/scratch/lft_qv_qm_forward/`
- **출력·원장 경로**: `/home/agent/.gemini/antigravity/scratch/parangsae/data/lft_qv_qm_forward/`
- **실행 래퍼**: [run-daily-forward.sh](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/lft_qv_qm_forward/run-daily-forward.sh)
- **소스 해시 (`combined_source_sha256`)**: `8e0aaa4187aa09da8548f62bedc6f9b63b0207b315bbc85c99bcca768dbe0c2b`
- **Day-0 원장 해시 (`forward_ledger.jsonl`)**: `3352dbf42194e2c4a89c2f724dae2e3f4af30d5fda6387cf07df7cb88c3dc266`
- **Day-0 스냅샷 해시 (`latest_allocation_2026_12_19.json`)**: `7b345a43eddea477e13ef51098628836a492fd2f0d5c079bb7f8783be2707e71`
- **단위 테스트**: `go vet` clean + `8/8 -race PASS` (미래 공시/비교재무 차단, 공시 후 액면분할 보정, FIP/고유변동성 수학, 반복 비중 캡 재정규화, `LocalCSVPriceProvider`, 0 comments)
- **Track L `2-B` 확장 준비**: 상폐 포함 EOD 피드 확보 시 10년 생존편향 제거 백테스트에 바로 끼울 수 있도록 `LocalCSVPriceProvider` 인터페이스 구현·검증 완료

## 2. 동결 전략 규칙

- **유니버스**: S&P 500 구성종목 (`datasets/s-and-p-500-companies`), 가격 `>= 252` 거래일 & `ADV20 >= $10M`
- **재무 시점 규율 (Strict PIT)**: SEC EDGAR `companyfacts` XBRL 원본, `10-K/10-Q/10-K/A/10-Q/A`에서 `(start, end)`별 `filed <= as_of_date` 최신 공시만 채택. 공시일 이후 액면분할(`events.splits`)은 `(shares_end, as_of_date]` 구간 발행주식수에 반영
- **`QV25` 슬리브 (Gray & Carlisle)**:
  - `Financials`, `Real Estate` 제외, `MarketCap > 0`, `EV > 0`, `EBIT > 0`, `Assets > 0`
  - 품질 점수(`GPA` 또는 `EBIT/Assets` fallback, `CFO/Assets`, `-TotalDebt/Assets` 동일가중 백분위) 상위 `60%` 통과 후 `EBIT/EV` 상위 `25`종목 선정
- **`QM25` 슬리브 (Gray & Vogel)**:
  - 유동성 통과 전체 종목에서 `Ret_12_1 = AdjClose[t-21]/AdjClose[t-252] - 1` 상위 `20%` 선별
  - `FIP = sign(Ret_12_1) * (%_neg_days - %_pos_days)` (`t-252..t-21`, `231`일) 오름차순 상위 `25`종목 선정
- **포트폴리오 가중 3종 병행 추적**:
  - **주력 (`QV_QM_IDIO_VOL`)**: `QV25` `50%` + `QM25` `50%`, 각 슬리브 내부 `1 / clamp(idio_vol_60d, 0.10, 0.60)` 비례, 중복 종목 합산 후 단일 종목 `6.0%` 반복 상한 재정규화
  - **기준선 (`QV_QM_EW`)**: `QV25` 동일가중 `50%` (`2.0%`×25) + `QM25` 동일가중 `50%` (`2.0%`×25), 중복 종목 `4.0%`
  - **그림자 필터 (`QV_QM_IDIO_VOL_SMA12M`)**: `SPY_adj_close > SPY_252d_SMA`면 주력과 동일, 아니면 `100%` 현금(`^IRX`)
- **리밸런싱 일정 (Smart Quarterly)**: Day-0 (`2026-12-19`) 초기 동결 이후 `2·5·8·11`월 마지막 NYSE 거래일(`2027-02-26`, `2027-05-28`, `2027-08-31`, `2027-11-30`)에만 종목 교체. 일반 평일에는 보유 `47`종목 + `SPY` + `^IRX` 빠른 일일 MTM 모드 실행

## 3. Day-0 스크리닝 감사 및 동결 보유 종목 (`2026-12-19`, 종가 `2026-12-18`)

- **감사 통계**:
  - `universe_count = 503`, `priced_ok = 503`, `sec_ok = 396` (실패 `0`건)
  - `liquidity_ok = 500` (이력 부족 `3`건 제외), `non_fin_re_ok = 387` (핵심 PIT 누락 `6`건 제외)
  - `qv_eligible = 373` (`EBIT <= 0` `14`건 제외), `qm_eligible = 500`
  - `gpa_fallback_count = 103`
  - 선행 CIK 보정: `XOM: 0002115436 -> 0000034088`
  - 공시 후 액면분할 보정: `SNDK: 8x`, `IP: 1.118x`
  - `SPY`: `727.39` vs `SMA252 720.98` (`spy_above_sma252 = true`), `rf_annual = 4.29%`
- **보유 요약**: 고유 종목 `47`개 (`QV25 ∩ QM25` 중복 `3`종목: `EOG`, `MPC`, `VLO`), 주력 최대 비중 `STT 4.74%`, 가중치 합 `1.000000000000`
- **`QV25` (주력 비중)**: `APA(1.75%), SNDK(1.27%), LULU(1.75%), MPC(3.26%), VLO(3.24%), CF(2.25%), MU(1.27%), EXE(2.87%), DECK(2.1%), EOG(4.57%), NEM(1.86%), FSLR(1.89%), CTSH(1.78%), OXY(2.4%), APTV(2.74%), DHI(1.89%), ADBE(2.08%), EQT(2.4%), CI(2.83%), IT(1.51%), COP(2.46%), EXPE(1.56%), CVS(1.87%), BBY(1.94%), HPQ(1.53%)`
- **`QM25` (주력 비중)**: `NUE(2.07%), NDSN(3.28%), MPC(3.26%), EOG(4.57%), CVX(2.47%), XOM(2.32%), VLO(3.24%), STX(1.08%), EBAY(2.04%), WST(2.52%), HUM(1.3%), KEYS(1.67%), ADI(1.34%), STT(4.74%), WELL(2.93%), FAST(3.4%), AMD(1.08%), P(1.08%), URI(1.93%), MRVL(1.08%), WDC(1.08%), FTNT(1.08%), TRGP(1.76%), AMAT(1.44%), HST(3.23%)`
- 참고: `P`는 `2026-09-21` S&P 500에 신규 편입된 `Everpure` (CIK `1474432`), `EXE`는 `Expand Energy`, `SNDK`는 `Sandisk`입니다.

## 4. 전향 판정 기준 (`2027-06-30` 중간, `2027-12-31` 최종)

1. `STRESS_20BP` 기준 누적 `ExRf > 0%` 및 동기간 `SPY` 대비 위험조정수익(Sharpe/MDD) 우위 또는 동등 이상 확인
2. 가설 검증 비교: `QV_QM_IDIO_VOL` vs `QV_QM_EW` (고유변동성 역수 가중의 변동성·MDD 개선 여부) 및 `QV_QM_IDIO_VOL_SMA12M` (`SMA252` 추세 필터 드래그 vs 방어력)
3. `max_conserve_err <= 1e-12`, 거래일 원장 누락 `0`일, 분기 리밸런싱 시 SEC/분할 데이터 오류 `0`건
4. **명시적 주의**: 본 Track L `2-A`는 **전향 페이퍼(생존편향 `0` — 미래 시점에만 거래)**이며, 과거 10년 백테스트 성과는 상장폐지 포함 가격 피드(`2-B`) 확보 전까지 미확인 상태입니다.

## 5. 참조 파일

- 원장: [forward_ledger.jsonl](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/lft_qv_qm_forward/forward_ledger.jsonl)
- Day-0 스냅샷: [latest_allocation_2026_12_19.json](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/lft_qv_qm_forward/latest_allocation_2026_12_19.json)
- Track L PIT 감사: [audit_summary.md](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/lft_qv_qm_pit/audit_summary.md)
- 마스터 논지: [first-principles-quant-master-thesis.md](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/first-principles-quant-master-thesis.md)
