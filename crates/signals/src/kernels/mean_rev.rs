//! Family 6 (`RegimeMeanReversion`, IDs `160..=183`):
//! `FailedBreakoutFade` (6A: `160..=167`) and `RegimeGatedMeanRev` (6B/6C: `168..=183`).
//!
//! Hard gate on EVERY Family 6 generator: `ER_ref < er_max && session == RthLiquid`
//! (or active tradeable session for H4 commodity variants), else `Abstain(RegimeMismatch)`.

use libm::{sqrt, tanh};
use parangsae_core::{AbstainReason, TradFiSession};

use crate::kernels::{RawAlpha, EPS};
use crate::slab::FeatureSlab;

/// IDs `160..=167` (`variant 0..=7`): Failed channel breakouts and rejection pinbars.
pub(crate) fn eval_failed_breakout_fade(slab: &FeatureSlab, variant: u8) -> RawAlpha {
    // Hard regime + session gate checked FIRST.
    let (er_opt, er_max, allow_extended) = match variant {
        0 | 1 | 3 => (slab.er_d1[1], 0.35, false), // D1 ER_20 < 0.35, RTH
        2 => (slab.er_h1[1], 0.35, false),         // H1 ER_14 < 0.35, RTH
        4 | 7 => (slab.er_h4_14, 0.35, true),      // H4 ER_14 < 0.35, active
        5 => (slab.er_h1[0], 0.40, false),         // H1 ER_7 < 0.40, RTH
        6 => (slab.er_d1[0], 0.35, false),         // D1 ER_10 < 0.35, RTH
        _ => return RawAlpha::Abstain(AbstainReason::InvalidFeature),
    };
    if let Some(abstain) = check_mean_rev_gate(slab.session, er_opt, er_max, allow_extended) {
        return abstain;
    }

    match variant {
        // 160: fail_donchian_10_d1 (mask bits 0/1)
        0 => failed_breach_score(slab.prev_bar_breach_mask, 0, 1, slab.don_d1_hi[0].is_some()),
        // 161: fail_donchian_20_d1 (mask bits 2/3)
        1 => failed_breach_score(slab.prev_bar_breach_mask, 2, 3, slab.don_d1_hi[1].is_some()),
        // 162: fail_donchian_14_h1 (mask bits 4/5)
        2 => failed_breach_score(slab.prev_bar_breach_mask, 4, 5, slab.don_h1_hi[0].is_some()),
        // 163: fail_keltner_20_20_d1 (mask bits 6/7)
        3 => failed_breach_score(
            slab.prev_bar_breach_mask,
            6,
            7,
            slab.ema_d1[4].is_some() && slab.atr_d1[1].is_some(),
        ),
        // 164: fail_keltner_14_20_h4 (mask bits 8/9)
        4 => failed_breach_score(
            slab.prev_bar_breach_mask,
            8,
            9,
            slab.ema_h4_14.is_some() && slab.atr_h4[1].is_some(),
        ),
        // 165: fail_orb_60m_h1 (mask bits 10/11)
        5 => failed_breach_score(slab.prev_bar_breach_mask, 10, 11, slab.orb_hi[2].is_some()),
        // 166: pinbar_wick_reject_d1 (wick > 60% at 10d extreme)
        6 => pinbar_reject(
            slab.wick_d1_upper_ratio,
            slab.wick_d1_lower_ratio,
            slab.high,
            slab.low,
            slab.don_d1_hi[0],
            slab.don_d1_lo[0],
        ),
        // 167: pinbar_wick_reject_h4 (wick > 60% at 14-bar extreme)
        7 => pinbar_reject(
            slab.wick_h4_upper_ratio,
            slab.wick_h4_lower_ratio,
            slab.close_h4.unwrap_or(slab.high),
            slab.close_h4.unwrap_or(slab.low),
            slab.don_h4_hi_14,
            slab.don_h4_lo_14,
        ),
        _ => RawAlpha::Abstain(AbstainReason::InvalidFeature),
    }
}

