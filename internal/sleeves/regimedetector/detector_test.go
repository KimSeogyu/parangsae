package regimedetector

import (
	"errors"
	"go/parser"
	"go/token"
	"io/fs"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestZeroComments(t *testing.T) {
	fset := token.NewFileSet()
	filesChecked := 0
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		filesChecked++
		parsed, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			return err
		}
		if len(parsed.Comments) > 0 {
			pos := fset.Position(parsed.Comments[0].Pos())
			t.Errorf("file %s contains %d comment group(s); first at line %d", path, len(parsed.Comments), pos.Line)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk module failed: %v", err)
	}
	if filesChecked < 4 {
		t.Fatalf("expected >= 4 Go files checked, got %d", filesChecked)
	}
}

func TestDevFenceRefusesHoldout(t *testing.T) {
	if err := ValidateDevDate("2024-12-31"); err != nil {
		t.Fatalf("expected 2024-12-31 allowed, got %v", err)
	}
	for _, bad := range []string{"2025-01-01", "2025-06-15", "2026-12-19", "not-a-date"} {
		if err := ValidateDevDate(bad); err == nil {
			t.Fatalf("expected ValidateDevDate(%q) to fail", bad)
		}
	}

	if err := ValidateDevUnixSec(HoldoutStartUnixSec - 1); err != nil {
		t.Fatalf("expected HoldoutStartUnixSec-1 allowed, got %v", err)
	}
	if err := ValidateDevUnixSec(HoldoutStartUnixSec); !errors.Is(err, ErrHoldoutDateViolation) {
		t.Fatalf("expected ErrHoldoutDateViolation for %d, got %v", HoldoutStartUnixSec, err)
	}

	if err := ValidateDevUnixMS(HoldoutStartUnixMS - 1); err != nil {
		t.Fatalf("expected HoldoutStartUnixMS-1 allowed, got %v", err)
	}
	if err := ValidateDevUnixMS(HoldoutStartUnixMS); !errors.Is(err, ErrHoldoutDateViolation) {
		t.Fatalf("expected ErrHoldoutDateViolation for %d, got %v", HoldoutStartUnixMS, err)
	}

	client := NewReadOnlyHTTPClient(5 * time.Second)
	if _, err := FetchYahooDaily(client, YahooFetchRequest{Symbol: "SPY", StartUnix: DevWarmupUnixSec, EndUnix: HoldoutStartUnixSec + 86400, DevMode: true}); !errors.Is(err, ErrHoldoutDateViolation) {
		t.Fatalf("expected FetchYahooDaily devMode refusal, got %v", err)
	}
	if _, err := FetchBinanceFundingRange(client, BinanceFundingRequest{Symbol: "BTCUSDT", StartMS: 1700000000000, EndMS: HoldoutStartUnixMS, DevMode: true}); !errors.Is(err, ErrHoldoutDateViolation) {
		t.Fatalf("expected FetchBinanceFundingRange devMode refusal, got %v", err)
	}

	cleanDir := t.TempDir()
	cleanBars := []DailyBar{{Date: "2024-12-30", Close: 500, AdjClose: 500}, {Date: "2024-12-31", Close: 501, AdjClose: 501}}
	if err := writeBarsCSV(filepath.Join(cleanDir, "yahoo_SPY.csv"), cleanBars); err != nil {
		t.Fatalf("write clean csv: %v", err)
	}
	res, err := AuditDevCacheDir(cleanDir)
	if err != nil || res.HoldoutRows != 0 || res.TotalRows != 2 {
		t.Fatalf("expected clean audit (0 holdout, 2 rows), got res=%+v err=%v", res, err)
	}

	dirtyDir := t.TempDir()
	dirtyBars := []DailyBar{{Date: "2024-12-31", Close: 500, AdjClose: 500}, {Date: "2025-01-02", Close: 505, AdjClose: 505}}
	if err := writeBarsCSV(filepath.Join(dirtyDir, "yahoo_SPY.csv"), dirtyBars); err != nil {
		t.Fatalf("write dirty csv: %v", err)
	}
	resDirty, err := AuditDevCacheDir(dirtyDir)
	if !errors.Is(err, ErrHoldoutDateViolation) || resDirty.HoldoutRows != 1 {
		t.Fatalf("expected dirty bar audit violation (1 holdout), got res=%+v err=%v", resDirty, err)
	}

	dirtyFundDir := t.TempDir()
	dirtyFund := []FundingPoint{
		{Symbol: "BTCUSDT", TimeMS: HoldoutStartUnixMS - 1000, Date: "2024-12-31", Rate: 0.0001},
		{Symbol: "BTCUSDT", TimeMS: HoldoutStartUnixMS, Date: "2025-01-01", Rate: 0.0002},
	}
	if err := writeFundingCSV(filepath.Join(dirtyFundDir, "binance_funding_BTCUSDT.csv"), dirtyFund); err != nil {
		t.Fatalf("write dirty funding csv: %v", err)
	}
	resFund, err := AuditDevCacheDir(dirtyFundDir)
	if !errors.Is(err, ErrHoldoutDateViolation) || resFund.HoldoutRows != 1 {
		t.Fatalf("expected dirty funding audit violation (1 holdout), got res=%+v err=%v", resFund, err)
	}

	realCache := filepath.Join("..", "..", "..", "data", "regime_portfolio", "regime_detector", "dev_cache")
	if info, statErr := os.Stat(realCache); statErr == nil && info.IsDir() {
		realAudit, auditErr := AuditDevCacheDir(realCache)
		if auditErr != nil || realAudit.HoldoutRows != 0 || realAudit.TotalRows == 0 {
			t.Fatalf("real dev_cache audit failed: res=%+v err=%v", realAudit, auditErr)
		}
	}
}

