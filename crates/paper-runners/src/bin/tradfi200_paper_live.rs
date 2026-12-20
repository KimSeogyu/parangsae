//! Live public-market, zero-live-order paper trading runner for the 200-signal TradFi engine.
//!
//! Polls Binance USD-M Futures public REST endpoints ONLY (`GET /fapi/v1/time`,
//! `/fapi/v1/klines`, `/fapi/v1/fundingRate`, `/fapi/v1/premiumIndex`), feeds
//! closed bars, jitter-safe funding rows, basis snapshots, and pure-integer
//! cross-asset snapshots into `TradFi200PaperSession`, persists crash-recoverable
//! `state.snapshot.json` + `decisions.wal` + bounded rotating `telemetry.jsonl`,
//! and emits atomic `latest-status.json` and `heartbeat.epoch` files compatible
//! with `parangsae-paper-live-watch.sh`.
//!
//! Zero API keys. Zero signed endpoints. Zero order submission routes.
//! Pure checked fixed-point integers (`10^8` ticks); zero floating-point arithmetic.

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
    parse_funding_history, parse_premium_index, parse_server_time_ms, LiveMarkFunding,
};
use parangsae_backtest::tradfi200::{
    check_not_holdout_path, AsyncWalConfig, OpenMarks, PortfolioStepOutcome, SymbolSpec,
    TradFi200Config, TradFi200PaperConfig, TradFi200PaperSession,
};
use parangsae_backtest::FundingStamp;
use parangsae_core::{
    AvailableTs, BarInterval, DecisionTime, EventTs, FundingCadence, MarketRegime, Notional,
    Observation, Price, Qty, ReceivedTs, ResampledBar, Symbol, Timestamps, UtcMicros, BPS_SCALE,
    SCALE,
};
use parangsae_execution::papi::parse_decimal_ticks;
use parangsae_risk::HaltCause;
use parangsae_signals::{
    basis_observation, funding_observation, AssetCluster, BasisRow, CrossAssetSnapshot, FundingRow,
    InstrumentMeta, PairId,
};
use parangsae_strategies::DecisionFlatReason;
use reqwest::blocking::Client;
use serde::{Deserialize, Serialize};

const DEFAULT_FAPI_BASE: &str = "https://fapi.binance.com";
const USDT_SCALE_I64: i64 = 100_000_000;
const DAY_US: i64 = 86_400_000_000;
const HOUR_US: i64 = 3_600_000_000;
const FUND_XSEC_LOOKBACK_US: i64 = 72 * HOUR_US;
const WARMUP_BAR_LIMIT: u32 = 180;
const LIVE_BAR_LIMIT: u32 = 5;
const WARMUP_FUNDING_LIMIT: u32 = 100;
const LIVE_FUNDING_LIMIT: u32 = 10;
const FUNDING_REFRESH_TICKS: u64 = 12;
const HTTP_TIMEOUT_SECS: u64 = 10;
const TELEMETRY_MAX_BYTES: u64 = 16 * 1024 * 1024;
const TELEMETRY_MAX_ROTATED_FILES: usize = 3;
const DISP_MIN_HISTORY: usize = 20;
const DISP_MAX_HISTORY: usize = 60;
const DISP_RATIO_MAX_BPS: u32 = 1_000_000;
const PAIR_Z_CLAMP_TICKS: i128 = 10 * SCALE;
const MIN_VOL_TICKS: i128 = 1_000; // 0.001% floor to prevent division by zero
const STRATEGY_PROVENANCE_UNVERIFIED: &str = "UNVERIFIED_MANUAL";

const USAGE: &str = "tradfi200_paper_live --symbols <CSV> --initial-usdt <N> --state-dir <DIR> \
--allow-unverified [--interval 1h|1d | --primary-interval 1h|1d] \
[--poll-interval-sec 15] [--heartbeat-timeout-sec 60] [--max-mark-age-sec 300] \
[--session-loss-bps 600] [--max-clock-skew-ms 2000] [--max-ticks <N>]";

const fn telemetry_wal_config() -> AsyncWalConfig {
    AsyncWalConfig::paper_default().with_rotation(TELEMETRY_MAX_BYTES, TELEMETRY_MAX_ROTATED_FILES)
}

#[derive(Clone, Debug, PartialEq, Eq)]
struct CliConfig {
    symbols: Vec<Symbol>,
    primary_interval: BarInterval,
    initial_usdt_ticks: i64,
    state_dir: PathBuf,
    poll_interval_sec: u64,
    heartbeat_timeout_sec: u64,
    max_mark_age_sec: u64,
    session_loss_bps: u16,
    max_clock_skew_ms: u64,
    max_ticks: Option<u64>,
    fapi_base_url: String,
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

fn parse_interval(raw: &str) -> Result<BarInterval, String> {
    match raw {
        "1h" | "H1" => Ok(BarInterval::H1),
        "1d" | "D1" => Ok(BarInterval::D1),
        other => Err(format!("unsupported interval '{other}': expected 1h or 1d")),
    }
}

fn parse_args(args: impl Iterator<Item = OsString>) -> Result<CliConfig, String> {
    let mut symbols_raw: Option<String> = None;
    let mut interval_raw: Option<BarInterval> = None;
    let mut initial_usdt_raw: Option<u64> = None;
    let mut state_dir: Option<PathBuf> = None;
    let mut poll_interval_sec: Option<u64> = None;
    let mut heartbeat_timeout_sec: Option<u64> = None;
    let mut max_mark_age_sec: Option<u64> = None;
    let mut session_loss_bps: Option<u16> = None;
    let mut max_clock_skew_ms: Option<u64> = None;
    let mut max_ticks: Option<u64> = None;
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
            "--interval" | "--primary-interval" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                let parsed = parse_interval(&value)?;
                common::set_once(&mut interval_raw, "--interval/--primary-interval", parsed)?;
            }
            "--initial-usdt" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                let parsed = parse_u64_flag(&value, flag)?;
                common::set_once(&mut initial_usdt_raw, flag, parsed)?;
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
            "--max-mark-age-sec" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                let parsed = parse_u64_flag(&value, flag)?;
                common::set_once(&mut max_mark_age_sec, flag, parsed)?;
            }
            "--session-loss-bps" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                let parsed = parse_u64_flag(&value, flag)?;
                let bps = u16::try_from(parsed)
                    .map_err(|_| "--session-loss-bps must be in 1..=10000".to_owned())?;
                common::set_once(&mut session_loss_bps, flag, bps)?;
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
            "--loopback-fapi-url" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                if !value.starts_with("http://127.0.0.1:") {
                    return Err(
                        "--loopback-fapi-url must start with http://127.0.0.1: (loopback tests only)"
                            .to_owned(),
                    );
                }
                let trimmed = value.trim_end_matches('/').to_owned();
                common::set_once(&mut loopback_fapi_url, flag, trimmed)?;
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

    let symbols_csv = symbols_raw.ok_or_else(|| "missing required --symbols".to_owned())?;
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
        // Validate symbol spec eagerly at the CLI boundary.
        let _ = build_symbol_spec(&sym)?;
        symbols.push(sym);
    }
    if symbols.is_empty() {
        return Err("--symbols must contain at least one TradFi symbol".to_owned());
    }

    let initial_usdt_whole =
        initial_usdt_raw.ok_or_else(|| "missing required --initial-usdt".to_owned())?;
    if initial_usdt_whole == 0 {
        return Err("--initial-usdt must be >= 1".to_owned());
    }
    let initial_usdt_ticks = i64::try_from(initial_usdt_whole)
        .ok()
        .and_then(|v| v.checked_mul(USDT_SCALE_I64))
        .ok_or_else(|| "--initial-usdt overflows fixed-point ticks".to_owned())?;

    let state_dir = state_dir.ok_or_else(|| "missing required --state-dir".to_owned())?;
    check_not_holdout_path(&state_dir).map_err(|err| err.to_string())?;

    let primary_interval = interval_raw.unwrap_or(BarInterval::H1);
    let poll_interval_sec = poll_interval_sec.unwrap_or(15);
    let heartbeat_timeout_sec = heartbeat_timeout_sec.unwrap_or(60);
    let max_mark_age_sec = max_mark_age_sec.unwrap_or(300);
    let session_loss_bps = session_loss_bps.unwrap_or(600);
    let max_clock_skew_ms = max_clock_skew_ms.unwrap_or(2_000);

    if poll_interval_sec == 0 {
        return Err("--poll-interval-sec must be >= 1".to_owned());
    }
    if heartbeat_timeout_sec == 0 {
        return Err("--heartbeat-timeout-sec must be >= 1".to_owned());
    }
    if max_mark_age_sec == 0 {
        return Err("--max-mark-age-sec must be >= 1".to_owned());
    }
    if session_loss_bps == 0 || session_loss_bps > BPS_SCALE {
        return Err("--session-loss-bps must be in 1..=10000".to_owned());
    }

    Ok(CliConfig {
        symbols,
        primary_interval,
        initial_usdt_ticks,
        state_dir,
        poll_interval_sec,
        heartbeat_timeout_sec,
        max_mark_age_sec,
        session_loss_bps,
        max_clock_skew_ms,
        max_ticks,
        fapi_base_url: loopback_fapi_url.unwrap_or_else(|| DEFAULT_FAPI_BASE.to_owned()),
    })
}

