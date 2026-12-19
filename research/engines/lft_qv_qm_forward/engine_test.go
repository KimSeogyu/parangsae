package lftqvqm

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"go/parser"
	"go/token"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestZeroComments(t *testing.T) {
	root, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	fset := token.NewFileSet()
	checked := 0
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		file, parseErr := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if parseErr != nil {
			return parseErr
		}
		checked++
		if len(file.Comments) > 0 {
			t.Errorf("file %s contains %d comment groups; must be 0", path, len(file.Comments))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk failed: %v", err)
	}
	if checked < 6 {
		t.Fatalf("expected >= 6 go files checked, got %d", checked)
	}
}

func TestPITSelectionRejectsFutureFilingsAndComparativeReposts(t *testing.T) {
	facts := CompanyFacts{
		EntityName: "Test Energy Corp",
		Facts: map[string]map[string]ConceptData{
			"us-gaap": {
				"OperatingIncomeLoss": {
					Units: map[string][]FactEntry{
						"USD": {
							{Start: "2025-10-01", End: "2025-12-31", Val: 100, Form: "10-K", Filed: "2026-02-20", Accn: "0001"},
							{Start: "2025-10-01", End: "2025-12-31", Val: 999, Form: "10-K", Filed: "2027-02-20", Accn: "0005"},
							{Start: "2026-01-01", End: "2026-03-31", Val: 110, Form: "10-Q", Filed: "2026-05-01", Accn: "0002"},
							{Start: "2026-01-01", End: "2026-03-31", Val: 115, Form: "10-Q/A", Filed: "2026-06-01", Accn: "0002A"},
							{Start: "2026-04-01", End: "2026-06-30", Val: 120, Form: "10-Q", Filed: "2026-08-01", Accn: "0003"},
							{Start: "2026-07-01", End: "2026-09-30", Val: 130, Form: "10-Q", Filed: "2026-11-01", Accn: "0004"},
							{Start: "2026-10-01", End: "2026-12-31", Val: 5000, Form: "10-K", Filed: "2027-02-15", Accn: "0006"},
						},
					},
				},
				"Assets": {
					Units: map[string][]FactEntry{
						"USD": {
							{End: "2026-09-30", Val: 1000, Form: "10-Q", Filed: "2026-11-01", Accn: "0004"},
							{End: "2026-09-30", Val: 9000, Form: "10-K", Filed: "2027-02-15", Accn: "0006"},
						},
					},
				},
				"Revenues": {
					Units: map[string][]FactEntry{
						"USD": {
							{Start: "2025-10-01", End: "2026-09-30", Val: 2000, Form: "10-K", Filed: "2026-11-01", Accn: "0004"},
						},
					},
				},
				"CostOfGoodsAndServiceExcludingDepreciationDepletionAndAmortization": {
					Units: map[string][]FactEntry{
						"USD": {
							{Start: "2025-10-01", End: "2026-09-30", Val: 1100, Form: "10-K", Filed: "2026-11-01", Accn: "0004"},
						},
					},
				},
				"DepreciationDepletionAndAmortization": {
					Units: map[string][]FactEntry{
						"USD": {
							{Start: "2025-10-01", End: "2026-09-30", Val: 300, Form: "10-K", Filed: "2026-11-01", Accn: "0004"},
						},
					},
				},
				"NetCashProvidedByUsedInOperatingActivities": {
					Units: map[string][]FactEntry{
						"USD": {
							{Start: "2025-10-01", End: "2026-09-30", Val: 500, Form: "10-K", Filed: "2026-11-01", Accn: "0004"},
						},
					},
				},
			},
			"dei": {
				"EntityCommonStockSharesOutstanding": {
					Units: map[string][]FactEntry{
						"shares": {
							{End: "2026-10-25", Val: 50, Form: "10-Q", Filed: "2026-11-01", Accn: "0004"},
						},
					},
				},
			},
		},
	}

	c := Constituent{Symbol: "XOMTEST", Security: "Test Energy", GICSSector: "Energy", CIK: "0000034088"}
	fund := ExtractPITFundamental(facts, c, "2026-12-19", true)

	if !fund.EBITValid || math.Abs(fund.EBIT-465.0) > 1e-9 {
		t.Fatalf("expected PIT TTM_4Q EBIT=465 (100+115+120+130), got valid=%v val=%.2f mode=%s", fund.EBITValid, fund.EBIT, fund.EBITFlowMode)
	}
	if fund.EBITFlowMode != "TTM_4Q" {
		t.Fatalf("expected TTM_4Q, got %s", fund.EBITFlowMode)
	}
	if !fund.AssetsValid || math.Abs(fund.Assets-1000.0) > 1e-9 {
		t.Fatalf("expected PIT Assets=1000, got %.2f", fund.Assets)
	}
	if !fund.GrossProfitValid || math.Abs(fund.GrossProfit-600.0) > 1e-9 {
		t.Fatalf("expected Energy GP=600 (2000-(1100+300)), got valid=%v val=%.2f", fund.GrossProfitValid, fund.GrossProfit)
	}
	if fund.LatestFilingDate != "2026-11-01" {
		t.Fatalf("future filing leaked into LatestFilingDate: %s", fund.LatestFilingDate)
	}

	factsBridge := CompanyFacts{
		Facts: map[string]map[string]ConceptData{
			"us-gaap": {
				"OperatingIncomeLoss": {
					Units: map[string][]FactEntry{
						"USD": {
							{Start: "2025-01-01", End: "2025-12-31", Val: 400, Form: "10-K", Filed: "2026-02-15"},
							{Start: "2025-01-01", End: "2025-06-30", Val: 180, Form: "10-Q", Filed: "2025-08-01"},
							{Start: "2026-01-01", End: "2026-06-30", Val: 240, Form: "10-Q", Filed: "2026-08-01"},
						},
					},
				},
			},
		},
	}
	fb := ExtractPITFundamental(factsBridge, c, "2026-12-19", false)
	if !fb.EBITValid || math.Abs(fb.EBIT-460.0) > 1e-9 || fb.EBITFlowMode != "TTM_YTD_BRIDGE" {
		t.Fatalf("expected TTM_YTD_BRIDGE EBIT=460 (240+400-180), got valid=%v val=%.2f mode=%s", fb.EBITValid, fb.EBIT, fb.EBITFlowMode)
	}
}

