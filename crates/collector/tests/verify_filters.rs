//! C12: `verify --dataset/--from/--to` narrows scope and still runs the checks inside it.

use std::collections::{BTreeMap, HashMap};
use std::io::{Cursor, Write};
use std::path::{Path, PathBuf};
use std::process::Command;
use std::time::Duration;

use parangsae_collector::civil::{day_of, CivilDay, DayRange};
use parangsae_collector::fetch::MapBlob;
use parangsae_collector::run::{self, RunRequest, VerifyFilter, VerifyReport};
use parangsae_collector::store;
use parangsae_collector::vision::{download_url, list_url, sha256_bytes, Cadence, VisionDataset};
use parangsae_core::{AvailableTs, EventTs, Ratio, ReceivedTs, Symbol, UtcMicros};
use parquet::arrow::arrow_reader::ParquetRecordBatchReaderBuilder;
use parquet::arrow::ArrowWriter;
use zip::write::SimpleFileOptions;
use zip::ZipWriter;

fn day(year: i32, month: u8, day_num: u8) -> Result<CivilDay, Box<dyn std::error::Error>> {
    CivilDay::new(year, month, day_num)
        .ok_or_else(|| format!("bad day {year}-{month}-{day_num}").into())
}

fn fixture(name: &str) -> Result<String, Box<dyn std::error::Error>> {
    let path = PathBuf::from(env!("CARGO_MANIFEST_DIR"))
        .join("../../fixtures/vision")
        .join(name);
    Ok(std::fs::read_to_string(path)?)
}

const MINUTES_PER_DAY: i64 = 1_440;

fn day_csv(day: CivilDay, minutes: i64) -> String {
    let start_ms = day.start_us().micros() / 1_000;
    let mut csv = String::new();
    for index in 0..minutes {
        let open = start_ms + index * 60_000;
        let close = open + 59_999;
        csv.push_str(&format!("{open},10,10,10,10,0,{close},0,0,0,0,0\n"));
    }
    csv
}

fn day_csv_skipping(day: CivilDay, skip_minutes: &[i64]) -> String {
    let start_ms = day.start_us().micros() / 1_000;
    let mut csv = String::new();
    for index in 0..MINUTES_PER_DAY {
        if skip_minutes.contains(&index) {
            continue;
        }
        let open = start_ms + index * 60_000;
        let close = open + 59_999;
        csv.push_str(&format!("{open},10,10,10,10,0,{close},0,0,0,0,0\n"));
    }
    csv
}

fn zip_csv(name: &str, csv: &str) -> Result<Vec<u8>, Box<dyn std::error::Error>> {
    let mut cursor = Cursor::new(Vec::new());
    {
        let mut writer = ZipWriter::new(&mut cursor);
        writer
            .start_file(name, SimpleFileOptions::default())
            .map_err(|err| format!("zip entry: {err}"))?;
        writer
            .write_all(csv.as_bytes())
            .map_err(|err| format!("zip bytes: {err}"))?;
        writer
            .finish()
            .map_err(|err| format!("zip finish: {err}"))?;
    }
    Ok(cursor.into_inner())
}

fn checksum_bytes(file_name: &str, zip_bytes: &[u8]) -> Vec<u8> {
    let hex: String = sha256_bytes(zip_bytes)
        .iter()
        .map(|byte| format!("{byte:02x}"))
        .collect();
    format!("{hex}  {file_name}\n").into_bytes()
}

fn empty_list() -> Vec<u8> {
    b"<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>".to_vec()
}

fn listing(entries: &[(String, u64)]) -> Vec<u8> {
    let mut xml = String::from("<ListBucketResult><IsTruncated>false</IsTruncated>");
    for (key, size) in entries {
        xml.push_str(&format!(
            "<Contents><Key>{key}</Key><Size>{size}</Size></Contents>"
        ));
    }
    xml.push_str("</ListBucketResult>");
    xml.into_bytes()
}

struct ArchiveFile {
    prefix: String,
    file_name: String,
    csv: String,
}

fn prefix(dataset: VisionDataset, cadence: Cadence) -> Result<String, Box<dyn std::error::Error>> {
    symbol_prefix("BTCUSDT", dataset, cadence)
}

fn symbol_prefix(
    symbol: &str,
    dataset: VisionDataset,
    cadence: Cadence,
) -> Result<String, Box<dyn std::error::Error>> {
    dataset
        .prefixes(symbol)
        .into_iter()
        .find(|(kind, _)| *kind == cadence)
        .map(|(_, text)| text)
        .ok_or_else(|| format!("missing {cadence:?} prefix for {dataset}").into())
}

fn ingest(
    dir: &Path,
    dataset: VisionDataset,
    from: CivilDay,
    to: CivilDay,
    files: &[ArchiveFile],
) -> Result<(), Box<dyn std::error::Error>> {
    ingest_symbol(dir, "BTCUSDT", dataset, from, to, files)
}

fn ingest_symbol(
    dir: &Path,
    symbol: &str,
    dataset: VisionDataset,
    from: CivilDay,
    to: CivilDay,
    files: &[ArchiveFile],
) -> Result<(), Box<dyn std::error::Error>> {
    let mut map = HashMap::new();
    for (_, listed) in dataset.prefixes(symbol) {
        map.insert(list_url(&listed, "")?, empty_list());
    }
    let mut by_prefix: BTreeMap<String, Vec<(String, u64)>> = BTreeMap::new();
    for file in files {
        let zip_bytes = zip_csv("rows.csv", &file.csv)?;
        let checksum = checksum_bytes(&file.file_name, &zip_bytes);
        let key = format!("{}{}", file.prefix, file.file_name);
        let checksum_key = format!("{key}.CHECKSUM");
        by_prefix
            .entry(file.prefix.clone())
            .or_default()
            .push((key.clone(), zip_bytes.len() as u64));
        by_prefix
            .entry(file.prefix.clone())
            .or_default()
            .push((checksum_key.clone(), checksum.len() as u64));
        map.insert(download_url(&key), zip_bytes);
        map.insert(download_url(&checksum_key), checksum);
    }
    for (listed, entries) in &by_prefix {
        map.insert(list_url(listed, "")?, listing(entries));
    }
    let request = RunRequest {
        datasets: vec![dataset],
        symbol: Symbol::new(symbol).map_err(|err| err.to_string())?,
        range: DayRange::new(from, to)?,
        data_dir: dir.to_path_buf(),
        jobs: 1,
        min_interval: Duration::from_millis(0),
        fetched_at: ReceivedTs::from_micros(UtcMicros::from_micros(10)),
    };
    let summary = run::run_vision(&request, &MapBlob::new(map))?
        .into_iter()
        .next()
        .ok_or("ingest returned no dataset")?
        .1;
    if summary.faults != 0 || summary.conflicts != 0 {
        return Err(format!("ingest failed: {summary}").into());
    }
    if summary.rows_inserted + summary.rows_unchanged == 0 {
        return Err(format!("ingest stored nothing: {summary}").into());
    }
    Ok(())
}

fn corrupt_open(
    dir: &Path,
    dataset: &str,
    day: CivilDay,
    open_us: i64,
) -> Result<(), Box<dyn std::error::Error>> {
    let mut rows = store::load_klines(dir, dataset, "BTCUSDT", day)?;
    let Some(row) = rows
        .iter_mut()
        .find(|row| row.open_time.micros() == open_us)
    else {
        return Err(format!("no {dataset} row at {open_us} on {day}").into());
    };
    row.open_ticks = row.open_ticks.checked_add(1).ok_or("open ticks overflow")?;
    let path = store::fact_path(dir, dataset, "BTCUSDT", day);
    std::fs::remove_file(path)?;
    store::upsert_klines(dir, dataset, rows)?;
    Ok(())
}

fn rewrite_first_i64(path: &Path, column: &str) -> Result<(), Box<dyn std::error::Error>> {
    let builder = ParquetRecordBatchReaderBuilder::try_new(std::fs::File::open(path)?)?;
    let schema = builder.schema().clone();
    let batches = builder.build()?.collect::<Result<Vec<_>, _>>()?;
    let index = schema.index_of(column)?;
    let mut writer = ArrowWriter::try_new(std::fs::File::create(path)?, schema.clone(), None)?;
    for (batch_index, batch) in batches.into_iter().enumerate() {
        let mut columns = batch.columns().to_vec();
        if batch_index == 0 {
            let old = columns[index]
                .as_any()
                .downcast_ref::<arrow_array::Int64Array>()
                .ok_or("column is not i64")?;
            let mut values: Vec<_> = old.values().iter().copied().collect();
            values[0] = values[0].checked_add(1).ok_or("mutation overflow")?;
            columns[index] = std::sync::Arc::new(arrow_array::Int64Array::from(values));
        }
        writer.write(&arrow_array::RecordBatch::try_new(schema.clone(), columns)?)?;
    }
    writer.close()?;
    Ok(())
}

#[test]
fn stored_metrics_payload_mutation_fails_verify() -> Result<(), Box<dyn std::error::Error>> {
    let dir = tempfile::tempdir()?;
    let date = day(2020, 9, 1)?;
    ingest(
        dir.path(),
        VisionDataset::Metrics,
        date,
        date,
        &[ArchiveFile {
            prefix: prefix(VisionDataset::Metrics, Cadence::Daily)?,
            file_name: "BTCUSDT-metrics-2020-09-01.zip".to_owned(),
            csv: fixture("metrics_2020-09-01_duplicate.csv")?,
        }],
    )?;
    assert!(run::verify(dir.path(), &VerifyFilter::all())?.ok());
    rewrite_first_i64(
        &store::fact_path(dir.path(), "metrics", "BTCUSDT", date),
        "sum_open_interest_ticks",
    )?;
    let report = run::verify(dir.path(), &VerifyFilter::all())?;
    assert!(
        !report.ok(),
        "changed stored metrics payload was accepted: {report}"
    );
    Ok(())
}

#[test]
fn stored_book_payload_mutation_fails_verify() -> Result<(), Box<dyn std::error::Error>> {
    let dir = tempfile::tempdir()?;
    let date = day(2023, 1, 1)?;
    ingest(
        dir.path(),
        VisionDataset::BookDepth,
        date,
        date,
        &[ArchiveFile {
            prefix: prefix(VisionDataset::BookDepth, Cadence::Daily)?,
            file_name: "BTCUSDT-bookDepth-2023-01-01.zip".to_owned(),
            csv: fixture("book_2023-01-01_one_ts.csv")?,
        }],
    )?;
    assert!(run::verify(dir.path(), &VerifyFilter::all())?.ok());
    rewrite_first_i64(
        &store::fact_path(dir.path(), "book-depth", "BTCUSDT", date),
        "depth_ticks",
    )?;
    let report = run::verify(dir.path(), &VerifyFilter::all())?;
    assert!(
        !report.ok(),
        "changed stored book payload was accepted: {report}"
    );
    Ok(())
}

#[test]
fn daily_fact_calendar_mismatch_fails_before_parquet_write(
) -> Result<(), Box<dyn std::error::Error>> {
    let named = day(2023, 1, 1)?;
    let misplaced = day(2023, 1, 2)?;
    let mut accepted = Vec::new();
    for (dataset, source, source_date) in [
        (
            VisionDataset::Metrics,
            "metrics_2020-09-01_duplicate.csv",
            "2020-09-01",
        ),
        (
            VisionDataset::BookDepth,
            "book_2023-01-01_one_ts.csv",
            "2023-01-01",
        ),
    ] {
        let dir = tempfile::tempdir()?;
        let result = ingest(
            dir.path(),
            dataset,
            named,
            misplaced,
            &[ArchiveFile {
                prefix: prefix(dataset, Cadence::Daily)?,
                file_name: format!("BTCUSDT-{}-2023-01-01.zip", dataset.file_token()),
                csv: fixture(source)?.replace(source_date, "2023-01-02"),
            }],
        );
        if result.is_ok() {
            accepted.push(format!(
                "misdated {dataset} source was accepted; foreign partition exists={}",
                store::fact_path(dir.path(), dataset.as_str(), "BTCUSDT", misplaced).exists()
            ));
            continue;
        }
        assert!(result.unwrap_err().to_string().contains("archive_calendar"));
        for date in [named, misplaced] {
            assert!(!store::fact_path(dir.path(), dataset.as_str(), "BTCUSDT", date).exists());
        }
        assert!(
            parangsae_collector::manifest::ManifestLog::open(dir.path())?
                .active()
                .is_empty()
        );
    }
    assert!(accepted.is_empty(), "{}", accepted.join("; "));
    Ok(())
}

fn daily_fact_archive(
    dataset: VisionDataset,
) -> Result<(CivilDay, ArchiveFile), Box<dyn std::error::Error>> {
    let (date, source) = match dataset {
        VisionDataset::Metrics => (day(2020, 9, 1)?, "metrics_2020-09-01_duplicate.csv"),
        VisionDataset::BookDepth => (day(2023, 1, 1)?, "book_2023-01-01_one_ts.csv"),
        _ => return Err("not a daily fact fixture".into()),
    };
    Ok((
        date,
        ArchiveFile {
            prefix: prefix(dataset, Cadence::Daily)?,
            file_name: format!("BTCUSDT-{}-{date}.zip", dataset.file_token()),
            csv: fixture(source)?,
        },
    ))
}

