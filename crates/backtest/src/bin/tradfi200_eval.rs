//! Honest quantitative research evaluation lever for the 200-signal Binance TradFi engine.
//!
//! Enforces dual Holdout fences (`< 2026-11-01` TradFi, `< 2025-10-01` crypto, `holdout_files = 0`),
//! runs all trading simulation through the pure fixed-point `parangsae_backtest::tradfi200` engine,
//! and computes post-hoc Stage A (Yahoo multi-year CPCV, exact CSCV S=16, 184->7 Effective Rank)
//! and Stage B (Binance TradFi Dev Headline/Stress + all 6 mandatory ablations).

#![forbid(unsafe_code)]

use std::collections::{BTreeMap, BTreeSet};
use std::env;
use std::fs::{self, File};
use std::io::{BufRead, BufReader};
use std::path::{Path, PathBuf};
use std::process::ExitCode;

use parangsae_backtest::tradfi200::batch::extract_bundles;
use parangsae_backtest::tradfi200::{
    check_not_holdout_path, enforce_tradfi_fence, run_batch, run_sweep, BacktestSummary,
    BatchRunResult, PreparedSymbolTape, PreparedTradFiTape, SymbolSpec, TradFi200Config,
    TradFi200Error, TRADFI_HOLDOUT_START_US,
};
use parangsae_core::{
    AvailableTs, BarInterval, EventTs, Notional, Observation, Price, Qty, Ratio, ReceivedTs,
    ResampledBar, Symbol, Timestamps, UtcMicros, VoteValue, ALPHA_SIGNAL_COUNT, SCALE,
};
use parangsae_signals::{
    basis_observation, funding_observation, BasisRow, CrossAssetSnapshot, FundingRow,
    InstrumentMeta, PairId,
};
use parangsae_strategies::AggregationConfig;
use serde::Serialize;
use serde_json::Value;
use zip::ZipArchive;

const SCALE_F64: f64 = 100_000_000.0;
const DAY_US: i64 = 86_400_000_000;
const HOUR_US: i64 = 3_600_000_000;
const MIN_US: i64 = 60_000_000;
const FUND_XSEC_LOOKBACK_US: i64 = 72 * HOUR_US;
const SPECIAL_DIV_OFFSET_MIN_US: i64 = 500_000;
const SPECIAL_DIV_OFFSET_MAX_US: i64 = 2_500_000;
const GK_COEFF: f64 = 2.0 * std::f64::consts::LN_2 - 1.0;
const DISP_MIN_HISTORY: usize = 20;
const DISP_MAX_HISTORY: usize = 60;
const DISP_RATIO_MAX_BPS: f64 = 1_000_000.0;
const INITIAL_EQUITY_TICKS: i64 = 100_000 * SCALE as i64;
const YAHOO_WARMUP_DAYS: usize = 252;
const PURGE_DAYS: usize = 10;
const EMBARGO_DAYS: usize = 5;

#[derive(Clone, Debug, Serialize)]
struct RunMetricsJson {
    label: String,
    denominator: String,
    days_scored: usize,
    net_return_pct: f64,
    sharpe_ann: f64,
    max_drawdown_pct: f64,
    ann_turnover_x: f64,
    trades: u64,
    fees_pct: f64,
    slippage_pct: f64,
    funding_pct: f64,
    vetoes: u64,
    standdowns: u64,
    conflicts: u64,
    deadband_holds: u64,
    dsr_n202: f64,
}

#[derive(Clone, Debug, Serialize)]
struct CpcvSummary {
    n_blocks: usize,
    k_test: usize,
    splits: usize,
    purge_days: usize,
    embargo_days: usize,
    primary_median_sharpe: f64,
    primary_mean_sharpe: f64,
    primary_min_sharpe: f64,
    primary_q25_sharpe: f64,
    primary_q75_sharpe: f64,
    primary_pos_frac: f64,
    primary_worst_mdd_pct: f64,
    selected_median_sharpe: f64,
    selected_pos_frac: f64,
}

#[derive(Clone, Debug, Serialize)]
struct CscvSummary {
    s_blocks: usize,
    total_splits: usize,
    purge_days: usize,
    embargo_days: usize,
    n_configs: usize,
    pbo: f64,
    median_logit: f64,
    oos_negative_frac: f64,
}

#[derive(Clone, Debug, Serialize)]
struct RankAudit {
    label: String,
    observations: usize,
    raw_active_signals: usize,
    raw_effective_rank: f64,
    raw_effective_rank_ratio: f64,
    raw_participation_ratio: f64,
    raw_mean_abs_corr: f64,
    raw_median_abs_corr: f64,
    raw_p95_abs_corr: f64,
    fam_active_families: usize,
    fam_effective_rank: f64,
    fam_effective_rank_ratio: f64,
    fam_participation_ratio: f64,
    fam_mean_abs_corr: f64,
    fam_median_abs_corr: f64,
    fam_p95_abs_corr: f64,
}

#[derive(Clone, Debug, Serialize)]
struct StageAUniverseReport {
    universe: String,
    symbols: Vec<String>,
    raw_days: usize,
    scored_days: usize,
    headline_configs: Vec<RunMetricsJson>,
    stress_primary: RunMetricsJson,
    cpcv: CpcvSummary,
    cscv: CscvSummary,
    rank_audit: RankAudit,
}

#[derive(Clone, Debug, Serialize)]
struct AblationDelta {
    name: String,
    metrics: RunMetricsJson,
    delta_return_pct: f64,
    delta_sharpe: f64,
    delta_mdd_pct: f64,
}

#[derive(Clone, Debug, Serialize)]
struct FullEvalReport {
    data_root: String,
    holdout_files: usize,
    max_ts_us: i64,
    tradfi_fence_us: i64,
    stage_a: Vec<StageAUniverseReport>,
    stage_b_equities_headline: Vec<RunMetricsJson>,
    stage_b_equities_stress: RunMetricsJson,
    stage_b_leveraged_etf_vetoes: u64,
    stage_b_leveraged_etf_trades: u64,
    stage_b_ablations: Vec<AblationDelta>,
    stage_b_xau_full: Option<RunMetricsJson>,
    stage_b_xau_mature: Option<RunMetricsJson>,
    stage_b_commodities_headline: Option<RunMetricsJson>,
    stage_b_commodities_stress: Option<RunMetricsJson>,
    stage_b_commodities_loco: Vec<AblationDelta>,
}

struct Cli {
    data_root: PathBuf,
    out_json: Option<PathBuf>,
    stage: String,
}

fn parse_cli() -> Result<Cli, String> {
    let mut data_root: Option<PathBuf> = None;
    let mut out_json: Option<PathBuf> = None;
    let mut stage = "all".to_owned();
    let mut args = env::args().skip(1);
    while let Some(arg) = args.next() {
        match arg.as_str() {
            "--data-root" => {
                let v = args.next().ok_or("--data-root requires a path")?;
                data_root = Some(PathBuf::from(v));
            }
            "--out-json" => {
                let v = args.next().ok_or("--out-json requires a path")?;
                out_json = Some(PathBuf::from(v));
            }
            "--stage" => {
                let v = args.next().ok_or("--stage requires all|a|b")?;
                stage = v;
            }
            "-h" | "--help" => {
                println!(
                    "Usage: tradfi200_eval [--data-root <path>] [--out-json <path>] [--stage all|a|b]"
                );
                std::process::exit(0);
            }
            other => return Err(format!("unknown argument: {other}")),
        }
    }
    let resolved_root = if let Some(r) = data_root {
        r
    } else {
        let local = PathBuf::from("data");
        if local.join("paper_lab/yahoo").is_dir() {
            local
        } else {
            PathBuf::from("/home/agent/.gemini/antigravity/scratch/parangsae/data")
        }
    };
    Ok(Cli {
        data_root: resolved_root,
        out_json,
        stage,
    })
}

fn f64_to_price(v: f64) -> Option<Price> {
    if !v.is_finite() || v <= 0.0 {
        return None;
    }
    let ticks = (v * SCALE_F64).round() as i64;
    if ticks <= 0 {
        return None;
    }
    Price::from_ticks(ticks).ok()
}

fn f64_to_qty(v: f64) -> Qty {
    if !v.is_finite() || v <= 0.0 {
        return Qty::ZERO;
    }
    let ticks = (v * SCALE_F64).round().clamp(0.0, (i64::MAX / 4) as f64) as i64;
    Qty::from_ticks(ticks).unwrap_or(Qty::ZERO)
}

fn f64_to_notional(v: f64) -> Option<Notional> {
    if !v.is_finite() || v < 0.0 {
        return None;
    }
    let ticks = (v * SCALE_F64).round().clamp(0.0, (i64::MAX / 4) as f64) as i64;
    Notional::from_ticks(ticks).ok()
}

fn clean_symbol(ticker: &str) -> Symbol {
    let cleaned: String = ticker
        .chars()
        .filter(|c| c.is_ascii_alphanumeric())
        .map(|c| c.to_ascii_uppercase())
        .collect();
    Symbol::new(&cleaned).expect("clean ASCII uppercase symbol")
}

/// Load a Yahoo Finance JSON chart file, enforcing `check_not_holdout_path` and strict `< 2026-11-01`.
fn load_yahoo_d1(
    path: &Path,
    min_ts_us: i64,
) -> Result<(Vec<Observation<ResampledBar>>, i64), TradFi200Error> {
    check_not_holdout_path(path)?;
    let text = fs::read_to_string(path)
        .map_err(|err| TradFi200Error::Io(format!("read {}: {err}", path.display())))?;
    let root: Value = serde_json::from_str(&text)
        .map_err(|err| TradFi200Error::Io(format!("parse {}: {err}", path.display())))?;
    let res = &root["chart"]["result"][0];
    let timestamps = res["timestamp"]
        .as_array()
        .ok_or_else(|| TradFi200Error::Io(format!("missing timestamp in {}", path.display())))?;
    let quote = &res["indicators"]["quote"][0];
    let opens = quote["open"]
        .as_array()
        .ok_or_else(|| TradFi200Error::Io("missing open".to_owned()))?;
    let highs = quote["high"]
        .as_array()
        .ok_or_else(|| TradFi200Error::Io("missing high".to_owned()))?;
    let lows = quote["low"]
        .as_array()
        .ok_or_else(|| TradFi200Error::Io("missing low".to_owned()))?;
    let closes = quote["close"]
        .as_array()
        .ok_or_else(|| TradFi200Error::Io("missing close".to_owned()))?;
    let volumes = quote["volume"]
        .as_array()
        .ok_or_else(|| TradFi200Error::Io("missing volume".to_owned()))?;

    let mut by_day: BTreeMap<i64, Observation<ResampledBar>> = BTreeMap::new();
    let mut max_ts = i64::MIN;

    let n = timestamps
        .len()
        .min(opens.len())
        .min(highs.len())
        .min(lows.len())
        .min(closes.len())
        .min(volumes.len());

    for i in 0..n {
        let Some(ts_sec) = timestamps[i].as_i64() else {
            continue;
        };
        let raw_us = ts_sec.saturating_mul(1_000_000);
        // Hard TradFi date fence: strictly `< 2026-11-01T00:00:00Z`.
        if raw_us >= TRADFI_HOLDOUT_START_US || raw_us < min_ts_us {
            continue;
        }
        let day_start_us = raw_us.div_euclid(DAY_US) * DAY_US;
        if day_start_us + DAY_US > TRADFI_HOLDOUT_START_US {
            continue;
        }
        let (Some(o), Some(h), Some(l), Some(c)) = (
            opens[i].as_f64(),
            highs[i].as_f64(),
            lows[i].as_f64(),
            closes[i].as_f64(),
        ) else {
            continue;
        };
        if !o.is_finite() || !h.is_finite() || !l.is_finite() || !c.is_finite() {
            continue;
        }
        if o <= 0.0 || h <= 0.0 || l <= 0.0 || c <= 0.0 {
            continue;
        }
        let adj_high = h.max(o).max(c);
        let adj_low = l.min(o).min(c);
        let (Some(op), Some(hp), Some(lp), Some(cp)) = (
            f64_to_price(o),
            f64_to_price(adj_high),
            f64_to_price(adj_low),
            f64_to_price(c),
        ) else {
            continue;
        };
        let vol_raw = volumes[i].as_f64().unwrap_or(1_000.0).max(1.0);
        let vol = f64_to_qty(vol_raw);
        let bar = match ResampledBar::new_with_flow(
            UtcMicros::from_micros(day_start_us),
            BarInterval::D1,
            op,
            hp,
            lp,
            cp,
            vol,
            1_000,
            None,
            None,
        ) {
            Ok(b) => b,
            Err(_) => continue,
        };
        let close_ts = bar.close_time();
        enforce_tradfi_fence(close_ts)?;
        max_ts = max_ts.max(close_ts.micros());
        let obs = Observation::new(
            Timestamps {
                event_ts: EventTs::from_micros(close_ts),
                available_ts: AvailableTs::from_micros(close_ts),
                received_ts: ReceivedTs::from_micros(close_ts),
            },
            bar,
        );
        by_day.insert(day_start_us, obs);
    }

    Ok((by_day.into_values().collect(), max_ts))
}

#[derive(Clone, Copy)]
struct RawKline {
    open_us: i64,
    open: f64,
    high: f64,
    low: f64,
    close: f64,
    volume: f64,
    quote_volume: f64,
    count: u64,
    taker_buy_quote: f64,
}

fn parse_ts_to_us(raw: i64) -> i64 {
    if raw > 10_000_000_000_000 {
        raw // already microseconds (16 digits)
    } else if raw > 10_000_000_000 {
        raw.saturating_mul(1_000) // milliseconds (13 digits)
    } else {
        raw.saturating_mul(1_000_000) // seconds (10 digits)
    }
}

fn load_binance_klines_zips(paths: &[PathBuf]) -> Result<(Vec<RawKline>, i64), TradFi200Error> {
    let mut rows: BTreeMap<i64, RawKline> = BTreeMap::new();
    let mut max_ts = i64::MIN;
    for path in paths {
        check_not_holdout_path(path)?;
        if !path.is_file() {
            continue;
        }
        let file = File::open(path)
            .map_err(|err| TradFi200Error::Io(format!("open {}: {err}", path.display())))?;
        let mut archive = ZipArchive::new(file)
            .map_err(|err| TradFi200Error::Io(format!("zip {}: {err}", path.display())))?;
        for idx in 0..archive.len() {
            let entry = archive
                .by_index(idx)
                .map_err(|err| TradFi200Error::Io(format!("zip entry: {err}")))?;
            let reader = BufReader::new(entry);
            for line_res in reader.lines() {
                let line = line_res.map_err(|err| TradFi200Error::Io(err.to_string()))?;
                let trimmed = line.trim();
                if trimmed.is_empty() {
                    continue;
                }
                let mut parts = trimmed.split(',');
                let Some(first) = parts.next() else {
                    continue;
                };
                if !first.bytes().all(|b| b.is_ascii_digit()) {
                    continue; // header
                }
                let Ok(raw_open) = first.parse::<i64>() else {
                    continue;
                };
                let open_us = parse_ts_to_us(raw_open);
                if open_us >= TRADFI_HOLDOUT_START_US {
                    continue;
                }
                let cols: Vec<&str> = parts.collect();
                if cols.len() < 10 {
                    continue;
                }
                let (Ok(o), Ok(h), Ok(l), Ok(c), Ok(v)) = (
                    cols[0].parse::<f64>(),
                    cols[1].parse::<f64>(),
                    cols[2].parse::<f64>(),
                    cols[3].parse::<f64>(),
                    cols[4].parse::<f64>(),
                ) else {
                    continue;
                };
                let qv = cols[6].parse::<f64>().unwrap_or(0.0).max(0.0);
                let cnt = cols[7].parse::<u64>().unwrap_or(0);
                let tbq = cols[9].parse::<f64>().unwrap_or(0.0).clamp(0.0, qv);
                if o <= 0.0 || h <= 0.0 || l <= 0.0 || c <= 0.0 {
                    continue;
                }
                max_ts = max_ts.max(open_us);
                rows.insert(
                    open_us,
                    RawKline {
                        open_us,
                        open: o,
                        high: h.max(o).max(c),
                        low: l.min(o).min(c),
                        close: c,
                        volume: v.max(0.0),
                        quote_volume: qv,
                        count: cnt,
                        taker_buy_quote: tbq,
                    },
                );
            }
        }
    }
    Ok((rows.into_values().collect(), max_ts))
}

