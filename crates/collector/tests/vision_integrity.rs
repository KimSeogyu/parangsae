//! Cucumber runner for `specs/features/collector`. A failed step exits non-zero.

use std::collections::HashMap;
use std::io::{Cursor, Write};
use std::path::{Path, PathBuf};
use std::time::Duration;

use cucumber::{given, then, when, World as _};
use parangsae_collector::civil::{parse_day, CivilDay, DayRange, YearMonth};
use parangsae_collector::fetch::MapBlob;
use parangsae_collector::run::{self, RunRequest, RunSummary, VerifyFilter, VerifyReport};
use parangsae_collector::store;
use parangsae_collector::vision::{
    book_day_gaps, book_row_faults, classify, collapse_by, download_url, funding_window,
    kline_day_gaps, kline_row_faults, list_url, metrics_row_faults, missing_coverage, parse_book,
    parse_checksum, parse_funding, parse_klines, parse_metrics, require_sha256, sha256_bytes,
    Cadence, Classified, FundingFact, FundingSettlementKind, Gap, KlineFact, MetricsFact,
    TickDomain, VisionDataset, BOOK_GAP_LIMIT_US,
};
use parangsae_collector::Error;
use parangsae_core::{
    Amount, AvailableTs, EventTs, Qty, Ratio, ReceivedTs, Symbol, TimeUnit, UtcMicros,
};

#[derive(Debug, Default)]
enum Loaded {
    #[default]
    Empty,
    Klines(Vec<KlineFact>),
    Funding(Vec<FundingFact>),
    Metrics(Vec<MetricsFact>),
}

#[derive(Debug, Default, cucumber::World)]
struct VisionWorld {
    loaded: Loaded,
    book: Vec<parangsae_collector::vision::BookFact>,
    check: Option<String>,
    faults: Vec<String>,
    level_schema: u32,
    names: Vec<(String, String)>,
    data_dir: Option<tempfile::TempDir>,
    open_ticks: i64,
    unchanged: u64,
    conflicts: u64,
    gap_fails: Option<bool>,
    day: Option<CivilDay>,
    close_unit: Option<TimeUnit>,
    verify_dir: Option<tempfile::TempDir>,
    verify_report: Option<VerifyReport>,
    verify_error: Option<String>,
    ingest_error: Option<String>,
    merge_dir: Option<tempfile::TempDir>,
    merge_counts: Option<store::WriteCounts>,
    merge_original: Option<KlineFact>,
    merge_original_bytes: Vec<u8>,
    last_summary: Option<RunSummary>,
    dividend_bytes_before: Vec<u8>,
}

fn symbol() -> Symbol {
    Symbol::new("BTCUSDT").expect("symbol")
}

fn received() -> ReceivedTs {
    ReceivedTs::from_micros(UtcMicros::from_micros(1))
}

fn fixture(name: &str) -> String {
    let path = PathBuf::from(env!("CARGO_MANIFEST_DIR"))
        .join("../../fixtures/vision")
        .join(name);
    std::fs::read_to_string(&path).unwrap_or_else(|err| panic!("read {}: {err}", path.display()))
}

fn fixture_bytes(name: &str) -> Vec<u8> {
    let path = PathBuf::from(env!("CARGO_MANIFEST_DIR"))
        .join("../../fixtures/vision")
        .join(name);
    std::fs::read(&path).unwrap_or_else(|err| panic!("read {}: {err}", path.display()))
}

fn note_error(world: &mut VisionWorld, err: Error) {
    world.check = err.check_name().map(str::to_owned);
    world.faults.clear();
    world.loaded = Loaded::Empty;
}

#[given(regex = r#"^the kline fixture "([^"]+)" as USD-M milliseconds$"#)]
fn given_um(world: &mut VisionWorld, name: String) {
    world.close_unit = Some(TimeUnit::Millis);
    match parse_klines(
        &fixture(&name),
        &symbol(),
        parangsae_collector::normalize::UM_KLINE_CLOCK,
        TickDomain::Price,
        received(),
    ) {
        Ok(parsed) => world.loaded = Loaded::Klines(parsed.rows),
        Err(err) => note_error(world, err),
    }
}

#[given(regex = r#"^the kline fixture "([^"]+)" as spot on (\d{4}-\d{2}-\d{2})$"#)]
fn given_spot(world: &mut VisionWorld, name: String, day_text: String) {
    let day = parse_day(&day_text).expect("day");
    world.close_unit = Some(parangsae_collector::normalize::spot_kline_clock(day).expected());
    match parse_klines(
        &fixture(&name),
        &symbol(),
        parangsae_collector::normalize::spot_kline_clock(day),
        TickDomain::Price,
        received(),
    ) {
        Ok(parsed) => world.loaded = Loaded::Klines(parsed.rows),
        Err(err) => note_error(world, err),
    }
}

#[given(regex = r#"^the kline fixture "([^"]+)" as spot microseconds$"#)]
fn given_spot_micros(world: &mut VisionWorld, name: String) {
    world.close_unit = Some(TimeUnit::Micros);
    match parse_klines(
        &fixture(&name),
        &symbol(),
        parangsae_collector::normalize::SPOT_KLINE_CLOCK,
        TickDomain::Price,
        received(),
    ) {
        Ok(parsed) => world.loaded = Loaded::Klines(parsed.rows),
        Err(err) => note_error(world, err),
    }
}

fn check_with(world: &mut VisionWorld, unit: TimeUnit) {
    let Loaded::Klines(rows) = &world.loaded else {
        panic!(
            "expected kline rows, check {}",
            world.check.as_deref().unwrap_or("none")
        );
    };
    world.faults = kline_row_faults(rows, unit)
        .into_iter()
        .map(|fault| fault.name.to_owned())
        .collect();
}

#[when("the kline rows are checked")]
fn check_klines(world: &mut VisionWorld) {
    let unit = world.close_unit.expect("declared close tick");
    check_with(world, unit);
}

#[when("the kline rows are checked as a one-millisecond close tick")]
fn check_millis_tick(world: &mut VisionWorld) {
    check_with(world, TimeUnit::Millis);
}

#[when("the kline rows are checked as a one-microsecond close tick")]
fn check_micros_tick(world: &mut VisionWorld) {
    check_with(world, TimeUnit::Micros);
}

#[then("there is no row fault")]
fn no_fault(world: &mut VisionWorld) {
    assert!(
        world.faults.is_empty(),
        "expected no fault, got {:?}",
        world.faults
    );
}

#[then(regex = r#"^the first fault is "([^"]+)"$"#)]
fn first_fault(world: &mut VisionWorld, name: String) {
    assert_eq!(
        world.faults.first().map(String::as_str),
        Some(name.as_str())
    );
}

#[then(regex = r#"^a fault is "([^"]+)"$"#)]
fn some_fault(world: &mut VisionWorld, name: String) {
    assert!(
        world.faults.iter().any(|fault| fault == &name),
        "{:?}",
        world.faults
    );
}

#[then(regex = r#"^parsing fails the "([^"]+)" check$"#)]
fn parse_fails(world: &mut VisionWorld, name: String) {
    assert_eq!(world.check.as_deref(), Some(name.as_str()));
}

#[given(regex = r#"^the listing fixture "([^"]+)""#)]
fn given_listing(world: &mut VisionWorld, name: String) {
    world.names.clear();
    let xml = fixture(&name);
    let page = parangsae_collector::vision::list_page(&xml).expect("listing");
    for object in page.objects {
        let file_name = object
            .key
            .rsplit('/')
            .next()
            .unwrap_or(&object.key)
            .to_owned();
        let kind = match classify(VisionDataset::UmKline, "BTCUSDT", &file_name).expect("classify")
        {
            Classified::Archive(_) => "archive",
            Classified::Checksum { .. } => "checksum",
            Classified::Quarantine { .. } => "quarantine",
        };
        world.names.push((file_name, kind.to_owned()));
    }
}

#[when("the names are classified for um-kline BTCUSDT")]
fn classified(_world: &mut VisionWorld) {}

#[then(regex = r#"^"([^"]+)" is quarantined$"#)]
fn quarantined(world: &mut VisionWorld, name: String) {
    assert!(world
        .names
        .iter()
        .any(|(file, kind)| file == &name && kind == "quarantine"));
}

