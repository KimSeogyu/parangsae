#!/usr/bin/env bash
set -euo pipefail

# Deterministic Dev-only new-strategy scout & falsification lever (parangsae).
# Prototype / diagnostic instrument only (not production trading code).
# Strictly enforces dual Holdout fences and SHA-256 Binance Vision checksums:
#   - Crypto Holdout locked: 2025-10-01..present (refuses any crypto month > 2025-09)
#   - TradFi / RWA Commodity Holdout locked: 2026-11-01..present (refuses any RWA month > 2026-10)
#
# Candidates evaluated:
#   N1: Gold & Commodity RWA Carry (PAXG/XAUT/XAU spot-perp carry + non-gold funding scan)
#   N2: Quarterly Delivery Futures Cash-and-Carry (COIN-M BTCUSD/ETHUSD & USD-M BTCUSDT/ETHUSDT, 7 expiries)
#   N3: Top-8 Liquid Crypto Dynamic Funding Carry Rotation (PM1-ROTATE vs PM1-STATIC-3 & PM1-STATIC-8)
#   N4: Pre-to-Post Extreme Funding Settlement Microstructure (strictly causal 5m bars)

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
DATA_DIR="${1:-$ROOT_DIR/data/scout_probe}"
RAW_DIR="$DATA_DIR/raw"
mkdir -p "$RAW_DIR"

CRYPTO_WARMUP_MONTHS=("2023-12")
CRYPTO_DEV_MONTHS=(
	"2024-01" "2024-02" "2024-03" "2024-04" "2024-05" "2024-06"
	"2024-07" "2024-08" "2024-09" "2024-10" "2024-11" "2024-12"
	"2025-01" "2025-02" "2025-03" "2025-04" "2025-05" "2025-06"
	"2025-07" "2025-08" "2025-09"
)
CRYPTO_ALL_MONTHS=("${CRYPTO_WARMUP_MONTHS[@]}" "${CRYPTO_DEV_MONTHS[@]}")

PAXG_MONTHS=(
	"2025-04" "2025-05" "2025-06" "2025-07" "2025-08" "2025-09"
	"2025-10" "2025-11" "2025-12"
	"2026-01" "2026-02" "2026-03" "2026-04" "2026-05" "2026-06"
	"2026-07" "2026-08" "2026-09" "2026-10"
)
XAU_MONTHS=(
	"2026-01" "2026-02" "2026-03" "2026-04" "2026-05" "2026-06"
	"2026-07" "2026-08" "2026-09" "2026-10"
)
XAUT_MONTHS=("2026-04" "2026-05" "2026-06" "2026-07" "2026-08" "2026-09" "2026-10")
COMM_EARLY_MONTHS=("2026-01" "2026-02" "2026-03" "2026-04" "2026-05" "2026-06" "2026-07" "2026-08" "2026-09" "2026-10")
COMM_LATE_MONTHS=("2026-03" "2026-04" "2026-05" "2026-06" "2026-07" "2026-08" "2026-09" "2026-10")

TOP8_CRYPTO=("BTCUSDT" "ETHUSDT" "SOLUSDT" "BNBUSDT" "XRPUSDT" "DOGEUSDT" "ADAUSDT" "AVAXUSDT")
N4_CRYPTO=("BTCUSDT" "ETHUSDT" "SOLUSDT" "DOGEUSDT" "XRPUSDT")

DELIVERY_SPECS=(
	"240329:2024-01 2024-02 2024-03"
	"240628:2024-03 2024-04 2024-05 2024-06"
	"240927:2024-06 2024-07 2024-08 2024-09"
	"241227:2024-09 2024-10 2024-11 2024-12"
	"250328:2024-12 2025-01 2025-02 2025-03"
	"250627:2025-03 2025-04 2025-05 2025-06"
	"250926:2025-06 2025-07 2025-08 2025-09"
)

# Pre-flight Holdout fence check
for mo in "${CRYPTO_ALL_MONTHS[@]}"; do
	if [[ "$mo" > "2025-09" ]]; then
		echo "FATAL: Crypto Holdout fence violated by month=$mo (must be <= 2025-09)" >&2
		exit 2
	fi
done
for mo in "${PAXG_MONTHS[@]}" "${XAU_MONTHS[@]}" "${XAUT_MONTHS[@]}" "${COMM_EARLY_MONTHS[@]}" "${COMM_LATE_MONTHS[@]}"; do
	if [[ "$mo" > "2026-10" ]]; then
		echo "FATAL: TradFi/RWA Holdout fence violated by month=$mo (must be <= 2026-10)" >&2
		exit 2
	fi
done

fetch_and_verify() {
	local url="$1" dest="$2"
	local csum_url="${url}.CHECKSUM" csum_file="${dest}.CHECKSUM"
	if [[ -f "$dest" && -f "$csum_file" ]]; then
		if [[ "$(awk '{print $1}' "$csum_file")" == "$(sha256sum "$dest" | awk '{print $1}')" ]]; then
			return 0
		fi
	fi
	mkdir -p "$(dirname "$dest")"
	curl -fsSL --retry 3 --retry-delay 1 --max-time 30 "$url" -o "$dest"
	curl -fsSL --retry 3 --retry-delay 1 --max-time 20 "$csum_url" -o "$csum_file"
	if [[ "$(awk '{print $1}' "$csum_file")" != "$(sha256sum "$dest" | awk '{print $1}')" ]]; then
		echo "CHECKSUM_MISMATCH: $dest" >&2
		rm -f "$dest" "$csum_file"
		return 1
	fi
}
export -f fetch_and_verify

JOBS_FILE="$(mktemp)"
TMPD="$(mktemp -d)"
trap 'rm -f "$JOBS_FILE"; rm -rf "$TMPD"' EXIT

# --- Queue N1 (RWA Gold & Commodities) ---
for mo in "${PAXG_MONTHS[@]}"; do
	echo "https://data.binance.vision/data/spot/monthly/klines/PAXGUSDT/1h/PAXGUSDT-1h-${mo}.zip|$RAW_DIR/rwa_spot_PAXGUSDT_${mo}.zip" >> "$JOBS_FILE"
	echo "https://data.binance.vision/data/futures/um/monthly/klines/PAXGUSDT/1h/PAXGUSDT-1h-${mo}.zip|$RAW_DIR/rwa_perp_PAXGUSDT_${mo}.zip" >> "$JOBS_FILE"
	echo "https://data.binance.vision/data/futures/um/monthly/fundingRate/PAXGUSDT/PAXGUSDT-fundingRate-${mo}.zip|$RAW_DIR/rwa_fund_PAXGUSDT_${mo}.zip" >> "$JOBS_FILE"
done
for mo in "${XAU_MONTHS[@]}"; do
	echo "https://data.binance.vision/data/futures/um/monthly/klines/XAUUSDT/1h/XAUUSDT-1h-${mo}.zip|$RAW_DIR/rwa_perp_XAUUSDT_${mo}.zip" >> "$JOBS_FILE"
	echo "https://data.binance.vision/data/futures/um/monthly/fundingRate/XAUUSDT/XAUUSDT-fundingRate-${mo}.zip|$RAW_DIR/rwa_fund_XAUUSDT_${mo}.zip" >> "$JOBS_FILE"
done
for mo in "${XAUT_MONTHS[@]}"; do
	echo "https://data.binance.vision/data/spot/monthly/klines/XAUTUSDT/1h/XAUTUSDT-1h-${mo}.zip|$RAW_DIR/rwa_spot_XAUTUSDT_${mo}.zip" >> "$JOBS_FILE"
	echo "https://data.binance.vision/data/futures/um/monthly/klines/XAUTUSDT/1h/XAUTUSDT-1h-${mo}.zip|$RAW_DIR/rwa_perp_XAUTUSDT_${mo}.zip" >> "$JOBS_FILE"
	echo "https://data.binance.vision/data/futures/um/monthly/fundingRate/XAUTUSDT/XAUTUSDT-fundingRate-${mo}.zip|$RAW_DIR/rwa_fund_XAUTUSDT_${mo}.zip" >> "$JOBS_FILE"
done
for sym in XAGUSDT XPTUSDT XPDUSDT; do
	for mo in "${COMM_EARLY_MONTHS[@]}"; do
		echo "https://data.binance.vision/data/futures/um/monthly/fundingRate/${sym}/${sym}-fundingRate-${mo}.zip|$RAW_DIR/rwa_fund_${sym}_${mo}.zip" >> "$JOBS_FILE"
	done
done
for sym in COPPERUSDT CLUSDT BZUSDT NATGASUSDT; do
	for mo in "${COMM_LATE_MONTHS[@]}"; do
		echo "https://data.binance.vision/data/futures/um/monthly/fundingRate/${sym}/${sym}-fundingRate-${mo}.zip|$RAW_DIR/rwa_fund_${sym}_${mo}.zip" >> "$JOBS_FILE"
	done
done

