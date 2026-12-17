//! Independent stateful property-based proof suite for `PmCarryLedger`.
//!
//! Verifies after every single transition across randomized operation sequences:
//! 1. 0-tick double-entry sub-wallet and cash conservation.
//! 2. 0-tick mark-to-market equity conservation and flat-account closure.
//! 3. Conservative rounding monotonicity against an exact `i128` rational shadow
//!    ledger (0 phantom profit, including round-trip and split sub-additivity).
//! 4. Bit-for-bit transactional rollback on every `Err(...)`.
//! 5. Rejection of `Price(0)` on spot fills, perp fills, funding, special
//!    dividends, and mark valuations.

use std::collections::BTreeMap;

use parangsae_core::{Price, Qty, Ratio, Side, Symbol, SCALE};
use parangsae_sim::pm_carry::{
    PmCarryLedger, PmFeeSchedule, PmInterestBasis, PmMarks, PmMmr, PmSymbolSpec,
};
use parangsae_sim::{Cash, FeeBps};
use proptest::prelude::*;

const BPS: i128 = 10_000;
const D: i128 = SCALE * SCALE * BPS; // 10^20, exact common denominator for all rational ops
const SYMBOLS: [&str; 3] = ["BTCUSDT", "ETHUSDT", "SOLUSDT"];

fn proof_proptest_config() -> ProptestConfig {
    ProptestConfig {
        failure_persistence: None,
        ..ProptestConfig::default()
    }
}

fn sym(name: &str) -> Symbol {
    Symbol::new(name).expect("valid symbol")
}

fn price(ticks: i64) -> Price {
    Price::from_ticks(ticks).expect("non-negative price")
}

fn qty(ticks: i64) -> Qty {
    Qty::from_ticks(ticks).expect("non-negative qty")
}

fn div_floor_i128(num: i128, den: i128) -> i128 {
    num.div_euclid(den)
}

fn round_away_from_zero(num: i128, den: i128) -> i128 {
    let q = num / den;
    let r = num % den;
    if r == 0 {
        q
    } else if num > 0 {
        q + 1
    } else {
        q - 1
    }
}

/// Exact rational number `whole + frac / D` with `0 <= frac < D`, measured in
/// raw `10^-8` USDT ticks. Avoids multiplying `whole` by `D` so large balances
/// never overflow `i128`.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
struct ExactTicks {
    whole: i128,
    frac: i128,
}

impl ExactTicks {
    const fn from_i64(ticks: i64) -> Self {
        Self {
            whole: ticks as i128,
            frac: 0,
        }
    }

    /// Adds `num / den` ticks where `den > 0` divides `D`.
    fn add_ratio(&mut self, num: i128, den: i128) {
        debug_assert!(den > 0 && D % den == 0);
        let q = num.div_euclid(den);
        let r = num.rem_euclid(den);
        let scale = D / den;
        self.whole += q;
        self.frac += r * scale;
        if self.frac >= D {
            self.whole += self.frac / D;
            self.frac %= D;
        }
    }

    fn sub_ratio(&mut self, num: i128, den: i128) {
        self.add_ratio(-num, den);
    }

    fn add_exact(&mut self, other: Self) {
        self.whole += other.whole;
        self.frac += other.frac;
        if self.frac >= D {
            self.whole += 1;
            self.frac -= D;
        }
    }

    fn is_negative(self) -> bool {
        self.whole < 0
    }

    fn neg(self) -> Self {
        if self.frac == 0 {
            Self {
                whole: -self.whole,
                frac: 0,
            }
        } else {
            Self {
                whole: -self.whole - 1,
                frac: D - self.frac,
            }
        }
    }

    /// Returns `self >= rhs` (i.e. `rhs <= self`).
    fn ge_integer(self, rhs: i64) -> bool {
        self.whole >= i128::from(rhs)
    }
}

/// Independent shadow state tracking both:
/// - exact integer ledger logs (to assert 0-tick double-entry conservation), and
/// - exact unrounded rational balances (to assert 0 phantom profit).
#[derive(Clone, Debug)]
struct ShadowAccount {
    initial_usdt: i128,
    // Integer double-entry accumulators (0-tick exact against ledger).
    spot_buy_cost_sum: i128,
    spot_sell_proceeds_sum: i128,
    spot_fees_sum: i128,
    perp_fees_sum: i128,
    spot_dividends_sum: i128,
    perp_funding_sum: i128,
    cm_interest_sum: i128,
    um_interest_sum: i128,
    net_cm_to_um_transfers: i128,
    // Exact rational shadow (unrounded) for conservative-rounding proof.
    exact_cm: ExactTicks,
    exact_um: ExactTicks,
    exact_spot_qty: [i128; 3],
    exact_perp_short_qty: [i128; 3],
    exact_perp_short_proceeds_scaled: [i128; 3], // sum(open q*p) - sum(close q*p)
    exact_realized_perp: ExactTicks,
    // Spec copies for independent calculation.
    specs: [PmSymbolSpec; 3],
    hourly_rate: i128,
}

