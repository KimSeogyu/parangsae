mod common;

use common::{bar, base_config, inst, px, qt, run_script, sym, ts_at};
use parangsae_backtestkit::{
    verify_future_mutation_invariance, verify_prefix_invariance, BacktestEngine, BacktestError,
    CausalContext, LatencyModel, MarketBar, MarketDataStore, OrderCommand, OrderId, OrderStatus,
    OrderType, PortfolioSnapshot, Strategy, TimeInForce,
};
use parangsae_core::{
    AvailableTs, DecisionTime, EventTs, Observation, ReceivedTs, Side, Timestamps, UtcMicros,
};

struct MomentumCausalStrategy {
    next_id: u64,
}

impl Strategy for MomentumCausalStrategy {
    fn on_bar_close(
        &mut self,
        ctx: &CausalContext<'_>,
        portfolio: &PortfolioSnapshot,
    ) -> Vec<OrderCommand> {
        let hist = ctx.history(&sym("SPY"));
        if hist.len() < 2 {
            return Vec::new();
        }
        let prev = hist[hist.len() - 2].value().close.ticks();
        let cur = hist[hist.len() - 1].value().close.ticks();
        let pos = portfolio
            .positions
            .get(&sym("SPY"))
            .map(|q| q.0)
            .unwrap_or(0);
        if cur > prev && pos == 0 {
            let id = self.next_id;
            self.next_id += 1;
            vec![OrderCommand::Submit {
                id: OrderId(id),
                symbol: sym("SPY"),
                side: Side::Buy,
                order_type: OrderType::Market,
                tif: TimeInForce::Day,
                qty: qt(10),
            }]
        } else if cur < prev && pos > 0 {
            let id = self.next_id;
            self.next_id += 1;
            vec![OrderCommand::Submit {
                id: OrderId(id),
                symbol: sym("SPY"),
                side: Side::Sell,
                order_type: OrderType::Market,
                tif: TimeInForce::Day,
                qty: qt(10),
            }]
        } else {
            Vec::new()
        }
    }
}

fn sample_bars() -> Vec<MarketBar> {
    vec![
        bar("SPY", "2024-01-02", 0, [100, 102, 99, 100, 1000]),
        bar("SPY", "2024-01-03", 1, [101, 105, 100, 104, 1000]),
        bar("SPY", "2024-01-04", 2, [104, 108, 103, 107, 1000]),
        bar("SPY", "2024-01-05", 3, [107, 107, 101, 102, 1000]),
        bar("SPY", "2024-01-08", 6, [102, 104, 98, 99, 1000]),
    ]
}

#[test]
fn bt016_causal_gate_blocks_future_available_ts() {
    let obs = Observation::new(
        Timestamps {
            event_ts: EventTs::from_micros(UtcMicros::from_micros(100)),
            available_ts: AvailableTs::from_micros(UtcMicros::from_micros(500)),
            received_ts: ReceivedTs::from_micros(UtcMicros::from_micros(500)),
        },
        42i64,
    );
    assert!(obs
        .causal_at(DecisionTime::from_micros(UtcMicros::from_micros(499)))
        .is_none());
    assert_eq!(
        obs.causal_at(DecisionTime::from_micros(UtcMicros::from_micros(500)))
            .expect("exact")
            .value(),
        &42
    );
}

#[test]
fn bt017_no_same_bar_fill_after_close_submission() {
    let store = MarketDataStore::build(
        vec![inst("SPY", "2020-01-01")],
        sample_bars(),
        false,
        false,
        true,
    )
    .expect("store");
    let cfg = base_config(10_000);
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
    assert_eq!(res.fills.len(), 1);
    assert_eq!(res.fills[0].bar_idx, 1);
    assert_eq!(res.fills[0].fill_price, px(101));
}

#[test]
fn bt018_prefix_truncation_invariance() {
    let full_bars = sample_bars();
    let pref_bars = full_bars[..3].to_vec();
    let full = MarketDataStore::build(
        vec![inst("SPY", "2020-01-01")],
        full_bars,
        false,
        false,
        true,
    )
    .expect("full");
    let pref = MarketDataStore::build(
        vec![inst("SPY", "2020-01-01")],
        pref_bars,
        false,
        false,
        true,
    )
    .expect("pref");
    let cfg = base_config(10_000);
    verify_prefix_invariance(&cfg, &full, &pref, || {
        Box::new(MomentumCausalStrategy { next_id: 1 })
    })
    .expect("prefix invariant");
}

