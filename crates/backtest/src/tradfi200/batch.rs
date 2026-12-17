//! Batch backtest runner and zero-tick-parity fast parameter sweep over pre-indexed tapes.
//!
//! `run_batch` feeds a [`PreparedTradFiTape`] incrementally through [`TradFi200Engine`],
//! matching live streaming 0-tick bit-for-bit. `run_sweep` pre-extracts the 200-signal
//! [`SignalBundle`] and [`RegimeVerdict`] once per symbol-bar and replays Stage 1-4
//! aggregation, portfolio allocation, and next-bar-open execution across multiple
//! [`TradFi200Config`]s with 0-tick parity against independent `run_batch` runs.

use std::collections::{BTreeMap, BTreeSet};

use parangsae_core::{
    BarInterval, DecisionTime, Observation, Price, RegimeVerdict, ResampledBar, SignalBundle,
    Symbol, UtcMicros,
};
use parangsae_signals::{BasisRow, CrossAssetSnapshot, FundingRow};

use crate::tradfi200::engine::{eval_symbol_bundle, TradFi200Engine};
use crate::tradfi200::types::{
    d1_decision_us, d1_rth_open_us, enforce_tradfi_fence, BacktestSummary, PortfolioStepOutcome,
    SymbolSpec, TradFi200Config, TradFi200Error,
};

/// Pre-sorted causal observation streams for one symbol.
#[derive(Clone, Debug)]
pub struct PreparedSymbolTape {
    pub spec: SymbolSpec,
    pub bars_m1: Vec<Observation<ResampledBar>>,
    pub bars_m5: Vec<Observation<ResampledBar>>,
    pub bars_m15: Vec<Observation<ResampledBar>>,
    pub bars_h1: Vec<Observation<ResampledBar>>,
    pub bars_h4: Vec<Observation<ResampledBar>>,
    pub bars_d1: Vec<Observation<ResampledBar>>,
    pub funding: Vec<Observation<FundingRow>>,
    pub basis: Vec<Observation<BasisRow>>,
    pub cross_asset: Vec<Observation<CrossAssetSnapshot>>,
}

impl PreparedSymbolTape {
    pub fn new(spec: SymbolSpec) -> Self {
        Self {
            spec,
            bars_m1: Vec::new(),
            bars_m5: Vec::new(),
            bars_m15: Vec::new(),
            bars_h1: Vec::new(),
            bars_h4: Vec::new(),
            bars_d1: Vec::new(),
            funding: Vec::new(),
            basis: Vec::new(),
            cross_asset: Vec::new(),
        }
    }

    pub fn primary_bars(&self, interval: BarInterval) -> &[Observation<ResampledBar>] {
        match interval {
            BarInterval::M1 => &self.bars_m1,
            BarInterval::M5 => &self.bars_m5,
            BarInterval::M15 => &self.bars_m15,
            BarInterval::H1 => &self.bars_h1,
            BarInterval::H4 => &self.bars_h4,
            BarInterval::D1 => &self.bars_d1,
        }
    }

    fn verify_fences(&self) -> Result<i64, TradFi200Error> {
        let mut max_ts = i64::MIN;
        for slice in [
            &self.bars_m1,
            &self.bars_m5,
            &self.bars_m15,
            &self.bars_h1,
            &self.bars_h4,
            &self.bars_d1,
        ] {
            for obs in slice {
                enforce_tradfi_fence(obs.value().open_time())?;
                enforce_tradfi_fence(obs.value().close_time())?;
                max_ts = max_ts.max(obs.value().close_time().micros());
            }
        }
        for obs in &self.funding {
            enforce_tradfi_fence(obs.value().funding_time())?;
            max_ts = max_ts.max(obs.value().funding_time().micros());
        }
        for obs in &self.basis {
            enforce_tradfi_fence(obs.value().timestamp)?;
            max_ts = max_ts.max(obs.value().timestamp.micros());
        }
        for obs in &self.cross_asset {
            enforce_tradfi_fence(obs.timestamps().available_ts.micros())?;
            max_ts = max_ts.max(obs.timestamps().available_ts.micros().micros());
        }
        Ok(max_ts)
    }
}

