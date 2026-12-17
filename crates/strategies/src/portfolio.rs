//! Pure fixed-point (`i128`) portfolio-level factor cap allocator.
//!
//! Enforces per-cluster gross and net exposure bounds (`CryptoProxy <= 25%`,
//! `UsEquityBeta <= 40%`, `Commodities <= 40%`) plus total portfolio gross cap
//! using conservative toward-zero integer truncation so correlated sleeves
//! never breach concentration limits.

use std::fmt;

use parangsae_core::{DecisionTime, Symbol, BPS_SCALE, SIGNAL_SCORE_SCALE};

use crate::decision::{StrategyDecision, StrategyError};

const BPS_I128: i128 = BPS_SCALE as i128;

/// Factor sleeve classification for Binance TradFi instruments.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub enum AssetCluster {
    UsEquityBeta,
    CryptoProxy,
    PreciousMetals,
    Energy,
    BroadIndex,
}

impl AssetCluster {
    /// Map an [`AssetCluster`] to its disjoint risk-cap group.
    ///
    /// `PreciousMetals` and `Energy` share the combined `Commodities` cap (`<= 40%`).
    pub const fn cap_group(self) -> CapGroup {
        match self {
            Self::CryptoProxy => CapGroup::CryptoProxy,
            Self::UsEquityBeta => CapGroup::UsEquityBeta,
            Self::PreciousMetals | Self::Energy => CapGroup::Commodities,
            Self::BroadIndex => CapGroup::BroadIndex,
        }
    }
}

impl fmt::Display for AssetCluster {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::UsEquityBeta => write!(f, "us_equity_beta"),
            Self::CryptoProxy => write!(f, "crypto_proxy"),
            Self::PreciousMetals => write!(f, "precious_metals"),
            Self::Energy => write!(f, "energy"),
            Self::BroadIndex => write!(f, "broad_index"),
        }
    }
}

/// Disjoint portfolio cap sleeves enforced by [`allocate_portfolio`].
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub enum CapGroup {
    CryptoProxy,
    UsEquityBeta,
    Commodities,
    BroadIndex,
}

impl CapGroup {
    pub const ALL: [Self; 4] = [
        Self::CryptoProxy,
        Self::UsEquityBeta,
        Self::Commodities,
        Self::BroadIndex,
    ];

    pub const fn index(self) -> usize {
        match self {
            Self::CryptoProxy => 0,
            Self::UsEquityBeta => 1,
            Self::Commodities => 2,
            Self::BroadIndex => 3,
        }
    }
}

/// Validated pure-integer portfolio gross and per-cluster concentration caps.
///
/// There is no silent `Default` implementation. Construct via
/// [`PortfolioCapConfig::tradfi_v1`] or [`PortfolioCapConfig::new`].
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct PortfolioCapConfig {
    max_gross_ticks: i64,
    crypto_proxy_gross_cap_bps: u16,
    crypto_proxy_net_cap_bps: u16,
    us_equity_beta_gross_cap_bps: u16,
    us_equity_beta_net_cap_bps: u16,
    commodities_gross_cap_bps: u16,
    commodities_net_cap_bps: u16,
    broad_index_gross_cap_bps: u16,
    broad_index_net_cap_bps: u16,
}

impl PortfolioCapConfig {
    /// Pre-registered TradFi v1 cluster caps:
    /// - Total portfolio gross `<= 1.0` (`100_000_000` ticks)
    /// - `CryptoProxy <= 25%` (`2_500` bps)
    /// - `UsEquityBeta <= 40%` (`4_000` bps)
    /// - `Commodities` (`PreciousMetals` + `Energy`) `<= 40%` (`4_000` bps)
    /// - `BroadIndex <= 100%` (`10_000` bps)
    pub const fn tradfi_v1() -> Self {
        Self {
            max_gross_ticks: SIGNAL_SCORE_SCALE,
            crypto_proxy_gross_cap_bps: 2_500,
            crypto_proxy_net_cap_bps: 2_500,
            us_equity_beta_gross_cap_bps: 4_000,
            us_equity_beta_net_cap_bps: 4_000,
            commodities_gross_cap_bps: 4_000,
            commodities_net_cap_bps: 4_000,
            broad_index_gross_cap_bps: BPS_SCALE,
            broad_index_net_cap_bps: BPS_SCALE,
        }
    }

