//! DSR, skew, and kurtosis. Integer ratios only.
//!
//! Probabilities and the normal tail use a fixed scale of `10^15`. No `f64`.

use parangsae_core::SCALE;

use crate::metrics::sharpe_of_return_ticks;

const Q: i128 = 1_000_000_000_000_000;
const LN2_Q: i128 = 693_147_180_559_945;
const SQRT2_Q: i128 = 1_414_213_562_373_095;
const GAMMA_Q: i128 = 577_215_664_900_000;
const E_Q: i128 = 2_718_281_828_459_045;
const ERF_P_Q: i128 = 327_591_100_000_000;
const ERF_A1_Q: i128 = 254_829_592_000_000;
const ERF_A2_Q: i128 = -284_496_736_000_000;
const ERF_A3_Q: i128 = 1_421_413_741_000_000;
const ERF_A4_Q: i128 = -1_453_152_027_000_000;
const ERF_A5_Q: i128 = 1_061_405_429_000_000;
const SQRT365_Q: i128 = 19_104_973_174_542_200;

const VAR_FLOOR_TICKS: i64 = 25_000_000;

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) struct StatsError;

impl std::fmt::Display for StatsError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(f, "report statistic overflowed")
    }
}

fn mul_q(a: i128, b: i128) -> Result<i128, StatsError> {
    let prod = a.checked_mul(b).ok_or(StatsError)?;
    let half = Q / 2;
    let rounded = if prod >= 0 {
        prod.checked_add(half)
    } else {
        prod.checked_sub(half)
    }
    .ok_or(StatsError)?;
    rounded.checked_div(Q).ok_or(StatsError)
}

fn div_q(num: i128, den: i128) -> Result<i128, StatsError> {
    if den == 0 {
        return Err(StatsError);
    }
    let prod = num.checked_mul(Q).ok_or(StatsError)?;
    let half = den.checked_abs().ok_or(StatsError)? / 2;
    let rounded = if prod >= 0 {
        prod.checked_add(half)
    } else {
        prod.checked_sub(half)
    }
    .ok_or(StatsError)?;
    rounded.checked_div(den).ok_or(StatsError)
}

fn ticks_to_q(ticks: i128) -> Result<i128, StatsError> {
    ticks.checked_mul(Q / SCALE).ok_or(StatsError)
}

fn q_to_ticks(value: i128) -> Result<i64, StatsError> {
    let half = Q / SCALE / 2;
    let rounded = if value >= 0 {
        value.checked_add(half)
    } else {
        value.checked_sub(half)
    }
    .ok_or(StatsError)?;
    i64::try_from(rounded / (Q / SCALE)).map_err(|_| StatsError)
}

fn exp_neg(x_q: i128) -> Result<i128, StatsError> {
    if x_q <= 0 {
        return Ok(Q);
    }
    if x_q > 40 * Q {
        return Ok(0);
    }
    let n = x_q / LN2_Q;
    let r = x_q - n * LN2_Q;
    let mut term = Q;
    let mut sum = Q;
    let mut neg = true;
    for k in 1..40 {
        term = mul_q(term, r)? / i128::from(k);
        if neg {
            sum -= term;
        } else {
            sum += term;
        }
        neg = !neg;
        if term == 0 {
            break;
        }
    }
    if n >= 62 {
        return Ok(0);
    }
    Ok(sum >> n)
}

fn erf_q(z_q: i128) -> Result<i128, StatsError> {
    if z_q <= -9 * Q {
        return Ok(-Q);
    }
    if z_q < 0 {
        return Ok(-erf_q(-z_q)?);
    }
    if z_q >= 9 * Q {
        return Ok(Q);
    }
    let t = div_q(Q, Q + mul_q(ERF_P_Q, z_q)?)?;
    let mut poly = ERF_A5_Q;
    for coeff in [ERF_A4_Q, ERF_A3_Q, ERF_A2_Q, ERF_A1_Q] {
        poly = mul_q(poly, t)?.checked_add(coeff).ok_or(StatsError)?;
    }
    poly = mul_q(poly, t)?;
    let z2 = mul_q(z_q, z_q)?;
    let tail = mul_q(poly, exp_neg(z2)?)?;
    Ok(Q - tail)
}

