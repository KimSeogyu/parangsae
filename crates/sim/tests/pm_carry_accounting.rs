use std::collections::BTreeMap;

use parangsae_core::{Price, Qty, Ratio, Side, Symbol};
use parangsae_sim::pm_carry::{
    PmAccountingError, PmCarryLedger, PmFeeSchedule, PmMarks, PmMmr, PmSymbolSpec,
};
use parangsae_sim::{Cash, FeeBps};

const U: i64 = 100_000_000;

fn sym(raw: &str) -> Symbol {
    Symbol::new(raw).unwrap()
}
fn price(ticks: i64) -> Price {
    Price::from_ticks(ticks).unwrap()
}
fn qty(lots: i64) -> Qty {
    Qty::from_ticks(lots).unwrap()
}
fn btc() -> Symbol {
    sym("BTCUSDT")
}
fn eth() -> Symbol {
    sym("ETHUSDT")
}
fn sol() -> Symbol {
    sym("SOLUSDT")
}

fn spec(symbol: Symbol, collateral_ratio_bps: u32, maint_margin_bps: u32) -> PmSymbolSpec {
    PmSymbolSpec {
        symbol,
        collateral_ratio_bps,
        maint_margin_bps,
    }
}

fn specs() -> BTreeMap<Symbol, PmSymbolSpec> {
    [
        spec(btc(), 9_500, 40),
        spec(eth(), 9_500, 50),
        spec(sol(), 9_000, 100),
    ]
    .into_iter()
    .map(|s| (s.symbol.clone(), s))
    .collect()
}

/// 0.00000500 per hour, Binance's 8-decimal hourly rate format.
fn fees() -> PmFeeSchedule {
    PmFeeSchedule {
        spot_taker_bps: FeeBps(10),
        perp_maker_bps: FeeBps(2),
        perp_taker_bps: FeeBps(5),
        negative_usdt_hourly_rate: Ratio::from_ticks(500),
    }
}

fn marks(entries: &[(Symbol, i64, i64)]) -> PmMarks {
    entries
        .iter()
        .map(|(s, spot, perp)| (s.clone(), (price(*spot), price(*perp))))
        .collect()
}

/// Spot buy then perp short on each symbol. Every fee is computed by hand:
/// spot taker 10 bps, perp maker 2 bps.
///
/// BTC: 0.1 @ 100_000 (fee 10) / short 0.1 @ 100_050 (fee 2.001)
/// ETH: 2 @ 4_000 (fee 8)      / short 2 @ 4_002 (fee 1.6008)
/// SOL: 40 @ 200 (fee 8)       / short 40 @ 200.1 (fee 1.6008)
///
/// USDT spent: 26_000 notional + 31.2026 fees = 26_031.2026.
fn enter(ledger: &mut PmCarryLedger) {
    let legs = [
        (btc(), U / 10, 100_000 * U, 10 * U, 100_050 * U, 200_100_000),
        (eth(), 2 * U, 4_000 * U, 8 * U, 4_002 * U, 160_080_000),
        (sol(), 40 * U, 200 * U, 8 * U, 20_010_000_000, 160_080_000),
    ];
    for (s, lots, spot, spot_fee, perp, perp_fee) in legs {
        ledger
            .apply_spot_fill(&s, Side::Buy, qty(lots), price(spot), Cash(spot_fee))
            .unwrap();
        ledger
            .apply_perp_fill(&s, Side::Sell, qty(lots), price(perp), Cash(perp_fee))
            .unwrap();
    }
}

fn entry_marks() -> PmMarks {
    marks(&[
        (btc(), 100_000 * U, 100_050 * U),
        (eth(), 4_000 * U, 4_002 * U),
        (sol(), 200 * U, 20_010_000_000),
    ])
}

