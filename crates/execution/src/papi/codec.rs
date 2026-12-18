//! Pure Binance Portfolio Margin `/papi/v1` request signer and fixed-point codec.
//!
//! No transport, socket, clock, or environment read exists in this module.
//! Every decimal value is parsed into scale-`10^8` fixed-point `i64` ticks
//! using exact integer arithmetic.

use std::fmt;

use parangsae_core::{Symbol, SCALE};
use serde::{Deserialize, Serialize};

use crate::authority::MAX_RECV_WINDOW_MS;
use crate::signing::{credentials_valid, API_KEY_HEADER_NAME};

pub use crate::signing::{hmac_sha256, hmac_sha256_hex};

const MAX_JSON_BYTES: usize = 1_048_576;
const TICKS_PER_BPS_RATIO: i64 = 10_000;
/// Binance `/papi/v1/account` sentinel (`"99999999"`, scale `10^8`) returned
/// for `uniMMR` when `accountMaintMargin == 0`.
const BINANCE_UNI_MMR_INFINITE_TICKS: i64 = 9_999_999_900_000_000;

/// HTTP methods supported by the read-only and cancel-all `/papi/v1` codec.
///
/// Order submission (`Post`) is intentionally absent from non-test builds.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum PapiMethod {
    Get,
    Delete,
    #[cfg(test)]
    Post,
}

impl PapiMethod {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Get => "GET",
            Self::Delete => "DELETE",
            #[cfg(test)]
            Self::Post => "POST",
        }
    }
}

/// Caller-injected `/papi/v1` signing credentials.
///
/// Never reads files or process configuration. `Debug` output is redacted and
/// never prints either key or secret bytes.
pub struct PapiCredentials<'a> {
    api_key: &'a str,
    api_secret: &'a [u8],
}

impl<'a> PapiCredentials<'a> {
    pub fn new(api_key: &'a str, api_secret: &'a [u8]) -> Result<Self, PapiCodecError> {
        if !credentials_valid(api_key, api_secret) {
            return Err(PapiCodecError::InvalidCredentials);
        }
        Ok(Self {
            api_key,
            api_secret,
        })
    }

    pub fn from_str_pair(api_key: &'a str, api_secret: &'a str) -> Result<Self, PapiCodecError> {
        Self::new(api_key, api_secret.as_bytes())
    }
}

impl fmt::Debug for PapiCredentials<'_> {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("PapiCredentials([redacted])")
    }
}

/// Immutable signed `/papi/v1` request data.
///
/// Fields are private so callers cannot substitute an arbitrary endpoint path
/// or HTTP method. `Debug` formatting redacts the API key header.
#[derive(Clone, PartialEq, Eq)]
pub struct PapiSignedRequest {
    method: PapiMethod,
    path: &'static str,
    unsigned_query: String,
    query_with_signature: String,
    api_key_header: (&'static str, String),
}

impl PapiSignedRequest {
    pub const fn method(&self) -> PapiMethod {
        self.method
    }

    pub const fn path(&self) -> &'static str {
        self.path
    }

    pub fn unsigned_query(&self) -> &str {
        &self.unsigned_query
    }

    pub fn query_with_signature(&self) -> &str {
        &self.query_with_signature
    }

    pub fn api_key_header(&self) -> (&'static str, &str) {
        (self.api_key_header.0, &self.api_key_header.1)
    }
}

impl fmt::Debug for PapiSignedRequest {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("PapiSignedRequest")
            .field("method", &self.method)
            .field("path", &self.path)
            .field("api_key_header", &(API_KEY_HEADER_NAME, "[redacted]"))
            .finish_non_exhaustive()
    }
}

/// Signed `GET /papi/v1/account` request.
pub fn sign_get_account(
    creds: &PapiCredentials<'_>,
    timestamp_ms: u64,
    recv_window_ms: u32,
) -> Result<PapiSignedRequest, PapiCodecError> {
    build_signed_request(
        PapiMethod::Get,
        "/papi/v1/account",
        None,
        creds,
        timestamp_ms,
        recv_window_ms,
    )
}

