//! Integration and behavioral tests for H04 COIN-M quarterly delivery contango carry
//! (`parangsae_backtest::cm_delivery` and `cm_delivery_paper_live` binary).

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

use parangsae_backtest::cm_delivery::{
    compute_annualized_contango_bps, compute_annualized_contango_bps_direct, compute_basis_bps,
    compute_slot_mtm_ticks, parse_dapi_book_tickers, parse_dapi_exchange_info,
    spot_symbol_for_pair, CmDeliveryConfig, CmDeliverySession, DeliveryBookQuote, DeliveryContract,
    SpotBookQuote, DAY_MS, SCALE_I128, TELEMETRY_FLUSH_INTERVAL_BARS, USDT_SCALE_I64,
};
use parangsae_backtest::pm_carry::parse_book_tickers;
use parangsae_core::Symbol;
use serde_json::Value;
use tempfile::tempdir;

const BIN_PATH: &str = env!("CARGO_BIN_EXE_cm_delivery_paper_live");

fn default_test_config(initial_usdt: i64) -> CmDeliveryConfig {
    CmDeliveryConfig {
        pairs: vec!["BTCUSD".to_owned(), "ETHUSD".to_owned()],
        initial_usdt_ticks: initial_usdt * USDT_SCALE_I64,
        min_annual_contango_bps: 800,
        min_dte_days: 7,
        roll_dte_days: 1,
        entry_cost_tenths_bps: 113,
        exit_cost_tenths_bps: 113,
        max_drawdown_bps: 600,
    }
}

fn quote_pair_spot(bid_usd: i64, ask_usd: i64) -> SpotBookQuote {
    SpotBookQuote {
        bid_ticks: bid_usd * USDT_SCALE_I64,
        ask_ticks: ask_usd * USDT_SCALE_I64,
    }
}

fn quote_pair_dapi(bid_usd: i64, ask_usd: i64) -> DeliveryBookQuote {
    DeliveryBookQuote {
        bid_ticks: bid_usd * USDT_SCALE_I64,
        ask_ticks: ask_usd * USDT_SCALE_I64,
    }
}

fn now_utc_ms() -> u64 {
    u64::try_from(
        SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .expect("clock after epoch")
            .as_millis(),
    )
    .expect("u64 ms")
}

#[test]
fn contango_gate_blocks_below_800_bps_with_zero_idle_wal_and_enters_at_or_above_800_bps() {
    let dir = tempdir().expect("tempdir");
    let cfg = default_test_config(20_000);
    let mut session = CmDeliverySession::open_or_recover(dir.path(), cfg).expect("open session");

    let now_ms: i64 = 1_800_000_000_000;
    let delivery_ms = now_ms + 90 * DAY_MS;

    let contracts = vec![
        DeliveryContract {
            symbol: "BTCUSD_260626".to_owned(),
            pair: "BTCUSD".to_owned(),
            contract_type: "CURRENT_QUARTER".to_owned(),
            delivery_date_ms: delivery_ms,
        },
        DeliveryContract {
            symbol: "ETHUSD_260626".to_owned(),
            pair: "ETHUSD".to_owned(),
            contract_type: "CURRENT_QUARTER".to_owned(),
            delivery_date_ms: delivery_ms,
        },
    ];

    // 90 DTE: 1% basis (100 bps) -> 100 * 365 / 90 = 405 bps annualized (< 800 bps gate).
    let mut spot_quotes = BTreeMap::new();
    spot_quotes.insert("BTCUSDT".to_owned(), quote_pair_spot(100_000, 100_000));
    spot_quotes.insert("ETHUSDT".to_owned(), quote_pair_spot(3_000, 3_000));

    let mut dapi_quotes = BTreeMap::new();
    dapi_quotes.insert(
        "BTCUSD_260626".to_owned(),
        quote_pair_dapi(101_000, 101_000),
    );
    dapi_quotes.insert("ETHUSD_260626".to_owned(), quote_pair_dapi(3_030, 3_030));

    let blocked = session
        .step(now_ms, &contracts, &dapi_quotes, &spot_quotes)
        .expect("blocked step");
    assert_eq!(blocked.events_emitted, 0);
    assert_eq!(blocked.trades_executed, 0);
    assert!(session.positions().is_empty());
    assert_eq!(
        blocked.pairs["BTCUSD"].block_reason.as_deref(),
        Some("ContangoBelowGate")
    );
    assert_eq!(blocked.pairs["BTCUSD"].annualized_contango_bps, Some(405));
    assert_eq!(
        blocked.pairs["ETHUSD"].block_reason.as_deref(),
        Some("ContangoBelowGate")
    );
    assert_eq!(blocked.pairs["ETHUSD"].annualized_contango_bps, Some(405));

    // Compact event-only WAL: zero idle tick lines written.
    session.flush().expect("flush");
    let wal_text = fs::read_to_string(session.wal_path()).unwrap_or_default();
    assert!(
        wal_text.trim().is_empty(),
        "idle tick must not write to decisions.wal, got: {wal_text}"
    );

    // Raise contango to 2% basis (200 bps) over 90 days -> 811 bps annualized (>= 800 bps gate).
    dapi_quotes.insert(
        "BTCUSD_260626".to_owned(),
        quote_pair_dapi(102_000, 102_000),
    );
    dapi_quotes.insert("ETHUSD_260626".to_owned(), quote_pair_dapi(3_060, 3_060));

    let entered = session
        .step(now_ms + 15_000, &contracts, &dapi_quotes, &spot_quotes)
        .expect("entry step");
    assert_eq!(entered.events_emitted, 2);
    assert_eq!(entered.trades_executed, 2);
    assert_eq!(session.positions().len(), 2);
    assert_eq!(entered.pairs["BTCUSD"].block_reason, None);
    assert_eq!(entered.pairs["ETHUSD"].block_reason, None);

    // Verify 50% equal-slot allocation bounded by cash and 11.3 bps entry cost.
    let btc_pos = &session.positions()["BTCUSD"];
    assert_eq!(btc_pos.coin_qty_ticks, 10_000_000); // $10,000 / $100,000 = 0.1 BTC
    assert_eq!(btc_pos.spot_entry_ticks, 100_000 * USDT_SCALE_I64);
    assert_eq!(btc_pos.fut_entry_ticks, 102_000 * USDT_SCALE_I64);

    let wal_after = fs::read_to_string(session.wal_path()).expect("read wal");
    let lines: Vec<&str> = wal_after.lines().filter(|l| !l.trim().is_empty()).collect();
    assert_eq!(
        lines.len(),
        2,
        "only 2 Open events should be in decisions.wal"
    );

    session.shutdown().expect("shutdown");
}

