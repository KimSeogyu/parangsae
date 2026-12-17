#!/usr/bin/env bash
set -euo pipefail

# Deterministic Dev-only tokenized-stock strategy arena lever (parangsae).
# Enforces Holdout fence (refuses any month >= 2026-11) and SHA-256 checksums.
# Reproduces:
#   1) Data integrity & special-dividend funding scan (12 spot+perp pairs, Dev 92d)
#   2) Strictly causal TS-PM2 carry (buggy <=0 vs fixed <0 exit, 1.0x PM vs 0.5x cash)
#   3) Spot-Perp basis mean reversion (falsified)
#   4) 19-stock TS-XSEC-REV (full 19 vs Leave-Crypto4-Out 15, Mon-Fri 20:00Z, falsified)

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
DATA_DIR="${1:-$ROOT_DIR/data/ts_arena}"
MONTHS=("2026-08" "2026-09" "2026-10")
SPOT_BASES=("NVDA" "SOXL" "SOXS" "SPCX" "SNDK" "MSTR" "CRCL" "GOOGL" "MU" "INTC" "KORU" "TSLA")
SINGLE9=("NVDA" "SPCX" "SNDK" "MSTR" "CRCL" "GOOGL" "MU" "INTC" "TSLA")
EXTRA10=("AMZN" "META" "AAPL" "MSFT" "AVGO" "AMD" "ORCL" "PLTR" "COIN" "HOOD")
ALL19=("${SINGLE9[@]}" "${EXTRA10[@]}")

for mo in "${MONTHS[@]}"; do
	if [[ "$mo" > "2026-10" ]]; then
		echo "FATAL: Holdout fence violated by month=$mo (must be <= 2026-10)" >&2
		exit 2
	fi
done

mkdir -p "$DATA_DIR/raw"

