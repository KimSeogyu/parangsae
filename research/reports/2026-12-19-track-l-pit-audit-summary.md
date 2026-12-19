# Track L Scout — US Large-Cap `50/50 QV + QM + FIP + Smart Quarterly` PIT Data & Survivorship Audit

**Verdict: `BLOCKED` (for 100% survivorship-clean free unauthenticated US single-stock backtest)**
- **SEC EDGAR PIT Financials (`2014..2024`)**: **PASS** (100% `filed` date presence across `11,846` probed facts; delisted firms and bulk ZIP `1.334 GiB` live via free HTTP).
- **Historical S&P 500 Membership (`fja05680/sp500`)**: **PASS** (`HTTP 200`, `2,720` snapshots, `1996-01-02..2026-08-18`).
- **Delisted/Acquired US Equity OHLCV Prices (Free Unauthenticated)**: **BLOCKED** (`0/10` on Yahoo Finance, `0/10` on Stooq due to SHA-256 PoW anti-bot gate, `HTTP 401` on Stooq bulk ZIP, `gated=manual` or survivor-only on HuggingFace).

Artifact JSON: `/home/agent/.gemini/antigravity/scratch/parangsae/data/lft_qv_qm_pit/feasibility_audit.json`
Scout Tool (Go stdlib-only, zero comments): `/home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/scratch/lft_qv_qm_pit/main.go`

---

## 1. Observed SEC EDGAR Official Free PIT Financials (`2014..2024`)

### Endpoints Verified
- `https://www.sec.gov/files/company_tickers.json`: `HTTP 200`, `790,606` bytes, `10,331` entries.
  - Active sample present: `5/5` (`AAPL`, `MSFT`, `JNJ`, `XOM`, `JPM`).
  - Delisted/acquired sample present: **`0/10`** (`TWTR`, `ATVI`, `CERN`, `CTXS`, `XLNX`, `TIF`, `ETFC`, `CELG`, `RTN`, `VAR` all absent).
  - **Predecessor-CIK Redomicile Trap Observed**: `company_tickers.json` maps `XOM` solely to `0002115436` (`ExxonMobil Holdings Corporation`, `0/11` years of `2014..2024` income/balance-sheet metrics), while `2014..2024` historical filings live under predecessor CIK `0000034088` (`Exxon Mobil Corporation`).
- `https://www.sec.gov/Archives/edgar/daily-index/xbrl/companyfacts.zip`: `HTTP 200` (HEAD only), `1,432,481,847` bytes (`1.334 GiB`), `Last-Modified: Sat, 19 Dec 2026 05:55:36 GMT`.
- `https://www.sec.gov/Archives/edgar/cik-lookup-data.txt`: `HTTP 200` (HEAD only), `Last-Modified: Sat, 19 Dec 2026 04:10:20 GMT`.
- Delisted `companyfacts` JSONs remain **live (`HTTP 200`)** when queried by CIK:
  - `TWTR` (`CIK0001418091`): `1,884,427` bytes, `9/9` active years (`2014..2022`).
  - `ATVI` (`CIK0000718877`): `2,872,983` bytes, `10/10` active years (`2014..2023`).

### True PIT `filed` Date Coverage & Comparative-Repost Trap
- Across all `11,846` probed periodic facts (`10-K`, `10-Q`, `10-K/A`, `10-Q/A` with `end` in `2014..2024`):
  - **`missing_filed = 0` (`100.0%` PIT `filed` date coverage)**.
  - **`comparative_reposts = 6,323` (`53.4%` of raw rows)** are prior-period comparative columns repeated in later filings. PIT extraction MUST select `max(filed <= as_of_date)` per `(start, end)` to prevent look-ahead restatement leakage.
  - Median first-arrival lag (`filed - end`): `26..36` days for financial statements; `5..34` days for `dei:EntityCommonStockSharesOutstanding`.

### Verified XBRL Tag Fallback Hierarchy (`2014..2024` Years Covered)

