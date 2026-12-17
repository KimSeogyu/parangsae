#!/usr/bin/env bash
set -euo pipefail

# Exact PmCarryLedger-parity verification lever for TS-PM2 deployment decision:
#   - Implements crates/sim/src/pm_carry.rs lines 372-485:
#       * auto_repay_subwallets (CM <-> UM USDT sweep)
#       * accrue_subwallet_interest (RealizedWalletOnly + 1,000 USDT VIP0 band vs IncludeUnrealizedUmPnl + 0 band, 0.00002283/hr)
#       * adjusted_equity = usdt_balance + spot_val * (collateral_ratio - 500bp) + perp_unrealized_pnl
#       * uni_mmr = adjusted_equity / (short_notional * maint_margin_bps)
#   - Models exact 30% US dividend withholding asymmetry on SpecialDividend rows (interval=1, ts % 3600 == 1)
#   - Evaluates Standalone TS-PM2 vs VIP0-2 High-Liquidity Tier vs PM1+PM2 Idle-USDT Sleeve
# Enforces Holdout fence (Dev 2026-08-01..2026-10-31 only, holdout_files=0).

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
DATA_DIR="${1:-$ROOT_DIR/data/ts_arena/raw}"
MONTHS=("2026-08" "2026-09" "2026-10")
SINGLE9=("NVDA" "SPCX" "SNDK" "MSTR" "CRCL" "GOOGL" "MU" "INTC" "TSLA")

HOLDOUT_COUNT=$(find "$DATA_DIR" -name "*2026-11*" -o -name "*2026-12*" 2>/dev/null | wc -l)
if [[ "$HOLDOUT_COUNT" -ne 0 ]]; then
	echo "FATAL: Holdout files found in $DATA_DIR" >&2
	exit 2
fi

TMPD="$(mktemp -d)"
trap 'rm -rf "$TMPD"' EXIT

for base in "${SINGLE9[@]}"; do
	for mo in "${MONTHS[@]}"; do
		unzip -p "$DATA_DIR/spot_${base}BUSDT_${mo}.zip" | awk -F, '$1 ~ /^[0-9]+$/ {print}' >> "$TMPD/spot_${base}.csv"
		unzip -p "$DATA_DIR/perp_${base}USDT_${mo}.zip" | tail -n +2 >> "$TMPD/perp_${base}.csv"
		unzip -p "$DATA_DIR/fund_${base}USDT_${mo}.zip" | tail -n +2 >> "$TMPD/fund_${base}.csv"
	done
done

echo "=== 1. Exact PmCarryLedger Sub-Wallet, Collateral Haircut & Dividend Tax Simulation (Dev 92d, 20,000 USDT) ==="
echo "Parameters: equity0=20,000 USDT, buffer=15% (deployable=85%), per-pair cap=25%, maint_margin=500bp (5%),"
echo "            extra collateral haircut=-500bp, borrow_rate=0.00002283/hr (~20% APR), k=0.5, p_exit=3 (<0), H_min=72h."
printf "%-30s | %7s %7s | %8s %7s %7s | %8s %7s | %5s\n" \
	"SCENARIO" "NET_92d" "APR_%" "FUND$" "INT$" "DIVTAX$" "MIN_uMMR" "HrMDD%" "ENTR"

