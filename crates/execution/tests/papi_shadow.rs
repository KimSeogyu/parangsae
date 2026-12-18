//! Tests for pure `/papi/v1` HMAC codec, exact fixed-point parsers,
//! account-to-ledger reconciler, Shadow Live watchdog runner, and alerts.

use std::collections::BTreeMap;

use parangsae_core::pm_universe::{PmSymbolRule, PmUniverse};
use parangsae_core::{Price, Qty, Ratio, Symbol};
use parangsae_execution::papi::{
    decode_shadow_frames, encode_shadow_frame, hmac_sha256_hex, parse_api_restrictions,
    parse_decimal_ticks, parse_margin_interest_history, parse_papi_account, parse_papi_balances,
    parse_papi_um_positions, reconcile_account, sign_cancel_all_margin_open_orders,
    sign_cancel_all_um_open_orders, sign_get_account, sign_get_api_restrictions, sign_get_balance,
    sign_get_margin_interest_history, sign_get_um_position_risk, AlertSeverity, DriftReason,
    PapiAccountStatus, PapiAssetBalance, PapiCodecError, PapiCredentials, PapiMarginInterestRecord,
    PapiMethod, PapiRestrictionError, PmShadowRunner, ReconcileTolerance, ReconciliationVerdict,
    ShadowClock, ShadowConfig, ShadowJournalRecord, ShadowMarketEvent, ShadowRunnerError,
    ShadowStepOutput, ShadowWalError, DEFAULT_HEARTBEAT_TIMEOUT_US, MAX_SHADOW_FRAME_BYTES,
    SHADOW_WAL_END, SHADOW_WAL_MAGIC,
};
use parangsae_execution::pm_carry::{CarryIntent, HedgePolicy, PhaseTag, PmCarryEngine};
use parangsae_execution::Mono;
use parangsae_risk::pm_gate::{PmHaltCause, PmRiskGate, PmRiskLimits, PmRiskMode};
use parangsae_risk::HaltEpoch;
use parangsae_sim::pm_carry::{PmCarryLedger, PmFeeSchedule, PmMarks, PmMmr, PmSymbolSpec};
use parangsae_sim::{Cash, FeeBps};
use serde_json::Value;
use sha2::{Digest, Sha256};

const SCALE_I64: i64 = 100_000_000;
const BASE_UTC_MS: u64 = 1_735_000_000_000;

fn sym(name: &str) -> Symbol {
    Symbol::new(name).unwrap()
}

fn ticks(whole: i64) -> i64 {
    whole * SCALE_I64
}

fn price(whole: i64) -> Price {
    Price::from_ticks(ticks(whole)).unwrap()
}

fn qty_milli(milli: i64) -> Qty {
    Qty::from_ticks(milli * 100_000).unwrap()
}

fn mono_us(us: u64) -> Mono {
    Mono::from_micros(us)
}

fn default_limits() -> PmRiskLimits {
    PmRiskLimits {
        uni_mmr_delever_bps: 25_000,
        uni_mmr_emergency_bps: 18_000,
        drawdown_delever_bps: 400,
        drawdown_emergency_bps: 600,
        max_symbol_weight_bps: 4_000,
        min_usdt_buffer_bps: 1_000,
        max_slice_notional_ticks: ticks(15_000),
    }
}

fn default_tolerance() -> ReconcileTolerance {
    ReconcileTolerance {
        max_usdt_drift_ticks: SCALE_I64,
        max_qty_drift_ticks: 100_000,
        max_mmr_drift_bps: 500,
    }
}

/// Builds a two-symbol (`BTCUSDT`, `ETHUSDT`) engine with 30,000 USDT initial capital.
fn build_engine(open_hedged_btc: bool) -> PmCarryEngine {
    let btc = sym("BTCUSDT");
    let eth = sym("ETHUSDT");
    let whitelist = PmUniverse::default_large_cap_whitelist().unwrap();
    let btc_rule: PmSymbolRule = whitelist.rule(&btc).unwrap().clone();
    let eth_rule: PmSymbolRule = whitelist.rule(&eth).unwrap().clone();

    let specs = BTreeMap::from([
        (
            btc.clone(),
            PmSymbolSpec {
                symbol: btc.clone(),
                collateral_ratio_bps: btc_rule.collateral_ratio_bps,
                maint_margin_bps: btc_rule.maint_margin_bps,
            },
        ),
        (
            eth.clone(),
            PmSymbolSpec {
                symbol: eth.clone(),
                collateral_ratio_bps: eth_rule.collateral_ratio_bps,
                maint_margin_bps: eth_rule.maint_margin_bps,
            },
        ),
    ]);
    let fees = PmFeeSchedule {
        spot_taker_bps: FeeBps(0),
        perp_maker_bps: FeeBps(0),
        perp_taker_bps: FeeBps(0),
        negative_usdt_hourly_rate: Ratio::from_ticks(500),
    };
    let ledger = PmCarryLedger::new(Cash(ticks(30_000)), specs, fees).unwrap();
    let gate = PmRiskGate::new(default_limits(), ticks(30_000)).unwrap();
    let universe = PmUniverse::new([btc_rule, eth_rule]).unwrap();
    let marks: PmMarks = BTreeMap::from([
        (btc.clone(), (price(50_000), price(50_000))),
        (eth.clone(), (price(3_000), price(3_000))),
    ]);
    let slice_caps = BTreeMap::from([(btc.clone(), qty_milli(500)), (eth, qty_milli(5_000))]);
    let mut engine = PmCarryEngine::new(
        HedgePolicy::default(),
        slice_caps,
        ledger,
        gate,
        universe,
        marks,
        mono_us(0),
    )
    .unwrap();

    if open_hedged_btc {
        let prepared = engine
            .prepare_slice(&btc, CarryIntent::OpenCarry, qty_milli(200), price(50_000))
            .unwrap();
        engine.dispatch_slice(prepared).unwrap();
        engine
            .on_perp_fill(&btc, qty_milli(200), price(50_000), Cash(0), mono_us(1_000))
            .unwrap();
        engine
            .on_spot_ioc_report(&btc, qty_milli(200), price(50_000), Cash(0), mono_us(2_000))
            .unwrap();
    }
    engine
}

fn format_ratio_from_bps(bps: u64) -> String {
    format!("{}.{:04}", bps / 10_000, bps % 10_000)
}

#[test]
fn rfc2104_and_binance_official_hmac_sha256_vectors_match() {
    // Official Binance API documentation HMAC-SHA256 example vector.
    let binance_secret = b"NhqPtmdSJYdKjVHjA7PZj4Mge3R5YNiP1e3UZjInClVN65XAbvqqM6A7H5fATj0j";
    let binance_query = b"symbol=LTCBTC&side=BUY&type=LIMIT&timeInForce=GTC&quantity=1&price=0.1&recvWindow=5000&timestamp=1499827319559";
    assert_eq!(
        hmac_sha256_hex(binance_secret, binance_query),
        "c8db56825ae71d6d79447849e617115f4a920fa2acdcab2b053c4b2838bd6b71"
    );

    // RFC 4231 Test Case 1: 20-byte key.
    assert_eq!(
        hmac_sha256_hex(&[0x0bu8; 20], b"Hi There"),
        "b0344c61d8db38535ca8afceaf0bf12b881dc200c9833da726e9376c2e32cff7"
    );

    // RFC 4231 Test Case 2: ASCII key.
    assert_eq!(
        hmac_sha256_hex(b"Jefe", b"what do ya want for nothing?"),
        "5bdcc146bf60754e6a042426089575c75a003f089d2739839dec58b964ec3843"
    );

    // RFC 4231 Test Case 6: 131-byte key (> 64-byte SHA-256 block size).
    assert_eq!(
        hmac_sha256_hex(
            &[0xaau8; 131],
            b"Test Using Larger Than Block-Size Key - Hash Key First"
        ),
        "60e431591ee0b67f0d8a26aacbf5b77f8e0bc6213728c5140546040f0ee37f54"
    );

    // RFC 4231 Test Case 7: 131-byte key and long message.
    assert_eq!(
        hmac_sha256_hex(
            &[0xaau8; 131],
            b"This is a test using a larger than block-size key and a larger than block-size data. The key needs to be hashed before being used by the HMAC algorithm."
        ),
        "9b09ffa71b942fcb27635fbcd5b0e944bfdc63644f0713938a7f51535c3a35e2"
    );
}

#[test]
fn signed_request_builders_cover_all_five_read_and_cancel_endpoints() {
    let creds = PapiCredentials::from_str_pair("FIXTURE_API_KEY", "FIXTURE_SECRET_KEY").unwrap();
    let btc = sym("BTCUSDT");

    let acct = sign_get_account(&creds, 1_700_000_000_000, 5_000).unwrap();
    assert_eq!(acct.method(), PapiMethod::Get);
    assert_eq!(acct.path(), "/papi/v1/account");
    assert_eq!(
        acct.unsigned_query(),
        "recvWindow=5000&timestamp=1700000000000"
    );
    assert_eq!(acct.api_key_header(), ("X-MBX-APIKEY", "FIXTURE_API_KEY"));
    let expected_sig = hmac_sha256_hex(b"FIXTURE_SECRET_KEY", acct.unsigned_query().as_bytes());
    assert_eq!(
        acct.query_with_signature(),
        format!("recvWindow=5000&timestamp=1700000000000&signature={expected_sig}")
    );

    let bal = sign_get_balance(&creds, 1_700_000_000_000, 5_000).unwrap();
    assert_eq!(bal.method(), PapiMethod::Get);
    assert_eq!(bal.path(), "/papi/v1/balance");

    let pos_all = sign_get_um_position_risk(&creds, None, 1_700_000_000_000, 5_000).unwrap();
    assert_eq!(pos_all.method(), PapiMethod::Get);
    assert_eq!(pos_all.path(), "/papi/v1/um/positionRisk");
    assert_eq!(
        pos_all.unsigned_query(),
        "recvWindow=5000&timestamp=1700000000000"
    );

    let pos_btc = sign_get_um_position_risk(&creds, Some(&btc), 1_700_000_000_000, 5_000).unwrap();
    assert_eq!(pos_btc.method(), PapiMethod::Get);
    assert_eq!(pos_btc.path(), "/papi/v1/um/positionRisk");
    assert_eq!(
        pos_btc.unsigned_query(),
        "symbol=BTCUSDT&recvWindow=5000&timestamp=1700000000000"
    );

    let cancel_um = sign_cancel_all_um_open_orders(&creds, &btc, 1_700_000_000_000, 5_000).unwrap();
    assert_eq!(cancel_um.method(), PapiMethod::Delete);
    assert_eq!(cancel_um.path(), "/papi/v1/um/allOpenOrders");
    assert!(cancel_um
        .query_with_signature()
        .starts_with("symbol=BTCUSDT&recvWindow=5000&timestamp=1700000000000&signature="));

    let cancel_margin =
        sign_cancel_all_margin_open_orders(&creds, &btc, 1_700_000_000_000, 5_000).unwrap();
    assert_eq!(cancel_margin.method(), PapiMethod::Delete);
    assert_eq!(cancel_margin.path(), "/papi/v1/margin/allOpenOrders");
    assert!(cancel_margin
        .query_with_signature()
        .starts_with("symbol=BTCUSDT&recvWindow=5000&timestamp=1700000000000&signature="));

    // Boundary rejections.
    assert_eq!(
        PapiCredentials::new("", b"secret").unwrap_err(),
        PapiCodecError::InvalidCredentials
    );
    assert_eq!(
        PapiCredentials::new("bad\r\nkey", b"secret").unwrap_err(),
        PapiCodecError::InvalidCredentials
    );
    assert_eq!(
        PapiCredentials::new("key", b"").unwrap_err(),
        PapiCodecError::InvalidCredentials
    );
    assert_eq!(
        sign_get_account(&creds, 0, 5_000).unwrap_err(),
        PapiCodecError::InvalidTimestamp
    );
    assert_eq!(
        sign_get_account(&creds, 1, 0).unwrap_err(),
        PapiCodecError::InvalidRecvWindow
    );
    assert_eq!(
        sign_get_account(&creds, 1, 60_001).unwrap_err(),
        PapiCodecError::InvalidRecvWindow
    );
}

