//! Backtest report provenance verification for live paper launch.

use std::collections::BTreeSet;

use parangsae_core::Symbol;
use serde_json::Value;

use super::super::allocator::PmCarryStrategyConfig;
use crate::canon::sha256_hex;

/// Explicit provenance of the strategy parameters driving [`super::PmPaperSession`].
///
/// Intentionally has no `Default`: callers must either pass a backtest report
/// JSON whose `gate_verdict.status == "PASS"` or explicitly opt into
/// `UnverifiedManual` so unverified or failing parameters can never be framed
/// as a validated default.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum StrategyProvenance {
    VerifiedPassReport { report_digest: String },
    UnverifiedManual,
}

impl StrategyProvenance {
    pub fn label(&self) -> String {
        match self {
            Self::VerifiedPassReport { report_digest } => {
                let short = &report_digest[..report_digest.len().min(12)];
                format!("VERIFIED_PASS:{short}")
            }
            Self::UnverifiedManual => "UNVERIFIED_MANUAL".to_owned(),
        }
    }
}

/// Validates that a `pm_carry_batch` report JSON carries
/// `gate_verdict.status == "PASS"` with zero failures, `trial_count_total >= 2`,
/// and exact parameter and symbol-set parity with the requested live launch.
/// Refuses missing fields, forged 2-field payloads, mismatched parameters, or
/// single-trial throwaway reports.
pub fn verify_passing_report_json(
    json: &str,
    expected_strategy: &PmCarryStrategyConfig,
    expected_symbols: &[Symbol],
) -> Result<StrategyProvenance, String> {
    let value: Value =
        serde_json::from_str(json).map_err(|err| format!("invalid report JSON: {err}"))?;
    let verdict = value
        .get("gate_verdict")
        .ok_or_else(|| "report JSON is missing machine-checked gate_verdict".to_owned())?;
    let status = verdict
        .get("status")
        .and_then(Value::as_str)
        .ok_or_else(|| "report gate_verdict.status is missing or not a string".to_owned())?;
    let failures: Vec<&str> = verdict
        .get("failures")
        .and_then(Value::as_array)
        .ok_or_else(|| "report gate_verdict.failures is missing or not an array".to_owned())?
        .iter()
        .filter_map(Value::as_str)
        .collect();
    if status != "PASS" || !failures.is_empty() {
        return Err(format!(
            "refused report with gate_verdict status={status} failures=[{}]",
            failures.join(",")
        ));
    }
    let trials = value
        .get("trial_count_total")
        .and_then(Value::as_u64)
        .ok_or_else(|| "report JSON is missing trial_count_total".to_owned())?;
    if trials < 2 {
        return Err(format!(
            "refused report with trial_count_total={trials} (< 2; DSR requires >= 2 trials)"
        ));
    }
    let strat = value
        .get("strategy")
        .and_then(Value::as_object)
        .ok_or_else(|| "report JSON is missing strategy parameter block".to_owned())?;
    let rep_k = strat
        .get("entry_cost_multiple_bps")
        .and_then(Value::as_u64)
        .ok_or_else(|| "report missing strategy.entry_cost_multiple_bps".to_owned())?;
    let rep_p = strat
        .get("negative_exit_persistence")
        .and_then(Value::as_u64)
        .ok_or_else(|| "report missing strategy.negative_exit_persistence".to_owned())?;
    let rep_h = strat
        .get("min_hold_hours")
        .and_then(Value::as_u64)
        .ok_or_else(|| "report missing strategy.min_hold_hours".to_owned())?;
    let rep_basis = strat
        .get("min_entry_basis_bps")
        .and_then(Value::as_i64)
        .ok_or_else(|| "report missing strategy.min_entry_basis_bps".to_owned())?;
    if rep_k != u64::from(expected_strategy.entry_cost_multiple_bps)
        || rep_p != u64::from(expected_strategy.negative_exit_persistence)
        || rep_h != u64::from(expected_strategy.min_hold_hours)
        || rep_basis != expected_strategy.min_entry_basis_bps
    {
        return Err(format!(
            "report strategy (k={rep_k}, p={rep_p}, h={rep_h}, basis={rep_basis}) does not match requested (k={}, p={}, h={}, basis={})",
            expected_strategy.entry_cost_multiple_bps,
            expected_strategy.negative_exit_persistence,
            expected_strategy.min_hold_hours,
            expected_strategy.min_entry_basis_bps
        ));
    }
    let rep_syms: BTreeSet<String> = value
        .get("per_symbol_funding_net")
        .and_then(Value::as_object)
        .ok_or_else(|| "report JSON is missing per_symbol_funding_net".to_owned())?
        .keys()
        .cloned()
        .collect();
    let req_syms: BTreeSet<String> = expected_symbols
        .iter()
        .map(|s| s.as_str().to_owned())
        .collect();
    if rep_syms != req_syms {
        return Err(format!(
            "report symbol set {rep_syms:?} does not match requested {req_syms:?}"
        ));
    }
    Ok(StrategyProvenance::VerifiedPassReport {
        report_digest: sha256_hex(json.as_bytes()),
    })
}
