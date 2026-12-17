#![forbid(unsafe_code)]
#![deny(clippy::float_arithmetic)]
#![deny(clippy::cast_precision_loss)]
#![deny(clippy::unwrap_used)]

use std::collections::BTreeMap;

use parangsae_core::{
    Amount, AvailableTs, DecisionTime, EventTs, Observation, Price, Qty, ReceivedTs, Side, Symbol,
    Timestamps, UtcMicros, SCALE,
};
use parangsae_risk::{
    AssetCluster, ClusterLimit, DispatchDecision, FillKey, FillReceipt, HaltCause, HaltEpoch,
    InitialPortfolio, InstrumentRiskRule, Limits, Mono, MultiSymbolReconciliation,
    MultiSymbolRiskConfig, MultiSymbolRiskContext, MultiSymbolRiskGate, OrderId, OrderRequest,
    RiskContext, RiskError, RiskGate, Settlement, SettlementOutcome, TerminalEvidence,
    TerminalStatus,
};
use proptest::prelude::*;

const EQUITY_100K: i64 = 100_000 * SCALE as i64;
const BASE_TS: i64 = 1_767_225_600_000_000;

fn sym(s: &str) -> Symbol {
    Symbol::new(s).expect("valid symbol")
}

fn usd(whole: i64) -> i64 {
    whole * SCALE as i64
}

fn price_usd(whole: i64) -> Price {
    Price::from_ticks(usd(whole)).expect("valid price")
}

fn qty_whole(whole: i64) -> Qty {
    Qty::from_ticks(whole * SCALE as i64).expect("valid qty")
}

fn qty_centi(centi: i64) -> Qty {
    Qty::from_ticks(centi * (SCALE as i64 / 100)).expect("valid qty")
}

fn amount_usd(whole: i64) -> Amount {
    Amount::from_ticks(usd(whole)).expect("valid amount")
}

fn obs_price(whole: i64, available_us: i64) -> Observation<Price> {
    let at = UtcMicros::from_micros(available_us);
    Observation::new(
        Timestamps {
            event_ts: EventTs::from_micros(at),
            available_ts: AvailableTs::from_micros(at),
            received_ts: ReceivedTs::from_micros(at),
        },
        price_usd(whole),
    )
}

fn req(
    intent: u128,
    attempt: u8,
    symbol: &str,
    side: Side,
    qty: Qty,
    reduce_only: bool,
) -> OrderRequest {
    OrderRequest::new(
        OrderId::new(intent, attempt).expect("valid order id"),
        sym(symbol),
        side,
        qty,
        reduce_only,
    )
    .expect("valid order request")
}

fn make_tradfi_gate() -> MultiSymbolRiskGate {
    let config = MultiSymbolRiskConfig::tradfi_default(EQUITY_100K).expect("default tradfi config");
    MultiSymbolRiskGate::new(
        config,
        BTreeMap::new(),
        BTreeMap::new(),
        EQUITY_100K,
        Mono::from_micros(0),
    )
    .expect("valid multi-symbol gate")
}

fn make_ctx<'a>(
    now_us: u64,
    decision_us: i64,
    obs: &'a BTreeMap<Symbol, Observation<Price>>,
    positions: BTreeMap<Symbol, i64>,
    equity_ticks: i64,
) -> MultiSymbolRiskContext<'a> {
    let decision = DecisionTime::from_micros(UtcMicros::from_micros(decision_us));
    let mut marks = BTreeMap::new();
    for (s, o) in obs {
        let causal = o.causal_at(decision).expect("causal observation");
        marks.insert(s.clone(), causal);
    }
    MultiSymbolRiskContext {
        now: Mono::from_micros(now_us),
        decision,
        marks,
        positions,
        equity_ticks,
    }
}

#[test]
fn single_symbol_risk_gate_supports_tradfi_symbols_via_new_for_symbol() {
    let xau = sym("XAUUSDT");
    let rule = InstrumentRiskRule::tradfi_preset("XAUUSDT", amount_usd(50_000), qty_whole(20))
        .expect("xau preset");
    let limits = Limits::new(
        qty_whole(10),
        qty_whole(20),
        amount_usd(50_000),
        amount_usd(5_000),
        5_000_000,
        60_000_000,
        32,
    )
    .expect("limits");
    let initial = InitialPortfolio {
        symbol: xau.clone(),
        position_ticks: 0,
        equity_ticks: EQUITY_100K,
        valuation: price_usd(3_000),
    };
    let mut gate =
        RiskGate::new_for_symbol(xau.clone(), rule, limits, initial, Mono::from_micros(0))
            .expect("xau gate");
    assert_eq!(gate.symbol(), &xau);

    let mark_obs = obs_price(3_000, BASE_TS - 1_000);
    let decision = DecisionTime::from_micros(UtcMicros::from_micros(BASE_TS));
    let cx = RiskContext {
        now: Mono::from_micros(1_000),
        decision,
        mark: mark_obs.causal_at(decision).expect("causal mark"),
        position_ticks: 0,
        equity_ticks: EQUITY_100K,
    };

    // Valid XAU order (2 oz * $3,000 = $6,000) succeeds and dispatches.
    let approval = gate
        .check(req(1, 0, "XAUUSDT", Side::Buy, qty_whole(2), false), &cx)
        .expect("xau approved");
    assert_eq!(approval.halt_epoch(), HaltEpoch::ZERO);
    let dispatched = gate
        .prepare_dispatch(approval, &cx)
        .expect("prepare dispatch")
        .commit();
    assert!(matches!(dispatched, DispatchDecision::Authorized(_)));

    // Wrong symbol is rejected.
    let err = gate
        .check(req(2, 0, "SPYUSDT", Side::Buy, qty_whole(1), false), &cx)
        .expect_err("wrong symbol rejected");
    assert_eq!(err, RiskError::WrongSymbol);

    // Sub-step lot size (1 tick != 0.001 step) rejected by InstrumentRiskRule.
    let bad_step = Qty::from_ticks(1).expect("qty");
    let err_step = gate
        .check(req(3, 0, "XAUUSDT", Side::Buy, bad_step, false), &cx)
        .expect_err("bad step rejected");
    assert_eq!(err_step, RiskError::InstrumentRules);
}