#[test]
fn one_x_coin_m_rally_invariance_holds_under_fifty_percent_spot_and_futures_rally() {
    let dir = tempdir().expect("tempdir");
    let cfg = default_test_config(20_000);
    let mut session = CmDeliverySession::open_or_recover(dir.path(), cfg).expect("open session");

    let now_ms: i64 = 1_800_000_000_000;
    let delivery_ms = now_ms + 60 * DAY_MS;

    let contracts = vec![
        DeliveryContract {
            symbol: "BTCUSD_260626".to_owned(),
            pair: "BTCUSD".to_owned(),
            contract_type: "CURRENT_QUARTER".to_owned(),
            delivery_date_ms: delivery_ms,
        },
        DeliveryContract {
            symbol: "ETHUSD_260626".to_owned(),
            pair: "ETHUSD".to_owned(),
            contract_type: "CURRENT_QUARTER".to_owned(),
            delivery_date_ms: delivery_ms,
        },
    ];

    let mut spot_quotes = BTreeMap::new();
    spot_quotes.insert("BTCUSDT".to_owned(), quote_pair_spot(100_000, 100_000));
    spot_quotes.insert("ETHUSDT".to_owned(), quote_pair_spot(4_000, 4_000));

    // 2% basis over 60 days = 1216 bps annualized.
    let mut dapi_quotes = BTreeMap::new();
    dapi_quotes.insert(
        "BTCUSD_260626".to_owned(),
        quote_pair_dapi(102_000, 102_000),
    );
    dapi_quotes.insert("ETHUSD_260626".to_owned(), quote_pair_dapi(4_080, 4_080));

    let entry = session
        .step(now_ms, &contracts, &dapi_quotes, &spot_quotes)
        .expect("entry");
    let entry_equity = entry.equity_ticks;
    // Entry cost: ~11.3 bps on deployed capital -> equity ~ $19,977.42
    assert!(entry_equity < 20_000 * USDT_SCALE_I64);
    assert!(entry_equity > 19_970 * USDT_SCALE_I64);

    // Spot and futures both rally +50% with constant 2% basis (zero borrow interest).
    spot_quotes.insert("BTCUSDT".to_owned(), quote_pair_spot(150_000, 150_000));
    spot_quotes.insert("ETHUSDT".to_owned(), quote_pair_spot(6_000, 6_000));
    dapi_quotes.insert(
        "BTCUSD_260626".to_owned(),
        quote_pair_dapi(153_000, 153_000),
    );
    dapi_quotes.insert("ETHUSD_260626".to_owned(), quote_pair_dapi(6_120, 6_120));

    let rallied = session
        .step(now_ms + 10 * DAY_MS, &contracts, &dapi_quotes, &spot_quotes)
        .expect("rallied step");
    assert_eq!(rallied.events_emitted, 0);
    // Exact 1x inverse invariance: equity after +50% rally equals entry equity!
    assert_eq!(rallied.equity_ticks, entry_equity);
    assert_eq!(rallied.total_fees_ticks, entry.total_fees_ticks);

    // Also verify direct MTM helper against extreme large-notional numbers (no i128 overflow).
    let mtm = compute_slot_mtm_ticks(
        100_000_000_000, // 1,000 coins
        150_000 * USDT_SCALE_I64,
        102_000 * USDT_SCALE_I64,
        153_000 * USDT_SCALE_I64,
    )
    .expect("no overflow");
    assert_eq!(mtm, 100_000_000 * USDT_SCALE_I64);

    session.shutdown().expect("shutdown");
}

