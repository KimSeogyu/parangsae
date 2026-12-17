//! Shared stack-resident [`FeatureSlab`] and reusable zero-allocation [`FeatureScratch`].
//!
//! Computed ONCE per symbol-bar in a single causal pass over [`CausalFrame`] using
//! `libm` soft-floats exclusively. All 200 generators read from [`FeatureSlab`] in O(1)
//! without heap allocations.

use libm::{fabs, log, sqrt};
use parangsae_core::{
    classify_tradfi_session_with_events, us_eastern_offset_secs, AlphaVote, BarInterval,
    DecisionTime, FundingCadence, ResampledBar, RuleOutput, TradFiSchedule, TradFiSession,
    UtcMicros, ALPHA_SIGNAL_COUNT, RULE_SIGNAL_COUNT,
};

use crate::bars::MAX_EXACT_PRICE_TICKS;
use crate::frame::{AssetCluster, BasisRow, CausalFrame, InstrumentMeta};
use crate::funding::FundingRow;
use crate::funding_z::SPECIAL_DIVIDEND_MASK_US;
use crate::output::SignalError;
use crate::window::CausalWindow;

const MAX_BARS: usize = 256;
const MAX_FUNDING: usize = 256;
const MAX_BASIS: usize = 768;

const SECS_PER_MINUTE: i64 = 60;
const SECS_PER_DAY: i64 = 86_400;
const MICROS_PER_SEC: i64 = 1_000_000;
const HOUR_US: i64 = 3_600_000_000;
const DAY_US: i64 = 24 * HOUR_US;

const EPS: f64 = 1e-12;
const LN2: f64 = core::f64::consts::LN_2;
const INV_4_LN2: f64 = 1.0 / (4.0 * LN2);
const GK_COEFF: f64 = 2.0 * LN2 - 1.0;

const FFD_K: usize = 16;

/// Precomputed fixed-width fractional differentiation weights (`K = 16`) for `d = 0.3`.
const FFD_W_03: [f64; FFD_K] = ffd_weights(0.3);
/// Precomputed fixed-width fractional differentiation weights (`K = 16`) for `d = 0.4`.
const FFD_W_04: [f64; FFD_K] = ffd_weights(0.4);
/// Precomputed fixed-width fractional differentiation weights (`K = 16`) for `d = 0.5`.
const FFD_W_05: [f64; FFD_K] = ffd_weights(0.5);

const fn ffd_weights(d: f64) -> [f64; FFD_K] {
    let mut w = [0.0; FFD_K];
    w[0] = 1.0;
    let mut k = 1usize;
    while k < FFD_K {
        let kf = k as f64;
        w[k] = -w[k - 1] * (d - kf + 1.0) / kf;
        k += 1;
    }
    w
}

/// Intrinsic-time Directional Change (DC) state for one threshold (`Family 5C`).
#[derive(Clone, Copy, Debug, PartialEq)]
pub struct DcState {
    /// `+1` for upward DC confirmation, `-1` for downward DC confirmation.
    pub dir: i8,
    /// Bars elapsed since the most recent DC confirmation.
    pub bars_since_confirm: u32,
    /// Current overshoot normalized by threshold (`OS / theta >= 0`).
    pub overshoot_ratio: f64,
    /// Signed DC velocity (`dir * (overshoot_ratio + 1) / (bars_since_confirm + 1)`).
    pub speed: f64,
    /// 6-event Total Move Value asymmetry in `[-1, 1]` (`(up_tmv - dn_tmv) / (up_tmv + dn_tmv)`).
    pub tmv_asym: f64,
}

/// Stack-resident shared base feature cache computed ONCE per symbol-bar.
#[derive(Clone, Copy, Debug)]
pub struct FeatureSlab {
    // Group 1: Context & Metadata
    pub decision_ts: DecisionTime,
    pub bar_close_time: UtcMicros,
    pub interval: BarInterval,
    pub session: TradFiSession,
    pub funding_cadence: FundingCadence,
    pub asset_cluster: AssetCluster,
    pub is_perp: bool,
    pub has_spot_pair: bool,
    pub bar_count: u64,
    pub is_zero_volume: bool,
    pub has_gap: bool,
    pub day_of_week_et: u8,
    pub et_minute_of_day: u16,
    pub open: f64,
    pub high: f64,
    pub low: f64,
    pub close: f64,
    pub prev_close: Option<f64>,
    pub close_h1: Option<f64>,
    pub close_h4: Option<f64>,

    // Group 2: Log Returns
    /// `[1d, 3d, 5d, 10d, 20d, 60d, 120d]`
    pub ret_d1: [Option<f64>; 7],
    /// `[1h, 4h, 7h, 21h]`
    pub ret_h1: [Option<f64>; 4],
    pub ret_h4_6: Option<f64>,

    // Group 3: Moving Averages & Distribution
    /// `[5, 8, 10, 14, 20, 40, 50, 60, 120]`
    pub ema_d1: [Option<f64>; 9],
    pub ema_h4_14: Option<f64>,
    /// `[10, 30]`
    pub dema_d1: [Option<f64>; 2],
    /// `[8, 21]`
    pub dema_h1: [Option<f64>; 2],
    /// `[12, 36]`
    pub dema_h4: [Option<f64>; 2],
    pub ema_20_slope_5: Option<f64>,
    /// `[5, 10, 20]`
    pub sma_close_d1: [Option<f64>; 3],
    /// `[5, 10, 20]`
    pub std_close_d1: [Option<f64>; 3],
    pub sma_close_h1_21: Option<f64>,
    pub std_close_h1_21: Option<f64>,

    // Group 4: Channel Extrema & Failed-Breakout Breach Mask
    /// `[10, 20, 55]`
    pub don_d1_hi: [Option<f64>; 3],
    /// `[10, 20, 55]`
    pub don_d1_lo: [Option<f64>; 3],
    /// `[14, 21]`
    pub don_h1_hi: [Option<f64>; 2],
    /// `[14, 21]`
    pub don_h1_lo: [Option<f64>; 2],
    pub don_h4_hi_14: Option<f64>,
    pub don_h4_lo_14: Option<f64>,
    /// Bitmask of prior-bar channel breaches (even bit = upper breach, odd bit = lower breach):
    /// 0/1 = D1 Don10, 2/3 = D1 Don20, 4/5 = H1 Don14, 6/7 = D1 KC20±2ATR, 8/9 = H4 KC14±2ATR, 10/11 = H1 ORB60.
    pub prev_bar_breach_mask: u16,

    // Group 5: Fractional Differentiation (K=16)
    /// `[d=0.3, d=0.4, d=0.5]` z-score over 20d
    pub ffd_z_20: [Option<f64>; 3],
    pub ffd_z_60_d04: Option<f64>,
    pub ffd_slope5_d04: Option<f64>,
    pub ffd_h1_z21_d04: Option<f64>,

    // Group 6: Volatility & Efficiency Ratio
    /// `[5, 14, 20, 60]`
    pub atr_d1: [Option<f64>; 4],
    pub atr_h1_14: Option<f64>,
    /// `[6, 14, 42]`
    pub atr_h4: [Option<f64>; 3],
    /// `[5, 10, 20, 60]` per-bar sigma
    pub parkinson_d1: [Option<f64>; 4],
    /// `[5, 10, 20, 60]` per-bar sigma
    pub gk_d1: [Option<f64>; 4],
    pub gk_h1_20: Option<f64>,
    /// `[5, 20, 60]` per-bar sigma
    pub cc_vol_d1: [Option<f64>; 3],
    /// `[10, 20]`
    pub rv_up_d1: [Option<f64>; 2],
    /// `[10, 20]`
    pub rv_dn_d1: [Option<f64>; 2],
    /// `[10, 20, 40]`
    pub er_d1: [Option<f64>; 3],
    /// `[7, 14, 21]`
    pub er_h1: [Option<f64>; 3],
    pub er_h4_14: Option<f64>,
    /// `[20, 60]`
    pub vov_z_d1: [Option<f64>; 2],
    /// `[20, 60]`
    pub range_pct_rank_d1: [Option<f64>; 2],
    /// Annualized RTH-only Garman-Klass short/long volatility (fraction, e.g. `0.25` = 25%).
    pub rth_gk_short_ann: Option<f64>,
    pub rth_gk_long_ann: Option<f64>,

    // Group 7: Oscillators & Wicks
    /// `[2, 3, 7, 14]`
    pub rsi_d1: [Option<f64>; 4],
    /// `[5, 14]`
    pub rsi_h1: [Option<f64>; 2],
    pub rsi_h4_7: Option<f64>,
    pub stoch_k_14: Option<f64>,
    pub ibs_1d: Option<f64>,
    pub ibs_3d: Option<f64>,
    pub wick_d1_upper_ratio: Option<f64>,
    pub wick_d1_lower_ratio: Option<f64>,
    pub wick_h4_upper_ratio: Option<f64>,
    pub wick_h4_lower_ratio: Option<f64>,

    // Group 8: Session & Gaps (DST-aware America/New_York)
    pub overnight_gap_ret: Option<f64>,
    pub overnight_gap_cum_5d: Option<f64>,
    pub overnight_gap_cum_20d: Option<f64>,
    pub gap_fill_ratio: Option<f64>,
    /// `[15m, 30m, 60m]`
    pub orb_hi: [Option<f64>; 3],
    /// `[15m, 30m, 60m]`
    pub orb_lo: [Option<f64>; 3],
    pub open_drive_ret: Option<f64>,
    pub midday_ret: Option<f64>,
    pub power_hour_clv: Option<f64>,
    pub premarket_ret: Option<f64>,
    pub weekend_perp_drift: Option<f64>,
    pub is_post_reopen_window: bool,
    pub rth_minus_overnight_5d: Option<f64>,
    pub rth_minus_overnight_20d: Option<f64>,
    pub rth_vs_ext_range: Option<f64>,
    pub close_auction_cum_5d: Option<f64>,
    pub london_ny_ret: Option<f64>,
    pub asia_ret: Option<f64>,

    // Group 9: Volume, Flow & Directional Change
    pub vol_ratio_sma20: Option<f64>,
    pub vol_ratio_5_20: Option<f64>,
    pub vol_ratio_h1_21: Option<f64>,
    pub quote_vol_24h: Option<f64>,
    pub amihud_5_20_ratio: Option<f64>,
    pub obv_slope_10: Option<f64>,
    pub obv_slope_20: Option<f64>,
    pub obv_price_div_20: Option<f64>,
    pub vwap_dev_session: Option<f64>,
    pub vwap_dev_5d: Option<f64>,
    pub vwap_dev_20d: Option<f64>,
    pub has_order_flow_feed: bool,
    /// `[1h, 4h, 12h, 24h, 5d]`
    pub tbr_z: [Option<f64>; 5],
    pub tbr_delta_4h_24h: Option<f64>,
    pub tbr_price_div_12h: Option<f64>,
    pub tbr_price_div_5d: Option<f64>,
    /// `[0.5% H1, 1.0% H1, 2.0% D1, 3.5% D1, 1.5*ATR D1, 2.5*ATR D1]`
    pub dc_state: [Option<DcState>; 6],

    // Group 10: Funding & Basis
    pub has_funding_feed: bool,
    pub has_special_dividend_funding: bool,
    pub fund_age_us: Option<i64>,
    /// `[24h, 72h, 7d, 14d, 30d]` annualized regular funding
    pub fund_ann: [Option<f64>; 5],
    pub fund_strict_neg_streak: u16,
    pub fund_active_count: u32,
    /// `[M=15, M=30, M=60]` active non-zero regular settlements only
    pub fund_active_z: [Option<f64>; 3],
    pub fund_active_ema3_z30: Option<f64>,
    pub fund_active_pct_rank_60: Option<f64>,
    pub fund_nonzero_density_7d: Option<f64>,
    pub has_basis_feed: bool,
    pub basis_bps_1h: Option<f64>,
    pub basis_bps_24h: Option<f64>,
    pub basis_bps_72h: Option<f64>,
    pub basis_sd_7d_bps: Option<f64>,
    /// `[1h (W=7d), 4h (W=14d), 24h (W=30d)]`
    pub basis_z: [Option<f64>; 3],
    pub basis_impulse_1h_24h: Option<f64>,
    pub basis_impulse_4h_7d: Option<f64>,
    pub mark_last_div_bps: Option<f64>,
    pub mark_last_div_z24: Option<f64>,
    pub premium_ema_cross_6_24: Option<f64>,
    pub spot_perp_basis_z24: Option<f64>,