#[test]
fn three_symbol_carry_round_trip_conserves_cash_to_the_tick() {
    let mut ledger = PmCarryLedger::new(Cash(30_000 * U), specs(), fees()).unwrap();
    enter(&mut ledger);
    // 30_000 - 26_031.2026
    assert_eq!(ledger.state().usdt_balance, Cash(396_879_740_000));

    let at_entry = entry_marks();
    // 3_968.7974 + 26_000 spot, perp unrealized is zero at entry marks.
    assert_eq!(
        ledger.total_equity(&at_entry).unwrap(),
        Cash(2_996_879_740_000)
    );
    // 3_968.7974 + 0.95 * 10_000 + 0.95 * 8_000 + 0.90 * 8_000
    assert_eq!(
        ledger.adjusted_equity(&at_entry).unwrap(),
        Cash(2_826_879_740_000)
    );
    // 10_005 * 0.40% + 8_004 * 0.50% + 8_004 * 1.00% = 40.02 + 40.02 + 80.04
    assert_eq!(
        ledger.total_maint_margin(&at_entry).unwrap(),
        Cash(16_008_000_000)
    );
    // floor(28_268.7974 / 160.08 * 10_000)
    assert_eq!(
        ledger.uni_mmr(&at_entry).unwrap(),
        PmMmr::RatioBps(1_765_916)
    );
    // ceil((10_000 + 10_005) / 52_013 * 10_000)
    assert_eq!(
        ledger.symbol_notional_share_bps(&btc(), &at_entry).unwrap(),
        3_847
    );
    // floor(3_968.7974 / 29_968.7974 * 10_000)
    assert_eq!(ledger.usdt_buffer_bps(&at_entry).unwrap(), 1_324);

    // BTC: 0.1 * 100_000 * 0.0001 = 1 exactly.
    let credit = ledger
        .apply_funding(&btc(), price(100_000 * U), Ratio::from_ticks(10_000))
        .unwrap();
    assert_eq!(credit, Cash(U));
    // ETH: 2 * 4_000.12345678 * 0.0001 = 0.800024691356, a receipt rounds down.
    let credit = ledger
        .apply_funding(&eth(), price(400_012_345_678), Ratio::from_ticks(10_000))
        .unwrap();
    assert_eq!(credit, Cash(80_002_469));
    // SOL: negative funding, 40 * 200.00000001 * 0.00005 = 0.400000000002 paid, rounds up.
    let credit = ledger
        .apply_funding(&sol(), price(20_000_000_001), Ratio::from_ticks(-5_000))
        .unwrap();
    assert_eq!(credit, Cash(-40_000_001));
    assert_eq!(ledger.state().usdt_balance, Cash(397_019_742_468));

    // Partial BTC unwind: half the short closes at 101_000 (taker 2.525),
    // half the spot sells at 100_950 (fee 5.0475).
    // Perp PnL = 5_002.5 - 5_050 = -47.5. Spot receipt = 5_047.5 - 5.0475.
    ledger
        .apply_perp_fill(
            &btc(),
            Side::Buy,
            qty(U / 20),
            price(101_000 * U),
            Cash(252_500_000),
        )
        .unwrap();
    ledger
        .apply_spot_fill(
            &btc(),
            Side::Sell,
            qty(U / 20),
            price(100_950 * U),
            Cash(504_750_000),
        )
        .unwrap();
    assert_eq!(ledger.state().realized_perp, Cash(-4_750_000_000));
    assert_eq!(ledger.state().usdt_balance, Cash(896_262_492_468));
    let half = ledger.state().positions[&btc()];
    assert_eq!(half.spot_qty, qty(U / 20));
    assert_eq!(half.perp_short_qty, qty(U / 20));
    assert_eq!(half.perp_entry_cost_scaled, 50_025_000_000_000_000_000);

    // Full unwind.
    // BTC perp 0.05 @ 99_000.00000001: PnL 52.49999999995 floors to 52.49999999.
    // BTC spot 0.05 @ 98_990.00000001: notional 4_949.50000000005 floors to 4_949.5.
    // ETH perp 2 @ 3_900: PnL 204. ETH spot 2 @ 3_898: 7_796.
    // SOL perp 40 @ 210: PnL -396. SOL spot 40 @ 209.9: 8_396.
    let exits = [
        (
            btc(),
            U / 20,
            9_899_000_000_001,
            494_950_000,
            9_900_000_000_001,
            247_500_000,
        ),
        (eth(), 2 * U, 3_898 * U, 779_600_000, 3_900 * U, 390_000_000),
        (
            sol(),
            40 * U,
            20_990_000_000,
            839_600_000,
            210 * U,
            420_000_000,
        ),
    ];
    for (s, lots, spot, spot_fee, perp, perp_fee) in exits {
        ledger
            .apply_perp_fill(&s, Side::Buy, qty(lots), price(perp), Cash(perp_fee))
            .unwrap();
        ledger
            .apply_spot_fill(&s, Side::Sell, qty(lots), price(spot), Cash(spot_fee))
            .unwrap();
    }

    let state = ledger.state();
    // -47.5 + 52.49999999 + 204 - 396
    assert_eq!(state.realized_perp, Cash(-18_700_000_001));
    // Conservation: 30_000 + spot PnL 189 + perp PnL -187.00000001
    //             + funding 1.40002468 - fees 70.4916 = 29_932.90842467
    assert_eq!(state.usdt_balance, Cash(2_993_290_842_467));
    assert_eq!(state.interest_paid, Cash(0));

    let fees_paid: i64 = state.positions.values().map(|p| p.fees_paid.0).sum();
    let funding: i64 = state.positions.values().map(|p| p.funding_net.0).sum();
    assert_eq!(fees_paid, 7_049_160_000);
    assert_eq!(funding, 140_002_468);
    assert_eq!(state.positions[&btc()].fees_paid, Cash(2_699_800_000));
    assert_eq!(state.positions[&eth()].funding_net, Cash(80_002_469));
    for pos in state.positions.values() {
        assert_eq!(pos.spot_qty, qty(0));
        assert_eq!(pos.perp_short_qty, qty(0));
        assert_eq!(pos.perp_entry_cost_scaled, 0);
    }

    // Flat: equity is the balance and needs no marks; no margin is required.
    let none = PmMarks::new();
    assert_eq!(ledger.total_equity(&none).unwrap(), Cash(2_993_290_842_467));
    assert_eq!(ledger.uni_mmr(&none).unwrap(), PmMmr::NoMarginRequired);
    assert_eq!(ledger.symbol_notional_share_bps(&sol(), &none).unwrap(), 0);
}

