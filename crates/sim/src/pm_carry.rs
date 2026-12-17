//! Multi-symbol Binance Portfolio Margin carry ledger.
//!
//! USDT is split across Cross Margin (`cm_usdt_balance`) and USD-M Futures
//! (`um_usdt_balance`) while maintaining the conservation invariant
//! `cm_usdt_balance + um_usdt_balance == usdt_balance`. Spot inventory is
//! collateral after its haircut, and USD-M shorts draw maintenance margin.
//! Negative Cross Margin USDT or negative effective USD-M USDT beyond the
//! interest-free threshold accrues hourly USDT interest.
//!
//! Every amount is an integer at scale `10^8`. Products use `i128`. A result
//! that does not fit is [`PmAccountingError::Overflow`]. Rounding never favors
//! the trader: payments round up, receipts and valuations round down, and
//! maintenance margin rounds up. A failed operation leaves the state unchanged.

use std::collections::BTreeMap;

use parangsae_core::{Price, Qty, Ratio, Side, Symbol, SCALE};

use crate::round::{
    checked_add, checked_neg, checked_sub, div_floor, fit_i64, notional, product, proportional,
    qty_from_ticks, round_against_trader,
};
pub use crate::round::{
    div_ceil_scale_bps_nonneg, div_floor_scale, div_floor_scale_bps_nonneg, div_u128_by_const,
};
use crate::{Cash, FeeBps};

const BPS: i128 = 10_000;
/// Maintenance margin rate on negative Cross Margin USDT debt (`500` = 5.00%).
pub const CM_BORROW_MAINT_MARGIN_BPS: u32 = 500;

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PmSymbolSpec {
    pub symbol: Symbol,
    /// Haircut applied to spot inventory in adjusted equity. `9_500` is 0.95.
    pub collateral_ratio_bps: u32,
    /// USD-M maintenance margin on short notional. `40` is 0.40%.
    pub maint_margin_bps: u32,
}

/// Explicit cost inputs. There is no `Default`: a zero must be written down.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct PmFeeSchedule {
    pub spot_taker_bps: FeeBps,
    pub perp_maker_bps: FeeBps,
    pub perp_taker_bps: FeeBps,
    /// Hourly interest on a negative USDT balance, scale `10^8`.
    /// Binance quotes this rate with 8 decimals, e.g. `0.00000500` is `500`.
    pub negative_usdt_hourly_rate: Ratio,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct PmPosition {
    pub spot_qty: Qty,
    pub perp_short_qty: Qty,
    /// Sum of `qty * price` over open short lots, scale `10^16`.
    pub perp_entry_cost_scaled: i128,
    pub funding_net: Cash,
    pub fees_paid: Cash,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PmAccountState {
    /// Signed unified USDT balance. Always equals `cm_usdt_balance + um_usdt_balance`.
    pub usdt_balance: Cash,
    /// Cross Margin USDT sub-wallet. Starts at `initial_usdt`; updated by spot
    /// fills, spot fees, explicit transfers, and Cross Margin interest.
    pub cm_usdt_balance: Cash,
    /// USD-M Futures USDT sub-wallet. Starts at `0`; updated by perp realized
    /// PnL, perp fees, funding settlements, explicit transfers, and UM interest.
    pub um_usdt_balance: Cash,
    pub positions: BTreeMap<Symbol, PmPosition>,
    pub interest_paid: Cash,
    pub realized_perp: Cash,
}

impl PmAccountState {
    fn set_subwallets(&mut self, wallets: Subwallets) {
        self.cm_usdt_balance = wallets.cm;
        self.um_usdt_balance = wallets.um;
        self.usdt_balance = wallets.total;
    }
}

#[derive(Clone, Copy)]
struct Subwallets {
    cm: Cash,
    um: Cash,
    total: Cash,
}

impl Subwallets {
    fn new(cm: i64, um: i64) -> Result<Self, PmAccountingError> {
        let total = checked_add(cm, um)?;
        Ok(Self {
            cm: Cash(cm),
            um: Cash(um),
            total: Cash(total),
        })
    }
}

/// Unified maintenance margin ratio.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum PmMmr {
    /// Total maintenance margin is zero, so the ratio is undefined.
    NoMarginRequired,
    /// `10_000` is 1.00x, `25_000` is 2.50x.
    RatioBps(u64),
}

