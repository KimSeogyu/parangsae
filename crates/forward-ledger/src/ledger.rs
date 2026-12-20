use std::fs::{self, OpenOptions};
use std::io::{BufRead, BufReader, Write};
use std::path::Path;

use parangsae_core::UtcDate;
use serde::de::DeserializeOwned;
use serde::{Deserialize, Serialize};

use crate::atomic::write_file_atomic;
use crate::ForwardLedgerError;

/// One append-only forward-paper state row keyed by `as_of_date`.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct LedgerRow<S> {
    pub as_of_date: String,
    pub forward_paper_day: usize,
    pub state: S,
}

/// Outcome returned by [`append_idempotent`].
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum AppendOutcome {
    Appended { day: usize },
    IdempotentNoOp { day: usize },
}

/// Reads all rows from a JSONL ledger, failing closed on corrupt JSON or invalid dates.
/// Returns an empty vector if `ledger_path` does not exist yet.
pub fn read_rows<S: DeserializeOwned>(
    ledger_path: &Path,
) -> Result<Vec<LedgerRow<S>>, ForwardLedgerError> {
    let file = match fs::File::open(ledger_path) {
        Ok(f) => f,
        Err(err) if err.kind() == std::io::ErrorKind::NotFound => return Ok(Vec::new()),
        Err(err) => return Err(ForwardLedgerError::Io(err.to_string())),
    };
    let reader = BufReader::new(file);
    let mut rows = Vec::new();
    for (idx, line_res) in reader.lines().enumerate() {
        let line_no = idx + 1;
        let line = line_res.map_err(|err| ForwardLedgerError::Io(err.to_string()))?;
        let trimmed = line.trim();
        if trimmed.is_empty() {
            continue;
        }
        let row: LedgerRow<S> =
            serde_json::from_str(trimmed).map_err(|err| ForwardLedgerError::CorruptRow {
                line: line_no,
                reason: err.to_string(),
            })?;
        if UtcDate::parse(&row.as_of_date).is_none() {
            return Err(ForwardLedgerError::InvalidDate);
        }
        rows.push(row);
    }
    Ok(rows)
}

/// Appends `state` under `as_of_date` with strict idempotency (AGENTS.md Principle 5):
/// - Missing date: appends JSONL row with `forward_paper_day = rows.len()`, fsyncs, and
///   atomically writes `snapshot_path` if requested.
/// - Existing date with equal `state`: returns `IdempotentNoOp` and repairs a missing snapshot.
/// - Existing date with different `state`: returns `Err(ForwardLedgerError::Conflict)` without
///   mutating either ledger or snapshot.
pub fn append_idempotent<S: Serialize + DeserializeOwned + PartialEq>(
    ledger_path: &Path,
    snapshot_path: Option<&Path>,
    as_of_date: UtcDate,
    state: S,
) -> Result<(LedgerRow<S>, AppendOutcome), ForwardLedgerError> {
    let date_key = as_of_date.to_string();
    let rows: Vec<LedgerRow<S>> = read_rows(ledger_path)?;
    if let Some(existing) = rows.iter().find(|r| r.as_of_date == date_key) {
        if existing.state != state {
            return Err(ForwardLedgerError::Conflict { as_of_date });
        }
        if let Some(snap) = snapshot_path {
            if !snap.exists() {
                let mut pretty = serde_json::to_vec_pretty(existing)
                    .map_err(|err| ForwardLedgerError::Codec(err.to_string()))?;
                pretty.push(b'\n');
                write_file_atomic(snap, &pretty)?;
            }
        }
        let day = existing.forward_paper_day;
        let row_out = LedgerRow {
            as_of_date: existing.as_of_date.clone(),
            forward_paper_day: day,
            state,
        };
        return Ok((row_out, AppendOutcome::IdempotentNoOp { day }));
    }

    let day = rows.len();
    let row = LedgerRow {
        as_of_date: date_key,
        forward_paper_day: day,
        state,
    };
    let mut encoded =
        serde_json::to_vec(&row).map_err(|err| ForwardLedgerError::Codec(err.to_string()))?;
    encoded.push(b'\n');

    if let Some(parent) = ledger_path.parent().filter(|p| !p.as_os_str().is_empty()) {
        fs::create_dir_all(parent).map_err(|err| ForwardLedgerError::Io(err.to_string()))?;
    }
    let mut file = OpenOptions::new()
        .create(true)
        .append(true)
        .open(ledger_path)
        .map_err(|err| ForwardLedgerError::Io(err.to_string()))?;
    file.write_all(&encoded)
        .map_err(|err| ForwardLedgerError::Io(err.to_string()))?;
    file.sync_all()
        .map_err(|err| ForwardLedgerError::Io(err.to_string()))?;
    drop(file);

    if let Some(snap) = snapshot_path {
        let mut pretty = serde_json::to_vec_pretty(&row)
            .map_err(|err| ForwardLedgerError::Codec(err.to_string()))?;
        pretty.push(b'\n');
        write_file_atomic(snap, &pretty)?;
    }

    Ok((row, AppendOutcome::Appended { day }))
}
