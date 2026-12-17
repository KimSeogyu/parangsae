//! One parsed Vision row. Payload equality ignores `received_ts`.

use parangsae_core::{Amount, AvailableTs, EventTs, Qty, Ratio, ReceivedTs, Symbol, UtcMicros};

use super::{FaultReport, SCHEMA_KLINE_HEADER, SCHEMA_KLINE_HEADERLESS};

pub const ONE_HOUR_US: i64 = 3_600_000_000;
pub const EIGHT_HOURS_US: i64 = 8 * ONE_HOUR_US;
pub const SPECIAL_DIVIDEND_OFFSET_US: i64 = 1_000_000;

/// Exhaustive settlement kind parsed from a Vision funding row at the boundary.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum FundingSettlementKind {
    Regular { interval_hours: u8 },
    SpecialDividend,
}

impl FundingSettlementKind {
    pub const fn interval_hours(self) -> u8 {
        match self {
            Self::Regular { interval_hours } => interval_hours,
            Self::SpecialDividend => 1,
        }
    }

    pub const fn is_special_dividend(self) -> bool {
        match self {
            Self::Regular { .. } => false,
            Self::SpecialDividend => true,
        }
    }
}

/// OHLC domain. Premium bars are ratios. Trade, mark, index, and spot bars are prices.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum TickDomain {
    Price,
    Ratio,
}

impl TickDomain {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Price => "price",
            Self::Ratio => "ratio",
        }
    }

    pub fn parse(text: &str) -> Option<Self> {
        match text {
            "price" => Some(Self::Price),
            "ratio" => Some(Self::Ratio),
            _ => None,
        }
    }
}

#[derive(Clone, Debug)]
pub struct KlineFact {
    pub symbol: Symbol,
    pub interval_us: i64,
    pub open_time: UtcMicros,
    pub close_time: UtcMicros,
    pub open_ticks: i64,
    pub high_ticks: i64,
    pub low_ticks: i64,
    pub close_ticks: i64,
    pub volume: Qty,
    pub quote_volume: Amount,
    pub count: i64,
    pub taker_buy_volume: Qty,
    pub taker_buy_quote_volume: Amount,
    pub event_ts: EventTs,
    pub available_ts: AvailableTs,
    pub received_ts: ReceivedTs,
    /// Raw CSV layout. The two known header layouts normalize to the same fact.
    pub schema_version: u32,
    pub tick_domain: TickDomain,
}

impl PartialEq for KlineFact {
    fn eq(&self, other: &Self) -> bool {
        self.symbol == other.symbol
            && self.interval_us == other.interval_us
            && self.open_time == other.open_time
            && self.close_time == other.close_time
            && self.open_ticks == other.open_ticks
            && self.high_ticks == other.high_ticks
            && self.low_ticks == other.low_ticks
            && self.close_ticks == other.close_ticks
            && self.volume == other.volume
            && self.quote_volume == other.quote_volume
            && self.count == other.count
            && self.taker_buy_volume == other.taker_buy_volume
            && self.taker_buy_quote_volume == other.taker_buy_quote_volume
            && self.event_ts == other.event_ts
            && self.available_ts == other.available_ts
            && (self.schema_version == other.schema_version
                || matches!(
                    (self.schema_version, other.schema_version),
                    (SCHEMA_KLINE_HEADERLESS, SCHEMA_KLINE_HEADER)
                        | (SCHEMA_KLINE_HEADER, SCHEMA_KLINE_HEADERLESS)
                ))
            && self.tick_domain == other.tick_domain
    }
}

impl Eq for KlineFact {}

#[derive(Clone, Debug)]
pub struct FundingFact {
    pub symbol: Symbol,
    pub raw_calc_time: UtcMicros,
    pub funding_time: UtcMicros,
    pub interval_hours: i64,
    pub rate: Ratio,
    pub event_ts: EventTs,
    pub available_ts: AvailableTs,
    pub received_ts: ReceivedTs,
    pub schema_version: u32,
}

