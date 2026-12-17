//! Pure fixed-point TradFi session, volatility, and efficiency-ratio regime classifier.
//!
//! Regime is a permission and risk-scaling layer. It is not an alpha claim.
//! Zero floating-point arithmetic, zero I/O, and zero unsafe code.

#![forbid(unsafe_code)]

pub mod classifier;
pub mod config;

use parangsae_core::{RegimePermission, RegimeVerdict};

pub use classifier::{classify_bundle, classify_regime, RthRegimeClassifier};
pub use config::{RegimeConfig, RegimeError};
pub use parangsae_core::{
    MarketRegime, RegimeMetrics, RegimePermission as CoreRegimePermission,
    RegimeVerdict as CoreRegimeVerdict, TradFiSession,
};

/// Binary permission bridge retained for backwards compatibility with legacy consumers.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum Permission {
    Allow,
    StandDown,
}

impl Permission {
    /// Collapse a full [`RegimeVerdict`] into binary [`Permission`].
    pub const fn from_verdict(verdict: &RegimeVerdict) -> Self {
        Self::from_regime_permission(verdict.permission())
    }

    /// Collapse a [`RegimePermission`] into binary [`Permission`].
    pub const fn from_regime_permission(permission: RegimePermission) -> Self {
        match permission {
            RegimePermission::Allow => Self::Allow,
            RegimePermission::ReduceOnly {
                max_exposure_bps: 0,
            }
            | RegimePermission::StandDown => Self::StandDown,
            RegimePermission::ReduceOnly { .. } => Self::Allow,
        }
    }

    pub const fn is_allowed(self) -> bool {
        matches!(self, Self::Allow)
    }
}

impl From<RegimePermission> for Permission {
    fn from(permission: RegimePermission) -> Self {
        Self::from_regime_permission(permission)
    }
}

impl From<&RegimeVerdict> for Permission {
    fn from(verdict: &RegimeVerdict) -> Self {
        Self::from_verdict(verdict)
    }
}
