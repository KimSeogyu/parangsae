//! Equity, fills, round trips, and the on-disk report.
//! Integer fields are written as integer strings so a tick is not a float.

use std::fs;
use std::io;
use std::path::Path;

use parangsae_core::{Ratio, Side, UtcMicros};
use parangsae_sim::{Cash, Costs, Fill, FundingEvent};
use parangsae_strategies::{ActualHold, H4Event, H4Observation};
use serde::Serialize;

use crate::date::UtcDate;
use crate::engine::{MarkAbsence, UtcRange};
use crate::signal::{Decision, FlatReason, SignalOutput};
use crate::tape::AppliedOverlay;

/// A position that left zero. `close_ts` is empty while the trip is still open.
/// `pnl` is the sum of cash flows in the trip: fills, fees, and funding.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct RoundTrip {
    pub open_ts: UtcMicros,
    pub close_ts: Option<UtcMicros>,
    pub side: Side,
    pub qty: parangsae_core::Qty,
    pub pnl: Cash,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum ForcedExitReason {
    Terminal,
    Ruin,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct ForcedExit {
    pub trigger: UtcMicros,
    pub filled_at: UtcMicros,
    pub reason: ForcedExitReason,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct H4Trade {
    pub trade: RoundTrip,
    pub event: H4Event,
    pub hold: ActualHold,
    pub slippage_cost: Cash,
    pub funding: Vec<FundingEvent>,
    pub fills: Vec<Fill>,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum H4EntryDropReason {
    DevelopmentBoundary,
    ZeroLots,
    Terminal,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct H4EntryDrop {
    pub event: H4Event,
    pub at: UtcMicros,
    pub reason: H4EntryDropReason,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct H4Trace {
    pub scored: UtcRange,
    pub observations: Vec<H4Observation>,
    pub trades: Vec<H4Trade>,
    pub entry_drops: Vec<H4EntryDrop>,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Metrics {
    pub days: u32,
    pub total_return: Ratio,
    pub max_drawdown: Ratio,
    pub sharpe_daily: Option<Ratio>,
    pub sharpe_annual: Option<Ratio>,
    pub turnover: Ratio,
    pub fees_paid: Cash,
    pub funding_net: Cash,
    pub fills: u32,
    pub trades: u32,
}

#[derive(Clone, Debug)]
pub struct Report {
    pub equity_curve: Vec<(UtcMicros, Cash)>,
    pub daily_equity: Vec<(UtcDate, Cash)>,
    pub fills: Vec<Fill>,
    pub funding: Vec<FundingEvent>,
    pub trades: Vec<RoundTrip>,
    pub metrics: Metrics,
    pub costs: Costs,
    pub bars: u64,
    pub ruined: Option<UtcMicros>,
    pub dropped_orders: u64,
    pub warmup_bars: u64,
    pub flat_funding_stale: u64,
    pub flat_funding_slot_missing: u64,
    /// Minutes a resting order skipped because `count` was 0.
    pub n_refused_fills: u64,
    /// Cash lost to a worse fill price. The fee is not included.
    pub slippage_cost: Cash,
    /// Strategy-initiated settlements that changed the held quantity.
    pub n_rebalances: u64,
    /// Realized held-position sign flips. Both sides are nonzero.
    pub n_sign_changes: u64,
    /// Realized forced closes at a fold/data end, forced-flat window, or ruin.
    pub n_forced_exits: u64,
    pub forced_exits: Vec<ForcedExit>,
    pub h4: Option<H4Trace>,
    pub signal_outputs: Vec<SignalOutput>,
    pub overlays: Vec<AppliedOverlay>,
    pub mark_gaps: Vec<MarkAbsence>,
    pub forced_flat: Vec<UtcRange>,
}

impl Report {
    pub fn equity_end(&self) -> Option<Cash> {
        self.equity_curve.last().map(|(_, cash)| *cash)
    }

    /// Writes `equity.csv`, `fills.csv`, `trades.csv`, `funding.csv`, and `metrics.json`.
    pub fn write_dir(&self, path: &Path) -> io::Result<()> {
        fs::create_dir_all(path)?;
        fs::write(path.join("equity.csv"), equity_csv(&self.equity_curve))?;
        fs::write(path.join("fills.csv"), fills_csv(&self.fills))?;
        fs::write(path.join("trades.csv"), trades_csv(&self.trades))?;
        fs::write(path.join("funding.csv"), funding_csv(&self.funding))?;
        fs::write(
            path.join("signal_outputs.csv"),
            signal_csv(&self.signal_outputs),
        )?;
        fs::write(path.join("metrics.json"), metrics_json(self)?)?;
        Ok(())
    }
}

pub(crate) fn daily_equity(curve: &[(UtcMicros, Cash)]) -> Vec<(UtcDate, Cash)> {
    let mut out = Vec::new();
    for (ts, cash) in curve {
        let day = UtcDate::from_micros(*ts);
        if let Some((last_day, last_cash)) = out.last_mut() {
            if *last_day == day {
                *last_cash = *cash;
                continue;
            }
        }
        out.push((day, *cash));
    }
    out
}

fn equity_csv(curve: &[(UtcMicros, Cash)]) -> String {
    let mut out = String::from("close_time_us,equity_ticks\n");
    for (ts, cash) in curve {
        out.push_str(&format!("{},{}\n", ts.micros(), cash.0));
    }
    out
}

fn fills_csv(fills: &[Fill]) -> String {
    let mut out = String::from("ts_us,side,qty_ticks,price_ticks,fee_ticks\n");
    for fill in fills {
        out.push_str(&format!(
            "{},{},{},{},{}\n",
            fill.ts.micros(),
            fill.side,
            fill.qty.ticks(),
            fill.price.ticks(),
            fill.fee.0
        ));
    }
    out
}

fn trades_csv(trades: &[RoundTrip]) -> String {
    let mut out = String::from("open_ts_us,close_ts_us,side,qty_ticks,pnl_ticks\n");
    for trade in trades {
        let close = trade
            .close_ts
            .map(|ts| ts.micros().to_string())
            .unwrap_or_default();
        out.push_str(&format!(
            "{},{},{},{},{}\n",
            trade.open_ts.micros(),
            close,
            trade.side,
            trade.qty.ticks(),
            trade.pnl.0
        ));
    }
    out
}

fn funding_csv(events: &[FundingEvent]) -> String {
    let mut out = String::from("ts_us,rate_ticks,mark_ticks,position_ticks,amount_ticks\n");
    for event in events {
        out.push_str(&format!(
            "{},{},{},{},{}\n",
            event.ts.micros(),
            event.rate.ticks(),
            event.mark.ticks(),
            event.position.0,
            event.amount.0
        ));
    }
    out
}

#[derive(Serialize)]
struct MetricsJson<'a> {
    days: String,
    total_return_ticks: String,
    max_drawdown_ticks: String,
    sharpe_daily_ticks: Option<String>,
    sharpe_annual_ticks: Option<String>,
    turnover_ticks: String,
    fees_paid_ticks: String,
    funding_net_ticks: String,
    fills: String,
    trades: String,
    taker_fee_bps: String,
    slippage_bps: String,
    bars: String,
    scale: &'static str,
    ruined_us: Option<String>,
    dropped_orders: String,
    warmup_bars: String,
    flat_funding_stale: String,
    flat_funding_slot_missing: String,
    n_refused_fills: String,
    overlays: Vec<OverlayJson<'a>>,
    mark_gaps: Vec<MarkGapJson>,
    forced_flat: Vec<RangeJson>,
}

#[derive(Serialize)]
struct OverlayJson<'a> {
    dataset: &'a str,
    path: &'a str,
    sha256: &'a str,
}

#[derive(Serialize)]
struct MarkGapJson {
    first_open_us: String,
    last_open_us: String,
    known_source_absence: bool,
}

#[derive(Serialize)]
struct RangeJson {
    start_us: String,
    end_us: String,
}

fn metrics_json(report: &Report) -> io::Result<String> {
    let metrics = &report.metrics;
    let payload = MetricsJson {
        days: metrics.days.to_string(),
        total_return_ticks: metrics.total_return.ticks().to_string(),
        max_drawdown_ticks: metrics.max_drawdown.ticks().to_string(),
        sharpe_daily_ticks: metrics.sharpe_daily.map(|r| r.ticks().to_string()),
        sharpe_annual_ticks: metrics.sharpe_annual.map(|r| r.ticks().to_string()),
        turnover_ticks: metrics.turnover.ticks().to_string(),
        fees_paid_ticks: metrics.fees_paid.0.to_string(),
        funding_net_ticks: metrics.funding_net.0.to_string(),
        fills: metrics.fills.to_string(),
        trades: metrics.trades.to_string(),
        taker_fee_bps: report.costs.taker_fee.0.to_string(),
        slippage_bps: report.costs.slippage.0.to_string(),
        bars: report.bars.to_string(),
        scale: "100000000",
        ruined_us: report.ruined.map(|ts| ts.micros().to_string()),
        dropped_orders: report.dropped_orders.to_string(),
        warmup_bars: report.warmup_bars.to_string(),
        flat_funding_stale: report.flat_funding_stale.to_string(),
        flat_funding_slot_missing: report.flat_funding_slot_missing.to_string(),
        n_refused_fills: report.n_refused_fills.to_string(),
        overlays: report
            .overlays
            .iter()
            .map(|overlay| OverlayJson {
                dataset: &overlay.dataset,
                path: &overlay.path,
                sha256: &overlay.sha256,
            })
            .collect(),
        mark_gaps: report
            .mark_gaps
            .iter()
            .map(|gap| MarkGapJson {
                first_open_us: gap.first_open.micros().to_string(),
                last_open_us: gap.last_open.micros().to_string(),
                known_source_absence: gap.known_source_absence,
            })
            .collect(),
        forced_flat: report
            .forced_flat
            .iter()
            .map(|range| RangeJson {
                start_us: range.start.micros().to_string(),
                end_us: range.end.micros().to_string(),
            })
            .collect(),
    };
    let mut text = serde_json::to_string_pretty(&payload).map_err(io::Error::other)?;
    text.push('\n');
    Ok(text)
}

fn signal_csv(outputs: &[SignalOutput]) -> String {
    let mut out = String::from(
        "decision_ts_us,bar_close_time_us,interval_us,decision,flat_reason,target_ticks\n",
    );
    for output in outputs {
        let (decision, reason, target) = match output.decision {
            Decision::Target(target) => ("target", "", target.ticks().to_string()),
            Decision::Flat(FlatReason::FundingStale) => ("flat", "funding_stale", "0".to_owned()),
            Decision::Flat(FlatReason::FundingSlotMissing) => {
                ("flat", "funding_slot_missing", "0".to_owned())
            }
        };
        out.push_str(&format!(
            "{},{},{},{},{},{}\n",
            output.decision_ts.micros().micros(),
            output.bar_close_time_us.micros(),
            output.interval.micros(),
            decision,
            reason,
            target
        ));
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;
    use parangsae_sim::{FeeBps, SlippageBps};

    #[test]
    fn metrics_json_escapes_control_characters_and_parses_as_valid_json() {
        let report = Report {
            equity_curve: Vec::new(),
            daily_equity: Vec::new(),
            fills: Vec::new(),
            funding: Vec::new(),
            trades: Vec::new(),
            metrics: Metrics {
                days: 1,
                total_return: Ratio::from_ticks(0),
                max_drawdown: Ratio::from_ticks(0),
                sharpe_daily: None,
                sharpe_annual: Some(Ratio::from_ticks(123)),
                turnover: Ratio::from_ticks(0),
                fees_paid: Cash(0),
                funding_net: Cash(0),
                fills: 0,
                trades: 0,
            },
            costs: Costs {
                taker_fee: FeeBps(5),
                slippage: SlippageBps(2),
            },
            bars: 3,
            ruined: None,
            dropped_orders: 0,
            warmup_bars: 0,
            flat_funding_stale: 0,
            flat_funding_slot_missing: 0,
            n_refused_fills: 0,
            slippage_cost: Cash(0),
            n_rebalances: 0,
            n_sign_changes: 0,
            n_forced_exits: 0,
            forced_exits: Vec::new(),
            h4: None,
            signal_outputs: Vec::new(),
            overlays: vec![AppliedOverlay {
                dataset: "um-kline".to_owned(),
                path: "bad\n\t\"path\\file".to_owned(),
                sha256: "0".repeat(64),
            }],
            mark_gaps: vec![MarkAbsence {
                first_open: UtcMicros::from_micros(60_000_000),
                last_open: UtcMicros::from_micros(120_000_000),
                known_source_absence: true,
            }],
            forced_flat: vec![UtcRange {
                start: UtcMicros::from_micros(0),
                end: UtcMicros::from_micros(60_000_000),
            }],
        };
        let rendered = metrics_json(&report).unwrap();
        assert!(rendered.ends_with('\n'));
        let parsed: serde_json::Value = serde_json::from_str(&rendered).unwrap();
        assert_eq!(parsed["overlays"][0]["path"], "bad\n\t\"path\\file");
        assert_eq!(parsed["sharpe_daily_ticks"], serde_json::Value::Null);
        assert_eq!(parsed["sharpe_annual_ticks"], "123");
        assert_eq!(parsed["mark_gaps"][0]["known_source_absence"], true);
    }
}