awk -F, -v syms="${SINGLE9[*]}" '
	BEGIN { ns = split(syms, S, " "); for (i=1; i<=ns; i++) idx[S[i]]=i; }
	FILENAME ~ /fund_/ {
		split(FILENAME, a, "/"); fn=a[length(a)]; gsub(/^fund_|\.csv$/, "", fn);
		if (!(fn in idx)) next;
		ts_s = int($1 / 1000);
		h = int((ts_s + 30) / 3600) * 3600;
		interval = $2 + 0;
		rate = $3 + 0;
		# SpecialDividend row: interval==1 and 1s after hour boundary (ts_s % 3600 == 1) and rate < 0
		if (interval == 1 && (ts_s % 3600 == 1) && rate < 0) {
			div_f[fn, h] += rate;
		} else {
			reg_f[fn, h] += rate;
		}
		next;
	}
	FILENAME ~ /spot_/ {
		split(FILENAME, a, "/"); fn=a[length(a)]; gsub(/^spot_|\.csv$/, "", fn);
		if (!(fn in idx)) next;
		t = $1 + 0; if (t > 1e14) t = int(t / 1000000); else t = int(t / 1000);
		if (t % 3600 == 0) so[fn, t] = $2 + 0;
		next;
	}
	FILENAME ~ /perp_/ {
		split(FILENAME, a, "/"); fn=a[length(a)]; gsub(/^perp_|\.csv$/, "", fn);
		if (!(fn in idx)) next;
		t = int(($1 + 0) / 1000);
		if (t % 3600 == 0 && ((fn SUBSEP t) in so) && so[fn, t] > 0) {
			po[fn, t] = $2 + 0;
			if (fn == S[1]) { nH++; hrs[nH] = t; }
		}
		next;
	}

	function run_pm_ledger(label, sym_mask, raw_col_bps, is_stress, div_tax_rate,    eq0, cm, um, crt, um_free, col_eff, mm_bps, brate, cap_bps, buf_bps, i, t, tp, si, s, tot_spot, tot_upnl, tot_eq, adj_eq, tot_mm, mmr, min_mmr, pk, mdd, dd, fund_tot, int_tot, fee_tot, divtax_tot, entries, active_n, free_dep, alloc, ntl, f_fee, um_eff, cm_debt, um_debt, ic, iu, sweep, last_f, streak, f72, bas, j, r, dp_div) {
		eq0 = 20000.0;
		cm = eq0; um = 0.0;
		crt = is_stress ? 0.00286 : 0.00226;
		um_free = is_stress ? 0.0 : 1000.0;
		col_eff = (raw_col_bps - 500) / 10000.0; # exact haircut_collateral_ratio_bps (-500bp)
		mm_bps = 0.05;                           # conservative 5% maintenance margin
		brate = 0.00002283;                      # exact negative_usdt_hourly_rate
		cap_bps = 0.25;                          # 25% per-pair cap
		buf_bps = 0.15;                          # 15% USDT buffer

		for (si=1; si<=ns; si++) {
			s = S[si];
			q[s] = 0; ent_p[s] = 0; ent_i[s] = 0; pend[s] = 0;
			last_f[s] = 0; streak[s] = 0;
		}
		min_mmr = 999999.0; pk = eq0; mdd = 0;
		fund_tot = 0; int_tot = 0; fee_tot = 0; divtax_tot = 0; entries = 0;

		for (i=2; i<=nH; i++) {
			t = hrs[i];

			# 1. Apply settled regular funding and special-dividend funding + net-of-tax spot credit
			for (si=1; si<=ns; si++) {
				s = S[si];
				if (q[s] > 0) {
					if ((s SUBSEP t) in reg_f) {
						fp = q[s] * po[s, t] * reg_f[s, t]; # short receives +rate * notional into UM wallet
						um += fp; fund_tot += fp;
					}
					if ((s SUBSEP t) in div_f) {
						# Perp short pays 100% gross dividend (div_f < 0 -> um decreases)
						gross_div = q[s] * po[s, t] * (-div_f[s, t]);
						um -= gross_div;
						# Spot bStock long receives (1 - div_tax_rate) * gross_div (net reinvestment)
						cm += gross_div * (1.0 - div_tax_rate);
						divtax_tot += gross_div * div_tax_rate;
					}
				}
			}

			# 2. Execute pending causal orders decided at i-1 (spot in CM, perp in UM)
			for (si=1; si<=ns; si++) {
				s = S[si];
				if (pend[s] == -1 && q[s] > 0) {
					# Close spot long in CM, close perp short in UM
					spot_proc = q[s] * so[s, t];
					perp_rpnl = q[s] * (ent_p[s] - po[s, t]);
					c_spot = spot_proc * (crt * 0.75 / 2.0); # ~75% of RT cost is spot taker+slip
					c_perp = (q[s] * po[s, t]) * (crt * 0.25 / 2.0);
					cm += spot_proc - c_spot;
					um += perp_rpnl - c_perp;
					fee_tot += c_spot + c_perp;
					q[s] = 0; ent_p[s] = 0; ent_i[s] = 0;
				}
			}
			# Compute current total equity before entries
			tot_spot = 0; tot_upnl = 0; active_n = 0;
			for (si=1; si<=ns; si++) {
				s = S[si];
				if (q[s] > 0) {
					tot_spot += q[s] * so[s, t];
					tot_upnl += q[s] * (ent_p[s] - po[s, t]);
					active_n++;
				}
			}
			tot_eq = cm + um + tot_spot + tot_upnl;
			for (si=1; si<=ns; si++) {
				s = S[si];
				if (pend[s] == 1 && q[s] == 0 && tot_eq > 0) {
					dep_cap = tot_eq * (1.0 - buf_bps);
					used_spot = 0;
					for (k=1; k<=ns; k++) if (q[S[k]] > 0) used_spot += q[S[k]] * so[S[k], t];
					avail = dep_cap - used_spot;
					slot = tot_eq * (1.0 - buf_bps) * cap_bps;
					alloc = (avail < slot) ? avail : slot;
					if (alloc >= 100.0) {
						q[s] = alloc / so[s, t];
						ent_p[s] = po[s, t];
						ent_i[s] = i;
						c_spot = alloc * (crt * 0.75 / 2.0);
						c_perp = (q[s] * po[s, t]) * (crt * 0.25 / 2.0);
						cm -= alloc + c_spot;
						um -= c_perp;
						fee_tot += c_spot + c_perp;
						entries++;
					}
				}
				pend[s] = 0;
			}

			# 3. auto_repay_subwallets() (exact crates/sim/src/pm_carry.rs:372-390)
			if (cm > 0 && um < 0) {
				sweep = (cm < -um) ? cm : -um;
				cm -= sweep; um += sweep;
			} else if (um > 0 && cm < 0) {
				sweep = (um < -cm) ? um : -cm;
				um -= sweep; cm += sweep;
			}

			# 4. accrue_subwallet_interest() (exact crates/sim/src/pm_carry.rs:411-444)
			tot_spot = 0; tot_upnl = 0; tot_mm = 0;
			for (si=1; si<=ns; si++) {
				s = S[si];
				if (q[s] > 0) {
					tot_spot += q[s] * so[s, t];
					tot_upnl += q[s] * (ent_p[s] - po[s, t]);
					tot_mm += (q[s] * po[s, t]) * mm_bps;
				}
			}
			um_eff = is_stress ? (um + tot_upnl) : um;
			cm_debt = (cm < 0) ? -cm : 0;
			um_debt = (um_eff + um_free < 0) ? -(um_eff + um_free) : 0;
			ic = cm_debt * brate;
			iu = um_debt * brate;
			cm -= ic; um -= iu; int_tot += ic + iu;

			# 5. adjusted_equity & uni_mmr (exact crates/sim/src/pm_carry.rs:452-485)
			tot_eq = cm + um + tot_spot + tot_upnl;
			adj_eq = cm + um + tot_spot * col_eff + tot_upnl;
			if (tot_mm > 0) {
				mmr = (adj_eq > 0 ? adj_eq : 0) / tot_mm;
				if (mmr < min_mmr) min_mmr = mmr;
			}
			if (tot_eq > pk) pk = tot_eq;
			dd = (pk - tot_eq) / pk; if (dd > mdd) mdd = dd;

			# 6. Update causal funding state & decide next-hour orders
			for (si=1; si<=ns; si++) {
				s = S[si];
				if (sym_mask != "ALL9" && index(sym_mask, s) == 0) continue;
				if ((s SUBSEP t) in reg_f) {
					last_f[s] = reg_f[s, t];
					if (last_f[s] < 0) streak[s]++; else streak[s] = 0;
				}
				if (i > 72 && i < nH) {
					f72 = 0;
					for (j = i - 72; j <= i; j++) if ((s SUBSEP hrs[j]) in reg_f) f72 += reg_f[s, hrs[j]];
					bas = (po[s, t] - so[s, t]) / so[s, t];
					if (q[s] == 0 && last_f[s] > 0 && f72 >= 0.5 * 0.00226 && bas >= 0) pend[s] = 1;
					else if (q[s] > 0 && (i - ent_i[s]) >= 72 && streak[s] >= 3) pend[s] = -1;
				}
			}
		}

		# Final flatten cost at nH
		for (si=1; si<=ns; si++) {
			s = S[si];
			if (q[s] > 0) {
				spot_proc = q[s] * so[s, hrs[nH]];
				perp_rpnl = q[s] * (ent_p[s] - po[s, hrs[nH]]);
				c_tot = spot_proc * (crt / 2.0);
				cm += spot_proc - c_tot; um += perp_rpnl;
				q[s] = 0;
			}
		}
		final_eq = cm + um;
		net_pct = (final_eq / eq0 - 1.0) * 100.0;
		apr_pct = net_pct * (365.0 / 92.0);
		if (min_mmr > 9999) min_mmr = 999.9;
		printf "%-30s | %+6.2f%% %+6.2f%% | %+7.2f %7.2f %7.2f | %7.2fx %6.2f%% | %5d\n",
			label, net_pct, apr_pct, fund_tot, int_tot, divtax_tot, min_mmr, mdd*100, entries;
	}

	END {
		# Headline (Auto-Repay, RealizedWalletOnly + 1,000 USDT band) across collateral tiers
		run_pm_ledger("ALL9_HL_col60%(eff55%)",    "ALL9",       6000, 0, 0.30);
		run_pm_ledger("ALL9_HL_col50%(eff45%)",    "ALL9",       5000, 0, 0.30);
		run_pm_ledger("ALL9_HL_col40%(eff35%)",    "ALL9",       4000, 0, 0.30);
		# Stress (IncludeUnrealizedUmPnl + 0 band + 28.6bp RT)
		run_pm_ledger("ALL9_STRESS_col60%(eff55%)","ALL9",       6000, 1, 0.30);
		run_pm_ledger("ALL9_STRESS_col50%(eff45%)","ALL9",       5000, 1, 0.30);
		run_pm_ledger("ALL9_STRESS_col40%(eff35%)","ALL9",       4000, 1, 0.30);
		# VIP 0-2 High-Liquidity Verified Subset ONLY (NVDAB + GOOGLB >= 60%)
		run_pm_ledger("VIP02_HI_HL(NVDA,GOOGL)",   "NVDA GOOGL", 6000, 0, 0.30);
		run_pm_ledger("VIP02_HI_STR(NVDA,GOOGL)",  "NVDA GOOGL", 6000, 1, 0.30);
	}
