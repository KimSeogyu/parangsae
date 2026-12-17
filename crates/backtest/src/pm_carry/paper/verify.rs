//! Backtest report provenance verification for live paper launch.

use std::collections::BTreeSet;

use parangsae_core::pm_universe::FundingExitPredicate;
use parangsae_core::Symbol;
use parangsae_sim::pm_carry::PmInterestBasis;
use serde_json::{Map, Value};

use super::super::allocator::PmCarryStrategyConfig;
use super::super::sim::PmCostModel;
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

    /// Validates a `pm_carry_batch` report JSON against all 10 strategy fields,
    /// the symbol set, and unconditionally all 7 `PmCostModel` fields so cost
    /// assumptions cannot drift silently between backtest and live paper launch.
    pub fn verify_with_costs(
        json: &str,
        expected_strategy: &PmCarryStrategyConfig,
        expected_costs: &PmCostModel,
        expected_symbols: &[Symbol],
    ) -> Result<Self, String> {
        verify_report_inner(
            json,
            expected_strategy,
            Some(expected_costs),
            expected_symbols,
        )
    }
}

/// Validates that a `pm_carry_batch` report JSON carries
/// `gate_verdict.status == "PASS"` with zero failures, `trial_count_total >= 2`,
/// exact parity across all 10 `PmCarryStrategyConfig` fields, exact symbol-set
/// parity, and valid cost fields when a `costs` block is present.
/// Refuses missing fields, forged minimal payloads, mismatched parameters, or
/// single-trial throwaway reports.
pub fn verify_passing_report_json(
    json: &str,
    expected_strategy: &PmCarryStrategyConfig,
    expected_symbols: &[Symbol],
) -> Result<StrategyProvenance, String> {
    verify_report_inner(json, expected_strategy, None, expected_symbols)
}