#[test]
fn multi_symbol_gate_approves_diverse_tradfi_universe_and_settles_idempotently() {
    let mut gate = make_tradfi_gate();
    let mut obs = BTreeMap::new();
    obs.insert(sym("XAUUSDT"), obs_price(3_000, BASE_TS - 1_000));
    obs.insert(sym("XAGUSDT"), obs_price(35, BASE_TS - 1_000));
    obs.insert(sym("CLUSDT"), obs_price(75, BASE_TS - 1_000));
    obs.insert(sym("BZUSDT"), obs_price(80, BASE_TS - 1_000));
    obs.insert(sym("NATGASUSDT"), obs_price(4, BASE_TS - 1_000));
    obs.insert(sym("SPYUSDT"), obs_price(600, BASE_TS - 1_000));
    obs.insert(sym("QQQUSDT"), obs_price(500, BASE_TS - 1_000));
    obs.insert(sym("EWYUSDT"), obs_price(65, BASE_TS - 1_000));
    obs.insert(sym("NVDAUSDT"), obs_price(150, BASE_TS - 1_000));

    let positions = BTreeMap::new();
    let cx = make_ctx(1_000, BASE_TS, &obs, positions.clone(), EQUITY_100K);

    // Approve and dispatch orders across PreciousMetals, Energy, BroadIndex, UsEquityBeta.
    let orders = [
        req(1, 0, "XAUUSDT", Side::Buy, qty_whole(2), false), // $6,000
        req(2, 0, "CLUSDT", Side::Sell, qty_whole(100), false), // $7,500
        req(3, 0, "SPYUSDT", Side::Buy, qty_whole(10), false), // $6,000
        req(4, 0, "NVDAUSDT", Side::Buy, qty_whole(50), false), // $7,500
    ];

    for order in &orders {
        let approval = gate.check(order.clone(), &cx).expect("order approved");
        let decision = gate
            .prepare_dispatch(approval, &cx)
            .expect("prepare dispatch")
            .commit();
        assert!(matches!(decision, DispatchDecision::Authorized(_)));
    }

    // Settle order 1 (XAUUSDT Buy 2) and order 2 (CLUSDT Sell 100) atomically.
    let fill1 = FillReceipt {
        key: FillKey {
            order: orders[0].id(),
            fill_id: 101,
        },
        qty: qty_whole(2),
        price: price_usd(3_000),
        fee: amount_usd(3),
        at: UtcMicros::from_micros(BASE_TS),
    };
    let fill2 = FillReceipt {
        key: FillKey {
            order: orders[1].id(),
            fill_id: 102,
        },
        qty: qty_whole(100),
        price: price_usd(75),
        fee: amount_usd(4),
        at: UtcMicros::from_micros(BASE_TS),
    };
    let term1 = TerminalEvidence {
        order: orders[0].id(),
        status: TerminalStatus::Filled,
        cumulative: qty_whole(2),
        receipts: vec![fill1.key],
        complete: true,
    };
    let mut resulting = BTreeMap::new();
    resulting.insert(sym("XAUUSDT"), 2 * SCALE as i64);
    resulting.insert(sym("CLUSDT"), -100 * SCALE as i64);

    let settlements = vec![
        Settlement::Fill(fill1.clone()),
        Settlement::Fill(fill2),
        Settlement::Terminal(term1.clone()),
    ];
    let outcomes = gate
        .prepare_settlement(&settlements, &cx, &resulting, EQUITY_100K)
        .expect("settlement ok")
        .commit();
    assert_eq!(outcomes.len(), 3);
    assert_eq!(gate.position_ticks(&sym("XAUUSDT")), Some(2 * SCALE as i64));
    assert_eq!(
        gate.position_ticks(&sym("CLUSDT")),
        Some(-100 * SCALE as i64)
    );

    // Replaying exact same fill + terminal is idempotent (Duplicate).
    let cx2 = make_ctx(2_000, BASE_TS + 1_000, &obs, resulting.clone(), EQUITY_100K);
    let replay = gate
        .prepare_settlement(
            &[Settlement::Fill(fill1), Settlement::Terminal(term1)],
            &cx2,
            &resulting,
            EQUITY_100K,
        )
        .expect("idempotent replay")
        .commit();
    assert_eq!(
        replay,
        vec![SettlementOutcome::Duplicate, SettlementOutcome::Duplicate]
    );
}

