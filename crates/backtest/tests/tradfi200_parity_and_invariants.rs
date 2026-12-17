//! Behavioral parity, causality, idempotency, WAL, and holdout-fence tests for `tradfi200`.

use std::collections::BTreeMap;
use std::fs;
use std::path::Path;

use parangsae_backtest::tradfi200::{
    check_not_holdout_path, d1_rth_open_us, enforce_crypto_fence, enforce_tradfi_fence, run_batch,
    run_sweep, AsyncWalConfig, AsyncWalSink, PreparedSymbolTape, PreparedTradFiTape, SymbolSpec,
    TradFi200Config, TradFi200Engine, TradFi200Error, TradFi200PaperConfig, TradFi200PaperSession,
    CRYPTO_HOLDOUT_START_US, TRADFI_HOLDOUT_START_US,
};
use parangsae_core::{
    AvailableTs, BarInterval, EventTs, Notional, Observation, Price, Qty, Ratio, ReceivedTs,
    ResampledBar, Symbol, Timestamps, UtcMicros,
};
use parangsae_signals::{basis_observation, funding_observation, BasisRow, InstrumentMeta, PairId};
use parangsae_strategies::AggregationConfig;
use tempfile::tempdir;

const SCALE: i64 = 100_000_000;
const DAY_US: i64 = 86_400_000_000;
const HOUR_US: i64 = 3_600_000_000;

fn sym(s: &str) -> Symbol {
    Symbol::new(s).expect("valid symbol")
}

fn px(whole_cents: i64) -> Price {
    Price::from_ticks(whole_cents * 1_000_000).expect("valid price")
}

fn make_d1_bar(
    day_idx: i64,
    open_c: i64,
    high_c: i64,
    low_c: i64,
    close_c: i64,
    vol: i64,
) -> Observation<ResampledBar> {
    // Anchor at 2026-01-05 (Monday) 00:00:00 UTC (aligned to BarInterval::D1).
    let base_us: i64 = 1_767_571_200_000_000; // 2026-01-05T00:00:00Z
    let open_us = base_us + day_idx * DAY_US;
    let open = px(open_c);
    let high = px(high_c);
    let low = px(low_c);
    let close = px(close_c);
    let volume = Qty::from_ticks(vol * SCALE).expect("vol");
    let quote_ticks = i64::try_from((vol as i128 * close_c as i128 / 100) * SCALE as i128).ok();
    let quote = quote_ticks.and_then(|t| Notional::from_ticks(t).ok());
    let taker = quote.and_then(|q| {
        let t = i64::try_from(i128::from(q.ticks()) * 55 / 100).ok()?;
        Notional::from_ticks(t).ok()
    });
    let bar = ResampledBar::new_with_flow(
        UtcMicros::from_micros(open_us),
        BarInterval::D1,
        open,
        high,
        low,
        close,
        volume,
        1_200,
        quote,
        taker,
    )
    .expect("bar");
    let close_ts = bar.close_time();
    Observation::new(
        Timestamps {
            event_ts: EventTs::from_micros(close_ts),
            available_ts: AvailableTs::from_micros(close_ts),
            received_ts: ReceivedTs::from_micros(close_ts),
        },
        bar,
    )
}

