# internal/broker/sim

## Overview
A simulated KRX account for `parangsae live --mode=sim`. It implements `execution.ExecutionPort`, `execution.UnattributedOrderPort`, and `execution.OrderValidator` on one local JSON file and reads prices through a quote interface. It has no network code and never holds a KIS order client, so it cannot send a real order.

## Interface
- `type Quotes interface { FetchSessionQuote; FetchDailyDualOHLCV }` (`[account.go:Quotes]`): The only outside input; `kis.QuoteClient` implements it.
- `type Config struct { Path; Quotes; Now; Logger }` (`[account.go:Config]`).
- `func Create(cfg Config, initialCash fixed.Cash) (*Broker, error)` and `func Open(cfg Config) (*Broker, error)` (`[account.go:Create]`, `[account.go:Open]`): `Create` never replaces a file (`ErrAccountExists`); `Open` never invents one (`ErrAccountMissing`). Both lock `LockPath(path)` until `Close`; a second process gets `forward.ErrFileLocked`.
- `(*Broker) SubmitOrder`, `QueryOrder`, `QueryUnattributedOrder`, `CancelOrder`, `FetchAccountState`, `ValidateOrder`, `Mode` (always `execution.ModePaper`).
- `func (b *Broker) VerifyHoldings(ctx context.Context) error` (`[holdings.go:(*Broker).VerifyHoldings]`): Fails when a held symbol had a split or an ETF distribution.
- `func (b *Broker) SettleOrphanOrders(ctx context.Context, known func(clientOrderID string) bool) error` (`[settle.go:(*Broker).SettleOrphanOrders]`): Ends every open order that the caller does not track, and fails with the time to try again while one of them can still fill. Tracked orders are left alone, because their fills must reach the caller through `QueryOrder`.
- `ErrAccountMissing`, `ErrAccountExists`, `ErrAccountCorrupt`, `ErrNotSimAccount`, `ErrCorporateAction`, `ErrMarketData` (`[state.go:ErrAccountCorrupt]`).

## Invariants
- Persist first: an order, a fill, or a cancel is written with `forward.WriteFileAtomic` before it is reported. If the write fails, the caller gets a plain error (unknown outcome) and the file is read again before the next call. The same client order id never creates a second order (`[account.go:(*Broker).commit]`, `[submit.go:order.repeatAck]`).
- A damaged file is an error. Reading checks the schema, unknown fields, every order, and that cash and holdings equal what the fills add up to (`[verify.go:accountState.verify]`).
- Fill time and price (KST) (`[submit.go]`, `[settle.go]`):
  - `[08:30, 09:00)`: that session's raw open. `[15:20, 15:30)`: that session's raw close. Both stay `Acked` until the daily row is final at 18:00 (`kis.DailyRowFinalAfterClose`), because the volume cap needs the final volume.
  - `[09:00, 15:20)`: the current price at submission plus the engine's slippage (10 bps against the order), kept inside the price limits. One fill at submission; the rest expires at 15:30. An order on a symbol that KIS marks as halted does not fill; a quote without a status code refuses the order.
  - Outside these windows or on a closed day the order is rejected.
  - If the session row is still missing at 08:30 of the next session, the order expires. Rows of other dates are never used.
- No fill: a buy at the upper limit, a sell at the lower limit (by the quoted limits, by `pit.CheckKRXBarHygiene`, or by `pit.CheckKRXClosingAuctionLock`), a halted or zero-volume session, or a bar that fails hygiene.
- Volume cap: all fills of one symbol in one session share 10% of that session's volume, in whole shares, as in the court (`[submit.go:accountState.sessionCapLeftTicks]`).
- Buying power: a market buy reserves quantity times the upper limit price plus the fee until it ends. It is rejected when cash minus the other open buys does not cover that. A sell is rejected when it exceeds the holding minus open sells (`[submit.go:accountState.requireCovered]`).
- Costs: fee and tax are each rounded down to whole won per order, with the tax rate of the T+2 settlement day. The live ledger books the same amounts, so reconciliation passes with zero tolerance (`[costs.go:wholeWonCost]`).
- Cash is one T+2 total: sale proceeds can be used for a buy at once.
- Splits and ETF distributions fail closed. For every holding, the final daily rows since its first purchase are checked once per session and again after each order that ends; if the adjusted/raw ratio moves by more than won rounding, every later call returns `ErrCorporateAction` and the account cannot continue. Rows of a running session are not judged, because the raw and adjusted rows are two requests and the price can move between them. Only nights on which the shares were held count. A position sold in full moves to `unverified_sales` with the sessions it was held, and stays there until the rows up to its sale session are verified, even if the row of that session arrives days late; a later purchase of the same symbol starts a new holding (`[holdings.go:(*Broker).verifyHoldings]`, `[state.go:accountState.removeShares]`).
- Cash dividends of KOSPI and KOSDAQ stocks are not detected, because the KIS adjusted price does not include them. They are missing from the simulated cash, as they are from the court's. Each verified session of a stock holding logs a warning (`[holdings.go:(*Broker).verifySpan]`).
- Trading halts are known only from the status code at submission and from the daily row. A halt or a volatility interruption that KIS reports in another way does not stop a regular-session fill.

## Side Effects
- Reads and atomically replaces the account file (`0600`) and holds `<account>.lock`, both through `internal/forward`.
- Calls `Quotes` for the current price at submission and for daily rows at settlement and when holdings are checked.
- Logs every accepted and ended order; each message contains the word "simulated".

## Verification
- Run: `go test -race ./internal/broker/sim/...`
