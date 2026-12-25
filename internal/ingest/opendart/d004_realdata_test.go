package opendart

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/fixed"
)

type d004GoldenTable map[string]map[string]string

func d004TestDataDir() string {
	return filepath.Join("..", "..", "event", "tender", "testdata")
}

func loadD004GoldenTable(t *testing.T, name string) d004GoldenTable {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(d004TestDataDir(), name))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	header := strings.Split(lines[0], "\t")
	table := d004GoldenTable{}
	for _, line := range lines[1:] {
		cells := strings.Split(line, "\t")
		if len(cells) != len(header) {
			t.Fatalf("%s: row %q has %d cells, want %d", name, line, len(cells), len(header))
		}
		row := map[string]string{}
		for i, column := range header {
			row[column] = cells[i]
		}
		if table[row["rcept_no"]] != nil {
			t.Fatalf("%s: duplicate rcept_no %s", name, row["rcept_no"])
		}
		table[row["rcept_no"]] = row
	}
	return table
}

func d004GoldenInput(row map[string]string, plainText string) event.DisclosureInput {
	return event.DisclosureInput{
		RceptNo: row["rcept_no"], RceptDt: row["rcept_dt"], StockCode: row["stock_code"],
		CorpName: row["corp_name"], ReportName: row["report_name"], PlainText: plainText,
	}
}

func d004WholeWon(t *testing.T, px fixed.Int128) string {
	t.Helper()
	won, err := px.WholeInt64()
	if err != nil {
		t.Fatalf("WholeInt64(%s): %v", px.String(), err)
	}
	expected, err := fixed.Int128FromInt(won)
	if err != nil || px.Cmp(expected) != 0 {
		t.Fatalf("price %s is not a whole won amount", px.String())
	}
	return strconv.FormatInt(won, 10)
}

func d004WholeShares(t *testing.T, v fixed.Int128) string {
	t.Helper()
	n, err := v.WholeInt64()
	if err != nil {
		t.Fatalf("WholeInt64(%s): %v", v.String(), err)
	}
	return strconv.FormatInt(n, 10)
}

func d004OfferColumns(t *testing.T, d tender.OfferDoc) map[string]string {
	t.Helper()
	return map[string]string{
		"is_amendment": strconv.FormatBool(d.IsAmendment), "is_cash": strconv.FormatBool(d.IsCash),
		"is_share_swap": strconv.FormatBool(d.IsShareSwap), "is_preferred": strconv.FormatBool(d.IsPreferred),
		"offer_price": d004WholeWon(t, d.OfferPrice), "target_shares": d004WholeShares(t, d.TargetShares),
		"target_pct_bps": strconv.FormatInt(d.TargetPctBps.Int64(), 10), "condition": string(d.Condition),
		"start": d.StartDate.ISO(), "end": d.EndDate.ISO(), "settle": d.SettleDate.ISO(),
	}
}

func d004ResultColumns(t *testing.T, d tender.ResultDoc) map[string]string {
	t.Helper()
	return map[string]string{
		"is_amendment": strconv.FormatBool(d.IsAmendment), "offer_price": d004WholeWon(t, d.OfferPrice),
		"target_shares":   d004WholeShares(t, d.TargetShares),
		"tendered_shares": d004WholeShares(t, d.TenderedShares),
		"bought_shares":   d004WholeShares(t, d.BoughtShares),
		"was_cancelled":   strconv.FormatBool(d.WasCancelled),
	}
}

func d004ParsedColumns(t *testing.T, in event.DisclosureInput) map[string]string {
	t.Helper()
	parsed, err := tender.Parser{}.Parse(in)
	if err != nil {
		t.Fatalf("%s: %v", in.RceptNo, err)
	}
	var columns map[string]string
	switch doc := parsed.Detail.(type) {
	case tender.OfferDoc:
		columns = d004OfferColumns(t, doc)
	case tender.ResultDoc:
		columns = d004ResultColumns(t, doc)
	default:
		t.Fatalf("%s: unexpected detail %T", in.RceptNo, parsed.Detail)
	}
	columns["supersedes"] = parsed.Supersedes
	return columns
}

func assertD004GoldenRow(t *testing.T, row, got map[string]string) {
	t.Helper()
	for column, value := range got {
		if want, ok := row[column]; !ok || value != want {
			t.Errorf("%s %s: %s=%q, want %q", row["rcept_no"], row["corp_name"], column, value, want)
		}
	}
}

func assertD004ExcerptIsVerbatim(t *testing.T, rceptNo, plainText string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(d004TestDataDir(), "filings", rceptNo+".txt"))
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	filed := map[string]bool{}
	for line := range strings.SplitSeq(plainText, "\n") {
		filed[line] = true
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		if !filed[line] && line != "" {
			t.Errorf("%s: excerpt line is not in the filing: %q", rceptNo, line)
		}
	}
}

func checkD004ArchiveDir(t *testing.T, dir string, tables [2]d004GoldenTable, parsed map[string]bool) {
	t.Helper()
	archives, err := filepath.Glob(filepath.Join(dir, "*.zip"))
	if err != nil || len(archives) == 0 {
		t.Fatalf("no cached D004 archives in %s: %v", dir, err)
	}
	for _, archive := range archives {
		rceptNo := strings.TrimSuffix(filepath.Base(archive), ".zip")
		row := tables[0][rceptNo]
		if row == nil {
			row = tables[1][rceptNo]
		}
		if row == nil {
			t.Errorf("%s: no golden row", archive)
			continue
		}
		plainText, err := ReadZipPlainText(archive)
		if err != nil {
			t.Fatalf("%s: %v", archive, err)
		}
		assertD004ExcerptIsVerbatim(t, rceptNo, plainText)
		assertD004GoldenRow(t, row, d004ParsedColumns(t, d004GoldenInput(row, plainText)))
		parsed[rceptNo] = true
	}
}

func TestRealDataD004CorpusMatchesGolden(t *testing.T) {
	root := requireRealData(t)
	offers, results := loadD004GoldenTable(t, "d004_offers.tsv"), loadD004GoldenTable(t, "d004_results.tsv")
	parsed := map[string]bool{}
	tables := [2]d004GoldenTable{offers, results}
	for _, dir := range []string{
		filepath.Join(root, "tender_cache", "dart_docs"),
		filepath.Join(root, "..", "campaign_20261222", "tender", "dart_docs"),
	} {
		checkD004ArchiveDir(t, dir, tables, parsed)
	}
	if want := len(offers) + len(results); len(parsed) != want {
		t.Errorf("parsed %d distinct filings, golden tables hold %d", len(parsed), want)
	}
}
