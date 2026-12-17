//! Pure fixed-point TradFi regime classifier and RTH-only volatility tracker.

use parangsae_core::{
    DecisionTime, MarketRegime, RegimeMetrics, RegimePermission, RegimeVerdict, SignalBundle,
    SignalFamily, TradFiSession, BPS_SCALE,
};

use crate::config::{RegimeConfig, RegimeError};

const BPS_U64: u64 = BPS_SCALE as u64;

/// Classify a TradFi market regime from `session`, unsigned fixed-point `metrics`, and `config`.
///
/// Volatility scaling (`vol_scale_bps`) is computed strictly from RTH Garman-Klass volatility
/// (`metrics.gk_vol_short_bps`), monotonically non-increasing in realized volatility and stress
/// indicators. `UnderlyingClosed` and `PreReopenAuction` unconditionally return
/// `MarketRegime::SessionClosed` with `RegimePermission::StandDown` and `vol_scale_bps = 0`.
/// `SpecialDividendWindow` zeros the `FundingBasisCarry` family weight and caps exposure.
pub fn classify_regime(
    decision_ts: DecisionTime,
    session: TradFiSession,
    metrics: &RegimeMetrics,
    config: &RegimeConfig,
) -> Result<RegimeVerdict, RegimeError> {
    if metrics.efficiency_ratio_bps > BPS_SCALE {
        return Err(RegimeError::InvalidEfficiencyRatio(
            metrics.efficiency_ratio_bps,
        ));
    }

    // 1. Closed and auction sessions unconditionally stand down (no weekend/reopen exposure).
    if matches!(
        session,
        TradFiSession::UnderlyingClosed | TradFiSession::PreReopenAuction
    ) {
        return Ok(RegimeVerdict::new(
            decision_ts,
            MarketRegime::SessionClosed,
            RegimePermission::StandDown,
            [0; 7],
            0,
            BPS_SCALE,
        )?);
    }

    // 2. Determine market regime from stress indicators, efficiency ratio, and RTH vol.
    let is_crisis = is_stress_crisis(metrics, config);
    let is_elevated = is_elevated_vol(metrics, config);

    let regime = if is_crisis {
        MarketRegime::StressCrisis
    } else if session == TradFiSession::RthLiquid
        && metrics.efficiency_ratio_bps < config.er_mean_rev_max_bps()
    {
        MarketRegime::MeanReverting
    } else if is_elevated {
        MarketRegime::TrendingHighVol
    } else {
        MarketRegime::TrendingLowVol
    };

    let mut family_weights_bps = regime.default_family_weights_bps();
    let base_vol_scale = inverse_rth_vol_scale_bps(metrics.gk_vol_short_bps, config);
    let mut vol_scale_bps = base_vol_scale.min(regime.default_vol_scale_bps());

    // 3. Apply session-specific structural adjustments.
    let session_scale = match session {
        TradFiSession::RthLiquid => BPS_SCALE,
        TradFiSession::ExtendedHours => config.extended_hours_vol_scale_bps(),
        TradFiSession::SpecialDividendWindow => {
            family_weights_bps[SignalFamily::FundingBasisCarry.index()] = 0;
            family_weights_bps[SignalFamily::RegimeMeanReversion.index()] = 0;
            config.special_dividend_vol_scale_bps()
        }
        TradFiSession::UnderlyingClosed | TradFiSession::PreReopenAuction => 0,
    };
    vol_scale_bps = scale_bps_floor(vol_scale_bps, session_scale);

    // 4. Derive consistent permission (maintaining RegimeVerdict's exact invariants).
    let permission = if vol_scale_bps == 0 {
        family_weights_bps = [0; 7];
        RegimePermission::StandDown
    } else if regime == MarketRegime::StressCrisis
        || session == TradFiSession::SpecialDividendWindow
    {
        RegimePermission::ReduceOnly {
            max_exposure_bps: vol_scale_bps,
        }
    } else {
        RegimePermission::Allow
    };

    let confidence_bps = compute_confidence_bps(session, regime, metrics, config);

    Ok(RegimeVerdict::new(
        decision_ts,
        regime,
        permission,
        family_weights_bps,
        vol_scale_bps,
        confidence_bps,
    )?)
}

