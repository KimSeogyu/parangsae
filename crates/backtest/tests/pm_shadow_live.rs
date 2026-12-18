#![forbid(unsafe_code)]
#![deny(clippy::float_arithmetic)]
#![deny(clippy::cast_precision_loss)]

use std::collections::BTreeMap;
use std::fs;
use std::io::{BufRead, BufReader, Read, Write};
use std::net::{SocketAddr, TcpListener, TcpStream};
use std::path::Path;
use std::process::{Command, Output};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};
use std::thread::{self, JoinHandle};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use parangsae_execution::papi::{decode_shadow_frames, hmac_sha256_hex};
use serde_json::Value;
use tempfile::TempDir;

const TEST_API_KEY: &str = "CANARY_API_KEY_DO_NOT_LEAK_7741";
const TEST_API_SECRET: &str = "CANARY_API_SECRET_DO_NOT_LEAK_9982";
const TEST_TG_TOKEN: &str = "CANARY_TG_TOKEN_DO_NOT_LEAK_5531";
const TEST_TG_CHAT_ID: &str = "987654321";
const TEST_SLACK_SECRET: &str = "CANARY_SLACK_SECRET_DO_NOT_LEAK_3319";

const READONLY_SAFE_RESTRICTIONS: &str = r#"{
    "ipRestrict": true,
    "enableReading": true,
    "enableWithdrawals": false,
    "enableInternalTransfer": false,
    "permitsUniversalTransfer": false,
    "enableSpotAndMarginTrading": false,
    "enableFutures": false,
    "enablePortfolioMarginTrading": false
}"#;

const DRILL_CANCEL_RESTRICTIONS: &str = r#"{
    "ipRestrict": true,
    "enableReading": true,
    "enableWithdrawals": false,
    "enableInternalTransfer": false,
    "permitsUniversalTransfer": false,
    "enableSpotAndMarginTrading": false,
    "enableFutures": false,
    "enablePortfolioMarginTrading": true
}"#;

const EMPTY_ACCOUNT_JSON: &str = r#"{
    "uniMMR": "99999999",
    "accountEquity": "0.0",
    "actualEquity": "0.0",
    "accountMaintMargin": "0.0",
    "accountStatus": "NORMAL"
}"#;

const EMPTY_BALANCE_JSON: &str = r#"[
    {
        "asset": "USDT",
        "crossMarginFree": "0.0",
        "crossMarginLocked": "0.0",
        "crossMarginBorrowed": "0.0",
        "crossMarginInterest": "0.0",
        "umWalletBalance": "0.0",
        "umUnrealizedPNL": "0.0"
    }
]"#;

const SPOT_BOOK_TICKER_JSON: &str = r#"[
    {"symbol": "BTCUSDT", "bidPrice": "60000.00", "askPrice": "60006.00"},
    {"symbol": "ETHUSDT", "bidPrice": "3000.00", "askPrice": "3000.60"}
]"#;

const PERP_BOOK_TICKER_JSON: &str = r#"[
    {"symbol": "BTCUSDT", "bidPrice": "60030.00", "askPrice": "60036.00"},
    {"symbol": "ETHUSDT", "bidPrice": "3003.00", "askPrice": "3003.60"}
]"#;

const PREMIUM_INDEX_JSON: &str = r#"[
    {
        "symbol": "BTCUSDT",
        "markPrice": "60020.00",
        "indexPrice": "60003.00",
        "lastFundingRate": "0.00010000",
        "nextFundingTime": 1800000000000
    },
    {
        "symbol": "ETHUSDT",
        "markPrice": "3002.00",
        "indexPrice": "3000.30",
        "lastFundingRate": "0.00012000",
        "nextFundingTime": 1800000000000
    }
]"#;

#[derive(Clone, Debug)]
struct RecordedRequest {
    method: String,
    path: String,
    query: String,
    api_key_header: Option<String>,
    body: String,
}

#[derive(Clone)]
struct MockBehavior {
    ping_status: u16,
    fapi_time_status: u16,
    spot_time_status: u16,
    fapi_time_offset_ms: i64,
    spot_time_offset_ms: i64,
    api_restrictions_json: String,
    account_json: String,
    balance_json: String,
    position_risk_json: String,
    margin_interest_json: String,
}

