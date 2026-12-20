//! Read-only parquet tape. Paths follow the collector hive layout.
//! Nothing in this module writes the store.

use std::collections::{HashMap, HashSet};
use std::path::{Path, PathBuf};

use arrow_array::{Array, Int64Array, RecordBatch, StringArray, UInt32Array};
use arrow_schema::Schema;
use parangsae_core::{Price, Qty, Ratio, Symbol, UtcMicros};
use parquet::arrow::arrow_reader::ParquetRecordBatchReaderBuilder;
use parquet::arrow::ProjectionMask;
use parquet::data_type::ByteArray;
use parquet::file::reader::ChunkReader;

use crate::bar::{Bar, FundingStamp, PremiumMinute, Tape, ONE_MINUTE_US};
use crate::canon::{hex_encode, sha256_bytes};
use parangsae_core::UtcDate;

const FUNDING_SCHEMA_VERSION: u32 = 3;
const FUNDING_LAG_US: i64 = 60_000_000;
const ONE_HOUR_US: i64 = 3_600_000_000;
const SPECIAL_DIVIDEND_OFFSET_US: i64 = 1_000_000;
const MICROS_PER_MILLIS: i64 = 1_000;
const POISON: &[u8] = b"PANIC_IF_READ";

const KLINE_REQUIRED_COLS: [&str; 12] = [
    "symbol",
    "interval_us",
    "open_time_us",
    "close_time_us",
    "available_ts_us",
    "open_ticks",
    "high_ticks",
    "low_ticks",
    "close_ticks",
    "volume_ticks",
    "count",
    "schema_version",
];

const PREMIUM_REQUIRED_COLS: [&str; 7] = [
    "symbol",
    "interval_us",
    "open_time_us",
    "available_ts_us",
    "close_ticks",
    "count",
    "schema_version",
];

const FUNDING_REQUIRED_COLS: [&str; 6] = [
    "symbol",
    "funding_time_us",
    "interval_hours",
    "rate_ticks",
    "available_ts_us",
    "schema_version",
];

const OVERLAY_REQUIRED_COLS: [&str; 12] = [
    "resolution",
    "symbol",
    "interval_us",
    "open_time_us",
    "close_time_us",
    "available_ts_us",
    "open_ticks",
    "high_ticks",
    "low_ticks",
    "close_ticks",
    "volume_ticks",
    "schema_version",
];

/// Explicit reader inputs. `overlays` may be empty; there is no default list.
#[derive(Clone, Debug)]
pub struct TapeConfig {
    pub holdout_start: UtcMicros,
    pub overlays: Vec<Overlay>,
    /// Hive root for `parquet/funding-rate`. Klines stay under the load root.
    pub funding_root: PathBuf,
    /// Open `parquet/premium-index-kline` for H5. Other families leave this false.
    pub include_premium: bool,
}

/// A resolution file. The sha is checked before any row is parsed.
#[derive(Clone, Debug)]
pub struct Overlay {
    pub dataset: String,
    pub path: PathBuf,
    pub sha256: [u8; 32],
}

/// What the report records for one applied overlay.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct AppliedOverlay {
    pub dataset: String,
    pub path: String,
    pub sha256: String,
}

const UM_KLINE: &str = "um-kline";
const MARK_KLINE: &str = "mark-price-kline";
const SPOT_KLINE: &str = "spot-kline";
const FUNDING: &str = "funding-rate";
const PREMIUM: &str = "premium-index-kline";

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum TapeError {
    MissingFile {
        path: String,
    },
    Range,
    Interval {
        got: i64,
    },
    FundingInterval {
        got: i64,
    },
    NullColumn {
        name: String,
    },
    UnknownSchema {
        dataset: String,
        got: u32,
    },
    FundingBeforeEvent {
        funding_time: UtcMicros,
    },
    HoldoutRequested,
    BeforeSampleRequested,
    HoldoutRow {
        at: UtcMicros,
    },
    BeforeSample {
        at: UtcMicros,
    },
    OverlaySha {
        path: String,
    },
    OverlayShape {
        open_time: UtcMicros,
    },
    SymbolMismatch {
        got: String,
    },
    MissingColumn {
        name: String,
    },
    ColumnType {
        name: String,
    },
    Scale {
        got: String,
    },
    OffGrid {
        funding_time: UtcMicros,
    },
    BadPrice {
        column: String,
    },
    BadQty {
        column: String,
    },
    BadCloseTime {
        open_time: UtcMicros,
        close_time: UtcMicros,
    },
    LookaheadAvailable {
        open_time: UtcMicros,
        available: UtcMicros,
    },
    BadOhlc {
        open_time: UtcMicros,
    },
    BadCount {
        open_time: UtcMicros,
        count: i64,
    },
    NonMonotonic {
        dataset: String,
        prev: UtcMicros,
        got: UtcMicros,
    },
    Arrow(String),
    Io {
        path: String,
        message: String,
    },
}