/// Convenience wrapper classifying directly from a canonical [`SignalBundle`].
pub fn classify_bundle(
    bundle: &SignalBundle,
    config: &RegimeConfig,
) -> Result<RegimeVerdict, RegimeError> {
    let metrics = bundle.regime_metrics();
    classify_regime(bundle.decision_ts(), bundle.session(), &metrics, config)
}

/// Stateful wrapper enforcing RTH-only volatility scaling across session transitions.
///
/// Updates its cached RTH Garman-Klass volatility strictly during [`TradFiSession::RthLiquid`]
/// and substitutes that RTH anchor during `ExtendedHours` and `SpecialDividendWindow`,
/// guaranteeing that weekend or off-hours perp drift cannot distort `vol_scale_bps`.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct RthRegimeClassifier {
    config: RegimeConfig,
    last_rth_vol_short_bps: Option<u32>,
    last_rth_vol_long_bps: Option<u32>,
}

impl RthRegimeClassifier {
    pub const fn new(config: RegimeConfig) -> Self {
        Self {
            config,
            last_rth_vol_short_bps: None,
            last_rth_vol_long_bps: None,
        }
    }

    pub const fn config(&self) -> &RegimeConfig {
        &self.config
    }

    pub const fn last_rth_vol_short_bps(&self) -> Option<u32> {
        self.last_rth_vol_short_bps
    }

    pub const fn last_rth_vol_long_bps(&self) -> Option<u32> {
        self.last_rth_vol_long_bps
    }

    /// Classify the bar and update the RTH volatility cache iff `session == RthLiquid`.
    pub fn classify(
        &mut self,
        decision_ts: DecisionTime,
        session: TradFiSession,
        metrics: &RegimeMetrics,
    ) -> Result<RegimeVerdict, RegimeError> {
        if metrics.efficiency_ratio_bps > BPS_SCALE {
            return Err(RegimeError::InvalidEfficiencyRatio(
                metrics.efficiency_ratio_bps,
            ));
        }

        let effective = match session {
            TradFiSession::RthLiquid => {
                self.last_rth_vol_short_bps = Some(metrics.gk_vol_short_bps);
                self.last_rth_vol_long_bps = Some(metrics.gk_vol_long_bps);
                *metrics
            }
            TradFiSession::ExtendedHours | TradFiSession::SpecialDividendWindow => {
                let mut anchored = *metrics;
                if let Some(rth_short) = self.last_rth_vol_short_bps {
                    anchored.gk_vol_short_bps = rth_short;
                }
                if let Some(rth_long) = self.last_rth_vol_long_bps {
                    anchored.gk_vol_long_bps = rth_long;
                }
                anchored
            }
            TradFiSession::UnderlyingClosed | TradFiSession::PreReopenAuction => {
                // Closed/auction bars never touch RTH volatility state.
                *metrics
            }
        };

        classify_regime(decision_ts, session, &effective, &self.config)
    }

    /// Classify a [`SignalBundle`] using the RTH-anchored volatility tracker.
    pub fn classify_bundle(&mut self, bundle: &SignalBundle) -> Result<RegimeVerdict, RegimeError> {
        let metrics = bundle.regime_metrics();
        self.classify(bundle.decision_ts(), bundle.session(), &metrics)
    }
}

