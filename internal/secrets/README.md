# `internal/secrets`

## Overview
`internal/secrets` is the sole package in the repository granted the `"env"` effect in `spec/arch/ArchitecturePolicy.tla` and owns environment-variable, local `.env` credential, and cache-directory path resolution in `parangsae`. It loads external API credentials (such as OpenDART and KIS OpenAPI keys) from environment variables or user-local secret files (`PARANGSAE_SECRETS_FILE` and `~/.config/parangsae/secrets.env`), enforces TOCTOU-free `0600` regular-file permissions before loading file secrets into memory, and provides non-secret presence diagnostics (`Inspect`, `InspectSet`) alongside fail-closed credential resolution (`Resolve`, `ResolveSet`).

## Interface
- Types & Error Diagnostics:
  - `[secrets.go:ErrInsecurePermissions]` — sentinel error (`"secrets: secret file permissions must be 0600"`), also used for a secrets file that exists but could not be read.
  - `[secrets.go:InsecurePermissionsError]` — `struct { Violations []string }` implementing `error` and `Unwrap() error` (`ErrInsecurePermissions`).
  - `[secrets.go:Requirement]` — `struct { Label string; Names []string }` specifying a logical credential label and accepted environment variable aliases in priority order.
  - `[secrets.go:FieldStatus]` — `struct { Label string; Present bool; MatchedName string; Source string; Accepted []string }` with JSON tags (`label`, `present`, `matched_name,omitempty`, `source,omitempty`, `accepted`) for non-secret presence reporting.
  - `[secrets.go:MissingError]` — `struct { SearchedFiles []string; Missing []FieldStatus }` implementing `error` via `[secrets.go:MissingError.Error]`.
  - `[secrets.go:Store]` — immutable credential store holding the environment lookup callback, searched file list, parsed `0600` `.env` payloads, and permission warnings.
- Constructors & Parsers:
  - `[secrets.go:DefaultPaths]` — returns the single cleaned default secret file path: `$PARANGSAE_SECRETS_FILE` when set (it replaces the home file, which is then never searched), otherwise `<UserHomeDir>/.config/parangsae/secrets.env`.
  - `[secrets.go:DefaultCacheDir]` — resolves `$PARANGSAE_CACHE_DIR` if set, or `<UserHomeDir>/.cache/parangsae`.
  - `[secrets.go:Load]` — loads a `*Store` using `DefaultPaths()` and `os.Getenv`.
  - `[secrets.go:LoadFrom]` — loads a `*Store` from explicit `paths` and an injected `getenv func(string) string` callback.
  - `[secrets.go:ParseEnvBytes]` — parses `.env`-formatted bytes (`KEY=VALUE`, optional `export` prefix, single/double quotes with escape sequences, and whitespace-gated `#` comments) into `map[string]string`.
- Store Methods:
  - `[secrets.go:Store.Lookup]` — resolves the first non-empty trimmed value across candidate `names`, returning `(LookupResult{Value, Name, Source}, ok)`.
  - `[sets.go:CredentialSet]` / `[sets.go:ResolvedSet]` — a named group of required and optional `Requirement`s, and the values plus matched names of one resolved set.
  - `[sets.go:Store.ResolveSet]` — resolves a whole `CredentialSet` from the first set (in priority order) and source (env, then files in `paths` order) that defines any of its names; a set that is partial in that source fails with an error wrapping `ErrIncompleteCredentialSet` instead of being completed from another set or source.
  - `[sets.go:Store.InspectSet]` — reports the names and source of the set `ResolveSet` would select, without values.
  - `[secrets.go:Store.Inspect]` — evaluates `[]Requirement` and returns non-secret `[]FieldStatus` diagnostics.
  - `[secrets.go:Store.Resolve]` — resolves `[]Requirement` into `map[string]string` keyed by `Requirement.Label`, returning `*InsecurePermissionsError` when any requirement falls through past `getenv` while permission violations exist, or `*MissingError` if any requirement is absent.
  - `[secrets.go:Store.SearchedPaths]`, `[secrets.go:Store.LoadedPaths]`, `[secrets.go:Store.PermissionWarnings]` — return defensive copies of searched paths, loaded `0600` file paths, and permission warnings.

