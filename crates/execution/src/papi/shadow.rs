//! Shadow Live runner, heartbeat watchdog, and operational alert formatter.
//!
//! [`PmShadowRunner`] wraps [`PmCarryEngine`] to process parsed public market
//! events and periodic `/papi/v1` reconciliation snapshots without exposing any
//! live order submission route. On reconciliation mismatch or heartbeat
//! staleness it halts the engine, bumps `HaltEpoch`, and emits signed
//! `DELETE /papi/v1/um/allOpenOrders` plus `DELETE /papi/v1/margin/allOpenOrders`
//! requests alongside structured Telegram/Slack alert payloads.

use std::collections::{BTreeMap, BTreeSet};
use std::fmt;

use parangsae_core::{Price, Ratio, Symbol};
use parangsae_risk::pm_gate::{PmHaltCause, PmRiskMode};
use parangsae_risk::HaltEpoch;
use serde::Serialize;

use super::codec::{
    sign_cancel_all_margin_open_orders, sign_cancel_all_um_open_orders, PapiAccountSnapshot,
    PapiAssetBalance, PapiCodecError, PapiCredentials, PapiSignedRequest, PapiUmPosition,
};
use super::reconcile::{
    reconcile_account, DriftReason, PapiReconcileError, ReconcileTolerance, ReconciliationReport,
    ReconciliationVerdict,
};
use crate::pm_carry::{PmCarryEngine, PmExecError};
use crate::Mono;

const BPS: i128 = 10_000;
const MAX_RECV_WINDOW_MS: u32 = 60_000;

/// Default heartbeat staleness window: 15 seconds in microseconds.
pub const DEFAULT_HEARTBEAT_TIMEOUT_US: u64 = 15_000_000;

/// Default Binance `recvWindow` in milliseconds for signed cancel-all requests.
pub const DEFAULT_RECV_WINDOW_MS: u32 = 5_000;

/// Caller-injected monotonic and UTC wall-clock timestamps.
///
/// Separating monotonic elapsed time (`mono`) from UTC signing time (`utc_ms`)
/// prevents confusing monotonic test ticks with Binance API epoch timestamps.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct ShadowClock {
    pub mono: Mono,
    pub utc_ms: u64,
}

impl ShadowClock {
    pub const fn new(mono: Mono, utc_ms: u64) -> Self {
        Self { mono, utc_ms }
    }
}

/// Configuration for [`PmShadowRunner`].
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ShadowConfig {
    /// Maximum tolerated gap since the last heartbeat, in microseconds.
    pub heartbeat_timeout_us: u64,
    pub reconcile_tolerance: ReconcileTolerance,
    /// Ordered active symbols covered by cancel-all emergency requests.
    pub symbols: Vec<Symbol>,
    /// `recvWindow` used when signing emergency cancel-all requests.
    pub recv_window_ms: u32,
}

impl ShadowConfig {
    /// Builds a configuration with the 15-second heartbeat timeout and 5-second `recvWindow`.
    pub fn new(reconcile_tolerance: ReconcileTolerance, symbols: Vec<Symbol>) -> Self {
        Self {
            heartbeat_timeout_us: DEFAULT_HEARTBEAT_TIMEOUT_US,
            reconcile_tolerance,
            symbols,
            recv_window_ms: DEFAULT_RECV_WINDOW_MS,
        }
    }
}

/// Parsed public market feed inputs processed in Shadow Live mode.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum ShadowMarketEvent {
    BookTicker {
        symbol: Symbol,
        spot_bid: Price,
        spot_ask: Price,
        perp_bid: Price,
        perp_ask: Price,
        now: Mono,
    },
    MarkPrice {
        symbol: Symbol,
        spot_mark: Price,
        perp_mark: Price,
        now: Mono,
    },
    Funding {
        symbol: Symbol,
        rate: Ratio,
        now: Mono,
    },
}

/// Fixed-point shadow quote snapshot observed from `BookTicker` events.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct ShadowSymbolQuote {
    pub spot_bid: Price,
    pub spot_ask: Price,
    pub perp_bid: Price,
    pub perp_ask: Price,
    pub spot_spread_bps: i64,
    pub perp_spread_bps: i64,
    /// Entry carry basis `(perp_bid - spot_ask) / spot_ask` in bps.
    pub entry_basis_bps: i64,
    pub updated_at: Mono,
}

