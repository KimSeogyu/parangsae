//! Live public-market paper trading session for PM1 multi-symbol carry.
//!
//! Drives the real [`PmCarryEngine`] (with [`PmRiskGate`], [`PmCarryLedger`],
//! and 2-leg Maker-Taker slice FSM) from parsed Binance Spot and USD-M public
//! market snapshots. Never submits any exchange order, reads no API keys, and
//! performs zero network or filesystem I/O inside this module.

mod format;
mod verify;
mod wire;

use std::collections::BTreeMap;
use std::path::Path;

use parangsae_core::pm_universe::{
    quantize_maker_price, CarryAssetClass, CarryPair, PerpSymbol, PmRuleProvenance, PmSymbolRule,
    PmUniverse, PmUniverseError, SpotSymbol,
};
use parangsae_core::{Price, Qty, Ratio, Side, Symbol, UtcMicros, SCALE};
use parangsae_execution::papi::{ShadowClock, ShadowJournalRecord, ShadowMarketEvent};
use parangsae_execution::pm_carry::{
    CarryIntent, HedgePolicy, PhaseTag, PmCarryEngine, PmExecAction, PmExecError, SlicePhase,
};
use parangsae_execution::Mono;
use parangsae_risk::pm_gate::{PmHaltCause, PmRiskGate, PmRiskLimits, PmRiskMode};
use parangsae_sim::pm_carry::{PmCarryLedger, PmMarks, PmMmr, PmSymbolSpec};
use parangsae_sim::{round_against_trader, Cash};
use serde::{Deserialize, Serialize};

pub use format::{PaperStatusSnapshot, PaperSymbolStatus};
pub use verify::{verify_passing_report_json, StrategyProvenance};
pub use wire::{
    parse_book_tickers, parse_funding_history, parse_premium_index, parse_server_time_ms,
    LiveMarkFunding, LiveQuote,
};

use super::allocator::{
    entry_qty, exit_due, funding_meets_hurdle, funding_signal, is_special_dividend,
    target_notional, FundingSignal, PmCarryStrategyConfig,
};
use super::math::{
    haircut_collateral_ratio_bps, pm_fee_schedule, slipped_price, BPS, DD_HALT_BPS, DD_UNWIND_BPS,
    MMR_HALT_BPS, MMR_UNWIND_BPS,
};
use super::sim::PmCostModel;
use crate::canon::sha256_hex;
use crate::FundingStamp;

const HOUR_MS: u64 = 3_600_000;
const SCALE_I64: i64 = 100_000_000;
const PAPER_WAL_VERSION: u32 = 1;
const PAPER_WAL_IDLE_CHECKPOINT_TICKS: u64 = 120;

/// Pure non-crypto `TS-PM2-r2` tokenized-equity basket (`NVDA`, `GOOGL`, `MU`,
/// `INTC`, `TSLA`, `SPCX`, `SNDK`) with Binance Spot `*BUSDT` and USD-M `*USDT`
/// grids, `30%` US dividend withholding, and conservative PM collateral floors.
pub fn default_ts_pm2_r2_whitelist() -> Result<PmUniverse, PmUniverseError> {
    type Grid = (i64, i64, i64);
    const ROWS: [(&str, &str, Grid, Grid, u32, u32); 7] = [
        (
            "NVDABUSDT",
            "NVDAUSDT",
            (1_000_000, 100_000, 500_000_000),
            (1_000_000, 1_000_000, 500_000_000),
            6_000,
            500,
        ),
        (
            "GOOGLBUSDT",
            "GOOGLUSDT",
            (1_000_000, 100_000, 500_000_000),
            (1_000_000, 1_000_000, 500_000_000),
            6_000,
            500,
        ),
        (
            "MUBUSDT",
            "MUUSDT",
            (1_000_000, 100_000, 500_000_000),
            (1_000_000, 1_000_000, 500_000_000),
            4_000,
            500,
        ),
        (
            "INTCBUSDT",
            "INTCUSDT",
            (1_000_000, 100_000, 500_000_000),
            (1_000_000, 1_000_000, 500_000_000),
            4_000,
            500,
        ),
        (
            "TSLABUSDT",
            "TSLAUSDT",
            (1_000_000, 100_000, 500_000_000),
            (1_000_000, 1_000_000, 500_000_000),
            4_000,
            500,
        ),
        (
            "SPCXBUSDT",
            "SPCXUSDT",
            (1_000_000, 100_000, 500_000_000),
            (1_000_000, 1_000_000, 500_000_000),
            4_000,
            500,
        ),
        (
            "SNDKBUSDT",
            "SNDKUSDT",
            (1_000_000, 1_000_000, 500_000_000),
            (1_000_000, 1_000_000, 500_000_000),
            4_000,
            500,
        ),
    ];
    let mut rules = Vec::with_capacity(ROWS.len());
    for (spot_name, perp_name, spot, perp, collateral, maint) in ROWS {
        let pair = CarryPair::tokenized_equity(
            SpotSymbol::new(spot_name)?,
            PerpSymbol::new(perp_name)?,
            3_000,
            100,
        )?;
        rules.push(PmSymbolRule {
            pair,
            spot_tick_size: Price::from_ticks(spot.0)?,
            spot_step_size: Qty::from_ticks(spot.1)?,
            spot_min_notional_ticks: spot.2,
            perp_tick_size: Price::from_ticks(perp.0)?,
            perp_step_size: Qty::from_ticks(perp.1)?,
            perp_min_notional_ticks: perp.2,
            collateral_ratio_bps: collateral,
            maint_margin_bps: maint,
            provenance: PmRuleProvenance::AssumedDefault,
        });
    }
    PmUniverse::new(rules)
}

/// Resolves `symbol` from the PM1 large-cap whitelist or the TS-PM2-r2 tokenized-equity whitelist.
pub fn default_paper_rule(symbol: &Symbol) -> Result<Option<PmSymbolRule>, PmUniverseError> {
    if let Some(rule) = PmUniverse::default_large_cap_whitelist()?
        .rule(symbol)
        .cloned()
    {
        return Ok(Some(rule));
    }
    Ok(default_ts_pm2_r2_whitelist()?.rule(symbol).cloned())
}

/// Explicit reason why a symbol did not quote a new carry entry on a poll.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum EntryBlockReason {
    RiskModeNotNormal,
    AlreadyHeld,
    SliceActive,
    NoFundingHistory,
    LatestFundingNonPositive,
    SameSettlementCooldown,
    FundingBelowHurdle,
    BasisBelowFloor {
        entry_basis_bps: i64,
        min_entry_basis_bps: i64,
    },
}

impl EntryBlockReason {
    pub const fn code(&self) -> &'static str {
        match self {
            Self::RiskModeNotNormal => "RISK_MODE_NOT_NORMAL",
            Self::AlreadyHeld => "ALREADY_HELD",
            Self::SliceActive => "SLICE_ACTIVE",
            Self::NoFundingHistory => "NO_FUNDING_HISTORY",
            Self::LatestFundingNonPositive => "LATEST_FUNDING_NONPOSITIVE",
            Self::SameSettlementCooldown => "SAME_SETTLEMENT_COOLDOWN",
            Self::FundingBelowHurdle => "FUNDING_BELOW_HURDLE",
            Self::BasisBelowFloor { .. } => "BASIS_BELOW_FLOOR",
        }
    }
}

