//! Shadow Live runner, heartbeat watchdog, operational alert formatter, and
//! pure deterministic WAL framing.
//!
//! [`PmShadowRunner`] wraps [`PmCarryEngine`] to process parsed public market
//! events and periodic `/papi/v1` reconciliation snapshots without exposing any
//! live order submission route. On reconciliation mismatch or heartbeat
//! staleness it halts the engine directly via [`PmCarryEngine::latch_halt`],
//! bumps `HaltEpoch`, and emits signed `DELETE /papi/v1/um/allOpenOrders` plus
//! `DELETE /papi/v1/margin/allOpenOrders` requests alongside structured
//! Telegram/Slack alert payloads.
//!
//! WAL encoding and decoding operate purely on byte slices (`&[u8]` / `Vec<u8>`)
//! with no filesystem or network I/O.

use std::collections::{BTreeMap, BTreeSet};
use std::fmt;

use parangsae_core::{Price, Ratio, Symbol};
use parangsae_risk::pm_gate::{PmHaltCause, PmRiskMode};
use parangsae_risk::HaltEpoch;
use serde::{Deserialize, Deserializer, Serialize, Serializer};
use sha2::{Digest, Sha256};

use super::codec::{
    sign_cancel_all_margin_open_orders, sign_cancel_all_um_open_orders, PapiAccountSnapshot,
    PapiAccountStatus, PapiAssetBalance, PapiCodecError, PapiCredentials, PapiSignedRequest,
    PapiUmPosition,
};
use super::reconcile::{
    reconcile_account, DriftReason, PapiReconcileError, ReconcileTolerance, ReconciliationReport,
    ReconciliationVerdict,
};
use crate::authority::MAX_RECV_WINDOW_MS;
use crate::pm_carry::{PmCarryEngine, PmExecError};
use crate::{Mono, BPS};

/// Default heartbeat staleness window: 15 seconds in microseconds.
pub const DEFAULT_HEARTBEAT_TIMEOUT_US: u64 = 15_000_000;

/// Default Binance `recvWindow` in milliseconds for signed cancel-all requests.
pub const DEFAULT_RECV_WINDOW_MS: u32 = 5_000;

/// Magic header bytes identifying a Shadow Live WAL v1 frame.
pub const SHADOW_WAL_MAGIC: &[u8; 4] = b"PMS1";

/// End-of-frame sentinel bytes closing every complete Shadow Live WAL frame.
pub const SHADOW_WAL_END: &[u8; 4] = b"DONE";

/// Maximum permitted size of one encoded Shadow Live WAL frame, in bytes (1 MiB).
pub const MAX_SHADOW_FRAME_BYTES: usize = 1_048_576;

const SHADOW_FRAME_HEADER_LEN: usize = 16;
const SHADOW_FRAME_CHECKSUM_LEN: usize = 32;
const SHADOW_FRAME_OVERHEAD: usize =
    SHADOW_FRAME_HEADER_LEN + SHADOW_FRAME_CHECKSUM_LEN + SHADOW_WAL_END.len();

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

/// One deterministic Shadow Live input stored in the crash-recovery WAL.
///
/// Captures every state-mutating input to [`PmShadowRunner`] without ever
/// storing API keys, signing secrets, or signed request strings.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum ShadowJournalRecord {
    MarketEvent {
        event: ShadowMarketEvent,
        utc_ms: u64,
    },
    AccountReconciliation {
        account: PapiAccountSnapshot,
        balances: Vec<PapiAssetBalance>,
        positions: Vec<PapiUmPosition>,
        clock: ShadowClock,
    },
    Tick {
        clock: ShadowClock,
    },
    Heartbeat {
        now: Mono,
    },
    OperatorReset {
        now: Mono,
    },
}

/// Output produced by replaying one [`ShadowJournalRecord`] on [`PmShadowRunner`].
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum ShadowStepOutput {
    MarketEvent(ShadowMarketOutcome),
    AccountReconciliation(ShadowReconcileOutcome),
    Tick(ShadowTickOutcome),
    Heartbeat,
    OperatorReset,
}

