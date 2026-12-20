//! PM carry report: returns, daily Sharpe, drawdown, DSR inputs, trial count.
//!
//! Every statistic is an integer. Returns and Sharpe use `10^8` ticks; a
//! basis point is `10_000` ticks. Daily returns are taken at 00:00 UTC from
//! end-of-day equity, with the initial cash as the first level.

use std::collections::BTreeMap;
use std::fmt;
use std::path::Path;

use parangsae_core::{FundingExitPredicate, Symbol, SCALE};
use parangsae_sim::pm_carry::PmInterestBasis;
use parangsae_sim::{round_against_trader, Cash, SimError};
use serde_json::{json, Map, Value};

use super::allocator::PmCarryStrategyConfig;
use super::sim::{PmCostModel, PmSimOutput};
use super::PmSimError;
use crate::metrics::{daily_returns_i64, div_half_even, max_drawdown, sharpe_ticks};
use crate::stats::{deflated_sharpe, dsr_hurdle_sr_ann, skew_kurt, sr_var_ann_ticks};
use crate::trial_log::{distinct_run_and_legacy_count, TrialError};

const TICKS_PER_BP: i128 = 10_000;
const PREREG_G1_MIN_SHARPE_TICKS: i64 = 150_000_000;
const PREREG_G2_MAX_MDD_BPS: i64 = 500;
const PREREG_G3_MIN_DSR_TICKS: i64 = 95_000_000;
const PREREG_G4_MIN_LOW_FUNDING_BPS: i64 = 0;
const PREREG_G6_MAX_SYMBOL_SHARE_BPS: u64 = 6_000;
const TS_PM2_G1_MIN_ANNUALIZED_RETURN_BPS: i64 = 400;
const TS_PM2_G2_MAX_MDD_BPS: i64 = 200;
const TS_PM2_G4_MAX_SYMBOL_SHARE_BPS: u64 = 4_000;

/// Machine-checked promotion gate thresholds for PM carry protocols.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct PmGatePolicy {
    pub min_net_return_bps: i64,
    pub min_annualized_return_bps: Option<i64>,
    pub min_annual_sharpe_ticks: i64,
    pub max_daily_drawdown_bps: i64,
    pub min_dsr_prob_ticks: i64,
    pub min_low_funding_return_bps: i64,
    pub max_symbol_funding_share_bps: u64,
    pub max_trials: Option<u64>,
}

impl PmGatePolicy {
    /// Headline Dev OOS thresholds for PM1 (G1..G4, G6, positive net return).
    pub const fn prereg_dev_headline() -> Self {
        Self {
            min_net_return_bps: 1,
            min_annualized_return_bps: None,
            min_annual_sharpe_ticks: PREREG_G1_MIN_SHARPE_TICKS,
            max_daily_drawdown_bps: PREREG_G2_MAX_MDD_BPS,
            min_dsr_prob_ticks: PREREG_G3_MIN_DSR_TICKS,
            min_low_funding_return_bps: PREREG_G4_MIN_LOW_FUNDING_BPS,
            max_symbol_funding_share_bps: PREREG_G6_MAX_SYMBOL_SHARE_BPS,
            max_trials: None,
        }
    }

    /// Headline thresholds for TS-PM2 (`>= 4.0%` APR excess-Rf floor, `<= 2.0%` MDD, `<= 40%` single-name share).
    pub const fn ts_pm2_headline() -> Self {
        Self {
            min_net_return_bps: 1,
            min_annualized_return_bps: Some(TS_PM2_G1_MIN_ANNUALIZED_RETURN_BPS),
            min_annual_sharpe_ticks: PREREG_G1_MIN_SHARPE_TICKS,
            max_daily_drawdown_bps: TS_PM2_G2_MAX_MDD_BPS,
            min_dsr_prob_ticks: PREREG_G3_MIN_DSR_TICKS,
            min_low_funding_return_bps: PREREG_G4_MIN_LOW_FUNDING_BPS,
            max_symbol_funding_share_bps: TS_PM2_G4_MAX_SYMBOL_SHARE_BPS,
            max_trials: None,
        }
    }

    /// Attaches an annualized return floor in basis points (`G1_EXCESS_RF`).
    pub const fn with_min_annualized_return_bps(mut self, min_annualized_return_bps: i64) -> Self {
        self.min_annualized_return_bps = Some(min_annualized_return_bps);
        self
    }

    /// Attaches a hard trial-budget ceiling (`trial_count_total <= max_trials`).
    pub const fn with_max_trials(mut self, max_trials: u64) -> Self {
        self.max_trials = Some(max_trials);
        self
    }

