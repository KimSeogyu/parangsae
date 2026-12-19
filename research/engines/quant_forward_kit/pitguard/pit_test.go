package pitguard

import (
	"go/parser"
	"go/token"
	"math"
	"os"
	"strings"
	"testing"
)

func TestZeroComments(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		f, pErr := parser.ParseFile(fset, e.Name(), nil, parser.ParseComments)
		if pErr != nil {
			t.Fatalf("parse %s: %v", e.Name(), pErr)
		}
		if len(f.Comments) > 0 {
			t.Fatalf("found %d comment groups in %s", len(f.Comments), e.Name())
		}
	}
}

func TestPITRejectsFutureFilingAndComparativeRepost(t *testing.T) {
	facts := []Fact{
		{Start: "2023-01-01", End: "2023-12-31", Filed: "2024-02-20", Form: "10-K", Val: 100},
		{Start: "2023-01-01", End: "2023-12-31", Filed: "2024-08-15", Form: "10-K/A", Val: 105},
		{Start: "2023-01-01", End: "2023-12-31", Filed: "2025-02-21", Form: "10-K", Val: 120},
		{Start: "2024-01-01", End: "2024-12-31", Filed: "2025-02-21", Form: "10-K", Val: 200},
	}

	got2024 := SelectLatestPIT(facts, "2024-12-31")
	if len(got2024) != 1 {
		t.Fatalf("expected 1 period visible on 2024-12-31, got %d", len(got2024))
	}
	k2023 := PeriodKey{Start: "2023-01-01", End: "2023-12-31"}
	if got2024[k2023].Val != 105 || got2024[k2023].Filed != "2024-08-15" {
		t.Fatalf("expected 2024-08-15 amendment (105), got %+v", got2024[k2023])
	}

	got2025 := SelectLatestPIT(facts, "2025-03-01")
	if got2025[k2023].Val != 120 {
		t.Fatalf("expected 2025-02-21 comparative repost (120) on 2025-03-01, got %+v", got2025[k2023])
	}
}

func TestAdjustSharesForSplits_SNDK8x(t *testing.T) {
	preSplitShares := 142289365.0
	pricePostSplit := 25.0
	ebit := 9.335e9
	unadjustedEV := preSplitShares * pricePostSplit
	unadjustedYield := ebit / unadjustedEV
	if err := CheckYieldSanity("SNDK", unadjustedYield, 1.0); err == nil {
		t.Fatalf("expected CheckYieldSanity to reject unadjusted SNDK yield=%.4f", unadjustedYield)
	}

	splits := []SplitEvent{
		{Date: "2026-10-01", Ratio: 2.0},
		{Date: "2026-11-20", Ratio: 8.0},
		{Date: "2026-12-25", Ratio: 3.0},
	}
	adjShares, factor := AdjustSharesForSplits(preSplitShares, "2026-10-30", "2026-12-19", splits)
	if math.Abs(factor-8.0) > 1e-12 {
		t.Fatalf("expected factor 8.0, got %.6f", factor)
	}
	adjEV := adjShares * pricePostSplit
	adjYield := ebit / adjEV
	if err := CheckYieldSanity("SNDK", adjYield, 1.0); err != nil {
		t.Fatalf("expected adjusted SNDK yield=%.4f to pass: %v", adjYield, err)
	}
}
