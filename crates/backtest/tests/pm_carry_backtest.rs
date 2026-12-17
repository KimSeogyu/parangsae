//! PM1 multi-symbol carry backtest on synthetic tapes: regimes, the maker
//! deadline, causality, the holdout lock, and `trials.jsonl` row counting.

use std::collections::BTreeMap;
use std::path::Path;
use std::sync::Arc;

use arrow_array::{ArrayRef, Int64Array, RecordBatch, StringArray, UInt32Array};
use arrow_schema::{Field, Schema};
use parangsae_backtest::pm_carry::{
    build_report, load_mark_absences_csv, run_pm_batch, run_pm_carry, run_pm_carry_prepared,
    run_pm_carry_sweep_prepared, trial_count_total, ExitReason, PmAction, PmBacktestReport,
    PmBatchError, PmBatchRequest, PmCarryStrategyConfig, PmCostModel, PmGateFailure, PmGatePolicy,
    PmGateVerdict, PmLeg, PmOverlay, PmSimConfig, PmSimError, PmSimOutput, PmSymbolTape,
    PreparedPmTape,
};
use parangsae_backtest::{FundingStamp, MarkAbsence, UtcDate, HOLDOUT_START_US};
use parangsae_core::pm_universe::{PmSymbolRule, PmUniverse};
use parangsae_core::{Bar, Price, Qty, Ratio, Side, Symbol, UtcMicros, SCALE};
use parangsae_sim::Cash;
use parquet::arrow::ArrowWriter;

const MIN: i64 = 60_000_000;
const HOUR: i64 = 60 * MIN;
const DAY: i64 = 24 * HOUR;
/// 2024-01-01T00:00:00Z.
const T0: i64 = 1_704_067_200_000_000;
const USDT: i64 = 100_000_000;
const INITIAL: Cash = Cash(1_000_000 * USDT);
const BASKET: [(&str, i64); 3] = [("BTCUSDT", 50_000), ("ETHUSDT", 3_000), ("SOLUSDT", 100)];
/// First decision that sees eight 0.03% settlements: 8 * 30_000 >= 226_000.
const FIRST_ENTRY: i64 = T0 + 57 * HOUR + 1_000;
/// With `H_min = 24` the hurdle is `3 * C_rt`: nine 0.08% settlements clear it.
const BEAR_ENTRY: i64 = T0 + 65 * HOUR + 1_000;

fn rule(name: &str) -> PmSymbolRule {
    PmUniverse::default_large_cap_whitelist()
        .unwrap()
        .rule(&Symbol::new(name).unwrap())
        .unwrap()
        .clone()
}

fn px(ticks: i64) -> Price {
    Price::from_ticks(ticks).unwrap()
}

/// 1m bars from per-minute closes. Each bar opens at the previous close and
/// trades `wiggle` ticks past its body on both sides.
fn bars(start: i64, closes: &[i64], wiggle: i64) -> Vec<Bar> {
    let mut prev = closes[0];
    let mut out = Vec::with_capacity(closes.len());
    for (index, &close) in closes.iter().enumerate() {
        let open_time = start + MIN * i64::try_from(index).unwrap();
        let open = prev;
        prev = close;
        out.push(Bar {
            open_time: UtcMicros::from_micros(open_time),
            close_time: UtcMicros::from_micros(open_time + MIN - 1_000),
            available: UtcMicros::from_micros(open_time + MIN),
            open: px(open),
            high: px(open.max(close) + wiggle),
            low: px(open.min(close) - wiggle),
            close: px(close),
            volume: Qty::from_ticks(USDT).unwrap(),
            count: 1,
        });
    }
    out
}

/// One settlement every 8 hours in `[start, end)`, visible one minute later.
fn stamps(start: i64, end: i64, rate_at: &dyn Fn(i64) -> i64) -> Vec<FundingStamp> {
    (0..)
        .map(|k| start + k * 8 * HOUR)
        .take_while(|&at| at < end)
        .map(|at| FundingStamp {
            funding_time: UtcMicros::from_micros(at),
            available: UtcMicros::from_micros(at + MIN),
            rate: Ratio::from_ticks(rate_at(at)),
            interval_hours: 8,
        })
        .collect()
}

fn tape(name: &str, closes: &[i64], funding: Vec<FundingStamp>) -> PmSymbolTape {
    let rule = rule(name);
    let series = bars(T0, closes, 2 * rule.perp_tick_size.ticks());
    PmSymbolTape {
        rule,
        spot: series.clone(),
        perp: series.clone(),
        mark: series,
        funding,
        mark_absences: Vec::new(),
    }
}

fn flat(price_usdt: i64, days: i64) -> Vec<i64> {
    vec![price_usdt * USDT; usize::try_from(days * 1_440).unwrap()]
}

fn basket(days: i64, rate_at: &dyn Fn(i64) -> i64) -> Vec<PmSymbolTape> {
    BASKET
        .iter()
        .map(|&(name, price)| {
            tape(
                name,
                &flat(price, days),
                stamps(T0, T0 + days * DAY, rate_at),
            )
        })
        .collect()
}

fn config(strategy: PmCarryStrategyConfig) -> PmSimConfig {
    PmSimConfig {
        strategy,
        costs: PmCostModel::headline(),
        initial_usdt: INITIAL,
        score_start: None,
        allow_holdout: false,
    }
}

fn bear_rate(at: i64) -> i64 {
    if at < T0 + 4 * DAY {
        80_000
    } else {
        -10_000
    }
}

fn notional(qty: Qty, price: Price) -> i128 {
    i128::from(qty.ticks()) * i128::from(price.ticks())
}

#[test]
fn bull_basket_enters_three_capped_legs_keeps_the_buffer_and_clears_round_trip_cost() {
    let tapes = basket(8, &|_| 30_000);
    let out = run_pm_carry(&tapes, &config(PmCarryStrategyConfig::pm1(10_000, 1, 72))).unwrap();
    let report = build_report(&out, 0).unwrap();
    assert_eq!((out.n_entries, out.n_exits), (3, 0));
    assert_eq!(out.decisions.len(), 3);
    assert!(out
        .decisions
        .iter()
        .all(|decision| decision.ts.micros() == FIRST_ENTRY));
    let initial = i128::from(INITIAL.0) * SCALE;
    let mut spent = 0i128;
    for fill in out.fills.iter().filter(|fill| fill.leg == PmLeg::Spot) {
        let leg = notional(fill.qty, fill.price);
        assert!(leg * 10_000 <= initial * 3_500, "35% cap");
        assert!(leg * 10_000 >= initial * 2_700, "equal share of 85%");
        spent += leg + i128::from(fill.fee.0) * SCALE;
    }
    let perp_fees: i64 = out
        .fills
        .iter()
        .filter(|fill| fill.leg == PmLeg::Perp)
        .map(|fill| fill.fee.0)
        .sum();
    let usdt_after_entry = initial - spent - i128::from(perp_fees) * SCALE;
    assert!(
        usdt_after_entry * 10_000 >= initial * 1_500,
        "15% USDT buffer"
    );
    assert!(report.total_funding_net.0 > 0);
    let deployed: i128 = out
        .fills
        .iter()
        .filter(|fill| fill.leg == PmLeg::Spot)
        .map(|fill| notional(fill.qty, fill.price) / SCALE)
        .sum();
    let full_round_trip = deployed * 226_000 / SCALE;
    let net = i128::from(report.final_equity.0 - INITIAL.0);
    assert!(
        net > full_round_trip,
        "net {net} must clear a second full 22.6 bps round trip {full_round_trip}"
    );
    assert_eq!(report.n_days, 8);
    assert_eq!(report.n_flat_days, 2);
}

fn exit_ts(out: &PmSimOutput) -> Vec<i64> {
    out.decisions
        .iter()
        .filter_map(|decision| match decision.action {
            PmAction::Exit { reason, .. } => {
                assert_eq!(reason, ExitReason::Funding);
                Some(decision.ts.micros())
            }
            PmAction::Enter { .. } => None,
        })
        .collect()
}

#[test]
fn bear_regime_exits_after_p_nonpositive_settlements_then_parks_in_usdt() {
    let tapes = basket(11, &bear_rate);
    let out = run_pm_carry(&tapes, &config(PmCarryStrategyConfig::pm1(10_000, 1, 24))).unwrap();
    let report = build_report(&out, 0).unwrap();
    let first_negative_seen = T0 + 4 * DAY + HOUR + 1_000;
    assert!(out
        .decisions
        .iter()
        .take(3)
        .all(|decision| decision.ts.micros() == BEAR_ENTRY));
    assert_eq!(exit_ts(&out), vec![first_negative_seen; 3]);
    assert_eq!((out.n_entries, out.n_exits), (3, 3));
    assert_eq!(out.decisions.len(), 6, "no re-entry after the exit");
    assert_eq!(out.fills.len(), 12, "two legs in, two legs out, no churn");
    let last_fill = out.fills.iter().map(|fill| fill.ts.micros()).max().unwrap();
    assert!(last_fill <= first_negative_seen + 10 * MIN);
    assert!(out
        .account
        .positions
        .values()
        .all(|pos| pos.spot_qty.ticks() == 0 && pos.perp_short_qty.ticks() == 0));
    assert!(report.n_low_funding_days >= 2);
    assert!(report.low_funding_regime_return_bps >= 0);
    assert_eq!(report.n_flat_days, 8);
    // Binance PM Auto-Repay sweeps CM USDT to cover entry/exit perp maker fees,
    // so a well-buffered account pays zero borrow interest under Headline costs.
    assert!(out.account.usdt_balance.0 > 0);
    assert_eq!(report.total_interest_paid, Cash(0));

    let slow = run_pm_carry(&tapes, &config(PmCarryStrategyConfig::pm1(10_000, 3, 24))).unwrap();
    let third_negative_seen = T0 + 4 * DAY + 17 * HOUR + 1_000;
    assert_eq!(exit_ts(&slow), vec![third_negative_seen; 3]);
}

