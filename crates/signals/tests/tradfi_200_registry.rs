//! Registry integrity, family partitioning, kernel coverage, and 0-tick parity tests
//! for the 200-generator Binance TradFi signal engine.

#![forbid(unsafe_code)]

use std::collections::BTreeSet;
use std::num::NonZeroUsize;

use parangsae_core::{
    AvailableTs, BarInterval, DecisionTime, EventTs, FundingCadence, Notional, Observation, Price,
    Qty, Ratio, ReceivedTs, ResampledBar, SignalId, Timestamps, TradFiSchedule, TradFiSession,
    UtcMicros, ALPHA_SIGNAL_COUNT, RULE_SIGNAL_COUNT, TOTAL_SIGNAL_COUNT,
};
use parangsae_signals::{
    basis_observation, evaluate_all_200, evaluate_all_200_into, evaluate_slab,
    extract_feature_slab, funding_observation, spec_by_id, AssetCluster, BasisRow, CausalFrame,
    CausalWindow, CrossAssetSnapshot, FeatureScratch, InstrumentMeta, KernelKind, PairId, REGISTRY,
};

const HOUR_US: i64 = 3_600_000_000;
const DAY_US: i64 = 24 * HOUR_US;

fn us(v: i64) -> UtcMicros {
    UtcMicros::from_micros(v)
}

fn obs<T>(event: i64, avail: i64, value: T) -> Observation<T> {
    Observation::new(
        Timestamps {
            event_ts: EventTs::from_micros(us(event)),
            available_ts: AvailableTs::from_micros(us(avail)),
            received_ts: ReceivedTs::from_micros(us(avail)),
        },
        value,
    )
}

fn bar_with_flow(
    open_us: i64,
    interval: BarInterval,
    ohlc: [i64; 4],
    vol_units: i64,
    taker_pct: i64,
) -> Observation<ResampledBar> {
    let [o, h, l, c] = ohlc;
    let qv_ticks = (vol_units * (c / 100_000_000)).max(1) * 100_000_000;
    let tb_ticks = (qv_ticks / 100) * taker_pct;
    let bar = ResampledBar::new_with_flow(
        us(open_us),
        interval,
        Price::from_ticks(o).expect("open"),
        Price::from_ticks(h).expect("high"),
        Price::from_ticks(l).expect("low"),
        Price::from_ticks(c).expect("close"),
        Qty::from_ticks(vol_units * 100_000_000).expect("qty"),
        100,
        Some(Notional::from_ticks(qv_ticks).expect("qv")),
        Some(Notional::from_ticks(tb_ticks).expect("tb")),
    )
    .expect("bar");
    obs(open_us, open_us + interval.micros(), bar)
}

#[test]
fn registry_has_200_unique_ids_exact_family_counts_and_strict_alpha_rule_barrier() {
    assert_eq!(REGISTRY.len(), TOTAL_SIGNAL_COUNT);
    assert_eq!(TOTAL_SIGNAL_COUNT, 200);
    assert_eq!(ALPHA_SIGNAL_COUNT, 184);
    assert_eq!(RULE_SIGNAL_COUNT, 16);

    let mut seen_ids = BTreeSet::new();
    let mut seen_names = BTreeSet::new();
    let mut seen_kernels = BTreeSet::new();
    let mut family_counts = [0usize; 8];

    for (idx, spec) in REGISTRY.iter().enumerate() {
        let expected_id = u16::try_from(idx).unwrap();
        assert_eq!(spec.id.raw(), expected_id, "id mismatch at index {idx}");
        assert_eq!(spec_by_id(spec.id), Some(spec));
        assert!(seen_ids.insert(spec.id), "duplicate id {}", spec.id);
        assert!(!spec.name.is_empty(), "empty name at {}", spec.id);
        assert!(seen_names.insert(spec.name), "duplicate name {}", spec.name);
        seen_kernels.insert(spec.kernel);
        family_counts[spec.family.index()] += 1;

        if idx < ALPHA_SIGNAL_COUNT {
            assert!(
                spec.family.is_alpha(),
                "ID {idx} must be alpha, got {:?}",
                spec.family
            );
            assert!(
                !spec.kernel.is_rule(),
                "alpha ID {idx} must not use RuleGuard"
            );
        } else {
            assert!(
                spec.family.is_rule(),
                "ID {idx} must be RuleFilter, got {:?}",
                spec.family
            );
            assert_eq!(
                spec.kernel,
                KernelKind::RuleGuard,
                "rule ID {idx} must use KernelKind::RuleGuard"
            );
        }
    }

    assert_eq!(spec_by_id(SignalId::new(200)), None);
    assert_eq!(
        family_counts,
        [30, 24, 26, 28, 24, 28, 24, 16],
        "exact family distribution from prereg #4"
    );
    assert_eq!(
        seen_kernels.len(),
        KernelKind::ALL.len(),
        "all 20 KernelKind primitives must be exercised in REGISTRY"
    );
}

