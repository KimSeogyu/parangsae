mod common;

use common::{bar, base_config, cash, d, inst, px, qt, run_script, sym, working_order, UNIT};
use parangsae_backtestkit::{
    apply_corporate_action, CorporateAction, MarketDataStore, OrderCommand, OrderId, OrderStatus,
    OrderType, PortfolioLedger, SettlementRule, SignedQty, TimeInForce,
};
use parangsae_core::Side;
use parangsae_pit::SplitRatio;
use parangsae_sim::Cash;

#[test]
fn bt077_forward_split_2_for_1_preserves_equity() {
    let bars = vec![
        bar("AAPL", "2024-01-02", 0, [200, 202, 198, 200, 1000]),
        bar("AAPL", "2024-01-03", 1, [200, 202, 198, 200, 1000]),
        bar("AAPL", "2024-01-04", 2, [100, 102, 99, 100, 2000]),
    ];
    let store = MarketDataStore::build(vec![inst("AAPL", "2020-01-01")], bars, false, false, true)
        .expect("store");
    let mut cfg = base_config(10_000);
    cfg.corporate_actions = vec![CorporateAction::Split {
        symbol: sym("AAPL"),
        ex_date: d("2024-01-04"),
        ratio: SplitRatio::new(2, 1).expect("2:1"),
    }];
    let res = run_script(
        &cfg,
        &store,
        vec![(
            0,
            vec![OrderCommand::Submit {
                id: OrderId(1),
                symbol: sym("AAPL"),
                side: Side::Buy,
                order_type: OrderType::Market,
                tif: TimeInForce::Day,
                qty: qt(10),
            }],
        )],
    );
    assert_eq!(
        res.final_ledger.position_qty(&sym("AAPL")),
        SignedQty(20 * UNIT)
    );
    assert_eq!(res.equity_curve[1], cash(10_000));
    assert_eq!(res.equity_curve[2], cash(10_000));
}

#[test]
fn bt078_forward_split_4_for_1_scales_avg_cost() {
    let mut l = PortfolioLedger::new(
        cash(10_000),
        parangsae_backtestkit::LotAccounting::AverageCost,
        SettlementRule::T0,
        false,
    )
    .expect("ledger");
    l.apply_fill(&parangsae_backtestkit::FillRecord {
        order_id: OrderId(1),
        symbol: sym("NVDA"),
        date: d("2024-01-02"),
        bar_idx: 0,
        side: Side::Buy,
        qty: qt(5),
        raw_price: px(400),
        fill_price: px(400),
        slippage_cost: Cash(0),
        fee: Cash(0),
        is_maker: false,
    })
    .expect("buy");
    apply_corporate_action(
        &CorporateAction::Split {
            symbol: sym("NVDA"),
            ex_date: d("2024-01-05"),
            ratio: SplitRatio::new(4, 1).expect("4:1"),
        },
        &mut l,
        &mut [],
        Some(px(400)),
    )
    .expect("split");
    assert_eq!(l.position_qty(&sym("NVDA")), SignedQty(20 * UNIT));
    assert_eq!(l.positions[&sym("NVDA")].avg_cost_ticks, 100 * UNIT as i128);
}

#[test]
fn bt079_reverse_split_1_for_3_with_fractional_cash_in_lieu() {
    let mut l = PortfolioLedger::new(
        cash(10_000),
        parangsae_backtestkit::LotAccounting::AverageCost,
        SettlementRule::T0,
        false,
    )
    .expect("ledger");
    l.apply_fill(&parangsae_backtestkit::FillRecord {
        order_id: OrderId(1),
        symbol: sym("REV"),
        date: d("2024-01-02"),
        bar_idx: 0,
        side: Side::Buy,
        qty: qt(10),
        raw_price: px(10),
        fill_price: px(10),
        slippage_cost: Cash(0),
        fee: Cash(0),
        is_maker: false,
    })
    .expect("buy");
    // 10 shares @ $10, 1:3 reverse -> 3 shares @ $30 + 1/3 share cash-in-lieu ($10)
    let out = apply_corporate_action(
        &CorporateAction::Split {
            symbol: sym("REV"),
            ex_date: d("2024-01-05"),
            ratio: SplitRatio::new(1, 3).expect("1:3"),
        },
        &mut l,
        &mut [],
        Some(px(10)),
    )
    .expect("reverse split");
    assert_eq!(l.position_qty(&sym("REV")), SignedQty(3 * UNIT));
    assert_eq!(out.record.cash_delta, cash(10));
    assert_eq!(l.positions[&sym("REV")].avg_cost_ticks, 30 * UNIT as i128);
}

