use std::collections::{BTreeMap, BTreeSet};

use parangsae_core::{DecisionTime, Observation, Price, Qty, Side, Symbol, UtcDate, SCALE};
use parangsae_sim::Cash;

use crate::clock::{CausalContext, LatencyModel};
use crate::corp_actions::{apply_corporate_action, CorporateAction};
use crate::data::MarketDataStore;
use crate::financing::{
    accrue_daily_financing, check_htb_locate, check_initial_margin, check_maintenance_margin,
    AccountRegime,
};
use crate::friction::{apply_slippage, compute_commission, FrictionConfig, SlippageModel};
use crate::ledger::{LotAccounting, PortfolioLedger, SettlementRule};
use crate::orders::{match_order_on_bar, transition_status, MatchOutcome};
use crate::types::{
    BacktestError, CorpActionRecord, FillRecord, FinancingRecord, MarginCallEvent, MarketBar,
    Order, OrderCommand, OrderId, OrderStatus, OrderType, SignedQty, TimeInForce,
};

/// Read-only portfolio state snapshot passed into `Strategy::on_bar_close`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PortfolioSnapshot {
    pub settled_cash: Cash,
    pub total_cash: Cash,
    pub equity: Cash,
    pub positions: BTreeMap<Symbol, SignedQty>,
    pub working_order_count: usize,
}

/// Pure causal strategy interface invoked strictly in Phase 3 (bar close).
pub trait Strategy {
    fn on_bar_close(
        &mut self,
        ctx: &CausalContext<'_>,
        portfolio: &PortfolioSnapshot,
    ) -> Vec<OrderCommand>;
}

/// Explicit engine configuration. Intentionally does NOT implement `Default`.
#[derive(Clone, Debug)]
pub struct BacktestConfig {
    pub initial_cash: Cash,
    pub friction: FrictionConfig,
    pub latency: LatencyModel,
    pub lot_accounting: LotAccounting,
    pub settlement: SettlementRule,
    pub regime: AccountRegime,
    pub max_bar_volume_participation_bps: Option<u32>,
    pub corporate_actions: Vec<CorporateAction>,
    pub reject_self_trade: bool,
    pub max_shadow_drift_ticks: i128,
}

/// Complete deterministic backtest output.
#[derive(Clone, Debug)]
pub struct BacktestResult {
    pub dates: Vec<UtcDate>,
    pub equity_curve: Vec<Cash>,
    pub daily_return_ticks: Vec<i64>,
    pub fills: Vec<FillRecord>,
    pub order_history: Vec<Order>,
    pub margin_calls: Vec<MarginCallEvent>,
    pub corp_action_events: Vec<CorpActionRecord>,
    pub financing_events: Vec<FinancingRecord>,
    pub conservation_max_drift_ticks: i128,
    pub final_ledger: PortfolioLedger,
}

pub struct BacktestEngine;

