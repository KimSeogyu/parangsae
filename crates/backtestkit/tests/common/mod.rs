#![allow(dead_code)]

use parangsae_backtestkit::{
    AccountRegime, BacktestConfig, BacktestEngine, BacktestResult, FrictionConfig,
    InstrumentConfig, LatencyModel, LotAccounting, MarketBar, MarketDataStore, Order, OrderCommand,
    OrderId, OrderStatus, OrderType, PortfolioSnapshot, SettlementRule, Strategy, TimeInForce,
};
use parangsae_core::{
    AssetCluster, AvailableTs, EventTs, Price, Qty, ReceivedTs, Side, Symbol, Timestamps, UtcDate,
    UtcMicros, SCALE,
};
use parangsae_sim::Cash;

pub const UNIT: i64 = SCALE as i64;

pub fn sym(name: &str) -> Symbol {
    Symbol::new(name).expect("valid symbol")
}

pub fn d(text: &str) -> UtcDate {
    UtcDate::parse(text).expect("valid date")
}

pub fn px(whole: i64) -> Price {
    Price::from_ticks(whole * UNIT).expect("valid price")
}

pub fn px_cents(dollars: i64, cents: i64) -> Price {
    Price::from_ticks(dollars * UNIT + cents * (UNIT / 100)).expect("valid cents")
}

pub fn qt(whole: i64) -> Qty {
    Qty::from_ticks(whole * UNIT).expect("valid qty")
}

pub fn cash(whole: i64) -> Cash {
    Cash(whole * UNIT)
}

pub fn ts_at(micros: i64) -> Timestamps {
    let t = UtcMicros::from_micros(micros);
    Timestamps {
        event_ts: EventTs::from_micros(t),
        available_ts: AvailableTs::from_micros(t),
        received_ts: ReceivedTs::from_micros(t),
    }
}

#[allow(clippy::too_many_arguments)]
pub fn bar(
    symbol: &str,
    date: &str,
    day_seq: i64,
    o: i64,
    h: i64,
    l: i64,
    c: i64,
    v: i64,
) -> MarketBar {
    MarketBar {
        symbol: sym(symbol),
        date: d(date),
        timestamps: ts_at((day_seq + 1) * 86_400_000_000),
        open: px(o),
        high: px(h),
        low: px(l),
        close: px(c),
        volume: qt(v),
        is_halted: false,
    }
}

pub fn inst(symbol: &str, ipo: &str) -> InstrumentConfig {
    InstrumentConfig::equity_default(sym(symbol), AssetCluster::BroadIndex, d(ipo))
}

pub fn base_config(initial_whole: i64) -> BacktestConfig {
    BacktestConfig {
        initial_cash: cash(initial_whole),
        friction: FrictionConfig::explicit_zero(),
        latency: LatencyModel::NextBar,
        lot_accounting: LotAccounting::AverageCost,
        settlement: SettlementRule::T0,
        regime: AccountRegime::CashZeroRebate,
        max_bar_volume_participation_bps: None,
        corporate_actions: Vec::new(),
        reject_self_trade: true,
        max_shadow_drift_ticks: 100,
    }
}

pub fn working_order(
    id: u64,
    symbol: &str,
    side: Side,
    order_type: OrderType,
    tif: TimeInForce,
    qty: Qty,
) -> Order {
    Order {
        id: OrderId(id),
        symbol: sym(symbol),
        side,
        order_type,
        tif,
        qty,
        filled_qty: Qty::ZERO,
        status: OrderStatus::Accepted,
        stop_triggered: false,
        submitted_date: d("2024-01-01"),
        submitted_bar_idx: 0,
        release_bar_idx: 1,
        reject_reason: None,
    }
}

pub struct ScriptedStrategy {
    pub steps: Vec<(usize, Vec<OrderCommand>)>,
}

impl Strategy for ScriptedStrategy {
    fn on_bar_close(
        &mut self,
        ctx: &parangsae_backtestkit::CausalContext<'_>,
        _portfolio: &PortfolioSnapshot,
    ) -> Vec<OrderCommand> {
        for (idx, cmds) in &self.steps {
            if *idx == ctx.bar_idx() {
                return cmds.clone();
            }
        }
        Vec::new()
    }
}

pub fn run_script(
    cfg: &BacktestConfig,
    store: &MarketDataStore,
    steps: Vec<(usize, Vec<OrderCommand>)>,
) -> BacktestResult {
    let mut strat = ScriptedStrategy { steps };
    BacktestEngine::run(cfg, store, &mut strat).expect("backtest run")
}
