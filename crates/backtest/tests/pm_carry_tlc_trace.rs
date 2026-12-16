//! End-to-end Rust-to-TLC trace validation bridge for `PmCarryEngine`.
//!
//! Runs real `parangsae_execution::pm_carry::PmCarryEngine` scenarios, exports
//! their raw JSONL execution traces via `export_trace_jsonl()`, and validates
//! every trace directly with TLC via `specs/tla/execution/pm-trace-check.sh`
//! against `specs/tla/execution/PmCarrySliceTrace.tla`.
//!
//! Placed in `parangsae-backtest` so `parangsae-execution` stays strictly free
//! of `fs_write` and `process` effects under `spec/arch/ArchitecturePolicy.tla`.

use std::collections::BTreeMap;
use std::path::{Path, PathBuf};
use std::process::Command;

use parangsae_core::pm_universe::{PmSymbolRule, PmUniverse};
use parangsae_core::{Price, Qty, Ratio, Symbol};
use parangsae_execution::pm_carry::{
    CarryIntent, HedgePolicy, PhaseTag, PmCarryEngine, PmExecAction, PmTraceEvent, RiskModeTag,
};
use parangsae_execution::Mono;
use parangsae_risk::pm_gate::{PmRiskGate, PmRiskLimits, PmRiskMode};
use parangsae_sim::pm_carry::{PmCarryLedger, PmFeeSchedule, PmMarks, PmSymbolSpec};
use parangsae_sim::{Cash, FeeBps};
use tempfile::NamedTempFile;

const SCALE_I64: i64 = 100_000_000;
const BTC_PRICE: i64 = 50_000;
const ETH_PRICE: i64 = 3_000;
const LOT_TICKS: i64 = 1_000_000; // 10 milli-BTC = 1 abstract lot

fn btc() -> Symbol {
    Symbol::new("BTCUSDT").unwrap()
}
fn eth() -> Symbol {
    Symbol::new("ETHUSDT").unwrap()
}
fn usdt(whole: i64) -> i64 {
    whole * SCALE_I64
}
fn price(whole: i64) -> Price {
    Price::from_ticks(usdt(whole)).unwrap()
}
fn milli(n: i64) -> Qty {
    Qty::from_ticks(n * 100_000).unwrap()
}
fn qty(ticks: i64) -> Qty {
    Qty::from_ticks(ticks).unwrap()
}
fn zero() -> Qty {
    Qty::from_ticks(0).unwrap()
}
fn at(ms: u64) -> Mono {
    Mono::from_micros(ms * 1_000)
}
fn fee() -> Cash {
    Cash(0)
}

fn workspace_root() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR"))
        .parent()
        .and_then(Path::parent)
        .expect("workspace root")
        .to_path_buf()
}

fn trace_checker_script() -> PathBuf {
    workspace_root().join("specs/tla/execution/pm-trace-check.sh")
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

    let java_candidates: Vec<PathBuf> = [
        std::env::var_os("JAVA").map(PathBuf::from),
        Some(PathBuf::from("java")),
        home.as_ref()
            .map(|h| h.join(".local/share/mise/installs/java/temurin-latest/bin/java")),
    ]
    .into_iter()
    .flatten()
    .collect();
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

fn run_trace_check(
    env: &TlcEnv,
    jsonl: &str,
    symbol: Option<&str>,
    lot_ticks: i64,
    max_slice_qty: u32,
    max_retries: u8,
) -> TraceRunResult {
    let mut file = NamedTempFile::new().expect("create temp trace file");
    std::io::Write::write_all(&mut file, jsonl.as_bytes()).expect("write trace jsonl");

    let mut cmd = Command::new(trace_checker_script());
    cmd.env("JAVA", &env.java)
        .env("TLA2TOOLS_JAR", &env.jar)
        .arg("--quiet")
        .arg("--lot-ticks")
        .arg(lot_ticks.to_string())
        .arg("--max-slice-qty")
        .arg(max_slice_qty.to_string())
        .arg("--max-retries")
        .arg(max_retries.to_string());
    if let Some(sym) = symbol {
        cmd.arg("--symbol").arg(sym);
    }
    cmd.arg(file.path());

    let output = cmd.output().expect("spawn pm-trace-check.sh");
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
            eprintln!(
                "[skip] {test_name}: tla2tools.jar or java not available in this environment"
            );
            None
        }
    }
}

