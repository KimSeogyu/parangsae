use crate::types::BacktestError;

const SCALE_I128: i128 = parangsae_core::SCALE;

/// Exact GCD-reduced signed rational number `num / den` (`den > 0`).
///
/// Serves as the independent shadow ledger oracle verifying that integer
/// fixed-point accounting never loses or invents value beyond adverse rounding.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Rational128 {
    num: i128,
    den: i128,
}

fn gcd_u128(mut a: u128, mut b: u128) -> u128 {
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

impl Rational128 {
    pub const ZERO: Self = Self { num: 0, den: 1 };

    pub fn new(num: i128, den: i128) -> Result<Self, BacktestError> {
        if den == 0 {
            return Err(BacktestError::DivisionByZero);
        }
        let (n, d) = if den < 0 {
            (
                num.checked_neg().ok_or(BacktestError::ArithmeticOverflow)?,
                den.checked_neg().ok_or(BacktestError::ArithmeticOverflow)?,
            )
        } else {
            (num, den)
        };
        if n == 0 {
            return Ok(Self::ZERO);
        }
        let g = gcd_u128(n.unsigned_abs(), d.unsigned_abs());
        let g_i = i128::try_from(g).map_err(|_| BacktestError::ArithmeticOverflow)?;
        Ok(Self {
            num: n / g_i,
            den: d / g_i,
        })
    }

    pub const fn from_int(v: i128) -> Self {
        Self { num: v, den: 1 }
    }

    /// Converts scale-`10^8` fixed-point ticks into exact units `ticks / 10^8`.
    pub fn from_ticks(ticks: i128) -> Result<Self, BacktestError> {
        Self::new(ticks, SCALE_I128)
    }

    pub const fn num(self) -> i128 {
        self.num
    }

    pub const fn den(self) -> i128 {
        self.den
    }

    pub fn checked_add(self, rhs: Self) -> Result<Self, BacktestError> {
        let g = gcd_u128(self.den.unsigned_abs(), rhs.den.unsigned_abs());
        let g_i = i128::try_from(g).map_err(|_| BacktestError::ArithmeticOverflow)?;
        let d1 = self.den / g_i;
        let d2 = rhs.den / g_i;
        let num = self
            .num
            .checked_mul(d2)
            .and_then(|a| rhs.num.checked_mul(d1).and_then(|b| a.checked_add(b)))
            .ok_or(BacktestError::ArithmeticOverflow)?;
        let den = d1
            .checked_mul(rhs.den)
            .ok_or(BacktestError::ArithmeticOverflow)?;
        Self::new(num, den)
    }

    pub fn checked_sub(self, rhs: Self) -> Result<Self, BacktestError> {
        let neg = Self {
            num: rhs
                .num
                .checked_neg()
                .ok_or(BacktestError::ArithmeticOverflow)?,
            den: rhs.den,
        };
        self.checked_add(neg)
    }

    pub fn checked_mul(self, rhs: Self) -> Result<Self, BacktestError> {
        let g1 = i128::try_from(gcd_u128(self.num.unsigned_abs(), rhs.den.unsigned_abs()))
            .map_err(|_| BacktestError::ArithmeticOverflow)?;
        let g2 = i128::try_from(gcd_u128(rhs.num.unsigned_abs(), self.den.unsigned_abs()))
            .map_err(|_| BacktestError::ArithmeticOverflow)?;
        let num = (self.num / g1)
            .checked_mul(rhs.num / g2)
            .ok_or(BacktestError::ArithmeticOverflow)?;
        let den = (self.den / g2)
            .checked_mul(rhs.den / g1)
            .ok_or(BacktestError::ArithmeticOverflow)?;
        Self::new(num, den)
    }

    pub fn checked_div(self, rhs: Self) -> Result<Self, BacktestError> {
        if rhs.num == 0 {
            return Err(BacktestError::DivisionByZero);
        }
        let inv = Self::new(rhs.den, rhs.num)?;
        self.checked_mul(inv)
    }

    /// Truncates `self * 10^8` toward zero.
    pub fn to_ticks_trunc(self) -> Result<i128, BacktestError> {
        let scaled = self
            .num
            .checked_mul(SCALE_I128)
            .ok_or(BacktestError::ArithmeticOverflow)?;
        Ok(scaled / self.den)
    }

    /// Floor of `self * 10^8` (rounds toward negative infinity).
    pub fn to_ticks_floor(self) -> Result<i128, BacktestError> {
        let scaled = self
            .num
            .checked_mul(SCALE_I128)
            .ok_or(BacktestError::ArithmeticOverflow)?;
        Ok(scaled.div_euclid(self.den))
    }

    /// Exact comparison without losing precision.
    pub fn cmp_exact(self, rhs: Self) -> Result<std::cmp::Ordering, BacktestError> {
        let diff = self.checked_sub(rhs)?;
        Ok(diff.num.cmp(&0))
    }
}
