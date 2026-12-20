mod common;

use std::collections::BTreeMap;

use common::{bar, base_config, cash, d, inst, px, qt, run_script, sym, UNIT};
use parangsae_backtestkit::{
    accrue_daily_financing, check_htb_locate, check_initial_margin, check_maintenance_margin,
    AccountRegime, BacktestError, FillRecord, LotAccounting, MarketDataStore, OrderCommand,
    OrderId, OrderStatus, OrderType, PortfolioLedger, SettlementRule, SignedQty, TimeInForce,
};
use parangsae_core::Side;
use parangsae_sim::Cash;

fn make_fill(symbol: &str, side: Side, qty: i64, price: i64) -> FillRecord {
    FillRecord {
        order_id: OrderId(1),
        symbol: sym(symbol),
        date: d("2024-01-02"),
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
fn bt089_cash_zero_rebate_pays_no_credit_and_no_short_rebate() {
    let mut l = PortfolioLedger::new(
        cash(10_000),
        LotAccounting::AverageCost,
        SettlementRule::T0,
        true,
    )
    .expect("ledger");
    let rec = accrue_daily_financing(
        d("2024-01-03"),
        30,
        AccountRegime::CashZeroRebate,
        &mut l,
        &BTreeMap::new(),
        &BTreeMap::new(),
    )
    .expect("ok");
    assert_eq!(rec.cash_credit, cash(0));
    assert_eq!(rec.short_rebate, cash(0));
    assert_eq!(rec.margin_interest, cash(0));
}

#[test]
fn bt090_ibkr_pro_margin_accrues_debit_interest() {
    let mut l = PortfolioLedger::new(
        cash(10_000),
        LotAccounting::AverageCost,
        SettlementRule::T0,
        false,
    )
    .expect("ledger");
    l.apply_fill(&make_fill("SPY", Side::Buy, 150, 100))
        .expect("levered"); // cash = -5,000
    let regime = AccountRegime::reg_t_standard(720, 0, 0); // 7.2% annual on 360d -> 0.02%/day
    let rec = accrue_daily_financing(
        d("2024-01-03"),
        10,
        regime,
        &mut l,
        &BTreeMap::new(),
        &BTreeMap::new(),
    )
    .expect("ok");
    // 5000 * 0.072 * 10 / 360 = $10
    assert_eq!(rec.margin_interest, cash(10));
}

#[test]
fn bt091_ibkr_pro_margin_accrues_free_cash_credit() {
    let mut l = PortfolioLedger::new(
        cash(36_000),
        LotAccounting::AverageCost,
        SettlementRule::T0,
        false,
    )
    .expect("ledger");
    let regime = AccountRegime::reg_t_standard(0, 500, 0); // 5% annual on 360d
    let rec = accrue_daily_financing(
        d("2024-01-03"),
        36,
        regime,
        &mut l,
        &BTreeMap::new(),
        &BTreeMap::new(),
    )
    .expect("ok");
    // 36000 * 0.05 * 36 / 360 = $180
    assert_eq!(rec.cash_credit, cash(180));
}

#[test]
fn bt092_short_borrow_accrues_over_weekend_calendar_days() {
    let mut l = PortfolioLedger::new(
        cash(50_000),
        LotAccounting::AverageCost,
        SettlementRule::T0,
        false,
    )
    .expect("ledger");
    l.apply_fill(&make_fill("HTB", Side::Sell, 360, 100))
        .expect("short"); // $36,000 short
    let mut cfg = inst("HTB", "2020-01-01");
    cfg.borrow_rate_bps_annual = 1_000; // 10% annual on 360d
    let mut insts = BTreeMap::new();
    insts.insert(sym("HTB"), cfg);
    let mut marks = BTreeMap::new();
    marks.insert(sym("HTB"), px(100));
    let regime = AccountRegime::reg_t_standard(0, 0, 0);
    // 3 calendar days (Fri -> Mon): 36000 * 0.10 * 3 / 360 = $30
    let rec =
        accrue_daily_financing(d("2024-01-08"), 3, regime, &mut l, &insts, &marks).expect("ok");
    assert_eq!(rec.borrow_fee, cash(30));
}

#[test]
fn bt093_htb_locate_blocks_new_short_exceeding_locate() {
    let mut cfg = inst("HTB", "2020-01-01");
    cfg.is_htb = true;
    cfg.available_short_locate = qt(10);
    assert!(check_htb_locate(&cfg, SignedQty::ZERO, Side::Sell, qt(10)).is_ok());
    assert_eq!(
        check_htb_locate(&cfg, SignedQty::ZERO, Side::Sell, qt(11)),
        Err(BacktestError::HtbLocateExceeded)
    );
}

#[test]
fn bt094_htb_locate_never_blocks_buy_to_cover_exit() {
    let mut cfg = inst("HTB", "2020-01-01");
    cfg.is_htb = true;
    cfg.available_short_locate = qt(0); // zero locate available!
    assert!(check_htb_locate(&cfg, SignedQty(-50 * UNIT), Side::Buy, qt(50)).is_ok());
}

#[test]
fn bt095_reg_t_initial_margin_blocks_excess_leverage() {
    let l = PortfolioLedger::new(
        cash(5_000),
        LotAccounting::AverageCost,
        SettlementRule::T0,
        false,
    )
    .expect("ledger");
    let regime = AccountRegime::reg_t_standard(0, 0, 0); // 50% initial -> max $10,000 GMV
    let marks = BTreeMap::new();
    assert!(
        check_initial_margin(regime, &l, &marks, &sym("SPY"), Side::Buy, qt(100), px(100)).is_ok()
    );
    assert_eq!(
        check_initial_margin(regime, &l, &marks, &sym("SPY"), Side::Buy, qt(101), px(100)),
        Err(BacktestError::InsufficientMargin)
    );
}

#[test]
fn bt096_risk_reducing_order_allowed_even_under_margin_stress() {
    let mut l = PortfolioLedger::new(
        cash(10_000),
        LotAccounting::AverageCost,
        SettlementRule::T0,
        false,
    )
    .expect("ledger");
    l.apply_fill(&make_fill("SPY", Side::Buy, 150, 100))
        .expect("open");
    let mut marks = BTreeMap::new();
    marks.insert(sym("SPY"), px(50)); // equity = 10000 - 15000 + 7500 = 2500 (< 50% req)
    let regime = AccountRegime::reg_t_standard(0, 0, 0);
    assert!(
        check_initial_margin(regime, &l, &marks, &sym("SPY"), Side::Sell, qt(150), px(50)).is_ok()
    );
}

#[test]
fn bt097_reg_t_maintenance_margin_call_triggers_forced_liquidation() {
    let bars = vec![
        bar("SPY", "2024-01-02", 0, [100, 101, 99, 100, 1000]),
        bar("SPY", "2024-01-03", 1, [100, 101, 99, 100, 1000]),
        bar("SPY", "2024-01-04", 2, [100, 100, 40, 40, 1000]), // crashes -60% -> maintenance breach
    ];
    let store = MarketDataStore::build(vec![inst("SPY", "2020-01-01")], bars, false, false, true)
        .expect("store");
    let mut cfg = base_config(10_000);
    cfg.regime = AccountRegime::reg_t_standard(0, 0, 0);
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
                qty: qt(150), // $15k notional on $10k equity (ok initial)
            }],
        )],
    );
    assert_eq!(res.margin_calls.len(), 1);
    assert_eq!(res.final_ledger.position_qty(&sym("SPY")), SignedQty::ZERO);
}

