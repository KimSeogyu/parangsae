//! PM carry report: returns, daily Sharpe, drawdown, DSR inputs, trial count.
//!
//! Every statistic is an integer. Returns and Sharpe use `10^8` ticks; a
//! basis point is `10_000` ticks. Daily returns are taken at 00:00 UTC from
//! end-of-day equity, with the initial cash as the first level.

use std::collections::{BTreeMap, BTreeSet};
use std::fmt;
use std::path::Path;

use parangsae_core::{Symbol, SCALE};
use parangsae_sim::{round_against_trader, Cash};
use serde_json::{json, Map, Value};

use super::allocator::PmCarryStrategyConfig;
use super::sim::PmSimOutput;
use super::PmSimError;
use crate::metrics::{div_half_even, max_drawdown, sharpe_ticks};
use crate::stats::{deflated_sharpe, dsr_hurdle_sr_ann, skew_kurt, sr_var_ann_ticks};
use crate::trial_log::{distinct_trial_count, TrialError};

const TICKS_PER_BP: i128 = 10_000;
const PREREG_G1_MIN_SHARPE_TICKS: i64 = 150_000_000;
const PREREG_G2_MAX_MDD_BPS: i64 = 500;
const PREREG_G3_MIN_DSR_TICKS: i64 = 95_000_000;
const PREREG_G4_MIN_LOW_FUNDING_BPS: i64 = 0;
const PREREG_G6_MAX_SYMBOL_SHARE_BPS: u64 = 6_000;

/// Machine-checked promotion gate thresholds from
/// `research/prereg/2026-12-16-pm-multisymbol-carry.md` section 8.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct PmGatePolicy {
    pub min_net_return_bps: i64,
    pub min_annual_sharpe_ticks: i64,
    pub max_daily_drawdown_bps: i64,
    pub min_dsr_prob_ticks: i64,
    pub min_low_funding_return_bps: i64,
    pub max_symbol_funding_share_bps: u64,
    pub max_trials: Option<u64>,
}

impl PmGatePolicy {
    /// Headline Dev OOS thresholds (G1..G4, G6, positive net return).
    pub const fn prereg_dev_headline() -> Self {
        Self {
            min_net_return_bps: 1,
            min_annual_sharpe_ticks: PREREG_G1_MIN_SHARPE_TICKS,
            max_daily_drawdown_bps: PREREG_G2_MAX_MDD_BPS,
            min_dsr_prob_ticks: PREREG_G3_MIN_DSR_TICKS,
            min_low_funding_return_bps: PREREG_G4_MIN_LOW_FUNDING_BPS,
            max_symbol_funding_share_bps: PREREG_G6_MAX_SYMBOL_SHARE_BPS,
            max_trials: None,
        }
    }

    /// Attaches a hard trial-budget ceiling (`trial_count_total <= max_trials`).
    pub const fn with_max_trials(mut self, max_trials: u64) -> Self {
        self.max_trials = Some(max_trials);
        self
    }
}

