//! PM1 multi-symbol carry backtest, one config per invocation.
//!
//! Writes `RunStarted` before reading data and `RunFinished` or `RunAborted`
//! after. A `--to` at or after 2025-10-01 is refused unless
//! `--unlock-holdout` is passed.

#![forbid(unsafe_code)]
#![deny(clippy::float_arithmetic)]
#![deny(clippy::cast_precision_loss)]

use parangsae_backtest::cli_args as common;
use parangsae_backtest::cli_args as pm_args;

use std::collections::{BTreeMap, BTreeSet};
use std::ffi::OsString;
use std::path::{Path, PathBuf};
use std::process::ExitCode;

use parangsae_backtest::pm_carry::{run_pm_batch, PmBatchRequest, PmGatePolicy, PmOverlay};
use parangsae_backtest::UtcDate;

const USAGE: &str = "pm_carry_batch --symbols BTCUSDT,ETHUSDT,SOLUSDT [--warmup-from YYYY-MM-DD] \
--from YYYY-MM-DD --to YYYY-MM-DD \
--data-dir <root> --prereg <file> --trials-log <trials.jsonl> --out-dir <dir> \
--entry-multiple-bps <10000|15000|20000> --exit-persistence <1|3> --min-hold-hours <24|72> \
--initial-usdt <integer> --attempt <integer> \
[--min-entry-basis-bps <signed-int>] [--mark-absence-csv <csv>] [--overlay <[dataset=]path[@sha256]>]... [--stress] [--unlock-holdout]";

#[derive(Default)]
struct Args {
    common: pm_args::PmCommonRaw,
    warmup_from: Option<String>,
    from: Option<String>,
    to: Option<String>,
    data_dir: Option<String>,
    prereg: Option<String>,
    trials_log: Option<String>,
    out_dir: Option<String>,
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
            let file_name = Path::new(spec)
                .file_name()
                .and_then(|name| name.to_str())
                .unwrap_or(spec);
            let has_mark = file_name.contains("mark-price-kline");
            let has_um = file_name.contains("um-kline");
            let inferred = match (has_mark, has_um) {
                (true, false) => "mark-price-kline",
                (false, true) => "um-kline",
                _ => {
                    return Err(format!(
                        "--overlay {spec}: pass <dataset>=<path> (um-kline or mark-price-kline)"
                    ));
                }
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
        Some((path_part, suffix)) if !suffix.contains('/') && !suffix.contains('\\') => {
            (path_part, Some(parse_sha256_hex(suffix)?))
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
    while let Some(arg) = args.next() {
        let arg = arg.into_string().map_err(|_| "argument is not UTF-8")?;
        let (flag, inline) = common::split_long_flag(&arg);
        if raw.common.try_consume(flag, inline, &mut args)? {
            continue;
        }
        let slot = match flag {
            "--stress" => {
                pm_args::set_flag_once(&mut raw.stress, flag, inline)?;
                continue;
            }
            "--unlock-holdout" => {
                pm_args::set_flag_once(&mut raw.unlock_holdout, flag, inline)?;
                continue;
            }
            "--overlay" => {
                let value = pm_args::next_utf8_value(inline, &mut args, flag)?;
                raw.overlays.push(value);
                continue;
            }
            "--warmup-from" => &mut raw.warmup_from,
            "--from" => &mut raw.from,
            "--to" => &mut raw.to,
            "--data-dir" => &mut raw.data_dir,
            "--prereg" => &mut raw.prereg,
            "--trials-log" => &mut raw.trials_log,
            "--out-dir" => &mut raw.out_dir,
            "--attempt" => &mut raw.attempt,
            "--mark-absence-csv" => &mut raw.mark_absence_csv,
            _ => return Err(format!("unknown argument: {flag}")),
        };
        let value = pm_args::next_utf8_value(inline, &mut args, flag)?;
        common::set_once(slot, flag, value)?;
    }
    let need = |value: Option<String>, flag: &str| value.ok_or_else(|| format!("missing {flag}"));
    let date = |value: Option<String>, flag: &str| {
        let text = need(value, flag)?;
        UtcDate::parse(&text).ok_or_else(|| format!("{flag} is not YYYY-MM-DD"))
    };
    let shared = raw.common.resolve(pm_args::PmDefaults {
        symbols: None,
        initial_usdt_whole: None,
        missing_strategy_note: "",
    })?;
    let mut seen_symbols = BTreeSet::new();
    for symbol in &shared.symbols {
        if !seen_symbols.insert(symbol.clone()) {
            return Err(format!("--symbols lists {symbol} more than once"));
        }
    }
    if shared.initial_usdt.0 <= 0 {
        return Err("--initial-usdt must be positive".to_owned());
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
    let attempt = pm_args::parse_u64_flag(&need(raw.attempt, "--attempt")?, "--attempt")?;
    Ok(PmBatchRequest {
        symbols: shared.symbols,
        warmup_from,
        from: date(raw.from, "--from")?,
        to: date(raw.to, "--to")?,
        data_dir: PathBuf::from(need(raw.data_dir, "--data-dir")?),
        prereg: PathBuf::from(need(raw.prereg, "--prereg")?),
        trials_log: PathBuf::from(need(raw.trials_log, "--trials-log")?),
        out_dir: PathBuf::from(need(raw.out_dir, "--out-dir")?),
        stress: raw.stress,
        unlock_holdout: raw.unlock_holdout,
        strategy: shared.strategy,
        initial_usdt: shared.initial_usdt,
        attempt,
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
    use parangsae_backtest::pm_carry::PmCarryStrategyConfig;
    use parangsae_sim::Cash;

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
        let mut dup_bool = FULL.to_vec();
        dup_bool.extend(["--stress", "--stress"]);
        assert!(parse(argv(&dup_bool)).is_err());
        let mut dup_shared = FULL.to_vec();
        dup_shared.extend(["--symbols=BTCUSDT"]);
        assert!(parse(argv(&dup_shared)).is_err());
    }

    #[test]
    fn malformed_overlay_sha_ambiguous_dataset_duplicate_symbols_and_zero_capital_are_refused() {
        let mut bad_sha = FULL.to_vec();
        bad_sha.extend(["--overlay", "um-kline=/data/res.parquet@deadbeef"]);
        let err = parse(argv(&bad_sha)).unwrap_err();
        assert!(err.contains("sha256"), "expected sha256 error, got: {err}");

        let valid_hex = "a".repeat(64);
        let pinned_spec = format!("um-kline=/data/res.parquet@{valid_hex}");
        let mut pinned = FULL.to_vec();
        pinned.extend(["--overlay", &pinned_spec]);
        let req = parse(argv(&pinned)).unwrap();
        assert_eq!(req.overlays[0].path, PathBuf::from("/data/res.parquet"));
        assert_eq!(req.overlays[0].sha256, Some([0xaa; 32]));

        let mut ambig = FULL.to_vec();
        ambig.extend(["--overlay", "/data/um-kline-and-mark-price-kline.parquet"]);
        assert!(parse(argv(&ambig)).is_err());

        let mut dup_syms = FULL.to_vec();
        dup_syms[1] = "BTCUSDT,BTCUSDT";
        assert!(parse(argv(&dup_syms)).is_err());

        let mut zero_cap = FULL.to_vec();
        zero_cap[21] = "0";
        assert!(parse(argv(&zero_cap)).is_err());
    }
}
