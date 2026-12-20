use std::collections::BTreeMap;
use std::fs;
use std::path::Path;

use sha2::{Digest, Sha256};

use crate::ForwardLedgerError;

/// Deterministic per-file and combined SHA-256 hashes for source provenance.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct SourceProvenance {
    pub file_hashes: BTreeMap<String, String>,
    pub combined_sha256: String,
}

fn hex_lower(bytes: &[u8]) -> String {
    const HEX: &[u8; 16] = b"0123456789abcdef";
    let mut out = String::with_capacity(bytes.len() * 2);
    for &b in bytes {
        out.push(HEX[(b >> 4) as usize] as char);
        out.push(HEX[(b & 0x0f) as usize] as char);
    }
    out
}

fn walk_collect(
    root: &Path,
    dir: &Path,
    extensions: &[&str],
    out: &mut BTreeMap<String, String>,
) -> Result<(), ForwardLedgerError> {
    let entries = fs::read_dir(dir).map_err(|err| ForwardLedgerError::Io(err.to_string()))?;
    for entry_res in entries {
        let entry = entry_res.map_err(|err| ForwardLedgerError::Io(err.to_string()))?;
        let path = entry.path();
        let file_type = entry
            .file_type()
            .map_err(|err| ForwardLedgerError::Io(err.to_string()))?;
        if file_type.is_dir() {
            walk_collect(root, &path, extensions, out)?;
            continue;
        }
        if !file_type.is_file() {
            continue;
        }
        let rel = path
            .strip_prefix(root)
            .map_err(|err| ForwardLedgerError::Io(err.to_string()))?;
        let rel_str = rel
            .components()
            .map(|c| c.as_os_str().to_string_lossy().into_owned())
            .collect::<Vec<_>>()
            .join("/");
        if !extensions.iter().any(|ext| rel_str.ends_with(ext)) {
            continue;
        }
        let bytes = fs::read(&path).map_err(|err| ForwardLedgerError::Io(err.to_string()))?;
        let digest = Sha256::digest(&bytes);
        out.insert(rel_str, hex_lower(&digest));
    }
    Ok(())
}

/// Computes sorted slash-normalized relative file SHA-256 digests and a
/// combined SHA-256 digest over all files matching `extensions` under `root`.
pub fn combined_source_sha256(
    root: &Path,
    extensions: &[&str],
) -> Result<SourceProvenance, ForwardLedgerError> {
    let mut file_hashes = BTreeMap::new();
    walk_collect(root, root, extensions, &mut file_hashes)?;
    let mut hasher = Sha256::new();
    for (rel, digest) in &file_hashes {
        hasher.update(rel.as_bytes());
        hasher.update(b":");
        hasher.update(digest.as_bytes());
        hasher.update(b"\n");
    }
    let combined_sha256 = hex_lower(&hasher.finalize());
    Ok(SourceProvenance {
        file_hashes,
        combined_sha256,
    })
}
