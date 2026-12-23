package instrpcta

import (
	"bytes"
	"encoding/json"
	"go/parser"
	"go/token"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	regimedetector "github.com/KimSeogyu/parangsae/internal/sleeves/regimedetector"
)

var testDevCacheDir = filepath.Join("..", "..", "..", "data", "regime_portfolio", "macro_rp_portfolio", "dev_cache")

func requireInstDevCache(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(testDevCacheDir); err != nil {
		t.Skipf("local dev cache not present: %s", testDevCacheDir)
	}
}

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
	if checked < 5 {
		t.Fatalf("expected >= 5 go files checked, got %d", checked)
	}
}

func deepCopyMarket(m AlignedMarket) AlignedMarket {
	dates := make([]string, len(m.Dates))
	copy(dates, m.Dates)

	bars := make(map[string][]Bar, len(m.Bars))
	for sym, sl := range m.Bars {
		cp := make([]Bar, len(sl))
		copy(cp, sl)
		bars[sym] = cp
	}

	rf := make([]float64, len(m.RfAnnual))
	copy(rf, m.RfAnnual)

	regBars := make(map[string][]regimedetector.DailyBar, len(m.RegimeData.Bars))
	for sym, sl := range m.RegimeData.Bars {
		cp := make([]regimedetector.DailyBar, len(sl))
		copy(cp, sl)
		regBars[sym] = cp
	}

	regFund := make(map[string][]regimedetector.FundingPoint, len(m.RegimeData.Funding))
	for sym, sl := range m.RegimeData.Funding {
		cp := make([]regimedetector.FundingPoint, len(sl))
		copy(cp, sl)
		regFund[sym] = cp
	}

	simpleRet := make(map[string][]float64, len(bars))
	for sym, sl := range bars {
		simpleRet[sym] = computeBarReturns(sl)
	}

	return AlignedMarket{
		Dates:     dates,
		Bars:      bars,
		SimpleRet: simpleRet,
		RfAnnual:  rf,
		RegimeData: regimedetector.MarketData{
			Bars:    regBars,
			Funding: regFund,
		},
	}
}

func TestNoLookahead_FutureMutation(t *testing.T) {
	requireInstDevCache(t)
	market, audit, err := LoadDevMarketData(testDevCacheDir)
	if err != nil {
		t.Fatalf("load dev market: %v", err)
	}
	if audit.HoldoutRows != 0 {
		t.Fatalf("expected 0 holdout rows, got %d", audit.HoldoutRows)
	}

	cfg := DefaultEngineConfig()
	base, err := RunBacktest(market, cfg, ModeInstRPCTA, 20.0)
	if err != nil {
		t.Fatalf("base run: %v", err)
	}

	mut := deepCopyMarket(market)
	const cutoff = "2021-12-31"
	for sym, sl := range mut.Bars {
		for i := range sl {
			if sl[i].Date > cutoff {
				factor := 4.5
				if i%2 == 0 {
					factor = 0.25
				}
				sl[i].Open *= factor
				sl[i].High *= factor
				sl[i].Low *= factor
				sl[i].Close *= factor
				sl[i].AdjClose *= factor
				sl[i].AdjOpen *= factor
				sl[i].AdjHigh *= factor
				sl[i].AdjLow *= factor
			}
		}
		mut.SimpleRet[sym] = computeBarReturns(sl)
	}
	for i, d := range mut.Dates {
		if d > cutoff {
			mut.RfAnnual[i] = 0.19
		}
	}
	for _, sl := range mut.RegimeData.Bars {
		for i := range sl {
			if sl[i].Date > cutoff {
				sl[i].Open *= 3.0
				sl[i].High *= 3.0
				sl[i].Low *= 3.0
				sl[i].Close *= 3.0
				sl[i].AdjClose *= 3.0
			}
		}
	}
	for _, sl := range mut.RegimeData.Funding {
		for i := range sl {
			if sl[i].Date > cutoff {
				sl[i].Rate = -0.005
			}
		}
	}

	mutated, err := RunBacktest(mut, cfg, ModeInstRPCTA, 20.0)
	if err != nil {
		t.Fatalf("mutated run: %v", err)
	}

	checked := 0
	for i, d := range base.Dates {
		if d > cutoff {
			break
		}
		checked++
		if base.EquityCurve[i] != mutated.EquityCurve[i] {
			t.Fatalf("lookahead equity mismatch on %s: base=%.12f mutated=%.12f", d, base.EquityCurve[i], mutated.EquityCurve[i])
		}
		if base.DailyReturns[i] != mutated.DailyReturns[i] {
			t.Fatalf("lookahead return mismatch on %s: base=%.12f mutated=%.12f", d, base.DailyReturns[i], mutated.DailyReturns[i])
		}
		for _, sym := range AllETFSymbols {
			if base.TargetWeights[i][sym] != mutated.TargetWeights[i][sym] {
				t.Fatalf("lookahead target weight mismatch on %s %s: base=%.12f mutated=%.12f",
					d, sym, base.TargetWeights[i][sym], mutated.TargetWeights[i][sym])
			}
			if base.FilledWeights[i][sym] != mutated.FilledWeights[i][sym] {
				t.Fatalf("lookahead filled weight mismatch on %s %s: base=%.12f mutated=%.12f",
					d, sym, base.FilledWeights[i][sym], mutated.FilledWeights[i][sym])
			}
		}
	}
	if checked < 1500 {
		t.Fatalf("expected >= 1500 dates checked before %s, got %d", cutoff, checked)
	}
}

