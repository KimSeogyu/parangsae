# Brokers and live safety

**What works from the command line:** `parangsae live` with `--mode=paper`, `sim` or `live` supports Korea Investment & Securities (KIS) only. There is no flag to choose another broker. Alpaca, Interactive Brokers (IBKR) and Binance exist as Go adapters in the [`broker`](../broker) package; you have to write the program that uses them.

## Modes of `parangsae live`

| Mode | Quotes | Orders |
| --- | --- | --- |
| `paper` (default) | KIS paper server | KIS paper account |
| `sim` | Real KIS server, read only | A local account file (`--sim-account`); nothing is sent to KIS |
| `live` | Real KIS server | **Real money** |

The quote client of `sim` has no order method and no account number, and its HTTP transport refuses every path except the token and quotations.

## Safety gates

These gates belong to `GuardedExecutor`. `parangsae live` sends every order through it and does everything in this section. Your own Go program must do [part of the work itself](#what-your-own-go-program-must-do).

> **An adapter used directly has no limits, no receipt check and no order log.** `SubmitOrder` of a KIS, Alpaca, IBKR or Binance client created with `ModeLive` sends the order at once. Besides the terms of the order it checks only the points under [Go adapters](#go-adapters). In your own program, put the adapter into `broker.NewGuardedExecutor` and send orders with `Dispatch`, after the [three steps below](#what-your-own-go-program-must-do).

For `ModeLive` the executor requires:

1. **Explicit consent:** `--confirm-live`.
2. **Limits:** a positive `--max-order-krw` and `--max-daily-loss-krw`. Go callers can set limits per currency, and `MaxOrderKRW` covers an order in another currency only with a rate in `LiveSafetyFlags.FXRatesToBase`. Without a rate the limit of that currency applies alone; without both the order is refused. After the reported losses of a day reach the daily limit, only orders that reduce a position go out.
3. **A receipt:** a `PROVEN_VALID` verdict (`--proven-receipt`) of the same strategy and court code, whose row is in `research/prereg/trials.jsonl` (`--trial-log`). No other verdict is accepted. `parangsae live` also checks that the receipt fits the run, which `GuardedExecutor` does not: the same strategy parameters, an idle-cash rate of 300 bps, KRX costs not below the default schedule, and for bar strategies the same symbols as `--universe`, each judged as a stock or as an ETF as it will be traded. A filing strategy has no `--universe` and trades only KOSPI and KOSDAQ stocks, so every symbol in its receipt must have been judged as a stock. `--allow-unverified` turns this gate off.

In every mode `parangsae live` also:

4. **Writes before it sends.** Each order gets a fixed id and is saved to the write-ahead log before the request. An order whose answer was lost becomes `Unknown` and is looked up at the broker before anything is retried. The allowed state changes are in [`transitions.json`](../internal/execution/testdata/transitions.json).
5. **Compares accounts at the start.** The local ledger must match the broker's cash, positions and open orders, within `--cash-tolerance-krw`. A difference stops the start. `--bootstrap-from-broker` creates the first ledger. A halt stays after a restart until `--reset-halt`.

### What your own Go program must do

`NewGuardedExecutor` does not do these three things for you:

- **Keep a log.** Open one with `broker.OpenWAL` (KIS) or `broker.OpenVenueWAL` (other brokers) and pass it in. With a `nil` log orders still go out, also in `ModeLive`, and nothing is recorded: a restart forgets sent orders, reported losses and halts.
- **Compare accounts.** Call `Reconcile` before the first order. `ModeLive` refuses every order until it has succeeded once; `ModePaper` does not check.
- **Report losses.** Pass every realized loss to `AddDailyLoss`. Without these reports the daily loss limit never triggers.

An order whose answer was lost halts the executor, and only your program can end the halt: look the order up with `ResolveUnknown`, call `Reconcile`, then `OperatorReset`.

**Limits for another module.** `Reconcile` and orders with `ReduceOnly` need a ledger from an internal package, and no public function creates one. A receipt can be made only inside this repository, and the public packages have no function that checks one, so gate 3 can be passed only with `AllowUnverified`. Whether the Go API should support `ModeLive` is not decided; treat the adapters as paper and quote clients until then.

## Credentials

Set environment variables, or put them in `~/.config/parangsae/secrets.env` with mode `0600`. `PARANGSAE_SECRETS_FILE` names another file. [`.env.example`](../.env.example) lists the KIS and OpenDART names.

```bash
./parangsae collect --check-creds
```

This shows which **OpenDART and KIS** keys are present, without their values. It does not look at the keys of the other brokers.

## KIS (KRX stocks and ETFs)

- Whole shares on the KRX price grid, settlement on T+2.
- Disclosure strategies (`tender`, `rights`) send market orders from 09:00 to 15:20 KST.
- Bar strategies trade in the auctions: opening orders from 08:30 to 09:00, closing orders from 15:20 to 15:30. Closing buys are limit orders 1% above the current price.
- Paper: `KIS_PAPER_APP_KEY`, `KIS_PAPER_APP_SECRET`, `KIS_PAPER_ACCOUNT_NO`. Live: the same names with `KIS_LIVE_`. `sim` needs only the live key and secret. Disclosure strategies also need `OPENDART_API_KEY`.

The [command-line reference](../cmd/parangsae/README.md) describes every flag and the known differences between `court`, `sim` and a real account.

## Go adapters

| | Alpaca | IBKR (Client Portal) | Binance |
| --- | --- | --- | --- |
| Constructor | `NewAlpacaClient` | `NewIBKRClient` | `NewBinanceClient` |
| Markets | US stocks | US stocks | Spot, USD-M perpetuals |
| Keys | `ALPACA_API_KEY`, `ALPACA_API_SECRET` | `IBKR_ACCOUNT_ID`, and `IBKR_SESSION_COOKIE` or `IBKR_TOKEN` | `BINANCE_API_KEY`, and `BINANCE_API_SECRET` or `BINANCE_ED25519_PRIVATE_KEY` |
| Other addresses | `ALPACA_BASE_URL`, `ALPACA_DATA_URL` | `IBKR_BASE_URL` | `BINANCE_BASE_URL`, `BINANCE_FAPI_BASE_URL`, `BINANCE_WS_URL` |

- Each has a quote-only client (`NewAlpacaQuoteClient`, `NewIBKRQuoteClient`, `NewBinanceQuoteClient`) that refuses order and account requests.
- **Server and mode.** The KIS, Alpaca and Binance clients refuse a server of the other mode: `ModePaper` refuses the known production servers, `ModeLive` the known paper and test servers. They know these servers by name only, so a proxy in front of a production server is not detected. A name with non-ASCII characters is refused in both modes.
- **Shared Binance address.** Quotes and orders both read `BINANCE_BASE_URL` (perpetuals: `BINANCE_FAPI_BASE_URL`). With a production server there, quotes work and `NewBinanceClient` refuses `ModePaper`.
- **Market of an order.** An Alpaca, IBKR or Binance order must set `Market`: `MarketUS` for the first two, `MarketCryptoSpot` or `MarketCryptoPerp` for Binance. Without it the order is refused. A Binance symbol must end in the `QuoteCurrency` of the client (`USDT` by default).
- **IBKR paper login.** The gateway serves paper and live logins at one address. So before its first order or cancel, a `ModePaper` client asks `/v1/api/iserver/accounts` and sends only when the answer has `isPaper: true` and `IBKR_ACCOUNT_ID` as `selectedAccount`. After one good answer it does not ask again, and `ModeLive` does not check the login. **Not verified:** this was tested with a scripted gateway only, never with a real one. Check the answer of your gateway for a paper and a live login first.
- **IBKR contracts:** if a symbol has more than one US contract, the order is refused until you name the contract in `Config.ConIDs`.
- **Binance orders:** stop and stop-limit orders on perpetuals are refused, because they need an endpoint that is not supported. On spot, a reduce-only order must be a sell. `TIFDay` is sent as `GTC`, so it does not end with the day.
- **Binance feed:** `NewBinanceFeed` emits trades, quotes and order books as facts. It reconnects by itself, also after `IdleTimeout` (one minute by default) without market data.
