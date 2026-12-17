//! Lock-free async `BufWriter` WAL and telemetry sink backed by a dedicated writer thread.
//!
//! Opens the target file once on construction and writes via a bounded
//! `std::sync::mpsc::sync_channel` into a `BufWriter`. Zero per-tick `OpenOptions::open`
//! calls occur on the hot path, and dropping or shutting down the sink flushes and joins
//! the writer thread cleanly.

use std::fmt;
use std::fs::{File, OpenOptions};
use std::io::{BufWriter, Write};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::mpsc::{self, SyncSender, TrySendError};
use std::sync::Arc;
use std::thread::{self, JoinHandle};

/// Configuration for [`AsyncWalSink`].
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct AsyncWalConfig {
    /// Bounded channel depth between producer(s) and the writer thread.
    pub channel_capacity: usize,
    /// `BufWriter` buffer size in bytes.
    pub buffer_bytes: usize,
    /// When true, explicit `flush()` and shutdown also call `File::sync_data()`.
    pub sync_on_flush: bool,
    /// Optional active file size limit in bytes before rotating (`None` disables rotation).
    pub max_bytes: Option<u64>,
    /// Number of rotated backup files (`path.1`..`path.N`) to retain when rotation is enabled.
    pub max_rotated_files: usize,
}

impl AsyncWalConfig {
    pub const fn new(channel_capacity: usize, buffer_bytes: usize, sync_on_flush: bool) -> Self {
        Self {
            channel_capacity,
            buffer_bytes,
            sync_on_flush,
            max_bytes: None,
            max_rotated_files: 0,
        }
    }

    pub const fn paper_default() -> Self {
        Self {
            channel_capacity: 4096,
            buffer_bytes: 64 * 1024,
            sync_on_flush: false,
            max_bytes: None,
            max_rotated_files: 0,
        }
    }

    pub const fn durable_wal() -> Self {
        Self {
            channel_capacity: 4096,
            buffer_bytes: 64 * 1024,
            sync_on_flush: true,
            max_bytes: None,
            max_rotated_files: 0,
        }
    }

    /// Enable size-bounded rotation retaining up to `max_rotated_files` backups (`path.1`..`path.N`).
    pub const fn with_rotation(mut self, max_bytes: u64, max_rotated_files: usize) -> Self {
        self.max_bytes = Some(max_bytes);
        self.max_rotated_files = max_rotated_files;
        self
    }
}

/// Errors returned by [`AsyncWalSink`].
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum AsyncWalError {
    InvalidConfig(&'static str),
    Io(String),
    ChannelClosed,
}

impl fmt::Display for AsyncWalError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::InvalidConfig(msg) => write!(f, "invalid async wal config: {msg}"),
            Self::Io(msg) => write!(f, "async wal io error: {msg}"),
            Self::ChannelClosed => write!(f, "async wal writer thread closed"),
        }
    }
}

impl std::error::Error for AsyncWalError {}

/// Observable counters maintained atomically across producer and writer threads.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct AsyncWalStats {
    pub enqueued: u64,
    pub written: u64,
    pub dropped: u64,
    pub bytes_written: u64,
    pub flushes: u64,
    pub rotations: u64,
    pub io_errors: u64,
}

#[derive(Default)]
struct SharedCounters {
    enqueued: AtomicU64,
    written: AtomicU64,
    dropped: AtomicU64,
    bytes_written: AtomicU64,
    flushes: AtomicU64,
    rotations: AtomicU64,
    io_errors: AtomicU64,
}

impl SharedCounters {
    fn snapshot(&self) -> AsyncWalStats {
        AsyncWalStats {
            enqueued: self.enqueued.load(Ordering::Acquire),
            written: self.written.load(Ordering::Acquire),
            dropped: self.dropped.load(Ordering::Acquire),
            bytes_written: self.bytes_written.load(Ordering::Acquire),
            flushes: self.flushes.load(Ordering::Acquire),
            rotations: self.rotations.load(Ordering::Acquire),
            io_errors: self.io_errors.load(Ordering::Acquire),
        }
    }
}

