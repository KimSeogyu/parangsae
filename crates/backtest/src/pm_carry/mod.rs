//! Multi-symbol Portfolio Margin positive-funding carry backtest (PM1).
//!
//! [`run_pm_carry`] replays aligned 1m spot, perp, and mark bars plus observed
//! funding for 3 to 5 symbols on one [`parangsae_sim::pm_carry::PmCarryLedger`].
//! [`build_report`] turns the run into integer figures. [`run_pm_batch`] is
//! the CLI path: it refuses the holdout, writes `RunStarted` before reading
//! data, and ends with `RunFinished` or `RunAborted` in `trials.jsonl`.
//!
//! No floating point: money, returns, Sharpe, drawdown, `uniMMR`, and DSR inputs are
//! checked integers at scale `10^8`.

mod allocator;
mod metrics;
mod sim;

use std::fs::File;
use std::path::{Path, PathBuf};

use arrow_array::{Array, Int64Array, RecordBatch, StringArray};
use parangsae_core::pm_universe::{PmUniverse, PmUniverseError};
use parangsae_core::{Bar, Price, Qty, Symbol, UtcMicros};
use parangsae_sim::pm_carry::PmAccountingError;
use parangsae_sim::{Cash, SimError};
use parquet::arrow::arrow_reader::ParquetRecordBatchReaderBuilder;
use serde_json::json;

pub use allocator::PmCarryStrategyConfig;
pub use metrics::{build_report, trial_count_total, PmBacktestReport};
pub use sim::{
    run_pm_carry, ExitReason, PmAction, PmCostModel, PmDay, PmDecision, PmFill, PmLeg, PmSimConfig,
    PmSimOutput, PmSymbolTape,
};

use crate::canon::{sha256_file, sha256_hex};
use crate::trial_log::{trial_id, StartRecord, TrialError, TrialLog};
use crate::{Tape, TapeConfig, UtcDate, HOLDOUT_START_US};

const FAMILY: &str = "PM1";
const ONE_MINUTE_US: i64 = 60_000_000;

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum PmSimError {
    InvalidConfig,
    EmptyTape,
    DuplicateSymbol(Symbol),
    Misaligned { symbol: Symbol, index: usize },
    Gap { at: UtcMicros },
    UnsortedFunding(Symbol),
    HoldoutLocked { at: UtcMicros },
    HedgeUnavailable(Symbol),
    NonPositiveEquity,
    Accounting(PmAccountingError),
    Universe(PmUniverseError),
    Overflow,
}

impl std::fmt::Display for PmSimError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Self::InvalidConfig => write!(f, "invalid PM carry config"),
            Self::EmptyTape => write!(f, "tape is empty or off the minute grid"),
            Self::DuplicateSymbol(symbol) => write!(f, "{symbol} is listed twice"),
            Self::Misaligned { symbol, index } => {
                write!(f, "{symbol} bars are not aligned at row {index}")
            }
            Self::Gap { at } => write!(f, "1m grid gap before {at}"),
            Self::UnsortedFunding(symbol) => write!(f, "{symbol} funding rows are not ordered"),
            Self::HoldoutLocked { at } => {
                write!(f, "row {at} is at or after the 2025-10-01 holdout")
            }
            Self::HedgeUnavailable(symbol) => {
                write!(f, "{symbol} spot hedge has no next bar")
            }
            Self::NonPositiveEquity => write!(f, "equity is not positive"),
            Self::Accounting(err) => write!(f, "ledger refused an operation: {err:?}"),
            Self::Universe(err) => write!(f, "instrument rule: {err}"),
            Self::Overflow => write!(f, "fixed-point overflow"),
        }
    }
}

impl std::error::Error for PmSimError {}

impl From<PmAccountingError> for PmSimError {
    fn from(err: PmAccountingError) -> Self {
        Self::Accounting(err)
    }
}

impl From<PmUniverseError> for PmSimError {
    fn from(err: PmUniverseError) -> Self {
        Self::Universe(err)
    }
}

impl From<SimError> for PmSimError {
    fn from(_: SimError) -> Self {
        Self::Overflow
    }
}

/// One CLI invocation. `to` is the last UTC day, inclusive.
#[derive(Clone, Debug)]
pub struct PmBatchRequest {
    pub symbols: Vec<Symbol>,
    pub from: UtcDate,
    pub to: UtcDate,
    pub data_dir: PathBuf,
    pub prereg: PathBuf,
    pub trials_log: PathBuf,
    pub out_dir: PathBuf,
    pub stress: bool,
    pub unlock_holdout: bool,
    pub strategy: PmCarryStrategyConfig,
    pub initial_usdt: Cash,
    pub attempt: u64,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PmBatchOutcome {
    pub run_id: String,
    pub report: PmBacktestReport,
    pub digest: String,
    pub report_path: PathBuf,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum PmBatchError {
    /// Refused before `RunStarted`; nothing was written.
    Refused(String),
    Trial(TrialError),
    /// `RunAborted` was written with this reason.
    Aborted {
        run_id: String,
        reason: String,
    },
}

impl std::fmt::Display for PmBatchError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Self::Refused(reason) => write!(f, "refused: {reason}"),
            Self::Trial(err) => write!(f, "{err}"),
            Self::Aborted { run_id, reason } => write!(f, "run {run_id} aborted: {reason}"),
        }
    }
}

