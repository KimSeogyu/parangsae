//! Daily returns, drawdown, turnover, and Sharpe. All of them are integer ratios.

use parangsae_core::{Ratio, SCALE};
use parangsae_sim::{round_against_trader, Cash, SimError};

/// Half-even division. Ties resolve to the even quotient.
pub(crate) fn div_half_even(num: i128, den: i128) -> Result<i128, SimError> {
    if den <= 0 {
        return Err(SimError::Overflow);
    }
    let quot = num.checked_div(den).ok_or(SimError::Overflow)?;
    let rem = num.checked_rem(den).ok_or(SimError::Overflow)?;
    if rem == 0 {
        return Ok(quot);
    }
    let rem_abs = rem.checked_abs().ok_or(SimError::Overflow)?;
    let sign = if num > 0 { 1 } else { -1 };
    let half_cmp = rem_abs.cmp(&(den - rem_abs));
    if half_cmp == std::cmp::Ordering::Less
        || (half_cmp == std::cmp::Ordering::Equal && quot.rem_euclid(2) == 0)
    {
        Ok(quot)
    } else {
        quot.checked_add(sign).ok_or(SimError::Overflow)
    }
}

/// `ceil((peak - equity) * 1e8 / peak)` over the per-bar curve. Never understates drawdown.
pub fn max_drawdown(equity: &[Cash]) -> Result<Ratio, SimError> {
    let mut peak = i128::MIN;
    let mut worst = 0i128;
    for point in equity {
        let value = i128::from(point.0);
        if value > peak {
            peak = value;
        }
        if peak > 0 && value < peak {
            let num = (peak - value)
                .checked_mul(SCALE)
                .ok_or(SimError::Overflow)?;
            let drawdown = round_against_trader(num, peak, true)?;
            if drawdown > worst {
                worst = drawdown;
            }
        }
    }
    Ok(Ratio::from_ticks(
        i64::try_from(worst).map_err(|_| SimError::Overflow)?,
    ))
}

/// Sharpe of consecutive level returns, in `10^8` ticks.
///
/// `levels_ticks[0]` is the baseline (initial cash). Each later value is an
/// end-of-day equity. Daily returns are `trunc((next - prev) * 1e8 / prev)`.
/// `S1 = Σr`, `S2 = Σr²`, `D = n·S2 − S1²`, all in `i128`.
/// `sharpe = sign(S1) · isqrt(S1² · (n−1) · 1e16 · factor / (n·D))`.
/// The annual factor is 365 inside the root. `n < 2` or `D = 0` is `None`.
/// A product that does not fit is [`SimError::Overflow`].
pub fn sharpe_ticks(levels_ticks: &[i64]) -> Result<(Option<Ratio>, Option<Ratio>), SimError> {
    let returns = daily_returns(levels_ticks)?;
    sharpe_of_returns(&returns)
}

/// Sharpe of returns already in `10^8` ticks. The sums are [`sharpe_ticks`].
pub(crate) fn sharpe_of_return_ticks(
    returns: &[i64],
) -> Result<(Option<Ratio>, Option<Ratio>), SimError> {
    sharpe_of_return_ticks_with_factor(returns, 365)
}

/// Sharpe of returns already in `10^8` ticks with an explicit annualization factor
/// (`252` for RTH trading days, `365` for 24/7 calendar days).
pub fn sharpe_of_return_ticks_with_factor(
    returns: &[i64],
    annual_factor: i64,
) -> Result<(Option<Ratio>, Option<Ratio>), SimError> {
    if annual_factor <= 0 {
        return Err(SimError::Negative);
    }
    let wide: Vec<i128> = returns.iter().copied().map(i128::from).collect();
    sharpe_of_returns_with_factor(&wide, i128::from(annual_factor))
}

fn sharpe_of_returns(returns: &[i128]) -> Result<(Option<Ratio>, Option<Ratio>), SimError> {
    sharpe_of_returns_with_factor(returns, 365)
}

fn sharpe_of_returns_with_factor(
    returns: &[i128],
    annual_factor: i128,
) -> Result<(Option<Ratio>, Option<Ratio>), SimError> {
    let n_us = returns.len();
    if n_us < 2 {
        return Ok((None, None));
    }
    let n = i128::try_from(n_us).map_err(|_| SimError::Overflow)?;
    let mut s1: i128 = 0;
    let mut s2: i128 = 0;
    for value in returns {
        s1 = s1.checked_add(*value).ok_or(SimError::Overflow)?;
        s2 = s2
            .checked_add(value.checked_mul(*value).ok_or(SimError::Overflow)?)
            .ok_or(SimError::Overflow)?;
    }
    let square = s1.checked_mul(s1).ok_or(SimError::Overflow)?;
    let d = n
        .checked_mul(s2)
        .and_then(|value| value.checked_sub(square))
        .ok_or(SimError::Overflow)?;
    if d == 0 {
        return Ok((None, None));
    }
    if d < 0 {
        return Err(SimError::Overflow);
    }
    let daily = sharpe_from_sums(s1, n, d, 1)?;
    let annual = sharpe_from_sums(s1, n, d, annual_factor)?;
    Ok((Some(daily), Some(annual)))
}