    // Group 11: CrossAssetView
    /// `[1d, 3d, 5d, 10d, 20d, 60d]` standardized beta residuals vs primary benchmark
    pub beta_resid_bench: [Option<f64>; 6],
    /// `[3d, 20d]` standardized beta residuals vs QQQ
    pub beta_resid_qqq: [Option<f64>; 2],
    pub beta_resid_bench_h1_21: Option<f64>,
    pub beta_resid_btc_5d: Option<f64>,
    /// `[xag_xau_mr20, xag_xau_mr60, xag_xau_mom20, cl_bz_mr10, cl_bz_mr30, ng_cl_mr20, xpt_xau_mr30, qqq_spy_mom20]`
    pub pair_spread_z: [Option<f64>; 8],
    /// `[mom5, mom20, mom60, mom20_ex5, rev1, rev3, er_mom20, lowvol20, fund72h]`
    pub xsec_rank: [Option<f64>; 9],
    pub cluster_breadth: u16,
    pub cluster_dispersion_ratio: Option<f64>,
    pub crypto_proxy_active_share_bps: u16,
}

impl FeatureSlab {
    pub const fn empty(
        decision_ts: DecisionTime,
        bar_close_time: UtcMicros,
        interval: BarInterval,
        session: TradFiSession,
        meta: InstrumentMeta,
    ) -> Self {
        Self {
            decision_ts,
            bar_close_time,
            interval,
            session,
            funding_cadence: meta.default_funding_cadence,
            asset_cluster: meta.asset_cluster,
            is_perp: meta.is_perp,
            has_spot_pair: meta.has_spot_pair,
            bar_count: 0,
            is_zero_volume: true,
            has_gap: false,
            day_of_week_et: 0,
            et_minute_of_day: 0,
            open: 0.0,
            high: 0.0,
            low: 0.0,
            close: 0.0,
            prev_close: None,
            close_h1: None,
            close_h4: None,
            ret_d1: [None; 7],
            ret_h1: [None; 4],
            ret_h4_6: None,
            ema_d1: [None; 9],
            ema_h4_14: None,
            dema_d1: [None; 2],
            dema_h1: [None; 2],
            dema_h4: [None; 2],
            ema_20_slope_5: None,
            sma_close_d1: [None; 3],
            std_close_d1: [None; 3],
            sma_close_h1_21: None,
            std_close_h1_21: None,
            don_d1_hi: [None; 3],
            don_d1_lo: [None; 3],
            don_h1_hi: [None; 2],
            don_h1_lo: [None; 2],
            don_h4_hi_14: None,
            don_h4_lo_14: None,
            prev_bar_breach_mask: 0,
            ffd_z_20: [None; 3],
            ffd_z_60_d04: None,
            ffd_slope5_d04: None,
            ffd_h1_z21_d04: None,
            atr_d1: [None; 4],
            atr_h1_14: None,
            atr_h4: [None; 3],
            parkinson_d1: [None; 4],
            gk_d1: [None; 4],
            gk_h1_20: None,
            cc_vol_d1: [None; 3],
            rv_up_d1: [None; 2],
            rv_dn_d1: [None; 2],
            er_d1: [None; 3],
            er_h1: [None; 3],
            er_h4_14: None,
            vov_z_d1: [None; 2],
            range_pct_rank_d1: [None; 2],
            rth_gk_short_ann: None,
            rth_gk_long_ann: None,
            rsi_d1: [None; 4],
            rsi_h1: [None; 2],
            rsi_h4_7: None,
            stoch_k_14: None,
            ibs_1d: None,
            ibs_3d: None,
            wick_d1_upper_ratio: None,
            wick_d1_lower_ratio: None,
            wick_h4_upper_ratio: None,
            wick_h4_lower_ratio: None,
            overnight_gap_ret: None,
            overnight_gap_cum_5d: None,
            overnight_gap_cum_20d: None,
            gap_fill_ratio: None,
            orb_hi: [None; 3],
            orb_lo: [None; 3],
            open_drive_ret: None,
            midday_ret: None,
            power_hour_clv: None,
            premarket_ret: None,
            weekend_perp_drift: None,
            is_post_reopen_window: false,
            rth_minus_overnight_5d: None,
            rth_minus_overnight_20d: None,
            rth_vs_ext_range: None,
            close_auction_cum_5d: None,
            london_ny_ret: None,
            asia_ret: None,
            vol_ratio_sma20: None,
            vol_ratio_5_20: None,
            vol_ratio_h1_21: None,
            quote_vol_24h: None,
            amihud_5_20_ratio: None,
            obv_slope_10: None,
            obv_slope_20: None,
            obv_price_div_20: None,
            vwap_dev_session: None,
            vwap_dev_5d: None,
            vwap_dev_20d: None,
            has_order_flow_feed: false,
            tbr_z: [None; 5],
            tbr_delta_4h_24h: None,
            tbr_price_div_12h: None,
            tbr_price_div_5d: None,
            dc_state: [None; 6],
            has_funding_feed: false,
            has_special_dividend_funding: false,
            fund_age_us: None,
            fund_ann: [None; 5],
            fund_strict_neg_streak: 0,
            fund_active_count: 0,
            fund_active_z: [None; 3],
            fund_active_ema3_z30: None,
            fund_active_pct_rank_60: None,
            fund_nonzero_density_7d: None,
            has_basis_feed: false,
            basis_bps_1h: None,
            basis_bps_24h: None,
            basis_bps_72h: None,
            basis_sd_7d_bps: None,
            basis_z: [None; 3],
            basis_impulse_1h_24h: None,
            basis_impulse_4h_7d: None,
            mark_last_div_bps: None,
            mark_last_div_z24: None,
            premium_ema_cross_6_24: None,
            spot_perp_basis_z24: None,
            beta_resid_bench: [None; 6],
            beta_resid_qqq: [None; 2],
            beta_resid_bench_h1_21: None,
            beta_resid_btc_5d: None,
            pair_spread_z: [None; 8],
            xsec_rank: [None; 9],
            cluster_breadth: 0,
            cluster_dispersion_ratio: None,
            crypto_proxy_active_share_bps: 0,
        }
    }
}

/// Internal fixed-size OHLCV scratch arrays for one timeframe (0 heap allocations on reuse).
struct BarSeriesBuf {
    len: usize,
    open_us: [i64; MAX_BARS],
    open: [f64; MAX_BARS],
    high: [f64; MAX_BARS],
    low: [f64; MAX_BARS],
    close: [f64; MAX_BARS],
    log_close: [f64; MAX_BARS],
    volume: [f64; MAX_BARS],
    quote_vol: [f64; MAX_BARS],
    taker_buy_qv: [f64; MAX_BARS],
    has_flow: [bool; MAX_BARS],
    count: [u64; MAX_BARS],
    tr: [f64; MAX_BARS],
    gk_var: [f64; MAX_BARS],
    pk_var: [f64; MAX_BARS],
    ret1: [f64; MAX_BARS],
    obv: [f64; MAX_BARS],
    scratch_a: [f64; MAX_BARS],
    scratch_b: [f64; MAX_BARS],
}

impl BarSeriesBuf {
    fn new() -> Self {
        Self {
            len: 0,
            open_us: [0; MAX_BARS],
            open: [0.0; MAX_BARS],
            high: [0.0; MAX_BARS],
            low: [0.0; MAX_BARS],
            close: [0.0; MAX_BARS],
            log_close: [0.0; MAX_BARS],
            volume: [0.0; MAX_BARS],
            quote_vol: [0.0; MAX_BARS],
            taker_buy_qv: [0.0; MAX_BARS],
            has_flow: [false; MAX_BARS],
            count: [0; MAX_BARS],
            tr: [0.0; MAX_BARS],
            gk_var: [0.0; MAX_BARS],
            pk_var: [0.0; MAX_BARS],
            ret1: [0.0; MAX_BARS],
            obv: [0.0; MAX_BARS],
            scratch_a: [0.0; MAX_BARS],
            scratch_b: [0.0; MAX_BARS],
        }
    }

    fn load(&mut self, window: &CausalWindow<'_, ResampledBar>) -> Result<(), SignalError> {
        let total = window.len();
        let skip = total.saturating_sub(MAX_BARS);
        let n = total - skip;
        self.len = n;
        for (dst_idx, view) in window.iter().skip(skip).enumerate() {
            let bar = view.value();
            let o = price_ticks_to_f64(bar.open().ticks())?;
            let h = price_ticks_to_f64(bar.high().ticks())?;
            let l = price_ticks_to_f64(bar.low().ticks())?;
            let c = price_ticks_to_f64(bar.close().ticks())?;
            let lc = log(c);
            if !lc.is_finite() {
                return Err(SignalError::InvalidFeature);
            }
            self.open_us[dst_idx] = bar.open_time().micros();
            self.open[dst_idx] = o;
            self.high[dst_idx] = h;
            self.low[dst_idx] = l;
            self.close[dst_idx] = c;
            self.log_close[dst_idx] = lc;
            self.volume[dst_idx] = (bar.volume().ticks() as f64) / 100_000_000.0;
            self.count[dst_idx] = bar.count();
            match (bar.quote_volume(), bar.taker_buy_quote_volume()) {
                (Some(qv), Some(tb)) => {
                    self.quote_vol[dst_idx] = (qv.ticks() as f64) / 100_000_000.0;
                    self.taker_buy_qv[dst_idx] = (tb.ticks() as f64) / 100_000_000.0;
                    self.has_flow[dst_idx] = true;
                }
                (Some(qv), None) => {
                    self.quote_vol[dst_idx] = (qv.ticks() as f64) / 100_000_000.0;
                    self.taker_buy_qv[dst_idx] = 0.0;
                    self.has_flow[dst_idx] = false;
                }
                _ => {
                    self.quote_vol[dst_idx] = c * self.volume[dst_idx];
                    self.taker_buy_qv[dst_idx] = 0.0;
                    self.has_flow[dst_idx] = false;
                }
            }
            let hl = if h > 0.0 && l > 0.0 { log(h / l) } else { 0.0 };
            let co = if c > 0.0 && o > 0.0 { log(c / o) } else { 0.0 };
            let pk = INV_4_LN2 * hl * hl;
            let gk_raw = 0.5 * hl * hl - GK_COEFF * co * co;
            self.pk_var[dst_idx] = if pk.is_finite() && pk > 0.0 { pk } else { 0.0 };
            self.gk_var[dst_idx] = if gk_raw.is_finite() && gk_raw > 0.0 {
                gk_raw
            } else {
                0.0
            };
            if dst_idx == 0 {
                self.tr[0] = h - l;
                self.ret1[0] = 0.0;
                self.obv[0] = 0.0;
            } else {
                let pc = self.close[dst_idx - 1];
                let tr1 = h - l;
                let tr2 = fabs(h - pc);
                let tr3 = fabs(l - pc);
                self.tr[dst_idx] = tr1.max(tr2).max(tr3);
                self.ret1[dst_idx] = self.log_close[dst_idx] - self.log_close[dst_idx - 1];
                let delta_obv = if c > pc {
                    self.volume[dst_idx]
                } else if c < pc {
                    -self.volume[dst_idx]
                } else {
                    0.0
                };
                self.obv[dst_idx] = self.obv[dst_idx - 1] + delta_obv;
            }
        }
        Ok(())
    }
}

struct FundingWorkBuf {
    reg_ts: [i64; MAX_FUNDING],
    reg_ann: [f64; MAX_FUNDING],
    reg_rate_ticks: [i64; MAX_FUNDING],
    reg_len: usize,
    active_ann: [f64; MAX_FUNDING],
    active_len: usize,
}

impl FundingWorkBuf {
    fn new() -> Self {
        Self {
            reg_ts: [0; MAX_FUNDING],
            reg_ann: [0.0; MAX_FUNDING],
            reg_rate_ticks: [0; MAX_FUNDING],
            reg_len: 0,
            active_ann: [0.0; MAX_FUNDING],
            active_len: 0,
        }
    }
}