# --- Queue N2 (Quarterly Delivery Futures, <= 2025-09) ---
for spec in "${DELIVERY_SPECS[@]}"; do
	exp="${spec%%:*}"
	mos="${spec#*:}"
	for mo in $mos; do
		if [[ "$mo" > "2025-09" ]]; then
			echo "FATAL: Delivery Holdout fence violated by $exp $mo" >&2
			exit 2
		fi
		echo "https://data.binance.vision/data/futures/um/monthly/klines/BTCUSDT_${exp}/1h/BTCUSDT_${exp}-1h-${mo}.zip|$RAW_DIR/crypto_deliv_um_BTCUSDT_${exp}_${mo}.zip" >> "$JOBS_FILE"
		echo "https://data.binance.vision/data/futures/um/monthly/klines/ETHUSDT_${exp}/1h/ETHUSDT_${exp}-1h-${mo}.zip|$RAW_DIR/crypto_deliv_um_ETHUSDT_${exp}_${mo}.zip" >> "$JOBS_FILE"
		echo "https://data.binance.vision/data/futures/cm/monthly/klines/BTCUSD_${exp}/1h/BTCUSD_${exp}-1h-${mo}.zip|$RAW_DIR/crypto_deliv_cm_BTCUSD_${exp}_${mo}.zip" >> "$JOBS_FILE"
		echo "https://data.binance.vision/data/futures/cm/monthly/klines/ETHUSD_${exp}/1h/ETHUSD_${exp}-1h-${mo}.zip|$RAW_DIR/crypto_deliv_cm_ETHUSD_${exp}_${mo}.zip" >> "$JOBS_FILE"
	done
done

# --- Queue N3 (Top-8 Liquid Crypto 1h + Funding, 2023-12..2025-09) ---
for sym in "${TOP8_CRYPTO[@]}"; do
	for mo in "${CRYPTO_ALL_MONTHS[@]}"; do
		echo "https://data.binance.vision/data/spot/monthly/klines/${sym}/1h/${sym}-1h-${mo}.zip|$RAW_DIR/crypto_spot1h_${sym}_${mo}.zip" >> "$JOBS_FILE"
		echo "https://data.binance.vision/data/futures/um/monthly/klines/${sym}/1h/${sym}-1h-${mo}.zip|$RAW_DIR/crypto_perp1h_${sym}_${mo}.zip" >> "$JOBS_FILE"
		echo "https://data.binance.vision/data/futures/um/monthly/fundingRate/${sym}/${sym}-fundingRate-${mo}.zip|$RAW_DIR/crypto_fund_${sym}_${mo}.zip" >> "$JOBS_FILE"
	done
done

# --- Queue N4 (5m UM Klines for Extreme Funding Microstructure, 2024-01..2025-09) ---
for sym in "${N4_CRYPTO[@]}"; do
	for mo in "${CRYPTO_DEV_MONTHS[@]}"; do
		echo "https://data.binance.vision/data/futures/um/monthly/klines/${sym}/5m/${sym}-5m-${mo}.zip|$RAW_DIR/crypto_perp5m_${sym}_${mo}.zip" >> "$JOBS_FILE"
	done
done

EXPECTED_ZIPS=$(wc -l < "$JOBS_FILE")
xargs -P 12 -I{} bash -c 'IFS="|" read -r u d <<< "{}"; fetch_and_verify "$u" "$d"' < "$JOBS_FILE"

VERIFIED_ZIPS=$(find "$RAW_DIR" -name "*.zip" | wc -l)
TRADFI_HOLDOUT=$(find "$DATA_DIR" -name "*2026-11*" -o -name "*2026-12*" | wc -l)
CRYPTO_HOLDOUT=$(find "$DATA_DIR" -name "crypto_*2025-10*" -o -name "crypto_*2025-11*" -o -name "crypto_*2025-12*" -o -name "crypto_*2026-*" | wc -l)
HOLDOUT_TOTAL=$((TRADFI_HOLDOUT + CRYPTO_HOLDOUT))

echo "=== CHECKSUM & DUAL HOLDOUT FENCE ==="
echo "verified_zips=${VERIFIED_ZIPS}/${EXPECTED_ZIPS} crypto_holdout_files=${CRYPTO_HOLDOUT} tradfi_holdout_files=${TRADFI_HOLDOUT} holdout_files=${HOLDOUT_TOTAL}"
if [[ "$HOLDOUT_TOTAL" -ne 0 || "$VERIFIED_ZIPS" -lt "$EXPECTED_ZIPS" ]]; then
	echo "FATAL: Integrity or Holdout fence failure!" >&2
	exit 2
fi

# ==============================================================================
# CANDIDATE N1: GOLD & COMMODITY RWA CARRY
# ==============================================================================
echo ""
echo "=============================================================================="
echo "CANDIDATE N1: GOLD & COMMODITY RWA CARRY (Dev <= 2026-10-31)"
echo "=============================================================================="

for mo in "${PAXG_MONTHS[@]}"; do
	unzip -p "$RAW_DIR/rwa_spot_PAXGUSDT_${mo}.zip" | awk -F, '$1 ~ /^[0-9]+$/ {print}' >> "$TMPD/n1_spot_PAXG.csv"
	unzip -p "$RAW_DIR/rwa_perp_PAXGUSDT_${mo}.zip" | awk -F, '$1 ~ /^[0-9]+$/ {print}' >> "$TMPD/n1_perp_PAXG.csv"
	unzip -p "$RAW_DIR/rwa_fund_PAXGUSDT_${mo}.zip" | awk -F, '$1 ~ /^[0-9]+$/ {print}' >> "$TMPD/n1_fund_PAXG.csv"
done
for mo in "${XAU_MONTHS[@]}"; do
	unzip -p "$RAW_DIR/rwa_perp_XAUUSDT_${mo}.zip" | awk -F, '$1 ~ /^[0-9]+$/ {print}' >> "$TMPD/n1_perp_XAU.csv"
	unzip -p "$RAW_DIR/rwa_fund_XAUUSDT_${mo}.zip" | awk -F, '$1 ~ /^[0-9]+$/ {print}' >> "$TMPD/n1_fund_XAU.csv"
done
for mo in "${XAUT_MONTHS[@]}"; do
	unzip -p "$RAW_DIR/rwa_spot_XAUTUSDT_${mo}.zip" | awk -F, '$1 ~ /^[0-9]+$/ {print}' >> "$TMPD/n1_spot_XAUT.csv"
	unzip -p "$RAW_DIR/rwa_perp_XAUTUSDT_${mo}.zip" | awk -F, '$1 ~ /^[0-9]+$/ {print}' >> "$TMPD/n1_perp_XAUT.csv"
	unzip -p "$RAW_DIR/rwa_fund_XAUTUSDT_${mo}.zip" | awk -F, '$1 ~ /^[0-9]+$/ {print}' >> "$TMPD/n1_fund_XAUT.csv"
done

echo "--- N1.0 Raw Commodity Perp Funding Distribution (All TradFi/RWA Commodities, <= 2026-10) ---"
printf "%-11s | %5s | %6s | %9s | %7s %7s %7s | %s\n" \
	"SYMBOL" "ROWS" "INT_H" "ANN_MEAN%" "POS%" "ZERO%" "NEG%" "SPOT_HEDGE"
for sym in PAXGUSDT XAUTUSDT XAUUSDT XAGUSDT XPTUSDT XPDUSDT COPPERUSDT CLUSDT BZUSDT NATGASUSDT; do
	hedge="NONE"
	if [[ "$sym" == "PAXGUSDT" || "$sym" == "XAUTUSDT" ]]; then hedge="SPOT+PM"; fi
	if [[ "$sym" == "XAUUSDT" ]]; then hedge="CROSS_PAXG"; fi
	files=("$RAW_DIR"/rwa_fund_"${sym}"_*.zip)
	for z in "${files[@]}"; do unzip -p "$z"; done | awk -F, -v sym="$sym" -v hedge="$hedge" '
		$1 ~ /^[0-9]+$/ {
			n++; ih = $2+0; r = $3+0; sum += r; sum_ih += ih;
			if (r > 0) pos++; else if (r == 0) zer++; else neg++;
			if (n == 1 || $1+0 < tmin) tmin = $1+0;
			if ($1+0 > tmax) tmax = $1+0;
		}
		END {
			days = (tmax - tmin) / 86400000.0;
			if (days < 1) days = 1;
			ann = (sum / days) * 365.0 * 100.0;
			avg_ih = (n > 0) ? sum_ih / n : 0;
			printf "%-11s | %5d | %6.1f | %+8.2f%% | %6.1f%% %6.1f%% %6.1f%% | %s\n",
				sym, n, avg_ih, ann, (pos/n)*100, (zer/n)*100, (neg/n)*100, hedge;
		}
	'
done

echo ""
echo "--- N1.0b XAUUSDT Monthly Funding Regime Decay (2026-01..2026-10) ---"
for mo in "${XAU_MONTHS[@]}"; do
	unzip -p "$RAW_DIR/rwa_fund_XAUUSDT_${mo}.zip" | awk -F, -v mo="$mo" '
		$1 ~ /^[0-9]+$/ { n++; s += ($3+0); if (($3+0) > max || n == 1) max = ($3+0); if (($3+0) < min || n == 1) min = ($3+0); }
		END { printf "  %s | rows=%3d | sum=%+6.2f%% | ann=%+7.2f%% | min=%+6.2fbp max=%+6.2fbp\n", mo, n, s*100, s*12*100, min*10000, max*10000; }
	'
done

