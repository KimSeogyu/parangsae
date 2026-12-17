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
pub mod fast;
mod math;
mod metrics;
mod paper;
mod sim;

use std::collections::BTreeMap;
use std::path::{Path, PathBuf};

use arrow_array::{Array, Int64Array, RecordBatch, StringArray};
use parangsae_core::pm_universe::{
    FundingExitPredicate, PmSymbolRule, PmUniverse, PmUniverseError, SpotSymbol,
};
use parangsae_core::{Bar, Price, Qty, Symbol, UtcMicros};
use parangsae_sim::pm_carry::PmAccountingError;
use parangsae_sim::{Cash, SimError};
use parquet::arrow::arrow_reader::ParquetRecordBatchReaderBuilder;
use parquet::arrow::ProjectionMask;
use serde_json::json;

pub use allocator::{
    IdleUsdtHandoff, IdleUsdtSleeveAllocator, PmCarryStrategyConfig, SleeveAllocationError,
    TS_PM2_MAX_PAIR_WEIGHT_BPS, TS_PM2_MIN_USDT_BUFFER_BPS,
};
pub use fast::{run_pm_carry_prepared, run_pm_carry_sweep_prepared, PreparedPmTape};
pub use metrics::{
    build_report, trial_count_total, PmBacktestReport, PmGateFailure, PmGatePolicy, PmGateVerdict,
};
pub use paper::{
    default_paper_rule, default_ts_pm2_r2_whitelist, parse_book_tickers, parse_funding_history,
    parse_premium_index, parse_server_time_ms, verify_passing_report_json, EntryBlockReason,
    LiveMarkFunding, LiveQuote, PaperStatusSnapshot, PaperSymbolStatus, PaperTickOutcome,
    PmPaperConfig, PmPaperSession, StrategyProvenance,
};
pub use sim::{
    run_pm_carry, ExitReason, PmAction, PmCostModel, PmDay, PmDecision, PmFill, PmLeg, PmSimConfig,
    PmSimOutput, PmSymbolTape, TS_PM2_HOLDOUT_START_US,
};

use crate::canon::{sha256_bytes, sha256_file, sha256_hex};
use crate::trial_log::{trial_id, StartRecord, TrialError, TrialLog};
pub use crate::MarkAbsence;
use crate::{Overlay, Tape, TapeConfig, UtcDate, HOLDOUT_START_US};

