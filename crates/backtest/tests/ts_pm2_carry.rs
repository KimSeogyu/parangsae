//! Behavior tests for TS-PM2 tokenized-equity carry and the PM1 + PM2 idle-USDT sleeve.

use std::collections::BTreeMap;
use std::path::Path;
use std::sync::Arc;

use arrow_array::{ArrayRef, Int64Array, RecordBatch, StringArray, UInt32Array};
use arrow_schema::{Field, Schema};
use parangsae_backtest::pm_carry::{
    load_pm_symbol_tape, run_pm_carry, run_pm_carry_prepared, ExitReason, IdleUsdtSleeveAllocator,
    PmAction, PmBacktestReport, PmCarryStrategyConfig, PmCostModel, PmGateFailure, PmGatePolicy,
    PmGateVerdict, PmLeg, PmSimConfig, PmSimError, PmSymbolTape, PreparedPmTape,
    SleeveAllocationError, TS_PM2_HOLDOUT_START_US,
};
use parangsae_backtest::{FundingStamp, UtcDate};
use parangsae_core::pm_universe::{
    CarryPair, FundingExitPredicate, PerpSymbol, PmRuleProvenance, PmSymbolRule, SpotSymbol,
};
use parangsae_core::{Bar, Price, Qty, Ratio, Side, Symbol, UtcMicros, SCALE};
use parangsae_sim::Cash;
use parquet::arrow::ArrowWriter;

const MIN: i64 = 60_000_000;
const HOUR: i64 = 60 * MIN;
const DAY: i64 = 24 * HOUR;
const SEC: i64 = 1_000_000;
const USDT: i64 = 100_000_000;
/// 2026-08-01T00:00:00Z (inside TS-PM2 Dev window `[2026-08-01, 2026-11-01)`).
const DEV_T0: i64 = 1_785_542_400_000_000;

fn px(ticks: i64) -> Price {
    Price::from_ticks(ticks).unwrap()
}

fn equity_rule(spot: &str, perp: &str, dividend_withholding_bps: u32) -> PmSymbolRule {
    let pair = CarryPair::tokenized_equity(
        SpotSymbol::new(spot).unwrap(),
        PerpSymbol::new(perp).unwrap(),
        dividend_withholding_bps,
        100,
    )
    .unwrap();
    PmSymbolRule {
        pair,
        spot_tick_size: Price::from_ticks(1_000_000).unwrap(),
        spot_step_size: Qty::from_ticks(1_000_000).unwrap(),
        spot_min_notional_ticks: 5 * USDT,
        perp_tick_size: Price::from_ticks(1_000_000).unwrap(),
        perp_step_size: Qty::from_ticks(1_000_000).unwrap(),
        perp_min_notional_ticks: 5 * USDT,
        collateral_ratio_bps: 6_000,
        maint_margin_bps: 500,
        provenance: PmRuleProvenance::VerifiedExchangeSnapshot {
            captured_at: UtcMicros::from_micros(DEV_T0),
            source: "test-snapshot",
        },
    }
}

fn flat_bars(start: i64, days: i64, price_ticks: i64, wiggle: i64) -> Vec<Bar> {
    let count = usize::try_from(days * 1_440).unwrap();
    (0..count)
        .map(|index| {
            let open_time = start + MIN * i64::try_from(index).unwrap();
            Bar {
                open_time: UtcMicros::from_micros(open_time),
                close_time: UtcMicros::from_micros(open_time + MIN - 1_000),
                available: UtcMicros::from_micros(open_time + MIN),
                open: px(price_ticks),
                high: px(price_ticks + wiggle),
                low: px(price_ticks - wiggle),
                close: px(price_ticks),
                volume: Qty::from_ticks(1_000 * USDT).unwrap(),
                count: 1,
            }
        })
        .collect()
}

