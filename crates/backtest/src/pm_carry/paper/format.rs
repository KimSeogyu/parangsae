//! Status snapshots and JSON / human-readable telemetry formatting.

use parangsae_core::Symbol;
use parangsae_execution::pm_carry::PhaseTag;
use serde_json::{json, Map, Value};

use super::EntryBlockReason;

const SCALE_I64: i64 = 100_000_000;

/// Per-symbol status snapshot emitted on every poll.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PaperSymbolStatus {
    pub symbol: Symbol,
    pub phase: PhaseTag,
    pub spot_qty_ticks: i64,
    pub perp_short_qty_ticks: i64,
    pub spot_bid_ticks: i64,
    pub spot_ask_ticks: i64,
    pub perp_bid_ticks: i64,
    pub perp_ask_ticks: i64,
    pub mark_price_ticks: i64,
    pub spot_spread_bps: i64,
    pub perp_spread_bps: i64,
    pub entry_basis_bps: i64,
    pub last_funding_rate_ticks: i64,
    pub trailing_72h_funding_ticks: i64,
    pub entry_eligible: bool,
    pub entry_block_reasons: Vec<EntryBlockReason>,
    pub resting_maker_limit_ticks: Option<i64>,
    pub funding_net_ticks: i64,
    pub fees_paid_ticks: i64,
    pub maker_quotes_placed: u64,
    pub maker_quotes_filled: u64,
    pub maker_quotes_timed_out: u64,
    pub spot_hedges_filled: u64,
    pub funding_settlements_applied: u64,
}

/// Portfolio-level status snapshot emitted on every poll.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PaperStatusSnapshot {
    pub utc_ms: u64,
    pub tick_count: u64,
    pub strategy_provenance: String,
    pub risk_mode: String,
    pub halt_epoch: u64,
    pub initial_usdt_ticks: i64,
    pub total_equity_ticks: i64,
    pub adjusted_equity_ticks: i64,
    pub cm_usdt_ticks: i64,
    pub um_usdt_ticks: i64,
    pub usdt_balance_ticks: i64,
    pub uni_mmr_bps: Option<u64>,
    pub total_funding_net_ticks: i64,
    pub total_fees_paid_ticks: i64,
    pub total_interest_paid_ticks: i64,
    pub net_pnl_ticks: i64,
    pub net_return_bps: i64,
    pub symbols: Vec<PaperSymbolStatus>,
}

impl PaperStatusSnapshot {
    pub fn to_json_string(&self) -> String {
        let mut sym_map = Map::new();
        for s in &self.symbols {
            sym_map.insert(
                s.symbol.as_str().to_owned(),
                json!({
                    "entry_basis_bps": s.entry_basis_bps,
                    "entry_block_reasons": s
                        .entry_block_reasons
                        .iter()
                        .map(EntryBlockReason::code)
                        .collect::<Vec<_>>(),
                    "entry_eligible": s.entry_eligible,
                    "fees_paid_ticks": s.fees_paid_ticks,
                    "funding_net_ticks": s.funding_net_ticks,
                    "funding_settlements_applied": s.funding_settlements_applied,
                    "last_funding_rate_ticks": s.last_funding_rate_ticks,
                    "maker_quotes_filled": s.maker_quotes_filled,
                    "maker_quotes_placed": s.maker_quotes_placed,
                    "maker_quotes_timed_out": s.maker_quotes_timed_out,
                    "mark_price_ticks": s.mark_price_ticks,
                    "perp_ask_ticks": s.perp_ask_ticks,
                    "perp_bid_ticks": s.perp_bid_ticks,
                    "perp_short_qty_ticks": s.perp_short_qty_ticks,
                    "perp_spread_bps": s.perp_spread_bps,
                    "phase": format!("{:?}", s.phase),
                    "resting_maker_limit_ticks": s.resting_maker_limit_ticks,
                    "spot_ask_ticks": s.spot_ask_ticks,
                    "spot_bid_ticks": s.spot_bid_ticks,
                    "spot_hedges_filled": s.spot_hedges_filled,
                    "spot_qty_ticks": s.spot_qty_ticks,
                    "spot_spread_bps": s.spot_spread_bps,
                    "trailing_72h_funding_ticks": s.trailing_72h_funding_ticks,
                }),
            );
        }
        json!({
            "adjusted_equity_ticks": self.adjusted_equity_ticks,
            "cm_usdt_ticks": self.cm_usdt_ticks,
            "halt_epoch": self.halt_epoch,
            "initial_usdt_ticks": self.initial_usdt_ticks,
            "net_pnl_ticks": self.net_pnl_ticks,
            "net_return_bps": self.net_return_bps,
            "risk_mode": self.risk_mode,
            "strategy_provenance": self.strategy_provenance,
            "symbols": Value::Object(sym_map),
            "tick_count": self.tick_count,
            "total_equity_ticks": self.total_equity_ticks,
            "total_fees_paid_ticks": self.total_fees_paid_ticks,
            "total_funding_net_ticks": self.total_funding_net_ticks,
            "total_interest_paid_ticks": self.total_interest_paid_ticks,
            "um_usdt_ticks": self.um_usdt_ticks,
            "uni_mmr_bps": self.uni_mmr_bps,
            "usdt_balance_ticks": self.usdt_balance_ticks,
            "utc_ms": self.utc_ms,
        })
        .to_string()
    }

