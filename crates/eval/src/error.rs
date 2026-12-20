//! Typed error enum for fail-closed scientific evaluation APIs.

use std::fmt;

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum EvalError {
    InsufficientData,
    DimensionMismatch,
    NonFiniteInput,
    SingularMatrix,
    InvalidConfig,
}

impl fmt::Display for EvalError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::InsufficientData => write!(f, "insufficient observations"),
            Self::DimensionMismatch => write!(f, "matrix or vector dimension mismatch"),
            Self::NonFiniteInput => write!(f, "non-finite input value"),
            Self::SingularMatrix => write!(f, "singular matrix"),
            Self::InvalidConfig => write!(f, "invalid evaluation configuration"),
        }
    }
}

impl std::error::Error for EvalError {}
