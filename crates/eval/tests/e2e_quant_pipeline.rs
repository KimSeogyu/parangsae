//! End-to-end integration test chaining all four refactored layers:
//! `parangsae-pit` -> `parangsae-backtestkit` -> `parangsae-forward-ledger` -> `parangsae-eval`.

use parangsae_backtestkit::{
    AccountRegime, BacktestConfig, BacktestEngine, CausalContext, CorporateAction, FrictionConfig,
    InstrumentConfig, LatencyModel, LotAccounting, MarketBar, MarketDataStore, OrderCommand,
    OrderId, OrderType, PortfolioSnapshot, SettlementRule, Strategy, TimeInForce,
};
use parangsae_core::{
    AssetCluster, AvailableTs, EventTs, Price, Qty, ReceivedTs, Side, Symbol, Timestamps, UtcDate,
    UtcMicros, SCALE,
};
use parangsae_eval::{
    annualized_sharpe, evaluate_strict_gate_v2, max_drawdown, return_ticks_to_f64, GateVerdict,
    StrategyEvalInput, StrictGateConfig,
};
use parangsae_forward_ledger::{
    append_idempotent, read_rows, AppendOutcome, ForwardLedgerError, LedgerRow,
};
use parangsae_pit::{select_latest_pit, PeriodKey, RawFact, SplitRatio};
use parangsae_sim::Cash;
use serde::{Deserialize, Serialize};
use tempfile::tempdir;

const UNIT: i64 = SCALE as i64;

fn d(s: &str) -> UtcDate {
    UtcDate::parse(s).expect("date")
}

fn sym(s: &str) -> Symbol {
    Symbol::new(s).expect("sym")
}

fn px(w: i64) -> Price {
    Price::from_ticks(w * UNIT).expect("px")
}

fn qt(w: i64) -> Qty {
    Qty::from_ticks(w * UNIT).expect("qt")
}