struct BasisWorkBuf {
    ts: [i64; MAX_BASIS],
    basis_bps: [f64; MAX_BASIS],
    mark_last_bps: [f64; MAX_BASIS],
    spot_perp_bps: [f64; MAX_BASIS],
    has_spot: [bool; MAX_BASIS],
    len: usize,
}

impl BasisWorkBuf {
    fn new() -> Self {
        Self {
            ts: [0; MAX_BASIS],
            basis_bps: [0.0; MAX_BASIS],
            mark_last_bps: [0.0; MAX_BASIS],
            spot_perp_bps: [0.0; MAX_BASIS],
            has_spot: [false; MAX_BASIS],
            len: 0,
        }
    }
}

struct ScratchInner {
    d1: BarSeriesBuf,
    h1: BarSeriesBuf,
    h4: BarSeriesBuf,
    bench: BarSeriesBuf,
    fund: FundingWorkBuf,
    basis: BasisWorkBuf,
}

/// Preallocated reusable working memory for zero-allocation feature extraction & evaluation.
///
/// Construct once per worker/symbol and pass `&mut FeatureScratch` into
/// [`crate::evaluate_all_200`] or [`crate::evaluate_all_200_into`].
pub struct FeatureScratch {
    inner: Box<ScratchInner>,
    prealloc_alpha: Vec<AlphaVote>,
    prealloc_rule: Vec<RuleOutput>,
}

impl FeatureScratch {
    /// Allocate internal working buffers once. Subsequent evaluations reuse them with zero allocs.
    pub fn new() -> Self {
        Self {
            inner: Box::new(ScratchInner {
                d1: BarSeriesBuf::new(),
                h1: BarSeriesBuf::new(),
                h4: BarSeriesBuf::new(),
                bench: BarSeriesBuf::new(),
                fund: FundingWorkBuf::new(),
                basis: BasisWorkBuf::new(),
            }),
            prealloc_alpha: Vec::with_capacity(ALPHA_SIGNAL_COUNT),
            prealloc_rule: Vec::with_capacity(RULE_SIGNAL_COUNT),
        }
    }

    /// Pre-size the `SignalBundle` output vectors so the next [`crate::evaluate_all_200`]
    /// call performs zero heap allocations.
    pub fn warm_bundle_buffers(&mut self) {
        if self.prealloc_alpha.capacity() < ALPHA_SIGNAL_COUNT {
            self.prealloc_alpha = Vec::with_capacity(ALPHA_SIGNAL_COUNT);
        } else {
            self.prealloc_alpha.clear();
        }
        if self.prealloc_rule.capacity() < RULE_SIGNAL_COUNT {
            self.prealloc_rule = Vec::with_capacity(RULE_SIGNAL_COUNT);
        } else {
            self.prealloc_rule.clear();
        }
    }

    pub(crate) fn take_bundle_buffers(&mut self) -> (Vec<AlphaVote>, Vec<RuleOutput>) {
        let mut alpha = std::mem::take(&mut self.prealloc_alpha);
        let mut rule = std::mem::take(&mut self.prealloc_rule);
        alpha.clear();
        rule.clear();
        if alpha.capacity() < ALPHA_SIGNAL_COUNT {
            alpha.reserve(ALPHA_SIGNAL_COUNT - alpha.capacity());
        }
        if rule.capacity() < RULE_SIGNAL_COUNT {
            rule.reserve(RULE_SIGNAL_COUNT - rule.capacity());
        }
        (alpha, rule)
    }
}

impl Default for FeatureScratch {
    fn default() -> Self {
        Self::new()
    }
}

/// Extract the full shared [`FeatureSlab`] once from a verified [`CausalFrame`].
///
/// Performs **zero heap allocations** when called with an initialized [`FeatureScratch`].
pub fn extract_feature_slab(
    frame: &CausalFrame<'_>,
    scratch: &mut FeatureScratch,
) -> Result<FeatureSlab, SignalError> {
    let decision = frame.decision();
    let meta = frame.meta();
    let primary = frame.primary_bars().ok_or(SignalError::NoTriggeringBar)?;
    let last_view = primary.last().ok_or(SignalError::NoTriggeringBar)?;
    let last_bar = *last_view.value();

    let session = classify_tradfi_session_with_events(
        decision.micros(),
        meta.schedule,
        frame.dividend_windows(),
    );
    let mut slab = FeatureSlab::empty(
        decision,
        last_bar.close_time(),
        frame.primary_interval(),
        session,
        meta,
    );

    slab.bar_count = last_bar.count();
    slab.is_zero_volume = last_bar.volume().ticks() == 0;
    slab.open = price_ticks_to_f64(last_bar.open().ticks())?;
    slab.high = price_ticks_to_f64(last_bar.high().ticks())?;
    slab.low = price_ticks_to_f64(last_bar.low().ticks())?;
    slab.close = price_ticks_to_f64(last_bar.close().ticks())?;
    if let Some(prev) = primary.from_end(1) {
        slab.prev_close = Some(price_ticks_to_f64(prev.value().close().ticks())?);
    }

    let (dow, et_min) = et_dow_and_minute(decision.micros());
    slab.day_of_week_et = dow;
    slab.et_minute_of_day = et_min;
    slab.is_post_reopen_window = is_post_reopen(meta.schedule, dow, et_min);

    // Session-aware gap check on primary stream.
    slab.has_gap = detect_session_aware_gap(primary, frame.primary_interval(), meta.schedule);

    let inner = &mut *scratch.inner;

    // Load available timeframe bar buffers.
    let has_d1 = if let Some(w) = frame.bars_d1() {
        inner.d1.load(w)?;
        inner.d1.len > 0
    } else {
        inner.d1.len = 0;
        false
    };
    let has_h1 = if let Some(w) = frame.bars_h1() {
        inner.h1.load(w)?;
        inner.h1.len > 0
    } else {
        inner.h1.len = 0;
        false
    };
    let has_h4 = if let Some(w) = frame.bars_h4() {
        inner.h4.load(w)?;
        inner.h4.len > 0
    } else {
        inner.h4.len = 0;
        false
    };

    if has_d1 {
        populate_d1_features(&mut slab, &mut inner.d1);
    }
    if has_h1 {
        slab.close_h1 = Some(inner.h1.close[inner.h1.len - 1]);
        populate_h1_features(&mut slab, &mut inner.h1, meta.schedule);
    }
    if has_h4 {
        slab.close_h4 = Some(inner.h4.close[inner.h4.len - 1]);
        populate_h4_features(&mut slab, &mut inner.h4);
    }
    if let Some(m15) = frame.bars_m15() {
        populate_orb_from_m15(&mut slab, m15, decision.micros())?;
    }

    // Annualized RTH-only GK vol fallback if D1 unavailable (e.g. H1-only feed).
    if slab.rth_gk_short_ann.is_none() {
        if let Some(gk_h1) = slab.gk_h1_20 {
            let bars_per_year = if meta.schedule == TradFiSchedule::UsEquityEtf {
                252.0 * 6.5
            } else {
                252.0 * 24.0
            };
            let ann = gk_h1 * sqrt(bars_per_year);
            if ann.is_finite() {
                slab.rth_gk_short_ann = Some(ann);
                slab.rth_gk_long_ann = Some(ann);
            }
        }
    }

    // Funding stream (cadence-normalized 4h/8h, SpecialDividend masked, 0.00% plateau excluded).
    if let Some(fw) = frame.funding() {
        populate_funding_features(&mut slab, fw, &mut inner.fund, decision.micros())?;
    }

    // Basis / mark-index-last / spot-perp stream.
    if let Some(bw) = frame.basis() {
        populate_basis_features(&mut slab, bw, &mut inner.basis, decision.micros())?;
    }

    // Cross-asset snapshot + optional direct benchmark OLS beta fallback.
    populate_cross_asset_features(&mut slab, frame, &inner.d1, &inner.h1, &mut inner.bench)?;

    Ok(slab)
}

