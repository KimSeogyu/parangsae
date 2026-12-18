//! Behavioral and invariant tests for the H06 cross-sectional funding-spread
//! paper engine (`xsec_funding`) and `xsec_funding_paper_live` binary.

#![forbid(unsafe_code)]
#![deny(clippy::float_arithmetic)]
#![deny(clippy::cast_precision_loss)]

use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::io::{Read, Write};
use std::net::TcpListener;
use std::process::Command;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::thread;
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use parangsae_backtest::xsec_funding::{
    compute_funding_pnl_ticks, compute_target_weights_bps, default_telemetry_wal_config,
    LivePerpQuote, XsecFundingConfig, XsecFundingSession, XsecFundingWalRecord,
};
use parangsae_backtest::FundingStamp;
use parangsae_core::{Ratio, Symbol, UtcMicros, SCALE};
use serde_json::Value;
use tempfile::tempdir;

const BIN_PATH: &str = env!("CARGO_BIN_EXE_xsec_funding_paper_live");
const HOUR_MS: i64 = 3_600_000;
const HOUR_US: i64 = 3_600_000_000;
const USDT_SCALE: i64 = 100_000_000;

fn sym(s: &str) -> Symbol {
    Symbol::new(s).expect("valid symbol")
}

fn eight_symbols() -> Vec<Symbol> {
    [
        "BTCUSDT", "ETHUSDT", "SOLUSDT", "BNBUSDT", "XRPUSDT", "DOGEUSDT", "ADAUSDT", "AVAXUSDT",
    ]
    .into_iter()
    .map(sym)
    .collect()
}

fn base_config() -> XsecFundingConfig {
    XsecFundingConfig {
        symbols: eight_symbols(),
        initial_usdt_ticks: 20_000 * USDT_SCALE,
        top_k: 2,
        leg_weight_bps: 1_250,
        rebalance_hours: 72,
        funding_window_hours: 72,
        fee_bps: 5,
        slippage_bps: 2,
        max_drawdown_bps: 1_000,
    }
}

fn stamp(funding_time_ms: i64, available_delay_ms: i64, rate_ticks: i64) -> FundingStamp {
    FundingStamp {
        funding_time: UtcMicros::from_micros(funding_time_ms * 1_000),
        available: UtcMicros::from_micros((funding_time_ms + available_delay_ms) * 1_000),
        rate: Ratio::from_ticks(rate_ticks),
        interval_hours: 8,
    }
}

fn uniform_quotes(price_usd: i64, spread_ticks: i64) -> BTreeMap<Symbol, LivePerpQuote> {
    let mid = price_usd * USDT_SCALE;
    eight_symbols()
        .into_iter()
        .map(|s| {
            let q = LivePerpQuote::new(mid - spread_ticks, mid + spread_ticks, mid)
                .expect("valid quote");
            (s, q)
        })
        .collect()
}

fn assert_conservation(session: &XsecFundingSession) {
    let state = session.state();
    let mut mtm_sum: i128 = 0;
    for (k, &pos) in &state.positions_ticks {
        if pos != 0 {
            let mark = state.last_quotes[k].mark_ticks;
            mtm_sum += i128::from(pos) * i128::from(mark) / SCALE;
        }
    }
    let eq = state.equity_ticks().expect("equity");
    assert_eq!(i128::from(eq), i128::from(state.cash_ticks) + mtm_sum);
}

