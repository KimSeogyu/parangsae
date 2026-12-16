//! Seeded determinitic simulation of the PM carry engine against a
//! simulated venue.
//!
//! A self-contained xorshift64 drives 250 seeds over three symbols. The venue
//! answers only the orders the engine asked for: partial maker fills, maker
//! cancels, transient and persistent spot IOC misses, auto-close fills, clock
//! advances, marks with +50% rallies and basis shocks, negative-USDT interest
//! hours, funding settlements, watchdog disconnects, and operator resets.
//! Every step checks the safety invariants, and every seed runs twice to prove
//! the trace is byte-identical.

use std::collections::BTreeMap;

use parangsae_core::pm_universe::PmUniverse;
use parangsae_core::pm_universe::PmUniverseError;
use parangsae_core::{Price, Qty, Ratio, Side, Symbol, SCALE};
use parangsae_execution::pm_carry::{
    CarryIntent, HedgePolicy, PmCarryEngine, PmExecAction, PmExecError, PmPreparedSlice, SlicePhase,
};
use parangsae_execution::Mono;
use parangsae_risk::pm_gate::{PmHaltCause, PmRiskError, PmRiskGate, PmRiskLimits, PmRiskMode};
use parangsae_risk::HaltEpoch;
use parangsae_sim::pm_carry::{PmCarryLedger, PmFeeSchedule, PmMarks, PmSymbolSpec};
use parangsae_sim::{Cash, FeeBps};

const SEEDS: u64 = 250;
const STEPS: usize = 400;
const UNIT: i64 = 100_000_000;
const INITIAL_USDT: i64 = 8_000 * UNIT;
const SPOT_FEE_BPS: i64 = 10;
const MAKER_FEE_BPS: i64 = 2;
const TAKER_FEE_BPS: i64 = 5;

/// (symbol, start price in whole USDT, slice cap, perp step), lots at `10^8`.
const BOOK: [(&str, i64, i64, i64); 3] = [
    ("BTCUSDT", 60_000, 3_000_000, 100_000),
    ("ETHUSDT", 3_000, 60_000_000, 100_000),
    ("SOLUSDT", 150, 1_200_000_000, 100_000_000),
];

struct Rng(u64);

impl Rng {
    fn new(seed: u64) -> Self {
        Self(seed.wrapping_mul(0x9E37_79B9_7F4A_7C15) | 1)
    }
    fn next(&mut self) -> u64 {
        let mut x = self.0;
        x ^= x << 13;
        x ^= x >> 7;
        x ^= x << 17;
        self.0 = x;
        x
    }
    fn below(&mut self, n: u64) -> u64 {
        self.next() % n
    }
    fn pct(&mut self, p: u64) -> bool {
        self.below(100) < p
    }
    fn range(&mut self, lo: i64, hi: i64) -> i64 {
        lo + i64::try_from(self.below(u64::try_from(hi - lo + 1).unwrap())).unwrap()
    }
}

/// Orders the venue holds for one symbol.
#[derive(Default)]
struct Venue {
    /// Remaining maker quantity and its limit price.
    maker: Option<(Qty, Price)>,
    ioc: Option<Qty>,
    flatten: Option<Qty>,
    /// Every spot IOC of the current slice misses.
    persistent_miss: bool,
}

#[derive(Default, Debug)]
struct Stats {
    steps: u64,
    open_dispatched: u64,
    open_refused_outside_normal: u64,
    partial_maker_fills: u64,
    ioc_misses: u64,
    hedge_recovered_after_retry: u64,
    flatten_on_exhaustion: u64,
    flatten_on_window: u64,
    halts_drawdown: u64,
    delever_entries: u64,
    watchdogs: u64,
    resets: u64,
    rallies: u64,
    interest_charged_steps: u64,
    funding_settlements: u64,
    cap_refusals: u64,
}

struct Sim {
    rng: Rng,
    engine: PmCarryEngine,
    symbols: Vec<Symbol>,
    venues: BTreeMap<Symbol, Venue>,
    prepared: Vec<PmPreparedSlice>,
    now: u64,
    /// USDT moved by spot fills, and fees paid on perp fills.
    spot_flows: i64,
    perp_fees: i64,
    stats: Stats,
}

fn sym(name: &str) -> Symbol {
    Symbol::new(name).unwrap()
}

fn perp_step(symbol: &Symbol) -> i64 {
    BOOK.iter()
        .find(|(name, ..)| *name == symbol.as_str())
        .map(|row| row.3)
        .unwrap()
}