#[test]
fn roll_early_unwinds_at_live_quotes_and_reenters_next_quarter() {
    let dir = tempdir().expect("tempdir");
    let cfg = CmDeliveryConfig {
        pairs: vec!["BTCUSD".to_owned()],
        initial_usdt_ticks: 10_000 * USDT_SCALE_I64,
        min_annual_contango_bps: 800,
        min_dte_days: 7,
        roll_dte_days: 1,
        entry_cost_tenths_bps: 113,
        exit_cost_tenths_bps: 113,
        max_drawdown_bps: 600,
    };
    let mut session = CmDeliverySession::open_or_recover(dir.path(), cfg).expect("open session");

    let t0: i64 = 1_800_000_000_000;
    let q1_delivery = t0 + 30 * DAY_MS;
    let q2_delivery = t0 + 120 * DAY_MS;

    let contracts = vec![
        DeliveryContract {
            symbol: "BTCUSD_260626".to_owned(),
            pair: "BTCUSD".to_owned(),
            contract_type: "CURRENT_QUARTER".to_owned(),
            delivery_date_ms: q1_delivery,
        },
        DeliveryContract {
            symbol: "BTCUSD_260925".to_owned(),
            pair: "BTCUSD".to_owned(),
            contract_type: "NEXT_QUARTER".to_owned(),
            delivery_date_ms: q2_delivery,
        },
    ];

    let mut spot_quotes = BTreeMap::new();
    spot_quotes.insert("BTCUSDT".to_owned(), quote_pair_spot(100_000, 100_000));

    let mut dapi_quotes = BTreeMap::new();
    // Q1: 2% basis over 30d = 2433 bps ann; Q2: 3% basis over 120d = 912 bps ann.
    // Selects Q1 (highest annualized contango).
    dapi_quotes.insert(
        "BTCUSD_260626".to_owned(),
        quote_pair_dapi(102_000, 102_000),
    );
    dapi_quotes.insert(
        "BTCUSD_260925".to_owned(),
        quote_pair_dapi(103_000, 103_000),
    );

    let step1 = session
        .step(t0, &contracts, &dapi_quotes, &spot_quotes)
        .expect("step1");
    assert_eq!(step1.events_emitted, 1);
    assert_eq!(
        session.positions()["BTCUSD"].contract_symbol,
        "BTCUSD_260626"
    );

    spot_quotes.insert("BTCUSDT".to_owned(), quote_pair_spot(129_950, 130_000));
    dapi_quotes.insert(
        "BTCUSD_260626".to_owned(),
        quote_pair_dapi(130_000, 130_100),
    );
    dapi_quotes.insert(
        "BTCUSD_260925".to_owned(),
        quote_pair_dapi(133_900, 133_900),
    );

    let q1_pos = session.positions()["BTCUSD"].clone();
    let expected_early_payoff = compute_slot_mtm_ticks(
        q1_pos.coin_qty_ticks,
        129_950 * USDT_SCALE_I64,
        q1_pos.fut_entry_ticks,
        130_100 * USDT_SCALE_I64,
    )
    .expect("early unwind payoff");
    let parity_payoff = i64::try_from(
        (i128::from(q1_pos.coin_qty_ticks) * i128::from(q1_pos.fut_entry_ticks)) / SCALE_I128,
    )
    .expect("parity payoff");
    assert!(
        expected_early_payoff < parity_payoff,
        "early roll with spread/residual basis must pay strictly less than expiry parity"
    );

    let t_roll = q1_delivery - DAY_MS;
    let step2 = session
        .step(t_roll, &contracts, &dapi_quotes, &spot_quotes)
        .expect("roll step");
    assert_eq!(step2.events_emitted, 2);
    assert_eq!(step2.trades_executed, 3);
    assert_eq!(
        session.positions()["BTCUSD"].contract_symbol,
        "BTCUSD_260925"
    );

    assert!(step2.equity_ticks > 10_140 * USDT_SCALE_I64);
    assert!(step2.equity_ticks < 10_200 * USDT_SCALE_I64);

    session.flush().expect("flush");
    let wal_text = fs::read_to_string(session.wal_path()).expect("read wal");
    let wal_events: Vec<Value> = wal_text
        .lines()
        .filter(|l| !l.trim().is_empty())
        .map(|l| serde_json::from_str(l).expect("wal json"))
        .collect();
    let kinds: Vec<&str> = wal_events
        .iter()
        .map(|v| v["kind"].as_str().expect("kind"))
        .collect();
    assert_eq!(kinds, vec!["Open", "Settle", "Open"]);
    assert_eq!(
        wal_events[1]["payoff_ticks"].as_i64(),
        Some(expected_early_payoff)
    );

    session.shutdown().expect("shutdown");
}

