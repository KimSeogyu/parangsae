//! Live public-market, zero-live-order paper trading runner for H06
//! (8-Coin Cross-Sectional Funding-Spread Long/Short Perpetuals).
//!
//! Polls Binance USD-M Futures public REST endpoints ONLY (`GET /fapi/v1/time`,
//! `/fapi/v1/ticker/bookTicker`, `/fapi/v1/premiumIndex`, `/fapi/v1/fundingRate`),
//! feeds live quotes and causal funding history into `XsecFundingSession`,
//! persists crash-recoverable `state.snapshot.json`, event-only `decisions.wal`,
//! and rotating `telemetry.jsonl`, and writes atomic `latest-status.json` and
//! `heartbeat.epoch` files.
//!
//! Zero API keys. Zero signed endpoints. Zero order submission routes.
//! Pure checked `i128` fixed-point (`10^8` ticks); zero floating-point arithmetic.

#![forbid(unsafe_code)]
#![deny(clippy::float_arithmetic)]
#![deny(clippy::cast_precision_loss)]
#![cfg_attr(not(test), deny(clippy::unwrap_used))]
#![cfg_attr(not(test), deny(clippy::expect_used))]

use parangsae_backtest::cli_args as common;

use std::collections::{BTreeMap, BTreeSet};
use std::ffi::OsString;
use std::fs::{self, File};
use std::io::Write;
use std::path::{Path, PathBuf};
use std::process::ExitCode;
use std::thread;
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

use parangsae_backtest::pm_carry::{
    parse_book_tickers, parse_funding_history, parse_premium_index, parse_server_time_ms,
    LiveMarkFunding,
};
use parangsae_backtest::tradfi200::check_not_holdout_path;
use parangsae_backtest::xsec_funding::{
    default_telemetry_wal_config, LivePerpQuote, XsecFundingConfig, XsecFundingSession,
    XsecFundingState,
};
use parangsae_backtest::FundingStamp;
use parangsae_core::{Price, Symbol, BPS_SCALE};
use reqwest::blocking::Client;
use serde::{Deserialize, Serialize};

const DEFAULT_FAPI_BASE: &str = "https://fapi.binance.com";
const DEFAULT_SYMBOLS_CSV: &str =
    "BTCUSDT,ETHUSDT,SOLUSDT,BNBUSDT,XRPUSDT,DOGEUSDT,ADAUSDT,AVAXUSDT";
const DEFAULT_INITIAL_USDT: u64 = 20_000;
const DEFAULT_TOP_K: usize = 2;
const DEFAULT_LEG_WEIGHT_BPS: i64 = 1_250;
const DEFAULT_REBALANCE_HOURS: u64 = 72;
const DEFAULT_FUNDING_WINDOW_HOURS: u64 = 72;
const DEFAULT_FEE_BPS: i64 = 5;
const DEFAULT_SLIPPAGE_BPS: i64 = 2;
const DEFAULT_MAX_DRAWDOWN_BPS: u32 = 1_000;
const DEFAULT_POLL_INTERVAL_SEC: u64 = 15;
const DEFAULT_HEARTBEAT_TIMEOUT_SEC: u64 = 60;
const DEFAULT_MAX_CLOCK_SKEW_MS: u64 = 2_000;
const FUNDING_HISTORY_LIMIT: u32 = 30;
const FUNDING_REFRESH_TICKS: u64 = 12;
const HTTP_TIMEOUT_SECS: u64 = 10;
const USDT_SCALE_I64: i64 = 100_000_000;
const STRATEGY_PROVENANCE_UNVERIFIED: &str = "UNVERIFIED_MANUAL";

const USAGE: &str = "xsec_funding_paper_live --allow-unverified --state-dir <DIR> \
[--symbols BTCUSDT,ETHUSDT,SOLUSDT,BNBUSDT,XRPUSDT,DOGEUSDT,ADAUSDT,AVAXUSDT] \
[--initial-usdt 20000] [--top-k 2] [--leg-weight-bps 1250] [--rebalance-hours 72] \
[--funding-window-hours 72] [--fee-bps 5] [--slippage-bps 2] [--max-drawdown-bps 1000] \
[--poll-interval-sec 15] [--heartbeat-timeout-sec 60] [--max-clock-skew-ms 2000] \
[--max-ticks <N>]";

