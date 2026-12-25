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

func mustReadDoc(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", rel))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(b)
}

func fencedBlocks(md, lang string) []string {
	var out []string
	open := "```" + lang + "\n"
	rest := md
	for {
		i := strings.Index(rest, open)
		if i < 0 {
			return out
		}
		after := rest[i+len(open):]
		j := strings.Index(after, "\n```")
		if j < 0 {
			return out
		}
		out = append(out, after[:j]+"\n")
		rest = after[j+4:]
	}
}

func TestDocumentedExampleOutputIsWhatTheExamplePrints(t *testing.T) {
	readme := mustReadDoc(t, "README.md")
	readmeText := fencedBlocks(readme, "text")
	if len(readmeText) == 0 {
		t.Fatal("README.md missing ```text``` example output block")
	}
	gotETF := runExampleDir(t, "etf_rebalance")
	if strings.TrimSpace(gotETF) != strings.TrimSpace(readmeText[0]) {
		t.Fatalf("README.md etf_rebalance output mismatch:\ngot:\n%s\nwant:\n%s", gotETF, readmeText[0])
	}

	qs := mustReadDoc(t, "docs/quickstart.md")
	qsText := fencedBlocks(qs, "text")
	if len(qsText) == 0 {
		t.Fatal("docs/quickstart.md missing ```text``` example output block")
	}
	gotSMA := runExampleDir(t, "sma_crossover")
	if strings.TrimSpace(gotSMA) != strings.TrimSpace(qsText[0]) {
		t.Fatalf("docs/quickstart.md sma_crossover output mismatch:\ngot:\n%s\nwant:\n%s", gotSMA, qsText[0])
	}
}

func TestQuickstartShowsTheWholeRebalanceExample(t *testing.T) {
	qs := mustReadDoc(t, "docs/quickstart.md")
	src := mustReadDoc(t, "examples/etf_rebalance/main.go")
	blocks := fencedBlocks(qs, "go")
	if len(blocks) == 0 {
		t.Fatal("docs/quickstart.md missing ```go``` block")
	}
	matched := false
	for _, blk := range blocks {
		if strings.TrimSpace(blk) == strings.TrimSpace(src) {
			matched = true
			break
		}
	}
	if !matched {
		t.Fatal("docs/quickstart.md §2 Go snippet does not match examples/etf_rebalance/main.go")
	}
}

func TestDocumentedCommandsThatTouchTheTrialLogBrokersOrTheNetworkAreNotRun(t *testing.T) {
	for _, doc := range []string{"README.md", "docs/quickstart.md"} {
		text := mustReadDoc(t, doc)
		if strings.Contains(text, "git push") || strings.Contains(text, "--live-confirm") {
			t.Fatalf("%s contains forbidden live-confirm or git push example", doc)
		}
	}
	qs := mustReadDoc(t, "docs/quickstart.md")
	_, after, ok := strings.Cut(qs, "## 3.")
	if !ok {
		t.Fatal("docs/quickstart.md missing ## 3.")
	}
	sec3, _, _ := strings.Cut(after, "\n## ")
	blocks := fencedBlocks(sec3, "bash")
	if len(blocks) == 0 {
		t.Fatal("docs/quickstart.md ## 3. missing bash block")
	}
	forbidden := regexp.MustCompile(`(--trial-log|--collect|--kis|parangsae\s+live)`)
	if m := forbidden.FindString(blocks[0]); m != "" {
		t.Fatalf("docs/quickstart.md ## 3. unsafe command %q", m)
	}
}

