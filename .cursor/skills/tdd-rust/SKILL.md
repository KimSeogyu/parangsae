---
name: tdd-rust
description: Change parangsae Rust behavior by writing a failing cargo test, proptest, or cucumber scenario first, then making that check pass. Use when fixing a bug or adding a behavior in the Rust crates.
---

# Run TDD for parangsae Rust crates

Follow this workflow whenever observable behavior in a Rust crate changes. Skip it for comment-only edits.

## Procedure

1. Name the observable result you want to verify, such as a return value, an error variant, or a Gherkin `Then` assertion.
2. Write the smallest check that fails against the current code:
	- Add a `#[test]` or `proptest` in the crate that owns the behavior.
	- Or add a scenario in `specs/features/` backed by a Cucumber runner in the owning crate's `tests/` directory (such as `crates/core/tests/`).
3. Run that check and inspect the failure. If the check cannot fail, discard it and write a stronger one.
4. Change production code until the check passes without weakening any assertion.
5. Run `cargo test --workspace` and then `cargo clippy --workspace --all-targets -- -D warnings`.

Delete any test that only records call order or asserts intermediate state of a private helper.

Use `cargo test` as the single test runner in this repository. Do not add a second test runner.

## Boundaries

- Pass signal inputs through `Causal` via `causal_at`. Delete any signal test that bypasses `causal_at`.
- Never add a network client to `crates/execution` to make a test pass.
- Stop for human approval before modifying live gates, keys, mainnet settings, CI requirements, branch protection, force-push rules, or stored data.
- Never read or run the `python-legacy` tag.
