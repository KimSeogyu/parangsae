//! Family 7 (`RuleFilter`, IDs `184..=199`):
//! Non-voting deterministic safety interlocks emitting [`RuleOutput`] ONLY.
//!
//! Any non-finite metric in a rule predicate fails closed to `RuleOutput::veto(...)`.

use libm::fabs;
use parangsae_core::{FundingCadence, RuleOutput, SignalId, TradFiSession, VetoReason};

use crate::frame::AssetCluster;
use crate::kernels::EPS;
use crate::slab::FeatureSlab;

const VISIBILITY_LAG_US: i64 = 60_000_000;

/// Evaluate one deterministic safety interlock (`SignalId(184)..=SignalId(199)`, `variant 0..=15`).
pub(crate) fn eval_rule_guard(id: SignalId, variant: u8, slab: &FeatureSlab) -> RuleOutput {
    match variant {
        // 184: rule_underlying_closed_weekend
        0 => {
            if slab.session == TradFiSession::UnderlyingClosed {
                RuleOutput::veto(id, VetoReason::UnderlyingClosed)
            } else {
                RuleOutput::pass(id)
            }
        }
        // 185: rule_extended_hours_dampen (50%)
        1 => {
            if slab.session == TradFiSession::ExtendedHours {
                dampen_or_veto(id, 5_000, VetoReason::ExtendedHoursDampen)
            } else {
                RuleOutput::pass(id)
            }
        }
        // 186: rule_pre_reopen_auction_veto
        2 => {
            if slab.session == TradFiSession::PreReopenAuction {
                RuleOutput::veto(id, VetoReason::PreReopenAuction)
            } else {
                RuleOutput::pass(id)
            }
        }
        // 187: rule_gap_shock_veto (|gap| > 3.5 * rel_atr OR |gap| > 0.08)
        3 => {
            let Some(gap) = slab.overnight_gap_ret else {
                return RuleOutput::pass(id);
            };
            if !gap.is_finite() {
                return RuleOutput::veto(id, VetoReason::GapShock);
            }
            let mag = fabs(gap);
            if mag > 0.08 {
                return RuleOutput::veto(id, VetoReason::GapShock);
            }
            if let (Some(atr14), Some(pc)) = (slab.atr_d1[1], slab.prev_close) {
                if !atr14.is_finite() || !pc.is_finite() {
                    return RuleOutput::veto(id, VetoReason::GapShock);
                }
                if pc > EPS && atr14 > EPS && mag > 3.5 * (atr14 / pc) {
                    return RuleOutput::veto(id, VetoReason::GapShock);
                }
            }
            RuleOutput::pass(id)
        }
        // 188: rule_gap_elevated_dampen (2.0 * rel_atr < |gap| <= 3.5 * rel_atr -> 60%)
        4 => {
            let (Some(gap), Some(atr14), Some(pc)) =
                (slab.overnight_gap_ret, slab.atr_d1[1], slab.prev_close)
            else {
                return RuleOutput::pass(id);
            };
            if !gap.is_finite() || !atr14.is_finite() || !pc.is_finite() {
                return RuleOutput::veto(id, VetoReason::GapShock);
            }
            if pc <= EPS || atr14 <= EPS {
                return RuleOutput::pass(id);
            }
            let rel_atr = atr14 / pc;
            let mag = fabs(gap);
            if mag > 2.0 * rel_atr && mag <= 3.5 * rel_atr {
                dampen_or_veto(id, 6_000, VetoReason::GapShock)
            } else {
                RuleOutput::pass(id)
            }
        }
        // 189: rule_extreme_vol_circuit_breaker (gk_5 > 3*gk_60 OR ann_gk_5 > 1.50 eq / 1.00 metals)
        5 => {
            if let (Some(gk5), Some(gk60)) = (slab.gk_d1[0], slab.gk_d1[3]) {
                if !gk5.is_finite() || !gk60.is_finite() {
                    return RuleOutput::veto(id, VetoReason::ExtremeVolatility);
                }
                if gk60 > EPS && gk5 > 3.0 * gk60 {
                    return RuleOutput::veto(id, VetoReason::ExtremeVolatility);
                }
            }
            if let Some(ann_short) = slab.rth_gk_short_ann {
                if !ann_short.is_finite() {
                    return RuleOutput::veto(id, VetoReason::ExtremeVolatility);
                }
                let ceiling = if slab.asset_cluster.is_metals_or_energy()
                    || slab.asset_cluster == AssetCluster::BroadIndex
                {
                    1.00
                } else {
                    1.50
                };
                if ann_short > ceiling {
                    return RuleOutput::veto(id, VetoReason::ExtremeVolatility);
                }
            }
            RuleOutput::pass(id)
        }
        // 190: rule_vov_stress_dampen (vov_z_20 > 2.5 -> 50%)
        6 => {
            let Some(vov) = slab.vov_z_d1[0] else {
                return RuleOutput::pass(id);
            };
            if !vov.is_finite() {
                return RuleOutput::veto(id, VetoReason::VolOfVolStress);
            }
            if vov > 2.5 {
                dampen_or_veto(id, 5_000, VetoReason::VolOfVolStress)
            } else {
                RuleOutput::pass(id)
            }
        }
        // 191: rule_xsec_dispersion_veto (cluster_dispersion_ratio > 4.0)
        7 => {
            let Some(disp) = slab.cluster_dispersion_ratio else {
                return RuleOutput::pass(id);
            };
            if !disp.is_finite() || disp > 4.0 {
                RuleOutput::veto(id, VetoReason::DispersionShock)
            } else {
                RuleOutput::pass(id)
            }
        }
        // 192: rule_special_dividend_mask
        8 => {
            if slab.session == TradFiSession::SpecialDividendWindow
                || slab.funding_cadence == FundingCadence::Hours1SpecialDividend
                || slab.has_special_dividend_funding
            {
                RuleOutput::veto(id, VetoReason::SpecialDividendWindow)
            } else {
                RuleOutput::pass(id)
            }
        }
        // 193: rule_zero_volume_bar_veto
        9 => {
            if slab.bar_count == 0 || slab.is_zero_volume {
                RuleOutput::veto(id, VetoReason::IlliquidBar)
            } else {
                RuleOutput::pass(id)
            }
        }
        // 194: rule_thin_liquidity_dampen (quote_vol_24h < 1M USDT OR vol_ratio_sma20 < 0.15 -> 50%)
        10 => {
            if let Some(qv) = slab.quote_vol_24h {
                if !qv.is_finite() {
                    return RuleOutput::veto(id, VetoReason::ThinLiquidity);
                }
                if qv < 1_000_000.0 {
                    return dampen_or_veto(id, 5_000, VetoReason::ThinLiquidity);
                }
            }
            if let Some(vr) = slab.vol_ratio_sma20 {
                if !vr.is_finite() {
                    return RuleOutput::veto(id, VetoReason::ThinLiquidity);
                }
                if vr < 0.15 {
                    return dampen_or_veto(id, 5_000, VetoReason::ThinLiquidity);
                }
            }
            RuleOutput::pass(id)
        }
        // 195: rule_basis_dislocation_veto (|basis_bps_1h| > 150.0)
        11 => {
            let Some(b) = slab.basis_bps_1h else {
                return RuleOutput::pass(id);
            };
            if !b.is_finite() || fabs(b) > 150.0 {
                RuleOutput::veto(id, VetoReason::BasisDislocation)
            } else {
                RuleOutput::pass(id)
            }
        }
        // 196: rule_mark_last_div_dampen (|mark_last_div_bps| > 50.0 -> 50%)
        12 => {
            let Some(div) = slab.mark_last_div_bps else {
                return RuleOutput::pass(id);
            };
            if !div.is_finite() {
                return RuleOutput::veto(id, VetoReason::MarkLastDivergence);
            }
            if fabs(div) > 50.0 {
                dampen_or_veto(id, 5_000, VetoReason::MarkLastDivergence)
            } else {
                RuleOutput::pass(id)
            }
        }
        // 197: rule_funding_stale_veto (has_gap OR perp funding age > cadence + 60s)
        13 => {
            if slab.has_gap {
                return RuleOutput::veto(id, VetoReason::StaleFeed);
            }
            if slab.is_perp && slab.has_funding_feed {
                if let Some(age_us) = slab.fund_age_us {
                    let max_age = slab
                        .funding_cadence
                        .micros()
                        .saturating_add(VISIBILITY_LAG_US);
                    if age_us > max_age {
                        return RuleOutput::veto(id, VetoReason::StaleFeed);
                    }
                }
            }
            RuleOutput::pass(id)
        }
        // 198: rule_crypto_proxy_cap (CryptoProxyEquity share > 25% -> scale = 2500*10000/share)
        14 => {
            if slab.asset_cluster == AssetCluster::CryptoProxyEquity
                && slab.crypto_proxy_active_share_bps > 2_500
            {
                let share = u32::from(slab.crypto_proxy_active_share_bps);
                let scaled = (2_500_u32 * 10_000_u32) / share;
                let bps = u16::try_from(scaled).unwrap_or(10_000).min(10_000);
                dampen_or_veto(id, bps, VetoReason::CryptoProxyCap)
            } else {
                RuleOutput::pass(id)
            }
        }
        // 199: rule_leveraged_etf_exclusion
        15 => {
            if slab.asset_cluster == AssetCluster::LeveragedEtf {
                RuleOutput::veto(id, VetoReason::ExcludedInstrument)
            } else {
                RuleOutput::pass(id)
            }
        }
        _ => RuleOutput::veto(id, VetoReason::ExcludedInstrument),
    }
}

fn dampen_or_veto(id: SignalId, scale_bps: u16, reason: VetoReason) -> RuleOutput {
    match RuleOutput::dampen(id, scale_bps, reason) {
        Ok(out) => out,
        Err(_) => RuleOutput::veto(id, reason),
    }
}
