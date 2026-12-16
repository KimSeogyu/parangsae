//! Account-to-ledger reconciliation for Binance Portfolio Margin (`/papi/v1`).
//!
//! Compares the local `PmCarryLedger` state and marks against parsed `/papi/v1`
//! account, balance, and USD-M position snapshots using exact fixed-point
//! arithmetic.

use std::collections::BTreeMap;
use std::fmt;

use parangsae_core::Symbol;
use parangsae_sim::pm_carry::{PmAccountingError, PmCarryLedger, PmMarks, PmMmr};

use super::codec::{PapiAccountSnapshot, PapiAssetBalance, PapiCodecError, PapiUmPosition};

const QUOTE_ASSET: &str = "USDT";

/// Maximum allowed absolute drift between local ledger and exchange snapshots.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct ReconcileTolerance {
    /// Allowed USDT wallet balance drift in scale-`10^8` ticks.
    pub max_usdt_drift_ticks: i64,
    /// Allowed per-symbol spot or perp quantity drift in scale-`10^8` lots.
    pub max_qty_drift_ticks: i64,
    /// Allowed `uniMMR` drift in basis points (`500` = 0.05x).
    pub max_mmr_drift_bps: u64,
}

impl ReconcileTolerance {
    pub fn new(
        max_usdt_drift_ticks: i64,
        max_qty_drift_ticks: i64,
        max_mmr_drift_bps: u64,
    ) -> Result<Self, PapiReconcileError> {
        let tol = Self {
            max_usdt_drift_ticks,
            max_qty_drift_ticks,
            max_mmr_drift_bps,
        };
        tol.validate()?;
        Ok(tol)
    }

    pub fn validate(self) -> Result<(), PapiReconcileError> {
        if self.max_usdt_drift_ticks < 0 || self.max_qty_drift_ticks < 0 {
            return Err(PapiReconcileError::InvalidTolerance);
        }
        Ok(())
    }
}

/// Exact signed position drift (`remote - local`) for one tracked carry symbol.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct SymbolDrift {
    pub symbol: Symbol,
    pub local_spot_qty_ticks: i64,
    pub remote_spot_qty_ticks: i64,
    /// Signed drift: `remote_spot_qty_ticks - local_spot_qty_ticks`.
    pub spot_qty_drift_ticks: i64,
    pub local_perp_short_qty_ticks: i64,
    /// Signed remote short quantity (`-position_amt`; negative means unexpected long).
    pub remote_perp_short_qty_ticks: i64,
    /// Signed drift: `remote_perp_short_qty_ticks - local_perp_short_qty_ticks`.
    pub perp_short_drift_ticks: i64,
}

/// Specific invariant breach uncovered during account-to-ledger reconciliation.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum DriftReason {
    AbnormalAccountStatus {
        status: String,
    },
    UsdtDrift {
        local_ticks: i64,
        remote_ticks: i64,
        drift_ticks: i64,
        tolerance_ticks: i64,
    },
    SpotQtyDrift {
        symbol: Symbol,
        local_ticks: i64,
        remote_ticks: i64,
        drift_ticks: i64,
        tolerance_ticks: i64,
    },
    PerpShortQtyDrift {
        symbol: Symbol,
        local_ticks: i64,
        remote_ticks: i64,
        drift_ticks: i64,
        tolerance_ticks: i64,
    },
    UniMmrDrift {
        local_bps: Option<u64>,
        remote_bps: Option<u64>,
        drift_bps: Option<i64>,
        tolerance_bps: u64,
    },
    UnexpectedRemotePosition {
        symbol: Symbol,
        position_amt_ticks: i64,
    },
}

/// Overall outcome of one account-to-ledger reconciliation cycle.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum ReconciliationVerdict {
    Clean,
    Mismatch { reasons: Vec<DriftReason> },
}

impl ReconciliationVerdict {
    pub const fn is_clean(&self) -> bool {
        matches!(self, Self::Clean)
    }
}

/// Full signed drift breakdown and verdict for one reconciliation cycle.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ReconciliationReport {
    pub local_usdt_ticks: i64,
    pub remote_usdt_ticks: i64,
    /// Signed drift: `remote_usdt_ticks - local_usdt_ticks`.
    pub usdt_drift_ticks: i64,
    pub local_uni_mmr_bps: Option<u64>,
    pub remote_uni_mmr_bps: Option<u64>,
    /// Signed drift (`remote - local`) when both sides have a defined `uniMMR`.
    pub uni_mmr_drift_bps: Option<i64>,
    pub symbol_drifts: Vec<SymbolDrift>,
    pub verdict: ReconciliationVerdict,
}

