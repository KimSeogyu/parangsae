#![forbid(unsafe_code)]
#![deny(clippy::float_arithmetic)]
#![deny(clippy::cast_precision_loss)]

use parangsae_backtest::cli_args as common;
mod pm_shadow;

use std::collections::{BTreeMap, BTreeSet};
use std::ffi::OsString;
use std::fs;
use std::process::ExitCode;
use std::thread;
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

use parangsae_backtest::pm_carry::{
    default_paper_rule, parse_book_tickers, parse_funding_history, parse_premium_index,
    parse_server_time_ms, LiveQuote,
};
use parangsae_backtest::tradfi200::{AsyncWalConfig, AsyncWalSink};
use parangsae_backtest::FundingStamp;
use parangsae_core::pm_universe::PmUniverse;
use parangsae_core::{Price, Ratio, Symbol, UtcMicros};
use parangsae_execution::papi::{
    encode_shadow_frame, parse_api_restrictions, parse_margin_interest_history, parse_papi_account,
    parse_papi_balances, parse_papi_um_positions, sign_cancel_all_margin_open_orders,
    sign_cancel_all_um_open_orders, sign_get_account, sign_get_api_restrictions, sign_get_balance,
    sign_get_margin_interest_history, sign_get_um_position_risk, PapiAccountSnapshot,
    PapiAssetBalance, PapiCredentials, PapiMarginInterestRecord, PapiUmPosition, PmShadowRunner,
    ShadowClock, ShadowConfig, ShadowJournalRecord, ShadowMarketEvent, ShadowStepOutput,
};
use parangsae_execution::pm_carry::{HedgePolicy, PmCarryEngine};
use parangsae_execution::Mono;
use parangsae_risk::pm_gate::{PmHaltCause, PmRiskGate, PmRiskLimits, PmRiskMode};
use parangsae_sim::pm_carry::{PmCarryLedger, PmFeeSchedule, PmMarks, PmSymbolSpec};
use parangsae_sim::{Cash, FeeBps};
use serde::Serialize;

use pm_shadow::args::{
    parse_args, EmergencyCancelConfig, EndpointUrls, PreflightConfig, RunMode,
    ShadowReadOnlyConfig, USAGE,
};
use pm_shadow::http::{AlertTargets, BinanceHttpClient, BinanceHttpError, EnvCredentials};
use pm_shadow::wal::{prepare_and_decode_wal, write_atomic};

const FUNDING_REFRESH_TICKS: u64 = 12;
const ROTATION_MAX_BYTES: u64 = 16 * 1024 * 1024;
const ROTATION_MAX_FILES: usize = 3;
const BOOTSTRAP_MARK_TICKS: i64 = 100_000_000;
const DEFAULT_NEGATIVE_USDT_HOURLY_RATE_TICKS: i64 = 500;
const DEFAULT_UNI_MMR_DELEVER_BPS: u64 = 25_000;
const DEFAULT_UNI_MMR_EMERGENCY_BPS: u64 = 18_000;
const DEFAULT_DRAWDOWN_DELEVER_BPS: u32 = 400;
const DEFAULT_DRAWDOWN_EMERGENCY_BPS: u32 = 600;
const DEFAULT_MAX_SYMBOL_WEIGHT_BPS: u32 = 4_000;
const DEFAULT_MIN_USDT_BUFFER_BPS: i64 = 1_000;

const fn rotating_wal_config() -> AsyncWalConfig {
    AsyncWalConfig::paper_default().with_rotation(ROTATION_MAX_BYTES, ROTATION_MAX_FILES)
}

#[derive(Serialize)]
struct QuoteStatus {
    symbol: String,
    spot_bid_ticks: i64,
    spot_ask_ticks: i64,
    perp_bid_ticks: i64,
    perp_ask_ticks: i64,
    spot_spread_bps: i64,
    perp_spread_bps: i64,
    entry_basis_bps: i64,
}

#[derive(Serialize)]
struct ShadowStatusSnapshot {
    mode: &'static str,
    tick_count: u64,
    utc_ms: u64,
    http_requests_total: u64,
    http_451_count: u64,
    last_clock_skew_ms: i64,
    max_abs_clock_skew_ms: u64,
    reconciliations_clean: u64,
    reconciliations_mismatched: u64,
    last_uni_mmr_drift_bps: Option<i64>,
    max_abs_uni_mmr_drift_bps: u64,
    remote_usdt_ticks: Option<i64>,
    local_usdt_ticks: i64,
    margin_interest_events_seen: u64,
    usdt_interest_charged_ticks: i64,
    risk_mode: String,
    halt_epoch: u64,
    quotes: Vec<QuoteStatus>,
    wal_next_seq: u64,
}

#[derive(Serialize)]
struct PreflightReport {
    mode: &'static str,
    status: &'static str,
    http_requests_total: u64,
    http_451_count: u64,
    fapi_clock_skew_ms: i64,
    spot_clock_skew_ms: i64,
    max_abs_clock_skew_ms: u64,
    max_clock_skew_budget_ms: u64,
    signed_checks_executed: bool,
    api_restrictions_shadow_safe: Option<bool>,
    account_status: Option<String>,
    uni_mmr_bps: Option<u64>,
    remote_usdt_ticks: Option<i64>,
    open_positions_count: Option<usize>,
    margin_interest_events_seen: Option<u64>,
    usdt_interest_charged_ticks: Option<i64>,
}

#[derive(Serialize)]
struct PlannedCancelEntry {
    symbol: String,
    method: &'static str,
    path: &'static str,
}

#[derive(Serialize)]
struct ExecutedCancelEntry {
    symbol: String,
    method: &'static str,
    path: &'static str,
    http_status: u16,
    ok: bool,
}