#[derive(Clone, Debug, PartialEq, Eq)]
struct CliConfig {
    strategy: XsecFundingConfig,
    state_dir: PathBuf,
    poll_interval_sec: u64,
    heartbeat_timeout_sec: u64,
    max_clock_skew_ms: u64,
    max_ticks: Option<u64>,
    fapi_base_url: String,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
struct XsecSymbolStatusJson {
    trailing_72h_funding_ticks: i64,
    target_weight_bps: i64,
    position_ticks: i64,
    mark_price_ticks: Option<i64>,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
struct XsecStatusSnapshot {
    strategy: String,
    strategy_provenance: String,
    tick_count: u64,
    utc_ms: u64,
    risk_halted: bool,
    halt_cause: Option<String>,
    risk_mode: String,
    halt_epoch: u64,
    initial_usdt_ticks: i64,
    equity_ticks: i64,
    cash_ticks: i64,
    peak_equity_ticks: i64,
    net_pnl_ticks: i64,
    net_return_bps: i64,
    bars_evaluated: u64,
    trades_executed: u64,
    total_fees_ticks: i64,
    total_slippage_ticks: i64,
    total_funding_ticks: i64,
    last_rebalance_us: Option<i64>,
    positions_ticks: BTreeMap<String, i64>,
    symbols: BTreeMap<String, XsecSymbolStatusJson>,
}

fn next_utf8_value(
    inline: Option<&str>,
    args: &mut impl Iterator<Item = OsString>,
    flag: &str,
) -> Result<String, String> {
    common::take_value(inline.map(OsString::from), args, flag)?
        .into_string()
        .map_err(|_| format!("{flag} value is not UTF-8"))
}

fn set_flag_once(slot: &mut bool, flag: &str, inline: Option<&str>) -> Result<(), String> {
    if inline.is_some() {
        return Err(format!("unexpected value for {flag}"));
    }
    if *slot {
        return Err(format!("duplicate argument: {flag}"));
    }
    *slot = true;
    Ok(())
}

fn parse_u64_flag(raw: &str, flag: &str) -> Result<u64, String> {
    raw.parse::<u64>()
        .map_err(|_| format!("{flag} must be a non-negative integer"))
}

fn parse_i64_flag(raw: &str, flag: &str) -> Result<i64, String> {
    raw.parse::<i64>()
        .map_err(|_| format!("{flag} must be a signed integer"))
}

fn parse_args(args: impl Iterator<Item = OsString>) -> Result<CliConfig, String> {
    let mut symbols_raw: Option<String> = None;
    let mut initial_usdt_raw: Option<u64> = None;
    let mut top_k_raw: Option<usize> = None;
    let mut leg_weight_bps_raw: Option<i64> = None;
    let mut rebalance_hours_raw: Option<u64> = None;
    let mut funding_window_hours_raw: Option<u64> = None;
    let mut fee_bps_raw: Option<i64> = None;
    let mut slippage_bps_raw: Option<i64> = None;
    let mut max_drawdown_bps_raw: Option<u32> = None;
    let mut poll_interval_sec: Option<u64> = None;
    let mut heartbeat_timeout_sec: Option<u64> = None;
    let mut max_clock_skew_ms: Option<u64> = None;
    let mut max_ticks: Option<u64> = None;
    let mut state_dir: Option<PathBuf> = None;
    let mut loopback_fapi_url: Option<String> = None;
    let mut allow_unverified = false;

    let mut iter = args;
    while let Some(arg) = iter.next() {
        let arg = arg.into_string().map_err(|_| "non-UTF-8 argument")?;
        let (flag, inline) = common::split_long_flag(&arg);
        match flag {
            "--symbols" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                common::set_once(&mut symbols_raw, flag, value)?;
            }
            "--initial-usdt" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                common::set_once(&mut initial_usdt_raw, flag, parse_u64_flag(&value, flag)?)?;
            }
            "--top-k" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                let parsed = usize::try_from(parse_u64_flag(&value, flag)?)
                    .map_err(|_| "--top-k overflow".to_owned())?;
                common::set_once(&mut top_k_raw, flag, parsed)?;
            }
            "--leg-weight-bps" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                common::set_once(&mut leg_weight_bps_raw, flag, parse_i64_flag(&value, flag)?)?;
            }
            "--rebalance-hours" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                common::set_once(
                    &mut rebalance_hours_raw,
                    flag,
                    parse_u64_flag(&value, flag)?,
                )?;
            }
            "--funding-window-hours" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                common::set_once(
                    &mut funding_window_hours_raw,
                    flag,
                    parse_u64_flag(&value, flag)?,
                )?;
            }
            "--fee-bps" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                common::set_once(&mut fee_bps_raw, flag, parse_i64_flag(&value, flag)?)?;
            }
            "--slippage-bps" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                common::set_once(&mut slippage_bps_raw, flag, parse_i64_flag(&value, flag)?)?;
            }
            "--max-drawdown-bps" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                let parsed = u32::try_from(parse_u64_flag(&value, flag)?)
                    .map_err(|_| "--max-drawdown-bps must be in 1..=10000".to_owned())?;
                common::set_once(&mut max_drawdown_bps_raw, flag, parsed)?;
            }
            "--poll-interval-sec" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                common::set_once(&mut poll_interval_sec, flag, parse_u64_flag(&value, flag)?)?;
            }
            "--heartbeat-timeout-sec" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                common::set_once(
                    &mut heartbeat_timeout_sec,
                    flag,
                    parse_u64_flag(&value, flag)?,
                )?;
            }
            "--max-clock-skew-ms" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                common::set_once(&mut max_clock_skew_ms, flag, parse_u64_flag(&value, flag)?)?;
            }
            "--max-ticks" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                let parsed = parse_u64_flag(&value, flag)?;
                if parsed == 0 {
                    return Err("--max-ticks must be >= 1".to_owned());
                }
                common::set_once(&mut max_ticks, flag, parsed)?;
            }
            "--state-dir" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                if value.trim().is_empty() {
                    return Err("--state-dir must not be empty".to_owned());
                }
                common::set_once(&mut state_dir, flag, PathBuf::from(value))?;
            }
            "--allow-unverified" => set_flag_once(&mut allow_unverified, flag, inline)?,
            "--loopback-fapi-url" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                if !value.starts_with("http://127.0.0.1:") {
                    return Err(
                        "--loopback-fapi-url must start with http://127.0.0.1: (loopback tests only)"
                            .to_owned(),
                    );
                }
                common::set_once(
                    &mut loopback_fapi_url,
                    flag,
                    value.trim_end_matches('/').to_owned(),
                )?;
            }
            other => return Err(format!("unknown argument: {other}")),
        }
    }

    if !allow_unverified {
        return Err(
            "missing --allow-unverified (unverified manual paper launch must be explicit)"
                .to_owned(),
        );
    }

    let state_dir = state_dir.ok_or_else(|| "missing required --state-dir".to_owned())?;
    check_not_holdout_path(&state_dir).map_err(|err| err.to_string())?;

    let symbols_csv = symbols_raw.unwrap_or_else(|| DEFAULT_SYMBOLS_CSV.to_owned());
    let mut symbols = Vec::new();
    let mut seen = BTreeSet::new();
    for part in symbols_csv.split(',') {
        let trimmed = part.trim();
        if trimmed.is_empty() {
            continue;
        }
        let sym = Symbol::new(trimmed).map_err(|err| format!("--symbols {trimmed}: {err}"))?;
        if !seen.insert(sym.clone()) {
            return Err(format!("duplicate symbol in --symbols: {sym}"));
        }
        symbols.push(sym);
    }

    let initial_usdt_whole = initial_usdt_raw.unwrap_or(DEFAULT_INITIAL_USDT);
    if initial_usdt_whole == 0 {
        return Err("--initial-usdt must be >= 1".to_owned());
    }
    let initial_usdt_ticks = i64::try_from(initial_usdt_whole)
        .ok()
        .and_then(|v| v.checked_mul(USDT_SCALE_I64))
        .ok_or_else(|| "--initial-usdt overflows fixed-point ticks".to_owned())?;

    let strategy = XsecFundingConfig {
        symbols,
        initial_usdt_ticks,
        top_k: top_k_raw.unwrap_or(DEFAULT_TOP_K),
        leg_weight_bps: leg_weight_bps_raw.unwrap_or(DEFAULT_LEG_WEIGHT_BPS),
        rebalance_hours: rebalance_hours_raw.unwrap_or(DEFAULT_REBALANCE_HOURS),
        funding_window_hours: funding_window_hours_raw.unwrap_or(DEFAULT_FUNDING_WINDOW_HOURS),
        fee_bps: fee_bps_raw.unwrap_or(DEFAULT_FEE_BPS),
        slippage_bps: slippage_bps_raw.unwrap_or(DEFAULT_SLIPPAGE_BPS),
        max_drawdown_bps: max_drawdown_bps_raw.unwrap_or(DEFAULT_MAX_DRAWDOWN_BPS),
    };
    strategy.validate().map_err(|err| err.to_string())?;

    let poll_interval_sec = poll_interval_sec.unwrap_or(DEFAULT_POLL_INTERVAL_SEC);
    let heartbeat_timeout_sec = heartbeat_timeout_sec.unwrap_or(DEFAULT_HEARTBEAT_TIMEOUT_SEC);
    let max_clock_skew_ms = max_clock_skew_ms.unwrap_or(DEFAULT_MAX_CLOCK_SKEW_MS);

    if poll_interval_sec == 0 {
        return Err("--poll-interval-sec must be >= 1".to_owned());
    }
    if heartbeat_timeout_sec == 0 {
        return Err("--heartbeat-timeout-sec must be >= 1".to_owned());
    }

    Ok(CliConfig {
        strategy,
        state_dir,
        poll_interval_sec,
        heartbeat_timeout_sec,
        max_clock_skew_ms,
        max_ticks,
        fapi_base_url: loopback_fapi_url.unwrap_or_else(|| DEFAULT_FAPI_BASE.to_owned()),
    })
}