fn populate_d1_features(slab: &mut FeatureSlab, b: &mut BarSeriesBuf) {
    let n = b.len;
    let last = n - 1;

    // Returns [1, 3, 5, 10, 20, 60, 120]
    const D1_RET_LAGS: [usize; 7] = [1, 3, 5, 10, 20, 60, 120];
    for (idx, &lag) in D1_RET_LAGS.iter().enumerate() {
        if n > lag {
            slab.ret_d1[idx] = Some(b.log_close[last] - b.log_close[last - lag]);
        }
    }

    // EMAs [5, 8, 10, 14, 20, 40, 50, 60, 120]
    const EMA_PERIODS: [usize; 9] = [5, 8, 10, 14, 20, 40, 50, 60, 120];
    for (idx, &p) in EMA_PERIODS.iter().enumerate() {
        if n >= p {
            let v = compute_ema_series(&b.close[..n], p, &mut b.scratch_a[..n]);
            slab.ema_d1[idx] = Some(v);
            if p == 20 && n >= 25 {
                slab.ema_20_slope_5 = Some(b.scratch_a[last] - b.scratch_a[last - 5]);
            }
        }
    }

    // DEMAs [10, 30]
    const DEMA_PERIODS: [usize; 2] = [10, 30];
    for (idx, &p) in DEMA_PERIODS.iter().enumerate() {
        if n >= p {
            slab.dema_d1[idx] = Some(compute_dema(
                &b.close[..n],
                p,
                &mut b.scratch_a[..n],
                &mut b.scratch_b[..n],
            ));
        }
    }

    // SMA & std close [5, 10, 20]
    const SMA_PERIODS: [usize; 3] = [5, 10, 20];
    for (idx, &p) in SMA_PERIODS.iter().enumerate() {
        if n >= p {
            let (m, s) = mean_std(&b.close[n - p..n]);
            slab.sma_close_d1[idx] = Some(m);
            slab.std_close_d1[idx] = Some(s);
        }
    }

    // Donchian [10, 20, 55] + prior-bar breach detection for Don10 (bits 0/1) & Don20 (bits 2/3)
    const DON_PERIODS: [usize; 3] = [10, 20, 55];
    for (idx, &p) in DON_PERIODS.iter().enumerate() {
        if n >= p {
            let (hi, lo) = high_low(&b.high[n - p..n], &b.low[n - p..n]);
            slab.don_d1_hi[idx] = Some(hi);
            slab.don_d1_lo[idx] = Some(lo);
        }
    }
    if n >= 12 {
        let (p_hi, p_lo) = high_low(&b.high[n - 12..n - 2], &b.low[n - 12..n - 2]);
        if b.high[last - 1] > p_hi && b.close[last] < p_hi {
            slab.prev_bar_breach_mask |= 1 << 0;
        }
        if b.low[last - 1] < p_lo && b.close[last] > p_lo {
            slab.prev_bar_breach_mask |= 1 << 1;
        }
    }
    if n >= 22 {
        let (p_hi, p_lo) = high_low(&b.high[n - 22..n - 2], &b.low[n - 22..n - 2]);
        if b.high[last - 1] > p_hi && b.close[last] < p_hi {
            slab.prev_bar_breach_mask |= 1 << 2;
        }
        if b.low[last - 1] < p_lo && b.close[last] > p_lo {
            slab.prev_bar_breach_mask |= 1 << 3;
        }
    }

    // FFD (K=16) z20 for d=0.3, 0.4, 0.5; z60 and slope5 for d=0.4
    let ffd_weights_list = [&FFD_W_03, &FFD_W_04, &FFD_W_05];
    for (idx, w) in ffd_weights_list.iter().enumerate() {
        if n >= FFD_K + 20 {
            let ffd_len = compute_ffd_series(&b.log_close[..n], w, &mut b.scratch_a);
            if ffd_len >= 20 {
                let (m, s) = mean_std(&b.scratch_a[ffd_len - 20..ffd_len]);
                if s > EPS {
                    slab.ffd_z_20[idx] = Some((b.scratch_a[ffd_len - 1] - m) / s);
                }
                if idx == 1 {
                    if ffd_len >= 60 {
                        let (m60, s60) = mean_std(&b.scratch_a[ffd_len - 60..ffd_len]);
                        if s60 > EPS {
                            slab.ffd_z_60_d04 = Some((b.scratch_a[ffd_len - 1] - m60) / s60);
                        }
                    }
                    if ffd_len >= 20 && s > EPS {
                        slab.ffd_slope5_d04 =
                            Some((b.scratch_a[ffd_len - 1] - b.scratch_a[ffd_len - 6]) / s);
                    }
                }
            }
        }
    }

    // ATR [5, 14, 20, 60]
    const ATR_PERIODS: [usize; 4] = [5, 14, 20, 60];
    for (idx, &p) in ATR_PERIODS.iter().enumerate() {
        if n >= p {
            slab.atr_d1[idx] = Some(mean(&b.tr[n - p..n]));
        }
    }

    // D1 Keltner 20±2ATR breach mask (bits 6/7)
    if let (Some(ema20), Some(atr14)) = (slab.ema_d1[4], slab.atr_d1[1]) {
        if n >= 2 {
            let upper = ema20 + 2.0 * atr14;
            let lower = ema20 - 2.0 * atr14;
            if b.high[last - 1] > upper && b.close[last] < upper {
                slab.prev_bar_breach_mask |= 1 << 6;
            }
            if b.low[last - 1] < lower && b.close[last] > lower {
                slab.prev_bar_breach_mask |= 1 << 7;
            }
        }
    }

    // Parkinson & Garman-Klass [5, 10, 20, 60]
    const VOL_PERIODS: [usize; 4] = [5, 10, 20, 60];
    for (idx, &p) in VOL_PERIODS.iter().enumerate() {
        if n >= p {
            slab.parkinson_d1[idx] = Some(sqrt(mean(&b.pk_var[n - p..n])));
            slab.gk_d1[idx] = Some(sqrt(mean(&b.gk_var[n - p..n])));
        }
    }
    // Annualized RTH GK vol (D1 RTH -> sqrt(252))
    let ann_scale = sqrt(252.0);
    if let Some(gk5) = slab.gk_d1[0] {
        slab.rth_gk_short_ann = Some(gk5 * ann_scale);
    }
    if let Some(gk60) = slab.gk_d1[3] {
        slab.rth_gk_long_ann = Some(gk60 * ann_scale);
    } else if let Some(gk20) = slab.gk_d1[2] {
        slab.rth_gk_long_ann = Some(gk20 * ann_scale);
    }

    // Close-to-close vol [5, 20, 60]
    const CC_PERIODS: [usize; 3] = [5, 20, 60];
    for (idx, &p) in CC_PERIODS.iter().enumerate() {
        if n > p {
            let (_, s) = mean_std(&b.ret1[n - p..n]);
            slab.cc_vol_d1[idx] = Some(s);
        }
    }

    // Semivariance [10, 20]
    const SV_PERIODS: [usize; 2] = [10, 20];
    for (idx, &p) in SV_PERIODS.iter().enumerate() {
        if n > p {
            let mut up = 0.0;
            let mut dn = 0.0;
            for &r in &b.ret1[n - p..n] {
                if r > 0.0 {
                    up += r * r;
                } else if r < 0.0 {
                    dn += r * r;
                }
            }
            slab.rv_up_d1[idx] = Some(up);
            slab.rv_dn_d1[idx] = Some(dn);
        }
    }

    // Efficiency Ratio [10, 20, 40]
    const ER_PERIODS: [usize; 3] = [10, 20, 40];
    for (idx, &p) in ER_PERIODS.iter().enumerate() {
        if n > p {
            slab.er_d1[idx] = Some(efficiency_ratio(&b.close[..n], p));
        }
    }

    // VoV z-score [20, 60] from rolling 5-bar GK vol
    if n >= 25 {
        let mut vlen = 0usize;
        for i in 4..n {
            b.scratch_a[vlen] = sqrt(mean(&b.gk_var[i - 4..=i]));
            vlen += 1;
        }
        if vlen >= 20 {
            let (m, s) = mean_std(&b.scratch_a[vlen - 20..vlen]);
            if s > EPS {
                slab.vov_z_d1[0] = Some((b.scratch_a[vlen - 1] - m) / s);
            }
        }
        if vlen >= 60 {
            let (m, s) = mean_std(&b.scratch_a[vlen - 60..vlen]);
            if s > EPS {
                slab.vov_z_d1[1] = Some((b.scratch_a[vlen - 1] - m) / s);
            }
        }
    }

    // Range percentile rank [20, 60]
    for i in 0..n {
        b.scratch_a[i] = if b.close[i] > EPS {
            (b.high[i] - b.low[i]) / b.close[i]
        } else {
            0.0
        };
    }
    if n >= 20 {
        slab.range_pct_rank_d1[0] = Some(percentile_rank(&b.scratch_a[n - 20..n]));
    }
    if n >= 60 {
        slab.range_pct_rank_d1[1] = Some(percentile_rank(&b.scratch_a[n - 60..n]));
    }

    // RSI [2, 3, 7, 14]
    const RSI_PERIODS: [usize; 4] = [2, 3, 7, 14];
    for (idx, &p) in RSI_PERIODS.iter().enumerate() {
        if n > p {
            slab.rsi_d1[idx] = Some(compute_rsi(&b.close[..n], p));
        }
    }

    // Stoch %K(14)
    if n >= 14 {
        let (hi, lo) = high_low(&b.high[n - 14..n], &b.low[n - 14..n]);
        let rng = hi - lo;
        if rng > EPS {
            slab.stoch_k_14 = Some(100.0 * (b.close[last] - lo) / rng);
        }
    }

    // IBS 1d & 3d + D1 wicks
    let rng = b.high[last] - b.low[last];
    if rng > EPS {
        slab.ibs_1d = Some((b.close[last] - b.low[last]) / rng);
        let body_hi = b.open[last].max(b.close[last]);
        let body_lo = b.open[last].min(b.close[last]);
        slab.wick_d1_upper_ratio = Some((b.high[last] - body_hi) / rng);
        slab.wick_d1_lower_ratio = Some((body_lo - b.low[last]) / rng);
    }
    if n >= 3 {
        let mut sum_ibs = 0.0;
        let mut cnt = 0u16;
        for i in n - 3..n {
            let r = b.high[i] - b.low[i];
            if r > EPS {
                sum_ibs += (b.close[i] - b.low[i]) / r;
                cnt += 1;
            }
        }
        if cnt > 0 {
            slab.ibs_3d = Some(sum_ibs / f64::from(cnt));
        }
    }

    // Overnight gaps & RTH-vs-overnight spreads (D1)
    if n >= 2 {
        let gap = log(b.open[last] / b.close[last - 1]);
        if gap.is_finite() {
            slab.overnight_gap_ret = Some(gap);
        }
        let gap_px = b.open[last] - b.close[last - 1];
        if fabs(gap_px) > EPS {
            slab.gap_fill_ratio = Some((b.open[last] - b.close[last]) / gap_px);
        }
    }
    if n >= 6 {
        let (gap_sum, rth_minus_ovn) = gap_and_rth_sums(b, n, 5);
        slab.overnight_gap_cum_5d = Some(gap_sum);
        slab.rth_minus_overnight_5d = Some(rth_minus_ovn);
    }
    if n >= 21 {
        let (gap_sum, rth_minus_ovn) = gap_and_rth_sums(b, n, 20);
        slab.overnight_gap_cum_20d = Some(gap_sum);
        slab.rth_minus_overnight_20d = Some(rth_minus_ovn);
    }

    // Volume, VWAP (5d/20d), OBV, Amihud, D1 TBR
    populate_d1_volume_flow(slab, b);

    // D1 Directional Change trackers:
    // idx 2 = 2.0% D1, idx 3 = 3.5% D1, idx 4 = 1.5*ATR20/C D1, idx 5 = 2.5*ATR20/C D1
    if n >= 10 {
        slab.dc_state[2] = compute_dc_state(&b.close[..n], 0.020);
        slab.dc_state[3] = compute_dc_state(&b.close[..n], 0.035);
        if let Some(atr20) = slab.atr_d1[2] {
            if b.close[last] > EPS {
                let rel_atr = atr20 / b.close[last];
                if rel_atr > EPS {
                    slab.dc_state[4] = compute_dc_state(&b.close[..n], 1.5 * rel_atr);
                    slab.dc_state[5] = compute_dc_state(&b.close[..n], 2.5 * rel_atr);
                }
            }
        }
    }
}

fn populate_d1_volume_flow(slab: &mut FeatureSlab, b: &mut BarSeriesBuf) {
    let n = b.len;
    let last = n - 1;
    let cur_vol = b.volume[last];
    if n >= 20 {
        let sma20 = mean(&b.volume[n - 20..n]);
        if sma20 > EPS {
            if cur_vol > 0.0 {
                slab.vol_ratio_sma20 = Some(cur_vol / sma20);
            }
            let sma5 = mean(&b.volume[n - 5..n]);
            slab.vol_ratio_5_20 = Some(sma5 / sma20);

            if n > 10 {
                let dobv10 = b.obv[last] - b.obv[last - 10];
                slab.obv_slope_10 = Some(dobv10 / (10.0 * sma20));
            }
            if n > 20 {
                let dobv20 = b.obv[last] - b.obv[last - 20];
                slab.obv_slope_20 = Some(dobv20 / (20.0 * sma20));
            }
            if n >= 40 {
                let mut dlen = 0usize;
                for i in 20..n {
                    b.scratch_a[dlen] = b.obv[i] - b.obv[i - 20];
                    b.scratch_b[dlen] = b.log_close[i] - b.log_close[i - 20];
                    dlen += 1;
                }
                if dlen >= 20 {
                    let (mo, so) = mean_std(&b.scratch_a[dlen - 20..dlen]);
                    let (mr, sr) = mean_std(&b.scratch_b[dlen - 20..dlen]);
                    if so > EPS && sr > EPS {
                        let zo = (b.scratch_a[dlen - 1] - mo) / so;
                        let zr = (b.scratch_b[dlen - 1] - mr) / sr;
                        slab.obv_price_div_20 = Some(zo - zr);
                    }
                }
            }
        }

        // Amihud 5d/20d ratio
        let mut am5 = 0.0;
        let mut c5 = 0u16;
        let mut am20 = 0.0;
        let mut c20 = 0u16;
        for i in n - 20..n {
            let dv = b.quote_vol[i];
            if dv > EPS && b.count[i] > 0 {
                let val = fabs(b.ret1[i]) / dv;
                am20 += val;
                c20 += 1;
                if i >= n - 5 {
                    am5 += val;
                    c5 += 1;
                }
            }
        }
        if c5 > 0 && c20 > 0 {
            let m5 = am5 / f64::from(c5);
            let m20 = am20 / f64::from(c20);
            if m20 > EPS && m5 > EPS {
                slab.amihud_5_20_ratio = Some(m5 / m20);
            }
        }
    }

    // Rolling VWAP 5d & 20d
    if n >= 5 {
        if let (Some(vw5), Some(atr14)) = (rolling_vwap(b, n - 5, n), slab.atr_d1[1]) {
            if atr14 > EPS {
                slab.vwap_dev_5d = Some((b.close[last] - vw5) / atr14);
            }
        }
    }
    if n >= 20 {
        if let (Some(vw20), Some(atr20)) = (rolling_vwap(b, n - 20, n), slab.atr_d1[2]) {
            if atr20 > EPS {
                slab.vwap_dev_20d = Some((b.close[last] - vw20) / atr20);
            }
        }
    }

    // D1 quote_vol_24h fallback (overwritten by H1 24h sum if H1 bars present)
    if b.quote_vol[last] > 0.0 && b.has_flow[last] {
        slab.quote_vol_24h = Some(b.quote_vol[last]);
    }

    // D1 TBR 5d z-score (30d window) & TBR-price divergence 5d
    let any_flow = b.has_flow[..n].iter().any(|&f| f);
    if any_flow {
        slab.has_order_flow_feed = true;
        if n >= 35 {
            let mut tlen = 0usize;
            for i in 4..n {
                if let Some(tbr) = window_tbr(b, i - 4, i + 1) {
                    b.scratch_a[tlen] = tbr;
                    b.scratch_b[tlen] = if i >= 5 {
                        b.log_close[i] - b.log_close[i - 5]
                    } else {
                        0.0
                    };
                    tlen += 1;
                }
            }
            if tlen >= 30 {
                let (mt, st) = mean_std(&b.scratch_a[tlen - 30..tlen]);
                if st > EPS {
                    let zt = (b.scratch_a[tlen - 1] - mt) / st;
                    slab.tbr_z[4] = Some(zt);
                    let (mr, sr) = mean_std(&b.scratch_b[tlen - 30..tlen]);
                    if sr > EPS {
                        let zr = (b.scratch_b[tlen - 1] - mr) / sr;
                        slab.tbr_price_div_5d = Some(zt - zr);
                    }
                }
            }
        }
    }
}

