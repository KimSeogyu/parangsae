//! Behavioral integration tests for the `tradfi200_paper_live` binary.
//!
//! Exercises the real compiled binary against a local loopback mock Binance USD-M
//! Futures HTTP server (zero network I/O, zero order routes), verifying fail-closed
//! CLI validation, closed-bar kline filtering, jittered funding ingestion, watcher-compatible
//! `latest-status.json` + `heartbeat.epoch` output, crash/restart recovery idempotency,
//! and feed-error watchdog halt latching.

#![forbid(unsafe_code)]
#![deny(clippy::float_arithmetic)]

use std::collections::BTreeMap;
use std::fs;
use std::io::{Read, Write};
use std::net::TcpListener;
use std::process::Command;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::Arc;
use std::thread;
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use parangsae_backtest::pm_carry::{parse_funding_history, parse_premium_index};
use parangsae_core::Symbol;
use serde_json::Value;
use tempfile::tempdir;

const BIN_PATH: &str = env!("CARGO_BIN_EXE_tradfi200_paper_live");
const HOUR_MS: u64 = 3_600_000;
const DAY_MS: u64 = 86_400_000;
const USDT_SCALE: i64 = 100_000_000;

fn now_utc_ms() -> u64 {
    u64::try_from(
        SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .expect("clock after epoch")
            .as_millis(),
    )
    .expect("u64 ms")
}

struct MockBinanceState {
    /// Offset added to server time so tests can advance past a bar close boundary.
    bar_shift_hours: AtomicU64,
    /// When true, `/fapi/v1/premiumIndex` returns HTTP 500 to trigger the feed watchdog.
    fail_premium: AtomicBool,
    /// When true, live `/fapi/v1/klines` polls (`limit <= 10`) return HTTP 500 while
    /// `/fapi/v1/time` and `/fapi/v1/premiumIndex` stay HTTP 200.
    fail_live_klines: AtomicBool,
    stop: AtomicBool,
}

fn spawn_mock_fapi(state: Arc<MockBinanceState>) -> (String, thread::JoinHandle<()>) {
    let listener = TcpListener::bind("127.0.0.1:0").expect("bind loopback mock");
    listener
        .set_nonblocking(true)
        .expect("set nonblocking mock listener");
    let addr = listener.local_addr().expect("local addr");
    let base_url = format!("http://{addr}");

    let handle = thread::spawn(move || {
        while !state.stop.load(Ordering::Acquire) {
            match listener.accept() {
                Ok((mut stream, _)) => {
                    let _ = stream.set_read_timeout(Some(Duration::from_secs(2)));
                    let mut buf = [0u8; 4096];
                    let n = stream.read(&mut buf).unwrap_or(0);
                    let req = String::from_utf8_lossy(&buf[..n]);
                    let path = req
                        .lines()
                        .next()
                        .and_then(|line| line.split_whitespace().nth(1))
                        .unwrap_or("/");
                    let (status_line, body) = handle_mock_request(path, &state);
                    let resp = format!(
                        "HTTP/1.1 {status_line}\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
                        body.len()
                    );
                    let _ = stream.write_all(resp.as_bytes());
                    let _ = stream.flush();
                }
                Err(err) if err.kind() == std::io::ErrorKind::WouldBlock => {
                    thread::sleep(Duration::from_millis(10));
                }
                Err(_) => break,
            }
        }
    });

    (base_url, handle)
}

fn parse_query_params(path: &str) -> (&str, BTreeMap<String, String>) {
    let Some((route, query)) = path.split_once('?') else {
        return (path, BTreeMap::new());
    };
    let mut map = BTreeMap::new();
    for pair in query.split('&') {
        if let Some((k, v)) = pair.split_once('=') {
            map.insert(k.to_owned(), v.to_owned());
        }
    }
    (route, map)
}

