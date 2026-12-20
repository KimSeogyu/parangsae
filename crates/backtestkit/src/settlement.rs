use parangsae_core::UtcDate;
use parangsae_sim::Cash;

use crate::types::BacktestError;

/// Trade settlement cycle.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum SettlementRule {
    T0,
    T1,
    T2,
}

impl SettlementRule {
    pub const fn calendar_days(self) -> i64 {
        match self {
            Self::T0 => 0,
            Self::T1 => 1,
            Self::T2 => 2,
        }
    }
}

/// Pending unsettled sale proceeds or dividend cash bucket.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct UnsettledBucket {
    pub settle_date: UtcDate,
    pub amount: Cash,
}

/// Sums unsettled buckets without overflowing `i64`.
pub fn sum_unsettled(buckets: &[UnsettledBucket]) -> Result<Cash, BacktestError> {
    let mut sum: i128 = 0;
    for b in buckets {
        sum = sum
            .checked_add(i128::from(b.amount.0))
            .ok_or(BacktestError::ArithmeticOverflow)?;
    }
    i64::try_from(sum)
        .map(Cash)
        .map_err(|_| BacktestError::ArithmeticOverflow)
}

/// Partitions `buckets` into settled cash (`settle_date <= date`) and remaining pending buckets.
pub fn settle_buckets(
    buckets: &mut Vec<UnsettledBucket>,
    date: UtcDate,
) -> Result<Cash, BacktestError> {
    let mut settled_now: i128 = 0;
    let mut remaining = Vec::with_capacity(buckets.len());
    for b in buckets.drain(..) {
        if b.settle_date <= date {
            settled_now = settled_now
                .checked_add(i128::from(b.amount.0))
                .ok_or(BacktestError::ArithmeticOverflow)?;
        } else {
            remaining.push(b);
        }
    }
    *buckets = remaining;
    i64::try_from(settled_now)
        .map(Cash)
        .map_err(|_| BacktestError::ArithmeticOverflow)
}