fn bar(symbol: &str, date: &str, seq: i64, o: i64, h: i64, l: i64, c: i64) -> MarketBar {
    let t = UtcMicros::from_micros((seq + 1) * 86_400_000_000);
    MarketBar {
        symbol: sym(symbol),
        date: d(date),
        timestamps: Timestamps {
            event_ts: EventTs::from_micros(t),
            available_ts: AvailableTs::from_micros(t),
            received_ts: ReceivedTs::from_micros(t),
        },
        open: px(o),
        high: px(h),
        low: px(l),
        close: px(c),
        volume: qt(10_000),
        is_halted: false,
    }
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
struct DailyForwardState {
    equity_ticks: i64,
    shares_ticks: i64,
    fills_count: usize,
}

struct BuyHoldOnce(bool);

impl Strategy for BuyHoldOnce {
    fn on_bar_close(
        &mut self,
        _ctx: &CausalContext<'_>,
        _portfolio: &PortfolioSnapshot,
    ) -> Vec<OrderCommand> {
        if self.0 {
            self.0 = false;
            vec![OrderCommand::Submit {
                id: OrderId(1),
                symbol: sym("AAPL"),
                side: Side::Buy,
                order_type: OrderType::Market,
                tif: TimeInForce::Day,
                qty: qt(10),
            }]
        } else {
            Vec::new()
        }
    }
}

#[test]
fn e2e_pit_to_backtest_to_forward_ledger_to_strict_gate() {
    // 1. PIT fundamental filter excludes future restatement.
    let raw_facts = vec![
        RawFact {
            start: d("2023-01-01"),
            end: d("2023-12-31"),
            filed: d("2024-01-02"),
            form: "10-K".to_owned(),
            value_ticks: 100 * SCALE,
        },
        RawFact {
            start: d("2023-01-01"),
            end: d("2023-12-31"),
            filed: d("2024-06-01"),
            form: "10-K/A".to_owned(),
            value_ticks: 80 * SCALE,
        },
    ];
    let pit = select_latest_pit(&raw_facts, d("2024-01-10")).expect("pit");
    let key = PeriodKey {
        start: d("2023-01-01"),
        end: d("2023-12-31"),
    };
    assert_eq!(pit[&key].value_ticks, 100 * SCALE);

    // 2. Run pure fixed-point multi-asset backtest with 2:1 split + dividend.
    let inst =
        InstrumentConfig::equity_default(sym("AAPL"), AssetCluster::UsEquityBeta, d("2010-01-01"));
    let bars = vec![
        bar("AAPL", "2024-01-02", 0, 200, 202, 198, 200),
        bar("AAPL", "2024-01-03", 1, 200, 206, 199, 204),
        bar("AAPL", "2024-01-04", 2, 102, 106, 101, 105), // 2:1 split day
        bar("AAPL", "2024-01-05", 3, 104, 108, 103, 107), // $1 dividend ex/pay
    ];
    let store = MarketDataStore::build(vec![inst], bars, false, false, true).expect("store");
    let cfg = BacktestConfig {
        initial_cash: Cash(10_000 * UNIT),
        friction: FrictionConfig::fixed_bps(2, 2),
        latency: LatencyModel::NextBar,
        lot_accounting: LotAccounting::AverageCost,
        settlement: SettlementRule::T1,
        regime: AccountRegime::reg_t_standard(500, 0, 0),
        max_bar_volume_participation_bps: Some(1_000),
        corporate_actions: vec![
            CorporateAction::Split {
                symbol: sym("AAPL"),
                ex_date: d("2024-01-04"),
                ratio: SplitRatio::new(2, 1).expect("2:1"),
            },
            CorporateAction::CashDividend {
                symbol: sym("AAPL"),
                ex_date: d("2024-01-05"),
                pay_date: d("2024-01-05"),
                amount_per_share_ticks: UNIT,
            },
        ],
        reject_self_trade: true,
        max_shadow_drift_ticks: 0,
    };
    let bt = BacktestEngine::run(&cfg, &store, &mut BuyHoldOnce(true)).expect("bt");
    assert_eq!(bt.conservation_max_drift_ticks, 0);
    assert_eq!(bt.final_ledger.position_qty(&sym("AAPL")).0, 20 * UNIT);
    assert_eq!(bt.final_ledger.total_dividends, Cash(20 * UNIT));

    // 3. Persist daily state into idempotent forward-paper ledger & verify conflict rejection.
    let dir = tempdir().expect("tempdir");
    let ledger_path = dir.path().join("forward.jsonl");
    let snap_path = dir.path().join("latest.json");
    let final_state = DailyForwardState {
        equity_ticks: bt.equity_curve.last().expect("eq").0,
        shares_ticks: bt.final_ledger.position_qty(&sym("AAPL")).0,
        fills_count: bt.fills.len(),
    };
    let (_r0, out0) = append_idempotent(
        &ledger_path,
        Some(&snap_path),
        d("2024-01-05"),
        final_state.clone(),
    )
    .expect("append");
    assert_eq!(out0, AppendOutcome::Appended { day: 0 });
    let (_r0_dup, out_dup) = append_idempotent(
        &ledger_path,
        Some(&snap_path),
        d("2024-01-05"),
        final_state.clone(),
    )
    .expect("idempotent");
    assert_eq!(out_dup, AppendOutcome::IdempotentNoOp { day: 0 });

    let mut tampered = final_state.clone();
    tampered.equity_ticks += 1;
    let err = append_idempotent(&ledger_path, Some(&snap_path), d("2024-01-05"), tampered)
        .expect_err("conflict");
    assert!(matches!(err, ForwardLedgerError::Conflict { .. }));
    let rows: Vec<LedgerRow<DailyForwardState>> = read_rows(&ledger_path).expect("rows");
    assert_eq!(rows.len(), 1);
    assert_eq!(rows[0].state, final_state);

    // 4. Bridge fixed-point returns into `parangsae-eval` and confirm short sample fails closed.
    let rets = return_ticks_to_f64(&bt.daily_return_ticks);
    let sr = annualized_sharpe(&rets, 0.0, 252.0);
    let mdd = max_drawdown(&rets);
    assert!(sr.is_finite() && mdd.is_finite());

    let gate = evaluate_strict_gate_v2(
        &StrictGateConfig::institutional_v2(),
        &StrategyEvalInput {
            sample_days: rets.len(),
            sharpe_10bp: sr,
            sharpe_20bp: sr * 0.9,
            dsr: 0.99,
            fdr_q: 0.01,
            pbo: 0.05,
            hac_alpha_tstat: 3.0,
            idio_var_share: 0.8,
            p7d_signal_perm: 0.01,
            p7d_idio: 0.01,
            boot_mdd_95: mdd,
            tuw_95_days: 10,
            hhi: 0.2,
            tail_corr_spy5: 0.1,
            daily_vs_monthly_sr_ratio: 1.0,
            uses_excess_return_sharpe: true,
            uses_sample_std: true,
            uses_hac_or_non_overlapping: true,
        },
    );
    assert_eq!(gate.verdict, GateVerdict::Fail); // 4-day sample MUST fail closed!
}