fn handle_mock_request(path: &str, state: &MockBinanceState) -> (&'static str, String) {
    let (route, params) = parse_query_params(path);
    let now_ms = now_utc_ms();
    let shift_h = state.bar_shift_hours.load(Ordering::Acquire);
    // Anchor bars relative to the current UTC hour so preflight clock skew stays ~0ms,
    // and `bar_shift_hours` controls whether one more 1h bar has closed.
    let current_hour_open = (now_ms / HOUR_MS) * HOUR_MS;
    // Closed bar frontier: by default ends at `current_hour_open - HOUR_MS` (unless shifted +1h).
    let last_closed_h1_open = current_hour_open - (2 - shift_h.min(1)) * HOUR_MS;
    let last_closed_d1_open = ((now_ms / DAY_MS) - 1) * DAY_MS;

    match route {
        "/fapi/v1/time" => ("200 OK", format!(r#"{{"serverTime":{now_ms}}}"#)),
        "/fapi/v1/premiumIndex" => {
            if state.fail_premium.load(Ordering::Acquire) {
                return (
                    "500 Internal Server Error",
                    r#"{"code":-1000,"msg":"injected fault"}"#.to_owned(),
                );
            }
            let next_fund = current_hour_open + 4 * HOUR_MS;
            let body = format!(
                r#"[
                    {{"symbol":"XAUUSDT","markPrice":"3704.51000000","indexPrice":"3701.00000000","lastFundingRate":"0.00002500","nextFundingTime":{next_fund}}},
                    {{"symbol":"XAGUSDT","markPrice":"43.53000000","indexPrice":"43.48000000","lastFundingRate":"0.00003800","nextFundingTime":{next_fund}}},
                    {{"symbol":"CLUSDT","markPrice":"80.66000000","indexPrice":"80.71000000","lastFundingRate":"0.00001000","nextFundingTime":{next_fund}}},
                    {{"symbol":"BZUSDT","markPrice":"87.55000000","indexPrice":"87.54000000","lastFundingRate":"0.00001500","nextFundingTime":{next_fund}}}
                ]"#
            );
            ("200 OK", body)
        }
        "/fapi/v1/klines" => {
            let sym = params
                .get("symbol")
                .map(String::as_str)
                .unwrap_or("XAUUSDT");
            let iv = params.get("interval").map(String::as_str).unwrap_or("1h");
            let raw_limit: u64 = params
                .get("limit")
                .and_then(|s| s.parse::<u64>().ok())
                .unwrap_or(50);
            if state.fail_live_klines.load(Ordering::Acquire) && raw_limit <= 10 {
                return (
                    "500 Internal Server Error",
                    r#"{"code":-1001,"msg":"injected klines outage"}"#.to_owned(),
                );
            }
            let limit: u64 = raw_limit.clamp(2, 90);
            let (base_cents, step_cents): (i64, i64) = match sym {
                "XAUUSDT" => (370_000, 150),
                "XAGUSDT" => (4_300, 12),
                "CLUSDT" => (8_000, 25),
                "BZUSDT" => (8_700, 20),
                "SPYUSDT" => (71_500, 80),
                "QQQUSDT" => (66_000, 90),
                "BTCUSDT" => (9_000_000, 5_000),
                _ => (10_000, 10),
            };

            let (step_ms, newest_closed_open) = if iv == "1d" {
                (DAY_MS, last_closed_d1_open)
            } else {
                (HOUR_MS, last_closed_h1_open)
            };

            let closed_count = limit.saturating_sub(1);
            let mut rows = Vec::with_capacity(usize::try_from(limit).unwrap_or(32));
            for i in 0..closed_count {
                let back = closed_count - 1 - i;
                let open_ms = newest_closed_open - back * step_ms;
                let close_ms = open_ms + step_ms - 1;
                let idx_i64 = i64::try_from(i).unwrap_or(0);
                let wave = ((idx_i64 * 7) % 5) - 2;
                let o_c = base_cents + idx_i64 * step_cents;
                let c_c = (o_c + step_cents + wave * (step_cents / 2)).max(100);
                let h_c = o_c.max(c_c) + step_cents;
                let l_c = (o_c.min(c_c) - step_cents).max(50);
                rows.push(format_kline_row(
                    open_ms, close_ms, o_c, h_c, l_c, c_c, 1_500,
                ));
            }
            // Append one UNCLOSED forming bar (close_ms strictly in the future > now_ms)
            // so tests prove unclosed bars are filtered out at the boundary.
            let forming_open = current_hour_open;
            let forming_close = forming_open + step_ms - 1;
            let forming_c = base_cents + 99_999;
            rows.push(format_kline_row(
                forming_open,
                forming_close,
                forming_c,
                forming_c + 500,
                forming_c - 500,
                forming_c,
                42,
            ));

            ("200 OK", format!("[{}]", rows.join(",")))
        }
        "/fapi/v1/fundingRate" => {
            let sym = params
                .get("symbol")
                .map(String::as_str)
                .unwrap_or("XAUUSDT");
            // Emit 4 jittered 4h rows (-2ms, +1ms, +1001ms negative special dividend, exact 4h).
            let anchor = ((now_ms / (4 * HOUR_MS)) - 4) * (4 * HOUR_MS);
            let t0 = anchor + 1; // +1ms jitter
            let t1 = anchor + 4 * HOUR_MS - 2; // -2ms jitter (must still round to 4h, NOT 3h)
            let t2 = anchor + 5 * HOUR_MS + 1_001; // +1001ms negative special dividend -> 1h
            let t3 = anchor + 8 * HOUR_MS; // exact 4h
            let body = format!(
                r#"[
                    {{"symbol":"{sym}","fundingTime":{t0},"fundingRate":"0.00004000"}},
                    {{"symbol":"{sym}","fundingTime":{t1},"fundingRate":"0.00003500"}},
                    {{"symbol":"{sym}","fundingTime":{t2},"fundingRate":"-0.00400000"}},
                    {{"symbol":"{sym}","fundingTime":{t3},"fundingRate":"0.00002500"}}
                ]"#
            );
            ("200 OK", body)
        }
        _ => ("404 Not Found", r#"{"msg":"not found"}"#.to_owned()),
    }
}

fn format_cents(cents: i64) -> String {
    let whole = cents / 100;
    let frac = (cents % 100).abs();
    format!("{whole}.{frac:02}")
}

fn format_kline_row(
    open_ms: u64,
    close_ms: u64,
    o_c: i64,
    h_c: i64,
    l_c: i64,
    c_c: i64,
    trades: u64,
) -> String {
    format!(
        "[{open_ms},\"{}\",\"{}\",\"{}\",\"{}\",\"250.500\",{close_ms},\"1250000.123456789\",{trades},\"130.250\",\"650000.00000000\",\"0\"]",
        format_cents(o_c),
        format_cents(h_c),
        format_cents(l_c),
        format_cents(c_c),
    )
}

#[test]
fn missing_allow_unverified_or_symbols_fails_closed() {
    let dir = tempdir().expect("tempdir");

    // 1. Missing --allow-unverified must exit non-zero and write nothing.
    let out = Command::new(BIN_PATH)
        .args([
            "--symbols",
            "XAUUSDT,XAGUSDT",
            "--initial-usdt",
            "20000",
            "--state-dir",
            dir.path().to_str().expect("utf8 path"),
        ])
        .output()
        .expect("spawn tradfi200_paper_live");
    assert!(
        !out.status.success(),
        "expected non-zero without --allow-unverified"
    );
    let stderr = String::from_utf8_lossy(&out.stderr);
    assert!(
        stderr.contains("--allow-unverified"),
        "expected stderr to mention --allow-unverified, got: {stderr}"
    );
    assert!(!dir.path().join("latest-status.json").exists());

    // 2. Missing --symbols must exit non-zero.
    let out_no_sym = Command::new(BIN_PATH)
        .args([
            "--initial-usdt",
            "20000",
            "--state-dir",
            dir.path().to_str().expect("utf8 path"),
            "--allow-unverified",
        ])
        .output()
        .expect("spawn tradfi200_paper_live");
    assert!(
        !out_no_sym.status.success(),
        "expected non-zero without --symbols"
    );
    let stderr_sym = String::from_utf8_lossy(&out_no_sym.stderr);
    assert!(
        stderr_sym.contains("--symbols"),
        "expected stderr to mention --symbols, got: {stderr_sym}"
    );

    // 3. Missing --state-dir must exit non-zero.
    let out_no_dir = Command::new(BIN_PATH)
        .args([
            "--symbols",
            "XAUUSDT",
            "--initial-usdt",
            "20000",
            "--allow-unverified",
        ])
        .output()
        .expect("spawn tradfi200_paper_live");
    assert!(
        !out_no_dir.status.success(),
        "expected non-zero without --state-dir"
    );
}

#[test]
fn wire_parsers_handle_jittered_funding_and_premium_index_without_floats() {
    let xau = Symbol::new("XAUUSDT").expect("sym");
    let filter = std::collections::BTreeSet::from([xau.clone()]);

    let prem = parse_premium_index(
        r#"[{"symbol":"XAUUSDT","markPrice":"3704.51000000","indexPrice":"3700.92770512","lastFundingRate":"0.00003852","nextFundingTime":1797552000000}]"#,
        &filter,
    )
    .expect("parse premiumIndex");
    assert_eq!(prem[&xau].mark_price.ticks(), 370_451_000_000);
    assert_eq!(prem[&xau].index_price.ticks(), 370_092_770_512);
    assert_eq!(prem[&xau].last_funding_rate.ticks(), 3_852);

    // Jittered 4h funding (-2ms) + jittered +1002ms negative special dividend.
    let stamps = parse_funding_history(
        r#"[
            {"symbol":"XAUUSDT","fundingTime":1797508800001,"fundingRate":"0.00005000"},
            {"symbol":"XAUUSDT","fundingTime":1797523199999,"fundingRate":"0.00004000"},
            {"symbol":"XAUUSDT","fundingTime":1797526801002,"fundingRate":"-0.00500000"}
        ]"#,
        &xau,
    )
    .expect("parse fundingRate");
    assert_eq!(stamps.len(), 3);
    assert_eq!(stamps[1].interval_hours, 4);
    assert_eq!(stamps[2].interval_hours, 1);
}

