# Binance Portfolio Margin Shadow Live Operations Runbook

## 1. Scope and safety boundary

This runbook governs the **1 to 2 week Shadow Live** stage (PR-08) for `parangsae` multi-symbol Binance Portfolio Margin (`/papi/v1`) funding carry on a personal Linux host.

- **Implementation status (2026-12-16).** This repository implements the pure library layer in `crates/execution/src/papi/` (`codec`, `reconcile`, `shadow`). The host wrapper binary `/usr/local/bin/parangsae-pm-shadow` referenced in Sections 2, 4, 5, and 6 is a planned deployment target and does not exist in `Cargo.toml` or `src/bin/` yet.
- **Allowed endpoints in Shadow Live.**
  - Read-only signed queries: `GET /papi/v1/account`, `GET /papi/v1/balance`, `GET /papi/v1/um/positionRisk`, and `GET /sapi/v1/account/apiRestrictions`
  - Emergency cancel-all only: `DELETE /papi/v1/um/allOpenOrders`, `DELETE /papi/v1/margin/allOpenOrders`
  - Public market feeds: Spot and USD-M `bookTicker`, `markPrice`, and `fundingRate`
- **No live order submission.** `crates/execution` exposes no `POST` order method in non-test builds (enforced by `#[cfg(test)]` gates and `compile_fail` doctests in `crates/execution/src/papi/mod.rs` and `crates/execution/src/demo/mod.rs`, `crates/execution/tests/no_live_client.rs`, and `spec/arch/ArchitecturePolicy.tla`). `crates/execution/tests/source_guards.rs` also bans floats and `std::env` reads in `src/`.
- **Human gate (`AGENTS.md` #12).** Moving from Shadow Live to Canary (PR-09, 1M to 3M KRW live orders) requires explicit human sign-off on every criterion in Section 7.

---

## 2. Host, Network, and Geo-Block (HTTP 451) Pre-Flight

### 2.1 Host Baseline
- Dedicated Linux host (Ubuntu 24.04 LTS / Debian 12) with UPS or clean reboot recovery, static residential/VPS egress IP or pinned WireGuard VPN gateway.
- Clock sync via `chrony` or `systemd-timesyncd` so local UTC offset stays strictly below `250 ms` against Binance server time (`recvWindow = 5000 ms`).
- Dedicated non-login service user `parangsae` and state directories:

```bash
sudo useradd --system --home-dir /var/lib/parangsae --shell /usr/sbin/nologin parangsae
sudo install -d -o parangsae -g parangsae -m 0750 \
  /var/lib/parangsae \
  /var/lib/parangsae/wal \
  /var/lib/parangsae/snapshots \
  /var/lib/parangsae/traces \
  /var/lib/parangsae/run
sudo install -d -o root -g parangsae -m 0750 /etc/parangsae
```

### 2.2 Geo-Block HTTP 451 and Clock Skew Pre-Flight Script

Run this check from the exact egress interface used by `parangsae-pm-shadow` before creating an API key whitelist and before every host/VPN change:

```bash
#!/usr/bin/env bash
set -euo pipefail

EGRESS_IP="$(curl -fsS --max-time 5 https://api.ipify.org)"
echo "Verified egress IP: ${EGRESS_IP}"

for endpoint in \
  "https://papi.binance.com/papi/v1/ping" \
  "https://fapi.binance.com/fapi/v1/time" \
  "https://api.binance.com/api/v3/time"
do
  code="$(curl -sS -o /tmp/binance-preflight.json -w '%{http_code}' --max-time 5 "${endpoint}")"
  echo "${endpoint} -> HTTP ${code}"
  if [[ "${code}" == "451" ]]; then
    echo "BLOCKED: HTTP 451 restricted jurisdiction on ${endpoint}. Stop immediately and relocate egress IP/VPN." >&2
    rm -f /tmp/binance-preflight.json
    exit 1
  fi
  if [[ "${code}" != "200" ]]; then
    echo "ERROR: Unexpected HTTP ${code} from ${endpoint}" >&2
    rm -f /tmp/binance-preflight.json
    exit 1
  fi
done

SERVER_MS="$(jq -r '.serverTime' /tmp/binance-preflight.json)"
LOCAL_MS="$(date +%s%3N)"
SKEW_MS=$(( LOCAL_MS - SERVER_MS ))
ABS_SKEW_MS="${SKEW_MS#-}"
rm -f /tmp/binance-preflight.json

echo "Clock skew: ${SKEW_MS} ms (limit: 250 ms)"
if (( ABS_SKEW_MS > 250 )); then
  echo "ERROR: Clock skew ${ABS_SKEW_MS} ms exceeds 250 ms budget." >&2
  exit 1
fi
echo "PRE-FLIGHT PASS"
```

---

## 3. Binance Portfolio Margin Read-Only API Key Setup

1. **Account Configuration:**
   - Enable Binance **Standard Portfolio Margin** on a dedicated subaccount (isolated from personal holdings).
   - Confirm USD-M position mode is **One-Way (`BOTH`)**. Hedge mode (`LONG`/`SHORT`) is rejected by `parse_papi_um_positions` (`PapiCodecError::UnsupportedPositionSide`).
   - Optionally hold a small `BNB` balance for fee-discount telemetry (ignored by `reconcile_account` unless `BNBUSDT` is in the active ledger).
2. **API key permissions (Shadow Live).**
   - `Enable Reading`: **ON**
   - `Enable Withdrawals`: **OFF (mandatory, permanent)**
   - `Enable Universal Transfer` and `Enable Margin Loan, Repay & Transfer`: **OFF**
   - `Enable Spot & Margin Trading`, `Enable Futures`, and `Enable Portfolio Margin Trading`: **OFF** for passive Shadow Live. Binance has no cancel-only API flag, so enabling any of those three flags grants live order authority and requires explicit human approval per `AGENTS.md` principle 12. Before that approval, test signed cancel-all logic offline against unit tests and a local mock server; only after explicit human approval on an empty drill subaccount may a separate drill key run with `assert_shadow_safe(false)` to exercise `DELETE /papi/v1/{um,margin}/allOpenOrders`.
   - `IP access restrictions`: **Restrict access to trusted IPs only** using only the verified static egress IP from Section 2.2.
   - **Startup enforcement in code (`crates/execution/src/papi/codec.rs`).** Parse `GET /sapi/v1/account/apiRestrictions` with `parse_api_restrictions` and call `PapiApiRestrictions::assert_shadow_safe(true)` on startup in passive Shadow Live. That check refuses enabled withdrawals, unrestricted IPs, disabled reading, enabled transfers, and any trading flag (`enableSpotAndMarginTrading`, `enableFutures`, `enablePortfolioMarginTrading`) when `require_read_only` is `true`.
   - **Zero-margin `uniMMR` sentinel (`parse_papi_account`).** On an idle or empty Portfolio Margin subaccount (`accountMaintMargin == 0`), Binance returns `uniMMR` as `"99999999"`, `"0"`, or empty. `parse_papi_account` normalizes those values to `uni_mmr_bps = None` only when `accountMaintMargin == 0`, and rejects `>= 99999999` or missing values when `accountMaintMargin > 0`.
3. **Secret Storage on Host:**
   - Store credentials in `/etc/parangsae/shadow.env` owned by `root:parangsae` with mode `0640`:

```ini
# /etc/parangsae/shadow.env (chmod 0640, chown root:parangsae; NEVER commit to git)
BINANCE_PAPI_API_KEY=<replace-with-read-only-key>
BINANCE_PAPI_API_SECRET=<replace-with-read-only-secret>
PARANGSAE_SYMBOLS=BTCUSDT,ETHUSDT,SOLUSDT
PARANGSAE_HEARTBEAT_FILE=/var/lib/parangsae/run/heartbeat.epoch
PARANGSAE_HEARTBEAT_TIMEOUT_SEC=15
TELEGRAM_BOT_TOKEN=<replace-with-bot-token>
TELEGRAM_CHAT_ID=<replace-with-ops-chat-id>
SLACK_WEBHOOK_URL=<replace-with-slack-webhook-url>
```

> **Security invariant:** Never pass API keys, API secrets, or bot tokens on process command lines (`ps`/`/proc` exposure) and never log `PapiCredentials` or raw headers. In Rust, `PapiCredentials`, `PapiSignedRequest`, and `OpsAlert` all redact or omit secret material.

---

## 4. `systemd` service template (target host wrapper)

Once the host wrapper binary `/usr/local/bin/parangsae-pm-shadow` is built around `parangsae_execution::papi::PmShadowRunner`, install `/etc/systemd/system/parangsae-pm-shadow.service`:

```ini
[Unit]
Description=parangsae Portfolio Margin Shadow Live Runner (Read-Only + Cancel-All)
After=network-online.target time-sync.target
Wants=network-online.target time-sync.target

[Service]
Type=simple
User=parangsae
Group=parangsae
EnvironmentFile=/etc/parangsae/shadow.env
WorkingDirectory=/var/lib/parangsae
ExecStartPre=/usr/local/bin/parangsae-preflight.sh
ExecStart=/usr/local/bin/parangsae-pm-shadow \
  --mode shadow-readonly \
  --symbols BTCUSDT,ETHUSDT,SOLUSDT \
  --heartbeat-file /var/lib/parangsae/run/heartbeat.epoch \
  --wal-dir /var/lib/parangsae/wal \
  --trace-dir /var/lib/parangsae/traces \
  --reconcile-interval-sec 30 \
  --heartbeat-timeout-sec 15
Restart=on-failure
RestartSec=5s
TimeoutStopSec=20s
MemoryMax=1G
CPUQuota=100%

# Hardening
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
ProtectControlGroups=true
ProtectKernelTunables=true
ProtectKernelModules=true
ReadWritePaths=/var/lib/parangsae
StandardOutput=journal
StandardError=journal
SyslogIdentifier=parangsae-pm-shadow

[Install]
WantedBy=multi-user.target
```

Enable and start after pre-flight passes:

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now parangsae-pm-shadow.service
sudo journalctl -u parangsae-pm-shadow.service -f
```

---

## 5. External Independent Watchdog (`systemd` Timer + Cancel-All + Alerts)

The external watchdog runs independently of `parangsae-pm-shadow.service`. If the shadow runner deadlocks, stalls on WebSocket reconnect, or gets OOM-killed for more than `15` seconds (`parangsae_execution::papi::DEFAULT_HEARTBEAT_TIMEOUT_US = 15_000_000`), the watchdog sends signed `DELETE /papi/v1/um/allOpenOrders` and `DELETE /papi/v1/margin/allOpenOrders` for every active symbol and notifies Telegram and Slack.

### 5.1 `/usr/local/bin/parangsae-watchdog.sh`

```bash
#!/usr/bin/env bash
set -euo pipefail

# Loaded via EnvironmentFile=/etc/parangsae/shadow.env in systemd unit.
: "${PARANGSAE_HEARTBEAT_FILE:=/var/lib/parangsae/run/heartbeat.epoch}"
: "${PARANGSAE_HEARTBEAT_TIMEOUT_SEC:=15}"
: "${PARANGSAE_SYMBOLS:=BTCUSDT,ETHUSDT,SOLUSDT}"
: "${BINANCE_PAPI_BASE:=https://papi.binance.com}"
LATCH_FILE="/var/lib/parangsae/run/watchdog.halted"

now_sec="$(date +%s)"
if [[ ! -f "${PARANGSAE_HEARTBEAT_FILE}" ]]; then
  age_sec=$(( PARANGSAE_HEARTBEAT_TIMEOUT_SEC + 1 ))
else
  hb_sec="$(tr -dc '0-9' < "${PARANGSAE_HEARTBEAT_FILE}" | head -c 16)"
  hb_sec="${hb_sec:-0}"
  age_sec=$(( now_sec - hb_sec ))
fi

if (( age_sec <= PARANGSAE_HEARTBEAT_TIMEOUT_SEC )); then
  exit 0
fi

# Avoid alert storms once already latched; operator_reset clears the latch file.
if [[ -f "${LATCH_FILE}" ]]; then
  exit 0
fi

cancel_all_via_codec() {
  # Uses the compiled parangsae-pm-shadow helper reading BINANCE_PAPI_API_KEY and
  # BINANCE_PAPI_API_SECRET from the systemd EnvironmentFile (never passed on argv),
  # signing DELETE /papi/v1/um/allOpenOrders and DELETE /papi/v1/margin/allOpenOrders
  # via parangsae_execution::papi::sign_cancel_all_*_open_orders.
  /usr/local/bin/parangsae-pm-shadow \
    --emergency-cancel-all \
    --symbols "${PARANGSAE_SYMBOLS}" \
    --base-url "${BINANCE_PAPI_BASE}" \
    --recv-window-ms 5000
}

cancel_summary="$(cancel_all_via_codec || echo "cancel-all-command-error")"

summary="heartbeat stale for ${age_sec}s (limit ${PARANGSAE_HEARTBEAT_TIMEOUT_SEC}s); cancel-all: ${cancel_summary}"
ts_ms="$(date +%s%3N)"
printf '%s %s\n' "${ts_ms}" "${summary}" > "${LATCH_FILE}"

# Telegram alert (passes bot URL via curl stdin config so token never appears in argv).
if [[ -n "${TELEGRAM_BOT_TOKEN:-}" && -n "${TELEGRAM_CHAT_ID:-}" ]]; then
  tg_body="$(jq -cn \
    --arg chat_id "${TELEGRAM_CHAT_ID}" \
    --arg text "[CRITICAL] PM shadow heartbeat watchdog triggered (HEARTBEAT_WATCHDOG_TIMEOUT)\n${summary}\nsymbols=${PARANGSAE_SYMBOLS} ts_ms=${ts_ms}" \
    '{chat_id: $chat_id, text: $text, disable_notification: false}')"
  printf 'url = "https://api.telegram.org/bot%s/sendMessage"\n' "${TELEGRAM_BOT_TOKEN}" | \
    curl -fsS --max-time 5 --config - \
      -H "Content-Type: application/json" \
      -d "${tg_body}" >/dev/null || true
fi

# Slack alert (passes webhook URL via curl stdin config so URL never appears in argv).
if [[ -n "${SLACK_WEBHOOK_URL:-}" ]]; then
  slack_body="$(jq -cn \
    --arg fallback "[CRITICAL] PM shadow heartbeat watchdog triggered: ${summary}" \
    --arg detail "${summary}" \
    --arg symbols "${PARANGSAE_SYMBOLS}" \
    --arg ts_ms "${ts_ms}" \
    '{
      text: $fallback,
      blocks: [
        {type: "header", text: {type: "plain_text", text: "[CRITICAL] PM shadow heartbeat watchdog triggered"}},
        {type: "section", text: {type: "mrkdwn", text: ("*Code:* `HEARTBEAT_WATCHDOG_TIMEOUT`\n*Symbols:* `" + $symbols + "`\n*Timestamp (ms):* `" + $ts_ms + "`\n*Detail:* " + $detail)}}
      ]
    }')"
  printf 'url = "%s"\n' "${SLACK_WEBHOOK_URL}" | \
    curl -fsS --max-time 5 --config - \
      -H "Content-Type: application/json" \
      -d "${slack_body}" >/dev/null || true