func buildSyntheticMarket(t *testing.T, days int, spikeDay int, spikeCloseMult float64) AlignedMarket {
	t.Helper()
	start := time.Date(2014, 1, 2, 0, 0, 0, 0, time.UTC)
	dates := make([]string, 0, days)
	cur := start
	for len(dates) < days {
		if cur.Weekday() != time.Saturday && cur.Weekday() != time.Sunday {
			dates = append(dates, cur.Format("2006-01-02"))
		}
		cur = cur.AddDate(0, 0, 1)
	}

	rng := rand.New(rand.NewSource(42))
	rawBars := make(map[string][]Bar, len(LiveYahooUniverse))
	for sIdx, sym := range LiveYahooUniverse {
		bars := make([]Bar, days)
		p := 100.0 + float64(sIdx)*5.0
		switch sym {
		case "^VIX":
			p = 15.0
		case "^VIX3M":
			p = 17.5
		}
		for i, d := range dates {
			openP := p
			drift := 0.0002
			vol := 0.008
			if sym == "^VIX" || sym == "^VIX3M" {
				drift = 0.0
				vol = 0.002
			}
			step := drift + rng.NormFloat64()*vol
			closeP := openP * (1.0 + step)
			if i == spikeDay && (sym == "SPY" || sym == "QQQ") {
				closeP = openP * spikeCloseMult
			}
			if closeP < 1.0 {
				closeP = 1.0
			}
			hi := math.Max(openP, closeP) * 1.003
			lo := math.Min(openP, closeP) * 0.997
			bars[i] = normalizeBar(Bar{
				Date:     d,
				Open:     openP,
				High:     hi,
				Low:      lo,
				Close:    closeP,
				AdjClose: closeP,
				AdjOpen:  openP,
				Volume:   1000000,
			})
			p = closeP
		}
		rawBars[sym] = bars
	}

	rf := make([]RatePoint, days)
	for i, d := range dates {
		rf[i] = RatePoint{Date: d, RateAnnual: 0.02}
	}

	aligned, err := AlignMarketCausal(rawBars, rf, map[string][]regimedetector.FundingPoint{}, nil)
	if err != nil {
		t.Fatalf("align synthetic market: %v", err)
	}
	return aligned
}