fn build_synthetic_tape(num_days: i64, mutate_after_day: Option<i64>) -> PreparedTradFiTape {
    let specs = vec![
        SymbolSpec::new(sym("NVDAUSDT"), InstrumentMeta::us_equity_perp()),
        SymbolSpec::new(
            sym("XAUUSDT"),
            InstrumentMeta::metals_perp().with_pair_leg(PairId::XagXau, -1),
        ),
        SymbolSpec::new(sym("COINUSDT"), InstrumentMeta::crypto_proxy_perp()),
    ];

    let mut sym_tapes = Vec::new();
    for (s_idx, spec) in specs.into_iter().enumerate() {
        let mut tape = PreparedSymbolTape::new(spec);
        let base_c = match s_idx {
            0 => 15_000i64,  // $150
            1 => 280_000i64, // $2800
            _ => 22_000i64,  // $220
        };
        let mut cur_c = base_c;
        let base_us: i64 = 1_767_571_200_000_000; // 2026-01-05T00:00:00Z
        let cutoff_us = mutate_after_day
            .map(|cut| base_us + (cut + 1) * DAY_US + 14 * HOUR_US + 30 * 60_000_000);
        let interval_hours: u8 = if s_idx == 1 { 4 } else { 8 };
        let slots = 24 / i64::from(interval_hours);
        for d in 0..(num_days + 2) {
            for slot in 0..slots {
                let fund_ts = UtcMicros::from_micros(
                    base_us + d * DAY_US + slot * i64::from(interval_hours) * HOUR_US,
                );
                let avail_us = fund_ts.micros() + 60_000_000;
                let mutated = cutoff_us.is_some_and(|cut| avail_us > cut);
                let fund_rate = if mutated {
                    -80_000
                } else {
                    12_000 + (d % 5) * 4_000
                };
                tape.funding.push(
                    funding_observation(
                        fund_ts,
                        Ratio::from_ticks(fund_rate),
                        interval_hours,
                        ReceivedTs::from_micros(UtcMicros::from_micros(avail_us)),
                    )
                    .expect("funding obs"),
                );
            }
        }
        for d in 0..num_days {
            // Skip Sat/Sun so bars land on weekdays (Mon..Fri).
            if d % 7 == 5 || d % 7 == 6 {
                continue;
            }
            let mutated = mutate_after_day.is_some_and(|cut| d > cut);
            let drift = if mutated {
                if s_idx == 0 {
                    -450
                } else {
                    650
                }
            } else {
                let wave = ((d * 17 + s_idx as i64 * 13) % 11) - 4;
                let trend = if d < 90 { 35 } else { -28 };
                trend + wave * 12
            };
            let open_c = cur_c;
            let close_c = (open_c + drift).max(1_000);
            let high_c = open_c.max(close_c) + if mutated { 900 } else { 140 };
            let low_c = (open_c.min(close_c) - if mutated { 800 } else { 130 }).max(500);
            let vol = if mutated {
                950_000
            } else {
                50_000 + (d % 7) * 5_000
            };
            let obs = make_d1_bar(d, open_c, high_c, low_c, close_c, vol);
            let close_ts = obs.value().close_time();
            let close_px = obs.value().close();
            tape.bars_d1.push(obs);

            let basis_row = BasisRow::new(
                close_ts,
                close_px,
                px((close_c - if mutated { 250 } else { 5 }).max(500)),
                close_px,
                None,
            );
            tape.basis.push(basis_observation(
                basis_row,
                AvailableTs::from_micros(close_ts),
                ReceivedTs::from_micros(close_ts),
            ));
            cur_c = close_c;
        }
        sym_tapes.push(tape);
    }

    let mut bench_d1 = Vec::new();
    let mut spy_c = 55_000i64;
    for d in 0..num_days {
        if d % 7 == 5 || d % 7 == 6 {
            continue;
        }
        let mutated = mutate_after_day.is_some_and(|cut| d > cut);
        let open_c = spy_c;
        let close_c = (open_c + if mutated { -700 } else { 25 }).max(1_000);
        bench_d1.push(make_d1_bar(
            d,
            open_c,
            open_c.max(close_c) + 120,
            (open_c.min(close_c) - 120).max(500),
            close_c,
            100_000,
        ));
        spy_c = close_c;
    }

    PreparedTradFiTape::new(
        BarInterval::D1,
        sym_tapes,
        bench_d1.clone(),
        Vec::new(),
        bench_d1,
        Vec::new(),
    )
    .expect("valid tape")
}

