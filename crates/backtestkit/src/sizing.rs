use std::collections::BTreeMap;

use parangsae_core::{checked_isqrt_i128, AssetCluster, CapGroup, Symbol, BPS_I128};

use crate::types::BacktestError;

/// Causal lag-1 volatility targeting configuration in integer basis points.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct CausalVolTargetConfig {
    pub target_annual_vol_bps: u32,
    /// Low-volatility floor preventing leverage pinning during calm regimes.
    pub min_realized_vol_bps: u32,
    pub max_leverage_bps: u32,
    pub annual_factor: u32,
}

/// Computes integer causal volatility-targeted weight in bps using strictly
/// `lag1_returns_bps` (caller passes returns strictly up to `t - 1`).
pub fn causal_vol_target_weight_bps(
    cfg: CausalVolTargetConfig,
    lag1_returns_bps: &[i64],
) -> Result<u32, BacktestError> {
    if cfg.annual_factor == 0 || cfg.min_realized_vol_bps == 0 {
        return Err(BacktestError::InvalidConfig("zero vol-target divisor"));
    }
    let n = lag1_returns_bps.len();
    if n < 2 {
        return u32::try_from(BPS_I128.min(i128::from(cfg.max_leverage_bps)))
            .map_err(|_| BacktestError::ArithmeticOverflow);
    }
    let n_i = i128::try_from(n).map_err(|_| BacktestError::ArithmeticOverflow)?;
    let mut sum: i128 = 0;
    for &r in lag1_returns_bps {
        sum = sum
            .checked_add(i128::from(r))
            .ok_or(BacktestError::ArithmeticOverflow)?;
    }
    let mean = sum / n_i;
    let mut ss: i128 = 0;
    for &r in lag1_returns_bps {
        let d = i128::from(r) - mean;
        ss = ss
            .checked_add(d.checked_mul(d).ok_or(BacktestError::ArithmeticOverflow)?)
            .ok_or(BacktestError::ArithmeticOverflow)?;
    }
    // Sample variance (n - 1), annualized: var_ann = ss * annual_factor / (n - 1)
    let ann_var = ss
        .checked_mul(i128::from(cfg.annual_factor))
        .ok_or(BacktestError::ArithmeticOverflow)?
        / (n_i - 1);
    let ann_vol_bps = checked_isqrt_i128(ann_var.max(0))
        .ok_or(BacktestError::ArithmeticOverflow)?
        .max(i128::from(cfg.min_realized_vol_bps));
    let raw_w = i128::from(cfg.target_annual_vol_bps)
        .checked_mul(BPS_I128)
        .ok_or(BacktestError::ArithmeticOverflow)?
        / ann_vol_bps;
    let capped = raw_w.clamp(0, i128::from(cfg.max_leverage_bps));
    u32::try_from(capped).map_err(|_| BacktestError::ArithmeticOverflow)
}

/// Portfolio gross, net, and per-sleeve cap limits in basis points.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct ClusterCapLimits {
    pub max_gross_bps: u32,
    pub max_net_bps: u32,
    pub crypto_proxy_cap_bps: u32,
    pub us_equity_beta_cap_bps: u32,
    pub commodities_cap_bps: u32,
    pub broad_index_cap_bps: u32,
}

impl ClusterCapLimits {
    pub const fn sleeve_cap(self, group: CapGroup) -> u32 {
        match group {
            CapGroup::CryptoProxy => self.crypto_proxy_cap_bps,
            CapGroup::UsEquityBeta => self.us_equity_beta_cap_bps,
            CapGroup::Commodities => self.commodities_cap_bps,
            CapGroup::BroadIndex => self.broad_index_cap_bps,
        }
    }
}

