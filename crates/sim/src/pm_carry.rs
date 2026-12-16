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

use crate::round::{div_floor, fit_i64, round_against_trader};
use crate::{Cash, FeeBps};

const BPS: i128 = 10_000;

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
pub enum PmAccountingError {
    Overflow,
    UnknownSymbol,
    InsufficientSpotQty,
    InsufficientSubwalletBalance,
    NotShort,
    ZeroQuantity,
    InvalidConfig,
    InvalidFee,
    InvalidTransferAmount,
    MissingMark,
    NonPositiveEquity,
}

impl From<crate::SimError> for PmAccountingError {
    fn from(_: crate::SimError) -> Self {
        Self::Overflow
    }
}

impl From<crate::carry::CarryAccountingError> for PmAccountingError {
    fn from(_: crate::carry::CarryAccountingError) -> Self {
        Self::Overflow
    }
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
            spot_qty: qty(0)?,
            perp_short_qty: qty(0)?,
            perp_entry_cost_scaled: 0,
            funding_net: Cash(0),
            fees_paid: Cash(0),
        };
        let positions = specs.keys().map(|s| (s.clone(), flat)).collect();
        Ok(Self {
            state: PmAccountState {
                usdt_balance: initial_usdt,
                cm_usdt_balance: initial_usdt,
                um_usdt_balance: Cash(0),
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
        let mut pos: PmPosition = self.position(symbol)?;
        let (cash_delta, spot) = match side {
            Side::Buy => {
                let paid = add(notional(price, qty_in, true)?, fee_usdt.0)?;
                (neg(paid)?, add(pos.spot_qty.ticks(), qty_in.ticks())?)
            }
            Side::Sell => {
                if qty_in > pos.spot_qty {
                    return Err(PmAccountingError::InsufficientSpotQty);
                }
                let received = sub(notional(price, qty_in, false)?, fee_usdt.0)?;
                (received, sub(pos.spot_qty.ticks(), qty_in.ticks())?)
            }
        };
        let cm_usdt = add(self.state.cm_usdt_balance.0, cash_delta)?;
        let usdt = add(cm_usdt, self.state.um_usdt_balance.0)?;
        pos.spot_qty = qty(spot)?;
        pos.fees_paid = Cash(add(pos.fees_paid.0, fee_usdt.0)?);
        self.state.cm_usdt_balance = Cash(cm_usdt);
        self.state.usdt_balance = Cash(usdt);
        self.state.positions.insert(symbol.clone(), pos);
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
                pos.perp_short_qty = qty(add(pos.perp_short_qty.ticks(), lots)?)?;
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
                realized = add(realized, pnl)?;
                pos.perp_entry_cost_scaled = pos
                    .perp_entry_cost_scaled
                    .checked_sub(basis)
                    .ok_or(PmAccountingError::Overflow)?;
                pos.perp_short_qty = qty(sub(open, lots)?)?;
            }
        }
        let um_usdt = fit_i64(um_usdt)?;
        let usdt = add(self.state.cm_usdt_balance.0, um_usdt)?;
        pos.fees_paid = Cash(add(pos.fees_paid.0, fee_usdt.0)?);
        self.state.um_usdt_balance = Cash(um_usdt);
        self.state.usdt_balance = Cash(usdt);
        self.state.realized_perp = Cash(realized);
        self.state.positions.insert(symbol.clone(), pos);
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
        let mut pos: PmPosition = self.position(symbol)?;
        let credit = crate::carry::funding_credit(pos.perp_short_qty, mark, rate)?;
        let um_usdt = add(self.state.um_usdt_balance.0, credit.0)?;
        let usdt = add(self.state.cm_usdt_balance.0, um_usdt)?;
        pos.funding_net = Cash(add(pos.funding_net.0, credit.0)?);
        self.state.um_usdt_balance = Cash(um_usdt);
        self.state.usdt_balance = Cash(usdt);
        self.state.positions.insert(symbol.clone(), pos);
        Ok(credit)
    }

    /// Transfers positive USDT from Cross Margin to USD-M Futures, preserving
    /// total `usdt_balance`.
    pub fn transfer_usdt_cm_to_um(&mut self, amount: Cash) -> Result<(), PmAccountingError> {
        let (cm, um) = transfer(
            self.state.cm_usdt_balance,
            self.state.um_usdt_balance,
            amount,
        )?;
        self.state.cm_usdt_balance = cm;
        self.state.um_usdt_balance = um;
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
        self.state.cm_usdt_balance = cm;
        self.state.um_usdt_balance = um;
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
            let need = i128::from(um)
                .checked_neg()
                .ok_or(PmAccountingError::Overflow)?;
            let amt = Cash(fit_i64(i128::from(cm).min(need))?);
            if amt.0 > 0 {
                self.transfer_usdt_cm_to_um(amt)?;
            }
            Ok(amt)
        } else if um > 0 && cm < 0 {
            let need = i128::from(cm)
                .checked_neg()
                .ok_or(PmAccountingError::Overflow)?;
            let amt = Cash(fit_i64(i128::from(um).min(need))?);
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
        let total_charged = add(cm_charged, um_charged)?;
        let cm_usdt = sub(self.state.cm_usdt_balance.0, cm_charged)?;
        let um_usdt = sub(self.state.um_usdt_balance.0, um_charged)?;
        let usdt = add(cm_usdt, um_usdt)?;
        let paid = add(self.state.interest_paid.0, total_charged)?;
        self.state.cm_usdt_balance = Cash(cm_usdt);
        self.state.um_usdt_balance = Cash(um_usdt);
        self.state.usdt_balance = Cash(usdt);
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

    /// Sum over symbols of `ceil(short notional at perp mark * maint_margin_bps / 10_000)`.
    pub fn total_maint_margin(&self, marks: &PmMarks) -> Result<Cash, PmAccountingError> {
        let mut total = 0i128;
        for (symbol, pos, spec) in self.open_positions() {
            let (_, perp) = mark(marks, symbol)?;
            let scaled = product(pos.perp_short_qty.ticks(), perp.ticks())?
                .checked_mul(i128::from(spec.maint_margin_bps))
                .ok_or(PmAccountingError::Overflow)?;
            let margin = round_against_trader(scaled, SCALE * BPS, true)?;
            total = total
                .checked_add(margin)
                .ok_or(PmAccountingError::Overflow)?;
        }
        Ok(Cash(fit_i64(total)?))
    }

    /// `floor(max(adjusted_equity, 0) * 10_000 / total_maint_margin)`.
    pub fn uni_mmr(&self, marks: &PmMarks) -> Result<PmMmr, PmAccountingError> {
        let margin = self.total_maint_margin(marks)?.0;
        if margin == 0 {
            return Ok(PmMmr::NoMarginRequired);
        }
        let equity = i128::from(self.adjusted_equity(marks)?.0.max(0));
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
        for (key, pos, _) in self.open_positions() {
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
    fn open_positions(&self) -> impl Iterator<Item = (&Symbol, &PmPosition, &PmSymbolSpec)> {
        self.state.positions.iter().filter_map(|(symbol, pos)| {
            let open = pos.spot_qty.ticks() != 0 || pos.perp_short_qty.ticks() != 0;
            open.then(|| (symbol, pos, &self.specs[symbol]))
        })
    }

    fn equity(
        &self,
        marks: &PmMarks,
        haircut_bps: impl Fn(&PmSymbolSpec) -> i128,
    ) -> Result<Cash, PmAccountingError> {
        let mut total = i128::from(self.state.usdt_balance.0);
        for (symbol, pos, spec) in self.open_positions() {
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

fn transfer(from: Cash, to: Cash, amount: Cash) -> Result<(Cash, Cash), PmAccountingError> {
    if amount.0 <= 0 {
        return Err(PmAccountingError::InvalidTransferAmount);
    }
    if from.0 < amount.0 {
        return Err(PmAccountingError::InsufficientSubwalletBalance);
    }
    let next_from = sub(from.0, amount.0)?;
    let next_to = add(to.0, amount.0)?;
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

fn mark(marks: &PmMarks, symbol: &Symbol) -> Result<(Price, Price), PmAccountingError> {
    marks
        .get(symbol)
        .copied()
        .ok_or(PmAccountingError::MissingMark)
}

fn notional(price: Price, qty_in: Qty, round_up: bool) -> Result<i64, PmAccountingError> {
    let value = product(price.ticks(), qty_in.ticks())?;
    Ok(fit_i64(round_against_trader(value, SCALE, round_up)?)?)
}

/// Floor `(value * part) / whole` without widening the already-scaled value.
fn proportional(value: i128, part: i64, whole: i64) -> Result<i128, PmAccountingError> {
    let (part, whole) = (i128::from(part), i128::from(whole));
    (value / whole)
        .checked_mul(part)
        .and_then(|a| (value % whole).checked_mul(part).map(|r| (a, r)))
        .and_then(|(a, r)| a.checked_add(r / whole))
        .ok_or(PmAccountingError::Overflow)
}

fn product(a: i64, b: i64) -> Result<i128, PmAccountingError> {
    i128::from(a)
        .checked_mul(i128::from(b))
        .ok_or(PmAccountingError::Overflow)
}
fn add(a: i64, b: i64) -> Result<i64, PmAccountingError> {
    a.checked_add(b).ok_or(PmAccountingError::Overflow)
}
fn sub(a: i64, b: i64) -> Result<i64, PmAccountingError> {
    a.checked_sub(b).ok_or(PmAccountingError::Overflow)
}
fn neg(a: i64) -> Result<i64, PmAccountingError> {
    a.checked_neg().ok_or(PmAccountingError::Overflow)
}
fn qty(ticks: i64) -> Result<Qty, PmAccountingError> {
    Qty::from_ticks(ticks).map_err(|_| PmAccountingError::Overflow)
}