func makeSyntheticBars(startDate string, n int, stepFn func(i int) float64, vol float64) []DailyBar {
	t0, _ := time.Parse("2006-01-02", startDate)
	bars := make([]DailyBar, 0, n)
	price := 100.0
	cur := t0
	for len(bars) < n {
		if IsNYSETradingDay(cur) {
			i := len(bars)
			if i > 0 {
				price *= 1.0 + stepFn(i)
			}
			bars = append(bars, DailyBar{
				Date:     cur.Format("2006-01-02"),
				Open:     price,
				High:     price * 1.01,
				Low:      price * 0.99,
				Close:    price,
				AdjClose: price,
				Volume:   vol,
			})
		}
		cur = cur.AddDate(0, 0, 1)
	}
	return bars
}

func TestFIPAndIdioVolMath(t *testing.T) {
	smoothUp := makeSyntheticBars("2025-06-01", 260, func(i int) float64 {
		return 0.002
	}, 1_000_000)
	retSmooth, fipSmooth, ok := ComputeRet12_1AndFIP(smoothUp)
	if !ok {
		t.Fatalf("expected ok for smooth up")
	}
	if retSmooth <= 0 {
		t.Fatalf("expected positive ret12_1, got %.6f", retSmooth)
	}
	if math.Abs(fipSmooth-(-1.0)) > 1e-9 {
		t.Fatalf("expected FIP=-1.0 for 100%% positive days, got %.6f", fipSmooth)
	}

	choppyUp := makeSyntheticBars("2025-06-01", 260, func(i int) float64 {
		if i%2 == 0 {
			return 0.015
		}
		return -0.005
	}, 1_000_000)
	retChoppy, fipChoppy, ok := ComputeRet12_1AndFIP(choppyUp)
	if !ok {
		t.Fatalf("expected ok for choppy up")
	}
	if retChoppy <= 0 {
		t.Fatalf("expected positive choppy ret, got %.6f", retChoppy)
	}
	if fipSmooth >= fipChoppy {
		t.Fatalf("expected smooth FIP (%.4f) < choppy FIP (%.4f)", fipSmooth, fipChoppy)
	}

	smoothDown := makeSyntheticBars("2025-06-01", 260, func(i int) float64 {
		return -0.002
	}, 1_000_000)
	retDown, fipDown, ok := ComputeRet12_1AndFIP(smoothDown)
	if !ok || retDown >= 0 || math.Abs(fipDown-(-1.0)) > 1e-9 {
		t.Fatalf("expected smooth downtrend FIP=-1.0, got ret=%.4f fip=%.4f ok=%v", retDown, fipDown, ok)
	}

	spy := makeSyntheticBars("2026-06-01", 100, func(i int) float64 {
		if i%3 == 0 {
			return 0.01
		}
		if i%3 == 1 {
			return -0.005
		}
		return 0.002
	}, 5_000_000)
	zeroIdio := makeSyntheticBars("2026-06-01", 100, func(i int) float64 {
		r := 0.002
		if i%3 == 0 {
			r = 0.01
		} else if i%3 == 1 {
			r = -0.005
		}
		return 1.5 * r
	}, 1_000_000)
	volZero, beta, ok := ComputeIdioVol60d(zeroIdio, spy, 0.10, 0.60)
	if !ok {
		t.Fatalf("expected idio vol ok")
	}
	if math.Abs(beta-1.5) > 1e-6 {
		t.Fatalf("expected beta=1.5, got %.6f", beta)
	}
	if math.Abs(volZero-0.10) > 1e-9 {
		t.Fatalf("expected clamped floor vol=0.10, got %.6f", volZero)
	}

	wildStock := makeSyntheticBars("2026-06-01", 100, func(i int) float64 {
		if i%2 == 0 {
			return 0.08
		}
		return -0.07
	}, 1_000_000)
	volWild, _, ok := ComputeIdioVol60d(wildStock, spy, 0.10, 0.60)
	if !ok || math.Abs(volWild-0.60) > 1e-9 {
		t.Fatalf("expected clamped cap vol=0.60, got %.6f ok=%v", volWild, ok)
	}
}