#[test]
fn deterministic_ranking_tie_breaking_and_net_zero_weights() {
    let symbols = eight_symbols();
    // Create ties on both high side and low side to verify alphabetical tie-breaking:
    // ADAUSDT == BTCUSDT == +30_000 (sorted asc -> ADAUSDT, BTCUSDT get short -1250)
    // AVAXUSDT == DOGEUSDT == +30_000 -> middle 0!
    // ETHUSDT == SOLUSDT == -10_000, XRPUSDT == -20_000, BNBUSDT == -20_000
    // Bottom 2 sorted asc: BNBUSDT, XRPUSDT? Let's verify exact ordering:
    // Desc by rate, Asc by symbol:
    // 1. ADAUSDT (+30_000) -> short -1250
    // 2. AVAXUSDT (+30_000) -> short -1250
    // 3. BTCUSDT (+30_000) -> 0
    // 4. DOGEUSDT (+30_000) -> 0
    // 5. ETHUSDT (-10_000) -> 0
    // 6. SOLUSDT (-10_000) -> 0
    // 7. BNBUSDT (-20_000) -> long +1250
    // 8. XRPUSDT (-20_000) -> long +1250
    let trailing = BTreeMap::from([
        ("ADAUSDT".to_owned(), 30_000),
        ("AVAXUSDT".to_owned(), 30_000),
        ("BTCUSDT".to_owned(), 30_000),
        ("DOGEUSDT".to_owned(), 30_000),
        ("ETHUSDT".to_owned(), -10_000),
        ("SOLUSDT".to_owned(), -10_000),
        ("BNBUSDT".to_owned(), -20_000),
        ("XRPUSDT".to_owned(), -20_000),
    ]);

    let weights = compute_target_weights_bps(&symbols, &trailing, 2, 1_250);
    assert_eq!(weights["ADAUSDT"], -1_250);
    assert_eq!(weights["AVAXUSDT"], -1_250);
    assert_eq!(weights["BTCUSDT"], 0);
    assert_eq!(weights["DOGEUSDT"], 0);
    assert_eq!(weights["ETHUSDT"], 0);
    assert_eq!(weights["SOLUSDT"], 0);
    assert_eq!(weights["BNBUSDT"], 1_250);
    assert_eq!(weights["XRPUSDT"], 1_250);

    let net_sum: i64 = weights.values().copied().sum();
    assert_eq!(net_sum, 0);
    let gross_sum: i64 = weights.values().map(|w| w.abs()).sum();
    assert_eq!(gross_sum, 5_000);
}