impl Default for MockBehavior {
    fn default() -> Self {
        Self {
            ping_status: 200,
            fapi_time_status: 200,
            spot_time_status: 200,
            fapi_time_offset_ms: 0,
            spot_time_offset_ms: 0,
            api_restrictions_json: READONLY_SAFE_RESTRICTIONS.to_owned(),
            account_json: EMPTY_ACCOUNT_JSON.to_owned(),
            balance_json: EMPTY_BALANCE_JSON.to_owned(),
            position_risk_json: "[]".to_owned(),
            margin_interest_json: r#"{"rows":[]}"#.to_owned(),
        }
    }
}

struct MockServer {
    addr: SocketAddr,
    requests: Arc<Mutex<Vec<RecordedRequest>>>,
    stop: Arc<AtomicBool>,
    handle: Option<JoinHandle<()>>,
}

impl MockServer {
    fn start(behavior: MockBehavior) -> Self {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        listener.set_nonblocking(true).unwrap();
        let addr = listener.local_addr().unwrap();
        let requests = Arc::new(Mutex::new(Vec::new()));
        let stop = Arc::new(AtomicBool::new(false));
        let reqs_bg = Arc::clone(&requests);
        let stop_bg = Arc::clone(&stop);

        let handle = thread::spawn(move || {
            while !stop_bg.load(Ordering::Relaxed) {
                match listener.accept() {
                    Ok((stream, _)) => {
                        let _ = stream.set_nonblocking(false);
                        let _ = stream.set_read_timeout(Some(Duration::from_secs(2)));
                        handle_connection(stream, &behavior, &reqs_bg);
                    }
                    Err(err) if err.kind() == std::io::ErrorKind::WouldBlock => {
                        thread::sleep(Duration::from_millis(5));
                    }
                    Err(_) => break,
                }
            }
        });

        Self {
            addr,
            requests,
            stop,
            handle: Some(handle),
        }
    }

    fn base_url(&self) -> String {
        format!("http://{}", self.addr)
    }

    fn recorded(&self) -> Vec<RecordedRequest> {
        self.requests.lock().unwrap().clone()
    }
}

impl Drop for MockServer {
    fn drop(&mut self) {
        self.stop.store(true, Ordering::Relaxed);
        let _ = TcpStream::connect(self.addr);
        if let Some(handle) = self.handle.take() {
            let _ = handle.join();
        }
    }
}

fn now_ms() -> u64 {
    let dur = SystemTime::now().duration_since(UNIX_EPOCH).unwrap();
    u64::try_from(dur.as_millis()).unwrap()
}

fn offset_time_ms(offset_ms: i64) -> u64 {
    let adjusted = i128::from(now_ms()) + i128::from(offset_ms);
    u64::try_from(adjusted.max(0)).unwrap()
}

fn handle_connection(
    mut stream: TcpStream,
    behavior: &MockBehavior,
    requests: &Arc<Mutex<Vec<RecordedRequest>>>,
) {
    let mut reader = BufReader::new(match stream.try_clone() {
        Ok(s) => s,
        Err(_) => return,
    });
    let mut request_line = String::new();
    if reader.read_line(&mut request_line).unwrap_or(0) == 0 {
        return;
    }
    let parts: Vec<&str> = request_line.split_whitespace().collect();
    if parts.len() < 2 {
        return;
    }
    let method = parts[0].to_owned();
    let target = parts[1];
    let (path, query) = match target.split_once('?') {
        Some((p, q)) => (p.to_owned(), q.to_owned()),
        None => (target.to_owned(), String::new()),
    };

    let mut headers: BTreeMap<String, String> = BTreeMap::new();
    loop {
        let mut line = String::new();
        if reader.read_line(&mut line).unwrap_or(0) == 0 {
            break;
        }
        let trimmed = line.trim_end_matches(['\r', '\n']);
        if trimmed.is_empty() {
            break;
        }
        if let Some((name, value)) = trimmed.split_once(':') {
            headers.insert(name.trim().to_ascii_lowercase(), value.trim().to_owned());
        }
    }

    let content_len = headers
        .get("content-length")
        .and_then(|v| v.parse::<usize>().ok())
        .unwrap_or(0);
    let mut body_bytes = vec![0u8; content_len];
    if content_len > 0 && reader.read_exact(&mut body_bytes).is_err() {
        return;
    }
    let body = String::from_utf8_lossy(&body_bytes).into_owned();

    requests.lock().unwrap().push(RecordedRequest {
        method: method.clone(),
        path: path.clone(),
        query: query.clone(),
        api_key_header: headers.get("x-mbx-apikey").cloned(),
        body,
    });

    let (status, resp_body) = route_response(&method, &path, &query, behavior);
    let reason = match status {
        200 => "OK",
        451 => "Unavailable For Legal Reasons",
        _ => "Error",
    };
    let response = format!(
        "HTTP/1.1 {status} {reason}\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{}",
        resp_body.len(),
        resp_body
    );
    let _ = stream.write_all(response.as_bytes());
    let _ = stream.flush();
}

