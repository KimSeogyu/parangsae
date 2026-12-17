//! Family 3 (`FundingBasisCarry`, IDs `80..=107` excluding `95` which uses `CrossSectionalRank`):
//! `FundingCarryNormalized` (3A: `80..=87`), `ActiveFundingZ` (3B: `88..=94`),
//! `BasisPremiumImpulse` (3C: `96..=107`).

use libm::{fabs, tanh};
use parangsae_core::{AbstainReason, TradFiSession};

use crate::kernels::{sign_nonzero, RawAlpha, EPS};
use crate::slab::FeatureSlab;

/// IDs `80..=87` (`variant 0..=7`): Cadence-normalized annualized regular funding carry.
pub(crate) fn eval_funding_carry_normalized(slab: &FeatureSlab, variant: u8) -> RawAlpha {
    if !slab.has_funding_feed {
        return RawAlpha::Abstain(AbstainReason::NoFundingFeed);
    }
    if slab.session == TradFiSession::SpecialDividendWindow || slab.has_special_dividend_funding {
        return RawAlpha::Abstain(AbstainReason::SpecialDividendMasked);
    }
    // fund_ann indices: [24h=0, 72h=1, 7d=2, 14d=3, 30d=4]
    match variant {
        0 => level_carry(slab.fund_ann[0], 0.04, 0.15),
        1 => level_carry(slab.fund_ann[1], 0.04, 0.12),
        2 => level_carry(slab.fund_ann[2], 0.03, 0.10),
        3 => level_carry(slab.fund_ann[3], 0.03, 0.08),
        // ID 84: slope (24h - 7d) / 10%, contrarian
        4 => {
            let (Some(f24), Some(f7)) = (slab.fund_ann[0], slab.fund_ann[2]) else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !f24.is_finite() || !f7.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            RawAlpha::Score(-tanh((f24 - f7) / 0.10))
        }
        // ID 85: slope (72h - 30d) / 10%, contrarian
        5 => {
            let (Some(f72), Some(f30)) = (slab.fund_ann[1], slab.fund_ann[4]) else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !f72.is_finite() || !f30.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            RawAlpha::Score(-tanh((f72 - f30) / 0.10))
        }
        // ID 86: strict-negative streak ignoring 0.00% plateaus -> bullish carry score
        6 => {
            if slab.fund_active_count == 0 {
                return RawAlpha::Abstain(AbstainReason::InsufficientActiveFunding);
            }
            let streak = f64::from(slab.fund_strict_neg_streak);
            RawAlpha::Score(tanh(streak / 6.0))
        }
        // ID 87: under-crowded trend confirm (price trend aligned with non-crowded funding)
        7 => {
            let (Some(r5), Some(f72)) = (slab.ret_d1[2], slab.fund_ann[1]) else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !r5.is_finite() || !f72.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            // Positive when price rises while funding is negative/low, or price falls while funding is positive.
            let dir = sign_nonzero(r5);
            let crowding = dir * f72;
            let relief = (-crowding / 0.12).max(0.0);
            RawAlpha::Score(dir * tanh(relief))
        }
        _ => RawAlpha::Abstain(AbstainReason::InvalidFeature),
    }
}

/// IDs `88..=94` (`variant 0..=6`): Active-only non-zero funding z-scores & density.
pub(crate) fn eval_active_funding_z(slab: &FeatureSlab, variant: u8) -> RawAlpha {
    if !slab.has_funding_feed {
        return RawAlpha::Abstain(AbstainReason::NoFundingFeed);
    }
    if slab.session == TradFiSession::SpecialDividendWindow || slab.has_special_dividend_funding {
        return RawAlpha::Abstain(AbstainReason::SpecialDividendMasked);
    }
    match variant {
        0 => z_fade(slab.fund_active_z[0], 2.5),
        1 => z_fade(slab.fund_active_z[1], 2.5),
        2 => z_fade(slab.fund_active_z[2], 2.5),
        3 => z_fade(slab.fund_active_ema3_z30, 2.0),
        // ID 92: pct rank over 60 active, contrarian
        4 => {
            let Some(rk) = slab.fund_active_pct_rank_60 else {
                return RawAlpha::Abstain(AbstainReason::InsufficientActiveFunding);
            };
            if !rk.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            RawAlpha::Score(-(2.0 * rk - 1.0).clamp(-1.0, 1.0))
        }
        // ID 93: extreme |z30| > 1.75 threshold fade
        5 => {
            let Some(z) = slab.fund_active_z[1] else {
                return RawAlpha::Abstain(AbstainReason::InsufficientActiveFunding);
            };
            if !z.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            if fabs(z) <= 1.75 {
                RawAlpha::Score(0.0)
            } else {
                let excess = sign_nonzero(z) * (fabs(z) - 1.75);
                RawAlpha::Score(-tanh(excess / 1.5))
            }
        }
        // ID 94: non-zero density 7d signed contrarian
        6 => {
            let Some(d) = slab.fund_nonzero_density_7d else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !d.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            RawAlpha::Score((-d).clamp(-1.0, 1.0))
        }
        _ => RawAlpha::Abstain(AbstainReason::InvalidFeature),
    }
}

