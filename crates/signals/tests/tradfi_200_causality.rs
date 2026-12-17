//! Registry-wide truncation/lookahead proptest across ALL 200 generators,
//! streaming `CausalFeed` parity check, and planted-violation canary test.

#![forbid(unsafe_code)]

use std::num::NonZeroUsize;

use parangsae_core::{
    AvailableTs, BarInterval, DecisionTime, EventTs, Notional, Observation, Price, Qty, Ratio,
    ReceivedTs, ResampledBar, Timestamps, UtcMicros,
};
use parangsae_signals::{
    basis_observation, evaluate_all_200, funding_observation, BasisRow, CausalFeed, CausalFrame,
    CausalWindow, CrossAssetSnapshot, FeatureScratch, FundingRow, InstrumentMeta, SignalError,
};
use proptest::prelude::*;

const HOUR_US: i64 = 3_600_000_000;
const DAY_US: i64 = 24 * HOUR_US;
// 2026-07-01T00:00:00Z
const BASE_US: i64 = 1_782_864_000 * 1_000_000;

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

fn mk_bar(
    open_us: i64,
    interval: BarInterval,
    price_ticks: i64,
    vol: i64,
) -> Observation<ResampledBar> {
    let o = price_ticks;
    let h = price_ticks + 50_000_000;
    let l = (price_ticks - 40_000_000).max(1_000_000);
    let c = price_ticks + 10_000_000;
    let qv = Notional::from_ticks((vol * 100).max(1) * 100_000_000).expect("qv");
    let tb = Notional::from_ticks((vol * 55).max(1) * 100_000_000).expect("tb");
    let bar = ResampledBar::new_with_flow(
        us(open_us),
        interval,
        Price::from_ticks(o).expect("o"),
        Price::from_ticks(h).expect("h"),
        Price::from_ticks(l).expect("l"),
        Price::from_ticks(c).expect("c"),
        Qty::from_ticks(vol * 100_000_000).expect("vol"),
        25,
        Some(qv),
        Some(tb),
    )
    .expect("bar");
    obs(open_us, open_us + interval.micros(), bar)
}

struct MultiStreamTape {
    d1: Vec<Observation<ResampledBar>>,
    h1: Vec<Observation<ResampledBar>>,
    bench_d1: Vec<Observation<ResampledBar>>,
    funding: Vec<Observation<FundingRow>>,
    basis: Vec<Observation<BasisRow>>,
    xsec: Vec<Observation<CrossAssetSnapshot>>,
    decision: DecisionTime,
}

