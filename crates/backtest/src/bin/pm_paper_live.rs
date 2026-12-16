//! Live public-market paper trading runner for PM1 multi-symbol carry.
//!
//! Polls Binance Spot and USD-M public market endpoints (no API keys, no
//! signed endpoints, no order submission), feeds live quotes and funding into
//! `PmCarryEngine` via `PmPaperSession`, and persists `PMS1` binary WAL frames
//! plus JSONL telemetry to `--state-dir`.

#![forbid(unsafe_code)]
#![deny(clippy::float_arithmetic)]
#![deny(clippy::cast_precision_loss)]

use std::collections::{BTreeMap, BTreeSet};
use std::ffi::OsString;
use std::fs::{self, OpenOptions};
use std::io::Write;
use std::path::{Path, PathBuf};
use std::process::ExitCode;
use std::thread;
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

use parangsae_backtest::pm_carry::{
    parse_book_tickers, parse_funding_history, parse_premium_index, parse_server_time_ms,
    verify_passing_report_json, LiveQuote, PmCarryStrategyConfig, PmCostModel, PmPaperConfig,
    PmPaperSession, StrategyProvenance,
};
use parangsae_backtest::FundingStamp;
use parangsae_core::{Ratio, Symbol};
use parangsae_execution::papi::{decode_shadow_frames, encode_shadow_frame};
use parangsae_execution::Mono;
use parangsae_sim::Cash;
use reqwest::blocking::Client;

const SPOT_BASE: &str = "https://api.binance.com";
const FAPI_BASE: &str = "https://fapi.binance.com";
const SCALE_I64: i64 = 100_000_000;
const FUNDING_REFRESH_TICKS: u64 = 12;

const USAGE: &str =
    "pm_paper_live --entry-multiple-bps <N> --exit-persistence <N> --min-hold-hours <N> \
(--from-passing-report <report.json> | --allow-unverified) \
[--symbols BTCUSDT,ETHUSDT,SOLUSDT] [--initial-usdt 20000] [--min-entry-basis-bps 0] \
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
    entry_multiple_bps: u32,
    exit_persistence: u32,
    min_hold_hours: u32,
    provenance: ProvenanceArg,
    min_entry_basis_bps: i64,
    poll_interval_sec: u64,
    heartbeat_timeout_sec: u64,
    slippage_bps: i64,
    max_clock_skew_ms: u64,
    state_dir: PathBuf,
    max_ticks: Option<u64>,
}