/// Pure Shadow Live orchestrator wrapping [`PmCarryEngine`] with reconciliation
/// mismatch halting, 15-second heartbeat watchdog, and emergency cancel-all
/// request signing.
#[derive(Debug)]
pub struct PmShadowRunner {
    engine: PmCarryEngine,
    config: ShadowConfig,
    last_heartbeat: Mono,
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
        self.engine.risk_mode()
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

    pub fn drain_trace_jsonl(&mut self) -> Result<String, serde_json::Error> {
        let jsonl = self.engine.export_trace_jsonl()?;
        let _ = self.engine.drain_trace();
        Ok(jsonl)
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
                let _ = self
                    .engine
                    .latch_halt(PmHaltCause::ReconciliationMismatch, clock.mono)?;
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
        self.last_heartbeat = now;
        Ok(())
    }

    /// Replays a sequence of [`ShadowJournalRecord`] entries deterministically
    /// onto this runner, returning the per-step outputs in order.
    ///
    /// Signing credentials are provided at replay time so WAL frames never hold
    /// API keys or secrets.
    pub fn replay_records(
        &mut self,
        records: &[ShadowJournalRecord],
        creds: &PapiCredentials<'_>,
    ) -> Result<Vec<ShadowStepOutput>, ShadowRunnerError> {
        let mut outputs = Vec::with_capacity(records.len());
        for record in records {
            let output = match record {
                ShadowJournalRecord::MarketEvent { event, utc_ms } => {
                    ShadowStepOutput::MarketEvent(self.on_market_event(event.clone(), *utc_ms)?)
                }
                ShadowJournalRecord::AccountReconciliation {
                    account,
                    balances,
                    positions,
                    clock,
                } => ShadowStepOutput::AccountReconciliation(
                    self.on_account_reconciliation(account, balances, positions, *clock, creds)?,
                ),
                ShadowJournalRecord::Tick { clock } => {
                    ShadowStepOutput::Tick(self.on_tick(*clock, creds)?)
                }
                ShadowJournalRecord::Heartbeat { now } => {
                    self.record_heartbeat(*now)?;
                    ShadowStepOutput::Heartbeat
                }
                ShadowJournalRecord::OperatorReset { now } => {
                    self.operator_reset(*now)?;
                    ShadowStepOutput::OperatorReset
                }
            };
            outputs.push(output);
        }
        Ok(outputs)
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

/// Errors returned by pure Shadow Live WAL frame encoding and decoding.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum ShadowWalError {
    /// Encoded frame size exceeds [`MAX_SHADOW_FRAME_BYTES`].
    FrameTooLarge { actual: usize, max: usize },
    /// Failed to serialize a [`ShadowJournalRecord`] to deterministic JSON.
    Serialization,
    /// Encountered a damaged, out-of-sequence, or schema-invalid frame.
    Corrupt { seq: u64, reason: &'static str },
}

impl fmt::Display for ShadowWalError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::FrameTooLarge { actual, max } => {
                write!(f, "shadow WAL frame size {actual} exceeds limit {max}")
            }
            Self::Serialization => f.write_str("failed to serialize shadow WAL record"),
            Self::Corrupt { seq, reason } => {
                write!(f, "corrupt shadow WAL frame at seq {seq}: {reason}")
            }
        }
    }
}

impl std::error::Error for ShadowWalError {}

#[derive(Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
struct WireShadowClock {
    mono_us: u64,
    utc_ms: u64,
}

impl From<ShadowClock> for WireShadowClock {
    fn from(clock: ShadowClock) -> Self {
        Self {
            mono_us: clock.mono.micros(),
            utc_ms: clock.utc_ms,
        }
    }
}

impl From<WireShadowClock> for ShadowClock {
    fn from(wire: WireShadowClock) -> Self {
        Self {
            mono: Mono::from_micros(wire.mono_us),
            utc_ms: wire.utc_ms,
        }
    }
}

#[derive(Serialize, Deserialize)]
#[serde(tag = "event_type", rename_all = "snake_case", deny_unknown_fields)]
enum WireShadowMarketEvent {
    BookTicker {
        symbol: String,
        spot_bid_ticks: i64,
        spot_ask_ticks: i64,
        perp_bid_ticks: i64,
        perp_ask_ticks: i64,
        now_us: u64,
    },
    MarkPrice {
        symbol: String,
        spot_mark_ticks: i64,
        perp_mark_ticks: i64,
        now_us: u64,
    },
    Funding {
        symbol: String,
        rate_ticks: i64,
        now_us: u64,
    },
}

