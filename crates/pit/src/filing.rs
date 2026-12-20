use std::collections::BTreeMap;

use parangsae_core::UtcDate;

use crate::PitError;

/// Periodic SEC filing forms permitted in point-in-time fundamental joins.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub enum PeriodicForm {
    Form10K,
    Form10Q,
    Form10KA,
    Form10QA,
}

impl PeriodicForm {
    /// Parses only periodic forms (`10-K`, `10-Q`, `10-K/A`, `10-Q/A`).
    pub fn parse(form: &str) -> Option<Self> {
        match form {
            "10-K" => Some(Self::Form10K),
            "10-Q" => Some(Self::Form10Q),
            "10-K/A" => Some(Self::Form10KA),
            "10-Q/A" => Some(Self::Form10QA),
            _ => None,
        }
    }
}

/// Fiscal reporting period `[start, end]`.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub struct PeriodKey {
    pub start: UtcDate,
    pub end: UtcDate,
}

/// Raw SEC filing row before point-in-time filtering.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct RawFact {
    pub start: UtcDate,
    pub end: UtcDate,
    pub filed: UtcDate,
    pub form: String,
    pub value_ticks: i128,
}

/// Validated point-in-time filing fact.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct FilingFact {
    pub period: PeriodKey,
    pub filed: UtcDate,
    pub form: PeriodicForm,
    pub value_ticks: i128,
}

/// Tracks corporate redomicile predecessor CIK lineage to prevent silent gaps.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct CikLineage {
    pub symbol: String,
    pub current_cik: String,
    pub predecessor_cik: Option<String>,
    pub effective_date: UtcDate,
}

/// Selects the latest periodic filing per period with `filed <= as_of`.
///
/// Rejects reversed periods (`start > end`) and same-day conflicting filings
/// for the same reporting period.
pub fn select_latest_pit(
    facts: &[RawFact],
    as_of: UtcDate,
) -> Result<BTreeMap<PeriodKey, FilingFact>, PitError> {
    let mut out: BTreeMap<PeriodKey, FilingFact> = BTreeMap::new();
    for raw in facts {
        let Some(form) = PeriodicForm::parse(&raw.form) else {
            continue;
        };
        if raw.start > raw.end {
            return Err(PitError::InvalidPeriod);
        }
        if raw.filed > as_of {
            continue;
        }
        let period = PeriodKey {
            start: raw.start,
            end: raw.end,
        };
        let candidate = FilingFact {
            period,
            filed: raw.filed,
            form,
            value_ticks: raw.value_ticks,
        };
        match out.get(&period) {
            None => {
                out.insert(period, candidate);
            }
            Some(prev) if raw.filed > prev.filed => {
                out.insert(period, candidate);
            }
            Some(prev) if raw.filed == prev.filed && raw.value_ticks != prev.value_ticks => {
                return Err(PitError::ConflictingSameDayFiling {
                    start: raw.start,
                    end: raw.end,
                    filed: raw.filed,
                });
            }
            Some(_) => {}
        }
    }
    Ok(out)
}

/// Ensures predecessor CIK history is present when `as_of >= effective_date`.
pub fn check_cik_continuity(
    lineage: &CikLineage,
    observed_ciks: &[&str],
    as_of: UtcDate,
) -> Result<(), PitError> {
    if as_of < lineage.effective_date {
        return Ok(());
    }
    let Some(ref pred) = lineage.predecessor_cik else {
        return Ok(());
    };
    if observed_ciks.contains(&pred.as_str()) {
        Ok(())
    } else {
        Err(PitError::PredecessorCikGap {
            symbol: lineage.symbol.clone(),
        })
    }
}