fn now_utc_ms() -> Result<u64, String> {
    let dur = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_err(|err| format!("system clock before unix epoch: {err}"))?;
    u64::try_from(dur.as_millis()).map_err(|_| "system clock millis overflow".to_owned())
}

fn ms_to_us_i64(ms: u64) -> Result<i64, String> {
    i64::try_from(ms)
        .ok()
        .and_then(|v| v.checked_mul(1_000))
        .ok_or_else(|| "timestamp micros overflow".to_owned())
}

fn write_atomic(path: &Path, content: &str) -> Result<(), String> {
    let mut os = path.as_os_str().to_os_string();
    os.push(".tmp");
    let tmp = PathBuf::from(os);
    {
        let mut file =
            File::create(&tmp).map_err(|err| format!("create {}: {err}", tmp.display()))?;
        file.write_all(content.as_bytes())
            .map_err(|err| format!("write {}: {err}", tmp.display()))?;
        file.sync_all()
            .map_err(|err| format!("sync {}: {err}", tmp.display()))?;
    }
    fs::rename(&tmp, path)
        .map_err(|err| format!("rename {} -> {}: {err}", tmp.display(), path.display()))?;
    Ok(())
}

fn get_public_text(client: &Client, url: &str) -> Result<String, String> {
    let resp = client
        .get(url)
        .send()
        .map_err(|err| format!("GET {url}: {err}"))?;
    let status = resp.status();
    if status.as_u16() == 451 {
        return Err(format!("BLOCKED HTTP 451 restricted jurisdiction on {url}"));
    }
    if !status.is_success() {
        return Err(format!("GET {url} -> HTTP {}", status.as_u16()));
    }
    resp.text().map_err(|err| format!("read body {url}: {err}"))
}