#[test]
fn credentials_requests_and_alerts_redact_key_and_secret() {
    let sentinel_key = "SENTINEL_API_KEY_99887766";
    let sentinel_secret = "SENTINEL_API_SECRET_11223344";
    let creds = PapiCredentials::from_str_pair(sentinel_key, sentinel_secret).unwrap();

    let creds_dbg = format!("{creds:?}");
    assert_eq!(creds_dbg, "PapiCredentials([redacted])");
    assert!(!creds_dbg.contains(sentinel_key));
    assert!(!creds_dbg.contains(sentinel_secret));

    let req = sign_cancel_all_um_open_orders(&creds, &sym("BTCUSDT"), BASE_UTC_MS, 5_000).unwrap();
    let req_dbg = format!("{req:?}");
    assert!(!req_dbg.contains(sentinel_key));
    assert!(!req_dbg.contains(sentinel_secret));
    assert!(req_dbg.contains("[redacted]"));

    let engine = build_engine(false);
    let config = ShadowConfig::new(default_tolerance(), vec![sym("BTCUSDT"), sym("ETHUSDT")]);
    let mut runner = PmShadowRunner::new(engine, config).unwrap();
    let tick = runner
        .on_tick(
            ShadowClock::new(mono_us(DEFAULT_HEARTBEAT_TIMEOUT_US + 1), BASE_UTC_MS),
            &creds,
        )
        .unwrap();
    let alert = tick.alert.expect("watchdog alert expected");
    let alert_dbg = format!("{alert:?}");
    let tg = alert.to_telegram_json("-1001234567890").unwrap();
    let slack = alert.to_slack_json().unwrap();
    for text in [&alert_dbg, &tg, &slack] {
        assert!(!text.contains(sentinel_key), "API key leaked in: {text}");
        assert!(
            !text.contains(sentinel_secret),
            "API secret leaked in: {text}"
        );
    }
}

#[test]
fn parse_decimal_ticks_handles_boundaries_and_rejects_malformed_inputs() {
    assert_eq!(parse_decimal_ticks("0").unwrap(), 0);
    assert_eq!(parse_decimal_ticks("-0").unwrap(), 0);
    assert_eq!(parse_decimal_ticks("0.00000000").unwrap(), 0);
    assert_eq!(parse_decimal_ticks("-0.00000000").unwrap(), 0);
    assert_eq!(parse_decimal_ticks("0.00000001").unwrap(), 1);
    assert_eq!(parse_decimal_ticks("-0.00000001").unwrap(), -1);
    assert_eq!(
        parse_decimal_ticks("12345.6789").unwrap(),
        1_234_567_890_000
    );
    assert_eq!(parse_decimal_ticks("-500.25").unwrap(), -50_025_000_000);
    assert_eq!(parse_decimal_ticks("00042.5").unwrap(), 4_250_000_000);
    assert_eq!(
        parse_decimal_ticks("92233720368.54775807").unwrap(),
        i64::MAX
    );
    assert_eq!(
        parse_decimal_ticks("-92233720368.54775808").unwrap(),
        i64::MIN
    );

    // >8 fractional digits rejected.
    assert_eq!(
        parse_decimal_ticks("1.000000001"),
        Err(PapiCodecError::ExcessPrecision)
    );
    assert_eq!(
        parse_decimal_ticks("1.000000000"),
        Err(PapiCodecError::ExcessPrecision)
    );
    assert_eq!(
        parse_decimal_ticks("-0.123456789"),
        Err(PapiCodecError::ExcessPrecision)
    );

    // Overflow rejected.
    assert_eq!(
        parse_decimal_ticks("92233720368.54775808"),
        Err(PapiCodecError::DecimalOverflow)
    );
    assert_eq!(
        parse_decimal_ticks("-92233720368.54775809"),
        Err(PapiCodecError::DecimalOverflow)
    );
    assert_eq!(
        parse_decimal_ticks("999999999999999999999999999"),
        Err(PapiCodecError::DecimalOverflow)
    );

    // Empty, NaN, Inf, scientific notation, whitespace, and malformed tokens rejected.
    assert_eq!(parse_decimal_ticks(""), Err(PapiCodecError::EmptyDecimal));
    for bad in [
        " ",
        " 1.0",
        "1.0 ",
        "NaN",
        "nan",
        "Inf",
        "Infinity",
        "-Infinity",
        "1e-5",
        "1E5",
        "+1.0",
        "-",
        ".5",
        "5.",
        "1.2.3",
        "--1",
        "1_000",
    ] {
        assert_eq!(
            parse_decimal_ticks(bad),
            Err(PapiCodecError::InvalidDecimal),
            "expected InvalidDecimal for {bad:?}"
        );
    }
}

#[test]
fn papi_json_parsers_decode_real_binance_wire_fixtures_and_reject_bad_modes() {
    let account_json = r#"{
        "uniMMR": "5167.92171923",
        "accountEquity": "30000.12345678",
        "actualEquity": "29500.00000000",
        "accountInitialMargin": "40.00000000",
        "accountMaintMargin": "40.00000000",
        "accountStatus": "NORMAL",
        "updateTime": 1735000000000
    }"#;
    let account = parse_papi_account(account_json).unwrap();
    assert_eq!(account.uni_mmr_bps, Some(51_679_217));
    assert_eq!(account.account_equity_ticks, 3_000_012_345_678);
    assert_eq!(account.actual_equity_ticks, 2_950_000_000_000);
    assert_eq!(account.total_maint_margin_ticks, 4_000_000_000);
    assert_eq!(account.account_status, PapiAccountStatus::Normal);

    // Empty uniMMR is permitted when maintenance margin is zero, rejected when positive.
    let flat_account = parse_papi_account(
        r#"{
            "uniMMR": "",
            "accountEquity": "30000.0",
            "actualEquity": "30000.0",
            "totalMaintMargin": "0.0",
            "accountStatus": "NORMAL"
        }"#,
    )
    .unwrap();
    assert_eq!(flat_account.uni_mmr_bps, None);
    assert!(parse_papi_account(
        r#"{
            "uniMMR": "",
            "accountEquity": "30000.0",
            "actualEquity": "30000.0",
            "accountMaintMargin": "10.0",
            "accountStatus": "NORMAL"
        }"#,
    )
    .is_err());

    let balances_json = r#"[
        {
            "asset": "USDT",
            "crossMarginFree": "19500.00000000",
            "crossMarginLocked": "500.00000000",
            "crossMarginBorrowed": "0.00000000",
            "crossMarginInterest": "0.00000000",
            "umWalletBalance": "-100.25000000",
            "umUnrealizedPNL": "-12.50000000"
        },
        {
            "asset": "BTC",
            "crossMarginFree": "0.20000000",
            "crossMarginLocked": "0.00000000",
            "umWalletBalance": "0.00000000",
            "umUnrealizedPNL": ""
        }
    ]"#;
    let balances = parse_papi_balances(balances_json).unwrap();
    assert_eq!(balances.len(), 2);
    assert_eq!(
        balances[0].net_usdt_wallet_ticks().unwrap(),
        1_989_975_000_000
    );
    assert_eq!(balances[0].um_unrealized_pnl, -1_250_000_000);
    assert_eq!(balances[1].net_spot_qty_ticks().unwrap(), 20_000_000);
    assert_eq!(balances[1].um_unrealized_pnl, 0);

    let positions_json = r#"[
        {
            "symbol": "BTCUSDT",
            "positionAmt": "-0.20000000",
            "entryPrice": "50000.00000000",
            "markPrice": "50010.00000000",
            "unRealizedProfit": "-2.00000000",
            "positionSide": "BOTH"
        }
    ]"#;
    let positions = parse_papi_um_positions(positions_json).unwrap();
    assert_eq!(positions.len(), 1);
    assert_eq!(positions[0].symbol, sym("BTCUSDT"));
    assert_eq!(positions[0].position_amt, -20_000_000);
    assert_eq!(positions[0].unrealized_profit, -200_000_000);

    // Hedge mode positionSide is rejected.
    let hedge_mode_err = parse_papi_um_positions(
        r#"[{
            "symbol": "BTCUSDT",
            "positionAmt": "-0.2",
            "entryPrice": "50000",
            "markPrice": "50000",
            "unRealizedProfit": "0",
            "positionSide": "SHORT"
        }]"#,
    )
    .unwrap_err();
    assert_eq!(hedge_mode_err, PapiCodecError::UnsupportedPositionSide);
}