    #[allow(clippy::too_many_arguments)]
    pub fn new(
        max_gross_ticks: i64,
        crypto_proxy_gross_cap_bps: u16,
        crypto_proxy_net_cap_bps: u16,
        us_equity_beta_gross_cap_bps: u16,
        us_equity_beta_net_cap_bps: u16,
        commodities_gross_cap_bps: u16,
        commodities_net_cap_bps: u16,
        broad_index_gross_cap_bps: u16,
        broad_index_net_cap_bps: u16,
    ) -> Result<Self, StrategyError> {
        if !(1..=SIGNAL_SCORE_SCALE).contains(&max_gross_ticks) {
            return Err(StrategyError::PortfolioGrossCapOutOfRange(max_gross_ticks));
        }
        validate_cap_pair(
            "crypto_proxy",
            crypto_proxy_gross_cap_bps,
            crypto_proxy_net_cap_bps,
        )?;
        validate_cap_pair(
            "us_equity_beta",
            us_equity_beta_gross_cap_bps,
            us_equity_beta_net_cap_bps,
        )?;
        validate_cap_pair(
            "commodities",
            commodities_gross_cap_bps,
            commodities_net_cap_bps,
        )?;
        validate_cap_pair(
            "broad_index",
            broad_index_gross_cap_bps,
            broad_index_net_cap_bps,
        )?;
        Ok(Self {
            max_gross_ticks,
            crypto_proxy_gross_cap_bps,
            crypto_proxy_net_cap_bps,
            us_equity_beta_gross_cap_bps,
            us_equity_beta_net_cap_bps,
            commodities_gross_cap_bps,
            commodities_net_cap_bps,
            broad_index_gross_cap_bps,
            broad_index_net_cap_bps,
        })
    }

    pub const fn max_gross_ticks(&self) -> i64 {
        self.max_gross_ticks
    }

    pub const fn group_gross_cap_bps(&self, group: CapGroup) -> u16 {
        match group {
            CapGroup::CryptoProxy => self.crypto_proxy_gross_cap_bps,
            CapGroup::UsEquityBeta => self.us_equity_beta_gross_cap_bps,
            CapGroup::Commodities => self.commodities_gross_cap_bps,
            CapGroup::BroadIndex => self.broad_index_gross_cap_bps,
        }
    }

    pub const fn group_net_cap_bps(&self, group: CapGroup) -> u16 {
        match group {
            CapGroup::CryptoProxy => self.crypto_proxy_net_cap_bps,
            CapGroup::UsEquityBeta => self.us_equity_beta_net_cap_bps,
            CapGroup::Commodities => self.commodities_net_cap_bps,
            CapGroup::BroadIndex => self.broad_index_net_cap_bps,
        }
    }

    pub const fn group_gross_cap_ticks(&self, group: CapGroup) -> i64 {
        ((self.max_gross_ticks as i128 * self.group_gross_cap_bps(group) as i128) / BPS_I128) as i64
    }

    pub const fn group_net_cap_ticks(&self, group: CapGroup) -> i64 {
        ((self.max_gross_ticks as i128 * self.group_net_cap_bps(group) as i128) / BPS_I128) as i64
    }
}

fn validate_cap_pair(
    field: &'static str,
    gross_bps: u16,
    net_bps: u16,
) -> Result<(), StrategyError> {
    if gross_bps > BPS_SCALE {
        return Err(StrategyError::PortfolioClusterCapOutOfRange {
            field,
            bps: gross_bps,
        });
    }
    if net_bps > BPS_SCALE {
        return Err(StrategyError::PortfolioClusterCapOutOfRange {
            field,
            bps: net_bps,
        });
    }
    if net_bps > gross_bps {
        return Err(StrategyError::PortfolioNetExceedsGross {
            field,
            net_bps,
            gross_bps,
        });
    }
    Ok(())
}

/// Per-symbol input passed into [`allocate_portfolio`].
#[derive(Clone, Copy, Debug)]
pub struct SymbolDecisionInput<'a> {
    pub symbol: &'a Symbol,
    pub cluster: AssetCluster,
    pub decision: &'a StrategyDecision,
}

