# 제1원칙 퀀트 마스터 전략서

> [!IMPORTANT]
> **핵심 결론 (Observed + Inferred)**
> 지금까지 실데이터로 검증한 단기 알파 `450`건(`alpha_hunt 0/250`, 주식토큰 `ST001..ST200 0/200`), 단판 Holdout 전 건(`alpha_hunt 0/8`, `ST066`, `LEAD_1_V2`), 그리고 `2025..2026` 2년 Holdout 본선 게이트 `3`건(`REGIME_DETECTOR`, `C3B_PM7`, `PORT_IVP/HRP_PM10`)은 전부 `PERMANENT_KILL`로 종결됐다. 이 결과는 파라미터 부족이나 운의 문제가 아니다. 로컬 O'Reilly 퀀트 지식베이스 `997`개 노트(신규 `100`권 + 플래그십 `9`권 정독)와 교차 대조하면, 실패는 **비용 기울기, 표본 폭 천장, 캐리 숏볼 역학, 저변동성 배분 함정, 레짐 타이밍 착시**라는 5가지 구조적 물리 법칙의 필연적 귀결이다. 개인 퀀트가 이길 수 있는 유일한 경로는 단기 캔들 예측을 영구 폐기하고 **Layer 0(미국 단기국채 기저선) + Layer 1(동결된 매크로 방어 코어 `inst_rp_cta_forward`) + Layer 2(표본 폭 `N`을 `200..500`개 개별주로 넓힌 저회전 횡단면 알파)**의 3계층 자본 구조를 세우는 것이다.

---

## 1. 제1원칙 진단. 왜 450개 이상 전략과 2년 Holdout은 실패했는가

검증 원장([alpha-hunt-v3-final-report.md](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/alpha-hunt-v3-final-report.md), [stock-token-200-report.md](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/stock-token-200-report.md), [regime-portfolio-2yr-holdout-report.md](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/regime-portfolio-2yr-holdout-report.md), [decisions-ops-run2.tsv](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/scratch/decisions-ops-run2.tsv))과 O'Reilly `997`개 노트([oreilly-100-books-quant-synthesis.md](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/oreilly-100-books-quant-synthesis.md), [oreilly-deep-cycle1-flagship7-synthesis.md](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/oreilly-deep-cycle1-flagship7-synthesis.md), [oreilly-deep-progress.tsv](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/scratch/oreilly-deep-progress.tsv))를 교차 검증하면 5가지 물리 법칙이 드러난다.

### 법칙 1. 비용 기울기와 신호 지평의 불일치

리밸런싱 주기가 짧을수록 거래비용 `1 bps` 증가당 Sharpe 하락 기울기가 가팔라진다.

