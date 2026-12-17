//! End-to-end Rust-to-TLC trace validation bridge for `TradFi200Engine` and
//! `specs/tla/signals/SignalAggregationTrace.tla`.
//!
//! Drives real `TradFi200Engine` scenarios covering Commit, DuplicateReplay, RuleVeto,
//! SessionClosed, RegimeStandDown, InsufficientFamilies, SignalConflict, HoldDeadband,
//! and CommitHoldAck + CrashReplayAfterCommit, exports raw JSONL traces, and verifies
//! them directly via `specs/tla/signals/signal-trace-check.sh` with TLC.

use std::path::{Path, PathBuf};
use std::process::Command;

use parangsae_backtest::tradfi200::{
    SymbolSpec, TlaTraceEventKind, TradFi200Config, TradFi200Engine,
};
use parangsae_core::{
    AlphaVote, AvailableTs, BarInterval, DecisionTime, EventTs, FundingCadence, MarketRegime,
    Notional, Observation, Price, Qty, ReceivedTs, RegimeMetrics, RegimePermission, RegimeVerdict,
    ResampledBar, RuleOutput, SignalBundle, SignalFamily, SignalId, Symbol, Timestamps,
    TradFiSession, UtcMicros, VetoReason, BPS_SCALE,
};
use parangsae_signals::InstrumentMeta;
use parangsae_strategies::DecisionFlatReason;
use tempfile::NamedTempFile;

const SCALE: i64 = 100_000_000;
const HOUR_US: i64 = 3_600_000_000;

fn xau() -> Symbol {
    Symbol::new("XAUUSDT").expect("XAUUSDT")
}

fn workspace_root() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR"))
        .parent()
        .and_then(Path::parent)
        .expect("workspace root")
        .to_path_buf()
}

fn trace_checker_script() -> PathBuf {
    workspace_root().join("specs/tla/signals/signal-trace-check.sh")
}

struct TlcEnv {
    jar: PathBuf,
    java: PathBuf,
}

fn resolve_tlc_env() -> Option<TlcEnv> {
    let home = std::env::var_os("HOME").map(PathBuf::from);
    let jar_candidates: Vec<PathBuf> = [
        std::env::var_os("TLA2TOOLS_JAR").map(PathBuf::from),
        home.as_ref()
            .map(|h| h.join(".local/share/mise/installs/http-tla2tools/1.7.4/tla2tools.jar")),
        Some(workspace_root().join("specs/tla/tla2tools.jar")),
    ]
    .into_iter()
    .flatten()
    .collect();
    let jar = jar_candidates.into_iter().find(|p| p.is_file())?;

    let mut java_candidates: Vec<PathBuf> = [
        std::env::var_os("JAVA").map(PathBuf::from),
        Some(PathBuf::from("java")),
        home.as_ref()
            .map(|h| h.join(".local/share/mise/installs/java/temurin-latest/bin/java")),
    ]
    .into_iter()
    .flatten()
    .collect();
    if let Some(ref h) = home {
        if let Ok(entries) = std::fs::read_dir(h.join(".local/share/mise/installs/java")) {
            for entry in entries.flatten() {
                java_candidates.push(entry.path().join("bin/java"));
            }
        }
    }
    let java = java_candidates.into_iter().find(|candidate| {
        Command::new(candidate)
            .arg("-version")
            .output()
            .is_ok_and(|out| out.status.success())
    })?;

    Some(TlcEnv { jar, java })
}

struct TraceRunResult {
    exit_code: i32,
    stdout: String,
    stderr: String,
}

fn run_trace_check(env: &TlcEnv, jsonl: &str, symbol: &str) -> TraceRunResult {
    let mut file = NamedTempFile::new().expect("temp trace file");
    std::io::Write::write_all(&mut file, jsonl.as_bytes()).expect("write trace");
    let output = Command::new(trace_checker_script())
        .env("JAVA", &env.java)
        .env("TLA2TOOLS_JAR", &env.jar)
        .arg("--quiet")
        .arg("--symbol")
        .arg(symbol)
        .arg(file.path())
        .output()
        .expect("spawn signal-trace-check.sh");
    TraceRunResult {
        exit_code: output.status.code().unwrap_or(-1),
        stdout: String::from_utf8_lossy(&output.stdout).into_owned(),
        stderr: String::from_utf8_lossy(&output.stderr).into_owned(),
    }
}

fn require_tlc_or_skip(test_name: &str) -> Option<TlcEnv> {
    match resolve_tlc_env() {
        Some(env) => Some(env),
        None => {
            assert!(
                std::env::var_os("CI_REQUIRE_TLC").is_none(),
                "{test_name}: TLC jar or java missing while CI_REQUIRE_TLC is set"
            );
            eprintln!("[skip] {test_name}: tla2tools.jar or java not available");
            None
        }
    }
}

