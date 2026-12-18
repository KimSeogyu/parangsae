//! COIN-M quarterly delivery contango carry paper trading engine.
//!
//! Pure `i128` fixed-point (`10^8` ticks), 1x inverse coin-collateralized payoff,
//! zero borrow interest, zero floating-point arithmetic, zero order routes.

#![forbid(unsafe_code)]
#![deny(clippy::float_arithmetic)]
#![deny(clippy::cast_precision_loss)]

use std::collections::{BTreeMap, BTreeSet};
use std::fs::{self, File};
use std::io::Write;
use std::path::{Path, PathBuf};

use parangsae_core::{Price, SCALE};
use parangsae_execution::papi::parse_decimal_ticks;
use serde::{Deserialize, Serialize};

use crate::tradfi200::{check_not_holdout_path, AsyncWalConfig, AsyncWalSink, AsyncWalStats};

pub const SCALE_I128: i128 = SCALE;
pub const USDT_SCALE_I64: i64 = 100_000_000;
pub const DAY_MS: i64 = 86_400_000;
pub const BPS_DENOM: i128 = 10_000;
pub const TENTHS_BPS_DENOM: i128 = 100_000;
pub const TELEMETRY_MAX_BYTES: u64 = 16 * 1024 * 1024;
pub const TELEMETRY_MAX_ROTATED_FILES: usize = 3;
pub const TELEMETRY_FLUSH_INTERVAL_BARS: u64 = 12;