fn rewrite_verified_archive(
    dir: &Path,
    source: &parangsae_collector::manifest::ObjectManifest,
    path: String,
    csv: &str,
) -> Result<(), Box<dyn std::error::Error>> {
    let bytes = zip_csv("rows.csv", csv)?;
    let raw = dir.join("raw").join(&path);
    std::fs::create_dir_all(raw.parent().ok_or("raw parent")?)?;
    std::fs::write(&raw, &bytes)?;
    std::fs::write(
        format!("{}.CHECKSUM", raw.display()),
        checksum_bytes(
            Path::new(&path)
                .file_name()
                .and_then(|name| name.to_str())
                .ok_or("archive basename")?,
            &bytes,
        ),
    )?;
    let mut object = source.clone();
    object.path = path.clone();
    object.url = download_url(&path);
    object.sha256 = sha256_bytes(&bytes);
    object.size_bytes = bytes.len() as u64;
    object.row_count = csv.lines().count().saturating_sub(1) as u64;
    parangsae_collector::manifest::ManifestLog::open(dir)?
        .record_stored(object, (source.path == path).then_some(source.sha256))?;
    Ok(())
}

#[test]
fn daily_fact_stored_set_and_received_metadata_controls() -> Result<(), Box<dyn std::error::Error>>
{
    for dataset in [VisionDataset::Metrics, VisionDataset::BookDepth] {
        for change in ["missing", "extra", "duplicate", "received"] {
            let dir = tempfile::tempdir()?;
            let (date, archive) = daily_fact_archive(dataset)?;
            ingest(dir.path(), dataset, date, date, &[archive])?;
            let path = store::fact_path(dir.path(), dataset.as_str(), "BTCUSDT", date);
            match change {
                "missing" => std::fs::remove_file(&path)?,
                "received" => rewrite_first_i64(&path, "received_ts_us")?,
                "extra" => match dataset {
                    VisionDataset::Metrics => {
                        let mut row =
                            store::load_metrics(dir.path(), dataset.as_str(), "BTCUSDT", date)?[0]
                                .clone();
                        row.create_time =
                            UtcMicros::from_micros(row.create_time.micros() + 300_000_000);
                        row.event_ts = EventTs::from_micros(row.create_time);
                        row.available_ts = AvailableTs::from_micros(UtcMicros::from_micros(
                            row.create_time.micros() + 300_000_000,
                        ));
                        store::upsert_metrics(dir.path(), dataset.as_str(), vec![row])?;
                    }
                    VisionDataset::BookDepth => {
                        let mut row =
                            store::load_book(dir.path(), dataset.as_str(), "BTCUSDT", date)?[0]
                                .clone();
                        row.timestamp = UtcMicros::from_micros(row.timestamp.micros() + 1_000_000);
                        row.event_ts = EventTs::from_micros(row.timestamp);
                        row.available_ts = AvailableTs::from_micros(row.timestamp);
                        store::upsert_book(dir.path(), dataset.as_str(), vec![row])?;
                    }
                    _ => unreachable!(),
                },
                "duplicate" => {
                    let builder =
                        ParquetRecordBatchReaderBuilder::try_new(std::fs::File::open(&path)?)?;
                    let schema = builder.schema().clone();
                    let batches = builder.build()?.collect::<Result<Vec<_>, _>>()?;
                    let mut writer =
                        ArrowWriter::try_new(std::fs::File::create(&path)?, schema, None)?;
                    for batch in &batches {
                        writer.write(batch)?;
                    }
                    writer.write(&batches[0].slice(0, 1))?;
                    writer.close()?;
                }
                _ => unreachable!(),
            }
            let before = std::fs::read(&path).ok();
            let report = run::verify(dir.path(), &VerifyFilter::all())?;
            let prefix = match change {
                "missing" => "missing parquet row ",
                "extra" => "unexpected parquet row ",
                "duplicate" => "duplicate parquet key ",
                "received" => "",
                _ => unreachable!(),
            };
            if change == "received" {
                assert!(
                    report.ok(),
                    "excluded receipt metadata changed equality: {report}"
                );
            } else {
                assert!(!report.ok(), "{dataset} {change} was accepted: {report}");
                assert!(
                    report
                        .fault_lines
                        .iter()
                        .any(|line| line.starts_with(prefix)),
                    "{:?}",
                    report.fault_lines
                );
            }
            assert_eq!(
                std::fs::read(&path).ok(),
                before,
                "verification wrote fixture data"
            );
        }
    }
    Ok(())
}

#[test]
fn empty_daily_archive_scope_detects_injected_stored_rows() -> Result<(), Box<dyn std::error::Error>>
{
    for dataset in [VisionDataset::Metrics, VisionDataset::BookDepth] {
        let dir = tempfile::tempdir()?;
        let (date, mut archive) = daily_fact_archive(dataset)?;
        let source = archive.csv.clone();
        archive.csv = format!("{}\n", source.lines().next().ok_or("header")?);
        // The fixture helper rejects zero inserted rows; native ingest itself
        // succeeds and records the validated header-only archive.
        assert!(ingest(dir.path(), dataset, date, date, &[archive])
            .unwrap_err()
            .to_string()
            .contains("stored nothing"));
        assert_eq!(
            parangsae_collector::manifest::ManifestLog::open(dir.path())?
                .active()
                .len(),
            1
        );
        assert!(run::verify(dir.path(), &VerifyFilter::all())?.ok());
        match dataset {
            VisionDataset::Metrics => {
                let rows = parangsae_collector::vision::parse_metrics(
                    &source,
                    &Symbol::new("BTCUSDT").map_err(|error| error.to_string())?,
                    ReceivedTs::from_micros(UtcMicros::from_micros(10)),
                )?
                .rows;
                store::upsert_metrics(dir.path(), dataset.as_str(), rows)?;
            }
            VisionDataset::BookDepth => {
                let mut rows = parangsae_collector::vision::parse_book(
                    &source,
                    &Symbol::new("BTCUSDT").map_err(|error| error.to_string())?,
                    ReceivedTs::from_micros(UtcMicros::from_micros(10)),
                )?
                .rows;
                assert!(parangsae_collector::vision::book_row_faults(&mut rows).is_empty());
                store::upsert_book(dir.path(), dataset.as_str(), rows)?;
            }
            _ => unreachable!(),
        }
        let report = run::verify(dir.path(), &VerifyFilter::all())?;
        assert!(
            !report.ok(),
            "header-only {dataset} scope hid injected rows"
        );
        assert!(report
            .fault_lines
            .iter()
            .all(|line| line.starts_with("unexpected parquet row ")));
    }
    Ok(())
}

#[test]
fn daily_fact_same_day_valid_contributors_form_one_union() -> Result<(), Box<dyn std::error::Error>>
{
    for dataset in [VisionDataset::Metrics, VisionDataset::BookDepth] {
        let dir = tempfile::tempdir()?;
        let (date, mut archive) = daily_fact_archive(dataset)?;
        let first = archive.csv.clone();
        let later = match dataset {
            VisionDataset::Metrics => first.replace("00:00:00", "00:05:00"),
            VisionDataset::BookDepth => first.replace("00:06:05", "00:07:05"),
            _ => unreachable!(),
        };
        archive.csv = format!(
            "{}\n{}\n",
            first.trim(),
            later.lines().skip(1).collect::<Vec<_>>().join("\n")
        );
        let filename = archive.file_name.clone();
        ingest(dir.path(), dataset, date, date, &[archive])?;
        let object =
            parangsae_collector::manifest::ManifestLog::open(dir.path())?.active()[0].clone();
        rewrite_verified_archive(dir.path(), &object, object.path.clone(), &first)?;
        rewrite_verified_archive(
            dir.path(),
            &object,
            format!("additional/{filename}"),
            &later,
        )?;
        let path = store::fact_path(dir.path(), dataset.as_str(), "BTCUSDT", date);
        let before = std::fs::read(&path)?;
        let filter = VerifyFilter::parse(
            &[dataset.as_str()],
            Some(&date.to_string()),
            Some(&date.to_string()),
        )?;
        let report = run::verify(dir.path(), &filter)?;
        assert!(
            report.ok(),
            "valid {dataset} contributors were not unioned: {report}; {:?}",
            report.fault_lines
        );
        assert_eq!(report.archives_in_scope, 2);
        assert_eq!(std::fs::read(path)?, before);
    }
    Ok(())
}

#[test]
fn selected_daily_archive_rejects_foreign_calendar_rows_during_verify(
) -> Result<(), Box<dyn std::error::Error>> {
    for dataset in [VisionDataset::Metrics, VisionDataset::BookDepth] {
        let dir = tempfile::tempdir()?;
        let (date, archive) = daily_fact_archive(dataset)?;
        let source = archive
            .csv
            .replace(&date.to_string(), &date.next().to_string());
        ingest(dir.path(), dataset, date, date, &[archive])?;
        let object =
            parangsae_collector::manifest::ManifestLog::open(dir.path())?.active()[0].clone();
        rewrite_verified_archive(dir.path(), &object, object.path.clone(), &source)?;
        let excluded = run::verify(
            dir.path(),
            &VerifyFilter::parse(
                &[dataset.as_str()],
                Some(&date.next().to_string()),
                Some(&date.next().to_string()),
            )?,
        )?;
        assert!(excluded.ok());
        assert_eq!(
            excluded.archives_in_scope, 0,
            "archive admission remains filename-scoped"
        );
        let report = run::verify(
            dir.path(),
            &VerifyFilter::parse(
                &[dataset.as_str()],
                Some(&date.to_string()),
                Some(&date.to_string()),
            )?,
        )?;
        assert!(!report.ok());
        assert!(
            report
                .fault_lines
                .iter()
                .any(|line| line.contains("archive_calendar")),
            "{:?}",
            report.fault_lines
        );
    }
    Ok(())
}

#[test]
fn book_verification_retains_each_valid_level_schema_in_narrow_scope(
) -> Result<(), Box<dyn std::error::Error>> {
    let date = day(2023, 1, 1)?;
    for (source, original_date, schema) in [
        ("book_2023-01-01_one_ts.csv", "2023-01-01", 1),
        ("book_2026-10-20_one_ts.csv", "2026-10-20", 2),
    ] {
        let dir = tempfile::tempdir()?;
        ingest(
            dir.path(),
            VisionDataset::BookDepth,
            date,
            date,
            &[ArchiveFile {
                prefix: prefix(VisionDataset::BookDepth, Cadence::Daily)?,
                file_name: "BTCUSDT-bookDepth-2023-01-01.zip".into(),
                csv: fixture(source)?.replace(original_date, "2023-01-01"),
            }],
        )?;
        assert!(store::load_book(dir.path(), "book-depth", "BTCUSDT", date)?
            .iter()
            .all(|row| row.level_schema == schema));
        let report = run::verify(
            dir.path(),
            &VerifyFilter::parse(&["book-depth"], Some("2023-01-01"), Some("2023-01-01"))?,
        )?;
        assert!(report.ok(), "normalized schema{schema} was lost: {report}");
    }
    Ok(())
}

fn corrupt_one_funding_gap(dir: &Path) -> Result<CivilDay, Box<dyn std::error::Error>> {
    let mut cursor = day(2026, 9, 1)?;
    for _ in 0..30 {
        let mut gaps = store::load_gaps(dir, "funding-rate", "BTCUSDT", cursor)?;
        if !gaps.is_empty() {
            gaps[0].detail.push_str(" corrupted");
            store::write_gaps(dir, "funding-rate", "BTCUSDT", cursor, &gaps)?;
            return Ok(cursor);
        }
        cursor = cursor.next();
    }
    Err("funding fixture stored no gap".into())
}

fn funding_csv(days: &[CivilDay]) -> String {
    let mut csv = String::from("calc_time,funding_interval_hours,last_funding_rate\n");
    for day in days {
        for hour in [0, 8, 16] {
            let millis = day.start_us().micros() / 1_000 + hour * 3_600_000;
            csv.push_str(&format!("{millis},8,0.00010000\n"));
        }
    }
    csv
}

fn funding_archive(days: &[CivilDay]) -> Result<ArchiveFile, Box<dyn std::error::Error>> {
    Ok(ArchiveFile {
        prefix: prefix(VisionDataset::FundingRate, Cadence::Monthly)?,
        file_name: "BTCUSDT-fundingRate-2026-09.zip".to_owned(),
        csv: funding_csv(days),
    })
}

fn legacy_manifest_scope(dir: &Path) -> Result<(), Box<dyn std::error::Error>> {
    let path = dir.join("manifest/objects.jsonl");
    let legacy = std::fs::read_to_string(&path)?
        .lines()
        .map(|line| -> Result<String, serde_json::Error> {
            let mut object: serde_json::Value = serde_json::from_str(line)?;
            object.as_object_mut().unwrap().remove("materialized_days");
            serde_json::to_string(&object)
        })
        .collect::<Result<Vec<_>, _>>()?
        .join("\n");
    std::fs::write(path, format!("{legacy}\n"))?;
    Ok(())
}