fn fetch_server_time_ms(client: &Client, fapi_base: &str) -> Result<u64, String> {
    let url = format!("{fapi_base}/fapi/v1/time");
    let body = get_public_text(client, &url)?;
    parse_server_time_ms(&body)
}

fn preflight_check(
    client: &Client,
    fapi_base: &str,
    max_clock_skew_ms: u64,
) -> Result<u64, String> {
    let server_ms = fetch_server_time_ms(client, fapi_base)?;
    let local_ms = now_utc_ms()?;
    let skew = local_ms.abs_diff(server_ms);
    if skew > max_clock_skew_ms {
        return Err(format!(
            "clock skew {skew} ms on {fapi_base}/fapi/v1/time exceeds {max_clock_skew_ms} ms budget"
        ));
    }
    Ok(server_ms)
}

fn fetch_book_map(
    client: &Client,
    fapi_base: &str,
    symbols: &BTreeSet<Symbol>,
) -> Result<BTreeMap<Symbol, (Price, Price)>, String> {
    let url = format!("{fapi_base}/fapi/v1/ticker/bookTicker");
    let body = get_public_text(client, &url)?;
    let map = parse_book_tickers(&body, symbols)?;
    for sym in symbols {
        if !map.contains_key(sym) {
            return Err(format!("missing bookTicker row for {sym}"));
        }
    }
    Ok(map)
}

