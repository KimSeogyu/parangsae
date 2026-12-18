//! Pure Binance Portfolio Margin (`/papi/v1`) read-only and cancel-all codec,
//! account-to-ledger reconciler, and Shadow Live watchdog runner.
//!
//! No socket, HTTP transport, clock read, environment lookup, or live order
//! submission route exists in this module. Order placement (`POST`) is absent
//! in non-test builds:
//!
//! ```compile_fail
//! let _ = parangsae_execution::papi::PapiMethod::Post;
//! ```
//!
//! Signed requests carry data only and expose no network send method:
//!
//! ```compile_fail
//! fn submit_live(req: parangsae_execution::papi::PapiSignedRequest) {
//!     req.send();
//! }
//! ```

#![forbid(unsafe_code)]
#![deny(clippy::float_arithmetic)]
#![deny(clippy::cast_precision_loss)]

pub mod codec;
pub mod reconcile;
pub mod shadow;

pub use codec::{
    hmac_sha256, hmac_sha256_hex, parse_api_restrictions, parse_decimal_ticks,
    parse_margin_interest_history, parse_papi_account, parse_papi_balances,
    parse_papi_um_positions, sign_cancel_all_margin_open_orders, sign_cancel_all_um_open_orders,
    sign_get_account, sign_get_api_restrictions, sign_get_balance,
    sign_get_margin_interest_history, sign_get_um_position_risk, PapiAccountSnapshot,
    PapiAccountStatus, PapiApiRestrictions, PapiAssetBalance, PapiCodecError, PapiCredentials,
    PapiMarginInterestRecord, PapiMethod, PapiRestrictionError, PapiSignedRequest, PapiUmPosition,
};
pub use reconcile::{
    reconcile_account, DriftReason, PapiReconcileError, ReconcileTolerance, ReconciliationReport,
    ReconciliationVerdict, SymbolDrift,
};
pub use shadow::{
    decode_shadow_frames, encode_shadow_frame, AlertSeverity, OpsAlert, PmShadowRunner,
    ShadowClock, ShadowConfig, ShadowJournalRecord, ShadowMarketEvent, ShadowMarketOutcome,
    ShadowReconcileOutcome, ShadowRunnerError, ShadowStepOutput, ShadowSymbolQuote,
    ShadowTickOutcome, ShadowWalError, DEFAULT_HEARTBEAT_TIMEOUT_US, DEFAULT_RECV_WINDOW_MS,
    MAX_SHADOW_FRAME_BYTES, SHADOW_WAL_END, SHADOW_WAL_MAGIC,
};
