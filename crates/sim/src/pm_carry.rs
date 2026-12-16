//! Multi-symbol Binance Portfolio Margin carry ledger.
//!
//! One signed USDT balance backs every symbol: spot inventory is collateral
//! after its haircut, and USD-M shorts draw maintenance margin. The balance may
//! go negative, which Portfolio Margin funds as an hourly-interest USDT debt.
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
    /// Signed. Negative is a Portfolio Margin USDT debt that accrues interest.
    pub usdt_balance: Cash,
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

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum PmAccountingError {
    Overflow,
    UnknownSymbol,
    InsufficientSpotQty,
    NotShort,
    ZeroQuantity,
    InvalidConfig,
    InvalidFee,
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
        let usdt = add(self.state.usdt_balance.0, cash_delta)?;
        pos.spot_qty = qty(spot)?;
        pos.fees_paid = Cash(add(pos.fees_paid.0, fee_usdt.0)?);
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
        let mut usdt = sub(self.state.usdt_balance.0, fee_usdt.0)?;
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
                usdt = add(usdt, pnl)?;
                realized = add(realized, pnl)?;
                pos.perp_entry_cost_scaled = pos
                    .perp_entry_cost_scaled
                    .checked_sub(basis)
                    .ok_or(PmAccountingError::Overflow)?;
                pos.perp_short_qty = qty(sub(open, lots)?)?;
            }
        }
        pos.fees_paid = Cash(add(pos.fees_paid.0, fee_usdt.0)?);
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
        let usdt = add(self.state.usdt_balance.0, credit.0)?;
        pos.funding_net = Cash(add(pos.funding_net.0, credit.0)?);
        self.state.usdt_balance = Cash(usdt);
        self.state.positions.insert(symbol.clone(), pos);
        Ok(credit)
    }

    /// Charges `hours` of interest on a negative balance, compounding hourly
    /// with each hour rounded up against the trader. Returns the total charged.
    pub fn accrue_negative_usdt_interest(&mut self, hours: u32) -> Result<Cash, PmAccountingError> {
        let rate = i128::from(self.fees.negative_usdt_hourly_rate.ticks());
        let start = self.state.usdt_balance.0;
        if start >= 0 || rate == 0 {
            return Ok(Cash(0));
        }
        let mut debt = i128::from(start)
            .checked_neg()
            .ok_or(PmAccountingError::Overflow)?;
        for _ in 0..hours {
            let scaled = debt.checked_mul(rate).ok_or(PmAccountingError::Overflow)?;
            let hour = round_against_trader(scaled, SCALE, true)?;
            debt = debt.checked_add(hour).ok_or(PmAccountingError::Overflow)?;
        }
        let balance = fit_i64(debt.checked_neg().ok_or(PmAccountingError::Overflow)?)?;
        let charged = sub(start, balance)?;
        let paid = add(self.state.interest_paid.0, charged)?;
        self.state.usdt_balance = Cash(balance);
        self.state.interest_paid = Cash(paid);
        Ok(Cash(charged))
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
            let unrealized_scaled = pos
                .perp_entry_cost_scaled
                .checked_sub(product(pos.perp_short_qty.ticks(), perp.ticks())?)
                .ok_or(PmAccountingError::Overflow)?;
            let spot_value = div_floor(spot_scaled, SCALE * BPS)?;
            let unrealized = div_floor(unrealized_scaled, SCALE)?;
            total = total
                .checked_add(spot_value)
                .and_then(|t| t.checked_add(unrealized))
                .ok_or(PmAccountingError::Overflow)?;
        }
        Ok(Cash(fit_i64(total)?))
    }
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
