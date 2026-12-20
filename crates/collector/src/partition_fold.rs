//! Native closed partition fold for Vision Fact rows.
//!
//! Enforces exact single-(symbol, UTC-day) grouping, first-row preservation on
//! equal payloads (ignoring `received_ts` and normalizing the known Kline header
//! layouts via `PartialEq`), complete conflict capture on mismatches, and
//! whole-trial refusal before any Parquet write or conflict-log side effect.

use std::collections::BTreeMap;
use std::fmt;

use crate::vision::{BookFact, FundingFact, KlineFact, MetricsFact};

const MICROS_PER_DAY: i64 = 86_400_000_000;

mod sealed {
    pub trait Projection {
        fn partition_key(&self) -> [i64; 3];
        fn partition_symbol(&self) -> &str;
        fn partition_time(&self) -> i64;
    }
}

/// Sealed trait implemented only for the four audited Vision Fact types.
pub(crate) trait PartitionFact: Clone + Eq + sealed::Projection {}

impl PartitionFact for BookFact {}
impl sealed::Projection for BookFact {
    fn partition_key(&self) -> [i64; 3] {
        [self.timestamp.micros(), self.percentage.ticks(), 0]
    }
    fn partition_symbol(&self) -> &str {
        self.symbol.as_str()
    }
    fn partition_time(&self) -> i64 {
        self.timestamp.micros()
    }
}

impl PartitionFact for FundingFact {}
impl sealed::Projection for FundingFact {
    fn partition_key(&self) -> [i64; 3] {
        [self.funding_time.micros(), 0, 0]
    }
    fn partition_symbol(&self) -> &str {
        self.symbol.as_str()
    }
    fn partition_time(&self) -> i64 {
        self.funding_time.micros()
    }
}

impl PartitionFact for KlineFact {}
impl sealed::Projection for KlineFact {
    fn partition_key(&self) -> [i64; 3] {
        [self.open_time.micros(), 0, 0]
    }
    fn partition_symbol(&self) -> &str {
        self.symbol.as_str()
    }
    fn partition_time(&self) -> i64 {
        self.open_time.micros()
    }
}

impl PartitionFact for MetricsFact {}
impl sealed::Projection for MetricsFact {
    fn partition_key(&self) -> [i64; 3] {
        [self.create_time.micros(), 0, 0]
    }
    fn partition_symbol(&self) -> &str {
        self.symbol.as_str()
    }
    fn partition_time(&self) -> i64 {
        self.create_time.micros()
    }
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) struct PartitionCounts {
    inserted: u64,
    unchanged: u64,
}

impl PartitionCounts {
    pub(crate) fn inserted(self) -> u64 {
        self.inserted
    }

    pub(crate) fn unchanged(self) -> u64 {
        self.unchanged
    }
}

#[derive(Clone, Debug, Eq, PartialEq)]
pub(crate) struct PartitionGroup {
    symbol: String,
    day_index: i64,
}

#[derive(Clone, Debug)]
pub(crate) struct PartitionConflict<T: PartitionFact> {
    stored: T,
    rejected: T,
}

impl<T: PartitionFact> PartitionConflict<T> {
    pub(crate) fn stored(&self) -> &T {
        &self.stored
    }

    pub(crate) fn rejected(&self) -> &T {
        &self.rejected
    }
}

#[derive(Debug)]
pub(crate) enum PartitionError {
    NegativeTime,
    MixedGroup,
    CountExhausted,
}

impl fmt::Display for PartitionError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::NegativeTime => {
                formatter.write_str("partition time must be a nonnegative i64 microsecond value")
            }
            Self::MixedGroup => formatter.write_str(
                "baseline and incoming rows must share one exact symbol and UTC day index",
            ),
            Self::CountExhausted => formatter.write_str("partition observation count is exhausted"),
        }
    }
}

impl std::error::Error for PartitionError {}

/// A closed partition trial. Non-`Clone` so it can only be consumed once via `into_report`.
pub(crate) struct ClosedPartition<T: PartitionFact> {
    report: UnboundPartitionReport<T>,
}

impl<T: PartitionFact> ClosedPartition<T> {
    #[cfg(test)]
    pub(crate) fn counts(&self) -> PartitionCounts {
        self.report.counts()
    }

    pub(crate) fn into_report(self) -> Result<UnboundPartitionReport<T>, PartitionError> {
        Ok(self.report)
    }
}

#[derive(Debug)]
pub(crate) enum UnboundPartitionReport<T: PartitionFact> {
    Write {
        rows: Vec<T>,
        counts: PartitionCounts,
        #[allow(dead_code)]
        group: Option<PartitionGroup>,
    },
    Noop {
        rows: Vec<T>,
        counts: PartitionCounts,
        #[allow(dead_code)]
        group: Option<PartitionGroup>,
    },
    Refused {
        #[cfg_attr(not(test), allow(dead_code))]
        original: Vec<T>,
        conflicts: Vec<PartitionConflict<T>>,
        counts: PartitionCounts,
        #[allow(dead_code)]
        group: Option<PartitionGroup>,
    },
}