pub const fn cm_telemetry_wal_config() -> AsyncWalConfig {
    AsyncWalConfig::paper_default().with_rotation(TELEMETRY_MAX_BYTES, TELEMETRY_MAX_ROTATED_FILES)
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct CmDeliveryConfig {
    pub pairs: Vec<String>,
    pub initial_usdt_ticks: i64,
    pub min_annual_contango_bps: i64,
    pub min_dte_days: u32,
    pub roll_dte_days: u32,
    pub entry_cost_tenths_bps: i64,
    pub exit_cost_tenths_bps: i64,
    pub max_drawdown_bps: u32,
}

impl CmDeliveryConfig {
    pub fn validate(&self) -> Result<(), String> {
        if self.pairs.is_empty() {
            return Err("pairs must not be empty".to_owned());
        }
        let mut seen = BTreeSet::new();
        for pair in &self.pairs {
            let _ = spot_symbol_for_pair(pair)?;
            if !seen.insert(pair.as_str()) {
                return Err(format!("duplicate pair: {pair}"));
            }
        }
        if self.initial_usdt_ticks <= 0 {
            return Err("initial_usdt_ticks must be positive".to_owned());
        }
        if self.min_annual_contango_bps < 0 {
            return Err("min_annual_contango_bps must be non-negative".to_owned());
        }
        if self.min_dte_days == 0 {
            return Err("min_dte_days must be >= 1".to_owned());
        }
        if self.min_dte_days <= self.roll_dte_days {
            return Err("min_dte_days must be > roll_dte_days".to_owned());
        }
        if self.entry_cost_tenths_bps < 0 || self.exit_cost_tenths_bps < 0 {
            return Err("cost_tenths_bps must be non-negative".to_owned());
        }
        if self.max_drawdown_bps == 0 || self.max_drawdown_bps > 10_000 {
            return Err("max_drawdown_bps must be in 1..=10000".to_owned());
        }
        Ok(())
    }
}

pub fn spot_symbol_for_pair(pair: &str) -> Result<String, String> {
    if pair.ends_with("USDT") {
        return Err(format!(
            "invalid COIN-M pair '{pair}': expected <BASE>USD, not USDT-margined"
        ));
    }
    let Some(base) = pair.strip_suffix("USD") else {
        return Err(format!(
            "invalid COIN-M pair '{pair}': expected <BASE>USD suffix"
        ));
    };
    if base.is_empty()
        || !base
            .bytes()
            .all(|b| b.is_ascii_uppercase() || b.is_ascii_digit())
    {
        return Err(format!("invalid COIN-M pair '{pair}': invalid base asset"));
    }
    Ok(format!("{base}USDT"))
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct DeliveryContract {
    pub symbol: String,
    pub pair: String,
    pub contract_type: String,
    pub delivery_date_ms: i64,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct DeliveryBookQuote {
    pub bid_ticks: i64,
    pub ask_ticks: i64,
}

impl DeliveryBookQuote {
    pub fn mid_ticks(self) -> i64 {
        mid_ticks(self.bid_ticks, self.ask_ticks)
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct SpotBookQuote {
    pub bid_ticks: i64,
    pub ask_ticks: i64,
}

impl SpotBookQuote {
    pub fn mid_ticks(self) -> i64 {
        mid_ticks(self.bid_ticks, self.ask_ticks)
    }
}

impl From<(Price, Price)> for SpotBookQuote {
    fn from((bid, ask): (Price, Price)) -> Self {
        Self {
            bid_ticks: bid.ticks(),
            ask_ticks: ask.ticks(),
        }
    }
}

fn mid_ticks(bid_ticks: i64, ask_ticks: i64) -> i64 {
    let mid = (i128::from(bid_ticks) + i128::from(ask_ticks)) / 2;
    i64::try_from(mid).unwrap_or(bid_ticks)
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct WireDapiExchangeInfo {
    symbols: Vec<WireDapiSymbol>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct WireDapiSymbol {
    symbol: String,
    pair: String,
    #[serde(default)]
    contract_type: String,
    #[serde(default)]
    contract_status: String,
    #[serde(default)]
    delivery_date: i64,
}

/// Parses `GET /dapi/v1/exchangeInfo` filtering `contractStatus == "TRADING"` and
/// `contractType` in `["CURRENT_QUARTER", "NEXT_QUARTER"]`.
pub fn parse_dapi_exchange_info(json: &str) -> Result<Vec<DeliveryContract>, String> {
    let wire: WireDapiExchangeInfo =
        serde_json::from_str(json).map_err(|err| format!("dapi exchangeInfo json: {err}"))?;
    let mut out = Vec::new();
    for row in wire.symbols {
        if row.contract_status != "TRADING" {
            continue;
        }
        if row.contract_type != "CURRENT_QUARTER" && row.contract_type != "NEXT_QUARTER" {
            continue;
        }
        if row.symbol.trim().is_empty() || row.pair.trim().is_empty() || row.delivery_date <= 0 {
            return Err(format!(
                "invalid delivery contract row for symbol='{}' pair='{}'",
                row.symbol, row.pair
            ));
        }
        out.push(DeliveryContract {
            symbol: row.symbol,
            pair: row.pair,
            contract_type: row.contract_type,
            delivery_date_ms: row.delivery_date,
        });
    }
    Ok(out)
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct WireDapiBookTicker {
    symbol: String,
    bid_price: String,
    ask_price: String,
}

fn parse_positive_ticks(raw: &str, field: &str) -> Result<i64, String> {
    let normalized = match raw.split_once('.') {
        Some((int_part, frac_part)) if frac_part.len() > 8 => {
            format!("{int_part}.{}", &frac_part[..8])
        }
        _ => raw.to_owned(),
    };
    let ticks =
        parse_decimal_ticks(&normalized).map_err(|err| format!("{field} '{raw}': {err}"))?;
    if ticks <= 0 {
        return Err(format!("{field} must be positive, got '{raw}'"));
    }
    Ok(ticks)
}

/// Parses `GET /dapi/v1/ticker/bookTicker`.
///
/// When `filter_symbols` is `Some(set)`, only symbols in `set` are parsed and returned;
/// when `None`, all rows in the payload are parsed and validated.
pub fn parse_dapi_book_tickers(
    json: &str,
    filter_symbols: Option<&BTreeSet<String>>,
) -> Result<BTreeMap<String, DeliveryBookQuote>, String> {
    let rows: Vec<WireDapiBookTicker> =
        serde_json::from_str(json).map_err(|err| format!("dapi bookTicker json: {err}"))?;
    let mut out = BTreeMap::new();
    for row in rows {
        if let Some(filter) = filter_symbols {
            if !filter.contains(&row.symbol) {
                continue;
            }
        }
        let bid_ticks = parse_positive_ticks(&row.bid_price, "bidPrice")?;
        let ask_ticks = parse_positive_ticks(&row.ask_price, "askPrice")?;
        if bid_ticks > ask_ticks {
            return Err(format!(
                "{}: crossed bookTicker bid={} > ask={}",
                row.symbol, bid_ticks, ask_ticks
            ));
        }
        out.insert(
            row.symbol,
            DeliveryBookQuote {
                bid_ticks,
                ask_ticks,
            },
        );
    }
    Ok(out)
}

pub fn compute_basis_bps(fut_bid_ticks: i64, spot_ask_ticks: i64) -> Result<i64, String> {
    if fut_bid_ticks <= 0 || spot_ask_ticks <= 0 {
        return Err("prices must be positive for basis calculation".to_owned());
    }
    let diff = i128::from(fut_bid_ticks) - i128::from(spot_ask_ticks);
    let basis = (diff * BPS_DENOM) / i128::from(spot_ask_ticks);
    i64::try_from(basis).map_err(|_| "basis_bps overflow".to_owned())
}

pub fn compute_annualized_contango_bps(basis_bps: i64, dte_ms: i64) -> Result<i64, String> {
    if dte_ms <= 0 {
        return Err("dte_ms must be positive".to_owned());
    }
    let ann = (i128::from(basis_bps) * 365 * i128::from(DAY_MS)) / i128::from(dte_ms);
    i64::try_from(ann).map_err(|_| "annualized_contango_bps overflow".to_owned())
}

pub fn compute_annualized_contango_bps_direct(
    fut_bid_ticks: i64,
    spot_ask_ticks: i64,
    dte_ms: i64,
) -> Result<i64, String> {
    if fut_bid_ticks <= 0 || spot_ask_ticks <= 0 {
        return Err("prices must be positive for contango calculation".to_owned());
    }
    if dte_ms <= 0 {
        return Err("dte_ms must be positive".to_owned());
    }
    let diff = i128::from(fut_bid_ticks) - i128::from(spot_ask_ticks);
    let year_ms = 365_i128 * i128::from(DAY_MS);
    let scale_factor = BPS_DENOM
        .checked_mul(year_ms)
        .ok_or_else(|| "annualized_contango_bps scale overflow".to_owned())?;
    let ann = match (
        diff.checked_mul(scale_factor),
        i128::from(spot_ask_ticks).checked_mul(i128::from(dte_ms)),
    ) {
        (Some(num), Some(denom)) => num / denom,
        _ => {
            let basis_bps = compute_basis_bps(fut_bid_ticks, spot_ask_ticks)?;
            i128::from(compute_annualized_contango_bps(basis_bps, dte_ms)?)
        }
    };
    i64::try_from(ann).map_err(|_| "annualized_contango_bps overflow".to_owned())
}

/// Computes 1x inverse coin-collateralized MTM equity in USD ticks (`10^8`):
/// `coin_qty_ticks * spot_mid_ticks / SCALE * fut_entry_ticks / fut_mid_ticks`.
///
/// Attempts full-precision `i128` `(q * spot_mid * fut_entry) / (SCALE * fut_mid)` first
/// to eliminate intermediate truncation, falling back to checked two-step scaling on
/// extreme inputs so `i128` never overflows.
pub fn compute_slot_mtm_ticks(
    coin_qty_ticks: i64,
    spot_mid_ticks: i64,
    fut_entry_ticks: i64,
    fut_mid_ticks: i64,
) -> Result<i64, String> {
    if coin_qty_ticks < 0 {
        return Err("coin_qty_ticks must be non-negative".to_owned());
    }
    if coin_qty_ticks == 0 {
        return Ok(0);
    }
    if spot_mid_ticks <= 0 || fut_entry_ticks <= 0 || fut_mid_ticks <= 0 {
        return Err("MTM prices must be positive".to_owned());
    }
    let q = i128::from(coin_qty_ticks);
    let s = i128::from(spot_mid_ticks);
    let fe = i128::from(fut_entry_ticks);
    let fm = i128::from(fut_mid_ticks);

    let mtm = if let Some(num) = q.checked_mul(s).and_then(|v| v.checked_mul(fe)) {
        let denom = SCALE_I128
            .checked_mul(fm)
            .ok_or_else(|| "mtm denominator overflow".to_owned())?;
        num / denom
    } else {
        let coin_usd = q
            .checked_mul(s)
            .ok_or_else(|| "mtm coin_usd overflow".to_owned())?
            / SCALE_I128;
        coin_usd
            .checked_mul(fe)
            .ok_or_else(|| "mtm coin_usd * fut_entry overflow".to_owned())?
            / fm
    };
    i64::try_from(mtm).map_err(|_| "slot MTM overflows i64".to_owned())
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct CmSlotPosition {
    pub contract_symbol: String,
    pub pair: String,
    pub delivery_date_ms: i64,
    pub coin_qty_ticks: i64,
    pub spot_entry_ticks: i64,
    pub fut_entry_ticks: i64,
    pub entry_ms: i64,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct CmPairEvaluation {
    pub pair: String,
    pub contract: Option<String>,
    pub dte_days: Option<i64>,
    pub basis_bps: Option<i64>,
    pub annualized_contango_bps: Option<i64>,
    pub block_reason: Option<String>,
    pub coin_qty_ticks: i64,
    pub mtm_usd_ticks: i64,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct CmStepOutcome {
    pub now_ms: i64,
    pub equity_ticks: i64,
    pub cash_ticks: i64,
    pub peak_equity_ticks: i64,
    pub total_fees_ticks: i64,
    pub bars_evaluated: u64,
    pub trades_executed: u64,
    pub risk_halted: bool,
    pub halt_cause: Option<String>,
    pub halt_epoch: u64,
    pub pairs: BTreeMap<String, CmPairEvaluation>,
    pub events_emitted: usize,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(tag = "kind")]
pub enum CmWalEvent {
    Open {
        seq: u64,
        ts_ms: i64,
        slot: CmSlotPosition,
        alloc_ticks: i64,
        entry_cost_ticks: i64,
        cash_ticks: i64,
        total_fees_ticks: i64,
        trades_executed: u64,
    },
    Settle {
        seq: u64,
        ts_ms: i64,
        pair: String,
        contract_symbol: String,
        payoff_ticks: i64,
        exit_cost_ticks: i64,
        cash_ticks: i64,
        total_fees_ticks: i64,
        trades_executed: u64,
    },
    Flatten {
        seq: u64,
        ts_ms: i64,
        pair: String,
        contract_symbol: String,
        payoff_ticks: i64,
        exit_cost_ticks: i64,
        cash_ticks: i64,
        total_fees_ticks: i64,
        trades_executed: u64,
    },
    Halt {
        seq: u64,
        ts_ms: i64,
        cause: String,
        halt_epoch: u64,
    },
}

impl CmWalEvent {
    const fn seq(&self) -> u64 {
        match self {
            Self::Open { seq, .. }
            | Self::Settle { seq, .. }
            | Self::Flatten { seq, .. }
            | Self::Halt { seq, .. } => *seq,
        }
    }
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
struct CmTelemetryRecord {
    ts_ms: i64,
    equity_ticks: i64,
    cash_ticks: i64,
    peak_equity_ticks: i64,
    trades_executed: u64,
    open_slots: usize,
    risk_halted: bool,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct CmDeliverySnapshot {
    pub config: CmDeliveryConfig,
    pub cash_ticks: i64,
    pub peak_equity_ticks: i64,
    pub total_fees_ticks: i64,
    pub bars_evaluated: u64,
    pub trades_executed: u64,
    pub risk_halted: bool,
    pub halt_cause: Option<String>,
    pub halt_epoch: u64,
    pub last_event_seq: u64,
    pub positions: BTreeMap<String, CmSlotPosition>,
    pub last_marks: BTreeMap<String, (i64, i64)>,
}

pub struct CmDeliverySession {
    config: CmDeliveryConfig,
    cash_ticks: i64,
    peak_equity_ticks: i64,
    total_fees_ticks: i64,
    bars_evaluated: u64,
    trades_executed: u64,
    risk_halted: bool,
    halt_cause: Option<String>,
    halt_epoch: u64,
    last_event_seq: u64,
    positions: BTreeMap<String, CmSlotPosition>,
    last_marks: BTreeMap<String, (i64, i64)>,
    wal_path: PathBuf,
    telemetry_path: PathBuf,
    snapshot_path: PathBuf,
    wal_sink: AsyncWalSink,
    telemetry_sink: AsyncWalSink,
}

impl CmDeliverySession {
    pub fn open_or_recover(
        state_dir: impl AsRef<Path>,
        config: CmDeliveryConfig,
    ) -> Result<Self, String> {
        let state_dir = state_dir.as_ref();
        check_not_holdout_path(state_dir).map_err(|err| err.to_string())?;
        config.validate()?;

        fs::create_dir_all(state_dir)
            .map_err(|err| format!("create state dir {}: {err}", state_dir.display()))?;

        let wal_path = state_dir.join("decisions.wal");
        let telemetry_path = state_dir.join("telemetry.jsonl");
        let snapshot_path = state_dir.join("state.snapshot.json");
        let tmp_snapshot_path = snapshot_tmp_path(&snapshot_path);
        if tmp_snapshot_path.exists() {
            let _ = fs::remove_file(&tmp_snapshot_path);
        }

        let mut cash_ticks = config.initial_usdt_ticks;
        let mut peak_equity_ticks = config.initial_usdt_ticks;
        let mut total_fees_ticks = 0i64;
        let mut bars_evaluated = 0u64;
        let mut trades_executed = 0u64;
        let mut risk_halted = false;
        let mut halt_cause: Option<String> = None;
        let mut halt_epoch = 0u64;
        let mut last_event_seq = 0u64;
        let mut positions: BTreeMap<String, CmSlotPosition> = BTreeMap::new();
        let mut last_marks: BTreeMap<String, (i64, i64)> = BTreeMap::new();

        if snapshot_path.exists() {
            let text = fs::read_to_string(&snapshot_path)
                .map_err(|err| format!("read snapshot {}: {err}", snapshot_path.display()))?;
            let snap: CmDeliverySnapshot = serde_json::from_str(&text)
                .map_err(|err| format!("corrupt snapshot {}: {err}", snapshot_path.display()))?;
            if snap.config.pairs != config.pairs
                || snap.config.initial_usdt_ticks != config.initial_usdt_ticks
            {
                return Err("snapshot config mismatch (pairs or initial_usdt_ticks)".to_owned());
            }
            cash_ticks = snap.cash_ticks;
            peak_equity_ticks = snap.peak_equity_ticks;
            total_fees_ticks = snap.total_fees_ticks;
            bars_evaluated = snap.bars_evaluated;
            trades_executed = snap.trades_executed;
            risk_halted = snap.risk_halted;
            halt_cause = snap.halt_cause;
            halt_epoch = snap.halt_epoch;
            last_event_seq = snap.last_event_seq;
            positions = snap.positions;
            last_marks = snap.last_marks;
        }

        if wal_path.exists() {
            let text = fs::read_to_string(&wal_path)
                .map_err(|err| format!("read wal {}: {err}", wal_path.display()))?;
            for (idx, line) in text.lines().enumerate() {
                if line.trim().is_empty() {
                    continue;
                }
                let event: CmWalEvent = serde_json::from_str(line)
                    .map_err(|err| format!("corrupt wal line {}: {err}", idx + 1))?;
                if event.seq() <= last_event_seq {
                    continue;
                }
                last_event_seq = event.seq();
                match event {
                    CmWalEvent::Open {
                        slot,
                        cash_ticks: new_cash,
                        total_fees_ticks: new_fees,
                        trades_executed: new_trades,
                        ..
                    } => {
                        cash_ticks = new_cash;
                        total_fees_ticks = new_fees;
                        trades_executed = new_trades;
                        last_marks.insert(
                            slot.pair.clone(),
                            (slot.spot_entry_ticks, slot.fut_entry_ticks),
                        );
                        positions.insert(slot.pair.clone(), slot);
                    }
                    CmWalEvent::Settle {
                        pair,
                        cash_ticks: new_cash,
                        total_fees_ticks: new_fees,
                        trades_executed: new_trades,
                        ..
                    }
                    | CmWalEvent::Flatten {
                        pair,
                        cash_ticks: new_cash,
                        total_fees_ticks: new_fees,
                        trades_executed: new_trades,
                        ..
                    } => {
                        positions.remove(&pair);
                        cash_ticks = new_cash;
                        total_fees_ticks = new_fees;
                        trades_executed = new_trades;
                    }
                    CmWalEvent::Halt {
                        cause,
                        halt_epoch: new_epoch,
                        ..
                    } => {
                        risk_halted = true;
                        halt_cause = Some(cause);
                        halt_epoch = new_epoch;
                    }
                }
            }
        }

        let wal_sink = AsyncWalSink::open(&wal_path, AsyncWalConfig::durable_wal())
            .map_err(|err| format!("open wal sink: {err}"))?;
        let telemetry_sink = AsyncWalSink::open(&telemetry_path, cm_telemetry_wal_config())
            .map_err(|err| format!("open telemetry sink: {err}"))?;

        let session = Self {
            config,
            cash_ticks,
            peak_equity_ticks,
            total_fees_ticks,
            bars_evaluated,
            trades_executed,
            risk_halted,
            halt_cause,
            halt_epoch,
            last_event_seq,
            positions,
            last_marks,
            wal_path,
            telemetry_path,
            snapshot_path,
            wal_sink,
            telemetry_sink,
        };
        if !session.snapshot_path.exists() {
            session.save_snapshot()?;
        }
        Ok(session)
    }

    pub fn config(&self) -> &CmDeliveryConfig {
        &self.config
    }

    pub fn cash_ticks(&self) -> i64 {
        self.cash_ticks
    }

    pub fn peak_equity_ticks(&self) -> i64 {
        self.peak_equity_ticks
    }

    pub fn total_fees_ticks(&self) -> i64 {
        self.total_fees_ticks
    }

    pub fn bars_evaluated(&self) -> u64 {
        self.bars_evaluated
    }

    pub fn trades_executed(&self) -> u64 {
        self.trades_executed
    }

    pub fn risk_halted(&self) -> bool {
        self.risk_halted
    }

    pub fn halt_cause(&self) -> Option<&str> {
        self.halt_cause.as_deref()
    }

    pub fn halt_epoch(&self) -> u64 {
        self.halt_epoch
    }

    pub fn positions(&self) -> &BTreeMap<String, CmSlotPosition> {
        &self.positions
    }

    pub fn wal_path(&self) -> &Path {
        &self.wal_path
    }

    pub fn telemetry_path(&self) -> &Path {
        &self.telemetry_path
    }

    pub fn snapshot_path(&self) -> &Path {
        &self.snapshot_path
    }

    pub fn export_snapshot(&self) -> CmDeliverySnapshot {
        CmDeliverySnapshot {
            config: self.config.clone(),
            cash_ticks: self.cash_ticks,
            peak_equity_ticks: self.peak_equity_ticks,
            total_fees_ticks: self.total_fees_ticks,
            bars_evaluated: self.bars_evaluated,
            trades_executed: self.trades_executed,
            risk_halted: self.risk_halted,
            halt_cause: self.halt_cause.clone(),
            halt_epoch: self.halt_epoch,
            last_event_seq: self.last_event_seq,
            positions: self.positions.clone(),
            last_marks: self.last_marks.clone(),
        }
    }

    pub fn save_snapshot(&self) -> Result<(), String> {
        write_atomic_snapshot(&self.snapshot_path, &self.export_snapshot())
    }

    pub fn current_equity_ticks(
        &self,
        dapi_quotes: &BTreeMap<String, DeliveryBookQuote>,
        spot_quotes: &BTreeMap<String, SpotBookQuote>,
    ) -> Result<i64, String> {
        let mut total = i128::from(self.cash_ticks);
        for (pair, pos) in &self.positions {
            let (spot_mid, fut_mid) =
                self.resolve_mark_pair(pair, pos, dapi_quotes, spot_quotes)?;
            let mtm =
                compute_slot_mtm_ticks(pos.coin_qty_ticks, spot_mid, pos.fut_entry_ticks, fut_mid)?;
            total = total
                .checked_add(i128::from(mtm))
                .ok_or_else(|| "equity sum overflow".to_owned())?;
        }
        i64::try_from(total).map_err(|_| "equity i64 overflow".to_owned())
    }

    pub fn latch_risk_halt(&mut self, ts_ms: i64, cause: &str) -> Result<u64, String> {
        if self.risk_halted {
            return Ok(self.halt_epoch);
        }
        self.risk_halted = true;
        self.halt_cause = Some(cause.to_owned());
        self.halt_epoch = self.halt_epoch.saturating_add(1);
        self.last_event_seq = self.last_event_seq.saturating_add(1);
        let event = CmWalEvent::Halt {
            seq: self.last_event_seq,
            ts_ms,
            cause: cause.to_owned(),
            halt_epoch: self.halt_epoch,
        };
        self.save_snapshot()?;
        self.write_wal_event(&event)?;
        self.wal_sink
            .flush()
            .map_err(|err| format!("flush wal: {err}"))?;
        Ok(self.halt_epoch)
    }

    pub fn step(
        &mut self,
        now_ms: i64,
        contracts: &[DeliveryContract],
        dapi_quotes: &BTreeMap<String, DeliveryBookQuote>,
        spot_quotes: &BTreeMap<String, SpotBookQuote>,
    ) -> Result<CmStepOutcome, String> {
        if now_ms <= 0 {
            return Err("now_ms must be positive".to_owned());
        }

        let mut events: Vec<CmWalEvent> = Vec::new();
        let roll_horizon_ms = i64::from(self.config.roll_dte_days).saturating_mul(DAY_MS);
        let min_dte_ms = i64::from(self.config.min_dte_days).saturating_mul(DAY_MS);
        let pairs = self.config.pairs.clone();

        for pair in &pairs {
            let Some(pos_ref) = self.positions.get(pair) else {
                continue;
            };
            if now_ms.saturating_add(roll_horizon_ms) < pos_ref.delivery_date_ms {
                continue;
            }
            let payoff_ticks = if now_ms >= pos_ref.delivery_date_ms {
                let payoff_128 = i128::from(pos_ref.coin_qty_ticks)
                    .checked_mul(i128::from(pos_ref.fut_entry_ticks))
                    .ok_or_else(|| "settle payoff overflow".to_owned())?
                    / SCALE_I128;
                i64::try_from(payoff_128).map_err(|_| "settle payoff overflow".to_owned())?
            } else {
                let (spot_exit, fut_exit) =
                    self.resolve_unwind_pair(pair, pos_ref, dapi_quotes, spot_quotes)?;
                compute_slot_mtm_ticks(
                    pos_ref.coin_qty_ticks,
                    spot_exit,
                    pos_ref.fut_entry_ticks,
                    fut_exit,
                )?
            };
            let exit_cost_128 = (i128::from(payoff_ticks)
                * i128::from(self.config.exit_cost_tenths_bps))
                / TENTHS_BPS_DENOM;
            let exit_cost_ticks =
                i64::try_from(exit_cost_128).map_err(|_| "settle exit cost overflow".to_owned())?;
            let net_payoff = payoff_ticks
                .checked_sub(exit_cost_ticks)
                .ok_or_else(|| "settle net payoff overflow".to_owned())?;
            let next_cash = self
                .cash_ticks
                .checked_add(net_payoff)
                .ok_or_else(|| "cash_ticks overflow on settle".to_owned())?;
            let next_fees = self
                .total_fees_ticks
                .checked_add(exit_cost_ticks)
                .ok_or_else(|| "total_fees_ticks overflow on settle".to_owned())?;

            if let Some(pos) = self.positions.remove(pair) {
                self.cash_ticks = next_cash;
                self.total_fees_ticks = next_fees;
                self.trades_executed = self.trades_executed.saturating_add(1);
                self.last_marks.remove(pair);

                self.last_event_seq = self.last_event_seq.saturating_add(1);
                events.push(CmWalEvent::Settle {
                    seq: self.last_event_seq,
                    ts_ms: now_ms,
                    pair: pair.clone(),
                    contract_symbol: pos.contract_symbol,
                    payoff_ticks,
                    exit_cost_ticks,
                    cash_ticks: self.cash_ticks,
                    total_fees_ticks: self.total_fees_ticks,
                    trades_executed: self.trades_executed,
                });
            }
        }

        // Refresh last marks for remaining open positions.
        for pair in &pairs {
            if let Some(pos) = self.positions.get(pair) {
                let spot_sym = spot_symbol_for_pair(pair)?;
                if let (Some(sq), Some(fq)) = (
                    spot_quotes.get(&spot_sym),
                    dapi_quotes.get(&pos.contract_symbol),
                ) {
                    self.last_marks
                        .insert(pair.clone(), (sq.mid_ticks(), fq.mid_ticks()));
                }
            }
        }

        // Phase 2: Compute MTM equity, update peak, and enforce max_drawdown_bps.
        let mut equity_ticks = self.current_equity_ticks(dapi_quotes, spot_quotes)?;
        self.peak_equity_ticks = self.peak_equity_ticks.max(equity_ticks);

        if !self.risk_halted && self.peak_equity_ticks > 0 && equity_ticks < self.peak_equity_ticks
        {
            let dd_bps = ((i128::from(self.peak_equity_ticks) - i128::from(equity_ticks))
                * BPS_DENOM)
                / i128::from(self.peak_equity_ticks);
            if dd_bps >= i128::from(self.config.max_drawdown_bps) {
                self.risk_halted = true;
                self.halt_cause = Some("MaxDrawdown".to_owned());
                self.halt_epoch = self.halt_epoch.saturating_add(1);
                self.last_event_seq = self.last_event_seq.saturating_add(1);
                events.push(CmWalEvent::Halt {
                    seq: self.last_event_seq,
                    ts_ms: now_ms,
                    cause: "MaxDrawdown".to_owned(),
                    halt_epoch: self.halt_epoch,
                });

                for pair in &pairs {
                    if let Some(pos) = self.positions.remove(pair) {
                        let (spot_exit, fut_exit) =
                            self.resolve_unwind_pair(pair, &pos, dapi_quotes, spot_quotes)?;
                        let payoff_ticks = compute_slot_mtm_ticks(
                            pos.coin_qty_ticks,
                            spot_exit,
                            pos.fut_entry_ticks,
                            fut_exit,
                        )?;
                        let exit_cost_128 = (i128::from(payoff_ticks)
                            * i128::from(self.config.exit_cost_tenths_bps))
                            / TENTHS_BPS_DENOM;
                        let exit_cost_ticks = i64::try_from(exit_cost_128)
                            .map_err(|_| "flatten exit cost overflow".to_owned())?;
                        let net_payoff = payoff_ticks
                            .checked_sub(exit_cost_ticks)
                            .ok_or_else(|| "flatten net payoff overflow".to_owned())?;

                        self.cash_ticks = self
                            .cash_ticks
                            .checked_add(net_payoff)
                            .ok_or_else(|| "cash_ticks overflow on flatten".to_owned())?;
                        self.total_fees_ticks = self
                            .total_fees_ticks
                            .checked_add(exit_cost_ticks)
                            .ok_or_else(|| "total_fees_ticks overflow on flatten".to_owned())?;
                        self.trades_executed = self.trades_executed.saturating_add(1);
                        self.last_marks.remove(pair);

                        self.last_event_seq = self.last_event_seq.saturating_add(1);
                        events.push(CmWalEvent::Flatten {
                            seq: self.last_event_seq,
                            ts_ms: now_ms,
                            pair: pair.clone(),
                            contract_symbol: pos.contract_symbol,
                            payoff_ticks,
                            exit_cost_ticks,
                            cash_ticks: self.cash_ticks,
                            total_fees_ticks: self.total_fees_ticks,
                            trades_executed: self.trades_executed,
                        });
                    }
                }
                equity_ticks = self.cash_ticks;
            }
        }

        // Phase 3: Evaluate flat pairs for entry and gather per-pair diagnostics.
        let n_pairs = i64::try_from(pairs.len()).map_err(|_| "pairs count overflow".to_owned())?;
        let target_slot_ticks = if equity_ticks > 0 {
            equity_ticks / n_pairs
        } else {
            0
        };

        let mut pair_evals: BTreeMap<String, CmPairEvaluation> = BTreeMap::new();

        for pair in &pairs {
            let spot_sym = spot_symbol_for_pair(pair)?;
            let spot_q = spot_quotes.get(&spot_sym).copied();

            if let Some(pos) = self.positions.get(pair) {
                let dte_ms = pos.delivery_date_ms.saturating_sub(now_ms);
                let dte_days = Some(dte_ms / DAY_MS);
                let fut_q = dapi_quotes.get(&pos.contract_symbol).copied();
                let (basis_bps, ann_bps) = match (spot_q, fut_q) {
                    (Some(sq), Some(fq)) if dte_ms > 0 => {
                        let b = compute_basis_bps(fq.bid_ticks, sq.ask_ticks)?;
                        let a = compute_annualized_contango_bps_direct(
                            fq.bid_ticks,
                            sq.ask_ticks,
                            dte_ms,
                        )?;
                        (Some(b), Some(a))
                    }
                    _ => (None, None),
                };
                let (spot_mid, fut_mid) =
                    self.resolve_mark_pair(pair, pos, dapi_quotes, spot_quotes)?;
                let mtm_usd_ticks = compute_slot_mtm_ticks(
                    pos.coin_qty_ticks,
                    spot_mid,
                    pos.fut_entry_ticks,
                    fut_mid,
                )?;
                pair_evals.insert(
                    pair.clone(),
                    CmPairEvaluation {
                        pair: pair.clone(),
                        contract: Some(pos.contract_symbol.clone()),
                        dte_days,
                        basis_bps,
                        annualized_contango_bps: ann_bps,
                        block_reason: None,
                        coin_qty_ticks: pos.coin_qty_ticks,
                        mtm_usd_ticks,
                    },
                );
                continue;
            }

            let selected = select_best_contract(
                pair,
                now_ms,
                min_dte_ms,
                roll_horizon_ms,
                contracts,
                dapi_quotes,
                spot_q,
            )?;

            match selected {
                ContractSelection::MissingSpotQuote => {
                    pair_evals.insert(
                        pair.clone(),
                        CmPairEvaluation {
                            pair: pair.clone(),
                            contract: None,
                            dte_days: None,
                            basis_bps: None,
                            annualized_contango_bps: None,
                            block_reason: Some("MissingSpotQuote".to_owned()),
                            coin_qty_ticks: 0,
                            mtm_usd_ticks: 0,
                        },
                    );
                }
                ContractSelection::NoEligibleContract { had_unquoted } => {
                    let reason = if had_unquoted {
                        "MissingDeliveryQuote"
                    } else {
                        "NoEligibleContract"
                    };
                    pair_evals.insert(
                        pair.clone(),
                        CmPairEvaluation {
                            pair: pair.clone(),
                            contract: None,
                            dte_days: None,
                            basis_bps: None,
                            annualized_contango_bps: None,
                            block_reason: Some(reason.to_owned()),
                            coin_qty_ticks: 0,
                            mtm_usd_ticks: 0,
                        },
                    );
                }
                ContractSelection::Candidate {
                    contract,
                    fut_quote,
                    spot_quote,
                    dte_ms,
                    basis_bps,
                    annualized_contango_bps,
                } => {
                    let dte_days = dte_ms / DAY_MS;
                    if self.risk_halted {
                        pair_evals.insert(
                            pair.clone(),
                            CmPairEvaluation {
                                pair: pair.clone(),
                                contract: Some(contract.symbol),
                                dte_days: Some(dte_days),
                                basis_bps: Some(basis_bps),
                                annualized_contango_bps: Some(annualized_contango_bps),
                                block_reason: Some("RiskHalted".to_owned()),
                                coin_qty_ticks: 0,
                                mtm_usd_ticks: 0,
                            },
                        );
                        continue;
                    }
                    if annualized_contango_bps < self.config.min_annual_contango_bps {
                        pair_evals.insert(
                            pair.clone(),
                            CmPairEvaluation {
                                pair: pair.clone(),
                                contract: Some(contract.symbol),
                                dte_days: Some(dte_days),
                                basis_bps: Some(basis_bps),
                                annualized_contango_bps: Some(annualized_contango_bps),
                                block_reason: Some("ContangoBelowGate".to_owned()),
                                coin_qty_ticks: 0,
                                mtm_usd_ticks: 0,
                            },
                        );
                        continue;
                    }

                    let max_alloc_128 = (i128::from(self.cash_ticks.max(0)) * TENTHS_BPS_DENOM)
                        / (TENTHS_BPS_DENOM + i128::from(self.config.entry_cost_tenths_bps));
                    let max_alloc = i64::try_from(max_alloc_128).unwrap_or(0);
                    let alloc_ticks = target_slot_ticks.min(self.cash_ticks).min(max_alloc);

                    if alloc_ticks <= 0 {
                        pair_evals.insert(
                            pair.clone(),
                            CmPairEvaluation {
                                pair: pair.clone(),
                                contract: Some(contract.symbol),
                                dte_days: Some(dte_days),
                                basis_bps: Some(basis_bps),
                                annualized_contango_bps: Some(annualized_contango_bps),
                                block_reason: Some("InsufficientCash".to_owned()),
                                coin_qty_ticks: 0,
                                mtm_usd_ticks: 0,
                            },
                        );
                        continue;
                    }

                    let coin_qty_128 =
                        (i128::from(alloc_ticks) * SCALE_I128) / i128::from(spot_quote.ask_ticks);
                    let coin_qty_ticks = i64::try_from(coin_qty_128)
                        .map_err(|_| "coin_qty_ticks overflow".to_owned())?;
                    if coin_qty_ticks <= 0 {
                        pair_evals.insert(
                            pair.clone(),
                            CmPairEvaluation {
                                pair: pair.clone(),
                                contract: Some(contract.symbol),
                                dte_days: Some(dte_days),
                                basis_bps: Some(basis_bps),
                                annualized_contango_bps: Some(annualized_contango_bps),
                                block_reason: Some("ZeroCoinQty".to_owned()),
                                coin_qty_ticks: 0,
                                mtm_usd_ticks: 0,
                            },
                        );
                        continue;
                    }

                    let entry_cost_128 = (i128::from(alloc_ticks)
                        * i128::from(self.config.entry_cost_tenths_bps))
                        / TENTHS_BPS_DENOM;
                    let entry_cost_ticks = i64::try_from(entry_cost_128)
                        .map_err(|_| "entry_cost_ticks overflow".to_owned())?;

                    self.cash_ticks = self
                        .cash_ticks
                        .checked_sub(alloc_ticks)
                        .and_then(|v| v.checked_sub(entry_cost_ticks))
                        .ok_or_else(|| "cash_ticks underflow on open".to_owned())?;
                    self.total_fees_ticks = self
                        .total_fees_ticks
                        .checked_add(entry_cost_ticks)
                        .ok_or_else(|| "total_fees_ticks overflow on open".to_owned())?;
                    self.trades_executed = self.trades_executed.saturating_add(1);

                    let pos = CmSlotPosition {
                        contract_symbol: contract.symbol.clone(),
                        pair: pair.clone(),
                        delivery_date_ms: contract.delivery_date_ms,
                        coin_qty_ticks,
                        spot_entry_ticks: spot_quote.ask_ticks,
                        fut_entry_ticks: fut_quote.bid_ticks,
                        entry_ms: now_ms,
                    };
                    let spot_mid = spot_quote.mid_ticks();
                    let fut_mid = fut_quote.mid_ticks();
                    let mtm_usd_ticks = compute_slot_mtm_ticks(
                        pos.coin_qty_ticks,
                        spot_mid,
                        pos.fut_entry_ticks,
                        fut_mid,
                    )?;
                    self.last_marks.insert(pair.clone(), (spot_mid, fut_mid));
                    self.positions.insert(pair.clone(), pos.clone());

                    self.last_event_seq = self.last_event_seq.saturating_add(1);
                    events.push(CmWalEvent::Open {
                        seq: self.last_event_seq,
                        ts_ms: now_ms,
                        slot: pos,
                        alloc_ticks,
                        entry_cost_ticks,
                        cash_ticks: self.cash_ticks,
                        total_fees_ticks: self.total_fees_ticks,
                        trades_executed: self.trades_executed,
                    });

                    pair_evals.insert(
                        pair.clone(),
                        CmPairEvaluation {
                            pair: pair.clone(),
                            contract: Some(contract.symbol),
                            dte_days: Some(dte_days),
                            basis_bps: Some(basis_bps),
                            annualized_contango_bps: Some(annualized_contango_bps),
                            block_reason: None,
                            coin_qty_ticks,
                            mtm_usd_ticks,
                        },
                    );
                }
            }
        }

        self.bars_evaluated = self.bars_evaluated.saturating_add(1);
        let final_equity = self.current_equity_ticks(dapi_quotes, spot_quotes)?;

        // Persist atomic snapshot BEFORE flushing WAL events so crash recovery is idempotent.
        // Idle ticks write ZERO lines to decisions.wal.
        let events_emitted = events.len();
        if !events.is_empty() {
            self.save_snapshot()?;
            for event in &events {
                self.write_wal_event(event)?;
            }
            self.wal_sink
                .flush()
                .map_err(|err| format!("flush wal: {err}"))?;
        }

        let tele = CmTelemetryRecord {
            ts_ms: now_ms,
            equity_ticks: final_equity,
            cash_ticks: self.cash_ticks,
            peak_equity_ticks: self.peak_equity_ticks,
            trades_executed: self.trades_executed,
            open_slots: self.positions.len(),
            risk_halted: self.risk_halted,
        };
        let tele_line =
            serde_json::to_string(&tele).map_err(|err| format!("serialize telemetry: {err}"))?;
        let _ = self
            .telemetry_sink
            .try_write_line(&tele_line)
            .map_err(|err| format!("write telemetry: {err}"))?;
        if self.bars_evaluated == 1
            || self
                .bars_evaluated
                .is_multiple_of(TELEMETRY_FLUSH_INTERVAL_BARS)
            || !events.is_empty()
        {
            self.telemetry_sink
                .flush()
                .map_err(|err| format!("flush telemetry: {err}"))?;
        }

        Ok(CmStepOutcome {
            now_ms,
            equity_ticks: final_equity,
            cash_ticks: self.cash_ticks,
            peak_equity_ticks: self.peak_equity_ticks,
            total_fees_ticks: self.total_fees_ticks,
            bars_evaluated: self.bars_evaluated,
            trades_executed: self.trades_executed,
            risk_halted: self.risk_halted,
            halt_cause: self.halt_cause.clone(),
            halt_epoch: self.halt_epoch,
            pairs: pair_evals,
            events_emitted,
        })
    }

    pub fn flush(&self) -> Result<(), String> {
        self.save_snapshot()?;
        self.wal_sink
            .flush()
            .map_err(|err| format!("flush wal: {err}"))?;
        self.telemetry_sink
            .flush()
            .map_err(|err| format!("flush telemetry: {err}"))?;
        Ok(())
    }

    pub fn shutdown(self) -> Result<(AsyncWalStats, AsyncWalStats), String> {
        self.save_snapshot()?;
        let wal_stats = self
            .wal_sink
            .shutdown()
            .map_err(|err| format!("shutdown wal: {err}"))?;
        let tele_stats = self
            .telemetry_sink
            .shutdown()
            .map_err(|err| format!("shutdown telemetry: {err}"))?;
        Ok((wal_stats, tele_stats))
    }

    fn resolve_mark_pair(
        &self,
        pair: &str,
        pos: &CmSlotPosition,
        dapi_quotes: &BTreeMap<String, DeliveryBookQuote>,
        spot_quotes: &BTreeMap<String, SpotBookQuote>,
    ) -> Result<(i64, i64), String> {
        let spot_sym = spot_symbol_for_pair(pair)?;
        if let (Some(sq), Some(fq)) = (
            spot_quotes.get(&spot_sym),
            dapi_quotes.get(&pos.contract_symbol),
        ) {
            return Ok((sq.mid_ticks(), fq.mid_ticks()));
        }
        if let Some(&cached) = self.last_marks.get(pair) {
            return Ok(cached);
        }
        Ok((pos.spot_entry_ticks, pos.fut_entry_ticks))
    }

    fn resolve_unwind_pair(
        &self,
        pair: &str,
        pos: &CmSlotPosition,
        dapi_quotes: &BTreeMap<String, DeliveryBookQuote>,
        spot_quotes: &BTreeMap<String, SpotBookQuote>,
    ) -> Result<(i64, i64), String> {
        let spot_sym = spot_symbol_for_pair(pair)?;
        if let (Some(sq), Some(fq)) = (
            spot_quotes.get(&spot_sym),
            dapi_quotes.get(&pos.contract_symbol),
        ) {
            return Ok((sq.bid_ticks, fq.ask_ticks));
        }
        if let Some(&cached) = self.last_marks.get(pair) {
            return Ok(cached);
        }
        Ok((pos.spot_entry_ticks, pos.fut_entry_ticks))
    }

    fn write_wal_event(&self, event: &CmWalEvent) -> Result<(), String> {
        let line =
            serde_json::to_string(event).map_err(|err| format!("serialize wal event: {err}"))?;
        self.wal_sink
            .write_line(&line)
            .map_err(|err| format!("write wal event: {err}"))
    }
}

enum ContractSelection {
    MissingSpotQuote,
    NoEligibleContract {
        had_unquoted: bool,
    },
    Candidate {
        contract: DeliveryContract,
        fut_quote: DeliveryBookQuote,
        spot_quote: SpotBookQuote,
        dte_ms: i64,
        basis_bps: i64,
        annualized_contango_bps: i64,
    },
}

fn select_best_contract(
    pair: &str,
    now_ms: i64,
    min_dte_ms: i64,
    roll_horizon_ms: i64,
    contracts: &[DeliveryContract],
    dapi_quotes: &BTreeMap<String, DeliveryBookQuote>,
    spot_quote: Option<SpotBookQuote>,
) -> Result<ContractSelection, String> {
    let Some(spot_q) = spot_quote else {
        return Ok(ContractSelection::MissingSpotQuote);
    };

    let mut best: Option<(i64, i64, i64, DeliveryContract, DeliveryBookQuote)> = None;
    let mut had_unquoted = false;

    for contract in contracts {
        if contract.pair != pair {
            continue;
        }
        if contract.contract_type != "CURRENT_QUARTER" && contract.contract_type != "NEXT_QUARTER" {
            continue;
        }
        let dte_ms = contract.delivery_date_ms.saturating_sub(now_ms);
        if dte_ms <= 0 || dte_ms < min_dte_ms || dte_ms <= roll_horizon_ms {
            continue;
        }
        let Some(&fut_q) = dapi_quotes.get(&contract.symbol) else {
            had_unquoted = true;
            continue;
        };
        let basis_bps = compute_basis_bps(fut_q.bid_ticks, spot_q.ask_ticks)?;
        let ann_bps =
            compute_annualized_contango_bps_direct(fut_q.bid_ticks, spot_q.ask_ticks, dte_ms)?;

        let replace = match &best {
            None => true,
            Some((best_ann, _, best_dte, best_c, _)) => {
                (ann_bps > *best_ann)
                    || (ann_bps == *best_ann
                        && (dte_ms < *best_dte
                            || (dte_ms == *best_dte && contract.symbol < best_c.symbol)))
            }
        };
        if replace {
            best = Some((ann_bps, basis_bps, dte_ms, contract.clone(), fut_q));
        }
    }

    match best {
        Some((annualized_contango_bps, basis_bps, dte_ms, contract, fut_quote)) => {
            Ok(ContractSelection::Candidate {
                contract,
                fut_quote,
                spot_quote: spot_q,
                dte_ms,
                basis_bps,
                annualized_contango_bps,
            })
        }
        None => Ok(ContractSelection::NoEligibleContract { had_unquoted }),
    }
}

fn snapshot_tmp_path(snapshot_path: &Path) -> PathBuf {
    let mut os = snapshot_path.as_os_str().to_os_string();
    os.push(".tmp");
    PathBuf::from(os)
}

fn write_atomic_snapshot(
    snapshot_path: &Path,
    snapshot: &CmDeliverySnapshot,
) -> Result<(), String> {
    let payload = serde_json::to_vec(snapshot)
        .map_err(|err| format!("serialize snapshot {}: {err}", snapshot_path.display()))?;
    let tmp_path = snapshot_tmp_path(snapshot_path);
    {
        let mut file = File::create(&tmp_path)
            .map_err(|err| format!("create tmp snapshot {}: {err}", tmp_path.display()))?;
        file.write_all(&payload)
            .map_err(|err| format!("write tmp snapshot {}: {err}", tmp_path.display()))?;
        file.sync_all()
            .map_err(|err| format!("sync tmp snapshot {}: {err}", tmp_path.display()))?;
    }
    fs::rename(&tmp_path, snapshot_path).map_err(|err| {
        format!(
            "rename snapshot {} -> {}: {err}",
            tmp_path.display(),
            snapshot_path.display()
        )
    })?;
    if let Some(parent) = snapshot_path.parent() {
        if let Ok(dir) = File::open(parent) {
            let _ = dir.sync_all();
        }
    }
    Ok(())
}