func TestSmartQuarterlySchedule(t *testing.T) {
	mustTrue := []string{
		"2024-02-29",
		"2025-02-28",
		"2026-02-27",
		"2026-05-29",
		"2026-08-31",
		"2026-11-30",
	}
	for _, d := range mustTrue {
		if !IsSmartQuarterlyMonthEnd(d) {
			t.Errorf("expected %s to be smart quarterly month end", d)
		}
	}

	mustFalse := []string{
		"2026-01-30",
		"2026-03-31",
		"2026-04-30",
		"2026-06-30",
		"2026-12-31",
		"2026-02-28",
		"2026-05-28",
		"2026-08-28",
		"2026-11-27",
	}
	for _, d := range mustFalse {
		if IsSmartQuarterlyMonthEnd(d) {
			t.Errorf("expected %s NOT to be smart quarterly month end", d)
		}
	}

	specialClosed := []string{"2018-12-05", "2025-01-09", "2022-06-20"}
	for _, d := range specialClosed {
		tm, _ := time.Parse("2006-01-02", d)
		if IsNYSETradingDay(tm) {
			t.Errorf("expected %s to be NYSE holiday/closure", d)
		}
	}
	tm2021, _ := time.Parse("2006-01-02", "2021-06-18")
	if !IsNYSETradingDay(tm2021) {
		t.Errorf("expected 2021-06-18 (pre-Juneteenth NYSE adoption) to be trading day")
	}
}