#[test]
fn unknown_symbol_is_rejected_fail_closed_without_state_mutation() {
    let mut gate = make_tradfi_gate();
    let before = gate.snapshot();
    let mut obs = BTreeMap::new();
    obs.insert(sym("XAUUSDT"), obs_price(3_000, BASE_TS));
    let cx = make_ctx(1_000, BASE_TS, &obs, BTreeMap::new(), EQUITY_100K);

    // 3x leveraged ETF or unlisted symbol is rejected fail-closed.
    for unknown in ["SOXLUSDT", "SOXSUSDT", "KORUUSDT", "FOOBARUSDT"] {
        let err = gate
            .check(req(10, 0, unknown, Side::Buy, qty_whole(1), false), &cx)
            .expect_err("unknown symbol must fail closed");
        assert_eq!(err, RiskError::UnknownSymbol);
    }
    assert_eq!(gate.snapshot(), before);
}

#[test]
fn cluster_exposure_caps_reject_excess_in_crypto_proxy_equity_metals_and_energy() {
    let mut gate = make_tradfi_gate();
    let mut obs = BTreeMap::new();
    obs.insert(sym("COINUSDT"), obs_price(200, BASE_TS));
    obs.insert(sym("MSTRUSDT"), obs_price(250, BASE_TS));
    obs.insert(sym("XAUUSDT"), obs_price(2_500, BASE_TS));
    obs.insert(sym("XAGUSDT"), obs_price(25, BASE_TS));
    obs.insert(sym("CLUSDT"), obs_price(100, BASE_TS));
    obs.insert(sym("BZUSDT"), obs_price(100, BASE_TS));
    obs.insert(sym("NVDAUSDT"), obs_price(100, BASE_TS));
    obs.insert(sym("AAPLUSDT"), obs_price(200, BASE_TS));
    let cx = make_ctx(1_000, BASE_TS, &obs, BTreeMap::new(), EQUITY_100K);

    // 1. CryptoProxy cap is 25% of $100k = $25,000.
    // COINUSDT $15,000 passes (within 25% per-symbol and 25% cluster).
    let _coin = gate
        .check(req(1, 0, "COINUSDT", Side::Buy, qty_whole(75), false), &cx)
        .expect("coin $15k passes");
    // MSTRUSDT $10,250 would bring CryptoProxy to $25,250 > $25,000 -> ClusterNotionalLimit.
    assert_eq!(
        gate.check(req(2, 0, "MSTRUSDT", Side::Buy, qty_whole(41), false), &cx)
            .expect_err("crypto proxy cap breach"),
        RiskError::ClusterNotionalLimit
    );
    // MSTRUSDT $10,000 hits exact $25,000 cap -> passes!
    let _mstr = gate
        .check(req(3, 0, "MSTRUSDT", Side::Buy, qty_whole(40), false), &cx)
        .expect("mstr $10k hits exact 25% cap");

    // 2. PreciousMetals cap is 40% ($40,000). Use fresh gate so portfolio cap ($100k) doesn't interfere.
    let mut metals_gate = make_tradfi_gate();
    let _xau = metals_gate
        .check(req(10, 0, "XAUUSDT", Side::Buy, qty_whole(10), false), &cx) // $25,000
        .expect("xau $25k");
    // XAGUSDT $15,025 brings PreciousMetals to $40,025 > $40,000 -> ClusterNotionalLimit.
    assert_eq!(
        metals_gate
            .check(req(11, 0, "XAGUSDT", Side::Buy, qty_whole(601), false), &cx)
            .expect_err("metals cap breach"),
        RiskError::ClusterNotionalLimit
    );

    // 3. Energy cap is 40% ($40,000).
    let mut energy_gate = make_tradfi_gate();
    let _cl = energy_gate
        .check(req(20, 0, "CLUSDT", Side::Sell, qty_whole(250), false), &cx) // $25,000
        .expect("cl $25k");
    assert_eq!(
        energy_gate
            .check(req(21, 0, "BZUSDT", Side::Buy, qty_whole(151), false), &cx) // $15,100 -> $40,100
            .expect_err("energy cap breach"),
        RiskError::ClusterNotionalLimit
    );

    // 4. UsEquityBeta cap is 40% ($40,000).
    let mut eq_gate = make_tradfi_gate();
    let _nvda = eq_gate
        .check(
            req(30, 0, "NVDAUSDT", Side::Buy, qty_whole(250), false),
            &cx,
        ) // $25,000
        .expect("nvda $25k");
    assert_eq!(
        eq_gate
            .check(req(31, 0, "AAPLUSDT", Side::Buy, qty_whole(76), false), &cx) // $15,200 -> $40,200
            .expect_err("us equity beta cap breach"),
        RiskError::ClusterNotionalLimit
    );
}