#[derive(Serialize)]
struct EmergencyCancelReport {
    mode: &'static str,
    executed: bool,
    symbols: Vec<String>,
    planned_requests: Vec<PlannedCancelEntry>,
    results: Vec<ExecutedCancelEntry>,
}

struct PreflightClocks {
    fapi_skew_ms: i64,
    spot_skew_ms: i64,
    max_abs_skew_ms: u64,
}

struct SignedAccountBundle {
    account: PapiAccountSnapshot,
    balances: Vec<PapiAssetBalance>,
    positions: Vec<PapiUmPosition>,
    interest_records: Vec<PapiMarginInterestRecord>,
}

#[derive(Default)]
struct MarginInterestTracker {
    seen_tx_ids: BTreeSet<u64>,
    events_seen: u64,
    usdt_charged_ticks: i64,
}

impl MarginInterestTracker {
    fn ingest(&mut self, records: &[PapiMarginInterestRecord]) {
        for record in records {
            if self.seen_tx_ids.insert(record.tx_id) {
                self.events_seen = self.events_seen.saturating_add(1);
                if record.asset == "USDT" {
                    self.usdt_charged_ticks = self
                        .usdt_charged_ticks
                        .saturating_add(record.interest_ticks);
                }
            }
        }
    }
}

fn now_utc_ms() -> Result<u64, String> {
    let dur = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_err(|err| format!("system clock before unix epoch: {err}"))?;
    u64::try_from(dur.as_millis()).map_err(|_| "system clock millis overflow".to_owned())
}

fn current_mono(base_us: u64, start: Instant) -> Mono {
    let elapsed_us = u64::try_from(start.elapsed().as_micros()).unwrap_or(u64::MAX);
    Mono::from_micros(base_us.saturating_add(elapsed_us))
}

fn signed_skew_ms(local_ms: u64, server_ms: u64) -> (i64, u64) {
    let diff = i128::from(local_ms) - i128::from(server_ms);
    let signed = i64::try_from(diff).unwrap_or(if diff < 0 { i64::MIN } else { i64::MAX });
    let abs = local_ms.abs_diff(server_ms);
    (signed, abs)
}

fn format_risk_mode(mode: PmRiskMode) -> String {
    match mode {
        PmRiskMode::Normal => "Normal".to_owned(),
        PmRiskMode::DeleverOnly => "DeleverOnly".to_owned(),
        PmRiskMode::Halted(cause) => {
            let tag = match cause {
                PmHaltCause::HedgeRetryExhausted => "HedgeRetryExhausted",
                PmHaltCause::UniMmrEmergency => "UniMmrEmergency",
                PmHaltCause::DrawdownEmergency => "DrawdownEmergency",
                PmHaltCause::ReconciliationMismatch => "ReconciliationMismatch",
                PmHaltCause::ExternalWatchdog => "ExternalWatchdog",
                PmHaltCause::ManualKill => "ManualKill",
            };
            format!("Halted({tag})")
        }
    }
}

fn probe_server_time(
    http: &mut BinanceHttpClient,
    base_url: &str,
    path: &str,
) -> Result<(i64, u64), BinanceHttpError> {
    let body = http.get_public(base_url, path)?;
    let server_ms = parse_server_time_ms(&body).map_err(|detail| BinanceHttpError::Transport {
        method: "GET",
        path: path.to_owned(),
        detail,
    })?;
    let local_ms = now_utc_ms().map_err(|detail| BinanceHttpError::Transport {
        method: "GET",
        path: path.to_owned(),
        detail,
    })?;
    Ok(signed_skew_ms(local_ms, server_ms))
}

fn run_public_preflight(
    http: &mut BinanceHttpClient,
    urls: &EndpointUrls,
    max_clock_skew_ms: u64,
) -> Result<PreflightClocks, String> {
    let _ = http
        .get_public(&urls.papi_base, "/papi/v1/ping")
        .map_err(|err| err.to_string())?;
    let (fapi_skew_ms, fapi_abs) =
        probe_server_time(http, &urls.fapi_base, "/fapi/v1/time").map_err(|err| err.to_string())?;
    if fapi_abs > max_clock_skew_ms {
        return Err(format!(
            "clock skew {fapi_abs} ms on /fapi/v1/time exceeds {max_clock_skew_ms} ms budget"
        ));
    }
    let (spot_skew_ms, spot_abs) =
        probe_server_time(http, &urls.spot_base, "/api/v3/time").map_err(|err| err.to_string())?;
    if spot_abs > max_clock_skew_ms {
        return Err(format!(
            "clock skew {spot_abs} ms on /api/v3/time exceeds {max_clock_skew_ms} ms budget"
        ));
    }
    Ok(PreflightClocks {
        fapi_skew_ms,
        spot_skew_ms,
        max_abs_skew_ms: fapi_abs.max(spot_abs),
    })
}

fn verify_api_restrictions(
    http: &mut BinanceHttpClient,
    sapi_base: &str,
    creds: &PapiCredentials<'_>,
    recv_window_ms: u32,
    require_read_only: bool,
) -> Result<(), String> {
    let ts_ms = now_utc_ms()?;
    let req = sign_get_api_restrictions(creds, ts_ms, recv_window_ms)
        .map_err(|err| format!("sign apiRestrictions: {err}"))?;
    let body = http
        .send_signed_get(sapi_base, &req)
        .map_err(|err| err.to_string())?;
    let restrictions =
        parse_api_restrictions(&body).map_err(|err| format!("parse apiRestrictions: {err}"))?;
    restrictions
        .assert_shadow_safe(require_read_only)
        .map_err(|err| format!("API key restriction check failed: {err}"))
}