enum WalCommand {
    Write(Vec<u8>),
    Flush(SyncSender<Result<(), String>>),
    Shutdown(SyncSender<Result<(), String>>),
}

/// Single-open, dedicated-thread buffered WAL/telemetry writer.
///
/// Cloning is intentionally unsupported so shutdown ownership stays unambiguous.
/// Dropping the sink automatically drains queued records, flushes `BufWriter`, and
/// joins the background writer thread.
pub struct AsyncWalSink {
    path: PathBuf,
    sender: Option<SyncSender<WalCommand>>,
    worker: Option<JoinHandle<()>>,
    counters: Arc<SharedCounters>,
}

impl AsyncWalSink {
    /// Open `path` once in append mode and spawn the dedicated writer thread.
    pub fn open(path: impl AsRef<Path>, config: AsyncWalConfig) -> Result<Self, AsyncWalError> {
        if config.channel_capacity == 0 {
            return Err(AsyncWalError::InvalidConfig("channel_capacity must be > 0"));
        }
        if config.buffer_bytes == 0 {
            return Err(AsyncWalError::InvalidConfig("buffer_bytes must be > 0"));
        }
        if config.max_bytes == Some(0) {
            return Err(AsyncWalError::InvalidConfig("max_bytes must be > 0"));
        }
        let path_buf = path.as_ref().to_path_buf();
        if let Some(parent) = path_buf.parent() {
            if !parent.as_os_str().is_empty() {
                std::fs::create_dir_all(parent)
                    .map_err(|err| AsyncWalError::Io(format!("create parent: {err}")))?;
            }
        }
        let file = OpenOptions::new()
            .create(true)
            .append(true)
            .open(&path_buf)
            .map_err(|err| AsyncWalError::Io(format!("open {}: {err}", path_buf.display())))?;
        let initial_bytes = file
            .metadata()
            .map_err(|err| AsyncWalError::Io(format!("stat {}: {err}", path_buf.display())))?
            .len();

        let (tx, rx) = mpsc::sync_channel::<WalCommand>(config.channel_capacity);
        let counters = Arc::new(SharedCounters::default());
        let worker_counters = Arc::clone(&counters);
        let buffer_bytes = config.buffer_bytes;
        let sync_on_flush = config.sync_on_flush;
        let rotation = config.max_bytes.map(|max_bytes| RotationPolicy {
            path: path_buf.clone(),
            max_bytes,
            max_rotated_files: config.max_rotated_files,
        });

        let handle = thread::Builder::new()
            .name("tradfi200-wal".to_owned())
            .spawn(move || {
                writer_loop(
                    file,
                    initial_bytes,
                    buffer_bytes,
                    sync_on_flush,
                    rotation,
                    rx,
                    &worker_counters,
                );
            })
            .map_err(|err| AsyncWalError::Io(format!("spawn wal thread: {err}")))?;

        Ok(Self {
            path: path_buf,
            sender: Some(tx),
            worker: Some(handle),
            counters,
        })
    }

    pub fn path(&self) -> &Path {
        &self.path
    }

    pub fn stats(&self) -> AsyncWalStats {
        self.counters.snapshot()
    }

    /// Enqueue raw bytes (blocking only if the bounded channel is full).
    pub fn write_bytes(&self, payload: Vec<u8>) -> Result<(), AsyncWalError> {
        let tx = self.sender.as_ref().ok_or(AsyncWalError::ChannelClosed)?;
        tx.send(WalCommand::Write(payload))
            .map_err(|_| AsyncWalError::ChannelClosed)?;
        self.counters.enqueued.fetch_add(1, Ordering::Relaxed);
        Ok(())
    }

    /// Enqueue a line terminated with `\n` (blocking if channel is full).
    pub fn write_line(&self, line: &str) -> Result<(), AsyncWalError> {
        let mut buf = Vec::with_capacity(line.len().saturating_add(1));
        buf.extend_from_slice(line.as_bytes());
        buf.push(b'\n');
        self.write_bytes(buf)
    }