impl ShadowAccount {
    fn new(initial_usdt: i64, specs: [PmSymbolSpec; 3], hourly_rate: i64) -> Self {
        Self {
            initial_usdt: i128::from(initial_usdt),
            spot_buy_cost_sum: 0,
            spot_sell_proceeds_sum: 0,
            spot_fees_sum: 0,
            perp_fees_sum: 0,
            spot_dividends_sum: 0,
            perp_funding_sum: 0,
            cm_interest_sum: 0,
            um_interest_sum: 0,
            net_cm_to_um_transfers: 0,
            exact_cm: ExactTicks::from_i64(initial_usdt),
            exact_um: ExactTicks::from_i64(0),
            exact_spot_qty: [0; 3],
            exact_perp_short_qty: [0; 3],
            exact_perp_short_proceeds_scaled: [0; 3],
            exact_realized_perp: ExactTicks::default(),
            specs,
            hourly_rate: i128::from(hourly_rate),
        }
    }

    fn record_spot_fill(&mut self, idx: usize, side: Side, q: i64, p: i64, fee: i64) {
        let prod = i128::from(q) * i128::from(p);
        self.spot_fees_sum += i128::from(fee);
        match side {
            Side::Buy => {
                self.spot_buy_cost_sum += round_away_from_zero(prod, SCALE);
                self.exact_cm.sub_ratio(prod, SCALE);
                self.exact_cm.sub_ratio(i128::from(fee), 1);
                self.exact_spot_qty[idx] += i128::from(q);
            }
            Side::Sell => {
                self.spot_sell_proceeds_sum += prod / SCALE;
                self.exact_cm.add_ratio(prod, SCALE);
                self.exact_cm.sub_ratio(i128::from(fee), 1);
                self.exact_spot_qty[idx] -= i128::from(q);
            }
        }
    }

    fn record_perp_fill(&mut self, idx: usize, side: Side, q: i64, p: i64, fee: i64) {
        let prod = i128::from(q) * i128::from(p);
        self.perp_fees_sum += i128::from(fee);
        self.exact_um.sub_ratio(i128::from(fee), 1);
        match side {
            Side::Sell => {
                self.exact_perp_short_qty[idx] += i128::from(q);
                self.exact_perp_short_proceeds_scaled[idx] += prod;
            }
            Side::Buy => {
                self.exact_perp_short_qty[idx] -= i128::from(q);
                self.exact_perp_short_proceeds_scaled[idx] -= prod;
            }
        }
    }

    fn record_funding(&mut self, idx: usize, mark: i64, rate: i64, settled_credit: i64) {
        self.perp_funding_sum += i128::from(settled_credit);
        let exact_num = self.exact_perp_short_qty[idx] * i128::from(mark) * i128::from(rate);
        self.exact_um.add_ratio(exact_num, SCALE * SCALE);
    }

    fn record_special_dividend(
        &mut self,
        idx: usize,
        mark: i64,
        rate: i64,
        withholding_bps: u32,
        perp_cash: i64,
        spot_cash: i64,
    ) {
        self.perp_funding_sum += i128::from(perp_cash);
        self.spot_dividends_sum += i128::from(spot_cash);
        let exact_perp_num = self.exact_perp_short_qty[idx] * i128::from(mark) * i128::from(rate);
        self.exact_um.add_ratio(exact_perp_num, SCALE * SCALE);
        if rate < 0 && self.exact_spot_qty[idx] > 0 {
            let gross = self.exact_spot_qty[idx] * i128::from(mark) * (-i128::from(rate));
            let net_bps = BPS - i128::from(withholding_bps);
            self.exact_cm.add_ratio(gross * net_bps, D);
        }
    }

    fn record_transfer_cm_to_um(&mut self, amt: i64) {
        self.net_cm_to_um_transfers += i128::from(amt);
        self.exact_cm.sub_ratio(i128::from(amt), 1);
        self.exact_um.add_ratio(i128::from(amt), 1);
    }

    fn record_transfer_um_to_cm(&mut self, amt: i64) {
        self.net_cm_to_um_transfers -= i128::from(amt);
        self.exact_um.sub_ratio(i128::from(amt), 1);
        self.exact_cm.add_ratio(i128::from(amt), 1);
    }