/// Configuration for [`PmPaperSession`]. Has no silent strategy default.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PmPaperConfig {
    pub symbols: Vec<Symbol>,
    pub initial_usdt: Cash,
    pub strategy: PmCarryStrategyConfig,
    pub costs: PmCostModel,
    pub heartbeat_timeout_us: u64,
    pub provenance: StrategyProvenance,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
struct RestingPaperMaker {
    intent: CarryIntent,
    qty: Qty,
    limit: Price,
    deadline_mono: Mono,
    exit_settlement: Option<UtcMicros>,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum PositionHoldState {
    Flat {
        last_exit_settlement: Option<UtcMicros>,
    },
    Held {
        since: UtcMicros,
    },
}

impl PositionHoldState {
    const fn held_since(self) -> Option<UtcMicros> {
        match self {
            Self::Held { since } => Some(since),
            Self::Flat { .. } => None,
        }
    }

    const fn last_exit_settlement(self) -> Option<UtcMicros> {
        match self {
            Self::Flat {
                last_exit_settlement,
            } => last_exit_settlement,
            Self::Held { .. } => None,
        }
    }
}

#[derive(Clone, Debug)]
struct PaperSymbolState {
    rule: PmSymbolRule,
    funding_history: Vec<FundingStamp>,
    last_settled_funding_ts: Option<UtcMicros>,
    hold_state: PositionHoldState,
    resting_maker: Option<RestingPaperMaker>,
    latest_quote: LiveQuote,
    maker_quotes_placed: u64,
    maker_quotes_filled: u64,
    maker_quotes_timed_out: u64,
    spot_hedges_filled: u64,
    funding_settlements_applied: u64,
}

/// Output of one live poll cycle.
#[derive(Clone, Debug)]
pub struct PaperTickOutcome {
    pub status: PaperStatusSnapshot,
    pub wal_records: Vec<ShadowJournalRecord>,
    pub events: Vec<String>,
}

/// Live paper trading driver wrapping [`PmCarryEngine`].
#[derive(Debug)]
pub struct PmPaperSession {
    cfg: PmPaperConfig,
    engine: PmCarryEngine,
    states: BTreeMap<Symbol, PaperSymbolState>,
    last_feed_mono: Mono,
    last_interest_hour: u64,
    tick_count: u64,
    wal_digests: Vec<String>,
}

impl PmPaperSession {
    pub fn new(
        cfg: PmPaperConfig,
        initial_quotes: &BTreeMap<Symbol, LiveQuote>,
        initial_funding: BTreeMap<Symbol, Vec<FundingStamp>>,
        now_mono: Mono,
        now_utc_ms: u64,
    ) -> Result<Self, String> {
        cfg.strategy
            .validate()
            .map_err(|err| format!("invalid strategy config: {err}"))?;
        if cfg.initial_usdt.0 <= 0 {
            return Err("initial_usdt must be positive".to_owned());
        }
        if cfg.symbols.is_empty() {
            return Err("at least one symbol is required".to_owned());
        }
        let mut rules = Vec::with_capacity(cfg.symbols.len());
        let mut specs = BTreeMap::new();
        let mut marks: PmMarks = BTreeMap::new();
        let mut slice_caps = BTreeMap::new();
        let mut states = BTreeMap::new();

        let initial_slice_notional_ticks =
            dynamic_slice_notional_ticks(cfg.initial_usdt, cfg.strategy.max_symbol_weight_bps)?;

        for symbol in &cfg.symbols {
            let rule = default_paper_rule(symbol)
                .map_err(|err| format!("whitelist error: {err}"))?
                .ok_or_else(|| format!("{symbol} is not in PM large-cap or TS-PM2-r2 whitelist"))?;
            let quote = *initial_quotes
                .get(symbol)
                .ok_or_else(|| format!("missing initial quote for {symbol}"))?;
            let spot_mid = quote.spot_mid()?;
            specs.insert(
                symbol.clone(),
                PmSymbolSpec {
                    symbol: symbol.clone(),
                    collateral_ratio_bps: haircut_collateral_ratio_bps(rule.collateral_ratio_bps),
                    maint_margin_bps: rule.maint_margin_bps,
                },
            );
            marks.insert(symbol.clone(), (spot_mid, quote.mark_price));

            let cap_qty = dynamic_slice_cap(
                initial_slice_notional_ticks,
                quote.mark_price,
                Qty::from_ticks(0).map_err(|err| format!("{symbol} zero qty: {err}"))?,
                rule.perp_step_size,
            )?;
            slice_caps.insert(symbol.clone(), cap_qty);

            let mut history = initial_funding.get(symbol).cloned().unwrap_or_default();
            history.sort_by_key(|s| s.funding_time);
            history.dedup_by_key(|s| s.funding_time);
            let last_settled_funding_ts = history.last().map(|s| s.funding_time);

            states.insert(
                symbol.clone(),
                PaperSymbolState {
                    rule: rule.clone(),
                    funding_history: history,
                    last_settled_funding_ts,
                    hold_state: PositionHoldState::Flat {
                        last_exit_settlement: None,
                    },
                    resting_maker: None,
                    latest_quote: quote,
                    maker_quotes_placed: 0,
                    maker_quotes_filled: 0,
                    maker_quotes_timed_out: 0,
                    spot_hedges_filled: 0,
                    funding_settlements_applied: 0,
                },
            );
            rules.push(rule);
        }

        let fees = pm_fee_schedule(cfg.costs.negative_usdt_hourly_rate);
        let ledger = PmCarryLedger::new(cfg.initial_usdt, specs, fees)
            .map_err(|err| format!("ledger init: {err:?}"))?;
        let limits = PmRiskLimits {
            uni_mmr_delever_bps: MMR_HALT_BPS,
            uni_mmr_emergency_bps: MMR_UNWIND_BPS,
            drawdown_delever_bps: DD_HALT_BPS,
            drawdown_emergency_bps: DD_UNWIND_BPS,
            max_symbol_weight_bps: cfg.strategy.max_symbol_weight_bps,
            min_usdt_buffer_bps: i64::from(cfg.strategy.min_usdt_buffer_bps),
            max_slice_notional_ticks: i64::MAX,
        };
        let gate = PmRiskGate::new(limits, cfg.initial_usdt.0)
            .map_err(|err| format!("risk gate init: {err:?}"))?;
        let universe = PmUniverse::new(rules).map_err(|err| format!("universe init: {err}"))?;
        let engine = PmCarryEngine::new(
            HedgePolicy::default(),
            slice_caps,
            ledger,
            gate,
            universe,
            marks,
            now_mono,
        )
        .and_then(|eng| {
            eng.with_interest_policy(cfg.costs.um_free_threshold, cfg.costs.interest_basis)
        })
        .map_err(|err| format!("engine init: {err:?}"))?;

        Ok(Self {
            cfg,
            engine,
            states,
            last_feed_mono: now_mono,
            last_interest_hour: now_utc_ms / HOUR_MS,
            tick_count: 0,
            wal_digests: Vec::new(),
        })
    }

    pub const fn engine(&self) -> &PmCarryEngine {
        &self.engine
    }

    pub const fn last_mono(&self) -> Mono {
        self.engine.now()
    }

    pub fn wal_next_seq(&self) -> u64 {
        u64::try_from(self.wal_digests.len()).unwrap_or(u64::MAX)
    }