    /// Non-blocking enqueue for hot telemetry paths.
    ///
    /// Returns `Ok(true)` if enqueued, `Ok(false)` if the bounded channel was full
    /// (incrementing `dropped` without blocking the caller).
    pub fn try_write_bytes(&self, payload: Vec<u8>) -> Result<bool, AsyncWalError> {
        let tx = self.sender.as_ref().ok_or(AsyncWalError::ChannelClosed)?;
        match tx.try_send(WalCommand::Write(payload)) {
            Ok(()) => {
                self.counters.enqueued.fetch_add(1, Ordering::Relaxed);
                Ok(true)
            }
            Err(TrySendError::Full(_)) => {
                self.counters.dropped.fetch_add(1, Ordering::Relaxed);
                Ok(false)
            }
            Err(TrySendError::Disconnected(_)) => Err(AsyncWalError::ChannelClosed),
        }
    }

    /// Non-blocking line enqueue appending `\n`.
    pub fn try_write_line(&self, line: &str) -> Result<bool, AsyncWalError> {
        let mut buf = Vec::with_capacity(line.len().saturating_add(1));
        buf.extend_from_slice(line.as_bytes());
        buf.push(b'\n');
        self.try_write_bytes(buf)
    }

    /// Synchronously drain all previously enqueued records and flush `BufWriter`.
    pub fn flush(&self) -> Result<(), AsyncWalError> {
        let tx = self.sender.as_ref().ok_or(AsyncWalError::ChannelClosed)?;
        let (ack_tx, ack_rx) = mpsc::sync_channel::<Result<(), String>>(1);
        tx.send(WalCommand::Flush(ack_tx))
            .map_err(|_| AsyncWalError::ChannelClosed)?;
        match ack_rx.recv() {
            Ok(Ok(())) => Ok(()),
            Ok(Err(msg)) => Err(AsyncWalError::Io(msg)),
            Err(_) => Err(AsyncWalError::ChannelClosed),
        }
    }

    /// Drain all queued writes, flush `BufWriter`, join the writer thread, and return stats.
    pub fn shutdown(mut self) -> Result<AsyncWalStats, AsyncWalError> {
        let flush_res = self.shutdown_inner();
        let stats = self.counters.snapshot();
        flush_res?;
        Ok(stats)
    }

    fn shutdown_inner(&mut self) -> Result<(), AsyncWalError> {
        let mut result = Ok(());
        if let Some(tx) = self.sender.take() {
            let (ack_tx, ack_rx) = mpsc::sync_channel::<Result<(), String>>(1);
            if tx.send(WalCommand::Shutdown(ack_tx)).is_ok() {
                match ack_rx.recv() {
                    Ok(Ok(())) => {}
                    Ok(Err(msg)) => result = Err(AsyncWalError::Io(msg)),
                    Err(_) => result = Err(AsyncWalError::ChannelClosed),
                }
            }
        }
        if let Some(handle) = self.worker.take() {
            let _ = handle.join();
        }
        result
    }
}

impl Drop for AsyncWalSink {
    fn drop(&mut self) {
        let _ = self.shutdown_inner();
    }
}

struct RotationPolicy {
    path: PathBuf,
    max_bytes: u64,
    max_rotated_files: usize,
}

fn rotated_path(base: &Path, index: usize) -> PathBuf {
    let mut os = base.as_os_str().to_os_string();
    os.push(format!(".{index}"));
    PathBuf::from(os)
}

fn remove_if_exists(path: &Path) -> std::io::Result<()> {
    match std::fs::remove_file(path) {
        Ok(()) => Ok(()),
        Err(err) if err.kind() == std::io::ErrorKind::NotFound => Ok(()),
        Err(err) => Err(err),
    }
}

fn rename_if_exists(src: &Path, dst: &Path) -> std::io::Result<()> {
    match std::fs::rename(src, dst) {
        Ok(()) => Ok(()),
        Err(err) if err.kind() == std::io::ErrorKind::NotFound => Ok(()),
        Err(err) => Err(err),
    }
}