#[test]
fn sol_rally_drives_usdt_negative_while_shared_collateral_keeps_uni_mmr_healthy() {
    // Entry leaves only 68.7974 USDT.
    let mut ledger = PmCarryLedger::new(Cash(26_100 * U), specs(), fees()).unwrap();
    enter(&mut ledger);
    assert_eq!(ledger.state().usdt_balance, Cash(6_879_740_000));

    // SOL rallies 50%: 200 -> 300. BTC and ETH perps mark at spot.
    let rally = marks(&[
        (btc(), 100_000 * U, 100_000 * U),
        (eth(), 4_000 * U, 4_000 * U),
        (sol(), 300 * U, 300 * U),
    ]);
    // Trim 10 SOL of the short before the spot leg sells (taker fee 1.5).
    // Realized PnL = 2_001 - 3_000 = -999. Balance = 68.7974 - 1.5 - 999.
    ledger
        .apply_perp_fill(
            &sol(),
            Side::Buy,
            qty(10 * U),
            price(300 * U),
            Cash(150_000_000),
        )
        .unwrap();
    assert_eq!(ledger.state().usdt_balance, Cash(-93_170_260_000));
    assert_eq!(ledger.state().realized_perp, Cash(-99_900_000_000));

    // Equity = -931.7026 + spot 30_000 + unrealized (5 + 4 - 2_997).
    assert_eq!(
        ledger.total_equity(&rally).unwrap(),
        Cash(2_608_029_740_000)
    );
    // Adjusted = -931.7026 + 9_500 + 7_600 + 10_800 + 5 + 4 - 2_997.
    assert_eq!(
        ledger.adjusted_equity(&rally).unwrap(),
        Cash(2_398_029_740_000)
    );
    // Margin = 10_000 * 0.40% + 8_000 * 0.50% + 9_000 * 1.00% = 170.
    assert_eq!(
        ledger.total_maint_margin(&rally).unwrap(),
        Cash(17_000_000_000)
    );
    let PmMmr::RatioBps(uni) = ledger.uni_mmr(&rally).unwrap() else {
        panic!("short book must require margin");
    };
    assert_eq!(uni, 1_410_605);
    assert!(uni > 25_000, "far above the 2.50x delever line");
    // SOL gross = 12_000 + 9_000 of 57_000, rounded up.
    assert_eq!(
        ledger.symbol_notional_share_bps(&sol(), &rally).unwrap(),
        3_685
    );
    // floor(-931.7026 / 26_080.2974 * 10_000) = floor(-357.2...) = -358.
    assert_eq!(ledger.usdt_buffer_bps(&rally).unwrap(), -358);

    // Three hours at 0.000005, compounding, each hour rounded up:
    // 465_852 + 465_854 + 465_856 ticks.
    let charged = ledger.accrue_negative_usdt_interest(3).unwrap();
    assert_eq!(charged, Cash(1_397_562));
    assert_eq!(ledger.state().interest_paid, Cash(1_397_562));
    assert_eq!(ledger.state().usdt_balance, Cash(-93_171_657_562));

    // Spot leg catches up: sell 10 SOL at 300 (fee 3). The debt is repaid.
    ledger
        .apply_spot_fill(
            &sol(),
            Side::Sell,
            qty(10 * U),
            price(300 * U),
            Cash(300_000_000),
        )
        .unwrap();
    assert_eq!(ledger.state().usdt_balance, Cash(206_528_342_438));
    assert_eq!(ledger.accrue_negative_usdt_interest(8).unwrap(), Cash(0));
    assert_eq!(ledger.state().interest_paid, Cash(1_397_562));
}