fn qty(ticks: i64) -> Qty {
    Qty::from_ticks(ticks).unwrap()
}

fn fee(px: Price, q: Qty, bps: i64) -> Cash {
    let notional = i128::from(px.ticks()) * i128::from(q.ticks()) / SCALE;
    Cash(i64::try_from(notional * i128::from(bps) / 10_000).unwrap())
}

/// The ledger's spot cash rule: buys pay the ceiling, sells receive the floor.
fn spot_flow(side: Side, px: Price, q: Qty, paid: Cash) -> i64 {
    let product = i128::from(px.ticks()) * i128::from(q.ticks());
    match side {
        Side::Buy => -(i64::try_from((product + SCALE - 1) / SCALE).unwrap() + paid.0),
        Side::Sell => i64::try_from(product / SCALE).unwrap() - paid.0,
    }
}

fn build(seed: u64) -> PmCarryEngine {
    let universe = PmUniverse::default_large_cap_whitelist().unwrap();
    let mut specs = BTreeMap::new();
    let mut caps = BTreeMap::new();
    let mut marks: PmMarks = BTreeMap::new();
    let mut rules = Vec::new();
    for (name, whole, cap, _) in BOOK {
        let rule = universe.rule(&sym(name)).unwrap().clone();
        specs.insert(
            sym(name),
            PmSymbolSpec {
                symbol: sym(name),
                collateral_ratio_bps: rule.collateral_ratio_bps,
                maint_margin_bps: rule.maint_margin_bps,
            },
        );
        caps.insert(sym(name), qty(cap));
        let px = Price::from_ticks(whole * UNIT).unwrap();
        marks.insert(sym(name), (px, px));
        rules.push(rule);
    }
    let fees = PmFeeSchedule {
        spot_taker_bps: FeeBps(10),
        perp_maker_bps: FeeBps(2),
        perp_taker_bps: FeeBps(5),
        negative_usdt_hourly_rate: Ratio::from_ticks(2_000),
    };
    // Odd seeds run the blueprint buffer; even seeds let USDT go negative.
    let (weight, buffer) = if seed % 2 == 1 {
        (4_000, 1_000)
    } else {
        (5_000, 0)
    };
    let limits = PmRiskLimits {
        uni_mmr_delever_bps: 25_000,
        uni_mmr_emergency_bps: 18_000,
        drawdown_delever_bps: 400,
        drawdown_emergency_bps: 600,
        max_symbol_weight_bps: weight,
        min_usdt_buffer_bps: buffer,
        max_slice_notional_ticks: 2_000 * UNIT,
    };
    let ledger = PmCarryLedger::new(Cash(INITIAL_USDT), specs, fees).unwrap();
    let gate = PmRiskGate::new(limits, INITIAL_USDT).unwrap();
    PmCarryEngine::new(
        HedgePolicy::default(),
        caps,
        ledger,
        gate,
        PmUniverse::new(rules).unwrap(),
        marks,
        Mono::from_micros(0),
    )
    .unwrap()
}

fn allowed_prepare_error(err: &PmExecError) -> bool {
    matches!(
        err,
        PmExecError::SliceActive
            | PmExecError::SliceQtyLimit
            | PmExecError::InsufficientPosition
            | PmExecError::Universe(PmUniverseError::BelowMinNotional { .. })
            | PmExecError::Risk(
                PmRiskError::ModeBlocksOpen(_)
                    | PmRiskError::ConcentrationLimit
                    | PmRiskError::UsdtBufferLow
                    | PmRiskError::SliceNotionalLimit
            )
    )
}

fn allowed_dispatch_error(err: &PmExecError) -> bool {
    matches!(
        err,
        PmExecError::SliceActive
            | PmExecError::InsufficientPosition
            | PmExecError::Risk(
                PmRiskError::ModeBlocksOpen(_)
                    | PmRiskError::EpochMismatch
                    | PmRiskError::UnknownTicket
            )
    )
}

impl Sim {
    fn new(seed: u64) -> Self {
        let symbols: Vec<Symbol> = BOOK.iter().map(|(name, ..)| sym(name)).collect();
        Self {
            rng: Rng::new(seed),
            engine: build(seed),
            venues: symbols
                .iter()
                .map(|s| (s.clone(), Venue::default()))
                .collect(),
            symbols,
            prepared: Vec::new(),
            now: 0,
            spot_flows: 0,
            perp_fees: 0,
            stats: Stats::default(),
        }
    }