fn query_param<'a>(query: &'a str, key: &str) -> Option<&'a str> {
    query.split('&').find_map(|pair| {
        let (k, v) = pair.split_once('=')?;
        (k == key).then_some(v)
    })
}

fn route_response(method: &str, path: &str, query: &str, behavior: &MockBehavior) -> (u16, String) {
    match (method, path) {
        ("GET", "/papi/v1/ping") => (behavior.ping_status, "{}".to_owned()),
        ("GET", "/fapi/v1/time") => (
            behavior.fapi_time_status,
            format!(
                r#"{{"serverTime":{}}}"#,
                offset_time_ms(behavior.fapi_time_offset_ms)
            ),
        ),
        ("GET", "/api/v3/time") => (
            behavior.spot_time_status,
            format!(
                r#"{{"serverTime":{}}}"#,
                offset_time_ms(behavior.spot_time_offset_ms)
            ),
        ),
        ("GET", "/api/v3/ticker/bookTicker") => (200, SPOT_BOOK_TICKER_JSON.to_owned()),
        ("GET", "/fapi/v1/ticker/bookTicker") => (200, PERP_BOOK_TICKER_JSON.to_owned()),
        ("GET", "/fapi/v1/premiumIndex") => (200, PREMIUM_INDEX_JSON.to_owned()),
        ("GET", "/fapi/v1/fundingRate") => {
            let symbol = query_param(query, "symbol").unwrap_or("BTCUSDT");
            let json = format!(
                r#"[{{"symbol":"{symbol}","fundingTime":1735000000000,"fundingRate":"0.00010000"}}]"#
            );
            (200, json)
        }
        ("GET", "/sapi/v1/account/apiRestrictions") => {
            (200, behavior.api_restrictions_json.clone())
        }
        ("GET", "/papi/v1/account") => (200, behavior.account_json.clone()),
        ("GET", "/papi/v1/balance") => (200, behavior.balance_json.clone()),
        ("GET", "/papi/v1/um/positionRisk") => (200, behavior.position_risk_json.clone()),
        ("GET", "/papi/v1/margin/marginInterestHistory") => {
            (200, behavior.margin_interest_json.clone())
        }
        ("DELETE", "/papi/v1/um/allOpenOrders") => (200, r#"{"code":200,"msg":"done"}"#.to_owned()),
        ("DELETE", "/papi/v1/margin/allOpenOrders") => (200, "[]".to_owned()),
        ("POST", p) if p.starts_with("/bot") && p.ends_with("/sendMessage") => {
            (200, r#"{"ok":true}"#.to_owned())
        }
        ("POST", p) if p.starts_with("/slack-webhook/") => (200, "ok".to_owned()),
        _ => (404, r#"{"error":"not found"}"#.to_owned()),
    }
}

fn shadow_bin_cmd(base_url: &str) -> Command {
    let mut cmd = Command::new(env!("CARGO_BIN_EXE_parangsae-pm-shadow"));
    cmd.env_remove("BINANCE_PAPI_API_KEY")
        .env_remove("BINANCE_PAPI_API_SECRET")
        .env_remove("TELEGRAM_BOT_TOKEN")
        .env_remove("TELEGRAM_CHAT_ID")
        .env_remove("SLACK_WEBHOOK_URL")
        .args([
            "--papi-base-url",
            base_url,
            "--sapi-base-url",
            base_url,
            "--spot-base-url",
            base_url,
            "--fapi-base-url",
            base_url,
            "--telegram-api-base-url",
            base_url,
        ]);
    cmd
}

fn assert_no_secrets_leaked(haystack: &str, label: &str) {
    for secret in [
        TEST_API_KEY,
        TEST_API_SECRET,
        TEST_TG_TOKEN,
        TEST_SLACK_SECRET,
        "signature=",
    ] {
        assert!(
            !haystack.contains(secret),
            "secret pattern {secret} leaked in {label}"
        );
    }
}

fn assert_output_secret_free(output: &Output, label: &str) {
    let stdout = String::from_utf8_lossy(&output.stdout);
    let stderr = String::from_utf8_lossy(&output.stderr);
    assert_no_secrets_leaked(&stdout, &format!("{label} stdout"));
    assert_no_secrets_leaked(&stderr, &format!("{label} stderr"));
}

fn assert_valid_hmac(req: &RecordedRequest) {
    assert_eq!(
        req.api_key_header.as_deref(),
        Some(TEST_API_KEY),
        "missing or wrong X-MBX-APIKEY on {}",
        req.path
    );
    let (unsigned, sig) = req
        .query
        .rsplit_once("&signature=")
        .unwrap_or_else(|| panic!("missing signature param on {}: {}", req.path, req.query));
    let expected = hmac_sha256_hex(TEST_API_SECRET.as_bytes(), unsigned.as_bytes());
    assert_eq!(sig, expected, "invalid HMAC signature on {}", req.path);
}

fn is_binance_path(path: &str) -> bool {
    path.starts_with("/papi/")
        || path.starts_with("/sapi/")
        || path.starts_with("/fapi/")
        || path.starts_with("/api/")
}

fn assert_no_secrets_in_dir(dir: &Path) {
    let mut stack = vec![dir.to_path_buf()];
    while let Some(current) = stack.pop() {
        for entry in fs::read_dir(&current).unwrap() {
            let path = entry.unwrap().path();
            if path.is_dir() {
                stack.push(path);
            } else {
                let bytes = fs::read(&path).unwrap();
                let lossy = String::from_utf8_lossy(&bytes);
                assert_no_secrets_leaked(&lossy, &path.display().to_string());
            }
        }
    }
}

#[test]
fn check_preflight_verifies_hmac_reports_interest_and_leaks_zero_secrets() {
    let behavior = MockBehavior {
        margin_interest_json: r#"{
            "rows": [
                {
                    "txId": 1001,
                    "interestAccruedTime": 1735000000000,
                    "asset": "USDT",
                    "principal": "1000.0",
                    "interest": "0.025",
                    "interestRate": "0.000025",
                    "type": "PERIODIC"
                },
                {
                    "txId": 1002,
                    "interestAccruedTime": 1735003600000,
                    "asset": "USDT",
                    "principal": "1000.0",
                    "interest": "0.015",
                    "interestRate": "0.000015",
                    "type": "PERIODIC"
                },
                {
                    "txId": 1001,
                    "interestAccruedTime": 1735000000000,
                    "asset": "USDT",
                    "principal": "1000.0",
                    "interest": "0.025",
                    "interestRate": "0.000025",
                    "type": "PERIODIC"
                }
            ]
        }"#
        .to_owned(),
        ..MockBehavior::default()
    };
    let server = MockServer::start(behavior);

    let output = shadow_bin_cmd(&server.base_url())
        .arg("--check-preflight")
        .env("BINANCE_PAPI_API_KEY", TEST_API_KEY)
        .env("BINANCE_PAPI_API_SECRET", TEST_API_SECRET)
        .output()
        .unwrap();

    assert!(
        output.status.success(),
        "preflight failed: stderr={}",
        String::from_utf8_lossy(&output.stderr)
    );
    assert_output_secret_free(&output, "check-preflight");

    let report: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(report["mode"], "check-preflight");
    assert_eq!(report["status"], "PASS");
    assert_eq!(report["http_451_count"], 0);
    assert_eq!(report["signed_checks_executed"], true);
    assert_eq!(report["api_restrictions_shadow_safe"], true);
    assert_eq!(report["account_status"], "NORMAL");
    assert_eq!(report["remote_usdt_ticks"], 0);
    assert_eq!(report["margin_interest_events_seen"], 2);
    assert_eq!(report["usdt_interest_charged_ticks"], 4_000_000);

    let recorded = server.recorded();
    let signed_paths = [
        "/sapi/v1/account/apiRestrictions",
        "/papi/v1/account",
        "/papi/v1/balance",
        "/papi/v1/um/positionRisk",
        "/papi/v1/margin/marginInterestHistory",
    ];
    for expected_path in signed_paths {
        let req = recorded
            .iter()
            .find(|r| r.path == expected_path)
            .unwrap_or_else(|| panic!("expected signed request to {expected_path}"));
        assert_eq!(req.method, "GET");
        assert_valid_hmac(req);
    }
    assert!(
        recorded
            .iter()
            .all(|r| !is_binance_path(&r.path) || r.method == "GET"),
        "preflight must send only GET to Binance"
    );
}

#[test]
fn shadow_readonly_fails_closed_on_unsafe_keys_http_451_and_clock_skew() {
    let cases = [
        (
            "trading-enabled",
            MockBehavior {
                api_restrictions_json: DRILL_CANCEL_RESTRICTIONS.to_owned(),
                ..MockBehavior::default()
            },
        ),
        (
            "withdrawals-enabled",
            MockBehavior {
                api_restrictions_json: r#"{
                    "ipRestrict": true,
                    "enableReading": true,
                    "enableWithdrawals": true,
                    "enableInternalTransfer": false,
                    "permitsUniversalTransfer": false,
                    "enableSpotAndMarginTrading": false,
                    "enableFutures": false,
                    "enablePortfolioMarginTrading": false
                }"#
                .to_owned(),
                ..MockBehavior::default()
            },
        ),
        (
            "unrestricted-ip",
            MockBehavior {
                api_restrictions_json: r#"{
                    "ipRestrict": false,
                    "enableReading": true,
                    "enableWithdrawals": false,
                    "enableInternalTransfer": false,
                    "permitsUniversalTransfer": false,
                    "enableSpotAndMarginTrading": false,
                    "enableFutures": false,
                    "enablePortfolioMarginTrading": false
                }"#
                .to_owned(),
                ..MockBehavior::default()
            },
        ),
        (
            "http-451",
            MockBehavior {
                ping_status: 451,
                ..MockBehavior::default()
            },
        ),
        (
            "clock-skew-over-250ms",
            MockBehavior {
                fapi_time_offset_ms: 1_500,
                ..MockBehavior::default()
            },
        ),
    ];

    for (label, behavior) in cases {
        let server = MockServer::start(behavior);
        let tmp = TempDir::new().unwrap();
        let output = shadow_bin_cmd(&server.base_url())
            .args([
                "--mode",
                "shadow-readonly",
                "--symbols",
                "BTCUSDT,ETHUSDT",
                "--state-dir",
                tmp.path().to_str().unwrap(),
                "--poll-interval-sec",
                "1",
                "--max-ticks",
                "1",
            ])
            .env("BINANCE_PAPI_API_KEY", TEST_API_KEY)
            .env("BINANCE_PAPI_API_SECRET", TEST_API_SECRET)
            .output()
            .unwrap();

        assert!(
            !output.status.success(),
            "case {label} must fail closed with non-zero exit"
        );
        assert_output_secret_free(&output, label);
    }

    let server = MockServer::start(MockBehavior::default());
    let cli_secret_out = shadow_bin_cmd(&server.base_url())
        .args(["--api-key", TEST_API_KEY, "--api-secret", TEST_API_SECRET])
        .output()
        .unwrap();
    assert!(!cli_secret_out.status.success());
    assert_output_secret_free(&cli_secret_out, "cli-secret-flags");
}

