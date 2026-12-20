mod common;

use common::{bar, base_config, d, inst, px, qt, run_script, sym, working_order};
use parangsae_backtestkit::orders::bracket_first_hit;
use parangsae_backtestkit::{
    match_order_on_bar, transition_status, BacktestError, BarOhlcPath, MarketDataStore,
    MatchOutcome, OrderCommand, OrderId, OrderStatus, OrderType, TimeInForce,
};
use parangsae_core::Side;

#[test]
fn bt029_market_order_fills_at_open() {
    let b = bar("SPY", "2024-01-02", 0, [100, 110, 95, 108, 1000]);
    let o = working_order(
        1,
        "SPY",
        Side::Buy,
        OrderType::Market,
        TimeInForce::Day,
        qt(5),
    );
    assert_eq!(
        match_order_on_bar(&o, &b, None).expect("ok"),
        MatchOutcome::Fill {
            qty: qt(5),
            raw_price: px(100),
            is_maker: false,
        }
    );
}

#[test]
fn bt030_moo_fills_at_open_moc_fills_at_close() {
    let b = bar("SPY", "2024-01-02", 0, [100, 110, 95, 108, 1000]);
    let moo = working_order(
        1,
        "SPY",
        Side::Buy,
        OrderType::MarketOnOpen,
        TimeInForce::Day,
        qt(5),
    );
    let moc = working_order(
        2,
        "SPY",
        Side::Sell,
        OrderType::MarketOnClose,
        TimeInForce::Day,
        qt(5),
    );
    assert_eq!(
        match_order_on_bar(&moo, &b, None).expect("ok"),
        MatchOutcome::Fill {
            qty: qt(5),
            raw_price: px(100),
            is_maker: false,
        }
    );
    assert_eq!(
        match_order_on_bar(&moc, &b, None).expect("ok"),
        MatchOutcome::Fill {
            qty: qt(5),
            raw_price: px(108),
            is_maker: false,
        }
    );
}

#[test]
fn bt031_buy_limit_fills_at_limit_when_low_touches() {
    let b = bar("SPY", "2024-01-02", 0, [105, 108, 99, 104, 1000]);
    let o = working_order(
        1,
        "SPY",
        Side::Buy,
        OrderType::Limit(px(100)),
        TimeInForce::Gtc,
        qt(5),
    );
    assert_eq!(
        match_order_on_bar(&o, &b, None).expect("ok"),
        MatchOutcome::Fill {
            qty: qt(5),
            raw_price: px(100),
            is_maker: true,
        }
    );
}

#[test]
fn bt032_buy_limit_favorable_gap_improvement_at_open() {
    let b = bar("SPY", "2024-01-02", 0, [92, 99, 90, 95, 1000]);
    let o = working_order(
        1,
        "SPY",
        Side::Buy,
        OrderType::Limit(px(100)),
        TimeInForce::Gtc,
        qt(5),
    );
    assert_eq!(
        match_order_on_bar(&o, &b, None).expect("ok"),
        MatchOutcome::Fill {
            qty: qt(5),
            raw_price: px(92),
            is_maker: true,
        }
    );
}

#[test]
fn bt033_sell_limit_favorable_gap_improvement_at_open() {
    let b = bar("SPY", "2024-01-02", 0, [112, 115, 108, 110, 1000]);
    let o = working_order(
        1,
        "SPY",
        Side::Sell,
        OrderType::Limit(px(105)),
        TimeInForce::Gtc,
        qt(5),
    );
    assert_eq!(
        match_order_on_bar(&o, &b, None).expect("ok"),
        MatchOutcome::Fill {
            qty: qt(5),
            raw_price: px(112),
            is_maker: true,
        }
    );
}

#[test]
fn bt034_limit_miss_gtc_rests_day_expires() {
    let b = bar("SPY", "2024-01-02", 0, [105, 110, 103, 108, 1000]);
    let gtc = working_order(
        1,
        "SPY",
        Side::Buy,
        OrderType::Limit(px(100)),
        TimeInForce::Gtc,
        qt(5),
    );
    let day = working_order(
        2,
        "SPY",
        Side::Buy,
        OrderType::Limit(px(100)),
        TimeInForce::Day,
        qt(5),
    );
    assert_eq!(
        match_order_on_bar(&gtc, &b, None).expect("ok"),
        MatchOutcome::NoFill {
            stop_triggered: false
        }
    );
    assert_eq!(
        match_order_on_bar(&day, &b, None).expect("ok"),
        MatchOutcome::Expired
    );
}