fn fetch_signed_account_bundle(
    http: &mut BinanceHttpClient,
    papi_base: &str,
    creds: &PapiCredentials<'_>,
    recv_window_ms: u32,
) -> Result<SignedAccountBundle, BinanceHttpError> {
    let ts_ms = now_utc_ms().map_err(|detail| BinanceHttpError::Transport {
        method: "GET",
        path: "/papi/v1/account".to_owned(),
        detail,
    })?;
    let account_req = sign_get_account(creds, ts_ms, recv_window_ms).map_err(|err| {
        BinanceHttpError::Transport {
            method: "GET",
            path: "/papi/v1/account".to_owned(),
            detail: format!("sign failed: {err}"),
        }
    })?;
    let account_body = http.send_signed_get(papi_base, &account_req)?;
    let account = parse_papi_account(&account_body).map_err(|err| BinanceHttpError::Transport {
        method: "GET",
        path: "/papi/v1/account".to_owned(),
        detail: format!("parse failed: {err}"),
    })?;

    let balance_req = sign_get_balance(creds, ts_ms, recv_window_ms).map_err(|err| {
        BinanceHttpError::Transport {
            method: "GET",
            path: "/papi/v1/balance".to_owned(),
            detail: format!("sign failed: {err}"),
        }
    })?;
    let balance_body = http.send_signed_get(papi_base, &balance_req)?;
    let balances =
        parse_papi_balances(&balance_body).map_err(|err| BinanceHttpError::Transport {
            method: "GET",
            path: "/papi/v1/balance".to_owned(),
            detail: format!("parse failed: {err}"),
        })?;

    let pos_req = sign_get_um_position_risk(creds, None, ts_ms, recv_window_ms).map_err(|err| {
        BinanceHttpError::Transport {
            method: "GET",
            path: "/papi/v1/um/positionRisk".to_owned(),
            detail: format!("sign failed: {err}"),
        }
    })?;
    let pos_body = http.send_signed_get(papi_base, &pos_req)?;
    let positions =
        parse_papi_um_positions(&pos_body).map_err(|err| BinanceHttpError::Transport {
            method: "GET",
            path: "/papi/v1/um/positionRisk".to_owned(),
            detail: format!("parse failed: {err}"),
        })?;

    let interest_req = sign_get_margin_interest_history(
        creds,
        Some("USDT"),
        None,
        Some(100),
        ts_ms,
        recv_window_ms,
    )
    .map_err(|err| BinanceHttpError::Transport {
        method: "GET",
        path: "/papi/v1/margin/marginInterestHistory".to_owned(),
        detail: format!("sign failed: {err}"),
    })?;
    let interest_body = http.send_signed_get(papi_base, &interest_req)?;
    let interest_records = parse_margin_interest_history(&interest_body).map_err(|err| {
        BinanceHttpError::Transport {
            method: "GET",
            path: "/papi/v1/margin/marginInterestHistory".to_owned(),
            detail: format!("parse failed: {err}"),
        }
    })?;

    Ok(SignedAccountBundle {
        account,
        balances,
        positions,
        interest_records,
    })
}

fn fetch_live_quotes(
    http: &mut BinanceHttpClient,
    urls: &EndpointUrls,
    symbols: &BTreeSet<Symbol>,
    spot_lookup: &BTreeMap<Symbol, Symbol>,
    spot_symbols: &BTreeSet<Symbol>,
) -> Result<BTreeMap<Symbol, LiveQuote>, BinanceHttpError> {
    let spot_body = http.get_public(&urls.spot_base, "/api/v3/ticker/bookTicker")?;
    let perp_body = http.get_public(&urls.fapi_base, "/fapi/v1/ticker/bookTicker")?;
    let prem_body = http.get_public(&urls.fapi_base, "/fapi/v1/premiumIndex")?;

    let spot_map = parse_book_tickers(&spot_body, spot_symbols).map_err(|detail| {
        BinanceHttpError::Transport {
            method: "GET",
            path: "/api/v3/ticker/bookTicker".to_owned(),
            detail,
        }
    })?;
    let perp_map =
        parse_book_tickers(&perp_body, symbols).map_err(|detail| BinanceHttpError::Transport {
            method: "GET",
            path: "/fapi/v1/ticker/bookTicker".to_owned(),
            detail,
        })?;
    let prem_map =
        parse_premium_index(&prem_body, symbols).map_err(|detail| BinanceHttpError::Transport {
            method: "GET",
            path: "/fapi/v1/premiumIndex".to_owned(),
            detail,
        })?;

    let mut out = BTreeMap::new();
    for sym in symbols {
        let spot_sym = &spot_lookup[sym];
        let &(spot_bid, spot_ask) =
            spot_map
                .get(spot_sym)
                .ok_or_else(|| BinanceHttpError::Transport {
                    method: "GET",
                    path: "/api/v3/ticker/bookTicker".to_owned(),
                    detail: format!("missing spot bookTicker for {spot_sym}"),
                })?;
        let &(perp_bid, perp_ask) =
            perp_map
                .get(sym)
                .ok_or_else(|| BinanceHttpError::Transport {
                    method: "GET",
                    path: "/fapi/v1/ticker/bookTicker".to_owned(),
                    detail: format!("missing perp bookTicker for {sym}"),
                })?;
        let prem = prem_map
            .get(sym)
            .ok_or_else(|| BinanceHttpError::Transport {
                method: "GET",
                path: "/fapi/v1/premiumIndex".to_owned(),
                detail: format!("missing premiumIndex for {sym}"),
            })?;
        out.insert(
            sym.clone(),
            LiveQuote {
                spot_bid,
                spot_ask,
                perp_bid,
                perp_ask,
                mark_price: prem.mark_price,
                index_price: prem.index_price,
                last_funding_rate: prem.last_funding_rate,
                next_funding_time_ms: prem.next_funding_time_ms,
            },
        );
    }
    Ok(out)
}