fn funding_gap_day_injection_is_detected(legacy: bool) -> Result<(), Box<dyn std::error::Error>> {
    let dir = tempfile::tempdir()?;
    let september1 = day(2026, 9, 1)?;
    let september2 = day(2026, 9, 2)?;
    let september3 = day(2026, 9, 3)?;
    ingest(
        dir.path(),
        VisionDataset::FundingRate,
        september1,
        september2,
        &[funding_archive(&[september1])?],
    )?;
    if legacy {
        legacy_manifest_scope(dir.path())?;
    }
    let filter = VerifyFilter::parse(&["funding-rate"], Some("2026-09-02"), Some("2026-09-02"))?;
    let before = run::verify(dir.path(), &filter)?;
    assert!(before.ok(), "{before}");
    let gaps = store::load_gaps(dir.path(), "funding-rate", "BTCUSDT", september2)?;
    assert!(!gaps.is_empty());
    let mut injected =
        store::load_funding(dir.path(), "funding-rate", "BTCUSDT", september1)?[0].clone();
    injected.raw_calc_time = september2.start_us();
    injected.funding_time = september2.start_us();
    injected.event_ts = EventTs::from_micros(september2.start_us());
    injected.available_ts = AvailableTs::from_micros(september2.start_us());
    store::upsert_funding(dir.path(), "funding-rate", vec![injected.clone()])?;
    assert_eq!(
        store::load_gaps(dir.path(), "funding-rate", "BTCUSDT", september2)?,
        gaps
    );
    for selected in [filter, VerifyFilter::all()] {
        let report = run::verify(dir.path(), &selected)?;
        assert!(
            !report.ok(),
            "injected row on an expected empty day was accepted: {report}"
        );
        assert!(
            report
                .fault_lines
                .iter()
                .any(|line| line == "unexpected funding parquet rows 2026-09-02"),
            "{report}"
        );
    }
    if !legacy {
        injected.raw_calc_time = september3.start_us();
        injected.funding_time = september3.start_us();
        injected.event_ts = EventTs::from_micros(september3.start_us());
        injected.available_ts = AvailableTs::from_micros(september3.start_us());
        store::upsert_funding(dir.path(), "funding-rate", vec![injected])?;
        let outside = run::verify(
            dir.path(),
            &VerifyFilter::parse(&["funding-rate"], Some("2026-09-03"), Some("2026-09-03"))?,
        )?;
        assert!(outside.ok(), "never-requested day was included: {outside}");
    }
    Ok(())
}

#[test]
fn funding_parquet_gap_day_injection_fails_with_recorded_scope(
) -> Result<(), Box<dyn std::error::Error>> {
    funding_gap_day_injection_is_detected(false)
}

#[test]
fn funding_parquet_gap_day_injection_fails_with_legacy_scope(
) -> Result<(), Box<dyn std::error::Error>> {
    funding_gap_day_injection_is_detected(true)
}

fn funding_parquet_change_is_detected(change: &str) -> Result<(), Box<dyn std::error::Error>> {
    let dir = tempfile::tempdir()?;
    let september1 = day(2026, 9, 1)?;
    let mut files = [funding_archive(&[september1])?];
    if change == "extra" {
        files[0].csv.push_str(&format!(
            "{},8,0.00010000\n",
            september1.start_us().micros() / 1_000,
        ));
    }
    ingest(
        dir.path(),
        VisionDataset::FundingRate,
        september1,
        september1,
        &files,
    )?;
    let filter = VerifyFilter::parse(&["funding-rate"], Some("2026-09-01"), Some("2026-09-01"))?;
    let before = run::verify(dir.path(), &filter)?;
    assert!(before.ok(), "{before}");
    let path = store::fact_path(dir.path(), "funding-rate", "BTCUSDT", september1);
    let mut rows = store::load_funding(dir.path(), "funding-rate", "BTCUSDT", september1)?;
    match change {
        "partition" => rows.clear(),
        "row" => {
            rows.remove(0);
        }
        "rate" => rows[0].rate = Ratio::from_ticks(rows[0].rate.ticks() + 1),
        "available" => {
            rows[0].available_ts = AvailableTs::from_micros(UtcMicros::from_micros(
                rows[0].available_ts.micros().micros() + 1,
            ))
        }
        "event" => {
            rows[0].event_ts = EventTs::from_micros(UtcMicros::from_micros(
                rows[0].event_ts.micros().micros() + 1,
            ))
        }
        "schema" => rows[0].schema_version += 1,
        "extra" => {
            let mut extra = rows[0].clone();
            extra.funding_time =
                UtcMicros::from_micros(extra.funding_time.micros() + 14_400_000_000);
            rows.push(extra);
        }
        _ => return Err(format!("unknown funding change {change}").into()),
    }
    std::fs::remove_file(path)?;
    if !rows.is_empty() {
        store::upsert_funding(dir.path(), "funding-rate", rows)?;
    }

    for excluded in [
        VerifyFilter::parse(&["um-kline"], None, None)?,
        VerifyFilter::parse(&["funding-rate"], Some("2026-09-02"), Some("2026-09-02"))?,
    ] {
        let report = run::verify(dir.path(), &excluded)?;
        assert!(report.ok(), "{change} outside filter: {report}");
    }
    for selected in [filter, VerifyFilter::all()] {
        let report = run::verify(dir.path(), &selected)?;
        assert!(!report.ok(), "funding {change} was accepted: {report}");
        let prefix = match change {
            "partition" | "row" => "missing parquet row ",
            "extra" => "unexpected funding parquet rows ",
            _ => "conflict ",
        };
        assert!(
            report
                .fault_lines
                .iter()
                .any(|line| line.starts_with(prefix)),
            "{report}"
        );
    }
    Ok(())
}

#[test]
fn missing_funding_parquet_partition_fails_verify() -> Result<(), Box<dyn std::error::Error>> {
    funding_parquet_change_is_detected("partition")
}

#[test]
fn missing_funding_parquet_row_fails_verify() -> Result<(), Box<dyn std::error::Error>> {
    funding_parquet_change_is_detected("row")
}

#[test]
fn altered_funding_parquet_payload_fails_verify() -> Result<(), Box<dyn std::error::Error>> {
    for change in ["rate", "available", "event", "schema", "extra"] {
        funding_parquet_change_is_detected(change)?;
    }
    Ok(())
}

#[test]
fn funding_parquet_partial_month_scope_unions_and_retains_missing_days(
) -> Result<(), Box<dyn std::error::Error>> {
    let dir = tempfile::tempdir()?;
    let september1 = day(2026, 9, 1)?;
    let september2 = day(2026, 9, 2)?;
    let files = [funding_archive(&[september1, september2])?];
    ingest(
        dir.path(),
        VisionDataset::FundingRate,
        september1,
        september1,
        &files,
    )?;
    let partial = run::verify(dir.path(), &VerifyFilter::all())?;
    assert!(partial.ok(), "{partial}");
    let unmaterialized = run::verify(
        dir.path(),
        &VerifyFilter::parse(&["funding-rate"], Some("2026-09-02"), Some("2026-09-02"))?,
    )?;
    assert!(unmaterialized.ok(), "{unmaterialized}");

    ingest(
        dir.path(),
        VisionDataset::FundingRate,
        september2,
        september2,
        &files,
    )?;
    let extended = run::verify(dir.path(), &VerifyFilter::all())?;
    assert!(extended.ok(), "{extended}");
    std::fs::remove_file(store::fact_path(
        dir.path(),
        "funding-rate",
        "BTCUSDT",
        september1,
    ))?;
    let deleted = run::verify(dir.path(), &VerifyFilter::all())?;
    assert!(!deleted.ok(), "{deleted}");
    assert_eq!(deleted.fault_lines.len(), 3, "{deleted}");
    let intact = run::verify(
        dir.path(),
        &VerifyFilter::parse(&["funding-rate"], Some("2026-09-02"), Some("2026-09-02"))?,
    )?;
    assert!(intact.ok(), "{intact}");
    Ok(())
}

#[test]
fn funding_parquet_legacy_scope_remains_conservative() -> Result<(), Box<dyn std::error::Error>> {
    let dir = tempfile::tempdir()?;
    let september1 = day(2026, 9, 1)?;
    let september2 = day(2026, 9, 2)?;
    let files = [funding_archive(&[september1, september2])?];
    ingest(
        dir.path(),
        VisionDataset::FundingRate,
        september1,
        september1,
        &files,
    )?;
    legacy_manifest_scope(dir.path())?;

    for _ in 0..2 {
        let scoped = run::verify(
            dir.path(),
            &VerifyFilter::parse(&["funding-rate"], Some("2026-09-01"), Some("2026-09-01"))?,
        )?;
        assert!(scoped.ok(), "{scoped}");
        let full = run::verify(dir.path(), &VerifyFilter::all())?;
        assert!(!full.ok(), "unknown legacy scope was narrowed: {full}");
        assert_eq!(full.fault_lines.len(), 3, "{full}");
        ingest(
            dir.path(),
            VisionDataset::FundingRate,
            september1,
            september1,
            &files,
        )?;
    }
    Ok(())
}

fn conflict(open_us: i64) -> String {
    let day = day_of(UtcMicros::from_micros(open_us)).expect("open time has a UTC day");
    format!("conflict um-kline/BTCUSDT/{day} {open_us}")
}

fn missing(open_us: i64) -> String {
    let day = day_of(UtcMicros::from_micros(open_us)).expect("open time has a UTC day");
    format!("missing parquet row um-kline/BTCUSDT/{day} {open_us}")
}

#[test]
fn kline_archive_calendar_mismatch_cannot_hide_extra_stored_rows(
) -> Result<(), Box<dyn std::error::Error>> {
    let june1 = day(2021, 6, 1)?;
    for (cadence, file_name, misplaced_day) in [
        (Cadence::Monthly, "BTCUSDT-1m-2021-06.zip", day(2021, 7, 1)?),
        (
            Cadence::Daily,
            "BTCUSDT-1m-2021-06-01.zip",
            day(2021, 6, 2)?,
        ),
    ] {
        let dir = tempfile::tempdir()?;
        ingest(
            dir.path(),
            VisionDataset::UmKline,
            june1,
            june1,
            &[ArchiveFile {
                prefix: prefix(VisionDataset::UmKline, cadence)?,
                file_name: file_name.to_owned(),
                csv: day_csv(june1, 1),
            }],
        )?;
        let mut manifest = parangsae_collector::manifest::ManifestLog::open(dir.path())?;
        let mut object = manifest.active()[0].clone();
        let previous = object.sha256;
        let bytes = zip_csv("rows.csv", &day_csv(misplaced_day, 1))?;
        let raw = dir.path().join("raw").join(&object.path);
        std::fs::write(&raw, &bytes)?;
        std::fs::write(
            PathBuf::from(format!("{}.CHECKSUM", raw.display())),
            checksum_bytes(file_name, &bytes),
        )?;
        object.sha256 = sha256_bytes(&bytes);
        object.size_bytes = bytes.len() as u64;
        object.materialized_days = Some(std::collections::BTreeSet::from([misplaced_day]));
        manifest.record_stored(object, Some(previous))?;
        let original = store::load_klines(dir.path(), "um-kline", "BTCUSDT", june1)?[0].clone();
        let mut injected = Vec::new();
        for minute in [0, 1] {
            let mut row = original.clone();
            row.open_time =
                UtcMicros::from_micros(misplaced_day.start_us().micros() + minute * 60_000_000);
            row.close_time = UtcMicros::from_micros(row.open_time.micros() + 59_999_000);
            row.event_ts = EventTs::from_micros(row.open_time);
            row.available_ts =
                AvailableTs::from_micros(UtcMicros::from_micros(row.close_time.micros() + 1_000));
            injected.push(row);
        }
        store::upsert_klines(dir.path(), "um-kline", injected)?;
        let report = run::verify(dir.path(), &VerifyFilter::all())?;
        assert!(
            !report.ok(),
            "misdated source hid an extra stored row: {report}"
        );
        assert!(
            report
                .fault_lines
                .iter()
                .any(|line| line.contains("archive_calendar")),
            "{report}"
        );
        assert!(
            report.partition_loads.is_empty(),
            "invalid source reached the partition cache"
        );
    }
    Ok(())
}

#[test]
fn kline_archive_calendar_mismatch_fails_before_parquet_write(
) -> Result<(), Box<dyn std::error::Error>> {
    let june1 = day(2021, 6, 1)?;
    for (cadence, file_name, misplaced_day) in [
        (Cadence::Monthly, "BTCUSDT-1m-2021-06.zip", day(2021, 7, 1)?),
        (
            Cadence::Daily,
            "BTCUSDT-1m-2021-06-01.zip",
            day(2021, 6, 2)?,
        ),
    ] {
        let dir = tempfile::tempdir()?;
        let result = ingest(
            dir.path(),
            VisionDataset::UmKline,
            june1,
            misplaced_day,
            &[ArchiveFile {
                prefix: prefix(VisionDataset::UmKline, cadence)?,
                file_name: file_name.to_owned(),
                csv: day_csv(misplaced_day, 1),
            }],
        );
        assert!(result.is_err(), "misdated source wrote Parquet");
        assert!(result.unwrap_err().to_string().contains("archive_calendar"));
        assert!(!store::fact_path(dir.path(), "um-kline", "BTCUSDT", misplaced_day).exists());
        assert!(
            parangsae_collector::manifest::ManifestLog::open(dir.path())?
                .active()
                .is_empty()
        );
    }
    Ok(())
}