#[test]
fn streaming_batch_and_fast_sweep_have_zero_tick_bit_exact_parity() {
    let tape = build_synthetic_tape(140, None);
    let initial_eq = 100_000 * SCALE;
    let cfg_primary = TradFi200Config::tradfi_primary(
        initial_eq,
        BarInterval::D1,
        TradFi200Config::headline_costs(),
    )
    .expect("primary");
    let cfg_low = TradFi200Config::new(
        AggregationConfig::tradfi_sensitive_low(),
        cfg_primary.regime,
        cfg_primary.portfolio_caps,
        TradFi200Config::headline_costs(),
        initial_eq,
        BarInterval::D1,
    )
    .expect("low");
    let cfg_high = TradFi200Config::new(
        AggregationConfig::tradfi_sensitive_high(),
        cfg_primary.regime,
        cfg_primary.portfolio_caps,
        TradFi200Config::headline_costs(),
        initial_eq,
        BarInterval::D1,
    )
    .expect("high");

    // 1. Live streaming execution pushing bars one decision at a time.
    let specs: Vec<SymbolSpec> = tape.symbols.iter().map(|s| s.spec.clone()).collect();
    let mut live_engine =
        TradFi200Engine::with_options(specs, cfg_primary, true, 10_000).expect("engine");
    let timeline = tape.decision_timeline();
    let mut b_idx = 0usize;
    let mut s_bar_idx = vec![0usize; tape.symbols.len()];
    let mut s_fund_idx = vec![0usize; tape.symbols.len()];
    let mut s_basis_idx = vec![0usize; tape.symbols.len()];
    let mut live_steps = Vec::new();

    for decision in &timeline {
        let d_us = decision.micros().micros();
        while b_idx < tape.benchmark_d1.len()
            && tape.benchmark_d1[b_idx]
                .timestamps()
                .available_ts
                .micros()
                .micros()
                <= d_us
        {
            live_engine
                .push_benchmark_d1(tape.benchmark_d1[b_idx].clone())
                .unwrap();
            live_engine.push_qqq_d1(tape.qqq_d1[b_idx].clone()).unwrap();
            b_idx += 1;
        }
        let mut active = Vec::new();
        let mut opens = BTreeMap::new();
        let mut open_ts_opt = None;
        for (i, st) in tape.symbols.iter().enumerate() {
            let symbol = &st.spec.symbol;
            while s_bar_idx[i] < st.bars_d1.len()
                && st.bars_d1[s_bar_idx[i]]
                    .timestamps()
                    .available_ts
                    .micros()
                    .micros()
                    <= d_us
            {
                let obs = st.bars_d1[s_bar_idx[i]].clone();
                let bar = *obs.value();
                live_engine.push_bar(symbol, obs).unwrap();
                active.push(symbol.clone());
                opens.insert(symbol.clone(), (bar.open(), bar.count()));
                open_ts_opt = Some(d1_rth_open_us(bar.open_time()));
                s_bar_idx[i] += 1;
            }
            while s_fund_idx[i] < st.funding.len()
                && st.funding[s_fund_idx[i]]
                    .timestamps()
                    .available_ts
                    .micros()
                    .micros()
                    <= d_us
            {
                live_engine
                    .push_funding(symbol, st.funding[s_fund_idx[i]].clone())
                    .unwrap();
                s_fund_idx[i] += 1;
            }
            while s_basis_idx[i] < st.basis.len()
                && st.basis[s_basis_idx[i]]
                    .timestamps()
                    .available_ts
                    .micros()
                    .micros()
                    <= d_us
            {
                live_engine
                    .push_basis(symbol, st.basis[s_basis_idx[i]].clone())
                    .unwrap();
                s_basis_idx[i] += 1;
            }
        }
        let outcome = live_engine
            .evaluate_portfolio(*decision, &active, open_ts_opt.map(|t| (t, &opens)))
            .unwrap();
        live_steps.push(outcome);
    }
    let live_summary = live_engine.summary().unwrap();

    // 2. Batch single run.
    let batch_primary = run_batch(&tape, cfg_primary, 10_000, true).unwrap();
    let batch_low = run_batch(&tape, cfg_low, 10_000, true).unwrap();
    let batch_high = run_batch(&tape, cfg_high, 10_000, true).unwrap();

    // 3. Fast multi-config sweep sharing 200-signal extraction.
    let sweep = run_sweep(&tape, &[cfg_primary, cfg_low, cfg_high], 10_000, true).unwrap();

    // Verify 0-tick bit-exact parity: live == batch_primary == sweep[0].
    assert_eq!(live_summary, batch_primary.summary);
    assert_eq!(batch_primary.summary, sweep[0].summary);
    assert_eq!(batch_low.summary, sweep[1].summary);
    assert_eq!(batch_high.summary, sweep[2].summary);

    assert_eq!(live_steps.len(), batch_primary.steps.len());
    assert_eq!(batch_primary.steps.len(), sweep[0].steps.len());
    for (i, live_step) in live_steps.iter().enumerate() {
        assert_eq!(live_step, &batch_primary.steps[i], "live vs batch step {i}");
        assert_eq!(
            batch_primary.steps[i], sweep[0].steps[i],
            "batch vs sweep[0] step {i}"
        );
        assert_eq!(
            batch_low.steps[i], sweep[1].steps[i],
            "batch vs sweep[1] step {i}"
        );
        assert_eq!(
            batch_high.steps[i], sweep[2].steps[i],
            "batch vs sweep[2] step {i}"
        );
    }
    assert!(live_summary.bars_evaluated >= 90);
    assert!(
        live_summary.trades_executed > 0,
        "parity test must exercise real MultiSymbolRiskGate fills, vetoes={} standdowns={}",
        live_summary.veto_count,
        live_summary.standdown_count
    );
}