fn assert_trace_accepted(
    label: &str,
    env: &TlcEnv,
    jsonl: &str,
    symbol: Option<&str>,
    lot_ticks: i64,
    max_slice_qty: u32,
) {
    let res = run_trace_check(env, jsonl, symbol, lot_ticks, max_slice_qty, 3);
    println!("[{label}] exit={} {}", res.exit_code, res.stdout.trim());
    assert_eq!(
        res.exit_code, 0,
        "{label}: expected TRACE ACCEPTED (exit 0), got exit {}\nstdout:\n{}\nstderr:\n{}\ntrace:\n{}",
        res.exit_code, res.stdout, res.stderr, jsonl
    );
    assert!(
        res.stdout.contains("TRACE ACCEPTED"),
        "{label}: missing TRACE ACCEPTED marker in stdout: {}",
        res.stdout
    );
}

fn assert_trace_rejected(
    label: &str,
    env: &TlcEnv,
    jsonl: &str,
    symbol: Option<&str>,
    lot_ticks: i64,
    max_slice_qty: u32,
) {
    let res = run_trace_check(env, jsonl, symbol, lot_ticks, max_slice_qty, 3);
    println!("[{label}] exit={} {}", res.exit_code, res.stdout.trim());
    assert_eq!(
        res.exit_code, 1,
        "{label}: expected TRACE REJECTED (exit 1), got exit {}\nstdout:\n{}\nstderr:\n{}",
        res.exit_code, res.stdout, res.stderr
    );
    assert!(
        res.stdout.contains("TRACE REJECTED"),
        "{label}: missing TRACE REJECTED marker in stdout: {}",
        res.stdout
    );
}

fn single_symbol_engine(margin: Option<(u32, u32)>) -> PmCarryEngine {
    let defaults = PmUniverse::default_large_cap_whitelist().unwrap();
    let mut rule: PmSymbolRule = defaults.rule(&btc()).unwrap().clone();
    if let Some((collateral, maint)) = margin {
        rule.collateral_ratio_bps = collateral;
        rule.maint_margin_bps = maint;
    }
    let spec = PmSymbolSpec {
        symbol: btc(),
        collateral_ratio_bps: rule.collateral_ratio_bps,
        maint_margin_bps: rule.maint_margin_bps,
    };
    let fees = PmFeeSchedule {
        spot_taker_bps: FeeBps(0),
        perp_maker_bps: FeeBps(0),
        perp_taker_bps: FeeBps(0),
        negative_usdt_hourly_rate: Ratio::from_ticks(500),
    };
    let limits = PmRiskLimits {
        uni_mmr_delever_bps: 25_000,
        uni_mmr_emergency_bps: 18_000,
        drawdown_delever_bps: 400,
        drawdown_emergency_bps: 600,
        max_symbol_weight_bps: 4_000,
        min_usdt_buffer_bps: 1_000,
        max_slice_notional_ticks: usdt(2_500),
    };
    let ledger =
        PmCarryLedger::new(Cash(usdt(20_000)), BTreeMap::from([(btc(), spec)]), fees).unwrap();
    let gate = PmRiskGate::new(limits, usdt(20_000)).unwrap();
    let marks: PmMarks = BTreeMap::from([(btc(), (price(BTC_PRICE), price(BTC_PRICE)))]);
    PmCarryEngine::new(
        HedgePolicy::default(),
        BTreeMap::from([(btc(), milli(40))]),
        ledger,
        gate,
        PmUniverse::new([rule]).unwrap(),
        marks,
        at(0),
    )
    .unwrap()
}