func TestNoSameDayIntradayLeak(t *testing.T) {
	const totalDays = 360
	const spikeIdx = 310

	mFlat := buildSyntheticMarket(t, totalDays, spikeIdx, 1.00)
	mShock := buildSyntheticMarket(t, totalDays, spikeIdx, 0.72)

	cfg := DefaultEngineConfig()
	cfg.DevStartDate = mFlat.Dates[270]
	cfg.DevEndDate = mFlat.Dates[totalDays-1]

	resFlat, err := RunBacktest(mFlat, cfg, ModeInstRPCTA, 0.0)
	if err != nil {
		t.Fatalf("flat run: %v", err)
	}
	resShock, err := RunBacktest(mShock, cfg, ModeInstRPCTA, 0.0)
	if err != nil {
		t.Fatalf("shock run: %v", err)
	}

	evalSpikeIdx := spikeIdx - 270
	for _, sym := range AllETFSymbols {
		if resFlat.FilledWeights[evalSpikeIdx][sym] != resShock.FilledWeights[evalSpikeIdx][sym] {
			t.Fatalf("same-day intraday leak detected on %s: filled weight changed on spike day from %.8f to %.8f",
				sym, resFlat.FilledWeights[evalSpikeIdx][sym], resShock.FilledWeights[evalSpikeIdx][sym])
		}
		if resFlat.FilledWeights[evalSpikeIdx][sym] != resFlat.TargetWeights[evalSpikeIdx-1][sym] {
			t.Fatalf("filled weight on day T did not match day T-1 target for %s: filled=%.8f target_prev=%.8f",
				sym, resFlat.FilledWeights[evalSpikeIdx][sym], resFlat.TargetWeights[evalSpikeIdx-1][sym])
		}
	}

	changedNextOpen := false
	for _, sym := range AllETFSymbols {
		if math.Abs(resFlat.FilledWeights[evalSpikeIdx+1][sym]-resShock.FilledWeights[evalSpikeIdx+1][sym]) > 1e-6 {
			changedNextOpen = true
			break
		}
	}
	if !changedNextOpen {
		t.Fatalf("expected day T close shock to change day T+1 open filled weights")
	}
}

func TestExactERCConvergence(t *testing.T) {
	cov := [][]float64{
		{0.000144, -0.000018, -0.000028, 0.000010, 0.000045},
		{-0.000018, 0.000016, 0.000032, 0.000008, -0.000005},
		{-0.000028, 0.000032, 0.000081, 0.000015, -0.000012},
		{0.000010, 0.000008, 0.000015, 0.000095, 0.000030},
		{0.000045, -0.000005, -0.000012, 0.000030, 0.000169},
	}

	cases := []struct {
		name    string
		budgets []float64
	}{
		{"equal", []float64{0.20, 0.20, 0.20, 0.20, 0.20}},
		{"inflation_shock", []float64{0.20, 0.10, 0.10, 0.30, 0.30}},
	}

	for _, tc := range cases {
		sol, err := SolveERC(cov, tc.budgets)
		if err != nil {
			t.Fatalf("%s solve err: %v", tc.name, err)
		}
		if sol.MaxRCErr > 1e-8 {
			t.Fatalf("%s max_rc_err=%.3e exceeds 1e-8", tc.name, sol.MaxRCErr)
		}
		wSum := 0.0
		for i, w := range sol.Weights {
			if w <= 0 {
				t.Fatalf("%s weight[%d]=%.6f must be > 0", tc.name, i, w)
			}
			wSum += w
			if math.Abs(sol.RiskContributions[i]-tc.budgets[i]) > 1e-8 {
				t.Fatalf("%s RC[%d]=%.10f != budget %.10f", tc.name, i, sol.RiskContributions[i], tc.budgets[i])
			}
		}
		if math.Abs(wSum-1.0) > 1e-12 {
			t.Fatalf("%s weight sum=%.15f != 1.0", tc.name, wSum)
		}
	}
}

func TestLogPriceSMT(t *testing.T) {
	const n = 220
	rng := rand.New(rand.NewSource(777))
	rw := make([]float64, n)
	rw[0] = 100.0
	for i := 1; i < n; i++ {
		rw[i] = rw[i-1] * math.Exp(rng.NormFloat64()*0.01)
	}

	scaled := make([]float64, n)
	for i := 0; i < n; i++ {
		scaled[i] = rw[i] * 100.0
	}

	s1 := ComputeLogPriceStructuralBreak(rw, n-1, StructuralBreakSpec{MinW: 30, MaxW: 120, Phi: 0.5})
	s2 := ComputeLogPriceStructuralBreak(scaled, n-1, StructuralBreakSpec{MinW: 30, MaxW: 120, Phi: 0.5})

	if math.Abs(s1.SMT-s2.SMT) > 1e-12 {
		t.Fatalf("SMT not scale-invariant under 100x: %.12f vs %.12f", s1.SMT, s2.SMT)
	}
	if math.Abs(s1.QADF-s2.QADF) > 1e-12 || math.Abs(s1.CADF-s2.CADF) > 1e-12 || math.Abs(s1.SADF-s2.SADF) > 1e-12 {
		t.Fatalf("ADF family not scale-invariant under 100x: %+v vs %+v", s1, s2)
	}

	bubble := make([]float64, n)
	rngB := rand.New(rand.NewSource(888))
	for i := 0; i < n; i++ {
		tVal := float64(i)
		logP := math.Log(100.0) + rngB.NormFloat64()*0.005
		if i >= 120 {
			u := tVal - 120.0
			logP += 0.003*u + 0.00018*u*u
		}
		bubble[i] = math.Exp(logP)
	}

	sbBubble := ComputeLogPriceStructuralBreak(bubble, n-1, StructuralBreakSpec{MinW: 30, MaxW: 120, Phi: 0.5})
	if sbBubble.SMT <= 2.0 {
		t.Fatalf("expected explosive bubble SMT > 2.0, got %.4f", sbBubble.SMT)
	}
	if sbBubble.SMT <= s1.SMT+2.0 {
		t.Fatalf("expected bubble SMT (%.4f) to decisively exceed random walk SMT (%.4f)", sbBubble.SMT, s1.SMT)
	}
}