/// Signed `GET /papi/v1/balance` request.
pub fn sign_get_balance(
    creds: &PapiCredentials<'_>,
    timestamp_ms: u64,
    recv_window_ms: u32,
) -> Result<PapiSignedRequest, PapiCodecError> {
    build_signed_request(
        PapiMethod::Get,
        "/papi/v1/balance",
        None,
        creds,
        timestamp_ms,
        recv_window_ms,
    )
}

/// Signed `GET /papi/v1/um/positionRisk` request, optionally filtered to one symbol.
pub fn sign_get_um_position_risk(
    creds: &PapiCredentials<'_>,
    symbol: Option<&Symbol>,
    timestamp_ms: u64,
    recv_window_ms: u32,
) -> Result<PapiSignedRequest, PapiCodecError> {
    let prefix = symbol.map(|sym| format!("symbol={sym}"));
    build_signed_request(
        PapiMethod::Get,
        "/papi/v1/um/positionRisk",
        prefix.as_deref(),
        creds,
        timestamp_ms,
        recv_window_ms,
    )
}

pub fn sign_get_api_restrictions(
    creds: &PapiCredentials<'_>,
    timestamp_ms: u64,
    recv_window_ms: u32,
) -> Result<PapiSignedRequest, PapiCodecError> {
    build_signed_request(
        PapiMethod::Get,
        "/sapi/v1/account/apiRestrictions",
        None,
        creds,
        timestamp_ms,
        recv_window_ms,
    )
}

pub fn sign_get_margin_interest_history(
    creds: &PapiCredentials<'_>,
    asset: Option<&str>,
    start_time_ms: Option<u64>,
    size: Option<u16>,
    timestamp_ms: u64,
    recv_window_ms: u32,
) -> Result<PapiSignedRequest, PapiCodecError> {
    let mut params = Vec::with_capacity(3);
    if let Some(asset) = asset {
        validate_asset_name(asset)?;
        params.push(format!("asset={asset}"));
    }
    if let Some(start_time_ms) = start_time_ms {
        params.push(format!("startTime={start_time_ms}"));
    }
    if let Some(size) = size {
        if !(1..=100).contains(&size) {
            return Err(PapiCodecError::InvalidField("size"));
        }
        params.push(format!("size={size}"));
    }
    let prefix = (!params.is_empty()).then(|| params.join("&"));
    build_signed_request(
        PapiMethod::Get,
        "/papi/v1/margin/marginInterestHistory",
        prefix.as_deref(),
        creds,
        timestamp_ms,
        recv_window_ms,
    )
}

/// Signed `DELETE /papi/v1/um/allOpenOrders` emergency cancel-all request.
pub fn sign_cancel_all_um_open_orders(
    creds: &PapiCredentials<'_>,
    symbol: &Symbol,
    timestamp_ms: u64,
    recv_window_ms: u32,
) -> Result<PapiSignedRequest, PapiCodecError> {
    let prefix = format!("symbol={symbol}");
    build_signed_request(
        PapiMethod::Delete,
        "/papi/v1/um/allOpenOrders",
        Some(&prefix),
        creds,
        timestamp_ms,
        recv_window_ms,
    )
}

/// Signed `DELETE /papi/v1/margin/allOpenOrders` emergency cancel-all request.
pub fn sign_cancel_all_margin_open_orders(
    creds: &PapiCredentials<'_>,
    symbol: &Symbol,
    timestamp_ms: u64,
    recv_window_ms: u32,
) -> Result<PapiSignedRequest, PapiCodecError> {
    let prefix = format!("symbol={symbol}");
    build_signed_request(
        PapiMethod::Delete,
        "/papi/v1/margin/allOpenOrders",
        Some(&prefix),
        creds,
        timestamp_ms,
        recv_window_ms,
    )
}

