//! Unit and integration tests for `PmPaperSession` and Binance public JSON parsers.

use std::collections::{BTreeMap, BTreeSet};

use parangsae_backtest::pm_carry::{
    build_report, parse_book_tickers, parse_funding_history, parse_premium_index,
    parse_server_time_ms, run_pm_carry, verify_passing_report_json, EntryBlockReason, LiveQuote,
    PmCarryStrategyConfig, PmCostModel, PmPaperConfig, PmPaperSession, PmSimConfig, PmSymbolTape,
    StrategyProvenance,
};
use parangsae_backtest::FundingStamp;
use parangsae_core::pm_universe::{FundingExitPredicate, PmUniverse};
use parangsae_core::{Bar, Price, Qty, Ratio, Symbol, UtcMicros, SCALE};
use parangsae_execution::papi::{
    decode_shadow_frames, encode_shadow_frame, DEFAULT_HEARTBEAT_TIMEOUT_US,
};
use parangsae_execution::pm_carry::PhaseTag;
use parangsae_execution::Mono;
use parangsae_risk::pm_gate::{PmHaltCause, PmRiskMode};
use parangsae_sim::pm_carry::PmInterestBasis;
use parangsae_sim::Cash;

const USDT: i64 = 100_000_000;
const BASE_UTC_MS: u64 = 1_765_000_000_000;
const HOUR_US: i64 = 3_600_000_000;

fn sym(name: &str) -> Symbol {
    Symbol::new(name).unwrap()
}

fn px(whole_cents: i64) -> Price {
    // whole_cents = price * 100, converted to 10^8 ticks.
    Price::from_ticks(whole_cents * 1_000_000).unwrap()
}

fn quote_at(spot_mid_cents: i64, perp_bid_cents: i64, perp_ask_cents: i64) -> LiveQuote {
    LiveQuote {
        spot_bid: px(spot_mid_cents - 1),
        spot_ask: px(spot_mid_cents + 1),
        perp_bid: px(perp_bid_cents),
        perp_ask: px(perp_ask_cents),
        mark_price: px((perp_bid_cents + perp_ask_cents) / 2),
        index_price: px(spot_mid_cents),
        last_funding_rate: Ratio::from_ticks(30_000),
        next_funding_time_ms: BASE_UTC_MS + 3_600_000,
    }
}

fn core_quotes() -> BTreeMap<Symbol, LiveQuote> {
    BTreeMap::from([
        (sym("BTCUSDT"), quote_at(5_000_000, 5_000_002, 5_000_010)),
        (sym("ETHUSDT"), quote_at(300_000, 300_002, 300_005)),
        (sym("SOLUSDT"), quote_at(10_000, 10_002, 10_004)),
    ])
}

fn funding_series(rate_ticks: i64, now_utc_ms: u64) -> Vec<FundingStamp> {
    let now_us = i64::try_from(now_utc_ms).unwrap() * 1_000;
    // 9 settlements spanning 72h ending 2 hours ago.
    (0..9)
        .rev()
        .map(|k| {
            let ts = now_us - (2 + k * 8) * HOUR_US;
            FundingStamp {
                funding_time: UtcMicros::from_micros(ts),
                available: UtcMicros::from_micros(ts + 60_000_000),
                rate: Ratio::from_ticks(rate_ticks),
                interval_hours: 8,
            }
        })
        .collect()
}

#[test]
fn public_binance_wire_parsers_decode_valid_payloads_and_reject_crossed_book() {
    assert_eq!(
        parse_server_time_ms(r#"{"serverTime":1797436800123}"#).unwrap(),
        1_797_436_800_123
    );

    let filter = BTreeSet::from([sym("BTCUSDT"), sym("SOLUSDT")]);
    let books = parse_book_tickers(
        r#"[
            {"symbol":"BTCUSDT","bidPrice":"44050.10","bidQty":"1.2","askPrice":"44050.20","askQty":"2.0"},
            {"symbol":"DOGEUSDT","bidPrice":"0.10","bidQty":"100","askPrice":"0.11","askQty":"100"},
            {"symbol":"SOLUSDT","bidPrice":"55.37","bidQty":"10","askPrice":"55.38","askQty":"10"}
        ]"#,
        &filter,
    )
    .unwrap();
    assert_eq!(books.len(), 2);
    assert_eq!(books[&sym("BTCUSDT")].0.ticks(), 4_405_010_000_000);
    assert_eq!(books[&sym("SOLUSDT")].1.ticks(), 5_538_000_000);

    // Crossed book (bid > ask) must be rejected.
    assert!(parse_book_tickers(
        r#"[{"symbol":"BTCUSDT","bidPrice":"44051.00","askPrice":"44050.00"}]"#,
        &filter,
    )
    .is_err());

    let prem = parse_premium_index(
        r#"[{"symbol":"SOLUSDT","markPrice":"55.37092067","indexPrice":"55.39848523","lastFundingRate":"0.00003009","nextFundingTime":1797436800000}]"#,
        &filter,
    )
    .unwrap();
    assert_eq!(prem[&sym("SOLUSDT")].last_funding_rate.ticks(), 3_009);
    assert_eq!(prem[&sym("SOLUSDT")].mark_price.ticks(), 5_537_092_067);

    let hist = parse_funding_history(
        r#"[
            {"symbol":"BTCUSDT","fundingTime":1797408000000,"fundingRate":"0.00007199"},
            {"symbol":"BTCUSDT","fundingTime":1797379200000,"fundingRate":"0.00010000"},
            {"symbol":"BTCUSDT","fundingTime":1797408000000,"fundingRate":"0.00007199"}
        ]"#,
        &sym("BTCUSDT"),
    )
    .unwrap();
    assert_eq!(hist.len(), 2);
    assert_eq!(hist[0].rate.ticks(), 10_000);
    assert_eq!(hist[1].interval_hours, 8);
    assert_eq!(hist[1].rate.ticks(), 7_199);

    // Malformed price, negative price, and funding symbol mismatch must be rejected.
    assert!(parse_book_tickers(
        r#"[{"symbol":"BTCUSDT","bidPrice":"-1.00","askPrice":"44050.00"}]"#,
        &filter,
    )
    .is_err());
    assert!(parse_book_tickers(
        r#"[{"symbol":"BTCUSDT","bidPrice":"not-a-num","askPrice":"44050.00"}]"#,
        &filter,
    )
    .is_err());
    assert!(parse_funding_history(
        r#"[{"symbol":"ETHUSDT","fundingTime":1797379200000,"fundingRate":"0.00010000"}]"#,
        &sym("BTCUSDT"),
    )
    .is_err());
}

fn paper_cfg(strategy: PmCarryStrategyConfig) -> PmPaperConfig {
    PmPaperConfig {
        symbols: vec![sym("BTCUSDT"), sym("ETHUSDT"), sym("SOLUSDT")],
        initial_usdt: Cash(20_000 * USDT),
        strategy,
        costs: PmCostModel::headline(),
        heartbeat_timeout_us: DEFAULT_HEARTBEAT_TIMEOUT_US,
        provenance: StrategyProvenance::UnverifiedManual,
    }
}

#[test]
fn paper_session_blocks_negative_entry_basis_and_reports_typed_block_reasons() {
    // Exact observed live drill mistake: ETHUSDT had -6 bps negative entry basis
    // (spot_ask=1375.30, perp_bid=1374.47) while funding was positive.
    let neg_basis_quotes = BTreeMap::from([
        (sym("BTCUSDT"), quote_at(4_420_000, 4_417_348, 4_417_358)),
        (sym("ETHUSDT"), quote_at(137_529, 137_447, 137_450)),
        (sym("SOLUSDT"), quote_at(5_539, 5_535, 5_536)),
    ]);
    // High funding (clears k=1.0) yet negative basis -> must be blocked by BasisBelowFloor!
    let high_funding = BTreeMap::from([
        (sym("BTCUSDT"), funding_series(30_000, BASE_UTC_MS)),
        (sym("ETHUSDT"), funding_series(30_000, BASE_UTC_MS)),
        (sym("SOLUSDT"), funding_series(30_000, BASE_UTC_MS)),
    ]);
    let cfg = paper_cfg(PmCarryStrategyConfig::pm1(10_000, 3, 72));
    let mut session = PmPaperSession::new(
        cfg,
        &neg_basis_quotes,
        high_funding,
        Mono::from_micros(0),
        BASE_UTC_MS,
    )
    .unwrap();
    let out = session
        .on_poll(
            &neg_basis_quotes,
            &BTreeMap::new(),
            Mono::from_micros(5_000_000),
            BASE_UTC_MS + 5_000,
        )
        .unwrap();
    assert!(
        out.events.is_empty(),
        "negative basis must block entry quoting: {:?}",
        out.events
    );
    for s in &out.status.symbols {
        assert!(!s.entry_eligible);
        assert_eq!(s.maker_quotes_placed, 0);
        assert!(
            s.entry_block_reasons
                .iter()
                .any(|r| matches!(r, EntryBlockReason::BasisBelowFloor { .. })),
            "expected BasisBelowFloor for {}, got {:?}",
            s.symbol,
            s.entry_block_reasons
        );
    }
    let line = out.status.format_human_line();
    assert!(line.contains("prov=UNVERIFIED_MANUAL"), "{line}");
    assert!(line.contains("block=BASIS_BELOW_FLOOR"), "{line}");

    // Low funding (3.44 bps / 72h < 22.6 bps) AND negative basis -> both reasons reported!
    let weak_funding = BTreeMap::from([
        (sym("BTCUSDT"), funding_series(3_800, BASE_UTC_MS)),
        (sym("ETHUSDT"), funding_series(2_000, BASE_UTC_MS)),
        (sym("SOLUSDT"), funding_series(1_900, BASE_UTC_MS)),
    ]);
    let mut weak_session = PmPaperSession::new(
        paper_cfg(PmCarryStrategyConfig::pm1(10_000, 3, 72)),
        &neg_basis_quotes,
        weak_funding,
        Mono::from_micros(0),
        BASE_UTC_MS,
    )
    .unwrap();
    let weak_out = weak_session
        .on_poll(
            &neg_basis_quotes,
            &BTreeMap::new(),
            Mono::from_micros(5_000_000),
            BASE_UTC_MS + 5_000,
        )
        .unwrap();
    let btc = weak_out
        .status
        .symbols
        .iter()
        .find(|s| s.symbol.as_str() == "BTCUSDT")
        .unwrap();
    assert!(btc
        .entry_block_reasons
        .contains(&EntryBlockReason::FundingBelowHurdle));
    assert!(btc
        .entry_block_reasons
        .iter()
        .any(|r| matches!(r, EntryBlockReason::BasisBelowFloor { .. })));
    let json = weak_out.status.to_json_string();
    assert!(json.contains("FUNDING_BELOW_HURDLE"), "{json}");
    assert!(json.contains("BASIS_BELOW_FLOOR"), "{json}");
}

#[test]
fn verify_passing_report_json_refuses_failing_dev_reports_and_accepts_pass() {
    let syms = vec![sym("BTCUSDT"), sym("ETHUSDT"), sym("SOLUSDT")];
    let strat = PmCarryStrategyConfig::pm1(15_000, 3, 72);

    // Exact past failure: k=1.0, p=3 failed G4 (and under sub-wallet interest failed 5 gates).
    let failed_g4 = r#"{
        "net_return_bps": -773,
        "trial_count_total": 12,
        "strategy": {"entry_cost_multiple_bps": 10000, "min_entry_basis_bps": 0, "negative_exit_persistence": 3, "min_hold_hours": 72},
        "per_symbol_funding_net": {"BTCUSDT": 1, "ETHUSDT": 1, "SOLUSDT": 1},
        "gate_verdict": {
            "status": "FAIL",
            "failures": ["NON_POSITIVE_NET_RETURN", "G1_SHARPE_BELOW_FLOOR", "G4_LOW_FUNDING_NEGATIVE"]
        }
    }"#;
    let err =
        verify_passing_report_json(failed_g4, &PmCarryStrategyConfig::pm1(10_000, 3, 72), &syms)
            .unwrap_err();
    assert!(err.contains("FAIL"), "{err}");
    assert!(err.contains("G4_LOW_FUNDING_NEGATIVE"), "{err}");

    // Forged minimal 2-field PASS JSON (missing strategy/symbols/trials) is refused.
    assert!(verify_passing_report_json(
        r#"{"net_return_bps": 1600, "gate_verdict": {"status": "PASS", "failures": []}}"#,
        &strat,
        &syms,
    )
    .is_err());

    // Throwaway single-trial report (trial_count_total = 1) is refused.
    let single_trial = r#"{
        "net_return_bps": 1600,
        "trial_count_total": 1,
        "strategy": {
            "c_rt_ticks": 226000,
            "entry_cost_multiple_bps": 15000,
            "exit_predicate": "non_positive",
            "maker_timeout_us": 600000000,
            "max_symbol_weight_bps": 3500,
            "min_entry_basis_bps": 0,
            "min_hold_hours": 72,
            "min_usdt_buffer_bps": 1500,
            "negative_exit_persistence": 3,
            "trailing_funding_window_hours": 72
        },
        "per_symbol_funding_net": {"BTCUSDT": 100, "ETHUSDT": 100, "SOLUSDT": 100},
        "gate_verdict": {"status": "PASS", "failures": []}
    }"#;
    assert!(verify_passing_report_json(single_trial, &strat, &syms)
        .unwrap_err()
        .contains("trial_count_total"));

    // Valid PASS report for k=1.5, p=3, H=72 is refused when caller asks for k=0.35 or different symbols.
    let pass_json = r#"{
        "net_return_bps": 1600,
        "trial_count_total": 12,
        "strategy": {
            "c_rt_ticks": 226000,
            "entry_cost_multiple_bps": 15000,
            "exit_predicate": "non_positive",
            "maker_timeout_us": 600000000,
            "max_symbol_weight_bps": 3500,
            "min_entry_basis_bps": 0,
            "min_hold_hours": 72,
            "min_usdt_buffer_bps": 1500,
            "negative_exit_persistence": 3,
            "trailing_funding_window_hours": 72
        },
        "per_symbol_funding_net": {"BTCUSDT": 100, "ETHUSDT": 100, "SOLUSDT": 100},
        "gate_verdict": {"status": "PASS", "failures": []}
    }"#;
    assert!(verify_passing_report_json(
        pass_json,
        &PmCarryStrategyConfig::pm1(3_500, 6, 72),
        &syms,
    )
    .unwrap_err()
    .contains("does not match requested"));
    assert!(
        verify_passing_report_json(pass_json, &strat, &[sym("BTCUSDT"), sym("ETHUSDT")],)
            .unwrap_err()
            .contains("symbol set")
    );

    // Exact match on PASS + trials >= 2 + strategy + symbol set succeeds.
    let prov = verify_passing_report_json(pass_json, &strat, &syms).unwrap();
    assert!(matches!(
        prov,
        StrategyProvenance::VerifiedPassReport { ref report_digest } if report_digest.len() == 64
    ));
    assert!(prov.label().starts_with("VERIFIED_PASS:"));
}