/// `trunc((next - prev) * 1e8 / prev)` for a positive base level.
pub(crate) fn daily_return_tick(prev: i64, next: i64) -> Result<i64, SimError> {
    if prev <= 0 {
        return Err(SimError::Negative);
    }
    let num = (i128::from(next) - i128::from(prev))
        .checked_mul(SCALE)
        .ok_or(SimError::Overflow)?;
    i64::try_from(num / i128::from(prev)).map_err(|_| SimError::Overflow)
}

/// Consecutive daily returns in `10^8` ticks for positive levels.
pub(crate) fn daily_returns_i64(levels: &[i64]) -> Result<Vec<i64>, SimError> {
    let mut out = Vec::with_capacity(levels.len().saturating_sub(1));
    for pair in levels.windows(2) {
        out.push(daily_return_tick(pair[0], pair[1])?);
    }
    Ok(out)
}

fn daily_returns(levels_ticks: &[i64]) -> Result<Vec<i128>, SimError> {
    let mut out = Vec::with_capacity(levels_ticks.len().saturating_sub(1));
    for pair in levels_ticks.windows(2) {
        let prev = i128::from(pair[0]);
        if prev <= 0 {
            return Err(SimError::Negative);
        }
        let next = i128::from(pair[1]);
        let num = (next - prev).checked_mul(SCALE).ok_or(SimError::Overflow)?;
        out.push(num / prev);
    }
    Ok(out)
}

fn sharpe_from_sums(s1: i128, n: i128, d: i128, factor: i128) -> Result<Ratio, SimError> {
    let quotient = sharpe_quotient(s1, n, d, factor)?;
    let root = u128::try_from(quotient)
        .map_err(|_| SimError::Overflow)?
        .isqrt();
    let signed = if s1 < 0 {
        i128::try_from(root)
            .map_err(|_| SimError::Overflow)?
            .checked_neg()
            .ok_or(SimError::Overflow)?
    } else {
        i128::try_from(root).map_err(|_| SimError::Overflow)?
    };
    Ok(Ratio::from_ticks(
        i64::try_from(signed).map_err(|_| SimError::Overflow)?,
    ))
}

/// `floor(S1² · (n−1) · factor · 1e16 / (n·D))`.
///
/// The `1e16` scale is two `1e8` steps so a long sample stays inside `u128`.
/// The division is the same floor as one ratio.
fn sharpe_quotient(s1: i128, n: i128, d: i128, factor: i128) -> Result<i128, SimError> {
    let squares = n.checked_mul(d).ok_or(SimError::Overflow)?;
    if squares <= 0 {
        return Err(SimError::Overflow);
    }
    let periods = (n - 1).checked_mul(factor).ok_or(SimError::Overflow)?;
    if periods <= 0 {
        return Err(SimError::Overflow);
    }
    let sum2 = s1
        .unsigned_abs()
        .checked_mul(s1.unsigned_abs())
        .ok_or(SimError::Overflow)?;
    let periods = u128::try_from(periods).map_err(|_| SimError::Overflow)?;
    let squares = u128::try_from(squares).map_err(|_| SimError::Overflow)?;
    let scaled = floor_times_scale_sq(sum2, periods, squares)?;
    i128::try_from(scaled).map_err(|_| SimError::Overflow)
}

/// `floor(base * 1e16 / squares)` with `base = sum2 * periods`.
fn floor_times_scale_sq(sum2: u128, periods: u128, squares: u128) -> Result<u128, SimError> {
    let scale = 100_000_000u128;
    let base = sum2.checked_mul(periods).ok_or(SimError::Overflow)?;
    let (quot, rem) = (base / squares, base % squares);
    let rem_scaled = rem.checked_mul(scale).ok_or(SimError::Overflow)?;
    let once = quot
        .checked_mul(scale)
        .ok_or(SimError::Overflow)?
        .checked_add(rem_scaled / squares)
        .ok_or(SimError::Overflow)?;
    let rem = rem_scaled % squares;
    let rem_scaled = rem.checked_mul(scale).ok_or(SimError::Overflow)?;
    once.checked_mul(scale)
        .ok_or(SimError::Overflow)?
        .checked_add(rem_scaled / squares)
        .ok_or(SimError::Overflow)
}

#[cfg(test)]
mod tests {
    use super::{daily_return_tick, daily_returns_i64, div_half_even};
    use parangsae_sim::SimError;

    #[test]
    fn half_even_resolves_ties_to_the_even_quotient() {
        assert_eq!(div_half_even(1, 2).unwrap(), 0);
        assert_eq!(div_half_even(3, 2).unwrap(), 2);
        assert_eq!(div_half_even(5, 2).unwrap(), 2);
        assert_eq!(div_half_even(-1, 2).unwrap(), 0);
        assert_eq!(div_half_even(-3, 2).unwrap(), -2);
        assert_eq!(div_half_even(-5, 2).unwrap(), -2);
    }

    #[test]
    fn daily_returns_match_integer_rules() {
        let tick = 100_000_000i64;
        let levels = [100 * tick, 110 * tick, 99 * tick];
        let returns = daily_returns_i64(&levels).unwrap();
        assert_eq!(returns, vec![10_000_000, -10_000_000]);
        assert_eq!(daily_return_tick(0, tick), Err(SimError::Negative));
    }
}
