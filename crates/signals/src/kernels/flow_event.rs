//! Family 5 (`VolumeFlowEvent`, IDs `132..=159`):
//! `TakerFlowImbalance` (5A: `132..=139`), `ObvVwapDeviation` (5B: `140..=149`),
//! `DirectionalChangeEvent` (5C: `150..=159`).

use libm::{exp, fabs, log, tanh};
use parangsae_core::AbstainReason;

use crate::kernels::{sign_nonzero, RawAlpha, EPS};
use crate::slab::FeatureSlab;

/// IDs `132..=139` (`variant 0..=7`): Taker buy/sell quote flow imbalance.
pub(crate) fn eval_taker_flow_imbalance(slab: &FeatureSlab, variant: u8) -> RawAlpha {
    if !slab.has_order_flow_feed {
        return RawAlpha::Abstain(AbstainReason::NoOrderFlowFeed);
    }
    if slab.is_zero_volume || slab.bar_count == 0 {
        return RawAlpha::Abstain(AbstainReason::ZeroVolumeBar);
    }
    // tbr_z indices: [1h=0, 4h=1, 12h=2, 24h=3, 5d=4]
    match variant {
        0 => tbr_tanh(slab.tbr_z[1], 2.0),
        1 => tbr_tanh(slab.tbr_z[2], 2.0),
        2 => tbr_tanh(slab.tbr_z[3], 2.0),
        3 => tbr_tanh(slab.tbr_z[4], 2.0),
        4 => tbr_tanh(slab.tbr_delta_4h_24h, 2.0),
        5 => tbr_tanh(slab.tbr_price_div_12h, 2.5),
        6 => tbr_tanh(slab.tbr_price_div_5d, 2.5),
        // ID 139: tbr_climax_fade_1h (|z(tbr1h)| > 2.5 -> contrarian fade)
        7 => {
            let Some(z) = slab.tbr_z[0] else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !z.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            if fabs(z) <= 2.5 {
                RawAlpha::Score(0.0)
            } else {
                let excess = sign_nonzero(z) * (fabs(z) - 2.5);
                RawAlpha::Score(-tanh(excess / 1.5))
            }
        }
        _ => RawAlpha::Abstain(AbstainReason::InvalidFeature),
    }
}