echo ""
echo "--- N1.0c PAXG Spot vs XAU TradFi Perp Weekday vs Weekend Tracking Error ---"
awk -F, '
	FILENAME ~ /n1_spot_PAXG/ { t=$1+0; if(t>1e14) t=int(t/1e6); else t=int(t/1e3); if(t>=1767225600 && t<=1793487600) s[t]=$2+0; next; }
	{
		t=int(($1+0)/1000);
		if (!(t in s) || s[t] <= 0) next;
		b = (($2+0) - s[t]) / s[t] * 10000.0;
		day = int(t/86400); dow = (day+4)%7;
		if (dow == 0 || dow == 6) { wn++; ws += b*b; if (wn==1||b<wmin) wmin=b; if (wn==1||b>wmax) wmax=b; }
		else { dn++; ds += b*b; if (dn==1||b<dmin) dmin=b; if (dn==1||b>dmax) dmax=b; }
		if (b < -100 || b > 80) ext++;
	}
	END {
		printf "  WEEKDAY (n=%d): rms=%.1fbp min=%+.1fbp max=%+.1fbp\n", dn, sqrt(ds/dn), dmin, dmax;
		printf "  WEEKEND (n=%d): rms=%.1fbp min=%+.1fbp max=%+.1fbp | extreme_hours(|b|>80/100bp)=%d\n", wn, sqrt(ws/wn), wmin, wmax, ext;
	}
' "$TMPD/n1_spot_PAXG.csv" "$TMPD/n1_perp_XAU.csv"

echo ""
echo "--- N1.1 Gold Carry Simulation (PmCarryLedger Parity: 85% deployable, 15% USDT buf, col=75%-5%=70%, Auto-Repay Headline vs Unrealized Stress) ---"
printf "%-32s | %4s | %7s %7s %7s | %6s %7s | %7s %6s | %5s %5s | %6s\n" \
	"PAIR_WINDOW_POLICY" "DAYS" "NET%" "APR%" "EX_TOP2" "HrMDD%" "SR(0/4)" "FUND$" "INT$" "ENTR" "FLAT%" "uMMR"

run_n1_pair() {
	local label="$1" spot_csv="$2" perp_csv="$3" fund_csv="$4" t_start="$5" t_end="$6"
	awk -F, -v lbl="$label" -v ts0="$t_start" -v ts1="$t_end" '
		FILENAME ~ /spot_/ {
			t = $1 + 0; if (t > 1e14) t = int(t / 1000000); else t = int(t / 1000);
			if (t % 3600 == 0 && t >= ts0 && t <= ts1) so[t] = $2 + 0;
			next;
		}
		FILENAME ~ /perp_/ {
			t = int(($1 + 0) / 1000);
			if (t % 3600 == 0 && t >= ts0 && t <= ts1 && (t in so) && so[t] > 0) {
				po[t] = $2 + 0;
				nH++; hrs[nH] = t;
			}
			next;
		}
		FILENAME ~ /fund_/ {
			t = int((($1 + 0) / 1000.0 + 30.0) / 3600.0) * 3600;
			if (t >= ts0 && t <= ts1) f[t] += ($3 + 0);
			next;
		}
		function sim_gold(tag, mode, is_stress, k_mult, p_exit,    eq0, cm, um, crt, um_free, col_eff, mm_bps, brate, dep_frac, q, ent_p, ent_i, pend, last_f, streak, f72, bas, i, t, j, spot_v, upnl, tot_eq, adj_eq, mm, mmr, min_mmr, pk, mdd, dd, fund_tot, int_tot, fee_tot, entries, flat_h, ntl, f_fee, um_eff, cm_debt, um_debt, ic, iu, sweep, prev_d, dn, dr, s1, s2, md, sdd, sh0, sh4, top1, top2, net, days, ann, ex2_net, ex2_ann, b_min, b_max, b_sum, b_sq, bn, b_mean, b_sd) {
			eq0 = 20000.0; cm = eq0; um = 0.0;
			crt = is_stress ? 0.00286 : 0.00226;
			um_free = is_stress ? 0.0 : 1000.0;
			col_eff = 0.70; # 75% conservative collateral - 5% haircut
			mm_bps = 0.05;
			brate = 0.00002283;
			dep_frac = (mode == "CASH_0.5X") ? 0.50 : 0.85;
			q = 0; ent_p = 0; ent_i = 0; pend = 0;
			last_f = 0; streak = 0;
			min_mmr = 999999.0; pk = eq0; mdd = 0;
			fund_tot = 0; int_tot = 0; fee_tot = 0; entries = 0; flat_h = 0;
			prev_d = eq0; dn = 0; s1 = 0; s2 = 0; top1 = -1e9; top2 = -1e9;

			for (i = 2; i <= nH; i++) {
				t = hrs[i];
				# 1. Funding settlement at t
				if (q > 0 && (t in f)) {
					fp = q * po[t] * f[t];
					um += fp;
					fund_tot += fp;
				}
				# 2. Auto-Repay subwallets (Headline & Stress parity with PmCarryLedger)
				if (mode != "CASH_0.5X") {
					if (um < 0 && cm > 0) {
						sweep = (-um < cm) ? -um : cm;
						cm -= sweep; um += sweep;
					} else if (cm < 0 && um > 0) {
						sweep = (-cm < um) ? -cm : um;
						um -= sweep; cm += sweep;
					}
					# 3. Subwallet borrow interest
					upnl = (q > 0) ? q * (ent_p - po[t]) : 0.0;
					um_eff = is_stress ? (um + upnl) : um;
					cm_debt = (cm < 0) ? -cm : 0.0;
					um_debt = (um_eff < -um_free) ? (-um_eff - um_free) : 0.0;
					ic = cm_debt * brate;
					iu = um_debt * brate;
					cm -= ic; um -= iu;
					int_tot += (ic + iu);
				}
				# 4. Execute pending causal order at t
				if (pend == 1 && q == 0) {
					tot_eq = cm + um;
					ntl = tot_eq * dep_frac;
					if (ntl > 0) {
						f_fee = ntl * (crt / 2.0);
						q = ntl / so[t];
						ent_p = po[t];
						ent_i = i;
						cm -= (ntl + f_fee);
						fee_tot += f_fee;
						entries++;
					}
				} else if (pend == -1 && q > 0) {
					ntl = q * so[t];
					f_fee = ntl * (crt / 2.0);
					cm += (ntl - f_fee);
					um += q * (ent_p - po[t]);
					fee_tot += f_fee;
					q = 0; ent_p = 0;
				}
				pend = 0;

				# 5. MTM equity & uniMMR
				spot_v = q * so[t];
				upnl = (q > 0) ? q * (ent_p - po[t]) : 0.0;
				tot_eq = cm + um + spot_v + upnl;
				if (q == 0) flat_h++;
				if (q > 0) {
					adj_eq = cm + um + spot_v * col_eff + upnl;
					mm = q * po[t] * mm_bps;
					mmr = (mm > 0) ? adj_eq / mm : 999999.0;
					if (mmr < min_mmr) min_mmr = mmr;
				}
				if (tot_eq > pk) pk = tot_eq;
				dd = (pk - tot_eq) / pk;
				if (dd > mdd) mdd = dd;
				if (t % 86400 == 0) {
					dr = (tot_eq - prev_d) / prev_d;
					dn++; s1 += dr; s2 += dr * dr;
					if (dr > top1) { top2 = top1; top1 = dr; }
					else if (dr > top2) { top2 = dr; }
					prev_d = tot_eq;
				}

				# 6. Causal signal update at t -> execute at t+1
				if (t in f) {
					last_f = f[t];
					if (last_f < 0) streak++; else streak = 0;
				}
				if (i < nH) {
					if (mode == "ALWAYS" || mode == "CASH_0.5X") {
						if (q == 0 && i == 2) pend = 1;
					} else if (i > 72) {
						f72 = 0;
						for (j = i - 72; j <= i; j++) if (hrs[j] in f) f72 += f[hrs[j]];
						bas = (po[t] - so[t]) / so[t];
						if (q == 0 && last_f > 0 && f72 >= k_mult * 0.00226 && bas >= 0) pend = 1;
						else if (q > 0 && (i - ent_i) >= 72 && streak >= p_exit) pend = -1;
					}
				}
			}
			# Mark-to-close exit fee at end of window
			if (q > 0) {
				t = hrs[nH];
				ntl = q * so[t];
				f_fee = ntl * (crt / 2.0);
				cm += (ntl - f_fee);
				um += q * (ent_p - po[t]);
				fee_tot += f_fee;
				q = 0;
			}
			tot_eq = cm + um;
			days = (hrs[nH] - hrs[1]) / 86400.0;
			net = (tot_eq / eq0 - 1.0) * 100.0;
			ann = net * (365.0 / days);
			ex2_net = ((tot_eq / eq0) / ((1.0 + (top1 > 0 ? top1 : 0)) * (1.0 + (top2 > 0 ? top2 : 0))) - 1.0) * 100.0;
			ex2_ann = ex2_net * (365.0 / days);
			md = (dn > 0) ? s1 / dn : 0;
			sdd = (dn > 1) ? sqrt((s2 - s1 * s1 / dn) / (dn - 1)) : 0;
			sh0 = (sdd > 0) ? (md / sdd) * sqrt(365.0) : 0;
			sh4 = (sdd > 0) ? ((md - 0.04 / 365.0) / sdd) * sqrt(365.0) : 0;
			if (min_mmr > 9999) min_mmr = 999.9;
			printf "%-32s | %4.0f | %+6.2f%% %+6.2f%% %+6.2f%% | %5.2f%% %+4.1f/%+4.1f | %+7.1f %6.1f | %5d %4.1f%% | %5.1fx\n",
				lbl "_" tag, days, net, ann, ex2_ann, mdd * 100.0, sh0, sh4, fund_tot, int_tot, entries, (flat_h / nH) * 100.0, min_mmr;
		}
		END {
			# Basis stats first
			b_min = 1e9; b_max = -1e9; b_sum = 0; b_sq = 0; bn = 0;
			for (i = 1; i <= nH; i++) {
				b = (po[hrs[i]] - so[hrs[i]]) / so[hrs[i]] * 10000.0;
				if (b < b_min) b_min = b;
				if (b > b_max) b_max = b;
				b_sum += b; b_sq += b * b; bn++;
			}
			b_mean = b_sum / bn;
			b_sd = sqrt((b_sq - b_sum * b_sum / bn) / (bn - 1));
			printf "  [BASIS %-24s] hours=%d mean=%+.1fbp sd=%.1fbp min=%+.1fbp max=%+.1fbp\n",
				lbl, bn, b_mean, b_sd, b_min, b_max;
			sim_gold("ALWAYS_HL", "ALWAYS", 0, 0, 0);
			sim_gold("ALWAYS_STR", "ALWAYS", 1, 0, 0);
			sim_gold("CASH0.5X", "CASH_0.5X", 0, 0, 0);
			sim_gold("PM_k035_HL", "PM", 0, 0.35, 6);
			sim_gold("PM_k035_STR", "PM", 1, 0.35, 6);
			sim_gold("PM_k050_HL", "PM", 0, 0.50, 3);
		}
	' "$spot_csv" "$perp_csv" "$fund_csv"
}

