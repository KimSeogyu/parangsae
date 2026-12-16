# Offline paper replay

Offline paper replay runs a deterministic scripted order fixture through `PaperEngine`, `RiskGate`, and `sim::Ledger`, persists every input to a durable binary journal, and reproduces identical final accounting across an interrupted `run --stop-after` and `resume` pair.

## Sub-features

- `paper-stop-after` executes the first `N` fixture commands and writes a durable journal.
- `paper-resume` replays the durable journal from disk and applies the remaining commands to the exact final state.
- `paper-full-equivalence` proves that a clean single-pass `run` produces the same final `cash_ticks`, `position_ticks`, and `fee_ticks` as `run --stop-after` followed by `resume`.
- `paper-refuse-bad-args` refuses invalid subcommands or missing arguments with exit code `1` and writes no journal.

## How to get to it (user POV)

- Run `paper_replay run <fixture.json> <journal> [--stop-after <count>]` in a terminal.
- Run `paper_replay resume <fixture.json> <journal> [--stop-after <count>]` in a terminal.

## Driving it with verify-parangsae.sh

Preconditions:

- `verify-parangsae.sh doctor` printed `DOCTOR_OK` and `fixture_paper_replay=ok`.
- `SCRATCH="/tmp/parangsae-verify-${PARANGSAE_VERIFY_RUN_ID}/scratch"` is clean of prior `paper*.journal` files.

- **Partial run (`paper-stop-after`).** Stop after four commands. Run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive paper-stop4 -- paper_replay run fixtures/backtest/paper-replay/full-fill.json "${SCRATCH}/paper-split.journal" --stop-after 4`. Exit code is `0`, stdout prints `input 1:` through `input 4:`, and `${SCRATCH}/paper-split.journal` exists with non-zero bytes.
- **Resume to completion (`paper-resume`).** Resume from the persisted journal. Run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive paper-resume -- paper_replay resume fixtures/backtest/paper-replay/full-fill.json "${SCRATCH}/paper-split.journal"`. Exit code is `0`, stdout prints `cash_ticks=987991598800 position_ticks=400000 fee_ticks=6001200 economic_fills=1 halted=false exposure=Known`, and stdout prints `order eAAAAAAAAAAAAAAAAAAAAAAAAAB-00000000 state=Filled cumulative_ticks=400000`.
- **Single-pass equivalence (`paper-full-equivalence`).** Run the whole fixture in one pass into a second journal. Run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive paper-full -- paper_replay run fixtures/backtest/paper-replay/full-fill.json "${SCRATCH}/paper-full.journal"`. Exit code is `0` and the final summary line in `evidence/paper-full/stdout.txt` matches `evidence/paper-resume/stdout.txt` byte for byte.
- **Refusal path (`paper-refuse-bad-args`).** Pass an invalid mode. Run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive paper-bad-mode -- paper_replay bogus fixtures/backtest/paper-replay/full-fill.json "${SCRATCH}/paper-bad.journal"` (expect non-zero exit). Exit code is `1`, stderr starts with `paper replay refused:`, and `${SCRATCH}/paper-bad.journal` does not exist.

## Gotchas

- `paper_replay run` refuses to overwrite an existing journal file. Always use a fresh filename inside `${SCRATCH}` per invocation.
- `paper_replay` reads no market data and requires no network access, so it can always be proved offline even when `./data` is absent.
- Passing `--stop-after` smaller than the already-completed command count on `resume` fails with `stop count is outside the remaining fixture`.
