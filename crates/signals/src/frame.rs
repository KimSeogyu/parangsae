//! Multi-stream single-`DecisionTime` causal frame and incremental sliding causal feed.
//!
//! [`CausalFrame`] enforces once at construction that every attached [`CausalWindow`]
//! shares the exact same [`DecisionTime`]. Every time-varying market input (bars,
//! funding, basis, cross-asset snapshots, and benchmark bars) enters strictly through
//! [`CausalWindow`] built via [`Observation::causal_at`].

use std::collections::VecDeque;
use std::num::NonZeroUsize;

use parangsae_core::{
    AvailableTs, BarInterval, DecisionTime, EventTs, FundingCadence, Observation, Price,
    ReceivedTs, ResampledBar, SpecialDividendWindowSpan, Timestamps, TradFiSchedule, UtcMicros,
};

use crate::funding::FundingRow;
use crate::output::{SignalError, WindowError};
use crate::window::CausalWindow;

/// Economic cluster classification for a Binance TradFi or Yahoo RTH instrument.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub enum AssetCluster {
    UsEquityBeta,
    CryptoProxyEquity,
    PreciousMetals,
    Energy,
    BroadIndex,
    LeveragedEtf,
}

impl AssetCluster {
    pub const fn default_schedule(self) -> TradFiSchedule {
        match self {
            Self::PreciousMetals | Self::Energy => TradFiSchedule::MetalsCommodities24x5,
            Self::UsEquityBeta
            | Self::CryptoProxyEquity
            | Self::BroadIndex
            | Self::LeveragedEtf => TradFiSchedule::UsEquityEtf,
        }
    }

    pub const fn is_metals_or_energy(self) -> bool {
        matches!(self, Self::PreciousMetals | Self::Energy)
    }

    pub const fn is_equity_or_index(self) -> bool {
        matches!(
            self,
            Self::UsEquityBeta | Self::CryptoProxyEquity | Self::BroadIndex | Self::LeveragedEtf
        )
    }
}

/// Canonical relative-value pair identifier for Family 2B (`SignalId(64)..=SignalId(71)`).
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub enum PairId {
    XagXau,
    ClBz,
    NgCl,
    XptXau,
    QqqSpy,
}

impl PairId {
    pub const fn index(self) -> usize {
        match self {
            Self::XagXau => 0,
            Self::ClBz => 1,
            Self::NgCl => 2,
            Self::XptXau => 3,
            Self::QqqSpy => 4,
        }
    }
}

/// Static instrument metadata (non-time-varying contract attributes).
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct InstrumentMeta {
    pub asset_cluster: AssetCluster,
    pub schedule: TradFiSchedule,
    pub default_funding_cadence: FundingCadence,
    pub is_perp: bool,
    pub has_spot_pair: bool,
    /// Per-[`PairId`] leg sign (`+1` = leg A, `-1` = leg B, `0` = not part of pair).
    pub pair_leg_sign: [i8; 5],
}

impl InstrumentMeta {
    pub const fn new(
        asset_cluster: AssetCluster,
        schedule: TradFiSchedule,
        default_funding_cadence: FundingCadence,
        is_perp: bool,
        has_spot_pair: bool,
    ) -> Self {
        Self {
            asset_cluster,
            schedule,
            default_funding_cadence,
            is_perp,
            has_spot_pair,
            pair_leg_sign: [0; 5],
        }
    }

    pub const fn us_equity_perp() -> Self {
        Self::new(
            AssetCluster::UsEquityBeta,
            TradFiSchedule::UsEquityEtf,
            FundingCadence::Hours8,
            true,
            false,
        )
    }

    pub const fn crypto_proxy_perp() -> Self {
        Self::new(
            AssetCluster::CryptoProxyEquity,
            TradFiSchedule::UsEquityEtf,
            FundingCadence::Hours8,
            true,
            false,
        )
    }

    pub const fn us_equity_yahoo() -> Self {
        Self::new(
            AssetCluster::UsEquityBeta,
            TradFiSchedule::UsEquityEtf,
            FundingCadence::Hours8,
            false,
            false,
        )
    }