#[test]
fn reconciliation_passes_when_active_hedged_portfolio_matches_and_halts_on_drifts() {
    let creds = PapiCredentials::from_str_pair("KEY_RECONCILE", "SECRET_RECONCILE").unwrap();
    let engine = build_engine(true);
    // After opening 0.200 BTC carry at 50,000 USDT (10,000 USDT notional):
    // usdt_balance = 20,000 USDT, BTC spot = 0.200, BTC perp short = 0.200.
    let expected_mmr_bps = match engine.ledger().uni_mmr(engine.marks()).unwrap() {
        PmMmr::RatioBps(bps) => bps,
        PmMmr::NoMarginRequired => panic!("expected active uniMMR"),
    };
    let expected_mmr_str = format_ratio_from_bps(expected_mmr_bps);
    let config = ShadowConfig::new(default_tolerance(), vec![sym("BTCUSDT"), sym("ETHUSDT")]);
    let mut runner = PmShadowRunner::new(engine, config).unwrap();

    // 1. Clean match (including unrelated BNB fee-discount balance).
    let clean_account = parse_papi_account(&format!(
        r#"{{
            "uniMMR": "{expected_mmr_str}",
            "accountEquity": "30000.00000000",
            "actualEquity": "29500.00000000",
            "accountMaintMargin": "40.00000000",
            "accountStatus": "NORMAL"
        }}"#
    ))
    .unwrap();
    let clean_balances = parse_papi_balances(
        r#"[
            {"asset":"USDT","crossMarginFree":"20000.00000000","crossMarginLocked":"0","umWalletBalance":"0","umUnrealizedPNL":"0"},
            {"asset":"BTC","crossMarginFree":"0.20000000","crossMarginLocked":"0","umWalletBalance":"0","umUnrealizedPNL":"0"},
            {"asset":"BNB","crossMarginFree":"1.50000000","crossMarginLocked":"0","umWalletBalance":"0","umUnrealizedPNL":"0"}
        ]"#,
    )
    .unwrap();
    let clean_positions = parse_papi_um_positions(
        r#"[{
            "symbol": "BTCUSDT",
            "positionAmt": "-0.20000000",
            "entryPrice": "50000.00000000",
            "markPrice": "50000.00000000",
            "unRealizedProfit": "0.00000000",
            "positionSide": "BOTH"
        }]"#,
    )
    .unwrap();

    let clean_out = runner
        .on_account_reconciliation(
            &clean_account,
            &clean_balances,
            &clean_positions,
            ShadowClock::new(mono_us(10_000), BASE_UTC_MS),
            &creds,
        )
        .unwrap();
    assert_eq!(clean_out.report.verdict, ReconciliationVerdict::Clean);
    assert_eq!(clean_out.report.usdt_drift_ticks, 0);
    assert_eq!(clean_out.report.uni_mmr_drift_bps, Some(0));
    assert!(clean_out.cancel_requests.is_empty());
    assert!(clean_out.alert.is_none());
    assert_eq!(runner.risk_mode(), PmRiskMode::Normal);
    assert_eq!(runner.halt_epoch(), HaltEpoch::ZERO);
    assert_eq!(runner.reconciliations_clean(), 1);

    // 2. USDT drift (-25 USDT > 1 USDT tolerance) -> ReconciliationMismatch + HaltEpoch bump + 4 cancel-all requests.
    let usdt_drift_balances = parse_papi_balances(
        r#"[
            {"asset":"USDT","crossMarginFree":"19975.00000000","crossMarginLocked":"0","umWalletBalance":"0","umUnrealizedPNL":"0"},
            {"asset":"BTC","crossMarginFree":"0.20000000","crossMarginLocked":"0","umWalletBalance":"0","umUnrealizedPNL":"0"}
        ]"#,
    )
    .unwrap();
    let usdt_out = runner
        .on_account_reconciliation(
            &clean_account,
            &usdt_drift_balances,
            &clean_positions,
            ShadowClock::new(mono_us(20_000), BASE_UTC_MS + 1_000),
            &creds,
        )
        .unwrap();
    assert_eq!(usdt_out.report.usdt_drift_ticks, -ticks(25));
    assert!(matches!(
        &usdt_out.report.verdict,
        ReconciliationVerdict::Mismatch { reasons }
            if reasons.iter().any(|r| matches!(r, DriftReason::UsdtDrift { drift_ticks, .. } if *drift_ticks == -ticks(25)))
    ));
    assert_eq!(
        usdt_out.risk_mode,
        PmRiskMode::Halted(PmHaltCause::ReconciliationMismatch)
    );
    assert_eq!(
        runner.risk_mode(),
        PmRiskMode::Halted(PmHaltCause::ReconciliationMismatch)
    );
    assert_eq!(
        runner.engine().risk_mode(),
        PmRiskMode::Halted(PmHaltCause::ReconciliationMismatch)
    );
    assert_eq!(usdt_out.halt_epoch.get(), 1);
    assert_eq!(runner.halt_epoch().get(), 1);
    assert_eq!(usdt_out.cancel_requests.len(), 4);
    assert_eq!(usdt_out.cancel_requests[0].method(), PapiMethod::Delete);
    assert_eq!(
        usdt_out.cancel_requests[0].path(),
        "/papi/v1/um/allOpenOrders"
    );
    assert!(usdt_out.cancel_requests[0]
        .unsigned_query()
        .starts_with("symbol=BTCUSDT&"));
    assert_eq!(
        usdt_out.cancel_requests[1].path(),
        "/papi/v1/margin/allOpenOrders"
    );
    assert!(usdt_out.cancel_requests[1]
        .unsigned_query()
        .starts_with("symbol=BTCUSDT&"));
    assert_eq!(
        usdt_out.cancel_requests[2].path(),
        "/papi/v1/um/allOpenOrders"
    );
    assert!(usdt_out.cancel_requests[2]
        .unsigned_query()
        .starts_with("symbol=ETHUSDT&"));
    assert_eq!(
        usdt_out.cancel_requests[3].path(),
        "/papi/v1/margin/allOpenOrders"
    );
    assert!(usdt_out.cancel_requests[3]
        .unsigned_query()
        .starts_with("symbol=ETHUSDT&"));
    let alert = usdt_out.alert.expect("mismatch alert expected");
    assert_eq!(alert.severity, AlertSeverity::Critical);
    assert_eq!(alert.code, "RECONCILIATION_MISMATCH");
    assert_eq!(alert.halt_epoch, 1);

    // Operator reset clears the halt while keeping the bumped HaltEpoch.
    runner.operator_reset(mono_us(30_000)).unwrap();
    assert_eq!(runner.risk_mode(), PmRiskMode::Normal);
    assert_eq!(runner.halt_epoch().get(), 1);

    // 3. Spot qty drift (0.190 vs 0.200 BTC) -> SpotQtyDrift + HaltEpoch 1 -> 2.
    let spot_drift_balances = parse_papi_balances(
        r#"[
            {"asset":"USDT","crossMarginFree":"20000.00000000","crossMarginLocked":"0","umWalletBalance":"0","umUnrealizedPNL":"0"},
            {"asset":"BTC","crossMarginFree":"0.19000000","crossMarginLocked":"0","umWalletBalance":"0","umUnrealizedPNL":"0"}
        ]"#,
    )
    .unwrap();
    let spot_out = runner
        .on_account_reconciliation(
            &clean_account,
            &spot_drift_balances,
            &clean_positions,
            ShadowClock::new(mono_us(40_000), BASE_UTC_MS + 2_000),
            &creds,
        )
        .unwrap();
    assert!(matches!(
        &spot_out.report.verdict,
        ReconciliationVerdict::Mismatch { reasons }
            if reasons.iter().any(|r| matches!(r, DriftReason::SpotQtyDrift { symbol, drift_ticks, .. } if *symbol == sym("BTCUSDT") && *drift_ticks == -1_000_000))
    ));
    assert_eq!(
        runner.risk_mode(),
        PmRiskMode::Halted(PmHaltCause::ReconciliationMismatch)
    );
    assert_eq!(
        runner.engine().risk_mode(),
        PmRiskMode::Halted(PmHaltCause::ReconciliationMismatch)
    );
    assert_eq!(runner.halt_epoch().get(), 2);
    assert_eq!(spot_out.cancel_requests.len(), 4);

    // Operator reset before next drift case.
    runner.operator_reset(mono_us(50_000)).unwrap();

    // 4. Perp short drift (remote is +0.200 LONG instead of -0.200 SHORT -> -0.400 drift) + unexpected SOLUSDT position.
    let bad_positions = parse_papi_um_positions(
        r#"[
            {"symbol":"BTCUSDT","positionAmt":"0.20000000","entryPrice":"50000","markPrice":"50000","unRealizedProfit":"0","positionSide":"BOTH"},
            {"symbol":"SOLUSDT","positionAmt":"-5.00000000","entryPrice":"150","markPrice":"150","unRealizedProfit":"0","positionSide":"BOTH"}
        ]"#,
    )
    .unwrap();
    let perp_out = runner
        .on_account_reconciliation(
            &clean_account,
            &clean_balances,
            &bad_positions,
            ShadowClock::new(mono_us(60_000), BASE_UTC_MS + 3_000),
            &creds,
        )
        .unwrap();
    assert!(matches!(
        &perp_out.report.verdict,
        ReconciliationVerdict::Mismatch { reasons }
            if reasons.iter().any(|r| matches!(r, DriftReason::PerpShortQtyDrift { symbol, drift_ticks, .. } if *symbol == sym("BTCUSDT") && *drift_ticks == -40_000_000))
            && reasons.iter().any(|r| matches!(r, DriftReason::UnexpectedRemotePosition { symbol, position_amt_ticks } if *symbol == sym("SOLUSDT") && *position_amt_ticks == -500_000_000))
    ));
    assert_eq!(runner.halt_epoch().get(), 3);

    // 5. Direct reconcile_account check for abnormal account status & uniMMR drift.
    let margin_call_account = parse_papi_account(
        r#"{
            "uniMMR": "1.5000",
            "accountEquity": "30000.0",
            "actualEquity": "29500.0",
            "accountMaintMargin": "40.0",
            "accountStatus": "MARGIN_CALL"
        }"#,
    )
    .unwrap();
    let direct = reconcile_account(
        runner.engine().ledger(),
        runner.engine().marks(),
        &margin_call_account,
        &clean_balances,
        &clean_positions,
        default_tolerance(),
    )
    .unwrap();
    assert!(matches!(
        &direct.verdict,
        ReconciliationVerdict::Mismatch { reasons }
            if reasons.iter().any(|r| matches!(r, DriftReason::AbnormalAccountStatus { status } if status == "MARGIN_CALL"))
            && reasons.iter().any(|r| matches!(r, DriftReason::UniMmrDrift { .. }))
    ));
}

