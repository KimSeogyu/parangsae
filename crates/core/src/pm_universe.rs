//! Multi-symbol Portfolio Margin carry universe and per-symbol order rules.
//!
//! Every value is scale-`10^8` fixed point. There is no `f64` and no I/O.
//! A carry position is a Cross Margin spot long hedged by a USD-M perp short,
//! so each symbol carries two order grids: one for spot and one for the perp.
//!
//! The built-in whitelist is [`PmRuleProvenance::AssumedDefault`]. Its
//! increments and minimum notionals are conservative assumptions, not a
//! captured `exchangeInfo` snapshot. A live run must replace them with
//! [`PmRuleProvenance::VerifiedExchangeSnapshot`] rules before it trades.
//!
//! This module does not touch `instrument_spec::BTCUSDT_RULES`. That table is
//! the dated USD-M history for backtests. This one is the live PM universe.

use std::collections::BTreeMap;
use std::fmt;

use crate::fixed::{notional, FixedError, Price, Qty};
use crate::side::Side;
use crate::symbol::{Symbol, SymbolError};
use crate::time::UtcMicros;

/// Basis points in one whole.
const BPS_DENOMINATOR: u32 = 10_000;

/// Default single-symbol cap: 40% of equity.
pub const PM_DEFAULT_MAX_WEIGHT_BPS: u32 = 4_000;

/// Default USDT interest buffer: 15% of equity.
pub const PM_DEFAULT_USDT_BUFFER_BPS: u32 = 1_500;

/// Default number of symbols that may hold a position at once.
pub const PM_DEFAULT_MAX_ACTIVE_SYMBOLS: usize = 5;

const MAX_SYMBOL_WEIGHT_BPS_RANGE: std::ops::RangeInclusive<u32> = 1_000..=5_000;
const USDT_BUFFER_BPS_RANGE: std::ops::RangeInclusive<u32> = 500..=5_000;
const MAX_ACTIVE_SYMBOLS_RANGE: std::ops::RangeInclusive<usize> = 3..=5;

/// Where a [`PmSymbolRule`] came from.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum PmRuleProvenance {
    /// Hand-entered conservative value. Not admitted for live orders.
    AssumedDefault,
    /// Parsed from an exchange snapshot captured at `captured_at`.
    VerifiedExchangeSnapshot {
        captured_at: UtcMicros,
        source: &'static str,
    },
}

/// Order grid and margin parameters for one carry symbol.
///
/// `*_min_notional_ticks` is quote-asset notional at scale `10^8`, so
/// 5 USDT is `500_000_000`. [`PmUniverse::new`] validates every field.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PmSymbolRule {
    pub symbol: Symbol,
    pub spot_tick_size: Price,
    pub spot_step_size: Qty,
    pub spot_min_notional_ticks: i64,
    pub perp_tick_size: Price,
    pub perp_step_size: Qty,
    pub perp_min_notional_ticks: i64,
    /// Share of spot value counted as PM collateral, `1..=10_000`.
    pub collateral_ratio_bps: u32,
    /// Perp maintenance margin rate, `1..10_000`.
    pub maint_margin_bps: u32,
    pub provenance: PmRuleProvenance,
}

impl PmSymbolRule {
    /// Smallest quantity that sits on both the spot and the perp step grid.
    pub fn common_step(&self) -> Result<Qty, PmUniverseError> {
        lcm_step(self.spot_step_size, self.perp_step_size)
    }

    /// Larger of the two leg minimums. A hedged slice must clear both.
    pub fn hedge_min_notional_ticks(&self) -> i64 {
        self.spot_min_notional_ticks
            .max(self.perp_min_notional_ticks)
    }