#[test]
fn bt035_stop_buy_triggers_at_stop_or_adverse_gap_open() {
    let normal = bar("SPY", "2024-01-02", 0, [100, 110, 99, 108, 1000]);
    let gap = bar("SPY", "2024-01-02", 0, [115, 118, 112, 116, 1000]);
    let o = working_order(
        1,
        "SPY",
        Side::Buy,
        OrderType::Stop(px(105)),
        TimeInForce::Gtc,
        qt(5),
    );
    assert_eq!(
        match_order_on_bar(&o, &normal, None).expect("ok"),
        MatchOutcome::Fill {
            qty: qt(5),
            raw_price: px(105),
            is_maker: false,
        }
    );
    assert_eq!(
        match_order_on_bar(&o, &gap, None).expect("ok"),
        MatchOutcome::Fill {
            qty: qt(5),
            raw_price: px(115),
            is_maker: false,
        }
    );
}

#[test]
fn bt036_stop_sell_adverse_gap_down_fills_at_open() {
    let gap_down = bar("SPY", "2024-01-02", 0, [82, 88, 80, 85, 1000]);
    let o = working_order(
        1,
        "SPY",
        Side::Sell,
        OrderType::Stop(px(95)),
        TimeInForce::Gtc,
        qt(5),
    );
    assert_eq!(
        match_order_on_bar(&o, &gap_down, None).expect("ok"),
        MatchOutcome::Fill {
            qty: qt(5),
            raw_price: px(82),
            is_maker: false,
        }
    );
}

#[test]
fn bt037_stop_limit_gap_past_limit_does_not_fill() {
    let gap_down = bar("SPY", "2024-01-02", 0, [82, 88, 80, 85, 1000]);
    let o = working_order(
        1,
        "SPY",
        Side::Sell,
        OrderType::StopLimit {
            stop: px(95),
            limit: px(90),
        },
        TimeInForce::Gtc,
        qt(5),
    );
    assert_eq!(
        match_order_on_bar(&o, &gap_down, None).expect("ok"),
        MatchOutcome::NoFill {
            stop_triggered: true
        }
    );
}

#[test]
fn bt038_stop_limit_fills_on_later_rebound_once_triggered() {
    let rebound = bar("SPY", "2024-01-03", 1, [86, 92, 85, 91, 1000]);
    let mut o = working_order(
        1,
        "SPY",
        Side::Sell,
        OrderType::StopLimit {
            stop: px(95),
            limit: px(90),
        },
        TimeInForce::Gtc,
        qt(5),
    );
    o.stop_triggered = true;
    assert_eq!(
        match_order_on_bar(&o, &rebound, None).expect("ok"),
        MatchOutcome::Fill {
            qty: qt(5),
            raw_price: px(90),
            is_maker: false,
        }
    );
}

#[test]
fn bt039_adaptive_ohlc_path_bull_vs_bear() {
    let bull = bar("SPY", "2024-01-02", 0, [100, 110, 90, 106, 1000]);
    let bear = bar("SPY", "2024-01-03", 1, [100, 110, 90, 94, 1000]);
    assert_eq!(BarOhlcPath::from_bar(&bull), BarOhlcPath::OpenLowHighClose);
    assert_eq!(BarOhlcPath::from_bar(&bear), BarOhlcPath::OpenHighLowClose);
    assert_eq!(
        bracket_first_hit(Side::Buy, px(95), px(108), &bull),
        Some(OrderType::Stop(px(95)))
    );
    assert_eq!(
        bracket_first_hit(Side::Buy, px(95), px(108), &bear),
        Some(OrderType::Limit(px(108)))
    );
}

#[test]
fn bt040_partial_fill_capped_by_bar_volume_participation() {
    let b = bar("SPY", "2024-01-02", 0, [100, 102, 99, 101, 100]);
    let o = working_order(
        1,
        "SPY",
        Side::Buy,
        OrderType::Market,
        TimeInForce::Gtc,
        qt(25),
    );
    // 10% participation on vol 100 -> 10 shares filled
    assert_eq!(
        match_order_on_bar(&o, &b, Some(1_000)).expect("ok"),
        MatchOutcome::Fill {
            qty: qt(10),
            raw_price: px(100),
            is_maker: false,
        }
    );
}