#[test]
fn market_events_refresh_heartbeat_and_15s_watchdog_timeout_emits_cancel_all_and_alerts() {
    let creds = PapiCredentials::from_str_pair("KEY_WATCHDOG", "SECRET_WATCHDOG").unwrap();
    let engine = build_engine(false);
    let btc = sym("BTCUSDT");
    let eth = sym("ETHUSDT");
    let config = ShadowConfig::new(default_tolerance(), vec![btc.clone(), eth.clone()]);
    assert_eq!(config.heartbeat_timeout_us, 15_000_000);
    let mut runner = PmShadowRunner::new(engine, config).unwrap();

    // Public BookTicker refreshes heartbeat and records fixed-point spreads/basis without orders.
    let ticker_out = runner
        .on_market_event(
            ShadowMarketEvent::BookTicker {
                symbol: btc.clone(),
                spot_bid: price(50_000),
                spot_ask: Price::from_ticks(50_005 * SCALE_I64).unwrap(),
                perp_bid: Price::from_ticks(50_055 * SCALE_I64).unwrap(),
                perp_ask: Price::from_ticks(50_060 * SCALE_I64).unwrap(),
                now: mono_us(1_000_000),
            },
            BASE_UTC_MS,
        )
        .unwrap();
    assert_eq!(ticker_out.risk_mode, PmRiskMode::Normal);
    assert!(ticker_out.alert.is_none());
    assert_eq!(runner.last_heartbeat(), mono_us(1_000_000));
    let quote = runner.quote(&btc).unwrap();
    assert_eq!(quote.spot_spread_bps, 1);
    assert_eq!(quote.entry_basis_bps, 9);

    // MarkPrice & Funding also refresh heartbeat.
    runner
        .on_market_event(
            ShadowMarketEvent::MarkPrice {
                symbol: eth.clone(),
                spot_mark: price(3_000),
                perp_mark: price(3_001),
                now: mono_us(2_000_000),
            },
            BASE_UTC_MS + 1_000,
        )
        .unwrap();
    runner
        .on_market_event(
            ShadowMarketEvent::Funding {
                symbol: btc.clone(),
                rate: Ratio::from_ticks(10_000),
                now: mono_us(3_000_000),
            },
            BASE_UTC_MS + 2_000,
        )
        .unwrap();
    assert_eq!(runner.events_processed(), 3);
    assert_eq!(runner.last_heartbeat(), mono_us(3_000_000));

    // At exactly 15s elapsed (3s + 15s = 18s), watchdog has NOT timed out yet.
    let on_edge = runner
        .on_tick(
            ShadowClock::new(mono_us(18_000_000), BASE_UTC_MS + 17_000),
            &creds,
        )
        .unwrap();
    assert!(!on_edge.watchdog_triggered);
    assert_eq!(on_edge.elapsed_since_heartbeat_us, 15_000_000);
    assert!(on_edge.cancel_requests.is_empty());
    assert!(on_edge.alert.is_none());
    assert_eq!(runner.risk_mode(), PmRiskMode::Normal);

    // 1 microsecond past 15s (18_000_001 us) -> watchdog fires!
    let stale = runner
        .on_tick(
            ShadowClock::new(mono_us(18_000_001), BASE_UTC_MS + 17_001),
            &creds,
        )
        .unwrap();
    assert!(stale.watchdog_triggered);
    assert_eq!(stale.elapsed_since_heartbeat_us, 15_000_001);
    assert_eq!(
        stale.risk_mode,
        PmRiskMode::Halted(PmHaltCause::ExternalWatchdog)
    );
    assert_eq!(
        runner.risk_mode(),
        PmRiskMode::Halted(PmHaltCause::ExternalWatchdog)
    );
    assert_eq!(stale.halt_epoch.get(), 1);
    assert_eq!(stale.cancel_requests.len(), 4);

    // Confirm both UM and Margin cancel-all DELETE routes exist for both symbols.
    let routes: Vec<(PapiMethod, &str, bool)> = stale
        .cancel_requests
        .iter()
        .map(|req| {
            (
                req.method(),
                req.path(),
                req.query_with_signature().contains("&signature="),
            )
        })
        .collect();
    assert_eq!(
        routes,
        vec![
            (PapiMethod::Delete, "/papi/v1/um/allOpenOrders", true),
            (PapiMethod::Delete, "/papi/v1/margin/allOpenOrders", true),
            (PapiMethod::Delete, "/papi/v1/um/allOpenOrders", true),
            (PapiMethod::Delete, "/papi/v1/margin/allOpenOrders", true),
        ]
    );

    // Verify Telegram & Slack JSON payloads are well-formed and contain alert metadata.
    let alert = stale.alert.expect("watchdog OpsAlert expected");
    assert_eq!(alert.severity, AlertSeverity::Critical);
    assert_eq!(alert.code, "HEARTBEAT_WATCHDOG_TIMEOUT");

    let tg_raw = alert.to_telegram_json("-100999888777").unwrap();
    let tg_json: Value = serde_json::from_str(&tg_raw).unwrap();
    assert_eq!(tg_json["chat_id"], "-100999888777");
    assert_eq!(tg_json["disable_notification"], false);
    let tg_text = tg_json["text"].as_str().unwrap();
    assert!(tg_text.contains("[CRITICAL]"));
    assert!(tg_text.contains("HEARTBEAT_WATCHDOG_TIMEOUT"));
    assert!(tg_text.contains("BTCUSDT,ETHUSDT"));
    assert!(tg_text.contains("halt_epoch=1"));

    let slack_raw = alert.to_slack_json().unwrap();
    let slack_json: Value = serde_json::from_str(&slack_raw).unwrap();
    assert!(slack_json["text"]
        .as_str()
        .unwrap()
        .contains("PM shadow heartbeat watchdog triggered"));
    assert_eq!(slack_json["blocks"].as_array().unwrap().len(), 2);
    assert!(slack_json["blocks"][1]["text"]["text"]
        .as_str()
        .unwrap()
        .contains("HEARTBEAT_WATCHDOG_TIMEOUT"));

    // Empty chat_id rejected.
    assert_eq!(
        alert.to_telegram_json("").unwrap_err(),
        ShadowRunnerError::InvalidAlertTarget
    );
}

fn format_ticks_8dp(value: i64) -> String {
    let neg = value < 0;
    let abs = value.unsigned_abs();
    let whole = abs / 100_000_000;
    let frac = abs % 100_000_000;
    if neg {
        format!("-{whole}.{frac:08}")
    } else {
        format!("{whole}.{frac:08}")
    }
}

fn build_raw_wal_frame(seq: u64, payload: &[u8]) -> Vec<u8> {
    let payload_len = u32::try_from(payload.len()).unwrap();
    let mut frame = Vec::with_capacity(52 + payload.len());
    frame.extend_from_slice(SHADOW_WAL_MAGIC);
    frame.extend_from_slice(&seq.to_le_bytes());
    frame.extend_from_slice(&payload_len.to_le_bytes());
    frame.extend_from_slice(payload);
    let digest = Sha256::digest(&frame);
    frame.extend_from_slice(&digest);
    frame.extend_from_slice(SHADOW_WAL_END);
    frame
}

#[test]
fn reconciliation_mismatch_latches_engine_directly_and_cancels_resting_maker() {
    let creds = PapiCredentials::from_str_pair("KEY_DIRECT_HALT", "SECRET_DIRECT_HALT").unwrap();
    let btc = sym("BTCUSDT");
    let eth = sym("ETHUSDT");
    let mut engine = build_engine(false);
    let prepared = engine
        .prepare_slice(&btc, CarryIntent::OpenCarry, qty_milli(100), price(50_000))
        .unwrap();
    engine.dispatch_slice(prepared).unwrap();
    assert_eq!(
        engine.phase(&btc).unwrap().tag(),
        PhaseTag::PerpMakerWorking
    );

    let config = ShadowConfig::new(default_tolerance(), vec![btc.clone(), eth]);
    let mut runner = PmShadowRunner::new(engine, config).unwrap();

    let account = parse_papi_account(
        r#"{
            "uniMMR": "",
            "accountEquity": "29500.00000000",
            "actualEquity": "29500.00000000",
            "accountMaintMargin": "0.00000000",
            "accountStatus": "NORMAL"
        }"#,
    )
    .unwrap();
    let drifted_balances = parse_papi_balances(
        r#"[
            {"asset":"USDT","crossMarginFree":"29500.00000000","crossMarginLocked":"0","umWalletBalance":"0","umUnrealizedPNL":"0"}
        ]"#,
    )
    .unwrap();

    let out = runner
        .on_account_reconciliation(
            &account,
            &drifted_balances,
            &[],
            ShadowClock::new(mono_us(5_000), BASE_UTC_MS),
            &creds,
        )
        .unwrap();

    assert_eq!(
        out.risk_mode,
        PmRiskMode::Halted(PmHaltCause::ReconciliationMismatch)
    );
    assert_eq!(
        runner.risk_mode(),
        PmRiskMode::Halted(PmHaltCause::ReconciliationMismatch)
    );
    assert_eq!(
        runner.engine().risk_mode(),
        PmRiskMode::Halted(PmHaltCause::ReconciliationMismatch)
    );
    assert_eq!(runner.engine().halt_epoch().get(), 1);
    assert_eq!(
        runner.engine().phase(&btc).unwrap().tag(),
        PhaseTag::Canceled
    );
    assert_eq!(out.cancel_requests.len(), 4);
}