    pub fn encode_wal_init(
        initial_quotes: &BTreeMap<Symbol, LiveQuote>,
        initial_funding: &BTreeMap<Symbol, Vec<FundingStamp>>,
        now_mono: Mono,
        now_utc_ms: u64,
    ) -> Result<String, String> {
        encode_wal_frame(
            0,
            WalPayload::Init {
                now_mono_us: now_mono.micros(),
                now_utc_ms,
                initial_quotes: quotes_to_wal(initial_quotes),
                initial_funding: funding_to_wal(initial_funding),
            },
        )
    }

    pub fn encode_wal_poll(
        seq: u64,
        quotes: &BTreeMap<Symbol, LiveQuote>,
        fresh_funding: &BTreeMap<Symbol, Vec<FundingStamp>>,
        now_mono: Mono,
        now_utc_ms: u64,
    ) -> Result<String, String> {
        if seq == 0 {
            return Err("paper wal poll seq must be >= 1".to_owned());
        }
        encode_wal_frame(
            seq,
            WalPayload::Poll {
                now_mono_us: now_mono.micros(),
                now_utc_ms,
                quotes: quotes_to_wal(quotes),
                fresh_funding: funding_to_wal(fresh_funding),
            },
        )
    }

    pub fn encode_wal_feed_error(
        seq: u64,
        now_mono: Mono,
        now_utc_ms: u64,
    ) -> Result<String, String> {
        if seq == 0 {
            return Err("paper wal feed_error seq must be >= 1".to_owned());
        }
        encode_wal_frame(
            seq,
            WalPayload::FeedError {
                now_mono_us: now_mono.micros(),
                now_utc_ms,
            },
        )
    }

    pub fn recover_from_wal_bytes(cfg: PmPaperConfig, wal_text: &str) -> Result<Self, String> {
        let frames = parse_wal_frames(wal_text)?;
        let Some(first) = frames.first() else {
            return Err("corrupt paper wal: empty WAL".to_owned());
        };
        let WalPayload::Init {
            now_mono_us,
            now_utc_ms,
            initial_quotes,
            initial_funding,
        } = &first.payload
        else {
            return Err("corrupt paper wal: seq 0 must be Init".to_owned());
        };
        let quotes = quotes_from_wal(initial_quotes)?;
        let funding = funding_from_wal(initial_funding)?;
        let mut session = Self::new(
            cfg,
            &quotes,
            funding,
            Mono::from_micros(*now_mono_us),
            *now_utc_ms,
        )?;
        session.wal_digests.push(first.sha256.clone());
        session.apply_verified_frames(&frames[1..])?;
        Ok(session)
    }

    pub fn recover_from_wal_file(cfg: PmPaperConfig, path: &Path) -> Result<Self, String> {
        let text = std::fs::read_to_string(path)
            .map_err(|err| format!("read paper wal {}: {err}", path.display()))?;
        Self::recover_from_wal_bytes(cfg, &text)
    }

    pub fn replay_wal_bytes(&mut self, wal_text: &str) -> Result<u64, String> {
        let frames = parse_wal_frames(wal_text)?;
        if frames.is_empty() {
            return Err("corrupt paper wal: empty WAL".to_owned());
        }
        let applied = self.wal_digests.len();
        if frames.len() < applied {
            return Err(format!(
                "corrupt paper wal: truncated history ({} frames < {} already applied)",
                frames.len(),
                applied
            ));
        }
        for (idx, existing_digest) in self.wal_digests.iter().enumerate() {
            if frames[idx].sha256 != *existing_digest {
                return Err(format!(
                    "corrupt paper wal: checksum divergence at already-applied seq {idx}"
                ));
            }
        }
        self.apply_verified_frames(&frames[applied..])
    }

    pub fn replay_wal_file(&mut self, path: &Path) -> Result<u64, String> {
        let text = std::fs::read_to_string(path)
            .map_err(|err| format!("read paper wal {}: {err}", path.display()))?;
        self.replay_wal_bytes(&text)
    }

    fn apply_verified_frames(&mut self, frames: &[WalEnvelope]) -> Result<u64, String> {
        let mut applied = 0u64;
        for frame in frames {
            let expected_seq = self.wal_next_seq();
            if frame.seq != expected_seq {
                return Err(format!(
                    "corrupt paper wal: expected seq {expected_seq}, got {}",
                    frame.seq
                ));
            }
            match &frame.payload {
                WalPayload::Init { .. } => {
                    return Err(format!(
                        "corrupt paper wal: duplicate Init at seq {}",
                        frame.seq
                    ));
                }
                WalPayload::Poll {
                    now_mono_us,
                    now_utc_ms,
                    quotes,
                    fresh_funding,
                } => {
                    let parsed_quotes = quotes_from_wal(quotes)?;
                    let parsed_funding = funding_from_wal(fresh_funding)?;
                    self.on_poll(
                        &parsed_quotes,
                        &parsed_funding,
                        Mono::from_micros(*now_mono_us),
                        *now_utc_ms,
                    )?;
                }
                WalPayload::FeedError {
                    now_mono_us,
                    now_utc_ms,
                } => {
                    self.on_feed_error(Mono::from_micros(*now_mono_us), *now_utc_ms)?;
                }
            }
            self.wal_digests.push(frame.sha256.clone());
            applied = applied.saturating_add(1);
        }
        Ok(applied)
    }

    pub fn export_trace_jsonl(&self) -> Result<String, String> {
        self.engine
            .export_trace_jsonl()
            .map_err(|err| format!("trace export: {err}"))
    }

    pub fn clear_trace(&mut self) {
        let _ = self.engine.drain_trace();
    }

    pub fn drain_trace_jsonl(&mut self) -> Result<Vec<String>, String> {
        let events = self.engine.drain_trace();
        let mut lines = Vec::with_capacity(events.len());
        for event in &events {
            lines.push(
                serde_json::to_string(event).map_err(|err| format!("trace serialize: {err}"))?,
            );
        }
        Ok(lines)
    }

    pub fn should_persist_paper_wal_poll(
        tick: u64,
        outcome: &PaperTickOutcome,
        funding_map: &BTreeMap<Symbol, Vec<FundingStamp>>,
    ) -> bool {
        if tick == 1
            || tick.is_multiple_of(PAPER_WAL_IDLE_CHECKPOINT_TICKS)
            || !outcome.events.is_empty()
            || funding_map.values().any(|rows| !rows.is_empty())
            || outcome.status.risk_mode != "Normal"
        {
            return true;
        }
        outcome.status.symbols.iter().any(|sym| {
            sym.phase != PhaseTag::Idle
                || sym.spot_qty_ticks != 0
                || sym.perp_short_qty_ticks != 0
                || sym.resting_maker_limit_ticks.is_some()
        })
    }