fn phi_q(x_q: i128) -> Result<i128, StatsError> {
    let arg = div_q(x_q, SQRT2_Q)?;
    let erf = erf_q(arg)?;
    Ok((Q + erf) / 2)
}

fn inv_phi_q(p_q: i128) -> Result<i128, StatsError> {
    if p_q <= 0 || p_q >= Q {
        return Err(StatsError);
    }
    let mut lo = -8 * Q;
    let mut hi = 8 * Q;
    for _ in 0..60 {
        let mid = (lo + hi) / 2;
        if phi_q(mid)? < p_q {
            lo = mid;
        } else {
            hi = mid;
        }
    }
    Ok((lo + hi) / 2)
}

/// `(1 − γ) Φ⁻¹(1 − 1/N) + γ Φ⁻¹(1 − 1/(N·e))`, at scale `10^15`.
pub(crate) fn selection_bracket_q(n_global: u64) -> Result<i128, StatsError> {
    if n_global < 2 {
        return Err(StatsError);
    }
    let n = i128::from(n_global);
    let p1 = Q - Q / n;
    let ne = mul_q(n.checked_mul(Q).ok_or(StatsError)?, E_Q)?;
    let p2 = Q - div_q(Q, ne)?;
    let one_minus = Q - GAMMA_Q;
    let left = mul_q(one_minus, inv_phi_q(p1)?)?;
    let right = mul_q(GAMMA_Q, inv_phi_q(p2)?)?;
    left.checked_add(right).ok_or(StatsError)
}

fn sr0_ann_q(var_ann_ticks: i64, bracket_q: i128) -> Result<i128, StatsError> {
    let var_q = ticks_to_q(i128::from(var_ann_ticks))?;
    let sd_q = isqrt_q(var_q)?;
    mul_q(sd_q, bracket_q)
}

fn isqrt_q(value_q: i128) -> Result<i128, StatsError> {
    if value_q < 0 {
        return Err(StatsError);
    }
    let scaled = value_q.checked_mul(Q).ok_or(StatsError)?;
    let root = u128::try_from(scaled).map_err(|_| StatsError)?.isqrt();
    i128::try_from(root).map_err(|_| StatsError)
}

fn dsr_z_q(
    sr_ann_ticks: i64,
    days_t: u64,
    skew_ticks: i64,
    kurt_ticks: i64,
    sr0_ann_q: i128,
) -> Result<Option<i128>, StatsError> {
    if days_t < 2 {
        return Ok(None);
    }
    let sr_ann = ticks_to_q(i128::from(sr_ann_ticks))?;
    let sr_d = div_q(sr_ann, SQRT365_Q)?;
    let sr0_d = div_q(sr0_ann_q, SQRT365_Q)?;
    let g3 = ticks_to_q(i128::from(skew_ticks))?;
    let g4 = ticks_to_q(i128::from(kurt_ticks))?;
    let sr2 = mul_q(sr_d, sr_d)?;
    let skew_term = mul_q(g3, sr_d)?;
    let kurt_term = mul_q((g4 - Q) / 4, sr2)?;
    let inside = Q
        .checked_sub(skew_term)
        .and_then(|value| value.checked_add(kurt_term))
        .ok_or(StatsError)?;
    if inside <= 0 {
        return Ok(None);
    }
    let denom = isqrt_q(inside)?;
    let diff = sr_d.checked_sub(sr0_d).ok_or(StatsError)?;
    let t = i128::from(days_t - 1);
    let width = isqrt_q(t * Q)?;
    let num = mul_q(diff, width)?;
    Ok(Some(div_q(num, denom)?))
}