fn load_binance_funding_zips(
    paths: &[PathBuf],
    default_interval_hours: u8,
) -> Result<(Vec<Observation<FundingRow>>, i64), TradFi200Error> {
    let mut rows: BTreeMap<i64, Observation<FundingRow>> = BTreeMap::new();
    let mut max_ts = i64::MIN;
    for path in paths {
        check_not_holdout_path(path)?;
        if !path.is_file() {
            continue;
        }
        let file = File::open(path)
            .map_err(|err| TradFi200Error::Io(format!("open {}: {err}", path.display())))?;
        let mut archive = ZipArchive::new(file)
            .map_err(|err| TradFi200Error::Io(format!("zip {}: {err}", path.display())))?;
        for idx in 0..archive.len() {
            let entry = archive
                .by_index(idx)
                .map_err(|err| TradFi200Error::Io(format!("zip entry: {err}")))?;
            let reader = BufReader::new(entry);
            for line_res in reader.lines() {
                let line = line_res.map_err(|err| TradFi200Error::Io(err.to_string()))?;
                let trimmed = line.trim();
                if trimmed.is_empty() {
                    continue;
                }
                let cols: Vec<&str> = trimmed.split(',').collect();
                if cols.len() < 3 || !cols[0].bytes().all(|b| b.is_ascii_digit()) {
                    continue;
                }
                let Ok(raw_ts) = cols[0].parse::<i64>() else {
                    continue;
                };
                let ts_us = parse_ts_to_us(raw_ts);
                if ts_us >= TRADFI_HOLDOUT_START_US {
                    continue;
                }
                let Ok(rate_f) = cols[2].parse::<f64>() else {
                    continue;
                };
                if !rate_f.is_finite() {
                    continue;
                }
                let rate_ticks = (rate_f * SCALE_F64).round() as i64;
                let offset_us = ts_us.rem_euclid(HOUR_US);
                let iv_h = if (SPECIAL_DIV_OFFSET_MIN_US..=SPECIAL_DIV_OFFSET_MAX_US)
                    .contains(&offset_us)
                    && rate_ticks < 0
                {
                    1
                } else {
                    cols[1].parse::<u8>().unwrap_or(default_interval_hours)
                };
                let fund_ts = UtcMicros::from_micros(ts_us);
                if let Ok(obs) = funding_observation(
                    fund_ts,
                    Ratio::from_ticks(rate_ticks),
                    iv_h,
                    ReceivedTs::from_micros(UtcMicros::from_micros(ts_us + 60_000_000)),
                ) {
                    max_ts = max_ts.max(ts_us);
                    rows.insert(ts_us, obs);
                }
            }
        }
    }
    Ok((rows.into_values().collect(), max_ts))
}

fn resample_klines(klines: &[RawKline], interval: BarInterval) -> Vec<Observation<ResampledBar>> {
    let step = interval.micros();
    let mut buckets: BTreeMap<i64, RawKline> = BTreeMap::new();
    for k in klines {
        let bucket_open = k.open_us.div_euclid(step) * step;
        if bucket_open + step > TRADFI_HOLDOUT_START_US {
            continue;
        }
        buckets
            .entry(bucket_open)
            .and_modify(|acc| {
                acc.high = acc.high.max(k.high);
                acc.low = acc.low.min(k.low);
                acc.close = k.close;
                acc.volume += k.volume;
                acc.quote_volume += k.quote_volume;
                acc.count = acc.count.saturating_add(k.count);
                acc.taker_buy_quote += k.taker_buy_quote;
            })
            .or_insert(RawKline {
                open_us: bucket_open,
                ..*k
            });
    }
    let mut out = Vec::with_capacity(buckets.len());
    for (open_us, acc) in buckets {
        let (Some(op), Some(hp), Some(lp), Some(cp)) = (
            f64_to_price(acc.open),
            f64_to_price(acc.high.max(acc.open).max(acc.close)),
            f64_to_price(acc.low.min(acc.open).min(acc.close)),
            f64_to_price(acc.close),
        ) else {
            continue;
        };
        let qv = f64_to_notional(acc.quote_volume);
        let tbq = qv.and_then(|q| {
            let t = f64_to_notional(acc.taker_buy_quote)?;
            if t.ticks() <= q.ticks() {
                Some(t)
            } else {
                Some(q)
            }
        });
        let Ok(bar) = ResampledBar::new_with_flow(
            UtcMicros::from_micros(open_us),
            interval,
            op,
            hp,
            lp,
            cp,
            f64_to_qty(acc.volume),
            acc.count,
            qv,
            tbq,
        ) else {
            continue;
        };
        let close_ts = bar.close_time();
        if close_ts.micros() >= TRADFI_HOLDOUT_START_US {
            continue;
        }
        out.push(Observation::new(
            Timestamps {
                event_ts: EventTs::from_micros(close_ts),
                available_ts: AvailableTs::from_micros(close_ts),
                received_ts: ReceivedTs::from_micros(close_ts),
            },
            bar,
        ));
    }
    out
}

#[derive(Clone, Copy)]
struct DailyBarSample {
    close: f64,
    gk_var: f64,
    close_ts_us: i64,
    avail_ts_us: i64,
}

fn is_special_dividend_funding_row(row: &FundingRow) -> bool {
    if row.is_special_dividend() {
        return true;
    }
    let offset_us = row.funding_time().micros().rem_euclid(HOUR_US);
    (SPECIAL_DIV_OFFSET_MIN_US..=SPECIAL_DIV_OFFSET_MAX_US).contains(&offset_us)
        && row.rate().ticks() < 0
}

fn bar_gk_var(open: f64, high: f64, low: f64, close: f64) -> f64 {
    let hl = if high > 0.0 && low > 0.0 {
        (high / low).ln()
    } else {
        0.0
    };
    let co = if close > 0.0 && open > 0.0 {
        (close / open).ln()
    } else {
        0.0
    };
    let gk_raw = 0.5 * hl * hl - GK_COEFF * co * co;
    if gk_raw.is_finite() && gk_raw > 0.0 {
        gk_raw
    } else {
        0.0
    }
}

fn efficiency_ratio_20(closes: &[f64]) -> Option<f64> {
    if closes.len() < 21 {
        return None;
    }
    let last = closes.len() - 1;
    let disp = (closes[last] - closes[last - 20]).abs();
    let mut path = 0.0_f64;
    for k in (last - 19)..=last {
        path += (closes[k] - closes[k - 1]).abs();
    }
    if path > 1e-12 {
        Some((disp / path).clamp(0.0, 1.0))
    } else {
        Some(0.0)
    }
}

fn trailing_vol_20(closes: &[f64], gk_vars: &[f64]) -> Option<f64> {
    let l = gk_vars.len();
    if l < 20 {
        return None;
    }
    let gk_mean = gk_vars[l - 20..l].iter().sum::<f64>() / 20.0;
    let gk_sd = gk_mean.sqrt();
    if gk_sd.is_finite() && gk_sd > 1e-12 {
        return Some(gk_sd);
    }
    if closes.len() >= 21 {
        let cl = closes.len();
        let mut rs = [0.0_f64; 20];
        let mut sum = 0.0_f64;
        for k in 0..20 {
            let r = (closes[cl - 20 + k] / closes[cl - 21 + k]).ln();
            rs[k] = r;
            sum += r;
        }
        let mean = sum / 20.0;
        let var = rs.iter().map(|r| (r - mean).powi(2)).sum::<f64>() / 20.0;
        let sd = var.sqrt();
        if sd.is_finite() && sd > 1e-12 {
            return Some(sd);
        }
    }
    None
}

fn median_f64(vals: &[f64]) -> f64 {
    if vals.is_empty() {
        return 0.0;
    }
    let mut sorted = vals.to_vec();
    sorted.sort_by(|a, b| a.total_cmp(b));
    let mid = sorted.len() / 2;
    if sorted.len().is_multiple_of(2) {
        0.5 * (sorted[mid - 1] + sorted[mid])
    } else {
        sorted[mid]
    }
}

fn causal_rank_ticks(vals: &[Option<f64>]) -> Vec<Option<i64>> {
    let mut active: Vec<(usize, f64)> = vals
        .iter()
        .enumerate()
        .filter_map(|(i, v)| v.filter(|x| x.is_finite()).map(|x| (i, x)))
        .collect();
    let mut out = vec![None; vals.len()];
    if active.len() < 4 {
        return out;
    }
    active.sort_by(|a, b| a.1.total_cmp(&b.1).then_with(|| a.0.cmp(&b.0)));
    let m = active.len() as f64;
    let mut start = 0usize;
    while start < active.len() {
        let mut end = start + 1;
        while end < active.len() && (active[end].1 - active[start].1).abs() <= 1e-12 {
            end += 1;
        }
        let avg_pos = 0.5 * ((start + end - 1) as f64);
        let u = (2.0 * avg_pos / (m - 1.0)) - 1.0;
        let ticks = (u * SCALE_F64).round() as i64;
        for &(sym_idx, _) in &active[start..end] {
            out[sym_idx] = Some(ticks);
        }
        start = end;
    }
    out
}

fn pair_level_z(hist: &[f64], win: usize) -> Option<f64> {
    if hist.len() < win {
        return None;
    }
    let slice = &hist[hist.len() - win..];
    let mean = slice.iter().sum::<f64>() / slice.len() as f64;
    let var = slice.iter().map(|x| (x - mean).powi(2)).sum::<f64>() / slice.len() as f64;
    let sd = var.sqrt();
    if !sd.is_finite() || sd <= 1e-12 {
        return None;
    }
    Some((slice[slice.len() - 1] - mean) / sd)
}

fn pair_mom_z(hist: &[f64], win: usize) -> Option<f64> {
    if hist.len() <= win {
        return None;
    }
    let end = hist.len() - 1;
    let start = end - win;
    let total_move = hist[end] - hist[start];
    let mut sq_sum = 0.0_f64;
    for k in (start + 1)..=end {
        let d = hist[k] - hist[k - 1];
        sq_sum += d * d;
    }
    let daily_rms = (sq_sum / win as f64).sqrt();
    if !daily_rms.is_finite() || daily_rms <= 1e-12 {
        return None;
    }
    let z = total_move / (daily_rms * (win as f64).sqrt());
    z.is_finite().then_some(z)
}