    fn mono(&self) -> Mono {
        Mono::from_micros(self.now)
    }

    /// A symbol the event can act on, so venue events are not wasted on
    /// symbols without a matching order.
    fn pick(&mut self, kind: Event) -> Symbol {
        let wants = |venue: &Venue| match kind {
            Event::MakerFill | Event::MakerCancel => venue.maker.is_some(),
            Event::IocReport => venue.ioc.is_some(),
            Event::FlattenFill => venue.flatten.is_some(),
            _ => true,
        };
        let mut pool: Vec<Symbol> = self
            .venues
            .iter()
            .filter(|(_, venue)| wants(venue))
            .map(|(symbol, _)| symbol.clone())
            .collect();
        if pool.is_empty() {
            pool.clone_from(&self.symbols);
        }
        let i = usize::try_from(self.rng.below(pool.len() as u64)).unwrap();
        pool.swap_remove(i)
    }

    fn marks(&self, symbol: &Symbol) -> (Price, Price) {
        self.engine.marks()[symbol]
    }

    fn venue(&mut self, symbol: &Symbol) -> &mut Venue {
        self.venues.get_mut(symbol).unwrap()
    }

    /// Records the orders the engine asked for on the simulated venue.
    fn absorb(&mut self, actions: &[PmExecAction]) {
        for action in actions {
            match action {
                PmExecAction::SubmitPerpMaker {
                    symbol,
                    qty,
                    limit_price,
                    ..
                } => {
                    let persistent = self.rng.pct(8);
                    let venue = self.venue(symbol);
                    venue.maker = Some((*qty, *limit_price));
                    venue.persistent_miss = persistent;
                }
                PmExecAction::SubmitSpotIoc { symbol, qty, .. } => {
                    self.venue(symbol).ioc = Some(*qty);
                }
                PmExecAction::CancelAllOpen => {
                    for venue in self.venues.values_mut() {
                        venue.maker = None;
                    }
                }
                PmExecAction::SubmitPerpMarketAutoFlatten { symbol, qty, .. } => {
                    let venue = self.venue(symbol);
                    // The auto-close abandons the in-flight IOC unfilled.
                    venue.ioc = None;
                    venue.maker = None;
                    venue.flatten = Some(*qty);
                }
            }
        }
    }

    fn step(&mut self) {
        self.now += u64::try_from(self.rng.range(0, 150_000)).unwrap();
        let mode_before = self.engine.risk_mode();
        let epoch_before = self.engine.halt_epoch();
        let roll = self.rng.below(100);
        let kind = match roll {
            0..=13 => Event::PrepareOpen,
            14..=16 => Event::PrepareReduce,
            17..=30 => Event::Dispatch,
            31..=46 => Event::MakerFill,
            47..=48 => Event::MakerCancel,
            49..=72 => Event::IocReport,
            73..=78 => Event::FlattenFill,
            79..=82 => Event::Tick,
            83..=89 => Event::Mark,
            90..=92 => Event::Interest,
            93..=95 => Event::Funding,
            96 => Event::Watchdog,
            _ => Event::Reset,
        };
        let actions = self.run(kind, mode_before);
        self.check(kind, &actions, mode_before, epoch_before);
        self.stats.steps += 1;
    }

