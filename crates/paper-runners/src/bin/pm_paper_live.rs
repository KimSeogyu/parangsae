//! Live public-market paper trading runner for PM1 multi-symbol carry.
//!
//! Polls Binance Spot and USD-M public market endpoints (no API keys, no
//! signed endpoints, no order submission), feeds live quotes and funding into
//! `PmCarryEngine` via `PmPaperSession`, and persists `PMS1` binary WAL frames
//! plus JSONL telemetry to `--state-dir`.

#![forbid(unsafe_code)]
#![deny(clippy::float_arithmetic)]
#![deny(clippy::cast_precision_loss)]

use parangsae_backtest::cli_args as common;
use parangsae_backtest::cli_args as pm_args;

use std::collections::{BTreeMap, BTreeSet};
use std::ffi::OsString;
use std::fs;
use std::path::{Path, PathBuf};
use std::process::ExitCode;
use std::thread;
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

use parangsae_backtest::pm_carry::{
    default_paper_rule, parse_book_tickers, parse_funding_history, parse_premium_index,
    parse_server_time_ms, LiveQuote, PmCarryStrategyConfig, PmCostModel, PmPaperConfig,
    PmPaperSession, StrategyProvenance,
};
use parangsae_backtest::tradfi200::{AsyncWalConfig, AsyncWalSink};
use parangsae_backtest::FundingStamp;
use parangsae_core::{Ratio, Symbol};
use parangsae_execution::papi::{
    decode_shadow_frames, encode_shadow_frame, ShadowJournalRecord, MAX_SHADOW_FRAME_BYTES,
    SHADOW_WAL_END, SHADOW_WAL_MAGIC,
};
use parangsae_execution::Mono;
use parangsae_sim::Cash;
use reqwest::blocking::Client;
use sha2::{Digest, Sha256};

const SPOT_BASE: &str = "https://api.binance.com";
const FAPI_BASE: &str = "https://fapi.binance.com";
const FUNDING_REFRESH_TICKS: u64 = 12;
const TELEMETRY_MAX_BYTES: u64 = 16 * 1024 * 1024;
const TELEMETRY_MAX_ROTATED_FILES: usize = 3;
const SHADOW_FRAME_HEADER_LEN: usize = 16;
const SHADOW_FRAME_CHECKSUM_LEN: usize = 32;
const SHADOW_FRAME_OVERHEAD: usize =
    SHADOW_FRAME_HEADER_LEN + SHADOW_FRAME_CHECKSUM_LEN + SHADOW_WAL_END.len();

const fn telemetry_wal_config() -> AsyncWalConfig {
    AsyncWalConfig::paper_default().with_rotation(TELEMETRY_MAX_BYTES, TELEMETRY_MAX_ROTATED_FILES)
}

const fn shadow_wal_config() -> AsyncWalConfig {
    AsyncWalConfig::paper_default().with_rotation(TELEMETRY_MAX_BYTES, TELEMETRY_MAX_ROTATED_FILES)
}

const fn trace_wal_config() -> AsyncWalConfig {
    AsyncWalConfig::paper_default().with_rotation(TELEMETRY_MAX_BYTES, TELEMETRY_MAX_ROTATED_FILES)
}

const fn paper_wal_config() -> AsyncWalConfig {
    AsyncWalConfig::durable_wal()
}

const USAGE: &str =
    "pm_paper_live --entry-multiple-bps <N> --exit-persistence <N> --min-hold-hours <N> \
(--from-passing-report <report.json> | --allow-unverified) \
[--symbols BTCUSDT,ETHUSDT,SOLUSDT] [--initial-usdt 20000] [--min-entry-basis-bps 0] \
[--exit-predicate non_positive|strictly_negative] [--max-symbol-weight-bps 3500] \
[--poll-interval-sec 5] [--heartbeat-timeout-sec 15] [--slippage-bps 2] \
[--max-clock-skew-ms 500] [--state-dir <dir>] [--max-ticks <N>]";

#[derive(Clone, Debug, PartialEq, Eq)]
enum ProvenanceArg {
    PassingReport(PathBuf),
    UnverifiedManual,
}

struct CliConfig {
    symbols: Vec<Symbol>,
    initial_usdt: Cash,
    strategy: PmCarryStrategyConfig,
    provenance: ProvenanceArg,
    poll_interval_sec: u64,
    heartbeat_timeout_sec: u64,
    taker_slippage: Ratio,
    max_clock_skew_ms: u64,
    state_dir: Option<PathBuf>,
    max_ticks: Option<u64>,
}

