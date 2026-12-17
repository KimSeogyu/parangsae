//! S01 `tsmom-slow` and the H1 daily cadence. The scaled return is `signals::Tsmom`.

use std::collections::BTreeMap;

use libm::sqrt;
use parangsae_core::{BarInterval, DecisionTime, Observation, ResampledBar, UtcMicros};
use parangsae_signals::{drive, Decision, Target, Tsmom};

use crate::error::StrategyError;
use crate::series::{
    decision_micros, ticks_to_unit, utc_hour, Cursor, DeadbandTarget, DecisionBook, Ring,
    WARMUP_30D_US, WARMUP_60D_US,
};

const DEFAULT_DEADBAND_TICKS: i64 = 25_000_000;

enum Cadence {
    EveryBar,
    Daily { hour: i64, live: bool },
}

pub(crate) struct TsmomSlow {
    leg: TsmomLeg,
    target: DeadbandTarget,
    cadence: Cadence,
    warmup_us: i64,
}

impl TsmomSlow {
    pub(crate) fn from_params(params: &BTreeMap<String, i64>) -> Result<Self, StrategyError> {
        Self::build(params, false)
    }

    pub(crate) fn h1(params: &BTreeMap<String, i64>) -> Result<Self, StrategyError> {
        Self::build(params, true)
    }

    fn build(params: &BTreeMap<String, i64>, hourly: bool) -> Result<Self, StrategyError> {
        let minutes = *params
            .get("interval")
            .ok_or(StrategyError::Param("interval"))?;
        let interval = match minutes {
            60 => BarInterval::H1,
            240 => BarInterval::H4,
            _ => return Err(StrategyError::Param("interval")),
        };
        let n_raw = *params.get("n").ok_or(StrategyError::Param("n"))?;
        let n = u16::try_from(n_raw).map_err(|_| StrategyError::Param("n"))?;
        if !n_supported(n) {
            return Err(StrategyError::Param("n"));
        }
        let c = *params.get("c").ok_or(StrategyError::Param("c"))?;
        let deadband = match params.get("deadband").copied() {
            Some(ticks) => ticks,
            None if hourly => return Err(StrategyError::Param("deadband")),
            None => DEFAULT_DEADBAND_TICKS,
        };
        let target = DeadbandTarget::new(deadband)?;
        let cadence = match params.get("decision_hour_utc").copied() {
            Some(hour) if (0..24).contains(&hour) => Cadence::Daily { hour, live: false },
            Some(_) => return Err(StrategyError::Param("decision_hour_utc")),
            None if hourly => return Err(StrategyError::Param("decision_hour_utc")),
            None => Cadence::EveryBar,
        };
        Ok(Self {
            leg: TsmomLeg::new(interval, n, c)?,
            target,
            cadence,
            warmup_us: if hourly { WARMUP_60D_US } else { WARMUP_30D_US },
        })
    }

    pub(crate) fn interval(&self) -> BarInterval {
        self.leg.interval
    }

    /// Ring only. `held` and `accept` stay put, so a warmup target cannot reopen.
    pub(crate) fn observe(&mut self, row: &Observation<ResampledBar>) -> Result<(), StrategyError> {
        let _ready = self.leg.push_row(row)?;
        Ok(())
    }

    pub(crate) fn push(
        &mut self,
        row: &Observation<ResampledBar>,
        book: Option<DecisionBook>,
    ) -> Result<Option<parangsae_signals::SignalOutput>, StrategyError> {
        let Some(ready) = self.leg.push_row(row)? else {
            return Ok(None);
        };
        if ready.decision_us < self.warmup_us {
            return Ok(None);
        }
        match &mut self.cadence {
            Cadence::EveryBar => {
                self.target.update(ready.target, book)?;
            }
            Cadence::Daily { hour, live } => {
                if utc_hour(ready.decision_us)? != *hour {
                    if !*live {
                        return Ok(None);
                    }
                    return Ok(Some(self.target.emit(&ready.bar, ready.decision_us)));
                }
                self.target.update(ready.target, book)?;
                *live = true;
            }
        }
        Ok(Some(self.target.emit(&ready.bar, ready.decision_us)))
    }
}