#[test]
fn sticky_halt_monotonic_epoch_and_reduce_only_unwind() {
    let mut gate = make_tradfi_gate();
    let mut obs = BTreeMap::new();
    obs.insert(sym("XAUUSDT"), obs_price(3_000, BASE_TS));
    let cx0 = make_ctx(1_000, BASE_TS, &obs, BTreeMap::new(), EQUITY_100K);

    // Open and fill 2 XAUUSDT long ($6,000).
    let open_req = req(1, 0, "XAUUSDT", Side::Buy, qty_whole(2), false);
    let open_app = gate.check(open_req.clone(), &cx0).expect("open approved");
    let _ = gate
        .prepare_dispatch(open_app, &cx0)
        .expect("dispatch")
        .commit();
    let fill = FillReceipt {
        key: FillKey {
            order: open_req.id(),
            fill_id: 1,
        },
        qty: qty_whole(2),
        price: price_usd(3_000),
        fee: amount_usd(2),
        at: UtcMicros::from_micros(BASE_TS),
    };
    let mut pos = BTreeMap::new();
    pos.insert(sym("XAUUSDT"), 2 * SCALE as i64);
    let _ = gate
        .prepare_settlement(
            &[
                Settlement::Fill(fill.clone()),
                Settlement::Terminal(TerminalEvidence {
                    order: open_req.id(),
                    status: TerminalStatus::Filled,
                    cumulative: qty_whole(2),
                    receipts: vec![fill.key],
                    complete: true,
                }),
            ],
            &cx0,
            &pos,
            EQUITY_100K,
        )
        .expect("settle")
        .commit();

    // Issue a second approval before halt, then latch a Kill halt.
    let cx1 = make_ctx(2_000, BASE_TS + 1_000, &obs, pos.clone(), EQUITY_100K);
    let pre_halt = gate
        .check(req(2, 0, "XAUUSDT", Side::Buy, qty_whole(1), false), &cx1)
        .expect("pre-halt approval");
    let e1 = gate.latch(HaltCause::Kill);
    assert!(e1 > HaltEpoch::ZERO);
    assert!(gate.is_halted());

    // Pre-halt approval cannot dispatch after halt (StaleApproval).
    let refused = gate
        .prepare_dispatch(pre_halt, &cx1)
        .expect("prepare dispatch")
        .commit();
    assert!(matches!(
        refused,
        DispatchDecision::Refused {
            reason: RiskError::StaleApproval,
            ..
        }
    ));

    // New opening order is blocked while halted.
    assert_eq!(
        gate.check(req(3, 0, "XAUUSDT", Side::Buy, qty_whole(1), false), &cx1)
            .expect_err("open blocked while halted"),
        RiskError::Halted
    );

    // Strictly reducing reduce_only close IS allowed while halted (exposure is Known).
    let close_app = gate
        .check(req(4, 0, "XAUUSDT", Side::Sell, qty_whole(1), true), &cx1)
        .expect("reduce_only allowed while halted");
    let close_dec = gate
        .prepare_dispatch(close_app, &cx1)
        .expect("dispatch close")
        .commit();
    assert!(matches!(close_dec, DispatchDecision::Authorized(_)));

    // Trigger sticky session loss (6% loss = $6,000 -> equity $94,000).
    let cx_loss = make_ctx(3_000, BASE_TS + 2_000, &obs, pos.clone(), usd(94_000));
    gate.observe(&cx_loss).expect("observe records loss");
    let e2 = gate.halt_epoch();
    assert!(e2 > e1);
    assert!(gate.snapshot().loss_latched);

    // Even after reconciliation with recovered equity, sticky session loss cannot resume.
    let cx_rec = make_ctx(4_000, BASE_TS + 3_000, &obs, pos.clone(), EQUITY_100K);
    let cut = MultiSymbolReconciliation {
        positions: pos,
        orders: gate.snapshot().orders,
    };
    gate.reconcile(&cut, &cx_rec).expect("reconcile");
    assert_eq!(gate.resume(e2, &cx_rec), Err(RiskError::LossLatched));
    assert!(gate.is_halted());
}

