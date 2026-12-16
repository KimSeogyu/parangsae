use parangsae_core::{Qty, Symbol};
use parangsae_risk::pm_gate::*;
use parangsae_risk::{HaltEpoch, Mono};

const EQUITY: i64 = 100_000;
const SAFE_MMR: u64 = 40_000;

fn limits() -> PmRiskLimits {
    PmRiskLimits {
        uni_mmr_delever_bps: 25_000,
        uni_mmr_emergency_bps: 18_000,
        drawdown_delever_bps: 400,
        drawdown_emergency_bps: 600,
        max_symbol_weight_bps: 4_000,
        min_usdt_buffer_bps: 1_000,
        max_slice_notional_ticks: 5_000,
    }
}

fn gate() -> PmRiskGate {
    PmRiskGate::new(limits(), EQUITY).unwrap()
}

fn snap(now: u64, equity: i64, mmr: Option<u64>) -> PmPortfolioSnapshot {
    PmPortfolioSnapshot {
        equity_ticks: equity,
        uni_mmr_bps: mmr,
        usdt_buffer_bps: 1_500,
        symbol_notional_share_bps: 2_000,
        now: Mono::from_micros(now),
    }
}

fn safe(now: u64) -> PmPortfolioSnapshot {
    snap(now, EQUITY, Some(SAFE_MMR))
}

fn req(intent: PmSliceIntent, notional: i64, now: u64) -> PmSliceRequest {
    PmSliceRequest {
        symbol: Symbol::new("ETHUSDT").unwrap(),
        intent,
        qty: Qty::from_ticks(10).unwrap(),
        notional_ticks: notional,
        now: Mono::from_micros(now),
    }
}

fn open(now: u64) -> PmSliceRequest {
    req(PmSliceIntent::OpenCarry, 1_000, now)
}

fn assert_unwinds_dispatch(gate: &mut PmRiskGate, now: u64, at: &PmPortfolioSnapshot) {
    for intent in [PmSliceIntent::ReduceCarry, PmSliceIntent::AutoFlattenPerp] {
        let approval = gate.request_slice(req(intent, 1_000, now), at).unwrap();
        let spent = gate
            .consume_for_dispatch(approval, Mono::from_micros(now))
            .unwrap();
        assert_eq!(spent.request.intent, intent);
        assert_eq!(spent.epoch, gate.halt_epoch());
    }
}

#[test]
fn normal_gate_dispatches_an_open_slice_once() {
    let mut gate = gate();
    let approval = gate.request_slice(open(10), &safe(10)).unwrap();
    assert_eq!(approval.halt_epoch(), HaltEpoch::ZERO);
    let spent = gate
        .consume_for_dispatch(approval, Mono::from_micros(11))
        .unwrap();
    assert_eq!(spent.approved_at, Mono::from_micros(10));
    assert_eq!(spent.consumed_at, Mono::from_micros(11));
}

#[test]
fn uni_mmr_at_delever_line_blocks_open_and_permits_unwinds() {
    let mut gate = gate();
    let at = snap(10, EQUITY, Some(25_000));
    assert_eq!(gate.observe_snapshot(&at), Ok(PmRiskMode::DeleverOnly));
    assert_eq!(
        gate.request_slice(open(10), &at).unwrap_err(),
        PmRiskError::ModeBlocksOpen(PmRiskMode::DeleverOnly)
    );
    assert_unwinds_dispatch(&mut gate, 10, &at);
    assert_eq!(gate.halt_epoch(), HaltEpoch::ZERO);
}

#[test]
fn delever_mode_stays_latched_until_operator_reset() {
    let mut gate = gate();
    gate.observe_snapshot(&snap(10, EQUITY, Some(24_000)))
        .unwrap();
    assert_eq!(
        gate.observe_snapshot(&safe(20)),
        Ok(PmRiskMode::DeleverOnly)
    );
    gate.operator_reset(&safe(30)).unwrap();
    assert_eq!(gate.mode(), PmRiskMode::Normal);
    assert!(gate.request_slice(open(40), &safe(40)).is_ok());
}

#[test]
fn four_percent_drawdown_enters_delever_only() {
    let mut gate = gate();
    let at = snap(10, 96_000, Some(SAFE_MMR));
    assert_eq!(gate.observe_snapshot(&at), Ok(PmRiskMode::DeleverOnly));
    assert_unwinds_dispatch(&mut gate, 10, &at);
}

