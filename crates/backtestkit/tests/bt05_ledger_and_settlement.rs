mod common;

use std::collections::BTreeMap;

use common::{bar, base_config, cash, d, inst, px, qt, run_script, sym, UNIT};
use parangsae_backtestkit::{
    AccountRegime, BacktestError, FillRecord, LotAccounting, MarketDataStore, OrderCommand,
    OrderId, OrderStatus, OrderType, PortfolioLedger, Rational128, SettlementRule, SignedQty,
    TimeInForce,
};
use parangsae_core::Side;
use parangsae_sim::Cash;

fn make_fill(symbol: &str, date: &str, side: Side, qty: i64, price: i64, fee: i64) -> FillRecord {
    FillRecord {
        order_id: OrderId(1),
        symbol: sym(symbol),
        date: d(date),
        bar_idx: 0,
        side,
        qty: qt(qty),
        raw_price: px(price),
        fill_price: px(price),
        slippage_cost: Cash(0),
        fee: cash(fee),
        is_maker: false,
    }
}

#[test]
fn bt063_avg_cost_long_build_and_partial_close() {
    let mut l = PortfolioLedger::new(
        cash(10_000),
        LotAccounting::AverageCost,
        SettlementRule::T0,
        false,
    )
    .expect("ledger");
    l.apply_fill(&make_fill("SPY", "2024-01-02", Side::Buy, 10, 100, 0))
        .expect("f1");
    l.apply_fill(&make_fill("SPY", "2024-01-03", Side::Buy, 10, 120, 0))
        .expect("f2");
    assert_eq!(l.positions[&sym("SPY")].avg_cost_ticks, 110 * UNIT as i128);
    l.apply_fill(&make_fill("SPY", "2024-01-04", Side::Sell, 5, 130, 0))
        .expect("f3");
    assert_eq!(l.positions[&sym("SPY")].realized_pnl, cash(100)); // 5 * (130 - 110)
    assert_eq!(l.position_qty(&sym("SPY")), SignedQty(15 * UNIT));
}

#[test]
fn bt064_fifo_vs_lifo_realized_pnl_diverges_correctly() {
    let mut fifo =
        PortfolioLedger::new(cash(10_000), LotAccounting::Fifo, SettlementRule::T0, false)
            .expect("fifo");
    let mut lifo =
        PortfolioLedger::new(cash(10_000), LotAccounting::Lifo, SettlementRule::T0, false)
            .expect("lifo");
    for l in [&mut fifo, &mut lifo] {
        l.apply_fill(&make_fill("SPY", "2024-01-02", Side::Buy, 10, 100, 0))
            .expect("f1");
        l.apply_fill(&make_fill("SPY", "2024-01-03", Side::Buy, 10, 150, 0))
            .expect("f2");
        l.apply_fill(&make_fill("SPY", "2024-01-04", Side::Sell, 10, 130, 0))
            .expect("f3");
    }
    assert_eq!(fifo.total_realized_pnl().expect("fifo"), cash(300)); // 10*(130-100)
    assert_eq!(lifo.total_realized_pnl().expect("lifo"), cash(-200)); // 10*(130-150)
}

#[test]
fn bt065_long_to_short_flip_resets_avg_cost() {
    let mut l = PortfolioLedger::new(
        cash(10_000),
        LotAccounting::AverageCost,
        SettlementRule::T0,
        false,
    )
    .expect("ledger");
    l.apply_fill(&make_fill("SPY", "2024-01-02", Side::Buy, 10, 100, 0))
        .expect("open");
    l.apply_fill(&make_fill("SPY", "2024-01-03", Side::Sell, 25, 120, 0))
        .expect("flip");
    assert_eq!(l.position_qty(&sym("SPY")), SignedQty(-15 * UNIT));
    assert_eq!(l.positions[&sym("SPY")].realized_pnl, cash(200)); // 10*(120-100)
    assert_eq!(l.positions[&sym("SPY")].avg_cost_ticks, 120 * UNIT as i128);
}