fn parse_args(args: impl Iterator<Item = OsString>) -> Result<CliConfig, String> {
    let mut pm_common = pm_args::PmCommonRaw::default();
    let mut passing_report: Option<PathBuf> = None;
    let mut allow_unverified = false;
    let mut poll_interval_sec: Option<u64> = None;
    let mut heartbeat_timeout_sec: Option<u64> = None;
    let mut slippage_bps: Option<i64> = None;
    let mut max_clock_skew_ms: Option<u64> = None;
    let mut state_dir: Option<PathBuf> = None;
    let mut max_ticks: Option<u64> = None;

    let mut iter = args;
    while let Some(arg) = iter.next() {
        let arg = arg.into_string().map_err(|_| "non-UTF-8 argument")?;
        let (flag, inline) = common::split_long_flag(&arg);
        if pm_common.try_consume(flag, inline, &mut iter)? {
            continue;
        }
        match flag {
            "--allow-unverified" => pm_args::set_flag_once(&mut allow_unverified, flag, inline)?,
            "--from-passing-report" => {
                let value = pm_args::next_utf8_value(inline, &mut iter, flag)?;
                common::set_once(&mut passing_report, flag, PathBuf::from(value))?;
            }
            "--poll-interval-sec" => {
                let value = pm_args::next_utf8_value(inline, &mut iter, flag)?;
                common::set_once(
                    &mut poll_interval_sec,
                    flag,
                    pm_args::parse_u64_flag(&value, flag)?,
                )?;
            }
            "--heartbeat-timeout-sec" => {
                let value = pm_args::next_utf8_value(inline, &mut iter, flag)?;
                common::set_once(
                    &mut heartbeat_timeout_sec,
                    flag,
                    pm_args::parse_u64_flag(&value, flag)?,
                )?;
            }
            "--slippage-bps" => {
                let value = pm_args::next_utf8_value(inline, &mut iter, flag)?;
                let parsed = value
                    .parse::<i64>()
                    .map_err(|_| "--slippage-bps must be an integer")?;
                common::set_once(&mut slippage_bps, flag, parsed)?;
            }
            "--max-clock-skew-ms" => {
                let value = pm_args::next_utf8_value(inline, &mut iter, flag)?;
                common::set_once(
                    &mut max_clock_skew_ms,
                    flag,
                    pm_args::parse_u64_flag(&value, flag)?,
                )?;
            }
            "--state-dir" => {
                let value = pm_args::next_utf8_value(inline, &mut iter, flag)?;
                common::set_once(&mut state_dir, flag, PathBuf::from(value))?;
            }
            "--max-ticks" => {
                let value = pm_args::next_utf8_value(inline, &mut iter, flag)?;
                let n = pm_args::parse_u64_flag(&value, flag)?;
                if n == 0 {
                    return Err("--max-ticks must be >= 1".to_owned());
                }
                common::set_once(&mut max_ticks, flag, n)?;
            }
            _ => return Err(format!("unknown argument: {flag}")),
        }
    }

    let shared = pm_common.resolve(pm_args::PmDefaults {
        symbols: Some("BTCUSDT,ETHUSDT,SOLUSDT"),
        initial_usdt_whole: Some(20_000),
        missing_strategy_note: "silent strategy defaults are forbidden",
    })?;
    let provenance = match (passing_report, allow_unverified) {
        (Some(_), true) => {
            return Err("cannot pass both --from-passing-report and --allow-unverified".to_owned());
        }
        (Some(path), false) => ProvenanceArg::PassingReport(path),
        (None, true) => ProvenanceArg::UnverifiedManual,
        (None, false) => {
            return Err(
                "missing provenance: pass --from-passing-report <report.json> (gate PASS required) or --allow-unverified"
                    .to_owned(),
            );
        }
    };

    let poll_interval_sec = poll_interval_sec.unwrap_or(5);
    let heartbeat_timeout_sec = heartbeat_timeout_sec.unwrap_or(15);
    let slippage_bps = slippage_bps.unwrap_or(2);
    let max_clock_skew_ms = max_clock_skew_ms.unwrap_or(500);

    if poll_interval_sec == 0 {
        return Err("--poll-interval-sec must be >= 1".to_owned());
    }
    if heartbeat_timeout_sec == 0 {
        return Err("--heartbeat-timeout-sec must be >= 1".to_owned());
    }
    if slippage_bps < 0 {
        return Err("--slippage-bps must be >= 0".to_owned());
    }
    let slippage_ticks = slippage_bps
        .checked_mul(10_000)
        .ok_or_else(|| "--slippage-bps overflow".to_owned())?;

    Ok(CliConfig {
        symbols: shared.symbols,
        initial_usdt: shared.initial_usdt,
        strategy: shared.strategy,
        provenance,
        poll_interval_sec,
        heartbeat_timeout_sec,
        taker_slippage: Ratio::from_ticks(slippage_ticks),
        max_clock_skew_ms,
        state_dir,
        max_ticks,
    })
}