/// Allocated per-symbol target after cluster and portfolio gross/net caps.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct AllocatedTarget {
    pub symbol: Symbol,
    pub cluster: AssetCluster,
    pub decision_key: [u8; 32],
    pub raw_target_ticks: i64,
    pub allocated_target_ticks: i64,
    pub scaled: bool,
}

/// Post-allocation gross/net exposure summary for one [`CapGroup`].
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct ClusterExposure {
    pub gross_ticks: i64,
    pub net_ticks: i64,
    pub gross_cap_ticks: i64,
    pub net_cap_ticks: i64,
    pub was_capped: bool,
}

/// Canonical portfolio allocation emitted by [`allocate_portfolio`].
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PortfolioAllocation {
    pub decision_ts: Option<DecisionTime>,
    pub targets: Vec<AllocatedTarget>,
    pub total_gross_ticks: i64,
    pub total_net_ticks: i64,
    pub max_gross_ticks: i64,
    pub total_gross_was_capped: bool,
    pub crypto_proxy: ClusterExposure,
    pub us_equity_beta: ClusterExposure,
    pub commodities: ClusterExposure,
    pub broad_index: ClusterExposure,
}

impl PortfolioAllocation {
    pub const fn exposure_for(&self, group: CapGroup) -> ClusterExposure {
        match group {
            CapGroup::CryptoProxy => self.crypto_proxy,
            CapGroup::UsEquityBeta => self.us_equity_beta,
            CapGroup::Commodities => self.commodities,
            CapGroup::BroadIndex => self.broad_index,
        }
    }
}