#[test]
fn extra_stored_kline_minute_fails_verify() -> Result<(), Box<dyn std::error::Error>> {
    for dataset in [
        VisionDataset::UmKline,
        VisionDataset::SpotKline,
        VisionDataset::MarkPriceKline,
        VisionDataset::IndexPriceKline,
        VisionDataset::PremiumIndexKline,
    ] {
        let dir = tempfile::tempdir()?;
        let june1 = day(2021, 6, 1)?;
        ingest(
            dir.path(),
            dataset,
            june1,
            june1,
            &[ArchiveFile {
                prefix: prefix(dataset, Cadence::Daily)?,
                file_name: "BTCUSDT-1m-2021-06-01.zip".to_owned(),
                csv: day_csv(june1, MINUTES_PER_DAY - 1),
            }],
        )?;
        let baseline = run::verify(dir.path(), &VerifyFilter::all())?;
        assert!(baseline.fault_lines.is_empty(), "{baseline}");
        assert_eq!(baseline.summary.gaps, 1, "{baseline}");
        let mut extra =
            store::load_klines(dir.path(), dataset.as_str(), "BTCUSDT", june1)?[0].clone();
        extra.open_time =
            UtcMicros::from_micros(june1.start_us().micros() + (MINUTES_PER_DAY - 1) * 60_000_000);
        extra.close_time = UtcMicros::from_micros(extra.open_time.micros() + 59_999_000);
        extra.event_ts = EventTs::from_micros(extra.open_time);
        extra.available_ts =
            AvailableTs::from_micros(UtcMicros::from_micros(extra.close_time.micros() + 1_000));
        store::upsert_klines(dir.path(), dataset.as_str(), vec![extra.clone()])?;
        let report = run::verify(dir.path(), &VerifyFilter::all())?;
        assert!(!report.ok(), "extra stored minute was accepted: {report}");
        assert_eq!(report.summary.gaps, 0, "{report}");
        assert_eq!(
            report.fault_lines,
            [format!(
                "unexpected parquet row {dataset}/BTCUSDT/2021-06-01 {}",
                extra.open_time.micros()
            )]
        );
    }
    Ok(())
}

#[test]
fn duplicate_stored_kline_keys_fail_verify() -> Result<(), Box<dyn std::error::Error>> {
    for conflicting in [false, true] {
        let dir = tempfile::tempdir()?;
        let june1 = day(2021, 6, 1)?;
        ingest(
            dir.path(),
            VisionDataset::UmKline,
            june1,
            june1,
            &[ArchiveFile {
                prefix: prefix(VisionDataset::UmKline, Cadence::Daily)?,
                file_name: "BTCUSDT-1m-2021-06-01.zip".to_owned(),
                csv: day_csv(june1, 1),
            }],
        )?;
        let path = store::fact_path(dir.path(), "um-kline", "BTCUSDT", june1);
        let builder = ParquetRecordBatchReaderBuilder::try_new(std::fs::File::open(&path)?)?;
        let schema = builder.schema().clone();
        let batches = builder.build()?.collect::<Result<Vec<_>, _>>()?;
        let mut columns = batches[0].columns().to_vec();
        if conflicting {
            let index = schema.index_of("open_ticks")?;
            columns[index] =
                std::sync::Arc::new(arrow_array::Int64Array::from(vec![1_000_000_001]));
        }
        let duplicate = arrow_array::RecordBatch::try_new(schema.clone(), columns)?;
        let mut writer = ArrowWriter::try_new(std::fs::File::create(&path)?, schema, None)?;
        writer.write(&batches[0])?;
        writer.write(&duplicate)?;
        writer.close()?;
        assert_eq!(
            store::load_klines(dir.path(), "um-kline", "BTCUSDT", june1)?.len(),
            2
        );
        let report = run::verify(dir.path(), &VerifyFilter::all())?;
        assert!(!report.ok(), "duplicate stored key was accepted: {report}");
        assert_eq!(
            report.fault_lines,
            [format!(
                "duplicate parquet key um-kline/BTCUSDT/2021-06-01 {}",
                june1.start_us().micros()
            )]
        );
    }
    Ok(())
}

#[test]
fn kline_source_union_accepts_overlap_raw_duplicates_and_schema_equivalence(
) -> Result<(), Box<dyn std::error::Error>> {
    const HEADER: &str = "open_time,open,high,low,close,volume,close_time,quote_volume,count,taker_buy_volume,taker_buy_quote_volume,ignore\n";
    let june1 = day(2021, 6, 1)?;
    for daily_first in [false, true] {
        let dir = tempfile::tempdir()?;
        let first = day_csv(june1, 1);
        let monthly = ArchiveFile {
            prefix: prefix(VisionDataset::UmKline, Cadence::Monthly)?,
            file_name: "BTCUSDT-1m-2021-06.zip".to_owned(),
            csv: format!("{first}{first}"),
        };
        let daily = ArchiveFile {
            prefix: prefix(VisionDataset::UmKline, Cadence::Daily)?,
            file_name: "BTCUSDT-1m-2021-06-01.zip".to_owned(),
            csv: format!("{HEADER}{}", day_csv(june1, MINUTES_PER_DAY)),
        };
        let archives = if daily_first {
            [daily, monthly]
        } else {
            [monthly, daily]
        };
        for archive in &archives {
            ingest(
                dir.path(),
                VisionDataset::UmKline,
                june1,
                june1,
                std::slice::from_ref(archive),
            )?;
        }
        let path = store::fact_path(dir.path(), "um-kline", "BTCUSDT", june1);
        let bytes = std::fs::read(&path)?;
        let report = run::verify(dir.path(), &VerifyFilter::all())?;
        assert!(report.ok(), "{report}");
        assert_eq!(report.partition_loads, ["um-kline/BTCUSDT/2021-06-01"]);
        let rows = store::load_klines(dir.path(), "um-kline", "BTCUSDT", june1)?;
        assert_eq!(rows.len(), MINUTES_PER_DAY as usize);
        assert_eq!(rows[0].schema_version, if daily_first { 2 } else { 1 });
        assert_eq!(
            std::fs::read(path)?,
            bytes,
            "verify changed stored provenance"
        );
    }
    Ok(())
}

#[test]
fn kline_set_verification_keeps_partial_month_and_filter_exclusions(
) -> Result<(), Box<dyn std::error::Error>> {
    let dir = tempfile::tempdir()?;
    let june1 = day(2021, 6, 1)?;
    let june2 = day(2021, 6, 2)?;
    ingest(
        dir.path(),
        VisionDataset::UmKline,
        june1,
        june1,
        &[ArchiveFile {
            prefix: prefix(VisionDataset::UmKline, Cadence::Monthly)?,
            file_name: "BTCUSDT-1m-2021-06.zip".to_owned(),
            csv: format!("{}{}", day_csv(june1, MINUTES_PER_DAY), day_csv(june2, 1)),
        }],
    )?;
    let mut outside = store::load_klines(dir.path(), "um-kline", "BTCUSDT", june1)?[0].clone();
    let shift = june2.start_us().micros() - june1.start_us().micros();
    outside.open_time = UtcMicros::from_micros(outside.open_time.micros() + shift + 60_000_000);
    outside.close_time = UtcMicros::from_micros(outside.close_time.micros() + shift + 60_000_000);
    store::upsert_klines(dir.path(), "um-kline", vec![outside])?;
    for filter in [
        VerifyFilter::all(),
        VerifyFilter::parse(&["um-kline"], Some("2021-06-02"), Some("2021-06-02"))?,
        VerifyFilter::parse(&["spot-kline"], None, None)?,
    ] {
        let report = run::verify(dir.path(), &filter)?;
        assert!(
            report.ok(),
            "excluded date or dataset was checked: {report}"
        );
        assert!(!report
            .partition_loads
            .iter()
            .any(|path| path.ends_with("2021-06-02")));
    }
    Ok(())
}

#[test]
fn legacy_kline_scope_checks_extra_rows_on_raw_empty_days() -> Result<(), Box<dyn std::error::Error>>
{
    let dir = tempfile::tempdir()?;
    let june1 = day(2021, 6, 1)?;
    let june2 = day(2021, 6, 2)?;
    ingest(
        dir.path(),
        VisionDataset::UmKline,
        june1,
        june1,
        &[ArchiveFile {
            prefix: prefix(VisionDataset::UmKline, Cadence::Monthly)?,
            file_name: "BTCUSDT-1m-2021-06.zip".to_owned(),
            csv: day_csv(june1, MINUTES_PER_DAY),
        }],
    )?;
    legacy_manifest_scope(dir.path())?;
    let mut extra = store::load_klines(dir.path(), "um-kline", "BTCUSDT", june1)?[0].clone();
    extra.open_time = june2.start_us();
    extra.close_time = UtcMicros::from_micros(june2.start_us().micros() + 59_999_000);
    extra.event_ts = EventTs::from_micros(extra.open_time);
    extra.available_ts =
        AvailableTs::from_micros(UtcMicros::from_micros(extra.close_time.micros() + 1_000));
    store::upsert_klines(dir.path(), "um-kline", vec![extra])?;
    for filter in [
        VerifyFilter::all(),
        VerifyFilter::parse(&["um-kline"], Some("2021-06-02"), Some("2021-06-02"))?,
    ] {
        let report = run::verify(dir.path(), &filter)?;
        assert!(
            !report.ok(),
            "extra row on a legacy raw-empty day was accepted: {report}"
        );
        assert_eq!(report.summary.gaps, 0, "{report}");
        assert_eq!(
            report.fault_lines,
            [format!(
                "unexpected parquet row um-kline/BTCUSDT/2021-06-02 {}",
                june2.start_us().micros()
            )]
        );
    }
    Ok(())
}

fn scope_contains(report: &VerifyReport, phrase: &str) {
    let text = report.to_string();
    assert!(
        text.contains(phrase),
        "scope phrase {phrase:?} missing from {text}"
    );
}

#[test]
fn headed_and_headerless_archives_ingest_and_verify_as_the_same_market_facts(
) -> Result<(), Box<dyn std::error::Error>> {
    const HEADER: &str = "open_time,open,high,low,close,volume,close_time,quote_volume,count,taker_buy_volume,taker_buy_quote_volume,ignore\n";
    let june1 = day(2021, 6, 1)?;
    let bare = day_csv(june1, MINUTES_PER_DAY);
    let headed = format!("{HEADER}{bare}");
    for (monthly_csv, daily_csv, first_schema) in [(&bare, &headed, 1), (&headed, &bare, 2)] {
        let dir = tempfile::tempdir()?;
        let monthly = [ArchiveFile {
            prefix: prefix(VisionDataset::UmKline, Cadence::Monthly)?,
            file_name: "BTCUSDT-1m-2021-06.zip".to_owned(),
            csv: monthly_csv.clone(),
        }];
        let mut daily = [ArchiveFile {
            prefix: prefix(VisionDataset::UmKline, Cadence::Daily)?,
            file_name: "BTCUSDT-1m-2021-06-01.zip".to_owned(),
            csv: daily_csv.clone(),
        }];
        ingest(dir.path(), VisionDataset::UmKline, june1, june1, &monthly)?;
        let path = store::fact_path(dir.path(), "um-kline", "BTCUSDT", june1);
        let original = std::fs::read(&path)?;
        ingest(dir.path(), VisionDataset::UmKline, june1, june1, &daily)?;
        let report = run::verify(dir.path(), &VerifyFilter::all())?;
        assert!(report.ok(), "{report}");
        assert_eq!(report.summary.archives, 2);
        assert_eq!(std::fs::read(&path)?, original, "stored provenance changed");
        let stored = store::load_klines(dir.path(), "um-kline", "BTCUSDT", june1)?;
        assert_eq!(stored[0].schema_version, first_schema);
        let manifest = parangsae_collector::manifest::ManifestLog::open(dir.path())?;
        let mut source_schemas: Vec<_> =
            manifest.active().iter().map(|o| o.schema_version).collect();
        source_schemas.sort_unstable();
        assert_eq!(source_schemas, [1, 2]);

        daily[0].csv = daily_csv.replacen(",10,10,10,10,", ",11,11,11,11,", 1);
        let changed = ingest(dir.path(), VisionDataset::UmKline, june1, june1, &daily);
        assert!(changed.unwrap_err().to_string().contains("conflicts=1"));
        assert!(!run::verify(dir.path(), &VerifyFilter::all())?.ok());
        assert_eq!(
            std::fs::read(&path)?,
            original,
            "conflict overwrote stored facts"
        );
    }
    Ok(())
}

#[test]
fn dataset_filter_skips_other_datasets_and_still_fails_the_selected_one(
) -> Result<(), Box<dyn std::error::Error>> {
    let dir = tempfile::tempdir()?;
    let june1 = day(2021, 6, 1)?;
    let september = day(2026, 9, 1)?;
    ingest(
        dir.path(),
        VisionDataset::UmKline,
        june1,
        june1,
        &[ArchiveFile {
            prefix: prefix(VisionDataset::UmKline, Cadence::Daily)?,
            file_name: "BTCUSDT-1m-2021-06-01.zip".to_owned(),
            csv: fixture("um_kline_2021-06-01_headerless.csv")?,
        }],
    )?;
    ingest(
        dir.path(),
        VisionDataset::FundingRate,
        september,
        day(2026, 9, 30)?,
        &[ArchiveFile {
            prefix: prefix(VisionDataset::FundingRate, Cadence::Monthly)?,
            file_name: "BTCUSDT-fundingRate-2026-09.zip".to_owned(),
            csv: fixture("funding_2026-09-01.csv")?,
        }],
    )?;
    let open_us = june1.start_us().micros();
    corrupt_open(dir.path(), "um-kline", june1, open_us)?;
    let gap_day = corrupt_one_funding_gap(dir.path())?;

    let funding = run::verify(
        dir.path(),
        &VerifyFilter::parse(&["funding-rate"], None, None)?,
    )?;
    assert!(
        funding
            .fault_lines
            .iter()
            .all(|line| !line.starts_with("conflict ")),
        "um partition was checked: {}",
        funding.fault_lines.join("; ")
    );
    assert!(
        funding
            .fault_lines
            .iter()
            .any(|line| line == &format!("funding_slot gap mismatch {gap_day}")),
        "funding check inside the filter was skipped: {}",
        funding.fault_lines.join("; ")
    );
    assert_eq!(funding.summary.archives, 1, "{funding}");
    assert_eq!(funding.archives_in_scope, 1);
    assert_eq!(funding.archives_total, 2);
    assert_eq!(funding.datasets_label, "funding-rate");
    scope_contains(
        &funding,
        "datasets=funding-rate, days=all, archives=1/2 in scope",
    );
    let by_alias = run::verify(
        dir.path(),
        &VerifyFilter::parse(&["fundingRate"], None, None)?,
    )?;
    assert_eq!(by_alias.fault_lines, funding.fault_lines);
    assert_eq!(by_alias.summary.archives, funding.summary.archives);

    let um = run::verify(dir.path(), &VerifyFilter::parse(&["um-kline"], None, None)?)?;
    assert_eq!(um.fault_lines, vec![conflict(open_us)]);
    assert!(um
        .fault_lines
        .iter()
        .all(|line| !line.contains("funding_slot")));
    assert!(!um.ok());
    let by_folder = run::verify(dir.path(), &VerifyFilter::parse(&["klines"], None, None)?)?;
    assert_eq!(by_folder.fault_lines, um.fault_lines);
    Ok(())
}