/// Severity level for structured operational alerts.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum AlertSeverity {
    Info,
    Warning,
    Critical,
}

impl AlertSeverity {
    pub const fn as_tag(self) -> &'static str {
        match self {
            Self::Info => "INFO",
            Self::Warning => "WARN",
            Self::Critical => "CRITICAL",
        }
    }
}

/// Structured operational alert payload.
///
/// By construction this type stores no API key, secret, or signed query, so
/// Telegram and Slack outputs cannot leak signing credentials.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct OpsAlert {
    pub severity: AlertSeverity,
    pub code: &'static str,
    pub title: String,
    pub detail: String,
    pub halt_epoch: u64,
    pub timestamp_ms: u64,
    pub symbols: Vec<Symbol>,
}

#[derive(Serialize)]
struct TelegramPayload<'a> {
    chat_id: &'a str,
    text: String,
    disable_notification: bool,
}

#[derive(Serialize)]
struct SlackTextObject<'a> {
    #[serde(rename = "type")]
    kind: &'a str,
    text: String,
}

#[derive(Serialize)]
struct SlackBlock<'a> {
    #[serde(rename = "type")]
    kind: &'a str,
    text: SlackTextObject<'a>,
}

#[derive(Serialize)]
struct SlackPayload<'a> {
    text: String,
    blocks: [SlackBlock<'a>; 2],
}

impl OpsAlert {
    /// Formats a valid Telegram Bot `sendMessage` JSON body.
    pub fn to_telegram_json(&self, chat_id: &str) -> Result<String, ShadowRunnerError> {
        if chat_id.is_empty() || chat_id.trim() != chat_id {
            return Err(ShadowRunnerError::InvalidAlertTarget);
        }
        let symbol_list = format_symbols(&self.symbols);
        let text = format!(
            "[{}] {} ({})\n{}\nhalt_epoch={} symbols={} ts_ms={}",
            self.severity.as_tag(),
            self.title,
            self.code,
            self.detail,
            self.halt_epoch,
            symbol_list,
            self.timestamp_ms,
        );
        let payload = TelegramPayload {
            chat_id,
            text,
            disable_notification: self.severity == AlertSeverity::Info,
        };
        serde_json::to_string(&payload).map_err(|_| ShadowRunnerError::AlertSerialization)
    }

    /// Formats a valid Slack Incoming Webhook JSON body.
    pub fn to_slack_json(&self) -> Result<String, ShadowRunnerError> {
        let symbol_list = format_symbols(&self.symbols);
        let headline = format!("[{}] {}", self.severity.as_tag(), self.title);
        let fallback = format!("{headline}: {}", self.detail);
        let body = format!(
            "*Code:* `{}`\n*Halt Epoch:* `{}`\n*Symbols:* `{}`\n*Timestamp (ms):* `{}`\n*Detail:* {}",
            self.code, self.halt_epoch, symbol_list, self.timestamp_ms, self.detail
        );
        let payload = SlackPayload {
            text: fallback,
            blocks: [
                SlackBlock {
                    kind: "header",
                    text: SlackTextObject {
                        kind: "plain_text",
                        text: headline,
                    },
                },
                SlackBlock {
                    kind: "section",
                    text: SlackTextObject {
                        kind: "mrkdwn",
                        text: body,
                    },
                },
            ],
        };
        serde_json::to_string(&payload).map_err(|_| ShadowRunnerError::AlertSerialization)
    }
}

/// Output of processing one public [`ShadowMarketEvent`].
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ShadowMarketOutcome {
    pub risk_mode: PmRiskMode,
    pub halt_epoch: HaltEpoch,
    pub alert: Option<OpsAlert>,
}

/// Output of one periodic `/papi/v1` account reconciliation cycle.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ShadowReconcileOutcome {
    pub report: ReconciliationReport,
    pub risk_mode: PmRiskMode,
    pub halt_epoch: HaltEpoch,
    pub cancel_requests: Vec<PapiSignedRequest>,
    pub alert: Option<OpsAlert>,
}

