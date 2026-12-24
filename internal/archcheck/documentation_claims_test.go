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
		command := regexp.MustCompile(`^[a-z]+`).FindString(filepath.Base(source))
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
	commands := regexp.MustCompile(`(?m)^\tcase "([a-z]+)":\n\t\treturn run`).FindAllStringSubmatch(readRepoFile(t, root, "cmd", "parangsae", "main.go"), -1)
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
			"works with KIS only",
			"No engine, court or command uses them",
			"possible only inside a clone or fork of this repository",
			"KRX ETF fills have no size limit by default in a command-line beta audit",
			"ends a run with an error",
			"read as the local time of the market",
			"fills on the next bar that opens after it was placed, also within the same day",
		},
		"internal/README.md": {
			"([./broker/kis/README.md](./broker/kis/README.md)), the local simulated account ([./broker/sim/README.md](./broker/sim/README.md)), and Alpaca",
		},
		"docs/architecture.md": {
			"It does **not** check `Received`",
			"**no engine, court or command calls it**",
			"rejects every short order",
			"stays taken until a quote, delta or snapshot really changes that level",
			"`ErrPerpUnsupported`, `ErrForeignCurrency`",
			"can lower the value of a long but never raise it",
		},
		"docs/brokers.md": {
			"supports Korea Investment & Securities (KIS) only",
			"An adapter used directly has no limits, no receipt check and no order log",
			"which `GuardedExecutor` does not",
			"`ModePaper` refuses the known production servers",
			"An Alpaca, IBKR or Binance order must set `Market`",
			"only with a rate in `LiveSafetyFlags.FXRatesToBase`",
			"tested with a scripted gateway only, never with a real one",
			"It does not look at the keys of the other brokers",
			"`NewGuardedExecutor` does not do these three things for you",
			"With a `nil` log orders still go out, also in `ModeLive`, and nothing is recorded",
			"`ModeLive` refuses every order until it has succeeded once; `ModePaper` does not check",
			"Without these reports the daily loss limit never triggers",
			"no public function creates one",
			"look the order up with `ResolveUnknown`, call `Reconcile`, then `OperatorReset`",
			"after the [three steps below]",
		},
		"docs/court.md": {
			"covers a period that overlaps this one by even one day",
			"no command can undo that",
			"so fills have **no size limit**",
			"`AUDIT_PASS` needs fills",
			"ignore later data",
			"the alpha track refuses it",
			"records the result as `HOLDOUT_NOT_EVALUATED`",
			"the run still counts as one more trial",
			"when `--receipt-out` is missing or cannot be written",
		},
		"cmd/parangsae/README.md": {
			"read as the local time of the market",
			"fills on the next bar that opens after it was placed, also within the same day",
			"run without a single fill is `AUDIT_FAIL`",
			"the KIS paper server only",
			"stays sealed, and still counts one trial",
			"but their bars count as daily bars, or as US stocks",
			"or daily from rows with a time of day",
			"when an error leaves the holdout undecided",
		},
		"docs/quickstart.md": {
			"is read as the local time of the market",
			"fills on the next bar that opens after it was placed, also within the same day",
			"without a single fill prints `AUDIT_FAIL`",
			"Import intraday files again, Binance ones included, and daily files whose rows have a time of day",
			"a gap is fine when it is a multiple of that spacing",
			"A `TIFDay` limit order is tried on one bar only",
			"92233720368.54775807",
			"best result is `UNCOUNTED_PASS`",
		},
		"benchmarks/compare.md": {
			"You cannot reproduce this section from the repository",
			"which **no engine run uses**",
			"**no fill size limit**",
		},
		"court/court.go": {
			"another module can reach at most StatusUncountedPass",
			"unlock closes the period of HoldoutStream for every strategy in the trial log",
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
