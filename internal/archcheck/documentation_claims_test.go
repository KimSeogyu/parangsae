package archcheck

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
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
	flags := 0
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
		for name := range names {
			flags++
			if !strings.Contains(readme, "`"+name+"`") {
				t.Errorf("cmd/parangsae/README.md does not document %s of %s", name, filepath.Base(source))
			}
		}
	}
	if flags < 60 {
		t.Fatalf("found only %d flags in cmd/parangsae", flags)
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
			"KRX ETF fills have no size limit by default",
			"read as UTC",
			"placed at or after the market open of a day fills on the first bar of the next day",
			"placed before the open fills on the next bar, also on the same day",
		},
		"docs/architecture.md": {
			"It does **not** check `Received`",
			"**no engine, court or command calls it**",
			"rejects every short order",
		},
		"docs/brokers.md": {
			"supports Korea Investment & Securities (KIS) only",
			"An adapter used directly has no gates",
			"It does not look at the keys of the other brokers",
			"`NewGuardedExecutor` does not do these three things for you",
			"With a `nil` log orders still go out, also in `ModeLive`, and nothing is recorded",
			"`ModeLive` refuses every order until it has succeeded once; `ModePaper` does not check",
			"Without these reports the daily loss limit never triggers",
			"no public function creates one",
		},
		"docs/court.md": {
			"covers a period that overlaps this one by even one day",
			"no command can undo that",
			"so fills have **no size limit**",
			"`AUDIT_PASS` does not need a fill",
			"ignore later data",
		},
		"cmd/parangsae/README.md": {
			"placed at or after the market open of a day fills on the first bar of the next day",
			"placed before the open fills on the next bar, also on the same day",
		},
		"docs/quickstart.md": {
			"is read as UTC",
			"placed at or after the market open of a day fills on the first bar of the next day",
			"placed before the open fills on the next bar, also on the same day",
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