#[then(regex = r#"^"([^"]+)" is an archive$"#)]
fn is_archive(world: &mut VisionWorld, name: String) {
    assert!(world
        .names
        .iter()
        .any(|(file, kind)| file == &name && kind == "archive"));
}

#[given(regex = r#"^the zip fixture "([^"]+)" and checksum "([^"]+)""#)]
fn given_zip(world: &mut VisionWorld, zip_name: String, checksum_name: String) {
    let bytes = fixture_bytes(&zip_name);
    let text = fixture(&checksum_name);
    match parse_checksum(&text, &zip_name).and_then(|digest| require_sha256(&bytes, digest)) {
        Ok(()) => world.check = None,
        Err(err) => world.check = err.check_name().map(str::to_owned),
    }
    let _ = sha256_bytes(&bytes);
}

#[then("the checksum check fails")]
fn checksum_fails(world: &mut VisionWorld) {
    assert_eq!(world.check.as_deref(), Some("checksum"));
}

#[then("the checksum matches")]
fn checksum_ok(world: &mut VisionWorld) {
    assert!(world.check.is_none(), "{:?}", world.check);
}

#[given(regex = r#"^the funding fixture "([^"]+)""#)]
fn given_funding(world: &mut VisionWorld, name: String) {
    match parse_funding(&fixture(&name), &symbol(), received()) {
        Ok(parsed) => world.loaded = Loaded::Funding(parsed.rows),
        Err(err) => note_error(world, err),
    }
}

#[then(regex = r"^the first funding raw time is (\d+) microseconds$")]
fn raw_funding(world: &mut VisionWorld, micros: i64) {
    let Loaded::Funding(rows) = &world.loaded else {
        panic!("funding")
    };
    assert_eq!(rows[0].raw_calc_time.micros(), micros);
}

#[then(regex = r"^the first funding slot is (\d+) microseconds$")]
fn slot_funding(world: &mut VisionWorld, micros: i64) {
    let Loaded::Funding(rows) = &world.loaded else {
        panic!("funding")
    };
    assert_eq!(rows[0].funding_time.micros(), micros);
    assert_eq!(
        rows[0].event_ts.micros().micros(),
        rows[0].raw_calc_time.micros()
    );
    assert_eq!(
        rows[0].available_ts.micros().micros(),
        rows[0].funding_time.micros()
    );
}

#[when("the September 2026 funding slots are checked")]
fn funding_slots(world: &mut VisionWorld) {
    let Loaded::Funding(rows) = &world.loaded else {
        panic!("funding")
    };
    let gaps = funding_window(rows, YearMonth::new(2026, 9).unwrap()).expect("slots");
    world.faults = gaps
        .into_iter()
        .map(|gap| gap.start.micros().to_string())
        .collect();
}

#[then(regex = r"^the funding row at calc_time (\d+) has (-?\d+) rate ticks$")]
fn funding_rate_ticks(world: &mut VisionWorld, calc_ms: i64, ticks: i64) {
    let Loaded::Funding(rows) = &world.loaded else {
        panic!("funding parse failed: {:?}", world.check);
    };
    let calc_us = calc_ms.checked_mul(1_000).expect("calc_time fits");
    let found = rows
        .iter()
        .find(|row| row.raw_calc_time.micros() == calc_us)
        .map(|row| row.rate.ticks());
    assert_eq!(found, Some(ticks));
}

#[then("January 2020 has no funding_slot gap")]
fn january_2020_funding_has_no_gap(world: &mut VisionWorld) {
    let Loaded::Funding(rows) = &world.loaded else {
        panic!("funding parse failed: {:?}", world.check);
    };
    let gaps = funding_window(rows, YearMonth::new(2020, 1).expect("month")).expect("slots");
    assert!(gaps.is_empty(), "{gaps:?}");
}

#[then(regex = r"^a funding gap covers (\d+) plus 8 hours$")]
fn funding_gap(world: &mut VisionWorld, start: i64) {
    let expected = start + 8 * 3_600_000_000;
    assert!(world
        .faults
        .iter()
        .any(|slot| slot == &expected.to_string()));
}

#[given(regex = r#"^the metrics fixture "([^"]+)""#)]
fn given_metrics(world: &mut VisionWorld, name: String) {
    match parse_metrics(&fixture(&name), &symbol(), received()) {
        Ok(parsed) => world.loaded = Loaded::Metrics(parsed.rows),
        Err(err) => note_error(world, err),
    }
}

#[when("the metrics rows are ordered")]
fn order_metrics(world: &mut VisionWorld) {
    let rows = match std::mem::take(&mut world.loaded) {
        Loaded::Metrics(rows) => rows,
        other => panic!("metrics, got {other:?}"),
    };
    world.faults = metrics_row_faults(&rows)
        .into_iter()
        .map(|fault| fault.name.to_owned())
        .collect();
    world.loaded =
        Loaded::Metrics(collapse_by(rows, |row| row.create_time.micros()).expect("collapse"));
}

#[then("the metrics rows increase by create_time")]
fn metrics_sorted(world: &mut VisionWorld) {
    let Loaded::Metrics(rows) = &world.loaded else {
        panic!("metrics")
    };
    assert!(rows
        .windows(2)
        .all(|pair| pair[0].create_time < pair[1].create_time));
}

#[then("the metrics publication lag is unverified")]
fn lag_unverified(world: &mut VisionWorld) {
    let Loaded::Metrics(rows) = &world.loaded else {
        panic!("metrics")
    };
    assert!(rows.iter().all(|row| !row.available_lag_verified));
}

#[then("available_ts is create_time plus 5 minutes")]
fn metrics_available(world: &mut VisionWorld) {
    let Loaded::Metrics(rows) = &world.loaded else {
        panic!("metrics")
    };
    for row in rows {
        assert_eq!(
            row.available_ts.micros().micros(),
            row.create_time.micros() + 300_000_000
        );
    }
}

#[then(regex = r"^the metrics row count is (\d+)$")]
fn metrics_count(world: &mut VisionWorld, count: usize) {
    let Loaded::Metrics(rows) = &world.loaded else {
        panic!("metrics")
    };
    assert_eq!(rows.len(), count);
}

#[given(regex = r#"^the book fixture "([^"]+)""#)]
fn given_book(world: &mut VisionWorld, name: String) {
    world.faults.clear();
    match parse_book(&fixture(&name), &symbol(), received()) {
        Ok(parsed) => world.book = parsed.rows,
        Err(err) => note_error(world, err),
    }
}

#[when("the book rows are checked")]
fn check_book(world: &mut VisionWorld) {
    world.faults = book_row_faults(&mut world.book)
        .into_iter()
        .map(|fault| fault.name.to_owned())
        .collect();
    world.level_schema = world.book.first().map(|row| row.level_schema).unwrap_or(0);
}

#[then(regex = r"^the book level schema is (\d+)$")]
fn book_schema(world: &mut VisionWorld, schema: u32) {
    assert!(world.book.iter().all(|row| row.level_schema == schema));
}

#[when(regex = r"^the book gaps on (\d{4}-\d{2}-\d{2}) are checked$")]
fn book_gaps(world: &mut VisionWorld, day_text: String) {
    let day = parse_day(&day_text).expect("day");
    let _ = book_row_faults(&mut world.book);
    let gaps = book_day_gaps(&world.book, day);
    world.faults = gaps
        .into_iter()
        .map(|gap| (gap.end.micros() - gap.start.micros()).to_string())
        .collect();
}

#[then("a book gap is longer than 90 seconds")]
fn book_gap_long(world: &mut VisionWorld) {
    assert!(world
        .faults
        .iter()
        .any(|span| span.parse::<i64>().unwrap() > BOOK_GAP_LIMIT_US));
}

#[when(regex = r"^coverage for missing book day (\d{4}-\d{2}-\d{2}) is judged$")]
fn coverage(world: &mut VisionWorld, day_text: String) {
    let day = parse_day(&day_text).expect("day");
    let gap = missing_coverage(day, true);
    world.gap_fails = Some(gap.kind.fails_command());
}

#[then("the gap does not fail the command")]
fn gap_ok(world: &mut VisionWorld) {
    assert_eq!(world.gap_fails, Some(false));
}

