//! Honest `benchmark-checklist` benchmark for the 200-signal TradFi engine.
//!
//! Runs 5 alternating rounds of:
//! - Mode A (`micro_signals_regime`): `CausalFrame` -> `FeatureSlab` -> `evaluate_all_200_into` -> `RthRegimeClassifier::classify`
//! - Mode B (`e2e_full_pipeline`): full end-to-end `TradFi200Engine` (`CausalFeed` -> `CausalFrame` ->
//!   `FeatureSlab` -> `evaluate_all_200` -> `RthRegimeClassifier` -> `aggregate_for_symbol` ->
//!   `allocate_portfolio` -> `MultiSymbolRiskGate` + next-bar-open execution)
//!
//! Reports median, min..max range, p50, p99, p99.9 (ns/symbol-bar), throughput (symbol-bars/sec),
//! abstain/veto/conflict/error counts, and a non-zero deterministic checksum proving work happened.

#![forbid(unsafe_code)]
#![deny(clippy::float_arithmetic)]
#![deny(clippy::cast_precision_loss)]

use std::collections::BTreeMap;
use std::hint::black_box;
use std::time::Instant;

use parangsae_backtest::tradfi200::{
    d1_rth_open_us, PreparedSymbolTape, PreparedTradFiTape, SymbolSpec, TradFi200Config,
    TradFi200Engine,
};
use parangsae_core::{
    AvailableTs, BarInterval, EventTs, Notional, Observation, Price, Qty, Ratio, ReceivedTs,
    ResampledBar, Symbol, Timestamps, UtcMicros,
};
use parangsae_regime::RthRegimeClassifier;
use parangsae_signals::{
    basis_observation, funding_observation, BasisRow, CrossAssetSnapshot, InstrumentMeta, PairId,
};

const SCALE: i64 = 100_000_000;
const DAY_US: i64 = 86_400_000_000;
const HOUR_US: i64 = 3_600_000_000;
const NUM_ROUNDS: usize = 5;
const WARMUP_DAYS: usize = 160;
const MEASURED_DAYS: usize = 300;

struct RunMetrics {
    elapsed_ns: u128,
    symbol_bars: u64,
    p50_ns: u64,
    p99_ns: u64,
    p999_ns: u64,
    throughput_per_sec: u64,
    active_votes: u64,
    abstain_votes: u64,
    veto_count: u64,
    standdown_count: u64,
    conflict_count: u64,
    trades_executed: u64,
    errors: u64,
    checksum: u64,
}

fn sym(name: &str) -> Symbol {
    Symbol::new(name).expect("valid symbol")
}

fn px(cents: i64) -> Price {
    Price::from_ticks(cents * 1_000_000).expect("valid price")
}