fn build_scenario_3_retry_exhaust_engine() -> PmCarryEngine {
    let mut engine = single_symbol_engine(None);
    let px = price(BTC_PRICE);
    let prepared = engine
        .prepare_slice(&btc(), CarryIntent::OpenCarry, milli(40), px)
        .unwrap();
    engine.dispatch_slice(prepared).unwrap();
    engine
        .on_perp_fill(&btc(), milli(40), px, fee(), at(1_000))
        .unwrap();
    for ms in [1_100, 1_200, 1_300, 1_400] {
        engine
            .on_spot_ioc_report(&btc(), zero(), px, fee(), at(ms))
            .unwrap();
    }
    assert_eq!(
        engine.phase(&btc()).unwrap().tag(),
        PhaseTag::AutoFlatteningPerp
    );
    assert_eq!(engine.halt_epoch().get(), 1);
    engine
        .on_flatten_fill(&btc(), milli(40), px, fee(), at(1_500))
        .unwrap();
    assert_eq!(
        engine.phase(&btc()).unwrap().tag(),
        PhaseTag::FlattenedAndHalted
    );
    engine.operator_reset(at(1_600)).unwrap();
    assert_eq!(engine.phase(&btc()).unwrap().tag(), PhaseTag::Idle);
    assert_eq!(engine.risk_mode(), PmRiskMode::Normal);
    engine
}

fn build_scenario_4_watchdog_engine() -> PmCarryEngine {
    let mut engine = single_symbol_engine(None);
    let px = price(BTC_PRICE);
    let prepared = engine
        .prepare_slice(&btc(), CarryIntent::OpenCarry, milli(40), px)
        .unwrap();
    engine.dispatch_slice(prepared).unwrap();
    engine.on_watchdog_timeout(at(10)).unwrap();
    assert_eq!(engine.halt_epoch().get(), 1);
    engine.operator_reset(at(20)).unwrap();
    assert_eq!(engine.phase(&btc()).unwrap().tag(), PhaseTag::Idle);
    assert_eq!(engine.risk_mode(), PmRiskMode::Normal);
    engine
}

fn serialize_events(events: &[PmTraceEvent]) -> String {
    let mut out = String::new();
    for event in events {
        out.push_str(&serde_json::to_string(event).unwrap());
        out.push('\n');
    }
    out
}

fn parse_events(jsonl: &str) -> Vec<PmTraceEvent> {
    jsonl
        .lines()
        .map(|line| serde_json::from_str(line).unwrap())
        .collect()
}

struct Rng(u64);

impl Rng {
    fn new(seed: u64) -> Self {
        Self(seed.wrapping_mul(0x9E37_79B9_7F4A_7C15) | 1)
    }
    fn next(&mut self) -> u64 {
        let mut x = self.0;
        x ^= x << 13;
        x ^= x >> 7;
        x ^= x << 17;
        self.0 = x;
        x
    }
    fn below(&mut self, n: u64) -> u64 {
        self.next() % n
    }
}

#[test]
fn scenario_1_happy_partial_fills_and_hedges() {
    let Some(env) = require_tlc_or_skip("scenario_1") else {
        return;
    };
    let mut engine = single_symbol_engine(None);
    let px = price(BTC_PRICE);
    // No leading on_tick: directly proves PrepareSlice emits the ApproveOpen step.
    let prepared = engine
        .prepare_slice(&btc(), CarryIntent::OpenCarry, milli(40), px)
        .unwrap();
    engine.dispatch_slice(prepared).unwrap();
    engine
        .on_perp_fill(&btc(), milli(10), px, fee(), at(10))
        .unwrap();
    engine
        .on_spot_ioc_report(&btc(), milli(10), px, fee(), at(20))
        .unwrap();
    engine
        .on_perp_fill(&btc(), milli(30), px, fee(), at(30))
        .unwrap();
    engine
        .on_spot_ioc_report(&btc(), milli(30), px, fee(), at(40))
        .unwrap();
    assert_eq!(engine.phase(&btc()).unwrap().tag(), PhaseTag::Completed);

    let jsonl = engine.export_trace_jsonl().unwrap();
    assert_trace_accepted(
        "S1_happy_partial",
        &env,
        &jsonl,
        Some("BTCUSDT"),
        LOT_TICKS,
        4,
    );
}