    /// Processes one fresh live public-market poll snapshot.
    pub fn on_poll(
        &mut self,
        quotes: &BTreeMap<Symbol, LiveQuote>,
        fresh_funding: &BTreeMap<Symbol, Vec<FundingStamp>>,
        now_mono: Mono,
        now_utc_ms: u64,
    ) -> Result<PaperTickOutcome, String> {
        self.tick_count = self.tick_count.saturating_add(1);
        let mut wal_records = Vec::new();
        let mut events = Vec::new();
        let now_us = utc_ms_to_micros(now_utc_ms)?;

        // 1. Update marks & BookTicker quotes on the engine and record WAL frames.
        let symbols = self.cfg.symbols.clone();
        for symbol in &symbols {
            let quote = *quotes
                .get(symbol)
                .ok_or_else(|| format!("missing poll quote for {symbol}"))?;
            let spot_mid = quote.spot_mid()?;
            let actions = self
                .engine
                .on_mark(symbol, spot_mid, quote.mark_price, now_mono)
                .map_err(|err| format!("on_mark({symbol}): {err:?}"))?;
            self.sync_canceled_makers(&actions, &mut events)?;
            self.state_mut(symbol)?.latest_quote = quote;
            wal_records.push(ShadowJournalRecord::MarketEvent {
                event: ShadowMarketEvent::BookTicker {
                    symbol: symbol.clone(),
                    spot_bid: quote.spot_bid,
                    spot_ask: quote.spot_ask,
                    perp_bid: quote.perp_bid,
                    perp_ask: quote.perp_ask,
                    now: now_mono,
                },
                utc_ms: now_utc_ms,
            });
            wal_records.push(ShadowJournalRecord::MarketEvent {
                event: ShadowMarketEvent::MarkPrice {
                    symbol: symbol.clone(),
                    spot_mark: spot_mid,
                    perp_mark: quote.mark_price,
                    now: now_mono,
                },
                utc_ms: now_utc_ms,
            });
        }
        self.last_feed_mono = now_mono;
        wal_records.push(ShadowJournalRecord::Heartbeat { now: now_mono });

        for symbol in &symbols {
            let Some(rows) = fresh_funding.get(symbol) else {
                continue;
            };
            let mut sorted_rows = rows.clone();
            sorted_rows.sort_by_key(|s| s.funding_time);
            sorted_rows.dedup_by_key(|s| s.funding_time);
            let mut newly_settled = Vec::new();
            {
                let st = self.state_mut(symbol)?;
                for stamp in sorted_rows {
                    if st
                        .last_settled_funding_ts
                        .is_none_or(|last| stamp.funding_time > last)
                    {
                        st.funding_history.push(stamp);
                        st.last_settled_funding_ts = Some(stamp.funding_time);
                        newly_settled.push(stamp);
                    }
                }
                if !newly_settled.is_empty() {
                    st.funding_history.sort_by_key(|s| s.funding_time);
                    st.funding_history.dedup_by_key(|s| s.funding_time);
                }
            }
            let asset_class = self.state(symbol)?.rule.asset_class();
            for stamp in newly_settled {
                let (actions, tag) = match (is_special_dividend(&stamp), asset_class) {
                    (
                        true,
                        CarryAssetClass::TokenizedEquity {
                            dividend_withholding_bps,
                            ..
                        },
                    ) => (
                        self.engine
                            .on_special_dividend(
                                symbol,
                                stamp.rate,
                                dividend_withholding_bps,
                                now_mono,
                            )
                            .map_err(|err| format!("on_special_dividend({symbol}): {err:?}"))?,
                        "SPECIAL_DIVIDEND_SETTLED",
                    ),
                    _ => (
                        self.engine
                            .on_funding(symbol, stamp.rate, now_mono)
                            .map_err(|err| format!("on_funding({symbol}): {err:?}"))?,
                        "FUNDING_SETTLED",
                    ),
                };
                self.sync_canceled_makers(&actions, &mut events)?;
                self.state_mut(symbol)?.funding_settlements_applied += 1;
                wal_records.push(ShadowJournalRecord::MarketEvent {
                    event: ShadowMarketEvent::Funding {
                        symbol: symbol.clone(),
                        rate: stamp.rate,
                        now: now_mono,
                    },
                    utc_ms: now_utc_ms,
                });
                events.push(format!(
                    "{tag} {symbol} rate_ticks={} funding_time_us={}",
                    stamp.rate.ticks(),
                    stamp.funding_time.micros()
                ));
            }
        }

        // 3. Accrue sub-wallet borrow interest whenever a UTC hour boundary passes.
        let current_hour = now_utc_ms / HOUR_MS;
        if current_hour > self.last_interest_hour {
            let delta = u32::try_from(current_hour - self.last_interest_hour)
                .map_err(|_| "interest hours overflow".to_owned())?;
            let before = self.engine.ledger().state().interest_paid;
            let actions = self
                .engine
                .on_interest_hours(delta, now_mono)
                .map_err(|err| format!("on_interest_hours({delta}): {err:?}"))?;
            self.sync_canceled_makers(&actions, &mut events)?;
            self.last_interest_hour = current_hour;
            let after = self.engine.ledger().state().interest_paid;
            if after.0 > before.0 {
                let charged = after
                    .0
                    .checked_sub(before.0)
                    .ok_or_else(|| "interest delta overflow".to_owned())?;
                events.push(format!(
                    "INTEREST_ACCRUED hours={delta} charged_ticks={charged}"
                ));
            }
        }

        // 4. Advance any resting Post-Only paper maker orders against live book ticks.
        self.process_resting_makers(now_mono, now_us, &mut events)?;

        // 5. Evaluate PM1 entries and exits for Idle symbols.
        self.evaluate_strategy(now_mono, now_us, &mut events)?;

        wal_records.push(ShadowJournalRecord::Tick {
            clock: ShadowClock::new(now_mono, now_utc_ms),
        });
        let status = self.status(now_utc_ms)?;
        Ok(PaperTickOutcome {
            status,
            wal_records,
            events,
        })
    }

    /// Invoked when live polling fails or stalls; enforces the 15-second watchdog.
    pub fn on_feed_error(
        &mut self,
        now_mono: Mono,
        now_utc_ms: u64,
    ) -> Result<(bool, PaperStatusSnapshot), String> {
        let elapsed = now_mono
            .micros()
            .saturating_sub(self.last_feed_mono.micros());
        let mut halted_now = false;
        if elapsed > self.cfg.heartbeat_timeout_us
            && !matches!(self.engine.risk_mode(), PmRiskMode::Halted(_))
        {
            self.engine
                .latch_halt(PmHaltCause::ExternalWatchdog, now_mono)
                .map_err(|err| format!("watchdog latch_halt: {err:?}"))?;
            let symbols = self.cfg.symbols.clone();
            for symbol in &symbols {
                if self.state(symbol)?.resting_maker.is_some() {
                    let phase = self
                        .engine
                        .phase(symbol)
                        .ok_or_else(|| format!("missing engine phase for {symbol}"))?;
                    // `latch_halt` cancels open makers via `cancel_all`; only cancel
                    // explicitly if the engine still reports an open maker, and
                    // propagate any real error rather than discarding it.
                    if phase.has_open_maker() {
                        self.engine
                            .on_maker_canceled(symbol, now_mono)
                            .map_err(|err| {
                                format!("watchdog on_maker_canceled({symbol}): {err:?}")
                            })?;
                    }
                    let st = self.state_mut(symbol)?;
                    st.resting_maker = None;
                    st.maker_quotes_timed_out += 1;
                }
            }
            halted_now = true;
        }
        Ok((halted_now, self.status(now_utc_ms)?))
    }

    fn state(&self, symbol: &Symbol) -> Result<&PaperSymbolState, String> {
        self.states
            .get(symbol)
            .ok_or_else(|| format!("missing paper state for {symbol}"))
    }