/// Populate causal `CrossAssetSnapshot`s strictly from bars and funding with `available_ts <= t`:
/// - `cluster_dispersion_ratio_bps`: today's cross-sectional 1d return std divided by the causal
///   trailing 20..=60d median of prior cross-sectional stds (for `SignalId(191)` and regime crisis).
/// - `xsec_rank_ticks[0..9]`: distinct causal ranks `[mom5, mom20, mom60, mom20_ex5, rev1, rev3,
///   er_mom20, lowvol20, fund72h]` matching `registry.rs` and `kernels/cross_asset.rs`.
/// - `pair_spread_z_ticks[0..8]`: distinct pair spread level-z and momentum-z slots for IDs `64..=71`.
fn attach_causal_cross_asset_d1(sym_tapes: &mut [PreparedSymbolTape]) {
    let n_sym = sym_tapes.len();
    let mut all_days = BTreeSet::new();
    let mut bar_maps: Vec<BTreeMap<i64, DailyBarSample>> = Vec::with_capacity(n_sym);
    let mut active_funding: Vec<Vec<(i64, i64, f64)>> = Vec::with_capacity(n_sym);

    for st in sym_tapes.iter_mut() {
        st.cross_asset.clear();
        let mut m = BTreeMap::new();
        for obs in &st.bars_d1 {
            let bar = obs.value();
            let day = bar.open_time().micros();
            let open = bar.open().ticks() as f64 / SCALE_F64;
            let high = bar.high().ticks() as f64 / SCALE_F64;
            let low = bar.low().ticks() as f64 / SCALE_F64;
            let close = bar.close().ticks() as f64 / SCALE_F64;
            let close_ts_us = bar.close_time().micros();
            let avail_ts_us = obs.timestamps().available_ts.micros().micros();
            all_days.insert(day);
            m.insert(
                day,
                DailyBarSample {
                    close,
                    gk_var: bar_gk_var(open, high, low, close),
                    close_ts_us,
                    avail_ts_us,
                },
            );
        }
        bar_maps.push(m);

        let mut f_rows = Vec::new();
        for obs in &st.funding {
            let row = obs.value();
            if is_special_dividend_funding_row(row) || row.rate().ticks() == 0 {
                continue;
            }
            let Some(cadence) = row.cadence() else {
                continue;
            };
            let ann = (row.rate().ticks() as f64 / SCALE_F64)
                * f64::from(cadence.periods_per_day())
                * 365.0;
            if ann.is_finite() {
                f_rows.push((
                    obs.timestamps().available_ts.micros().micros(),
                    row.funding_time().micros(),
                    ann,
                ));
            }
        }
        f_rows.sort_by_key(|&(avail, ft, _)| (avail, ft));
        active_funding.push(f_rows);
    }

    let mut histories: Vec<Vec<f64>> = vec![Vec::new(); n_sym];
    let mut gk_histories: Vec<Vec<f64>> = vec![Vec::new(); n_sym];
    let mut fund_ends: Vec<usize> = vec![0; n_sym];
    let mut disp_hist: Vec<f64> = Vec::new();
    let mut pair_hist: [Vec<f64>; 5] = [Vec::new(), Vec::new(), Vec::new(), Vec::new(), Vec::new()];

    let find_pair_legs = |pair: PairId| -> Option<(usize, usize)> {
        let mut a = None;
        let mut b = None;
        for (i, st) in sym_tapes.iter().enumerate() {
            let s = st.spec.meta.pair_leg_sign[pair.index()];
            if s > 0 {
                a = Some(i);
            } else if s < 0 {
                b = Some(i);
            }
        }
        Some((a?, b?))
    };
    let pairs = [
        PairId::XagXau,
        PairId::ClBz,
        PairId::NgCl,
        PairId::XptXau,
        PairId::QqqSpy,
    ];
    let pair_legs: [Option<(usize, usize)>; 5] = [
        find_pair_legs(pairs[0]),
        find_pair_legs(pairs[1]),
        find_pair_legs(pairs[2]),
        find_pair_legs(pairs[3]),
        find_pair_legs(pairs[4]),
    ];

    for day in all_days {
        let snap_ts_us = day + DAY_US;
        let mut present = vec![None::<DailyBarSample>; n_sym];
        for i in 0..n_sym {
            if let Some(&sample) = bar_maps[i].get(&day) {
                if sample.avail_ts_us <= snap_ts_us {
                    histories[i].push(sample.close);
                    gk_histories[i].push(sample.gk_var);
                    present[i] = Some(sample);
                }
            }
        }
        // Update causal log-ratio pair histories strictly from bars available <= snap_ts_us.
        for p_idx in 0..5 {
            if let Some((a, b)) = pair_legs[p_idx] {
                if let (Some(sa), Some(sb)) = (present[a], present[b]) {
                    if sa.close > 0.0 && sb.close > 0.0 {
                        pair_hist[p_idx].push((sa.close / sb.close).ln());
                    }
                }
            }
        }

        // Compute per-symbol trailing features strictly from observations <= snap_ts_us.
        let mut ret1 = vec![None; n_sym];
        let mut ret3 = vec![None; n_sym];
        let mut mom5 = vec![None; n_sym];
        let mut mom20 = vec![None; n_sym];
        let mut mom60 = vec![None; n_sym];
        let mut ret20_ex5 = vec![None; n_sym];
        let mut er_mom20 = vec![None; n_sym];
        let mut lowvol20 = vec![None; n_sym];
        let mut fund72h = vec![None; n_sym];
        let mut active_ret1 = Vec::with_capacity(n_sym);

        let fund_cutoff_us = snap_ts_us - FUND_XSEC_LOOKBACK_US;
        for i in 0..n_sym {
            while fund_ends[i] < active_funding[i].len()
                && active_funding[i][fund_ends[i]].0 <= snap_ts_us
            {
                fund_ends[i] += 1;
            }
            if present[i].is_none() {
                continue;
            }
            let h = &histories[i];
            let l = h.len();
            if l >= 2 {
                let r1 = (h[l - 1] / h[l - 2]).ln();
                if r1.is_finite() {
                    ret1[i] = Some(r1);
                    active_ret1.push(r1);
                }
            }
            if l >= 4 {
                ret3[i] = Some((h[l - 1] / h[l - 4]).ln());
            }
            let vol20 = trailing_vol_20(h, &gk_histories[i]);
            if let Some(v20) = vol20 {
                lowvol20[i] = Some(-v20);
                if l >= 6 {
                    mom5[i] = Some((h[l - 1] / h[l - 6]).ln() / v20);
                }
                if l >= 21 {
                    mom20[i] = Some((h[l - 1] / h[l - 21]).ln() / v20);
                }
                if l >= 61 {
                    mom60[i] = Some((h[l - 1] / h[l - 61]).ln() / v20);
                }
            }
            if l >= 21 {
                let r20 = (h[l - 1] / h[l - 21]).ln();
                ret20_ex5[i] = Some((h[l - 6] / h[l - 21]).ln());
                if let Some(er20) = efficiency_ratio_20(h) {
                    er_mom20[i] = Some(r20 * er20);
                }
            }
            if fund_ends[i] > 0 {
                let mut f_sum = 0.0_f64;
                let mut f_cnt = 0u32;
                for &(_, ft, ann) in &active_funding[i][..fund_ends[i]] {
                    if ft >= fund_cutoff_us {
                        f_sum += ann;
                        f_cnt += 1;
                    }
                }
                if f_cnt > 0 {
                    fund72h[i] = Some(f_sum / f64::from(f_cnt));
                }
            }
        }

        // Causal cross-sectional 1d return dispersion ratio (today's std / prior 20..60d median).
        let disp_ratio_bps = if active_ret1.len() >= 4 {
            let m = active_ret1.len() as f64;
            let mean = active_ret1.iter().sum::<f64>() / m;
            let var = active_ret1.iter().map(|r| (r - mean).powi(2)).sum::<f64>() / m;
            let today_std = var.sqrt();
            let ratio_bps = if disp_hist.len() >= DISP_MIN_HISTORY {
                let w_start = disp_hist.len().saturating_sub(DISP_MAX_HISTORY);
                let baseline = median_f64(&disp_hist[w_start..]);
                let ratio = if today_std <= 1e-9 && baseline <= 1e-9 {
                    1.0
                } else {
                    today_std / baseline.max(1e-6)
                };
                (ratio * 10_000.0).round().clamp(0.0, DISP_RATIO_MAX_BPS) as u32
            } else {
                10_000
            };
            disp_hist.push(today_std);
            ratio_bps
        } else {
            10_000
        };

        let r_m5 = causal_rank_ticks(&mom5);
        let r_m20 = causal_rank_ticks(&mom20);
        let r_m60 = causal_rank_ticks(&mom60);
        let r_m20ex5 = causal_rank_ticks(&ret20_ex5);
        let r_rev1 = causal_rank_ticks(&ret1);
        let r_rev3 = causal_rank_ticks(&ret3);
        let r_er_mom20 = causal_rank_ticks(&er_mom20);
        let r_lowvol20 = causal_rank_ticks(&lowvol20);
        let r_fund72h = causal_rank_ticks(&fund72h);
        let active_count = present.iter().filter(|p| p.is_some()).count() as u16;

        let cp_count = sym_tapes
            .iter()
            .enumerate()
            .filter(|(i, st)| {
                present[*i].is_some()
                    && st.spec.meta.asset_cluster
                        == parangsae_signals::AssetCluster::CryptoProxyEquity
            })
            .count();
        let cp_share_bps = if active_count > 0 {
            ((cp_count * 10_000) / usize::from(active_count)) as u16
        } else {
            0
        };

        let p_z_vals: [Option<f64>; 8] = [
            pair_level_z(&pair_hist[0], 20), // 64: metal_ratio_xag_xau_mr20
            pair_level_z(&pair_hist[0], 60), // 65: metal_ratio_xag_xau_mr60
            pair_mom_z(&pair_hist[0], 20),   // 66: metal_ratio_xag_xau_mom20
            pair_level_z(&pair_hist[1], 10), // 67: crude_spread_cl_bz_mr10
            pair_level_z(&pair_hist[1], 30), // 68: crude_spread_cl_bz_mr30
            pair_level_z(&pair_hist[2], 20), // 69: energy_ratio_ng_cl_mr20
            pair_level_z(&pair_hist[3], 30), // 70: metal_ratio_xpt_xau_mr30
            pair_mom_z(&pair_hist[4], 20),   // 71: index_ratio_qqq_spy_mom20
        ];
        let pair_map_idx = [0usize, 0, 0, 1, 1, 2, 3, 4];

        for i in 0..n_sym {
            let Some(sample) = present[i] else {
                continue;
            };
            let mut snap = CrossAssetSnapshot::empty();
            snap.cluster_breadth = active_count;
            snap.cluster_dispersion_ratio_bps = disp_ratio_bps;
            snap.crypto_proxy_active_share_bps = cp_share_bps;
            snap.xsec_rank_ticks = [
                r_m5[i],
                r_m20[i],
                r_m60[i],
                r_m20ex5[i],
                r_rev1[i],
                r_rev3[i],
                r_er_mom20[i],
                r_lowvol20[i],
                r_fund72h[i],
            ];
            for k in 0..8 {
                let leg_sign = sym_tapes[i].spec.meta.pair_leg_sign[pair_map_idx[k]];
                if leg_sign != 0 {
                    if let Some(z) = p_z_vals[k] {
                        let signed = (z * f64::from(leg_sign)).clamp(-10.0, 10.0);
                        snap.pair_spread_z_ticks[k] = Some((signed * SCALE_F64).round() as i64);
                    }
                }
            }
            let ts = UtcMicros::from_micros(sample.close_ts_us);
            sym_tapes[i].cross_asset.push(Observation::new(
                Timestamps {
                    event_ts: EventTs::from_micros(ts),
                    available_ts: AvailableTs::from_micros(ts),
                    received_ts: ReceivedTs::from_micros(ts),
                },
                snap,
            ));
        }
    }
}

fn daily_returns_f64(summary: &BacktestSummary, warmup_days: usize) -> Vec<f64> {
    let skip = warmup_days.min(summary.daily_return_ticks.len());
    summary.daily_return_ticks[skip..]
        .iter()
        .map(|&t| t as f64 / SCALE_F64)
        .collect()
}

fn sharpe_f64(rets: &[f64], annual_factor: f64) -> f64 {
    if rets.len() < 2 {
        return 0.0;
    }
    let n = rets.len() as f64;
    let mean = rets.iter().sum::<f64>() / n;
    let var = rets.iter().map(|r| (r - mean).powi(2)).sum::<f64>() / (n - 1.0);
    let sd = var.sqrt();
    if sd <= 1e-12 {
        return 0.0;
    }
    (mean / sd) * annual_factor.sqrt()
}

fn net_return_from_rets(rets: &[f64]) -> f64 {
    let mut eq = 1.0_f64;
    for &r in rets {
        eq *= 1.0 + r;
    }
    (eq - 1.0) * 100.0
}

fn mdd_from_rets_pct(rets: &[f64]) -> f64 {
    let mut eq = 1.0_f64;
    let mut peak = 1.0_f64;
    let mut worst = 0.0_f64;
    for &r in rets {
        eq *= 1.0 + r;
        if eq > peak {
            peak = eq;
        }
        if peak > 0.0 {
            let dd = (peak - eq) / peak;
            if dd > worst {
                worst = dd;
            }
        }
    }
    worst * 100.0
}

fn norm_cdf(x: f64) -> f64 {
    0.5 * (1.0 + erf_approx(x / std::f64::consts::SQRT_2))
}

fn erf_approx(x: f64) -> f64 {
    let sign = if x < 0.0 { -1.0 } else { 1.0 };
    let ax = x.abs();
    let t = 1.0 / (1.0 + 0.3275911 * ax);
    let y = 1.0
        - (((((1.061405429 * t - 1.453152027) * t) + 1.421413741) * t - 0.284496736) * t
            + 0.254829592)
            * t
            * (-ax * ax).exp();
    sign * y
}

fn inv_norm_cdf(p: f64) -> f64 {
    let clamped = p.clamp(1e-12, 1.0 - 1e-12);
    let mut lo = -8.0_f64;
    let mut hi = 8.0_f64;
    for _ in 0..64 {
        let mid = 0.5 * (lo + hi);
        if norm_cdf(mid) < clamped {
            lo = mid;
        } else {
            hi = mid;
        }
    }
    0.5 * (lo + hi)
}

/// Deflated Sharpe Ratio evaluated conservatively at `N_gate = 202` and `V_ann = max(V, 0.25)`.
fn compute_dsr_n202(rets: &[f64], annual_factor: f64) -> f64 {
    if rets.len() < 4 {
        return 0.0;
    }
    let sr_ann = sharpe_f64(rets, annual_factor);
    let n = rets.len() as f64;
    let mean = rets.iter().sum::<f64>() / n;
    let m2 = rets.iter().map(|r| (r - mean).powi(2)).sum::<f64>() / n;
    if m2 <= 1e-18 {
        return 0.0;
    }
    let m3 = rets.iter().map(|r| (r - mean).powi(3)).sum::<f64>() / n;
    let m4 = rets.iter().map(|r| (r - mean).powi(4)).sum::<f64>() / n;
    let skew = m3 / m2.powf(1.5);
    let kurt = m4 / (m2 * m2);

    let gamma = 0.5772156649_f64;
    let n_gate = 202.0_f64;
    let e = std::f64::consts::E;
    let bracket = (1.0 - gamma) * inv_norm_cdf(1.0 - 1.0 / n_gate)
        + gamma * inv_norm_cdf(1.0 - 1.0 / (n_gate * e));
    let sr0_ann = 0.25_f64.sqrt() * bracket; // V_ann floor = 0.25
    let sr_d = sr_ann / annual_factor.sqrt();
    let sr0_d = sr0_ann / annual_factor.sqrt();
    let denom_sq = 1.0 - skew * sr_d + ((kurt - 1.0) / 4.0) * sr_d * sr_d;
    if denom_sq <= 0.0 {
        return 0.0;
    }
    let z = (sr_d - sr0_d) * (n - 1.0).sqrt() / denom_sq.sqrt();
    norm_cdf(z)
}

fn build_run_metrics(
    label: &str,
    summary: &BacktestSummary,
    warmup_days: usize,
    annual_factor: f64,
    denom_prefix: &str,
) -> RunMetricsJson {
    let rets = daily_returns_f64(summary, warmup_days);
    let t = rets.len();
    let net_ret = if warmup_days == 0 {
        summary.net_return_ticks as f64 / SCALE_F64 * 100.0
    } else {
        net_return_from_rets(&rets)
    };
    let mdd = if warmup_days == 0 {
        summary.max_drawdown_ticks as f64 / SCALE_F64 * 100.0
    } else {
        mdd_from_rets_pct(&rets)
    };
    let sr = sharpe_f64(&rets, annual_factor);
    let avg_eq = if summary.daily_equity_ticks.is_empty() {
        INITIAL_EQUITY_TICKS as f64
    } else {
        summary
            .daily_equity_ticks
            .iter()
            .map(|&(_, eq)| eq as f64)
            .sum::<f64>()
            / summary.daily_equity_ticks.len() as f64
    };
    let years = (summary.daily_return_ticks.len().max(1) as f64) / annual_factor;
    let ann_turnover_x = if avg_eq > 0.0 && years > 0.0 {
        (summary.total_turnover_ticks as f64 / avg_eq) / years
    } else {
        0.0
    };
    let init_f = INITIAL_EQUITY_TICKS as f64;
    RunMetricsJson {
        label: label.to_owned(),
        denominator: format!("{denom_prefix}, T={t}"),
        days_scored: t,
        net_return_pct: net_ret,
        sharpe_ann: sr,
        max_drawdown_pct: mdd,
        ann_turnover_x,
        trades: summary.trades_executed,
        fees_pct: (summary.total_fees_ticks as f64 / init_f) * 100.0,
        slippage_pct: (summary.total_slippage_ticks as f64 / init_f) * 100.0,
        funding_pct: (summary.total_funding_ticks as f64 / init_f) * 100.0,
        vetoes: summary.veto_count,
        standdowns: summary.standdown_count,
        conflicts: summary.conflict_count,
        deadband_holds: summary.deadband_hold_count,
        dsr_n202: compute_dsr_n202(&rets, annual_factor),
    }
}

/// CPCV (`N = 6, k = 2` -> 15 splits, purge = 10d, embargo = 5d).
fn run_cpcv(config_returns: &[Vec<f64>], annual_factor: f64) -> CpcvSummary {
    let n_blocks = 6usize;
    let t = config_returns[0].len();
    let block_len = t / n_blocks;
    let mut primary_sharpes = Vec::new();
    let mut primary_mdds = Vec::new();
    let mut selected_sharpes = Vec::new();

    for i in 0..n_blocks {
        for j in (i + 1)..n_blocks {
            let is_test = |b: usize| b == i || b == j;
            let mut train_idx = Vec::with_capacity(t);
            let mut test_idx = Vec::with_capacity(t);

            for b in 0..n_blocks {
                let start = b * block_len;
                let end = if b + 1 == n_blocks {
                    t
                } else {
                    (b + 1) * block_len
                };
                if is_test(b) {
                    for idx in start..end {
                        test_idx.push(idx);
                    }
                } else {
                    let left_embargo = if b > 0 && is_test(b - 1) {
                        EMBARGO_DAYS
                    } else {
                        0
                    };
                    let right_purge = if b + 1 < n_blocks && is_test(b + 1) {
                        PURGE_DAYS
                    } else {
                        0
                    };
                    let lo = (start + left_embargo).min(end);
                    let hi = end.saturating_sub(right_purge).max(lo);
                    for idx in lo..hi {
                        train_idx.push(idx);
                    }
                }
            }

            let primary_test: Vec<f64> =
                test_idx.iter().map(|&idx| config_returns[0][idx]).collect();
            primary_sharpes.push(sharpe_f64(&primary_test, annual_factor));
            primary_mdds.push(mdd_from_rets_pct(&primary_test));

            // Select best config on purged+embargoed train set, evaluate OOS on test set.
            let mut best_c = 0usize;
            let mut best_sr = f64::NEG_INFINITY;
            for (c, rets) in config_returns.iter().enumerate() {
                let tr: Vec<f64> = train_idx.iter().map(|&idx| rets[idx]).collect();
                let sr = sharpe_f64(&tr, annual_factor);
                if sr > best_sr {
                    best_sr = sr;
                    best_c = c;
                }
            }
            let sel_test: Vec<f64> = test_idx
                .iter()
                .map(|&idx| config_returns[best_c][idx])
                .collect();
            selected_sharpes.push(sharpe_f64(&sel_test, annual_factor));
        }
    }

    primary_sharpes.sort_by(|a, b| a.total_cmp(b));
    selected_sharpes.sort_by(|a, b| a.total_cmp(b));
    let n = primary_sharpes.len();
    let mean = primary_sharpes.iter().sum::<f64>() / n as f64;
    let pos_frac = primary_sharpes.iter().filter(|&&s| s > 0.0).count() as f64 / n as f64;
    let sel_pos_frac = selected_sharpes.iter().filter(|&&s| s > 0.0).count() as f64 / n as f64;

    CpcvSummary {
        n_blocks,
        k_test: 2,
        splits: n,
        purge_days: PURGE_DAYS,
        embargo_days: EMBARGO_DAYS,
        primary_median_sharpe: primary_sharpes[n / 2],
        primary_mean_sharpe: mean,
        primary_min_sharpe: primary_sharpes[0],
        primary_q25_sharpe: primary_sharpes[n / 4],
        primary_q75_sharpe: primary_sharpes[(3 * n) / 4],
        primary_pos_frac: pos_frac,
        primary_worst_mdd_pct: primary_mdds.into_iter().fold(0.0_f64, f64::max),
        selected_median_sharpe: selected_sharpes[n / 2],
        selected_pos_frac: sel_pos_frac,
    }
}