impl From<&ShadowMarketEvent> for WireShadowMarketEvent {
    fn from(event: &ShadowMarketEvent) -> Self {
        match event {
            ShadowMarketEvent::BookTicker {
                symbol,
                spot_bid,
                spot_ask,
                perp_bid,
                perp_ask,
                now,
            } => Self::BookTicker {
                symbol: symbol.as_str().to_owned(),
                spot_bid_ticks: spot_bid.ticks(),
                spot_ask_ticks: spot_ask.ticks(),
                perp_bid_ticks: perp_bid.ticks(),
                perp_ask_ticks: perp_ask.ticks(),
                now_us: now.micros(),
            },
            ShadowMarketEvent::MarkPrice {
                symbol,
                spot_mark,
                perp_mark,
                now,
            } => Self::MarkPrice {
                symbol: symbol.as_str().to_owned(),
                spot_mark_ticks: spot_mark.ticks(),
                perp_mark_ticks: perp_mark.ticks(),
                now_us: now.micros(),
            },
            ShadowMarketEvent::Funding { symbol, rate, now } => Self::Funding {
                symbol: symbol.as_str().to_owned(),
                rate_ticks: rate.ticks(),
                now_us: now.micros(),
            },
        }
    }
}

impl TryFrom<WireShadowMarketEvent> for ShadowMarketEvent {
    type Error = &'static str;

    fn try_from(wire: WireShadowMarketEvent) -> Result<Self, Self::Error> {
        match wire {
            WireShadowMarketEvent::BookTicker {
                symbol,
                spot_bid_ticks,
                spot_ask_ticks,
                perp_bid_ticks,
                perp_ask_ticks,
                now_us,
            } => Ok(Self::BookTicker {
                symbol: Symbol::new(&symbol).map_err(|_| "invalid symbol")?,
                spot_bid: Price::from_ticks(spot_bid_ticks).map_err(|_| "negative spot_bid")?,
                spot_ask: Price::from_ticks(spot_ask_ticks).map_err(|_| "negative spot_ask")?,
                perp_bid: Price::from_ticks(perp_bid_ticks).map_err(|_| "negative perp_bid")?,
                perp_ask: Price::from_ticks(perp_ask_ticks).map_err(|_| "negative perp_ask")?,
                now: Mono::from_micros(now_us),
            }),
            WireShadowMarketEvent::MarkPrice {
                symbol,
                spot_mark_ticks,
                perp_mark_ticks,
                now_us,
            } => Ok(Self::MarkPrice {
                symbol: Symbol::new(&symbol).map_err(|_| "invalid symbol")?,
                spot_mark: Price::from_ticks(spot_mark_ticks).map_err(|_| "negative spot_mark")?,
                perp_mark: Price::from_ticks(perp_mark_ticks).map_err(|_| "negative perp_mark")?,
                now: Mono::from_micros(now_us),
            }),
            WireShadowMarketEvent::Funding {
                symbol,
                rate_ticks,
                now_us,
            } => Ok(Self::Funding {
                symbol: Symbol::new(&symbol).map_err(|_| "invalid symbol")?,
                rate: Ratio::from_ticks(rate_ticks),
                now: Mono::from_micros(now_us),
            }),
        }
    }
}

#[derive(Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
struct WirePapiAccountSnapshot {
    uni_mmr_bps: Option<u64>,
    account_equity_ticks: i64,
    actual_equity_ticks: i64,
    total_maint_margin_ticks: i64,
    account_status: String,
}

impl TryFrom<&PapiAccountSnapshot> for WirePapiAccountSnapshot {
    type Error = &'static str;

    fn try_from(snapshot: &PapiAccountSnapshot) -> Result<Self, Self::Error> {
        let raw_status = snapshot.account_status.as_str();
        PapiAccountStatus::parse(raw_status).map_err(|_| "invalid account_status")?;
        Ok(Self {
            uni_mmr_bps: snapshot.uni_mmr_bps,
            account_equity_ticks: snapshot.account_equity_ticks,
            actual_equity_ticks: snapshot.actual_equity_ticks,
            total_maint_margin_ticks: snapshot.total_maint_margin_ticks,
            account_status: raw_status.to_owned(),
        })
    }
}