func TestNoLookahead_FutureMutation(t *testing.T) {
	cfg := DefaultConfig()
	baseData := buildSyntheticMarketData("2018-01-02", 1500)
	assertNoLookaheadAfterCutoff(t, baseData, cfg, "2021-01-01")

	realCache := filepath.Join("..", "..", "..", "data", "regime_portfolio", "regime_detector", "dev_cache")
	manifestPath := filepath.Join(realCache, "manifest.json")
	if _, err := os.Stat(manifestPath); err == nil {
		realData, _, loadErr := loadDevCache(realCache, manifestPath)
		if loadErr != nil {
			t.Fatalf("load real dev_cache failed: %v", loadErr)
		}
		assertNoLookaheadAfterCutoff(t, realData, cfg, "2021-01-01")
	}
}

func assertNoLookaheadAfterCutoff(t *testing.T, baseData MarketData, cfg Config, cutoffDate string) {
	t.Helper()

	baseOut, err := ComputeRegimes(baseData, cfg)
	if err != nil {
		t.Fatalf("ComputeRegimes(base) failed: %v", err)
	}

	mutData := deepCopyMarketData(baseData)
	for sym, bars := range mutData.Bars {
		for i := range bars {
			if bars[i].Date > cutoffDate {
				switch sym {
				case "^VIX":
					bars[i].Close = 88.0 + float64(i%7)*3.0
					bars[i].AdjClose = bars[i].Close
				case "^VIX3M":
					bars[i].Close = 52.0
					bars[i].AdjClose = 52.0
				case "SPY":
					factor := 0.35 + 0.15*math.Sin(float64(i)*0.7)
					bars[i].Close *= factor
					bars[i].AdjClose *= factor
				case "TLT":
					factor := 0.40 + 0.10*math.Cos(float64(i)*0.5)
					bars[i].Close *= factor
					bars[i].AdjClose *= factor
				case "BTC-USD":
					factor := 3.50 + 0.50*math.Sin(float64(i)*0.9)
					bars[i].Close *= factor
					bars[i].AdjClose *= factor
				default:
					bars[i].Close *= 1.9
					bars[i].AdjClose *= 1.9
				}
			}
		}
		mutData.Bars[sym] = bars
	}
	for sym, pts := range mutData.Funding {
		for i := range pts {
			if pts[i].Date > cutoffDate {
				pts[i].Rate = -0.0050
			}
		}
		mutData.Funding[sym] = pts
	}

	mutOut, err := ComputeRegimes(mutData, cfg)
	if err != nil {
		t.Fatalf("ComputeRegimes(mut) failed: %v", err)
	}
	if len(baseOut) != len(mutOut) {
		t.Fatalf("length mismatch: %d vs %d", len(baseOut), len(mutOut))
	}

	checkedBefore := 0
	diffsAfter := 0
	for i := range baseOut {
		a := baseOut[i]
		b := mutOut[i]
		if a.Date <= cutoffDate {
			checkedBefore++
			assertRegimeBitEqual(t, a, b)
		} else {
			if a.VolState != b.VolState || a.CarryState != b.CarryState || math.Float64bits(a.CrisisProb) != math.Float64bits(b.CrisisProb) {
				diffsAfter++
			}
		}
	}
	if checkedBefore < 100 {
		t.Fatalf("expected >= 100 pre-cutoff days checked, got %d", checkedBefore)
	}
	if diffsAfter == 0 {
		t.Fatalf("expected post-cutoff mutations to change post-cutoff outputs, got 0 diffs")
	}
}