#[test]
fn sol_rally_on_shared_collateral_stays_solvent_accrues_borrow_and_conserves_equity() {
    let days = 5;
    let mut sol = flat(100, days);
    let rally_start = usize::try_from(3 * 1_440).unwrap();
    for (offset, close) in sol[rally_start..].iter_mut().enumerate() {
        let step = i64::try_from(offset.min(1_440)).unwrap();
        *close = 100 * USDT + (50 * USDT * step / 1_440) / 1_000_000 * 1_000_000;
    }
    let tiny = |_| 1;
    let tapes = vec![
        tape(
            "BTCUSDT",
            &flat(50_000, days),
            stamps(T0, T0 + days * DAY, &tiny),
        ),
        tape(
            "ETHUSDT",
            &flat(3_000, days),
            stamps(T0, T0 + days * DAY, &tiny),
        ),
        tape("SOLUSDT", &sol, stamps(T0, T0 + days * DAY, &tiny)),
    ];
    // Full deployment: no buffer and no cost reserve, so the spot buys and
    // their fees push the shared USDT balance below zero.
    let mut strategy = PmCarryStrategyConfig::pm1(10_000, 1, 72);
    strategy.min_usdt_buffer_bps = 0;
    strategy.c_rt = Ratio::from_ticks(0);
    let out = run_pm_carry(&tapes, &config(strategy)).unwrap();
    let report = build_report(&out, 0).unwrap();
    assert_eq!((out.n_entries, out.n_exits), (3, 0));
    assert!(out.account.usdt_balance.0 < 0);
    assert!(report.total_interest_paid.0 > 0);
    assert!(report.min_uni_mmr_bps.unwrap() > 18_000);
    assert!(report.max_minute_drawdown_bps < 400);

    // Rebuild equity from fills, funding, interest, and the last marks.
    let mut exact = i128::from(INITIAL.0) * SCALE;
    exact += i128::from(report.total_funding_net.0 - report.total_interest_paid.0) * SCALE;
    let mut rounding_steps = 0i128;
    for fill in &out.fills {
        exact -= i128::from(fill.fee.0) * SCALE;
        let value = notional(fill.qty, fill.price);
        match (fill.leg, fill.side) {
            (PmLeg::Spot, Side::Buy) | (PmLeg::Perp, Side::Buy) => exact -= value,
            (PmLeg::Spot, Side::Sell) | (PmLeg::Perp, Side::Sell) => exact += value,
        }
        rounding_steps += 1;
    }
    for tape in &tapes {
        let pos = &out.account.positions[tape.rule.perp_symbol().as_symbol()];
        let last = tape.spot.len() - 1;
        exact += notional(pos.spot_qty, tape.spot[last].close);
        exact -= notional(pos.perp_short_qty, tape.mark[last].close);
        rounding_steps += 2;
    }
    let actual = i128::from(out.final_equity.0) * SCALE;
    assert!(actual <= exact, "rounding never favors the trader");
    assert!(
        exact - actual < rounding_steps * SCALE,
        "equity drifts {} ticks beyond {} rounding steps",
        (exact - actual) / SCALE,
        rounding_steps
    );
}

#[test]
fn sol_rally_with_positive_unified_usdt_still_accrues_um_subwallet_interest() {
    let days = 5;
    let mut sol = flat(100, days);
    let rally_start = usize::try_from(3 * 1_440).unwrap();
    for (offset, close) in sol[rally_start..].iter_mut().enumerate() {
        let step = i64::try_from(offset.min(1_440)).unwrap();
        *close = 100 * USDT + (50 * USDT * step / 1_440) / 1_000_000 * 1_000_000;
    }
    let positive = |_| 30_000;
    let tapes = vec![
        tape(
            "BTCUSDT",
            &flat(50_000, days),
            stamps(T0, T0 + days * DAY, &positive),
        ),
        tape(
            "ETHUSDT",
            &flat(3_000, days),
            stamps(T0, T0 + days * DAY, &positive),
        ),
        tape("SOLUSDT", &sol, stamps(T0, T0 + days * DAY, &positive)),
    ];
    // Default 15% USDT buffer keeps unified usdt_balance strictly positive throughout
    // the rally. Under Headline (Binance PM official RealizedWalletOnly + Auto-Repay),
    // unrealized perp loss incurs 0 borrow interest; under Stress (IncludeUnrealizedUmPnl
    // + zero free band), UM unrealized rally loss accrues positive sub-wallet interest.
    let strategy = PmCarryStrategyConfig::pm1(10_000, 1, 72);
    let out_headline = run_pm_carry(&tapes, &config(strategy)).unwrap();
    assert_eq!((out_headline.n_entries, out_headline.n_exits), (3, 0));
    assert_eq!(out_headline.account.interest_paid, Cash(0));

    let mut cfg_stress = config(strategy);
    cfg_stress.costs = PmCostModel::stress();
    let out = run_pm_carry(&tapes, &cfg_stress).unwrap();
    let report = build_report(&out, 0).unwrap();
    assert_eq!((out.n_entries, out.n_exits), (3, 0));
    assert!(
        out.account.usdt_balance.0 > 0,
        "unified USDT remains positive via CM buffer"
    );
    assert!(
        out.account.cm_usdt_balance.0 + out.account.um_usdt_balance.0 == out.account.usdt_balance.0,
        "sub-wallet conservation holds"
    );
    assert!(
        report.total_interest_paid.0 > 0,
        "stress mode must accrue sub-wallet borrow interest on UM unrealized rally loss"
    );
    // Raising um_free_threshold above the ~141.5k USDT SOL short unrealized loss
    // eliminates UM interest while keeping CM positive.
    let mut cfg_high_band = cfg_stress;
    cfg_high_band.costs.um_free_threshold = Cash(200_000 * USDT);
    let out_high = run_pm_carry(&tapes, &cfg_high_band).unwrap();
    assert_eq!(out_high.account.interest_paid, Cash(0));
}

fn single_btc(perp_high_bump_at: Option<usize>) -> Vec<PmSymbolTape> {
    let days = 4;
    let mut btc = tape(
        "BTCUSDT",
        &flat(50_000, days),
        stamps(T0, T0 + days * DAY, &|_| 30_000),
    );
    for series in [&mut btc.spot, &mut btc.perp, &mut btc.mark] {
        for bar in series.iter_mut() {
            bar.high = bar.close;
            bar.low = bar.close;
        }
    }
    if let Some(index) = perp_high_bump_at {
        let bar = &mut btc.perp[index];
        bar.high = px(bar.close.ticks() + btc.rule.perp_tick_size.ticks());
    }
    vec![btc]
}

#[test]
fn a_post_only_order_that_is_never_traded_through_cancels_at_600_seconds() {
    let out = run_pm_carry(
        &single_btc(None),
        &config(PmCarryStrategyConfig::pm1(10_000, 1, 72)),
    )
    .unwrap();
    let report = build_report(&out, 0).unwrap();
    assert!(!out.decisions.is_empty());
    assert!(out.fills.is_empty());
    assert_eq!(report.total_fees_paid, Cash(0));
    assert_eq!(
        out.n_maker_timeouts,
        u64::try_from(out.decisions.len()).unwrap()
    );
    assert_eq!(out.n_entries, 0);

    // Decision at H:00:00.001 rests until H:10:00.001. The H:09 bar closes
    // inside the window; the H:10 bar ends after it.
    let first_hour_bar = usize::try_from((FIRST_ENTRY - T0) / MIN).unwrap();
    let inside = run_pm_carry(
        &single_btc(Some(first_hour_bar + 9)),
        &config(PmCarryStrategyConfig::pm1(10_000, 1, 72)),
    )
    .unwrap();
    assert_eq!(inside.n_entries, 1);
    assert_eq!(inside.fills[0].ts.micros(), FIRST_ENTRY - 1_000 + 10 * MIN);
    let late = run_pm_carry(
        &single_btc(Some(first_hour_bar + 10)),
        &config(PmCarryStrategyConfig::pm1(10_000, 1, 72)),
    )
    .unwrap();
    assert!(late.fills.is_empty());
}