## Invariants
- Name-first lookup precedence: `[secrets.go:Store.Lookup]` tries each candidate name in priority order and, for that name, checks `getenv` (reporting `source == "env"`) before loaded `0600` `.env` files in `paths` order (reporting `source == filePath`); env only wins over a file for the same name. Empty or whitespace-only values are treated as absent.
- Atomic credential sets: `[sets.go:Store.ResolveSet]` never pairs values from different sets or sources. While any secrets file was skipped it returns `*InsecurePermissionsError`, because that file may define a higher-priority set, unless the highest-priority set is complete in env.
- Skipped is not missing: `[secrets.go:LoadFrom]` treats only `fs.ErrNotExist` as an absent file. Any other `Lstat`, open, stat, or read failure is recorded in `permWarnings` like a wrong mode, so a denied file is never reported as a missing credential.
- Non-blocking & TOCTOU-free `0600` enforcement: `[secrets.go:LoadFrom]` first calls `os.Lstat(p)` (which never opens a file descriptor and never blocks on unattached `0600` FIFOs) and immediately records a non-regular file warning in `permWarnings` without calling `os.Open(p)` whenever `!preInfo.Mode().IsRegular()`. For regular files, it opens `f` via `os.Open(p)` and checks `info, _ := f.Stat()` on the open descriptor, verifying `os.SameFile(preInfo, info)`, `info.Mode().IsRegular()`, and `info.Mode().Perm() & 0o077 == 0`; on any mismatch, it records a warning in `permWarnings`, closes `f`, and never reads or loads values from `f` into `s.loaded`. Valid `0600` regular files are bounded via `io.LimitReader(f, 1<<20)`.
- Fail-closed resolution on insecure files: `[secrets.go:Store.Resolve]` returns `(nil, *InsecurePermissionsError)` wrapping `ErrInsecurePermissions` whenever any requirement is unsatisfied by `getenv` and `len(s.permWarnings) > 0`; otherwise missing requirements return `(nil, *MissingError)`.
- Secret redaction in diagnostics and errors: `[secrets.go:Store.Inspect]`, `[secrets.go:InsecurePermissionsError.Error]`, and `[secrets.go:MissingError.Error]` never embed secret values in status structs or error strings.
- Nil-safe & mutation-isolated `Store`: a `nil` `getenv` passed to `[secrets.go:LoadFrom]` defaults to an empty lookup function, nil `*Store` receivers return zero/empty results without panicking, and all returned slices are defensively cloned.
- Deterministic `.env` syntax rules: `[secrets.go:ParseEnvBytes]` normalizes `\r\n` to `\n`, ignores blank lines and `#` comment lines, strips optional `export ` / `export\t` prefixes, preserves literal single-quoted `'...'` values, unescapes `\"`, `\\`, `\n`, `\r`, `\t` inside double-quoted `"..."` values, preserves `#` inside unquoted values unless `#` is preceded by `' '` or `'\t'` (treating values with leading space/tab before `#` as empty), and skips empty parsed values.

## Side Effects
- Reads process environment variables (`PARANGSAE_SECRETS_FILE` in `[secrets.go:DefaultPaths]`, `PARANGSAE_CACHE_DIR` in `[secrets.go:DefaultCacheDir]`, and candidate secret keys via `os.Getenv` in `[secrets.go:Load]` / `[secrets.go:Store.Lookup]`) and queries `os.UserHomeDir()` in `[secrets.go:DefaultPaths]` and `[secrets.go:DefaultCacheDir]`.
- Stats (`os.Lstat`), opens, descriptor-stats (`f.Stat()` / `os.SameFile`), and reads bounded local `.env` files via `os.Open` in `[secrets.go:LoadFrom]`. Performs zero filesystem writes, process spawns, or network calls.

## Verification
- Run: `go test -race ./internal/secrets/...`