#[test]
fn shadow_wal_round_trips_all_record_variants_with_exact_wire_format() {
    let btc = sym("BTCUSDT");
    let eth = sym("ETHUSDT");
    let account = parse_papi_account(
        r#"{
            "uniMMR": "250.0000",
            "accountEquity": "30000.00000000",
            "actualEquity": "29500.00000000",
            "accountMaintMargin": "40.00000000",
            "accountStatus": "NORMAL"
        }"#,
    )
    .unwrap();
    let balances = parse_papi_balances(
        r#"[
            {"asset":"USDT","crossMarginFree":"20000.00000000","crossMarginLocked":"0","umWalletBalance":"0","umUnrealizedPNL":"0"},
            {"asset":"BTC","crossMarginFree":"0.20000000","crossMarginLocked":"0","umWalletBalance":"0","umUnrealizedPNL":"0"}
        ]"#,
    )
    .unwrap();
    let positions = parse_papi_um_positions(
        r#"[{
            "symbol": "BTCUSDT",
            "positionAmt": "-0.20000000",
            "entryPrice": "50000.00000000",
            "markPrice": "50000.00000000",
            "unRealizedProfit": "0.00000000",
            "positionSide": "BOTH"
        }]"#,
    )
    .unwrap();

    let records = vec![
        ShadowJournalRecord::MarketEvent {
            event: ShadowMarketEvent::BookTicker {
                symbol: btc.clone(),
                spot_bid: price(50_000),
                spot_ask: price(50_005),
                perp_bid: price(50_055),
                perp_ask: price(50_060),
                now: mono_us(100_000),
            },
            utc_ms: BASE_UTC_MS,
        },
        ShadowJournalRecord::MarketEvent {
            event: ShadowMarketEvent::MarkPrice {
                symbol: eth,
                spot_mark: price(3_000),
                perp_mark: price(3_002),
                now: mono_us(200_000),
            },
            utc_ms: BASE_UTC_MS + 100,
        },
        ShadowJournalRecord::MarketEvent {
            event: ShadowMarketEvent::Funding {
                symbol: btc,
                rate: Ratio::from_ticks(10_000),
                now: mono_us(300_000),
            },
            utc_ms: BASE_UTC_MS + 200,
        },
        ShadowJournalRecord::AccountReconciliation {
            account,
            balances,
            positions,
            clock: ShadowClock::new(mono_us(400_000), BASE_UTC_MS + 300),
        },
        ShadowJournalRecord::Heartbeat {
            now: mono_us(500_000),
        },
        ShadowJournalRecord::Tick {
            clock: ShadowClock::new(mono_us(600_000), BASE_UTC_MS + 500),
        },
        ShadowJournalRecord::OperatorReset {
            now: mono_us(700_000),
        },
    ];

    // Empty WAL decodes cleanly to zero records and offset 0.
    assert_eq!(decode_shadow_frames(&[]).unwrap(), (Vec::new(), 0));

    // Verify exact binary layout and byte-for-byte determinism on frame 0.
    let frame0_a = encode_shadow_frame(0, &records[0]).unwrap();
    let frame0_b = encode_shadow_frame(0, &records[0]).unwrap();
    assert_eq!(frame0_a, frame0_b);
    assert_eq!(&frame0_a[0..4], b"PMS1");
    assert_eq!(&frame0_a[4..12], &0u64.to_le_bytes());
    let payload_len =
        usize::try_from(u32::from_le_bytes(frame0_a[12..16].try_into().unwrap())).unwrap();
    assert_eq!(frame0_a.len(), 16 + payload_len + 32 + 4);
    let expected_checksum = Sha256::digest(&frame0_a[..16 + payload_len]);
    assert_eq!(
        &frame0_a[16 + payload_len..16 + payload_len + 32],
        expected_checksum.as_slice()
    );
    assert_eq!(&frame0_a[frame0_a.len() - 4..], b"DONE");

    let mut wal = Vec::new();
    for (seq, record) in records.iter().enumerate() {
        let frame = encode_shadow_frame(u64::try_from(seq).unwrap(), record).unwrap();
        wal.extend_from_slice(&frame);
    }

    let (decoded, valid_bytes) = decode_shadow_frames(&wal).unwrap();
    assert_eq!(decoded, records);
    assert_eq!(valid_bytes, wal.len());

    // Enforce MAX_SHADOW_FRAME_BYTES on encode and decode.
    let huge_balances: Vec<PapiAssetBalance> = (0..10_000)
        .map(|i| PapiAssetBalance {
            asset: format!("ASSET{i:05}"),
            cross_margin_free: 1,
            cross_margin_locked: 0,
            cross_margin_borrowed: 0,
            cross_margin_interest: 0,
            um_wallet_balance: 0,
            um_unrealized_pnl: 0,
        })
        .collect();
    let huge_record = ShadowJournalRecord::AccountReconciliation {
        account: parse_papi_account(
            r#"{
                "uniMMR": "",
                "accountEquity": "1.0",
                "actualEquity": "1.0",
                "accountMaintMargin": "0.0",
                "accountStatus": "NORMAL"
            }"#,
        )
        .unwrap(),
        balances: huge_balances,
        positions: Vec::new(),
        clock: ShadowClock::new(mono_us(1), BASE_UTC_MS),
    };
    assert!(matches!(
        encode_shadow_frame(0, &huge_record),
        Err(ShadowWalError::FrameTooLarge { actual, max })
            if actual > MAX_SHADOW_FRAME_BYTES && max == MAX_SHADOW_FRAME_BYTES
    ));

    let mut oversized_header = Vec::with_capacity(20);
    oversized_header.extend_from_slice(SHADOW_WAL_MAGIC);
    oversized_header.extend_from_slice(&0u64.to_le_bytes());
    oversized_header
        .extend_from_slice(&u32::try_from(MAX_SHADOW_FRAME_BYTES).unwrap().to_le_bytes());
    oversized_header.extend_from_slice(b"xxxx");
    assert!(matches!(
        decode_shadow_frames(&oversized_header),
        Err(ShadowWalError::Corrupt { seq: 0, .. })
    ));
}

#[test]
fn shadow_wal_recovers_torn_trailing_frame_at_every_byte_boundary_and_rejects_trailing_garbage() {
    let r0 = ShadowJournalRecord::Heartbeat {
        now: mono_us(1_000),
    };
    let r1 = ShadowJournalRecord::Tick {
        clock: ShadowClock::new(mono_us(2_000), BASE_UTC_MS + 1),
    };
    let r2 = ShadowJournalRecord::OperatorReset {
        now: mono_us(3_000),
    };

    let f0 = encode_shadow_frame(0, &r0).unwrap();
    let f1 = encode_shadow_frame(1, &r1).unwrap();
    let f2 = encode_shadow_frame(2, &r2).unwrap();
    let valid_prefix_len = f0.len() + f1.len();

    let mut full = Vec::with_capacity(valid_prefix_len + f2.len());
    full.extend_from_slice(&f0);
    full.extend_from_slice(&f1);
    full.extend_from_slice(&f2);

    // Every incomplete truncation of the trailing frame drops only frame 2 and returns exact offset.
    for cut in 1..f2.len() {
        let torn = &full[..valid_prefix_len + cut];
        let (decoded, valid_bytes) = decode_shadow_frames(torn)
            .unwrap_or_else(|err| panic!("cut={cut} should recover torn tail, got {err}"));
        assert_eq!(decoded, vec![r0.clone(), r1.clone()], "cut={cut}");
        assert_eq!(valid_bytes, valid_prefix_len, "cut={cut}");
    }

    // Truncating to valid_bytes and appending a replacement seq=2 frame succeeds cleanly.
    let mut repaired = full[..valid_prefix_len + 17].to_vec();
    let (_, valid_bytes) = decode_shadow_frames(&repaired).unwrap();
    repaired.truncate(valid_bytes);
    let r2_new = ShadowJournalRecord::Heartbeat {
        now: mono_us(4_000),
    };
    repaired.extend_from_slice(&encode_shadow_frame(2, &r2_new).unwrap());
    let (decoded, end_offset) = decode_shadow_frames(&repaired).unwrap();
    assert_eq!(decoded, vec![r0, r1, r2_new]);
    assert_eq!(end_offset, repaired.len());

    // Arbitrary non-magic trailing garbage after valid frames is Corrupt, never silently dropped.
    for garbage in [
        b"X".as_slice(),
        b"PMX1".as_slice(),
        b"GARBAGE_BYTES".as_slice(),
    ] {
        let mut with_garbage = full[..valid_prefix_len].to_vec();
        with_garbage.extend_from_slice(garbage);
        assert!(
            matches!(
                decode_shadow_frames(&with_garbage),
                Err(ShadowWalError::Corrupt { seq: 2, .. })
            ),
            "expected Corrupt for trailing garbage {garbage:?}"
        );
    }
}