fn is_stress_crisis(metrics: &RegimeMetrics, config: &RegimeConfig) -> bool {
    let vol_ratio_crisis = metrics.gk_vol_long_bps > 0
        && u64::from(metrics.gk_vol_short_bps).saturating_mul(BPS_U64)
            >= u64::from(metrics.gk_vol_long_bps)
                .saturating_mul(u64::from(config.crisis_vol_ratio_bps()));

    metrics.gk_vol_short_bps >= config.crisis_vol_bps()
        || vol_ratio_crisis
        || metrics.vov_z_scaled >= config.crisis_vov_z_scaled()
        || metrics.dispersion_ratio_bps >= config.crisis_dispersion_ratio_bps()
        || metrics.basis_abs_bps >= config.crisis_basis_abs_bps()
}

fn is_elevated_vol(metrics: &RegimeMetrics, config: &RegimeConfig) -> bool {
    let vol_ratio_high = metrics.gk_vol_long_bps > 0
        && u64::from(metrics.gk_vol_short_bps).saturating_mul(BPS_U64)
            >= u64::from(metrics.gk_vol_long_bps)
                .saturating_mul(u64::from(config.high_vol_ratio_bps()));

    metrics.gk_vol_short_bps >= config.high_vol_bps() || vol_ratio_high
}

/// Pure integer inverse-volatility scalar monotonically non-increasing in `rth_vol_bps`.
fn inverse_rth_vol_scale_bps(rth_vol_bps: u32, config: &RegimeConfig) -> u16 {
    if rth_vol_bps == 0 || rth_vol_bps <= config.target_rth_vol_bps() {
        return BPS_SCALE;
    }
    let scaled =
        u64::from(config.target_rth_vol_bps()).saturating_mul(BPS_U64) / u64::from(rth_vol_bps);
    let clamped = scaled.clamp(u64::from(config.min_vol_scale_bps()), BPS_U64);
    clamped as u16
}

fn scale_bps_floor(value_bps: u16, multiplier_bps: u16) -> u16 {
    ((u32::from(value_bps) * u32::from(multiplier_bps)) / u32::from(BPS_SCALE)) as u16
}