/// `Φ(z)` of §5.2, in `10^8` probability ticks. `None` when the variance term is not positive.
pub(crate) fn deflated_sharpe(
    sr_ann_ticks: i64,
    n_global: u64,
    var_ann_ticks: i64,
    days_t: u64,
    skew_ticks: i64,
    kurt_ticks: i64,
) -> Result<Option<i64>, StatsError> {
    let bracket = selection_bracket_q(n_global)?;
    let sr0 = sr0_ann_q(var_ann_ticks, bracket)?;
    let Some(z) = dsr_z_q(sr_ann_ticks, days_t, skew_ticks, kurt_ticks, sr0)? else {
        return Ok(None);
    };
    q_to_ticks(phi_q(z)?).map(Some)
}

/// Smallest annual Sharpe, in `10^8` ticks, whose DSR is at least 0.95.
pub(crate) fn dsr_hurdle_sr_ann(
    n_global: u64,
    var_ann_ticks: i64,
    days_t: u64,
    skew_ticks: i64,
    kurt_ticks: i64,
) -> Result<Option<i64>, StatsError> {
    if days_t < 2 {
        return Ok(None);
    }
    const MAX_SR_ANN: i64 = 10_000_000_000;
    let target = (Q * 95) / 100;
    let bracket = selection_bracket_q(n_global)?;
    let sr0 = sr0_ann_q(var_ann_ticks, bracket)?;
    let sr0_d = div_q(sr0, SQRT365_Q)?;
    let z95 = inv_phi_q(target)?;
    let z95_sq = mul_q(z95, z95)?;
    let t_minus_1 = i128::from(days_t - 1);
    let k_q = z95_sq / t_minus_1;
    let g3 = ticks_to_q(i128::from(skew_ticks))?;
    let g4 = ticks_to_q(i128::from(kurt_ticks))?;

    let a_q = Q.checked_sub(mul_q(k_q, (g4 - Q) / 4)?).ok_or(StatsError)?;
    let b_q = mul_q(k_q, g3)?
        .checked_sub(sr0_d.checked_mul(2).ok_or(StatsError)?)
        .ok_or(StatsError)?;
    let c_q = mul_q(sr0_d, sr0_d)?.checked_sub(k_q).ok_or(StatsError)?;

    let passes = |sr_ann: i64| -> Result<bool, StatsError> {
        Ok(
            match dsr_z_q(sr_ann, days_t, skew_ticks, kurt_ticks, sr0)? {
                Some(z) => phi_q(z)? >= target,
                None => false,
            },
        )
    };

    let min_sr_d = sr0_d.max(0);
    let cand_d: Option<i128> = if a_q == 0 {
        if b_q > 0 {
            Some(div_q(-c_q, b_q)?.max(min_sr_d))
        } else if b_q < 0 {
            let upper = div_q(-c_q, b_q)?;
            (upper >= min_sr_d).then_some(min_sr_d)
        } else {
            (c_q >= 0).then_some(min_sr_d)
        }
    } else {
        let disc_q = mul_q(b_q, b_q)?
            .checked_sub(mul_q(a_q, c_q)?.checked_mul(4).ok_or(StatsError)?)
            .ok_or(StatsError)?;
        if disc_q < 0 {
            if a_q > 0 {
                Some(min_sr_d)
            } else {
                None
            }
        } else {
            let root = isqrt_q(disc_q)?;
            let two_a = a_q.checked_mul(2).ok_or(StatsError)?;
            if a_q > 0 {
                let r_lo = div_q(-b_q - root, two_a)?;
                let r_hi = div_q(-b_q + root, two_a)?;
                if min_sr_d <= r_lo {
                    Some(min_sr_d)
                } else {
                    Some(r_hi.max(min_sr_d))
                }
            } else {
                let r_lo = div_q(-b_q + root, two_a)?;
                let r_hi = div_q(-b_q - root, two_a)?;
                if r_hi < min_sr_d {
                    None
                } else {
                    Some(r_lo.max(min_sr_d))
                }
            }
        }
    };

    let Some(cand_d) = cand_d else {
        return Ok(None);
    };
    let approx_ann = q_to_ticks(mul_q(cand_d, SQRT365_Q)?)?;
    if approx_ann > MAX_SR_ANN {
        return Ok(None);
    }
    let mut best = approx_ann.max(0);
    let mut step_up = 0i64;
    while !passes(best)? {
        step_up += 1;
        if step_up > 1_000 || best >= MAX_SR_ANN {
            return Ok(None);
        }
        best += 1;
    }
    while best > 0 && passes(best - 1)? {
        best -= 1;
    }
    Ok(Some(best))
}

