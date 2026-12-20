use std::collections::BTreeSet;
use std::ffi::OsString;
use std::path::{Path, PathBuf};

use parangsae_core::Symbol;
use parangsae_execution::papi::{
    ReconcileTolerance, DEFAULT_HEARTBEAT_TIMEOUT_US, DEFAULT_RECV_WINDOW_MS,
};

use crate::common::{set_once, split_long_flag, take_value};

pub const USDT_SCALE_I64: i64 = 100_000_000;
const DEFAULT_SYMBOLS: &str = "BTCUSDT,ETHUSDT,SOLUSDT";
const DEFAULT_RECONCILE_INTERVAL_SEC: u64 = 30;
const DEFAULT_POLL_INTERVAL_SEC: u64 = 5;
const DEFAULT_MAX_CLOCK_SKEW_MS: u64 = 250;
const DEFAULT_MAX_USDT_DRIFT_TICKS: i64 = 100_000_000;
const DEFAULT_MAX_QTY_DRIFT_TICKS: i64 = 100_000;
const DEFAULT_MAX_MMR_DRIFT_BPS: u64 = 50;
const MAX_RECV_WINDOW_MS: u32 = 60_000;

const DEFAULT_PAPI_BASE_URL: &str = "https://papi.binance.com";
const DEFAULT_SAPI_BASE_URL: &str = "https://api.binance.com";
const DEFAULT_SPOT_BASE_URL: &str = "https://api.binance.com";
const DEFAULT_FAPI_BASE_URL: &str = "https://fapi.binance.com";
const DEFAULT_TELEGRAM_API_BASE_URL: &str = "https://api.telegram.org";

