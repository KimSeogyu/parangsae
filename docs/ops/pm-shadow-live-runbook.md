# Run Binance Portfolio Margin Shadow Live operations

This how-to guide covers the 1 to 2 week Shadow Live stage (`PR-08`) on a personal Linux host. It details host setup, pre-flight checks, API keys, watchdog operation, crash recovery, and Canary sign-off.

## Scope and safety boundary

Two shipped binaries and one pure library play separate roles in this repository. Keep their boundaries separate when you operate on the host.

- **Shipped public-feed paper runner (`pm_paper_live`).** `crates/backtest/src/bin/pm_paper_live.rs` and `crates/backtest/src/pm_carry/paper/` poll public Binance Spot and USD-M feeds without API keys or signed endpoints. Launch requires explicit strategy flags plus `--from-passing-report` (a verified post-PR-#55 `pm_carry_batch` `PASS` report matching all 10 `strategy` fields, all 7 `costs` fields, and the symbol set) or `--allow-unverified`. The current verified Dev report is `data/dev_eval_2023_2025/reports-pm-post55/pm1-094a5bdb6058-2023-05-01-2025-09-30-a3.json`. The runner blocks negative entry basis by default (`--min-entry-basis-bps 0`) and writes `PMS1` WAL frames and JSONL telemetry to `--state-dir`. See [the PM1-r2 preregistration](../../research/prereg/2026-12-17-pm1-multisymbol-carry-r2.md) Section 11 for the exact frozen launch command (`k = 0.35`, `p = 6`, `H = 72`).
- **Shipped `/papi/v1` pure library.** `crates/execution/src/papi/` (`codec.rs`, `reconcile.rs`, `shadow.rs`) and `crates/execution/src/signing.rs` contain pure Rust code with no network or disk IO. They implement request signing, response parsing (`parse_api_restrictions`, `parse_margin_interest_history`, `parse_papi_account`, `parse_papi_balances`, `parse_papi_um_positions`), `reconcile_account`, `PmShadowRunner`, `PmShadowRunner::drain_trace_jsonl`, and `PMS1` WAL framing.
- **Shipped signed `/papi/v1` host binary (`parangsae-pm-shadow`).** `crates/backtest/src/bin/pm_shadow_live.rs` builds with `cargo build --release --bin parangsae-pm-shadow` and installs to `/usr/local/bin/parangsae-pm-shadow`. It ships three modes.
  - `--check-preflight` verifies HTTP 451 geo-blocking, `< 250 ms` clock skew, `PapiApiRestrictions::assert_shadow_safe(true)`, and an initial `/papi/v1` account, balance, and margin interest snapshot without printing secrets.
  - `--mode shadow-readonly` runs the continuous read-only Shadow Live reconciliation, WAL, trace, and heartbeat loop.
  - `--emergency-cancel-all` defaults to dry-run mode and builds signed cancel-all requests without sending them. Pass `--execute-cancel-all` only after explicit human approval for a cancel-all drill or Canary operation.

Only these Binance endpoints are allowed in Shadow Live.

- Read-only signed queries use `GET /papi/v1/account`, `GET /papi/v1/balance`, `GET /papi/v1/um/positionRisk`, `GET /papi/v1/margin/marginInterestHistory`, and `GET /sapi/v1/account/apiRestrictions`.
- Emergency cancel-all uses `DELETE /papi/v1/um/allOpenOrders` and `DELETE /papi/v1/margin/allOpenOrders`.
- Public market feeds use Spot and USD-M `bookTicker`, `markPrice`, and `fundingRate`.

No live order submission path exists in `crates/execution` for non-test builds. `#[cfg(test)]` gates and `compile_fail` doctests in `crates/execution/src/papi/mod.rs` and `crates/execution/src/demo/mod.rs`, `crates/execution/tests/no_live_client.rs`, and `spec/arch/ArchitecturePolicy.tla` enforce that rule. `crates/execution/tests/source_guards.rs` also bans floats and `std::env` reads in `src/`.

Before advancing from Shadow Live to Canary (`PR-09`, 1M to 3M KRW live orders), obtain written human approval per [AGENTS.md](../../AGENTS.md) principle 12. That sign-off must cover every criterion in Section 7.

## Prepare the host, network, and pre-flight check

Use a dedicated Linux host (Ubuntu 24.04 LTS or Debian 12) with UPS power or clean reboot recovery. Route egress over a static residential IP, static VPS IP, or pinned WireGuard VPN gateway. Configure `chrony` or `systemd-timesyncd` so local UTC offset stays strictly below `250 ms` against Binance server time (`recvWindow = 5000 ms`).

### Create the service user and state directories

Before installing the service, create the non-login `parangsae` user and restricted state directories.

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

### Build and install `parangsae-pm-shadow`

Build the release binary from the repository root and install it to `/usr/local/bin/parangsae-pm-shadow`.

```bash
cargo build --release --bin parangsae-pm-shadow
sudo install -o root -g parangsae -m 0750 \
	target/release/parangsae-pm-shadow \
	/usr/local/bin/parangsae-pm-shadow
```

### Run the HTTP 451 geo-block and clock skew pre-flight script

Before creating an API key IP whitelist, and after any host or VPN change, save this script as `/usr/local/bin/parangsae-preflight.sh`. Run it from the exact egress interface used by `parangsae-pm-shadow`.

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
		echo "BLOCKED: HTTP 451 restricted jurisdiction on ${endpoint}. Stop immediately and relocate egress IP or VPN." >&2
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

### Run the built-in `parangsae-pm-shadow --check-preflight` verification

After you write `/etc/parangsae/shadow.env` in the next section, run the single-command binary pre-flight check as `parangsae`. It checks HTTP 451 geo-blocking, confirms clock skew stays below `250 ms`, enforces `PapiApiRestrictions::assert_shadow_safe(true)`, and fetches an initial `/papi/v1` account, balance, and margin interest snapshot without printing secrets.

```bash
sudo -u parangsae bash -c 'set -a && source /etc/parangsae/shadow.env && set +a && /usr/local/bin/parangsae-pm-shadow --check-preflight'
```

## Configure the Binance Portfolio Margin read-only API key

Complete the account and API key steps in order before starting the shadow daemon.

1. Enable Binance **Standard Portfolio Margin** on a dedicated subaccount isolated from personal holdings.
2. Set USD-M position mode to **One-Way** (`BOTH`). `parse_papi_um_positions` rejects Hedge mode (`LONG` and `SHORT`) with `PapiCodecError::UnsupportedPositionSide`.
3. If you want fee-discount telemetry, hold a small `BNB` balance in the subaccount. `reconcile_account` ignores `BNB` unless `BNBUSDT` is in the active ledger.
4. Create an API key for passive Shadow Live with these exact permissions.
   - Set **Enable Reading** to **ON**.
   - Set **Enable Withdrawals** to **OFF** permanently.
   - Set **Enable Universal Transfer** and **Enable Margin Loan, Repay & Transfer** to **OFF**.
   - Set **Enable Spot & Margin Trading**, **Enable Futures**, and **Enable Portfolio Margin Trading** to **OFF**. Binance provides no cancel-only API flag, so enabling any trading flag grants live order authority and requires explicit human approval per [AGENTS.md](../../AGENTS.md) principle 12.
   - Set **IP access restrictions** to **Restrict access to trusted IPs only**, and add only the verified static egress IP from the pre-flight output.
5. Verify startup API checks and zero-margin handling in `crates/execution/src/papi/codec.rs`.
   - On startup in passive Shadow Live, parse `GET /sapi/v1/account/apiRestrictions` with `parse_api_restrictions` and call `PapiApiRestrictions::assert_shadow_safe(true)`. That check rejects enabled withdrawals, unrestricted IPs, disabled reading, enabled transfers, and all three trading flags (`enableSpotAndMarginTrading`, `enableFutures`, and `enablePortfolioMarginTrading`) when `require_read_only` is `true`.
   - Before human approval, test signed cancel-all offline with unit tests and a local mock server. After explicit human approval on an empty drill subaccount, run a separate drill key with `assert_shadow_safe(false)` to test `DELETE /papi/v1/um/allOpenOrders` and `DELETE /papi/v1/margin/allOpenOrders`.
   - On an empty Portfolio Margin subaccount (`accountMaintMargin == 0`), Binance returns `uniMMR` as `"99999999"`, `"0"`, or empty. `parse_papi_account` normalizes those values to `uni_mmr_bps = None` only when `accountMaintMargin == 0`, and rejects `>= 99999999` or missing values when `accountMaintMargin > 0`.
6. Store credentials in `/etc/parangsae/shadow.env` owned by `root:parangsae` with mode `0640`.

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

Never pass API keys, API secrets, or bot tokens on process command lines, because `ps` and `/proc` expose arguments. Never log `PapiCredentials` or raw headers. In Rust, `PapiCredentials`, `PapiSignedRequest`, and `OpsAlert` redact or omit secret values.

## Install the `systemd` service for `parangsae-pm-shadow`

After `/usr/local/bin/parangsae-pm-shadow` is installed and `/etc/parangsae/shadow.env` is populated, write `/etc/systemd/system/parangsae-pm-shadow.service`.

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
ExecStartPre=/usr/local/bin/parangsae-pm-shadow --check-preflight
ExecStart=/usr/local/bin/parangsae-pm-shadow \
	--mode shadow-readonly \
	--symbols BTCUSDT,ETHUSDT,SOLUSDT \
	--initial-usdt 0 \
	--heartbeat-file /var/lib/parangsae/run/heartbeat.epoch \
	--wal-dir /var/lib/parangsae/wal \
	--trace-dir /var/lib/parangsae/traces \
	--reconcile-interval-sec 30 \
	--heartbeat-timeout-sec 15 \
	--max-clock-skew-ms 250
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

After both pre-flight checks pass, reload `systemd`, enable the service, and follow its logs.

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now parangsae-pm-shadow.service
sudo journalctl -u parangsae-pm-shadow.service -f
```

## Install the external independent watchdog

The external watchdog runs outside `parangsae-pm-shadow.service`. It monitors heartbeat freshness against the `15` second limit (`parangsae_execution::papi::DEFAULT_HEARTBEAT_TIMEOUT_US = 15_000_000`). If the daemon deadlocks, stalls on reconnect, or exits from OOM past that limit, the watchdog fires. It invokes `parangsae-pm-shadow --emergency-cancel-all` for every active symbol, then sends Telegram and Slack alerts.

### Create `/usr/local/bin/parangsae-watchdog.sh`

`parangsae-pm-shadow --emergency-cancel-all` runs in dry-run mode by default. During passive Shadow Live with a read-only API key, omit `--execute-cancel-all` so the watchdog logs dry-run cancel-all output and sends alerts without submitting HTTP `DELETE` requests. Add `--execute-cancel-all` only after explicit human approval per [AGENTS.md](../../AGENTS.md) principle 12 for a cancel-all drill on an empty subaccount or for `PR-09` Canary.

Write the watchdog script to `/usr/local/bin/parangsae-watchdog.sh`. It reads credentials only from the `systemd` environment file and passes alert tokens through `curl --config -` stdin so secrets never appear in `argv`.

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
	# Uses the shipped parangsae-pm-shadow binary reading BINANCE_PAPI_API_KEY and
	# BINANCE_PAPI_API_SECRET from the systemd EnvironmentFile (never passed on argv),
	# signing DELETE /papi/v1/um/allOpenOrders and DELETE /papi/v1/margin/allOpenOrders
	# via parangsae_execution::papi::sign_cancel_all_um_open_orders and
	# parangsae_execution::papi::sign_cancel_all_margin_open_orders.
	# Omit --execute-cancel-all in passive read-only Shadow Live to stay in dry-run mode.
	# Include --execute-cancel-all only after explicit drill or Canary approval.
	/usr/local/bin/parangsae-pm-shadow \
		--emergency-cancel-all \
		--execute-cancel-all \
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

### Install `parangsae-watchdog.service` and `parangsae-watchdog.timer`

Write `/etc/systemd/system/parangsae-watchdog.service`.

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

Write `/etc/systemd/system/parangsae-watchdog.timer`.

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

Set permissions on the watchdog script and enable the timer.

```bash
sudo chmod 0750 /usr/local/bin/parangsae-watchdog.sh
sudo chown root:parangsae /usr/local/bin/parangsae-watchdog.sh
sudo systemctl daemon-reload
sudo systemctl enable --now parangsae-watchdog.timer
```

## Back up the WAL and recover from a crash

### Append-only WAL format and off-host backup

Neither `PmShadowRunner` nor `PmCarryEngine::export_trace_jsonl` performs disk IO. `parangsae-pm-shadow` encodes `ShadowJournalRecord` entries into binary `PMS1` frames with `encode_shadow_frame`. Recorded variants are `MarketEvent`, `AccountReconciliation` (holding remote account, balance, and position snapshots plus clock), `Tick`, `Heartbeat`, and `OperatorReset`. Each frame holds `b"PMS1"`, `seq` (u64 LE), `payload_len` (u32 LE), JSON payload, 32-byte SHA-256, and `b"DONE"`. Maximum frame size is `1_048_576` bytes. `parangsae-pm-shadow` writes rotating `16 MiB x 3` segments at `/var/lib/parangsae/wal/shadow.wal` (`.1`..`.3`). Plain `jq` cannot read `.wal` files. Use `decode_shadow_frames` to decode and verify them.

`parangsae-pm-shadow` drains JSONL lines through `PmShadowRunner::drain_trace_jsonl` (which calls `PmCarryEngine::export_trace_jsonl` and clears the in-memory trace buffer) and writes rotating `16 MiB x 3` `PmTraceEvent` lines to `/var/lib/parangsae/traces/trace.jsonl` (`.1`..`.3`) for TLC trace checking.

Run an hourly backup timer to copy rotated WAL segments, trace files, and daily SHA-256 manifests off-host. Use encrypted storage such as `borg` or `restic` on a secondary NAS or S3 bucket.

```bash
# Daily integrity check and off-host snapshot (run from root cron or systemd timer)
sha256sum /var/lib/parangsae/wal/shadow.wal* /var/lib/parangsae/traces/trace.jsonl* \
	> /var/lib/parangsae/snapshots/wal-$(date -u +%Y%m%d).sha256
# Sync /var/lib/parangsae/wal, /var/lib/parangsae/traces, and /var/lib/parangsae/snapshots
# to the encrypted off-host repository.
```

### Recover from a crash, reboot, or halt

After an unexpected crash, OOM kill, watchdog halt, or `ReconciliationMismatch`, execute these steps in exact order.

1. Stop the daemon and confirm no duplicate process runs (`sudo systemctl stop parangsae-pm-shadow.service && pgrep -af parangsae || true`).
2. Cancel all open orders on USD-M and Cross Margin (`DELETE /papi/v1/um/allOpenOrders` and `DELETE /papi/v1/margin/allOpenOrders` for every active symbol) and confirm zero resting orders remain. In an approved drill or Canary environment, run `/usr/local/bin/parangsae-pm-shadow --emergency-cancel-all --execute-cancel-all` with the environment file loaded. In passive read-only Shadow Live, omit `--execute-cancel-all` to verify dry-run output only.
3. Verify WAL and trace integrity. Decode `/var/lib/parangsae/wal/shadow.wal` with `parangsae_execution::papi::decode_shadow_frames` (or restart `parangsae-pm-shadow`, which validates every rotated segment and truncates torn tails on startup). Validate `/var/lib/parangsae/traces/trace.jsonl` with `jq -c . < /var/lib/parangsae/traces/trace.jsonl >/dev/null`.
4. Fetch live `GET /papi/v1/account`, `GET /papi/v1/balance`, and `GET /papi/v1/um/positionRisk`, then run `reconcile_account` against the replayed `PmCarryLedger`.
5. Resolve every mismatch before calling `operator_reset`.
   - If `reconcile_account` returns `ReconciliationVerdict::Mismatch`, inspect every `DriftReason` (`UsdtDrift`, `SpotQtyDrift`, `PerpShortQtyDrift`, `UniMmrDrift`, `AbnormalAccountStatus`, `UnexpectedRemotePosition`). Do not rebase local state until exchange fills, interest, and transfers account for every tick of drift.
   - Confirm `unhedged_qty == 0` and zero resting maker orders across every symbol. `PmCarryEngine::operator_reset` returns `PmExecError::UnhedgedExposure` while unhedged perpetual delta remains and `PmExecError::Risk(PmRiskError::ResetUnsafe)` while any maker order stays open.
6. After reconciliation is clean, remove the watchdog latch and restart the service.
   - Delete `/var/lib/parangsae/run/watchdog.halted`.
   - Run `operator_reset`. `HaltEpoch` incremented when the halt latched and stays incremented across `operator_reset`, so pre-halt `PmApprovedSlice` approvals remain invalid.
   - Start `parangsae-pm-shadow.service` and confirm fresh heartbeat updates and a `ReconciliationVerdict::Clean` cycle in `journalctl`.

## Verify Binance Portfolio Margin borrow-interest billing (`RealizedWalletOnly` vs `IncludeUnrealizedUmPnl`)

Before you open `PR-09` Canary, verify how Binance Standard Portfolio Margin bills hourly USDT borrow interest against negative unrealized USD-M short PnL. See [the PM1-r2 preregistration](../../research/prereg/2026-12-17-pm1-multisymbol-carry-r2.md) Sections 1, 4, and 6 for the `PmInterestBasis` model definitions (`RealizedWalletOnly` and `IncludeUnrealizedUmPnl`).

Passive `--mode shadow-readonly` on an empty subaccount checks operational uptime, account-to-ledger reconciliation, and `GET /papi/v1/margin/marginInterestHistory` polling. An empty subaccount cannot generate live unrealized USD-M short losses by itself, so passive uptime alone does not settle the billing rule.

Complete this verification procedure before requesting `PR-09` Canary approval.

1. Confirm the current Binance Standard Portfolio Margin negative-balance interest rule in official Binance documentation.
2. Run a human-verified subaccount observation across an hourly UTC interest boundary (`HH:00 UTC`) while USD-M unrealized PnL is negative and the cross-margin USDT wallet balance remains positive.
3. Poll `GET /papi/v1/margin/marginInterestHistory` after the hourly UTC boundary (using `sign_get_margin_interest_history` and `parse_margin_interest_history`, or `parangsae-pm-shadow --check-preflight`) alongside `/papi/v1/balance` and `/papi/v1/um/positionRisk`.
4. Record every returned `PapiMarginInterestRecord` and apply the binary Go or No-Go rule below.

- **NO-GO (`IncludeUnrealizedUmPnl`).** If Binance charges hourly USDT borrow interest on unrealized USD-M short losses while the cross-margin USDT balance stays positive, the combined Stress return is `+2.22%`, which is below the `4.0%` risk-free rate (`Rf`). Stop here and do not open `PR-09` Canary.
- **GO (`RealizedWalletOnly`).** If Binance charges hourly USDT borrow interest only on realized negative wallet balances, this gate passes. Advance to `PR-09` Canary only when every operational criterion in Section 7 also passes and a human operator grants written approval per [AGENTS.md](../../AGENTS.md) principle 12.

## Section 7. Sign-off criteria for 1 to 2 week Shadow Live (gate to `PR-09` Canary)

Do not open `PR-09` (live Canary orders, 1M to 3M KRW) until every row below passes with exact denominators. A human operator must sign off per [AGENTS.md](../../AGENTS.md) principle 12.

| Gate criterion | Pass threshold | Measurement evidence |
| --- | --- | --- |
| Continuous Shadow Live uptime | At least 7 consecutive days (target 14 days) and 0 silent hangs | `systemd` uptime and heartbeat gap histogram |
| Geo-IP and HTTP 451 errors | `0` HTTP 451 responses across all REST and WebSocket sessions | Aggregated HTTP status log with total request denominator |
| Clock skew against Binance server time | `max(\|local - server\|) < 250 ms` | Periodic `/fapi/v1/time` drift log |
| Account-to-ledger reconciliation | `0` unexplained `ReconciliationMismatch` events | Total clean and mismatched cycle counts in WAL |
| `uniMMR` model parity | `\|remote_uni_mmr - local_uni_mmr\| <= 50 bps` (0.005x) on active positions | Paired `/papi/v1/account` and `PmCarryLedger::uni_mmr` samples |
| Realized spread and round-trip envelope | Observed Spot IOC and Perp Maker spread and slippage consistent with the 18 to 22 bps target | `ShadowSymbolQuote` (`spot_spread_bps`, `perp_spread_bps`, `entry_basis_bps`) distribution |
| Watchdog and cancel-all drill | At least 2 planned fault drills (`SIGKILL` or stalled heartbeat) detected in `<= 20 s`, Telegram and Slack alerts delivered, clean `operator_reset`, plus signed cancel-all verified offline against a mock server (or via `--emergency-cancel-all --execute-cancel-all` on an empty drill subaccount only after explicit `AGENTS.md` principle 12 approval) | Drill timestamps, mock or drill HTTP responses, redacted alert captures |
| PM borrow-interest billing (`RealizedWalletOnly` vs `IncludeUnrealizedUmPnl`) | Confirmed `RealizedWalletOnly` from Binance Standard PM billing rules and a human-verified subaccount observation across an hourly UTC boundary with negative UM unrealized PnL and positive cross-margin USDT (`IncludeUnrealizedUmPnl` is an automatic NO-GO because combined Stress `+2.22%` is below `Rf 4.0%`) | `GET /papi/v1/margin/marginInterestHistory` records (`PapiMarginInterestRecord`) with paired `/papi/v1/balance` and `/papi/v1/um/positionRisk` snapshots across `HH:00 UTC` |
| Secret hygiene audit | `0` API keys, secrets, or tokens in logs, WAL, alerts, or git history | `journalctl` and WAL pattern audit |
| Human approval (`AGENTS.md` principle 12) | Explicit written operator approval for Canary credentials and 1M to 3M KRW cap | Signed `PR-09` approval note |
