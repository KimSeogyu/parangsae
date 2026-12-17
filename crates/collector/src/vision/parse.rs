//! CSV and zip parsing. One pass, at the boundary, into domain rows.

use std::collections::BTreeSet;
use std::io::{Cursor, Read};

use parangsae_core::{
    Amount, AvailableTs, EventTs, Price, Qty, Ratio, ReceivedTs, Symbol, UtcMicros,
    MICROS_PER_MILLIS,
};
use zip::ZipArchive;

use super::rows::{
    BookFact, FundingFact, FundingSettlementKind, KlineFact, MetricsFact, TickDomain,
    EIGHT_HOURS_US, ONE_HOUR_US, SPECIAL_DIVIDEND_OFFSET_US,
};
use super::{
    SCHEMA_BOOK, SCHEMA_FUNDING, SCHEMA_KLINE_HEADER, SCHEMA_KLINE_HEADERLESS, SCHEMA_METRICS,
};
use crate::civil::parse_utc_datetime;
use crate::normalize::{SourceClock, FUNDING_CLOCK};
use crate::scale::{parse_ticks, parse_ticks_exact, TICK_PLACES};
use crate::Error;

const KLINE_HEADER: &str =
    "open_time,open,high,low,close,volume,close_time,quote_volume,count,taker_buy_volume,taker_buy_quote_volume,ignore";
const FUNDING_HEADER: &str = "calc_time,funding_interval_hours,last_funding_rate";
const METRICS_HEADER: &str = "create_time,symbol,sum_open_interest,sum_open_interest_value,count_toptrader_long_short_ratio,sum_toptrader_long_short_ratio,count_long_short_ratio,sum_taker_long_short_vol_ratio";
const BOOK_HEADER: &str = "timestamp,percentage,depth,notional";

const ONE_MINUTE_US: i64 = 60_000_000;
const FIVE_MINUTES_US: i64 = 300_000_000;
const SNAP_TOLERANCE_US: i64 = 1_000_000;
const ONE_HOUR_SNAP_TOLERANCE_US: i64 = 499_999;

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Parsed<T> {
    pub schema_version: u32,
    pub rows: Vec<T>,
}

pub fn unzip_csv(bytes: &[u8]) -> Result<String, Error> {
    let mut archive =
        ZipArchive::new(Cursor::new(bytes)).map_err(|err| Error::Zip(err.to_string()))?;
    let mut csv_index = None;
    for index in 0..archive.len() {
        let name = archive
            .by_index(index)
            .map_err(|err| Error::Zip(err.to_string()))?
            .name()
            .to_owned();
        if name.ends_with('/') {
            continue;
        }
        if csv_index.is_some() {
            return Err(Error::Zip("archive has more than one file".into()));
        }
        if !name.ends_with(".csv") {
            return Err(Error::Zip(format!("entry {name} is not a csv")));
        }
        csv_index = Some(index);
    }
    let index = csv_index.ok_or_else(|| Error::Zip("archive has no csv".into()))?;
    let mut file = archive
        .by_index(index)
        .map_err(|err| Error::Zip(err.to_string()))?;
    let mut text = String::new();
    file.read_to_string(&mut text)
        .map_err(|err| Error::Zip(err.to_string()))?;
    if text.starts_with('\u{feff}') {
        text.remove(0);
    }
    Ok(text)
}

pub fn parse_klines(
    csv: &str,
    symbol: &Symbol,
    clock: SourceClock,
    domain: TickDomain,
    received: ReceivedTs,
) -> Result<Parsed<KlineFact>, Error> {
    let lines = nonempty_lines(csv);
    if lines.is_empty() {
        return Err(Error::Csv {
            line: 1,
            detail: "kline file is empty".into(),
        });
    }
    let (schema_version, data) = if lines[0] == KLINE_HEADER {
        (SCHEMA_KLINE_HEADER, &lines[1..])
    } else {
        (SCHEMA_KLINE_HEADERLESS, lines.as_slice())
    };
    let mut rows = Vec::with_capacity(data.len());
    for (offset, line) in data.iter().enumerate() {
        let line_no = if schema_version == SCHEMA_KLINE_HEADER {
            offset + 2
        } else {
            offset + 1
        };
        rows.push(parse_kline_line(
            line,
            line_no,
            symbol,
            clock,
            domain,
            received,
            schema_version,
        )?);
    }
    Ok(Parsed {
        schema_version,
        rows,
    })
}

