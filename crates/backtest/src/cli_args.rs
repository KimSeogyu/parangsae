//! Shared CLI flag primitives for `parangsae` batch and paper-runner binaries.

use std::ffi::OsString;

use parangsae_core::{FundingExitPredicate, Symbol};
use parangsae_sim::Cash;

use crate::pm_carry::PmCarryStrategyConfig;

pub const USDT_SCALE_I64: i64 = 100_000_000;

/// Splits a `--flag=value` argument into `("--flag", Some("value"))`.
/// Arguments without `=` or without a `--` prefix are returned intact.
pub fn split_long_flag(arg: &str) -> (&str, Option<&str>) {
    match arg.split_once('=') {
        Some((flag, value)) if flag.starts_with("--") => (flag, Some(value)),
        _ => (arg, None),
    }
}

/// Returns the inline value from `--flag=value`, or consumes the next argument.
pub fn take_value<T>(
    inline: Option<T>,
    args: &mut impl Iterator<Item = T>,
    flag: &str,
) -> Result<T, String> {
    match inline {
        Some(value) => Ok(value),
        None => args
            .next()
            .ok_or_else(|| format!("missing value for {flag}")),
    }
}

/// Writes `value` into `slot`, refusing duplicate occurrences of `flag`.
pub fn set_once<T>(slot: &mut Option<T>, flag: &str, value: T) -> Result<(), String> {
    if slot.is_some() {
        return Err(format!("duplicate argument: {flag}"));
    }
    *slot = Some(value);
    Ok(())
}

/// Sets a boolean flag once, rejecting duplicates and inline `=value` payloads.
pub fn set_flag_once(slot: &mut bool, flag: &str, inline: Option<&str>) -> Result<(), String> {
    if inline.is_some() {
        return Err(format!("unexpected value for {flag}"));
    }
    if *slot {
        return Err(format!("duplicate argument: {flag}"));
    }
    *slot = true;
    Ok(())
}

/// Extracts the UTF-8 value for `flag` from an inline `=value` or the next arg.
pub fn next_utf8_value(
    inline: Option<&str>,
    args: &mut impl Iterator<Item = OsString>,
    flag: &str,
) -> Result<String, String> {
    take_value(inline.map(OsString::from), args, flag)?
        .into_string()
        .map_err(|_| format!("{flag} value is not UTF-8"))
}

/// Parses an unsigned 64-bit integer flag value.
pub fn parse_u64_flag(text: &str, flag: &str) -> Result<u64, String> {
    text.parse::<u64>()
        .map_err(|_| format!("{flag} is not an unsigned integer"))
}

/// Raw unvalidated PM1 flags shared by `pm_carry_batch` and `pm_paper_live`.
#[derive(Default)]
pub struct PmCommonRaw {
    symbols: Option<String>,
    initial_usdt: Option<String>,
    entry_multiple_bps: Option<String>,
    exit_persistence: Option<String>,
    min_hold_hours: Option<String>,
    min_entry_basis_bps: Option<String>,
    exit_predicate: Option<String>,
    max_symbol_weight_bps: Option<String>,
}

/// Caller-specific defaults and error phrasing for shared PM1 flags.
pub struct PmDefaults<'a> {
    pub symbols: Option<&'a str>,
    pub initial_usdt_whole: Option<u64>,
    pub missing_strategy_note: &'a str,
}

/// Validated PM1 portfolio and strategy arguments.
pub struct PmCommonConfig {
    pub symbols: Vec<Symbol>,
    pub initial_usdt: Cash,
    pub strategy: PmCarryStrategyConfig,
}

impl PmCommonRaw {
    /// Consumes a shared PM1 flag if `flag` matches one of the common flags.
    pub fn try_consume(
        &mut self,
        flag: &str,
        inline: Option<&str>,
        args: &mut impl Iterator<Item = OsString>,
    ) -> Result<bool, String> {
        let slot = match flag {
            "--symbols" => &mut self.symbols,
            "--initial-usdt" => &mut self.initial_usdt,
            "--entry-multiple-bps" => &mut self.entry_multiple_bps,
            "--exit-persistence" => &mut self.exit_persistence,
            "--min-hold-hours" => &mut self.min_hold_hours,
            "--min-entry-basis-bps" => &mut self.min_entry_basis_bps,
            "--exit-predicate" => &mut self.exit_predicate,
            "--max-symbol-weight-bps" => &mut self.max_symbol_weight_bps,
            _ => return Ok(false),
        };
        let value = next_utf8_value(inline, args, flag)?;
        set_once(slot, flag, value)?;
        Ok(true)
    }