#[test]
fn exact_expiry_settlement_pays_inverse_parity_while_early_roll_pays_live_unwind() {
    let dir = tempdir().expect("tempdir");
    let cfg = CmDeliveryConfig {
        pairs: vec!["BTCUSD".to_owned()],
        initial_usdt_ticks: 10_000 * USDT_SCALE_I64,
        min_annual_contango_bps: 800,
        min_dte_days: 7,
        roll_dte_days: 1,
        entry_cost_tenths_bps: 0,
        exit_cost_tenths_bps: 0,
        max_drawdown_bps: 600,
    };
    let mut session = CmDeliverySession::open_or_recover(dir.path(), cfg).expect("open session");

    let t0: i64 = 1_800_000_000_000;
    let delivery_ms = t0 + 30 * DAY_MS;
    let contracts = vec![DeliveryContract {
        symbol: "BTCUSD_260626".to_owned(),
        pair: "BTCUSD".to_owned(),
        contract_type: "CURRENT_QUARTER".to_owned(),
        delivery_date_ms: delivery_ms,
    }];

    let mut spot_quotes = BTreeMap::new();
    spot_quotes.insert("BTCUSDT".to_owned(), quote_pair_spot(100_000, 100_000));
    let mut dapi_quotes = BTreeMap::new();
    dapi_quotes.insert(
        "BTCUSD_260626".to_owned(),
        quote_pair_dapi(102_000, 102_000),
    );

    session
        .step(t0, &contracts, &dapi_quotes, &spot_quotes)
        .expect("entry");
    let pos = session.positions()["BTCUSD"].clone();
    let expected_parity = i64::try_from(
        (i128::from(pos.coin_qty_ticks) * i128::from(pos.fut_entry_ticks)) / SCALE_I128,
    )
    .expect("parity");

    spot_quotes.insert("BTCUSDT".to_owned(), quote_pair_spot(129_000, 130_000));
    dapi_quotes.insert(
        "BTCUSD_260626".to_owned(),
        quote_pair_dapi(130_000, 131_000),
    );
    let settled = session
        .step(delivery_ms, &contracts, &dapi_quotes, &spot_quotes)
        .expect("expiry settle");
    assert_eq!(settled.events_emitted, 1);
    assert!(session.positions().is_empty());
    assert_eq!(settled.cash_ticks, expected_parity);

    let wal_text = fs::read_to_string(session.wal_path()).expect("read wal");
    let settle_evt: Value = serde_json::from_str(
        wal_text
            .lines()
            .filter(|l| !l.trim().is_empty())
            .nth(1)
            .expect("settle line"),
    )
    .expect("settle json");
    assert_eq!(settle_evt["kind"], "Settle");
    assert_eq!(settle_evt["payoff_ticks"].as_i64(), Some(expected_parity));

    session.shutdown().expect("shutdown");
}

#[test]
fn direct_contango_annualization_avoids_integer_bp_truncation_at_short_dte() {
    let dir = tempdir().expect("tempdir");
    let cfg = CmDeliveryConfig {
        pairs: vec!["BTCUSD".to_owned()],
        initial_usdt_ticks: 10_000 * USDT_SCALE_I64,
        min_annual_contango_bps: 800,
        min_dte_days: 7,
        roll_dte_days: 1,
        entry_cost_tenths_bps: 113,
        exit_cost_tenths_bps: 113,
        max_drawdown_bps: 600,
    };
    let mut session = CmDeliverySession::open_or_recover(dir.path(), cfg).expect("open session");

    let now_ms: i64 = 1_800_000_000_000;
    let delivery_ms = now_ms + 7 * DAY_MS;
    let contracts = vec![DeliveryContract {
        symbol: "BTCUSD_260626".to_owned(),
        pair: "BTCUSD".to_owned(),
        contract_type: "CURRENT_QUARTER".to_owned(),
        delivery_date_ms: delivery_ms,
    }];

    let mut spot_quotes = BTreeMap::new();
    spot_quotes.insert("BTCUSDT".to_owned(), quote_pair_spot(100_000, 100_000));
    let mut dapi_quotes = BTreeMap::new();
    dapi_quotes.insert(
        "BTCUSD_260626".to_owned(),
        quote_pair_dapi(100_159, 100_160),
    );

    let direct_ann = compute_annualized_contango_bps_direct(
        100_159 * USDT_SCALE_I64,
        100_000 * USDT_SCALE_I64,
        7 * DAY_MS,
    )
    .expect("direct ann");
    assert_eq!(direct_ann, 829);
    let truncated_basis =
        compute_basis_bps(100_159 * USDT_SCALE_I64, 100_000 * USDT_SCALE_I64).expect("basis");
    assert_eq!(truncated_basis, 15);
    assert_eq!(
        compute_annualized_contango_bps(truncated_basis, 7 * DAY_MS).expect("truncated ann"),
        782
    );

    let outcome = session
        .step(now_ms, &contracts, &dapi_quotes, &spot_quotes)
        .expect("entry step");
    assert_eq!(outcome.pairs["BTCUSD"].basis_bps, Some(15));
    assert_eq!(outcome.pairs["BTCUSD"].annualized_contango_bps, Some(829));
    assert_eq!(outcome.pairs["BTCUSD"].block_reason, None);
    assert_eq!(outcome.events_emitted, 1);
    assert_eq!(session.positions().len(), 1);

    session.shutdown().expect("shutdown");
}