fn build_benchmark_tape(total_calendar_days: i64) -> PreparedTradFiTape {
    let universe: [(&str, InstrumentMeta, i64); 10] = [
        ("NVDAUSDT", InstrumentMeta::us_equity_perp(), 14_000),
        ("AAPLUSDT", InstrumentMeta::us_equity_perp(), 22_000),
        ("MSFTUSDT", InstrumentMeta::us_equity_perp(), 43_000),
        ("AMZNUSDT", InstrumentMeta::us_equity_perp(), 21_000),
        ("TSLAUSDT", InstrumentMeta::us_equity_perp(), 32_000),
        ("COINUSDT", InstrumentMeta::crypto_proxy_perp(), 24_000),
        ("MSTRUSDT", InstrumentMeta::crypto_proxy_perp(), 31_000),
        (
            "XAUUSDT",
            InstrumentMeta::metals_perp().with_pair_leg(PairId::XagXau, -1),
            275_000,
        ),
        (
            "XAGUSDT",
            InstrumentMeta::metals_perp().with_pair_leg(PairId::XagXau, 1),
            3_300,
        ),
        (
            "CLUSDT",
            InstrumentMeta::energy_perp().with_pair_leg(PairId::ClBz, 1),
            7_200,
        ),
    ];

    // Anchor on Monday 2024-01-08 00:00:00 UTC (aligned to BarInterval::D1), well below TradFi holdout fence.
    let base_us: i64 = 1_704_672_000_000_000;
    let mut sym_tapes = Vec::with_capacity(universe.len());

    for (s_idx, (name, meta, base_c)) in universe.into_iter().enumerate() {
        let mut tape = PreparedSymbolTape::new(SymbolSpec::new(sym(name), meta));
        let interval_h = meta.default_funding_cadence.hours();
        let slots = 24 / i64::from(interval_h);
        for d in 0..(total_calendar_days + 2) {
            let rate_ticks = 8_000 + (((d + s_idx as i64) % 7) - 3) * 6_000;
            for slot in 0..slots {
                let fund_ts = UtcMicros::from_micros(
                    base_us + d * DAY_US + slot * i64::from(interval_h) * HOUR_US,
                );
                tape.funding.push(
                    funding_observation(
                        fund_ts,
                        Ratio::from_ticks(rate_ticks),
                        interval_h,
                        ReceivedTs::from_micros(UtcMicros::from_micros(
                            fund_ts.micros() + 60_000_000,
                        )),
                    )
                    .expect("funding"),
                );
            }
        }
        let mut cur_c = base_c;
        for d in 0..total_calendar_days {
            if d % 7 == 5 || d % 7 == 6 {
                continue;
            }
            let phase = (d / 45 + s_idx as i64) % 4;
            let trend = match phase {
                0 => 28,
                1 => -22,
                2 => 14,
                _ => -16,
            };
            let osc = (((d * 29 + s_idx as i64 * 17) % 19) - 9) * 7;
            let open_c = cur_c;
            let close_c = (open_c + trend + osc).max(500);
            let high_c = open_c.max(close_c) + 110 + (d % 5) * 18;
            let low_c = (open_c.min(close_c) - 105 - (d % 4) * 15).max(250);
            let vol = 40_000 + ((d * 13 + s_idx as i64 * 7) % 35_000);

            let open_us = base_us + d * DAY_US;
            let quote = i64::try_from((vol as i128 * close_c as i128 / 100) * SCALE as i128)
                .ok()
                .and_then(|t| Notional::from_ticks(t).ok());
            let taker = quote.and_then(|q| {
                let ratio = 45 + ((d + s_idx as i64) % 15);
                let t = i64::try_from(i128::from(q.ticks()) * i128::from(ratio) / 100).ok()?;
                Notional::from_ticks(t).ok()
            });
            let bar = ResampledBar::new_with_flow(
                UtcMicros::from_micros(open_us),
                BarInterval::D1,
                px(open_c),
                px(high_c),
                px(low_c),
                px(close_c),
                Qty::from_ticks(vol * SCALE).expect("vol"),
                1_500,
                quote,
                taker,
            )
            .expect("bar");
            let close_ts = bar.close_time();
            let ts = Timestamps {
                event_ts: EventTs::from_micros(close_ts),
                available_ts: AvailableTs::from_micros(close_ts),
                received_ts: ReceivedTs::from_micros(close_ts),
            };
            tape.bars_d1.push(Observation::new(ts, bar));

            let basis_row = BasisRow::new(
                close_ts,
                px(close_c),
                px((close_c - 6 + (d % 11)).max(250)),
                px(close_c),
                None,
            );
            tape.basis.push(basis_observation(
                basis_row,
                AvailableTs::from_micros(close_ts),
                ReceivedTs::from_micros(close_ts),
            ));

            let mut snap = CrossAssetSnapshot::empty();
            snap.beta_resid_bench_ticks = [
                Some(osc * 1_000_000),
                Some(trend * 1_500_000),
                Some(trend * 2_000_000),
                Some(trend * 1_800_000),
                Some(trend * 1_400_000),
                Some(trend * 1_000_000),
            ];
            snap.xsec_rank_ticks = [
                Some((s_idx as i64 - 4) * 15_000_000),
                Some((s_idx as i64 - 4) * 12_000_000),
                Some((s_idx as i64 - 4) * 10_000_000),
                Some((s_idx as i64 - 4) * 11_000_000),
                Some((4 - s_idx as i64) * 9_000_000),
                Some((4 - s_idx as i64) * 8_000_000),
                Some((s_idx as i64 - 4) * 10_000_000),
                Some((s_idx as i64 - 4) * 7_000_000),
                Some((s_idx as i64 - 4) * 6_000_000),
            ];
            snap.cluster_breadth = 5;
            snap.cluster_dispersion_ratio_bps = 12_000;
            snap.crypto_proxy_active_share_bps = 2_000;
            tape.cross_asset.push(Observation::new(ts, snap));

            cur_c = close_c;
        }
        sym_tapes.push(tape);
    }

    let mut bench = Vec::new();
    let mut spy_c = 50_000i64;
    for d in 0..total_calendar_days {
        if d % 7 == 5 || d % 7 == 6 {
            continue;
        }
        let open_us = base_us + d * DAY_US;
        let open_c = spy_c;
        let close_c = (open_c + 18 + ((d % 7) - 3) * 9).max(1_000);
        let bar = ResampledBar::new_with_flow(
            UtcMicros::from_micros(open_us),
            BarInterval::D1,
            px(open_c),
            px(open_c.max(close_c) + 80),
            px((open_c.min(close_c) - 80).max(500)),
            px(close_c),
            Qty::from_ticks(120_000 * SCALE).expect("vol"),
            4_000,
            None,
            None,
        )
        .expect("bench bar");
        let close_ts = bar.close_time();
        bench.push(Observation::new(
            Timestamps {
                event_ts: EventTs::from_micros(close_ts),
                available_ts: AvailableTs::from_micros(close_ts),
                received_ts: ReceivedTs::from_micros(close_ts),
            },
            bar,
        ));
        spy_c = close_c;
    }

    PreparedTradFiTape::new(
        BarInterval::D1,
        sym_tapes,
        bench.clone(),
        Vec::new(),
        bench,
        Vec::new(),
    )
    .expect("valid benchmark tape")
}