func TestBootstrappedDD(t *testing.T) {
	const n = 2520
	rng := rand.New(rand.NewSource(99))
	rets := make([]float64, n)
	state := 1.0
	for i := 0; i < n; i++ {
		if i%25 == 0 {
			if rng.Float64() < 0.45 {
				state = -1.0
			} else {
				state = 1.0
			}
		}
		rets[i] = 0.0002 + state*0.0035 + rng.NormFloat64()*0.004
	}

	b1 := BlockBootstrapMDD(rets, 1000, 20, 20261219)
	b2 := BlockBootstrapMDD(rets, 1000, 20, 20261219)
	if b1.P90MDD != b2.P90MDD || b1.MedianMDD != b2.MedianMDD {
		t.Fatalf("bootstrap not deterministic: %+v vs %+v", b1, b2)
	}
	if b1.P90MDD < b1.MedianMDD {
		t.Fatalf("expected P90MDD (%.4f) >= MedianMDD (%.4f)", b1.P90MDD, b1.MedianMDD)
	}

	iid := BlockBootstrapMDD(rets, 1000, 1, 20261219)
	if b1.P90MDD <= iid.P90MDD {
		t.Fatalf("expected block bootstrap L=20 P90MDD (%.4f) > iid L=1 P90MDD (%.4f) under autocorrelated streaks",
			b1.P90MDD, iid.P90MDD)
	}
}

func TestStopAndRestartProForma(t *testing.T) {
	cfg := DefaultEngineConfig()
	sar := &StopAndRestartState{LivePeak: 1.0}

	if m := sar.Update(1.05, 1.05, cfg); m != 1.0 || sar.Throttled {
		t.Fatalf("unexpected throttle on climb: mult=%.2f state=%+v", m, sar)
	}
	if m := sar.Update(1.10, 1.10, cfg); m != 1.0 || sar.Throttled {
		t.Fatalf("unexpected throttle at peak: mult=%.2f state=%+v", m, sar)
	}
	if m := sar.Update(1.02, 1.02, cfg); m != 1.0 || sar.Throttled {
		t.Fatalf("should not throttle at -7.27%% DD: mult=%.2f state=%+v", m, sar)
	}
	if m := sar.Update(1.009, 1.009, cfg); m != 0.50 || !sar.Throttled || sar.TriggerCount != 1 {
		t.Fatalf("expected 0.50x throttle at -8.27%% DD: mult=%.2f state=%+v", m, sar)
	}
	if m := sar.Update(0.995, 0.980, cfg); m != 0.50 || !sar.Throttled || sar.ShadowTrough != 0.980 {
		t.Fatalf("expected shadow trough update to 0.980: mult=%.2f state=%+v", m, sar)
	}
	if m := sar.Update(1.005, 1.005, cfg); m != 0.50 || !sar.Throttled {
		t.Fatalf("should remain throttled at +2.55%% shadow recovery: mult=%.2f state=%+v", m, sar)
	}
	if m := sar.Update(1.012, 1.012, cfg); m != 1.0 || sar.Throttled || sar.RestartCount != 1 {
		t.Fatalf("expected automatic 1.0x restart at +3.27%% shadow recovery: mult=%.2f state=%+v", m, sar)
	}
}

