# archcheck

## Overview

Package `archcheck` (`parangsae/internal/archcheck`) parses and validates the TLA+ architecture policy (`spec/arch/ArchitecturePolicy.tla`) and statically verifies the Go repository via `go/parser`, `go/ast`, `go/constant`, and `go/types` against module dependency DAG boundaries, effect permissions (`net`, `process`, `env`, `fs_write`), capability callers (`live_order_submit`, `holdout_read`), `FloatAllowed` floating-point bans, sealed `timeline.Causal` construction, dot-import/`unsafe`/test-hook bans, and the repository-wide zero-comments rule.

## Interface

- `type Policy struct { Modules map[string]bool; FloatAllowed map[string]bool; AllowedDeps map[string]map[string]bool; AllowedEff map[string]map[string]bool; AllowedCaps map[string]map[string]bool }` `[policy.go:Policy]`
- `func ParsePolicyFile(path string) (*Policy, error)`, `func ParsePolicy(src string) (*Policy, error)`, and `func (p *Policy) Validate() error` `[policy.go:ParsePolicyFile]` `[policy.go:ParsePolicy]` `[policy.go:Policy.Validate]`
- `func (p *Policy) ModuleForPackage(modulePath, pkgImport string) (string, bool)` `[policy.go:Policy.ModuleForPackage]`
- `type Violation struct { File string; Line int; Rule string; Msg string }` and `func (v Violation) String() string` `[check.go:Violation]` `[check.go:Violation.String]`
- `func CheckRepo(repoRoot, modulePath, policyPath string) ([]Violation, error)` `[check.go:CheckRepo]`
- `func FindRepoRoot() (string, error)` `[check.go:FindRepoRoot]`

## Invariants