#[test]
fn paper_session_quotes_strict_fills_hedges_settles_funding_and_writes_valid_wal() {
    let quotes = core_quotes();
    // 3 bps / 8h * 9 settlements = 27 bps / 72h > 22.6 bps headline C_rt -> eligible!
    let initial_funding = BTreeMap::from([
        (sym("BTCUSDT"), funding_series(30_000, BASE_UTC_MS)),
        (sym("ETHUSDT"), funding_series(30_000, BASE_UTC_MS)),
        (sym("SOLUSDT"), funding_series(30_000, BASE_UTC_MS)),
    ]);
    let cfg = paper_cfg(PmCarryStrategyConfig::pm1(10_000, 3, 72));
    let mut session = PmPaperSession::new(
        cfg,
        &quotes,
        initial_funding,
        Mono::from_micros(0),
        BASE_UTC_MS,
    )
    .unwrap();

    // Tick 1: quotes post-only Perp shorts on all 3 symbols; nothing fills yet.
    let out1 = session
        .on_poll(
            &quotes,
            &BTreeMap::new(),
            Mono::from_micros(5_000_000),
            BASE_UTC_MS + 5_000,
        )
        .unwrap();
    assert_eq!(out1.events.len(), 3);
    assert!(out1.events.iter().all(|e| e.starts_with("ENTRY_QUOTED")));
    assert!(out1
        .status
        .symbols
        .iter()
        .all(|s| s.phase == PhaseTag::PerpMakerWorking && s.maker_quotes_placed == 1));

    // Tick 2: perp_bid touches limit but does NOT strictly cross -> must remain working!
    let mut touched = quotes.clone();
    for q in touched.values_mut() {
        q.perp_bid = q.perp_ask;
    }
    let out2 = session
        .on_poll(
            &touched,
            &BTreeMap::new(),
            Mono::from_micros(10_000_000),
            BASE_UTC_MS + 10_000,
        )
        .unwrap();
    assert!(out2.events.is_empty());
    assert!(out2
        .status
        .symbols
        .iter()
        .all(|s| s.maker_quotes_filled == 0));

    // Tick 3: perp_bid strictly crosses above resting ask -> fills Perp Maker + Spot IOC Hedge!
    let mut crossed = quotes.clone();
    for q in crossed.values_mut() {
        let bumped = Price::from_ticks(q.perp_ask.ticks() + 1_000_000).unwrap();
        q.perp_bid = bumped;
        q.perp_ask = Price::from_ticks(bumped.ticks() + 1_000_000).unwrap();
    }
    let out3 = session
        .on_poll(
            &crossed,
            &BTreeMap::new(),
            Mono::from_micros(15_000_000),
            BASE_UTC_MS + 15_000,
        )
        .unwrap();
    assert_eq!(out3.events.len(), 3);
    assert!(out3
        .events
        .iter()
        .all(|e| e.starts_with("MAKER_FILLED_AND_HEDGED")));
    for s in &out3.status.symbols {
        assert_eq!(s.maker_quotes_filled, 1);
        assert_eq!(s.spot_hedges_filled, 1);
        assert!(s.spot_qty_ticks > 0);
        assert_eq!(s.spot_qty_ticks, s.perp_short_qty_ticks);
    }
    assert!(out3.status.total_fees_paid_ticks > 0);
    assert!(out3.status.uni_mmr_bps.is_some());

    // Tick 4: new funding settlement arrives; replaying same timestamp on Tick 5 is idempotent.
    let new_ts = i64::try_from(BASE_UTC_MS + 20_000).unwrap() * 1_000;
    let new_funding = BTreeMap::from([(
        sym("BTCUSDT"),
        vec![FundingStamp {
            funding_time: UtcMicros::from_micros(new_ts),
            available: UtcMicros::from_micros(new_ts + 60_000_000),
            rate: Ratio::from_ticks(25_000),
            interval_hours: 8,
        }],
    )]);
    let out4 = session
        .on_poll(
            &crossed,
            &new_funding,
            Mono::from_micros(20_000_000),
            BASE_UTC_MS + 20_000,
        )
        .unwrap();
    assert!(out4.status.total_funding_net_ticks > 0);
    let funding_after_4 = out4.status.total_funding_net_ticks;

    let out5 = session
        .on_poll(
            &crossed,
            &new_funding,
            Mono::from_micros(25_000_000),
            BASE_UTC_MS + 25_000,
        )
        .unwrap();
    assert_eq!(
        out5.status.total_funding_net_ticks, funding_after_4,
        "duplicate funding timestamp must be idempotent"
    );

    // Every emitted WAL record round-trips through PMS1 binary framing cleanly.
    let mut wal_bytes = Vec::new();
    let mut seq = 0u64;
    for batch in [
        &out1.wal_records,
        &out2.wal_records,
        &out3.wal_records,
        &out4.wal_records,
    ] {
        for rec in batch {
            wal_bytes.extend_from_slice(&encode_shadow_frame(seq, rec).unwrap());
            seq += 1;
        }
    }
    let (decoded, valid_len) = decode_shadow_frames(&wal_bytes).unwrap();
    assert_eq!(decoded.len(), usize::try_from(seq).unwrap());
    assert_eq!(valid_len, wal_bytes.len());
}

#[test]
fn paper_session_enforces_600s_maker_timeout_and_15s_watchdog_halt() {
    let quotes = core_quotes();
    let initial_funding = BTreeMap::from([
        (sym("BTCUSDT"), funding_series(30_000, BASE_UTC_MS)),
        (sym("ETHUSDT"), funding_series(30_000, BASE_UTC_MS)),
        (sym("SOLUSDT"), funding_series(30_000, BASE_UTC_MS)),
    ]);
    let cfg = paper_cfg(PmCarryStrategyConfig::pm1(10_000, 3, 72));
    let mut session = PmPaperSession::new(
        cfg,
        &quotes,
        initial_funding,
        Mono::from_micros(0),
        BASE_UTC_MS,
    )
    .unwrap();

    // Place resting makers at t = 1s.
    let _ = session
        .on_poll(
            &quotes,
            &BTreeMap::new(),
            Mono::from_micros(1_000_000),
            BASE_UTC_MS + 1_000,
        )
        .unwrap();

    // Advance past 600s deadline without crossing -> makers cancel cleanly.
    let out_to = session
        .on_poll(
            &quotes,
            &BTreeMap::new(),
            Mono::from_micros(602_000_000),
            BASE_UTC_MS + 602_000,
        )
        .unwrap();
    assert!(out_to
        .events
        .iter()
        .any(|e| e.starts_with("MAKER_TIMED_OUT")));
    assert!(out_to
        .status
        .symbols
        .iter()
        .all(|s| s.maker_quotes_timed_out >= 1));

    // Simulate feed stall > 15s -> watchdog latches ExternalWatchdog halt.
    let (halted, status) = session
        .on_feed_error(Mono::from_micros(618_000_000), BASE_UTC_MS + 618_000)
        .unwrap();
    assert!(halted);
    assert_eq!(
        session.engine().risk_mode(),
        PmRiskMode::Halted(PmHaltCause::ExternalWatchdog)
    );
    assert_eq!(status.halt_epoch, 1);
}

#[test]
fn blueprint_and_dev_eval_docs_reflect_shipped_paper_binary_and_subwallet_remeasurement() {
    let manifest_dir = std::path::Path::new(env!("CARGO_MANIFEST_DIR"));
    let blueprint = std::fs::read_to_string(manifest_dir.join("../../docs/blueprint-pm-carry.md"))
        .expect("read docs/blueprint-pm-carry.md");
    assert!(
        !blueprint.contains("No live network transport, host daemon binary"),
        "docs/blueprint-pm-carry.md still claims no live paper binary exists"
    );
    assert!(
        blueprint.contains("pm_paper_live"),
        "docs/blueprint-pm-carry.md must reference shipped pm_paper_live"
    );

    let dev_eval = std::fs::read_to_string(
        manifest_dir.join("../../docs/data/pm1-dev-2023-2025-evaluation.md"),
    )
    .expect("read docs/data/pm1-dev-2023-2025-evaluation.md");
    assert!(
        dev_eval.contains("Post-`a74a615` Sub-Wallet Borrow Interest Re-Measurement"),
        "Dev evaluation doc must include post-subwallet re-measurement truth table"
    );
    assert!(
        dev_eval.contains("4,277.84"),
        "Dev evaluation doc must record observed sub-wallet interest drag for k=1.0, p=3"
    );
}

#[test]
fn pm_carry_report_canonical_json_passes_paper_live_provenance_and_initializes_session() {
    let universe = PmUniverse::default_large_cap_whitelist().unwrap();
    let symbols = vec![sym("BTCUSDT"), sym("ETHUSDT"), sym("SOLUSDT")];
    let strategy = PmCarryStrategyConfig::pm1(3_500, 6, 72);
    let min_us: i64 = 60_000_000;
    let day_us: i64 = 86_400_000_000;
    // 2024-03-01T00:00:00Z, well inside Dev (< 2025-10-01).
    let start_us: i64 = 1_709_251_200_000_000;
    let n_days: i64 = 12;
    let n_bars = usize::try_from(n_days * 1_440).unwrap();

    let make_bars = |base_ticks: i64| -> Vec<Bar> {
        (0..n_bars)
            .map(|idx| {
                let open_time = start_us + min_us * i64::try_from(idx).unwrap();
                Bar {
                    open_time: UtcMicros::from_micros(open_time),
                    close_time: UtcMicros::from_micros(open_time + min_us - 1_000),
                    available: UtcMicros::from_micros(open_time + min_us),
                    open: Price::from_ticks(base_ticks).unwrap(),
                    high: Price::from_ticks(base_ticks + 50_000_000).unwrap(),
                    low: Price::from_ticks(base_ticks - 50_000_000).unwrap(),
                    close: Price::from_ticks(base_ticks).unwrap(),
                    volume: Qty::from_ticks(1_000 * USDT).unwrap(),
                    count: 1,
                }
            })
            .collect()
    };

    let make_funding = |rate_ticks: i64| -> Vec<FundingStamp> {
        let end_us = start_us + n_days * day_us;
        (0..)
            .map(|k| start_us - 3 * day_us + k * 8 * HOUR_US)
            .take_while(|&ts| ts < end_us)
            .map(|ts| FundingStamp {
                funding_time: UtcMicros::from_micros(ts),
                available: UtcMicros::from_micros(ts + min_us),
                rate: Ratio::from_ticks(rate_ticks),
                interval_hours: 8,
            })
            .collect()
    };

    let prices = [
        ("BTCUSDT", 50_000 * USDT, 50_010 * USDT, 60_000),
        ("ETHUSDT", 3_000 * USDT, 3_001 * USDT, 65_000),
        ("SOLUSDT", 100 * USDT, 100 * USDT + 5_000_000, 70_000),
    ];
    let tapes: Vec<PmSymbolTape> = prices
        .into_iter()
        .map(|(name, spot_px, perp_px, rate)| {
            let symbol = sym(name);
            let rule = universe.rule(&symbol).unwrap().clone();
            let perp = make_bars(perp_px);
            PmSymbolTape {
                rule,
                spot: make_bars(spot_px),
                mark: perp.clone(),
                perp,
                funding: make_funding(rate),
                mark_absences: Vec::new(),
            }
        })
        .collect();

    let sim_cfg = PmSimConfig {
        strategy,
        costs: PmCostModel::headline(),
        initial_usdt: Cash(20_000 * USDT),
        score_start: None,
        allow_holdout: false,
    };
    let output = run_pm_carry(&tapes, &sim_cfg).unwrap();
    let report = build_report(&output, 159)
        .unwrap()
        .with_costs(sim_cfg.costs);
    let json = report.canonical_json();
    let provenance = verify_passing_report_json(&json, &strategy, &symbols)
        .expect("fresh PASS report from run_pm_carry must pass pm_paper_live verification");
    assert!(provenance.label().starts_with("VERIFIED_PASS:"));
    let prov_with_costs =
        StrategyProvenance::verify_with_costs(&json, &strategy, &sim_cfg.costs, &symbols)
            .expect("fresh PASS report with costs block must pass unconditional verify_with_costs");
    assert_eq!(prov_with_costs, provenance);

    // Tampering any single cost field against the real report's costs block must be refused.
    let mut bad_slip = sim_cfg.costs;
    bad_slip.taker_slippage = Ratio::from_ticks(50_000);
    assert!(StrategyProvenance::verify_with_costs(&json, &strategy, &bad_slip, &symbols).is_err());
    let mut bad_spread = sim_cfg.costs;
    bad_spread.entry_basis_spread_bps = 2;
    assert!(
        StrategyProvenance::verify_with_costs(&json, &strategy, &bad_spread, &symbols).is_err()
    );
    let mut bad_basis = sim_cfg.costs;
    bad_basis.interest_basis = PmInterestBasis::IncludeUnrealizedUmPnl;
    assert!(StrategyProvenance::verify_with_costs(&json, &strategy, &bad_basis, &symbols).is_err());
    let mut bad_um_free = sim_cfg.costs;
    bad_um_free.um_free_threshold = Cash(0);
    assert!(
        StrategyProvenance::verify_with_costs(&json, &strategy, &bad_um_free, &symbols).is_err()
    );
    let mut bad_perp_fee = sim_cfg.costs;
    bad_perp_fee.perp_maker_fee = Ratio::from_ticks(20_000);
    assert!(
        StrategyProvenance::verify_with_costs(&json, &strategy, &bad_perp_fee, &symbols).is_err()
    );
    let mut bad_spot_fee = sim_cfg.costs;
    bad_spot_fee.spot_taker_fee = Ratio::from_ticks(80_000);
    assert!(
        StrategyProvenance::verify_with_costs(&json, &strategy, &bad_spot_fee, &symbols).is_err()
    );
    let mut bad_borrow = sim_cfg.costs;
    bad_borrow.negative_usdt_hourly_rate = Ratio::from_ticks(500);
    assert!(
        StrategyProvenance::verify_with_costs(&json, &strategy, &bad_borrow, &symbols).is_err()
    );

    let quotes = core_quotes();
    let initial_funding = BTreeMap::from([
        (sym("BTCUSDT"), funding_series(30_000, BASE_UTC_MS)),
        (sym("ETHUSDT"), funding_series(30_000, BASE_UTC_MS)),
        (sym("SOLUSDT"), funding_series(30_000, BASE_UTC_MS)),
    ]);
    let session = PmPaperSession::new(
        PmPaperConfig {
            symbols,
            initial_usdt: Cash(20_000 * USDT),
            strategy,
            costs: PmCostModel::headline(),
            heartbeat_timeout_us: DEFAULT_HEARTBEAT_TIMEOUT_US,
            provenance,
        },
        &quotes,
        initial_funding,
        Mono::from_micros(0),
        BASE_UTC_MS,
    )
    .unwrap();
    let status = session.status(BASE_UTC_MS + 1_000).unwrap();
    assert!(status.strategy_provenance.starts_with("VERIFIED_PASS:"));
}

fn single_symbol_cfg(
    symbol: &str,
    initial_usdt: Cash,
    strategy: PmCarryStrategyConfig,
    costs: PmCostModel,
) -> PmPaperConfig {
    PmPaperConfig {
        symbols: vec![sym(symbol)],
        initial_usdt,
        strategy,
        costs,
        heartbeat_timeout_us: DEFAULT_HEARTBEAT_TIMEOUT_US,
        provenance: StrategyProvenance::UnverifiedManual,
    }
}

