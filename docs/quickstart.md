# 5-Minute Quickstart

Get from raw market files (zero API keys) to a causally verified Go strategy, an offline HTML tearsheet, and a multi-strategy comparison in under five minutes.

## Prerequisites

- **Go 1.27+** installed (`go version`)
- No broker or exchange API keys required for local CSV, Yahoo Finance, Binance Vision, or L1/L2 JSONL backtesting.

## 1. Run the Bundled < 40-Line Go Examples

Clone or add the dependency:

```bash
go get github.com/KimSeogyu/parangsae
```

Run the bundled KRX ETF equal-weight rebalance example (`examples/etf_rebalance/main.go`, 36 lines):

```bash
go run ./examples/etf_rebalance
```

And the bundled US equities dual-MA crossover example (`examples/sma_crossover/main.go`, 39 lines):

```bash
go run ./examples/sma_crossover
```

Here is the complete 36-line Go strategy (`examples/etf_rebalance/main.go`) using the public SDK (`data`, `strategy`, `engine`, `court`, `instrument`):

```go
package main

import (
	"bytes"
	_ "embed"
	"fmt"
	"os"

	"github.com/KimSeogyu/parangsae/court"
	"github.com/KimSeogyu/parangsae/data"
	"github.com/KimSeogyu/parangsae/engine"
	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/strategy"
)

//go:embed sample.csv
var sampleCSV []byte

type equalETF struct{}

func (*equalETF) Name() string { return "etf_equal_weight" }

func (*equalETF) OnBar(ctx *strategy.Context) ([]strategy.Order, error) {
	return strategy.RebalanceWeights(ctx, map[string]float64{"069500": 0.5, "114800": 0.5})
}

func main() {
	stream, err := data.LoadOHLCVCSV(bytes.NewReader(sampleCSV), "", instrument.MarketKRXETF)
	if err != nil {
		os.Exit(1)
	}
	v, err := court.Judge(court.Request{
		HypothesisID:    "etf_rebalance_demo",
		Stream:          stream,
		StrategyFactory: func() strategy.Strategy { return &equalETF{} },
		Config:          engine.DefaultConfig(instrument.MarketKRXETF),
		Track:           court.TrackBetaAudit,
		BenchmarkSymbol: "069500",
	})
	if err != nil {
		os.Exit(1)
	}
	fmt.Printf("FinalEquityTicks=%d\n%s", v.FinalEquityTicks, court.FormatVerdict(v))
}
```

## 2. Import Market Data Without API Keys

Build the CLI:

```bash
go build -o ./parangsae ./cmd/parangsae
```

Convert standard CSVs, Yahoo Finance CSVs/API responses, or Binance Vision spot/futures archives into canonical bitemporal `.jsonl` streams:

```bash
# Generic OHLCV CSV (date,open,high,low,close,volume[,symbol,prev_close])
./parangsae import --format csv --input ./prices.csv --output ./us_stream.jsonl --symbol AAPL --market US

# Yahoo Finance CSV export
./parangsae import --format yahoo-csv --input ./SPY.csv --output ./spy.jsonl --symbol SPY --market US

# Yahoo Finance direct HTTP fetch (zero API key)
./parangsae import --format yahoo-fetch --symbol SPY --market US --from 2020-01-01 --to 2024-12-31 --output ./spy.jsonl

# Binance Vision public spot/futures klines or funding rates
./parangsae import --format binance-kline --input ./BTCUSDT-1d.csv --output ./btc_klines.jsonl --symbol BTCUSDT --market US
./parangsae import --format binance-funding --input ./BTCUSDT-funding.csv --output ./btc_funding.jsonl --symbol BTCUSDT --market US
```

Programmatic L1/L2 feeds are loaded with `data.LoadTradeTicksCSV`, `data.LoadQuotesL1CSV`, and `data.LoadOrderBookL2JSONL` (or imported to canonical `.jsonl` via `ImportOrderBookL2JSONL`).

## 3. Generate a Standalone Offline HTML Tearsheet

Add `--report-html <path>` to `parangsae court` (or call `report.WriteHTMLFile` in Go) to emit a single self-contained HTML file with inline SVG equity vs risk-free/benchmark curves, underwater drawdown, monthly returns heatmap, top-1 attribution, Raw vs Excess Sharpe vs DSR, and the P1–P4 proposition panel:

```bash
printf "# Demo Prereg\n" > /tmp/demo_prereg.md
./parangsae court \
  --strategy etf_cta \
  --market KRX_ETF \
  --track beta_audit \
  --liquidity-policy etf_lp \
  --benchmark 069500 \
  --hypothesis demo_beta_audit \
  --prereg /tmp/demo_prereg.md \
  --scratch-trial-log /tmp/scratch_trials.jsonl \
  --stream ./stream.jsonl \
  --report-html ./tearsheet.html
```

In Go code:

```go
res, err := engine.Run(stream, strat, cfg)
// ...
err = report.WriteHTMLFile("tearsheet.html", report.TearsheetInput{
	Verdict:   verdict,
	Result:    res,
	Benchmark: report.ExtractBenchmarkCurve(stream, "069500"),
})
```

## 4. Side-by-Side Strategy Comparison (`UNCOUNTED`)

`parangsae compare` (and `report.Compare` in Go) evaluates multiple candidate strategies over the same bitemporal stream strictly in `UNCOUNTED` mode (never touching `research/prereg/trials.jsonl` and refusing holdout unlock):

```bash
./parangsae compare \
  --strategies etf_cta,etf_risk_parity \
  --market KRX_ETF \
  --track beta_audit \
  --liquidity-policy etf_lp \
  --benchmark 069500 \
  --stream ./stream.jsonl \
  --report-html ./compare.html
```

## 5. Alpha Court vs Beta Audit

- Use `court.TrackBetaAudit` (`--track beta_audit`) when validating portfolio construction, beta overlays, or execution realism against a benchmark (`AUDIT_PASS` / `AUDIT_FAIL`).
- Use `court.TrackAlpha` (default) with a frozen preregistration inside `research/prereg/` when testing a genuine alpha hypothesis (`PROVEN_VALID` / `DEV_PASS` / `REFUTED`). Only `PROVEN_VALID` receipts satisfy `--mode=live` verification gates.

See [court.md](./court.md) for the exact mathematical and epistemic rules of both tracks.
