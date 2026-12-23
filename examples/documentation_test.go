package examples_test

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func readDoc(t *testing.T, rel string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestDocumentedExampleOutputIsWhatTheExamplePrints(t *testing.T) {
	for doc, example := range map[string]string{"README.md": "./etf_rebalance", "docs/quickstart.md": "./sma_crossover"} {
		out, err := exec.Command("go", "run", example).Output()
		if err != nil {
			t.Fatalf("go run %s: %v", example, err)
		}
		if !regexp.MustCompile(`across [1-9]\d* fills`).Match(out) {
			t.Errorf("%s does not trade:\n%s", example, out)
		}
		if block := "```text\n" + strings.TrimSpace(string(out)) + "\n```"; !strings.Contains(readDoc(t, doc), block) {
			t.Errorf("%s does not show the standard output of %s:\n%s", doc, example, out)
		}
	}
}

func TestQuickstartShowsTheWholeRebalanceExample(t *testing.T) {
	source := strings.TrimSpace(readDoc(t, "examples/etf_rebalance/main.go"))
	if !strings.Contains(readDoc(t, "docs/quickstart.md"), "```go\n"+source+"\n```") {
		t.Error("the listing in docs/quickstart.md differs from examples/etf_rebalance/main.go")
	}
}

func yearOfKRXETFPrices() string {
	var csv strings.Builder
	csv.WriteString("date,open,high,low,close,volume\n")
	open := 30000
	day := time.Date(2023, time.January, 2, 0, 0, 0, 0, time.UTC)
	for n := 0; n < 250; day = day.AddDate(0, 0, 1) {
		if day.Weekday() == time.Saturday || day.Weekday() == time.Sunday {
			continue
		}
		closing := int(math.Round((6000 + 600*math.Sin(float64(n)/25) + 3*float64(n)))) * 5
		fmt.Fprintf(&csv, "%s,%d,%d,%d,%d,500000\n", day.Format(time.DateOnly), open, max(open, closing)+50, min(open, closing)-50, closing)
		open = closing
		n++
	}
	return csv.String()
}

func commandsNotSafeInATest(script string) []string {
	allowed := regexp.MustCompile(`^\./parangsae (import|court|compare)( [\w./,=-]+)*$`)
	forbidden := regexp.MustCompile(`prereg|holdout|yahoo-fetch`)
	var refused []string
	for line := range strings.Lines(strings.ReplaceAll(script, "\\\n", " ")) {
		command := strings.Join(strings.Fields(line), " ")
		if command != "" && (!allowed.MatchString(command) || forbidden.MatchString(command)) {
			refused = append(refused, command)
		}
	}
	return refused
}

func TestDocumentedCommandsThatTouchTheTrialLogBrokersOrTheNetworkAreNotRun(t *testing.T) {
	for _, command := range []string{
		"./parangsae court --stream s.jsonl --prereg research/prereg/h.md",
		"./parangsae court \\\n  --stream s.jsonl \\\n  --prereg=h.md",
		"./parangsae court --holdout-stream h.jsonl --unlock-holdout",
		"./parangsae live --mode paper",
		"./parangsae collect --kis",
		"./parangsae forward",
		"./parangsae import --format yahoo-fetch --symbol SPY",
		"./parangsae compare --stream s.jsonl; ./parangsae live",
		"curl https://example.com",
	} {
		if refused := commandsNotSafeInATest("./parangsae compare --stream s.jsonl\n" + command + "\n"); len(refused) != 1 {
			t.Errorf("refused %q, want only %q", refused, command)
		}
	}
	if refused := commandsNotSafeInATest("./parangsae import --format csv \\\n  --input prices.csv\n"); refused != nil {
		t.Errorf("refused the safe command %q", refused)
	}
}

func TestQuickstartCommandsForOwnPricesTradeAndWriteReports(t *testing.T) {
	section := strings.SplitN(readDoc(t, "docs/quickstart.md"), "## 3. ", 2)[1]
	commands := regexp.MustCompile("(?s)```bash\n(.*?)```").FindStringSubmatch(section)[1]
	build, rest, found := strings.Cut(commands, "\n")
	if !found || build != "go build -o ./parangsae ./cmd/parangsae" {
		t.Fatalf("section 3 starts with %q, want the build command", build)
	}
	if refused := commandsNotSafeInATest(rest); len(refused) > 0 {
		t.Fatalf("section 3 of docs/quickstart.md has commands that a test must not run: %q", refused)
	}
	dir := t.TempDir()
	if out, err := exec.Command("go", "build", "-o", filepath.Join(dir, "parangsae"), "../cmd/parangsae").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "prices.csv"), []byte(yearOfKRXETFPrices()), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-e", "-c", rest)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("documented commands: %v\n%s", err, out)
	}
	if !regexp.MustCompile(`(?s)VERDICT: AUDIT_PASS.*across [1-9]\d* fills`).Match(out) {
		t.Errorf("the documented court run does not trade:\n%s", out)
	}
	for _, report := range []string{"tearsheet.html", "compare.html"} {
		if info, err := os.Stat(filepath.Join(dir, report)); err != nil || info.Size() == 0 {
			t.Errorf("%s was not written: %v", report, err)
		}
	}
}

func TestStatedReconciliationGapsFollowFromTheTable(t *testing.T) {
	doc := readDoc(t, "benchmarks/compare.md")
	finals := map[string]map[string]float64{}
	for _, m := range regexp.MustCompile("(?m)^\\| `(etf_\\w+)` \\| (.+?) \\| ([\\d,]+) \\|").FindAllStringSubmatch(doc, -1) {
		equity, err := strconv.ParseFloat(strings.ReplaceAll(m[3], ",", ""), 64)
		if err != nil {
			t.Fatal(err)
		}
		if finals[m[1]] == nil {
			finals[m[1]] = map[string]float64{}
		}
		finals[m[1]][m[2]] = equity
	}
	if len(finals) != 5 {
		t.Fatalf("found %d strategies in the table, want 5", len(finals))
	}
	for name, equity := range finals {
		own := equity["parangsae (`LiquidityETFLP`)"]
		row := fmt.Sprintf("| `%s` | %+.2f%% | %+.2f%% |", name,
			(own/equity["Backtrader (`matched`)"]-1)*100, (own/equity["NautilusTrader (`default`)"]-1)*100)
		if !strings.Contains(doc, row+"\n") {
			t.Errorf("benchmarks/compare.md must state %s", row)
		}
	}
}