#[test]
fn bt080_reverse_split_1_for_10_exact_multiple_zero_cash_in_lieu() {
    let mut l = PortfolioLedger::new(
        cash(10_000),
        parangsae_backtestkit::LotAccounting::AverageCost,
        SettlementRule::T0,
        false,
    )
    .expect("ledger");
    l.apply_fill(&parangsae_backtestkit::FillRecord {
        order_id: OrderId(1),
        symbol: sym("REV"),
        date: d("2024-01-02"),
        bar_idx: 0,
        side: Side::Buy,
        qty: qt(30),
        raw_price: px(5),
        fill_price: px(5),
        slippage_cost: Cash(0),
        fee: Cash(0),
        is_maker: false,
    })
    .expect("buy");
    let out = apply_corporate_action(
        &CorporateAction::Split {
            symbol: sym("REV"),
            ex_date: d("2024-01-05"),
            ratio: SplitRatio::new(1, 10).expect("1:10"),
        },
        &mut l,
        &mut [],
        Some(px(5)),
    )
    .expect("split");
    assert_eq!(l.position_qty(&sym("REV")), SignedQty(3 * UNIT));
    assert_eq!(out.record.cash_delta, cash(0));
}

#[test]
fn bt081_resting_gtc_limit_order_adjusted_on_split() {
    let mut l = PortfolioLedger::new(
        cash(10_000),
        parangsae_backtestkit::LotAccounting::AverageCost,
        SettlementRule::T0,
        false,
    )
    .expect("ledger");
    let mut orders = vec![working_order(
        1,
        "AAPL",
        Side::Buy,
        OrderType::Limit(px(96)),
        TimeInForce::Gtc,
        qt(10),
    )];
    apply_corporate_action(
        &CorporateAction::Split {
            symbol: sym("AAPL"),
            ex_date: d("2024-01-05"),
            ratio: SplitRatio::new(2, 1).expect("2:1"),
        },
        &mut l,
        &mut orders,
        Some(px(100)),
    )
    .expect("split");
    assert_eq!(orders[0].qty, qt(20));
    assert_eq!(orders[0].order_type, OrderType::Limit(px(48)));
}

#[test]
fn bt082_split_adjusted_resting_limit_fills_correctly_post_split() {
    let bars = vec![
        bar("AAPL", "2024-01-02", 0, [100, 102, 99, 100, 1000]),
        bar("AAPL", "2024-01-03", 1, [100, 102, 99, 100, 1000]),
        bar("AAPL", "2024-01-04", 2, [50, 51, 48, 50, 2000]),
    ];
    let store = MarketDataStore::build(vec![inst("AAPL", "2020-01-01")], bars, false, false, true)
        .expect("store");
    let mut cfg = base_config(10_000);
    cfg.corporate_actions = vec![CorporateAction::Split {
        symbol: sym("AAPL"),
        ex_date: d("2024-01-04"),
        ratio: SplitRatio::new(2, 1).expect("2:1"),
    }];
    let res = run_script(
        &cfg,
        &store,
        vec![(
            0,
            vec![OrderCommand::Submit {
                id: OrderId(1),
                symbol: sym("AAPL"),
                side: Side::Buy,
                order_type: OrderType::Limit(px(96)),
                tif: TimeInForce::Gtc,
                qty: qt(10),
            }],
        )],
    );
    assert_eq!(res.fills.len(), 1);
    assert_eq!(res.fills[0].qty, qt(20));
    assert_eq!(res.fills[0].fill_price, px(48));
    assert_eq!(res.equity_curve[2], cash(10_040)); // 20 * (50 - 48)
}