/// Applies per-sleeve gross caps, total gross cap, and net exposure cap conservatively
/// (truncating toward zero) using canonical `parangsae_core::{AssetCluster, CapGroup}`.
pub fn apply_cluster_caps(
    targets_bps: &BTreeMap<Symbol, i64>,
    clusters: &BTreeMap<Symbol, AssetCluster>,
    limits: ClusterCapLimits,
) -> Result<BTreeMap<Symbol, i64>, BacktestError> {
    let mut out = targets_bps.clone();

    // 1. Per-sleeve gross caps.
    let mut sleeve_gross = [0i128; 4];
    for (sym, &w) in &out {
        let cluster = clusters
            .get(sym)
            .ok_or_else(|| BacktestError::UnknownInstrument(sym.clone()))?;
        let idx = cluster.cap_group().index();
        sleeve_gross[idx] += i128::from(w).abs();
    }
    for (sym, w) in &mut out {
        let cluster = clusters[sym];
        let group = cluster.cap_group();
        let gross = sleeve_gross[group.index()];
        let cap = i128::from(limits.sleeve_cap(group));
        if gross > cap && gross > 0 {
            let scaled = i128::from(*w)
                .checked_mul(cap)
                .ok_or(BacktestError::ArithmeticOverflow)?
                / gross;
            *w = i64::try_from(scaled).map_err(|_| BacktestError::ArithmeticOverflow)?;
        }
    }

    // 2. Total gross cap.
    let total_gross: i128 = out.values().map(|&w| i128::from(w).abs()).sum();
    let gross_cap = i128::from(limits.max_gross_bps);
    if total_gross > gross_cap && total_gross > 0 {
        for w in out.values_mut() {
            let scaled = i128::from(*w)
                .checked_mul(gross_cap)
                .ok_or(BacktestError::ArithmeticOverflow)?
                / total_gross;
            *w = i64::try_from(scaled).map_err(|_| BacktestError::ArithmeticOverflow)?;
        }
    }

    // 3. Portfolio net cap (scale dominant side down conservatively).
    let net: i128 = out.values().map(|&w| i128::from(w)).sum();
    let net_cap = i128::from(limits.max_net_bps);
    if net.abs() > net_cap {
        let dominant_pos = net > 0;
        let dom_sum: i128 = out
            .values()
            .filter(|&&w| if dominant_pos { w > 0 } else { w < 0 })
            .map(|&w| i128::from(w).abs())
            .sum();
        let excess = net.abs() - net_cap;
        if dom_sum > 0 {
            let target_dom = (dom_sum - excess).max(0);
            for w in out.values_mut() {
                if (dominant_pos && *w > 0) || (!dominant_pos && *w < 0) {
                    let scaled = i128::from(*w) * target_dom / dom_sum;
                    *w = i64::try_from(scaled).map_err(|_| BacktestError::ArithmeticOverflow)?;
                }
            }
        }
    }

    Ok(out)
}

/// Scales weight deltas so total one-way turnover `sum(|target - current|) <= max_turnover_bps`.
pub fn apply_turnover_cap(
    current_bps: &BTreeMap<Symbol, i64>,
    target_bps: &BTreeMap<Symbol, i64>,
    max_turnover_bps: u32,
) -> Result<BTreeMap<Symbol, i64>, BacktestError> {
    let mut keys: Vec<&Symbol> = current_bps.keys().chain(target_bps.keys()).collect();
    keys.sort();
    keys.dedup();

    let mut total_delta: i128 = 0;
    for sym in &keys {
        let cur = i128::from(*current_bps.get(*sym).unwrap_or(&0));
        let tgt = i128::from(*target_bps.get(*sym).unwrap_or(&0));
        total_delta = total_delta
            .checked_add((tgt - cur).abs())
            .ok_or(BacktestError::ArithmeticOverflow)?;
    }
    let cap = i128::from(max_turnover_bps);
    if total_delta <= cap || total_delta == 0 {
        return Ok(target_bps.clone());
    }
    let mut out = BTreeMap::new();
    for sym in keys {
        let cur = i128::from(*current_bps.get(sym).unwrap_or(&0));
        let tgt = i128::from(*target_bps.get(sym).unwrap_or(&0));
        let delta = tgt - cur;
        let scaled_delta = delta
            .checked_mul(cap)
            .ok_or(BacktestError::ArithmeticOverflow)?
            / total_delta;
        let next = cur + scaled_delta;
        out.insert(
            sym.clone(),
            i64::try_from(next).map_err(|_| BacktestError::ArithmeticOverflow)?,
        );
    }
    Ok(out)
}

