//! Canonical economic asset cluster and portfolio cap-group taxonomy.
//!
//! Single source of truth shared across `parangsae-signals`, `parangsae-strategies`,
//! `parangsae-risk`, `parangsae-backtest`, `parangsae-backtestkit`, and `parangsae-eval`.

use std::fmt;

use crate::tradfi_session::TradFiSchedule;

/// Economic cluster classification for multi-asset instruments.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub enum AssetCluster {
    UsEquityBeta,
    CryptoProxy,
    PreciousMetals,
    Energy,
    BroadIndex,
    LeveragedEtf,
}

impl AssetCluster {
    /// The five risk-budgeted clusters configured in `MultiSymbolRiskConfig`.
    pub const RISK_CLUSTERS: [Self; 5] = [
        Self::UsEquityBeta,
        Self::CryptoProxy,
        Self::PreciousMetals,
        Self::Energy,
        Self::BroadIndex,
    ];

    /// Default trading session schedule for instruments in this cluster.
    pub const fn default_schedule(self) -> TradFiSchedule {
        match self {
            Self::PreciousMetals | Self::Energy => TradFiSchedule::MetalsCommodities24x5,
            Self::UsEquityBeta | Self::CryptoProxy | Self::BroadIndex | Self::LeveragedEtf => {
                TradFiSchedule::UsEquityEtf
            }
        }
    }

    pub const fn is_metals_or_energy(self) -> bool {
        matches!(self, Self::PreciousMetals | Self::Energy)
    }

    pub const fn is_equity_or_index(self) -> bool {
        matches!(
            self,
            Self::UsEquityBeta | Self::CryptoProxy | Self::BroadIndex | Self::LeveragedEtf
        )
    }

    pub const fn is_leveraged_etf(self) -> bool {
        matches!(self, Self::LeveragedEtf)
    }

    /// Maps a cluster onto the five risk-budgeted buckets.
    ///
    /// `LeveragedEtf` is unconditionally vetoed to `0` by signal rules; for
    /// structural risk-map accounting it sits inside `UsEquityBeta`.
    pub const fn risk_bucket(self) -> Self {
        match self {
            Self::LeveragedEtf => Self::UsEquityBeta,
            other => other,
        }
    }

    /// Maps a cluster to its disjoint portfolio concentration cap sleeve.
    pub const fn cap_group(self) -> CapGroup {
        match self {
            Self::CryptoProxy => CapGroup::CryptoProxy,
            Self::UsEquityBeta | Self::LeveragedEtf => CapGroup::UsEquityBeta,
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
            Self::LeveragedEtf => write!(f, "leveraged_etf"),
        }
    }
}

/// Disjoint portfolio cap sleeves enforced by portfolio allocation.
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

impl fmt::Display for CapGroup {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::CryptoProxy => write!(f, "crypto_proxy"),
            Self::UsEquityBeta => write!(f, "us_equity_beta"),
            Self::Commodities => write!(f, "commodities"),
            Self::BroadIndex => write!(f, "broad_index"),
        }
    }
}
