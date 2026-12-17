//! Hot-path zero-allocation proof using a custom counting `#[global_allocator]`.
//!
//! Proves:
//! 1. The counting allocator is genuinely live (a deliberate `Box::new` increments the counter).
//! 2. `evaluate_all_200` with a warmed `FeatureScratch` performs **0** heap allocations.
//! 3. `evaluate_all_200_into` across 100 consecutive bars performs **0** heap allocations.
//! 4. `evaluate_slab` across 100 consecutive bars performs **0** heap allocations.

use std::alloc::{GlobalAlloc, Layout, System};
use std::num::NonZeroUsize;
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};

use parangsae_core::{
    AvailableTs, BarInterval, DecisionTime, EventTs, Notional, Observation, Price, Qty, Ratio,
    ReceivedTs, ResampledBar, Timestamps, UtcMicros,
};
use parangsae_signals::{
    basis_observation, evaluate_all_200, evaluate_all_200_into, evaluate_slab,
    extract_feature_slab, funding_observation, BasisRow, CausalFrame, CausalWindow,
    CrossAssetSnapshot, FeatureScratch, InstrumentMeta,
};

struct CountingAlloc;

static COUNTING_ENABLED: AtomicBool = AtomicBool::new(false);
static ALLOC_COUNT: AtomicUsize = AtomicUsize::new(0);
static ALLOC_BYTES: AtomicUsize = AtomicUsize::new(0);

#[allow(unsafe_code)]
unsafe impl GlobalAlloc for CountingAlloc {
    unsafe fn alloc(&self, layout: Layout) -> *mut u8 {
        if COUNTING_ENABLED.load(Ordering::Relaxed) {
            ALLOC_COUNT.fetch_add(1, Ordering::Relaxed);
            ALLOC_BYTES.fetch_add(layout.size(), Ordering::Relaxed);
        }
        unsafe { System.alloc(layout) }
    }

    unsafe fn dealloc(&self, ptr: *mut u8, layout: Layout) {
        unsafe { System.dealloc(ptr, layout) }
    }

    unsafe fn realloc(&self, ptr: *mut u8, layout: Layout, new_size: usize) -> *mut u8 {
        if COUNTING_ENABLED.load(Ordering::Relaxed) {
            ALLOC_COUNT.fetch_add(1, Ordering::Relaxed);
            ALLOC_BYTES.fetch_add(new_size, Ordering::Relaxed);
        }
        unsafe { System.realloc(ptr, layout, new_size) }
    }
}

#[global_allocator]
static GLOBAL: CountingAlloc = CountingAlloc;

fn measure_allocs<F: FnOnce() -> R, R>(f: F) -> (R, usize, usize) {
    ALLOC_COUNT.store(0, Ordering::SeqCst);
    ALLOC_BYTES.store(0, Ordering::SeqCst);
    COUNTING_ENABLED.store(true, Ordering::SeqCst);
    let result = f();
    COUNTING_ENABLED.store(false, Ordering::SeqCst);
    let count = ALLOC_COUNT.load(Ordering::SeqCst);
    let bytes = ALLOC_BYTES.load(Ordering::SeqCst);
    (result, count, bytes)
}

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

fn mk_bar(open_us: i64, interval: BarInterval, px: i64) -> Observation<ResampledBar> {
    let qv = Notional::from_ticks(5_000_000_i64 * 100_000_000).expect("qv");
    let tb = Notional::from_ticks(2_750_000_i64 * 100_000_000).expect("tb");
    let bar = ResampledBar::new_with_flow(
        us(open_us),
        interval,
        Price::from_ticks(px).expect("o"),
        Price::from_ticks(px + 200_000_000).expect("h"),
        Price::from_ticks(px - 150_000_000).expect("l"),
        Price::from_ticks(px + 50_000_000).expect("c"),
        Qty::from_ticks(5_000 * 100_000_000).expect("qty"),
        120,
        Some(qv),
        Some(tb),
    )
    .expect("bar");
    obs(open_us, open_us + interval.micros(), bar)
}