    fn record_interest_1h(
        &mut self,
        marks: &PmMarks,
        um_free_threshold: i64,
        basis: PmInterestBasis,
        cm_charged: i64,
        um_charged: i64,
    ) {
        self.cm_interest_sum += i128::from(cm_charged);
        self.um_interest_sum += i128::from(um_charged);

        // Conservative upper-bound on exact 1h interest on exact shadow debt:
        // Since exact_cm >= ledger_cm and exact_um_eff >= ledger_um_eff, exact
        // shadow debt <= ledger debt. Rounding the exact shadow interest UP at
        // 10^-20 precision (if any) only makes exact_equity smaller, making
        // `ledger_equity <= exact_equity` an even stronger proof when it holds.
        // For exact_debt_whole + frac/D, 1h interest is (whole + frac/D) * rate / SCALE.
        // Taking `ceil` in 10^-20 ticks guarantees exact_shadow_equity <= true_real_equity.
        if self.exact_cm.is_negative() && self.hourly_rate > 0 {
            let debt = self.exact_cm.neg();
            let whole_part = debt.whole * self.hourly_rate;
            // debt.frac * rate / (D * SCALE) is < rate / SCALE < 1 in 10^-20 ticks;
            // adding 1 to the 10^-20 numerator bounds the tiny sub-10^-20 term above.
            let extra_d_ticks = (debt.frac * self.hourly_rate + SCALE - 1) / SCALE;
            self.exact_cm.sub_ratio(whole_part, SCALE);
            self.exact_cm.sub_ratio(extra_d_ticks, D);
        }

        let mut um_basis_val = self.exact_um;
        if matches!(basis, PmInterestBasis::IncludeUnrealizedUmPnl) {
            for (idx, name) in SYMBOLS.iter().enumerate() {
                if self.exact_perp_short_qty[idx] != 0 {
                    let (_, perp_mark) = marks[&sym(name)];
                    let unrl_scaled = self.exact_perp_short_proceeds_scaled[idx]
                        - self.exact_perp_short_qty[idx] * i128::from(perp_mark.ticks());
                    um_basis_val.add_ratio(unrl_scaled, SCALE);
                }
            }
        }
        // Notice: `exact_um` already incorporates exact_realized_perp through
        // `exact_perp_short_proceeds_scaled` when we include unrealized PnL;
        // for `RealizedWalletOnly`, `ledger.um_usdt_balance <= exact_um + exact_realized_perp`.
        // To avoid splitting realized vs unrealized in exact rational form, we
        // track exact total equity directly and bound 1h interest on the *ledger*
        // debt vs exact shadow only when realized/unrealized are aligned; here
        // we compute exact interest directly on the exact shadow's total UM
        // wallet + unrealized when IncludeUnrealizedUmPnl, and for
        // RealizedWalletOnly we charge at most the exact interest on `ledger_um_debt`
        // (which is <= ledger's ceiled `um_charged`, preserving exact monotonicity!).
        let _ = self.exact_realized_perp;
        match basis {
            PmInterestBasis::IncludeUnrealizedUmPnl => {
                um_basis_val.add_exact(ExactTicks::from_i64(um_free_threshold));
                if um_basis_val.is_negative() && self.hourly_rate > 0 {
                    let debt = um_basis_val.neg();
                    let whole_part = debt.whole * self.hourly_rate;
                    let extra_d_ticks = (debt.frac * self.hourly_rate + SCALE - 1) / SCALE;
                    self.exact_um.sub_ratio(whole_part, SCALE);
                    self.exact_um.sub_ratio(extra_d_ticks, D);
                }
            }
            PmInterestBasis::RealizedWalletOnly => {
                // Exact unrounded 1h interest on the exact wallet debt is strictly
                // <= ledger's ceiled `um_charged`; charging `floor(um_debt * rate / SCALE)`
                // or exact `um_debt * rate / SCALE` is exact for the realized step.
                // Specifically, `um_charged == ceil(ledger_um_debt * rate / SCALE)`.
                // Since `ledger_um_debt >= 0`, exact unrounded interest on `ledger_um_debt`
                // equals `ledger_um_debt * rate / SCALE <= um_charged`.
                if um_charged > 0 {
                    // Use exact unrounded rate on the debt; exact_um -= exact_interest
                    // is bounded by ledger's ceiled um_charged.
                    // We subtract `um_charged - 1` + exact remainder? No: subtract exact
                    // `um_charged`? Wait: we want exact_equity to reflect TRUE real-number
                    // interest (not ledger-ceiled). Let's pass `ledger_um_debt_before`!
                    // Even simpler: compute exact_um_debt_upper = um_charged * SCALE / rate?
                    // No, we pass `um_debt_before` directly! See `record_interest_1h_with_debt`.
                }
            }
        }
    }

    fn record_interest_1h_with_um_debt(
        &mut self,
        marks: &PmMarks,
        um_free_threshold: i64,
        basis: PmInterestBasis,
        cm_charged: i64,
        um_charged: i64,
        ledger_um_debt_before: i128,
    ) {
        self.record_interest_1h(marks, um_free_threshold, basis, cm_charged, um_charged);
        if matches!(basis, PmInterestBasis::RealizedWalletOnly)
            && ledger_um_debt_before > 0
            && self.hourly_rate > 0
        {
            self.exact_um
                .sub_ratio(ledger_um_debt_before * self.hourly_rate, SCALE);
        }
    }

    fn exact_total_equity(&self, marks: &PmMarks) -> ExactTicks {
        let mut eq = self.exact_cm;
        eq.add_exact(self.exact_um);
        for (idx, name) in SYMBOLS.iter().enumerate() {
            let (spot_mark, perp_mark) = marks[&sym(name)];
            if self.exact_spot_qty[idx] != 0 {
                eq.add_ratio(
                    self.exact_spot_qty[idx] * i128::from(spot_mark.ticks()),
                    SCALE,
                );
            }
            if self.exact_perp_short_qty[idx] != 0
                || self.exact_perp_short_proceeds_scaled[idx] != 0
            {
                let perp_pnl_scaled = self.exact_perp_short_proceeds_scaled[idx]
                    - self.exact_perp_short_qty[idx] * i128::from(perp_mark.ticks());
                eq.add_ratio(perp_pnl_scaled, SCALE);
            }
        }
        eq
    }