func assertRegimeBitEqual(t *testing.T, a, b RegimePoint) {
	t.Helper()
	if a.Date != b.Date ||
		a.VolState != b.VolState || a.RawVolState != b.RawVolState ||
		a.TrendState != b.TrendState || a.RawTrendState != b.RawTrendState ||
		a.CorrState != b.CorrState || a.RawCorrState != b.RawCorrState ||
		a.CarryState != b.CarryState || a.RawCarryState != b.RawCarryState ||
		a.CarryAvailable != b.CarryAvailable ||
		a.ActiveFundingSymbols != b.ActiveFundingSymbols {
		t.Fatalf("state diff on %s: base=%+v mut=%+v", a.Date, a, b)
	}
	floatPairs := []struct {
		name string
		x, y float64
	}{
		{"CrisisProb", a.CrisisProb, b.CrisisProb},
		{"HamiltonHighVolProb", a.HamiltonHighVolProb, b.HamiltonHighVolProb},
		{"RV20", a.RV20, b.RV20},
		{"RV120", a.RV120, b.RV120},
		{"VolRatio", a.VolRatio, b.VolRatio},
		{"VIX", a.VIX, b.VIX},
		{"VIX3M", a.VIX3M, b.VIX3M},
		{"VIXTermSlope", a.VIXTermSlope, b.VIXTermSlope},
		{"SPY_ER20", a.SPY_ER20, b.SPY_ER20},
		{"SPY_ER60", a.SPY_ER60, b.SPY_ER60},
		{"SPY_Ret20", a.SPY_Ret20, b.SPY_Ret20},
		{"SPY_Ret60", a.SPY_Ret60, b.SPY_Ret60},
		{"SPY_Ret120", a.SPY_Ret120, b.SPY_Ret120},
		{"SPY_DD252", a.SPY_DD252, b.SPY_DD252},
		{"BTC_ER20", a.BTC_ER20, b.BTC_ER20},
		{"BTC_DD252", a.BTC_DD252, b.BTC_DD252},
		{"CorrSPYTLT60", a.CorrSPYTLT60, b.CorrSPYTLT60},
		{"CorrSPYBTC60", a.CorrSPYBTC60, b.CorrSPYBTC60},
		{"Funding7dAPRPct", a.Funding7dAPRPct, b.Funding7dAPRPct},
		{"Funding30dAPRPct", a.Funding30dAPRPct, b.Funding30dAPRPct},
		{"EquityTrend", a.RecommendedWeights.EquityTrend, b.RecommendedWeights.EquityTrend},
		{"BondDuration", a.RecommendedWeights.BondDuration, b.RecommendedWeights.BondDuration},
		{"GoldCommodity", a.RecommendedWeights.GoldCommodity, b.RecommendedWeights.GoldCommodity},
		{"CryptoMomentum", a.RecommendedWeights.CryptoMomentum, b.RecommendedWeights.CryptoMomentum},
		{"CryptoCarry", a.RecommendedWeights.CryptoCarry, b.RecommendedWeights.CryptoCarry},
		{"CashDefensive", a.RecommendedWeights.CashDefensive, b.RecommendedWeights.CashDefensive},
	}
	for _, p := range floatPairs {
		if math.Float64bits(p.x) != math.Float64bits(p.y) {
			t.Fatalf("bit-level lookahead leak on %s field %s: base=%.17g mut=%.17g", a.Date, p.name, p.x, p.y)
		}
	}
}

