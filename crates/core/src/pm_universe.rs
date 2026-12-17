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

use std::borrow::Borrow;
use std::collections::{BTreeMap, BTreeSet};
use std::fmt;

use crate::fixed::{notional, FixedError, Price, Qty};
use crate::side::Side;
use crate::symbol::{Symbol, SymbolError};
use crate::time::UtcMicros;

const BPS_DENOMINATOR: u32 = 10_000;
const MICROS_PER_DAY: i64 = 86_400_000_000;

/// Maximum trailing annual dividend yield admitted for tokenized equity carry (`1.0%`/yr).
pub const MAX_EQUITY_DIVIDEND_YIELD_BPS: u32 = 100;

/// Default single-symbol cap: 40% of equity.
pub const PM_DEFAULT_MAX_WEIGHT_BPS: u32 = 4_000;

/// Default USDT interest buffer: 15% of equity.
pub const PM_DEFAULT_USDT_BUFFER_BPS: u32 = 1_500;

/// Default number of symbols that may hold a position at once.
pub const PM_DEFAULT_MAX_ACTIVE_SYMBOLS: usize = 5;

const MAX_SYMBOL_WEIGHT_BPS_RANGE: std::ops::RangeInclusive<u32> = 1_000..=5_000;
const USDT_BUFFER_BPS_RANGE: std::ops::RangeInclusive<u32> = 500..=5_000;
const MAX_ACTIVE_SYMBOLS_RANGE: std::ops::RangeInclusive<usize> = 3..=5;

/// Branded spot-leg symbol (e.g. `NVDABUSDT` or `BTCUSDT`).
///
/// Distinct from [`PerpSymbol`] at compile time so spot lookups and orders
/// cannot silently receive a perpetual ticker:
///
/// ```compile_fail
/// use parangsae_core::pm_universe::{CarryPair, PerpSymbol, SpotSymbol};
///
/// let perp = PerpSymbol::new("NVDAUSDT").unwrap();
/// let spot = SpotSymbol::new("NVDABUSDT").unwrap();
/// let _ = CarryPair::tokenized_equity(perp, spot, 3_000, 10);
/// ```
#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub struct SpotSymbol(Symbol);

impl SpotSymbol {
    pub fn new(raw: &str) -> Result<Self, SymbolError> {
        Symbol::new(raw).map(Self)
    }

    pub fn from_symbol(symbol: Symbol) -> Self {
        Self(symbol)
    }

    pub fn as_symbol(&self) -> &Symbol {
        &self.0
    }

    pub fn as_str(&self) -> &str {
        self.0.as_str()
    }
}

impl Borrow<Symbol> for SpotSymbol {
    fn borrow(&self) -> &Symbol {
        &self.0
    }
}

impl fmt::Display for SpotSymbol {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        fmt::Display::fmt(&self.0, f)
    }
}

/// Branded perpetual-leg symbol (e.g. `NVDAUSDT` or `BTCUSDT`).
///
/// Cannot be compared directly with [`SpotSymbol`]:
///
/// ```compile_fail
/// use parangsae_core::pm_universe::{PerpSymbol, SpotSymbol};
///
/// let spot = SpotSymbol::new("NVDABUSDT").unwrap();
/// let perp = PerpSymbol::new("NVDAUSDT").unwrap();
/// let _ = spot == perp;
/// ```
#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub struct PerpSymbol(Symbol);

impl PerpSymbol {
    pub fn new(raw: &str) -> Result<Self, SymbolError> {
        Symbol::new(raw).map(Self)
    }

    pub fn from_symbol(symbol: Symbol) -> Self {
        Self(symbol)
    }

    pub fn as_symbol(&self) -> &Symbol {
        &self.0
    }

    pub fn as_str(&self) -> &str {
        self.0.as_str()
    }
}

impl Borrow<Symbol> for PerpSymbol {
    fn borrow(&self) -> &Symbol {
        &self.0
    }
}

impl fmt::Display for PerpSymbol {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        fmt::Display::fmt(&self.0, f)
    }
}

/// Asset class of a hedged carry pair.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum CarryAssetClass {
    Crypto,
    TokenizedEquity {
        dividend_withholding_bps: u32,
        max_dividend_yield_bps: u32,
    },
}

