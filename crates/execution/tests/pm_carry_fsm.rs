//! Behavior of the two-leg PM carry slice FSM bound to the risk gate,
//! ledger, and universe. Every test drives the public engine API with an
//! injected clock and checks the orders it asks for.

use std::collections::BTreeMap;

use parangsae_core::pm_universe::{PmSymbolRule, PmUniverse};
use parangsae_core::{Price, Qty, Ratio, Side, Symbol};
use parangsae_execution::pm_carry::{
    CarryIntent, HedgePolicy, PhaseTag, PmCarryEngine, PmExecAction, PmExecError, PmTraceEvent,
    SlicePhase,
};
use parangsae_execution::Mono;
use parangsae_risk::pm_gate::{PmHaltCause, PmRiskError, PmRiskGate, PmRiskLimits, PmRiskMode};
use parangsae_sim::pm_carry::{PmCarryLedger, PmFeeSchedule, PmMarks, PmSymbolSpec};
use parangsae_sim::{Cash, FeeBps};

const SCALE_I64: i64 = 100_000_000;
const BTC_PRICE: i64 = 50_000;

fn btc() -> Symbol {
    Symbol::new("BTCUSDT").unwrap()
}
fn usdt(whole: i64) -> i64 {
    whole * SCALE_I64
}
fn price(whole: i64) -> Price {
    Price::from_ticks(usdt(whole)).unwrap()
}
/// Thousandths of one coin.
fn milli(n: i64) -> Qty {
    Qty::from_ticks(n * 100_000).unwrap()
}
fn zero() -> Qty {
    Qty::from_ticks(0).unwrap()
}
fn at(ms: u64) -> Mono {
    Mono::from_micros(ms * 1_000)
}
fn fee() -> Cash {
    Cash(0)
}

fn limits() -> PmRiskLimits {
    PmRiskLimits {
        uni_mmr_delever_bps: 25_000,
        uni_mmr_emergency_bps: 18_000,
        drawdown_delever_bps: 400,
        drawdown_emergency_bps: 600,
        max_symbol_weight_bps: 4_000,
        min_usdt_buffer_bps: 1_000,
        max_slice_notional_ticks: usdt(2_500),
    }
}

/// BTC only, 20_000 USDT. `margin` overrides `(collateral_bps, maint_bps)`
/// so a test can reach the `uniMMR` lines with a small position.
fn engine_with(margin: Option<(u32, u32)>) -> PmCarryEngine {
    let defaults = PmUniverse::default_large_cap_whitelist().unwrap();
    let mut rule: PmSymbolRule = defaults.rule(&btc()).unwrap().clone();
    if let Some((collateral, maint)) = margin {
        rule.collateral_ratio_bps = collateral;
        rule.maint_margin_bps = maint;
    }
    let spec = PmSymbolSpec {
        symbol: btc(),
        collateral_ratio_bps: rule.collateral_ratio_bps,
        maint_margin_bps: rule.maint_margin_bps,
    };
    let fees = PmFeeSchedule {
        spot_taker_bps: FeeBps(0),
        perp_maker_bps: FeeBps(0),
        perp_taker_bps: FeeBps(0),
        negative_usdt_hourly_rate: Ratio::from_ticks(500),
    };
    let ledger =
        PmCarryLedger::new(Cash(usdt(20_000)), BTreeMap::from([(btc(), spec)]), fees).unwrap();
    let gate = PmRiskGate::new(limits(), usdt(20_000)).unwrap();
    let universe = PmUniverse::new([rule]).unwrap();
    let marks: PmMarks = BTreeMap::from([(btc(), (price(BTC_PRICE), price(BTC_PRICE)))]);
    PmCarryEngine::new(
        HedgePolicy::default(),
        BTreeMap::from([(btc(), milli(40))]),
        ledger,
        gate,
        universe,
        marks,
        at(0),
    )
    .unwrap()
}

fn engine() -> PmCarryEngine {
    engine_with(None)
}