    fn validate(&self) -> Result<(), PmUniverseError> {
        let symbol = || self.symbol.clone();
        if !(1..=BPS_DENOMINATOR).contains(&self.collateral_ratio_bps) {
            return Err(PmUniverseError::InvalidCollateralRatio {
                symbol: symbol(),
                bps: self.collateral_ratio_bps,
            });
        }
        if !(1..BPS_DENOMINATOR).contains(&self.maint_margin_bps) {
            return Err(PmUniverseError::InvalidMaintMargin {
                symbol: symbol(),
                bps: self.maint_margin_bps,
            });
        }
        let increments = [
            self.spot_tick_size.ticks(),
            self.spot_step_size.ticks(),
            self.perp_tick_size.ticks(),
            self.perp_step_size.ticks(),
        ];
        if increments.iter().any(|&ticks| ticks <= 0) {
            return Err(PmUniverseError::InvalidIncrement { symbol: symbol() });
        }
        if self.spot_min_notional_ticks <= 0 || self.perp_min_notional_ticks <= 0 {
            return Err(PmUniverseError::InvalidMinNotional { symbol: symbol() });
        }
        self.common_step().map(|_| ())
    }
}

/// Capital allocation limits. Construct with [`PmAllocationPolicy::new`].
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct PmAllocationPolicy {
    max_symbol_weight_bps: u32,
    min_usdt_buffer_bps: u32,
    max_active_symbols: usize,
}

impl PmAllocationPolicy {
    /// Accepts a weight cap in `1_000..=5_000` bps, a USDT buffer in
    /// `500..=5_000` bps, and `3..=5` active symbols.
    pub fn new(
        max_symbol_weight_bps: u32,
        min_usdt_buffer_bps: u32,
        max_active_symbols: usize,
    ) -> Result<Self, PmUniverseError> {
        if !MAX_SYMBOL_WEIGHT_BPS_RANGE.contains(&max_symbol_weight_bps) {
            return Err(PmUniverseError::MaxSymbolWeightOutOfRange(
                max_symbol_weight_bps,
            ));
        }
        if !USDT_BUFFER_BPS_RANGE.contains(&min_usdt_buffer_bps) {
            return Err(PmUniverseError::UsdtBufferOutOfRange(min_usdt_buffer_bps));
        }
        if !MAX_ACTIVE_SYMBOLS_RANGE.contains(&max_active_symbols) {
            return Err(PmUniverseError::MaxActiveSymbolsOutOfRange(
                max_active_symbols,
            ));
        }
        Ok(Self {
            max_symbol_weight_bps,
            min_usdt_buffer_bps,
            max_active_symbols,
        })
    }

    /// 40% symbol cap, 15% USDT buffer, 5 active symbols.
    pub fn conservative_default() -> Self {
        Self {
            max_symbol_weight_bps: PM_DEFAULT_MAX_WEIGHT_BPS,
            min_usdt_buffer_bps: PM_DEFAULT_USDT_BUFFER_BPS,
            max_active_symbols: PM_DEFAULT_MAX_ACTIVE_SYMBOLS,
        }
    }

    pub const fn max_symbol_weight_bps(&self) -> u32 {
        self.max_symbol_weight_bps
    }

    pub const fn min_usdt_buffer_bps(&self) -> u32 {
        self.min_usdt_buffer_bps
    }

    pub const fn max_active_symbols(&self) -> usize {
        self.max_active_symbols
    }
}

/// Validated set of carry symbols, ordered by symbol name.
///
/// [`Symbol`] has no `Ord`, so the map key is the symbol's string. Each value
/// still carries its typed [`Symbol`].
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PmUniverse {
    rules: BTreeMap<String, PmSymbolRule>,
}

impl PmUniverse {
    /// Rejects a duplicate symbol or any rule with an invalid field.
    pub fn new(rules: impl IntoIterator<Item = PmSymbolRule>) -> Result<Self, PmUniverseError> {
        let mut map = BTreeMap::new();
        for rule in rules {
            rule.validate()?;
            let key = rule.symbol.as_str().to_owned();
            if map.contains_key(&key) {
                return Err(PmUniverseError::DuplicateSymbol(rule.symbol));
            }
            map.insert(key, rule);
        }
        Ok(Self { rules: map })
    }