# Epochs:
# 2025-04-01 = 1743465600, 2025-09-30 23:00 = 1759273200
# 2026-01-01 = 1767225600, 2026-04-01 = 1775001600, 2026-08-01 = 1785542400, 2026-10-31 23:00 = 1793487600
run_n1_pair "PAXG_PAXG_25Q2Q3" "$TMPD/n1_spot_PAXG.csv" "$TMPD/n1_perp_PAXG.csv" "$TMPD/n1_fund_PAXG.csv" 1743465600 1759273200
run_n1_pair "PAXG_PAXG_26DEV"  "$TMPD/n1_spot_PAXG.csv" "$TMPD/n1_perp_PAXG.csv" "$TMPD/n1_fund_PAXG.csv" 1767225600 1793487600
run_n1_pair "PAXG_PAXG_92D"    "$TMPD/n1_spot_PAXG.csv" "$TMPD/n1_perp_PAXG.csv" "$TMPD/n1_fund_PAXG.csv" 1785542400 1793487600
run_n1_pair "PAXG_XAU_26DEV"   "$TMPD/n1_spot_PAXG.csv" "$TMPD/n1_perp_XAU.csv"  "$TMPD/n1_fund_XAU.csv"  1767225600 1793487600
run_n1_pair "PAXG_XAU_92D"     "$TMPD/n1_spot_PAXG.csv" "$TMPD/n1_perp_XAU.csv"  "$TMPD/n1_fund_XAU.csv"  1785542400 1793487600
run_n1_pair "XAUT_XAUT_26DEV"  "$TMPD/n1_spot_XAUT.csv" "$TMPD/n1_perp_XAUT.csv" "$TMPD/n1_fund_XAUT.csv" 1775001600 1793487600
run_n1_pair "XAUT_XAU_26DEV"   "$TMPD/n1_spot_XAUT.csv" "$TMPD/n1_perp_XAU.csv"  "$TMPD/n1_fund_XAU.csv"  1775001600 1793487600

# ==============================================================================
# CANDIDATE N2: QUARTERLY DELIVERY FUTURES CASH-AND-CARRY (2024-01..2025-09)
# ==============================================================================
echo ""
echo "=============================================================================="
echo "CANDIDATE N2: QUARTERLY DELIVERY FUTURES CASH-AND-CARRY (Dev 2024-01..2025-09)"
echo "=============================================================================="

for sym in BTCUSDT ETHUSDT; do
	for mo in "${CRYPTO_DEV_MONTHS[@]}"; do
		unzip -p "$RAW_DIR/crypto_spot1h_${sym}_${mo}.zip" | awk -F, '$1 ~ /^[0-9]+$/ {print}' >> "$TMPD/n2_spot_${sym}.csv"
	done
done

for spec in "${DELIVERY_SPECS[@]}"; do
	exp="${spec%%:*}"
	mos="${spec#*:}"
	for mo in $mos; do
		unzip -p "$RAW_DIR/crypto_deliv_um_BTCUSDT_${exp}_${mo}.zip" | awk -F, '$1 ~ /^[0-9]+$/ {print}' >> "$TMPD/n2_um_BTC_${exp}.csv"
		unzip -p "$RAW_DIR/crypto_deliv_um_ETHUSDT_${exp}_${mo}.zip" | awk -F, '$1 ~ /^[0-9]+$/ {print}' >> "$TMPD/n2_um_ETH_${exp}.csv"
		unzip -p "$RAW_DIR/crypto_deliv_cm_BTCUSD_${exp}_${mo}.zip"  | awk -F, '$1 ~ /^[0-9]+$/ {print}' >> "$TMPD/n2_cm_BTC_${exp}.csv"
		unzip -p "$RAW_DIR/crypto_deliv_cm_ETHUSD_${exp}_${mo}.zip"  | awk -F, '$1 ~ /^[0-9]+$/ {print}' >> "$TMPD/n2_cm_ETH_${exp}.csv"
	done
done

echo "--- N2.1 Per-Quarter Contango Basis & Realized Convergence (7 Expiries: 240329..250926) ---"
printf "%-15s | %4s | %8s %8s | %8s %8s | %8s\n" \
	"CONTRACT" "DAYS" "ENT_BAS" "ENT_APR%" "END_BAS" "MAX_ADV" "GROSS_C%"

