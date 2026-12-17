//! Rounding and checked fixed-point arithmetic that never favors the trader.

use parangsae_core::{Price, Qty, SCALE};

use crate::types::SimError;

// 10^8 = 2^8 * 5^8, 10^12 = 2^12 * 5^12. Splitting out powers of 2 via right-shift
// reduces `i128 / 10^8` and `i128 / 10^12` to native 64-bit constant-divisor multiply-high
// (`UMULH`), avoiding software `__divti3` calls on aarch64.
const FIVE_POW_8: u64 = 390_625;
const Q64_FIVE_POW_8: u128 = (1u128 << 64) / (FIVE_POW_8 as u128);
const R64_FIVE_POW_8: u128 = (1u128 << 64) % (FIVE_POW_8 as u128);

const FIVE_POW_12: u64 = 244_140_625;
const Q64_FIVE_POW_12: u128 = (1u128 << 64) / (FIVE_POW_12 as u128);
const R64_FIVE_POW_12: u128 = (1u128 << 64) % (FIVE_POW_12 as u128);

/// Divide `num / den`.
///
/// When `pays` is set, the trader pays and the magnitude rounds away from zero.
/// When `pays` is clear, the trader receives and the magnitude rounds toward zero.
/// `den` must be positive.
pub fn round_against_trader(num: i128, den: i128, pays: bool) -> Result<i128, SimError> {
    if den <= 0 {
        return Err(SimError::Overflow);
    }
    let quot = num.checked_div(den).ok_or(SimError::Overflow)?;
    let rem = num.checked_rem(den).ok_or(SimError::Overflow)?;
    if rem == 0 || !pays {
        return Ok(quot);
    }
    let step = if num > 0 { 1 } else { -1 };
    quot.checked_add(step).ok_or(SimError::Overflow)
}

/// Truncate toward negative infinity. Used for mark-to-market.
pub(crate) fn div_floor(num: i128, den: i128) -> Result<i128, SimError> {
    if den <= 0 {
        return Err(SimError::Overflow);
    }
    let quot = num.checked_div(den).ok_or(SimError::Overflow)?;
    let rem = num.checked_rem(den).ok_or(SimError::Overflow)?;
    if rem != 0 && num < 0 {
        quot.checked_sub(1).ok_or(SimError::Overflow)
    } else {
        Ok(quot)
    }
}

pub(crate) fn fit_i64(value: i128) -> Result<i64, SimError> {
    i64::try_from(value).map_err(|_| SimError::Overflow)
}

pub(crate) fn notional(price: Price, qty: Qty, round_up: bool) -> Result<i64, SimError> {
    let value = product(price.ticks(), qty.ticks())?;
    fit_i64(round_against_trader(value, SCALE, round_up)?)
}

/// Floor `(value * part) / whole` without widening the already-scaled value.
pub(crate) fn proportional(value: i128, part: i64, whole: i64) -> Result<i128, SimError> {
    if whole <= 0 {
        return Err(SimError::Overflow);
    }
    if value < 0 || part < 0 {
        return Err(SimError::Negative);
    }
    let (part, whole) = (i128::from(part), i128::from(whole));
    (value / whole)
        .checked_mul(part)
        .and_then(|a| (value % whole).checked_mul(part).map(|r| (a, r)))
        .and_then(|(a, r)| a.checked_add(r / whole))
        .ok_or(SimError::Overflow)
}

pub(crate) fn product(a: i64, b: i64) -> Result<i128, SimError> {
    i128::from(a)
        .checked_mul(i128::from(b))
        .ok_or(SimError::Overflow)
}

pub(crate) fn checked_add(a: i64, b: i64) -> Result<i64, SimError> {
    a.checked_add(b).ok_or(SimError::Overflow)
}

pub(crate) fn checked_sub(a: i64, b: i64) -> Result<i64, SimError> {
    a.checked_sub(b).ok_or(SimError::Overflow)
}

pub(crate) fn checked_neg(a: i64) -> Result<i64, SimError> {
    a.checked_neg().ok_or(SimError::Overflow)
}

pub(crate) fn qty_from_ticks(ticks: i64) -> Result<Qty, SimError> {
    Qty::from_ticks(ticks).map_err(|_| SimError::Negative)
}