- **문헌 실측 (Observed).** *Machine Learning for Trading, 3rd Ed* ([Ch.20](https://learning.oreilly.com/library/view/-/9781803246970/Text/Chapter_20.xhtml))는 7개 자산군 9개 케이스 스터디에서 검증 IC는 `9/9`가 양수였으나 Holdout 생존은 `5/9`에 불과함을 보였다. 전체 일간 횡단면 IC 상한은 `+0.085`, IC와 검증 Sharpe의 상관계수는 `0.34`(설명력 약 `12%`)였다. 특히 비용 기울기는 `8h` 크립토에서 약 `0.2 Sharpe/bps`, `15m` 나스닥-100에서 약 `0.1 Sharpe/bps`에 달했다. *Finding Alphas, 2nd Ed* ([Ch.7](https://learning.oreilly.com/library/view/-/9781119571216/c07.xhtml))에서도 5일 평균회귀 알파에 `20`기간 linear decay를 적용해야 일간 회전율이 `63%`에서 `19%`로 줄고 마진이 `3.9 bps`에서 `9.02 bps`로 살아났다.
- **우리 실측 (Observed).** `alpha_hunt` `250`건 중 생존은 `0/250`, 단판 Holdout은 `0/8`이었다. 주식토큰 `ST001..ST200` 역시 `0/200`이었고, Dev를 통과한 `ST066`은 미개봉 Holdout(`2026-10-01..2026-12-17`, `20 bps RT`)에서 연 회전율 `47.36x`에 짓눌려 CAGR `-23.36%`, `SR -0.997`, `MDD -15.30%`로 탈락했다. Dev에서 `+42.77%`, `SR 3.13`을 기록한 `LEAD_1_V2`도 동일 Holdout에서 CAGR `-0.81%`, `SR -0.305`, 상위 3일 제외 CAGR `-19.59%`로 붕괴했다.
- **구조적 결론 (Inferred).** 개인 계좌의 왕복 체결비용(`12..20 bps`, 스트레스 `20..40 bps`)에 `0.1..0.2 Sharpe/bps` 기울기를 곱하면, 단기 가격 캔들 알파는 총 Sharpe가 `2.0..4.0`을 넘지 않는 한 순 기대수익이 구조적 음수다. 모델 튜닝이 아니라 보유 지평 연장이 유일한 해법이다.

### 법칙 2. 근본 법칙 `SR = IR · sqrt(N) · TC`의 표본 폭(`N`) 천장

포트폴리오 Sharpe는 예측력(`IR`), 독립 베팅 수(`N`), 제약 전이계수(`TC`)의 곱에 묶여 있다.

$$SR \approx IR \cdot \sqrt{N_{\text{eff}}} \cdot TC$$

- **문헌 실측 (Observed).** *Advanced Portfolio Management* ([Ch.8](https://learning.oreilly.com/library/view/-/9781119789796/c08.xhtml), [Ch.10](https://learning.oreilly.com/library/view/-/9781119789796/c10.xhtml))은 실전 PM 대다수의 적중률이 `50.5%` 수준이며 성과 격차는 `N_eff` 승수에서 나온다고 증명했다. 지속가능 레버리지 부등식에서 `N`과 고유분산 비중(`% Idio Var`)이 작으면 실행 가능 레버리지 구간 자체가 소멸한다.

$$L_{\min} = \frac{r_{\min}\sqrt{N}}{\sigma \cdot SR} \le L \le \frac{d_{\max}\sqrt{N}}{\sigma(k|z_p| - SR)} = L_{\max}$$

  *Systematic Fixed Income* ([Ch.8](https://learning.oreilly.com/library/view/-/9781119900139/c08.xhtml#head-2-52))은 회사채 모멘텀에 `5%` 비중 상한과 `4x ADV` 제약만 걸어도 신호와 비중의 상관인 `TC`가 `1.0`에서 `0.60`으로 떨어진다는 사실을 보였다. *Finding Alphas, 2nd Ed* ([Ch.9](https://learning.oreilly.com/library/view/-/9781119571216/c09.xhtml))은 `250`거래일 백테스트에서 `|SR| > 2.0`이 순수 랜덤 시행 `20.87`회 만에 우연히 달성되며, `1,000`거래일 이상이어야 `13,700`회로 방어된다고 계산했다.
- **우리 실측 (Observed).** ETF `5..17`개 유니버스에서는 자산 간 상관 때문에 유효 독립 베팅 수 `N_eff`가 한 자릿수에 갇힌다. 이 상태에서 무레버리지 `SR 1.0+`를 억지로 만들려고 규칙과 제약을 덧대면 `TC`는 깎이고 과적합만 쌓인다. 실제로 10년 Dev에서 `SR 0.74`였던 `PORT_IVP_PM10`은 2년 Holdout에서 `SR 0.00`으로, `SR 0.69`였던 `PORT_REGIME_HRP_PM10`은 `SR -0.02`로 내려앉았다.
- **구조적 결론 (Inferred).** `5..17`개 ETF 조합의 현실적 무레버리지 상한은 `SR 0.5..0.7`이다. `SR >= 1.0`을 노리려면 파라미터를 늘릴 것이 아니라 종목 수 `N`을 `200..500`개 이상으로 넓혀야 한다.

### 법칙 3. 캐리의 반사적 숏볼 역학과 T-Bill 기준선

캐리 수익은 공짜 이자가 아니라 유동성 공급과 변동성 매도(short volatility)의 대가이며, 무위험금리(`Rf`)와 대기 현금 비용을 이겨야만 존재 의미가 있다.

- **문헌 실측 (Observed).** *The Rise of Carry* ([Ch.2](https://learning.oreilly.com/library/view/-/9781260458411/ch2.xhtml), [Ch.3](https://learning.oreilly.com/library/view/-/9781260458411/ch3.xhtml), [Ch.4](https://learning.oreilly.com/library/view/-/9781260458411/ch4.xhtml))은 통화 캐리와 파생 캐리가 모두 레버리지 변동성 매도 거래임을 규명했다. 꾸준한 수익이 자본 유입과 레버리지를 키워 스스로 크래시를 일으키는 반사적 구조이며, `33`년 선진국 통화 백테스트에서 `10%` 드로다운은 최근 들어 주식 급락과 변동성 급등에 강하게 동조화됐다. *Machine Learning for Trading, 3rd Ed* ([Sec. 1.4](https://learning.oreilly.com/library/view/-/9781803246970/Text/Chapter_1.xhtml#_idParaDest-35))의 `98`년 AQR 팩터 GMM에서도 Risk-Off 국면의 `Carry` 수익률은 `-0.6%`로 음수 전환했다.
- **우리 실측 (Observed).** 2년 Holdout(`2025-01-01..2026-12-17`, BIS `Rf 4.06%`)에서 본선 전략 `C3B_PM7_2021_EXISTING` (`STRESS_20BP`)은 CAGR `3.08%`, `ExRf -0.98%`, `SR(Rf) -11.31`로 전 비용 구간(`MAKER_6BP 3.23%`부터 `SEVERE_40BP 2.87%`까지)에서 미국 단기국채에 패배했다. 2년 동안 `CARRY_RICH` (`7d >= 12% APR` 3거래일 연속)는 `0`일이었고, 포지션 가동률은 `15.4%`에 그쳤다. 거래소 즉시 진입용 무이자 USDT 대기 버퍼(`~10%`)가 연 `-41 bps` 현금 드래그를 만들고 T-Bill 이동 마찰(`25 bps/yr`)이 겹친 결과다. 유휴 현금 파킹이 없는 현행 `pm_paper_live` (`C1_PM3_NO_PARK`)는 연 `0.36%` (`ExRf -3.70%`)에 머물렀다. `alpha_hunt` Phase 3 단판 Holdout `#236 SPC3C` (`3.66%` vs `^IRX 3.80%`, 무포지션 `69.01%`)과 `#247 CMQ1` (`3.73%`, 유휴현금 `99%`, 체결 `1`건)도 동일한 구조로 탈락했다.
- **구조적 결론 (Inferred).** `Rf`가 `4%` 내외인 고금리 구간에서는 거래소에 무이자 담보를 묶어 두는 단일 거래소 크립토 캐리가 단기국채 ETF(`SGOV`, `SHV`)보다 구조적으로 불리하다. 캐리는 상시 가동 전략이 아니라 스프레드가 충분히 벌어질 때만 켜는 조건부 오버레이로 격하해야 한다.

### 법칙 4. 역변동성(`IVP`/`HRP`)의 저변동성·좌편향 함정

변동성의 역수만 보고 자본을 배분하는 알고리즘은 기대초과수익과 분포의 왜도를 무시한다.

- **문헌 실측 (Observed).** *Algorithmic Short Selling with Python, 2nd Ed* ([Ch.9](https://learning.oreilly.com/library/view/-/9781806025930/Text/Chapter_9.xhtml))은 좌편향(평균회귀, 캐리)과 우편향(추세추종) 전략 혼합 스트레스 테스트 `6`종 평균에서 `HRP` (`SR 0.33`), `RP` (`0.36`), `MVO` (`0.39`)가 단순 동일가중 `EW` (`0.74`)에 크게 패배함을 증명했다. 고전 배분기는 붕괴 직전 저변동 좌편향 전략 비중을 키우고 우편향 볼록성을 줄이기 때문이다. *Introduction to Risk Parity and Budgeting* ([Ch.2](https://learning.oreilly.com/library/view/-/9781482207163/chapter-35.html), [Ch.6](https://learning.oreilly.com/library/view/-/9781482207163/chapter-71.html))은 `ERC`가 동일 샤프와 균일 상관 하에서만 접선 포트폴리오와 일치하며, 변동성만 낮추는 `S&P 100` 최소분산 지수는 거시 리스크의 `64.7%`가 금리 리스크(시총가중 `6.0%`)로 쏠리는 채권화 부작용을 낳는다고 보였다.
- **우리 실측 (Observed).** 2년 Holdout `PORT_REGIME_HRP_PM10`에서 `S6_PM10_REAL`은 대부분을 현금과 T-Bill로 보내며 실현변동성이 `0.15%`에 불과했다. HRP 배분기는 이 초저변동성에 반응해 `S6`에 상한선인 평균 `35.2%` 비중을 고정했다. 여기에 `S5_CRYPTO_VOLTARGET_TREND` (`17.1%`)가 더해져 전체 자본의 `52.3%`가 초과수익 음수 슬리브(`S6 ExRf -1.05%`, `S5 ExRf -3.46%`)에 묶였다. 크립토를 제외한 `PORT_PURE_TRADFI_REGIME_HRP`는 CAGR `+5.83%`, `ExRf +1.77%`, `SR 0.28`로 모든 크립토 혼합형보다 연 `1.6..2.0%p` 높았다.
- **구조적 결론 (Inferred).** 현금성 초저변동성 슬리브와 위험 프리미엄 슬리브를 같은 역변동성 최적화기에 넣는 설계는 수학적 결함이다. 리스크 패리티는 기대초과수익이 양수인 독립 위험 자산끼리만 계산해야 한다.

### 법칙 5. 레짐은 리스크 렌즈이지 수익 타이밍 도구가 아니다

변동성 레짐과 구조변화 지표는 위험 팽창을 조기에 경고하지만, 이를 수익 타이밍이나 공격적 비중 축소에 쓰면 반등 수익을 잃는다.

- **문헌 실측 (Observed).** *Machine Learning for Trading, 3rd Ed* ([Sec. 1.4](https://learning.oreilly.com/library/view/-/9781803246970/Text/Chapter_1.xhtml#_idParaDest-35))에서 Risk-Off 변동성은 Risk-On의 `2.2`배(`19.1%` vs `8.6%`), MDD는 `-77%` vs `-23%`였으나 `98`년간 평균 `4`개월마다 전환돼 전술 매매 타이밍으로는 노이즈가 컸다. *Advanced Portfolio Management* ([Ch.9](https://learning.oreilly.com/library/view/-/9781119789796/c09.xhtml))은 `Student-t(df=6)` 5년 시뮬레이션으로 `Loss/Vol = 1.4` 손절의 효율성을 계산했다. 원천 `SR 2.0` 전략은 `96%` 효율을 유지했지만, `SR 0.5` 전략은 회복기 기회비용 때문에 효율이 `58%`로 급락했다.
- **우리 실측 (Observed).** 두 건의 독립 데이터가 같은 결론을 가리킨다.
  1. 2년 Holdout에서 `regime_detector`의 `VOL_CRISIS` (`48`일)는 미래 20일 실현변동성(`27.79%` vs `VOL_CALM 13.04%`, `+14.76%p`)을 정확히 분리했다. 그러나 정작 `VOL_CRISIS` 직후 `20`일 연환산 수익률은 `SPY +46.93%`, `BTC +127.70%`의 급격한 V자 반등이었다.
  2. [dev_verification_2015_2024.json](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/inst_rp_cta_forward/dev_verification_2015_2024.json) (`2015..2024`, `2,516`거래일, `20 bps RT`)에서 구조변화 지표 `SMT > 2.0`이 `571`거래일(`22.7%`) 발동하며 강세장에서도 노출을 `0.60x`로 깎았다. 그 결과 `INST_RP_CTA`는 `INST_RP_CTA_NO_RISK_LENS` 대비 MDD를 `-9.60%`에서 `-8.19%`로 줄였지만, CAGR은 `5.78%`에서 `4.48%`로, Sharpe는 `0.57`에서 `0.47`로 하락했다.
- **구조적 결론 (Inferred).** 레짐 판독기는 진입과 청산의 타이밍 신호가 아니라 포지션 상한과 마진 붕괴 방어용 리스크 렌즈로만 써야 한다. 저샤프(`0.5`대) 전략에 잦은 디레버리징을 걸면 생존 보험료가 초과수익을 잠식한다.

### 5대 물리 법칙과 우리 실측 대조표

| 물리 법칙 | 핵심 수식 또는 메커니즘 | O'Reilly 문헌 근거 (Observed) | 우리 캠페인 실측 (Observed) |
| --- | --- | --- | --- |
| 1. 비용 기울기 | 보유 지평 단축 시 `Sharpe/bps` 급증 | *ML4T 3e* Ch.20 (`8h` 크립토 `~0.2`, `15m` 나스닥 `~0.1 Sharpe/bps`) | `alpha_hunt 0/250`, `ST001..200 0/200`, `LEAD_1_V2` Holdout `-0.81%`, `ST066` `-23.36%` |
| 2. 표본 폭 천장 | `SR = IR * sqrt(N) * TC` | *APM* Ch.8/10, *Sys. Fixed Income* Ch.8 (`TC 1.0 -> 0.60`), *Finding Alphas* Ch.9 (`250d` `|SR|>2` = `20.87`회) | ETF `5..17`개 과적합 붕괴 (`PORT_IVP` `SR 0.74 -> 0.00`, `PORT_HRP` `0.69 -> -0.02`) |
| 3. 캐리 숏볼 | 반사적 크래시 + 대기 현금 드래그 | *Rise of Carry* Ch.2..4, *ML4T 3e* Sec. 1.4 (`Risk-Off Carry -0.6%`) | `C3B_PM7` Holdout `3.08%` vs `Rf 4.06%`, `CARRY_RICH 0`일, 가동률 `15.4%`, 드래그 `-41 bps/yr` |
| 4. 역변동성 함정 | 저변동 좌편향 비중 극대화 | *Bernut* Ch.9 (`EW 0.74 > HRP 0.33 / RP 0.36`), *Roncalli* Ch.2/6 (`MV` 금리 `64.7%`) | `S6` (`Vol 0.15%`)가 `35.2%` 상한 독식, 크립토 `52.3%` 묶임 (`Pure TradFi +5.83%` 우위) |
| 5. 레짐 타이밍 착시 | 저샤프 손절 기회비용 + V자 반등 | *ML4T 3e* Sec. 1.4 (`4`개월 전환), *APM* Ch.9 (`SR 0.5` 효율 `58%`) | `VOL_CRISIS` 직후 `SPY +46.93%` 반등, `SMT > 2.0` `571/2516`일 발동 (`Dev SR 0.57 -> 0.47`) |

---

## 2. 개인 퀀트가 실제로 이길 수 있는 비대칭 구조

개인 퀀트는 초저지연 인프라, L2 오더북 리베이트, 유료 대안데이터에서 기관을 이길 수 없다. 반대로 개인은 *Quantitative Momentum* ([Ch.2](https://learning.oreilly.com/library/view/-/9781119237198/c02.xhtml), [Ch.3](https://learning.oreilly.com/library/view/-/9781119237198/c03.xhtml), [Ch.7](https://learning.oreilly.com/library/view/-/9781119237198/c07.xhtml))이 지목한 기관의 세 가지 족쇄에서 자유롭다. 분기말 보고서용 윈도드레싱 의무가 없고, `3..5`년 상대 부진으로 해고되는 커리어 리스크가 없으며, 대규모 AUM 유동성 제약 없이 `40..80`개 종목에 동일가중 집중 투자를 할 수 있다. 이 비대칭 우위를 자본 배분으로 옮기면 3계층 구조가 된다.

### Layer 0. 기저선과 안전마진 (`SGOV`/`SHV` + 조건부 캐리 오버레이)

- **상시 기준선 (Observed Baseline).** 현금 대기 자본의 기본 위치는 미국 단기국채 ETF(`SGOV` 또는 `SHV`)다. `2026-12` BIS 정책금리는 `4.125%`, 2년 Holdout 복리 `Rf`는 `4.06%`이며 거래소 파산과 청산 리스크가 `0`이다. 지난 2년간 테스트한 거의 모든 자동매매 전략이 이 단순 기준선에 패배했다.
- **조건부 크립토 캐리 오버레이 (Rule).** 크립토 캐리는 포트폴리오 최적화기(`ERC`, `HRP`)에서 완전히 떼어 낸다. 오직 `binance_7d_funding_apr - Rf >= +4.0%p` 이고 `live_basis >= 0 bps`인 두 조건을 동시에 충족할 때만 유휴 현금의 일부를 한시적으로 배정한다.
- **현재 라이브 상태 (Observed, `2026-12-19`).** [latest_allocation_2026_12_19.json](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/inst_rp_cta_forward/latest_allocation_2026_12_19.json) 기준 `binance_7d_funding_apr`은 `4.17%`, `BIS Rf`는 `4.125%`(스프레드 `+0.04%p < 4.00%p`), 라이브 베이시스는 `-6.02 bps`(사전등록 스냅샷 기준 `-5.26 bps`)다. 따라서 `CARRY_OVERLAY_GATE`는 `false`이며 크립토 캐리 비중은 `0%`다.

### Layer 1. 코어 매크로 방어 분산 (`inst_rp_cta_forward`, 구축 및 Day-0 동결 완료)

[prereg-inst-rp-cta-forward-2026-12-19.md](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/prereg-inst-rp-cta-forward-2026-12-19.md)와 [dev_verification_2015_2024.json](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/inst_rp_cta_forward/dev_verification_2015_2024.json)에 고정된 Layer 1 코어 엔진은 앞선 실패 원인을 구조적으로 제거한 3슬리브 전통자산 분산 구조다.

- **슬리브 구성 (Observed).**
  1. `RP_ERC` (*Roncalli* Ch.2/6). `SPY`, `TLT`, `IEF`, `GLD`, `DBC` 5개 자산에 동일 리스크 기여도(`erc_max_rc_err = 9.93e-13`)를 배분하고 인플레이션 충격 시 예산을 조정한다.
  2. `CTA_SYM_TREND` (*Kaminski* Ch.3/5/7/14 + *Finding Alphas* Ch.7). 주식 롱편향을 제거한 대칭 롱숏 멀티스피드 추세추종에 `20`일 감쇠(`20d decay`)를 얹어 회전율을 억제하고 `100`일 `MDI`를 계측한다.
  3. `QM_12_1M_SECTOR` (*Gray & Vogel* Ch.5/6). 미국 섹터 ETF에서 `12-1m` 모멘텀, `FIP` 경로 매끄러움, `Rf` 게이트를 통과한 상위 3개 섹터를 선정한다.
- **결합과 직교성 (Observed).** 3개 슬리브는 초저변동성 캐리를 배제한 상태에서 *Paleologo* `1/sigma` 리스크 패리티로 결합한다. Dev 10년 일별 수익률 상관계수는 `CTA vs RP +0.021`, `CTA vs QM -0.130`, `RP vs QM +0.454`로 추세 슬리브의 방어 분산이 유지된다.
- **Dev `2015..2024` 실측 (`20 bps RT`, `holdout_rows=0`).**

| 전략 | CAGR | ExRf | 연변동성 | Sharpe(Rf) | MDD | Boot90 MDD | 2022년 수익률 | 연간 회전율 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `INST_RP_CTA` (주력) | 4.48% | +2.67% | 5.87% | 0.47 | -8.19% | -15.31% | **-0.92%** | 13.97x |
| `INST_RP_CTA_NO_RISK_LENS` | 5.78% | +3.97% | 7.17% | 0.57 | -9.60% | -18.16% | **+0.36%** | 10.19x |
| `EQUAL_WEIGHT_3_SLEEVE` | 5.96% | +4.15% | 7.37% | 0.58 | -12.96% | -19.61% | +1.18% | 5.84x |
| `60_40_BENCHMARK` | 8.28% | +6.47% | 10.28% | 0.65 | -21.18% | -28.91% | **-16.61%** | 0.33x |

- **Day-0 동결 배분 (`2026-12-19`, 종가 `2026-12-18`).** 총노출 `53.39%`, 순노출 `52.14%`, 잔여 `SGOV/SHV 46.61%`로 동결했다. 국채(`IEF +14.13%`, `TLT +9.86%`), 원자재(`DBC +6.55%`), 주식(`SPY +5.16%`, `XLB/XLE/XLK` 각 `+4.79%`), 금(`GLD +2.70%`), 소폭 숏(`EEM -0.17%`, `EFA -0.21%`, `QQQ -0.24%`) 구성이다.
- **현실적 기대치 (Inferred).** Layer 1의 역할은 폭락장 생존과 저변동 복리다(`2022`년 60/40 `-16.61%` 대비 `-0.92%`). 현실적 기대치는 무레버리지 `SR 0.5..0.7`, `MDD <= 10%`, 월 `1..2`회 저회전이다. 이 계층에 `SR 1.0+`를 요구하면 안 된다.

### Layer 2. 진짜 `SR >= 1.0` 알파 후보 3선 (제1원칙 비교)

Layer 0과 Layer 1이 자본의 하방을 지키는 동안, 포트폴리오 전체의 위험조정수익을 `SR >= 1.0` 영역으로 끌어올릴 알파 엔진 후보 3가지를 제1원칙으로 비교한다.

| 비교 항목 | 후보 B1 (최우선 추천). 미국 대형주 `50/50 QV + QM` + `FIP` + Smart Quarterly + 고유변동성 타깃팅 | 후보 B2. S&P 500 옵션 VRP (`50%` 익절, `33..50%` 델타조정 수직 스프레드 및 커버드콜) | 후보 B3. 선물 기간구조 롤수익률 + 대칭 추세추종 |
| --- | --- | --- | --- |
| **경제적 수익 원천** | 가치 오가격 + 정보 연속성 과소반응(`FIP`) + 분기말 기관 윈도드레싱 선취 | 변동성 위험 프리미엄(IV > RV), 꼬리 보험 매도 대가 | 채권·원자재·통화 선물 곡선의 롤수익률 + 거시 발산 추세 |
| **`N` 확장과 `SR` 경로** | `9`개 ETF에서 `200..500`개 미국 대형주로 확장해 `sqrt(N)` 천장 돌파. 롱숏/베타헤지 + `% Idio Var 70..75%`로 `SR 1.0+` 추구 | 지수 단일 기초자산(`N` 작음) 대신 만기·행사가 분산. 단 좌편향 꼬리 리스크가 커서 단독 고레버리지 위험 | 채권·원자재·통화·주가지수 `20..40`개 선물 시장으로 분산. ETF 채권 레벨 `99%+` 집중 탈피 |
| **회전율과 비용 내성** | 연 `4`회(`2·5·8·11`월) 리밸런싱으로 회전율 극소화. 대형주 유동성(`>= $1M` 출구유동성)으로 슬리피지 통제 | 높음. bid-ask 스프레드가 스큐 알파를 쉽게 상쇄(*Inside Volatility Filtering 2e* Ch.3 경고) | 낮음. 월간·분기 만기 롤오버 중심. 선물 거래비용은 현물 ETF 대비 낮음 |
| **핵심 문헌 실측** | *Gray & Vogel* Ch.6(`FIP +4.12%p/yr`), Ch.7(`Smart Quarterly +91 bps/yr`), Ch.9(`50/50 QV+QM 18.10%`, `SR 0.66`, `+12m SMA MDD -60% -> -26%`); *Paleologo* Ch.6.6/7/10(고유변동성 타깃팅 `+10.6..12.0%`, `% Idio Var 70..75%`) | *Listed Volatility* Ch.9(분산 시간 가법성, OTM 정적 복제); *Trading Options for Edge 2e* Ch.9(`50%` credit 익절, `1..2`일 조기청산, `33..50%` 델타 축소); *Inside Volatility Filtering 2e* Ch.3(`40`건 bid-ask 손실) | *Kaminski* Ch.6(CTA 샤프의 `~38%`, 채권 `59%`, 원자재 `53%`가 롤수익률, 담보 T-Bill MDD `-350 bps`); *Roncalli* Ch.4(롱온리 채권 레벨 `99%+` 한계) |
| **선결 데이터 조건** | 상장폐지 포함 미국 주식 일봉 + SEC EDGAR PIT(`filing_date`) 재무 데이터 | 실제 bid/ask 포함 히스토리컬 SPX/SPY 옵션 체인(CBOE DataShop, ORATS 등 유료 필수) | 만기별 실제 선물 정산가, 롤오버 일정, 미결제약정, 증거금 시계열 + IBKR/CME 계좌 |
| **개인 실행 난이도** | **중간 (가장 현실적)**. 일반 미국 주식 계좌로 즉시 집행 가능 | **높음**. 옵션 데이터 유료, 마진콜과 감마 리스크 실시간 감시 필요 | **중상**. 최소 계약 단위(마이크로 선물 포함) 때문에 초기 자본 규모 제약 존재 |
| **핵심 실패 리스크** | 생존편향 데이터 오염, 가치·모멘텀 동반 팩터 크래시, 숏 측 스퀴즈(*Bernut* Ch.7) | 변동성 급등 시 숏볼 손실 폭발, bid-ask 비용에 의한 기대수익 소멸 | 소액 계좌에서 계약 단위 이산화(rounding error)로 리스크 패리티 붕괴 |

#### 후보 B1(최우선 추천) 상세 설계 원칙

1. **표본 폭(`N`)과 유동성 관문.** 미국 중·대형주(NYSE 시총 상위 `40..50`백분위 초과, 일평균 거래대금 기준 출구유동성 `>= $1M`) `200..500`개 풀에서 시작한다. 소형주 초고수익 착시(*ML4T 3e* Ch.20의 `1..5% ADV` 제약)를 배제한다.
2. **신호 통합(`Integrating`)으로 상쇄 비용 제거.** *Systematic Fixed Income* Ch.8 원칙에 따라 정량가치(`QV`, 예: `EBIT/EV` + 재무건전성)와 정량모멘텀(`QM`, `12-1m` 수익률 + `FIP` 연속성)을 단일 리밸런싱 파이프라인에서 통합 점수화하거나 연 1회 50/50 재균형으로 상쇄 매매를 줄인다.
3. **캘린더 구조 활용.** *Gray & Vogel* Ch.7에 따라 분기말(`3·6·9·12`월) 직전인 `2·5·8·11`월 말에 비중첩 연 `4`회 리밸런싱한다. 거래 횟수를 늘리지 않고 기관 윈도드레싱(`3.10%` vs `0.59%`)과 12월/1월 조세 매매 흐름을 선취한다(`+91 bps/yr`).
4. **고유변동성 타깃팅과 `% Idio Var` 통제.** *Paleologo* Ch.6.6과 Ch.7에 따라 단순 동일금액 대신 종목별 고유변동성 역수로 사이징한다. 롱온리 `50/50 QV + QM` 단독의 장기 기대 Sharpe는 `0.65..0.75` 수준이다. `SR >= 1.0`을 목표로 삼는 2단계 확장에서는 지수 선물/ETF 베타 헤지 또는 롱숏 구조로 `% Idio Var`를 `70..75%` 대역(`50%` 미만 금기, `75%` 초과 수확체감)에 맞추고, *Bernut* Ch.7 규칙(혼잡숏 `> 50%` 배제, 역베타 중립화)과 정적 단일팩터 한도로 숏 스퀴즈를 막는다.

#### 후보 B2와 B3의 조건부 보류 이유

- **B2(옵션 VRP)를 2순위로 두는 이유.** *Inside Volatility Filtering 2e* Ch.3의 실증(`SPX 10% OTM` 스큐 `40`건이 mid에서는 이익이나 bid-ask 차감 후 손실)이 보여주듯, 옵션 전략은 실제 bid/ask 히스토리컬 체인 없이 백테스트하면 가짜 알파가 나온다. 유료 옵션 데이터 확보 전에는 착수하지 않는다.
- **B3(선물 롤수익률 + CTA)를 3순위로 두는 이유.** *Kaminski* Ch.6이 증명한 `38%` 롤수익률 알파(채권 `59%`, 원자재 `53%`)는 ETF 프록시(`TLT`, `DBC`)로는 온전히 수취할 수 없다. 실제 CME 선물(마이크로 계약 포함)을 여러 자산군에 동시 분산하려면 계약 단위 최소 증거금 규모가 필요하므로, Layer 1과 B1이 검증된 뒤 자본 규모에 맞춰 확장한다.

---

## 3. 영구 폐기(`DROP_YAGNI`) 목록과 다음 6개월 실행 로드맵

### 3.1 영구 폐기(`DROP_YAGNI`) 4대 항목

아래 4가지는 이미 충분한 실증으로 기각됐으므로 향후 재시도나 토론을 금지한다.

1. **`15m..8h` 단기 가격 캔들 기반 크립토·주식토큰 알파.** `450`건 전멸과 `0.1..0.2 Sharpe/bps` 비용 기울기로 리테일 비용 구조에서 음의 기대수익이 입증됐다. L2 오더북과 메이커 리베이트(`<= 2 bps`) 인프라가 없는 한 영구 폐기한다.
2. **소진된 `2025..2026` Holdout 데이터 재튜닝과 사후 승격.** 이미 열어 본 `2025..2026` Holdout에서 나온 `ST066_LONG_ONLY`, `META7B 75/25`, `S2_INFLATION_AWARE_RP` 단독 수치를 합격으로 바꾸거나 같은 구간에서 파라미터를 다시 맞추는 행위를 금지한다.
3. **유휴 현금 파킹 없는 단일 거래소 PM 캐리 실자금 투입.** `C1_PM3_NO_PARK` (`0.36%`), `C3B_PM7` (`3.08% < Rf 4.06%`), 현재 라이브 베이시스 `-6.02 bps` 모두 단기국채에 패배했다. `CARRY_OVERLAY_GATE`가 `true`로 바뀌고 `VIP 0` 미실현 손익 이자 규칙을 소액 실측하기 전까지 실자금 `0`원을 유지한다.
4. **교재·논문 코드의 무검증 복붙.** 이번 `100`권 + 플래그십 정독에서 원문 자체의 치명 버그와 수식 오기를 다수 적발했다(*Learn Algorithmic Trading*의 `risk_violated` 청산 차단, *Python for Algorithmic Trading Cookbook 2e*의 `.sum()` 8배 과대와 미래참조, *AFML* Ch.17 대립가설 오기, *APM* 표 불일치, *Kaminski* Ch.6 각주 5 콘탱고/백워데이션 기울기 반전, *Bernut* Ch.9 `temporary_boost` 선행편향). 모든 외부 아이디어는 자산보존, 미래참조 뮤테이션, 체결 지연 단위테스트를 통과한 Go 엔진으로만 재구현한다.

### 3.2 다음 6개월 실행 로드맵 (`2026-12-21..2027-06-30`)

#### Track 1. `inst_rp_cta_forward` 전향 페이퍼 관측과 실투입 판정 (진행 중)

- **실행 규율.** `2026-12-21`부터 `2027-06-30`까지 파라미터를 동결한 채 매일 장 마감 후 [run-daily-forward.sh](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/inst_rp_cta_forward/run-daily-forward.sh)로 [forward_ledger.jsonl](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/inst_rp_cta_forward/forward_ledger.jsonl)을 누적한다.
- **소액 실투입 전환 조건 (`2027-06-30` 일괄 판정).** 아래 5개 조건을 모두 통과할 때만 총 금융자산의 `10..20%`로 소액 실투입을 시작한다.
  1. `20 bps RT` 비용 차감 후 `ExRf > 0%`
  2. `Sharpe(Rf) >= 0.50`
  3. `MDD <= 10.0%` (절댓값)
  4. 자금 보존 오차 `max_conserve_err <= 1e-12` 및 거래일 원장 누락 `0`일
  5. Day 1+ `SAR` 영속 상태 파일 보강 완료 + Gate B(`INST_RP_CTA` vs `INST_RP_CTA_NO_RISK_LENS`) 비교로 `SMT > 2.0` 드래그 여부 확정
- **탈락 시 행동.** 게이트 미달 시 파라미터를 재튜닝하지 않는다. 자본은 Layer 0(`SGOV/SHV`)과 단순 정적 `RP_ERC` 기준선에 두고 Layer 2 연구로 집중한다.
- **병행 관측.** 이미 동결된 `wknd_forward_paper` 3개 주말 롱 북은 월요일 정산까지 무개입 기록만 유지한다. `pm_paper_live`는 실자금 `0`원을 유지하되, 추후 고펀딩 국면 대비용으로 페이퍼 엔진의 WebSocket 시세 전환과 `HTTP 429` 백오프만 선택 정비한다.

#### Track 2. 후보 B1 (`50/50 QV + QM + FIP`) 착수 전 데이터 확보 및 검증 일정

B1 착수의 최대 병목은 모델이 아니라 **생존편향 없는 Point-in-Time(PIT) 데이터**다. 무료 Yahoo Finance나 Stooq 일봉은 상장폐지 종목이 빠져 있어 백테스트가 왜곡되므로, 데이터 관문을 통과하기 전에는 백테스트를 실행하지 않는다.

- **B1 필수 데이터 체크리스트 (착수 선결 조건).**
  1. **PIT 재무 데이터 (`occurrence` + `arrival` 이중 타임스탬프).** 미국 SEC EDGAR Company Facts JSON 및 XBRL 벌크 데이터(무료)에서 `filing_date`를 `arrival`로, `end`를 `occurrence`로 분리 적재한다.
  2. **상장폐지 포함 미국 주식 가격·시총·거래대금.** 무료 소스만으로는 상폐 종목이 누락되므로, 착수 전 저비용 상폐 포함 데이터(예: Nasdaq Data Link Sharadar `SF1 + SEP`, 또는 Tiingo/Polygon 상폐 포함 일봉 + SEC EDGAR CIK 매핑) 확보 여부를 먼저 결정한다.
  3. **무결성 감사 기준.** 상장폐지 종목 수익률(상폐 당일 손실 포함) 반영 여부, 액면분할·배당 수정 정합성, `filing_date` 이전 재무 정보 사용 `0`건.

- **월별 마일스톤 (`2027-01..2027-06`).**

| 시점 | Track 1 (`inst_rp_cta_forward`) | Track 2 (후보 B1 `QV + QM + FIP`) | 의사결정 관문 |
| --- | --- | --- | --- |
| **M1 (`2027-01`)** | 전향 원장 1개월 차 무결성 점검(누락 `0`일) | PIT 재무(SEC EDGAR) + 상폐 포함 주가 데이터 조달 및 스키마 감사 | 상폐 포함 데이터 미확보 시 B1 백테스트 보류 |
| **M2 (`2027-02`)** | `SMT` 발동 빈도와 `NO_RISK_LENS` 괴리 1차 기록 | Go 기반 B1 엔진 구현(자산보존·미래참조 뮤테이션 `-race` 테스트) + `2010..2022` Dev 검증 | Dev에서 `FIP`·`Smart Quarterly`·`Boot90 MDD` 건전성 미달 시 중단 |
| **M3 (`2027-03`)** | 분기 중간 점검 (`MDD <= 10%` 추적) | B1 적대적 감사(`20/40 bps`, `+1d` 지연, `% Idio Var`, 단일팩터 한도) + `2023..2026` 미개봉 단판 Holdout 사전등록 및 실행 | Holdout 통과 시 전향 원장 승격, 실패 시 `PERMANENT_KILL` |
| **M4 (`2027-04`)** | 4개월 차 누적 `ExRf` 및 회전율 점검 | B1 통과 시 `2027-05` Smart Quarterly 진입용 전향 페이퍼 원장 구축. 실패 시 후보 B3(마이크로 선물) 데이터 타당성 조사 | B1 통과 여부에 따라 Layer 2 경로 확정 |
| **M5 (`2027-05`)** | 5개월 차 Gate B 진단 정리, Day 1+ `SAR` 영속 상태 코드 준비 | B1 전향 페이퍼 1차 리밸런싱(`5`월 말 종가) 개시 | 무개입 기록 개시 |
| **M6 (`2027-06`)** | `2027-06-30` Gate A/B 최종 판정 | B1 전향 페이퍼 1개월 차 점검 | Gate A/B 통과 시 Layer 1 소액 실투입(`10..20%`) 개시 |

#### 주간 및 월간 운영 점검 기준

- **주간 점검 (매주 토요일, 10분).**
  1. [forward_ledger.jsonl](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/inst_rp_cta_forward/forward_ledger.jsonl) 직전 5거래일 행 누락 여부와 `max_conserve_err <= 1e-12` 확인.
  2. `CARRY_OVERLAY_GATE` 상태(`7d funding - Rf >= +4.0%p` 및 `basis >= 0`) 확인. `false`면 무행동 유지.
  3. `wknd_forward_paper` 주말 스냅샷 기록 여부 확인.
- **월간 점검 (매월 마지막 영업일, 30분).**
  1. `INST_RP_CTA`와 `INST_RP_CTA_NO_RISK_LENS`, `60/40`, `SGOV/SHV`의 누적 `ExRf`와 `MDD` 비교.
  2. `SMT > 2.0` 누적 발동 일수와 수익 드래그 계측(수정 금지, Gate B 판정 자료로만 누적).
  3. Track 2(B1) 월별 마일스톤 통과 여부와 데이터·코드 감사 결과 기록.

---

## 4. 관찰 / 추론 / 미확인 구분

### 관찰 (Observed)

- **캠페인 누적 성적.** `alpha_hunt 0/250` (단판 Holdout `0/8`), 주식토큰 `ST001..ST200 0/200` (`ST066` Holdout `-23.36%`, `SR -0.997`), `LEAD_1_V2` Holdout `-0.81%` (`SR -0.305`), 2년 Holdout 본선 `3`개 게이트(`REGIME_DETECTOR`, `C3B_PM7`, `PORT_IVP/HRP_PM10`) 전부 `PERMANENT_KILL`.
- **2년 Holdout 실측 수치 (`2025-01-01..2026-12-17`, BIS `Rf 4.06%`).** `C3B_PM7` (`STRESS_20BP`) CAGR `3.08%`, `CARRY_RICH 0`일, 가동률 `15.4%`, 무이자 버퍼 드래그 `-41 bps/yr`, `C1_PM3_NO_PARK 0.36%`. `PORT_REGIME_HRP_PM10` CAGR `3.92%`, `S6` (`Vol 0.15%`) 평균 비중 `35.2%`, `PORT_PURE_TRADFI_REGIME_HRP +5.83%`. `VOL_CRISIS` (`48`일) Fwd20 RV `27.79%` vs `VOL_CALM 13.04%`, 동기간 `SPY` Fwd20 연환산 `+46.93%`.
- **`inst_rp_cta_forward` Dev 및 Day-0 동결.** `2015..2024` (`20 bps RT`, `holdout_rows=0`)에서 `INST_RP_CTA` CAGR `4.48%`, `SR 0.47`, `MDD -8.19%`, `2022 -0.92%` (`60/40 -16.61%`), `SMT > 2.0` `571/2516`일 발동. `INST_RP_CTA_NO_RISK_LENS` CAGR `5.78%`, `SR 0.57`, `MDD -9.60%`. Day-0(`2026-12-19`) 총노출 `53.39%`, `SGOV/SHV 46.61%`, `CARRY_OVERLAY_GATE false`.
- **O'Reilly 로컬 KB 검증.** SQLite `notes` 총 `997`건(`100`권 신규 독서 누적 `924`건 + Cycle 1 플래그십 `7`권 `55`건 + Wave 4 Bernut·Gray & Vogel·Tim Lee `18`건), 본문에 인용한 모든 문헌 수치와 교재 오류 목록은 저장된 노트 원문과 일치한다.

### 추론 (Inferred)

- 과거 `450+` 전략과 2년 Holdout 실패는 단기 비용 기울기, ETF 표본 폭 천장, 캐리 숏볼 역학, 저변동성 역변동성 함정, 저샤프 레짐 타이밍 손실이라는 5개 구조적 법칙에서 비롯됐다.
- 개인 퀀트가 `SR >= 1.0`에 가장 현실적으로 접근할 수 있는 Layer 2 후보는 B1(미국 대형주 `50/50 QV + QM` + `FIP` + `2·5·8·11`월 Smart Quarterly + 고유변동성 타깃팅)을 Layer 1(`inst_rp_cta_forward`)과 결합하거나 베타 중립화하는 경로다.
- B2(옵션 VRP)와 B3(선물 롤수익률 + CTA)는 경제적 근거는 견고하지만, 개인 환경에서는 유료 옵션 bid/ask 데이터와 선물 계약 단위 증거금 장벽 때문에 B1 이후 단계로 배치하는 것이 타당하다.

### 미확인 (Unknown)

- 동결된 `inst_rp_cta_forward`가 미관측 전향 구간(`2026-12-21..2027-06-30`)에서 Gate A(`ExRf > 0%`, `SR >= 0.50`, `MDD <= 10%`)를 통과할지 여부와, `SMT > 2.0`의 강세장 드래그가 외표본에서도 반복될지 여부는 `2027-06-30`까지 미확인이다.
- 후보 B1(`50/50 QV + QM + FIP + Smart Quarterly + 고유변동성 타깃팅`)이 `2010..2026` 상장폐지 포함 실데이터와 스트레스 비용(`20..40 bps RT`), 롱숏 대차비용 하에서 실제로 `SR >= 1.0`을 달성할지 여부는 상폐 포함 PIT 데이터 확보와 단판 Holdout 전까지 미확인이다.
- `Binance VIP 0` 실계좌에서 `AutoRepay=true` 설정 시 미실현 선물 손실이 실제 차입이자 산정에 포함되는지 여부는 소액 실계좌 검증 전까지 미확인이다.
- O'Reilly Cycle 2 잔여 도서(*Testing and Tuning Market Trading Systems*, *Systematic Fixed Income*, *Trading Systems and Methods 6e*, *Listed Volatility*, *Risk Management in Trading* 잔여 절)의 미독 세부 수식은 아직 정독 전이다.

---

## 5. 검증 원천 및 참조 아티팩트

- 2년 Holdout 단판 보고서: [regime-portfolio-2yr-holdout-report.md](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/regime-portfolio-2yr-holdout-report.md)
- `inst_rp_cta_forward` 사전등록서: [prereg-inst-rp-cta-forward-2026-12-19.md](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/prereg-inst-rp-cta-forward-2026-12-19.md)
- `inst_rp_cta_forward` Dev 검증 JSON: [dev_verification_2015_2024.json](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/inst_rp_cta_forward/dev_verification_2015_2024.json)
- `inst_rp_cta_forward` Day-0 배분 JSON: [latest_allocation_2026_12_19.json](file:///home/agent/.gemini/antigravity/scratch/parangsae/data/inst_rp_cta_forward/latest_allocation_2026_12_19.json)
- `alpha_hunt` Phase 3 최종 보고서: [alpha-hunt-v3-final-report.md](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/alpha-hunt-v3-final-report.md)
- 주식토큰 200개 최종 보고서: [stock-token-200-report.md](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/stock-token-200-report.md)
- Run-2 의사결정 원장(`LEAD_1_V2`): [decisions-ops-run2.tsv](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/scratch/decisions-ops-run2.tsv)
- O'Reilly 100권 통합 합성 보고서: [oreilly-100-books-quant-synthesis.md](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/oreilly-100-books-quant-synthesis.md)
- O'Reilly 플래그십 7권 정독 합성 보고서: [oreilly-deep-cycle1-flagship7-synthesis.md](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/oreilly-deep-cycle1-flagship7-synthesis.md)
- O'Reilly 정독 진행 원장(`seq 1..73`): [oreilly-deep-progress.tsv](file:///home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/scratch/oreilly-deep-progress.tsv)