impl TryFrom<WirePapiAccountSnapshot> for PapiAccountSnapshot {
    type Error = &'static str;

    fn try_from(wire: WirePapiAccountSnapshot) -> Result<Self, Self::Error> {
        Ok(Self {
            uni_mmr_bps: wire.uni_mmr_bps,
            account_equity_ticks: wire.account_equity_ticks,
            actual_equity_ticks: wire.actual_equity_ticks,
            total_maint_margin_ticks: wire.total_maint_margin_ticks,
            account_status: PapiAccountStatus::parse(&wire.account_status)
                .map_err(|_| "invalid account_status")?,
        })
    }
}

#[derive(Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
struct WirePapiAssetBalance {
    asset: String,
    cross_margin_free: i64,
    cross_margin_locked: i64,
    cross_margin_borrowed: i64,
    cross_margin_interest: i64,
    um_wallet_balance: i64,
    um_unrealized_pnl: i64,
}

impl From<&PapiAssetBalance> for WirePapiAssetBalance {
    fn from(bal: &PapiAssetBalance) -> Self {
        Self {
            asset: bal.asset.clone(),
            cross_margin_free: bal.cross_margin_free,
            cross_margin_locked: bal.cross_margin_locked,
            cross_margin_borrowed: bal.cross_margin_borrowed,
            cross_margin_interest: bal.cross_margin_interest,
            um_wallet_balance: bal.um_wallet_balance,
            um_unrealized_pnl: bal.um_unrealized_pnl,
        }
    }
}

impl From<WirePapiAssetBalance> for PapiAssetBalance {
    fn from(wire: WirePapiAssetBalance) -> Self {
        Self {
            asset: wire.asset,
            cross_margin_free: wire.cross_margin_free,
            cross_margin_locked: wire.cross_margin_locked,
            cross_margin_borrowed: wire.cross_margin_borrowed,
            cross_margin_interest: wire.cross_margin_interest,
            um_wallet_balance: wire.um_wallet_balance,
            um_unrealized_pnl: wire.um_unrealized_pnl,
        }
    }
}

#[derive(Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
struct WirePapiUmPosition {
    symbol: String,
    position_amt: i64,
    entry_price: i64,
    mark_price: i64,
    unrealized_profit: i64,
}

impl From<&PapiUmPosition> for WirePapiUmPosition {
    fn from(pos: &PapiUmPosition) -> Self {
        Self {
            symbol: pos.symbol.as_str().to_owned(),
            position_amt: pos.position_amt,
            entry_price: pos.entry_price,
            mark_price: pos.mark_price,
            unrealized_profit: pos.unrealized_profit,
        }
    }
}

impl TryFrom<WirePapiUmPosition> for PapiUmPosition {
    type Error = &'static str;

    fn try_from(wire: WirePapiUmPosition) -> Result<Self, Self::Error> {
        Ok(Self {
            symbol: Symbol::new(&wire.symbol).map_err(|_| "invalid position symbol")?,
            position_amt: wire.position_amt,
            entry_price: wire.entry_price,
            mark_price: wire.mark_price,
            unrealized_profit: wire.unrealized_profit,
        })
    }
}

#[derive(Serialize, Deserialize)]
#[serde(tag = "kind", rename_all = "snake_case", deny_unknown_fields)]
enum WireShadowJournalRecord {
    MarketEvent {
        event: WireShadowMarketEvent,
        utc_ms: u64,
    },
    AccountReconciliation {
        account: WirePapiAccountSnapshot,
        balances: Vec<WirePapiAssetBalance>,
        positions: Vec<WirePapiUmPosition>,
        clock: WireShadowClock,
    },
    Tick {
        clock: WireShadowClock,
    },
    Heartbeat {
        now_us: u64,
    },
    OperatorReset {
        now_us: u64,
    },
}

impl TryFrom<&ShadowJournalRecord> for WireShadowJournalRecord {
    type Error = &'static str;

