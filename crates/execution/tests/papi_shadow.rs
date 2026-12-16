//! Tests for pure `/papi/v1` HMAC codec, exact fixed-point parsers,
//! account-to-ledger reconciler, Shadow Live watchdog runner, and alerts.

use std::collections::BTreeMap;

use parangsae_core::pm_universe::{PmSymbolRule, PmUniverse};
use parangsae_core::{Price, Qty, Ratio, Symbol};
use parangsae_execution::papi::{
    hmac_sha256_hex, parse_decimal_ticks, parse_papi_account, parse_papi_balances,
    parse_papi_um_positions, reconcile_account, sign_cancel_all_margin_open_orders,
    sign_cancel_all_um_open_orders, sign_get_account, sign_get_balance, sign_get_um_position_risk,
    AlertSeverity, DriftReason, PapiAccountStatus, PapiCodecError, PapiCredentials, PapiMethod,
    PmShadowRunner, ReconcileTolerance, ReconciliationVerdict, ShadowClock, ShadowConfig,
    ShadowMarketEvent, ShadowRunnerError, DEFAULT_HEARTBEAT_TIMEOUT_US,
};
use parangsae_execution::pm_carry::{CarryIntent, HedgePolicy, PmCarryEngine};
use parangsae_execution::Mono;
use parangsae_risk::pm_gate::{PmHaltCause, PmRiskGate, PmRiskLimits, PmRiskMode};
use parangsae_risk::HaltEpoch;
use parangsae_sim::pm_carry::{PmCarryLedger, PmFeeSchedule, PmMarks, PmMmr, PmSymbolSpec};
use parangsae_sim::{Cash, FeeBps};
use serde_json::Value;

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