impl std::fmt::Display for TapeError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Self::MissingFile { path } => write!(f, "missing parquet file {path}"),
            Self::Range => write!(f, "date range is reversed"),
            Self::Interval { got } => write!(f, "interval_us {got} is not 60000000"),
            Self::FundingInterval { got } => write!(f, "funding interval_hours {got} is invalid"),
            Self::NullColumn { name } => write!(f, "null in column {name}"),
            Self::UnknownSchema { dataset, got } => {
                write!(f, "schema_version {got} is not accepted for {dataset}")
            }
            Self::FundingBeforeEvent { funding_time } => {
                write!(f, "funding available is before the event at {funding_time}")
            }
            Self::HoldoutRequested => write!(f, "requested date is in the holdout"),
            Self::BeforeSampleRequested => {
                write!(f, "requested date is before 2020-12-18")
            }
            Self::HoldoutRow { at } => write!(f, "row {at} is in the holdout"),
            Self::BeforeSample { at } => write!(f, "row {at} is before 2020-12-18"),
            Self::OverlaySha { path } => write!(f, "overlay sha256 mismatch for {path}"),
            Self::OverlayShape { open_time } => {
                write!(f, "overlay open {open_time} is not in the stored grid")
            }
            Self::SymbolMismatch { got } => write!(f, "symbol {got} does not match the request"),
            Self::MissingColumn { name } => write!(f, "missing column {name}"),
            Self::ColumnType { name } => write!(f, "column {name} has the wrong type or length"),
            Self::Scale { got } => write!(f, "parquet scale is {got}"),
            Self::OffGrid { funding_time } => {
                write!(f, "funding stamp {funding_time} is off the interval grid")
            }
            Self::BadPrice { column } => write!(f, "non-positive price in {column}"),
            Self::BadQty { column } => write!(f, "negative quantity in {column}"),
            Self::BadCloseTime {
                open_time,
                close_time,
            } => write!(
                f,
                "kline at {open_time} has invalid close_time {close_time}"
            ),
            Self::LookaheadAvailable {
                open_time,
                available,
            } => write!(
                f,
                "row at {open_time} has lookahead available_ts {available}"
            ),
            Self::BadOhlc { open_time } => {
                write!(f, "kline at {open_time} has invalid OHLC order")
            }
            Self::BadCount { open_time, count } => {
                write!(f, "row at {open_time} has negative count {count}")
            }
            Self::NonMonotonic { dataset, prev, got } => write!(
                f,
                "{dataset} timestamps are not strictly increasing: {got} after {prev}"
            ),
            Self::Arrow(message) => write!(f, "parquet read failed: {message}"),
            Self::Io { path, message } => write!(f, "io error at {path}: {message}"),
        }
    }
}

impl std::error::Error for TapeError {}