awk -F, '
	FILENAME ~ /n2_spot_BTCUSDT/ { t=$1+0; if(t>1e14) t=int(t/1e6); else t=int(t/1e3); sp["BTC",t]=$2+0; next; }
	FILENAME ~ /n2_spot_ETHUSDT/ { t=$1+0; if(t>1e14) t=int(t/1e6); else t=int(t/1e3); sp["ETH",t]=$2+0; next; }
	FILENAME ~ /n2_(um|cm)_/ {
		split(FILENAME, a, "/"); fn=a[length(a)]; gsub(/^n2_|\.csv$/, "", fn);
		split(fn, p, "_"); mkt=p[1]; asset=p[2]; expy=p[3];
		t = int(($1+0)/1000);
		# Strictly enforce active pre-expiry bars only (exclude post-expiry vol=0 placeholder candles!)
		if (t >= q_exp[expy]) next;
		if (!((asset SUBSEP t) in sp)) next;
		key = mkt "_" asset "_" expy;
		if (!(key in c_n)) { c_n[key]=0; order[++nk]=key; }
		c_n[key]++;
		c_t[key, c_n[key]] = t;
		c_f[key, c_n[key]] = $2+0;
		c_s[key, c_n[key]] = sp[asset, t];
		next;
	}
	BEGIN {
		# Quarterly roll schedule & exact 08:00 UTC delivery expiry timestamps
		q_start["240329"] = 1704067200; q_exp["240329"] = 1711699200;
		q_start["240628"] = 1711699200; q_exp["240628"] = 1719561600;
		q_start["240927"] = 1719561600; q_exp["240927"] = 1727424000;
		q_start["241227"] = 1727424000; q_exp["241227"] = 1735286400;
		q_start["250328"] = 1735286400; q_exp["250328"] = 1743148800;
		q_start["250627"] = 1743148800; q_exp["250627"] = 1751011200;
		q_start["250926"] = 1751011200; q_exp["250926"] = 1758873600;
	}
	END {
		exps[1]="240329"; exps[2]="240628"; exps[3]="240927"; exps[4]="241227";
		exps[5]="250328"; exps[6]="250627"; exps[7]="250926";
		mkts[1]="cm"; mkts[2]="um";
		assets[1]="BTC"; assets[2]="ETH";

		for (mi=1; mi<=2; mi++) {
			mkt = mkts[mi];
			for (ai=1; ai<=2; ai++) {
				asset = assets[ai];
				for (ei=1; ei<=7; ei++) {
					expy = exps[ei];
					key = mkt "_" asset "_" expy;
					ts_in = q_start[expy];
					ts_ex = q_exp[expy];
					i0 = 0; i1 = c_n[key];
					for (i=1; i<=c_n[key]; i++) {
						if (c_t[key, i] >= ts_in) { i0 = i; break; }
					}
					if (i0 == 0 || i1 <= i0) continue;
					t0 = c_t[key, i0];
					s0 = c_s[key, i0]; f0 = c_f[key, i0];
					# Delivery settlement at 08:00Z converges to exact spot index (f_settle = s_settle = sp[asset, ts_ex])
					# Also check last active 07:00Z bar basis (END_BAS = last traded bar basis before settlement)
					s_last = c_s[key, i1]; f_last = c_f[key, i1];
					days = (ts_ex - t0) / 86400.0;
					eb = (f0 - s0) / s0;
					xb = (f_last - s_last) / s_last;
					max_adv = 0;
					for (i=i0; i<=i1; i++) {
						b = (c_f[key, i] - c_s[key, i]) / c_s[key, i];
						adv = b - eb;
						if (adv > max_adv) max_adv = adv;
					}
					# Exact delivery convergence return (f_settle = s_settle -> exact basis locked at entry = eb!)
					gross = eb;
					printf "%-15s | %4.0f | %+7.1fbp %+7.2f%% | %+7.1fbp %+7.1fbp | %+7.2f%%\n",
						key, days, eb*10000, eb*(365/days)*100, xb*10000, max_adv*10000, gross*100;
				}
			}
		}

		print "";
		print "--- N2.2 Rolling Portfolio Simulation (Exact Delivery Settlement f_settle=spot, Zero Stale-Bar Windfall, 634d) ---";
		printf "%-32s | %7s %7s %7s | %6s %7s | %7s %7s | %5s\n",
			"STRATEGY_VARIANT", "NET_634", "APR%", "EX_TOPQ", "HrMDD%", "SR(0/4)", "FEES$", "INT$", "ROLLS";

		run_n2("CM_ALL_HL",        "cm", 3, 0.0,  0, 0.00226, 0.00100, 1, 7);
		run_n2("CM_ALL_STR",       "cm", 3, 0.0,  1, 0.00286, 0.00200, 1, 7);
		run_n2("CM_2024_Q1Q4_HL",  "cm", 3, 0.0,  0, 0.00226, 0.00100, 1, 4);
		run_n2("CM_2025_Q1Q3_HL",  "cm", 3, 0.0,  0, 0.00226, 0.00100, 5, 7);
		run_n2("CM_2025_Q2Q3_HL",  "cm", 3, 0.0,  0, 0.00226, 0.00100, 6, 7);
		run_n2("CM_GATE8_HL",      "cm", 3, 0.08, 0, 0.00226, 0.00100, 1, 7);
		run_n2("CM_GATE8_STR",     "cm", 3, 0.08, 1, 0.00286, 0.00200, 1, 7);
		run_n2("CM_BTC_ONLY_HL",   "cm", 1, 0.0,  0, 0.00226, 0.00100, 1, 7);
		run_n2("CM_ETH_ONLY_HL",   "cm", 2, 0.0,  0, 0.00226, 0.00100, 1, 7);
		run_n2("UM_ALL_HL",        "um", 3, 0.0,  0, 0.00226, 0.00100, 1, 7);
		run_n2("UM_ALL_STR",       "um", 3, 0.0,  1, 0.00286, 0.00200, 1, 7);
	}
	function run_n2(lbl, mkt, asset_mask, min_ann_gate, is_stress, init_rt, roll_fee, ei_min, ei_max,    eq0, ei, ai, asset, expy, key, ts_in, ts_ex, i, i0, i1, t, t0, s0, f0, st, ft, days, eb, pk, mdd, dd, tot_fees, tot_int, rolls, eq_cur, eq_start_q, best_q_ret, q_ret, prev_d, dn, s1d, s2d, md, sdd, sh0, sh4, tot_days, net, ann, ex1q_net, ex1q_ann, brate, dep, um_free, hr_eq, upnl, um_eff, um_debt, iu, cur_v, a_cnt, a_list, eq_a, q_a, f0_a, s0_a, in_a, cash_a, int_a, b_fee, fee_amt, ref_key, f_map, s_map) {
		eq0 = 20000.0;
		brate = 0.00002283;
		dep = (mkt == "cm") ? 1.0 : 0.85;
		um_free = is_stress ? 0.0 : 1000.0;
		a_cnt = 0;
		if (asset_mask == 1 || asset_mask == 3) a_list[++a_cnt] = "BTC";
		if (asset_mask == 2 || asset_mask == 3) a_list[++a_cnt] = "ETH";

		eq_cur = eq0; pk = eq0; mdd = 0; tot_fees = 0; tot_int = 0; rolls = 0;
		best_q_ret = -1e9;
		prev_d = eq0; dn = 0; s1d = 0; s2d = 0;

		for (ei = ei_min; ei <= ei_max; ei++) {
			expy = exps[ei];
			ts_in = q_start[expy];
			ts_ex = q_exp[expy];
			eq_start_q = eq_cur;
			ref_key = mkt "_BTC_" expy;
			i0 = 0; i1 = c_n[ref_key];
			for (i = 1; i <= i1; i++) if (c_t[ref_key, i] >= ts_in) { i0 = i; break; }
			if (i0 == 0 || i1 <= i0) continue;

			delete f_map; delete s_map;
			for (ai = 1; ai <= a_cnt; ai++) {
				asset = a_list[ai];
				key = mkt "_" asset "_" expy;
				for (i = 1; i <= c_n[key]; i++) {
					f_map[asset, c_t[key, i]] = c_f[key, i];
					s_map[asset, c_t[key, i]] = c_s[key, i];
				}
			}

			t0 = c_t[ref_key, i0];
			days = (ts_ex - t0) / 86400.0;
			for (ai = 1; ai <= a_cnt; ai++) {
				asset = a_list[ai];
				eq_a[ai] = eq_cur / a_cnt;
				s0_a[ai] = s_map[asset, t0];
				f0_a[ai] = f_map[asset, t0];
				eb = (f0_a[ai] - s0_a[ai]) / s0_a[ai];
				if (eb * (365.0 / days) >= min_ann_gate && eb > 0) {
					in_a[ai] = 1;
					b_fee = (ei == ei_min || min_ann_gate > 0) ? (init_rt / 2.0) : roll_fee;
					rolls++;
					fee_amt = (eq_a[ai] * dep) * b_fee;
					eq_a[ai] -= fee_amt;
					tot_fees += fee_amt;
					q_a[ai] = (eq_a[ai] * dep) / s0_a[ai];
					cash_a[ai] = eq_a[ai] * (1.0 - dep);
					int_a[ai] = 0.0;
				} else {
					in_a[ai] = 0; q_a[ai] = 0; cash_a[ai] = eq_a[ai]; int_a[ai] = 0.0;
				}
			}

			for (i = i0 + 1; i <= i1; i++) {
				t = c_t[ref_key, i];
				hr_eq = 0;
				for (ai = 1; ai <= a_cnt; ai++) {
					asset = a_list[ai];
					if (!in_a[ai]) { hr_eq += cash_a[ai]; continue; }
					st = s_map[asset, t]; ft = f_map[asset, t];
					if (st <= 0 || ft <= 0) { st = s0_a[ai]; ft = f0_a[ai]; }
					if (mkt == "cm") {
						cur_v = cash_a[ai] + q_a[ai] * (f0_a[ai] / ft) * st;
					} else {
						upnl = q_a[ai] * (f0_a[ai] - ft);
						if (is_stress) {
							um_eff = upnl - int_a[ai];
							um_debt = (um_eff < -um_free) ? (-um_eff - um_free) : 0.0;
							iu = um_debt * brate;
							int_a[ai] += iu;
							tot_int += iu;
						}
						cur_v = cash_a[ai] + q_a[ai] * st + upnl - int_a[ai];
					}
					hr_eq += cur_v;
				}
				if (hr_eq > pk) pk = hr_eq;
				dd = (pk - hr_eq) / pk;
				if (dd > mdd) mdd = dd;
				if (t % 86400 == 0) {
					dr = (hr_eq - prev_d) / prev_d;
					dn++; s1d += dr; s2d += dr * dr;
					prev_d = hr_eq;
				}
			}

			# Exact delivery settlement at ts_ex: f_settle == s_settle (zero phantom basis profit!)
			eq_cur = 0;
			for (ai = 1; ai <= a_cnt; ai++) {
				asset = a_list[ai];
				if (!in_a[ai]) { eq_cur += cash_a[ai]; continue; }
				st = sp[asset, ts_ex];
				if (st <= 0) st = s_map[asset, c_t[ref_key, i1]];
				ft = st; # Exact index settlement parity
				if (mkt == "cm") {
					cur_v = cash_a[ai] + q_a[ai] * (f0_a[ai] / ft) * st; # == cash + q * f0
				} else {
					cur_v = cash_a[ai] + q_a[ai] * st + q_a[ai] * (f0_a[ai] - ft) - int_a[ai];
				}
				if (ei == ei_max || min_ann_gate > 0) {
					fee_amt = (q_a[ai] * st) * (init_rt / 2.0);
					cur_v -= fee_amt;
					tot_fees += fee_amt;
				}
				eq_cur += cur_v;
			}
			q_ret = (eq_cur / eq_start_q) - 1.0;
			if (q_ret > best_q_ret) best_q_ret = q_ret;
		}

		tot_days = (q_exp[exps[ei_max]] - q_start[exps[ei_min]]) / 86400.0;
		net = (eq_cur / eq0 - 1.0) * 100.0;
		ann = net * (365.0 / tot_days);
		ex1q_net = ((eq_cur / eq0) / (1.0 + (best_q_ret > 0 ? best_q_ret : 0)) - 1.0) * 100.0;
		ex1q_ann = ex1q_net * (365.0 / tot_days);
		md = (dn > 0) ? s1d / dn : 0;
		sdd = (dn > 1) ? sqrt((s2d - s1d * s1d / dn) / (dn - 1)) : 0;
		sh0 = (sdd > 0) ? (md / sdd) * sqrt(365.0) : 0;
		sh4 = (sdd > 0) ? ((md - 0.04 / 365.0) / sdd) * sqrt(365.0) : 0;
		printf "%-32s | %+6.2f%% %+6.2f%% %+6.2f%% | %5.2f%% %+4.1f/%+4.1f | %7.1f %7.1f | %5d\n",
			lbl, net, ann, ex1q_ann, mdd * 100.0, sh0, sh4, tot_fees, tot_int, rolls;
	}
' "$TMPD/n2_spot_BTCUSDT.csv" "$TMPD/n2_spot_ETHUSDT.csv" "$TMPD"/n2_um_*.csv "$TMPD"/n2_cm_*.csv