fn parse_kline_line(
    line: &str,
    line_no: usize,
    symbol: &Symbol,
    clock: SourceClock,
    domain: TickDomain,
    received: ReceivedTs,
    schema_version: u32,
) -> Result<KlineFact, Error> {
    let fields = split_fields(line, line_no, 12)?;
    let open_raw = parse_int(fields[0], line_no, "open_time")?;
    let close_raw = parse_int(fields[6], line_no, "close_time")?;
    let open_time = clock.read(open_raw)?;
    let close_time = clock.read(close_raw)?;
    let open_ticks = ohlc_ticks(fields[1], line_no, domain)?;
    let high_ticks = ohlc_ticks(fields[2], line_no, domain)?;
    let low_ticks = ohlc_ticks(fields[3], line_no, domain)?;
    let close_ticks = ohlc_ticks(fields[4], line_no, domain)?;
    let volume = Qty::from_ticks(parse_ticks(fields[5])?)?;
    let quote_volume = Amount::from_ticks(parse_ticks(fields[7])?)?;
    let count = parse_int(fields[8], line_no, "count")?;
    if count < 0 {
        return Err(Error::check("negative", format!("line {line_no} count")));
    }
    let taker_buy_volume = Qty::from_ticks(parse_ticks(fields[9])?)?;
    let taker_buy_quote_volume = Amount::from_ticks(parse_ticks(fields[10])?)?;
    let available = close_time
        .checked_add_micros(MICROS_PER_MILLIS)
        .ok_or_else(|| {
            Error::check(
                "close_time",
                format!("line {line_no} available_ts overflow"),
            )
        })?;
    Ok(KlineFact {
        symbol: symbol.clone(),
        interval_us: ONE_MINUTE_US,
        open_time,
        close_time,
        open_ticks,
        high_ticks,
        low_ticks,
        close_ticks,
        volume,
        quote_volume,
        count,
        taker_buy_volume,
        taker_buy_quote_volume,
        event_ts: EventTs::from_micros(open_time),
        available_ts: AvailableTs::from_micros(available),
        received_ts: received,
        schema_version,
        tick_domain: domain,
    })
}

fn ohlc_ticks(text: &str, line_no: usize, domain: TickDomain) -> Result<i64, Error> {
    let ticks = parse_ticks(text)?;
    match domain {
        TickDomain::Price => {
            Price::from_ticks(ticks)
                .map_err(|err| Error::check("negative", format!("line {line_no} price: {err}")))?;
        }
        TickDomain::Ratio => {
            let _ = Ratio::from_ticks(ticks);
        }
    }
    Ok(ticks)
}

pub fn parse_funding(
    csv: &str,
    symbol: &Symbol,
    received: ReceivedTs,
) -> Result<Parsed<FundingFact>, Error> {
    let data = headed_lines(csv, FUNDING_HEADER)?;
    let mut rows = Vec::with_capacity(data.len());
    let mut seen_keys = BTreeSet::new();
    let mut last_funding_time: Option<i64> = None;
    for (offset, line) in data.iter().enumerate() {
        let line_no = offset + 2;
        let fields = split_fields(line, line_no, 3)?;
        let raw_calc = FUNDING_CLOCK.read(parse_int(fields[0], line_no, "calc_time")?)?;
        let interval_hours = parse_int(fields[1], line_no, "funding_interval_hours")?;
        let (kind, funding_time) =
            classify_funding_settlement(raw_calc, interval_hours).map_err(|(check, detail)| {
                let prefix = match check {
                    "funding_snap" => format!("line {line_no} calc_time {} ", raw_calc.micros()),
                    _ => format!("line {line_no} "),
                };
                Error::check(check, format!("{prefix}{detail}"))
            })?;
        let rate = Ratio::from_ticks(parse_ticks_exact(fields[2], TICK_PLACES)?);
        let key = funding_time.micros();
        if let Some(prev) = last_funding_time {
            if key < prev && !seen_keys.contains(&key) {
                return Err(Error::check(
                    "funding_order",
                    format!("line {line_no} funding_time {key} precedes previous {prev}"),
                ));
            }
        }
        seen_keys.insert(key);
        last_funding_time = Some(last_funding_time.map_or(key, |prev| prev.max(key)));
        rows.push(FundingFact {
            symbol: symbol.clone(),
            raw_calc_time: raw_calc,
            funding_time,
            interval_hours: i64::from(kind.interval_hours()),
            rate,
            event_ts: EventTs::from_micros(raw_calc),
            available_ts: AvailableTs::from_micros(funding_time),
            received_ts: received,
            schema_version: SCHEMA_FUNDING,
        });
    }
    Ok(Parsed {
        schema_version: SCHEMA_FUNDING,
        rows,
    })
}