#[test]
fn end_to_end_live_polling_status_schema_and_crash_restart_recovery() {
    let dir = tempdir().expect("tempdir");
    let state = Arc::new(MockBinanceState {
        bar_shift_hours: AtomicU64::new(0),
        fail_premium: AtomicBool::new(false),
        fail_live_klines: AtomicBool::new(false),
        stop: AtomicBool::new(false),
    });
    let (base_url, handle) = spawn_mock_fapi(Arc::clone(&state));

    // Run 1: 2 ticks against loopback mock Binance.
    let run1 = Command::new(BIN_PATH)
        .args([
            "--symbols",
            "XAUUSDT,XAGUSDT,CLUSDT,BZUSDT",
            "--primary-interval",
            "1h",
            "--initial-usdt",
            "20000",
            "--state-dir",
            dir.path().to_str().expect("utf8 path"),
            "--poll-interval-sec",
            "1",
            "--heartbeat-timeout-sec",
            "30",
            "--max-mark-age-sec",
            "300",
            "--session-loss-bps",
            "600",
            "--max-ticks",
            "2",
            "--allow-unverified",
            "--loopback-fapi-url",
            &base_url,
        ])
        .output()
        .expect("run tradfi200_paper_live run 1");

    assert!(
        run1.status.success(),
        "run 1 failed:\nstdout={}\nstderr={}",
        String::from_utf8_lossy(&run1.stdout),
        String::from_utf8_lossy(&run1.stderr)
    );

    // Verify all durable and status files exist.
    let status_path = dir.path().join("latest-status.json");
    let hb_path = dir.path().join("heartbeat.epoch");
    let snap_path = dir.path().join("state.snapshot.json");
    let wal_path = dir.path().join("decisions.wal");
    let tele_path = dir.path().join("telemetry.jsonl");
    assert!(status_path.is_file(), "missing latest-status.json");
    assert!(hb_path.is_file(), "missing heartbeat.epoch");
    assert!(snap_path.is_file(), "missing state.snapshot.json");
    assert!(wal_path.is_file(), "missing decisions.wal");
    assert!(tele_path.is_file(), "missing telemetry.jsonl");

    // Verify watcher-compatible status JSON schema.
    let status_text = fs::read_to_string(&status_path).expect("read status json");
    let status: Value = serde_json::from_str(&status_text).expect("valid status json");
    assert_eq!(status["strategy"].as_str(), Some("tradfi200"));
    assert_eq!(
        status["strategy_provenance"].as_str(),
        Some("UNVERIFIED_MANUAL")
    );
    assert_eq!(status["tick_count"].as_u64(), Some(2));
    assert_eq!(status["risk_halted"].as_bool(), Some(false));
    assert!(status["halt_cause"].is_null());
    assert_eq!(status["risk_mode"].as_str(), Some("Normal"));
    assert_eq!(status["halt_epoch"].as_u64(), Some(0));
    assert_eq!(
        status["initial_usdt_ticks"].as_i64(),
        Some(20_000 * USDT_SCALE)
    );
    assert_eq!(status["equity_ticks"].as_i64(), Some(20_000 * USDT_SCALE));
    assert_eq!(status["cash_ticks"].as_i64(), Some(20_000 * USDT_SCALE));
    assert_eq!(status["net_pnl_ticks"].as_i64(), Some(0));
    assert_eq!(status["net_return_bps"].as_i64(), Some(0));
    // Tick 1 stepped the latest closed bar; tick 2 must NOT double-step the same bar,
    // and the unclosed forming bar must have been filtered out.
    assert_eq!(status["bars_evaluated"].as_u64(), Some(1));
    assert_eq!(status["trades_executed"].as_u64(), Some(0));
    assert!(status["utc_ms"].as_u64().unwrap_or(0) > 0);

    let positions = status["positions_ticks"]
        .as_object()
        .expect("positions_ticks object");
    assert_eq!(positions.len(), 4);
    assert_eq!(positions["XAUUSDT"].as_i64(), Some(0));

    let marks = status["last_marks_ticks"]
        .as_object()
        .expect("last_marks_ticks object");
    assert_eq!(marks["XAUUSDT"].as_i64(), Some(370_451_000_000));
    assert_eq!(marks["XAGUSDT"].as_i64(), Some(4_353_000_000));

    let symbols_obj = status["symbols"].as_object().expect("symbols map");
    assert_eq!(symbols_obj.len(), 4);
    assert!(symbols_obj["XAUUSDT"]["phase"].is_string());
    assert!(symbols_obj["XAUUSDT"]["regime"].is_string());
    assert!(symbols_obj["XAUUSDT"]["target_ticks"].is_i64());

    // Heartbeat epoch must match utc_ms / 1000.
    let hb_sec: u64 = fs::read_to_string(&hb_path)
        .expect("read heartbeat")
        .trim()
        .parse()
        .expect("valid epoch seconds");
    assert_eq!(hb_sec, status["utc_ms"].as_u64().expect("utc_ms") / 1_000);

    // Run 2: Crash/restart recovery on the SAME state-dir without a new closed bar.
    let run2 = Command::new(BIN_PATH)
        .args([
            "--symbols",
            "XAUUSDT,XAGUSDT,CLUSDT,BZUSDT",
            "--primary-interval",
            "1h",
            "--initial-usdt",
            "20000",
            "--state-dir",
            dir.path().to_str().expect("utf8 path"),
            "--poll-interval-sec",
            "1",
            "--heartbeat-timeout-sec",
            "30",
            "--max-mark-age-sec",
            "300",
            "--session-loss-bps",
            "600",
            "--max-ticks",
            "1",
            "--allow-unverified",
            "--loopback-fapi-url",
            &base_url,
        ])
        .output()
        .expect("run tradfi200_paper_live run 2");

    assert!(
        run2.status.success(),
        "run 2 failed:\nstdout={}\nstderr={}",
        String::from_utf8_lossy(&run2.stdout),
        String::from_utf8_lossy(&run2.stderr)
    );
    let stdout2 = String::from_utf8_lossy(&run2.stdout);
    assert!(
        stdout2.contains("recovered state"),
        "expected restart recovery log, got: {stdout2}"
    );
    let status2: Value =
        serde_json::from_str(&fs::read_to_string(&status_path).expect("read status2"))
            .expect("valid status2");
    assert_eq!(
        status2["bars_evaluated"].as_u64(),
        Some(1),
        "restart on same closed bar must be idempotent (no double-stepping)"
    );

    // Run 3: Advance mock server by 1 hour so a new closed bar arrives.
    state.bar_shift_hours.store(1, Ordering::Release);
    let run3 = Command::new(BIN_PATH)
        .args([
            "--symbols",
            "XAUUSDT,XAGUSDT,CLUSDT,BZUSDT",
            "--primary-interval",
            "1h",
            "--initial-usdt",
            "20000",
            "--state-dir",
            dir.path().to_str().expect("utf8 path"),
            "--poll-interval-sec",
            "1",
            "--heartbeat-timeout-sec",
            "30",
            "--max-mark-age-sec",
            "300",
            "--session-loss-bps",
            "600",
            "--max-ticks",
            "1",
            "--allow-unverified",
            "--loopback-fapi-url",
            &base_url,
        ])
        .output()
        .expect("run tradfi200_paper_live run 3");

    assert!(
        run3.status.success(),
        "run 3 failed:\nstdout={}\nstderr={}",
        String::from_utf8_lossy(&run3.stdout),
        String::from_utf8_lossy(&run3.stderr)
    );
    let status3: Value =
        serde_json::from_str(&fs::read_to_string(&status_path).expect("read status3"))
            .expect("valid status3");
    assert_eq!(
        status3["bars_evaluated"].as_u64(),
        Some(2),
        "new closed primary bar after restart must advance bars_evaluated from 1 to 2"
    );

    state.stop.store(true, Ordering::Release);
    handle.join().expect("join mock server");
}