fn build_signed_request(
    method: PapiMethod,
    path: &'static str,
    params_prefix: Option<&str>,
    creds: &PapiCredentials<'_>,
    timestamp_ms: u64,
    recv_window_ms: u32,
) -> Result<PapiSignedRequest, PapiCodecError> {
    if timestamp_ms == 0 {
        return Err(PapiCodecError::InvalidTimestamp);
    }
    if !(1..=MAX_RECV_WINDOW_MS).contains(&recv_window_ms) {
        return Err(PapiCodecError::InvalidRecvWindow);
    }
    let unsigned_query = match params_prefix {
        Some(prefix) => format!("{prefix}&recvWindow={recv_window_ms}&timestamp={timestamp_ms}"),
        None => format!("recvWindow={recv_window_ms}&timestamp={timestamp_ms}"),
    };
    let signature = hmac_sha256_hex(creds.api_secret, unsigned_query.as_bytes());
    let query_with_signature = format!("{unsigned_query}&signature={signature}");
    Ok(PapiSignedRequest {
        method,
        path,
        unsigned_query,
        query_with_signature,
        api_key_header: (API_KEY_HEADER_NAME, creds.api_key.to_owned()),
    })
}

/// Parses an exact base-10 decimal string into signed scale-`10^8` `i64` ticks.
///
/// Rejects empty strings, leading/trailing whitespace, scientific notation,
/// NaN/Inf tokens, leading `+`, more than 8 fractional digits, and `i64`
/// overflow. Zero floating-point arithmetic is used.
pub fn parse_decimal_ticks(raw: &str) -> Result<i64, PapiCodecError> {
    if raw.is_empty() {
        return Err(PapiCodecError::EmptyDecimal);
    }
    if raw.trim() != raw {
        return Err(PapiCodecError::InvalidDecimal);
    }
    let (negative, unsigned) = match raw.strip_prefix('-') {
        Some(rest) => {
            if rest.is_empty() {
                return Err(PapiCodecError::InvalidDecimal);
            }
            (true, rest)
        }
        None => (false, raw),
    };
    let (int_part, frac_part) = match unsigned.split_once('.') {
        Some((int_part, frac_part)) => {
            if int_part.is_empty() || frac_part.is_empty() || frac_part.contains('.') {
                return Err(PapiCodecError::InvalidDecimal);
            }
            (int_part, frac_part)
        }
        None => (unsigned, ""),
    };
    if !int_part.bytes().all(|b| b.is_ascii_digit())
        || !frac_part.bytes().all(|b| b.is_ascii_digit())
    {
        return Err(PapiCodecError::InvalidDecimal);
    }
    if frac_part.len() > 8 {
        return Err(PapiCodecError::ExcessPrecision);
    }

    let mut frac_val: i128 = 0;
    for byte in frac_part.bytes() {
        frac_val = frac_val * 10 + i128::from(byte - b'0');
    }
    for _ in frac_part.len()..8 {
        frac_val *= 10;
    }

    let int_trimmed = int_part.trim_start_matches('0');
    let int_val: i128 = if int_trimmed.is_empty() {
        0
    } else {
        int_trimmed
            .parse::<i128>()
            .map_err(|_| PapiCodecError::DecimalOverflow)?
    };

    let mut scaled = int_val
        .checked_mul(SCALE)
        .ok_or(PapiCodecError::DecimalOverflow)?
        .checked_add(frac_val)
        .ok_or(PapiCodecError::DecimalOverflow)?;

    if negative {
        scaled = scaled
            .checked_neg()
            .ok_or(PapiCodecError::DecimalOverflow)?;
    }

    i64::try_from(scaled).map_err(|_| PapiCodecError::DecimalOverflow)
}

/// Account status reported by `GET /papi/v1/account`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum PapiAccountStatus {
    Normal,
    MarginCall,
    SupplyMargin,
    ReduceOnly,
    ActiveLiquidation,
    ForceLiquidation,
    Bankrupted,
    Other(String),
}