/// Output of one heartbeat watchdog tick.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ShadowTickOutcome {
    pub watchdog_triggered: bool,
    pub elapsed_since_heartbeat_us: u64,
    pub risk_mode: PmRiskMode,
    pub halt_epoch: HaltEpoch,
    pub cancel_requests: Vec<PapiSignedRequest>,
    pub alert: Option<OpsAlert>,
}

/// Pure Shadow Live orchestrator wrapping [`PmCarryEngine`] with reconciliation
/// mismatch halting, 15-second heartbeat watchdog, and emergency cancel-all
/// request signing.
#[derive(Debug)]
pub struct PmShadowRunner {
    engine: PmCarryEngine,
    config: ShadowConfig,
    last_heartbeat: Mono,
    /// Latches `PmHaltCause::ReconciliationMismatch` when triggered by
    /// reconciliation while delegating the engine halt/epoch bump to
    /// `PmCarryEngine::on_watchdog_timeout`. Cleared only on `operator_reset`.
    reconciliation_halt_cause: Option<PmHaltCause>,
    quotes: BTreeMap<Symbol, ShadowSymbolQuote>,
    events_processed: u64,
    reconciliations_clean: u64,
    reconciliations_mismatched: u64,
}

impl PmShadowRunner {
    pub fn new(engine: PmCarryEngine, config: ShadowConfig) -> Result<Self, ShadowRunnerError> {
        config
            .reconcile_tolerance
            .validate()
            .map_err(ShadowRunnerError::Reconcile)?;
        if config.heartbeat_timeout_us == 0
            || !(1..=MAX_RECV_WINDOW_MS).contains(&config.recv_window_ms)
            || config.symbols.is_empty()
        {
            return Err(ShadowRunnerError::InvalidConfig);
        }
        let mut seen = BTreeSet::new();
        for symbol in &config.symbols {
            if !seen.insert(symbol) || engine.phase(symbol).is_none() {
                return Err(ShadowRunnerError::InvalidConfig);
            }
        }
        let last_heartbeat = engine.now();
        Ok(Self {
            engine,
            config,
            last_heartbeat,
            reconciliation_halt_cause: None,
            quotes: BTreeMap::new(),
            events_processed: 0,
            reconciliations_clean: 0,
            reconciliations_mismatched: 0,
        })
    }

    pub const fn engine(&self) -> &PmCarryEngine {
        &self.engine
    }

    pub const fn config(&self) -> &ShadowConfig {
        &self.config
    }

    pub const fn last_heartbeat(&self) -> Mono {
        self.last_heartbeat
    }

    pub const fn risk_mode(&self) -> PmRiskMode {
        match (self.reconciliation_halt_cause, self.engine.risk_mode()) {
            (Some(cause), PmRiskMode::Halted(_)) => PmRiskMode::Halted(cause),
            (_, mode) => mode,
        }
    }

    pub const fn halt_epoch(&self) -> HaltEpoch {
        self.engine.halt_epoch()
    }

    pub fn quote(&self, symbol: &Symbol) -> Option<&ShadowSymbolQuote> {
        self.quotes.get(symbol)
    }

    pub const fn events_processed(&self) -> u64 {
        self.events_processed
    }

    pub const fn reconciliations_clean(&self) -> u64 {
        self.reconciliations_clean
    }

    pub const fn reconciliations_mismatched(&self) -> u64 {
        self.reconciliations_mismatched
    }

    /// Records an explicit market-feed heartbeat without altering prices.
    pub fn record_heartbeat(&mut self, now: Mono) -> Result<(), ShadowRunnerError> {
        if now < self.engine.now() {
            return Err(ShadowRunnerError::ClockWentBackwards);
        }
        let _ = self.engine.on_tick(now)?;
        self.last_heartbeat = now;
        Ok(())
    }