#[test]
fn open_or_recover_writes_initial_snapshot_and_bar_one_flushes_telemetry() {
    let dir = tempdir().expect("tempdir");
    let cfg = default_test_config(20_000);
    let mut session = CmDeliverySession::open_or_recover(dir.path(), cfg).expect("open session");

    let snap_path = dir.path().join("state.snapshot.json");
    assert!(
        snap_path.is_file(),
        "open_or_recover must immediately persist initial state.snapshot.json"
    );
    let snap_json: Value =
        serde_json::from_str(&fs::read_to_string(&snap_path).expect("read initial snapshot"))
            .expect("valid snapshot json");
    assert_eq!(snap_json["cash_ticks"], 20_000 * USDT_SCALE_I64);
    assert_eq!(snap_json["bars_evaluated"], 0);

    let now_ms: i64 = 1_800_000_000_000;
    let delivery_ms = now_ms + 90 * DAY_MS;
    let contracts = vec![DeliveryContract {
        symbol: "BTCUSD_260626".to_owned(),
        pair: "BTCUSD".to_owned(),
        contract_type: "CURRENT_QUARTER".to_owned(),
        delivery_date_ms: delivery_ms,
    }];
    let mut spot_quotes = BTreeMap::new();
    spot_quotes.insert("BTCUSDT".to_owned(), quote_pair_spot(100_000, 100_000));
    let mut dapi_quotes = BTreeMap::new();
    dapi_quotes.insert(
        "BTCUSD_260626".to_owned(),
        quote_pair_dapi(100_500, 100_500),
    );

    let outcome = session
        .step(now_ms, &contracts, &dapi_quotes, &spot_quotes)
        .expect("idle bar 1");
    assert_eq!(outcome.events_emitted, 0);
    assert_eq!(outcome.bars_evaluated, 1);

    let tele_path = dir.path().join("telemetry.jsonl");
    let tele_text = fs::read_to_string(&tele_path).expect("read telemetry.jsonl");
    let lines: Vec<&str> = tele_text.lines().filter(|l| !l.trim().is_empty()).collect();
    assert_eq!(
        lines.len(),
        1,
        "bar 1 must flush telemetry.jsonl to disk instead of leaving it at 0 B"
    );
    let rec: Value = serde_json::from_str(lines[0]).expect("valid telemetry json");
    assert_eq!(rec["ts_ms"], now_ms);
    assert_eq!(rec["equity_ticks"], 20_000 * USDT_SCALE_I64);

    for bar in 2..=TELEMETRY_FLUSH_INTERVAL_BARS {
        session
            .step(
                now_ms + i64::try_from(bar).expect("bar i64") * 15_000,
                &contracts,
                &dapi_quotes,
                &spot_quotes,
            )
            .expect("idle bar");
    }
    let tele_after_interval = fs::read_to_string(&tele_path).expect("read telemetry interval");
    let interval_lines = tele_after_interval
        .lines()
        .filter(|l| !l.trim().is_empty())
        .count();
    assert_eq!(
        interval_lines,
        usize::try_from(TELEMETRY_FLUSH_INTERVAL_BARS).expect("interval usize")
    );

    session.shutdown().expect("shutdown");
}

#[test]
fn drawdown_breach_latches_halt_increments_epoch_and_flattens_open_slots() {
    let dir = tempdir().expect("tempdir");
    let cfg = default_test_config(20_000);
    let mut session = CmDeliverySession::open_or_recover(dir.path(), cfg).expect("open session");

    let t0: i64 = 1_800_000_000_000;
    let delivery_ms = t0 + 60 * DAY_MS;
    let contracts = vec![
        DeliveryContract {
            symbol: "BTCUSD_260626".to_owned(),
            pair: "BTCUSD".to_owned(),
            contract_type: "CURRENT_QUARTER".to_owned(),
            delivery_date_ms: delivery_ms,
        },
        DeliveryContract {
            symbol: "ETHUSD_260626".to_owned(),
            pair: "ETHUSD".to_owned(),
            contract_type: "CURRENT_QUARTER".to_owned(),
            delivery_date_ms: delivery_ms,
        },
    ];

    let mut spot_quotes = BTreeMap::new();
    spot_quotes.insert("BTCUSDT".to_owned(), quote_pair_spot(100_000, 100_000));
    spot_quotes.insert("ETHUSDT".to_owned(), quote_pair_spot(4_000, 4_000));

    let mut dapi_quotes = BTreeMap::new();
    dapi_quotes.insert(
        "BTCUSD_260626".to_owned(),
        quote_pair_dapi(102_000, 102_000),
    );
    dapi_quotes.insert("ETHUSD_260626".to_owned(), quote_pair_dapi(4_080, 4_080));

    let s1 = session
        .step(t0, &contracts, &dapi_quotes, &spot_quotes)
        .expect("open");
    assert!(!s1.risk_halted);
    assert_eq!(s1.halt_epoch, 0);
    assert_eq!(session.positions().len(), 2);

    // Extreme basis blow-out: futures spike +15% relative to spot (fut_mid = 117_300 while spot = 100_000)
    // causes MTM drawdown > 600 bps (6%).
    dapi_quotes.insert(
        "BTCUSD_260626".to_owned(),
        quote_pair_dapi(117_300, 117_300),
    );
    dapi_quotes.insert("ETHUSD_260626".to_owned(), quote_pair_dapi(4_692, 4_692));

    let s2 = session
        .step(t0 + 60_000, &contracts, &dapi_quotes, &spot_quotes)
        .expect("drawdown halt");
    assert!(s2.risk_halted);
    assert_eq!(s2.halt_cause.as_deref(), Some("MaxDrawdown"));
    assert_eq!(s2.halt_epoch, 1);
    assert!(
        session.positions().is_empty(),
        "all slots must be flattened"
    );
    assert_eq!(s2.events_emitted, 3); // Halt + 2 Flatten events
    assert_eq!(s2.cash_ticks, s2.equity_ticks);

    // Subsequent step with attractive contango stays halted and blocked.
    dapi_quotes.insert(
        "BTCUSD_260626".to_owned(),
        quote_pair_dapi(104_000, 104_000),
    );
    dapi_quotes.insert("ETHUSD_260626".to_owned(), quote_pair_dapi(4_160, 4_160));
    let s3 = session
        .step(t0 + 120_000, &contracts, &dapi_quotes, &spot_quotes)
        .expect("post halt step");
    assert!(s3.risk_halted);
    assert_eq!(s3.halt_epoch, 1);
    assert_eq!(s3.events_emitted, 0);
    assert!(session.positions().is_empty());
    assert_eq!(
        s3.pairs["BTCUSD"].block_reason.as_deref(),
        Some("RiskHalted")
    );

    session.shutdown().expect("shutdown");
}