pub const USAGE: &str = "parangsae-pm-shadow \
[--mode shadow-readonly | --check-preflight | --emergency-cancel-all [--execute-cancel-all]] \
[--symbols BTCUSDT,ETHUSDT,SOLUSDT] [--initial-usdt 0] [--state-dir <dir>] [--wal-dir <dir>] \
[--trace-dir <dir>] [--heartbeat-file <path>] [--reconcile-interval-sec 30] \
[--poll-interval-sec 5] [--heartbeat-timeout-sec 15] [--recv-window-ms 5000] \
[--max-clock-skew-ms 250] [--max-usdt-drift-ticks 100000000] [--max-qty-drift-ticks 100000] \
[--max-mmr-drift-bps 50] [--max-ticks <N>] [--papi-base-url <url>] [--sapi-base-url <url>] \
[--spot-base-url <url>] [--fapi-base-url <url>] [--telegram-api-base-url <url>]";

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct EndpointUrls {
    pub papi_base: String,
    pub sapi_base: String,
    pub spot_base: String,
    pub fapi_base: String,
    pub telegram_api_base: String,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ShadowPaths {
    pub base_dir: PathBuf,
    pub wal_dir: PathBuf,
    pub trace_dir: PathBuf,
    pub heartbeat_file: PathBuf,
}

impl ShadowPaths {
    pub fn wal_file(&self) -> PathBuf {
        self.wal_dir.join("shadow.wal")
    }

    pub fn trace_file(&self) -> PathBuf {
        self.trace_dir.join("trace.jsonl")
    }

    pub fn status_file(&self) -> PathBuf {
        self.base_dir.join("latest-status.json")
    }

    pub fn telemetry_file(&self) -> PathBuf {
        self.base_dir.join("telemetry.jsonl")
    }
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ShadowReadOnlyConfig {
    pub symbols: Vec<Symbol>,
    pub initial_usdt_ticks: i64,
    pub state_dir: Option<PathBuf>,
    pub wal_dir: Option<PathBuf>,
    pub trace_dir: Option<PathBuf>,
    pub heartbeat_file: Option<PathBuf>,
    pub reconcile_interval_sec: u64,
    pub poll_interval_sec: u64,
    pub heartbeat_timeout_sec: u64,
    pub recv_window_ms: u32,
    pub max_clock_skew_ms: u64,
    pub tolerance: ReconcileTolerance,
    pub max_ticks: Option<u64>,
    pub urls: EndpointUrls,
}

impl ShadowReadOnlyConfig {
    pub fn resolve_paths(&self, home: Option<OsString>) -> ShadowPaths {
        let base_dir = if let Some(dir) = &self.state_dir {
            dir.clone()
        } else if let Some(wal_dir) = &self.wal_dir {
            wal_dir
                .parent()
                .filter(|p| !p.as_os_str().is_empty())
                .map(Path::to_path_buf)
                .unwrap_or_else(|| wal_dir.clone())
        } else {
            match home {
                Some(h) => PathBuf::from(h).join(".local/state/parangsae/shadow-live"),
                None => PathBuf::from("./shadow-live-state"),
            }
        };
        let wal_dir = self.wal_dir.clone().unwrap_or_else(|| base_dir.join("wal"));
        let trace_dir = self
            .trace_dir
            .clone()
            .unwrap_or_else(|| base_dir.join("traces"));
        let heartbeat_file = self
            .heartbeat_file
            .clone()
            .unwrap_or_else(|| base_dir.join("run").join("heartbeat.epoch"));
        ShadowPaths {
            base_dir,
            wal_dir,
            trace_dir,
            heartbeat_file,
        }
    }
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PreflightConfig {
    pub recv_window_ms: u32,
    pub max_clock_skew_ms: u64,
    pub urls: EndpointUrls,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct EmergencyCancelConfig {
    pub symbols: Vec<Symbol>,
    pub recv_window_ms: u32,
    pub execute_cancel_all: bool,
    pub urls: EndpointUrls,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum RunMode {
    ShadowReadOnly(ShadowReadOnlyConfig),
    CheckPreflight(PreflightConfig),
    EmergencyCancelAll(EmergencyCancelConfig),
}

fn next_utf8_value(
    inline: Option<&str>,
    args: &mut impl Iterator<Item = OsString>,
    flag: &str,
) -> Result<String, String> {
    take_value(inline.map(OsString::from), args, flag)?
        .into_string()
        .map_err(|_| format!("{flag} value is not UTF-8"))
}

fn set_bool_once(slot: &mut bool, flag: &str, inline: Option<&str>) -> Result<(), String> {
    if inline.is_some() {
        return Err(format!("unexpected value for {flag}"));
    }
    if *slot {
        return Err(format!("duplicate argument: {flag}"));
    }
    *slot = true;
    Ok(())
}

fn parse_u64_flag(text: &str, flag: &str) -> Result<u64, String> {
    text.parse::<u64>()
        .map_err(|_| format!("{flag} must be an unsigned integer"))
}

fn parse_i64_flag(text: &str, flag: &str) -> Result<i64, String> {
    text.parse::<i64>()
        .map_err(|_| format!("{flag} must be a signed integer"))
}

fn parse_url_flag(text: &str, flag: &str) -> Result<String, String> {
    let trimmed = text.trim().trim_end_matches('/');
    if !(trimmed.starts_with("http://") || trimmed.starts_with("https://")) {
        return Err(format!("{flag} must start with http:// or https://"));
    }
    if trimmed.len() <= "http://".len() || trimmed.contains('?') || trimmed.contains('#') {
        return Err(format!("{flag} must be a bare base URL"));
    }
    Ok(trimmed.to_owned())
}

fn parse_symbols(raw: &str) -> Result<Vec<Symbol>, String> {
    let mut symbols = Vec::new();
    let mut seen = BTreeSet::new();
    for part in raw.split(',') {
        let trimmed = part.trim();
        if trimmed.is_empty() {
            return Err("--symbols contains an empty entry".to_owned());
        }
        let sym = Symbol::new(trimmed).map_err(|err| format!("--symbols {trimmed}: {err}"))?;
        if !seen.insert(sym.clone()) {
            return Err(format!("--symbols contains duplicate symbol {sym}"));
        }
        symbols.push(sym);
    }
    if symbols.is_empty() {
        return Err("--symbols must list at least one symbol".to_owned());
    }
    Ok(symbols)
}

pub fn parse_args(args: impl Iterator<Item = OsString>) -> Result<RunMode, String> {
    let mut mode_arg: Option<String> = None;
    let mut check_preflight = false;
    let mut emergency_cancel_all = false;
    let mut execute_cancel_all = false;
    let mut symbols_raw: Option<String> = None;
    let mut initial_usdt: Option<u64> = None;
    let mut state_dir: Option<PathBuf> = None;
    let mut wal_dir: Option<PathBuf> = None;
    let mut trace_dir: Option<PathBuf> = None;
    let mut heartbeat_file: Option<PathBuf> = None;
    let mut reconcile_interval_sec: Option<u64> = None;
    let mut poll_interval_sec: Option<u64> = None;
    let mut heartbeat_timeout_sec: Option<u64> = None;
    let mut recv_window_ms: Option<u32> = None;
    let mut max_clock_skew_ms: Option<u64> = None;
    let mut max_usdt_drift_ticks: Option<i64> = None;
    let mut max_qty_drift_ticks: Option<i64> = None;
    let mut max_mmr_drift_bps: Option<u64> = None;
    let mut max_ticks: Option<u64> = None;
    let mut papi_base_url: Option<String> = None;
    let mut sapi_base_url: Option<String> = None;
    let mut spot_base_url: Option<String> = None;
    let mut fapi_base_url: Option<String> = None;
    let mut telegram_api_base_url: Option<String> = None;

    let mut iter = args;
    while let Some(arg) = iter.next() {
        let arg = arg.into_string().map_err(|_| "non-UTF-8 argument")?;
        let (flag, inline) = split_long_flag(&arg);
        match flag {
            "--api-key" | "--api-secret" | "--telegram-bot-token" | "--slack-webhook-url" => {
                return Err(format!(
                    "{flag} is forbidden on CLI; supply credentials via environment variables only"
                ));
            }
            "--mode" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                if value != "shadow-readonly" {
                    return Err(format!("unsupported --mode value: {value}"));
                }
                set_once(&mut mode_arg, flag, value)?;
            }
            "--check-preflight" => set_bool_once(&mut check_preflight, flag, inline)?,
            "--emergency-cancel-all" => set_bool_once(&mut emergency_cancel_all, flag, inline)?,
            "--execute-cancel-all" => set_bool_once(&mut execute_cancel_all, flag, inline)?,
            "--symbols" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                set_once(&mut symbols_raw, flag, value)?;
            }
            "--initial-usdt" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                set_once(&mut initial_usdt, flag, parse_u64_flag(&value, flag)?)?;
            }
            "--state-dir" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                set_once(&mut state_dir, flag, PathBuf::from(value))?;
            }
            "--wal-dir" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                set_once(&mut wal_dir, flag, PathBuf::from(value))?;
            }
            "--trace-dir" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                set_once(&mut trace_dir, flag, PathBuf::from(value))?;
            }
            "--heartbeat-file" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                set_once(&mut heartbeat_file, flag, PathBuf::from(value))?;
            }
            "--reconcile-interval-sec" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                let parsed = parse_u64_flag(&value, flag)?;
                if parsed == 0 {
                    return Err("--reconcile-interval-sec must be >= 1".to_owned());
                }
                set_once(&mut reconcile_interval_sec, flag, parsed)?;
            }
            "--poll-interval-sec" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                let parsed = parse_u64_flag(&value, flag)?;
                if parsed == 0 {
                    return Err("--poll-interval-sec must be >= 1".to_owned());
                }
                set_once(&mut poll_interval_sec, flag, parsed)?;
            }
            "--heartbeat-timeout-sec" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                let parsed = parse_u64_flag(&value, flag)?;
                if parsed == 0 {
                    return Err("--heartbeat-timeout-sec must be >= 1".to_owned());
                }
                set_once(&mut heartbeat_timeout_sec, flag, parsed)?;
            }
            "--recv-window-ms" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                let parsed = parse_u64_flag(&value, flag)?;
                let ms = u32::try_from(parsed)
                    .map_err(|_| "--recv-window-ms exceeds supported range".to_owned())?;
                if !(1..=MAX_RECV_WINDOW_MS).contains(&ms) {
                    return Err(format!(
                        "--recv-window-ms must be in 1..={MAX_RECV_WINDOW_MS}"
                    ));
                }
                set_once(&mut recv_window_ms, flag, ms)?;
            }
            "--max-clock-skew-ms" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                set_once(&mut max_clock_skew_ms, flag, parse_u64_flag(&value, flag)?)?;
            }
            "--max-usdt-drift-ticks" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                let parsed = parse_i64_flag(&value, flag)?;
                if parsed < 0 {
                    return Err("--max-usdt-drift-ticks must be >= 0".to_owned());
                }
                set_once(&mut max_usdt_drift_ticks, flag, parsed)?;
            }
            "--max-qty-drift-ticks" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                let parsed = parse_i64_flag(&value, flag)?;
                if parsed < 0 {
                    return Err("--max-qty-drift-ticks must be >= 0".to_owned());
                }
                set_once(&mut max_qty_drift_ticks, flag, parsed)?;
            }
            "--max-mmr-drift-bps" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                set_once(&mut max_mmr_drift_bps, flag, parse_u64_flag(&value, flag)?)?;
            }
            "--max-ticks" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                let parsed = parse_u64_flag(&value, flag)?;
                if parsed == 0 {
                    return Err("--max-ticks must be >= 1".to_owned());
                }
                set_once(&mut max_ticks, flag, parsed)?;
            }
            "--papi-base-url" | "--base-url" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                set_once(
                    &mut papi_base_url,
                    "--papi-base-url",
                    parse_url_flag(&value, flag)?,
                )?;
            }
            "--sapi-base-url" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                set_once(&mut sapi_base_url, flag, parse_url_flag(&value, flag)?)?;
            }
            "--spot-base-url" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                set_once(&mut spot_base_url, flag, parse_url_flag(&value, flag)?)?;
            }
            "--fapi-base-url" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                set_once(&mut fapi_base_url, flag, parse_url_flag(&value, flag)?)?;
            }
            "--telegram-api-base-url" => {
                let value = next_utf8_value(inline, &mut iter, flag)?;
                set_once(
                    &mut telegram_api_base_url,
                    flag,
                    parse_url_flag(&value, flag)?,
                )?;
            }
            _ => return Err(format!("unknown argument: {flag}")),
        }
    }

    let mode_count = usize::from(mode_arg.is_some())
        + usize::from(check_preflight)
        + usize::from(emergency_cancel_all);
    if mode_count > 1 {
        return Err(
            "cannot combine --mode, --check-preflight, and --emergency-cancel-all".to_owned(),
        );
    }
    if execute_cancel_all && !emergency_cancel_all {
        return Err("--execute-cancel-all requires --emergency-cancel-all".to_owned());
    }

    let urls = EndpointUrls {
        papi_base: papi_base_url.unwrap_or_else(|| DEFAULT_PAPI_BASE_URL.to_owned()),
        sapi_base: sapi_base_url.unwrap_or_else(|| DEFAULT_SAPI_BASE_URL.to_owned()),
        spot_base: spot_base_url.unwrap_or_else(|| DEFAULT_SPOT_BASE_URL.to_owned()),
        fapi_base: fapi_base_url.unwrap_or_else(|| DEFAULT_FAPI_BASE_URL.to_owned()),
        telegram_api_base: telegram_api_base_url
            .unwrap_or_else(|| DEFAULT_TELEGRAM_API_BASE_URL.to_owned()),
    };
    let recv_window_ms = recv_window_ms.unwrap_or(DEFAULT_RECV_WINDOW_MS);
    let max_clock_skew_ms = max_clock_skew_ms.unwrap_or(DEFAULT_MAX_CLOCK_SKEW_MS);

    if check_preflight {
        return Ok(RunMode::CheckPreflight(PreflightConfig {
            recv_window_ms,
            max_clock_skew_ms,
            urls,
        }));
    }

    let symbols = parse_symbols(symbols_raw.as_deref().unwrap_or(DEFAULT_SYMBOLS))?;

    if emergency_cancel_all {
        return Ok(RunMode::EmergencyCancelAll(EmergencyCancelConfig {
            symbols,
            recv_window_ms,
            execute_cancel_all,
            urls,
        }));
    }

    let initial_usdt_whole = initial_usdt.unwrap_or(0);
    let initial_usdt_ticks = i64::try_from(initial_usdt_whole)
        .ok()
        .and_then(|v| v.checked_mul(USDT_SCALE_I64))
        .ok_or_else(|| "--initial-usdt is too large".to_owned())?;

    let tolerance = ReconcileTolerance::new(
        max_usdt_drift_ticks.unwrap_or(DEFAULT_MAX_USDT_DRIFT_TICKS),
        max_qty_drift_ticks.unwrap_or(DEFAULT_MAX_QTY_DRIFT_TICKS),
        max_mmr_drift_bps.unwrap_or(DEFAULT_MAX_MMR_DRIFT_BPS),
    )
    .map_err(|err| format!("invalid reconciliation tolerance: {err}"))?;

    let default_hb_sec = DEFAULT_HEARTBEAT_TIMEOUT_US / 1_000_000;

    Ok(RunMode::ShadowReadOnly(ShadowReadOnlyConfig {
        symbols,
        initial_usdt_ticks,
        state_dir,
        wal_dir,
        trace_dir,
        heartbeat_file,
        reconcile_interval_sec: reconcile_interval_sec.unwrap_or(DEFAULT_RECONCILE_INTERVAL_SEC),
        poll_interval_sec: poll_interval_sec.unwrap_or(DEFAULT_POLL_INTERVAL_SEC),
        heartbeat_timeout_sec: heartbeat_timeout_sec.unwrap_or(default_hb_sec),
        recv_window_ms,
        max_clock_skew_ms,
        tolerance,
        max_ticks,
        urls,
    }))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn argv(items: &[&str]) -> impl Iterator<Item = OsString> {
        items
            .iter()
            .map(OsString::from)
            .collect::<Vec<_>>()
            .into_iter()
    }

    #[test]
    fn defaults_to_shadow_readonly_with_section7_thresholds() {
        let parsed = parse_args(argv(&[])).unwrap();
        let RunMode::ShadowReadOnly(cfg) = parsed else {
            panic!("expected shadow-readonly");
        };
        assert_eq!(cfg.symbols.len(), 3);
        assert_eq!(cfg.initial_usdt_ticks, 0);
        assert_eq!(cfg.reconcile_interval_sec, 30);
        assert_eq!(cfg.poll_interval_sec, 5);
        assert_eq!(cfg.heartbeat_timeout_sec, 15);
        assert_eq!(cfg.recv_window_ms, 5_000);
        assert_eq!(cfg.max_clock_skew_ms, 250);
        assert_eq!(cfg.tolerance.max_usdt_drift_ticks, 100_000_000);
        assert_eq!(cfg.tolerance.max_qty_drift_ticks, 100_000);
        assert_eq!(cfg.tolerance.max_mmr_drift_bps, 50);
    }

    #[test]
    fn refuses_secret_flags_without_echoing_secret_values() {
        for flag in [
            "--api-key",
            "--api-secret",
            "--telegram-bot-token",
            "--slack-webhook-url",
        ] {
            let err = parse_args(argv(&[flag, "SUPER_SECRET_VALUE_999"])).unwrap_err();
            assert!(!err.contains("SUPER_SECRET_VALUE_999"));
            let inline = format!("{flag}=SUPER_SECRET_INLINE_999");
            let err_inline = parse_args(argv(&[&inline])).unwrap_err();
            assert!(!err_inline.contains("SUPER_SECRET_INLINE_999"));
        }
    }

    #[test]
    fn refuses_unknown_duplicate_zero_and_conflicting_flags() {
        assert!(parse_args(argv(&["--bogus"])).is_err());
        assert!(parse_args(argv(&["--mode", "live-orders"])).is_err());
        assert!(parse_args(argv(&["--poll-interval-sec", "0"])).is_err());
        assert!(parse_args(argv(&["--reconcile-interval-sec", "0"])).is_err());
        assert!(parse_args(argv(&["--heartbeat-timeout-sec", "0"])).is_err());
        assert!(parse_args(argv(&["--recv-window-ms", "0"])).is_err());
        assert!(parse_args(argv(&["--max-ticks", "0"])).is_err());
        assert!(parse_args(argv(&["--symbols", "BTCUSDT,BTCUSDT"])).is_err());
        assert!(parse_args(argv(&["--symbols", "bad-sym"])).is_err());
        assert!(parse_args(argv(&["--symbols", ""])).is_err());
        assert!(parse_args(argv(&["--symbols", "BTCUSDT", "--symbols", "ETHUSDT"])).is_err());
        assert!(parse_args(argv(&["--check-preflight", "--emergency-cancel-all"])).is_err());
        assert!(parse_args(argv(&["--execute-cancel-all"])).is_err());
        assert!(parse_args(argv(&[
            "--base-url",
            "http://127.0.0.1:8080",
            "--papi-base-url",
            "http://127.0.0.1:8081"
        ]))
        .is_err());
    }

    #[test]
    fn emergency_cancel_accepts_base_url_alias_and_execute_flag() {
        let parsed = parse_args(argv(&[
            "--emergency-cancel-all",
            "--symbols",
            "BTCUSDT,ETHUSDT",
            "--base-url",
            "http://127.0.0.1:9000/",
            "--sapi-base-url",
            "http://127.0.0.1:9000",
            "--recv-window-ms",
            "4000",
            "--execute-cancel-all",
        ]))
        .unwrap();
        let RunMode::EmergencyCancelAll(cfg) = parsed else {
            panic!("expected emergency-cancel-all");
        };
        assert_eq!(cfg.symbols.len(), 2);
        assert_eq!(cfg.recv_window_ms, 4_000);
        assert!(cfg.execute_cancel_all);
        assert_eq!(cfg.urls.papi_base, "http://127.0.0.1:9000");
    }

    #[test]
    fn resolves_status_dir_from_wal_parent_when_state_dir_omitted() {
        let parsed = parse_args(argv(&[
            "--wal-dir",
            "/var/lib/parangsae/wal",
            "--trace-dir",
            "/var/lib/parangsae/traces",
            "--heartbeat-file",
            "/var/lib/parangsae/run/heartbeat.epoch",
        ]))
        .unwrap();
        let RunMode::ShadowReadOnly(cfg) = parsed else {
            panic!("expected shadow-readonly");
        };
        let paths = cfg.resolve_paths(None);
        assert_eq!(paths.base_dir, PathBuf::from("/var/lib/parangsae"));
        assert_eq!(
            paths.status_file(),
            PathBuf::from("/var/lib/parangsae/latest-status.json")
        );
        assert_eq!(
            paths.telemetry_file(),
            PathBuf::from("/var/lib/parangsae/telemetry.jsonl")
        );
        assert_eq!(
            paths.wal_file(),
            PathBuf::from("/var/lib/parangsae/wal/shadow.wal")
        );
    }
}