/// Validated spot-and-perp carry instrument pair.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct CarryPair {
    spot: SpotSymbol,
    perp: PerpSymbol,
    asset_class: CarryAssetClass,
}

impl CarryPair {
    pub fn crypto(symbol: Symbol) -> Self {
        Self {
            spot: SpotSymbol::from_symbol(symbol.clone()),
            perp: PerpSymbol::from_symbol(symbol),
            asset_class: CarryAssetClass::Crypto,
        }
    }

    pub fn tokenized_equity(
        spot: SpotSymbol,
        perp: PerpSymbol,
        dividend_withholding_bps: u32,
        max_dividend_yield_bps: u32,
    ) -> Result<Self, PmUniverseError> {
        if dividend_withholding_bps > BPS_DENOMINATOR {
            return Err(PmUniverseError::InvalidDividendWithholdingBps(
                dividend_withholding_bps,
            ));
        }
        if max_dividend_yield_bps > MAX_EQUITY_DIVIDEND_YIELD_BPS {
            return Err(PmUniverseError::DividendYieldExceedsCap {
                bps: max_dividend_yield_bps,
                max_bps: MAX_EQUITY_DIVIDEND_YIELD_BPS,
            });
        }
        Ok(Self {
            spot,
            perp,
            asset_class: CarryAssetClass::TokenizedEquity {
                dividend_withholding_bps,
                max_dividend_yield_bps,
            },
        })
    }

    pub fn spot(&self) -> &SpotSymbol {
        &self.spot
    }

    pub fn perp(&self) -> &PerpSymbol {
        &self.perp
    }

    pub const fn asset_class(&self) -> CarryAssetClass {
        self.asset_class
    }
}

/// Condition that counts a settled funding rate toward an exit streak.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum FundingExitPredicate {
    NonPositive,
    StrictlyNegative,
}

impl FundingExitPredicate {
    pub const fn matches(&self, rate_ticks: i64) -> bool {
        match self {
            Self::NonPositive => rate_ticks <= 0,
            Self::StrictlyNegative => rate_ticks < 0,
        }
    }
}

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

/// Order grid and margin parameters for one carry pair.
///
/// `*_min_notional_ticks` is quote-asset notional at scale `10^8`, so
/// 5 USDT is `500_000_000`. [`PmUniverse::new`] validates every field.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PmSymbolRule {
    pub pair: CarryPair,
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
    pub fn spot_symbol(&self) -> &SpotSymbol {
        self.pair.spot()
    }

    pub fn perp_symbol(&self) -> &PerpSymbol {
        self.pair.perp()
    }

    pub const fn asset_class(&self) -> CarryAssetClass {
        self.pair.asset_class()
    }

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
        let symbol = || self.perp_symbol().as_symbol().clone();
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

/// Provenance of a [`PmUniverse`] membership and rule table.
///
/// Separates static hand-entered assumptions from point-in-time historical
/// snapshots so historical backtests cannot silently present a static
/// large-cap whitelist as survivor-free PIT data.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum UniverseProvenance {
    StaticAssumed,
    PointInTimeSnapshot { as_of_day: UtcMicros },
}

/// Validated set of carry pairs, ordered by perpetual symbol.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PmUniverse {
    rules: BTreeMap<PerpSymbol, PmSymbolRule>,
    provenance: UniverseProvenance,
}

impl PmUniverse {
    /// Rejects duplicate perpetual or spot symbols, or any rule with an invalid field.
    /// Defaults provenance to [`UniverseProvenance::StaticAssumed`]; use
    /// [`Self::point_in_time_snapshot`] to certify a point-in-time historical universe.
    pub fn new(rules: impl IntoIterator<Item = PmSymbolRule>) -> Result<Self, PmUniverseError> {
        let map = validate_rule_map(rules)?;
        Ok(Self {
            rules: map,
            provenance: UniverseProvenance::StaticAssumed,
        })
    }

