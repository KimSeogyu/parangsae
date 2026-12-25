# Quickstart guide

This guide runs the bundled examples, writes a strategy using the `package parangsae` Go facade, and judges built-in strategies on your own data with the command-line tool. You need Go 1.27 or later and no API key.

## 1. Run the examples

```bash
git clone https://github.com/KimSeogyu/parangsae.git
cd parangsae
go run ./examples/etf_rebalance
go run ./examples/sma_crossover
go run ./examples/split_and_dividend
go run ./examples/crypto_funding_carry
```

Each example uses embedded synthetic data to exercise the runtime, double-entry `GLControl` ledger, and court checks end-to-end. For example, `go run ./examples/sma_crossover` prints:

```text
FinalEquity=103829937.189123661307
VERDICT: AUDIT_PASS | Strategy=sma_crossover | Hypothesis=sma_crossover_demo | M=1 | Prereg=
  [TRUE ] P1: 0-ULP prefix hash invariance across future market, book, disclosure, corp_action, series, funding & fx mutations
  [TRUE ] P2: 0-ULP conservation & fresh marks across 18 fills (0 rejected)
  [TRUE ] P3: final=103829937.189123661307 > 0; survives +1bar(102050784.030475115467), 2x_cost(103817335.380833722438)
  [TRUE ] P4: raw_sr=17.120971 ex_sr=15.213841 cagr=0.397689 vol=0.01958 mdd=0 rejected=0
```

A rejected order count in `P2`/`P4` is not a runtime failure—check it whenever rejections are high so you know when cash or liquidity limits constrained position sizing.

## 2. Write a strategy in Go

Import the single root facade `"github.com/KimSeogyu/parangsae"` (this is [`examples/etf_rebalance/main.go`](../examples/etf_rebalance/main.go)):

```go
// Package main demonstrates a KRX ETF equal-weight rebalance evaluated under beta_audit.
package main

import (
	"bytes"
	_ "embed"
	"fmt"
	"log"

	"github.com/KimSeogyu/parangsae"
)

//go:embed sample.csv
var sampleCSV []byte

var (
	id069500 = parangsae.InstrumentID{VenueID: "KRX", MarketType: "etf", NativeSymbol: "069500"}
	id114800 = parangsae.InstrumentID{VenueID: "KRX", MarketType: "etf", NativeSymbol: "114800"}
)

type equalWeight struct{}

func (*equalWeight) CanonicalSpec() string { return "etf_equal_weight" }

func (*equalWeight) OnFact(parangsae.CausalFact, parangsae.PortfolioView) error { return nil }

func (*equalWeight) OnDecision(_ int64, view parangsae.PortfolioView) ([]parangsae.Intent, error) {
	return parangsae.RebalanceWeights(view, view.DefaultRealm(), "KRW", map[parangsae.InstrumentID]float64{
		id069500: 0.5,
		id114800: 0.5,
	})
}

func main() {
	facts, err := parangsae.LoadOHLCVCSV(bytes.NewReader(sampleCSV), parangsae.InstrumentID{VenueID: "KRX", MarketType: "etf"}, "")
	if err != nil {
		log.Fatal(err)
	}
	realm := parangsae.Realm{Env: "backtest", VenueID: "KRX", AccountID: "default"}
	cfg := parangsae.CourtConfig{
		BacktestConfig: parangsae.BacktestConfig{
			Facts:             facts,
			BarInterval:       "1d",
			DefaultRealm:      realm,
			Boards:            map[parangsae.InstrumentID]string{id069500: "ETF", id114800: "ETF"},
			InitialCapital:    map[parangsae.Realm]map[string]string{realm: {"KRW": "100000000"}},
			ReportingCurrency: "KRW",
		},
		StrategyID:   "etf_equal_weight",
		Track:        "beta_audit",
		HypothesisID: "etf_rebalance_demo",
		AssetClass:   "KRX_EQUITY",
		BenchmarkID:  id069500,
	}
	bt, err := parangsae.RunBacktest(cfg.BacktestConfig, &equalWeight{})
	if err != nil {
		log.Fatal(err)
	}
	verdict, err := parangsae.RunCourt(cfg, func() parangsae.Strategy { return &equalWeight{} })
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("FinalEquity=%s\n%s", bt.FinalEquity, parangsae.FormatVerdict(verdict))
}
```

