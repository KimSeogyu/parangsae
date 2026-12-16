//! Binance Vision backfill. Public archives only. No API key and no order route.

use std::path::PathBuf;
use std::process::ExitCode;
use std::time::Duration;

use clap::{Parser, Subcommand};
use parangsae_collector::civil::{parse_day, DayRange};
use parangsae_collector::fetch::HttpGet;
use parangsae_collector::run::{self, RunRequest, VerifyFilter};
use parangsae_collector::vision::VisionDataset;
use parangsae_core::Symbol;

#[derive(Parser)]
#[command(name = "parangsae-collect")]
struct Cli {
    #[command(subcommand)]
    command: Command,
}

#[derive(Subcommand)]
enum Command {
    /// Download and ingest Binance Vision archives for a closed date range.
    Vision(VisionArgs),
    /// Re-check local checksums, parquet rows, and invariants. Does not use the network.
    Verify(VerifyArgs),
}

#[derive(Parser)]
struct VisionArgs {
    /// Dataset name, a Vision folder alias, or `all`.
    #[arg(long)]
    dataset: String,
    /// First UTC day, inclusive. YYYY-MM-DD.
    #[arg(long)]
    from: String,
    /// Last UTC day, inclusive. YYYY-MM-DD.
    #[arg(long)]
    to: String,
    #[arg(long, default_value = "./data")]
    data_dir: PathBuf,
    /// Symbol, repeatable. Each symbol runs in turn, in the order given.
    #[arg(long = "symbol", default_value = "BTCUSDT")]
    symbol: Vec<String>,
    #[arg(long, default_value_t = 2)]
    jobs: usize,
    #[arg(long, default_value_t = 200)]
    min_interval_ms: u64,
    /// Fetch monthly Vision archives only (skip redundant daily archives for closed historical months).
    #[arg(long)]
    monthly_only: bool,
}

#[derive(Parser)]
struct VerifyArgs {
    #[arg(long, default_value = "./data")]
    data_dir: PathBuf,
    /// Dataset name, repeatable. Same names as `vision --dataset`.
    #[arg(long = "dataset")]
    dataset: Vec<String>,
    /// Symbol, repeatable. Omit to verify every symbol.
    #[arg(long = "symbol")]
    symbol: Vec<String>,
    /// First UTC day, inclusive. YYYY-MM-DD.
    #[arg(long)]
    from: Option<String>,
    /// Last UTC day, inclusive. YYYY-MM-DD.
    #[arg(long)]
    to: Option<String>,
}

fn main() -> ExitCode {
    match Cli::parse().command {
        Command::Vision(args) => vision(args),
        Command::Verify(args) => verify(args),
    }
}

fn vision(args: VisionArgs) -> ExitCode {
    let datasets = match datasets(&args.dataset) {
        Ok(datasets) => datasets,
        Err(err) => {
            eprintln!("{err}");
            return ExitCode::from(2);
        }
    };
    let symbols = match symbols(&args.symbol) {
        Ok(symbols) => symbols,
        Err(err) => {
            eprintln!("{err}");
            return ExitCode::from(2);
        }
    };
    let from = match parse_day(&args.from) {
        Ok(day) => day,
        Err(err) => {
            eprintln!("{err}");
            return ExitCode::from(2);
        }
    };
    let to = match parse_day(&args.to) {
        Ok(day) => day,
        Err(err) => {
            eprintln!("{err}");
            return ExitCode::from(2);
        }
    };
    let range = match DayRange::new(from, to) {
        Ok(range) => range,
        Err(err) => {
            eprintln!("{err}");
            return ExitCode::from(2);
        }
    };
    let fetched_at = match run::received_now() {
        Ok(ts) => ts,
        Err(err) => {
            eprintln!("{err}");
            return ExitCode::from(2);
        }
    };
    let client = match HttpGet::new() {
        Ok(client) => client,
        Err(err) => {
            eprintln!("{err}");
            return ExitCode::from(2);
        }
    };
    let mut failed = false;
    for symbol in symbols {
        let request = RunRequest {
            datasets: datasets.clone(),
            symbol,
            range,
            data_dir: args.data_dir.clone(),
            jobs: args.jobs,
            min_interval: Duration::from_millis(args.min_interval_ms),
            fetched_at,
        };
        let run_result = if args.monthly_only {
            run::run_vision_monthly(&request, &client)
        } else {
            run::run_vision(&request, &client)
        };
        match run_result {
            Ok(rows) => failed |= print_rows(&request.symbol, &rows),
            Err(err) => {
                eprintln!("{} {err}", request.symbol);
                return ExitCode::from(2);
            }
        }
    }
    if failed {
        ExitCode::from(1)
    } else {
        ExitCode::SUCCESS
    }
}

fn verify(args: VerifyArgs) -> ExitCode {
    let filter = match VerifyFilter::parse(&args.dataset, args.from.as_deref(), args.to.as_deref())
        .and_then(|filter| filter.with_symbols(&args.symbol))
    {
        Ok(filter) => filter,
        Err(err) => {
            eprintln!("{err}");
            return ExitCode::from(2);
        }
    };
    match run::verify(&args.data_dir, &filter) {
        Ok(report) => {
            println!("verify {report}");
            if report.ok() {
                ExitCode::SUCCESS
            } else {
                ExitCode::from(1)
            }
        }
        Err(err) => {
            eprintln!("{err}");
            ExitCode::from(2)
        }
    }
}

/// Prints one `SYMBOL dataset summary` row per dataset. Returns true when any row failed.
fn print_rows(symbol: &Symbol, rows: &[(VisionDataset, run::RunSummary)]) -> bool {
    let mut failed = false;
    for (dataset, summary) in rows {
        println!("{symbol} {dataset} {summary}");
        if !summary.ok() {
            failed = true;
        }
    }
    failed
}

fn symbols(names: &[String]) -> Result<Vec<Symbol>, String> {
    let mut symbols = Vec::new();
    for name in names {
        let symbol = Symbol::new(name).map_err(|err| format!("invalid symbol {name}: {err}"))?;
        if !symbols.contains(&symbol) {
            symbols.push(symbol);
        }
    }
    Ok(symbols)
}

fn datasets(text: &str) -> Result<Vec<VisionDataset>, String> {
    if text == "all" {
        return Ok(VisionDataset::ALL.to_vec());
    }
    VisionDataset::parse(text)
        .map(|dataset| vec![dataset])
        .ok_or_else(|| format!("unknown dataset {text}"))
}