    fn try_from(record: &ShadowJournalRecord) -> Result<Self, Self::Error> {
        match record {
            ShadowJournalRecord::MarketEvent { event, utc_ms } => Ok(Self::MarketEvent {
                event: WireShadowMarketEvent::from(event),
                utc_ms: *utc_ms,
            }),
            ShadowJournalRecord::AccountReconciliation {
                account,
                balances,
                positions,
                clock,
            } => Ok(Self::AccountReconciliation {
                account: WirePapiAccountSnapshot::try_from(account)?,
                balances: balances.iter().map(WirePapiAssetBalance::from).collect(),
                positions: positions.iter().map(WirePapiUmPosition::from).collect(),
                clock: WireShadowClock::from(*clock),
            }),
            ShadowJournalRecord::Tick { clock } => Ok(Self::Tick {
                clock: WireShadowClock::from(*clock),
            }),
            ShadowJournalRecord::Heartbeat { now } => Ok(Self::Heartbeat {
                now_us: now.micros(),
            }),
            ShadowJournalRecord::OperatorReset { now } => Ok(Self::OperatorReset {
                now_us: now.micros(),
            }),
        }
    }
}

impl TryFrom<WireShadowJournalRecord> for ShadowJournalRecord {
    type Error = &'static str;

    fn try_from(wire: WireShadowJournalRecord) -> Result<Self, Self::Error> {
        match wire {
            WireShadowJournalRecord::MarketEvent { event, utc_ms } => Ok(Self::MarketEvent {
                event: ShadowMarketEvent::try_from(event)?,
                utc_ms,
            }),
            WireShadowJournalRecord::AccountReconciliation {
                account,
                balances,
                positions,
                clock,
            } => Ok(Self::AccountReconciliation {
                account: PapiAccountSnapshot::try_from(account)?,
                balances: balances.into_iter().map(PapiAssetBalance::from).collect(),
                positions: positions
                    .into_iter()
                    .map(PapiUmPosition::try_from)
                    .collect::<Result<Vec<_>, _>>()?,
                clock: ShadowClock::from(clock),
            }),
            WireShadowJournalRecord::Tick { clock } => Ok(Self::Tick {
                clock: ShadowClock::from(clock),
            }),
            WireShadowJournalRecord::Heartbeat { now_us } => Ok(Self::Heartbeat {
                now: Mono::from_micros(now_us),
            }),
            WireShadowJournalRecord::OperatorReset { now_us } => Ok(Self::OperatorReset {
                now: Mono::from_micros(now_us),
            }),
        }
    }
}

impl Serialize for ShadowJournalRecord {
    fn serialize<S>(&self, serializer: S) -> Result<S::Ok, S::Error>
    where
        S: Serializer,
    {
        let wire = WireShadowJournalRecord::try_from(self).map_err(serde::ser::Error::custom)?;
        wire.serialize(serializer)
    }
}

impl<'de> Deserialize<'de> for ShadowJournalRecord {
    fn deserialize<D>(deserializer: D) -> Result<Self, D::Error>
    where
        D: Deserializer<'de>,
    {
        let wire = WireShadowJournalRecord::deserialize(deserializer)?;
        Self::try_from(wire).map_err(serde::de::Error::custom)
    }
}

/// Encodes one [`ShadowJournalRecord`] into a deterministic, checksummed WAL frame.
///
/// Frame layout:
/// `b"PMS1"` (4B) + `seq` u64 LE (8B) + `payload_len` u32 LE (4B) + JSON payload
/// + SHA-256(header || payload) (32B) + `b"DONE"` (4B).
///
/// Rejects frames larger than [`MAX_SHADOW_FRAME_BYTES`].
pub fn encode_shadow_frame(
    seq: u64,
    record: &ShadowJournalRecord,
) -> Result<Vec<u8>, ShadowWalError> {
    let payload = serde_json::to_vec(record).map_err(|_| ShadowWalError::Serialization)?;
    let total_len =
        SHADOW_FRAME_OVERHEAD
            .checked_add(payload.len())
            .ok_or(ShadowWalError::FrameTooLarge {
                actual: usize::MAX,
                max: MAX_SHADOW_FRAME_BYTES,
            })?;
    if total_len > MAX_SHADOW_FRAME_BYTES {
        return Err(ShadowWalError::FrameTooLarge {
            actual: total_len,
            max: MAX_SHADOW_FRAME_BYTES,
        });
    }
    let payload_len = u32::try_from(payload.len()).map_err(|_| ShadowWalError::FrameTooLarge {
        actual: total_len,
        max: MAX_SHADOW_FRAME_BYTES,
    })?;

    let mut frame = Vec::with_capacity(total_len);
    frame.extend_from_slice(SHADOW_WAL_MAGIC);
    frame.extend_from_slice(&seq.to_le_bytes());
    frame.extend_from_slice(&payload_len.to_le_bytes());
    frame.extend_from_slice(&payload);
    let checksum = Sha256::digest(&frame);
    frame.extend_from_slice(&checksum);
    frame.extend_from_slice(SHADOW_WAL_END);
    Ok(frame)
}

