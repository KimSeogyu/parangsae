//! Shared C1 source manifest schema, canonical dataset paths, and TOCTOU file identity checks.

use std::fs::{File, Metadata};
use std::io::Read;
use std::os::unix::fs::MetadataExt;
use std::path::Path;

use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};

use super::profile::REBUILT;

pub(crate) const SOURCE_MANIFEST_SCHEMA: &str = "parangsae-c1-source-manifest-v1";
pub(crate) const SOURCE_MANIFEST_NAME: &str = "c1-source-manifest.json";
pub(crate) const SOURCE_SYMBOL: &str = "BTCUSDT";
pub(crate) const OVERLAY_DAY: &str = "2023-11-10";

#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Deserialize, Serialize)]
#[serde(rename_all = "kebab-case")]
pub(crate) enum C1DataRole {
    SpotTrade,
    UmTrade,
    PerpMark,
    Funding,
    SpotStatus,
    UmResolution,
}

#[derive(Clone, Debug, PartialEq, Eq, Deserialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct SourceObject {
    pub(crate) path: String,
    pub(crate) sha256: String,
    pub(crate) role: C1DataRole,
    pub(crate) date: String,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct SourceManifest {
    pub(crate) schema: String,
    pub(crate) source_start_us: i64,
    pub(crate) source_end_us_exclusive: i64,
    pub(crate) symbol: String,
    pub(crate) source_policy_id: String,
    pub(crate) daily_rebuilt_days: Vec<String>,
    pub(crate) spot_status_days: Vec<String>,
    pub(crate) data_objects: Vec<SourceObject>,
}

pub(crate) fn canonical_data_path(role: C1DataRole, date: &str) -> Option<String> {
    match role {
        C1DataRole::SpotTrade if REBUILT.contains(&date) => Some(format!(
            "research/c1/spot-valid/symbol={SOURCE_SYMBOL}/date={date}/part.parquet"
        )),
        C1DataRole::SpotTrade => Some(format!(
            "parquet/spot-kline/symbol={SOURCE_SYMBOL}/date={date}/part.parquet"
        )),
        C1DataRole::UmTrade => Some(format!(
            "parquet/um-kline/symbol={SOURCE_SYMBOL}/date={date}/part.parquet"
        )),
        C1DataRole::PerpMark => Some(format!(
            "parquet/mark-price-kline/symbol={SOURCE_SYMBOL}/date={date}/part.parquet"
        )),
        C1DataRole::Funding => Some(format!(
            "runs/funding-4db8a75/parquet/funding-rate/symbol={SOURCE_SYMBOL}/date={date}/part.parquet"
        )),
        C1DataRole::SpotStatus => Some(format!(
            "research/c1/spot-status/symbol={SOURCE_SYMBOL}/date={date}/status.jsonl"
        )),
        C1DataRole::UmResolution if date == OVERLAY_DAY => {
            Some("runs/resolutions/um-kline-2023-11-10.parquet".to_owned())
        }
        C1DataRole::UmResolution => None,
    }
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct FileIdentity {
    dev: u64,
    ino: u64,
    len: u64,
    mode: u32,
    nlink: u64,
    mtime: i64,
    mtime_ns: i64,
    ctime: i64,
    ctime_ns: i64,
}

impl FileIdentity {
    pub(crate) fn from_metadata(meta: &Metadata) -> Self {
        Self {
            dev: meta.dev(),
            ino: meta.ino(),
            len: meta.len(),
            mode: meta.mode(),
            nlink: meta.nlink(),
            mtime: meta.mtime(),
            mtime_ns: meta.mtime_nsec(),
            ctime: meta.ctime(),
            ctime_ns: meta.ctime_nsec(),
        }
    }
}

pub(crate) fn is_independent_readonly_file(meta: &Metadata) -> bool {
    meta.is_file() && meta.nlink() == 1 && meta.mode() & 0o222 == 0
}

#[derive(Debug)]
pub(crate) enum OpenCheckedError {
    Io(std::io::Error),
    IdentityChanged,
}

/// Opens `path`, verifies the opened file descriptor matches `expected` before
/// and after streaming its SHA-256 digest, and returns the handle plus the
/// lowercase hex digest. Callers remain responsible for path-walk verification.
pub(crate) fn open_and_hash_checked(
    path: &Path,
    expected: &FileIdentity,
) -> Result<(File, String), OpenCheckedError> {
    let mut file = File::open(path).map_err(OpenCheckedError::Io)?;
    let opened = file.metadata().map_err(OpenCheckedError::Io)?;
    if FileIdentity::from_metadata(&opened) != *expected {
        return Err(OpenCheckedError::IdentityChanged);
    }
    let mut hasher = Sha256::new();
    let mut buffer = [0_u8; 64 * 1024];
    loop {
        let count = file.read(&mut buffer).map_err(OpenCheckedError::Io)?;
        if count == 0 {
            break;
        }
        hasher.update(&buffer[..count]);
    }
    let after = file.metadata().map_err(OpenCheckedError::Io)?;
    if FileIdentity::from_metadata(&after) != *expected {
        return Err(OpenCheckedError::IdentityChanged);
    }
    Ok((file, crate::canon::hex_encode(hasher.finalize().as_slice())))
}