    /// Builds a certified point-in-time universe as of `as_of_day` (UTC midnight).
    ///
    /// Refuses non-midnight `as_of_day`, empty rule sets, any rule with
    /// [`PmRuleProvenance::AssumedDefault`], and any exchange snapshot captured
    /// after `as_of_day` (preventing future-rule lookahead).
    pub fn point_in_time_snapshot(
        as_of_day: UtcMicros,
        rules: impl IntoIterator<Item = PmSymbolRule>,
    ) -> Result<Self, PmUniverseError> {
        if as_of_day.micros().rem_euclid(MICROS_PER_DAY) != 0 {
            return Err(PmUniverseError::MisalignedSnapshotDay(as_of_day));
        }
        let map = validate_rule_map(rules)?;
        if map.is_empty() {
            return Err(PmUniverseError::EmptyUniverse);
        }
        for rule in map.values() {
            match rule.provenance {
                PmRuleProvenance::AssumedDefault => {
                    return Err(PmUniverseError::UnverifiedSnapshotRule {
                        symbol: rule.perp_symbol().as_symbol().clone(),
                    });
                }
                PmRuleProvenance::VerifiedExchangeSnapshot { captured_at, .. } => {
                    if captured_at > as_of_day {
                        return Err(PmUniverseError::FutureSnapshotRule {
                            symbol: rule.perp_symbol().as_symbol().clone(),
                            captured_at,
                            as_of_day,
                        });
                    }
                }
            }
        }
        Ok(Self {
            rules: map,
            provenance: UniverseProvenance::PointInTimeSnapshot { as_of_day },
        })
    }

    pub const fn provenance(&self) -> UniverseProvenance {
        self.provenance
    }

    pub const fn is_point_in_time(&self) -> bool {
        matches!(
            self.provenance,
            UniverseProvenance::PointInTimeSnapshot { .. }
        )
    }