#[test]
fn open_approval_cannot_dispatch_after_mode_leaves_normal() {
    let mut gate = gate();
    let approval = gate.request_slice(open(10), &safe(10)).unwrap();
    gate.observe_snapshot(&snap(20, EQUITY, Some(24_000)))
        .unwrap();
    assert_eq!(
        gate.consume_for_dispatch(approval, Mono::from_micros(20))
            .unwrap_err(),
        PmRiskError::ModeBlocksOpen(PmRiskMode::DeleverOnly)
    );
}

#[test]
fn uni_mmr_emergency_fences_pre_halt_approvals_even_after_reset() {
    let mut gate = gate();
    let pre_halt = gate.request_slice(open(10), &safe(10)).unwrap();
    let at = snap(20, EQUITY, Some(18_000));
    assert_eq!(
        gate.observe_snapshot(&at),
        Ok(PmRiskMode::Halted(PmHaltCause::UniMmrEmergency))
    );
    assert_eq!(gate.halt_epoch(), HaltEpoch::ZERO.checked_next().unwrap());
    assert_eq!(
        gate.request_slice(open(20), &at).unwrap_err(),
        PmRiskError::ModeBlocksOpen(PmRiskMode::Halted(PmHaltCause::UniMmrEmergency))
    );
    assert_unwinds_dispatch(&mut gate, 20, &at);
    assert_eq!(gate.operator_reset(&at), Err(PmRiskError::ResetUnsafe));
    gate.operator_reset(&safe(30)).unwrap();
    assert_eq!(gate.mode(), PmRiskMode::Normal);
    assert_eq!(
        gate.consume_for_dispatch(pre_halt, Mono::from_micros(30))
            .unwrap_err(),
        PmRiskError::EpochMismatch
    );
}

#[test]
fn six_percent_drawdown_halts_and_reset_rebases_the_peak() {
    let mut gate = gate();
    let peak = snap(5, 110_000, Some(SAFE_MMR));
    let pre_halt = gate
        .request_slice(req(PmSliceIntent::ReduceCarry, 1_000, 6), &peak)
        .unwrap();
    assert_eq!(pre_halt.halt_epoch(), HaltEpoch::ZERO);
    let at = snap(10, 103_400, Some(SAFE_MMR));
    assert_eq!(
        gate.observe_snapshot(&at),
        Ok(PmRiskMode::Halted(PmHaltCause::DrawdownEmergency))
    );
    assert_eq!(gate.peak_equity_ticks(), 110_000);
    assert!(gate.request_slice(open(10), &at).is_err());
    gate.operator_reset(&at).unwrap();
    assert_eq!(gate.peak_equity_ticks(), 103_400);
    assert_eq!(gate.mode(), PmRiskMode::Normal);
    assert_eq!(
        gate.consume_for_dispatch(pre_halt, Mono::from_micros(20))
            .unwrap_err(),
        PmRiskError::EpochMismatch
    );
    assert!(gate.request_slice(open(20), &at_time(at, 20)).is_ok());
}

fn at_time(mut snap: PmPortfolioSnapshot, now: u64) -> PmPortfolioSnapshot {
    snap.now = Mono::from_micros(now);
    snap
}

#[test]
fn fractional_drawdown_breach_rounds_toward_the_halt() {
    let mut gate = gate();
    assert_eq!(
        gate.observe_snapshot(&snap(10, 94_001, Some(SAFE_MMR))),
        Ok(PmRiskMode::Halted(PmHaltCause::DrawdownEmergency))
    );
}

#[test]
fn halt_persists_through_safe_snapshots() {
    let mut gate = gate();
    gate.observe_snapshot(&snap(10, EQUITY, Some(17_000)))
        .unwrap();
    let epoch = gate.halt_epoch();
    assert_eq!(
        gate.observe_snapshot(&safe(20)),
        Ok(PmRiskMode::Halted(PmHaltCause::UniMmrEmergency))
    );
    assert_eq!(gate.halt_epoch(), epoch);
}

#[test]
fn manual_latches_bump_the_epoch_every_time_and_keep_unwinds_open() {
    let mut gate = gate();
    let first = gate.latch_halt(PmHaltCause::ManualKill);
    let second = gate.latch_halt(PmHaltCause::ExternalWatchdog);
    assert!(second > first && first > HaltEpoch::ZERO);
    assert_eq!(gate.mode(), PmRiskMode::Halted(PmHaltCause::ManualKill));
    assert_unwinds_dispatch(&mut gate, 10, &safe(10));
}