fn ceil_div_i128(num: i128, den: i128) -> i128 {
    let q = num / den;
    let r = num % den;
    if r == 0 {
        q
    } else {
        q + 1
    }
}

#[test]
fn par06_risk_escalation_with_active_resting_maker_cancels_cleanly_without_crash() {
    let mut quotes = BTreeMap::from([
        (sym("BTCUSDT"), quote_at(5_000_000, 5_000_002, 5_000_010)),
        (sym("ETHUSDT"), quote_at(300_000, 300_002, 300_005)),
    ]);
    // Only BTC starts eligible; ETH starts with weak funding so BTC fills first.
    let initial_funding = BTreeMap::from([
        (sym("BTCUSDT"), funding_series(30_000, BASE_UTC_MS)),
        (sym("ETHUSDT"), funding_series(1_000, BASE_UTC_MS)),
    ]);
    let cfg = PmPaperConfig {
        symbols: vec![sym("BTCUSDT"), sym("ETHUSDT")],
        initial_usdt: Cash(20_000 * USDT),
        strategy: PmCarryStrategyConfig::pm1(10_000, 3, 72),
        costs: PmCostModel::headline(),
        heartbeat_timeout_us: DEFAULT_HEARTBEAT_TIMEOUT_US,
        provenance: StrategyProvenance::UnverifiedManual,
    };
    let mut session = PmPaperSession::new(
        cfg,
        &quotes,
        initial_funding,
        Mono::from_micros(0),
        BASE_UTC_MS,
    )
    .unwrap();

    // Tick 1: BTC quotes entry.
    let out1 = session
        .on_poll(
            &quotes,
            &BTreeMap::new(),
            Mono::from_micros(5_000_000),
            BASE_UTC_MS + 5_000,
        )
        .unwrap();
    assert!(out1
        .events
        .iter()
        .any(|e| e.starts_with("ENTRY_QUOTED BTCUSDT")));

    // Tick 2: BTC crosses & fills; ETH gets a huge funding row so ETH becomes eligible and rests a maker.
    let mut crossed_btc = quotes.clone();
    crossed_btc.get_mut(&sym("BTCUSDT")).unwrap().perp_bid = px(5_000_020);
    crossed_btc.get_mut(&sym("BTCUSDT")).unwrap().perp_ask = px(5_000_030);
    let eth_ts_us = i64::try_from(BASE_UTC_MS - 120_000).unwrap() * 1_000;
    let eth_boost = BTreeMap::from([(
        sym("ETHUSDT"),
        vec![FundingStamp {
            funding_time: UtcMicros::from_micros(eth_ts_us),
            available: UtcMicros::from_micros(eth_ts_us + 60_000_000),
            rate: Ratio::from_ticks(300_000),
            interval_hours: 8,
        }],
    )]);
    let out2 = session
        .on_poll(
            &crossed_btc,
            &eth_boost,
            Mono::from_micros(10_000_000),
            BASE_UTC_MS + 10_000,
        )
        .unwrap();
    assert!(out2
        .events
        .iter()
        .any(|e| e.starts_with("MAKER_FILLED_AND_HEDGED BTCUSDT")));
    assert!(out2
        .events
        .iter()
        .any(|e| e.starts_with("ENTRY_QUOTED ETHUSDT")));
    let eth_st = out2
        .status
        .symbols
        .iter()
        .find(|s| s.symbol.as_str() == "ETHUSDT")
        .unwrap();
    assert!(eth_st.resting_maker_limit_ticks.is_some());

    // Tick 3: Severe negative funding on BTC causes >6% equity drawdown -> risk escalation
    // emits CancelAllOpen on ETH's resting maker. Simultaneously ETH's perp_bid crosses above
    // its old limit. Without PAR-06 fix, process_resting_makers crashes with UnexpectedEvent(Canceled).
    quotes = crossed_btc;
    quotes.get_mut(&sym("ETHUSDT")).unwrap().perp_bid = px(300_020);
    quotes.get_mut(&sym("ETHUSDT")).unwrap().perp_ask = px(300_030);
    let shock_ts_us = i64::try_from(BASE_UTC_MS + 15_000).unwrap() * 1_000;
    let shock_funding = BTreeMap::from([(
        sym("BTCUSDT"),
        vec![FundingStamp {
            funding_time: UtcMicros::from_micros(shock_ts_us),
            available: UtcMicros::from_micros(shock_ts_us + 60_000_000),
            rate: Ratio::from_ticks(-25_000_000), // -25% funding shock -> >6% portfolio DD
            interval_hours: 8,
        }],
    )]);
    let out3 = session
        .on_poll(
            &quotes,
            &shock_funding,
            Mono::from_micros(15_000_000),
            BASE_UTC_MS + 15_000,
        )
        .expect("risk escalation with active resting maker must not crash on_poll");
    assert_ne!(session.engine().risk_mode(), PmRiskMode::Normal);
    let eth_after = out3
        .status
        .symbols
        .iter()
        .find(|s| s.symbol.as_str() == "ETHUSDT")
        .unwrap();
    assert_eq!(eth_after.resting_maker_limit_ticks, None);
    assert_eq!(eth_after.maker_quotes_filled, 0);
}

#[test]
fn par02_borrow_interest_respects_um_free_threshold_and_interest_basis() {
    // Part A: Stress config (IncludeUnrealizedUmPnl, um_free_threshold = 0) accrues UM interest
    // on unrealized short loss during a +50% SOL rally even when unified USDT > 0.
    let base_ms = 1_765_000_800_000u64; // exact UTC hour boundary
    let quotes = BTreeMap::from([(sym("SOLUSDT"), quote_at(10_000, 10_002, 10_004))]);
    let funding = BTreeMap::from([(sym("SOLUSDT"), funding_series(30_000, base_ms))]);
    let stress_costs = PmCostModel::stress();
    let mut stress_session = PmPaperSession::new(
        single_symbol_cfg(
            "SOLUSDT",
            Cash(20_000 * USDT),
            PmCarryStrategyConfig::pm1(10_000, 3, 72),
            stress_costs,
        ),
        &quotes,
        funding.clone(),
        Mono::from_micros(0),
        base_ms,
    )
    .unwrap();
    stress_session
        .on_poll(
            &quotes,
            &BTreeMap::new(),
            Mono::from_micros(5_000_000),
            base_ms + 5_000,
        )
        .unwrap();
    let mut crossed = quotes.clone();
    crossed.get_mut(&sym("SOLUSDT")).unwrap().perp_bid = px(10_010);
    crossed.get_mut(&sym("SOLUSDT")).unwrap().perp_ask = px(10_012);
    stress_session
        .on_poll(
            &crossed,
            &BTreeMap::new(),
            Mono::from_micros(10_000_000),
            base_ms + 10_000,
        )
        .unwrap();

    // Rally SOL +50% (100 -> 150) and cross one UTC hour boundary.
    let rally = BTreeMap::from([(sym("SOLUSDT"), quote_at(15_000, 15_000, 15_002))]);
    let before_hr = stress_session
        .on_poll(
            &rally,
            &BTreeMap::new(),
            Mono::from_micros(20_000_000),
            base_ms + 20_000,
        )
        .unwrap();
    let um_eff_before = stress_session
        .engine()
        .ledger()
        .um_effective_usdt(stress_session.engine().marks())
        .unwrap()
        .0;
    assert!(um_eff_before < 0);
    let expected_stress_int = ceil_div_i128(
        i128::from(-um_eff_before) * i128::from(stress_costs.negative_usdt_hourly_rate.ticks()),
        SCALE,
    );
    assert_eq!(before_hr.status.total_interest_paid_ticks, 0);

    let after_hr = stress_session
        .on_poll(
            &rally,
            &BTreeMap::new(),
            Mono::from_micros(3_600_000_000),
            base_ms + 3_600_000,
        )
        .unwrap();
    assert!(
        after_hr.status.usdt_balance_ticks > 0,
        "unified USDT stays positive via CM buffer"
    );
    assert_eq!(
        i128::from(after_hr.status.total_interest_paid_ticks),
        expected_stress_int,
        "IncludeUnrealizedUmPnl stress mode must charge exact UM borrow interest on unrealized rally loss"
    );

    // Part B: Headline config (RealizedWalletOnly, um_free_threshold = 1,000 USDT) must NOT
    // charge UM interest when realized UM deficit is inside the 1,000 USDT free band, and MUST
    // charge exact interest on only the excess once deficit crosses 1,000 USDT.
    let mut strat = PmCarryStrategyConfig::pm1(10_000, 3, 72);
    strat.max_symbol_weight_bps = 10_000;
    strat.min_usdt_buffer_bps = 0;
    strat.c_rt = Ratio::from_ticks(0);
    let mut hl_costs = PmCostModel::headline();
    hl_costs.um_free_threshold = Cash(1_000 * USDT);
    hl_costs.interest_basis = PmInterestBasis::RealizedWalletOnly;
    let mut hl_session = PmPaperSession::new(
        single_symbol_cfg("SOLUSDT", Cash(20_000 * USDT), strat, hl_costs),
        &quotes,
        funding,
        Mono::from_micros(0),
        base_ms,
    )
    .unwrap();
    hl_session
        .on_poll(
            &quotes,
            &BTreeMap::new(),
            Mono::from_micros(5_000_000),
            base_ms + 5_000,
        )
        .unwrap();
    hl_session
        .on_poll(
            &crossed,
            &BTreeMap::new(),
            Mono::from_micros(10_000_000),
            base_ms + 10_000,
        )
        .unwrap();
    // Apply negative funding (~200 USDT debit on ~20k notional -> -1%) keeping UM inside 1,000 USDT free band.
    let f1_us = i64::try_from(base_ms + 15_000).unwrap() * 1_000;
    let neg_small = BTreeMap::from([(
        sym("SOLUSDT"),
        vec![FundingStamp {
            funding_time: UtcMicros::from_micros(f1_us),
            available: UtcMicros::from_micros(f1_us + 60_000_000),
            rate: Ratio::from_ticks(-1_000_000),
            interval_hours: 8,
        }],
    )]);
    let before_hr1 = hl_session
        .on_poll(
            &crossed,
            &neg_small,
            Mono::from_micros(15_000_000),
            base_ms + 15_000,
        )
        .unwrap();
    let cm_before = before_hr1.status.cm_usdt_ticks;
    let um_before = before_hr1.status.um_usdt_ticks;
    assert!(um_before < 0 && -um_before < 1_000 * USDT);
    // Compute expected CM-only interest (UM is inside 1,000 USDT free band).
    let expected_cm_int = if cm_before < 0 {
        ceil_div_i128(
            i128::from(-cm_before) * i128::from(hl_costs.negative_usdt_hourly_rate.ticks()),
            SCALE,
        )
    } else {
        0
    };
    let after_hr1 = hl_session
        .on_poll(
            &crossed,
            &BTreeMap::new(),
            Mono::from_micros(3_600_000_000),
            base_ms + 3_600_000,
        )
        .unwrap();
    assert_eq!(
        i128::from(after_hr1.status.total_interest_paid_ticks),
        expected_cm_int,
        "UM deficit inside 1,000 USDT free band must incur 0 UM interest"
    );

    // Push UM deficit past 1,000 USDT free band (another -1,200 USDT funding -> ~-1,400 USDT UM)
    // and verify ONLY the excess above 1,000 USDT accrues UM interest on the next hour.
    let f2_us = i64::try_from(base_ms + 3_615_000).unwrap() * 1_000;
    let neg_big = BTreeMap::from([(
        sym("SOLUSDT"),
        vec![FundingStamp {
            funding_time: UtcMicros::from_micros(f2_us),
            available: UtcMicros::from_micros(f2_us + 60_000_000),
            rate: Ratio::from_ticks(-6_000_000), // -6% -> ~-1,200 USDT
            interval_hours: 8,
        }],
    )]);
    let before_hr2 = hl_session
        .on_poll(
            &crossed,
            &neg_big,
            Mono::from_micros(3_615_000_000),
            base_ms + 3_615_000,
        )
        .unwrap();
    let cm2 = before_hr2.status.cm_usdt_ticks;
    let um2 = before_hr2.status.um_usdt_ticks;
    assert!(um2 < -1_000 * USDT, "UM must breach 1,000 USDT free band");
    let excess_um = -um2 - 1_000 * USDT;
    let expected_cm2 = if cm2 < 0 {
        ceil_div_i128(
            i128::from(-cm2) * i128::from(hl_costs.negative_usdt_hourly_rate.ticks()),
            SCALE,
        )
    } else {
        0
    };
    let expected_um2 = ceil_div_i128(
        i128::from(excess_um) * i128::from(hl_costs.negative_usdt_hourly_rate.ticks()),
        SCALE,
    );
    let after_hr2 = hl_session
        .on_poll(
            &crossed,
            &BTreeMap::new(),
            Mono::from_micros(7_200_000_000),
            base_ms + 7_200_000,
        )
        .unwrap();
    let hr2_delta =
        after_hr2.status.total_interest_paid_ticks - before_hr2.status.total_interest_paid_ticks;
    assert_eq!(
        i128::from(hr2_delta),
        expected_cm2 + expected_um2,
        "UM interest must apply only to excess above 1,000 USDT free threshold"
    );
}

