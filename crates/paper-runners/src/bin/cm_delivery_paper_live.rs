//! Live public-market, zero-live-order paper trading runner for H04 COIN-M
//! quarterly delivery contango carry.
//!
//! Polls Binance COIN-M and Spot public REST endpoints ONLY (`GET /dapi/v1/time`,
//! `/dapi/v1/exchangeInfo`, `/dapi/v1/ticker/bookTicker`, `/api/v3/time`,
//! `/api/v3/ticker/bookTicker`), feeds quotes into `CmDeliverySession`, persists
//! crash-recoverable `state.snapshot.json` + compact event-only `decisions.wal` +
//! bounded rotating `telemetry.jsonl`, and emits atomic `latest-status.json` and
//! `heartbeat.epoch` files.
//!
//! Zero API keys. Zero signed endpoints. Zero order submission routes.
//! Pure `i128` fixed-point arithmetic (`10^8` ticks); zero floating-point math.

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

use parangsae_backtest::cm_delivery::{
    parse_dapi_book_tickers, parse_dapi_exchange_info, spot_symbol_for_pair, CmDeliveryConfig,
    CmDeliverySession, CmPairEvaluation, CmStepOutcome, DeliveryBookQuote, DeliveryContract,
    SpotBookQuote, USDT_SCALE_I64,
};
use parangsae_backtest::pm_carry::{parse_book_tickers, parse_server_time_ms};
use parangsae_backtest::tradfi200::check_not_holdout_path;
use parangsae_core::{Symbol, BPS_SCALE};
use reqwest::blocking::Client;
use serde::{Deserialize, Serialize};

const DEFAULT_DAPI_BASE: &str = "https://dapi.binance.com";
const DEFAULT_SPOT_BASE: &str = "https://api.binance.com";
const HTTP_TIMEOUT_SECS: u64 = 10;
const STRATEGY_NAME: &str = "cm_delivery";
const STRATEGY_PROVENANCE_UNVERIFIED: &str = "UNVERIFIED_MANUAL";

const USAGE: &str = "cm_delivery_paper_live --allow-unverified --state-dir <DIR> \
[--pairs BTCUSD,ETHUSD] [--initial-usdt 20000] [--min-annual-contango-bps 800] \
[--min-dte-days 7] [--roll-dte-days 1] [--entry-cost-tenths-bps 113] \
[--exit-cost-tenths-bps 113] [--max-drawdown-bps 600] [--poll-interval-sec 15] \
[--heartbeat-timeout-sec 60] [--max-clock-skew-ms 2000] [--max-ticks <N>]";

