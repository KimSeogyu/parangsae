//! Pure fixed-point TradFi regime classification configuration and errors.

use std::fmt;

use parangsae_core::{SignalContractError, BPS_SCALE};

/// Validated pure-integer parameters for TradFi session and volatility/ER regime gating.
///
/// There is intentionally no `Default` implementation. Construct via [`RegimeConfig::tradfi_v1`]
/// or [`RegimeConfig::new`].
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct RegimeConfig {
    target_rth_vol_bps: u32,
    high_vol_bps: u32,
    crisis_vol_bps: u32,
    high_vol_ratio_bps: u32,
    crisis_vol_ratio_bps: u32,
    er_mean_rev_max_bps: u16,
    crisis_vov_z_scaled: i64,
    crisis_dispersion_ratio_bps: u32,
    crisis_basis_abs_bps: u32,
    special_dividend_vol_scale_bps: u16,
    extended_hours_vol_scale_bps: u16,
    min_vol_scale_bps: u16,
}

impl RegimeConfig {
    /// Pre-registered TradFi v1 regime thresholds aligned with the 200-signal engine spec.
    ///
    /// - Target annualized RTH vol: `1_500` bps (`15%`)
    /// - Elevated RTH vol (`TrendingHighVol`): `>= 3_000` bps (`30%`) or `>= 1.35x` long vol
    /// - Stress/crisis (`StressCrisis`): RTH vol `>= 6_000` bps (`60%`), short/long `>= 2.20x`,
    ///   `vov_z >= 2.50` (`250_000_000`), dispersion `>= 3.00x`, or `|basis| >= 100` bps
    /// - Mean-reversion efficiency gate: `ER < 3_500` bps (`0.35`) strictly during `RthLiquid`
    /// - Special dividend window: zeros `FundingBasisCarry`, dampens exposure to `7_500` bps
    /// - Extended hours: keeps `10_000` bps (Rule 185 handles the `5_000` bps extended-hours dampen)
    pub const fn tradfi_v1() -> Self {
        Self {
            target_rth_vol_bps: 1_500,
            high_vol_bps: 3_000,
            crisis_vol_bps: 6_000,
            high_vol_ratio_bps: 13_500,
            crisis_vol_ratio_bps: 22_000,
            er_mean_rev_max_bps: 3_500,
            crisis_vov_z_scaled: 250_000_000,
            crisis_dispersion_ratio_bps: 30_000,
            crisis_basis_abs_bps: 100,
            special_dividend_vol_scale_bps: 7_500,
            extended_hours_vol_scale_bps: BPS_SCALE,
            min_vol_scale_bps: 500,
        }
    }

    #[allow(clippy::too_many_arguments)]
    pub fn new(
        target_rth_vol_bps: u32,
        high_vol_bps: u32,
        crisis_vol_bps: u32,
        high_vol_ratio_bps: u32,
        crisis_vol_ratio_bps: u32,
        er_mean_rev_max_bps: u16,
        crisis_vov_z_scaled: i64,
        crisis_dispersion_ratio_bps: u32,
        crisis_basis_abs_bps: u32,
        special_dividend_vol_scale_bps: u16,
        extended_hours_vol_scale_bps: u16,
        min_vol_scale_bps: u16,
    ) -> Result<Self, RegimeError> {
        if target_rth_vol_bps == 0 {
            return Err(RegimeError::InvalidConfig(
                "target_rth_vol_bps must be positive",
            ));
        }
        if high_vol_bps == 0 || high_vol_bps >= crisis_vol_bps {
            return Err(RegimeError::InvalidConfig(
                "require 0 < high_vol_bps < crisis_vol_bps",
            ));
        }
        if high_vol_ratio_bps <= u32::from(BPS_SCALE) || high_vol_ratio_bps >= crisis_vol_ratio_bps
        {
            return Err(RegimeError::InvalidConfig(
                "require 10_000 < high_vol_ratio_bps < crisis_vol_ratio_bps",
            ));
        }
        if er_mean_rev_max_bps == 0 || er_mean_rev_max_bps > BPS_SCALE {
            return Err(RegimeError::InvalidConfig(
                "er_mean_rev_max_bps must be in 1..=10_000",
            ));
        }
        if crisis_vov_z_scaled <= 0 {
            return Err(RegimeError::InvalidConfig(
                "crisis_vov_z_scaled must be positive",
            ));
        }
        if crisis_dispersion_ratio_bps <= u32::from(BPS_SCALE) {
            return Err(RegimeError::InvalidConfig(
                "crisis_dispersion_ratio_bps must exceed 10_000",
            ));
        }
        if crisis_basis_abs_bps == 0 {
            return Err(RegimeError::InvalidConfig(
                "crisis_basis_abs_bps must be positive",
            ));
        }
        if special_dividend_vol_scale_bps > BPS_SCALE {
            return Err(RegimeError::BpsOutOfRange {
                field: "special_dividend_vol_scale_bps",
                bps: special_dividend_vol_scale_bps,
            });
        }
        if extended_hours_vol_scale_bps > BPS_SCALE {
            return Err(RegimeError::BpsOutOfRange {
                field: "extended_hours_vol_scale_bps",
                bps: extended_hours_vol_scale_bps,
            });
        }
        if min_vol_scale_bps > BPS_SCALE {
            return Err(RegimeError::BpsOutOfRange {
                field: "min_vol_scale_bps",
                bps: min_vol_scale_bps,
            });
        }
        Ok(Self {
            target_rth_vol_bps,
            high_vol_bps,
            crisis_vol_bps,
            high_vol_ratio_bps,
            crisis_vol_ratio_bps,
            er_mean_rev_max_bps,
            crisis_vov_z_scaled,
            crisis_dispersion_ratio_bps,
            crisis_basis_abs_bps,
            special_dividend_vol_scale_bps,
            extended_hours_vol_scale_bps,
            min_vol_scale_bps,
        })
    }