impl<T: PartitionFact> UnboundPartitionReport<T> {
    pub(crate) fn counts(&self) -> PartitionCounts {
        match self {
            Self::Write { counts, .. }
            | Self::Noop { counts, .. }
            | Self::Refused { counts, .. } => *counts,
        }
    }
}

fn checked_group<T: PartitionFact>(
    baseline: &[T],
    incoming: &[T],
) -> Result<Option<PartitionGroup>, PartitionError> {
    let mut group: Option<PartitionGroup> = None;
    for row in baseline.iter().chain(incoming) {
        let time = row.partition_time();
        if time < 0 {
            return Err(PartitionError::NegativeTime);
        }
        let day_index = time / MICROS_PER_DAY;
        match &group {
            Some(expected)
                if expected.symbol != row.partition_symbol() || expected.day_index != day_index =>
            {
                return Err(PartitionError::MixedGroup);
            }
            Some(_) => {}
            None => {
                group = Some(PartitionGroup {
                    symbol: row.partition_symbol().to_owned(),
                    day_index,
                });
            }
        }
    }
    Ok(group)
}

/// Folds `incoming` rows against `baseline` for one `(symbol, UTC day)` partition.
pub(crate) fn fold_partition<T: PartitionFact>(
    baseline: Vec<T>,
    incoming: Vec<T>,
) -> Result<ClosedPartition<T>, PartitionError> {
    let group = checked_group(&baseline, &incoming)?;
    // Baseline replay preserves last-wins per key with no incoming counts.
    // Keep the exact original Vec for Noop and whole-trial Refused outcomes.
    let mut map: BTreeMap<[i64; 3], T> = BTreeMap::new();
    for row in &baseline {
        map.insert(row.partition_key(), row.clone());
    }

    let mut counts = PartitionCounts {
        inserted: 0,
        unchanged: 0,
    };
    let mut has_insert = false;
    let mut conflicts = Vec::new();

    for row in incoming {
        let key = row.partition_key();
        match map.get(&key) {
            None => {
                map.insert(key, row);
                counts.inserted = counts
                    .inserted
                    .checked_add(1)
                    .ok_or(PartitionError::CountExhausted)?;
                has_insert = true;
            }
            Some(stored) if *stored == row => {
                counts.unchanged = counts
                    .unchanged
                    .checked_add(1)
                    .ok_or(PartitionError::CountExhausted)?;
            }
            Some(stored) => {
                conflicts.push(PartitionConflict {
                    stored: stored.clone(),
                    rejected: row,
                });
            }
        }
    }

    let report = if !conflicts.is_empty() {
        counts.inserted = 0;
        UnboundPartitionReport::Refused {
            original: baseline,
            conflicts,
            counts,
            group,
        }
    } else if has_insert {
        UnboundPartitionReport::Write {
            rows: map.into_values().collect(),
            counts,
            group,
        }
    } else {
        UnboundPartitionReport::Noop {
            rows: baseline,
            counts,
            group,
        }
    };

    Ok(ClosedPartition { report })
}

#[cfg(test)]
mod tests {
    use super::*;

    // Exhaustive destructuring without `..` ensures adding a field to any `*Fact`
    // struct causes a compile error here, forcing review of `PartialEq` in `vision/rows.rs`.
    #[test]
    fn fact_structs_have_reviewed_fields() {
        fn check_kline(fact: &KlineFact) {
            let KlineFact {
                symbol: _,
                interval_us: _,
                open_time: _,
                close_time: _,
                open_ticks: _,
                high_ticks: _,
                low_ticks: _,
                close_ticks: _,
                volume: _,
                quote_volume: _,
                count: _,
                taker_buy_volume: _,
                taker_buy_quote_volume: _,
                event_ts: _,
                available_ts: _,
                received_ts: _,
                schema_version: _,
                tick_domain: _,
            } = fact;
        }
        fn check_funding(fact: &FundingFact) {
            let FundingFact {
                symbol: _,
                raw_calc_time: _,
                funding_time: _,
                interval_hours: _,
                rate: _,
                event_ts: _,
                available_ts: _,
                received_ts: _,
                schema_version: _,
            } = fact;
        }
        fn check_metrics(fact: &MetricsFact) {
            let MetricsFact {
                symbol: _,
                create_time: _,
                sum_open_interest: _,
                sum_open_interest_value: _,
                count_toptrader_long_short_ratio: _,
                sum_toptrader_long_short_ratio: _,
                count_long_short_ratio: _,
                sum_taker_long_short_vol_ratio: _,
                event_ts: _,
                available_ts: _,
                received_ts: _,
                available_lag_verified: _,
                schema_version: _,
            } = fact;
        }
        fn check_book(fact: &BookFact) {
            let BookFact {
                symbol: _,
                timestamp: _,
                percentage: _,
                depth: _,
                notional: _,
                level_schema: _,
                event_ts: _,
                available_ts: _,
                received_ts: _,
                schema_version: _,
            } = fact;
        }
        let _ = (check_kline, check_funding, check_metrics, check_book);
    }
}
