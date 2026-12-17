//! Family 4 (`TradFiSessionMicro`, IDs `108..=131`):
//! `SessionOpenCloseDrift` (4A IDs `108..=117`, 4C IDs `128..=131`) and
//! `GapMagnitudeFill` (4B IDs `118..=127`).

use libm::{fabs, sqrt, tanh};
use parangsae_core::{AbstainReason, TradFiSession};

use crate::kernels::{sign_nonzero, RawAlpha, EPS};
use crate::slab::FeatureSlab;

/// IDs `108..=117` (`variant 0..=9`) and `128..=131` (`variant 10..=13`).
pub(crate) fn eval_session_open_close_drift(slab: &FeatureSlab, variant: u8) -> RawAlpha {
    match variant {
        // 108..=110: ORB 15m / 30m / 60m breakout (RthLiquid intraday)
        0..=2 => {
            if slab.session != TradFiSession::RthLiquid {
                return RawAlpha::Abstain(AbstainReason::SessionClosed);
            }
            let idx = usize::from(variant);
            let (Some(hi), Some(lo)) = (slab.orb_hi[idx], slab.orb_lo[idx]) else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            let atr = slab.atr_h1_14.or(slab.atr_d1[1]);
            let Some(a) = atr else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !hi.is_finite()
                || !lo.is_finite()
                || !a.is_finite()
                || !slab.close.is_finite()
                || a <= EPS
            {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            if slab.close > hi {
                RawAlpha::Score(tanh((slab.close - hi) / a))
            } else if slab.close < lo {
                RawAlpha::Score(-tanh((lo - slab.close) / a))
            } else {
                RawAlpha::Score(0.0)
            }
        }
        // 111: open_drive_vs_atr
        3 => {
            if slab.session != TradFiSession::RthLiquid {
                return RawAlpha::Abstain(AbstainReason::SessionClosed);
            }
            let (Some(od), Some(atr)) = (slab.open_drive_ret, slab.atr_d1[1]) else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !od.is_finite()
                || !atr.is_finite()
                || !slab.close.is_finite()
                || atr <= EPS
                || slab.close <= EPS
            {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            let rel_atr = atr / slab.close;
            RawAlpha::Score(tanh((od / rel_atr) / 1.5))
        }
        // 112: midday_drift_confirm (11:30-14:00 ET align with open drive)
        4 => {
            if slab.session != TradFiSession::RthLiquid {
                return RawAlpha::Abstain(AbstainReason::SessionClosed);
            }
            let (Some(mid), Some(od)) = (slab.midday_ret, slab.open_drive_ret) else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !mid.is_finite() || !od.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            let aligned = sign_nonzero(mid) * sign_nonzero(od);
            if aligned > 0.0 {
                RawAlpha::Score(sign_nonzero(mid) * tanh((fabs(mid) + fabs(od)) / 0.015))
            } else {
                RawAlpha::Score(0.0)
            }
        }
        // 113: power_hour_imbalance (15:00-16:00 ET CLV * vol_ratio)
        5 => {
            if slab.session != TradFiSession::RthLiquid {
                return RawAlpha::Abstain(AbstainReason::SessionClosed);
            }
            let Some(clv) = slab.power_hour_clv else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !clv.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            let vr = slab.vol_ratio_h1_21.unwrap_or(1.0);
            if !vr.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            RawAlpha::Score((clv * vr.clamp(0.25, 2.0) * 0.5).clamp(-1.0, 1.0))
        }
        // 114: rth_ibs_1d_mr (-(2*IBS_1d - 1))
        6 => {
            let Some(ibs) = slab.ibs_1d else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !ibs.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            RawAlpha::Score(-(2.0 * ibs - 1.0).clamp(-1.0, 1.0))
        }
        // 115: rth_ibs_3d_mr (-(2*IBS_3d - 1))
        7 => {
            let Some(ibs) = slab.ibs_3d else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !ibs.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            RawAlpha::Score(-(2.0 * ibs - 1.0).clamp(-1.0, 1.0))
        }
        // 116: intraday_vs_overnight_5d
        8 => rth_vs_overnight(slab.rth_minus_overnight_5d, slab.atr_d1[1], slab.close, 5.0),
        // 117: intraday_vs_overnight_20d
        9 => rth_vs_overnight(
            slab.rth_minus_overnight_20d,
            slab.atr_d1[1],
            slab.close,
            20.0,
        ),
        // 128: close_auction_mom_5d
        10 => {
            let (Some(ca), Some(atr)) = (slab.close_auction_cum_5d, slab.atr_d1[1]) else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !ca.is_finite()
                || !atr.is_finite()
                || !slab.close.is_finite()
                || atr <= EPS
                || slab.close <= EPS
            {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            let rel_atr = atr / slab.close;
            RawAlpha::Score(tanh(ca / (rel_atr * sqrt(5.0))))
        }
        // 129: london_ny_overlap_drift (metals/energy only)
        11 => {
            if !slab.asset_cluster.is_metals_or_energy() {
                return RawAlpha::Abstain(AbstainReason::NotApplicableAssetClass);
            }
            if !slab.session.is_tradeable() {
                return RawAlpha::Abstain(AbstainReason::SessionClosed);
            }
            let (Some(ret), Some(atr), Some(c)) =
                (slab.london_ny_ret, slab.atr_h1_14, slab.close_h1)
            else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !ret.is_finite() || !atr.is_finite() || !c.is_finite() || atr <= EPS || c <= EPS {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            RawAlpha::Score(tanh(ret / ((atr / c) * 2.0)))
        }
        // 130: asia_to_ny_handoff (metals/energy only)
        12 => {
            if !slab.asset_cluster.is_metals_or_energy() {
                return RawAlpha::Abstain(AbstainReason::NotApplicableAssetClass);
            }
            if !slab.session.is_tradeable() {
                return RawAlpha::Abstain(AbstainReason::SessionClosed);
            }
            let (Some(ret), Some(atr), Some(c)) = (slab.asia_ret, slab.atr_h1_14, slab.close_h1)
            else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !ret.is_finite() || !atr.is_finite() || !c.is_finite() || atr <= EPS || c <= EPS {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            RawAlpha::Score(tanh(ret / ((atr / c) * 2.0)))
        }
        // 131: turn_of_week_rth_balance (Fri 16ET -> Tue open DST-anchored ET)
        13 => {
            let (Some(r1), Some(r3)) = (slab.ret_d1[0], slab.ret_d1[1]) else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !r1.is_finite() || !r3.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            // Monday (1) & Tuesday (2) fade prior Fri/3d excess; Friday (5) leans with weekly flow.
            match slab.day_of_week_et {
                1 | 2 => RawAlpha::Score(-tanh(r3 / 0.03)),
                5 => RawAlpha::Score(tanh(r1 / 0.02)),
                _ => RawAlpha::Score(0.0),
            }
        }
        _ => RawAlpha::Abstain(AbstainReason::InvalidFeature),
    }
}

/// IDs `118..=127` (`variant 0..=9`): Overnight gap go/fade, fill ratio, weekend reopen, cum gap.
pub(crate) fn eval_gap_magnitude_fill(slab: &FeatureSlab, variant: u8) -> RawAlpha {
    match variant {
        // 118: overnight_gap_go_small (0.5 <= |g/atr| <= 1.5 -> +1)
        0 => {
            let Some(g_norm) = norm_gap(slab.overnight_gap_ret, slab.atr_d1[1], slab.prev_close)
            else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !g_norm.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            let mag = fabs(g_norm);
            if (0.5..=1.5).contains(&mag) {
                RawAlpha::Score(sign_nonzero(g_norm) * ((mag - 0.5) / 1.0).clamp(0.0, 1.0))
            } else {
                RawAlpha::Score(0.0)
            }
        }
        // 119: overnight_gap_fade_ext (|g/atr| > 2.0 -> -1)
        1 => {
            let Some(g_norm) = norm_gap(slab.overnight_gap_ret, slab.atr_d1[1], slab.prev_close)
            else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !g_norm.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            let mag = fabs(g_norm);
            if mag > 2.0 {
                RawAlpha::Score(-sign_nonzero(g_norm) * tanh((mag - 2.0) / 1.5))
            } else {
                RawAlpha::Score(0.0)
            }
        }
        // 120: overnight_gap_fill_1h (fill < 0.25 -> go with gap)
        2 => {
            if slab.session != TradFiSession::RthLiquid {
                return RawAlpha::Abstain(AbstainReason::SessionClosed);
            }
            let (Some(fill), Some(gap)) = (slab.gap_fill_ratio, slab.overnight_gap_ret) else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !fill.is_finite() || !gap.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            if fill < 0.25 {
                RawAlpha::Score(sign_nonzero(gap) * (1.0 - fill.max(0.0) / 0.25).clamp(0.0, 1.0))
            } else {
                RawAlpha::Score(0.0)
            }
        }
        // 121: overnight_gap_fill_3h (hold confirm if fill < 0.50, else fade)
        3 => {
            if slab.session != TradFiSession::RthLiquid {
                return RawAlpha::Abstain(AbstainReason::SessionClosed);
            }
            let (Some(fill), Some(gap)) = (slab.gap_fill_ratio, slab.overnight_gap_ret) else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !fill.is_finite() || !gap.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            let strength = (0.5 - fill).clamp(-1.0, 1.0);
            RawAlpha::Score(sign_nonzero(gap) * strength)
        }
        // 122 & 123: weekend reopen drift fade & perp premium reconcile
        4 | 5 => {
            if !slab.is_post_reopen_window {
                return RawAlpha::Abstain(AbstainReason::RegimeMismatch);
            }
            let Some(drift) = slab.weekend_perp_drift else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            let Some(atr) = slab.atr_d1[1] else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !drift.is_finite()
                || !atr.is_finite()
                || !slab.close.is_finite()
                || atr <= EPS
                || slab.close <= EPS
            {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            let rel_atr = atr / slab.close;
            let scale = if variant == 4 { 1.5 } else { 1.0 };
            RawAlpha::Score(-tanh((drift / rel_atr) / scale))
        }
        // 124: gap_cum_5d_mom
        6 => cum_gap(slab.overnight_gap_cum_5d, slab.atr_d1[1], slab.close, 5.0),
        // 125: gap_cum_20d_mom
        7 => cum_gap(slab.overnight_gap_cum_20d, slab.atr_d1[1], slab.close, 20.0),
        // 126: premarket_move_confirm
        8 => {
            if slab.session != TradFiSession::RthLiquid {
                return RawAlpha::Abstain(AbstainReason::SessionClosed);
            }
            let (Some(pm), Some(od)) = (slab.premarket_ret, slab.open_drive_ret) else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !pm.is_finite() || !od.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            if sign_nonzero(pm) * sign_nonzero(od) > 0.0 {
                RawAlpha::Score(sign_nonzero(od) * tanh((fabs(pm) + fabs(od)) / 0.02))
            } else {
                RawAlpha::Score(0.0)
            }
        }
        // 127: rth_range_exp_vs_ext
        9 => {
            if slab.session != TradFiSession::RthLiquid {
                return RawAlpha::Abstain(AbstainReason::SessionClosed);
            }
            let (Some(ratio), Some(r1h)) = (slab.rth_vs_ext_range, slab.ret_h1[0]) else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !ratio.is_finite() || !r1h.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            RawAlpha::Score(sign_nonzero(r1h) * tanh((ratio - 1.0) / 1.5))
        }
        _ => RawAlpha::Abstain(AbstainReason::InvalidFeature),
    }
}

fn rth_vs_overnight(spread: Option<f64>, atr: Option<f64>, close: f64, days: f64) -> RawAlpha {
    let (Some(sp), Some(a)) = (spread, atr) else {
        return RawAlpha::Abstain(AbstainReason::Warmup);
    };
    if !sp.is_finite() || !a.is_finite() || !close.is_finite() || a <= EPS || close <= EPS {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    let rel_atr = a / close;
    RawAlpha::Score(tanh(sp / (rel_atr * sqrt(days) * 1.5)))
}

fn norm_gap(gap: Option<f64>, atr: Option<f64>, prev_close: Option<f64>) -> Option<f64> {
    let (g, a, pc) = (gap?, atr?, prev_close?);
    if !g.is_finite() || !a.is_finite() || !pc.is_finite() || a <= EPS || pc <= EPS {
        return Some(f64::NAN);
    }
    Some(g / (a / pc))
}

fn cum_gap(cum: Option<f64>, atr: Option<f64>, close: f64, days: f64) -> RawAlpha {
    let (Some(cg), Some(a)) = (cum, atr) else {
        return RawAlpha::Abstain(AbstainReason::Warmup);
    };
    if !cg.is_finite() || !a.is_finite() || !close.is_finite() || a <= EPS || close <= EPS {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    let rel_atr = a / close;
    RawAlpha::Score(tanh(cg / (rel_atr * sqrt(days) * 1.5)))
}