pub(crate) fn skew_kurt(returns: &[i64]) -> Result<Option<(i64, i64)>, StatsError> {
    const NORM: i128 = 10_000_000;
    const SCALE_U: u128 = 100_000_000;
    const SCALE_SQ_U: u128 = 10_000_000_000_000_000;

    let n_us = returns.len();
    if n_us < 4 {
        return Ok(None);
    }
    let n = i128::try_from(n_us).map_err(|_| StatsError)?;
    let mut sum = 0i128;
    for &value in returns {
        sum = sum.checked_add(i128::from(value)).ok_or(StatsError)?;
    }

    let mut max_abs = 0i128;
    for &value in returns {
        let d = i128::from(value)
            .checked_mul(n)
            .ok_or(StatsError)?
            .checked_sub(sum)
            .ok_or(StatsError)?;
        let abs_d = d.checked_abs().ok_or(StatsError)?;
        if abs_d > max_abs {
            max_abs = abs_d;
        }
    }
    if max_abs == 0 {
        return Ok(None);
    }

    let mut shift = 0u32;
    let mut denom = max_abs;
    while denom > i128::MAX / NORM {
        denom >>= 1;
        shift += 1;
    }
    if denom == 0 {
        return Ok(None);
    }

    let mut s2: u128 = 0;
    let mut s3: i128 = 0;
    let mut s4: u128 = 0;
    for &value in returns {
        let d = i128::from(value)
            .checked_mul(n)
            .ok_or(StatsError)?
            .checked_sub(sum)
            .ok_or(StatsError)?
            >> shift;
        let scaled = d.checked_mul(NORM).ok_or(StatsError)?;
        let half = denom / 2;
        let u = if scaled >= 0 {
            (scaled + half) / denom
        } else {
            (scaled - half) / denom
        };
        let u_abs = u.unsigned_abs();
        let u2 = u_abs.checked_mul(u_abs).ok_or(StatsError)?;
        s2 = s2.checked_add(u2).ok_or(StatsError)?;
        let u3 = i128::try_from(u2)
            .map_err(|_| StatsError)?
            .checked_mul(u)
            .ok_or(StatsError)?;
        s3 = s3.checked_add(u3).ok_or(StatsError)?;
        let u4 = u2.checked_mul(u2).ok_or(StatsError)?;
        s4 = s4.checked_add(u4).ok_or(StatsError)?;
    }
    if s2 == 0 {
        return Ok(None);
    }

    let n_u = u128::try_from(n_us).map_err(|_| StatsError)?;
    let (q4, r4) = (s4 / s2, s4 % s2);
    let r4_scaled = r4.checked_mul(SCALE_U).ok_or(StatsError)?;
    let x4 = q4
        .checked_mul(SCALE_U)
        .ok_or(StatsError)?
        .checked_add((r4_scaled + s2 / 2) / s2)
        .ok_or(StatsError)?;
    let kurt_u = (x4.checked_mul(n_u).ok_or(StatsError)? + s2 / 2) / s2;

    let abs_s3 = s3.unsigned_abs();
    let (q3, r3) = (abs_s3 / s2, abs_s3 % s2);
    let r3_scaled = r3.checked_mul(SCALE_U).ok_or(StatsError)?;
    let y3 = q3
        .checked_mul(SCALE_U)
        .ok_or(StatsError)?
        .checked_add((r3_scaled + s2 / 2) / s2)
        .ok_or(StatsError)?;
    let sqrt_n = n_u.checked_mul(SCALE_SQ_U).ok_or(StatsError)?.isqrt();
    let sqrt_s2 = s2.checked_mul(SCALE_SQ_U).ok_or(StatsError)?.isqrt();
    if sqrt_s2 == 0 {
        return Ok(None);
    }
    let skew_mag = (y3.checked_mul(sqrt_n).ok_or(StatsError)? + sqrt_s2 / 2) / sqrt_s2;
    let skew_i = i64::try_from(skew_mag).map_err(|_| StatsError)?;
    let skew_ticks = if s3 < 0 {
        skew_i.checked_neg().ok_or(StatsError)?
    } else {
        skew_i
    };
    let kurt_ticks = i64::try_from(kurt_u).map_err(|_| StatsError)?;
    Ok(Some((skew_ticks, kurt_ticks)))
}