impl BacktestEngine {
    /// Runs the strict 3-phase bar loop:
    /// - Phase 1: Settlement due + Corporate Actions + Multi-day Financing/Borrow
    /// - Phase 2: Latency release + Order Matching + RegT Maintenance Margin Forced Liquidation
    /// - Phase 3: Mark-to-Market + Rational Shadow Conservation Check + Causal Strategy Evaluation
    pub fn run(
        config: &BacktestConfig,
        store: &MarketDataStore,
        strategy: &mut dyn Strategy,
    ) -> Result<BacktestResult, BacktestError> {
        let enforce_cash = matches!(config.regime, AccountRegime::CashZeroRebate);
        let mut ledger = PortfolioLedger::new(
            config.initial_cash,
            config.lot_accounting,
            config.settlement,
            enforce_cash,
        )?;

        let mut working_orders: Vec<Order> = Vec::new();
        let mut order_history: Vec<Order> = Vec::new();
        let mut seen_order_ids: BTreeSet<OrderId> = BTreeSet::new();
        let mut delisted: BTreeSet<Symbol> = BTreeSet::new();
        let mut marks: BTreeMap<Symbol, Price> = BTreeMap::new();
        let mut observations: BTreeMap<Symbol, Vec<Observation<MarketBar>>> = BTreeMap::new();

        let mut actions_by_date: BTreeMap<UtcDate, Vec<&CorporateAction>> = BTreeMap::new();
        for ca in &config.corporate_actions {
            actions_by_date
                .entry(ca.effective_date())
                .or_default()
                .push(ca);
        }

        let max_participation_bps = match config.friction.slippage {
            SlippageModel::VolumeShareQuadratic {
                max_participation_bps,
                ..
            } => Some(max_participation_bps),
            _ => config.max_bar_volume_participation_bps,
        };

        let mut equity_curve: Vec<Cash> = Vec::with_capacity(store.dates().len());
        let mut daily_return_ticks: Vec<i64> = Vec::with_capacity(store.dates().len());
        let mut fills: Vec<FillRecord> = Vec::new();
        let mut margin_calls: Vec<MarginCallEvent> = Vec::new();
        let mut corp_action_events: Vec<CorpActionRecord> = Vec::new();
        let mut financing_events: Vec<FinancingRecord> = Vec::new();
        let mut conservation_max_drift_ticks: i128 = 0;

        let mut prev_date: Option<UtcDate> = None;
        let mut prev_equity: i128 = i128::from(config.initial_cash.0);

        for (bar_idx, &date) in store.dates().iter().enumerate() {
            // --- PHASE 1: Settlement + Corporate Actions + Daily/Weekend Financing ---
            ledger.settle_due(date)?;

            if let Some(day_actions) = actions_by_date.get(&date) {
                for ca in day_actions {
                    let ref_px = marks.get(ca.symbol()).copied();
                    let outcome =
                        apply_corporate_action(ca, &mut ledger, &mut working_orders, ref_px)?;
                    corp_action_events.push(outcome.record);
                    if outcome.delisted {
                        delisted.insert(ca.symbol().clone());
                    }
                }
            }

            if let Some(prev) = prev_date {
                let delta_i64 = date.epoch_days().saturating_sub(prev.epoch_days()).max(0);
                let delta_days =
                    u32::try_from(delta_i64).map_err(|_| BacktestError::ArithmeticOverflow)?;
                let fin = accrue_daily_financing(
                    date,
                    delta_days,
                    config.regime,
                    &mut ledger,
                    store.instruments(),
                    &marks,
                )?;
                if fin.borrow_fee.0 != 0
                    || fin.margin_interest.0 != 0
                    || fin.cash_credit.0 != 0
                    || fin.short_rebate.0 != 0
                {
                    financing_events.push(fin);
                }
            }

            // --- PHASE 2: Order Matching + Margin Check ---
            let mut next_working = Vec::with_capacity(working_orders.len());
            for mut order in working_orders.drain(..) {
                if !order.status.is_working() {
                    order_history.push(order);
                    continue;
                }
                if delisted.contains(&order.symbol) {
                    order.status = transition_status(order.status, OrderStatus::Canceled)?;
                    order.reject_reason = Some("delisted");
                    order_history.push(order);
                    continue;
                }
                if bar_idx < order.release_bar_idx {
                    next_working.push(order);
                    continue;
                }
                let Some(bar) = store.bar_on(&order.symbol, date) else {
                    next_working.push(order);
                    continue;
                };
                match match_order_on_bar(&order, bar, max_participation_bps)? {
                    MatchOutcome::Fill {
                        qty,
                        raw_price,
                        is_maker,
                    } => {
                        let (fill_price, slippage_cost) = apply_slippage(
                            config.friction.slippage,
                            order.side,
                            raw_price,
                            qty,
                            bar.volume,
                            None,
                        )?;
                        let fee = compute_commission(
                            config.friction.commission,
                            fill_price,
                            qty,
                            is_maker,
                        )?;
                        let inst = store.instrument(&order.symbol).ok_or_else(|| {
                            BacktestError::UnknownInstrument(order.symbol.clone())
                        })?;
                        let inserted_temp = if marks.contains_key(&order.symbol) {
                            false
                        } else {
                            marks.insert(order.symbol.clone(), bar.open);
                            true
                        };
                        let margin_res = check_initial_margin(
                            config.regime,
                            &ledger,
                            &marks,
                            &order.symbol,
                            order.side,
                            qty,
                            fill_price,
                        );
                        if inserted_temp {
                            marks.remove(&order.symbol);
                        }
                        if let Err(err) = check_htb_locate(
                            inst,
                            ledger.position_qty(&order.symbol),
                            order.side,
                            qty,
                        ) {
                            order.status = OrderStatus::Rejected;
                            order.reject_reason = Some(match err {
                                BacktestError::HtbLocateExceeded => "htb_locate_exceeded",
                                _ => "locate_rejected",
                            });
                            order_history.push(order);
                            continue;
                        }
                        if margin_res.is_err() {
                            order.status = OrderStatus::Rejected;
                            order.reject_reason = Some("insufficient_margin");
                            order_history.push(order);
                            continue;
                        }

                        let fill = FillRecord {
                            order_id: order.id,
                            symbol: order.symbol.clone(),
                            date,
                            bar_idx,
                            side: order.side,
                            qty,
                            raw_price,
                            fill_price,
                            slippage_cost,
                            fee,
                            is_maker,
                        };
                        match ledger.apply_fill(&fill) {
                            Ok(()) => {
                                let new_filled = order
                                    .filled_qty
                                    .ticks()
                                    .checked_add(qty.ticks())
                                    .ok_or(BacktestError::ArithmeticOverflow)?;
                                order.filled_qty = Qty::from_ticks(new_filled)
                                    .map_err(|_| BacktestError::ArithmeticOverflow)?;
                                fills.push(fill);
                                if order.filled_qty.ticks() >= order.qty.ticks() {
                                    order.status =
                                        transition_status(order.status, OrderStatus::Filled)?;
                                    order_history.push(order);
                                } else if matches!(order.tif, TimeInForce::Ioc | TimeInForce::Day) {
                                    order.status =
                                        transition_status(order.status, OrderStatus::Expired)?;
                                    order_history.push(order);
                                } else {
                                    order.status = transition_status(
                                        order.status,
                                        OrderStatus::PartiallyFilled,
                                    )?;
                                    next_working.push(order);
                                }
                            }
                            Err(BacktestError::InsufficientSettledCash) => {
                                order.status = OrderStatus::Rejected;
                                order.reject_reason = Some("insufficient_settled_cash");
                                order_history.push(order);
                            }
                            Err(other) => return Err(other),
                        }
                    }
                    MatchOutcome::NoFill { stop_triggered } => {
                        order.stop_triggered = stop_triggered;
                        next_working.push(order);
                    }
                    MatchOutcome::Expired => {
                        order.status = transition_status(order.status, OrderStatus::Expired)?;
                        order_history.push(order);
                    }
                }
            }
            working_orders = next_working;

            // Update marks with today's closes and expose strictly causal observations.
            let mut max_avail_us = i64::MIN;
            for sym in store.instruments().keys() {
                if let Some(bar) = store.bar_on(sym, date) {
                    if !delisted.contains(sym) {
                        marks.insert(sym.clone(), bar.close);
                    }
                    max_avail_us = max_avail_us.max(bar.timestamps.available_ts.micros().micros());
                    observations
                        .entry(sym.clone())
                        .or_default()
                        .push(Observation::new(bar.timestamps, bar.clone()));
                }
            }
            let decision_time =
                DecisionTime::from_micros(parangsae_core::UtcMicros::from_micros(max_avail_us));

            // RegT maintenance margin check & deterministic forced liquidation.
            let (ok, eq_before, maint_req) =
                check_maintenance_margin(config.regime, &ledger, &marks)?;
            if !ok {
                // Liquidate the largest gross position first at today's close until compliant.
                let mut candidates: Vec<(Symbol, i128, SignedQty, Price)> = ledger
                    .positions
                    .iter()
                    .filter(|(s, p)| !p.qty.is_zero() && !delisted.contains(*s))
                    .filter_map(|(s, p)| {
                        let px = *marks.get(s)?;
                        let mv = i128::from(p.qty.0).abs() * i128::from(px.ticks()) / SCALE;
                        Some((s.clone(), mv, p.qty, px))
                    })
                    .collect();
                candidates.sort_by(|a, b| b.1.cmp(&a.1).then_with(|| a.0.cmp(&b.0)));

                let mut liq_sym = None;
                let mut liq_qty = Qty::ZERO;
                for (sym, _mv, pos_qty, px) in candidates {
                    let side = if pos_qty.is_long() {
                        Side::Sell
                    } else {
                        Side::Buy
                    };
                    let qty = pos_qty.abs_qty()?;
                    let fee = compute_commission(config.friction.commission, px, qty, false)?;
                    let fill = FillRecord {
                        order_id: OrderId(0),
                        symbol: sym.clone(),
                        date,
                        bar_idx,
                        side,
                        qty,
                        raw_price: px,
                        fill_price: px,
                        slippage_cost: Cash(0),
                        fee,
                        is_maker: false,
                    };
                    ledger.apply_fill(&fill)?;
                    fills.push(fill);
                    liq_sym = Some(sym);
                    liq_qty = qty;
                    if check_maintenance_margin(config.regime, &ledger, &marks)?.0 {
                        break;
                    }
                }
                margin_calls.push(MarginCallEvent {
                    date,
                    bar_idx,
                    equity_before: eq_before,
                    maintenance_required: maint_req,
                    liquidated_symbol: liq_sym,
                    liquidated_qty: liq_qty,
                });
            }

            // --- PHASE 3: Mark-to-Market + Shadow Conservation + Causal Strategy ---
            let drift = ledger.assert_shadow_cash_conservation(config.max_shadow_drift_ticks)?;
            if drift > conservation_max_drift_ticks {
                conservation_max_drift_ticks = drift;
            }
            let equity = ledger.mark_equity(&marks)?;
            equity_curve.push(equity);
            let ret_ticks = if prev_equity > 0 {
                let num = (i128::from(equity.0) - prev_equity)
                    .checked_mul(SCALE)
                    .ok_or(BacktestError::ArithmeticOverflow)?;
                i64::try_from(num / prev_equity).map_err(|_| BacktestError::ArithmeticOverflow)?
            } else {
                0
            };
            daily_return_ticks.push(ret_ticks);
            prev_equity = i128::from(equity.0);

            let positions_map: BTreeMap<Symbol, SignedQty> = ledger
                .positions
                .iter()
                .filter(|(_, p)| !p.qty.is_zero())
                .map(|(s, p)| (s.clone(), p.qty))
                .collect();
            let snapshot = PortfolioSnapshot {
                settled_cash: ledger.settled_cash,
                total_cash: ledger.total_cash()?,
                equity,
                positions: positions_map,
                working_order_count: working_orders.len(),
            };
            let ctx = CausalContext::new(bar_idx, date, decision_time, &observations);
            let commands = strategy.on_bar_close(&ctx, &snapshot);

            for cmd in commands {
                match cmd {
                    OrderCommand::Submit {
                        id,
                        symbol,
                        side,
                        order_type,
                        tif,
                        qty,
                    } => {
                        if !seen_order_ids.insert(id) {
                            return Err(BacktestError::DuplicateOrderId(id));
                        }
                        if qty.ticks() <= 0 {
                            let mut rej = Order {
                                id,
                                symbol,
                                side,
                                order_type,
                                tif,
                                qty,
                                filled_qty: Qty::ZERO,
                                status: OrderStatus::PendingNew,
                                stop_triggered: false,
                                submitted_date: date,
                                submitted_bar_idx: bar_idx,
                                release_bar_idx: config.latency.release_bar(bar_idx),
                                reject_reason: Some("zero_qty"),
                            };
                            rej.status = transition_status(rej.status, OrderStatus::Rejected)?;
                            order_history.push(rej);
                            continue;
                        }
                        if !store.instruments().contains_key(&symbol) {
                            return Err(BacktestError::UnknownInstrument(symbol));
                        }
                        if delisted.contains(&symbol) {
                            let mut rej = Order {
                                id,
                                symbol,
                                side,
                                order_type,
                                tif,
                                qty,
                                filled_qty: Qty::ZERO,
                                status: OrderStatus::PendingNew,
                                stop_triggered: false,
                                submitted_date: date,
                                submitted_bar_idx: bar_idx,
                                release_bar_idx: config.latency.release_bar(bar_idx),
                                reject_reason: Some("asset_delisted"),
                            };
                            rej.status = transition_status(rej.status, OrderStatus::Rejected)?;
                            order_history.push(rej);
                            continue;
                        }
                        if config.reject_self_trade {
                            let opposite_resting = working_orders.iter().any(|w| {
                                w.status.is_working() && w.symbol == symbol && w.side != side
                            });
                            if opposite_resting {
                                let mut rej = Order {
                                    id,
                                    symbol,
                                    side,
                                    order_type,
                                    tif,
                                    qty,
                                    filled_qty: Qty::ZERO,
                                    status: OrderStatus::PendingNew,
                                    stop_triggered: false,
                                    submitted_date: date,
                                    submitted_bar_idx: bar_idx,
                                    release_bar_idx: config.latency.release_bar(bar_idx),
                                    reject_reason: Some("self_trade"),
                                };
                                rej.status = transition_status(rej.status, OrderStatus::Rejected)?;
                                order_history.push(rej);
                                continue;
                            }
                        }
                        let mut order = Order {
                            id,
                            symbol,
                            side,
                            order_type,
                            tif,
                            qty,
                            filled_qty: Qty::ZERO,
                            status: OrderStatus::PendingNew,
                            stop_triggered: false,
                            submitted_date: date,
                            submitted_bar_idx: bar_idx,
                            release_bar_idx: config.latency.release_bar(bar_idx),
                            reject_reason: None,
                        };
                        order.status = transition_status(order.status, OrderStatus::Accepted)?;
                        working_orders.push(order);
                    }
                    OrderCommand::Cancel { id } => {
                        if let Some(pos) = working_orders.iter().position(|o| o.id == id) {
                            let mut ord = working_orders.remove(pos);
                            ord.status = transition_status(ord.status, OrderStatus::Canceled)?;
                            order_history.push(ord);
                        }
                    }
                    OrderCommand::Amend {
                        id,
                        new_price,
                        new_qty,
                    } => {
                        if let Some(ord) = working_orders.iter_mut().find(|o| o.id == id) {
                            if let Some(nq) = new_qty {
                                if nq.ticks() > ord.filled_qty.ticks() {
                                    ord.qty = nq;
                                }
                            }
                            if let Some(np) = new_price {
                                ord.order_type = match ord.order_type {
                                    OrderType::Limit(_) => OrderType::Limit(np),
                                    OrderType::Stop(_) => OrderType::Stop(np),
                                    OrderType::StopLimit { stop, .. } => {
                                        OrderType::StopLimit { stop, limit: np }
                                    }
                                    other => other,
                                };
                            }
                            ord.status = transition_status(ord.status, OrderStatus::Replaced)?;
                            ord.status = transition_status(ord.status, OrderStatus::Accepted)?;
                        }
                    }
                }
            }

            prev_date = Some(date);
        }

        order_history.extend(working_orders);

        Ok(BacktestResult {
            dates: store.dates().to_vec(),
            equity_curve,
            daily_return_ticks,
            fills,
            order_history,
            margin_calls,
            corp_action_events,
            financing_events,
            conservation_max_drift_ticks,
            final_ledger: ledger,
        })
    }
}

