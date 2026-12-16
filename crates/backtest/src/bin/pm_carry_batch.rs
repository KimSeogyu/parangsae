//! PM1 multi-symbol carry backtest, one config per invocation.
//!
//! Writes `RunStarted` before reading data and `RunFinished` or `RunAborted`
//! after. A `--to` at or after 2025-10-01 is refused unless
//! `--unlock-holdout` is passed.

#![forbid(unsafe_code)]
#![deny(clippy::float_arithmetic)]
#![deny(clippy::cast_precision_loss)]

use std::collections::BTreeMap;
use std::ffi::OsString;
use std::path::PathBuf;
use std::process::ExitCode;

use parangsae_backtest::pm_carry::{
    run_pm_batch, PmBatchRequest, PmCarryStrategyConfig, PmGatePolicy, PmOverlay,
};
use parangsae_backtest::UtcDate;
use parangsae_core::Symbol;
use parangsae_sim::Cash;

const USAGE: &str = "pm_carry_batch --symbols BTCUSDT,ETHUSDT,SOLUSDT [--warmup-from YYYY-MM-DD] \
--from YYYY-MM-DD --to YYYY-MM-DD \
--data-dir <root> --prereg <file> --trials-log <trials.jsonl> --out-dir <dir> \
--entry-multiple-bps <10000|15000|20000> --exit-persistence <1|3> --min-hold-hours <24|72> \
--initial-usdt <integer> --attempt <integer> \
[--min-entry-basis-bps <signed-int>] [--mark-absence-csv <csv>] [--overlay <[dataset=]path[@sha256]>]... [--stress] [--unlock-holdout]";

#[derive(Default)]
struct Args {
    symbols: Option<String>,
    warmup_from: Option<String>,
    from: Option<String>,
    to: Option<String>,
    data_dir: Option<String>,
    prereg: Option<String>,
    trials_log: Option<String>,
    out_dir: Option<String>,
    entry_multiple_bps: Option<String>,
    exit_persistence: Option<String>,
    min_hold_hours: Option<String>,
    min_entry_basis_bps: Option<String>,
    initial_usdt: Option<String>,
    attempt: Option<String>,
    mark_absence_csv: Option<String>,
    overlays: Vec<String>,
    stress: bool,
    unlock_holdout: bool,
}

fn parse_overlay(spec: &str) -> Result<PmOverlay, String> {
    let (dataset, rest) = match spec.split_once('=') {
        Some((ds, rest)) => (ds.to_owned(), rest),
        None => {
            let inferred = if spec.contains("mark-price-kline") {
                "mark-price-kline"
            } else if spec.contains("um-kline") {
                "um-kline"
            } else {
                return Err(format!(
                    "--overlay {spec}: pass <dataset>=<path> (um-kline or mark-price-kline)"
                ));
            };
            (inferred.to_owned(), spec)
        }
    };
    if dataset != "um-kline" && dataset != "mark-price-kline" {
        return Err(format!(
            "--overlay {spec}: unsupported dataset {dataset} (expected um-kline or mark-price-kline)"
        ));
    }
    let (path_str, sha256) = match rest.rsplit_once('@') {
        Some((path_part, hex)) if hex.len() == 64 && hex.bytes().all(|b| b.is_ascii_hexdigit()) => {
            (path_part, Some(parse_sha256_hex(hex)?))
        }
        _ => (rest, None),
    };
    if path_str.is_empty() {
        return Err(format!("--overlay {spec}: missing path"));
    }
    Ok(PmOverlay {
        dataset,
        path: PathBuf::from(path_str),
        sha256,
    })
}

fn parse_sha256_hex(hex: &str) -> Result<[u8; 32], String> {
    let bytes = hex.as_bytes();
    if bytes.len() != 64 {
        return Err(format!("sha256 must be 64 hex chars, got {}", bytes.len()));
    }
    let mut out = [0u8; 32];
    for (slot, pair) in out.iter_mut().zip(bytes.as_chunks::<2>().0) {
        let text = std::str::from_utf8(pair).map_err(|_| "sha256 is not UTF-8")?;
        *slot =
            u8::from_str_radix(text, 16).map_err(|_| format!("invalid hex in sha256: {hex}"))?;
    }
    Ok(out)
}