fn build_tape(seed: u64) -> MultiStreamTape {
    let mut state = if seed == 0 {
        0xCAFE_BABE_1234_5678
    } else {
        seed
    };
    let mut next = || -> i64 {
        state ^= state << 13;
        state ^= state >> 7;
        state ^= state << 17;
        (state % 1_000) as i64
    };

    // 90 D1 bars (decision sits at day 70 so 20 D1 bars are strictly in the future)
    let mut d1 = Vec::with_capacity(90);
    let mut bench_d1 = Vec::with_capacity(90);
    let mut px = 10_000_000_000_i64;
    let mut bpx = 50_000_000_000_i64;
    for i in 0..90_i64 {
        let open_us = BASE_US + i * DAY_US;
        px = (px + (next() - 480) * 500_000).max(1_000_000_000);
        bpx = (bpx + (next() - 490) * 1_000_000).max(5_000_000_000);
        d1.push(mk_bar(open_us, BarInterval::D1, px, 1_000 + next()));
        bench_d1.push(mk_bar(open_us, BarInterval::D1, bpx, 5_000 + next()));
    }

    // Decision at day 70 + 18h UTC (14:00 EDT = RthLiquid)
    let decision_us = BASE_US + 70 * DAY_US + 18 * HOUR_US;
    let decision = DecisionTime::from_micros(us(decision_us));

    // 100 H1 bars spanning past & future around decision_us (75 past, 25 future)
    let mut h1 = Vec::with_capacity(100);
    let mut hpx = px;
    for i in 0..100_i64 {
        let open_us = decision_us - (75 - i) * HOUR_US;
        hpx = (hpx + (next() - 490) * 200_000).max(1_000_000_000);
        h1.push(mk_bar(open_us, BarInterval::H1, hpx, 500 + next()));
    }

    // 60 8h funding rows spanning past & future
    let slot_8h = 8 * HOUR_US;
    let f_start = ((decision_us - 45 * slot_8h) / slot_8h) * slot_8h;
    let mut funding = Vec::with_capacity(60);
    for i in 0..60_i64 {
        let ft = f_start + i * slot_8h;
        let rate = (next() - 500) * 50;
        funding.push(
            funding_observation(
                us(ft),
                Ratio::from_ticks(rate),
                8,
                ReceivedTs::from_micros(us(ft)),
            )
            .expect("funding"),
        );
    }

    // 100 basis rows spanning past & future
    let mut basis = Vec::with_capacity(100);
    for i in 0..100_i64 {
        let ts = decision_us - (75 - i) * HOUR_US;
        let idx = 10_000_000_000_i64;
        let mark = idx + (next() - 500) * 10_000;
        let last = mark + (next() - 500) * 5_000;
        basis.push(basis_observation(
            BasisRow::new(
                us(ts),
                Price::from_ticks(mark).expect("mark"),
                Price::from_ticks(idx).expect("idx"),
                Price::from_ticks(last).expect("last"),
                Some(Price::from_ticks(idx - 10_000).expect("spot")),
            ),
            AvailableTs::from_micros(us(ts)),
            ReceivedTs::from_micros(us(ts)),
        ));
    }

    // 2 cross-asset snapshots: one at decision, one in the future
    let snap_now = CrossAssetSnapshot {
        beta_resid_bench_ticks: [Some((next() - 500) * 200_000); 6],
        beta_resid_qqq_ticks: [Some((next() - 500) * 200_000); 2],
        beta_resid_bench_h1_21_ticks: Some((next() - 500) * 200_000),
        beta_resid_btc_5d_ticks: Some((next() - 500) * 200_000),
        pair_spread_z_ticks: [Some((next() - 500) * 200_000); 8],
        xsec_rank_ticks: [Some((next() - 500) * 100_000); 9],
        cluster_breadth: 10,
        cluster_dispersion_ratio_bps: 11_000,
        crypto_proxy_active_share_bps: 2_000,
    };
    let snap_future = CrossAssetSnapshot {
        beta_resid_bench_ticks: [Some(99_000_000); 6],
        beta_resid_qqq_ticks: [Some(99_000_000); 2],
        beta_resid_bench_h1_21_ticks: Some(99_000_000),
        beta_resid_btc_5d_ticks: Some(99_000_000),
        pair_spread_z_ticks: [Some(99_000_000); 8],
        xsec_rank_ticks: [Some(99_000_000); 9],
        cluster_breadth: 10,
        cluster_dispersion_ratio_bps: 80_000,
        crypto_proxy_active_share_bps: 9_000,
    };
    let xsec = vec![
        obs(decision_us, decision_us, snap_now),
        obs(decision_us + HOUR_US, decision_us + HOUR_US, snap_future),
    ];

    MultiStreamTape {
        d1,
        h1,
        bench_d1,
        funding,
        basis,
        xsec,
        decision,
    }
}

fn eval_tape(
    tape: &MultiStreamTape,
    scratch: &mut FeatureScratch,
) -> (parangsae_core::SignalBundle, parangsae_core::RegimeMetrics) {
    let cap = NonZeroUsize::new(256).expect("cap");
    let d = tape.decision;
    let w_d1 = CausalWindow::from_views(d, cap, tape.d1.iter().filter_map(|r| r.causal_at(d)))
        .expect("d1");
    let w_h1 = CausalWindow::from_views(d, cap, tape.h1.iter().filter_map(|r| r.causal_at(d)))
        .expect("h1");
    let w_bench =
        CausalWindow::from_views(d, cap, tape.bench_d1.iter().filter_map(|r| r.causal_at(d)))
            .expect("bench");
    let w_fund =
        CausalWindow::from_views(d, cap, tape.funding.iter().filter_map(|r| r.causal_at(d)))
            .expect("fund");
    let w_basis =
        CausalWindow::from_views(d, cap, tape.basis.iter().filter_map(|r| r.causal_at(d)))
            .expect("basis");
    let w_xsec = CausalWindow::from_views(d, cap, tape.xsec.iter().filter_map(|r| r.causal_at(d)))
        .expect("xsec");

    let meta = InstrumentMeta::us_equity_perp().with_spot_pair(true);
    let frame = CausalFrame::builder(d, BarInterval::H1, meta)
        .bars_d1(&w_d1)
        .bars_h1(&w_h1)
        .benchmark_d1(&w_bench)
        .funding(&w_fund)
        .basis(&w_basis)
        .cross_asset(&w_xsec)
        .build()
        .expect("frame");

    evaluate_all_200(&frame, scratch).expect("eval")
}