impl PapiAccountStatus {
    pub fn parse(raw: &str) -> Result<Self, PapiCodecError> {
        if raw.is_empty() || !raw.bytes().all(|b| b.is_ascii_graphic()) {
            return Err(PapiCodecError::InvalidField("accountStatus"));
        }
        Ok(match raw {
            "NORMAL" => Self::Normal,
            "MARGIN_CALL" => Self::MarginCall,
            "SUPPLY_MARGIN" => Self::SupplyMargin,
            "REDUCE_ONLY" => Self::ReduceOnly,
            "ACTIVE_LIQUIDATION" => Self::ActiveLiquidation,
            "FORCE_LIQUIDATION" => Self::ForceLiquidation,
            "BANKRUPTED" => Self::Bankrupted,
            other => Self::Other(other.to_owned()),
        })
    }

    pub const fn is_normal(&self) -> bool {
        matches!(self, Self::Normal)
    }

    pub fn as_str(&self) -> &str {
        match self {
            Self::Normal => "NORMAL",
            Self::MarginCall => "MARGIN_CALL",
            Self::SupplyMargin => "SUPPLY_MARGIN",
            Self::ReduceOnly => "REDUCE_ONLY",
            Self::ActiveLiquidation => "ACTIVE_LIQUIDATION",
            Self::ForceLiquidation => "FORCE_LIQUIDATION",
            Self::Bankrupted => "BANKRUPTED",
            Self::Other(raw) => raw.as_str(),
        }
    }
}

/// Parsed snapshot from `GET /papi/v1/account`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PapiAccountSnapshot {
    /// Unified maintenance margin ratio in basis points (`25_000` = 2.50x).
    /// `None` when the exchange reports no active maintenance margin requirement.
    pub uni_mmr_bps: Option<u64>,
    pub account_equity_ticks: i64,
    pub actual_equity_ticks: i64,
    pub total_maint_margin_ticks: i64,
    pub account_status: PapiAccountStatus,
}

/// Parsed asset balance row from `GET /papi/v1/balance`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PapiAssetBalance {
    pub asset: String,
    pub cross_margin_free: i64,
    pub cross_margin_locked: i64,
    pub cross_margin_borrowed: i64,
    pub cross_margin_interest: i64,
    pub um_wallet_balance: i64,
    pub um_unrealized_pnl: i64,
}

impl PapiAssetBalance {
    /// Signed wallet balance across Cross Margin and USD-M wallets, in `10^8` ticks.
    ///
    /// Computed without unrealized PnL so it matches `PmCarryLedger::state().usdt_balance`:
    /// `(cross_margin_free + cross_margin_locked - cross_margin_borrowed - cross_margin_interest) + um_wallet_balance`.
    pub fn net_usdt_wallet_ticks(&self) -> Result<i64, PapiCodecError> {
        let total = i128::from(self.cross_margin_free)
            .checked_add(i128::from(self.cross_margin_locked))
            .and_then(|v| v.checked_sub(i128::from(self.cross_margin_borrowed)))
            .and_then(|v| v.checked_sub(i128::from(self.cross_margin_interest)))
            .and_then(|v| v.checked_add(i128::from(self.um_wallet_balance)))
            .ok_or(PapiCodecError::DecimalOverflow)?;
        i64::try_from(total).map_err(|_| PapiCodecError::DecimalOverflow)
    }

    /// Net Cross Margin spot holdings in `10^8` lots:
    /// `cross_margin_free + cross_margin_locked - cross_margin_borrowed`.
    pub fn net_spot_qty_ticks(&self) -> Result<i64, PapiCodecError> {
        let total = i128::from(self.cross_margin_free)
            .checked_add(i128::from(self.cross_margin_locked))
            .and_then(|v| v.checked_sub(i128::from(self.cross_margin_borrowed)))
            .ok_or(PapiCodecError::DecimalOverflow)?;
        i64::try_from(total).map_err(|_| PapiCodecError::DecimalOverflow)
    }
}