fn populate_h1_features(slab: &mut FeatureSlab, b: &mut BarSeriesBuf, schedule: TradFiSchedule) {
    let n = b.len;
    let last = n - 1;

    // H1 Returns [1, 4, 7, 21]
    const H1_LAGS: [usize; 4] = [1, 4, 7, 21];
    for (idx, &lag) in H1_LAGS.iter().enumerate() {
        if n > lag {
            slab.ret_h1[idx] = Some(b.log_close[last] - b.log_close[last - lag]);
        }
    }

    // DEMA H1 [8, 21]
    if n >= 8 {
        slab.dema_h1[0] = Some(compute_dema(
            &b.close[..n],
            8,
            &mut b.scratch_a[..n],
            &mut b.scratch_b[..n],
        ));
    }
    if n >= 21 {
        slab.dema_h1[1] = Some(compute_dema(
            &b.close[..n],
            21,
            &mut b.scratch_a[..n],
            &mut b.scratch_b[..n],
        ));
        let (m, s) = mean_std(&b.close[n - 21..n]);
        slab.sma_close_h1_21 = Some(m);
        slab.std_close_h1_21 = Some(s);
    }

    // Donchian H1 [14, 21] + prev-bar breach (bits 4/5)
    if n >= 14 {
        let (hi, lo) = high_low(&b.high[n - 14..n], &b.low[n - 14..n]);
        slab.don_h1_hi[0] = Some(hi);
        slab.don_h1_lo[0] = Some(lo);
        slab.atr_h1_14 = Some(mean(&b.tr[n - 14..n]));
    }
    if n >= 16 {
        let (p_hi, p_lo) = high_low(&b.high[n - 16..n - 2], &b.low[n - 16..n - 2]);
        if b.high[last - 1] > p_hi && b.close[last] < p_hi {
            slab.prev_bar_breach_mask |= 1 << 4;
        }
        if b.low[last - 1] < p_lo && b.close[last] > p_lo {
            slab.prev_bar_breach_mask |= 1 << 5;
        }
    }
    if n >= 21 {
        let (hi, lo) = high_low(&b.high[n - 21..n], &b.low[n - 21..n]);
        slab.don_h1_hi[1] = Some(hi);
        slab.don_h1_lo[1] = Some(lo);
    }

    // H1 GK20, ER [7, 14, 21], RSI [5, 14], FFD d=0.4 z21
    if n >= 20 {
        slab.gk_h1_20 = Some(sqrt(mean(&b.gk_var[n - 20..n])));
    }
    if n > 7 {
        slab.er_h1[0] = Some(efficiency_ratio(&b.close[..n], 7));
    }
    if n > 14 {
        slab.er_h1[1] = Some(efficiency_ratio(&b.close[..n], 14));
        slab.rsi_h1[1] = Some(compute_rsi(&b.close[..n], 14));
    }
    if n > 21 {
        slab.er_h1[2] = Some(efficiency_ratio(&b.close[..n], 21));
    }
    if n > 5 {
        slab.rsi_h1[0] = Some(compute_rsi(&b.close[..n], 5));
    }
    if n >= FFD_K + 21 {
        let ffd_len = compute_ffd_series(&b.log_close[..n], &FFD_W_04, &mut b.scratch_a);
        if ffd_len >= 21 {
            let (m, s) = mean_std(&b.scratch_a[ffd_len - 21..ffd_len]);
            if s > EPS {
                slab.ffd_h1_z21_d04 = Some((b.scratch_a[ffd_len - 1] - m) / s);
            }
        }
    }

    // H1 Volume ratio 21, 24h quote volume, session VWAP
    if n >= 21 {
        let sma21 = mean(&b.volume[n - 21..n]);
        if sma21 > EPS && b.volume[last] > 0.0 && b.count[last] > 0 {
            slab.vol_ratio_h1_21 = Some(b.volume[last] / sma21);
        }
    }
    let look24 = n.min(24);
    let mut qv24 = 0.0;
    let mut has_qv = false;
    for i in n - look24..n {
        if b.has_flow[i] {
            qv24 += b.quote_vol[i];
            has_qv = true;
        }
    }
    if has_qv {
        slab.quote_vol_24h = Some(qv24);
    }

    // Intraday ET session features from H1 bars (ORB 60m, open-drive, midday, power-hour, premarket,
    // weekend drift, London-NY overlap, Asia handoff, close-auction 5d, session VWAP)
    populate_h1_session_features(slab, b, schedule);

    // H1 TBR [1h, 4h, 12h, 24h], delta 4h-24h, div 12h
    if b.has_flow[..n].iter().any(|&f| f) {
        slab.has_order_flow_feed = true;
        // 1h TBR z over 24h
        populate_h1_tbr(slab, b);
    }

    // H1 DC trackers: idx 0 = 0.5%, idx 1 = 1.0%
    if n >= 10 {
        slab.dc_state[0] = compute_dc_state(&b.close[..n], 0.005);
        slab.dc_state[1] = compute_dc_state(&b.close[..n], 0.010);
    }
}

fn populate_h1_session_features(
    slab: &mut FeatureSlab,
    b: &BarSeriesBuf,
    schedule: TradFiSchedule,
) {
    let n = b.len;
    let last = n - 1;
    let cur_et_day = et_day_index(UtcMicros::from_micros(b.open_us[last]));

    let mut svwap_num = 0.0;
    let mut svwap_den = 0.0;
    let mut svwap_sq = 0.0;
    let mut svwap_cnt = 0u16;

    let mut orb60_hi: Option<f64> = None;
    let mut orb60_lo: Option<f64> = None;
    let mut open_drive_open: Option<f64> = None;
    let mut open_drive_close: Option<f64> = None;
    let mut midday_open: Option<f64> = None;
    let mut midday_close: Option<f64> = None;
    let mut premarket_open: Option<f64> = None;
    let mut premarket_close: Option<f64> = None;
    let mut london_ny_open: Option<f64> = None;
    let mut london_ny_close: Option<f64> = None;
    let mut asia_open: Option<f64> = None;
    let mut asia_close: Option<f64> = None;
    let mut rth_hi = f64::NEG_INFINITY;
    let mut rth_lo = f64::INFINITY;
    let mut ext_hi = f64::NEG_INFINITY;
    let mut ext_lo = f64::INFINITY;
    let mut close_auction_sum = 0.0;
    let mut close_auction_days = 0u16;
    let mut last_fri_close: Option<f64> = None;
    let mut reopen_open: Option<f64> = None;

    for i in 0..n {
        let ts = UtcMicros::from_micros(b.open_us[i]);
        let day = et_day_index(ts);
        let (dow, min) = et_dow_and_minute(ts);
        let h_start = min / 60;

        // Track last 5 days' 15:00-16:00 ET close-auction return
        if h_start == 15 && (1..=5).contains(&dow) && cur_et_day - day < 8 && b.open[i] > EPS {
            close_auction_sum += log(b.close[i] / b.open[i]);
            close_auction_days += 1;
        }

        // Track Friday close & post-weekend reopen
        if dow == 5
            && ((schedule == TradFiSchedule::UsEquityEtf && h_start == 15)
                || (schedule == TradFiSchedule::MetalsCommodities24x5 && h_start == 16))
        {
            last_fri_close = Some(b.close[i]);
            reopen_open = None;
        } else if last_fri_close.is_some()
            && reopen_open.is_none()
            && ((schedule == TradFiSchedule::UsEquityEtf && dow == 1 && h_start >= 9)
                || (schedule == TradFiSchedule::MetalsCommodities24x5 && dow == 0 && h_start >= 18))
        {
            reopen_open = Some(b.open[i]);
        }

        if day != cur_et_day {
            continue;
        }

        // Same ET day session stats
        if b.count[i] > 0 && b.volume[i] > 0.0 && (540..960).contains(&min) {
            let tp = (b.high[i] + b.low[i] + b.close[i]) / 3.0;
            svwap_num += tp * b.volume[i];
            svwap_den += b.volume[i];
            svwap_sq += tp * tp * b.volume[i];
            svwap_cnt += 1;
        }
        // ORB 60m (09:00-10:30 ET H1 bar covering open)
        if h_start == 9 {
            orb60_hi = Some(orb60_hi.map_or(b.high[i], |v| v.max(b.high[i])));
            orb60_lo = Some(orb60_lo.map_or(b.low[i], |v| v.min(b.low[i])));
            if open_drive_open.is_none() {
                open_drive_open = Some(b.open[i]);
            }
            open_drive_close = Some(b.close[i]);
        }
        if (11..14).contains(&h_start) {
            if midday_open.is_none() {
                midday_open = Some(b.open[i]);
            }
            midday_close = Some(b.close[i]);
        }
        if h_start == 15 {
            let r = b.high[i] - b.low[i];
            if r > EPS {
                slab.power_hour_clv = Some(2.0 * (b.close[i] - b.low[i]) / r - 1.0);
            }
        }
        if (8..=9).contains(&h_start) && min < 570 {
            if premarket_open.is_none() {
                premarket_open = Some(b.open[i]);
            }
            premarket_close = Some(b.close[i]);
        }
        if (8..12).contains(&h_start) {
            if london_ny_open.is_none() {
                london_ny_open = Some(b.open[i]);
            }
            london_ny_close = Some(b.close[i]);
        }
        if h_start < 8 {
            if asia_open.is_none() {
                asia_open = Some(b.open[i]);
            }
            asia_close = Some(b.close[i]);
        }
        if (540..960).contains(&min) {
            rth_hi = rth_hi.max(b.high[i]);
            rth_lo = rth_lo.min(b.low[i]);
        } else {
            ext_hi = ext_hi.max(b.high[i]);
            ext_lo = ext_lo.min(b.low[i]);
        }
    }

    if svwap_den > EPS && svwap_cnt >= 2 {
        let vwap = svwap_num / svwap_den;
        let var = (svwap_sq / svwap_den - vwap * vwap).max(0.0);
        let sd = sqrt(var);
        if sd > EPS {
            slab.vwap_dev_session = Some((b.close[last] - vwap) / sd);
        }
    }
    if let (Some(hi), Some(lo)) = (orb60_hi, orb60_lo) {
        slab.orb_hi[2] = Some(hi);
        slab.orb_lo[2] = Some(lo);
        if n >= 2 {
            if b.high[last - 1] > hi && b.close[last] < hi {
                slab.prev_bar_breach_mask |= 1 << 10;
            }
            if b.low[last - 1] < lo && b.close[last] > lo {
                slab.prev_bar_breach_mask |= 1 << 11;
            }
        }
    }
    if let (Some(o), Some(c)) = (open_drive_open, open_drive_close) {
        if o > EPS {
            slab.open_drive_ret = Some(log(c / o));
        }
    }
    if let (Some(o), Some(c)) = (midday_open, midday_close) {
        if o > EPS {
            slab.midday_ret = Some(log(c / o));
        }
    }
    if let (Some(o), Some(c)) = (premarket_open, premarket_close) {
        if o > EPS {
            slab.premarket_ret = Some(log(c / o));
        }
    }
    if let (Some(o), Some(c)) = (london_ny_open, london_ny_close) {
        if o > EPS {
            slab.london_ny_ret = Some(log(c / o));
        }
    }
    if let (Some(o), Some(c)) = (asia_open, asia_close) {
        if o > EPS {
            slab.asia_ret = Some(log(c / o));
        }
    }
    if rth_hi.is_finite() && rth_lo.is_finite() && ext_hi.is_finite() && ext_lo.is_finite() {
        let ext_r = ext_hi - ext_lo;
        if ext_r > EPS {
            slab.rth_vs_ext_range = Some((rth_hi - rth_lo) / ext_r);
        }
    }
    if close_auction_days >= 3 {
        slab.close_auction_cum_5d = Some(close_auction_sum);
    }
    if let (Some(fri_c), Some(re_o)) = (last_fri_close, reopen_open) {
        if fri_c > EPS {
            slab.weekend_perp_drift = Some(log(re_o / fri_c));
        }
    }
}

