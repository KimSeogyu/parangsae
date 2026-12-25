package archcheck

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestEveryCommandAndFlagIsDocumentedInTheCommandReference(t *testing.T) {
	root, err := FindRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "cmd", "parangsae")
	readme := readRepoFile(t, root, "cmd", "parangsae", "README.md")
	sources, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	flags := make(map[string]map[string]bool)
	total := 0
	for _, source := range sources {
		if strings.HasSuffix(source, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), source, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		names := make(map[string]bool)
		ast.Inspect(file, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				addFlagSymbol(names, call)
			}
			return true
		})
		base := filepath.Base(source)
		command := regexp.MustCompile(`^[a-z]+`).FindString(base)
		if strings.HasPrefix(base, "export_") {
			command = "export-jsonl"
		}
		for name := range names {
			if flags[command] == nil {
				flags[command] = make(map[string]bool)
			}
			flags[command][name] = true
			total++
		}
	}
	if total < 60 {
		t.Fatalf("found only %d flags in cmd/parangsae", total)
	}
	commands := regexp.MustCompile(`(?m)^\tcase "([a-z][a-z0-9-]*)":\n\t\treturn run`).FindAllStringSubmatch(readRepoFile(t, root, "cmd", "parangsae", "main.go"), -1)
	if len(commands) == 0 {
		t.Fatal("no commands found in cmd/parangsae/main.go")
	}
	for _, command := range commands {
		for doc, want := range map[string]string{"cmd/parangsae/README.md": "- `parangsae " + command[1] + "`", "cmd/README.md": "(`" + command[1] + "`)"} {
			if !strings.Contains(readRepoFile(t, root, filepath.FromSlash(doc)), want) {
				t.Errorf("%s does not describe the command %s", doc, command[1])
			}
		}
		for _, name := range undocumentedFlags(readme, command[1], flags[command[1]]) {
			t.Errorf("the section of %s in cmd/parangsae/README.md has no entry for %s", command[1], name)
		}
		delete(flags, command[1])
	}
	for prefix, names := range flags {
		t.Errorf("cmd/parangsae/%s*.go defines the flags %v, but %s is not a command", prefix, names, prefix)
	}
}

func undocumentedFlags(readme, command string, flags map[string]bool) []string {
	_, section, _ := strings.Cut(readme, "\n- `parangsae "+command+"`")
	if end := regexp.MustCompile(`\n\S`).FindStringIndex(section); end != nil {
		section = section[:end[0]]
	}
	entry := regexp.MustCompile("(?m)^  - ((?:`--[a-z0-9-]+`(?: \\([^)]*\\))?(?:, | and )?)+): ")
	documented := make(map[string]bool)
	for _, head := range entry.FindAllStringSubmatch(section, -1) {
		for _, name := range regexp.MustCompile("`(--[a-z0-9-]+)`").FindAllStringSubmatch(regexp.MustCompile(`\([^)]*\)`).ReplaceAllString(head[1], ""), -1) {
			documented[name[1]] = true
		}
	}
	var missing []string
	for name := range flags {
		if !documented[name] {
			missing = append(missing, name)
		}
	}
	slices.Sort(missing)
	return missing
}

func TestFlagCountsAsDocumentedOnlyInAnEntryOfItsOwnCommand(t *testing.T) {
	readme := `# reference
- ` + "`parangsae court`" + ` (anchor): Judges.
  - ` + "`--stream` (`string`, not with `--market`): Input. Read with `--market`." + `
  - ` + "`--from`, `--to` (`string`, default `\"\"`): Dates." + `
- ` + "`parangsae live`" + ` (anchor): Trades.
  - ` + "`--market` (`string`): Market." + `

- ` + "`--wal`: a note outside every section." + `
`
	flags := map[string]bool{"--stream": true, "--from": true, "--to": true, "--market": true, "--wal": true}
	for command, want := range map[string][]string{
		"court":  {"--market", "--wal"},
		"live":   {"--from", "--stream", "--to", "--wal"},
		"import": {"--from", "--market", "--stream", "--to", "--wal"},
	} {
		if got := undocumentedFlags(readme, command, flags); !slices.Equal(got, want) {
			t.Errorf("%s: undocumented flags = %v, want %v", command, got, want)
		}
	}
}