func TestHysteresisAndBounds(t *testing.T) {
	cfg := DefaultConfig()
	data := buildCalmThenSpikeMarketData()
	regimes, err := ComputeRegimes(data, cfg)
	if err != nil {
		t.Fatalf("ComputeRegimes failed: %v", err)
	}

	for _, r := range regimes {
		if math.IsNaN(r.CrisisProb) || math.IsInf(r.CrisisProb, 0) || r.CrisisProb < 0 || r.CrisisProb > 1 {
			t.Fatalf("CrisisProb out of [0,1] on %s: %v", r.Date, r.CrisisProb)
		}
		if math.IsNaN(r.HamiltonHighVolProb) || math.IsInf(r.HamiltonHighVolProb, 0) || r.HamiltonHighVolProb < 0 || r.HamiltonHighVolProb > 1 {
			t.Fatalf("HamiltonHighVolProb out of [0,1] on %s: %v", r.Date, r.HamiltonHighVolProb)
		}
		w := r.RecommendedWeights
		sum := w.EquityTrend + w.BondDuration + w.GoldCommodity + w.CryptoMomentum + w.CryptoCarry + w.CashDefensive
		if math.Abs(sum-1.0) > 1e-9 {
			t.Fatalf("weights do not sum to 1 on %s: sum=%.12f", r.Date, sum)
		}
		for _, v := range []float64{w.EquityTrend, w.BondDuration, w.GoldCommodity, w.CryptoMomentum, w.CryptoCarry, w.CashDefensive} {
			if v < 0 || math.IsNaN(v) {
				t.Fatalf("invalid negative/NaN weight on %s: %+v", r.Date, w)
			}
		}
	}

	oneDaySpikeIdx := 160
	if regimes[oneDaySpikeIdx].RawVolState != VolCrisis {
		t.Fatalf("expected raw state VOL_CRISIS on 1-day spike idx=%d, got %s (crisis_prob=%.3f)",
			oneDaySpikeIdx, regimes[oneDaySpikeIdx].RawVolState, regimes[oneDaySpikeIdx].CrisisProb)
	}
	if regimes[oneDaySpikeIdx].VolState == VolCrisis {
		t.Fatalf("min-dwell=3 failed to suppress 1-day crisis spike on idx=%d", oneDaySpikeIdx)
	}

	sustainedStart := 180
	if regimes[sustainedStart].VolState == VolCrisis || regimes[sustainedStart+1].VolState == VolCrisis {
		t.Fatalf("switched to VOL_CRISIS before 3-day min dwell completed")
	}
	if regimes[sustainedStart+2].VolState != VolCrisis {
		t.Fatalf("expected VOL_CRISIS on day 3 of sustained crisis idx=%d, got %s (raw=%s prob=%.3f)",
			sustainedStart+2, regimes[sustainedStart+2].VolState, regimes[sustainedStart+2].RawVolState, regimes[sustainedStart+2].CrisisProb)
	}

	hitCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitCount++
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := NewReadOnlyHTTPClient(5 * time.Second)
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("expected GET allowed, got %v", err)
	}
	_ = resp.Body.Close()
	if hitCount != 1 {
		t.Fatalf("expected 1 GET hit, got %d", hitCount)
	}

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		req, err := http.NewRequest(method, srv.URL, strings.NewReader("payload"))
		if err != nil {
			t.Fatalf("new request %s: %v", method, err)
		}
		_, err = client.Do(req)
		if !errors.Is(err, ErrNonGetMethodRefused) {
			t.Fatalf("expected ErrNonGetMethodRefused for %s, got %v", method, err)
		}
	}
	if hitCount != 1 {
		t.Fatalf("non-GET requests should never reach server; hitCount=%d", hitCount)
	}
}

func buildSyntheticMarketData(startDate string, nDays int) MarketData {
	start, _ := time.Parse("2006-01-02", startDate)
	spyBars := make([]DailyBar, 0, nDays)
	tltBars := make([]DailyBar, 0, nDays)
	vixBars := make([]DailyBar, 0, nDays)
	vix3mBars := make([]DailyBar, 0, nDays)
	btcBars := make([]DailyBar, 0, nDays)
	fundingBTC := make([]FundingPoint, 0, nDays*3)
	fundingETH := make([]FundingPoint, 0, nDays*3)
	fundingSOL := make([]FundingPoint, 0, nDays*3)

	spyP := 250.0
	tltP := 120.0
	btcP := 10000.0
	cur := start
	for len(spyBars) < nDays {
		if cur.Weekday() == time.Saturday || cur.Weekday() == time.Sunday {
			cur = cur.AddDate(0, 0, 1)
			continue
		}
		i := len(spyBars)
		d := cur.Format("2006-01-02")
		spyRet := 0.0004 + 0.007*math.Sin(float64(i)*0.13)
		tltRet := -0.0001 - 0.004*math.Sin(float64(i)*0.13) + 0.002*math.Cos(float64(i)*0.07)
		btcRet := 0.0008 + 0.025*math.Sin(float64(i)*0.19)
		vix := 15.0 + 4.0*math.Sin(float64(i)*0.05)
		vix3m := 17.5 + 3.0*math.Sin(float64(i)*0.05)
		if i >= 500 && i <= 540 {
			spyRet = -0.012 + 0.028*math.Sin(float64(i)*1.3)
			tltRet = -0.009 + 0.015*math.Sin(float64(i)*1.3)
			vix = 36.0
			vix3m = 31.0
		}
		spyP *= 1.0 + spyRet
		tltP *= 1.0 + tltRet
		btcP *= 1.0 + btcRet

		spyBars = append(spyBars, DailyBar{Date: d, Close: spyP, AdjClose: spyP})
		tltBars = append(tltBars, DailyBar{Date: d, Close: tltP, AdjClose: tltP})
		vixBars = append(vixBars, DailyBar{Date: d, Close: vix, AdjClose: vix})
		vix3mBars = append(vix3mBars, DailyBar{Date: d, Close: vix3m, AdjClose: vix3m})
		btcBars = append(btcBars, DailyBar{Date: d, Close: btcP, AdjClose: btcP})

		if d >= "2019-10-01" {
			baseRate := 0.00012 + 0.00008*math.Sin(float64(i)*0.04)
			for _, h := range []int{0, 8, 16} {
				ts := time.Date(cur.Year(), cur.Month(), cur.Day(), h, 0, 0, 0, time.UTC).UnixMilli()
				fundingBTC = append(fundingBTC, FundingPoint{Symbol: "BTCUSDT", TimeMS: ts, Date: d, Rate: baseRate})
				fundingETH = append(fundingETH, FundingPoint{Symbol: "ETHUSDT", TimeMS: ts, Date: d, Rate: baseRate * 1.05})
				fundingSOL = append(fundingSOL, FundingPoint{Symbol: "SOLUSDT", TimeMS: ts, Date: d, Rate: baseRate * 0.95})
			}
		}
		cur = cur.AddDate(0, 0, 1)
	}

	return MarketData{
		Bars: map[string][]DailyBar{
			"SPY":     spyBars,
			"TLT":     tltBars,
			"^VIX":    vixBars,
			"^VIX3M":  vix3mBars,
			"BTC-USD": btcBars,
		},
		Funding: map[string][]FundingPoint{
			"BTCUSDT": fundingBTC,
			"ETHUSDT": fundingETH,
			"SOLUSDT": fundingSOL,
		},
	}
}