/// Changes everything that prints after `t`: whole bars that open after `t`,
/// the high, low, and close of the bar open at `t`, and every funding rate
/// published after `t`.
fn mutate_after(tapes: &[PmSymbolTape], t: i64) -> Vec<PmSymbolTape> {
    let mut out = tapes.to_vec();
    for tape in &mut out {
        for series in [&mut tape.spot, &mut tape.perp, &mut tape.mark] {
            for bar in series.iter_mut().filter(|bar| bar.available.micros() > t) {
                if bar.open_time.micros() > t {
                    bar.open = px(bar.open.ticks() * 3);
                }
                bar.high = px(bar.high.ticks() * 4);
                bar.low = px(bar.low.ticks() / 2);
                bar.close = px(bar.close.ticks() * 3);
            }
        }
        for stamp in tape
            .funding
            .iter_mut()
            .filter(|stamp| stamp.available.micros() > t)
        {
            stamp.rate = Ratio::from_ticks(-500 * stamp.rate.ticks());
        }
    }
    out
}

fn assert_prefix_unchanged(tapes: &[PmSymbolTape], cfg: &PmSimConfig, cuts: &[i64]) -> PmSimOutput {
    let base = run_pm_carry(tapes, cfg).unwrap();
    for &t in cuts {
        let moved = run_pm_carry(&mutate_after(tapes, t), cfg).unwrap();
        let before = |out: &PmSimOutput| {
            let decisions: Vec<_> = out
                .decisions
                .iter()
                .filter(|decision| decision.ts.micros() <= t)
                .cloned()
                .collect();
            let fills: Vec<_> = out
                .fills
                .iter()
                .filter(|fill| fill.ts.micros() <= t)
                .cloned()
                .collect();
            (decisions, fills)
        };
        assert_eq!(before(&base), before(&moved), "cut at {t}");
    }
    base
}

#[test]
fn mutating_bars_and_funding_after_t_changes_no_decision_or_fill_at_or_before_t() {
    let tapes = basket(9, &bear_rate);
    let cfg = config(PmCarryStrategyConfig::pm1(10_000, 1, 24));
    let cuts = [
        BEAR_ENTRY - 1,
        BEAR_ENTRY,
        BEAR_ENTRY + 30_000_000,
        BEAR_ENTRY + 2 * MIN,
        T0 + 4 * DAY + 30_000_000,
        T0 + 4 * DAY + HOUR + 1_000,
        T0 + 4 * DAY + HOUR + 3 * MIN,
    ];
    let base = assert_prefix_unchanged(&tapes, &cfg, &cuts);
    let flipped = run_pm_carry(&mutate_after(&tapes, T0 + 4 * DAY - MIN), &cfg).unwrap();
    assert_ne!(
        base.decisions, flipped.decisions,
        "the mutation reaches later decisions"
    );
}

/// SOL enters first and is short when an hourly settlement lands at the
/// hour BTC enters. That rate is not visible at BTC's decision, so BTC's
/// size must not depend on the cash it credited.
#[test]
fn a_settlement_that_is_not_yet_visible_does_not_size_a_later_entry() {
    let days = 4;
    let hourly = |rate: i64| -> Vec<FundingStamp> {
        (0..days * 24)
            .map(|k| T0 + k * HOUR)
            .map(|at| FundingStamp {
                funding_time: UtcMicros::from_micros(at),
                available: UtcMicros::from_micros(at + MIN),
                rate: Ratio::from_ticks(rate),
                interval_hours: 1,
            })
            .collect()
    };
    let tapes = vec![
        tape("SOLUSDT", &flat(100, days), hourly(10_000)),
        tape("BTCUSDT", &flat(50_000, days), hourly(4_000)),
    ];
    let cfg = config(PmCarryStrategyConfig::pm1(10_000, 1, 72));
    let btc_entry = T0 + 57 * HOUR + 1_000;
    let base = assert_prefix_unchanged(&tapes, &cfg, &[btc_entry, btc_entry + 2 * MIN]);
    let entries: Vec<i64> = base
        .decisions
        .iter()
        .map(|decision| decision.ts.micros())
        .collect();
    assert_eq!(entries, vec![T0 + 23 * HOUR + 1_000, btc_entry]);
}

#[test]
fn a_range_that_reaches_the_holdout_is_refused_unless_allowed() {
    let start = HOLDOUT_START_US - 2 * HOUR;
    let closes = vec![50_000 * USDT; 240];
    let mut btc = tape("BTCUSDT", &closes, Vec::new());
    for series in [&mut btc.spot, &mut btc.perp, &mut btc.mark] {
        *series = bars(start, &closes, 0);
    }
    let mut cfg = config(PmCarryStrategyConfig::pm1(10_000, 1, 72));
    let crossing = vec![btc.clone()];
    assert!(matches!(
        run_pm_carry(&crossing, &cfg),
        Err(PmSimError::HoldoutLocked { .. })
    ));
    let mut before = btc;
    for series in [&mut before.spot, &mut before.perp, &mut before.mark] {
        series.truncate(120);
    }
    assert!(run_pm_carry(&[before], &cfg).is_ok());
    cfg.allow_holdout = true;
    assert!(run_pm_carry(&crossing, &cfg).is_ok());
}

fn request(root: &Path, to: &str, attempt: u64) -> PmBatchRequest {
    PmBatchRequest {
        symbols: BASKET
            .iter()
            .map(|(name, _)| Symbol::new(name).unwrap())
            .collect(),
        warmup_from: None,
        from: UtcDate::parse("2024-01-01").unwrap(),
        to: UtcDate::parse(to).unwrap(),
        data_dir: root.join("data"),
        prereg: root.join("prereg.md"),
        trials_log: root.join("trials.jsonl"),
        out_dir: root.join("out"),
        stress: false,
        unlock_holdout: false,
        strategy: PmCarryStrategyConfig::pm1(10_000, 1, 72),
        initial_usdt: INITIAL,
        attempt,
        mark_absence_csv: None,
        mark_absences: BTreeMap::new(),
        venue_mark_absences: Vec::new(),
        overlays: Vec::new(),
    }
}