- `ParsePolicy` strips TLA+ `\*` line comments and nested `(* ... *)` block comments while preserving `"..."` string literals via `stripTLAComments` (failing on unclosed or unmatched block comments), extracts `Modules`, `FloatAllowed`, `AllowedDependencies`, `AllowedEffects`, and `AllowedCapabilityCallers`, and validates the policy via `Policy.Validate` (requiring non-empty `Modules`, valid module/effect/capability references, zero `"process"` grants, `"internal/secrets"` as the sole allowed `"env"` owner, and 3-color DFS DAG acyclicity) `[policy.go:stripTLAComments]` `[policy.go:ParsePolicy]` `[policy.go:Policy.Validate]`.
- `Policy.ModuleForPackage` maps internal imports strictly under `modulePath + "/"` to a registered policy module via exact relative match, `internal/<name>` two-segment prefix, or `cmd` prefix `[policy.go:Policy.ModuleForPackage]`.
- `CheckRepo` requires at least one discovered Go package under `repoRoot` (skipping `.git`, `data`, `target`, `vendor`, and `testdata`), enforces `zero_comments` (forbidding every comment without a `//go:` prefix) and `forbid_dot_import` (`import . "..."`) across both production `.go` and `*_test.go` files, flags unregistered packages with `unknown_module`, exempts `internal/archcheck` from production boundary/type rules, and returns violations deduplicated and sorted by `(File, Line, Rule)` `[check.go:CheckRepo]` `[check.go:discoverPackages]` `[check.go:checkComments]` `[check.go:checkDotImports]` `[check.go:dedupAndSortViolations]`.
- `checkProdBoundaries` enforces production-file AST rules: `forbid_unsafe` (`"unsafe"`), `prod_no_testing` (`"testing"` and `"testing/*"`), `prod_no_fortest` (`ForTest*` function declarations), `unknown_dep` and `disallowed_dep` (all internal imports must obey `Policy.AllowedDeps`), `effect_net` imports (`net`, `crypto/tls`, `net/http`, `net/http/*`, `net/rpc`, `net/rpc/*`, `net/smtp`), `effect_process` imports (`os/exec`, `os/exec/*`, `plugin`), and AST `causal_sealed` `[check.go:checkProdBoundaries]` `[check.go:isCausalTypeExpr]`.
- `checkTypes` populates `Types`, `Defs`, `Uses`, and `Selections` via `go/types` across all registered non-`archcheck` production packages:
  - `no_float`: cycle-safe `containsFloat` over `Types`, `Defs`, `Uses`, and `Selections` rejects `float32`, `float64`, `complex64`, `complex128`, and untyped float/complex across `*types.Alias` (`Rhs` + `TypeArgs`), `*types.TypeParam`, `*types.Basic`, `Slice`/`Array`/`Pointer`/`Chan`/`Map`, `*types.Tuple`, `*types.Signature`, `*types.Struct` (exported, nil-pkg, or module-internal fields), `*types.Interface`, and `*types.Union`, exempting `*types.Named` defined in a `FloatAllowed` module only when its underlying type is `*types.Struct` and its `TypeArgs` are float-free `[check.go:checkNoFloat]` `[check.go:containsFloat]`.
  - `go/types`-backed effects on `info.Uses`: `effect_net` (`syscall` socket/connect/bind/listen/accept/send/recv symbols), `effect_process` (`os.{StartProcess,FindProcess}` and `syscall.{ForkExec,Exec,StartProcess,Syscall,Syscall6,RawSyscall,RawSyscall6}`), `effect_env` (`os.{Getenv,LookupEnv,Environ,Setenv,Unsetenv,Clearenv,ExpandEnv,UserHomeDir,UserConfigDir,UserCacheDir}` and `syscall.{Getenv,Setenv,Unsetenv,Clearenv,Environ}`), and `effect_fs_write` (`os` and `syscall` filesystem write/mutation/lock calls including `os.OpenRoot` and `syscall.Flock`) `[check.go:checkTypeEffectsAndCapabilities]`.
  - `cap_live_order_submit`: restricts modules without `live_order_submit` from referencing `net/http.{Post,PostForm,ReadRequest}`, `(*net/http.Client).{Post,PostForm}`, `net/http.Request` composite literals, LHS assignment or `&req.Method` address-of on `net/http.Request.Method` (allowing R-value reads), `net/http.{NewRequest,NewRequestWithContext}` unless directly called with a compile-time `go/constant` `"GET"` method, or raw `net`/`crypto/tls`/`syscall` dialers `[check.go:checkTypeEffectsAndCapabilities]`.
  - `cap_holdout_read`: restricts modules without `holdout_read` (every module outside `internal/engine` and `internal/court`) from referencing `parangsae/internal/engine.{HoldoutUnlockToken,HoldoutSession,NewHoldoutUnlockToken}`, `parangsae/internal/engine.RunConfig` fields `{AllowHoldout,UnlockToken,HoldoutSession}`, method/field selections on `HoldoutUnlockToken`/`HoldoutSession`, or positional composite literals of structs containing `RunConfig` holdout fields `[check.go:checkTypeEffectsAndCapabilities]` `[check.go:isHoldoutProtectedObj]` `[check.go:hasHoldoutRunConfigField]`.
  - `causal_sealed`: checks `derefUnalias(tv.Type)` on every `*ast.CompositeLit` for `parangsae/internal/timeline.Causal` so type aliases cannot construct `Causal` values outside `internal/timeline` `[check.go:checkTypeEffectsAndCapabilities]`.
- `FindRepoRoot` walks upward from `os.Getwd()` until a `go.mod` file exists or returns `"go.mod not found"` `[check.go:FindRepoRoot]`.

## Side Effects

- Reads the TLA+ architecture policy file (`os.ReadFile`), walks `repoRoot` (`filepath.WalkDir`) to read and parse `.go` source files (`go/parser.ParseFile`), loads standard-library type export metadata via `go/importer.Default()`, and queries `os.Getwd()` / `os.Stat` when locating `go.mod`; performs zero filesystem writes `[policy.go:ParsePolicyFile]` `[check.go:discoverPackages]` `[check.go:checkTypes]` `[check.go:FindRepoRoot]`.

## Verification

- Run: `go test -race ./internal/archcheck/...`