fn fetch_premium_map(
    client: &Client,
    fapi_base: &str,
    symbols: &BTreeSet<Symbol>,
) -> Result<BTreeMap<Symbol, LiveMarkFunding>, String> {
    let url = format!("{fapi_base}/fapi/v1/premiumIndex");
    let body = get_public_text(client, &url)?;
    let map = parse_premium_index(&body, symbols)?;
    for sym in symbols {
        if !map.contains_key(sym) {
            return Err(format!("missing premiumIndex row for {sym}"));
        }
    }
    Ok(map)
}

fn fetch_symbol_funding(
    client: &Client,
    fapi_base: &str,
    symbol: &Symbol,
    limit: u32,
) -> Result<Vec<FundingStamp>, String> {
    let url = format!("{fapi_base}/fapi/v1/fundingRate?symbol={symbol}&limit={limit}");
    let body = get_public_text(client, &url)?;
    parse_funding_history(&body, symbol)
}

struct TickPoll {
    server_ms: u64,
    quotes: BTreeMap<Symbol, LivePerpQuote>,
    next_funding_ms: BTreeMap<Symbol, u64>,
    funding_by_symbol: BTreeMap<Symbol, Vec<FundingStamp>>,
}

fn poll_market(
    client: &Client,
    fapi_base: &str,
    symbols: &[Symbol],
    symbol_set: &BTreeSet<Symbol>,
    tick: u64,
    prev_next_funding: &BTreeMap<Symbol, u64>,
) -> Result<TickPoll, String> {
    let server_ms = fetch_server_time_ms(client, fapi_base)?;
    let book_map = fetch_book_map(client, fapi_base, symbol_set)?;
    let prem_map = fetch_premium_map(client, fapi_base, symbol_set)?;

    let mut quotes = BTreeMap::new();
    let mut next_funding_ms = BTreeMap::new();
    let mut funding_by_symbol = BTreeMap::new();

    for sym in symbols {
        let (bid, ask) = book_map
            .get(sym)
            .copied()
            .ok_or_else(|| format!("missing bookTicker for {sym}"))?;
        let prem = prem_map
            .get(sym)
            .ok_or_else(|| format!("missing premiumIndex for {sym}"))?;
        let quote = LivePerpQuote::new(bid.ticks(), ask.ticks(), prem.mark_price.ticks())
            .map_err(|err| format!("invalid quote for {sym}: {err}"))?;
        quotes.insert(sym.clone(), quote);
        next_funding_ms.insert(sym.clone(), prem.next_funding_time_ms);

        let due = prev_next_funding
            .get(sym)
            .is_some_and(|&next_ms| server_ms >= next_ms);
        if tick == 1 || tick.is_multiple_of(FUNDING_REFRESH_TICKS) || due {
            let stamps = fetch_symbol_funding(client, fapi_base, sym, FUNDING_HISTORY_LIMIT)?;
            funding_by_symbol.insert(sym.clone(), stamps);
        }
    }

    Ok(TickPoll {
        server_ms,
        quotes,
        next_funding_ms,
        funding_by_symbol,
    })
}

fn compute_return_bps(initial_ticks: i64, equity_ticks: i64) -> i64 {
    if initial_ticks <= 0 {
        return 0;
    }
    let delta = i128::from(equity_ticks) - i128::from(initial_ticks);
    i64::try_from((delta * i128::from(BPS_SCALE)) / i128::from(initial_ticks)).unwrap_or(0)
}

