use std::fs;

use parangsae_core::UtcDate;
use parangsae_forward_ledger::{
    append_idempotent, combined_source_sha256, read_rows, write_file_atomic, AppendOutcome,
    ForwardLedgerError, LedgerRow,
};
use serde::{Deserialize, Serialize};
use tempfile::tempdir;

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
struct PaperState {
    equity_ticks: i64,
    positions: Vec<(String, i64)>,
}

fn d(text: &str) -> UtcDate {
    UtcDate::parse(text).expect("valid date")
}

#[test]
fn fl01_atomic_write_creates_parent_dirs_and_replaces() {
    let dir = tempdir().expect("tempdir");
    let target = dir.path().join("nested/state/latest.json");
    write_file_atomic(&target, b"first").expect("first write");
    assert_eq!(fs::read(&target).expect("read"), b"first");
    write_file_atomic(&target, b"second").expect("second write");
    assert_eq!(fs::read(&target).expect("read"), b"second");
    let entries: Vec<_> = fs::read_dir(target.parent().expect("parent"))
        .expect("dir")
        .collect();
    assert_eq!(entries.len(), 1);
}

#[test]
fn fl02_read_rows_missing_file_returns_empty() {
    let dir = tempdir().expect("tempdir");
    let rows: Vec<LedgerRow<PaperState>> =
        read_rows(&dir.path().join("missing.jsonl")).expect("missing ok");
    assert!(rows.is_empty());
}

#[test]
fn fl03_append_day0_and_day1_persist_across_reads() {
    let dir = tempdir().expect("tempdir");
    let ledger = dir.path().join("ledger.jsonl");
    let snap = dir.path().join("snapshot.json");
    let s0 = PaperState {
        equity_ticks: 1_000_000_000_000,
        positions: vec![("SPY".to_owned(), 10)],
    };
    let s1 = PaperState {
        equity_ticks: 1_010_000_000_000,
        positions: vec![("SPY".to_owned(), 10)],
    };

    let (r0, out0) =
        append_idempotent(&ledger, Some(&snap), d("2026-12-01"), s0.clone()).expect("day0");
    assert_eq!(out0, AppendOutcome::Appended { day: 0 });
    assert_eq!(r0.forward_paper_day, 0);
    assert_eq!(r0.as_of_date, "2026-12-01");

    let (r1, out1) =
        append_idempotent(&ledger, Some(&snap), d("2026-12-02"), s1.clone()).expect("day1");
    assert_eq!(out1, AppendOutcome::Appended { day: 1 });
    assert_eq!(r1.forward_paper_day, 1);

    let all: Vec<LedgerRow<PaperState>> = read_rows(&ledger).expect("read");
    assert_eq!(all.len(), 2);
    assert_eq!(all[0].state, s0);
    assert_eq!(all[1].state, s1);

    let snap_row: LedgerRow<PaperState> =
        serde_json::from_slice(&fs::read(&snap).expect("snap")).expect("json");
    assert_eq!(snap_row, r1);
}

#[test]
fn fl04_identical_same_day_replay_is_idempotent_noop() {
    let dir = tempdir().expect("tempdir");
    let ledger = dir.path().join("ledger.jsonl");
    let state = PaperState {
        equity_ticks: 500,
        positions: vec![],
    };
    append_idempotent(&ledger, None, d("2026-12-01"), state.clone()).expect("day0");
    let (row, outcome) =
        append_idempotent(&ledger, None, d("2026-12-01"), state.clone()).expect("replay");
    assert_eq!(outcome, AppendOutcome::IdempotentNoOp { day: 0 });
    assert_eq!(row.state, state);
    assert_eq!(read_rows::<PaperState>(&ledger).expect("read").len(), 1);
}

#[test]
fn fl05_same_day_replay_repairs_missing_snapshot() {
    let dir = tempdir().expect("tempdir");
    let ledger = dir.path().join("ledger.jsonl");
    let snap = dir.path().join("snap.json");
    let state = PaperState {
        equity_ticks: 777,
        positions: vec![("GLD".to_owned(), 5)],
    };
    append_idempotent(&ledger, Some(&snap), d("2026-12-01"), state.clone()).expect("day0");
    fs::remove_file(&snap).expect("remove snap");
    let (_row, outcome) =
        append_idempotent(&ledger, Some(&snap), d("2026-12-01"), state.clone()).expect("repair");
    assert_eq!(outcome, AppendOutcome::IdempotentNoOp { day: 0 });
    assert!(snap.exists());
}