#[test]
fn bt083_long_cash_dividend_accrues_on_ex_date_settles_on_pay_date() {
    let bars = vec![
        bar("SPY", "2024-01-02", 0, [100, 101, 99, 100, 1000]),
        bar("SPY", "2024-01-03", 1, [100, 101, 99, 100, 1000]),
        bar("SPY", "2024-01-04", 2, [98, 99, 97, 98, 1000]),
        bar("SPY", "2024-01-05", 3, [98, 99, 97, 98, 1000]),
    ];
    let store = MarketDataStore::build(vec![inst("SPY", "2020-01-01")], bars, false, false, true)
        .expect("store");
    let mut cfg = base_config(10_000);
    cfg.corporate_actions = vec![CorporateAction::CashDividend {
        symbol: sym("SPY"),
        ex_date: d("2024-01-04"),
        pay_date: d("2024-01-05"),
        amount_per_share_ticks: 2 * UNIT,
    }];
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
                qty: qt(10),
            }],
        )],
    );
    assert_eq!(res.equity_curve[2], cash(10_000)); // $2 drop offset by $2 receivable
    assert_eq!(res.final_ledger.settled_cash, cash(9_020)); // $20 dividend settled on pay_date
    assert_eq!(res.final_ledger.total_dividends, cash(20));
}

#[test]
fn bt084_short_cash_dividend_debits_cash() {
    let mut l = PortfolioLedger::new(
        cash(10_000),
        parangsae_backtestkit::LotAccounting::AverageCost,
        SettlementRule::T0,
        false,
    )
    .expect("ledger");
    l.apply_fill(&parangsae_backtestkit::FillRecord {
        order_id: OrderId(1),
        symbol: sym("SPY"),
        date: d("2024-01-02"),
        bar_idx: 0,
        side: Side::Sell,
        qty: qt(10),
        raw_price: px(100),
        fill_price: px(100),
        slippage_cost: Cash(0),
        fee: Cash(0),
        is_maker: false,
    })
    .expect("short");
    let out = apply_corporate_action(
        &CorporateAction::CashDividend {
            symbol: sym("SPY"),
            ex_date: d("2024-01-04"),
            pay_date: d("2024-01-04"),
            amount_per_share_ticks: 2 * UNIT,
        },
        &mut l,
        &mut [],
        None,
    )
    .expect("div");
    assert_eq!(out.record.cash_delta, cash(-20));
    assert_eq!(l.total_dividends, cash(-20));
}

#[test]
fn bt085_normal_delisting_liquidates_at_terminal_price_and_cancels_orders() {
    let bars = vec![
        bar("DEL", "2024-01-02", 0, [50, 52, 49, 50, 1000]),
        bar("DEL", "2024-01-03", 1, [50, 52, 49, 50, 1000]),
        bar("DEL", "2024-01-04", 2, [50, 52, 49, 50, 1000]),
    ];
    let store = MarketDataStore::build(vec![inst("DEL", "2020-01-01")], bars, false, false, true)
        .expect("store");
    let mut cfg = base_config(10_000);
    cfg.corporate_actions = vec![CorporateAction::Delisting {
        symbol: sym("DEL"),
        delist_date: d("2024-01-04"),
        terminal_price: px(40),
        is_bankruptcy: false,
    }];
    let res = run_script(
        &cfg,
        &store,
        vec![(
            0,
            vec![
                OrderCommand::Submit {
                    id: OrderId(1),
                    symbol: sym("DEL"),
                    side: Side::Buy,
                    order_type: OrderType::Market,
                    tif: TimeInForce::Day,
                    qty: qt(10),
                },
                OrderCommand::Submit {
                    id: OrderId(2),
                    symbol: sym("DEL"),
                    side: Side::Buy,
                    order_type: OrderType::Limit(px(30)),
                    tif: TimeInForce::Gtc,
                    qty: qt(5),
                },
            ],
        )],
    );
    assert_eq!(res.final_ledger.position_qty(&sym("DEL")), SignedQty::ZERO);
    assert_eq!(res.final_ledger.total_cash().expect("cash"), cash(9_900)); // 10*(40-50)
    let ord2 = res
        .order_history
        .iter()
        .find(|o| o.id == OrderId(2))
        .expect("ord2");
    assert_eq!(ord2.status, OrderStatus::Canceled);
}

