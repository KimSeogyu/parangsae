//! Binance Spot and USD-M public wire parsers and live quote types.

use std::collections::{BTreeMap, BTreeSet};

use parangsae_core::{Price, Ratio, Symbol, UtcMicros};
use serde::Deserialize;

use super::super::allocator::{is_special_dividend_offset_us, HOUR_US};
use super::super::math::basis_bps;
use crate::FundingStamp;

const MINUTE_US: i64 = 60_000_000;

/// Parsed live mark and funding data from `GET /fapi/v1/premiumIndex`.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct LiveMarkFunding {
    pub mark_price: Price,
    pub index_price: Price,
    pub last_funding_rate: Ratio,
    pub next_funding_time_ms: u64,
}

/// Combined live Spot + Perp public market snapshot for one symbol.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct LiveQuote {
    pub spot_bid: Price,
    pub spot_ask: Price,
    pub perp_bid: Price,
    pub perp_ask: Price,
    pub mark_price: Price,
    pub index_price: Price,
    pub last_funding_rate: Ratio,
    pub next_funding_time_ms: u64,
}

impl LiveQuote {
    /// Midpoint of Spot bid/ask, floored to exact ticks.
    pub fn spot_mid(&self) -> Result<Price, String> {
        let mid = (i128::from(self.spot_bid.ticks()) + i128::from(self.spot_ask.ticks())) / 2;
        let ticks = i64::try_from(mid).map_err(|_| "spot mid overflow".to_owned())?;
        Price::from_ticks(ticks).map_err(|err| format!("invalid spot mid: {err}"))
    }

    /// `(ask - bid) * 10_000 / bid`, floored in bps.
    pub fn spot_spread_bps(&self) -> i64 {
        basis_bps(self.spot_ask, self.spot_bid)
    }

    /// `(ask - bid) * 10_000 / bid`, floored in bps.
    pub fn perp_spread_bps(&self) -> i64 {
        basis_bps(self.perp_ask, self.perp_bid)
    }