/// Build the validated [`SymbolSpec`] for a Binance USD-M TradFi perpetual contract.
fn build_symbol_spec(symbol: &Symbol) -> Result<SymbolSpec, String> {
    let meta = match symbol.as_str() {
        // Precious metals & industrial metals (24x5 COMEX/LBMA, 4h funding cadence)
        "XAUUSDT" => InstrumentMeta::metals_perp()
            .with_pair_leg(PairId::XagXau, -1)
            .with_pair_leg(PairId::XptXau, -1),
        "XAGUSDT" => InstrumentMeta::metals_perp().with_pair_leg(PairId::XagXau, 1),
        "XPTUSDT" => InstrumentMeta::metals_perp().with_pair_leg(PairId::XptXau, 1),
        "XPDUSDT" | "COPPERUSDT" => InstrumentMeta::metals_perp(),
        // Energy commodities (24x5 NYMEX/ICE, 4h funding cadence)
        "CLUSDT" => InstrumentMeta::energy_perp()
            .with_pair_leg(PairId::ClBz, 1)
            .with_pair_leg(PairId::NgCl, -1),
        "BZUSDT" => InstrumentMeta::energy_perp().with_pair_leg(PairId::ClBz, -1),
        "NATGASUSDT" => InstrumentMeta::energy_perp().with_pair_leg(PairId::NgCl, 1),
        // Broad index ETFs (US Equity/ETF schedule, 8h funding cadence)
        "SPYUSDT" => InstrumentMeta::broad_index(true).with_pair_leg(PairId::QqqSpy, -1),
        "QQQUSDT" => InstrumentMeta::broad_index(true).with_pair_leg(PairId::QqqSpy, 1),
        "EWYUSDT" | "EWJUSDT" | "IWMUSDT" | "DIAUSDT" | "TLTUSDT" | "XLEUSDT" => {
            InstrumentMeta::broad_index(true)
        }
        // Crypto-proxy equities (strict 25% cluster cap, 8h funding cadence)
        "COINUSDT" | "CRCLUSDT" | "HOODUSDT" | "MSTRUSDT" => InstrumentMeta::crypto_proxy_perp(),
        // Leveraged ETFs (unconditionally vetoed by SignalId(199), 8h funding cadence)
        "SOXLUSDT" | "SOXSUSDT" | "KORUUSDT" => InstrumentMeta::leveraged_etf(),
        // Single-stock US equity perpetuals (US Equity/ETF schedule, 8h funding cadence)
        "AAPLUSDT" | "AMDUSDT" | "AMZNUSDT" | "AVGOUSDT" | "GOOGLUSDT" | "INTCUSDT"
        | "METAUSDT" | "MSFTUSDT" | "MUUSDT" | "NFLXUSDT" | "NVDAUSDT" | "ORCLUSDT"
        | "PLTRUSDT" | "SNDKUSDT" | "SPCXUSDT" | "TSLAUSDT" | "XOMUSDT" => {
            InstrumentMeta::us_equity_perp()
        }
        other => {
            return Err(format!(
                "unsupported TradFi symbol '{other}': not in Binance TradFi metals/energy/ETF/equity catalog"
            ));
        }
    };
    Ok(SymbolSpec::new(symbol.clone(), meta))
}

/// Wire tuple for Binance `GET /fapi/v1/klines`.
#[derive(Deserialize)]
struct WireKlineRow(
    i64,                   // 0: openTime (ms)
    String,                // 1: open
    String,                // 2: high
    String,                // 3: low
    String,                // 4: close
    String,                // 5: volume
    i64,                   // 6: closeTime (ms)
    String,                // 7: quoteAssetVolume
    u64,                   // 8: number of trades
    serde::de::IgnoredAny, // 9: takerBuyBaseAssetVolume
    String,                // 10: takerBuyQuoteAssetVolume
    serde::de::IgnoredAny, // 11: ignore
);

/// Truncate decimal precision cleanly to at most 8 fractional digits without floats
/// so quote volumes with >8 decimal places from Binance parse losslessly.
fn parse_decimal_ticks_trunc8(raw: &str) -> Result<i64, String> {
    let normalized = match raw.split_once('.') {
        Some((int_part, frac_part)) if frac_part.len() > 8 => {
            format!("{int_part}.{}", &frac_part[..8])
        }
        _ => raw.to_owned(),
    };
    parse_decimal_ticks(&normalized).map_err(|err| format!("decimal '{raw}': {err}"))
}

fn parse_positive_price(raw: &str, field: &str) -> Result<Price, String> {
    let ticks = parse_decimal_ticks_trunc8(raw).map_err(|err| format!("{field}: {err}"))?;
    Price::from_ticks(ticks).map_err(|err| format!("{field}: {err}"))
}

fn parse_non_negative_qty(raw: &str, field: &str) -> Result<Qty, String> {
    let ticks = parse_decimal_ticks_trunc8(raw).map_err(|err| format!("{field}: {err}"))?;
    Qty::from_ticks(ticks).map_err(|err| format!("{field}: {err}"))
}

fn parse_optional_flow(
    quote_raw: &str,
    taker_quote_raw: &str,
) -> (Option<Notional>, Option<Notional>) {
    let Ok(q_ticks) = parse_decimal_ticks_trunc8(quote_raw) else {
        return (None, None);
    };
    let Ok(q_notional) = Notional::from_ticks(q_ticks) else {
        return (None, None);
    };
    let taker = parse_decimal_ticks_trunc8(taker_quote_raw)
        .ok()
        .map(|t| t.clamp(0, q_ticks))
        .and_then(|t| Notional::from_ticks(t).ok());
    (Some(q_notional), taker)
}

/// Parse Binance `GET /fapi/v1/klines` JSON into strictly closed causal `Observation<ResampledBar>`s
/// (`close_time_ms <= server_time_ms`), sorted by `open_time` ascending with duplicates removed.
fn parse_closed_klines(
    json: &str,
    interval: BarInterval,
    server_time_ms: u64,
) -> Result<Vec<Observation<ResampledBar>>, String> {
    let rows: Vec<WireKlineRow> =
        serde_json::from_str(json).map_err(|err| format!("klines json: {err}"))?;
    let server_ms_i64 =
        i64::try_from(server_time_ms).map_err(|_| "server_time_ms overflow".to_owned())?;
    let mut by_open: BTreeMap<i64, Observation<ResampledBar>> = BTreeMap::new();

    for row in rows {
        let WireKlineRow(
            open_ms,
            open_s,
            high_s,
            low_s,
            close_s,
            vol_s,
            close_ms,
            quote_s,
            count,
            _,
            taker_quote_s,
            _,
        ) = row;
        // Strictly reject unclosed forming bars so no lookahead enters CausalFeed.
        if close_ms > server_ms_i64 {
            continue;
        }
        let open_us = open_ms
            .checked_mul(1_000)
            .ok_or_else(|| "kline openTime overflow".to_owned())?;
        let open = parse_positive_price(&open_s, "open")?;
        let high = parse_positive_price(&high_s, "high")?;
        let low = parse_positive_price(&low_s, "low")?;
        let close = parse_positive_price(&close_s, "close")?;
        let volume = parse_non_negative_qty(&vol_s, "volume")?;
        let (quote_volume, taker_buy_quote_volume) = parse_optional_flow(&quote_s, &taker_quote_s);

        let bar = ResampledBar::new_with_flow(
            UtcMicros::from_micros(open_us),
            interval,
            open,
            high,
            low,
            close,
            volume,
            count,
            quote_volume,
            taker_buy_quote_volume,
        )
        .map_err(|err| format!("invalid {interval} kline at open_ms={open_ms}: {err}"))?;

        let close_ts = bar.close_time();
        let obs = Observation::new(
            Timestamps {
                event_ts: EventTs::from_micros(close_ts),
                available_ts: AvailableTs::from_micros(close_ts),
                received_ts: ReceivedTs::from_micros(close_ts),
            },
            bar,
        );
        by_open.insert(open_us, obs);
    }

    Ok(by_open.into_values().collect())
}

/// Convert jitter-safe [`FundingStamp`]s from [`parse_funding_history`] into causal
/// `Observation<FundingRow>`s, honoring `default_cadence` for the oldest row or weekend gaps
/// while preserving `1h` special-dividend settlements (`[+500ms..=+2500ms]` & negative rate).
fn funding_stamps_to_observations(
    stamps: &[FundingStamp],
    default_cadence: FundingCadence,
    server_time_ms: u64,
) -> Result<Vec<Observation<FundingRow>>, String> {
    let server_us = i64::try_from(server_time_ms)
        .ok()
        .and_then(|ms| ms.checked_mul(1_000))
        .ok_or_else(|| "server_time_ms overflow".to_owned())?;
    let mut out = Vec::with_capacity(stamps.len());
    for (idx, stamp) in stamps.iter().enumerate() {
        if stamp.available.micros() > server_us {
            continue;
        }
        let interval_hours: u8 = if stamp.interval_hours == 1 {
            1
        } else if idx == 0 {
            default_cadence.hours()
        } else if stamp.interval_hours == 4 || stamp.interval_hours == 8 {
            u8::try_from(stamp.interval_hours).unwrap_or(default_cadence.hours())
        } else {
            default_cadence.hours()
        };
        let obs = funding_observation(
            stamp.funding_time,
            stamp.rate,
            interval_hours,
            ReceivedTs::from_micros(stamp.available),
        )
        .map_err(|err| format!("funding observation: {err}"))?;
        out.push(obs);
    }
    Ok(out)
}

/// Build a causal [`BasisRow`] observation from a parsed `GET /fapi/v1/premiumIndex` row.
fn premium_to_basis_observation(
    prem: &LiveMarkFunding,
    obs_ts: UtcMicros,
) -> Observation<BasisRow> {
    let row = BasisRow::new(
        obs_ts,
        prem.mark_price,
        prem.index_price,
        prem.mark_price,
        None,
    );
    basis_observation(
        row,
        AvailableTs::from_micros(obs_ts),
        ReceivedTs::from_micros(obs_ts),
    )
}

/// Compute `(mark - index) * 10_000 / index` in pure `i128` bps.
fn mark_index_basis_bps(mark: Price, index: Price) -> i64 {
    let idx = i128::from(index.ticks());
    if idx <= 0 {
        return 0;
    }
    let diff = i128::from(mark.ticks()) - idx;
    i64::try_from((diff * i128::from(BPS_SCALE)) / idx).unwrap_or(0)
}