/// Reconciles local `PmCarryLedger` state against parsed `/papi/v1` snapshots.
pub fn reconcile_account(
    ledger: &PmCarryLedger,
    marks: &PmMarks,
    account: &PapiAccountSnapshot,
    balances: &[PapiAssetBalance],
    positions: &[PapiUmPosition],
    tol: ReconcileTolerance,
) -> Result<ReconciliationReport, PapiReconcileError> {
    tol.validate()?;

    let mut balance_by_asset: BTreeMap<&str, &PapiAssetBalance> = BTreeMap::new();
    for row in balances {
        if balance_by_asset.insert(row.asset.as_str(), row).is_some() {
            return Err(PapiReconcileError::DuplicateBalanceAsset(row.asset.clone()));
        }
    }

    let mut pos_by_symbol: BTreeMap<&Symbol, &PapiUmPosition> = BTreeMap::new();
    for row in positions {
        if pos_by_symbol.insert(&row.symbol, row).is_some() {
            return Err(PapiReconcileError::DuplicatePositionSymbol(
                row.symbol.clone(),
            ));
        }
    }

    let mut reasons = Vec::new();

    if !account.account_status.is_normal() {
        reasons.push(DriftReason::AbnormalAccountStatus {
            status: account.account_status.as_str().to_owned(),
        });
    }

    let local_usdt_ticks = ledger.state().usdt_balance.0;
    let remote_usdt_ticks = match balance_by_asset.get(QUOTE_ASSET) {
        Some(usdt) => usdt
            .net_usdt_wallet_ticks()
            .map_err(PapiReconcileError::Codec)?,
        None => 0,
    };
    let usdt_drift_ticks = checked_drift_i64(remote_usdt_ticks, local_usdt_ticks)?;
    if usdt_drift_ticks.unsigned_abs() > tol.max_usdt_drift_ticks.unsigned_abs() {
        reasons.push(DriftReason::UsdtDrift {
            local_ticks: local_usdt_ticks,
            remote_ticks: remote_usdt_ticks,
            drift_ticks: usdt_drift_ticks,
            tolerance_ticks: tol.max_usdt_drift_ticks,
        });
    }

    let mut symbol_drifts = Vec::with_capacity(ledger.state().positions.len());
    for (symbol, local_pos) in &ledger.state().positions {
        let base_asset = extract_usdt_base_asset(symbol)?;
        let local_spot_qty_ticks = local_pos.spot_qty.ticks();
        let remote_spot_qty_ticks = match balance_by_asset.get(base_asset) {
            Some(bal) => bal
                .net_spot_qty_ticks()
                .map_err(PapiReconcileError::Codec)?,
            None => 0,
        };
        let spot_qty_drift_ticks = checked_drift_i64(remote_spot_qty_ticks, local_spot_qty_ticks)?;

        let local_perp_short_qty_ticks = local_pos.perp_short_qty.ticks();
        let remote_perp_short_qty_ticks = match pos_by_symbol.get(symbol) {
            Some(pos) => pos
                .position_amt
                .checked_neg()
                .ok_or(PapiReconcileError::Overflow)?,
            None => 0,
        };
        let perp_short_drift_ticks =
            checked_drift_i64(remote_perp_short_qty_ticks, local_perp_short_qty_ticks)?;

        if spot_qty_drift_ticks.unsigned_abs() > tol.max_qty_drift_ticks.unsigned_abs() {
            reasons.push(DriftReason::SpotQtyDrift {
                symbol: symbol.clone(),
                local_ticks: local_spot_qty_ticks,
                remote_ticks: remote_spot_qty_ticks,
                drift_ticks: spot_qty_drift_ticks,
                tolerance_ticks: tol.max_qty_drift_ticks,
            });
        }

        if perp_short_drift_ticks.unsigned_abs() > tol.max_qty_drift_ticks.unsigned_abs() {
            reasons.push(DriftReason::PerpShortQtyDrift {
                symbol: symbol.clone(),
                local_ticks: local_perp_short_qty_ticks,
                remote_ticks: remote_perp_short_qty_ticks,
                drift_ticks: perp_short_drift_ticks,
                tolerance_ticks: tol.max_qty_drift_ticks,
            });
        }

        symbol_drifts.push(SymbolDrift {
            symbol: symbol.clone(),
            local_spot_qty_ticks,
            remote_spot_qty_ticks,
            spot_qty_drift_ticks,
            local_perp_short_qty_ticks,
            remote_perp_short_qty_ticks,
            perp_short_drift_ticks,
        });
    }

    for (symbol, remote_pos) in &pos_by_symbol {
        if !ledger.state().positions.contains_key(*symbol) && remote_pos.position_amt != 0 {
            reasons.push(DriftReason::UnexpectedRemotePosition {
                symbol: (*symbol).clone(),
                position_amt_ticks: remote_pos.position_amt,
            });
        }
    }

    let local_uni_mmr_bps = match ledger.uni_mmr(marks)? {
        PmMmr::NoMarginRequired => None,
        PmMmr::RatioBps(bps) => Some(bps),
    };
    let remote_uni_mmr_bps = if account.total_maint_margin_ticks == 0 && local_uni_mmr_bps.is_none()
    {
        None
    } else {
        account.uni_mmr_bps
    };

    let uni_mmr_drift_bps = match (local_uni_mmr_bps, remote_uni_mmr_bps) {
        (None, None) => {
            if account.total_maint_margin_ticks > 0 {
                reasons.push(DriftReason::UniMmrDrift {
                    local_bps: None,
                    remote_bps: None,
                    drift_bps: None,
                    tolerance_bps: tol.max_mmr_drift_bps,
                });
            }
            None
        }
        (Some(local), Some(remote)) => {
            let diff = i128::from(remote) - i128::from(local);
            let drift = i64::try_from(diff).map_err(|_| PapiReconcileError::Overflow)?;
            if remote.abs_diff(local) > tol.max_mmr_drift_bps {
                reasons.push(DriftReason::UniMmrDrift {
                    local_bps: Some(local),
                    remote_bps: Some(remote),
                    drift_bps: Some(drift),
                    tolerance_bps: tol.max_mmr_drift_bps,
                });
            }
            Some(drift)
        }
        (local, remote) => {
            reasons.push(DriftReason::UniMmrDrift {
                local_bps: local,
                remote_bps: remote,
                drift_bps: None,
                tolerance_bps: tol.max_mmr_drift_bps,
            });
            None
        }
    };

    let verdict = if reasons.is_empty() {
        ReconciliationVerdict::Clean
    } else {
        ReconciliationVerdict::Mismatch { reasons }
    };

    Ok(ReconciliationReport {
        local_usdt_ticks,
        remote_usdt_ticks,
        usdt_drift_ticks,
        local_uni_mmr_bps,
        remote_uni_mmr_bps,
        uni_mmr_drift_bps,
        symbol_drifts,
        verdict,
    })
}

