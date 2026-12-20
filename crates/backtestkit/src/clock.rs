use std::collections::BTreeMap;

use parangsae_core::{AvailableTs, Causal, DecisionTime, Observation, Symbol, UtcDate};

use crate::types::MarketBar;

/// Simulated order submission-to-venue latency model.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum LatencyModel {
    /// Order becomes eligible on the very next bar (`bar_idx + 1`).
    NextBar,
    /// Order is delayed by `bars` additional bars (`bar_idx + 1 + bars`).
    ExtraBars(usize),
}

impl LatencyModel {
    pub const fn release_bar(self, submitted_bar_idx: usize) -> usize {
        match self {
            Self::NextBar => submitted_bar_idx.saturating_add(1),
            Self::ExtraBars(extra) => submitted_bar_idx.saturating_add(1).saturating_add(extra),
        }
    }
}

/// Type-level lookahead barrier passed to `Strategy::on_bar_close`.
///
/// Holds only [`Observation<MarketBar>`] values that have been admitted via
/// [`Observation::causal_at`] against `decision_time`. Any bar whose
/// `available_ts > decision_time` cannot exist inside this view.
pub struct CausalContext<'a> {
    bar_idx: usize,
    date: UtcDate,
    decision_time: DecisionTime,
    observations: &'a BTreeMap<Symbol, Vec<Observation<MarketBar>>>,
}

impl<'a> CausalContext<'a> {
    pub(crate) fn new(
        bar_idx: usize,
        date: UtcDate,
        decision_time: DecisionTime,
        observations: &'a BTreeMap<Symbol, Vec<Observation<MarketBar>>>,
    ) -> Self {
        Self {
            bar_idx,
            date,
            decision_time,
            observations,
        }
    }

    pub const fn bar_idx(&self) -> usize {
        self.bar_idx
    }

    pub const fn date(&self) -> UtcDate {
        self.date
    }

    pub const fn decision_time(&self) -> DecisionTime {
        self.decision_time
    }

    /// Returns the latest causal bar for `symbol` with `available_ts <= decision_time`.
    pub fn latest_bar(&self, symbol: &Symbol) -> Option<Causal<'a, MarketBar>> {
        let obs_list = self.observations.get(symbol)?;
        obs_list
            .iter()
            .rev()
            .find_map(|obs| obs.causal_at(self.decision_time))
    }

    /// Returns the full causal bar history for `symbol` available at `decision_time`.
    pub fn history(&self, symbol: &Symbol) -> Vec<Causal<'a, MarketBar>> {
        let Some(obs_list) = self.observations.get(symbol) else {
            return Vec::new();
        };
        obs_list
            .iter()
            .filter_map(|obs| obs.causal_at(self.decision_time))
            .collect()
    }

    /// Helper exposing the decision timestamp as an `AvailableTs` bound.
    pub const fn available_bound(&self) -> AvailableTs {
        AvailableTs::from_micros(self.decision_time.micros())
    }
}