    /// Asserts ALL Pillar 2.1 and Pillar 2.2 invariants on `ledger` after every step.
    fn assert_invariants(
        &self,
        ledger: &PmCarryLedger,
        marks: &PmMarks,
        step_label: &str,
    ) -> Result<(), TestCaseError> {
        let st = ledger.state();

        // 1. Sub-wallet identity (0 ticks).
        prop_assert_eq!(
            i128::from(st.cm_usdt_balance.0) + i128::from(st.um_usdt_balance.0),
            i128::from(st.usdt_balance.0),
            "sub-wallet identity broken at {}",
            step_label
        );

        // 2. Exact cash conservation (0 ticks).
        let total_funding: i128 = st
            .positions
            .values()
            .map(|p| i128::from(p.funding_net.0))
            .sum();
        let total_fees: i128 = st
            .positions
            .values()
            .map(|p| i128::from(p.fees_paid.0))
            .sum();

        prop_assert_eq!(
            total_fees,
            self.spot_fees_sum + self.perp_fees_sum,
            "fees accumulator mismatch at {}",
            step_label
        );
        prop_assert_eq!(
            total_funding,
            self.perp_funding_sum + self.spot_dividends_sum,
            "funding accumulator mismatch at {}",
            step_label
        );
        prop_assert_eq!(
            i128::from(st.interest_paid.0),
            self.cm_interest_sum + self.um_interest_sum,
            "interest accumulator mismatch at {}",
            step_label
        );

        let expected_cm = self.initial_usdt - self.spot_buy_cost_sum
            + self.spot_sell_proceeds_sum
            + self.spot_dividends_sum
            - self.spot_fees_sum
            - self.cm_interest_sum
            - self.net_cm_to_um_transfers;
        let expected_um = i128::from(st.realized_perp.0) + self.perp_funding_sum
            - self.perp_fees_sum
            - self.um_interest_sum
            + self.net_cm_to_um_transfers;
        prop_assert_eq!(
            i128::from(st.cm_usdt_balance.0),
            expected_cm,
            "CM sub-wallet conservation broken at {}",
            step_label
        );
        prop_assert_eq!(
            i128::from(st.um_usdt_balance.0),
            expected_um,
            "UM sub-wallet conservation broken at {}",
            step_label
        );

        let expected_usdt = self.initial_usdt - self.spot_buy_cost_sum
            + self.spot_sell_proceeds_sum
            + i128::from(st.realized_perp.0)
            + total_funding
            - total_fees
            - i128::from(st.interest_paid.0);
        prop_assert_eq!(
            i128::from(st.usdt_balance.0),
            expected_usdt,
            "unified cash conservation broken at {}",
            step_label
        );

        // 3. Exact 0-tick MTM equity conservation.
        let mut spot_mtm = 0i128;
        let mut spot_adj_mtm = 0i128;
        let mut perp_unrealized = 0i128;
        let mut is_flat = true;

        for (idx, name) in SYMBOLS.iter().enumerate() {
            let s = sym(name);
            let pos = st.positions[&s];
            let (spot_mark, perp_mark) = marks[&s];
            prop_assert_eq!(i128::from(pos.spot_qty.ticks()), self.exact_spot_qty[idx]);
            prop_assert_eq!(
                i128::from(pos.perp_short_qty.ticks()),
                self.exact_perp_short_qty[idx]
            );
            if pos.spot_qty.ticks() != 0 || pos.perp_short_qty.ticks() != 0 {
                is_flat = false;
                let spot_scaled = i128::from(pos.spot_qty.ticks()) * i128::from(spot_mark.ticks());
                spot_mtm += div_floor_i128(spot_scaled, SCALE);
                spot_adj_mtm += div_floor_i128(
                    spot_scaled * i128::from(self.specs[idx].collateral_ratio_bps),
                    SCALE * BPS,
                );
                let perp_scaled = pos.perp_entry_cost_scaled
                    - i128::from(pos.perp_short_qty.ticks()) * i128::from(perp_mark.ticks());
                perp_unrealized += div_floor_i128(perp_scaled, SCALE);
            } else {
                prop_assert_eq!(
                    pos.perp_entry_cost_scaled,
                    0,
                    "flat symbol {} has non-zero perp_entry_cost_scaled at {}",
                    name,
                    step_label
                );
            }
        }

        let ledger_equity = ledger.total_equity(marks).expect("total_equity").0;
        let ledger_adj_equity = ledger.adjusted_equity(marks).expect("adjusted_equity").0;

        let spot_pnl = spot_mtm + self.spot_sell_proceeds_sum - self.spot_buy_cost_sum;
        let expected_mtm_equity = self.initial_usdt
            + spot_pnl
            + i128::from(st.realized_perp.0)
            + perp_unrealized
            + total_funding
            - total_fees
            - i128::from(st.interest_paid.0);
        prop_assert_eq!(
            i128::from(ledger_equity),
            expected_mtm_equity,
            "0-tick MTM equity conservation broken at {}",
            step_label
        );
        prop_assert_eq!(
            i128::from(ledger_adj_equity),
            i128::from(st.usdt_balance.0) + spot_adj_mtm + perp_unrealized,
            "adjusted equity conservation broken at {}",
            step_label
        );
        prop_assert!(
            ledger_adj_equity <= ledger_equity,
            "adjusted equity {} exceeded total equity {} at {}",
            ledger_adj_equity,
            ledger_equity,
            step_label
        );

        // 4. Flat-account closure (including CM borrow margin & insolvent MMR=0).
        if is_flat {
            prop_assert_eq!(ledger_equity, st.usdt_balance.0);
            prop_assert_eq!(ledger_adj_equity, st.usdt_balance.0);
            if st.cm_usdt_balance.0 >= 0 {
                prop_assert_eq!(ledger.total_maint_margin(marks).unwrap(), Cash(0));
                if st.usdt_balance.0 < 0 {
                    prop_assert_eq!(ledger.uni_mmr(marks).unwrap(), PmMmr::RatioBps(0));
                } else {
                    prop_assert_eq!(ledger.uni_mmr(marks).unwrap(), PmMmr::NoMarginRequired);
                }
            } else {
                prop_assert!(
                    ledger.total_maint_margin(marks).unwrap().0 > 0,
                    "negative CM USDT must require maintenance margin"
                );
            }
        }

        // 5. Conservative rounding monotonicity vs exact i128 rational shadow (0 phantom profit).
        let exact_eq = self.exact_total_equity(marks);
        prop_assert!(
            exact_eq.ge_integer(ledger_equity),
            "PHANTOM PROFIT at {}: ledger_equity={} > exact_rational={:?}",
            step_label,
            ledger_equity,
            exact_eq
        );

        Ok(())
    }
}