/// Specific prereg promotion gate failure detected on a [`PmBacktestReport`].
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum PmGateFailure {
    NonPositiveNetReturn {
        net_return_bps: i64,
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
    /// Sum of daily returns over days whose trailing 30-day (720h) median
    /// annualized core-symbol funding, seen causally at the day open, is below
    /// 5% APR (Prereg section 8 Gate G4).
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
    let initial = out.initial_usdt.0;
    if initial <= 0 {
        return Err(PmSimError::InvalidConfig);
    }
    let mut levels = vec![initial];
    levels.extend(out.days.iter().map(|day| day.equity_end.0));
    let returns = daily_returns(&levels)?;
    let n_days = u64::try_from(returns.len()).map_err(|_| PmSimError::Overflow)?;
    let net = (i128::from(out.final_equity.0) - i128::from(initial)) * TICKS_PER_BP;
    let net_return_bps = fit(div_half_even(net, i128::from(initial))?)?;
    let annualized_return_bps = if n_days == 0 {
        0
    } else {
        fit(i128::from(net_return_bps) * 365 / i128::from(n_days))?
    };
    let (daily, annual) = sharpe_ticks(&levels)?;
    let daily = daily.map(|ratio| ratio.ticks());
    let annual = annual.map(|ratio| ratio.ticks());
    let equity: Vec<Cash> = levels.iter().copied().map(Cash).collect();
    let mdd_ticks = i128::from(max_drawdown(&equity)?.ticks());
    let mut low_ticks = 0i128;
    for (day, ret) in out.days.iter().zip(&returns) {
        if day.low_funding {
            low_ticks += i128::from(*ret);
        }
    }
    let mut funding = BTreeMap::new();
    let mut fees = BTreeMap::new();
    for (symbol, pos) in &out.account.positions {
        funding.insert(symbol.clone(), pos.funding_net);
        fees.insert(symbol.clone(), pos.fees_paid);
    }
    let (psr_z_ticks, dsr_prob_ticks, dsr_threshold_ticks) =
        dsr_figures(&returns, daily, annual, n_days, trial_count_total)?;
    Ok(PmBacktestReport {
        strategy: out.strategy,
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
        low_funding_regime_return_bps: fit(low_ticks / TICKS_PER_BP)?,
        trial_count_total,
        psr_z_ticks,
        dsr_prob_ticks,
        dsr_threshold_ticks,
    })
}

impl PmBacktestReport {
    /// Evaluates every numerical promotion gate against `policy`.
    pub fn evaluate_gates(&self, policy: &PmGatePolicy) -> PmGateVerdict {
        let mut failures = Vec::new();
        if self.net_return_bps < policy.min_net_return_bps {
            failures.push(PmGateFailure::NonPositiveNetReturn {
                net_return_bps: self.net_return_bps,
            });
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

    /// Compact JSON with keys in byte order. Every number is an integer.
    pub fn canonical_json(&self) -> String {
        let cash_map = |map: &BTreeMap<Symbol, Cash>| {
            let mut out = Map::new();
            for (symbol, cash) in map {
                out.insert(symbol.as_str().to_owned(), json!(cash.0));
            }
            Value::Object(out)
        };
        let gate_verdict = self
            .evaluate_gates(&PmGatePolicy::prereg_dev_headline())
            .to_json_value();
        json!({
            "annual_sharpe_ticks": self.annual_sharpe_ticks,
            "annualized_return_bps": self.annualized_return_bps,
            "daily_sharpe_ticks": self.daily_sharpe_ticks,
            "dsr_prob_ticks": self.dsr_prob_ticks,
            "dsr_threshold_ticks": self.dsr_threshold_ticks,
            "final_equity": self.final_equity.0,
            "gate_verdict": gate_verdict,
            "initial_usdt": self.initial_usdt.0,
            "low_funding_regime_return_bps": self.low_funding_regime_return_bps,
            "max_drawdown_bps": self.max_drawdown_bps,
            "max_minute_drawdown_bps": self.max_minute_drawdown_bps,
            "min_uni_mmr_bps": self.min_uni_mmr_bps,
            "n_days": self.n_days,
            "n_entries": self.n_entries,
            "n_exits": self.n_exits,
            "n_flat_days": self.n_flat_days,
            "n_low_funding_days": self.n_low_funding_days,
            "n_maker_timeouts": self.n_maker_timeouts,
            "net_return_bps": self.net_return_bps,
            "per_symbol_fees_paid": cash_map(&self.per_symbol_fees_paid),
            "per_symbol_funding_net": cash_map(&self.per_symbol_funding_net),
            "psr_z_ticks": self.psr_z_ticks,
            "strategy": {
                "entry_cost_multiple_bps": self.strategy.entry_cost_multiple_bps,
                "min_entry_basis_bps": self.strategy.min_entry_basis_bps,
                "min_hold_hours": self.strategy.min_hold_hours,
                "negative_exit_persistence": self.strategy.negative_exit_persistence,
            },
            "total_fees_paid": self.total_fees_paid.0,
            "total_funding_net": self.total_funding_net.0,
            "total_interest_paid": self.total_interest_paid.0,
            "trial_count_total": self.trial_count_total,
        })
        .to_string()
    }
}

/// Count distinct `run_id`s in `trials.jsonl` (so `RunStarted` plus
/// `RunFinished` or `RunAborted` counts as 1 trial, and an orphan `RunStarted`
/// still counts as 1 trial), plus one per legacy `exploratory` row without a
/// `run_id`. A missing file is zero. The file is parsed first, so a torn or
/// unknown row is refused rather than counted.
pub fn trial_count_total(path: &Path) -> Result<u64, TrialError> {
    distinct_trial_count(path)?;
    if !path.exists() {
        return Ok(0);
    }
    let text = std::fs::read_to_string(path).map_err(|err| TrialError::Io(err.to_string()))?;
    let mut run_ids = BTreeSet::new();
    let mut legacy = 0u64;
    for (index, line) in text.lines().enumerate() {
        if line.is_empty() {
            continue;
        }
        let line_no = index + 1;
        let value: Value =
            serde_json::from_str(line).map_err(|_| TrialError::Corrupt { line: line_no })?;
        match value.get("kind").and_then(Value::as_str) {
            Some("exploratory") => {
                legacy = legacy
                    .checked_add(1)
                    .ok_or_else(|| TrialError::Io("trial count".to_owned()))?;
            }
            Some("RunStarted" | "RunFinished" | "RunAborted") => {
                let run_id = value
                    .get("run_id")
                    .and_then(Value::as_str)
                    .ok_or(TrialError::Corrupt { line: line_no })?;
                run_ids.insert(run_id.to_owned());
            }
            _ => return Err(TrialError::Corrupt { line: line_no }),
        }
    }
    let runs =
        u64::try_from(run_ids.len()).map_err(|_| TrialError::Io("trial count".to_owned()))?;
    runs.checked_add(legacy)
        .ok_or_else(|| TrialError::Io("trial count".to_owned()))
}

/// `trunc((next - prev) * 10^8 / prev)` per day.
fn daily_returns(levels: &[i64]) -> Result<Vec<i64>, PmSimError> {
    let mut out = Vec::with_capacity(levels.len().saturating_sub(1));
    for pair in levels.windows(2) {
        let prev = i128::from(pair[0]);
        if prev <= 0 {
            return Err(PmSimError::NonPositiveEquity);
        }
        out.push(fit((i128::from(pair[1]) - prev) * SCALE / prev)?);
    }
    Ok(out)
}

type DsrFigures = (Option<i64>, Option<i64>, Option<i64>);

/// PSR z, DSR probability, and DSR hurdle. `None` when `T < 4` (no moments),
/// a Sharpe is undefined, or `N < 2` (no selection bracket). The Sharpe
/// variance across trials is the 0.25 floor: one config has no column set.
fn dsr_figures(
    returns: &[i64],
    daily: Option<i64>,
    annual: Option<i64>,
    days_t: u64,
    n_trials: u64,
) -> Result<DsrFigures, PmSimError> {
    let (Some(daily), Some(annual)) = (daily, annual) else {
        return Ok((None, None, None));
    };
    let Some((skew, kurt)) = skew_kurt(returns).map_err(|_| PmSimError::Overflow)? else {
        return Ok((None, None, None));
    };
    let psr = psr_z_ticks(daily, days_t, skew, kurt)?;
    if n_trials < 2 {
        return Ok((psr, None, None));
    }
    let var = sr_var_ann_ticks(&[]).map_err(|_| PmSimError::Overflow)?;
    let prob = deflated_sharpe(annual, n_trials, var, days_t, skew, kurt)
        .map_err(|_| PmSimError::Overflow)?;
    let hurdle =
        dsr_hurdle_sr_ann(n_trials, var, days_t, skew, kurt).map_err(|_| PmSimError::Overflow)?;
    Ok((psr, prob, hurdle))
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