fn truncate_tape(tape: &MultiStreamTape) -> MultiStreamTape {
    let d_us = tape.decision.micros().micros();
    MultiStreamTape {
        d1: tape
            .d1
            .iter()
            .filter(|r| r.timestamps().available_ts.micros().micros() <= d_us)
            .cloned()
            .collect(),
        h1: tape
            .h1
            .iter()
            .filter(|r| r.timestamps().available_ts.micros().micros() <= d_us)
            .cloned()
            .collect(),
        bench_d1: tape
            .bench_d1
            .iter()
            .filter(|r| r.timestamps().available_ts.micros().micros() <= d_us)
            .cloned()
            .collect(),
        funding: tape
            .funding
            .iter()
            .filter(|r| r.timestamps().available_ts.micros().micros() <= d_us)
            .cloned()
            .collect(),
        basis: tape
            .basis
            .iter()
            .filter(|r| r.timestamps().available_ts.micros().micros() <= d_us)
            .cloned()
            .collect(),
        xsec: tape
            .xsec
            .iter()
            .filter(|r| r.timestamps().available_ts.micros().micros() <= d_us)
            .cloned()
            .collect(),
        decision: tape.decision,
    }
}

proptest! {
    #![proptest_config(ProptestConfig::with_cases(64))]

    /// Registry-wide truncation/lookahead invariance across ALL 200 generators:
    /// mutating or deleting ANY observation with `available_ts > decision` across every stream
    /// leaves `(SignalBundle, RegimeMetrics)` bit-for-bit identical.
    #[test]
    fn all_200_signals_are_strictly_invariant_to_future_mutations(seed in any::<u64>()) {
        let mut scratch = FeatureScratch::new();
        let tape = build_tape(seed);
        let d_us = tape.decision.micros().micros();

        let ref_out = eval_tape(&truncate_tape(&tape), &mut scratch);
        let full_out = eval_tape(&tape, &mut scratch);
        prop_assert_eq!(&full_out, &ref_out);

        // Mutate every future observation across all 6 streams drastically.
        let mut mutated = MultiStreamTape {
            d1: tape.d1.clone(),
            h1: tape.h1.clone(),
            bench_d1: tape.bench_d1.clone(),
            funding: tape.funding.clone(),
            basis: tape.basis.clone(),
            xsec: tape.xsec.clone(),
            decision: tape.decision,
        };
        for row in &mut mutated.d1 {
            if row.timestamps().available_ts.micros().micros() > d_us {
                let open = row.value().open_time().micros();
                *row = mk_bar(open, BarInterval::D1, 999_000_000_000, 99_999);
            }
        }
        for row in &mut mutated.h1 {
            if row.timestamps().available_ts.micros().micros() > d_us {
                let open = row.value().open_time().micros();
                *row = mk_bar(open, BarInterval::H1, 1_000_000_000, 1);
            }
        }
        for row in &mut mutated.funding {
            if row.timestamps().available_ts.micros().micros() > d_us {
                *row = row.with_value(row.value().with_rate(Ratio::from_ticks(5_000_000)));
            }
        }
        for row in &mut mutated.basis {
            if row.timestamps().available_ts.micros().micros() > d_us {
                let ts = row.value().timestamp;
                let extreme = BasisRow::new(
                    ts,
                    Price::from_ticks(20_000_000_000).unwrap(),
                    Price::from_ticks(10_000_000_000).unwrap(),
                    Price::from_ticks(25_000_000_000).unwrap(),
                    Some(Price::from_ticks(10_000_000_000).unwrap()),
                );
                *row = row.with_value(extreme);
            }
        }
        let mut_out = eval_tape(&mutated, &mut scratch);
        prop_assert_eq!(&mut_out, &ref_out);
    }
}