impl PartialEq for FundingFact {
    fn eq(&self, other: &Self) -> bool {
        self.symbol == other.symbol
            && self.raw_calc_time == other.raw_calc_time
            && self.funding_time == other.funding_time
            && self.interval_hours == other.interval_hours
            && self.rate == other.rate
            && self.event_ts == other.event_ts
            && self.available_ts == other.available_ts
            && self.schema_version == other.schema_version
    }
}

impl Eq for FundingFact {}

impl FundingFact {
    /// Classifies a stored funding fact into its settlement kind and verifies
    /// that `interval_hours` and `funding_time` agree with the settlement grid.
    pub fn settlement_kind(&self) -> Result<FundingSettlementKind, FaultReport> {
        let micros = self.funding_time.micros();
        if micros < 0 {
            return Err(FaultReport {
                name: "funding_snap",
                detail: format!("funding_time {micros} is before the unix epoch"),
            });
        }
        match self.interval_hours {
            8 => {
                if micros % EIGHT_HOURS_US == 0 {
                    Ok(FundingSettlementKind::Regular { interval_hours: 8 })
                } else {
                    Err(FaultReport {
                        name: "funding_extra",
                        detail: format!("funding_time {micros} is not on the 8h grid"),
                    })
                }
            }
            1 => match micros % ONE_HOUR_US {
                0 => Ok(FundingSettlementKind::Regular { interval_hours: 1 }),
                SPECIAL_DIVIDEND_OFFSET_US => Ok(FundingSettlementKind::SpecialDividend),
                _ => Err(FaultReport {
                    name: "funding_extra",
                    detail: format!(
                        "funding_time {micros} is neither on the 1h grid nor a +1s special dividend slot"
                    ),
                }),
            },
            other => Err(FaultReport {
                name: "funding_interval",
                detail: format!("interval_hours is {other}"),
            }),
        }
    }
}

#[derive(Clone, Debug)]
pub struct MetricsFact {
    pub symbol: Symbol,
    pub create_time: UtcMicros,
    pub sum_open_interest: Qty,
    pub sum_open_interest_value: Amount,
    pub count_toptrader_long_short_ratio: Ratio,
    pub sum_toptrader_long_short_ratio: Ratio,
    pub count_long_short_ratio: Ratio,
    pub sum_taker_long_short_vol_ratio: Ratio,
    pub event_ts: EventTs,
    pub available_ts: AvailableTs,
    pub received_ts: ReceivedTs,
    pub available_lag_verified: bool,
    pub schema_version: u32,
}

impl PartialEq for MetricsFact {
    fn eq(&self, other: &Self) -> bool {
        self.symbol == other.symbol
            && self.create_time == other.create_time
            && self.sum_open_interest == other.sum_open_interest
            && self.sum_open_interest_value == other.sum_open_interest_value
            && self.count_toptrader_long_short_ratio == other.count_toptrader_long_short_ratio
            && self.sum_toptrader_long_short_ratio == other.sum_toptrader_long_short_ratio
            && self.count_long_short_ratio == other.count_long_short_ratio
            && self.sum_taker_long_short_vol_ratio == other.sum_taker_long_short_vol_ratio
            && self.event_ts == other.event_ts
            && self.available_ts == other.available_ts
            && self.available_lag_verified == other.available_lag_verified
            && self.schema_version == other.schema_version
    }
}

impl Eq for MetricsFact {}

#[derive(Clone, Debug)]
pub struct BookFact {
    pub symbol: Symbol,
    pub timestamp: UtcMicros,
    pub percentage: Ratio,
    pub depth: Qty,
    pub notional: Amount,
    pub level_schema: u32,
    pub event_ts: EventTs,
    pub available_ts: AvailableTs,
    pub received_ts: ReceivedTs,
    pub schema_version: u32,
}

impl PartialEq for BookFact {
    fn eq(&self, other: &Self) -> bool {
        self.symbol == other.symbol
            && self.timestamp == other.timestamp
            && self.percentage == other.percentage
            && self.depth == other.depth
            && self.notional == other.notional
            && self.level_schema == other.level_schema
            && self.event_ts == other.event_ts
            && self.available_ts == other.available_ts
            && self.schema_version == other.schema_version
    }
}

impl Eq for BookFact {}