    /// Entry carry basis `(perp_bid - spot_ask) * 10_000 / spot_ask`, floored in bps.
    pub fn entry_basis_bps(&self) -> i64 {
        basis_bps(self.perp_bid, self.spot_ask)
    }
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct WireServerTime {
    server_time: u64,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct WireBookTicker {
    symbol: String,
    bid_price: String,
    ask_price: String,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct WirePremiumIndex {
    symbol: String,
    mark_price: String,
    index_price: String,
    last_funding_rate: String,
    next_funding_time: u64,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct WireFundingHistoryRow {
    symbol: String,
    funding_time: i64,
    funding_rate: String,
}

/// Parses `GET /api/v3/time` or `GET /fapi/v1/time`.
pub fn parse_server_time_ms(json: &str) -> Result<u64, String> {
    let wire: WireServerTime =
        serde_json::from_str(json).map_err(|err| format!("server time json: {err}"))?;
    Ok(wire.server_time)
}

/// Parses `GET /api/v3/ticker/bookTicker` or `GET /fapi/v1/ticker/bookTicker`
/// filtered to `symbols`.
pub fn parse_book_tickers(
    json: &str,
    symbols: &BTreeSet<Symbol>,
) -> Result<BTreeMap<Symbol, (Price, Price)>, String> {
    let rows: Vec<WireBookTicker> =
        serde_json::from_str(json).map_err(|err| format!("bookTicker json: {err}"))?;
    let mut out = BTreeMap::new();
    for row in rows {
        let Ok(sym) = Symbol::new(&row.symbol) else {
            continue;
        };
        if !symbols.contains(&sym) {
            continue;
        }
        let bid = parse_positive_price(&row.bid_price, "bidPrice")?;
        let ask = parse_positive_price(&row.ask_price, "askPrice")?;
        if bid > ask {
            return Err(format!(
                "{sym}: crossed bookTicker bid={} > ask={}",
                bid.ticks(),
                ask.ticks()
            ));
        }
        out.insert(sym, (bid, ask));
    }
    Ok(out)
}

/// Parses `GET /fapi/v1/premiumIndex` filtered to `symbols`.
pub fn parse_premium_index(
    json: &str,
    symbols: &BTreeSet<Symbol>,
) -> Result<BTreeMap<Symbol, LiveMarkFunding>, String> {
    let rows: Vec<WirePremiumIndex> =
        serde_json::from_str(json).map_err(|err| format!("premiumIndex json: {err}"))?;
    let mut out = BTreeMap::new();
    for row in rows {
        let Ok(sym) = Symbol::new(&row.symbol) else {
            continue;
        };
        if !symbols.contains(&sym) {
            continue;
        }
        let mark_price = parse_positive_price(&row.mark_price, "markPrice")?;
        let index_price = parse_positive_price(&row.index_price, "indexPrice")?;
        let rate_ticks = parangsae_execution::papi::parse_decimal_ticks(&row.last_funding_rate)
            .map_err(|err| format!("{sym} lastFundingRate: {err}"))?;
        out.insert(
            sym,
            LiveMarkFunding {
                mark_price,
                index_price,
                last_funding_rate: Ratio::from_ticks(rate_ticks),
                next_funding_time_ms: row.next_funding_time,
            },
        );
    }
    Ok(out)
}

/// Parses `GET /fapi/v1/fundingRate?symbol=<SYM>&limit=<N>` into sorted causal
/// [`FundingStamp`]s (`available = funding_time + 60s`).
pub fn parse_funding_history(json: &str, symbol: &Symbol) -> Result<Vec<FundingStamp>, String> {
    let rows: Vec<WireFundingHistoryRow> =
        serde_json::from_str(json).map_err(|err| format!("fundingRate json: {err}"))?;
    let mut parsed: Vec<(i64, Ratio)> = Vec::with_capacity(rows.len());
    for row in rows {
        if row.symbol != symbol.as_str() {
            return Err(format!(
                "fundingRate symbol mismatch: expected {symbol}, got {}",
                row.symbol
            ));
        }
        let funding_us = row
            .funding_time
            .checked_mul(1_000)
            .ok_or_else(|| "fundingTime overflow".to_owned())?;
        let rate_ticks = parangsae_execution::papi::parse_decimal_ticks(&row.funding_rate)
            .map_err(|err| format!("{symbol} fundingRate: {err}"))?;
        parsed.push((funding_us, Ratio::from_ticks(rate_ticks)));
    }
    parsed.sort_by_key(|(ts, _)| *ts);
    parsed.dedup_by_key(|(ts, _)| *ts);

    let mut out = Vec::with_capacity(parsed.len());
    for (idx, &(ts_us, rate)) in parsed.iter().enumerate() {
        let interval_hours = if is_special_dividend_offset_us(ts_us) && rate.ticks() < 0 {
            1
        } else if idx > 0 {
            let delta_us = ts_us
                .checked_sub(parsed[idx - 1].0)
                .ok_or_else(|| "funding interval overflow".to_owned())?;
            let delta_h = if delta_us > 0 {
                delta_us
                    .checked_add(HOUR_US / 2)
                    .ok_or_else(|| "funding interval overflow".to_owned())?
                    / HOUR_US
            } else {
                0
            };
            if delta_h > 0 {
                delta_h
            } else {
                8
            }
        } else {
            8
        };
        let available_us = ts_us
            .checked_add(MINUTE_US)
            .ok_or_else(|| "funding available overflow".to_owned())?;
        out.push(FundingStamp {
            funding_time: UtcMicros::from_micros(ts_us),
            available: UtcMicros::from_micros(available_us),
            rate,
            interval_hours,
        });
    }
    Ok(out)
}

fn parse_positive_price(raw: &str, field: &str) -> Result<Price, String> {
    let ticks = parangsae_execution::papi::parse_decimal_ticks(raw)
        .map_err(|err| format!("{field}: {err}"))?;
    Price::from_ticks(ticks).map_err(|err| format!("{field}: {err}"))
}