/// Parsed USD-M futures position row from `GET /papi/v1/um/positionRisk`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PapiUmPosition {
    pub symbol: Symbol,
    /// Signed quantity in `10^8` lots (`< 0` is short, `> 0` is long).
    pub position_amt: i64,
    pub entry_price: i64,
    pub mark_price: i64,
    pub unrealized_profit: i64,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct WirePapiAccount {
    #[serde(default, rename = "uniMMR")]
    uni_mmr: Option<String>,
    account_equity: String,
    actual_equity: String,
    #[serde(rename = "accountMaintMargin", alias = "totalMaintMargin")]
    total_maint_margin: String,
    account_status: String,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct WirePapiBalance {
    asset: String,
    cross_margin_free: String,
    cross_margin_locked: String,
    #[serde(default)]
    cross_margin_borrowed: Option<String>,
    #[serde(default)]
    cross_margin_interest: Option<String>,
    um_wallet_balance: String,
    #[serde(default, rename = "umUnrealizedPNL", alias = "umUnrealizedPnl")]
    um_unrealized_pnl: Option<String>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct WirePapiUmPosition {
    symbol: String,
    position_amt: String,
    entry_price: String,
    mark_price: String,
    #[serde(rename = "unRealizedProfit", alias = "unrealizedProfit")]
    unrealized_profit: String,
    #[serde(default)]
    position_side: Option<String>,
}

/// Parses a `GET /papi/v1/account` JSON payload into a validated [`PapiAccountSnapshot`].
pub fn parse_papi_account(json: &str) -> Result<PapiAccountSnapshot, PapiCodecError> {
    check_payload_len(json)?;
    let wire: WirePapiAccount =
        serde_json::from_str(json).map_err(|_| PapiCodecError::InvalidJson)?;
    let account_equity_ticks = parse_decimal_ticks(&wire.account_equity)?;
    let actual_equity_ticks = parse_decimal_ticks(&wire.actual_equity)?;
    let total_maint_margin_ticks =
        parse_non_negative_decimal(&wire.total_maint_margin, "accountMaintMargin")?;
    let account_status = PapiAccountStatus::parse(&wire.account_status)?;

    let uni_mmr_bps = if total_maint_margin_ticks == 0 {
        match wire.uni_mmr.as_deref() {
            None | Some("") => None,
            Some(raw) => {
                let ratio_ticks = parse_non_negative_decimal(raw, "uniMMR")?;
                if ratio_ticks == 0 || ratio_ticks == BINANCE_UNI_MMR_INFINITE_TICKS {
                    None
                } else {
                    return Err(PapiCodecError::InvalidField("uniMMR"));
                }
            }
        }
    } else {
        match wire.uni_mmr.as_deref() {
            None | Some("") => return Err(PapiCodecError::InvalidField("uniMMR")),
            Some(raw) => {
                let ratio_ticks = parse_non_negative_decimal(raw, "uniMMR")?;
                if ratio_ticks >= BINANCE_UNI_MMR_INFINITE_TICKS {
                    return Err(PapiCodecError::InvalidField("uniMMR"));
                }
                // Floor conservatively so uniMMR is never overstated.
                let bps = u64::try_from(ratio_ticks / TICKS_PER_BPS_RATIO)
                    .map_err(|_| PapiCodecError::DecimalOverflow)?;
                Some(bps)
            }
        }
    };

    Ok(PapiAccountSnapshot {
        uni_mmr_bps,
        account_equity_ticks,
        actual_equity_ticks,
        total_maint_margin_ticks,
        account_status,
    })
}

/// Parses a `GET /papi/v1/balance` JSON array into validated [`PapiAssetBalance`] records.
pub fn parse_papi_balances(json: &str) -> Result<Vec<PapiAssetBalance>, PapiCodecError> {
    check_payload_len(json)?;
    let rows: Vec<WirePapiBalance> =
        serde_json::from_str(json).map_err(|_| PapiCodecError::InvalidJson)?;
    let mut out = Vec::with_capacity(rows.len());
    for row in rows {
        validate_asset_name(&row.asset)?;
        let cross_margin_free =
            parse_non_negative_decimal(&row.cross_margin_free, "crossMarginFree")?;
        let cross_margin_locked =
            parse_non_negative_decimal(&row.cross_margin_locked, "crossMarginLocked")?;
        let cross_margin_borrowed = parse_optional_non_negative_decimal(
            row.cross_margin_borrowed.as_deref(),
            "crossMarginBorrowed",
        )?;
        let cross_margin_interest = parse_optional_non_negative_decimal(
            row.cross_margin_interest.as_deref(),
            "crossMarginInterest",
        )?;
        let um_wallet_balance = parse_decimal_ticks(&row.um_wallet_balance)?;
        let um_unrealized_pnl = parse_optional_signed_decimal(row.um_unrealized_pnl.as_deref())?;
        out.push(PapiAssetBalance {
            asset: row.asset,
            cross_margin_free,
            cross_margin_locked,
            cross_margin_borrowed,
            cross_margin_interest,
            um_wallet_balance,
            um_unrealized_pnl,
        });
    }
    Ok(out)
}

/// Parses a `GET /papi/v1/um/positionRisk` JSON array into validated [`PapiUmPosition`] records.
pub fn parse_papi_um_positions(json: &str) -> Result<Vec<PapiUmPosition>, PapiCodecError> {
    check_payload_len(json)?;
    let rows: Vec<WirePapiUmPosition> =
        serde_json::from_str(json).map_err(|_| PapiCodecError::InvalidJson)?;
    let mut out = Vec::with_capacity(rows.len());
    for row in rows {
        if let Some(side) = row.position_side.as_deref() {
            if side != "BOTH" {
                return Err(PapiCodecError::UnsupportedPositionSide);
            }
        }
        let symbol =
            Symbol::new(&row.symbol).map_err(|_| PapiCodecError::InvalidField("symbol"))?;
        let position_amt = parse_decimal_ticks(&row.position_amt)?;
        let entry_price = parse_non_negative_decimal(&row.entry_price, "entryPrice")?;
        let mark_price = parse_non_negative_decimal(&row.mark_price, "markPrice")?;
        let unrealized_profit = parse_decimal_ticks(&row.unrealized_profit)?;
        out.push(PapiUmPosition {
            symbol,
            position_amt,
            entry_price,
            mark_price,
            unrealized_profit,
        });
    }
    Ok(out)
}

/// Parsed API key capability flags from `GET /sapi/v1/account/apiRestrictions`.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct PapiApiRestrictions {
    pub ip_restrict: bool,
    pub enable_reading: bool,
    pub enable_withdrawals: bool,
    pub enable_internal_transfer: bool,
    pub permits_universal_transfer: bool,
    pub enable_spot_and_margin_trading: bool,
    pub enable_futures: bool,
    pub enable_portfolio_margin_trading: bool,
}

/// Violation reported by [`PapiApiRestrictions::assert_shadow_safe`].
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum PapiRestrictionError {
    WithdrawalsEnabled,
    IpRestrictionDisabled,
    ReadingDisabled,
    TransferEnabled,
    TradingEnabledInReadOnlyMode(&'static str),
}

impl fmt::Display for PapiRestrictionError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::WithdrawalsEnabled => f.write_str("API key must not enable withdrawals"),
            Self::IpRestrictionDisabled => {
                f.write_str("API key must enforce IP allowlist restriction")
            }
            Self::ReadingDisabled => f.write_str("API key must enable reading"),
            Self::TransferEnabled => f.write_str("API key must not enable fund transfers"),
            Self::TradingEnabledInReadOnlyMode(flag) => {
                write!(
                    f,
                    "read-only shadow mode refuses trading permission: {flag}"
                )
            }
        }
    }
}

