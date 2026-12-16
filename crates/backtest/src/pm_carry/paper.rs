//! Live public-market paper trading session for PM1 multi-symbol carry.
//!
//! Drives the real [`PmCarryEngine`] (with [`PmRiskGate`], [`PmCarryLedger`],
//! and 2-leg Maker-Taker slice FSM) from parsed Binance Spot and USD-M public
//! market snapshots. Never submits any exchange order, reads no API keys, and
//! performs zero network or filesystem I/O inside this module.

use std::collections::{BTreeMap, BTreeSet};

use parangsae_core::pm_universe::{quantize_maker_price, PmSymbolRule, PmUniverse};
use parangsae_core::{notional, Price, Qty, Ratio, Side, Symbol, UtcMicros, SCALE};
use parangsae_execution::papi::{PapiMethod, ShadowClock, ShadowJournalRecord, ShadowMarketEvent};
use parangsae_execution::pm_carry::{CarryIntent, HedgePolicy, PhaseTag, PmCarryEngine};
use parangsae_execution::Mono;
use parangsae_risk::pm_gate::{PmHaltCause, PmRiskGate, PmRiskLimits, PmRiskMode};
use parangsae_sim::pm_carry::{PmCarryLedger, PmFeeSchedule, PmMarks, PmMmr, PmSymbolSpec};
use parangsae_sim::{round_against_trader, Cash, FeeBps};
use serde::Deserialize;
use serde_json::{json, Map, Value};
use sha2::{Digest, Sha256};

use super::allocator::{
    entry_eligible, entry_qty, exit_due, funding_signal, target_notional, FundingSignal,
    PmCarryStrategyConfig,
};
use super::sim::PmCostModel;
use crate::FundingStamp;

const BPS: i128 = 10_000;
const EXTRA_HAIRCUT_BPS: u32 = 500;
const MINUTE_US: i64 = 60_000_000;
const HOUR_MS: u64 = 3_600_000;
const SCALE_I64: i64 = 100_000_000;

/// Parsed live mark and funding data from `GET /fapi/v1/premiumIndex`.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct LiveMarkFunding {
    pub mark_price: Price,
    pub index_price: Price,
    pub last_funding_rate: Ratio,
    pub next_funding_time_ms: u64,
}

/// Combined live Spot + Perp public market snapshot for one symbol.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct LiveQuote {
    pub spot_bid: Price,
    pub spot_ask: Price,
    pub perp_bid: Price,
    pub perp_ask: Price,
    pub mark_price: Price,
    pub index_price: Price,
    pub last_funding_rate: Ratio,
    pub next_funding_time_ms: u64,
}

impl LiveQuote {
    /// Midpoint of Spot bid/ask, floored to exact ticks.
    pub fn spot_mid(&self) -> Result<Price, String> {
        let mid = (i128::from(self.spot_bid.ticks()) + i128::from(self.spot_ask.ticks())) / 2;
        let ticks = i64::try_from(mid).map_err(|_| "spot mid overflow".to_owned())?;
        Price::from_ticks(ticks).map_err(|err| format!("invalid spot mid: {err}"))
    }

    /// `(ask - bid) * 10_000 / bid`, floored in bps.
    pub fn spot_spread_bps(&self) -> i64 {
        spread_bps(self.spot_bid, self.spot_ask)
    }

    /// `(ask - bid) * 10_000 / bid`, floored in bps.
    pub fn perp_spread_bps(&self) -> i64 {
        spread_bps(self.perp_bid, self.perp_ask)
    }

    /// Entry carry basis `(perp_bid - spot_ask) * 10_000 / spot_ask`, floored in bps.
    pub fn entry_basis_bps(&self) -> i64 {
        let denom = i128::from(self.spot_ask.ticks());
        if denom <= 0 {
            return 0;
        }
        let num = (i128::from(self.perp_bid.ticks()) - denom) * BPS;
        i64::try_from(num.div_euclid(denom)).unwrap_or(0)
    }
}