#[derive(Clone, Debug)]
enum Op {
    SpotBuy {
        idx: usize,
        qty: i64,
        price: i64,
        fee: i64,
    },
    SpotSell {
        idx: usize,
        qty: i64,
        price: i64,
        fee: i64,
    },
    PerpShortOpen {
        idx: usize,
        qty: i64,
        price: i64,
        fee: i64,
    },
    PerpShortClose {
        idx: usize,
        qty: i64,
        price: i64,
        fee: i64,
    },
    Funding {
        idx: usize,
        mark: i64,
        rate: i64,
    },
    SpecialDividend {
        idx: usize,
        mark: i64,
        rate: i64,
        withholding_bps: u32,
    },
    TransferCmToUm {
        amount: i64,
    },
    TransferUmToCm {
        amount: i64,
    },
    AutoRepay,
    AccrueInterest {
        um_free_threshold: i64,
        basis: PmInterestBasis,
    },
    UpdateMarks {
        idx: usize,
        spot_mark: i64,
        perp_mark: i64,
    },
    // Adversarial invalid operations to prove bit-for-bit atomic rollback on Err.
    InvalidZeroQtySpot {
        idx: usize,
    },
    InvalidNegativeFeePerp {
        idx: usize,
    },
    InvalidUnknownSymbol,
    InvalidOverTransfer,
    InvalidNegativeThreshold,
}

fn arb_op() -> impl Strategy<Value = Op> {
    prop_oneof![
        4 => (0usize..3, 1i64..=200_000_000, 100_000_000i64..=5_000_000_000_000, 0i64..=5_000_000)
            .prop_map(|(idx, qty, price, fee)| Op::SpotBuy { idx, qty, price, fee }),
        4 => (0usize..3, 1i64..=250_000_000, 100_000_000i64..=5_000_000_000_000, 0i64..=5_000_000)
            .prop_map(|(idx, qty, price, fee)| Op::SpotSell { idx, qty, price, fee }),
        4 => (0usize..3, 1i64..=200_000_000, 100_000_000i64..=5_000_000_000_000, 0i64..=5_000_000)
            .prop_map(|(idx, qty, price, fee)| Op::PerpShortOpen { idx, qty, price, fee }),
        4 => (0usize..3, 1i64..=250_000_000, 100_000_000i64..=5_000_000_000_000, 0i64..=5_000_000)
            .prop_map(|(idx, qty, price, fee)| Op::PerpShortClose { idx, qty, price, fee }),
        3 => (0usize..3, 100_000_000i64..=5_000_000_000_000, -500_000i64..=500_000)
            .prop_map(|(idx, mark, rate)| Op::Funding { idx, mark, rate }),
        2 => (0usize..3, 100_000_000i64..=5_000_000_000_000, -500_000i64..=100_000, 0u32..=3_000)
            .prop_map(|(idx, mark, rate, withholding_bps)| Op::SpecialDividend {
                idx,
                mark,
                rate,
                withholding_bps,
            }),
        2 => (1i64..=50_000_000_000).prop_map(|amount| Op::TransferCmToUm { amount }),
        2 => (1i64..=50_000_000_000).prop_map(|amount| Op::TransferUmToCm { amount }),
        3 => Just(Op::AutoRepay),
        3 => (
            0i64..=200_000_000_000,
            prop_oneof![
                Just(PmInterestBasis::RealizedWalletOnly),
                Just(PmInterestBasis::IncludeUnrealizedUmPnl),
            ],
        )
            .prop_map(|(um_free_threshold, basis)| Op::AccrueInterest {
                um_free_threshold,
                basis,
            }),
        3 => (
            0usize..3,
            100_000_000i64..=5_000_000_000_000,
            100_000_000i64..=5_000_000_000_000,
        )
            .prop_map(|(idx, spot_mark, perp_mark)| Op::UpdateMarks {
                idx,
                spot_mark,
                perp_mark,
            }),
        1 => (0usize..3).prop_map(|idx| Op::InvalidZeroQtySpot { idx }),
        1 => (0usize..3).prop_map(|idx| Op::InvalidNegativeFeePerp { idx }),
        1 => Just(Op::InvalidUnknownSymbol),
        1 => Just(Op::InvalidOverTransfer),
        1 => Just(Op::InvalidNegativeThreshold),
    ]
}