#[then("the gap fails the command")]
fn gap_fails(world: &mut VisionWorld) {
    assert_eq!(world.gap_fails, Some(true));
}

#[given(regex = r"^a complete BTCUSDT 1m day on (\d{4}-\d{2}-\d{2})$")]
fn complete_day(world: &mut VisionWorld, day_text: String) {
    let day = parse_day(&day_text).expect("day");
    world.day = Some(day);
    let mut rows = Vec::new();
    for index in 0..1_440 {
        let open = day.start_us().micros() + index * 60_000_000;
        let close = open + 60_000_000 - 1_000;
        rows.push(bar(open, close, 1));
    }
    world.loaded = Loaded::Klines(rows);
}

#[then("that day has no kline gap")]
fn no_gap(world: &mut VisionWorld) {
    let day = world.day.expect("day");
    let Loaded::Klines(rows) = &world.loaded else {
        panic!("klines")
    };
    assert!(kline_day_gaps(rows, day).is_empty());
}

#[when("the last bar is removed")]
fn drop_last(world: &mut VisionWorld) {
    if let Loaded::Klines(rows) = &mut world.loaded {
        rows.pop();
    }
}

#[then("that day has a kline gap")]
fn has_gap(world: &mut VisionWorld) {
    let day = world.day.expect("day");
    let Loaded::Klines(rows) = &world.loaded else {
        panic!("klines")
    };
    let gaps: Vec<Gap> = kline_day_gaps(rows, day);
    assert_eq!(gaps.len(), 1);
}

#[given("a stored BTCUSDT kline in a fresh data directory")]
fn stored_kline(world: &mut VisionWorld) {
    let dir = tempfile::tempdir().expect("temp");
    let row = bar(1_788_220_800_000_000, 1_788_220_859_999_000, 42);
    world.open_ticks = row.open_ticks;
    store::upsert_klines(dir.path(), "um-kline", vec![row]).expect("insert");
    world.data_dir = Some(dir);
}

#[when("the same kline is written again")]
fn write_same(world: &mut VisionWorld) {
    let dir = world.data_dir.as_ref().expect("dir").path();
    let counts = store::upsert_klines(
        dir,
        "um-kline",
        vec![bar(
            1_788_220_800_000_000,
            1_788_220_859_999_000,
            world.open_ticks,
        )],
    )
    .expect("rewrite");
    world.unchanged = counts.unchanged;
    world.conflicts = counts.conflicts;
}

#[then("the write counts as unchanged")]
fn unchanged(world: &mut VisionWorld) {
    assert_eq!(world.unchanged, 1);
    assert_eq!(world.conflicts, 0);
}

#[when("the same normalized kline from a headed CSV is written")]
fn write_same_headed(world: &mut VisionWorld) {
    let dir = world.data_dir.as_ref().expect("dir").path();
    let mut row = bar(
        1_788_220_800_000_000,
        1_788_220_859_999_000,
        world.open_ticks,
    );
    row.schema_version = parangsae_collector::vision::SCHEMA_KLINE_HEADER;
    let counts = store::upsert_klines(dir, "um-kline", vec![row]).expect("headed rewrite");
    world.unchanged = counts.unchanged;
    world.conflicts = counts.conflicts;
}

#[then("the stored kline keeps its headerless source schema")]
fn stored_schema_is_unchanged(world: &mut VisionWorld) {
    let dir = world.data_dir.as_ref().expect("dir").path();
    let day = CivilDay::new(2026, 9, 1).unwrap();
    let rows = store::load_klines(dir, "um-kline", "BTCUSDT", day).expect("load");
    assert_eq!(
        rows[0].schema_version,
        parangsae_collector::vision::SCHEMA_KLINE_HEADERLESS
    );
}

#[when("a different open is written for that key")]
fn write_different(world: &mut VisionWorld) {
    let dir = world.data_dir.as_ref().expect("dir").path();
    let counts = store::upsert_klines(
        dir,
        "um-kline",
        vec![bar(
            1_788_220_800_000_000,
            1_788_220_859_999_000,
            world.open_ticks + 1,
        )],
    )
    .expect("conflict");
    world.conflicts = counts.conflicts;
    world.unchanged = counts.unchanged;
}

#[then("the write counts as a conflict")]
fn conflicted(world: &mut VisionWorld) {
    assert_eq!(world.conflicts, 1);
}

#[then("the stored open is unchanged")]
fn stored_open(world: &mut VisionWorld) {
    let dir = world.data_dir.as_ref().expect("dir").path();
    let day = CivilDay::new(2026, 9, 1).unwrap();
    let rows = store::load_klines(dir, "um-kline", "BTCUSDT", day).expect("load");
    assert_eq!(rows.len(), 1);
    assert_eq!(rows[0].open_ticks, world.open_ticks);
}

fn verify_prefix_for(
    symbol: &str,
    dataset: VisionDataset,
    cadence: Cadence,
) -> Result<String, String> {
    dataset
        .prefixes(symbol)
        .into_iter()
        .find(|(kind, _)| *kind == cadence)
        .map(|(_, text)| text)
        .ok_or_else(|| format!("missing prefix for {dataset}"))
}

fn verify_prefix(dataset: VisionDataset, cadence: Cadence) -> Result<String, String> {
    verify_prefix_for("BTCUSDT", dataset, cadence)
}

fn complete_june1_um_kline_csv() -> String {
    let june1 = CivilDay::new(2021, 6, 1).expect("june");
    let mut csv = fixture("um_kline_2021-06-01_headerless.csv");
    if !csv.ends_with('\n') {
        csv.push('\n');
    }
    let start_ms = june1.start_us().micros() / 1_000;
    for index in 3..1_440i64 {
        let open = start_ms + index * 60_000;
        let close = open + 59_999;
        csv.push_str(&format!("{open},10,10,10,10,0,{close},0,0,0,0,0\n"));
    }
    csv
}

fn kline_day_csv_skipping(day: CivilDay, skip_minutes: &[i64]) -> String {
    let start_ms = day.start_us().micros() / 1_000;
    let mut csv = String::new();
    for index in 0..1_440i64 {
        if skip_minutes.contains(&index) {
            continue;
        }
        let open = start_ms + index * 60_000;
        let close = open + 59_999;
        csv.push_str(&format!("{open},10,10,10,10,0,{close},0,0,0,0,0\n"));
    }
    csv
}

fn verify_zip(csv: &str) -> Result<Vec<u8>, String> {
    let mut cursor = Cursor::new(Vec::new());
    {
        let mut writer = zip::ZipWriter::new(&mut cursor);
        writer
            .start_file("rows.csv", zip::write::SimpleFileOptions::default())
            .map_err(|err| err.to_string())?;
        writer
            .write_all(csv.as_bytes())
            .map_err(|err| err.to_string())?;
        writer.finish().map_err(|err| err.to_string())?;
    }
    Ok(cursor.into_inner())
}

fn verify_ingest(
    dir: &Path,
    dataset: VisionDataset,
    from: CivilDay,
    to: CivilDay,
    prefix: &str,
    file_name: &str,
    csv: &str,
) -> Result<(), String> {
    verify_ingest_symbol(dir, "BTCUSDT", dataset, from, to, prefix, file_name, csv)
}