    pub const fn metals_perp() -> Self {
        Self::new(
            AssetCluster::PreciousMetals,
            TradFiSchedule::MetalsCommodities24x5,
            FundingCadence::Hours4,
            true,
            false,
        )
    }

    pub const fn energy_perp() -> Self {
        Self::new(
            AssetCluster::Energy,
            TradFiSchedule::MetalsCommodities24x5,
            FundingCadence::Hours4,
            true,
            false,
        )
    }

    pub const fn broad_index(is_perp: bool) -> Self {
        Self::new(
            AssetCluster::BroadIndex,
            TradFiSchedule::UsEquityEtf,
            FundingCadence::Hours8,
            is_perp,
            false,
        )
    }

    pub const fn leveraged_etf() -> Self {
        Self::new(
            AssetCluster::LeveragedEtf,
            TradFiSchedule::UsEquityEtf,
            FundingCadence::Hours8,
            true,
            false,
        )
    }

    pub const fn with_spot_pair(mut self, has_spot_pair: bool) -> Self {
        self.has_spot_pair = has_spot_pair;
        self
    }

    pub const fn with_pair_leg(mut self, pair: PairId, sign: i8) -> Self {
        self.pair_leg_sign[pair.index()] = sign;
        self
    }
}

/// One mark/index/last/spot basis observation for perpetual contracts.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct BasisRow {
    pub timestamp: UtcMicros,
    pub mark_price: Price,
    pub index_price: Price,
    pub last_price: Price,
    pub spot_price: Option<Price>,
}

impl BasisRow {
    pub const fn new(
        timestamp: UtcMicros,
        mark_price: Price,
        index_price: Price,
        last_price: Price,
        spot_price: Option<Price>,
    ) -> Self {
        Self {
            timestamp,
            mark_price,
            index_price,
            last_price,
            spot_price,
        }
    }
}

/// Wrap a [`BasisRow`] in a causal [`Observation`] with explicit availability timestamp.
pub fn basis_observation(
    row: BasisRow,
    available_ts: AvailableTs,
    received_ts: ReceivedTs,
) -> Observation<BasisRow> {
    Observation::new(
        Timestamps {
            event_ts: EventTs::from_micros(row.timestamp),
            available_ts,
            received_ts,
        },
        row,
    )
}

/// Pure fixed-point cross-asset snapshot admitted strictly through [`CausalWindow`].
///
/// All continuous scores are encoded at `10^8` fixed-point ticks (`100_000_000` = `1.0`)
/// so no floating-point values cross the frame boundary.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct CrossAssetSnapshot {
    /// Standardized OLS beta residuals vs primary benchmark: `[1d, 3d, 5d, 10d, 20d, 60d]` in `1e8` ticks.
    pub beta_resid_bench_ticks: [Option<i64>; 6],
    /// Standardized OLS beta residuals vs QQQ: `[3d, 20d]` in `1e8` ticks.
    pub beta_resid_qqq_ticks: [Option<i64>; 2],
    /// Standardized H1 21-bar beta residual vs benchmark in `1e8` ticks.
    pub beta_resid_bench_h1_21_ticks: Option<i64>,
    /// Standardized 5d beta residual vs BTC (for `CryptoProxyEquity`) in `1e8` ticks.
    pub beta_resid_btc_5d_ticks: Option<i64>,
    /// Pre-signed pair spread z-scores (`+` leg A / `-` leg B) in `1e8` ticks for IDs `64..=71`:
    /// `[xag_xau_mr20, xag_xau_mr60, xag_xau_mom20, cl_bz_mr10, cl_bz_mr30, ng_cl_mr20, xpt_xau_mr30, qqq_spy_mom20]`.
    pub pair_spread_z_ticks: [Option<i64>; 8],
    /// Cluster-demeaned cross-sectional ranks in `[-100_000_000, +100_000_000]`:
    /// `[mom5, mom20, mom60, mom20_ex5, rev1, rev3, er_mom20, lowvol20, fund72h]`.
    pub xsec_rank_ticks: [Option<i64>; 9],
    /// Active instrument count in the symbol's cluster (`>= 4` required for cross-sectional ranks).
    pub cluster_breadth: u16,
    /// Active cross-sectional dispersion divided by 60d median in bps (`10_000` = `1.0x`, `> 40_000` = `4.0x`).
    pub cluster_dispersion_ratio_bps: u32,
    /// Aggregate active share of `CryptoProxyEquity` names in bps (`0..=10_000`; `> 2_500` triggers cap dampen).
    pub crypto_proxy_active_share_bps: u16,
}

