//! Unit and integration tests for `PmPaperSession` and Binance public JSON parsers.

use std::collections::{BTreeMap, BTreeSet};

use parangsae_backtest::pm_carry::{
    parse_book_tickers, parse_funding_history, parse_premium_index, parse_server_time_ms,
    verify_passing_report_json, EntryBlockReason, LiveQuote, PmCarryStrategyConfig, PmCostModel,
    PmPaperConfig, PmPaperSession, StrategyProvenance,
};
use parangsae_backtest::FundingStamp;
use parangsae_core::{Price, Ratio, Symbol, UtcMicros};
use parangsae_execution::papi::{
    decode_shadow_frames, encode_shadow_frame, DEFAULT_HEARTBEAT_TIMEOUT_US,
};
use parangsae_execution::pm_carry::PhaseTag;
use parangsae_execution::Mono;
use parangsae_risk::pm_gate::{PmHaltCause, PmRiskMode};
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
            {"symbol":"BTCUSDT","fundingTime":1797379200000,"fundingRate":"0.00010000"},
            {"symbol":"BTCUSDT","fundingTime":1797408000000,"fundingRate":"0.00007199"}
        ]"#,
        &sym("BTCUSDT"),
    )
    .unwrap();
    assert_eq!(hist.len(), 2);
    assert_eq!(hist[1].interval_hours, 8);
    assert_eq!(hist[1].rate.ticks(), 7_199);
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
        "strategy": {"entry_cost_multiple_bps": 15000, "min_entry_basis_bps": 0, "negative_exit_persistence": 3, "min_hold_hours": 72},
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
        "strategy": {"entry_cost_multiple_bps": 15000, "min_entry_basis_bps": 0, "negative_exit_persistence": 3, "min_hold_hours": 72},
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