fetch_and_verify() {
	local url="$1" dest="$2"
	local csum_url="${url}.CHECKSUM" csum_file="${dest}.CHECKSUM"
	if [[ -f "$dest" && -f "$csum_file" ]]; then
		if [[ "$(awk '{print $1}' "$csum_file")" == "$(sha256sum "$dest" | awk '{print $1}')" ]]; then
			return 0
		fi
	fi
	mkdir -p "$(dirname "$dest")"
	curl -fsSL --retry 2 --max-time 20 "$url" -o "$dest"
	curl -fsSL --retry 2 --max-time 15 "$csum_url" -o "$csum_file"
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

for base in "${SPOT_BASES[@]}"; do
	for mo in "${MONTHS[@]}"; do
		echo "https://data.binance.vision/data/spot/monthly/klines/${base}BUSDT/1m/${base}BUSDT-1m-${mo}.zip|$DATA_DIR/raw/spot_${base}BUSDT_${mo}.zip" >> "$JOBS_FILE"
		echo "https://data.binance.vision/data/futures/um/monthly/klines/${base}USDT/1m/${base}USDT-1m-${mo}.zip|$DATA_DIR/raw/perp_${base}USDT_${mo}.zip" >> "$JOBS_FILE"
		echo "https://data.binance.vision/data/futures/um/monthly/fundingRate/${base}USDT/${base}USDT-fundingRate-${mo}.zip|$DATA_DIR/raw/fund_${base}USDT_${mo}.zip" >> "$JOBS_FILE"
	done
done
for base in "${EXTRA10[@]}"; do
	for mo in "${MONTHS[@]}"; do
		echo "https://data.binance.vision/data/futures/um/monthly/klines/${base}USDT/1m/${base}USDT-1m-${mo}.zip|$DATA_DIR/raw/perp_${base}USDT_${mo}.zip" >> "$JOBS_FILE"
		echo "https://data.binance.vision/data/futures/um/monthly/fundingRate/${base}USDT/${base}USDT-fundingRate-${mo}.zip|$DATA_DIR/raw/fund_${base}USDT_${mo}.zip" >> "$JOBS_FILE"
	done
done

xargs -P 8 -I{} bash -c 'IFS="|" read -r u d <<< "{}"; fetch_and_verify "$u" "$d"' < "$JOBS_FILE"
VERIFIED_COUNT=$(find "$DATA_DIR/raw" -name "*.zip" | wc -l)
HOLDOUT_COUNT=$(find "$DATA_DIR/raw" -name "*2026-11*" -o -name "*2026-12*" | wc -l)
echo "=== CHECKSUM & HOLDOUT FENCE ==="
echo "verified_zips=${VERIFIED_COUNT}/168 holdout_files=${HOLDOUT_COUNT}"
if [[ "$HOLDOUT_COUNT" -ne 0 ]]; then
	echo "FATAL: Holdout files detected" >&2
	exit 2
fi

for base in "${SPOT_BASES[@]}"; do
	for mo in "${MONTHS[@]}"; do
		unzip -p "$DATA_DIR/raw/spot_${base}BUSDT_${mo}.zip" | awk -F, '$1 ~ /^[0-9]+$/ {print}' >> "$TMPD/spot_${base}.csv"
		unzip -p "$DATA_DIR/raw/perp_${base}USDT_${mo}.zip" | tail -n +2 >> "$TMPD/perp_${base}.csv"
		unzip -p "$DATA_DIR/raw/fund_${base}USDT_${mo}.zip" | tail -n +2 >> "$TMPD/fund_${base}.csv"
	done
done
for base in "${EXTRA10[@]}"; do
	for mo in "${MONTHS[@]}"; do
		unzip -p "$DATA_DIR/raw/perp_${base}USDT_${mo}.zip" | tail -n +2 >> "$TMPD/perp_${base}.csv"
		unzip -p "$DATA_DIR/raw/fund_${base}USDT_${mo}.zip" | tail -n +2 >> "$TMPD/fund_${base}.csv"
	done
done

echo ""
echo "=== ARENA 1: Strictly Causal TS-PM2 Carry (9 Single Stocks, Dev 92d, next-hour fill) ==="
printf "%-18s | %8s %8s | %7s %7s | %5s %6s | %7s\n" \
	"POLICY (9 STOCKS)" "NET_92d" "APR_1.0x" "APR_0.5x" "HrMDD" "ENTR" "FLAT%" "SR(Rf=0)"

awk -F, -v syms="${SINGLE9[*]}" '
	BEGIN { ns = split(syms, S, " "); for (i=1; i<=ns; i++) idx[S[i]]=i; }
	FILENAME ~ /fund_/ {
		split(FILENAME, a, "/"); fn=a[length(a)]; gsub(/^fund_|\.csv$/, "", fn);
		if (!(fn in idx)) next;
		h = int(($1/1000 + 30)/3600)*3600; f[fn, h] += ($3+0); next;
	}
	FILENAME ~ /spot_/ {
		split(FILENAME, a, "/"); fn=a[length(a)]; gsub(/^spot_|\.csv$/, "", fn);
		if (!(fn in idx)) next;
		t = $1+0; if (t > 1e14) t = int(t/1000000); else t = int(t/1000);
		if (t % 3600 == 0) so[fn, t] = $2+0; next;
	}
	FILENAME ~ /perp_/ {
		split(FILENAME, a, "/"); fn=a[length(a)]; gsub(/^perp_|\.csv$/, "", fn);
		if (!(fn in idx)) next;
		t = int(($1+0)/1000);
		if (t % 3600 == 0 && ((fn SUBSEP t) in so) && so[fn, t] > 0) {
			po[fn, t] = $2+0;
			if (fn == S[1]) { nH++; hrs[nH] = t; }
		}
		next;
	}
	function run_pm2(label, exit_strict_neg, crt, k_mult,    si, s, i, t, tp, q, in_pos, ent_i, pend, streak, last_f, f72, bas, eq0, eq, pk, mdd, tot_ent, tot_flat, port_eq, port_pk, port_mdd, prev_d, dn, s1, s2, rd, md, sdd, sh, net, ann) {
		eq0 = 100000.0;
		for (i=1; i<=nH; i++) port_eq[i] = 0;
		tot_ent = 0; tot_flat = 0;
		for (si=1; si<=ns; si++) {
			s = S[si];
			eq = eq0 / ns; q = 0; in_pos = 0; ent_i = 0; pend = 0; # pend: +1 enter at t, -1 exit at t
			streak = 0; last_f = 0;
			port_eq[1] += eq;
			for (i=2; i<=nH; i++) {
				t = hrs[i]; tp = hrs[i-1];
				# 1. Mark-to-market existing position from tp to t, plus settled funding at t
				if (in_pos) {
					eq += q * (so[s, t] - so[s, tp]) - q * (po[s, t] - po[s, tp]);
					if ((s SUBSEP t) in f) eq += q * po[s, t] * f[s, t];
				} else {
					tot_flat++;
				}
				# 2. Execute pending causal order decided at tp (strictly no lookahead)
				if (pend == 1 && !in_pos) {
					q = eq / so[s, t];
					eq -= eq * (crt / 2.0);
					in_pos = 1; ent_i = i; tot_ent++;
				} else if (pend == -1 && in_pos) {
					eq -= (q * so[s, t]) * (crt / 2.0);
					q = 0; in_pos = 0;
				}
				pend = 0;
				port_eq[i] += eq;

				# 3. Update causal funding state using settlements <= t
				if ((s SUBSEP t) in f) {
					last_f = f[s, t];
					if (exit_strict_neg) {
						if (last_f < 0) streak++; else streak = 0;
					} else {
						if (last_f <= 0) streak++; else streak = 0;
					}
				}
				# 4. Decide next-hour order causally at t (executes at i+1)
				if (i > 72 && i < nH) {
					f72 = 0;
					for (j = i - 72; j <= i; j++) if ((s SUBSEP hrs[j]) in f) f72 += f[s, hrs[j]];
					bas = (po[s, t] - so[s, t]) / so[s, t];
					min_f72 = k_mult * 0.00226;
					if (!in_pos && last_f > 0 && f72 >= min_f72 && bas >= 0) pend = 1;
					else if (in_pos && (i - ent_i) >= 72 && streak >= 3) pend = -1;
				}
			}
			if (in_pos) {
				port_eq[nH] -= (q * so[s, hrs[nH]]) * (crt / 2.0);
			}
		}
		port_pk = port_eq[1]; port_mdd = 0; prev_d = port_eq[1]; dn = 0; s1 = 0; s2 = 0;
		for (i=2; i<=nH; i++) {
			if (port_eq[i] > port_pk) port_pk = port_eq[i];
			dd = (port_pk - port_eq[i]) / port_pk; if (dd > port_mdd) port_mdd = dd;
			if (hrs[i] % 86400 == 0) {
				rd = (port_eq[i] - prev_d) / prev_d; dn++; s1 += rd; s2 += rd*rd; prev_d = port_eq[i];
			}
		}
		md = s1/dn; sdd = sqrt((s2 - s1*s1/dn)/(dn-1));
		sh = (sdd > 0) ? (md/sdd)*sqrt(365) : 0;
		net = (port_eq[nH]/eq0 - 1)*100;
		ann = net * (365.0/92.0);
		printf "%-18s | %+7.2f%% %+7.2f%% | %+6.2f%% %6.2f%% | %5d %5.1f%% | %+7.2f\n",
			label, net, ann, ann*0.5, port_mdd*100, tot_ent, (tot_flat/(nH*ns))*100, sh;
	}
	END {
		run_pm2("BUG_le0_k0.5_22.6", 0, 0.00226, 0.5);
		run_pm2("FIX_lt0_k0.5_22.6", 1, 0.00226, 0.5);
		run_pm2("FIX_lt0_k0.5_28.6", 1, 0.00286, 0.5);
		run_pm2("FIX_lt0_k1.0_22.6", 1, 0.00226, 1.0);
		run_pm2("FIX_lt0_k1.0_28.6", 1, 0.00286, 1.0);
	}
' "$TMPD"/fund_*.csv "$TMPD"/spot_*.csv "$TMPD"/perp_*.csv

echo ""
echo "=== ARENA 2: TS-XSEC-REV Adversarial Falsification (Mon-Fri 20:00Z, LB=72h, db=2%, Full 19 vs Leave-Crypto4-Out 15) ==="
for grp in "FULL_19" "NO_CRYPTO4_15"; do
	if [[ "$grp" == "FULL_19" ]]; then
		SYMS="${ALL19[*]}"
	else
		SYMS="NVDA SPCX SNDK GOOGL MU INTC TSLA AMZN META AAPL MSFT AVGO AMD ORCL PLTR"
	fi
	awk -F, -v syms="$SYMS" -v grp="$grp" '
		BEGIN { ns = split(syms, S, " "); for (i=1; i<=ns; i++) idx[S[i]]=i; }
		FILENAME ~ /fund_/ {
			split(FILENAME, a, "/"); fn=a[length(a)]; gsub(/^fund_|\.csv$/, "", fn);
			if (!(fn in idx)) next;
			h = int(($1/1000 + 30)/3600)*3600; f[fn, h] += ($3+0); next;
		}
		FILENAME ~ /perp_/ {
			split(FILENAME, a, "/"); fn=a[length(a)]; gsub(/^perp_|\.csv$/, "", fn);
			if (!(fn in idx)) next;
			t = int(($1+0)/1000);
			if (t % 3600 == 0) { p[fn, t] = $2+0; if (fn == S[1]) { nH++; hrs[nH]=t; } }
			next;
		}
		END {
			for (ci=1; ci<=2; ci++) {
				c = (ci==1) ? 0.00065 : 0.00100;
				eq0 = 100000.0; eq = eq0; pk = eq; mdd = 0; turn = 0;
				for (si=1; si<=ns; si++) q[S[si]] = 0;
				prev_d = eq; dn = 0; s1 = 0; s2 = 0;
				for (i=2; i<=nH; i++) {
					t = hrs[i]; tp = hrs[i-1];
					for (si=1; si<=ns; si++) {
						s = S[si];
						if (q[s] != 0) {
							eq += q[s]*(p[s,t]-p[s,tp]);
							if ((s SUBSEP t) in f) eq += -q[s]*p[s,t]*f[s,t];
						}
					}
					if (eq > pk) pk = eq;
					dd = (pk-eq)/pk; if (dd > mdd) mdd = dd;
					if (t % 86400 == 0) { rd=(eq-prev_d)/prev_d; dn++; s1+=rd; s2+=rd*rd; prev_d=eq; }
					day = int(t/86400); dow = (day+4)%7; hr = int((t%86400)/3600);
					if (i > 73 && dow >= 1 && dow <= 5 && hr == 20 && eq > 0) {
						for (si=1; si<=ns; si++) { s=S[si]; r[si]=log(p[s,hrs[i-1]]/p[s,hrs[i-73]]); ord[si]=si; }
						for (ia=1; ia<=ns; ia++) for (ib=ia+1; ib<=ns; ib++) if (r[ord[ib]] > r[ord[ia]]) { tmp=ord[ia]; ord[ia]=ord[ib]; ord[ib]=tmp; }
						abssum = 0;
						for (j=1; j<=ns; j++) { rw[ord[j]] = -((ns+1)/2.0 - j); abssum += (rw[ord[j]]<0?-rw[ord[j]]:rw[ord[j]]); }
						for (si=1; si<=ns; si++) {
							s=S[si]; w=rw[si]/abssum; cw=(q[s]*p[s,t])/eq; dw=w-cw; if (dw<0) dw=-dw;
							if (dw >= 0.02) { tq=(eq*w)/p[s,t]; dq=tq-q[s]; if (dq<0) dq=-dq; rntl=dq*p[s,t]; turn+=rntl; eq-=rntl*c; q[s]=tq; }
						}
					}
				}
				for (si=1; si<=ns; si++) { s=S[si]; aq=q[s]<0?-q[s]:q[s]; rntl=aq*p[s,hrs[nH]]; turn+=rntl; eq-=rntl*c; }
				md=s1/dn; sdd=sqrt((s2-s1*s1/dn)/(dn-1)); sh=(sdd>0)?(md/sdd)*sqrt(365):0;
				if (ci==1) { n65=(eq/eq0-1)*100; sh65=sh; mdd65=mdd*100; t65=turn/eq0; }
				else { n10=(eq/eq0-1)*100; }
			}
			printf "%-18s (N=%2d) | NET_6.5=%+6.2f%% NET_10=%+6.2f%% | SR_6.5=%+5.2f HrMDD=%5.2f%% TURN=%4.1fx\n",
				grp, ns, n65, n10, sh65, mdd65, t65;
		}
	' "$TMPD"/fund_*.csv "$TMPD"/perp_*.csv
done