/// Enforce per-cluster gross/net caps and portfolio-wide gross cap across per-symbol
/// [`StrategyDecision`]s using pure `i128` proportional scaling with toward-zero truncation.
///
/// Output targets are sorted canonically by [`Symbol`] so allocation is strictly
/// permutation-invariant with respect to input slice order.
pub fn allocate_portfolio(
    inputs: &[SymbolDecisionInput<'_>],
    config: &PortfolioCapConfig,
) -> Result<PortfolioAllocation, StrategyError> {
    if inputs.is_empty() {
        return Ok(PortfolioAllocation {
            decision_ts: None,
            targets: Vec::new(),
            total_gross_ticks: 0,
            total_net_ticks: 0,
            max_gross_ticks: config.max_gross_ticks(),
            total_gross_was_capped: false,
            crypto_proxy: empty_exposure(config, CapGroup::CryptoProxy),
            us_equity_beta: empty_exposure(config, CapGroup::UsEquityBeta),
            commodities: empty_exposure(config, CapGroup::Commodities),
            broad_index: empty_exposure(config, CapGroup::BroadIndex),
        });
    }

    let expected_ts = inputs[0].decision.decision_ts();
    let mut rows: Vec<(Symbol, AssetCluster, [u8; 32], i64)> = Vec::with_capacity(inputs.len());
    for item in inputs {
        let found_ts = item.decision.decision_ts();
        if found_ts != expected_ts {
            return Err(StrategyError::PortfolioTimestampMismatch {
                expected: expected_ts,
                found: found_ts,
            });
        }
        rows.push((
            item.symbol.clone(),
            item.cluster,
            item.decision.decision_key(),
            item.decision.target_ticks(),
        ));
    }

    // Canonical symbol ordering guarantees permutation invariance and duplicate detection.
    rows.sort_by(|a, b| a.0.cmp(&b.0));
    for pair in rows.windows(2) {
        if pair[0].0 == pair[1].0 {
            return Err(StrategyError::DuplicatePortfolioSymbol);
        }
    }

    let mut weights: Vec<i128> = rows.iter().map(|r| i128::from(r.3)).collect();
    let mut group_indices: [Vec<usize>; 4] = [Vec::new(), Vec::new(), Vec::new(), Vec::new()];
    for (idx, row) in rows.iter().enumerate() {
        group_indices[row.1.cap_group().index()].push(idx);
    }

    let mut group_was_capped = [false; 4];

    // Stage A & B: Per-group gross cap, then per-group net cap.
    for group in CapGroup::ALL {
        let g = group.index();
        let gross_cap = i128::from(config.group_gross_cap_ticks(group));
        let net_cap = i128::from(config.group_net_cap_ticks(group));
        if enforce_group_gross_cap(&mut weights, &group_indices[g], gross_cap)? {
            group_was_capped[g] = true;
        }
        if enforce_group_net_cap(&mut weights, &group_indices[g], net_cap)? {
            group_was_capped[g] = true;
        }
    }

    // Stage C: Portfolio-wide gross cap (conservative 0-direction truncation).
    let max_gross = i128::from(config.max_gross_ticks());
    let mut total_gross_pre: i128 = 0;
    for &w in &weights {
        total_gross_pre = total_gross_pre
            .checked_add(w.abs())
            .ok_or(StrategyError::ArithmeticOverflow)?;
    }
    let mut total_gross_was_capped = false;
    if total_gross_pre > max_gross {
        total_gross_was_capped = true;
        for w in &mut weights {
            *w = w
                .checked_mul(max_gross)
                .ok_or(StrategyError::ArithmeticOverflow)?
                / total_gross_pre;
        }
        // Stage D: If any group has net_cap < gross_cap, re-check net cap after global
        // truncation (only shrinks magnitudes toward zero, preserving all gross bounds).
        for group in CapGroup::ALL {
            let g = group.index();
            let net_cap = i128::from(config.group_net_cap_ticks(group));
            let gross_cap = i128::from(config.group_gross_cap_ticks(group));
            if net_cap < gross_cap
                && enforce_group_net_cap(&mut weights, &group_indices[g], net_cap)?
            {
                group_was_capped[g] = true;
            }
        }
    }

    let mut targets = Vec::with_capacity(rows.len());
    let mut total_gross: i128 = 0;
    let mut total_net: i128 = 0;
    let mut group_gross = [0_i128; 4];
    let mut group_net = [0_i128; 4];

    for ((symbol, cluster, decision_key, raw_target_ticks), w) in rows.into_iter().zip(weights) {
        let allocated_target_ticks =
            i64::try_from(w).map_err(|_| StrategyError::ArithmeticOverflow)?;
        let g = cluster.cap_group().index();
        group_gross[g] = group_gross[g]
            .checked_add(w.abs())
            .ok_or(StrategyError::ArithmeticOverflow)?;
        group_net[g] = group_net[g]
            .checked_add(w)
            .ok_or(StrategyError::ArithmeticOverflow)?;
        total_gross = total_gross
            .checked_add(w.abs())
            .ok_or(StrategyError::ArithmeticOverflow)?;
        total_net = total_net
            .checked_add(w)
            .ok_or(StrategyError::ArithmeticOverflow)?;
        targets.push(AllocatedTarget {
            symbol,
            cluster,
            decision_key,
            raw_target_ticks,
            allocated_target_ticks,
            scaled: allocated_target_ticks != raw_target_ticks,
        });
    }

    let build_exposure = |group: CapGroup| -> Result<ClusterExposure, StrategyError> {
        let g = group.index();
        Ok(ClusterExposure {
            gross_ticks: i64::try_from(group_gross[g])
                .map_err(|_| StrategyError::ArithmeticOverflow)?,
            net_ticks: i64::try_from(group_net[g])
                .map_err(|_| StrategyError::ArithmeticOverflow)?,
            gross_cap_ticks: config.group_gross_cap_ticks(group),
            net_cap_ticks: config.group_net_cap_ticks(group),
            was_capped: group_was_capped[g],
        })
    };

    Ok(PortfolioAllocation {
        decision_ts: Some(expected_ts),
        targets,
        total_gross_ticks: i64::try_from(total_gross)
            .map_err(|_| StrategyError::ArithmeticOverflow)?,
        total_net_ticks: i64::try_from(total_net).map_err(|_| StrategyError::ArithmeticOverflow)?,
        max_gross_ticks: config.max_gross_ticks(),
        total_gross_was_capped,
        crypto_proxy: build_exposure(CapGroup::CryptoProxy)?,
        us_equity_beta: build_exposure(CapGroup::UsEquityBeta)?,
        commodities: build_exposure(CapGroup::Commodities)?,
        broad_index: build_exposure(CapGroup::BroadIndex)?,
    })
}

fn empty_exposure(config: &PortfolioCapConfig, group: CapGroup) -> ClusterExposure {
    ClusterExposure {
        gross_ticks: 0,
        net_ticks: 0,
        gross_cap_ticks: config.group_gross_cap_ticks(group),
        net_cap_ticks: config.group_net_cap_ticks(group),
        was_capped: false,
    }
}

fn enforce_group_gross_cap(
    weights: &mut [i128],
    indices: &[usize],
    gross_cap: i128,
) -> Result<bool, StrategyError> {
    let mut gross: i128 = 0;
    for &idx in indices {
        gross = gross
            .checked_add(weights[idx].abs())
            .ok_or(StrategyError::ArithmeticOverflow)?;
    }
    if gross <= gross_cap {
        return Ok(false);
    }
    if gross_cap == 0 {
        for &idx in indices {
            weights[idx] = 0;
        }
        return Ok(true);
    }
    for &idx in indices {
        weights[idx] = weights[idx]
            .checked_mul(gross_cap)
            .ok_or(StrategyError::ArithmeticOverflow)?
            / gross;
    }
    Ok(true)
}

fn enforce_group_net_cap(
    weights: &mut [i128],
    indices: &[usize],
    net_cap: i128,
) -> Result<bool, StrategyError> {
    let (mut pos_sum, mut neg_sum) = signed_sums(weights, indices)?;
    let mut net = pos_sum - neg_sum;
    if net.abs() <= net_cap {
        return Ok(false);
    }

    // Proportional dominant-side scaling toward zero (at most two passes for tiny-cap overshoot).
    for _ in 0..2 {
        let dom_sign = net.signum();
        let (dom_sum, minor_sum) = if dom_sign > 0 {
            (pos_sum, neg_sum)
        } else {
            (neg_sum, pos_sum)
        };
        let target_dom = minor_sum
            .checked_add(net_cap)
            .ok_or(StrategyError::ArithmeticOverflow)?;
        if dom_sum > 0 && target_dom < dom_sum {
            for &idx in indices {
                if weights[idx].signum() == dom_sign {
                    weights[idx] = weights[idx]
                        .checked_mul(target_dom)
                        .ok_or(StrategyError::ArithmeticOverflow)?
                        / dom_sum;
                }
            }
        }
        (pos_sum, neg_sum) = signed_sums(weights, indices)?;
        net = pos_sum - neg_sum;
        if net.abs() <= net_cap {
            return Ok(true);
        }
    }

    // Deterministic 1-tick residual trim (only reachable when net_cap < indices.len()).
    let dom_sign = net.signum();
    let mut remaining = net.abs() - net_cap;
    while remaining > 0 {
        let mut progressed = false;
        for &idx in indices {
            if remaining == 0 {
                break;
            }
            if weights[idx].signum() == dom_sign {
                weights[idx] -= dom_sign;
                remaining -= 1;
                progressed = true;
            }
        }
        if !progressed {
            break;
        }
    }
    Ok(true)
}

fn signed_sums(weights: &[i128], indices: &[usize]) -> Result<(i128, i128), StrategyError> {
    let mut pos: i128 = 0;
    let mut neg: i128 = 0;
    for &idx in indices {
        let w = weights[idx];
        if w > 0 {
            pos = pos
                .checked_add(w)
                .ok_or(StrategyError::ArithmeticOverflow)?;
        } else if w < 0 {
            neg = neg
                .checked_add(w.abs())
                .ok_or(StrategyError::ArithmeticOverflow)?;
        }
    }
    Ok((pos, neg))
}

#[cfg(kani)]
mod proofs {
    use super::*;
    use parangsae_core::{BarInterval, MarketRegime, TradFiSession, UtcMicros};

    #[kani::proof]
    #[kani::unwind(24)]
    fn kani_portfolio_cluster_caps_never_exceeded() {
        let t0: i64 = kani::any();
        let t1: i64 = kani::any();
        let t2: i64 = kani::any();
        let t3: i64 = kani::any();
        let t4: i64 = kani::any();
        let t5: i64 = kani::any();
        kani::assume((-SIGNAL_SCORE_SCALE..=SIGNAL_SCORE_SCALE).contains(&t0));
        kani::assume((-SIGNAL_SCORE_SCALE..=SIGNAL_SCORE_SCALE).contains(&t1));
        kani::assume((-SIGNAL_SCORE_SCALE..=SIGNAL_SCORE_SCALE).contains(&t2));
        kani::assume((-SIGNAL_SCORE_SCALE..=SIGNAL_SCORE_SCALE).contains(&t3));
        kani::assume((-SIGNAL_SCORE_SCALE..=SIGNAL_SCORE_SCALE).contains(&t4));
        kani::assume((-SIGNAL_SCORE_SCALE..=SIGNAL_SCORE_SCALE).contains(&t5));

        let d_ts = DecisionTime::from_micros(UtcMicros::from_micros(3_600_000_000));
        let close_ts = UtcMicros::from_micros(3_599_999_000);
        let cfg = PortfolioCapConfig::tradfi_v1();

        let mk_dec = |raw: i64| -> StrategyDecision {
            let attr = crate::decision::DecisionAttribution {
                family_scores: [None; 7],
                family_active_counts: [0; 7],
                total_active_votes: 0,
                total_abstain_votes: 0,
                active_family_count: 0,
                active_weighted_families: 0,
                agreement_bps: BPS_SCALE,
                dampen_bps: BPS_SCALE,
                vol_scale_bps: BPS_SCALE,
                veto_signal_ids: Vec::new(),
                veto_reasons: Vec::new(),
                raw_target_ticks: raw,
                candidate_target_ticks: raw,
                final_target_ticks: raw,
                transition: crate::decision::TransitionKind::Enter,
                flat_reason: None,
            };
            StrategyDecision::new(
                [0u8; 32],
                d_ts,
                close_ts,
                BarInterval::H1,
                TradFiSession::RthLiquid,
                MarketRegime::TrendingLowVol,
                raw,
                raw != 0,
                attr,
            )
            .expect("valid decision")
        };

        let s0 = Symbol::new("COINUSDT").expect("s0");
        let s1 = Symbol::new("MSTRUSDT").expect("s1");
        let s2 = Symbol::new("NVDAUSDT").expect("s2");
        let s3 = Symbol::new("XAUUSDT").expect("s3");
        let s4 = Symbol::new("CLUSDT").expect("s4");
        let s5 = Symbol::new("SPYUSDT").expect("s5");

        let d0 = mk_dec(t0);
        let d1 = mk_dec(t1);
        let d2 = mk_dec(t2);
        let d3 = mk_dec(t3);
        let d4 = mk_dec(t4);
        let d5 = mk_dec(t5);

        let inputs = [
            SymbolDecisionInput {
                symbol: &s0,
                cluster: AssetCluster::CryptoProxy,
                decision: &d0,
            },
            SymbolDecisionInput {
                symbol: &s1,
                cluster: AssetCluster::CryptoProxy,
                decision: &d1,
            },
            SymbolDecisionInput {
                symbol: &s2,
                cluster: AssetCluster::UsEquityBeta,
                decision: &d2,
            },
            SymbolDecisionInput {
                symbol: &s3,
                cluster: AssetCluster::PreciousMetals,
                decision: &d3,
            },
            SymbolDecisionInput {
                symbol: &s4,
                cluster: AssetCluster::Energy,
                decision: &d4,
            },
            SymbolDecisionInput {
                symbol: &s5,
                cluster: AssetCluster::BroadIndex,
                decision: &d5,
            },
        ];

        let alloc = allocate_portfolio(&inputs, &cfg).expect("allocate_portfolio");
        assert!(alloc.total_gross_ticks <= alloc.max_gross_ticks);
        assert!(alloc.crypto_proxy.gross_ticks <= alloc.crypto_proxy.gross_cap_ticks);
        assert!(alloc.crypto_proxy.net_ticks.abs() <= alloc.crypto_proxy.net_cap_ticks);
        assert!(alloc.us_equity_beta.gross_ticks <= alloc.us_equity_beta.gross_cap_ticks);
        assert!(alloc.us_equity_beta.net_ticks.abs() <= alloc.us_equity_beta.net_cap_ticks);
        assert!(alloc.commodities.gross_ticks <= alloc.commodities.gross_cap_ticks);
        assert!(alloc.commodities.net_ticks.abs() <= alloc.commodities.net_cap_ticks);
        assert!(alloc.broad_index.gross_ticks <= alloc.broad_index.gross_cap_ticks);
        assert!(alloc.broad_index.net_ticks.abs() <= alloc.broad_index.net_cap_ticks);
        for target in &alloc.targets {
            assert!(target.allocated_target_ticks.abs() <= target.raw_target_ticks.abs());
            assert!(
                target.allocated_target_ticks == 0
                    || target.allocated_target_ticks.signum() == target.raw_target_ticks.signum()
            );
        }
    }
}
