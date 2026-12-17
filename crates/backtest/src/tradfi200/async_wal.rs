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
}

impl AsyncWalConfig {
    pub const fn new(channel_capacity: usize, buffer_bytes: usize, sync_on_flush: bool) -> Self {
        Self {
            channel_capacity,
            buffer_bytes,
            sync_on_flush,
        }
    }

    pub const fn paper_default() -> Self {
        Self {
            channel_capacity: 4096,
            buffer_bytes: 64 * 1024,
            sync_on_flush: false,
        }
    }

    pub const fn durable_wal() -> Self {
        Self {
            channel_capacity: 4096,
            buffer_bytes: 64 * 1024,
            sync_on_flush: true,
        }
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
    pub io_errors: u64,
}

#[derive(Default)]
struct SharedCounters {
    enqueued: AtomicU64,
    written: AtomicU64,
    dropped: AtomicU64,
    bytes_written: AtomicU64,
    flushes: AtomicU64,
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

        let (tx, rx) = mpsc::sync_channel::<WalCommand>(config.channel_capacity);
        let counters = Arc::new(SharedCounters::default());
        let worker_counters = Arc::clone(&counters);
        let buffer_bytes = config.buffer_bytes;
        let sync_on_flush = config.sync_on_flush;

        let handle = thread::Builder::new()
            .name("tradfi200-wal".to_owned())
            .spawn(move || {
                writer_loop(file, buffer_bytes, sync_on_flush, rx, &worker_counters);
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

fn writer_loop(
    file: File,
    buffer_bytes: usize,
    sync_on_flush: bool,
    rx: mpsc::Receiver<WalCommand>,
    counters: &SharedCounters,
) {
    let mut writer = BufWriter::with_capacity(buffer_bytes, file);
    while let Ok(cmd) = rx.recv() {
        match cmd {
            WalCommand::Write(payload) => {
                let len = payload.len() as u64;
                if writer.write_all(&payload).is_ok() {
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