pub fn classify_funding_settlement(
    raw: UtcMicros,
    interval_hours: i64,
) -> Result<(FundingSettlementKind, UtcMicros), (&'static str, String)> {
    if raw.micros() < 0 {
        return Err(("funding_snap", "is before the unix epoch".into()));
    }
    match interval_hours {
        8 => {
            let slot = snap_funding_time(raw).map_err(|detail| ("funding_snap", detail))?;
            Ok((FundingSettlementKind::Regular { interval_hours: 8 }, slot))
        }
        1 => {
            let base = raw.micros() / ONE_HOUR_US * ONE_HOUR_US;
            let special_slot = base
                .checked_add(SPECIAL_DIVIDEND_OFFSET_US)
                .ok_or_else(|| ("funding_snap", "special dividend slot overflows i64".into()))?;
            if raw.micros() >= special_slot
                && raw.micros() - special_slot <= ONE_HOUR_SNAP_TOLERANCE_US
            {
                return Ok((
                    FundingSettlementKind::SpecialDividend,
                    UtcMicros::from_micros(special_slot),
                ));
            }
            let next_hour = base
                .checked_add(ONE_HOUR_US)
                .ok_or_else(|| ("funding_snap", "1h slot overflows i64".into()))?;
            let mut best: Option<(i64, i64)> = None;
            for slot in [base, next_hour] {
                let distance = (raw.micros() - slot).abs();
                if best.is_none_or(|(best_distance, _)| distance < best_distance) {
                    best = Some((distance, slot));
                }
            }
            let (distance, slot) =
                best.ok_or_else(|| ("funding_snap", "has no 1h settlement slot".to_owned()))?;
            if distance <= ONE_HOUR_SNAP_TOLERANCE_US {
                Ok((
                    FundingSettlementKind::Regular { interval_hours: 1 },
                    UtcMicros::from_micros(slot),
                ))
            } else {
                Err((
                    "funding_snap",
                    format!(
                        "is {distance}us from the nearest 1h slot {slot} and outside the +1s special dividend window"
                    ),
                ))
            }
        }
        other => Err((
            "funding_interval",
            format!("funding_interval_hours is {other}, supported 1 or 8"),
        )),
    }
}

pub fn snap_funding_time(raw: UtcMicros) -> Result<UtcMicros, String> {
    if raw.micros() < 0 {
        return Err("is before the unix epoch".into());
    }
    let base = raw.micros() / EIGHT_HOURS_US * EIGHT_HOURS_US;
    let mut best: Option<(i64, i64)> = None;
    for slot in [base, base + EIGHT_HOURS_US] {
        let distance = (raw.micros() - slot).abs();
        let replace = match best {
            None => true,
            Some((best_distance, _)) => distance < best_distance,
        };
        if replace {
            best = Some((distance, slot));
        }
    }
    let (distance, slot) = best.ok_or_else(|| "has no settlement slot".to_owned())?;
    if distance > SNAP_TOLERANCE_US {
        return Err(format!(
            "is {distance}us from the nearest 8h slot {slot}, tolerance is {SNAP_TOLERANCE_US}us"
        ));
    }
    Ok(UtcMicros::from_micros(slot))
}