#[test]
fn foreign_approval_and_stale_or_missing_marks_are_rejected() {
    let mut gate_a = make_tradfi_gate();
    let mut gate_b = make_tradfi_gate();
    let mut obs = BTreeMap::new();
    obs.insert(sym("SPYUSDT"), obs_price(500, BASE_TS));
    let cx = make_ctx(1_000, BASE_TS, &obs, BTreeMap::new(), EQUITY_100K);

    let foreign = gate_a
        .check(req(1, 0, "SPYUSDT", Side::Buy, qty_whole(10), false), &cx)
        .expect("approved on gate_a");
    assert_eq!(
        gate_b.prepare_dispatch(foreign, &cx).err(),
        Some(RiskError::ForeignApproval)
    );

    // Missing mark for requested symbol rejects fail-closed.
    assert_eq!(
        gate_b
            .check(req(2, 0, "QQQUSDT", Side::Buy, qty_whole(10), false), &cx)
            .expect_err("missing mark"),
        RiskError::MissingMark
    );

    // Stale mark (> 60s old) is rejected and latches gate.
    let mut stale_obs = BTreeMap::new();
    stale_obs.insert(sym("SPYUSDT"), obs_price(500, BASE_TS - 61_000_000));
    let cx_stale = make_ctx(2_000, BASE_TS, &stale_obs, BTreeMap::new(), EQUITY_100K);
    assert_eq!(
        gate_b
            .check(
                req(3, 0, "SPYUSDT", Side::Buy, qty_whole(10), false),
                &cx_stale
            )
            .expect_err("stale mark"),
        RiskError::StaleMark
    );
    assert!(gate_b.is_halted());

    // Future mark (available_ts > decision_ts) is rejected with FutureMark and latches gate.
    let mut gate_c = make_tradfi_gate();
    let future_obs = obs_price(500, BASE_TS + 5_000);
    let future_decision = DecisionTime::from_micros(UtcMicros::from_micros(BASE_TS + 5_000));
    let earlier_decision = DecisionTime::from_micros(UtcMicros::from_micros(BASE_TS));
    let mut future_marks = BTreeMap::new();
    future_marks.insert(
        sym("SPYUSDT"),
        future_obs
            .causal_at(future_decision)
            .expect("causal at future decision"),
    );
    let cx_future = MultiSymbolRiskContext {
        now: Mono::from_micros(1_000),
        decision: earlier_decision,
        marks: future_marks,
        positions: BTreeMap::new(),
        equity_ticks: EQUITY_100K,
    };
    assert_eq!(
        gate_c
            .check(
                req(4, 0, "SPYUSDT", Side::Buy, qty_whole(10), false),
                &cx_future
            )
            .expect_err("future mark"),
        RiskError::FutureMark
    );
    assert!(gate_c.is_halted());
}

#[test]
fn compaction_supports_thousands_of_terminal_orders_with_bounded_memory() {
    // Deliberately tiny capacity (64) so unbounded retention fails at order #65.
    let rule = InstrumentRiskRule::tradfi_preset("XAUUSDT", amount_usd(25_000), qty_whole(10))
        .expect("xau preset");
    let mut clusters = BTreeMap::new();
    clusters.insert(
        AssetCluster::PreciousMetals,
        ClusterLimit::new(amount_usd(40_000), 4_000).expect("cluster limit"),
    );
    let config = MultiSymbolRiskConfig::new(
        vec![rule],
        clusters,
        amount_usd(100_000),
        amount_usd(6_000),
        5_000_000,
        60_000_000,
        64,
    )
    .expect("small capacity config");
    let mut gate = MultiSymbolRiskGate::new(
        config,
        BTreeMap::new(),
        BTreeMap::new(),
        EQUITY_100K,
        Mono::from_micros(0),
    )
    .expect("gate");

    let mut obs = BTreeMap::new();
    obs.insert(sym("XAUUSDT"), obs_price(3_000, BASE_TS));
    let mut positions = BTreeMap::new();
    positions.insert(sym("XAUUSDT"), 0i64);

    let total_orders: u128 = 2_000;
    let mut now_us: u64 = 1;

    for (fill_id, intent) in (1_u64..).zip(1..=total_orders) {
        if gate.terminal_order_count() >= 32 {
            let pruned = gate.compact_terminal_orders(16);
            assert!(pruned >= 16);
        }
        let side = if intent % 2 == 1 {
            Side::Buy
        } else {
            Side::Sell
        };
        let order_req = req(intent, 0, "XAUUSDT", side, qty_whole(1), false);
        now_us += 1;
        let cx = make_ctx(now_us, BASE_TS, &obs, positions.clone(), EQUITY_100K);
        let approval = gate.check(order_req.clone(), &cx).expect("order approved");
        now_us += 1;
        let cx_disp = make_ctx(now_us, BASE_TS, &obs, positions.clone(), EQUITY_100K);
        let dec = gate
            .prepare_dispatch(approval, &cx_disp)
            .expect("dispatch")
            .commit();
        assert!(matches!(dec, DispatchDecision::Authorized(_)));

        let next_pos = if side == Side::Buy {
            SCALE as i64
        } else {
            0i64
        };
        let mut resulting = positions.clone();
        resulting.insert(sym("XAUUSDT"), next_pos);
        let fill = FillReceipt {
            key: FillKey {
                order: order_req.id(),
                fill_id,
            },
            qty: qty_whole(1),
            price: price_usd(3_000),
            fee: amount_usd(1),
            at: UtcMicros::from_micros(BASE_TS),
        };
        let term = TerminalEvidence {
            order: order_req.id(),
            status: TerminalStatus::Filled,
            cumulative: qty_whole(1),
            receipts: vec![fill.key],
            complete: true,
        };
        now_us += 1;
        let cx_settle = make_ctx(now_us, BASE_TS, &obs, positions.clone(), EQUITY_100K);
        gate.prepare_settlement(
            &[Settlement::Fill(fill), Settlement::Terminal(term)],
            &cx_settle,
            &resulting,
            EQUITY_100K,
        )
        .expect("settlement ok")
        .commit();
        positions = resulting;
    }

    assert!(gate.retained_order_count() <= 32);
    assert!(gate.retained_fill_count() <= 32);
    assert_eq!(gate.active_order_count(), 0);
    assert_eq!(gate.position_ticks(&sym("XAUUSDT")), Some(0));

    // Recent terminal order replay is still rejected as TerminalOrder.
    now_us += 1;
    let cx_recent = make_ctx(now_us, BASE_TS, &obs, positions, EQUITY_100K);
    let err = gate
        .check(
            req(total_orders, 0, "XAUUSDT", Side::Sell, qty_whole(1), false),
            &cx_recent,
        )
        .expect_err("recent terminal order must not replay");
    assert_eq!(err, RiskError::TerminalOrder);
}

