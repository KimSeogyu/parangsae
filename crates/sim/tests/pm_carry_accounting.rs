use std::collections::BTreeMap;

use parangsae_core::{Price, Qty, Ratio, Side, Symbol};
use parangsae_sim::pm_carry::{
    PmAccountingError, PmCarryLedger, PmFeeSchedule, PmInterestBasis, PmMarks, PmMmr, PmSymbolSpec,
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

fn assert_subwallet_conservation(ledger: &PmCarryLedger) {
    let state = ledger.state();
    assert_eq!(
        state.cm_usdt_balance.0.checked_add(state.um_usdt_balance.0),
        Some(state.usdt_balance.0),
        "cm_usdt_balance + um_usdt_balance must equal usdt_balance"
    );
}

#[test]
fn three_symbol_carry_round_trip_conserves_cash_to_the_tick() {
    let mut ledger = PmCarryLedger::new(Cash(30_000 * U), specs(), fees()).unwrap();
    assert_eq!(ledger.state().cm_usdt_balance, Cash(30_000 * U));
    assert_eq!(ledger.state().um_usdt_balance, Cash(0));
    assert_subwallet_conservation(&ledger);
    enter(&mut ledger);
    // 30_000 - 26_031.2026 = 3_974 (CM) + (-5.2026) (UM)
    assert_eq!(ledger.state().cm_usdt_balance, Cash(397_400_000_000));
    assert_eq!(ledger.state().um_usdt_balance, Cash(-520_260_000));
    assert_eq!(ledger.state().usdt_balance, Cash(396_879_740_000));
    assert_subwallet_conservation(&ledger);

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
    assert_eq!(ledger.state().cm_usdt_balance, Cash(397_400_000_000));
    assert_eq!(ledger.state().um_usdt_balance, Cash(-380_257_532));
    assert_eq!(ledger.state().usdt_balance, Cash(397_019_742_468));
    assert_subwallet_conservation(&ledger);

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
    assert_eq!(ledger.state().cm_usdt_balance, Cash(901_645_250_000));
    assert_eq!(ledger.state().um_usdt_balance, Cash(-5_382_757_532));
    assert_eq!(ledger.state().usdt_balance, Cash(896_262_492_468));
    assert_subwallet_conservation(&ledger);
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
    assert_eq!(state.cm_usdt_balance, Cash(3_013_681_100_000));
    assert_eq!(state.um_usdt_balance, Cash(-20_390_257_533));
    assert_eq!(state.usdt_balance, Cash(2_993_290_842_467));
    assert_eq!(state.interest_paid, Cash(0));
    assert_subwallet_conservation(&ledger);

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

    // Three hours at 0.000005 on UM effective debt (-1_005.7026 - 2_988 = -3_993.7026),
    // compounding, each hour rounded up: 1_996_852 + 1_996_862 + 1_996_872 ticks.
    let charged = ledger
        .accrue_subwallet_interest(3, &rally, Cash(0), PmInterestBasis::IncludeUnrealizedUmPnl)
        .unwrap();
    assert_eq!(charged, Cash(5_990_586));
    assert_eq!(ledger.state().interest_paid, Cash(5_990_586));
    assert_eq!(ledger.state().cm_usdt_balance, Cash(7_400_000_000));
    assert_eq!(ledger.state().um_usdt_balance, Cash(-100_576_250_586));
    assert_eq!(ledger.state().usdt_balance, Cash(-93_176_250_586));
    assert_subwallet_conservation(&ledger);

    // Spot leg catches up: sell 10 SOL at 300 (fee 3). Unified USDT turns positive,
    // yet UM effective balance stays negative until CM USDT is transferred in.
    ledger
        .apply_spot_fill(
            &sol(),
            Side::Sell,
            qty(10 * U),
            price(300 * U),
            Cash(300_000_000),
        )
        .unwrap();
    assert_eq!(ledger.state().usdt_balance, Cash(206_523_749_414));
    // Transfer CM surplus to UM; remaining UM deficit sits inside a 1_000 USDT free band.
    ledger
        .transfer_usdt_cm_to_um(Cash(307_100_000_000))
        .unwrap();
    assert_eq!(
        ledger
            .accrue_subwallet_interest(
                8,
                &rally,
                Cash(1_000 * U),
                PmInterestBasis::IncludeUnrealizedUmPnl,
            )
            .unwrap(),
        Cash(0)
    );
    assert_eq!(ledger.state().interest_paid, Cash(5_990_586));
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
    assert_eq!(ledger.um_effective_usdt(&partial).err(), Some(missing));
    assert_eq!(
        ledger
            .accrue_subwallet_interest(
                1,
                &partial,
                Cash(0),
                PmInterestBasis::IncludeUnrealizedUmPnl
            )
            .err(),
        Some(missing)
    );
}

#[test]
fn fresh_ledger_requires_no_margin_and_charges_no_interest() {
    let mut ledger = PmCarryLedger::new(Cash(0), specs(), fees()).unwrap();
    let none = PmMarks::new();
    assert_eq!(ledger.uni_mmr(&none).unwrap(), PmMmr::NoMarginRequired);
    assert_eq!(
        ledger
            .accrue_subwallet_interest(24, &none, Cash(0), PmInterestBasis::IncludeUnrealizedUmPnl)
            .unwrap(),
        Cash(0)
    );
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
    // One hour at 0.000005 on CM debt 901: 0.004505 exactly.
    assert_eq!(
        ledger
            .accrue_subwallet_interest(
                1,
                &PmMarks::new(),
                Cash(0),
                PmInterestBasis::IncludeUnrealizedUmPnl,
            )
            .unwrap(),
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

#[test]
fn subwallet_conservation_holds_after_every_fill_funding_transfer_and_interest() {
    let mut ledger = PmCarryLedger::new(Cash(30_000 * U), specs(), fees()).unwrap();
    assert_subwallet_conservation(&ledger);

    // Spot buy debits CM only.
    ledger
        .apply_spot_fill(&sol(), Side::Buy, qty(40 * U), price(200 * U), Cash(8 * U))
        .unwrap();
    assert_eq!(ledger.state().cm_usdt_balance, Cash(21_992 * U));
    assert_eq!(ledger.state().um_usdt_balance, Cash(0));
    assert_subwallet_conservation(&ledger);

    // Perp short open debits UM fee only.
    ledger
        .apply_perp_fill(
            &sol(),
            Side::Sell,
            qty(40 * U),
            price(20_010_000_000),
            Cash(160_080_000),
        )
        .unwrap();
    assert_eq!(ledger.state().cm_usdt_balance, Cash(21_992 * U));
    assert_eq!(ledger.state().um_usdt_balance, Cash(-160_080_000));
    assert_subwallet_conservation(&ledger);

    // Positive funding credits UM only.
    let credit = ledger
        .apply_funding(&sol(), price(200 * U), Ratio::from_ticks(10_000))
        .unwrap();
    assert_eq!(credit, Cash(80_000_000));
    assert_eq!(ledger.state().cm_usdt_balance, Cash(21_992 * U));
    assert_eq!(ledger.state().um_usdt_balance, Cash(-80_080_000));
    assert_subwallet_conservation(&ledger);

    // Explicit CM -> UM transfer preserves unified usdt_balance.
    let before_total = ledger.state().usdt_balance;
    ledger.transfer_usdt_cm_to_um(Cash(5_000 * U)).unwrap();
    assert_eq!(ledger.state().cm_usdt_balance, Cash(16_992 * U));
    assert_eq!(ledger.state().um_usdt_balance, Cash(499_919_920_000));
    assert_eq!(ledger.state().usdt_balance, before_total);
    assert_subwallet_conservation(&ledger);

    // Explicit UM -> CM transfer preserves unified usdt_balance.
    ledger.transfer_usdt_um_to_cm(Cash(1_000 * U)).unwrap();
    assert_eq!(ledger.state().cm_usdt_balance, Cash(17_992 * U));
    assert_eq!(ledger.state().um_usdt_balance, Cash(399_919_920_000));
    assert_eq!(ledger.state().usdt_balance, before_total);
    assert_subwallet_conservation(&ledger);

    // Perp close realizes PnL and fee into UM; spot sell credits CM.
    ledger
        .apply_perp_fill(
            &sol(),
            Side::Buy,
            qty(40 * U),
            price(210 * U),
            Cash(420_000_000),
        )
        .unwrap();
    assert_subwallet_conservation(&ledger);
    ledger
        .apply_spot_fill(
            &sol(),
            Side::Sell,
            qty(40 * U),
            price(210 * U),
            Cash(840_000_000),
        )
        .unwrap();
    assert_subwallet_conservation(&ledger);

    // Sub-wallet interest accrual on flat marks keeps conservation intact.
    let empty = PmMarks::new();
    assert_eq!(
        ledger
            .accrue_subwallet_interest(4, &empty, Cash(0), PmInterestBasis::IncludeUnrealizedUmPnl)
            .unwrap(),
        Cash(0)
    );
    assert_subwallet_conservation(&ledger);
}

#[test]
fn sol_rally_accrues_um_interest_despite_positive_unified_usdt_until_cm_transfer() {
    // 30_600 USDT initial gives ~15% USDT buffer after 26_031.2026 deployment.
    let mut ledger = PmCarryLedger::new(Cash(30_600 * U), specs(), fees()).unwrap();
    enter(&mut ledger);
    assert_eq!(ledger.state().cm_usdt_balance, Cash(457_400_000_000));
    assert_eq!(ledger.state().um_usdt_balance, Cash(-520_260_000));
    assert_eq!(ledger.state().usdt_balance, Cash(456_879_740_000));
    assert_subwallet_conservation(&ledger);

    // SOL rallies +50% (200 -> 300); BTC and ETH stay at entry marks.
    let rally = marks(&[
        (btc(), 100_000 * U, 100_050 * U),
        (eth(), 4_000 * U, 4_002 * U),
        (sol(), 300 * U, 300 * U),
    ]);

    // Unified usdt_balance is strongly positive (+4_568.7974 USDT), yet UM
    // effective USDT is -5.2026 + (-3_996) = -4_001.2026 USDT.
    assert!(ledger.state().usdt_balance.0 > 0);
    assert_eq!(
        ledger.um_effective_usdt(&rally).unwrap(),
        Cash(-400_120_260_000)
    );

    // Clone to verify 3-hour batch accrual matches 3 sequential 1-hour calls.
    let mut step_ledger = PmCarryLedger::new(Cash(30_600 * U), specs(), fees()).unwrap();
    enter(&mut step_ledger);
    let mut stepped_total = 0i64;
    for _ in 0..3 {
        stepped_total += step_ledger
            .accrue_subwallet_interest(1, &rally, Cash(0), PmInterestBasis::IncludeUnrealizedUmPnl)
            .unwrap()
            .0;
        assert_subwallet_conservation(&step_ledger);
    }

    // Three hours at 0.000005/hr compounding on 4_001.2026, rounded up each hour:
    // hour 1: ceil(400_120_260_000 * 500 / 10^8) = 2_000_602
    // hour 2: ceil(400_122_260_602 * 500 / 10^8) = 2_000_612
    // hour 3: ceil(400_124_261_214 * 500 / 10^8) = 2_000_622
    // total: 6_001_836 ticks (0.06001836 USDT), deducted from UM only.
    let charged = ledger
        .accrue_subwallet_interest(3, &rally, Cash(0), PmInterestBasis::IncludeUnrealizedUmPnl)
        .unwrap();
    assert_eq!(charged, Cash(6_001_836));
    assert_eq!(stepped_total, charged.0);
    assert_eq!(ledger.state(), step_ledger.state());
    assert_eq!(ledger.state().cm_usdt_balance, Cash(457_400_000_000));
    assert_eq!(ledger.state().um_usdt_balance, Cash(-526_261_836));
    assert_eq!(ledger.state().usdt_balance, Cash(456_873_738_164));
    assert_eq!(ledger.state().interest_paid, Cash(6_001_836));
    assert_subwallet_conservation(&ledger);

    // Transfer 4_050 USDT from CM into UM to cover the unrealized short loss.
    ledger.transfer_usdt_cm_to_um(Cash(4_050 * U)).unwrap();
    assert_eq!(ledger.state().cm_usdt_balance, Cash(52_400_000_000));
    assert_eq!(ledger.state().um_usdt_balance, Cash(404_473_738_164));
    assert_eq!(ledger.state().usdt_balance, Cash(456_873_738_164));
    assert_subwallet_conservation(&ledger);

    // UM effective USDT is now positive (+48.73738164 USDT); no further interest.
    assert_eq!(
        ledger.um_effective_usdt(&rally).unwrap(),
        Cash(4_873_738_164)
    );
    assert_eq!(
        ledger
            .accrue_subwallet_interest(24, &rally, Cash(0), PmInterestBasis::IncludeUnrealizedUmPnl)
            .unwrap(),
        Cash(0)
    );
    assert_eq!(ledger.state().interest_paid, Cash(6_001_836));
    assert_subwallet_conservation(&ledger);
}

#[test]
fn subwallet_interest_respects_um_threshold_and_charges_both_subwallets() {
    let rally = marks(&[
        (btc(), 100_000 * U, 100_050 * U),
        (eth(), 4_000 * U, 4_002 * U),
        (sol(), 300 * U, 300 * U),
    ]);

    // Exact boundary and 1-tick breach of um_free_threshold.
    let mut boundary = PmCarryLedger::new(Cash(30_600 * U), specs(), fees()).unwrap();
    enter(&mut boundary);
    assert_eq!(
        boundary.um_effective_usdt(&rally).unwrap(),
        Cash(-400_120_260_000)
    );
    assert_eq!(
        boundary
            .accrue_subwallet_interest(
                4,
                &rally,
                Cash(400_120_260_000),
                PmInterestBasis::IncludeUnrealizedUmPnl,
            )
            .unwrap(),
        Cash(0)
    );
    assert_eq!(
        boundary
            .accrue_subwallet_interest(
                1,
                &rally,
                Cash(400_120_259_999),
                PmInterestBasis::IncludeUnrealizedUmPnl,
            )
            .unwrap(),
        Cash(1)
    );
    assert_subwallet_conservation(&boundary);

    // Simultaneous negative CM and negative UM past threshold:
    // 25_000 initial -> CM = -1_026 USDT, UM effective = -4_001.2026 USDT.
    let mut both = PmCarryLedger::new(Cash(25_000 * U), specs(), fees()).unwrap();
    enter(&mut both);
    assert_eq!(both.state().cm_usdt_balance, Cash(-102_600_000_000));
    assert_eq!(both.state().um_usdt_balance, Cash(-520_260_000));
    assert_eq!(
        both.um_effective_usdt(&rally).unwrap(),
        Cash(-400_120_260_000)
    );

    // With 1_000 USDT UM free threshold, 1 hour at 0.000005/hr:
    // CM debt = 1_026 -> 513_000 ticks exact.
    // UM excess = 3_001.2026 -> ceil(300_120_260_000 * 500 / 10^8) = 1_500_602 ticks.
    let charged = both
        .accrue_subwallet_interest(
            1,
            &rally,
            Cash(1_000 * U),
            PmInterestBasis::IncludeUnrealizedUmPnl,
        )
        .unwrap();
    assert_eq!(charged, Cash(2_013_602));
    assert_eq!(both.state().cm_usdt_balance, Cash(-102_600_513_000));
    assert_eq!(both.state().um_usdt_balance, Cash(-521_760_602));
    assert_eq!(both.state().interest_paid, Cash(2_013_602));
    assert_subwallet_conservation(&both);

    // Positive UM funding while CM is negative still accrues CM interest until
    // UM -> CM transfer repays the Cross Margin debt.
    let mut cm_only = PmCarryLedger::new(Cash(100 * U), specs(), fees()).unwrap();
    cm_only
        .apply_spot_fill(&btc(), Side::Buy, qty(U / 100), price(100_000 * U), Cash(U))
        .unwrap();
    cm_only
        .apply_perp_fill(
            &btc(),
            Side::Sell,
            qty(U / 100),
            price(100_000 * U),
            Cash(0),
        )
        .unwrap();
    // Large positive funding puts UM at +1_000 USDT, so unified usdt_balance = +99 > 0,
    // while CM remains -901 USDT.
    let btc_marks = marks(&[(btc(), 100_000 * U, 100_000 * U)]);
    let _ = cm_only
        .apply_funding(&btc(), price(100_000 * U), Ratio::from_ticks(100_000_000))
        .unwrap();
    assert_eq!(cm_only.state().cm_usdt_balance, Cash(-901 * U));
    assert_eq!(cm_only.state().um_usdt_balance, Cash(1_000 * U));
    assert_eq!(cm_only.state().usdt_balance, Cash(99 * U));
    assert_eq!(
        cm_only
            .accrue_subwallet_interest(
                1,
                &btc_marks,
                Cash(0),
                PmInterestBasis::IncludeUnrealizedUmPnl,
            )
            .unwrap(),
        Cash(450_500)
    );
    assert_eq!(cm_only.state().cm_usdt_balance, Cash(-90_100_450_500));
    assert_eq!(cm_only.state().um_usdt_balance, Cash(1_000 * U));
    assert_subwallet_conservation(&cm_only);

    // Repay CM debt from UM sub-wallet.
    cm_only
        .transfer_usdt_um_to_cm(Cash(90_100_450_500))
        .unwrap();
    assert_eq!(cm_only.state().cm_usdt_balance, Cash(0));
    assert_eq!(cm_only.state().um_usdt_balance, Cash(9_899_549_500));
    assert_eq!(
        cm_only
            .accrue_subwallet_interest(
                24,
                &btc_marks,
                Cash(0),
                PmInterestBasis::IncludeUnrealizedUmPnl,
            )
            .unwrap(),
        Cash(0)
    );
    assert_subwallet_conservation(&cm_only);
}

#[test]
fn invalid_transfers_and_subwallet_interest_inputs_leave_state_unchanged() {
    let mut ledger = PmCarryLedger::new(Cash(30_000 * U), specs(), fees()).unwrap();
    enter(&mut ledger);
    let before = ledger.state().clone();

    assert_eq!(
        ledger.transfer_usdt_cm_to_um(Cash(0)),
        Err(PmAccountingError::InvalidTransferAmount)
    );
    assert_eq!(
        ledger.transfer_usdt_cm_to_um(Cash(-1)),
        Err(PmAccountingError::InvalidTransferAmount)
    );
    assert_eq!(
        ledger.transfer_usdt_um_to_cm(Cash(0)),
        Err(PmAccountingError::InvalidTransferAmount)
    );
    assert_eq!(
        ledger.transfer_usdt_um_to_cm(Cash(-10 * U)),
        Err(PmAccountingError::InvalidTransferAmount)
    );

    // Exceeding available CM balance fails cleanly.
    let too_much_cm = Cash(before.cm_usdt_balance.0 + 1);
    assert_eq!(
        ledger.transfer_usdt_cm_to_um(too_much_cm),
        Err(PmAccountingError::InsufficientSubwalletBalance)
    );
    // UM is negative (-5.2026), so any positive transfer out of UM fails cleanly.
    assert_eq!(
        ledger.transfer_usdt_um_to_cm(Cash(1)),
        Err(PmAccountingError::InsufficientSubwalletBalance)
    );

    // Negative UM threshold and missing marks fail without mutating state.
    let at_entry = entry_marks();
    assert_eq!(
        ledger.accrue_subwallet_interest(
            1,
            &at_entry,
            Cash(-1),
            PmInterestBasis::IncludeUnrealizedUmPnl,
        ),
        Err(PmAccountingError::InvalidConfig)
    );
    let partial = marks(&[(btc(), 100_000 * U, 100_050 * U)]);
    assert_eq!(
        ledger.accrue_subwallet_interest(
            0,
            &partial,
            Cash(0),
            PmInterestBasis::IncludeUnrealizedUmPnl,
        ),
        Err(PmAccountingError::MissingMark)
    );

    assert_eq!(ledger.state(), &before);

    // Negative CM balance also rejects any CM -> UM transfer, while 0-hour accrual
    // and spot-only um_effective_usdt (no open perp short) succeed cleanly.
    let mut negative_cm = PmCarryLedger::new(Cash(100 * U), specs(), fees()).unwrap();
    negative_cm
        .apply_spot_fill(&btc(), Side::Buy, qty(U / 100), price(100_000 * U), Cash(U))
        .unwrap();
    let neg_before = negative_cm.state().clone();
    assert_eq!(
        negative_cm.transfer_usdt_cm_to_um(Cash(1)),
        Err(PmAccountingError::InsufficientSubwalletBalance)
    );
    assert_eq!(
        negative_cm.um_effective_usdt(&PmMarks::new()).unwrap(),
        Cash(0)
    );
    assert_eq!(
        negative_cm
            .accrue_subwallet_interest(
                0,
                &PmMarks::new(),
                Cash(0),
                PmInterestBasis::IncludeUnrealizedUmPnl,
            )
            .unwrap(),
        Cash(0)
    );
    assert_eq!(negative_cm.state(), &neg_before);
}

#[test]
fn auto_repay_subwallets_clears_post_rally_realized_um_deficit_and_realized_wallet_basis_skips_unrealized(
) {
    let mut ledger = PmCarryLedger::new(Cash(30_600 * U), specs(), fees()).unwrap();
    enter(&mut ledger);
    let rally = marks(&[
        (btc(), 100_000 * U, 100_050 * U),
        (eth(), 4_000 * U, 4_002 * U),
        (sol(), 300 * U, 300 * U),
    ]);

    // While open in a +50% SOL rally: CM holds +4_574 USDT, UM holds -5.2026 USDT realized
    // fees and -3_996 USDT unrealized loss. Auto-repay sweeps 5.2026 USDT CM -> UM.
    let swept = ledger.auto_repay_subwallets().unwrap();
    assert_eq!(swept, Cash(520_260_000));
    assert_eq!(ledger.state().um_usdt_balance, Cash(0));
    assert_subwallet_conservation(&ledger);

    // RealizedWalletOnly charges zero on unrealized PnL; IncludeUnrealizedUmPnl charges on it.
    assert_eq!(
        ledger
            .accrue_subwallet_interest(24, &rally, Cash(0), PmInterestBasis::RealizedWalletOnly)
            .unwrap(),
        Cash(0)
    );
    assert!(
        ledger
            .accrue_subwallet_interest(1, &rally, Cash(0), PmInterestBasis::IncludeUnrealizedUmPnl,)
            .unwrap()
            .0
            > 0
    );

    // Close the rallied SOL position: perp realizes -4_000 USDT loss in UM while spot realizes
    // +12_000 USDT proceeds in CM. Auto-repay clears UM completely so flat cash pays 0 interest.
    ledger
        .apply_perp_fill(&sol(), Side::Buy, qty(40 * U), price(300 * U), Cash(0))
        .unwrap();
    ledger
        .apply_spot_fill(&sol(), Side::Sell, qty(40 * U), price(300 * U), Cash(0))
        .unwrap();
    assert!(ledger.state().um_usdt_balance.0 < 0);
    assert!(ledger.state().cm_usdt_balance.0 > 0);
    let post_close_sweep = ledger.auto_repay_subwallets().unwrap();
    assert!(post_close_sweep.0 > 0);
    assert_eq!(ledger.state().um_usdt_balance, Cash(0));
    assert_eq!(
        ledger
            .accrue_subwallet_interest(24, &rally, Cash(0), PmInterestBasis::RealizedWalletOnly,)
            .unwrap(),
        Cash(0)
    );
    assert_subwallet_conservation(&ledger);
}

#[test]
fn special_dividend_thirty_percent_withholding_settles_asymmetry_without_overflow() {
    let nvda = sym("NVDAUSDT");
    let equity_specs = BTreeMap::from([(
        nvda.clone(),
        PmSymbolSpec {
            symbol: nvda.clone(),
            collateral_ratio_bps: 5_500,
            maint_margin_bps: 500,
        },
    )]);
    let mut ledger = PmCarryLedger::new(Cash(20_000 * U), equity_specs, fees()).unwrap();
    let position_qty = qty(100 * U);
    let fill_px = price(100 * U);
    ledger
        .apply_spot_fill(&nvda, Side::Buy, position_qty, fill_px, Cash(0))
        .unwrap();
    ledger
        .apply_perp_fill(&nvda, Side::Sell, position_qty, fill_px, Cash(0))
        .unwrap();

    let cm_before = ledger.state().cm_usdt_balance;
    let um_before = ledger.state().um_usdt_balance;
    let total_before = ledger.state().usdt_balance;

    let settled = ledger
        .apply_special_dividend(&nvda, fill_px, Ratio::from_ticks(-1_000_000), 3_000)
        .unwrap();
    assert_eq!(settled.perp_cash, Cash(-100 * U));
    assert_eq!(settled.spot_cash, Cash(70 * U));
    assert_eq!(settled.withholding_drag, Cash(30 * U));
    assert_eq!(ledger.state().um_usdt_balance, Cash(um_before.0 - 100 * U));
    assert_eq!(ledger.state().cm_usdt_balance, Cash(cm_before.0 + 70 * U));
    assert_eq!(ledger.state().usdt_balance, Cash(total_before.0 - 30 * U));
    assert_eq!(ledger.state().positions[&nvda].funding_net, Cash(-30 * U));
    assert_subwallet_conservation(&ledger);

    let small = ledger
        .apply_special_dividend(&nvda, fill_px, Ratio::from_ticks(-64_104), 3_000)
        .unwrap();
    assert_eq!(small.perp_cash, Cash(-641_040_000));
    assert_eq!(small.spot_cash, Cash(448_728_000));
    assert_eq!(small.withholding_drag, Cash(192_312_000));
    assert_subwallet_conservation(&ledger);

    let snapshot = ledger.state().clone();
    assert_eq!(
        ledger.apply_special_dividend(&nvda, fill_px, Ratio::from_ticks(-64_104), 10_001),
        Err(PmAccountingError::InvalidConfig)
    );
    assert_eq!(ledger.state(), &snapshot);

    assert_eq!(
        ledger.apply_special_dividend(&nvda, price(i64::MAX), Ratio::from_ticks(i64::MIN), 3_000),
        Err(PmAccountingError::Overflow)
    );
    assert_eq!(ledger.state(), &snapshot);
}

#[test]
fn zero_price_is_rejected_on_fills_funding_and_marks_without_mutating_state() {
    let mut ledger = PmCarryLedger::new(Cash(30_000 * U), specs(), fees()).unwrap();
    enter(&mut ledger);
    let before = ledger.state().clone();
    let zero = price(0);

    assert_eq!(
        ledger.apply_spot_fill(&btc(), Side::Buy, qty(U / 10), zero, Cash(0)),
        Err(PmAccountingError::InvalidPrice)
    );
    assert_eq!(
        ledger.apply_perp_fill(&btc(), Side::Sell, qty(U / 10), zero, Cash(0)),
        Err(PmAccountingError::InvalidPrice)
    );
    assert_eq!(
        ledger.apply_funding(&btc(), zero, Ratio::from_ticks(10_000)),
        Err(PmAccountingError::InvalidPrice)
    );
    assert_eq!(
        ledger.apply_special_dividend(&btc(), zero, Ratio::from_ticks(-10_000), 3_000),
        Err(PmAccountingError::InvalidPrice)
    );

    let zero_spot_marks = marks(&[
        (btc(), 0, 100_000 * U),
        (eth(), 4_000 * U, 4_000 * U),
        (sol(), 200 * U, 200 * U),
    ]);
    let zero_perp_marks = marks(&[
        (btc(), 100_000 * U, 0),
        (eth(), 4_000 * U, 4_000 * U),
        (sol(), 200 * U, 200 * U),
    ]);
    assert_eq!(
        ledger.total_equity(&zero_spot_marks),
        Err(PmAccountingError::InvalidPrice)
    );
    assert_eq!(
        ledger.adjusted_equity(&zero_spot_marks),
        Err(PmAccountingError::InvalidPrice)
    );
    assert_eq!(
        ledger.total_maint_margin(&zero_perp_marks),
        Err(PmAccountingError::InvalidPrice)
    );
    assert_eq!(
        ledger.uni_mmr(&zero_perp_marks),
        Err(PmAccountingError::InvalidPrice)
    );
    assert_eq!(
        ledger.um_effective_usdt(&zero_perp_marks),
        Err(PmAccountingError::InvalidPrice)
    );
    assert_eq!(ledger.state(), &before);
}

#[test]
fn negative_cm_debt_requires_maint_margin_and_insolvent_account_never_gets_no_margin_required() {
    let mut ledger = PmCarryLedger::new(Cash(100 * U), specs(), fees()).unwrap();
    // Buy 0.01 BTC @ 100_000 (+ 1 USDT fee) -> cm_usdt_balance = -901 USDT, perp_short_qty = 0.
    ledger
        .apply_spot_fill(&btc(), Side::Buy, qty(U / 100), price(100_000 * U), Cash(U))
        .unwrap();
    assert_eq!(ledger.state().cm_usdt_balance, Cash(-901 * U));

    // Spot crashes to 10_000 -> spot value 100 USDT, adjusted = 95 - 901 = -806 USDT (insolvent!).
    let crash = marks(&[(btc(), 10_000 * U, 10_000 * U)]);
    let mm = ledger.total_maint_margin(&crash).unwrap();
    assert!(
        mm.0 > 0,
        "negative Cross Margin USDT debt must contribute maintenance margin, got {mm:?}"
    );
    assert_eq!(
        ledger.uni_mmr(&crash).unwrap(),
        PmMmr::RatioBps(0),
        "insolvent account with CM debt must report RatioBps(0), never NoMarginRequired"
    );

    // Flat account with realized negative UM debt (insolvent, zero positions) also must not
    // report NoMarginRequired.
    let mut flat_insolvent = PmCarryLedger::new(Cash(100 * U), specs(), fees()).unwrap();
    flat_insolvent
        .apply_perp_fill(
            &btc(),
            Side::Sell,
            qty(U / 100),
            price(100_000 * U),
            Cash(0),
        )
        .unwrap();
    flat_insolvent
        .apply_perp_fill(&btc(), Side::Buy, qty(U / 100), price(200_000 * U), Cash(0))
        .unwrap();
    assert_eq!(flat_insolvent.state().usdt_balance, Cash(-900 * U));
    assert_eq!(
        flat_insolvent.uni_mmr(&PmMarks::new()).unwrap(),
        PmMmr::RatioBps(0)
    );
}