#[test]
fn par05_dynamic_slice_caps_allow_entry_after_equity_growth_and_entry_after_price_crash() {
    // Part A: Equity doubles from 20,000 to ~40,000 USDT -> new entry at 35% (~14,000 USDT)
    // exceeds the initial frozen 7,000 USDT cap and must still be approved and quoted.
    let base_ms = 1_765_000_800_000u64;
    let quotes = BTreeMap::from([(sym("BTCUSDT"), quote_at(5_000_000, 5_000_002, 5_000_010))]);
    let mut crossed = quotes.clone();
    crossed.get_mut(&sym("BTCUSDT")).unwrap().perp_bid = px(5_000_020);
    crossed.get_mut(&sym("BTCUSDT")).unwrap().perp_ask = px(5_000_030);
    let mut strat = PmCarryStrategyConfig::pm1(100, 1, 1);
    strat.min_hold_hours = 1;
    let mut session = PmPaperSession::new(
        single_symbol_cfg(
            "BTCUSDT",
            Cash(20_000 * USDT),
            strat,
            PmCostModel::headline(),
        ),
        &quotes,
        BTreeMap::from([(sym("BTCUSDT"), funding_series(30_000, base_ms))]),
        Mono::from_micros(0),
        base_ms,
    )
    .unwrap();
    // Quote & fill initial entry (~7,000 USDT).
    let q0 = session
        .on_poll(
            &quotes,
            &BTreeMap::new(),
            Mono::from_micros(5_000_000),
            base_ms + 5_000,
        )
        .unwrap();
    assert!(q0
        .events
        .iter()
        .any(|e| e.starts_with("ENTRY_QUOTED BTCUSDT")));
    let f0 = session
        .on_poll(
            &crossed,
            &BTreeMap::new(),
            Mono::from_micros(10_000_000),
            base_ms + 10_000,
        )
        .unwrap();
    assert!(f0
        .events
        .iter()
        .any(|e| e.starts_with("MAKER_FILLED_AND_HEDGED BTCUSDT")));

    // Huge positive funding credits ~21,000 USDT -> equity ~41,000 USDT!
    let big_ts = i64::try_from(base_ms + 60_000).unwrap() * 1_000;
    let big_fund = BTreeMap::from([(
        sym("BTCUSDT"),
        vec![FundingStamp {
            funding_time: UtcMicros::from_micros(big_ts),
            available: UtcMicros::from_micros(big_ts + 60_000_000),
            rate: Ratio::from_ticks(300_000_000), // +300% funding
            interval_hours: 8,
        }],
    )]);
    session
        .on_poll(
            &crossed,
            &big_fund,
            Mono::from_micros(60_000_000),
            base_ms + 60_000,
        )
        .unwrap();

    // After 2h (> min_hold_hours = 1), negative funding triggers exit (ReduceCarry).
    let exit_ms = base_ms + 7_200_000;
    let neg_ts = i64::try_from(exit_ms - 120_000).unwrap() * 1_000;
    let neg_fund = BTreeMap::from([(
        sym("BTCUSDT"),
        vec![FundingStamp {
            funding_time: UtcMicros::from_micros(neg_ts),
            available: UtcMicros::from_micros(neg_ts + 60_000_000),
            rate: Ratio::from_ticks(-10_000),
            interval_hours: 8,
        }],
    )]);
    let exit_quote_out = session
        .on_poll(
            &quotes,
            &neg_fund,
            Mono::from_micros(7_200_000_000),
            exit_ms,
        )
        .unwrap();
    assert!(
        exit_quote_out
            .events
            .iter()
            .any(|e| e.starts_with("EXIT_QUOTED BTCUSDT")),
        "expected EXIT_QUOTED, got {:?}",
        exit_quote_out.events
    );
    // Cross exit maker (perp_ask < limit) to flatten.
    let mut exit_cross = quotes.clone();
    exit_cross.get_mut(&sym("BTCUSDT")).unwrap().perp_bid = px(4_999_980);
    exit_cross.get_mut(&sym("BTCUSDT")).unwrap().perp_ask = px(4_999_990);
    let flat_out = session
        .on_poll(
            &exit_cross,
            &BTreeMap::new(),
            Mono::from_micros(7_205_000_000),
            exit_ms + 5_000,
        )
        .unwrap();
    assert!(flat_out
        .events
        .iter()
        .any(|e| e.starts_with("MAKER_FILLED_AND_HEDGED BTCUSDT")));
    assert_eq!(flat_out.status.symbols[0].perp_short_qty_ticks, 0);
    assert!(flat_out.status.total_equity_ticks > 35_000 * USDT);

    // New positive funding arrives (past exit settlement cooldown) -> must re-enter at ~35% of
    // live equity (> 12,000 USDT, well above initial 7,000 USDT cap) without SliceNotionalLimit!
    let re_ms = exit_ms + 300_000;
    let pos_ts = i64::try_from(re_ms - 120_000).unwrap() * 1_000;
    let pos_fund = BTreeMap::from([(
        sym("BTCUSDT"),
        vec![FundingStamp {
            funding_time: UtcMicros::from_micros(pos_ts),
            available: UtcMicros::from_micros(pos_ts + 60_000_000),
            rate: Ratio::from_ticks(50_000),
            interval_hours: 8,
        }],
    )]);
    let reentry = session
        .on_poll(&quotes, &pos_fund, Mono::from_micros(7_500_000_000), re_ms)
        .unwrap();
    assert!(
        reentry
            .events
            .iter()
            .any(|e| e.starts_with("ENTRY_QUOTED BTCUSDT")),
        "dynamic max_slice_notional must allow entry after equity growth; got {:?}",
        reentry.events
    );

    // Part B: 75% price crash while flat (SOL 100 -> 25) requires 280 SOL for 7,000 USDT notional,
    // which exceeds the initial frozen slice_cap of 140 SOL -> must still quote cleanly.
    let sol_init = BTreeMap::from([(sym("SOLUSDT"), quote_at(10_000, 10_002, 10_004))]);
    let mut sol_session = PmPaperSession::new(
        single_symbol_cfg(
            "SOLUSDT",
            Cash(20_000 * USDT),
            PmCarryStrategyConfig::pm1(10_000, 3, 72),
            PmCostModel::headline(),
        ),
        &sol_init,
        BTreeMap::from([(sym("SOLUSDT"), funding_series(30_000, base_ms))]),
        Mono::from_micros(0),
        base_ms,
    )
    .unwrap();
    let sol_crashed = BTreeMap::from([(sym("SOLUSDT"), quote_at(2_500, 2_502, 2_504))]);
    let sol_out = sol_session
        .on_poll(
            &sol_crashed,
            &BTreeMap::new(),
            Mono::from_micros(5_000_000),
            base_ms + 5_000,
        )
        .unwrap();
    assert!(
        sol_out
            .events
            .iter()
            .any(|e| e.starts_with("ENTRY_QUOTED SOLUSDT")),
        "dynamic slice_cap must allow entry after >50% price crash; got {:?}",
        sol_out.events
    );

    // Part C: Fill that 280 SOL position at 25 USDT, then crash SOL further by 75% to 6 USDT
    // (position qty stays 280 SOL) and verify exit quoting succeeds cleanly (dynamic cap covers held_qty).
    let mut sol_fill_q = sol_crashed.clone();
    sol_fill_q.get_mut(&sym("SOLUSDT")).unwrap().perp_bid = px(2_510);
    sol_fill_q.get_mut(&sym("SOLUSDT")).unwrap().perp_ask = px(2_512);
    let sol_filled = sol_session
        .on_poll(
            &sol_fill_q,
            &BTreeMap::new(),
            Mono::from_micros(10_000_000),
            base_ms + 10_000,
        )
        .unwrap();
    assert!(sol_filled.status.symbols[0].perp_short_qty_ticks >= 270 * USDT);

    // Trigger risk rail unwind via negative funding shock alongside a further price drop to 6 USDT.
    let crash2 = BTreeMap::from([(sym("SOLUSDT"), quote_at(600, 600, 602))]);
    let shock_ts = i64::try_from(base_ms + 15_000).unwrap() * 1_000;
    let shock = BTreeMap::from([(
        sym("SOLUSDT"),
        vec![FundingStamp {
            funding_time: UtcMicros::from_micros(shock_ts),
            available: UtcMicros::from_micros(shock_ts + 60_000_000),
            rate: Ratio::from_ticks(-60_000_000), // severe funding loss -> DeleverOnly/Halted
            interval_hours: 8,
        }],
    )]);
    let sol_exit_q = sol_session
        .on_poll(
            &crash2,
            &shock,
            Mono::from_micros(15_000_000),
            base_ms + 15_000,
        )
        .unwrap();
    assert!(
        sol_exit_q
            .events
            .iter()
            .any(|e| e.starts_with("EXIT_QUOTED SOLUSDT")),
        "dynamic slice_cap must allow exit of held position even after severe crash; got {:?}",
        sol_exit_q.events
    );
}

#[test]
fn par07_fee_rounding_matches_single_division_and_conserves_round_trip_equity() {
    // Choose spot_ask = 3,000.00000001 with 0 slippage so qty * spot_ask has non-zero
    // remainder mod 10^8 and single-division ceil(qty * px * rate / 10^16) differs by +1 tick
    // from double-rounded ceil(floor(qty * px / 10^8) * rate / 10^8).
    let base_ms = 1_765_000_800_000u64;
    let eth_spot_ask = Price::from_ticks(1_000 * USDT + 1).unwrap(); // 1,000.00000001
    let eth_spot_bid = Price::from_ticks(1_000 * USDT).unwrap();
    let eth_perp_bid = Price::from_ticks(1_000 * USDT + 10_000_000).unwrap(); // 1,000.10
    let eth_perp_ask = Price::from_ticks(1_000 * USDT + 20_000_000).unwrap(); // 1,000.20
    let quote = LiveQuote {
        spot_bid: eth_spot_bid,
        spot_ask: eth_spot_ask,
        perp_bid: eth_perp_bid,
        perp_ask: eth_perp_ask,
        mark_price: eth_perp_bid,
        index_price: eth_spot_bid,
        last_funding_rate: Ratio::from_ticks(30_000),
        next_funding_time_ms: base_ms + 3_600_000,
    };
    let mut costs = PmCostModel::headline();
    costs.taker_slippage = Ratio::from_ticks(0);
    // Size so ETH qty is exact 1.000 ETH or 0.010 ETH (let's use 100 USDT initial -> 35 USDT -> 0.034 ETH).
    // With 1,000 USDT initial and 35% cap -> 350 USDT -> 0.349 ETH = 34_900_000 ticks.
    // Check: 34_900_000 * (100_000_000_001) mod 10^8 = 34_900_000 != 0!
    // floor(notl) = 34_900_000_000; floor(notl) * 75_000 / 10^8 = 26_175_000 EXACT (double-round).
    // Single-round: ceil((34_900_000 * 100_000_000_001 * 75_000) / 10^16) = 26_175_001 (+1 tick)!
    let mut session = PmPaperSession::new(
        single_symbol_cfg(
            "ETHUSDT",
            Cash(1_000 * USDT),
            PmCarryStrategyConfig::pm1(10_000, 1, 72),
            costs,
        ),
        &BTreeMap::from([(sym("ETHUSDT"), quote)]),
        BTreeMap::from([(sym("ETHUSDT"), funding_series(30_000, base_ms))]),
        Mono::from_micros(0),
        base_ms,
    )
    .unwrap();
    session
        .on_poll(
            &BTreeMap::from([(sym("ETHUSDT"), quote)]),
            &BTreeMap::new(),
            Mono::from_micros(5_000_000),
            base_ms + 5_000,
        )
        .unwrap();
    let mut crossed = quote;
    crossed.perp_bid = Price::from_ticks(eth_perp_ask.ticks() + 10_000_000).unwrap();
    crossed.perp_ask = Price::from_ticks(crossed.perp_bid.ticks() + 10_000_000).unwrap();
    let filled = session
        .on_poll(
            &BTreeMap::from([(sym("ETHUSDT"), crossed)]),
            &BTreeMap::new(),
            Mono::from_micros(10_000_000),
            base_ms + 10_000,
        )
        .unwrap();
    let eth = &filled.status.symbols[0];
    let q_ticks = i128::from(eth.perp_short_qty_ticks);
    assert!(q_ticks > 0);
    let expected_perp_fee = ceil_div_i128(
        q_ticks * i128::from(eth_perp_ask.ticks()) * i128::from(costs.perp_maker_fee.ticks()),
        SCALE * SCALE,
    );
    let expected_spot_fee = ceil_div_i128(
        q_ticks * i128::from(eth_spot_ask.ticks()) * i128::from(costs.spot_taker_fee.ticks()),
        SCALE * SCALE,
    );
    assert_eq!(
        i128::from(eth.fees_paid_ticks),
        expected_perp_fee + expected_spot_fee,
        "paper fee must match single-division sim formula exactly (no double-rounding drift)"
    );
}

#[test]
fn par09_unsorted_fresh_funding_does_not_drop_earlier_settlements() {
    let base_ms = 1_765_000_800_000u64;
    let quotes = BTreeMap::from([(sym("BTCUSDT"), quote_at(5_000_000, 5_000_002, 5_000_010))]);
    let mut crossed = quotes.clone();
    crossed.get_mut(&sym("BTCUSDT")).unwrap().perp_bid = px(5_000_020);
    crossed.get_mut(&sym("BTCUSDT")).unwrap().perp_ask = px(5_000_030);
    let mut session = PmPaperSession::new(
        single_symbol_cfg(
            "BTCUSDT",
            Cash(20_000 * USDT),
            PmCarryStrategyConfig::pm1(10_000, 3, 72),
            PmCostModel::headline(),
        ),
        &quotes,
        BTreeMap::from([(sym("BTCUSDT"), funding_series(30_000, base_ms))]),
        Mono::from_micros(0),
        base_ms,
    )
    .unwrap();
    session
        .on_poll(
            &quotes,
            &BTreeMap::new(),
            Mono::from_micros(5_000_000),
            base_ms + 5_000,
        )
        .unwrap();
    session
        .on_poll(
            &crossed,
            &BTreeMap::new(),
            Mono::from_micros(10_000_000),
            base_ms + 10_000,
        )
        .unwrap();

    // Deliver two new settlements in REVERSE timestamp order.
    let t1 = i64::try_from(base_ms + 15_000).unwrap() * 1_000;
    let t2 = i64::try_from(base_ms + 20_000).unwrap() * 1_000;
    let unsorted = BTreeMap::from([(
        sym("BTCUSDT"),
        vec![
            FundingStamp {
                funding_time: UtcMicros::from_micros(t2),
                available: UtcMicros::from_micros(t2 + 60_000_000),
                rate: Ratio::from_ticks(10_000),
                interval_hours: 8,
            },
            FundingStamp {
                funding_time: UtcMicros::from_micros(t1),
                available: UtcMicros::from_micros(t1 + 60_000_000),
                rate: Ratio::from_ticks(20_000),
                interval_hours: 8,
            },
        ],
    )]);
    let out = session
        .on_poll(
            &crossed,
            &unsorted,
            Mono::from_micros(25_000_000),
            base_ms + 25_000,
        )
        .unwrap();
    assert_eq!(
        out.status.symbols[0].funding_settlements_applied, 2,
        "unsorted fresh_funding must settle both T1 and T2 without dropping earlier rows"
    );
}

