//! Family 1 (`VolatilityRegime`, IDs `30..=53`):
//! `VolRatioBreakout` (1A IDs `30..=37`, 1C IDs `46..=53`) and
//! `EfficiencyRegimeDrift` (1B IDs `38..=45`).

use libm::{sqrt, tanh};
use parangsae_core::AbstainReason;

use crate::kernels::{sign_nonzero, RawAlpha, EPS};
use crate::slab::FeatureSlab;

/// IDs `30..=37` (`variant 0..=7`) and `46..=53` (`variant 8..=15`).
pub(crate) fn eval_vol_ratio_breakout(slab: &FeatureSlab, variant: u8) -> RawAlpha {
    if variant == 7 && !slab.session.is_tradeable() {
        return RawAlpha::Abstain(AbstainReason::SessionClosed);
    }
    match variant {
        // 1A: Vol expansion breakout
        0 => vol_ratio_signed(
            slab.parkinson_d1[0],
            slab.parkinson_d1[2],
            slab.ret_d1[2],
            0.5,
        ),
        1 => vol_ratio_signed(
            slab.parkinson_d1[1],
            slab.parkinson_d1[3],
            slab.ret_d1[3],
            0.5,
        ),
        2 => vol_ratio_signed(slab.gk_d1[0], slab.gk_d1[2], slab.ret_d1[2], 0.5),
        3 => vol_ratio_signed(slab.gk_d1[1], slab.gk_d1[3], slab.ret_d1[3], 0.5),
        4 => vol_ratio_signed(slab.atr_d1[0], slab.atr_d1[2], slab.ret_d1[2], 0.5),
        5 => vol_ratio_signed(slab.atr_d1[1], slab.atr_d1[3], slab.ret_d1[3], 0.5),
        // ID 36: BB/KC squeeze release D1 (n=20, bb=2.0, kc=1.5)
        6 => {
            let (Some(sd), Some(atr), Some(ema20)) =
                (slab.std_close_d1[2], slab.atr_d1[2], slab.ema_d1[4])
            else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !sd.is_finite()
                || !atr.is_finite()
                || !ema20.is_finite()
                || !slab.close.is_finite()
                || atr <= EPS
            {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            let bb_width = 2.0 * sd;
            let kc_width = 1.5 * atr;
            let ratio = bb_width / kc_width;
            let dir = sign_nonzero(slab.close - ema20);
            RawAlpha::Score(dir * tanh((ratio - 1.0) / 0.5))
        }
        // ID 37: squeeze release H4 (atr_h4[6,42], ret_h4[6])
        7 => vol_ratio_signed(slab.atr_h4[0], slab.atr_h4[2], slab.ret_h4_6, 0.5),

        // 1C: Stress & efficiency volatility overlays (IDs 46..=53)
        // ID 46: vov_spike_fade_20_d1 (W=20, th=1.5, sc=2.0)
        8 => vov_fade(slab.vov_z_d1[0], slab.ret_d1[0], 1.5, 2.0),
        // ID 47: vov_spike_fade_60_d1 (W=60, th=1.5, sc=2.0)
        9 => vov_fade(slab.vov_z_d1[1], slab.ret_d1[1], 1.5, 2.0),
        // ID 48: pk_cc_gap_ratio_20_d1 (pk/cc ratio -> intraday vs gap dominance)
        10 => vol_ratio_signed(slab.parkinson_d1[2], slab.cc_vol_d1[1], slab.ret_d1[0], 0.5),
        // ID 49: gk_cc_efficiency_20_d1 (cc/gk ratio -> trend persistence)
        11 => vol_ratio_signed(slab.cc_vol_d1[1], slab.gk_d1[2], slab.ret_d1[2], 0.5),
        // ID 50: range_pct_rank_20_d1 (hi=0.85 -> wide-bar expansion direction)
        12 => {
            let Some(rk) = slab.range_pct_rank_d1[0] else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !rk.is_finite() || !slab.open.is_finite() || !slab.close.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            let excess = ((rk - 0.85) / 0.15).max(0.0);
            RawAlpha::Score(sign_nonzero(slab.close - slab.open) * excess.clamp(0.0, 1.0))
        }
        // ID 51: range_pct_rank_60_d1 (lo=0.15 -> tight-range coil aligned with ema10)
        13 => {
            let (Some(rk), Some(ema10)) = (slab.range_pct_rank_d1[1], slab.ema_d1[2]) else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !rk.is_finite() || !ema10.is_finite() || !slab.close.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            let coil = ((0.15 - rk) / 0.15).max(0.0);
            RawAlpha::Score(sign_nonzero(slab.close - ema10) * coil.clamp(0.0, 1.0))
        }
        // ID 52: atr_vol_target_sign_20_d1 (vt=0.15 -> vol-targeted trend sign)
        14 => {
            let (Some(r20), Some(gk20)) = (slab.ret_d1[4], slab.gk_d1[2]) else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !r20.is_finite() || !gk20.is_finite() || gk20 <= EPS {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            let ann_vol = gk20 * sqrt(252.0);
            let scale = (0.15 / ann_vol).clamp(0.0, 1.0);
            RawAlpha::Score(sign_nonzero(r20) * scale)
        }
        // ID 53: downside_vol_delever_20_d1 (th=1.5 -> downside stress tilt)
        15 => {
            let (Some(dn), Some(up)) = (slab.rv_dn_d1[1], slab.rv_up_d1[1]) else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !dn.is_finite() || !up.is_finite() || up <= EPS {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            let ratio = sqrt(dn / up);
            if !ratio.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            let stress = ((ratio - 1.5) / 1.5).max(0.0);
            RawAlpha::Score(-tanh(stress))
        }
        _ => RawAlpha::Abstain(AbstainReason::InvalidFeature),
    }
}

/// IDs `38..=45` (`variant 0..=7`): Kaufman ER continuation and semivariance skew.
pub(crate) fn eval_efficiency_regime_drift(slab: &FeatureSlab, variant: u8) -> RawAlpha {
    if variant <= 1 && !slab.session.is_tradeable() {
        return RawAlpha::Abstain(AbstainReason::SessionClosed);
    }
    match variant {
        0 => er_drift(slab.er_h1[0], slab.ret_h1[2], 0.35),
        1 => er_drift(slab.er_h1[2], slab.ret_h1[3], 0.30),
        2 => er_drift(slab.er_d1[0], slab.ret_d1[3], 0.35),
        3 => er_drift(slab.er_d1[1], slab.ret_d1[4], 0.30),
        4 => er_drift(slab.er_d1[2], slab.ret_d1[4], 0.25),
        // ID 43: er_accel_10_20_d1
        5 => {
            let (Some(er10), Some(er20), Some(r10)) =
                (slab.er_d1[0], slab.er_d1[1], slab.ret_d1[3])
            else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !er10.is_finite() || !er20.is_finite() || !r10.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            let accel = (er10 - er20).max(0.0);
            RawAlpha::Score(sign_nonzero(r10) * tanh(accel / 0.25))
        }
        // ID 44: semivar_skew_10_d1
        6 => semivar_skew(slab.rv_up_d1[0], slab.rv_dn_d1[0]),
        // ID 45: semivar_skew_20_d1
        7 => semivar_skew(slab.rv_up_d1[1], slab.rv_dn_d1[1]),
        _ => RawAlpha::Abstain(AbstainReason::InvalidFeature),
    }
}

fn vol_ratio_signed(
    vol_s: Option<f64>,
    vol_l: Option<f64>,
    ret: Option<f64>,
    scale: f64,
) -> RawAlpha {
    let (Some(vs), Some(vl), Some(r)) = (vol_s, vol_l, ret) else {
        return RawAlpha::Abstain(AbstainReason::Warmup);
    };
    if !vs.is_finite() || !vl.is_finite() || !r.is_finite() || vl <= EPS {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    RawAlpha::Score(sign_nonzero(r) * tanh((vs / vl - 1.0) / scale))
}

fn vov_fade(vov_z: Option<f64>, ret: Option<f64>, th: f64, scale: f64) -> RawAlpha {
    let (Some(z), Some(r)) = (vov_z, ret) else {
        return RawAlpha::Abstain(AbstainReason::Warmup);
    };
    if !z.is_finite() || !r.is_finite() {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    let excess = ((z - th) / scale).max(0.0);
    RawAlpha::Score(-sign_nonzero(r) * tanh(excess))
}

fn er_drift(er: Option<f64>, ret: Option<f64>, er_min: f64) -> RawAlpha {
    let (Some(e), Some(r)) = (er, ret) else {
        return RawAlpha::Abstain(AbstainReason::Warmup);
    };
    if !e.is_finite() || !r.is_finite() {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    let mag = ((e - er_min) / (1.0 - er_min)).clamp(0.0, 1.0);
    RawAlpha::Score(sign_nonzero(r) * mag)
}

fn semivar_skew(rv_up: Option<f64>, rv_dn: Option<f64>) -> RawAlpha {
    let (Some(up), Some(dn)) = (rv_up, rv_dn) else {
        return RawAlpha::Abstain(AbstainReason::Warmup);
    };
    if !up.is_finite() || !dn.is_finite() {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    let total = up + dn;
    if total <= EPS {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    RawAlpha::Score(((up - dn) / total).clamp(-1.0, 1.0))
}
