mod common;

use common::{bar, base_config, d, inst, qt, run_script, sym, UNIT};
use parangsae_backtestkit::{
    CorporateAction, MarketDataStore, OrderCommand, OrderId, OrderType, SignedQty, TimeInForce,
};
use parangsae_core::Side;
use parangsae_pit::{
    adjust_shares_for_splits, check_not_double_adjusted, PitError, SplitEvent, SplitRatio,
};

#[test]
fn bt110_pit_double_adjustment_guard_and_split_share_parity() {
    // Fail closed when both pre-adjusted prices and raw split events are enabled.
    assert_eq!(
        check_not_double_adjusted(true, true),
        Err(PitError::DoubleSplitAdjustment)
    );
    assert_eq!(check_not_double_adjusted(false, true), Ok(()));

    let split_date = d("2024-01-04");
    let ratio = SplitRatio::new(4, 1).expect("4:1");
    let splits = [SplitEvent {
        effective_date: split_date,
        ratio,
    }];
    let (pit_shares, factor) =
        adjust_shares_for_splits(10 * UNIT as i128, d("2024-01-03"), split_date, &splits)
            .expect("pit split adjust");
    assert_eq!(factor.numerator, 4);
    assert_eq!(factor.denominator, 1);

    let store = MarketDataStore::build(
        vec![inst("AAPL", "2000-01-01")],
        vec![
            bar("AAPL", "2024-01-02", 0, [400, 404, 398, 400, 1000]),
            bar("AAPL", "2024-01-03", 1, [400, 405, 399, 400, 1000]),
            bar("AAPL", "2024-01-04", 2, [100, 102, 99, 100, 4000]),
        ],
        false,
        false,
        true,
    )
    .expect("store");

    let mut cfg = base_config(10_000);
    cfg.corporate_actions = vec![CorporateAction::Split {
        symbol: sym("AAPL"),
        ex_date: split_date,
        ratio,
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
        i128::from(res.final_ledger.position_qty(&sym("AAPL")).0),
        pit_shares
    );
    assert_eq!(
        res.final_ledger.position_qty(&sym("AAPL")),
        SignedQty(40 * UNIT)
    );
    assert_eq!(res.equity_curve.last().copied().unwrap().0, 10_000 * UNIT);
}
