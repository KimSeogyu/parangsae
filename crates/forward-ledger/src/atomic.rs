use std::fs::{self, OpenOptions};
use std::io::Write;
use std::path::Path;
use std::sync::atomic::{AtomicU64, Ordering};

use crate::ForwardLedgerError;

static TMP_SEQ: AtomicU64 = AtomicU64::new(0);

/// Atomically writes `data` to `path` via temp file + `sync_all()` + `rename`.
/// Cleans up the temporary file if any step fails.
pub fn write_file_atomic(path: &Path, data: &[u8]) -> Result<(), ForwardLedgerError> {
    let parent = path
        .parent()
        .filter(|p| !p.as_os_str().is_empty())
        .unwrap_or_else(|| Path::new("."));
    fs::create_dir_all(parent).map_err(|err| ForwardLedgerError::Io(err.to_string()))?;

    let file_name = path
        .file_name()
        .map(|n| n.to_string_lossy().into_owned())
        .unwrap_or_else(|| "file".to_owned());
    let seq = TMP_SEQ.fetch_add(1, Ordering::Relaxed);
    let pid = std::process::id();
    let tmp_path = parent.join(format!(".tmp-{file_name}-{pid}-{seq}"));

    let write_res = (|| -> Result<(), ForwardLedgerError> {
        let mut file = OpenOptions::new()
            .write(true)
            .create_new(true)
            .open(&tmp_path)
            .map_err(|err| ForwardLedgerError::Io(err.to_string()))?;
        file.write_all(data)
            .map_err(|err| ForwardLedgerError::Io(err.to_string()))?;
        file.sync_all()
            .map_err(|err| ForwardLedgerError::Io(err.to_string()))?;
        drop(file);
        fs::rename(&tmp_path, path).map_err(|err| ForwardLedgerError::Io(err.to_string()))?;
        Ok(())
    })();

    if write_res.is_err() {
        let _ = fs::remove_file(&tmp_path);
    }
    write_res
}