fn make_bundle(
    step_idx: i64,
    session: TradFiSession,
    votes: Vec<AlphaVote>,
    rules: Vec<RuleOutput>,
) -> SignalBundle {
    let base_us: i64 = 1_767_623_400_000_000;
    let decision_us = base_us + step_idx * HOUR_US;
    let close_us = decision_us - 1_000;
    SignalBundle::new(
        DecisionTime::from_micros(UtcMicros::from_micros(decision_us)),
        UtcMicros::from_micros(close_us),
        BarInterval::H1,
        session,
        FundingCadence::Hours4,
        RegimeMetrics::neutral(),
        votes,
        rules,
    )
    .expect("valid bundle")
}

fn allow_verdict(bundle: &SignalBundle) -> RegimeVerdict {
    RegimeVerdict::with_defaults(
        bundle.decision_ts(),
        MarketRegime::TrendingLowVol,
        BPS_SCALE,
    )
    .expect("allow verdict")
}

#[test]
fn real_tradfi200_engine_all_nine_tla_scenarios_accepted_by_tlc() {
    let Some(env) = require_tlc_or_skip("real_tradfi200_engine_all_nine_tla_scenarios") else {
        return;
    };

    let spec = SymbolSpec::new(xau(), InstrumentMeta::metals_perp());
    let cfg = TradFi200Config::tradfi_primary(
        100_000 * SCALE,
        BarInterval::H1,
        TradFi200Config::headline_costs(),
    )
    .unwrap()
    .with_tla_trace(true);
    let mut engine = TradFi200Engine::with_options(vec![spec], cfg, true, 10_000).unwrap();

    // 1. Commit (strong aligned Long across 3 families).
    let b1 = make_bundle(
        1,
        TradFiSession::RthLiquid,
        vec![
            AlphaVote::vote(
                SignalId::new(0),
                SignalFamily::RthTrendMomentum,
                0,
                80_000_000,
            )
            .unwrap(),
            AlphaVote::vote(
                SignalId::new(54),
                SignalFamily::CrossAssetRelative,
                0,
                75_000_000,
            )
            .unwrap(),
            AlphaVote::vote(
                SignalId::new(80),
                SignalFamily::FundingBasisCarry,
                0,
                70_000_000,
            )
            .unwrap(),
        ],
        vec![RuleOutput::pass(SignalId::new(184))],
    );
    let v1 = allow_verdict(&b1);
    let s1 = engine
        .commit_symbol_bundle(&xau(), b1.clone(), v1, TlaTraceEventKind::Commit)
        .unwrap();
    assert!(s1.decision.target_ticks() > 0);
    assert!(!s1.duplicate_suppressed);

    // 2. DuplicateReplay of step 1 while Idle -> idempotent, emit_count == 1.
    let s1_dup = engine
        .commit_symbol_bundle(&xau(), b1, v1, TlaTraceEventKind::DuplicateReplay)
        .unwrap();
    assert!(s1_dup.duplicate_suppressed);
    assert_eq!(s1_dup.decision.target_ticks(), s1.decision.target_ticks());

    // 3. RuleVeto dominates strong directional votes -> ForcedFlat(RuleVeto).
    let b2 = make_bundle(
        2,
        TradFiSession::RthLiquid,
        vec![
            AlphaVote::vote(
                SignalId::new(0),
                SignalFamily::RthTrendMomentum,
                0,
                90_000_000,
            )
            .unwrap(),
            AlphaVote::vote(
                SignalId::new(54),
                SignalFamily::CrossAssetRelative,
                0,
                90_000_000,
            )
            .unwrap(),
        ],
        vec![RuleOutput::veto(SignalId::new(187), VetoReason::GapShock)],
    );
    let v2 = allow_verdict(&b2);
    let s2 = engine
        .commit_symbol_bundle(&xau(), b2, v2, TlaTraceEventKind::Commit)
        .unwrap();
    assert_eq!(s2.decision.target_ticks(), 0);
    assert!(matches!(
        s2.decision.flat_reason(),
        Some(DecisionFlatReason::RuleVeto(VetoReason::GapShock))
    ));

    // 4. SessionClosed forces flat.
    let b3 = make_bundle(
        3,
        TradFiSession::UnderlyingClosed,
        vec![
            AlphaVote::vote(
                SignalId::new(0),
                SignalFamily::RthTrendMomentum,
                0,
                80_000_000,
            )
            .unwrap(),
            AlphaVote::vote(
                SignalId::new(54),
                SignalFamily::CrossAssetRelative,
                0,
                80_000_000,
            )
            .unwrap(),
        ],
        vec![RuleOutput::pass(SignalId::new(184))],
    );
    let v3 = RegimeVerdict::new(
        b3.decision_ts(),
        MarketRegime::SessionClosed,
        RegimePermission::StandDown,
        [0; 7],
        0,
        BPS_SCALE,
    )
    .unwrap();
    let s3 = engine
        .commit_symbol_bundle(&xau(), b3, v3, TlaTraceEventKind::Commit)
        .unwrap();
    assert_eq!(
        s3.decision.flat_reason(),
        Some(DecisionFlatReason::SessionClosed)
    );

    // 5. RegimeStandDown (non-closed regime with StandDown permission) forces flat.
    let b4 = make_bundle(
        4,
        TradFiSession::RthLiquid,
        vec![
            AlphaVote::vote(
                SignalId::new(0),
                SignalFamily::RthTrendMomentum,
                0,
                80_000_000,
            )
            .unwrap(),
            AlphaVote::vote(
                SignalId::new(54),
                SignalFamily::CrossAssetRelative,
                0,
                80_000_000,
            )
            .unwrap(),
        ],
        vec![RuleOutput::pass(SignalId::new(184))],
    );
    let v4 = RegimeVerdict::new(
        b4.decision_ts(),
        MarketRegime::StressCrisis,
        RegimePermission::StandDown,
        [0; 7],
        0,
        BPS_SCALE,
    )
    .unwrap();
    let s4 = engine
        .commit_symbol_bundle(&xau(), b4, v4, TlaTraceEventKind::Commit)
        .unwrap();
    assert_eq!(
        s4.decision.flat_reason(),
        Some(DecisionFlatReason::RegimeStandDown)
    );

    // 6. InsufficientFamilies (only 1 active family < MinActiveFamilies=2).
    let b5 = make_bundle(
        5,
        TradFiSession::RthLiquid,
        vec![AlphaVote::vote(
            SignalId::new(0),
            SignalFamily::RthTrendMomentum,
            0,
            90_000_000,
        )
        .unwrap()],
        vec![RuleOutput::pass(SignalId::new(184))],
    );
    let v5 = allow_verdict(&b5);
    let s5 = engine
        .commit_symbol_bundle(&xau(), b5, v5, TlaTraceEventKind::Commit)
        .unwrap();
    assert_eq!(
        s5.decision.flat_reason(),
        Some(DecisionFlatReason::InsufficientFamilies)
    );

    // 7. SignalConflict (opposing families with agreement_bps < 3000).
    let b6 = make_bundle(
        6,
        TradFiSession::RthLiquid,
        vec![
            AlphaVote::vote(
                SignalId::new(0),
                SignalFamily::RthTrendMomentum,
                0,
                80_000_000,
            )
            .unwrap(),
            AlphaVote::vote(
                SignalId::new(54),
                SignalFamily::CrossAssetRelative,
                0,
                -75_000_000,
            )
            .unwrap(),
        ],
        vec![RuleOutput::pass(SignalId::new(184))],
    );
    let v6 = allow_verdict(&b6);
    let s6 = engine
        .commit_symbol_bundle(&xau(), b6, v6, TlaTraceEventKind::Commit)
        .unwrap();
    assert!(matches!(
        s6.decision.flat_reason(),
        Some(DecisionFlatReason::SignalConflict { .. })
    ));

    // 8. HoldDeadband (aligned but small candidate < 0.20 entry deadband from flat).
    let b7 = make_bundle(
        7,
        TradFiSession::RthLiquid,
        vec![
            AlphaVote::vote(
                SignalId::new(0),
                SignalFamily::RthTrendMomentum,
                0,
                10_000_000,
            )
            .unwrap(),
            AlphaVote::vote(
                SignalId::new(54),
                SignalFamily::CrossAssetRelative,
                0,
                10_000_000,
            )
            .unwrap(),
        ],
        vec![RuleOutput::pass(SignalId::new(184))],
    );
    let v7 = allow_verdict(&b7);
    let s7 = engine
        .commit_symbol_bundle(&xau(), b7, v7, TlaTraceEventKind::Commit)
        .unwrap();
    assert_eq!(
        s7.decision.flat_reason(),
        Some(DecisionFlatReason::HoldDeadband)
    );

    // 9. CommitHoldAck + CrashReplayAfterCommit (crash after durable commit before ack).
    let b8 = make_bundle(
        8,
        TradFiSession::RthLiquid,
        vec![
            AlphaVote::vote(
                SignalId::new(0),
                SignalFamily::RthTrendMomentum,
                0,
                -85_000_000,
            )
            .unwrap(),
            AlphaVote::vote(
                SignalId::new(54),
                SignalFamily::CrossAssetRelative,
                0,
                -80_000_000,
            )
            .unwrap(),
        ],
        vec![RuleOutput::pass(SignalId::new(184))],
    );
    let v8 = allow_verdict(&b8);
    let s8 = engine
        .commit_symbol_bundle(&xau(), b8.clone(), v8, TlaTraceEventKind::CommitHoldAck)
        .unwrap();
    assert!(s8.decision.target_ticks() < 0);
    let s8_crash = engine
        .commit_symbol_bundle(&xau(), b8, v8, TlaTraceEventKind::CrashReplayAfterCommit)
        .unwrap();
    assert!(s8_crash.duplicate_suppressed);
    assert_eq!(s8_crash.decision.target_ticks(), s8.decision.target_ticks());

    let jsonl = engine.export_trace_jsonl().unwrap();
    let res = run_trace_check(&env, &jsonl, "XAUUSDT");
    println!(
        "[tradfi200_9_scenarios] exit={} {}",
        res.exit_code,
        res.stdout.trim()
    );
    assert_eq!(
        res.exit_code, 0,
        "expected TRACE ACCEPTED, got exit {}\nstdout:\n{}\nstderr:\n{}\ntrace:\n{}",
        res.exit_code, res.stdout, res.stderr, jsonl
    );
    assert!(res.stdout.contains("TRACE ACCEPTED"));

    // Negative able-to-fail check: corrupt the RuleVeto line to emit a non-zero Long target.
    let corrupted = jsonl.replacen(
        "\"rule_veto\":true,\"regime_permission\":\"Allow\",\"target_ticks\":0",
        "\"rule_veto\":true,\"regime_permission\":\"Allow\",\"target_ticks\":50000000",
        1,
    );
    assert_ne!(
        corrupted, jsonl,
        "corrupted trace must differ from valid trace"
    );
    let bad = run_trace_check(&env, &corrupted, "XAUUSDT");
    println!(
        "[tradfi200_planted_veto_bypass] exit={} {}",
        bad.exit_code,
        bad.stdout.trim()
    );
    assert_eq!(
        bad.exit_code, 1,
        "planted veto bypass must be rejected by TLC"
    );
    assert!(bad.stdout.contains("TRACE REJECTED"));
}