# ==============================================================================
# CANDIDATE N3: TOP-8 LIQUID CRYPTO DYNAMIC FUNDING CARRY ROTATION
# ==============================================================================
echo ""
echo "=============================================================================="
echo "CANDIDATE N3: TOP-8 CRYPTO DYNAMIC CARRY ROTATION (Dev 2024-01..2025-09, 639d)"
echo "=============================================================================="

for sym in "${TOP8_CRYPTO[@]}"; do
	for mo in "${CRYPTO_ALL_MONTHS[@]}"; do
		unzip -p "$RAW_DIR/crypto_spot1h_${sym}_${mo}.zip" | awk -F, '$1 ~ /^[0-9]+$/ {print}' >> "$TMPD/n3_spot_${sym}.csv"
		unzip -p "$RAW_DIR/crypto_perp1h_${sym}_${mo}.zip" | awk -F, '$1 ~ /^[0-9]+$/ {print}' >> "$TMPD/n3_perp_${sym}.csv"
		unzip -p "$RAW_DIR/crypto_fund_${sym}_${mo}.zip"   | awk -F, '$1 ~ /^[0-9]+$/ {print}' >> "$TMPD/n3_fund_${sym}.csv"
	done
done

echo "--- N3.1 Individual Coin Funding Carry Baseline (2024-01-01..2025-09-30, 639d) ---"
printf "%-10s | %9s | %7s %7s | %9s | %8s\n" "SYMBOL" "ANN_FUND%" "POS_F%" "NEG_F%" "MAX_RALLY" "SPOT_RET%"