impl std::error::Error for PapiRestrictionError {}

impl PapiApiRestrictions {
    /// Verifies that the API key satisfies Shadow Live hygiene rules.
    ///
    /// Withdrawals, unrestricted IPs, disabled reading, and transfer flags are
    /// always refused. When `require_read_only` is `true`, every trading flag
    /// (`enablePortfolioMarginTrading`, `enableFutures`,
    /// `enableSpotAndMarginTrading`) is also refused.
    pub const fn assert_shadow_safe(
        &self,
        require_read_only: bool,
    ) -> Result<(), PapiRestrictionError> {
        if self.enable_withdrawals {
            return Err(PapiRestrictionError::WithdrawalsEnabled);
        }
        if !self.ip_restrict {
            return Err(PapiRestrictionError::IpRestrictionDisabled);
        }
        if !self.enable_reading {
            return Err(PapiRestrictionError::ReadingDisabled);
        }
        if self.enable_internal_transfer || self.permits_universal_transfer {
            return Err(PapiRestrictionError::TransferEnabled);
        }
        if require_read_only {
            if self.enable_portfolio_margin_trading {
                return Err(PapiRestrictionError::TradingEnabledInReadOnlyMode(
                    "enablePortfolioMarginTrading",
                ));
            }
            if self.enable_futures {
                return Err(PapiRestrictionError::TradingEnabledInReadOnlyMode(
                    "enableFutures",
                ));
            }
            if self.enable_spot_and_margin_trading {
                return Err(PapiRestrictionError::TradingEnabledInReadOnlyMode(
                    "enableSpotAndMarginTrading",
                ));
            }
        }
        Ok(())
    }
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct WireApiRestrictions {
    ip_restrict: bool,
    enable_reading: bool,
    enable_withdrawals: bool,
    #[serde(default)]
    enable_internal_transfer: bool,
    #[serde(default)]
    permits_universal_transfer: bool,
    enable_spot_and_margin_trading: bool,
    enable_futures: bool,
    #[serde(default)]
    enable_portfolio_margin_trading: bool,
}

/// Parses a `GET /sapi/v1/account/apiRestrictions` JSON payload.
pub fn parse_api_restrictions(json: &str) -> Result<PapiApiRestrictions, PapiCodecError> {
    check_payload_len(json)?;
    let wire: WireApiRestrictions =
        serde_json::from_str(json).map_err(|_| PapiCodecError::InvalidJson)?;
    Ok(PapiApiRestrictions {
        ip_restrict: wire.ip_restrict,
        enable_reading: wire.enable_reading,
        enable_withdrawals: wire.enable_withdrawals,
        enable_internal_transfer: wire.enable_internal_transfer,
        permits_universal_transfer: wire.permits_universal_transfer,
        enable_spot_and_margin_trading: wire.enable_spot_and_margin_trading,
        enable_futures: wire.enable_futures,
        enable_portfolio_margin_trading: wire.enable_portfolio_margin_trading,
    })
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct PapiMarginInterestRecord {
    pub tx_id: u64,
    pub asset: String,
    pub interest_ticks: i64,
    pub interest_rate_ticks: i64,
    pub principal_ticks: i64,
    pub interest_accrued_time_ms: u64,
    pub interest_type: String,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct WireMarginInterestRow {
    tx_id: u64,
    asset: String,
    interest: String,
    interest_rate: String,
    principal: String,
    interest_accrued_time: u64,
    #[serde(default, rename = "type")]
    interest_type: String,
}

#[derive(Deserialize)]
#[serde(untagged)]
enum WireMarginInterestResponse {
    Wrapped { rows: Vec<WireMarginInterestRow> },
    Array(Vec<WireMarginInterestRow>),
}

pub fn parse_margin_interest_history(
    json: &str,
) -> Result<Vec<PapiMarginInterestRecord>, PapiCodecError> {
    check_payload_len(json)?;
    let wire: WireMarginInterestResponse =
        serde_json::from_str(json).map_err(|_| PapiCodecError::InvalidJson)?;
    let rows = match wire {
        WireMarginInterestResponse::Wrapped { rows } | WireMarginInterestResponse::Array(rows) => {
            rows
        }
    };
    let mut out = Vec::with_capacity(rows.len());
    for row in rows {
        validate_asset_name(&row.asset)?;
        let interest_ticks = parse_non_negative_decimal(&row.interest, "interest")?;
        let interest_rate_ticks = parse_non_negative_decimal(&row.interest_rate, "interestRate")?;
        let principal_ticks = parse_non_negative_decimal(&row.principal, "principal")?;
        out.push(PapiMarginInterestRecord {
            tx_id: row.tx_id,
            asset: row.asset,
            interest_ticks,
            interest_rate_ticks,
            principal_ticks,
            interest_accrued_time_ms: row.interest_accrued_time,
            interest_type: row.interest_type,
        });
    }
    Ok(out)
}

fn check_payload_len(json: &str) -> Result<(), PapiCodecError> {
    if json.len() > MAX_JSON_BYTES {
        return Err(PapiCodecError::PayloadTooLarge);
    }
    Ok(())
}

fn validate_asset_name(asset: &str) -> Result<(), PapiCodecError> {
    if asset.is_empty()
        || asset.len() > 32
        || !asset
            .bytes()
            .all(|byte| byte.is_ascii_uppercase() || byte.is_ascii_digit())
    {
        return Err(PapiCodecError::InvalidField("asset"));
    }
    Ok(())
}

fn parse_non_negative_decimal(raw: &str, field: &'static str) -> Result<i64, PapiCodecError> {
    let value = parse_decimal_ticks(raw)?;
    if value < 0 {
        return Err(PapiCodecError::InvalidField(field));
    }
    Ok(value)
}

fn parse_optional_non_negative_decimal(
    raw: Option<&str>,
    field: &'static str,
) -> Result<i64, PapiCodecError> {
    match raw {
        None | Some("") => Ok(0),
        Some(text) => parse_non_negative_decimal(text, field),
    }
}

fn parse_optional_signed_decimal(raw: Option<&str>) -> Result<i64, PapiCodecError> {
    match raw {
        None | Some("") => Ok(0),
        Some(text) => parse_decimal_ticks(text),
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum PapiCodecError {
    InvalidCredentials,
    InvalidTimestamp,
    InvalidRecvWindow,
    EmptyDecimal,
    InvalidDecimal,
    ExcessPrecision,
    DecimalOverflow,
    PayloadTooLarge,
    InvalidJson,
    InvalidField(&'static str),
    UnsupportedPositionSide,
}

impl fmt::Display for PapiCodecError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::InvalidCredentials => {
                f.write_str("empty signing secret or invalid API key header value")
            }
            Self::InvalidTimestamp => f.write_str("timestamp_ms must be positive"),
            Self::InvalidRecvWindow => f.write_str("recv_window_ms must be within 1..=60000"),
            Self::EmptyDecimal => f.write_str("empty decimal string"),
            Self::InvalidDecimal => f.write_str("invalid base-10 decimal literal"),
            Self::ExcessPrecision => f.write_str("decimal exceeds 8 fractional digits"),
            Self::DecimalOverflow => f.write_str("decimal overflows scale-10^8 i64"),
            Self::PayloadTooLarge => f.write_str("JSON payload exceeds size limit"),
            Self::InvalidJson => f.write_str("malformed /papi/v1 JSON payload"),
            Self::InvalidField(name) => write!(f, "invalid /papi/v1 field: {name}"),
            Self::UnsupportedPositionSide => {
                f.write_str("unsupported positionSide (only One-Way BOTH is permitted)")
            }
        }
    }
}

impl std::error::Error for PapiCodecError {}
