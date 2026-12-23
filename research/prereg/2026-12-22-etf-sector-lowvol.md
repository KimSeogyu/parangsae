# Preregistration: `etf_sector_lowvol` (three lowest-volatility KRX sectors)

- Date: 2026-12-22
- Hypothesis ID: `2026-12-22-etf-sector-lowvol`
- Strategy: `etf_sector_lowvol`, reported by the court as `kr_etf_sector_lowvol_v1`
- Status: written before any run of this strategy on real data and revised after an independent review, still before any run. The review changed the outputs in section 6, the risk measurement in section 7 and the pass rule in section 8. The universe, rule, costs and windows did not change. A last edit before any run split the pass rule in section 8 into two reported levels.
- Data seen before the freeze: the first and last bar dates of the collected cache; the number of corporate actions per symbol that a full reconcile derives from it, and two of their dates (`136340` on 2013-12-06 and 2014-12-08); and, to fix how a distribution is dated, the full price rows (open, high, low, close, previous close, volume, adjusted close) of its 32 zero-volume sessions (`133690`, `136340`, `140700`, `148070`) with the sessions next to them and of `136340` on 2013-01-02 to 2013-01-04. No strategy of this family was run on the cache and no strategy return was computed.
- The file is frozen when it is merged. The court binds each run to its SHA-256. A changed rule needs a new file and counts as a new trial.

## 1. Hypothesis

Holding the three KRX sector ETFs with the lowest 252-session volatility, rebalanced monthly, earns more than idle cash at 300 bps after costs over the dev window, and the excess survives a one-bar delay, doubled friction and removal of the best symbol.

## 2. Rationale and citation

Ang, Hodrick, Xing and Zhang (2006), "The Cross-Section of Volatility and Expected Returns", Journal of Finance 61(1), and Blitz and van Vliet (2007), "The Volatility Effect: Lower Risk Without Lower Return", Journal of Portfolio Management 34(1), report that low-volatility stocks earn higher risk-adjusted returns. Baker, Bradley and Wurgler (2011), "Benchmarks as Limits to Arbitrage", Financial Analysts Journal 67(1), link this to benchmarked managers who avoid low-beta stocks.

Citations were written from memory without network access. Page-level claims and volume numbers are not re-checked (UNOBSERVED).

Departures from the cited work, fixed before any result:

- The cited evidence is on single stocks. Applying it to ten sector ETFs is an extension, not a replication.
- The strategy is judged on excess over cash, while the literature claims better risk-adjusted returns, not higher raw returns.

## 3. Universe

- Tradable set S (KRX sectors): `091160`, `091170`, `091180`, `102960`, `102970`, `117460`, `117680`, `117700`, `140700`, `140710`.
- Cash proxy C: `153130`.
- The stream must contain exactly these 11 symbols, all as `KRX_ETF`. The set is pinned in `cmd/parangsae/strategy_monthly_etf_universe.go`. A foreign symbol, a wrong market, or a pinned symbol with no bar by a completed month-end aborts the run with an error.
- Survivorship: all pinned symbols still traded on 2024-12-30. The set was fixed in 2026 and holds only surviving ETFs, so a survivorship bias in favour of the strategy remains and is not corrected.

## 4. Exact rule

Input:

- Total return, not raw close. Each symbol's stored closes are back-adjusted when the stream delivers a corporate action: a `CASH_DIVIDEND` of D per share multiplies earlier closes by `(P - D) / P` with P the last traded close, and a `SPLIT` num:den multiplies them by `den / num`. The court delivers both facts at 09:00 KST of the ex-date. Distributions are derived from the KIS raw/adjusted factor step at the ex-date close and are marked `derived` in the stream; the strategy decides only at session closes, so it first uses a distribution at a time when that factor is known.
- Only verified, traded, non-halted sessions add a close. The history covers the last 300 KRX sessions.
- The month-end close of a symbol is its last traded close in that calendar month.

Schedule:

- A month is complete at the close of a session whose next KRX session lies in a later month. If the calendar misses a holiday (the 2013-2014 fallback calendar has no lunar holidays, which affects January 2014), the month is complete at the first close of the following month. The signal still uses only closes of the completed month.
- The plan is made once per completed month at that session close, 15:30 KST.

Signal and weights:

- Volatility of sector i: sample standard deviation (divisor n-1) of its last 252 daily total returns between consecutive traded closes, ending at its last traded close of the signal month. Integer arithmetic at 1e-8 return resolution.
- Eligible sectors: every asset of S with 253 traded closes inside the 300-session history, a traded close in the signal month and a volatility above zero.
- The three eligible sectors with the lowest volatility own one slot of `floor(10000 / 3) = 3333` bps each; ties go to the lower symbol number.
- There is no absolute filter. `153130` is held only for slots that fewer than three eligible sectors leave open.
- A month in which no asset is eligible makes no plan: existing positions stay, and before the first plan the account holds idle cash. First signal month: the first month-end with 253 traded closes.

Sizing and orders:

- Target shares of a symbol are `floor(floor(equity x weight / 10000) / ceil(last close x 1.015))`. Equity is marked at the decision close. The 1.5% is a fixed cash reserve for price moves and costs, so about 1.5% of equity stays in cash.
- Every pinned symbol without a weight has a target of zero shares.
- All orders are market-on-close and fill at the close of the next session.
- Buys are limited to settled cash. Sale proceeds settle two sessions after the sale, so a rotation buys on later sessions.
- At every following close the strategy resends only the difference between target and held shares, until the target is reached, settled cash runs out, or the next month's plan replaces it. It sends nothing while an order of the plan is still queued. A symbol without a verified traded bar on that day is skipped. There is no drift band and no intra-month re-weighting.
- A split scales an unfinished target. A delisted symbol leaves the plan and the next ranking.

There is no optional knob. Frozen parameters exactly as the receipt prints them in `provenance.config.strategy_params`:

```text
&{name:kr_etf_sector_lowvol_v1 rule:{volSessions:252 slots:3} universe:{name:krx_sector_10 assets:[{symbol:091160 firstListed:0} {symbol:091170 firstListed:0} {symbol:091180 firstListed:0} {symbol:102960 firstListed:0} {symbol:102970 firstListed:0} {symbol:117460 firstListed:0} {symbol:117680 firstListed:0} {symbol:117700 firstListed:0} {symbol:140700 firstListed:0} {symbol:140710 firstListed:0}] cash:153130} seen:map[] hist:{series:map[]} plan:{decidedOn:{year:0 month:0 day:0} targetShares:map[]}}
```

## 5. Data, dev window and holdout

- Dev window: 2013-01-02 to 2024-12-30 (KRX daily bars, 2013-01-01..2024-12-31 collected).
- Holdout: from 2025-01-01, sealed. No holdout stream is part of this trial. An unlock needs a separate user decision and is single-shot.
- The holdout gets no warm-up bars. The 252-session volatility therefore needs 253 closes inside the holdout before the first plan.

## 6. Costs and run configuration

| Item | Value |
| --- | --- |
| Cost market | `KRX_ETF` |
| Fee | 2 bps per side |
| Slippage | 10 bps per side |
| Sell tax | 0 bps (ETF) |
| Participation cap | 1000 bps of bar volume |
| Initial cash | 100,000,000 KRW |
| Idle cash rate | 300 bps per year |
| Fill delay | 1 bar |

Distributions are credited gross on the ex-date. Withholding tax and the payment lag are not modelled, which favours the strategy slightly.

```bash
parangsae court --strategy etf_sector_lowvol --market KRX_ETF \
  --hypothesis 2026-12-22-etf-sector-lowvol \
  --prereg research/prereg/2026-12-22-etf-sector-lowvol.md \
  --stream <dev stream with exactly the 11 symbols above> \
  --initial-krw 100000000 --idle-rate-bps 300 --max-participation-bps 1000 \
  --receipt-out <receipt path> \
  --dev-report-out <dev report path> --family-trials 11
```

## 7. Risk tier