#[test]
fn bt041_fok_expires_when_bar_volume_insufficient() {
    let b = bar("SPY", "2024-01-02", 0, [100, 102, 99, 101, 100]);
    let o = working_order(
        1,
        "SPY",
        Side::Buy,
        OrderType::Market,
        TimeInForce::Fok,
        qt(25),
    );
    assert_eq!(
        match_order_on_bar(&o, &b, Some(1_000)).expect("ok"),
        MatchOutcome::Expired
    );
}

#[test]
fn bt042_ioc_expires_unfilled_residual() {
    let bars = vec![
        bar("SPY", "2024-01-02", 0, [100, 102, 99, 101, 100]),
        bar("SPY", "2024-01-03", 1, [100, 102, 99, 101, 100]),
    ];
    let store = MarketDataStore::build(vec![inst("SPY", "2020-01-01")], bars, false, false, true)
        .expect("store");
    let mut cfg = base_config(10_000);
    cfg.max_bar_volume_participation_bps = Some(1_000);
    let res = run_script(
        &cfg,
        &store,
        vec![(
            0,
            vec![OrderCommand::Submit {
                id: OrderId(1),
                symbol: sym("SPY"),
                side: Side::Buy,
                order_type: OrderType::Market,
                tif: TimeInForce::Ioc,
                qty: qt(25),
            }],
        )],
    );
    assert_eq!(res.fills.len(), 1);
    assert_eq!(res.fills[0].qty, qt(10));
    assert_eq!(res.order_history[0].status, OrderStatus::Expired);
}

#[test]
fn bt043_gtd_expires_after_date() {
    let b = bar("SPY", "2024-01-05", 3, [100, 102, 99, 101, 1000]);
    let o = working_order(
        1,
        "SPY",
        Side::Buy,
        OrderType::Limit(px(90)),
        TimeInForce::Gtd(d("2024-01-04")),
        qt(5),
    );
    assert_eq!(
        match_order_on_bar(&o, &b, None).expect("ok"),
        MatchOutcome::Expired
    );
}

#[test]
fn bt044_halted_bar_defers_fill() {
    let mut b = bar("SPY", "2024-01-02", 0, [100, 102, 99, 101, 1000]);
    b.is_halted = true;
    let o = working_order(
        1,
        "SPY",
        Side::Buy,
        OrderType::Market,
        TimeInForce::Gtc,
        qt(5),
    );
    assert_eq!(
        match_order_on_bar(&o, &b, None).expect("ok"),
        MatchOutcome::NoFill {
            stop_triggered: false
        }
    );
}

#[test]
fn bt045_zero_volume_bar_defers_fill() {
    let b = bar("SPY", "2024-01-02", 0, [100, 100, 100, 100, 0]);
    let o = working_order(
        1,
        "SPY",
        Side::Buy,
        OrderType::Market,
        TimeInForce::Gtc,
        qt(5),
    );
    assert_eq!(
        match_order_on_bar(&o, &b, None).expect("ok"),
        MatchOutcome::NoFill {
            stop_triggered: false
        }
    );
}

#[test]
fn bt046_fsm_valid_and_invalid_transitions() {
    assert_eq!(
        transition_status(OrderStatus::PendingNew, OrderStatus::Accepted),
        Ok(OrderStatus::Accepted)
    );
    assert_eq!(
        transition_status(OrderStatus::Accepted, OrderStatus::Filled),
        Ok(OrderStatus::Filled)
    );
    assert_eq!(
        transition_status(OrderStatus::Filled, OrderStatus::Canceled),
        Err(BacktestError::InvalidTransition {
            from: OrderStatus::Filled,
            to: OrderStatus::Canceled,
        })
    );
    assert_eq!(
        transition_status(OrderStatus::Rejected, OrderStatus::Accepted),
        Err(BacktestError::InvalidTransition {
            from: OrderStatus::Rejected,
            to: OrderStatus::Accepted,
        })
    );
}