#[test]
fn compaction_preserves_sticky_halt_active_orders_and_retry_safety() {
    let mut gate = make_tradfi_gate();
    let mut obs = BTreeMap::new();
    obs.insert(sym("XAUUSDT"), obs_price(3_000, BASE_TS));
    obs.insert(sym("SPYUSDT"), obs_price(500, BASE_TS));
    let mut positions = BTreeMap::new();
    positions.insert(sym("XAUUSDT"), 0i64);
    positions.insert(sym("SPYUSDT"), 0i64);

    let mut now_us: u64 = 1;
    let mut fill_id: u64 = 1;

    // Create 1) an intent with partial-fill terminal attempt 0 + active attempt 1.
    let retry_intent = 500u128;
    let att0 = req(retry_intent, 0, "SPYUSDT", Side::Buy, qty_whole(10), false);
    now_us += 1;
    let cx = make_ctx(now_us, BASE_TS, &obs, positions.clone(), EQUITY_100K);
    let app0 = gate.check(att0.clone(), &cx).expect("att0 approved");
    let _ = gate.prepare_dispatch(app0, &cx).expect("disp0").commit();
    let fill0 = FillReceipt {
        key: FillKey {
            order: att0.id(),
            fill_id,
        },
        qty: qty_whole(4),
        price: price_usd(500),
        fee: amount_usd(1),
        at: UtcMicros::from_micros(BASE_TS),
    };
    fill_id += 1;
    let mut pos_after_att0 = positions.clone();
    pos_after_att0.insert(sym("SPYUSDT"), 4 * SCALE as i64);
    gate.prepare_settlement(
        &[
            Settlement::Fill(fill0.clone()),
            Settlement::Terminal(TerminalEvidence {
                order: att0.id(),
                status: TerminalStatus::Canceled,
                cumulative: qty_whole(4),
                receipts: vec![fill0.key],
                complete: true,
            }),
        ],
        &cx,
        &pos_after_att0,
        EQUITY_100K,
    )
    .expect("settle att0")
    .commit();
    positions = pos_after_att0;

    // Submit retry attempt 1 for remaining qty = 6 (remains active Submitted).
    let att1 = req(retry_intent, 1, "SPYUSDT", Side::Buy, qty_whole(6), false);
    now_us += 1;
    let cx1 = make_ctx(now_us, BASE_TS, &obs, positions.clone(), EQUITY_100K);
    let app1 = gate.check(att1.clone(), &cx1).expect("att1 approved");
    let _ = gate.prepare_dispatch(app1, &cx1).expect("disp1").commit();

    // Create 40 unrelated completed terminal orders on XAUUSDT.
    for k in 1..=40u128 {
        let side = if k % 2 == 1 { Side::Buy } else { Side::Sell };
        let r = req(k, 0, "XAUUSDT", side, qty_whole(1), false);
        now_us += 1;
        let c = make_ctx(now_us, BASE_TS, &obs, positions.clone(), EQUITY_100K);
        let a = gate.check(r.clone(), &c).expect("ok");
        let _ = gate.prepare_dispatch(a, &c).expect("disp").commit();
        let next_xau = if side == Side::Buy { SCALE as i64 } else { 0 };
        let mut next_pos = positions.clone();
        next_pos.insert(sym("XAUUSDT"), next_xau);
        let f = FillReceipt {
            key: FillKey {
                order: r.id(),
                fill_id,
            },
            qty: qty_whole(1),
            price: price_usd(3_000),
            fee: amount_usd(1),
            at: UtcMicros::from_micros(BASE_TS),
        };
        fill_id += 1;
        gate.prepare_settlement(
            &[
                Settlement::Fill(f.clone()),
                Settlement::Terminal(TerminalEvidence {
                    order: r.id(),
                    status: TerminalStatus::Filled,
                    cumulative: qty_whole(1),
                    receipts: vec![f.key],
                    complete: true,
                }),
            ],
            &c,
            &next_pos,
            EQUITY_100K,
        )
        .expect("settle")
        .commit();
        positions = next_pos;
    }

    // Latch sticky session loss + Kill halt before compaction.
    now_us += 1;
    let cx_loss = make_ctx(now_us, BASE_TS, &obs, positions.clone(), usd(93_000));
    gate.observe(&cx_loss).expect("observe loss");
    let epoch_before = gate.latch(HaltCause::Kill);
    let snap_before = gate.snapshot();
    assert!(snap_before.halted);
    assert!(snap_before.loss_latched);
    assert_eq!(gate.active_order_count(), 1);

    // Compact aggressively keeping only 4 recent terminal orders.
    let pruned = gate.compact_terminal_orders(4);
    assert!(pruned >= 35);
    assert_eq!(gate.snapshot(), snap_before);
    assert_eq!(gate.halt_epoch(), epoch_before);
    assert!(gate.is_halted());
    assert_eq!(gate.active_order_count(), 1);

    // Cancel active attempt 1 with partial fill of 2 -> remaining expected for attempt 2 is 4.
    let fill1 = FillReceipt {
        key: FillKey {
            order: att1.id(),
            fill_id,
        },
        qty: qty_whole(2),
        price: price_usd(500),
        fee: amount_usd(1),
        at: UtcMicros::from_micros(BASE_TS),
    };
    let mut pos_after_att1 = positions.clone();
    pos_after_att1.insert(sym("SPYUSDT"), 6 * SCALE as i64);
    now_us += 1;
    let cx_s1 = make_ctx(now_us, BASE_TS, &obs, positions.clone(), usd(93_000));
    gate.prepare_settlement(
        &[
            Settlement::Fill(fill1.clone()),
            Settlement::Terminal(TerminalEvidence {
                order: att1.id(),
                status: TerminalStatus::Canceled,
                cumulative: qty_whole(2),
                receipts: vec![fill1.key],
                complete: true,
            }),
        ],
        &cx_s1,
        &pos_after_att1,
        usd(93_000),
    )
    .expect("settle att1")
    .commit();
    positions = pos_after_att1;

    // Because att0 was preserved while att1 was active, wrong retry qty (6) is caught as InvalidRetry!
    now_us += 1;
    let cx_retry = make_ctx(now_us, BASE_TS, &obs, positions.clone(), usd(93_000));
    assert_eq!(
        gate.check(
            req(retry_intent, 2, "SPYUSDT", Side::Buy, qty_whole(6), false),
            &cx_retry
        )
        .expect_err("wrong retry qty must fail"),
        RiskError::InvalidRetry
    );
    // And a new non-reduce-only open is still blocked by the sticky halt latch.
    assert_eq!(
        gate.check(
            req(999, 0, "XAUUSDT", Side::Buy, qty_whole(1), false),
            &cx_retry
        )
        .expect_err("sticky halt must survive compaction"),
        RiskError::Halted
    );
}