#[test]
fn invalid_fills_are_rejected_and_leave_state_unchanged() {
    let mut ledger = PmCarryLedger::new(Cash(30_000 * U), specs(), fees()).unwrap();
    enter(&mut ledger);
    let before = ledger.state().clone();
    let p = price(100_000 * U);

    let zero = ledger.apply_spot_fill(&btc(), Side::Buy, qty(0), p, Cash(0));
    assert_eq!(zero, Err(PmAccountingError::ZeroQuantity));
    let zero = ledger.apply_perp_fill(&btc(), Side::Sell, qty(0), p, Cash(0));
    assert_eq!(zero, Err(PmAccountingError::ZeroQuantity));

    let oversell = ledger.apply_spot_fill(&btc(), Side::Sell, qty(U / 10 + 1), p, Cash(0));
    assert_eq!(oversell, Err(PmAccountingError::InsufficientSpotQty));

    let overclose = ledger.apply_perp_fill(&btc(), Side::Buy, qty(U / 10 + 1), p, Cash(0));
    assert_eq!(overclose, Err(PmAccountingError::NotShort));

    let negative_fee = ledger.apply_perp_fill(&btc(), Side::Sell, qty(1), p, Cash(-1));
    assert_eq!(negative_fee, Err(PmAccountingError::InvalidFee));

    let unknown = sym("DOGEUSDT");
    let fill = ledger.apply_spot_fill(&unknown, Side::Buy, qty(1), p, Cash(0));
    assert_eq!(fill, Err(PmAccountingError::UnknownSymbol));
    let funding = ledger.apply_funding(&unknown, p, Ratio::from_ticks(1));
    assert_eq!(funding, Err(PmAccountingError::UnknownSymbol));

    // i64::MAX lots at i64::MAX ticks fits i128 but not an i64 notional.
    let huge = ledger.apply_spot_fill(&btc(), Side::Buy, qty(i64::MAX), price(i64::MAX), Cash(0));
    assert_eq!(huge, Err(PmAccountingError::Overflow));

    assert_eq!(ledger.state(), &before);
}

