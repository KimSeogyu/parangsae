mod common;

use std::collections::VecDeque;

use common::{cash, d, px, qt, sym, working_order, UNIT};
use parangsae_backtestkit::lots::{consume_lots, realize_lots, weighted_avg_cost};
use parangsae_backtestkit::{
    apply_corporate_action, BacktestError, CorporateAction, FillRecord, LotAccounting, OrderId,
    OrderType, PortfolioLedger, Rational128, SettlementRule, SignedQty, TaxLot, TimeInForce,
};
use parangsae_core::Side;
use parangsae_pit::SplitRatio;
use parangsae_sim::Cash;

fn make_fill(id: u64, symbol: &str, date: &str, side: Side, qty: i64, price: i64) -> FillRecord {
    FillRecord {
        order_id: OrderId(id),
        symbol: sym(symbol),
        date: d(date),
        bar_idx: 0,
        side,
        qty: qt(qty),
        raw_price: px(price),
        fill_price: px(price),
        slippage_cost: Cash(0),
        fee: Cash(0),
        is_maker: false,
    }
}

#[test]
fn bt111_rational128_accessors_div_zero_and_floor_vs_trunc() {
    let r = Rational128::new(6, 9).expect("2/3");
    assert_eq!(r.num(), 2);
    assert_eq!(r.den(), 3);

    // Cross-cancellation avoids overflow when multiplying coprime-reduced fractions.
    let a = Rational128::new(10, 21).expect("a");
    let b = Rational128::new(14, 15).expect("b");
    let prod = a.checked_mul(b).expect("mul");
    assert_eq!((prod.num(), prod.den()), (4, 9));

    assert_eq!(
        a.checked_div(Rational128::ZERO),
        Err(BacktestError::DivisionByZero)
    );
    let q = a.checked_div(b).expect("div");
    assert_eq!((q.num(), q.den()), (25, 49));

    let neg = Rational128::new(-1, 3 * i128::from(UNIT)).expect("neg");
    assert_eq!(neg.to_ticks_trunc().expect("trunc"), 0);
    assert_eq!(neg.to_ticks_floor().expect("floor"), -1);
}

#[test]
fn bt112_consume_lots_realize_lots_and_weighted_avg_cost_long_and_short() {
    // Multi-lot long partial FIFO consumption + weighted_avg_cost check.
    let mut fifo = VecDeque::from([
        TaxLot {
            signed_qty: SignedQty(10 * UNIT),
            unit_cost: px(100),
            open_date: d("2024-01-02"),
        },
        TaxLot {
            signed_qty: SignedQty(10 * UNIT),
            unit_cost: px(140),
            open_date: d("2024-01-03"),
        },
    ]);
    assert_eq!(
        weighted_avg_cost(&fifo).expect("avg"),
        120 * i128::from(UNIT)
    );
    consume_lots(&mut fifo, 5 * i128::from(UNIT), LotAccounting::Fifo).expect("consume");
    assert_eq!(fifo.len(), 2);
    assert_eq!(fifo[0].signed_qty, SignedQty(5 * UNIT));
    assert_eq!(fifo[1].signed_qty, SignedQty(10 * UNIT));
    // Remaining weighted avg: (5*100 + 10*140)/15 = 1900/15.
    assert_eq!(
        weighted_avg_cost(&fifo).expect("avg after"),
        (1_900 * i128::from(UNIT)) / 15
    );

    // LIFO consumption pops from back first.
    let mut lifo = VecDeque::from([
        TaxLot {
            signed_qty: SignedQty(10 * UNIT),
            unit_cost: px(100),
            open_date: d("2024-01-02"),
        },
        TaxLot {
            signed_qty: SignedQty(10 * UNIT),
            unit_cost: px(140),
            open_date: d("2024-01-03"),
        },
    ]);
    consume_lots(&mut lifo, 12 * i128::from(UNIT), LotAccounting::Lifo).expect("lifo");
    assert_eq!(lifo.len(), 1);
    assert_eq!(lifo[0].signed_qty, SignedQty(8 * UNIT));
    assert_eq!(lifo[0].unit_cost, px(100));

    // Short lot partial realize_lots preserves negative sign and exact short PnL.
    let mut short_lots = VecDeque::from([TaxLot {
        signed_qty: SignedQty(-10 * UNIT),
        unit_cost: px(200),
        open_date: d("2024-01-02"),
    }]);
    let realized = realize_lots(
        &mut short_lots,
        false,
        4 * i128::from(UNIT),
        150 * i128::from(UNIT),
        LotAccounting::Fifo,
    )
    .expect("short realize");
    assert_eq!(realized, 200 * i128::from(UNIT));
    assert_eq!(short_lots.len(), 1);
    assert_eq!(short_lots[0].signed_qty, SignedQty(-6 * UNIT));

    // Short lot partial consume_lots preserves negative sign.
    consume_lots(&mut short_lots, 2 * i128::from(UNIT), LotAccounting::Fifo).expect("short");
    assert_eq!(short_lots[0].signed_qty, SignedQty(-4 * UNIT));

    // Empty lot queue has 0 weighted average cost.
    assert_eq!(weighted_avg_cost(&VecDeque::new()).expect("empty"), 0);
}

