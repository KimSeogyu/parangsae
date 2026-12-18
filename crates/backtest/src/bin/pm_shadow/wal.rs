use std::fs::{self, File};
use std::io::Write;
use std::path::{Path, PathBuf};

use parangsae_execution::papi::{
    decode_shadow_frames, ShadowJournalRecord, MAX_SHADOW_FRAME_BYTES, SHADOW_WAL_END,
    SHADOW_WAL_MAGIC,
};
use sha2::{Digest, Sha256};

const SHADOW_FRAME_HEADER_LEN: usize = 16;
const SHADOW_FRAME_CHECKSUM_LEN: usize = 32;
const SHADOW_FRAME_OVERHEAD: usize =
    SHADOW_FRAME_HEADER_LEN + SHADOW_FRAME_CHECKSUM_LEN + SHADOW_WAL_END.len();

pub struct RecoveredWal {
    pub records: Vec<ShadowJournalRecord>,
    pub next_seq: u64,
    pub truncated_tail_bytes: usize,
}

fn decode_rotated_shadow_frames(
    bytes: &[u8],
    first_seq: u64,
) -> Result<(Vec<ShadowJournalRecord>, u64, usize), String> {
    let mut records = Vec::new();
    let mut offset = 0usize;
    let mut expected_seq = first_seq;
    while offset < bytes.len() {
        let remaining = &bytes[offset..];
        let magic_len = remaining.len().min(SHADOW_WAL_MAGIC.len());
        if remaining[..magic_len] != SHADOW_WAL_MAGIC[..magic_len] {
            return Err(format!(
                "corrupt wal at seq {expected_seq}: invalid frame magic"
            ));
        }
        if remaining.len() >= 12 {
            let seq_bytes: [u8; 8] = remaining[4..12]
                .try_into()
                .map_err(|_| format!("corrupt wal at seq {expected_seq}: invalid seq"))?;
            let seq = u64::from_le_bytes(seq_bytes);
            if seq != expected_seq {
                return Err(format!(
                    "corrupt wal at seq {expected_seq}: nonconsecutive frame sequence {seq}"
                ));
            }
        }
        if remaining.len() < SHADOW_FRAME_HEADER_LEN {
            break;
        }
        let len_bytes: [u8; 4] = remaining[12..16]
            .try_into()
            .map_err(|_| format!("corrupt wal at seq {expected_seq}: invalid payload length"))?;
        let payload_len = usize::try_from(u32::from_le_bytes(len_bytes))
            .map_err(|_| format!("corrupt wal at seq {expected_seq}: payload length overflow"))?;
        if payload_len == 0 {
            return Err(format!(
                "corrupt wal at seq {expected_seq}: empty frame payload"
            ));
        }
        let frame_len = SHADOW_FRAME_OVERHEAD
            .checked_add(payload_len)
            .ok_or_else(|| format!("corrupt wal at seq {expected_seq}: frame size overflow"))?;
        if frame_len > MAX_SHADOW_FRAME_BYTES {
            return Err(format!(
                "corrupt wal at seq {expected_seq}: frame exceeds maximum size"
            ));
        }
        if remaining.len() < frame_len {
            break;
        }
        let payload_end = SHADOW_FRAME_HEADER_LEN + payload_len;
        let checksum_end = payload_end + SHADOW_FRAME_CHECKSUM_LEN;
        if &remaining[checksum_end..frame_len] != SHADOW_WAL_END {
            return Err(format!(
                "corrupt wal at seq {expected_seq}: invalid frame end sentinel"
            ));
        }
        let expected_digest = Sha256::digest(&remaining[..payload_end]);
        if expected_digest.as_slice() != &remaining[payload_end..checksum_end] {
            return Err(format!(
                "corrupt wal at seq {expected_seq}: checksum mismatch"
            ));
        }
        let record: ShadowJournalRecord =
            serde_json::from_slice(&remaining[SHADOW_FRAME_HEADER_LEN..payload_end])
                .map_err(|_| format!("corrupt wal at seq {expected_seq}: corrupt JSON payload"))?;
        records.push(record);
        offset += frame_len;
        expected_seq = expected_seq
            .checked_add(1)
            .ok_or_else(|| "corrupt wal: sequence overflow".to_owned())?;
    }
    Ok((records, expected_seq, offset))
}

pub fn prepare_and_decode_wal(wal_path: &Path) -> Result<RecoveredWal, String> {
    if !wal_path.exists() {
        return Ok(RecoveredWal {
            records: Vec::new(),
            next_seq: 0,
            truncated_tail_bytes: 0,
        });
    }
    let bytes = fs::read(wal_path).map_err(|err| format!("read wal: {err}"))?;
    if bytes.is_empty() {
        return Ok(RecoveredWal {
            records: Vec::new(),
            next_seq: 0,
            truncated_tail_bytes: 0,
        });
    }
    let (records, next_seq, valid_bytes) = if bytes.len() >= 12 && &bytes[..4] == SHADOW_WAL_MAGIC {
        let first_seq_bytes: [u8; 8] = bytes[4..12]
            .try_into()
            .map_err(|_| "corrupt wal: invalid sequence header".to_owned())?;
        let first_seq = u64::from_le_bytes(first_seq_bytes);
        if first_seq == 0 {
            let (records, valid) =
                decode_shadow_frames(&bytes).map_err(|err| format!("corrupt wal: {err}"))?;
            let next = u64::try_from(records.len())
                .map_err(|_| "corrupt wal: sequence overflow".to_owned())?;
            (records, next, valid)
        } else {
            decode_rotated_shadow_frames(&bytes, first_seq)?
        }
    } else {
        let (records, valid) =
            decode_shadow_frames(&bytes).map_err(|err| format!("corrupt wal: {err}"))?;
        let next = u64::try_from(records.len())
            .map_err(|_| "corrupt wal: sequence overflow".to_owned())?;
        (records, next, valid)
    };

    let truncated_tail_bytes = bytes.len().saturating_sub(valid_bytes);
    if truncated_tail_bytes > 0 {
        write_atomic_bytes(wal_path, &bytes[..valid_bytes])?;
    }
    Ok(RecoveredWal {
        records,
        next_seq,
        truncated_tail_bytes,
    })
}

pub fn write_atomic(path: &Path, content: &str) -> Result<(), String> {
    write_atomic_bytes(path, content.as_bytes())
}

fn write_atomic_bytes(path: &Path, bytes: &[u8]) -> Result<(), String> {
    if let Some(parent) = path.parent() {
        if !parent.as_os_str().is_empty() {
            fs::create_dir_all(parent)
                .map_err(|err| format!("create dir {}: {err}", parent.display()))?;
        }
    }
    let mut tmp_os = path.as_os_str().to_os_string();
    tmp_os.push(".tmp");
    let tmp = PathBuf::from(tmp_os);
    let mut file = File::create(&tmp).map_err(|err| format!("create {}: {err}", tmp.display()))?;
    file.write_all(bytes)
        .map_err(|err| format!("write {}: {err}", tmp.display()))?;
    file.sync_all()
        .map_err(|err| format!("sync {}: {err}", tmp.display()))?;
    drop(file);
    fs::rename(&tmp, path).map_err(|err| format!("rename {}: {err}", path.display()))?;
    Ok(())
}