    /// `BTCUSDT`, `ETHUSDT`, `SOLUSDT`, `BNBUSDT`, `XRPUSDT` with assumed
    /// conservative rules. Every rule is [`PmRuleProvenance::AssumedDefault`].
    pub fn default_large_cap_whitelist() -> Result<Self, PmUniverseError> {
        type Grid = (i64, i64, i64);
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
                pair: CarryPair::crypto(Symbol::new(name)?),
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

    /// Pure non-crypto `TS-PM2-r2` tokenized-equity basket (`NVDA`, `GOOGL`, `MU`,
    /// `INTC`, `TSLA`, `SPCX`, `SNDK`) with Binance Spot `*BUSDT` and USD-M `*USDT`
    /// grids, `30%` US dividend withholding, and conservative PM collateral floors.
    pub fn default_ts_pm2_r2_whitelist() -> Result<Self, PmUniverseError> {
        type Grid = (i64, i64, i64);
        const ROWS: [(&str, &str, Grid, Grid, u32, u32); 7] = [
            (
                "NVDABUSDT",
                "NVDAUSDT",
                (1_000_000, 100_000, 500_000_000),
                (1_000_000, 1_000_000, 500_000_000),
                6_000,
                500,
            ),
            (
                "GOOGLBUSDT",
                "GOOGLUSDT",
                (1_000_000, 100_000, 500_000_000),
                (1_000_000, 1_000_000, 500_000_000),
                6_000,
                500,
            ),
            (
                "MUBUSDT",
                "MUUSDT",
                (1_000_000, 100_000, 500_000_000),
                (1_000_000, 1_000_000, 500_000_000),
                4_000,
                500,
            ),
            (
                "INTCBUSDT",
                "INTCUSDT",
                (1_000_000, 100_000, 500_000_000),
                (1_000_000, 1_000_000, 500_000_000),
                4_000,
                500,
            ),
            (
                "TSLABUSDT",
                "TSLAUSDT",
                (1_000_000, 100_000, 500_000_000),
                (1_000_000, 1_000_000, 500_000_000),
                4_000,
                500,
            ),
            (
                "SPCXBUSDT",
                "SPCXUSDT",
                (1_000_000, 100_000, 500_000_000),
                (1_000_000, 1_000_000, 500_000_000),
                4_000,
                500,
            ),
            (
                "SNDKBUSDT",
                "SNDKUSDT",
                (1_000_000, 1_000_000, 500_000_000),
                (1_000_000, 1_000_000, 500_000_000),
                4_000,
                500,
            ),
        ];
        let mut rules = Vec::with_capacity(ROWS.len());
        for (spot_name, perp_name, spot, perp, collateral, maint) in ROWS {
            let pair = CarryPair::tokenized_equity(
                SpotSymbol::new(spot_name)?,
                PerpSymbol::new(perp_name)?,
                3_000,
                100,
            )?;
            rules.push(PmSymbolRule {
                pair,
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

    /// Resolves `symbol` from the PM1 large-cap whitelist or the TS-PM2-r2 tokenized-equity whitelist.
    pub fn default_paper_rule(symbol: &Symbol) -> Result<Option<PmSymbolRule>, PmUniverseError> {
        if let Some(rule) = Self::default_large_cap_whitelist()?.rule(symbol).cloned() {
            return Ok(Some(rule));
        }
        Ok(Self::default_ts_pm2_r2_whitelist()?.rule(symbol).cloned())
    }

    pub fn rule(&self, symbol: &Symbol) -> Option<&PmSymbolRule> {
        self.rules.get(symbol)
    }

    pub fn rule_by_perp(&self, perp: &PerpSymbol) -> Option<&PmSymbolRule> {
        self.rules.get(perp)
    }

    pub fn contains(&self, symbol: &Symbol) -> bool {
        self.rules.contains_key(symbol)
    }

    /// Perpetual symbols in ascending name order.
    pub fn symbols(&self) -> impl Iterator<Item = &Symbol> {
        self.rules.keys().map(PerpSymbol::as_symbol)
    }

    /// Carry pairs in ascending perpetual symbol order.
    pub fn pairs(&self) -> impl Iterator<Item = &CarryPair> {
        self.rules.values().map(|rule| &rule.pair)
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

fn validate_rule_map(
    rules: impl IntoIterator<Item = PmSymbolRule>,
) -> Result<BTreeMap<PerpSymbol, PmSymbolRule>, PmUniverseError> {
    let mut map = BTreeMap::new();
    let mut spots = BTreeSet::new();
    for rule in rules {
        rule.validate()?;
        let perp = rule.perp_symbol().clone();
        if map.contains_key(&perp) {
            return Err(PmUniverseError::DuplicateSymbol(perp.as_symbol().clone()));
        }
        let spot = rule.spot_symbol().clone();
        if !spots.insert(spot.clone()) {
            return Err(PmUniverseError::DuplicateSpotSymbol(spot));
        }
        map.insert(perp, rule);
    }
    Ok(map)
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
    DuplicateSpotSymbol(SpotSymbol),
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
    InvalidDividendWithholdingBps(u32),
    DividendYieldExceedsCap {
        bps: u32,
        max_bps: u32,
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
    EmptyUniverse,
    MisalignedSnapshotDay(UtcMicros),
    UnverifiedSnapshotRule {
        symbol: Symbol,
    },
    FutureSnapshotRule {
        symbol: Symbol,
        captured_at: UtcMicros,
        as_of_day: UtcMicros,
    },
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
            Self::DuplicateSpotSymbol(spot) => write!(f, "spot symbol {spot} is listed twice"),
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
            Self::InvalidDividendWithholdingBps(bps) => {
                write!(f, "dividend withholding {bps} bps is outside 0..=10000")
            }
            Self::DividendYieldExceedsCap { bps, max_bps } => {
                write!(f, "dividend yield {bps} bps exceeds cap {max_bps} bps")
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
            Self::EmptyUniverse => write!(f, "point-in-time universe snapshot cannot be empty"),
            Self::MisalignedSnapshotDay(ts) => {
                write!(f, "snapshot as_of_day {ts} is not aligned to UTC midnight")
            }
            Self::UnverifiedSnapshotRule { symbol } => write!(
                f,
                "{symbol} uses AssumedDefault rules and cannot enter a point-in-time snapshot"
            ),
            Self::FutureSnapshotRule {
                symbol,
                captured_at,
                as_of_day,
            } => write!(
                f,
                "{symbol} rule captured at {captured_at} is after snapshot day {as_of_day}"
            ),
        }
    }
}