#[test]
fn conservation_and_fee_plus_funding_accounting() {
    let dir = tempdir().expect("tempdir");
    let cfg = base_config();
    let t0_ms: i64 = 1_750_000_000_000;
    let t0_us = t0_ms * 1_000;

    let mut session =
        XsecFundingSession::open_or_recover(dir.path(), cfg, default_telemetry_wal_config(), t0_us)
            .expect("open session");

    // Pre-launch 72h history: BTC/ETH highest, ADA/AVAX lowest, rest 0.
    // Must seed trailing ranking WITHOUT crediting any historical PnL.
    let mut seed = BTreeMap::new();
    seed.insert(
        sym("BTCUSDT"),
        vec![
            stamp(t0_ms - 16 * HOUR_MS, 60_000, 50_000),
            stamp(t0_ms - 8 * HOUR_MS, 60_000, 50_000),
        ],
    );
    seed.insert(
        sym("ETHUSDT"),
        vec![stamp(t0_ms - 8 * HOUR_MS, 60_000, 80_000)],
    );
    seed.insert(
        sym("ADAUSDT"),
        vec![stamp(t0_ms - 8 * HOUR_MS, 60_000, -40_000)],
    );
    seed.insert(
        sym("AVAXUSDT"),
        vec![stamp(t0_ms - 8 * HOUR_MS, 60_000, -30_000)],
    );
    for (s, stamps) in &seed {
        session.seed_funding_history(s, stamps).expect("seed");
    }

    // Zero-spread quotes at $100.00 so mark == bid == ask for exact closed-form fee+funding audit.
    let quotes = uniform_quotes(100, 0);
    let outcome = session
        .on_tick(t0_us, &quotes, &BTreeMap::new())
        .expect("tick 1");
    assert!(outcome.rebalanced);
    assert_eq!(outcome.funding_pnl_ticks, 0);
    assert_eq!(outcome.executed_trades.len(), 4);
    assert_eq!(outcome.target_weights_bps["BTCUSDT"], -1_250);
    assert_eq!(outcome.target_weights_bps["ETHUSDT"], -1_250);
    assert_eq!(outcome.target_weights_bps["ADAUSDT"], 1_250);
    assert_eq!(outcome.target_weights_bps["AVAXUSDT"], 1_250);
    assert_conservation(&session);

    // At constant price P=$100: net_pnl == total_funding - total_fees - total_slippage.
    let st = session.state();
    assert_eq!(
        outcome.equity_ticks - st.initial_usdt_ticks,
        st.total_funding_ticks - st.total_fees_ticks - st.total_slippage_ticks
    );
    assert!(st.total_fees_ticks > 0);
    assert!(st.total_slippage_ticks > 0);

    // Advance 8 hours and emit post-launch funding events (BTC +10 bps = 100_000 ticks, ADA +10 bps).
    // Short BTC (+rate) -> receives funding; Long ADA (+rate) -> pays funding.
    let t1_ms = t0_ms + 8 * HOUR_MS;
    let t1_us = (t1_ms + 120_000) * 1_000;
    let mut funding1 = BTreeMap::new();
    funding1.insert(sym("BTCUSDT"), vec![stamp(t1_ms, 60_000, 100_000)]);
    funding1.insert(sym("ADAUSDT"), vec![stamp(t1_ms, 60_000, 100_000)]);

    let out2 = session
        .on_tick(t1_us, &quotes, &funding1)
        .expect("tick 2 funding");
    assert!(!out2.rebalanced);
    assert_eq!(out2.settled_funding.len(), 2);

    let btc_pnl = out2
        .settled_funding
        .iter()
        .find(|f| f.symbol == "BTCUSDT")
        .expect("btc funding")
        .funding_pnl_ticks;
    let ada_pnl = out2
        .settled_funding
        .iter()
        .find(|f| f.symbol == "ADAUSDT")
        .expect("ada funding")
        .funding_pnl_ticks;
    assert!(btc_pnl > 0, "short collects positive funding");
    assert!(ada_pnl < 0, "long pays positive funding");

    // Verify exact formula match on short BTC and long ADA.
    let btc_pos = session.state().positions_ticks["BTCUSDT"];
    let expected_btc_pnl = compute_funding_pnl_ticks(btc_pos, 100 * USDT_SCALE, 100_000).unwrap();
    assert_eq!(btc_pnl, expected_btc_pnl);
    assert_conservation(&session);

    let st2 = session.state();
    assert_eq!(
        out2.equity_ticks - st2.initial_usdt_ticks,
        st2.total_funding_ticks - st2.total_fees_ticks - st2.total_slippage_ticks
    );
}

