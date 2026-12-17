//! Shared integer math and prereg risk/haircut constants for PM1 carry
//! simulation and live paper trading.

use parangsae_core::{Price, Ratio, Side, SCALE};
use parangsae_sim::pm_carry::PmFeeSchedule;
use parangsae_sim::{round_against_trader, FeeBps};

use super::PmSimError;

pub(super) const BPS: i128 = 10_000;

/// Prereg section 3: uniform extra 5-point haircut on the pinned collateral ratio.
pub(super) const EXTRA_HAIRCUT_BPS: u32 = 500;

/// Blueprint section 1 risk rails shared across backtest and live paper trading.
pub(super) const DD_HALT_BPS: u32 = 400;
pub(super) const DD_UNWIND_BPS: u32 = 600;
pub(super) const MMR_HALT_BPS: u64 = 25_000;
pub(super) const MMR_UNWIND_BPS: u64 = 18_000;
pub(super) const MMR_LIQUIDATION_BPS: u64 = 10_500;

/// Pinned collateral ratio minus the prereg extra haircut, floored at 1 bp.
pub(super) const fn haircut_collateral_ratio_bps(collateral_ratio_bps: u32) -> u32 {
    let reduced = collateral_ratio_bps.saturating_sub(EXTRA_HAIRCUT_BPS);
    if reduced < 1 {
        1
    } else {
        reduced
    }
}

/// Zero-bps fee schedule for callers that pass exact per-fill fees to `PmCarryLedger`.
pub(super) const fn pm_fee_schedule(negative_usdt_hourly_rate: Ratio) -> PmFeeSchedule {
    PmFeeSchedule {
        spot_taker_bps: FeeBps(0),
        perp_maker_bps: FeeBps(0),
        perp_taker_bps: FeeBps(0),
        negative_usdt_hourly_rate,
    }
}

/// `floor((numerator - denominator) * 10_000 / denominator)` in bps.
/// Returns `i64::MIN` if `denominator <= 0` or on overflow so an invalid quote
/// never satisfies a non-negative basis floor.
pub(super) fn basis_bps(numerator: Price, denominator: Price) -> i64 {
    let denom = i128::from(denominator.ticks());
    if denom <= 0 {
        return i64::MIN;
    }
    let Some(num) = (i128::from(numerator.ticks()) - denom).checked_mul(BPS) else {
        return i64::MIN;
    };
    i64::try_from(num.div_euclid(denom)).unwrap_or(i64::MIN)
}

/// `base * (1 ± slippage)`, rounded against the trader.
pub(super) fn slipped_price(base: Price, slippage: Ratio, side: Side) -> Result<Price, PmSimError> {
    if base.ticks() <= 0 || slippage.ticks() < 0 || i128::from(slippage.ticks()) >= SCALE {
        return Err(PmSimError::InvalidConfig);
    }
    let (factor, round_up) = match side {
        Side::Buy => (SCALE + i128::from(slippage.ticks()), true),
        Side::Sell => (SCALE - i128::from(slippage.ticks()), false),
    };
    let scaled = i128::from(base.ticks())
        .checked_mul(factor)
        .ok_or(PmSimError::Overflow)?;
    let adjusted = round_against_trader(scaled, SCALE, round_up)?;
    let ticks = i64::try_from(adjusted).map_err(|_| PmSimError::Overflow)?;
    if ticks <= 0 {
        return Err(PmSimError::InvalidConfig);
    }
    Price::from_ticks(ticks).map_err(|_| PmSimError::Overflow)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn haircut_floors_at_one_bp() {
        assert_eq!(haircut_collateral_ratio_bps(9_500), 9_000);
        assert_eq!(haircut_collateral_ratio_bps(500), 1);
        assert_eq!(haircut_collateral_ratio_bps(100), 1);
    }

    #[test]
    fn basis_bps_floors_negative_and_positive_ratios() {
        let spot = Price::from_ticks(10_000 * 100_000_000).unwrap();
        let perp_up = Price::from_ticks(10_005 * 100_000_000).unwrap();
        let perp_down = Price::from_ticks(9_999 * 100_000_000).unwrap();
        assert_eq!(basis_bps(perp_up, spot), 5);
        assert_eq!(basis_bps(perp_down, spot), -1);
    }

    #[test]
    fn slipped_price_rounds_against_trader_on_both_sides() {
        let base = Price::from_ticks(100_000_001).unwrap();
        let slip = Ratio::from_ticks(20_000); // 2 bps
        let buy = slipped_price(base, slip, Side::Buy).unwrap();
        let sell = slipped_price(base, slip, Side::Sell).unwrap();
        assert!(buy.ticks() > base.ticks());
        assert!(sell.ticks() < base.ticks());
    }
}