    /// `BTCUSDT`, `ETHUSDT`, `SOLUSDT`, `BNBUSDT`, `XRPUSDT` with assumed
    /// conservative rules. Every rule is [`PmRuleProvenance::AssumedDefault`].
    pub fn default_large_cap_whitelist() -> Result<Self, PmUniverseError> {
        // (tick, step, min notional) at scale 10^8.
        type Grid = (i64, i64, i64);
        // (symbol, spot grid, perp grid, collateral bps, maint bps).
        const ROWS: [(&str, Grid, Grid, u32, u32); 5] = [
            (
                "BTCUSDT",
                (1_000_000, 1_000, 500_000_000),
                (10_000_000, 100_000, 10_000_000_000),
                9_500,
                40,
            ),
            (
                "ETHUSDT",
                (1_000_000, 10_000, 500_000_000),
                (1_000_000, 100_000, 2_000_000_000),
                9_500,
                50,
            ),
            (
                "SOLUSDT",
                (1_000_000, 100_000, 500_000_000),
                (1_000_000, 100_000_000, 500_000_000),
                9_000,
                75,
            ),
            (
                "BNBUSDT",
                (1_000_000, 100_000, 500_000_000),
                (1_000_000, 1_000_000, 500_000_000),
                9_000,
                75,
            ),
            (
                "XRPUSDT",
                (10_000, 10_000_000, 500_000_000),
                (10_000, 10_000_000, 500_000_000),
                8_500,
                100,
            ),
        ];
        let mut rules = Vec::with_capacity(ROWS.len());
        for (name, spot, perp, collateral, maint) in ROWS {
            rules.push(PmSymbolRule {
                symbol: Symbol::new(name)?,
                spot_tick_size: Price::from_ticks(spot.0)?,
                spot_step_size: Qty::from_ticks(spot.1)?,
                spot_min_notional_ticks: spot.2,
                perp_tick_size: Price::from_ticks(perp.0)?,
                perp_step_size: Qty::from_ticks(perp.1)?,
                perp_min_notional_ticks: perp.2,
                collateral_ratio_bps: collateral,
                maint_margin_bps: maint,
                provenance: PmRuleProvenance::AssumedDefault,
            });
        }
        Self::new(rules)
    }

    pub fn rule(&self, symbol: &Symbol) -> Option<&PmSymbolRule> {
        self.rules.get(symbol.as_str())
    }

    pub fn contains(&self, symbol: &Symbol) -> bool {
        self.rules.contains_key(symbol.as_str())
    }

    /// Symbols in ascending name order.
    pub fn symbols(&self) -> impl Iterator<Item = &Symbol> {
        self.rules.values().map(|rule| &rule.symbol)
    }

    pub fn len(&self) -> usize {
        self.rules.len()
    }

    pub fn is_empty(&self) -> bool {
        self.rules.is_empty()
    }
}

/// Largest multiple of `step` at or below `qty`. A `qty` under one step is zero.
pub fn quantize_qty_floor(qty: Qty, step: Qty) -> Result<Qty, PmUniverseError> {
    let step = positive(step.ticks())?;
    Ok(Qty::from_ticks(qty.ticks() - qty.ticks() % step)?)
}

/// Largest quantity at or below `perp_qty` that is on both the spot and the
/// perp step grid, so both legs can fill the same size.
///
/// Refuses a result whose notional at `mark` is below either leg's minimum.
pub fn quantize_hedge_qty(
    perp_qty: Qty,
    mark: Price,
    rule: &PmSymbolRule,
) -> Result<Qty, PmUniverseError> {
    let qty = quantize_qty_floor(perp_qty, rule.common_step()?)?;
    validate_notional(qty, mark, rule.hedge_min_notional_ticks())?;
    Ok(qty)
}

/// Rounds a maker price toward the passive side: down for a buy, up for a
/// sell. A result of zero is refused.
pub fn quantize_maker_price(
    price: Price,
    tick: Price,
    side: Side,
) -> Result<Price, PmUniverseError> {
    let tick = positive(tick.ticks())?;
    let ticks = price.ticks();
    let floor = ticks - ticks % tick;
    let rounded = match side {
        Side::Buy => floor,
        Side::Sell if floor == ticks => ticks,
        Side::Sell => floor.checked_add(tick).ok_or(PmUniverseError::Overflow)?,
    };
    if rounded == 0 {
        return Err(PmUniverseError::RoundsToZero);
    }
    Ok(Price::from_ticks(rounded)?)
}