| Metric | Recommended Fallback Hierarchy | AAPL | MSFT | JNJ | XOM (`0000034088`) | JPM (Fin) | TWTR (`14-22`) | ATVI (`14-23`) |
| --- | --- | :---: | :---: | :---: | :---: | :---: | :---: | :---: |
| `ebit` | `OperatingIncomeLoss` -> (`EBT_ExclExtra` / `EBT_Minority`) + `InterestExpense` | 11/11 | 11/11 | 11/11 | 11/11 | 11/11* | 9/9 | 10/10 |
| `long_term_debt` | `LongTermDebtNoncurrent` -> `LongTermDebt` -> `LongTermDebtAndCapitalLeaseObligations` -> `...IncludingCurrentMaturities` -> `ConvertibleLongTermNotesPayable` | 11/11 | 11/11 | 11/11 | 11/11 | 11/11 | 9/9 | 10/10 |
| `short_term_debt` | `DebtCurrent` -> `ShortTermBorrowings` -> `LongTermDebtCurrent` + `CommercialPaper` + `LongTermDebtAndCapitalLeaseObligationsCurrent` + `ConvertibleNotesPayableCurrent` | 11/11 | 11/11 | 11/11 | 11/11 | 11/11 | 4/9 | 3/10 |
| `cash` | `CashAndCashEquivalentsAtCarryingValue` (+ `MarketableSecuritiesCurrent` / `ShortTermInvestments`) | 11/11 | 11/11 | 11/11 | 11/11 | 4/11* | 9/9 | 10/10 |
| `shares` | `dei:EntityCommonStockSharesOutstanding` -> `CommonStockSharesOutstanding` -> `WeightedAverageNumberOfDilutedSharesOutstanding` | 11/11 | 11/11 | 11/11 | 11/11 | 11/11 | 9/9 | 10/10 |
| `assets` / `liabilities` / `equity` | `Assets`, `Liabilities`, `StockholdersEquity` -> `StockholdersEquityIncludingPortionAttributableToNoncontrollingInterest` | 11/11 | 11/11 | 11/11 | 11/11 | 11/11 | 9/9 | 10/10 |
| `revenue` | `RevenueFromContractWithCustomerExcludingAssessedTax` -> `Revenues` -> `SalesRevenueNet` -> `SalesRevenueGoodsNet` | 11/11 | 11/11 | 11/11 | 11/11 | 11/11 | 9/9 | 10/10 |
| `gross_profit` | `GrossProfit` -> `Revenue - (CostOfRevenue / CostOfGoodsAndServicesSold)` | 11/11 | 11/11 | 11/11 | 0/11** | 0/11* | 9/9 | 6/10 |
| `cfo` | `NetCashProvidedByUsedInOperatingActivities` -> `NetCashProvidedByUsedInOperatingActivitiesContinuingOperations` | 11/11 | 11/11 | 11/11 | 11/11 | 11/11 | 9/9 | 10/10 |

\* Financials (`JPM`): `0/11` `OperatingIncomeLoss` and `0/11` `GrossProfit`; exclude Financials (GICS 40) from `EV/EBIT` and `GPA` per standard Quantitative Value methodology.
\*\* Integrated Oil (`XOM`): reports `CostOfGoodsAndServiceExcludingDepreciationDepletionAndAmortization` + `DepreciationDepletionAndAmortization` instead of `GrossProfit`; add that fallback for Energy `GPA`.

---

## 2. Historical S&P 500 Membership & Delisting / Survivorship Audit (`2015..2024`)

- Source: `https://raw.githubusercontent.com/fja05680/sp500/master/S%26P%20500%20Historical%20Components%20%26%20Changes%20(Updated).csv` (`HTTP 200`, `5,530,907` bytes, `2,720` snapshots, `1996-01-02..2026-08-18`).
- Window `2015-01-01..2024-12-31` (`baseline 2014-12-24` -> `ending 2024-12-23`, `577` snapshots):
  - Baseline constituents (`2014-12-24`): **499**
  - Ending constituents (`2024-12-23`): **503**
  - Total unique tickers in S&P 500 during `2015..2024`: **735**
  - Entered during `2015..2024`: **236**
  - Exited (absent on `2024-12-23`): **232** (**31.56%** of `735` unique tickers; **175/499 = 35.07%** 10-year baseline attrition; **57** entered-and-later-exited; **7** exited-and-reentered).