#[test]
fn scenario_2_transient_spot_failure_and_retry_recovery() {
    let Some(env) = require_tlc_or_skip("scenario_2") else {
        return;
    };
    let mut engine = single_symbol_engine(None);
    let px = price(BTC_PRICE);
    let prepared = engine
        .prepare_slice(&btc(), CarryIntent::OpenCarry, milli(40), px)
        .unwrap();
    engine.dispatch_slice(prepared).unwrap();
    engine
        .on_perp_fill(&btc(), milli(40), px, fee(), at(1_000))
        .unwrap();
    engine
        .on_spot_ioc_report(&btc(), zero(), px, fee(), at(1_100))
        .unwrap();
    engine
        .on_spot_ioc_report(&btc(), zero(), px, fee(), at(1_200))
        .unwrap();
    engine
        .on_spot_ioc_report(&btc(), milli(40), px, fee(), at(1_300))
        .unwrap();
    assert_eq!(engine.phase(&btc()).unwrap().tag(), PhaseTag::Completed);

    let jsonl = engine.export_trace_jsonl().unwrap();
    assert_trace_accepted(
        "S2_transient_retry",
        &env,
        &jsonl,
        Some("BTCUSDT"),
        LOT_TICKS,
        4,
    );
}

#[test]
fn scenario_3_retry_exhaustion_auto_flatten_and_operator_reset() {
    let Some(env) = require_tlc_or_skip("scenario_3") else {
        return;
    };
    let engine = build_scenario_3_retry_exhaust_engine();
    let jsonl = engine.export_trace_jsonl().unwrap();
    assert_trace_accepted(
        "S3_retry_exhaust_reset",
        &env,
        &jsonl,
        Some("BTCUSDT"),
        LOT_TICKS,
        4,
    );
}

#[test]
fn scenario_4_watchdog_timeout_while_maker_working_and_reset() {
    let Some(env) = require_tlc_or_skip("scenario_4") else {
        return;
    };
    let engine = build_scenario_4_watchdog_engine();
    let jsonl = engine.export_trace_jsonl().unwrap();
    assert_trace_accepted(
        "S4_watchdog_reset",
        &env,
        &jsonl,
        Some("BTCUSDT"),
        LOT_TICKS,
        4,
    );
}

