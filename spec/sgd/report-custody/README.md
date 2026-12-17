# Report custody lower contract

`ReportCustody.tla` and `ReportCustody.cfg` come from the SGD producer example in `examples/retained-operation/`. They preserve the `ReportCustody` model, guards, actions, and `PayloadRetained` invariant without modification. `spec/sgd/report-custody/project.json` selects only the Rust target and keeps the source model and binding names aligned. The application SDK pin in `spec/sgd/package.json` and controlled build receipts admit the producer revision and generated output separately.

This finite contract records preparation, report start (`StartReport`), report success (`ReportSucceeded`), report failure (`ReportFailed`), and retained residency (`resident`). Its configured instance starts ready. The model does not prove Rust ownership of an application value, filesystem effects, crash durability, asynchronous cancellation, or financial correctness. The generated retained-operation API and the `parangsae-backtest` caller supply separate native ownership and error-path tests.

The controlled output directory is `spec/sgd/generated/c1-report-custody`, which contains a standalone Rust crate under `spec/sgd/generated/c1-report-custody/rust/`. Root `Cargo.toml` excludes that crate from workspace members. `parangsae-backtest` depends on that crate, and `npm --prefix spec/sgd run verify` checks the generated output without modifying tracked files. Do not edit generated files by hand.

After changing `ReportCustody.tla`, `ReportCustody.cfg`, or `project.json`, regenerate the output explicitly from the repository root:

```sh
node spec/sgd/node_modules/specification-guided-development/dist/cli.js build \
	--project spec/sgd/report-custody/project.json \
	--jar specs/tla/tla2tools.jar \
	--out spec/sgd/generated/c1-report-custody
npm --prefix spec/sgd run verify
```