fn percentile_ns(sorted: &[u64], num: usize, den: usize) -> u64 {
    if sorted.is_empty() {
        return 0;
    }
    let idx = ((sorted.len() - 1) * num) / den;
    sorted[idx]
}

fn median_u64(values: &[u64]) -> u64 {
    let mut copy = values.to_vec();
    copy.sort_unstable();
    copy[copy.len() / 2]
}

fn run_micro_signals_and_regime(tape: &PreparedTradFiTape, cfg: TradFi200Config) -> RunMetrics {
    let specs: Vec<SymbolSpec> = tape.symbols.iter().map(|s| s.spec.clone()).collect();
    let mut engine = TradFi200Engine::with_options(specs, cfg, true, 10_000).expect("engine");
    let mut classifiers: Vec<RthRegimeClassifier> = (0..tape.symbols.len())
        .map(|_| RthRegimeClassifier::new(cfg.regime))
        .collect();
    let timeline = tape.decision_timeline();

    let mut b_idx = 0usize;
    let mut s_idx = vec![0usize; tape.symbols.len()];
    let mut f_idx = vec![0usize; tape.symbols.len()];
    let mut ba_idx = vec![0usize; tape.symbols.len()];
    let mut xa_idx = vec![0usize; tape.symbols.len()];

    let mut samples_ns = Vec::with_capacity(MEASURED_DAYS * tape.symbols.len());
    let mut elapsed_ns: u128 = 0;
    let mut symbol_bars: u64 = 0;
    let mut active_votes: u64 = 0;
    let mut abstain_votes: u64 = 0;
    let mut errors: u64 = 0;
    let mut checksum: u64 = 0x9E37_79B9_7F4A_7C15;

    for (day_pos, &decision) in timeline.iter().enumerate() {
        let d_us = decision.micros().micros();
        while b_idx < tape.benchmark_d1.len()
            && tape.benchmark_d1[b_idx]
                .timestamps()
                .available_ts
                .micros()
                .micros()
                <= d_us
        {
            let _ = engine.push_benchmark_d1(tape.benchmark_d1[b_idx].clone());
            let _ = engine.push_qqq_d1(tape.qqq_d1[b_idx].clone());
            b_idx += 1;
        }
        for (i, st) in tape.symbols.iter().enumerate() {
            let symbol = &st.spec.symbol;
            while s_idx[i] < st.bars_d1.len()
                && st.bars_d1[s_idx[i]]
                    .timestamps()
                    .available_ts
                    .micros()
                    .micros()
                    <= d_us
            {
                let _ = engine.push_bar(symbol, st.bars_d1[s_idx[i]].clone());
                s_idx[i] += 1;
            }
            while f_idx[i] < st.funding.len()
                && st.funding[f_idx[i]]
                    .timestamps()
                    .available_ts
                    .micros()
                    .micros()
                    <= d_us
            {
                let _ = engine.push_funding(symbol, st.funding[f_idx[i]].clone());
                f_idx[i] += 1;
            }
            while ba_idx[i] < st.basis.len()
                && st.basis[ba_idx[i]]
                    .timestamps()
                    .available_ts
                    .micros()
                    .micros()
                    <= d_us
            {
                let _ = engine.push_basis(symbol, st.basis[ba_idx[i]].clone());
                ba_idx[i] += 1;
            }
            while xa_idx[i] < st.cross_asset.len()
                && st.cross_asset[xa_idx[i]]
                    .timestamps()
                    .available_ts
                    .micros()
                    .micros()
                    <= d_us
            {
                let _ = engine.push_cross_asset(symbol, st.cross_asset[xa_idx[i]].clone());
                xa_idx[i] += 1;
            }

            if day_pos < WARMUP_DAYS {
                continue;
            }

            let t0 = Instant::now();
            match engine.evaluate_symbol_stack(symbol, decision) {
                Ok(eval) => {
                    let verdict = classifiers[i].classify(
                        eval.decision_ts,
                        eval.session,
                        &eval.regime_metrics,
                    );
                    let dt = t0.elapsed().as_nanos();
                    elapsed_ns = elapsed_ns.saturating_add(dt);
                    samples_ns.push(u64::try_from(dt).unwrap_or(u64::MAX));
                    symbol_bars = symbol_bars.saturating_add(1);
                    for vote in &eval.alpha_votes {
                        match vote.value() {
                            parangsae_core::VoteValue::Vote(v) => {
                                active_votes = active_votes.saturating_add(1);
                                checksum = checksum
                                    .wrapping_mul(1_099_511_628_211)
                                    .wrapping_add(v as u64);
                            }
                            parangsae_core::VoteValue::Abstain(_) => {
                                abstain_votes = abstain_votes.saturating_add(1);
                            }
                        }
                    }
                    if let Ok(v) = verdict {
                        checksum = checksum.wrapping_add(u64::from(v.vol_scale_bps()));
                    } else {
                        errors = errors.saturating_add(1);
                    }
                    black_box(&eval);
                }
                Err(_) => {
                    errors = errors.saturating_add(1);
                }
            }
        }
    }

    samples_ns.sort_unstable();
    let throughput = (u128::from(symbol_bars) * 1_000_000_000u128)
        .checked_div(elapsed_ns)
        .and_then(|v| u64::try_from(v).ok())
        .unwrap_or(0);
    RunMetrics {
        elapsed_ns,
        symbol_bars,
        p50_ns: percentile_ns(&samples_ns, 50, 100),
        p99_ns: percentile_ns(&samples_ns, 99, 100),
        p999_ns: percentile_ns(&samples_ns, 999, 1000),
        throughput_per_sec: throughput,
        active_votes,
        abstain_votes,
        veto_count: 0,
        standdown_count: 0,
        conflict_count: 0,
        trades_executed: 0,
        errors,
        checksum: black_box(checksum),
    }
}