    /// Processes one parsed public market event without issuing any live order.
    pub fn on_market_event(
        &mut self,
        event: ShadowMarketEvent,
        utc_ms: u64,
    ) -> Result<ShadowMarketOutcome, ShadowRunnerError> {
        let mode_before = self.risk_mode();
        match event {
            ShadowMarketEvent::BookTicker {
                symbol,
                spot_bid,
                spot_ask,
                perp_bid,
                perp_ask,
                now,
            } => {
                self.ensure_configured_symbol(&symbol)?;
                if spot_bid.ticks() == 0
                    || perp_bid.ticks() == 0
                    || spot_bid > spot_ask
                    || perp_bid > perp_ask
                {
                    return Err(ShadowRunnerError::InvalidQuote);
                }
                let spot_spread_bps =
                    bps_diff(spot_ask.ticks(), spot_bid.ticks(), spot_bid.ticks())?;
                let perp_spread_bps =
                    bps_diff(perp_ask.ticks(), perp_bid.ticks(), perp_bid.ticks())?;
                let entry_basis_bps =
                    bps_diff(perp_bid.ticks(), spot_ask.ticks(), spot_ask.ticks())?;
                let _ = self.engine.on_tick(now)?;
                self.last_heartbeat = now;
                self.quotes.insert(
                    symbol,
                    ShadowSymbolQuote {
                        spot_bid,
                        spot_ask,
                        perp_bid,
                        perp_ask,
                        spot_spread_bps,
                        perp_spread_bps,
                        entry_basis_bps,
                        updated_at: now,
                    },
                );
            }
            ShadowMarketEvent::MarkPrice {
                symbol,
                spot_mark,
                perp_mark,
                now,
            } => {
                self.ensure_configured_symbol(&symbol)?;
                let _ = self.engine.on_mark(&symbol, spot_mark, perp_mark, now)?;
                self.last_heartbeat = now;
            }
            ShadowMarketEvent::Funding { symbol, rate, now } => {
                self.ensure_configured_symbol(&symbol)?;
                let _ = self.engine.on_funding(&symbol, rate, now)?;
                self.last_heartbeat = now;
            }
        }
        self.events_processed = self.events_processed.saturating_add(1);
        let mode_after = self.risk_mode();
        let alert = if mode_after != mode_before && mode_after != PmRiskMode::Normal {
            Some(OpsAlert {
                severity: match mode_after {
                    PmRiskMode::Halted(_) => AlertSeverity::Critical,
                    _ => AlertSeverity::Warning,
                },
                code: "SHADOW_RISK_ESCALATION",
                title: "PM shadow risk mode escalated".to_owned(),
                detail: format!("transitioned from {mode_before:?} to {mode_after:?}"),
                halt_epoch: self.halt_epoch().get(),
                timestamp_ms: utc_ms,
                symbols: self.config.symbols.clone(),
            })
        } else {
            None
        };
        Ok(ShadowMarketOutcome {
            risk_mode: mode_after,
            halt_epoch: self.halt_epoch(),
            alert,
        })
    }

    /// Reconciles periodic `/papi/v1` snapshots against the local ledger.
    ///
    /// On mismatch, latches `PmHaltCause::ReconciliationMismatch`, bumps
    /// `HaltEpoch`, cancels any open slices in the engine, and emits signed
    /// `DELETE /papi/v1/um/allOpenOrders` and `DELETE /papi/v1/margin/allOpenOrders`
    /// requests for every configured symbol plus a critical [`OpsAlert`].
    pub fn on_account_reconciliation(
        &mut self,
        account: &PapiAccountSnapshot,
        balances: &[PapiAssetBalance],
        positions: &[PapiUmPosition],
        clock: ShadowClock,
        creds: &PapiCredentials<'_>,
    ) -> Result<ShadowReconcileOutcome, ShadowRunnerError> {
        if clock.mono < self.engine.now() {
            return Err(ShadowRunnerError::ClockWentBackwards);
        }
        let report = reconcile_account(
            self.engine.ledger(),
            self.engine.marks(),
            account,
            balances,
            positions,
            self.config.reconcile_tolerance,
        )?;

        match &report.verdict {
            ReconciliationVerdict::Clean => {
                let _ = self.engine.on_tick(clock.mono)?;
                self.reconciliations_clean = self.reconciliations_clean.saturating_add(1);
                Ok(ShadowReconcileOutcome {
                    report,
                    risk_mode: self.risk_mode(),
                    halt_epoch: self.halt_epoch(),
                    cancel_requests: Vec::new(),
                    alert: None,
                })
            }
            ReconciliationVerdict::Mismatch { reasons } => {
                let cancel_requests = self.build_cancel_all_requests(clock.utc_ms, creds)?;
                let was_halted = matches!(self.engine.risk_mode(), PmRiskMode::Halted(_));
                let _ = self.engine.on_watchdog_timeout(clock.mono)?;
                if !was_halted && self.reconciliation_halt_cause.is_none() {
                    self.reconciliation_halt_cause = Some(PmHaltCause::ReconciliationMismatch);
                }
                self.reconciliations_mismatched = self.reconciliations_mismatched.saturating_add(1);
                let detail = format!(
                    "{} drift breach(es) detected: {}; emitted {} signed cancel-all requests",
                    reasons.len(),
                    summarize_reasons(reasons),
                    cancel_requests.len(),
                );
                let alert = OpsAlert {
                    severity: AlertSeverity::Critical,
                    code: "RECONCILIATION_MISMATCH",
                    title: "PM account reconciliation mismatch halted runner".to_owned(),
                    detail,
                    halt_epoch: self.halt_epoch().get(),
                    timestamp_ms: clock.utc_ms,
                    symbols: self.config.symbols.clone(),
                };
                Ok(ShadowReconcileOutcome {
                    report,
                    risk_mode: self.risk_mode(),
                    halt_epoch: self.halt_epoch(),
                    cancel_requests,
                    alert: Some(alert),
                })
            }
        }
    }