fn parse(args: impl Iterator<Item = OsString>) -> Result<PmBatchRequest, String> {
    let mut raw = Args::default();
    let mut args = args;
    while let Some(flag) = args.next() {
        let flag = flag.into_string().map_err(|_| "argument is not UTF-8")?;
        let slot = match flag.as_str() {
            "--stress" => {
                raw.stress = true;
                continue;
            }
            "--unlock-holdout" => {
                raw.unlock_holdout = true;
                continue;
            }
            "--overlay" => {
                let value = args
                    .next()
                    .ok_or_else(|| format!("missing value: {flag}"))?
                    .into_string()
                    .map_err(|_| format!("{flag} value is not UTF-8"))?;
                raw.overlays.push(value);
                continue;
            }
            "--symbols" => &mut raw.symbols,
            "--warmup-from" => &mut raw.warmup_from,
            "--from" => &mut raw.from,
            "--to" => &mut raw.to,
            "--data-dir" => &mut raw.data_dir,
            "--prereg" => &mut raw.prereg,
            "--trials-log" => &mut raw.trials_log,
            "--out-dir" => &mut raw.out_dir,
            "--entry-multiple-bps" => &mut raw.entry_multiple_bps,
            "--exit-persistence" => &mut raw.exit_persistence,
            "--min-hold-hours" => &mut raw.min_hold_hours,
            "--min-entry-basis-bps" => &mut raw.min_entry_basis_bps,
            "--initial-usdt" => &mut raw.initial_usdt,
            "--attempt" => &mut raw.attempt,
            "--mark-absence-csv" => &mut raw.mark_absence_csv,
            _ => return Err(format!("unknown argument: {flag}")),
        };
        let value = args
            .next()
            .ok_or_else(|| format!("missing value: {flag}"))?
            .into_string()
            .map_err(|_| format!("{flag} value is not UTF-8"))?;
        if slot.replace(value).is_some() {
            return Err(format!("duplicate argument: {flag}"));
        }
    }
    let need = |value: Option<String>, flag: &str| value.ok_or(format!("missing {flag}"));
    let date = |value: Option<String>, flag: &str| {
        let text = need(value, flag)?;
        UtcDate::parse(&text).ok_or(format!("{flag} is not YYYY-MM-DD"))
    };
    let int = |value: Option<String>, flag: &str| {
        need(value, flag)?
            .parse::<u64>()
            .map_err(|_| format!("{flag} is not an unsigned integer"))
    };
    let small = |value: Option<String>, flag: &str| {
        u32::try_from(int(value, flag)?).map_err(|_| format!("{flag} is too large"))
    };
    let mut symbols = Vec::new();
    for name in need(raw.symbols, "--symbols")?.split(',') {
        symbols.push(Symbol::new(name).map_err(|err| format!("--symbols {name}: {err}"))?);
    }
    let warmup_from = match raw.warmup_from {
        Some(text) => Some(
            UtcDate::parse(&text).ok_or_else(|| "--warmup-from is not YYYY-MM-DD".to_owned())?,
        ),
        None => None,
    };
    let mut overlays = Vec::with_capacity(raw.overlays.len());
    for spec in &raw.overlays {
        overlays.push(parse_overlay(spec)?);
    }
    let min_entry_basis_bps = match raw.min_entry_basis_bps {
        Some(text) => text
            .parse::<i64>()
            .map_err(|_| "--min-entry-basis-bps is not a signed integer".to_owned())?,
        None => 0,
    };
    let usdt = i64::try_from(int(raw.initial_usdt, "--initial-usdt")?)
        .ok()
        .and_then(|value| value.checked_mul(100_000_000))
        .ok_or("--initial-usdt is too large")?;
    Ok(PmBatchRequest {
        symbols,
        warmup_from,
        from: date(raw.from, "--from")?,
        to: date(raw.to, "--to")?,
        data_dir: PathBuf::from(need(raw.data_dir, "--data-dir")?),
        prereg: PathBuf::from(need(raw.prereg, "--prereg")?),
        trials_log: PathBuf::from(need(raw.trials_log, "--trials-log")?),
        out_dir: PathBuf::from(need(raw.out_dir, "--out-dir")?),
        stress: raw.stress,
        unlock_holdout: raw.unlock_holdout,
        strategy: PmCarryStrategyConfig::pm1(
            small(raw.entry_multiple_bps, "--entry-multiple-bps")?,
            small(raw.exit_persistence, "--exit-persistence")?,
            small(raw.min_hold_hours, "--min-hold-hours")?,
        )
        .with_min_entry_basis_bps(min_entry_basis_bps),
        initial_usdt: Cash(usdt),
        attempt: int(raw.attempt, "--attempt")?,
        mark_absence_csv: raw.mark_absence_csv.map(PathBuf::from),
        mark_absences: BTreeMap::new(),
        venue_mark_absences: Vec::new(),
        overlays,
    })
}