    fn run(&mut self, kind: Event, mode_before: PmRiskMode) -> Vec<PmExecAction> {
        let now = self.mono();
        let symbol = self.pick(kind);
        let result = match kind {
            Event::PrepareOpen | Event::PrepareReduce => {
                self.prepare(kind, &symbol);
                return Vec::new();
            }
            Event::Dispatch => return self.dispatch(mode_before),
            Event::MakerFill => match self.venues[&symbol].maker {
                Some((left, px)) => {
                    let step = perp_step(&symbol);
                    let lots = self.rng.range(1, (left.ticks() / step).max(1)) * step;
                    let fill = qty(lots.min(left.ticks()));
                    let rest = left.ticks() - fill.ticks();
                    self.venue(&symbol).maker = (rest > 0).then(|| (qty(rest), px));
                    if rest > 0 {
                        self.stats.partial_maker_fills += 1;
                    }
                    let paid = fee(px, fill, MAKER_FEE_BPS);
                    self.perp_fees += paid.0;
                    self.engine.on_perp_fill(&symbol, fill, px, paid, now)
                }
                None => return Vec::new(),
            },
            Event::MakerCancel => match self.venue(&symbol).maker.take() {
                Some(_) => self.engine.on_maker_canceled(&symbol, now),
                None => return Vec::new(),
            },
            Event::IocReport => match self.venue(&symbol).ioc.take() {
                Some(requested) => self.ioc(&symbol, requested, now),
                None => return Vec::new(),
            },
            Event::FlattenFill => match self.venue(&symbol).flatten.take() {
                Some(left) => {
                    let lots = if self.rng.pct(30) && left.ticks() > 1 {
                        left.ticks() / 2
                    } else {
                        left.ticks()
                    };
                    let fill = qty(lots);
                    if lots < left.ticks() {
                        self.venue(&symbol).flatten = Some(qty(left.ticks() - lots));
                    }
                    let (_, perp) = self.marks(&symbol);
                    let paid = fee(perp, fill, TAKER_FEE_BPS);
                    self.perp_fees += paid.0;
                    self.engine.on_flatten_fill(&symbol, fill, perp, paid, now)
                }
                None => return Vec::new(),
            },
            Event::Tick => {
                self.now += u64::try_from(self.rng.range(0, 1_500_000)).unwrap();
                self.engine.on_tick(self.mono())
            }
            Event::Mark => self.mark(&symbol, now),
            Event::Interest => {
                let before = self.engine.ledger().state().interest_paid;
                let hours = u32::try_from(self.rng.range(1, 8)).unwrap();
                let out = self.engine.on_interest_hours(hours, now);
                if self.engine.ledger().state().interest_paid > before {
                    self.stats.interest_charged_steps += 1;
                }
                out
            }
            Event::Funding => {
                self.stats.funding_settlements += 1;
                let rate = Ratio::from_ticks(self.rng.range(-10_000, 30_000));
                self.engine.on_funding(&symbol, rate, now)
            }
            Event::Watchdog => {
                if !self.rng.pct(30) {
                    return Vec::new();
                }
                self.stats.watchdogs += 1;
                self.engine.on_watchdog_timeout(now)
            }
            Event::Reset => {
                if matches!(self.engine.risk_mode(), PmRiskMode::Normal) {
                    return Vec::new();
                }
                match self.engine.operator_reset(now) {
                    Ok(()) => self.stats.resets += 1,
                    Err(
                        PmExecError::UnhedgedExposure | PmExecError::Risk(PmRiskError::ResetUnsafe),
                    ) => {}
                    Err(err) => panic!("operator reset failed: {err:?}"),
                }
                return Vec::new();
            }
        };
        let actions = result.unwrap_or_else(|err| panic!("{kind:?} on {symbol} failed: {err:?}"));
        self.absorb(&actions);
        actions
    }

    fn prepare(&mut self, kind: Event, symbol: &Symbol) {
        if self.prepared.len() >= 3 {
            drop(self.prepared.remove(0));
        }
        let cap = self.engine.slice_cap(symbol).unwrap().ticks();
        let (intent, lots) = if kind == Event::PrepareOpen {
            // Up to 1.5 caps, so the cap refusal is exercised.
            (CarryIntent::OpenCarry, cap / 10 * self.rng.range(1, 15))
        } else {
            let pos = self.engine.ledger().state().positions[symbol];
            let held = pos.spot_qty.min(pos.perp_short_qty).ticks();
            (CarryIntent::ReduceCarry, (held / 2).max(cap / 10))
        };
        let (_, perp) = self.marks(symbol);
        match self.engine.prepare_slice(symbol, intent, qty(lots), perp) {
            Ok(prepared) => self.prepared.push(prepared),
            Err(PmExecError::SliceQtyLimit) => self.stats.cap_refusals += 1,
            Err(err) => assert!(allowed_prepare_error(&err), "prepare failed: {err:?}"),
        }
    }

    fn dispatch(&mut self, mode_before: PmRiskMode) -> Vec<PmExecAction> {
        if self.prepared.is_empty() {
            return Vec::new();
        }
        let i = usize::try_from(self.rng.below(self.prepared.len() as u64)).unwrap();
        let prepared = self.prepared.remove(i);
        let open = prepared.intent() == CarryIntent::OpenCarry;
        match self.engine.dispatch_slice(prepared) {
            Ok(actions) => {
                if open {
                    assert_eq!(
                        mode_before,
                        PmRiskMode::Normal,
                        "OpenCarry dispatched outside Normal"
                    );
                    self.stats.open_dispatched += 1;
                }
                self.absorb(&actions);
                actions
            }
            Err(err) => {
                assert!(allowed_dispatch_error(&err), "dispatch failed: {err:?}");
                if open && mode_before != PmRiskMode::Normal {
                    self.stats.open_refused_outside_normal += 1;
                }
                Vec::new()
            }
        }
    }

