mod common;

use common::{bar, base_config, cash, inst, px, px_cents, qt, run_script, sym, ts_at, UNIT};
use parangsae_backtestkit::friction::{apply_slippage, compute_commission};
use parangsae_backtestkit::{
    CommissionModel, FrictionConfig, MarketDataStore, OrderCommand, OrderId, OrderType, QuoteTick,
    SlippageModel, TimeInForce,
};
use parangsae_core::Side;

#[test]
fn bt051_explicit_zero_friction_leaves_price_unchanged() {
    let (p, slip) = apply_slippage(
        SlippageModel::Zero,
        Side::Buy,
        px(100),
        qt(10),
        qt(1000),
        None,
    )
    .expect("ok");
    assert_eq!(p, px(100));
    assert_eq!(slip, cash(0));
    assert_eq!(
        compute_commission(CommissionModel::Zero, px(100), qt(10), false).expect("ok"),
        cash(0)
    );
}

#[test]
fn bt052_fixed_bps_slippage_adverse_on_buy_and_sell() {
    let (pb, sb) = apply_slippage(
        SlippageModel::FixedBps(10),
        Side::Buy,
        px(100),
        qt(10),
        qt(1000),
        None,
    )
    .expect("buy");
    let (ps, ss) = apply_slippage(
        SlippageModel::FixedBps(10),
        Side::Sell,
        px(100),
        qt(10),
        qt(1000),
        None,
    )
    .expect("sell");
    assert_eq!(pb, px_cents(100, 10));
    assert_eq!(sb, cash(1));
    assert_eq!(ps, px_cents(99, 90));
    assert_eq!(ss, cash(1));
}

#[test]
fn bt053_spread_crossing_buy_hits_ask_sell_hits_bid() {
    let q = QuoteTick {
        symbol: sym("SPY"),
        timestamps: ts_at(1000),
        bid: px_cents(99, 95),
        ask: px_cents(100, 5),
        bid_size: qt(100),
        ask_size: qt(100),
    };
    let (pb, _) = apply_slippage(
        SlippageModel::SpreadCrossing,
        Side::Buy,
        px(100),
        qt(10),
        qt(1000),
        Some(&q),
    )
    .expect("buy");
    let (ps, _) = apply_slippage(
        SlippageModel::SpreadCrossing,
        Side::Sell,
        px(100),
        qt(10),
        qt(1000),
        Some(&q),
    )
    .expect("sell");
    assert_eq!(pb, px_cents(100, 5));
    assert_eq!(ps, px_cents(99, 95));
}

#[test]
fn bt054_zipline_volume_share_quadratic_impact_scales_four_x_for_two_x_qty() {
    let model = SlippageModel::VolumeShareQuadratic {
        max_participation_bps: 2_500,
        impact_bps_at_full: 1_000, // 10% at 100% bar volume
    };
    // 10% volume -> impact = 1000 * 0.1^2 = 10 bps -> $0.10 on $100
    let (p1, _) = apply_slippage(model, Side::Buy, px(100), qt(100), qt(1000), None).expect("10%");
    // 20% volume -> impact = 1000 * 0.2^2 = 40 bps -> $0.40 on $100
    let (p2, _) = apply_slippage(model, Side::Buy, px(100), qt(200), qt(1000), None).expect("20%");
    assert_eq!(p1, px_cents(100, 10));
    assert_eq!(p2, px_cents(100, 40));
}

#[test]
fn bt055_bps_commission_maker_vs_taker() {
    let model = CommissionModel::Bps {
        maker_bps: 2,
        taker_bps: 5,
    };
    assert_eq!(
        compute_commission(model, px(100), qt(100), true).expect("m"),
        cash(2)
    );
    assert_eq!(
        compute_commission(model, px(100), qt(100), false).expect("t"),
        cash(5)
    );
}

#[test]
fn bt056_per_share_commission_respects_min_and_max_cap() {
    let model = CommissionModel::PerShare {
        per_share_ticks: UNIT / 200,        // $0.005/share
        min_fee_ticks: UNIT,                // $1.00 min
        max_fee_bps_of_notional: Some(100), // 1% max
    };
    // 10 shares @ $100 = $1000 notional; base $0.05 -> min $1.00
    assert_eq!(
        compute_commission(model, px(100), qt(10), false).expect("min"),
        cash(1)
    );
    // 1000 shares @ $100 = $100,000 notional; base $5.00
    assert_eq!(
        compute_commission(model, px(100), qt(1000), false).expect("mid"),
        cash(5)
    );
    // 10 shares @ $5 = $50 notional; min $1.00 capped at 1% = $0.50
    assert_eq!(
        compute_commission(model, px(5), qt(10), false).expect("cap"),
        parangsae_sim::Cash(UNIT / 2)
    );
}