impl std::error::Error for PmBatchError {}

/// `sha256` of the JCS config without dates, so folds of one config share a trial.
fn pm_config_id(symbols: &[Symbol], strategy: &PmCarryStrategyConfig, stress: bool) -> String {
    let names: Vec<&str> = symbols.iter().map(Symbol::as_str).collect();
    let body = json!({
        "c_rt_ticks": strategy.c_rt.ticks(),
        "entry_cost_multiple_bps": strategy.entry_cost_multiple_bps,
        "family": FAMILY,
        "maker_timeout_us": strategy.maker_timeout_us,
        "max_symbol_weight_bps": strategy.max_symbol_weight_bps,
        "min_hold_hours": strategy.min_hold_hours,
        "min_usdt_buffer_bps": strategy.min_usdt_buffer_bps,
        "negative_exit_persistence": strategy.negative_exit_persistence,
        "scenario": if stress { "stress" } else { "headline" },
        "symbols": names,
        "trailing_funding_window_hours": strategy.trailing_funding_window_hours,
    });
    sha256_hex(body.to_string().as_bytes())
}

pub fn run_pm_batch(req: &PmBatchRequest) -> Result<PmBatchOutcome, PmBatchError> {
    let refuse = |reason: &str| PmBatchError::Refused(reason.to_owned());
    if req.to < req.from {
        return Err(refuse("--to is before --from"));
    }
    if req.to.start_us().micros() >= HOLDOUT_START_US && !req.unlock_holdout {
        return Err(refuse(
            "--to reaches the 2025-10-01 holdout; pass --unlock-holdout",
        ));
    }
    req.strategy
        .validate()
        .map_err(|err| refuse(&err.to_string()))?;
    let universe =
        PmUniverse::default_large_cap_whitelist().map_err(|err| refuse(&err.to_string()))?;
    let mut rules = Vec::with_capacity(req.symbols.len());
    for symbol in &req.symbols {
        let rule = universe
            .rule(symbol)
            .ok_or_else(|| refuse(&format!("{symbol} is not in the PM universe")))?;
        rules.push(rule.clone());
    }
    let prereg_sha256 = sha256_file(&req.prereg)
        .map_err(|err| refuse(&format!("prereg {}: {err}", req.prereg.display())))?;
    let config_id = pm_config_id(&req.symbols, &req.strategy, req.stress);
    let pinned_root = req.data_dir.display().to_string();
    let trial = trial_id(&config_id, &pinned_root, req.attempt);
    let run_id = format!(
        "pm1-{}-{}-{}-a{}",
        &config_id[..12],
        req.from,
        req.to,
        req.attempt
    );
    let segment = format!("{}..={}", req.from, req.to);
    let log = TrialLog::new(&req.trials_log);
    log.begin(StartRecord {
        run_id: &run_id,
        trial_id: &trial,
        config_id: &config_id,
        pinned_root: &pinned_root,
        prereg_sha256: &prereg_sha256,
        attempt: req.attempt,
        family: FAMILY,
        ts: now_us(),
        fold: None,
        segment: Some(&segment),
        role: None,
    })
    .map_err(PmBatchError::Trial)?;
    match execute(req, rules, &run_id) {
        Ok((report, digest, report_path)) => {
            log.finish(&run_id, &digest).map_err(PmBatchError::Trial)?;
            Ok(PmBatchOutcome {
                run_id,
                report,
                digest,
                report_path,
            })
        }
        Err(reason) => {
            log.abort(&run_id, &reason).map_err(PmBatchError::Trial)?;
            Err(PmBatchError::Aborted { run_id, reason })
        }
    }
}