fn extract_usdt_base_asset(symbol: &Symbol) -> Result<&str, PapiReconcileError> {
    match symbol.as_str().strip_suffix(QUOTE_ASSET) {
        Some(base) if !base.is_empty() => Ok(base),
        _ => Err(PapiReconcileError::UnsupportedQuoteAsset(symbol.clone())),
    }
}

fn checked_drift_i64(remote: i64, local: i64) -> Result<i64, PapiReconcileError> {
    let diff = i128::from(remote) - i128::from(local);
    i64::try_from(diff).map_err(|_| PapiReconcileError::Overflow)
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum PapiReconcileError {
    InvalidTolerance,
    DuplicateBalanceAsset(String),
    DuplicatePositionSymbol(Symbol),
    UnsupportedQuoteAsset(Symbol),
    Overflow,
    Codec(PapiCodecError),
    Ledger(PmAccountingError),
}

impl From<PmAccountingError> for PapiReconcileError {
    fn from(err: PmAccountingError) -> Self {
        Self::Ledger(err)
    }
}

impl fmt::Display for PapiReconcileError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::InvalidTolerance => f.write_str("reconciliation tolerance must be non-negative"),
            Self::DuplicateBalanceAsset(asset) => {
                write!(f, "duplicate /papi/v1/balance row for asset {asset}")
            }
            Self::DuplicatePositionSymbol(sym) => {
                write!(f, "duplicate /papi/v1/um/positionRisk row for symbol {sym}")
            }
            Self::UnsupportedQuoteAsset(sym) => {
                write!(f, "symbol {sym} does not end with USDT")
            }
            Self::Overflow => f.write_str("reconciliation arithmetic overflow"),
            Self::Codec(err) => write!(f, "codec error during reconciliation: {err}"),
            Self::Ledger(err) => write!(f, "ledger error during reconciliation: {err:?}"),
        }
    }
}

impl std::error::Error for PapiReconcileError {}