fn parse_args(args: impl Iterator<Item = OsString>) -> Result<CliConfig, String> {
    let mut symbols_raw = "BTCUSDT,ETHUSDT,SOLUSDT".to_owned();
    let mut initial_usdt_whole: u64 = 20_000;
    let mut entry_multiple_bps: Option<u32> = None;
    let mut exit_persistence: Option<u32> = None;
    let mut min_hold_hours: Option<u32> = None;
    let mut passing_report: Option<PathBuf> = None;
    let mut allow_unverified = false;
    let mut min_entry_basis_bps: i64 = 0;
    let mut poll_interval_sec: u64 = 5;
    let mut heartbeat_timeout_sec: u64 = 15;
    let mut slippage_bps: i64 = 2;
    let mut max_clock_skew_ms: u64 = 500;
    let mut state_dir = default_state_dir();
    let mut max_ticks: Option<u64> = None;

    let mut iter = args;
    while let Some(flag) = iter.next() {
        let flag = flag.into_string().map_err(|_| "non-UTF-8 argument")?;
        let next_val =
            |it: &mut dyn Iterator<Item = OsString>, name: &str| -> Result<String, String> {
                it.next()
                    .ok_or_else(|| format!("missing value for {name}"))?
                    .into_string()
                    .map_err(|_| format!("non-UTF-8 value for {name}"))
            };
        match flag.as_str() {
            "--allow-unverified" => allow_unverified = true,
            "--from-passing-report" => {
                passing_report = Some(PathBuf::from(next_val(&mut iter, "--from-passing-report")?));
            }
            "--symbols" => symbols_raw = next_val(&mut iter, "--symbols")?,
            "--initial-usdt" => {
                initial_usdt_whole = next_val(&mut iter, "--initial-usdt")?
                    .parse()
                    .map_err(|_| "--initial-usdt must be an integer")?;
            }
            "--entry-multiple-bps" => {
                entry_multiple_bps = Some(
                    next_val(&mut iter, "--entry-multiple-bps")?
                        .parse()
                        .map_err(|_| "--entry-multiple-bps must be an integer")?,
                );
            }
            "--exit-persistence" => {
                exit_persistence = Some(
                    next_val(&mut iter, "--exit-persistence")?
                        .parse()
                        .map_err(|_| "--exit-persistence must be an integer")?,
                );
            }
            "--min-hold-hours" => {
                min_hold_hours = Some(
                    next_val(&mut iter, "--min-hold-hours")?
                        .parse()
                        .map_err(|_| "--min-hold-hours must be an integer")?,
                );
            }
            "--min-entry-basis-bps" => {
                min_entry_basis_bps = next_val(&mut iter, "--min-entry-basis-bps")?
                    .parse()
                    .map_err(|_| "--min-entry-basis-bps must be a signed integer")?;
            }
            "--poll-interval-sec" => {
                poll_interval_sec = next_val(&mut iter, "--poll-interval-sec")?
                    .parse()
                    .map_err(|_| "--poll-interval-sec must be an integer")?;
            }
            "--heartbeat-timeout-sec" => {
                heartbeat_timeout_sec = next_val(&mut iter, "--heartbeat-timeout-sec")?
                    .parse()
                    .map_err(|_| "--heartbeat-timeout-sec must be an integer")?;
            }
            "--slippage-bps" => {
                slippage_bps = next_val(&mut iter, "--slippage-bps")?
                    .parse()
                    .map_err(|_| "--slippage-bps must be an integer")?;
            }
            "--max-clock-skew-ms" => {
                max_clock_skew_ms = next_val(&mut iter, "--max-clock-skew-ms")?
                    .parse()
                    .map_err(|_| "--max-clock-skew-ms must be an integer")?;
            }
            "--state-dir" => {
                state_dir = PathBuf::from(next_val(&mut iter, "--state-dir")?);
            }
            "--max-ticks" => {
                let n: u64 = next_val(&mut iter, "--max-ticks")?
                    .parse()
                    .map_err(|_| "--max-ticks must be an integer")?;
                if n == 0 {
                    return Err("--max-ticks must be >= 1".to_owned());
                }
                max_ticks = Some(n);
            }
            _ => return Err(format!("unknown argument: {flag}")),
        }
    }

    let entry_multiple_bps = entry_multiple_bps.ok_or_else(|| {
        "missing --entry-multiple-bps (silent strategy defaults are forbidden)".to_owned()
    })?;
    let exit_persistence = exit_persistence.ok_or_else(|| {
        "missing --exit-persistence (silent strategy defaults are forbidden)".to_owned()
    })?;
    let min_hold_hours = min_hold_hours.ok_or_else(|| {
        "missing --min-hold-hours (silent strategy defaults are forbidden)".to_owned()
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

    if poll_interval_sec == 0 {
        return Err("--poll-interval-sec must be >= 1".to_owned());
    }
    if heartbeat_timeout_sec == 0 {
        return Err("--heartbeat-timeout-sec must be >= 1".to_owned());
    }
    if slippage_bps < 0 {
        return Err("--slippage-bps must be >= 0".to_owned());
    }
    let mut symbols = Vec::new();
    for raw in symbols_raw.split(',') {
        let trimmed = raw.trim();
        if trimmed.is_empty() {
            continue;
        }
        symbols.push(Symbol::new(trimmed).map_err(|err| format!("--symbols {trimmed}: {err}"))?);
    }
    if symbols.is_empty() {
        return Err("--symbols must list at least one symbol".to_owned());
    }
    let initial_ticks = i64::try_from(initial_usdt_whole)
        .ok()
        .and_then(|v| v.checked_mul(SCALE_I64))
        .ok_or("--initial-usdt overflow")?;

    Ok(CliConfig {
        symbols,
        initial_usdt: Cash(initial_ticks),
        entry_multiple_bps,
        exit_persistence,
        min_hold_hours,
        provenance,
        min_entry_basis_bps,
        poll_interval_sec,
        heartbeat_timeout_sec,
        slippage_bps,
        max_clock_skew_ms,
        state_dir,
        max_ticks,
    })
}

fn default_state_dir() -> PathBuf {
    match std::env::var_os("HOME") {
        Some(home) => PathBuf::from(home).join(".local/state/parangsae/paper-live"),
        None => PathBuf::from("./paper-live-state"),
    }
}

fn now_utc_ms() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .ok()
        .and_then(|d| u64::try_from(d.as_millis()).ok())
        .unwrap_or(0)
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
        let local_ms = now_utc_ms();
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
    let spot_body = get_public_text(client, &format!("{SPOT_BASE}/api/v3/ticker/bookTicker"))?;
    let perp_body = get_public_text(client, &format!("{FAPI_BASE}/fapi/v1/ticker/bookTicker"))?;
    let prem_body = get_public_text(client, &format!("{FAPI_BASE}/fapi/v1/premiumIndex"))?;

    let spot_map = parse_book_tickers(&spot_body, symbols)?;
    let perp_map = parse_book_tickers(&perp_body, symbols)?;
    let prem_map = parse_premium_index(&prem_body, symbols)?;

    let mut out = BTreeMap::new();
    for sym in symbols {
        let &(spot_bid, spot_ask) = spot_map
            .get(sym)
            .ok_or_else(|| format!("missing spot bookTicker for {sym}"))?;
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

fn prepare_wal(wal_path: &Path) -> Result<u64, String> {
    if !wal_path.exists() {
        return Ok(0);
    }
    let bytes = fs::read(wal_path).map_err(|err| format!("read wal: {err}"))?;
    let (records, valid_bytes) =
        decode_shadow_frames(&bytes).map_err(|err| format!("corrupt wal: {err}"))?;
    if valid_bytes < bytes.len() {
        fs::write(wal_path, &bytes[..valid_bytes])
            .map_err(|err| format!("truncate torn wal tail: {err}"))?;
    }
    Ok(u64::try_from(records.len()).unwrap_or(0))
}

fn write_atomic(path: &Path, content: &str) -> Result<(), String> {
    let tmp = path.with_extension("tmp");
    fs::write(&tmp, content).map_err(|err| format!("write {}: {err}", tmp.display()))?;
    fs::rename(&tmp, path).map_err(|err| format!("rename {}: {err}", path.display()))?;
    Ok(())
}

fn append_line(path: &Path, line: &str) -> Result<(), String> {
    let mut file = OpenOptions::new()
        .create(true)
        .append(true)
        .open(path)
        .map_err(|err| format!("open {}: {err}", path.display()))?;
    writeln!(file, "{line}").map_err(|err| format!("append {}: {err}", path.display()))?;
    Ok(())
}

fn run(cli: CliConfig) -> Result<(), String> {
    let strategy = PmCarryStrategyConfig::pm1(
        cli.entry_multiple_bps,
        cli.exit_persistence,
        cli.min_hold_hours,
    )
    .with_min_entry_basis_bps(cli.min_entry_basis_bps);
    let provenance = match &cli.provenance {
        ProvenanceArg::PassingReport(path) => {
            let body = fs::read_to_string(path)
                .map_err(|err| format!("read --from-passing-report {}: {err}", path.display()))?;
            verify_passing_report_json(&body, &strategy, &cli.symbols)?
        }
        ProvenanceArg::UnverifiedManual => StrategyProvenance::UnverifiedManual,
    };

    fs::create_dir_all(&cli.state_dir)
        .map_err(|err| format!("create state dir {}: {err}", cli.state_dir.display()))?;

    let wal_path = cli.state_dir.join("shadow.wal");
    let telemetry_path = cli.state_dir.join("telemetry.jsonl");
    let status_path = cli.state_dir.join("latest-status.json");
    let trace_path = cli.state_dir.join("trace.jsonl");
    let heartbeat_path = cli.state_dir.join("heartbeat.epoch");

    let mut wal_seq = prepare_wal(&wal_path)?;

    let client = Client::builder()
        .timeout(Duration::from_secs(8))
        .user_agent("parangsae-pm-paper-live/0.1")
        .build()
        .map_err(|err| format!("http client: {err}"))?;

    preflight_check(&client, cli.max_clock_skew_ms)?;

    let symbol_set: BTreeSet<Symbol> = cli.symbols.iter().cloned().collect();
    let initial_quotes = fetch_live_quotes(&client, &symbol_set)?;
    let initial_funding = fetch_funding_history(&client, &cli.symbols, 30)?;

    let mut costs = PmCostModel::headline();
    costs.taker_slippage = Ratio::from_ticks(cli.slippage_bps * 10_000);
    let paper_cfg = PmPaperConfig {
        symbols: cli.symbols.clone(),
        initial_usdt: cli.initial_usdt,
        strategy,
        costs,
        heartbeat_timeout_us: cli.heartbeat_timeout_sec.saturating_mul(1_000_000),
        provenance: provenance.clone(),
    };

    let start = Instant::now();
    let init_utc_ms = now_utc_ms();
    let mut session = PmPaperSession::new(
        paper_cfg,
        &initial_quotes,
        initial_funding,
        elapsed_mono(start),
        init_utc_ms,
    )?;

    println!(
        "pm_paper_live started: prov={} symbols={} initial_usdt={} k_bps={} p={} h_min={}h poll={}s state_dir={}",
        provenance.label(),
        cli.symbols
            .iter()
            .map(Symbol::as_str)
            .collect::<Vec<_>>()
            .join(","),
        cli.initial_usdt.0 / SCALE_I64,
        cli.entry_multiple_bps,
        cli.exit_persistence,
        cli.min_hold_hours,
        cli.poll_interval_sec,
        cli.state_dir.display()
    );

    let mut tick: u64 = 0;
    let mut last_print_sec: u64 = 0;
    let empty_funding: BTreeMap<Symbol, Vec<FundingStamp>> = BTreeMap::new();

    loop {
        tick = tick.saturating_add(1);
        let mono = elapsed_mono(start);
        let utc_ms = now_utc_ms();

        let quotes_res = fetch_live_quotes(&client, &symbol_set);
        let funding_map = if tick == 1 || tick.is_multiple_of(FUNDING_REFRESH_TICKS) {
            fetch_funding_history(&client, &cli.symbols, 5).unwrap_or_default()
        } else {
            empty_funding.clone()
        };

        match quotes_res {
            Ok(quotes) => {
                let outcome = session.on_poll(&quotes, &funding_map, mono, utc_ms)?;
                let mut wal_file = OpenOptions::new()
                    .create(true)
                    .append(true)
                    .open(&wal_path)
                    .map_err(|err| format!("open wal: {err}"))?;
                for record in &outcome.wal_records {
                    let frame = encode_shadow_frame(wal_seq, record)
                        .map_err(|err| format!("encode wal frame: {err}"))?;
                    wal_file
                        .write_all(&frame)
                        .map_err(|err| format!("write wal frame: {err}"))?;
                    wal_seq = wal_seq.saturating_add(1);
                }
                wal_file
                    .flush()
                    .map_err(|err| format!("flush wal: {err}"))?;

                let status_json = outcome.status.to_json_string();
                write_atomic(&status_path, &format!("{status_json}\n"))?;
                append_line(&telemetry_path, &status_json)?;
                write_atomic(&heartbeat_path, &format!("{}\n", utc_ms / 1_000))?;

                if tick == 1 || tick.is_multiple_of(12) || !outcome.events.is_empty() {
                    let trace = session.export_trace_jsonl()?;
                    write_atomic(&trace_path, &trace)?;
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
                let status_json = status.to_json_string();
                write_atomic(&status_path, &format!("{status_json}\n"))?;
                append_line(&telemetry_path, &status_json)?;
                if halted_now {
                    eprintln!(
                        "[CRITICAL utc_ms={utc_ms}] WATCHDOG HALT LATCHED (feed stale > {}s)",
                        cli.heartbeat_timeout_sec
                    );
                    let trace = session.export_trace_jsonl()?;
                    write_atomic(&trace_path, &trace)?;
                }
            }
        }

        if let Some(max) = cli.max_ticks {
            if tick >= max {
                let trace = session.export_trace_jsonl()?;
                write_atomic(&trace_path, &trace)?;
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
        assert_eq!(manual.initial_usdt, Cash(20_000 * SCALE_I64));
        assert_eq!(manual.provenance, ProvenanceArg::UnverifiedManual);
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
}
