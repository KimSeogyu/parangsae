//! Behavior of the multi-symbol Portfolio Margin universe and its order grids.

use parangsae_core::pm_universe::{
    quantize_hedge_qty, quantize_maker_price, quantize_qty_floor, validate_notional,
    PmAllocationPolicy, PmRuleProvenance, PmSymbolRule, PmUniverse, PmUniverseError,
    PM_DEFAULT_MAX_WEIGHT_BPS, PM_DEFAULT_USDT_BUFFER_BPS,
};
use parangsae_core::{Price, Qty, Side, Symbol, UtcMicros};
use proptest::prelude::*;

const UNIT: i64 = 100_000_000;

fn px(ticks: i64) -> Price {
    Price::from_ticks(ticks).unwrap()
}

fn qty(ticks: i64) -> Qty {
    Qty::from_ticks(ticks).unwrap()
}

fn sym(name: &str) -> Symbol {
    Symbol::new(name).unwrap()
}

fn whitelist() -> PmUniverse {
    PmUniverse::default_large_cap_whitelist().unwrap()
}

fn rule(name: &str) -> PmSymbolRule {
    whitelist().rule(&sym(name)).unwrap().clone()
}

#[test]
fn default_whitelist_lists_five_assumed_symbols_in_name_order() {
    let universe = whitelist();
    let names: Vec<&str> = universe.symbols().map(Symbol::as_str).collect();
    assert_eq!(
        names,
        ["BNBUSDT", "BTCUSDT", "ETHUSDT", "SOLUSDT", "XRPUSDT"]
    );
    assert!(universe.contains(&sym("BTCUSDT")));
    assert!(!universe.contains(&sym("DOGEUSDT")));
    assert!(universe.rule(&sym("DOGEUSDT")).is_none());
    for symbol in universe.symbols() {
        let rule = universe.rule(symbol).unwrap();
        assert_eq!(rule.provenance, PmRuleProvenance::AssumedDefault);
        assert!((8_500..=9_500).contains(&rule.collateral_ratio_bps));
        assert!((40..=100).contains(&rule.maint_margin_bps));
    }
    assert_eq!(rule("BTCUSDT").collateral_ratio_bps, 9_500);
    assert_eq!(rule("ETHUSDT").collateral_ratio_bps, 9_500);
}

#[test]
fn verified_snapshot_rule_is_admitted() {
    let mut verified = rule("BTCUSDT");
    verified.provenance = PmRuleProvenance::VerifiedExchangeSnapshot {
        captured_at: UtcMicros::from_micros(1_765_843_200_000_000),
        source: "papi exchangeInfo",
    };
    let universe = PmUniverse::new([verified.clone()]).unwrap();
    assert_eq!(universe.rule(&sym("BTCUSDT")), Some(&verified));
}

#[test]
fn duplicate_symbol_is_rejected() {
    let btc = rule("BTCUSDT");
    assert_eq!(
        PmUniverse::new([btc.clone(), rule("ETHUSDT"), btc]),
        Err(PmUniverseError::DuplicateSymbol(sym("BTCUSDT")))
    );
}

#[test]
fn collateral_ratio_outside_one_to_ten_thousand_bps_is_rejected() {
    for bps in [0, 10_001] {
        let mut bad = rule("SOLUSDT");
        bad.collateral_ratio_bps = bps;
        assert_eq!(
            PmUniverse::new([bad]),
            Err(PmUniverseError::InvalidCollateralRatio {
                symbol: sym("SOLUSDT"),
                bps
            })
        );
    }
    let mut full = rule("SOLUSDT");
    full.collateral_ratio_bps = 10_000;
    assert!(PmUniverse::new([full]).is_ok());
}

#[test]
fn maintenance_margin_outside_one_to_below_ten_thousand_bps_is_rejected() {
    for bps in [0, 10_000] {
        let mut bad = rule("XRPUSDT");
        bad.maint_margin_bps = bps;
        assert_eq!(
            PmUniverse::new([bad]),
            Err(PmUniverseError::InvalidMaintMargin {
                symbol: sym("XRPUSDT"),
                bps
            })
        );
    }
}