    /// Checks heartbeat staleness (`clock.mono - last_heartbeat > heartbeat_timeout_us`).
    ///
    /// When stale, invokes `PmCarryEngine::on_watchdog_timeout`, emits signed
    /// `DELETE /papi/v1/um/allOpenOrders` and `DELETE /papi/v1/margin/allOpenOrders`
    /// requests for every configured symbol, and returns a critical [`OpsAlert`].
    pub fn on_tick(
        &mut self,
        clock: ShadowClock,
        creds: &PapiCredentials<'_>,
    ) -> Result<ShadowTickOutcome, ShadowRunnerError> {
        if clock.mono < self.engine.now() {
            return Err(ShadowRunnerError::ClockWentBackwards);
        }
        let elapsed_us = clock
            .mono
            .micros()
            .checked_sub(self.last_heartbeat.micros())
            .ok_or(ShadowRunnerError::ClockWentBackwards)?;

        if elapsed_us > self.config.heartbeat_timeout_us {
            let cancel_requests = self.build_cancel_all_requests(clock.utc_ms, creds)?;
            let _ = self.engine.on_watchdog_timeout(clock.mono)?;
            let alert = OpsAlert {
                severity: AlertSeverity::Critical,
                code: "HEARTBEAT_WATCHDOG_TIMEOUT",
                title: "PM shadow heartbeat watchdog triggered".to_owned(),
                detail: format!(
                    "heartbeat stale for {elapsed_us} us (limit {} us); emitted {} signed cancel-all requests",
                    self.config.heartbeat_timeout_us,
                    cancel_requests.len(),
                ),
                halt_epoch: self.halt_epoch().get(),
                timestamp_ms: clock.utc_ms,
                symbols: self.config.symbols.clone(),
            };
            Ok(ShadowTickOutcome {
                watchdog_triggered: true,
                elapsed_since_heartbeat_us: elapsed_us,
                risk_mode: self.risk_mode(),
                halt_epoch: self.halt_epoch(),
                cancel_requests,
                alert: Some(alert),
            })
        } else {
            let _ = self.engine.on_tick(clock.mono)?;
            Ok(ShadowTickOutcome {
                watchdog_triggered: false,
                elapsed_since_heartbeat_us: elapsed_us,
                risk_mode: self.risk_mode(),
                halt_epoch: self.halt_epoch(),
                cancel_requests: Vec::new(),
                alert: None,
            })
        }
    }

    /// Manual operator reset after verifying account state is clean and flat of unhedged delta.
    pub fn operator_reset(&mut self, now: Mono) -> Result<(), ShadowRunnerError> {
        self.engine.operator_reset(now)?;
        self.reconciliation_halt_cause = None;
        self.last_heartbeat = now;
        Ok(())
    }

    fn ensure_configured_symbol(&self, symbol: &Symbol) -> Result<(), ShadowRunnerError> {
        if self.config.symbols.iter().any(|s| s == symbol) {
            Ok(())
        } else {
            Err(ShadowRunnerError::UnknownSymbol)
        }
    }