#[test]
fn date_filter_compares_only_that_days_rows_and_still_fails_inside_the_range(
) -> Result<(), Box<dyn std::error::Error>> {
    let dir = tempfile::tempdir()?;
    let june1 = day(2021, 6, 1)?;
    let june2 = day(2021, 6, 2)?;
    let mut monthly = fixture("um_kline_2021-06-01_headerless.csv")?;
    if !monthly.ends_with('\n') {
        monthly.push('\n');
    }
    monthly.push_str(&day_csv(june2, 1));
    ingest(
        dir.path(),
        VisionDataset::UmKline,
        june1,
        june2,
        &[
            ArchiveFile {
                prefix: prefix(VisionDataset::UmKline, Cadence::Monthly)?,
                file_name: "BTCUSDT-1m-2021-06.zip".to_owned(),
                csv: monthly,
            },
            ArchiveFile {
                prefix: prefix(VisionDataset::UmKline, Cadence::Daily)?,
                file_name: "BTCUSDT-1m-2021-06-01.zip".to_owned(),
                csv: fixture("um_kline_2021-06-01_headerless.csv")?,
            },
        ],
    )?;
    let june1_open = june1.start_us().micros();
    let june2_open = june2.start_us().micros();
    corrupt_open(dir.path(), "um-kline", june1, june1_open)?;
    corrupt_open(dir.path(), "um-kline", june2, june2_open)?;

    let full = run::verify(dir.path(), &VerifyFilter::all())?;
    let full_lines = vec![
        conflict(june1_open),
        conflict(june2_open),
        conflict(june1_open),
    ];
    assert_eq!(full.fault_lines, full_lines, "{full}");
    assert_eq!(full.summary.faults, full_lines.len() as u64);
    assert_eq!(full.summary.conflicts, 0);
    assert_eq!(
        full.summary.first_fault.as_deref(),
        Some(full_lines[0].as_str())
    );
    assert_eq!(full.datasets_label, "all");
    assert_eq!(full.days_label, "all");
    assert_eq!(full.archives_in_scope, 2);
    assert_eq!(full.archives_total, 2);
    scope_contains(&full, "datasets=all, days=all, archives=2/2 in scope");

    let june1_only = run::verify(
        dir.path(),
        &VerifyFilter::parse(&[] as &[&str], Some("2021-06-01"), Some("2021-06-01"))?,
    )?;
    assert_eq!(
        june1_only.fault_lines,
        vec![conflict(june1_open), conflict(june1_open)],
        "in-range partition was not checked: {june1_only}"
    );
    assert!(june1_only
        .fault_lines
        .iter()
        .all(|line| line != &conflict(june2_open)));
    assert_eq!(june1_only.days_label, "2021-06-01..2021-06-01");
    assert_eq!(june1_only.archives_in_scope, 2);
    scope_contains(
        &june1_only,
        "datasets=all, days=2021-06-01..2021-06-01, archives=2/2 in scope",
    );

    let june2_only = run::verify(
        dir.path(),
        &VerifyFilter::parse(&[] as &[&str], Some("2021-06-02"), Some("2021-06-02"))?,
    )?;
    assert_eq!(
        june2_only.fault_lines,
        vec![conflict(june2_open)],
        "in-range monthly row was not checked: {june2_only}"
    );
    assert_eq!(june2_only.archives_in_scope, 1);
    assert_eq!(june2_only.archives_total, 2);

    let from_only = run::verify(
        dir.path(),
        &VerifyFilter::parse(&[] as &[&str], Some("2021-06-02"), None)?,
    )?;
    assert_eq!(from_only.fault_lines, vec![conflict(june2_open)]);
    assert_eq!(from_only.days_label, "2021-06-02..");

    let to_only = run::verify(
        dir.path(),
        &VerifyFilter::parse(&[] as &[&str], None, Some("2021-06-01"))?,
    )?;
    assert_eq!(
        to_only.fault_lines,
        vec![conflict(june1_open), conflict(june1_open)]
    );
    assert_eq!(to_only.days_label, "..2021-06-01");
    Ok(())
}

#[test]
fn partial_month_verify_checks_only_materialized_days_and_still_detects_deletion(
) -> Result<(), Box<dyn std::error::Error>> {
    let dir = tempfile::tempdir()?;
    let june1 = day(2021, 6, 1)?;
    let june2 = day(2021, 6, 2)?;
    let files = [ArchiveFile {
        prefix: prefix(VisionDataset::UmKline, Cadence::Monthly)?,
        file_name: "BTCUSDT-1m-2021-06.zip".to_owned(),
        csv: format!(
            "{}{}",
            day_csv(june1, MINUTES_PER_DAY),
            day_csv(june2, MINUTES_PER_DAY)
        ),
    }];
    ingest(dir.path(), VisionDataset::UmKline, june1, june1, &files)?;

    let scoped = VerifyFilter::parse(&["um-kline"], Some("2021-06-01"), Some("2021-06-01"))?;
    let control = run::verify(dir.path(), &scoped)?;
    assert!(control.ok(), "{control}");
    let full = run::verify(dir.path(), &VerifyFilter::all())?;
    assert!(
        full.ok(),
        "never-ingested June 2 is not deleted data: {full}"
    );
    assert_eq!(full.partition_loads, ["um-kline/BTCUSDT/2021-06-01"]);

    std::fs::remove_file(store::fact_path(dir.path(), "um-kline", "BTCUSDT", june1))?;
    let expected: Vec<String> = (0..MINUTES_PER_DAY)
        .map(|minute| missing(june1.start_us().micros() + minute * 60_000_000))
        .collect();
    for filter in [&scoped, &VerifyFilter::all()] {
        let deleted = run::verify(dir.path(), filter)?;
        assert!(!deleted.ok(), "{deleted}");
        assert_eq!(deleted.fault_lines, expected);
    }
    Ok(())
}

#[test]
fn partial_month_repeated_and_overlapping_ingests_preserve_coverage(
) -> Result<(), Box<dyn std::error::Error>> {
    let dir = tempfile::tempdir()?;
    let june1 = day(2021, 6, 1)?;
    let june2 = day(2021, 6, 2)?;
    let june3 = day(2021, 6, 3)?;
    let june4 = day(2021, 6, 4)?;
    let files = [ArchiveFile {
        prefix: prefix(VisionDataset::UmKline, Cadence::Monthly)?,
        file_name: "BTCUSDT-1m-2021-06.zip".to_owned(),
        csv: [june1, june2, june3, june4]
            .into_iter()
            .map(|day| day_csv(day, MINUTES_PER_DAY))
            .collect(),
    }];
    for (from, to) in [(june1, june1), (june3, june4), (june3, june4)] {
        ingest(dir.path(), VisionDataset::UmKline, from, to, &files)?;
    }
    let disjoint = run::verify(dir.path(), &VerifyFilter::all())?;
    assert!(disjoint.ok(), "{disjoint}");
    assert_eq!(
        disjoint.partition_loads,
        [
            "um-kline/BTCUSDT/2021-06-01",
            "um-kline/BTCUSDT/2021-06-03",
            "um-kline/BTCUSDT/2021-06-04",
        ]
    );

    ingest(dir.path(), VisionDataset::UmKline, june2, june3, &files)?;
    let overlapping = run::verify(dir.path(), &VerifyFilter::all())?;
    assert!(overlapping.ok(), "{overlapping}");
    assert_eq!(overlapping.partition_loads.len(), 4);

    corrupt_open(dir.path(), "um-kline", june1, june1.start_us().micros())?;
    std::fs::remove_file(store::fact_path(dir.path(), "um-kline", "BTCUSDT", june3))?;
    let damaged = run::verify(dir.path(), &VerifyFilter::all())?;
    let mut expected = vec![conflict(june1.start_us().micros())];
    expected.extend(
        (0..MINUTES_PER_DAY).map(|minute| missing(june3.start_us().micros() + minute * 60_000_000)),
    );
    assert_eq!(damaged.fault_lines, expected);
    assert!(!damaged.ok());
    Ok(())
}

#[test]
fn partial_month_conflicting_ingest_does_not_hide_its_failed_partition(
) -> Result<(), Box<dyn std::error::Error>> {
    let dir = tempfile::tempdir()?;
    let june1 = day(2021, 6, 1)?;
    let june2 = day(2021, 6, 2)?;
    ingest(
        dir.path(),
        VisionDataset::UmKline,
        june2,
        june2,
        &[ArchiveFile {
            prefix: prefix(VisionDataset::UmKline, Cadence::Daily)?,
            file_name: "BTCUSDT-1m-2021-06-02.zip".to_owned(),
            csv: day_csv(june2, 1).replace(",10,10,10,10,", ",20,20,20,20,"),
        }],
    )?;
    let failed = ingest(
        dir.path(),
        VisionDataset::UmKline,
        june1,
        june2,
        &[ArchiveFile {
            prefix: prefix(VisionDataset::UmKline, Cadence::Monthly)?,
            file_name: "BTCUSDT-1m-2021-06.zip".to_owned(),
            csv: format!("{}{}", day_csv(june1, 1), day_csv(june2, 1)),
        }],
    );
    assert!(failed.unwrap_err().to_string().contains("conflicts=1"));
    let verified = run::verify(dir.path(), &VerifyFilter::all())?;
    assert_eq!(verified.fault_lines, [conflict(june2.start_us().micros())]);
    assert!(!verified.ok());
    Ok(())
}

#[test]
fn partial_month_interrupted_write_remains_in_the_verification_scope(
) -> Result<(), Box<dyn std::error::Error>> {
    let dir = tempfile::tempdir()?;
    let june1 = day(2021, 6, 1)?;
    let june2 = day(2021, 6, 2)?;
    let blocked = store::fact_path(dir.path(), "um-kline", "BTCUSDT", june2);
    std::fs::create_dir_all(&blocked)?;
    let failed = ingest(
        dir.path(),
        VisionDataset::UmKline,
        june1,
        june2,
        &[ArchiveFile {
            prefix: prefix(VisionDataset::UmKline, Cadence::Monthly)?,
            file_name: "BTCUSDT-1m-2021-06.zip".to_owned(),
            csv: format!("{}{}", day_csv(june1, 1), day_csv(june2, 1)),
        }],
    );
    assert!(failed.is_err());
    std::fs::remove_dir_all(blocked)?;
    let verified = run::verify(dir.path(), &VerifyFilter::all())?;
    assert_eq!(verified.fault_lines, [missing(june2.start_us().micros())]);
    assert!(!verified.ok());
    Ok(())
}

#[test]
fn partial_month_legacy_manifest_does_not_infer_coverage_from_remaining_files(
) -> Result<(), Box<dyn std::error::Error>> {
    let dir = tempfile::tempdir()?;
    let june1 = day(2021, 6, 1)?;
    let june2 = day(2021, 6, 2)?;
    let files = [ArchiveFile {
        prefix: prefix(VisionDataset::UmKline, Cadence::Monthly)?,
        file_name: "BTCUSDT-1m-2021-06.zip".to_owned(),
        csv: format!("{}{}", day_csv(june1, 1), day_csv(june2, 1)),
    }];
    ingest(dir.path(), VisionDataset::UmKline, june1, june1, &files)?;
    let path = dir.path().join("manifest/objects.jsonl");
    let legacy = std::fs::read_to_string(&path)?
        .lines()
        .map(|line| -> Result<String, serde_json::Error> {
            let mut object: serde_json::Value = serde_json::from_str(line)?;
            object.as_object_mut().unwrap().remove("materialized_days");
            serde_json::to_string(&object)
        })
        .collect::<Result<Vec<_>, _>>()?
        .join("\n");
    std::fs::write(&path, format!("{legacy}\n"))?;
    std::fs::remove_file(store::fact_path(dir.path(), "um-kline", "BTCUSDT", june1))?;
    let deleted = run::verify(dir.path(), &VerifyFilter::all())?;
    assert_eq!(deleted.fault_lines.len(), 2);
    assert!(deleted
        .fault_lines
        .contains(&missing(june1.start_us().micros())));

    ingest(dir.path(), VisionDataset::UmKline, june1, june1, &files)?;
    let legacy = run::verify(dir.path(), &VerifyFilter::all())?;
    assert_eq!(legacy.fault_lines, [missing(june2.start_us().micros())]);
    assert!(!legacy.ok());
    Ok(())
}