fn dispatch(
    engine: &mut PmCarryEngine,
    intent: CarryIntent,
    qty: Qty,
    now: Mono,
) -> Result<Vec<PmExecAction>, PmExecError> {
    engine.on_tick(now)?;
    let prepared = engine.prepare_slice(&btc(), intent, qty, price(BTC_PRICE))?;
    engine.dispatch_slice(prepared)
}

fn spot_ioc(side: Side, qty: Qty) -> impl Fn(&PmExecAction) -> bool {
    move |action| matches!(action, PmExecAction::SubmitSpotIoc { side: s, qty: q, .. } if *s == side && *q == qty)
}

fn phase(engine: &PmCarryEngine) -> PhaseTag {
    engine.phase(&btc()).unwrap().tag()
}

/// Opens and hedges one full slice of `qty` starting at `now`.
fn open_full(engine: &mut PmCarryEngine, qty: Qty, now: Mono) {
    dispatch(engine, CarryIntent::OpenCarry, qty, now).unwrap();
    let px = price(BTC_PRICE);
    engine.on_perp_fill(&btc(), qty, px, fee(), now).unwrap();
    engine
        .on_spot_ioc_report(&btc(), qty, px, fee(), now)
        .unwrap();
    assert_eq!(phase(engine), PhaseTag::Completed);
}

/// Fills an open slice in full and misses the first spot IOC.
fn fill_then_miss_once(engine: &mut PmCarryEngine) -> Vec<PmExecAction> {
    dispatch(engine, CarryIntent::OpenCarry, milli(40), at(0)).unwrap();
    let px = price(BTC_PRICE);
    engine
        .on_perp_fill(&btc(), milli(40), px, fee(), at(1_000))
        .unwrap();
    engine
        .on_spot_ioc_report(&btc(), zero(), px, fee(), at(1_100))
        .unwrap()
}

#[test]
fn open_carry_hedges_a_perp_maker_fill_with_a_spot_ioc() {
    let mut engine = engine();
    let actions = dispatch(&mut engine, CarryIntent::OpenCarry, milli(40), at(0)).unwrap();
    assert!(matches!(
        &actions[..],
        [PmExecAction::SubmitPerpMaker {
            side: Side::Sell,
            qty,
            limit_price,
            reduce_only: false,
            ..
        }] if *qty == milli(40) && *limit_price == price(BTC_PRICE)
    ));
    assert_eq!(phase(&engine), PhaseTag::PerpMakerWorking);

    let px = price(BTC_PRICE);
    let actions = engine
        .on_perp_fill(&btc(), milli(40), px, fee(), at(10))
        .unwrap();
    assert!(actions.iter().any(spot_ioc(Side::Buy, milli(40))));
    assert_eq!(engine.unhedged_qty(&btc()), milli(40).ticks());

    let actions = engine
        .on_spot_ioc_report(&btc(), milli(40), px, fee(), at(20))
        .unwrap();
    assert!(actions.is_empty());
    assert_eq!(phase(&engine), PhaseTag::Completed);
    assert_eq!(engine.unhedged_qty(&btc()), 0);
    let pos = engine.ledger().state().positions[&btc()];
    assert_eq!(pos.spot_qty, milli(40));
    assert_eq!(pos.perp_short_qty, milli(40));
}