/// Complete multi-symbol historical tape validated against the TradFi holdout fence.
#[derive(Clone, Debug)]
pub struct PreparedTradFiTape {
    pub primary_interval: BarInterval,
    pub symbols: Vec<PreparedSymbolTape>,
    pub benchmark_d1: Vec<Observation<ResampledBar>>,
    pub benchmark_h1: Vec<Observation<ResampledBar>>,
    pub qqq_d1: Vec<Observation<ResampledBar>>,
    pub btc_d1: Vec<Observation<ResampledBar>>,
    pub holdout_files: usize,
    pub max_ts_us: i64,
}

impl PreparedTradFiTape {
    pub fn new(
        primary_interval: BarInterval,
        symbols: Vec<PreparedSymbolTape>,
        benchmark_d1: Vec<Observation<ResampledBar>>,
        benchmark_h1: Vec<Observation<ResampledBar>>,
        qqq_d1: Vec<Observation<ResampledBar>>,
        btc_d1: Vec<Observation<ResampledBar>>,
    ) -> Result<Self, TradFi200Error> {
        if symbols.is_empty() {
            return Err(TradFi200Error::InvalidConfig("tape has no symbols"));
        }
        let mut seen = BTreeSet::new();
        let mut max_ts = i64::MIN;
        for sym_tape in &symbols {
            if !seen.insert(sym_tape.spec.symbol.clone()) {
                return Err(TradFi200Error::DuplicateSymbol(
                    sym_tape.spec.symbol.as_str().to_owned(),
                ));
            }
            max_ts = max_ts.max(sym_tape.verify_fences()?);
        }
        for slice in [&benchmark_d1, &benchmark_h1, &qqq_d1, &btc_d1] {
            for obs in slice {
                enforce_tradfi_fence(obs.value().open_time())?;
                enforce_tradfi_fence(obs.value().close_time())?;
                max_ts = max_ts.max(obs.value().close_time().micros());
            }
        }
        Ok(Self {
            primary_interval,
            symbols,
            benchmark_d1,
            benchmark_h1,
            qqq_d1,
            btc_d1,
            holdout_files: 0,
            max_ts_us: max_ts,
        })
    }

    /// Collect the canonical sorted decision timeline across all primary bars in the tape.
    ///
    /// For `BarInterval::D1`, uses [`d1_decision_us`] (strictly after `bar.close_time()`
    /// and strictly before the next trading day's close, anchored to `14:30 UTC` RTH).
    /// For intraday intervals, uses `obs.timestamps().available_ts`.
    pub fn decision_timeline(&self) -> Vec<DecisionTime> {
        let mut ts_set = BTreeSet::new();
        for sym_tape in &self.symbols {
            let is_perp = sym_tape.spec.meta.is_perp;
            for obs in sym_tape.primary_bars(self.primary_interval) {
                let d_us = if self.primary_interval == BarInterval::D1 {
                    d1_decision_us(obs.value().open_time(), is_perp).micros()
                } else {
                    obs.timestamps().available_ts.micros().micros()
                };
                ts_set.insert(d_us);
            }
        }
        ts_set
            .into_iter()
            .map(|us| DecisionTime::from_micros(UtcMicros::from_micros(us)))
            .collect()
    }
}

/// Complete output of one batch backtest execution.
#[derive(Clone, Debug)]
pub struct BatchRunResult {
    pub summary: BacktestSummary,
    pub steps: Vec<PortfolioStepOutcome>,
    pub trace_jsonl: Option<String>,
}

#[derive(Default)]
struct SymbolCursors {
    m1: usize,
    m5: usize,
    m15: usize,
    h1: usize,
    h4: usize,
    d1: usize,
    funding: usize,
    basis: usize,
    cross_asset: usize,
}

#[derive(Default)]
struct BenchCursors {
    bench_d1: usize,
    bench_h1: usize,
    qqq_d1: usize,
    btc_d1: usize,
}