    pub fn to_json_value(&self) -> Value {
        json!({
            "max_daily_drawdown_bps": self.max_daily_drawdown_bps,
            "max_symbol_funding_share_bps": self.max_symbol_funding_share_bps,
            "max_trials": self.max_trials,
            "min_annual_sharpe_ticks": self.min_annual_sharpe_ticks,
            "min_annualized_return_bps": self.min_annualized_return_bps,
            "min_dsr_prob_ticks": self.min_dsr_prob_ticks,
            "min_low_funding_return_bps": self.min_low_funding_return_bps,
            "min_net_return_bps": self.min_net_return_bps,
        })
    }
}

/// Provenance of the cross-trial annual Sharpe variance used by DSR.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum DsrVarianceSource {
    /// Computed empirically from `n_columns >= 2` cross-trial daily return series
    /// (floored at `0.25` = `25_000_000` ticks).
    Empirical {
        n_columns: usize,
        var_ann_ticks: i64,
    },
    /// Single-trial fallback: fewer than 2 return columns were supplied, so the
    /// `0.25` (`25_000_000` ticks) conservative floor was used.
    SingleTrialFloor { var_ann_ticks: i64 },
}

/// Specific prereg promotion gate failure detected on a [`PmBacktestReport`].
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum PmGateFailure {
    NonPositiveNetReturn {
        net_return_bps: i64,
    },
    G1ExcessReturnBelowFloor {
        annualized_return_bps: i64,
        min_annualized_return_bps: i64,
    },
    G1SharpeBelowFloor {
        annual_sharpe_ticks: Option<i64>,
        min_ticks: i64,
    },
    G2DrawdownExceeded {
        max_drawdown_bps: i64,
        max_allowed_bps: i64,
    },
    G3DsrBelowFloor {
        dsr_prob_ticks: Option<i64>,
        min_ticks: i64,
    },
    G4LowFundingNegative {
        return_bps: i64,
        min_bps: i64,
    },
    G6FundingConcentration {
        symbol: Option<Symbol>,
        share_bps: u64,
        max_share_bps: u64,
    },
    TrialBudgetExceeded {
        observed: u64,
        max_trials: u64,
    },
}

impl PmGateFailure {
    pub const fn code(&self) -> &'static str {
        match self {
            Self::NonPositiveNetReturn { .. } => "NON_POSITIVE_NET_RETURN",
            Self::G1ExcessReturnBelowFloor { .. } => "G1_EXCESS_RF",
            Self::G1SharpeBelowFloor { .. } => "G1_SHARPE_BELOW_FLOOR",
            Self::G2DrawdownExceeded { .. } => "G2_DRAWDOWN_EXCEEDED",
            Self::G3DsrBelowFloor { .. } => "G3_DSR_BELOW_FLOOR",
            Self::G4LowFundingNegative { .. } => "G4_LOW_FUNDING_NEGATIVE",
            Self::G6FundingConcentration { .. } => "G6_FUNDING_CONCENTRATION",
            Self::TrialBudgetExceeded { .. } => "TRIAL_BUDGET_EXCEEDED",
        }
    }
}

/// Machine-checked outcome of evaluating a [`PmBacktestReport`] against a [`PmGatePolicy`].
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum PmGateVerdict {
    Pass,
    Fail(Vec<PmGateFailure>),
}

impl PmGateVerdict {
    pub const fn is_pass(&self) -> bool {
        matches!(self, Self::Pass)
    }

    pub fn failures(&self) -> &[PmGateFailure] {
        match self {
            Self::Pass => &[],
            Self::Fail(failures) => failures,
        }
    }

    pub fn to_json_value(&self) -> Value {
        let codes: Vec<&'static str> = self.failures().iter().map(PmGateFailure::code).collect();
        let status = if self.is_pass() { "PASS" } else { "FAIL" };
        json!({
            "failures": codes,
            "status": status,
        })
    }
}

impl fmt::Display for PmGateVerdict {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::Pass => f.write_str("PASS"),
            Self::Fail(failures) => {
                f.write_str("FAIL(")?;
                for (index, failure) in failures.iter().enumerate() {
                    if index > 0 {
                        f.write_str(",")?;
                    }
                    f.write_str(failure.code())?;
                }
                f.write_str(")")
            }
        }
    }
}