func TestDocumentationStatesCurrentLimits(t *testing.T) {
	root, err := FindRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	for doc, statements := range map[string][]string{
		"README.md": {
			"`internal/venue/kis` is read-only (`QuoteClient` for `parangsae collect --kis`), and `parangsae live` is a CLI stub pending Phase 2a",
			"External Go modules reach at most `UNCOUNTED_PASS`. `US_EQUITY` holdout unlocks are forbidden on `TrackAlpha`.",
			"possible only inside a clone or fork whose root `go.mod` declares `module github.com/KimSeogyu/parangsae`",
			"Under `TrackBetaAudit` for KRX ETF-only universes, `auto` liquidity policy resolves to `etf_lp` (no bar-volume fill cap). `TrackAlpha` refuses `etf_lp` and enforces `volume_cap` (`--max-participation-bps`).",
			"parsed in the local calendar of the listing's `ExecutionCalendar` (`KRX` = KST, `NYSE` = US/Eastern, `24x7` = UTC).",
			"fill on the next bar opening after order submission (`FillDelayBars >= 1`).",
		},
		"internal/README.md": {
			"The sole external dependency in Phase 1 (`PR 1b`) is `github.com/parquet-go/parquet-go` (plus its transitive pure-Go dependencies), strictly isolated to `internal/storage/parquet`.",
			"`venue/kis`: [./venue/kis/README.md](./venue/kis/README.md) — Phase 1 read-only (`\"market_net\"`) KIS OpenAPI `QuoteClient`",
		},
		"docs/architecture.md": {
			"Orders fill on a bar opening after submission (`FillDelayBars >= 1`).",
			"Consumed depth stays consumed until a new quote, delta, or snapshot changes that level; older sequence numbers are rejected.",
			"Longs are marked at best bid (or lower ask bound) and shorts at best ask (or higher bid bound).",
			"A strategy never constructs or mutates raw future facts: `internal/runtime.Step` seals each observation into `timeline.Causal[T]` (`fact_seal`)",
			"Holdout datasets (`split: \"holdout\"`) are opened only through `OpenHoldout` with a single-use `HoldoutUnlockToken` minted by `internal/court` (`holdout_mint`).",
			"Prices, quantities, cash, margin, and fees are `internal/fixed.Int128` integers at fixed scale `10^12`",
		},
		"docs/brokers.md": {
			"`internal/venue/kis` is read-only (`\"market_net\"` only).",
			"`parangsae live` is a CLI stub.",
			"any live execution flags or trailing arguments exit `2` pending Phase 2a",
			"`internal/secrets` is the sole module granted the `\"env\"` effect in `spec/arch/policy.json`.",
			"symlink and wide-mode files are refused fail-closed via TOCTOU-free `Lstat` + `f.Stat()` + `os.SameFile`",
			"`--allow-unverified` is permanently removed",
		},
		"docs/court.md": {
			"belongs to the same `asset_class` with an overlapping `[holdout_start, holdout_end]` date range",
			"Additionally, `US_EQUITY` holdout unlocks are forbidden on `TrackAlpha` (`ErrUSEquityHoldoutForbidden`).",
			"If an error occurs after Row 1 is recorded and leaves the holdout undecided, Row 2 records `HOLDOUT_NOT_EVALUATED` and the verdict reports `REFUTED`.",
			"External modules using `parangsae.RunCourt`, or CLI runs using `--scratch-trial-log`, can reach at most `UNCOUNTED_PASS` and never mint a signed `PROVEN_VALID` receipt.",
			"`AUDIT_PASS` requires at least one fill across base, `+1 bar`, and `2x` cost runs; a zero-fill run always fails with `AUDIT_FAIL` and reports `ZeroFillReason`.",
			"Because `TrackAlpha` rejects `etf_lp` (`ErrAlphaLiquidityPolicy`), `auto` resolves to `volume_cap` on alpha runs",
		},
		"cmd/parangsae/README.md": {
			"Phase 2a placeholder stub (`--help` exits `0` with `\"Usage of live\"`; execution or stray arguments exit `2`).",
			"Zero comments (`//`, `/* */`), zero `init()`, zero `float32`/`float64`, zero `\"env\"` calls, zero `fs_write` calls",
			"tracks collection-time session finality, drops unfinished bars, enforces survivorship (`ErrSurvivorshipGap`) and mid-window continuity (`ErrBarsEndMidWindow`)",
			"Source dev Parquet manifest path (refuses `holdout` manifests with exit `2`)",
		},
		"docs/quickstart.md": {
			"A timestamp without an offset is parsed in the local timezone of the listing's `ExecutionCalendar` (`KRX` = KST, `NYSE` = US/Eastern, `24x7` = UTC).",
			"Orders fill on a later bar (`FillDelayBars >= 1`). A zero-volume bar is marked halted (`FactFlagBarHalted`) and cannot fill orders.",
			"All prices, quantities, and volumes use `Int128` at `10^12` scale (up to `±1.7e26` with 12 fractional digits).",
			"External Go modules or `--scratch-trial-log` runs reach at most `UNCOUNTED_PASS`.",
			"a holdout unlock seals `(AssetClass, HoldoutStart..HoldoutEnd)` permanently across the repository and cannot be undone.",
		},
		"benchmarks/compare.md": {
			"You cannot reproduce this table from a fresh clone alone.",
			"`LiquidityETFLP` has **no fill size limit** (used only by default for KRX ETFs under `TrackBetaAudit`). `TrackAlpha` refuses `etf_lp` and enforces `volume_cap`.",
		},
		"facade_court.go": {
			"RunCourt forbids non-default FillDelayBars or CostStressMultiplier",
		},
		"internal/court/holdout_unlock.go": {
			"return r.AssetClass == q.assetClass && holdoutDateRangesOverlap(r.HoldoutStart, r.HoldoutEnd, q.holdoutStart, q.holdoutEnd)",
		},
		"internal/court/holdout.go": {
			"if in.req.AssetClass == spec.AssetUSEquity",
			"return ErrUSEquityHoldoutForbidden",
		},
		"research/reports/2026-12-22-strategy-campaign.md": {
			"Commit `483e3fa` produced these nine receipts",
		},
	} {
		text := readRepoFile(t, root, filepath.FromSlash(doc))
		for _, statement := range statements {
			if !strings.Contains(text, statement) {
				t.Errorf("%s no longer states %q; change the sentence only together with the behaviour", doc, statement)
			}
		}
	}
}