#[test]
fn bt113_corp_actions_short_reverse_split_lot_adjust_and_same_day_dividend() {
    // 1. Short 10 shares undergoing 1-for-3 reverse split -> -3 shares + negative cash-in-lieu.
    let mut ledger =
        PortfolioLedger::new(cash(10_000), LotAccounting::Fifo, SettlementRule::T0, false)
            .expect("ledger");
    ledger
        .apply_fill(&make_fill(1, "XYZ", "2024-01-02", Side::Sell, 10, 30))
        .expect("short fill");
    let mut orders = vec![working_order(
        1,
        "OTHER",
        Side::Buy,
        OrderType::Limit(px(10)),
        TimeInForce::Gtc,
        qt(5),
    )];
    let split = CorporateAction::Split {
        symbol: sym("XYZ"),
        ex_date: d("2024-01-03"),
        ratio: SplitRatio::new(1, 3).expect("1:3"),
    };
    let out =
        apply_corporate_action(&split, &mut ledger, &mut orders, Some(px(30))).expect("split");
    assert_eq!(ledger.position_qty(&sym("XYZ")), SignedQty(-3 * UNIT));
    assert_eq!(out.record.cash_delta, Cash(-30 * UNIT));
    // Unrelated symbol resting order stays untouched.
    assert_eq!(orders[0].qty, qt(5));
    // FIFO lot inside position was adjusted (10/3 = 3 -> -3 shares, cost 30*3 = 90).
    let pos = ledger.positions.get(&sym("XYZ")).expect("pos");
    assert_eq!(pos.lots.len(), 1);
    assert_eq!(pos.lots[0].signed_qty, SignedQty(-3 * UNIT));
    assert_eq!(pos.lots[0].unit_cost, px(90));

    // 2. Same-day dividend (pay_date == ex_date) settles immediately into settled_cash.
    let before_settled = ledger.settled_cash.0;
    let div = CorporateAction::CashDividend {
        symbol: sym("XYZ"),
        ex_date: d("2024-01-04"),
        pay_date: d("2024-01-04"),
        amount_per_share_ticks: 2 * UNIT,
    };
    apply_corporate_action(&div, &mut ledger, &mut orders, None).expect("div");
    assert_eq!(ledger.settled_cash.0, before_settled - 6 * UNIT);

    // 3. Zero dividend amount is allowed (not rejected as negative).
    let zero_div = CorporateAction::CashDividend {
        symbol: sym("XYZ"),
        ex_date: d("2024-01-05"),
        pay_date: d("2024-01-05"),
        amount_per_share_ticks: 0,
    };
    let z = apply_corporate_action(&zero_div, &mut ledger, &mut orders, None).expect("zero div");
    assert_eq!(z.record.cash_delta, Cash(0));

    // 4. Reverse split without reference_price truncates integer shares without cash-in-lieu.
    let mut ledger2 = PortfolioLedger::new(
        cash(10_000),
        LotAccounting::AverageCost,
        SettlementRule::T0,
        true,
    )
    .expect("l2");
    ledger2
        .apply_fill(&make_fill(2, "ABC", "2024-01-02", Side::Buy, 6, 10))
        .expect("buy");
    let exact_rev = CorporateAction::Split {
        symbol: sym("ABC"),
        ex_date: d("2024-01-03"),
        ratio: SplitRatio::new(1, 3).expect("1:3"),
    };
    let out2 = apply_corporate_action(&exact_rev, &mut ledger2, &mut [], None).expect("rev");
    assert_eq!(ledger2.position_qty(&sym("ABC")), SignedQty(2 * UNIT));
    assert_eq!(out2.record.cash_delta, Cash(0));
}