/// One run's figures. `n_days` is the sample size `T`; `trial_count_total`
/// is the DSR denominator `N`, distinct `run_id`s (plus legacy exploratory
/// rows) recorded in `trials.jsonl` at evaluation.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PmBacktestReport {
    pub strategy: PmCarryStrategyConfig,
    pub costs: Option<PmCostModel>,
    pub initial_usdt: Cash,
    pub final_equity: Cash,
    pub net_return_bps: i64,
    /// `net_return_bps * 365 / n_days`, simple, not compounded.
    pub annualized_return_bps: i64,
    pub daily_sharpe_ticks: Option<i64>,
    pub annual_sharpe_ticks: Option<i64>,
    /// Daily equity, rounded up.
    pub max_drawdown_bps: i64,
    /// Minute equity, rounded up.
    pub max_minute_drawdown_bps: i64,
    pub min_uni_mmr_bps: Option<u64>,
    pub total_funding_net: Cash,
    pub total_fees_paid: Cash,
    pub total_interest_paid: Cash,
    pub n_entries: u64,
    pub n_exits: u64,
    pub n_maker_timeouts: u64,
    pub n_days: u64,
    pub n_flat_days: u64,
    pub n_low_funding_days: u64,
    pub per_symbol_funding_net: BTreeMap<Symbol, Cash>,
    pub per_symbol_fees_paid: BTreeMap<Symbol, Cash>,
    /// Compounded return (floored toward `-∞` in integer bps) over days whose
    /// trailing 30-day (720h) median annualized core-symbol funding, seen
    /// causally at the day open, is below 5% APR (Prereg section 8 Gate G4).
    pub low_funding_regime_return_bps: i64,
    pub trial_count_total: u64,
    /// PSR z against a zero benchmark: `SR·√(T−1) / √(1 − γ₃SR + (γ₄−1)/4·SR²)`, daily SR.
    pub psr_z_ticks: Option<i64>,
    /// `Φ(z)` against the expected maximum Sharpe of `N` trials, `10^8` ticks.
    pub dsr_prob_ticks: Option<i64>,
    /// Smallest annual Sharpe whose DSR reaches 0.95 at this `N` and `T`.
    pub dsr_threshold_ticks: Option<i64>,
}

pub fn build_report(
    out: &PmSimOutput,
    trial_count_total: u64,
) -> Result<PmBacktestReport, PmSimError> {
    build_report_with_trial_returns(out, trial_count_total, &[]).map(|(report, _)| report)
}

/// Builds a [`PmBacktestReport`] using empirical cross-trial daily return columns
/// for the DSR Sharpe-variance denominator (`sr_var_ann_ticks`), returning explicit
/// provenance on whether empirical cross-trial variance or the single-trial `0.25`
/// floor was used.
pub fn build_report_with_trial_returns(
    out: &PmSimOutput,
    trial_count_total: u64,
    cross_trial_returns: &[Vec<i64>],
) -> Result<(PmBacktestReport, DsrVarianceSource), PmSimError> {
    let initial = out.initial_usdt.0;
    if initial <= 0 {
        return Err(PmSimError::InvalidConfig);
    }
    let mut levels = vec![initial];
    levels.extend(out.days.iter().map(|day| day.equity_end.0));
    let returns = daily_returns(&levels)?;
    let n_days = u64::try_from(returns.len()).map_err(|_| PmSimError::Overflow)?;
    let equity_delta = i128::from(out.final_equity.0) - i128::from(initial);
    let net = equity_delta
        .checked_mul(TICKS_PER_BP)
        .ok_or(PmSimError::Overflow)?;
    let net_return_bps = fit(div_half_even(net, i128::from(initial))?)?;
    let annualized_return_bps = if n_days == 0 {
        0
    } else {
        let ann_num = net.checked_mul(365).ok_or(PmSimError::Overflow)?;
        let ann_den = i128::from(initial)
            .checked_mul(i128::from(n_days))
            .ok_or(PmSimError::Overflow)?;
        fit(div_half_even(ann_num, ann_den)?)?
    };
    let (daily, annual) = sharpe_ticks(&levels)?;
    let daily = daily.map(|ratio| ratio.ticks());
    let annual = annual.map(|ratio| ratio.ticks());
    let equity: Vec<Cash> = levels.iter().copied().map(Cash).collect();
    let mdd_ticks = i128::from(max_drawdown(&equity)?.ticks());
    let low_funding_regime_return_bps = compound_low_funding_return_bps(&out.days, &returns)?;
    let mut funding = BTreeMap::new();
    let mut fees = BTreeMap::new();
    for (symbol, pos) in &out.account.positions {
        funding.insert(symbol.clone(), pos.funding_net);
        fees.insert(symbol.clone(), pos.fees_paid);
    }
    let ((psr_z_ticks, dsr_prob_ticks, dsr_threshold_ticks), variance_source) = dsr_figures(
        &returns,
        daily,
        annual,
        n_days,
        trial_count_total,
        cross_trial_returns,
    )?;
    let report = PmBacktestReport {
        strategy: out.strategy,
        costs: None,
        initial_usdt: out.initial_usdt,
        final_equity: out.final_equity,
        net_return_bps,
        annualized_return_bps,
        daily_sharpe_ticks: daily,
        annual_sharpe_ticks: annual,
        max_drawdown_bps: fit(round_against_trader(mdd_ticks, TICKS_PER_BP, true)?)?,
        max_minute_drawdown_bps: out.max_minute_drawdown_bps,
        min_uni_mmr_bps: out.min_uni_mmr_bps,
        total_funding_net: sum(funding.values())?,
        total_fees_paid: sum(fees.values())?,
        total_interest_paid: out.account.interest_paid,
        n_entries: out.n_entries,
        n_exits: out.n_exits,
        n_maker_timeouts: out.n_maker_timeouts,
        n_days,
        n_flat_days: count(out.days.iter().filter(|day| !day.exposed))?,
        n_low_funding_days: count(out.days.iter().filter(|day| day.low_funding))?,
        per_symbol_funding_net: funding,
        per_symbol_fees_paid: fees,
        low_funding_regime_return_bps,
        trial_count_total,
        psr_z_ticks,
        dsr_prob_ticks,
        dsr_threshold_ticks,
    };
    Ok((report, variance_source))
}