#[derive(Clone, Debug, PartialEq, Eq)]
struct CliConfig {
    delivery: CmDeliveryConfig,
    state_dir: PathBuf,
    poll_interval_sec: u64,
    heartbeat_timeout_sec: u64,
    max_clock_skew_ms: u64,
    max_ticks: Option<u64>,
    dapi_base_url: String,
    spot_base_url: String,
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

fn parse_loopback_url(raw: &str, flag: &str) -> Result<String, String> {
    if !raw.starts_with("http://127.0.0.1:") {
        return Err(format!(
            "{flag} must start with http://127.0.0.1: (loopback tests only)"
        ));
    }
    Ok(raw.trim_end_matches('/').to_owned())
}

fn parse_args(args: impl Iterator<Item = OsString>) -> Result<CliConfig, String> {
    let mut pairs_raw: Option<String> = None;
    let mut initial_usdt_raw: Option<u64> = None;
    let mut min_annual_contango_bps: Option<i64> = None;
    let mut min_dte_days: Option<u32> = None;
    let mut roll_dte_days: Option<u32> = None;
    let mut entry_cost_tenths_bps: Option<i64> = None;
    let mut exit_cost_tenths_bps: Option<i64> = None;
    let mut max_drawdown_bps: Option<u32> = None;
    let mut state_dir: Option<PathBuf> = None;
    let mut poll_interval_sec: Option<u64> = None;
    let mut heartbeat_timeout_sec: Option<u64> = None;
    let mut max_clock_skew_ms: Option<u64> = None;
    let mut max_ticks: Option<u64> = None;
    let mut loopback_dapi_url: Option<String> = None;
    let mut loopback_spot_url: Option<String> = None;
    let mut allow_unverified = false;

    let mut iter = args;
    while let Some(arg) = iter.next() {
        let arg = arg.into_string().map_err(|_| "non-UTF-8 argument")?;
        let (flag, inline) = common::split_long_flag(&arg);
        match flag {
            "--pairs" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                common::set_once(&mut pairs_raw, flag, value)?;
            }
            "--initial-usdt" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                let parsed = parse_u64_flag(&value, flag)?;
                common::set_once(&mut initial_usdt_raw, flag, parsed)?;
            }
            "--min-annual-contango-bps" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                let parsed = parse_i64_flag(&value, flag)?;
                common::set_once(&mut min_annual_contango_bps, flag, parsed)?;
            }
            "--min-dte-days" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                let parsed = u32::try_from(parse_u64_flag(&value, flag)?)
                    .map_err(|_| "--min-dte-days out of range".to_owned())?;
                common::set_once(&mut min_dte_days, flag, parsed)?;
            }
            "--roll-dte-days" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                let parsed = u32::try_from(parse_u64_flag(&value, flag)?)
                    .map_err(|_| "--roll-dte-days out of range".to_owned())?;
                common::set_once(&mut roll_dte_days, flag, parsed)?;
            }
            "--entry-cost-tenths-bps" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                let parsed = parse_i64_flag(&value, flag)?;
                common::set_once(&mut entry_cost_tenths_bps, flag, parsed)?;
            }
            "--exit-cost-tenths-bps" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                let parsed = parse_i64_flag(&value, flag)?;
                common::set_once(&mut exit_cost_tenths_bps, flag, parsed)?;
            }
            "--max-drawdown-bps" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                let parsed = u32::try_from(parse_u64_flag(&value, flag)?)
                    .map_err(|_| "--max-drawdown-bps out of range".to_owned())?;
                common::set_once(&mut max_drawdown_bps, flag, parsed)?;
            }
            "--state-dir" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                if value.trim().is_empty() {
                    return Err("--state-dir must not be empty".to_owned());
                }
                common::set_once(&mut state_dir, flag, PathBuf::from(value))?;
            }
            "--poll-interval-sec" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                let parsed = parse_u64_flag(&value, flag)?;
                common::set_once(&mut poll_interval_sec, flag, parsed)?;
            }
            "--heartbeat-timeout-sec" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                let parsed = parse_u64_flag(&value, flag)?;
                common::set_once(&mut heartbeat_timeout_sec, flag, parsed)?;
            }
            "--max-clock-skew-ms" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                let parsed = parse_u64_flag(&value, flag)?;
                common::set_once(&mut max_clock_skew_ms, flag, parsed)?;
            }
            "--max-ticks" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                let parsed = parse_u64_flag(&value, flag)?;
                if parsed == 0 {
                    return Err("--max-ticks must be >= 1".to_owned());
                }
                common::set_once(&mut max_ticks, flag, parsed)?;
            }
            "--allow-unverified" => set_flag_once(&mut allow_unverified, flag, inline)?,
            "--loopback-dapi-url" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                common::set_once(
                    &mut loopback_dapi_url,
                    flag,
                    parse_loopback_url(&value, flag)?,
                )?;
            }
            "--loopback-spot-url" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                common::set_once(
                    &mut loopback_spot_url,
                    flag,
                    parse_loopback_url(&value, flag)?,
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

    let pairs_csv = pairs_raw.unwrap_or_else(|| "BTCUSD,ETHUSD".to_owned());
    let mut pairs = Vec::new();
    let mut seen = BTreeSet::new();
    for part in pairs_csv.split(',') {
        let trimmed = part.trim();
        if trimmed.is_empty() {
            continue;
        }
        let _ = spot_symbol_for_pair(trimmed)?;
        if !seen.insert(trimmed.to_owned()) {
            return Err(format!("duplicate pair in --pairs: {trimmed}"));
        }
        pairs.push(trimmed.to_owned());
    }
    if pairs.is_empty() {
        return Err("--pairs must contain at least one COIN-M pair".to_owned());
    }

    let initial_usdt_whole = initial_usdt_raw.unwrap_or(20_000);
    if initial_usdt_whole == 0 {
        return Err("--initial-usdt must be >= 1".to_owned());
    }
    let initial_usdt_ticks = i64::try_from(initial_usdt_whole)
        .ok()
        .and_then(|v| v.checked_mul(USDT_SCALE_I64))
        .ok_or_else(|| "--initial-usdt overflows fixed-point ticks".to_owned())?;

    let delivery = CmDeliveryConfig {
        pairs,
        initial_usdt_ticks,
        min_annual_contango_bps: min_annual_contango_bps.unwrap_or(800),
        min_dte_days: min_dte_days.unwrap_or(7),
        roll_dte_days: roll_dte_days.unwrap_or(1),
        entry_cost_tenths_bps: entry_cost_tenths_bps.unwrap_or(113),
        exit_cost_tenths_bps: exit_cost_tenths_bps.unwrap_or(113),
        max_drawdown_bps: max_drawdown_bps.unwrap_or(600),
    };
    delivery.validate()?;

    let poll_interval_sec = poll_interval_sec.unwrap_or(15);
    let heartbeat_timeout_sec = heartbeat_timeout_sec.unwrap_or(60);
    let max_clock_skew_ms = max_clock_skew_ms.unwrap_or(2_000);

    if poll_interval_sec == 0 {
        return Err("--poll-interval-sec must be >= 1".to_owned());
    }
    if heartbeat_timeout_sec == 0 {
        return Err("--heartbeat-timeout-sec must be >= 1".to_owned());
    }

    Ok(CliConfig {
        delivery,
        state_dir,
        poll_interval_sec,
        heartbeat_timeout_sec,
        max_clock_skew_ms,
        max_ticks,
        dapi_base_url: loopback_dapi_url.unwrap_or_else(|| DEFAULT_DAPI_BASE.to_owned()),
        spot_base_url: loopback_spot_url.unwrap_or_else(|| DEFAULT_SPOT_BASE.to_owned()),
    })
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
struct CmPairStatusJson {
    contract: Option<String>,
    dte_days: Option<i64>,
    basis_bps: Option<i64>,
    annualized_contango_bps: Option<i64>,
    block_reason: Option<String>,
    coin_qty_ticks: i64,
    mtm_usd_ticks: i64,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
struct CmStatusSnapshot {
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
    positions_ticks: BTreeMap<String, i64>,
    symbols: BTreeMap<String, CmPairStatusJson>,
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

fn format_status_line(status: &CmStatusSnapshot) -> String {
    let open_slots = status
        .positions_ticks
        .values()
        .filter(|&&qty| qty != 0)
        .count();
    format!(
        "tick={} prov={} mode={} eq={} cash={} pnl={} ({:+}bp) bars={} trades={} open={} fees={}",
        status.tick_count,
        status.strategy_provenance,
        status.risk_mode,
        format_usd_ticks(status.equity_ticks, false),
        format_usd_ticks(status.cash_ticks, false),
        format_usd_ticks(status.net_pnl_ticks, true),
        status.net_return_bps,
        status.bars_evaluated,
        status.trades_executed,
        open_slots,
        format_usd_ticks(status.total_fees_ticks, false),
    )
}

fn build_status_snapshot(
    session: &CmDeliverySession,
    last_evals: &BTreeMap<String, CmPairEvaluation>,
    equity_ticks: i64,
    tick_count: u64,
    utc_ms: u64,
) -> CmStatusSnapshot {
    let initial_usdt_ticks = session.config().initial_usdt_ticks;
    let cash_ticks = session.cash_ticks();
    let net_pnl_ticks = equity_ticks.saturating_sub(initial_usdt_ticks);
    let net_return_bps = compute_return_bps(initial_usdt_ticks, equity_ticks);
    let risk_halted = session.risk_halted();
    let halt_cause = session.halt_cause().map(str::to_owned);
    let risk_mode = match &halt_cause {
        Some(cause) => format!("Halted({cause})"),
        None => "Normal".to_owned(),
    };

    let mut positions_ticks = BTreeMap::new();
    let mut symbols = BTreeMap::new();
    for pair in &session.config().pairs {
        let pos_qty = session
            .positions()
            .get(pair)
            .map_or(0, |p| p.coin_qty_ticks);
        positions_ticks.insert(pair.clone(), pos_qty);

        let pair_json = match last_evals.get(pair) {
            Some(eval) => CmPairStatusJson {
                contract: eval.contract.clone(),
                dte_days: eval.dte_days,
                basis_bps: eval.basis_bps,
                annualized_contango_bps: eval.annualized_contango_bps,
                block_reason: if risk_halted && pos_qty == 0 {
                    Some("RiskHalted".to_owned())
                } else {
                    eval.block_reason.clone()
                },
                coin_qty_ticks: pos_qty,
                mtm_usd_ticks: eval.mtm_usd_ticks,
            },
            None => {
                let open_pos = session.positions().get(pair);
                CmPairStatusJson {
                    contract: open_pos.map(|p| p.contract_symbol.clone()),
                    dte_days: None,
                    basis_bps: None,
                    annualized_contango_bps: None,
                    block_reason: if risk_halted {
                        Some("RiskHalted".to_owned())
                    } else {
                        Some("Warmup".to_owned())
                    },
                    coin_qty_ticks: pos_qty,
                    mtm_usd_ticks: 0,
                }
            }
        };
        symbols.insert(pair.clone(), pair_json);
    }

    CmStatusSnapshot {
        strategy: STRATEGY_NAME.to_owned(),
        strategy_provenance: STRATEGY_PROVENANCE_UNVERIFIED.to_owned(),
        tick_count,
        utc_ms,
        risk_halted,
        halt_cause,
        risk_mode,
        halt_epoch: session.halt_epoch(),
        initial_usdt_ticks,
        equity_ticks,
        cash_ticks,
        peak_equity_ticks: session.peak_equity_ticks(),
        net_pnl_ticks,
        net_return_bps,
        bars_evaluated: session.bars_evaluated(),
        trades_executed: session.trades_executed(),
        total_fees_ticks: session.total_fees_ticks(),
        positions_ticks,
        symbols,
    }
}

fn now_utc_ms() -> Result<u64, String> {
    let dur = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_err(|err| format!("system clock before unix epoch: {err}"))?;
    u64::try_from(dur.as_millis()).map_err(|_| "system clock millis overflow".to_owned())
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

fn preflight_check(
    client: &Client,
    dapi_base: &str,
    spot_base: &str,
    max_clock_skew_ms: u64,
) -> Result<u64, String> {
    let mut dapi_ms = 0u64;
    for (idx, url) in [
        format!("{dapi_base}/dapi/v1/time"),
        format!("{spot_base}/api/v3/time"),
    ]
    .into_iter()
    .enumerate()
    {
        let body = get_public_text(client, &url)?;
        let server_ms = parse_server_time_ms(&body)?;
        let local_ms = now_utc_ms()?;
        let skew = local_ms.abs_diff(server_ms);
        if skew > max_clock_skew_ms {
            return Err(format!(
                "clock skew {skew} ms on {url} exceeds {max_clock_skew_ms} ms budget"
            ));
        }
        if idx == 0 {
            dapi_ms = server_ms;
        }
    }
    Ok(dapi_ms)
}

struct PollPayload {
    server_ms: i64,
    contracts: Vec<DeliveryContract>,
    dapi_quotes: BTreeMap<String, DeliveryBookQuote>,
    spot_quotes: BTreeMap<String, SpotBookQuote>,
}

fn fetch_poll_payload(
    client: &Client,
    dapi_base: &str,
    spot_base: &str,
    pairs: &[String],
    spot_symbols: &BTreeSet<Symbol>,
) -> Result<PollPayload, String> {
    let time_body = get_public_text(client, &format!("{dapi_base}/dapi/v1/time"))?;
    let server_ms_u64 = parse_server_time_ms(&time_body)?;
    let server_ms = i64::try_from(server_ms_u64).map_err(|_| "serverTime overflow".to_owned())?;

    let exch_body = get_public_text(client, &format!("{dapi_base}/dapi/v1/exchangeInfo"))?;
    let all_contracts = parse_dapi_exchange_info(&exch_body)?;
    let pair_set: BTreeSet<&str> = pairs.iter().map(String::as_str).collect();
    let contracts: Vec<DeliveryContract> = all_contracts
        .into_iter()
        .filter(|c| pair_set.contains(c.pair.as_str()))
        .collect();

    let contract_symbols: BTreeSet<String> = contracts.iter().map(|c| c.symbol.clone()).collect();
    let dapi_book_body =
        get_public_text(client, &format!("{dapi_base}/dapi/v1/ticker/bookTicker"))?;
    let dapi_quotes = parse_dapi_book_tickers(&dapi_book_body, Some(&contract_symbols))?;

    let spot_book_body = get_public_text(client, &format!("{spot_base}/api/v3/ticker/bookTicker"))?;
    let parsed_spot = parse_book_tickers(&spot_book_body, spot_symbols)?;
    let mut spot_quotes = BTreeMap::new();
    for (sym, pair_px) in parsed_spot {
        spot_quotes.insert(sym.as_str().to_owned(), SpotBookQuote::from(pair_px));
    }

    Ok(PollPayload {
        server_ms,
        contracts,
        dapi_quotes,
        spot_quotes,
    })
}

fn run(cli: CliConfig) -> Result<(), String> {
    let mut spot_symbols = BTreeSet::new();
    for pair in &cli.delivery.pairs {
        let spot_name = spot_symbol_for_pair(pair)?;
        let sym = Symbol::new(&spot_name)
            .map_err(|err| format!("invalid spot symbol {spot_name}: {err}"))?;
        spot_symbols.insert(sym);
    }

    let mut session = CmDeliverySession::open_or_recover(&cli.state_dir, cli.delivery.clone())
        .map_err(|err| format!("open_or_recover {}: {err}", cli.state_dir.display()))?;

    let status_path = cli.state_dir.join("latest-status.json");
    let heartbeat_path = cli.state_dir.join("heartbeat.epoch");

    if session.bars_evaluated() > 0 || !session.positions().is_empty() {
        println!(
            "cm_delivery_paper_live recovered state: bars_evaluated={} trades_executed={} cash_ticks={} open_slots={} risk_halted={}",
            session.bars_evaluated(),
            session.trades_executed(),
            session.cash_ticks(),
            session.positions().len(),
            session.risk_halted()
        );
    }

    let client = Client::builder()
        .timeout(Duration::from_secs(HTTP_TIMEOUT_SECS))
        .user_agent("parangsae-cm-delivery-paper-live/0.1")
        .build()
        .map_err(|err| format!("http client: {err}"))?;

    let _initial_server_ms = preflight_check(
        &client,
        &cli.dapi_base_url,
        &cli.spot_base_url,
        cli.max_clock_skew_ms,
    )?;

    println!(
        "cm_delivery_paper_live started: prov={} pairs={} initial_usdt={} min_ann_bps={} min_dte={}d roll_dte={}d max_dd_bps={} poll={}s hb_timeout={}s state_dir={}",
        STRATEGY_PROVENANCE_UNVERIFIED,
        cli.delivery.pairs.join(","),
        cli.delivery.initial_usdt_ticks / USDT_SCALE_I64,
        cli.delivery.min_annual_contango_bps,
        cli.delivery.min_dte_days,
        cli.delivery.roll_dte_days,
        cli.delivery.max_drawdown_bps,
        cli.poll_interval_sec,
        cli.heartbeat_timeout_sec,
        cli.state_dir.display()
    );

    let start = Instant::now();
    let mut last_healthy_feed = Instant::now();
    let mut consecutive_feed_errors: u64 = 0;
    let mut last_print_sec: u64 = 0;
    let mut tick: u64 = 0;
    let mut last_evals: BTreeMap<String, CmPairEvaluation> = BTreeMap::new();
    let mut last_dapi_quotes: BTreeMap<String, DeliveryBookQuote> = BTreeMap::new();
    let mut last_spot_quotes: BTreeMap<String, SpotBookQuote> = BTreeMap::new();

    loop {
        tick = tick.saturating_add(1);
        let utc_ms = now_utc_ms()?;

        match fetch_poll_payload(
            &client,
            &cli.dapi_base_url,
            &cli.spot_base_url,
            &cli.delivery.pairs,
            &spot_symbols,
        ) {
            Ok(payload) => {
                consecutive_feed_errors = 0;
                last_healthy_feed = Instant::now();

                let outcome: CmStepOutcome = session.step(
                    payload.server_ms,
                    &payload.contracts,
                    &payload.dapi_quotes,
                    &payload.spot_quotes,
                )?;
                last_evals = outcome.pairs;
                last_dapi_quotes = payload.dapi_quotes;
                last_spot_quotes = payload.spot_quotes;

                let status = build_status_snapshot(
                    &session,
                    &last_evals,
                    outcome.equity_ticks,
                    tick,
                    utc_ms,
                );
                let status_json = serde_json::to_string(&status)
                    .map_err(|err| format!("serialize status json: {err}"))?;
                write_atomic(&status_path, &format!("{status_json}\n"))?;
                write_atomic(&heartbeat_path, &format!("{}\n", utc_ms / 1_000))?;

                let elapsed_sec = start.elapsed().as_secs();
                if tick == 1
                    || outcome.events_emitted > 0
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
                if stale_secs >= cli.heartbeat_timeout_sec && !session.risk_halted() {
                    let ts_ms = i64::try_from(utc_ms).unwrap_or(i64::MAX);
                    let epoch = session.latch_risk_halt(ts_ms, "StaleMarketData")?;
                    eprintln!(
                        "[CRITICAL utc_ms={utc_ms}] WATCHDOG HALT LATCHED (StaleMarketData: feed stale {stale_secs}s >= {}s, epoch={epoch})",
                        cli.heartbeat_timeout_sec
                    );
                }

                let equity_ticks = session
                    .current_equity_ticks(&last_dapi_quotes, &last_spot_quotes)
                    .unwrap_or_else(|_| session.cash_ticks());
                let status =
                    build_status_snapshot(&session, &last_evals, equity_ticks, tick, utc_ms);
                let status_json = serde_json::to_string(&status)
                    .map_err(|e| format!("serialize status json: {e}"))?;
                write_atomic(&status_path, &format!("{status_json}\n"))?;
            }
        }

        if let Some(max) = cli.max_ticks {
            if tick >= max {
                let (wal_stats, tele_stats) = session.shutdown()?;
                println!(
                    "cm_delivery_paper_live completed {tick} ticks cleanly (wal_written={} tele_written={} tele_rotations={}).",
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
            eprintln!("cm_delivery_paper_live failed: {err}");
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
    fn cli_rejects_missing_allow_unverified_and_parses_explicit_flags() {
        assert!(parse_args(argv(&[])).is_err());
        assert!(parse_args(argv(&["--state-dir", "/tmp/cm-test"])).is_err());
        assert!(parse_args(argv(&["--allow-unverified"])).is_err());
        assert!(parse_args(argv(&[
            "--allow-unverified",
            "--state-dir",
            "/tmp/cm-test",
            "--pairs",
            "BTCUSDT",
        ]))
        .is_err());
        assert!(parse_args(argv(&[
            "--allow-unverified",
            "--state-dir",
            "/tmp/cm-test",
            "--loopback-dapi-url",
            "https://evil.example.com",
        ]))
        .is_err());

        let parsed = parse_args(argv(&[
            "--pairs",
            "BTCUSD,ETHUSD",
            "--initial-usdt",
            "20000",
            "--min-annual-contango-bps",
            "800",
            "--min-dte-days",
            "7",
            "--roll-dte-days",
            "1",
            "--max-drawdown-bps",
            "600",
            "--poll-interval-sec",
            "15",
            "--heartbeat-timeout-sec",
            "60",
            "--max-clock-skew-ms",
            "2000",
            "--allow-unverified",
            "--state-dir",
            "/tmp/cm-test-ok",
            "--max-ticks",
            "3",
        ]))
        .unwrap();
        assert_eq!(parsed.delivery.pairs, vec!["BTCUSD", "ETHUSD"]);
        assert_eq!(parsed.delivery.initial_usdt_ticks, 20_000 * USDT_SCALE_I64);
        assert_eq!(parsed.delivery.min_annual_contango_bps, 800);
        assert_eq!(parsed.delivery.min_dte_days, 7);
        assert_eq!(parsed.delivery.roll_dte_days, 1);
        assert_eq!(parsed.delivery.entry_cost_tenths_bps, 113);
        assert_eq!(parsed.delivery.exit_cost_tenths_bps, 113);
        assert_eq!(parsed.delivery.max_drawdown_bps, 600);
        assert_eq!(parsed.poll_interval_sec, 15);
        assert_eq!(parsed.heartbeat_timeout_sec, 60);
        assert_eq!(parsed.max_clock_skew_ms, 2_000);
        assert_eq!(parsed.max_ticks, Some(3));
    }
}