#[test]
fn shadow_wal_rejects_bit_flip_corruption_bad_json_and_out_of_sequence_frames() {
    let r0 = ShadowJournalRecord::Heartbeat {
        now: mono_us(1_000),
    };
    let r1 = ShadowJournalRecord::MarketEvent {
        event: ShadowMarketEvent::Funding {
            symbol: sym("BTCUSDT"),
            rate: Ratio::from_ticks(12_500),
            now: mono_us(2_000),
        },
        utc_ms: BASE_UTC_MS + 10,
    };
    let r2 = ShadowJournalRecord::Tick {
        clock: ShadowClock::new(mono_us(3_000), BASE_UTC_MS + 20),
    };

    let f0 = encode_shadow_frame(0, &r0).unwrap();
    let f1 = encode_shadow_frame(1, &r1).unwrap();
    let f2 = encode_shadow_frame(2, &r2).unwrap();

    let mut valid_stream = Vec::with_capacity(f0.len() + f1.len() + f2.len());
    valid_stream.extend_from_slice(&f0);
    valid_stream.extend_from_slice(&f1);
    valid_stream.extend_from_slice(&f2);

    let f1_start = f0.len();
    let f1_end = f1_start + f1.len();

    // Mid-stream bit-flips in magic, payload, checksum, and end sentinel must all fail at seq=1.
    for (label, index) in [
        ("magic", f1_start),
        ("payload", f1_start + 20),
        ("checksum", f1_end - 10),
        ("end_sentinel", f1_end - 1),
    ] {
        let mut corrupted = valid_stream.clone();
        corrupted[index] ^= 0x01;
        assert!(
            matches!(
                decode_shadow_frames(&corrupted),
                Err(ShadowWalError::Corrupt { seq: 1, .. })
            ),
            "expected Corrupt(seq=1) for {label} flip at byte {index}"
        );
    }

    // Valid framing + checksum over corrupt JSON syntax is rejected.
    let bad_json_frame = build_raw_wal_frame(0, br#"{"kind":"heartbeat","now_us":not_json}"#);
    assert!(matches!(
        decode_shadow_frames(&bad_json_frame),
        Err(ShadowWalError::Corrupt { seq: 0, .. })
    ));

    // Valid framing + checksum + valid JSON syntax, but invalid negative Price ticks is rejected.
    let invalid_domain_frame = build_raw_wal_frame(
        0,
        br#"{"kind":"market_event","event":{"event_type":"mark_price","symbol":"BTCUSDT","spot_mark_ticks":-1,"perp_mark_ticks":100,"now_us":1},"utc_ms":1}"#,
    );
    assert!(matches!(
        decode_shadow_frames(&invalid_domain_frame),
        Err(ShadowWalError::Corrupt { seq: 0, .. })
    ));

    // Out-of-sequence: starting at seq=1 instead of 0.
    let start_at_one = encode_shadow_frame(1, &r0).unwrap();
    assert!(matches!(
        decode_shadow_frames(&start_at_one),
        Err(ShadowWalError::Corrupt { seq: 0, .. })
    ));

    // Out-of-sequence: gap (0 -> 2).
    let mut gap = f0.clone();
    gap.extend_from_slice(&f2);
    assert!(matches!(
        decode_shadow_frames(&gap),
        Err(ShadowWalError::Corrupt { seq: 1, .. })
    ));

    // Out-of-sequence: duplicate (0 -> 0).
    let mut dup = f0.clone();
    dup.extend_from_slice(&f0);
    assert!(matches!(
        decode_shadow_frames(&dup),
        Err(ShadowWalError::Corrupt { seq: 1, .. })
    ));
}

#[test]
fn shadow_wal_crash_restart_replay_produces_identical_ledger_and_halt_epoch() {
    let sentinel_key = "WAL_RECOVERY_KEY_776655";
    let sentinel_secret = "WAL_RECOVERY_SECRET_443322";
    let creds = PapiCredentials::from_str_pair(sentinel_key, sentinel_secret).unwrap();
    let btc = sym("BTCUSDT");
    let eth = sym("ETHUSDT");
    let config = ShadowConfig::new(default_tolerance(), vec![btc.clone(), eth.clone()]);

    let mut live_runner = PmShadowRunner::new(build_engine(true), config.clone()).unwrap();
    let mut journal_records = Vec::new();
    let mut live_outputs = Vec::new();

    // Step 0: BookTicker updates shadow quote and heartbeat.
    let r0 = ShadowJournalRecord::MarketEvent {
        event: ShadowMarketEvent::BookTicker {
            symbol: btc.clone(),
            spot_bid: price(50_000),
            spot_ask: price(50_005),
            perp_bid: price(50_050),
            perp_ask: price(50_055),
            now: mono_us(1_000_000),
        },
        utc_ms: BASE_UTC_MS,
    };
    if let ShadowJournalRecord::MarketEvent { ref event, utc_ms } = r0 {
        live_outputs.push(ShadowStepOutput::MarketEvent(
            live_runner.on_market_event(event.clone(), utc_ms).unwrap(),
        ));
    }
    journal_records.push(r0);

    // Step 1: MarkPrice updates BTC marks slightly.
    let r1 = ShadowJournalRecord::MarketEvent {
        event: ShadowMarketEvent::MarkPrice {
            symbol: btc.clone(),
            spot_mark: price(50_100),
            perp_mark: price(50_100),
            now: mono_us(2_000_000),
        },
        utc_ms: BASE_UTC_MS + 1_000,
    };
    if let ShadowJournalRecord::MarketEvent { ref event, utc_ms } = r1 {
        live_outputs.push(ShadowStepOutput::MarketEvent(
            live_runner.on_market_event(event.clone(), utc_ms).unwrap(),
        ));
    }
    journal_records.push(r1);

    // Step 2: Funding settles on the 0.200 BTC short, changing PmCarryLedger usdt_balance & funding_net.
    let r2 = ShadowJournalRecord::MarketEvent {
        event: ShadowMarketEvent::Funding {
            symbol: btc.clone(),
            rate: Ratio::from_ticks(100_000), // 0.001 (10 bps) -> +10.02 USDT
            now: mono_us(3_000_000),
        },
        utc_ms: BASE_UTC_MS + 2_000,
    };
    if let ShadowJournalRecord::MarketEvent { ref event, utc_ms } = r2 {
        live_outputs.push(ShadowStepOutput::MarketEvent(
            live_runner.on_market_event(event.clone(), utc_ms).unwrap(),
        ));
    }
    journal_records.push(r2);
    assert!(live_runner.engine().ledger().state().usdt_balance.0 > ticks(20_000));

    // Step 3: Clean reconciliation matching post-funding ledger and post-mark uniMMR.
    let live_usdt_str = format_ticks_8dp(live_runner.engine().ledger().state().usdt_balance.0);
    let live_mmr_bps = match live_runner
        .engine()
        .ledger()
        .uni_mmr(live_runner.engine().marks())
        .unwrap()
    {
        PmMmr::RatioBps(bps) => bps,
        PmMmr::NoMarginRequired => panic!("expected active uniMMR"),
    };
    let clean_account = parse_papi_account(&format!(
        r#"{{
            "uniMMR": "{}",
            "accountEquity": "30010.00000000",
            "actualEquity": "29500.00000000",
            "accountMaintMargin": "40.08000000",
            "accountStatus": "NORMAL"
        }}"#,
        format_ratio_from_bps(live_mmr_bps)
    ))
    .unwrap();
    let clean_balances = parse_papi_balances(&format!(
        r#"[
            {{"asset":"USDT","crossMarginFree":"{live_usdt_str}","crossMarginLocked":"0","umWalletBalance":"0","umUnrealizedPNL":"0"}},
            {{"asset":"BTC","crossMarginFree":"0.20000000","crossMarginLocked":"0","umWalletBalance":"0","umUnrealizedPNL":"0"}}
        ]"#
    ))
    .unwrap();
    let clean_positions = parse_papi_um_positions(
        r#"[{
            "symbol": "BTCUSDT",
            "positionAmt": "-0.20000000",
            "entryPrice": "50000.00000000",
            "markPrice": "50100.00000000",
            "unRealizedProfit": "-20.00000000",
            "positionSide": "BOTH"
        }]"#,
    )
    .unwrap();
    let r3 = ShadowJournalRecord::AccountReconciliation {
        account: clean_account.clone(),
        balances: clean_balances,
        positions: clean_positions.clone(),
        clock: ShadowClock::new(mono_us(4_000_000), BASE_UTC_MS + 3_000),
    };
    if let ShadowJournalRecord::AccountReconciliation {
        ref account,
        ref balances,
        ref positions,
        clock,
    } = r3
    {
        let outcome = live_runner
            .on_account_reconciliation(account, balances, positions, clock, &creds)
            .unwrap();
        assert_eq!(outcome.report.verdict, ReconciliationVerdict::Clean);
        live_outputs.push(ShadowStepOutput::AccountReconciliation(outcome));
    }
    journal_records.push(r3);

    // Step 4: Explicit heartbeat.
    let r4 = ShadowJournalRecord::Heartbeat {
        now: mono_us(5_000_000),
    };
    live_runner.record_heartbeat(mono_us(5_000_000)).unwrap();
    live_outputs.push(ShadowStepOutput::Heartbeat);
    journal_records.push(r4);

    // Step 5: Healthy tick well within the 15s timeout.
    let r5 = ShadowJournalRecord::Tick {
        clock: ShadowClock::new(mono_us(10_000_000), BASE_UTC_MS + 9_000),
    };
    live_outputs.push(ShadowStepOutput::Tick(
        live_runner
            .on_tick(
                ShadowClock::new(mono_us(10_000_000), BASE_UTC_MS + 9_000),
                &creds,
            )
            .unwrap(),
    ));
    journal_records.push(r5);

    // Step 6: Reconciliation mismatch directly latches ReconciliationMismatch on engine (HaltEpoch 0 -> 1).
    let drifted_balances = parse_papi_balances(
        r#"[
            {"asset":"USDT","crossMarginFree":"19900.00000000","crossMarginLocked":"0","umWalletBalance":"0","umUnrealizedPNL":"0"},
            {"asset":"BTC","crossMarginFree":"0.20000000","crossMarginLocked":"0","umWalletBalance":"0","umUnrealizedPNL":"0"}
        ]"#,
    )
    .unwrap();
    let r6 = ShadowJournalRecord::AccountReconciliation {
        account: clean_account,
        balances: drifted_balances,
        positions: clean_positions,
        clock: ShadowClock::new(mono_us(11_000_000), BASE_UTC_MS + 10_000),
    };
    if let ShadowJournalRecord::AccountReconciliation {
        ref account,
        ref balances,
        ref positions,
        clock,
    } = r6
    {
        let outcome = live_runner
            .on_account_reconciliation(account, balances, positions, clock, &creds)
            .unwrap();
        assert_eq!(
            live_runner.engine().risk_mode(),
            PmRiskMode::Halted(PmHaltCause::ReconciliationMismatch)
        );
        assert_eq!(live_runner.halt_epoch().get(), 1);
        live_outputs.push(ShadowStepOutput::AccountReconciliation(outcome));
    }
    journal_records.push(r6);

    // Step 7: OperatorReset clears the halt while keeping HaltEpoch == 1.
    let r7 = ShadowJournalRecord::OperatorReset {
        now: mono_us(12_000_000),
    };
    live_runner.operator_reset(mono_us(12_000_000)).unwrap();
    live_outputs.push(ShadowStepOutput::OperatorReset);
    journal_records.push(r7);

    // Step 8: Stale tick (>15s after reset) triggers watchdog (HaltEpoch 1 -> 2).
    let r8 = ShadowJournalRecord::Tick {
        clock: ShadowClock::new(
            mono_us(12_000_000 + DEFAULT_HEARTBEAT_TIMEOUT_US + 1),
            BASE_UTC_MS + 30_000,
        ),
    };
    if let ShadowJournalRecord::Tick { clock } = r8 {
        let outcome = live_runner.on_tick(clock, &creds).unwrap();
        assert!(outcome.watchdog_triggered);
        assert_eq!(
            live_runner.engine().risk_mode(),
            PmRiskMode::Halted(PmHaltCause::ExternalWatchdog)
        );
        assert_eq!(live_runner.halt_epoch().get(), 2);
        live_outputs.push(ShadowStepOutput::Tick(outcome));
    }
    journal_records.push(r8);

    // Serialize all 9 records to WAL bytes, then append a simulated torn 10th frame from a crash.
    let mut wal_bytes = Vec::new();
    for (seq, record) in journal_records.iter().enumerate() {
        wal_bytes
            .extend_from_slice(&encode_shadow_frame(u64::try_from(seq).unwrap(), record).unwrap());
    }
    let committed_len = wal_bytes.len();

    // Confirm no API credentials ever appear in persisted WAL bytes.
    let wal_text = String::from_utf8_lossy(&wal_bytes);
    assert!(!wal_text.contains(sentinel_key));
    assert!(!wal_text.contains(sentinel_secret));

    let torn_tail = encode_shadow_frame(
        u64::try_from(journal_records.len()).unwrap(),
        &ShadowJournalRecord::Heartbeat {
            now: mono_us(99_000_000),
        },
    )
    .unwrap();
    wal_bytes.extend_from_slice(&torn_tail[..torn_tail.len() / 2]);

    // Simulate process restart: decode WAL, verify exact truncation offset, and replay onto fresh runner.
    let (recovered_records, valid_bytes) = decode_shadow_frames(&wal_bytes).unwrap();
    assert_eq!(valid_bytes, committed_len);
    assert_eq!(recovered_records, journal_records);

    let mut recovered_runner = PmShadowRunner::new(build_engine(true), config).unwrap();
    let recovered_outputs = recovered_runner
        .replay_records(&recovered_records, &creds)
        .unwrap();

    // Every step output, ledger state, marks, risk mode, halt epoch, quote, counters, and trace match identically.
    assert_eq!(recovered_outputs, live_outputs);
    assert_eq!(
        recovered_runner.engine().ledger().state(),
        live_runner.engine().ledger().state()
    );
    assert_eq!(
        recovered_runner.engine().marks(),
        live_runner.engine().marks()
    );
    assert_eq!(
        recovered_runner.engine().risk_mode(),
        live_runner.engine().risk_mode()
    );
    assert_eq!(recovered_runner.risk_mode(), live_runner.risk_mode());
    assert_eq!(recovered_runner.halt_epoch(), live_runner.halt_epoch());
    assert_eq!(recovered_runner.halt_epoch().get(), 2);
    assert_eq!(
        recovered_runner.last_heartbeat(),
        live_runner.last_heartbeat()
    );
    assert_eq!(recovered_runner.quote(&btc), live_runner.quote(&btc));
    assert_eq!(
        recovered_runner.events_processed(),
        live_runner.events_processed()
    );
    assert_eq!(
        recovered_runner.reconciliations_clean(),
        live_runner.reconciliations_clean()
    );
    assert_eq!(
        recovered_runner.reconciliations_mismatched(),
        live_runner.reconciliations_mismatched()
    );
    assert_eq!(
        recovered_runner.engine().export_trace_jsonl().unwrap(),
        live_runner.engine().export_trace_jsonl().unwrap()
    );
}

