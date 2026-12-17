//! S03 `squeeze-breakout`. Donchian as in S02, gated by `volregime` rank at t−1.

use std::collections::BTreeMap;

use parangsae_core::{BarInterval, Observation, ResampledBar};

use crate::donchian::{ChannelReading, DonchianChannel};
use crate::error::StrategyError;
use crate::series::{
    decision_micros, emitted, position_target, positive_usize, Cursor, Hold, WARMUP_30D_US,
};
use crate::vol::VolTracker;

pub(crate) struct Squeeze {
    theta_ticks: i64,
    cursor: Cursor,
    channel: DonchianChannel,
    vol: VolTracker,
    prev_rank: Option<i64>,
    hold: Hold,
}

impl Squeeze {
    pub(crate) fn from_params(params: &BTreeMap<String, i64>) -> Result<Self, StrategyError> {
        let n = positive_usize(*params.get("n").ok_or(StrategyError::Param("n"))?, "n")?;
        let theta = *params.get("theta").ok_or(StrategyError::Param("theta"))?;
        if theta < 0 {
            return Err(StrategyError::Param("theta"));
        }
        let hold_h = *params.get("hold_h").ok_or(StrategyError::Param("hold_h"))?;
        Ok(Self {
            theta_ticks: theta,
            cursor: Cursor::new(BarInterval::H1),
            channel: DonchianChannel::new(n),
            vol: VolTracker::new()?,
            prev_rank: None,
            hold: Hold::new(hold_h, false)?,
        })
    }

    /// Channel and vol rank only. The hold is not stepped.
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
        let Some(p_prev) = ready.gate else {
            return Ok(None);
        };
        let ChannelReading::Ready(breakout) = ready.channel else {
            return Ok(None);
        };
        if ready.decision_us < WARMUP_30D_US {
            return Ok(None);
        }
        let signal = if p_prev <= self.theta_ticks {
            breakout
        } else {
            None
        };
        let side = self.hold.step(ready.decision_us, signal)?;
        Ok(Some(emitted(
            &ready.bar,
            ready.decision_us,
            position_target(side)?,
        )))
    }

    fn ingest(&mut self, row: &Observation<ResampledBar>) -> Result<SqueezeReady, StrategyError> {
        let view = self.cursor.admit(row)?;
        let decision_us = decision_micros(&view);
        let bar = *view.value();
        let channel = self.channel.step(&bar);
        let rank = self.vol.push(row)?;
        let gate = self.prev_rank;
        self.prev_rank = rank;
        Ok(SqueezeReady {
            bar,
            decision_us,
            channel,
            gate,
        })
    }

    pub(crate) fn dropped_entries(&self) -> u64 {
        self.hold.dropped()
    }
}

struct SqueezeReady {
    bar: ResampledBar,
    decision_us: i64,
    channel: ChannelReading,
    gate: Option<i64>,
}