fn rotate_writer(
    writer: &mut BufWriter<File>,
    buffer_bytes: usize,
    sync_on_flush: bool,
    rot: &RotationPolicy,
    counters: &SharedCounters,
) -> Result<(), ()> {
    if flush_writer(writer, sync_on_flush, counters).is_err() {
        return Err(());
    }
    let mut extra = rot.max_rotated_files.saturating_add(1);
    while rotated_path(&rot.path, extra).exists() {
        if remove_if_exists(&rotated_path(&rot.path, extra)).is_err() {
            counters.io_errors.fetch_add(1, Ordering::Release);
            return Err(());
        }
        extra = extra.saturating_add(1);
    }
    if rot.max_rotated_files == 0 {
        if remove_if_exists(&rot.path).is_err() {
            counters.io_errors.fetch_add(1, Ordering::Release);
            return Err(());
        }
    } else {
        if remove_if_exists(&rotated_path(&rot.path, rot.max_rotated_files)).is_err() {
            counters.io_errors.fetch_add(1, Ordering::Release);
            return Err(());
        }
        for idx in (1..rot.max_rotated_files).rev() {
            let src = rotated_path(&rot.path, idx);
            let dst = rotated_path(&rot.path, idx + 1);
            if rename_if_exists(&src, &dst).is_err() {
                counters.io_errors.fetch_add(1, Ordering::Release);
                return Err(());
            }
        }
        let first_backup = rotated_path(&rot.path, 1);
        if rename_if_exists(&rot.path, &first_backup).is_err() {
            counters.io_errors.fetch_add(1, Ordering::Release);
            return Err(());
        }
    }
    match OpenOptions::new().create(true).append(true).open(&rot.path) {
        Ok(fresh) => {
            *writer = BufWriter::with_capacity(buffer_bytes, fresh);
            counters.rotations.fetch_add(1, Ordering::Release);
            Ok(())
        }
        Err(_) => {
            counters.io_errors.fetch_add(1, Ordering::Release);
            Err(())
        }
    }
}

fn writer_loop(
    file: File,
    initial_bytes: u64,
    buffer_bytes: usize,
    sync_on_flush: bool,
    rotation: Option<RotationPolicy>,
    rx: mpsc::Receiver<WalCommand>,
    counters: &SharedCounters,
) {
    let mut writer = BufWriter::with_capacity(buffer_bytes, file);
    let mut active_bytes = initial_bytes;
    while let Ok(cmd) = rx.recv() {
        match cmd {
            WalCommand::Write(payload) => {
                let len = u64::try_from(payload.len()).unwrap_or(u64::MAX);
                if let Some(ref rot) = rotation {
                    if active_bytes > 0
                        && active_bytes.saturating_add(len) > rot.max_bytes
                        && rotate_writer(&mut writer, buffer_bytes, sync_on_flush, rot, counters)
                            .is_ok()
                    {
                        active_bytes = 0;
                    }
                }
                if writer.write_all(&payload).is_ok() {
                    active_bytes = active_bytes.saturating_add(len);
                    counters.written.fetch_add(1, Ordering::Release);
                    counters.bytes_written.fetch_add(len, Ordering::Release);
                } else {
                    counters.io_errors.fetch_add(1, Ordering::Release);
                }
            }
            WalCommand::Flush(ack) => {
                let res = flush_writer(&mut writer, sync_on_flush, counters);
                let _ = ack.send(res);
            }
            WalCommand::Shutdown(ack) => {
                let res = flush_writer(&mut writer, sync_on_flush, counters);
                let _ = ack.send(res);
                return;
            }
        }
    }
    // Channel disconnected without explicit Shutdown: flush any remaining bytes.
    let _ = flush_writer(&mut writer, sync_on_flush, counters);
}