/// `max(sample variance of the column annual Sharpes, 0.25)`, in `10^8` ticks.
/// An undefined Sharpe counts as 0. Fewer than two columns is the floor.
pub(crate) fn sr_var_ann_ticks(columns: &[Vec<i64>]) -> Result<i64, StatsError> {
    if columns.len() < 2 {
        return Ok(VAR_FLOOR_TICKS);
    }
    let mut sharpes = Vec::with_capacity(columns.len());
    for column in columns {
        let annual = sharpe_of_return_ticks(column)
            .map_err(|_| StatsError)?
            .1
            .map(|ratio| ratio.ticks())
            .unwrap_or(0);
        sharpes.push(i128::from(annual));
    }
    let n = i128::try_from(sharpes.len()).map_err(|_| StatsError)?;
    let sum: i128 = sharpes.iter().sum();
    let mut acc = 0i128;
    for value in sharpes {
        let diff = value.checked_mul(n).ok_or(StatsError)? - sum;
        acc = acc
            .checked_add(diff.checked_mul(diff).ok_or(StatsError)?)
            .ok_or(StatsError)?;
    }
    // `x` is already in `10^8` ticks, so the unitless variance is `var(x) / 1e8`.
    let den = n
        .checked_mul(n)
        .and_then(|value| value.checked_mul(n - 1))
        .and_then(|value| value.checked_mul(SCALE))
        .ok_or(StatsError)?;
    let var_ticks = acc / den;
    let floored = var_ticks.max(i128::from(VAR_FLOOR_TICKS));
    i64::try_from(floored).map_err(|_| StatsError)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn near_hurdle(got: i64, expect_hundredths: i64) {
        let got_hundredths = got / 1_000_000;
        assert!(
            (got_hundredths - expect_hundredths).abs() <= 1,
            "hurdle {got} is not {expect_hundredths}/100"
        );
    }

    #[test]
    fn the_n202_bracket_is_the_published_2_7688() {
        let bracket = selection_bracket_q(202).unwrap();
        let ten_thousandths = bracket * 10_000 / Q;
        assert!(
            (ten_thousandths - 27_688).abs() <= 2,
            "bracket {ten_thousandths}"
        );
    }

    #[test]
    fn planning_hurdles_match_section_5_2() {
        let var = |sd_hundredths: i64| sd_hundredths * sd_hundredths * 10_000;
        let normal = (0, 300_000_000);
        let fat = (-50_000_000, 800_000_000);
        near_hurdle(
            dsr_hurdle_sr_ann(202, var(25), 1351, normal.0, normal.1)
                .unwrap()
                .unwrap(),
            155,
        );
        near_hurdle(
            dsr_hurdle_sr_ann(202, var(50), 1351, normal.0, normal.1)
                .unwrap()
                .unwrap(),
            224,
        );
        near_hurdle(
            dsr_hurdle_sr_ann(202, var(75), 1351, normal.0, normal.1)
                .unwrap()
                .unwrap(),
            294,
        );
        near_hurdle(
            dsr_hurdle_sr_ann(202, var(25), 1351, fat.0, fat.1)
                .unwrap()
                .unwrap(),
            157,
        );
        near_hurdle(
            dsr_hurdle_sr_ann(202, var(25), 1321, normal.0, normal.1)
                .unwrap()
                .unwrap(),
            156,
        );
        near_hurdle(
            dsr_hurdle_sr_ann(202, var(50), 1321, fat.0, fat.1)
                .unwrap()
                .unwrap(),
            229,
        );
    }

    #[test]
    fn cross_trial_variance_is_the_sharpe_sample_over_1e8() {
        let flat = sr_var_ann_ticks(&[vec![1, -1, 1, -1]]).unwrap();
        assert_eq!(flat, 25_000_000);
        let up = vec![1_000_000i64, -200_000, 1_000_000, -200_000];
        let down = vec![-1_000_000i64, 200_000, -1_000_000, 200_000];
        let s_up = sharpe_of_return_ticks(&up).unwrap().1.unwrap().ticks();
        let s_down = sharpe_of_return_ticks(&down).unwrap().1.unwrap().ticks();
        let diff = i128::from(s_up) - i128::from(s_down);
        let expected = diff * diff / 2 / SCALE;
        assert!(expected > 25_000_000);
        assert_eq!(
            sr_var_ann_ticks(&[up, down]).unwrap(),
            i64::try_from(expected).unwrap()
        );
    }

    #[test]
    fn skew_kurt_small_variance_and_extreme_crash_stay_exact_without_overflow() {
        let (s1, k1) = skew_kurt(&[0, 0, 0, 1])
            .expect("must not overflow")
            .expect("non-zero variance must not return None");
        assert!((s1 - 115_470_054).abs() <= 20, "skew [0,0,0,1] got {s1}");
        assert!((k1 - 233_333_333).abs() <= 20, "kurt [0,0,0,1] got {k1}");

        let (s10, k10) = skew_kurt(&[0, 0, 0, 10]).unwrap().unwrap();
        assert!((s10 - 115_470_054).abs() <= 20, "skew [0,0,0,10] got {s10}");
        assert!((k10 - 233_333_333).abs() <= 20, "kurt [0,0,0,10] got {k10}");

        let crash = [-95_000_000i64, 200_000_000, 10_000, 10_000];
        let (sc, kc) = skew_kurt(&crash)
            .expect("extreme crash must not overflow")
            .expect("must return moments");
        assert!(sc > 0 && kc >= 100_000_000, "got skew={sc}, kurt={kc}");
    }

    #[test]
    fn erf_q_large_z_clamps_without_overflow_and_hurdle_handles_positive_skew_asymptote() {
        assert_eq!(phi_q(100_000 * Q).unwrap(), Q);
        assert_eq!(phi_q(-100_000 * Q).unwrap(), 0);
        let hurdle = dsr_hurdle_sr_ann(2, 25_000_000, 30, 500_000_000, 4_500_000_000).unwrap();
        assert!(
            hurdle.is_some(),
            "positive-skew finite-asymptote case must find the reachable DSR >= 0.95 hurdle"
        );
        let sr = hurdle.unwrap();
        let dsr_at = deflated_sharpe(sr, 2, 25_000_000, 30, 500_000_000, 4_500_000_000)
            .unwrap()
            .unwrap();
        assert!(dsr_at >= 95_000_000, "hurdle {sr} gave dsr={dsr_at}");
        if sr > 0 {
            let dsr_below = deflated_sharpe(sr - 1, 2, 25_000_000, 30, 500_000_000, 4_500_000_000)
                .unwrap()
                .unwrap();
            assert!(
                dsr_below <= 95_000_000,
                "hurdle {sr} should be minimal; sr-1 gave {dsr_below}"
            );
        }
    }
}