/// Which USD-M Futures USDT balance basis is checked against `um_free_threshold`.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum PmInterestBasis {
    /// Realized wallet balance only (`um_usdt_balance`), matching Binance Portfolio
    /// Margin daily negative-balance interest on wallet deficits.
    RealizedWalletOnly,
    /// Realized wallet balance plus floored unrealized perp PnL (`um_effective_usdt`),
    /// a conservative stress bound.
    IncludeUnrealizedUmPnl,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct SpecialDividendSettlement {
    pub perp_cash: Cash,
    pub spot_cash: Cash,
    pub withholding_drag: Cash,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum PmAccountingError {
    Overflow,
    UnknownSymbol,
    InsufficientSpotQty,
    InsufficientSubwalletBalance,
    NotShort,
    ZeroQuantity,
    InvalidConfig,
    InvalidFee,
    InvalidPrice,
    InvalidTransferAmount,
    MissingMark,
    NonPositiveEquity,
}

impl From<crate::SimError> for PmAccountingError {
    fn from(error: crate::SimError) -> Self {
        match error {
            crate::SimError::Overflow | crate::SimError::Negative => Self::Overflow,
            crate::SimError::ZeroQty => Self::ZeroQuantity,
        }
    }
}

fn funding_credit(short: Qty, mark: Price, rate: Ratio) -> Result<Cash, PmAccountingError> {
    Ok(Cash(crate::ledger::funding_amount(
        -short.ticks(),
        mark.ticks(),
        rate.ticks(),
    )?))
}

/// Spot and perp marks per symbol: `(spot_mark, perp_mark)`.
pub type PmMarks = BTreeMap<Symbol, (Price, Price)>;

/// The sole writer of a Portfolio Margin carry account.
#[derive(Debug)]
pub struct PmCarryLedger {
    state: PmAccountState,
    specs: BTreeMap<Symbol, PmSymbolSpec>,
    fees: PmFeeSchedule,
}

impl PmCarryLedger {
    pub fn new(
        initial_usdt: Cash,
        specs: BTreeMap<Symbol, PmSymbolSpec>,
        fees: PmFeeSchedule,
    ) -> Result<Self, PmAccountingError> {
        let spec_ok = |(key, spec): (&Symbol, &PmSymbolSpec)| {
            *key == spec.symbol
                && (1..=10_000).contains(&spec.collateral_ratio_bps)
                && (1..10_000).contains(&spec.maint_margin_bps)
        };
        let fee_ok = |fee: FeeBps| fee.0 < 10_000;
        let rate = fees.negative_usdt_hourly_rate.ticks();
        if initial_usdt.0 < 0
            || specs.is_empty()
            || !specs.iter().all(spec_ok)
            || ![
                fees.spot_taker_bps,
                fees.perp_maker_bps,
                fees.perp_taker_bps,
            ]
            .into_iter()
            .all(fee_ok)
            || !(0..SCALE).contains(&i128::from(rate))
        {
            return Err(PmAccountingError::InvalidConfig);
        }
        let flat = PmPosition {
            spot_qty: qty_from_ticks(0)?,
            perp_short_qty: qty_from_ticks(0)?,
            perp_entry_cost_scaled: 0,
            funding_net: Cash(0),
            fees_paid: Cash(0),
        };
        let wallets = Subwallets::new(initial_usdt.0, 0)?;
        let positions = specs.keys().map(|s| (s.clone(), flat)).collect();
        Ok(Self {
            state: PmAccountState {
                usdt_balance: wallets.total,
                cm_usdt_balance: wallets.cm,
                um_usdt_balance: wallets.um,
                positions,
                interest_paid: Cash(0),
                realized_perp: Cash(0),
            },
            specs,
            fees,
        })
    }

    pub fn state(&self) -> &PmAccountState {
        &self.state
    }

    pub fn fees(&self) -> &PmFeeSchedule {
        &self.fees
    }

    /// Buys pay `ceil(notional) + fee`; sells receive `floor(notional) - fee`.
    pub fn apply_spot_fill(
        &mut self,
        symbol: &Symbol,
        side: Side,
        qty_in: Qty,
        price: Price,
        fee_usdt: Cash,
    ) -> Result<(), PmAccountingError> {
        check_fill(qty_in, fee_usdt)?;
        check_price(price)?;
        let mut pos: PmPosition = self.position(symbol)?;
        let (cash_delta, spot) = match side {
            Side::Buy => {
                let paid = checked_add(notional(price, qty_in, true)?, fee_usdt.0)?;
                (
                    checked_neg(paid)?,
                    checked_add(pos.spot_qty.ticks(), qty_in.ticks())?,
                )
            }
            Side::Sell => {
                if qty_in > pos.spot_qty {
                    return Err(PmAccountingError::InsufficientSpotQty);
                }
                let received = checked_sub(notional(price, qty_in, false)?, fee_usdt.0)?;
                (received, checked_sub(pos.spot_qty.ticks(), qty_in.ticks())?)
            }
        };
        let wallets = Subwallets::new(
            checked_add(self.state.cm_usdt_balance.0, cash_delta)?,
            self.state.um_usdt_balance.0,
        )?;
        pos.spot_qty = qty_from_ticks(spot)?;
        pos.fees_paid = Cash(checked_add(pos.fees_paid.0, fee_usdt.0)?);
        self.state.set_subwallets(wallets);
        if let Some(slot) = self.state.positions.get_mut(symbol) {
            *slot = pos;
        }
        Ok(())
    }

    /// `Sell` opens or adds to the short. `Buy` reduces it and realizes
    /// `floor((proportional entry cost - qty * price) / SCALE)` into USDT.
    pub fn apply_perp_fill(
        &mut self,
        symbol: &Symbol,
        side: Side,
        qty_in: Qty,
        price: Price,
        fee_usdt: Cash,
    ) -> Result<(), PmAccountingError> {
        check_fill(qty_in, fee_usdt)?;
        check_price(price)?;
        let mut pos: PmPosition = self.position(symbol)?;
        let lots = qty_in.ticks();
        let mut um_usdt = i128::from(self.state.um_usdt_balance.0)
            .checked_sub(i128::from(fee_usdt.0))
            .ok_or(PmAccountingError::Overflow)?;
        let mut realized = self.state.realized_perp.0;
        match side {
            Side::Sell => {
                pos.perp_entry_cost_scaled = pos
                    .perp_entry_cost_scaled
                    .checked_add(product(lots, price.ticks())?)
                    .ok_or(PmAccountingError::Overflow)?;
                pos.perp_short_qty =
                    qty_from_ticks(checked_add(pos.perp_short_qty.ticks(), lots)?)?;
            }
            Side::Buy => {
                let open = pos.perp_short_qty.ticks();
                if lots > open {
                    return Err(PmAccountingError::NotShort);
                }
                let basis = proportional(pos.perp_entry_cost_scaled, lots, open)?;
                let pnl_scaled = basis
                    .checked_sub(product(lots, price.ticks())?)
                    .ok_or(PmAccountingError::Overflow)?;
                let pnl = fit_i64(div_floor(pnl_scaled, SCALE)?)?;
                um_usdt = um_usdt
                    .checked_add(i128::from(pnl))
                    .ok_or(PmAccountingError::Overflow)?;
                realized = checked_add(realized, pnl)?;
                pos.perp_entry_cost_scaled = pos
                    .perp_entry_cost_scaled
                    .checked_sub(basis)
                    .ok_or(PmAccountingError::Overflow)?;
                pos.perp_short_qty = qty_from_ticks(checked_sub(open, lots)?)?;
            }
        }
        let wallets = Subwallets::new(self.state.cm_usdt_balance.0, fit_i64(um_usdt)?)?;
        pos.fees_paid = Cash(checked_add(pos.fees_paid.0, fee_usdt.0)?);
        self.state.set_subwallets(wallets);
        self.state.realized_perp = Cash(realized);
        if let Some(slot) = self.state.positions.get_mut(symbol) {
            *slot = pos;
        }
        Ok(())
    }

    /// Settles one funding interval on the open short. Positive `rate` credits
    /// the short (rounded down); negative `rate` debits it (rounded up).
    pub fn apply_funding(
        &mut self,
        symbol: &Symbol,
        mark: Price,
        rate: Ratio,
    ) -> Result<Cash, PmAccountingError> {
        check_price(mark)?;
        let mut pos: PmPosition = self.position(symbol)?;
        let credit = funding_credit(pos.perp_short_qty, mark, rate)?;
        let wallets = Subwallets::new(
            self.state.cm_usdt_balance.0,
            checked_add(self.state.um_usdt_balance.0, credit.0)?,
        )?;
        pos.funding_net = Cash(checked_add(pos.funding_net.0, credit.0)?);
        self.state.set_subwallets(wallets);
        if let Some(slot) = self.state.positions.get_mut(symbol) {
            *slot = pos;
        }
        Ok(credit)
    }

    pub fn apply_special_dividend(
        &mut self,
        symbol: &Symbol,
        mark: Price,
        rate: Ratio,
        dividend_withholding_bps: u32,
    ) -> Result<SpecialDividendSettlement, PmAccountingError> {
        if i128::from(dividend_withholding_bps) > BPS {
            return Err(PmAccountingError::InvalidConfig);
        }
        check_price(mark)?;
        let mut pos: PmPosition = self.position(symbol)?;
        let perp_cash = funding_credit(pos.perp_short_qty, mark, rate)?;
        let (spot_cash, withholding_drag) = if rate.ticks() < 0 && pos.spot_qty.ticks() > 0 {
            let abs_rate = i128::from(rate.ticks())
                .checked_neg()
                .ok_or(PmAccountingError::Overflow)?;
            let gross_scaled = product(pos.spot_qty.ticks(), mark.ticks())?
                .checked_mul(abs_rate)
                .ok_or(PmAccountingError::Overflow)?;
            let denom = SCALE
                .checked_mul(SCALE)
                .and_then(|v| v.checked_mul(BPS))
                .ok_or(PmAccountingError::Overflow)?;
            let withholding = i128::from(dividend_withholding_bps);
            let net_bps = BPS - withholding;
            let spot_ticks = fit_i64(div_floor(
                gross_scaled
                    .checked_mul(net_bps)
                    .ok_or(PmAccountingError::Overflow)?,
                denom,
            )?)?;
            let drag_ticks = fit_i64(round_against_trader(
                gross_scaled
                    .checked_mul(withholding)
                    .ok_or(PmAccountingError::Overflow)?,
                denom,
                true,
            )?)?;
            (Cash(spot_ticks), Cash(drag_ticks))
        } else {
            (Cash(0), Cash(0))
        };
        let net_cash = checked_add(perp_cash.0, spot_cash.0)?;
        let wallets = Subwallets::new(
            checked_add(self.state.cm_usdt_balance.0, spot_cash.0)?,
            checked_add(self.state.um_usdt_balance.0, perp_cash.0)?,
        )?;
        pos.funding_net = Cash(checked_add(pos.funding_net.0, net_cash)?);
        self.state.set_subwallets(wallets);
        if let Some(slot) = self.state.positions.get_mut(symbol) {
            *slot = pos;
        }
        Ok(SpecialDividendSettlement {
            perp_cash,
            spot_cash,
            withholding_drag,
        })
    }

    /// Transfers positive USDT from Cross Margin to USD-M Futures, preserving
    /// total `usdt_balance`.
    pub fn transfer_usdt_cm_to_um(&mut self, amount: Cash) -> Result<(), PmAccountingError> {
        let (cm, um) = transfer(
            self.state.cm_usdt_balance,
            self.state.um_usdt_balance,
            amount,
        )?;
        let wallets = Subwallets::new(cm.0, um.0)?;
        self.state.set_subwallets(wallets);
        Ok(())
    }

    /// Transfers positive USDT from USD-M Futures to Cross Margin, preserving
    /// total `usdt_balance`.
    pub fn transfer_usdt_um_to_cm(&mut self, amount: Cash) -> Result<(), PmAccountingError> {
        let (um, cm) = transfer(
            self.state.um_usdt_balance,
            self.state.cm_usdt_balance,
            amount,
        )?;
        let wallets = Subwallets::new(cm.0, um.0)?;
        self.state.set_subwallets(wallets);
        Ok(())
    }

    /// Binance Portfolio Margin Auto-Repay / Fund Auto-Collection: sweeps free
    /// USDT from Cross Margin to cover a negative USD-M wallet balance (or from
    /// USD-M to cover a negative Cross Margin balance), preserving total
    /// `usdt_balance`. Returns the transferred amount (`Cash(0)` if no sweep).
    pub fn auto_repay_subwallets(&mut self) -> Result<Cash, PmAccountingError> {
        let cm = self.state.cm_usdt_balance.0;
        let um = self.state.um_usdt_balance.0;
        if cm > 0 && um < 0 {
            let amt = sweep_amount(cm, um)?;
            if amt.0 > 0 {
                self.transfer_usdt_cm_to_um(amt)?;
            }
            Ok(amt)
        } else if um > 0 && cm < 0 {
            let amt = sweep_amount(um, cm)?;
            if amt.0 > 0 {
                self.transfer_usdt_um_to_cm(amt)?;
            }
            Ok(amt)
        } else {
            Ok(Cash(0))
        }
    }

    /// `um_usdt_balance + sum(unrealized_perp_pnl)` across open perp shorts,
    /// with each symbol's unrealized PnL floored.
    pub fn um_effective_usdt(&self, marks: &PmMarks) -> Result<Cash, PmAccountingError> {
        let mut total = i128::from(self.state.um_usdt_balance.0);
        for (symbol, pos) in &self.state.positions {
            if pos.perp_short_qty.ticks() == 0 {
                continue;
            }
            let (_, perp) = mark(marks, symbol)?;
            total = total
                .checked_add(unrealized_perp_pnl(pos, perp)?)
                .ok_or(PmAccountingError::Overflow)?;
        }
        Ok(Cash(fit_i64(total)?))
    }

    /// Charges `hours` of compounding hourly interest on negative Cross Margin
    /// USDT (`cm_usdt_balance < 0`) and on USD-M Futures negative balance past
    /// `um_free_threshold` under `basis`.
    pub fn accrue_subwallet_interest(
        &mut self,
        hours: u32,
        marks: &PmMarks,
        um_free_threshold: Cash,
        basis: PmInterestBasis,
    ) -> Result<Cash, PmAccountingError> {
        if um_free_threshold.0 < 0 {
            return Err(PmAccountingError::InvalidConfig);
        }
        let um_balance = match basis {
            PmInterestBasis::RealizedWalletOnly => i128::from(self.state.um_usdt_balance.0),
            PmInterestBasis::IncludeUnrealizedUmPnl => i128::from(self.um_effective_usdt(marks)?.0),
        };
        let rate = i128::from(self.fees.negative_usdt_hourly_rate.ticks());
        let cm_debt = i128::from(self.state.cm_usdt_balance.0)
            .checked_neg()
            .ok_or(PmAccountingError::Overflow)?;
        let um_debt = um_balance
            .checked_add(i128::from(um_free_threshold.0))
            .and_then(i128::checked_neg)
            .ok_or(PmAccountingError::Overflow)?;
        let cm_charged = compound_interest(cm_debt, rate, hours)?;
        let um_charged = compound_interest(um_debt, rate, hours)?;
        let total_charged = checked_add(cm_charged, um_charged)?;
        let wallets = Subwallets::new(
            checked_sub(self.state.cm_usdt_balance.0, cm_charged)?,
            checked_sub(self.state.um_usdt_balance.0, um_charged)?,
        )?;
        let paid = checked_add(self.state.interest_paid.0, total_charged)?;
        self.state.set_subwallets(wallets);
        self.state.interest_paid = Cash(paid);
        Ok(Cash(total_charged))
    }

    /// `usdt_balance + spot value + perp unrealized PnL`, valuations floored.
    pub fn total_equity(&self, marks: &PmMarks) -> Result<Cash, PmAccountingError> {
        self.equity(marks, |_| BPS)
    }

    /// Like [`Self::total_equity`] with spot value cut by `collateral_ratio_bps`.
    pub fn adjusted_equity(&self, marks: &PmMarks) -> Result<Cash, PmAccountingError> {
        self.equity(marks, |spec| i128::from(spec.collateral_ratio_bps))
    }

    /// Sum over symbols of `ceil(short notional at perp mark * maint_margin_bps / 10_000)`
    /// plus `ceil(cm_debt * CM_BORROW_MAINT_MARGIN_BPS / 10_000)` when Cross Margin USDT is negative.
    pub fn total_maint_margin(&self, marks: &PmMarks) -> Result<Cash, PmAccountingError> {
        let mut total = 0i128;
        for entry in self.open_positions() {
            let (symbol, pos, spec) = entry?;
            let (_, perp) = mark(marks, symbol)?;
            let scaled = product(pos.perp_short_qty.ticks(), perp.ticks())?
                .checked_mul(i128::from(spec.maint_margin_bps))
                .ok_or(PmAccountingError::Overflow)?;
            let margin = round_against_trader(scaled, SCALE * BPS, true)?;
            total = total
                .checked_add(margin)
                .ok_or(PmAccountingError::Overflow)?;
        }
        if self.state.cm_usdt_balance.0 < 0 {
            let cm_debt = i128::from(self.state.cm_usdt_balance.0)
                .checked_neg()
                .ok_or(PmAccountingError::Overflow)?;
            let scaled = cm_debt
                .checked_mul(i128::from(CM_BORROW_MAINT_MARGIN_BPS))
                .ok_or(PmAccountingError::Overflow)?;
            let cm_margin = round_against_trader(scaled, BPS, true)?;
            total = total
                .checked_add(cm_margin)
                .ok_or(PmAccountingError::Overflow)?;
        }
        Ok(Cash(fit_i64(total)?))
    }

    /// `floor(max(adjusted_equity, 0) * 10_000 / total_maint_margin)`.
    /// An insolvent account (`adjusted_equity < 0`) never returns `NoMarginRequired`.
    pub fn uni_mmr(&self, marks: &PmMarks) -> Result<PmMmr, PmAccountingError> {
        let margin = self.total_maint_margin(marks)?.0;
        let adjusted = self.adjusted_equity(marks)?.0;
        if margin == 0 {
            return if adjusted < 0 {
                Ok(PmMmr::RatioBps(0))
            } else {
                Ok(PmMmr::NoMarginRequired)
            };
        }
        let equity = i128::from(adjusted.max(0));
        let ratio =
            equity.checked_mul(BPS).ok_or(PmAccountingError::Overflow)? / i128::from(margin);
        u64::try_from(ratio)
            .map(PmMmr::RatioBps)
            .map_err(|_| PmAccountingError::Overflow)
    }

    /// The symbol's gross exposure (spot value + short notional) as a share of
    /// the account's gross exposure, rounded up. `0` when the account is flat.
    pub fn symbol_notional_share_bps(
        &self,
        symbol: &Symbol,
        marks: &PmMarks,
    ) -> Result<u64, PmAccountingError> {
        if !self.specs.contains_key(symbol) {
            return Err(PmAccountingError::UnknownSymbol);
        }
        let mut target = 0i128;
        let mut total = 0i128;
        for entry in self.open_positions() {
            let (key, pos, _) = entry?;
            let (spot, perp) = mark(marks, key)?;
            let gross = product(pos.spot_qty.ticks(), spot.ticks())?
                .checked_add(product(pos.perp_short_qty.ticks(), perp.ticks())?)
                .ok_or(PmAccountingError::Overflow)?;
            total = total
                .checked_add(gross)
                .ok_or(PmAccountingError::Overflow)?;
            if key == symbol {
                target = gross;
            }
        }
        if total == 0 {
            return Ok(0);
        }
        let share = round_against_trader(
            target.checked_mul(BPS).ok_or(PmAccountingError::Overflow)?,
            total,
            true,
        )?;
        u64::try_from(share).map_err(|_| PmAccountingError::Overflow)
    }

    /// `floor(usdt_balance * 10_000 / total_equity)`. Negative when in debt.
    pub fn usdt_buffer_bps(&self, marks: &PmMarks) -> Result<i64, PmAccountingError> {
        let equity = self.total_equity(marks)?.0;
        if equity <= 0 {
            return Err(PmAccountingError::NonPositiveEquity);
        }
        let scaled = i128::from(self.state.usdt_balance.0)
            .checked_mul(BPS)
            .ok_or(PmAccountingError::Overflow)?;
        Ok(fit_i64(div_floor(scaled, i128::from(equity))?)?)
    }

    fn position(&self, symbol: &Symbol) -> Result<PmPosition, PmAccountingError> {
        self.state
            .positions
            .get(symbol)
            .copied()
            .ok_or(PmAccountingError::UnknownSymbol)
    }

    /// Positions holding spot or a short. Only these need marks.
    fn open_positions(
        &self,
    ) -> impl Iterator<Item = Result<(&Symbol, &PmPosition, &PmSymbolSpec), PmAccountingError>>
    {
        self.state.positions.iter().filter_map(|(symbol, pos)| {
            let open = pos.spot_qty.ticks() != 0 || pos.perp_short_qty.ticks() != 0;
            open.then(|| {
                self.specs
                    .get(symbol)
                    .map(|spec| (symbol, pos, spec))
                    .ok_or(PmAccountingError::UnknownSymbol)
            })
        })
    }

    fn equity(
        &self,
        marks: &PmMarks,
        haircut_bps: impl Fn(&PmSymbolSpec) -> i128,
    ) -> Result<Cash, PmAccountingError> {
        let mut total = i128::from(self.state.usdt_balance.0);
        for entry in self.open_positions() {
            let (symbol, pos, spec) = entry?;
            let (spot, perp) = mark(marks, symbol)?;
            let spot_scaled = product(pos.spot_qty.ticks(), spot.ticks())?
                .checked_mul(haircut_bps(spec))
                .ok_or(PmAccountingError::Overflow)?;
            let spot_value = div_floor(spot_scaled, SCALE * BPS)?;
            let unrealized = unrealized_perp_pnl(pos, perp)?;
            total = total
                .checked_add(spot_value)
                .and_then(|t| t.checked_add(unrealized))
                .ok_or(PmAccountingError::Overflow)?;
        }
        Ok(Cash(fit_i64(total)?))
    }
}

fn sweep_amount(donor: i64, deficit: i64) -> Result<Cash, PmAccountingError> {
    let need = i128::from(deficit)
        .checked_neg()
        .ok_or(PmAccountingError::Overflow)?;
    Ok(Cash(fit_i64(i128::from(donor).min(need))?))
}

fn transfer(from: Cash, to: Cash, amount: Cash) -> Result<(Cash, Cash), PmAccountingError> {
    if amount.0 <= 0 {
        return Err(PmAccountingError::InvalidTransferAmount);
    }
    if from.0 < amount.0 {
        return Err(PmAccountingError::InsufficientSubwalletBalance);
    }
    let next_from = checked_sub(from.0, amount.0)?;
    let next_to = checked_add(to.0, amount.0)?;
    Ok((Cash(next_from), Cash(next_to)))
}

fn unrealized_perp_pnl(pos: &PmPosition, perp: Price) -> Result<i128, PmAccountingError> {
    let scaled = pos
        .perp_entry_cost_scaled
        .checked_sub(product(pos.perp_short_qty.ticks(), perp.ticks())?)
        .ok_or(PmAccountingError::Overflow)?;
    Ok(div_floor(scaled, SCALE)?)
}

fn compound_interest(start_debt: i128, rate: i128, hours: u32) -> Result<i64, PmAccountingError> {
    if start_debt <= 0 || rate == 0 || hours == 0 {
        return Ok(0);
    }
    let mut debt = start_debt;
    for _ in 0..hours {
        let scaled = debt.checked_mul(rate).ok_or(PmAccountingError::Overflow)?;
        let hour = round_against_trader(scaled, SCALE, true)?;
        debt = debt.checked_add(hour).ok_or(PmAccountingError::Overflow)?;
    }
    let charged = debt
        .checked_sub(start_debt)
        .ok_or(PmAccountingError::Overflow)?;
    Ok(fit_i64(charged)?)
}

fn check_fill(qty_in: Qty, fee: Cash) -> Result<(), PmAccountingError> {
    if qty_in.ticks() == 0 {
        return Err(PmAccountingError::ZeroQuantity);
    }
    if fee.0 < 0 {
        return Err(PmAccountingError::InvalidFee);
    }
    Ok(())
}

fn check_price(price: Price) -> Result<(), PmAccountingError> {
    if price.ticks() <= 0 {
        return Err(PmAccountingError::InvalidPrice);
    }
    Ok(())
}

fn mark(marks: &PmMarks, symbol: &Symbol) -> Result<(Price, Price), PmAccountingError> {
    let (spot, perp) = marks
        .get(symbol)
        .copied()
        .ok_or(PmAccountingError::MissingMark)?;
    check_price(spot)?;
    check_price(perp)?;
    Ok((spot, perp))
}

#[cfg(kani)]
mod proofs {
    use super::*;

    fn single_btc_ledger(initial_usdt: i64) -> (Symbol, PmCarryLedger) {
        let btc = Symbol::new("BTCUSDT").unwrap();
        let specs = BTreeMap::from([(
            btc.clone(),
            PmSymbolSpec {
                symbol: btc.clone(),
                collateral_ratio_bps: 9_500,
                maint_margin_bps: 40,
            },
        )]);
        let fees = PmFeeSchedule {
            spot_taker_bps: FeeBps(10),
            perp_maker_bps: FeeBps(2),
            perp_taker_bps: FeeBps(5),
            negative_usdt_hourly_rate: Ratio::from_ticks(500),
        };
        let ledger = PmCarryLedger::new(Cash(initial_usdt), specs, fees).unwrap();
        (btc, ledger)
    }

    #[kani::proof]
    fn kani_pm_carry_zero_price_rejected() {
        let initial_usdt: i64 = kani::any();
        let qty_ticks: i64 = kani::any();
        let fee_ticks: i64 = kani::any();
        let rate_ticks: i64 = kani::any();
        kani::assume((0..=1_000_000).contains(&initial_usdt));
        kani::assume((1..=1_000_000).contains(&qty_ticks));
        kani::assume((0..=1_000).contains(&fee_ticks));
        kani::assume((-10_000..=10_000).contains(&rate_ticks));

        let (btc, mut ledger) = single_btc_ledger(initial_usdt);
        let before_usdt = ledger.state().usdt_balance;
        let before_cm = ledger.state().cm_usdt_balance;
        let before_um = ledger.state().um_usdt_balance;
        let zero = Price::from_ticks(0).unwrap();
        let qty = Qty::from_ticks(qty_ticks).unwrap();

        assert_eq!(
            ledger.apply_spot_fill(&btc, Side::Buy, qty, zero, Cash(fee_ticks)),
            Err(PmAccountingError::InvalidPrice)
        );
        assert_eq!(
            ledger.apply_perp_fill(&btc, Side::Sell, qty, zero, Cash(fee_ticks)),
            Err(PmAccountingError::InvalidPrice)
        );
        assert_eq!(
            ledger.apply_funding(&btc, zero, Ratio::from_ticks(rate_ticks)),
            Err(PmAccountingError::InvalidPrice)
        );
        assert_eq!(
            ledger.apply_special_dividend(&btc, zero, Ratio::from_ticks(rate_ticks), 3_000),
            Err(PmAccountingError::InvalidPrice)
        );
        assert_eq!(ledger.state().usdt_balance, before_usdt);
        assert_eq!(ledger.state().cm_usdt_balance, before_cm);
        assert_eq!(ledger.state().um_usdt_balance, before_um);
    }

    #[kani::proof]
    fn kani_pm_carry_cm_borrow_maint_margin_and_insolvent_mmr() {
        let initial_usdt: i64 = kani::any();
        let qty_ticks: i64 = kani::any();
        let buy_px_ticks: i64 = kani::any();
        let crash_px_ticks: i64 = kani::any();
        kani::assume((0..=100).contains(&initial_usdt));
        kani::assume((1_000_000..=10_000_000).contains(&qty_ticks));
        kani::assume((100_000..=1_000_000).contains(&buy_px_ticks));
        kani::assume((1..=50_000).contains(&crash_px_ticks));

        let (btc, mut ledger) = single_btc_ledger(initial_usdt);
        let qty = Qty::from_ticks(qty_ticks).unwrap();
        let buy_px = Price::from_ticks(buy_px_ticks).unwrap();
        ledger
            .apply_spot_fill(&btc, Side::Buy, qty, buy_px, Cash(0))
            .unwrap();
        kani::assume(ledger.state().cm_usdt_balance.0 < 0);

        let crash_px = Price::from_ticks(crash_px_ticks).unwrap();
        let marks = BTreeMap::from([(btc, (crash_px, crash_px))]);
        let mm = ledger.total_maint_margin(&marks).unwrap();
        assert!(mm.0 > 0);

        let adj = ledger.adjusted_equity(&marks).unwrap();
        if adj.0 < 0 {
            assert_eq!(ledger.uni_mmr(&marks).unwrap(), PmMmr::RatioBps(0));
        }
    }

    #[kani::proof]
    fn kani_pm_carry_spot_buy_cash_conservation() {
        let initial_usdt: i64 = kani::any();
        let qty_ticks: i64 = kani::any();
        let price_ticks: i64 = kani::any();
        let fee_ticks: i64 = kani::any();
        kani::assume((0..=1_000_000).contains(&initial_usdt));
        kani::assume((1..=1_000_000).contains(&qty_ticks));
        kani::assume((1..=1_000_000).contains(&price_ticks));
        kani::assume((0..=10_000).contains(&fee_ticks));

        let (btc, mut ledger) = single_btc_ledger(initial_usdt);
        let qty = Qty::from_ticks(qty_ticks).unwrap();
        let price = Price::from_ticks(price_ticks).unwrap();
        ledger
            .apply_spot_fill(&btc, Side::Buy, qty, price, Cash(fee_ticks))
            .unwrap();

        let state = ledger.state();
        assert_eq!(
            state.cm_usdt_balance.0 + state.um_usdt_balance.0,
            state.usdt_balance.0
        );
        let spent = i128::from(initial_usdt - state.usdt_balance.0);
        let notl_paid = spent - i128::from(fee_ticks);
        let exact = i128::from(qty_ticks) * i128::from(price_ticks);
        assert!(notl_paid * SCALE >= exact);
        assert!(notl_paid * SCALE - exact < SCALE);
        assert_eq!(state.positions[&btc].spot_qty, qty);
        assert_eq!(state.positions[&btc].fees_paid, Cash(fee_ticks));
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::SimError;

    #[test]
    fn explicit_error_conversions_preserve_variants() {
        assert_eq!(
            PmAccountingError::from(SimError::ZeroQty),
            PmAccountingError::ZeroQuantity
        );
        assert_eq!(
            PmAccountingError::from(SimError::Overflow),
            PmAccountingError::Overflow
        );
        assert_eq!(
            PmAccountingError::from(SimError::Negative),
            PmAccountingError::Overflow
        );
    }

    #[test]
    fn open_positions_returns_unknown_symbol_if_spec_missing() {
        let btc = Symbol::new("BTCUSDT").unwrap();
        let specs = BTreeMap::from([(
            btc.clone(),
            PmSymbolSpec {
                symbol: btc.clone(),
                collateral_ratio_bps: 9_500,
                maint_margin_bps: 40,
            },
        )]);
        let fees = PmFeeSchedule {
            spot_taker_bps: FeeBps(10),
            perp_maker_bps: FeeBps(2),
            perp_taker_bps: FeeBps(5),
            negative_usdt_hourly_rate: Ratio::from_ticks(500),
        };
        let mut ledger = PmCarryLedger::new(Cash(1_000_000_000), specs, fees).unwrap();
        ledger
            .apply_spot_fill(
                &btc,
                Side::Buy,
                Qty::from_ticks(100_000_000).unwrap(),
                Price::from_ticks(100_000_000).unwrap(),
                Cash(0),
            )
            .unwrap();
        ledger.specs.remove(&btc);
        let marks = BTreeMap::from([(
            btc.clone(),
            (
                Price::from_ticks(100_000_000).unwrap(),
                Price::from_ticks(100_000_000).unwrap(),
            ),
        )]);
        assert_eq!(
            ledger.total_equity(&marks),
            Err(PmAccountingError::UnknownSymbol)
        );
        assert_eq!(
            ledger.total_maint_margin(&marks),
            Err(PmAccountingError::UnknownSymbol)
        );
    }
}