impl Tape {
    /// Load inclusive UTC days from `{root}/parquet/<dataset>/symbol=.../date=.../part.parquet`.
    ///
    /// A requested day before 2020-12-18 or intersecting `holdout_start` is refused
    /// before any file is opened. Every loaded row is checked for causal
    /// availability, positive prices, OHLC integrity, valid trade counts,
    /// funding grid alignment, and strict timestamp monotonicity.
    pub fn load(
        root: &Path,
        symbol: &Symbol,
        start: UtcDate,
        end_inclusive: UtcDate,
        cfg: &TapeConfig,
    ) -> Result<Self, TapeError> {
        validate_day_range(start, end_inclusive, cfg.holdout_start)?;
        let n_days = count_days(start, end_inclusive);
        let mut days = Vec::with_capacity(n_days);
        let mut day = start;
        loop {
            days.push(day);
            if day == end_inclusive {
                break;
            }
            day = day.next();
        }
        let workers = std::thread::available_parallelism()
            .map(std::num::NonZeroUsize::get)
            .unwrap_or(1)
            .min(8)
            .min(days.len());
        let (mut bars, mut marks, funding, mut premium) = if days.len() <= 4 || workers <= 1 {
            load_day_chunk(root, symbol, &days, cfg)?
        } else {
            let chunk_size = days.len().div_ceil(workers);
            let chunks: Vec<&[UtcDate]> = days.chunks(chunk_size).collect();
            let results: Vec<Result<DayChunk, TapeError>> = std::thread::scope(|scope| {
                let handles: Vec<_> = chunks
                    .into_iter()
                    .map(|slice| scope.spawn(move || load_day_chunk(root, symbol, slice, cfg)))
                    .collect();
                handles
                    .into_iter()
                    .map(|h| match h.join() {
                        Ok(res) => res,
                        Err(payload) => std::panic::resume_unwind(payload),
                    })
                    .collect()
            });
            let mut total_bars = 0usize;
            let mut total_marks = 0usize;
            let mut total_funding = 0usize;
            let mut total_premium = 0usize;
            let mut ok_chunks = Vec::with_capacity(results.len());
            for res in results {
                let chunk = res?;
                total_bars += chunk.0.len();
                total_marks += chunk.1.len();
                total_funding += chunk.2.len();
                total_premium += chunk.3.len();
                ok_chunks.push(chunk);
            }
            let mut bars: Vec<Bar> = Vec::with_capacity(total_bars);
            let mut marks: Vec<Bar> = Vec::with_capacity(total_marks);
            let mut funding: Vec<FundingStamp> = Vec::with_capacity(total_funding);
            let mut premium: Vec<PremiumMinute> = Vec::with_capacity(total_premium);
            for (c_bars, c_marks, c_funding, c_premium) in ok_chunks {
                if let (Some(prev), Some(first)) = (bars.last(), c_bars.first()) {
                    if first.open_time <= prev.open_time {
                        return Err(TapeError::NonMonotonic {
                            dataset: UM_KLINE.to_owned(),
                            prev: prev.open_time,
                            got: first.open_time,
                        });
                    }
                }
                if let (Some(prev), Some(first)) = (marks.last(), c_marks.first()) {
                    if first.open_time <= prev.open_time {
                        return Err(TapeError::NonMonotonic {
                            dataset: MARK_KLINE.to_owned(),
                            prev: prev.open_time,
                            got: first.open_time,
                        });
                    }
                }
                if let (Some(prev), Some(first)) = (funding.last(), c_funding.first()) {
                    if first.funding_time <= prev.funding_time {
                        return Err(TapeError::NonMonotonic {
                            dataset: FUNDING.to_owned(),
                            prev: prev.funding_time,
                            got: first.funding_time,
                        });
                    }
                }
                bars.extend(c_bars);
                marks.extend(c_marks);
                funding.extend(c_funding);
                premium.extend(c_premium);
            }
            (bars, marks, funding, premium)
        };
        if !premium.is_empty() {
            premium.sort_by_key(|row| (row.available, row.open_time));
            let mut seen_open = HashSet::with_capacity(premium.len());
            for row in &premium {
                if !seen_open.insert(row.open_time) {
                    return Err(TapeError::NonMonotonic {
                        dataset: PREMIUM.to_owned(),
                        prev: row.open_time,
                        got: row.open_time,
                    });
                }
            }
        }
        let mut overlays = Vec::with_capacity(cfg.overlays.len());
        for overlay in &cfg.overlays {
            overlays.push(apply_overlay(&mut bars, &mut marks, overlay, symbol)?);
        }
        Ok(Self {
            bars,
            marks,
            funding,
            premium,
            overlays,
        })
    }

    /// Load inclusive UTC days from `{root}/parquet/spot-kline/symbol=.../date=.../part.parquet`
    /// with the same strict causal-clock (`available >= open + 1m && available > close`),
    /// full OHLC bracket, positive-price, non-negative count, and monotonicity checks as `um-kline`.
    pub fn load_spot_klines(
        root: &Path,
        symbol: &Symbol,
        start: UtcDate,
        end_inclusive: UtcDate,
        holdout_start: UtcMicros,
    ) -> Result<Vec<Bar>, TapeError> {
        validate_day_range(start, end_inclusive, holdout_start)?;
        let n_days = count_days(start, end_inclusive);
        let mut days = Vec::with_capacity(n_days);
        let mut day = start;
        loop {
            days.push(day);
            if day == end_inclusive {
                break;
            }
            day = day.next();
        }
        let workers = std::thread::available_parallelism()
            .map(std::num::NonZeroUsize::get)
            .unwrap_or(1)
            .min(8)
            .min(days.len());
        if days.len() <= 4 || workers <= 1 {
            return load_spot_chunk(root, symbol, &days, holdout_start);
        }
        let chunk_size = days.len().div_ceil(workers);
        let chunks: Vec<&[UtcDate]> = days.chunks(chunk_size).collect();
        let results: Vec<Result<Vec<Bar>, TapeError>> = std::thread::scope(|scope| {
            let handles: Vec<_> = chunks
                .into_iter()
                .map(|slice| {
                    scope.spawn(move || load_spot_chunk(root, symbol, slice, holdout_start))
                })
                .collect();
            handles
                .into_iter()
                .map(|h| match h.join() {
                    Ok(res) => res,
                    Err(payload) => std::panic::resume_unwind(payload),
                })
                .collect()
        });
        let mut total = 0usize;
        let mut ok_chunks = Vec::with_capacity(results.len());
        for res in results {
            let chunk = res?;
            total += chunk.len();
            ok_chunks.push(chunk);
        }
        let mut bars: Vec<Bar> = Vec::with_capacity(total);
        for c_bars in ok_chunks {
            if let (Some(prev), Some(first)) = (bars.last(), c_bars.first()) {
                if first.open_time <= prev.open_time {
                    return Err(TapeError::NonMonotonic {
                        dataset: SPOT_KLINE.to_owned(),
                        prev: prev.open_time,
                        got: first.open_time,
                    });
                }
            }
            bars.extend(c_bars);
        }
        Ok(bars)
    }
}