/// IDs `96..=107` (`variant 0..=11`): Mark-index basis, mark-last divergence, spot-perp basis.
pub(crate) fn eval_basis_premium_impulse(slab: &FeatureSlab, variant: u8) -> RawAlpha {
    if variant == 11 && !slab.has_spot_pair {
        return RawAlpha::Abstain(AbstainReason::NoSpotPair);
    }
    if !slab.has_basis_feed {
        return RawAlpha::Abstain(AbstainReason::NoFundingFeed);
    }
    if slab.session == TradFiSession::SpecialDividendWindow || slab.has_special_dividend_funding {
        return RawAlpha::Abstain(AbstainReason::SpecialDividendMasked);
    }
    if !slab.session.is_tradeable() {
        return RawAlpha::Abstain(AbstainReason::SessionClosed);
    }
    match variant {
        0 => basis_z_fade(slab.basis_z[0], 2.5),
        1 => basis_z_fade(slab.basis_z[1], 2.5),
        2 => basis_z_fade(slab.basis_z[2], 2.5),
        3 => basis_z_fade(slab.basis_impulse_1h_24h, 2.5),
        4 => basis_z_fade(slab.basis_impulse_4h_7d, 2.5),
        // ID 101: mark_last_div_1h: -(last-mark)/atr14_h1
        5 => {
            let (Some(div_bps), Some(atr_h1), Some(c_h1)) =
                (slab.mark_last_div_bps, slab.atr_h1_14, slab.close_h1)
            else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !div_bps.is_finite()
                || !atr_h1.is_finite()
                || !c_h1.is_finite()
                || atr_h1 <= EPS
                || c_h1 <= EPS
            {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            let atr_bps = (atr_h1 / c_h1) * 10_000.0;
            if atr_bps <= EPS {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            RawAlpha::Score(-tanh((div_bps / atr_bps) / 1.5))
        }
        // ID 102: mark_last_div_z24
        6 => basis_z_fade(slab.mark_last_div_z24, 2.5),
        // ID 103: basis_carry_ann_72h (basis_ann - f_ann, contrarian)
        7 => {
            let (Some(b72_bps), Some(f72)) = (slab.basis_bps_72h, slab.fund_ann[1]) else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !b72_bps.is_finite() || !f72.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            let basis_ann = (b72_bps / 10_000.0) * (365.0 / 3.0);
            RawAlpha::Score(-tanh((basis_ann - f72) / 0.20))
        }
        // ID 104: premium_ema_cross_6_24_h1
        8 => basis_z_fade(slab.premium_ema_cross_6_24, 2.0),
        // ID 105: premium_extreme_band_h1 (|b| > max(25bp, 2*sd), clears 22.6bp RT)
        9 => {
            let (Some(b1h), Some(sd7)) = (slab.basis_bps_1h, slab.basis_sd_7d_bps) else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !b1h.is_finite() || !sd7.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            let band = 25.0_f64.max(2.0 * sd7);
            if fabs(b1h) <= band {
                RawAlpha::Score(0.0)
            } else {
                let excess = sign_nonzero(b1h) * (fabs(b1h) - band);
                RawAlpha::Score(-tanh(excess / band.max(10.0)))
            }
        }
        // ID 106: basis_vol_adj_carry_d1 (-basis_24h / gk_20)
        10 => {
            let (Some(b24_bps), Some(gk20)) = (slab.basis_bps_24h, slab.gk_d1[2]) else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !b24_bps.is_finite() || !gk20.is_finite() || gk20 <= EPS {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            let b_frac = b24_bps / 10_000.0;
            RawAlpha::Score(-tanh((b_frac / gk20) / 1.5))
        }
        // ID 107: spot_perp_basis_z24 (matched *BUSDT spot pair only)
        11 => {
            let Some(z) = slab.spot_perp_basis_z24 else {
                return RawAlpha::Abstain(AbstainReason::NoSpotPair);
            };
            if !z.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            RawAlpha::Score(-tanh(z / 2.5))
        }
        _ => RawAlpha::Abstain(AbstainReason::InvalidFeature),
    }
}

fn level_carry(ann: Option<f64>, threshold: f64, scale: f64) -> RawAlpha {
    let Some(f) = ann else {
        return RawAlpha::Abstain(AbstainReason::Warmup);
    };
    if !f.is_finite() {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    if fabs(f) < threshold {
        RawAlpha::Score(0.0)
    } else {
        let excess = sign_nonzero(f) * (fabs(f) - threshold);
        RawAlpha::Score(-tanh(excess / scale))
    }
}

fn z_fade(z_opt: Option<f64>, scale: f64) -> RawAlpha {
    let Some(z) = z_opt else {
        return RawAlpha::Abstain(AbstainReason::InsufficientActiveFunding);
    };
    if !z.is_finite() {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    RawAlpha::Score(-tanh(z / scale))
}

fn basis_z_fade(z_opt: Option<f64>, scale: f64) -> RawAlpha {
    let Some(z) = z_opt else {
        return RawAlpha::Abstain(AbstainReason::Warmup);
    };
    if !z.is_finite() {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    RawAlpha::Score(-tanh(z / scale))
}