#[test]
fn evaluate_all_200_matches_into_and_slab_bit_for_bit_and_activates_all_families() {
    // Anchor on a Wednesday RTH timestamp in summer EDT: 2026-07-15 15:00 EDT = 19:00 UTC.
    // 2026-07-15T00:00:00Z = 1_784_073_600 s
    let day_base_us: i64 = 1_784_073_600 * 1_000_000;
    let decision_us = day_base_us + 19 * HOUR_US; // 15:00 EDT (RthLiquid)
    let decision = DecisionTime::from_micros(us(decision_us));

    // Build 150 D1 bars ending the previous day, plus 200 H1 bars, 60 H4 bars, 16 M15 bars,
    // 80 8h funding rows, 200 basis rows, and a populated CrossAssetSnapshot.
    let mut d1_rows = Vec::new();
    for i in 0..150_i64 {
        let open_us = day_base_us - (150 - i) * DAY_US;
        let base = 100_000_000_000 + i * 250_000_000 + ((i % 5) - 2) * 400_000_000;
        let o = base - 100_000_000;
        let h = base + 800_000_000;
        let l = base - 700_000_000;
        let c = base + 200_000_000;
        d1_rows.push(bar_with_flow(
            open_us,
            BarInterval::D1,
            [o, h, l, c],
            20_000,
            58,
        ));
    }

    let mut h1_rows = Vec::new();
    for i in 0..200_i64 {
        let open_us = decision_us - (200 - i) * HOUR_US;
        let base = 137_000_000_000 + i * 20_000_000 + ((i % 7) - 3) * 150_000_000;
        let o = base - 50_000_000;
        let h = base + 300_000_000;
        let l = base - 250_000_000;
        let c = base + 80_000_000;
        h1_rows.push(bar_with_flow(
            open_us,
            BarInterval::H1,
            [o, h, l, c],
            5_000,
            56,
        ));
    }

    let mut h4_rows = Vec::new();
    let h4_step = BarInterval::H4.micros();
    let h4_end = (decision_us / h4_step) * h4_step;
    for i in 0..60_i64 {
        let open_us = h4_end - (60 - i) * h4_step;
        let base = 135_000_000_000 + i * 60_000_000 + ((i % 4) - 1) * 200_000_000;
        h4_rows.push(bar_with_flow(
            open_us,
            BarInterval::H4,
            [
                base - 80_000_000,
                base + 400_000_000,
                base - 350_000_000,
                base + 120_000_000,
            ],
            12_000,
            55,
        ));
    }

    let mut m15_rows = Vec::new();
    let m15_step = BarInterval::M15.micros();
    for i in 0..24_i64 {
        let open_us = decision_us - (24 - i) * m15_step;
        let base = 140_000_000_000 + i * 10_000_000;
        m15_rows.push(bar_with_flow(
            open_us,
            BarInterval::M15,
            [
                base,
                base + 100_000_000,
                base - 80_000_000,
                base + 50_000_000,
            ],
            1_000,
            54,
        ));
    }

    let slot_8h = 8 * HOUR_US;
    let fund_end = ((decision_us - 120_000_000) / slot_8h) * slot_8h;
    let mut fund_rows = Vec::new();
    for i in 0..80_i64 {
        let ft = fund_end - (79 - i) * slot_8h;
        let rate = ((i % 9) - 3) * 15_000 + 5_000;
        fund_rows.push(
            funding_observation(
                us(ft),
                Ratio::from_ticks(rate),
                8,
                ReceivedTs::from_micros(us(ft)),
            )
            .unwrap(),
        );
    }

    let mut basis_rows = Vec::new();
    for i in 0..200_i64 {
        let ts = decision_us - (200 - i) * HOUR_US;
        let idx_px = 140_000_000_000_i64;
        let mark_px = idx_px + ((i % 11) - 5) * 15_000_000;
        let last_px = mark_px + ((i % 5) - 2) * 5_000_000;
        let spot_px = idx_px - 3_000_000;
        basis_rows.push(basis_observation(
            BasisRow::new(
                us(ts),
                Price::from_ticks(mark_px).unwrap(),
                Price::from_ticks(idx_px).unwrap(),
                Price::from_ticks(last_px).unwrap(),
                Some(Price::from_ticks(spot_px).unwrap()),
            ),
            AvailableTs::from_micros(us(ts)),
            ReceivedTs::from_micros(us(ts)),
        ));
    }

    let snap = CrossAssetSnapshot {
        beta_resid_bench_ticks: [Some(80_000_000); 6],
        beta_resid_qqq_ticks: [Some(60_000_000); 2],
        beta_resid_bench_h1_21_ticks: Some(50_000_000),
        beta_resid_btc_5d_ticks: Some(40_000_000),
        pair_spread_z_ticks: [Some(120_000_000); 8],
        xsec_rank_ticks: [Some(50_000_000); 9],
        cluster_breadth: 12,
        cluster_dispersion_ratio_bps: 12_000,
        crypto_proxy_active_share_bps: 1_500,
    };
    let xsec_rows = [obs(decision_us, decision_us, snap)];

    let cap = NonZeroUsize::new(256).unwrap();
    let w_d1 = CausalWindow::from_views(
        decision,
        cap,
        d1_rows.iter().filter_map(|r| r.causal_at(decision)),
    )
    .unwrap();
    let w_h1 = CausalWindow::from_views(
        decision,
        cap,
        h1_rows.iter().filter_map(|r| r.causal_at(decision)),
    )
    .unwrap();
    let w_h4 = CausalWindow::from_views(
        decision,
        cap,
        h4_rows.iter().filter_map(|r| r.causal_at(decision)),
    )
    .unwrap();
    let w_m15 = CausalWindow::from_views(
        decision,
        cap,
        m15_rows.iter().filter_map(|r| r.causal_at(decision)),
    )
    .unwrap();
    let w_fund = CausalWindow::from_views(
        decision,
        cap,
        fund_rows.iter().filter_map(|r| r.causal_at(decision)),
    )
    .unwrap();
    let w_basis = CausalWindow::from_views(
        decision,
        cap,
        basis_rows.iter().filter_map(|r| r.causal_at(decision)),
    )
    .unwrap();
    let w_xsec = CausalWindow::from_views(
        decision,
        cap,
        xsec_rows.iter().filter_map(|r| r.causal_at(decision)),
    )
    .unwrap();

    let meta = InstrumentMeta::new(
        AssetCluster::UsEquityBeta,
        TradFiSchedule::UsEquityEtf,
        FundingCadence::Hours8,
        true,
        true,
    )
    .with_pair_leg(PairId::QqqSpy, 1);

    let frame = CausalFrame::builder(decision, BarInterval::H1, meta)
        .bars_d1(&w_d1)
        .bars_h1(&w_h1)
        .bars_h4(&w_h4)
        .bars_m15(&w_m15)
        .funding(&w_fund)
        .basis(&w_basis)
        .cross_asset(&w_xsec)
        .build()
        .unwrap();

    let mut scratch = FeatureScratch::new();
    let (bundle, metrics) = evaluate_all_200(&frame, &mut scratch).unwrap();
    let eval_into = evaluate_all_200_into(&frame, &mut scratch).unwrap();
    let slab = extract_feature_slab(&frame, &mut scratch).unwrap();
    let eval_slab = evaluate_slab(&slab);

    // Bit-exact 0-tick parity across all three entry points.
    assert_eq!(eval_into, eval_slab);
    assert_eq!(bundle.regime_metrics(), metrics);
    assert_eq!(eval_into.regime_metrics, metrics);
    assert_eq!(bundle.alpha_votes(), &eval_into.alpha_votes);
    assert_eq!(bundle.rule_outputs(), &eval_into.rule_outputs);
    assert_eq!(bundle.session(), TradFiSession::RthLiquid);
    assert_eq!(bundle.funding_cadence(), FundingCadence::Hours8);
    assert_eq!(bundle.alpha_votes().len(), ALPHA_SIGNAL_COUNT);
    assert_eq!(bundle.rule_outputs().len(), RULE_SIGNAL_COUNT);

    // Every alpha family 0..=5 has active votes on this RTH frame (and F6 activates when ER < 0.35).
    let mut active_by_family = [0usize; 7];
    for vote in bundle.alpha_votes() {
        let fam_idx = vote.family().alpha_index().unwrap();
        if vote.is_active() {
            active_by_family[fam_idx] += 1;
        }
    }
    for (fam_idx, &cnt) in active_by_family.iter().enumerate().take(6) {
        assert!(
            cnt > 0,
            "alpha family {fam_idx} should emit active votes on rich RTH frame"
        );
    }

    // Verify F6 also emits active votes when ER is low (choppy mean-reverting regime).
    let mut choppy_slab = slab;
    choppy_slab.er_d1 = [Some(0.15), Some(0.15), Some(0.15)];
    choppy_slab.er_h1 = [Some(0.15), Some(0.15), Some(0.15)];
    choppy_slab.er_h4_14 = Some(0.15);
    let choppy_eval = evaluate_slab(&choppy_slab);
    let f6_active = choppy_eval.alpha_votes[160..184]
        .iter()
        .filter(|v| v.is_active())
        .count();
    assert_eq!(
        f6_active, 24,
        "all 24 Family 6 generators should activate in low-ER RthLiquid"
    );
}