    pub fn format_human_line(&self) -> String {
        let eq = format_usdt_2dp(self.total_equity_ticks);
        let pnl = format_signed_usdt_2dp(self.net_pnl_ticks);
        let fund = format_signed_usdt_2dp(self.total_funding_net_ticks);
        let fees = format_usdt_2dp(self.total_fees_paid_ticks);
        let intr = format_usdt_2dp(self.total_interest_paid_ticks);
        let mmr = match self.uni_mmr_bps {
            None => "INF(flat)".to_owned(),
            Some(bps) => format!("{}.{:02}x", bps / 10_000, (bps % 10_000) / 100),
        };
        let mut syms = String::new();
        for s in &self.symbols {
            if !syms.is_empty() {
                syms.push_str(" | ");
            }
            let f72_bp = s.trailing_72h_funding_ticks / 10_000;
            let f72_frac = (s.trailing_72h_funding_ticks.abs() % 10_000) / 100;
            let short_flag = if s.perp_short_qty_ticks > 0 {
                "SHORT"
            } else if s.resting_maker_limit_ticks.is_some() {
                "QUOTING"
            } else {
                "FLAT"
            };
            let gate_text = if s.entry_eligible {
                "elig=Y".to_owned()
            } else {
                let codes: Vec<&str> = s
                    .entry_block_reasons
                    .iter()
                    .map(EntryBlockReason::code)
                    .collect();
                format!("block={}", codes.join("+"))
            };
            syms.push_str(&format!(
                "{}:{} f72={}.{:02}bp basis={}bp {} fill={}/{}",
                s.symbol,
                short_flag,
                f72_bp,
                f72_frac,
                s.entry_basis_bps,
                gate_text,
                s.maker_quotes_filled,
                s.maker_quotes_placed,
            ));
        }
        format!(
            "[tick={} prov={} mode={} epoch={}] eq={} USDT pnl={} ({}bp) fund={} fees={} int={} mmr={} || {}",
            self.tick_count, self.strategy_provenance, self.risk_mode, self.halt_epoch, eq, pnl, self.net_return_bps, fund, fees, intr, mmr, syms
        )
    }
}

fn format_usdt_2dp(ticks: i64) -> String {
    let abs = i128::from(ticks).abs();
    let whole = abs / i128::from(SCALE_I64);
    let cents = (abs % i128::from(SCALE_I64)) / 1_000_000;
    if ticks < 0 {
        format!("-{whole}.{cents:02}")
    } else {
        format!("{whole}.{cents:02}")
    }
}

fn format_signed_usdt_2dp(ticks: i64) -> String {
    let formatted = format_usdt_2dp(ticks);
    if ticks >= 0 {
        format!("+{formatted}")
    } else {
        formatted
    }
}