func buildCalmThenSpikeMarketData() MarketData {
	n := 210
	start, _ := time.Parse("2006-01-02", "2020-01-02")
	spyBars := make([]DailyBar, 0, n)
	tltBars := make([]DailyBar, 0, n)
	vixBars := make([]DailyBar, 0, n)
	vix3mBars := make([]DailyBar, 0, n)
	btcBars := make([]DailyBar, 0, n)

	spyP := 300.0
	tltP := 140.0
	btcP := 9000.0
	cur := start
	for len(spyBars) < n {
		if cur.Weekday() == time.Saturday || cur.Weekday() == time.Sunday {
			cur = cur.AddDate(0, 0, 1)
			continue
		}
		i := len(spyBars)
		d := cur.Format("2006-01-02")
		ret := 0.0005 + 0.002*math.Sin(float64(i)*0.3)
		vix := 13.0
		vix3m := 16.0

		if i == 160 {
			ret = -0.09
			vix = 42.0
			vix3m = 34.0
		}
		if i >= 180 && i <= 185 {
			ret = -0.07
			if i == 183 {
				ret = -0.25
			}
			vix = 55.0
			if i == 183 {
				vix = 120.0
			}
			vix3m = 40.0
		}
		if i == 186 {
			ret = 0.25
			vix = 38.0
			vix3m = 36.0
		}

		spyP *= 1.0 + ret
		tltP *= 1.0 - 0.3*ret
		btcP *= 1.0 + 1.5*ret

		spyBars = append(spyBars, DailyBar{Date: d, Close: spyP, AdjClose: spyP})
		tltBars = append(tltBars, DailyBar{Date: d, Close: tltP, AdjClose: tltP})
		vixBars = append(vixBars, DailyBar{Date: d, Close: vix, AdjClose: vix})
		vix3mBars = append(vix3mBars, DailyBar{Date: d, Close: vix3m, AdjClose: vix3m})
		btcBars = append(btcBars, DailyBar{Date: d, Close: btcP, AdjClose: btcP})
		cur = cur.AddDate(0, 0, 1)
	}

	return MarketData{
		Bars: map[string][]DailyBar{
			"SPY":     spyBars,
			"TLT":     tltBars,
			"^VIX":    vixBars,
			"^VIX3M":  vix3mBars,
			"BTC-USD": btcBars,
		},
		Funding: map[string][]FundingPoint{},
	}
}

func deepCopyMarketData(in MarketData) MarketData {
	out := MarketData{
		Bars:    make(map[string][]DailyBar, len(in.Bars)),
		Funding: make(map[string][]FundingPoint, len(in.Funding)),
	}
	for k, v := range in.Bars {
		cp := make([]DailyBar, len(v))
		copy(cp, v)
		out.Bars[k] = cp
	}
	for k, v := range in.Funding {
		cp := make([]FundingPoint, len(v))
		copy(cp, v)
		out.Funding[k] = cp
	}
	return out
}