#[test]
fn open_positions_need_a_mark_for_every_risk_view() {
    let mut ledger = PmCarryLedger::new(Cash(30_000 * U), specs(), fees()).unwrap();
    enter(&mut ledger);
    let partial = marks(&[
        (btc(), 100_000 * U, 100_050 * U),
        (eth(), 4_000 * U, 4_002 * U),
    ]);
    let missing = PmAccountingError::MissingMark;
    assert_eq!(ledger.total_equity(&partial).err(), Some(missing));
    assert_eq!(ledger.adjusted_equity(&partial).err(), Some(missing));
    assert_eq!(ledger.total_maint_margin(&partial).err(), Some(missing));
    assert_eq!(ledger.uni_mmr(&partial).err(), Some(missing));
    assert_eq!(
        ledger.symbol_notional_share_bps(&btc(), &partial).err(),
        Some(missing)
    );
    assert_eq!(ledger.usdt_buffer_bps(&partial).err(), Some(missing));
}

#[test]
fn fresh_ledger_requires_no_margin_and_charges_no_interest() {
    let mut ledger = PmCarryLedger::new(Cash(0), specs(), fees()).unwrap();
    let none = PmMarks::new();
    assert_eq!(ledger.uni_mmr(&none).unwrap(), PmMmr::NoMarginRequired);
    assert_eq!(ledger.accrue_negative_usdt_interest(24).unwrap(), Cash(0));
    assert_eq!(
        ledger.usdt_buffer_bps(&none),
        Err(PmAccountingError::NonPositiveEquity)
    );
    assert_eq!(
        ledger.symbol_notional_share_bps(&sym("DOGEUSDT"), &none),
        Err(PmAccountingError::UnknownSymbol)
    );
}

#[test]
fn spot_buy_may_borrow_usdt_and_funding_settles_against_the_debt() {
    let mut ledger = PmCarryLedger::new(Cash(100 * U), specs(), fees()).unwrap();
    // 0.01 BTC @ 100_000 costs 1_000 + fee 1: balance -901.
    ledger
        .apply_spot_fill(&btc(), Side::Buy, qty(U / 100), price(100_000 * U), Cash(U))
        .unwrap();
    assert_eq!(ledger.state().usdt_balance, Cash(-901 * U));
    // No short yet: funding credits nothing.
    let credit = ledger
        .apply_funding(&btc(), price(100_000 * U), Ratio::from_ticks(10_000))
        .unwrap();
    assert_eq!(credit, Cash(0));
    // One hour at 0.000005 on 901: 0.004505 exactly.
    assert_eq!(
        ledger.accrue_negative_usdt_interest(1).unwrap(),
        Cash(450_500)
    );
}

#[test]
fn config_outside_bounds_is_rejected() {
    let bad_specs = [
        spec(btc(), 0, 40),
        spec(btc(), 10_001, 40),
        spec(btc(), 9_500, 0),
        spec(btc(), 9_500, 10_000),
    ];
    for bad in bad_specs {
        let map = BTreeMap::from([(btc(), bad)]);
        assert_eq!(
            PmCarryLedger::new(Cash(U), map, fees()).err(),
            Some(PmAccountingError::InvalidConfig)
        );
    }
    let mismatched = BTreeMap::from([(eth(), spec(btc(), 9_500, 40))]);
    assert_eq!(
        PmCarryLedger::new(Cash(U), mismatched, fees()).err(),
        Some(PmAccountingError::InvalidConfig)
    );
    assert_eq!(
        PmCarryLedger::new(Cash(U), BTreeMap::new(), fees()).err(),
        Some(PmAccountingError::InvalidConfig)
    );
    assert_eq!(
        PmCarryLedger::new(Cash(-1), specs(), fees()).err(),
        Some(PmAccountingError::InvalidConfig)
    );
    let negative_rate = PmFeeSchedule {
        negative_usdt_hourly_rate: Ratio::from_ticks(-1),
        ..fees()
    };
    assert_eq!(
        PmCarryLedger::new(Cash(U), specs(), negative_rate).err(),
        Some(PmAccountingError::InvalidConfig)
    );
    let full_spec = BTreeMap::from([(btc(), spec(btc(), 10_000, 9_999))]);
    assert!(PmCarryLedger::new(Cash(U), full_spec, fees()).is_ok());
}
