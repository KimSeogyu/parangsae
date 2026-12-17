//! First-batch driver. One trial per config in the sweep inputs.
//!
//! ```text
//! cargo run -p parangsae-backtest --bin batch -- \
//!   --inputs research/sweep-inputs-v2.json \
//!   --data-root /workspace/data/parangsae \
//!   --out runs/first-batch \
//!   --slippage-bps 2
//! ```
//!
//! `--slippage-bps` is required and must equal `slippage_bps` in the inputs.
//! Fees stay the engine grid 2/4/5/6 bps. The logged headline is the 5 bps run.
//! The ledger defaults to `research/trials.jsonl` (`--ledger` overrides it).
//! `{out}/digest.jsonl` is one identity line per config: `run_id`, `config_id`,
//! `status`, `reason`, and `metrics_digest`. Full-window returns are not written.
//! Returns are not printed.

#![forbid(unsafe_code)]
#![deny(clippy::float_arithmetic)]

mod common;

use std::env;
use std::path::PathBuf;
use std::process::ExitCode;

use parangsae_backtest::{run_sweep, SweepRequest};

fn main() -> ExitCode {
    match run() {
        Ok(()) => ExitCode::SUCCESS,
        Err(message) => {
            eprintln!("batch: {message}");
            ExitCode::from(1)
        }
    }
}

fn run() -> Result<(), String> {
    let request = args()?;
    let _rows = run_sweep(&request)?;
    println!("ledger={}", request.ledger.display());
    println!("digest={}", request.out_dir.join("digest.jsonl").display());
    Ok(())
}

fn args() -> Result<SweepRequest, String> {
    parse_args(env::args().skip(1))
}

fn parse_args(mut raw: impl Iterator<Item = String>) -> Result<SweepRequest, String> {
    let mut inputs = None;
    let mut data_root = None;
    let mut out_dir = None;
    let mut ledger = None;
    let mut slippage_bps = None;
    while let Some(arg) = raw.next() {
        if arg == "--help" {
            return Err(usage());
        }
        let (flag, inline) = common::split_long_flag(&arg);
        let slot = match flag {
            "--inputs" => &mut inputs,
            "--data-root" => &mut data_root,
            "--out" => &mut out_dir,
            "--ledger" => &mut ledger,
            "--slippage-bps" => {
                let value = common::take_value(inline.map(str::to_owned), &mut raw, flag)?;
                let parsed = value
                    .parse::<u32>()
                    .map_err(|_| format!("bad --slippage-bps {value}"))?;
                common::set_once(&mut slippage_bps, flag, parsed)?;
                continue;
            }
            other => return Err(format!("unknown argument {other}\n{}", usage())),
        };
        let value = common::take_value(inline.map(str::to_owned), &mut raw, flag)?;
        common::set_once(slot, flag, PathBuf::from(value))?;
    }
    Ok(SweepRequest {
        inputs: inputs.ok_or_else(|| format!("missing --inputs\n{}", usage()))?,
        data_root: data_root.ok_or_else(|| format!("missing --data-root\n{}", usage()))?,
        out_dir: out_dir.ok_or_else(|| format!("missing --out\n{}", usage()))?,
        ledger: ledger.unwrap_or_else(|| PathBuf::from("research/trials.jsonl")),
        slippage_bps: slippage_bps.ok_or_else(|| format!("missing --slippage-bps\n{}", usage()))?,
    })
}

fn usage() -> String {
    "usage: batch --inputs <sweep-inputs-v2.json> --data-root <parquet-root> --out <dir> --slippage-bps <u32> [--ledger <trials.jsonl>]"
        .to_owned()
}

#[cfg(test)]
mod tests {
    use std::path::PathBuf;

    use super::parse_args;

    fn owned(args: &[&str]) -> Vec<String> {
        args.iter().map(|arg| (*arg).to_owned()).collect()
    }

    #[test]
    fn the_ledger_defaults_and_slippage_is_required() {
        let request = parse_args(
            owned(&[
                "--inputs",
                "in.json",
                "--data-root",
                "data",
                "--out",
                "out",
                "--slippage-bps",
                "2",
            ])
            .into_iter(),
        )
        .unwrap();
        assert_eq!(request.ledger, PathBuf::from("research/trials.jsonl"));
        assert_eq!(request.slippage_bps, 2);
        assert_eq!(request.inputs, PathBuf::from("in.json"));
        let err = parse_args(
            owned(&["--inputs", "in.json", "--data-root", "data", "--out", "out"]).into_iter(),
        )
        .map(|_| ())
        .unwrap_err();
        assert!(err.contains("missing --slippage-bps"), "{err}");
    }

    #[test]
    fn duplicate_flags_are_refused() {
        let err = parse_args(
            owned(&[
                "--inputs",
                "in.json",
                "--inputs",
                "in2.json",
                "--data-root",
                "data",
                "--out",
                "out",
                "--slippage-bps",
                "2",
            ])
            .into_iter(),
        )
        .map(|_| ())
        .unwrap_err();
        assert!(err.contains("duplicate argument: --inputs"), "{err}");

        let err = parse_args(
            owned(&[
                "--inputs=in.json",
                "--data-root=data",
                "--out=out",
                "--slippage-bps=2",
                "--slippage-bps=3",
            ])
            .into_iter(),
        )
        .map(|_| ())
        .unwrap_err();
        assert!(err.contains("duplicate argument: --slippage-bps"), "{err}");
    }
}