impl CrossAssetSnapshot {
    pub const fn empty() -> Self {
        Self {
            beta_resid_bench_ticks: [None; 6],
            beta_resid_qqq_ticks: [None; 2],
            beta_resid_bench_h1_21_ticks: None,
            beta_resid_btc_5d_ticks: None,
            pair_spread_z_ticks: [None; 8],
            xsec_rank_ticks: [None; 9],
            cluster_breadth: 0,
            cluster_dispersion_ratio_bps: 10_000,
            crypto_proxy_active_share_bps: 0,
        }
    }
}

/// Incremental sliding causal feed helper avoiding `O(N)` full-history rescans per bar.
///
/// Caller feeds sorted observations incrementally (either via [`Self::push`] or
/// [`Self::advance_from_slice`]) and extracts a [`CausalWindow`] strictly through
/// [`Observation::causal_at`].
#[derive(Clone, Debug)]
pub struct CausalFeed<T> {
    cap: NonZeroUsize,
    rows: VecDeque<Observation<T>>,
    cursor: usize,
    last_avail: Option<AvailableTs>,
}

impl<T> CausalFeed<T> {
    pub fn new(cap: NonZeroUsize) -> Self {
        Self {
            cap,
            rows: VecDeque::with_capacity(cap.get()),
            cursor: 0,
            last_avail: None,
        }
    }

    pub const fn cap(&self) -> NonZeroUsize {
        self.cap
    }

    pub fn len(&self) -> usize {
        self.rows.len()
    }

    pub fn is_empty(&self) -> bool {
        self.rows.is_empty()
    }

    pub const fn cursor(&self) -> usize {
        self.cursor
    }

    pub fn clear(&mut self) {
        self.rows.clear();
        self.cursor = 0;
        self.last_avail = None;
    }

    /// Push one observation in non-decreasing `available_ts` order.
    pub fn push(&mut self, obs: Observation<T>) -> Result<(), WindowError> {
        let avail = obs.timestamps().available_ts;
        if let Some(prev) = self.last_avail {
            if avail < prev {
                return Err(WindowError::Unordered);
            }
        }
        self.last_avail = Some(avail);
        if self.rows.len() == self.cap.get() {
            self.rows.pop_front();
        }
        self.rows.push_back(obs);
        Ok(())
    }

    /// Advance `cursor` through a sorted slice `all_rows`, admitting only observations
    /// whose `available_ts <= decision`, keeping at most `cap` newest rows.
    pub fn advance_from_slice(
        &mut self,
        all_rows: &[Observation<T>],
        decision: DecisionTime,
    ) -> Result<usize, WindowError>
    where
        T: Clone,
    {
        let mut pushed = 0usize;
        while self.cursor < all_rows.len() {
            let obs = &all_rows[self.cursor];
            if obs.timestamps().available_ts.micros() > decision.micros() {
                break;
            }
            self.push(obs.clone())?;
            self.cursor += 1;
            pushed += 1;
        }
        Ok(pushed)
    }

    /// Materialize a fresh [`CausalWindow`] at `decision` strictly via `Observation::causal_at`.
    pub fn window_at(&self, decision: DecisionTime) -> Result<CausalWindow<'_, T>, WindowError> {
        let views = self.rows.iter().filter_map(|row| row.causal_at(decision));
        CausalWindow::from_views(decision, self.cap, views)
    }

    /// Refill a reusable [`CausalWindow`] at `decision` with zero heap reallocations.
    pub fn refill_window_at<'a>(
        &'a self,
        decision: DecisionTime,
        window: &mut CausalWindow<'a, T>,
    ) -> Result<(), WindowError> {
        let views = self.rows.iter().filter_map(|row| row.causal_at(decision));
        window.refill_from_views(decision, views)
    }
}