#[test]
fn funding_idempotency_across_restart_and_prestart_history_exclusion() {
    let dir = tempdir().expect("tempdir");
    let cfg = base_config();
    let t0_ms: i64 = 1_750_000_000_000;
    let t0_us = t0_ms * 1_000;
    let quotes = uniform_quotes(100, 5_000_000);

    let prestart_stamp = stamp(t0_ms - 4 * HOUR_MS, 60_000, 250_000);
    let poststart_stamp = stamp(t0_ms + 4 * HOUR_MS, 60_000, 250_000);
    // Future availability: available_us > t1_us must not settle on t1.
    let unavail_stamp = stamp(t0_ms + 8 * HOUR_MS, 600_000, 500_000);

    let (cash_after_t1, funding_after_t1, pos_btc_after_t1) = {
        let mut session = XsecFundingSession::open_or_recover(
            dir.path(),
            cfg.clone(),
            default_telemetry_wal_config(),
            t0_us,
        )
        .expect("open 1");

        // Feed prestart history directly on first tick: must rank BTC short without crediting PnL.
        let mut f0 = BTreeMap::new();
        f0.insert(sym("BTCUSDT"), vec![prestart_stamp]);
        f0.insert(
            sym("ETHUSDT"),
            vec![stamp(t0_ms - 4 * HOUR_MS, 60_000, 150_000)],
        );
        f0.insert(
            sym("ADAUSDT"),
            vec![stamp(t0_ms - 4 * HOUR_MS, 60_000, -100_000)],
        );
        f0.insert(
            sym("AVAXUSDT"),
            vec![stamp(t0_ms - 4 * HOUR_MS, 60_000, -80_000)],
        );

        let o0 = session.on_tick(t0_us, &quotes, &f0).expect("t0");
        assert_eq!(o0.funding_pnl_ticks, 0);
        assert_eq!(session.state().total_funding_ticks, 0);
        assert_eq!(o0.target_weights_bps["BTCUSDT"], -1_250);

        let t1_us = (t0_ms + 8 * HOUR_MS + 120_000) * 1_000;
        let mut f1 = BTreeMap::new();
        f1.insert(
            sym("BTCUSDT"),
            vec![prestart_stamp, poststart_stamp, unavail_stamp],
        );
        let o1 = session.on_tick(t1_us, &quotes, &f1).expect("t1");
        assert_eq!(o1.settled_funding.len(), 1);
        assert_eq!(o1.settled_funding[0].funding_time_ms, t0_ms + 4 * HOUR_MS);
        assert!(o1.funding_pnl_ticks > 0);

        let st = session.state().clone();
        session.shutdown().expect("shutdown 1");
        (
            st.cash_ticks,
            st.total_funding_ticks,
            st.positions_ticks["BTCUSDT"],
        )
    };

    // Recover from disk and replay the exact same funding stamps: zero duplicate funding PnL, zero extra trades.
    {
        let mut recovered = XsecFundingSession::open_or_recover(
            dir.path(),
            cfg,
            default_telemetry_wal_config(),
            t0_us + 9 * HOUR_US,
        )
        .expect("recover");
        assert_eq!(recovered.state().cash_ticks, cash_after_t1);
        assert_eq!(recovered.state().total_funding_ticks, funding_after_t1);
        assert_eq!(
            recovered.state().positions_ticks["BTCUSDT"],
            pos_btc_after_t1
        );

        let mut f_replay = BTreeMap::new();
        f_replay.insert(sym("BTCUSDT"), vec![prestart_stamp, poststart_stamp]);
        let o_replay = recovered
            .on_tick((t0_ms + 8 * HOUR_MS + 180_000) * 1_000, &quotes, &f_replay)
            .expect("replay tick");
        assert_eq!(o_replay.settled_funding.len(), 0);
        assert_eq!(o_replay.funding_pnl_ticks, 0);
        assert!(!o_replay.rebalanced);
        assert_eq!(recovered.state().cash_ticks, cash_after_t1);
        assert_eq!(recovered.state().total_funding_ticks, funding_after_t1);

        // Verify decisions.wal contains NO idle tick lines (only Rebalance + FundingSettled).
        let wal_text = fs::read_to_string(recovered.wal_path()).expect("read wal");
        let wal_lines: Vec<XsecFundingWalRecord> = wal_text
            .lines()
            .filter(|l| !l.trim().is_empty())
            .map(|l| serde_json::from_str(l).expect("valid wal json"))
            .collect();
        assert_eq!(wal_lines.len(), 2);
        recovered.shutdown().expect("shutdown 2");
    }
}