/// Run a full causal batch backtest over `tape`, feeding observations incrementally into
/// [`TradFi200Engine`] with 0-tick bit-exact parity to live streaming.
pub fn run_batch(
    tape: &PreparedTradFiTape,
    config: TradFi200Config,
    session_loss_bps: u16,
    keep_steps: bool,
) -> Result<BatchRunResult, TradFi200Error> {
    if tape.primary_interval != config.primary_interval {
        return Err(TradFi200Error::InvalidConfig(
            "tape primary_interval mismatches config.primary_interval",
        ));
    }
    let specs: Vec<SymbolSpec> = tape.symbols.iter().map(|s| s.spec.clone()).collect();
    let mut engine = TradFi200Engine::with_options(specs, config, true, session_loss_bps)?;

    let timeline = tape.decision_timeline();
    let mut cursors: Vec<SymbolCursors> = (0..tape.symbols.len())
        .map(|_| SymbolCursors::default())
        .collect();
    let mut bench_cur = BenchCursors::default();
    let mut steps = if keep_steps {
        Vec::with_capacity(timeline.len())
    } else {
        Vec::new()
    };

    for decision in timeline {
        let decision_us = decision.micros().micros();
        advance_benchmarks(&mut engine, tape, &mut bench_cur, decision_us)?;

        let mut active_symbols = Vec::new();
        let mut opens = BTreeMap::new();
        let mut open_ts_opt: Option<UtcMicros> = None;

        for (idx, sym_tape) in tape.symbols.iter().enumerate() {
            let sym = &sym_tape.spec.symbol;
            let cur = &mut cursors[idx];
            let primary_pushed = advance_symbol_streams(
                &mut engine,
                sym,
                sym_tape,
                cur,
                tape.primary_interval,
                decision_us,
            )?;
            if let Some(bar) = primary_pushed {
                active_symbols.push(sym.clone());
                opens.insert(sym.clone(), (bar.open(), bar.count()));
                let bar_exec_ts = if tape.primary_interval == BarInterval::D1 {
                    d1_rth_open_us(bar.open_time())
                } else {
                    bar.open_time()
                };
                open_ts_opt = Some(match open_ts_opt {
                    Some(prev) if prev.micros() >= bar_exec_ts.micros() => prev,
                    _ => bar_exec_ts,
                });
            }
        }

        if active_symbols.is_empty() {
            continue;
        }
        let opens_arg = open_ts_opt.map(|ts| (ts, &opens));
        let outcome = engine.evaluate_portfolio(decision, &active_symbols, opens_arg)?;
        if keep_steps {
            steps.push(outcome);
        }
    }

    let summary = engine.summary()?;
    let trace_jsonl = if config.record_tla_trace {
        Some(engine.export_trace_jsonl()?)
    } else {
        None
    };

    Ok(BatchRunResult {
        summary,
        steps,
        trace_jsonl,
    })
}

struct PrecomputedStep {
    decision: DecisionTime,
    open_ts: Option<UtcMicros>,
    opens: BTreeMap<Symbol, (Price, u64)>,
    close_marks: BTreeMap<Symbol, Price>,
    evaluations: Vec<(Symbol, SignalBundle, RegimeVerdict)>,
}