/// Verified single-`DecisionTime` multi-stream view passed into the 200-signal engine.
///
/// Every attached [`CausalWindow`] is verified at construction to match `decision`
/// (`window.decision() == decision`). Downstream feature extraction and kernels trust
/// this invariant without re-checking individual views.
#[derive(Clone, Copy, Debug)]
pub struct CausalFrame<'a> {
    decision: DecisionTime,
    primary_interval: BarInterval,
    meta: InstrumentMeta,
    dividend_windows: &'a [SpecialDividendWindowSpan],
    bars_m1: Option<&'a CausalWindow<'a, ResampledBar>>,
    bars_m5: Option<&'a CausalWindow<'a, ResampledBar>>,
    bars_m15: Option<&'a CausalWindow<'a, ResampledBar>>,
    bars_h1: Option<&'a CausalWindow<'a, ResampledBar>>,
    bars_h4: Option<&'a CausalWindow<'a, ResampledBar>>,
    bars_d1: Option<&'a CausalWindow<'a, ResampledBar>>,
    funding: Option<&'a CausalWindow<'a, FundingRow>>,
    basis: Option<&'a CausalWindow<'a, BasisRow>>,
    cross_asset: Option<&'a CausalWindow<'a, CrossAssetSnapshot>>,
    benchmark_d1: Option<&'a CausalWindow<'a, ResampledBar>>,
    benchmark_h1: Option<&'a CausalWindow<'a, ResampledBar>>,
    qqq_d1: Option<&'a CausalWindow<'a, ResampledBar>>,
    btc_d1: Option<&'a CausalWindow<'a, ResampledBar>>,
}

impl<'a> CausalFrame<'a> {
    pub const fn builder(
        decision: DecisionTime,
        primary_interval: BarInterval,
        meta: InstrumentMeta,
    ) -> CausalFrameBuilder<'a> {
        CausalFrameBuilder {
            decision,
            primary_interval,
            meta,
            dividend_windows: &[],
            bars_m1: None,
            bars_m5: None,
            bars_m15: None,
            bars_h1: None,
            bars_h4: None,
            bars_d1: None,
            funding: None,
            basis: None,
            cross_asset: None,
            benchmark_d1: None,
            benchmark_h1: None,
            qqq_d1: None,
            btc_d1: None,
        }
    }

    pub const fn decision(&self) -> DecisionTime {
        self.decision
    }

    pub const fn primary_interval(&self) -> BarInterval {
        self.primary_interval
    }

    pub const fn meta(&self) -> InstrumentMeta {
        self.meta
    }

    pub const fn dividend_windows(&self) -> &'a [SpecialDividendWindowSpan] {
        self.dividend_windows
    }

    pub const fn bars_m1(&self) -> Option<&'a CausalWindow<'a, ResampledBar>> {
        self.bars_m1
    }

    pub const fn bars_m5(&self) -> Option<&'a CausalWindow<'a, ResampledBar>> {
        self.bars_m5
    }

    pub const fn bars_m15(&self) -> Option<&'a CausalWindow<'a, ResampledBar>> {
        self.bars_m15
    }

    pub const fn bars_h1(&self) -> Option<&'a CausalWindow<'a, ResampledBar>> {
        self.bars_h1
    }

    pub const fn bars_h4(&self) -> Option<&'a CausalWindow<'a, ResampledBar>> {
        self.bars_h4
    }

    pub const fn bars_d1(&self) -> Option<&'a CausalWindow<'a, ResampledBar>> {
        self.bars_d1
    }

    pub const fn primary_bars(&self) -> Option<&'a CausalWindow<'a, ResampledBar>> {
        match self.primary_interval {
            BarInterval::M1 => self.bars_m1,
            BarInterval::M5 => self.bars_m5,
            BarInterval::M15 => self.bars_m15,
            BarInterval::H1 => self.bars_h1,
            BarInterval::H4 => self.bars_h4,
            BarInterval::D1 => self.bars_d1,
        }
    }

    pub const fn funding(&self) -> Option<&'a CausalWindow<'a, FundingRow>> {
        self.funding
    }

    pub const fn basis(&self) -> Option<&'a CausalWindow<'a, BasisRow>> {
        self.basis
    }

    pub const fn cross_asset(&self) -> Option<&'a CausalWindow<'a, CrossAssetSnapshot>> {
        self.cross_asset
    }

    pub const fn benchmark_d1(&self) -> Option<&'a CausalWindow<'a, ResampledBar>> {
        self.benchmark_d1
    }

    pub const fn benchmark_h1(&self) -> Option<&'a CausalWindow<'a, ResampledBar>> {
        self.benchmark_h1
    }

    pub const fn qqq_d1(&self) -> Option<&'a CausalWindow<'a, ResampledBar>> {
        self.qqq_d1
    }

    pub const fn btc_d1(&self) -> Option<&'a CausalWindow<'a, ResampledBar>> {
        self.btc_d1
    }
}