#[test]
fn missing_in_scope_kline_partition_fails_verify() -> Result<(), Box<dyn std::error::Error>> {
    let dir = tempfile::tempdir()?;
    let june1 = day(2021, 6, 1)?;
    ingest(
        dir.path(),
        VisionDataset::UmKline,
        june1,
        june1,
        &[ArchiveFile {
            prefix: prefix(VisionDataset::UmKline, Cadence::Daily)?,
            file_name: "BTCUSDT-1m-2021-06-01.zip".to_owned(),
            csv: day_csv(june1, MINUTES_PER_DAY),
        }],
    )?;
    let filter = VerifyFilter::parse(&["um-kline"], Some("2021-06-01"), Some("2021-06-01"))?;
    let before = run::verify(dir.path(), &filter)?;
    assert!(before.ok(), "{before}");
    assert!(before.fault_lines.is_empty(), "{before}");

    std::fs::remove_file(store::fact_path(dir.path(), "um-kline", "BTCUSDT", june1))?;

    let report = run::verify(dir.path(), &filter)?;
    let expected: Vec<String> = (0..MINUTES_PER_DAY)
        .map(|minute| missing(june1.start_us().micros() + minute * 60_000_000))
        .collect();
    assert!(!report.ok(), "{report}");
    assert_eq!(report.fault_lines, expected);
    assert_eq!(report.summary.faults, MINUTES_PER_DAY as u64);
    assert_eq!(
        report.summary.first_fault.as_deref(),
        Some(expected[0].as_str())
    );

    let output = Command::new(collect_bin())
        .args(["verify", "--data-dir"])
        .arg(dir.path())
        .output()?;
    assert_eq!(output.status.code(), Some(1));
    let stdout = String::from_utf8(output.stdout)?;
    assert!(stdout.contains("faults=1440"), "{stdout}");
    assert!(stdout.contains(&expected[0]), "{stdout}");
    Ok(())
}

#[test]
fn each_fact_partition_loads_once() -> Result<(), Box<dyn std::error::Error>> {
    let dir = tempfile::tempdir()?;
    let days = [day(2021, 6, 1)?, day(2021, 6, 2)?, day(2021, 6, 3)?];
    let mut monthly = String::new();
    let mut files = vec![ArchiveFile {
        prefix: prefix(VisionDataset::UmKline, Cadence::Monthly)?,
        file_name: "BTCUSDT-1m-2021-06.zip".to_owned(),
        csv: String::new(),
    }];
    for civil in days {
        let csv = day_csv(civil, MINUTES_PER_DAY);
        monthly.push_str(&csv);
        files.push(ArchiveFile {
            prefix: prefix(VisionDataset::UmKline, Cadence::Daily)?,
            file_name: format!("BTCUSDT-1m-{civil}.zip"),
            csv,
        });
    }
    files[0].csv = monthly;
    ingest(dir.path(), VisionDataset::UmKline, days[0], days[2], &files)?;
    let report = run::verify(dir.path(), &VerifyFilter::all())?;
    assert!(report.ok(), "{report}");
    assert_eq!(report.summary.archives, 4, "{report}");
    let mut loads = report.partition_loads.clone();
    loads.sort();
    let expected: Vec<String> = days
        .iter()
        .map(|civil| format!("um-kline/BTCUSDT/{civil}"))
        .collect();
    assert_eq!(loads, expected, "partitions were reloaded: {loads:?}");
    Ok(())
}

#[test]
fn unknown_dataset_and_reversed_range_are_usage_errors() -> Result<(), Box<dyn std::error::Error>> {
    match VerifyFilter::parse(&["not-a-dataset"], None, None) {
        Err(err) => {
            let text = err.to_string();
            assert!(text.contains("unknown dataset not-a-dataset"), "{text}");
        }
        Ok(filter) => {
            return Err(format!("unknown dataset was accepted: {filter:?}").into());
        }
    }
    match VerifyFilter::parse(&[] as &[&str], Some("2021-06-02"), Some("2021-06-01")) {
        Err(err) => {
            let text = err.to_string();
            assert!(text.contains("reversed"), "{text}");
        }
        Ok(filter) => {
            return Err(format!("reversed range was accepted: {filter:?}").into());
        }
    }
    match VerifyFilter::parse(&[] as &[&str], Some("2021-13-01"), None) {
        Err(err) => assert!(err.to_string().contains("bad date"), "{}", err),
        Ok(filter) => return Err(format!("bad date was accepted: {filter:?}").into()),
    }
    let all = VerifyFilter::parse(&["all"], None, None)?;
    assert_eq!(all, VerifyFilter::all());
    match VerifyFilter::parse(&["all", "funding-rate"], None, None) {
        Err(err) => assert!(err.to_string().contains("all"), "{err}"),
        Ok(filter) => return Err(format!("mixed all was accepted: {filter:?}").into()),
    }
    Ok(())
}

#[test]
fn cli_unknown_dataset_and_reversed_range_exit_2() -> Result<(), Box<dyn std::error::Error>> {
    let dir = tempfile::tempdir()?;
    let path = dir.path().to_str().ok_or("data dir is not utf-8")?;
    let bin = collect_bin();
    let unknown = Command::new(bin)
        .args(["verify", "--data-dir", path, "--dataset", "not-a-dataset"])
        .output()?;
    assert_usage(&unknown, "unknown dataset not-a-dataset")?;
    let reversed = Command::new(bin)
        .args([
            "verify",
            "--data-dir",
            path,
            "--from",
            "2021-06-02",
            "--to",
            "2021-06-01",
        ])
        .output()?;
    assert_usage(&reversed, "reversed")?;
    Ok(())
}

fn collect_bin() -> &'static str {
    if let Some(path) = option_env!("CARGO_BIN_EXE_parangsae_collect") {
        return path;
    }
    if let Some(path) = option_env!("CARGO_BIN_EXE_parangsae-collect") {
        return path;
    }
    panic!("parangsae-collect was not exposed to the integration test");
}

fn assert_usage(
    output: &std::process::Output,
    needle: &str,
) -> Result<(), Box<dyn std::error::Error>> {
    let stdout = String::from_utf8(output.stdout.clone())?;
    let stderr = String::from_utf8(output.stderr.clone())?;
    assert_eq!(
        output.status.code(),
        Some(2),
        "stdout {stdout} stderr {stderr}"
    );
    assert!(stderr.contains(needle), "{stderr}");
    assert!(
        !stdout.contains("faults="),
        "usage error printed a verify summary: {stdout}"
    );
    Ok(())
}

fn kline_archive(
    symbol: &str,
    day: CivilDay,
    minutes: i64,
) -> Result<ArchiveFile, Box<dyn std::error::Error>> {
    Ok(ArchiveFile {
        prefix: symbol_prefix(symbol, VisionDataset::UmKline, Cadence::Daily)?,
        file_name: format!("{symbol}-1m-{day}.zip"),
        csv: day_csv(day, minutes),
    })
}

#[test]
fn symbol_filter_skips_other_symbols_and_still_fails_the_selected_one(
) -> Result<(), Box<dyn std::error::Error>> {
    let dir = tempfile::tempdir()?;
    let june1 = day(2021, 6, 1)?;
    for symbol in ["BTCUSDT", "SOLUSDT"] {
        ingest_symbol(
            dir.path(),
            symbol,
            VisionDataset::UmKline,
            june1,
            june1,
            &[kline_archive(symbol, june1, MINUTES_PER_DAY)?],
        )?;
    }
    assert!(run::verify(dir.path(), &VerifyFilter::all())?.ok());
    std::fs::remove_file(store::fact_path(dir.path(), "um-kline", "BTCUSDT", june1))?;

    let sol = run::verify(dir.path(), &VerifyFilter::all().with_symbols(&["SOLUSDT"])?)?;
    assert!(
        sol.ok(),
        "BTCUSDT fault leaked into a SOLUSDT verify: {sol}"
    );
    assert_eq!(sol.partition_loads, ["um-kline/SOLUSDT/2021-06-01"]);
    assert_eq!(sol.archives_in_scope * 2, sol.archives_total, "{sol}");
    scope_contains(&sol, "symbols=SOLUSDT, datasets=all, days=all");

    let expected: Vec<String> = (0..MINUTES_PER_DAY)
        .map(|minute| missing(june1.start_us().micros() + minute * 60_000_000))
        .collect();
    for selected in [
        VerifyFilter::all(),
        VerifyFilter::all().with_symbols(&["BTCUSDT", "SOLUSDT"])?,
    ] {
        let report = run::verify(dir.path(), &selected)?;
        assert!(
            !report.ok(),
            "deleted BTCUSDT partition was accepted: {report}"
        );
        assert_eq!(report.fault_lines, expected);
    }
    Ok(())
}

#[test]
fn kline_and_funding_faults_name_dataset_symbol_and_day() -> Result<(), Box<dyn std::error::Error>>
{
    let dir = tempfile::tempdir()?;
    let june1 = day(2021, 6, 1)?;
    let september1 = day(2026, 9, 1)?;
    ingest_symbol(
        dir.path(),
        "SOLUSDT",
        VisionDataset::UmKline,
        june1,
        june1,
        &[kline_archive("SOLUSDT", june1, MINUTES_PER_DAY)?],
    )?;
    ingest_symbol(
        dir.path(),
        "SOLUSDT",
        VisionDataset::FundingRate,
        september1,
        september1,
        &[ArchiveFile {
            prefix: symbol_prefix("SOLUSDT", VisionDataset::FundingRate, Cadence::Monthly)?,
            file_name: "SOLUSDT-fundingRate-2026-09.zip".to_owned(),
            csv: funding_csv(&[september1]),
        }],
    )?;
    assert!(run::verify(dir.path(), &VerifyFilter::all())?.ok());

    let mut klines = store::load_klines(dir.path(), "um-kline", "SOLUSDT", june1)?;
    klines[0].open_ticks = klines[0]
        .open_ticks
        .checked_add(1)
        .ok_or("open ticks overflow")?;
    let dropped_kline = klines.remove(1);
    std::fs::remove_file(store::fact_path(dir.path(), "um-kline", "SOLUSDT", june1))?;
    store::upsert_klines(dir.path(), "um-kline", klines.clone())?;

    let mut funding = store::load_funding(dir.path(), "funding-rate", "SOLUSDT", september1)?;
    funding[0].rate = Ratio::from_ticks(funding[0].rate.ticks() + 1);
    let dropped_funding = funding.remove(1);
    std::fs::remove_file(store::fact_path(
        dir.path(),
        "funding-rate",
        "SOLUSDT",
        september1,
    ))?;
    store::upsert_funding(dir.path(), "funding-rate", funding.clone())?;

    let report = run::verify(dir.path(), &VerifyFilter::all())?;
    assert!(!report.ok(), "{report}");
    let mut lines = report.fault_lines.clone();
    lines.sort();
    let mut expected = vec![
        format!(
            "conflict um-kline/SOLUSDT/2021-06-01 {}",
            klines[0].open_time.micros()
        ),
        format!(
            "missing parquet row um-kline/SOLUSDT/2021-06-01 {}",
            dropped_kline.open_time.micros()
        ),
        format!(
            "conflict funding-rate/SOLUSDT/2026-09-01 {}",
            funding[0].funding_time.micros()
        ),
        format!(
            "missing parquet row funding-rate/SOLUSDT/2026-09-01 {}",
            dropped_funding.funding_time.micros()
        ),
    ];
    expected.sort();
    assert_eq!(lines, expected, "{report}");
    assert_eq!(
        report.summary.first_fault.as_deref(),
        report.fault_lines.first().map(String::as_str)
    );
    Ok(())
}

#[test]
fn cli_invalid_symbol_exits_2() -> Result<(), Box<dyn std::error::Error>> {
    let dir = tempfile::tempdir()?;
    let path = dir.path().to_str().ok_or("data dir is not utf-8")?;
    let bin = collect_bin();
    let verify = Command::new(bin)
        .args([
            "verify",
            "--data-dir",
            path,
            "--symbol",
            "SOLUSDT",
            "--symbol",
            "sol",
        ])
        .output()?;
    assert_usage(&verify, "invalid symbol sol")?;
    let vision = Command::new(bin)
        .args([
            "vision",
            "--dataset",
            "funding-rate",
            "--from",
            "2024-09-01",
            "--to",
            "2024-09-01",
            "--data-dir",
            path,
            "--symbol",
            "ETHUSDT",
            "--symbol",
            "eth",
        ])
        .output()?;
    assert_usage(&vision, "invalid symbol eth")?;
    assert!(
        std::fs::read_dir(dir.path())?.next().is_none(),
        "vision touched the data dir before rejecting a symbol"
    );
    Ok(())
}