fn format_usd_ticks(ticks: i64, signed: bool) -> String {
    let neg = ticks < 0;
    let abs = ticks.unsigned_abs();
    let cents = abs.saturating_add(500_000) / 1_000_000;
    let dollars = cents / 100;
    let rem = cents % 100;
    let sign = if neg {
        "-"
    } else if signed && ticks > 0 {
        "+"
    } else {
        ""
    };
    format!("{sign}${dollars}.{rem:02}")
}

fn build_status_snapshot(
    state: &XsecFundingState,
    symbols: &[Symbol],
    tick_count: u64,
    utc_ms: u64,
) -> Result<XsecStatusSnapshot, String> {
    let equity_ticks = state.equity_ticks().map_err(|err| err.to_string())?;
    let net_pnl_ticks = equity_ticks.saturating_sub(state.initial_usdt_ticks);
    let net_return_bps = compute_return_bps(state.initial_usdt_ticks, equity_ticks);
    let risk_mode = match &state.halt_cause {
        Some(cause) => format!("Halted({cause})"),
        None => "Normal".to_owned(),
    };

    let mut positions_ticks = BTreeMap::new();
    let mut sym_statuses = BTreeMap::new();
    for sym in symbols {
        let key = sym.as_str().to_owned();
        let pos = state.positions_ticks.get(&key).copied().unwrap_or(0);
        positions_ticks.insert(key.clone(), pos);

        let trailing = state.trailing_funding_ticks.get(&key).copied().unwrap_or(0);
        let target_w = state.target_weights_bps.get(&key).copied().unwrap_or(0);
        let mark_px = state.last_quotes.get(&key).map(|q| q.mark_ticks);
        sym_statuses.insert(
            key,
            XsecSymbolStatusJson {
                trailing_72h_funding_ticks: trailing,
                target_weight_bps: target_w,
                position_ticks: pos,
                mark_price_ticks: mark_px,
            },
        );
    }

    Ok(XsecStatusSnapshot {
        strategy: "xsec_funding".to_owned(),
        strategy_provenance: STRATEGY_PROVENANCE_UNVERIFIED.to_owned(),
        tick_count,
        utc_ms,
        risk_halted: state.risk_halted,
        halt_cause: state.halt_cause.clone(),
        risk_mode,
        halt_epoch: state.halt_epoch,
        initial_usdt_ticks: state.initial_usdt_ticks,
        equity_ticks,
        cash_ticks: state.cash_ticks,
        peak_equity_ticks: state.peak_equity_ticks,
        net_pnl_ticks,
        net_return_bps,
        bars_evaluated: state.bars_evaluated,
        trades_executed: state.trades_executed,
        total_fees_ticks: state.total_fees_ticks,
        total_slippage_ticks: state.total_slippage_ticks,
        total_funding_ticks: state.total_funding_ticks,
        last_rebalance_us: state.last_rebalance_us,
        positions_ticks,
        symbols: sym_statuses,
    })
}

fn format_status_line(status: &XsecStatusSnapshot) -> String {
    let open_positions = status
        .positions_ticks
        .values()
        .filter(|&&qty| qty != 0)
        .count();
    format!(
        "tick={} prov={} mode={} eq={} cash={} pnl={} ({:+}bp) trades={} open={} fees={} fund={}",
        status.tick_count,
        status.strategy_provenance,
        status.risk_mode,
        format_usd_ticks(status.equity_ticks, false),
        format_usd_ticks(status.cash_ticks, false),
        format_usd_ticks(status.net_pnl_ticks, true),
        status.net_return_bps,
        status.trades_executed,
        open_positions,
        format_usd_ticks(status.total_fees_ticks, false),
        format_usd_ticks(status.total_funding_ticks, true),
    )
}