func TestDocumentationDoesNotReferToRemovedOrUnavailableThings(t *testing.T) {
	root, err := FindRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	removed := regexp.MustCompile(`(?i)specs/tla|\.tla\b|\bTLC\b|formal verification|parangsae/discussions|affected crate|comparison_results\.json|v1\.0\b`)
	docs := []string{"README.md", "AGENTS.md", "CONTRIBUTING.md", "research/README.md"}
	for _, pattern := range []string{".github/*.md", ".github/ISSUE_TEMPLATE/*.yml", "docs/*.md", "benchmarks/*.md", "cmd/*.md", "cmd/*/*.md", "internal/*.md", "internal/*/*.md", "internal/*/*/*.md", "scripts/*.md"} {
		matches, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(pattern)))
		if err != nil {
			t.Fatal(err)
		}
		if len(matches) == 0 {
			t.Errorf("%s matches no file", pattern)
		}
		for _, match := range matches {
			rel, err := filepath.Rel(root, match)
			if err != nil {
				t.Fatal(err)
			}
			docs = append(docs, rel)
		}
	}
	for _, doc := range docs {
		raw, err := os.ReadFile(filepath.Join(root, doc))
		if err != nil {
			t.Fatal(err)
		}
		if found := removed.Find(raw); found != nil {
			t.Errorf("%s refers to %q, which does not exist in this repository", doc, found)
		}
	}
}