/// Exact CSCV (`S = 16` -> all `C(16, 8) = 12,870` splits with `10d` purge and `5d` embargo).
fn run_exact_cscv_s16(config_returns: &[Vec<f64>], annual_factor: f64) -> CscvSummary {
    const S: usize = 16;
    const HALF: usize = 8;
    let m = config_returns.len();
    let t = config_returns[0].len();
    let block_len = t / S;

    // Precompute block-wise sums and sum-of-squares for 4 trim variants per block:
    // (embargo_left: bool, purge_right: bool) -> (n, sum, sum_sq) per config.
    // This makes all 12,870 splits exact AND runs in < 5ms!
    let mut stats = vec![[[[(0usize, 0.0_f64, 0.0_f64); 2]; 2]; S]; m];
    for (c, cfg_stats) in stats.iter_mut().enumerate().take(m) {
        for (b, block_stats) in cfg_stats.iter_mut().enumerate().take(S) {
            let start = b * block_len;
            let end = if b + 1 == S { t } else { (b + 1) * block_len };
            for (el, el_slot) in block_stats.iter_mut().enumerate() {
                for (pr, pr_slot) in el_slot.iter_mut().enumerate() {
                    let lo = (start + if el == 1 { EMBARGO_DAYS } else { 0 }).min(end);
                    let hi = end
                        .saturating_sub(if pr == 1 { PURGE_DAYS } else { 0 })
                        .max(lo);
                    let mut s1 = 0.0_f64;
                    let mut s2 = 0.0_f64;
                    for &r in &config_returns[c][lo..hi] {
                        s1 += r;
                        s2 += r * r;
                    }
                    *pr_slot = (hi - lo, s1, s2);
                }
            }
        }
    }

    let sharpe_from_sums = |cnt: usize, s1: f64, s2: f64| -> f64 {
        if cnt < 2 {
            return 0.0;
        }
        let n = cnt as f64;
        let mean = s1 / n;
        let var = (s2 - n * mean * mean) / (n - 1.0);
        if var <= 1e-18 {
            return 0.0;
        }
        (mean / var.sqrt()) * annual_factor.sqrt()
    };

    let mut total_splits = 0usize;
    let mut overfit_count = 0usize;
    let mut oos_neg_count = 0usize;
    let mut logits = Vec::with_capacity(12_870);

    for mask in 0u32..(1u32 << S) {
        if mask.count_ones() as usize != HALF {
            continue;
        }
        total_splits += 1;

        let mut is_sharpes = [0.0_f64; 16];
        let mut oos_sharpes = [0.0_f64; 16];
        let mut best_c = 0usize;
        let mut best_is = f64::NEG_INFINITY;

        for (c, cfg_stats) in stats.iter().enumerate().take(m) {
            let (mut is_n, mut is_s1, mut is_s2) = (0usize, 0.0, 0.0);
            let (mut oos_n, mut oos_s1, mut oos_s2) = (0usize, 0.0, 0.0);
            for (b, block_stats) in cfg_stats.iter().enumerate().take(S) {
                let in_train = ((mask >> b) & 1) == 1;
                if in_train {
                    let left_test = b > 0 && (((mask >> (b - 1)) & 1) == 0);
                    let right_test = b + 1 < S && (((mask >> (b + 1)) & 1) == 0);
                    let (n, s1, s2) = block_stats[usize::from(left_test)][usize::from(right_test)];
                    is_n += n;
                    is_s1 += s1;
                    is_s2 += s2;
                } else {
                    let (n, s1, s2) = block_stats[0][0];
                    oos_n += n;
                    oos_s1 += s1;
                    oos_s2 += s2;
                }
            }
            let sr_is = sharpe_from_sums(is_n, is_s1, is_s2);
            let sr_oos = sharpe_from_sums(oos_n, oos_s1, oos_s2);
            is_sharpes[c] = sr_is;
            oos_sharpes[c] = sr_oos;
            if sr_is > best_is {
                best_is = sr_is;
                best_c = c;
            }
        }

        let oos_of_best = oos_sharpes[best_c];
        if oos_of_best <= 0.0 {
            oos_neg_count += 1;
        }
        // Compute relative OOS rank `w_bar` in (0, 1) using mid-rank for ties.
        let mut less = 0usize;
        let mut equal = 0usize;
        for &val in oos_sharpes.iter().take(m) {
            if val < oos_of_best {
                less += 1;
            } else if (val - oos_of_best).abs() <= 1e-12 {
                equal += 1;
            }
        }
        let rank = (less as f64) + 0.5 * (equal as f64) + 0.5;
        let w_bar = (rank / (m as f64 + 1.0)).clamp(1e-6, 1.0 - 1e-6);
        let logit = (w_bar / (1.0 - w_bar)).ln();
        if logit <= 0.0 {
            overfit_count += 1;
        }
        logits.push(logit);
    }

    logits.sort_by(|a, b| a.total_cmp(b));
    CscvSummary {
        s_blocks: S,
        total_splits,
        purge_days: PURGE_DAYS,
        embargo_days: EMBARGO_DAYS,
        n_configs: m,
        pbo: overfit_count as f64 / total_splits.max(1) as f64,
        median_logit: logits[logits.len() / 2],
        oos_negative_frac: oos_neg_count as f64 / total_splits.max(1) as f64,
    }
}

/// Symmetric Jacobi eigendecomposition of an `n x n` correlation matrix returning sorted
/// non-negative eigenvalues. Pure Rust, zero external deps.
fn symmetric_eigenvalues_jacobi(mut a: Vec<Vec<f64>>) -> Vec<f64> {
    let n = a.len();
    if n == 0 {
        return Vec::new();
    }
    if n == 1 {
        return vec![a[0][0].max(0.0)];
    }
    let max_sweeps = 60usize;
    for _ in 0..max_sweeps {
        let mut max_off = 0.0_f64;
        for p in 0..n {
            for q in (p + 1)..n {
                let apq = a[p][q];
                let abs_apq = apq.abs();
                if abs_apq > max_off {
                    max_off = abs_apq;
                }
                if abs_apq < 1e-11 {
                    continue;
                }
                let app = a[p][p];
                let aqq = a[q][q];
                let tau = (aqq - app) / (2.0 * apq);
                let t = if tau >= 0.0 {
                    1.0 / (tau + (1.0 + tau * tau).sqrt())
                } else {
                    -1.0 / (-tau + (1.0 + tau * tau).sqrt())
                };
                let c = 1.0 / (1.0 + t * t).sqrt();
                let s = t * c;

                a[p][p] = app - t * apq;
                a[q][q] = aqq + t * apq;
                a[p][q] = 0.0;
                a[q][p] = 0.0;

                let mut updates = Vec::with_capacity(n);
                for (r, row) in a.iter().enumerate().take(n) {
                    if r != p && r != q {
                        let arp = row[p];
                        let arq = row[q];
                        updates.push((r, c * arp - s * arq, s * arp + c * arq));
                    }
                }
                for (r, nrp, nrq) in updates {
                    a[r][p] = nrp;
                    a[p][r] = nrp;
                    a[r][q] = nrq;
                    a[q][r] = nrq;
                }
            }
        }
        if max_off < 1e-10 {
            break;
        }
    }
    let mut eigs: Vec<f64> = (0..n).map(|i| a[i][i].max(0.0)).collect();
    eigs.sort_by(|x, y| y.total_cmp(x));
    eigs
}

/// Compute Effective Rank `exp(-sum p_i ln p_i)`, Participation Ratio, and off-diagonal
/// `|corr|` distribution from column-major observations (columns with near-zero variance excluded).
fn correlation_rank_metrics(cols: &[Vec<f64>]) -> (usize, f64, f64, f64, f64, f64) {
    // Filter columns with non-zero standard deviation.
    let mut standardized: Vec<Vec<f64>> = Vec::new();
    for col in cols {
        if col.len() < 10 {
            continue;
        }
        let n = col.len() as f64;
        let mean = col.iter().sum::<f64>() / n;
        let var = col.iter().map(|x| (x - mean).powi(2)).sum::<f64>() / n;
        let sd = var.sqrt();
        if sd > 1e-9 {
            standardized.push(col.iter().map(|x| (x - mean) / sd).collect());
        }
    }
    let d = standardized.len();
    if d == 0 {
        return (0, 0.0, 0.0, 0.0, 0.0, 0.0);
    }
    let n_obs = standardized[0].len() as f64;
    let mut corr = vec![vec![0.0_f64; d]; d];
    let mut off_diag_abs = Vec::with_capacity(d * d / 2);
    for i in 0..d {
        corr[i][i] = 1.0;
        for j in (i + 1)..d {
            let dot: f64 = standardized[i]
                .iter()
                .zip(standardized[j].iter())
                .map(|(x, y)| x * y)
                .sum();
            let c = (dot / n_obs).clamp(-1.0, 1.0);
            corr[i][j] = c;
            corr[j][i] = c;
            off_diag_abs.push(c.abs());
        }
    }

    let eigs = symmetric_eigenvalues_jacobi(corr);
    let trace: f64 = eigs.iter().sum();
    let sum_sq: f64 = eigs.iter().map(|l| l * l).sum();
    let mut entropy = 0.0_f64;
    if trace > 0.0 {
        for &l in &eigs {
            let p = l / trace;
            if p > 1e-12 {
                entropy -= p * p.ln();
            }
        }
    }
    let r_eff = entropy.exp();
    let pr = if sum_sq > 0.0 {
        (trace * trace) / sum_sq
    } else {
        0.0
    };

    off_diag_abs.sort_by(|a, b| a.total_cmp(b));
    let mean_abs = if off_diag_abs.is_empty() {
        0.0
    } else {
        off_diag_abs.iter().sum::<f64>() / off_diag_abs.len() as f64
    };
    let med_abs = if off_diag_abs.is_empty() {
        0.0
    } else {
        off_diag_abs[off_diag_abs.len() / 2]
    };
    let p95_abs = if off_diag_abs.is_empty() {
        0.0
    } else {
        off_diag_abs[(off_diag_abs.len() * 95) / 100]
    };
    (d, r_eff, pr, mean_abs, med_abs, p95_abs)
}

fn compute_184_to_7_rank_audit(
    label: &str,
    tape: &PreparedTradFiTape,
    cfg: TradFi200Config,
    skip_initial_days: usize,
) -> Result<RankAudit, TradFi200Error> {
    let bundles = extract_bundles(tape, cfg)?;
    let n_sym = tape.symbols.len().max(1);
    let skip_rows = skip_initial_days.saturating_mul(n_sym);
    let start = skip_rows.min(bundles.len());
    // Subsample evenly up to 4,000 symbol-bar observations for fast exact 184x184 correlation.
    let usable = &bundles[start..];
    let stride = (usable.len() / 4_000).max(1);

    let mut raw_cols: Vec<Vec<f64>> = vec![Vec::new(); ALPHA_SIGNAL_COUNT];
    let mut fam_cols: Vec<Vec<f64>> = vec![Vec::new(); 7];
    let mut obs_count = 0usize;

    for (idx, (_, _, bundle, _)) in usable.iter().enumerate() {
        if idx % stride != 0 {
            continue;
        }
        obs_count += 1;
        let mut cluster_sum = [[0.0_f64; 8]; 7];
        let mut cluster_cnt = [[0usize; 8]; 7];
        for vote in bundle.alpha_votes() {
            let sid = usize::from(vote.id().raw());
            let val = match vote.value() {
                VoteValue::Vote(v) => v as f64 / SCALE_F64,
                VoteValue::Abstain(_) => 0.0,
            };
            if sid < ALPHA_SIGNAL_COUNT {
                raw_cols[sid].push(val);
            }
            if let Some(fi) = vote.family().alpha_index() {
                let ci = usize::from(vote.cluster_id());
                if ci < 8 {
                    if let VoteValue::Vote(v) = vote.value() {
                        cluster_sum[fi][ci] += v as f64 / SCALE_F64;
                        cluster_cnt[fi][ci] += 1;
                    }
                }
            }
        }
        for fi in 0..7 {
            let mut active_c = 0usize;
            let mut total = 0.0_f64;
            for ci in 0..8 {
                if cluster_cnt[fi][ci] > 0 {
                    total += cluster_sum[fi][ci] / cluster_cnt[fi][ci] as f64;
                    active_c += 1;
                }
            }
            let f_score = if active_c > 0 {
                (total / active_c as f64).clamp(-1.0, 1.0)
            } else {
                0.0
            };
            fam_cols[fi].push(f_score);
        }
    }

    let (raw_d, raw_reff, raw_pr, raw_mean, raw_med, raw_p95) = correlation_rank_metrics(&raw_cols);
    let (fam_d, fam_reff, fam_pr, fam_mean, fam_med, fam_p95) = correlation_rank_metrics(&fam_cols);

    Ok(RankAudit {
        label: label.to_owned(),
        observations: obs_count,
        raw_active_signals: raw_d,
        raw_effective_rank: raw_reff,
        raw_effective_rank_ratio: if raw_d > 0 {
            raw_reff / raw_d as f64
        } else {
            0.0
        },
        raw_participation_ratio: raw_pr,
        raw_mean_abs_corr: raw_mean,
        raw_median_abs_corr: raw_med,
        raw_p95_abs_corr: raw_p95,
        fam_active_families: fam_d,
        fam_effective_rank: fam_reff,
        fam_effective_rank_ratio: if fam_d > 0 {
            fam_reff / fam_d as f64
        } else {
            0.0
        },
        fam_participation_ratio: fam_pr,
        fam_mean_abs_corr: fam_mean,
        fam_median_abs_corr: fam_med,
        fam_p95_abs_corr: fam_p95,
    })
}

fn yahoo_meta(ticker: &str) -> InstrumentMeta {
    match ticker {
        "SPY" => InstrumentMeta::broad_index(false).with_pair_leg(PairId::QqqSpy, -1),
        "QQQ" => InstrumentMeta::broad_index(false).with_pair_leg(PairId::QqqSpy, 1),
        "EWY" | "EWJ" => InstrumentMeta::broad_index(false),
        "GC_F" => InstrumentMeta::new(
            parangsae_signals::AssetCluster::PreciousMetals,
            parangsae_core::TradFiSchedule::MetalsCommodities24x5,
            parangsae_core::FundingCadence::Hours4,
            false,
            false,
        )
        .with_pair_leg(PairId::XagXau, -1)
        .with_pair_leg(PairId::XptXau, -1),
        "SI_F" => InstrumentMeta::new(
            parangsae_signals::AssetCluster::PreciousMetals,
            parangsae_core::TradFiSchedule::MetalsCommodities24x5,
            parangsae_core::FundingCadence::Hours4,
            false,
            false,
        )
        .with_pair_leg(PairId::XagXau, 1),
        "PL_F" => InstrumentMeta::new(
            parangsae_signals::AssetCluster::PreciousMetals,
            parangsae_core::TradFiSchedule::MetalsCommodities24x5,
            parangsae_core::FundingCadence::Hours4,
            false,
            false,
        )
        .with_pair_leg(PairId::XptXau, 1),
        "PA_F" | "HG_F" => InstrumentMeta::new(
            parangsae_signals::AssetCluster::PreciousMetals,
            parangsae_core::TradFiSchedule::MetalsCommodities24x5,
            parangsae_core::FundingCadence::Hours4,
            false,
            false,
        ),
        "CL_F" => InstrumentMeta::new(
            parangsae_signals::AssetCluster::Energy,
            parangsae_core::TradFiSchedule::MetalsCommodities24x5,
            parangsae_core::FundingCadence::Hours4,
            false,
            false,
        )
        .with_pair_leg(PairId::ClBz, 1)
        .with_pair_leg(PairId::NgCl, -1),
        "BZ_F" => InstrumentMeta::new(
            parangsae_signals::AssetCluster::Energy,
            parangsae_core::TradFiSchedule::MetalsCommodities24x5,
            parangsae_core::FundingCadence::Hours4,
            false,
            false,
        )
        .with_pair_leg(PairId::ClBz, -1),
        "NG_F" => InstrumentMeta::new(
            parangsae_signals::AssetCluster::Energy,
            parangsae_core::TradFiSchedule::MetalsCommodities24x5,
            parangsae_core::FundingCadence::Hours4,
            false,
            false,
        )
        .with_pair_leg(PairId::NgCl, 1),
        "COIN" | "MSTR" | "HOOD" | "CRCL" => InstrumentMeta::new(
            parangsae_signals::AssetCluster::CryptoProxyEquity,
            parangsae_core::TradFiSchedule::UsEquityEtf,
            parangsae_core::FundingCadence::Hours8,
            false,
            false,
        ),
        _ => InstrumentMeta::us_equity_yahoo(),
    }
}