pub(crate) struct TsmomLeg {
    interval: BarInterval,
    n: u16,
    r_scale: f64,
    cursor: Cursor,
    ring: Ring,
    last: Target,
    ready: bool,
}

impl TsmomLeg {
    pub(crate) fn new(interval: BarInterval, n: u16, c_ticks: i64) -> Result<Self, StrategyError> {
        if !n_supported(n) {
            return Err(StrategyError::Param("n"));
        }
        let r_scale = r_scale(interval, n, c_ticks)?;
        Ok(Self {
            interval,
            n,
            r_scale,
            cursor: Cursor::new(interval),
            ring: Ring::new(usize::from(n) + 1),
            last: Target::FLAT,
            ready: false,
        })
    }

    pub(crate) fn ready(&self) -> bool {
        self.ready
    }

    pub(crate) fn last(&self) -> Target {
        self.last
    }

    pub(crate) fn push_row(
        &mut self,
        row: &Observation<ResampledBar>,
    ) -> Result<Option<LegOut>, StrategyError> {
        let view = self.cursor.admit(row)?;
        let decision_us = decision_micros(&view);
        let bar = *view.value();
        self.ring.push(row.clone());
        let rows = self.ring.to_vec();
        let decision = DecisionTime::from_micros(UtcMicros::from_micros(decision_us));
        let raw = drive_n(self.n, self.interval, self.r_scale, &rows, decision)?;
        if let Some(raw) = raw {
            let target = match raw.decision {
                Decision::Target(target) => target,
                Decision::Flat(_) => return Err(StrategyError::Param("tsmom")),
            };
            self.last = target;
            self.ready = true;
            return Ok(Some(LegOut {
                bar,
                decision_us,
                target,
            }));
        }
        Ok(None)
    }
}

pub(crate) struct LegOut {
    pub bar: ResampledBar,
    pub decision_us: i64,
    pub target: Target,
}

fn r_scale(interval: BarInterval, n: u16, c_ticks: i64) -> Result<f64, StrategyError> {
    let c = ticks_to_unit(c_ticks)?;
    if !c.is_finite() || c <= 0.0 {
        return Err(StrategyError::Param("c"));
    }
    let (r0, n0) = match interval {
        BarInterval::H1 => (0.05, 24.0),
        BarInterval::H4 => (0.10, 42.0),
    };
    let scale = c * r0 * sqrt(f64::from(n) / n0);
    if scale.is_finite() && scale > 0.0 {
        Ok(scale)
    } else {
        Err(StrategyError::Param("c"))
    }
}

fn n_supported(n: u16) -> bool {
    matches!(n, 24 | 42 | 72 | 90 | 168 | 180 | 360)
}

fn drive_n(
    n: u16,
    interval: BarInterval,
    r_scale: f64,
    rows: &[Observation<ResampledBar>],
    decision: DecisionTime,
) -> Result<Option<parangsae_signals::SignalOutput>, StrategyError> {
    match n {
        24 => drive(&Tsmom::<24>::new(interval, r_scale)?, rows, decision).map_err(Into::into),
        42 => drive(&Tsmom::<42>::new(interval, r_scale)?, rows, decision).map_err(Into::into),
        72 => drive(&Tsmom::<72>::new(interval, r_scale)?, rows, decision).map_err(Into::into),
        90 => drive(&Tsmom::<90>::new(interval, r_scale)?, rows, decision).map_err(Into::into),
        168 => drive(&Tsmom::<168>::new(interval, r_scale)?, rows, decision).map_err(Into::into),
        180 => drive(&Tsmom::<180>::new(interval, r_scale)?, rows, decision).map_err(Into::into),
        360 => drive(&Tsmom::<360>::new(interval, r_scale)?, rows, decision).map_err(Into::into),
        _ => Err(StrategyError::Param("n")),
    }
}