#[test]
fn shadow_readonly_clean_reconciliation_wal_trace_telemetry_and_replay_recovery() {
    let behavior = MockBehavior {
        margin_interest_json: r#"{
            "rows": [
                {
                    "txId": 77,
                    "interestAccruedTime": 1735000000000,
                    "asset": "USDT",
                    "principal": "500.0",
                    "interest": "0.005",
                    "interestRate": "0.00001",
                    "type": "PERIODIC"
                }
            ]
        }"#
        .to_owned(),
        ..MockBehavior::default()
    };
    let server = MockServer::start(behavior);
    let tmp = TempDir::new().unwrap();

    let run1 = shadow_bin_cmd(&server.base_url())
        .args([
            "--mode",
            "shadow-readonly",
            "--symbols",
            "BTCUSDT,ETHUSDT",
            "--initial-usdt",
            "0",
            "--state-dir",
            tmp.path().to_str().unwrap(),
            "--poll-interval-sec",
            "1",
            "--reconcile-interval-sec",
            "1",
            "--max-ticks",
            "2",
        ])
        .env("BINANCE_PAPI_API_KEY", TEST_API_KEY)
        .env("BINANCE_PAPI_API_SECRET", TEST_API_SECRET)
        .output()
        .unwrap();

    assert!(
        run1.status.success(),
        "run1 failed: stderr={}",
        String::from_utf8_lossy(&run1.stderr)
    );
    assert_output_secret_free(&run1, "run1");

    let wal_path = tmp.path().join("wal/shadow.wal");
    let trace_path = tmp.path().join("traces/trace.jsonl");
    let telemetry_path = tmp.path().join("telemetry.jsonl");
    let status_path = tmp.path().join("latest-status.json");
    let hb_path = tmp.path().join("run/heartbeat.epoch");

    let wal_bytes_1 = fs::read(&wal_path).unwrap();
    let (records_1, valid_1) = decode_shadow_frames(&wal_bytes_1).unwrap();
    assert_eq!(valid_1, wal_bytes_1.len());
    assert!(records_1.len() >= 6);

    let trace_text = fs::read_to_string(&trace_path).unwrap();
    let trace_lines: Vec<Value> = trace_text
        .lines()
        .filter(|l| !l.trim().is_empty())
        .map(|l| serde_json::from_str(l).unwrap())
        .collect();
    assert!(!trace_lines.is_empty());
    for pair in trace_lines.windows(2) {
        assert!(pair[1]["step"].as_u64().unwrap() > pair[0]["step"].as_u64().unwrap());
    }

    let telemetry_text = fs::read_to_string(&telemetry_path).unwrap();
    let telemetry_lines: Vec<Value> = telemetry_text
        .lines()
        .filter(|l| !l.trim().is_empty())
        .map(|l| serde_json::from_str(l).unwrap())
        .collect();
    assert_eq!(telemetry_lines.len(), 2);

    let hb_epoch: u64 = fs::read_to_string(&hb_path)
        .unwrap()
        .trim()
        .parse()
        .unwrap();
    let now_sec = now_ms() / 1_000;
    assert!(now_sec.abs_diff(hb_epoch) <= 15);

    let status_1: Value = serde_json::from_str(&fs::read_to_string(&status_path).unwrap()).unwrap();
    assert_eq!(status_1["mode"], "shadow-readonly");
    assert_eq!(status_1["tick_count"], 2);
    assert!(status_1["http_requests_total"].as_u64().unwrap() > 0);
    assert_eq!(status_1["http_451_count"], 0);
    assert!(status_1["reconciliations_clean"].as_u64().unwrap() >= 1);
    assert_eq!(status_1["reconciliations_mismatched"], 0);
    assert_eq!(status_1["remote_usdt_ticks"], 0);
    assert_eq!(status_1["margin_interest_events_seen"], 1);
    assert_eq!(status_1["usdt_interest_charged_ticks"], 500_000);
    assert_eq!(status_1["risk_mode"], "Normal");
    assert_eq!(status_1["halt_epoch"], 0);
    assert_eq!(
        status_1["wal_next_seq"].as_u64().unwrap(),
        u64::try_from(records_1.len()).unwrap()
    );
    let quotes = status_1["quotes"].as_array().unwrap();
    assert_eq!(quotes.len(), 2);
    for q in quotes {
        assert!(q["spot_spread_bps"].as_i64().is_some());
        assert!(q["perp_spread_bps"].as_i64().is_some());
        assert!(q["entry_basis_bps"].as_i64().is_some());
    }

    let mut torn_wal = wal_bytes_1;
    torn_wal.extend_from_slice(b"PMS1\x01\x02");
    fs::write(&wal_path, &torn_wal).unwrap();

    let run2 = shadow_bin_cmd(&server.base_url())
        .args([
            "--mode",
            "shadow-readonly",
            "--symbols",
            "BTCUSDT,ETHUSDT",
            "--initial-usdt",
            "0",
            "--state-dir",
            tmp.path().to_str().unwrap(),
            "--poll-interval-sec",
            "1",
            "--reconcile-interval-sec",
            "1",
            "--max-ticks",
            "1",
        ])
        .env("BINANCE_PAPI_API_KEY", TEST_API_KEY)
        .env("BINANCE_PAPI_API_SECRET", TEST_API_SECRET)
        .output()
        .unwrap();

    assert!(
        run2.status.success(),
        "run2 recovery failed: stderr={}",
        String::from_utf8_lossy(&run2.stderr)
    );
    assert_output_secret_free(&run2, "run2");

    let wal_bytes_2 = fs::read(&wal_path).unwrap();
    let (records_2, valid_2) = decode_shadow_frames(&wal_bytes_2).unwrap();
    assert_eq!(valid_2, wal_bytes_2.len());
    assert!(records_2.len() > records_1.len());

    let status_2: Value = serde_json::from_str(&fs::read_to_string(&status_path).unwrap()).unwrap();
    assert_eq!(
        status_2["wal_next_seq"].as_u64().unwrap(),
        u64::try_from(records_2.len()).unwrap()
    );
    assert!(
        status_2["reconciliations_clean"].as_u64().unwrap()
            > status_1["reconciliations_clean"].as_u64().unwrap()
    );
    assert_eq!(status_2["risk_mode"], "Normal");

    let recorded = server.recorded();
    assert!(
        recorded
            .iter()
            .all(|r| !is_binance_path(&r.path) || r.method == "GET"),
        "shadow-readonly must send only GET to Binance"
    );
    assert_no_secrets_in_dir(tmp.path());
}

