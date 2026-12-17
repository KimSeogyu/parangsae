---
name: verify-parangsae
description: Verify parangsae CLI binaries (paper_replay, pm_carry_batch, parangsae-collect, xtask) by building them once, running isolated user-facing commands, and preserving command and state proof artifacts. Use when proving behavior changes in parangsae before committing or reporting completion.
---

# Verify parangsae

`parangsae` is a Rust CLI workspace with no web UI and no background server daemon. Its user-facing entry points are four compiled CLI binaries (`paper_replay`, `pm_carry_batch`, `parangsae-collect`, and `xtask`). Read [features/README.md](./features/README.md) first to pick the exact recipe for your change.

Never run a verification command that modifies `./data` or `research/trials.jsonl`. Never read or run the `python-legacy` tag.

## Launch

Export a unique `PARANGSAE_VERIFY_RUN_ID` to isolate concurrent runs, then build all four binaries from the repository root:

```bash
export PARANGSAE_VERIFY_RUN_ID="$(date -u +%Y%m%dT%H%M%SZ)-$$"
.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh launch
```

- `launch` creates `/tmp/parangsae-verify-${PARANGSAE_VERIFY_RUN_ID}/scratch` for disposable outputs and `/tmp/parangsae-verify-${PARANGSAE_VERIFY_RUN_ID}/evidence` for proof files.
- `launch` compiles `paper_replay`, `pm_carry_batch`, `parangsae-collect`, and `xtask` with `cargo build --locked` (wrapped in `sto-heavy --` when present) and writes the built `HEAD` SHA to `.build-head`.
- Wait until stdout prints `READY` and the command exits `0`.
- If you are in a fresh git worktree and want to reuse an existing Cargo build cache, set `CARGO_TARGET_DIR` before running `launch`.

## Doctor

Before driving any feature, or when a command behaves unexpectedly, run the read-only health check:

```bash
.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh doctor
```

`doctor` checks five conditions without modifying the workspace:

1. `/tmp/parangsae-verify-${PARANGSAE_VERIFY_RUN_ID}/scratch` and `evidence` exist.
2. `.build-head` matches the current `git rev-parse HEAD` so stale binaries are refused after edits.
3. All four binaries (`paper_replay`, `pm_carry_batch`, `parangsae-collect`, and `xtask`) exist and are executable in `${BIN_DIR}`.
4. `fixtures/backtest/paper-replay/full-fill.json` exists.
5. `./data/manifest/objects.jsonl` status is printed as `local_data_dir=present` or `local_data_dir=absent` (required for local `pm_carry_batch` and local `verify` against `./data`, optional for `paper_replay` and `xtask`).

If `doctor` does not print `DOCTOR_OK` and exit `0`, stop and rerun `launch`.

## Drive

Run every CLI command through `verify-parangsae.sh drive <label> -- <command...>`. The script prepends `${BIN_DIR}` to `PATH`, runs from the repository root, writes proof files under `/tmp/parangsae-verify-${PARANGSAE_VERIFY_RUN_ID}/evidence/<label>/`, and returns the binary exit code.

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

Follow the recipes indexed in [features/README.md](./features/README.md):

- [Offline paper replay](./features/paper-replay.md)
- [Binance Vision collector and verify](./features/collector-vision-verify.md)
- [PM1 multi-symbol carry batch](./features/pm-carry-batch.md)
- [Architecture policy xtask](./features/arch-policy-spec.md)

## Evidence

Every `drive <label>` call saves four files inside `/tmp/parangsae-verify-${PARANGSAE_VERIFY_RUN_ID}/evidence/<label>/`:

- `meta.txt` records the UTC timestamp, working directory, `HEAD` SHA, and quoted command.
- `stdout.txt` records complete standard output.
- `stderr.txt` records complete standard error.
- `exit_code.txt` records the integer process exit code.

Apply these proof rules on every verification run:

- Run the compiled CLI binary rather than internal helpers or `cargo check`.
- Pair every write command (journals, reports, trial logs, Parquet stores) with a second read-only inspection (such as `paper_replay resume`, `jq` on the report JSON, or `parangsae-collect verify`) and save that output under `evidence/`.
- For refusal paths (such as `--to 2025-10-01` without `--unlock-holdout` or missing flags), verify both the non-zero exit code and the absence of unauthorized output files.
- Include the feature ID, CLI entry point, and evidence directory path in your report.
- If a network-dependent path (`parangsae-collect vision` against `data.binance.vision`) cannot run, report the unmet precondition instead of claiming a pass.

## Cleanup

After capturing all proof files, and after any failed run, remove disposable scratch outputs:

```bash
.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh cleanup
```

- `cleanup` deletes only `/tmp/parangsae-verify-${PARANGSAE_VERIFY_RUN_ID}/scratch`.
- `cleanup` refuses any path outside `/tmp/parangsae-verify-*/scratch` and never touches `./data`, `research/trials.jsonl`, or `/tmp/parangsae-verify-${PARANGSAE_VERIFY_RUN_ID}/evidence`.
- Confirm the proof directory remains intact with `ls /tmp/parangsae-verify-${PARANGSAE_VERIFY_RUN_ID}/evidence`.
- Never run `pkill` or `killall` because `parangsae` starts no background server daemon.

## Helper script

`.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh` is an executable bash script with zero Python dependencies. It exposes `launch`, `doctor`, `drive <label> -- <cmd...>`, and `cleanup`.
