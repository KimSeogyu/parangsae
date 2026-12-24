# Architecture

`parangsae` is one Go module. Public packages at the top level are thin layers over `internal/`, and `cmd/parangsae` is the only binary. [`spec/arch/policy.json`](../spec/arch/policy.json) lists which package may import which, and which may use floating point, the network, the environment or order submission. `internal/archcheck` enforces it in `go test`.

```text
CSV / Yahoo / Binance / OpenDART / KIS
                 |
               data            builds a timeline.Stream
                 |
 strategy --> engine           fills orders, keeps the ledger
                 |
               court           runs the engine again under changed conditions
                 |
               report          HTML and tables
```

## Facts and time

Every observation is a `timeline.Fact` with three times:

- `Event`: when it happened.
- `Available`: when an observer could first know it.
- `Received`: when the local system recorded it.

`timeline.NewStream` checks that `Event` and `Available` are positive and that `Available >= Event`. It does **not** check `Received`. Only the JSONL reader, which the command-line tool and `data.LoadStreamJSONL` share, refuses `Received < Available`, so a stream that you build in Go can be written to a file that neither reads back. The Binance feed makes such facts when the exchange clock is ahead of the local one.

Facts are sorted by `Available`, `Event` and `Seq`. Kind, symbol, `Received` and payload break ties, so the order of the input does not matter.

A strategy never gets a raw fact. It gets a `Causal[T]`, which only `internal/timeline` can create, and only when `Available` is not after the decision time. The architecture check refuses code that builds one elsewhere. Payloads with slices, such as order books, are copied on access so that a strategy cannot change engine state.

Development runs drop every fact on or after `HoldoutStart` before the engine sees the stream.

## Money

Prices, quantities and cash are `int64` ticks of `10^-8`. Products use a 128-bit intermediate value and return an error instead of wrapping. The packages on the money path may not use floating point; `strategy`, `court` and `report` may, and orders are converted to ticks before they reach the engine.

After every engine step `ledger.ConservationCheck` proves with `math/big.Int` that cash, unsettled cash and positions equal the initial cash plus all profit, interest and dividends minus all costs. A fill or corporate action that fails restores the ledger to its state before it.

## Fills

- **Bars.** An order fills on a bar that opens after the order was submitted. `volume_cap` limits the fills of a bar to `MaxParticipationBps` of its volume (10% by default) and is the default. `etf_lp`, which the command line uses for `KRX_ETF` in a beta audit, has no size limit; see [the court rules](./court.md#fill-size-of-krx-etfs).
- **Quotes and order books.** An order walks the opposite levels of the book by price. Depth that an order took stays taken until a quote, delta or snapshot really changes that level, so none is used twice, in one step or across steps. An older sequence number is refused. A `TIFDay` order ends with its session, and `TIFMOO` and `TIFMOC` orders are rejected, because a book has no auction. When a symbol has both feeds, an order that is still open follows the rules of bars in a step with only a bar.
- **Value of a holding.** With quotes or a book, a long is valued at the best bid and a short at the best ask, not at the midpoint; a later trade sets the value to its price. A quote with only an ask can lower the value of a long but never raise it. A quote with only a bid may raise a long to that bid, because the long can be sold there. For a short the two sides swap roles.
- **Intraday bars** fill the same way: an order placed on one bar fills on the next one. See the [rules of the loaders](./quickstart.md#4-import-other-formats).
- **Short selling** needs a locate id, which `strategy.Order` cannot carry. So the public API rejects every short order, with `Config.AllowShort` too (`locate_required`).

## Perpetual futures and currencies: ledger code only

`internal/ledger` can hold several currencies, convert them, and book perpetual contracts with margin, funding and liquidation. `VerifyMultiConservation` checks such a ledger. This code is covered by tests, but **no engine, court or command calls it**.

A backtest keeps one cash account in the currency of the cost market (`Costs.Market`). An order for a `CRYPTO_PERP` instrument, or for one in another currency, ends the run with an error (`ErrPerpUnsupported`, `ErrForeignCurrency`). Bars, quotes and funding rates of such instruments stay visible to the strategy and do not change cash.

## What enforces the rules

| Rule | Enforced by |
| --- | --- |
| Imports, floating point, effects, sealed `Causal[T]` | `internal/archcheck` with planted violations |
| Links and source references in the documentation | `internal/archcheck` |
| Order lifecycle (9 states, 13 events) | [`transitions.json`](../internal/execution/testdata/transitions.json) and state-machine tests |
| Ledger balance on every engine step | `VerifyConservation` through `ConservationCheck` |
| Fixed-point arithmetic | Fuzzing against `math/big.Rat` |
| Trial log is append-only | Hash chain in `internal/forward` and `./scripts/verify.sh trial-log` |