/// Decodes a contiguous stream of Shadow Live WAL frames from `bytes`.
///
/// Enforces strictly sequential `seq = 0, 1, 2, ...`. Drops only an incomplete
/// trailing frame and returns `(records, valid_bytes)` where `valid_bytes` is
/// the exact truncation offset immediately after the last complete verified
/// frame. Any damaged complete frame, non-magic trailing garbage, out-of-order
/// sequence number, oversized frame header, or invalid JSON payload returns
/// `Err(ShadowWalError::Corrupt { seq, reason })`.
pub fn decode_shadow_frames(
    bytes: &[u8],
) -> Result<(Vec<ShadowJournalRecord>, usize), ShadowWalError> {
    let mut records = Vec::new();
    let mut offset = 0usize;
    let mut expected_seq = 0u64;

    while offset < bytes.len() {
        let remaining = &bytes[offset..];
        let corrupt = |reason| ShadowWalError::Corrupt {
            seq: expected_seq,
            reason,
        };

        let magic_check_len = remaining.len().min(SHADOW_WAL_MAGIC.len());
        if remaining[..magic_check_len] != SHADOW_WAL_MAGIC[..magic_check_len] {
            return Err(corrupt("invalid frame magic"));
        }

        if remaining.len() >= 12 {
            let seq = u64::from_le_bytes(
                remaining[4..12]
                    .try_into()
                    .map_err(|_| corrupt("invalid frame sequence"))?,
            );
            if seq != expected_seq {
                return Err(corrupt("nonconsecutive frame sequence"));
            }
        }

        if remaining.len() < SHADOW_FRAME_HEADER_LEN {
            break;
        }

        let payload_len = usize::try_from(u32::from_le_bytes(
            remaining[12..16]
                .try_into()
                .map_err(|_| corrupt("invalid payload length"))?,
        ))
        .map_err(|_| corrupt("frame exceeds maximum size"))?;
        if payload_len == 0 {
            return Err(corrupt("empty frame payload"));
        }
        let frame_len = SHADOW_FRAME_OVERHEAD
            .checked_add(payload_len)
            .ok_or_else(|| corrupt("frame exceeds maximum size"))?;
        if frame_len > MAX_SHADOW_FRAME_BYTES {
            return Err(corrupt("frame exceeds maximum size"));
        }
        if remaining.len() < frame_len {
            break;
        }

        let payload_end = SHADOW_FRAME_HEADER_LEN + payload_len;
        let checksum_end = payload_end + SHADOW_FRAME_CHECKSUM_LEN;
        if &remaining[checksum_end..frame_len] != SHADOW_WAL_END {
            return Err(corrupt("invalid frame end sentinel"));
        }
        let expected_digest = Sha256::digest(&remaining[..payload_end]);
        if expected_digest.as_slice() != &remaining[payload_end..checksum_end] {
            return Err(corrupt("checksum mismatch"));
        }
        let record: ShadowJournalRecord =
            serde_json::from_slice(&remaining[SHADOW_FRAME_HEADER_LEN..payload_end])
                .map_err(|_| corrupt("corrupt JSON payload"))?;

        records.push(record);
        offset += frame_len;
        expected_seq = expected_seq
            .checked_add(1)
            .ok_or_else(|| corrupt("sequence overflow"))?;
    }

    Ok((records, offset))
}