fn populate_h1_tbr(slab: &mut FeatureSlab, b: &mut BarSeriesBuf) {
    let n = b.len;
    // (window_hours, z_window, slot_idx)
    let configs: [(usize, usize, usize); 4] = [(1, 24, 0), (4, 24, 1), (12, 72, 2), (24, 168, 3)];
    let mut latest_tbr4: Option<f64> = None;
    let mut latest_tbr24: Option<f64> = None;
    let mut sd_tbr24_72: Option<f64> = None;

    for &(w, z_win, slot) in &configs {
        if n < w + z_win {
            continue;
        }
        let mut tlen = 0usize;
        for i in (w - 1)..n {
            if let Some(tbr) = window_tbr(b, i + 1 - w, i + 1) {
                b.scratch_a[tlen] = tbr;
                b.scratch_b[tlen] = if i >= w {
                    b.log_close[i] - b.log_close[i - w]
                } else {
                    0.0
                };
                tlen += 1;
            }
        }
        if tlen >= z_win {
            let (mt, st) = mean_std(&b.scratch_a[tlen - z_win..tlen]);
            let cur = b.scratch_a[tlen - 1];
            if st > EPS {
                let zt = (cur - mt) / st;
                slab.tbr_z[slot] = Some(zt);
                if slot == 2 {
                    let (mr, sr) = mean_std(&b.scratch_b[tlen - z_win..tlen]);
                    if sr > EPS {
                        let zr = (b.scratch_b[tlen - 1] - mr) / sr;
                        slab.tbr_price_div_12h = Some(zt - zr);
                    }
                }
            }
            if slot == 1 {
                latest_tbr4 = Some(cur);
            } else if slot == 3 {
                latest_tbr24 = Some(cur);
                if tlen >= 72 {
                    let (_, s72) = mean_std(&b.scratch_a[tlen - 72..tlen]);
                    sd_tbr24_72 = Some(s72);
                }
            }
        }
    }
    if let (Some(t4), Some(t24), Some(sd72)) = (latest_tbr4, latest_tbr24, sd_tbr24_72) {
        if sd72 > EPS {
            slab.tbr_delta_4h_24h = Some((t4 - t24) / sd72);
        }
    }
}

fn populate_h4_features(slab: &mut FeatureSlab, b: &mut BarSeriesBuf) {
    let n = b.len;
    let last = n - 1;
    if n > 6 {
        slab.ret_h4_6 = Some(b.log_close[last] - b.log_close[last - 6]);
    }
    if n >= 6 {
        slab.atr_h4[0] = Some(mean(&b.tr[n - 6..n]));
    }
    if n >= 12 {
        slab.dema_h4[0] = Some(compute_dema(
            &b.close[..n],
            12,
            &mut b.scratch_a[..n],
            &mut b.scratch_b[..n],
        ));
    }
    if n >= 14 {
        slab.ema_h4_14 = Some(compute_ema_series(&b.close[..n], 14, &mut b.scratch_a[..n]));
        slab.atr_h4[1] = Some(mean(&b.tr[n - 14..n]));
        let (hi, lo) = high_low(&b.high[n - 14..n], &b.low[n - 14..n]);
        slab.don_h4_hi_14 = Some(hi);
        slab.don_h4_lo_14 = Some(lo);
    }
    if n > 14 {
        slab.er_h4_14 = Some(efficiency_ratio(&b.close[..n], 14));
    }
    if n >= 36 {
        slab.dema_h4[1] = Some(compute_dema(
            &b.close[..n],
            36,
            &mut b.scratch_a[..n],
            &mut b.scratch_b[..n],
        ));
    }
    if n >= 42 {
        slab.atr_h4[2] = Some(mean(&b.tr[n - 42..n]));
    }
    if n > 7 {
        slab.rsi_h4_7 = Some(compute_rsi(&b.close[..n], 7));
    }
    // H4 Keltner 14±2ATR breach mask (bits 8/9)
    if let (Some(ema14), Some(atr14)) = (slab.ema_h4_14, slab.atr_h4[1]) {
        if n >= 2 {
            let upper = ema14 + 2.0 * atr14;
            let lower = ema14 - 2.0 * atr14;
            if b.high[last - 1] > upper && b.close[last] < upper {
                slab.prev_bar_breach_mask |= 1 << 8;
            }
            if b.low[last - 1] < lower && b.close[last] > lower {
                slab.prev_bar_breach_mask |= 1 << 9;
            }
        }
    }
    let rng = b.high[last] - b.low[last];
    if rng > EPS {
        let body_hi = b.open[last].max(b.close[last]);
        let body_lo = b.open[last].min(b.close[last]);
        slab.wick_h4_upper_ratio = Some((b.high[last] - body_hi) / rng);
        slab.wick_h4_lower_ratio = Some((body_lo - b.low[last]) / rng);
    }
}

fn populate_orb_from_m15(
    slab: &mut FeatureSlab,
    m15: &CausalWindow<'_, ResampledBar>,
    decision_ts: UtcMicros,
) -> Result<(), SignalError> {
    let cur_et_day = et_day_index(decision_ts);
    let mut hi15: Option<f64> = None;
    let mut lo15: Option<f64> = None;
    let mut hi30: Option<f64> = None;
    let mut lo30: Option<f64> = None;
    let mut hi60: Option<f64> = None;
    let mut lo60: Option<f64> = None;

    for view in m15.iter() {
        let bar = view.value();
        let ts = bar.open_time();
        if et_day_index(ts) != cur_et_day {
            continue;
        }
        let (_, min) = et_dow_and_minute(ts);
        let h = price_ticks_to_f64(bar.high().ticks())?;
        let l = price_ticks_to_f64(bar.low().ticks())?;
        if min == 570 {
            hi15 = Some(hi15.map_or(h, |v| v.max(h)));
            lo15 = Some(lo15.map_or(l, |v| v.min(l)));
        }
        if (570..600).contains(&min) {
            hi30 = Some(hi30.map_or(h, |v| v.max(h)));
            lo30 = Some(lo30.map_or(l, |v| v.min(l)));
        }
        if (570..630).contains(&min) {
            hi60 = Some(hi60.map_or(h, |v| v.max(h)));
            lo60 = Some(lo60.map_or(l, |v| v.min(l)));
        }
    }
    slab.orb_hi[0] = hi15;
    slab.orb_lo[0] = lo15;
    slab.orb_hi[1] = hi30;
    slab.orb_lo[1] = lo30;
    if hi60.is_some() && lo60.is_some() {
        slab.orb_hi[2] = hi60;
        slab.orb_lo[2] = lo60;
    }
    Ok(())
}

fn populate_funding_features(
    slab: &mut FeatureSlab,
    funding: &CausalWindow<'_, FundingRow>,
    buf: &mut FundingWorkBuf,
    decision_ts: UtcMicros,
) -> Result<(), SignalError> {
    if funding.is_empty() {
        return Ok(());
    }
    slab.has_funding_feed = true;
    buf.reg_len = 0;
    buf.active_len = 0;

    let decision_us = decision_ts.micros();
    let mut newest_regular_avail_us: Option<i64> = None;
    let mut newest_regular_cadence: Option<FundingCadence> = None;
    let mut prev_ft: Option<UtcMicros> = None;

    let skip = funding.len().saturating_sub(MAX_FUNDING);
    for view in funding.iter().skip(skip) {
        let row = view.value();
        let ft = row.funding_time();
        if let Some(prev) = prev_ft {
            if ft == prev {
                return Err(SignalError::DuplicateFunding);
            }
            if ft < prev {
                return Err(SignalError::Window(crate::output::WindowError::Unordered));
            }
        }
        prev_ft = Some(ft);

        let Some(cadence) = row.cadence() else {
            return Err(SignalError::FundingIntervalChange {
                funding_time: ft,
                interval_hours: row.interval_hours(),
            });
        };

        if matches!(cadence, FundingCadence::Hours1SpecialDividend) {
            let delta = decision_us
                .checked_sub(ft.micros())
                .ok_or(SignalError::Overflow)?;
            if (0..=SPECIAL_DIVIDEND_MASK_US).contains(&delta) {
                slab.has_special_dividend_funding = true;
                slab.funding_cadence = FundingCadence::Hours1SpecialDividend;
            }
            continue;
        }

        newest_regular_cadence = Some(cadence);
        newest_regular_avail_us = Some(view.available_ts().micros().micros());
        let ann = (row.rate().ticks() as f64 / 100_000_000.0)
            * f64::from(cadence.periods_per_day())
            * 365.0;
        if !ann.is_finite() {
            return Err(SignalError::InvalidFeature);
        }

        if buf.reg_len < MAX_FUNDING {
            buf.reg_ts[buf.reg_len] = ft.micros();
            buf.reg_ann[buf.reg_len] = ann;
            buf.reg_rate_ticks[buf.reg_len] = row.rate().ticks();
            buf.reg_len += 1;
        }
        if row.rate().ticks() != 0 && buf.active_len < MAX_FUNDING {
            buf.active_ann[buf.active_len] = ann;
            buf.active_len += 1;
        }
    }

    if !slab.has_special_dividend_funding {
        if let Some(c) = newest_regular_cadence {
            slab.funding_cadence = c;
        }
    }
    if let Some(avail_us) = newest_regular_avail_us {
        slab.fund_age_us = Some(
            decision_us
                .checked_sub(avail_us)
                .ok_or(SignalError::Overflow)?,
        );
    }

    // Time-windowed annualized regular funding means [24h, 72h, 7d, 14d, 30d]
    const HORIZONS_US: [i64; 5] = [
        24 * HOUR_US,
        72 * HOUR_US,
        7 * DAY_US,
        14 * DAY_US,
        30 * DAY_US,
    ];
    for (idx, &horizon) in HORIZONS_US.iter().enumerate() {
        let cutoff = decision_us - horizon;
        let mut sum = 0.0;
        let mut cnt = 0u32;
        for i in 0..buf.reg_len {
            if buf.reg_ts[i] >= cutoff {
                sum += buf.reg_ann[i];
                cnt += 1;
            }
        }
        if cnt > 0 {
            slab.fund_ann[idx] = Some(sum / f64::from(cnt));
        }
    }

    // Strict negative streak ignoring 0.00% plateaus
    let mut streak = 0u16;
    for i in (0..buf.reg_len).rev() {
        let r = buf.reg_rate_ticks[i];
        if r == 0 {
            continue;
        }
        if r < 0 {
            streak = streak.saturating_add(1);
        } else {
            break;
        }
    }
    slab.fund_strict_neg_streak = streak;

    // 7d non-zero density signed by mean of active 7d funding
    let cutoff_7d = decision_us - 7 * DAY_US;
    let mut reg_7d = 0u32;
    let mut act_7d = 0u32;
    let mut act_sum_7d = 0.0;
    for i in 0..buf.reg_len {
        if buf.reg_ts[i] >= cutoff_7d {
            reg_7d += 1;
            if buf.reg_rate_ticks[i] != 0 {
                act_7d += 1;
                act_sum_7d += buf.reg_ann[i];
            }
        }
    }
    if reg_7d > 0 {
        let density = f64::from(act_7d) / f64::from(reg_7d);
        let sign = if act_sum_7d > EPS {
            1.0
        } else if act_sum_7d < -EPS {
            -1.0
        } else {
            0.0
        };
        slab.fund_nonzero_density_7d = Some(density * sign);
    }

    // Active-only non-zero z-scores: M=15 (min 10), M=30 (min 15), M=60 (min 25)
    let alen = buf.active_len;
    slab.fund_active_count = u32::try_from(alen).unwrap_or(u32::MAX);
    let active_specs: [(usize, usize, usize); 3] = [(15, 10, 0), (30, 15, 1), (60, 25, 2)];
    for &(m_win, min_act, slot) in &active_specs {
        if alen >= min_act {
            let start = alen.saturating_sub(m_win);
            let slice = &buf.active_ann[start..alen];
            let (mu, sd) = mean_std(slice);
            if sd > EPS {
                slab.fund_active_z[slot] = Some((slice[slice.len() - 1] - mu) / sd);
            } else {
                slab.fund_active_z[slot] = Some(0.0);
            }
        }
    }
    if alen >= 15 {
        let start = alen.saturating_sub(30);
        let slice = &buf.active_ann[start..alen];
        let (mu, sd) = mean_std(slice);
        let mut ema3 = slice[0];
        let alpha = 0.5; // 2 / (3 + 1)
        for &v in &slice[1..] {
            ema3 = alpha * v + (1.0 - alpha) * ema3;
        }
        if sd > EPS {
            slab.fund_active_ema3_z30 = Some((ema3 - mu) / sd);
        } else {
            slab.fund_active_ema3_z30 = Some(0.0);
        }
    }
    if alen >= 25 {
        let start = alen.saturating_sub(60);
        slab.fund_active_pct_rank_60 = Some(percentile_rank(&buf.active_ann[start..alen]));
    }

    Ok(())
}