fn compound_low_funding_return_bps(
    days: &[super::sim::PmDay],
    returns: &[i64],
) -> Result<i64, PmSimError> {
    const ACC_SCALE: i128 = 1_000_000_000_000;
    const ACC_PER_BP: i128 = 100_000_000;
    let mut acc = ACC_SCALE;
    for (day, &ret) in days.iter().zip(returns) {
        if !day.low_funding {
            continue;
        }
        let factor = SCALE
            .checked_add(i128::from(ret))
            .ok_or(PmSimError::Overflow)?;
        if factor <= 0 {
            acc = 0;
            continue;
        }
        acc = acc
            .checked_mul(factor)
            .ok_or(PmSimError::Overflow)?
            .div_euclid(SCALE);
    }
    let delta = acc.checked_sub(ACC_SCALE).ok_or(PmSimError::Overflow)?;
    fit(delta.div_euclid(ACC_PER_BP))
}

impl PmBacktestReport {
    /// Attaches the [`PmCostModel`] that produced this report so [`Self::canonical_json`]
    /// emits the `"costs"` provenance block.
    pub const fn with_costs(mut self, costs: PmCostModel) -> Self {
        self.costs = Some(costs);
        self
    }

    /// Evaluates every numerical promotion gate against `policy`.
    pub fn evaluate_gates(&self, policy: &PmGatePolicy) -> PmGateVerdict {
        let mut failures = Vec::new();
        if self.net_return_bps < policy.min_net_return_bps {
            failures.push(PmGateFailure::NonPositiveNetReturn {
                net_return_bps: self.net_return_bps,
            });
        }
        if let Some(min_annualized_return_bps) = policy.min_annualized_return_bps {
            if self.annualized_return_bps < min_annualized_return_bps {
                failures.push(PmGateFailure::G1ExcessReturnBelowFloor {
                    annualized_return_bps: self.annualized_return_bps,
                    min_annualized_return_bps,
                });
            }
        }
        if !self
            .annual_sharpe_ticks
            .is_some_and(|sharpe| sharpe >= policy.min_annual_sharpe_ticks)
        {
            failures.push(PmGateFailure::G1SharpeBelowFloor {
                annual_sharpe_ticks: self.annual_sharpe_ticks,
                min_ticks: policy.min_annual_sharpe_ticks,
            });
        }
        if self.max_drawdown_bps > policy.max_daily_drawdown_bps {
            failures.push(PmGateFailure::G2DrawdownExceeded {
                max_drawdown_bps: self.max_drawdown_bps,
                max_allowed_bps: policy.max_daily_drawdown_bps,
            });
        }
        if !self
            .dsr_prob_ticks
            .is_some_and(|prob| prob > policy.min_dsr_prob_ticks)
        {
            failures.push(PmGateFailure::G3DsrBelowFloor {
                dsr_prob_ticks: self.dsr_prob_ticks,
                min_ticks: policy.min_dsr_prob_ticks,
            });
        }
        if self.low_funding_regime_return_bps < policy.min_low_funding_return_bps {
            failures.push(PmGateFailure::G4LowFundingNegative {
                return_bps: self.low_funding_regime_return_bps,
                min_bps: policy.min_low_funding_return_bps,
            });
        }
        let mut positive_funding_sum = 0i128;
        for cash in self.per_symbol_funding_net.values() {
            if cash.0 > 0 {
                positive_funding_sum += i128::from(cash.0);
            }
        }
        if positive_funding_sum <= 0 {
            failures.push(PmGateFailure::G6FundingConcentration {
                symbol: None,
                share_bps: 10_000,
                max_share_bps: policy.max_symbol_funding_share_bps,
            });
        } else {
            for (symbol, cash) in &self.per_symbol_funding_net {
                if cash.0 <= 0 {
                    continue;
                }
                let scaled = i128::from(cash.0) * TICKS_PER_BP;
                if scaled > positive_funding_sum * i128::from(policy.max_symbol_funding_share_bps) {
                    // Round up so share_bps never understates concentration.
                    let share_bps =
                        u64::try_from((scaled + positive_funding_sum - 1) / positive_funding_sum)
                            .unwrap_or(10_000);
                    failures.push(PmGateFailure::G6FundingConcentration {
                        symbol: Some(symbol.clone()),
                        share_bps,
                        max_share_bps: policy.max_symbol_funding_share_bps,
                    });
                }
            }
        }
        if let Some(max_trials) = policy.max_trials {
            if self.trial_count_total > max_trials {
                failures.push(PmGateFailure::TrialBudgetExceeded {
                    observed: self.trial_count_total,
                    max_trials,
                });
            }
        }
        if failures.is_empty() {
            PmGateVerdict::Pass
        } else {
            PmGateVerdict::Fail(failures)
        }
    }