#[inline(always)]
pub fn div_u128_by_const<const D: u64, const Q64: u128, const R64: u128>(y: u128) -> u128 {
    const {
        assert!(
            D > 0
                && Q64 == (1u128 << 64) / (D as u128)
                && R64 == (1u128 << 64) % (D as u128)
                && (D as u128) * R64 <= u64::MAX as u128
        );
    }
    let hi = (y >> 64) as u64;
    let lo = y as u64;
    if hi == 0 {
        return u128::from(lo / D);
    }
    if hi < D {
        let mid = u128::from(hi) * R64 + u128::from(lo);
        if mid <= u128::from(u64::MAX) {
            return u128::from(hi) * Q64 + u128::from((mid as u64) / D);
        }
        let rem_lo = (mid as u64) + (R64 as u64);
        return (u128::from(hi) + 1) * Q64 + u128::from(rem_lo / D);
    }
    y / u128::from(D)
}

#[inline(always)]
pub fn div_floor_scale(num: i128) -> i128 {
    if num >= 0 {
        div_u128_by_const::<FIVE_POW_8, Q64_FIVE_POW_8, R64_FIVE_POW_8>((num as u128) >> 8) as i128
    } else {
        let mag = num.unsigned_abs();
        let ceil_q = div_u128_by_const::<FIVE_POW_8, Q64_FIVE_POW_8, R64_FIVE_POW_8>(
            (mag + 99_999_999) >> 8,
        );
        -(ceil_q as i128)
    }
}

#[inline(always)]
pub fn div_floor_scale_bps_nonneg(num: u128) -> i128 {
    div_u128_by_const::<FIVE_POW_12, Q64_FIVE_POW_12, R64_FIVE_POW_12>(num >> 12) as i128
}

#[inline(always)]
pub fn div_ceil_scale_bps_nonneg(num: u128) -> Result<i128, SimError> {
    let shifted = num.checked_add(999_999_999_999).ok_or(SimError::Overflow)? >> 12;
    Ok(div_u128_by_const::<FIVE_POW_12, Q64_FIVE_POW_12, R64_FIVE_POW_12>(shifted) as i128)
}

#[cfg(kani)]
mod proofs {
    use super::*;

    #[kani::proof]
    fn kani_div_floor_scale_matches_exact() {
        let hi: u8 = kani::any();
        let region: u8 = kani::any();
        let delta: u8 = kani::any();
        let rem_idx: u8 = kani::any();
        let neg: bool = kani::any();
        kani::assume(hi <= 3);
        kani::assume(region <= 2);
        kani::assume(delta < 64);
        kani::assume(rem_idx <= 4);
        let lo: u64 = match region {
            0 => u64::from(delta),
            1 => u64::MAX - u64::from(delta),
            _ => (u64::MAX - (R64_FIVE_POW_8 as u64) - 32) + u64::from(delta),
        };
        let rem: u8 = match rem_idx {
            0 => 0,
            1 => 1,
            2 => 128,
            3 => 254,
            _ => 255,
        };
        let mag: u128 = (((u128::from(hi) << 64) | u128::from(lo)) << 8) | u128::from(rem);
        let x: i128 = if neg { -(mag as i128) } else { mag as i128 };
        let q = div_floor_scale(x);
        let prod = q * SCALE;
        assert!(prod <= x);
        assert!(x - prod < SCALE);
    }

    #[kani::proof]
    fn kani_div_scale_bps_matches_exact() {
        let hi: u8 = kani::any();
        let region: u8 = kani::any();
        let delta: u8 = kani::any();
        let rem_idx: u8 = kani::any();
        kani::assume(hi <= 3);
        kani::assume(region <= 2);
        kani::assume(delta < 64);
        kani::assume(rem_idx <= 4);
        let lo: u64 = match region {
            0 => u64::from(delta),
            1 => u64::MAX - u64::from(delta),
            _ => (u64::MAX - (R64_FIVE_POW_12 as u64) - 32) + u64::from(delta),
        };
        let rem: u16 = match rem_idx {
            0 => 0,
            1 => 1,
            2 => 2_048,
            3 => 4_094,
            _ => 4_095,
        };
        let x: u128 = (((u128::from(hi) << 64) | u128::from(lo)) << 12) | u128::from(rem);
        let d: u128 = 1_000_000_000_000;
        let qf = div_floor_scale_bps_nonneg(x) as u128;
        assert!(qf * d <= x);
        assert!(x - qf * d < d);
        let qc = div_ceil_scale_bps_nonneg(x).unwrap() as u128;
        assert!(qc * d >= x);
        assert!(qc * d - x < d);
    }
}