fn populate_basis_features(
    slab: &mut FeatureSlab,
    basis: &CausalWindow<'_, BasisRow>,
    buf: &mut BasisWorkBuf,
    decision_ts: UtcMicros,
) -> Result<(), SignalError> {
    if basis.is_empty() {
        return Ok(());
    }
    slab.has_basis_feed = true;
    buf.len = 0;

    let skip = basis.len().saturating_sub(MAX_BASIS);
    for view in basis.iter().skip(skip) {
        let row = view.value();
        let mark = price_ticks_to_f64(row.mark_price.ticks())?;
        let index = price_ticks_to_f64(row.index_price.ticks())?;
        let last = price_ticks_to_f64(row.last_price.ticks())?;
        let b_bps = ((mark - index) / index) * 10_000.0;
        let ml_bps = ((last - mark) / mark) * 10_000.0;
        if !b_bps.is_finite() || !ml_bps.is_finite() {
            return Err(SignalError::InvalidFeature);
        }
        let idx = buf.len;
        buf.ts[idx] = row.timestamp.micros();
        buf.basis_bps[idx] = b_bps;
        buf.mark_last_bps[idx] = ml_bps;
        if let Some(spot_p) = row.spot_price {
            let spot = price_ticks_to_f64(spot_p.ticks())?;
            let sp = ((last - spot) / spot) * 10_000.0;
            if sp.is_finite() {
                buf.spot_perp_bps[idx] = sp;
                buf.has_spot[idx] = true;
            } else {
                buf.spot_perp_bps[idx] = 0.0;
                buf.has_spot[idx] = false;
            }
        } else {
            buf.spot_perp_bps[idx] = 0.0;
            buf.has_spot[idx] = false;
        }
        buf.len += 1;
    }

    let n = buf.len;
    let last = n - 1;
    let now_us = decision_ts.micros();

    slab.basis_bps_1h = time_window_mean(&buf.ts[..n], &buf.basis_bps[..n], now_us - HOUR_US)
        .or(Some(buf.basis_bps[last]));
    slab.basis_bps_24h = time_window_mean(&buf.ts[..n], &buf.basis_bps[..n], now_us - 24 * HOUR_US);
    slab.basis_bps_72h = time_window_mean(&buf.ts[..n], &buf.basis_bps[..n], now_us - 72 * HOUR_US);
    let b4h = time_window_mean(&buf.ts[..n], &buf.basis_bps[..n], now_us - 4 * HOUR_US);
    let b7d = time_window_mean(&buf.ts[..n], &buf.basis_bps[..n], now_us - 7 * DAY_US);

    slab.mark_last_div_bps = Some(buf.mark_last_bps[last]);

    // 7d, 14d, 30d basis z-scores
    if let Some((m7, s7)) =
        time_window_mean_std(&buf.ts[..n], &buf.basis_bps[..n], now_us - 7 * DAY_US, 12)
    {
        slab.basis_sd_7d_bps = Some(s7);
        if let Some(b1) = slab.basis_bps_1h {
            if s7 > EPS {
                slab.basis_z[0] = Some((b1 - m7) / s7);
                if let Some(b24) = slab.basis_bps_24h {
                    slab.basis_impulse_1h_24h = Some((b1 - b24) / s7);
                }
            }
        }
    }
    if let Some((m14, s14)) =
        time_window_mean_std(&buf.ts[..n], &buf.basis_bps[..n], now_us - 14 * DAY_US, 24)
    {
        if let Some(b4) = b4h {
            if s14 > EPS {
                slab.basis_z[1] = Some((b4 - m14) / s14);
                if let Some(b7) = b7d {
                    slab.basis_impulse_4h_7d = Some((b4 - b7) / s14);
                }
            }
        }
    }
    if let Some((m30, s30)) =
        time_window_mean_std(&buf.ts[..n], &buf.basis_bps[..n], now_us - 30 * DAY_US, 24)
    {
        if let Some(b24) = slab.basis_bps_24h {
            if s30 > EPS {
                slab.basis_z[2] = Some((b24 - m30) / s30);
            }
        }
    }

    // mark_last_div_z24
    if let Some((mml, sml)) = time_window_mean_std(
        &buf.ts[..n],
        &buf.mark_last_bps[..n],
        now_us - 24 * HOUR_US,
        6,
    ) {
        if sml > EPS {
            slab.mark_last_div_z24 = Some((buf.mark_last_bps[last] - mml) / sml);
        }
    }

    // Premium EMA6 vs EMA24
    if n >= 24 {
        let mut ema6 = buf.basis_bps[0];
        let mut ema24 = buf.basis_bps[0];
        let a6 = 2.0 / 7.0;
        let a24 = 2.0 / 25.0;
        for i in 1..n {
            ema6 = a6 * buf.basis_bps[i] + (1.0 - a6) * ema6;
            ema24 = a24 * buf.basis_bps[i] + (1.0 - a24) * ema24;
        }
        let sd = slab.basis_sd_7d_bps.unwrap_or(10.0).max(5.0);
        slab.premium_ema_cross_6_24 = Some((ema6 - ema24) / sd);
    }

    // Spot-perp basis z24 (only when spot_price present)
    let cutoff_24 = now_us - 24 * HOUR_US;
    let mut sp_sum = 0.0;
    let mut sp_sq = 0.0;
    let mut sp_cnt = 0u32;
    let mut sp_last: Option<f64> = None;
    for i in 0..n {
        if buf.ts[i] >= cutoff_24 && buf.has_spot[i] {
            let v = buf.spot_perp_bps[i];
            sp_sum += v;
            sp_sq += v * v;
            sp_cnt += 1;
            sp_last = Some(v);
        }
    }
    if sp_cnt >= 6 {
        if let Some(cur) = sp_last {
            let cnt_f = f64::from(sp_cnt);
            let m = sp_sum / cnt_f;
            let sd = sqrt((sp_sq / cnt_f - m * m).max(0.0));
            if sd > EPS {
                slab.spot_perp_basis_z24 = Some((cur - m) / sd);
            }
        }
    }

    Ok(())
}

fn populate_cross_asset_features(
    slab: &mut FeatureSlab,
    frame: &CausalFrame<'_>,
    d1: &BarSeriesBuf,
    h1: &BarSeriesBuf,
    bench_buf: &mut BarSeriesBuf,
) -> Result<(), SignalError> {
    if let Some(cw) = frame.cross_asset() {
        if let Some(view) = cw.last() {
            let snap = view.value();
            for i in 0..6 {
                slab.beta_resid_bench[i] =
                    snap.beta_resid_bench_ticks[i].map(|t| (t as f64) / 100_000_000.0);
            }
            for i in 0..2 {
                slab.beta_resid_qqq[i] =
                    snap.beta_resid_qqq_ticks[i].map(|t| (t as f64) / 100_000_000.0);
            }
            slab.beta_resid_bench_h1_21 = snap
                .beta_resid_bench_h1_21_ticks
                .map(|t| (t as f64) / 100_000_000.0);
            slab.beta_resid_btc_5d = snap
                .beta_resid_btc_5d_ticks
                .map(|t| (t as f64) / 100_000_000.0);
            for i in 0..8 {
                slab.pair_spread_z[i] =
                    snap.pair_spread_z_ticks[i].map(|t| (t as f64) / 100_000_000.0);
            }
            for i in 0..9 {
                slab.xsec_rank[i] = snap.xsec_rank_ticks[i].map(|t| (t as f64) / 100_000_000.0);
            }
            slab.cluster_breadth = snap.cluster_breadth;
            slab.cluster_dispersion_ratio =
                Some(f64::from(snap.cluster_dispersion_ratio_bps) / 10_000.0);
            slab.crypto_proxy_active_share_bps = snap.crypto_proxy_active_share_bps;
        }
    }

    // Fallback: compute rolling OLS beta residuals directly from causal benchmark windows if absent.
    if let Some(bw) = frame.benchmark_d1() {
        if d1.len >= 61 && slab.beta_resid_bench.iter().any(Option::is_none) {
            bench_buf.load(bw)?;
            const LAGS: [(usize, usize, usize); 6] = [
                (60, 1, 0),
                (60, 3, 1),
                (60, 5, 2),
                (60, 10, 3),
                (60, 20, 4),
                (120, 60, 5),
            ];
            for &(beta_w, lag, idx) in &LAGS {
                if slab.beta_resid_bench[idx].is_none() {
                    slab.beta_resid_bench[idx] = ols_beta_residual(d1, bench_buf, beta_w, lag);
                }
            }
        }
    }
    if let Some(qw) = frame.qqq_d1() {
        if d1.len >= 61 && (slab.beta_resid_qqq[0].is_none() || slab.beta_resid_qqq[1].is_none()) {
            bench_buf.load(qw)?;
            if slab.beta_resid_qqq[0].is_none() {
                slab.beta_resid_qqq[0] = ols_beta_residual(d1, bench_buf, 60, 3);
            }
            if slab.beta_resid_qqq[1].is_none() {
                slab.beta_resid_qqq[1] = ols_beta_residual(d1, bench_buf, 60, 20);
            }
        }
    }
    if let Some(btcw) = frame.btc_d1() {
        if d1.len >= 61 && slab.beta_resid_btc_5d.is_none() {
            bench_buf.load(btcw)?;
            slab.beta_resid_btc_5d = ols_beta_residual(d1, bench_buf, 60, 5);
        }
    }
    if let Some(bh1) = frame.benchmark_h1() {
        if h1.len >= 141 && slab.beta_resid_bench_h1_21.is_none() {
            bench_buf.load(bh1)?;
            slab.beta_resid_bench_h1_21 = ols_beta_residual(h1, bench_buf, 140, 21);
        }
    }
    Ok(())
}

fn ols_beta_residual(
    asset: &BarSeriesBuf,
    bench: &BarSeriesBuf,
    beta_w: usize,
    lag: usize,
) -> Option<f64> {
    let min_len = asset.len.min(bench.len);
    if min_len <= beta_w.max(lag) {
        return None;
    }
    let a_end = asset.len;
    let b_end = bench.len;
    let mut sx = 0.0;
    let mut sy = 0.0;
    for k in 0..beta_w {
        sx += bench.ret1[b_end - beta_w + k];
        sy += asset.ret1[a_end - beta_w + k];
    }
    let wf = f64::from(u16::try_from(beta_w).ok()?);
    let mx = sx / wf;
    let my = sy / wf;
    let mut cov = 0.0;
    let mut var_x = 0.0;
    for k in 0..beta_w {
        let dx = bench.ret1[b_end - beta_w + k] - mx;
        let dy = asset.ret1[a_end - beta_w + k] - my;
        cov += dx * dy;
        var_x += dx * dx;
    }
    if var_x <= EPS {
        return None;
    }
    let beta = cov / var_x;
    let mut res_var = 0.0;
    for k in 0..beta_w {
        let dx = bench.ret1[b_end - beta_w + k] - mx;
        let dy = asset.ret1[a_end - beta_w + k] - my;
        let e = dy - beta * dx;
        res_var += e * e;
    }
    let sigma_1 = sqrt(res_var / wf);
    if sigma_1 <= EPS {
        return None;
    }
    let r_a = asset.log_close[a_end - 1] - asset.log_close[a_end - 1 - lag];
    let r_b = bench.log_close[b_end - 1] - bench.log_close[b_end - 1 - lag];
    let lag_f = f64::from(u16::try_from(lag).ok()?);
    let resid = r_a - beta * r_b;
    let z = resid / (sigma_1 * sqrt(lag_f));
    if z.is_finite() {
        Some(z)
    } else {
        None
    }
}