- `OnFact` receives each sealed `parangsae.CausalFact` up to the current `AvailableTs`; `OnDecision` emits `parangsae.Intent` values without peeking ahead.
- `parangsae.RebalanceWeights` converts target weights to `Market` intents (emitting sells before buys and capping buys to `SettledCash`). `parangsae.MarketBuy`, `parangsae.MarketSell`, and `parangsae.CancelOrder` build individual intents.
- `RunCourt` requires a factory `func() Strategy` because P1 and P3 replay the strategy multiple times from clean initial state.
- `RunBacktest(cfg, strat)` runs a single deterministic backtest and returns `BacktestResult{FinalEquity, NetExcess, MaxDrawdown, TradeCount, FillCount, RejectedCount, ConservationOK}`.

## 3. Judge a built-in strategy on your own prices

The CLI judges built-in strategies over Parquet datasets (`manifest.json` + `partitions/<kind>/<YYYY-MM>.parquet`). Save daily prices of a KRX ETF as `prices.csv` with header `date,open,high,low,close,volume` (at least ~1 year of data; `etf_cta` and `etf_risk_parity` require warm-up sessions before trading):

```bash
CGO_ENABLED=0 go build -o ./parangsae ./cmd/parangsae
./parangsae import \
  --source csv \
  --input prices.csv \
  --out-dir ./krx_dev \
  --symbol 069500 \
  --asset-class KRX_EQUITY \
  --venue KRX \
  --market-type etf \
  --board ETF
./parangsae court \
  --strategy etf_cta \
  --asset-class KRX_EQUITY \
  --track beta_audit \
  --benchmark KRX:etf:069500 \
  --dev-manifest ./krx_dev/manifest.json \
  --initial-capital KRW:100000000 \
  --reporting-currency KRW \
  --report-html tearsheet.html
./parangsae compare \
  --strategies etf_cta,etf_risk_parity \
  --asset-class KRX_EQUITY \
  --benchmark KRX:etf:069500 \
  --dev-manifest ./krx_dev/manifest.json \
  --initial-capital KRW:100000000 \
  --reporting-currency KRW \
  --report-html compare.html
```

- `import` writes a Parquet dataset and `manifest.json` under `--out-dir` (append-merge is supported for multi-symbol or multi-source datasets, or use `--inputs-manifest`).
- `court` runs P1–P4 and writes `tearsheet.html` as a self-contained offline HTML report.
- `compare` ranks built-in strategies on the same dev manifest (uncounted, never unlocks holdout).
- To inspect a `dev` Parquet dataset as canonical JSONL lines, run `./parangsae export-jsonl --manifest ./krx_dev/manifest.json --out ./dump.jsonl`.

## 4. Import other formats

| Source | Command |
| --- | --- |
| Yahoo Finance CSV | `./parangsae import --source yahoo-csv --input SPY.csv --out-dir ./us_dev --symbol SPY --asset-class US_EQUITY --venue US --market-type equity --board US` |
| Yahoo Finance download | `./parangsae import --source yahoo-fetch --symbol SPY --asset-class US_EQUITY --venue US --market-type equity --board US --from 2020-01-01 --to 2024-12-31 --out-dir ./us_dev` |
| Binance Vision spot klines | `./parangsae import --source binance-kline --input BTCUSDT-1d.csv --out-dir ./crypto_dev --symbol BTCUSDT --asset-class CRYPTO_SPOT_PERP --venue BINANCE --market-type spot --board SPOT` |
| Binance Vision funding rates | `./parangsae import --source binance-funding --input BTCUSDT-funding.csv --out-dir ./crypto_dev --symbol BTCUSDT --asset-class CRYPTO_SPOT_PERP --venue BINANCE --market-type perp --board PERP` |
| Binance Vision mark/index | `./parangsae import --source binance-mark-index --input BTCUSDT-mark.csv --index-input BTCUSDT-index.csv --out-dir ./crypto_dev --symbol BTCUSDT --asset-class CRYPTO_SPOT_PERP --venue BINANCE --market-type perp --board PERP` |
| Tokenized equity / Perp mark-index CSV (Phase 3a) | `./parangsae import --source mark-index-csv --input nvda_mark.csv --out-dir ./hl_dev --symbol NVDA --asset-class TOKENIZED_EQUITY --venue HYPERLIQUID --market-type perp --board PERP` |
| Perpetual funding CSV (Phase 3a) | `./parangsae import --source funding-csv --input nvda_funding.csv --out-dir ./hl_dev --symbol NVDA --asset-class TOKENIZED_EQUITY --venue HYPERLIQUID --market-type perp --board PERP` |
| FX rates / Universe status | `./parangsae import --source fx-csv --input fx.csv --asset-class CRYPTO_SPOT_PERP --out-dir ./crypto_dev` |