fn run_e2e_full_pipeline(tape: &PreparedTradFiTape, cfg: TradFi200Config) -> RunMetrics {
    let specs: Vec<SymbolSpec> = tape.symbols.iter().map(|s| s.spec.clone()).collect();
    let mut engine = TradFi200Engine::with_options(specs, cfg, true, 10_000).expect("engine");
    let timeline = tape.decision_timeline();

    let mut b_idx = 0usize;
    let mut s_idx = vec![0usize; tape.symbols.len()];
    let mut f_idx = vec![0usize; tape.symbols.len()];
    let mut ba_idx = vec![0usize; tape.symbols.len()];
    let mut xa_idx = vec![0usize; tape.symbols.len()];

    let mut samples_ns = Vec::with_capacity(MEASURED_DAYS);
    let mut elapsed_ns: u128 = 0;
    let mut symbol_bars: u64 = 0;
    let mut active_votes: u64 = 0;
    let mut abstain_votes: u64 = 0;
    let mut errors: u64 = 0;
    let mut checksum: u64 = 0x517C_C1B7_2722_0A95;

    for (day_pos, &decision) in timeline.iter().enumerate() {
        let d_us = decision.micros().micros();
        while b_idx < tape.benchmark_d1.len()
            && tape.benchmark_d1[b_idx]
                .timestamps()
                .available_ts
                .micros()
                .micros()
                <= d_us
        {
            let _ = engine.push_benchmark_d1(tape.benchmark_d1[b_idx].clone());
            let _ = engine.push_qqq_d1(tape.qqq_d1[b_idx].clone());
            b_idx += 1;
        }
        let mut active = Vec::with_capacity(tape.symbols.len());
        let mut opens = BTreeMap::new();
        let mut open_ts_opt: Option<UtcMicros> = None;

        for (i, st) in tape.symbols.iter().enumerate() {
            let symbol = &st.spec.symbol;
            while s_idx[i] < st.bars_d1.len()
                && st.bars_d1[s_idx[i]]
                    .timestamps()
                    .available_ts
                    .micros()
                    .micros()
                    <= d_us
            {
                let obs = st.bars_d1[s_idx[i]].clone();
                let bar = *obs.value();
                let _ = engine.push_bar(symbol, obs);
                active.push(symbol.clone());
                opens.insert(symbol.clone(), (bar.open(), bar.count()));
                open_ts_opt = Some(d1_rth_open_us(bar.open_time()));
                s_idx[i] += 1;
            }
            while f_idx[i] < st.funding.len()
                && st.funding[f_idx[i]]
                    .timestamps()
                    .available_ts
                    .micros()
                    .micros()
                    <= d_us
            {
                let _ = engine.push_funding(symbol, st.funding[f_idx[i]].clone());
                f_idx[i] += 1;
            }
            while ba_idx[i] < st.basis.len()
                && st.basis[ba_idx[i]]
                    .timestamps()
                    .available_ts
                    .micros()
                    .micros()
                    <= d_us
            {
                let _ = engine.push_basis(symbol, st.basis[ba_idx[i]].clone());
                ba_idx[i] += 1;
            }
            while xa_idx[i] < st.cross_asset.len()
                && st.cross_asset[xa_idx[i]]
                    .timestamps()
                    .available_ts
                    .micros()
                    .micros()
                    <= d_us
            {
                let _ = engine.push_cross_asset(symbol, st.cross_asset[xa_idx[i]].clone());
                xa_idx[i] += 1;
            }
        }

        let t0 = Instant::now();
        let outcome =
            engine.evaluate_portfolio(decision, &active, open_ts_opt.map(|t| (t, &opens)));
        let dt = t0.elapsed().as_nanos();

        match outcome {
            Ok(out) => {
                if day_pos >= WARMUP_DAYS {
                    let count = active.len() as u64;
                    elapsed_ns = elapsed_ns.saturating_add(dt);
                    let per_sym_ns =
                        u64::try_from(dt / u128::from(count.max(1))).unwrap_or(u64::MAX);
                    samples_ns.push(per_sym_ns);
                    symbol_bars = symbol_bars.saturating_add(count);
                    for step in out.decisions.values() {
                        let attr = step.decision.attribution();
                        active_votes =
                            active_votes.saturating_add(u64::from(attr.total_active_votes));
                        abstain_votes =
                            abstain_votes.saturating_add(u64::from(attr.total_abstain_votes));
                        checksum = checksum
                            .wrapping_mul(1_099_511_628_211)
                            .wrapping_add(step.decision.target_ticks() as u64);
                    }
                    checksum = checksum.wrapping_add(out.equity_ticks as u64);
                    black_box(&out);
                }
            }
            Err(_) => {
                errors = errors.saturating_add(1);
            }
        }
    }

    let summary = engine.summary().expect("summary");
    samples_ns.sort_unstable();
    let throughput = (u128::from(symbol_bars) * 1_000_000_000u128)
        .checked_div(elapsed_ns)
        .and_then(|v| u64::try_from(v).ok())
        .unwrap_or(0);
    RunMetrics {
        elapsed_ns,
        symbol_bars,
        p50_ns: percentile_ns(&samples_ns, 50, 100),
        p99_ns: percentile_ns(&samples_ns, 99, 100),
        p999_ns: percentile_ns(&samples_ns, 999, 1000),
        throughput_per_sec: throughput,
        active_votes,
        abstain_votes,
        veto_count: summary.veto_count,
        standdown_count: summary.standdown_count,
        conflict_count: summary.conflict_count,
        trades_executed: summary.trades_executed,
        errors,
        checksum: black_box(checksum),
    }
}