#[test]
fn kline_source_absence_fails_verify_with_gap_and_cli_exit_1(
) -> Result<(), Box<dyn std::error::Error>> {
    let dir = tempfile::tempdir()?;
    let aug12 = day(2024, 8, 12)?;
    // 2024-08-12 10:02:00 UTC (minute 602) and 10:03:00 UTC (minute 603) missing:
    // 1,438/1,440 rows in both raw archives and stored Parquet (PM-PILOT-02).
    let absent_csv = day_csv_skipping(aug12, &[602, 603]);
    ingest_symbol(
        dir.path(),
        "SOLUSDT",
        VisionDataset::MarkPriceKline,
        aug12,
        aug12,
        &[
            ArchiveFile {
                prefix: symbol_prefix("SOLUSDT", VisionDataset::MarkPriceKline, Cadence::Monthly)?,
                file_name: "SOLUSDT-1m-2024-08.zip".to_owned(),
                csv: absent_csv.clone(),
            },
            ArchiveFile {
                prefix: symbol_prefix("SOLUSDT", VisionDataset::MarkPriceKline, Cadence::Daily)?,
                file_name: "SOLUSDT-1m-2024-08-12.zip".to_owned(),
                csv: absent_csv,
            },
        ],
    )?;
    assert_eq!(
        store::load_klines(dir.path(), "mark-price-kline", "SOLUSDT", aug12)?.len(),
        1_438
    );

    let report = run::verify(dir.path(), &VerifyFilter::all())?;
    assert!(!report.ok(), "kline grid gap was accepted: {report}");
    assert_eq!(report.summary.gaps, 1, "{report}");
    assert_eq!(report.summary.allowlisted_gaps, 0, "{report}");
    assert_eq!(report.summary.faults, 0, "{report}");
    assert!(report.fault_lines.is_empty(), "{report}");
    assert_eq!(
        report.summary.first_fault.as_deref(),
        Some(
            "mark-price-kline/SOLUSDT/2024-08-12 grid missing slots 1723456920000000..=1723456980000000"
        )
    );
    assert_eq!(
        report.partition_loads,
        ["mark-price-kline/SOLUSDT/2024-08-12"]
    );

    let excluded_day = run::verify(
        dir.path(),
        &VerifyFilter::parse(
            &["mark-price-kline"],
            Some("2024-08-11"),
            Some("2024-08-11"),
        )?,
    )?;
    assert!(excluded_day.ok(), "{excluded_day}");
    assert_eq!(excluded_day.summary.gaps, 0, "{excluded_day}");

    let scoped_day = run::verify(
        dir.path(),
        &VerifyFilter::parse(
            &["mark-price-kline"],
            Some("2024-08-12"),
            Some("2024-08-12"),
        )?,
    )?;
    assert!(!scoped_day.ok(), "{scoped_day}");
    assert_eq!(scoped_day.summary.gaps, 1, "{scoped_day}");

    let output = Command::new(collect_bin())
        .args(["verify", "--data-dir"])
        .arg(dir.path())
        .output()?;
    assert_eq!(output.status.code(), Some(1));
    let stdout = String::from_utf8(output.stdout)?;
    assert!(stdout.contains("gaps=1"), "{stdout}");
    assert!(
        stdout.contains("mark-price-kline/SOLUSDT/2024-08-12"),
        "{stdout}"
    );

    // Tampering with stored gaps/ parquet also fails verification.
    let mut stored_gaps = store::load_gaps(dir.path(), "mark-price-kline", "SOLUSDT", aug12)?;
    assert_eq!(stored_gaps.len(), 1);
    stored_gaps[0].detail.push_str(" tampered");
    store::write_gaps(
        dir.path(),
        "mark-price-kline",
        "SOLUSDT",
        aug12,
        &stored_gaps,
    )?;
    let tampered = run::verify(dir.path(), &VerifyFilter::all())?;
    assert!(!tampered.ok(), "{tampered}");
    assert_eq!(tampered.summary.gaps, 1, "{tampered}");
    assert_eq!(
        tampered.fault_lines,
        ["grid gap mismatch mark-price-kline/SOLUSDT/2024-08-12"]
    );
    Ok(())
}

#[test]
fn complete_kline_day_passes_verify_with_zero_gaps() -> Result<(), Box<dyn std::error::Error>> {
    let aug12 = day(2024, 8, 12)?;
    let full_csv = day_csv(aug12, MINUTES_PER_DAY);
    for dataset in [
        VisionDataset::UmKline,
        VisionDataset::SpotKline,
        VisionDataset::MarkPriceKline,
        VisionDataset::IndexPriceKline,
        VisionDataset::PremiumIndexKline,
    ] {
        let dir = tempfile::tempdir()?;
        ingest_symbol(
            dir.path(),
            "SOLUSDT",
            dataset,
            aug12,
            aug12,
            &[ArchiveFile {
                prefix: symbol_prefix("SOLUSDT", dataset, Cadence::Daily)?,
                file_name: "SOLUSDT-1m-2024-08-12.zip".to_owned(),
                csv: full_csv.clone(),
            }],
        )?;
        let report = run::verify(dir.path(), &VerifyFilter::all())?;
        assert!(report.ok(), "{dataset} complete day failed: {report}");
        assert_eq!(report.summary.gaps, 0, "{report}");
        assert_eq!(report.summary.allowlisted_gaps, 0, "{report}");
        assert_eq!(report.summary.faults, 0, "{report}");
    }
    Ok(())
}

#[test]
fn symbol_filter_isolates_kline_grid_gaps() -> Result<(), Box<dyn std::error::Error>> {
    let dir = tempfile::tempdir()?;
    let aug12 = day(2024, 8, 12)?;
    ingest_symbol(
        dir.path(),
        "ETHUSDT",
        VisionDataset::MarkPriceKline,
        aug12,
        aug12,
        &[ArchiveFile {
            prefix: symbol_prefix("ETHUSDT", VisionDataset::MarkPriceKline, Cadence::Daily)?,
            file_name: "ETHUSDT-1m-2024-08-12.zip".to_owned(),
            csv: day_csv(aug12, MINUTES_PER_DAY),
        }],
    )?;
    ingest_symbol(
        dir.path(),
        "SOLUSDT",
        VisionDataset::MarkPriceKline,
        aug12,
        aug12,
        &[ArchiveFile {
            prefix: symbol_prefix("SOLUSDT", VisionDataset::MarkPriceKline, Cadence::Daily)?,
            file_name: "SOLUSDT-1m-2024-08-12.zip".to_owned(),
            csv: day_csv_skipping(aug12, &[602, 603]),
        }],
    )?;

    let eth = run::verify(dir.path(), &VerifyFilter::all().with_symbols(&["ETHUSDT"])?)?;
    assert!(eth.ok(), "SOLUSDT gap leaked into ETHUSDT verify: {eth}");
    assert_eq!(eth.summary.gaps, 0, "{eth}");
    assert_eq!(eth.summary.faults, 0, "{eth}");

    let sol = run::verify(dir.path(), &VerifyFilter::all().with_symbols(&["SOLUSDT"])?)?;
    assert!(!sol.ok(), "SOLUSDT gap was missed: {sol}");
    assert_eq!(sol.summary.gaps, 1, "{sol}");
    assert!(
        sol.summary
            .first_fault
            .as_deref()
            .is_some_and(|fault| fault.contains("mark-price-kline/SOLUSDT/2024-08-12")),
        "{sol}"
    );

    let bin = collect_bin();
    let eth_cli = Command::new(bin)
        .args(["verify", "--data-dir"])
        .arg(dir.path())
        .args(["--symbol", "ETHUSDT"])
        .output()?;
    assert_eq!(eth_cli.status.code(), Some(0));

    let sol_cli = Command::new(bin)
        .args(["verify", "--data-dir"])
        .arg(dir.path())
        .args(["--symbol", "SOLUSDT"])
        .output()?;
    assert_eq!(sol_cli.status.code(), Some(1));
    let sol_stdout = String::from_utf8(sol_cli.stdout)?;
    assert!(sol_stdout.contains("gaps=1"), "{sol_stdout}");
    assert!(
        sol_stdout.contains("mark-price-kline/SOLUSDT/2024-08-12"),
        "{sol_stdout}"
    );
    Ok(())
}

fn run_monthly_only(
    dir: &Path,
    symbol: &str,
    dataset: VisionDataset,
    from: CivilDay,
    to: CivilDay,
    monthly_files: &[ArchiveFile],
) -> Result<run::RunSummary, Box<dyn std::error::Error>> {
    // Deliberately omit Cadence::Daily listings from MapBlob so any accidental
    // daily-prefix query fails immediately.
    let monthly_prefix = symbol_prefix(symbol, dataset, Cadence::Monthly)?;
    let mut map = HashMap::new();
    let mut entries: Vec<(String, u64)> = Vec::new();
    for file in monthly_files {
        assert_eq!(file.prefix, monthly_prefix);
        let zip_bytes = zip_csv("rows.csv", &file.csv)?;
        let checksum = checksum_bytes(&file.file_name, &zip_bytes);
        let key = format!("{}{}", file.prefix, file.file_name);
        let checksum_key = format!("{key}.CHECKSUM");
        entries.push((key.clone(), zip_bytes.len() as u64));
        entries.push((checksum_key.clone(), checksum.len() as u64));
        map.insert(download_url(&key), zip_bytes);
        map.insert(download_url(&checksum_key), checksum);
    }
    map.insert(
        list_url(&monthly_prefix, "")?,
        if entries.is_empty() {
            empty_list()
        } else {
            listing(&entries)
        },
    );
    let request = RunRequest {
        datasets: vec![dataset],
        symbol: Symbol::new(symbol).map_err(|err| err.to_string())?,
        range: DayRange::new(from, to)?,
        data_dir: dir.to_path_buf(),
        jobs: 1,
        min_interval: Duration::from_millis(0),
        fetched_at: ReceivedTs::from_micros(UtcMicros::from_micros(10)),
    };
    let summary = run::run_vision_monthly(&request, &MapBlob::new(map))?
        .into_iter()
        .next()
        .ok_or("monthly ingest returned no dataset")?
        .1;
    Ok(summary)
}

#[test]
fn monthly_only_complete_range_skips_daily_prefix_and_passes_verify(
) -> Result<(), Box<dyn std::error::Error>> {
    let dir = tempfile::tempdir()?;
    let d1 = day(2024, 8, 12)?;
    let d2 = day(2024, 8, 13)?;
    let mut csv = day_csv(d1, MINUTES_PER_DAY);
    csv.push_str(&day_csv(d2, MINUTES_PER_DAY));
    let summary = run_monthly_only(
        dir.path(),
        "SOLUSDT",
        VisionDataset::MarkPriceKline,
        d1,
        d2,
        &[ArchiveFile {
            prefix: symbol_prefix("SOLUSDT", VisionDataset::MarkPriceKline, Cadence::Monthly)?,
            file_name: "SOLUSDT-1m-2024-08.zip".to_owned(),
            csv,
        }],
    )?;
    assert_eq!(summary.faults, 0, "{summary}");
    assert_eq!(summary.conflicts, 0, "{summary}");
    assert_eq!(summary.gaps, 0, "{summary}");
    assert_eq!(
        summary.rows_inserted,
        2 * MINUTES_PER_DAY as u64,
        "{summary}"
    );

    let report = run::verify(dir.path(), &VerifyFilter::all())?;
    assert!(
        report.ok(),
        "complete monthly-only ingest failed verify: {report}"
    );
    assert_eq!(report.summary.gaps, 0, "{report}");
    assert_eq!(report.summary.faults, 0, "{report}");
    Ok(())
}

#[test]
fn monthly_only_two_minute_outage_fails_ingest_and_verify_with_symbol_fault(
) -> Result<(), Box<dyn std::error::Error>> {
    let dir = tempfile::tempdir()?;
    let aug11 = day(2024, 8, 11)?;
    let aug12 = day(2024, 8, 12)?;
    let mut csv = day_csv(aug11, MINUTES_PER_DAY);
    // Exact PM-PILOT-01/02 outage shape: 10:02..10:03 UTC missing (minutes 602, 603).
    csv.push_str(&day_csv_skipping(aug12, &[602, 603]));
    let summary = run_monthly_only(
        dir.path(),
        "SOLUSDT",
        VisionDataset::MarkPriceKline,
        aug11,
        aug12,
        &[ArchiveFile {
            prefix: symbol_prefix("SOLUSDT", VisionDataset::MarkPriceKline, Cadence::Monthly)?,
            file_name: "SOLUSDT-1m-2024-08.zip".to_owned(),
            csv,
        }],
    )?;
    assert_eq!(summary.faults, 0, "{summary}");
    assert_eq!(
        summary.gaps, 1,
        "monthly-only must record the 2m grid gap: {summary}"
    );
    assert_eq!(
        store::load_gaps(dir.path(), "mark-price-kline", "SOLUSDT", aug11)?.len(),
        0
    );
    assert_eq!(
        store::load_gaps(dir.path(), "mark-price-kline", "SOLUSDT", aug12)?.len(),
        1
    );

    let report = run::verify(dir.path(), &VerifyFilter::all())?;
    assert!(
        !report.ok(),
        "monthly-only 2m outage slipped past verify: {report}"
    );
    assert_eq!(report.summary.gaps, 1, "{report}");
    assert!(
        report
            .summary
            .first_fault
            .as_deref()
            .is_some_and(|fault| fault.contains("mark-price-kline/SOLUSDT/2024-08-12")),
        "{report}"
    );
    Ok(())
}

