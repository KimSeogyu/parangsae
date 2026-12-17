//! S02 `donchian-breakout`. Channel excludes the decision bar. Opposite breaks flip.

use std::collections::{BTreeMap, VecDeque};

use parangsae_core::{BarInterval, Observation, ResampledBar};

use crate::error::StrategyError;
use crate::execution::PositionSide;
use crate::series::{
    decision_micros, emitted, position_target, positive_usize, Cursor, Hold, WARMUP_30D_US,
};

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum ChannelReading {
    Warming,
    Ready(Option<PositionSide>),
}

/// Rolling `n`-bar `(high, low)` Donchian channel excluding the decision bar.
pub(crate) struct DonchianChannel {
    n: usize,
    prev: VecDeque<(i64, i64)>,
}

impl DonchianChannel {
    pub(crate) fn new(n: usize) -> Self {
        Self {
            n,
            prev: VecDeque::with_capacity(n),
        }
    }

    pub(crate) fn step(&mut self, bar: &ResampledBar) -> ChannelReading {
        let reading = if self.prev.len() < self.n {
            ChannelReading::Warming
        } else {
            let mut upper = i64::MIN;
            let mut lower = i64::MAX;
            for (high, low) in &self.prev {
                upper = upper.max(*high);
                lower = lower.min(*low);
            }
            let close = bar.close().ticks();
            let breakout = if close > upper {
                Some(PositionSide::Long)
            } else if close < lower {
                Some(PositionSide::Short)
            } else {
                None
            };
            ChannelReading::Ready(breakout)
        };
        self.prev.push_back((bar.high().ticks(), bar.low().ticks()));
        if self.prev.len() > self.n {
            self.prev.pop_front();
        }
        reading
    }
}

pub(crate) struct Donchian {
    cursor: Cursor,
    channel: DonchianChannel,
    hold: Hold,
}

impl Donchian {
    pub(crate) fn from_params(params: &BTreeMap<String, i64>) -> Result<Self, StrategyError> {
        let n = positive_usize(*params.get("n").ok_or(StrategyError::Param("n"))?, "n")?;
        let hold_h = *params.get("hold_h").ok_or(StrategyError::Param("hold_h"))?;
        Ok(Self {
            cursor: Cursor::new(BarInterval::H1),
            channel: DonchianChannel::new(n),
            hold: Hold::new(hold_h, true)?,
        })
    }

    /// Channel only. The hold is not stepped.
    pub(crate) fn observe(&mut self, row: &Observation<ResampledBar>) -> Result<(), StrategyError> {
        let _ready = self.ingest(row)?;
        Ok(())
    }

    pub(crate) fn push(
        &mut self,
        row: &Observation<ResampledBar>,
        _book: Option<crate::DecisionBook>,
    ) -> Result<Option<parangsae_signals::SignalOutput>, StrategyError> {
        let ready = self.ingest(row)?;
        let ChannelReading::Ready(signal) = ready.channel else {
            return Ok(None);
        };
        if ready.decision_us < WARMUP_30D_US {
            return Ok(None);
        }
        let side = self.hold.step(ready.decision_us, signal)?;
        Ok(Some(emitted(
            &ready.bar,
            ready.decision_us,
            position_target(side)?,
        )))
    }

    fn ingest(&mut self, row: &Observation<ResampledBar>) -> Result<ChannelReady, StrategyError> {
        let view = self.cursor.admit(row)?;
        let decision_us = decision_micros(&view);
        let bar = *view.value();
        let channel = self.channel.step(&bar);
        Ok(ChannelReady {
            bar,
            decision_us,
            channel,
        })
    }

    pub(crate) fn dropped_entries(&self) -> u64 {
        self.hold.dropped()
    }
}

struct ChannelReady {
    bar: ResampledBar,
    decision_us: i64,
    channel: ChannelReading,
}