#[test]
fn fl06_same_day_divergent_state_returns_conflict_without_overwrite() {
    let dir = tempdir().expect("tempdir");
    let ledger = dir.path().join("ledger.jsonl");
    let snap = dir.path().join("snap.json");
    let original = PaperState {
        equity_ticks: 1_000,
        positions: vec![("SPY".to_owned(), 1)],
    };
    let divergent = PaperState {
        equity_ticks: 9_999,
        positions: vec![("SPY".to_owned(), 5)],
    };
    append_idempotent(&ledger, Some(&snap), d("2026-12-01"), original.clone()).expect("day0");
    let before_bytes = fs::read(&ledger).expect("before");
    let before_snap = fs::read(&snap).expect("before snap");

    let err = append_idempotent(&ledger, Some(&snap), d("2026-12-01"), divergent)
        .expect_err("must conflict");
    assert!(matches!(
        err,
        ForwardLedgerError::Conflict { as_of_date } if as_of_date == d("2026-12-01")
    ));
    assert_eq!(fs::read(&ledger).expect("after"), before_bytes);
    assert_eq!(fs::read(&snap).expect("after snap"), before_snap);
}

#[test]
fn fl07_corrupt_jsonl_fails_closed() {
    let dir = tempdir().expect("tempdir");
    let ledger = dir.path().join("ledger.jsonl");
    fs::write(&ledger, "{\"as_of_date\":\"2026-12-01\",broken\n").expect("write");
    let err = read_rows::<PaperState>(&ledger).expect_err("must fail closed");
    assert!(matches!(
        err,
        ForwardLedgerError::CorruptRow { line: 1, .. }
    ));
}

#[test]
fn fl08_invalid_date_string_in_ledger_fails_closed() {
    let dir = tempdir().expect("tempdir");
    let ledger = dir.path().join("ledger.jsonl");
    fs::write(
        &ledger,
        "{\"as_of_date\":\"2023-02-29\",\"forward_paper_day\":0,\"state\":{\"equity_ticks\":1,\"positions\":[]}}\n",
    )
    .expect("write");
    let err = read_rows::<PaperState>(&ledger).expect_err("invalid date");
    assert!(matches!(err, ForwardLedgerError::InvalidDate));
}

#[test]
fn fl09_provenance_sha256_deterministic_and_filters_extensions() {
    let dir = tempdir().expect("tempdir");
    fs::create_dir_all(dir.path().join("sub")).expect("mkdir");
    fs::write(dir.path().join("a.rs"), b"fn a() {}\n").expect("write a");
    fs::write(dir.path().join("sub/b.rs"), b"fn b() {}\n").expect("write b");
    fs::write(dir.path().join("notes.txt"), b"ignored\n").expect("write txt");

    let p1 = combined_source_sha256(dir.path(), &[".rs"]).expect("p1");
    let p2 = combined_source_sha256(dir.path(), &[".rs"]).expect("p2");
    assert_eq!(p1, p2);
    assert_eq!(p1.file_hashes.len(), 2);
    assert!(p1.file_hashes.contains_key("a.rs"));
    assert!(p1.file_hashes.contains_key("sub/b.rs"));
    assert_eq!(p1.combined_sha256.len(), 64);
}

#[test]
fn fl10_provenance_sha256_detects_single_byte_tamper() {
    let dir = tempdir().expect("tempdir");
    let file = dir.path().join("engine.rs");
    fs::write(&file, b"fn run() -> i64 { 1 }\n").expect("write");
    let before = combined_source_sha256(dir.path(), &[".rs"]).expect("before");
    fs::write(&file, b"fn run() -> i64 { 2 }\n").expect("tamper");
    let after = combined_source_sha256(dir.path(), &[".rs"]).expect("after");
    assert_ne!(before.combined_sha256, after.combined_sha256);
}

#[test]
fn fl11_nested_parent_creation_non_notfound_io_error_and_display() {
    let dir = tempdir().expect("tempdir");
    // Appending into a nonexistent nested directory creates parent dirs automatically.
    let nested = dir.path().join("a/b/ledger.jsonl");
    let (_, outcome) = append_idempotent(
        &nested,
        None,
        d("2026-12-01"),
        PaperState {
            equity_ticks: 100,
            positions: vec![],
        },
    )
    .expect("nested append creates parent dirs");
    assert_eq!(outcome, AppendOutcome::Appended { day: 0 });

    // Reading through a regular file as parent fails with Io (not NotFound -> empty).
    let file_as_dir = dir.path().join("not_a_dir");
    fs::write(&file_as_dir, b"x").expect("write");
    let err = read_rows::<PaperState>(&file_as_dir.join("ledger.jsonl"))
        .expect_err("non-NotFound IO error must fail closed");
    assert!(matches!(err, ForwardLedgerError::Io(_)));
    assert!(!err.to_string().is_empty());
}