#[test]
fn snapshot_save_reload_and_wal_tail_replay_are_idempotent() {
    let dir = tempdir().expect("tempdir");
    let cfg = default_test_config(20_000);

    let t0: i64 = 1_800_000_000_000;
    let delivery_ms = t0 + 45 * DAY_MS;
    let contracts = vec![
        DeliveryContract {
            symbol: "BTCUSD_260626".to_owned(),
            pair: "BTCUSD".to_owned(),
            contract_type: "CURRENT_QUARTER".to_owned(),
            delivery_date_ms: delivery_ms,
        },
        DeliveryContract {
            symbol: "ETHUSD_260626".to_owned(),
            pair: "ETHUSD".to_owned(),
            contract_type: "CURRENT_QUARTER".to_owned(),
            delivery_date_ms: delivery_ms,
        },
    ];
    let mut spot_quotes = BTreeMap::new();
    spot_quotes.insert("BTCUSDT".to_owned(), quote_pair_spot(100_000, 100_000));
    spot_quotes.insert("ETHUSDT".to_owned(), quote_pair_spot(4_000, 4_000));
    let mut dapi_quotes = BTreeMap::new();
    dapi_quotes.insert(
        "BTCUSD_260626".to_owned(),
        quote_pair_dapi(102_000, 102_000),
    );
    dapi_quotes.insert("ETHUSD_260626".to_owned(), quote_pair_dapi(4_080, 4_080));

    let expected_cash;
    let expected_fees;
    let expected_trades;
    let expected_positions;
    {
        let mut s1 = CmDeliverySession::open_or_recover(dir.path(), cfg.clone()).expect("s1");
        let outcome = s1
            .step(t0, &contracts, &dapi_quotes, &spot_quotes)
            .expect("step");
        expected_cash = outcome.cash_ticks;
        expected_fees = outcome.total_fees_ticks;
        expected_trades = outcome.trades_executed;
        expected_positions = s1.positions().clone();
        s1.shutdown().expect("shutdown s1");
    }

    // Reopen from state_dir: snapshot already at last_event_seq=2, WAL has seq 1..=2 -> idempotent.
    let mut s2 = CmDeliverySession::open_or_recover(dir.path(), cfg.clone()).expect("s2");
    assert_eq!(s2.cash_ticks(), expected_cash);
    assert_eq!(s2.total_fees_ticks(), expected_fees);
    assert_eq!(s2.trades_executed(), expected_trades);
    assert_eq!(s2.positions(), &expected_positions);

    let after_reload = s2
        .step(t0 + 15_000, &contracts, &dapi_quotes, &spot_quotes)
        .expect("step after reload");
    assert_eq!(after_reload.events_emitted, 0);
    assert_eq!(after_reload.trades_executed, expected_trades);
    assert_eq!(after_reload.cash_ticks, expected_cash);
    s2.shutdown().expect("shutdown s2");

    // Simulate crash where snapshot is deleted (or stale) while decisions.wal survives.
    fs::remove_file(dir.path().join("state.snapshot.json")).expect("remove snapshot");
    let s3 = CmDeliverySession::open_or_recover(dir.path(), cfg).expect("s3 wal replay");
    assert_eq!(s3.cash_ticks(), expected_cash);
    assert_eq!(s3.total_fees_ticks(), expected_fees);
    assert_eq!(s3.trades_executed(), expected_trades);
    assert_eq!(s3.positions(), &expected_positions);
    s3.shutdown().expect("shutdown s3");
}