#[test]
fn par10_verify_passing_report_enforces_all_ten_strategy_fields() {
    let syms = vec![sym("BTCUSDT"), sym("ETHUSDT"), sym("SOLUSDT")];
    let strat = PmCarryStrategyConfig::pm1(15_000, 3, 72);
    let make_json =
        |c_rt: i64, exit_pred: &str, win_h: u32, max_w: u32, min_buf: u32, timeout_us: u64| {
            format!(
                r#"{{
                "net_return_bps": 1600,
                "trial_count_total": 12,
                "strategy": {{
                    "c_rt_ticks": {c_rt},
                    "entry_cost_multiple_bps": 15000,
                    "exit_predicate": "{exit_pred}",
                    "maker_timeout_us": {timeout_us},
                    "max_symbol_weight_bps": {max_w},
                    "min_entry_basis_bps": 0,
                    "min_hold_hours": 72,
                    "min_usdt_buffer_bps": {min_buf},
                    "negative_exit_persistence": 3,
                    "trailing_funding_window_hours": {win_h}
                }},
                "per_symbol_funding_net": {{"BTCUSDT": 100, "ETHUSDT": 100, "SOLUSDT": 100}},
                "gate_verdict": {{"status": "PASS", "failures": []}}
            }}"#
            )
        };
    let good = make_json(226_000, "non_positive", 72, 3_500, 1_500, 600_000_000);
    assert!(verify_passing_report_json(&good, &strat, &syms).is_ok());

    // Tampering with ANY of the 6 previously unverified fields must be refused!
    let tampered = [
        (
            "c_rt_ticks",
            make_json(100_000, "non_positive", 72, 3_500, 1_500, 600_000_000),
        ),
        (
            "exit_predicate",
            make_json(226_000, "strictly_negative", 72, 3_500, 1_500, 600_000_000),
        ),
        (
            "trailing_funding_window_hours",
            make_json(226_000, "non_positive", 24, 3_500, 1_500, 600_000_000),
        ),
        (
            "max_symbol_weight_bps",
            make_json(226_000, "non_positive", 72, 2_500, 1_500, 600_000_000),
        ),
        (
            "min_usdt_buffer_bps",
            make_json(226_000, "non_positive", 72, 3_500, 500, 600_000_000),
        ),
        (
            "maker_timeout_us",
            make_json(226_000, "non_positive", 72, 3_500, 1_500, 60_000_000),
        ),
    ];
    for (field, payload) in tampered {
        assert!(
            verify_passing_report_json(&payload, &strat, &syms).is_err(),
            "tampered strategy.{field} must be refused"
        );
    }

    // Legacy 4-field strategy JSON missing the 6 extra fields must also be refused.
    let partial_4_fields = r#"{
        "net_return_bps": 1600,
        "trial_count_total": 12,
        "strategy": {"entry_cost_multiple_bps": 15000, "min_entry_basis_bps": 0, "negative_exit_persistence": 3, "min_hold_hours": 72},
        "per_symbol_funding_net": {"BTCUSDT": 100, "ETHUSDT": 100, "SOLUSDT": 100},
        "gate_verdict": {"status": "PASS", "failures": []}
    }"#;
    assert!(
        verify_passing_report_json(partial_4_fields, &strat, &syms).is_err(),
        "4-field partial strategy JSON must be refused once all 10 fields are enforced"
    );

    // Verify unconditional costs block validation via StrategyProvenance::verify_with_costs.
    assert!(
        StrategyProvenance::verify_with_costs(&good, &strat, &PmCostModel::headline(), &syms)
            .is_err(),
        "verify_with_costs must unconditionally refuse reports missing the costs block"
    );
    let make_with_costs = |perp_maker: i64,
                           spot_taker: i64,
                           slip: i64,
                           borrow: i64,
                           um_free: i64,
                           spread: i64,
                           basis: &str| {
        format!(
            r#"{{
                "net_return_bps": 1600,
                "trial_count_total": 12,
                "strategy": {{
                    "c_rt_ticks": 226000,
                    "entry_cost_multiple_bps": 15000,
                    "exit_predicate": "non_positive",
                    "maker_timeout_us": 600000000,
                    "max_symbol_weight_bps": 3500,
                    "min_entry_basis_bps": 0,
                    "min_hold_hours": 72,
                    "min_usdt_buffer_bps": 1500,
                    "negative_exit_persistence": 3,
                    "trailing_funding_window_hours": 72
                }},
                "costs": {{
                    "entry_basis_spread_bps": {spread},
                    "interest_basis": "{basis}",
                    "negative_usdt_hourly_rate_ticks": {borrow},
                    "perp_maker_fee_ticks": {perp_maker},
                    "spot_taker_fee_ticks": {spot_taker},
                    "taker_slippage_ticks": {slip},
                    "um_free_threshold_ticks": {um_free}
                }},
                "per_symbol_funding_net": {{"BTCUSDT": 100, "ETHUSDT": 100, "SOLUSDT": 100}},
                "gate_verdict": {{"status": "PASS", "failures": []}}
            }}"#
        )
    };
    let headline = PmCostModel::headline();
    let matching_costs = make_with_costs(
        18_000,
        75_000,
        20_000,
        2_283,
        100_000_000_000,
        0,
        "realized_wallet_only",
    );
    assert!(
        StrategyProvenance::verify_with_costs(&matching_costs, &strat, &headline, &syms).is_ok()
    );
    // Tampering ANY single one of the 7 cost fields (or passing a negative value) must be refused.
    let tampered_costs = [
        (
            "perp_maker_fee_ticks",
            make_with_costs(
                19_000,
                75_000,
                20_000,
                2_283,
                100_000_000_000,
                0,
                "realized_wallet_only",
            ),
        ),
        (
            "spot_taker_fee_ticks",
            make_with_costs(
                18_000,
                80_000,
                20_000,
                2_283,
                100_000_000_000,
                0,
                "realized_wallet_only",
            ),
        ),
        (
            "taker_slippage_ticks",
            make_with_costs(
                18_000,
                75_000,
                50_000,
                2_283,
                100_000_000_000,
                0,
                "realized_wallet_only",
            ),
        ),
        (
            "negative_usdt_hourly_rate_ticks",
            make_with_costs(
                18_000,
                75_000,
                20_000,
                500,
                100_000_000_000,
                0,
                "realized_wallet_only",
            ),
        ),
        (
            "um_free_threshold_ticks",
            make_with_costs(18_000, 75_000, 20_000, 2_283, 0, 0, "realized_wallet_only"),
        ),
        (
            "entry_basis_spread_bps",
            make_with_costs(
                18_000,
                75_000,
                20_000,
                2_283,
                100_000_000_000,
                2,
                "realized_wallet_only",
            ),
        ),
        (
            "interest_basis",
            make_with_costs(
                18_000,
                75_000,
                20_000,
                2_283,
                100_000_000_000,
                0,
                "include_unrealized_um_pnl",
            ),
        ),
        (
            "negative_slippage",
            make_with_costs(
                18_000,
                75_000,
                -1,
                2_283,
                100_000_000_000,
                0,
                "realized_wallet_only",
            ),
        ),
        (
            "negative_spread",
            make_with_costs(
                18_000,
                75_000,
                20_000,
                2_283,
                100_000_000_000,
                -1,
                "realized_wallet_only",
            ),
        ),
    ];
    for (field, payload) in tampered_costs {
        assert!(
            StrategyProvenance::verify_with_costs(&payload, &strat, &headline, &syms).is_err(),
            "tampered costs.{field} must be refused"
        );
    }
    let _ = FundingExitPredicate::NonPositive;
}

#[test]
fn paper_session_full_round_trip_exit_cooldown_and_zero_tick_equity_conservation() {
    let base_ms = 1_765_000_800_000u64;
    let entry_quote = quote_at(300_000, 300_010, 300_020); // spot 2999.99/3000.01, perp 3000.10/3000.20
    let mut entry_cross = entry_quote;
    entry_cross.perp_bid = px(300_030);
    entry_cross.perp_ask = px(300_040);

    let costs = PmCostModel::headline();
    let strat = PmCarryStrategyConfig::pm1(100, 1, 1); // k=0.01, p=1, H_min=1h
    let initial = Cash(20_000 * USDT);
    let mut session = PmPaperSession::new(
        single_symbol_cfg("ETHUSDT", initial, strat, costs),
        &BTreeMap::from([(sym("ETHUSDT"), entry_quote)]),
        BTreeMap::from([(sym("ETHUSDT"), funding_series(30_000, base_ms))]),
        Mono::from_micros(0),
        base_ms,
    )
    .unwrap();

    // 1. Place entry maker at perp_ask = 3,000.20.
    let q1 = session
        .on_poll(
            &BTreeMap::from([(sym("ETHUSDT"), entry_quote)]),
            &BTreeMap::new(),
            Mono::from_micros(5_000_000),
            base_ms + 5_000,
        )
        .unwrap();
    assert_eq!(q1.events.len(), 1);
    let entry_limit = q1.status.symbols[0].resting_maker_limit_ticks.unwrap();
    assert_eq!(entry_limit, entry_quote.perp_ask.ticks());

    // 2. Fill entry perp maker + spot taker hedge.
    let f1 = session
        .on_poll(
            &BTreeMap::from([(sym("ETHUSDT"), entry_cross)]),
            &BTreeMap::new(),
            Mono::from_micros(10_000_000),
            base_ms + 10_000,
        )
        .unwrap();
    let qty_ticks = f1.status.symbols[0].perp_short_qty_ticks;
    assert!(qty_ticks > 0);
    assert_eq!(f1.status.symbols[0].spot_qty_ticks, qty_ticks);

    // Exact hand-derived entry numbers:
    let spot_buy_px = ceil_div_i128(
        i128::from(entry_cross.spot_ask.ticks())
            * (SCALE + i128::from(costs.taker_slippage.ticks())),
        SCALE,
    );
    let spot_buy_notl = ceil_div_i128(i128::from(qty_ticks) * spot_buy_px, SCALE);
    let entry_perp_fee = ceil_div_i128(
        i128::from(qty_ticks) * i128::from(entry_limit) * i128::from(costs.perp_maker_fee.ticks()),
        SCALE * SCALE,
    );
    let entry_spot_fee = ceil_div_i128(
        i128::from(qty_ticks) * spot_buy_px * i128::from(costs.spot_taker_fee.ticks()),
        SCALE * SCALE,
    );
    assert_eq!(
        i128::from(f1.status.total_fees_paid_ticks),
        entry_perp_fee + entry_spot_fee
    );

    // 3. Apply positive funding (+10 bps) at mark = 3,000.35 (entry_cross.mark_price).
    let pos_fund_ts = i64::try_from(base_ms + 60_000).unwrap() * 1_000;
    let pos_rate = 100_000i64;
    let expected_pos_funding =
        (i128::from(qty_ticks) * i128::from(entry_cross.mark_price.ticks()) * i128::from(pos_rate))
            / (SCALE * SCALE);
    let f_pos = session
        .on_poll(
            &BTreeMap::from([(sym("ETHUSDT"), entry_cross)]),
            &BTreeMap::from([(
                sym("ETHUSDT"),
                vec![FundingStamp {
                    funding_time: UtcMicros::from_micros(pos_fund_ts),
                    available: UtcMicros::from_micros(pos_fund_ts + 60_000_000),
                    rate: Ratio::from_ticks(pos_rate),
                    interval_hours: 8,
                }],
            )]),
            Mono::from_micros(60_000_000),
            base_ms + 60_000,
        )
        .unwrap();
    assert_eq!(
        i128::from(f_pos.status.total_funding_net_ticks),
        expected_pos_funding
    );

    // 4. Advance > 1h (min_hold_hours = 1) with price move to 3,050 and negative funding -> exit!
    let exit_ms = base_ms + 7_200_000;
    let exit_quote = quote_at(305_000, 305_010, 305_020);
    let neg_fund_ts = i64::try_from(exit_ms - 120_000).unwrap() * 1_000;
    let neg_rate = -20_000i64;
    let expected_neg_funding = -ceil_div_i128(
        i128::from(qty_ticks) * i128::from(exit_quote.mark_price.ticks()) * i128::from(-neg_rate),
        SCALE * SCALE,
    );
    let ex_q = session
        .on_poll(
            &BTreeMap::from([(sym("ETHUSDT"), exit_quote)]),
            &BTreeMap::from([(
                sym("ETHUSDT"),
                vec![FundingStamp {
                    funding_time: UtcMicros::from_micros(neg_fund_ts),
                    available: UtcMicros::from_micros(neg_fund_ts + 60_000_000),
                    rate: Ratio::from_ticks(neg_rate),
                    interval_hours: 8,
                }],
            )]),
            Mono::from_micros(7_200_000_000),
            exit_ms,
        )
        .unwrap();
    assert!(ex_q
        .events
        .iter()
        .any(|e| e.starts_with("EXIT_QUOTED ETHUSDT")));
    let exit_limit = ex_q.status.symbols[0].resting_maker_limit_ticks.unwrap();
    assert_eq!(exit_limit, exit_quote.perp_bid.ticks());

    // 5. Cross exit maker (perp_ask < exit_limit) -> fill & flatten!
    let mut exit_cross = exit_quote;
    exit_cross.perp_bid = px(304_980);
    exit_cross.perp_ask = px(304_990);
    let ex_f = session
        .on_poll(
            &BTreeMap::from([(sym("ETHUSDT"), exit_cross)]),
            &BTreeMap::new(),
            Mono::from_micros(7_205_000_000),
            exit_ms + 5_000,
        )
        .unwrap();
    assert_eq!(ex_f.status.symbols[0].perp_short_qty_ticks, 0);
    assert_eq!(ex_f.status.symbols[0].spot_qty_ticks, 0);
    assert_eq!(
        ex_f.status.cm_usdt_ticks + ex_f.status.um_usdt_ticks,
        ex_f.status.usdt_balance_ticks
    );
    assert_eq!(
        ex_f.status.total_equity_ticks,
        ex_f.status.usdt_balance_ticks
    );

    // Exact 0-tick round-trip equity conservation check!
    let spot_sell_px = (i128::from(exit_cross.spot_bid.ticks())
        * (SCALE - i128::from(costs.taker_slippage.ticks())))
        / SCALE;
    let spot_sell_notl = (i128::from(qty_ticks) * spot_sell_px) / SCALE;
    let exit_perp_fee = ceil_div_i128(
        i128::from(qty_ticks) * i128::from(exit_limit) * i128::from(costs.perp_maker_fee.ticks()),
        SCALE * SCALE,
    );
    let exit_spot_fee = ceil_div_i128(
        i128::from(qty_ticks) * spot_sell_px * i128::from(costs.spot_taker_fee.ticks()),
        SCALE * SCALE,
    );
    let perp_pnl_scaled =
        i128::from(qty_ticks) * (i128::from(entry_limit) - i128::from(exit_limit));
    let perp_pnl = perp_pnl_scaled.div_euclid(SCALE);
    let total_fees = entry_perp_fee + entry_spot_fee + exit_perp_fee + exit_spot_fee;
    let total_funding = expected_pos_funding + expected_neg_funding;
    let expected_final_equity =
        i128::from(initial.0) + (spot_sell_notl - spot_buy_notl) + perp_pnl + total_funding
            - total_fees
            - i128::from(ex_f.status.total_interest_paid_ticks);
    assert_eq!(i128::from(ex_f.status.total_fees_paid_ticks), total_fees);
    assert_eq!(
        i128::from(ex_f.status.total_funding_net_ticks),
        total_funding
    );
    assert_eq!(
        i128::from(ex_f.status.total_equity_ticks),
        expected_final_equity,
        "flat round-trip equity must conserve to 0 raw fixed-point ticks"
    );

    // 6. Verify same-settlement cooldown blocks immediate re-entry before a newer settlement.
    assert!(ex_f.status.symbols[0]
        .entry_block_reasons
        .contains(&EntryBlockReason::SameSettlementCooldown));
}