#[test]
fn reconciliation_mismatch_halts_delivers_alerts_suppresses_http_cancel_and_leaks_zero_secrets() {
    let behavior = MockBehavior {
        balance_json: r#"[
            {
                "asset": "USDT",
                "crossMarginFree": "500.0",
                "crossMarginLocked": "0.0",
                "crossMarginBorrowed": "0.0",
                "crossMarginInterest": "0.0",
                "umWalletBalance": "0.0",
                "umUnrealizedPNL": "0.0"
            }
        ]"#
        .to_owned(),
        ..MockBehavior::default()
    };
    let server = MockServer::start(behavior);
    let tmp = TempDir::new().unwrap();
    let slack_url = format!("{}/slack-webhook/{TEST_SLACK_SECRET}", server.base_url());

    let output = shadow_bin_cmd(&server.base_url())
        .args([
            "--mode",
            "shadow-readonly",
            "--symbols",
            "BTCUSDT,ETHUSDT",
            "--initial-usdt",
            "0",
            "--state-dir",
            tmp.path().to_str().unwrap(),
            "--poll-interval-sec",
            "1",
            "--max-ticks",
            "1",
        ])
        .env("BINANCE_PAPI_API_KEY", TEST_API_KEY)
        .env("BINANCE_PAPI_API_SECRET", TEST_API_SECRET)
        .env("TELEGRAM_BOT_TOKEN", TEST_TG_TOKEN)
        .env("TELEGRAM_CHAT_ID", TEST_TG_CHAT_ID)
        .env("SLACK_WEBHOOK_URL", &slack_url)
        .output()
        .unwrap();

    assert!(
        output.status.success(),
        "mismatch run failed: stderr={}",
        String::from_utf8_lossy(&output.stderr)
    );
    assert_output_secret_free(&output, "mismatch-run");
    assert_no_secrets_in_dir(tmp.path());

    let status: Value =
        serde_json::from_str(&fs::read_to_string(tmp.path().join("latest-status.json")).unwrap())
            .unwrap();
    assert_eq!(status["risk_mode"], "Halted(ReconciliationMismatch)");
    assert_eq!(status["halt_epoch"], 1);
    assert_eq!(status["reconciliations_mismatched"], 1);
    assert_eq!(status["reconciliations_clean"], 0);

    let recorded = server.recorded();
    let binance_non_get: Vec<&RecordedRequest> = recorded
        .iter()
        .filter(|r| is_binance_path(&r.path) && r.method != "GET")
        .collect();
    assert!(
        binance_non_get.is_empty(),
        "shadow-readonly must send ZERO DELETE/POST to Binance, saw {binance_non_get:?}"
    );

    let tg_reqs: Vec<&RecordedRequest> = recorded
        .iter()
        .filter(|r| r.method == "POST" && r.path == format!("/bot{TEST_TG_TOKEN}/sendMessage"))
        .collect();
    assert_eq!(tg_reqs.len(), 1);
    assert!(tg_reqs[0].body.contains("RECONCILIATION_MISMATCH"));
    assert_no_secrets_leaked(&tg_reqs[0].body, "telegram alert body");

    let slack_reqs: Vec<&RecordedRequest> = recorded
        .iter()
        .filter(|r| r.method == "POST" && r.path == format!("/slack-webhook/{TEST_SLACK_SECRET}"))
        .collect();
    assert_eq!(slack_reqs.len(), 1);
    assert!(slack_reqs[0].body.contains("RECONCILIATION_MISMATCH"));
    assert_no_secrets_leaked(&slack_reqs[0].body, "slack alert body");
}