#[test]
fn hot_path_zero_heap_allocations_verified() {
    // 1. Canary: prove the counting allocator genuinely observes heap allocations.
    let (boxed, canary_allocs, canary_bytes) = measure_allocs(|| Box::new([42_u8; 128]));
    assert_eq!(boxed[0], 42);
    assert!(
        canary_allocs >= 1 && canary_bytes >= 128,
        "counting allocator canary failed: allocs={canary_allocs}, bytes={canary_bytes}"
    );
    drop(boxed);

    // 2. Build a realistic multi-stream frame outside the measured region.
    let day_base_us: i64 = 1_784_073_600 * 1_000_000;
    let decision_us = day_base_us + 18 * HOUR_US;
    let decision = DecisionTime::from_micros(us(decision_us));

    let d1_rows: Vec<_> = (0..130_i64)
        .map(|i| {
            mk_bar(
                day_base_us - (130 - i) * DAY_US,
                BarInterval::D1,
                100_000_000_000 + i * 100_000_000,
            )
        })
        .collect();
    let h1_rows: Vec<_> = (0..180_i64)
        .map(|i| {
            mk_bar(
                decision_us - (180 - i) * HOUR_US,
                BarInterval::H1,
                113_000_000_000 + i * 10_000_000,
            )
        })
        .collect();
    let slot_8h = 8 * HOUR_US;
    let f_end = ((decision_us - 120_000_000) / slot_8h) * slot_8h;
    let fund_rows: Vec<_> = (0..64_i64)
        .map(|i| {
            let ft = f_end - (63 - i) * slot_8h;
            funding_observation(
                us(ft),
                Ratio::from_ticks((i % 7 - 3) * 10_000 + 5_000),
                8,
                ReceivedTs::from_micros(us(ft)),
            )
            .unwrap()
        })
        .collect();
    let basis_rows: Vec<_> = (0..180_i64)
        .map(|i| {
            let ts = decision_us - (180 - i) * HOUR_US;
            basis_observation(
                BasisRow::new(
                    us(ts),
                    Price::from_ticks(115_000_000_000 + (i % 5) * 10_000_000).unwrap(),
                    Price::from_ticks(115_000_000_000).unwrap(),
                    Price::from_ticks(115_005_000_000).unwrap(),
                    Some(Price::from_ticks(114_995_000_000).unwrap()),
                ),
                AvailableTs::from_micros(us(ts)),
                ReceivedTs::from_micros(us(ts)),
            )
        })
        .collect();
    let xsec_rows = [obs(decision_us, decision_us, CrossAssetSnapshot::empty())];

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

    let frame = CausalFrame::builder(
        decision,
        BarInterval::H1,
        InstrumentMeta::us_equity_perp().with_spot_pair(true),
    )
    .bars_d1(&w_d1)
    .bars_h1(&w_h1)
    .funding(&w_fund)
    .basis(&w_basis)
    .cross_asset(&w_xsec)
    .build()
    .unwrap();

    // Warm FeatureScratch once before measuring.
    let mut scratch = FeatureScratch::new();
    let _warmup = evaluate_all_200_into(&frame, &mut scratch).unwrap();
    scratch.warm_bundle_buffers();

    // 3. `extract_feature_slab` across 100 consecutive calls -> 0 heap allocations!
    let (slab, allocs_extract, bytes_extract) = measure_allocs(|| {
        let mut last = None;
        for _ in 0..100 {
            last = Some(extract_feature_slab(&frame, &mut scratch).unwrap());
        }
        last.unwrap()
    });
    assert_eq!(
        allocs_extract, 0,
        "100x extract_feature_slab must perform 0 heap allocations (got {allocs_extract} allocs, {bytes_extract} bytes)"
    );

    // 4. `evaluate_slab` across 100 consecutive calls -> 0 heap allocations!
    let (_, allocs_slab, bytes_slab) = measure_allocs(|| {
        for _ in 0..100 {
            let ev = evaluate_slab(&slab);
            std::hint::black_box(ev);
        }
    });
    assert_eq!(
        allocs_slab, 0,
        "100x evaluate_slab must perform 0 heap allocations (got {allocs_slab} allocs, {bytes_slab} bytes)"
    );

    // 5. `evaluate_all_200_into` across 100 consecutive calls -> 0 heap allocations!
    let (last_eval, allocs_into, bytes_into) = measure_allocs(|| {
        let mut last = None;
        for _ in 0..100 {
            last = Some(evaluate_all_200_into(&frame, &mut scratch).unwrap());
        }
        last.unwrap()
    });
    assert_eq!(
        allocs_into, 0,
        "100x evaluate_all_200_into must perform 0 heap allocations (got {allocs_into} allocs, {bytes_into} bytes)"
    );

    // 6. `evaluate_all_200` with warm FeatureScratch performs 0 heap allocations
    //    end-to-end (including `parangsae_core::SignalBundle::new` via its presorted fast path).
    let pre_alpha = last_eval.alpha_votes.to_vec();
    let pre_rule = last_eval.rule_outputs.to_vec();
    let (_, allocs_core_bundle, bytes_core_bundle) = measure_allocs(|| {
        parangsae_core::SignalBundle::new(
            last_eval.decision_ts,
            last_eval.bar_close_time,
            last_eval.interval,
            last_eval.session,
            last_eval.funding_cadence,
            last_eval.regime_metrics,
            pre_alpha,
            pre_rule,
        )
        .unwrap()
    });
    assert_eq!(
        allocs_core_bundle, 0,
        "presorted SignalBundle::new must perform 0 heap allocations (got {allocs_core_bundle}/{bytes_core_bundle}B)"
    );

    scratch.warm_bundle_buffers();
    let (bundle_res, allocs_200, bytes_200) =
        measure_allocs(|| evaluate_all_200(&frame, &mut scratch));
    let (bundle, _metrics) = bundle_res.unwrap();
    assert_eq!(bundle.alpha_votes().len(), 184);
    assert_eq!(bundle.rule_outputs().len(), 16);
    assert_eq!(
        allocs_200, 0,
        "evaluate_all_200 with warm FeatureScratch must perform 0 heap allocations (got {allocs_200}/{bytes_200}B)"
    );
    assert_eq!(bytes_200, 0);
}