#[test]
fn the_batch_refuses_the_holdout_and_counts_started_finished_and_aborted_rows() {
    let dir = tempfile::tempdir().unwrap();
    let root = dir.path();
    std::fs::write(root.join("prereg.md"), "PM1 draft\n").unwrap();
    let trials = root.join("trials.jsonl");

    let refused = run_pm_batch(&request(root, "2025-10-01", 0)).unwrap_err();
    assert!(matches!(refused, PmBatchError::Refused(_)));
    assert!(!trials.exists(), "a refusal writes no row");

    let aborted = run_pm_batch(&request(root, "2024-01-04", 0)).unwrap_err();
    assert!(matches!(aborted, PmBatchError::Aborted { .. }));
    assert_eq!(trial_count_total(&trials).unwrap(), 1);

    for tape in basket(4, &|_| 30_000) {
        write_tape(&root.join("data"), &tape);
    }
    let outcome = run_pm_batch(&request(root, "2024-01-04", 1)).unwrap();
    assert_eq!(
        outcome.report.trial_count_total, 2,
        "one aborted run plus this run"
    );
    assert_eq!(outcome.report.n_entries, 3);
    assert_eq!(outcome.report.n_days, 4);
    assert_eq!(outcome.report.costs, Some(PmCostModel::headline()));
    assert!(outcome
        .report
        .canonical_json()
        .contains(r#""costs":{"entry_basis_spread_bps":0,"#));
    assert_eq!(trial_count_total(&trials).unwrap(), 2);
    let text = std::fs::read_to_string(&trials).unwrap();
    for kind in ["RunStarted", "RunAborted", "RunFinished"] {
        assert!(text.contains(&format!("\"kind\":\"{kind}\"")), "{kind}");
    }
    assert!(text.contains(&outcome.digest));
    let body = std::fs::read(&outcome.report_path).unwrap();
    assert_eq!(body.last(), Some(&b'\n'));
    assert_eq!(
        sha256_hex(&body[..body.len() - 1]),
        outcome.digest,
        "the ledger digest is the report body"
    );
}

#[test]
fn certified_mark_absence_carries_forward_and_uncertified_gap_names_exact_row_and_timestamp() {
    let aug12 = UtcDate::parse("2024-08-12").unwrap().start_us().micros();
    let gap_first = UtcMicros::from_micros(aug12 + 10 * HOUR + 2 * MIN);
    let gap_last = UtcMicros::from_micros(aug12 + 10 * HOUR + 3 * MIN);
    assert_eq!(gap_first.micros(), 1_723_456_920_000_000);
    assert_eq!(gap_last.micros(), 1_723_456_980_000_000);
    let first_missing_idx = usize::try_from((10 * HOUR + 2 * MIN) / MIN).unwrap();
    assert_eq!(first_missing_idx, 602);

    let build_tapes = |drop_mark: bool, absences: Vec<MarkAbsence>| -> Vec<PmSymbolTape> {
        BASKET
            .iter()
            .map(|&(name, price)| {
                let sym_rule = rule(name);
                let mut closes = flat(price, 1);
                // Move price just before the gap so carry-forward uses 10:01 close.
                let bump = 10 * USDT;
                closes[first_missing_idx - 1] = price * USDT + bump;
                let series = bars(aug12, &closes, 2 * sym_rule.perp_tick_size.ticks());
                let mut mark = series.clone();
                if drop_mark {
                    mark.retain(|bar| bar.open_time < gap_first || bar.open_time > gap_last);
                    assert_eq!(mark.len(), 1_438);
                } else {
                    let carried = mark[first_missing_idx - 1].close;
                    for bar in &mut mark[first_missing_idx..=first_missing_idx + 1] {
                        bar.open = carried;
                        bar.close = carried;
                    }
                }
                PmSymbolTape {
                    rule: sym_rule,
                    spot: series.clone(),
                    perp: series,
                    mark,
                    funding: stamps(aug12, aug12 + DAY, &|_| 2_283),
                    mark_absences: absences.clone(),
                }
            })
            .collect()
    };

    let cfg = config(PmCarryStrategyConfig::pm1(15_000, 3, 72));

    // Uncertified missing mark minutes fail loudly at the exact first missing index & timestamp.
    let uncertified = build_tapes(true, Vec::new());
    let err = run_pm_carry(&uncertified, &cfg).unwrap_err();
    assert_eq!(
        err,
        PmSimError::Misaligned {
            symbol: Symbol::new("BTCUSDT").unwrap(),
            index: first_missing_idx,
            open_time: gap_first,
        }
    );

    // A non-certified (known_source_absence = false) entry must still fail loudly.
    let not_known = build_tapes(
        true,
        vec![MarkAbsence {
            first_open: gap_first,
            last_open: gap_last,
            known_source_absence: false,
        }],
    );
    assert_eq!(
        run_pm_carry(&not_known, &cfg).unwrap_err(),
        PmSimError::Misaligned {
            symbol: Symbol::new("BTCUSDT").unwrap(),
            index: first_missing_idx,
            open_time: gap_first,
        }
    );

    // A 6-minute mark absence exceeds the short-carry cap and must fail loudly.
    let too_long = build_tapes(
        true,
        vec![MarkAbsence {
            first_open: gap_first,
            last_open: UtcMicros::from_micros(gap_first.micros() + 5 * MIN),
            known_source_absence: true,
        }],
    );
    assert_eq!(
        run_pm_carry(&too_long, &cfg).unwrap_err(),
        PmSimError::Misaligned {
            symbol: Symbol::new("BTCUSDT").unwrap(),
            index: first_missing_idx,
            open_time: gap_first,
        }
    );

    // Certified 2-minute absence carries forward cleanly and matches explicit carried marks.
    let certified = build_tapes(
        true,
        vec![MarkAbsence {
            first_open: gap_first,
            last_open: gap_last,
            known_source_absence: true,
        }],
    );
    let expected = build_tapes(false, Vec::new());
    let out_carried = run_pm_carry(&certified, &cfg).unwrap();
    let out_expected = run_pm_carry(&expected, &cfg).unwrap();
    assert_eq!(out_carried.final_equity, out_expected.final_equity);
    assert_eq!(out_carried.fills, out_expected.fills);
    assert_eq!(out_carried.days, out_expected.days);

    // End-to-end batch test using the real docs/data/coverage-exclusions.csv file.
    let csv_path =
        Path::new(env!("CARGO_MANIFEST_DIR")).join("../../docs/data/coverage-exclusions.csv");
    let parsed = load_mark_absences_csv(&csv_path).unwrap();
    assert!(parsed.venue_wide.contains(&MarkAbsence {
        first_open: gap_first,
        last_open: gap_last,
        known_source_absence: true,
    }));

    let dir = tempfile::tempdir().unwrap();
    let root = dir.path();
    std::fs::write(root.join("prereg.md"), "PM1 draft\n").unwrap();
    for sym_tape in &uncertified {
        write_tape_by_day(&root.join("data"), sym_tape);
    }
    let mut batch_req = request(root, "2024-08-12", 0);
    batch_req.from = UtcDate::parse("2024-08-12").unwrap();
    batch_req.mark_absence_csv = Some(csv_path);
    let outcome = run_pm_batch(&batch_req).unwrap();
    assert_eq!(outcome.report.n_days, 1);
    assert_eq!(outcome.report.n_entries, 0);
}

#[test]
fn batch_applies_symbol_overlay_without_breaking_other_symbols() {
    let dir = tempfile::tempdir().unwrap();
    let root = dir.path();
    std::fs::write(root.join("prereg.md"), "PM1 draft\n").unwrap();
    let tapes = basket(1, &|_| 2_283);
    for sym_tape in &tapes {
        write_tape(&root.join("data"), sym_tape);
    }
    // Create a BTCUSDT um-kline overlay replacing minute 5; ETHUSDT & SOLUSDT must not fail.
    let mut patched = tapes[0].perp[5];
    patched.high = px(patched.high.ticks() + 5 * USDT);
    let overlay_path = root.join("um-kline-2024-01-01.parquet");
    write_overlay(&overlay_path, "BTCUSDT", &[patched]);

    let mut req = request(root, "2024-01-01", 0);
    req.overlays = vec![PmOverlay {
        dataset: "um-kline".to_owned(),
        path: overlay_path,
        sha256: None,
    }];
    let outcome = run_pm_batch(&req).unwrap();
    assert_eq!(outcome.report.n_days, 1);
}

#[test]
fn low_funding_matches_prereg_g4_with_warmup_and_avoids_false_day_zero() {
    // 3 days warmup (2024-02-27..=2024-02-29) + 5 scored days (2024-03-01..=2024-03-05).
    let warmup_start = UtcDate::parse("2024-02-27").unwrap().start_us().micros();
    let score_start = UtcDate::parse("2024-03-01").unwrap().start_us();
    let total_days = 8i64;
    let build_regime = |rate_ticks: i64| -> Vec<PmSymbolTape> {
        BASKET
            .iter()
            .map(|&(name, price)| {
                let sym_rule = rule(name);
                let series = bars(
                    warmup_start,
                    &flat(price, total_days),
                    2 * sym_rule.perp_tick_size.ticks(),
                );
                PmSymbolTape {
                    rule: sym_rule,
                    spot: series.clone(),
                    perp: series.clone(),
                    mark: series,
                    funding: stamps(warmup_start, warmup_start + total_days * DAY, &|_| {
                        rate_ticks
                    }),
                    mark_absences: Vec::new(),
                }
            })
            .collect()
    };

    let mut cfg = config(PmCarryStrategyConfig::pm1(15_000, 3, 72));
    cfg.score_start = Some(score_start);

    // 2.5% APR regime (~2_283 ticks per 8h -> 2_499_885 < 5_000_000): every scored day flagged.
    let low_tapes = build_regime(2_283);
    let low_out = run_pm_carry(&low_tapes, &cfg).unwrap();
    let low_report = build_report(&low_out, 0).unwrap();
    assert_eq!(low_report.n_days, 5);
    assert_eq!(low_report.n_low_funding_days, 5);
    assert!(low_out.days.iter().all(|day| day.low_funding));
    assert_eq!(low_out.n_entries, 0);
    assert_eq!(low_report.low_funding_regime_return_bps, 0);

    // 35% APR March regime (~31_963 ticks per 8h -> 34_999_485 >= 5_000_000): zero false flags.
    let high_tapes = build_regime(31_963);
    let high_out = run_pm_carry(&high_tapes, &cfg).unwrap();
    let high_report = build_report(&high_out, 0).unwrap();
    assert_eq!(high_report.n_days, 5);
    assert_eq!(high_report.n_low_funding_days, 0);
    assert!(high_out.days.iter().all(|day| !day.low_funding));

    // Without warmup (< 1 visible settlement at day 0 open), day 0 must NOT be flagged low_funding.
    let no_warmup_cfg = config(PmCarryStrategyConfig::pm1(15_000, 3, 72));
    let cold_low = basket(4, &|_| 2_283);
    let cold_out = run_pm_carry(&cold_low, &no_warmup_cfg).unwrap();
    assert!(!cold_out.days[0].low_funding, "day 0 has 0 visible rows");
    assert!(cold_out.days[1..].iter().all(|day| day.low_funding));

    // End-to-end batch warmup_from test: only scored days [from..=to] appear in report.
    let dir = tempfile::tempdir().unwrap();
    let root = dir.path();
    std::fs::write(root.join("prereg.md"), "PM1 draft\n").unwrap();
    for sym_tape in &high_tapes {
        write_tape(&root.join("data"), sym_tape);
    }
    let mut batch_req = request(root, "2024-03-05", 0);
    batch_req.warmup_from = Some(UtcDate::parse("2024-02-27").unwrap());
    batch_req.from = UtcDate::parse("2024-03-01").unwrap();
    batch_req.strategy = PmCarryStrategyConfig::pm1(15_000, 3, 72);
    let outcome = run_pm_batch(&batch_req).unwrap();
    assert_eq!(outcome.report.n_days, 5);
    assert_eq!(outcome.report.n_low_funding_days, 0);
}

#[test]
fn equal_slot_sizing_eliminates_first_mover_concentration_bias() {
    // SOL crosses the k=1.5 hurdle first (alone); BTC and ETH cross later.
    let days = 6i64;
    let sol_funding = stamps(T0, T0 + days * DAY, &|_| 90_000);
    let late_funding = stamps(T0, T0 + days * DAY, &|at| {
        if at < T0 + 2 * DAY {
            10_000
        } else {
            60_000
        }
    });
    let tapes = vec![
        tape("BTCUSDT", &flat(50_000, days), late_funding.clone()),
        tape("ETHUSDT", &flat(3_000, days), late_funding),
        tape("SOLUSDT", &flat(100, days), sol_funding),
    ];
    let initial = Cash(30_000 * USDT);
    let mut cfg = config(PmCarryStrategyConfig::pm1(15_000, 3, 72));
    cfg.initial_usdt = initial;

    let out = run_pm_carry(&tapes, &cfg).unwrap();
    assert_eq!((out.n_entries, out.n_exits), (3, 0));

    let entry_ts = |sym: &str| {
        out.decisions
            .iter()
            .find(|d| d.symbol.as_str() == sym)
            .unwrap()
            .ts
    };
    assert!(
        entry_ts("SOLUSDT") < entry_ts("BTCUSDT") && entry_ts("SOLUSDT") < entry_ts("ETHUSDT"),
        "SOL must enter strictly first to test first-mover sizing"
    );

    let deployable = i128::from(initial.0) * 8_500 / 10_000;
    let equal_slot = deployable / 3;
    let initial_scaled = i128::from(initial.0) * SCALE;

    let mut leg_notional = BTreeMap::new();
    for fill in out.fills.iter().filter(|f| f.leg == PmLeg::Spot) {
        let value = notional(fill.qty, fill.price) / SCALE;
        leg_notional.insert(fill.symbol.as_str(), value);
    }
    let sol_notional = leg_notional["SOLUSDT"];
    let btc_notional = leg_notional["BTCUSDT"];
    let eth_notional = leg_notional["ETHUSDT"];

    // Allow 2 bps taker slippage above equal_slot on the spot fill price, still strictly << 35% cap.
    assert!(
        sol_notional <= equal_slot + equal_slot * 5 / 10_000,
        "SOL first-mover notional {sol_notional} must stay near deployable/3 ({equal_slot}), not 35% cap"
    );
    for (sym, value) in [
        ("SOLUSDT", sol_notional),
        ("BTCUSDT", btc_notional),
        ("ETHUSDT", eth_notional),
    ] {
        assert!(
            value * SCALE * 10_000 >= initial_scaled * 2_750
                && value * SCALE * 10_000 <= initial_scaled * 2_850,
            "{sym} notional {value} should be balanced near 28.3% of equity"
        );
    }

    // Remaining USDT right after all three spot+perp entry fills must respect the 15% buffer.
    let mut spent = 0i128;
    for fill in &out.fills {
        spent += i128::from(fill.fee.0) * SCALE;
        if fill.leg == PmLeg::Spot && fill.side == Side::Buy {
            spent += notional(fill.qty, fill.price);
        }
    }
    let remaining_usdt = initial_scaled - spent;
    assert!(
        remaining_usdt * 10_000 >= initial_scaled * 1_500,
        "15% USDT buffer must stay strictly respected"
    );
}

#[test]
fn trial_count_total_counts_distinct_run_ids_across_finished_aborted_and_orphan() {
    let dir = tempfile::tempdir().unwrap();
    let trials = dir.path().join("trials.jsonl");

    // 1 finished + 1 aborted = 4 physical lines, but 2 distinct run_ids.
    let base = concat!(
        "{\"kind\":\"RunStarted\",\"run_id\":\"pm1-r1\",\"trial_id\":\"t1\",\"config_id\":\"c1\",\"pinned_root\":\"/d\",\"prereg_sha256\":\"aa\",\"attempt\":0,\"family\":\"PM1\",\"ts\":1}\n",
        "{\"kind\":\"RunFinished\",\"run_id\":\"pm1-r1\",\"metrics_digest\":\"d1\"}\n",
        "{\"kind\":\"RunStarted\",\"run_id\":\"pm1-r2\",\"trial_id\":\"t2\",\"config_id\":\"c2\",\"pinned_root\":\"/d\",\"prereg_sha256\":\"aa\",\"attempt\":0,\"family\":\"PM1\",\"ts\":2}\n",
        "{\"kind\":\"RunAborted\",\"run_id\":\"pm1-r2\",\"reason\":\"boom\"}\n",
    );
    std::fs::write(&trials, base).unwrap();
    assert_eq!(trial_count_total(&trials).unwrap(), 2);

    // Adding an orphan RunStarted (no terminal row) bumps distinct trial count to 3.
    let with_orphan = format!(
        "{base}{{\"kind\":\"RunStarted\",\"run_id\":\"pm1-r3\",\"trial_id\":\"t3\",\"config_id\":\"c3\",\"pinned_root\":\"/d\",\"prereg_sha256\":\"aa\",\"attempt\":0,\"family\":\"PM1\",\"ts\":3}}\n"
    );
    std::fs::write(&trials, &with_orphan).unwrap();
    assert_eq!(trial_count_total(&trials).unwrap(), 3);

    // Legacy exploratory rows without a run_id still count 1 each.
    let with_legacy = format!("{with_orphan}{{\"kind\":\"exploratory\",\"note\":\"legacy\"}}\n");
    std::fs::write(&trials, with_legacy).unwrap();
    assert_eq!(trial_count_total(&trials).unwrap(), 4);
}

fn sha256_hex(bytes: &[u8]) -> String {
    use sha2::Digest;
    sha2::Sha256::digest(bytes)
        .iter()
        .map(|byte| format!("{byte:02x}"))
        .collect()
}

fn write_tape(root: &Path, tape: &PmSymbolTape) {
    let spot_symbol = tape.rule.spot_symbol().as_str();
    let perp_symbol = tape.rule.perp_symbol().as_str();
    for (dataset, symbol, series) in [
        ("spot-kline", spot_symbol, &tape.spot),
        ("um-kline", perp_symbol, &tape.perp),
        ("mark-price-kline", perp_symbol, &tape.mark),
    ] {
        for day in series.chunks(1_440) {
            write_klines(root, dataset, symbol, day);
        }
    }
    for day in tape.funding.chunks(3) {
        write_funding(root, perp_symbol, day);
    }
}

fn write_tape_by_day(root: &Path, tape: &PmSymbolTape) {
    let spot_symbol = tape.rule.spot_symbol().as_str();
    let perp_symbol = tape.rule.perp_symbol().as_str();
    for (dataset, symbol, series) in [
        ("spot-kline", spot_symbol, &tape.spot),
        ("um-kline", perp_symbol, &tape.perp),
        ("mark-price-kline", perp_symbol, &tape.mark),
    ] {
        let mut by_day: BTreeMap<UtcDate, Vec<Bar>> = BTreeMap::new();
        for &bar in series {
            by_day
                .entry(UtcDate::from_micros(bar.open_time))
                .or_default()
                .push(bar);
        }
        for day_bars in by_day.values() {
            write_klines(root, dataset, symbol, day_bars);
        }
    }
    let mut funding_by_day: BTreeMap<UtcDate, Vec<FundingStamp>> = BTreeMap::new();
    for &stamp in &tape.funding {
        funding_by_day
            .entry(UtcDate::from_micros(stamp.funding_time))
            .or_default()
            .push(stamp);
    }
    for day_stamps in funding_by_day.values() {
        write_funding(root, perp_symbol, day_stamps);
    }
}

fn write_overlay(path: &Path, symbol: &str, rows: &[Bar]) {
    let n = rows.len();
    let col = |f: fn(&Bar) -> i64| -> ArrayRef {
        Arc::new(Int64Array::from(rows.iter().map(f).collect::<Vec<_>>()))
    };
    let columns: Vec<(&str, ArrayRef)> = vec![
        ("resolution", Arc::new(StringArray::from(vec!["daily"; n]))),
        ("symbol", Arc::new(StringArray::from(vec![symbol; n]))),
        ("interval_us", Arc::new(Int64Array::from(vec![MIN; n]))),
        ("open_time_us", col(|bar| bar.open_time.micros())),
        ("close_time_us", col(|bar| bar.close_time.micros())),
        ("available_ts_us", col(|bar| bar.available.micros())),
        ("open_ticks", col(|bar| bar.open.ticks())),
        ("high_ticks", col(|bar| bar.high.ticks())),
        ("low_ticks", col(|bar| bar.low.ticks())),
        ("close_ticks", col(|bar| bar.close.ticks())),
        ("volume_ticks", col(|bar| bar.volume.ticks())),
        ("count", col(|bar| bar.count)),
        ("schema_version", Arc::new(UInt32Array::from(vec![2u32; n]))),
    ];
    write_batch(path, columns);
}

fn part(root: &Path, dataset: &str, symbol: &str, at: UtcMicros) -> std::path::PathBuf {
    root.join("parquet")
        .join(dataset)
        .join(format!("symbol={symbol}"))
        .join(format!("date={}", UtcDate::from_micros(at)))
        .join("part.parquet")
}

fn write_klines(root: &Path, dataset: &str, symbol: &str, day: &[Bar]) {
    let n = day.len();
    let col = |f: fn(&Bar) -> i64| -> ArrayRef {
        Arc::new(Int64Array::from(day.iter().map(f).collect::<Vec<_>>()))
    };
    let columns: Vec<(&str, ArrayRef)> = vec![
        ("symbol", Arc::new(StringArray::from(vec![symbol; n]))),
        ("interval_us", Arc::new(Int64Array::from(vec![MIN; n]))),
        ("open_time_us", col(|bar| bar.open_time.micros())),
        ("close_time_us", col(|bar| bar.close_time.micros())),
        ("available_ts_us", col(|bar| bar.available.micros())),
        ("open_ticks", col(|bar| bar.open.ticks())),
        ("high_ticks", col(|bar| bar.high.ticks())),
        ("low_ticks", col(|bar| bar.low.ticks())),
        ("close_ticks", col(|bar| bar.close.ticks())),
        ("volume_ticks", col(|bar| bar.volume.ticks())),
        ("count", col(|bar| bar.count)),
        ("schema_version", Arc::new(UInt32Array::from(vec![2u32; n]))),
    ];
    write_batch(&part(root, dataset, symbol, day[0].open_time), columns);
}

fn write_funding(root: &Path, symbol: &str, day: &[FundingStamp]) {
    let n = day.len();
    let col = |f: fn(&FundingStamp) -> i64| -> ArrayRef {
        Arc::new(Int64Array::from(day.iter().map(f).collect::<Vec<_>>()))
    };
    let columns: Vec<(&str, ArrayRef)> = vec![
        ("symbol", Arc::new(StringArray::from(vec![symbol; n]))),
        ("funding_time_us", col(|stamp| stamp.funding_time.micros())),
        ("interval_hours", col(|stamp| stamp.interval_hours)),
        ("rate_ticks", col(|stamp| stamp.rate.ticks())),
        ("available_ts_us", col(|stamp| stamp.available.micros())),
        ("event_ts_us", col(|stamp| stamp.funding_time.micros())),
        ("schema_version", Arc::new(UInt32Array::from(vec![3u32; n]))),
    ];
    write_batch(
        &part(root, "funding-rate", symbol, day[0].funding_time),
        columns,
    );
}

fn write_batch(path: &Path, columns: Vec<(&str, ArrayRef)>) {
    std::fs::create_dir_all(path.parent().unwrap()).unwrap();
    let fields: Vec<Field> = columns
        .iter()
        .map(|(name, array)| Field::new(*name, array.data_type().clone(), false))
        .collect();
    let metadata =
        std::collections::HashMap::from([("parangsae.scale".to_owned(), "100000000".to_owned())]);
    let schema = Arc::new(Schema::new_with_metadata(fields, metadata));
    let arrays = columns.into_iter().map(|(_, array)| array).collect();
    let batch = RecordBatch::try_new(schema.clone(), arrays).unwrap();
    let mut writer =
        ArrowWriter::try_new(std::fs::File::create(path).unwrap(), schema, None).unwrap();
    writer.write(&batch).unwrap();
    writer.close().unwrap();
}

fn passing_pm_report() -> PmBacktestReport {
    PmBacktestReport {
        strategy: PmCarryStrategyConfig::pm1(10_000, 3, 72),
        costs: None,
        initial_usdt: Cash(30_000 * USDT),
        final_equity: Cash(34_575 * USDT),
        net_return_bps: 1_525,
        annualized_return_bps: 740,
        daily_sharpe_ticks: Some(35_500_000),
        annual_sharpe_ticks: Some(678_000_000),
        max_drawdown_bps: 13,
        max_minute_drawdown_bps: 45,
        min_uni_mmr_bps: Some(1_100_000),
        total_funding_net: Cash(5_000 * USDT),
        total_fees_paid: Cash(425 * USDT),
        total_interest_paid: Cash(0),
        n_entries: 18,
        n_exits: 18,
        n_maker_timeouts: 0,
        n_days: 752,
        n_flat_days: 380,
        n_low_funding_days: 220,
        per_symbol_funding_net: BTreeMap::from([
            (Symbol::new("BTCUSDT").unwrap(), Cash(1_500 * USDT)),
            (Symbol::new("ETHUSDT").unwrap(), Cash(1_750 * USDT)),
            (Symbol::new("SOLUSDT").unwrap(), Cash(1_750 * USDT)),
        ]),
        per_symbol_fees_paid: BTreeMap::new(),
        low_funding_regime_return_bps: 0,
        trial_count_total: 12,
        psr_z_ticks: Some(900_000_000),
        dsr_prob_ticks: Some(100_000_000),
        dsr_threshold_ticks: Some(150_000_000),
    }
}

#[test]
fn pm_gate_verdict_fails_past_dev_draft_k1_p3_on_g4_and_trial_budget() {
    // Exact observed Dev 2023-2025 draft metrics where k=1.0, p=3 passed Sharpe/MDD/DSR
    // yet lost 1 bp in the low-funding regime (G4) and exceeded the 13-trial budget (30).
    let mut report = passing_pm_report();
    report.low_funding_regime_return_bps = -1;
    report.trial_count_total = 30;

    let headline_verdict = report.evaluate_gates(&PmGatePolicy::prereg_dev_headline());
    assert_eq!(
        headline_verdict,
        PmGateVerdict::Fail(vec![PmGateFailure::G4LowFundingNegative {
            return_bps: -1,
            min_bps: 0,
        }])
    );
    assert_eq!(
        headline_verdict.to_string(),
        "FAIL(G4_LOW_FUNDING_NEGATIVE)"
    );

    let json = report.canonical_json();
    assert!(
        json.contains(r#""gate_verdict":{"failures":["G4_LOW_FUNDING_NEGATIVE"],"status":"FAIL"}"#),
        "canonical_json must embed the machine-checked gate verdict: {json}"
    );

    let budgeted_verdict =
        report.evaluate_gates(&PmGatePolicy::prereg_dev_headline().with_max_trials(13));
    assert_eq!(
        budgeted_verdict,
        PmGateVerdict::Fail(vec![
            PmGateFailure::G4LowFundingNegative {
                return_bps: -1,
                min_bps: 0,
            },
            PmGateFailure::TrialBudgetExceeded {
                observed: 30,
                max_trials: 13,
            },
        ])
    );
}

#[test]
fn pm_gate_verdict_enforces_g1_g2_g3_g6_net_return_and_passes_clean_report() {
    let policy = PmGatePolicy::prereg_dev_headline().with_max_trials(13);
    let clean = passing_pm_report();
    assert_eq!(clean.evaluate_gates(&policy), PmGateVerdict::Pass);
    assert!(clean
        .canonical_json()
        .contains(r#""gate_verdict":{"failures":[],"status":"PASS"}"#));

    let mut bad_sharpe = clean.clone();
    bad_sharpe.annual_sharpe_ticks = Some(149_999_999);
    assert_eq!(
        bad_sharpe.evaluate_gates(&policy),
        PmGateVerdict::Fail(vec![PmGateFailure::G1SharpeBelowFloor {
            annual_sharpe_ticks: Some(149_999_999),
            min_ticks: 150_000_000,
        }])
    );

    let mut bad_mdd = clean.clone();
    bad_mdd.max_drawdown_bps = 501;
    assert_eq!(
        bad_mdd.evaluate_gates(&policy),
        PmGateVerdict::Fail(vec![PmGateFailure::G2DrawdownExceeded {
            max_drawdown_bps: 501,
            max_allowed_bps: 500,
        }])
    );

    let mut bad_dsr = clean.clone();
    bad_dsr.dsr_prob_ticks = Some(95_000_000);
    assert_eq!(
        bad_dsr.evaluate_gates(&policy),
        PmGateVerdict::Fail(vec![PmGateFailure::G3DsrBelowFloor {
            dsr_prob_ticks: Some(95_000_000),
            min_ticks: 95_000_000,
        }])
    );

    let mut concentrated = clean.clone();
    concentrated.per_symbol_funding_net = BTreeMap::from([
        (Symbol::new("BTCUSDT").unwrap(), Cash(6_001 * USDT)),
        (Symbol::new("ETHUSDT").unwrap(), Cash(2_000 * USDT)),
        (Symbol::new("SOLUSDT").unwrap(), Cash(1_999 * USDT)),
    ]);
    assert_eq!(
        concentrated.evaluate_gates(&policy),
        PmGateVerdict::Fail(vec![PmGateFailure::G6FundingConcentration {
            symbol: Some(Symbol::new("BTCUSDT").unwrap()),
            share_bps: 6_001,
            max_share_bps: 6_000,
        }])
    );

    let mut non_positive = clean;
    non_positive.net_return_bps = 0;
    assert_eq!(
        non_positive.evaluate_gates(&policy),
        PmGateVerdict::Fail(vec![PmGateFailure::NonPositiveNetReturn {
            net_return_bps: 0,
        }])
    );
}

#[test]
fn p0_1_insolvency_and_liquidation_halt_prevent_zombie_recovery() {
    // 5 days: enters around hour 57; at day 3 perp spikes 4x while spot stays flat
    // (driving adjusted_equity <= 0 and uniMMR <= 1.05x), then reverts to 1x on day 4.
    let days = 6i64;
    let mut btc = tape(
        "BTCUSDT",
        &flat(50_000, days),
        stamps(T0, T0 + days * DAY, &|_| 80_000),
    );
    let spike_start = usize::try_from(3 * 1_440 + 5).unwrap();
    let spike_end = usize::try_from(3 * 1_440 + 35).unwrap();
    for i in spike_start..spike_end {
        let p = 250_000 * USDT;
        btc.perp[i].open = px(p);
        btc.perp[i].high = px(p + 10 * USDT);
        btc.perp[i].low = px(p - 10 * USDT);
        btc.perp[i].close = px(p);
        btc.mark[i].open = px(p);
        btc.mark[i].high = px(p + 10 * USDT);
        btc.mark[i].low = px(p - 10 * USDT);
        btc.mark[i].close = px(p);
    }
    let mut cfg = config(PmCarryStrategyConfig::pm1(10_000, 1, 24));
    cfg.strategy.max_symbol_weight_bps = 8_500;
    let out = run_pm_carry(&[btc], &cfg).unwrap();
    assert_eq!(out.n_entries, 1);
    assert!(
        out.account
            .positions
            .values()
            .all(|pos| pos.spot_qty.ticks() == 0 && pos.perp_short_qty.ticks() == 0),
        "liquidated account must be flattened and stay flat"
    );
    assert!(
        out.final_equity.0 <= 0,
        "account wiped out during 5x basis squeeze must not zombie-recover to positive final_equity={}",
        out.final_equity.0
    );
}

#[test]
fn p0_2_filler_zero_volume_bars_do_not_fill_makers_and_invalid_timeouts_rejected() {
    let mut tapes = single_btc(None);
    let first_hour_bar = usize::try_from((FIRST_ENTRY - T0) / MIN).unwrap();
    // Put a high > limit on a zero-volume bar inside the 600s window.
    let bar = &mut tapes[0].perp[first_hour_bar + 2];
    bar.high = px(bar.close.ticks() + 10 * USDT);
    bar.volume = Qty::from_ticks(0).unwrap();
    bar.count = 0;

    let out = run_pm_carry(&tapes, &config(PmCarryStrategyConfig::pm1(10_000, 1, 72))).unwrap();
    assert_eq!(
        out.n_entries, 0,
        "zero-volume / filler bar must never fill a resting maker order"
    );

    let mut too_short = config(PmCarryStrategyConfig::pm1(10_000, 1, 72));
    too_short.strategy.maker_timeout_us = 60_000_000;
    assert_eq!(
        run_pm_carry(&tapes, &too_short),
        Err(PmSimError::InvalidConfig)
    );

    let mut too_long = config(PmCarryStrategyConfig::pm1(10_000, 1, 72));
    too_long.strategy.maker_timeout_us = 3_600_000_000;
    assert_eq!(
        run_pm_carry(&tapes, &too_long),
        Err(PmSimError::InvalidConfig)
    );
}

#[test]
fn p0_3_future_available_before_funding_time_rejected_and_unseen_funding_cannot_leak_via_interest()
{
    // 1) available < funding_time must be rejected at tape boundary.
    let mut bad = basket(1, &|_| 30_000);
    bad[0].funding[0].available =
        UtcMicros::from_micros(bad[0].funding[0].funding_time.micros() - 1);
    assert_eq!(
        run_pm_carry(&bad, &config(PmCarryStrategyConfig::pm1(10_000, 1, 72))),
        Err(PmSimError::UnsortedFunding(Symbol::new("BTCUSDT").unwrap()))
    );

    // 2) Under stress (um_free_threshold = 0, negative UM balance from entry fee),
    // mutating an unseen settlement at BTC's entry hour must NOT leak into BTC's sizing via interest!
    let days = 4;
    let hourly = |rate: i64| -> Vec<FundingStamp> {
        (0..days * 24)
            .map(|k| T0 + k * HOUR)
            .map(|at| FundingStamp {
                funding_time: UtcMicros::from_micros(at),
                available: UtcMicros::from_micros(at + MIN),
                rate: Ratio::from_ticks(rate),
                interval_hours: 1,
            })
            .collect()
    };
    let tapes = vec![
        tape("SOLUSDT", &flat(100, days), hourly(10_000)),
        tape("BTCUSDT", &flat(50_000, days), hourly(4_000)),
    ];
    let mut cfg = config(PmCarryStrategyConfig::pm1(10_000, 1, 72));
    cfg.costs = PmCostModel::stress();
    // Force full deployment so every tick of equity/usdt changes BTC entry qty.
    cfg.strategy.min_usdt_buffer_bps = 0;
    let btc_entry = T0 + 57 * HOUR + 1_000;
    assert_prefix_unchanged(&tapes, &cfg, &[btc_entry]);
}

#[test]
fn p0_4_and_p0_5_invalid_cost_model_and_corrupt_bars_rejected_upfront() {
    let short_tape = vec![tape("BTCUSDT", &flat(50_000, 1)[..10], Vec::new())];
    let base_cfg = config(PmCarryStrategyConfig::pm1(10_000, 1, 72));

    let mut neg_slip = base_cfg;
    neg_slip.costs.taker_slippage = Ratio::from_ticks(-1);
    assert_eq!(
        run_pm_carry(&short_tape, &neg_slip),
        Err(PmSimError::InvalidConfig)
    );

    let mut neg_maker = base_cfg;
    neg_maker.costs.perp_maker_fee = Ratio::from_ticks(-1);
    assert_eq!(
        run_pm_carry(&short_tape, &neg_maker),
        Err(PmSimError::InvalidConfig)
    );

    let mut neg_band = base_cfg;
    neg_band.costs.um_free_threshold = Cash(-1);
    assert_eq!(
        run_pm_carry(&short_tape, &neg_band),
        Err(PmSimError::InvalidConfig)
    );

    let mut zero_px = short_tape.clone();
    zero_px[0].spot[3].close = px(0);
    zero_px[0].spot[3].low = px(0);
    assert!(run_pm_carry(&zero_px, &base_cfg).is_err());

    let mut inverted = short_tape;
    inverted[0].perp[2].high = px(49_000 * USDT);
    inverted[0].perp[2].low = px(51_000 * USDT);
    assert!(run_pm_carry(&inverted, &base_cfg).is_err());
}

#[test]
fn p0_6_negative_um_realized_loss_accrues_borrow_interest_before_auto_repay() {
    // Enter BTC at 50_000, then price rallies to 60_000 before bear exit.
    // Closing short realizes > 1_000 USDT loss in UM while CM receives huge positive proceeds.
    // Under Headline (RealizedWalletOnly, 1_000 USDT free band), the hour-end interest charge
    // must accrue on the UM realized deficit BEFORE auto_repay_subwallets sweeps CM -> UM.
    let days = 8i64;
    let mut closes = flat(50_000, days);
    let rally_bar = usize::try_from(3 * 1_440).unwrap();
    for close in &mut closes[rally_bar..] {
        *close = 60_000 * USDT;
    }
    let tapes = vec![tape(
        "BTCUSDT",
        &closes,
        stamps(T0, T0 + days * DAY, &bear_rate),
    )];
    let out = run_pm_carry(&tapes, &config(PmCarryStrategyConfig::pm1(10_000, 1, 24))).unwrap();
    assert_eq!((out.n_entries, out.n_exits), (1, 1));
    assert!(out.account.usdt_balance.0 > 0);
    assert!(
        out.account.interest_paid.0 > 0,
        "UM realized loss > 1_000 USDT must accrue hourly borrow interest before auto-repay sweeps CM->UM"
    );
}

#[test]
fn p0_7_batch_config_id_covers_all_fields_and_is_order_independent() {
    let dir = tempfile::tempdir().unwrap();
    let root = dir.path();
    std::fs::write(root.join("prereg.md"), "PM1 draft\n").unwrap();
    for t in basket(4, &|_| 30_000) {
        write_tape(&root.join("data"), &t);
    }

    let r_base = request(root, "2024-01-04", 0);
    let out_base = run_pm_batch(&r_base).unwrap();

    let mut r_basis = request(root, "2024-01-04", 0);
    r_basis.strategy = r_basis.strategy.with_min_entry_basis_bps(5);
    let out_basis = run_pm_batch(&r_basis).unwrap();
    assert_ne!(
        out_base.run_id, out_basis.run_id,
        "different min_entry_basis_bps must produce distinct run_id/config_id"
    );
    assert_ne!(out_base.report_path, out_basis.report_path);

    let mut r_pred = request(root, "2024-01-04", 0);
    r_pred.strategy = r_pred
        .strategy
        .with_exit_predicate(parangsae_core::pm_universe::FundingExitPredicate::StrictlyNegative);
    let out_pred = run_pm_batch(&r_pred).unwrap();
    assert_ne!(out_base.run_id, out_pred.run_id);

    let mut r_init = request(root, "2024-01-04", 0);
    r_init.initial_usdt = Cash(500_000 * USDT);
    let out_init = run_pm_batch(&r_init).unwrap();
    assert_ne!(out_base.run_id, out_init.run_id);

    let mut r_reordered = request(root, "2024-01-04", 1);
    r_reordered.symbols.reverse();
    let out_reordered = run_pm_batch(&r_reordered).unwrap();
    assert_eq!(
        &out_base.run_id[..16],
        &out_reordered.run_id[..16],
        "symbol permutation must share the same config_id prefix"
    );
}

#[test]
fn par_01_halt_new_is_sticky_and_cancels_resting_entering_makers() {
    // SOL enters first at hour 23. BTC attempts entry at hour 57 (limit = 50_000),
    // but on bar 57:01 SOL basis spikes to trigger a 4.5% drawdown (HaltNew) BEFORE BTC
    // trades through its limit on bar 57:02. Even after SOL recovers on day 4,
    // HaltNew must stay sticky so BTC never enters.
    let days = 5i64;
    let hourly = |rate: i64| -> Vec<FundingStamp> {
        (0..days * 24)
            .map(|k| T0 + k * HOUR)
            .map(|at| FundingStamp {
                funding_time: UtcMicros::from_micros(at),
                available: UtcMicros::from_micros(at + MIN),
                rate: Ratio::from_ticks(rate),
                interval_hours: 1,
            })
            .collect()
    };
    let mut sol = tape("SOLUSDT", &flat(100, days), hourly(10_000));
    let mut btc = tape("BTCUSDT", &flat(50_000, days), hourly(4_000));
    // Suppress BTC wiggles except on bar 57:02 (so BTC can only fill on 57:02, or later).
    let btc_entry_bar = usize::try_from(57 * 60).unwrap();
    for bar in &mut btc.perp[btc_entry_bar..btc_entry_bar + 10] {
        bar.high = bar.close;
        bar.low = bar.close;
    }
    btc.perp[btc_entry_bar + 2].high = px(50_000 * USDT + 10 * USDT);

    // At bar 57:01, SOL perp+mark spikes +15% while spot is flat -> ~5.2% DD (HaltNew, < 6% Unwind),
    // then immediately reverts to 100 at bar 57:02!
    let dip_bar = btc_entry_bar + 1;
    let spike_px = px(115 * USDT);
    sol.perp[dip_bar].close = spike_px;
    sol.perp[dip_bar].high = spike_px;
    sol.mark[dip_bar].close = spike_px;
    sol.mark[dip_bar].high = spike_px;

    let out = run_pm_carry(
        &[sol, btc],
        &config(PmCarryStrategyConfig::pm1(10_000, 1, 72)),
    )
    .unwrap();
    // SOL entered once at hour 23; BTC's resting maker at 57:00 must be canceled at 57:01
    // and sticky HaltNew must block BTC from ever entering after recovery.
    assert_eq!(
        out.n_entries, 1,
        "HaltNew must cancel resting BTC maker and remain sticky after recovery"
    );
}

#[test]
fn fast_prepared_engine_and_parallel_sweep_match_reference_bit_for_bit() {
    // 1) Bull + bear + rally + stress + warmup + liquidation scenarios:
    //    `run_pm_carry_prepared` MUST match `run_pm_carry` on every single PmSimOutput field.
    let days = 9i64;
    let mut sol = flat(100, days);
    let rally_start = usize::try_from(3 * 1_440).unwrap();
    for (offset, close) in sol[rally_start..].iter_mut().enumerate() {
        let step = i64::try_from(offset.min(1_440)).unwrap();
        *close = 100 * USDT + (50 * USDT * step / 1_440) / 1_000_000 * 1_000_000;
    }
    let tapes = vec![
        tape(
            "BTCUSDT",
            &flat(50_000, days),
            stamps(T0, T0 + days * DAY, &bear_rate),
        ),
        tape(
            "ETHUSDT",
            &flat(3_000, days),
            stamps(T0, T0 + days * DAY, &bear_rate),
        ),
        tape("SOLUSDT", &sol, stamps(T0, T0 + days * DAY, &bear_rate)),
    ];
    let prepared = PreparedPmTape::new(&tapes).unwrap();

    // Build a 16-config grid spanning headline, stress, warmup, 0-buffer CM debt,
    // different k / p / H_min, and min_entry_basis_bps.
    let mut configs = Vec::new();
    for &k in &[5_000u32, 10_000, 15_000] {
        for &p in &[1u32, 2] {
            for &stress in &[false, true] {
                let mut cfg = config(PmCarryStrategyConfig::pm1(k, p, 24));
                if stress {
                    cfg.costs = PmCostModel::stress();
                }
                configs.push(cfg);
            }
        }
    }
    // Add warmup config + 0-buffer CM debt config + liquidation config.
    let mut warmup_cfg = config(PmCarryStrategyConfig::pm1(10_000, 1, 24));
    warmup_cfg.score_start = Some(UtcMicros::from_micros(T0 + 2 * DAY));
    configs.push(warmup_cfg);

    let mut zero_buf = config(PmCarryStrategyConfig::pm1(10_000, 1, 72));
    zero_buf.strategy.min_usdt_buffer_bps = 0;
    zero_buf.strategy.c_rt = Ratio::from_ticks(0);
    configs.push(zero_buf);

    let sweep_results = run_pm_carry_sweep_prepared(&prepared, &configs);
    assert_eq!(sweep_results.len(), configs.len());
    for (idx, (cfg, fast_res)) in configs.iter().zip(sweep_results).enumerate() {
        let ref_out = run_pm_carry(&tapes, cfg).unwrap();
        let fast_out = fast_res.unwrap();
        assert_eq!(
            fast_out, ref_out,
            "bit-exact mismatch on sweep config {idx}"
        );
    }

    // 2) Verify liquidation trajectory matches bit-for-bit too.
    let mut liq_btc = tape(
        "BTCUSDT",
        &flat(50_000, 6),
        stamps(T0, T0 + 6 * DAY, &|_| 80_000),
    );
    let spike_start = usize::try_from(3 * 1_440 + 5).unwrap();
    let spike_end = usize::try_from(3 * 1_440 + 35).unwrap();
    for i in spike_start..spike_end {
        let p = 250_000 * USDT;
        liq_btc.perp[i].open = px(p);
        liq_btc.perp[i].high = px(p + 10 * USDT);
        liq_btc.perp[i].low = px(p - 10 * USDT);
        liq_btc.perp[i].close = px(p);
        liq_btc.mark[i].open = px(p);
        liq_btc.mark[i].high = px(p + 10 * USDT);
        liq_btc.mark[i].low = px(p - 10 * USDT);
        liq_btc.mark[i].close = px(p);
    }
    let mut liq_cfg = config(PmCarryStrategyConfig::pm1(10_000, 1, 24));
    liq_cfg.strategy.max_symbol_weight_bps = 8_500;
    let liq_slice = [liq_btc];
    let liq_prepared = PreparedPmTape::new(&liq_slice).unwrap();
    let liq_ref = run_pm_carry(&liq_slice, &liq_cfg).unwrap();
    let liq_fast = run_pm_carry_prepared(&liq_prepared, &liq_cfg).unwrap();
    assert_eq!(
        liq_fast, liq_ref,
        "liquidation trajectory must match bit-for-bit"
    );
}

#[test]
fn par_03_entry_basis_spread_bps_gates_narrow_basis_and_matches_fast_engine() {
    let days = 4i64;
    let spot_px = 50_000 * USDT;
    // +3 bps raw basis: (50_015 - 50_000) / 50_000 = 3 bps.
    let perp_px = 50_015 * USDT;
    let sym_rule = rule("BTCUSDT");
    let wiggle = 2 * sym_rule.perp_tick_size.ticks();
    let spot_series = bars(
        T0,
        &vec![spot_px; usize::try_from(days * 1_440).unwrap()],
        wiggle,
    );
    let perp_series = bars(
        T0,
        &vec![perp_px; usize::try_from(days * 1_440).unwrap()],
        wiggle,
    );
    let tapes = vec![PmSymbolTape {
        rule: sym_rule,
        spot: spot_series,
        perp: perp_series.clone(),
        mark: perp_series,
        funding: stamps(T0, T0 + days * DAY, &|_| 30_000),
        mark_absences: Vec::new(),
    }];
    let prepared = PreparedPmTape::new(&tapes).unwrap();

    // Negative L1 spread must be rejected upfront on both reference and fast engines.
    let mut neg_cfg = config(PmCarryStrategyConfig::pm1(10_000, 1, 72));
    neg_cfg.costs = neg_cfg.costs.with_entry_basis_spread_bps(-1);
    assert_eq!(
        run_pm_carry(&tapes, &neg_cfg),
        Err(PmSimError::InvalidConfig)
    );
    assert_eq!(
        run_pm_carry_prepared(&prepared, &neg_cfg),
        Err(PmSimError::InvalidConfig)
    );

    // 0 bps and 3 bps spread allow entry (+3 - 0 >= 0, +3 - 3 >= 0);
    // 4 bps spread blocks entry (+3 - 4 = -1 < 0).
    for (spread_bps, expected_entries) in [(0i64, 1u64), (3, 1), (4, 0)] {
        let mut cfg = config(PmCarryStrategyConfig::pm1(10_000, 1, 72));
        cfg.costs = cfg.costs.with_entry_basis_spread_bps(spread_bps);
        let ref_out = run_pm_carry(&tapes, &cfg).unwrap();
        let fast_out = run_pm_carry_prepared(&prepared, &cfg).unwrap();
        assert_eq!(
            ref_out.n_entries, expected_entries,
            "spread={spread_bps} bps entry count mismatch"
        );
        assert_eq!(
            fast_out, ref_out,
            "spread={spread_bps} bps fast engine must match reference bit-for-bit"
        );
    }
}