#[test]
fn bt019_future_mutation_invariance() {
    let base_bars = sample_bars();
    let mut mut_bars = base_bars.clone();
    mut_bars[3] = bar("SPY", "2024-01-05", 3, [500, 900, 400, 800, 9999]);
    mut_bars[4] = bar("SPY", "2024-01-08", 6, [800, 950, 750, 900, 9999]);
    let base = MarketDataStore::build(
        vec![inst("SPY", "2020-01-01")],
        base_bars,
        false,
        false,
        true,
    )
    .expect("base");
    let mutated = MarketDataStore::build(
        vec![inst("SPY", "2020-01-01")],
        mut_bars,
        false,
        false,
        true,
    )
    .expect("mutated");
    let cfg = base_config(10_000);
    verify_future_mutation_invariance(&cfg, &base, &mutated, 2, || {
        Box::new(MomentumCausalStrategy { next_id: 1 })
    })
    .expect("future mutation invariant");
}

#[test]
fn bt020_extra_bar_latency_delays_fill() {
    let store = MarketDataStore::build(
        vec![inst("SPY", "2020-01-01")],
        sample_bars(),
        false,
        false,
        true,
    )
    .expect("store");
    let mut cfg = base_config(10_000);
    cfg.latency = LatencyModel::ExtraBars(2);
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
                tif: TimeInForce::Gtc,
                qty: qt(5),
            }],
        )],
    );
    assert_eq!(res.fills.len(), 1);
    assert_eq!(res.fills[0].bar_idx, 3);
}

#[test]
fn bt021_cancel_before_release_prevents_fill() {
    let store = MarketDataStore::build(
        vec![inst("SPY", "2020-01-01")],
        sample_bars(),
        false,
        false,
        true,
    )
    .expect("store");
    let mut cfg = base_config(10_000);
    cfg.latency = LatencyModel::ExtraBars(1);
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
                    tif: TimeInForce::Gtc,
                    qty: qt(5),
                }],
            ),
            (1, vec![OrderCommand::Cancel { id: OrderId(1) }]),
        ],
    );
    assert!(res.fills.is_empty());
    assert_eq!(res.order_history[0].status, OrderStatus::Canceled);
}

#[test]
fn bt022_duplicate_order_id_rejected() {
    let store = MarketDataStore::build(
        vec![inst("SPY", "2020-01-01")],
        sample_bars(),
        false,
        false,
        true,
    )
    .expect("store");
    let cfg = base_config(10_000);
    let mut strat = common::ScriptedStrategy {
        steps: vec![
            (
                0,
                vec![OrderCommand::Submit {
                    id: OrderId(7),
                    symbol: sym("SPY"),
                    side: Side::Buy,
                    order_type: OrderType::Market,
                    tif: TimeInForce::Day,
                    qty: qt(1),
                }],
            ),
            (
                1,
                vec![OrderCommand::Submit {
                    id: OrderId(7),
                    symbol: sym("SPY"),
                    side: Side::Buy,
                    order_type: OrderType::Market,
                    tif: TimeInForce::Day,
                    qty: qt(1),
                }],
            ),
        ],
    };
    let err = BacktestEngine::run(&cfg, &store, &mut strat).expect_err("dup order id");
    assert_eq!(err, BacktestError::DuplicateOrderId(OrderId(7)));
}

#[test]
fn bt023_deterministic_bit_exact_replay() {
    let store = MarketDataStore::build(
        vec![inst("SPY", "2020-01-01")],
        sample_bars(),
        false,
        false,
        true,
    )
    .expect("store");
    let cfg = base_config(10_000);
    let r1 =
        BacktestEngine::run(&cfg, &store, &mut MomentumCausalStrategy { next_id: 1 }).expect("r1");
    let r2 =
        BacktestEngine::run(&cfg, &store, &mut MomentumCausalStrategy { next_id: 1 }).expect("r2");
    assert_eq!(r1.equity_curve, r2.equity_curve);
    assert_eq!(r1.fills, r2.fills);
    assert_eq!(r1.daily_return_ticks, r2.daily_return_ticks);
}