#[test]
fn full_column_future_mutation_never_changes_prefix_pipeline() {
    let cutoff_day = 85i64;
    let clean_tape = build_synthetic_tape(135, None);
    let mutated_tape = build_synthetic_tape(135, Some(cutoff_day));

    let cfg = TradFi200Config::tradfi_primary(
        100_000 * SCALE,
        BarInterval::D1,
        TradFi200Config::headline_costs(),
    )
    .unwrap();
    let clean = run_batch(&clean_tape, cfg, 10_000, true).unwrap();
    let mutated = run_batch(&mutated_tape, cfg, 10_000, true).unwrap();

    let base_us: i64 = 1_767_571_200_000_000;
    let cutoff_decision_us = base_us + (cutoff_day + 1) * DAY_US + 14 * HOUR_US + 30 * 60_000_000;

    let mut checked_prefix = 0usize;
    for (a, b) in clean.steps.iter().zip(mutated.steps.iter()) {
        if a.decision_ts.micros().micros() <= cutoff_decision_us {
            assert_eq!(
                a,
                b,
                "future mutation leaked into prefix step at ts={}",
                a.decision_ts.micros().micros()
            );
            checked_prefix += 1;
        }
    }
    assert!(checked_prefix >= 50, "must verify non-trivial prefix");
    // Ensure the mutation actually affected the suffix so the test is able to fail.
    assert_ne!(
        clean.summary.final_equity_ticks, mutated.summary.final_equity_ticks,
        "mutated future must diverge after cutoff"
    );
}

#[test]
fn crash_restart_and_duplicate_bar_replay_are_idempotent() {
    let dir = tempdir().expect("tempdir");
    let tape = build_synthetic_tape(70, None);
    let specs: Vec<SymbolSpec> = tape.symbols.iter().map(|s| s.spec.clone()).collect();
    let cfg = TradFi200Config::tradfi_primary(
        100_000 * SCALE,
        BarInterval::D1,
        TradFi200Config::headline_costs(),
    )
    .unwrap();

    let timeline = tape.decision_timeline();
    let split = timeline.len() / 2;

    // Phase 1: Run paper session up to `split`, flush WAL, and shut down (simulating crash/stop).
    let mut session1 = TradFi200PaperSession::open_or_recover(
        specs.clone(),
        TradFi200PaperConfig::new(dir.path(), cfg),
    )
    .unwrap();
    let mut last_step_decisions = BTreeMap::new();
    let mut bar_cur1 = vec![0usize; tape.symbols.len()];
    for decision in &timeline[..split] {
        let d_us = decision.micros().micros();
        let mut active = Vec::new();
        for (i, st) in tape.symbols.iter().enumerate() {
            while bar_cur1[i] < st.bars_d1.len()
                && st.bars_d1[bar_cur1[i]]
                    .timestamps()
                    .available_ts
                    .micros()
                    .micros()
                    <= d_us
            {
                session1
                    .push_bar(&st.spec.symbol, st.bars_d1[bar_cur1[i]].clone())
                    .unwrap();
                active.push(st.spec.symbol.clone());
                bar_cur1[i] += 1;
            }
        }
        if !active.is_empty() {
            let out = session1.on_bar_step(*decision, &active, None).unwrap();
            last_step_decisions = out.decisions;
        }
    }
    let (wal_stats1, tele_stats1) = session1.shutdown().unwrap();
    assert!(wal_stats1.written > 0);
    assert!(tele_stats1.written > 0);

    // Phase 2: Recover from WAL and replay the exact same prefix bars.
    let mut session2 =
        TradFi200PaperSession::open_or_recover(specs, TradFi200PaperConfig::new(dir.path(), cfg))
            .unwrap();
    let mut replayed_last = BTreeMap::new();
    let mut bar_cur2 = vec![0usize; tape.symbols.len()];
    for decision in &timeline[..split] {
        let d_us = decision.micros().micros();
        let mut active = Vec::new();
        for (i, st) in tape.symbols.iter().enumerate() {
            while bar_cur2[i] < st.bars_d1.len()
                && st.bars_d1[bar_cur2[i]]
                    .timestamps()
                    .available_ts
                    .micros()
                    .micros()
                    <= d_us
            {
                session2
                    .push_bar(&st.spec.symbol, st.bars_d1[bar_cur2[i]].clone())
                    .unwrap();
                active.push(st.spec.symbol.clone());
                bar_cur2[i] += 1;
            }
        }
        if !active.is_empty() {
            let out = session2.on_bar_step(*decision, &active, None).unwrap();
            assert!(
                out.executed_trades.is_empty(),
                "replayed bars after recovery must emit zero duplicate orders"
            );
            for step in out.decisions.values() {
                assert!(
                    step.duplicate_suppressed,
                    "recovered session must mark replayed decision_key as duplicate_suppressed"
                );
            }
            replayed_last = out.decisions;
        }
    }

    for (sym, orig) in &last_step_decisions {
        let rep = &replayed_last[sym];
        assert_eq!(orig.decision.decision_key(), rep.decision.decision_key());
        assert_eq!(orig.decision.target_ticks(), rep.decision.target_ticks());
        assert_eq!(orig.watermark_seq, rep.watermark_seq);
    }

    let (wal_stats2, _) = session2.shutdown().unwrap();
    assert_eq!(
        wal_stats2.written, 0,
        "replaying already-committed decisions must write zero duplicate WAL lines"
    );
}