func TestAccountingConservation(t *testing.T) {
	requireInstDevCache(t)
	market, audit, err := LoadDevMarketData(testDevCacheDir)
	if err != nil {
		t.Fatalf("load dev market: %v", err)
	}
	if audit.HoldoutRows != 0 {
		t.Fatalf("holdout rows must be 0, got %d", audit.HoldoutRows)
	}

	cfg := DefaultEngineConfig()
	sig, err := precomputeAllSignals(market, cfg)
	if err != nil {
		t.Fatalf("precompute: %v", err)
	}

	modes := []StrategyMode{
		ModeInstRPCTA,
		ModeInstRPCTANoRiskLens,
		ModeEqualWeight3Sleeve,
		ModeBenchmark6040,
	}
	for _, mode := range modes {
		res, err := runBacktestWithSignals(backtestSpec{market: market, sig: sig, cfg: cfg, mode: mode, costBpsRT: 20.0})
		if err != nil {
			t.Fatalf("mode %s failed: %v", mode, err)
		}
		if res.Metrics.MaxConserveErr > 1e-12 {
			t.Fatalf("mode %s max_conserve_err=%.3e > 1e-12", mode, res.Metrics.MaxConserveErr)
		}
		if res.Metrics.ERCMaxRCErr > 1e-8 {
			t.Fatalf("mode %s erc_max_rc_err=%.3e > 1e-8", mode, res.Metrics.ERCMaxRCErr)
		}
		if mode == ModeInstRPCTA && res.Metrics.MaxSingleETFGross > 0.35+1e-9 {
			t.Fatalf("INST_RP_CTA violated 35%% single ETF cap: %.6f", res.Metrics.MaxSingleETFGross)
		}
		if mode == ModeInstRPCTA && res.Metrics.AvgGross > 1.0+1e-9 {
			t.Fatalf("INST_RP_CTA violated 1.0x gross cap: %.6f", res.Metrics.AvgGross)
		}
	}
}

func TestForwardLedgerIdempotent(t *testing.T) {
	tmpDir := t.TempDir()
	ledger := filepath.Join(tmpDir, "forward_ledger.jsonl")

	s1 := LiveAllocationSnapshot{AsOfDate: "2026-12-19", GrossExposure: 0.72}
	appended, err := AppendForwardLedgerIdempotent(ledger, &s1)
	if err != nil || !appended || s1.ForwardPaperDay != 0 {
		t.Fatalf("first append failed: appended=%v day=%d err=%v", appended, s1.ForwardPaperDay, err)
	}
	appendedDup, err := AppendForwardLedgerIdempotent(ledger, &s1)
	if err != nil || appendedDup {
		t.Fatalf("duplicate date should be refused idempotently: appended=%v err=%v", appendedDup, err)
	}
	s2 := LiveAllocationSnapshot{AsOfDate: "2026-12-20", GrossExposure: 0.75}
	appended2, err := AppendForwardLedgerIdempotent(ledger, &s2)
	if err != nil || !appended2 || s2.ForwardPaperDay != 1 {
		t.Fatalf("second distinct date append failed: appended=%v day=%d err=%v", appended2, s2.ForwardPaperDay, err)
	}

	raw, err := os.ReadFile(ledger)
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected exactly 2 ledger lines, got %d", len(lines))
	}
}

func sliceMarketPrefix(m AlignedMarket, length int) AlignedMarket {
	dates := make([]string, length)
	copy(dates, m.Dates[:length])
	lastDate := dates[length-1]

	bars := make(map[string][]Bar, len(m.Bars))
	simpleRet := make(map[string][]float64, len(m.Bars))
	for sym, sl := range m.Bars {
		cp := make([]Bar, length)
		copy(cp, sl[:length])
		bars[sym] = cp
		simpleRet[sym] = computeBarReturns(cp)
	}

	rf := make([]float64, length)
	copy(rf, m.RfAnnual[:length])

	regBars := make(map[string][]regimedetector.DailyBar, len(m.RegimeData.Bars))
	for sym, sl := range m.RegimeData.Bars {
		cp := make([]regimedetector.DailyBar, 0, length)
		for _, b := range sl {
			if b.Date <= lastDate {
				cp = append(cp, b)
			}
		}
		regBars[sym] = cp
	}

	return AlignedMarket{
		Dates:     dates,
		Bars:      bars,
		SimpleRet: simpleRet,
		RfAnnual:  rf,
		RegimeData: regimedetector.MarketData{
			Bars:    regBars,
			Funding: m.RegimeData.Funding,
		},
	}
}

