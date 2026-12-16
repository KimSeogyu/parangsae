---
name: verify-parangsae
description: Verify parangsae CLI binaries (paper_replay, pm_carry_batch, parangsae-collect, xtask) by building them once, running isolated user-facing commands, and preserving command and state proof artifacts. Use when proving behavior changes in parangsae before committing or reporting completion.
---

# Verify parangsae

`parangsae` is a Rust CLI workspace with no web UI and no running server daemon. Its user-facing surfaces are compiled CLI binaries (`paper_replay`, `pm_carry_batch`, `parangsae-collect`, and `xtask`). Read [features/README.md](./features/README.md) first to select the exact feature recipe for the change you are proving.

Never run a verification command that mutates `./data` or `research/trials.jsonl`, and never read or run the `python-legacy` tag.

## Launch

Pick a unique `PARANGSAE_VERIFY_RUN_ID` so concurrent runs stay isolated, then build the four real CLI binaries once from the repository root:

```bash
export PARANGSAE_VERIFY_RUN_ID="$(date -u +%Y%m%dT%H%M%SZ)-$$"
.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh launch
```

- `launch` creates `/tmp/parangsae-verify-${PARANGSAE_VERIFY_RUN_ID}/scratch` for disposable outputs and `/tmp/parangsae-verify-${PARANGSAE_VERIFY_RUN_ID}/evidence` for proof artifacts.
- `launch` compiles `paper_replay`, `pm_carry_batch`, `parangsae-collect`, and `xtask` with `cargo build --locked` (automatically wrapped in `sto-heavy --` when present on the host) and records the built `HEAD` SHA in `.build-head`.
- The launch is ready when stdout prints `READY` and exits `0`.
- If you are in a fresh git worktree and want to reuse an existing build cache, set `CARGO_TARGET_DIR` before running `launch`.

## Doctor

Run this read-only check before driving features and whenever a command behaves unexpectedly:

```bash
.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh doctor
```

`doctor` verifies all five conditions without modifying workspace state:

1. `/tmp/parangsae-verify-${PARANGSAE_VERIFY_RUN_ID}/scratch` and `evidence` exist.
2. The compiled `.build-head` matches the current `git rev-parse HEAD` (refuses stale binaries after edits).
3. All four binaries (`paper_replay`, `pm_carry_batch`, `parangsae-collect`, `xtask`) exist and are executable in `${BIN_DIR}`.
4. `fixtures/backtest/paper-replay/full-fill.json` exists.
5. Reports `local_data_dir=present` or `local_data_dir=absent` for `./data/manifest/objects.jsonl` (required for local `pm_carry_batch` and local `verify` against `./data`, optional for `paper_replay` and `xtask`).

Stop and rerun `launch` if `doctor` does not print `DOCTOR_OK` and exit `0`.

## Drive

Run every user-facing command through `verify-parangsae.sh drive <label> -- <command...>`. The helper prepends `${BIN_DIR}` to `PATH`, runs from the repository root, writes proof files under `/tmp/parangsae-verify-${PARANGSAE_VERIFY_RUN_ID}/evidence/<label>/`, and returns the binary's real exit code.

Example driving `paper_replay` against an isolated journal in `scratch`:

```bash
SCRATCH="/tmp/parangsae-verify-${PARANGSAE_VERIFY_RUN_ID}/scratch"
.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive paper-replay-stop4 -- \
	paper_replay run fixtures/backtest/paper-replay/full-fill.json \
	"${SCRATCH}/paper.journal" --stop-after 4

.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive paper-replay-resume -- \
	paper_replay resume fixtures/backtest/paper-replay/full-fill.json \
	"${SCRATCH}/paper.journal"
```

Follow the exact recipes in [features/README.md](./features/README.md):

- [Offline paper replay](./features/paper-replay.md)
- [Binance Vision collector and verify](./features/collector-vision-verify.md)
- [PM1 multi-symbol carry batch](./features/pm-carry-batch.md)
- [Architecture policy xtask](./features/arch-policy-spec.md)

## Evidence

Every `drive <label>` call saves four files in `/tmp/parangsae-verify-${PARANGSAE_VERIFY_RUN_ID}/evidence/<label>/`:

- `meta.txt`: UTC timestamp, working directory, `HEAD` SHA, and exact quoted command.
- `stdout.txt`: complete standard output.
- `stderr.txt`: complete standard error.
- `exit_code.txt`: integer process exit code.

Proof standards for every verification run:

- Drive the compiled user-facing binary, not internal helper functions or `cargo check`.
- Capture both the action and the resulting state. For mutations (journals, reports, trial logs, Parquet stores), inspect the persisted artifact with a second read-only command (such as `paper_replay resume`, `jq` on the emitted report JSON, or `parangsae-collect verify`) and save that output under `evidence/` as well.
- For refusal or safety paths (such as `--to 2025-10-01` without `--unlock-holdout`, or missing arguments), confirm both the non-zero exit code and that no unauthorized output file was written.
- Record the feature ID and entry point alongside the evidence directory path in your report.
- Never claim a network-dependent path (`parangsae-collect vision` against `data.binance.vision`) passed if you did not execute it; report unmet preconditions plainly.

## Cleanup

Tear down disposable scratch state after capturing all proof artifacts and after every failed run:

```bash
.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh cleanup
```

- `cleanup` deletes only `/tmp/parangsae-verify-${PARANGSAE_VERIFY_RUN_ID}/scratch`.
- `cleanup` refuses to delete any path outside `/tmp/parangsae-verify-*/scratch` and never touches `./data`, `research/trials.jsonl`, or `/tmp/parangsae-verify-${PARANGSAE_VERIFY_RUN_ID}/evidence`.
- After `cleanup`, verify the proof directory still exists (`ls /tmp/parangsae-verify-${PARANGSAE_VERIFY_RUN_ID}/evidence`).
- Because `parangsae` has no background server daemon, there are no long-lived processes to kill. Never use `pkill` or `killall`.

## Helpers

- `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh` (executable bash script, zero Python dependencies). Subcommands: `launch`, `doctor`, `drive <label> -- <cmd...>`, `cleanup`.