fn summarize_suite(label: &str, runs: &[RunMetrics]) {
    let p50s: Vec<u64> = runs.iter().map(|r| r.p50_ns).collect();
    let p99s: Vec<u64> = runs.iter().map(|r| r.p99_ns).collect();
    let p999s: Vec<u64> = runs.iter().map(|r| r.p999_ns).collect();
    let tputs: Vec<u64> = runs.iter().map(|r| r.throughput_per_sec).collect();
    let totals_ms: Vec<u64> = runs
        .iter()
        .map(|r| u64::try_from(r.elapsed_ns / 1_000_000).unwrap_or(u64::MAX))
        .collect();

    let min_p50 = p50s.iter().copied().min().unwrap_or(0);
    let max_p50 = p50s.iter().copied().max().unwrap_or(0);
    let min_tput = tputs.iter().copied().min().unwrap_or(0);
    let max_tput = tputs.iter().copied().max().unwrap_or(0);
    let first = &runs[0];
    assert!(first.checksum != 0, "{label}: checksum must be non-zero");
    for r in runs {
        assert_eq!(
            r.checksum, first.checksum,
            "{label}: deterministic checksum must match across runs"
        );
        assert_eq!(r.errors, 0, "{label}: unexpected errors");
    }

    println!(
        "=== {label} (rounds={NUM_ROUNDS}, symbol_bars_per_run={}) ===",
        first.symbol_bars
    );
    println!(
        "  p50_ns:  median={} (range {}..{})",
        median_u64(&p50s),
        min_p50,
        max_p50
    );
    println!("  p99_ns:  median={}", median_u64(&p99s));
    println!("  p999_ns: median={}", median_u64(&p999s));
    println!(
        "  throughput: median={} symbol-bars/s (range {}..{})",
        median_u64(&tputs),
        min_tput,
        max_tput
    );
    println!(
        "  total_ms: median={} ms (range {}..{} ms)",
        median_u64(&totals_ms),
        totals_ms.iter().copied().min().unwrap_or(0),
        totals_ms.iter().copied().max().unwrap_or(0)
    );
    println!(
        "  work_proof: active_votes={} abstain_votes={} vetoes={} standdowns={} conflicts={} trades={} errors={} checksum=0x{:016x}",
        first.active_votes,
        first.abstain_votes,
        first.veto_count,
        first.standdown_count,
        first.conflict_count,
        first.trades_executed,
        first.errors,
        first.checksum
    );
}