fn default_specs() -> ([PmSymbolSpec; 3], BTreeMap<Symbol, PmSymbolSpec>) {
    let arr = [
        PmSymbolSpec {
            symbol: sym("BTCUSDT"),
            collateral_ratio_bps: 9_000,
            maint_margin_bps: 40,
        },
        PmSymbolSpec {
            symbol: sym("ETHUSDT"),
            collateral_ratio_bps: 9_000,
            maint_margin_bps: 50,
        },
        PmSymbolSpec {
            symbol: sym("SOLUSDT"),
            collateral_ratio_bps: 8_500,
            maint_margin_bps: 75,
        },
    ];
    let map = arr.iter().map(|s| (s.symbol.clone(), s.clone())).collect();
    (arr, map)
}

fn initial_marks() -> PmMarks {
    BTreeMap::from([
        (
            sym("BTCUSDT"),
            (price(5_000_000_000_000), price(5_000_000_000_000)),
        ),
        (
            sym("ETHUSDT"),
            (price(300_000_000_000), price(300_000_000_000)),
        ),
        (
            sym("SOLUSDT"),
            (price(10_000_000_000), price(10_000_000_000)),
        ),
    ])
}

proptest! {
    #![proptest_config(proof_proptest_config())]

    #[test]
    fn stateful_ledger_conservation_rational_monotonicity_and_atomic_rollback(
        initial_usdt in 1_000_000_000i64..=5_000_000_000_000,
        hourly_rate in 0i64..=50_000,
        ops in prop::collection::vec(arb_op(), 1..60),
    ) {
        let (specs_arr, specs_map) = default_specs();
        let fees = PmFeeSchedule {
            spot_taker_bps: FeeBps(0),
            perp_maker_bps: FeeBps(0),
            perp_taker_bps: FeeBps(0),
            negative_usdt_hourly_rate: Ratio::from_ticks(hourly_rate),
        };
        let mut ledger = PmCarryLedger::new(Cash(initial_usdt), specs_map, fees).unwrap();
        let mut shadow = ShadowAccount::new(initial_usdt, specs_arr, hourly_rate);
        let mut marks = initial_marks();

        shadow.assert_invariants(&ledger, &marks, "init")?;

        for (step, op) in ops.into_iter().enumerate() {
            let before = ledger.state().clone();
            let label = format!("step {step}: {op:?}");
            match op {
                Op::SpotBuy { idx, qty: q, price: p, fee } => {
                    let s = sym(SYMBOLS[idx]);
                    match ledger.apply_spot_fill(&s, Side::Buy, qty(q), price(p), Cash(fee)) {
                        Ok(()) => shadow.record_spot_fill(idx, Side::Buy, q, p, fee),
                        Err(_) => prop_assert_eq!(ledger.state(), &before, "rollback failed: {}", label),
                    }
                }
                Op::SpotSell { idx, qty: q, price: p, fee } => {
                    let s = sym(SYMBOLS[idx]);
                    match ledger.apply_spot_fill(&s, Side::Sell, qty(q), price(p), Cash(fee)) {
                        Ok(()) => shadow.record_spot_fill(idx, Side::Sell, q, p, fee),
                        Err(_) => prop_assert_eq!(ledger.state(), &before, "rollback failed: {}", label),
                    }
                }
                Op::PerpShortOpen { idx, qty: q, price: p, fee } => {
                    let s = sym(SYMBOLS[idx]);
                    match ledger.apply_perp_fill(&s, Side::Sell, qty(q), price(p), Cash(fee)) {
                        Ok(()) => shadow.record_perp_fill(idx, Side::Sell, q, p, fee),
                        Err(_) => prop_assert_eq!(ledger.state(), &before, "rollback failed: {}", label),
                    }
                }
                Op::PerpShortClose { idx, qty: q, price: p, fee } => {
                    let s = sym(SYMBOLS[idx]);
                    match ledger.apply_perp_fill(&s, Side::Buy, qty(q), price(p), Cash(fee)) {
                        Ok(()) => shadow.record_perp_fill(idx, Side::Buy, q, p, fee),
                        Err(_) => prop_assert_eq!(ledger.state(), &before, "rollback failed: {}", label),
                    }
                }
                Op::Funding { idx, mark, rate } => {
                    let s = sym(SYMBOLS[idx]);
                    match ledger.apply_funding(&s, price(mark), Ratio::from_ticks(rate)) {
                        Ok(credit) => shadow.record_funding(idx, mark, rate, credit.0),
                        Err(_) => prop_assert_eq!(ledger.state(), &before, "rollback failed: {}", label),
                    }
                }
                Op::SpecialDividend { idx, mark, rate, withholding_bps } => {
                    let s = sym(SYMBOLS[idx]);
                    match ledger.apply_special_dividend(&s, price(mark), Ratio::from_ticks(rate), withholding_bps) {
                        Ok(res) => shadow.record_special_dividend(
                            idx,
                            mark,
                            rate,
                            withholding_bps,
                            res.perp_cash.0,
                            res.spot_cash.0,
                        ),
                        Err(_) => prop_assert_eq!(ledger.state(), &before, "rollback failed: {}", label),
                    }
                }
                Op::TransferCmToUm { amount } => {
                    match ledger.transfer_usdt_cm_to_um(Cash(amount)) {
                        Ok(()) => shadow.record_transfer_cm_to_um(amount),
                        Err(_) => prop_assert_eq!(ledger.state(), &before, "rollback failed: {}", label),
                    }
                }
                Op::TransferUmToCm { amount } => {
                    match ledger.transfer_usdt_um_to_cm(Cash(amount)) {
                        Ok(()) => shadow.record_transfer_um_to_cm(amount),
                        Err(_) => prop_assert_eq!(ledger.state(), &before, "rollback failed: {}", label),
                    }
                }
                Op::AutoRepay => {
                    let cm_before = before.cm_usdt_balance.0;
                    let um_before = before.um_usdt_balance.0;
                    match ledger.auto_repay_subwallets() {
                        Ok(amt) => {
                            if amt.0 > 0 {
                                if cm_before > 0 && um_before < 0 {
                                    shadow.record_transfer_cm_to_um(amt.0);
                                } else {
                                    shadow.record_transfer_um_to_cm(amt.0);
                                }
                            }
                        }
                        Err(_) => prop_assert_eq!(ledger.state(), &before, "rollback failed: {}", label),
                    }
                }
                Op::AccrueInterest { um_free_threshold, basis } => {
                    let cm_before = before.cm_usdt_balance.0;
                    let um_before = before.um_usdt_balance.0;
                    let ledger_um_debt_before = (-(i128::from(um_before) + i128::from(um_free_threshold))).max(0);
                    match ledger.accrue_subwallet_interest(1, &marks, Cash(um_free_threshold), basis) {
                        Ok(total) => {
                            let cm_charged = cm_before - ledger.state().cm_usdt_balance.0;
                            let um_charged = um_before - ledger.state().um_usdt_balance.0;
                            prop_assert_eq!(cm_charged + um_charged, total.0);
                            prop_assert!(cm_charged >= 0 && um_charged >= 0);
                            shadow.record_interest_1h_with_um_debt(
                                &marks,
                                um_free_threshold,
                                basis,
                                cm_charged,
                                um_charged,
                                ledger_um_debt_before,
                            );
                        }
                        Err(_) => prop_assert_eq!(ledger.state(), &before, "rollback failed: {}", label),
                    }
                }
                Op::UpdateMarks { idx, spot_mark, perp_mark } => {
                    marks.insert(sym(SYMBOLS[idx]), (price(spot_mark), price(perp_mark)));
                }
                Op::InvalidZeroQtySpot { idx } => {
                    let res = ledger.apply_spot_fill(&sym(SYMBOLS[idx]), Side::Buy, qty(0), price(100_000_000), Cash(0));
                    prop_assert!(res.is_err());
                    prop_assert_eq!(ledger.state(), &before);
                }
                Op::InvalidNegativeFeePerp { idx } => {
                    let res = ledger.apply_perp_fill(&sym(SYMBOLS[idx]), Side::Sell, qty(100_000_000), price(100_000_000), Cash(-1));
                    prop_assert!(res.is_err());
                    prop_assert_eq!(ledger.state(), &before);
                }
                Op::InvalidUnknownSymbol => {
                    let res = ledger.apply_spot_fill(&sym("DOGEUSDT"), Side::Buy, qty(100_000_000), price(100_000_000), Cash(0));
                    prop_assert!(res.is_err());
                    prop_assert_eq!(ledger.state(), &before);
                }
                Op::InvalidOverTransfer => {
                    let res = ledger.transfer_usdt_cm_to_um(Cash(i64::MAX));
                    prop_assert!(res.is_err());
                    prop_assert_eq!(ledger.state(), &before);
                }
                Op::InvalidNegativeThreshold => {
                    let res = ledger.accrue_subwallet_interest(1, &marks, Cash(-1), PmInterestBasis::RealizedWalletOnly);
                    prop_assert!(res.is_err());
                    prop_assert_eq!(ledger.state(), &before);
                }
            }
            shadow.assert_invariants(&ledger, &marks, &label)?;
        }
    }

    /// No round-trip trade at identical price with non-negative fees can create
    /// phantom profit, and splitting a trade into two chunks never yields higher
    /// equity than executing it in one shot.
    #[test]
    fn no_phantom_profit_on_round_trip_or_trade_splitting(
        initial_usdt in 10_000_000_000i64..=1_000_000_000_000,
        q1 in 1i64..=100_000_000,
        q2 in 1i64..=100_000_000,
        px in 1i64..=5_000_000_000_000,
        mark in 1i64..=5_000_000_000_000,
        fee in 0i64..=100_000,
    ) {
        let (_, specs) = default_specs();
        let fees = PmFeeSchedule {
            spot_taker_bps: FeeBps(0),
            perp_maker_bps: FeeBps(0),
            perp_taker_bps: FeeBps(0),
            negative_usdt_hourly_rate: Ratio::from_ticks(0),
        };
        let btc = sym("BTCUSDT");
        let marks = BTreeMap::from([(btc.clone(), (price(mark), price(mark)))]);

        // Spot round trip at identical price.
        let mut l_rt = PmCarryLedger::new(Cash(initial_usdt), specs.clone(), fees).unwrap();
        l_rt.apply_spot_fill(&btc, Side::Buy, qty(q1 + q2), price(px), Cash(fee)).unwrap();
        l_rt.apply_spot_fill(&btc, Side::Sell, qty(q1 + q2), price(px), Cash(fee)).unwrap();
        prop_assert!(l_rt.total_equity(&marks).unwrap().0 <= initial_usdt);

        // Perp round trip at identical price.
        let mut l_prt = PmCarryLedger::new(Cash(initial_usdt), specs.clone(), fees).unwrap();
        l_prt.apply_perp_fill(&btc, Side::Sell, qty(q1 + q2), price(px), Cash(fee)).unwrap();
        l_prt.apply_perp_fill(&btc, Side::Buy, qty(q1 + q2), price(px), Cash(fee)).unwrap();
        prop_assert!(l_prt.total_equity(&marks).unwrap().0 <= initial_usdt);

        // Split spot buy vs single spot buy: splitting never produces higher equity.
        let mut l_one = PmCarryLedger::new(Cash(initial_usdt), specs.clone(), fees).unwrap();
        l_one.apply_spot_fill(&btc, Side::Buy, qty(q1 + q2), price(px), Cash(0)).unwrap();
        let mut l_split = PmCarryLedger::new(Cash(initial_usdt), specs, fees).unwrap();
        l_split.apply_spot_fill(&btc, Side::Buy, qty(q1), price(px), Cash(0)).unwrap();
        l_split.apply_spot_fill(&btc, Side::Buy, qty(q2), price(px), Cash(0)).unwrap();
        prop_assert!(
            l_split.total_equity(&marks).unwrap().0 <= l_one.total_equity(&marks).unwrap().0,
            "splitting spot buy created free ticks"
        );
    }
}