#[test]
fn mainnet_zero_margin_unimmr_sentinel_normalizes_to_none_and_reconciles_cleanly() {
    // Exact mainnet response shape observed on a flat Standard Portfolio Margin account.
    let account = parse_papi_account(
        r#"{
            "uniMMR": "99999999",
            "accountEquity": "0.0",
            "actualEquity": "0.0",
            "accountMaintMargin": "0.0",
            "accountStatus": "NORMAL"
        }"#,
    )
    .unwrap();
    assert_eq!(account.uni_mmr_bps, None);
    assert_eq!(account.total_maint_margin_ticks, 0);

    // Zero uniMMR with zero maint margin also normalizes to None.
    let zero_mmr = parse_papi_account(
        r#"{
            "uniMMR": "0.0",
            "accountEquity": "0.0",
            "actualEquity": "0.0",
            "accountMaintMargin": "0.0",
            "accountStatus": "NORMAL"
        }"#,
    )
    .unwrap();
    assert_eq!(zero_mmr.uni_mmr_bps, None);

    // Reconciling the normalized flat mainnet snapshot (30,000 USDT flat account with
    // uniMMR == "99999999" and accountMaintMargin == "0.0") against a flat ledger is Clean.
    let flat_funded = parse_papi_account(
        r#"{
            "uniMMR": "99999999",
            "accountEquity": "30000.0",
            "actualEquity": "30000.0",
            "accountMaintMargin": "0.0",
            "accountStatus": "NORMAL"
        }"#,
    )
    .unwrap();
    let flat_balances = parse_papi_balances(
        r#"[
            {"asset":"USDT","crossMarginFree":"30000.0","crossMarginLocked":"0","umWalletBalance":"0","umUnrealizedPNL":"0"}
        ]"#,
    )
    .unwrap();
    let engine = build_engine(false);
    let report = reconcile_account(
        engine.ledger(),
        engine.marks(),
        &flat_funded,
        &flat_balances,
        &[],
        default_tolerance(),
    )
    .unwrap();
    assert_eq!(report.verdict, ReconciliationVerdict::Clean);
    assert_eq!(report.local_uni_mmr_bps, None);
    assert_eq!(report.remote_uni_mmr_bps, None);

    // Conversely, the 99999999 sentinel with non-zero maintenance margin is refused.
    assert_eq!(
        parse_papi_account(
            r#"{
                "uniMMR": "99999999",
                "accountEquity": "30000.0",
                "actualEquity": "29500.0",
                "accountMaintMargin": "40.0",
                "accountStatus": "NORMAL"
            }"#,
        ),
        Err(PapiCodecError::InvalidField("uniMMR"))
    );

    // A finite non-sentinel uniMMR with zero maintenance margin is contradictory and refused.
    assert_eq!(
        parse_papi_account(
            r#"{
                "uniMMR": "5.0",
                "accountEquity": "30000.0",
                "actualEquity": "30000.0",
                "accountMaintMargin": "0.0",
                "accountStatus": "NORMAL"
            }"#,
        ),
        Err(PapiCodecError::InvalidField("uniMMR"))
    );
}

#[test]
fn api_restrictions_guard_refuses_live_trading_and_unsafe_flags_in_shadow_mode() {
    // Observed live PM key shape where Portfolio Margin trading is enabled.
    let pm_trading_enabled = parse_api_restrictions(
        r#"{
            "ipRestrict": true,
            "enableWithdrawals": false,
            "enableInternalTransfer": false,
            "permitsUniversalTransfer": false,
            "enableReading": true,
            "enableFutures": false,
            "enableSpotAndMarginTrading": false,
            "enablePortfolioMarginTrading": true
        }"#,
    )
    .unwrap();
    assert_eq!(
        pm_trading_enabled.assert_shadow_safe(true),
        Err(PapiRestrictionError::TradingEnabledInReadOnlyMode(
            "enablePortfolioMarginTrading"
        ))
    );
    assert_eq!(pm_trading_enabled.assert_shadow_safe(false), Ok(()));

    // Withdrawals are always refused, even when require_read_only is false.
    let with_withdrawals = parse_api_restrictions(
        r#"{
            "ipRestrict": true,
            "enableWithdrawals": true,
            "enableReading": true,
            "enableFutures": false,
            "enableSpotAndMarginTrading": false
        }"#,
    )
    .unwrap();
    assert_eq!(
        with_withdrawals.assert_shadow_safe(false),
        Err(PapiRestrictionError::WithdrawalsEnabled)
    );

    // Unrestricted IP is always refused.
    let no_ip_restrict = parse_api_restrictions(
        r#"{
            "ipRestrict": false,
            "enableWithdrawals": false,
            "enableReading": true,
            "enableFutures": false,
            "enableSpotAndMarginTrading": false
        }"#,
    )
    .unwrap();
    assert_eq!(
        no_ip_restrict.assert_shadow_safe(true),
        Err(PapiRestrictionError::IpRestrictionDisabled)
    );

    // Universal transfer is always refused.
    let transfer_enabled = parse_api_restrictions(
        r#"{
            "ipRestrict": true,
            "enableWithdrawals": false,
            "permitsUniversalTransfer": true,
            "enableReading": true,
            "enableFutures": false,
            "enableSpotAndMarginTrading": false
        }"#,
    )
    .unwrap();
    assert_eq!(
        transfer_enabled.assert_shadow_safe(false),
        Err(PapiRestrictionError::TransferEnabled)
    );

    // Strict read-only IP-restricted key passes Shadow Live guard.
    let clean_read_only = parse_api_restrictions(
        r#"{
            "ipRestrict": true,
            "enableWithdrawals": false,
            "enableInternalTransfer": false,
            "permitsUniversalTransfer": false,
            "enableReading": true,
            "enableFutures": false,
            "enableSpotAndMarginTrading": false,
            "enablePortfolioMarginTrading": false
        }"#,
    )
    .unwrap();
    assert_eq!(clean_read_only.assert_shadow_safe(true), Ok(()));
}

#[test]
fn sign_get_api_restrictions_builds_verified_read_only_request_and_rejects_bad_params() {
    let creds = PapiCredentials::from_str_pair("KEY_RESTRICTIONS", "SECRET_RESTRICTIONS").unwrap();
    let req = sign_get_api_restrictions(&creds, 1_700_000_000_000, 5_000).unwrap();

    assert_eq!(req.method(), PapiMethod::Get);
    assert_eq!(req.path(), "/sapi/v1/account/apiRestrictions");
    assert_eq!(
        req.unsigned_query(),
        "recvWindow=5000&timestamp=1700000000000"
    );
    assert_eq!(req.api_key_header(), ("X-MBX-APIKEY", "KEY_RESTRICTIONS"));
    let expected_sig = hmac_sha256_hex(b"SECRET_RESTRICTIONS", req.unsigned_query().as_bytes());
    assert_eq!(
        req.query_with_signature(),
        format!("recvWindow=5000&timestamp=1700000000000&signature={expected_sig}")
    );
    let dbg = format!("{req:?}");
    assert!(!dbg.contains("KEY_RESTRICTIONS"));
    assert!(!dbg.contains("SECRET_RESTRICTIONS"));

    assert_eq!(
        sign_get_api_restrictions(&creds, 0, 5_000).unwrap_err(),
        PapiCodecError::InvalidTimestamp
    );
    assert_eq!(
        sign_get_api_restrictions(&creds, 1, 0).unwrap_err(),
        PapiCodecError::InvalidRecvWindow
    );
    assert_eq!(
        sign_get_api_restrictions(&creds, 1, 60_001).unwrap_err(),
        PapiCodecError::InvalidRecvWindow
    );
}