/// IDs `140..=149` (`variant 0..=9`): VWAP deviation, OBV slope/div, volume surprise, Amihud tilt.
pub(crate) fn eval_obv_vwap_deviation(slab: &FeatureSlab, variant: u8) -> RawAlpha {
    if slab.is_zero_volume || slab.bar_count == 0 {
        return RawAlpha::Abstain(AbstainReason::ZeroVolumeBar);
    }
    match variant {
        // 140: vwap_dev_session_h1 (-(C-svwap)/sd, sc=2.0)
        0 => scaled_opt(slab.vwap_dev_session, -1.0, 2.0),
        // 141: vwap_dev_5d_d1 (-(C-vwap5)/atr14, sc=2.0)
        1 => scaled_opt(slab.vwap_dev_5d, -1.0, 2.0),
        // 142: vwap_dev_20d_d1 (+(C-vwap20)/atr20, sc=2.0)
        2 => scaled_opt(slab.vwap_dev_20d, 1.0, 2.0),
        // 143: obv_slope_10d
        3 => scaled_opt(slab.obv_slope_10, 1.0, 1.0),
        // 144: obv_slope_20d
        4 => scaled_opt(slab.obv_slope_20, 1.0, 1.0),
        // 145: obv_price_div_20d
        5 => scaled_opt(slab.obv_price_div_20, 1.0, 2.5),
        // 146: vol_surprise_mom_1d: clamp(ln(V/V20), 0, 2) / 2 * sign(r1)
        6 => vol_surprise(slab.vol_ratio_sma20, slab.ret_d1[0]),
        // 147: vol_surprise_mom_5d: (V5/V20 - 1) * tanh(r5 / rel_atr)
        7 => {
            let (Some(vr), Some(r5), Some(atr)) =
                (slab.vol_ratio_5_20, slab.ret_d1[2], slab.atr_d1[1])
            else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !vr.is_finite()
                || !r5.is_finite()
                || !atr.is_finite()
                || !slab.close.is_finite()
                || atr <= EPS
                || slab.close <= EPS
            {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            let rel_atr = atr / slab.close;
            RawAlpha::Score(((vr - 1.0).clamp(0.0, 1.0)) * tanh(r5 / rel_atr))
        }
        // 148: vol_surprise_h1
        8 => vol_surprise(slab.vol_ratio_h1_21, slab.ret_h1[0]),
        // 149: amihud_illiq_tilt_20d: -ln(am5/am20) * sign(r5)
        9 => {
            let (Some(ratio), Some(r5)) = (slab.amihud_5_20_ratio, slab.ret_d1[2]) else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !ratio.is_finite() || !r5.is_finite() || ratio <= EPS {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            RawAlpha::Score(-tanh(log(ratio) / 1.5) * sign_nonzero(r5))
        }
        _ => RawAlpha::Abstain(AbstainReason::InvalidFeature),
    }
}

/// IDs `150..=159` (`variant 0..=9`): Intrinsic-time Directional Change (DC) events.
pub(crate) fn eval_directional_change_event(slab: &FeatureSlab, variant: u8) -> RawAlpha {
    // H1 DC signals (150, 151, 156) require an active trading session
    if matches!(variant, 0 | 1 | 6) && !slab.session.is_tradeable() {
        return RawAlpha::Abstain(AbstainReason::SessionClosed);
    }
    // dc_state indices: [0.5% H1=0, 1.0% H1=1, 2.0% D1=2, 3.5% D1=3, 1.5ATR D1=4, 2.5ATR D1=5]
    match variant {
        0..=5 => {
            let Some(dc) = slab.dc_state[usize::from(variant)] else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            let decay = exp(-f64::from(dc.bars_since_confirm) / 10.0);
            if !decay.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            RawAlpha::Score(f64::from(dc.dir) * decay)
        }
        // 156: dc_overshoot_fade_10pct_h1 (OS/th > 2 fade)
        6 => dc_overshoot_fade(slab.dc_state[1]),
        // 157: dc_overshoot_fade_20pct_d1 (OS/th > 2 fade)
        7 => dc_overshoot_fade(slab.dc_state[2]),
        // 158: dc_velocity_15atr_d1
        8 => {
            let Some(dc) = slab.dc_state[4] else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !dc.speed.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            RawAlpha::Score(tanh(dc.speed / 1.5))
        }
        // 159: dc_tmv_asymmetry_20pct_d1
        9 => {
            let Some(dc) = slab.dc_state[2] else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !dc.tmv_asym.is_finite() {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            RawAlpha::Score(dc.tmv_asym.clamp(-1.0, 1.0))
        }
        _ => RawAlpha::Abstain(AbstainReason::InvalidFeature),
    }
}

fn tbr_tanh(val: Option<f64>, scale: f64) -> RawAlpha {
    let Some(v) = val else {
        return RawAlpha::Abstain(AbstainReason::Warmup);
    };
    if !v.is_finite() {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    RawAlpha::Score(tanh(v / scale))
}

fn scaled_opt(val: Option<f64>, sign: f64, scale: f64) -> RawAlpha {
    let Some(v) = val else {
        return RawAlpha::Abstain(AbstainReason::Warmup);
    };
    if !v.is_finite() {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    RawAlpha::Score(sign * tanh(v / scale))
}

fn vol_surprise(ratio: Option<f64>, ret: Option<f64>) -> RawAlpha {
    let (Some(vr), Some(r)) = (ratio, ret) else {
        return RawAlpha::Abstain(AbstainReason::Warmup);
    };
    if !vr.is_finite() || !r.is_finite() || vr <= EPS {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    let mag = (log(vr).clamp(0.0, 2.0)) / 2.0;
    RawAlpha::Score(mag * sign_nonzero(r))
}

fn dc_overshoot_fade(state: Option<crate::slab::DcState>) -> RawAlpha {
    let Some(dc) = state else {
        return RawAlpha::Abstain(AbstainReason::Warmup);
    };
    if !dc.overshoot_ratio.is_finite() {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    if dc.overshoot_ratio <= 2.0 {
        RawAlpha::Score(0.0)
    } else {
        let excess = dc.overshoot_ratio - 2.0;
        RawAlpha::Score(-f64::from(dc.dir) * tanh(excess / 1.5))
    }
}
