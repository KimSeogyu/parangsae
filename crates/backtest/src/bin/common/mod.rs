//! Shared CLI flag primitives for `parangsae-backtest` binaries.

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