#[test]
fn feed_error_watchdog_latches_sticky_risk_halt_and_persists_snapshot() {
    let dir = tempdir().expect("tempdir");
    let state = Arc::new(MockBinanceState {
        bar_shift_hours: AtomicU64::new(0),
        // Preflight + warmup use /time, /klines, /fundingRate; live ticks hit /premiumIndex
        // which immediately returns HTTP 500 to simulate a feed outage.
        fail_premium: AtomicBool::new(true),
        fail_live_klines: AtomicBool::new(false),
        stop: AtomicBool::new(false),
    });
    let (base_url, handle) = spawn_mock_fapi(Arc::clone(&state));

    let out = Command::new(BIN_PATH)
        .args([
            "--symbols",
            "XAUUSDT,XAGUSDT",
            "--primary-interval",
            "1h",
            "--initial-usdt",
            "20000",
            "--state-dir",
            dir.path().to_str().expect("utf8 path"),
            "--poll-interval-sec",
            "1",
            "--heartbeat-timeout-sec",
            "1",
            "--max-ticks",
            "3",
            "--allow-unverified",
            "--loopback-fapi-url",
            &base_url,
        ])
        .output()
        .expect("run watchdog test");

    assert!(
        out.status.success(),
        "watchdog run failed:\nstdout={}\nstderr={}",
        String::from_utf8_lossy(&out.stdout),
        String::from_utf8_lossy(&out.stderr)
    );

    let status_text =
        fs::read_to_string(dir.path().join("latest-status.json")).expect("read status");
    let status: Value = serde_json::from_str(&status_text).expect("parse status");
    assert_eq!(status["risk_halted"].as_bool(), Some(true));
    assert_eq!(status["halt_cause"].as_str(), Some("StaleMarketData"));
    assert_eq!(
        status["risk_mode"].as_str(),
        Some("Halted(StaleMarketData)")
    );
    assert!(status["halt_epoch"].as_u64().unwrap_or(0) >= 1);

    // Persisted snapshot must also record the sticky risk halt across restarts.
    let snap_text =
        fs::read_to_string(dir.path().join("state.snapshot.json")).expect("read snapshot");
    let snap: Value = serde_json::from_str(&snap_text).expect("parse snapshot");
    assert_eq!(snap["risk_gate"]["halted"].as_bool(), Some(true));

    state.stop.store(true, Ordering::Release);
    handle.join().expect("join mock server");
}