fi
```

### 5.2 `parangsae-watchdog.service` and `parangsae-watchdog.timer`

Install `/etc/systemd/system/parangsae-watchdog.service`:

```ini
[Unit]
Description=parangsae External Heartbeat Watchdog (Cancel-All + Alerts)
After=network-online.target

[Service]
Type=oneshot
User=parangsae
Group=parangsae
EnvironmentFile=/etc/parangsae/shadow.env
ExecStart=/usr/local/bin/parangsae-watchdog.sh
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
ReadWritePaths=/var/lib/parangsae/run
```

Install `/etc/systemd/system/parangsae-watchdog.timer`:

```ini
[Unit]
Description=Run parangsae External Heartbeat Watchdog every 5 seconds

[Timer]
OnBootSec=15s
OnUnitActiveSec=5s
AccuracySec=1s
Unit=parangsae-watchdog.service

[Install]
WantedBy=timers.target
```

Enable timer:

```bash
sudo chmod 0750 /usr/local/bin/parangsae-watchdog.sh
sudo chown root:parangsae /usr/local/bin/parangsae-watchdog.sh
sudo systemctl daemon-reload
sudo systemctl enable --now parangsae-watchdog.timer
```

---

## 6. WAL backup and crash recovery procedure

### 6.1 Append-only WAL and off-host backup
- Neither `PmShadowRunner` nor `PmCarryEngine::export_trace_jsonl` performs disk I/O. The planned host wrapper binary encodes `ShadowJournalRecord` entries (`MarketEvent`, `AccountReconciliation` holding the remote account/balance/position input snapshots and clock, `Tick`, `Heartbeat`, and `OperatorReset`) in binary `PMS1` frames with `encode_shadow_frame` (`b"PMS1"` + `seq` u64 LE + `payload_len` u32 LE + JSON payload + 32-byte SHA-256 + `b"DONE"`, max `1_048_576` bytes) and writes and `fsync`s them to `/var/lib/parangsae/wal/YYYY-MM-DD.wal`. Plain `jq` cannot read `.wal` files directly. Decode and verify them with `decode_shadow_frames`.
- The planned host wrapper writes the JSONL `String` returned by `PmCarryEngine::export_trace_jsonl` (`PmTraceEvent` lines) to `/var/lib/parangsae/traces/YYYY-MM-DD.jsonl` for TLC trace checking.
- An hourly backup timer copies immutable rotated WAL segments, trace files, and daily snapshots to off-host encrypted storage (for example `borg` or `restic` to secondary NAS or S3) with SHA-256 manifests:

```bash
# Daily integrity check and off-host snapshot (run from root cron or systemd timer)
sha256sum /var/lib/parangsae/wal/*.wal /var/lib/parangsae/traces/*.jsonl \
	> /var/lib/parangsae/snapshots/wal-$(date -u +%Y%m%d).sha256
# Sync /var/lib/parangsae/wal, /var/lib/parangsae/traces, and /var/lib/parangsae/snapshots
# to the encrypted off-host repository.
```

### 6.2 Crash, reboot, or halt recovery checklist

Execute these steps in exact order after an unexpected crash, OOM kill, watchdog halt, or `ReconciliationMismatch`.

1. **Freeze processes.** Confirm no duplicate runner exists (`sudo systemctl stop parangsae-pm-shadow.service && pgrep -af parangsae || true`).
2. **Cancel all open orders.** Confirm zero resting orders exist on USD-M and Cross Margin (`DELETE /papi/v1/um/allOpenOrders` and `DELETE /papi/v1/margin/allOpenOrders` for every active symbol).
3. **Verify WAL and trace integrity.** Decode `/var/lib/parangsae/wal/*.wal` with `parangsae_execution::papi::decode_shadow_frames` to detect corrupted frames or truncated tails (archive any torn final frame separately before replay). Validate `/var/lib/parangsae/traces/*.jsonl` with `jq -c . < file.jsonl >/dev/null`.
4. **Reconcile against exchange truth.** Fetch live `GET /papi/v1/account`, `GET /papi/v1/balance`, and `GET /papi/v1/um/positionRisk` and run `reconcile_account` against the replayed `PmCarryLedger`.
5. **Resolve root cause before reset.**
   - If `ReconciliationVerdict::Mismatch`, inspect `DriftReason` (`UsdtDrift`, `SpotQtyDrift`, `PerpShortQtyDrift`, `UniMmrDrift`, `AbnormalAccountStatus`, `UnexpectedRemotePosition`). Do **not** blindly rebase state until the exchange fill, interest, and transfer history explains every tick of drift.
   - Confirm `unhedged_qty == 0` and zero resting maker orders across every symbol. `PmCarryEngine::operator_reset` returns `PmExecError::UnhedgedExposure` while any unhedged perp delta remains and `PmExecError::Risk(PmRiskError::ResetUnsafe)` while any maker order stays open.
6. **Manual operator reset and restart.**
   - Remove the external watchdog latch (`/var/lib/parangsae/run/watchdog.halted`) only after confirming clean reconciliation.
   - Trigger `operator_reset` (`HaltEpoch` incremented when the halt latched and stays incremented across `operator_reset`, so any pre-halt `PmApprovedSlice` remains invalid).
   - Start `parangsae-pm-shadow.service` and confirm fresh heartbeat updates and a `ReconciliationVerdict::Clean` cycle in `journalctl`.

---

## 7. 1 to 2 Week Shadow Live Sign-Off Criteria (Gate to PR-09 Canary)

Do **not** open PR-09 (live Canary orders, 1M to 3M KRW) until every row below is measured, documented with exact denominators, and signed off by a human operator per `AGENTS.md` #12:

| Gate Criterion | Target / Pass Threshold | Measurement Evidence |
| --- | --- | --- |
| Continuous Shadow Live uptime | >= 7 consecutive days (target 14 days), 0 silent hangs | `systemd` uptime + heartbeat gap histogram |
| Geo-IP / HTTP 451 errors | `0` HTTP 451 responses across all REST and WS sessions | Aggregated HTTP status log with total request denominator |
| Clock skew vs Binance server time | `max(\|local - server\|) < 250 ms` | Periodic `/fapi/v1/time` drift log |
| Account-to-ledger reconciliation | `0` unexplained `ReconciliationMismatch` events | Total clean vs mismatched cycle count in WAL |
| `uniMMR` model parity | `\|remote_uni_mmr - local_uni_mmr\| <= 50 bps` (0.005x) on active positions | Paired `/papi/v1/account` vs `PmCarryLedger::uni_mmr` samples |
| Realized spread & round-trip envelope | Observed Spot IOC + Perp Maker spread/slippage consistent with 18 to 22 bps target | `ShadowSymbolQuote` (`spot_spread_bps`, `perp_spread_bps`, `entry_basis_bps`) distribution |
| Watchdog and cancel-all drill | >= 2 planned fault drills (`SIGKILL` / stalled heartbeat) detected in `<= 20 s`, Telegram + Slack alerts delivered, clean `operator_reset`, plus signed cancel-all verified offline against a mock server (or against an empty drill subaccount only after explicit `AGENTS.md` #12 approval) | Drill timestamps, mock or drill HTTP responses, redacted alert captures |
| Secret hygiene audit | `0` API keys, secrets, or tokens in logs, WAL, alerts, or git history | `journalctl` + WAL pattern audit |
| Human approval (`AGENTS.md` #12) | Explicit written operator approval for Canary credentials and 1M to 3M KRW cap | Signed PR-09 approval note |