#[test]
fn monthly_only_missing_month_records_missing_file_gap() -> Result<(), Box<dyn std::error::Error>> {
    let dir = tempfile::tempdir()?;
    let aug31 = day(2024, 8, 31)?;
    let sep01 = day(2024, 9, 1)?;
    let summary = run_monthly_only(
        dir.path(),
        "ETHUSDT",
        VisionDataset::UmKline,
        aug31,
        sep01,
        &[ArchiveFile {
            prefix: symbol_prefix("ETHUSDT", VisionDataset::UmKline, Cadence::Monthly)?,
            file_name: "ETHUSDT-1m-2024-08.zip".to_owned(),
            csv: day_csv(aug31, MINUTES_PER_DAY),
        }],
    )?;
    assert_eq!(summary.faults, 0, "{summary}");
    assert_eq!(
        summary.gaps, 1,
        "missing 2024-09 month must count as a gap: {summary}"
    );
    assert!(
        store::load_gaps(dir.path(), "um-kline", "ETHUSDT", aug31)?.is_empty(),
        "covered day 2024-08-31 must have zero gaps"
    );
    let sep_gaps = store::load_gaps(dir.path(), "um-kline", "ETHUSDT", sep01)?;
    assert_eq!(sep_gaps.len(), 1);
    assert_eq!(
        sep_gaps[0].kind,
        parangsae_collector::vision::GapKind::MissingFile
    );
    assert!(
        !store::fact_path(dir.path(), "um-kline", "ETHUSDT", sep01).exists(),
        "missing month must not fabricate a fact partition"
    );
    Ok(())
}

fn googl_september_2026_dividend_csv(
    special_dividend_rate: &str,
) -> Result<String, Box<dyn std::error::Error>> {
    let mut csv = String::from("calc_time,funding_interval_hours,last_funding_rate\n");
    let mut cursor = day(2026, 9, 1)?;
    let sep3 = day(2026, 9, 3)?;
    let sep4 = day(2026, 9, 4)?;
    for _ in 0..30 {
        for hour in [0i64, 8, 16] {
            if cursor == sep4 && hour == 0 {
                continue;
            }
            let millis = cursor.start_us().micros() / 1_000 + hour * 3_600_000 + 1;
            csv.push_str(&format!("{millis},8,0.00005000\n"));
            if cursor == sep3 && hour == 16 {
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
        cursor = cursor.next();
    }
    Ok(csv)
}

fn run_funding_symbol(
    dir: &Path,
    symbol: &str,
    from: CivilDay,
    to: CivilDay,
    file_name: &str,
    csv: &str,
) -> Result<run::RunSummary, Box<dyn std::error::Error>> {
    let monthly_prefix = symbol_prefix(symbol, VisionDataset::FundingRate, Cadence::Monthly)?;
    let zip_bytes = zip_csv("rows.csv", csv)?;
    let checksum = checksum_bytes(file_name, &zip_bytes);
    let key = format!("{monthly_prefix}{file_name}");
    let checksum_key = format!("{key}.CHECKSUM");
    let mut map = HashMap::new();
    map.insert(
        list_url(&monthly_prefix, "")?,
        listing(&[
            (key.clone(), zip_bytes.len() as u64),
            (checksum_key.clone(), checksum.len() as u64),
        ]),
    );
    map.insert(download_url(&key), zip_bytes);
    map.insert(download_url(&checksum_key), checksum);
    let request = RunRequest {
        datasets: vec![VisionDataset::FundingRate],
        symbol: Symbol::new(symbol).map_err(|err| err.to_string())?,
        range: DayRange::new(from, to)?,
        data_dir: dir.to_path_buf(),
        jobs: 1,
        min_interval: Duration::from_millis(0),
        fetched_at: ReceivedTs::from_micros(UtcMicros::from_micros(10)),
    };
    let summary = run::run_vision(&request, &MapBlob::new(map))?
        .into_iter()
        .next()
        .ok_or("funding ingest returned no dataset")?
        .1;
    Ok(summary)
}

#[test]
fn tradfi_special_dividend_archive_ingests_verifies_replays_idempotently_and_rejects_tamper(
) -> Result<(), Box<dyn std::error::Error>> {
    use parangsae_collector::vision::FundingSettlementKind;

    let dir = tempfile::tempdir()?;
    let sep1 = day(2026, 9, 1)?;
    let sep4 = day(2026, 9, 4)?;
    let sep30 = day(2026, 9, 30)?;
    let csv = googl_september_2026_dividend_csv("-0.00064104")?;

    let first = run_funding_symbol(
        dir.path(),
        "GOOGLUSDT",
        sep1,
        sep30,
        "GOOGLUSDT-fundingRate-2026-09.zip",
        &csv,
    )?;
    assert!(first.ok(), "{first}");
    assert_eq!(first.rows_inserted, 95, "{first}");
    assert_eq!(first.rows_unchanged, 0, "{first}");
    assert_eq!(first.gaps, 0, "{first}");
    assert_eq!(first.conflicts, 0, "{first}");
    assert_eq!(first.faults, 0, "{first}");

    let verified = run::verify(dir.path(), &VerifyFilter::all())?;
    assert!(verified.ok(), "{verified}");
    assert_eq!(verified.summary.gaps, 0, "{verified}");
    assert_eq!(verified.summary.faults, 0, "{verified}");

    let sep4_path = store::fact_path(dir.path(), "funding-rate", "GOOGLUSDT", sep4);
    let sep4_bytes = std::fs::read(&sep4_path)?;
    let sep4_rows = store::load_funding(dir.path(), "funding-rate", "GOOGLUSDT", sep4)?;
    assert_eq!(sep4_rows.len(), 4);
    assert_eq!(
        sep4_rows[0].settlement_kind(),
        Ok(FundingSettlementKind::Regular { interval_hours: 1 })
    );
    assert_eq!(
        sep4_rows[1].settlement_kind(),
        Ok(FundingSettlementKind::SpecialDividend)
    );
    assert_eq!(sep4_rows[1].funding_time.micros(), 1_788_480_001_000_000);
    assert_eq!(sep4_rows[1].rate.ticks(), -64_104);

    let replay = run_funding_symbol(
        dir.path(),
        "GOOGLUSDT",
        sep1,
        sep30,
        "GOOGLUSDT-fundingRate-2026-09.zip",
        &csv,
    )?;
    assert!(replay.ok(), "{replay}");
    assert_eq!(replay.rows_inserted, 0, "{replay}");
    assert_eq!(replay.rows_unchanged, 95, "{replay}");
    assert_eq!(replay.conflicts, 0, "{replay}");
    assert_eq!(std::fs::read(&sep4_path)?, sep4_bytes);

    let tampered_csv = googl_september_2026_dividend_csv("-0.00099999")?;
    let tampered = run_funding_symbol(
        dir.path(),
        "GOOGLUSDT",
        sep1,
        sep30,
        "GOOGLUSDT-fundingRate-2026-09.zip",
        &tampered_csv,
    )?;
    assert!(!tampered.ok(), "{tampered}");
    assert_eq!(tampered.conflicts, 1, "{tampered}");
    assert_eq!(tampered.rows_inserted, 0, "{tampered}");
    assert_eq!(std::fs::read(&sep4_path)?, sep4_bytes);
    let conflict_log = std::fs::read_to_string(dir.path().join("conflicts/funding-rate.jsonl"))?;
    assert!(conflict_log.contains("1788480001000000"), "{conflict_log}");
    assert!(
        conflict_log.contains("kind=special_dividend"),
        "{conflict_log}"
    );

    let mut verify_store = tempfile::tempdir()?;
    let clean = run_funding_symbol(
        verify_store.path(),
        "GOOGLUSDT",
        sep1,
        sep30,
        "GOOGLUSDT-fundingRate-2026-09.zip",
        &csv,
    )?;
    assert!(clean.ok(), "{clean}");
    let clean_sep4 = store::fact_path(verify_store.path(), "funding-rate", "GOOGLUSDT", sep4);
    let mut clean_rows =
        store::load_funding(verify_store.path(), "funding-rate", "GOOGLUSDT", sep4)?;
    clean_rows[1].rate = Ratio::from_ticks(clean_rows[1].rate.ticks() - 1);
    std::fs::remove_file(&clean_sep4)?;
    store::upsert_funding(verify_store.path(), "funding-rate", clean_rows)?;
    let bad_verify = run::verify(verify_store.path(), &VerifyFilter::all())?;
    assert!(!bad_verify.ok(), "{bad_verify}");
    assert!(
        bad_verify
            .fault_lines
            .iter()
            .any(|line| line == "conflict funding-rate/GOOGLUSDT/2026-09-04 1788480001000000"),
        "{bad_verify:?}"
    );

    verify_store = tempfile::tempdir()?;
    let clean2 = run_funding_symbol(
        verify_store.path(),
        "GOOGLUSDT",
        sep1,
        sep30,
        "GOOGLUSDT-fundingRate-2026-09.zip",
        &csv,
    )?;
    assert!(clean2.ok(), "{clean2}");
    let clean2_sep4 = store::fact_path(verify_store.path(), "funding-rate", "GOOGLUSDT", sep4);
    let mut remaining =
        store::load_funding(verify_store.path(), "funding-rate", "GOOGLUSDT", sep4)?;
    remaining.retain(|row| row.settlement_kind() != Ok(FundingSettlementKind::SpecialDividend));
    std::fs::remove_file(&clean2_sep4)?;
    store::upsert_funding(verify_store.path(), "funding-rate", remaining)?;
    let missing_verify = run::verify(verify_store.path(), &VerifyFilter::all())?;
    assert!(!missing_verify.ok(), "{missing_verify}");
    assert!(
        missing_verify
            .fault_lines
            .iter()
            .any(|line| line
                == "missing parquet row funding-rate/GOOGLUSDT/2026-09-04 1788480001000000"),
        "{missing_verify:?}"
    );
    Ok(())
}

#[test]
fn sol_2022_11_four_hour_funding_interval_stays_rejected() -> Result<(), Box<dyn std::error::Error>>
{
    let dir = tempfile::tempdir()?;
    let nov1 = day(2022, 11, 1)?;
    let nov30 = day(2022, 11, 30)?;
    let csv = "\
calc_time,funding_interval_hours,last_funding_rate
1667260800000,8,0.00010000
1667275200000,4,-0.00050000
";
    let summary = run_funding_symbol(
        dir.path(),
        "SOLUSDT",
        nov1,
        nov30,
        "SOLUSDT-fundingRate-2022-11.zip",
        csv,
    )?;
    assert!(!summary.ok(), "{summary}");
    assert_eq!(summary.rows_inserted, 0, "{summary}");
    assert!(summary.faults > 0, "{summary}");
    assert!(
        summary
            .first_fault
            .as_deref()
            .is_some_and(|fault| fault.contains("funding_interval")),
        "{summary}"
    );
    assert!(!store::fact_path(dir.path(), "funding-rate", "SOLUSDT", nov1).exists());
    Ok(())
}

#[test]
fn real_dev_tradfi_dividend_archives_ingest_and_verify() -> Result<(), Box<dyn std::error::Error>> {
    use parangsae_collector::vision::{unzip_csv, FundingSettlementKind};

    let raw_dir = PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("../../data/ts_arena/raw");
    let cases = [
        (
            "GOOGLUSDT",
            "fund_GOOGLUSDT_2026-09.zip",
            "GOOGLUSDT-fundingRate-2026-09.zip",
            day(2026, 9, 1)?,
            day(2026, 9, 30)?,
            day(2026, 9, 4)?,
            95u64,
            -64_104i64,
        ),
        (
            "NVDAUSDT",
            "fund_NVDAUSDT_2026-09.zip",
            "NVDAUSDT-fundingRate-2026-09.zip",
            day(2026, 9, 1)?,
            day(2026, 9, 30)?,
            day(2026, 9, 10)?,
            95u64,
            -111_667i64,
        ),
        (
            "MUUSDT",
            "fund_MUUSDT_2026-10.zip",
            "MUUSDT-fundingRate-2026-10.zip",
            day(2026, 10, 1)?,
            day(2026, 10, 31)?,
            day(2026, 10, 14)?,
            98u64,
            -15_680i64,
        ),
    ];

    for (symbol, local_zip, archive_name, from, to, div_day, expected_rows, expected_div_ticks) in
        cases
    {
        let zip_path = raw_dir.join(local_zip);
        if !zip_path.exists() {
            continue;
        }
        let raw_bytes = std::fs::read(&zip_path)?;
        let csv = unzip_csv(&raw_bytes)?;
        let dir = tempfile::tempdir()?;
        let summary = run_funding_symbol(dir.path(), symbol, from, to, archive_name, &csv)?;
        assert!(summary.ok(), "{symbol}: {summary}");
        assert_eq!(summary.rows_inserted, expected_rows, "{symbol}: {summary}");
        assert_eq!(summary.gaps, 0, "{symbol}: {summary}");
        assert_eq!(summary.conflicts, 0, "{symbol}: {summary}");
        assert_eq!(summary.faults, 0, "{symbol}: {summary}");

        let replay = run_funding_symbol(dir.path(), symbol, from, to, archive_name, &csv)?;
        assert!(replay.ok(), "{symbol} replay: {replay}");
        assert_eq!(replay.rows_inserted, 0, "{symbol} replay: {replay}");
        assert_eq!(
            replay.rows_unchanged, expected_rows,
            "{symbol} replay: {replay}"
        );

        let verified = run::verify(dir.path(), &VerifyFilter::all())?;
        assert!(verified.ok(), "{symbol} verify: {verified}");
        assert_eq!(verified.summary.gaps, 0, "{symbol} verify: {verified}");
        assert_eq!(verified.summary.faults, 0, "{symbol} verify: {verified}");

        let div_rows = store::load_funding(dir.path(), "funding-rate", symbol, div_day)?;
        let dividend = div_rows
            .iter()
            .find(|row| row.settlement_kind() == Ok(FundingSettlementKind::SpecialDividend))
            .ok_or_else(|| format!("{symbol} missing SpecialDividend on {div_day}"))?;
        assert_eq!(dividend.rate.ticks(), expected_div_ticks, "{symbol}");
    }
    Ok(())
}