/// Fast multi-config sweep sharing a single 200-signal + regime extraction pass across
/// all `configs` (e.g. the 3 pre-registered deadbands `0.20`, `0.15`, `0.25`).
///
/// Guarantees 0-tick bit-exact parity with calling `run_batch` independently for each config.
/// All configs must share the same `primary_interval` and `regime` configuration.
pub fn run_sweep(
    tape: &PreparedTradFiTape,
    configs: &[TradFi200Config],
    session_loss_bps: u16,
    keep_steps: bool,
) -> Result<Vec<BatchRunResult>, TradFi200Error> {
    if configs.is_empty() {
        return Ok(Vec::new());
    }
    let base = configs[0];
    for cfg in configs {
        if cfg.primary_interval != tape.primary_interval {
            return Err(TradFi200Error::InvalidConfig(
                "sweep config primary_interval mismatches tape",
            ));
        }
        if cfg.regime != base.regime {
            return Err(TradFi200Error::InvalidConfig(
                "all sweep configs must share one RegimeConfig",
            ));
        }
    }

    // Pass 1: Extract every SignalBundle and RegimeVerdict ONCE.
    let specs: Vec<SymbolSpec> = tape.symbols.iter().map(|s| s.spec.clone()).collect();
    let mut extractor = TradFi200Engine::with_options(specs.clone(), base, true, session_loss_bps)?;
    let timeline = tape.decision_timeline();
    let mut cursors: Vec<SymbolCursors> = (0..tape.symbols.len())
        .map(|_| SymbolCursors::default())
        .collect();
    let mut bench_cur = BenchCursors::default();
    let mut precomputed = Vec::with_capacity(timeline.len());

    // We need access to per-symbol bundle+verdict without coupling to one AggregationConfig,
    // so drive `evaluate_symbol_step` on `extractor` solely to capture exact `(bundle, verdict)`.
    for decision in timeline {
        let decision_us = decision.micros().micros();
        advance_benchmarks(&mut extractor, tape, &mut bench_cur, decision_us)?;

        let mut active_symbols = Vec::new();
        let mut opens = BTreeMap::new();
        let mut close_marks = BTreeMap::new();
        let mut open_ts_opt: Option<UtcMicros> = None;

        for (idx, sym_tape) in tape.symbols.iter().enumerate() {
            let sym = &sym_tape.spec.symbol;
            let cur = &mut cursors[idx];
            let primary_pushed = advance_symbol_streams(
                &mut extractor,
                sym,
                sym_tape,
                cur,
                tape.primary_interval,
                decision_us,
            )?;
            if let Some(bar) = primary_pushed {
                active_symbols.push(sym.clone());
                opens.insert(sym.clone(), (bar.open(), bar.count()));
                close_marks.insert(sym.clone(), bar.close());
                let bar_exec_ts = if tape.primary_interval == BarInterval::D1 {
                    d1_rth_open_us(bar.open_time())
                } else {
                    bar.open_time()
                };
                open_ts_opt = Some(match open_ts_opt {
                    Some(prev) if prev.micros() >= bar_exec_ts.micros() => prev,
                    _ => bar_exec_ts,
                });
            }
        }

        if active_symbols.is_empty() {
            continue;
        }
        let mut evaluations = Vec::with_capacity(active_symbols.len());
        for sym in &active_symbols {
            let step = extractor.evaluate_symbol_step(
                sym,
                decision,
                crate::tradfi200::TlaTraceEventKind::Commit,
            )?;
            evaluations.push((sym.clone(), step.bundle, step.verdict));
        }
        precomputed.push(PrecomputedStep {
            decision,
            open_ts: open_ts_opt,
            opens,
            close_marks,
            evaluations,
        });
    }

    // Pass 2: Replay Stage 1-4 aggregation + portfolio caps + execution for each config.
    let mut results = Vec::with_capacity(configs.len());
    for &cfg in configs {
        let mut engine = TradFi200Engine::with_options(specs.clone(), cfg, true, session_loss_bps)?;
        // Pre-load funding observations so funding settlement matches streaming identically.
        for sym_tape in &tape.symbols {
            for f in &sym_tape.funding {
                engine.push_funding(&sym_tape.spec.symbol, f.clone())?;
            }
        }
        let mut steps = if keep_steps {
            Vec::with_capacity(precomputed.len())
        } else {
            Vec::new()
        };
        for item in &precomputed {
            let opens_arg = item.open_ts.map(|ts| (ts, &item.opens));
            let outcome = engine.apply_precomputed_step(
                item.decision,
                &item.evaluations,
                opens_arg,
                &item.close_marks,
            )?;
            if keep_steps {
                steps.push(outcome);
            }
        }
        let summary = engine.summary()?;
        let trace_jsonl = if cfg.record_tla_trace {
            Some(engine.export_trace_jsonl()?)
        } else {
            None
        };
        results.push(BatchRunResult {
            summary,
            steps,
            trace_jsonl,
        });
    }
    Ok(results)
}

/// Extract raw 200-signal `(bundle, verdict)` snapshots across `tape` for research
/// diagnostics (e.g. Effective Rank `184 -> 7` and correlation matrices).
pub fn extract_bundles(
    tape: &PreparedTradFiTape,
    config: TradFi200Config,
) -> Result<Vec<(DecisionTime, Symbol, SignalBundle, RegimeVerdict)>, TradFi200Error> {
    let specs: Vec<SymbolSpec> = tape.symbols.iter().map(|s| s.spec.clone()).collect();
    let mut engine = TradFi200Engine::with_options(specs, config, true, 10_000)?;
    let timeline = tape.decision_timeline();
    let mut cursors: Vec<SymbolCursors> = (0..tape.symbols.len())
        .map(|_| SymbolCursors::default())
        .collect();
    let mut bench_cur = BenchCursors::default();
    let mut out = Vec::new();

    for decision in timeline {
        let decision_us = decision.micros().micros();
        advance_benchmarks(&mut engine, tape, &mut bench_cur, decision_us)?;
        for (idx, sym_tape) in tape.symbols.iter().enumerate() {
            let sym = &sym_tape.spec.symbol;
            let cur = &mut cursors[idx];
            if advance_symbol_streams(
                &mut engine,
                sym,
                sym_tape,
                cur,
                tape.primary_interval,
                decision_us,
            )?
            .is_some()
            {
                let step = engine.evaluate_symbol_step(
                    sym,
                    decision,
                    crate::tradfi200::TlaTraceEventKind::Commit,
                )?;
                out.push((decision, sym.clone(), step.bundle, step.verdict));
            }
        }
    }
    let _ = eval_symbol_bundle;
    Ok(out)
}