/// Exact integer floor square root on `u128`.
const fn isqrt_u128(n: u128) -> u128 {
    if n < 2 {
        return n;
    }
    let shift = (128 - n.leading_zeros()).div_ceil(2);
    let mut x = 1u128 << shift;
    loop {
        let next = (x + n / x) >> 1;
        if next >= x {
            return x;
        }
        x = next;
    }
}

/// Pure fixed-point `i128` simple return `(curr - prev) * SCALE / prev`.
fn return_ticks_i128(curr: i64, prev: i64) -> Option<i128> {
    if curr <= 0 || prev <= 0 {
        return None;
    }
    let diff = i128::from(curr) - i128::from(prev);
    diff.checked_mul(SCALE)?.checked_div(i128::from(prev))
}

/// Trailing 20-day return standard deviation in `10^8` ticks (pure `i128`).
fn trailing_vol_20_ticks(closes: &[i64]) -> Option<i128> {
    let n = closes.len();
    if n < 21 {
        return None;
    }
    let mut rets = [0i128; 20];
    let mut sum = 0i128;
    for (slot, offset) in (n - 20..n).enumerate() {
        let r = return_ticks_i128(closes[offset], closes[offset - 1])?;
        rets[slot] = r;
        sum = sum.checked_add(r)?;
    }
    let mean = sum / 20;
    let mut sq_sum = 0u128;
    for r in rets {
        let d = r.abs_diff(mean);
        sq_sum = sq_sum.saturating_add(d.saturating_mul(d));
    }
    let std = i128::try_from(isqrt_u128(sq_sum / 20)).ok()?;
    Some(std.max(MIN_VOL_TICKS))
}

/// 20-day Kaufman efficiency ratio in `10^8` ticks: `|close[t] - close[t-20]| / sum(|diff|)`.
fn efficiency_ratio_20_ticks(closes: &[i64]) -> Option<i128> {
    let n = closes.len();
    if n < 21 {
        return None;
    }
    let net = i128::from(closes[n - 1]).abs_diff(i128::from(closes[n - 21]));
    let mut path = 0u128;
    for j in (n - 20)..n {
        path = path.saturating_add(i128::from(closes[j]).abs_diff(i128::from(closes[j - 1])));
    }
    if path == 0 {
        return Some(0);
    }
    let scaled = net.saturating_mul(SCALE as u128) / path;
    i128::try_from(scaled).ok()
}

/// Cross-sectional tie-averaged rank normalized to `[-SCALE, +SCALE]` (requires `>= 4` valid items).
fn causal_rank_ticks_i128(values: &[Option<i128>]) -> Vec<Option<i64>> {
    let mut indexed: Vec<(usize, i128)> = values
        .iter()
        .enumerate()
        .filter_map(|(i, v)| v.map(|x| (i, x)))
        .collect();
    let mut out = vec![None; values.len()];
    let m = indexed.len();
    if m < 4 {
        return out;
    }
    indexed.sort_by(|a, b| a.1.cmp(&b.1).then_with(|| a.0.cmp(&b.0)));
    let denom = i128::try_from(m - 1).unwrap_or(1);
    let mut i = 0usize;
    while i < m {
        let mut j = i + 1;
        while j < m && indexed[j].1 == indexed[i].1 {
            j += 1;
        }
        // 2 * avg_rank = i + (j - 1)
        let two_avg_rank = i128::try_from(i + j - 1).unwrap_or(0);
        let centered = two_avg_rank - denom; // in [-denom, +denom]
        let rank_ticks = ((centered * SCALE) / denom).clamp(-SCALE, SCALE);
        let rank_i64 = i64::try_from(rank_ticks).unwrap_or(0);
        for &(orig_idx, _) in &indexed[i..j] {
            out[orig_idx] = Some(rank_i64);
        }
        i = j;
    }
    out
}

/// Pair spread level z-score in `10^8` ticks (pure `i128`).
fn pair_level_z_ticks(series: &[i128], window: usize) -> Option<i128> {
    if series.len() < window || window < 2 {
        return None;
    }
    let slice = &series[series.len() - window..];
    let w = i128::try_from(window).ok()?;
    let mut sum = 0i128;
    for &x in slice {
        sum = sum.checked_add(x)?;
    }
    let mean = sum / w;
    let mut sq_sum = 0u128;
    for &x in slice {
        let d = x.abs_diff(mean);
        sq_sum = sq_sum.saturating_add(d.saturating_mul(d));
    }
    let std = i128::try_from(isqrt_u128(sq_sum / (window as u128))).ok()?;
    if std == 0 {
        return Some(0);
    }
    let latest = *slice.last()?;
    let z = ((latest - mean).saturating_mul(SCALE)) / std;
    Some(z.clamp(-PAIR_Z_CLAMP_TICKS, PAIR_Z_CLAMP_TICKS))
}

/// Pair 20-day momentum z-score in `10^8` ticks (pure `i128`).
fn pair_mom_z_ticks(series: &[i128], lookback: usize) -> Option<i128> {
    if series.len() < lookback + 20 {
        return None;
    }
    let mut moms = Vec::with_capacity(series.len() - lookback);
    for idx in lookback..series.len() {
        let prev = series[idx - lookback];
        if prev <= 0 {
            continue;
        }
        let m = (series[idx] - prev).saturating_mul(SCALE) / prev;
        moms.push(m);
    }
    let w = moms.len().min(60);
    if w < 20 {
        return None;
    }
    pair_level_z_ticks(&moms, w)
}

fn median_i128(slice: &[i128]) -> i128 {
    if slice.is_empty() {
        return 0;
    }
    let mut sorted = slice.to_vec();
    sorted.sort_unstable();
    let mid = sorted.len() / 2;
    if sorted.len().is_multiple_of(2) {
        (sorted[mid - 1] + sorted[mid]) / 2
    } else {
        sorted[mid]
    }
}

