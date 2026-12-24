# Quickstart guide

This guide runs the bundled examples, writes a strategy with the Go API, and then uses the command-line tool on your own price file. You need Go 1.27 or later and no API key.

## 1. Run the examples

```bash
git clone https://github.com/KimSeogyu/parangsae.git
cd parangsae
go run ./examples/etf_rebalance
go run ./examples/sma_crossover
go run ./examples/split_and_dividend
```

They read a small **synthetic** file that is compiled into the program. They show that the pipeline works; the returns mean nothing. The last one is explained in [section 4](#use-stream-files-splits-and-dividends-in-go). The second one prints:

```text
FinalEquityTicks=10372411509995481
VERDICT: AUDIT_PASS | Strategy=sma_crossover | Hypothesis=sma_crossover_demo | M=1 | Prereg=
  [TRUE ] P1 Causality (No Lookahead): 0-tick prefix diff across future price, disclosure, corporate action, fundamental & series mutations
  [TRUE ] P2 Real Fills & Exact Conservation: 0-tick conservation & verified raw marks across 18 fills (18 unfillable orders rejected)
  [TRUE ] P3 Portfolio Survival (Delay & 2x Cost): final=103724115.09995481 > 0; survives +1bar(101941306.79271235), 2x_cost(103711517.46052895)
  [TRUE ] P4 Beta Audit Metrics & Benchmark: raw_sr=16.6432 ex_sr=15.2073 cagr=0.3850 vol=0.0196 mdd=0.0000 rejected=18 bench(AAPL cagr=13.9757 sr=13.9997 te=0.1872 ir=-12.8914 beta=0.0474)
```

18 orders filled and 18 more were rejected. A rejected order is not an error of the run: look at it when the count is high, because the strategy then holds something else than it asked for.

## 2. Write a strategy

This is the complete [`examples/etf_rebalance/main.go`](../examples/etf_rebalance/main.go):

```go
// Package main demonstrates a KRX ETF equal-weight rebalance evaluated under TrackBetaAudit.
package main

import (
	"bytes"
	_ "embed"
	"fmt"
	"log"

	"github.com/KimSeogyu/parangsae/court"
	"github.com/KimSeogyu/parangsae/data"
	"github.com/KimSeogyu/parangsae/engine"
	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/strategy"
)

//go:embed sample.csv
var sampleCSV []byte

type equalWeight struct{}

func (*equalWeight) Name() string { return "etf_equal_weight" }

func (*equalWeight) OnBar(ctx *strategy.Context) ([]strategy.Order, error) {
	return strategy.RebalanceWeights(ctx, map[string]float64{"069500": 0.5, "114800": 0.5})
}

func main() {
	stream, err := data.LoadOHLCVCSV(bytes.NewReader(sampleCSV), "", instrument.MarketKRXETF)
	if err != nil {
		log.Fatal(err)
	}
	verdict, err := court.Judge(court.Request{
		HypothesisID:    "etf_rebalance_demo",
		Stream:          stream,
		StrategyFactory: func() strategy.Strategy { return &equalWeight{} },
		Config:          engine.DefaultConfig(instrument.MarketKRXETF),
		Track:           court.TrackBetaAudit,
		BenchmarkSymbol: "069500",
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("FinalEquityTicks=%d\n%s", verdict.FinalEquityTicks, court.FormatVerdict(verdict))
}
```

- `OnBar` runs after each step of the market data. It sees only facts that were available at that time and returns orders; nothing fills before the next bar.
- `strategy.RebalanceWeights` turns target weights into orders. `strategy.MarketBuy`, `LimitSell` and similar functions build single orders.
- `StrategyFactory` must return a new strategy each time, because the court runs the strategy many times. Keep its parameters in plain value fields, because the court records them in the receipt; a nested pointer would be recorded as a memory address.
- `engine.DefaultConfig(market)` sets the fees, taxes and fill rules of that market and starts with 100,000,000 in cash.

To use the packages in your own module, run `go get github.com/KimSeogyu/parangsae`. There is no tagged release yet, so this pins a commit.

To write an HTML report from Go, run the engine yourself and pass its result on:

```go
res, err := engine.Run(stream, strat, cfg)
if err != nil {
	return err
}
err = report.WriteHTMLFile("tearsheet.html", report.TearsheetInput{
	Verdict:   verdict,
	Result:    res,
	Benchmark: report.ExtractBenchmarkCurve(stream, "069500"),
})
```

## 3. Judge a built-in strategy on your own prices

The command-line tool runs the built-in strategies. It cannot load a strategy that you wrote; use the Go API for that.

Save daily prices of one KRX ETF as `prices.csv` with the header `date,open,high,low,close,volume`. Use at least a year of data **before 2025**: `etf_cta` and `etf_risk_parity` need 21 sessions before their first order, and `court` and `compare` drop everything from 2025-01-01 on, which is the sealed holdout period. The sample files in `examples/` are too short or are not KRX ETFs, so they give `0 fills` and `AUDIT_FAIL`.

```bash
go build -o ./parangsae ./cmd/parangsae
./parangsae import --format csv --input prices.csv --output stream.jsonl --symbol 069500 --market KRX_ETF
./parangsae court \
  --strategy etf_cta \
  --market KRX_ETF \
  --track beta_audit \
  --benchmark 069500 \
  --stream stream.jsonl \
  --report-html tearsheet.html
./parangsae compare \
  --strategies etf_cta,etf_risk_parity \
  --market KRX_ETF \
  --benchmark 069500 \
  --stream stream.jsonl \
  --report-html compare.html
```

- `import` turns the CSV into the stream format that the other commands read. It takes one symbol per file.
- `court` prints a verdict and writes `tearsheet.html`, one file that opens offline.
- `compare` ranks several strategies on the same data. It never adds to the canonical trial log and never opens a holdout.
- **Check the number of fills in `P2` first.** An audit without a single fill prints `AUDIT_FAIL`.
- For `KRX_ETF` the default liquidity policy of the beta audit is `etf_lp`, which fills any order size. Add `--liquidity-policy volume_cap` to limit fills to 10% of the day's volume.

## 4. Import other formats

These commands show the form; put in your own file names. `yahoo-fetch` is the only one that uses the network.

| Source | Command |
| --- | --- |
| Yahoo Finance CSV | `./parangsae import --format yahoo-csv --input SPY.csv --output spy.jsonl --symbol SPY --market US` |
| Yahoo Finance download | `./parangsae import --format yahoo-fetch --symbol SPY --market US --from 2020-01-01 --to 2024-12-31 --output spy.jsonl` |
| Binance Vision spot klines | `./parangsae import --format binance-kline --input BTCUSDT-1d.csv --output btc.jsonl --symbol BTCUSDT --market CRYPTO_SPOT` |
| Binance Vision funding rates | `./parangsae import --format binance-funding --input BTCUSDT-funding.csv --output funding.jsonl --symbol BTCUSDT --market CRYPTO_PERP` |

`--market` decides the calendar, costs and price rules, so a wrong market can give a wrong result without an error. Only the Binance formats refuse a market other than `CRYPTO_SPOT` and `CRYPTO_PERP`; the default is `US`.

In Go, `data.LoadOHLCVCSV` with an empty symbol reads a CSV with a `symbol` column and several symbols. `data.LoadTradeTicksCSV`, `data.LoadQuotesL1CSV` and `data.LoadOrderBookL2JSONL` read ticks, quotes and order books.

Rules and limits of the loaders:

- **Time zones.** A timestamp without an offset, such as `2024-01-02 09:30:00`, is read as the local time of the market: Korean time for KRX, New York time for US, UTC for crypto. A time with an offset (`2024-01-02T09:30:00-05:00`) or an epoch is that instant. A plain date means the close of that session; use it for daily bars, because a daily bar with a time of day is read only at local midnight, at the open, or from the last minute before the close on.
- **Intraday bars.** Bars of 1, 5, 15 and 60 minutes are read as such; the time of a bar is its start. The smallest spacing between the rows decides the interval; a gap is fine when it is a multiple of that spacing. If the spacing is none of these, the rows are uneven, or a symbol has only one row, a CSV import fails until you state the interval: `--interval 5M` (`1D`, `1M`, `5M`, `15M` or `60M`), in Go `data.WithInterval`. An order fills on the next bar that opens after it was placed, also within the same day. A bar without volume counts as halted: nothing fills on it, and a position whose last bar has no volume fails `P2`. A `TIFDay` limit order is tried on one bar only; use `TIFGTC` to keep it for later bars.
- **Older stream files.** Import intraday files again, Binance ones included, and daily files whose rows have a time of day (other than midnight without an offset), if their stream was written before `import` had `--interval`. `court` refuses such a stream when a US bar lies before the session open. Otherwise it loads the stream without an error, and the result can be wrong: intraday bars count as daily bars, and a daily bar can carry the wrong session date or closing time. The same holds for Binance files imported without `--market`, which were stored as US stocks.
- **Large numbers.** One price, quantity or volume can be at most about 92.2 billion (`92233720368.54775807`). The loaders refuse a file with a larger volume, which some crypto tokens reach in a day.
- **Funding rates** are visible to a strategy as a series. They do not change cash, and an order for a perpetual ends the run with an error.

### Use stream files, splits and dividends in Go

`data.LoadStreamJSONL` reads the stream files that `import`, `collect` and `data.WriteStreamJSONL` write, with every kind of record:

```go
file, err := os.Open("stream.jsonl")
if err != nil {
	return err
}
defer file.Close()
stream, err := data.LoadStreamJSONL(file)
```

It keeps data from 2025-01-01 on, which `court` and `compare` drop; set `HoldoutStart` in `engine.Config` to leave it out. A Go strategy cannot read fundamentals and filings, and `data.WriteStreamJSONL` refuses a stream with filings.

Raw prices fall by three quarters on the day of a 4:1 split. Without a record of the split, the engine books that as a loss. No price loader adds splits or dividends, so write them yourself, one line each, into the stream file. These two lines are from [`examples/split_and_dividend`](../examples/split_and_dividend/sample.jsonl):

```json
{"kind":"corp_action","date":"2024-01-09","event_ts":1704810600000000,"available_ts":1704810600000000,"received_ts":1704810600000000,"symbol":"DEMO","market":"US","corp_action":{"action_kind":"SPLIT","num":4,"den":1}}
{"kind":"corp_action","date":"2024-01-12","event_ts":1705069800000000,"available_ts":1705069800000000,"received_ts":1705069800000000,"symbol":"DEMO","market":"US","corp_action":{"action_kind":"CASH_DIVIDEND","cash_per_share":"1"}}
```

- Write a split only when the prices in the file really change on that day. Yahoo prices, from a CSV or a download, are already adjusted for splits: a split line on them multiplies the shares a second time and shows a false profit, and the court does not notice it.
- `collect` already writes the splits it finds. The same line twice is applied twice.
- Lines with different times can stand in any order; lines with the same times are applied in file order. If a split and a dividend fall on the same day, put the split first when the dividend is per new share, and the dividend first when it is per old share.
- `date` is the first day that trades at the new price or without the dividend (the ex-date). Shares bought on that day do not get the dividend.
- The three times are that day's open in microseconds since 1970 UTC: 09:30 in New York or 09:00 in Seoul. All three are required.
- `num` and `den`: 4 and 1 turn 1000 shares into 4000. If a split can leave part of a share, add `cash_per_share`, the price paid for one whole new share; without it such a split ends the run with an error.
- `cash_per_share` of a dividend is the amount for each share held on that day, as text. It is credited in full; no dividend tax is taken.
- For a KRX stock, also set `prev_close` in the bar of that day to the last close before the split times `den / num`. Otherwise the engine can mistake the split for a move to the daily price limit. It then does not fill a `TIFMOC` sell on that day, and no sell at all if the day trades at one single price. After a reverse split the same holds for buys.
- A benchmark is compared by its raw closes. It gets neither splits nor dividends, so do not use a `BenchmarkSymbol` that split in the period.

The example buys 1000 shares, holds 4000 at the end and shows a profit of 23,699.975. Without the two lines the same prices show a loss of 370,300.025.

## 5. Test a claim that a strategy has an edge

`TrackBetaAudit` checks the calculation. To test whether a strategy beats idle cash by more than luck, use `TrackAlpha`, the default of `court`, with a hypothesis that you wrote down before the run.

A counted verdict (`DEV_PASS` or `PROVEN_VALID`) is possible only inside a clone or fork whose `go.mod` declares `module github.com/KimSeogyu/parangsae`, with the hypothesis in its `research/prereg/`. From any other module the best result is `UNCOUNTED_PASS`: set `ScratchTrialLogPath`, or leave `PreregPath` empty and set `PreregSHA256`.

Read [the court rules](./court.md) before you open a holdout. One unlock uses up that period for every strategy in the repository, and it cannot be undone.