#[test]
fn concentration_cap_blocks_open() {
    let mut gate = gate();
    let mut at = safe(10);
    at.symbol_notional_share_bps = 4_001;
    assert_eq!(
        gate.request_slice(open(10), &at).unwrap_err(),
        PmRiskError::ConcentrationLimit
    );
    at.symbol_notional_share_bps = 4_000;
    assert!(gate.request_slice(open(10), &at).is_ok());
}

#[test]
fn low_usdt_buffer_blocks_open() {
    let mut gate = gate();
    let mut at = safe(10);
    at.usdt_buffer_bps = 999;
    assert_eq!(
        gate.request_slice(open(10), &at).unwrap_err(),
        PmRiskError::UsdtBufferLow
    );
    at.usdt_buffer_bps = 1_000;
    assert!(gate.request_slice(open(10), &at).is_ok());
}

#[test]
fn slice_notional_cap_blocks_open() {
    let mut gate = gate();
    assert_eq!(
        gate.request_slice(req(PmSliceIntent::OpenCarry, 5_001, 10), &safe(10))
            .unwrap_err(),
        PmRiskError::SliceNotionalLimit
    );
    assert_eq!(
        gate.request_slice(req(PmSliceIntent::OpenCarry, 0, 10), &safe(10))
            .unwrap_err(),
        PmRiskError::InvalidNotional
    );
    assert!(gate
        .request_slice(req(PmSliceIntent::OpenCarry, 5_000, 10), &safe(10))
        .is_ok());
}

#[test]
fn zero_quantity_is_refused_for_every_intent() {
    let mut gate = gate();
    for intent in [
        PmSliceIntent::OpenCarry,
        PmSliceIntent::ReduceCarry,
        PmSliceIntent::AutoFlattenPerp,
    ] {
        let mut zero = req(intent, 1_000, 10);
        zero.qty = Qty::from_ticks(0).unwrap();
        assert_eq!(
            gate.request_slice(zero, &safe(10)).unwrap_err(),
            PmRiskError::InvalidQuantity
        );
    }
}

#[test]
fn foreign_gate_token_is_rejected() {
    let mut issuer = gate();
    let mut other = gate();
    let approval = issuer.request_slice(open(10), &safe(10)).unwrap();
    assert_eq!(
        other
            .consume_for_dispatch(approval, Mono::from_micros(10))
            .unwrap_err(),
        PmRiskError::ForeignApproval
    );
}

#[test]
fn clock_going_backwards_is_refused() {
    let mut gate = gate();
    gate.observe_snapshot(&safe(20)).unwrap();
    assert_eq!(
        gate.observe_snapshot(&safe(19)),
        Err(PmRiskError::ClockWentBackwards)
    );
    let approval = gate.request_slice(open(30), &safe(30)).unwrap();
    assert_eq!(
        gate.consume_for_dispatch(approval, Mono::from_micros(29))
            .unwrap_err(),
        PmRiskError::ClockWentBackwards
    );
}

#[test]
fn absent_uni_mmr_means_no_margin_requirement() {
    let mut gate = gate();
    assert_eq!(
        gate.observe_snapshot(&snap(10, EQUITY, None)),
        Ok(PmRiskMode::Normal)
    );
}

#[test]
fn misordered_or_empty_limits_are_refused() {
    let cases: [fn(&mut PmRiskLimits); 5] = [
        |l| l.uni_mmr_emergency_bps = l.uni_mmr_delever_bps,
        |l| l.drawdown_emergency_bps = l.drawdown_delever_bps,
        |l| l.max_slice_notional_ticks = 0,
        |l| l.max_symbol_weight_bps = 10_001,
        |l| l.drawdown_emergency_bps = 10_001,
    ];
    for break_limits in cases {
        let mut bad = limits();
        break_limits(&mut bad);
        assert_eq!(
            PmRiskGate::new(bad, EQUITY).unwrap_err(),
            PmRiskError::InvalidLimits
        );
    }
    assert_eq!(
        PmRiskGate::new(limits(), 0).unwrap_err(),
        PmRiskError::InvalidEquity
    );
}