type syntheticProvider struct {
	bars map[string][]DailyBar
}

func (p *syntheticProvider) FetchDailyBars(symbol, startDate, endDate string) ([]DailyBar, error) {
	b, ok := p.bars[symbol]
	if !ok {
		return nil, os.ErrNotExist
	}
	return filterBarsByDate(b, startDate, endDate), nil
}

func TestForwardLiveDay1PlusMTMAndIdempotency(t *testing.T) {
	tmpDir := t.TempDir()
	modDir, _ := os.Getwd()
	ledgerPath := filepath.Join(tmpDir, "forward_ledger.jsonl")

	day0 := LiveAllocationSnapshot{
		AsOfDate:           "2026-12-18",
		LastMarketBarDate:  "2026-12-18",
		Mode:               StrategyModeID,
		ModeExecuted:       "REBALANCE",
		ForwardPaperDay:    0,
		RebalancedToday:    true,
		LastRebalanceDate:  "2026-12-18",
		LastRebalanceMonth: "2026-12",
		EquityIdio10bp:     1.0,
		EquityIdio20bp:     1.0,
		EquityEW10bp:       1.0,
		EquityEW20bp:       1.0,
		EquitySMA12M20bp:   1.0,
		SPYEquity:          1.0,
		RFEquity:           1.0,
		IdioVolWeights:     map[string]float64{"AAA": 0.6, "BBB": 0.4},
		EWWeights:          map[string]float64{"AAA": 0.5, "BBB": 0.5},
		SMA12MWeights:      map[string]float64{"AAA": 0.6, "BBB": 0.4},
		SumWeightsIdio:     1.0,
		SumWeightsEW:       1.0,
		SumWeightsSMA12M:   1.0,
		SPYAboveSMA252:     true,
		AuditStats:         AuditStats{RFAnnual: 0.04},
	}

	appended, err := AppendForwardLedgerIdempotent(ledgerPath, &day0)
	if err != nil || !appended {
		t.Fatalf("append day0 failed: appended=%v err=%v", appended, err)
	}
	snapPath := snapshotFilePath(tmpDir, day0.AsOfDate)
	if err := writeSnapshotIfNeeded(snapPath, day0, appended); err != nil {
		t.Fatalf("write snap0: %v", err)
	}
	rawLedgerBefore, _ := os.ReadFile(ledgerPath)
	hashLedgerBefore := sha256.Sum256(rawLedgerBefore)
	rawSnapBefore, _ := os.ReadFile(snapPath)

	dup := day0
	dup.EquityIdio10bp = 9.99
	appendedDup, err := AppendForwardLedgerIdempotent(ledgerPath, &dup)
	if err != nil || appendedDup {
		t.Fatalf("expected idempotent duplicate rejection, got appended=%v err=%v", appendedDup, err)
	}
	if dup.EquityIdio10bp != 1.0 {
		t.Fatalf("expected dup struct overwritten with existing ledger row, got %.2f", dup.EquityIdio10bp)
	}
	if err := writeSnapshotIfNeeded(snapPath, dup, appendedDup); err != nil {
		t.Fatalf("write snap dup: %v", err)
	}
	rawLedgerAfter, _ := os.ReadFile(ledgerPath)
	if sha256.Sum256(rawLedgerAfter) != hashLedgerBefore {
		t.Fatalf("ledger hash mutated on idempotent rerun")
	}
	rawSnapAfter, _ := os.ReadFile(snapPath)
	if string(rawSnapAfter) != string(rawSnapBefore) {
		t.Fatalf("snapshot overwritten on !appended")
	}

	spyUp := makeSyntheticBars("2025-11-01", 280, func(i int) float64 { return 0.001 }, 1_000_000)
	lastSPYDate := spyUp[len(spyUp)-1].Date
	prevSPYDate := spyUp[len(spyUp)-2].Date
	day0.LastMarketBarDate = prevSPYDate

	prov := &syntheticProvider{
		bars: map[string][]DailyBar{
			"SPY": spyUp,
			"^IRX": {
				{Date: prevSPYDate, Close: 4.0, AdjClose: 4.0},
				{Date: lastSPYDate, Close: 4.0, AdjClose: 4.0},
			},
			"AAA": {
				{Date: prevSPYDate, Close: 100.0, AdjClose: 100.0},
				{Date: lastSPYDate, Close: 102.0, AdjClose: 102.0},
			},
			"BBB": {
				{Date: prevSPYDate, Close: 100.0, AdjClose: 100.0},
				{Date: lastSPYDate, Close: 99.0, AdjClose: 99.0},
			},
		},
	}

	sameDayPrior := day0
	sameDayPrior.LastMarketBarDate = lastSPYDate
	mtmSame, err := RunMTMUpdateFromProvider(prov, sameDayPrior, lastSPYDate, modDir)
	if err != nil {
		t.Fatalf("mtm same day: %v", err)
	}
	if mtmSame.EquityIdio10bp != 1.0 || mtmSame.TurnoverIdio != 0.0 || mtmSame.TurnoverSMA12M != 0.0 {
		t.Fatalf("expected 0 return and 0 turnover on same market bar date, got eq=%.8f to=%.8f", mtmSame.EquityIdio10bp, mtmSame.TurnoverIdio)
	}

	mtmNext, err := RunMTMUpdateFromProvider(prov, day0, lastSPYDate, modDir)
	if err != nil {
		t.Fatalf("mtm next day: %v", err)
	}
	expIdio := 1.0 + (0.6*0.02 + 0.4*(-0.01))
	expEW := 1.0 + (0.5*0.02 + 0.5*(-0.01))
	if math.Abs(mtmNext.EquityIdio10bp-expIdio) > 1e-12 {
		t.Fatalf("expected idio eq %.12f, got %.12f", expIdio, mtmNext.EquityIdio10bp)
	}
	if math.Abs(mtmNext.EquityEW20bp-expEW) > 1e-12 {
		t.Fatalf("expected ew eq %.12f, got %.12f", expEW, mtmNext.EquityEW20bp)
	}
	if mtmNext.MaxConserveErr > 1e-12 {
		t.Fatalf("conservation error exceeded 1e-12: %.3e", mtmNext.MaxConserveErr)
	}

	spyDown := makeSyntheticBars("2025-11-01", 280, func(i int) float64 { return -0.001 }, 1_000_000)
	provDown := &syntheticProvider{
		bars: map[string][]DailyBar{
			"SPY":  spyDown,
			"^IRX": prov.bars["^IRX"],
			"AAA":  prov.bars["AAA"],
			"BBB":  prov.bars["BBB"],
		},
	}
	mtmSwitch, err := RunMTMUpdateFromProvider(provDown, day0, spyDown[len(spyDown)-1].Date, modDir)
	if err != nil {
		t.Fatalf("mtm switch: %v", err)
	}
	if mtmSwitch.SPYAboveSMA252 || len(mtmSwitch.SMA12MWeights) != 0 {
		t.Fatalf("expected SMA12M to switch to cash when SPY < SMA252")
	}
	if math.Abs(mtmSwitch.TurnoverSMA12M-1.0) > 1e-12 {
		t.Fatalf("expected SMA12M turnover=1.0 on full exit to cash, got %.12f", mtmSwitch.TurnoverSMA12M)
	}
	expSwitch := expIdio * (1.0 - 20.0/10000.0)
	if math.Abs(mtmSwitch.EquitySMA12M20bp-expSwitch) > 1e-12 {
		t.Fatalf("expected SMA12M switch eq %.12f, got %.12f", expSwitch, mtmSwitch.EquitySMA12M20bp)
	}

	rows, err := ReadForwardLedger(ledgerPath)
	if err != nil || len(rows) != 1 {
		t.Fatalf("expected 1 ledger row, got %d err=%v", len(rows), err)
	}
	rawCheck, _ := json.Marshal(mtmSwitch)
	if len(rawCheck) == 0 || hex.EncodeToString(hashLedgerBefore[:]) == "" {
		t.Fatalf("unexpected serialization failure")
	}
}