func setBarMoveForPortfolioReturn(m *AlignedMarket, dayIdx int, weights map[string]float64, targetPortfolioRet float64) {
	gross := weightMapGross(weights)
	if gross <= 1e-12 {
		return
	}
	stepMag := targetPortfolioRet / gross
	d := m.Dates[dayIdx]
	for _, sym := range AllETFSymbols {
		bars := m.Bars[sym]
		prevClose := bars[dayIdx-1].AdjClose
		w := weights[sym]
		assetRet := 0.0
		if w > 0 {
			assetRet = stepMag
		} else if w < 0 {
			assetRet = -stepMag
		}
		newClose := prevClose * (1.0 + assetRet)
		if newClose < 1.0 {
			newClose = 1.0
		}
		b := normalizeBar(Bar{
			Date:     d,
			Open:     prevClose,
			High:     math.Max(prevClose, newClose) * 1.002,
			Low:      math.Min(prevClose, newClose) * 0.998,
			Close:    newClose,
			AdjClose: newClose,
			AdjOpen:  prevClose,
			Volume:   1000000,
		})
		bars[dayIdx] = b
		m.Bars[sym] = bars
		m.SimpleRet[sym] = computeBarReturns(bars)

		regSl := m.RegimeData.Bars[sym]
		for i := range regSl {
			if regSl[i].Date == d {
				regSl[i].Open = b.Open
				regSl[i].High = b.High
				regSl[i].Low = b.Low
				regSl[i].Close = b.Close
				regSl[i].AdjClose = b.AdjClose
			}
		}
		m.RegimeData.Bars[sym] = regSl
	}
}

