//! S05 `overextension-fade`. Fade `z` when the same-bar vol rank is at most one half.

use std::collections::{BTreeMap, VecDeque};

use libm::{fabs, sqrt};
use parangsae_core::{BarInterval, Observation, ResampledBar};

use crate::error::StrategyError;
use crate::execution::PositionSide;
use crate::series::{
    decision_micros, emitted, log_ratio, position_target, positive_usize, price_f64, sample_sd,
    sign_side, ticks_to_unit, Cursor, Hold, WARMUP_30D_US,
};
use crate::vol::VolTracker;

const SIGMA_BARS: usize = 720;
const QUIET_TICKS: i64 = 50_000_000;

pub(crate) struct Fade {
    l: usize,
    k: f64,
    cursor: Cursor,
    vol: VolTracker,
    returns: VecDeque<f64>,
    prev_close: Option<f64>,
    hold: Hold,
}

impl Fade {
    pub(crate) fn from_params(params: &BTreeMap<String, i64>) -> Result<Self, StrategyError> {
        let l = positive_usize(*params.get("l").ok_or(StrategyError::Param("l"))?, "l")?;
        if l > SIGMA_BARS {
            return Err(StrategyError::Param("l"));
        }
        let k_ticks = *params.get("k").ok_or(StrategyError::Param("k"))?;
        if k_ticks <= 0 {
            return Err(StrategyError::Param("k"));
        }
        let k = ticks_to_unit(k_ticks)?;
        let hold_h = *params.get("hold_h").ok_or(StrategyError::Param("hold_h"))?;
        Ok(Self {
            l,
            k,
            cursor: Cursor::new(BarInterval::H1),
            vol: VolTracker::new()?,
            returns: VecDeque::with_capacity(SIGMA_BARS),
            prev_close: None,
            hold: Hold::new(hold_h, false)?,
        })
    }

    /// Returns and vol rank only. The hold is not stepped.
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
        let Some(rank_ticks) = ready.rank else {
            return Ok(None);
        };
        if self.returns.len() < SIGMA_BARS || ready.decision_us < WARMUP_30D_US {
            return Ok(None);
        }
        let signal = self.event(rank_ticks);
        let side = self.hold.step(ready.decision_us, signal)?;
        Ok(Some(emitted(
            &ready.bar,
            ready.decision_us,
            position_target(side)?,
        )))
    }

    fn ingest(&mut self, row: &Observation<ResampledBar>) -> Result<FadeReady, StrategyError> {
        let view = self.cursor.admit(row)?;
        let decision_us = decision_micros(&view);
        let bar = *view.value();
        let close = price_f64(bar.close())?;
        if let Some(prev) = self.prev_close {
            self.returns.push_back(log_ratio(close, prev)?);
            if self.returns.len() > SIGMA_BARS {
                self.returns.pop_front();
            }
        }
        self.prev_close = Some(close);
        let rank = self.vol.push(row)?;
        Ok(FadeReady {
            bar,
            decision_us,
            rank,
        })
    }

    pub(crate) fn dropped_entries(&self) -> u64 {
        self.hold.dropped()
    }

    fn event(&self, rank_ticks: i64) -> Option<PositionSide> {
        if rank_ticks > QUIET_TICKS {
            return None;
        }
        let sd = sample_sd(&self.returns)?;
        let mut move_l = 0.0;
        for value in self.returns.iter().rev().take(self.l) {
            move_l += *value;
        }
        let width = u16::try_from(self.l).ok()?;
        let sigma = sqrt(f64::from(width)) * sd;
        if !sigma.is_finite() || sigma <= 0.0 {
            return None;
        }
        let z = move_l / sigma;
        if !z.is_finite() || fabs(z) < self.k {
            return None;
        }
        sign_side(z).map(PositionSide::opposite)
    }
}

struct FadeReady {
    bar: ResampledBar,
    decision_us: i64,
    rank: Option<i64>,
}