fn load_spot_chunk(
    root: &Path,
    symbol: &Symbol,
    days: &[UtcDate],
    holdout_start: UtcMicros,
) -> Result<Vec<Bar>, TapeError> {
    let mut bars = Vec::with_capacity(days.len().saturating_mul(1_440));
    let mut last_open: Option<UtcMicros> = None;
    for &day in days {
        read_klines_into(
            &part_path(root, SPOT_KLINE, symbol, day),
            symbol,
            SPOT_KLINE,
            holdout_start,
            &mut last_open,
            &mut bars,
        )?;
    }
    Ok(bars)
}

type DayChunk = (Vec<Bar>, Vec<Bar>, Vec<FundingStamp>, Vec<PremiumMinute>);

fn load_day_chunk(
    root: &Path,
    symbol: &Symbol,
    days: &[UtcDate],
    cfg: &TapeConfig,
) -> Result<DayChunk, TapeError> {
    let n_days = days.len();
    let mut bars = Vec::with_capacity(n_days.saturating_mul(1_440));
    let mut marks = Vec::with_capacity(n_days.saturating_mul(1_440));
    let mut funding = Vec::with_capacity(n_days.saturating_mul(3));
    let mut premium = if cfg.include_premium {
        Vec::with_capacity(n_days.saturating_mul(1_440))
    } else {
        Vec::new()
    };
    let mut last_bar_open: Option<UtcMicros> = None;
    let mut last_mark_open: Option<UtcMicros> = None;
    let mut last_funding_time: Option<UtcMicros> = None;
    for &day in days {
        read_klines_into(
            &part_path(root, UM_KLINE, symbol, day),
            symbol,
            UM_KLINE,
            cfg.holdout_start,
            &mut last_bar_open,
            &mut bars,
        )?;
        read_klines_into(
            &part_path(root, MARK_KLINE, symbol, day),
            symbol,
            MARK_KLINE,
            cfg.holdout_start,
            &mut last_mark_open,
            &mut marks,
        )?;
        read_funding_into(
            &part_path(&cfg.funding_root, FUNDING, symbol, day),
            symbol,
            cfg.holdout_start,
            &mut last_funding_time,
            &mut funding,
        )?;
        if cfg.include_premium {
            read_premium_into(
                &part_path(root, PREMIUM, symbol, day),
                symbol,
                cfg.holdout_start,
                &mut premium,
            )?;
        }
    }
    Ok((bars, marks, funding, premium))
}

/// First in-sample instant. Rows and requested days before this are refused.
pub(crate) fn sample_start() -> UtcMicros {
    UtcDate::parse("2020-12-18")
        .expect("2020-12-18 is a valid date")
        .start_us()
}

fn count_days(start: UtcDate, end_inclusive: UtcDate) -> usize {
    let span = end_inclusive
        .start_us()
        .micros()
        .saturating_sub(start.start_us().micros());
    usize::try_from((span / 86_400_000_000).saturating_add(1)).unwrap_or(1)
}

fn validate_day_range(
    start: UtcDate,
    end_inclusive: UtcDate,
    holdout_start: UtcMicros,
) -> Result<(), TapeError> {
    if end_inclusive < start {
        return Err(TapeError::Range);
    }
    if start.start_us() < sample_start() {
        return Err(TapeError::BeforeSampleRequested);
    }
    if end_inclusive.start_us() >= holdout_start || end_inclusive.next().start_us() > holdout_start
    {
        return Err(TapeError::HoldoutRequested);
    }
    Ok(())
}

fn in_sample(ts: i64, holdout: UtcMicros) -> Result<(), TapeError> {
    if ts < sample_start().micros() {
        return Err(TapeError::BeforeSample {
            at: UtcMicros::from_micros(ts),
        });
    }
    if ts >= holdout.micros() {
        return Err(TapeError::HoldoutRow {
            at: UtcMicros::from_micros(ts),
        });
    }
    Ok(())
}

/// `max(stored available, funding_time + 60s)`. The result must be `>= event_ts`.
pub fn funding_available(
    stored_available: i64,
    funding_time: i64,
    event_ts: i64,
) -> Result<i64, TapeError> {
    let lagged = funding_time
        .checked_add(FUNDING_LAG_US)
        .ok_or(TapeError::FundingBeforeEvent {
            funding_time: UtcMicros::from_micros(funding_time),
        })?;
    let available = stored_available.max(lagged);
    if available < event_ts {
        return Err(TapeError::FundingBeforeEvent {
            funding_time: UtcMicros::from_micros(funding_time),
        });
    }
    Ok(available)
}

fn part_path(root: &Path, dataset: &str, symbol: &Symbol, day: UtcDate) -> PathBuf {
    root.join("parquet")
        .join(dataset)
        .join(format!("symbol={}", symbol.as_str()))
        .join(format!("date={day}"))
        .join("part.parquet")
}