#[allow(clippy::too_many_arguments)]
fn verify_ingest_symbol(
    dir: &Path,
    symbol_name: &str,
    dataset: VisionDataset,
    from: CivilDay,
    to: CivilDay,
    prefix: &str,
    file_name: &str,
    csv: &str,
) -> Result<(), String> {
    let zip_bytes = verify_zip(csv)?;
    let digest = sha256_bytes(&zip_bytes);
    let hex: String = digest.iter().map(|byte| format!("{byte:02x}")).collect();
    let checksum = format!("{hex}  {file_name}\n").into_bytes();
    let key = format!("{prefix}{file_name}");
    let checksum_key = format!("{key}.CHECKSUM");
    let mut map = HashMap::new();
    for (_, listed) in dataset.prefixes(symbol_name) {
        let url = list_url(&listed, "").map_err(|err| err.to_string())?;
        map.insert(
            url,
            b"<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>".to_vec(),
        );
    }
    let mut xml = String::from("<ListBucketResult><IsTruncated>false</IsTruncated>");
    for (entry, size) in [
        (&key, zip_bytes.len() as u64),
        (&checksum_key, checksum.len() as u64),
    ] {
        xml.push_str(&format!(
            "<Contents><Key>{entry}</Key><Size>{size}</Size></Contents>"
        ));
    }
    xml.push_str("</ListBucketResult>");
    let list = list_url(prefix, "").map_err(|err| err.to_string())?;
    map.insert(list, xml.into_bytes());
    map.insert(download_url(&key), zip_bytes);
    map.insert(download_url(&checksum_key), checksum);
    let request = RunRequest {
        datasets: vec![dataset],
        symbol: Symbol::new(symbol_name).map_err(|err| err.to_string())?,
        range: DayRange::new(from, to).map_err(|err| err.to_string())?,
        data_dir: dir.to_path_buf(),
        jobs: 1,
        min_interval: Duration::from_millis(0),
        fetched_at: received(),
    };
    let summary = run::run_vision(&request, &MapBlob::new(map))
        .map_err(|err| err.to_string())?
        .into_iter()
        .next()
        .ok_or_else(|| "ingest returned no dataset".to_owned())?
        .1;
    if summary.faults != 0 || summary.conflicts != 0 || summary.rows_inserted == 0 {
        return Err(format!("ingest failed: {summary}"));
    }
    Ok(())
}

fn run_verify(world: &mut VisionWorld, filter: Result<VerifyFilter, Error>) {
    world.verify_report = None;
    world.verify_error = None;
    let filter = match filter {
        Ok(filter) => filter,
        Err(err) => {
            world.verify_error = Some(err.to_string());
            return;
        }
    };
    let Some(dir) = world.verify_dir.as_ref() else {
        panic!("verify store was not prepared");
    };
    match run::verify(dir.path(), &filter) {
        Ok(report) => world.verify_report = Some(report),
        Err(err) => world.verify_error = Some(err.to_string()),
    }
}

#[given("a temp store with the 2021-06-01 um-kline fixture and the September 2026 funding fixture")]
fn given_verify_store(world: &mut VisionWorld) {
    let dir = tempfile::tempdir().expect("temp");
    let june1 = CivilDay::new(2021, 6, 1).expect("june");
    let september = CivilDay::new(2026, 9, 1).expect("september");
    let september_end = CivilDay::new(2026, 9, 30).expect("september end");
    verify_ingest(
        dir.path(),
        VisionDataset::UmKline,
        june1,
        june1,
        &verify_prefix(VisionDataset::UmKline, Cadence::Daily).expect("prefix"),
        "BTCUSDT-1m-2021-06-01.zip",
        &complete_june1_um_kline_csv(),
    )
    .expect("um ingest");
    verify_ingest(
        dir.path(),
        VisionDataset::FundingRate,
        september,
        september_end,
        &verify_prefix(VisionDataset::FundingRate, Cadence::Monthly).expect("prefix"),
        "BTCUSDT-fundingRate-2026-09.zip",
        &fixture("funding_2026-09-01.csv"),
    )
    .expect("funding ingest");
    world.verify_dir = Some(dir);
}

#[given("the stored um-kline open on 2021-06-01 differs from the archive")]
fn corrupt_stored_um(world: &mut VisionWorld) {
    let dir = world.verify_dir.as_ref().expect("store").path();
    let june1 = CivilDay::new(2021, 6, 1).expect("june");
    let mut rows = store::load_klines(dir, "um-kline", "BTCUSDT", june1).expect("rows");
    let open_us = june1.start_us().micros();
    let row = rows
        .iter_mut()
        .find(|row| row.open_time.micros() == open_us)
        .expect("opening bar");
    row.open_ticks = row.open_ticks.checked_add(1).expect("open ticks");
    let path = store::fact_path(dir, "um-kline", "BTCUSDT", june1);
    std::fs::remove_file(path).expect("remove partition");
    store::upsert_klines(dir, "um-kline", rows).expect("rewrite");
}

#[given("a monthly June 2021 um-kline archive ingested only on 2021-06-01")]
fn given_partial_month_store(world: &mut VisionWorld) {
    let dir = tempfile::tempdir().expect("temp");
    let june1 = CivilDay::new(2021, 6, 1).expect("june");
    let june2_ms = CivilDay::new(2021, 6, 2).expect("june").start_us().micros() / 1_000;
    let csv = format!(
        "{}{june2_ms},10,10,10,10,0,{},0,0,0,0,0\n",
        complete_june1_um_kline_csv(),
        june2_ms + 59_999,
    );
    verify_ingest(
        dir.path(),
        VisionDataset::UmKline,
        june1,
        june1,
        &verify_prefix(VisionDataset::UmKline, Cadence::Monthly).expect("prefix"),
        "BTCUSDT-1m-2021-06.zip",
        &csv,
    )
    .expect("partial month ingest");
    world.verify_dir = Some(dir);
}

#[given(
    "a mark-price-kline store with a complete ETHUSDT day and a 2-minute SOLUSDT gap on 2024-08-12"
)]
fn given_mark_kline_gap_store(world: &mut VisionWorld) {
    let dir = tempfile::tempdir().expect("temp");
    let aug12 = CivilDay::new(2024, 8, 12).expect("aug12");
    verify_ingest_symbol(
        dir.path(),
        "ETHUSDT",
        VisionDataset::MarkPriceKline,
        aug12,
        aug12,
        &verify_prefix_for("ETHUSDT", VisionDataset::MarkPriceKline, Cadence::Daily)
            .expect("prefix"),
        "ETHUSDT-1m-2024-08-12.zip",
        &kline_day_csv_skipping(aug12, &[]),
    )
    .expect("eth mark kline ingest");
    verify_ingest_symbol(
        dir.path(),
        "SOLUSDT",
        VisionDataset::MarkPriceKline,
        aug12,
        aug12,
        &verify_prefix_for("SOLUSDT", VisionDataset::MarkPriceKline, Cadence::Daily)
            .expect("prefix"),
        "SOLUSDT-1m-2024-08-12.zip",
        &kline_day_csv_skipping(aug12, &[602, 603]),
    )
    .expect("sol mark kline ingest");
    world.verify_dir = Some(dir);
}

#[when("verify has no filters")]
fn when_verify_all(world: &mut VisionWorld) {
    run_verify(world, Ok(VerifyFilter::all()));
}

#[when(regex = r#"^verify is limited to symbol "([^"]+)"$"#)]
fn when_verify_symbol(world: &mut VisionWorld, symbol_name: String) {
    run_verify(world, VerifyFilter::all().with_symbols(&[symbol_name]));
}

#[when("an extra stored um-kline minute is injected on 2021-06-01")]
fn inject_extra_stored_kline(world: &mut VisionWorld) {
    let dir = world.verify_dir.as_ref().expect("store").path();
    let day = CivilDay::new(2021, 6, 1).expect("day");
    let mut row = store::load_klines(dir, "um-kline", "BTCUSDT", day)
        .expect("rows")
        .into_iter()
        .next()
        .expect("first row");
    row.open_time = UtcMicros::from_micros(row.open_time.micros() + 30_000_000);
    row.close_time = UtcMicros::from_micros(row.open_time.micros() + 59_999_000);
    row.event_ts = EventTs::from_micros(row.open_time);
    row.available_ts =
        AvailableTs::from_micros(UtcMicros::from_micros(row.close_time.micros() + 1_000));
    store::upsert_klines(dir, "um-kline", vec![row]).expect("inject extra minute");
}

#[then("verify reports an unexpected stored um-kline minute")]
fn then_verify_extra_stored_kline(world: &mut VisionWorld) {
    let report = world.verify_report.as_ref().expect("report");
    assert!(!report.ok(), "{report}");
    assert_eq!(report.summary.faults, 1);
    assert!(
        report.fault_lines[0].starts_with("unexpected parquet row um-kline/BTCUSDT/2021-06-01 ")
    );
}

#[when("a June 2021 monthly kline archive containing a July 1 row is ingested")]
fn ingest_misdated_kline(world: &mut VisionWorld) {
    let dir = tempfile::tempdir().expect("temp");
    let june1 = CivilDay::new(2021, 6, 1).expect("june");
    let july1 = CivilDay::new(2021, 7, 1).expect("july");
    let open = july1.start_us().micros() / 1_000;
    let csv = format!("{open},10,10,10,10,0,{},0,0,0,0,0\n", open + 59_999);
    world.ingest_error = verify_ingest(
        dir.path(),
        VisionDataset::UmKline,
        june1,
        july1,
        &verify_prefix(VisionDataset::UmKline, Cadence::Monthly).expect("prefix"),
        "BTCUSDT-1m-2021-06.zip",
        &csv,
    )
    .err();
    world.verify_dir = Some(dir);
}