/// Compute strictly causal per-symbol daily [`CrossAssetSnapshot`]s in pure checked `i128`.
///
/// Mirrors `tradfi200_eval::attach_causal_cross_asset_d1` without any floating-point math.
fn build_causal_cross_asset_d1(
    specs: &[SymbolSpec],
    d1_bars_by_symbol: &BTreeMap<Symbol, Vec<Observation<ResampledBar>>>,
    funding_by_symbol: &BTreeMap<Symbol, Vec<Observation<FundingRow>>>,
) -> BTreeMap<Symbol, Vec<Observation<CrossAssetSnapshot>>> {
    let n_sym = specs.len();
    let mut all_days: BTreeSet<i64> = BTreeSet::new();
    let mut bar_maps: Vec<BTreeMap<i64, (i64, i64)>> = Vec::with_capacity(n_sym); // open_us -> (close_ticks, close_ts_us)
    let mut active_funding: Vec<Vec<(i64, i64, i128)>> = Vec::with_capacity(n_sym);

    for spec in specs {
        let mut bm = BTreeMap::new();
        if let Some(bars) = d1_bars_by_symbol.get(&spec.symbol) {
            for obs in bars {
                let open_us = obs.value().open_time().micros();
                let close_us = obs.value().close_time().micros();
                all_days.insert(open_us);
                bm.insert(open_us, (obs.value().close().ticks(), close_us));
            }
        }
        bar_maps.push(bm);

        let mut f_rows = Vec::new();
        if let Some(fobs) = funding_by_symbol.get(&spec.symbol) {
            for obs in fobs {
                let row = obs.value();
                if !row.is_active_nonzero() {
                    continue;
                }
                let Some(cadence) = row.cadence() else {
                    continue;
                };
                let ann_ticks = i128::from(row.rate().ticks())
                    .saturating_mul(i128::from(cadence.periods_per_day()))
                    .saturating_mul(365);
                f_rows.push((
                    obs.timestamps().available_ts.micros().micros(),
                    row.funding_time().micros(),
                    ann_ticks,
                ));
            }
        }
        f_rows.sort_by_key(|&(avail, ft, _)| (avail, ft));
        active_funding.push(f_rows);
    }

    let find_pair_legs = |pair: PairId| -> Option<(usize, usize)> {
        let mut a = None;
        let mut b = None;
        for (i, spec) in specs.iter().enumerate() {
            let s = spec.meta.pair_leg_sign[pair.index()];
            if s > 0 {
                a = Some(i);
            } else if s < 0 {
                b = Some(i);
            }
        }
        Some((a?, b?))
    };
    let pair_legs: [Option<(usize, usize)>; 5] = [
        find_pair_legs(PairId::XagXau),
        find_pair_legs(PairId::ClBz),
        find_pair_legs(PairId::NgCl),
        find_pair_legs(PairId::XptXau),
        find_pair_legs(PairId::QqqSpy),
    ];

    let mut histories: Vec<Vec<i64>> = vec![Vec::new(); n_sym];
    let mut fund_ends: Vec<usize> = vec![0; n_sym];
    let mut disp_hist: Vec<i128> = Vec::new();
    let mut pair_hist: [Vec<i128>; 5] =
        [Vec::new(), Vec::new(), Vec::new(), Vec::new(), Vec::new()];
    let mut out: BTreeMap<Symbol, Vec<Observation<CrossAssetSnapshot>>> = BTreeMap::new();
    for spec in specs {
        out.insert(spec.symbol.clone(), Vec::new());
    }

    for day in all_days {
        let snap_ts_us = day.saturating_add(DAY_US);
        let mut present: Vec<Option<(i64, i64)>> = vec![None; n_sym];
        for i in 0..n_sym {
            if let Some(&(close_ticks, close_ts_us)) = bar_maps[i].get(&day) {
                if close_ts_us <= snap_ts_us {
                    histories[i].push(close_ticks);
                    present[i] = Some((close_ticks, close_ts_us));
                }
            }
        }

        for p_idx in 0..5 {
            if let Some((a, b)) = pair_legs[p_idx] {
                if let (Some((ca, _)), Some((cb, _))) = (present[a], present[b]) {
                    if ca > 0 && cb > 0 {
                        let ratio = i128::from(ca).saturating_mul(SCALE) / i128::from(cb);
                        pair_hist[p_idx].push(ratio);
                    }
                }
            }
        }

        let mut ret1: Vec<Option<i128>> = vec![None; n_sym];
        let mut ret3: Vec<Option<i128>> = vec![None; n_sym];
        let mut mom5: Vec<Option<i128>> = vec![None; n_sym];
        let mut mom20: Vec<Option<i128>> = vec![None; n_sym];
        let mut mom60: Vec<Option<i128>> = vec![None; n_sym];
        let mut ret20_ex5: Vec<Option<i128>> = vec![None; n_sym];
        let mut er_mom20: Vec<Option<i128>> = vec![None; n_sym];
        let mut lowvol20: Vec<Option<i128>> = vec![None; n_sym];
        let mut fund72h: Vec<Option<i128>> = vec![None; n_sym];
        let mut active_ret1: Vec<i128> = Vec::with_capacity(n_sym);

        let fund_cutoff_us = snap_ts_us.saturating_sub(FUND_XSEC_LOOKBACK_US);
        for i in 0..n_sym {
            while fund_ends[i] < active_funding[i].len()
                && active_funding[i][fund_ends[i]].0 <= snap_ts_us
            {
                fund_ends[i] += 1;
            }
            if present[i].is_none() {
                continue;
            }
            let h = &histories[i];
            let l = h.len();
            if l >= 2 {
                if let Some(r1) = return_ticks_i128(h[l - 1], h[l - 2]) {
                    ret1[i] = Some(r1);
                    active_ret1.push(r1);
                }
            }
            if l >= 4 {
                ret3[i] = return_ticks_i128(h[l - 1], h[l - 4]);
            }
            if let Some(v20) = trailing_vol_20_ticks(h) {
                lowvol20[i] = Some(-v20);
                if l >= 6 {
                    if let Some(r5) = return_ticks_i128(h[l - 1], h[l - 6]) {
                        mom5[i] = Some(r5.saturating_mul(SCALE) / v20);
                    }
                }
                if l >= 21 {
                    if let Some(r20) = return_ticks_i128(h[l - 1], h[l - 21]) {
                        mom20[i] = Some(r20.saturating_mul(SCALE) / v20);
                    }
                }
                if l >= 61 {
                    if let Some(r60) = return_ticks_i128(h[l - 1], h[l - 61]) {
                        mom60[i] = Some(r60.saturating_mul(SCALE) / v20);
                    }
                }
            }
            if l >= 21 {
                ret20_ex5[i] = return_ticks_i128(h[l - 6], h[l - 21]);
                if let (Some(r20), Some(er20)) = (
                    return_ticks_i128(h[l - 1], h[l - 21]),
                    efficiency_ratio_20_ticks(h),
                ) {
                    er_mom20[i] = Some(r20.saturating_mul(er20) / SCALE);
                }
            }
            if fund_ends[i] > 0 {
                let mut f_sum = 0i128;
                let mut f_cnt = 0i128;
                for &(_, ft, ann) in &active_funding[i][..fund_ends[i]] {
                    if ft >= fund_cutoff_us {
                        f_sum = f_sum.saturating_add(ann);
                        f_cnt += 1;
                    }
                }
                if f_cnt > 0 {
                    fund72h[i] = Some(f_sum / f_cnt);
                }
            }
        }

        let disp_ratio_bps: u32 = if active_ret1.len() >= 4 {
            let m = i128::try_from(active_ret1.len()).unwrap_or(1);
            let sum: i128 = active_ret1
                .iter()
                .fold(0i128, |acc, &x| acc.saturating_add(x));
            let mean = sum / m;
            let mut sq_sum = 0u128;
            for &r in &active_ret1 {
                let d = r.abs_diff(mean);
                sq_sum = sq_sum.saturating_add(d.saturating_mul(d));
            }
            let today_std =
                i128::try_from(isqrt_u128(sq_sum / (active_ret1.len() as u128))).unwrap_or(0);
            let ratio_bps = if disp_hist.len() >= DISP_MIN_HISTORY {
                let w_start = disp_hist.len().saturating_sub(DISP_MAX_HISTORY);
                let baseline = median_i128(&disp_hist[w_start..]);
                if today_std == 0 && baseline == 0 {
                    u32::from(BPS_SCALE)
                } else {
                    let denom = baseline.max(100);
                    let raw = today_std.saturating_mul(i128::from(BPS_SCALE)) / denom;
                    u32::try_from(raw.clamp(0, i128::from(DISP_RATIO_MAX_BPS)))
                        .unwrap_or(DISP_RATIO_MAX_BPS)
                }
            } else {
                u32::from(BPS_SCALE)
            };
            disp_hist.push(today_std);
            ratio_bps
        } else {
            u32::from(BPS_SCALE)
        };

        let r_m5 = causal_rank_ticks_i128(&mom5);
        let r_m20 = causal_rank_ticks_i128(&mom20);
        let r_m60 = causal_rank_ticks_i128(&mom60);
        let r_m20ex5 = causal_rank_ticks_i128(&ret20_ex5);
        let r_rev1 = causal_rank_ticks_i128(&ret1);
        let r_rev3 = causal_rank_ticks_i128(&ret3);
        let r_er_mom20 = causal_rank_ticks_i128(&er_mom20);
        let r_lowvol20 = causal_rank_ticks_i128(&lowvol20);
        let r_fund72h = causal_rank_ticks_i128(&fund72h);

        let active_count_usize = present.iter().filter(|p| p.is_some()).count();
        let active_count = u16::try_from(active_count_usize).unwrap_or(u16::MAX);
        let cp_count = specs
            .iter()
            .enumerate()
            .filter(|(i, sp)| {
                present[*i].is_some() && sp.meta.asset_cluster == AssetCluster::CryptoProxy
            })
            .count();
        let cp_share_bps = cp_count
            .saturating_mul(usize::from(BPS_SCALE))
            .checked_div(active_count_usize)
            .map_or(0, |v| u16::try_from(v).unwrap_or(BPS_SCALE));

        let p_z_vals: [Option<i128>; 8] = [
            pair_level_z_ticks(&pair_hist[0], 20),
            pair_level_z_ticks(&pair_hist[0], 60),
            pair_mom_z_ticks(&pair_hist[0], 20),
            pair_level_z_ticks(&pair_hist[1], 10),
            pair_level_z_ticks(&pair_hist[1], 30),
            pair_level_z_ticks(&pair_hist[2], 20),
            pair_level_z_ticks(&pair_hist[3], 30),
            pair_mom_z_ticks(&pair_hist[4], 20),
        ];
        let pair_map_idx = [0usize, 0, 0, 1, 1, 2, 3, 4];

        for i in 0..n_sym {
            let Some((_, close_ts_us)) = present[i] else {
                continue;
            };
            let mut snap = CrossAssetSnapshot::empty();
            snap.cluster_breadth = active_count;
            snap.cluster_dispersion_ratio_bps = disp_ratio_bps;
            snap.crypto_proxy_active_share_bps = cp_share_bps;
            snap.xsec_rank_ticks = [
                r_m5[i],
                r_m20[i],
                r_m60[i],
                r_m20ex5[i],
                r_rev1[i],
                r_rev3[i],
                r_er_mom20[i],
                r_lowvol20[i],
                r_fund72h[i],
            ];
            for k in 0..8 {
                let leg_sign = specs[i].meta.pair_leg_sign[pair_map_idx[k]];
                if leg_sign != 0 {
                    if let Some(z) = p_z_vals[k] {
                        let signed = z
                            .saturating_mul(i128::from(leg_sign))
                            .clamp(-PAIR_Z_CLAMP_TICKS, PAIR_Z_CLAMP_TICKS);
                        snap.pair_spread_z_ticks[k] = i64::try_from(signed).ok();
                    }
                }
            }
            let ts = UtcMicros::from_micros(close_ts_us);
            if let Some(vec) = out.get_mut(&specs[i].symbol) {
                vec.push(Observation::new(
                    Timestamps {
                        event_ts: EventTs::from_micros(ts),
                        available_ts: AvailableTs::from_micros(ts),
                        received_ts: ReceivedTs::from_micros(ts),
                    },
                    snap,
                ));
            }
        }
    }

    out
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
struct SymbolStatusJson {
    mark_price_ticks: Option<i64>,
    index_price_ticks: Option<i64>,
    basis_bps: Option<i64>,
    position_ticks: i64,
    target_ticks: i64,
    phase: String,
    regime: String,
    flat_reason: Option<String>,
    last_bar_close_us: Option<i64>,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
struct TradFiStatusSnapshot {
    strategy: String,
    strategy_provenance: String,
    primary_interval: String,
    tick_count: u64,
    utc_ms: u64,
    risk_halted: bool,
    halt_cause: Option<String>,
    risk_mode: String,
    halt_epoch: u64,
    initial_usdt_ticks: i64,
    equity_ticks: i64,
    cash_ticks: i64,
    net_pnl_ticks: i64,
    net_return_bps: i64,
    bars_evaluated: u64,
    trades_executed: u64,
    total_fees_ticks: i64,
    total_slippage_ticks: i64,
    total_funding_ticks: i64,
    positions_ticks: BTreeMap<String, i64>,
    last_marks_ticks: BTreeMap<String, i64>,
    symbols: BTreeMap<String, SymbolStatusJson>,
}

fn phase_label(position_ticks: i64, target_ticks: i64) -> &'static str {
    if position_ticks > 0 {
        "Long"
    } else if position_ticks < 0 {
        "Short"
    } else if target_ticks > 0 {
        "PendingLong"
    } else if target_ticks < 0 {
        "PendingShort"
    } else {
        "Flat"
    }
}

fn regime_label(regime: MarketRegime) -> &'static str {
    match regime {
        MarketRegime::TrendingLowVol => "TrendingLowVol",
        MarketRegime::TrendingHighVol => "TrendingHighVol",
        MarketRegime::MeanReverting => "MeanReverting",
        MarketRegime::StressCrisis => "StressCrisis",
        MarketRegime::SessionClosed => "SessionClosed",
    }
}