fn validate_kline_clocks(
    open_time_us: i64,
    close_time_us: i64,
    available_us: i64,
) -> Result<(), TapeError> {
    let open_time = UtcMicros::from_micros(open_time_us);
    let end = open_time_us
        .checked_add(ONE_MINUTE_US)
        .ok_or(TapeError::BadCloseTime {
            open_time,
            close_time: UtcMicros::from_micros(close_time_us),
        })?;
    let close_ms = end - MICROS_PER_MILLIS;
    let close_us = end - 1;
    if close_time_us != close_ms && close_time_us != close_us {
        return Err(TapeError::BadCloseTime {
            open_time,
            close_time: UtcMicros::from_micros(close_time_us),
        });
    }
    if available_us < end || available_us <= close_time_us {
        return Err(TapeError::LookaheadAvailable {
            open_time,
            available: UtcMicros::from_micros(available_us),
        });
    }
    Ok(())
}

fn validate_ohlc(
    open_time: UtcMicros,
    open: Price,
    high: Price,
    low: Price,
    close: Price,
) -> Result<(), TapeError> {
    let (o, h, l, c) = (open.ticks(), high.ticks(), low.ticks(), close.ticks());
    if h < l || l > o.min(c) || h < o.max(c) {
        return Err(TapeError::BadOhlc { open_time });
    }
    Ok(())
}

fn validate_funding_slot(funding_time_us: i64, interval_hours: i64) -> Result<(), TapeError> {
    if !(1..=24).contains(&interval_hours) || 24 % interval_hours != 0 {
        return Err(TapeError::FundingInterval {
            got: interval_hours,
        });
    }
    let funding_time = UtcMicros::from_micros(funding_time_us);
    let on_grid = if interval_hours == 1 {
        let rem = funding_time_us.rem_euclid(ONE_HOUR_US);
        rem == 0 || rem == SPECIAL_DIVIDEND_OFFSET_US
    } else {
        let step = interval_hours
            .checked_mul(ONE_HOUR_US)
            .ok_or(TapeError::FundingInterval {
                got: interval_hours,
            })?;
        funding_time_us.rem_euclid(step) == 0
    };
    if !on_grid {
        return Err(TapeError::OffGrid { funding_time });
    }
    Ok(())
}

fn read_klines_into(
    path: &Path,
    symbol: &Symbol,
    dataset: &str,
    holdout: UtcMicros,
    last_open: &mut Option<UtcMicros>,
    out: &mut Vec<Bar>,
) -> Result<(), TapeError> {
    let reader = open_projected_reader(path, &KLINE_REQUIRED_COLS, &[])?;
    let expected_symbol = symbol.as_str();
    for batch_res in reader {
        let batch = batch_res.map_err(|err| TapeError::Arrow(err.to_string()))?;
        let symbols = batch_col::<StringArray>(&batch, "symbol")?;
        let interval = batch_col::<Int64Array>(&batch, "interval_us")?;
        let open_time = batch_col::<Int64Array>(&batch, "open_time_us")?;
        let close_time = batch_col::<Int64Array>(&batch, "close_time_us")?;
        let available = batch_col::<Int64Array>(&batch, "available_ts_us")?;
        let open = batch_col::<Int64Array>(&batch, "open_ticks")?;
        let high = batch_col::<Int64Array>(&batch, "high_ticks")?;
        let low = batch_col::<Int64Array>(&batch, "low_ticks")?;
        let close = batch_col::<Int64Array>(&batch, "close_ticks")?;
        let volume = batch_col::<Int64Array>(&batch, "volume_ticks")?;
        let count = batch_col::<Int64Array>(&batch, "count")?;
        let schema = batch_col::<UInt32Array>(&batch, "schema_version")?;
        let rows = batch.num_rows();
        out.reserve(rows);
        for index in 0..rows {
            let row_sym = symbols.value(index);
            if row_sym != expected_symbol {
                return Err(TapeError::SymbolMismatch {
                    got: row_sym.to_owned(),
                });
            }
            let iv = interval.value(index);
            if iv != ONE_MINUTE_US {
                return Err(TapeError::Interval { got: iv });
            }
            let sv = schema.value(index);
            if sv != 1 && sv != 2 {
                return Err(TapeError::UnknownSchema {
                    dataset: dataset.to_owned(),
                    got: sv,
                });
            }
            let open_us = open_time.value(index);
            let close_us = close_time.value(index);
            let avail_us = available.value(index);
            in_sample(open_us, holdout)?;
            validate_kline_clocks(open_us, close_us, avail_us)?;
            let open_ts = UtcMicros::from_micros(open_us);
            if let Some(prev) = *last_open {
                if open_ts <= prev {
                    return Err(TapeError::NonMonotonic {
                        dataset: dataset.to_owned(),
                        prev,
                        got: open_ts,
                    });
                }
            }
            *last_open = Some(open_ts);
            let o = positive_price_at(open.value(index), "open_ticks")?;
            let h = positive_price_at(high.value(index), "high_ticks")?;
            let l = positive_price_at(low.value(index), "low_ticks")?;
            let c = positive_price_at(close.value(index), "close_ticks")?;
            validate_ohlc(open_ts, o, h, l, c)?;
            let vol = Qty::from_ticks(volume.value(index)).map_err(|_| TapeError::BadQty {
                column: "volume_ticks".to_owned(),
            })?;
            let cnt = count.value(index);
            if cnt < 0 {
                return Err(TapeError::BadCount {
                    open_time: open_ts,
                    count: cnt,
                });
            }
            out.push(Bar {
                open_time: open_ts,
                close_time: UtcMicros::from_micros(close_us),
                available: UtcMicros::from_micros(avail_us),
                open: o,
                high: h,
                low: l,
                close: c,
                volume: vol,
                count: cnt,
            });
        }
    }
    Ok(())
}