#[test]
fn bt086_bankruptcy_delisting_wipes_position_to_zero() {
    let mut l = PortfolioLedger::new(
        cash(10_000),
        parangsae_backtestkit::LotAccounting::AverageCost,
        SettlementRule::T0,
        false,
    )
    .expect("ledger");
    l.apply_fill(&parangsae_backtestkit::FillRecord {
        order_id: OrderId(1),
        symbol: sym("BKQ"),
        date: d("2024-01-02"),
        bar_idx: 0,
        side: Side::Buy,
        qty: qt(10),
        raw_price: px(100),
        fill_price: px(100),
        slippage_cost: Cash(0),
        fee: Cash(0),
        is_maker: false,
    })
    .expect("buy");
    let out = apply_corporate_action(
        &CorporateAction::Delisting {
            symbol: sym("BKQ"),
            delist_date: d("2024-01-05"),
            terminal_price: px(50), // ignored on bankruptcy
            is_bankruptcy: true,
        },
        &mut l,
        &mut [],
        None,
    )
    .expect("bk");
    assert!(out.delisted);
    assert_eq!(l.position_qty(&sym("BKQ")), SignedQty::ZERO);
    assert_eq!(l.total_cash().expect("cash"), cash(9_000));
}

#[test]
fn bt087_post_delist_new_order_rejected() {
    let bars = vec![
        bar("DEL", "2024-01-02", 0, [50, 51, 49, 50, 1000]),
        bar("DEL", "2024-01-03", 1, [50, 51, 49, 50, 1000]),
    ];
    let store = MarketDataStore::build(vec![inst("DEL", "2020-01-01")], bars, false, false, true)
        .expect("store");
    let mut cfg = base_config(10_000);
    cfg.corporate_actions = vec![CorporateAction::Delisting {
        symbol: sym("DEL"),
        delist_date: d("2024-01-02"),
        terminal_price: px(50),
        is_bankruptcy: false,
    }];
    let res = run_script(
        &cfg,
        &store,
        vec![(
            0,
            vec![OrderCommand::Submit {
                id: OrderId(1),
                symbol: sym("DEL"),
                side: Side::Buy,
                order_type: OrderType::Market,
                tif: TimeInForce::Day,
                qty: qt(1),
            }],
        )],
    );
    assert_eq!(res.order_history[0].status, OrderStatus::Rejected);
    assert_eq!(res.order_history[0].reject_reason, Some("asset_delisted"));
}

#[test]
fn bt088_negative_dividend_rejected() {
    let mut l = PortfolioLedger::new(
        cash(10_000),
        parangsae_backtestkit::LotAccounting::AverageCost,
        SettlementRule::T0,
        false,
    )
    .expect("ledger");
    let err = apply_corporate_action(
        &CorporateAction::CashDividend {
            symbol: sym("SPY"),
            ex_date: d("2024-01-04"),
            pay_date: d("2024-01-04"),
            amount_per_share_ticks: -UNIT,
        },
        &mut l,
        &mut [],
        None,
    )
    .expect_err("neg div");
    assert!(matches!(
        err,
        parangsae_backtestkit::BacktestError::InvalidConfig(_)
    ));
}