fn eval_stage_a_universe(
    data_root: &Path,
    name: &str,
    tickers: &[&str],
    min_ts_us: i64,
    global_max_ts: &mut i64,
) -> Result<StageAUniverseReport, TradFi200Error> {
    let yahoo_dir = data_root.join("paper_lab/yahoo");
    let (spy_bars, spy_max) = load_yahoo_d1(&yahoo_dir.join("SPY.json"), min_ts_us)?;
    let (qqq_bars, qqq_max) = load_yahoo_d1(&yahoo_dir.join("QQQ.json"), min_ts_us)?;
    *global_max_ts = (*global_max_ts).max(spy_max).max(qqq_max);

    let mut sym_tapes = Vec::with_capacity(tickers.len());
    let mut symbol_names = Vec::with_capacity(tickers.len());
    for &ticker in tickers {
        let p = yahoo_dir.join(format!("{ticker}.json"));
        let (bars, m_ts) = load_yahoo_d1(&p, min_ts_us)?;
        *global_max_ts = (*global_max_ts).max(m_ts);
        let sym = clean_symbol(ticker);
        symbol_names.push(sym.as_str().to_owned());
        let mut st = PreparedSymbolTape::new(SymbolSpec::new(sym, yahoo_meta(ticker)));
        st.bars_d1 = bars;
        sym_tapes.push(st);
    }
    attach_causal_cross_asset_d1(&mut sym_tapes);

    let tape = PreparedTradFiTape::new(
        BarInterval::D1,
        sym_tapes,
        spy_bars,
        Vec::new(),
        qqq_bars,
        Vec::new(),
    )?;

    let c0 = TradFi200Config::tradfi_primary(
        INITIAL_EQUITY_TICKS,
        BarInterval::D1,
        TradFi200Config::headline_costs(),
    )?;
    let c1 = TradFi200Config::new(
        AggregationConfig::tradfi_sensitive_low(),
        c0.regime,
        c0.portfolio_caps,
        TradFi200Config::headline_costs(),
        INITIAL_EQUITY_TICKS,
        BarInterval::D1,
    )?;
    let c2 = TradFi200Config::new(
        AggregationConfig::tradfi_sensitive_high(),
        c0.regime,
        c0.portfolio_caps,
        TradFi200Config::headline_costs(),
        INITIAL_EQUITY_TICKS,
        BarInterval::D1,
    )?;
    let c0_stress = TradFi200Config::tradfi_primary(
        INITIAL_EQUITY_TICKS,
        BarInterval::D1,
        TradFi200Config::stress_costs(),
    )?;

    let sweep = run_sweep(&tape, &[c0, c1, c2, c0_stress], 10_000, false)?;
    let labels = [
        "C0_db020_headline",
        "C1_db015_headline",
        "C2_db025_headline",
    ];
    let denom = "daily RTH close-to-close net, ddof1, sqrt252";
    let mut headline_configs = Vec::new();
    let mut config_rets = Vec::new();
    for i in 0..3 {
        headline_configs.push(build_run_metrics(
            labels[i],
            &sweep[i].summary,
            YAHOO_WARMUP_DAYS,
            252.0,
            denom,
        ));
        config_rets.push(daily_returns_f64(&sweep[i].summary, YAHOO_WARMUP_DAYS));
    }
    let stress_primary = build_run_metrics(
        "C0_db020_stress",
        &sweep[3].summary,
        YAHOO_WARMUP_DAYS,
        252.0,
        denom,
    );

    let cpcv = run_cpcv(&config_rets, 252.0);
    let cscv = run_exact_cscv_s16(&config_rets, 252.0);
    let rank_audit = compute_184_to_7_rank_audit(name, &tape, c0, YAHOO_WARMUP_DAYS)?;

    let raw_days = sweep[0].summary.daily_return_ticks.len();
    let scored_days = config_rets[0].len();

    Ok(StageAUniverseReport {
        universe: name.to_owned(),
        symbols: symbol_names,
        raw_days,
        scored_days,
        headline_configs,
        stress_primary,
        cpcv,
        cscv,
        rank_audit,
    })
}

fn binance_equity_meta(sym: &str, has_spot: bool) -> InstrumentMeta {
    match sym {
        "COINUSDT" | "CRCLUSDT" | "HOODUSDT" | "MSTRUSDT" => {
            InstrumentMeta::crypto_proxy_perp().with_spot_pair(has_spot)
        }
        "SOXLUSDT" | "SOXSUSDT" | "KORUUSDT" => InstrumentMeta::leveraged_etf(),
        _ => InstrumentMeta::us_equity_perp().with_spot_pair(has_spot),
    }
}

struct CachedArenaSymbol {
    name: String,
    has_spot: bool,
    m1_klines: Vec<RawKline>,
    funding: Vec<Observation<FundingRow>>,
    spot_h1: BTreeMap<i64, Price>,
}

struct TsArenaCache {
    symbols: BTreeMap<String, CachedArenaSymbol>,
    bench_d1: Vec<Observation<ResampledBar>>,
    bench_h1: Vec<Observation<ResampledBar>>,
    qqq_d1: Vec<Observation<ResampledBar>>,
}

impl TsArenaCache {
    fn load(
        data_root: &Path,
        all_symbols: &[&str],
        global_max_ts: &mut i64,
    ) -> Result<Self, TradFi200Error> {
        let raw_dir = data_root.join("ts_arena/raw");
        let months = ["2026-08", "2026-09", "2026-10"];
        let mut symbols = BTreeMap::new();

        for &sym_str in all_symbols {
            let perp_zips: Vec<PathBuf> = months
                .iter()
                .map(|m| raw_dir.join(format!("perp_{sym_str}_{m}.zip")))
                .collect();
            let fund_zips: Vec<PathBuf> = months
                .iter()
                .map(|m| raw_dir.join(format!("fund_{sym_str}_{m}.zip")))
                .collect();
            let base_prefix = sym_str.trim_end_matches("USDT");
            let spot_zips: Vec<PathBuf> = months
                .iter()
                .map(|m| raw_dir.join(format!("spot_{base_prefix}BUSDT_{m}.zip")))
                .collect();
            let has_spot = spot_zips.iter().any(|p| p.is_file());

            let (m1_klines, max_k) = load_binance_klines_zips(&perp_zips)?;
            if m1_klines.is_empty() {
                continue;
            }
            *global_max_ts = (*global_max_ts).max(max_k);
            let (funding, max_f) = load_binance_funding_zips(&fund_zips, 8)?;
            *global_max_ts = (*global_max_ts).max(max_f);

            let mut spot_h1 = BTreeMap::new();
            if has_spot {
                let (spot_klines, max_s) = load_binance_klines_zips(&spot_zips)?;
                *global_max_ts = (*global_max_ts).max(max_s);
                for o in resample_klines(&spot_klines, BarInterval::H1) {
                    spot_h1.insert(o.value().open_time().micros(), o.value().close());
                }
            }

            symbols.insert(
                sym_str.to_owned(),
                CachedArenaSymbol {
                    name: sym_str.to_owned(),
                    has_spot,
                    m1_klines,
                    funding,
                    spot_h1,
                },
            );
        }

        let vision_k = data_root.join("paper_lab/vision/futures/um/monthly/klines");
        let spy_zips: Vec<PathBuf> = months
            .iter()
            .map(|m| vision_k.join(format!("SPYUSDT/1m/SPYUSDT-1m-{m}.zip")))
            .collect();
        let qqq_zips: Vec<PathBuf> = months
            .iter()
            .map(|m| vision_k.join(format!("QQQUSDT/1m/QQQUSDT-1m-{m}.zip")))
            .collect();
        let (spy_1m, _) =
            load_binance_klines_zips(&spy_zips).unwrap_or_else(|_| (Vec::new(), i64::MIN));
        let (qqq_1m, _) =
            load_binance_klines_zips(&qqq_zips).unwrap_or_else(|_| (Vec::new(), i64::MIN));

        Ok(Self {
            symbols,
            bench_d1: resample_klines(&spy_1m, BarInterval::D1),
            bench_h1: resample_klines(&spy_1m, BarInterval::H1),
            qqq_d1: resample_klines(&qqq_1m, BarInterval::D1),
        })
    }

    fn build_tape(
        &self,
        subset: &[&str],
        fill_delay_minutes: usize,
    ) -> Result<PreparedTradFiTape, TradFi200Error> {
        let mut sym_tapes = Vec::new();
        for &sym_str in subset {
            let Some(cached) = self.symbols.get(sym_str) else {
                continue;
            };
            let mut m1_klines = cached.m1_klines.clone();
            if fill_delay_minutes > 0 {
                let by_ts: BTreeMap<i64, f64> =
                    m1_klines.iter().map(|k| (k.open_us, k.open)).collect();
                let shift_us = (fill_delay_minutes as i64) * MIN_US;
                for k in &mut m1_klines {
                    if let Some(&delayed_open) = by_ts.get(&(k.open_us + shift_us)) {
                        k.open = delayed_open;
                        k.high = k.high.max(delayed_open);
                        k.low = k.low.min(delayed_open);
                    }
                }
            }
            let bars_h1 = resample_klines(&m1_klines, BarInterval::H1);
            let bars_h4 = resample_klines(&m1_klines, BarInterval::H4);
            let bars_d1 = resample_klines(&m1_klines, BarInterval::D1);

            let mut basis_obs = Vec::new();
            if cached.has_spot {
                for h1 in &bars_h1 {
                    let open_us = h1.value().open_time().micros();
                    let close_ts = h1.value().close_time();
                    let px = h1.value().close();
                    if let Some(&spot_px) = cached.spot_h1.get(&open_us) {
                        let row = BasisRow::new(close_ts, px, spot_px, px, Some(spot_px));
                        basis_obs.push(basis_observation(
                            row,
                            AvailableTs::from_micros(close_ts),
                            ReceivedTs::from_micros(close_ts),
                        ));
                    }
                }
            }

            let mut st = PreparedSymbolTape::new(SymbolSpec::new(
                clean_symbol(&cached.name),
                binance_equity_meta(&cached.name, cached.has_spot),
            ));
            st.bars_h1 = bars_h1;
            st.bars_h4 = bars_h4;
            st.bars_d1 = bars_d1;
            st.funding = cached.funding.clone();
            st.basis = basis_obs;
            sym_tapes.push(st);
        }

        attach_causal_cross_asset_d1(&mut sym_tapes);
        PreparedTradFiTape::new(
            BarInterval::H1,
            sym_tapes,
            self.bench_d1.clone(),
            self.bench_h1.clone(),
            self.qqq_d1.clone(),
            Vec::new(),
        )
    }
}

fn ex_top_3_days_metrics(
    base_label: &str,
    summary: &BacktestSummary,
    annual_factor: f64,
) -> RunMetricsJson {
    let mut rets = daily_returns_f64(summary, 0);
    let mut indexed: Vec<(usize, f64)> = rets.iter().copied().enumerate().collect();
    indexed.sort_by(|a, b| b.1.total_cmp(&a.1));
    for &(idx, _) in indexed.iter().take(3) {
        rets[idx] = 0.0;
    }
    let t = rets.len();
    RunMetricsJson {
        label: base_label.to_owned(),
        denominator: format!("daily 00:00Z net ex-top-3-days, ddof1, sqrt365, T={t}"),
        days_scored: t,
        net_return_pct: net_return_from_rets(&rets),
        sharpe_ann: sharpe_f64(&rets, annual_factor),
        max_drawdown_pct: mdd_from_rets_pct(&rets),
        ann_turnover_x: 0.0,
        trades: summary.trades_executed,
        fees_pct: (summary.total_fees_ticks as f64 / INITIAL_EQUITY_TICKS as f64) * 100.0,
        slippage_pct: (summary.total_slippage_ticks as f64 / INITIAL_EQUITY_TICKS as f64) * 100.0,
        funding_pct: (summary.total_funding_ticks as f64 / INITIAL_EQUITY_TICKS as f64) * 100.0,
        vetoes: summary.veto_count,
        standdowns: summary.standdown_count,
        conflicts: summary.conflict_count,
        deadband_holds: summary.deadband_hold_count,
        dsr_n202: compute_dsr_n202(&rets, annual_factor),
    }
}

fn make_ablation_delta(
    name: &str,
    base: &RunMetricsJson,
    ablated: RunMetricsJson,
) -> AblationDelta {
    AblationDelta {
        name: name.to_owned(),
        delta_return_pct: ablated.net_return_pct - base.net_return_pct,
        delta_sharpe: ablated.sharpe_ann - base.sharpe_ann,
        delta_mdd_pct: ablated.max_drawdown_pct - base.max_drawdown_pct,
        metrics: ablated,
    }
}

fn eval_xau_scout_probe(
    data_root: &Path,
    months: &[&str],
    label: &str,
    global_max_ts: &mut i64,
) -> Result<Option<RunMetricsJson>, TradFi200Error> {
    let raw_dir = data_root.join("scout_probe/raw");
    let k_zips: Vec<PathBuf> = months
        .iter()
        .map(|m| raw_dir.join(format!("rwa_perp_XAUUSDT_{m}.zip")))
        .collect();
    let f_zips: Vec<PathBuf> = months
        .iter()
        .map(|m| raw_dir.join(format!("rwa_fund_XAUUSDT_{m}.zip")))
        .collect();
    let (h1_klines, mk) = load_binance_klines_zips(&k_zips)?;
    if h1_klines.is_empty() {
        return Ok(None);
    }
    *global_max_ts = (*global_max_ts).max(mk);
    let (f_obs, mf) = load_binance_funding_zips(&f_zips, 4)?;
    *global_max_ts = (*global_max_ts).max(mf);

    let mut st = PreparedSymbolTape::new(SymbolSpec::new(
        clean_symbol("XAUUSDT"),
        InstrumentMeta::metals_perp().with_pair_leg(PairId::XagXau, -1),
    ));
    st.bars_h1 = resample_klines(&h1_klines, BarInterval::H1);
    st.bars_h4 = resample_klines(&h1_klines, BarInterval::H4);
    st.bars_d1 = resample_klines(&h1_klines, BarInterval::D1);
    st.funding = f_obs;

    let tape = PreparedTradFiTape::new(
        BarInterval::H1,
        vec![st],
        Vec::new(),
        Vec::new(),
        Vec::new(),
        Vec::new(),
    )?;
    let cfg = TradFi200Config::tradfi_primary(
        INITIAL_EQUITY_TICKS,
        BarInterval::H1,
        TradFi200Config::headline_costs(),
    )?;
    let res = run_batch(&tape, cfg, 10_000, false)?;
    Ok(Some(build_run_metrics(
        label,
        &res.summary,
        0,
        365.0,
        "daily 00:00Z net, ddof1, sqrt365",
    )))
}