fn advance_benchmarks(
    engine: &mut TradFi200Engine,
    tape: &PreparedTradFiTape,
    cur: &mut BenchCursors,
    decision_us: i64,
) -> Result<(), TradFi200Error> {
    while cur.bench_d1 < tape.benchmark_d1.len()
        && tape.benchmark_d1[cur.bench_d1]
            .timestamps()
            .available_ts
            .micros()
            .micros()
            <= decision_us
    {
        engine.push_benchmark_d1(tape.benchmark_d1[cur.bench_d1].clone())?;
        cur.bench_d1 += 1;
    }
    while cur.bench_h1 < tape.benchmark_h1.len()
        && tape.benchmark_h1[cur.bench_h1]
            .timestamps()
            .available_ts
            .micros()
            .micros()
            <= decision_us
    {
        engine.push_benchmark_h1(tape.benchmark_h1[cur.bench_h1].clone())?;
        cur.bench_h1 += 1;
    }
    while cur.qqq_d1 < tape.qqq_d1.len()
        && tape.qqq_d1[cur.qqq_d1]
            .timestamps()
            .available_ts
            .micros()
            .micros()
            <= decision_us
    {
        engine.push_qqq_d1(tape.qqq_d1[cur.qqq_d1].clone())?;
        cur.qqq_d1 += 1;
    }
    while cur.btc_d1 < tape.btc_d1.len()
        && tape.btc_d1[cur.btc_d1]
            .timestamps()
            .available_ts
            .micros()
            .micros()
            <= decision_us
    {
        engine.push_btc_d1(tape.btc_d1[cur.btc_d1].clone())?;
        cur.btc_d1 += 1;
    }
    Ok(())
}

fn advance_symbol_streams(
    engine: &mut TradFi200Engine,
    sym: &Symbol,
    tape: &PreparedSymbolTape,
    cur: &mut SymbolCursors,
    primary_interval: BarInterval,
    decision_us: i64,
) -> Result<Option<ResampledBar>, TradFi200Error> {
    let mut latest_primary: Option<ResampledBar> = None;

    macro_rules! push_bars {
        ($vec:expr, $idx:expr, $iv:expr) => {
            while $idx < $vec.len()
                && $vec[$idx].timestamps().available_ts.micros().micros() <= decision_us
            {
                let obs = $vec[$idx].clone();
                if $iv == primary_interval {
                    latest_primary = Some(*obs.value());
                }
                engine.push_bar(sym, obs)?;
                $idx += 1;
            }
        };
    }

    push_bars!(tape.bars_m1, cur.m1, BarInterval::M1);
    push_bars!(tape.bars_m5, cur.m5, BarInterval::M5);
    push_bars!(tape.bars_m15, cur.m15, BarInterval::M15);
    push_bars!(tape.bars_h1, cur.h1, BarInterval::H1);
    push_bars!(tape.bars_h4, cur.h4, BarInterval::H4);
    push_bars!(tape.bars_d1, cur.d1, BarInterval::D1);

    while cur.funding < tape.funding.len()
        && tape.funding[cur.funding]
            .timestamps()
            .available_ts
            .micros()
            .micros()
            <= decision_us
    {
        engine.push_funding(sym, tape.funding[cur.funding].clone())?;
        cur.funding += 1;
    }
    while cur.basis < tape.basis.len()
        && tape.basis[cur.basis]
            .timestamps()
            .available_ts
            .micros()
            .micros()
            <= decision_us
    {
        engine.push_basis(sym, tape.basis[cur.basis].clone())?;
        cur.basis += 1;
    }
    while cur.cross_asset < tape.cross_asset.len()
        && tape.cross_asset[cur.cross_asset]
            .timestamps()
            .available_ts
            .micros()
            .micros()
            <= decision_us
    {
        engine.push_cross_asset(sym, tape.cross_asset[cur.cross_asset].clone())?;
        cur.cross_asset += 1;
    }

    Ok(latest_primary)
}