#[test]
fn emergency_cancel_all_dry_run_and_execute_enforce_restrictions_and_send_only_delete() {
    let dry_server = MockServer::start(MockBehavior::default());
    let dry_out = Command::new(env!("CARGO_BIN_EXE_parangsae-pm-shadow"))
        .env_remove("BINANCE_PAPI_API_KEY")
        .env_remove("BINANCE_PAPI_API_SECRET")
        .args([
            "--emergency-cancel-all",
            "--symbols",
            "BTCUSDT,ETHUSDT",
            "--base-url",
            &dry_server.base_url(),
            "--sapi-base-url",
            &dry_server.base_url(),
            "--recv-window-ms",
            "5000",
        ])
        .env("BINANCE_PAPI_API_KEY", TEST_API_KEY)
        .env("BINANCE_PAPI_API_SECRET", TEST_API_SECRET)
        .output()
        .unwrap();

    assert!(
        dry_out.status.success(),
        "dry-run failed: stderr={}",
        String::from_utf8_lossy(&dry_out.stderr)
    );
    assert_output_secret_free(&dry_out, "emergency-dry-run");
    let dry_json: Value = serde_json::from_slice(&dry_out.stdout).unwrap();
    assert_eq!(dry_json["executed"], false);
    assert_eq!(dry_json["planned_requests"].as_array().unwrap().len(), 4);
    assert!(dry_server.recorded().is_empty());

    let unsafe_server = MockServer::start(MockBehavior {
        api_restrictions_json: r#"{
            "ipRestrict": true,
            "enableReading": true,
            "enableWithdrawals": true,
            "enableInternalTransfer": false,
            "permitsUniversalTransfer": false,
            "enableSpotAndMarginTrading": false,
            "enableFutures": false,
            "enablePortfolioMarginTrading": true
        }"#
        .to_owned(),
        ..MockBehavior::default()
    });
    let unsafe_out = Command::new(env!("CARGO_BIN_EXE_parangsae-pm-shadow"))
        .env_remove("BINANCE_PAPI_API_KEY")
        .env_remove("BINANCE_PAPI_API_SECRET")
        .args([
            "--emergency-cancel-all",
            "--execute-cancel-all",
            "--symbols",
            "BTCUSDT,ETHUSDT",
            "--base-url",
            &unsafe_server.base_url(),
            "--sapi-base-url",
            &unsafe_server.base_url(),
        ])
        .env("BINANCE_PAPI_API_KEY", TEST_API_KEY)
        .env("BINANCE_PAPI_API_SECRET", TEST_API_SECRET)
        .output()
        .unwrap();
    assert!(!unsafe_out.status.success());
    assert_output_secret_free(&unsafe_out, "emergency-unsafe-key");
    assert!(
        unsafe_server
            .recorded()
            .iter()
            .all(|r| r.method != "DELETE" && r.method != "POST"),
        "unsafe key must never transmit DELETE or POST"
    );

    let exec_server = MockServer::start(MockBehavior {
        api_restrictions_json: DRILL_CANCEL_RESTRICTIONS.to_owned(),
        ..MockBehavior::default()
    });
    let exec_out = Command::new(env!("CARGO_BIN_EXE_parangsae-pm-shadow"))
        .env_remove("BINANCE_PAPI_API_KEY")
        .env_remove("BINANCE_PAPI_API_SECRET")
        .args([
            "--emergency-cancel-all",
            "--execute-cancel-all",
            "--symbols",
            "BTCUSDT,ETHUSDT",
            "--base-url",
            &exec_server.base_url(),
            "--sapi-base-url",
            &exec_server.base_url(),
            "--recv-window-ms",
            "5000",
        ])
        .env("BINANCE_PAPI_API_KEY", TEST_API_KEY)
        .env("BINANCE_PAPI_API_SECRET", TEST_API_SECRET)
        .output()
        .unwrap();

    assert!(
        exec_out.status.success(),
        "execute-cancel-all failed: stderr={}",
        String::from_utf8_lossy(&exec_out.stderr)
    );
    assert_output_secret_free(&exec_out, "emergency-execute");

    let exec_json: Value = serde_json::from_slice(&exec_out.stdout).unwrap();
    assert_eq!(exec_json["executed"], true);
    let results = exec_json["results"].as_array().unwrap();
    assert_eq!(results.len(), 4);
    assert!(results
        .iter()
        .all(|r| r["ok"] == true && r["http_status"] == 200));

    let recorded = exec_server.recorded();
    assert!(recorded.iter().all(|r| r.method != "POST"));

    let restrictions_req = recorded
        .iter()
        .find(|r| r.method == "GET" && r.path == "/sapi/v1/account/apiRestrictions")
        .expect("must verify apiRestrictions before executing cancel-all");
    assert_valid_hmac(restrictions_req);

    let deletes: Vec<&RecordedRequest> = recorded.iter().filter(|r| r.method == "DELETE").collect();
    assert_eq!(deletes.len(), 4);
    for req in &deletes {
        assert_valid_hmac(req);
    }
    for symbol in ["BTCUSDT", "ETHUSDT"] {
        assert!(deletes.iter().any(|r| {
            r.path == "/papi/v1/um/allOpenOrders" && query_param(&r.query, "symbol") == Some(symbol)
        }));
        assert!(deletes.iter().any(|r| {
            r.path == "/papi/v1/margin/allOpenOrders"
                && query_param(&r.query, "symbol") == Some(symbol)
        }));
    }
}