func TestForwardLiveDay1PlusSARPersistence(t *testing.T) {
	modDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	tmpDir := t.TempDir()
	cfg := DefaultEngineConfig()

	base := buildSyntheticMarket(t, 280, -1, 1.0)
	day0Market := sliceMarketPrefix(base, 278)
	day0Date := day0Market.Dates[len(day0Market.Dates)-1]
	day0UTC, _ := time.Parse("2006-01-02", day0Date)

	snap0, app0, err := RunForwardLiveFromMarket(ForwardRunInput{Market: day0Market, OutDir: tmpDir, ModuleDir: modDir, AsOfDate: day0Date, AsOfUTC: day0UTC.Add(22 * time.Hour), Config: cfg})
	if err != nil {
		t.Fatalf("day0 run failed: %v", err)
	}
	if !app0 || snap0.ForwardPaperDay != 0 {
		t.Fatalf("day0 unexpected append/day: app=%v day=%d", app0, snap0.ForwardPaperDay)
	}
	if snap0.LiveEquity != 1.0 || snap0.ShadowEquity != 1.0 || snap0.SARState.LivePeak != 1.0 || snap0.SARState.ShadowTrough != 1.0 {
		t.Fatalf("day0 equity/sar init mismatch: live=%.6f shadow=%.6f sar=%+v", snap0.LiveEquity, snap0.ShadowEquity, snap0.SARState)
	}
	if snap0.SARState.Throttled || snap0.StopAndRestartMult != 1.0 {
		t.Fatalf("day0 should not be throttled: mult=%.2f sar=%+v", snap0.StopAndRestartMult, snap0.SARState)
	}
	if snap0.GrossExposure <= 0.05 || len(snap0.ShadowTargetWeights) == 0 {
		t.Fatalf("day0 expected non-trivial weights: gross=%.4f shadowLen=%d", snap0.GrossExposure, len(snap0.ShadowTargetWeights))
	}

	day1Market := sliceMarketPrefix(base, 279)
	setBarMoveForPortfolioReturn(&day1Market, 278, snap0.ETFTargetWeights, -0.090)
	day1Date := day1Market.Dates[len(day1Market.Dates)-1]
	day1UTC, _ := time.Parse("2006-01-02", day1Date)

	snap1, app1, err := RunForwardLiveFromMarket(ForwardRunInput{Market: day1Market, OutDir: tmpDir, ModuleDir: modDir, AsOfDate: day1Date, AsOfUTC: day1UTC.Add(22 * time.Hour), Config: cfg})
	if err != nil {
		t.Fatalf("day1 run failed: %v", err)
	}
	if !app1 || snap1.ForwardPaperDay != 1 {
		t.Fatalf("day1 unexpected append/day: app=%v day=%d", app1, snap1.ForwardPaperDay)
	}
	if snap1.LiveEquity >= 0.92 {
		t.Fatalf("day1 expected >=8%% drawdown below 0.92, got live_eq=%.6f", snap1.LiveEquity)
	}
	if !snap1.SARState.Throttled || snap1.StopAndRestartMult != 0.50 || snap1.SARState.TriggerCount != 1 {
		t.Fatalf("day1 expected SAR throttle 0.50x: mult=%.2f sar=%+v", snap1.StopAndRestartMult, snap1.SARState)
	}
	if math.Abs(snap1.SARState.ShadowTrough-snap1.ShadowEquity) > 1e-12 {
		t.Fatalf("day1 expected shadow_trough==shadow_equity: trough=%.10f eq=%.10f", snap1.SARState.ShadowTrough, snap1.ShadowEquity)
	}
	for _, sym := range AllETFSymbols {
		want := snap1.ShadowTargetWeights[sym] * 0.50
		got := snap1.ETFTargetWeights[sym]
		if math.Abs(got-want) > 1e-9 {
			t.Fatalf("day1 throttled weight mismatch on %s: got=%.8f want=%.8f", sym, got, want)
		}
	}

	day2Market := deepCopyMarket(base)
	for sym, sl := range day1Market.Bars {
		day2Market.Bars[sym][278] = sl[278]
		day2Market.SimpleRet[sym] = computeBarReturns(day2Market.Bars[sym])
	}
	for sym, sl := range day1Market.RegimeData.Bars {
		for i := range day2Market.RegimeData.Bars[sym] {
			if day2Market.RegimeData.Bars[sym][i].Date == day1Date {
				day2Market.RegimeData.Bars[sym][i] = sl[len(sl)-1]
			}
		}
	}
	setBarMoveForPortfolioReturn(&day2Market, 279, snap1.ShadowTargetWeights, 0.036)
	day2Date := day2Market.Dates[len(day2Market.Dates)-1]
	day2UTC, _ := time.Parse("2006-01-02", day2Date)

	snap2, app2, err := RunForwardLiveFromMarket(ForwardRunInput{Market: day2Market, OutDir: tmpDir, ModuleDir: modDir, AsOfDate: day2Date, AsOfUTC: day2UTC.Add(22 * time.Hour), Config: cfg})
	if err != nil {
		t.Fatalf("day2 run failed: %v", err)
	}
	if !app2 || snap2.ForwardPaperDay != 2 {
		t.Fatalf("day2 unexpected append/day: app=%v day=%d", app2, snap2.ForwardPaperDay)
	}
	shadowRecovery := snap2.ShadowEquity/snap1.SARState.ShadowTrough - 1.0
	if shadowRecovery < 0.03 {
		t.Fatalf("day2 expected shadow recovery >= 3%%, got %.4f%%", shadowRecovery*100)
	}
	liveGain := snap2.LiveEquity/snap1.LiveEquity - 1.0
	if liveGain >= 0.03 {
		t.Fatalf("day2 expected throttled live gain < 3%% while shadow drove restart, got %.4f%%", liveGain*100)
	}
	if snap2.SARState.Throttled || snap2.StopAndRestartMult != 1.00 || snap2.SARState.RestartCount != 1 {
		t.Fatalf("day2 expected SAR automatic restart 1.00x: mult=%.2f sar=%+v", snap2.StopAndRestartMult, snap2.SARState)
	}
	if math.Abs(snap2.SARState.LivePeak-snap2.LiveEquity) > 1e-12 {
		t.Fatalf("day2 expected live_peak reset to live_equity: peak=%.10f eq=%.10f", snap2.SARState.LivePeak, snap2.LiveEquity)
	}
	for _, sym := range AllETFSymbols {
		if math.Abs(snap2.ETFTargetWeights[sym]-snap2.ShadowTargetWeights[sym]) > 1e-9 {
			t.Fatalf("day2 restarted weight mismatch on %s: live=%.8f shadow=%.8f", sym, snap2.ETFTargetWeights[sym], snap2.ShadowTargetWeights[sym])
		}
	}

	rows, err := ReadForwardLedger(filepath.Join(tmpDir, "forward_ledger.jsonl"))
	if err != nil {
		t.Fatalf("read persisted ledger: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("expected 3 persisted ledger rows, got %d", len(rows))
	}
	if rows[0].StopAndRestartMult != 1.0 || !rows[1].SARState.Throttled || rows[1].StopAndRestartMult != 0.50 || rows[2].SARState.Throttled || rows[2].StopAndRestartMult != 1.0 {
		t.Fatalf("persisted SAR sequence mismatch: day0=%.2f day1=(%v,%.2f) day2=(%v,%.2f)",
			rows[0].StopAndRestartMult, rows[1].SARState.Throttled, rows[1].StopAndRestartMult,
			rows[2].SARState.Throttled, rows[2].StopAndRestartMult)
	}
}

func TestForwardSameDaySnapshotNotOverwritten(t *testing.T) {
	modDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	tmpDir := t.TempDir()
	cfg := DefaultEngineConfig()

	m1 := buildSyntheticMarket(t, 270, -1, 1.0)
	asOfDate := "2026-12-19"
	t1 := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

	snap1, app1, err := RunForwardLiveFromMarket(ForwardRunInput{Market: m1, OutDir: tmpDir, ModuleDir: modDir, AsOfDate: asOfDate, AsOfUTC: t1, Config: cfg})
	if err != nil || !app1 {
		t.Fatalf("first run failed: appended=%v err=%v", app1, err)
	}

	ledgerPath := filepath.Join(tmpDir, "forward_ledger.jsonl")
	snapPath := filepath.Join(tmpDir, "latest_allocation_2026_12_19.json")
	ledgerBefore, err := os.ReadFile(ledgerPath)
	if err != nil {
		t.Fatalf("read ledger before: %v", err)
	}
	snapBefore, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatalf("read snap before: %v", err)
	}

	m2 := buildSyntheticMarket(t, 270, 269, 0.85)
	t2 := time.Date(2026, 12, 19, 18, 30, 0, 0, time.UTC)
	snap2, app2, err := RunForwardLiveFromMarket(ForwardRunInput{Market: m2, OutDir: tmpDir, ModuleDir: modDir, AsOfDate: asOfDate, AsOfUTC: t2, Config: cfg})
	if err != nil {
		t.Fatalf("second same-day run failed: %v", err)
	}
	if app2 {
		t.Fatalf("expected appended=false on same-day rerun")
	}
	if snap2.GeneratedAtUTC != snap1.GeneratedAtUTC || snap2.GrossExposure != snap1.GrossExposure {
		t.Fatalf("same-day rerun did not return canonical persisted snapshot")
	}

	ledgerAfter, err := os.ReadFile(ledgerPath)
	if err != nil {
		t.Fatalf("read ledger after: %v", err)
	}
	snapAfter, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatalf("read snap after: %v", err)
	}
	if !bytes.Equal(ledgerBefore, ledgerAfter) {
		t.Fatalf("forward_ledger.jsonl changed on same-day rerun")
	}
	if !bytes.Equal(snapBefore, snapAfter) {
		t.Fatalf("latest_allocation_2026_12_19.json was overwritten on same-day rerun")
	}
	lines := strings.Split(strings.TrimSpace(string(ledgerAfter)), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected 1 ledger line, got %d", len(lines))
	}

	if err := os.Remove(snapPath); err != nil {
		t.Fatalf("remove snapPath: %v", err)
	}
	_, app3, err := RunForwardLiveFromMarket(ForwardRunInput{Market: m2, OutDir: tmpDir, ModuleDir: modDir, AsOfDate: asOfDate, AsOfUTC: t2, Config: cfg})
	if err != nil || app3 {
		t.Fatalf("recreate missing snapPath failed: app3=%v err=%v", app3, err)
	}
	recreatedRaw, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatalf("read recreated snapPath: %v", err)
	}
	var recreated LiveAllocationSnapshot
	if err := json.Unmarshal(recreatedRaw, &recreated); err != nil {
		t.Fatalf("unmarshal recreated snapPath: %v", err)
	}
	if recreated.GeneratedAtUTC != snap1.GeneratedAtUTC || recreated.GrossExposure != snap1.GrossExposure {
		t.Fatalf("recreated snapshot diverged from ledger row 1")
	}
}