#[cfg(test)]
mod tests {
    use super::{
        div_ceil_scale_bps_nonneg, div_floor, div_floor_scale, div_floor_scale_bps_nonneg,
        proportional, round_against_trader, FIVE_POW_12, FIVE_POW_8,
    };
    use crate::types::SimError;
    use parangsae_core::SCALE;

    #[test]
    fn pays_away_from_zero_and_receipts_toward_zero() {
        assert_eq!(round_against_trader(1, 2, true).unwrap(), 1);
        assert_eq!(round_against_trader(1, 2, false).unwrap(), 0);
        assert_eq!(round_against_trader(-1, 2, true).unwrap(), -1);
        assert_eq!(round_against_trader(-1, 2, false).unwrap(), 0);
        assert_eq!(round_against_trader(-3, 2, true).unwrap(), -2);
        assert_eq!(round_against_trader(-3, 2, false).unwrap(), -1);
        assert_eq!(round_against_trader(4, 2, true).unwrap(), 2);
        assert_eq!(round_against_trader(5, 2, false).unwrap(), 2);
    }

    #[test]
    fn proportional_rejects_non_positive_denominator() {
        assert_eq!(proportional(100, 1, 0), Err(SimError::Overflow));
        assert_eq!(proportional(100, 1, -5), Err(SimError::Overflow));
    }

    #[test]
    fn fast_scale_divisions_match_exact_i128_across_all_word_boundaries() {
        let bps = 10_000i128;
        let scale_cases: [i128; 24] = [
            0,
            1,
            -1,
            99_999_999,
            -99_999_999,
            100_000_000,
            -100_000_000,
            100_000_001,
            -100_000_001,
            (u128::from(u64::MAX) << 8) as i128,
            ((u128::from(u64::MAX) << 8) + 255) as i128,
            ((u128::from(u64::MAX) << 8) + 256) as i128,
            -((u128::from(u64::MAX) << 8) as i128),
            -(((u128::from(u64::MAX) << 8) + 256) as i128),
            (((1u128 << 64) + u128::from(u64::MAX)) << 8) as i128,
            (((10_000u128 << 64) + u128::from(u64::MAX) - 7) << 8) as i128,
            -((((10_000u128 << 64) + u128::from(u64::MAX) - 7) << 8) as i128),
            (((u128::from(FIVE_POW_8 - 1) << 64) + u128::from(u64::MAX)) << 8) as i128,
            (((u128::from(FIVE_POW_8) << 64) + 123_456) << 8) as i128,
            (((u128::from(FIVE_POW_8 + 7) << 64) + u128::from(u64::MAX)) << 8) as i128,
            i128::MAX / 2,
            -(i128::MAX / 2),
            i128::MAX,
            i128::MIN + 1,
        ];
        for x in scale_cases {
            assert_eq!(
                div_floor_scale(x),
                div_floor(x, SCALE).unwrap(),
                "div_floor_scale mismatch at {x}"
            );
        }

        let bps_cases: [u128; 16] = [
            0,
            1,
            999_999_999_999,
            1_000_000_000_000,
            1_000_000_000_001,
            u128::from(u64::MAX) << 12,
            (u128::from(u64::MAX) << 12) + 4095,
            (u128::from(u64::MAX) << 12) + 4096,
            ((1u128 << 64) + u128::from(u64::MAX)) << 12,
            ((50_000u128 << 64) + u128::from(u64::MAX) - 13) << 12,
            ((u128::from(FIVE_POW_12 - 1) << 64) + u128::from(u64::MAX)) << 12,
            ((u128::from(FIVE_POW_12) << 64) + 999) << 12,
            ((u128::from(FIVE_POW_12 + 3) << 64) + u128::from(u64::MAX)) << 12,
            (i128::MAX as u128) / 2,
            (i128::MAX as u128) - 1_000_000_000_000,
            i128::MAX as u128,
        ];
        for x in bps_cases {
            let xi = x as i128;
            assert_eq!(
                div_floor_scale_bps_nonneg(x),
                div_floor(xi, SCALE * bps).unwrap(),
                "div_floor_scale_bps_nonneg mismatch at {x}"
            );
            assert_eq!(
                div_ceil_scale_bps_nonneg(x).unwrap(),
                round_against_trader(xi, SCALE * bps, true).unwrap(),
                "div_ceil_scale_bps_nonneg mismatch at {x}"
            );
        }
    }
}