    fn state_mut(&mut self, symbol: &Symbol) -> Result<&mut PaperSymbolState, String> {
        self.states
            .get_mut(symbol)
            .ok_or_else(|| format!("missing paper state for {symbol}"))
    }

    fn phase_tag(&self, symbol: &Symbol) -> PhaseTag {
        self.engine
            .phase(symbol)
            .map(SlicePhase::tag)
            .unwrap_or(PhaseTag::Idle)
    }

    fn process_resting_makers(
        &mut self,
        now_mono: Mono,
        now_us: UtcMicros,
        events: &mut Vec<String>,
    ) -> Result<(), String> {
        let symbols = self.cfg.symbols.clone();
        for symbol in symbols {
            let (maker, quote) = {
                let st = self.state(&symbol)?;
                let Some(maker) = st.resting_maker else {
                    continue;
                };
                (maker, st.latest_quote)
            };
            let crossed = match maker.intent {
                CarryIntent::OpenCarry => quote.perp_bid > maker.limit,
                CarryIntent::ReduceCarry => quote.perp_ask < maker.limit,
            };
            if crossed {
                let perp_fee = fee_usdt(maker.qty, maker.limit, self.cfg.costs.perp_maker_fee)?;
                let perp_actions = self
                    .engine
                    .on_perp_fill(&symbol, maker.qty, maker.limit, perp_fee, now_mono)
                    .map_err(|err| format!("on_perp_fill({symbol}): {err:?}"))?;
                let spot_side = maker.intent.spot_side();
                let spot_base = match spot_side {
                    Side::Buy => quote.spot_ask,
                    Side::Sell => quote.spot_bid,
                };
                let spot_fill_px =
                    slipped_price(spot_base, self.cfg.costs.taker_slippage, spot_side)
                        .map_err(|err| format!("slipped price({symbol}): {err}"))?;
                let spot_fee = fee_usdt(maker.qty, spot_fill_px, self.cfg.costs.spot_taker_fee)?;
                let spot_actions = self
                    .engine
                    .on_spot_ioc_report(&symbol, maker.qty, spot_fill_px, spot_fee, now_mono)
                    .map_err(|err| format!("on_spot_ioc_report({symbol}): {err:?}"))?;

                let st = self.state_mut(&symbol)?;
                st.resting_maker = None;
                st.maker_quotes_filled += 1;
                st.spot_hedges_filled += 1;
                st.hold_state = match maker.intent {
                    CarryIntent::OpenCarry => PositionHoldState::Held { since: now_us },
                    CarryIntent::ReduceCarry => PositionHoldState::Flat {
                        last_exit_settlement: maker.exit_settlement,
                    },
                };
                events.push(format!(
                    "MAKER_FILLED_AND_HEDGED {symbol} intent={:?} qty_ticks={} perp_px={} spot_px={}",
                    maker.intent,
                    maker.qty.ticks(),
                    maker.limit.ticks(),
                    spot_fill_px.ticks()
                ));
                self.sync_canceled_makers(&perp_actions, events)?;
                self.sync_canceled_makers(&spot_actions, events)?;
            } else if now_mono >= maker.deadline_mono {
                self.engine
                    .on_maker_canceled(&symbol, now_mono)
                    .map_err(|err| format!("on_maker_canceled({symbol}): {err:?}"))?;
                let st = self.state_mut(&symbol)?;
                st.resting_maker = None;
                st.maker_quotes_timed_out += 1;
                events.push(format!(
                    "MAKER_TIMED_OUT {symbol} intent={:?} limit_ticks={}",
                    maker.intent,
                    maker.limit.ticks()
                ));
            }
        }
        Ok(())
    }

    fn dispatch_paper_slice(
        &mut self,
        symbol: &Symbol,
        intent: CarryIntent,
        qty: Qty,
        limit: Price,
        now_mono: Mono,
        exit_settlement: Option<UtcMicros>,
    ) -> Result<Result<(Qty, Price), PmExecError>, String> {
        let prepared = match self.engine.prepare_slice(symbol, intent, qty, limit) {
            Ok(prepared) => prepared,
            Err(err) => return Ok(Err(err)),
        };
        let approved_qty = prepared.qty();
        let approved_limit = prepared.limit_price();
        let label = match intent {
            CarryIntent::OpenCarry => "entry",
            CarryIntent::ReduceCarry => "exit",
        };
        self.engine
            .dispatch_slice(prepared)
            .map_err(|err| format!("dispatch {label}({symbol}): {err:?}"))?;
        let deadline = Mono::from_micros(
            now_mono
                .micros()
                .saturating_add(self.cfg.strategy.maker_timeout_us),
        );
        let st_mut = self.state_mut(symbol)?;
        st_mut.resting_maker = Some(RestingPaperMaker {
            intent,
            qty: approved_qty,
            limit: approved_limit,
            deadline_mono: deadline,
            exit_settlement,
        });
        st_mut.maker_quotes_placed += 1;
        Ok(Ok((approved_qty, approved_limit)))
    }

    fn sync_canceled_makers(
        &mut self,
        actions: &[PmExecAction],
        events: &mut Vec<String>,
    ) -> Result<(), String> {
        if !actions
            .iter()
            .any(|action| matches!(action, PmExecAction::CancelAllOpen))
        {
            return Ok(());
        }
        let symbols = self.cfg.symbols.clone();
        for symbol in symbols {
            let phase_has_open = self
                .engine
                .phase(&symbol)
                .is_some_and(SlicePhase::has_open_maker);
            if phase_has_open {
                continue;
            }
            let st = self.state_mut(&symbol)?;
            if let Some(maker) = st.resting_maker.take() {
                st.maker_quotes_timed_out += 1;
                events.push(format!(
                    "MAKER_CANCELED_BY_RISK {symbol} intent={:?} limit_ticks={}",
                    maker.intent,
                    maker.limit.ticks()
                ));
            }
        }
        Ok(())
    }

    fn refresh_dynamic_caps(&mut self) -> Result<i64, String> {
        let equity = self
            .engine
            .ledger()
            .total_equity(self.engine.marks())
            .map_err(|err| format!("total_equity: {err:?}"))?;
        let max_slice_notional_ticks =
            dynamic_slice_notional_ticks(equity, self.cfg.strategy.max_symbol_weight_bps)?;
        let symbols = self.cfg.symbols.clone();
        for symbol in symbols {
            let held_qty = self
                .engine
                .ledger()
                .state()
                .positions
                .get(&symbol)
                .map(|p| p.perp_short_qty.max(p.spot_qty))
                .ok_or_else(|| format!("missing position for {symbol}"))?;
            let (mark_price, step_size) = {
                let st = self.state(&symbol)?;
                (st.latest_quote.mark_price, st.rule.perp_step_size)
            };
            let cap = dynamic_slice_cap(max_slice_notional_ticks, mark_price, held_qty, step_size)?;
            self.engine
                .set_slice_cap(&symbol, cap)
                .map_err(|err| format!("set_slice_cap({symbol}): {err:?}"))?;
        }
        Ok(max_slice_notional_ticks)
    }