#[test]
fn paper_wal_mid_position_restart_restores_exact_zero_tick_state() {
    let dir = tempfile::tempdir().unwrap();
    let wal_path = dir.path().join("paper.wal");
    let base_ms = 1_765_000_800_000u64;
    let init_quotes = BTreeMap::from([(sym("SOLUSDT"), quote_at(10_000, 10_002, 10_004))]);
    let init_funding = BTreeMap::from([(sym("SOLUSDT"), funding_series(30_000, base_ms))]);
    let cfg = single_symbol_cfg(
        "SOLUSDT",
        Cash(20_000 * USDT),
        PmCarryStrategyConfig::pm1(10_000, 3, 72),
        PmCostModel::stress(),
    );

    let mut live = PmPaperSession::new(
        cfg.clone(),
        &init_quotes,
        init_funding.clone(),
        Mono::from_micros(0),
        base_ms,
    )
    .unwrap();
    let mut wal = String::new();
    wal.push_str(
        &PmPaperSession::encode_wal_init(
            &init_quotes,
            &init_funding,
            Mono::from_micros(0),
            base_ms,
        )
        .unwrap(),
    );
    wal.push('\n');

    // Seq 1: Quote entry maker.
    let empty_f = BTreeMap::new();
    live.on_poll(
        &init_quotes,
        &empty_f,
        Mono::from_micros(5_000_000),
        base_ms + 5_000,
    )
    .unwrap();
    wal.push_str(
        &PmPaperSession::encode_wal_poll(
            1,
            &init_quotes,
            &empty_f,
            Mono::from_micros(5_000_000),
            base_ms + 5_000,
        )
        .unwrap(),
    );
    wal.push('\n');

    // Seq 2: Cross & fill perp maker + spot hedge.
    let mut crossed = init_quotes.clone();
    crossed.get_mut(&sym("SOLUSDT")).unwrap().perp_bid = px(10_010);
    crossed.get_mut(&sym("SOLUSDT")).unwrap().perp_ask = px(10_012);
    live.on_poll(
        &crossed,
        &empty_f,
        Mono::from_micros(10_000_000),
        base_ms + 10_000,
    )
    .unwrap();
    wal.push_str(
        &PmPaperSession::encode_wal_poll(
            2,
            &crossed,
            &empty_f,
            Mono::from_micros(10_000_000),
            base_ms + 10_000,
        )
        .unwrap(),
    );
    wal.push('\n');

    // Seq 3: Funding settlement + SOL rally (+50%) across UTC hour boundary (triggers UM stress interest).
    let rally = BTreeMap::from([(sym("SOLUSDT"), quote_at(15_000, 15_000, 15_002))]);
    let f_ts = i64::try_from(base_ms + 3_540_000).unwrap() * 1_000;
    let fresh_f = BTreeMap::from([(
        sym("SOLUSDT"),
        vec![FundingStamp {
            funding_time: UtcMicros::from_micros(f_ts),
            available: UtcMicros::from_micros(f_ts + 60_000_000),
            rate: Ratio::from_ticks(25_000),
            interval_hours: 8,
        }],
    )]);
    let live_mid = live
        .on_poll(
            &rally,
            &fresh_f,
            Mono::from_micros(3_600_000_000),
            base_ms + 3_600_000,
        )
        .unwrap();
    wal.push_str(
        &PmPaperSession::encode_wal_poll(
            3,
            &rally,
            &fresh_f,
            Mono::from_micros(3_600_000_000),
            base_ms + 3_600_000,
        )
        .unwrap(),
    );
    wal.push('\n');

    // Seq 4: Watchdog feed error (>15s stall) latches ExternalWatchdog halt.
    let (live_halted, live_after_wd) = live
        .on_feed_error(Mono::from_micros(3_620_000_000), base_ms + 3_620_000)
        .unwrap();
    assert!(live_halted);
    wal.push_str(
        &PmPaperSession::encode_wal_feed_error(
            4,
            Mono::from_micros(3_620_000_000),
            base_ms + 3_620_000,
        )
        .unwrap(),
    );
    wal.push('\n');

    std::fs::write(&wal_path, &wal).unwrap();

    // Crash & restart: recover fresh PmPaperSession from paper.wal.
    let mut recovered = PmPaperSession::recover_from_wal_file(cfg, &wal_path).unwrap();
    let rec_status = recovered.status(base_ms + 3_620_000).unwrap();
    assert_eq!(rec_status, live_after_wd);
    assert!(rec_status.symbols[0].perp_short_qty_ticks > 0);
    assert!(rec_status.total_funding_net_ticks > 0);
    assert!(rec_status.total_fees_paid_ticks > 0);
    assert!(rec_status.total_interest_paid_ticks > 0);
    assert_eq!(rec_status.halt_epoch, 1);
    assert_eq!(recovered.engine().risk_mode(), live.engine().risk_mode());
    assert_eq!(recovered.last_mono(), live.last_mono());
    assert_eq!(recovered.wal_next_seq(), 5);
    assert_eq!(
        live_mid.status.total_interest_paid_ticks,
        rec_status.total_interest_paid_ticks
    );

    // Continue both sessions with a post-restart poll (exit quoted due to Halted risk rail).
    let next_mono = Mono::from_micros(recovered.last_mono().micros() + 5_000_000);
    let next_utc = base_ms + 3_625_000;
    let live_next = live.on_poll(&rally, &empty_f, next_mono, next_utc).unwrap();
    let rec_next = recovered
        .on_poll(&rally, &empty_f, next_mono, next_utc)
        .unwrap();
    assert_eq!(rec_next.status, live_next.status);
    assert_eq!(rec_next.events, live_next.events);
    assert!(rec_next
        .events
        .iter()
        .any(|e| e.starts_with("EXIT_QUOTED SOLUSDT")));
}

#[test]
fn paper_wal_double_replay_and_duplicate_frames_are_strictly_idempotent() {
    let dir = tempfile::tempdir().unwrap();
    let wal_path = dir.path().join("paper.wal");
    let base_ms = 1_765_000_800_000u64;
    let init_quotes = BTreeMap::from([(sym("BTCUSDT"), quote_at(5_000_000, 5_000_002, 5_000_010))]);
    let init_funding = BTreeMap::from([(sym("BTCUSDT"), funding_series(30_000, base_ms))]);
    let cfg = single_symbol_cfg(
        "BTCUSDT",
        Cash(20_000 * USDT),
        PmCarryStrategyConfig::pm1(10_000, 3, 72),
        PmCostModel::headline(),
    );

    let line0 =
        PmPaperSession::encode_wal_init(&init_quotes, &init_funding, Mono::from_micros(0), base_ms)
            .unwrap();
    let line1 = PmPaperSession::encode_wal_poll(
        1,
        &init_quotes,
        &BTreeMap::new(),
        Mono::from_micros(5_000_000),
        base_ms + 5_000,
    )
    .unwrap();
    let mut crossed = init_quotes.clone();
    crossed.get_mut(&sym("BTCUSDT")).unwrap().perp_bid = px(5_000_020);
    crossed.get_mut(&sym("BTCUSDT")).unwrap().perp_ask = px(5_000_030);
    let line2 = PmPaperSession::encode_wal_poll(
        2,
        &crossed,
        &BTreeMap::new(),
        Mono::from_micros(10_000_000),
        base_ms + 10_000,
    )
    .unwrap();

    let wal = format!("{line0}\n{line1}\n{line2}\n");
    std::fs::write(&wal_path, &wal).unwrap();

    let mut session = PmPaperSession::recover_from_wal_file(cfg.clone(), &wal_path).unwrap();
    let snap_once = session.status(base_ms + 10_000).unwrap();
    assert_eq!(snap_once.symbols[0].maker_quotes_filled, 1);

    // Replaying the exact same WAL again must apply 0 records and keep state bit-identical.
    let applied_again = session.replay_wal_file(&wal_path).unwrap();
    assert_eq!(applied_again, 0);
    assert_eq!(session.status(base_ms + 10_000).unwrap(), snap_once);

    // Crash-retry duplicate of the last frame (same seq + identical sha256) converges identically.
    let dup_wal = format!("{line0}\n{line1}\n{line2}\n{line2}\n");
    let recovered_dup = PmPaperSession::recover_from_wal_bytes(cfg, &dup_wal).unwrap();
    assert_eq!(recovered_dup.status(base_ms + 10_000).unwrap(), snap_once);
    assert_eq!(recovered_dup.wal_next_seq(), 3);
}

#[test]
fn paper_wal_corrupt_truncated_or_reordered_frames_fail_closed() {
    let base_ms = 1_765_000_800_000u64;
    let init_quotes = BTreeMap::from([(sym("BTCUSDT"), quote_at(5_000_000, 5_000_002, 5_000_010))]);
    let init_funding = BTreeMap::from([(sym("BTCUSDT"), funding_series(30_000, base_ms))]);
    let cfg = single_symbol_cfg(
        "BTCUSDT",
        Cash(20_000 * USDT),
        PmCarryStrategyConfig::pm1(10_000, 3, 72),
        PmCostModel::headline(),
    );

    let line0 =
        PmPaperSession::encode_wal_init(&init_quotes, &init_funding, Mono::from_micros(0), base_ms)
            .unwrap();
    let line1 = PmPaperSession::encode_wal_poll(
        1,
        &init_quotes,
        &BTreeMap::new(),
        Mono::from_micros(5_000_000),
        base_ms + 5_000,
    )
    .unwrap();
    let line2_gap = PmPaperSession::encode_wal_poll(
        2,
        &init_quotes,
        &BTreeMap::new(),
        Mono::from_micros(10_000_000),
        base_ms + 10_000,
    )
    .unwrap();

    // 1. Empty WAL fails closed.
    assert!(PmPaperSession::recover_from_wal_bytes(cfg.clone(), "").is_err());

    // 2. Truncated trailing line (no newline / partial JSON) fails closed.
    assert!(PmPaperSession::recover_from_wal_bytes(
        cfg.clone(),
        &format!("{line0}\n{}", &line1[..line1.len() / 2]),
    )
    .is_err());

    // 3. Bit-flipped checksum / tampered price fails closed.
    let tampered_line1 = line1.replacen("5000010000000", "5000099000000", 1);
    assert_ne!(tampered_line1, line1);
    assert!(PmPaperSession::recover_from_wal_bytes(
        cfg.clone(),
        &format!("{line0}\n{tampered_line1}\n"),
    )
    .is_err());

    // 4. Sequence gap (0 -> 2) fails closed.
    assert!(PmPaperSession::recover_from_wal_bytes(
        cfg.clone(),
        &format!("{line0}\n{line2_gap}\n"),
    )
    .is_err());

    // 5. Conflicting duplicate seq (two different seq=1 payloads) fails closed.
    let line1_alt = PmPaperSession::encode_wal_poll(
        1,
        &init_quotes,
        &BTreeMap::new(),
        Mono::from_micros(6_000_000),
        base_ms + 6_000,
    )
    .unwrap();
    assert!(PmPaperSession::recover_from_wal_bytes(
        cfg.clone(),
        &format!("{line0}\n{line1}\n{line1_alt}\n"),
    )
    .is_err());

    // 6. Replaying a tampered prefix onto an already-recovered session fails closed atomically.
    let good_wal = format!("{line0}\n{line1}\n");
    let mut recovered = PmPaperSession::recover_from_wal_bytes(cfg, &good_wal).unwrap();
    let before = recovered.status(base_ms + 5_000).unwrap();
    let bad_replay = format!("{line0}\n{line1_alt}\n");
    assert!(recovered.replay_wal_bytes(&bad_replay).is_err());
    assert_eq!(recovered.status(base_ms + 5_000).unwrap(), before);
}

#[test]
fn ts_pm2_r2_whitelist_excludes_crypto_proxies_and_maps_busdt_spot_legs() {
    let wl = parangsae_backtest::pm_carry::default_ts_pm2_r2_whitelist().unwrap();
    let expected = [
        ("NVDAUSDT", "NVDABUSDT", 6_000),
        ("GOOGLUSDT", "GOOGLBUSDT", 6_000),
        ("MUUSDT", "MUBUSDT", 4_000),
        ("INTCUSDT", "INTCBUSDT", 4_000),
        ("TSLAUSDT", "TSLABUSDT", 4_000),
        ("SPCXUSDT", "SPCXBUSDT", 4_000),
        ("SNDKUSDT", "SNDKBUSDT", 4_000),
    ];
    assert_eq!(wl.symbols().count(), expected.len());
    for (perp, spot, col_bps) in expected {
        let rule = wl
            .rule(&sym(perp))
            .expect("expected pair in TS-PM2-r2 whitelist");
        assert_eq!(rule.spot_symbol().as_str(), spot);
        assert_eq!(rule.perp_symbol().as_str(), perp);
        assert_eq!(rule.collateral_ratio_bps, col_bps);
        assert!(matches!(
            rule.asset_class(),
            parangsae_core::pm_universe::CarryAssetClass::TokenizedEquity {
                dividend_withholding_bps: 3_000,
                ..
            }
        ));
    }
    for excluded in ["MSTRUSDT", "CRCLUSDT", "COINUSDT", "SOXLUSDT"] {
        assert!(
            wl.rule(&sym(excluded)).is_none(),
            "{excluded} must be excluded from TS-PM2-r2 non-crypto whitelist"
        );
    }
}

#[test]
fn ts_pm2_r2_paper_session_handles_zero_funding_plateau_special_dividend_and_f72_rank() {
    let base_ms = 1_765_000_800_000u64;
    let nvda = sym("NVDAUSDT");
    let googl = sym("GOOGLUSDT");
    let quotes = BTreeMap::from([
        (nvda.clone(), quote_at(20_000, 20_002, 20_004)),
        (googl.clone(), quote_at(15_000, 15_002, 15_004)),
    ]);
    let initial_funding = BTreeMap::from([
        (nvda.clone(), funding_series(15_000, base_ms)),
        (googl.clone(), funding_series(40_000, base_ms)),
    ]);

    let cfg = PmPaperConfig {
        symbols: vec![nvda.clone(), googl.clone()],
        initial_usdt: Cash(20_000 * USDT),
        strategy: PmCarryStrategyConfig::ts_pm2(5_000, 3, 72).with_max_symbol_weight_bps(1_670),
        costs: PmCostModel::headline(),
        heartbeat_timeout_us: DEFAULT_HEARTBEAT_TIMEOUT_US,
        provenance: StrategyProvenance::UnverifiedManual,
    };
    let mut session =
        PmPaperSession::new(cfg, &quotes, initial_funding, Mono::from_micros(0), base_ms).unwrap();

    // Tick 1: Both qualify; GOOGL has higher F72 than NVDA and must be quoted first.
    let out1 = session
        .on_poll(
            &quotes,
            &BTreeMap::new(),
            Mono::from_micros(5_000_000),
            base_ms + 5_000,
        )
        .unwrap();
    let quoted_order: Vec<&str> = out1
        .events
        .iter()
        .filter_map(|e| e.strip_prefix("ENTRY_QUOTED "))
        .filter_map(|rest| rest.split_whitespace().next())
        .collect();
    assert_eq!(quoted_order, vec!["GOOGLUSDT", "NVDAUSDT"]);

    // Tick 2: Both fill and hedge.
    let mut crossed = quotes.clone();
    crossed.get_mut(&nvda).unwrap().perp_bid = px(20_010);
    crossed.get_mut(&nvda).unwrap().perp_ask = px(20_012);
    crossed.get_mut(&googl).unwrap().perp_bid = px(15_010);
    crossed.get_mut(&googl).unwrap().perp_ask = px(15_012);
    let out2 = session
        .on_poll(
            &crossed,
            &BTreeMap::new(),
            Mono::from_micros(10_000_000),
            base_ms + 10_000,
        )
        .unwrap();
    assert!(out2
        .events
        .iter()
        .any(|e| e.starts_with("MAKER_FILLED_AND_HEDGED NVDAUSDT")));

    // Tick 3: 3 consecutive 0.00% funding settlements after 72h hold must NOT trigger exit under StrictlyNegative.
    let hold_ms = base_ms + 80 * 3_600_000;
    let zero_rows = vec![
        FundingStamp {
            funding_time: UtcMicros::from_micros(
                i64::try_from(hold_ms - 16 * 3_600_000).unwrap() * 1_000,
            ),
            available: UtcMicros::from_micros(
                i64::try_from(hold_ms - 16 * 3_600_000 + 60_000).unwrap() * 1_000,
            ),
            rate: Ratio::from_ticks(0),
            interval_hours: 8,
        },
        FundingStamp {
            funding_time: UtcMicros::from_micros(
                i64::try_from(hold_ms - 8 * 3_600_000).unwrap() * 1_000,
            ),
            available: UtcMicros::from_micros(
                i64::try_from(hold_ms - 8 * 3_600_000 + 60_000).unwrap() * 1_000,
            ),
            rate: Ratio::from_ticks(0),
            interval_hours: 8,
        },
        FundingStamp {
            funding_time: UtcMicros::from_micros(i64::try_from(hold_ms - 120_000).unwrap() * 1_000),
            available: UtcMicros::from_micros(i64::try_from(hold_ms - 60_000).unwrap() * 1_000),
            rate: Ratio::from_ticks(0),
            interval_hours: 8,
        },
    ];
    let out3 = session
        .on_poll(
            &crossed,
            &BTreeMap::from([(nvda.clone(), zero_rows)]),
            Mono::from_micros(80 * 3_600_000_000),
            hold_ms,
        )
        .unwrap();
    assert!(
        !out3
            .events
            .iter()
            .any(|e| e.starts_with("EXIT_QUOTED NVDAUSDT")),
        "StrictlyNegative must not exit on 0.00% funding plateau"
    );

    // Tick 4: Live REST SpecialDividend row (hour + 1s, negative rate) is parsed as interval_hours=1
    // and settled via on_special_dividend with 30% withholding tax (net equity drops by 30% of gross div, not 100%).
    let div_hour_ms = hold_ms + 3_600_000;
    let div_ts_ms = div_hour_ms + 1_000;
    let rest_json = format!(
        r#"[{{"symbol":"NVDAUSDT","fundingTime":{div_ts_ms},"fundingRate":"-0.01000000"}}]"#
    );
    let parsed = parse_funding_history(&rest_json, &nvda).unwrap();
    assert_eq!(parsed.len(), 1);
    assert_eq!(parsed[0].interval_hours, 1);

    let eq_before = session
        .engine()
        .ledger()
        .total_equity(session.engine().marks())
        .unwrap();
    let out4 = session
        .on_poll(
            &crossed,
            &BTreeMap::from([(nvda.clone(), parsed)]),
            Mono::from_micros(81 * 3_600_000_000 + 120_000_000),
            div_hour_ms + 120_000,
        )
        .unwrap();
    assert!(out4
        .events
        .iter()
        .any(|e| e.starts_with("SPECIAL_DIVIDEND_SETTLED NVDAUSDT")));
    let eq_after = session
        .engine()
        .ledger()
        .total_equity(session.engine().marks())
        .unwrap();
    let loss = eq_before.0 - eq_after.0;
    // With ~2,833 USDT notional and -1% special dividend, gross div ~28.33 USDT, 30% withholding tax ~8.50 USDT.
    assert!(
        loss > 5 * USDT && loss < 15 * USDT,
        "expected ~30% withholding tax loss (~8.5 USDT), got {} ticks",
        loss
    );
}