#[test]
fn durable_state_export_and_restore_preserves_positions_and_sticky_halt() {
    let mut gate = make_tradfi_gate();
    let mut obs = BTreeMap::new();
    obs.insert(sym("XAUUSDT"), obs_price(3_000, BASE_TS));
    let cx0 = make_ctx(1_000, BASE_TS, &obs, BTreeMap::new(), EQUITY_100K);

    let open_req = req(1, 0, "XAUUSDT", Side::Buy, qty_whole(2), false);
    let app = gate.check(open_req.clone(), &cx0).expect("approved");
    let _ = gate.prepare_dispatch(app, &cx0).expect("dispatch").commit();
    let fill = FillReceipt {
        key: FillKey {
            order: open_req.id(),
            fill_id: 1,
        },
        qty: qty_whole(2),
        price: price_usd(3_000),
        fee: amount_usd(1),
        at: UtcMicros::from_micros(BASE_TS),
    };
    let mut pos = BTreeMap::new();
    pos.insert(sym("XAUUSDT"), 2 * SCALE as i64);
    gate.prepare_settlement(
        &[
            Settlement::Fill(fill.clone()),
            Settlement::Terminal(TerminalEvidence {
                order: open_req.id(),
                status: TerminalStatus::Filled,
                cumulative: qty_whole(2),
                receipts: vec![fill.key],
                complete: true,
            }),
        ],
        &cx0,
        &pos,
        EQUITY_100K,
    )
    .expect("settle")
    .commit();

    // Trigger sticky session loss + Kill halt, then export & restore durable state.
    let cx_loss = make_ctx(2_000, BASE_TS + 1_000, &obs, pos.clone(), usd(93_000));
    gate.observe(&cx_loss).expect("observe loss");
    let expected_epoch = gate.latch(HaltCause::Kill);

    let durable = gate.export_durable_state();
    let mut restored = MultiSymbolRiskGate::from_durable_state(gate.config().clone(), durable)
        .expect("restore durable gate");

    assert_eq!(
        restored.position_ticks(&sym("XAUUSDT")),
        Some(2 * SCALE as i64)
    );
    assert_eq!(restored.halt_epoch(), expected_epoch);
    assert!(restored.is_halted());
    assert!(restored.snapshot().loss_latched);

    let cx_after = make_ctx(3_000, BASE_TS + 2_000, &obs, pos, EQUITY_100K);
    assert_eq!(
        restored
            .check(
                req(2, 0, "XAUUSDT", Side::Buy, qty_whole(1), false),
                &cx_after
            )
            .expect_err("restored halted gate must block opens"),
        RiskError::Halted
    );
}