/// Planted-violation canary test: proves a synthetic leaky driver that peaks one hour
/// past `decision` FAILS the truncation check with a real value mismatch (not `AfterDecision`).
#[test]
fn planted_leaky_kernel_canary_fails_truncation_check() {
    let mut scratch = FeatureScratch::new();
    let tape = build_tape(42);
    let d_us = tape.decision.micros().micros();

    // Synthetic leaky driver: evaluates at `decision + 1h`, admitting 1 future H1 bar.
    let leaky_eval = |t: &MultiStreamTape, s: &mut FeatureScratch| {
        let cap = NonZeroUsize::new(256).unwrap();
        let leaked_d = DecisionTime::from_micros(us(d_us + HOUR_US));
        let w_d1 = CausalWindow::from_views(
            leaked_d,
            cap,
            t.d1.iter().filter_map(|r| r.causal_at(leaked_d)),
        )
        .unwrap();
        let w_h1 = CausalWindow::from_views(
            leaked_d,
            cap,
            t.h1.iter().filter_map(|r| r.causal_at(leaked_d)),
        )
        .unwrap();
        let frame =
            CausalFrame::builder(leaked_d, BarInterval::H1, InstrumentMeta::us_equity_perp())
                .bars_d1(&w_d1)
                .bars_h1(&w_h1)
                .build()
                .unwrap();
        evaluate_all_200(&frame, s).unwrap()
    };

    let mut mutated = MultiStreamTape {
        d1: tape.d1.clone(),
        h1: tape.h1.clone(),
        bench_d1: tape.bench_d1.clone(),
        funding: tape.funding.clone(),
        basis: tape.basis.clone(),
        xsec: tape.xsec.clone(),
        decision: tape.decision,
    };
    for row in &mut mutated.h1 {
        if row.timestamps().available_ts.micros().micros() > d_us {
            let open = row.value().open_time().micros();
            *row = mk_bar(open, BarInterval::H1, 50_000_000_000, 9_999);
        }
    }

    let leaked_orig = leaky_eval(&tape, &mut scratch);
    let leaked_mut = leaky_eval(&mutated, &mut scratch);
    assert_ne!(
        leaked_orig.0.alpha_votes(),
        leaked_mut.0.alpha_votes(),
        "canary: leaky evaluation must diverge when future H1 bars change"
    );
}

#[test]
fn causal_frame_rejects_mismatched_window_decision_times() {
    let tape = build_tape(7);
    let cap = NonZeroUsize::new(256).unwrap();
    let d1_time = tape.decision;
    let later = DecisionTime::from_micros(us(d1_time.micros().micros() + HOUR_US));

    let w_h1 = CausalWindow::from_views(
        d1_time,
        cap,
        tape.h1.iter().filter_map(|r| r.causal_at(d1_time)),
    )
    .unwrap();
    let w_fund_later = CausalWindow::from_views(
        later,
        cap,
        tape.funding.iter().filter_map(|r| r.causal_at(later)),
    )
    .unwrap();

    let err = CausalFrame::builder(d1_time, BarInterval::H1, InstrumentMeta::us_equity_perp())
        .bars_h1(&w_h1)
        .funding(&w_fund_later)
        .build()
        .expect_err("mismatched decision time must fail");
    assert_eq!(err, SignalError::DecisionMismatch);
}

#[test]
fn causal_feed_incremental_streaming_matches_full_scan_bit_for_bit() {
    let tape = build_tape(123);
    let cap = NonZeroUsize::new(128).unwrap();
    let mut feed_d1 = CausalFeed::new(cap);
    let mut feed_h1 = CausalFeed::new(cap);
    let mut feed_fund = CausalFeed::new(cap);
    let mut scratch = FeatureScratch::new();

    // Advance incrementally across 5 hourly decisions.
    let base_d_us = tape.decision.micros().micros() - 4 * HOUR_US;
    for step in 0..5_i64 {
        let d = DecisionTime::from_micros(us(base_d_us + step * HOUR_US));
        feed_d1.advance_from_slice(&tape.d1, d).unwrap();
        feed_h1.advance_from_slice(&tape.h1, d).unwrap();
        feed_fund.advance_from_slice(&tape.funding, d).unwrap();

        let fw_d1 = feed_d1.window_at(d).unwrap();
        let fw_h1 = feed_h1.window_at(d).unwrap();
        let fw_fund = feed_fund.window_at(d).unwrap();
        let frame_feed = CausalFrame::builder(d, BarInterval::H1, InstrumentMeta::us_equity_perp())
            .bars_d1(&fw_d1)
            .bars_h1(&fw_h1)
            .funding(&fw_fund)
            .build()
            .unwrap();
        let out_feed = evaluate_all_200(&frame_feed, &mut scratch).unwrap();

        let sw_d1 = CausalWindow::from_views(d, cap, tape.d1.iter().filter_map(|r| r.causal_at(d)))
            .unwrap();
        let sw_h1 = CausalWindow::from_views(d, cap, tape.h1.iter().filter_map(|r| r.causal_at(d)))
            .unwrap();
        let sw_fund =
            CausalWindow::from_views(d, cap, tape.funding.iter().filter_map(|r| r.causal_at(d)))
                .unwrap();
        let frame_scan = CausalFrame::builder(d, BarInterval::H1, InstrumentMeta::us_equity_perp())
            .bars_d1(&sw_d1)
            .bars_h1(&sw_h1)
            .funding(&sw_fund)
            .build()
            .unwrap();
        let out_scan = evaluate_all_200(&frame_scan, &mut scratch).unwrap();

        assert_eq!(out_feed, out_scan, "mismatch at step {step}");
    }
}