    fn ioc(
        &mut self,
        symbol: &Symbol,
        requested: Qty,
        now: Mono,
    ) -> Result<Vec<PmExecAction>, PmExecError> {
        let retries = self.engine.phase(symbol).unwrap().retries_used();
        // A multiple of every spot step in the book.
        let step = 100_000;
        let filled = if self.venues[symbol].persistent_miss || self.rng.pct(15) {
            0
        } else if self.rng.pct(15) {
            requested.ticks() / 2 / step * step
        } else {
            requested.ticks()
        };
        if filled < requested.ticks() {
            self.stats.ioc_misses += 1;
        } else if retries > 0 {
            self.stats.hedge_recovered_after_retry += 1;
        }
        let filled = qty(filled);
        let (spot, _) = self.marks(symbol);
        let paid = if filled.ticks() > 0 {
            let paid = fee(spot, filled, SPOT_FEE_BPS);
            let side = self
                .engine
                .phase(symbol)
                .unwrap()
                .intent()
                .unwrap()
                .spot_side();
            self.spot_flows += spot_flow(side, spot, filled, paid);
            paid
        } else {
            Cash(0)
        };
        self.engine
            .on_spot_ioc_report(symbol, filled, spot, paid, now)
    }

    fn mark(&mut self, symbol: &Symbol, now: Mono) -> Result<Vec<PmExecAction>, PmExecError> {
        let (spot, _) = self.marks(symbol);
        let mut move_bps = self.rng.range(-100, 100);
        let roll = self.rng.below(100);
        if roll < 2 {
            move_bps = 5_000;
            self.stats.rallies += 1;
        } else if roll < 4 {
            move_bps = -3_334;
        }
        let shock = if self.rng.pct(4) {
            self.rng.range(800, 1_500)
        } else {
            self.rng.range(-10, 30)
        };
        let scale = |px: i64, bps: i64| {
            let value = i128::from(px) * i128::from(10_000 + bps) / 10_000;
            Price::from_ticks(i64::try_from(value).unwrap().max(UNIT)).unwrap()
        };
        let spot = scale(spot.ticks(), move_bps);
        let perp = scale(spot.ticks(), shock);
        self.engine.on_mark(symbol, spot, perp, now)
    }