func TestLocalCSVPriceProvider(t *testing.T) {
	dir := t.TempDir()
	csvBody := strings.Join([]string{
		"date,open,high,low,close,adj_close,volume",
		"2026-12-03,102,103,101,102.5,102.5,1000000",
		"2026-12-01,100,101,99,100.5,100.0,900000",
		"2026-12-02,101,102,100,101.5,101.5,1100000",
		"2026-12-02,101,102,100,101.9,101.9,1200000",
	}, "\n")
	if err := os.WriteFile(filepath.Join(dir, "BRK-B.csv"), []byte(csvBody), 0o644); err != nil {
		t.Fatalf("write csv: %v", err)
	}
	prov := NewLocalCSVPriceProvider(dir)
	bars, err := prov.FetchDailyBars("BRK.B", "2026-12-01", "2026-12-02")
	if err != nil {
		t.Fatalf("fetch local csv: %v", err)
	}
	if len(bars) != 2 {
		t.Fatalf("expected 2 filtered deduplicated bars, got %d", len(bars))
	}
	if bars[0].Date != "2026-12-01" || bars[1].Date != "2026-12-02" || bars[1].Close != 101.9 {
		t.Fatalf("unexpected bars: %+v", bars)
	}
}

func TestIterativeCapRenormalization(t *testing.T) {
	raw := map[string]float64{
		"A": 0.40,
		"B": 0.25,
	}
	for i := 0; i < 20; i++ {
		raw[string(rune('C'+i))] = 0.0175
	}
	capped := CapAndRenormalize(raw, 0.06)
	sum := 0.0
	maxW := 0.0
	for _, w := range capped {
		sum += w
		if w > maxW {
			maxW = w
		}
	}
	if maxW > 0.06+1e-12 {
		t.Fatalf("expected max weight <= 0.06, got %.12f", maxW)
	}
	if math.Abs(sum-1.0) > 1e-12 {
		t.Fatalf("expected sum(w)=1.0, got %.12f", sum)
	}
	if math.Abs(capped["A"]-0.06) > 1e-12 || math.Abs(capped["B"]-0.06) > 1e-12 {
		t.Fatalf("expected A and B pinned at 0.06, got A=%.8f B=%.8f", capped["A"], capped["B"])
	}
}

func TestPostSharesSplitAdjustment(t *testing.T) {
	f := PITFundamental{
		Symbol:      "SNDK",
		Shares:      142289365,
		SharesValid: true,
		SharesEnd:   "2026-10-26",
	}
	splits := []SplitEvent{
		{Date: "2025-05-01", Numerator: 2, Denominator: 1},
		{Date: "2026-11-20", Numerator: 8, Denominator: 1},
		{Date: "2026-12-25", Numerator: 3, Denominator: 1},
	}
	adj, factor := AdjustSharesForSplits(f, splits, "2026-12-19")
	if math.Abs(factor-8.0) > 1e-9 {
		t.Fatalf("expected factor=8.0, got %.6f", factor)
	}
	expected := 142289365.0 * 8.0
	if math.Abs(adj.Shares-expected) > 1e-3 {
		t.Fatalf("expected shares=%.0f, got %.0f", expected, adj.Shares)
	}
}