const FAMILY: &str = "PM1";
const ONE_MINUTE_US: i64 = 60_000_000;

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum PmSimError {
    InvalidConfig,
    EmptyTape,
    DuplicateSymbol(Symbol),
    Misaligned {
        symbol: Symbol,
        index: usize,
        open_time: UtcMicros,
    },
    Gap {
        at: UtcMicros,
    },
    UnsortedFunding(Symbol),
    HoldoutLocked {
        at: UtcMicros,
    },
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
            Self::Misaligned {
                symbol,
                index,
                open_time,
            } => {
                write!(
                    f,
                    "{symbol} bars are not aligned at row {index} (open_time {open_time})"
                )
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

/// One resolved overlay parquet file for `run_pm_batch`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PmOverlay {
    pub dataset: String,
    pub path: PathBuf,
    /// Optional pinned SHA-256 digest. When `None`, the file is hashed at load.
    pub sha256: Option<[u8; 32]>,
}

/// Certified mark-price absences parsed from a CSV file (such as
/// `docs/data/coverage-exclusions.csv`).
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct ParsedMarkAbsences {
    pub venue_wide: Vec<MarkAbsence>,
    pub per_symbol: BTreeMap<Symbol, Vec<MarkAbsence>>,
}

/// Parse mark-price exclusions from a coverage CSV (e.g.
/// `docs/data/coverage-exclusions.csv`). Rows with `dataset == "mark-price-kline"`
/// or `view_name == "mark_1m"` are extracted; rows for other datasets are skipped.
/// An optional `symbol` column scopes a row to one symbol (empty, `*`, or `ALL`
/// applies across the venue).
pub fn load_mark_absences_csv(path: &Path) -> Result<ParsedMarkAbsences, String> {
    let text = std::fs::read_to_string(path)
        .map_err(|err| format!("mark-absence csv {}: {err}", path.display()))?;
    let mut lines = text
        .lines()
        .enumerate()
        .map(|(idx, line)| (idx + 1, line.trim_end_matches('\r')))
        .filter(|(_, line)| !line.trim().is_empty());
    let Some((_, header_line)) = lines.next() else {
        return Err(format!("mark-absence csv {} is empty", path.display()));
    };
    let headers: Vec<&str> = header_line.split(',').map(str::trim).collect();
    let col = |name: &str| headers.iter().position(|&h| h == name);
    let dataset_col = col("dataset");
    let view_col = col("view_name");
    if dataset_col.is_none() && view_col.is_none() {
        return Err(format!(
            "mark-absence csv {} missing dataset or view_name column",
            path.display()
        ));
    }
    let first_col = col("first_missing_open_us").ok_or_else(|| {
        format!(
            "mark-absence csv {} missing first_missing_open_us column",
            path.display()
        )
    })?;
    let last_col = col("last_missing_open_us").ok_or_else(|| {
        format!(
            "mark-absence csv {} missing last_missing_open_us column",
            path.display()
        )
    })?;
    let status_col = col("source_status").ok_or_else(|| {
        format!(
            "mark-absence csv {} missing source_status column",
            path.display()
        )
    })?;
    let minutes_col = col("missing_minutes");
    let symbol_col = col("symbol");

    let mut out = ParsedMarkAbsences::default();
    for (line_no, line) in lines {
        let fields: Vec<&str> = line.split(',').map(str::trim).collect();
        if fields.len() != headers.len() {
            return Err(format!(
                "mark-absence csv {} line {line_no}: expected {} columns, got {}",
                path.display(),
                headers.len(),
                fields.len()
            ));
        }
        let is_mark = dataset_col.is_some_and(|i| fields[i] == "mark-price-kline")
            || view_col.is_some_and(|i| fields[i] == "mark_1m");
        if !is_mark {
            continue;
        }
        let first_us = fields[first_col].parse::<i64>().map_err(|_| {
            format!(
                "mark-absence csv {} line {line_no}: bad first_missing_open_us",
                path.display()
            )
        })?;
        let last_us = fields[last_col].parse::<i64>().map_err(|_| {
            format!(
                "mark-absence csv {} line {line_no}: bad last_missing_open_us",
                path.display()
            )
        })?;
        let absence = MarkAbsence {
            first_open: UtcMicros::from_micros(first_us),
            last_open: UtcMicros::from_micros(last_us),
            known_source_absence: fields[status_col] == "known_source_absence",
        };
        let expected_minutes = absence.validated_minutes().map_err(|_| {
            format!(
                "mark-absence csv {} line {line_no}: invalid missing range {first_us}..={last_us}",
                path.display()
            )
        })?;
        if let Some(col_idx) = minutes_col {
            let declared = fields[col_idx].parse::<i64>().map_err(|_| {
                format!(
                    "mark-absence csv {} line {line_no}: bad missing_minutes",
                    path.display()
                )
            })?;
            if declared != expected_minutes {
                return Err(format!(
                    "mark-absence csv {} line {line_no}: missing_minutes {declared} != {expected_minutes}",
                    path.display()
                ));
            }
        }
        if let Some(col_idx) = symbol_col {
            let sym = fields[col_idx];
            if sym.is_empty() || sym == "*" || sym.eq_ignore_ascii_case("ALL") {
                out.venue_wide.push(absence);
            } else {
                let symbol = Symbol::new(sym).map_err(|err| {
                    format!(
                        "mark-absence csv {} line {line_no}: bad symbol {sym}: {err}",
                        path.display()
                    )
                })?;
                out.per_symbol.entry(symbol).or_default().push(absence);
            }
        } else {
            out.venue_wide.push(absence);
        }
    }
    Ok(out)
}

/// One CLI invocation. `to` is the last UTC day, inclusive.
#[derive(Clone, Debug)]
pub struct PmBatchRequest {
    pub symbols: Vec<Symbol>,
    /// Optional earlier UTC day to warm up causal funding history before `from`.
    pub warmup_from: Option<UtcDate>,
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
    /// Optional CSV file (e.g. `docs/data/coverage-exclusions.csv`) of certified
    /// mark-price absences.
    pub mark_absence_csv: Option<PathBuf>,
    /// Explicit per-symbol certified mark-price absences (merged with any CSV).
    pub mark_absences: BTreeMap<Symbol, Vec<MarkAbsence>>,
    /// Explicit venue-wide certified mark-price absences (applied to all symbols).
    pub venue_mark_absences: Vec<MarkAbsence>,
    /// Optional resolved overlay parquet files (`um-kline` or `mark-price-kline`).
    pub overlays: Vec<PmOverlay>,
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
fn pm_config_id(
    symbols: &[Symbol],
    strategy: &PmCarryStrategyConfig,
    stress: bool,
    initial_usdt: Cash,
    warmup_from: Option<UtcDate>,
) -> String {
    let mut names: Vec<&str> = symbols.iter().map(Symbol::as_str).collect();
    names.sort_unstable();
    let PmCarryStrategyConfig {
        entry_cost_multiple_bps,
        trailing_funding_window_hours,
        negative_exit_persistence,
        min_hold_hours,
        max_symbol_weight_bps,
        min_usdt_buffer_bps,
        maker_timeout_us,
        c_rt,
        min_entry_basis_bps,
        exit_predicate,
    } = *strategy;
    let exit_predicate_str = match exit_predicate {
        FundingExitPredicate::NonPositive => "non_positive",
        FundingExitPredicate::StrictlyNegative => "strictly_negative",
    };
    let warmup = warmup_from.map(|day| day.to_string());
    let body = json!({
        "c_rt_ticks": c_rt.ticks(),
        "entry_cost_multiple_bps": entry_cost_multiple_bps,
        "exit_predicate": exit_predicate_str,
        "family": FAMILY,
        "initial_usdt_ticks": initial_usdt.0,
        "maker_timeout_us": maker_timeout_us,
        "max_symbol_weight_bps": max_symbol_weight_bps,
        "min_entry_basis_bps": min_entry_basis_bps,
        "min_hold_hours": min_hold_hours,
        "min_usdt_buffer_bps": min_usdt_buffer_bps,
        "negative_exit_persistence": negative_exit_persistence,
        "scenario": if stress { "stress" } else { "headline" },
        "symbols": names,
        "trailing_funding_window_hours": trailing_funding_window_hours,
        "warmup_from": warmup,
    });
    sha256_hex(body.to_string().as_bytes())
}

pub fn run_pm_batch(req: &PmBatchRequest) -> Result<PmBatchOutcome, PmBatchError> {
    let refuse = |reason: &str| PmBatchError::Refused(reason.to_owned());
    if req.to < req.from {
        return Err(refuse("--to is before --from"));
    }
    if let Some(warmup) = req.warmup_from {
        if warmup > req.from {
            return Err(refuse("--warmup-from is after --from"));
        }
    }
    if req.to.start_us().micros() >= HOLDOUT_START_US && !req.unlock_holdout {
        return Err(refuse(
            "--to reaches the 2025-10-01 holdout; pass --unlock-holdout",
        ));
    }
    req.strategy
        .validate()
        .map_err(|err| refuse(&err.to_string()))?;
    if req.initial_usdt.0 < 0 {
        return Err(refuse("initial_usdt must be non-negative"));
    }
    if req.symbols.is_empty() {
        return Err(refuse("symbols must not be empty"));
    }
    let universe =
        PmUniverse::default_large_cap_whitelist().map_err(|err| refuse(&err.to_string()))?;
    let mut rules = Vec::with_capacity(req.symbols.len());
    for (idx, symbol) in req.symbols.iter().enumerate() {
        if req.symbols[..idx].contains(symbol) {
            return Err(refuse(&format!("{symbol} is listed twice")));
        }
        let rule = universe
            .rule(symbol)
            .ok_or_else(|| refuse(&format!("{symbol} is not in the PM universe")))?;
        rules.push(rule.clone());
    }
    let prereg_sha256 = sha256_file(&req.prereg)
        .map_err(|err| refuse(&format!("prereg {}: {err}", req.prereg.display())))?;
    let parsed_absences = match &req.mark_absence_csv {
        Some(path) => load_mark_absences_csv(path).map_err(|err| refuse(&err))?,
        None => ParsedMarkAbsences::default(),
    };
    let load_from = req.warmup_from.unwrap_or(req.from);
    let resolved_overlays =
        prepare_overlays(&req.overlays, load_from, req.to).map_err(|err| refuse(&err))?;
    let config_id = pm_config_id(
        &req.symbols,
        &req.strategy,
        req.stress,
        req.initial_usdt,
        req.warmup_from,
    );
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
    let now = now_us().map_err(|err| refuse(&err))?;
    let log = TrialLog::new(&req.trials_log);
    log.begin(StartRecord {
        run_id: &run_id,
        trial_id: &trial,
        config_id: &config_id,
        pinned_root: &pinned_root,
        prereg_sha256: &prereg_sha256,
        attempt: req.attempt,
        family: FAMILY,
        ts: now,
        fold: None,
        segment: Some(&segment),
        role: None,
    })
    .map_err(PmBatchError::Trial)?;
    match execute(req, rules, &parsed_absences, &resolved_overlays, &run_id) {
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
    rules: Vec<PmSymbolRule>,
    parsed_absences: &ParsedMarkAbsences,
    resolved_overlays: &BTreeMap<Symbol, Vec<Overlay>>,
    run_id: &str,
) -> Result<(PmBacktestReport, String, PathBuf), String> {
    let holdout = if req.unlock_holdout {
        UtcMicros::from_micros(i64::MAX)
    } else {
        UtcMicros::from_micros(HOLDOUT_START_US)
    };
    let load_from = req.warmup_from.unwrap_or(req.from);
    let mut tape_slots: Vec<Option<Result<PmSymbolTape, String>>> =
        (0..rules.len()).map(|_| None).collect();
    std::thread::scope(|scope| {
        for (rule, slot) in rules.into_iter().zip(tape_slots.iter_mut()) {
            let data_dir = &req.data_dir;
            let to = req.to;
            scope.spawn(move || {
                let perp_symbol = rule.perp_symbol().as_symbol().clone();
                let mut mark_absences = parsed_absences.venue_wide.clone();
                mark_absences.extend(req.venue_mark_absences.iter().copied());
                if let Some(csv_sym) = parsed_absences.per_symbol.get(&perp_symbol) {
                    mark_absences.extend(csv_sym.iter().copied());
                }
                if let Some(req_sym) = req.mark_absences.get(&perp_symbol) {
                    mark_absences.extend(req_sym.iter().copied());
                }
                let overlays = resolved_overlays
                    .get(&perp_symbol)
                    .cloned()
                    .unwrap_or_default();
                *slot = Some(load_pm_symbol_tape(
                    data_dir,
                    rule,
                    load_from,
                    to,
                    holdout,
                    overlays,
                    mark_absences,
                ));
            });
        }
    });
    let mut tapes = Vec::with_capacity(tape_slots.len());
    for slot in tape_slots {
        tapes.push(slot.expect("every symbol load slot populated")?);
    }
    let sim_cfg = PmSimConfig {
        strategy: req.strategy,
        costs: if req.stress {
            PmCostModel::stress()
        } else {
            PmCostModel::headline()
        },
        initial_usdt: req.initial_usdt,
        score_start: (load_from < req.from).then(|| req.from.start_us()),
        allow_holdout: req.unlock_holdout,
    };
    let prepared = PreparedPmTape::new(&tapes).map_err(|err| err.to_string())?;
    let output = run_pm_carry_prepared(&prepared, &sim_cfg).map_err(|err| err.to_string())?;
    let n_trials = trial_count_total(&req.trials_log).map_err(|err| err.to_string())?;
    let report = build_report(&output, n_trials)
        .map_err(|err| err.to_string())?
        .with_costs(sim_cfg.costs);
    let body = report.canonical_json();
    let digest = sha256_hex(body.as_bytes());
    std::fs::create_dir_all(&req.out_dir).map_err(|err| err.to_string())?;
    let path = req.out_dir.join(format!("{run_id}.json"));
    std::fs::write(&path, format!("{body}\n")).map_err(|err| err.to_string())?;
    Ok((report, digest, path))
}

fn prepare_overlays(
    specs: &[PmOverlay],
    load_from: UtcDate,
    to: UtcDate,
) -> Result<BTreeMap<Symbol, Vec<Overlay>>, String> {
    let window_start = load_from.start_us().micros();
    let window_end = to.next().start_us().micros();
    let mut by_symbol: BTreeMap<Symbol, Vec<Overlay>> = BTreeMap::new();
    for spec in specs {
        if spec.dataset != "um-kline" && spec.dataset != "mark-price-kline" {
            return Err(format!(
                "unsupported overlay dataset {}: expected um-kline or mark-price-kline",
                spec.dataset
            ));
        }
        let shown = spec.path.display();
        let bytes = std::fs::read(&spec.path).map_err(|err| format!("overlay {shown}: {err}"))?;
        let sha256 = sha256_bytes(&bytes);
        if let Some(expected) = spec.sha256 {
            if sha256 != expected {
                return Err(format!("overlay {shown}: sha256 mismatch"));
            }
        }
        let builder =
            ParquetRecordBatchReaderBuilder::try_new(crate::tape::into_parquet_bytes(bytes))
                .map_err(|err| format!("overlay {shown}: {err}"))?;
        let mut col_indices = Vec::with_capacity(2);
        for name in ["symbol", "open_time_us"] {
            let idx = builder
                .schema()
                .index_of(name)
                .map_err(|_| format!("overlay {shown}: missing column {name}"))?;
            col_indices.push(idx);
        }
        let mask = ProjectionMask::roots(builder.parquet_schema(), col_indices);
        let reader = builder
            .with_projection(mask)
            .build()
            .map_err(|err| format!("overlay {shown}: {err}"))?;
        let mut overlay_symbol: Option<Symbol> = None;
        let mut overlaps = false;
        for batch in reader {
            let batch = batch.map_err(|err| format!("overlay {shown}: {err}"))?;
            let symbols = column::<StringArray>(&batch, "symbol")
                .map_err(|err| format!("overlay {shown}: {err}"))?;
            let opens = column::<Int64Array>(&batch, "open_time_us")
                .map_err(|err| format!("overlay {shown}: {err}"))?;
            for row in 0..batch.num_rows() {
                let sym = Symbol::new(symbols.value(row))
                    .map_err(|err| format!("overlay {shown}: row {row} symbol: {err}"))?;
                match &overlay_symbol {
                    Some(seen) if seen != &sym => {
                        return Err(format!("overlay {shown}: mixes symbols {seen} and {sym}"));
                    }
                    None => overlay_symbol = Some(sym),
                    Some(_) => {}
                }
                let open_us = opens.value(row);
                if open_us >= window_start && open_us < window_end {
                    overlaps = true;
                }
            }
        }
        let Some(symbol) = overlay_symbol else {
            return Err(format!("overlay {shown}: contains no rows"));
        };
        if overlaps {
            by_symbol.entry(symbol).or_default().push(Overlay {
                dataset: spec.dataset.clone(),
                path: spec.path.clone(),
                sha256,
            });
        }
    }
    Ok(by_symbol)
}

fn now_us() -> Result<i64, String> {
    let elapsed = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map_err(|err| format!("system clock before UNIX_EPOCH: {err}"))?;
    i64::try_from(elapsed.as_micros()).map_err(|_| "system clock timestamp overflow".to_owned())
}

pub fn load_pm_symbol_tape(
    data_dir: &Path,
    rule: PmSymbolRule,
    from: UtcDate,
    to: UtcDate,
    holdout: UtcMicros,
    overlays: Vec<Overlay>,
    mark_absences: Vec<MarkAbsence>,
) -> Result<PmSymbolTape, String> {
    let perp_symbol = rule.perp_symbol().as_symbol();
    let cfg = TapeConfig {
        holdout_start: holdout,
        overlays,
        funding_root: data_dir.to_path_buf(),
        include_premium: false,
    };
    let (tape_res, spot_res) = std::thread::scope(|scope| {
        let spot_handle =
            scope.spawn(|| read_spot(data_dir, rule.spot_symbol(), from, to, holdout));
        let tape = Tape::load(data_dir, perp_symbol, from, to, &cfg)
            .map_err(|err| format!("{perp_symbol}: {err}"));
        let spot = spot_handle.join().expect("spot reader thread panicked");
        (tape, spot)
    });
    let tape = tape_res?;
    let spot = spot_res?;
    Ok(PmSymbolTape {
        rule,
        spot,
        perp: tape.bars,
        mark: tape.marks,
        funding: tape.funding,
        mark_absences,
    })
}

/// `{root}/parquet/spot-kline/symbol=<SYM>/date=<day>/part.parquet` for each
/// inclusive day. Same column contract as the um-kline reader in `tape`.
fn read_spot(
    root: &Path,
    symbol: &SpotSymbol,
    from: UtcDate,
    to: UtcDate,
    holdout: UtcMicros,
) -> Result<Vec<Bar>, String> {
    let mut days = Vec::new();
    let mut day = from;
    loop {
        days.push(day);
        if day == to {
            break;
        }
        day = day.next();
    }
    let workers = std::thread::available_parallelism()
        .map(usize::from)
        .unwrap_or(1)
        .min(days.len().max(1));
    if workers <= 1 || days.len() <= 2 {
        let mut bars = Vec::with_capacity(days.len().saturating_mul(1_440));
        for d in days {
            let path = root
                .join("parquet/spot-kline")
                .join(format!("symbol={symbol}"))
                .join(format!("date={d}"))
                .join("part.parquet");
            bars.extend(read_kline_file(&path, symbol, holdout)?);
        }
        return Ok(bars);
    }
    let chunk_size = days.len().div_ceil(workers);
    let mut chunks: Vec<Option<Result<Vec<Bar>, String>>> =
        (0..days.chunks(chunk_size).len()).map(|_| None).collect();
    std::thread::scope(|scope| {
        for (day_chunk, slot) in days.chunks(chunk_size).zip(chunks.iter_mut()) {
            scope.spawn(move || {
                let mut local = Vec::with_capacity(day_chunk.len().saturating_mul(1_440));
                for &d in day_chunk {
                    let path = root
                        .join("parquet/spot-kline")
                        .join(format!("symbol={symbol}"))
                        .join(format!("date={d}"))
                        .join("part.parquet");
                    match read_kline_file(&path, symbol, holdout) {
                        Ok(day_bars) => local.extend(day_bars),
                        Err(err) => {
                            *slot = Some(Err(err));
                            return;
                        }
                    }
                }
                *slot = Some(Ok(local));
            });
        }
    });
    let mut bars = Vec::with_capacity(days.len().saturating_mul(1_440));
    for slot in chunks {
        bars.extend(slot.expect("every spot chunk populated")?);
    }
    Ok(bars)
}

fn read_kline_file(
    path: &Path,
    symbol: &SpotSymbol,
    holdout: UtcMicros,
) -> Result<Vec<Bar>, String> {
    let shown = path.display();
    let bytes =
        std::fs::read(path).map_err(|err| format!("missing parquet file {shown}: {err}"))?;
    let builder = ParquetRecordBatchReaderBuilder::try_new(crate::tape::into_parquet_bytes(bytes))
        .map_err(|err| format!("{shown}: {err}"))?;
    let scale = builder.schema().metadata().get("parangsae.scale").cloned();
    if scale.as_deref() != Some("100000000") {
        return Err(format!("{shown}: parquet scale is {scale:?}"));
    }
    const COLS: [&str; 11] = [
        "symbol",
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
    ];
    let mut col_indices = Vec::with_capacity(COLS.len());
    for name in COLS {
        let idx = builder
            .schema()
            .index_of(name)
            .map_err(|_| format!("missing column {name}"))?;
        col_indices.push(idx);
    }
    let mask = ProjectionMask::roots(builder.parquet_schema(), col_indices);
    let reader = builder
        .with_projection(mask)
        .with_batch_size(1_440)
        .build()
        .map_err(|err| format!("{shown}: {err}"))?;
    let mut bars = Vec::with_capacity(1_440);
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
                let raw = array.value(row);
                if raw <= 0 {
                    return Err(format!("{shown}: non-positive price at row {row}"));
                }
                Price::from_ticks(raw).map_err(|_| format!("{shown}: bad price"))
            };
            let open_us = open_t.value(row);
            let close_us = close_t.value(row);
            let avail_us = avail.value(row);
            let min_avail = open_us
                .checked_add(ONE_MINUTE_US)
                .ok_or_else(|| format!("{shown}: open_time overflow at row {row}"))?;
            if close_us < open_us || avail_us <= close_us || avail_us < min_avail {
                return Err(format!("{shown}: invalid bar timestamps at row {row}"));
            }
            let bar_open = price(open)?;
            let bar_high = price(high)?;
            let bar_low = price(low)?;
            let bar_close = price(close)?;
            if bar_low > bar_open
                || bar_open > bar_high
                || bar_low > bar_close
                || bar_close > bar_high
            {
                return Err(format!("{shown}: invalid OHLC order at row {row}"));
            }
            let bar_count = count.value(row);
            if bar_count < 0 {
                return Err(format!("{shown}: negative trade count at row {row}"));
            }
            bars.push(Bar {
                open_time: UtcMicros::from_micros(open_us),
                close_time: UtcMicros::from_micros(close_us),
                available: UtcMicros::from_micros(avail_us),
                open: bar_open,
                high: bar_high,
                low: bar_low,
                close: bar_close,
                volume: Qty::from_ticks(volume.value(row))
                    .map_err(|_| format!("{shown}: bad volume"))?,
                count: bar_count,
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