pub fn parse_metrics(
    csv: &str,
    symbol: &Symbol,
    received: ReceivedTs,
) -> Result<Parsed<MetricsFact>, Error> {
    let data = headed_lines(csv, METRICS_HEADER)?;
    let mut rows = Vec::with_capacity(data.len());
    for (offset, line) in data.iter().enumerate() {
        let line_no = offset + 2;
        let fields = split_fields(line, line_no, 8)?;
        if fields[1] != symbol.as_str() {
            return Err(Error::check(
                "symbol",
                format!("line {line_no} symbol is {}, expected {symbol}", fields[1]),
            ));
        }
        let create_time = parse_utc_datetime(fields[0])?;
        let available = create_time
            .checked_add_micros(FIVE_MINUTES_US)
            .ok_or_else(|| {
                Error::check(
                    "metrics_grid",
                    format!("line {line_no} available_ts overflow"),
                )
            })?;
        rows.push(MetricsFact {
            symbol: symbol.clone(),
            create_time,
            sum_open_interest: Qty::from_ticks(parse_ticks_exact(fields[2], TICK_PLACES)?)?,
            sum_open_interest_value: Amount::from_ticks(parse_ticks_exact(
                fields[3],
                TICK_PLACES,
            )?)?,
            count_toptrader_long_short_ratio: Ratio::from_ticks(parse_ticks(fields[4])?),
            sum_toptrader_long_short_ratio: Ratio::from_ticks(parse_ticks(fields[5])?),
            count_long_short_ratio: Ratio::from_ticks(parse_ticks(fields[6])?),
            sum_taker_long_short_vol_ratio: Ratio::from_ticks(parse_ticks(fields[7])?),
            event_ts: EventTs::from_micros(create_time),
            available_ts: AvailableTs::from_micros(available),
            received_ts: received,
            available_lag_verified: false,
            schema_version: SCHEMA_METRICS,
        });
    }
    Ok(Parsed {
        schema_version: SCHEMA_METRICS,
        rows,
    })
}

pub fn parse_book(
    csv: &str,
    symbol: &Symbol,
    received: ReceivedTs,
) -> Result<Parsed<BookFact>, Error> {
    let data = headed_lines(csv, BOOK_HEADER)?;
    let mut rows = Vec::with_capacity(data.len());
    for (offset, line) in data.iter().enumerate() {
        let line_no = offset + 2;
        let fields = split_fields(line, line_no, 4)?;
        let timestamp = parse_utc_datetime(fields[0])?;
        rows.push(BookFact {
            symbol: symbol.clone(),
            timestamp,
            percentage: Ratio::from_ticks(parse_ticks(fields[1])?),
            depth: Qty::from_ticks(parse_ticks(fields[2])?)?,
            notional: Amount::from_ticks(parse_ticks(fields[3])?)?,
            level_schema: 0,
            event_ts: EventTs::from_micros(timestamp),
            available_ts: AvailableTs::from_micros(timestamp),
            received_ts: received,
            schema_version: SCHEMA_BOOK,
        });
    }
    Ok(Parsed {
        schema_version: SCHEMA_BOOK,
        rows,
    })
}

fn headed_lines<'a>(csv: &'a str, header: &str) -> Result<Vec<&'a str>, Error> {
    let lines = nonempty_lines(csv);
    if lines.is_empty() {
        return Err(Error::Csv {
            line: 1,
            detail: "file is empty".into(),
        });
    }
    if lines[0] != header {
        return Err(Error::check(
            "schema",
            format!("header {:?} does not match the schema", lines[0]),
        ));
    }
    Ok(lines.into_iter().skip(1).collect())
}

fn nonempty_lines(csv: &str) -> Vec<&str> {
    csv.split('\n')
        .map(|line| line.trim_end_matches('\r').trim())
        .filter(|line| !line.is_empty())
        .collect()
}

fn split_fields(line: &str, line_no: usize, expected: usize) -> Result<Vec<&str>, Error> {
    let fields: Vec<&str> = line.split(',').collect();
    if fields.len() != expected {
        return Err(Error::Csv {
            line: line_no,
            detail: format!("expected {expected} columns, found {}", fields.len()),
        });
    }
    Ok(fields)
}