proptest! {
    #![proptest_config(ProptestConfig::with_cases(64))]

    #[test]
    fn prop_unknown_symbols_always_rejected_fail_closed(
        raw in "[A-Z]{2,5}USDT"
    ) {
        let mut gate = make_tradfi_gate();
        let known = gate.config().instruments().contains_key(&sym(&raw));
        prop_assume!(!known);

        let before = gate.snapshot();
        let mut obs = BTreeMap::new();
        obs.insert(sym("XAUUSDT"), obs_price(3_000, BASE_TS));
        let cx = make_ctx(1_000, BASE_TS, &obs, BTreeMap::new(), EQUITY_100K);
        let res = gate.check(req(1, 0, &raw, Side::Buy, qty_whole(1), false), &cx);
        prop_assert_eq!(res.err(), Some(RiskError::UnknownSymbol));
        prop_assert_eq!(gate.snapshot(), before);
    }

    #[test]
    fn prop_crypto_proxy_cluster_cap_never_breached(
        coin_qty_whole in 1i64..=120i64,
        mstr_qty_whole in 1i64..=120i64,
    ) {
        // Equity = $100,000; CryptoProxy cap = 25% = $25,000; per-symbol cap = $25,000.
        // Prices: COINUSDT = $200, MSTRUSDT = $250.
        let mut gate = make_tradfi_gate();
        let mut obs = BTreeMap::new();
        obs.insert(sym("COINUSDT"), obs_price(200, BASE_TS));
        obs.insert(sym("MSTRUSDT"), obs_price(250, BASE_TS));
        let cx = make_ctx(1_000, BASE_TS, &obs, BTreeMap::new(), EQUITY_100K);

        let coin_notional = coin_qty_whole * 200;
        let mstr_notional = mstr_qty_whole * 250;

        let r1 = gate.check(req(1, 0, "COINUSDT", Side::Buy, qty_whole(coin_qty_whole), false), &cx);
        let mut reserved_cluster = 0i64;
        if coin_notional <= 25_000 {
            prop_assert!(r1.is_ok());
            reserved_cluster += coin_notional;
        } else {
            prop_assert!(r1.is_err());
        }

        let r2 = gate.check(req(2, 0, "MSTRUSDT", Side::Buy, qty_whole(mstr_qty_whole), false), &cx);
        if mstr_notional <= 25_000 && reserved_cluster + mstr_notional <= 25_000 {
            prop_assert!(r2.is_ok());
            reserved_cluster += mstr_notional;
        } else {
            prop_assert!(r2.is_err());
        }
        prop_assert!(reserved_cluster <= 25_000);
    }

    #[test]
    fn prop_sticky_halt_blocks_opens_and_epochs_never_rewind(
        latch_count in 1usize..=8usize,
        order_centi in 10i64..=500i64,
    ) {
        let mut gate = make_tradfi_gate();
        let mut obs = BTreeMap::new();
        obs.insert(sym("SPYUSDT"), obs_price(500, BASE_TS));
        let cx = make_ctx(1_000, BASE_TS, &obs, BTreeMap::new(), EQUITY_100K);

        let pre = gate
            .check(req(1, 0, "SPYUSDT", Side::Buy, qty_centi(order_centi), false), &cx)
            .expect("pre-halt open");

        let mut prev_epoch = gate.halt_epoch();
        for _ in 0..latch_count {
            let next_epoch = gate.latch(HaltCause::Kill);
            prop_assert!(next_epoch > prev_epoch);
            prev_epoch = next_epoch;
        }
        prop_assert!(gate.is_halted());

        // Pre-halt approval must be refused on dispatch.
        let dec = gate
            .prepare_dispatch(pre, &cx)
            .expect("prepare dispatch")
            .commit();
        let is_stale = matches!(
            dec,
            DispatchDecision::Refused {
                reason: RiskError::StaleApproval,
                ..
            }
        );
        prop_assert!(is_stale);

        // Any new non-reduce-only open while halted must fail with RiskError::Halted.
        let open_err = gate
            .check(req(2, 0, "SPYUSDT", Side::Buy, qty_centi(order_centi), false), &cx)
            .err();
        prop_assert_eq!(open_err, Some(RiskError::Halted));
    }

    #[test]
    fn prop_custom_cluster_limits_reject_missing_cluster_config(
        share_bps in 1u16..=10_000u16,
    ) {
        let rule = InstrumentRiskRule::tradfi_preset("XAUUSDT", amount_usd(10_000), qty_whole(10))
            .expect("xau rule");
        let mut clusters = BTreeMap::new();
        // Deliberately omit AssetCluster::PreciousMetals -> fail-closed invalid config.
        clusters.insert(
            AssetCluster::Energy,
            ClusterLimit::new(amount_usd(10_000), share_bps).expect("cluster limit"),
        );
        let err = MultiSymbolRiskConfig::new(
            vec![rule],
            clusters,
            amount_usd(50_000),
            amount_usd(5_000),
            5_000_000,
            60_000_000,
            32,
        )
        .expect_err("missing cluster limit must be rejected");
        prop_assert_eq!(err, RiskError::InvalidLimits);
    }
}