#[test]
fn bt098_maintenance_margin_compliant_check() {
    let mut l = PortfolioLedger::new(
        cash(10_000),
        LotAccounting::AverageCost,
        SettlementRule::T0,
        false,
    )
    .expect("ledger");
    l.apply_fill(&make_fill("SPY", Side::Buy, 100, 100))
        .expect("open");
    let mut marks = BTreeMap::new();
    marks.insert(sym("SPY"), px(100));
    let (ok, eq, req) =
        check_maintenance_margin(AccountRegime::reg_t_standard(0, 0, 0), &l, &marks).expect("ok");
    assert!(ok);
    assert_eq!(eq, cash(10_000));
    assert_eq!(req, cash(2_500));
}

#[test]
fn bt099_end_to_end_htb_short_engine_blocks_open_allows_cover() {
    let bars = vec![
        bar("HTB", "2024-01-02", 0, [100, 101, 99, 100, 1000]),
        bar("HTB", "2024-01-03", 1, [100, 101, 99, 100, 1000]),
        bar("HTB", "2024-01-04", 2, [100, 101, 99, 100, 1000]),
    ];
    let mut htb = inst("HTB", "2020-01-01");
    htb.is_htb = true;
    htb.available_short_locate = qt(5);
    let store = MarketDataStore::build(vec![htb], bars, false, false, true).expect("store");
    let mut cfg = base_config(10_000);
    cfg.regime = AccountRegime::reg_t_standard(0, 0, 0);
    let res = run_script(
        &cfg,
        &store,
        vec![
            (
                0,
                vec![
                    OrderCommand::Submit {
                        id: OrderId(1),
                        symbol: sym("HTB"),
                        side: Side::Sell,
                        order_type: OrderType::Market,
                        tif: TimeInForce::Day,
                        qty: qt(5), // within locate
                    },
                    OrderCommand::Submit {
                        id: OrderId(2),
                        symbol: sym("HTB"),
                        side: Side::Sell,
                        order_type: OrderType::Market,
                        tif: TimeInForce::Day,
                        qty: qt(20), // exceeds locate
                    },
                ],
            ),
            (
                1,
                vec![OrderCommand::Submit {
                    id: OrderId(3),
                    symbol: sym("HTB"),
                    side: Side::Buy,
                    order_type: OrderType::Market,
                    tif: TimeInForce::Day,
                    qty: qt(5), // buy to cover must ALWAYS succeed
                }],
            ),
        ],
    );
    let ord2 = res
        .order_history
        .iter()
        .find(|o| o.id == OrderId(2))
        .expect("ord2");
    assert_eq!(ord2.status, OrderStatus::Rejected);
    assert_eq!(ord2.reject_reason, Some("htb_locate_exceeded"));
    assert_eq!(res.final_ledger.position_qty(&sym("HTB")), SignedQty::ZERO);
}