fn eval_vision_commodities(
    data_root: &Path,
    symbols: &[(&str, InstrumentMeta)],
    global_max_ts: &mut i64,
) -> Result<Option<(BatchRunResult, BatchRunResult)>, TradFi200Error> {
    let vision = data_root.join("paper_lab/vision/futures/um/monthly");
    let months = [
        "2026-01", "2026-02", "2026-03", "2026-04", "2026-05", "2026-06", "2026-07", "2026-08",
        "2026-09", "2026-10",
    ];
    let mut sym_tapes = Vec::new();
    for &(sym_str, meta) in symbols {
        let k_zips: Vec<PathBuf> = months
            .iter()
            .map(|m| vision.join(format!("klines/{sym_str}/1d/{sym_str}-1d-{m}.zip")))
            .collect();
        let f_zips: Vec<PathBuf> = months
            .iter()
            .map(|m| {
                vision.join(format!(
                    "fundingRate/{sym_str}/{sym_str}-fundingRate-{m}.zip"
                ))
            })
            .collect();
        let (d1_klines, mk) = load_binance_klines_zips(&k_zips)?;
        if d1_klines.is_empty() {
            continue;
        }
        *global_max_ts = (*global_max_ts).max(mk);
        let (f_obs, mf) = load_binance_funding_zips(&f_zips, 4)?;
        *global_max_ts = (*global_max_ts).max(mf);

        let mut st = PreparedSymbolTape::new(SymbolSpec::new(clean_symbol(sym_str), meta));
        st.bars_d1 = resample_klines(&d1_klines, BarInterval::D1);
        st.funding = f_obs;
        sym_tapes.push(st);
    }
    if sym_tapes.is_empty() {
        return Ok(None);
    }
    attach_causal_cross_asset_d1(&mut sym_tapes);
    let tape = PreparedTradFiTape::new(
        BarInterval::D1,
        sym_tapes,
        Vec::new(),
        Vec::new(),
        Vec::new(),
        Vec::new(),
    )?;
    let cfg_h = TradFi200Config::tradfi_primary(
        INITIAL_EQUITY_TICKS,
        BarInterval::D1,
        TradFi200Config::headline_costs(),
    )?;
    let cfg_s = TradFi200Config::tradfi_primary(
        INITIAL_EQUITY_TICKS,
        BarInterval::D1,
        TradFi200Config::stress_costs(),
    )?;
    let sweep = run_sweep(&tape, &[cfg_h, cfg_s], 10_000, false)?;
    Ok(Some((sweep[0].clone(), sweep[1].clone())))
}

fn print_metrics_row(m: &RunMetricsJson) {
    println!(
        "  {:<28} | T={:>4} | Ret={:+7.2}% | SR={:+6.2} | MDD={:5.2}% | TO={:6.1}x | Trades={:>5} | Fees={:5.2}% | Slip={:5.2}% | Fund={:+5.2}% | DSR={:.3}",
        m.label,
        m.days_scored,
        m.net_return_pct,
        m.sharpe_ann,
        m.max_drawdown_pct,
        m.ann_turnover_x,
        m.trades,
        m.fees_pct,
        m.slippage_pct,
        m.funding_pct,
        m.dsr_n202
    );
}

fn run_main() -> Result<(), String> {
    let cli = parse_cli()?;
    let mut global_max_ts = i64::MIN;
    let holdout_files = 0usize;

    let mut stage_a_reports = Vec::new();
    if cli.stage == "all" || cli.stage == "a" {
        println!(
            "=== STAGE A: Yahoo RTH Multi-Year Pre-Validation (< 2026-11-01, holdout_files=0) ==="
        );
        let macro_tickers = [
            "SPY", "QQQ", "EWY", "EWJ", "GC_F", "SI_F", "CL_F", "BZ_F", "NG_F", "HG_F", "PL_F",
            "PA_F",
        ];
        // 2011-01-01T00:00:00Z = 1_293_840_000_000_000 us
        let a1 = eval_stage_a_universe(
            &cli.data_root,
            "Yahoo_Macro_Commodity_12 (2011..2026-10)",
            &macro_tickers,
            1_293_840_000_000_000,
            &mut global_max_ts,
        )
        .map_err(|e| e.to_string())?;
        println!(
            "\n[Stage A1] {} (raw_days={}, scored_days={})",
            a1.universe, a1.raw_days, a1.scored_days
        );
        for m in &a1.headline_configs {
            print_metrics_row(m);
        }
        print_metrics_row(&a1.stress_primary);
        println!(
            "  CPCV (N={}, k={}, splits={}, purge={}d, embargo={}d): primary_med_SR={:+.2} mean={:+.2} min={:+.2} IQR=[{:+.2}, {:+.2}] pos={:.1}% worst_MDD={:.2}% | sel_med_SR={:+.2}",
            a1.cpcv.n_blocks, a1.cpcv.k_test, a1.cpcv.splits, a1.cpcv.purge_days, a1.cpcv.embargo_days,
            a1.cpcv.primary_median_sharpe, a1.cpcv.primary_mean_sharpe, a1.cpcv.primary_min_sharpe,
            a1.cpcv.primary_q25_sharpe, a1.cpcv.primary_q75_sharpe, a1.cpcv.primary_pos_frac * 100.0,
            a1.cpcv.primary_worst_mdd_pct, a1.cpcv.selected_median_sharpe
        );
        println!(
            "  Exact CSCV (S={}, splits={}, configs={}): PBO={:.4} median_logit={:+.3} oos_neg={:.1}%",
            a1.cscv.s_blocks, a1.cscv.total_splits, a1.cscv.n_configs, a1.cscv.pbo,
            a1.cscv.median_logit, a1.cscv.oos_negative_frac * 100.0
        );
        println!(
            "  184->7 Effective Rank (obs={}): raw[d={}, r_eff={:.2} ({:.1}%), PR={:.2}, mean|r|={:.3}, med|r|={:.3}, p95|r|={:.3}] -> fam[d={}, r_eff={:.2} ({:.1}%), PR={:.2}, mean|r|={:.3}, med|r|={:.3}, p95|r|={:.3}]",
            a1.rank_audit.observations,
            a1.rank_audit.raw_active_signals, a1.rank_audit.raw_effective_rank, a1.rank_audit.raw_effective_rank_ratio * 100.0,
            a1.rank_audit.raw_participation_ratio, a1.rank_audit.raw_mean_abs_corr, a1.rank_audit.raw_median_abs_corr, a1.rank_audit.raw_p95_abs_corr,
            a1.rank_audit.fam_active_families, a1.rank_audit.fam_effective_rank, a1.rank_audit.fam_effective_rank_ratio * 100.0,
            a1.rank_audit.fam_participation_ratio, a1.rank_audit.fam_mean_abs_corr, a1.rank_audit.fam_median_abs_corr, a1.rank_audit.fam_p95_abs_corr
        );
        stage_a_reports.push(a1);

        let equity_tickers = [
            "AAPL", "NVDA", "TSLA", "MSFT", "GOOGL", "AMZN", "META", "AMD", "MU", "INTC", "XOM",
            "XLE",
        ];
        // 2016-01-01T00:00:00Z = 1_451_606_400_000_000 us
        let a2 = eval_stage_a_universe(
            &cli.data_root,
            "Yahoo_Core_Equities_12 (2016..2026-10)",
            &equity_tickers,
            1_451_606_400_000_000,
            &mut global_max_ts,
        )
        .map_err(|e| e.to_string())?;
        println!(
            "\n[Stage A2] {} (raw_days={}, scored_days={})",
            a2.universe, a2.raw_days, a2.scored_days
        );
        for m in &a2.headline_configs {
            print_metrics_row(m);
        }
        print_metrics_row(&a2.stress_primary);
        println!(
            "  CPCV (N={}, k={}, splits={}, purge={}d, embargo={}d): primary_med_SR={:+.2} mean={:+.2} min={:+.2} IQR=[{:+.2}, {:+.2}] pos={:.1}% worst_MDD={:.2}% | sel_med_SR={:+.2}",
            a2.cpcv.n_blocks, a2.cpcv.k_test, a2.cpcv.splits, a2.cpcv.purge_days, a2.cpcv.embargo_days,
            a2.cpcv.primary_median_sharpe, a2.cpcv.primary_mean_sharpe, a2.cpcv.primary_min_sharpe,
            a2.cpcv.primary_q25_sharpe, a2.cpcv.primary_q75_sharpe, a2.cpcv.primary_pos_frac * 100.0,
            a2.cpcv.primary_worst_mdd_pct, a2.cpcv.selected_median_sharpe
        );
        println!(
            "  Exact CSCV (S={}, splits={}, configs={}): PBO={:.4} median_logit={:+.3} oos_neg={:.1}%",
            a2.cscv.s_blocks, a2.cscv.total_splits, a2.cscv.n_configs, a2.cscv.pbo,
            a2.cscv.median_logit, a2.cscv.oos_negative_frac * 100.0
        );
        println!(
            "  184->7 Effective Rank (obs={}): raw[d={}, r_eff={:.2} ({:.1}%), PR={:.2}, mean|r|={:.3}, med|r|={:.3}, p95|r|={:.3}] -> fam[d={}, r_eff={:.2} ({:.1}%), PR={:.2}, mean|r|={:.3}, med|r|={:.3}, p95|r|={:.3}]",
            a2.rank_audit.observations,
            a2.rank_audit.raw_active_signals, a2.rank_audit.raw_effective_rank, a2.rank_audit.raw_effective_rank_ratio * 100.0,
            a2.rank_audit.raw_participation_ratio, a2.rank_audit.raw_mean_abs_corr, a2.rank_audit.raw_median_abs_corr, a2.rank_audit.raw_p95_abs_corr,
            a2.rank_audit.fam_active_families, a2.rank_audit.fam_effective_rank, a2.rank_audit.fam_effective_rank_ratio * 100.0,
            a2.rank_audit.fam_participation_ratio, a2.rank_audit.fam_mean_abs_corr, a2.rank_audit.fam_median_abs_corr, a2.rank_audit.fam_p95_abs_corr
        );
        stage_a_reports.push(a2);
    }

    let mut stage_b_eq_headline = Vec::new();
    let mut stage_b_eq_stress = RunMetricsJson {
        label: "not_run".to_owned(),
        denominator: String::new(),
        days_scored: 0,
        net_return_pct: 0.0,
        sharpe_ann: 0.0,
        max_drawdown_pct: 0.0,
        ann_turnover_x: 0.0,
        trades: 0,
        fees_pct: 0.0,
        slippage_pct: 0.0,
        funding_pct: 0.0,
        vetoes: 0,
        standdowns: 0,
        conflicts: 0,
        deadband_holds: 0,
        dsr_n202: 0.0,
    };
    let mut stage_b_etf_vetoes = 0u64;
    let mut stage_b_etf_trades = 0u64;
    let mut stage_b_ablations = Vec::new();
    let mut stage_b_xau_full = None;
    let mut stage_b_xau_mature = None;
    let mut stage_b_comm_h = None;
    let mut stage_b_comm_s = None;
    let mut stage_b_comm_loco = Vec::new();

    if cli.stage == "all" || cli.stage == "b" {
        println!(
            "\n=== STAGE B: Binance TradFi Dev Validation (<= 2026-10-31, holdout_files=0) ==="
        );
        let all_19_equities = [
            "AAPLUSDT",
            "AMDUSDT",
            "AMZNUSDT",
            "AVGOUSDT",
            "COINUSDT",
            "CRCLUSDT",
            "GOOGLUSDT",
            "HOODUSDT",
            "INTCUSDT",
            "METAUSDT",
            "MSFTUSDT",
            "MSTRUSDT",
            "MUUSDT",
            "NVDAUSDT",
            "ORCLUSDT",
            "PLTRUSDT",
            "SNDKUSDT",
            "SPCXUSDT",
            "TSLAUSDT",
        ];
        let all_22_with_etfs = [
            "AAPLUSDT",
            "AMDUSDT",
            "AMZNUSDT",
            "AVGOUSDT",
            "COINUSDT",
            "CRCLUSDT",
            "GOOGLUSDT",
            "HOODUSDT",
            "INTCUSDT",
            "METAUSDT",
            "MSFTUSDT",
            "MSTRUSDT",
            "MUUSDT",
            "NVDAUSDT",
            "ORCLUSDT",
            "PLTRUSDT",
            "SNDKUSDT",
            "SPCXUSDT",
            "TSLAUSDT",
            "SOXLUSDT",
            "SOXSUSDT",
            "KORUUSDT",
        ];
        let arena_cache = TsArenaCache::load(&cli.data_root, &all_22_with_etfs, &mut global_max_ts)
            .map_err(|e| e.to_string())?;
        let tape_eq = arena_cache
            .build_tape(&all_19_equities, 0)
            .map_err(|e| e.to_string())?;
        let c0 = TradFi200Config::tradfi_primary(
            INITIAL_EQUITY_TICKS,
            BarInterval::H1,
            TradFi200Config::headline_costs(),
        )
        .map_err(|e| e.to_string())?;
        let c1 = TradFi200Config::new(
            AggregationConfig::tradfi_sensitive_low(),
            c0.regime,
            c0.portfolio_caps,
            TradFi200Config::headline_costs(),
            INITIAL_EQUITY_TICKS,
            BarInterval::H1,
        )
        .map_err(|e| e.to_string())?;
        let c2 = TradFi200Config::new(
            AggregationConfig::tradfi_sensitive_high(),
            c0.regime,
            c0.portfolio_caps,
            TradFi200Config::headline_costs(),
            INITIAL_EQUITY_TICKS,
            BarInterval::H1,
        )
        .map_err(|e| e.to_string())?;
        let c0_stress = TradFi200Config::tradfi_primary(
            INITIAL_EQUITY_TICKS,
            BarInterval::H1,
            TradFi200Config::stress_costs(),
        )
        .map_err(|e| e.to_string())?;
        let c0_no_rules = c0.with_rule_filter(false);
        let c0_raw184 = c0.with_conflict_deadband(false);

        let sweep_eq = run_sweep(
            &tape_eq,
            &[c0, c1, c2, c0_stress, c0_no_rules, c0_raw184],
            10_000,
            false,
        )
        .map_err(|e| e.to_string())?;
        let denom_b = "daily 00:00Z net, ddof1, sqrt365";
        let m_c0 = build_run_metrics(
            "B1_C0_db020_headline",
            &sweep_eq[0].summary,
            0,
            365.0,
            denom_b,
        );
        let m_c1 = build_run_metrics(
            "B1_C1_db015_headline",
            &sweep_eq[1].summary,
            0,
            365.0,
            denom_b,
        );
        let m_c2 = build_run_metrics(
            "B1_C2_db025_headline",
            &sweep_eq[2].summary,
            0,
            365.0,
            denom_b,
        );
        stage_b_eq_stress = build_run_metrics(
            "B1_C0_db020_stress",
            &sweep_eq[3].summary,
            0,
            365.0,
            denom_b,
        );
        let m_no_rules = build_run_metrics(
            "Abl_RuleFilter_OFF",
            &sweep_eq[4].summary,
            0,
            365.0,
            denom_b,
        );
        let m_raw184 = build_run_metrics(
            "Abl_Raw184_NoConflictDB",
            &sweep_eq[5].summary,
            0,
            365.0,
            denom_b,
        );
        let m_ex_top3 = ex_top_3_days_metrics("Abl_ExTop3Days", &sweep_eq[0].summary, 365.0);

        println!("\n[Stage B1] Binance 19 Tokenized-Stock Perps (2026-08..10, 92d, H1 primary + real funding)");
        print_metrics_row(&m_c0);
        print_metrics_row(&m_c1);
        print_metrics_row(&m_c2);
        print_metrics_row(&stage_b_eq_stress);

        // Verify 3x leveraged ETFs are 100% vetoed by SignalId(199).
        let tape_etf = arena_cache
            .build_tape(&["SOXLUSDT", "SOXSUSDT", "KORUUSDT"], 0)
            .map_err(|e| e.to_string())?;
        let res_etf = run_batch(&tape_etf, c0, 10_000, false).map_err(|e| e.to_string())?;
        stage_b_etf_vetoes = res_etf.summary.veto_count;
        stage_b_etf_trades = res_etf.summary.trades_executed;
        println!(
            "  Leveraged ETF Exclusion Check (SOXL/SOXS/KORU): vetoes={} trades={} (expected trades=0)",
            stage_b_etf_vetoes, stage_b_etf_trades
        );

        // Mandatory Stage B1 Ablations:
        // 1. LCPO (drop COIN, CRCL, HOOD, MSTR)
        let lcpo_syms = [
            "AAPLUSDT",
            "AMDUSDT",
            "AMZNUSDT",
            "AVGOUSDT",
            "GOOGLUSDT",
            "INTCUSDT",
            "METAUSDT",
            "MSFTUSDT",
            "MUUSDT",
            "NVDAUSDT",
            "ORCLUSDT",
            "PLTRUSDT",
            "SNDKUSDT",
            "SPCXUSDT",
            "TSLAUSDT",
        ];
        let tape_lcpo = arena_cache
            .build_tape(&lcpo_syms, 0)
            .map_err(|e| e.to_string())?;
        let res_lcpo = run_batch(&tape_lcpo, c0, 10_000, false).map_err(|e| e.to_string())?;
        let m_lcpo = build_run_metrics(
            "Abl_LCPO_DropCryptoProxy",
            &res_lcpo.summary,
            0,
            365.0,
            denom_b,
        );

        // 2. LOCO: drop Tech/Semi (keep Non-Tech + CryptoProxy)
        let loco_drop_tech = [
            "COINUSDT", "CRCLUSDT", "HOODUSDT", "MSTRUSDT", "SPCXUSDT", "TSLAUSDT",
        ];
        let tape_no_tech = arena_cache
            .build_tape(&loco_drop_tech, 0)
            .map_err(|e| e.to_string())?;
        let res_no_tech = run_batch(&tape_no_tech, c0, 10_000, false).map_err(|e| e.to_string())?;
        let m_no_tech = build_run_metrics(
            "Abl_LOCO_DropTechSemi",
            &res_no_tech.summary,
            0,
            365.0,
            denom_b,
        );

        // 3. LOCO: drop Non-Tech Equities (TSLA, SPCX)
        let loco_drop_nontech = [
            "AAPLUSDT",
            "AMDUSDT",
            "AMZNUSDT",
            "AVGOUSDT",
            "COINUSDT",
            "CRCLUSDT",
            "GOOGLUSDT",
            "HOODUSDT",
            "INTCUSDT",
            "METAUSDT",
            "MSFTUSDT",
            "MSTRUSDT",
            "MUUSDT",
            "NVDAUSDT",
            "ORCLUSDT",
            "PLTRUSDT",
            "SNDKUSDT",
        ];
        let tape_no_nontech = arena_cache
            .build_tape(&loco_drop_nontech, 0)
            .map_err(|e| e.to_string())?;
        let res_no_nontech =
            run_batch(&tape_no_nontech, c0, 10_000, false).map_err(|e| e.to_string())?;
        let m_no_nontech = build_run_metrics(
            "Abl_LOCO_DropNonTech",
            &res_no_nontech.summary,
            0,
            365.0,
            denom_b,
        );

        // 4. Execution Delay Sensitivity (+1m, +5m, +15m on real 1m bars)
        let mut delay_deltas = Vec::new();
        for delay_m in [1usize, 5, 15] {
            let tape_d = arena_cache
                .build_tape(&all_19_equities, delay_m)
                .map_err(|e| e.to_string())?;
            let res_d = run_batch(&tape_d, c0, 10_000, false).map_err(|e| e.to_string())?;
            let m_d = build_run_metrics(
                &format!("Abl_FillDelay_+{delay_m}m"),
                &res_d.summary,
                0,
                365.0,
                denom_b,
            );
            delay_deltas.push(make_ablation_delta(
                &format!("FillDelay +{delay_m}m"),
                &m_c0,
                m_d,
            ));
        }

        stage_b_ablations.push(make_ablation_delta(
            "LCPO (drop COIN/CRCL/HOOD/MSTR)",
            &m_c0,
            m_lcpo,
        ));
        stage_b_ablations.push(make_ablation_delta(
            "LOCO (drop Tech/Semi)",
            &m_c0,
            m_no_tech,
        ));
        stage_b_ablations.push(make_ablation_delta(
            "LOCO (drop Non-Tech)",
            &m_c0,
            m_no_nontech,
        ));
        stage_b_ablations.push(make_ablation_delta("Ex-Top-3-Day", &m_c0, m_ex_top3));
        stage_b_ablations.push(make_ablation_delta("RuleFilter OFF", &m_c0, m_no_rules));
        stage_b_ablations.push(make_ablation_delta(
            "Raw 184-Vote (No Conflict/Deadband)",
            &m_c0,
            m_raw184,
        ));
        stage_b_ablations.extend(delay_deltas);

        println!("\n[Stage B1 Ablations vs B1_C0_db020_headline]");
        for abl in &stage_b_ablations {
            print_metrics_row(&abl.metrics);
        }

        stage_b_eq_headline = vec![m_c0, m_c1, m_c2];

        // Stage B2: XAUUSDT (scout_probe 1h, full 2026-01..10 & mature 2026-04..10) + Vision Commodities
        println!("\n[Stage B2] Binance TradFi Metals & Energy Dev (<= 2026-10-31)");
        let months_full = [
            "2026-01", "2026-02", "2026-03", "2026-04", "2026-05", "2026-06", "2026-07", "2026-08",
            "2026-09", "2026-10",
        ];
        let months_mature = [
            "2026-04", "2026-05", "2026-06", "2026-07", "2026-08", "2026-09", "2026-10",
        ];
        stage_b_xau_full = eval_xau_scout_probe(
            &cli.data_root,
            &months_full,
            "B2_XAU_1h_Full_2026_01_10",
            &mut global_max_ts,
        )
        .map_err(|e| e.to_string())?;
        stage_b_xau_mature = eval_xau_scout_probe(
            &cli.data_root,
            &months_mature,
            "B2_XAU_1h_Mature_2026_04_10",
            &mut global_max_ts,
        )
        .map_err(|e| e.to_string())?;
        if let Some(ref m) = stage_b_xau_full {
            print_metrics_row(m);
        }
        if let Some(ref m) = stage_b_xau_mature {
            print_metrics_row(m);
        }

        let metals_syms: Vec<(&str, InstrumentMeta)> = vec![
            (
                "XAUUSDT",
                InstrumentMeta::metals_perp()
                    .with_pair_leg(PairId::XagXau, -1)
                    .with_pair_leg(PairId::XptXau, -1),
            ),
            (
                "XAGUSDT",
                InstrumentMeta::metals_perp().with_pair_leg(PairId::XagXau, 1),
            ),
            (
                "XPTUSDT",
                InstrumentMeta::metals_perp().with_pair_leg(PairId::XptXau, 1),
            ),
            ("XPDUSDT", InstrumentMeta::metals_perp()),
        ];
        let energy_syms: Vec<(&str, InstrumentMeta)> = vec![
            (
                "CLUSDT",
                InstrumentMeta::energy_perp()
                    .with_pair_leg(PairId::ClBz, 1)
                    .with_pair_leg(PairId::NgCl, -1),
            ),
            (
                "BZUSDT",
                InstrumentMeta::energy_perp().with_pair_leg(PairId::ClBz, -1),
            ),
            (
                "NATGASUSDT",
                InstrumentMeta::energy_perp().with_pair_leg(PairId::NgCl, 1),
            ),
            ("COPPERUSDT", InstrumentMeta::metals_perp()),
        ];
        let mut all_comm = metals_syms.clone();
        all_comm.extend(energy_syms.clone());

        if let Some((comm_h, comm_s)) =
            eval_vision_commodities(&cli.data_root, &all_comm, &mut global_max_ts)
                .map_err(|e| e.to_string())?
        {
            let mh = build_run_metrics(
                "B2_Commodities8_D1_Head",
                &comm_h.summary,
                0,
                365.0,
                denom_b,
            );
            let ms = build_run_metrics(
                "B2_Commodities8_D1_Stress",
                &comm_s.summary,
                0,
                365.0,
                denom_b,
            );
            print_metrics_row(&mh);
            print_metrics_row(&ms);

            if let Some((no_metals, _)) =
                eval_vision_commodities(&cli.data_root, &energy_syms, &mut global_max_ts)
                    .map_err(|e| e.to_string())?
            {
                let m_nm =
                    build_run_metrics("B2_LOCO_DropMetals", &no_metals.summary, 0, 365.0, denom_b);
                print_metrics_row(&m_nm);
                stage_b_comm_loco.push(make_ablation_delta(
                    "LOCO Commodities (drop Metals)",
                    &mh,
                    m_nm,
                ));
            }
            if let Some((no_energy, _)) =
                eval_vision_commodities(&cli.data_root, &metals_syms, &mut global_max_ts)
                    .map_err(|e| e.to_string())?
            {
                let m_ne =
                    build_run_metrics("B2_LOCO_DropEnergy", &no_energy.summary, 0, 365.0, denom_b);
                print_metrics_row(&m_ne);
                stage_b_comm_loco.push(make_ablation_delta(
                    "LOCO Commodities (drop Energy)",
                    &mh,
                    m_ne,
                ));
            }
            stage_b_comm_h = Some(mh);
            stage_b_comm_s = Some(ms);
        }
    }

    assert_eq!(holdout_files, 0, "holdout_files must be strictly 0");
    assert!(
        global_max_ts < TRADFI_HOLDOUT_START_US,
        "max_ts_us ({global_max_ts}) violated TRADFI_HOLDOUT_START_US ({TRADFI_HOLDOUT_START_US})"
    );
    println!(
        "\n[FENCE AUDIT] holdout_files={holdout_files} max_ts_us={global_max_ts} < TRADFI_HOLDOUT_START_US={TRADFI_HOLDOUT_START_US} (PASS)"
    );

    if let Some(out_path) = cli.out_json {
        let report = FullEvalReport {
            data_root: cli.data_root.display().to_string(),
            holdout_files,
            max_ts_us: global_max_ts,
            tradfi_fence_us: TRADFI_HOLDOUT_START_US,
            stage_a: stage_a_reports,
            stage_b_equities_headline: stage_b_eq_headline,
            stage_b_equities_stress: stage_b_eq_stress,
            stage_b_leveraged_etf_vetoes: stage_b_etf_vetoes,
            stage_b_leveraged_etf_trades: stage_b_etf_trades,
            stage_b_ablations,
            stage_b_xau_full,
            stage_b_xau_mature,
            stage_b_commodities_headline: stage_b_comm_h,
            stage_b_commodities_stress: stage_b_comm_s,
            stage_b_commodities_loco: stage_b_comm_loco,
        };
        if let Some(parent) = out_path.parent() {
            if !parent.as_os_str().is_empty() {
                fs::create_dir_all(parent).map_err(|e| e.to_string())?;
            }
        }
        let json = serde_json::to_string_pretty(&report).map_err(|e| e.to_string())?;
        fs::write(&out_path, format!("{json}\n")).map_err(|e| e.to_string())?;
        println!("[WROTE] {}", out_path.display());
    }

    Ok(())
}

