//! Family 2 (`CrossAssetRelative`, IDs `54..=79`) plus `SignalId(95)` (`fund_xsec_active_rank`):
//! `BetaResidualDrift`, `PairSpreadZ`, `CrossSectionalRank`.

use libm::tanh;
use parangsae_core::{AbstainReason, TradFiSession};

use crate::frame::AssetCluster;
use crate::kernels::RawAlpha;
use crate::slab::FeatureSlab;

/// IDs `54..=63` (`variant 0..=9`): `sign_mode * tanh(resid_z / scale)`.
pub(crate) fn eval_beta_residual_drift(slab: &FeatureSlab, variant: u8) -> RawAlpha {
    let (resid, sign_mode, scale) = match variant {
        // 54..=59: vs primary benchmark
        0 => (slab.beta_resid_bench[2], 1.0, 2.0), // 5d mom
        1 => (slab.beta_resid_bench[3], 1.0, 2.0), // 10d mom
        2 => (slab.beta_resid_bench[4], 1.0, 2.0), // 20d mom
        3 => (slab.beta_resid_bench[5], 1.0, 2.0), // 60d mom
        4 => (slab.beta_resid_bench[0], -1.0, 2.0), // 1d rev
        5 => (slab.beta_resid_bench[1], -1.0, 2.0), // 3d rev
        // 60..=61: vs QQQ (equity cluster only)
        6 => {
            if !slab.asset_cluster.is_equity_or_index() {
                return RawAlpha::Abstain(AbstainReason::NotApplicableAssetClass);
            }
            (slab.beta_resid_qqq[1], 1.0, 2.0)
        }
        7 => {
            if !slab.asset_cluster.is_equity_or_index() {
                return RawAlpha::Abstain(AbstainReason::NotApplicableAssetClass);
            }
            (slab.beta_resid_qqq[0], -1.0, 2.0)
        }
        // 62: H1 21-bar resid vs benchmark
        8 => {
            if !slab.session.is_tradeable() {
                return RawAlpha::Abstain(AbstainReason::SessionClosed);
            }
            (slab.beta_resid_bench_h1_21, 1.0, 2.0)
        }
        // 63: Crypto-beta residual (CryptoProxyEquity only)
        9 => {
            if slab.asset_cluster != AssetCluster::CryptoProxyEquity {
                return RawAlpha::Abstain(AbstainReason::NotApplicableAssetClass);
            }
            (slab.beta_resid_btc_5d, 1.0, 2.0)
        }
        _ => return RawAlpha::Abstain(AbstainReason::InvalidFeature),
    };
    let Some(z) = resid else {
        return RawAlpha::Abstain(AbstainReason::Warmup);
    };
    if !z.is_finite() {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    RawAlpha::Score(sign_mode * tanh(z / scale))
}

/// IDs `64..=71` (`variant 0..=7`): `sign_mode * tanh(pair_z / 2.0)`.
pub(crate) fn eval_pair_spread_z(slab: &FeatureSlab, variant: u8) -> RawAlpha {
    let idx = usize::from(variant);
    if idx >= 8 {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    // Check asset-class applicability before reading pair z
    let applicable = match variant {
        0..=2 | 6 => slab.asset_cluster == AssetCluster::PreciousMetals,
        3..=5 => slab.asset_cluster == AssetCluster::Energy,
        7 => slab.asset_cluster.is_equity_or_index(),
        _ => false,
    };
    if !applicable {
        return RawAlpha::Abstain(AbstainReason::NotApplicableAssetClass);
    }
    let Some(z) = slab.pair_spread_z[idx] else {
        return RawAlpha::Abstain(AbstainReason::NotApplicableAssetClass);
    };
    if !z.is_finite() {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    let sign_mode = match variant {
        2 | 7 => 1.0, // momentum variants (ID 66, ID 71)
        _ => -1.0,    // mean-reversion variants (IDs 64, 65, 67, 68, 69, 70)
    };
    RawAlpha::Score(sign_mode * tanh(z / 2.0))
}

/// IDs `72..=79` (`variant 0..=7`) and ID `95` (`variant 8`, `fund_xsec_active_rank`).
pub(crate) fn eval_cross_sectional_rank(slab: &FeatureSlab, variant: u8) -> RawAlpha {
    let idx = usize::from(variant);
    if idx >= 9 {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    // ID 95 belongs to Family 3B funding: check funding feed & dividend mask first
    if variant == 8 {
        if !slab.has_funding_feed {
            return RawAlpha::Abstain(AbstainReason::NoFundingFeed);
        }
        if slab.session == TradFiSession::SpecialDividendWindow || slab.has_special_dividend_funding
        {
            return RawAlpha::Abstain(AbstainReason::SpecialDividendMasked);
        }
    }
    // IDs 76 & 77 require active RTH session
    if (variant == 4 || variant == 5) && !slab.session.is_tradeable() {
        return RawAlpha::Abstain(AbstainReason::SessionClosed);
    }
    if slab.cluster_breadth < 4 {
        return RawAlpha::Abstain(AbstainReason::InsufficientBreadth);
    }
    let Some(rank_val) = slab.xsec_rank[idx] else {
        return RawAlpha::Abstain(AbstainReason::Warmup);
    };
    if !rank_val.is_finite() {
        return RawAlpha::Abstain(AbstainReason::InvalidFeature);
    }
    // Sign conventions: rev1 (4), rev3 (5), fund72h (8) are contrarian (-1); others +1.
    let mut score = match variant {
        4 | 5 | 8 => -rank_val,
        _ => rank_val,
    };
    // ID 77 (`xsec_rev_3d_cluster`) applies CryptoProxy cap scaling directly if > 25% share
    if variant == 5
        && slab.asset_cluster == AssetCluster::CryptoProxyEquity
        && slab.crypto_proxy_active_share_bps > 2_500
    {
        score *= 2_500.0 / f64::from(slab.crypto_proxy_active_share_bps);
    }
    RawAlpha::Score(score.clamp(-1.0, 1.0))
}
