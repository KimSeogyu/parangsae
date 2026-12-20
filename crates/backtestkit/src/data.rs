use std::collections::{BTreeMap, BTreeSet};

use parangsae_core::{Symbol, UtcDate};
use parangsae_pit::{check_not_double_adjusted, validate_bar_series, OhlcBarRecord};

use crate::types::{BacktestError, InstrumentConfig, MarketBar, TRADFI_HOLDOUT_START_US};

/// Validated, immutable, sparse multi-asset market data store.
#[derive(Clone, Debug)]
pub struct MarketDataStore {
    instruments: BTreeMap<Symbol, InstrumentConfig>,
    bars_by_symbol: BTreeMap<Symbol, Vec<MarketBar>>,
    dates: Vec<UtcDate>,
    date_index: BTreeMap<(Symbol, UtcDate), usize>,
}

impl MarketDataStore {
    /// Builds a validated store enforcing:
    /// - double-adjustment guard (`raw_prices_adjusted && apply_split_events` fails closed)
    /// - Holdout timestamp fence refusal (when `enforce_holdout_fence` is true)
    /// - strict monotonic timestamps, OHLC consistency, positive prices, asset lifetime bounds
    pub fn build(
        instruments: Vec<InstrumentConfig>,
        bars: Vec<MarketBar>,
        raw_prices_adjusted: bool,
        apply_split_events: bool,
        enforce_holdout_fence: bool,
    ) -> Result<Self, BacktestError> {
        check_not_double_adjusted(raw_prices_adjusted, apply_split_events)?;

        let mut inst_map = BTreeMap::new();
        for inst in instruments {
            let sym = inst.symbol.clone();
            if inst_map.insert(sym.clone(), inst).is_some() {
                return Err(BacktestError::DuplicateInstrument(sym));
            }
        }

        let mut bars_by_symbol: BTreeMap<Symbol, Vec<MarketBar>> = BTreeMap::new();
        let mut date_set = BTreeSet::new();
        for bar in bars {
            if !inst_map.contains_key(&bar.symbol) {
                return Err(BacktestError::UnknownInstrument(bar.symbol));
            }
            if enforce_holdout_fence
                && bar.timestamps.event_ts.micros().micros() >= TRADFI_HOLDOUT_START_US
            {
                return Err(BacktestError::HoldoutTimestampRefused {
                    ts_us: bar.timestamps.event_ts.micros().micros(),
                    fence_us: TRADFI_HOLDOUT_START_US,
                });
            }
            date_set.insert(bar.date);
            bars_by_symbol
                .entry(bar.symbol.clone())
                .or_default()
                .push(bar);
        }

        let mut date_index = BTreeMap::new();
        for (sym, sym_bars) in &bars_by_symbol {
            let inst = &inst_map[sym];
            let records: Vec<OhlcBarRecord> = sym_bars
                .iter()
                .map(|b| OhlcBarRecord {
                    date: b.date,
                    timestamps: b.timestamps,
                    open: b.open,
                    high: b.high,
                    low: b.low,
                    close: b.close,
                    volume: b.volume,
                })
                .collect();
            validate_bar_series(&records, Some(inst.lifetime))?;
            for (idx, b) in sym_bars.iter().enumerate() {
                if date_index.insert((sym.clone(), b.date), idx).is_some() {
                    return Err(BacktestError::InvalidConfig(
                        "duplicate bar date for symbol",
                    ));
                }
            }
        }

        let dates: Vec<UtcDate> = date_set.into_iter().collect();
        Ok(Self {
            instruments: inst_map,
            bars_by_symbol,
            dates,
            date_index,
        })
    }

    pub fn instruments(&self) -> &BTreeMap<Symbol, InstrumentConfig> {
        &self.instruments
    }

    pub fn instrument(&self, symbol: &Symbol) -> Option<&InstrumentConfig> {
        self.instruments.get(symbol)
    }

    pub fn dates(&self) -> &[UtcDate] {
        &self.dates
    }

    pub fn bar_on(&self, symbol: &Symbol, date: UtcDate) -> Option<&MarketBar> {
        let idx = *self.date_index.get(&(symbol.clone(), date))?;
        self.bars_by_symbol.get(symbol)?.get(idx)
    }

    pub fn bars_for(&self, symbol: &Symbol) -> &[MarketBar] {
        self.bars_by_symbol
            .get(symbol)
            .map(Vec::as_slice)
            .unwrap_or(&[])
    }
}