#[test]
fn sign_get_margin_interest_history_covers_option_combinations_and_validates_fields() {
    let creds = PapiCredentials::from_str_pair("KEY_INTEREST", "SECRET_INTEREST").unwrap();
    let ts = 1_700_000_000_000u64;
    let rw = 5_000u32;

    let cases = [
        (None, None, None, "recvWindow=5000&timestamp=1700000000000"),
        (
            Some("USDT"),
            None,
            None,
            "asset=USDT&recvWindow=5000&timestamp=1700000000000",
        ),
        (
            None,
            Some(1_699_996_400_000),
            None,
            "startTime=1699996400000&recvWindow=5000&timestamp=1700000000000",
        ),
        (
            None,
            None,
            Some(100),
            "size=100&recvWindow=5000&timestamp=1700000000000",
        ),
        (
            Some("USDT"),
            Some(1_699_996_400_000),
            None,
            "asset=USDT&startTime=1699996400000&recvWindow=5000&timestamp=1700000000000",
        ),
        (
            Some("USDT"),
            None,
            Some(1),
            "asset=USDT&size=1&recvWindow=5000&timestamp=1700000000000",
        ),
        (
            None,
            Some(1_699_996_400_000),
            Some(50),
            "startTime=1699996400000&size=50&recvWindow=5000&timestamp=1700000000000",
        ),
        (
            Some("BTC"),
            Some(1_699_996_400_000),
            Some(25),
            "asset=BTC&startTime=1699996400000&size=25&recvWindow=5000&timestamp=1700000000000",
        ),
    ];

    for (asset, start_time_ms, size, expected_unsigned) in cases {
        let req =
            sign_get_margin_interest_history(&creds, asset, start_time_ms, size, ts, rw).unwrap();
        assert_eq!(req.method(), PapiMethod::Get);
        assert_eq!(req.path(), "/papi/v1/margin/marginInterestHistory");
        assert_eq!(req.unsigned_query(), expected_unsigned);
        let expected_sig = hmac_sha256_hex(b"SECRET_INTEREST", expected_unsigned.as_bytes());
        assert_eq!(
            req.query_with_signature(),
            format!("{expected_unsigned}&signature={expected_sig}")
        );
    }

    for bad_asset in [
        "",
        "usdt",
        "USDT&x=1",
        "BTC-USDT",
        "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
    ] {
        assert_eq!(
            sign_get_margin_interest_history(&creds, Some(bad_asset), None, None, ts, rw)
                .unwrap_err(),
            PapiCodecError::InvalidField("asset")
        );
    }

    for bad_size in [0u16, 101, u16::MAX] {
        assert_eq!(
            sign_get_margin_interest_history(&creds, Some("USDT"), None, Some(bad_size), ts, rw)
                .unwrap_err(),
            PapiCodecError::InvalidField("size")
        );
    }

    assert_eq!(
        sign_get_margin_interest_history(&creds, None, None, None, 0, rw).unwrap_err(),
        PapiCodecError::InvalidTimestamp
    );
    assert_eq!(
        sign_get_margin_interest_history(&creds, None, None, None, ts, 0).unwrap_err(),
        PapiCodecError::InvalidRecvWindow
    );
    assert_eq!(
        sign_get_margin_interest_history(&creds, None, None, None, ts, 60_001).unwrap_err(),
        PapiCodecError::InvalidRecvWindow
    );
}

#[test]
fn parse_margin_interest_history_handles_wrapped_and_array_shapes_and_rejects_invalid_rows() {
    let wrapped_json = r#"{
        "rows": [
            {
                "txId": 1352286576452864727,
                "interestAccruedTime": 1672160400000,
                "asset": "USDT",
                "rawAsset": "USDT",
                "principal": "45.33130000",
                "interest": "0.02499500",
                "interestRate": "0.00010000",
                "type": "ON_BORROW"
            },
            {
                "txId": 1352286576452864728,
                "interestAccruedTime": 1672164000000,
                "asset": "BTC",
                "principal": "0.5",
                "interest": "0.00000001",
                "interestRate": "0"
            }
        ],
        "total": 2
    }"#;
    let wrapped = parse_margin_interest_history(wrapped_json).unwrap();
    assert_eq!(
        wrapped,
        vec![
            PapiMarginInterestRecord {
                tx_id: 1_352_286_576_452_864_727,
                asset: "USDT".to_owned(),
                interest_ticks: 2_499_500,
                interest_rate_ticks: 10_000,
                principal_ticks: 4_533_130_000,
                interest_accrued_time_ms: 1_672_160_400_000,
                interest_type: "ON_BORROW".to_owned(),
            },
            PapiMarginInterestRecord {
                tx_id: 1_352_286_576_452_864_728,
                asset: "BTC".to_owned(),
                interest_ticks: 1,
                interest_rate_ticks: 0,
                principal_ticks: 50_000_000,
                interest_accrued_time_ms: 1_672_164_000_000,
                interest_type: String::new(),
            },
        ]
    );

    let round_trip: Vec<PapiMarginInterestRecord> =
        serde_json::from_str(&serde_json::to_string(&wrapped).unwrap()).unwrap();
    assert_eq!(round_trip, wrapped);

    let array_json = r#"[
        {
            "txId": 42,
            "interestAccruedTime": 1735000000000,
            "asset": "ETH",
            "principal": "1200.12345678",
            "interest": "0.00125",
            "interestRate": "0.000005",
            "type": "PERIODIC"
        }
    ]"#;
    let array = parse_margin_interest_history(array_json).unwrap();
    assert_eq!(
        array,
        vec![PapiMarginInterestRecord {
            tx_id: 42,
            asset: "ETH".to_owned(),
            interest_ticks: 125_000,
            interest_rate_ticks: 500,
            principal_ticks: 120_012_345_678,
            interest_accrued_time_ms: 1_735_000_000_000,
            interest_type: "PERIODIC".to_owned(),
        }]
    );

    assert!(parse_margin_interest_history(r#"{"rows":[]}"#)
        .unwrap()
        .is_empty());
    assert!(parse_margin_interest_history("[]").unwrap().is_empty());

    assert_eq!(
        parse_margin_interest_history(
            r#"[{"txId":1,"interestAccruedTime":1,"asset":"USDT","principal":"10","interest":"-0.01","interestRate":"0.0001"}]"#
        ),
        Err(PapiCodecError::InvalidField("interest"))
    );
    assert_eq!(
        parse_margin_interest_history(
            r#"[{"txId":1,"interestAccruedTime":1,"asset":"USDT","principal":"10","interest":"0.01","interestRate":"-0.0001"}]"#
        ),
        Err(PapiCodecError::InvalidField("interestRate"))
    );
    assert_eq!(
        parse_margin_interest_history(
            r#"[{"txId":1,"interestAccruedTime":1,"asset":"USDT","principal":"-10","interest":"0.01","interestRate":"0.0001"}]"#
        ),
        Err(PapiCodecError::InvalidField("principal"))
    );
    assert_eq!(
        parse_margin_interest_history(
            r#"[{"txId":1,"interestAccruedTime":1,"asset":"USDT","principal":"92233720368.54775808","interest":"0","interestRate":"0"}]"#
        ),
        Err(PapiCodecError::DecimalOverflow)
    );
    assert_eq!(
        parse_margin_interest_history(
            r#"[{"txId":1,"interestAccruedTime":1,"asset":"USDT","principal":"1","interest":"0.000000001","interestRate":"0"}]"#
        ),
        Err(PapiCodecError::ExcessPrecision)
    );
    assert_eq!(
        parse_margin_interest_history(
            r#"[{"txId":1,"interestAccruedTime":1,"asset":"usdt","principal":"1","interest":"0","interestRate":"0"}]"#
        ),
        Err(PapiCodecError::InvalidField("asset"))
    );
    assert_eq!(
        parse_margin_interest_history(
            r#"[{"txId":1,"interestAccruedTime":1,"asset":"","principal":"1","interest":"0","interestRate":"0"}]"#
        ),
        Err(PapiCodecError::InvalidField("asset"))
    );

    for bad_json in [
        "{",
        "{}",
        r#"{"rows":"bad"}"#,
        r#"[{"txId":-1,"interestAccruedTime":1,"asset":"USDT","principal":"1","interest":"0","interestRate":"0"}]"#,
        r#"[{"txId":"1","interestAccruedTime":1,"asset":"USDT","principal":"1","interest":"0","interestRate":"0"}]"#,
        r#"[{"txId":1,"interestAccruedTime":-1,"asset":"USDT","principal":"1","interest":"0","interestRate":"0"}]"#,
    ] {
        assert_eq!(
            parse_margin_interest_history(bad_json),
            Err(PapiCodecError::InvalidJson)
        );
    }

    let oversized = format!("[{}]", " ".repeat(1_048_576));
    assert_eq!(
        parse_margin_interest_history(&oversized),
        Err(PapiCodecError::PayloadTooLarge)
    );
}

#[test]
fn shadow_runner_drain_trace_jsonl_drains_incrementally_with_monotonic_steps() {
    let btc = sym("BTCUSDT");
    let eth = sym("ETHUSDT");
    let engine = build_engine(false);
    let config = ShadowConfig::new(default_tolerance(), vec![btc.clone(), eth.clone()]);
    let mut runner = PmShadowRunner::new(engine, config).unwrap();

    assert_eq!(runner.drain_trace_jsonl().unwrap(), "");

    runner
        .on_market_event(
            ShadowMarketEvent::MarkPrice {
                symbol: btc.clone(),
                spot_mark: price(50_010),
                perp_mark: price(50_020),
                now: mono_us(1_000_000),
            },
            BASE_UTC_MS,
        )
        .unwrap();
    runner
        .on_market_event(
            ShadowMarketEvent::Funding {
                symbol: eth.clone(),
                rate: Ratio::from_ticks(10_000),
                now: mono_us(2_000_000),
            },
            BASE_UTC_MS + 1_000,
        )
        .unwrap();

    let expected_first = runner.engine().export_trace_jsonl().unwrap();
    let first = runner.drain_trace_jsonl().unwrap();
    assert_eq!(first, expected_first);
    assert!(first.ends_with('\n'));
    let first_steps: Vec<u64> = first
        .lines()
        .map(|line| {
            serde_json::from_str::<Value>(line).unwrap()["step"]
                .as_u64()
                .unwrap()
        })
        .collect();
    assert_eq!(first_steps, vec![0, 1]);

    assert_eq!(runner.drain_trace_jsonl().unwrap(), "");
    assert!(runner.engine().trace().is_empty());

    runner.record_heartbeat(mono_us(3_000_000)).unwrap();
    let expected_second = runner.engine().export_trace_jsonl().unwrap();
    let second = runner.drain_trace_jsonl().unwrap();
    assert_eq!(second, expected_second);
    assert!(second.ends_with('\n'));
    let second_steps: Vec<u64> = second
        .lines()
        .map(|line| {
            serde_json::from_str::<Value>(line).unwrap()["step"]
                .as_u64()
                .unwrap()
        })
        .collect();
    assert_eq!(second_steps, vec![2, 3]);

    assert_eq!(runner.drain_trace_jsonl().unwrap(), "");
}