    pub const fn target_rth_vol_bps(&self) -> u32 {
        self.target_rth_vol_bps
    }

    pub const fn high_vol_bps(&self) -> u32 {
        self.high_vol_bps
    }

    pub const fn crisis_vol_bps(&self) -> u32 {
        self.crisis_vol_bps
    }

    pub const fn high_vol_ratio_bps(&self) -> u32 {
        self.high_vol_ratio_bps
    }

    pub const fn crisis_vol_ratio_bps(&self) -> u32 {
        self.crisis_vol_ratio_bps
    }

    pub const fn er_mean_rev_max_bps(&self) -> u16 {
        self.er_mean_rev_max_bps
    }

    pub const fn crisis_vov_z_scaled(&self) -> i64 {
        self.crisis_vov_z_scaled
    }

    pub const fn crisis_dispersion_ratio_bps(&self) -> u32 {
        self.crisis_dispersion_ratio_bps
    }

    pub const fn crisis_basis_abs_bps(&self) -> u32 {
        self.crisis_basis_abs_bps
    }

    pub const fn special_dividend_vol_scale_bps(&self) -> u16 {
        self.special_dividend_vol_scale_bps
    }

    pub const fn extended_hours_vol_scale_bps(&self) -> u16 {
        self.extended_hours_vol_scale_bps
    }

    pub const fn min_vol_scale_bps(&self) -> u16 {
        self.min_vol_scale_bps
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum RegimeError {
    InvalidConfig(&'static str),
    BpsOutOfRange { field: &'static str, bps: u16 },
    InvalidEfficiencyRatio(u16),
    Contract(SignalContractError),
}

impl From<SignalContractError> for RegimeError {
    fn from(err: SignalContractError) -> Self {
        Self::Contract(err)
    }
}

impl fmt::Display for RegimeError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::InvalidConfig(msg) => write!(f, "invalid regime config: {msg}"),
            Self::BpsOutOfRange { field, bps } => {
                write!(f, "{field} value {bps} exceeds {BPS_SCALE} bps")
            }
            Self::InvalidEfficiencyRatio(bps) => {
                write!(f, "efficiency_ratio_bps {bps} exceeds {BPS_SCALE} bps")
            }
            Self::Contract(err) => write!(f, "regime contract violation: {err}"),
        }
    }
}

impl std::error::Error for RegimeError {}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn tradfi_v1_passes_all_validation_invariants() {
        let cfg = RegimeConfig::tradfi_v1();
        let rebuilt = RegimeConfig::new(
            cfg.target_rth_vol_bps(),
            cfg.high_vol_bps(),
            cfg.crisis_vol_bps(),
            cfg.high_vol_ratio_bps(),
            cfg.crisis_vol_ratio_bps(),
            cfg.er_mean_rev_max_bps(),
            cfg.crisis_vov_z_scaled(),
            cfg.crisis_dispersion_ratio_bps(),
            cfg.crisis_basis_abs_bps(),
            cfg.special_dividend_vol_scale_bps(),
            cfg.extended_hours_vol_scale_bps(),
            cfg.min_vol_scale_bps(),
        )
        .expect("tradfi_v1 must satisfy RegimeConfig::new");
        assert_eq!(cfg, rebuilt);
    }

    #[test]
    fn invalid_thresholds_are_rejected_at_boundary() {
        let c = RegimeConfig::tradfi_v1();
        assert!(RegimeConfig::new(
            0,
            c.high_vol_bps(),
            c.crisis_vol_bps(),
            c.high_vol_ratio_bps(),
            c.crisis_vol_ratio_bps(),
            c.er_mean_rev_max_bps(),
            c.crisis_vov_z_scaled(),
            c.crisis_dispersion_ratio_bps(),
            c.crisis_basis_abs_bps(),
            c.special_dividend_vol_scale_bps(),
            c.extended_hours_vol_scale_bps(),
            c.min_vol_scale_bps(),
        )
        .is_err());
        assert!(RegimeConfig::new(
            c.target_rth_vol_bps(),
            c.crisis_vol_bps(),
            c.crisis_vol_bps(),
            c.high_vol_ratio_bps(),
            c.crisis_vol_ratio_bps(),
            c.er_mean_rev_max_bps(),
            c.crisis_vov_z_scaled(),
            c.crisis_dispersion_ratio_bps(),
            c.crisis_basis_abs_bps(),
            c.special_dividend_vol_scale_bps(),
            c.extended_hours_vol_scale_bps(),
            c.min_vol_scale_bps(),
        )
        .is_err());
        assert_eq!(
            RegimeConfig::new(
                c.target_rth_vol_bps(),
                c.high_vol_bps(),
                c.crisis_vol_bps(),
                c.high_vol_ratio_bps(),
                c.crisis_vol_ratio_bps(),
                c.er_mean_rev_max_bps(),
                c.crisis_vov_z_scaled(),
                c.crisis_dispersion_ratio_bps(),
                c.crisis_basis_abs_bps(),
                BPS_SCALE + 1,
                c.extended_hours_vol_scale_bps(),
                c.min_vol_scale_bps(),
            ),
            Err(RegimeError::BpsOutOfRange {
                field: "special_dividend_vol_scale_bps",
                bps: BPS_SCALE + 1
            })
        );
    }
}