#[test]
fn klines_outage_trips_feed_watchdog_even_when_time_and_premium_succeed() {
    let dir = tempdir().expect("tempdir");
    let state = Arc::new(MockBinanceState {
        bar_shift_hours: AtomicU64::new(0),
        fail_premium: AtomicBool::new(false),
        // Warmup (`/klines?limit=180`), `/time`, and `/premiumIndex` stay HTTP 200,
        // while live primary bar polls (`/klines?limit=5` on ticks 2..=5) fail with HTTP 500.
        fail_live_klines: AtomicBool::new(true),
        stop: AtomicBool::new(false),
    });
    let (base_url, handle) = spawn_mock_fapi(Arc::clone(&state));

    let out = Command::new(BIN_PATH)
        .args([
            "--symbols",
            "XAUUSDT",
            "--primary-interval",
            "1h",
            "--initial-usdt",
            "20000",
            "--state-dir",
            dir.path().to_str().expect("utf8 path"),
            "--poll-interval-sec",
            "1",
            "--heartbeat-timeout-sec",
            "2",
            "--max-ticks",
            "5",
            "--allow-unverified",
            "--loopback-fapi-url",
            &base_url,
        ])
        .output()
        .expect("run klines-outage watchdog test");

    assert!(
        out.status.success(),
        "klines-outage run failed:\nstdout={}\nstderr={}",
        String::from_utf8_lossy(&out.stdout),
        String::from_utf8_lossy(&out.stderr)
    );

    let status_text =
        fs::read_to_string(dir.path().join("latest-status.json")).expect("read status");
    let status: Value = serde_json::from_str(&status_text).expect("parse status");
    assert_eq!(status["tick_count"].as_u64(), Some(5));
    assert_eq!(status["risk_halted"].as_bool(), Some(true));
    assert_eq!(status["halt_cause"].as_str(), Some("StaleMarketData"));
    assert_eq!(
        status["risk_mode"].as_str(),
        Some("Halted(StaleMarketData)")
    );
    assert!(status["halt_epoch"].as_u64().unwrap_or(0) >= 1);

    let snap_text =
        fs::read_to_string(dir.path().join("state.snapshot.json")).expect("read snapshot");
    let snap: Value = serde_json::from_str(&snap_text).expect("parse snapshot");
    assert_eq!(snap["risk_gate"]["halted"].as_bool(), Some(true));
    assert!(snap["risk_gate"]["epoch"].as_u64().unwrap_or(0) >= 1);

    state.stop.store(true, Ordering::Release);
    handle.join().expect("join mock server");
}