#[test]
fn drift_deadband_skips_small_rebalance_but_executes_exits_and_sign_flips() {
    let dir = tempdir().expect("tempdir");
    let cfg = base_config();
    let t0_ms: i64 = 1_750_000_000_000;
    let t0_us = t0_ms * 1_000;

    let mut session =
        XsecFundingSession::open_or_recover(dir.path(), cfg, default_telemetry_wal_config(), t0_us)
            .expect("open");

    let mut f0 = BTreeMap::new();
    f0.insert(
        sym("BTCUSDT"),
        vec![stamp(t0_ms - 8 * HOUR_MS, 60_000, 100_000)],
    );
    f0.insert(
        sym("ETHUSDT"),
        vec![stamp(t0_ms - 8 * HOUR_MS, 60_000, 90_000)],
    );
    f0.insert(
        sym("ADAUSDT"),
        vec![stamp(t0_ms - 8 * HOUR_MS, 60_000, -100_000)],
    );
    f0.insert(
        sym("AVAXUSDT"),
        vec![stamp(t0_ms - 8 * HOUR_MS, 60_000, -90_000)],
    );

    let quotes0 = uniform_quotes(100, 100_000);
    let o0 = session.on_tick(t0_us, &quotes0, &f0).expect("t0");
    assert_eq!(o0.executed_trades.len(), 4);
    let btc_pos_0 = session.state().positions_ticks["BTCUSDT"];
    let eth_pos_0 = session.state().positions_ticks["ETHUSDT"];

    // 72h later: ETH stays short (-1250 bps) with tiny price drift (<200 bps weight drift) -> skipped!
    // BTC flips to bottom (+1250 bps) -> sign flip MUST execute!
    // SOL moves into top short (-1250 bps) -> entry MUST execute!
    // ADA moves to middle (0 bps) -> exit MUST execute!
    let t1_ms = t0_ms + 72 * HOUR_MS;
    let t1_us = (t1_ms + 120_000) * 1_000;
    let mut f1 = BTreeMap::new();
    f1.insert(
        sym("SOLUSDT"),
        vec![stamp(t1_ms - 8 * HOUR_MS, 60_000, 120_000)],
    );
    f1.insert(
        sym("ETHUSDT"),
        vec![stamp(t1_ms - 8 * HOUR_MS, 60_000, 90_000)],
    );
    f1.insert(
        sym("BTCUSDT"),
        vec![stamp(t1_ms - 8 * HOUR_MS, 60_000, -110_000)],
    );
    f1.insert(
        sym("AVAXUSDT"),
        vec![stamp(t1_ms - 8 * HOUR_MS, 60_000, -95_000)],
    );

    // Slight mark bump on ETH (+2%) so its weight shifts only ~25 bps (<200 bps deadband).
    let mut quotes1 = uniform_quotes(100, 100_000);
    quotes1.insert(
        sym("ETHUSDT"),
        LivePerpQuote::new(101_900_000 * 100, 102_100_000 * 100, 102 * USDT_SCALE).unwrap(),
    );

    let o1 = session.on_tick(t1_us, &quotes1, &f1).expect("t1");
    assert!(o1.rebalanced);
    // ETH unchanged-sign leg must NOT have traded.
    assert!(!o1.executed_trades.iter().any(|t| t.symbol == "ETHUSDT"));
    assert_eq!(session.state().positions_ticks["ETHUSDT"], eth_pos_0);
    // BTC flipped from short to long.
    assert!(btc_pos_0 < 0);
    assert!(session.state().positions_ticks["BTCUSDT"] > 0);
    // ADA exited to flat.
    assert_eq!(session.state().positions_ticks["ADAUSDT"], 0);
    // SOL entered short.
    assert!(session.state().positions_ticks["SOLUSDT"] < 0);
    // Sign check on fills: short/sell executes at bid, buy/cover executes at ask.
    for tr in &o1.executed_trades {
        let q = quotes1[&sym(&tr.symbol)];
        if tr.delta_qty_ticks > 0 {
            assert_eq!(tr.fill_price_ticks, q.ask_ticks);
        } else {
            assert_eq!(tr.fill_price_ticks, q.bid_ticks);
        }
    }
    assert_conservation(&session);
}