#[test]
fn zero_increment_or_min_notional_is_rejected() {
    let mut zero_step = rule("ETHUSDT");
    zero_step.perp_step_size = qty(0);
    assert_eq!(
        PmUniverse::new([zero_step]),
        Err(PmUniverseError::InvalidIncrement {
            symbol: sym("ETHUSDT")
        })
    );
    let mut zero_min = rule("ETHUSDT");
    zero_min.spot_min_notional_ticks = 0;
    assert_eq!(
        PmUniverse::new([zero_min]),
        Err(PmUniverseError::InvalidMinNotional {
            symbol: sym("ETHUSDT")
        })
    );
}

#[test]
fn common_grid_that_overflows_i64_is_rejected() {
    let mut bad = rule("BNBUSDT");
    bad.spot_step_size = qty(4_000_000_007);
    bad.perp_step_size = qty(4_000_000_009);
    assert_eq!(PmUniverse::new([bad]), Err(PmUniverseError::Overflow));
}

#[test]
fn maker_buy_floors_and_maker_sell_ceils_to_the_tick() {
    let tick = px(10_000_000); // 0.10
    let off_grid = px(10_012_345_678_901); // 100123.45678901
    assert_eq!(
        quantize_maker_price(off_grid, tick, Side::Buy),
        Ok(px(10_012_340_000_000))
    );
    assert_eq!(
        quantize_maker_price(off_grid, tick, Side::Sell),
        Ok(px(10_012_350_000_000))
    );
    let on_grid = px(10_012_340_000_000);
    assert_eq!(quantize_maker_price(on_grid, tick, Side::Buy), Ok(on_grid));
    assert_eq!(quantize_maker_price(on_grid, tick, Side::Sell), Ok(on_grid));
}

#[test]
fn maker_price_refuses_zero_tick_zero_result_and_overflow() {
    let tick = px(1_000_000);
    assert_eq!(
        quantize_maker_price(px(999_999), tick, Side::Buy),
        Err(PmUniverseError::RoundsToZero)
    );
    assert_eq!(
        quantize_maker_price(px(UNIT), px(0), Side::Sell),
        Err(PmUniverseError::ZeroIncrement)
    );
    assert_eq!(
        quantize_maker_price(px(i64::MAX), tick, Side::Sell),
        Err(PmUniverseError::Overflow)
    );
}

#[test]
fn qty_floor_truncates_to_step_and_rejects_zero_step() {
    assert_eq!(
        quantize_qty_floor(qty(1_234_567), qty(100_000)),
        Ok(qty(1_200_000))
    );
    assert_eq!(quantize_qty_floor(qty(99_999), qty(100_000)), Ok(qty(0)));
    assert_eq!(
        quantize_qty_floor(qty(UNIT), qty(0)),
        Err(PmUniverseError::ZeroIncrement)
    );
}

#[test]
fn hedge_qty_lands_on_the_coarser_of_spot_and_perp_steps() {
    // SOL: spot step 0.001, perp step 1. 2.789 SOL at 150 USDT -> 2 SOL.
    assert_eq!(
        quantize_hedge_qty(qty(278_900_000), px(150 * UNIT), &rule("SOLUSDT")),
        Ok(qty(2 * UNIT))
    );
    // BTC: spot step 0.00001, perp step 0.001. 0.01579 BTC -> 0.015 BTC.
    assert_eq!(
        quantize_hedge_qty(qty(1_579_000), px(100_000 * UNIT), &rule("BTCUSDT")),
        Ok(qty(1_500_000))
    );
}

#[test]
fn hedge_qty_uses_the_least_common_multiple_of_non_nested_steps() {
    let mut odd = rule("BNBUSDT");
    odd.spot_step_size = qty(400_000); // 0.004
    odd.perp_step_size = qty(600_000); // 0.006
    assert_eq!(odd.common_step(), Ok(qty(1_200_000)));
    assert_eq!(
        quantize_hedge_qty(qty(5_000_000), px(600 * UNIT), &odd),
        Ok(qty(4_800_000))
    );
}