fn parse_int(text: &str, line_no: usize, field: &str) -> Result<i64, Error> {
    if text.is_empty() || !text.bytes().all(|byte| byte.is_ascii_digit()) {
        return Err(Error::Csv {
            line: line_no,
            detail: format!("{field} is not an integer"),
        });
    }
    text.parse::<i64>().map_err(|_| Error::Csv {
        line: line_no,
        detail: format!("{field} does not fit in i64"),
    })
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::civil::CivilDay;
    use crate::normalize::{spot_kline_clock, UM_KLINE_CLOCK};
    use crate::scale::format_ticks;
    use proptest::prelude::*;

    fn symbol() -> Symbol {
        Symbol::new("BTCUSDT").expect("symbol")
    }

    fn received() -> ReceivedTs {
        ReceivedTs::from_micros(UtcMicros::from_micros(1))
    }

    fn fixture(name: &str) -> String {
        let path = format!(
            "{}/../../fixtures/vision/{name}",
            env!("CARGO_MANIFEST_DIR")
        );
        std::fs::read_to_string(path).expect("fixture")
    }

    #[test]
    fn headerless_um_and_headed_um_parse() {
        let headerless = parse_klines(
            &fixture("um_kline_2021-06-01_headerless.csv"),
            &symbol(),
            UM_KLINE_CLOCK,
            TickDomain::Price,
            received(),
        )
        .unwrap();
        assert_eq!(headerless.schema_version, SCHEMA_KLINE_HEADERLESS);
        assert_eq!(headerless.rows.len(), 3);
        assert_eq!(headerless.rows[0].open_ticks, 3_724_436_000_000);
        let headed = parse_klines(
            &fixture("um_kline_2026-10-20_header.csv"),
            &symbol(),
            UM_KLINE_CLOCK,
            TickDomain::Price,
            received(),
        )
        .unwrap();
        assert_eq!(headed.schema_version, SCHEMA_KLINE_HEADER);
        assert_eq!(headed.rows[0].open_ticks, 8_190_330_000_000);
    }

    #[test]
    fn spot_micros_parse_and_millis_declaration_fails() {
        let csv = fixture("spot_kline_2025-01-01_us.csv");
        let day = CivilDay::new(2025, 1, 1).unwrap();
        let parsed = parse_klines(
            &csv,
            &symbol(),
            spot_kline_clock(day),
            TickDomain::Price,
            received(),
        )
        .unwrap();
        assert_eq!(parsed.rows[0].open_time.micros(), 1_735_689_600_000_000);
        let err = parse_klines(
            &csv,
            &symbol(),
            UM_KLINE_CLOCK,
            TickDomain::Price,
            received(),
        )
        .unwrap_err();
        assert_eq!(err.check_name(), Some("timestamp_unit"));
    }

    #[test]
    fn funding_snap_keeps_the_raw_calc_time() {
        let parsed =
            parse_funding(&fixture("funding_2026-09-01.csv"), &symbol(), received()).unwrap();
        assert_eq!(parsed.rows[0].raw_calc_time.micros(), 1_788_220_800_005_000);
        assert_eq!(parsed.rows[0].funding_time.micros(), 1_788_220_800_000_000);
        assert_eq!(
            parsed.rows[0].available_ts.micros().micros(),
            1_788_220_800_000_000
        );
        assert_eq!(
            parsed.rows[0].event_ts.micros().micros(),
            1_788_220_800_005_000
        );
        let err =
            parse_funding(&fixture("funding_off_slot.csv"), &symbol(), received()).unwrap_err();
        assert_eq!(err.check_name(), Some("funding_snap"));
    }

    #[test]
    fn slice_zip_round_trips_through_unzip() {
        let bytes = include_bytes!("../../../../fixtures/vision/um_kline_slice.zip");
        let csv = unzip_csv(bytes).unwrap();
        let parsed = parse_klines(
            &csv,
            &symbol(),
            UM_KLINE_CLOCK,
            TickDomain::Price,
            received(),
        )
        .unwrap();
        assert_eq!(parsed.rows.len(), 3);
    }

    proptest! {
        #[test]
        fn kline_parser_round_trip(minute in 0i64..500, price in 1i64..50_000_000_000i64, volume in 0i64..1_000_000_000i64) {
            let open_ms = 1_622_505_600_000 + minute * 60_000;
            let close_ms = open_ms + 59_999;
            let line = format!(
                "{open_ms},{},{},{},{},{},{close_ms},{},1,{},{},0",
                format_ticks(price),
                format_ticks(price),
                format_ticks(price),
                format_ticks(price),
                format_ticks(volume),
                format_ticks(volume),
                format_ticks(volume),
                format_ticks(volume),
            );
            let parsed = parse_klines(&line, &symbol(), UM_KLINE_CLOCK, TickDomain::Price, received()).unwrap();
            prop_assert_eq!(parsed.rows.len(), 1);
            prop_assert_eq!(parsed.rows[0].open_ticks, price);
            prop_assert_eq!(parsed.rows[0].volume.ticks(), volume);
            prop_assert_eq!(parsed.rows[0].open_time.micros(), open_ms * 1_000);
            prop_assert_eq!(parsed.rows[0].close_time.micros(), close_ms * 1_000);
        }
    }

    #[test]
    fn kline_scientific_notation_stays_rejected() -> Result<(), Error> {
        let csv = "1577836800000,1e-3,1,1,1,0,1577836859999,0,0,0,0,0\n";
        let err = parse_klines(
            csv,
            &symbol(),
            UM_KLINE_CLOCK,
            TickDomain::Price,
            received(),
        )
        .err()
        .ok_or_else(|| Error::Usage("kline exponent was accepted".into()))?;
        match err {
            Error::Scale(crate::error::ScaleError::Charset) => Ok(()),
            other => Err(other),
        }
    }

    #[test]
    fn metrics_open_interest_exact_exponent_is_zero() -> Result<(), Error> {
        let parsed = parse_metrics(
            &fixture("metrics_open_interest_exponent.csv"),
            &symbol(),
            received(),
        )?;
        let row = parsed
            .rows
            .first()
            .ok_or_else(|| Error::Usage("metrics fixture has no row".into()))?;
        if row.sum_open_interest.ticks() != 0 || row.sum_open_interest_value.ticks() != 0 {
            return Err(Error::check(
                "scale",
                format!(
                    "open interest ticks {} value {}",
                    row.sum_open_interest.ticks(),
                    row.sum_open_interest_value.ticks()
                ),
            ));
        }
        Ok(())
    }

    #[test]
    fn metrics_ratio_exponent_stays_on_the_plain_parser() -> Result<(), Error> {
        let csv = "create_time,symbol,sum_open_interest,sum_open_interest_value,count_toptrader_long_short_ratio,sum_toptrader_long_short_ratio,count_long_short_ratio,sum_taker_long_short_vol_ratio\n2020-09-01 00:00:00,BTCUSDT,1,1,0E-8,1,1,1\n";
        let err = parse_metrics(csv, &symbol(), received())
            .err()
            .ok_or_else(|| Error::Usage("metrics ratio exponent was accepted".into()))?;
        match err {
            Error::Scale(crate::error::ScaleError::Charset) => Ok(()),
            other => Err(other),
        }
    }

    #[test]
    fn funding_special_dividend_and_1h_transition_parse_and_classify() {
        let csv = "\
calc_time,funding_interval_hours,last_funding_rate
1788451200001,8,0.00004606
1788465600001,1,0.00002724
1788469200001,1,0.00005469
1788472800001,1,0.00001703
1788476400001,1,0.00001050
1788480000001,1,0E-8
1788480001002,1,-0.00064104
1788508800002,8,0E-8
";
        let googl = Symbol::new("GOOGLUSDT").unwrap();
        let parsed = parse_funding(csv, &googl, received()).unwrap();
        assert_eq!(parsed.rows.len(), 8);
        assert_eq!(
            parsed.rows[0].settlement_kind(),
            Ok(FundingSettlementKind::Regular { interval_hours: 8 })
        );
        for row in &parsed.rows[1..6] {
            assert_eq!(
                row.settlement_kind(),
                Ok(FundingSettlementKind::Regular { interval_hours: 1 })
            );
        }
        let dividend = &parsed.rows[6];
        assert_eq!(
            dividend.settlement_kind(),
            Ok(FundingSettlementKind::SpecialDividend)
        );
        assert_eq!(dividend.raw_calc_time.micros(), 1_788_480_001_002_000);
        assert_eq!(dividend.funding_time.micros(), 1_788_480_001_000_000);
        assert_eq!(
            dividend.available_ts.micros().micros(),
            1_788_480_001_000_000
        );
        assert_eq!(dividend.rate.ticks(), -64_104);
        assert_eq!(
            parsed.rows[7].settlement_kind(),
            Ok(FundingSettlementKind::Regular { interval_hours: 8 })
        );
    }

    #[test]
    fn funding_rejects_unsupported_interval_off_grid_1h_and_non_monotonic() {
        let sol = Symbol::new("SOLUSDT").unwrap();
        let sol_4h =
            "calc_time,funding_interval_hours,last_funding_rate\n1667260800000,4,0.00010000\n";
        assert_eq!(
            parse_funding(sol_4h, &sol, received())
                .unwrap_err()
                .check_name(),
            Some("funding_interval")
        );

        let late_600ms =
            "calc_time,funding_interval_hours,last_funding_rate\n1788480000600,1,0.00001000\n";
        assert_eq!(
            parse_funding(late_600ms, &sol, received())
                .unwrap_err()
                .check_name(),
            Some("funding_snap")
        );

        let offset_2s =
            "calc_time,funding_interval_hours,last_funding_rate\n1788480002000,1,-0.00064104\n";
        assert_eq!(
            parse_funding(offset_2s, &sol, received())
                .unwrap_err()
                .check_name(),
            Some("funding_snap")
        );

        let special_on_8h =
            "calc_time,funding_interval_hours,last_funding_rate\n1788480001002,8,-0.00064104\n";
        assert_eq!(
            parse_funding(special_on_8h, &sol, received())
                .unwrap_err()
                .check_name(),
            Some("funding_snap")
        );

        let reversed = "\
calc_time,funding_interval_hours,last_funding_rate
1788480001002,1,-0.00064104
1788480000001,1,0E-8
";
        assert_eq!(
            parse_funding(reversed, &sol, received())
                .unwrap_err()
                .check_name(),
            Some("funding_order")
        );

        let bad_rate =
            "calc_time,funding_interval_hours,last_funding_rate\n1788480001002,1,not_a_number\n";
        assert_eq!(
            parse_funding(bad_rate, &sol, received())
                .unwrap_err()
                .check_name(),
            Some("scale")
        );
    }

    proptest! {
        #[test]
        fn funding_settlement_round_trips_kind_at_boundary(
            hour in 1i64..200,
            reg_jitter_ms in -400i64..=400i64,
            div_jitter_ms in 0i64..=400i64,
            rate_ticks in -500_000i64..=500_000i64,
        ) {
            let base_ms = 1_788_220_800_000 + hour * 3_600_000;
            let reg_ms = base_ms + reg_jitter_ms;
            let div_ms = base_ms + 1_000 + div_jitter_ms;
            let csv = format!(
                "calc_time,funding_interval_hours,last_funding_rate\n{reg_ms},1,0.00001000\n{div_ms},1,{}\n",
                format_ticks(rate_ticks),
            );
            let parsed = parse_funding(&csv, &symbol(), received()).unwrap();
            prop_assert_eq!(parsed.rows.len(), 2);
            prop_assert_eq!(
                parsed.rows[0].settlement_kind(),
                Ok(FundingSettlementKind::Regular { interval_hours: 1 })
            );
            prop_assert_eq!(parsed.rows[0].funding_time.micros(), base_ms * 1_000);
            prop_assert_eq!(
                parsed.rows[1].settlement_kind(),
                Ok(FundingSettlementKind::SpecialDividend)
            );
            prop_assert_eq!(parsed.rows[1].funding_time.micros(), (base_ms + 1_000) * 1_000);
            prop_assert_eq!(parsed.rows[1].rate.ticks(), rate_ticks);
        }
    }
}