fn read_premium_into(
    path: &Path,
    symbol: &Symbol,
    holdout: UtcMicros,
    out: &mut Vec<PremiumMinute>,
) -> Result<(), TapeError> {
    let reader = open_projected_reader(path, &PREMIUM_REQUIRED_COLS, &[])?;
    let expected_symbol = symbol.as_str();
    for batch_res in reader {
        let batch = batch_res.map_err(|err| TapeError::Arrow(err.to_string()))?;
        let symbols = batch_col::<StringArray>(&batch, "symbol")?;
        let interval = batch_col::<Int64Array>(&batch, "interval_us")?;
        let open_time = batch_col::<Int64Array>(&batch, "open_time_us")?;
        let available = batch_col::<Int64Array>(&batch, "available_ts_us")?;
        let close = batch_col::<Int64Array>(&batch, "close_ticks")?;
        let count = batch_col::<Int64Array>(&batch, "count")?;
        let schema = batch_col::<UInt32Array>(&batch, "schema_version")?;
        let rows = batch.num_rows();
        out.reserve(rows);
        for index in 0..rows {
            let row_sym = symbols.value(index);
            if row_sym != expected_symbol {
                return Err(TapeError::SymbolMismatch {
                    got: row_sym.to_owned(),
                });
            }
            let iv = interval.value(index);
            if iv != ONE_MINUTE_US {
                return Err(TapeError::Interval { got: iv });
            }
            let sv = schema.value(index);
            if sv != 1 && sv != 2 {
                return Err(TapeError::UnknownSchema {
                    dataset: PREMIUM.to_owned(),
                    got: sv,
                });
            }
            let open_us = open_time.value(index);
            let avail_us = available.value(index);
            in_sample(open_us, holdout)?;
            let open_ts = UtcMicros::from_micros(open_us);
            let end = open_us
                .checked_add(ONE_MINUTE_US)
                .ok_or(TapeError::LookaheadAvailable {
                    open_time: open_ts,
                    available: UtcMicros::from_micros(avail_us),
                })?;
            if avail_us < end {
                return Err(TapeError::LookaheadAvailable {
                    open_time: open_ts,
                    available: UtcMicros::from_micros(avail_us),
                });
            }
            let cnt = count.value(index);
            if cnt < 0 {
                return Err(TapeError::BadCount {
                    open_time: open_ts,
                    count: cnt,
                });
            }
            out.push(PremiumMinute {
                open_time: open_ts,
                close_ticks: close.value(index),
                count: cnt,
                available: UtcMicros::from_micros(avail_us),
            });
        }
    }
    Ok(())
}

fn read_funding_into(
    path: &Path,
    symbol: &Symbol,
    holdout: UtcMicros,
    last_funding_time: &mut Option<UtcMicros>,
    out: &mut Vec<FundingStamp>,
) -> Result<(), TapeError> {
    let reader = open_projected_reader(path, &FUNDING_REQUIRED_COLS, &["event_ts_us"])?;
    let expected_symbol = symbol.as_str();
    for batch_res in reader {
        let batch = batch_res.map_err(|err| TapeError::Arrow(err.to_string()))?;
        let symbols = batch_col::<StringArray>(&batch, "symbol")?;
        let funding_time = batch_col::<Int64Array>(&batch, "funding_time_us")?;
        let interval = batch_col::<Int64Array>(&batch, "interval_hours")?;
        let rate = batch_col::<Int64Array>(&batch, "rate_ticks")?;
        let available = batch_col::<Int64Array>(&batch, "available_ts_us")?;
        let schema = batch_col::<UInt32Array>(&batch, "schema_version")?;
        let event = match batch.column_by_name("event_ts_us") {
            Some(_) => Some(batch_col::<Int64Array>(&batch, "event_ts_us")?),
            None => None,
        };
        let rows = batch.num_rows();
        out.reserve(rows);
        for index in 0..rows {
            let row_sym = symbols.value(index);
            if row_sym != expected_symbol {
                return Err(TapeError::SymbolMismatch {
                    got: row_sym.to_owned(),
                });
            }
            let sv = schema.value(index);
            if sv != FUNDING_SCHEMA_VERSION {
                return Err(TapeError::UnknownSchema {
                    dataset: FUNDING.to_owned(),
                    got: sv,
                });
            }
            let ft_us = funding_time.value(index);
            let ih = interval.value(index);
            in_sample(ft_us, holdout)?;
            validate_funding_slot(ft_us, ih)?;
            let ft = UtcMicros::from_micros(ft_us);
            if let Some(prev) = *last_funding_time {
                if ft <= prev {
                    return Err(TapeError::NonMonotonic {
                        dataset: FUNDING.to_owned(),
                        prev,
                        got: ft,
                    });
                }
            }
            *last_funding_time = Some(ft);
            let ev_us = event.map_or(ft_us, |arr| arr.value(index));
            let visible = funding_available(available.value(index), ft_us, ev_us)?;
            out.push(FundingStamp {
                funding_time: ft,
                available: UtcMicros::from_micros(visible),
                rate: Ratio::from_ticks(rate.value(index)),
                interval_hours: ih,
            });
        }
    }
    Ok(())
}