fn compute_dc_state(closes: &[f64], theta: f64) -> Option<DcState> {
    if closes.len() < 3 || !theta.is_finite() || theta <= EPS {
        return None;
    }
    let mut dir: i8 = 0;
    let mut extreme = closes[0];
    let mut confirm = closes[0];
    let mut confirm_idx = 0usize;
    let mut prev_confirm = closes[0];
    let mut tmv_ring = [0.0_f64; 6];
    let mut tmv_dir = [0_i8; 6];
    let mut tmv_pos = 0usize;
    let mut tmv_count = 0usize;

    for (i, &c) in closes.iter().enumerate().skip(1) {
        if dir == 0 {
            if (c - extreme) / extreme >= theta {
                dir = 1;
                prev_confirm = extreme;
                confirm = c;
                extreme = c;
                confirm_idx = i;
            } else if (extreme - c) / extreme >= theta {
                dir = -1;
                prev_confirm = extreme;
                confirm = c;
                extreme = c;
                confirm_idx = i;
            }
        } else if dir == 1 {
            if c > extreme {
                extreme = c;
            } else if (extreme - c) / extreme >= theta {
                let tmv = fabs(extreme - prev_confirm) / (prev_confirm * theta);
                tmv_ring[tmv_pos] = if tmv.is_finite() { tmv } else { 0.0 };
                tmv_dir[tmv_pos] = 1;
                tmv_pos = (tmv_pos + 1) % 6;
                tmv_count = (tmv_count + 1).min(6);
                dir = -1;
                prev_confirm = extreme;
                confirm = c;
                extreme = c;
                confirm_idx = i;
            }
        } else if c < extreme {
            extreme = c;
        } else if (c - extreme) / extreme >= theta {
            let tmv = fabs(extreme - prev_confirm) / (prev_confirm * theta);
            tmv_ring[tmv_pos] = if tmv.is_finite() { tmv } else { 0.0 };
            tmv_dir[tmv_pos] = -1;
            tmv_pos = (tmv_pos + 1) % 6;
            tmv_count = (tmv_count + 1).min(6);
            dir = 1;
            prev_confirm = extreme;
            confirm = c;
            extreme = c;
            confirm_idx = i;
        }
    }

    if dir == 0 {
        return None;
    }
    let last_idx = closes.len() - 1;
    let last_c = closes[last_idx];
    let bars_since = u32::try_from(last_idx - confirm_idx).unwrap_or(u32::MAX);
    let raw_os = if dir == 1 {
        (last_c - confirm) / (confirm * theta)
    } else {
        (confirm - last_c) / (confirm * theta)
    };
    let overshoot_ratio = if raw_os.is_finite() && raw_os > 0.0 {
        raw_os
    } else {
        0.0
    };
    let speed = f64::from(dir) * (overshoot_ratio + 1.0) / (f64::from(bars_since) + 1.0);
    let mut up_tmv = 0.0;
    let mut dn_tmv = 0.0;
    for k in 0..tmv_count {
        if tmv_dir[k] > 0 {
            up_tmv += tmv_ring[k];
        } else if tmv_dir[k] < 0 {
            dn_tmv += tmv_ring[k];
        }
    }
    let tmv_asym = if up_tmv + dn_tmv > EPS {
        (up_tmv - dn_tmv) / (up_tmv + dn_tmv)
    } else {
        0.0
    };
    Some(DcState {
        dir,
        bars_since_confirm: bars_since,
        overshoot_ratio,
        speed,
        tmv_asym,
    })
}

fn detect_session_aware_gap(
    window: &CausalWindow<'_, ResampledBar>,
    interval: BarInterval,
    schedule: TradFiSchedule,
) -> bool {
    let step = interval.micros();
    let mut prev_open: Option<i64> = None;
    for view in window.iter() {
        let open = view.value().open_time().micros();
        if let Some(prev) = prev_open {
            let diff = open - prev;
            if diff > step {
                match interval {
                    BarInterval::D1 => {
                        // Weekends (Fri->Mon = 3d) and 3-day holiday weekends (4d) are expected closures.
                        if diff > 4 * DAY_US {
                            return true;
                        }
                    }
                    _ => {
                        // Check if any missing slot fell inside RthLiquid.
                        let mut probe = prev + step;
                        let max_checks = 96usize;
                        let mut checks = 0usize;
                        while probe < open && checks < max_checks {
                            let sess = classify_tradfi_session_with_events(
                                UtcMicros::from_micros(probe),
                                schedule,
                                &[],
                            );
                            if matches!(sess, TradFiSession::RthLiquid) {
                                return true;
                            }
                            probe += step;
                            checks += 1;
                        }
                        if probe < open {
                            return true;
                        }
                    }
                }
            }
        }
        prev_open = Some(open);
    }
    false
}

fn et_day_index(ts: UtcMicros) -> i64 {
    let utc_secs = ts.micros().div_euclid(MICROS_PER_SEC);
    let et_secs = utc_secs + us_eastern_offset_secs(ts);
    et_secs.div_euclid(SECS_PER_DAY)
}

fn et_dow_and_minute(ts: UtcMicros) -> (u8, u16) {
    let utc_secs = ts.micros().div_euclid(MICROS_PER_SEC);
    let et_secs = utc_secs + us_eastern_offset_secs(ts);
    let et_days = et_secs.div_euclid(SECS_PER_DAY);
    let sec_of_day = et_secs.rem_euclid(SECS_PER_DAY);
    let min_of_day = sec_of_day / SECS_PER_MINUTE;
    let dow = (et_days + 4).rem_euclid(7);
    (
        u8::try_from(dow).unwrap_or(0),
        u16::try_from(min_of_day).unwrap_or(0),
    )
}

fn is_post_reopen(schedule: TradFiSchedule, dow: u8, et_minute: u16) -> bool {
    match schedule {
        TradFiSchedule::UsEquityEtf => dow == 1 && (570..720).contains(&et_minute),
        TradFiSchedule::MetalsCommodities24x5 => {
            (dow == 0 && (1_080..1_320).contains(&et_minute)) || (dow == 1 && et_minute < 180)
        }
    }
}

fn price_ticks_to_f64(ticks: i64) -> Result<f64, SignalError> {
    if ticks <= 0 || ticks > MAX_EXACT_PRICE_TICKS {
        return Err(SignalError::InvalidFeature);
    }
    Ok(ticks as f64)
}

fn mean(xs: &[f64]) -> f64 {
    if xs.is_empty() {
        return 0.0;
    }
    let mut sum = 0.0;
    for &x in xs {
        sum += x;
    }
    sum / (xs.len() as f64)
}

fn mean_std(xs: &[f64]) -> (f64, f64) {
    if xs.is_empty() {
        return (0.0, 0.0);
    }
    let m = mean(xs);
    let mut sq = 0.0;
    for &x in xs {
        let d = x - m;
        sq += d * d;
    }
    (m, sqrt(sq / (xs.len() as f64)))
}

fn high_low(highs: &[f64], lows: &[f64]) -> (f64, f64) {
    let mut hi = f64::NEG_INFINITY;
    let mut lo = f64::INFINITY;
    for (&h, &l) in highs.iter().zip(lows.iter()) {
        if h > hi {
            hi = h;
        }
        if l < lo {
            lo = l;
        }
    }
    (hi, lo)
}

fn compute_ema_series(src: &[f64], period: usize, out: &mut [f64]) -> f64 {
    let alpha = 2.0 / ((period as f64) + 1.0);
    let mut v = src[0];
    out[0] = v;
    for i in 1..src.len() {
        v = alpha * src[i] + (1.0 - alpha) * v;
        out[i] = v;
    }
    v
}

fn compute_dema(src: &[f64], period: usize, e1: &mut [f64], e2: &mut [f64]) -> f64 {
    let v1 = compute_ema_series(src, period, e1);
    let v2 = compute_ema_series(e1, period, e2);
    2.0 * v1 - v2
}

fn compute_ffd_series(
    log_closes: &[f64],
    weights: &[f64; FFD_K],
    out: &mut [f64; MAX_BARS],
) -> usize {
    if log_closes.len() < FFD_K {
        return 0;
    }
    let mut len = 0usize;
    for t in (FFD_K - 1)..log_closes.len() {
        let mut acc = 0.0;
        for (k, &wk) in weights.iter().enumerate() {
            acc += wk * log_closes[t - k];
        }
        out[len] = acc;
        len += 1;
    }
    len
}

fn efficiency_ratio(closes: &[f64], period: usize) -> f64 {
    let last = closes.len() - 1;
    let disp = fabs(closes[last] - closes[last - period]);
    let mut path = 0.0;
    for i in (last - period + 1)..=last {
        path += fabs(closes[i] - closes[i - 1]);
    }
    if path > EPS {
        (disp / path).clamp(0.0, 1.0)
    } else {
        0.0
    }
}

fn compute_rsi(closes: &[f64], period: usize) -> f64 {
    let n = closes.len();
    let start = n - period;
    let mut gains = 0.0;
    let mut losses = 0.0;
    for i in start..n {
        let diff = closes[i] - closes[i - 1];
        if diff > 0.0 {
            gains += diff;
        } else if diff < 0.0 {
            losses += -diff;
        }
    }
    if losses <= EPS && gains <= EPS {
        50.0
    } else if losses <= EPS {
        100.0
    } else {
        let rs = gains / losses;
        100.0 - 100.0 / (1.0 + rs)
    }
}

fn percentile_rank(xs: &[f64]) -> f64 {
    if xs.len() <= 1 {
        return 0.5;
    }
    let cur = xs[xs.len() - 1];
    let mut less = 0u32;
    let mut equal = 0u32;
    for &x in &xs[..xs.len() - 1] {
        if x < cur {
            less += 1;
        } else if fabs(x - cur) <= EPS {
            equal += 1;
        }
    }
    (f64::from(less) + 0.5 * f64::from(equal)) / ((xs.len() - 1) as f64)
}

fn gap_and_rth_sums(b: &BarSeriesBuf, n: usize, days: usize) -> (f64, f64) {
    let mut gap_sum = 0.0;
    let mut rth_sum = 0.0;
    for i in (n - days)..n {
        let g = log(b.open[i] / b.close[i - 1]);
        let r = log(b.close[i] / b.open[i]);
        if g.is_finite() {
            gap_sum += g;
        }
        if r.is_finite() {
            rth_sum += r;
        }
    }
    (gap_sum, rth_sum - gap_sum)
}

fn rolling_vwap(b: &BarSeriesBuf, start: usize, end: usize) -> Option<f64> {
    let mut num = 0.0;
    let mut den = 0.0;
    for i in start..end {
        if b.volume[i] > 0.0 && b.count[i] > 0 {
            let tp = (b.high[i] + b.low[i] + b.close[i]) / 3.0;
            num += tp * b.volume[i];
            den += b.volume[i];
        }
    }
    if den > EPS {
        Some(num / den)
    } else {
        None
    }
}

fn window_tbr(b: &BarSeriesBuf, start: usize, end: usize) -> Option<f64> {
    let mut qv = 0.0;
    let mut tb = 0.0;
    for i in start..end {
        if b.has_flow[i] && b.count[i] > 0 && b.quote_vol[i] > 0.0 {
            qv += b.quote_vol[i];
            tb += b.taker_buy_qv[i];
        }
    }
    if qv > EPS {
        Some(tb / qv - 0.5)
    } else {
        None
    }
}

fn time_window_mean(ts: &[i64], vals: &[f64], cutoff_us: i64) -> Option<f64> {
    let mut sum = 0.0;
    let mut cnt = 0u32;
    for (&t, &v) in ts.iter().zip(vals.iter()) {
        if t >= cutoff_us {
            sum += v;
            cnt += 1;
        }
    }
    if cnt > 0 {
        Some(sum / f64::from(cnt))
    } else {
        None
    }
}

fn time_window_mean_std(
    ts: &[i64],
    vals: &[f64],
    cutoff_us: i64,
    min_count: u32,
) -> Option<(f64, f64)> {
    let mut sum = 0.0;
    let mut cnt = 0u32;
    for (&t, &v) in ts.iter().zip(vals.iter()) {
        if t >= cutoff_us {
            sum += v;
            cnt += 1;
        }
    }
    if cnt < min_count {
        return None;
    }
    let m = sum / f64::from(cnt);
    let mut sq = 0.0;
    for (&t, &v) in ts.iter().zip(vals.iter()) {
        if t >= cutoff_us {
            let d = v - m;
            sq += d * d;
        }
    }
    Some((m, sqrt(sq / f64::from(cnt))))
}