func TestQuickstartCommandsForOwnPricesTradeAndWriteReports(t *testing.T) {
	qs := mustReadDoc(t, "docs/quickstart.md")
	_, after, ok := strings.Cut(qs, "## 3.")
	if !ok {
		t.Fatal("docs/quickstart.md missing ## 3.")
	}
	sec3, _, _ := strings.Cut(after, "\n## ")
	blocks := fencedBlocks(sec3, "bash")
	if len(blocks) == 0 {
		t.Fatal("docs/quickstart.md ## 3. missing bash block")
	}
	cmdBlock := blocks[0]
	if !strings.Contains(cmdBlock, "CGO_ENABLED=0 go build -o ./parangsae ./cmd/parangsae") {
		t.Fatalf("unexpected build command in ## 3.:\n%s", cmdBlock)
	}
	safeToken := regexp.MustCompile(`^[\w.:/,=-]+$`)
	joined := strings.ReplaceAll(cmdBlock, "\\\n", " ")
	for _, line := range strings.Split(strings.TrimSpace(joined), "\n") {
		fields := strings.Fields(line)
		for _, tok := range fields {
			if !safeToken.MatchString(tok) {
				t.Fatalf("unexpected token %q in ## 3. bash block", tok)
			}
		}
	}

	tmp := t.TempDir()
	bin := filepath.Join(tmp, "parangsae")
	build := exec.Command("go", "build", "-o", bin, "./cmd/parangsae")
	build.Dir = ".."
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build ./cmd/parangsae failed: %v\n%s", err, string(out))
	}

	var csvBuf strings.Builder
	csvBuf.WriteString("date,open,high,low,close,volume\n")
	d := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	px := 30000
	for written := 0; written < 280; d = d.AddDate(0, 0, 1) {
		if d.Weekday() == time.Saturday || d.Weekday() == time.Sunday {
			continue
		}
		px += 50
		fmt.Fprintf(&csvBuf, "%s,%d,%d,%d,%d,500000\n", d.Format("2006-01-02"), px-50, px+100, px-100, px)
		written++
	}
	if err := os.WriteFile(filepath.Join(tmp, "prices.csv"), []byte(csvBuf.String()), 0o600); err != nil {
		t.Fatalf("write prices.csv: %v", err)
	}

	cmds := strings.ReplaceAll(strings.TrimSpace(joined), "./parangsae ", bin+" ")
	for _, line := range strings.Split(cmds, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] == "CGO_ENABLED=0" {
			continue
		}
		c := exec.Command(fields[0], fields[1:]...)
		c.Dir = tmp
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("command %q failed: %v\n%s", line, err, string(out))
		}
	}
	for _, wantFile := range []string{"krx_dev/manifest.json", "tearsheet.html", "compare.html"} {
		if _, err := os.Stat(filepath.Join(tmp, wantFile)); err != nil {
			t.Fatalf("expected output %s: %v", wantFile, err)
		}
	}
	exp := exec.Command(bin, "export-jsonl", "--manifest", "./krx_dev/manifest.json", "--out", "./dump.jsonl")
	exp.Dir = tmp
	if out, err := exp.CombinedOutput(); err != nil {
		t.Fatalf("export-jsonl failed: %v\n%s", err, string(out))
	}
	if info, err := os.Stat(filepath.Join(tmp, "dump.jsonl")); err != nil || info.Size() == 0 {
		t.Fatalf("expected non-empty dump.jsonl: err=%v", err)
	}
}

func TestStatedReconciliationGapsFollowFromTheTable(t *testing.T) {
	cmp := mustReadDoc(t, "benchmarks/compare.md")
	equities := map[string]map[string]float64{}
	for _, line := range strings.Split(cmp, "\n") {
		if !strings.HasPrefix(line, "| `etf_") {
			continue
		}
		cols := strings.Split(line, "|")
		if len(cols) < 4 {
			continue
		}
		strat := strings.Trim(strings.TrimSpace(cols[1]), "`")
		mode := strings.TrimSpace(cols[2])
		eqStr := strings.ReplaceAll(strings.TrimSpace(cols[3]), ",", "")
		val, err := strconv.ParseFloat(eqStr, 64)
		if err != nil {
			continue
		}
		if equities[strat] == nil {
			equities[strat] = map[string]float64{}
		}
		switch {
		case strings.Contains(mode, "parangsae (`LiquidityETFLP`)"):
			equities[strat]["lp"] = val
		case strings.Contains(mode, "Backtrader"):
			equities[strat]["bt"] = val
		case strings.Contains(mode, "NautilusTrader"):
			equities[strat]["nt"] = val
		}
	}
	if len(equities) != 5 {
		t.Fatalf("expected 5 strategies in benchmarks/compare.md, got %d", len(equities))
	}
	for _, line := range strings.Split(cmp, "\n") {
		if !strings.HasPrefix(line, "| `etf_") {
			continue
		}
		cols := strings.Split(line, "|")
		if len(cols) != 5 {
			continue
		}
		strat := strings.Trim(strings.TrimSpace(cols[1]), "`")
		parsePct := func(s string) float64 {
			s = strings.TrimSuffix(strings.TrimSpace(s), "%")
			v, err := strconv.ParseFloat(s, 64)
			if err != nil {
				t.Fatalf("parse pct %q: %v", s, err)
			}
			return v
		}
		gotBT := parsePct(cols[2])
		gotNT := parsePct(cols[3])
		wantBT := (equities[strat]["lp"]/equities[strat]["bt"] - 1) * 100
		wantNT := (equities[strat]["lp"]/equities[strat]["nt"] - 1) * 100
		if math.Abs(gotBT-wantBT) > 0.02 {
			t.Fatalf("%s vs Backtrader mismatch: table=%v calc=%.2f", strat, gotBT, wantBT)
		}
		if math.Abs(gotNT-wantNT) > 0.02 {
			t.Fatalf("%s vs NautilusTrader mismatch: table=%v calc=%.2f", strat, gotNT, wantNT)
		}
	}
}