fn execute(
    req: &PmBatchRequest,
    rules: Vec<parangsae_core::pm_universe::PmSymbolRule>,
    run_id: &str,
) -> Result<(PmBacktestReport, String, PathBuf), String> {
    let holdout = if req.unlock_holdout {
        UtcMicros::from_micros(i64::MAX)
    } else {
        UtcMicros::from_micros(HOLDOUT_START_US)
    };
    let cfg = TapeConfig {
        holdout_start: holdout,
        overlays: Vec::new(),
        funding_root: req.data_dir.clone(),
        include_premium: false,
    };
    let mut tapes = Vec::with_capacity(rules.len());
    for rule in rules {
        let symbol = rule.symbol.clone();
        let tape = Tape::load(&req.data_dir, &symbol, req.from, req.to, &cfg)
            .map_err(|err| format!("{symbol}: {err}"))?;
        let spot = read_spot(&req.data_dir, &symbol, req.from, req.to, holdout)?;
        tapes.push(PmSymbolTape {
            rule,
            spot,
            perp: tape.bars,
            mark: tape.marks,
            funding: tape.funding,
        });
    }
    let sim_cfg = PmSimConfig {
        strategy: req.strategy,
        costs: if req.stress {
            PmCostModel::stress()
        } else {
            PmCostModel::headline()
        },
        initial_usdt: req.initial_usdt,
        allow_holdout: req.unlock_holdout,
    };
    let output = run_pm_carry(&tapes, &sim_cfg).map_err(|err| err.to_string())?;
    let n_trials = trial_count_total(&req.trials_log).map_err(|err| err.to_string())?;
    let report = build_report(&output, n_trials).map_err(|err| err.to_string())?;
    let body = report.canonical_json();
    let digest = sha256_hex(body.as_bytes());
    std::fs::create_dir_all(&req.out_dir).map_err(|err| err.to_string())?;
    let path = req.out_dir.join(format!("{run_id}.json"));
    std::fs::write(&path, format!("{body}\n")).map_err(|err| err.to_string())?;
    Ok((report, digest, path))
}

fn now_us() -> i64 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .ok()
        .and_then(|elapsed| i64::try_from(elapsed.as_micros()).ok())
        .unwrap_or(0)
}

/// `{root}/parquet/spot-kline/symbol=<SYM>/date=<day>/part.parquet` for each
/// inclusive day. Same column contract as the um-kline reader in `tape`.
fn read_spot(
    root: &Path,
    symbol: &Symbol,
    from: UtcDate,
    to: UtcDate,
    holdout: UtcMicros,
) -> Result<Vec<Bar>, String> {
    let mut bars = Vec::new();
    let mut day = from;
    loop {
        let path = root
            .join("parquet/spot-kline")
            .join(format!("symbol={symbol}"))
            .join(format!("date={day}"))
            .join("part.parquet");
        bars.extend(read_kline_file(&path, symbol, holdout)?);
        if day == to {
            return Ok(bars);
        }
        day = day.next();
    }
}

fn read_kline_file(path: &Path, symbol: &Symbol, holdout: UtcMicros) -> Result<Vec<Bar>, String> {
    let shown = path.display();
    let file = File::open(path).map_err(|err| format!("missing parquet file {shown}: {err}"))?;
    let builder =
        ParquetRecordBatchReaderBuilder::try_new(file).map_err(|err| format!("{shown}: {err}"))?;
    let scale = builder.schema().metadata().get("parangsae.scale").cloned();
    if scale.as_deref() != Some("100000000") {
        return Err(format!("{shown}: parquet scale is {scale:?}"));
    }
    let reader = builder.build().map_err(|err| format!("{shown}: {err}"))?;
    let mut bars = Vec::new();
    for batch in reader {
        let batch = batch.map_err(|err| format!("{shown}: {err}"))?;
        let symbols = column::<StringArray>(&batch, "symbol")?;
        let [interval, open_t, close_t, avail, open, high, low, close, volume, count] = [
            "interval_us",
            "open_time_us",
            "close_time_us",
            "available_ts_us",
            "open_ticks",
            "high_ticks",
            "low_ticks",
            "close_ticks",
            "volume_ticks",
            "count",
        ]
        .map(|name| column::<Int64Array>(&batch, name));
        let (interval, open_t, close_t, avail) = (interval?, open_t?, close_t?, avail?);
        let (open, high, low, close, volume, count) = (open?, high?, low?, close?, volume?, count?);
        for row in 0..batch.num_rows() {
            if symbols.value(row) != symbol.as_str() || interval.value(row) != ONE_MINUTE_US {
                return Err(format!(
                    "{shown}: row {row} has the wrong symbol or interval"
                ));
            }
            if open_t.value(row) >= holdout.micros() {
                return Err(format!("{shown}: row {row} is in the holdout"));
            }
            let price = |array: &Int64Array| {
                Price::from_ticks(array.value(row)).map_err(|_| format!("{shown}: bad price"))
            };
            bars.push(Bar {
                open_time: UtcMicros::from_micros(open_t.value(row)),
                close_time: UtcMicros::from_micros(close_t.value(row)),
                available: UtcMicros::from_micros(avail.value(row)),
                open: price(open)?,
                high: price(high)?,
                low: price(low)?,
                close: price(close)?,
                volume: Qty::from_ticks(volume.value(row))
                    .map_err(|_| format!("{shown}: bad volume"))?,
                count: count.value(row),
            });
        }
    }
    Ok(bars)
}

fn column<'b, T: Array + 'static>(batch: &'b RecordBatch, name: &str) -> Result<&'b T, String> {
    let array = batch
        .column_by_name(name)
        .ok_or_else(|| format!("missing column {name}"))?;
    if array.null_count() != 0 {
        return Err(format!("null in column {name}"));
    }
    array
        .as_any()
        .downcast_ref::<T>()
        .ok_or_else(|| format!("column {name} has the wrong type"))
}