#[test]
fn bt066_short_to_long_flip_realizes_short_pnl() {
    let mut l = PortfolioLedger::new(
        cash(10_000),
        LotAccounting::AverageCost,
        SettlementRule::T0,
        false,
    )
    .expect("ledger");
    l.apply_fill(&make_fill("SPY", "2024-01-02", Side::Sell, 10, 100, 0))
        .expect("short");
    l.apply_fill(&make_fill("SPY", "2024-01-03", Side::Buy, 15, 80, 0))
        .expect("flip");
    assert_eq!(l.position_qty(&sym("SPY")), SignedQty(5 * UNIT));
    assert_eq!(l.positions[&sym("SPY")].realized_pnl, cash(200)); // 10*(100-80)
    assert_eq!(l.positions[&sym("SPY")].avg_cost_ticks, 80 * UNIT as i128);
}

#[test]
fn bt067_multi_asset_mark_to_market_equity() {
    let mut l = PortfolioLedger::new(
        cash(10_000),
        LotAccounting::AverageCost,
        SettlementRule::T0,
        false,
    )
    .expect("ledger");
    l.apply_fill(&make_fill("AAA", "2024-01-02", Side::Buy, 10, 100, 0))
        .expect("aaa");
    l.apply_fill(&make_fill("BBB", "2024-01-02", Side::Sell, 5, 200, 0))
        .expect("bbb");
    let mut marks = BTreeMap::new();
    marks.insert(sym("AAA"), px(110)); // +100
    marks.insert(sym("BBB"), px(180)); // +100
    assert_eq!(l.mark_equity(&marks).expect("eq"), cash(10_200));
}

#[test]
fn bt068_t1_settlement_holds_proceeds_until_next_day() {
    let mut l = PortfolioLedger::new(
        cash(10_000),
        LotAccounting::AverageCost,
        SettlementRule::T1,
        true,
    )
    .expect("ledger");
    l.apply_fill(&make_fill("SPY", "2024-01-02", Side::Buy, 10, 100, 0))
        .expect("buy");
    l.apply_fill(&make_fill("SPY", "2024-01-02", Side::Sell, 10, 110, 0))
        .expect("sell");
    assert_eq!(l.settled_cash, cash(9_000));
    assert_eq!(l.unsettled_cash().expect("unsettled"), cash(1_100));
    l.settle_due(d("2024-01-02")).expect("same day");
    assert_eq!(l.settled_cash, cash(9_000));
    l.settle_due(d("2024-01-03")).expect("next day");
    assert_eq!(l.settled_cash, cash(10_100));
    assert_eq!(l.unsettled_cash().expect("unsettled"), cash(0));
}

#[test]
fn bt069_t2_settlement_holds_proceeds_two_days() {
    let mut l = PortfolioLedger::new(
        cash(5_000),
        LotAccounting::AverageCost,
        SettlementRule::T2,
        true,
    )
    .expect("ledger");
    l.apply_fill(&make_fill("SPY", "2024-01-02", Side::Buy, 10, 100, 0))
        .expect("buy");
    l.apply_fill(&make_fill("SPY", "2024-01-02", Side::Sell, 10, 120, 0))
        .expect("sell");
    l.settle_due(d("2024-01-03")).expect("t+1");
    assert_eq!(l.settled_cash, cash(4_000));
    l.settle_due(d("2024-01-04")).expect("t+2");
    assert_eq!(l.settled_cash, cash(5_200));
}

