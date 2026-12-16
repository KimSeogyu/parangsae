//! PM1 multi-symbol carry backtest on synthetic tapes: regimes, the maker
//! deadline, causality, the holdout lock, and `trials.jsonl` row counting.

use std::path::Path;
use std::sync::Arc;

use arrow_array::{ArrayRef, Int64Array, RecordBatch, StringArray, UInt32Array};
use arrow_schema::{Field, Schema};
use parangsae_backtest::pm_carry::{
    build_report, run_pm_batch, run_pm_carry, trial_count_total, ExitReason, PmAction,
    PmBatchError, PmBatchRequest, PmCarryStrategyConfig, PmCostModel, PmLeg, PmSimConfig,
    PmSimError, PmSimOutput, PmSymbolTape,
};
use parangsae_backtest::{FundingStamp, UtcDate, HOLDOUT_START_US};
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
    let tapes = basket(9, &bear_rate);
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
    assert_eq!(report.n_flat_days, 6);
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
        let pos = &out.account.positions[&tape.rule.symbol];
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
    assert_eq!(trial_count_total(&trials).unwrap(), 2);

    for tape in basket(4, &|_| 30_000) {
        write_tape(&root.join("data"), &tape);
    }
    let outcome = run_pm_batch(&request(root, "2024-01-04", 1)).unwrap();
    assert_eq!(
        outcome.report.trial_count_total, 3,
        "two rows plus this RunStarted"
    );
    assert_eq!(outcome.report.n_entries, 3);
    assert_eq!(outcome.report.n_days, 4);
    assert_eq!(trial_count_total(&trials).unwrap(), 4);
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

fn sha256_hex(bytes: &[u8]) -> String {
    use sha2::Digest;
    sha2::Sha256::digest(bytes)
        .iter()
        .map(|byte| format!("{byte:02x}"))
        .collect()
}

fn write_tape(root: &Path, tape: &PmSymbolTape) {
    let symbol = tape.rule.symbol.as_str();
    for (dataset, series) in [
        ("spot-kline", &tape.spot),
        ("um-kline", &tape.perp),
        ("mark-price-kline", &tape.mark),
    ] {
        for day in series.chunks(1_440) {
            write_klines(root, dataset, symbol, day);
        }
    }
    for day in tape.funding.chunks(3) {
        write_funding(root, symbol, day);
    }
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