#[test]
fn scenario_5_seeded_dst_single_symbol_trace() {
    let Some(env) = require_tlc_or_skip("scenario_5") else {
        return;
    };
    let universe = PmUniverse::default_large_cap_whitelist().unwrap();
    let rule = universe.rule(&btc()).unwrap().clone();
    let spec = PmSymbolSpec {
        symbol: btc(),
        collateral_ratio_bps: rule.collateral_ratio_bps,
        maint_margin_bps: rule.maint_margin_bps,
    };
    let fees = PmFeeSchedule {
        spot_taker_bps: FeeBps(10),
        perp_maker_bps: FeeBps(2),
        perp_taker_bps: FeeBps(5),
        negative_usdt_hourly_rate: Ratio::from_ticks(2_000),
    };
    let limits = PmRiskLimits {
        uni_mmr_delever_bps: 25_000,
        uni_mmr_emergency_bps: 18_000,
        drawdown_delever_bps: 400,
        drawdown_emergency_bps: 600,
        max_symbol_weight_bps: 5_000,
        min_usdt_buffer_bps: 0,
        max_slice_notional_ticks: usdt(3_000),
    };
    let ledger =
        PmCarryLedger::new(Cash(usdt(20_000)), BTreeMap::from([(btc(), spec)]), fees).unwrap();
    let gate = PmRiskGate::new(limits, usdt(20_000)).unwrap();
    let marks: PmMarks = BTreeMap::from([(btc(), (price(BTC_PRICE), price(BTC_PRICE)))]);
    let mut engine = PmCarryEngine::new(
        HedgePolicy::default(),
        BTreeMap::from([(btc(), qty(4 * LOT_TICKS))]),
        ledger,
        gate,
        PmUniverse::new([rule]).unwrap(),
        marks,
        at(0),
    )
    .unwrap();

    let mut rng = Rng::new(42);
    let mut now = 0u64;
    let mut maker_left: Option<i64> = None;
    let mut ioc_req: Option<i64> = None;
    let mut flatten_left: Option<i64> = None;
    let mut partial_ioc_seen = 0u32;
    let mut sub_cap_slices = 0u32;
    let mut watchdogs = 0u32;
    let mut exhausts = 0u32;
    let mut resets = 0u32;

    for _ in 0..80 {
        now += 100_000;
        let m = Mono::from_micros(now);
        let actions = if let Some(fl) = flatten_left.take() {
            // Exercise partial flatten fills on whole lots when >= 2 lots remain.
            let fill = if fl >= 2 * LOT_TICKS && rng.below(100) < 50 {
                flatten_left = Some(fl - LOT_TICKS);
                LOT_TICKS
            } else {
                fl
            };
            engine
                .on_flatten_fill(&btc(), qty(fill), price(BTC_PRICE), fee(), m)
                .unwrap()
        } else if let Some(req) = ioc_req.take() {
            let roll = rng.below(100);
            let filled = if roll < 40 {
                0
            } else if roll < 60 && req >= 2 * LOT_TICKS {
                partial_ioc_seen += 1;
                LOT_TICKS
            } else {
                req
            };
            engine
                .on_spot_ioc_report(&btc(), qty(filled), price(BTC_PRICE), fee(), m)
                .unwrap()
        } else if let Some(left) = maker_left {
            let roll = rng.below(100);
            if roll < 12 {
                maker_left = None;
                engine.on_maker_canceled(&btc(), m).unwrap()
            } else if roll < 22 {
                maker_left = None;
                watchdogs += 1;
                engine.on_watchdog_timeout(m).unwrap()
            } else {
                let max_lots = u64::try_from(left / LOT_TICKS).unwrap();
                let lots = i64::try_from(rng.below(max_lots) + 1).unwrap() * LOT_TICKS;
                let rest = left - lots;
                maker_left = (rest > 0).then_some(rest);
                engine
                    .on_perp_fill(&btc(), qty(lots), price(BTC_PRICE), fee(), m)
                    .unwrap()
            }
        } else if engine.risk_mode() != PmRiskMode::Normal {
            if engine.operator_reset(m).is_ok() {
                resets += 1;
            }
            Vec::new()
        } else {
            let target_lots = i64::try_from(rng.below(4) + 1).unwrap();
            if target_lots < 4 {
                sub_cap_slices += 1;
            }
            let target = target_lots * LOT_TICKS;
            match engine.prepare_slice(
                &btc(),
                CarryIntent::OpenCarry,
                qty(target),
                price(BTC_PRICE),
            ) {
                Ok(p) => engine.dispatch_slice(p).unwrap(),
                Err(_) => {
                    // Close position with ReduceCarry once concentration cap is hit.
                    let p = engine
                        .prepare_slice(
                            &btc(),
                            CarryIntent::ReduceCarry,
                            qty(LOT_TICKS),
                            price(BTC_PRICE),
                        )
                        .unwrap();
                    engine.dispatch_slice(p).unwrap()
                }
            }
        };
        for a in actions {
            match a {
                PmExecAction::SubmitPerpMaker { qty, .. } => maker_left = Some(qty.ticks()),
                PmExecAction::SubmitSpotIoc { qty, .. } => ioc_req = Some(qty.ticks()),
                PmExecAction::CancelAllOpen => maker_left = None,
                PmExecAction::SubmitPerpMarketAutoFlatten { qty, .. } => {
                    exhausts += 1;
                    maker_left = None;
                    ioc_req = None;
                    flatten_left = Some(qty.ticks());
                }
            }
        }
    }

    assert!(sub_cap_slices > 0, "DST must exercise sub-cap slices");
    assert!(partial_ioc_seen > 0, "DST must exercise partial IOC fills");
    assert!(watchdogs + exhausts > 0, "DST must exercise halts");
    assert!(resets > 0, "DST must exercise operator resets");

    let jsonl = engine.export_trace_jsonl().unwrap();
    assert_trace_accepted("S5_dst_seed42", &env, &jsonl, Some("BTCUSDT"), LOT_TICKS, 4);
}