' "$TMPD"/fund_*.csv "$TMPD"/spot_*.csv "$TMPD"/perp_*.csv

echo ""
echo "=== 2. Standalone TS-PM2 vs Unified PM1+PM2 Idle-USDT Sleeve Capital Math ==="
echo "Uses verified PM1 Dev flat-day fractions from docs/data/pm1-dev-2023-2025-evaluation.md (884d, zero PM1 Holdout read):"
awk 'BEGIN {
	# Exact measured ALL9_HL (+4.53% APR) and ALL9_STRESS (+2.16% APR) from Section 1 above:
	pm2_hl = 4.53;
	pm2_st = 2.16;
	rf = 4.00;      # USD T-bill / USDT cash-yield benchmark
	printf "%-34s | %8s %8s %8s | %10s\n", "ALLOCATION MODE", "PM1_APR", "ADD_PM2", "TOT_APR", "VS_Rf(4%)";
	# 1. Standalone TS-PM2 (Headline 85% deployed)
	printf "%-34s | %7.2f%% %+7.2f%% %7.2f%% | %+9.2f%%\n", "A. Standalone TS-PM2 (85% PM)", 0.0, pm2_hl, pm2_hl, pm2_hl - rf;
	# 2. PM1 (k=0.35 Headline: +15.53%, flat 107/884=12.1%) + PM2 on idle days
	f1 = 107.0/884.0;
	printf "%-34s | %7.2f%% %+7.2f%% %7.2f%% | %+9.2f%%\n", "B. PM1(k=0.35 HL) + PM2 idle(12%)", 15.53, f1*pm2_hl, 15.53 + f1*pm2_hl, (15.53 + f1*pm2_hl) - rf;
	# 3. PM1 (k=1.5 Headline: +3.82%, flat 649/884=73.4%) + PM2 on idle days
	f2 = 649.0/884.0;
	printf "%-34s | %7.2f%% %+7.2f%% %7.2f%% | %+9.2f%%\n", "C. PM1(k=1.5 HL)  + PM2 idle(73%)", 3.82, f2*pm2_hl, 3.82 + f2*pm2_hl, (3.82 + f2*pm2_hl) - rf;
	# 4. PM1 (k=0.35 Stress: +3.14%, flat 447/884=50.6%) + PM2 Stress on idle days
	f3 = 447.0/884.0;
	printf "%-34s | %7.2f%% %+7.2f%% %7.2f%% | %+9.2f%%\n", "D. PM1(k=0.35 STR)+ PM2 STR(51%)", 3.14, f3*pm2_st, 3.14 + f3*pm2_st, (3.14 + f3*pm2_st) - rf;
}'