#[test]
fn json_parsers_filter_quarterly_contracts_and_validate_dapi_and_spot_books() {
    let exchange_json = r#"{
        "timezone": "UTC",
        "serverTime": 1800000000000,
        "symbols": [
            {"symbol":"BTCUSD_PERP","pair":"BTCUSD","contractType":"PERPETUAL","contractStatus":"TRADING","deliveryDate":4133404800000},
            {"symbol":"BTCUSD_260626","pair":"BTCUSD","contractType":"CURRENT_QUARTER","contractStatus":"TRADING","deliveryDate":1805000000000},
            {"symbol":"BTCUSD_260925","pair":"BTCUSD","contractType":"NEXT_QUARTER","contractStatus":"TRADING","deliveryDate":1812000000000},
            {"symbol":"ETHUSD_260327","pair":"ETHUSD","contractType":"CURRENT_QUARTER","contractStatus":"SETTLING","deliveryDate":1799000000000},
            {"symbol":"ETHUSD_260626","pair":"ETHUSD","contractType":"CURRENT_QUARTER","contractStatus":"TRADING","deliveryDate":1805000000000}
        ]
    }"#;
    let contracts = parse_dapi_exchange_info(exchange_json).expect("parse exchangeInfo");
    assert_eq!(contracts.len(), 3);
    assert_eq!(contracts[0].symbol, "BTCUSD_260626");
    assert_eq!(contracts[1].symbol, "BTCUSD_260925");
    assert_eq!(contracts[2].symbol, "ETHUSD_260626");

    let dapi_book_json = r#"[
        {"symbol":"BTCUSD_260626","pair":"BTCUSD","bidPrice":"102000.50","bidQty":"10","askPrice":"102010.25","askQty":"12","time":1800000000000},
        {"symbol":"BTCUSD_PERP","pair":"BTCUSD","bidPrice":"0","bidQty":"0","askPrice":"0","askQty":"0","time":1800000000000},
        {"symbol":"ETHUSD_260626","pair":"ETHUSD","bidPrice":"4080.10","bidQty":"50","askPrice":"4081.20","askQty":"40","time":1800000000000}
    ]"#;
    let mut filter = BTreeSet::new();
    filter.insert("BTCUSD_260626".to_owned());
    filter.insert("ETHUSD_260626".to_owned());
    let dapi_books =
        parse_dapi_book_tickers(dapi_book_json, Some(&filter)).expect("parse dapi books");
    assert_eq!(dapi_books.len(), 2);
    assert_eq!(dapi_books["BTCUSD_260626"].bid_ticks, 10_200_050_000_000);
    assert_eq!(dapi_books["BTCUSD_260626"].ask_ticks, 10_201_025_000_000);

    let crossed_dapi =
        r#"[{"symbol":"BTCUSD_260626","bidPrice":"102100.00","askPrice":"102000.00"}]"#;
    assert!(parse_dapi_book_tickers(crossed_dapi, None).is_err());

    let spot_book_json = r#"[
        {"symbol":"BTCUSDT","bidPrice":"100000.00","bidQty":"1.5","askPrice":"100005.00","askQty":"2.0"},
        {"symbol":"ETHUSDT","bidPrice":"4000.00","bidQty":"10.0","askPrice":"4001.00","askQty":"8.0"}
    ]"#;
    let mut spot_syms = BTreeSet::new();
    spot_syms.insert(Symbol::new("BTCUSDT").expect("sym"));
    spot_syms.insert(Symbol::new("ETHUSDT").expect("sym"));
    let spot_books = parse_book_tickers(spot_book_json, &spot_syms).expect("parse spot books");
    assert_eq!(spot_books.len(), 2);
    assert_eq!(
        spot_books[&Symbol::new("BTCUSDT").expect("sym")].1.ticks(),
        10_000_500_000_000
    );

    // Math sanity checks
    assert_eq!(spot_symbol_for_pair("BTCUSD").expect("btc"), "BTCUSDT");
    assert_eq!(spot_symbol_for_pair("ETHUSD").expect("eth"), "ETHUSDT");
    assert!(spot_symbol_for_pair("BTCUSDT").is_err());
    let b = compute_basis_bps(102_000 * USDT_SCALE_I64, 100_000 * USDT_SCALE_I64).expect("basis");
    assert_eq!(b, 200);
    assert_eq!(
        compute_annualized_contango_bps(b, 90 * DAY_MS).expect("ann"),
        811
    );
}

#[test]
fn binary_refuses_launch_without_allow_unverified() {
    let dir = tempdir().expect("tempdir");
    let out = Command::new(BIN_PATH)
        .args([
            "--pairs",
            "BTCUSD,ETHUSD",
            "--initial-usdt",
            "20000",
            "--state-dir",
            dir.path().to_str().expect("utf8"),
        ])
        .output()
        .expect("run binary");
    assert!(
        !out.status.success(),
        "binary must refuse launch without --allow-unverified"
    );
    let stderr = String::from_utf8_lossy(&out.stderr);
    assert!(
        stderr.contains("--allow-unverified"),
        "expected --allow-unverified error, got: {stderr}"
    );
}