fn flat_reason_label(reason: Option<DecisionFlatReason>) -> Option<String> {
    reason.map(|r| match r {
        DecisionFlatReason::RuleVeto(v) => format!("RuleVeto({v:?})"),
        DecisionFlatReason::SessionClosed => "SessionClosed".to_owned(),
        DecisionFlatReason::RegimeStandDown => "RegimeStandDown".to_owned(),
        DecisionFlatReason::RuleDampenedToZero => "RuleDampenedToZero".to_owned(),
        DecisionFlatReason::InsufficientFamilies => "InsufficientFamilies".to_owned(),
        DecisionFlatReason::ZeroSignal => "ZeroSignal".to_owned(),
        DecisionFlatReason::SignalConflict { agreement_bps } => {
            format!("SignalConflict({agreement_bps})")
        }
        DecisionFlatReason::HoldDeadband => "HoldDeadband".to_owned(),
        DecisionFlatReason::ExitHysteresis => "ExitHysteresis".to_owned(),
    })
}

#[derive(Clone, Debug, Default)]
struct PerSymbolObserved {
    latest_target_ticks: i64,
    latest_regime: Option<MarketRegime>,
    latest_flat_reason: Option<String>,
    last_bar_close_us: Option<i64>,
    last_mark: Option<Price>,
    last_index: Option<Price>,
}

