mod common;

use std::collections::BTreeMap;

use common::{bar, base_config, inst, qt, sym};
use parangsae_backtestkit::{
    apply_cluster_caps, apply_turnover_cap, causal_vol_target_weight_bps, half_kelly_tail_cap_bps,
    AccountRegime, BacktestEngine, CausalContext, CausalVolTargetConfig, ClusterCapLimits,
    FrictionConfig, HalfKellyConfig, MarketDataStore, OrderCommand, OrderId, OrderType,
    PortfolioSnapshot, SarShadowRestart, SarState, Strategy, TimeInForce,
};
use parangsae_core::{AssetCluster, Side};
use proptest::prelude::*;

#[test]
fn bt100_causal_vol_target_scales_down_in_high_vol() {
    let cfg = CausalVolTargetConfig {
        target_annual_vol_bps: 1_000, // 10%
        min_realized_vol_bps: 200,
        max_leverage_bps: 20_000,
        annual_factor: 252,
    };
    let calm = vec![10i64, -10, 10, -10, 10, -10];
    let stormy = vec![200i64, -200, 200, -200, 200, -200];
    let w_calm = causal_vol_target_weight_bps(cfg, &calm).expect("calm");
    let w_stormy = causal_vol_target_weight_bps(cfg, &stormy).expect("stormy");
    assert!(w_calm > w_stormy);
}

#[test]
fn bt101_low_vol_pinning_guard_caps_weight() {
    let cfg = CausalVolTargetConfig {
        target_annual_vol_bps: 1_000,
        min_realized_vol_bps: 500, // 5% floor
        max_leverage_bps: 20_000,
        annual_factor: 252,
    };
    let flat = vec![0i64; 10];
    let w = causal_vol_target_weight_bps(cfg, &flat).expect("flat");
    // 1000 / 500 = 2.0x -> 20_000 bps (never infinite!)
    assert_eq!(w, 20_000);
}

#[test]
fn bt102_cluster_cap_enforces_crypto_proxy_and_commodities_sleeves() {
    let mut targets = BTreeMap::new();
    targets.insert(sym("MSTR"), 3_000);
    targets.insert(sym("COIN"), 2_000); // 50% crypto proxy > 25% cap
    targets.insert(sym("XAU"), 3_000);
    targets.insert(sym("CL"), 3_000); // 60% commodities > 40% cap
    let mut clusters = BTreeMap::new();
    clusters.insert(sym("MSTR"), AssetCluster::CryptoProxy);
    clusters.insert(sym("COIN"), AssetCluster::CryptoProxy);
    clusters.insert(sym("XAU"), AssetCluster::PreciousMetals);
    clusters.insert(sym("CL"), AssetCluster::Energy);
    let limits = ClusterCapLimits {
        max_gross_bps: 10_000,
        max_net_bps: 10_000,
        crypto_proxy_cap_bps: 2_500,
        us_equity_beta_cap_bps: 4_000,
        commodities_cap_bps: 4_000,
        broad_index_cap_bps: 10_000,
    };
    let capped = apply_cluster_caps(&targets, &clusters, limits).expect("capped");
    assert!(capped[&sym("MSTR")] + capped[&sym("COIN")] <= 2_500);
    assert!(capped[&sym("XAU")] + capped[&sym("CL")] <= 4_000);
}

#[test]
fn bt103_gross_and_net_caps_enforced() {
    let mut targets = BTreeMap::new();
    targets.insert(sym("SPY"), 8_000);
    targets.insert(sym("QQQ"), 8_000);
    let mut clusters = BTreeMap::new();
    clusters.insert(sym("SPY"), AssetCluster::BroadIndex);
    clusters.insert(sym("QQQ"), AssetCluster::BroadIndex);
    let limits = ClusterCapLimits {
        max_gross_bps: 10_000,
        max_net_bps: 5_000,
        crypto_proxy_cap_bps: 2_500,
        us_equity_beta_cap_bps: 4_000,
        commodities_cap_bps: 4_000,
        broad_index_cap_bps: 20_000,
    };
    let capped = apply_cluster_caps(&targets, &clusters, limits).expect("capped");
    let gross: i64 = capped.values().map(|v| v.abs()).sum();
    let net: i64 = capped.values().sum();
    assert!(gross <= 10_000);
    assert!(net <= 5_000);
}

#[test]
fn bt104_turnover_cap_scales_delta_proportionally() {
    let mut cur = BTreeMap::new();
    cur.insert(sym("SPY"), 0);
    cur.insert(sym("GLD"), 0);
    let mut tgt = BTreeMap::new();
    tgt.insert(sym("SPY"), 6_000);
    tgt.insert(sym("GLD"), 4_000); // total delta = 10_000
    let out = apply_turnover_cap(&cur, &tgt, 2_000).expect("cap");
    let realized_turnover: i64 = out.values().map(|v| v.abs()).sum();
    assert!(realized_turnover <= 2_000);
    assert_eq!(out[&sym("SPY")], 1_200);
    assert_eq!(out[&sym("GLD")], 800);
}