#[test]
fn bt057_per_trade_flat_commission() {
    let model = CommissionModel::PerTrade {
        flat_ticks: 7 * UNIT,
    };
    assert_eq!(
        compute_commission(model, px(100), qt(1), false).expect("1"),
        cash(7)
    );
    assert_eq!(
        compute_commission(model, px(100), qt(100), false).expect("100"),
        cash(7)
    );
}

#[test]
fn bt058_adverse_rounding_never_rounds_fee_to_zero() {
    let model = CommissionModel::Bps {
        maker_bps: 1,
        taker_bps: 1,
    };
    let fee = compute_commission(
        model,
        parangsae_core::Price::from_ticks(1).expect("1 tick"),
        parangsae_core::Qty::from_ticks(UNIT).expect("1 unit"),
        false,
    )
    .expect("fee");
    assert_eq!(fee.0, 1);
}

#[test]
fn bt059_cost_monotonicity_higher_friction_lowers_final_equity() {
    let bars = vec![
        bar("SPY", "2024-01-02", 0, [100, 101, 99, 100, 1000]),
        bar("SPY", "2024-01-03", 1, [100, 105, 99, 104, 1000]),
        bar("SPY", "2024-01-04", 2, [104, 106, 103, 105, 1000]),
    ];
    let store = MarketDataStore::build(vec![inst("SPY", "2020-01-01")], bars, false, false, true)
        .expect("store");
    let cmds = vec![
        (
            0,
            vec![OrderCommand::Submit {
                id: OrderId(1),
                symbol: sym("SPY"),
                side: Side::Buy,
                order_type: OrderType::Market,
                tif: TimeInForce::Day,
                qty: qt(50),
            }],
        ),
        (
            1,
            vec![OrderCommand::Submit {
                id: OrderId(2),
                symbol: sym("SPY"),
                side: Side::Sell,
                order_type: OrderType::Market,
                tif: TimeInForce::Day,
                qty: qt(50),
            }],
        ),
    ];

    let mut cfg0 = base_config(10_000);
    cfg0.friction = FrictionConfig::fixed_bps(0, 0);
    let mut cfg10 = base_config(10_000);
    cfg10.friction = FrictionConfig::fixed_bps(5, 5);
    let mut cfg20 = base_config(10_000);
    cfg20.friction = FrictionConfig::fixed_bps(10, 10);

    let e0 = run_script(&cfg0, &store, cmds.clone())
        .equity_curve
        .last()
        .copied()
        .expect("e0");
    let e10 = run_script(&cfg10, &store, cmds.clone())
        .equity_curve
        .last()
        .copied()
        .expect("e10");
    let e20 = run_script(&cfg20, &store, cmds)
        .equity_curve
        .last()
        .copied()
        .expect("e20");
    assert!(e0 > e10 && e10 > e20);
}

#[test]
fn bt060_negative_per_trade_fee_rejected() {
    let err = compute_commission(
        CommissionModel::PerTrade { flat_ticks: -1 },
        px(100),
        qt(1),
        false,
    )
    .expect_err("neg fee");
    assert!(matches!(
        err,
        parangsae_backtestkit::BacktestError::InvalidConfig(_)
    ));
}

#[test]
fn bt061_zero_volume_volume_share_slippage_does_not_divide_by_zero() {
    let model = SlippageModel::VolumeShareQuadratic {
        max_participation_bps: 2_500,
        impact_bps_at_full: 500,
    };
    let (p, s) = apply_slippage(model, Side::Buy, px(100), qt(10), qt(0), None).expect("ok");
    assert_eq!(p, px(100));
    assert_eq!(s, cash(0));
}

#[test]
fn bt062_slippage_exceeding_price_on_sell_fails_closed() {
    let err = apply_slippage(
        SlippageModel::FixedBps(10_000),
        Side::Sell,
        px(100),
        qt(1),
        qt(1000),
        None,
    )
    .expect_err("zero price");
    assert!(matches!(
        err,
        parangsae_backtestkit::BacktestError::InvalidOrder(_)
    ));
}