fn flush_writer(
    writer: &mut BufWriter<File>,
    sync_on_flush: bool,
    counters: &SharedCounters,
) -> Result<(), String> {
    writer.flush().map_err(|err| {
        counters.io_errors.fetch_add(1, Ordering::Release);
        format!("flush: {err}")
    })?;
    if sync_on_flush {
        writer.get_ref().sync_data().map_err(|err| {
            counters.io_errors.fetch_add(1, Ordering::Release);
            format!("sync_data: {err}")
        })?;
    }
    counters.flushes.fetch_add(1, Ordering::Release);
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn read_chain(base: &Path, max_rotated: usize) -> Vec<String> {
        let mut lines = Vec::new();
        for idx in (1..=max_rotated).rev() {
            let backup = rotated_path(base, idx);
            if backup.exists() {
                let text = std::fs::read_to_string(&backup).expect("read backup");
                lines.extend(text.lines().map(str::to_owned));
            }
        }
        if base.exists() {
            let text = std::fs::read_to_string(base).expect("read active");
            lines.extend(text.lines().map(str::to_owned));
        }
        lines
    }

    #[test]
    fn rotation_preserves_order_bounds_backups_and_recovers_oversized_file() {
        let dir = tempfile::tempdir().expect("tempdir");
        let base = dir.path().join("telemetry.jsonl");

        assert!(matches!(
            AsyncWalSink::open(&base, AsyncWalConfig::paper_default().with_rotation(0, 3)),
            Err(AsyncWalError::InvalidConfig(_))
        ));

        // Each line is 16 bytes ("seq=00000000000\n"). Limit 48 bytes -> 3 lines per file.
        let cfg = AsyncWalConfig::new(64, 128, false).with_rotation(48, 2);
        let sink = AsyncWalSink::open(&base, cfg).expect("open rotating sink");
        for i in 0..14u64 {
            sink.write_line(&format!("seq={i:011}")).expect("write");
        }
        let stats = sink.shutdown().expect("shutdown");
        assert_eq!(stats.enqueued, 14);
        assert_eq!(stats.written, 14);
        assert_eq!(stats.io_errors, 0);
        assert_eq!(stats.rotations, 4);

        assert!(base.exists());
        assert!(rotated_path(&base, 1).exists());
        assert!(rotated_path(&base, 2).exists());
        assert!(!rotated_path(&base, 3).exists());

        // Retained files hold the exact contiguous tail:
        // .2 = [6,7,8], .1 = [9,10,11], active = [12,13].
        let retained = read_chain(&base, 2);
        let expected: Vec<String> = (6..14u64).map(|i| format!("seq={i:011}")).collect();
        assert_eq!(retained, expected);

        // Reopen with smaller limit (16 bytes): existing active file (32 bytes) must rotate on next write.
        let reopened = AsyncWalSink::open(
            &base,
            AsyncWalConfig::new(64, 128, false).with_rotation(16, 1),
        )
        .expect("reopen");
        reopened.write_line("seq=00000000014").expect("write");
        let stats2 = reopened.shutdown().expect("shutdown reopened");
        assert_eq!(stats2.rotations, 1);
        assert_eq!(stats2.io_errors, 0);
        assert!(rotated_path(&base, 1).exists());
        assert!(!rotated_path(&base, 2).exists());
        assert_eq!(
            read_chain(&base, 1),
            vec!["seq=00000000012", "seq=00000000013", "seq=00000000014"]
        );
    }

    #[test]
    fn rotation_with_zero_backups_and_drop_shutdown_flushes_cleanly() {
        let dir = tempfile::tempdir().expect("tempdir");
        let base = dir.path().join("ephemeral.jsonl");
        {
            let sink = AsyncWalSink::open(
                &base,
                AsyncWalConfig::new(32, 64, false).with_rotation(32, 0),
            )
            .expect("open");
            for i in 0..5u64 {
                sink.write_line(&format!("row={i:011}")).expect("write");
            }
        }
        assert!(base.exists());
        assert!(!rotated_path(&base, 1).exists());
        let text = std::fs::read_to_string(&base).expect("read");
        assert_eq!(text.lines().collect::<Vec<_>>(), vec!["row=00000000004"]);
    }
}