fn run(cli: CliConfig) -> Result<(), String> {
    let symbol_set: BTreeSet<Symbol> = cli.strategy.symbols.iter().cloned().collect();
    let client = Client::builder()
        .timeout(Duration::from_secs(HTTP_TIMEOUT_SECS))
        .user_agent("parangsae-xsec-funding-paper-live/0.1")
        .build()
        .map_err(|err| format!("http client: {err}"))?;

    let initial_server_ms = preflight_check(&client, &cli.fapi_base_url, cli.max_clock_skew_ms)?;
    let initial_now_us = ms_to_us_i64(initial_server_ms)?;

    let mut session = XsecFundingSession::open_or_recover(
        &cli.state_dir,
        cli.strategy.clone(),
        default_telemetry_wal_config(),
        initial_now_us,
    )
    .map_err(|err| format!("open_or_recover {}: {err}", cli.state_dir.display()))?;

    let status_path = cli.state_dir.join("latest-status.json");
    let heartbeat_path = cli.state_dir.join("heartbeat.epoch");

    println!(
        "xsec_funding_paper_live started: prov={} symbols={} initial_usdt={} top_k={} leg_weight_bps={} reb={}h win={}h dd={}bp poll={}s hb_timeout={}s state_dir={}",
        STRATEGY_PROVENANCE_UNVERIFIED,
        cli.strategy
            .symbols
            .iter()
            .map(Symbol::as_str)
            .collect::<Vec<_>>()
            .join(","),
        cli.strategy.initial_usdt_ticks / USDT_SCALE_I64,
        cli.strategy.top_k,
        cli.strategy.leg_weight_bps,
        cli.strategy.rebalance_hours,
        cli.strategy.funding_window_hours,
        cli.strategy.max_drawdown_bps,
        cli.poll_interval_sec,
        cli.heartbeat_timeout_sec,
        cli.state_dir.display()
    );

    let start = Instant::now();
    let mut last_healthy_feed = Instant::now();
    let mut consecutive_feed_errors: u64 = 0;
    let mut last_print_sec: u64 = 0;
    let mut next_funding_ms: BTreeMap<Symbol, u64> = BTreeMap::new();
    let mut tick: u64 = 0;

    loop {
        tick = tick.saturating_add(1);
        let utc_ms = now_utc_ms()?;

        match poll_market(
            &client,
            &cli.fapi_base_url,
            &cli.strategy.symbols,
            &symbol_set,
            tick,
            &next_funding_ms,
        ) {
            Ok(poll) => {
                consecutive_feed_errors = 0;
                last_healthy_feed = Instant::now();
                next_funding_ms = poll.next_funding_ms;

                let tick_us = ms_to_us_i64(poll.server_ms)?;
                let outcome = session
                    .on_tick(tick_us, &poll.quotes, &poll.funding_by_symbol)
                    .map_err(|err| format!("on_tick: {err}"))?;

                if outcome.rebalanced || !outcome.settled_funding.is_empty() {
                    println!(
                        "[EVENT tick={tick} reb={} trades={} fund_pnl={} eq={} halted={}]",
                        outcome.rebalanced,
                        outcome.executed_trades.len(),
                        format_usd_ticks(outcome.funding_pnl_ticks, true),
                        format_usd_ticks(outcome.equity_ticks, false),
                        outcome.risk_halted
                    );
                }

                let status =
                    build_status_snapshot(session.state(), &cli.strategy.symbols, tick, utc_ms)?;
                let status_json = serde_json::to_string(&status)
                    .map_err(|err| format!("serialize status json: {err}"))?;
                write_atomic(&status_path, &format!("{status_json}\n"))?;
                write_atomic(&heartbeat_path, &format!("{}\n", utc_ms / 1_000))?;

                let elapsed_sec = start.elapsed().as_secs();
                if tick == 1
                    || outcome.rebalanced
                    || !outcome.settled_funding.is_empty()
                    || elapsed_sec.saturating_sub(last_print_sec) >= 60
                    || cli.max_ticks.is_some_and(|max| tick >= max)
                {
                    println!("{}", format_status_line(&status));
                    last_print_sec = elapsed_sec;
                }
            }
            Err(err) => {
                consecutive_feed_errors = consecutive_feed_errors.saturating_add(1);
                eprintln!(
                    "[WARN tick={tick} utc_ms={utc_ms} consecutive_errors={consecutive_feed_errors}] feed error: {err}"
                );
                let stale_secs = last_healthy_feed.elapsed().as_secs();
                if stale_secs >= cli.heartbeat_timeout_sec && !session.state().risk_halted {
                    let ts_us = ms_to_us_i64(utc_ms)?;
                    let epoch = session
                        .latch_risk_halt("StaleMarketData", ts_us)
                        .map_err(|e| format!("latch watchdog halt: {e}"))?;
                    eprintln!(
                        "[CRITICAL utc_ms={utc_ms}] WATCHDOG HALT LATCHED (StaleMarketData: feed stale {stale_secs}s >= {}s, epoch={epoch})",
                        cli.heartbeat_timeout_sec
                    );
                }

                let status =
                    build_status_snapshot(session.state(), &cli.strategy.symbols, tick, utc_ms)?;
                let status_json = serde_json::to_string(&status)
                    .map_err(|e| format!("serialize status json: {e}"))?;
                write_atomic(&status_path, &format!("{status_json}\n"))?;
            }
        }

        if let Some(max) = cli.max_ticks {
            if tick >= max {
                let (wal_stats, tele_stats) = session
                    .shutdown()
                    .map_err(|err| format!("shutdown xsec_funding session: {err}"))?;
                println!(
                    "xsec_funding_paper_live completed {tick} ticks cleanly (wal_written={} tele_written={} tele_rotations={}).",
                    wal_stats.written, tele_stats.written, tele_stats.rotations
                );
                break;
            }
        }

        thread::sleep(Duration::from_secs(cli.poll_interval_sec));
    }

    Ok(())
}