#[test]
fn bt070_cash_account_blocks_freeriding_on_unsettled_proceeds() {
    let bars = vec![
        bar("SPY", "2024-01-02", 0, [100, 101, 99, 100, 1000]),
        bar("SPY", "2024-01-03", 1, [100, 101, 99, 100, 1000]),
        bar("SPY", "2024-01-04", 2, [100, 101, 99, 100, 1000]),
    ];
    let store = MarketDataStore::build(vec![inst("SPY", "2020-01-01")], bars, false, false, true)
        .expect("store");
    let mut cfg = base_config(1_000);
    cfg.settlement = SettlementRule::T2;
    cfg.regime = AccountRegime::CashZeroRebate;
    cfg.reject_self_trade = false;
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
                    order_type: OrderType::Market,
                    tif: TimeInForce::Day,
                    qty: qt(10),
                }],
            ),
            (
                1,
                vec![
                    OrderCommand::Submit {
                        id: OrderId(2),
                        symbol: sym("SPY"),
                        side: Side::Sell,
                        order_type: OrderType::Market,
                        tif: TimeInForce::Day,
                        qty: qt(10),
                    },
                    OrderCommand::Submit {
                        id: OrderId(3),
                        symbol: sym("SPY"),
                        side: Side::Buy,
                        order_type: OrderType::Market,
                        tif: TimeInForce::Day,
                        qty: qt(10),
                    },
                ],
            ),
        ],
    );
    let rej = res
        .order_history
        .iter()
        .find(|o| o.id == OrderId(3))
        .expect("ord3");
    assert_eq!(rej.status, OrderStatus::Rejected);
    assert_eq!(rej.reject_reason, Some("insufficient_settled_cash"));
}

#[test]
fn bt071_rational128_exact_thirds_sum_to_one() {
    let third = Rational128::new(1, 3).expect("1/3");
    let sum = third
        .checked_add(third)
        .expect("2/3")
        .checked_add(third)
        .expect("3/3");
    assert_eq!(sum, Rational128::from_int(1));
    assert_eq!(sum.to_ticks_trunc().expect("ticks"), UNIT as i128);
}

#[test]
fn bt072_rational128_division_by_zero_rejected() {
    assert_eq!(Rational128::new(1, 0), Err(BacktestError::DivisionByZero));
    assert_eq!(
        Rational128::from_int(5).checked_div(Rational128::ZERO),
        Err(BacktestError::DivisionByZero)
    );
}

#[test]
fn bt073_shadow_cash_conservation_holds_exact_zero_drift() {
    let mut l = PortfolioLedger::new(
        cash(10_000),
        LotAccounting::AverageCost,
        SettlementRule::T0,
        false,
    )
    .expect("ledger");
    l.apply_fill(&make_fill("SPY", "2024-01-02", Side::Buy, 3, 100, 1))
        .expect("b");
    l.apply_fill(&make_fill("SPY", "2024-01-03", Side::Sell, 3, 115, 2))
        .expect("s");
    assert_eq!(l.assert_shadow_cash_conservation(0).expect("zero drift"), 0);
}

#[test]
fn bt074_shadow_cash_conservation_detects_tampered_cash() {
    let mut l = PortfolioLedger::new(
        cash(10_000),
        LotAccounting::AverageCost,
        SettlementRule::T0,
        false,
    )
    .expect("ledger");
    l.settled_cash = cash(10_001);
    assert!(matches!(
        l.assert_shadow_cash_conservation(0),
        Err(BacktestError::ConservationViolation { .. })
    ));
}

#[test]
fn bt075_mark_equity_rejects_missing_symbol_mark() {
    let mut l = PortfolioLedger::new(
        cash(10_000),
        LotAccounting::AverageCost,
        SettlementRule::T0,
        false,
    )
    .expect("ledger");
    l.apply_fill(&make_fill("SPY", "2024-01-02", Side::Buy, 1, 100, 0))
        .expect("b");
    assert!(matches!(
        l.mark_equity(&BTreeMap::new()),
        Err(BacktestError::UnknownInstrument(_))
    ));
}

#[test]
fn bt076_cash_overflow_fails_closed() {
    let mut l = PortfolioLedger::new(
        Cash(i64::MAX - 10),
        LotAccounting::AverageCost,
        SettlementRule::T0,
        false,
    )
    .expect("ledger");
    assert_eq!(
        l.apply_cash_delta(Cash(100), None),
        Err(BacktestError::ArithmeticOverflow)
    );
}