fn regular_8h_stamps(start: i64, days: i64, rate_at: impl Fn(i64) -> i64) -> Vec<FundingStamp> {
    let end = start + days * DAY;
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

fn write_klines(root: &Path, dataset: &str, symbol: &str, day: &[Bar]) {
    let date = UtcDate::from_micros(day[0].open_time);
    let dir = root
        .join("parquet")
        .join(dataset)
        .join(format!("symbol={symbol}"))
        .join(format!("date={date}"));
    std::fs::create_dir_all(&dir).unwrap();
    let n = day.len();
    let col = |f: fn(&Bar) -> i64| -> ArrayRef {
        Arc::new(Int64Array::from(day.iter().map(f).collect::<Vec<_>>()))
    };
    let columns: Vec<(&str, ArrayRef)> = vec![
        ("symbol", Arc::new(StringArray::from(vec![symbol; n]))),
        ("interval_us", Arc::new(Int64Array::from(vec![MIN; n]))),
        ("open_time_us", col(|b| b.open_time.micros())),
        ("close_time_us", col(|b| b.close_time.micros())),
        ("available_ts_us", col(|b| b.available.micros())),
        ("open_ticks", col(|b| b.open.ticks())),
        ("high_ticks", col(|b| b.high.ticks())),
        ("low_ticks", col(|b| b.low.ticks())),
        ("close_ticks", col(|b| b.close.ticks())),
        ("volume_ticks", col(|b| b.volume.ticks())),
        ("count", col(|b| b.count)),
        ("schema_version", Arc::new(UInt32Array::from(vec![2u32; n]))),
    ];
    write_parquet(&dir.join("part.parquet"), columns);
}

fn write_funding(root: &Path, symbol: &str, day: &[FundingStamp]) {
    let date = UtcDate::from_micros(day[0].funding_time);
    let dir = root
        .join("parquet/funding-rate")
        .join(format!("symbol={symbol}"))
        .join(format!("date={date}"));
    std::fs::create_dir_all(&dir).unwrap();
    let n = day.len();
    let col = |f: fn(&FundingStamp) -> i64| -> ArrayRef {
        Arc::new(Int64Array::from(day.iter().map(f).collect::<Vec<_>>()))
    };
    let columns: Vec<(&str, ArrayRef)> = vec![
        ("symbol", Arc::new(StringArray::from(vec![symbol; n]))),
        ("funding_time_us", col(|s| s.funding_time.micros())),
        ("interval_hours", col(|s| s.interval_hours)),
        ("rate_ticks", col(|s| s.rate.ticks())),
        ("available_ts_us", col(|s| s.available.micros())),
        ("event_ts_us", col(|s| s.funding_time.micros())),
        ("schema_version", Arc::new(UInt32Array::from(vec![3u32; n]))),
    ];
    write_parquet(&dir.join("part.parquet"), columns);
}

fn write_parquet(path: &Path, columns: Vec<(&str, ArrayRef)>) {
    let fields: Vec<Field> = columns
        .iter()
        .map(|(name, array)| Field::new(*name, array.data_type().clone(), false))
        .collect();
    let metadata = BTreeMap::from([("parangsae.scale".to_owned(), SCALE.to_string())]);
    let schema = Arc::new(Schema::new_with_metadata(fields, metadata));
    let arrays: Vec<ArrayRef> = columns.into_iter().map(|(_, array)| array).collect();
    let batch = RecordBatch::try_new(Arc::clone(&schema), arrays).unwrap();
    let file = std::fs::File::create(path).unwrap();
    let mut writer = ArrowWriter::try_new(file, schema, None).unwrap();
    writer.write(&batch).unwrap();
    writer.close().unwrap();
}

#[test]
fn strictly_negative_predicate_executes_zero_exits_across_24h_of_zero_funding() {
    let days = 9;
    let rule = equity_rule("NVDABUSDT", "NVDAUSDT", 3_000);
    let series = flat_bars(DEV_T0, days, 120 * USDT, 2 * rule.perp_tick_size.ticks());

    let zero_start = DEV_T0 + 6 * DAY;
    let zero_end = DEV_T0 + 7 * DAY;
    let funding = regular_8h_stamps(DEV_T0, days, |at| {
        if at >= zero_start && at < zero_end {
            0
        } else {
            50_000
        }
    });
    let tape = PmSymbolTape {
        rule,
        spot: series.clone(),
        perp: series.clone(),
        mark: series,
        funding,
        mark_absences: Vec::new(),
    };

    let ts_pm2_cfg = PmSimConfig {
        strategy: PmCarryStrategyConfig::ts_pm2(5_000, 3, 72),
        costs: PmCostModel::headline(),
        initial_usdt: Cash(20_000 * USDT),
        score_start: None,
        allow_holdout: false,
    };
    let out_strict = run_pm_carry(std::slice::from_ref(&tape), &ts_pm2_cfg).unwrap();
    assert_eq!(out_strict.n_entries, 1);
    assert_eq!(
        out_strict.n_exits, 0,
        "StrictlyNegative must not exit during a 24h 0.00% funding plateau"
    );

    let mut nonpositive_cfg = ts_pm2_cfg;
    nonpositive_cfg.strategy = ts_pm2_cfg
        .strategy
        .with_exit_predicate(FundingExitPredicate::NonPositive);
    let out_nonpos = run_pm_carry(std::slice::from_ref(&tape), &nonpositive_cfg).unwrap();
    assert_eq!(out_nonpos.n_entries, 2);
    assert_eq!(out_nonpos.n_exits, 1);

    let mut neg_tape = tape;
    neg_tape.funding = regular_8h_stamps(DEV_T0, days, |at| {
        if at >= zero_start {
            -10_000
        } else {
            50_000
        }
    });
    let out_neg = run_pm_carry(&[neg_tape], &ts_pm2_cfg).unwrap();
    assert_eq!(out_neg.n_entries, 1);
    assert_eq!(out_neg.n_exits, 1);
    assert!(out_neg.decisions.iter().any(|d| matches!(
        d.action,
        PmAction::Exit {
            reason: ExitReason::Funding,
            ..
        }
    )));
}

#[test]
fn nvda_pair_routes_spot_pricing_to_spot_symbol_and_perp_pricing_to_perp_symbol() {
    let tmp = tempfile::tempdir().unwrap();
    let days = 4;
    let rule = equity_rule("NVDABUSDT", "NVDAUSDT", 3_000);
    let wiggle = 2 * rule.perp_tick_size.ticks();

    let spot_price = 120 * USDT;
    let perp_price = 120 * USDT + 50_000_000;
    let poisoned_spot_price = 999 * USDT;

    let spot_bars = flat_bars(DEV_T0, days, spot_price, wiggle);
    let poisoned_bars = flat_bars(DEV_T0, days, poisoned_spot_price, wiggle);
    let perp_bars = flat_bars(DEV_T0, days, perp_price, wiggle);
    let funding = regular_8h_stamps(DEV_T0, days, |_| 50_000);

    for day in spot_bars.chunks(1_440) {
        write_klines(tmp.path(), "spot-kline", "NVDABUSDT", day);
    }
    // Planted decoy under spot-kline/symbol=NVDAUSDT: any silent perp-ticker fallback fails loudly.
    for day in poisoned_bars.chunks(1_440) {
        write_klines(tmp.path(), "spot-kline", "NVDAUSDT", day);
    }
    for day in perp_bars.chunks(1_440) {
        write_klines(tmp.path(), "um-kline", "NVDAUSDT", day);
        write_klines(tmp.path(), "mark-price-kline", "NVDAUSDT", day);
    }
    for day in funding.chunks(3) {
        write_funding(tmp.path(), "NVDAUSDT", day);
    }

    let from = UtcDate::from_micros(UtcMicros::from_micros(DEV_T0));
    let to = UtcDate::from_micros(UtcMicros::from_micros(DEV_T0 + (days - 1) * DAY));
    let loaded = load_pm_symbol_tape(
        tmp.path(),
        rule,
        from,
        to,
        UtcMicros::from_micros(TS_PM2_HOLDOUT_START_US),
        Vec::new(),
        Vec::new(),
    )
    .unwrap();
    assert_eq!(loaded.spot[0].close.ticks(), spot_price);
    assert_eq!(loaded.perp[0].close.ticks(), perp_price);
    assert_eq!(loaded.mark[0].close.ticks(), perp_price);

    let cfg = PmSimConfig {
        strategy: PmCarryStrategyConfig::ts_pm2(5_000, 3, 72),
        costs: PmCostModel::headline(),
        initial_usdt: Cash(20_000 * USDT),
        score_start: None,
        allow_holdout: false,
    };
    let out = run_pm_carry(&[loaded], &cfg).unwrap();
    assert_eq!(out.n_entries, 1);

    let spot_fill = out
        .fills
        .iter()
        .find(|f| f.leg == PmLeg::Spot)
        .expect("spot fill expected");
    let perp_fill = out
        .fills
        .iter()
        .find(|f| f.leg == PmLeg::Perp)
        .expect("perp fill expected");

    assert_eq!(spot_fill.symbol, Symbol::new("NVDABUSDT").unwrap());
    assert_eq!(perp_fill.symbol, Symbol::new("NVDAUSDT").unwrap());
    assert_eq!(spot_fill.side, Side::Buy);
    assert_eq!(perp_fill.side, Side::Sell);
    assert_eq!(spot_fill.price.ticks(), 120 * USDT + 2_400_000);
    assert_eq!(perp_fill.price.ticks(), perp_price);
    assert!(
        out.account.positions[&Symbol::new("NVDAUSDT").unwrap()]
            .funding_net
            .0
            > 0
    );
}

#[test]
fn special_dividend_withholding_asymmetry_settles_in_sim_and_respects_ts_pm2_holdout_fence() {
    let days = 6;
    let price_ticks = 100 * USDT;
    let base_rule = equity_rule("NVDABUSDT", "NVDAUSDT", 3_000);
    let zero_tax_rule = equity_rule("NVDABUSDT", "NVDAUSDT", 0);
    let series = flat_bars(
        DEV_T0,
        days,
        price_ticks,
        2 * base_rule.perp_tick_size.ticks(),
    );

    let mut funding = regular_8h_stamps(DEV_T0, days, |_| 50_000);
    let div_ts = DEV_T0 + 4 * DAY + SEC;
    funding.push(FundingStamp {
        funding_time: UtcMicros::from_micros(div_ts),
        available: UtcMicros::from_micros(div_ts + MIN),
        rate: Ratio::from_ticks(-1_000_000),
        interval_hours: 1,
    });
    funding.sort_by_key(|s| s.funding_time);

    let cfg = PmSimConfig {
        strategy: PmCarryStrategyConfig::ts_pm2(5_000, 1, 24),
        costs: PmCostModel::headline(),
        initial_usdt: Cash(20_000 * USDT),
        score_start: None,
        allow_holdout: false,
    };

    let tape_taxed = PmSymbolTape {
        rule: base_rule,
        spot: series.clone(),
        perp: series.clone(),
        mark: series.clone(),
        funding: funding.clone(),
        mark_absences: Vec::new(),
    };
    let tape_zero_tax = PmSymbolTape {
        rule: zero_tax_rule,
        spot: series.clone(),
        perp: series.clone(),
        mark: series,
        funding,
        mark_absences: Vec::new(),
    };

    let out_taxed = run_pm_carry(std::slice::from_ref(&tape_taxed), &cfg).unwrap();
    let prep_taxed = PreparedPmTape::new(std::slice::from_ref(&tape_taxed)).unwrap();
    let out_taxed_fast = run_pm_carry_prepared(&prep_taxed, &cfg).unwrap();
    assert_eq!(
        out_taxed_fast, out_taxed,
        "fast engine must match special dividend withholding bit-for-bit"
    );
    let out_zero_tax = run_pm_carry(&[tape_zero_tax], &cfg).unwrap();

    assert_eq!(out_taxed.n_entries, 1);
    assert_eq!(out_taxed.n_exits, 0);
    assert_eq!(
        out_taxed.account.cm_usdt_balance.0 + out_taxed.account.um_usdt_balance.0,
        out_taxed.account.usdt_balance.0
    );

    let nvda = Symbol::new("NVDAUSDT").unwrap();
    let pos = out_taxed.account.positions[&nvda];
    assert!(pos.perp_short_qty.ticks() > 0);
    let gross_div_ticks =
        i128::from(pos.perp_short_qty.ticks()) * i128::from(price_ticks) * 1_000_000
            / (SCALE * SCALE);
    let expected_drag = i64::try_from(gross_div_ticks * 3_000 / 10_000).unwrap();
    let observed_drag = out_zero_tax.account.positions[&nvda].funding_net.0
        - out_taxed.account.positions[&nvda].funding_net.0;
    assert_eq!(observed_drag, expected_drag);
    assert!(observed_drag > 0);
    assert_eq!(
        out_zero_tax.final_equity.0 - out_taxed.final_equity.0,
        expected_drag
    );

    let holdout_bars = flat_bars(TS_PM2_HOLDOUT_START_US, 1, price_ticks, 2_000_000);
    let holdout_tape = PmSymbolTape {
        rule: equity_rule("NVDABUSDT", "NVDAUSDT", 3_000),
        spot: holdout_bars.clone(),
        perp: holdout_bars.clone(),
        mark: holdout_bars,
        funding: Vec::new(),
        mark_absences: Vec::new(),
    };
    assert!(matches!(
        run_pm_carry(&[holdout_tape], &cfg),
        Err(PmSimError::HoldoutLocked { .. })
    ));
}

#[test]
fn idle_usdt_sleeve_allocator_deploys_pm2_only_from_unused_pm1_budget_and_rejects_overlap() {
    let pm1_pairs = vec![
        CarryPair::crypto(Symbol::new("BTCUSDT").unwrap()),
        CarryPair::crypto(Symbol::new("ETHUSDT").unwrap()),
        CarryPair::crypto(Symbol::new("SOLUSDT").unwrap()),
    ];
    let pm2_pairs = vec![
        CarryPair::tokenized_equity(
            SpotSymbol::new("NVDABUSDT").unwrap(),
            PerpSymbol::new("NVDAUSDT").unwrap(),
            3_000,
            100,
        )
        .unwrap(),
        CarryPair::tokenized_equity(
            SpotSymbol::new("GOOGLBUSDT").unwrap(),
            PerpSymbol::new("GOOGLUSDT").unwrap(),
            3_000,
            100,
        )
        .unwrap(),
        CarryPair::tokenized_equity(
            SpotSymbol::new("MUBUSDT").unwrap(),
            PerpSymbol::new("MUUSDT").unwrap(),
            3_000,
            100,
        )
        .unwrap(),
        CarryPair::tokenized_equity(
            SpotSymbol::new("TSLABUSDT").unwrap(),
            PerpSymbol::new("TSLAUSDT").unwrap(),
            3_000,
            100,
        )
        .unwrap(),
    ];

    let overlapping_pm2 = vec![CarryPair::tokenized_equity(
        SpotSymbol::new("BTCBUSDT").unwrap(),
        PerpSymbol::new("BTCUSDT").unwrap(),
        3_000,
        100,
    )
    .unwrap()];
    assert_eq!(
        IdleUsdtSleeveAllocator::ts_pm2_default(&pm1_pairs, &overlapping_pm2),
        Err(SleeveAllocationError::OverlappingSymbol(
            Symbol::new("BTCUSDT").unwrap()
        ))
    );

    assert_eq!(
        IdleUsdtSleeveAllocator::ts_pm2_default(
            &pm1_pairs,
            &[CarryPair::crypto(Symbol::new("XRPUSDT").unwrap())]
        ),
        Err(SleeveAllocationError::InvalidAssetClass(
            Symbol::new("XRPUSDT").unwrap()
        ))
    );

    let allocator = IdleUsdtSleeveAllocator::ts_pm2_default(&pm1_pairs, &pm2_pairs).unwrap();
    assert_eq!(allocator.pm2_max_pair_weight_bps(), 2_500);
    assert_eq!(allocator.min_usdt_buffer_bps(), 1_500);

    let equity = Cash(20_000 * USDT);
    let c_rt = Ratio::from_ticks(226_000);
    let nvda = PerpSymbol::new("NVDAUSDT").unwrap();
    let googl = PerpSymbol::new("GOOGLUSDT").unwrap();
    let mu = PerpSymbol::new("MUUSDT").unwrap();
    let tsla = PerpSymbol::new("TSLAUSDT").unwrap();
    let btc = PerpSymbol::new("BTCUSDT").unwrap();

    let full_pm1 = allocator
        .compute_handoff(
            equity,
            Cash(3_000 * USDT),
            Cash(17_000 * USDT),
            Cash(0),
            c_rt,
        )
        .unwrap();
    assert_eq!(full_pm1.usdt_buffer_reserve, Cash(3_000 * USDT));
    assert_eq!(full_pm1.deployable_capital, Cash(17_000 * USDT));
    assert_eq!(full_pm1.idle_usdt_budget, Cash(0));
    assert_eq!(
        allocator
            .allocate_pm2_entrants(&full_pm1, &[nvda.clone(), googl.clone()])
            .unwrap(),
        Vec::new()
    );

    let partial_pm1 = allocator
        .compute_handoff(
            equity,
            Cash(10_000 * USDT),
            Cash(10_000 * USDT),
            Cash(0),
            c_rt,
        )
        .unwrap();
    assert_eq!(partial_pm1.per_pair_cap, Cash(4_250 * USDT));
    assert!(partial_pm1.idle_usdt_budget.0 > 0);
    assert!(partial_pm1.idle_usdt_budget.0 <= 7_000 * USDT);

    let one_entrant = allocator
        .allocate_pm2_entrants(&partial_pm1, std::slice::from_ref(&nvda))
        .unwrap();
    assert_eq!(one_entrant, vec![(nvda.clone(), Cash(4_250 * USDT))]);

    let two_entrants = allocator
        .allocate_pm2_entrants(&partial_pm1, &[nvda.clone(), googl.clone()])
        .unwrap();
    assert_eq!(two_entrants.len(), 2);
    let total_two: i64 = two_entrants.iter().map(|(_, c)| c.0).sum();
    assert!(total_two <= partial_pm1.idle_usdt_budget.0);
    assert!(two_entrants.iter().all(|(_, c)| c.0 <= 4_250 * USDT));
    let cost_reserved = i128::from(total_two) * (SCALE + i128::from(c_rt.ticks())) / SCALE;
    assert!(i128::from(10_000 * USDT) - cost_reserved >= i128::from(3_000 * USDT));

    let flat_pm1 = allocator
        .compute_handoff(equity, equity, Cash(0), Cash(0), c_rt)
        .unwrap();
    let four_entrants = allocator
        .allocate_pm2_entrants(&flat_pm1, &[nvda.clone(), googl, mu, tsla])
        .unwrap();
    assert_eq!(four_entrants.len(), 4);
    let total_four: i64 = four_entrants.iter().map(|(_, c)| c.0).sum();
    assert!(total_four <= flat_pm1.idle_usdt_budget.0);
    assert!(four_entrants.iter().all(|(_, c)| c.0 <= 4_250 * USDT));

    assert_eq!(
        allocator.allocate_pm2_entrants(&flat_pm1, &[btc]),
        Err(SleeveAllocationError::UnauthorizedSleeveSymbol(
            Symbol::new("BTCUSDT").unwrap()
        ))
    );
    assert_eq!(
        allocator.allocate_pm2_entrants(&flat_pm1, &[nvda.clone(), nvda]),
        Err(SleeveAllocationError::DuplicateEntrant(
            Symbol::new("NVDAUSDT").unwrap()
        ))
    );
}

#[test]
fn ts_pm2_gate_policy_enforces_g1_excess_rf_without_altering_pm1_headline() {
    let report = PmBacktestReport {
        strategy: PmCarryStrategyConfig::ts_pm2(5_000, 3, 72),
        costs: None,
        initial_usdt: Cash(20_000 * USDT),
        final_equity: Cash(20_180 * USDT),
        net_return_bps: 90,
        annualized_return_bps: 357,
        daily_sharpe_ticks: Some(25_000_000),
        annual_sharpe_ticks: Some(477_000_000),
        max_drawdown_bps: 45,
        max_minute_drawdown_bps: 90,
        min_uni_mmr_bps: Some(525_000),
        total_funding_net: Cash(220 * USDT),
        total_fees_paid: Cash(40 * USDT),
        total_interest_paid: Cash(0),
        n_entries: 4,
        n_exits: 4,
        n_maker_timeouts: 0,
        n_days: 92,
        n_flat_days: 10,
        n_low_funding_days: 0,
        per_symbol_funding_net: BTreeMap::from([
            (Symbol::new("NVDAUSDT").unwrap(), Cash(80 * USDT)),
            (Symbol::new("GOOGLUSDT").unwrap(), Cash(70 * USDT)),
            (Symbol::new("MUUSDT").unwrap(), Cash(70 * USDT)),
        ]),
        per_symbol_fees_paid: BTreeMap::new(),
        low_funding_regime_return_bps: 0,
        trial_count_total: 10,
        psr_z_ticks: Some(400_000_000),
        dsr_prob_ticks: Some(99_000_000),
        dsr_threshold_ticks: Some(150_000_000),
    };

    assert_eq!(
        report.evaluate_gates(&PmGatePolicy::prereg_dev_headline()),
        PmGateVerdict::Pass
    );

    let verdict = report.evaluate_gates(&PmGatePolicy::ts_pm2_headline());
    assert_eq!(
        verdict,
        PmGateVerdict::Fail(vec![PmGateFailure::G1ExcessReturnBelowFloor {
            annualized_return_bps: 357,
            min_annualized_return_bps: 400,
        }])
    );
    assert_eq!(verdict.to_string(), "FAIL(G1_EXCESS_RF)");

    let mut clearing_rf = report;
    clearing_rf.annualized_return_bps = 453;
    assert_eq!(
        clearing_rf.evaluate_gates(&PmGatePolicy::ts_pm2_headline()),
        PmGateVerdict::Pass
    );
}