awk -F, -v syms="${TOP8_CRYPTO[*]}" '
	BEGIN { ns = split(syms, S, " "); for (i=1; i<=ns; i++) idx[S[i]]=i; t0 = 1704067200; }
	FILENAME ~ /n3_fund_/ {
		split(FILENAME, a, "/"); fn=a[length(a)]; gsub(/^n3_fund_|\.csv$/, "", fn);
		t = int((($1+0)/1000.0 + 30.0)/3600.0)*3600;
		f[fn, t] += ($3+0);
		if (t >= t0) {
			fcnt[fn]++; fsum[fn] += ($3+0);
			if (($3+0) > 0) fpos[fn]++; else if (($3+0) < 0) fneg[fn]++;
		}
		next;
	}
	FILENAME ~ /n3_spot_/ {
		split(FILENAME, a, "/"); fn=a[length(a)]; gsub(/^n3_spot_|\.csv$/, "", fn);
		t = $1+0; if (t > 1e14) t = int(t/1e6); else t = int(t/1e3);
		if (t % 3600 == 0) {
			so[fn, t] = $2+0;
			if (t >= t0) {
				if (!(fn in s_first)) { s_first[fn] = $2+0; s_low[fn] = $2+0; s_maxr[fn] = 0; }
				s_last[fn] = $2+0;
				if (($2+0) < s_low[fn]) s_low[fn] = ($2+0);
				rly = (($2+0) / s_low[fn] - 1.0);
				if (rly > s_maxr[fn]) s_maxr[fn] = rly;
			}
		}
		next;
	}
	FILENAME ~ /n3_perp_/ {
		split(FILENAME, a, "/"); fn=a[length(a)]; gsub(/^n3_perp_|\.csv$/, "", fn);
		t = int(($1+0)/1000);
		if (t % 3600 == 0 && ((fn SUBSEP t) in so) && so[fn, t] > 0) {
			po[fn, t] = $2+0;
			if (fn == S[1]) { nH++; hrs[nH] = t; }
		}
		next;
	}
	function run_n3(lbl, mode, max_slots, sw_buf_bp, is_stress, drop_sym,    eq0, cm, um, crt, um_free, brate, dep_frac, cap_frac, i, j, t, si, s, ok_cnt, ok_s, ord, tmp, ia, ib, active_n, cur_w, tgt_w, best_in, worst_out, worst_f, best_f, f72, bas, spot_v, upnl, tot_eq, adj_eq, mm, mmr, min_mmr, pk, mdd, dd, fund_tot, int_tot, fee_tot, entries, swaps, flat_h, ntl, f_fee, um_eff, cm_debt, um_debt, ic, iu, sweep, prev_d, dn, dr, s1, s2, md, sdd, sh0, sh4, top1, top2, net, days, ann, ex2_net, ex2_ann, col_r, score_start) {
		eq0 = 20000.0; cm = eq0; um = 0.0;
		crt = is_stress ? 0.00286 : 0.00226;
		um_free = is_stress ? 0.0 : 1000.0;
		brate = 0.00002283;
		dep_frac = 0.85;
		cap_frac = (max_slots == 8) ? (0.85 / 8.0) : (max_slots == 5 ? (0.85 / 5.0) : (0.85 / 3.0));
		# Conservative tiered PM collateral ratios minus 500bp haircut
		col_r["BTCUSDT"]=0.95; col_r["ETHUSDT"]=0.95; col_r["SOLUSDT"]=0.90; col_r["BNBUSDT"]=0.90;
		col_r["XRPUSDT"]=0.85; col_r["DOGEUSDT"]=0.85; col_r["ADAUSDT"]=0.75; col_r["AVAXUSDT"]=0.75;

		for (si=1; si<=ns; si++) {
			s = S[si];
			q[s]=0; ent_p[s]=0; ent_i[s]=0; pend[s]=0; last_f[s]=0; streak[s]=0;
			elig[s]=1;
			if (mode == "STATIC3" && si > 3) elig[s]=0;
			if (s == drop_sym) elig[s]=0;
		}
		min_mmr = 999999.0; pk = eq0; mdd = 0;
		fund_tot = 0; int_tot = 0; fee_tot = 0; entries = 0; swaps = 0; flat_h = 0;
		prev_d = eq0; dn = 0; s1 = 0; s2 = 0; top1 = -1e9; top2 = -1e9;
		score_start = 0;

		for (i=2; i<=nH; i++) {
			t = hrs[i];
			is_scored = (t >= t0);
			if (is_scored && score_start == 0) {
				score_start = i;
				# Reset metrics at score_start (2024-01-01) while keeping warmup funding state
				pk = cm + um; prev_d = pk;
				for (si=1; si<=ns; si++) { s=S[si]; if (q[s]>0) pk += q[s]*so[s,t] + q[s]*(ent_p[s]-po[s,t]); }
				eq0 = pk; prev_d = pk;
			}

			# 1. Funding settlements at t
			for (si=1; si<=ns; si++) {
				s = S[si];
				if (q[s] > 0 && ((s SUBSEP t) in f)) {
					fp = q[s] * po[s, t] * f[s, t];
					um += fp;
					if (is_scored) fund_tot += fp;
				}
			}
			# 2. Auto-Repay subwallets
			if (um < 0 && cm > 0) {
				sweep = (-um < cm) ? -um : cm;
				cm -= sweep; um += sweep;
			} else if (cm < 0 && um > 0) {
				sweep = (-cm < um) ? -cm : um;
				um -= sweep; cm += sweep;
			}
			# 3. Subwallet borrow interest
			tot_upnl = 0;
			for (si=1; si<=ns; si++) { s=S[si]; if (q[s]>0) tot_upnl += q[s]*(ent_p[s]-po[s,t]); }
			um_eff = is_stress ? (um + tot_upnl) : um;
			cm_debt = (cm < 0) ? -cm : 0.0;
			um_debt = (um_eff < -um_free) ? (-um_eff - um_free) : 0.0;
			ic = cm_debt * brate; iu = um_debt * brate;
			cm -= ic; um -= iu;
			if (is_scored) int_tot += (ic + iu);

			# 4. Execute pending exits FIRST (freeing slots & cash), then entries (strictly causal)
			for (si=1; si<=ns; si++) {
				s = S[si];
				if (pend[s] == -1 && q[s] > 0) {
					ntl = q[s] * so[s, t];
					f_fee = ntl * (crt / 2.0);
					cm += (ntl - f_fee);
					um += q[s] * (ent_p[s] - po[s, t]);
					if (is_scored) fee_tot += f_fee;
					q[s] = 0; ent_p[s] = 0;
				}
			}
			# Compute current equity for sizing entries
			spot_v = 0; tot_upnl = 0; active_n = 0;
			for (si=1; si<=ns; si++) {
				s = S[si];
				if (q[s] > 0) {
					spot_v += q[s] * so[s, t];
					tot_upnl += q[s] * (ent_p[s] - po[s, t]);
					active_n++;
				}
			}
			tot_eq = cm + um + spot_v + tot_upnl;
			for (si=1; si<=ns; si++) {
				s = S[si];
				if (pend[s] == 1 && q[s] == 0 && active_n < max_slots) {
					ntl = tot_eq * cap_frac;
					max_free = tot_eq * dep_frac - spot_v;
					if (ntl > max_free) ntl = max_free;
					if (ntl > 100.0) {
						f_fee = ntl * (crt / 2.0);
						q[s] = ntl / so[s, t];
						ent_p[s] = po[s, t];
						ent_i[s] = i;
						cm -= (ntl + f_fee);
						spot_v += ntl;
						active_n++;
						if (is_scored) { fee_tot += f_fee; entries++; }
					}
				}
				pend[s] = 0;
			}

			# 5. MTM & uniMMR
			spot_v = 0; tot_upnl = 0; col_v = 0; mm = 0; active_n = 0;
			for (si=1; si<=ns; si++) {
				s = S[si];
				if (q[s] > 0) {
					sv = q[s] * so[s, t];
					spot_v += sv;
					col_v += sv * col_r[s];
					tot_upnl += q[s] * (ent_p[s] - po[s, t]);
					mm += q[s] * po[s, t] * 0.05;
					active_n++;
				}
			}
			tot_eq = cm + um + spot_v + tot_upnl;
			if (is_scored) {
				if (active_n == 0) flat_h++;
				if (mm > 0) {
					adj_eq = cm + um + col_v + tot_upnl;
					mmr = adj_eq / mm;
					if (mmr < min_mmr) min_mmr = mmr;
				}
				if (tot_eq > pk) pk = tot_eq;
				dd = (pk - tot_eq) / pk;
				if (dd > mdd) mdd = dd;
				if (t % 86400 == 0) {
					dr = (tot_eq - prev_d) / prev_d;
					dn++; s1 += dr; s2 += dr * dr;
					if (dr > top1) { top2 = top1; top1 = dr; }
					else if (dr > top2) { top2 = dr; }
					prev_d = tot_eq;
				}
			}

			# 6. Causal signal update at t -> decide for t+1 (only open positions inside scored window so warmup is clean)
			for (si=1; si<=ns; si++) {
				s = S[si];
				if ((s SUBSEP t) in f) {
					last_f[s] = f[s, t];
					if (last_f[s] < 0) streak[s]++; else streak[s] = 0;
				}
			}
			if (i > 72 && i < nH && is_scored) {
				# Compute trailing 72h funding and basis for all eligible coins
				ok_cnt = 0;
				for (si=1; si<=ns; si++) {
					s = S[si];
					if (!elig[s]) continue;
					f72s[s] = 0;
					for (j = i - 72; j <= i; j++) if ((s SUBSEP hrs[j]) in f) f72s[s] += f[s, hrs[j]];
					bass[s] = (po[s, t] - so[s, t]) / so[s, t];
					# Standard PM1 exit: H_min=72h and 6 consecutive negative settlements
					if (q[s] > 0 && (i - ent_i[s]) >= 72 && streak[s] >= 6) {
						pend[s] = -1;
					}
					if (q[s] == 0 && last_f[s] > 0 && f72s[s] >= 0.35 * 0.00226 && bass[s] >= 0) {
						ok_cnt++; ok_s[ok_cnt] = s;
					}
				}
				# Sort candidate entries descending by f72s
				for (ia=1; ia<=ok_cnt; ia++) for (ib=ia+1; ib<=ok_cnt; ib++) {
					if (f72s[ok_s[ib]] > f72s[ok_s[ia]]) { tmp=ok_s[ia]; ok_s[ia]=ok_s[ib]; ok_s[ib]=tmp; }
				}
				# Count remaining active after planned exits
				rem_active = 0;
				for (si=1; si<=ns; si++) { s=S[si]; if (q[s] > 0 && pend[s] != -1) rem_active++; }
				# Fill empty slots from highest f72 candidates
				used_cand = 0;
				for (ia=1; ia<=ok_cnt && rem_active < max_slots; ia++) {
					pend[ok_s[ia]] = 1;
					rem_active++;
					used_cand = ia;
				}
				# Dynamic Rotation swap (only for ROTATE mode when full and a non-held coin beats worst held coin by sw_buf_bp)
				if (mode == "ROTATE" && rem_active == max_slots && used_cand < ok_cnt) {
					best_in = ok_s[used_cand + 1];
					best_f = f72s[best_in];
					worst_out = ""; worst_f = 1e9;
					for (si=1; si<=ns; si++) {
						s = S[si];
						if (q[s] > 0 && pend[s] != -1 && (i - ent_i[s]) >= 72) {
							if (f72s[s] < worst_f) { worst_f = f72s[s]; worst_out = s; }
						}
					}
					if (worst_out != "" && (best_f - worst_f) >= (sw_buf_bp / 10000.0)) {
						pend[worst_out] = -1;
						pend[best_in] = 1;
						swaps++;
					}
				}
			}
		}
		# Close remaining positions at nH
		t = hrs[nH];
		for (si=1; si<=ns; si++) {
			s = S[si];
			if (q[s] > 0) {
				ntl = q[s] * so[s, t];
				f_fee = ntl * (crt / 2.0);
				cm += (ntl - f_fee);
				um += q[s] * (ent_p[s] - po[s, t]);
				fee_tot += f_fee;
				q[s] = 0;
			}
		}
		tot_eq = cm + um;
		days = (hrs[nH] - hrs[score_start]) / 86400.0;
		net = (tot_eq / eq0 - 1.0) * 100.0;
		ann = net * (365.0 / days);
		ex2_net = ((tot_eq / eq0) / ((1.0 + (top1 > 0 ? top1 : 0)) * (1.0 + (top2 > 0 ? top2 : 0))) - 1.0) * 100.0;
		ex2_ann = ex2_net * (365.0 / days);
		md = (dn > 0) ? s1 / dn : 0;
		sdd = (dn > 1) ? sqrt((s2 - s1 * s1 / dn) / (dn - 1)) : 0;
		sh0 = (sdd > 0) ? (md / sdd) * sqrt(365.0) : 0;
		sh4 = (sdd > 0) ? ((md - 0.04 / 365.0) / sdd) * sqrt(365.0) : 0;
		if (min_mmr > 9999) min_mmr = 999.9;
		printf "%-30s | %+6.2f%% %+6.2f%% %+6.2f%% | %5.2f%% %+4.1f/%+4.1f | %+7.1f %6.1f %7.1f | %3d/%2d | %5.1fx\n",
			lbl, net, ann, ex2_ann, mdd * 100.0, sh0, sh4, fund_tot, fee_tot, int_tot, entries, swaps, min_mmr;
	}
	END {
		for (si=1; si<=ns; si++) {
			s = S[si];
			ann_f = (fsum[s] / 639.0) * 365.0 * 100.0;
			sret = (s_last[s] / s_first[s] - 1.0) * 100.0;
			printf "%-10s | %+8.2f%% | %6.1f%% %6.1f%% | %+8.1f%% | %+7.1f%%\n",
				s, ann_f, (fpos[s]/fcnt[s])*100, (fneg[s]/fcnt[s])*100, s_maxr[s]*100, sret;
		}
		print "";
		print "--- N3.2 Portfolio Comparison (PmCarryLedger Parity: 20k USDT, 85% deployable, k=0.35, p=6, H=72h) ---";
		printf "%-30s | %7s %7s %7s | %6s %7s | %7s %6s %7s | %6s | %6s\n",
			"VARIANT", "NET_639", "APR%", "EX_TOP2", "HrMDD%", "SR(0/4)", "FUND$", "FEE$", "INT$", "EN/SW", "uMMR";
		run_n3("PM1_STATIC3_HL",       "STATIC3", 3,   0, 0, "");
		run_n3("PM1_STATIC3_STR",      "STATIC3", 3,   0, 1, "");
		run_n3("PM1_STATIC8_HL",       "STATIC8", 8,   0, 0, "");
		run_n3("PM1_STATIC8_STR",      "STATIC8", 8,   0, 1, "");
		run_n3("PM1_ROT3_BUF0_HL",     "ROTATE",  3,   0, 0, "");
		run_n3("PM1_ROT3_BUF15_HL",    "ROTATE",  3,  15, 0, "");
		run_n3("PM1_ROT3_BUF15_STR",   "ROTATE",  3,  15, 1, "");
		run_n3("PM1_ROT3_BUF30_HL",    "ROTATE",  3,  30, 0, "");
		run_n3("PM1_ROT3_BUF50_HL",    "ROTATE",  3,  50, 0, "");
		run_n3("PM1_ROT3_BUF30_STR",   "ROTATE",  3,  30, 1, "");
		run_n3("PM1_ROT3_BUF50_STR",   "ROTATE",  3,  50, 1, "");
		run_n3("PM1_ROT5_BUF30_HL",    "ROTATE",  5,  30, 0, "");
		run_n3("PM1_ROT5_BUF30_STR",   "ROTATE",  5,  30, 1, "");
		run_n3("PM1_ROT3_NO_DOGE_HL",  "ROTATE",  3,  30, 0, "DOGEUSDT");
		run_n3("PM1_ROT3_NO_SOL_HL",   "ROTATE",  3,  30, 0, "SOLUSDT");
		run_n3("PM1_STATIC8_NO_DOGE",  "STATIC8", 8,   0, 0, "DOGEUSDT");
	}
' "$TMPD"/n3_fund_*.csv "$TMPD"/n3_spot_*.csv "$TMPD"/n3_perp_*.csv

# ==============================================================================
# CANDIDATE N4: EXTREME FUNDING SETTLEMENT MICROSTRUCTURE (5m BARS, CAUSAL)
# ==============================================================================
echo ""
echo "=============================================================================="
echo "CANDIDATE N4: EXTREME FUNDING SETTLEMENT MICROSTRUCTURE (Dev 2024-01..2025-09)"
echo "=============================================================================="

for sym in "${N4_CRYPTO[@]}"; do
	for mo in "${CRYPTO_DEV_MONTHS[@]}"; do
		unzip -p "$RAW_DIR/crypto_perp5m_${sym}_${mo}.zip" | awk -F, '$1 ~ /^[0-9]+$/ {print}' >> "$TMPD/n4_5m_${sym}.csv"
	done
done

printf "%-30s | %5s | %8s %8s %8s | %6s %6s | %8s\n" \
	"SETUP (5 COINS, 2024-01..25-09)" "TRADES" "GROSS_bp" "NET10_bp" "NET14_bp" "WIN_G%" "T_STAT" "EX_TOP2D"