#[test]
fn scenario_6_delever_cancels_maker_and_reduce_in_delever() {
    let Some(env) = require_tlc_or_skip("scenario_6") else {
        return;
    };
    let mut engine = single_symbol_engine(Some((5_000, 9_000)));
    let px = price(BTC_PRICE);
    for ms in [0, 100, 200] {
        engine.on_tick(at(ms)).unwrap();
        let p = engine
            .prepare_slice(&btc(), CarryIntent::OpenCarry, milli(40), px)
            .unwrap();
        engine.dispatch_slice(p).unwrap();
        engine
            .on_perp_fill(&btc(), milli(40), px, fee(), at(ms))
            .unwrap();
        engine
            .on_spot_ioc_report(&btc(), milli(40), px, fee(), at(ms))
            .unwrap();
    }
    // Rest a 10m opening maker, then rally into DeleverOnly (cancels maker atomically).
    let p = engine
        .prepare_slice(&btc(), CarryIntent::OpenCarry, milli(10), px)
        .unwrap();
    engine.dispatch_slice(p).unwrap();
    let rally = price(62_000);
    engine.on_mark(&btc(), rally, rally, at(300)).unwrap();
    assert_eq!(engine.risk_mode(), PmRiskMode::DeleverOnly);
    assert_eq!(engine.phase(&btc()).unwrap().tag(), PhaseTag::Canceled);

    // ReduceCarry executes while in DeleverOnly, then rally subsides and OperatorReset clears it.
    let reduce = engine
        .prepare_slice(&btc(), CarryIntent::ReduceCarry, milli(40), rally)
        .unwrap();
    engine.dispatch_slice(reduce).unwrap();
    engine
        .on_perp_fill(&btc(), milli(40), rally, fee(), at(310))
        .unwrap();
    engine
        .on_spot_ioc_report(&btc(), milli(40), rally, fee(), at(320))
        .unwrap();
    engine.on_mark(&btc(), px, px, at(350)).unwrap();
    engine.operator_reset(at(360)).unwrap();
    assert_eq!(engine.risk_mode(), PmRiskMode::Normal);

    let jsonl = engine.export_trace_jsonl().unwrap();
    assert_trace_accepted(
        "S6_delever_and_reduce",
        &env,
        &jsonl,
        Some("BTCUSDT"),
        LOT_TICKS,
        4,
    );
}

#[test]
fn scenario_7_window_timeout_partial_flatten_and_double_watchdog() {
    let Some(env) = require_tlc_or_skip("scenario_7") else {
        return;
    };
    let mut engine = single_symbol_engine(None);
    let px = price(BTC_PRICE);
    let p = engine
        .prepare_slice(&btc(), CarryIntent::OpenCarry, milli(40), px)
        .unwrap();
    engine.dispatch_slice(p).unwrap();
    engine
        .on_perp_fill(&btc(), milli(40), px, fee(), at(1_000))
        .unwrap();
    // Miss once (retries_used = 1), then let the 3s hedge window expire.
    engine
        .on_spot_ioc_report(&btc(), zero(), px, fee(), at(1_100))
        .unwrap();
    engine.on_tick(at(5_000)).unwrap();
    // Partial flatten fills (20m + 20m).
    engine
        .on_flatten_fill(&btc(), milli(20), px, fee(), at(5_100))
        .unwrap();
    engine
        .on_flatten_fill(&btc(), milli(20), px, fee(), at(5_200))
        .unwrap();
    // Second halt while already Halted bumps halt_epoch 1 -> 2.
    engine.on_watchdog_timeout(at(5_300)).unwrap();
    assert_eq!(engine.halt_epoch().get(), 2);
    engine.operator_reset(at(5_400)).unwrap();
    assert_eq!(engine.phase(&btc()).unwrap().tag(), PhaseTag::Idle);

    let jsonl = engine.export_trace_jsonl().unwrap();
    assert_trace_accepted(
        "S7_window_partial_flatten_double_halt",
        &env,
        &jsonl,
        Some("BTCUSDT"),
        LOT_TICKS,
        4,
    );
}