#[test]
fn bt024_sparse_bar_leaves_working_order_resting() {
    let bars = vec![
        bar("AAA", "2024-01-02", 0, [100, 101, 99, 100, 1000]),
        bar("BBB", "2024-01-03", 1, [50, 51, 49, 50, 1000]),
        bar("AAA", "2024-01-04", 2, [102, 103, 101, 102, 1000]),
    ];
    let store = MarketDataStore::build(
        vec![inst("AAA", "2020-01-01"), inst("BBB", "2020-01-01")],
        bars,
        false,
        false,
        true,
    )
    .expect("store");
    let cfg = base_config(10_000);
    let res = run_script(
        &cfg,
        &store,
        vec![(
            0,
            vec![OrderCommand::Submit {
                id: OrderId(1),
                symbol: sym("AAA"),
                side: Side::Buy,
                order_type: OrderType::Market,
                tif: TimeInForce::Gtc,
                qty: qt(5),
            }],
        )],
    );
    assert_eq!(res.fills.len(), 1);
    assert_eq!(res.fills[0].bar_idx, 2);
    assert_eq!(res.fills[0].fill_price, px(102));
}

#[test]
fn bt025_late_available_ts_cannot_leak_into_earlier_decision() {
    let obs_late = Observation::new(
        Timestamps {
            event_ts: EventTs::from_micros(UtcMicros::from_micros(1_000)),
            available_ts: AvailableTs::from_micros(UtcMicros::from_micros(9_000)),
            received_ts: ReceivedTs::from_micros(UtcMicros::from_micros(9_000)),
        },
        999i64,
    );
    let dt = DecisionTime::from_micros(UtcMicros::from_micros(2_000));
    assert!(obs_late.causal_at(dt).is_none());
    let _ = ts_at(1);
}

#[test]
fn bt026_strategy_sees_only_completed_bars_up_to_t() {
    struct CheckLenStrategy(Vec<usize>);
    impl Strategy for CheckLenStrategy {
        fn on_bar_close(
            &mut self,
            ctx: &CausalContext<'_>,
            _portfolio: &PortfolioSnapshot,
        ) -> Vec<OrderCommand> {
            self.0.push(ctx.history(&sym("SPY")).len());
            Vec::new()
        }
    }
    let store = MarketDataStore::build(
        vec![inst("SPY", "2020-01-01")],
        sample_bars(),
        false,
        false,
        true,
    )
    .expect("store");
    let cfg = base_config(10_000);
    let mut strat = CheckLenStrategy(Vec::new());
    BacktestEngine::run(&cfg, &store, &mut strat).expect("run");
    assert_eq!(strat.0, vec![1, 2, 3, 4, 5]);
}

#[test]
fn bt027_multi_order_tie_break_is_submission_order() {
    let store = MarketDataStore::build(
        vec![inst("SPY", "2020-01-01")],
        sample_bars(),
        false,
        false,
        true,
    )
    .expect("store");
    let cfg = base_config(10_000);
    let res = run_script(
        &cfg,
        &store,
        vec![(
            0,
            vec![
                OrderCommand::Submit {
                    id: OrderId(10),
                    symbol: sym("SPY"),
                    side: Side::Buy,
                    order_type: OrderType::Market,
                    tif: TimeInForce::Day,
                    qty: qt(1),
                },
                OrderCommand::Submit {
                    id: OrderId(20),
                    symbol: sym("SPY"),
                    side: Side::Buy,
                    order_type: OrderType::Market,
                    tif: TimeInForce::Day,
                    qty: qt(2),
                },
            ],
        )],
    );
    assert_eq!(res.fills.len(), 2);
    assert_eq!(res.fills[0].order_id, OrderId(10));
    assert_eq!(res.fills[1].order_id, OrderId(20));
}

#[test]
fn bt028_bar_ctx_decision_time_matches_bar_available_ts() {
    struct CheckDtStrategy(bool);
    impl Strategy for CheckDtStrategy {
        fn on_bar_close(
            &mut self,
            ctx: &CausalContext<'_>,
            _portfolio: &PortfolioSnapshot,
        ) -> Vec<OrderCommand> {
            let latest = ctx.latest_bar(&sym("SPY")).expect("latest");
            if latest.available_ts().micros() > ctx.decision_time().micros() {
                self.0 = false;
            }
            Vec::new()
        }
    }
    let store = MarketDataStore::build(
        vec![inst("SPY", "2020-01-01")],
        sample_bars(),
        false,
        false,
        true,
    )
    .expect("store");
    let cfg = base_config(10_000);
    let mut strat = CheckDtStrategy(true);
    BacktestEngine::run(&cfg, &store, &mut strat).expect("run");
    assert!(strat.0);
}