    fn build_cancel_all_requests(
        &self,
        timestamp_ms: u64,
        creds: &PapiCredentials<'_>,
    ) -> Result<Vec<PapiSignedRequest>, ShadowRunnerError> {
        let mut requests = Vec::with_capacity(self.config.symbols.len() * 2);
        for symbol in &self.config.symbols {
            requests.push(sign_cancel_all_um_open_orders(
                creds,
                symbol,
                timestamp_ms,
                self.config.recv_window_ms,
            )?);
            requests.push(sign_cancel_all_margin_open_orders(
                creds,
                symbol,
                timestamp_ms,
                self.config.recv_window_ms,
            )?);
        }
        Ok(requests)
    }
}

fn bps_diff(num_a: i64, num_b: i64, denom: i64) -> Result<i64, ShadowRunnerError> {
    if denom <= 0 {
        return Err(ShadowRunnerError::InvalidQuote);
    }
    let diff = i128::from(num_a) - i128::from(num_b);
    let scaled = diff.checked_mul(BPS).ok_or(ShadowRunnerError::Overflow)?;
    i64::try_from(scaled / i128::from(denom)).map_err(|_| ShadowRunnerError::Overflow)
}

fn format_symbols(symbols: &[Symbol]) -> String {
    symbols
        .iter()
        .map(Symbol::as_str)
        .collect::<Vec<_>>()
        .join(",")
}

fn summarize_reasons(reasons: &[DriftReason]) -> String {
    reasons
        .iter()
        .map(|reason| match reason {
            DriftReason::AbnormalAccountStatus { status } => format!("status={status}"),
            DriftReason::UsdtDrift { drift_ticks, .. } => format!("usdt_drift={drift_ticks}"),
            DriftReason::SpotQtyDrift {
                symbol,
                drift_ticks,
                ..
            } => format!("spot_drift({symbol})={drift_ticks}"),
            DriftReason::PerpShortQtyDrift {
                symbol,
                drift_ticks,
                ..
            } => format!("perp_short_drift({symbol})={drift_ticks}"),
            DriftReason::UniMmrDrift {
                local_bps,
                remote_bps,
                ..
            } => format!("uni_mmr(local={local_bps:?},remote={remote_bps:?})"),
            DriftReason::UnexpectedRemotePosition {
                symbol,
                position_amt_ticks,
            } => format!("unexpected_pos({symbol})={position_amt_ticks}"),
        })
        .collect::<Vec<_>>()
        .join("; ")
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum ShadowRunnerError {
    InvalidConfig,
    UnknownSymbol,
    InvalidQuote,
    ClockWentBackwards,
    Overflow,
    InvalidAlertTarget,
    AlertSerialization,
    Codec(PapiCodecError),
    Reconcile(PapiReconcileError),
    Engine(PmExecError),
}

impl From<PapiCodecError> for ShadowRunnerError {
    fn from(err: PapiCodecError) -> Self {
        Self::Codec(err)
    }
}

impl From<PapiReconcileError> for ShadowRunnerError {
    fn from(err: PapiReconcileError) -> Self {
        Self::Reconcile(err)
    }
}

impl From<PmExecError> for ShadowRunnerError {
    fn from(err: PmExecError) -> Self {
        Self::Engine(err)
    }
}

impl fmt::Display for ShadowRunnerError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::InvalidConfig => f.write_str("invalid shadow runner configuration"),
            Self::UnknownSymbol => f.write_str("symbol not registered in shadow runner"),
            Self::InvalidQuote => f.write_str("crossed or zero book quote"),
            Self::ClockWentBackwards => f.write_str("monotonic clock moved backwards"),
            Self::Overflow => f.write_str("shadow metric arithmetic overflow"),
            Self::InvalidAlertTarget => {
                f.write_str("alert target identifier is empty or malformed")
            }
            Self::AlertSerialization => f.write_str("failed to serialize alert payload"),
            Self::Codec(err) => write!(f, "codec error: {err}"),
            Self::Reconcile(err) => write!(f, "reconciliation error: {err}"),
            Self::Engine(err) => write!(f, "engine error: {err}"),
        }
    }
}

impl std::error::Error for ShadowRunnerError {}
