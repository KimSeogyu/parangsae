//! Hyndman-Fan type-7 quantile. The same interpolation R uses by default.

use libm::{ceil, floor};

use crate::error::StrategyError;

/// `h = (n - 1) * p`, then the linear blend of the floor and ceil order stats.
pub(crate) fn type7(values: &[f64], p: f64) -> Result<f64, StrategyError> {
    if values.is_empty() || !(0.0..1.0).contains(&p) {
        return Err(StrategyError::Param("quantile"));
    }
    let mut sorted = values.to_vec();
    sorted.sort_by(|left, right| left.total_cmp(right));
    let n = sorted.len();
    if n == 1 {
        return Ok(sorted[0]);
    }
    let width = u32::try_from(n - 1).map_err(|_| StrategyError::Overflow)?;
    let h = f64::from(width) * p;
    if !h.is_finite() {
        return Err(StrategyError::Param("quantile"));
    }
    let lo = floor(h);
    let hi = ceil(h);
    let lo_ix = index_of(lo, n)?;
    let hi_ix = index_of(hi, n)?;
    let frac = h - lo;
    let value = sorted[lo_ix] + frac * (sorted[hi_ix] - sorted[lo_ix]);
    if value.is_finite() {
        Ok(value)
    } else {
        Err(StrategyError::Param("quantile"))
    }
}

fn index_of(value: f64, len: usize) -> Result<usize, StrategyError> {
    if !value.is_finite() || value < 0.0 {
        return Err(StrategyError::Param("quantile"));
    }
    let bits = value.to_bits();
    let exponent = i32::try_from((bits >> 52) & 0x7ff).map_err(|_| StrategyError::Overflow)?;
    if exponent == 0 {
        return if len == 0 {
            Err(StrategyError::Param("quantile"))
        } else {
            Ok(0)
        };
    }
    let unbiased = exponent - 1023;
    if !(0..64).contains(&unbiased) {
        return Err(StrategyError::Param("quantile"));
    }
    let shift = u32::try_from(unbiased).map_err(|_| StrategyError::Overflow)?;
    let fraction = bits & ((1_u64 << 52) - 1);
    let mantissa = (1_u64 << 52) | fraction;
    let integer = if shift >= 52 {
        mantissa
            .checked_shl(shift - 52)
            .ok_or(StrategyError::Param("quantile"))?
    } else {
        let frac_bits = 52 - shift;
        if fraction & ((1_u64 << frac_bits) - 1) != 0 {
            return Err(StrategyError::Param("quantile"));
        }
        mantissa >> frac_bits
    };
    let index = usize::try_from(integer).map_err(|_| StrategyError::Param("quantile"))?;
    if index >= len {
        Err(StrategyError::Param("quantile"))
    } else {
        Ok(index)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn index_of_decodes_integral_f64_in_constant_time() {
        assert_eq!(index_of(0.0, 1), Ok(0));
        assert_eq!(index_of(-0.0, 1), Ok(0));
        assert_eq!(index_of(1.0, 2), Ok(1));
        assert_eq!(index_of(8_759.0, 8_760), Ok(8_759));
        assert_eq!(
            index_of(8_760.0, 8_760),
            Err(StrategyError::Param("quantile"))
        );
        assert_eq!(index_of(0.0, 0), Err(StrategyError::Param("quantile")));
        assert_eq!(index_of(-1.0, 4), Err(StrategyError::Param("quantile")));
        assert_eq!(index_of(1.5, 4), Err(StrategyError::Param("quantile")));
        assert_eq!(index_of(f64::NAN, 4), Err(StrategyError::Param("quantile")));
        assert_eq!(
            index_of(f64::INFINITY, 4),
            Err(StrategyError::Param("quantile"))
        );
    }

    #[test]
    fn type7_interpolates_order_statistics_exactly() {
        let sample: Vec<f64> = (0..8_760).map(f64::from).collect();
        let q = type7(&sample, 0.75).unwrap();
        assert_eq!(q.to_bits(), (8_759.0_f64 * 0.75).to_bits());
    }
}
