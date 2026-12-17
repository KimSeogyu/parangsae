//! Rounding and checked fixed-point arithmetic that never favors the trader.

use parangsae_core::{Price, Qty, SCALE};

use crate::types::SimError;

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

#[cfg(test)]
mod tests {
    use super::{proportional, round_against_trader};
    use crate::types::SimError;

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
}
