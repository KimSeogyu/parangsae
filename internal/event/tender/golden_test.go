package tender

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/fixed"
)

type goldenTable map[string]map[string]string

func loadGoldenTable(t *testing.T, name string) goldenTable {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	header := strings.Split(lines[0], "\t")
	table := goldenTable{}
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

func goldenInput(row map[string]string, plainText string) event.DisclosureInput {
	return event.DisclosureInput{
		RceptNo: row["rcept_no"], RceptDt: row["rcept_dt"], StockCode: row["stock_code"],
		CorpName: row["corp_name"], ReportName: row["report_name"], PlainText: plainText,
	}
}

func wholeWon(t *testing.T, px fixed.Int128) string {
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

func offerColumns(t *testing.T, d OfferDoc) map[string]string {
	t.Helper()
	return map[string]string{
		"is_amendment": strconv.FormatBool(d.IsAmendment), "is_cash": strconv.FormatBool(d.IsCash),
		"is_share_swap": strconv.FormatBool(d.IsShareSwap), "is_preferred": strconv.FormatBool(d.IsPreferred),
		"offer_price": wholeWon(t, d.OfferPrice), "target_shares": strconv.FormatInt(wholeInt64(t, d.TargetShares), 10),
		"target_pct_bps": strconv.FormatInt(d.TargetPctBps.Int64(), 10), "condition": string(d.Condition),
		"start": d.StartDate.ISO(), "end": d.EndDate.ISO(), "settle": d.SettleDate.ISO(),
	}
}

func resultColumns(t *testing.T, d ResultDoc) map[string]string {
	t.Helper()
	return map[string]string{
		"is_amendment": strconv.FormatBool(d.IsAmendment), "offer_price": wholeWon(t, d.OfferPrice),
		"target_shares":   strconv.FormatInt(wholeInt64(t, d.TargetShares), 10),
		"tendered_shares": strconv.FormatInt(wholeInt64(t, d.TenderedShares), 10),
		"bought_shares":   strconv.FormatInt(wholeInt64(t, d.BoughtShares), 10),
		"was_cancelled":   strconv.FormatBool(d.WasCancelled),
	}
}

func parsedColumns(t *testing.T, in event.DisclosureInput) map[string]string {
	t.Helper()
	parsed, err := Parser{}.Parse(in)
	if err != nil {
		t.Fatalf("%s: %v", in.RceptNo, err)
	}
	var columns map[string]string
	switch doc := parsed.Detail.(type) {
	case OfferDoc:
		columns = offerColumns(t, doc)
	case ResultDoc:
		columns = resultColumns(t, doc)
	default:
		t.Fatalf("%s: unexpected detail %T", in.RceptNo, parsed.Detail)
	}
	columns["supersedes"] = parsed.Supersedes
	return columns
}

func assertGoldenRow(t *testing.T, row, got map[string]string) {
	t.Helper()
	for column, value := range got {
		if want, ok := row[column]; !ok || value != want {
			t.Errorf("%s %s: %s=%q, want %q", row["rcept_no"], row["corp_name"], column, value, want)
		}
	}
}

func TestFilingExcerptsParseToGoldenFields(t *testing.T) {
	offers, results := loadGoldenTable(t, "d004_offers.tsv"), loadGoldenTable(t, "d004_results.tsv")
	excerpts, err := filepath.Glob(filepath.Join("testdata", "filings", "*.txt"))
	if err != nil || len(excerpts) == 0 {
		t.Fatalf("no filing excerpts found: %v", err)
	}
	for _, path := range excerpts {
		rceptNo := strings.TrimSuffix(filepath.Base(path), ".txt")
		t.Run(rceptNo, func(t *testing.T) {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			row := offers[rceptNo]
			if row == nil {
				row = results[rceptNo]
			}
			if row == nil {
				t.Fatalf("no golden row for excerpt %s", rceptNo)
			}
			assertGoldenRow(t, row, parsedColumns(t, goldenInput(row, string(raw))))
		})
	}
}

func latestOfferBefore(offers goldenTable, result map[string]string) map[string]string {
	var latest map[string]string
	for _, offer := range offers {
		if offer["stock_code"] == result["stock_code"] && offer["rcept_no"] < result["rcept_no"] &&
			(latest == nil || offer["rcept_no"] > latest["rcept_no"]) {
			latest = offer
		}
	}
	return latest
}

func TestGoldenUnconditionalOffersBoughtEveryTenderedShare(t *testing.T) {
	offers := loadGoldenTable(t, "d004_offers.tsv")
	linked := 0
	for _, result := range loadGoldenTable(t, "d004_results.tsv") {
		offer := latestOfferBefore(offers, result)
		if offer == nil || offer["condition"] != string(ConditionUnconditionalFull) {
			continue
		}
		linked++
		if result["bought_shares"] != result["tendered_shares"] || result["was_cancelled"] == "true" {
			t.Errorf("%s %s is UNCONDITIONAL_FULL but result %s bought %s of %s tendered", offer["rcept_no"], offer["corp_name"], result["rcept_no"], result["bought_shares"], result["tendered_shares"])
		}
	}
	if linked < 30 {
		t.Fatalf("only %d results link to an unconditional offer", linked)
	}
}