#[then("the archive calendar mismatch is rejected before writing Parquet")]
fn then_archive_calendar_rejected(world: &mut VisionWorld) {
    assert!(world
        .ingest_error
        .as_ref()
        .expect("ingest rejection")
        .contains("archive_calendar"));
    let dir = world.verify_dir.as_ref().expect("store").path();
    let july1 = CivilDay::new(2021, 7, 1).expect("july");
    assert!(!store::fact_path(dir, "um-kline", "BTCUSDT", july1).exists());
}

#[when("the stored um-kline partition on 2021-06-01 is deleted")]
fn delete_stored_um_partition(world: &mut VisionWorld) {
    let dir = world.verify_dir.as_ref().expect("store").path();
    let june1 = CivilDay::new(2021, 6, 1).expect("june");
    std::fs::remove_file(store::fact_path(dir, "um-kline", "BTCUSDT", june1))
        .expect("remove partition");
}

#[given("a monthly September 2026 funding archive ingested only on 2026-09-01")]
fn given_partial_funding_store(world: &mut VisionWorld) {
    let dir = tempfile::tempdir().expect("temp");
    let september1 = CivilDay::new(2026, 9, 1).expect("day");
    let september2 = CivilDay::new(2026, 9, 2).expect("day");
    let mut csv = String::from("calc_time,funding_interval_hours,last_funding_rate\n");
    for day in [september1, september2] {
        for hour in [0, 8, 16] {
            let millis = day.start_us().micros() / 1_000 + hour * 3_600_000;
            csv.push_str(&format!("{millis},8,0.00010000\n"));
        }
    }
    verify_ingest(
        dir.path(),
        VisionDataset::FundingRate,
        september1,
        september1,
        &verify_prefix(VisionDataset::FundingRate, Cadence::Monthly).expect("prefix"),
        "BTCUSDT-fundingRate-2026-09.zip",
        &csv,
    )
    .expect("partial funding ingest");
    world.verify_dir = Some(dir);
}

#[when(regex = r#"^the stored funding "([^"]+)" on 2026-09-01 differs from the archive$"#)]
fn corrupt_stored_funding(world: &mut VisionWorld, field: String) {
    let dir = world.verify_dir.as_ref().expect("store").path();
    let day = CivilDay::new(2026, 9, 1).expect("day");
    let mut rows = store::load_funding(dir, "funding-rate", "BTCUSDT", day).expect("rows");
    let row = rows.first_mut().expect("funding row");
    match field.as_str() {
        "rate" => row.rate = Ratio::from_ticks(row.rate.ticks() + 1),
        "available_ts" => {
            row.available_ts = AvailableTs::from_micros(UtcMicros::from_micros(
                row.available_ts.micros().micros() + 1,
            ))
        }
        "event_ts" => {
            row.event_ts =
                EventTs::from_micros(UtcMicros::from_micros(row.event_ts.micros().micros() + 1))
        }
        "schema_version" => row.schema_version += 1,
        _ => panic!("unknown funding field {field}"),
    }
    std::fs::remove_file(store::fact_path(dir, "funding-rate", "BTCUSDT", day))
        .expect("remove partition");
    store::upsert_funding(dir, "funding-rate", rows).expect("rewrite");
}

#[given(regex = r"^a requested empty funding day with (recorded|legacy) scope$")]
fn given_empty_funding_day(world: &mut VisionWorld, scope: String) {
    let dir = tempfile::tempdir().expect("temp");
    let september1 = CivilDay::new(2026, 9, 1).expect("day");
    let september2 = CivilDay::new(2026, 9, 2).expect("day");
    verify_ingest(
        dir.path(),
        VisionDataset::FundingRate,
        september1,
        september2,
        &verify_prefix(VisionDataset::FundingRate, Cadence::Monthly).expect("prefix"),
        "BTCUSDT-fundingRate-2026-09.zip",
        &fixture("funding_2026-09-01.csv"),
    )
    .expect("funding ingest");
    if scope == "legacy" {
        let mut manifest =
            parangsae_collector::manifest::ManifestLog::open(dir.path()).expect("manifest");
        let mut object = manifest.active()[0].clone();
        object.materialized_days = None;
        manifest.record_stored(object, None).expect("legacy scope");
    }
    world.verify_dir = Some(dir);
}

#[when("a funding row is injected into the empty day 2026-09-02")]
fn inject_empty_day_funding(world: &mut VisionWorld) {
    let dir = world.verify_dir.as_ref().expect("store").path();
    let september1 = CivilDay::new(2026, 9, 1).expect("day");
    let september2 = CivilDay::new(2026, 9, 2).expect("day");
    let mut row =
        store::load_funding(dir, "funding-rate", "BTCUSDT", september1).expect("rows")[0].clone();
    row.raw_calc_time = september2.start_us();
    row.funding_time = september2.start_us();
    row.event_ts = EventTs::from_micros(september2.start_us());
    row.available_ts = AvailableTs::from_micros(september2.start_us());
    store::upsert_funding(dir, "funding-rate", vec![row]).expect("inject row");
}

#[when("the stored funding partition on 2026-09-01 is deleted")]
fn delete_funding_partition(world: &mut VisionWorld) {
    let dir = world.verify_dir.as_ref().expect("store").path();
    let day = CivilDay::new(2026, 9, 1).expect("day");
    std::fs::remove_file(store::fact_path(dir, "funding-rate", "BTCUSDT", day))
        .expect("remove partition");
}

#[when("the first stored funding row on 2026-09-01 is deleted")]
fn delete_funding_row(world: &mut VisionWorld) {
    let dir = world.verify_dir.as_ref().expect("store").path();
    let day = CivilDay::new(2026, 9, 1).expect("day");
    let mut rows = store::load_funding(dir, "funding-rate", "BTCUSDT", day).expect("rows");
    rows.remove(0);
    std::fs::remove_file(store::fact_path(dir, "funding-rate", "BTCUSDT", day))
        .expect("remove partition");
    store::upsert_funding(dir, "funding-rate", rows).expect("rewrite");
}

#[when(regex = r#"^verify is limited to dataset "([^"]+)"$"#)]
fn when_verify_dataset(world: &mut VisionWorld, name: String) {
    run_verify(world, VerifyFilter::parse(&[name], None, None));
}

#[given(regex = r#"^a stored "(metrics|book-depth)" daily fixture in a fresh data directory$"#)]
fn stored_daily_fact_fixture(world: &mut VisionWorld, dataset: String) {
    let (kind, date, file_name, csv_name) = match dataset.as_str() {
        "metrics" => (
            VisionDataset::Metrics,
            CivilDay::new(2020, 9, 1).unwrap(),
            "BTCUSDT-metrics-2020-09-01.zip",
            "metrics_2020-09-01_duplicate.csv",
        ),
        "book-depth" => (
            VisionDataset::BookDepth,
            CivilDay::new(2023, 1, 1).unwrap(),
            "BTCUSDT-bookDepth-2023-01-01.zip",
            "book_2023-01-01_one_ts.csv",
        ),
        _ => unreachable!(),
    };
    let dir = tempfile::tempdir().expect("temporary fixture store");
    let prefix = verify_prefix(kind, Cadence::Daily).expect("daily prefix");
    verify_ingest(
        dir.path(),
        kind,
        date,
        date,
        &prefix,
        file_name,
        &fixture(csv_name),
    )
    .expect("native fixture ingestion");
    assert!(run::verify(dir.path(), &VerifyFilter::all())
        .expect("verify baseline")
        .ok());
    world.verify_dir = Some(dir);
}