Rules and limits:

- **Time zones.** A timestamp without an offset is parsed in the local timezone of the listing's `ExecutionCalendar` (`KRX` = KST, `NYSE` = US/Eastern, `24x7` = UTC). Plain `YYYY-MM-DD` dates resolve to session close.
- **Intervals.** `1m`, `5m`, `15m`, `1h`, and `1d` bars are supported via `--interval`. Orders fill on a later bar (`FillDelayBars >= 1`). A zero-volume bar is marked halted (`FactFlagBarHalted`) and cannot fill orders.
- **Fixed-point range.** All prices, quantities, and volumes use `Int128` at `10^12` scale (up to `±1.7e26` with 12 fractional digits).
- **Splits and dividends in Go.** Use `parangsae.NewSplitFact(availUs, id, num, den)` and `parangsae.NewDividendFact(availUs, id, cashPerShare)` on unadjusted raw price series (see `examples/split_and_dividend/main.go`). Do not apply splits on already split-adjusted Yahoo bars.
- **Funding rates and perpetuals.** Linear perpetual contracts (`MarginCross` / `MarginIsolated`) and funding cashflows are settled directly in `GLControl` during backtests and court runs (`examples/crypto_funding_carry`).

## 5. Test a claim that a strategy has an edge

`TrackBetaAudit` checks accounting and robustness. To test whether a strategy beats cash beyond multiple-testing luck, use `TrackAlpha` (`--track alpha`, the default of `court`) with a preregistration file committed under `research/prereg/` before running.

Counted verdicts (`DEV_PASS` or `PROVEN_VALID`) require running inside a clone or fork whose root `go.mod` declares `module github.com/KimSeogyu/parangsae`, with canonical `research/prereg/trials.jsonl` (and a `0600` local Ed25519 signing key for `--unlock-holdout` `PROVEN_VALID` receipts). External Go modules or `--scratch-trial-log` runs reach at most `UNCOUNTED_PASS`.

Read [the court rules](./court.md) before calling `--unlock-holdout`: a holdout unlock seals `(AssetClass, HoldoutStart..HoldoutEnd)` permanently across the repository and cannot be undone.

## 6. Run live/paper execution, multi-realm hedge groups, and emergency flatten (Phase 2a–3b)

Once a strategy earns a `PROVEN_VALID` receipt (or in `--mode=paper` for paper validation), `parangsae live` runs it inside an isolated `Realm` (`./.parangsae_data/realms/<env>/<venue>/<account>/`) over KIS (single- or multi-sleeve `--sleeves-config` with optional OpenDART `--detail-ty` polling), single-market Binance Spot / USD-M Perp, or Hyperliquid L1 / HIP-3 Perp (`--venue HYPERLIQUID`, `OnChainCLOBProtocol`):

```bash
./parangsae live --mode=paper --venue KRX --strategy etf_cta --universe KRX:etf:069500,KRX:etf:114800 --reporting-currency KRW
./parangsae emergency-flatten --realm paper/KRX/default --reduce-only=true
```

Single-realm `BINANCE` runs target either `spot` or `perp` (mixing `spot` and `perp` in one realm exits `2`). To run cross-realm Spot+Perp or cross-exchange (`BINANCE:spot` + `HYPERLIQUID:perp`) carry (`crypto_funding_carry`) under the Cross-Realm Risk Coordinator, pass `--hedge-group-config` (and `--dissolve` once flat to unbind `hedge_group.ref`):

```bash
./parangsae live --mode=paper --strategy crypto_funding_carry --hedge-group-config ./hedge_group.json
./parangsae emergency-flatten --realm paper/BINANCE/spot_main --hedge-group-config ./hedge_group.json --reduce-only=true
./parangsae live --mode=paper --hedge-group-config ./hedge_group.json --dissolve=true
```

See [brokers and live safety](./brokers.md) and the [command-line reference](../cmd/parangsae/README.md) for `--mode=live --confirm-live --receipt ... --trial-log ...` requirements, multi-`Realm` credentials in [`.env.example`](../.env.example), and `emergency-flatten` usage.