    /// Compact JSON with keys in byte order under the PM1 headline policy.
    /// Every number is an integer.
    pub fn canonical_json(&self) -> String {
        self.canonical_json_with_policy(&PmGatePolicy::prereg_dev_headline())
    }

    /// Compact JSON with keys in byte order, embedding all 10 strategy config fields,
    /// the active `gate_policy`, and the machine-checked `gate_verdict`.
    pub fn canonical_json_with_policy(&self, policy: &PmGatePolicy) -> String {
        let cash_map = |map: &BTreeMap<Symbol, Cash>| {
            let mut out = Map::new();
            for (symbol, cash) in map {
                out.insert(symbol.as_str().to_owned(), json!(cash.0));
            }
            Value::Object(out)
        };
        let exit_predicate = match self.strategy.exit_predicate {
            FundingExitPredicate::NonPositive => "non_positive",
            FundingExitPredicate::StrictlyNegative => "strictly_negative",
        };
        let gate_policy = policy.to_json_value();
        let gate_verdict = self.evaluate_gates(policy).to_json_value();
        let mut root = Map::new();
        root.insert(
            "annual_sharpe_ticks".to_owned(),
            json!(self.annual_sharpe_ticks),
        );
        root.insert(
            "annualized_return_bps".to_owned(),
            json!(self.annualized_return_bps),
        );
        if let Some(costs) = self.costs {
            let interest_basis = match costs.interest_basis {
                PmInterestBasis::RealizedWalletOnly => "realized_wallet_only",
                PmInterestBasis::IncludeUnrealizedUmPnl => "include_unrealized_um_pnl",
            };
            root.insert(
                "costs".to_owned(),
                json!({
                    "entry_basis_spread_bps": costs.entry_basis_spread_bps,
                    "interest_basis": interest_basis,
                    "negative_usdt_hourly_rate_ticks": costs.negative_usdt_hourly_rate.ticks(),
                    "perp_maker_fee_ticks": costs.perp_maker_fee.ticks(),
                    "spot_taker_fee_ticks": costs.spot_taker_fee.ticks(),
                    "taker_slippage_ticks": costs.taker_slippage.ticks(),
                    "um_free_threshold_ticks": costs.um_free_threshold.0,
                }),
            );
        }
        root.insert(
            "daily_sharpe_ticks".to_owned(),
            json!(self.daily_sharpe_ticks),
        );
        root.insert("dsr_prob_ticks".to_owned(), json!(self.dsr_prob_ticks));
        root.insert(
            "dsr_threshold_ticks".to_owned(),
            json!(self.dsr_threshold_ticks),
        );
        root.insert("final_equity".to_owned(), json!(self.final_equity.0));
        root.insert("gate_policy".to_owned(), gate_policy);
        root.insert("gate_verdict".to_owned(), gate_verdict);
        root.insert("initial_usdt".to_owned(), json!(self.initial_usdt.0));
        root.insert(
            "low_funding_regime_return_bps".to_owned(),
            json!(self.low_funding_regime_return_bps),
        );
        root.insert("max_drawdown_bps".to_owned(), json!(self.max_drawdown_bps));
        root.insert(
            "max_minute_drawdown_bps".to_owned(),
            json!(self.max_minute_drawdown_bps),
        );
        root.insert("min_uni_mmr_bps".to_owned(), json!(self.min_uni_mmr_bps));
        root.insert("n_days".to_owned(), json!(self.n_days));
        root.insert("n_entries".to_owned(), json!(self.n_entries));
        root.insert("n_exits".to_owned(), json!(self.n_exits));
        root.insert("n_flat_days".to_owned(), json!(self.n_flat_days));
        root.insert(
            "n_low_funding_days".to_owned(),
            json!(self.n_low_funding_days),
        );
        root.insert("n_maker_timeouts".to_owned(), json!(self.n_maker_timeouts));
        root.insert("net_return_bps".to_owned(), json!(self.net_return_bps));
        root.insert(
            "per_symbol_fees_paid".to_owned(),
            cash_map(&self.per_symbol_fees_paid),
        );
        root.insert(
            "per_symbol_funding_net".to_owned(),
            cash_map(&self.per_symbol_funding_net),
        );
        root.insert("psr_z_ticks".to_owned(), json!(self.psr_z_ticks));
        root.insert(
            "strategy".to_owned(),
            json!({
                "c_rt_ticks": self.strategy.c_rt.ticks(),
                "entry_cost_multiple_bps": self.strategy.entry_cost_multiple_bps,
                "exit_predicate": exit_predicate,
                "maker_timeout_us": self.strategy.maker_timeout_us,
                "max_symbol_weight_bps": self.strategy.max_symbol_weight_bps,
                "min_entry_basis_bps": self.strategy.min_entry_basis_bps,
                "min_hold_hours": self.strategy.min_hold_hours,
                "min_usdt_buffer_bps": self.strategy.min_usdt_buffer_bps,
                "negative_exit_persistence": self.strategy.negative_exit_persistence,
                "trailing_funding_window_hours": self.strategy.trailing_funding_window_hours,
            }),
        );
        root.insert("total_fees_paid".to_owned(), json!(self.total_fees_paid.0));
        root.insert(
            "total_funding_net".to_owned(),
            json!(self.total_funding_net.0),
        );
        root.insert(
            "total_interest_paid".to_owned(),
            json!(self.total_interest_paid.0),
        );
        root.insert(
            "trial_count_total".to_owned(),
            json!(self.trial_count_total),
        );
        Value::Object(root).to_string()
    }
}

