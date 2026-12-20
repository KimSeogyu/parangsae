//! Public-market live polling paper runners.
//!
//! Isolated from pure backtest libraries so `parangsae-backtest` carries zero
//! `net` effect. Zero API keys, zero signed requests, zero live-order routes.

#![forbid(unsafe_code)]
#![deny(clippy::float_arithmetic)]
#![deny(clippy::cast_precision_loss)]