#[test]
fn zero_price_is_rejected_on_fills_funding_special_dividends_and_marks() {
    let (_, specs) = default_specs();
    let fees = PmFeeSchedule {
        spot_taker_bps: FeeBps(0),
        perp_maker_bps: FeeBps(0),
        perp_taker_bps: FeeBps(0),
        negative_usdt_hourly_rate: Ratio::from_ticks(500),
    };
    let btc = sym("BTCUSDT");
    let mut ledger = PmCarryLedger::new(Cash(100_000 * 100_000_000), specs, fees).unwrap();
    let before_open = ledger.state().clone();

    // 1. Price(0) on spot fill must fail and leave state unchanged.
    assert!(
        ledger
            .apply_spot_fill(&btc, Side::Buy, qty(100_000_000), price(0), Cash(0))
            .is_err(),
        "apply_spot_fill must reject Price(0)"
    );
    assert_eq!(ledger.state(), &before_open);

    // 2. Price(0) on perp fill must fail and leave state unchanged.
    assert!(
        ledger
            .apply_perp_fill(&btc, Side::Sell, qty(100_000_000), price(0), Cash(0))
            .is_err(),
        "apply_perp_fill must reject Price(0)"
    );
    assert_eq!(ledger.state(), &before_open);

    // Open a real position to test funding, special dividend, and mark valuations.
    ledger
        .apply_spot_fill(
            &btc,
            Side::Buy,
            qty(100_000_000),
            price(5_000_000_000_000),
            Cash(0),
        )
        .unwrap();
    ledger
        .apply_perp_fill(
            &btc,
            Side::Sell,
            qty(100_000_000),
            price(5_000_000_000_000),
            Cash(0),
        )
        .unwrap();
    let before_funding = ledger.state().clone();

    // 3. Price(0) mark on apply_funding must fail and leave state unchanged.
    assert!(
        ledger
            .apply_funding(&btc, price(0), Ratio::from_ticks(10_000))
            .is_err(),
        "apply_funding must reject Price(0) mark"
    );
    assert_eq!(ledger.state(), &before_funding);

    // 4. Price(0) mark on apply_special_dividend must fail and leave state unchanged.
    assert!(
        ledger
            .apply_special_dividend(&btc, price(0), Ratio::from_ticks(-10_000), 3_000)
            .is_err(),
        "apply_special_dividend must reject Price(0) mark"
    );
    assert_eq!(ledger.state(), &before_funding);

    // 5. Price(0) in marks map must be rejected by valuation & margin queries.
    let zero_spot_marks = BTreeMap::from([(btc.clone(), (price(0), price(5_000_000_000_000)))]);
    let zero_perp_marks = BTreeMap::from([(btc.clone(), (price(5_000_000_000_000), price(0)))]);
    assert!(
        ledger.total_equity(&zero_spot_marks).is_err(),
        "total_equity must reject Price(0) spot mark"
    );
    assert!(
        ledger.total_equity(&zero_perp_marks).is_err(),
        "total_equity must reject Price(0) perp mark"
    );
    assert!(
        ledger.total_maint_margin(&zero_perp_marks).is_err(),
        "total_maint_margin must reject Price(0) perp mark"
    );
    assert!(
        ledger.um_effective_usdt(&zero_perp_marks).is_err(),
        "um_effective_usdt must reject Price(0) perp mark"
    );
}