fn apply_overlay(
    bars: &mut [Bar],
    marks: &mut [Bar],
    overlay: &Overlay,
    symbol: &Symbol,
) -> Result<AppliedOverlay, TapeError> {
    let path = overlay.path.display().to_string();
    let bytes = std::fs::read(&overlay.path).map_err(|err| TapeError::Io {
        path: path.clone(),
        message: err.to_string(),
    })?;
    let got = sha256_bytes(&bytes);
    if got != overlay.sha256 {
        return Err(TapeError::OverlaySha { path });
    }
    let rows = overlay_rows(bytes, symbol, overlay.dataset.as_str())?;
    let target: &mut [Bar] = match overlay.dataset.as_str() {
        UM_KLINE => bars,
        MARK_KLINE => marks,
        _ => {
            return Err(TapeError::OverlayShape {
                open_time: UtcMicros::from_micros(0),
            })
        }
    };
    let mut pending: HashMap<UtcMicros, Bar> = HashMap::with_capacity(rows.len());
    for row in rows {
        if pending.insert(row.open_time, row).is_some() {
            return Err(TapeError::OverlayShape {
                open_time: row.open_time,
            });
        }
    }
    for bar in target.iter_mut() {
        if let Some(row) = pending.remove(&bar.open_time) {
            if row.close_time != bar.close_time || row.available != bar.available {
                return Err(TapeError::OverlayShape {
                    open_time: row.open_time,
                });
            }
            *bar = row;
        }
    }
    if let Some((&extra_open, _)) = pending.iter().min_by_key(|(k, _)| *k) {
        return Err(TapeError::OverlayShape {
            open_time: extra_open,
        });
    }
    Ok(AppliedOverlay {
        dataset: overlay.dataset.clone(),
        path,
        sha256: hex_encode(&got),
    })
}

fn overlay_rows(bytes: Vec<u8>, symbol: &Symbol, dataset: &str) -> Result<Vec<Bar>, TapeError> {
    // The sha pin is the authenticity check. DuckDB resolution files have no
    // `parangsae.scale` key, so this path does not call `require_scale`.
    let reader = build_projected_reader(
        into_parquet_bytes(bytes),
        false,
        &OVERLAY_REQUIRED_COLS,
        &["count"],
    )?;
    let expected_symbol = symbol.as_str();
    let mut bars = Vec::new();
    for batch_res in reader {
        let batch = batch_res.map_err(|err| TapeError::Arrow(err.to_string()))?;
        let resolution = batch_col::<StringArray>(&batch, "resolution")?;
        let symbols = batch_col::<StringArray>(&batch, "symbol")?;
        let interval = batch_col::<Int64Array>(&batch, "interval_us")?;
        let open_time = batch_col::<Int64Array>(&batch, "open_time_us")?;
        let close_time = batch_col::<Int64Array>(&batch, "close_time_us")?;
        let available = batch_col::<Int64Array>(&batch, "available_ts_us")?;
        let open = batch_col::<Int64Array>(&batch, "open_ticks")?;
        let high = batch_col::<Int64Array>(&batch, "high_ticks")?;
        let low = batch_col::<Int64Array>(&batch, "low_ticks")?;
        let close = batch_col::<Int64Array>(&batch, "close_ticks")?;
        let volume = batch_col::<Int64Array>(&batch, "volume_ticks")?;
        let schema = batch_col::<UInt32Array>(&batch, "schema_version")?;
        let count = match batch.column_by_name("count") {
            Some(_) => Some(batch_col::<Int64Array>(&batch, "count")?),
            None => None,
        };
        let rows = batch.num_rows();
        bars.reserve(rows);
        for index in 0..rows {
            if resolution.value(index).is_empty() {
                return Err(TapeError::OverlayShape {
                    open_time: UtcMicros::from_micros(open_time.value(index)),
                });
            }
            let row_sym = symbols.value(index);
            if row_sym != expected_symbol {
                return Err(TapeError::SymbolMismatch {
                    got: row_sym.to_owned(),
                });
            }
            let iv = interval.value(index);
            if iv != ONE_MINUTE_US {
                return Err(TapeError::Interval { got: iv });
            }
            let sv = schema.value(index);
            if sv != 1 && sv != 2 {
                return Err(TapeError::UnknownSchema {
                    dataset: dataset.to_owned(),
                    got: sv,
                });
            }
            let open_us = open_time.value(index);
            let close_us = close_time.value(index);
            let avail_us = available.value(index);
            let open_ts = UtcMicros::from_micros(open_us);
            let o = positive_price_at(open.value(index), "open_ticks")?;
            let h = positive_price_at(high.value(index), "high_ticks")?;
            let l = positive_price_at(low.value(index), "low_ticks")?;
            let c = positive_price_at(close.value(index), "close_ticks")?;
            validate_ohlc(open_ts, o, h, l, c)?;
            let vol = Qty::from_ticks(volume.value(index)).map_err(|_| TapeError::BadQty {
                column: "volume_ticks".to_owned(),
            })?;
            let cnt = match count {
                Some(arr) => arr.value(index),
                None => {
                    if vol.ticks() == 0 && o == h && h == l && l == c {
                        0
                    } else {
                        1
                    }
                }
            };
            if cnt < 0 {
                return Err(TapeError::BadCount {
                    open_time: open_ts,
                    count: cnt,
                });
            }
            bars.push(Bar {
                open_time: open_ts,
                close_time: UtcMicros::from_micros(close_us),
                available: UtcMicros::from_micros(avail_us),
                open: o,
                high: h,
                low: l,
                close: c,
                volume: vol,
                count: cnt,
            });
        }
    }
    Ok(bars)
}