fn spread_bps(bid: Price, ask: Price) -> i64 {
    let denom = i128::from(bid.ticks());
    if denom <= 0 {
        return 0;
    }
    let num = (i128::from(ask.ticks()) - denom) * BPS;
    i64::try_from(num.div_euclid(denom)).unwrap_or(0)
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct WireServerTime {
    server_time: u64,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct WireBookTicker {
    symbol: String,
    bid_price: String,
    ask_price: String,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct WirePremiumIndex {
    symbol: String,
    mark_price: String,
    index_price: String,
    last_funding_rate: String,
    next_funding_time: u64,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct WireFundingHistoryRow {
    symbol: String,
    funding_time: i64,
    funding_rate: String,
}

/// Parses `GET /api/v3/time` or `GET /fapi/v1/time`.
pub fn parse_server_time_ms(json: &str) -> Result<u64, String> {
    let wire: WireServerTime =
        serde_json::from_str(json).map_err(|err| format!("server time json: {err}"))?;
    Ok(wire.server_time)
}

/// Parses `GET /api/v3/ticker/bookTicker` or `GET /fapi/v1/ticker/bookTicker`
/// filtered to `symbols`.
pub fn parse_book_tickers(
    json: &str,
    symbols: &BTreeSet<Symbol>,
) -> Result<BTreeMap<Symbol, (Price, Price)>, String> {
    let rows: Vec<WireBookTicker> =
        serde_json::from_str(json).map_err(|err| format!("bookTicker json: {err}"))?;
    let mut out = BTreeMap::new();
    for row in rows {
        let Ok(sym) = Symbol::new(&row.symbol) else {
            continue;
        };
        if !symbols.contains(&sym) {
            continue;
        }
        let bid = parse_positive_price(&row.bid_price, "bidPrice")?;
        let ask = parse_positive_price(&row.ask_price, "askPrice")?;
        if bid > ask {
            return Err(format!(
                "{sym}: crossed bookTicker bid={} > ask={}",
                bid.ticks(),
                ask.ticks()
            ));
        }
        out.insert(sym, (bid, ask));
    }
    Ok(out)
}

/// Parses `GET /fapi/v1/premiumIndex` filtered to `symbols`.
pub fn parse_premium_index(
    json: &str,
    symbols: &BTreeSet<Symbol>,
) -> Result<BTreeMap<Symbol, LiveMarkFunding>, String> {
    let rows: Vec<WirePremiumIndex> =
        serde_json::from_str(json).map_err(|err| format!("premiumIndex json: {err}"))?;
    let mut out = BTreeMap::new();
    for row in rows {
        let Ok(sym) = Symbol::new(&row.symbol) else {
            continue;
        };
        if !symbols.contains(&sym) {
            continue;
        }
        let mark_price = parse_positive_price(&row.mark_price, "markPrice")?;
        let index_price = parse_positive_price(&row.index_price, "indexPrice")?;
        let rate_ticks = parangsae_execution::papi::parse_decimal_ticks(&row.last_funding_rate)
            .map_err(|err| format!("{sym} lastFundingRate: {err}"))?;
        out.insert(
            sym,
            LiveMarkFunding {
                mark_price,
                index_price,
                last_funding_rate: Ratio::from_ticks(rate_ticks),
                next_funding_time_ms: row.next_funding_time,
            },
        );
    }
    Ok(out)
}

/// Parses `GET /fapi/v1/fundingRate?symbol=<SYM>&limit=<N>` into sorted causal
/// [`FundingStamp`]s (`available = funding_time + 60s`).
pub fn parse_funding_history(json: &str, symbol: &Symbol) -> Result<Vec<FundingStamp>, String> {
    let rows: Vec<WireFundingHistoryRow> =
        serde_json::from_str(json).map_err(|err| format!("fundingRate json: {err}"))?;
    let mut parsed: Vec<(i64, Ratio)> = Vec::with_capacity(rows.len());
    for row in rows {
        if row.symbol != symbol.as_str() {
            return Err(format!(
                "fundingRate symbol mismatch: expected {symbol}, got {}",
                row.symbol
            ));
        }
        let funding_us = row
            .funding_time
            .checked_mul(1_000)
            .ok_or_else(|| "fundingTime overflow".to_owned())?;
        let rate_ticks = parangsae_execution::papi::parse_decimal_ticks(&row.funding_rate)
            .map_err(|err| format!("{symbol} fundingRate: {err}"))?;
        parsed.push((funding_us, Ratio::from_ticks(rate_ticks)));
    }
    parsed.sort_by_key(|(ts, _)| *ts);
    parsed.dedup_by_key(|(ts, _)| *ts);

    let mut out = Vec::with_capacity(parsed.len());
    for (idx, &(ts_us, rate)) in parsed.iter().enumerate() {
        let interval_hours = if idx > 0 {
            let delta_h = (ts_us - parsed[idx - 1].0) / 3_600_000_000;
            if delta_h > 0 {
                delta_h
            } else {
                8
            }
        } else {
            8
        };
        let available_us = ts_us
            .checked_add(MINUTE_US)
            .ok_or_else(|| "funding available overflow".to_owned())?;
        out.push(FundingStamp {
            funding_time: UtcMicros::from_micros(ts_us),
            available: UtcMicros::from_micros(available_us),
            rate,
            interval_hours,
        });
    }
    Ok(out)
}

fn parse_positive_price(raw: &str, field: &str) -> Result<Price, String> {
    let ticks = parangsae_execution::papi::parse_decimal_ticks(raw)
        .map_err(|err| format!("{field}: {err}"))?;
    Price::from_ticks(ticks).map_err(|err| format!("{field}: {err}"))
}

/// Explicit provenance of the strategy parameters driving [`PmPaperSession`].
///
/// Intentionally has no `Default`: callers must either pass a backtest report
/// JSON whose `gate_verdict.status == "PASS"` or explicitly opt into
/// `UnverifiedManual` so unverified or failing parameters can never be framed
/// as a validated default.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum StrategyProvenance {
    VerifiedPassReport { report_digest: String },
    UnverifiedManual,
}

impl StrategyProvenance {
    pub fn label(&self) -> String {
        match self {
            Self::VerifiedPassReport { report_digest } => {
                let short = &report_digest[..report_digest.len().min(12)];
                format!("VERIFIED_PASS:{short}")
            }
            Self::UnverifiedManual => "UNVERIFIED_MANUAL".to_owned(),
        }
    }
}

/// Validates that a `pm_carry_batch` report JSON carries
/// `gate_verdict.status == "PASS"` with zero failures, `trial_count_total >= 2`,
/// and exact parameter and symbol-set parity with the requested live launch.
/// Refuses missing fields, forged 2-field payloads, mismatched parameters, or
/// single-trial throwaway reports.
pub fn verify_passing_report_json(
    json: &str,
    expected_strategy: &PmCarryStrategyConfig,
    expected_symbols: &[Symbol],
) -> Result<StrategyProvenance, String> {
    let value: Value =
        serde_json::from_str(json).map_err(|err| format!("invalid report JSON: {err}"))?;
    let verdict = value
        .get("gate_verdict")
        .ok_or_else(|| "report JSON is missing machine-checked gate_verdict".to_owned())?;
    let status = verdict
        .get("status")
        .and_then(Value::as_str)
        .ok_or_else(|| "report gate_verdict.status is missing or not a string".to_owned())?;
    let failures: Vec<&str> = verdict
        .get("failures")
        .and_then(Value::as_array)
        .ok_or_else(|| "report gate_verdict.failures is missing or not an array".to_owned())?
        .iter()
        .filter_map(Value::as_str)
        .collect();
    if status != "PASS" || !failures.is_empty() {
        return Err(format!(
            "refused report with gate_verdict status={status} failures=[{}]",
            failures.join(",")
        ));
    }
    let trials = value
        .get("trial_count_total")
        .and_then(Value::as_u64)
        .ok_or_else(|| "report JSON is missing trial_count_total".to_owned())?;
    if trials < 2 {
        return Err(format!(
            "refused report with trial_count_total={trials} (< 2; DSR requires >= 2 trials)"
        ));
    }
    let strat = value
        .get("strategy")
        .and_then(Value::as_object)
        .ok_or_else(|| "report JSON is missing strategy parameter block".to_owned())?;
    let rep_k = strat
        .get("entry_cost_multiple_bps")
        .and_then(Value::as_u64)
        .ok_or_else(|| "report missing strategy.entry_cost_multiple_bps".to_owned())?;
    let rep_p = strat
        .get("negative_exit_persistence")
        .and_then(Value::as_u64)
        .ok_or_else(|| "report missing strategy.negative_exit_persistence".to_owned())?;
    let rep_h = strat
        .get("min_hold_hours")
        .and_then(Value::as_u64)
        .ok_or_else(|| "report missing strategy.min_hold_hours".to_owned())?;
    let rep_basis = strat
        .get("min_entry_basis_bps")
        .and_then(Value::as_i64)
        .ok_or_else(|| "report missing strategy.min_entry_basis_bps".to_owned())?;
    if rep_k != u64::from(expected_strategy.entry_cost_multiple_bps)
        || rep_p != u64::from(expected_strategy.negative_exit_persistence)
        || rep_h != u64::from(expected_strategy.min_hold_hours)
        || rep_basis != expected_strategy.min_entry_basis_bps
    {
        return Err(format!(
            "report strategy (k={rep_k}, p={rep_p}, h={rep_h}, basis={rep_basis}) does not match requested (k={}, p={}, h={}, basis={})",
            expected_strategy.entry_cost_multiple_bps,
            expected_strategy.negative_exit_persistence,
            expected_strategy.min_hold_hours,
            expected_strategy.min_entry_basis_bps
        ));
    }
    let rep_syms: BTreeSet<String> = value
        .get("per_symbol_funding_net")
        .and_then(Value::as_object)
        .ok_or_else(|| "report JSON is missing per_symbol_funding_net".to_owned())?
        .keys()
        .cloned()
        .collect();
    let req_syms: BTreeSet<String> = expected_symbols
        .iter()
        .map(|s| s.as_str().to_owned())
        .collect();
    if rep_syms != req_syms {
        return Err(format!(
            "report symbol set {rep_syms:?} does not match requested {req_syms:?}"
        ));
    }
    let digest = Sha256::digest(json.as_bytes());
    let mut hex = String::with_capacity(64);
    for byte in digest {
        hex.push_str(&format!("{byte:02x}"));
    }
    Ok(StrategyProvenance::VerifiedPassReport { report_digest: hex })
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

#[derive(Clone, Debug)]
struct PaperSymbolState {
    rule: PmSymbolRule,
    funding_history: Vec<FundingStamp>,
    last_settled_funding_ts: Option<UtcMicros>,
    held_since: Option<UtcMicros>,
    last_exit_settlement: Option<UtcMicros>,
    resting_maker: Option<RestingPaperMaker>,
    latest_quote: LiveQuote,
    maker_quotes_placed: u64,
    maker_quotes_filled: u64,
    maker_quotes_timed_out: u64,
    spot_hedges_filled: u64,
    funding_settlements_applied: u64,
}

/// Per-symbol status snapshot emitted on every poll.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PaperSymbolStatus {
    pub symbol: Symbol,
    pub phase: PhaseTag,
    pub spot_qty_ticks: i64,
    pub perp_short_qty_ticks: i64,
    pub spot_bid_ticks: i64,
    pub spot_ask_ticks: i64,
    pub perp_bid_ticks: i64,
    pub perp_ask_ticks: i64,
    pub mark_price_ticks: i64,
    pub spot_spread_bps: i64,
    pub perp_spread_bps: i64,
    pub entry_basis_bps: i64,
    pub last_funding_rate_ticks: i64,
    pub trailing_72h_funding_ticks: i64,
    pub entry_eligible: bool,
    pub entry_block_reasons: Vec<EntryBlockReason>,
    pub resting_maker_limit_ticks: Option<i64>,
    pub funding_net_ticks: i64,
    pub fees_paid_ticks: i64,
    pub maker_quotes_placed: u64,
    pub maker_quotes_filled: u64,
    pub maker_quotes_timed_out: u64,
    pub spot_hedges_filled: u64,
    pub funding_settlements_applied: u64,
}

/// Portfolio-level status snapshot emitted on every poll.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PaperStatusSnapshot {
    pub utc_ms: u64,
    pub tick_count: u64,
    pub strategy_provenance: String,
    pub risk_mode: String,
    pub halt_epoch: u64,
    pub initial_usdt_ticks: i64,
    pub total_equity_ticks: i64,
    pub adjusted_equity_ticks: i64,
    pub cm_usdt_ticks: i64,
    pub um_usdt_ticks: i64,
    pub usdt_balance_ticks: i64,
    pub uni_mmr_bps: Option<u64>,
    pub total_funding_net_ticks: i64,
    pub total_fees_paid_ticks: i64,
    pub total_interest_paid_ticks: i64,
    pub net_pnl_ticks: i64,
    pub net_return_bps: i64,
    pub symbols: Vec<PaperSymbolStatus>,
}

impl PaperStatusSnapshot {
    pub fn to_json_string(&self) -> String {
        let mut sym_map = Map::new();
        for s in &self.symbols {
            sym_map.insert(
                s.symbol.as_str().to_owned(),
                json!({
                    "entry_basis_bps": s.entry_basis_bps,
                    "entry_block_reasons": s
                        .entry_block_reasons
                        .iter()
                        .map(EntryBlockReason::code)
                        .collect::<Vec<_>>(),
                    "entry_eligible": s.entry_eligible,
                    "fees_paid_ticks": s.fees_paid_ticks,
                    "funding_net_ticks": s.funding_net_ticks,
                    "funding_settlements_applied": s.funding_settlements_applied,
                    "last_funding_rate_ticks": s.last_funding_rate_ticks,
                    "maker_quotes_filled": s.maker_quotes_filled,
                    "maker_quotes_placed": s.maker_quotes_placed,
                    "maker_quotes_timed_out": s.maker_quotes_timed_out,
                    "mark_price_ticks": s.mark_price_ticks,
                    "perp_ask_ticks": s.perp_ask_ticks,
                    "perp_bid_ticks": s.perp_bid_ticks,
                    "perp_short_qty_ticks": s.perp_short_qty_ticks,
                    "perp_spread_bps": s.perp_spread_bps,
                    "phase": format!("{:?}", s.phase),
                    "resting_maker_limit_ticks": s.resting_maker_limit_ticks,
                    "spot_ask_ticks": s.spot_ask_ticks,
                    "spot_bid_ticks": s.spot_bid_ticks,
                    "spot_hedges_filled": s.spot_hedges_filled,
                    "spot_qty_ticks": s.spot_qty_ticks,
                    "spot_spread_bps": s.spot_spread_bps,
                    "trailing_72h_funding_ticks": s.trailing_72h_funding_ticks,
                }),
            );
        }
        json!({
            "adjusted_equity_ticks": self.adjusted_equity_ticks,
            "cm_usdt_ticks": self.cm_usdt_ticks,
            "halt_epoch": self.halt_epoch,
            "initial_usdt_ticks": self.initial_usdt_ticks,
            "net_pnl_ticks": self.net_pnl_ticks,
            "net_return_bps": self.net_return_bps,
            "risk_mode": self.risk_mode,
            "strategy_provenance": self.strategy_provenance,
            "symbols": Value::Object(sym_map),
            "tick_count": self.tick_count,
            "total_equity_ticks": self.total_equity_ticks,
            "total_fees_paid_ticks": self.total_fees_paid_ticks,
            "total_funding_net_ticks": self.total_funding_net_ticks,
            "total_interest_paid_ticks": self.total_interest_paid_ticks,
            "um_usdt_ticks": self.um_usdt_ticks,
            "uni_mmr_bps": self.uni_mmr_bps,
            "usdt_balance_ticks": self.usdt_balance_ticks,
            "utc_ms": self.utc_ms,
        })
        .to_string()
    }

    pub fn format_human_line(&self) -> String {
        let eq = format_usdt_2dp(self.total_equity_ticks);
        let pnl = format_signed_usdt_2dp(self.net_pnl_ticks);
        let fund = format_signed_usdt_2dp(self.total_funding_net_ticks);
        let fees = format_usdt_2dp(self.total_fees_paid_ticks);
        let intr = format_usdt_2dp(self.total_interest_paid_ticks);
        let mmr = match self.uni_mmr_bps {
            None => "INF(flat)".to_owned(),
            Some(bps) => format!("{}.{:02}x", bps / 10_000, (bps % 10_000) / 100),
        };
        let mut syms = String::new();
        for s in &self.symbols {
            if !syms.is_empty() {
                syms.push_str(" | ");
            }
            let f72_bp = s.trailing_72h_funding_ticks / 10_000;
            let f72_frac = (s.trailing_72h_funding_ticks.abs() % 10_000) / 100;
            let short_flag = if s.perp_short_qty_ticks > 0 {
                "SHORT"
            } else if s.resting_maker_limit_ticks.is_some() {
                "QUOTING"
            } else {
                "FLAT"
            };
            let gate_text = if s.entry_eligible {
                "elig=Y".to_owned()
            } else {
                let codes: Vec<&str> = s
                    .entry_block_reasons
                    .iter()
                    .map(EntryBlockReason::code)
                    .collect();
                format!("block={}", codes.join("+"))
            };
            syms.push_str(&format!(
                "{}:{} f72={}.{:02}bp basis={}bp {} fill={}/{}",
                s.symbol,
                short_flag,
                f72_bp,
                f72_frac,
                s.entry_basis_bps,
                gate_text,
                s.maker_quotes_filled,
                s.maker_quotes_placed,
            ));
        }
        format!(
            "[tick={} prov={} mode={} epoch={}] eq={} USDT pnl={} ({}bp) fund={} fees={} int={} mmr={} || {}",
            self.tick_count, self.strategy_provenance, self.risk_mode, self.halt_epoch, eq, pnl, self.net_return_bps, fund, fees, intr, mmr, syms
        )
    }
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
    /// Proof that read-only HTTP verb is the only wire capability referenced.
    _read_only_marker: PapiMethod,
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
        let whitelist = PmUniverse::default_large_cap_whitelist()
            .map_err(|err| format!("whitelist error: {err}"))?;
        let mut rules = Vec::with_capacity(cfg.symbols.len());
        let mut specs = BTreeMap::new();
        let mut marks: PmMarks = BTreeMap::new();
        let mut slice_caps = BTreeMap::new();
        let mut states = BTreeMap::new();

        let max_slice_notional =
            i128::from(cfg.initial_usdt.0) * i128::from(cfg.strategy.max_symbol_weight_bps) / BPS;
        let max_slice_notional_ticks =
            i64::try_from(max_slice_notional.max(1_000 * i128::from(SCALE_I64)))
                .map_err(|_| "max slice notional overflow".to_owned())?;

        for symbol in &cfg.symbols {
            let rule = whitelist
                .rule(symbol)
                .ok_or_else(|| format!("{symbol} is not in PM large-cap whitelist"))?
                .clone();
            let quote = *initial_quotes
                .get(symbol)
                .ok_or_else(|| format!("missing initial quote for {symbol}"))?;
            let spot_mid = quote.spot_mid()?;
            let ratio_bps = rule
                .collateral_ratio_bps
                .saturating_sub(EXTRA_HAIRCUT_BPS)
                .max(1);
            specs.insert(
                symbol.clone(),
                PmSymbolSpec {
                    symbol: symbol.clone(),
                    collateral_ratio_bps: ratio_bps,
                    maint_margin_bps: rule.maint_margin_bps,
                },
            );
            marks.insert(symbol.clone(), (spot_mid, quote.mark_price));

            // Allow a single slice up to 2x max_slice_notional at current mark so
            // price swings never block legitimate exits.
            let cap_raw = (i128::from(max_slice_notional_ticks) * 2 * SCALE)
                / i128::from(quote.mark_price.ticks());
            let cap_ticks = i64::try_from(cap_raw.max(i128::from(rule.perp_step_size.ticks())))
                .map_err(|_| format!("{symbol} slice cap overflow"))?;
            let cap_qty =
                Qty::from_ticks(cap_ticks).map_err(|err| format!("{symbol} slice cap: {err}"))?;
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
                    held_since: None,
                    last_exit_settlement: None,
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

        let fees = PmFeeSchedule {
            spot_taker_bps: FeeBps(0),
            perp_maker_bps: FeeBps(0),
            perp_taker_bps: FeeBps(0),
            negative_usdt_hourly_rate: cfg.costs.negative_usdt_hourly_rate,
        };
        let ledger = PmCarryLedger::new(cfg.initial_usdt, specs, fees)
            .map_err(|err| format!("ledger init: {err:?}"))?;
        let limits = PmRiskLimits {
            uni_mmr_delever_bps: 25_000,
            uni_mmr_emergency_bps: 18_000,
            drawdown_delever_bps: 400,
            drawdown_emergency_bps: 600,
            max_symbol_weight_bps: cfg.strategy.max_symbol_weight_bps,
            min_usdt_buffer_bps: i64::from(cfg.strategy.min_usdt_buffer_bps),
            max_slice_notional_ticks,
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
        .map_err(|err| format!("engine init: {err:?}"))?;

        Ok(Self {
            cfg,
            engine,
            states,
            last_feed_mono: now_mono,
            last_interest_hour: now_utc_ms / HOUR_MS,
            tick_count: 0,
            _read_only_marker: PapiMethod::Get,
        })
    }

    pub const fn engine(&self) -> &PmCarryEngine {
        &self.engine
    }

    pub fn export_trace_jsonl(&self) -> Result<String, String> {
        self.engine
            .export_trace_jsonl()
            .map_err(|err| format!("trace export: {err}"))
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
        let now_us = UtcMicros::from_micros(
            i64::try_from(now_utc_ms)
                .ok()
                .and_then(|ms| ms.checked_mul(1_000))
                .ok_or_else(|| "utc_ms overflow".to_owned())?,
        );

        // 1. Update marks & BookTicker quotes on the engine and record WAL frames.
        for symbol in &self.cfg.symbols {
            let quote = *quotes
                .get(symbol)
                .ok_or_else(|| format!("missing poll quote for {symbol}"))?;
            let spot_mid = quote.spot_mid()?;
            self.engine
                .on_mark(symbol, spot_mid, quote.mark_price, now_mono)
                .map_err(|err| format!("on_mark({symbol}): {err:?}"))?;
            if let Some(st) = self.states.get_mut(symbol) {
                st.latest_quote = quote;
            }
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

        // 2. Apply any newly settled funding rows idempotently (deduplicated by funding_time).
        for symbol in &self.cfg.symbols {
            let Some(rows) = fresh_funding.get(symbol) else {
                continue;
            };
            let mut newly_settled = Vec::new();
            if let Some(st) = self.states.get_mut(symbol) {
                for stamp in rows {
                    if st
                        .last_settled_funding_ts
                        .is_none_or(|last| stamp.funding_time > last)
                    {
                        st.funding_history.push(*stamp);
                        st.last_settled_funding_ts = Some(stamp.funding_time);
                        newly_settled.push(*stamp);
                    }
                }
                if !newly_settled.is_empty() {
                    st.funding_history.sort_by_key(|s| s.funding_time);
                    st.funding_history.dedup_by_key(|s| s.funding_time);
                }
            }
            for stamp in newly_settled {
                self.engine
                    .on_funding(symbol, stamp.rate, now_mono)
                    .map_err(|err| format!("on_funding({symbol}): {err:?}"))?;
                if let Some(st) = self.states.get_mut(symbol) {
                    st.funding_settlements_applied += 1;
                }
                wal_records.push(ShadowJournalRecord::MarketEvent {
                    event: ShadowMarketEvent::Funding {
                        symbol: symbol.clone(),
                        rate: stamp.rate,
                        now: now_mono,
                    },
                    utc_ms: now_utc_ms,
                });
                events.push(format!(
                    "FUNDING_SETTLED {symbol} rate_ticks={} funding_time_us={}",
                    stamp.rate.ticks(),
                    stamp.funding_time.micros()
                ));
            }
        }

        // 3. Accrue sub-wallet borrow interest whenever a UTC hour boundary passes.
        let current_hour = now_utc_ms / HOUR_MS;
        if current_hour > self.last_interest_hour {
            let delta = u32::try_from(current_hour - self.last_interest_hour).unwrap_or(1);
            let before = self.engine.ledger().state().interest_paid;
            self.engine
                .on_interest_hours(delta, now_mono)
                .map_err(|err| format!("on_interest_hours({delta}): {err:?}"))?;
            self.last_interest_hour = current_hour;
            let after = self.engine.ledger().state().interest_paid;
            if after.0 > before.0 {
                events.push(format!(
                    "INTEREST_ACCRUED hours={delta} charged_ticks={}",
                    after.0 - before.0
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
            for symbol in &self.cfg.symbols {
                if self
                    .states
                    .get(symbol)
                    .and_then(|s| s.resting_maker)
                    .is_some()
                {
                    let _ = self.engine.on_maker_canceled(symbol, now_mono);
                    if let Some(st) = self.states.get_mut(symbol) {
                        st.resting_maker = None;
                        st.maker_quotes_timed_out += 1;
                    }
                }
            }
            halted_now = true;
        }
        Ok((halted_now, self.status(now_utc_ms)?))
    }

    fn process_resting_makers(
        &mut self,
        now_mono: Mono,
        now_us: UtcMicros,
        events: &mut Vec<String>,
    ) -> Result<(), String> {
        let symbols = self.cfg.symbols.clone();
        for symbol in symbols {
            let Some(maker) = self.states.get(&symbol).and_then(|s| s.resting_maker) else {
                continue;
            };
            let quote = self.states[&symbol].latest_quote;
            let crossed = match maker.intent {
                CarryIntent::OpenCarry => quote.perp_bid > maker.limit,
                CarryIntent::ReduceCarry => quote.perp_ask < maker.limit,
            };
            if crossed {
                let perp_fee = fee_usdt(maker.qty, maker.limit, self.cfg.costs.perp_maker_fee)?;
                self.engine
                    .on_perp_fill(&symbol, maker.qty, maker.limit, perp_fee, now_mono)
                    .map_err(|err| format!("on_perp_fill({symbol}): {err:?}"))?;
                let spot_side = maker.intent.spot_side();
                let spot_base = match spot_side {
                    Side::Buy => quote.spot_ask,
                    Side::Sell => quote.spot_bid,
                };
                let spot_fill_px =
                    slipped_price(spot_base, self.cfg.costs.taker_slippage, spot_side)?;
                let spot_fee = fee_usdt(maker.qty, spot_fill_px, self.cfg.costs.spot_taker_fee)?;
                self.engine
                    .on_spot_ioc_report(&symbol, maker.qty, spot_fill_px, spot_fee, now_mono)
                    .map_err(|err| format!("on_spot_ioc_report({symbol}): {err:?}"))?;

                let st = self.states.get_mut(&symbol).expect("symbol exists");
                st.resting_maker = None;
                st.maker_quotes_filled += 1;
                st.spot_hedges_filled += 1;
                match maker.intent {
                    CarryIntent::OpenCarry => st.held_since = Some(now_us),
                    CarryIntent::ReduceCarry => {
                        st.held_since = None;
                        st.last_exit_settlement = maker.exit_settlement;
                    }
                }
                events.push(format!(
                    "MAKER_FILLED_AND_HEDGED {symbol} intent={:?} qty_ticks={} perp_px={} spot_px={}",
                    maker.intent,
                    maker.qty.ticks(),
                    maker.limit.ticks(),
                    spot_fill_px.ticks()
                ));
            } else if now_mono >= maker.deadline_mono {
                self.engine
                    .on_maker_canceled(&symbol, now_mono)
                    .map_err(|err| format!("on_maker_canceled({symbol}): {err:?}"))?;
                let st = self.states.get_mut(&symbol).expect("symbol exists");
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

    fn evaluate_strategy(
        &mut self,
        now_mono: Mono,
        now_us: UtcMicros,
        events: &mut Vec<String>,
    ) -> Result<(), String> {
        let risk_mode = self.engine.risk_mode();
        let symbols = self.cfg.symbols.clone();
        let mut entrants: Vec<Symbol> = Vec::new();

        for symbol in &symbols {
            let phase_tag = self
                .engine
                .phase(symbol)
                .map(|p| p.tag())
                .unwrap_or(PhaseTag::Idle);
            if matches!(
                phase_tag,
                PhaseTag::PerpMakerWorking
                    | PhaseTag::AwaitingSpotHedge
                    | PhaseTag::AutoFlatteningPerp
                    | PhaseTag::FlattenedAndHalted
            ) {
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
            let st = &self.states[symbol];
            let signal = funding_signal(
                &st.funding_history,
                now_us,
                self.cfg.strategy.window_us(),
                self.cfg.strategy.negative_exit_persistence,
            )
            .map_err(|err| format!("funding_signal({symbol}): {err}"))?;

            let is_held = pos.perp_short_qty.ticks() > 0;
            if is_held {
                let risk_exit = !matches!(risk_mode, PmRiskMode::Normal);
                let funding_exit = st
                    .held_since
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
                        match self.engine.prepare_slice(
                            symbol,
                            CarryIntent::ReduceCarry,
                            qty,
                            limit,
                        ) {
                            Ok(prepared) => {
                                let approved_qty = prepared.qty();
                                let approved_limit = prepared.limit_price();
                                self.engine
                                    .dispatch_slice(prepared)
                                    .map_err(|err| format!("dispatch exit({symbol}): {err:?}"))?;
                                let deadline = Mono::from_micros(
                                    now_mono
                                        .micros()
                                        .saturating_add(self.cfg.strategy.maker_timeout_us),
                                );
                                let st_mut = self.states.get_mut(symbol).expect("symbol exists");
                                st_mut.resting_maker = Some(RestingPaperMaker {
                                    intent: CarryIntent::ReduceCarry,
                                    qty: approved_qty,
                                    limit: approved_limit,
                                    deadline_mono: deadline,
                                    exit_settlement: signal.latest.map(|s| s.funding_time),
                                });
                                st_mut.maker_quotes_placed += 1;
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
            } else if self.entry_block_reasons(symbol, &signal).is_empty() {
                entrants.push(symbol.clone());
            }
        }

        if entrants.is_empty() {
            return Ok(());
        }

        let n_universe = u32::try_from(self.cfg.symbols.len().max(1)).unwrap_or(1);
        let n_new = u32::try_from(entrants.len()).unwrap_or(1);
        let equity = self
            .engine
            .ledger()
            .total_equity(self.engine.marks())
            .map_err(|err| format!("total_equity: {err:?}"))?;
        let usdt = self.engine.ledger().state().usdt_balance;
        let leg_notional = target_notional(&self.cfg.strategy, equity, usdt, n_universe, n_new)
            .map_err(|err| format!("target_notional: {err}"))?;

        for symbol in entrants {
            let st = &self.states[&symbol];
            let limit =
                quantize_maker_price(st.latest_quote.perp_ask, st.rule.perp_tick_size, Side::Sell)
                    .map_err(|err| format!("entry maker price({symbol}): {err}"))?;
            let Some(qty) = entry_qty(leg_notional, limit, st.latest_quote.mark_price, &st.rule)
                .map_err(|err| format!("entry_qty({symbol}): {err}"))?
            else {
                continue;
            };
            match self
                .engine
                .prepare_slice(&symbol, CarryIntent::OpenCarry, qty, limit)
            {
                Ok(prepared) => {
                    let approved_qty = prepared.qty();
                    let approved_limit = prepared.limit_price();
                    self.engine
                        .dispatch_slice(prepared)
                        .map_err(|err| format!("dispatch entry({symbol}): {err:?}"))?;
                    let deadline = Mono::from_micros(
                        now_mono
                            .micros()
                            .saturating_add(self.cfg.strategy.maker_timeout_us),
                    );
                    let st_mut = self.states.get_mut(&symbol).expect("symbol exists");
                    st_mut.resting_maker = Some(RestingPaperMaker {
                        intent: CarryIntent::OpenCarry,
                        qty: approved_qty,
                        limit: approved_limit,
                        deadline_mono: deadline,
                        exit_settlement: None,
                    });
                    st_mut.maker_quotes_placed += 1;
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
    fn entry_block_reasons(&self, symbol: &Symbol, sig: &FundingSignal) -> Vec<EntryBlockReason> {
        let mut reasons = Vec::new();
        if !matches!(self.engine.risk_mode(), PmRiskMode::Normal) {
            reasons.push(EntryBlockReason::RiskModeNotNormal);
        }
        let phase = self
            .engine
            .phase(symbol)
            .map(|p| p.tag())
            .unwrap_or(PhaseTag::Idle);
        if matches!(
            phase,
            PhaseTag::PerpMakerWorking
                | PhaseTag::AwaitingSpotHedge
                | PhaseTag::AutoFlatteningPerp
                | PhaseTag::FlattenedAndHalted
        ) {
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
        let st = &self.states[symbol];
        match sig.latest {
            None => reasons.push(EntryBlockReason::NoFundingHistory),
            Some(latest) => {
                if latest.rate.ticks() <= 0 {
                    reasons.push(EntryBlockReason::LatestFundingNonPositive);
                }
                if st
                    .last_exit_settlement
                    .is_some_and(|seen| latest.funding_time <= seen)
                {
                    reasons.push(EntryBlockReason::SameSettlementCooldown);
                }
                if latest.rate.ticks() > 0
                    && !st
                        .last_exit_settlement
                        .is_some_and(|seen| latest.funding_time <= seen)
                    && !entry_eligible(&self.cfg.strategy, sig, st.last_exit_settlement)
                {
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
        let now_us = UtcMicros::from_micros(
            i64::try_from(now_utc_ms)
                .ok()
                .and_then(|ms| ms.checked_mul(1_000))
                .ok_or_else(|| "utc_ms overflow".to_owned())?,
        );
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
            let st = &self.states[symbol];
            let sig = funding_signal(
                &st.funding_history,
                now_us,
                self.cfg.strategy.window_us(),
                self.cfg.strategy.negative_exit_persistence,
            )
            .map_err(|err| format!("signal({symbol}): {err}"))?;
            let block_reasons = self.entry_block_reasons(symbol, &sig);
            let eligible = block_reasons.is_empty();
            let phase = self
                .engine
                .phase(symbol)
                .map(|p| p.tag())
                .unwrap_or(PhaseTag::Idle);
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
        let net_pnl_ticks = total_equity.0 - self.cfg.initial_usdt.0;
        let net_return_bps =
            i64::try_from((i128::from(net_pnl_ticks) * BPS) / i128::from(self.cfg.initial_usdt.0))
                .unwrap_or(0);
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

fn fee_usdt(qty: Qty, price: Price, rate: Ratio) -> Result<Cash, String> {
    let notl = notional(price, qty).map_err(|err| format!("notional: {err}"))?;
    let scaled = i128::from(notl.ticks())
        .checked_mul(i128::from(rate.ticks()))
        .ok_or_else(|| "fee overflow".to_owned())?;
    let rounded =
        round_against_trader(scaled, SCALE, true).map_err(|err| format!("fee rounding: {err}"))?;
    let ticks = i64::try_from(rounded).map_err(|_| "fee ticks overflow".to_owned())?;
    Ok(Cash(ticks))
}

fn slipped_price(base: Price, slip: Ratio, side: Side) -> Result<Price, String> {
    let factor = match side {
        Side::Buy => SCALE + i128::from(slip.ticks()),
        Side::Sell => SCALE - i128::from(slip.ticks()),
    };
    let scaled = i128::from(base.ticks())
        .checked_mul(factor)
        .ok_or_else(|| "slippage overflow".to_owned())?;
    let round_up = matches!(side, Side::Buy);
    let adjusted = round_against_trader(scaled, SCALE, round_up)
        .map_err(|err| format!("slippage rounding: {err}"))?;
    let ticks = i64::try_from(adjusted).map_err(|_| "slippage ticks overflow".to_owned())?;
    Price::from_ticks(ticks).map_err(|err| format!("slipped price: {err}"))
}

fn format_usdt_2dp(ticks: i64) -> String {
    let abs = i128::from(ticks).abs();
    let whole = abs / i128::from(SCALE_I64);
    let cents = (abs % i128::from(SCALE_I64)) / 1_000_000;
    if ticks < 0 {
        format!("-{whole}.{cents:02}")
    } else {
        format!("{whole}.{cents:02}")
    }
}

fn format_signed_usdt_2dp(ticks: i64) -> String {
    let formatted = format_usdt_2dp(ticks);
    if ticks >= 0 {
        format!("+{formatted}")
    } else {
        formatted
    }
}