#[test]
fn partial_perp_fills_are_each_matched_by_a_spot_hedge() {
    let mut engine = engine();
    dispatch(&mut engine, CarryIntent::OpenCarry, milli(40), at(0)).unwrap();
    let px = price(BTC_PRICE);

    let actions = engine
        .on_perp_fill(&btc(), milli(10), px, fee(), at(10))
        .unwrap();
    assert!(actions.iter().any(spot_ioc(Side::Buy, milli(10))));
    // A second fill while the IOC is in flight waits for its report.
    let actions = engine
        .on_perp_fill(&btc(), milli(5), px, fee(), at(15))
        .unwrap();
    assert!(actions.is_empty());
    assert_eq!(engine.unhedged_qty(&btc()), milli(15).ticks());

    let actions = engine
        .on_spot_ioc_report(&btc(), milli(10), px, fee(), at(20))
        .unwrap();
    assert!(actions.iter().any(spot_ioc(Side::Buy, milli(5))));
    assert_eq!(engine.phase(&btc()).unwrap().retries_used(), 0);
    engine
        .on_spot_ioc_report(&btc(), milli(5), px, fee(), at(25))
        .unwrap();
    assert!(matches!(
        engine.phase(&btc()),
        Some(SlicePhase::PerpMakerWorking { filled_perp_qty, .. }) if *filled_perp_qty == milli(15)
    ));

    let actions = engine
        .on_perp_fill(&btc(), milli(25), px, fee(), at(30))
        .unwrap();
    assert!(actions.iter().any(spot_ioc(Side::Buy, milli(25))));
    engine
        .on_spot_ioc_report(&btc(), milli(25), px, fee(), at(40))
        .unwrap();
    assert_eq!(phase(&engine), PhaseTag::Completed);
    let pos = engine.ledger().state().positions[&btc()];
    assert_eq!(pos.spot_qty, pos.perp_short_qty);
}

#[test]
fn a_transient_spot_failure_recovers_on_the_second_retry() {
    let mut engine = engine();
    let actions = fill_then_miss_once(&mut engine);
    assert!(actions.iter().any(spot_ioc(Side::Buy, milli(40))));
    assert_eq!(engine.phase(&btc()).unwrap().retries_used(), 1);

    let px = price(BTC_PRICE);
    let actions = engine
        .on_spot_ioc_report(&btc(), zero(), px, fee(), at(1_200))
        .unwrap();
    assert!(actions.iter().any(spot_ioc(Side::Buy, milli(40))));
    assert_eq!(engine.phase(&btc()).unwrap().retries_used(), 2);

    let actions = engine
        .on_spot_ioc_report(&btc(), milli(40), px, fee(), at(1_300))
        .unwrap();
    assert!(actions.is_empty());
    assert_eq!(phase(&engine), PhaseTag::Completed);
    assert_eq!(engine.risk_mode(), PmRiskMode::Normal);
    assert_eq!(engine.halt_epoch().get(), 0);
}

#[test]
fn retry_exhaustion_auto_flattens_the_perp_and_latches_a_halt() {
    let mut engine = engine();
    fill_then_miss_once(&mut engine);
    let px = price(BTC_PRICE);
    for (ms, expected_retries) in [(1_200, 2), (1_300, 3)] {
        engine
            .on_spot_ioc_report(&btc(), zero(), px, fee(), at(ms))
            .unwrap();
        assert_eq!(
            engine.phase(&btc()).unwrap().retries_used(),
            expected_retries
        );
    }
    let actions = engine
        .on_spot_ioc_report(&btc(), zero(), px, fee(), at(1_400))
        .unwrap();

    let cancel = actions
        .iter()
        .position(|a| *a == PmExecAction::CancelAllOpen)
        .expect("CancelAllOpen");
    let flatten = actions
        .iter()
        .position(|a| {
            matches!(a, PmExecAction::SubmitPerpMarketAutoFlatten { side: Side::Buy, qty, .. } if *qty == milli(40))
        })
        .expect("auto-flatten");
    assert!(cancel < flatten);
    assert_eq!(
        engine.risk_mode(),
        PmRiskMode::Halted(PmHaltCause::HedgeRetryExhausted)
    );
    assert_eq!(engine.halt_epoch().get(), 1);
    assert_eq!(phase(&engine), PhaseTag::AutoFlatteningPerp);
    assert_eq!(engine.unhedged_qty(&btc()), milli(40).ticks());

    engine
        .on_flatten_fill(&btc(), milli(40), px, fee(), at(1_500))
        .unwrap();
    assert!(matches!(
        engine.phase(&btc()),
        Some(SlicePhase::FlattenedAndHalted {
            cause: PmHaltCause::HedgeRetryExhausted
        })
    ));
    assert_eq!(engine.unhedged_qty(&btc()), 0);
    assert_eq!(
        engine.ledger().state().positions[&btc()].perp_short_qty,
        zero()
    );
    // The halt blocks new opens until an operator reset.
    let refused = dispatch(&mut engine, CarryIntent::OpenCarry, milli(40), at(1_600));
    assert!(matches!(
        refused,
        Err(PmExecError::Risk(PmRiskError::ModeBlocksOpen(_)))
    ));
}

