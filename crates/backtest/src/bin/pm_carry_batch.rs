//! PM1 multi-symbol carry backtest, one config per invocation.
//!
//! Writes `RunStarted` before reading data and `RunFinished` or `RunAborted`
//! after. A `--to` at or after 2025-10-01 is refused unless
//! `--unlock-holdout` is passed.

use std::ffi::OsString;
use std::path::PathBuf;
use std::process::ExitCode;

use parangsae_backtest::pm_carry::{run_pm_batch, PmBatchRequest, PmCarryStrategyConfig};
use parangsae_backtest::UtcDate;
use parangsae_core::Symbol;
use parangsae_sim::Cash;

const USAGE: &str =
    "pm_carry_batch --symbols BTCUSDT,ETHUSDT,SOLUSDT --from YYYY-MM-DD --to YYYY-MM-DD \
--data-dir <root> --prereg <file> --trials-log <trials.jsonl> --out-dir <dir> \
--entry-multiple-bps <10000|15000|20000> --exit-persistence <1|3> --min-hold-hours <24|72> \
--initial-usdt <integer> --attempt <integer> [--stress] [--unlock-holdout]";

#[derive(Default)]
struct Args {
    symbols: Option<String>,
    from: Option<String>,
    to: Option<String>,
    data_dir: Option<String>,
    prereg: Option<String>,
    trials_log: Option<String>,
    out_dir: Option<String>,
    entry_multiple_bps: Option<String>,
    exit_persistence: Option<String>,
    min_hold_hours: Option<String>,
    initial_usdt: Option<String>,
    attempt: Option<String>,
    stress: bool,
    unlock_holdout: bool,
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
            "--symbols" => &mut raw.symbols,
            "--from" => &mut raw.from,
            "--to" => &mut raw.to,
            "--data-dir" => &mut raw.data_dir,
            "--prereg" => &mut raw.prereg,
            "--trials-log" => &mut raw.trials_log,
            "--out-dir" => &mut raw.out_dir,
            "--entry-multiple-bps" => &mut raw.entry_multiple_bps,
            "--exit-persistence" => &mut raw.exit_persistence,
            "--min-hold-hours" => &mut raw.min_hold_hours,
            "--initial-usdt" => &mut raw.initial_usdt,
            "--attempt" => &mut raw.attempt,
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
    let usdt = i64::try_from(int(raw.initial_usdt, "--initial-usdt")?)
        .ok()
        .and_then(|value| value.checked_mul(100_000_000))
        .ok_or("--initial-usdt is too large")?;
    Ok(PmBatchRequest {
        symbols,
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
        ),
        initial_usdt: Cash(usdt),
        attempt: int(raw.attempt, "--attempt")?,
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
            println!(
                "{} {} {}",
                outcome.run_id,
                outcome.digest,
                outcome.report_path.display()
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
        assert_eq!(request.to, UtcDate::parse("2025-09-30").unwrap());
        assert_eq!(request.strategy, PmCarryStrategyConfig::pm1(15_000, 3, 24));
        assert_eq!(request.initial_usdt, Cash(2_000_000_000_000));
        assert!(!request.stress && !request.unlock_holdout);
        let mut flagged = FULL.to_vec();
        flagged.extend(["--stress", "--unlock-holdout"]);
        let request = parse(argv(&flagged)).unwrap();
        assert!(request.stress && request.unlock_holdout);
    }

    #[test]
    fn a_missing_or_repeated_value_is_refused() {
        assert!(parse(argv(&FULL[2..])).is_err());
        let mut twice = FULL.to_vec();
        twice.extend(["--attempt", "1"]);
        assert!(parse(argv(&twice)).is_err());
    }
}