#[test]
fn funding_history_rounds_jittered_intervals_and_detects_jittered_special_dividends() {
    let nvda = sym("NVDAUSDT");
    // Exact live Binance jitter pattern observed in paper-live-tspm2/paper.wal:
    // 00:00:00.002 -> 08:00:00.001 (delta = 28_799_999 ms = 7h59m59.999s) -> must round to 8h
    // 08:00:00.001 -> 15:59:59.999 (delta = 28_799_998 ms = 7h59m59.998s) -> must round to 8h
    // 15:59:59.999 -> 20:00:00.000 (delta = 14_400_001 ms) -> 4h
    // 20:00:00.000 -> 23:59:59.999 (delta = 14_399_999 ms) -> 4h
    // 23:59:59.999 -> next hour + 0.002s (delta = 3_600_003 ms) -> 1h
    // next hour + 0.002s -> +1h - 0.001s (delta = 3_599_997 ms) -> 1h
    let h0 = 1_797_408_000_000i64; // exact UTC hour in ms
    let hour_ms = 3_600_000i64;
    let regular_json = format!(
        r#"[
            {{"symbol":"NVDAUSDT","fundingTime":{},"fundingRate":"0.00010000"}},
            {{"symbol":"NVDAUSDT","fundingTime":{},"fundingRate":"0.00010000"}},
            {{"symbol":"NVDAUSDT","fundingTime":{},"fundingRate":"0.00010000"}},
            {{"symbol":"NVDAUSDT","fundingTime":{},"fundingRate":"0.00010000"}},
            {{"symbol":"NVDAUSDT","fundingTime":{},"fundingRate":"0.00010000"}},
            {{"symbol":"NVDAUSDT","fundingTime":{},"fundingRate":"-0.00020000"}},
            {{"symbol":"NVDAUSDT","fundingTime":{},"fundingRate":"-0.00020000"}}
        ]"#,
        h0 + 2,
        h0 + 8 * hour_ms + 1,
        h0 + 16 * hour_ms - 1,
        h0 + 20 * hour_ms,
        h0 + 24 * hour_ms - 1,
        h0 + 25 * hour_ms + 2,
        h0 + 26 * hour_ms - 1,
    );
    let parsed_regular = parse_funding_history(&regular_json, &nvda).unwrap();
    let intervals: Vec<i64> = parsed_regular.iter().map(|s| s.interval_hours).collect();
    assert_eq!(intervals, vec![8, 8, 8, 4, 4, 1, 1]);

    // Jittered SpecialDividend timestamps (+999ms, +1001ms, +1002ms past the hour) with negative rate
    // must parse as interval_hours=1, and a following regular 8h funding row must still round to 8h.
    let div_json = format!(
        r#"[
            {{"symbol":"NVDAUSDT","fundingTime":{},"fundingRate":"-0.01000000"}},
            {{"symbol":"NVDAUSDT","fundingTime":{},"fundingRate":"-0.01000000"}},
            {{"symbol":"NVDAUSDT","fundingTime":{},"fundingRate":"-0.01000000"}},
            {{"symbol":"NVDAUSDT","fundingTime":{},"fundingRate":"0.00010000"}}
        ]"#,
        h0 + 30 * hour_ms + 999,
        h0 + 38 * hour_ms + 1_001,
        h0 + 46 * hour_ms + 1_002,
        h0 + 54 * hour_ms,
    );
    let parsed_divs = parse_funding_history(&div_json, &nvda).unwrap();
    assert_eq!(
        parsed_divs
            .iter()
            .map(|s| s.interval_hours)
            .collect::<Vec<_>>(),
        vec![1, 1, 1, 8]
    );

    // End-to-end paper session check: +999ms, +1001ms, +1002ms trigger SPECIAL_DIVIDEND_SETTLED (30% tax),
    // while regular +2ms negative 1h funding triggers FUNDING_SETTLED (100% regular funding, NOT special dividend).
    let base_ms = 1_765_000_800_000u64;
    let quotes = BTreeMap::from([(nvda.clone(), quote_at(20_000, 20_002, 20_004))]);
    let initial_funding = BTreeMap::from([(nvda.clone(), funding_series(40_000, base_ms))]);
    let cfg = PmPaperConfig {
        symbols: vec![nvda.clone()],
        initial_usdt: Cash(20_000 * USDT),
        strategy: PmCarryStrategyConfig::ts_pm2(5_000, 3, 72).with_max_symbol_weight_bps(2_500),
        costs: PmCostModel::headline(),
        heartbeat_timeout_us: DEFAULT_HEARTBEAT_TIMEOUT_US,
        provenance: StrategyProvenance::UnverifiedManual,
    };
    let mut session =
        PmPaperSession::new(cfg, &quotes, initial_funding, Mono::from_micros(0), base_ms).unwrap();

    // Tick 1: quote entry.
    session
        .on_poll(
            &quotes,
            &BTreeMap::new(),
            Mono::from_micros(5_000_000),
            base_ms + 5_000,
        )
        .unwrap();
    // Tick 2: cross & fill.
    let mut crossed = quotes.clone();
    crossed.get_mut(&nvda).unwrap().perp_bid = px(20_010);
    crossed.get_mut(&nvda).unwrap().perp_ask = px(20_012);
    let fill_out = session
        .on_poll(
            &crossed,
            &BTreeMap::new(),
            Mono::from_micros(10_000_000),
            base_ms + 10_000,
        )
        .unwrap();
    let held_qty = fill_out.status.symbols[0].perp_short_qty_ticks;
    assert!(held_qty > 0);
    let mark_px = crossed[&nvda].mark_price.ticks();
    let gross_div_1pct = ceil_div_i128(
        i128::from(held_qty) * i128::from(mark_px) * 1_000_000i128,
        SCALE * SCALE,
    );
    let expected_tax_30pct = ceil_div_i128(gross_div_1pct * 3_000, 10_000);

    // Next exact UTC hour boundary after base_ms.
    let first_hour_ms = ((base_ms / 3_600_000) + 2) * 3_600_000;
    let mut mono_us = 20_000_000u64;

    // 1. Test +999ms, +1001ms, +1002ms jitter SpecialDividend rows via real wire parser.
    for (idx, offset_ms) in [999u64, 1_001u64, 1_002u64].into_iter().enumerate() {
        let div_hour_ms = first_hour_ms + (idx as u64) * 3_600_000;
        let div_ts_ms = div_hour_ms + offset_ms;
        let json = format!(
            r#"[{{"symbol":"NVDAUSDT","fundingTime":{div_ts_ms},"fundingRate":"-0.01000000"}}]"#
        );
        let parsed = parse_funding_history(&json, &nvda).unwrap();
        assert_eq!(parsed[0].interval_hours, 1);

        let eq_before = session
            .engine()
            .ledger()
            .total_equity(session.engine().marks())
            .unwrap();
        let interest_before = session.engine().ledger().state().interest_paid.0;
        mono_us += 5_000_000;
        let out = session
            .on_poll(
                &crossed,
                &BTreeMap::from([(nvda.clone(), parsed)]),
                Mono::from_micros(mono_us),
                div_hour_ms + 120_000,
            )
            .unwrap();
        assert!(
            out.events
                .iter()
                .any(|e| e.starts_with("SPECIAL_DIVIDEND_SETTLED NVDAUSDT")),
            "offset +{offset_ms}ms must trigger SPECIAL_DIVIDEND_SETTLED, got {:?}",
            out.events
        );
        let eq_after = session
            .engine()
            .ledger()
            .total_equity(session.engine().marks())
            .unwrap();
        let interest_delta = session.engine().ledger().state().interest_paid.0 - interest_before;
        let div_loss = i128::from(eq_before.0 - eq_after.0 - interest_delta);
        assert_eq!(
            div_loss, expected_tax_30pct,
            "offset +{offset_ms}ms must charge exact 30% withholding tax (not 100%)"
        );
    }

    // 2. Regular +2ms negative 1h funding (00:00:00.002) must NOT be misclassified as SpecialDividend.
    let reg_hour_ms = first_hour_ms + 4 * 3_600_000;
    let reg_json = format!(
        r#"[
            {{"symbol":"NVDAUSDT","fundingTime":{},"fundingRate":"0.00010000"}},
            {{"symbol":"NVDAUSDT","fundingTime":{},"fundingRate":"-0.00500000"}}
        ]"#,
        reg_hour_ms - 3_600_000 + 1,
        reg_hour_ms + 2,
    );
    let parsed_reg = parse_funding_history(&reg_json, &nvda).unwrap();
    assert_eq!(parsed_reg.len(), 2);
    assert_eq!(parsed_reg[1].interval_hours, 1);

    let eq_before_reg = session
        .engine()
        .ledger()
        .total_equity(session.engine().marks())
        .unwrap();
    let interest_before_reg = session.engine().ledger().state().interest_paid.0;
    mono_us += 5_000_000;
    let out_reg = session
        .on_poll(
            &crossed,
            &BTreeMap::from([(nvda.clone(), vec![parsed_reg[1]])]),
            Mono::from_micros(mono_us),
            reg_hour_ms + 120_000,
        )
        .unwrap();
    assert!(
        out_reg
            .events
            .iter()
            .any(|e| e.starts_with("FUNDING_SETTLED NVDAUSDT")),
        "regular +2ms funding must emit FUNDING_SETTLED, got {:?}",
        out_reg.events
    );
    assert!(
        !out_reg
            .events
            .iter()
            .any(|e| e.starts_with("SPECIAL_DIVIDEND_SETTLED")),
        "regular +2ms funding must NOT emit SPECIAL_DIVIDEND_SETTLED"
    );
    let eq_after_reg = session
        .engine()
        .ledger()
        .total_equity(session.engine().marks())
        .unwrap();
    let interest_delta_reg =
        session.engine().ledger().state().interest_paid.0 - interest_before_reg;
    let reg_loss = i128::from(eq_before_reg.0 - eq_after_reg.0 - interest_delta_reg);
    let expected_full_reg = ceil_div_i128(
        i128::from(held_qty) * i128::from(mark_px) * 500_000i128,
        SCALE * SCALE,
    );
    assert_eq!(
        reg_loss, expected_full_reg,
        "regular +2ms funding must charge full 100% rate"
    );
}

#[test]
fn async_wal_sink_bounded_rotation_preserves_line_order_bounds_files_and_flushes_on_shutdown_and_drop(
) {
    use parangsae_backtest::tradfi200::{AsyncWalConfig, AsyncWalError, AsyncWalSink};

    let dir = tempfile::tempdir().unwrap();
    let telemetry_path = dir.path().join("telemetry.jsonl");
    let backup = |idx: usize| {
        let mut os = telemetry_path.as_os_str().to_os_string();
        os.push(format!(".{idx}"));
        std::path::PathBuf::from(os)
    };

    // Boundary validation: max_bytes == 0 must be refused at open().
    assert!(matches!(
        AsyncWalSink::open(
            &telemetry_path,
            AsyncWalConfig::paper_default().with_rotation(0, 3)
        ),
        Err(AsyncWalError::InvalidConfig(_))
    ));

    // Each line is 20 bytes ("{\"tick\":0000000000}\n"). With max_bytes = 60, each file holds 3 lines.
    // Keep 3 rotated files (.1, .2, .3) + active file = at most 4 files / 12 lines retained.
    let cfg = AsyncWalConfig::paper_default().with_rotation(60, 3);
    let sink = AsyncWalSink::open(&telemetry_path, cfg).unwrap();
    for tick in 0..20u64 {
        sink.write_line(&format!("{{\"tick\":{tick:010}}}"))
            .unwrap();
    }
    let stats = sink.shutdown().unwrap();
    assert_eq!(stats.enqueued, 20);
    assert_eq!(stats.written, 20);
    assert_eq!(stats.dropped, 0);
    assert_eq!(stats.io_errors, 0);
    assert!(
        stats.rotations >= 6,
        "expected >= 6 rotations, got {}",
        stats.rotations
    );

    // Bounded backups: .1, .2, .3 exist; .4 must never exist.
    assert!(telemetry_path.exists());
    assert!(backup(1).exists());
    assert!(backup(2).exists());
    assert!(backup(3).exists());
    assert!(!backup(4).exists());

    // Verify every file stays within max_bytes and preserves exact chronological line order.
    let mut ordered_lines = Vec::new();
    for path in [backup(3), backup(2), backup(1), telemetry_path.clone()] {
        let meta = std::fs::metadata(&path).unwrap();
        assert!(
            meta.len() <= 60,
            "{} exceeded max_bytes=60: {} bytes",
            path.display(),
            meta.len()
        );
        let content = std::fs::read_to_string(&path).unwrap();
        ordered_lines.extend(content.lines().map(str::to_owned));
    }
    let expected_tail: Vec<String> = (9..20u64)
        .map(|tick| format!("{{\"tick\":{tick:010}}}"))
        .collect();
    assert_eq!(ordered_lines, expected_tail);

    // Implicit Drop path also rotates, drains, and flushes cleanly without losing queued records.
    let drop_path = dir.path().join("drop_telemetry.jsonl");
    let drop_backup = |idx: usize| {
        let mut os = drop_path.as_os_str().to_os_string();
        os.push(format!(".{idx}"));
        std::path::PathBuf::from(os)
    };
    {
        let drop_sink = AsyncWalSink::open(
            &drop_path,
            AsyncWalConfig::new(64, 128, false).with_rotation(40, 2),
        )
        .unwrap();
        for tick in 0..7u64 {
            drop_sink
                .write_line(&format!("{{\"tick\":{tick:010}}}"))
                .unwrap();
        }
    }
    assert!(drop_path.exists());
    assert!(drop_backup(1).exists());
    assert!(drop_backup(2).exists());
    assert!(!drop_backup(3).exists());

    let mut drop_lines = Vec::new();
    for path in [drop_backup(2), drop_backup(1), drop_path] {
        let content = std::fs::read_to_string(&path).unwrap();
        drop_lines.extend(content.lines().map(str::to_owned));
    }
    let expected_drop: Vec<String> = (2..7u64)
        .map(|tick| format!("{{\"tick\":{tick:010}}}"))
        .collect();
    assert_eq!(drop_lines, expected_drop);
}