fn main() -> ExitCode {
    let args: Vec<OsString> = std::env::args_os().skip(1).collect();
    if args.len() == 1 && args[0] == "--help" {
        println!("{USAGE}");
        return ExitCode::SUCCESS;
    }
    let request = match parse(args.into_iter()) {
        Ok(request) => request,
        Err(error) => {
            eprintln!("{error}\n{USAGE}");
            return ExitCode::FAILURE;
        }
    };
    match run_pm_batch(&request) {
        Ok(outcome) => {
            let verdict = outcome
                .report
                .evaluate_gates(&PmGatePolicy::prereg_dev_headline());
            println!(
                "{} {} {} {}",
                outcome.run_id,
                outcome.digest,
                outcome.report_path.display(),
                verdict
            );
            ExitCode::SUCCESS
        }
        Err(error) => {
            eprintln!("{error}");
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

    const FULL: [&str; 24] = [
        "--symbols",
        "BTCUSDT,ETHUSDT,SOLUSDT",
        "--from",
        "2021-01-01",
        "--to",
        "2025-09-30",
        "--data-dir",
        "/data",
        "--prereg",
        "/p.md",
        "--trials-log",
        "/t.jsonl",
        "--out-dir",
        "/out",
        "--entry-multiple-bps",
        "15000",
        "--exit-persistence",
        "3",
        "--min-hold-hours",
        "24",
        "--initial-usdt",
        "20000",
        "--attempt",
        "0",
    ];

    #[test]
    fn every_value_reaches_the_request_and_flags_default_off() {
        let request = parse(argv(&FULL)).unwrap();
        assert_eq!(request.symbols.len(), 3);
        assert_eq!(request.warmup_from, None);
        assert_eq!(request.to, UtcDate::parse("2025-09-30").unwrap());
        assert_eq!(request.strategy, PmCarryStrategyConfig::pm1(15_000, 3, 24));
        assert_eq!(request.initial_usdt, Cash(2_000_000_000_000));
        assert!(request.mark_absence_csv.is_none());
        assert!(request.overlays.is_empty());
        assert!(!request.stress && !request.unlock_holdout);
        let mut flagged = FULL.to_vec();
        flagged.extend([
            "--warmup-from",
            "2020-12-18",
            "--mark-absence-csv",
            "docs/data/coverage-exclusions.csv",
            "--overlay",
            "/data/runs/resolutions/um-kline-2023-11-10.parquet",
            "--overlay",
            "mark-price-kline=/data/res.parquet",
            "--stress",
            "--unlock-holdout",
        ]);
        let request = parse(argv(&flagged)).unwrap();
        assert_eq!(request.warmup_from, UtcDate::parse("2020-12-18"));
        assert_eq!(
            request.mark_absence_csv,
            Some(PathBuf::from("docs/data/coverage-exclusions.csv"))
        );
        assert_eq!(request.overlays.len(), 2);
        assert_eq!(request.overlays[0].dataset, "um-kline");
        assert_eq!(request.overlays[1].dataset, "mark-price-kline");
        assert!(request.stress && request.unlock_holdout);
    }

    #[test]
    fn a_missing_or_repeated_value_is_refused() {
        assert!(parse(argv(&FULL[2..])).is_err());
        let mut twice = FULL.to_vec();
        twice.extend(["--attempt", "1"]);
        assert!(parse(argv(&twice)).is_err());
        let mut bad_overlay = FULL.to_vec();
        bad_overlay.extend(["--overlay", "/data/ambiguous.parquet"]);
        assert!(parse(argv(&bad_overlay)).is_err());
    }
}