    /// Validates all shared PM1 flags into typed domain values.
    pub fn resolve(self, defaults: PmDefaults<'_>) -> Result<PmCommonConfig, String> {
        let symbols_raw = match (self.symbols, defaults.symbols) {
            (Some(raw), _) => raw,
            (None, Some(default)) => default.to_owned(),
            (None, None) => return Err("missing --symbols".to_owned()),
        };
        let mut symbols = Vec::new();
        for raw in symbols_raw.split(',') {
            let trimmed = raw.trim();
            if trimmed.is_empty() {
                continue;
            }
            symbols
                .push(Symbol::new(trimmed).map_err(|err| format!("--symbols {trimmed}: {err}"))?);
        }
        if symbols.is_empty() {
            return Err("--symbols must list at least one symbol".to_owned());
        }

        let initial_usdt_whole = match (self.initial_usdt, defaults.initial_usdt_whole) {
            (Some(text), _) => parse_u64_flag(&text, "--initial-usdt")?,
            (None, Some(default)) => default,
            (None, None) => return Err("missing --initial-usdt".to_owned()),
        };
        let initial_ticks = i64::try_from(initial_usdt_whole)
            .ok()
            .and_then(|value| value.checked_mul(USDT_SCALE_I64))
            .ok_or_else(|| "--initial-usdt is too large".to_owned())?;

        let parse_required_u32 = |raw: Option<String>, flag: &str| -> Result<u32, String> {
            let text = raw.ok_or_else(|| {
                if defaults.missing_strategy_note.is_empty() {
                    format!("missing {flag}")
                } else {
                    format!("missing {flag} ({})", defaults.missing_strategy_note)
                }
            })?;
            let value = parse_u64_flag(&text, flag)?;
            u32::try_from(value).map_err(|_| format!("{flag} is too large"))
        };

        let entry_multiple_bps =
            parse_required_u32(self.entry_multiple_bps, "--entry-multiple-bps")?;
        let exit_persistence = parse_required_u32(self.exit_persistence, "--exit-persistence")?;
        let min_hold_hours = parse_required_u32(self.min_hold_hours, "--min-hold-hours")?;

        let min_entry_basis_bps = match self.min_entry_basis_bps {
            Some(text) => text
                .parse::<i64>()
                .map_err(|_| "--min-entry-basis-bps is not a signed integer".to_owned())?,
            None => 0,
        };

        let exit_predicate = match self.exit_predicate.as_deref() {
            None | Some("non_positive") => FundingExitPredicate::NonPositive,
            Some("strictly_negative") => FundingExitPredicate::StrictlyNegative,
            Some(other) => {
                return Err(format!(
                    "--exit-predicate must be non_positive or strictly_negative, got {other}"
                ));
            }
        };

        let mut strategy =
            PmCarryStrategyConfig::pm1(entry_multiple_bps, exit_persistence, min_hold_hours)
                .with_min_entry_basis_bps(min_entry_basis_bps)
                .with_exit_predicate(exit_predicate);

        if let Some(raw_weight) = self.max_symbol_weight_bps {
            let parsed = parse_u64_flag(&raw_weight, "--max-symbol-weight-bps")?;
            let weight_bps = u32::try_from(parsed)
                .map_err(|_| "--max-symbol-weight-bps is too large".to_owned())?;
            if !(1..=10_000).contains(&weight_bps) {
                return Err("--max-symbol-weight-bps must be in 1..=10000".to_owned());
            }
            strategy = strategy.with_max_symbol_weight_bps(weight_bps);
        }

        Ok(PmCommonConfig {
            symbols,
            initial_usdt: Cash(initial_ticks),
            strategy,
        })
    }
}