fn verify_report_inner(
    json: &str,
    expected_strategy: &PmCarryStrategyConfig,
    expected_costs: Option<&PmCostModel>,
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
    verify_strategy_block(strat, expected_strategy)?;

    if let Some(costs_val) = value.get("costs") {
        let costs_obj = costs_val
            .as_object()
            .ok_or_else(|| "report costs block is not a JSON object".to_owned())?;
        verify_costs_block(costs_obj, expected_costs)?;
    } else if expected_costs.is_some() {
        return Err("report JSON is missing costs parameter block".to_owned());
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

fn verify_strategy_block(
    strat: &Map<String, Value>,
    expected: &PmCarryStrategyConfig,
) -> Result<(), String> {
    let rep_k = req_u64(
        strat,
        "strategy.entry_cost_multiple_bps",
        "entry_cost_multiple_bps",
    )?;
    let rep_p = req_u64(
        strat,
        "strategy.negative_exit_persistence",
        "negative_exit_persistence",
    )?;
    let rep_h = req_u64(strat, "strategy.min_hold_hours", "min_hold_hours")?;
    let rep_basis = req_i64(strat, "strategy.min_entry_basis_bps", "min_entry_basis_bps")?;
    let rep_window = req_u64(
        strat,
        "strategy.trailing_funding_window_hours",
        "trailing_funding_window_hours",
    )?;
    let rep_max_w = req_u64(
        strat,
        "strategy.max_symbol_weight_bps",
        "max_symbol_weight_bps",
    )?;
    let rep_min_buf = req_u64(strat, "strategy.min_usdt_buffer_bps", "min_usdt_buffer_bps")?;
    let rep_timeout = req_u64(strat, "strategy.maker_timeout_us", "maker_timeout_us")?;
    let rep_c_rt = req_i64(strat, "strategy.c_rt_ticks", "c_rt_ticks")?;
    let rep_pred_str = strat
        .get("exit_predicate")
        .and_then(Value::as_str)
        .ok_or_else(|| "report missing strategy.exit_predicate".to_owned())?;
    let rep_pred = match rep_pred_str {
        "non_positive" => FundingExitPredicate::NonPositive,
        "strictly_negative" => FundingExitPredicate::StrictlyNegative,
        other => {
            return Err(format!(
                "report has unrecognized strategy.exit_predicate={other}"
            ));
        }
    };

    if rep_k != u64::from(expected.entry_cost_multiple_bps)
        || rep_p != u64::from(expected.negative_exit_persistence)
        || rep_h != u64::from(expected.min_hold_hours)
        || rep_basis != expected.min_entry_basis_bps
        || rep_window != u64::from(expected.trailing_funding_window_hours)
        || rep_max_w != u64::from(expected.max_symbol_weight_bps)
        || rep_min_buf != u64::from(expected.min_usdt_buffer_bps)
        || rep_timeout != expected.maker_timeout_us
        || rep_c_rt != expected.c_rt.ticks()
        || rep_pred != expected.exit_predicate
    {
        return Err(format!(
            "report strategy (k={rep_k}, p={rep_p}, h={rep_h}, basis={rep_basis}, window={rep_window}h, weight={rep_max_w}, buf={rep_min_buf}, timeout={rep_timeout}, c_rt={rep_c_rt}, pred={rep_pred_str}) does not match requested (k={}, p={}, h={}, basis={}, window={}h, weight={}, buf={}, timeout={}, c_rt={}, pred={:?})",
            expected.entry_cost_multiple_bps,
            expected.negative_exit_persistence,
            expected.min_hold_hours,
            expected.min_entry_basis_bps,
            expected.trailing_funding_window_hours,
            expected.max_symbol_weight_bps,
            expected.min_usdt_buffer_bps,
            expected.maker_timeout_us,
            expected.c_rt.ticks(),
            expected.exit_predicate
        ));
    }
    Ok(())
}

fn verify_costs_block(
    costs: &Map<String, Value>,
    expected: Option<&PmCostModel>,
) -> Result<(), String> {
    let perp_maker = req_i64(costs, "costs.perp_maker_fee_ticks", "perp_maker_fee_ticks")?;
    let spot_taker = req_i64(costs, "costs.spot_taker_fee_ticks", "spot_taker_fee_ticks")?;
    let slippage = req_i64(costs, "costs.taker_slippage_ticks", "taker_slippage_ticks")?;
    let borrow = req_i64(
        costs,
        "costs.negative_usdt_hourly_rate_ticks",
        "negative_usdt_hourly_rate_ticks",
    )?;
    let um_free = req_i64(
        costs,
        "costs.um_free_threshold_ticks",
        "um_free_threshold_ticks",
    )?;
    let spread = req_i64(
        costs,
        "costs.entry_basis_spread_bps",
        "entry_basis_spread_bps",
    )?;
    let basis_str = costs
        .get("interest_basis")
        .and_then(Value::as_str)
        .ok_or_else(|| "report missing costs.interest_basis".to_owned())?;
    let basis = match basis_str {
        "realized_wallet_only" => PmInterestBasis::RealizedWalletOnly,
        "include_unrealized_um_pnl" => PmInterestBasis::IncludeUnrealizedUmPnl,
        other => {
            return Err(format!(
                "report has unrecognized costs.interest_basis={other}"
            ));
        }
    };
    if perp_maker < 0 || spot_taker < 0 || slippage < 0 || borrow < 0 || um_free < 0 || spread < 0 {
        return Err("report costs block contains negative cost values".to_owned());
    }
    if let Some(exp) = expected {
        if perp_maker != exp.perp_maker_fee.ticks()
            || spot_taker != exp.spot_taker_fee.ticks()
            || slippage != exp.taker_slippage.ticks()
            || borrow != exp.negative_usdt_hourly_rate.ticks()
            || um_free != exp.um_free_threshold.0
            || spread != exp.entry_basis_spread_bps
            || basis != exp.interest_basis
        {
            return Err(format!(
                "report costs (perp_maker={perp_maker}, spot_taker={spot_taker}, slip={slippage}, borrow={borrow}, um_free={um_free}, spread={spread}, basis={basis_str}) does not match requested (perp_maker={}, spot_taker={}, slip={}, borrow={}, um_free={}, spread={}, basis={:?})",
                exp.perp_maker_fee.ticks(),
                exp.spot_taker_fee.ticks(),
                exp.taker_slippage.ticks(),
                exp.negative_usdt_hourly_rate.ticks(),
                exp.um_free_threshold.0,
                exp.entry_basis_spread_bps,
                exp.interest_basis
            ));
        }
    }
    Ok(())
}

fn req_u64(map: &Map<String, Value>, label: &str, key: &str) -> Result<u64, String> {
    map.get(key)
        .and_then(Value::as_u64)
        .ok_or_else(|| format!("report missing {label}"))
}

fn req_i64(map: &Map<String, Value>, label: &str, key: &str) -> Result<i64, String> {
    map.get(key)
        .and_then(Value::as_i64)
        .ok_or_else(|| format!("report missing {label}"))
}