#[test]
fn drawdown_guard_flattens_positions_and_latches_halt() {
    let dir = tempdir().expect("tempdir");
    let cfg = base_config();
    let t0_ms: i64 = 1_750_000_000_000;
    let t0_us = t0_ms * 1_000;

    let mut session =
        XsecFundingSession::open_or_recover(dir.path(), cfg, default_telemetry_wal_config(), t0_us)
            .expect("open");

    let mut f0 = BTreeMap::new();
    f0.insert(
        sym("BTCUSDT"),
        vec![stamp(t0_ms - 8 * HOUR_MS, 60_000, 100_000)],
    );
    f0.insert(
        sym("ETHUSDT"),
        vec![stamp(t0_ms - 8 * HOUR_MS, 60_000, 80_000)],
    );
    f0.insert(
        sym("ADAUSDT"),
        vec![stamp(t0_ms - 8 * HOUR_MS, 60_000, -100_000)],
    );
    f0.insert(
        sym("AVAXUSDT"),
        vec![stamp(t0_ms - 8 * HOUR_MS, 60_000, -80_000)],
    );

    let quotes0 = uniform_quotes(100, 100_000);
    let o0 = session.on_tick(t0_us, &quotes0, &f0).expect("t0");
    assert!(!o0.risk_halted);

    // Crash the two long legs (ADA, AVAX) by 90% so portfolio equity drops >10% (max_drawdown_bps = 1000).
    let mut crash_quotes = quotes0;
    crash_quotes.insert(
        sym("ADAUSDT"),
        LivePerpQuote::new(9_900_000 * 100, 10_100_000 * 100, 10 * USDT_SCALE).unwrap(),
    );
    crash_quotes.insert(
        sym("AVAXUSDT"),
        LivePerpQuote::new(9_900_000 * 100, 10_100_000 * 100, 10 * USDT_SCALE).unwrap(),
    );

    let o1 = session
        .on_tick(t0_us + 60_000_000, &crash_quotes, &BTreeMap::new())
        .expect("crash tick");
    assert!(o1.risk_halted);
    assert_eq!(o1.halt_cause.as_deref(), Some("MaxDrawdown"));
    assert_eq!(session.state().halt_epoch, 1);
    assert_eq!(o1.executed_trades.len(), 4);
    for pos in session.state().positions_ticks.values() {
        assert_eq!(*pos, 0);
    }
    assert_conservation(&session);

    // Subsequent tick past 72h must stay halted and execute zero trades.
    let o2 = session
        .on_tick(t0_us + 73 * HOUR_US, &crash_quotes, &BTreeMap::new())
        .expect("post halt tick");
    assert!(o2.risk_halted);
    assert!(!o2.rebalanced);
    assert!(o2.executed_trades.is_empty());
}

#[test]
fn binary_refuses_launch_without_allow_unverified_and_validates_config() {
    let dir = tempdir().expect("tempdir");

    let out_no_flag = Command::new(BIN_PATH)
        .args(["--state-dir", dir.path().to_str().expect("utf8 path")])
        .output()
        .expect("run binary");
    assert!(!out_no_flag.status.success());
    let stderr = String::from_utf8_lossy(&out_no_flag.stderr);
    assert!(
        stderr.contains("--allow-unverified"),
        "expected --allow-unverified refusal, got: {stderr}"
    );
    assert!(!dir.path().join("latest-status.json").exists());

    let out_bad_topk = Command::new(BIN_PATH)
        .args([
            "--allow-unverified",
            "--state-dir",
            dir.path().to_str().expect("utf8 path"),
            "--symbols",
            "BTCUSDT,ETHUSDT",
            "--top-k",
            "2",
        ])
        .output()
        .expect("run binary");
    assert!(!out_bad_topk.status.success());
}

fn now_utc_ms() -> u64 {
    u64::try_from(
        SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .expect("after epoch")
            .as_millis(),
    )
    .expect("u64 ms")
}