fn fetch_funding_history(
    http: &mut BinanceHttpClient,
    fapi_base: &str,
    symbols: &[Symbol],
    limit: u32,
) -> Result<BTreeMap<Symbol, Vec<FundingStamp>>, BinanceHttpError> {
    let mut out = BTreeMap::new();
    for sym in symbols {
        let path_and_query = format!("/fapi/v1/fundingRate?symbol={sym}&limit={limit}");
        let body = http.get_public(fapi_base, &path_and_query)?;
        let rows =
            parse_funding_history(&body, sym).map_err(|detail| BinanceHttpError::Transport {
                method: "GET",
                path: "/fapi/v1/fundingRate".to_owned(),
                detail,
            })?;
        out.insert(sym.clone(), rows);
    }
    Ok(out)
}

struct ShadowRunnerInit {
    runner: PmShadowRunner,
    spot_lookup: BTreeMap<Symbol, Symbol>,
    spot_symbols: BTreeSet<Symbol>,
}

fn build_shadow_runner(cfg: &ShadowReadOnlyConfig) -> Result<ShadowRunnerInit, String> {
    let mut rules = Vec::with_capacity(cfg.symbols.len());
    let mut specs = BTreeMap::new();
    let mut marks: PmMarks = BTreeMap::new();
    let mut slice_caps = BTreeMap::new();
    let mut spot_lookup = BTreeMap::new();
    let mut spot_symbols = BTreeSet::new();
    let bootstrap_price = Price::from_ticks(BOOTSTRAP_MARK_TICKS)
        .map_err(|err| format!("bootstrap mark price: {err}"))?;

    for sym in &cfg.symbols {
        let rule = default_paper_rule(sym)
            .map_err(|err| format!("whitelist error: {err}"))?
            .ok_or_else(|| format!("{sym} is not in PM large-cap or TS-PM2-r2 whitelist"))?;
        specs.insert(
            sym.clone(),
            PmSymbolSpec {
                symbol: sym.clone(),
                collateral_ratio_bps: rule.collateral_ratio_bps,
                maint_margin_bps: rule.maint_margin_bps,
            },
        );
        marks.insert(sym.clone(), (bootstrap_price, bootstrap_price));
        slice_caps.insert(sym.clone(), rule.perp_step_size);
        let spot_sym = rule.spot_symbol().as_symbol().clone();
        spot_symbols.insert(spot_sym.clone());
        spot_lookup.insert(sym.clone(), spot_sym);
        rules.push(rule);
    }

    let fees = PmFeeSchedule {
        spot_taker_bps: FeeBps(0),
        perp_maker_bps: FeeBps(0),
        perp_taker_bps: FeeBps(0),
        negative_usdt_hourly_rate: Ratio::from_ticks(DEFAULT_NEGATIVE_USDT_HOURLY_RATE_TICKS),
    };
    let engine_initial_ticks = if cfg.initial_usdt_ticks == 0 {
        1
    } else {
        cfg.initial_usdt_ticks
    };
    let ledger = PmCarryLedger::new(Cash(engine_initial_ticks), specs, fees)
        .map_err(|err| format!("ledger init: {err:?}"))?;
    let limits = PmRiskLimits {
        uni_mmr_delever_bps: DEFAULT_UNI_MMR_DELEVER_BPS,
        uni_mmr_emergency_bps: DEFAULT_UNI_MMR_EMERGENCY_BPS,
        drawdown_delever_bps: DEFAULT_DRAWDOWN_DELEVER_BPS,
        drawdown_emergency_bps: DEFAULT_DRAWDOWN_EMERGENCY_BPS,
        max_symbol_weight_bps: DEFAULT_MAX_SYMBOL_WEIGHT_BPS,
        min_usdt_buffer_bps: DEFAULT_MIN_USDT_BUFFER_BPS,
        max_slice_notional_ticks: i64::MAX,
    };
    let gate = PmRiskGate::new(limits, engine_initial_ticks)
        .map_err(|err| format!("risk gate init: {err:?}"))?;
    let universe = PmUniverse::new(rules).map_err(|err| format!("universe init: {err}"))?;
    let engine = PmCarryEngine::new(
        HedgePolicy::default(),
        slice_caps,
        ledger,
        gate,
        universe,
        marks,
        Mono::from_micros(0),
    )
    .map_err(|err| format!("engine init: {err:?}"))?;

    let shadow_cfg = ShadowConfig {
        heartbeat_timeout_us: cfg.heartbeat_timeout_sec.saturating_mul(1_000_000),
        reconcile_tolerance: cfg.tolerance,
        symbols: cfg.symbols.clone(),
        recv_window_ms: cfg.recv_window_ms,
    };
    let runner = PmShadowRunner::new(engine, shadow_cfg)
        .map_err(|err| format!("shadow runner init: {err}"))?;
    Ok(ShadowRunnerInit {
        runner,
        spot_lookup,
        spot_symbols,
    })
}

fn append_wal_record(
    sink: &AsyncWalSink,
    wal_seq: &mut u64,
    record: &ShadowJournalRecord,
) -> Result<(), String> {
    let frame = encode_shadow_frame(*wal_seq, record)
        .map_err(|err| format!("encode shadow wal frame: {err}"))?;
    sink.write_bytes(frame)
        .map_err(|err| format!("write shadow wal frame: {err}"))?;
    *wal_seq = wal_seq.saturating_add(1);
    Ok(())
}

fn flush_trace(runner: &mut PmShadowRunner, trace_sink: &AsyncWalSink) -> Result<(), String> {
    let jsonl = runner
        .drain_trace_jsonl()
        .map_err(|err| format!("drain trace jsonl: {err}"))?;
    if jsonl.is_empty() {
        return Ok(());
    }
    for line in jsonl.lines() {
        trace_sink
            .write_line(line)
            .map_err(|err| format!("write trace line: {err}"))?;
    }
    trace_sink
        .flush()
        .map_err(|err| format!("flush trace sink: {err}"))?;
    Ok(())
}