#[test]
fn scenario_8_multi_symbol_filtering_and_missing_symbol_error() {
    let Some(env) = require_tlc_or_skip("scenario_8") else {
        return;
    };
    let universe = PmUniverse::default_large_cap_whitelist().unwrap();
    let btc_rule = universe.rule(&btc()).unwrap().clone();
    let eth_rule = universe.rule(&eth()).unwrap().clone();
    let specs = BTreeMap::from([
        (
            btc(),
            PmSymbolSpec {
                symbol: btc(),
                collateral_ratio_bps: btc_rule.collateral_ratio_bps,
                maint_margin_bps: btc_rule.maint_margin_bps,
            },
        ),
        (
            eth(),
            PmSymbolSpec {
                symbol: eth(),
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
    let limits = PmRiskLimits {
        uni_mmr_delever_bps: 25_000,
        uni_mmr_emergency_bps: 18_000,
        drawdown_delever_bps: 400,
        drawdown_emergency_bps: 600,
        max_symbol_weight_bps: 4_000,
        min_usdt_buffer_bps: 1_000,
        max_slice_notional_ticks: usdt(2_500),
    };
    let ledger = PmCarryLedger::new(Cash(usdt(20_000)), specs, fees).unwrap();
    let gate = PmRiskGate::new(limits, usdt(20_000)).unwrap();
    let marks: PmMarks = BTreeMap::from([
        (btc(), (price(BTC_PRICE), price(BTC_PRICE))),
        (eth(), (price(ETH_PRICE), price(ETH_PRICE))),
    ]);
    let mut engine = PmCarryEngine::new(
        HedgePolicy::default(),
        BTreeMap::from([(btc(), milli(40)), (eth(), qty(60_000_000))]),
        ledger,
        gate,
        PmUniverse::new([btc_rule, eth_rule]).unwrap(),
        marks,
        at(0),
    )
    .unwrap();

    // Interleave BTC and ETH operations, then trigger watchdog affecting both.
    let p_btc = engine
        .prepare_slice(&btc(), CarryIntent::OpenCarry, milli(40), price(BTC_PRICE))
        .unwrap();
    let p_eth = engine
        .prepare_slice(
            &eth(),
            CarryIntent::OpenCarry,
            qty(60_000_000),
            price(ETH_PRICE),
        )
        .unwrap();
    engine.dispatch_slice(p_btc).unwrap();
    engine.dispatch_slice(p_eth).unwrap();
    engine
        .on_perp_fill(&btc(), milli(20), price(BTC_PRICE), fee(), at(10))
        .unwrap();
    engine
        .on_spot_ioc_report(&btc(), milli(20), price(BTC_PRICE), fee(), at(20))
        .unwrap();
    engine.on_watchdog_timeout(at(30)).unwrap();
    engine.operator_reset(at(40)).unwrap();

    let jsonl = engine.export_trace_jsonl().unwrap();
    assert_trace_accepted(
        "S8_multisym_BTCUSDT",
        &env,
        &jsonl,
        Some("BTCUSDT"),
        LOT_TICKS,
        4,
    );
    assert_trace_accepted(
        "S8_multisym_ETHUSDT",
        &env,
        &jsonl,
        Some("ETHUSDT"),
        20_000_000,
        3,
    );

    // Omitting --symbol on a multi-symbol trace must fail with exit 2 (usage/projection error).
    let missing = run_trace_check(&env, &jsonl, None, LOT_TICKS, 4, 3);
    assert_eq!(
        missing.exit_code, 2,
        "multi-symbol trace without --symbol must exit 2, got {}: {}",
        missing.exit_code, missing.stderr
    );
}

#[test]
fn negative_corrupted_real_traces_are_rejected_by_tlc() {
    let Some(env) = require_tlc_or_skip("negative_mutants") else {
        return;
    };
    let s3_jsonl = build_scenario_3_retry_exhaust_engine()
        .export_trace_jsonl()
        .unwrap();
    let s4_jsonl = build_scenario_4_watchdog_engine()
        .export_trace_jsonl()
        .unwrap();

    // N1: halt_epoch stays 0 when entering AutoFlatteningPerp + Halted.
    {
        let mut events = parse_events(&s3_jsonl);
        for ev in &mut events {
            if ev.risk_mode == RiskModeTag::Halted {
                ev.halt_epoch = 0;
            }
        }
        assert_trace_rejected(
            "N1_halt_epoch_stays_zero",
            &env,
            &serialize_events(&events),
            Some("BTCUSDT"),
            LOT_TICKS,
            4,
        );
    }

    // N2: retries_used exceeds MaxRetries (injected retries_used = 4).
    {
        let mut events = parse_events(&s3_jsonl);
        let idx = events
            .iter()
            .position(|e| e.retries_used == 3)
            .expect("retries_used == 3 event");
        events[idx].retries_used = 4;
        assert_trace_rejected(
            "N2_retries_used_4",
            &env,
            &serialize_events(&events),
            Some("BTCUSDT"),
            LOT_TICKS,
            4,
        );
    }

    // N3: jump straight from AutoFlatteningPerp to Normal (Idle) with unhedged_qty > 0.
    {
        let mut events = parse_events(&s3_jsonl);
        let idx = events
            .iter()
            .position(|e| e.phase == PhaseTag::FlattenedAndHalted)
            .expect("FlattenedAndHalted event");
        events[idx].phase = PhaseTag::Idle;
        events[idx].risk_mode = RiskModeTag::Normal;
        events[idx].unhedged_qty = 4 * LOT_TICKS;
        assert_trace_rejected(
            "N3_reset_with_unhedged_qty",
            &env,
            &serialize_events(&events),
            Some("BTCUSDT"),
            LOT_TICKS,
            4,
        );
    }

    // N4: D2 regression mutant — AutoFlatteningPerp recorded while still Normal / epoch 0.
    {
        let mut events = parse_events(&s3_jsonl);
        let idx = events
            .iter()
            .position(|e| e.phase == PhaseTag::AutoFlatteningPerp)
            .expect("AutoFlatteningPerp event");
        let mut bad = events[idx].clone();
        bad.risk_mode = RiskModeTag::Normal;
        bad.halt_epoch = 0;
        events.insert(idx, bad);
        assert_trace_rejected(
            "N4_unhalted_auto_flatten_d2",
            &env,
            &serialize_events(&events),
            Some("BTCUSDT"),
            LOT_TICKS,
            4,
        );
    }

    // N5: D4 regression mutant — OperatorReset leaves phase in FlattenedAndHalted while Normal.
    {
        let mut events = parse_events(&s3_jsonl);
        let last = events.last_mut().expect("OperatorReset event");
        last.phase = PhaseTag::FlattenedAndHalted;
        assert_trace_rejected(
            "N5_reset_stuck_in_flattened_d4",
            &env,
            &serialize_events(&events),
            Some("BTCUSDT"),
            LOT_TICKS,
            4,
        );
    }

    // N6: OperatorReset rewinds halt_epoch from 1 back to 0.
    {
        let mut events = parse_events(&s4_jsonl);
        let last = events.last_mut().expect("OperatorReset event");
        last.halt_epoch = 0;
        assert_trace_rejected(
            "N6_epoch_rewind_on_reset",
            &env,
            &serialize_events(&events),
            Some("BTCUSDT"),
            LOT_TICKS,
            4,
        );
    }

    // N7: Opening perp maker dispatched while Halted (violates NoOpenMakerWhileHalted).
    {
        let mut events = parse_events(&s4_jsonl);
        let idx = events
            .iter()
            .position(|e| e.risk_mode == RiskModeTag::Halted)
            .expect("Halted event");
        let mut bad = events[idx].clone();
        bad.phase = PhaseTag::PerpMakerWorking;
        events.insert(idx + 1, bad);
        assert_trace_rejected(
            "N7_open_maker_while_halted",
            &env,
            &serialize_events(&events),
            Some("BTCUSDT"),
            LOT_TICKS,
            4,
        );
    }
}