#[test]
fn real_200_signal_streaming_engine_trace_is_accepted_by_tlc() {
    let Some(env) = require_tlc_or_skip("real_200_signal_streaming_engine_trace") else {
        return;
    };

    let spec = SymbolSpec::new(xau(), InstrumentMeta::metals_perp());
    let cfg = TradFi200Config::tradfi_primary(
        100_000 * SCALE,
        BarInterval::H1,
        TradFi200Config::headline_costs(),
    )
    .unwrap()
    .with_tla_trace(true);
    let mut engine = TradFi200Engine::with_options(vec![spec], cfg, true, 10_000).unwrap();

    // Feed 15 consecutive weekday H1 bars into the full 200-signal evaluate_portfolio path.
    let base_us: i64 = 1_767_621_600_000_000; // 2026-01-05T14:00:00Z (Monday RTH)
    let mut close_c = 280_000i64;
    for i in 0..15i64 {
        let open_us = base_us + i * HOUR_US;
        let open_c = close_c;
        close_c += 180 + (i % 3) * 40;
        let bar = ResampledBar::new_with_flow(
            UtcMicros::from_micros(open_us),
            BarInterval::H1,
            Price::from_ticks(open_c * 1_000_000).unwrap(),
            Price::from_ticks((close_c + 90) * 1_000_000).unwrap(),
            Price::from_ticks((open_c - 60) * 1_000_000).unwrap(),
            Price::from_ticks(close_c * 1_000_000).unwrap(),
            Qty::from_ticks(1_000 * SCALE).unwrap(),
            500,
            Notional::from_ticks(2_800_000 * SCALE).ok(),
            Notional::from_ticks(1_600_000 * SCALE).ok(),
        )
        .unwrap();
        let close_ts = bar.close_time();
        let obs = Observation::new(
            Timestamps {
                event_ts: EventTs::from_micros(close_ts),
                available_ts: AvailableTs::from_micros(close_ts),
                received_ts: ReceivedTs::from_micros(close_ts),
            },
            bar,
        );
        engine.push_bar(&xau(), obs).unwrap();
        let decision = DecisionTime::from_micros(close_ts);
        engine.evaluate_portfolio(decision, &[xau()], None).unwrap();
    }

    let jsonl = engine.export_trace_jsonl().unwrap();
    let res = run_trace_check(&env, &jsonl, "XAUUSDT");
    println!(
        "[tradfi200_live_200_signals] exit={} {}",
        res.exit_code,
        res.stdout.trim()
    );
    assert_eq!(
        res.exit_code, 0,
        "real 200-signal trace must be accepted by TLC\nstdout:\n{}\nstderr:\n{}\ntrace:\n{}",
        res.stdout, res.stderr, jsonl
    );
    assert!(res.stdout.contains("TRACE ACCEPTED"));
}