/// IDs `168..=183` (`variant 0..=15`): Regime-gated RSI, Stoch %K, BB %B, close/return z-scores.
pub(crate) fn eval_regime_gated_mean_rev(slab: &FeatureSlab, variant: u8) -> RawAlpha {
    let (er_opt, er_max, allow_extended) = match variant {
        0 | 1 | 8 | 12 => (slab.er_d1[0], 0.35, false), // ER_10 < 0.35
        2 | 9 | 14 | 15 => (slab.er_d1[1], 0.35, false), // ER_20 < 0.35
        3 | 7 | 13 => (slab.er_d1[1], 0.30, false),     // ER_20 < 0.30
        4 => (slab.er_h1[1], 0.35, false),              // ER_h1_14 < 0.35
        5 => (slab.er_h1[2], 0.30, false),              // ER_h1_21 < 0.30
        6 => (slab.er_h4_14, 0.35, true),               // ER_h4_14 < 0.35, active
        10 => (slab.er_d1[1], 0.40, false),             // ER_20 < 0.40
        11 => (slab.er_h1[2], 0.35, false),             // ER_h1_21 < 0.35
        _ => return RawAlpha::Abstain(AbstainReason::InvalidFeature),
    };
    if let Some(abstain) = check_mean_rev_gate(slab.session, er_opt, er_max, allow_extended) {
        return abstain;
    }

    match variant {
        // 168: rsi2_mr_d1 (<15 or >85)
        0 => rsi_band(slab.rsi_d1[0], 15.0, 85.0),
        // 169: rsi3_mr_d1 (<20 or >80)
        1 => rsi_band(slab.rsi_d1[1], 20.0, 80.0),
        // 170: rsi7_mr_d1: tanh((50 - RSI7) / 20)
        2 => rsi_smooth(slab.rsi_d1[2], 20.0),
        // 171: rsi14_mr_d1: tanh((50 - RSI14) / 18)
        3 => rsi_smooth(slab.rsi_d1[3], 18.0),
        // 172: rsi5_mr_h1 (<20 or >80)
        4 => rsi_band(slab.rsi_h1[0], 20.0, 80.0),
        // 173: rsi14_mr_h1: tanh((50 - RSI14) / 18)
        5 => rsi_smooth(slab.rsi_h1[1], 18.0),
        // 174: rsi7_mr_h4: tanh((50 - RSI7) / 20)
        6 => rsi_smooth(slab.rsi_h4_7, 20.0),
        // 175: stoch_k14_mr_d1 (<20 or >80)
        7 => rsi_band(slab.stoch_k_14, 20.0, 80.0),
        // 176: bb_pctb_10_20_d1 (-(C-SMA10)/(2*sd10))
        8 => bb_mr(slab.close, slab.sma_close_d1[1], slab.std_close_d1[1], 2.0),
        // 177: bb_pctb_20_20_d1 (-(C-SMA20)/(2*sd20))
        9 => bb_mr(slab.close, slab.sma_close_d1[2], slab.std_close_d1[2], 2.0),
        // 178: bb_pctb_20_25_d1 (-(C-SMA20)/(2.5*sd20))
        10 => bb_mr(slab.close, slab.sma_close_d1[2], slab.std_close_d1[2], 2.5),
        // 179: bb_pctb_21_20_h1 (-(C-SMA21)/(2*sd21))
        11 => {
            let Some(c) = slab.close_h1 else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            bb_mr(c, slab.sma_close_h1_21, slab.std_close_h1_21, 2.0)
        }
        // 180: zscore_close_5_d1 (-z(C,5) / 2.0)
        12 => bb_mr(slab.close, slab.sma_close_d1[0], slab.std_close_d1[0], 2.0),
        // 181: zscore_close_20_d1 (-z(C,20) / 2.0)
        13 => bb_mr(slab.close, slab.sma_close_d1[2], slab.std_close_d1[2], 2.0),
        // 182: zscore_ret_3d_d1 (-r3d / (gk20 * sqrt(3) * 2))
        14 => {
            let (Some(r3), Some(gk20)) = (slab.ret_d1[1], slab.gk_d1[2]) else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !r3.is_finite() || !gk20.is_finite() || gk20 <= EPS {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            RawAlpha::Score(-tanh(r3 / (gk20 * sqrt(3.0) * 2.0)))
        }
        // 183: ema_pullback_20_d1 (-(C - EMA20) / (2 * ATR14))
        15 => {
            let (Some(ema20), Some(atr14)) = (slab.ema_d1[4], slab.atr_d1[1]) else {
                return RawAlpha::Abstain(AbstainReason::Warmup);
            };
            if !slab.close.is_finite() || !ema20.is_finite() || !atr14.is_finite() || atr14 <= EPS {
                return RawAlpha::Abstain(AbstainReason::InvalidFeature);
            }
            RawAlpha::Score(-tanh((slab.close - ema20) / (2.0 * atr14)))
        }
        _ => RawAlpha::Abstain(AbstainReason::InvalidFeature),
    }
}

fn check_mean_rev_gate(
    session: TradFiSession,
    er_opt: Option<f64>,
    er_max: f64,
    allow_extended: bool,
) -> Option<RawAlpha> {
    let session_ok = if allow_extended {
        session.is_tradeable()
    } else {
        session == TradFiSession::RthLiquid
    };
    if !session_ok {
        return Some(RawAlpha::Abstain(AbstainReason::RegimeMismatch));
    }
    let Some(er) = er_opt else {
        return Some(RawAlpha::Abstain(AbstainReason::Warmup));
    };
    if !er.is_finite() {
        return Some(RawAlpha::Abstain(AbstainReason::InvalidFeature));
    }
    if er >= er_max {
        return Some(RawAlpha::Abstain(AbstainReason::RegimeMismatch));
    }
    None
}

fn failed_breach_score(mask: u16, up_bit: u8, dn_bit: u8, ready: bool) -> RawAlpha {
    if !ready {
        return RawAlpha::Abstain(AbstainReason::Warmup);
    }
    let up = (mask & (1 << up_bit)) != 0;
    let dn = (mask & (1 << dn_bit)) != 0;
    match (up, dn) {
        (true, false) => RawAlpha::Score(-0.75), // Failed upward breakout -> fade short
        (false, true) => RawAlpha::Score(0.75),  // Failed downward breakout -> fade long
        _ => RawAlpha::Score(0.0),
    }
}

fn pinbar_reject(
    upper_wick: Option<f64>,
    lower_wick: Option<f64>,
    hi: f64,
    lo: f64,
    don_hi: Option<f64>,
    don_lo: Option<f64>,
) -> RawAlpha {
    let (Some(uw), Some(lw), Some(dh), Some(dl)) = (upper_wick, lower_wick, don_hi, don_lo) else {
        return RawAlpha::Abstain(AbstainReason::Warmup);
    };
    if !uw.is_finite()
        || !lw.is_finite()
        || !dh.is_finite()
        || !dl.is_finite()
        || !hi.is_finite()
        || !lo.is_finite()
    {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    let span = (dh - dl).max(EPS);
    if uw > 0.60 && (dh - hi) / span <= 0.10 {
        RawAlpha::Score(-((uw - 0.60) / 0.40).clamp(0.0, 1.0))
    } else if lw > 0.60 && (lo - dl) / span <= 0.10 {
        RawAlpha::Score(((lw - 0.60) / 0.40).clamp(0.0, 1.0))
    } else {
        RawAlpha::Score(0.0)
    }
}

fn rsi_band(rsi: Option<f64>, low_th: f64, high_th: f64) -> RawAlpha {
    let Some(r) = rsi else {
        return RawAlpha::Abstain(AbstainReason::Warmup);
    };
    if !r.is_finite() {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    if r < low_th {
        RawAlpha::Score(((low_th - r) / low_th).clamp(0.0, 1.0))
    } else if r > high_th {
        RawAlpha::Score(-((r - high_th) / (100.0 - high_th)).clamp(0.0, 1.0))
    } else {
        RawAlpha::Score(0.0)
    }
}

fn rsi_smooth(rsi: Option<f64>, scale: f64) -> RawAlpha {
    let Some(r) = rsi else {
        return RawAlpha::Abstain(AbstainReason::Warmup);
    };
    if !r.is_finite() {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    RawAlpha::Score(tanh((50.0 - r) / scale))
}

fn bb_mr(close: f64, sma: Option<f64>, std: Option<f64>, k: f64) -> RawAlpha {
    let (Some(m), Some(s)) = (sma, std) else {
        return RawAlpha::Abstain(AbstainReason::Warmup);
    };
    if !close.is_finite() || !m.is_finite() || !s.is_finite() || s <= EPS {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    RawAlpha::Score(-tanh((close - m) / (k * s)))
}