fn deliver_alert(
    alerts: &AlertTargets,
    http: &BinanceHttpClient,
    alert: &parangsae_execution::papi::OpsAlert,
) {
    for err in alerts.deliver(http.raw_client(), alert) {
        eprintln!("[WARN] alert delivery failed: {err}");
    }
}

fn run_check_preflight(cfg: PreflightConfig) -> Result<(), String> {
    let mut http = BinanceHttpClient::new()?;
    let clocks = run_public_preflight(&mut http, &cfg.urls, cfg.max_clock_skew_ms)?;
    let creds_opt = EnvCredentials::load_optional()?;

    let mut api_restrictions_shadow_safe = None;
    let mut account_status = None;
    let mut uni_mmr_bps = None;
    let mut remote_usdt_ticks = None;
    let mut open_positions_count = None;
    let mut margin_interest_events_seen = None;
    let mut usdt_interest_charged_ticks = None;
    let mut signed_checks_executed = false;

    if let Some(env_creds) = creds_opt {
        let papi_creds = env_creds.as_papi()?;
        verify_api_restrictions(
            &mut http,
            &cfg.urls.sapi_base,
            &papi_creds,
            cfg.recv_window_ms,
            true,
        )?;
        api_restrictions_shadow_safe = Some(true);

        let bundle = fetch_signed_account_bundle(
            &mut http,
            &cfg.urls.papi_base,
            &papi_creds,
            cfg.recv_window_ms,
        )
        .map_err(|err| err.to_string())?;

        account_status = Some(bundle.account.account_status.as_str().to_owned());
        uni_mmr_bps = bundle.account.uni_mmr_bps;
        let usdt_ticks = match bundle.balances.iter().find(|row| row.asset == "USDT") {
            Some(row) => row
                .net_usdt_wallet_ticks()
                .map_err(|err| format!("USDT wallet ticks: {err}"))?,
            None => 0,
        };
        remote_usdt_ticks = Some(usdt_ticks);
        open_positions_count = Some(
            bundle
                .positions
                .iter()
                .filter(|pos| pos.position_amt != 0)
                .count(),
        );
        let mut tracker = MarginInterestTracker::default();
        tracker.ingest(&bundle.interest_records);
        margin_interest_events_seen = Some(tracker.events_seen);
        usdt_interest_charged_ticks = Some(tracker.usdt_charged_ticks);
        signed_checks_executed = true;
    }

    let report = PreflightReport {
        mode: "check-preflight",
        status: "PASS",
        http_requests_total: http.requests_total(),
        http_451_count: http.http_451_count(),
        fapi_clock_skew_ms: clocks.fapi_skew_ms,
        spot_clock_skew_ms: clocks.spot_skew_ms,
        max_abs_clock_skew_ms: clocks.max_abs_skew_ms,
        max_clock_skew_budget_ms: cfg.max_clock_skew_ms,
        signed_checks_executed,
        api_restrictions_shadow_safe,
        account_status,
        uni_mmr_bps,
        remote_usdt_ticks,
        open_positions_count,
        margin_interest_events_seen,
        usdt_interest_charged_ticks,
    };
    let json = serde_json::to_string(&report)
        .map_err(|err| format!("serialize preflight report: {err}"))?;
    println!("{json}");
    Ok(())
}

fn run_emergency_cancel_all(cfg: EmergencyCancelConfig) -> Result<(), String> {
    let env_creds = EnvCredentials::load_required()?;
    let papi_creds = env_creds.as_papi()?;
    let ts_ms = now_utc_ms()?;

    let mut signed_requests = Vec::with_capacity(cfg.symbols.len() * 2);
    let mut planned = Vec::with_capacity(cfg.symbols.len() * 2);
    for sym in &cfg.symbols {
        let um_req = sign_cancel_all_um_open_orders(&papi_creds, sym, ts_ms, cfg.recv_window_ms)
            .map_err(|err| format!("sign um cancel-all {sym}: {err}"))?;
        planned.push(PlannedCancelEntry {
            symbol: sym.as_str().to_owned(),
            method: um_req.method().as_str(),
            path: um_req.path(),
        });
        signed_requests.push((sym.as_str().to_owned(), um_req));

        let margin_req =
            sign_cancel_all_margin_open_orders(&papi_creds, sym, ts_ms, cfg.recv_window_ms)
                .map_err(|err| format!("sign margin cancel-all {sym}: {err}"))?;
        planned.push(PlannedCancelEntry {
            symbol: sym.as_str().to_owned(),
            method: margin_req.method().as_str(),
            path: margin_req.path(),
        });
        signed_requests.push((sym.as_str().to_owned(), margin_req));
    }

    if !cfg.execute_cancel_all {
        let report = EmergencyCancelReport {
            mode: "emergency-cancel-all-dry-run",
            executed: false,
            symbols: cfg
                .symbols
                .iter()
                .map(|sym| sym.as_str().to_owned())
                .collect(),
            planned_requests: planned,
            results: Vec::new(),
        };
        let json = serde_json::to_string(&report)
            .map_err(|err| format!("serialize dry-run report: {err}"))?;
        println!("{json}");
        return Ok(());
    }

    let mut http = BinanceHttpClient::new()?;
    verify_api_restrictions(
        &mut http,
        &cfg.urls.sapi_base,
        &papi_creds,
        cfg.recv_window_ms,
        false,
    )?;

    let mut results = Vec::with_capacity(signed_requests.len());
    let mut all_ok = true;
    for (symbol, req) in &signed_requests {
        let status = http
            .send_signed_delete(&cfg.urls.papi_base, req)
            .map_err(|err| err.to_string())?;
        let ok = (200..300).contains(&status);
        if !ok {
            all_ok = false;
        }
        results.push(ExecutedCancelEntry {
            symbol: symbol.clone(),
            method: req.method().as_str(),
            path: req.path(),
            http_status: status,
            ok,
        });
    }

    let report = EmergencyCancelReport {
        mode: "emergency-cancel-all",
        executed: true,
        symbols: cfg
            .symbols
            .iter()
            .map(|sym| sym.as_str().to_owned())
            .collect(),
        planned_requests: planned,
        results,
    };
    let json = serde_json::to_string(&report)
        .map_err(|err| format!("serialize cancel-all report: {err}"))?;
    println!("{json}");
    if !all_ok {
        return Err("one or more emergency cancel-all requests returned non-2xx status".to_owned());
    }
    Ok(())
}