    fn check(
        &mut self,
        kind: Event,
        actions: &[PmExecAction],
        mode_before: PmRiskMode,
        epoch_before: HaltEpoch,
    ) {
        let engine = &self.engine;
        let policy = HedgePolicy::default();
        let now = engine.now().micros();
        for symbol in &self.symbols {
            let cap = engine.slice_cap(symbol).unwrap().ticks();
            let unhedged = engine.unhedged_qty(symbol);
            assert!(
                (0..=cap).contains(&unhedged),
                "{symbol} unhedged {unhedged} exceeds one slice {cap}"
            );
            if let Some(SlicePhase::AwaitingSpotHedge {
                retries_used,
                first_fill_at,
                ..
            }) = engine.phase(symbol)
            {
                assert!(*retries_used <= policy.max_hedge_retries);
                assert!(
                    now - first_fill_at.micros() <= policy.hedge_retry_window_us,
                    "{symbol} hedge window outlived without auto-flatten"
                );
            }
        }
        assert!(engine.halt_epoch() >= epoch_before, "halt epoch went back");

        let mut cancel_seen = false;
        for action in actions {
            match action {
                PmExecAction::CancelAllOpen => cancel_seen = true,
                PmExecAction::SubmitPerpMarketAutoFlatten { symbol, .. } => {
                    assert!(cancel_seen, "auto-flatten without CancelAllOpen first");
                    assert!(
                        engine.halt_epoch() > epoch_before,
                        "auto-flatten without halt latch"
                    );
                    assert!(matches!(engine.risk_mode(), PmRiskMode::Halted(_)));
                    assert!(matches!(
                        engine.phase(symbol),
                        Some(SlicePhase::AutoFlatteningPerp { .. })
                    ));
                    if kind == Event::IocReport {
                        self.stats.flatten_on_exhaustion += 1;
                    } else {
                        self.stats.flatten_on_window += 1;
                    }
                }
                PmExecAction::SubmitPerpMaker { side, .. } if *side == Side::Sell => {
                    assert_eq!(mode_before, PmRiskMode::Normal, "open maker outside Normal");
                }
                _ => {}
            }
        }
        let after = engine.risk_mode();
        if mode_before == PmRiskMode::Normal && after == PmRiskMode::DeleverOnly {
            self.stats.delever_entries += 1;
        }
        if after == PmRiskMode::Halted(PmHaltCause::DrawdownEmergency) && mode_before != after {
            self.stats.halts_drawdown += 1;
        }
        // A reset only de-escalates; every other mode change out of Normal
        // must cancel resting orders in the same step.
        if mode_before != after && after != PmRiskMode::Normal && kind != Event::Reset {
            assert!(
                actions.contains(&PmExecAction::CancelAllOpen),
                "escalation to {after:?} without CancelAllOpen"
            );
        }

        let state = engine.ledger().state();
        let funding: i64 = state.positions.values().map(|p| p.funding_net.0).sum();
        let expected =
            INITIAL_USDT + self.spot_flows - self.perp_fees + state.realized_perp.0 + funding
                - state.interest_paid.0;
        assert_eq!(state.usdt_balance.0, expected, "USDT conservation broke");
        engine
            .ledger()
            .total_equity(engine.marks())
            .expect("equity must stay representable");
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Event {
    PrepareOpen,
    PrepareReduce,
    Dispatch,
    MakerFill,
    MakerCancel,
    IocReport,
    FlattenFill,
    Tick,
    Mark,
    Interest,
    Funding,
    Watchdog,
    Reset,
}

fn run_seed(seed: u64) -> (String, Stats) {
    let mut sim = Sim::new(seed);
    for _ in 0..STEPS {
        sim.step();
    }
    let jsonl = sim.engine.export_trace_jsonl().unwrap();
    (jsonl, sim.stats)
}

#[test]
fn seeded_dst_holds_every_invariant_and_replays_byte_identically() {
    let mut total = Stats::default();
    for seed in 0..SEEDS {
        let (first, stats) = run_seed(seed);
        let (second, _) = run_seed(seed);
        assert!(first == second, "seed {seed} trace is not byte-identical");
        assert!(!first.is_empty());
        total.steps += stats.steps;
        total.open_dispatched += stats.open_dispatched;
        total.open_refused_outside_normal += stats.open_refused_outside_normal;
        total.partial_maker_fills += stats.partial_maker_fills;
        total.ioc_misses += stats.ioc_misses;
        total.hedge_recovered_after_retry += stats.hedge_recovered_after_retry;
        total.flatten_on_exhaustion += stats.flatten_on_exhaustion;
        total.flatten_on_window += stats.flatten_on_window;
        total.halts_drawdown += stats.halts_drawdown;
        total.delever_entries += stats.delever_entries;
        total.watchdogs += stats.watchdogs;
        total.resets += stats.resets;
        total.rallies += stats.rallies;
        total.interest_charged_steps += stats.interest_charged_steps;
        total.funding_settlements += stats.funding_settlements;
        total.cap_refusals += stats.cap_refusals;
    }
    println!("DST {SEEDS} seeds x {STEPS} steps: {total:#?}");
    // Each invariant must have been exercised, or the run proves nothing.
    let covered = [
        ("open dispatches", total.open_dispatched),
        (
            "open refusals outside Normal",
            total.open_refused_outside_normal,
        ),
        ("partial maker fills", total.partial_maker_fills),
        ("spot IOC misses", total.ioc_misses),
        (
            "hedges recovered after a retry",
            total.hedge_recovered_after_retry,
        ),
        ("auto-flattens on exhaustion", total.flatten_on_exhaustion),
        ("auto-flattens on window", total.flatten_on_window),
        ("drawdown halts", total.halts_drawdown),
        ("delever entries", total.delever_entries),
        ("watchdogs", total.watchdogs),
        ("operator resets", total.resets),
        ("rallies", total.rallies),
        ("interest charges", total.interest_charged_steps),
        ("funding settlements", total.funding_settlements),
        ("slice cap refusals", total.cap_refusals),
    ];
    for (name, count) in covered {
        assert!(count > 0, "DST never exercised {name}");
    }
}
