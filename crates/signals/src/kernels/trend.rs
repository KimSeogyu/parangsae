//! Family 0 (`RthTrendMomentum`, IDs `0..=29`):
//! `TsmomVolScaled`, `EmaDemaCross`, `ChannelBreakout`, `FfdSlope`.

use libm::{sqrt, tanh};
use parangsae_core::AbstainReason;

use crate::kernels::{RawAlpha, EPS};
use crate::slab::FeatureSlab;

/// IDs `0..=7` (`variant 0..=7`): `tanh((ret_n / (vol_ref * sqrt(n))) / scale)`.
pub(crate) fn eval_tsmom_vol_scaled(slab: &FeatureSlab, variant: u8) -> RawAlpha {
    // H1 signals (0..=2) require an active trading session.
    if variant <= 2 && !slab.session.is_tradeable() {
        return RawAlpha::Abstain(AbstainReason::SessionClosed);
    }
    let (ret, vol, n_f, scale) = match variant {
        0 => (slab.ret_h1[1], slab.gk_h1_20, 4.0, 2.0),
        1 => (slab.ret_h1[2], slab.gk_h1_20, 7.0, 2.0),
        2 => (slab.ret_h1[3], slab.gk_h1_20, 21.0, 2.0),
        3 => (slab.ret_d1[2], slab.gk_d1[2], 5.0, 2.0),
        4 => (slab.ret_d1[3], slab.gk_d1[2], 10.0, 2.0),
        5 => (slab.ret_d1[4], slab.gk_d1[2], 20.0, 2.0),
        6 => (slab.ret_d1[5], slab.gk_d1[3], 60.0, 2.0),
        7 => (slab.ret_d1[6], slab.gk_d1[3], 120.0, 2.0),
        _ => return RawAlpha::Abstain(AbstainReason::InvalidFeature),
    };
    let (Some(r), Some(v)) = (ret, vol) else {
        return RawAlpha::Abstain(AbstainReason::Warmup);
    };
    if !r.is_finite() || !v.is_finite() {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    if v <= EPS {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    let denom = v * sqrt(n_f) * scale;
    RawAlpha::Score(tanh(r / denom))
}

/// IDs `8..=15` (`variant 0..=7`): `tanh(((ma_fast - ma_slow) / atr_ref) / scale)` or slope.
pub(crate) fn eval_ema_dema_cross(slab: &FeatureSlab, variant: u8) -> RawAlpha {
    if (variant == 4 || variant == 5) && !slab.session.is_tradeable() {
        return RawAlpha::Abstain(AbstainReason::SessionClosed);
    }
    // ema_d1 indices: [5=0, 8=1, 10=2, 14=3, 20=4, 40=5, 50=6, 60=7, 120=8]
    // atr_d1 indices: [5=0, 14=1, 20=2, 60=3]
    let (diff, atr, scale) = match variant {
        0 => (sub_opt(slab.ema_d1[0], slab.ema_d1[4]), slab.atr_d1[1], 1.5),
        1 => (sub_opt(slab.ema_d1[2], slab.ema_d1[5]), slab.atr_d1[1], 1.5),
        2 => (sub_opt(slab.ema_d1[4], slab.ema_d1[7]), slab.atr_d1[2], 1.5),
        3 => (sub_opt(slab.ema_d1[6], slab.ema_d1[8]), slab.atr_d1[2], 2.0),
        4 => (
            sub_opt(slab.dema_h1[0], slab.dema_h1[1]),
            slab.atr_h1_14,
            1.5,
        ),
        5 => (
            sub_opt(slab.dema_h4[0], slab.dema_h4[1]),
            slab.atr_h4[1],
            1.5,
        ),
        6 => (
            sub_opt(slab.dema_d1[0], slab.dema_d1[1]),
            slab.atr_d1[1],
            1.5,
        ),
        7 => (slab.ema_20_slope_5, slab.atr_d1[1], 1.0),
        _ => return RawAlpha::Abstain(AbstainReason::InvalidFeature),
    };
    let (Some(d), Some(a)) = (diff, atr) else {
        return RawAlpha::Abstain(AbstainReason::Warmup);
    };
    if !d.is_finite() || !a.is_finite() || a <= EPS {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    RawAlpha::Score(tanh((d / a) / scale))
}

/// IDs `16..=23` (`variant 0..=7`): Donchian position or Keltner channel breakout.
pub(crate) fn eval_channel_breakout(slab: &FeatureSlab, variant: u8) -> RawAlpha {
    if (variant == 3 || variant == 6) && !slab.session.is_tradeable() {
        return RawAlpha::Abstain(AbstainReason::SessionClosed);
    }
    match variant {
        0 => donchian_pos(slab.close, slab.don_d1_hi[0], slab.don_d1_lo[0]),
        1 => donchian_pos(slab.close, slab.don_d1_hi[1], slab.don_d1_lo[1]),
        2 => donchian_pos(slab.close, slab.don_d1_hi[2], slab.don_d1_lo[2]),
        3 => {
            let Some(c) = slab.close_h1 else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            donchian_pos(c, slab.don_h1_hi[1], slab.don_h1_lo[1])
        }
        4 => keltner_score(slab.close, slab.ema_d1[4], slab.atr_d1[1], 1.5),
        5 => keltner_score(slab.close, slab.ema_d1[4], slab.atr_d1[1], 2.5),
        6 => {
            let Some(c) = slab.close_h4 else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            keltner_score(c, slab.ema_h4_14, slab.atr_h4[1], 2.0)
        }
        // ID 23: Asymmetric Donchian entry=20, exit=10
        7 => {
            let (Some(hi20), Some(lo20), Some(hi10), Some(lo10)) = (
                slab.don_d1_hi[1],
                slab.don_d1_lo[1],
                slab.don_d1_hi[0],
                slab.don_d1_lo[0],
            ) else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !hi20.is_finite()
                || !lo20.is_finite()
                || !hi10.is_finite()
                || !lo10.is_finite()
                || !slab.close.is_finite()
            {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            let span20 = hi20 - lo20;
            let span10 = hi10 - lo10;
            if span20 <= EPS || span10 <= EPS {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            let mid10 = 0.5 * (hi10 + lo10);
            if slab.close >= mid10 {
                RawAlpha::Score(((slab.close - lo10) / (hi20 - lo10).max(EPS)).clamp(0.0, 1.0))
            } else {
                RawAlpha::Score(-((hi10 - slab.close) / (hi10 - lo20).max(EPS)).clamp(0.0, 1.0))
            }
        }
        _ => RawAlpha::Abstain(AbstainReason::InvalidFeature),
    }
}

/// IDs `24..=29` (`variant 0..=5`): Fractional differentiation z-score / slope.
pub(crate) fn eval_ffd_slope(slab: &FeatureSlab, variant: u8) -> RawAlpha {
    if variant == 5 && !slab.session.is_tradeable() {
        return RawAlpha::Abstain(AbstainReason::SessionClosed);
    }
    let (val, scale) = match variant {
        0 => (slab.ffd_z_20[0], 2.0),
        1 => (slab.ffd_z_20[1], 2.0),
        2 => (slab.ffd_z_20[2], 2.0),
        3 => (slab.ffd_z_60_d04, 2.0),
        4 => (slab.ffd_slope5_d04, 1.5),
        5 => (slab.ffd_h1_z21_d04, 2.0),
        _ => return RawAlpha::Abstain(AbstainReason::InvalidFeature),
    };
    let Some(z) = val else {
        return RawAlpha::Abstain(AbstainReason::Warmup);
    };
    if !z.is_finite() {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    RawAlpha::Score(tanh(z / scale))
}

fn sub_opt(a: Option<f64>, b: Option<f64>) -> Option<f64> {
    Some(a? - b?)
}

fn donchian_pos(close: f64, hi: Option<f64>, lo: Option<f64>) -> RawAlpha {
    let (Some(h), Some(l)) = (hi, lo) else {
        return RawAlpha::Abstain(AbstainReason::Warmup);
    };
    if !close.is_finite() || !h.is_finite() || !l.is_finite() {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    let span = h - l;
    if span <= EPS {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    RawAlpha::Score(((2.0 * close - h - l) / span).clamp(-1.0, 1.0))
}

fn keltner_score(close: f64, mid: Option<f64>, atr: Option<f64>, k: f64) -> RawAlpha {
    let (Some(m), Some(a)) = (mid, atr) else {
        return RawAlpha::Abstain(AbstainReason::Warmup);
    };
    if !close.is_finite() || !m.is_finite() || !a.is_finite() || a <= EPS {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    RawAlpha::Score(tanh((close - m) / (k * a)))
}