fn positive_price_at(ticks: i64, column: &str) -> Result<Price, TapeError> {
    if ticks <= 0 {
        return Err(TapeError::BadPrice {
            column: column.to_owned(),
        });
    }
    Price::from_ticks(ticks).map_err(|_| TapeError::BadPrice {
        column: column.to_owned(),
    })
}

pub(crate) fn into_parquet_bytes(buf: Vec<u8>) -> impl ChunkReader + 'static {
    fn tie<T>(value: T, _witness: fn(&mut ByteArray, T)) -> T {
        value
    }
    tie(buf.into(), ByteArray::set_data)
}

fn open_projected_reader(
    path: &Path,
    required_cols: &[&str],
    optional_cols: &[&str],
) -> Result<parquet::arrow::arrow_reader::ParquetRecordBatchReader, TapeError> {
    if !path.is_file() {
        return Err(TapeError::MissingFile {
            path: path.display().to_string(),
        });
    }
    let bytes = std::fs::read(path).map_err(|err| TapeError::Io {
        path: path.display().to_string(),
        message: err.to_string(),
    })?;
    if bytes.starts_with(POISON) {
        panic!("holdout file was read: {}", path.display());
    }
    build_projected_reader(
        into_parquet_bytes(bytes),
        true,
        required_cols,
        optional_cols,
    )
}

fn build_projected_reader<R: ChunkReader + 'static>(
    source: R,
    check_scale: bool,
    required_cols: &[&str],
    optional_cols: &[&str],
) -> Result<parquet::arrow::arrow_reader::ParquetRecordBatchReader, TapeError> {
    let builder = ParquetRecordBatchReaderBuilder::try_new(source)
        .map_err(|err| TapeError::Arrow(err.to_string()))?;
    if check_scale {
        require_scale(builder.schema().as_ref())?;
    }
    let schema = builder.schema().clone();
    let mut indices = Vec::with_capacity(required_cols.len() + optional_cols.len());
    for &name in required_cols {
        let idx = schema
            .index_of(name)
            .map_err(|_| TapeError::MissingColumn {
                name: name.to_owned(),
            })?;
        indices.push(idx);
    }
    for &name in optional_cols {
        if let Ok(idx) = schema.index_of(name) {
            indices.push(idx);
        }
    }
    let mask = ProjectionMask::roots(builder.parquet_schema(), indices);
    builder
        .with_projection(mask)
        .build()
        .map_err(|err| TapeError::Arrow(err.to_string()))
}

fn require_scale(schema: &Schema) -> Result<(), TapeError> {
    match schema.metadata().get("parangsae.scale").map(String::as_str) {
        Some("100000000") => Ok(()),
        Some(other) => Err(TapeError::Scale {
            got: other.to_owned(),
        }),
        None => Err(TapeError::Scale {
            got: "missing".to_owned(),
        }),
    }
}

fn batch_col<'a, A: Array + 'static>(
    batch: &'a RecordBatch,
    name: &str,
) -> Result<&'a A, TapeError> {
    let column = batch
        .column_by_name(name)
        .ok_or_else(|| TapeError::MissingColumn {
            name: name.to_owned(),
        })?;
    let array = column
        .as_any()
        .downcast_ref::<A>()
        .ok_or_else(|| TapeError::ColumnType {
            name: name.to_owned(),
        })?;
    if array.null_count() != 0 {
        return Err(TapeError::NullColumn {
            name: name.to_owned(),
        });
    }
    Ok(array)
}