/// Count distinct `run_id`s in `trials.jsonl` (so `RunStarted` plus
/// `RunFinished` or `RunAborted` counts as 1 trial, and an orphan `RunStarted`
/// still counts as 1 trial), plus one per legacy `exploratory` row without a
/// `run_id`. A missing file is zero. The file is parsed first, so a torn or
/// unknown row is refused rather than counted.
pub fn trial_count_total(path: &Path) -> Result<u64, TrialError> {
    distinct_run_and_legacy_count(path)
}

/// `trunc((next - prev) * 10^8 / prev)` per day.
fn daily_returns(levels: &[i64]) -> Result<Vec<i64>, PmSimError> {
    daily_returns_i64(levels).map_err(|err| match err {
        SimError::Negative => PmSimError::NonPositiveEquity,
        SimError::Overflow | SimError::ZeroQty => PmSimError::Overflow,
    })
}

type DsrFigures = (Option<i64>, Option<i64>, Option<i64>);

/// PSR z, DSR probability, DSR hurdle, and explicit variance provenance.
/// `None` when `T < 4` (no moments), Sharpe is undefined, or `N < 2`.
fn dsr_figures(
    returns: &[i64],
    daily: Option<i64>,
    annual: Option<i64>,
    days_t: u64,
    n_trials: u64,
    cross_trial_returns: &[Vec<i64>],
) -> Result<(DsrFigures, DsrVarianceSource), PmSimError> {
    let var = sr_var_ann_ticks(cross_trial_returns).map_err(|_| PmSimError::Overflow)?;
    let source = if cross_trial_returns.len() >= 2 {
        DsrVarianceSource::Empirical {
            n_columns: cross_trial_returns.len(),
            var_ann_ticks: var,
        }
    } else {
        DsrVarianceSource::SingleTrialFloor { var_ann_ticks: var }
    };
    let (Some(daily), Some(annual)) = (daily, annual) else {
        return Ok(((None, None, None), source));
    };
    let Some((skew, kurt)) = skew_kurt(returns).map_err(|_| PmSimError::Overflow)? else {
        return Ok(((None, None, None), source));
    };
    let psr = psr_z_ticks(daily, days_t, skew, kurt)?;
    if n_trials < 2 {
        return Ok(((psr, None, None), source));
    }
    let prob = deflated_sharpe(annual, n_trials, var, days_t, skew, kurt)
        .map_err(|_| PmSimError::Overflow)?;
    let hurdle =
        dsr_hurdle_sr_ann(n_trials, var, days_t, skew, kurt).map_err(|_| PmSimError::Overflow)?;
    Ok(((psr, prob, hurdle), source))
}

