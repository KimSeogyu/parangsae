# parangsae

[![Go 1.27](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![License: Apache-2.0](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](./LICENSE)
[![CI](https://github.com/KimSeogyu/parangsae/actions/workflows/ci.yml/badge.svg)](https://github.com/KimSeogyu/parangsae/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/KimSeogyu/parangsae.svg)](https://pkg.go.dev/github.com/KimSeogyu/parangsae)

**A Go backtester that tries to prove your trading strategy wrong.**

You write a strategy in Go. `parangsae` replays market data through it, keeps the books in exact integer arithmetic, and then attacks the result: it changes future prices to see whether the strategy peeked, delays every order by one bar, and doubles the costs. If you claim the strategy beats cash, it also takes away the best trade and counts how many strategies were tried. You get a verdict with the numbers behind it, not only an equity curve.

It is built around daily data of the Korean market (KRX). The command-line tool can also run its built-in strategies on a paper, simulated or live account at Korea Investment & Securities (KIS).

## Quickstart

You need Go 1.27 or later. You do not need an API key or market data; the example brings its own sample.

```bash
git clone https://github.com/KimSeogyu/parangsae.git
cd parangsae
go run ./examples/etf_rebalance
```

This holds two ETFs at equal weight over 20 sessions and prints:

```text
FinalEquityTicks=10671757010016223
VERDICT: AUDIT_PASS | Strategy=etf_equal_weight | Hypothesis=etf_rebalance_demo | M=1 | Prereg=
  [TRUE ] P1 Causality (No Lookahead): 0-tick prefix diff across future price, disclosure, corporate action, fundamental & series mutations
  [TRUE ] P2 Real Fills & Exact Conservation: 0-tick conservation & verified raw marks across 33 fills (0 unfillable orders rejected)
  [TRUE ] P3 Portfolio Survival (Delay & 2x Cost): final=106717570.10016223 > 0; survives +1bar(106387837.19266627), 2x_cost(106587803.3161571)
  [TRUE ] P4 Beta Audit Metrics & Benchmark: raw_sr=156.7757 ex_sr=151.5393 cagr=1.4097 vol=0.0056 mdd=0.0000 rejected=0 bench(069500 cagr=1.8751 sr=691.8825 te=0.0061 ir=-28.8461 beta=-0.8178)
```

How to read it:

- `33 fills`: the strategy really traded. An audit with `0 fills` is an `AUDIT_FAIL`.
- `P1`: changing prices after a decision did not change anything before it.
- `P2`: cash, positions, fees and profit add up exactly after every step.
- `P3`: the final equity in KRW, and the same run with a one-bar delay and with doubled costs.
- `P4`: return and risk figures. The sample prices are **synthetic** and rise almost every day, so a Sharpe ratio of 156 says nothing about a real market.

The strategy is a few lines in [`examples/etf_rebalance/main.go`](./examples/etf_rebalance/main.go). `go run ./examples/sma_crossover` runs a moving-average crossover on two synthetic US stocks. The [quickstart guide](./docs/quickstart.md) continues with your own data, HTML reports and the command-line tool.

## Concepts

**Facts have three times.** Every bar, quote, filing and corporate action carries when it happened, when it could first be known, and when it was received. A strategy sees only what was known at its decision time. See [architecture](./docs/architecture.md).

**Money is integers.** Prices, quantities and cash are `int64` ticks of `10^-8`. The engine checks after every step that the ledger balances to zero ticks.

**Two kinds of verdict.** See [the court](./docs/court.md).

| Track | Question | Verdicts |
| --- | --- | --- |
| `TrackBetaAudit` | Is this portfolio computed correctly, and does it survive delay and doubled costs? | `AUDIT_PASS`, `AUDIT_FAIL` |
| `TrackAlpha` | Does it beat idle cash by more than luck, given how many strategies were tried? | `PROVEN_VALID`, `DEV_PASS`, `UNCOUNTED_PASS`, `REFUTED` |

`AUDIT_PASS` is not a claim that a strategy makes money. Live trading asks for a `PROVEN_VALID` receipt that fits the run (same parameters, symbols, costs and idle rate) unless the operator overrides it.

## Limits

- **Brokers.** `parangsae live` (modes `paper`, `sim` and `live`) works with KIS only. Alpaca, IBKR and Binance are Go adapters in [`broker`](./broker); no command uses them. The order limits, the receipt check and the order log belong to `GuardedExecutor`; an adapter called directly has none of them, and a Go program that uses the executor must open the log, compare accounts and report losses itself. See [brokers](./docs/brokers.md).
- **Perpetual futures, margin, funding, FX and liquidation** exist only as code in `internal/ledger`. No engine, court or command uses them. An order for a `CRYPTO_PERP` instrument, or for one in another currency than the account, ends a run with an error. The account currency is the currency of the cost market.
- **Short selling** through the public Go API is always rejected, also with `AllowShort`, because `strategy.Order` has no locate field.
- **Counted alpha verdicts** (`DEV_PASS`, `PROVEN_VALID`) are possible only inside a clone or fork of this repository. In your own module the best alpha result is `UNCOUNTED_PASS`.
- **KRX ETF fills have no size limit by default in a command-line beta audit.** The `etf_lp` policy ignores the traded volume of the day. Use `volume_cap` to limit fills to a share of it. The alpha track refuses `etf_lp`.
- **Timestamps without a time zone are read as the local time of the market**: Korean time for KRX, New York time for US, UTC for crypto.
- **Intraday bars** can be 1, 5, 15 or 60 minutes long. An order fills on the next bar that opens after it was placed, also within the same day.
- **No release yet.** There is no version tag, so `go get` resolves to a commit.

## Use it as a library

```bash
go get github.com/KimSeogyu/parangsae
```

| Package | Purpose |
| --- | --- |
| [`data`](./data) | Load CSV, Yahoo Finance, Binance Vision and order book files |
| [`strategy`](./strategy) | The `Strategy` interface, market data access and order builders |
| [`engine`](./engine) | Run a backtest |
| [`court`](./court) | Judge a strategy |
| [`report`](./report) | Write HTML reports and compare strategies |
| [`broker`](./broker) | KIS, Alpaca, IBKR and Binance adapters |
| [`instrument`](./instrument), [`timeline`](./timeline), [`fixed`](./fixed) | Market rules, time types and fixed-point numbers |

## Documentation

- [Quickstart guide](./docs/quickstart.md)
- [Architecture](./docs/architecture.md)
- [Court and beta audit](./docs/court.md)
- [Brokers and live safety](./docs/brokers.md)
- [Command-line reference](./cmd/parangsae/README.md)
- [Benchmarks and comparison with other engines](./benchmarks/compare.md)
- [Research records](./research/README.md)
- [Contributing](./CONTRIBUTING.md)

## License

[Apache License 2.0](./LICENSE)