#[test]
fn the_three_second_window_closes_the_hedge_even_with_retries_left() {
    let mut engine = engine();
    fill_then_miss_once(&mut engine);
    // first fill at 1_000 ms: exactly 3 s later the window is still open.
    let actions = engine.on_tick(at(4_000)).unwrap();
    assert!(actions.is_empty());
    assert_eq!(phase(&engine), PhaseTag::AwaitingSpotHedge);

    let actions = engine.on_tick(Mono::from_micros(4_000_001)).unwrap();
    assert!(actions.contains(&PmExecAction::CancelAllOpen));
    assert!(actions.iter().any(|a| matches!(
        a,
        PmExecAction::SubmitPerpMarketAutoFlatten { side: Side::Buy, qty, .. } if *qty == milli(40)
    )));
    assert_eq!(phase(&engine), PhaseTag::AutoFlatteningPerp);
    assert_eq!(
        engine.risk_mode(),
        PmRiskMode::Halted(PmHaltCause::HedgeRetryExhausted)
    );
    assert_eq!(engine.halt_epoch().get(), 1);
}

#[test]
fn the_window_runs_from_the_oldest_unhedged_fill() {
    let mut engine = engine();
    dispatch(&mut engine, CarryIntent::OpenCarry, milli(40), at(0)).unwrap();
    let px = price(BTC_PRICE);
    engine
        .on_perp_fill(&btc(), milli(10), px, fee(), at(0))
        .unwrap();
    engine
        .on_perp_fill(&btc(), milli(5), px, fee(), at(2_900))
        .unwrap();
    // The first IOC covers the first fill; the later fill starts a new window.
    let actions = engine
        .on_spot_ioc_report(&btc(), milli(10), px, fee(), at(2_950))
        .unwrap();
    assert!(actions.iter().any(spot_ioc(Side::Buy, milli(5))));
    assert!(engine.on_tick(at(5_900)).unwrap().is_empty());
    assert_eq!(phase(&engine), PhaseTag::AwaitingSpotHedge);

    let actions = engine.on_tick(at(5_901)).unwrap();
    assert!(actions.iter().any(|a| matches!(
        a,
        PmExecAction::SubmitPerpMarketAutoFlatten { qty, .. } if *qty == milli(5)
    )));
    assert_eq!(engine.unhedged_qty(&btc()), milli(5).ticks());
}

#[test]
fn an_approval_from_before_a_halt_is_void_after_operator_reset() {
    let mut engine = engine();
    let stale = engine
        .prepare_slice(&btc(), CarryIntent::OpenCarry, milli(40), price(BTC_PRICE))
        .unwrap();
    engine.on_watchdog_timeout(at(10)).unwrap();
    engine.operator_reset(at(20)).unwrap();
    assert_eq!(engine.risk_mode(), PmRiskMode::Normal);

    let refused = engine.dispatch_slice(stale);
    assert_eq!(refused, Err(PmExecError::Risk(PmRiskError::EpochMismatch)));
    assert_eq!(phase(&engine), PhaseTag::Idle);
    // A fresh approval under the new epoch dispatches.
    dispatch(&mut engine, CarryIntent::OpenCarry, milli(40), at(40)).unwrap();
    assert_eq!(phase(&engine), PhaseTag::PerpMakerWorking);
}