/// Notional `price * qty / 10^8` in quote ticks, refused below
/// `min_notional_ticks`. The product is computed in `i128`.
pub fn validate_notional(
    qty: Qty,
    price: Price,
    min_notional_ticks: i64,
) -> Result<i64, PmUniverseError> {
    let notional_ticks = notional(price, qty)?.ticks();
    if notional_ticks < min_notional_ticks {
        return Err(PmUniverseError::BelowMinNotional {
            notional_ticks,
            min_notional_ticks,
        });
    }
    Ok(notional_ticks)
}

fn positive(ticks: i64) -> Result<i64, PmUniverseError> {
    if ticks > 0 {
        Ok(ticks)
    } else {
        Err(PmUniverseError::ZeroIncrement)
    }
}

fn lcm_step(a: Qty, b: Qty) -> Result<Qty, PmUniverseError> {
    let a = positive(a.ticks())?;
    let b = positive(b.ticks())?;
    let (mut x, mut y) = (a, b);
    while y != 0 {
        (x, y) = (y, x % y);
    }
    let lcm = (a / x).checked_mul(b).ok_or(PmUniverseError::Overflow)?;
    Ok(Qty::from_ticks(lcm)?)
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum PmUniverseError {
    DuplicateSymbol(Symbol),
    InvalidCollateralRatio {
        symbol: Symbol,
        bps: u32,
    },
    InvalidMaintMargin {
        symbol: Symbol,
        bps: u32,
    },
    InvalidIncrement {
        symbol: Symbol,
    },
    InvalidMinNotional {
        symbol: Symbol,
    },
    InvalidSymbol(SymbolError),
    MaxSymbolWeightOutOfRange(u32),
    UsdtBufferOutOfRange(u32),
    MaxActiveSymbolsOutOfRange(usize),
    ZeroIncrement,
    RoundsToZero,
    BelowMinNotional {
        notional_ticks: i64,
        min_notional_ticks: i64,
    },
    Negative,
    Overflow,
}

impl From<FixedError> for PmUniverseError {
    fn from(err: FixedError) -> Self {
        match err {
            FixedError::Negative => Self::Negative,
            FixedError::Overflow => Self::Overflow,
        }
    }
}

impl From<SymbolError> for PmUniverseError {
    fn from(err: SymbolError) -> Self {
        Self::InvalidSymbol(err)
    }
}

impl fmt::Display for PmUniverseError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::DuplicateSymbol(symbol) => write!(f, "{symbol} is listed twice"),
            Self::InvalidCollateralRatio { symbol, bps } => {
                write!(
                    f,
                    "{symbol} collateral ratio {bps} bps is outside 1..=10000"
                )
            }
            Self::InvalidMaintMargin { symbol, bps } => {
                write!(
                    f,
                    "{symbol} maintenance margin {bps} bps is outside 1..10000"
                )
            }
            Self::InvalidIncrement { symbol } => {
                write!(f, "{symbol} has a tick or step size that is not positive")
            }
            Self::InvalidMinNotional { symbol } => {
                write!(f, "{symbol} has a minimum notional that is not positive")
            }
            Self::InvalidSymbol(err) => write!(f, "invalid symbol: {err}"),
            Self::MaxSymbolWeightOutOfRange(bps) => {
                write!(f, "symbol weight cap {bps} bps is outside 1000..=5000")
            }
            Self::UsdtBufferOutOfRange(bps) => {
                write!(f, "USDT buffer {bps} bps is outside 500..=5000")
            }
            Self::MaxActiveSymbolsOutOfRange(count) => {
                write!(f, "{count} active symbols is outside 3..=5")
            }
            Self::ZeroIncrement => write!(f, "tick or step size must be positive"),
            Self::RoundsToZero => write!(f, "value rounds to zero on its grid"),
            Self::BelowMinNotional {
                notional_ticks,
                min_notional_ticks,
            } => write!(
                f,
                "notional {notional_ticks} is below the minimum {min_notional_ticks}"
            ),
            Self::Negative => write!(f, "negative fixed-point value"),
            Self::Overflow => write!(f, "fixed-point overflow"),
        }
    }
}
