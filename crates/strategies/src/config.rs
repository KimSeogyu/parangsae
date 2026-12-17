//! Validated fixed-point 4-stage aggregation configuration.

use parangsae_core::{SignalFamily, BPS_SCALE, SIGNAL_SCORE_SCALE};

use crate::decision::StrategyError;

/// Number of orthogonal alpha signal families in [`SignalFamily::ALPHA_FAMILIES`].
pub const ALPHA_FAMILY_COUNT: usize = SignalFamily::ALPHA_FAMILIES.len();

/// Maximum number of distinct sub-clusters supported per alpha family without heap allocation.
pub const MAX_SUBCLUSTERS_PER_FAMILY: usize = 8;

/// Pure fixed-point parameters governing 4-stage multi-family signal aggregation.
///
/// There is no silent `Default` implementation. Construct via [`AggregationConfig::new`]
/// or one of the three pre-registered TradFi presets (`tradfi_primary`,
/// `tradfi_sensitive_low`, `tradfi_sensitive_high`).
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct AggregationConfig {
    entry_deadband_ticks: i64,
    exit_hysteresis_ticks: i64,
    rebalance_delta_ticks: i64,
    conflict_floor_bps: u16,
    min_active_families: u8,
    family_cap_ticks: i64,
    max_target_ticks: i64,
}

impl AggregationConfig {
    pub fn new(
        entry_deadband_ticks: i64,
        exit_hysteresis_ticks: i64,
        rebalance_delta_ticks: i64,
        conflict_floor_bps: u16,
        min_active_families: u8,
        family_cap_ticks: i64,
        max_target_ticks: i64,
    ) -> Result<Self, StrategyError> {
        if !(0..=SIGNAL_SCORE_SCALE).contains(&entry_deadband_ticks) {
            return Err(StrategyError::DeadbandOutOfRange(entry_deadband_ticks));
        }
        if exit_hysteresis_ticks < 0 || exit_hysteresis_ticks > entry_deadband_ticks {
            return Err(StrategyError::ExitHysteresisOutOfRange {
                exit_hysteresis_ticks,
                entry_deadband_ticks,
            });
        }
        if !(0..=SIGNAL_SCORE_SCALE).contains(&rebalance_delta_ticks) {
            return Err(StrategyError::RebalanceDeltaOutOfRange(
                rebalance_delta_ticks,
            ));
        }
        if conflict_floor_bps > BPS_SCALE {
            return Err(StrategyError::ConflictFloorOutOfRange(conflict_floor_bps));
        }
        if !(1..=ALPHA_FAMILY_COUNT as u8).contains(&min_active_families) {
            return Err(StrategyError::InvalidMinActiveFamilies(min_active_families));
        }
        if !(1..=SIGNAL_SCORE_SCALE).contains(&family_cap_ticks) {
            return Err(StrategyError::FamilyCapOutOfRange(family_cap_ticks));
        }
        if !(1..=SIGNAL_SCORE_SCALE).contains(&max_target_ticks) {
            return Err(StrategyError::MaxTargetOutOfRange(max_target_ticks));
        }
        Ok(Self {
            entry_deadband_ticks,
            exit_hysteresis_ticks,
            rebalance_delta_ticks,
            conflict_floor_bps,
            min_active_families,
            family_cap_ticks,
            max_target_ticks,
        })
    }

    /// Primary pre-registered config (`entry=0.20`, `exit=0.10`, `delta=0.15`, `conflict_floor=30%`).
    pub const fn tradfi_primary() -> Self {
        Self {
            entry_deadband_ticks: 20_000_000,
            exit_hysteresis_ticks: 10_000_000,
            rebalance_delta_ticks: 15_000_000,
            conflict_floor_bps: 3_000,
            min_active_families: 2,
            family_cap_ticks: SIGNAL_SCORE_SCALE,
            max_target_ticks: SIGNAL_SCORE_SCALE,
        }
    }

    /// Pre-registered low-deadband sensitivity config (`entry=0.15`, `exit=0.075`, `delta=0.15`).
    pub const fn tradfi_sensitive_low() -> Self {
        Self {
            entry_deadband_ticks: 15_000_000,
            exit_hysteresis_ticks: 7_500_000,
            rebalance_delta_ticks: 15_000_000,
            conflict_floor_bps: 3_000,
            min_active_families: 2,
            family_cap_ticks: SIGNAL_SCORE_SCALE,
            max_target_ticks: SIGNAL_SCORE_SCALE,
        }
    }

    /// Pre-registered high-deadband sensitivity config (`entry=0.25`, `exit=0.125`, `delta=0.15`).
    pub const fn tradfi_sensitive_high() -> Self {
        Self {
            entry_deadband_ticks: 25_000_000,
            exit_hysteresis_ticks: 12_500_000,
            rebalance_delta_ticks: 15_000_000,
            conflict_floor_bps: 3_000,
            min_active_families: 2,
            family_cap_ticks: SIGNAL_SCORE_SCALE,
            max_target_ticks: SIGNAL_SCORE_SCALE,
        }
    }

    pub const fn entry_deadband_ticks(&self) -> i64 {
        self.entry_deadband_ticks
    }

    pub const fn exit_hysteresis_ticks(&self) -> i64 {
        self.exit_hysteresis_ticks
    }

    pub const fn rebalance_delta_ticks(&self) -> i64 {
        self.rebalance_delta_ticks
    }

    pub const fn conflict_floor_bps(&self) -> u16 {
        self.conflict_floor_bps
    }

    pub const fn min_active_families(&self) -> u8 {
        self.min_active_families
    }

    pub const fn family_cap_ticks(&self) -> i64 {
        self.family_cap_ticks
    }

    pub const fn max_target_ticks(&self) -> i64 {
        self.max_target_ticks
    }

    /// Deterministic 64-bit FNV-1a configuration identifier bound into `decision_key`.
    pub const fn config_id(&self) -> u64 {
        const FNV_OFFSET: u64 = 0xcbf2_9ce4_8422_2325;
        let h = fnv1a_i64(FNV_OFFSET, self.entry_deadband_ticks);
        let h = fnv1a_i64(h, self.exit_hysteresis_ticks);
        let h = fnv1a_i64(h, self.rebalance_delta_ticks);
        let h = fnv1a_u16(h, self.conflict_floor_bps);
        let h = fnv1a_u8(h, self.min_active_families);
        let h = fnv1a_i64(h, self.family_cap_ticks);
        fnv1a_i64(h, self.max_target_ticks)
    }
}

const fn fnv1a_u8(hash: u64, byte: u8) -> u64 {
    const FNV_PRIME: u64 = 0x0000_0100_0000_01b3;
    (hash ^ (byte as u64)).wrapping_mul(FNV_PRIME)
}

const fn fnv1a_u16(hash: u64, value: u16) -> u64 {
    let bytes = value.to_be_bytes();
    let h = fnv1a_u8(hash, bytes[0]);
    fnv1a_u8(h, bytes[1])
}

const fn fnv1a_i64(hash: u64, value: i64) -> u64 {
    let bytes = value.to_be_bytes();
    let mut h = hash;
    let mut i = 0;
    while i < 8 {
        h = fnv1a_u8(h, bytes[i]);
        i += 1;
    }
    h
}