- Expected tier: medium.
- Mechanical definition, applied to the base dev run and read from `realized_risk` in the dev report that the court writes from the same run as the receipt:
  - Equity points: the last equity of each session, from the session before the first fill date to the last dev session. The first return is the one of the first fill date.
  - Volatility (`annual_volatility`): sample standard deviation of the returns between those points, times the square root of 252.
  - Maximum drawdown (`max_drawdown`): largest peak-to-trough loss of those points.
  - low: volatility < 8% and maximum drawdown < 15%.
  - medium: not low, volatility < 15% and maximum drawdown < 30%.
  - high: everything else.
- The measured tier replaces the expected tier in all reports. A mismatch is reported and never tuned away.
- A run with no fill or with fewer than two returns has `realized_risk: null` and no measured tier.
- The receipt's own `max_drawdown` also covers the steps inside a session, such as the 09:00 distribution credit, and is not used for the tier.

## 8. Trial accounting and decision rule

- The family is one batch of eight strategies. Each is run exactly once, in this order, with no rerun after a result is seen:

| Order | Strategy | Universe | Expected tier | Preregistration |
| --- | --- | --- | --- | --- |
| 1 | `etf_equal_weight` | M | low | [2026-12-22-etf-equal-weight.md](2026-12-22-etf-equal-weight.md) |
| 2 | `etf_risk_parity_v2` | M | low | [2026-12-22-etf-risk-parity-v2.md](2026-12-22-etf-risk-parity-v2.md) |
| 3 | `etf_tsmom_12_1` | M | low to medium | [2026-12-22-etf-tsmom-12-1.md](2026-12-22-etf-tsmom-12-1.md) |
| 4 | `etf_trend_10m` | M | medium | [2026-12-22-etf-trend-10m.md](2026-12-22-etf-trend-10m.md) |
| 5 | `etf_relative_strength` | M | medium | [2026-12-22-etf-relative-strength.md](2026-12-22-etf-relative-strength.md) |
| 6 | `etf_sector_mom_12_1` | S | high | [2026-12-22-etf-sector-mom-12-1.md](2026-12-22-etf-sector-mom-12-1.md) |
| 7 | `etf_sector_lowvol` | S | medium | [2026-12-22-etf-sector-lowvol.md](2026-12-22-etf-sector-lowvol.md) |
| 8 | `etf_sector_reversal_1m` | S | high | [2026-12-22-etf-sector-reversal-1m.md](2026-12-22-etf-sector-reversal-1m.md) |

- Three earlier trials are disclosed: `tender`, `etf_cta` and `etf_risk_parity` were judged on real data before this file was written. They sit in an older log, so the court's own trial count M starts at 1 for this batch. Reports must also state the family-wide count of 11 trials (3 earlier + 8 here).
- A run that aborts after the court has recorded it still counts as a trial.
- The court's M runs from 1 to 8 with the run order, so its DSR alone would judge the first strategy without any correction for multiple testing. Every strategy of the batch is therefore judged at the family count of 11 trials, whatever its place in the order.
- Two dev levels are fixed here before any run and are always reported separately:
  - Practical candidate: the receipt shows propositions 1, 2 and 3 passed. This is the dev gate the user approved on 2026-12-22 for paper trading. It is not statistical proof of an edge.
  - Statistical dev pass: the court returns `DEV_PASS` (P1-P3 pass and `DSR >= 0.95` at the court's M), and the dev report shows `family_dsr >= 0.95`, the DSR of the same daily excess returns at `family_trials` = 11. `DEV_PASS` alone does not reach this level.
- Neither level allows live trading, which still needs a `PROVEN_VALID` receipt.
- A failed P1, P2 or P3 closes this strategy for this universe and window. A practical candidate without the statistical dev pass may be paper traded but must be described as unproven. No parameter, universe or window change may reuse this file.

## 9. Known failure modes, stated before results

- A flat Korean equity market can leave a low-volatility sector basket below a 300 bps cash rate.
- Low turnover means few independent bets, so the DSR may stay low even with a positive excess.
- Thin ETFs plus the 10% participation cap can leave a plan unfinished for many sessions.