#[test]
fn uni_mmr_at_the_delever_line_blocks_opens_but_allows_reduces() {
    // 50% collateral and 90% maintenance put a 6_000 USDT carry near 3.15x.
    let mut engine = engine_with(Some((5_000, 9_000)));
    for (i, ms) in [0, 100, 200].into_iter().enumerate() {
        open_full(&mut engine, milli(40), at(ms));
        assert_eq!(engine.risk_mode(), PmRiskMode::Normal, "slice {i}");
    }
    let mmr = engine.last_snapshot().uni_mmr_bps.unwrap();
    assert!(mmr > 25_000, "start uniMMR {mmr}");

    // A 24% rally cuts adjusted equity and raises maintenance margin.
    let rally = price(62_000);
    let actions = engine.on_mark(&btc(), rally, rally, at(300)).unwrap();
    let mmr = engine.last_snapshot().uni_mmr_bps.unwrap();
    assert!((18_001..=25_000).contains(&mmr), "rally uniMMR {mmr}");
    assert_eq!(engine.risk_mode(), PmRiskMode::DeleverOnly);
    assert!(actions.contains(&PmExecAction::CancelAllOpen));

    let refused = engine.prepare_slice(&btc(), CarryIntent::OpenCarry, milli(10), rally);
    assert!(matches!(
        refused,
        Err(PmExecError::Risk(PmRiskError::ModeBlocksOpen(
            PmRiskMode::DeleverOnly
        )))
    ));
    let prepared = engine
        .prepare_slice(&btc(), CarryIntent::ReduceCarry, milli(40), rally)
        .unwrap();
    let actions = engine.dispatch_slice(prepared).unwrap();
    assert!(matches!(
        &actions[..],
        [PmExecAction::SubmitPerpMaker {
            side: Side::Buy,
            reduce_only: true,
            ..
        }]
    ));
    engine
        .on_perp_fill(&btc(), milli(40), rally, fee(), at(410))
        .unwrap();
    let actions = engine
        .on_spot_ioc_report(&btc(), milli(40), rally, fee(), at(420))
        .unwrap();
    assert!(actions.is_empty());
    assert_eq!(phase(&engine), PhaseTag::Completed);
    let pos = engine.ledger().state().positions[&btc()];
    assert_eq!(pos.spot_qty, milli(80));
    assert_eq!(pos.perp_short_qty, milli(80));
}

#[test]
fn uni_mmr_at_the_emergency_line_cancels_all_and_halts() {
    let mut engine = engine_with(Some((5_000, 9_000)));
    for ms in [0, 100, 200] {
        open_full(&mut engine, milli(40), at(ms));
    }
    // A resting maker must be canceled by the emergency.
    dispatch(&mut engine, CarryIntent::OpenCarry, milli(10), at(250)).unwrap();
    let crash = price(80_000);
    let actions = engine.on_mark(&btc(), crash, crash, at(300)).unwrap();
    let mmr = engine.last_snapshot().uni_mmr_bps.unwrap();
    assert!(mmr <= 18_000, "uniMMR {mmr}");
    assert_eq!(actions, vec![PmExecAction::CancelAllOpen]);
    assert_eq!(
        engine.risk_mode(),
        PmRiskMode::Halted(PmHaltCause::UniMmrEmergency)
    );
    assert_eq!(phase(&engine), PhaseTag::Canceled);
    let refused = dispatch(&mut engine, CarryIntent::OpenCarry, milli(10), at(400));
    assert!(matches!(
        refused,
        Err(PmExecError::Risk(PmRiskError::ModeBlocksOpen(_)))
    ));
}

#[test]
fn a_six_percent_drawdown_cancels_all_and_halts() {
    let mut engine = engine();
    for ms in [0, 100, 200] {
        open_full(&mut engine, milli(40), at(ms));
    }
    let start = engine.last_snapshot().equity_ticks;
    // The perp mark alone rises 21%: the 6_000 USDT short loses 1_260 USDT.
    let actions = engine
        .on_mark(&btc(), price(BTC_PRICE), price(60_500), at(300))
        .unwrap();
    let equity = engine.last_snapshot().equity_ticks;
    let drawdown_bps = (start - equity) * 10_000 / start;
    assert!(drawdown_bps >= 600, "drawdown {drawdown_bps} bps");
    assert_eq!(actions, vec![PmExecAction::CancelAllOpen]);
    assert_eq!(
        engine.risk_mode(),
        PmRiskMode::Halted(PmHaltCause::DrawdownEmergency)
    );
}