#[test]
fn bt105_half_kelly_tail_cap_picks_tightest_bound() {
    let w = half_kelly_tail_cap_bps(HalfKellyConfig {
        expected_excess_bps: 1_000,
        variance_bps_sq: 100_000, // 0.5*1000*10000/100000 = 50 bps
        max_tail_loss_bps: 2_000,
        risk_budget_bps: 200, // 200*10000/2000 = 1000 bps
        max_weight_bps: 5_000,
    })
    .expect("ok");
    assert_eq!(w, 50);

    let w_tail = half_kelly_tail_cap_bps(HalfKellyConfig {
        expected_excess_bps: 10_000,
        variance_bps_sq: 1_000, // very large Kelly
        max_tail_loss_bps: 2_000,
        risk_budget_bps: 100, // tail cap = 500 bps
        max_weight_bps: 5_000,
    })
    .expect("tail");
    assert_eq!(w_tail, 500);
}

#[test]
fn bt106_sar_shadow_restart_halts_and_recovers() {
    let mut sar = SarShadowRestart::new(10_000, 1_000, 500); // halt -10%, recover +5% off trough
    assert_eq!(sar.step(9_500), SarState::Active);
    assert_eq!(sar.step(9_000), SarState::ShadowPaused);
    assert_eq!(sar.step(8_000), SarState::ShadowPaused); // lower trough
    assert_eq!(sar.step(8_300), SarState::ShadowPaused); // +3.75% not enough
    assert_eq!(sar.step(8_400), SarState::Active); // +5.0% recovers!
}

#[test]
fn bt107_vol_target_zero_annual_factor_fails_closed() {
    let cfg = CausalVolTargetConfig {
        target_annual_vol_bps: 1_000,
        min_realized_vol_bps: 200,
        max_leverage_bps: 20_000,
        annual_factor: 0,
    };
    assert!(causal_vol_target_weight_bps(cfg, &[10, -10]).is_err());
}

#[test]
fn bt108_half_kelly_negative_expected_excess_returns_zero() {
    let w = half_kelly_tail_cap_bps(HalfKellyConfig {
        expected_excess_bps: -50,
        variance_bps_sq: 1_000,
        max_tail_loss_bps: 500,
        risk_budget_bps: 100,
        max_weight_bps: 5_000,
    })
    .expect("ok");
    assert_eq!(w, 0);
}

struct AlternatingStrategy {
    next_id: u64,
}

impl Strategy for AlternatingStrategy {
    fn on_bar_close(
        &mut self,
        ctx: &CausalContext<'_>,
        _portfolio: &PortfolioSnapshot,
    ) -> Vec<OrderCommand> {
        let id = self.next_id;
        self.next_id += 1;
        let side = if ctx.bar_idx() % 2 == 0 {
            Side::Buy
        } else {
            Side::Sell
        };
        vec![OrderCommand::Submit {
            id: OrderId(id),
            symbol: sym("SPY"),
            side,
            order_type: OrderType::Market,
            tif: TimeInForce::Day,
            qty: qt(2),
        }]
    }
}

proptest! {
    #[test]
    fn bt109_prop_shadow_conservation_and_determinism(
        slip_bps in 0u32..50,
        fee_bps in 0u32..30,
        steps in 4usize..20,
        seed_price in 50i64..200,
    ) {
        let mut bars = Vec::with_capacity(steps);
        let mut price = seed_price;
        for i in 0..steps {
            let delta = if i % 3 == 0 { 2 } else { -1 };
            let open = (price + delta).max(20);
            let close = (open + if i % 2 == 0 { 1 } else { -1 }).max(20);
            let high = open.max(close) + 2;
            let low = (open.min(close) - 2).max(10);
            let day = (i as u8) + 1;
            let date_str = format!("2024-01-{day:02}");
            bars.push(bar(
                "SPY",
                &date_str,
                i as i64,
                [open, high, low, close, 1000],
            ));
            price = close;
        }
        let store = MarketDataStore::build(
            vec![inst("SPY", "2020-01-01")],
            bars,
            false,
            false,
            true,
        ).expect("store");
        let mut cfg = base_config(50_000);
        cfg.friction = FrictionConfig::fixed_bps(slip_bps, fee_bps);
        cfg.regime = AccountRegime::reg_t_standard(500, 0, 0);
        cfg.max_shadow_drift_ticks = 0;

        let r1 = BacktestEngine::run(&cfg, &store, &mut AlternatingStrategy { next_id: 1 }).expect("r1");
        let r2 = BacktestEngine::run(&cfg, &store, &mut AlternatingStrategy { next_id: 1 }).expect("r2");
        prop_assert_eq!(r1.conservation_max_drift_ticks, 0);
        prop_assert_eq!(r1.equity_curve, r2.equity_curve);
        prop_assert_eq!(r1.fills.len(), r2.fills.len());
    }
}