/// Builder validating all causal streams against one [`DecisionTime`] at construction.
#[derive(Clone, Copy, Debug)]
pub struct CausalFrameBuilder<'a> {
    decision: DecisionTime,
    primary_interval: BarInterval,
    meta: InstrumentMeta,
    dividend_windows: &'a [SpecialDividendWindowSpan],
    bars_m1: Option<&'a CausalWindow<'a, ResampledBar>>,
    bars_m5: Option<&'a CausalWindow<'a, ResampledBar>>,
    bars_m15: Option<&'a CausalWindow<'a, ResampledBar>>,
    bars_h1: Option<&'a CausalWindow<'a, ResampledBar>>,
    bars_h4: Option<&'a CausalWindow<'a, ResampledBar>>,
    bars_d1: Option<&'a CausalWindow<'a, ResampledBar>>,
    funding: Option<&'a CausalWindow<'a, FundingRow>>,
    basis: Option<&'a CausalWindow<'a, BasisRow>>,
    cross_asset: Option<&'a CausalWindow<'a, CrossAssetSnapshot>>,
    benchmark_d1: Option<&'a CausalWindow<'a, ResampledBar>>,
    benchmark_h1: Option<&'a CausalWindow<'a, ResampledBar>>,
    qqq_d1: Option<&'a CausalWindow<'a, ResampledBar>>,
    btc_d1: Option<&'a CausalWindow<'a, ResampledBar>>,
}

impl<'a> CausalFrameBuilder<'a> {
    pub const fn dividend_windows(mut self, windows: &'a [SpecialDividendWindowSpan]) -> Self {
        self.dividend_windows = windows;
        self
    }

    pub const fn bars_m1(mut self, window: &'a CausalWindow<'a, ResampledBar>) -> Self {
        self.bars_m1 = Some(window);
        self
    }

    pub const fn bars_m5(mut self, window: &'a CausalWindow<'a, ResampledBar>) -> Self {
        self.bars_m5 = Some(window);
        self
    }

    pub const fn bars_m15(mut self, window: &'a CausalWindow<'a, ResampledBar>) -> Self {
        self.bars_m15 = Some(window);
        self
    }

    pub const fn bars_h1(mut self, window: &'a CausalWindow<'a, ResampledBar>) -> Self {
        self.bars_h1 = Some(window);
        self
    }

    pub const fn bars_h4(mut self, window: &'a CausalWindow<'a, ResampledBar>) -> Self {
        self.bars_h4 = Some(window);
        self
    }

    pub const fn bars_d1(mut self, window: &'a CausalWindow<'a, ResampledBar>) -> Self {
        self.bars_d1 = Some(window);
        self
    }

    pub const fn funding(mut self, window: &'a CausalWindow<'a, FundingRow>) -> Self {
        self.funding = Some(window);
        self
    }

    pub const fn basis(mut self, window: &'a CausalWindow<'a, BasisRow>) -> Self {
        self.basis = Some(window);
        self
    }

    pub const fn cross_asset(mut self, window: &'a CausalWindow<'a, CrossAssetSnapshot>) -> Self {
        self.cross_asset = Some(window);
        self
    }