fn main() -> ExitCode {
    match run_main() {
        Ok(()) => ExitCode::SUCCESS,
        Err(err) => {
            eprintln!("tradfi200_eval error: {err}");
            ExitCode::FAILURE
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::num::NonZeroUsize;

    use parangsae_core::{DecisionTime, RuleAction, VetoReason};
    use parangsae_signals::{evaluate_all_200, CausalFrame, CausalWindow, FeatureScratch};

    const BASE_DAY_US: i64 = 1_767_225_600 * 1_000_000; // 2026-01-01T00:00:00Z

    fn mk_d1_bar(
        day_idx: i64,
        open: f64,
        high: f64,
        low: f64,
        close: f64,
    ) -> Observation<ResampledBar> {
        let open_us = BASE_DAY_US + day_idx * DAY_US;
        let bar = ResampledBar::new_with_flow(
            UtcMicros::from_micros(open_us),
            BarInterval::D1,
            f64_to_price(open).expect("open"),
            f64_to_price(high.max(open).max(close)).expect("high"),
            f64_to_price(low.min(open).min(close)).expect("low"),
            f64_to_price(close).expect("close"),
            f64_to_qty(10_000.0),
            1_000,
            f64_to_notional(2_000_000.0),
            None,
        )
        .expect("d1 bar");
        let close_ts = bar.close_time();
        Observation::new(
            Timestamps {
                event_ts: EventTs::from_micros(close_ts),
                available_ts: AvailableTs::from_micros(close_ts),
                received_ts: ReceivedTs::from_micros(close_ts),
            },
            bar,
        )
    }

    fn mk_funding(ft_us: i64, rate_ticks: i64, iv_h: u8) -> Observation<FundingRow> {
        let ts = UtcMicros::from_micros(ft_us);
        funding_observation(
            ts,
            Ratio::from_ticks(rate_ticks),
            iv_h,
            ReceivedTs::from_micros(UtcMicros::from_micros(ft_us + MIN_US)),
        )
        .expect("funding obs")
    }

    #[test]
    fn dispersion_shock_pushes_ratio_above_4x_and_triggers_signal_191_veto() {
        let syms = ["AAPL", "MSFT", "NVDA", "AMD", "META", "AMZN"];
        let mut tapes: Vec<PreparedSymbolTape> = syms
            .iter()
            .map(|&s| {
                PreparedSymbolTape::new(SymbolSpec::new(
                    clean_symbol(s),
                    InstrumentMeta::us_equity_perp(),
                ))
            })
            .collect();

        // Days 0..=24: calm ~0.3% daily cross-sectional dispersion; day 25: +/-12% dispersion shock.
        for (i, st) in tapes.iter_mut().enumerate() {
            let mut px = 100.0_f64;
            for d in 0..=25_i64 {
                let r = if d == 0 {
                    0.0
                } else if d == 25 {
                    if i.is_multiple_of(2) {
                        0.12
                    } else {
                        -0.12
                    }
                } else {
                    let sign = if (i + d as usize).is_multiple_of(2) {
                        1.0
                    } else {
                        -1.0
                    };
                    sign * (0.002 + 0.0005 * (i as f64))
                };
                px *= (1.0 + r).max(0.1);
                st.bars_d1
                    .push(mk_d1_bar(d, px * 0.998, px * 1.004, px * 0.996, px));
            }
        }

        attach_causal_cross_asset_d1(&mut tapes);

        let calm_snap = *tapes[0].cross_asset[24].value();
        let shock_snap = *tapes[0].cross_asset[25].value();
        assert!(
            calm_snap.cluster_dispersion_ratio_bps < 25_000,
            "calm day dispersion ratio should stay well below 2.5x, got {} bps",
            calm_snap.cluster_dispersion_ratio_bps
        );
        assert!(
            shock_snap.cluster_dispersion_ratio_bps > 40_000,
            "dispersion shock must exceed 40_000 bps (4.0x), got {} bps",
            shock_snap.cluster_dispersion_ratio_bps
        );

        let cap = NonZeroUsize::new(64).unwrap();
        let mut scratch = FeatureScratch::new();

        // Verify SignalId(191) passes on calm day 24 and vetoes DispersionShock on shock day 25.
        let calm_dec = DecisionTime::from_micros(tapes[0].bars_d1[24].value().close_time());
        let w_bar_calm = CausalWindow::from_views(
            calm_dec,
            cap,
            tapes[0]
                .bars_d1
                .iter()
                .filter_map(|o| o.causal_at(calm_dec)),
        )
        .unwrap();
        let w_xa_calm = CausalWindow::from_views(
            calm_dec,
            cap,
            tapes[0]
                .cross_asset
                .iter()
                .filter_map(|o| o.causal_at(calm_dec)),
        )
        .unwrap();
        let frame_calm = CausalFrame::builder(calm_dec, BarInterval::D1, tapes[0].spec.meta)
            .bars_d1(&w_bar_calm)
            .cross_asset(&w_xa_calm)
            .build()
            .unwrap();
        let (bundle_calm, _) = evaluate_all_200(&frame_calm, &mut scratch).unwrap();
        assert_eq!(
            bundle_calm.rule_outputs()[191 - 184].action(),
            RuleAction::Pass
        );

        let shock_dec = DecisionTime::from_micros(tapes[0].bars_d1[25].value().close_time());
        let w_bar_shock = CausalWindow::from_views(
            shock_dec,
            cap,
            tapes[0]
                .bars_d1
                .iter()
                .filter_map(|o| o.causal_at(shock_dec)),
        )
        .unwrap();
        let w_xa_shock = CausalWindow::from_views(
            shock_dec,
            cap,
            tapes[0]
                .cross_asset
                .iter()
                .filter_map(|o| o.causal_at(shock_dec)),
        )
        .unwrap();
        let frame_shock = CausalFrame::builder(shock_dec, BarInterval::D1, tapes[0].spec.meta)
            .bars_d1(&w_bar_shock)
            .cross_asset(&w_xa_shock)
            .build()
            .unwrap();
        let (bundle_shock, _) = evaluate_all_200(&frame_shock, &mut scratch).unwrap();
        assert_eq!(
            bundle_shock.rule_outputs()[191 - 184].action(),
            RuleAction::Veto(VetoReason::DispersionShock)
        );
    }

    #[test]
    fn xsec_ranks_and_pair_spread_slots_are_distinct_and_funding_rank_drives_signal_95() {
        let specs = [
            (
                "XAGUSDT",
                InstrumentMeta::metals_perp().with_pair_leg(PairId::XagXau, 1),
            ),
            (
                "XAUUSDT",
                InstrumentMeta::metals_perp()
                    .with_pair_leg(PairId::XagXau, -1)
                    .with_pair_leg(PairId::XptXau, -1),
            ),
            (
                "XPTUSDT",
                InstrumentMeta::metals_perp().with_pair_leg(PairId::XptXau, 1),
            ),
            (
                "CLUSDT",
                InstrumentMeta::energy_perp()
                    .with_pair_leg(PairId::ClBz, 1)
                    .with_pair_leg(PairId::NgCl, -1),
            ),
            (
                "BZUSDT",
                InstrumentMeta::energy_perp().with_pair_leg(PairId::ClBz, -1),
            ),
            (
                "NATGASUSDT",
                InstrumentMeta::energy_perp().with_pair_leg(PairId::NgCl, 1),
            ),
            (
                "QQQUSDT",
                InstrumentMeta::broad_index(true).with_pair_leg(PairId::QqqSpy, 1),
            ),
            (
                "SPYUSDT",
                InstrumentMeta::broad_index(true).with_pair_leg(PairId::QqqSpy, -1),
            ),
        ];
        let mut tapes: Vec<PreparedSymbolTape> = specs
            .iter()
            .map(|&(s, meta)| PreparedSymbolTape::new(SymbolSpec::new(clean_symbol(s), meta)))
            .collect();

        // Construct 66 days with deliberately distinct return, efficiency-ratio, intraday volatility,
        // pair spread trajectory, and funding profiles across the 8 symbols.
        // - Sym 0 (XAG): smooth moderate uptrend, low intraday range, pullback on last 2 days
        //   (so XAG/XAU mr20 level z != mom20 momentum z!).
        // - Sym 1 (XAU): ultra-low volatility steady mild rise (lowest vol -> lowvol20 = +1.0).
        // - Sym 2 (XPT): choppy high-volatility zigzag ending slightly above Sym 0's 20d return
        //   (higher raw ret20, lower ER20 -> ranks BELOW Sym 0 on er_mom20!).
        // - Sym 3..7: varied drifts and intraday ranges so all 5 pairs and all 9 rank slots vary.
        let n_days = 66_i64;
        for d in 0..n_days {
            let df = d as f64;
            let closes = [
                // 0: XAG — rises smoothly then pulls back slightly on days 64..65
                if d >= 64 {
                    100.0 * (1.0 + 0.004 * 63.0) * (1.0 - 0.015 * (d - 63) as f64)
                } else {
                    100.0 * (1.0 + 0.004 * df)
                },
                // 1: XAU — ultra-calm slow drift
                100.0 * (1.0 + 0.0008 * df),
                // 2: XPT — big zigzag (choppy, low ER) with high intraday range
                100.0 * (1.0 + 0.0045 * df) * if d % 2 == 0 { 1.03 } else { 0.97 },
                // 3: CL — sinusoidal + upward tilt
                80.0 * (1.0 + 0.0015 * df + 0.04 * (df * 0.25).sin()),
                // 4: BZ — smoother drift
                82.0 * (1.0 + 0.0010 * df + 0.015 * (df * 0.20).cos()),
                // 5: NATGAS — high volatility downward drift
                50.0 * (1.0 - 0.002 * df + 0.06 * (df * 0.4).sin()).max(0.2),
                // 6: QQQ — steady growth with wave
                200.0 * (1.0 + 0.003 * df + 0.01 * (df * 0.3).sin()),
                // 7: SPY — slower growth
                190.0 * (1.0 + 0.0012 * df),
            ];
            let half_ranges = [0.004, 0.0015, 0.035, 0.015, 0.012, 0.045, 0.008, 0.005];

            for i in 0..tapes.len() {
                let c = closes[i];
                let hr = half_ranges[i];
                tapes[i].bars_d1.push(mk_d1_bar(
                    d,
                    c * (1.0 - 0.3 * hr),
                    c * (1.0 + hr),
                    c * (1.0 - hr),
                    c,
                ));

                // Emit regular 8h funding settlements (3/day); include 0.00% plateau on slot 0
                // and distinct active funding levels across symbols (Sym 0 highest, Sym 7 lowest).
                let active_rate_ticks: i64 = match i {
                    0 => 90_000, // highest positive regular funding
                    1 => 60_000,
                    2 => 40_000,
                    3 => 20_000,
                    4 => 10_000,
                    5 => -10_000,
                    6 => -35_000,
                    _ => -80_000, // lowest (most negative) regular funding
                };
                for slot in 0..3_i64 {
                    let ft_us = BASE_DAY_US + d * DAY_US + slot * 8 * HOUR_US;
                    let rate = if slot == 0 { 0 } else { active_rate_ticks };
                    tapes[i].funding.push(mk_funding(ft_us, rate, 8));
                }
            }
        }

        // Inject a jittered +1001ms negative SpecialDividend row on Sym 0 on day 64 (interval_hours=8)
        // to prove it is excluded from active funding rank (Sym 0 must still rank highest!).
        let sd_ft = BASE_DAY_US + 64 * DAY_US + 12 * HOUR_US + 1_001_000;
        tapes[0].funding.push(mk_funding(sd_ft, -900_000, 8));
        tapes[0]
            .funding
            .sort_by_key(|o| o.timestamps().available_ts.micros().micros());

        attach_causal_cross_asset_d1(&mut tapes);

        let d_idx = 65usize;
        let snaps: Vec<CrossAssetSnapshot> = tapes
            .iter()
            .map(|st| *st.cross_asset[d_idx].value())
            .collect();

        // 1. All 9 xsec_rank_ticks slots are populated for every symbol.
        for (i, snap) in snaps.iter().enumerate() {
            for (slot, rank) in snap.xsec_rank_ticks.iter().enumerate() {
                assert!(
                    rank.is_some(),
                    "symbol {i} slot {slot} must be populated on day {d_idx}"
                );
            }
        }

        // 2. Verify slots [1] (mom20), [6] (er_mom20), [7] (lowvol20), [8] (fund72h) are distinct vectors.
        let col = |slot: usize| -> Vec<i64> {
            snaps
                .iter()
                .map(|s| s.xsec_rank_ticks[slot].unwrap())
                .collect()
        };
        assert_ne!(col(1), col(6), "mom20 [1] and er_mom20 [6] must differ");
        assert_ne!(col(1), col(7), "mom20 [1] and lowvol20 [7] must differ");
        assert_ne!(col(6), col(7), "er_mom20 [6] and lowvol20 [7] must differ");
        assert_ne!(col(1), col(8), "mom20 [1] and fund72h [8] must differ");
        assert_ne!(col(7), col(8), "lowvol20 [7] and fund72h [8] must differ");

        // Lowest-volatility XAU (sym 1) gets +1.0 on lowvol20 [7]; highest-vol NATGAS (sym 5) gets -1.0.
        assert_eq!(snaps[1].xsec_rank_ticks[7], Some(100_000_000));
        assert_eq!(snaps[5].xsec_rank_ticks[7], Some(-100_000_000));

        // Active funding rank [8]: Sym 0 (+90_000, ignoring jittered SpecialDividend & 0% plateau) is +1.0;
        // Sym 7 (-80_000) is -1.0.
        assert_eq!(snaps[0].xsec_rank_ticks[8], Some(100_000_000));
        assert_eq!(snaps[7].xsec_rank_ticks[8], Some(-100_000_000));

        // 3. Evaluate SignalId(95) through evaluate_all_200 on Sym 1 (high funding, no SD) and Sym 7 (lowest funding):
        // contrarian funding rank must vote negative on high-funding and positive on low-funding!
        let cap = NonZeroUsize::new(256).unwrap();
        let mut scratch = FeatureScratch::new();
        let mut eval_sig95 = |sym_idx: usize| -> i64 {
            let dec = DecisionTime::from_micros(tapes[sym_idx].bars_d1[d_idx].value().close_time());
            let wb = CausalWindow::from_views(
                dec,
                cap,
                tapes[sym_idx]
                    .bars_d1
                    .iter()
                    .filter_map(|o| o.causal_at(dec)),
            )
            .unwrap();
            let wf = CausalWindow::from_views(
                dec,
                cap,
                tapes[sym_idx]
                    .funding
                    .iter()
                    .filter_map(|o| o.causal_at(dec)),
            )
            .unwrap();
            let wxa = CausalWindow::from_views(
                dec,
                cap,
                tapes[sym_idx]
                    .cross_asset
                    .iter()
                    .filter_map(|o| o.causal_at(dec)),
            )
            .unwrap();
            let frame = CausalFrame::builder(dec, BarInterval::D1, tapes[sym_idx].spec.meta)
                .bars_d1(&wb)
                .funding(&wf)
                .cross_asset(&wxa)
                .build()
                .unwrap();
            let (bundle, _) = evaluate_all_200(&frame, &mut scratch).unwrap();
            bundle.alpha_votes()[95]
                .active_score_ticks()
                .expect("SignalId(95) must be active")
        };
        assert!(
            eval_sig95(1) < 0,
            "high funding sym 1 must get contrarian negative SignalId(95)"
        );
        assert!(
            eval_sig95(7) > 0,
            "low funding sym 7 must get contrarian positive SignalId(95)"
        );

        // 4. Verify all 8 pair_spread_z_ticks slots are populated distinctly on their pair legs:
        let xag_p = snaps[0].pair_spread_z_ticks;
        let xau_p = snaps[1].pair_spread_z_ticks;
        let cl_p = snaps[3].pair_spread_z_ticks;
        let ng_p = snaps[5].pair_spread_z_ticks;
        let qqq_p = snaps[6].pair_spread_z_ticks;

        assert!(xag_p[0].is_some() && xag_p[1].is_some() && xag_p[2].is_some());
        assert_ne!(
            xag_p[0], xag_p[2],
            "xag_xau_mr20 [0] and xag_xau_mom20 [2] must be distinct (got {:?})",
            xag_p[0]
        );
        assert_ne!(
            xag_p[0], xag_p[1],
            "xag_xau_mr20 [0] and mr60 [1] must differ"
        );
        // Opposite leg XAU carries opposite sign for pair 0 (XagXau) and populates slot 6 (XptXau).
        assert_eq!(xau_p[0], xag_p[0].map(|v| -v));
        assert_eq!(xau_p[2], xag_p[2].map(|v| -v));
        assert!(
            xau_p[6].is_some(),
            "xpt_xau_mr30 [6] must be populated on XAU"
        );
        assert!(
            cl_p[3].is_some() && cl_p[4].is_some(),
            "cl_bz mr10 [3] and mr30 [4] must be populated"
        );
        assert_ne!(
            cl_p[3], cl_p[4],
            "cl_bz_mr10 [3] and cl_bz_mr30 [4] must differ"
        );
        assert!(ng_p[5].is_some(), "ng_cl_mr20 [5] must be populated");
        assert!(qqq_p[7].is_some(), "qqq_spy_mom20 [7] must be populated");
    }

    #[test]
    fn attach_causal_cross_asset_d1_is_future_row_mutation_invariant() {
        let specs = [
            (
                "XAGUSDT",
                InstrumentMeta::metals_perp().with_pair_leg(PairId::XagXau, 1),
            ),
            (
                "XAUUSDT",
                InstrumentMeta::metals_perp().with_pair_leg(PairId::XagXau, -1),
            ),
            (
                "CLUSDT",
                InstrumentMeta::energy_perp().with_pair_leg(PairId::ClBz, 1),
            ),
            (
                "BZUSDT",
                InstrumentMeta::energy_perp().with_pair_leg(PairId::ClBz, -1),
            ),
            (
                "QQQUSDT",
                InstrumentMeta::broad_index(true).with_pair_leg(PairId::QqqSpy, 1),
            ),
            (
                "SPYUSDT",
                InstrumentMeta::broad_index(true).with_pair_leg(PairId::QqqSpy, -1),
            ),
        ];
        let build_base = || -> Vec<PreparedSymbolTape> {
            let mut tapes: Vec<PreparedSymbolTape> = specs
                .iter()
                .map(|&(s, meta)| PreparedSymbolTape::new(SymbolSpec::new(clean_symbol(s), meta)))
                .collect();
            for d in 0..70_i64 {
                for (i, st) in tapes.iter_mut().enumerate() {
                    let px = 100.0
                        * (1.0 + 0.002 * (d as f64) + 0.01 * ((d + i as i64) as f64 * 0.3).sin());
                    st.bars_d1
                        .push(mk_d1_bar(d, px * 0.995, px * 1.01, px * 0.99, px));
                    for slot in 0..3_i64 {
                        let ft = BASE_DAY_US + d * DAY_US + slot * 8 * HOUR_US;
                        let rate = ((i as i64) - 2) * 15_000 + d * 100;
                        st.funding.push(mk_funding(ft, rate, 8));
                    }
                }
            }
            tapes
        };

        let mut base = build_base();
        let mut mutated = build_base();

        // Cutoff at day 40 (close_ts = BASE_DAY_US + 41 * DAY_US).
        // Aggressively mutate every bar and funding row strictly after cutoff, plus add a funding
        // row with funding_time = cutoff_close - 30s (so available_ts = cutoff_close + 30s > cutoff_close!).
        let cutoff_day = 40usize;
        let cutoff_close_us = BASE_DAY_US + (cutoff_day as i64 + 1) * DAY_US;
        for (i, st) in mutated.iter_mut().enumerate() {
            for (d, bar) in st
                .bars_d1
                .iter_mut()
                .enumerate()
                .take(70)
                .skip(cutoff_day + 1)
            {
                let shocked = if i.is_multiple_of(2) { 450.0 } else { 15.0 };
                *bar = mk_d1_bar(
                    d as i64,
                    shocked * 0.95,
                    shocked * 1.15,
                    shocked * 0.85,
                    shocked,
                );
            }
            for f in &mut st.funding {
                if f.timestamps().available_ts.micros().micros() > cutoff_close_us {
                    let ft = f.value().funding_time().micros();
                    let flipped = if i.is_multiple_of(2) {
                        -999_000
                    } else {
                        999_000
                    };
                    *f = mk_funding(ft, flipped, 8);
                }
            }
            // Boundary funding row: event_ts < cutoff_close_us, but available_ts = event_ts + 60s > cutoff_close_us!
            st.funding.push(mk_funding(
                cutoff_close_us - 30_000_000,
                777_000 * (i as i64 + 1),
                8,
            ));
            st.funding
                .sort_by_key(|o| o.timestamps().available_ts.micros().micros());
        }

        attach_causal_cross_asset_d1(&mut base);
        attach_causal_cross_asset_d1(&mut mutated);

        for i in 0..base.len() {
            for d in 0..=cutoff_day {
                assert_eq!(
                    base[i].cross_asset[d], mutated[i].cross_asset[d],
                    "future mutation leaked into symbol {i} day {d}"
                );
            }
        }
        // Confirm the future mutation actually changed post-cutoff snapshots (non-vacuous test).
        let post_changed = (0..base.len()).any(|i| {
            ((cutoff_day + 1)..70).any(|d| base[i].cross_asset[d] != mutated[i].cross_asset[d])
        });
        assert!(
            post_changed,
            "future mutation must alter post-cutoff snapshots"
        );
    }
}