    fn evaluate_strategy(
        &mut self,
        now_mono: Mono,
        now_us: UtcMicros,
        events: &mut Vec<String>,
    ) -> Result<(), String> {
        let live_max_slice_notional_ticks = self.refresh_dynamic_caps()?;
        let risk_mode = self.engine.risk_mode();
        let symbols = self.cfg.symbols.clone();
        let mut entrants: Vec<(Symbol, i64)> = Vec::new();

        for symbol in &symbols {
            if is_active_slice(self.phase_tag(symbol)) {
                continue;
            }
            let pos = self
                .engine
                .ledger()
                .state()
                .positions
                .get(symbol)
                .copied()
                .ok_or_else(|| format!("missing position for {symbol}"))?;
            let st = self.state(symbol)?;
            let signal = funding_signal(
                &st.funding_history,
                now_us,
                self.cfg.strategy.window_us(),
                self.cfg.strategy.negative_exit_persistence,
                self.cfg.strategy.exit_predicate,
            )
            .map_err(|err| format!("funding_signal({symbol}): {err}"))?;

            let is_held = pos.perp_short_qty.ticks() > 0;
            if is_held {
                let risk_exit = !matches!(risk_mode, PmRiskMode::Normal);
                let funding_exit = st
                    .hold_state
                    .held_since()
                    .is_some_and(|since| exit_due(&self.cfg.strategy, &signal, since, now_us));
                if risk_exit || funding_exit {
                    let limit = quantize_maker_price(
                        st.latest_quote.perp_bid,
                        st.rule.perp_tick_size,
                        Side::Buy,
                    )
                    .map_err(|err| format!("exit maker price({symbol}): {err}"))?;
                    let qty = pos.perp_short_qty.min(pos.spot_qty);
                    if qty.ticks() > 0 {
                        match self.dispatch_paper_slice(
                            symbol,
                            CarryIntent::ReduceCarry,
                            qty,
                            limit,
                            now_mono,
                            signal.latest.map(|s| s.funding_time),
                        )? {
                            Ok((approved_qty, approved_limit)) => {
                                events.push(format!(
                                    "EXIT_QUOTED {symbol} qty_ticks={} limit_ticks={} reason={}",
                                    approved_qty.ticks(),
                                    approved_limit.ticks(),
                                    if risk_exit { "RISK_RAIL" } else { "FUNDING" }
                                ));
                            }
                            Err(err) => {
                                events.push(format!("EXIT_SKIPPED {symbol} err={err:?}"));
                            }
                        }
                    }
                }
            } else if self.entry_block_reasons(symbol, st, &signal).is_empty() {
                entrants.push((symbol.clone(), signal.trailing_sum.ticks()));
            }
        }

        if entrants.is_empty() {
            return Ok(());
        }
        entrants.sort_by(|(sym_a, sum_a), (sym_b, sum_b)| {
            sum_b.cmp(sum_a).then_with(|| sym_a.cmp(sym_b))
        });

        let n_universe = u32::try_from(self.cfg.symbols.len().max(1))
            .map_err(|_| "universe count overflow".to_owned())?;
        let n_new =
            u32::try_from(entrants.len()).map_err(|_| "entrant count overflow".to_owned())?;
        let equity = self
            .engine
            .ledger()
            .total_equity(self.engine.marks())
            .map_err(|err| format!("total_equity: {err:?}"))?;
        let usdt = self.engine.ledger().state().usdt_balance;
        let leg_notional = target_notional(&self.cfg.strategy, equity, usdt, n_universe, n_new)
            .map_err(|err| format!("target_notional: {err}"))?;
        let leg_notional = Cash(leg_notional.0.min(live_max_slice_notional_ticks));

        for (symbol, _) in entrants {
            let (limit, qty) = {
                let st = self.state(&symbol)?;
                let limit = quantize_maker_price(
                    st.latest_quote.perp_ask,
                    st.rule.perp_tick_size,
                    Side::Sell,
                )
                .map_err(|err| format!("entry maker price({symbol}): {err}"))?;
                let Some(qty) =
                    entry_qty(leg_notional, limit, st.latest_quote.mark_price, &st.rule)
                        .map_err(|err| format!("entry_qty({symbol}): {err}"))?
                else {
                    continue;
                };
                (limit, qty)
            };
            match self.dispatch_paper_slice(
                &symbol,
                CarryIntent::OpenCarry,
                qty,
                limit,
                now_mono,
                None,
            )? {
                Ok((approved_qty, approved_limit)) => {
                    events.push(format!(
                        "ENTRY_QUOTED {symbol} qty_ticks={} limit_ticks={}",
                        approved_qty.ticks(),
                        approved_limit.ticks()
                    ));
                }
                Err(err) => {
                    events.push(format!("ENTRY_REFUSED {symbol} err={err:?}"));
                }
            }
        }
        Ok(())
    }

    /// Single source of truth for both entry gating and status diagnostics.
    fn entry_block_reasons(
        &self,
        symbol: &Symbol,
        st: &PaperSymbolState,
        sig: &FundingSignal,
    ) -> Vec<EntryBlockReason> {
        let mut reasons = Vec::new();
        if !matches!(self.engine.risk_mode(), PmRiskMode::Normal) {
            reasons.push(EntryBlockReason::RiskModeNotNormal);
        }
        if is_active_slice(self.phase_tag(symbol)) {
            reasons.push(EntryBlockReason::SliceActive);
        }
        if self
            .engine
            .ledger()
            .state()
            .positions
            .get(symbol)
            .is_some_and(|p| p.perp_short_qty.ticks() > 0)
        {
            reasons.push(EntryBlockReason::AlreadyHeld);
        }
        match sig.latest {
            None => reasons.push(EntryBlockReason::NoFundingHistory),
            Some(latest) => {
                let nonpositive = latest.rate.ticks() <= 0;
                if nonpositive {
                    reasons.push(EntryBlockReason::LatestFundingNonPositive);
                }
                let on_cooldown = st
                    .hold_state
                    .last_exit_settlement()
                    .is_some_and(|seen| latest.funding_time <= seen);
                if on_cooldown {
                    reasons.push(EntryBlockReason::SameSettlementCooldown);
                }
                if !nonpositive && !on_cooldown && !funding_meets_hurdle(&self.cfg.strategy, sig) {
                    reasons.push(EntryBlockReason::FundingBelowHurdle);
                }
            }
        }
        let basis_bps = st.latest_quote.entry_basis_bps();
        if basis_bps < self.cfg.strategy.min_entry_basis_bps {
            reasons.push(EntryBlockReason::BasisBelowFloor {
                entry_basis_bps: basis_bps,
                min_entry_basis_bps: self.cfg.strategy.min_entry_basis_bps,
            });
        }
        reasons
    }