    pub const fn benchmark_d1(mut self, window: &'a CausalWindow<'a, ResampledBar>) -> Self {
        self.benchmark_d1 = Some(window);
        self
    }

    pub const fn benchmark_h1(mut self, window: &'a CausalWindow<'a, ResampledBar>) -> Self {
        self.benchmark_h1 = Some(window);
        self
    }

    pub const fn qqq_d1(mut self, window: &'a CausalWindow<'a, ResampledBar>) -> Self {
        self.qqq_d1 = Some(window);
        self
    }

    pub const fn btc_d1(mut self, window: &'a CausalWindow<'a, ResampledBar>) -> Self {
        self.btc_d1 = Some(window);
        self
    }

    /// Verify every attached window shares `self.decision`, the primary bar stream
    /// is present and non-empty, and bar intervals match their slots.
    pub fn build(self) -> Result<CausalFrame<'a>, SignalError> {
        let decision = self.decision;
        check_bar_window(decision, BarInterval::M1, self.bars_m1)?;
        check_bar_window(decision, BarInterval::M5, self.bars_m5)?;
        check_bar_window(decision, BarInterval::M15, self.bars_m15)?;
        check_bar_window(decision, BarInterval::H1, self.bars_h1)?;
        check_bar_window(decision, BarInterval::H4, self.bars_h4)?;
        check_bar_window(decision, BarInterval::D1, self.bars_d1)?;
        check_bar_window(decision, BarInterval::D1, self.benchmark_d1)?;
        check_bar_window(decision, BarInterval::H1, self.benchmark_h1)?;
        check_bar_window(decision, BarInterval::D1, self.qqq_d1)?;
        check_bar_window(decision, BarInterval::D1, self.btc_d1)?;
        check_window_decision(decision, self.funding)?;
        check_window_decision(decision, self.basis)?;
        check_window_decision(decision, self.cross_asset)?;

        let frame = CausalFrame {
            decision,
            primary_interval: self.primary_interval,
            meta: self.meta,
            dividend_windows: self.dividend_windows,
            bars_m1: self.bars_m1,
            bars_m5: self.bars_m5,
            bars_m15: self.bars_m15,
            bars_h1: self.bars_h1,
            bars_h4: self.bars_h4,
            bars_d1: self.bars_d1,
            funding: self.funding,
            basis: self.basis,
            cross_asset: self.cross_asset,
            benchmark_d1: self.benchmark_d1,
            benchmark_h1: self.benchmark_h1,
            qqq_d1: self.qqq_d1,
            btc_d1: self.btc_d1,
        };

        let primary = frame.primary_bars().ok_or(SignalError::NoTriggeringBar)?;
        let last = primary.last().ok_or(SignalError::NoTriggeringBar)?;
        if last.value().close_time() > decision.micros() {
            return Err(SignalError::ClockMismatch);
        }
        Ok(frame)
    }
}

fn check_window_decision<T>(
    decision: DecisionTime,
    window: Option<&CausalWindow<'_, T>>,
) -> Result<(), SignalError> {
    if let Some(w) = window {
        if w.decision() != decision {
            return Err(SignalError::DecisionMismatch);
        }
    }
    Ok(())
}

fn check_bar_window(
    decision: DecisionTime,
    expected_interval: BarInterval,
    window: Option<&CausalWindow<'_, ResampledBar>>,
) -> Result<(), SignalError> {
    let Some(w) = window else {
        return Ok(());
    };
    if w.decision() != decision {
        return Err(SignalError::DecisionMismatch);
    }
    let mut prev_open: Option<UtcMicros> = None;
    for view in w.iter() {
        let bar = view.value();
        if bar.interval() != expected_interval {
            return Err(SignalError::IntervalMismatch);
        }
        if let Some(prev) = prev_open {
            if bar.open_time() == prev {
                return Err(SignalError::DuplicateBar);
            }
            if bar.open_time() < prev {
                return Err(SignalError::Window(WindowError::Unordered));
            }
        }
        prev_open = Some(bar.open_time());
    }
    Ok(())
}
