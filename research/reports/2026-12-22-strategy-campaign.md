# Strategy campaign of 2026-12-22

Nine preregistered strategies were judged once each on the dev window. The holdout from 2025-01-01 stayed sealed. Two strategies pass P1-P3. None reaches the statistical dev pass.

## Results

| # | Strategy | P1 | P2 | P3 | Tier | Volatility | Max drawdown | Final equity from 100,000,000 KRW | Family DSR | Outcome |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 1 | `etf_equal_weight` | pass | pass | pass | medium | 7.6% | 18.8% | 208,043,557 | 0.479 | practical candidate, unproven |
| 2 | `etf_risk_parity_v2` | pass | pass | fail | low | 2.6% | 7.0% | 150,227,174 | 0.150 | closed: depends on the best symbol |
| 3 | `etf_tsmom_12_1` | pass | pass | fail | low | 5.4% | 14.7% | 161,109,781 | 0.195 | closed: depends on the best symbol |
| 4 | `etf_trend_10m` | pass | pass | pass | low | 5.0% | 7.6% | 175,653,024 | 0.383 | practical candidate, unproven |
| 5 | `etf_relative_strength` | pass | pass | fail | high | 13.5% | 32.9% | 207,295,467 | 0.288 | closed: depends on the best symbol |
| 6 | `etf_sector_mom_12_1` | pass | pass | fail | high | 17.0% | 30.7% | 155,054,650 | 0.115 | closed: fails at doubled costs |
| 7 | `etf_sector_lowvol` | pass | pass | fail | high | 18.2% | 59.8% | 146,227,851 | 0.098 | closed: fails at doubled costs |
| 8 | `etf_sector_reversal_1m` | pass | pass | fail | high | 19.4% | 59.8% | 55,017,243 | 0.003 | closed: loses money |
| 9 | `tender` 2015-2024 | pass | pass | fail | low | 0.3% | 0.3% | 133,755,713 | 0.002 | closed: below idle cash |

Idle cash at 300 bps ends at 143,328,509 KRW for the ETF window (2013-2024) and at 134,981,833 KRW for the tender window (2015-2024). The measured tier replaces the expected tier: `etf_equal_weight` was expected low and is medium, `etf_trend_10m` was expected medium and is low.

## What the two candidates do and do not show

- The daily returns of the two candidates have a correlation of 0.74. They are close to one bet on the same twelve ETFs, not two independent strategies.
- `etf_trend_10m` clears the drop-top-symbol test by 1.8 million KRW out of 32.3 million KRW of excess, so it is close to failing.
- `etf_equal_weight` lost 6.2% in 2018 and 8.6% in 2022.
- The universe was chosen in 2026 and contains only ETFs that still trade. Distributions are credited before tax. Both favour the strategies.
- The family DSR of 0.48 and 0.38 at 11 trials is far below 0.95. The results are consistent with luck plus the strong years of the US equity ETFs in the set.

## Defect found after the runs

The first oracle check on these streams found that the KRX calendar lacked 12 holidays of 2013 and 2014, so T+2 settlement fell on closed days. The calendar was fixed afterwards (`fix(instrument): close the 12 KRX holidays missing from 2013 and 2014`). A sensitivity run of all nine strategies with the fixed calendar, outside the canonical trial log, gave the same P1-P3 outcome for every strategy; final equity moved by at most 0.7%. The table keeps the first and only canonical run.

> **Correction note, 2026-12-24.** Commit `483e3fa` produced these nine receipts (`code_version` `parangsae-court/sha256:298311d502b3c4b24fa5361e84312f765f29f1d84eed0729132d239759f9caac`), before the calendar fix in `2b8c684`. `483e3fa` is not in the history of `main`; it is reachable only from the branch `feat/super-improve`. Code on `main` reproduces the `tender` receipt, but its final equity differs from the eight ETF receipts by up to 0.7%; every P1-P3 outcome is the same. Do not use the ETF receipts to check newer code.

After the calendar fix and a completed sell-tax table in the oracle (0.30% before 2019-06-03 and 0.25% through 2020), the engine and the independent math/big oracle agree on every fill and equity step of both streams in all oracle cases.

## Data

- ETF: 23 KRX ETFs, KIS daily bars 2013-01-02 to 2024-12-30, 280 distributions derived from the KIS adjustment factor. `153130` is in both universes.
- Tender: 107 symbols, 316 filings, bars from 20 sessions before to 60 sessions after each filing. The calendar check does not apply to such a stream, and the price-band check reports the gap between two windows of one symbol as a jump. Three bars really leave the 30% band inside a window (`900130` on 2017-07-14 and 2017-07-17, `900290` on 2021-12-03); the cause was not checked.
- Trial log: [../prereg/trials.jsonl](../prereg/trials.jsonl), nine rows. Three earlier trials sit in an older log, so the program total is 12.

Receipt SHA-256 (receipts and dev reports are kept outside git in `data/campaign_20261222/receipts`):

```text
513f1b5f3916f2cb15800364d3fb0704ee9f630e2c4e9e33007aeb78017a5150  2026-12-22-etf-equal-weight.receipt.json
a15e11f6a0355b51b3c7741247a66e4c5a73c501dfb8d6619c447d342adc5d79  2026-12-22-etf-relative-strength.receipt.json
0523361b02ad018b948b39a06a6f60d6eed84122758557307f4f653480095faf  2026-12-22-etf-risk-parity-v2.receipt.json
df48fd40c52d73590fced64117c45bbff6006c0e8936d93ef6d4886f153deaea  2026-12-22-etf-sector-lowvol.receipt.json
bbd9f7efb1b60921c264a7ea97c7e8c457594dc2d0d55ec3364b576adc97c6ea  2026-12-22-etf-sector-mom-12-1.receipt.json
2de0aec73ab59d8a3742ba05ef7359a7a7437a73beaea745a2fd1bd005493981  2026-12-22-etf-sector-reversal-1m.receipt.json
531c072a4707bec83ee68d933a734426571ed95f5c1003a411c06f518edb0e29  2026-12-22-etf-trend-10m.receipt.json
8895142f0e9e6674f6341b3f7f7a947785e1b590c97865412ffbf722a75aa5f8  2026-12-22-etf-tsmom-12-1.receipt.json
34f1558b016e8707d73bf2d7667393244c4462061ff20f4795c0f21d083b59a1  2026-12-22-tender-2015-2024.receipt.json
```

## Not done

- No paper run. The KIS paper account rejects balance requests with `90070000` (account and user do not match), which needs the account owner.
- No live-server check of closing-auction market orders.