### Observed Price Retrieval Rates (`2015-01-01..2024-12-31`)

| Probe Group | Tickers Tested | Verified in 2015-2024 Exit List | Yahoo Finance v8 Recovery | Stooq `q/d/l` Recovery | Observed Failure Mode |
| --- | --- | :---: | :---: | :---: | --- |
| Control (Active) | `AAPL` | No | **1/1** (`2,516` bars, `adj_close`) | **0/1** | Stooq returns HTML SHA-256 PoW anti-bot gate (`/__verify`) |
| Delisted / Acquired (`10`) | `TWTR, ATVI, CERN, CTXS, XLNX, TIF, ETFC, CELG, RTN, VAR` | **10/10** | **0/10 (0%)** | **0/10 (0%)** | Yahoo `HTTP 404` ("No data found, symbol may be delisted"); Stooq PoW gate |
| Demoted / Still Listed (`5`) | `M, XRX, VFC, KSS, WHR` | **5/5** | **5/5 (100%)** (`2,516` bars each) | **0/5 (0%)** | Yahoo serves full history; Stooq PoW gate |

### Other Public / Open Sources Audited
- `https://static.stooq.com/db/h/d_us_txt.zip`: `HTTP 401 Unauthorized` (Basic Auth Restricted).
- `https://huggingface.co/api/datasets/paperswithbacktest/Stocks-Daily-Price`: `gated=manual` (requires manual approval/auth).
- `https://huggingface.co/api/datasets/HaiwenWang/sp500-pit-benchmark`: `gated=manual`.
- `https://huggingface.co/datasets/AYUSHKHAIRE/all-stock-market-data-daily-updates`: Open, **survivor-only** (`T/TWTR.csv` = `HTTP 404`).
- `https://huggingface.co/datasets/jwigginton/timeseries-daily-sp500`: Open (`4.03M` rows), **survivor-only** (`TWTR=0`, `ATVI=0`).

---

## 3. Go Engineering Recommendation

1. **Verdict on 100% Survivorship-Clean Free Public Stack**: **Not currently achievable without an external delisted-inclusive EOD price feed.** While PIT fundamentals (SEC EDGAR `companyfacts.zip`) and PIT S&P 500 membership (`fja05680/sp500`) are 100% free and verified, **`0/10` delisted/acquired exits are recoverable from unauthenticated Yahoo Finance or Stooq**, leaving a large hole inside the `232`-ticker (`31.56%`) S&P 500 exit set (both M&A buyouts and delisted bankruptcies like `BBBY`, `SIVB`, `FRC`).
2. **Recommended Path (Institutional 100% Survivorship-Clean)**:
   - Keep **SEC EDGAR `companyfacts.zip` + `cik-lookup-data.txt`** (with historical ticker-to-CIK crosswalk including predecessor CIKs) for PIT fundamentals and **`fja05680/sp500`** for PIT universe membership.
   - Supply a single **delisted-inclusive US EOD OHLCV source** (e.g., Norgate Data, EODHD `delisted=1`, Tiingo keyed feed, Polygon/Massive, or authorized HuggingFace `paperswithbacktest/Stocks-Daily-Price` / `HaiwenWang/sp500-pit-benchmark`).
3. **Provisional Mitigation (Only if Zero-Cost Unauthenticated Only)**:
   - Do **NOT** claim survivorship cleanliness. Run `fja05680/sp500` PIT membership + SEC EDGAR PIT fundamentals + Yahoo Finance for all still-listed members (`503` current + demoted-still-listed exits such as `M`, `XRX`, `VFC`, `KSS`, `WHR`, which are `5/5` recoverable on Yahoo), log exact `missing_price_rate` at every quarterly rebalance (`2·5·8·11`), and report a conservative **delisting-return sensitivity bound** (`0%`, `-30%`, `-50%` on missing exits) as an explicit caveat.