    pub fn status(&self, now_utc_ms: u64) -> Result<PaperStatusSnapshot, String> {
        let now_us = utc_ms_to_micros(now_utc_ms)?;
        let ledger = self.engine.ledger();
        let marks = self.engine.marks();
        let total_equity = ledger
            .total_equity(marks)
            .map_err(|err| format!("total_equity: {err:?}"))?;
        let adjusted_equity = ledger
            .adjusted_equity(marks)
            .map_err(|err| format!("adjusted_equity: {err:?}"))?;
        let uni_mmr_bps = match ledger
            .uni_mmr(marks)
            .map_err(|err| format!("uni_mmr: {err:?}"))?
        {
            PmMmr::NoMarginRequired => None,
            PmMmr::RatioBps(bps) => Some(bps),
        };
        let state = ledger.state();
        let mut total_funding_net_ticks = 0i64;
        let mut total_fees_paid_ticks = 0i64;
        let mut symbols = Vec::with_capacity(self.cfg.symbols.len());
        for symbol in &self.cfg.symbols {
            let pos = state
                .positions
                .get(symbol)
                .copied()
                .ok_or_else(|| format!("missing position {symbol}"))?;
            total_funding_net_ticks = total_funding_net_ticks
                .checked_add(pos.funding_net.0)
                .ok_or_else(|| "funding sum overflow".to_owned())?;
            total_fees_paid_ticks = total_fees_paid_ticks
                .checked_add(pos.fees_paid.0)
                .ok_or_else(|| "fees sum overflow".to_owned())?;
            let st = self.state(symbol)?;
            let sig = funding_signal(
                &st.funding_history,
                now_us,
                self.cfg.strategy.window_us(),
                self.cfg.strategy.negative_exit_persistence,
                self.cfg.strategy.exit_predicate,
            )
            .map_err(|err| format!("signal({symbol}): {err}"))?;
            let block_reasons = self.entry_block_reasons(symbol, st, &sig);
            let eligible = block_reasons.is_empty();
            let phase = self.phase_tag(symbol);
            symbols.push(PaperSymbolStatus {
                symbol: symbol.clone(),
                phase,
                spot_qty_ticks: pos.spot_qty.ticks(),
                perp_short_qty_ticks: pos.perp_short_qty.ticks(),
                spot_bid_ticks: st.latest_quote.spot_bid.ticks(),
                spot_ask_ticks: st.latest_quote.spot_ask.ticks(),
                perp_bid_ticks: st.latest_quote.perp_bid.ticks(),
                perp_ask_ticks: st.latest_quote.perp_ask.ticks(),
                mark_price_ticks: st.latest_quote.mark_price.ticks(),
                spot_spread_bps: st.latest_quote.spot_spread_bps(),
                perp_spread_bps: st.latest_quote.perp_spread_bps(),
                entry_basis_bps: st.latest_quote.entry_basis_bps(),
                last_funding_rate_ticks: st.latest_quote.last_funding_rate.ticks(),
                trailing_72h_funding_ticks: sig.trailing_sum.ticks(),
                entry_eligible: eligible,
                entry_block_reasons: block_reasons,
                resting_maker_limit_ticks: st.resting_maker.map(|m| m.limit.ticks()),
                funding_net_ticks: pos.funding_net.0,
                fees_paid_ticks: pos.fees_paid.0,
                maker_quotes_placed: st.maker_quotes_placed,
                maker_quotes_filled: st.maker_quotes_filled,
                maker_quotes_timed_out: st.maker_quotes_timed_out,
                spot_hedges_filled: st.spot_hedges_filled,
                funding_settlements_applied: st.funding_settlements_applied,
            });
        }
        let net_pnl_ticks = total_equity
            .0
            .checked_sub(self.cfg.initial_usdt.0)
            .ok_or_else(|| "net pnl overflow".to_owned())?;
        let net_return_bps =
            i64::try_from((i128::from(net_pnl_ticks) * BPS) / i128::from(self.cfg.initial_usdt.0))
                .map_err(|_| "net return bps overflow".to_owned())?;
        Ok(PaperStatusSnapshot {
            utc_ms: now_utc_ms,
            tick_count: self.tick_count,
            strategy_provenance: self.cfg.provenance.label(),
            risk_mode: format!("{:?}", self.engine.risk_mode()),
            halt_epoch: self.engine.halt_epoch().get(),
            initial_usdt_ticks: self.cfg.initial_usdt.0,
            total_equity_ticks: total_equity.0,
            adjusted_equity_ticks: adjusted_equity.0,
            cm_usdt_ticks: state.cm_usdt_balance.0,
            um_usdt_ticks: state.um_usdt_balance.0,
            usdt_balance_ticks: state.usdt_balance.0,
            uni_mmr_bps,
            total_funding_net_ticks,
            total_fees_paid_ticks,
            total_interest_paid_ticks: state.interest_paid.0,
            net_pnl_ticks,
            net_return_bps,
            symbols,
        })
    }
}

const fn is_active_slice(phase: PhaseTag) -> bool {
    matches!(
        phase,
        PhaseTag::PerpMakerWorking
            | PhaseTag::AwaitingSpotHedge
            | PhaseTag::AutoFlatteningPerp
            | PhaseTag::FlattenedAndHalted
    )
}

fn utc_ms_to_micros(utc_ms: u64) -> Result<UtcMicros, String> {
    let us = i64::try_from(utc_ms)
        .ok()
        .and_then(|ms| ms.checked_mul(1_000))
        .ok_or_else(|| "utc_ms overflow".to_owned())?;
    Ok(UtcMicros::from_micros(us))
}

fn dynamic_slice_notional_ticks(equity: Cash, max_symbol_weight_bps: u32) -> Result<i64, String> {
    let raw = i128::from(equity.0.max(0)) * i128::from(max_symbol_weight_bps) / BPS;
    i64::try_from(raw.max(1_000 * i128::from(SCALE_I64)))
        .map_err(|_| "max slice notional overflow".to_owned())
}

fn dynamic_slice_cap(
    max_slice_notional_ticks: i64,
    mark_price: Price,
    held_qty: Qty,
    step_size: Qty,
) -> Result<Qty, String> {
    if mark_price.ticks() <= 0 {
        return Err("non-positive mark price for slice cap".to_owned());
    }
    let cap_raw =
        (i128::from(max_slice_notional_ticks) * 2 * SCALE) / i128::from(mark_price.ticks());
    let floor = i128::from(step_size.ticks()).max(i128::from(held_qty.ticks()));
    let cap_ticks =
        i64::try_from(cap_raw.max(floor)).map_err(|_| "slice cap overflow".to_owned())?;
    Qty::from_ticks(cap_ticks).map_err(|err| format!("slice cap: {err}"))
}

fn fee_usdt(qty: Qty, price: Price, rate: Ratio) -> Result<Cash, String> {
    if rate.ticks() < 0 {
        return Err("negative fee rate".to_owned());
    }
    let num = i128::from(qty.ticks())
        .checked_mul(i128::from(price.ticks()))
        .and_then(|value| value.checked_mul(i128::from(rate.ticks())))
        .ok_or_else(|| "fee overflow".to_owned())?;
    let rounded = round_against_trader(num, SCALE * SCALE, true)
        .map_err(|err| format!("fee rounding: {err}"))?;
    let ticks = i64::try_from(rounded).map_err(|_| "fee ticks overflow".to_owned())?;
    Ok(Cash(ticks))
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
struct WalQuote {
    spot_bid: i64,
    spot_ask: i64,
    perp_bid: i64,
    perp_ask: i64,
    mark_price: i64,
    index_price: i64,
    last_funding_rate: i64,
    next_funding_time_ms: u64,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
struct WalFundingStamp {
    funding_time_us: i64,
    available_us: i64,
    rate_ticks: i64,
    interval_hours: i64,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(tag = "kind")]
enum WalPayload {
    Init {
        now_mono_us: u64,
        now_utc_ms: u64,
        initial_quotes: BTreeMap<String, WalQuote>,
        initial_funding: BTreeMap<String, Vec<WalFundingStamp>>,
    },
    Poll {
        now_mono_us: u64,
        now_utc_ms: u64,
        quotes: BTreeMap<String, WalQuote>,
        fresh_funding: BTreeMap<String, Vec<WalFundingStamp>>,
    },
    FeedError {
        now_mono_us: u64,
        now_utc_ms: u64,
    },
}

#[derive(Serialize)]
struct WalDigestBody<'a> {
    v: u32,
    seq: u64,
    payload: &'a WalPayload,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
struct WalEnvelope {
    v: u32,
    seq: u64,
    payload: WalPayload,
    sha256: String,
}

fn wal_digest(v: u32, seq: u64, payload: &WalPayload) -> Result<String, String> {
    let bytes = serde_json::to_vec(&WalDigestBody { v, seq, payload })
        .map_err(|err| format!("serialize paper wal body: {err}"))?;
    Ok(sha256_hex(&bytes))
}

fn encode_wal_frame(seq: u64, payload: WalPayload) -> Result<String, String> {
    let sha256 = wal_digest(PAPER_WAL_VERSION, seq, &payload)?;
    let env = WalEnvelope {
        v: PAPER_WAL_VERSION,
        seq,
        payload,
        sha256,
    };
    serde_json::to_string(&env).map_err(|err| format!("serialize paper wal frame: {err}"))
}

fn parse_wal_frames(wal_text: &str) -> Result<Vec<WalEnvelope>, String> {
    if wal_text.is_empty() {
        return Err("corrupt paper wal: empty WAL".to_owned());
    }
    if !wal_text.ends_with('\n') {
        return Err("corrupt paper wal: truncated trailing line (missing newline)".to_owned());
    }
    let mut out: Vec<WalEnvelope> = Vec::new();
    for (line_idx, line) in wal_text.lines().enumerate() {
        let line_no = line_idx + 1;
        if line.is_empty() {
            return Err(format!("corrupt paper wal: empty line at {line_no}"));
        }
        let env: WalEnvelope = serde_json::from_str(line)
            .map_err(|err| format!("corrupt paper wal line {line_no}: {err}"))?;
        if env.v != PAPER_WAL_VERSION {
            return Err(format!(
                "corrupt paper wal line {line_no}: unsupported version {}",
                env.v
            ));
        }
        let expected_digest = wal_digest(env.v, env.seq, &env.payload)?;
        if env.sha256 != expected_digest {
            return Err(format!(
                "corrupt paper wal line {line_no}: checksum mismatch at seq {}",
                env.seq
            ));
        }
        let expected_seq = u64::try_from(out.len()).unwrap_or(u64::MAX);
        if env.seq == expected_seq {
            out.push(env);
        } else if let Some(prev) = out.last() {
            if env.seq == prev.seq && env.sha256 == prev.sha256 {
                continue;
            }
            return Err(format!(
                "corrupt paper wal line {line_no}: nonconsecutive or conflicting seq {} (expected {expected_seq})",
                env.seq
            ));
        } else {
            return Err(format!(
                "corrupt paper wal line {line_no}: first frame must have seq 0, got {}",
                env.seq
            ));
        }
    }
    Ok(out)
}

fn quotes_to_wal(quotes: &BTreeMap<Symbol, LiveQuote>) -> BTreeMap<String, WalQuote> {
    quotes
        .iter()
        .map(|(sym, q)| {
            (
                sym.as_str().to_owned(),
                WalQuote {
                    spot_bid: q.spot_bid.ticks(),
                    spot_ask: q.spot_ask.ticks(),
                    perp_bid: q.perp_bid.ticks(),
                    perp_ask: q.perp_ask.ticks(),
                    mark_price: q.mark_price.ticks(),
                    index_price: q.index_price.ticks(),
                    last_funding_rate: q.last_funding_rate.ticks(),
                    next_funding_time_ms: q.next_funding_time_ms,
                },
            )
        })
        .collect()
}

fn quotes_from_wal(
    quotes: &BTreeMap<String, WalQuote>,
) -> Result<BTreeMap<Symbol, LiveQuote>, String> {
    let mut out = BTreeMap::new();
    for (raw_sym, q) in quotes {
        let sym = Symbol::new(raw_sym)
            .map_err(|err| format!("corrupt paper wal symbol {raw_sym}: {err}"))?;
        let pos_price = |ticks: i64, field: &str| -> Result<Price, String> {
            if ticks <= 0 {
                return Err(format!(
                    "corrupt paper wal {sym}.{field}: non-positive price {ticks}"
                ));
            }
            Price::from_ticks(ticks)
                .map_err(|err| format!("corrupt paper wal {sym}.{field}: {err}"))
        };
        let spot_bid = pos_price(q.spot_bid, "spot_bid")?;
        let spot_ask = pos_price(q.spot_ask, "spot_ask")?;
        let perp_bid = pos_price(q.perp_bid, "perp_bid")?;
        let perp_ask = pos_price(q.perp_ask, "perp_ask")?;
        if spot_bid > spot_ask || perp_bid > perp_ask {
            return Err(format!("corrupt paper wal {sym}: crossed bid/ask"));
        }
        let mark_price = pos_price(q.mark_price, "mark_price")?;
        let index_price = pos_price(q.index_price, "index_price")?;
        out.insert(
            sym,
            LiveQuote {
                spot_bid,
                spot_ask,
                perp_bid,
                perp_ask,
                mark_price,
                index_price,
                last_funding_rate: Ratio::from_ticks(q.last_funding_rate),
                next_funding_time_ms: q.next_funding_time_ms,
            },
        );
    }
    Ok(out)
}

fn funding_to_wal(
    funding: &BTreeMap<Symbol, Vec<FundingStamp>>,
) -> BTreeMap<String, Vec<WalFundingStamp>> {
    funding
        .iter()
        .map(|(sym, rows)| {
            (
                sym.as_str().to_owned(),
                rows.iter()
                    .map(|s| WalFundingStamp {
                        funding_time_us: s.funding_time.micros(),
                        available_us: s.available.micros(),
                        rate_ticks: s.rate.ticks(),
                        interval_hours: s.interval_hours,
                    })
                    .collect(),
            )
        })
        .collect()
}

fn funding_from_wal(
    funding: &BTreeMap<String, Vec<WalFundingStamp>>,
) -> Result<BTreeMap<Symbol, Vec<FundingStamp>>, String> {
    let mut out = BTreeMap::new();
    for (raw_sym, rows) in funding {
        let sym = Symbol::new(raw_sym)
            .map_err(|err| format!("corrupt paper wal symbol {raw_sym}: {err}"))?;
        let mut parsed = Vec::with_capacity(rows.len());
        for row in rows {
            if row.interval_hours <= 0 {
                return Err(format!(
                    "corrupt paper wal {sym}: non-positive interval_hours {}",
                    row.interval_hours
                ));
            }
            if row.available_us < row.funding_time_us {
                return Err(format!(
                    "corrupt paper wal {sym}: available_us < funding_time_us"
                ));
            }
            parsed.push(FundingStamp {
                funding_time: UtcMicros::from_micros(row.funding_time_us),
                available: UtcMicros::from_micros(row.available_us),
                rate: Ratio::from_ticks(row.rate_ticks),
                interval_hours: row.interval_hours,
            });
        }
        out.insert(sym, parsed);
    }
    Ok(out)
}