#[test]
fn bt047_amend_working_limit_price_and_qty() {
    let bars = vec![
        bar("SPY", "2024-01-02", 0, [100, 102, 99, 100, 1000]),
        bar("SPY", "2024-01-03", 1, [100, 102, 98, 100, 1000]),
        bar("SPY", "2024-01-04", 2, [100, 102, 96, 100, 1000]),
    ];
    let store = MarketDataStore::build(vec![inst("SPY", "2020-01-01")], bars, false, false, true)
        .expect("store");
    let cfg = base_config(10_000);
    let res = run_script(
        &cfg,
        &store,
        vec![
            (
                0,
                vec![OrderCommand::Submit {
                    id: OrderId(1),
                    symbol: sym("SPY"),
                    side: Side::Buy,
                    order_type: OrderType::Limit(px(90)),
                    tif: TimeInForce::Gtc,
                    qty: qt(5),
                }],
            ),
            (
                1,
                vec![OrderCommand::Amend {
                    id: OrderId(1),
                    new_price: Some(px(97)),
                    new_qty: Some(qt(8)),
                }],
            ),
        ],
    );
    assert_eq!(res.fills.len(), 1);
    assert_eq!(res.fills[0].bar_idx, 2);
    assert_eq!(res.fills[0].fill_price, px(97));
    assert_eq!(res.fills[0].qty, qt(8));
}

#[test]
fn bt048_zero_qty_order_rejected() {
    let bars = vec![bar("SPY", "2024-01-02", 0, [100, 102, 99, 100, 1000])];
    let store = MarketDataStore::build(vec![inst("SPY", "2020-01-01")], bars, false, false, true)
        .expect("store");
    let cfg = base_config(10_000);
    let res = run_script(
        &cfg,
        &store,
        vec![(
            0,
            vec![OrderCommand::Submit {
                id: OrderId(1),
                symbol: sym("SPY"),
                side: Side::Buy,
                order_type: OrderType::Market,
                tif: TimeInForce::Day,
                qty: qt(0),
            }],
        )],
    );
    assert_eq!(res.order_history[0].status, OrderStatus::Rejected);
    assert_eq!(res.order_history[0].reject_reason, Some("zero_qty"));
}

#[test]
fn bt049_self_trade_opposite_resting_order_rejected() {
    let bars = vec![
        bar("SPY", "2024-01-02", 0, [100, 102, 99, 100, 1000]),
        bar("SPY", "2024-01-03", 1, [100, 102, 99, 100, 1000]),
    ];
    let store = MarketDataStore::build(vec![inst("SPY", "2020-01-01")], bars, false, false, true)
        .expect("store");
    let cfg = base_config(10_000);
    let res = run_script(
        &cfg,
        &store,
        vec![(
            0,
            vec![
                OrderCommand::Submit {
                    id: OrderId(1),
                    symbol: sym("SPY"),
                    side: Side::Buy,
                    order_type: OrderType::Limit(px(90)),
                    tif: TimeInForce::Gtc,
                    qty: qt(5),
                },
                OrderCommand::Submit {
                    id: OrderId(2),
                    symbol: sym("SPY"),
                    side: Side::Sell,
                    order_type: OrderType::Limit(px(110)),
                    tif: TimeInForce::Gtc,
                    qty: qt(5),
                },
            ],
        )],
    );
    let rej = res
        .order_history
        .iter()
        .find(|o| o.id == OrderId(2))
        .expect("ord2");
    assert_eq!(rej.status, OrderStatus::Rejected);
    assert_eq!(rej.reject_reason, Some("self_trade"));
}

#[test]
fn bt050_multi_bar_partial_fill_completes_gtc_order() {
    let bars = vec![
        bar("SPY", "2024-01-02", 0, [100, 101, 99, 100, 100]),
        bar("SPY", "2024-01-03", 1, [100, 101, 99, 100, 100]),
        bar("SPY", "2024-01-04", 2, [100, 101, 99, 100, 100]),
        bar("SPY", "2024-01-05", 3, [100, 101, 99, 100, 100]),
    ];
    let store = MarketDataStore::build(vec![inst("SPY", "2020-01-01")], bars, false, false, true)
        .expect("store");
    let mut cfg = base_config(10_000);
    cfg.max_bar_volume_participation_bps = Some(1_000); // 10 shares/bar
    let res = run_script(
        &cfg,
        &store,
        vec![(
            0,
            vec![OrderCommand::Submit {
                id: OrderId(1),
                symbol: sym("SPY"),
                side: Side::Buy,
                order_type: OrderType::Market,
                tif: TimeInForce::Gtc,
                qty: qt(25),
            }],
        )],
    );
    assert_eq!(res.fills.len(), 3);
    assert_eq!(res.fills[0].qty, qt(10));
    assert_eq!(res.fills[1].qty, qt(10));
    assert_eq!(res.fills[2].qty, qt(5));
    assert_eq!(res.order_history[0].status, OrderStatus::Filled);
}