/// Asserts exact prefix-truncation invariance: running on the full dataset and
/// truncating `equity_curve[..k]` equals running purely on the prefix `dates[..k]`.
pub fn verify_prefix_invariance<F>(
    config: &BacktestConfig,
    full_store: &MarketDataStore,
    prefix_store: &MarketDataStore,
    mut make_strategy: F,
) -> Result<(), BacktestError>
where
    F: FnMut() -> Box<dyn Strategy>,
{
    let k = prefix_store.dates().len();
    let full = BacktestEngine::run(config, full_store, make_strategy().as_mut())?;
    let pref = BacktestEngine::run(config, prefix_store, make_strategy().as_mut())?;
    if full.equity_curve.len() < k || full.equity_curve[..k] != pref.equity_curve[..k] {
        return Err(BacktestError::LookaheadViolation);
    }
    Ok(())
}

/// Asserts future-mutation invariance: mutating bars strictly after `cutoff_idx`
/// cannot change `equity_curve[..=cutoff_idx]`.
pub fn verify_future_mutation_invariance<F>(
    config: &BacktestConfig,
    base_store: &MarketDataStore,
    mutated_store: &MarketDataStore,
    cutoff_idx: usize,
    mut make_strategy: F,
) -> Result<(), BacktestError>
where
    F: FnMut() -> Box<dyn Strategy>,
{
    let base = BacktestEngine::run(config, base_store, make_strategy().as_mut())?;
    let mutated = BacktestEngine::run(config, mutated_store, make_strategy().as_mut())?;
    if base.equity_curve[..=cutoff_idx] != mutated.equity_curve[..=cutoff_idx] {
        return Err(BacktestError::LookaheadViolation);
    }
    Ok(())
}