#[test]
fn watchdog_timeout_cancels_all_and_halts() {
    let mut engine = engine();
    dispatch(&mut engine, CarryIntent::OpenCarry, milli(40), at(0)).unwrap();
    let actions = engine.on_watchdog_timeout(at(10)).unwrap();
    assert_eq!(actions, vec![PmExecAction::CancelAllOpen]);
    assert_eq!(
        engine.risk_mode(),
        PmRiskMode::Halted(PmHaltCause::ExternalWatchdog)
    );
    assert_eq!(engine.halt_epoch().get(), 1);
    assert_eq!(phase(&engine), PhaseTag::Canceled);
}

#[test]
fn one_symbol_never_holds_two_active_slices_or_an_oversized_slice() {
    let mut engine = engine();
    let first = engine
        .prepare_slice(&btc(), CarryIntent::OpenCarry, milli(20), price(BTC_PRICE))
        .unwrap();
    let second = engine
        .prepare_slice(&btc(), CarryIntent::OpenCarry, milli(20), price(BTC_PRICE))
        .unwrap();
    engine.dispatch_slice(first).unwrap();
    assert_eq!(engine.dispatch_slice(second), Err(PmExecError::SliceActive));
    assert_eq!(
        engine
            .prepare_slice(&btc(), CarryIntent::OpenCarry, milli(10), price(BTC_PRICE))
            .unwrap_err(),
        PmExecError::SliceActive
    );
    let px = price(BTC_PRICE);
    assert_eq!(
        engine.on_perp_fill(&btc(), milli(21), px, fee(), at(4)),
        Err(PmExecError::OverFill)
    );
    engine.on_maker_canceled(&btc(), at(5)).unwrap();
    assert_eq!(phase(&engine), PhaseTag::Canceled);
    assert_eq!(
        engine
            .prepare_slice(&btc(), CarryIntent::OpenCarry, milli(41), px)
            .unwrap_err(),
        PmExecError::SliceQtyLimit
    );
    assert_eq!(
        engine
            .prepare_slice(&btc(), CarryIntent::ReduceCarry, milli(10), px)
            .unwrap_err(),
        PmExecError::InsufficientPosition
    );
}

#[test]
fn the_trace_exports_one_parseable_record_per_line() {
    let mut engine = engine();
    fill_then_miss_once(&mut engine);
    engine.on_tick(at(5_000)).unwrap();
    let jsonl = engine.export_trace_jsonl().unwrap();
    assert!(jsonl.ends_with('\n'));
    let parsed: Vec<PmTraceEvent> = jsonl
        .lines()
        .map(|line| serde_json::from_str(line).unwrap())
        .collect();
    assert_eq!(parsed, engine.trace());
    for (i, event) in parsed.iter().enumerate() {
        assert_eq!(event.step, i as u64);
        assert_eq!(event.symbol, "BTCUSDT");
    }
    let first: serde_json::Value = serde_json::from_str(jsonl.lines().next().unwrap()).unwrap();
    let keys: Vec<&str> = first
        .as_object()
        .unwrap()
        .keys()
        .map(String::as_str)
        .collect();
    for key in [
        "step",
        "symbol",
        "action",
        "phase",
        "risk_mode",
        "halt_epoch",
        "unhedged_qty",
        "retries_used",
    ] {
        assert!(keys.contains(&key), "missing {key}");
    }
    let last = parsed.last().unwrap();
    assert_eq!(last.phase, PhaseTag::AutoFlatteningPerp);
    assert_eq!(last.halt_epoch, 1);
    assert_eq!(last.unhedged_qty, milli(40).ticks());
}
