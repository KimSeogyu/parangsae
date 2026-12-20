#![forbid(unsafe_code)]
#![deny(clippy::float_arithmetic)]
#![deny(clippy::cast_precision_loss)]
#![cfg_attr(not(test), deny(clippy::unwrap_used))]
#![cfg_attr(not(test), deny(clippy::expect_used))]

use std::fmt;

use parangsae_core::UtcDate;

pub mod atomic;
pub mod ledger;
pub mod provenance;

pub use atomic::write_file_atomic;
pub use ledger::{append_idempotent, read_rows, AppendOutcome, LedgerRow};
pub use provenance::{combined_source_sha256, SourceProvenance};

#[derive(Debug)]
pub enum ForwardLedgerError {
    InvalidDate,
    CorruptRow { line: usize, reason: String },
    Conflict { as_of_date: UtcDate },
    Io(String),
    Codec(String),
}

impl fmt::Display for ForwardLedgerError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::InvalidDate => write!(f, "forward ledger row has invalid as_of_date"),
            Self::CorruptRow { line, reason } => {
                write!(f, "corrupt forward ledger row at line {line}: {reason}")
            }
            Self::Conflict { as_of_date } => {
                write!(
                    f,
                    "forward ledger conflict for {as_of_date}: existing row has different state"
                )
            }
            Self::Io(msg) => write!(f, "forward ledger io error: {msg}"),
            Self::Codec(msg) => write!(f, "forward ledger codec error: {msg}"),
        }
    }
}

impl std::error::Error for ForwardLedgerError {}