fn compute_mtm_equity_ticks(
    cash_ticks: i64,
    positions: &BTreeMap<Symbol, i64>,
    marks: &BTreeMap<Symbol, Price>,
) -> Result<i64, String> {
    let mut total = i128::from(cash_ticks);
    for (sym, &pos) in positions {
        if pos == 0 {
            continue;
        }
        if let Some(&px) = marks.get(sym) {
            let mtm = i128::from(pos)
                .checked_mul(i128::from(px.ticks()))
                .ok_or_else(|| "mtm overflow".to_owned())?
                / SCALE;
            total = total
                .checked_add(mtm)
                .ok_or_else(|| "equity sum overflow".to_owned())?;
        }
    }
    i64::try_from(total).map_err(|_| "equity i64 overflow".to_owned())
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
    // Convert 10^8 ticks to whole cents (10^6 ticks per cent), rounded half-up.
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

fn format_status_line(status: &TradFiStatusSnapshot) -> String {
    let open_positions = status
        .positions_ticks
        .values()
        .filter(|&&qty| qty != 0)
        .count();
    format!(
        "tick={} prov={} iv={} mode={} eq={} cash={} pnl={} ({:+}bp) bars={} trades={} open={} fees={} fund={}",
        status.tick_count,
        status.strategy_provenance,
        status.primary_interval,
        status.risk_mode,
        format_usd_ticks(status.equity_ticks, false),
        format_usd_ticks(status.cash_ticks, false),
        format_usd_ticks(status.net_pnl_ticks, true),
        status.net_return_bps,
        status.bars_evaluated,
        status.trades_executed,
        open_positions,
        format_usd_ticks(status.total_fees_ticks, false),
        format_usd_ticks(status.total_funding_ticks, true),
    )
}

#[allow(clippy::too_many_arguments)]
fn build_status_snapshot(
    session: &TradFi200PaperSession,
    symbols: &[Symbol],
    primary_interval: BarInterval,
    initial_usdt_ticks: i64,
    tick_count: u64,
    utc_ms: u64,
    watchdog_halt_cause: Option<&str>,
    observed: &BTreeMap<Symbol, PerSymbolObserved>,
) -> Result<TradFiStatusSnapshot, String> {
    let engine = session.engine();
    let summary = engine.summary().map_err(|err| err.to_string())?;
    let gate_snap = engine.risk_gate().snapshot();
    let risk_halted = gate_snap.halted;
    let halt_cause = if risk_halted {
        if let Some(cause) = watchdog_halt_cause {
            Some(cause.to_owned())
        } else if gate_snap.loss_latched {
            Some("SessionLossLimit".to_owned())
        } else {
            Some("RiskGateHalt".to_owned())
        }
    } else {
        None
    };
    let risk_mode = match &halt_cause {
        Some(cause) => format!("Halted({cause})"),
        None => "Normal".to_owned(),
    };

    let mut marks_for_mtm: BTreeMap<Symbol, Price> = BTreeMap::new();
    let mut last_marks_ticks: BTreeMap<String, i64> = BTreeMap::new();
    let mut positions_ticks: BTreeMap<String, i64> = BTreeMap::new();
    let mut sym_statuses: BTreeMap<String, SymbolStatusJson> = BTreeMap::new();

    for sym in symbols {
        let pos = engine.positions_ticks().get(sym).copied().unwrap_or(0);
        positions_ticks.insert(sym.as_str().to_owned(), pos);

        let obs = observed.get(sym);
        let mark_px = obs.and_then(|o| o.last_mark);
        let index_px = obs.and_then(|o| o.last_index);
        if let Some(px) = mark_px {
            marks_for_mtm.insert(sym.clone(), px);
            last_marks_ticks.insert(sym.as_str().to_owned(), px.ticks());
        }
        let basis_bps = match (mark_px, index_px) {
            (Some(m), Some(i)) => Some(mark_index_basis_bps(m, i)),
            _ => None,
        };
        let target_ticks = obs.map_or(0, |o| o.latest_target_ticks);
        let regime = obs
            .and_then(|o| o.latest_regime)
            .map_or_else(|| "Warmup".to_owned(), |r| regime_label(r).to_owned());
        let flat_reason = obs.and_then(|o| o.latest_flat_reason.clone());
        let last_bar_close_us = obs.and_then(|o| o.last_bar_close_us);

        sym_statuses.insert(
            sym.as_str().to_owned(),
            SymbolStatusJson {
                mark_price_ticks: mark_px.map(Price::ticks),
                index_price_ticks: index_px.map(Price::ticks),
                basis_bps,
                position_ticks: pos,
                target_ticks,
                phase: phase_label(pos, target_ticks).to_owned(),
                regime,
                flat_reason,
                last_bar_close_us,
            },
        );
    }

    let cash_ticks = engine.cash_ticks();
    let equity_ticks =
        compute_mtm_equity_ticks(cash_ticks, engine.positions_ticks(), &marks_for_mtm)?;
    let net_pnl_ticks = equity_ticks.saturating_sub(initial_usdt_ticks);
    let net_return_bps = compute_return_bps(initial_usdt_ticks, equity_ticks);

    Ok(TradFiStatusSnapshot {
        strategy: "tradfi200".to_owned(),
        strategy_provenance: STRATEGY_PROVENANCE_UNVERIFIED.to_owned(),
        primary_interval: primary_interval.to_string(),
        tick_count,
        utc_ms,
        risk_halted,
        halt_cause,
        risk_mode,
        halt_epoch: gate_snap.epoch.get(),
        initial_usdt_ticks,
        equity_ticks,
        cash_ticks,
        net_pnl_ticks,
        net_return_bps,
        bars_evaluated: summary.bars_evaluated,
        trades_executed: summary.trades_executed,
        total_fees_ticks: summary.total_fees_ticks,
        total_slippage_ticks: summary.total_slippage_ticks,
        total_funding_ticks: summary.total_funding_ticks,
        positions_ticks,
        last_marks_ticks,
        symbols: sym_statuses,
    })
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

fn fetch_klines(
    client: &Client,
    fapi_base: &str,
    symbol: &Symbol,
    interval: BarInterval,
    limit: u32,
    server_time_ms: u64,
) -> Result<Vec<Observation<ResampledBar>>, String> {
    let url =
        format!("{fapi_base}/fapi/v1/klines?symbol={symbol}&interval={interval}&limit={limit}");
    let body = get_public_text(client, &url)?;
    parse_closed_klines(&body, interval, server_time_ms)
}

fn fetch_funding_obs(
    client: &Client,
    fapi_base: &str,
    spec: &SymbolSpec,
    limit: u32,
    server_time_ms: u64,
) -> Result<Vec<Observation<FundingRow>>, String> {
    let url = format!(
        "{fapi_base}/fapi/v1/fundingRate?symbol={}&limit={limit}",
        spec.symbol
    );
    let body = get_public_text(client, &url)?;
    let stamps = parse_funding_history(&body, &spec.symbol)?;
    funding_stamps_to_observations(&stamps, spec.meta.default_funding_cadence, server_time_ms)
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

/// Optional read-only benchmark refresh (`SPYUSDT` 1d/1h, `QQQUSDT` 1d, `BTCUSDT` 1d).
/// Transient benchmark failures are logged and skipped without blocking symbol evaluation.
fn refresh_benchmarks(
    client: &Client,
    fapi_base: &str,
    session: &mut TradFi200PaperSession,
    limit: u32,
    server_time_ms: u64,
) {
    if let Ok(spy) = Symbol::new("SPYUSDT") {
        if let Ok(bars_d1) = fetch_klines(
            client,
            fapi_base,
            &spy,
            BarInterval::D1,
            limit,
            server_time_ms,
        ) {
            for obs in bars_d1 {
                let _ = session.push_benchmark_d1(obs);
            }
        }
        if let Ok(bars_h1) = fetch_klines(
            client,
            fapi_base,
            &spy,
            BarInterval::H1,
            limit,
            server_time_ms,
        ) {
            for obs in bars_h1 {
                let _ = session.push_benchmark_h1(obs);
            }
        }
    }
    if let Ok(qqq) = Symbol::new("QQQUSDT") {
        if let Ok(bars_d1) = fetch_klines(
            client,
            fapi_base,
            &qqq,
            BarInterval::D1,
            limit,
            server_time_ms,
        ) {
            for obs in bars_d1 {
                let _ = session.push_qqq_d1(obs);
            }
        }
    }
    if let Ok(btc) = Symbol::new("BTCUSDT") {
        if let Ok(bars_d1) = fetch_klines(
            client,
            fapi_base,
            &btc,
            BarInterval::D1,
            limit,
            server_time_ms,
        ) {
            for obs in bars_d1 {
                let _ = session.push_btc_d1(obs);
            }
        }
    }
}

/// Merge newly fetched observations into an in-memory sorted cache bounded to `cap` newest rows.
fn merge_bar_cache(
    cache: &mut Vec<Observation<ResampledBar>>,
    incoming: &[Observation<ResampledBar>],
    cap: usize,
) {
    let mut by_open: BTreeMap<i64, Observation<ResampledBar>> = BTreeMap::new();
    for obs in cache.iter() {
        by_open.insert(obs.value().open_time().micros(), obs.clone());
    }
    for obs in incoming {
        by_open.insert(obs.value().open_time().micros(), obs.clone());
    }
    let mut merged: Vec<Observation<ResampledBar>> = by_open.into_values().collect();
    if merged.len() > cap {
        let drop_n = merged.len() - cap;
        merged.drain(..drop_n);
    }
    *cache = merged;
}

fn merge_funding_cache(
    cache: &mut Vec<Observation<FundingRow>>,
    incoming: &[Observation<FundingRow>],
    cap: usize,
) {
    let mut by_ts: BTreeMap<i64, Observation<FundingRow>> = BTreeMap::new();
    for obs in cache.iter() {
        by_ts.insert(obs.value().funding_time().micros(), obs.clone());
    }
    for obs in incoming {
        by_ts.insert(obs.value().funding_time().micros(), obs.clone());
    }
    let mut merged: Vec<Observation<FundingRow>> = by_ts.into_values().collect();
    if merged.len() > cap {
        let drop_n = merged.len() - cap;
        merged.drain(..drop_n);
    }
    *cache = merged;
}

fn apply_step_outcome_to_observed(
    outcome: &PortfolioStepOutcome,
    observed: &mut BTreeMap<Symbol, PerSymbolObserved>,
) {
    for (sym, step) in &outcome.decisions {
        let entry = observed.entry(sym.clone()).or_default();
        entry.latest_target_ticks = step.decision.target_ticks();
        entry.latest_regime = Some(step.verdict.regime());
        entry.latest_flat_reason = flat_reason_label(step.decision.flat_reason());
        entry.last_bar_close_us = Some(step.decision.bar_close_time().micros());
    }
    for alloc in &outcome.allocation.targets {
        let entry = observed.entry(alloc.symbol.clone()).or_default();
        entry.latest_target_ticks = alloc.allocated_target_ticks;
    }
}

/// Seed `observed` and `last_stepped_close_us` from a recovered `TradFi200PaperSession`.
fn seed_from_recovered_session(
    session: &TradFi200PaperSession,
    symbols: &[Symbol],
) -> (Option<i64>, BTreeMap<Symbol, PerSymbolObserved>) {
    let mut observed: BTreeMap<Symbol, PerSymbolObserved> = BTreeMap::new();
    for sym in symbols {
        observed.insert(sym.clone(), PerSymbolObserved::default());
    }
    let mut max_committed_close_us: Option<i64> = None;
    let mut max_seq_by_sym: BTreeMap<Symbol, u64> = BTreeMap::new();
    for committed in session.engine().committed_decisions().values() {
        max_committed_close_us = Some(match max_committed_close_us {
            Some(prev) => prev.max(committed.bar_close_time_us),
            None => committed.bar_close_time_us,
        });
        if let Ok(sym) = Symbol::new(&committed.symbol) {
            let is_newer = max_seq_by_sym
                .get(&sym)
                .is_none_or(|&prev_seq| committed.watermark_seq >= prev_seq);
            if is_newer {
                max_seq_by_sym.insert(sym.clone(), committed.watermark_seq);
                let entry = observed.entry(sym).or_default();
                entry.latest_target_ticks = committed.target_ticks;
                entry.last_bar_close_us = Some(committed.bar_close_time_us);
            }
        }
    }
    (max_committed_close_us, observed)
}

/// Determine whether a new synchronized closed primary bar is ready to step across `symbols`.
///
/// Uses the common watermark (minimum latest closed bar `close_time_us` across all symbols)
/// so every symbol in the portfolio has a closed bar before stepping.
fn next_ready_bar_step(
    symbols: &[Symbol],
    primary_bars: &BTreeMap<Symbol, Vec<Observation<ResampledBar>>>,
    last_stepped_close_us: Option<i64>,
) -> Option<(DecisionTime, UtcMicros, Vec<Symbol>, OpenMarks)> {
    let mut common_close_us: Option<i64> = None;
    for sym in symbols {
        let latest = primary_bars.get(sym)?.last()?;
        let close_us = latest.value().close_time().micros();
        common_close_us = Some(match common_close_us {
            Some(prev) => prev.min(close_us),
            None => close_us,
        });
    }
    let target_close_us = common_close_us?;
    if last_stepped_close_us.is_some_and(|prev| target_close_us <= prev) {
        return None;
    }

    let mut active_symbols = Vec::with_capacity(symbols.len());
    let mut opens: OpenMarks = BTreeMap::new();
    let mut open_ts_opt: Option<UtcMicros> = None;

    for sym in symbols {
        let bars = primary_bars.get(sym)?;
        let chosen = bars
            .iter()
            .rev()
            .find(|obs| obs.value().close_time().micros() <= target_close_us)?;
        let bar = chosen.value();
        active_symbols.push(sym.clone());
        opens.insert(sym.clone(), (bar.open(), bar.count()));
        let bar_open_ts = bar.open_time();
        open_ts_opt = Some(match open_ts_opt {
            Some(prev) if prev.micros() >= bar_open_ts.micros() => prev,
            _ => bar_open_ts,
        });
    }

    let open_ts = open_ts_opt?;
    let decision = DecisionTime::from_micros(UtcMicros::from_micros(target_close_us));
    Some((decision, open_ts, active_symbols, opens))
}

struct TickPollSnapshot {
    server_ms: u64,
    prem_map: BTreeMap<Symbol, LiveMarkFunding>,
    primary_fresh: BTreeMap<Symbol, Vec<Observation<ResampledBar>>>,
}

fn fetch_tick_poll(
    client: &Client,
    fapi_base: &str,
    symbol_set: &BTreeSet<Symbol>,
    specs: &[SymbolSpec],
    primary_interval: BarInterval,
    fetch_primary_klines: bool,
) -> Result<TickPollSnapshot, String> {
    let server_ms = fetch_server_time_ms(client, fapi_base)?;
    let prem_map = fetch_premium_map(client, fapi_base, symbol_set)?;
    let mut primary_fresh: BTreeMap<Symbol, Vec<Observation<ResampledBar>>> = BTreeMap::new();
    if fetch_primary_klines {
        for spec in specs {
            let fresh = fetch_klines(
                client,
                fapi_base,
                &spec.symbol,
                primary_interval,
                LIVE_BAR_LIMIT,
                server_ms,
            )
            .map_err(|err| format!("klines {}: {err}", spec.symbol))?;
            primary_fresh.insert(spec.symbol.clone(), fresh);
        }
    }
    Ok(TickPollSnapshot {
        server_ms,
        prem_map,
        primary_fresh,
    })
}

fn run(cli: CliConfig) -> Result<(), String> {
    let specs: Vec<SymbolSpec> = cli
        .symbols
        .iter()
        .map(build_symbol_spec)
        .collect::<Result<Vec<_>, _>>()?;
    let symbol_set: BTreeSet<Symbol> = cli.symbols.iter().cloned().collect();

    let engine_cfg = TradFi200Config::tradfi_primary(
        cli.initial_usdt_ticks,
        cli.primary_interval,
        TradFi200Config::headline_costs(),
    )
    .map_err(|err| err.to_string())?;
    let max_mark_age_us = cli.max_mark_age_sec.saturating_mul(1_000_000);
    let mut paper_cfg = TradFi200PaperConfig::new(&cli.state_dir, engine_cfg)
        .with_max_mark_age_us(max_mark_age_us)
        .with_session_loss_bps(cli.session_loss_bps);
    paper_cfg.telemetry_config = telemetry_wal_config();

    let mut session = TradFi200PaperSession::open_or_recover(specs.clone(), paper_cfg)
        .map_err(|err| format!("open_or_recover {}: {err}", cli.state_dir.display()))?;

    let status_path = cli.state_dir.join("latest-status.json");
    let heartbeat_path = cli.state_dir.join("heartbeat.epoch");

    let (mut last_stepped_close_us, mut observed) =
        seed_from_recovered_session(&session, &cli.symbols);
    let recovered_bars = session
        .engine()
        .summary()
        .map_err(|err| err.to_string())?
        .bars_evaluated;
    if recovered_bars > 0 || !session.engine().committed_decisions().is_empty() {
        println!(
            "tradfi200_paper_live recovered state: bars_evaluated={recovered_bars} committed_decisions={} cash_ticks={} risk_halted={}",
            session.engine().committed_decisions().len(),
            session.engine().cash_ticks(),
            session.engine().risk_gate().is_halted()
        );
    }

    let client = Client::builder()
        .timeout(Duration::from_secs(HTTP_TIMEOUT_SECS))
        .user_agent("parangsae-tradfi200-paper-live/0.1")
        .build()
        .map_err(|err| format!("http client: {err}"))?;

    let initial_server_ms = preflight_check(&client, &cli.fapi_base_url, cli.max_clock_skew_ms)?;

    // Warmup historical 1d + 1h closed klines, funding history, and cross-asset snapshots.
    let mut d1_cache: BTreeMap<Symbol, Vec<Observation<ResampledBar>>> = BTreeMap::new();
    let mut h1_cache: BTreeMap<Symbol, Vec<Observation<ResampledBar>>> = BTreeMap::new();
    let mut funding_cache: BTreeMap<Symbol, Vec<Observation<FundingRow>>> = BTreeMap::new();

    for spec in &specs {
        let d1_obs = fetch_klines(
            &client,
            &cli.fapi_base_url,
            &spec.symbol,
            BarInterval::D1,
            WARMUP_BAR_LIMIT,
            initial_server_ms,
        )?;
        for obs in &d1_obs {
            session
                .push_bar(&spec.symbol, obs.clone())
                .map_err(|err| format!("warmup push 1d {}: {err}", spec.symbol))?;
        }
        d1_cache.insert(spec.symbol.clone(), d1_obs);

        let h1_obs = fetch_klines(
            &client,
            &cli.fapi_base_url,
            &spec.symbol,
            BarInterval::H1,
            WARMUP_BAR_LIMIT,
            initial_server_ms,
        )?;
        for obs in &h1_obs {
            session
                .push_bar(&spec.symbol, obs.clone())
                .map_err(|err| format!("warmup push 1h {}: {err}", spec.symbol))?;
        }
        if let Some(last_bar) = h1_obs.last() {
            let entry = observed.entry(spec.symbol.clone()).or_default();
            if entry.last_mark.is_none() {
                entry.last_mark = Some(last_bar.value().close());
            }
            if entry.last_bar_close_us.is_none() {
                entry.last_bar_close_us = Some(last_bar.value().close_time().micros());
            }
        }
        h1_cache.insert(spec.symbol.clone(), h1_obs);

        let fund_obs = fetch_funding_obs(
            &client,
            &cli.fapi_base_url,
            spec,
            WARMUP_FUNDING_LIMIT,
            initial_server_ms,
        )?;
        for obs in &fund_obs {
            session
                .push_funding(&spec.symbol, obs.clone())
                .map_err(|err| format!("warmup push funding {}: {err}", spec.symbol))?;
        }
        funding_cache.insert(spec.symbol.clone(), fund_obs);
    }

    let warmup_xasset = build_causal_cross_asset_d1(&specs, &d1_cache, &funding_cache);
    for (sym, snaps) in warmup_xasset {
        for obs in snaps {
            session
                .push_cross_asset(&sym, obs)
                .map_err(|err| format!("warmup push cross_asset {sym}: {err}"))?;
        }
    }
    refresh_benchmarks(
        &client,
        &cli.fapi_base_url,
        &mut session,
        WARMUP_BAR_LIMIT,
        initial_server_ms,
    );

    println!(
        "tradfi200_paper_live started: prov={} interval={} symbols={} initial_usdt={} poll={}s hb_timeout={}s max_mark_age={}s session_loss_bps={} state_dir={}",
        STRATEGY_PROVENANCE_UNVERIFIED,
        cli.primary_interval,
        cli.symbols
            .iter()
            .map(Symbol::as_str)
            .collect::<Vec<_>>()
            .join(","),
        cli.initial_usdt_ticks / USDT_SCALE_I64,
        cli.poll_interval_sec,
        cli.heartbeat_timeout_sec,
        cli.max_mark_age_sec,
        cli.session_loss_bps,
        cli.state_dir.display()
    );

    let start = Instant::now();
    let mut last_healthy_feed = Instant::now();
    let mut consecutive_feed_errors: u64 = 0;
    let mut watchdog_halt_cause: Option<String> = None;
    let mut last_print_sec: u64 = 0;
    let mut tick: u64 = 0;

    loop {
        tick = tick.saturating_add(1);
        let utc_ms = now_utc_ms()?;

        let poll_result = fetch_tick_poll(
            &client,
            &cli.fapi_base_url,
            &symbol_set,
            &specs,
            cli.primary_interval,
            tick > 1,
        );

        match poll_result {
            Ok(TickPollSnapshot {
                server_ms,
                prem_map,
                primary_fresh,
            }) => {
                consecutive_feed_errors = 0;
                last_healthy_feed = Instant::now();

                let obs_ts_us = i64::try_from(server_ms)
                    .ok()
                    .and_then(|ms| ms.checked_mul(1_000))
                    .ok_or_else(|| "server_ms overflow".to_owned())?;
                let obs_ts = UtcMicros::from_micros(obs_ts_us);

                for (sym, prem) in &prem_map {
                    let basis_obs = premium_to_basis_observation(prem, obs_ts);
                    session
                        .push_basis(sym, basis_obs)
                        .map_err(|err| format!("push basis {sym}: {err}"))?;
                    let entry = observed.entry(sym.clone()).or_default();
                    entry.last_mark = Some(prem.mark_price);
                    entry.last_index = Some(prem.index_price);
                }

                // Commit refreshed primary bars and periodically refresh auxiliary 1d / funding feeds.
                let refresh_funding = tick == 1 || tick.is_multiple_of(FUNDING_REFRESH_TICKS);
                let mut d1_updated = false;

                for spec in &specs {
                    if let Some(fresh) = primary_fresh.get(&spec.symbol) {
                        for obs in fresh {
                            session
                                .push_bar(&spec.symbol, obs.clone())
                                .map_err(|err| format!("push bar {}: {err}", spec.symbol))?;
                        }
                        let target_cache = match cli.primary_interval {
                            BarInterval::D1 => {
                                d1_updated = true;
                                d1_cache.entry(spec.symbol.clone()).or_default()
                            }
                            _ => h1_cache.entry(spec.symbol.clone()).or_default(),
                        };
                        merge_bar_cache(target_cache, fresh, 256);
                    }

                    if tick > 1 {
                        if cli.primary_interval == BarInterval::H1
                            && tick.is_multiple_of(FUNDING_REFRESH_TICKS)
                        {
                            if let Ok(fresh_d1) = fetch_klines(
                                &client,
                                &cli.fapi_base_url,
                                &spec.symbol,
                                BarInterval::D1,
                                LIVE_BAR_LIMIT,
                                server_ms,
                            ) {
                                for obs in &fresh_d1 {
                                    let _ = session.push_bar(&spec.symbol, obs.clone());
                                }
                                let d1_entry = d1_cache.entry(spec.symbol.clone()).or_default();
                                merge_bar_cache(d1_entry, &fresh_d1, 256);
                                d1_updated = true;
                            }
                        }

                        if refresh_funding {
                            if let Ok(fresh_f) = fetch_funding_obs(
                                &client,
                                &cli.fapi_base_url,
                                spec,
                                LIVE_FUNDING_LIMIT,
                                server_ms,
                            ) {
                                for obs in &fresh_f {
                                    let _ = session.push_funding(&spec.symbol, obs.clone());
                                }
                                let f_entry = funding_cache.entry(spec.symbol.clone()).or_default();
                                merge_funding_cache(f_entry, &fresh_f, 256);
                            }
                        }
                    }
                }

                if d1_updated {
                    let xasset_map = build_causal_cross_asset_d1(&specs, &d1_cache, &funding_cache);
                    for (sym, snaps) in xasset_map {
                        for obs in snaps {
                            let _ = session.push_cross_asset(&sym, obs);
                        }
                    }
                    refresh_benchmarks(
                        &client,
                        &cli.fapi_base_url,
                        &mut session,
                        LIVE_BAR_LIMIT,
                        server_ms,
                    );
                }

                let primary_cache = match cli.primary_interval {
                    BarInterval::D1 => &d1_cache,
                    _ => &h1_cache,
                };

                let mut stepped_now = false;
                if let Some((decision, open_ts, active_symbols, opens)) =
                    next_ready_bar_step(&cli.symbols, primary_cache, last_stepped_close_us)
                {
                    let outcome = session
                        .on_bar_step(decision, &active_symbols, Some((open_ts, &opens)))
                        .map_err(|err| format!("on_bar_step: {err}"))?;
                    last_stepped_close_us = Some(decision.micros().micros());
                    apply_step_outcome_to_observed(&outcome, &mut observed);
                    stepped_now = true;

                    println!(
                        "[STEP tick={tick} decision_us={} trades={} eq={} cash={} halted={}]",
                        decision.micros().micros(),
                        outcome.executed_trades.len(),
                        format_usd_ticks(outcome.equity_ticks, false),
                        format_usd_ticks(outcome.cash_ticks, false),
                        outcome.risk_halted
                    );
                    for tr in &outcome.executed_trades {
                        println!(
                            "[TRADE utc_ms={utc_ms}] sym={} delta_qty={} fill_px={} fee={} slip={} pos={}",
                            tr.symbol,
                            tr.delta_qty_ticks,
                            tr.fill_price_ticks,
                            tr.fee_ticks,
                            tr.slippage_ticks,
                            tr.new_position_ticks
                        );
                    }
                }

                let status = build_status_snapshot(
                    &session,
                    &cli.symbols,
                    cli.primary_interval,
                    cli.initial_usdt_ticks,
                    tick,
                    utc_ms,
                    watchdog_halt_cause.as_deref(),
                    &observed,
                )?;
                let status_json = serde_json::to_string(&status)
                    .map_err(|err| format!("serialize status json: {err}"))?;
                write_atomic(&status_path, &format!("{status_json}\n"))?;
                write_atomic(&heartbeat_path, &format!("{}\n", utc_ms / 1_000))?;

                let elapsed_sec = start.elapsed().as_secs();
                if tick == 1
                    || stepped_now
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
                if stale_secs >= cli.heartbeat_timeout_sec && watchdog_halt_cause.is_none() {
                    let epoch = session
                        .latch_risk_halt(HaltCause::RiskTrip)
                        .map_err(|e| format!("latch watchdog halt: {e}"))?;
                    watchdog_halt_cause = Some("StaleMarketData".to_owned());
                    eprintln!(
                        "[CRITICAL utc_ms={utc_ms}] WATCHDOG HALT LATCHED (StaleMarketData: feed stale {stale_secs}s >= {}s, epoch={})",
                        cli.heartbeat_timeout_sec,
                        epoch.get()
                    );
                }

                let status = build_status_snapshot(
                    &session,
                    &cli.symbols,
                    cli.primary_interval,
                    cli.initial_usdt_ticks,
                    tick,
                    utc_ms,
                    watchdog_halt_cause.as_deref(),
                    &observed,
                )?;
                let status_json = serde_json::to_string(&status)
                    .map_err(|e| format!("serialize status json: {e}"))?;
                write_atomic(&status_path, &format!("{status_json}\n"))?;
            }
        }

        if let Some(max) = cli.max_ticks {
            if tick >= max {
                let (wal_stats, tele_stats) = session
                    .shutdown()
                    .map_err(|err| format!("shutdown tradfi200 session: {err}"))?;
                println!(
                    "tradfi200_paper_live completed {tick} ticks cleanly (wal_written={} tele_written={} tele_rotations={}).",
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
            eprintln!("tradfi200_paper_live failed: {err}");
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

    fn sym(name: &str) -> Symbol {
        Symbol::new(name).unwrap()
    }

    #[test]
    fn cli_fails_closed_without_required_flags_and_accepts_explicit_config() {
        assert!(parse_args(argv(&[])).is_err());
        // Missing --allow-unverified
        assert!(parse_args(argv(&[
            "--symbols",
            "XAUUSDT,XAGUSDT",
            "--initial-usdt",
            "20000",
            "--state-dir",
            "/tmp/tf-test",
        ]))
        .is_err());
        // Missing --symbols
        assert!(parse_args(argv(&[
            "--initial-usdt",
            "20000",
            "--state-dir",
            "/tmp/tf-test",
            "--allow-unverified",
        ]))
        .is_err());
        // Missing --initial-usdt
        assert!(parse_args(argv(&[
            "--symbols",
            "XAUUSDT",
            "--state-dir",
            "/tmp/tf-test",
            "--allow-unverified",
        ]))
        .is_err());
        // Missing --state-dir
        assert!(parse_args(argv(&[
            "--symbols",
            "XAUUSDT",
            "--initial-usdt",
            "20000",
            "--allow-unverified",
        ]))
        .is_err());
        // Unsupported symbol
        assert!(parse_args(argv(&[
            "--symbols",
            "DOGEUSDT",
            "--initial-usdt",
            "20000",
            "--state-dir",
            "/tmp/tf-test",
            "--allow-unverified",
        ]))
        .is_err());
        // Non-loopback URL rejected
        assert!(parse_args(argv(&[
            "--symbols",
            "XAUUSDT",
            "--initial-usdt",
            "20000",
            "--state-dir",
            "/tmp/tf-test",
            "--allow-unverified",
            "--loopback-fapi-url",
            "https://evil.example.com",
        ]))
        .is_err());

        let parsed = parse_args(argv(&[
            "--symbols",
            "XAUUSDT,XAGUSDT,CLUSDT,BZUSDT,NATGASUSDT,SPYUSDT,QQQUSDT,EWYUSDT",
            "--primary-interval",
            "1h",
            "--initial-usdt",
            "50000",
            "--state-dir",
            "/tmp/tf-test-ok",
            "--poll-interval-sec",
            "10",
            "--heartbeat-timeout-sec",
            "45",
            "--max-mark-age-sec",
            "180",
            "--session-loss-bps",
            "500",
            "--max-ticks",
            "2",
            "--allow-unverified",
        ]))
        .unwrap();
        assert_eq!(parsed.symbols.len(), 8);
        assert_eq!(parsed.primary_interval, BarInterval::H1);
        assert_eq!(parsed.initial_usdt_ticks, 50_000 * USDT_SCALE_I64);
        assert_eq!(parsed.poll_interval_sec, 10);
        assert_eq!(parsed.heartbeat_timeout_sec, 45);
        assert_eq!(parsed.max_mark_age_sec, 180);
        assert_eq!(parsed.session_loss_bps, 500);
        assert_eq!(parsed.max_ticks, Some(2));
        assert_eq!(parsed.fapi_base_url, DEFAULT_FAPI_BASE);
    }

    #[test]
    fn symbol_specs_cover_commodities_etfs_and_pair_legs() {
        let xau = build_symbol_spec(&sym("XAUUSDT")).unwrap();
        assert_eq!(xau.meta.asset_cluster, AssetCluster::PreciousMetals);
        assert_eq!(xau.meta.default_funding_cadence, FundingCadence::Hours4);
        assert_eq!(xau.meta.pair_leg_sign[PairId::XagXau.index()], -1);
        assert_eq!(xau.meta.pair_leg_sign[PairId::XptXau.index()], -1);

        let cl = build_symbol_spec(&sym("CLUSDT")).unwrap();
        assert_eq!(cl.meta.asset_cluster, AssetCluster::Energy);
        assert_eq!(cl.meta.default_funding_cadence, FundingCadence::Hours4);
        assert_eq!(cl.meta.pair_leg_sign[PairId::ClBz.index()], 1);
        assert_eq!(cl.meta.pair_leg_sign[PairId::NgCl.index()], -1);

        let qqq = build_symbol_spec(&sym("QQQUSDT")).unwrap();
        assert_eq!(qqq.meta.asset_cluster, AssetCluster::BroadIndex);
        assert_eq!(qqq.meta.default_funding_cadence, FundingCadence::Hours8);
        assert_eq!(qqq.meta.pair_leg_sign[PairId::QqqSpy.index()], 1);
    }

    #[test]
    fn parse_closed_klines_filters_unclosed_bars_and_preserves_fixed_point_ohlcv() {
        // Server time sits inside the second bar [1797541200000..1797544799999].
        let server_ms: u64 = 1_797_542_000_000;
        let payload = r#"[
            [1797537600000,"3719.76","3721.64","3709.02","3710.47","13344.067",1797541199999,"49560026.003710123",36350,"6489.653","24099547.30325","0"],
            [1797541200000,"3710.47","3711.16","3698.44","3701.00","9901.253",1797544799999,"36672051.58348",26485,"4256.615","15763566.68953","0"]
        ]"#;
        let bars = parse_closed_klines(payload, BarInterval::H1, server_ms).unwrap();
        assert_eq!(bars.len(), 1);
        let b = bars[0].value();
        assert_eq!(b.open_time().micros(), 1_797_537_600_000_000);
        assert_eq!(b.open().ticks(), 371_976_000_000);
        assert_eq!(b.high().ticks(), 372_164_000_000);
        assert_eq!(b.low().ticks(), 370_902_000_000);
        assert_eq!(b.close().ticks(), 371_047_000_000);
        assert_eq!(b.count(), 36_350);
        assert!(b.quote_volume().is_some());
        assert!(b.taker_buy_quote_volume().is_some());
    }

    #[test]
    fn funding_conversion_preserves_jittered_4h_cadence_and_special_dividend_1h() {
        // Jittered 4h commodity settlements (-2ms, +1ms) + jittered +1001ms negative special dividend.
        let payload = r#"[
            {"symbol":"XAUUSDT","fundingTime":1797508800001,"fundingRate":"0.00005000"},
            {"symbol":"XAUUSDT","fundingTime":1797523199999,"fundingRate":"0.00004000"},
            {"symbol":"XAUUSDT","fundingTime":1797526801001,"fundingRate":"-0.00500000"},
            {"symbol":"XAUUSDT","fundingTime":1797537600000,"fundingRate":"0.00003000"}
        ]"#;
        let stamps = parse_funding_history(payload, &sym("XAUUSDT")).unwrap();
        let obs =
            funding_stamps_to_observations(&stamps, FundingCadence::Hours4, 1_797_540_000_000)
                .unwrap();
        assert_eq!(obs.len(), 4);
        assert_eq!(obs[0].value().interval_hours(), 4);
        assert_eq!(obs[1].value().interval_hours(), 4);
        assert_eq!(obs[2].value().interval_hours(), 1);
        assert!(obs[2].value().is_special_dividend());
        // Post-dividend jump back to 4h boundary (3h delta -> falls back to default 4h cadence).
        assert_eq!(obs[3].value().interval_hours(), 4);
    }

    #[test]
    fn telemetry_config_uses_bounded_16mb_3_rotation() {
        let cfg = telemetry_wal_config();
        assert_eq!(cfg.max_bytes, Some(16 * 1024 * 1024));
        assert_eq!(cfg.max_rotated_files, 3);
    }

    #[test]
    fn integer_sqrt_and_cross_asset_ranks_are_bounded_and_exact() {
        assert_eq!(isqrt_u128(0), 0);
        assert_eq!(isqrt_u128(1), 1);
        assert_eq!(isqrt_u128(100_000_000 * 100_000_000), 100_000_000);
        assert_eq!(isqrt_u128(99), 9);

        let ranks = causal_rank_ticks_i128(&[Some(10), Some(20), Some(20), Some(40)]);
        assert_eq!(ranks[0], Some(-100_000_000));
        assert_eq!(ranks[1], Some(0));
        assert_eq!(ranks[2], Some(0));
        assert_eq!(ranks[3], Some(100_000_000));
    }
}
