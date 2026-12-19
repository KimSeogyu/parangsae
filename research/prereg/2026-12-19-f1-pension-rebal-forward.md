# 사전등록서: `f1_pension_rebal_forward` 전향 페이퍼 (`2026-12-21..2027-06-30`)

## 1. 동결 메타데이터 (2026-12-19 사전 고정)

- **전략명**: `F1_PENSION_MONTH_END_REBAL` (Layer 2 월말·분기말 저회전 오버레이)
- **전향 관측 구간**: `2026-12-21` ~ `2027-06-30` (미개봉 구간, 파라미터 변경 금지)
- **모듈 경로**: `/home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/scratch/f1_pension_rebal_forward/`
- **출력·원장 경로**: `/home/agent/.gemini/antigravity/scratch/parangsae/data/f1_pension_rebal_forward/`
- **실행 래퍼**: [run-daily-forward.sh](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/f1_pension_rebal_forward/run-daily-forward.sh)
- **소스 해시 (`combined_source_sha256`)**: `8590e493f6121b595c37ef4969e6721c0c5f58ed98418e9ff5c5a11954159f2d`
- **Day-0 원장 해시 (`forward_ledger.jsonl`)**: `bb4f13b2d2f642bf82001b4b4c017c22541c62d36943e8ade79c811182f4eda6`
- **Day-0 스냅샷 해시 (`latest_allocation_2026_12_19.json`)**: `74092e05fd0d501d669749009f2e7f980220245bc768287d78ea1dd9a1000c97`
- **선행 적대적 감사**: `mft_mech_flow` 독립 검증 `PASS` (`0 FATAL`, `0 MAJOR`, `4 MINOR/INFO`, `7/7 -race PASS`, `0` comments)
- **백테스트 정합성 증명**: `TestF1SignalMatchesMFTMechFlow`에서 `2015..2024` `IBKR_4BP`, `HYBRID_10BP`, `STRESS_20BP` 3단계 모두 `final_equity`, `turnover_per_yr`, `active_days_pct`, 연별 수익률 10개년 전부 `1e-12` 이내 일치 확인

## 2. 동결 전략 규칙

- **유니버스**: 주식 바스켓 `SPY, QQQ, IWM, MDY` (동일 비중) / 채권 바스켓 `TLT, IEF` (동일 비중) / 무위험 현금 수익률 `^IRX` (`(1 + irx/100)^(1/252) - 1`)
- **활성 캘린더 창**: NYSE 결정론적 달력 기준 다음 거래일 `next_td`가 `td_to_month_end(next_td) <= 4` 또는 `td_from_month_start(next_td) <= 2`일 때만 가동
- **신호 산출**:
  - `mtd_spread = mean(eq MTD return) - mean(bd MTD return)`
  - `sigma_20d = sampleStd(spreadRet[endIdx-19:endIdx+1]) * sqrt(20)`
  - `|mtd_spread| > sigma_20d`일 때만 발동
- **목표 총노출(`gross`) 및 방향**:
  - 분기말(`3·6·9·12`월) `gross = 1.00`, 일반 월말 `gross = 0.80`, 편도 `side = 0.5 * gross`
  - `mtd_spread > sigma_20d`: 채권 롱(`TLT, IEF` 각 `+side/2`), 주식 숏(`SPY, QQQ, IWM, MDY` 각 `-side/4`)
  - `mtd_spread < -sigma_20d`: 주식 롱(`SPY, QQQ, IWM, MDY` 각 `+side/4`), 채권 숏(`TLT, IEF` 각 `-side/2`)
- **체결 및 비용 모델**: `t` 종가 신호 -> `t+1` 시가 체결, `4bp / 10bp / 20bp RT` 3개 곡선 병행 추적
- **회계 보수성**: `idleCash = max(0, equityPostOpen - grossNotional)` (가동 시 숏 대금 이자 `0%` 보수적 가정)

## 3. Day-0 동결 상태 (`2026-12-19`, 종가 `2026-12-18`)

- `forward_paper_day`: `0`, `equity_4bp = equity_10bp = equity_20bp = rf_cum_equity = spy_cum_equity = 1.0`
- `next_trading_day`: `2026-12-21` (`td_to_month_end = 7`, `td_from_month_start = 15`)
- `active_window`: `false`, `triggered`: `false`
- `mtd_spread`: `+0.14%`, `sigma_20d`: `10.26%`, `signal_z`: `+0.014`
- `target_weights`: 전원 `0.0` (`cash_weight = 1.0`, `gross_exposure = 0.0`)

## 4. 전향 판정 기준 (`2027-06-30` 일괄 판정)

1. **생존 필수 조건 (`HYBRID_10BP` 및 `STRESS_20BP` 기준)**:
   - `2026-12-21..2027-06-30` 누적 수익률이 무위험(`rf_cum_equity`) 대비 양수(`ExRf > 0`)일 것
   - 가동 창(`active_window = true`) 구간 내부 손익이 양수일 것
   - `MDD <= 8.0%` (절댓값)
   - `max_conserve_err <= 1e-12` 및 거래일 원장 누락 `0`일
2. **오버레이 적합성 진단**:
   - 동기간 `inst_rp_cta_forward` (Layer 1)와 일별/월별 상관성을 계측해 분산·위기 방어 효과 유지 여부 확인
   - 미달 시 파라미터 수정·재검증 없이 영구 폐기(`PERMANENT_KILL`)
3. **알려진 경미 한계(비차단)**:
   - 일반담보(GC) ETF 대차료 미차감(연 `1.2..2.4 bps` 추정, 가동일 `9.74%` 기준)
   - Dev `mft_mech_flow`는 단리 `rf/252`, 본 엔진은 복리 `(1+irx/100)^(1/252)-1` (연 `<0.5 bp` 차이)

## 5. 참조 파일

- 원장: [forward_ledger.jsonl](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/f1_pension_rebal_forward/forward_ledger.jsonl)
- Day-0 스냅샷: [latest_allocation_2026_12_19.json](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/f1_pension_rebal_forward/latest_allocation_2026_12_19.json)
- 선행 M-Flow 요약: [mft_flow_summary.csv](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/mft_mech_flow/mft_flow_summary.csv)
- 의사결정 원장: [decisions-lft-mft-extreme.tsv](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/scratch/decisions-lft-mft-extreme.tsv)