#[test]
fn binary_runs_against_loopback_public_endpoints_and_emits_atomic_status_and_heartbeat() {
    let stop = Arc::new(AtomicBool::new(false));
    let stop_srv = Arc::clone(&stop);

    let listener = TcpListener::bind("127.0.0.1:0").expect("bind loopback");
    listener.set_nonblocking(true).expect("nonblocking");
    let addr = listener.local_addr().expect("addr");
    let base_url = format!("http://{addr}");

    let srv_handle = thread::spawn(move || {
        while !stop_srv.load(Ordering::Acquire) {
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
                    let route = path.split('?').next().unwrap_or(path);
                    let now_ms = now_utc_ms();
                    let delivery_ms = now_ms + 60 * u64::try_from(DAY_MS).expect("day ms");
                    let body = match route {
                        "/dapi/v1/time" | "/api/v3/time" => format!(r#"{{"serverTime":{now_ms}}}"#),
                        "/dapi/v1/exchangeInfo" => format!(
                            r#"{{"symbols":[
                                {{"symbol":"BTCUSD_260626","pair":"BTCUSD","contractType":"CURRENT_QUARTER","contractStatus":"TRADING","deliveryDate":{delivery_ms}}},
                                {{"symbol":"ETHUSD_260626","pair":"ETHUSD","contractType":"CURRENT_QUARTER","contractStatus":"TRADING","deliveryDate":{delivery_ms}}}
                            ]}}"#
                        ),
                        "/dapi/v1/ticker/bookTicker" => r#"[
                            {"symbol":"BTCUSD_260626","pair":"BTCUSD","bidPrice":"102000.00","askPrice":"102010.00"},
                            {"symbol":"ETHUSD_260626","pair":"ETHUSD","bidPrice":"4020.00","askPrice":"4021.00"}
                        ]"#.to_owned(),
                        "/api/v3/ticker/bookTicker" => r#"[
                            {"symbol":"BTCUSDT","bidPrice":"99990.00","askPrice":"100000.00"},
                            {"symbol":"ETHUSDT","bidPrice":"3999.00","askPrice":"4000.00"}
                        ]"#.to_owned(),
                        _ => r#"{"code":-1}"#.to_owned(),
                    };
                    let resp = format!(
                        "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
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

    let dir = tempdir().expect("tempdir");
    let out = Command::new(BIN_PATH)
        .args([
            "--pairs",
            "BTCUSD,ETHUSD",
            "--initial-usdt",
            "20000",
            "--min-annual-contango-bps",
            "800",
            "--min-dte-days",
            "7",
            "--roll-dte-days",
            "1",
            "--max-drawdown-bps",
            "600",
            "--poll-interval-sec",
            "1",
            "--heartbeat-timeout-sec",
            "60",
            "--max-clock-skew-ms",
            "2000",
            "--allow-unverified",
            "--state-dir",
            dir.path().to_str().expect("utf8"),
            "--max-ticks",
            "2",
            "--loopback-dapi-url",
            &base_url,
            "--loopback-spot-url",
            &base_url,
        ])
        .output()
        .expect("run loopback binary");

    stop.store(true, Ordering::Release);
    srv_handle.join().expect("join server");

    assert!(
        out.status.success(),
        "binary failed: stdout={} stderr={}",
        String::from_utf8_lossy(&out.stdout),
        String::from_utf8_lossy(&out.stderr)
    );

    let status_text =
        fs::read_to_string(dir.path().join("latest-status.json")).expect("read latest-status.json");
    let status: Value = serde_json::from_str(&status_text).expect("parse latest-status.json");
    assert_eq!(status["strategy"], "cm_delivery");
    assert_eq!(status["strategy_provenance"], "UNVERIFIED_MANUAL");
    assert_eq!(status["risk_halted"], false);
    assert_eq!(status["halt_cause"], Value::Null);
    assert_eq!(status["risk_mode"], "Normal");
    assert_eq!(status["halt_epoch"], 0);
    assert_eq!(status["initial_usdt_ticks"], 20_000 * USDT_SCALE_I64);
    assert_eq!(status["bars_evaluated"], 2);
    // BTCUSD entered (2% over 60d = 1216 bps >= 800), ETHUSD blocked (0.5% over 60d = 304 bps < 800).
    assert_eq!(status["trades_executed"], 1);
    assert_eq!(status["symbols"]["BTCUSD"]["contract"], "BTCUSD_260626");
    assert_eq!(status["symbols"]["BTCUSD"]["block_reason"], Value::Null);
    assert!(status["symbols"]["BTCUSD"]["basis_bps"].as_i64().is_some());
    assert!(status["symbols"]["BTCUSD"]["annualized_contango_bps"]
        .as_i64()
        .is_some());
    assert_eq!(status["symbols"]["ETHUSD"]["contract"], "ETHUSD_260626");
    assert_eq!(
        status["symbols"]["ETHUSD"]["block_reason"],
        "ContangoBelowGate"
    );

    let hb = fs::read_to_string(dir.path().join("heartbeat.epoch")).expect("read heartbeat.epoch");
    let epoch: u64 = hb.trim().parse().expect("valid epoch");
    assert!(epoch > 1_700_000_000);

    // Confirm WAL has only 1 event (the BTCUSD Open) and zero idle tick lines.
    let wal_text = fs::read_to_string(dir.path().join("decisions.wal")).expect("read wal");
    assert_eq!(wal_text.lines().filter(|l| !l.trim().is_empty()).count(), 1);
    assert!(dir.path().join("state.snapshot.json").is_file());
    assert!(dir.path().join("telemetry.jsonl").is_file());
}