#[when(regex = r#"^the stored "(metrics|book-depth)" payload differs from the archive$"#)]
fn corrupt_stored_daily_fact(world: &mut VisionWorld, dataset: String) {
    let dir = world.verify_dir.as_ref().expect("fixture store").path();
    match dataset.as_str() {
        "metrics" => {
            let date = CivilDay::new(2020, 9, 1).unwrap();
            let mut rows =
                store::load_metrics(dir, "metrics", "BTCUSDT", date).expect("stored metrics");
            rows[0].sum_open_interest = Qty::from_ticks(rows[0].sum_open_interest.ticks() + 1)
                .expect("small positive synthetic mutation");
            std::fs::remove_file(store::fact_path(dir, "metrics", "BTCUSDT", date))
                .expect("replace fixture");
            store::upsert_metrics(dir, "metrics", rows).expect("write altered fixture");
        }
        "book-depth" => {
            let date = CivilDay::new(2023, 1, 1).unwrap();
            let mut rows =
                store::load_book(dir, "book-depth", "BTCUSDT", date).expect("stored book");
            rows[0].depth = Qty::from_ticks(rows[0].depth.ticks() + 1).expect("synthetic mutation");
            std::fs::remove_file(store::fact_path(dir, "book-depth", "BTCUSDT", date))
                .expect("replace fixture");
            store::upsert_book(dir, "book-depth", rows).expect("write altered fixture");
        }
        _ => unreachable!(),
    }
}

#[when(regex = r#"^a "(metrics|book-depth)" daily archive contains rows from another UTC day$"#)]
fn ingest_misdated_daily_fact(world: &mut VisionWorld, dataset: String) {
    let (kind, source, original_day) = match dataset.as_str() {
        "metrics" => (
            VisionDataset::Metrics,
            "metrics_2020-09-01_duplicate.csv",
            "2020-09-01",
        ),
        "book-depth" => (
            VisionDataset::BookDepth,
            "book_2023-01-01_one_ts.csv",
            "2023-01-01",
        ),
        _ => unreachable!(),
    };
    let dir = tempfile::tempdir().expect("temporary calendar fixture");
    let from = CivilDay::new(2023, 1, 1).unwrap();
    let to = CivilDay::new(2023, 1, 2).unwrap();
    let prefix = verify_prefix(kind, Cadence::Daily).expect("daily prefix");
    let name = format!("BTCUSDT-{}-2023-01-01.zip", kind.file_token());
    world.ingest_error = verify_ingest(
        dir.path(),
        kind,
        from,
        to,
        &prefix,
        &name,
        &fixture(source).replace(original_day, "2023-01-02"),
    )
    .err();
    world.verify_dir = Some(dir);
}

#[then("the archive calendar is refused before fact storage")]
fn daily_calendar_refused_before_storage(world: &mut VisionWorld) {
    assert!(
        world
            .ingest_error
            .as_ref()
            .is_some_and(|error| error.contains("archive_calendar")),
        "{:?}",
        world.ingest_error
    );
    let dir = world.verify_dir.as_ref().expect("calendar fixture").path();
    assert!(!dir.join("parquet").exists());
    assert!(!dir.join("conflicts").exists());
    assert!(parangsae_collector::manifest::ManifestLog::open(dir)
        .expect("manifest")
        .active()
        .is_empty());
}

#[when(
    regex = r#"^verify is limited to dataset "([^"]+)" from "(\d{4}-\d{2}-\d{2})" to "(\d{4}-\d{2}-\d{2})"$"#
)]
fn when_verify_dataset_range(world: &mut VisionWorld, name: String, from: String, to: String) {
    run_verify(
        world,
        VerifyFilter::parse(std::slice::from_ref(&name), Some(&from), Some(&to)),
    );
}

#[when(regex = r#"^verify is asked for dataset "([^"]+)"$"#)]
fn when_verify_asked(world: &mut VisionWorld, name: String) {
    run_verify(world, VerifyFilter::parse(&[name], None, None));
}

#[when(regex = r#"^verify is limited from "(\d{4}-\d{2}-\d{2})" to "(\d{4}-\d{2}-\d{2})"$"#)]
fn when_verify_range(world: &mut VisionWorld, from: String, to: String) {
    run_verify(
        world,
        VerifyFilter::parse(&[] as &[&str], Some(&from), Some(&to)),
    );
}

#[then("verify reports no faults")]
fn then_verify_clean(world: &mut VisionWorld) {
    let report = world
        .verify_report
        .as_ref()
        .unwrap_or_else(|| panic!("verify error: {:?}", world.verify_error));
    assert!(
        report.fault_lines.is_empty(),
        "{}",
        report.fault_lines.join("; ")
    );
    assert!(report.ok(), "{report}");
}

#[then("verify checked only the funding-rate archives")]
fn then_funding_only(world: &mut VisionWorld) {
    let report = world.verify_report.as_ref().expect("report");
    assert_eq!(report.summary.archives, 1, "{report}");
    assert_eq!(report.archives_in_scope, 1);
    assert_eq!(report.archives_total, 2);
    assert_eq!(report.datasets_label, "funding-rate");
    assert!(report
        .to_string()
        .contains("datasets=funding-rate, days=all, archives=1/2 in scope"));
}

#[then("verify reports a conflict fault")]
fn then_verify_conflict(world: &mut VisionWorld) {
    let report = world
        .verify_report
        .as_ref()
        .unwrap_or_else(|| panic!("verify error: {:?}", world.verify_error));
    assert!(
        report
            .fault_lines
            .iter()
            .any(|line| line.starts_with("conflict ")),
        "{report}"
    );
    assert!(!report.ok());
}

#[then("verify reports missing parquet rows")]
fn then_verify_missing_rows(world: &mut VisionWorld) {
    let report = world.verify_report.as_ref().expect("report");
    assert!(!report.ok(), "{report}");
    let expected = if report
        .fault_lines
        .first()
        .is_some_and(|line| line.contains("um-kline/"))
    {
        1_440
    } else {
        3
    };
    assert_eq!(report.summary.faults, expected as u64);
    assert_eq!(report.fault_lines.len(), expected);
    assert!(report
        .fault_lines
        .iter()
        .all(|line| line.starts_with("missing parquet row ")));
}

#[then(regex = r#"^verify reports a kline grid gap for "([^"]+)"$"#)]
fn then_verify_kline_grid_gap(world: &mut VisionWorld, scope: String) {
    let report = world
        .verify_report
        .as_ref()
        .unwrap_or_else(|| panic!("verify error: {:?}", world.verify_error));
    assert!(!report.ok(), "{report}");
    assert_eq!(report.summary.gaps, 1, "{report}");
    assert_eq!(report.summary.faults, 0, "{report}");
    assert!(report.fault_lines.is_empty(), "{report}");
    let expected_prefix = format!("{scope} grid missing slots ");
    assert!(
        report
            .summary
            .first_fault
            .as_deref()
            .is_some_and(|fault| fault.starts_with(&expected_prefix)),
        "{report}"
    );
}

#[then("verify reports one missing parquet row")]
fn then_verify_one_missing_row(world: &mut VisionWorld) {
    let report = world.verify_report.as_ref().expect("report");
    assert!(!report.ok(), "{report}");
    assert_eq!(report.summary.faults, 1);
    assert_eq!(report.fault_lines.len(), 1);
    assert!(report.fault_lines[0].starts_with("missing parquet row "));
}

#[then("verify reports an unexpected funding row on 2026-09-02")]
fn then_verify_unexpected_funding_row(world: &mut VisionWorld) {
    let report = world.verify_report.as_ref().expect("report");
    assert!(!report.ok(), "{report}");
    assert_eq!(
        report.fault_lines,
        ["unexpected funding parquet rows 2026-09-02"]
    );
}

#[then("verify rejects the request as usage")]
fn then_verify_usage(world: &mut VisionWorld) {
    assert!(world.verify_report.is_none(), "{:?}", world.verify_report);
    let err = world.verify_error.as_deref().expect("usage error");
    assert!(
        err.contains("unknown dataset") || err.contains("reversed"),
        "{err}"
    );
}

#[given("a generated-owned kline partition in a fresh data directory")]
fn generated_owned_partition(world: &mut VisionWorld) {
    let directory = tempfile::tempdir().expect("temporary partition");
    let original = bar(1_788_220_800_000_000, 1_788_220_859_999_000, 42);
    store::upsert_klines(directory.path(), "um-kline", vec![original.clone()]).expect("baseline");
    let path = store::fact_path(
        directory.path(),
        "um-kline",
        "BTCUSDT",
        CivilDay::new(2026, 9, 1).unwrap(),
    );
    world.merge_original_bytes = std::fs::read(path).expect("baseline bytes");
    world.merge_original = Some(original);
    world.merge_dir = Some(directory);
}