#[test]
fn async_wal_sink_preserves_order_flushes_on_drop_and_tracks_nonblocking_drops() {
    let dir = tempdir().expect("tempdir");
    let ordered_path = dir.path().join("ordered.jsonl");
    {
        let sink = AsyncWalSink::open(&ordered_path, AsyncWalConfig::durable_wal()).unwrap();
        for i in 0..250u64 {
            sink.write_line(&format!("{{\"seq\":{i}}}")).unwrap();
        }
        sink.flush().unwrap();
        let stats = sink.stats();
        assert_eq!(stats.enqueued, 250);
        assert_eq!(stats.written, 250);
        assert_eq!(stats.dropped, 0);
        assert_eq!(stats.io_errors, 0);
        // Write 50 more lines and rely on Drop to flush cleanly.
        for i in 250..300u64 {
            sink.write_line(&format!("{{\"seq\":{i}}}")).unwrap();
        }
    }
    let content = fs::read_to_string(&ordered_path).unwrap();
    let lines: Vec<&str> = content.lines().collect();
    assert_eq!(lines.len(), 300);
    for (idx, line) in lines.iter().enumerate() {
        assert_eq!(*line, format!("{{\"seq\":{idx}}}"));
    }

    // Verify try_write_line never blocks and accounts for every attempt (written + dropped == total).
    let burst_path = dir.path().join("burst.jsonl");
    let sink = AsyncWalSink::open(&burst_path, AsyncWalConfig::new(2, 4096, false)).unwrap();
    let mut accepted = 0u64;
    let mut dropped = 0u64;
    for i in 0..500u64 {
        if sink.try_write_line(&format!("burst-{i}")).unwrap() {
            accepted += 1;
        } else {
            dropped += 1;
        }
    }
    let final_stats = sink.shutdown().unwrap();
    assert_eq!(final_stats.enqueued, accepted);
    assert_eq!(final_stats.written, accepted);
    assert_eq!(final_stats.dropped, dropped);
    assert_eq!(accepted + dropped, 500);
}

#[test]
fn holdout_path_and_timestamp_fences_fail_closed() {
    assert!(matches!(
        check_not_holdout_path(Path::new("/data/paper_lab/holdout_tradfi8_2026_11/foo.zip")),
        Err(TradFi200Error::HoldoutPathRefused(_))
    ));
    assert!(matches!(
        check_not_holdout_path(Path::new("/data/holdout_2025_2026/bar.parquet")),
        Err(TradFi200Error::HoldoutPathRefused(_))
    ));
    assert!(check_not_holdout_path(Path::new("/data/paper_lab/yahoo/SPY.json")).is_ok());

    assert!(enforce_tradfi_fence(UtcMicros::from_micros(TRADFI_HOLDOUT_START_US - 1)).is_ok());
    assert!(matches!(
        enforce_tradfi_fence(UtcMicros::from_micros(TRADFI_HOLDOUT_START_US)),
        Err(TradFi200Error::HoldoutTimestampRefused { .. })
    ));

    assert!(enforce_crypto_fence(UtcMicros::from_micros(CRYPTO_HOLDOUT_START_US - 1)).is_ok());
    assert!(matches!(
        enforce_crypto_fence(UtcMicros::from_micros(CRYPTO_HOLDOUT_START_US)),
        Err(TradFi200Error::HoldoutTimestampRefused { .. })
    ));
}
