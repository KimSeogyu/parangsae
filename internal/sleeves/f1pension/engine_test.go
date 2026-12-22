package f1pension

import (
	"encoding/csv"
	"encoding/json"
	"go/parser"
	"go/token"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

var (
	devCacheDir        = filepath.Join("..", "..", "..", "data", "mft_etf_qp", "dev_cache")
	mftFlowResultsPath = filepath.Join("..", "..", "..", "data", "mft_mech_flow", "mft_flow_results.json")
)

func requireDevCache(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Stat(p); err != nil {
		t.Skipf("local dev cache not present: %s", p)
	}
}

func loadDevMarketSeries(t *testing.T) *MarketSeries {
	t.Helper()
	requireDevCache(t, devCacheDir)
	rawBars := make(map[string][]Bar, len(TradeSymbols))
	for _, s := range TradeSymbols {
		bars, err := ReadBarsCSV(filepath.Join(devCacheDir, s+".csv"))
		if err != nil {
			t.Fatalf("read %s: %v", s, err)
		}
		rawBars[s] = bars
	}
	ms, err := AlignMarketSeries(rawBars, nil)
	if err != nil {
		t.Fatalf("align dev series: %v", err)
	}
	f, err := os.Open(filepath.Join(devCacheDir, "rf_bis_us.csv"))
	if err != nil {
		t.Fatalf("open rf_bis_us.csv: %v", err)
	}
	defer func() { _ = f.Close() }()
	r := csv.NewReader(f)
	recs, err := r.ReadAll()
	if err != nil {
		t.Fatalf("read rf_bis_us.csv: %v", err)
	}
	rfMap := make(map[string]float64, len(recs)-1)
	for i := 1; i < len(recs); i++ {
		v, err := strconv.ParseFloat(recs[i][1], 64)
		if err != nil {
			t.Fatalf("parse rf row %d: %v", i, err)
		}
		rfMap[recs[i][0]] = v
	}
	for i, d := range ms.Dates {
		v, ok := rfMap[d]
		if !ok {
			t.Fatalf("missing rf date %s", d)
		}
		ms.RfDaily[i] = v / TradingDaysYear
	}
	return ms
}

func TestZeroComments(t *testing.T) {
	fset := token.NewFileSet()
	checked := 0
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		parsed, pErr := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if pErr != nil {
			return pErr
		}
		checked++
		if len(parsed.Comments) > 0 {
			t.Errorf("%s contains %d comment groups", path, len(parsed.Comments))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk module: %v", err)
	}
	if checked < 6 {
		t.Fatalf("expected at least 6 go files checked, got %d", checked)
	}
}

func TestNYSECalendar_2014_2030(t *testing.T) {
	requireDevCache(t, filepath.Join(devCacheDir, "SPY.csv"))
	bars, err := ReadBarsCSV(filepath.Join(devCacheDir, "SPY.csv"))
	if err != nil {
		t.Fatalf("read SPY.csv: %v", err)
	}
	calDays, err := ListNYSETradingDays("2014-01-01", "2024-12-31")
	if err != nil {
		t.Fatalf("ListNYSETradingDays: %v", err)
	}
	if len(calDays) != len(bars) {
		calSet := make(map[string]bool, len(calDays))
		for _, d := range calDays {
			calSet[d] = true
		}
		spySet := make(map[string]bool, len(bars))
		for _, b := range bars {
			spySet[b.Date] = true
		}
		var extra, missing []string
		for _, d := range calDays {
			if !spySet[d] {
				extra = append(extra, d)
			}
		}
		for _, b := range bars {
			if !calSet[b.Date] {
				missing = append(missing, b.Date)
			}
		}
		t.Fatalf("2014..2024 trading day mismatch: cal=%d spy=%d extra=%v missing=%v", len(calDays), len(bars), extra, missing)
	}
	for i := range bars {
		if calDays[i] != bars[i].Date {
			t.Fatalf("mismatch at %d: cal=%s spy=%s", i, calDays[i], bars[i].Date)
		}
	}

	checks := []struct {
		date string
		open bool
	}{
		{"2018-12-05", false},
		{"2021-06-18", true},
		{"2021-12-31", true},
		{"2022-06-20", false},
		{"2023-01-02", false},
		{"2025-01-09", false},
		{"2026-12-18", true},
		{"2026-12-21", true},
		{"2026-12-24", true},
		{"2026-12-25", false},
		{"2026-12-31", true},
		{"2027-01-01", false},
		{"2027-01-04", true},
		{"2027-01-18", false},
		{"2027-02-15", false},
		{"2027-03-26", false},
		{"2027-03-29", true},
		{"2027-05-31", false},
		{"2027-06-18", false},
		{"2027-07-05", false},
		{"2027-12-24", false},
	}
	for _, tc := range checks {
		got, err := IsNYSETradingDate(tc.date)
		if err != nil {
			t.Fatalf("IsNYSETradingDate(%s): %v", tc.date, err)
		}
		if got != tc.open {
			t.Errorf("date %s: got open=%v want %v", tc.date, got, tc.open)
		}
	}

	next, err := NextNYSETradingDay("2026-12-18")
	if err != nil || next != "2026-12-21" {
		t.Fatalf("NextNYSETradingDay(2026-12-18)=%q err=%v", next, err)
	}
	nextNY, err := NextNYSETradingDay("2026-12-31")
	if err != nil || nextNY != "2027-01-04" {
		t.Fatalf("NextNYSETradingDay(2026-12-31)=%q err=%v", nextNY, err)
	}
	tdEnd, err := TDToMonthEnd("2026-12-24")
	if err != nil || tdEnd != 4 {
		t.Fatalf("TDToMonthEnd(2026-12-24)=%d err=%v (want 4: 28,29,30,31)", tdEnd, err)
	}
	tdStart, err := TDFromMonthStart("2027-01-04")
	if err != nil || tdStart != 1 {
		t.Fatalf("TDFromMonthStart(2027-01-04)=%d err=%v", tdStart, err)
	}
	prevEnd, err := PrevMonthEndTradingDay("2027-01-04")
	if err != nil || prevEnd != "2026-12-31" {
		t.Fatalf("PrevMonthEndTradingDay(2027-01-04)=%q err=%v", prevEnd, err)
	}
}

func TestNoLookahead_FutureMutation(t *testing.T) {
	ms := loadDevMarketSeries(t)
	mut := CloneMarketSeries(ms)
	cutoff := "2021-12-31"
	cutoffIdx := -1
	for i, d := range mut.Dates {
		if d <= cutoff {
			cutoffIdx = i
			continue
		}
		m := 1.0 + 0.35*math.Sin(float64(i)*0.21)
		for s := range mut.Symbols {
			mut.AdjOpen[s][i] *= m
			mut.AdjClose[s][i] *= m * 1.07
		}
	}
	if cutoffIdx < 100 {
		t.Fatalf("invalid cutoffIdx %d", cutoffIdx)
	}

	for i := 0; i <= cutoffIdx; i++ {
		sBase, err := EvaluateF1AtClose(ms, i)
		if err != nil {
			t.Fatalf("base eval %d: %v", i, err)
		}
		sMut, err := EvaluateF1AtClose(mut, i)
		if err != nil {
			t.Fatalf("mut eval %d: %v", i, err)
		}
		if sBase.Triggered != sMut.Triggered || sBase.ActiveWindow != sMut.ActiveWindow {
			t.Fatalf("flag lookahead on %s", ms.Dates[i])
		}
		if sBase.MTDSpread != sMut.MTDSpread || sBase.Sigma20d != sMut.Sigma20d {
			t.Fatalf("stat lookahead on %s", ms.Dates[i])
		}
		for _, sym := range TradeSymbols {
			if sBase.TargetWeights[sym] != sMut.TargetWeights[sym] {
				t.Fatalf("weight lookahead on %s %s: %.16f != %.16f", ms.Dates[i], sym, sBase.TargetWeights[sym], sMut.TargetWeights[sym])
			}
		}
	}
}

type refMFTReport struct {
	CostTiers map[string]map[string]struct {
		FinalEquity   float64            `json:"final_equity"`
		TurnoverPerYr float64            `json:"turnover_per_yr"`
		ActiveDaysPct float64            `json:"active_days_pct"`
		YearlyReturns map[string]float64 `json:"yearly_returns"`
	} `json:"cost_tiers"`
}

func TestF1SignalMatchesMFTMechFlow(t *testing.T) {
	ms := loadDevMarketSeries(t)
	requireDevCache(t, mftFlowResultsPath)
	raw, err := os.ReadFile(mftFlowResultsPath)
	if err != nil {
		t.Fatalf("read mft_flow_results.json: %v", err)
	}
	var ref refMFTReport
	if err := json.Unmarshal(raw, &ref); err != nil {
		t.Fatalf("unmarshal ref report: %v", err)
	}

	n := len(ms.Dates)
	devStart := -1
	devEnd := -1
	for i, d := range ms.Dates {
		if d == "2015-01-02" {
			devStart = i
		}
		if d == "2024-12-31" {
			devEnd = i
		}
	}
	if devStart < 1 || devEnd-devStart+1 != 2516 {
		t.Fatalf("unexpected dev range: start=%d end=%d", devStart, devEnd)
	}

	sigs := make([]map[string]float64, n)
	for i := 0; i < n; i++ {
		st, sErr := EvaluateF1AtClose(ms, i)
		if sErr != nil {
			t.Fatalf("EvaluateF1AtClose(%d): %v", i, sErr)
		}
		sigs[i] = st.TargetWeights
	}

	tiers := []struct {
		name string
		bps  float64
	}{
		{"IBKR_4BP", 4.0},
		{"HYBRID_10BP", 10.0},
		{"STRESS_20BP", 20.0},
	}
	for _, tier := range tiers {
		book := zeroBook()
		var pending map[string]float64
		devEq := 1.0
		sumTO := 0.0
		activeDays := 0
		yearlyEq := make(map[string]float64)

		for i := 0; i < n; i++ {
			prevEq := book.Equity
			to, maxErr, stepErr := stepBookBar(&book, bookStepSpec{ms: ms, t: i, pendingWeights: pending, costBpsRT: tier.bps})
			if stepErr != nil {
				t.Fatalf("%s step %d: %v", tier.name, i, stepErr)
			}
			if maxErr > 1e-12 {
				t.Fatalf("%s conserve err %.3e > 1e-12 on %s", tier.name, maxErr, ms.Dates[i])
			}
			if i >= devStart && i <= devEnd {
				r := book.Equity/prevEq - 1.0
				devEq *= 1.0 + r
				sumTO += to
				gross := 0.0
				for _, s := range TradeSymbols {
					idx := ms.SymIndex[s]
					gross += math.Abs(book.Shares[s] * ms.AdjOpen[idx][i])
				}
				if gross/prevEq > 1e-6 {
					activeDays++
				}
				yr := ms.Dates[i][:4]
				if _, ok := yearlyEq[yr]; !ok {
					yearlyEq[yr] = 1.0
				}
				yearlyEq[yr] *= 1.0 + r
			}
			pending = sigs[i]
		}

		want := ref.CostTiers[tier.name]["F1_PENSION_MONTH_END_REBAL"]
		if math.Abs(devEq-want.FinalEquity) > 1e-12 {
			t.Fatalf("%s final_equity mismatch: got=%.15f want=%.15f diff=%.3e", tier.name, devEq, want.FinalEquity, math.Abs(devEq-want.FinalEquity))
		}
		gotTO := sumTO * (TradingDaysYear / 2516.0)
		if math.Abs(gotTO-want.TurnoverPerYr) > 1e-12 {
			t.Fatalf("%s turnover_per_yr mismatch: got=%.15f want=%.15f", tier.name, gotTO, want.TurnoverPerYr)
		}
		gotActive := 100.0 * float64(activeDays) / 2516.0
		if math.Abs(gotActive-want.ActiveDaysPct) > 1e-12 {
			t.Fatalf("%s active_days_pct mismatch: got=%.12f want=%.12f", tier.name, gotActive, want.ActiveDaysPct)
		}
		for yr, wRet := range want.YearlyReturns {
			gRet := yearlyEq[yr] - 1.0
			if math.Abs(gRet-wRet) > 1e-12 {
				t.Fatalf("%s year %s mismatch: got=%.15f want=%.15f", tier.name, yr, gRet, wRet)
			}
		}
	}
}

func makeSyntheticSeries(dates []string, spyClose []float64, tltClose []float64, irxPct float64) *MarketSeries {
	syms := make([]string, len(TradeSymbols))
	copy(syms, TradeSymbols)
	symIdx := make(map[string]int, len(syms))
	n := len(dates)
	adjOpen := make([][]float64, len(syms))
	adjClose := make([][]float64, len(syms))
	for i, s := range syms {
		symIdx[s] = i
		adjOpen[i] = make([]float64, n)
		adjClose[i] = make([]float64, n)
		for t := 0; t < n; t++ {
			px := 100.0
			switch s {
			case "SPY", "QQQ", "IWM", "MDY":
				px = spyClose[t]
			case "TLT", "IEF":
				px = tltClose[t]
			}
			adjOpen[i][t] = px * 0.998
			adjClose[i][t] = px
		}
	}
	irx := make([]float64, n)
	rf := make([]float64, n)
	for t := 0; t < n; t++ {
		irx[t] = irxPct
		rf[t] = IRXPctToDailyRf(irxPct)
	}
	return &MarketSeries{
		Dates:    dates,
		Symbols:  syms,
		SymIndex: symIdx,
		AdjOpen:  adjOpen,
		AdjClose: adjClose,
		IRXPct:   irx,
		RfDaily:  rf,
	}
}

func TestForwardLiveDay1PlusPersistence(t *testing.T) {
	dates, err := ListNYSETradingDays("2026-10-01", "2026-12-31")
	if err != nil {
		t.Fatalf("ListNYSETradingDays: %v", err)
	}
	spyC := make([]float64, len(dates))
	tltC := make([]float64, len(dates))
	for i, d := range dates {
		spyC[i] = 500.0 + 0.1*float64(i%5)
		tltC[i] = 100.0 + 0.05*float64(i%4)
		if d >= "2026-12-01" {
			spyC[i] = 500.0 * math.Pow(1.008, float64(i-40))
			tltC[i] = 100.0 * math.Pow(0.996, float64(i-40))
		}
	}
	msFull := makeSyntheticSeries(dates, spyC, tltC, 4.0)

	sliceTo := func(cutoff string) *MarketSeries {
		end := -1
		for i, d := range msFull.Dates {
			if d <= cutoff {
				end = i + 1
			}
		}
		adjO := make([][]float64, len(msFull.Symbols))
		adjC := make([][]float64, len(msFull.Symbols))
		for s := range msFull.Symbols {
			adjO[s] = append([]float64(nil), msFull.AdjOpen[s][:end]...)
			adjC[s] = append([]float64(nil), msFull.AdjClose[s][:end]...)
		}
		return &MarketSeries{
			Dates:    append([]string(nil), msFull.Dates[:end]...),
			Symbols:  append([]string(nil), msFull.Symbols...),
			SymIndex: msFull.SymIndex,
			AdjOpen:  adjO,
			AdjClose: adjC,
			IRXPct:   append([]float64(nil), msFull.IRXPct[:end]...),
			RfDaily:  append([]float64(nil), msFull.RfDaily[:end]...),
		}
	}

	outDir := t.TempDir()
	modDir := "."

	r0, app0, err := RunForwardLiveFromMarket(ForwardRunInput{Series: sliceTo("2026-12-24"), OutDir: outDir, ModuleDir: modDir, AsOfDate: "2026-12-24", AsOfUTC: time.Date(2026, 12, 24, 22, 0, 0, 0, time.UTC)})
	if err != nil || !app0 || r0.ForwardPaperDay != 0 {
		t.Fatalf("day 0 failed: app=%v day=%d err=%v", app0, r0.ForwardPaperDay, err)
	}
	if !r0.ActiveWindow || !r0.Triggered || r0.GrossExposure != 1.0 {
		t.Fatalf("expected active triggered Q4 Day-0 signal: active=%v trig=%v gross=%.4f", r0.ActiveWindow, r0.Triggered, r0.GrossExposure)
	}
	if r0.Equity4bp != 1.0 || r0.Equity10bp != 1.0 || r0.Equity20bp != 1.0 || r0.Turnover != 0.0 {
		t.Fatalf("day 0 must start at 1.0 equity with 0 turnover")
	}

	rSame, appSame, err := RunForwardLiveFromMarket(ForwardRunInput{Series: sliceTo("2026-12-24"), OutDir: outDir, ModuleDir: modDir, AsOfDate: "2026-12-25", AsOfUTC: time.Date(2026, 12, 25, 22, 0, 0, 0, time.UTC)})
	if err != nil || !appSame || rSame.ForwardPaperDay != 1 {
		t.Fatalf("same-bar holiday run failed: app=%v day=%d err=%v", appSame, rSame.ForwardPaperDay, err)
	}
	if rSame.Equity4bp != 1.0 || rSame.Equity10bp != 1.0 || rSame.Equity20bp != 1.0 || rSame.Turnover != 0.0 {
		t.Fatalf("same bar date must yield zero return and zero turnover")
	}

	r1, app1, err := RunForwardLiveFromMarket(ForwardRunInput{Series: sliceTo("2026-12-28"), OutDir: outDir, ModuleDir: modDir, AsOfDate: "2026-12-28", AsOfUTC: time.Date(2026, 12, 28, 22, 0, 0, 0, time.UTC)})
	if err != nil || !app1 || r1.ForwardPaperDay != 2 || r1.StepDays != 1 {
		t.Fatalf("day 2 failed: app=%v day=%d step=%d err=%v", app1, r1.ForwardPaperDay, r1.StepDays, err)
	}
	if !(r1.Turnover10bp > 0.99 && r1.Turnover10bp < 1.01) {
		t.Fatalf("expected ~1.0 turnover entering Q4 rebal, got %.6f", r1.Turnover10bp)
	}
	if !(r1.Equity4bp > r1.Equity10bp && r1.Equity10bp > r1.Equity20bp) {
		t.Fatalf("expected 4bp > 10bp > 20bp equity after entry cost: %.8f %.8f %.8f", r1.Equity4bp, r1.Equity10bp, r1.Equity20bp)
	}
	if r1.MaxConserveErr > 1e-12 {
		t.Fatalf("conserve err %.3e > 1e-12", r1.MaxConserveErr)
	}

	rGap, appGap, err := RunForwardLiveFromMarket(ForwardRunInput{Series: sliceTo("2026-12-31"), OutDir: outDir, ModuleDir: modDir, AsOfDate: "2026-12-31", AsOfUTC: time.Date(2026, 12, 31, 22, 0, 0, 0, time.UTC)})
	if err != nil || !appGap || rGap.ForwardPaperDay != 3 || rGap.StepDays != 3 {
		t.Fatalf("gap step failed: app=%v day=%d step=%d err=%v", appGap, rGap.ForwardPaperDay, rGap.StepDays, err)
	}
	if rGap.MaxConserveErr > 1e-12 {
		t.Fatalf("gap conserve err %.3e > 1e-12", rGap.MaxConserveErr)
	}
	if !(rGap.RfCumEquity > r1.RfCumEquity) {
		t.Fatalf("expected rf_cum_equity to accrue")
	}
}

func TestForwardSameDayIdempotentNoOverwrite(t *testing.T) {
	ms := loadDevMarketSeries(t)
	outDir := t.TempDir()
	modDir := "."

	r1, app1, err := RunForwardLiveFromMarket(ForwardRunInput{Series: ms, OutDir: outDir, ModuleDir: modDir, AsOfDate: "2024-12-31", AsOfUTC: time.Date(2024, 12, 31, 23, 0, 0, 0, time.UTC)})
	if err != nil || !app1 {
		t.Fatalf("first run failed: app=%v err=%v", app1, err)
	}
	ledgerPath := filepath.Join(outDir, "forward_ledger.jsonl")
	snapPath := filepath.Join(outDir, "latest_allocation_2024_12_31.json")
	ledger1, err := os.ReadFile(ledgerPath)
	if err != nil {
		t.Fatalf("read ledger1: %v", err)
	}
	snap1, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatalf("read snap1: %v", err)
	}

	msMut := CloneMarketSeries(ms)
	for s := range msMut.Symbols {
		msMut.AdjClose[s][len(msMut.Dates)-1] *= 1.25
	}
	r2, app2, err := RunForwardLiveFromMarket(ForwardRunInput{Series: msMut, OutDir: outDir, ModuleDir: modDir, AsOfDate: "2024-12-31", AsOfUTC: time.Date(2024, 12, 31, 23, 30, 0, 0, time.UTC)})
	if err != nil || app2 {
		t.Fatalf("second run should be idempotent no-op: app=%v err=%v", app2, err)
	}
	if r2.CombinedSourceSHA256 != r1.CombinedSourceSHA256 || r2.GeneratedAtUTC != r1.GeneratedAtUTC {
		t.Fatalf("second run did not return persisted snapshot")
	}

	ledger2, err := os.ReadFile(ledgerPath)
	if err != nil {
		t.Fatalf("read ledger2: %v", err)
	}
	snap2, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatalf("read snap2: %v", err)
	}
	if string(ledger1) != string(ledger2) {
		t.Fatalf("forward_ledger.jsonl changed on idempotent rerun")
	}
	if string(snap1) != string(snap2) {
		t.Fatalf("latest_allocation snapshot overwritten on idempotent rerun")
	}
}

func TestEquityConservation(t *testing.T) {
	ms := loadDevMarketSeries(t)
	book := zeroBook()
	var pending map[string]float64
	maxConserve := 0.0
	for i := 0; i < len(ms.Dates); i++ {
		st, err := EvaluateF1AtClose(ms, i)
		if err != nil {
			t.Fatalf("eval %d: %v", i, err)
		}
		_, errVal, stepErr := stepBookBar(&book, bookStepSpec{ms: ms, t: i, pendingWeights: pending, costBpsRT: 20.0})
		if stepErr != nil {
			t.Fatalf("step %d: %v", i, stepErr)
		}
		if errVal > maxConserve {
			maxConserve = errVal
		}
		pending = st.TargetWeights
	}
	if maxConserve > 1e-12 {
		t.Fatalf("max conservation error %.3e > 1e-12", maxConserve)
	}
}