/// Half-Kelly + Tail-Cap sizing inputs in integer basis points.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct HalfKellyConfig {
    pub expected_excess_bps: i64,
    pub variance_bps_sq: i64,
    pub max_tail_loss_bps: u32,
    pub risk_budget_bps: u32,
    pub max_weight_bps: u32,
}

/// Computes `min(0.5 * mu / sigma^2, risk_budget / max_tail_loss, max_weight)` in bps.
pub fn half_kelly_tail_cap_bps(cfg: HalfKellyConfig) -> Result<u32, BacktestError> {
    if cfg.expected_excess_bps <= 0 || cfg.variance_bps_sq <= 0 || cfg.max_tail_loss_bps == 0 {
        return Ok(0);
    }
    // Half-Kelly weight: (mu * 10_000) / (2 * var)
    let half_kelly = i128::from(cfg.expected_excess_bps)
        .checked_mul(BPS_I128)
        .ok_or(BacktestError::ArithmeticOverflow)?
        / (2i128 * i128::from(cfg.variance_bps_sq));
    let tail_cap = i128::from(cfg.risk_budget_bps)
        .checked_mul(BPS_I128)
        .ok_or(BacktestError::ArithmeticOverflow)?
        / i128::from(cfg.max_tail_loss_bps);
    let w = half_kelly
        .min(tail_cap)
        .min(i128::from(cfg.max_weight_bps))
        .max(0);
    u32::try_from(w).map_err(|_| BacktestError::ArithmeticOverflow)
}

/// SAR (Stop-And-Restart) shadow state machine.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum SarState {
    Active,
    ShadowPaused,
}

/// Halts live risk on drawdown breach, runs shadow equity, and restarts only after recovery.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct SarShadowRestart {
    pub state: SarState,
    pub halt_dd_bps: u32,
    pub recovery_gain_bps: u32,
    pub peak_equity: i64,
    pub shadow_trough_equity: i64,
}

impl SarShadowRestart {
    pub const fn new(initial_equity: i64, halt_dd_bps: u32, recovery_gain_bps: u32) -> Self {
        Self {
            state: SarState::Active,
            halt_dd_bps,
            recovery_gain_bps,
            peak_equity: initial_equity,
            shadow_trough_equity: initial_equity,
        }
    }

    /// Updates state from the latest shadow equity curve point and returns active state.
    pub fn step(&mut self, shadow_equity: i64) -> SarState {
        match self.state {
            SarState::Active => {
                if shadow_equity > self.peak_equity {
                    self.peak_equity = shadow_equity;
                }
                if self.peak_equity > 0 && shadow_equity < self.peak_equity {
                    let dd_bps = i128::from(self.peak_equity - shadow_equity) * BPS_I128
                        / i128::from(self.peak_equity);
                    if dd_bps >= i128::from(self.halt_dd_bps) {
                        self.state = SarState::ShadowPaused;
                        self.shadow_trough_equity = shadow_equity;
                    }
                }
            }
            SarState::ShadowPaused => {
                if shadow_equity < self.shadow_trough_equity {
                    self.shadow_trough_equity = shadow_equity;
                }
                if self.shadow_trough_equity > 0 && shadow_equity > self.shadow_trough_equity {
                    let gain_bps = i128::from(shadow_equity - self.shadow_trough_equity) * BPS_I128
                        / i128::from(self.shadow_trough_equity);
                    if gain_bps >= i128::from(self.recovery_gain_bps) {
                        self.state = SarState::Active;
                        self.peak_equity = shadow_equity;
                    }
                }
            }
        }
        self.state
    }
}