fn main() -> ExitCode {
    let args: Vec<OsString> = std::env::args_os().skip(1).collect();
    if args.len() == 1 && (args[0] == "--help" || args[0] == "-h") {
        println!("{USAGE}");
        return ExitCode::SUCCESS;
    }
    let cli = match parse_args(args.into_iter()) {
        Ok(cfg) => cfg,
        Err(err) => {
            eprintln!("{err}\n{USAGE}");
            return ExitCode::FAILURE;
        }
    };
    match run(cli) {
        Ok(()) => ExitCode::SUCCESS,
        Err(err) => {
            eprintln!("xsec_funding_paper_live failed: {err}");
            ExitCode::FAILURE
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn argv(items: &[&str]) -> impl Iterator<Item = OsString> {
        items
            .iter()
            .map(OsString::from)
            .collect::<Vec<_>>()
            .into_iter()
    }

    #[test]
    fn cli_fails_closed_without_allow_unverified_or_state_dir() {
        assert!(parse_args(argv(&[])).is_err());
        assert!(parse_args(argv(&["--state-dir", "/tmp/xsec-test"])).is_err());
        assert!(parse_args(argv(&["--allow-unverified"])).is_err());
        assert!(parse_args(argv(&[
            "--allow-unverified",
            "--state-dir",
            "/tmp/xsec-test",
            "--symbols",
            "BTCUSDT,ETHUSDT",
            "--top-k",
            "2",
        ]))
        .is_err());
        assert!(parse_args(argv(&[
            "--allow-unverified",
            "--state-dir",
            "/tmp/xsec-test",
            "--loopback-fapi-url",
            "https://evil.example.com",
        ]))
        .is_err());

        let parsed = parse_args(argv(&[
            "--allow-unverified",
            "--state-dir",
            "/tmp/xsec-test-ok",
        ]))
        .unwrap();
        assert_eq!(parsed.strategy.symbols.len(), 8);
        assert_eq!(parsed.strategy.initial_usdt_ticks, 20_000 * USDT_SCALE_I64);
        assert_eq!(parsed.strategy.top_k, 2);
        assert_eq!(parsed.strategy.leg_weight_bps, 1_250);
        assert_eq!(parsed.strategy.rebalance_hours, 72);
        assert_eq!(parsed.strategy.max_drawdown_bps, 1_000);
        assert_eq!(parsed.poll_interval_sec, 15);
        assert_eq!(parsed.heartbeat_timeout_sec, 60);
        assert_eq!(parsed.max_clock_skew_ms, 2_000);
        assert_eq!(parsed.fapi_base_url, DEFAULT_FAPI_BASE);
    }
}
