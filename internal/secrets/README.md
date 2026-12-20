# `internal/secrets`

## Overview
`internal/secrets` is the sole `internal/*` package granted the `"env"` effect in `spec/arch/ArchitecturePolicy.tla` (alongside top-level `cmd`) and owns local `.env` credential resolution in `parangsae`. It loads external API credentials (such as OpenDART and KIS OpenAPI keys) from environment variables or user-local secret files (`PARANGSAE_SECRETS_FILE` and `~/.config/parangsae/secrets.env`), surfaces non-0600 file permission warnings, and provides non-secret presence diagnostics (`Inspect`) alongside all-or-nothing credential resolution (`Resolve`).

## Interface
- Types & Error Diagnostics:
  - `[secrets.go:Requirement]` — `struct { Label string; Names []string }` specifying a logical credential label and accepted environment variable aliases in priority order.
  - `[secrets.go:FieldStatus]` — `struct { Label string; Present bool; MatchedName string; Source string; Accepted []string }` with JSON tags (`label`, `present`, `matched_name,omitempty`, `source,omitempty`, `accepted`) for non-secret presence reporting.
  - `[secrets.go:MissingError]` — `struct { SearchedFiles []string; Missing []FieldStatus }` implementing `error` via `[secrets.go:MissingError.Error]`.
  - `[secrets.go:Store]` — immutable credential store holding the environment lookup callback, searched file list, parsed `.env` payloads, and permission warnings.
- Constructors & Parsers:
  - `[secrets.go:DefaultPaths]` — builds the cleaned, deduplicated default secret file search path list (`$PARANGSAE_SECRETS_FILE` if set, followed by `<UserHomeDir>/.config/parangsae/secrets.env`).
  - `[secrets.go:Load]` — loads a `*Store` using `DefaultPaths()` and `os.Getenv`.
  - `[secrets.go:LoadFrom]` — loads a `*Store` from explicit `paths` and an injected `getenv func(string) string` callback.
  - `[secrets.go:ParseEnvBytes]` — parses `.env`-formatted bytes (`KEY=VALUE`, optional `export` prefix, single/double quotes, and `#` comments) into `map[string]string`.
- Store Methods:
  - `[secrets.go:Store.Lookup]` — resolves the first non-empty trimmed value across candidate `names`, returning `(value, matchedName, source, ok)`.
  - `[secrets.go:Store.Inspect]` — evaluates `[]Requirement` and returns non-secret `[]FieldStatus` diagnostics.
  - `[secrets.go:Store.Resolve]` — resolves `[]Requirement` into `map[string]string` keyed by `Requirement.Label`, or returns `*MissingError` if any requirement is absent.
  - `[secrets.go:Store.SearchedPaths]`, `[secrets.go:Store.LoadedPaths]`, `[secrets.go:Store.PermissionWarnings]` — return defensive copies of searched paths, successfully read file paths, and `chmod 0600` warnings.

## Invariants
- Environment-first lookup precedence: `[secrets.go:Store.Lookup]` checks `getenv` across all candidate `names` in order (reporting `source == "env"`) before scanning loaded `.env` files in `paths` order (and candidate `names` in order within each file, reporting `source == filePath`). Empty or whitespace-only values are treated as absent.
- Secret redaction in diagnostics and errors: `[secrets.go:Store.Inspect]` and `[secrets.go:MissingError.Error]` expose only logical labels, accepted variable names, matched variable names, and source identifiers (`"env"` or file path), never embedding secret values in status structs or error strings.
- All-or-nothing credential resolution: `[secrets.go:Store.Resolve]` returns `(nil, *MissingError)` listing every missing requirement whenever one or more requirements fail `Lookup`, never returning a partially populated secret map.
- Permissive file mode detection without hard failure: `[secrets.go:LoadFrom]` skips missing/unreadable candidate files without error and records `"<path> has mode <04o>; expected 0600"` in `[secrets.go:Store.PermissionWarnings]` whenever `info.Mode().Perm() & 0o077 != 0`.
- Nil-safe & mutation-isolated `Store`: a `nil` `getenv` passed to `[secrets.go:LoadFrom]` defaults to an empty lookup function, nil `*Store` receivers return zero/empty results without panicking across all `Store` methods, and all returned slices (`SearchedPaths`, `LoadedPaths`, `PermissionWarnings`, `Inspect`, `MissingError`) are defensively cloned.
- Deterministic `.env` syntax rules: `[secrets.go:ParseEnvBytes]` normalizes `\r\n` to `\n`, ignores blank lines and `#` comment lines, strips optional `export ` / `export\t` prefixes, unwraps matching `'` or `"` quotes (retaining untrimmed inner characters such as quoted whitespace, which `[secrets.go:Store.Lookup]` later treats as empty via `strings.TrimSpace`) when trailing characters are empty or start with `#`, strips unquoted inline `#` comments, skips empty parsed values (`v == ""`, meaning a later empty assignment does not clear an earlier non-empty key), and allows later non-empty duplicate keys in the same file to override earlier ones.

## Side Effects
- Reads process environment variables (`PARANGSAE_SECRETS_FILE` in `[secrets.go:DefaultPaths]`, and candidate secret keys via `os.Getenv` in `[secrets.go:Load]` / `[secrets.go:Store.Lookup]`) and queries `os.UserHomeDir()` in `[secrets.go:DefaultPaths]`.
- Reads local filesystem `.env` files via `os.ReadFile` and inspects file permissions via `os.Stat` in `[secrets.go:LoadFrom]`. Performs zero filesystem writes, process spawns, or network calls.

## Verification
- Run: `go test -race ./internal/secrets/...`