fn main() {
    // 645 calendar days -> ~460 trading days (160 warmup + 300 measured).
    let tape = build_benchmark_tape(645);
    let cfg = TradFi200Config::tradfi_primary(
        100_000 * SCALE,
        BarInterval::D1,
        TradFi200Config::headline_costs(),
    )
    .expect("cfg");

    // Unmeasured warmup round for both modes.
    let _ = run_micro_signals_and_regime(&tape, cfg);
    let _ = run_e2e_full_pipeline(&tape, cfg);

    let mut micro_runs = Vec::with_capacity(NUM_ROUNDS);
    let mut e2e_runs = Vec::with_capacity(NUM_ROUNDS);

    // 5 alternating runs (A, B, A, B, ...) to neutralize host drift.
    for _ in 0..NUM_ROUNDS {
        micro_runs.push(run_micro_signals_and_regime(&tape, cfg));
        e2e_runs.push(run_e2e_full_pipeline(&tape, cfg));
    }

    println!("tradfi200_bench (release, overflow-checks=true, symbols=10, warmup_bars={WARMUP_DAYS}, measured_bars={MEASURED_DAYS})");
    summarize_suite(
        "micro_signals_regime (evaluate_all_200_into + RthRegimeClassifier)",
        &micro_runs,
    );
    summarize_suite("e2e_full_pipeline (CausalFrame -> 200 signals -> Regime -> Strategy -> Portfolio -> RiskGate)", &e2e_runs);

    let micro_med = median_u64(&micro_runs.iter().map(|r| r.p50_ns).collect::<Vec<_>>());
    let e2e_med = median_u64(&e2e_runs.iter().map(|r| r.p50_ns).collect::<Vec<_>>());
    let share_pct = (micro_med * 100).checked_div(e2e_med).unwrap_or(0);
    println!("=== micro_share_of_e2e ===");
    println!("  signals+regime p50 = {micro_med} ns, e2e p50 = {e2e_med} ns, share = {share_pct}%");
}