fn parse_query(path: &str) -> (&str, BTreeMap<String, String>) {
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

fn spawn_mock_fapi(stop: Arc<AtomicBool>) -> (String, thread::JoinHandle<()>) {
    let listener = TcpListener::bind("127.0.0.1:0").expect("bind loopback");
    listener.set_nonblocking(true).expect("nonblocking");
    let addr = listener.local_addr().expect("addr");
    let base_url = format!("http://{addr}");

    let handle = thread::spawn(move || {
        let symbols = [
            ("BTCUSDT", "90000.00", "90010.00", "90005.00", "0.00050000"),
            ("ETHUSDT", "3000.00", "3001.00", "3000.50", "0.00040000"),
            ("SOLUSDT", "150.00", "150.10", "150.05", "0.00010000"),
            ("BNBUSDT", "600.00", "600.20", "600.10", "0.00005000"),
            ("XRPUSDT", "2.00", "2.01", "2.005", "0.00001000"),
            ("DOGEUSDT", "0.20", "0.201", "0.2005", "-0.00005000"),
            ("ADAUSDT", "0.80", "0.801", "0.8005", "-0.00030000"),
            ("AVAXUSDT", "30.00", "30.05", "30.02", "-0.00040000"),
        ];

        while !stop.load(Ordering::Acquire) {
            match listener.accept() {
                Ok((mut stream, _)) => {
                    let _ = stream.set_read_timeout(Some(Duration::from_secs(2)));
                    let mut buf = [0u8; 4096];
                    let n = stream.read(&mut buf).unwrap_or(0);
                    let req = String::from_utf8_lossy(&buf[..n]);
                    let path = req
                        .lines()
                        .next()
                        .and_then(|l| l.split_whitespace().nth(1))
                        .unwrap_or("/");
                    let (route, params) = parse_query(path);
                    let now_ms = now_utc_ms();
                    let next_fund = now_ms + 4 * 3_600_000;

                    let (status, body) = match route {
                        "/fapi/v1/time" => ("200 OK", format!(r#"{{"serverTime":{now_ms}}}"#)),
                        "/fapi/v1/ticker/bookTicker" => {
                            let rows: Vec<String> = symbols
                                .iter()
                                .map(|(s, bid, ask, _, _)| {
                                    format!(
                                        r#"{{"symbol":"{s}","bidPrice":"{bid}","askPrice":"{ask}"}}"#
                                    )
                                })
                                .collect();
                            ("200 OK", format!("[{}]", rows.join(",")))
                        }
                        "/fapi/v1/premiumIndex" => {
                            let rows: Vec<String> = symbols
                                .iter()
                                .map(|(s, _, _, mark, rate)| {
                                    format!(
                                        r#"{{"symbol":"{s}","markPrice":"{mark}","indexPrice":"{mark}","lastFundingRate":"{rate}","nextFundingTime":{next_fund}}}"#
                                    )
                                })
                                .collect();
                            ("200 OK", format!("[{}]", rows.join(",")))
                        }
                        "/fapi/v1/fundingRate" => {
                            let target = params
                                .get("symbol")
                                .map(String::as_str)
                                .unwrap_or("BTCUSDT");
                            let rate = symbols
                                .iter()
                                .find(|(s, _, _, _, _)| *s == target)
                                .map(|(_, _, _, _, r)| *r)
                                .unwrap_or("0.00010000");
                            let anchor = (now_ms / (8 * 3_600_000)) * (8 * 3_600_000);
                            let t0 = anchor - 16 * 3_600_000;
                            let t1 = anchor - 8 * 3_600_000;
                            let body = format!(
                                r#"[{{"symbol":"{target}","fundingTime":{t0},"fundingRate":"{rate}"}},{{"symbol":"{target}","fundingTime":{t1},"fundingRate":"{rate}"}}]"#
                            );
                            ("200 OK", body)
                        }
                        _ => ("404 Not Found", r#"{"msg":"not found"}"#.to_owned()),
                    };

                    let resp = format!(
                        "HTTP/1.1 {status}\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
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

#[test]
fn binary_end_to_end_loopback_writes_status_heartbeat_and_compact_wal() {
    let dir = tempdir().expect("tempdir");
    let stop = Arc::new(AtomicBool::new(false));
    let (base_url, server_handle) = spawn_mock_fapi(Arc::clone(&stop));

    let run1 = Command::new(BIN_PATH)
        .args([
            "--allow-unverified",
            "--state-dir",
            dir.path().to_str().expect("utf8 path"),
            "--poll-interval-sec",
            "1",
            "--max-ticks",
            "2",
            "--loopback-fapi-url",
            &base_url,
        ])
        .output()
        .expect("run binary 1");
    assert!(
        run1.status.success(),
        "run1 failed: stdout={} stderr={}",
        String::from_utf8_lossy(&run1.stdout),
        String::from_utf8_lossy(&run1.stderr)
    );

    let status_text =
        fs::read_to_string(dir.path().join("latest-status.json")).expect("read latest-status");
    let status: Value = serde_json::from_str(&status_text).expect("valid status json");
    assert_eq!(status["strategy"], "xsec_funding");
    assert_eq!(status["strategy_provenance"], "UNVERIFIED_MANUAL");
    assert_eq!(status["risk_halted"], false);
    assert!(status["halt_cause"].is_null());
    assert_eq!(status["risk_mode"], "Normal");
    assert_eq!(status["halt_epoch"], 0);
    assert_eq!(status["initial_usdt_ticks"], 20_000 * USDT_SCALE);
    assert_eq!(status["trades_executed"], 4);
    assert_eq!(status["total_funding_ticks"], 0);
    assert!(status["total_fees_ticks"].as_i64().unwrap_or(0) > 0);
    assert_eq!(status["bars_evaluated"], 2);

    let syms = status["symbols"].as_object().expect("symbols obj");
    assert_eq!(syms.len(), 8);
    assert_eq!(syms["BTCUSDT"]["target_weight_bps"], -1_250);
    assert_eq!(syms["ETHUSDT"]["target_weight_bps"], -1_250);
    assert_eq!(syms["ADAUSDT"]["target_weight_bps"], 1_250);
    assert_eq!(syms["AVAXUSDT"]["target_weight_bps"], 1_250);
    assert!(
        syms["BTCUSDT"]["trailing_72h_funding_ticks"]
            .as_i64()
            .unwrap()
            > 0
    );
    assert!(syms["BTCUSDT"]["position_ticks"].as_i64().unwrap() < 0);
    assert!(syms["AVAXUSDT"]["position_ticks"].as_i64().unwrap() > 0);
    assert!(syms["BTCUSDT"]["mark_price_ticks"].as_i64().unwrap() > 0);

    let hb_text = fs::read_to_string(dir.path().join("heartbeat.epoch")).expect("read heartbeat");
    let hb_epoch: u64 = hb_text.trim().parse().expect("u64 heartbeat");
    assert!(hb_epoch > 1_700_000_000);

    let wal_lines_1: BTreeSet<String> = fs::read_to_string(dir.path().join("decisions.wal"))
        .expect("read wal")
        .lines()
        .filter(|l| !l.trim().is_empty())
        .map(str::to_owned)
        .collect();
    // Only 1 event (initial rebalance), zero idle tick lines on tick 2.
    assert_eq!(wal_lines_1.len(), 1);

    // Restart on same state-dir: must recover positions and NOT add idle lines or duplicate trades.
    let run2 = Command::new(BIN_PATH)
        .args([
            "--allow-unverified",
            "--state-dir",
            dir.path().to_str().expect("utf8 path"),
            "--poll-interval-sec",
            "1",
            "--max-ticks",
            "1",
            "--loopback-fapi-url",
            &base_url,
        ])
        .output()
        .expect("run binary 2");
    assert!(run2.status.success());

    let status2: Value = serde_json::from_str(
        &fs::read_to_string(dir.path().join("latest-status.json")).expect("read status 2"),
    )
    .expect("json 2");
    assert_eq!(status2["trades_executed"], 4);

    let wal_lines_2: Vec<String> = fs::read_to_string(dir.path().join("decisions.wal"))
        .expect("read wal 2")
        .lines()
        .filter(|l| !l.trim().is_empty())
        .map(str::to_owned)
        .collect();
    assert_eq!(wal_lines_2.len(), 1);

    stop.store(true, Ordering::Release);
    let _ = server_handle.join();
}
