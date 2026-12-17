# Offline paper replay

`paper_replay` runs a deterministic scripted order fixture through `PaperEngine`, `RiskGate`, and `sim::Ledger`, writes every input to a binary journal, and reproduces identical final accounting across an interrupted `run --stop-after` and `resume` pair.

## Sub-features

- `paper-stop-after` executes the first `N` fixture commands and writes a durable journal.
- `paper-resume` replays the journal from disk and applies the remaining commands to the exact final state.
- `paper-full-equivalence` confirms a clean single-pass `run` produces the exact same `cash_ticks`, `position_ticks`, and `fee_ticks` as `run --stop-after` followed by `resume`.
- `paper-refuse-bad-args` refuses invalid subcommands or missing arguments with exit code `1` and writes no journal.

## User entry points

- Run `paper_replay run <fixture.json> <journal> [--stop-after <count>]`.
- Run `paper_replay resume <fixture.json> <journal> [--stop-after <count>]`.

## Driving with verify-parangsae.sh

Confirm these preconditions before running commands:

- `verify-parangsae.sh doctor` printed `DOCTOR_OK` and `fixture_paper_replay=ok`.
- `SCRATCH="/tmp/parangsae-verify-${PARANGSAE_VERIFY_RUN_ID}/scratch"` contains no prior `paper*.journal` files.

Run these four recipes:

- **Partial run (`paper-stop-after`).** Stop after four commands by running `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive paper-stop4 -- paper_replay run fixtures/backtest/paper-replay/full-fill.json "${SCRATCH}/paper-split.journal" --stop-after 4`. Expect exit code `0`, stdout printing `input 1:` through `input 4:`, and a non-empty `${SCRATCH}/paper-split.journal`.
- **Resume to completion (`paper-resume`).** Replay the saved journal by running `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive paper-resume -- paper_replay resume fixtures/backtest/paper-replay/full-fill.json "${SCRATCH}/paper-split.journal"`. Expect exit code `0`, stdout printing `cash_ticks=987991598800 position_ticks=400000 fee_ticks=6001200 economic_fills=1 halted=false exposure=Known`, and stdout printing `order eAAAAAAAAAAAAAAAAAAAAAAAAAB-00000000 state=Filled cumulative_ticks=400000`.
- **Single-pass equivalence (`paper-full-equivalence`).** Run the full fixture into a second journal with `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive paper-full -- paper_replay run fixtures/backtest/paper-replay/full-fill.json "${SCRATCH}/paper-full.journal"`. Expect exit code `0` and the final summary line in `evidence/paper-full/stdout.txt` to match `evidence/paper-resume/stdout.txt` byte for byte.
- **Refusal path (`paper-refuse-bad-args`).** Pass an invalid mode by running `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive paper-bad-mode -- paper_replay bogus fixtures/backtest/paper-replay/full-fill.json "${SCRATCH}/paper-bad.journal"`. Expect exit code `1`, stderr starting with `paper replay refused:`, and no file at `${SCRATCH}/paper-bad.journal`.

## Gotchas

- `paper_replay run` refuses to overwrite an existing journal file. Use a fresh filename in `${SCRATCH}` for each run.
- `paper_replay` reads no market data and needs no network access, so it always runs offline even when `./data` is absent.
- Passing `--stop-after` smaller than the already-completed command count on `resume` fails with `stop count is outside the remaining fixture`.