fn psr_z_ticks(sr: i64, days_t: u64, skew: i64, kurt: i64) -> Result<Option<i64>, PmSimError> {
    if days_t < 2 {
        return Ok(None);
    }
    let (sr, skew, kurt) = (i128::from(sr), i128::from(skew), i128::from(kurt));
    let skew_term = skew.checked_mul(sr).ok_or(PmSimError::Overflow)? / SCALE;
    let kurt_term = ((kurt - SCALE) / 4)
        .checked_mul(sr.checked_mul(sr).ok_or(PmSimError::Overflow)?)
        .ok_or(PmSimError::Overflow)?
        / (SCALE * SCALE);
    let inside = SCALE - skew_term + kurt_term;
    if inside <= 0 {
        return Ok(None);
    }
    let denom = isqrt(inside.checked_mul(SCALE).ok_or(PmSimError::Overflow)?)?;
    let width = isqrt(
        i128::from(days_t - 1)
            .checked_mul(SCALE * SCALE)
            .ok_or(PmSimError::Overflow)?,
    )?;
    let num = sr.checked_mul(width).ok_or(PmSimError::Overflow)?;
    Ok(Some(fit(num / denom)?))
}

fn isqrt(value: i128) -> Result<i128, PmSimError> {
    let root = u128::try_from(value)
        .map_err(|_| PmSimError::Overflow)?
        .isqrt();
    i128::try_from(root).map_err(|_| PmSimError::Overflow)
}

fn sum<'a>(values: impl Iterator<Item = &'a Cash>) -> Result<Cash, PmSimError> {
    let mut total = 0i64;
    for value in values {
        total = total.checked_add(value.0).ok_or(PmSimError::Overflow)?;
    }
    Ok(Cash(total))
}

fn count<T>(items: impl Iterator<Item = T>) -> Result<u64, PmSimError> {
    u64::try_from(items.count()).map_err(|_| PmSimError::Overflow)
}