fn compute_confidence_bps(
    session: TradFiSession,
    regime: MarketRegime,
    metrics: &RegimeMetrics,
    config: &RegimeConfig,
) -> u16 {
    match regime {
        MarketRegime::SessionClosed => BPS_SCALE,
        MarketRegime::StressCrisis => {
            let mut triggers: u16 = 0;
            if metrics.gk_vol_short_bps >= config.crisis_vol_bps() {
                triggers += 1;
            }
            if metrics.vov_z_scaled >= config.crisis_vov_z_scaled() {
                triggers += 1;
            }
            if metrics.dispersion_ratio_bps >= config.crisis_dispersion_ratio_bps() {
                triggers += 1;
            }
            if metrics.basis_abs_bps >= config.crisis_basis_abs_bps() {
                triggers += 1;
            }
            let bonus = triggers.saturating_mul(750);
            7_000_u16.saturating_add(bonus).min(BPS_SCALE)
        }
        MarketRegime::MeanReverting => {
            let max_er = u32::from(config.er_mean_rev_max_bps());
            let dist = max_er.saturating_sub(u32::from(metrics.efficiency_ratio_bps));
            let extra = (dist * 5_000) / max_er;
            (5_000 + extra).min(u32::from(BPS_SCALE)) as u16
        }
        MarketRegime::TrendingLowVol | MarketRegime::TrendingHighVol => {
            let er = u32::from(metrics.efficiency_ratio_bps);
            let floor_er = u32::from(config.er_mean_rev_max_bps());
            let raw = if er <= floor_er {
                5_000
            } else {
                let span = u32::from(BPS_SCALE).saturating_sub(floor_er).max(1);
                let extra = ((er - floor_er) * 5_000) / span;
                (5_000 + extra).min(u32::from(BPS_SCALE))
            };
            let base = raw as u16;
            if session == TradFiSession::RthLiquid {
                base
            } else {
                scale_bps_floor(base, 8_500)
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::Permission;
    use parangsae_core::{BarInterval, FundingCadence, SignalBundle, UtcMicros};
    use proptest::prelude::*;

    fn ts() -> DecisionTime {
        DecisionTime::from_micros(UtcMicros::from_micros(1_780_000_000_000_000))
    }

    fn base_metrics() -> RegimeMetrics {
        RegimeMetrics {
            gk_vol_short_bps: 1_500,
            gk_vol_long_bps: 1_500,
            efficiency_ratio_bps: 5_000,
            vov_z_scaled: 0,
            dispersion_ratio_bps: 10_000,
            basis_abs_bps: 10,
        }
    }

    #[test]
    fn closed_and_pre_reopen_always_stand_down_with_zero_vol_scale() {
        let cfg = RegimeConfig::tradfi_v1();
        let m = base_metrics();
        for session in [
            TradFiSession::UnderlyingClosed,
            TradFiSession::PreReopenAuction,
        ] {
            let verdict = classify_regime(ts(), session, &m, &cfg).expect("closed verdict");
            assert_eq!(verdict.regime(), MarketRegime::SessionClosed);
            assert_eq!(verdict.permission(), RegimePermission::StandDown);
            assert_eq!(verdict.vol_scale_bps(), 0);
            assert_eq!(verdict.family_weights_bps(), [0; 7]);
            assert_eq!(Permission::from_verdict(&verdict), Permission::StandDown);
        }
    }

    #[test]
    fn special_dividend_window_zeros_funding_carry_and_reduces_exposure() {
        let cfg = RegimeConfig::tradfi_v1();
        let m = base_metrics();
        let verdict = classify_regime(ts(), TradFiSession::SpecialDividendWindow, &m, &cfg)
            .expect("dividend verdict");
        assert_eq!(
            verdict.family_weights_bps()[SignalFamily::FundingBasisCarry.index()],
            0
        );
        assert_eq!(
            verdict.family_weights_bps()[SignalFamily::RegimeMeanReversion.index()],
            0
        );
        assert!(verdict.family_weights_bps()[SignalFamily::RthTrendMomentum.index()] > 0);
        assert_eq!(
            verdict.vol_scale_bps(),
            cfg.special_dividend_vol_scale_bps()
        );
        assert_eq!(
            verdict.permission(),
            RegimePermission::ReduceOnly {
                max_exposure_bps: cfg.special_dividend_vol_scale_bps()
            }
        );
        assert_eq!(Permission::from_verdict(&verdict), Permission::Allow);
    }

    #[test]
    fn rth_regime_classification_separates_trending_mean_reverting_and_crisis() {
        let cfg = RegimeConfig::tradfi_v1();

        // High ER + normal vol -> TrendingLowVol, F6 disabled.
        let low_vol = base_metrics();
        let v_low = classify_regime(ts(), TradFiSession::RthLiquid, &low_vol, &cfg).expect("low");
        assert_eq!(v_low.regime(), MarketRegime::TrendingLowVol);
        assert_eq!(v_low.permission(), RegimePermission::Allow);
        assert_eq!(v_low.vol_scale_bps(), BPS_SCALE);
        assert_eq!(
            v_low.family_weights_bps()[SignalFamily::RegimeMeanReversion.index()],
            0
        );

        // High ER + elevated vol -> TrendingHighVol, scaled down.
        let high_vol = RegimeMetrics {
            gk_vol_short_bps: 3_500,
            gk_vol_long_bps: 3_000,
            ..base_metrics()
        };
        let v_high =
            classify_regime(ts(), TradFiSession::RthLiquid, &high_vol, &cfg).expect("high");
        assert_eq!(v_high.regime(), MarketRegime::TrendingHighVol);
        assert_eq!(v_high.permission(), RegimePermission::Allow);
        assert!(v_high.vol_scale_bps() < v_low.vol_scale_bps());
        assert!(v_high.vol_scale_bps() <= MarketRegime::TrendingHighVol.default_vol_scale_bps());

        // Low ER + liquid RTH -> MeanReverting, F6 active.
        let mr = RegimeMetrics {
            efficiency_ratio_bps: 2_000,
            ..base_metrics()
        };
        let v_mr = classify_regime(ts(), TradFiSession::RthLiquid, &mr, &cfg).expect("mr");
        assert_eq!(v_mr.regime(), MarketRegime::MeanReverting);
        assert_eq!(
            v_mr.family_weights_bps()[SignalFamily::RegimeMeanReversion.index()],
            BPS_SCALE
        );

        // Low ER outside RTH (ExtendedHours) must NOT activate MeanReverting.
        let v_ext = classify_regime(ts(), TradFiSession::ExtendedHours, &mr, &cfg).expect("ext");
        assert_ne!(v_ext.regime(), MarketRegime::MeanReverting);
        assert_eq!(
            v_ext.family_weights_bps()[SignalFamily::RegimeMeanReversion.index()],
            0
        );

        // High VoV -> StressCrisis with ReduceOnly deleveraging.
        let crisis = RegimeMetrics {
            vov_z_scaled: cfg.crisis_vov_z_scaled(),
            ..base_metrics()
        };
        let v_crisis =
            classify_regime(ts(), TradFiSession::RthLiquid, &crisis, &cfg).expect("crisis");
        assert_eq!(v_crisis.regime(), MarketRegime::StressCrisis);
        assert_eq!(
            v_crisis.vol_scale_bps(),
            MarketRegime::StressCrisis.default_vol_scale_bps()
        );
        assert_eq!(
            v_crisis.permission(),
            RegimePermission::ReduceOnly {
                max_exposure_bps: v_crisis.vol_scale_bps()
            }
        );
    }

    #[test]
    fn rth_tracker_ignores_weekend_and_extended_hours_vol_drift() {
        let cfg = RegimeConfig::tradfi_v1();
        let mut tracker = RthRegimeClassifier::new(cfg);

        // Establish RTH vol at 15% (1_500 bps).
        let rth_m = base_metrics();
        let v_rth = tracker
            .classify(ts(), TradFiSession::RthLiquid, &rth_m)
            .expect("rth");
        assert_eq!(v_rth.vol_scale_bps(), BPS_SCALE);
        assert_eq!(tracker.last_rth_vol_short_bps(), Some(1_500));

        // Weekend closed shock (50% vol) must stand down and must NOT overwrite RTH vol.
        let weekend_shock = RegimeMetrics {
            gk_vol_short_bps: 5_000,
            gk_vol_long_bps: 2_000,
            ..base_metrics()
        };
        let v_wknd = tracker
            .classify(ts(), TradFiSession::UnderlyingClosed, &weekend_shock)
            .expect("weekend");
        assert_eq!(v_wknd.regime(), MarketRegime::SessionClosed);
        assert_eq!(v_wknd.vol_scale_bps(), 0);
        assert_eq!(tracker.last_rth_vol_short_bps(), Some(1_500));

        // Extended hours immediately after weekend uses cached RTH vol (1_500 bps),
        // not the noisy extended/weekend vol (4_500 bps).
        let ext_noisy = RegimeMetrics {
            gk_vol_short_bps: 4_500,
            gk_vol_long_bps: 2_000,
            ..base_metrics()
        };
        let v_ext = tracker
            .classify(ts(), TradFiSession::ExtendedHours, &ext_noisy)
            .expect("ext");
        assert_eq!(v_ext.regime(), MarketRegime::TrendingLowVol);
        assert_eq!(v_ext.vol_scale_bps(), BPS_SCALE);
    }

    #[test]
    fn classify_bundle_rejects_invalid_efficiency_ratio_and_matches_direct() {
        let cfg = RegimeConfig::tradfi_v1();
        let bad = RegimeMetrics {
            efficiency_ratio_bps: BPS_SCALE + 1,
            ..base_metrics()
        };
        assert_eq!(
            classify_regime(ts(), TradFiSession::RthLiquid, &bad, &cfg),
            Err(RegimeError::InvalidEfficiencyRatio(BPS_SCALE + 1))
        );

        let bundle = SignalBundle::new(
            ts(),
            UtcMicros::from_micros(ts().micros().micros() - 1_000),
            BarInterval::H1,
            TradFiSession::RthLiquid,
            FundingCadence::Hours8,
            base_metrics(),
            vec![],
            vec![],
        )
        .expect("bundle");
        let direct =
            classify_regime(ts(), TradFiSession::RthLiquid, &base_metrics(), &cfg).expect("dir");
        let via_bundle = classify_bundle(&bundle, &cfg).expect("via_bundle");
        assert_eq!(direct, via_bundle);
    }

    proptest! {
        #![proptest_config(ProptestConfig::with_cases(256))]

        #[test]
        fn vol_scale_is_monotonically_non_increasing_in_rth_vol_and_stress(
            session_idx in 0usize..5,
            vol_a in 0u32..25_000,
            vol_delta in 0u32..25_000,
            vol_long in 0u32..25_000,
            er in 0u16..=BPS_SCALE,
            vov_a in -500_000_000i64..500_000_000,
            vov_delta in 0i64..500_000_000,
            disp_a in 0u32..60_000,
            disp_delta in 0u32..60_000,
            basis_a in 0u32..300,
            basis_delta in 0u32..300,
        ) {
            let sessions = [
                TradFiSession::RthLiquid,
                TradFiSession::ExtendedHours,
                TradFiSession::UnderlyingClosed,
                TradFiSession::PreReopenAuction,
                TradFiSession::SpecialDividendWindow,
            ];
            let session = sessions[session_idx];
            let cfg = RegimeConfig::tradfi_v1();

            let m_low = RegimeMetrics {
                gk_vol_short_bps: vol_a,
                gk_vol_long_bps: vol_long,
                efficiency_ratio_bps: er,
                vov_z_scaled: vov_a,
                dispersion_ratio_bps: disp_a,
                basis_abs_bps: basis_a,
            };
            let m_high_vol = RegimeMetrics {
                gk_vol_short_bps: vol_a.saturating_add(vol_delta),
                ..m_low
            };
            let m_high_stress = RegimeMetrics {
                vov_z_scaled: vov_a.saturating_add(vov_delta),
                dispersion_ratio_bps: disp_a.saturating_add(disp_delta),
                basis_abs_bps: basis_a.saturating_add(basis_delta),
                ..m_high_vol
            };

            let v_low = classify_regime(ts(), session, &m_low, &cfg).expect("v_low");
            let v_hv = classify_regime(ts(), session, &m_high_vol, &cfg).expect("v_hv");
            let v_hs = classify_regime(ts(), session, &m_high_stress, &cfg).expect("v_hs");

            prop_assert!(v_low.vol_scale_bps() <= BPS_SCALE);
            prop_assert!(v_hv.vol_scale_bps() <= v_low.vol_scale_bps());
            prop_assert!(v_hs.vol_scale_bps() <= v_hv.vol_scale_bps());
            prop_assert!(v_low.confidence_bps() <= BPS_SCALE);
            prop_assert!(v_hs.confidence_bps() <= BPS_SCALE);

            if matches!(session, TradFiSession::UnderlyingClosed | TradFiSession::PreReopenAuction) {
                prop_assert_eq!(v_low.regime(), MarketRegime::SessionClosed);
                prop_assert_eq!(v_low.permission(), RegimePermission::StandDown);
                prop_assert_eq!(v_low.vol_scale_bps(), 0);
            }
            if session == TradFiSession::SpecialDividendWindow {
                prop_assert_eq!(
                    v_low.family_weights_bps()[SignalFamily::FundingBasisCarry.index()],
                    0
                );
            }
        }
    }
}