#[test]
fn hedge_qty_below_either_leg_minimum_is_refused() {
    let btc = rule("BTCUSDT");
    // 0.001 BTC at 50000 is 50 USDT: above the 5 USDT spot minimum, below the
    // 100 USDT perp minimum.
    assert_eq!(
        quantize_hedge_qty(qty(100_000), px(50_000 * UNIT), &btc),
        Err(PmUniverseError::BelowMinNotional {
            notional_ticks: 50 * UNIT,
            min_notional_ticks: 100 * UNIT,
        })
    );
    // 0.0009 BTC floors to zero on the 0.001 grid.
    assert_eq!(
        quantize_hedge_qty(qty(90_000), px(100_000 * UNIT), &btc),
        Err(PmUniverseError::BelowMinNotional {
            notional_ticks: 0,
            min_notional_ticks: 100 * UNIT,
        })
    );
}

#[test]
fn notional_is_exact_and_overflow_is_an_error() {
    assert_eq!(
        validate_notional(qty(UNIT / 2), px(10 * UNIT), 5 * UNIT),
        Ok(5 * UNIT)
    );
    assert_eq!(
        validate_notional(qty(UNIT / 2), px(10 * UNIT - 1), 5 * UNIT),
        Err(PmUniverseError::BelowMinNotional {
            notional_ticks: 5 * UNIT - 1,
            min_notional_ticks: 5 * UNIT,
        })
    );
    assert_eq!(
        validate_notional(qty(i64::MAX), px(i64::MAX), 0),
        Err(PmUniverseError::Overflow)
    );
}

#[test]
fn allocation_policy_default_is_forty_percent_cap_and_fifteen_percent_buffer() {
    let policy = PmAllocationPolicy::conservative_default();
    assert_eq!(policy.max_symbol_weight_bps(), PM_DEFAULT_MAX_WEIGHT_BPS);
    assert_eq!(policy.max_symbol_weight_bps(), 4_000);
    assert_eq!(policy.min_usdt_buffer_bps(), PM_DEFAULT_USDT_BUFFER_BPS);
    assert_eq!(policy.min_usdt_buffer_bps(), 1_500);
    assert_eq!(PmAllocationPolicy::new(4_000, 1_500, 5), Ok(policy));
}

#[test]
fn allocation_policy_rejects_out_of_range_limits() {
    assert_eq!(
        PmAllocationPolicy::new(4_000, 0, 5),
        Err(PmUniverseError::UsdtBufferOutOfRange(0))
    );
    assert_eq!(
        PmAllocationPolicy::new(5_001, 1_500, 5),
        Err(PmUniverseError::MaxSymbolWeightOutOfRange(5_001))
    );
    assert_eq!(
        PmAllocationPolicy::new(999, 1_500, 5),
        Err(PmUniverseError::MaxSymbolWeightOutOfRange(999))
    );
    for count in [2, 6] {
        assert_eq!(
            PmAllocationPolicy::new(4_000, 1_500, count),
            Err(PmUniverseError::MaxActiveSymbolsOutOfRange(count))
        );
    }
    assert!(PmAllocationPolicy::new(5_000, 500, 3).is_ok());
    assert!(PmAllocationPolicy::new(1_000, 5_000, 5).is_ok());
}

proptest! {
    #[test]
    fn hedge_qty_is_the_largest_common_grid_size_at_or_below_input(
        spot_step in 1i64..=1_000_000,
        perp_step in 1i64..=1_000_000,
        input in 0i64..=1_000_000 * UNIT,
    ) {
        let mut rule = rule("BTCUSDT");
        rule.spot_step_size = qty(spot_step);
        rule.perp_step_size = qty(perp_step);
        rule.spot_min_notional_ticks = 1;
        rule.perp_min_notional_ticks = 1;
        let common = rule.common_step().unwrap().ticks();
        match quantize_hedge_qty(qty(input), px(UNIT), &rule) {
            Ok(out) => {
                let out = out.ticks();
                prop_assert_eq!(out % spot_step, 0);
                prop_assert_eq!(out % perp_step, 0);
                prop_assert!(out <= input);
                prop_assert!(input - out < common);
            }
            Err(err) => {
                prop_assert!(input < common, "unexpected {err:?} for {input}");
            }
        }
    }
}