#[when("a partition trial contains a new key, two conflicts, and an equal row")]
fn generated_owned_trial(world: &mut VisionWorld) {
    let directory = world.merge_dir.as_ref().expect("directory");
    let mut equal = bar(1_788_220_800_000_000, 1_788_220_859_999_000, 42);
    equal.schema_version = parangsae_collector::vision::SCHEMA_KLINE_HEADER;
    equal.received_ts = ReceivedTs::from_micros(UtcMicros::from_micros(99));
    world.merge_counts = Some(
        store::upsert_klines(
            directory.path(),
            "um-kline",
            vec![
                bar(1_788_220_860_000_000, 1_788_220_919_999_000, 50),
                bar(1_788_220_800_000_000, 1_788_220_859_999_000, 43),
                bar(1_788_220_800_000_000, 1_788_220_859_999_000, 44),
                equal,
            ],
        )
        .expect("trial"),
    );
}

#[then("the partition trial reports zero inserts, one unchanged row, and two conflicts")]
fn generated_owned_counts(world: &mut VisionWorld) {
    assert_eq!(
        world.merge_counts,
        Some(store::WriteCounts {
            inserted: 0,
            unchanged: 1,
            conflicts: 2
        })
    );
}

#[then("the complete original kline and Parquet bytes remain unchanged")]
fn generated_owned_original(world: &mut VisionWorld) {
    let directory = world.merge_dir.as_ref().expect("directory");
    let day = CivilDay::new(2026, 9, 1).unwrap();
    let path = store::fact_path(directory.path(), "um-kline", "BTCUSDT", day);
    assert_eq!(
        std::fs::read(path).expect("current bytes"),
        world.merge_original_bytes
    );
    let loaded = store::load_klines(directory.path(), "um-kline", "BTCUSDT", day).expect("read");
    let original = world.merge_original.as_ref().expect("original");
    assert_eq!(loaded, vec![original.clone()]);
    assert_eq!(loaded[0].schema_version, original.schema_version);
    assert_eq!(loaded[0].received_ts, original.received_ts);
}

#[then("both rejected payloads are recorded against the first stored row")]
fn generated_owned_conflicts(world: &mut VisionWorld) {
    let directory = world.merge_dir.as_ref().expect("directory");
    let reports = std::fs::read_to_string(directory.path().join("conflicts/um-kline.jsonl"))
        .expect("reports");
    let rows: Vec<serde_json::Value> = reports
        .lines()
        .map(|line| serde_json::from_str(line).expect("JSON report"))
        .collect();
    assert_eq!(rows.len(), 2);
    assert!(rows
        .iter()
        .all(|row| row["stored"].as_str().expect("stored").contains("open=42")));
    assert!(rows[0]["rejected"]
        .as_str()
        .expect("rejected")
        .contains("open=43"));
    assert!(rows[1]["rejected"]
        .as_str()
        .expect("rejected")
        .contains("open=44"));
}

#[given("a BTCUSDT partition containing a copied ETHUSDT baseline row")]
fn mismatched_baseline_symbol(world: &mut VisionWorld) {
    let directory = tempfile::tempdir().expect("temporary partition");
    let day = CivilDay::new(2026, 9, 1).unwrap();
    let mut original = bar(1_788_220_800_000_000, 1_788_220_859_999_000, 42);
    original.symbol = Symbol::new("ETHUSDT").unwrap();
    store::upsert_klines(directory.path(), "um-kline", vec![original.clone()]).expect("baseline");
    let source = store::fact_path(directory.path(), "um-kline", "ETHUSDT", day);
    let target = store::fact_path(directory.path(), "um-kline", "BTCUSDT", day);
    std::fs::create_dir_all(target.parent().expect("partition directory")).expect("directory");
    std::fs::copy(source, &target).expect("copy baseline");
    world.merge_original_bytes = std::fs::read(target).expect("baseline bytes");
    world.merge_original = Some(original);
    world.merge_dir = Some(directory);
}

#[when("a BTCUSDT new key is offered to that partition")]
fn new_key_against_mismatched_baseline(world: &mut VisionWorld) {
    let directory = world.merge_dir.as_ref().expect("directory");
    let result = store::upsert_klines(
        directory.path(),
        "um-kline",
        vec![bar(1_788_220_860_000_000, 1_788_220_919_999_000, 50)],
    );
    match result {
        Ok(counts) => {
            world.merge_counts = Some(counts);
            world.check = None;
        }
        Err(error) => {
            world.merge_counts = None;
            world.check = error.check_name().map(str::to_owned);
        }
    }
}

#[then("the partition trial fails with fact_authority")]
fn mismatched_baseline_failure(world: &mut VisionWorld) {
    assert!(world.merge_counts.is_none(), "{:?}", world.merge_counts);
    assert_eq!(world.check.as_deref(), Some("fact_authority"));
}

#[then("no new key or conflict log is created")]
fn mismatched_baseline_has_no_effects(world: &mut VisionWorld) {
    let directory = world.merge_dir.as_ref().expect("directory");
    let rows = store::load_klines(
        directory.path(),
        "um-kline",
        "BTCUSDT",
        CivilDay::new(2026, 9, 1).unwrap(),
    )
    .expect("original rows");
    assert_eq!(rows.len(), 1);
    assert_eq!(rows[0].open_time.micros(), 1_788_220_800_000_000);
    assert!(!directory.path().join("conflicts").exists());
}

fn bar(open: i64, close: i64, price: i64) -> KlineFact {
    let open_time = UtcMicros::from_micros(open);
    let close_time = UtcMicros::from_micros(close);
    KlineFact {
        symbol: symbol(),
        interval_us: 60_000_000,
        open_time,
        close_time,
        open_ticks: price,
        high_ticks: price,
        low_ticks: price,
        close_ticks: price,
        volume: Qty::from_ticks(0).unwrap(),
        quote_volume: Amount::from_ticks(0).unwrap(),
        count: 0,
        taker_buy_volume: Qty::from_ticks(0).unwrap(),
        taker_buy_quote_volume: Amount::from_ticks(0).unwrap(),
        event_ts: EventTs::from_micros(open_time),
        available_ts: AvailableTs::from_micros(close_time.checked_add_micros(1_000).unwrap()),
        received_ts: received(),
        schema_version: 1,
        tick_domain: TickDomain::Price,
    }
}

fn googl_september_2026_dividend_csv(special_dividend_rate: &str) -> String {
    let mut csv = String::from("calc_time,funding_interval_hours,last_funding_rate\n");
    let mut day = CivilDay::new(2026, 9, 1).expect("sep 1");
    let sep3 = CivilDay::new(2026, 9, 3).expect("sep 3");
    let sep4 = CivilDay::new(2026, 9, 4).expect("sep 4");
    for _ in 0..30 {
        for hour in [0i64, 8, 16] {
            if day == sep4 && hour == 0 {
                continue;
            }
            let millis = day.start_us().micros() / 1_000 + hour * 3_600_000 + 1;
            csv.push_str(&format!("{millis},8,0.00005000\n"));
            if day == sep3 && hour == 16 {
                let transition = [
                    (1_788_465_600_001i64, "0.00002724"),
                    (1_788_469_200_001, "0.00005469"),
                    (1_788_472_800_001, "0.00001703"),
                    (1_788_476_400_001, "0.00001050"),
                    (1_788_480_000_001, "0E-8"),
                    (1_788_480_001_002, special_dividend_rate),
                ];
                for (ts_ms, rate) in transition {
                    csv.push_str(&format!("{ts_ms},1,{rate}\n"));
                }
            }
        }
        day = day.next();
    }
    csv
}