fn fit(value: i128) -> Result<i64, PmSimError> {
    i64::try_from(value).map_err(|_| PmSimError::Overflow)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::pm_carry::sim::PmDay;
    use parangsae_core::Ratio;
    use parangsae_core::UtcDate;

    fn low_day(eq: i64) -> PmDay {
        PmDay {
            start: UtcDate::parse("2024-01-01").unwrap().start_us(),
            equity_end: Cash(eq),
            exposed: true,
            low_funding: true,
        }
    }

    #[test]
    fn low_funding_return_floors_small_negatives_and_compounds_volatility_drag() {
        let days = [low_day(100_000_000)];
        let ret = compound_low_funding_return_bps(&days, &[-5_000]).unwrap();
        assert_eq!(ret, -1);

        let two_days = [low_day(110_000_000), low_day(99_000_000)];
        let comp = compound_low_funding_return_bps(&two_days, &[10_000_000, -10_000_000]).unwrap();
        assert_eq!(comp, -100);
    }

    #[test]
    fn canonical_json_emits_all_ten_strategy_fields_and_respects_active_policy() {
        let mut s1 = PmCarryStrategyConfig::pm1(15_000, 3, 24);
        let mut s2 = s1;
        s2.exit_predicate = FundingExitPredicate::StrictlyNegative;
        s1.c_rt = Ratio::from_ticks(120_000);

        let make_report = |strategy: PmCarryStrategyConfig| PmBacktestReport {
            strategy,
            costs: None,
            initial_usdt: Cash(2_000_000_000_000),
            final_equity: Cash(2_060_000_000_000),
            net_return_bps: 300,
            annualized_return_bps: 300,
            daily_sharpe_ticks: Some(20_000_000),
            annual_sharpe_ticks: Some(250_000_000),
            max_drawdown_bps: 250,
            max_minute_drawdown_bps: 260,
            min_uni_mmr_bps: Some(50_000),
            total_funding_net: Cash(80_000_000_000),
            total_fees_paid: Cash(20_000_000_000),
            total_interest_paid: Cash(0),
            n_entries: 10,
            n_exits: 10,
            n_maker_timeouts: 0,
            n_days: 365,
            n_flat_days: 10,
            n_low_funding_days: 20,
            per_symbol_funding_net: BTreeMap::from([
                (Symbol::new("BTCUSDT").unwrap(), Cash(40_000_000_000)),
                (Symbol::new("ETHUSDT").unwrap(), Cash(40_000_000_000)),
            ]),
            per_symbol_fees_paid: BTreeMap::new(),
            low_funding_regime_return_bps: 5,
            trial_count_total: 10,
            psr_z_ticks: Some(300_000_000),
            dsr_prob_ticks: Some(99_000_000),
            dsr_threshold_ticks: Some(150_000_000),
        };

        let r1 = make_report(s1);
        let r2 = make_report(s2);
        let j1 = r1.canonical_json();
        let j2 = r2.canonical_json();
        assert_ne!(
            j1, j2,
            "distinct exit_predicate / c_rt must change canonical_json"
        );
        let parsed: Value = serde_json::from_str(&j1).unwrap();
        let strat = parsed["strategy"].as_object().unwrap();
        assert_eq!(strat.len(), 10);
        assert_eq!(strat["c_rt_ticks"], json!(120_000));
        assert_eq!(strat["exit_predicate"], json!("non_positive"));
        assert_eq!(parsed["gate_verdict"]["status"], json!("PASS"));

        let j_ts = r1.canonical_json_with_policy(&PmGatePolicy::ts_pm2_headline());
        let parsed_ts: Value = serde_json::from_str(&j_ts).unwrap();
        assert_eq!(parsed_ts["gate_verdict"]["status"], json!("FAIL"));
        let failures = parsed_ts["gate_verdict"]["failures"].as_array().unwrap();
        assert!(failures.contains(&json!("G1_EXCESS_RF")));
        assert!(failures.contains(&json!("G2_DRAWDOWN_EXCEEDED")));
        assert!(failures.contains(&json!("G6_FUNDING_CONCENTRATION")));
        assert!(parsed.get("costs").is_none());

        let costs = PmCostModel::stress().with_entry_basis_spread_bps(3);
        let j_with_costs = r1.with_costs(costs).canonical_json();
        let parsed_costs: Value = serde_json::from_str(&j_with_costs).unwrap();
        let c = parsed_costs["costs"].as_object().unwrap();
        assert_eq!(c.len(), 7);
        assert_eq!(c["entry_basis_spread_bps"], json!(3));
        assert_eq!(c["interest_basis"], json!("include_unrealized_um_pnl"));
        assert_eq!(
            c["negative_usdt_hourly_rate_ticks"],
            json!(costs.negative_usdt_hourly_rate.ticks())
        );
        assert_eq!(
            c["perp_maker_fee_ticks"],
            json!(costs.perp_maker_fee.ticks())
        );
        assert_eq!(
            c["spot_taker_fee_ticks"],
            json!(costs.spot_taker_fee.ticks())
        );
        assert_eq!(
            c["taker_slippage_ticks"],
            json!(costs.taker_slippage.ticks())
        );
        assert_eq!(
            c["um_free_threshold_ticks"],
            json!(costs.um_free_threshold.0)
        );
    }

    #[test]
    fn empirical_cross_trial_variance_raises_dsr_hurdle_above_single_trial_floor() {
        let target: Vec<i64> = (0..120)
            .map(|i| if i % 7 == 0 { -20_000 } else { 40_000 })
            .collect();
        let high_col: Vec<i64> = (0..120)
            .map(|i| if i % 2 == 0 { 30_000 } else { -20_000 })
            .collect();
        let low_col: Vec<i64> = (0..120)
            .map(|i| if i % 2 == 0 { -30_000 } else { 20_000 })
            .collect();
        let (daily, annual) = crate::metrics::sharpe_of_return_ticks(&target).unwrap();
        let ((_, prob_floor, hurdle_floor), src_floor) = dsr_figures(
            &target,
            daily.map(|r| r.ticks()),
            annual.map(|r| r.ticks()),
            120,
            20,
            &[],
        )
        .unwrap();
        assert!(matches!(
            src_floor,
            DsrVarianceSource::SingleTrialFloor { .. }
        ));

        let ((_, prob_emp, hurdle_emp), src_emp) = dsr_figures(
            &target,
            daily.map(|r| r.ticks()),
            annual.map(|r| r.ticks()),
            120,
            20,
            &[high_col, low_col],
        )
        .unwrap();
        assert!(matches!(
            src_emp,
            DsrVarianceSource::Empirical { n_columns: 2, .. }
        ));
        assert!(
            hurdle_emp.unwrap() > hurdle_floor.unwrap(),
            "higher cross-trial variance must raise DSR hurdle"
        );
        assert!(
            prob_emp.unwrap() <= prob_floor.unwrap(),
            "higher cross-trial variance must not increase DSR probability"
        );
    }
}