awk -F, -v syms="${N4_CRYPTO[*]}" '
	BEGIN { ns = split(syms, S, " "); for (i=1; i<=ns; i++) idx[S[i]]=i; t0 = 1704067200; }
	FILENAME ~ /n3_fund_/ {
		split(FILENAME, a, "/"); fn=a[length(a)]; gsub(/^n3_fund_|\.csv$/, "", fn);
		if (!(fn in idx)) next;
		t = int((($1+0)/1000.0 + 30.0)/3600.0)*3600;
		if (t >= t0 - 28800) f[fn, t] += ($3+0);
		if (t >= t0) { fn_n++; f_sym[fn_n]=fn; f_ts[fn_n]=t; f_val[fn_n]=($3+0); }
		next;
	}
	FILENAME ~ /n4_5m_/ {
		split(FILENAME, a, "/"); fn=a[length(a)]; gsub(/^n4_5m_|\.csv$/, "", fn);
		if (!(fn in idx)) next;
		t = int(($1+0)/1000);
		# Only store 5m bars within +/- 65 minutes of 8h boundaries (00Z, 08Z, 16Z) to keep memory tiny
		rem = t % 28800;
		if (rem <= 3900 || rem >= 28800 - 3900) {
			op[fn, t] = $2+0;
			cl[fn, t] = $5+0;
		}
		next;
	}
	function eval_n4(lbl, mode, thresh_bp, off_in, off_out,    k, s, t, rv, sig, p_in, p_out, dir, gross_bp, fund_bp, n, sum, sq, win, day, d_pnl, d, t1, t2, mean, sd, tstat, ex2_sum, ex2_mean) {
		n = 0; sum = 0; sq = 0; win = 0;
		delete d_pnl;
		for (k = 1; k <= fn_n; k++) {
			s = f_sym[k]; t = f_ts[k]; rv = f_val[k];
			if (mode == "POST") {
				# Strictly post-settlement: f(t) is 100% known at t; enter at t + off_in (no funding paid/received)
				sig = rv * 10000.0;
				if (sig >= thresh_bp) dir = -1;       # Short after extreme positive funding
				else if (sig <= -thresh_bp) dir = 1;  # Long after extreme negative funding
				else continue;
				fund_bp = 0.0;
			} else {
				# Strictly causal pre-to-post: signal uses ONLY f(t - 8h), hold across t so earn real f(t)
				if (!((s SUBSEP (t - 28800)) in f)) continue;
				sig = f[s, t - 28800] * 10000.0;
				if (sig >= thresh_bp) dir = -1;       # Short across settlement -> earn +f(t)
				else if (sig <= -thresh_bp) dir = 1;  # Long across settlement -> earn -f(t)
				else continue;
				fund_bp = (-dir) * rv * 10000.0;
			}
			if (!((s SUBSEP (t + off_in)) in op) || !((s SUBSEP (t + off_out - 300)) in cl)) continue;
			p_in = op[s, t + off_in];
			p_out = cl[s, t + off_out - 300];
			if (p_in <= 0 || p_out <= 0) continue;
			gross_bp = dir * ((p_out - p_in) / p_in) * 10000.0 + fund_bp;
			n++; sum += gross_bp; sq += gross_bp * gross_bp;
			if (gross_bp > 0) win++;
			day = int(t / 86400);
			d_pnl[day] += gross_bp;
		}
		if (n < 2) {
			printf "%-30s | %5d |      n/a      n/a      n/a |    n/a    n/a |      n/a\n", lbl, n;
			return;
		}
		mean = sum / n;
		sd = sqrt((sq - sum * sum / n) / (n - 1));
		tstat = (sd > 0) ? (mean / (sd / sqrt(n))) : 0;
		t1 = -1e9; t2 = -1e9;
		for (d in d_pnl) {
			if (d_pnl[d] > t1) { t2 = t1; t1 = d_pnl[d]; }
			else if (d_pnl[d] > t2) { t2 = d_pnl[d]; }
		}
		ex2_sum = sum - (t1 > 0 ? t1 : 0) - (t2 > 0 ? t2 : 0);
		ex2_mean = ex2_sum / n;
		printf "%-30s | %5d | %+7.2fbp %+7.2fbp %+7.2fbp | %5.1f%% %+6.2f | %+7.2fbp\n",
			lbl, n, mean, mean - 10.0, mean - 14.0, (win / n) * 100.0, tstat, ex2_mean - 10.0;
	}
	END {
		eval_n4("POST_5bp_T+5m_to_T+15m",   "POST", 5.0,  300,   900);
		eval_n4("POST_5bp_T+5m_to_T+30m",   "POST", 5.0,  300,  1800);
		eval_n4("POST_5bp_T+5m_to_T+60m",   "POST", 5.0,  300,  3600);
		eval_n4("POST_3bp_T+5m_to_T+30m",   "POST", 3.0,  300,  1800);
		eval_n4("POST_8bp_T+5m_to_T+30m",   "POST", 8.0,  300,  1800);
		eval_n4("PREPOST_5bp_T-15m_T+15m",  "PRE",  5.0, -900,   900);
		eval_n4("PREPOST_5bp_T-15m_T+30m",  "PRE",  5.0, -900,  1800);
		eval_n4("PREPOST_5bp_T-30m_T+30m",  "PRE",  5.0,-1800,  1800);
		eval_n4("PREPOST_5bp_T-15m_T+60m",  "PRE",  5.0, -900,  3600);
		eval_n4("PREPOST_8bp_T-15m_T+30m",  "PRE",  8.0, -900,  1800);
		print "";
		print "--- N4.2 Adversarial Check: Reversed Continuation Sign (Timestamp-Clustered, T+5m..T+60m) ---";
		printf "%-24s | %4s %4s | %8s %8s %8s | %6s | %8s %8s\n",
			"CONTINUATION_SUBSET", "EVTS", "TRDS", "GROSS_bp", "NET10_bp", "NET14_bp", "CL_T", "EX_T2D10", "EX_T5D10";
		eval_cont("ALL_th5bp",       5.0, 0);
		eval_cont("ALL_th3bp",       3.0, 0);
		eval_cont("ALL_th2bp",       2.0, 0);
		eval_cont("ALL_th1.5bp",     1.5, 0);
		eval_cont("2024H1_th3bp",    3.0, 1);
		eval_cont("2024H2_th3bp",    3.0, 2);
		eval_cont("2025_th3bp",      3.0, 3);
		eval_cont("2025_th2bp",      2.0, 3);
	}
	function eval_cont(lbl, th, per_f,    k, s, t, rv, dir, p0, p1, ret, ev_sum, ev_cnt, day_ev, ev, d, ne, nt, sum_ev, sq_ev, mean_ev, sd_ev, tstat, arr, nd, i, j, tmp, sum_ex2, sum_ex5) {
		delete ev_sum; delete ev_cnt; nt = 0;
		for (k = 1; k <= fn_n; k++) {
			s = f_sym[k]; t = f_ts[k]; rv = f_val[k] * 10000.0;
			if (per_f == 1 && (t < 1704067200 || t >= 1719792000)) continue;
			if (per_f == 2 && (t < 1719792000 || t >= 1735689600)) continue;
			if (per_f == 3 && t < 1735689600) continue;
			if (rv >= th) dir = 1; else if (rv <= -th) dir = -1; else continue;
			if (!((s SUBSEP (t + 300)) in op) || !((s SUBSEP (t + 3300)) in cl)) continue;
			p0 = op[s, t + 300]; p1 = cl[s, t + 3300];
			ret = dir * (p1 - p0) / p0 * 10000.0;
			ev_sum[t] += ret; ev_cnt[t]++; nt++;
		}
		ne = 0; sum_ev = 0; sq_ev = 0;
		for (ev in ev_cnt) { v = ev_sum[ev] / ev_cnt[ev]; ne++; sum_ev += v; sq_ev += v * v; }
		if (ne < 2) { printf "%-24s | %4d %4d | n/a\n", lbl, ne, nt; return; }
		mean_ev = sum_ev / ne;
		sd_ev = sqrt((sq_ev - sum_ev * sum_ev / ne) / (ne - 1));
		tstat = (sd_ev > 0) ? (mean_ev / (sd_ev / sqrt(ne))) : 0;
		delete day_ev;
		for (ev in ev_cnt) { d = int(ev / 86400); day_ev[d] += (ev_sum[ev] / ev_cnt[ev] - 10.0); }
		nd = 0; for (d in day_ev) { nd++; arr[nd] = day_ev[d]; }
		for (i=1; i<=nd; i++) for (j=i+1; j<=nd; j++) if (arr[j] > arr[i]) { tmp=arr[i]; arr[i]=arr[j]; arr[j]=tmp; }
		sum_ex2 = 0; sum_ex5 = 0;
		for (i=1; i<=nd; i++) { if (i > 2) sum_ex2 += arr[i]; if (i > 5) sum_ex5 += arr[i]; }
		printf "%-24s | %4d %4d | %+7.2fbp %+7.2fbp %+7.2fbp | %+6.2f | %+7.2fbp %+7.2fbp\n",
			lbl, ne, nt, mean_ev, mean_ev - 10.0, mean_ev - 14.0, tstat, sum_ex2 / ne, sum_ex5 / ne;
	}
' "$TMPD"/n3_fund_*.csv "$TMPD"/n4_5m_*.csv