fn run_funding_ingest(
    dir: &Path,
    symbol_name: &str,
    from: CivilDay,
    to: CivilDay,
    file_name: &str,
    csv: &str,
) -> Result<RunSummary, String> {
    let prefix = verify_prefix_for(symbol_name, VisionDataset::FundingRate, Cadence::Monthly)?;
    let zip_bytes = verify_zip(csv)?;
    let digest = sha256_bytes(&zip_bytes);
    let hex: String = digest.iter().map(|byte| format!("{byte:02x}")).collect();
    let checksum = format!("{hex}  {file_name}\n").into_bytes();
    let key = format!("{prefix}{file_name}");
    let checksum_key = format!("{key}.CHECKSUM");
    let mut map = HashMap::new();
    let mut xml = String::from("<ListBucketResult><IsTruncated>false</IsTruncated>");
    for (entry, size) in [
        (&key, zip_bytes.len() as u64),
        (&checksum_key, checksum.len() as u64),
    ] {
        xml.push_str(&format!(
            "<Contents><Key>{entry}</Key><Size>{size}</Size></Contents>"
        ));
    }
    xml.push_str("</ListBucketResult>");
    let list = list_url(&prefix, "").map_err(|err| err.to_string())?;
    map.insert(list, xml.into_bytes());
    map.insert(download_url(&key), zip_bytes);
    map.insert(download_url(&checksum_key), checksum);
    let request = RunRequest {
        datasets: vec![VisionDataset::FundingRate],
        symbol: Symbol::new(symbol_name).map_err(|err| err.to_string())?,
        range: DayRange::new(from, to).map_err(|err| err.to_string())?,
        data_dir: dir.to_path_buf(),
        jobs: 1,
        min_interval: Duration::from_millis(0),
        fetched_at: received(),
    };
    Ok(run::run_vision(&request, &MapBlob::new(map))
        .map_err(|err| err.to_string())?
        .into_iter()
        .next()
        .ok_or_else(|| "ingest returned no dataset".to_owned())?
        .1)
}

#[given("a fresh data directory with a September 2026 GOOGLUSDT funding archive containing an ex-dividend 1h transition and SpecialDividend row")]
fn given_googl_dividend_archive(world: &mut VisionWorld) {
    let dir = tempfile::tempdir().expect("temp");
    let from = CivilDay::new(2026, 9, 1).expect("sep 1");
    let to = CivilDay::new(2026, 9, 30).expect("sep 30");
    let csv = googl_september_2026_dividend_csv("-0.00064104");
    let summary = run_funding_ingest(
        dir.path(),
        "GOOGLUSDT",
        from,
        to,
        "GOOGLUSDT-fundingRate-2026-09.zip",
        &csv,
    )
    .expect("googl dividend ingest");
    assert!(summary.ok(), "{summary}");
    assert_eq!(summary.rows_inserted, 95, "{summary}");
    assert_eq!(summary.gaps, 0, "{summary}");
    assert_eq!(summary.conflicts, 0, "{summary}");
    let sep4 = CivilDay::new(2026, 9, 4).expect("sep 4");
    let path = store::fact_path(dir.path(), "funding-rate", "GOOGLUSDT", sep4);
    world.dividend_bytes_before = std::fs::read(path).expect("sep 4 parquet");
    world.last_summary = Some(summary);
    world.verify_dir = Some(dir);
}

#[when("the GOOGLUSDT funding archive is verified")]
fn when_verify_googl(world: &mut VisionWorld) {
    run_verify(
        world,
        VerifyFilter::parse(&["funding-rate"], None, None)
            .and_then(|filter| filter.with_symbols(&["GOOGLUSDT"])),
    );
}

#[then("the stored 2026-09-04 funding rows include both the regular 00:00:00 and SpecialDividend 00:00:01 settlements")]
fn then_sep4_has_regular_and_special_dividend(world: &mut VisionWorld) {
    let dir = world.verify_dir.as_ref().expect("store").path();
    let sep4 = CivilDay::new(2026, 9, 4).expect("sep 4");
    let rows = store::load_funding(dir, "funding-rate", "GOOGLUSDT", sep4).expect("sep 4 rows");
    assert_eq!(rows.len(), 4);
    assert_eq!(rows[0].funding_time.micros(), 1_788_480_000_000_000);
    assert_eq!(
        rows[0].settlement_kind(),
        Ok(FundingSettlementKind::Regular { interval_hours: 1 })
    );
    assert_eq!(rows[1].funding_time.micros(), 1_788_480_001_000_000);
    assert_eq!(
        rows[1].settlement_kind(),
        Ok(FundingSettlementKind::SpecialDividend)
    );
    assert_eq!(rows[1].rate.ticks(), -64_104);
    assert_eq!(
        rows[2].settlement_kind(),
        Ok(FundingSettlementKind::Regular { interval_hours: 8 })
    );
}

#[when("the identical GOOGLUSDT funding archive is ingested again")]
fn when_reingest_googl_dividend(world: &mut VisionWorld) {
    let dir = world.verify_dir.as_ref().expect("store").path();
    let from = CivilDay::new(2026, 9, 1).expect("sep 1");
    let to = CivilDay::new(2026, 9, 30).expect("sep 30");
    let csv = googl_september_2026_dividend_csv("-0.00064104");
    let summary = run_funding_ingest(
        dir,
        "GOOGLUSDT",
        from,
        to,
        "GOOGLUSDT-fundingRate-2026-09.zip",
        &csv,
    )
    .expect("re-ingest");
    world.last_summary = Some(summary);
}

#[then(
    regex = r"^the re-ingest inserts (\d+) rows and leaves (\d+) rows unchanged with (\d+) conflicts$"
)]
fn then_reingest_counts(world: &mut VisionWorld, inserted: u64, unchanged: u64, conflicts: u64) {
    let summary = world.last_summary.as_ref().expect("summary");
    assert!(summary.ok(), "{summary}");
    assert_eq!(summary.rows_inserted, inserted, "{summary}");
    assert_eq!(summary.rows_unchanged, unchanged, "{summary}");
    assert_eq!(summary.conflicts, conflicts, "{summary}");
}

#[when("a GOOGLUSDT funding archive with a tampered SpecialDividend rate is ingested")]
fn when_tampered_special_dividend_ingested(world: &mut VisionWorld) {
    let dir = world.verify_dir.as_ref().expect("store").path();
    let from = CivilDay::new(2026, 9, 1).expect("sep 1");
    let to = CivilDay::new(2026, 9, 30).expect("sep 30");
    let csv = googl_september_2026_dividend_csv("-0.00099999");
    let summary = run_funding_ingest(
        dir,
        "GOOGLUSDT",
        from,
        to,
        "GOOGLUSDT-fundingRate-2026-09.zip",
        &csv,
    )
    .expect("tampered ingest");
    world.last_summary = Some(summary);
}

#[then("the tampered SpecialDividend ingest reports 1 conflict and leaves the stored SpecialDividend rate unchanged")]
fn then_tampered_special_dividend_rejected(world: &mut VisionWorld) {
    let summary = world.last_summary.as_ref().expect("summary");
    assert!(!summary.ok(), "{summary}");
    assert_eq!(summary.conflicts, 1, "{summary}");
    assert_eq!(summary.rows_inserted, 0, "{summary}");
    let dir = world.verify_dir.as_ref().expect("store").path();
    let sep4 = CivilDay::new(2026, 9, 4).expect("sep 4");
    let path = store::fact_path(dir, "funding-rate", "GOOGLUSDT", sep4);
    assert_eq!(
        std::fs::read(path).expect("sep 4 parquet"),
        world.dividend_bytes_before
    );
    let rows = store::load_funding(dir, "funding-rate", "GOOGLUSDT", sep4).expect("sep 4 rows");
    let dividend = rows
        .iter()
        .find(|row| row.settlement_kind() == Ok(FundingSettlementKind::SpecialDividend))
        .expect("special dividend row");
    assert_eq!(dividend.rate.ticks(), -64_104);
}

#[when(regex = r"^a funding CSV with funding_interval_hours (\d+) is parsed$")]
fn when_parse_funding_with_interval(world: &mut VisionWorld, interval: u64) {
    let csv = format!(
        "calc_time,funding_interval_hours,last_funding_rate\n1788220800001,{interval},0.00010000\n"
    );
    match parse_funding(&csv, &Symbol::new("SOLUSDT").expect("symbol"), received()) {
        Ok(parsed) => {
            world.check = None;
            world.loaded = Loaded::Funding(parsed.rows);
        }
        Err(err) => note_error(world, err),
    }
}

#[tokio::main]
async fn main() {
    let features = PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("../../specs/features/collector");
    VisionWorld::cucumber().run_and_exit(features).await;
}
