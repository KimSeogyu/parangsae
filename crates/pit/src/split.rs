use parangsae_core::UtcDate;

use crate::PitError;

/// Exact positive rational split ratio `numerator / denominator`.
///
/// Forward 10-for-1 split is `SplitRatio::new(10, 1)`.
/// Reverse 1-for-3 split is `SplitRatio::new(1, 3)`.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct SplitRatio {
    numerator: i64,
    denominator: i64,
}

impl SplitRatio {
    pub fn new(numerator: i64, denominator: i64) -> Result<Self, PitError> {
        if numerator <= 0 || denominator <= 0 {
            return Err(PitError::InvalidSplitRatio {
                numerator,
                denominator,
            });
        }
        Ok(Self {
            numerator,
            denominator,
        })
    }

    pub const fn numerator(self) -> i64 {
        self.numerator
    }

    pub const fn denominator(self) -> i64 {
        self.denominator
    }
}

/// Reduced cumulative rational split multiplier.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct SplitFactor {
    pub numerator: i128,
    pub denominator: i128,
}

/// Dated corporate split event.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct SplitEvent {
    pub effective_date: UtcDate,
    pub ratio: SplitRatio,
}

fn gcd_i128(mut a: i128, mut b: i128) -> i128 {
    a = a.saturating_abs();
    b = b.saturating_abs();
    while b != 0 {
        let r = a % b;
        a = b;
        b = r;
    }
    if a == 0 {
        1
    } else {
        a
    }
}

/// Adjusts share count across all splits with `effective_date` in `(shares_end, as_of]`.
///
/// Uses checked `i128` rational arithmetic and truncates toward zero only once at the end.
pub fn adjust_shares_for_splits(
    shares_ticks: i128,
    shares_end: UtcDate,
    as_of: UtcDate,
    splits: &[SplitEvent],
) -> Result<(i128, SplitFactor), PitError> {
    let mut num: i128 = 1;
    let mut den: i128 = 1;
    for sp in splits {
        if sp.effective_date > shares_end && sp.effective_date <= as_of {
            num = num
                .checked_mul(i128::from(sp.ratio.numerator()))
                .ok_or(PitError::ArithmeticOverflow)?;
            den = den
                .checked_mul(i128::from(sp.ratio.denominator()))
                .ok_or(PitError::ArithmeticOverflow)?;
            let g = gcd_i128(num, den);
            num /= g;
            den /= g;
        }
    }
    let scaled = shares_ticks
        .checked_mul(num)
        .ok_or(PitError::ArithmeticOverflow)?;
    let adjusted = scaled
        .checked_div(den)
        .ok_or(PitError::ArithmeticOverflow)?;
    Ok((
        adjusted,
        SplitFactor {
            numerator: num,
            denominator: den,
        },
    ))
}

/// Fails closed when both pre-adjusted prices and raw split events are active.
pub fn check_not_double_adjusted(
    raw_prices_adjusted: bool,
    apply_split_events: bool,
) -> Result<(), PitError> {
    if raw_prices_adjusted && apply_split_events {
        Err(PitError::DoubleSplitAdjustment)
    } else {
        Ok(())
    }
}
