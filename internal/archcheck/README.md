# archcheck

## Overview

Package `archcheck` (`parangsae/internal/archcheck`) parses the TLA+ architecture policy (`spec/arch/ArchitecturePolicy.tla`) and statically verifies the Go repository via `go/parser`, `go/ast`, and `go/types` against module dependency DAG boundaries, effect permissions (`net`, `process`, `env`, `fs_write`), capability callers (`live_order_submit`), `FloatAllowed` floating-point bans, sealed `timeline.Causal` construction, `unsafe`/test-hook bans, and the repository-wide zero-comments rule.

## Interface

- `type Policy struct { Modules map[string]bool; FloatAllowed map[string]bool; AllowedDeps map[string]map[string]bool; AllowedEff map[string]map[string]bool; AllowedCaps map[string]map[string]bool }` `[policy.go:Policy]`
- `func ParsePolicyFile(path string) (*Policy, error)` and `func ParsePolicy(src string) (*Policy, error)` `[policy.go:ParsePolicyFile]` `[policy.go:ParsePolicy]`
- `func (p *Policy) ModuleForPackage(modulePath, pkgImport string) (string, bool)` `[policy.go:Policy.ModuleForPackage]`
- `type Violation struct { File string; Line int; Rule string; Msg string }` and `func (v Violation) String() string` `[check.go:Violation]` `[check.go:Violation.String]`
- `func CheckRepo(repoRoot, modulePath, policyPath string) ([]Violation, error)` `[check.go:CheckRepo]`
- `func FindRepoRoot() (string, error)` `[check.go:FindRepoRoot]`

## Invariants

- `ParsePolicy` extracts `Modules`, `FloatAllowed`, `AllowedDependencies`, `AllowedEffects`, and `AllowedCapabilityCallers` set blocks from TLA+ source and fails if `Modules` is empty `[policy.go:ParsePolicy]`.
- `Policy.ModuleForPackage` maps internal imports strictly under `modulePath + "/"` to a registered policy module via exact relative match, `internal/<name>` two-segment prefix, or `cmd` prefix `[policy.go:Policy.ModuleForPackage]`.
- `CheckRepo` requires at least one discovered Go package under `repoRoot` (skipping `.git`, `data`, `target`, `vendor`, and `testdata`), enforces `zero_comments` (forbidding every comment without a `//go:` prefix across both production `.go` and `*_test.go` files, including `internal/archcheck` itself), flags unregistered packages with `unknown_module`, exempts `internal/archcheck` from production boundary/type rules, and returns violations deterministically sorted by `(File, Line, Rule)` `[check.go:CheckRepo]` `[check.go:discoverPackages]` `[check.go:checkComments]`.
- `checkProdBoundaries` enforces production-file AST rules: `forbid_unsafe` (no `"unsafe"` import), `prod_no_testing` (no `"testing"` import), `prod_no_fortest` (no `ForTest*` function declarations), `unknown_dep` and `disallowed_dep` (all internal imports must obey `Policy.AllowedDeps`), `effect_net` (`net`, `net/http`, `net/rpc`, `net/smtp`), `effect_process` (`os/exec` or `os.StartProcess`), `effect_env` (`os.Getenv`, `os.LookupEnv`, `os.Environ`, `os.Setenv`), `effect_fs_write` (`os.WriteFile`, `os.Create`, `os.CreateTemp`, `os.OpenFile`, `os.Mkdir`, `os.MkdirAll`, `os.Remove`, `os.RemoveAll`, `os.Rename`, `os.Truncate`, `os.Symlink`), `cap_live_order_submit` (`http.Post` restricted to `AllowedCaps[mod]["live_order_submit"]`), and `causal_sealed` (`Causal` composite literals restricted to `internal/timeline`) `[check.go:checkProdBoundaries]` `[check.go:isCausalTypeExpr]`.
- `checkTypes` type-checks all registered production packages via `go/types` and enforces `no_float` on every module not in `Policy.FloatAllowed`, rejecting `float32`, `float64`, `complex64`, `complex128`, and untyped float/complex expressions or definitions (recursively unwrapping underlying slices, arrays, pointers, maps, and channels, deduplicated per `file:line`) `[check.go:checkTypes]` `[check.go:containsFloat]`.
- `FindRepoRoot` walks upward from `os.Getwd()` until a `go.mod` file exists or returns `"go.mod not found"` `[check.go:FindRepoRoot]`.

## Side Effects

- Reads the TLA+ architecture policy file (`os.ReadFile`), walks `repoRoot` (`filepath.WalkDir`) to read and parse `.go` source files (`go/parser.ParseFile`), loads standard-library type export metadata via `go/importer.Default()`, and queries `os.Getwd()` / `os.Stat` when locating `go.mod`; performs zero filesystem writes `[policy.go:ParsePolicyFile]` `[check.go:discoverPackages]` `[check.go:checkTypes]` `[check.go:FindRepoRoot]`.

## Verification

- Run: `go test -race ./internal/archcheck/...`