fn resolve_state_dir(explicit: Option<PathBuf>, home: Option<OsString>) -> PathBuf {
    match explicit {
        Some(path) => path,
        None => match home {
            Some(home) => PathBuf::from(home).join(".local/state/parangsae/paper-live"),
            None => PathBuf::from("./paper-live-state"),
        },
    }
}

fn now_utc_ms() -> Result<u64, String> {
    let dur = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_err(|err| format!("system clock before unix epoch: {err}"))?;
    u64::try_from(dur.as_millis()).map_err(|_| "system clock millis overflow".to_owned())
}

fn elapsed_mono(start: Instant) -> Mono {
    let us = u64::try_from(start.elapsed().as_micros()).unwrap_or(u64::MAX);
    Mono::from_micros(us)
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

fn preflight_check(client: &Client, max_clock_skew_ms: u64) -> Result<(), String> {
    for url in [
        format!("{SPOT_BASE}/api/v3/time"),
        format!("{FAPI_BASE}/fapi/v1/time"),
    ] {
        let body = get_public_text(client, &url)?;
        let server_ms = parse_server_time_ms(&body)?;
        let local_ms = now_utc_ms()?;
        let skew = local_ms.abs_diff(server_ms);
        if skew > max_clock_skew_ms {
            return Err(format!(
                "clock skew {skew} ms on {url} exceeds {max_clock_skew_ms} ms budget"
            ));
        }
    }
    Ok(())
}

fn fetch_live_quotes(
    client: &Client,
    symbols: &BTreeSet<Symbol>,
) -> Result<BTreeMap<Symbol, LiveQuote>, String> {
    let mut spot_lookup: BTreeMap<Symbol, Symbol> = BTreeMap::new();
    let mut spot_symbols = BTreeSet::new();
    for sym in symbols {
        let rule = default_paper_rule(sym)
            .map_err(|err| format!("whitelist error: {err}"))?
            .ok_or_else(|| format!("{sym} is not in PM large-cap or TS-PM2-r2 whitelist"))?;
        let spot_sym = rule.spot_symbol().as_symbol().clone();
        spot_symbols.insert(spot_sym.clone());
        spot_lookup.insert(sym.clone(), spot_sym);
    }

    let spot_body = get_public_text(client, &format!("{SPOT_BASE}/api/v3/ticker/bookTicker"))?;
    let perp_body = get_public_text(client, &format!("{FAPI_BASE}/fapi/v1/ticker/bookTicker"))?;
    let prem_body = get_public_text(client, &format!("{FAPI_BASE}/fapi/v1/premiumIndex"))?;

    let spot_map = parse_book_tickers(&spot_body, &spot_symbols)?;
    let perp_map = parse_book_tickers(&perp_body, symbols)?;
    let prem_map = parse_premium_index(&prem_body, symbols)?;

    let mut out = BTreeMap::new();
    for sym in symbols {
        let spot_sym = &spot_lookup[sym];
        let &(spot_bid, spot_ask) = spot_map
            .get(spot_sym)
            .ok_or_else(|| format!("missing spot bookTicker for {spot_sym} (pair {sym})"))?;
        let &(perp_bid, perp_ask) = perp_map
            .get(sym)
            .ok_or_else(|| format!("missing perp bookTicker for {sym}"))?;
        let prem = prem_map
            .get(sym)
            .ok_or_else(|| format!("missing premiumIndex for {sym}"))?;
        out.insert(
            sym.clone(),
            LiveQuote {
                spot_bid,
                spot_ask,
                perp_bid,
                perp_ask,
                mark_price: prem.mark_price,
                index_price: prem.index_price,
                last_funding_rate: prem.last_funding_rate,
                next_funding_time_ms: prem.next_funding_time_ms,
            },
        );
    }
    Ok(out)
}

fn fetch_funding_history(
    client: &Client,
    symbols: &[Symbol],
    limit: u32,
) -> Result<BTreeMap<Symbol, Vec<FundingStamp>>, String> {
    let mut out = BTreeMap::new();
    for sym in symbols {
        let url = format!("{FAPI_BASE}/fapi/v1/fundingRate?symbol={sym}&limit={limit}");
        let body = get_public_text(client, &url)?;
        let rows = parse_funding_history(&body, sym)?;
        out.insert(sym.clone(), rows);
    }
    Ok(out)
}

fn scan_rotated_shadow_wal(bytes: &[u8], first_seq: u64) -> Result<(u64, usize), String> {
    let mut offset = 0usize;
    let mut expected_seq = first_seq;
    while offset < bytes.len() {
        let remaining = &bytes[offset..];
        let magic_len = remaining.len().min(SHADOW_WAL_MAGIC.len());
        if remaining[..magic_len] != SHADOW_WAL_MAGIC[..magic_len] {
            return Err(format!(
                "corrupt wal at seq {expected_seq}: invalid frame magic"
            ));
        }
        if remaining.len() >= 12 {
            let seq_bytes: [u8; 8] = remaining[4..12]
                .try_into()
                .map_err(|_| format!("corrupt wal at seq {expected_seq}: invalid seq"))?;
            let seq = u64::from_le_bytes(seq_bytes);
            if seq != expected_seq {
                return Err(format!(
                    "corrupt wal at seq {expected_seq}: nonconsecutive frame sequence {seq}"
                ));
            }
        }
        if remaining.len() < SHADOW_FRAME_HEADER_LEN {
            break;
        }
        let len_bytes: [u8; 4] = remaining[12..16]
            .try_into()
            .map_err(|_| format!("corrupt wal at seq {expected_seq}: invalid payload length"))?;
        let payload_len = usize::try_from(u32::from_le_bytes(len_bytes))
            .map_err(|_| format!("corrupt wal at seq {expected_seq}: payload length overflow"))?;
        if payload_len == 0 {
            return Err(format!(
                "corrupt wal at seq {expected_seq}: empty frame payload"
            ));
        }
        let frame_len = SHADOW_FRAME_OVERHEAD
            .checked_add(payload_len)
            .ok_or_else(|| format!("corrupt wal at seq {expected_seq}: frame size overflow"))?;
        if frame_len > MAX_SHADOW_FRAME_BYTES {
            return Err(format!(
                "corrupt wal at seq {expected_seq}: frame exceeds maximum size"
            ));
        }
        if remaining.len() < frame_len {
            break;
        }
        let payload_end = SHADOW_FRAME_HEADER_LEN + payload_len;
        let checksum_end = payload_end + SHADOW_FRAME_CHECKSUM_LEN;
        if &remaining[checksum_end..frame_len] != SHADOW_WAL_END {
            return Err(format!(
                "corrupt wal at seq {expected_seq}: invalid frame end sentinel"
            ));
        }
        let expected_digest = Sha256::digest(&remaining[..payload_end]);
        if expected_digest.as_slice() != &remaining[payload_end..checksum_end] {
            return Err(format!(
                "corrupt wal at seq {expected_seq}: checksum mismatch"
            ));
        }
        let _: ShadowJournalRecord =
            serde_json::from_slice(&remaining[SHADOW_FRAME_HEADER_LEN..payload_end])
                .map_err(|_| format!("corrupt wal at seq {expected_seq}: corrupt JSON payload"))?;
        offset += frame_len;
        expected_seq = expected_seq
            .checked_add(1)
            .ok_or_else(|| "corrupt wal: sequence overflow".to_owned())?;
    }
    Ok((expected_seq, offset))
}

fn prepare_wal(wal_path: &Path) -> Result<u64, String> {
    if !wal_path.exists() {
        return Ok(0);
    }
    let bytes = fs::read(wal_path).map_err(|err| format!("read wal: {err}"))?;
    let (next_seq, valid_bytes) = if bytes.len() >= 12 && &bytes[..4] == SHADOW_WAL_MAGIC {
        let first_seq_bytes: [u8; 8] = bytes[4..12]
            .try_into()
            .map_err(|_| "corrupt wal: invalid sequence header".to_owned())?;
        let first_seq = u64::from_le_bytes(first_seq_bytes);
        if first_seq == 0 {
            let (records, valid) =
                decode_shadow_frames(&bytes).map_err(|err| format!("corrupt wal: {err}"))?;
            (u64::try_from(records.len()).unwrap_or(0), valid)
        } else {
            scan_rotated_shadow_wal(&bytes, first_seq)?
        }
    } else {
        let (records, valid) =
            decode_shadow_frames(&bytes).map_err(|err| format!("corrupt wal: {err}"))?;
        (u64::try_from(records.len()).unwrap_or(0), valid)
    };
    if valid_bytes < bytes.len() {
        fs::write(wal_path, &bytes[..valid_bytes])
            .map_err(|err| format!("truncate torn wal tail: {err}"))?;
    }
    Ok(next_seq)
}

fn flush_drained_trace(
    session: &mut PmPaperSession,
    trace_sink: &AsyncWalSink,
) -> Result<(), String> {
    let lines = session.drain_trace_jsonl()?;
    if lines.is_empty() {
        return Ok(());
    }
    for line in &lines {
        trace_sink
            .write_line(line)
            .map_err(|err| format!("write trace: {err}"))?;
    }
    trace_sink
        .flush()
        .map_err(|err| format!("flush trace: {err}"))?;
    Ok(())
}

fn write_atomic(path: &Path, content: &str) -> Result<(), String> {
    let tmp = path.with_extension("tmp");
    fs::write(&tmp, content).map_err(|err| format!("write {}: {err}", tmp.display()))?;
    fs::rename(&tmp, path).map_err(|err| format!("rename {}: {err}", path.display()))?;
    Ok(())
}

fn run(cli: CliConfig, state_dir: &Path) -> Result<(), String> {
    let strategy = cli.strategy;
    let mut costs = PmCostModel::headline();
    costs.taker_slippage = cli.taker_slippage;
    let provenance = match &cli.provenance {
        ProvenanceArg::PassingReport(path) => {
            let body = fs::read_to_string(path)
                .map_err(|err| format!("read --from-passing-report {}: {err}", path.display()))?;
            StrategyProvenance::verify_with_costs(&body, &strategy, &costs, &cli.symbols)?
        }
        ProvenanceArg::UnverifiedManual => StrategyProvenance::UnverifiedManual,
    };

    fs::create_dir_all(state_dir)
        .map_err(|err| format!("create state dir {}: {err}", state_dir.display()))?;

    let wal_path = state_dir.join("shadow.wal");
    let paper_wal_path = state_dir.join("paper.wal");
    let telemetry_path = state_dir.join("telemetry.jsonl");
    let status_path = state_dir.join("latest-status.json");
    let trace_path = state_dir.join("trace.jsonl");
    let heartbeat_path = state_dir.join("heartbeat.epoch");

    let mut wal_seq = prepare_wal(&wal_path)?;

    let client = Client::builder()
        .timeout(Duration::from_secs(8))
        .user_agent("parangsae-pm-paper-live/0.1")
        .build()
        .map_err(|err| format!("http client: {err}"))?;

    preflight_check(&client, cli.max_clock_skew_ms)?;

    let symbol_set: BTreeSet<Symbol> = cli.symbols.iter().cloned().collect();
    let paper_cfg = PmPaperConfig {
        symbols: cli.symbols.clone(),
        initial_usdt: cli.initial_usdt,
        strategy,
        costs,
        heartbeat_timeout_us: cli.heartbeat_timeout_sec.saturating_mul(1_000_000),
        provenance: provenance.clone(),
    };

    let start = Instant::now();
    let has_paper_wal = paper_wal_path.exists()
        && fs::metadata(&paper_wal_path)
            .map_err(|err| format!("stat {}: {err}", paper_wal_path.display()))?
            .len()
            > 0;
    let (mut session, mono_base_us, mut paper_wal_seq) = if has_paper_wal {
        let mut recovered = PmPaperSession::recover_from_wal_file(paper_cfg, &paper_wal_path)?;
        recovered.clear_trace();
        let base_mono = recovered.last_mono().micros().saturating_add(1);
        let next_seq = recovered.wal_next_seq();
        println!(
            "pm_paper_live recovered paper.wal: replayed_frames={next_seq} resume_mono_us={base_mono}"
        );
        (recovered, base_mono, next_seq)
    } else {
        let initial_quotes = fetch_live_quotes(&client, &symbol_set)?;
        let initial_funding = fetch_funding_history(&client, &cli.symbols, 30)?;
        let init_mono = elapsed_mono(start);
        let init_utc_ms = now_utc_ms()?;
        let init_line = PmPaperSession::encode_wal_init(
            &initial_quotes,
            &initial_funding,
            init_mono,
            init_utc_ms,
        )?;
        let fresh = PmPaperSession::new(
            paper_cfg,
            &initial_quotes,
            initial_funding,
            init_mono,
            init_utc_ms,
        )?;
        let init_sink = AsyncWalSink::open(&paper_wal_path, AsyncWalConfig::durable_wal())
            .map_err(|err| format!("open paper wal: {err}"))?;
        init_sink
            .write_line(&init_line)
            .map_err(|err| format!("append paper wal: {err}"))?;
        init_sink
            .shutdown()
            .map_err(|err| format!("flush paper wal: {err}"))?;
        (fresh, 0u64, 1u64)
    };

    let paper_wal_sink = AsyncWalSink::open(&paper_wal_path, paper_wal_config())
        .map_err(|err| format!("open paper wal sink: {err}"))?;
    let shadow_wal_sink = AsyncWalSink::open(&wal_path, shadow_wal_config())
        .map_err(|err| format!("open shadow wal sink: {err}"))?;
    let telemetry_sink = AsyncWalSink::open(&telemetry_path, telemetry_wal_config())
        .map_err(|err| format!("open telemetry sink: {err}"))?;
    let trace_sink = AsyncWalSink::open(&trace_path, trace_wal_config())
        .map_err(|err| format!("open trace sink: {err}"))?;

    println!(
        "pm_paper_live started: prov={} symbols={} initial_usdt={} k_bps={} p={} h_min={}h poll={}s state_dir={}",
        provenance.label(),
        cli.symbols
            .iter()
            .map(Symbol::as_str)
            .collect::<Vec<_>>()
            .join(","),
        cli.initial_usdt.0 / pm_args::USDT_SCALE_I64,
        strategy.entry_cost_multiple_bps,
        strategy.negative_exit_persistence,
        strategy.min_hold_hours,
        cli.poll_interval_sec,
        state_dir.display()
    );

    let mut tick: u64 = 0;
    let mut last_print_sec: u64 = 0;
    let mut funding_refresh_errors: u64 = 0;
    let empty_funding: BTreeMap<Symbol, Vec<FundingStamp>> = BTreeMap::new();

    loop {
        tick = tick.saturating_add(1);
        let mono = Mono::from_micros(mono_base_us.saturating_add(elapsed_mono(start).micros()));
        let utc_ms = now_utc_ms()?;

        let quotes_res = fetch_live_quotes(&client, &symbol_set);
        let funding_map = if tick == 1 || tick.is_multiple_of(FUNDING_REFRESH_TICKS) {
            match fetch_funding_history(&client, &cli.symbols, 5) {
                Ok(map) => map,
                Err(err) => {
                    funding_refresh_errors = funding_refresh_errors.saturating_add(1);
                    eprintln!(
                        "[WARN tick={tick} utc_ms={utc_ms} funding_errors={funding_refresh_errors}] funding history refresh failed: {err}"
                    );
                    empty_funding.clone()
                }
            }
        } else {
            empty_funding.clone()
        };

        match quotes_res {
            Ok(quotes) => {
                let outcome = session.on_poll(&quotes, &funding_map, mono, utc_ms)?;
                if PmPaperSession::should_persist_paper_wal_poll(tick, &outcome, &funding_map) {
                    let wal_line = PmPaperSession::encode_wal_poll(
                        paper_wal_seq,
                        &quotes,
                        &funding_map,
                        mono,
                        utc_ms,
                    )?;
                    paper_wal_sink
                        .write_line(&wal_line)
                        .map_err(|err| format!("write paper wal: {err}"))?;
                    paper_wal_sink
                        .flush()
                        .map_err(|err| format!("flush paper wal: {err}"))?;
                    paper_wal_seq = paper_wal_seq.saturating_add(1);
                }
                for record in &outcome.wal_records {
                    let frame = encode_shadow_frame(wal_seq, record)
                        .map_err(|err| format!("encode wal frame: {err}"))?;
                    shadow_wal_sink
                        .write_bytes(frame)
                        .map_err(|err| format!("write wal frame: {err}"))?;
                    wal_seq = wal_seq.saturating_add(1);
                }
                if !outcome.wal_records.is_empty() {
                    shadow_wal_sink
                        .flush()
                        .map_err(|err| format!("flush shadow wal: {err}"))?;
                }

                let status_json = outcome.status.to_json_string();
                write_atomic(&status_path, &format!("{status_json}\n"))?;
                let _ = telemetry_sink
                    .try_write_line(&status_json)
                    .map_err(|err| format!("write telemetry: {err}"))?;
                write_atomic(&heartbeat_path, &format!("{}\n", utc_ms / 1_000))?;

                if tick == 1 || tick.is_multiple_of(12) || !outcome.events.is_empty() {
                    flush_drained_trace(&mut session, &trace_sink)?;
                }

                for ev in &outcome.events {
                    println!("[EVENT utc_ms={utc_ms}] {ev}");
                }
                let elapsed_sec = start.elapsed().as_secs();
                if tick == 1
                    || !outcome.events.is_empty()
                    || elapsed_sec.saturating_sub(last_print_sec) >= 60
                    || cli.max_ticks.is_some_and(|max| tick >= max)
                {
                    println!("{}", outcome.status.format_human_line());
                    last_print_sec = elapsed_sec;
                }
            }
            Err(err) => {
                eprintln!("[WARN tick={tick} utc_ms={utc_ms}] feed error: {err}");
                let (halted_now, status) = session.on_feed_error(mono, utc_ms)?;
                if halted_now {
                    let wal_line =
                        PmPaperSession::encode_wal_feed_error(paper_wal_seq, mono, utc_ms)?;
                    paper_wal_sink
                        .write_line(&wal_line)
                        .map_err(|err| format!("write paper wal: {err}"))?;
                    paper_wal_sink
                        .flush()
                        .map_err(|err| format!("flush paper wal: {err}"))?;
                    paper_wal_seq = paper_wal_seq.saturating_add(1);
                }
                let status_json = status.to_json_string();
                write_atomic(&status_path, &format!("{status_json}\n"))?;
                let _ = telemetry_sink
                    .try_write_line(&status_json)
                    .map_err(|err| format!("write telemetry: {err}"))?;
                if halted_now {
                    eprintln!(
                        "[CRITICAL utc_ms={utc_ms}] WATCHDOG HALT LATCHED (feed stale > {}s)",
                        cli.heartbeat_timeout_sec
                    );
                    flush_drained_trace(&mut session, &trace_sink)?;
                }
            }
        }

        if let Some(max) = cli.max_ticks {
            if tick >= max {
                flush_drained_trace(&mut session, &trace_sink)?;
                paper_wal_sink
                    .shutdown()
                    .map_err(|err| format!("shutdown paper wal: {err}"))?;
                shadow_wal_sink
                    .shutdown()
                    .map_err(|err| format!("shutdown shadow wal: {err}"))?;
                telemetry_sink
                    .shutdown()
                    .map_err(|err| format!("shutdown telemetry: {err}"))?;
                trace_sink
                    .shutdown()
                    .map_err(|err| format!("shutdown trace: {err}"))?;
                println!("pm_paper_live completed {tick} ticks cleanly.");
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
    let mut cli = match parse_args(args.into_iter()) {
        Ok(cfg) => cfg,
        Err(err) => {
            eprintln!("{err}\n{USAGE}");
            return ExitCode::FAILURE;
        }
    };
    let explicit_state_dir = cli.state_dir.take();
    let home = if explicit_state_dir.is_none() {
        std::env::var_os("HOME")
    } else {
        None
    };
    let state_dir = resolve_state_dir(explicit_state_dir, home);
    match run(cli, &state_dir) {
        Ok(()) => ExitCode::SUCCESS,
        Err(err) => {
            eprintln!("pm_paper_live failed: {err}");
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
    fn silent_strategy_defaults_and_missing_provenance_are_refused() {
        // Past mistake: launching with no strategy flags silently ran unverified k=1.0, p=3.
        assert!(parse_args(argv(&[])).is_err());
        assert!(parse_args(argv(&[
            "--entry-multiple-bps",
            "10000",
            "--exit-persistence",
            "3",
            "--min-hold-hours",
            "72",
        ]))
        .is_err());
        assert!(parse_args(argv(&[
            "--entry-multiple-bps",
            "10000",
            "--exit-persistence",
            "3",
            "--min-hold-hours",
            "72",
            "--allow-unverified",
            "--from-passing-report",
            "/tmp/report.json",
        ]))
        .is_err());

        let manual = parse_args(argv(&[
            "--entry-multiple-bps",
            "3500",
            "--exit-persistence",
            "6",
            "--min-hold-hours",
            "72",
            "--allow-unverified",
        ]))
        .unwrap();
        assert_eq!(manual.symbols.len(), 3);
        assert_eq!(manual.initial_usdt, Cash(20_000 * pm_args::USDT_SCALE_I64));
        assert_eq!(manual.provenance, ProvenanceArg::UnverifiedManual);
        assert_eq!(manual.state_dir, None);
    }

    #[test]
    fn zero_max_ticks_and_unknown_flag_are_refused() {
        assert!(parse_args(argv(&[
            "--entry-multiple-bps",
            "3500",
            "--exit-persistence",
            "6",
            "--min-hold-hours",
            "72",
            "--allow-unverified",
            "--max-ticks",
            "0",
        ]))
        .is_err());
        assert!(parse_args(argv(&["--unknown"])).is_err());
    }

    #[test]
    fn duplicate_flags_and_slippage_overflow_are_refused() {
        let base = [
            "--entry-multiple-bps",
            "3500",
            "--exit-persistence",
            "6",
            "--min-hold-hours",
            "72",
            "--allow-unverified",
        ];

        for extra in [
            vec!["--allow-unverified"],
            vec!["--symbols", "BTCUSDT", "--symbols", "ETHUSDT"],
            vec!["--slippage-bps", "2", "--slippage-bps", "3"],
            vec!["--state-dir", "/tmp/a", "--state-dir", "/tmp/b"],
            vec!["--slippage-bps", "9223372036854775807"],
        ] {
            let mut args = base.to_vec();
            args.extend(extra);
            assert!(parse_args(argv(&args)).is_err());
        }
    }

    #[test]
    fn state_dir_resolution_uses_explicit_or_home_or_fallback() {
        assert_eq!(
            resolve_state_dir(Some(PathBuf::from("/custom")), Some(OsString::from("/h"))),
            PathBuf::from("/custom")
        );
        assert_eq!(
            resolve_state_dir(None, Some(OsString::from("/home/tester"))),
            PathBuf::from("/home/tester/.local/state/parangsae/paper-live")
        );
        assert_eq!(
            resolve_state_dir(None, None),
            PathBuf::from("./paper-live-state")
        );
    }

    #[test]
    fn telemetry_sink_uses_bounded_rotation_without_changing_wal_defaults() {
        let cfg = telemetry_wal_config();
        assert_eq!(cfg.max_bytes, Some(16 * 1024 * 1024));
        assert_eq!(cfg.max_rotated_files, 3);
        assert_eq!(shadow_wal_config().max_bytes, Some(16 * 1024 * 1024));
        assert_eq!(shadow_wal_config().max_rotated_files, 3);
        assert_eq!(trace_wal_config().max_bytes, Some(16 * 1024 * 1024));
        assert_eq!(trace_wal_config().max_rotated_files, 3);
        assert!(paper_wal_config().sync_on_flush);
        assert_eq!(paper_wal_config().max_bytes, None);
        assert_eq!(AsyncWalConfig::paper_default().max_bytes, None);
        assert_eq!(AsyncWalConfig::paper_default().max_rotated_files, 0);
        assert_eq!(AsyncWalConfig::durable_wal().max_bytes, None);
        assert_eq!(AsyncWalConfig::durable_wal().max_rotated_files, 0);
    }

    #[test]
    fn prepare_wal_recovers_rotated_shadow_segment_and_truncates_torn_tail() {
        let dir = tempfile::tempdir().unwrap();
        let wal_path = dir.path().join("shadow.wal");
        let f100 = encode_shadow_frame(
            100,
            &ShadowJournalRecord::Heartbeat {
                now: Mono::from_micros(100),
            },
        )
        .unwrap();
        let f101 = encode_shadow_frame(
            101,
            &ShadowJournalRecord::Heartbeat {
                now: Mono::from_micros(200),
            },
        )
        .unwrap();
        let f102 = encode_shadow_frame(
            102,
            &ShadowJournalRecord::Heartbeat {
                now: Mono::from_micros(300),
            },
        )
        .unwrap();
        let mut rotated_with_torn_tail = Vec::new();
        rotated_with_torn_tail.extend_from_slice(&f100);
        rotated_with_torn_tail.extend_from_slice(&f101);
        rotated_with_torn_tail.extend_from_slice(&f102[..f102.len() / 2]);
        fs::write(&wal_path, &rotated_with_torn_tail).unwrap();

        let next_seq = prepare_wal(&wal_path).unwrap();
        assert_eq!(next_seq, 102);
        let truncated = fs::read(&wal_path).unwrap();
        assert_eq!(truncated.len(), f100.len() + f101.len());

        let mut corrupted = f100.clone();
        corrupted[SHADOW_FRAME_HEADER_LEN] ^= 0x01;
        fs::write(&wal_path, &corrupted).unwrap();
        assert!(prepare_wal(&wal_path).is_err());
    }
}