#[test]
fn drain_trace_jsonl_bounds_memory_and_emits_monotonic_incremental_jsonl() {
    use parangsae_execution::pm_carry::PmTraceEvent;

    let quotes = core_quotes();
    let initial_funding = BTreeMap::from([
        (sym("BTCUSDT"), funding_series(30_000, BASE_UTC_MS)),
        (sym("ETHUSDT"), funding_series(30_000, BASE_UTC_MS)),
        (sym("SOLUSDT"), funding_series(30_000, BASE_UTC_MS)),
    ]);
    let cfg = paper_cfg(PmCarryStrategyConfig::pm1(10_000, 3, 72));
    let mut drained = PmPaperSession::new(
        cfg.clone(),
        &quotes,
        initial_funding.clone(),
        Mono::from_micros(0),
        BASE_UTC_MS,
    )
    .unwrap();
    let mut reference = PmPaperSession::new(
        cfg,
        &quotes,
        initial_funding,
        Mono::from_micros(0),
        BASE_UTC_MS,
    )
    .unwrap();

    let empty = BTreeMap::new();
    let mut all_drained_lines: Vec<String> = Vec::new();

    drained
        .on_poll(
            &quotes,
            &empty,
            Mono::from_micros(5_000_000),
            BASE_UTC_MS + 5_000,
        )
        .unwrap();
    reference
        .on_poll(
            &quotes,
            &empty,
            Mono::from_micros(5_000_000),
            BASE_UTC_MS + 5_000,
        )
        .unwrap();
    assert!(!drained.engine().trace().is_empty());
    let batch1 = drained.drain_trace_jsonl().unwrap();
    assert!(!batch1.is_empty());
    assert!(
        drained.engine().trace().is_empty(),
        "drain_trace_jsonl must empty in-memory engine trace"
    );
    assert!(
        drained.drain_trace_jsonl().unwrap().is_empty(),
        "second immediate drain must emit zero duplicate lines"
    );
    all_drained_lines.extend(batch1);

    let mut crossed = quotes.clone();
    for q in crossed.values_mut() {
        let bumped = Price::from_ticks(q.perp_ask.ticks() + 1_000_000).unwrap();
        q.perp_bid = bumped;
        q.perp_ask = Price::from_ticks(bumped.ticks() + 1_000_000).unwrap();
    }
    drained
        .on_poll(
            &crossed,
            &empty,
            Mono::from_micros(10_000_000),
            BASE_UTC_MS + 10_000,
        )
        .unwrap();
    reference
        .on_poll(
            &crossed,
            &empty,
            Mono::from_micros(10_000_000),
            BASE_UTC_MS + 10_000,
        )
        .unwrap();
    let batch2 = drained.drain_trace_jsonl().unwrap();
    assert!(!batch2.is_empty());
    assert!(drained.engine().trace().is_empty());
    all_drained_lines.extend(batch2);

    let mut peak_buffered = 0usize;
    for tick in 3..=62u64 {
        let mono = Mono::from_micros(tick * 5_000_000);
        let utc = BASE_UTC_MS + tick * 5_000;
        drained.on_poll(&crossed, &empty, mono, utc).unwrap();
        reference.on_poll(&crossed, &empty, mono, utc).unwrap();
        peak_buffered = peak_buffered.max(drained.engine().trace().len());
        if tick.is_multiple_of(12) {
            all_drained_lines.extend(drained.drain_trace_jsonl().unwrap());
            assert!(drained.engine().trace().is_empty());
        }
    }
    all_drained_lines.extend(drained.drain_trace_jsonl().unwrap());
    assert!(drained.engine().trace().is_empty());
    assert!(
        peak_buffered <= 12 * 3,
        "trace buffer exceeded 12-tick bound: {peak_buffered}"
    );
    assert!(
        reference.engine().trace().len() > peak_buffered * 4,
        "reference undrained trace should have accumulated full history"
    );

    let ref_jsonl = reference.export_trace_jsonl().unwrap();
    let expected_lines: Vec<String> = ref_jsonl.lines().map(str::to_owned).collect();
    assert_eq!(all_drained_lines, expected_lines);
    for (idx, line) in all_drained_lines.iter().enumerate() {
        let ev: PmTraceEvent = serde_json::from_str(line).unwrap();
        assert_eq!(ev.step, u64::try_from(idx).unwrap());
    }
}

#[test]
fn should_persist_paper_wal_poll_filters_idle_polls_and_recovers_identically() {
    let neg_basis_quotes = BTreeMap::from([
        (sym("BTCUSDT"), quote_at(4_420_000, 4_417_348, 4_417_358)),
        (sym("ETHUSDT"), quote_at(137_529, 137_447, 137_450)),
        (sym("SOLUSDT"), quote_at(5_539, 5_535, 5_536)),
    ]);
    let high_funding = BTreeMap::from([
        (sym("BTCUSDT"), funding_series(30_000, BASE_UTC_MS)),
        (sym("ETHUSDT"), funding_series(30_000, BASE_UTC_MS)),
        (sym("SOLUSDT"), funding_series(30_000, BASE_UTC_MS)),
    ]);
    let cfg = paper_cfg(PmCarryStrategyConfig::pm1(10_000, 3, 72));
    let mut session = PmPaperSession::new(
        cfg.clone(),
        &neg_basis_quotes,
        high_funding.clone(),
        Mono::from_micros(0),
        BASE_UTC_MS,
    )
    .unwrap();
    let empty_f = BTreeMap::new();
    let idle = session
        .on_poll(
            &neg_basis_quotes,
            &empty_f,
            Mono::from_micros(5_000_000),
            BASE_UTC_MS + 5_000,
        )
        .unwrap();
    assert!(idle.events.is_empty());

    assert!(PmPaperSession::should_persist_paper_wal_poll(
        1, &idle, &empty_f
    ));
    assert!(!PmPaperSession::should_persist_paper_wal_poll(
        2, &idle, &empty_f
    ));
    assert!(!PmPaperSession::should_persist_paper_wal_poll(
        119, &idle, &empty_f
    ));
    assert!(PmPaperSession::should_persist_paper_wal_poll(
        120, &idle, &empty_f
    ));
    assert!(!PmPaperSession::should_persist_paper_wal_poll(
        121, &idle, &empty_f
    ));
    assert!(PmPaperSession::should_persist_paper_wal_poll(
        240, &idle, &empty_f
    ));

    let mut with_event = idle.clone();
    with_event.events.push("ENTRY_QUOTED BTCUSDT".to_owned());
    assert!(PmPaperSession::should_persist_paper_wal_poll(
        5,
        &with_event,
        &empty_f
    ));

    let non_empty_funding = BTreeMap::from([(
        sym("BTCUSDT"),
        vec![FundingStamp {
            funding_time: UtcMicros::from_micros(
                i64::try_from(BASE_UTC_MS + 10_000).unwrap() * 1_000,
            ),
            available: UtcMicros::from_micros(i64::try_from(BASE_UTC_MS + 70_000).unwrap() * 1_000),
            rate: Ratio::from_ticks(25_000),
            interval_hours: 8,
        }],
    )]);
    assert!(PmPaperSession::should_persist_paper_wal_poll(
        5,
        &idle,
        &non_empty_funding
    ));

    let mut non_normal_risk = idle.clone();
    non_normal_risk.status.risk_mode = "DeleverOnly".to_owned();
    assert!(PmPaperSession::should_persist_paper_wal_poll(
        5,
        &non_normal_risk,
        &empty_f
    ));

    let mut active_phase = idle.clone();
    active_phase.status.symbols[0].phase = PhaseTag::PerpMakerWorking;
    assert!(PmPaperSession::should_persist_paper_wal_poll(
        5,
        &active_phase,
        &empty_f
    ));

    let mut spot_held = idle.clone();
    spot_held.status.symbols[1].spot_qty_ticks = 100;
    assert!(PmPaperSession::should_persist_paper_wal_poll(
        5, &spot_held, &empty_f
    ));

    let mut perp_held = idle.clone();
    perp_held.status.symbols[2].perp_short_qty_ticks = 100;
    assert!(PmPaperSession::should_persist_paper_wal_poll(
        5, &perp_held, &empty_f
    ));

    let mut resting = idle.clone();
    resting.status.symbols[0].resting_maker_limit_ticks = Some(4_417_358_000_000);
    assert!(PmPaperSession::should_persist_paper_wal_poll(
        5, &resting, &empty_f
    ));

    let dir = tempfile::tempdir().unwrap();
    let wal_path = dir.path().join("paper.wal");
    let mut live = PmPaperSession::new(
        cfg.clone(),
        &neg_basis_quotes,
        high_funding.clone(),
        Mono::from_micros(0),
        BASE_UTC_MS,
    )
    .unwrap();
    let mut wal = String::new();
    wal.push_str(
        &PmPaperSession::encode_wal_init(
            &neg_basis_quotes,
            &high_funding,
            Mono::from_micros(0),
            BASE_UTC_MS,
        )
        .unwrap(),
    );
    wal.push('\n');
    let mut wal_seq = 1u64;

    for tick in 1..=125u64 {
        let mono = Mono::from_micros(tick * 5_000_000);
        let utc = BASE_UTC_MS + tick * 5_000;
        let out = live
            .on_poll(&neg_basis_quotes, &empty_f, mono, utc)
            .unwrap();
        if PmPaperSession::should_persist_paper_wal_poll(tick, &out, &empty_f) {
            wal.push_str(
                &PmPaperSession::encode_wal_poll(wal_seq, &neg_basis_quotes, &empty_f, mono, utc)
                    .unwrap(),
            );
            wal.push('\n');
            wal_seq += 1;
        }
    }
    assert_eq!(
        wal_seq, 3,
        "125 idle polls must persist only init + tick 1 + tick 120"
    );

    let pos_quotes = core_quotes();
    let mut crossed = pos_quotes.clone();
    for q in crossed.values_mut() {
        let bumped = Price::from_ticks(q.perp_ask.ticks() + 1_000_000).unwrap();
        q.perp_bid = bumped;
        q.perp_ask = Price::from_ticks(bumped.ticks() + 1_000_000).unwrap();
    }
    let funding_ts = i64::try_from(BASE_UTC_MS + 130 * 5_000).unwrap() * 1_000;
    let settled_f = BTreeMap::from([(
        sym("BTCUSDT"),
        vec![FundingStamp {
            funding_time: UtcMicros::from_micros(funding_ts),
            available: UtcMicros::from_micros(funding_ts + 60_000_000),
            rate: Ratio::from_ticks(25_000),
            interval_hours: 8,
        }],
    )]);
    let active_steps = [
        (126u64, &pos_quotes, &empty_f),
        (127, &pos_quotes, &empty_f),
        (128, &crossed, &empty_f),
        (129, &crossed, &empty_f),
        (130, &crossed, &settled_f),
    ];
    for (tick, q, f) in active_steps {
        let mono = Mono::from_micros(tick * 5_000_000);
        let utc = BASE_UTC_MS + tick * 5_000;
        let out = live.on_poll(q, f, mono, utc).unwrap();
        assert!(
            PmPaperSession::should_persist_paper_wal_poll(tick, &out, f),
            "active tick {tick} must always persist to paper.wal"
        );
        wal.push_str(&PmPaperSession::encode_wal_poll(wal_seq, q, f, mono, utc).unwrap());
        wal.push('\n');
        wal_seq += 1;
    }
    std::fs::write(&wal_path, &wal).unwrap();

    let mut recovered = PmPaperSession::recover_from_wal_file(cfg, &wal_path).unwrap();
    let check_utc = BASE_UTC_MS + 130 * 5_000;
    let live_snap = live.status(check_utc).unwrap();
    let rec_snap = recovered.status(check_utc).unwrap();
    assert_eq!(rec_snap.risk_mode, live_snap.risk_mode);
    assert_eq!(rec_snap.halt_epoch, live_snap.halt_epoch);
    assert_eq!(rec_snap.total_equity_ticks, live_snap.total_equity_ticks);
    assert_eq!(
        rec_snap.adjusted_equity_ticks,
        live_snap.adjusted_equity_ticks
    );
    assert_eq!(rec_snap.cm_usdt_ticks, live_snap.cm_usdt_ticks);
    assert_eq!(rec_snap.um_usdt_ticks, live_snap.um_usdt_ticks);
    assert_eq!(rec_snap.usdt_balance_ticks, live_snap.usdt_balance_ticks);
    assert_eq!(rec_snap.uni_mmr_bps, live_snap.uni_mmr_bps);
    assert_eq!(
        rec_snap.total_funding_net_ticks,
        live_snap.total_funding_net_ticks
    );
    assert_eq!(
        rec_snap.total_fees_paid_ticks,
        live_snap.total_fees_paid_ticks
    );
    assert_eq!(
        rec_snap.total_interest_paid_ticks,
        live_snap.total_interest_paid_ticks
    );
    assert_eq!(rec_snap.net_pnl_ticks, live_snap.net_pnl_ticks);
    assert_eq!(rec_snap.net_return_bps, live_snap.net_return_bps);
    assert_eq!(rec_snap.symbols, live_snap.symbols);
    assert!(rec_snap.total_funding_net_ticks > 0);
    assert!(rec_snap.symbols.iter().all(|s| s.perp_short_qty_ticks > 0));

    let next_mono = Mono::from_micros(131 * 5_000_000);
    let next_utc = BASE_UTC_MS + 131 * 5_000;
    let live_next = live
        .on_poll(&crossed, &empty_f, next_mono, next_utc)
        .unwrap();
    let rec_next = recovered
        .on_poll(&crossed, &empty_f, next_mono, next_utc)
        .unwrap();
    assert_eq!(rec_next.events, live_next.events);
    assert_eq!(
        rec_next.status.total_equity_ticks,
        live_next.status.total_equity_ticks
    );
    assert_eq!(rec_next.status.symbols, live_next.status.symbols);
}