fn run_shadow_readonly(cfg: ShadowReadOnlyConfig) -> Result<(), String> {
    let env_creds = EnvCredentials::load_required()?;
    let papi_creds = env_creds.as_papi()?;
    let alerts = AlertTargets::from_env(cfg.urls.telegram_api_base.clone());
    let mut http = BinanceHttpClient::new()?;

    let clocks = run_public_preflight(&mut http, &cfg.urls, cfg.max_clock_skew_ms)?;
    verify_api_restrictions(
        &mut http,
        &cfg.urls.sapi_base,
        &papi_creds,
        cfg.recv_window_ms,
        true,
    )?;

    let ShadowRunnerInit {
        mut runner,
        spot_lookup,
        spot_symbols,
    } = build_shadow_runner(&cfg)?;
    let home = if cfg.state_dir.is_none() && cfg.wal_dir.is_none() {
        std::env::var_os("HOME")
    } else {
        None
    };
    let paths = cfg.resolve_paths(home);
    fs::create_dir_all(&paths.base_dir)
        .map_err(|err| format!("create base dir {}: {err}", paths.base_dir.display()))?;
    fs::create_dir_all(&paths.wal_dir)
        .map_err(|err| format!("create wal dir {}: {err}", paths.wal_dir.display()))?;
    fs::create_dir_all(&paths.trace_dir)
        .map_err(|err| format!("create trace dir {}: {err}", paths.trace_dir.display()))?;

    let wal_path = paths.wal_file();
    let recovered = prepare_and_decode_wal(&wal_path)?;
    if recovered.truncated_tail_bytes > 0 {
        eprintln!(
            "[WARN] truncated {} torn tail bytes from {}",
            recovered.truncated_tail_bytes,
            wal_path.display()
        );
    }
    let mut last_remote_usdt_ticks: Option<i64> = None;
    let mut last_uni_mmr_drift_bps: Option<i64> = None;
    let mut max_abs_uni_mmr_drift_bps: u64 = 0;

    if !recovered.records.is_empty() {
        let outputs = runner
            .replay_records(&recovered.records, &papi_creds)
            .map_err(|err| format!("replay shadow wal: {err}"))?;
        for output in &outputs {
            if let ShadowStepOutput::AccountReconciliation(rec) = output {
                last_remote_usdt_ticks = Some(rec.report.remote_usdt_ticks);
                last_uni_mmr_drift_bps = rec.report.uni_mmr_drift_bps;
                if let Some(drift) = rec.report.uni_mmr_drift_bps {
                    max_abs_uni_mmr_drift_bps = max_abs_uni_mmr_drift_bps.max(drift.unsigned_abs());
                }
            }
        }
        let _ = runner
            .drain_trace_jsonl()
            .map_err(|err| format!("drain replayed trace: {err}"))?;
    }

    let mut wal_seq = recovered.next_seq;
    let mono_base_us = if recovered.records.is_empty() {
        0
    } else {
        runner.engine().now().micros().saturating_add(1)
    };

    let shadow_wal_sink = AsyncWalSink::open(&wal_path, rotating_wal_config())
        .map_err(|err| format!("open shadow wal sink: {err}"))?;
    let trace_sink = AsyncWalSink::open(paths.trace_file(), rotating_wal_config())
        .map_err(|err| format!("open trace sink: {err}"))?;
    let telemetry_sink = AsyncWalSink::open(paths.telemetry_file(), rotating_wal_config())
        .map_err(|err| format!("open telemetry sink: {err}"))?;

    let symbol_set: BTreeSet<Symbol> = cfg.symbols.iter().cloned().collect();
    let mut last_funding_ts: BTreeMap<Symbol, UtcMicros> = BTreeMap::new();
    let mut interest_tracker = MarginInterestTracker::default();
    let mut last_clock_skew_ms = clocks.fapi_skew_ms;
    let mut max_abs_clock_skew_ms = clocks.max_abs_skew_ms;
    let mut last_reconcile_at: Option<Instant> = None;

    let loop_start = Instant::now();
    let mut tick: u64 = 0;

    loop {
        tick = tick.saturating_add(1);

        match probe_server_time(&mut http, &cfg.urls.fapi_base, "/fapi/v1/time") {
            Ok((skew_ms, abs_ms)) => {
                last_clock_skew_ms = skew_ms;
                max_abs_clock_skew_ms = max_abs_clock_skew_ms.max(abs_ms);
            }
            Err(BinanceHttpError::Restricted451 { path }) => {
                return Err(format!(
                    "BLOCKED HTTP 451 restricted jurisdiction on {path}"
                ));
            }
            Err(err) => {
                eprintln!("[WARN tick={tick}] /fapi/v1/time probe failed: {err}");
            }
        }

        let quotes_res = fetch_live_quotes(
            &mut http,
            &cfg.urls,
            &symbol_set,
            &spot_lookup,
            &spot_symbols,
        );
        let funding_map = if tick == 1 || tick.is_multiple_of(FUNDING_REFRESH_TICKS) {
            match fetch_funding_history(&mut http, &cfg.urls.fapi_base, &cfg.symbols, 5) {
                Ok(map) => map,
                Err(BinanceHttpError::Restricted451 { path }) => {
                    return Err(format!(
                        "BLOCKED HTTP 451 restricted jurisdiction on {path}"
                    ));
                }
                Err(err) => {
                    eprintln!("[WARN tick={tick}] fundingRate poll failed: {err}");
                    BTreeMap::new()
                }
            }
        } else {
            BTreeMap::new()
        };

        match quotes_res {
            Ok(quotes) => {
                let mut wrote_market = false;
                for sym in &cfg.symbols {
                    let Some(quote) = quotes.get(sym) else {
                        continue;
                    };
                    let spot_mid = quote.spot_mid()?;
                    let utc_ms = now_utc_ms()?;
                    let book_event = ShadowMarketEvent::BookTicker {
                        symbol: sym.clone(),
                        spot_bid: quote.spot_bid,
                        spot_ask: quote.spot_ask,
                        perp_bid: quote.perp_bid,
                        perp_ask: quote.perp_ask,
                        now: current_mono(mono_base_us, loop_start),
                    };
                    let book_out = runner
                        .on_market_event(book_event.clone(), utc_ms)
                        .map_err(|err| format!("market book event: {err}"))?;
                    append_wal_record(
                        &shadow_wal_sink,
                        &mut wal_seq,
                        &ShadowJournalRecord::MarketEvent {
                            event: book_event,
                            utc_ms,
                        },
                    )?;
                    wrote_market = true;
                    if let Some(alert) = &book_out.alert {
                        deliver_alert(&alerts, &http, alert);
                    }

                    let mark_event = ShadowMarketEvent::MarkPrice {
                        symbol: sym.clone(),
                        spot_mark: spot_mid,
                        perp_mark: quote.mark_price,
                        now: current_mono(mono_base_us, loop_start),
                    };
                    let mark_out = runner
                        .on_market_event(mark_event.clone(), utc_ms)
                        .map_err(|err| format!("market mark event: {err}"))?;
                    append_wal_record(
                        &shadow_wal_sink,
                        &mut wal_seq,
                        &ShadowJournalRecord::MarketEvent {
                            event: mark_event,
                            utc_ms,
                        },
                    )?;
                    if let Some(alert) = &mark_out.alert {
                        deliver_alert(&alerts, &http, alert);
                    }

                    if let Some(stamps) = funding_map.get(sym) {
                        for stamp in stamps {
                            let is_new = last_funding_ts
                                .get(sym)
                                .is_none_or(|prev| stamp.funding_time > *prev);
                            if !is_new {
                                continue;
                            }
                            last_funding_ts.insert(sym.clone(), stamp.funding_time);
                            let funding_event = ShadowMarketEvent::Funding {
                                symbol: sym.clone(),
                                rate: stamp.rate,
                                now: current_mono(mono_base_us, loop_start),
                            };
                            let funding_out = runner
                                .on_market_event(funding_event.clone(), utc_ms)
                                .map_err(|err| format!("market funding event: {err}"))?;
                            append_wal_record(
                                &shadow_wal_sink,
                                &mut wal_seq,
                                &ShadowJournalRecord::MarketEvent {
                                    event: funding_event,
                                    utc_ms,
                                },
                            )?;
                            if let Some(alert) = &funding_out.alert {
                                deliver_alert(&alerts, &http, alert);
                            }
                        }
                    }
                }
                if wrote_market {
                    shadow_wal_sink
                        .flush()
                        .map_err(|err| format!("flush shadow wal: {err}"))?;
                }
            }
            Err(BinanceHttpError::Restricted451 { path }) => {
                return Err(format!(
                    "BLOCKED HTTP 451 restricted jurisdiction on {path}"
                ));
            }
            Err(err) => {
                eprintln!("[WARN tick={tick}] public market poll failed: {err}");
            }
        }

        let should_reconcile = tick == 1
            || last_reconcile_at
                .is_none_or(|t| t.elapsed() >= Duration::from_secs(cfg.reconcile_interval_sec));
        if should_reconcile {
            match fetch_signed_account_bundle(
                &mut http,
                &cfg.urls.papi_base,
                &papi_creds,
                cfg.recv_window_ms,
            ) {
                Ok(bundle) => {
                    interest_tracker.ingest(&bundle.interest_records);
                    let clock =
                        ShadowClock::new(current_mono(mono_base_us, loop_start), now_utc_ms()?);
                    let outcome = runner
                        .on_account_reconciliation(
                            &bundle.account,
                            &bundle.balances,
                            &bundle.positions,
                            clock,
                            &papi_creds,
                        )
                        .map_err(|err| format!("account reconciliation: {err}"))?;
                    append_wal_record(
                        &shadow_wal_sink,
                        &mut wal_seq,
                        &ShadowJournalRecord::AccountReconciliation {
                            account: bundle.account,
                            balances: bundle.balances,
                            positions: bundle.positions,
                            clock,
                        },
                    )?;
                    shadow_wal_sink
                        .flush()
                        .map_err(|err| format!("flush shadow wal: {err}"))?;

                    last_remote_usdt_ticks = Some(outcome.report.remote_usdt_ticks);
                    last_uni_mmr_drift_bps = outcome.report.uni_mmr_drift_bps;
                    if let Some(drift) = outcome.report.uni_mmr_drift_bps {
                        max_abs_uni_mmr_drift_bps =
                            max_abs_uni_mmr_drift_bps.max(drift.unsigned_abs());
                    }
                    last_reconcile_at = Some(Instant::now());

                    if let Some(alert) = &outcome.alert {
                        eprintln!(
                            "[CRITICAL tick={tick}] reconciliation mismatch halted runner (halt_epoch={} cancel_requests_suppressed_readonly={})",
                            outcome.halt_epoch.get(),
                            outcome.cancel_requests.len(),
                        );
                        deliver_alert(&alerts, &http, alert);
                    }
                }
                Err(BinanceHttpError::Restricted451 { path }) => {
                    return Err(format!(
                        "BLOCKED HTTP 451 restricted jurisdiction on {path}"
                    ));
                }
                Err(err) => {
                    eprintln!("[WARN tick={tick}] account reconciliation poll failed: {err}");
                }
            }
        }

        let tick_utc_ms = now_utc_ms()?;
        let tick_clock = ShadowClock::new(current_mono(mono_base_us, loop_start), tick_utc_ms);
        let tick_out = runner
            .on_tick(tick_clock, &papi_creds)
            .map_err(|err| format!("shadow tick: {err}"))?;
        if tick_out.watchdog_triggered {
            append_wal_record(
                &shadow_wal_sink,
                &mut wal_seq,
                &ShadowJournalRecord::Tick { clock: tick_clock },
            )?;
            shadow_wal_sink
                .flush()
                .map_err(|err| format!("flush shadow wal: {err}"))?;
            eprintln!(
                "[CRITICAL tick={tick}] heartbeat watchdog triggered (halt_epoch={} cancel_requests_suppressed_readonly={})",
                tick_out.halt_epoch.get(),
                tick_out.cancel_requests.len(),
            );
            if let Some(alert) = &tick_out.alert {
                deliver_alert(&alerts, &http, alert);
            }
        }

        flush_trace(&mut runner, &trace_sink)?;

        let quotes = cfg
            .symbols
            .iter()
            .filter_map(|sym| {
                runner.quote(sym).map(|q| QuoteStatus {
                    symbol: sym.as_str().to_owned(),
                    spot_bid_ticks: q.spot_bid.ticks(),
                    spot_ask_ticks: q.spot_ask.ticks(),
                    perp_bid_ticks: q.perp_bid.ticks(),
                    perp_ask_ticks: q.perp_ask.ticks(),
                    spot_spread_bps: q.spot_spread_bps,
                    perp_spread_bps: q.perp_spread_bps,
                    entry_basis_bps: q.entry_basis_bps,
                })
            })
            .collect();

        let status = ShadowStatusSnapshot {
            mode: "shadow-readonly",
            tick_count: tick,
            utc_ms: tick_utc_ms,
            http_requests_total: http.requests_total(),
            http_451_count: http.http_451_count(),
            last_clock_skew_ms,
            max_abs_clock_skew_ms,
            reconciliations_clean: runner.reconciliations_clean(),
            reconciliations_mismatched: runner.reconciliations_mismatched(),
            last_uni_mmr_drift_bps,
            max_abs_uni_mmr_drift_bps,
            remote_usdt_ticks: last_remote_usdt_ticks,
            local_usdt_ticks: runner.engine().ledger().state().usdt_balance.0,
            margin_interest_events_seen: interest_tracker.events_seen,
            usdt_interest_charged_ticks: interest_tracker.usdt_charged_ticks,
            risk_mode: format_risk_mode(runner.risk_mode()),
            halt_epoch: runner.halt_epoch().get(),
            quotes,
            wal_next_seq: wal_seq,
        };
        let status_json = serde_json::to_string(&status)
            .map_err(|err| format!("serialize status snapshot: {err}"))?;
        write_atomic(&paths.status_file(), &format!("{status_json}\n"))?;
        telemetry_sink
            .write_line(&status_json)
            .map_err(|err| format!("write telemetry: {err}"))?;
        telemetry_sink
            .flush()
            .map_err(|err| format!("flush telemetry: {err}"))?;
        write_atomic(&paths.heartbeat_file, &format!("{}\n", tick_utc_ms / 1_000))?;

        if let Some(max) = cfg.max_ticks {
            if tick >= max {
                shadow_wal_sink
                    .shutdown()
                    .map_err(|err| format!("shutdown shadow wal: {err}"))?;
                trace_sink
                    .shutdown()
                    .map_err(|err| format!("shutdown trace sink: {err}"))?;
                telemetry_sink
                    .shutdown()
                    .map_err(|err| format!("shutdown telemetry sink: {err}"))?;
                println!(
                    "parangsae-pm-shadow completed ticks={tick} risk_mode={} halt_epoch={} wal_next_seq={wal_seq}",
                    status.risk_mode, status.halt_epoch
                );
                break;
            }
        }
        thread::sleep(Duration::from_secs(cfg.poll_interval_sec));
    }

    Ok(())
}

fn main() -> ExitCode {
    let args: Vec<OsString> = std::env::args_os().skip(1).collect();
    if args.len() == 1 && (args[0] == "--help" || args[0] == "-h") {
        println!("{USAGE}");
        return ExitCode::SUCCESS;
    }
    let mode = match parse_args(args.into_iter()) {
        Ok(parsed) => parsed,
        Err(err) => {
            eprintln!("{err}\n{USAGE}");
            return ExitCode::FAILURE;
        }
    };
    let result = match mode {
        RunMode::ShadowReadOnly(cfg) => run_shadow_readonly(cfg),
        RunMode::CheckPreflight(cfg) => run_check_preflight(cfg),
        RunMode::EmergencyCancelAll(cfg) => run_emergency_cancel_all(cfg),
    };
    match result {
        Ok(()) => ExitCode::SUCCESS,
        Err(err) => {
            eprintln!("parangsae-pm-shadow failed: {err}");
            ExitCode::FAILURE
        }
    }
}
