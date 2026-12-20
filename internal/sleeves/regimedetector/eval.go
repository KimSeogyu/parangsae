package regimedetector

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

type ForwardAssetStats struct {
	Asset              string  `json:"asset"`
	HorizonDays        int     `json:"horizon_days"`
	SampleDays         int     `json:"sample_days"`
	AnnReturnPct       float64 `json:"ann_return_pct"`
	AnnRealizedVolPct  float64 `json:"ann_realized_vol_pct"`
	AnnHorizonStdPct   float64 `json:"ann_horizon_std_pct"`
	Sharpe             float64 `json:"sharpe"`
	WorstDrawdownPct   float64 `json:"worst_drawdown_pct"`
	MedianDrawdownPct  float64 `json:"median_drawdown_pct"`
}

type StateSeparationSummary struct {
	State      string                       `json:"state"`
	Days       int                          `json:"days"`
	SharePct   float64                      `json:"share_pct"`
	Forward5d  map[string]ForwardAssetStats `json:"forward_5d"`
	Forward20d map[string]ForwardAssetStats `json:"forward_20d"`
}

type AxisTransitionStats struct {
	Axis              string         `json:"axis"`
	TotalDays         int            `json:"total_days"`
	TotalFlips        int            `json:"total_flips"`
	FlipsPerYear      float64        `json:"flips_per_year"`
	AvgDwellDays      float64        `json:"avg_dwell_days"`
	MinDwellObserved  int            `json:"min_dwell_observed_days"`
	StateDayCounts    map[string]int `json:"state_day_counts"`
}

type EventAudit struct {
	EventName            string  `json:"event_name"`
	WindowStart          string  `json:"window_start"`
	WindowEnd            string  `json:"window_end"`
	VolCrisisEntryDate   string  `json:"vol_crisis_entry_date"`
	TrendDownEntryDate   string  `json:"trend_down_entry_date"`
	CorrShockEntryDate   string  `json:"corr_shock_entry_date"`
	CarryCompEntryDate   string  `json:"carry_compressed_entry_date"`
	PeakCrisisProb       float64 `json:"peak_crisis_prob"`
	PeakCrisisProbDate   string  `json:"peak_crisis_prob_date"`
	PeakVIX              float64 `json:"peak_vix"`
	PeakVIXSlope         float64 `json:"peak_vix_slope"`
	PeakCorrSPYTLT       float64 `json:"peak_corr_spy_tlt"`
	MinFunding7dAPRPct   float64 `json:"min_funding_7d_apr_pct"`
	EntrySPYPrice        float64 `json:"entry_spy_price"`
	WindowMinSPYPrice    float64 `json:"window_min_spy_price"`
	VolCrisisDaysInWin   int     `json:"vol_crisis_days_in_window"`
	CorrShockDaysInWin   int     `json:"corr_shock_days_in_window"`
	CarryCompDaysInWin   int     `json:"carry_compressed_days_in_window"`
}

type DevValidationReport struct {
	GeneratedAtUTC    string                                       `json:"generated_at_utc"`
	EvalStartDate     string                                       `json:"eval_start_date"`
	EvalEndDate       string                                       `json:"eval_end_date"`
	EvalTradingDays   int                                          `json:"eval_trading_days"`
	HoldoutRows       int                                          `json:"holdout_rows"`
	Transitions       map[string]AxisTransitionStats               `json:"transitions"`
	SeparationByAxis  map[string]map[string]StateSeparationSummary `json:"separation_by_axis"`
	EventAudits       []EventAudit                                 `json:"event_audits"`
	CacheManifestSHA  string                                       `json:"cache_manifest_sha256"`
}

type LiveSnapshotReport struct {
	SnapshotUTC       string                    `json:"snapshot_utc"`
	SnapshotDate      string                    `json:"snapshot_date"`
	EquityAsOfDate    string                    `json:"equity_as_of_date"`
	CryptoAsOfDate    string                    `json:"crypto_as_of_date"`
	Regime            RegimePoint               `json:"regime"`
	LiveBasisDetails  map[string]LiveBasisPoint `json:"live_basis_details"`
	RecentHistory5d   []RegimePoint             `json:"recent_history_5d"`
}

func EvaluateDevRegimes(data MarketData, regimes []RegimePoint, cfg Config, holdoutRows int, manifestSHA string) DevValidationReport {
	evalIndices := make([]int, 0, len(regimes))
	for i, r := range regimes {
		if r.Date >= DevStartDate && r.Date <= DevEndDate {
			evalIndices = append(evalIndices, i)
		}
	}

	dates := make([]string, len(regimes))
	for i, r := range regimes {
		dates[i] = r.Date
	}

	evalAssets := []string{"SPY", "TLT", "GLD", "DBC", "BTC-USD"}
	assetPrices := make(map[string][]float64, len(evalAssets))
	assetRets := make(map[string][]float64, len(evalAssets))
	for _, sym := range evalAssets {
		aligned := alignPricesCausal(dates, sortBarsCopy(data.Bars[sym]), true)
		assetPrices[sym] = aligned
		assetRets[sym] = computeSimpleReturns(aligned)
	}

	sortedFunding := make(map[string][]FundingPoint, len(cfg.FundingSymbols))
	for _, sym := range cfg.FundingSymbols {
		sortedFunding[sym] = sortFundingCopy(data.Funding[sym])
	}

	transitions := map[string]AxisTransitionStats{
		"axis1_vol":   computeAxisTransitions("axis1_vol", regimes, evalIndices, func(r RegimePoint) string { return string(r.VolState) }),
		"axis2_trend": computeAxisTransitions("axis2_trend", regimes, evalIndices, func(r RegimePoint) string { return string(r.TrendState) }),
		"axis3_corr":  computeAxisTransitions("axis3_corr", regimes, evalIndices, func(r RegimePoint) string { return string(r.CorrState) }),
		"axis4_carry": computeAxisTransitions("axis4_carry", regimes, evalIndices, func(r RegimePoint) string { return string(r.CarryState) }),
	}

	axes := []struct {
		name      string
		states    []string
		extractor func(RegimePoint) string
	}{
		{
			name:      "axis1_vol",
			states:    []string{string(VolCalm), string(VolElevated), string(VolCrisis)},
			extractor: func(r RegimePoint) string { return string(r.VolState) },
		},
		{
			name:      "axis2_trend",
			states:    []string{string(TrendUp), string(ChopMR), string(TrendDown)},
			extractor: func(r RegimePoint) string { return string(r.TrendState) },
		},
		{
			name:      "axis3_corr",
			states:    []string{string(CorrDiversified), string(CorrInflationShock), string(CorrRiskOffConvergence)},
			extractor: func(r RegimePoint) string { return string(r.CorrState) },
		},
		{
			name:      "axis4_carry",
			states:    []string{string(CarryRich), string(CarryNeutral), string(CarryCompressed), string(CarryUnavailable)},
			extractor: func(r RegimePoint) string { return string(r.CarryState) },
		},
	}

	separation := make(map[string]map[string]StateSeparationSummary, len(axes))
	totalEvalDays := len(evalIndices)
	for _, ax := range axes {
		axMap := make(map[string]StateSeparationSummary, len(ax.states))
		for _, st := range ax.states {
			stateIdx := make([]int, 0)
			for _, idx := range evalIndices {
				if ax.extractor(regimes[idx]) == st {
					stateIdx = append(stateIdx, idx)
				}
			}
			share := 0.0
			if totalEvalDays > 0 {
				share = (float64(len(stateIdx)) / float64(totalEvalDays)) * 100.0
			}
			f5 := make(map[string]ForwardAssetStats, len(evalAssets)+1)
			f20 := make(map[string]ForwardAssetStats, len(evalAssets)+1)
			for _, sym := range evalAssets {
				f5[sym] = computeForwardPriceStats(sym, stateIdx, len(regimes), 5, assetPrices[sym], assetRets[sym])
				f20[sym] = computeForwardPriceStats(sym, stateIdx, len(regimes), 20, assetPrices[sym], assetRets[sym])
			}
			f5["CRYPTO_CARRY"] = computeForwardCarryStats(stateIdx, dates, 5, sortedFunding, cfg.FundingSymbols)
			f20["CRYPTO_CARRY"] = computeForwardCarryStats(stateIdx, dates, 20, sortedFunding, cfg.FundingSymbols)

			axMap[st] = StateSeparationSummary{
				State:      st,
				Days:       len(stateIdx),
				SharePct:   round4(share),
				Forward5d:  f5,
				Forward20d: f20,
			}
		}
		separation[ax.name] = axMap
	}

	audits := []EventAudit{
		auditEventWindow("2018-02 Volmageddon", "2018-01-25", "2018-03-15", regimes, assetPrices["SPY"]),
		auditEventWindow("2020-02/03 COVID Crash", "2020-02-01", "2020-04-30", regimes, assetPrices["SPY"]),
		auditEventWindow("2022 Inflation/Rate-Hike Bear", "2022-01-01", "2022-12-31", regimes, assetPrices["SPY"]),
		auditEventWindow("2022-11 FTX Crypto Crisis", "2022-11-01", "2022-12-15", regimes, assetPrices["SPY"]),
	}

	evalStart, evalEnd := "", ""
	if len(evalIndices) > 0 {
		evalStart = regimes[evalIndices[0]].Date
		evalEnd = regimes[evalIndices[len(evalIndices)-1]].Date
	}

	return DevValidationReport{
		GeneratedAtUTC:   time.Now().UTC().Format(time.RFC3339),
		EvalStartDate:    evalStart,
		EvalEndDate:      evalEnd,
		EvalTradingDays:  totalEvalDays,
		HoldoutRows:      holdoutRows,
		Transitions:      transitions,
		SeparationByAxis: separation,
		EventAudits:      audits,
		CacheManifestSHA: manifestSHA,
	}
}

func computeAxisTransitions(axis string, regimes []RegimePoint, evalIndices []int, extract func(RegimePoint) string) AxisTransitionStats {
	counts := make(map[string]int)
	if len(evalIndices) == 0 {
		return AxisTransitionStats{Axis: axis, StateDayCounts: counts}
	}
	prev := extract(regimes[evalIndices[0]])
	counts[prev]++
	flips := 0
	dwells := make([]int, 0)
	curDwell := 1

	for k := 1; k < len(evalIndices); k++ {
		st := extract(regimes[evalIndices[k]])
		counts[st]++
		if st != prev {
			dwells = append(dwells, curDwell)
			flips++
			prev = st
			curDwell = 1
		} else {
			curDwell++
		}
	}
	dwells = append(dwells, curDwell)

	years := float64(len(evalIndices)) / 252.0
	flipsPerYear := 0.0
	if years > 0 {
		flipsPerYear = float64(flips) / years
	}
	sumDwell := 0
	minDwell := math.MaxInt
	for _, d := range dwells {
		sumDwell += d
		if d < minDwell {
			minDwell = d
		}
	}
	avgDwell := float64(sumDwell) / float64(len(dwells))
	if minDwell == math.MaxInt {
		minDwell = 0
	}

	return AxisTransitionStats{
		Axis:             axis,
		TotalDays:        len(evalIndices),
		TotalFlips:       flips,
		FlipsPerYear:     round4(flipsPerYear),
		AvgDwellDays:     round4(avgDwell),
		MinDwellObserved: minDwell,
		StateDayCounts:   counts,
	}
}

func computeForwardPriceStats(sym string, indices []int, totalLen, horizon int, prices, rets []float64) ForwardAssetStats {
	var fwdRets []float64
	var fwdVols []float64
	var fwdDDs []float64

	for _, t := range indices {
		end := t + horizon
		if end >= totalLen {
			continue
		}
		if prices[t] <= 0 || prices[end] <= 0 {
			continue
		}
		hRet := prices[end]/prices[t] - 1.0
		fwdRets = append(fwdRets, hRet)

		var stepRets []float64
		peak := prices[t]
		maxDD := 0.0
		for k := t + 1; k <= end; k++ {
			if !math.IsNaN(rets[k]) {
				stepRets = append(stepRets, rets[k])
			}
			if prices[k] > peak {
				peak = prices[k]
			}
			if peak > 0 {
				dd := prices[k]/peak - 1.0
				if dd < maxDD {
					maxDD = dd
				}
			}
		}
		fwdDDs = append(fwdDDs, maxDD)
		if len(stepRets) >= 2 {
			fwdVols = append(fwdVols, sampleStd(stepRets)*math.Sqrt(252.0))
		}
	}

	return aggregateForwardStats(sym, horizon, fwdRets, fwdVols, fwdDDs)
}

func computeForwardCarryStats(indices []int, dates []string, horizon int, sortedFunding map[string][]FundingPoint, symbols []string) ForwardAssetStats {
	var fwdRets []float64
	var fwdVols []float64
	var fwdDDs []float64

	for _, t := range indices {
		end := t + horizon
		if end >= len(dates) {
			continue
		}
		startMS := endOfDayUTCMS(dates[t])
		endMS := endOfDayUTCMS(dates[end])

		symReturns := make([]float64, 0, len(symbols))
		symMinDDs := make([]float64, 0, len(symbols))
		dailyBuckets := make(map[string][]float64)

		for _, sym := range symbols {
			pts := sortedFunding[sym]
			lo := sort.Search(len(pts), func(i int) bool { return pts[i].TimeMS > startMS })
			hi := sort.Search(len(pts), func(i int) bool { return pts[i].TimeMS > endMS })
			if hi <= lo {
				continue
			}
			cum := 0.0
			peak := 0.0
			maxDD := 0.0
			for k := lo; k < hi; k++ {
				cum += pts[k].Rate
				if cum > peak {
					peak = cum
				}
				dd := cum - peak
				if dd < maxDD {
					maxDD = dd
				}
				dailyBuckets[pts[k].Date] = append(dailyBuckets[pts[k].Date], pts[k].Rate)
			}
			symReturns = append(symReturns, cum)
			symMinDDs = append(symMinDDs, maxDD)
		}
		if len(symReturns) == 0 {
			continue
		}
		fwdRets = append(fwdRets, meanSlice(symReturns))
		fwdDDs = append(fwdDDs, meanSlice(symMinDDs))

		dailyVals := make([]float64, 0, len(dailyBuckets))
		for _, rates := range dailyBuckets {
			sum := 0.0
			for _, r := range rates {
				sum += r
			}
			dailyVals = append(dailyVals, sum/float64(len(symReturns)))
		}
		if len(dailyVals) >= 2 {
			fwdVols = append(fwdVols, sampleStd(dailyVals)*math.Sqrt(252.0))
		}
	}

	return aggregateForwardStats("CRYPTO_CARRY", horizon, fwdRets, fwdVols, fwdDDs)
}

func aggregateForwardStats(asset string, horizon int, fwdRets, fwdVols, fwdDDs []float64) ForwardAssetStats {
	n := len(fwdRets)
	if n == 0 {
		return ForwardAssetStats{Asset: asset, HorizonDays: horizon}
	}
	scale := 252.0 / float64(horizon)
	meanRet := meanSlice(fwdRets)
	annRet := meanRet * scale * 100.0
	stdRet := sampleStd(fwdRets)
	annHorStd := stdRet * math.Sqrt(scale) * 100.0
	annRealVol := 0.0
	if len(fwdVols) > 0 {
		annRealVol = meanSlice(fwdVols) * 100.0
	}
	sharpe := 0.0
	if stdRet > 1e-12 {
		sharpe = (meanRet / stdRet) * math.Sqrt(scale)
	}
	worstDD := 0.0
	for _, dd := range fwdDDs {
		if dd < worstDD {
			worstDD = dd
		}
	}
	medDD := medianSlice(fwdDDs)
	return ForwardAssetStats{
		Asset:             asset,
		HorizonDays:       horizon,
		SampleDays:        n,
		AnnReturnPct:      round4(annRet),
		AnnRealizedVolPct: round4(annRealVol),
		AnnHorizonStdPct:  round4(annHorStd),
		Sharpe:            round4(sharpe),
		WorstDrawdownPct:  round4(worstDD * 100.0),
		MedianDrawdownPct: round4(medDD * 100.0),
	}
}

func auditEventWindow(name, startDate, endDate string, regimes []RegimePoint, spyPrices []float64) EventAudit {
	a := EventAudit{
		EventName:          name,
		WindowStart:        startDate,
		WindowEnd:          endDate,
		PeakCorrSPYTLT:     -2.0,
		MinFunding7dAPRPct: math.Inf(1),
		WindowMinSPYPrice:  math.Inf(1),
	}
	foundCarry := false
	for i, r := range regimes {
		if r.Date < startDate || r.Date > endDate {
			continue
		}
		if spyPrices[i] > 0 && spyPrices[i] < a.WindowMinSPYPrice {
			a.WindowMinSPYPrice = spyPrices[i]
		}
		if r.CrisisProb > a.PeakCrisisProb {
			a.PeakCrisisProb = r.CrisisProb
			a.PeakCrisisProbDate = r.Date
		}
		if r.VIX > a.PeakVIX {
			a.PeakVIX = r.VIX
		}
		if r.VIXTermSlope > a.PeakVIXSlope {
			a.PeakVIXSlope = r.VIXTermSlope
		}
		if r.CorrSPYTLT60 > a.PeakCorrSPYTLT {
			a.PeakCorrSPYTLT = r.CorrSPYTLT60
		}
		if r.CarryAvailable {
			foundCarry = true
			if r.Funding7dAPRPct < a.MinFunding7dAPRPct {
				a.MinFunding7dAPRPct = r.Funding7dAPRPct
			}
		}
		if r.VolState == VolCrisis {
			a.VolCrisisDaysInWin++
			if a.VolCrisisEntryDate == "" {
				a.VolCrisisEntryDate = r.Date
				a.EntrySPYPrice = spyPrices[i]
			}
		}
		if r.TrendState == TrendDown && a.TrendDownEntryDate == "" {
			a.TrendDownEntryDate = r.Date
		}
		if r.CorrState == CorrInflationShock {
			a.CorrShockDaysInWin++
			if a.CorrShockEntryDate == "" {
				a.CorrShockEntryDate = r.Date
			}
		}
		if r.CarryState == CarryCompressed {
			a.CarryCompDaysInWin++
			if a.CarryCompEntryDate == "" {
				a.CarryCompEntryDate = r.Date
			}
		}
	}
	if !foundCarry || math.IsInf(a.MinFunding7dAPRPct, 0) {
		a.MinFunding7dAPRPct = 0
	}
	if math.IsInf(a.WindowMinSPYPrice, 0) {
		a.WindowMinSPYPrice = 0
	}
	if a.PeakCorrSPYTLT < -1.5 {
		a.PeakCorrSPYTLT = 0
	}
	a.PeakCrisisProb = round4(a.PeakCrisisProb)
	a.PeakVIX = round4(a.PeakVIX)
	a.PeakVIXSlope = round4(a.PeakVIXSlope)
	a.PeakCorrSPYTLT = round4(a.PeakCorrSPYTLT)
	a.MinFunding7dAPRPct = round4(a.MinFunding7dAPRPct)
	a.EntrySPYPrice = round4(a.EntrySPYPrice)
	a.WindowMinSPYPrice = round4(a.WindowMinSPYPrice)
	return a
}

func ComputeLiveSnapshot(data MarketData, cfg Config, asOfUTC time.Time) (LiveSnapshotReport, error) {
	regimes, err := ComputeRegimes(data, cfg)
	if err != nil {
		return LiveSnapshotReport{}, err
	}
	latest := regimes[len(regimes)-1]
	equityAsOf := latest.Date

	sortedFunding := make(map[string][]FundingPoint, len(cfg.FundingSymbols))
	cursors := make(map[string]int, len(cfg.FundingSymbols))
	for _, sym := range cfg.FundingSymbols {
		sortedFunding[sym] = sortFundingCopy(data.Funding[sym])
		cursors[sym] = 0
	}
	f7, f30, activeSyms, hasCarry := causalFundingMetrics(sortedFunding, cursors, cfg.FundingSymbols, asOfUTC.UnixMilli())

	avgBasisBps, hasLiveBasis := averageLiveBasisBps(data.LiveBasis, cfg.FundingSymbols)

	if hasCarry {
		latest.CarryAvailable = true
		latest.Funding7dAPRPct = f7
		latest.Funding30dAPRPct = f30
		latest.ActiveFundingSymbols = activeSyms
		latest.HasLiveBasis = hasLiveBasis
		latest.AvgBasisBps = avgBasisBps
		latest.RawCarryState = classifyCarryRegime(true, f7, f30, hasLiveBasis, avgBasisBps, cfg)
		if latest.CarryState == CarryUnavailable {
			latest.CarryState = latest.RawCarryState
		}
		latest.RecommendedWeights = RecommendWeights(latest.VolState, latest.TrendState, latest.CorrState, latest.CarryState, latest.CrisisProb)
	}

	cryptoAsOf := asOfUTC.UTC().Format("2006-01-02")
	if btcBars := sortBarsCopy(data.Bars["BTC-USD"]); len(btcBars) > 0 {
		cryptoAsOf = btcBars[len(btcBars)-1].Date
	}

	startHist := len(regimes) - 5
	if startHist < 0 {
		startHist = 0
	}
	recent := make([]RegimePoint, len(regimes)-startHist)
	copy(recent, regimes[startHist:])

	return LiveSnapshotReport{
		SnapshotUTC:      asOfUTC.UTC().Format(time.RFC3339),
		SnapshotDate:     asOfUTC.UTC().Format("2006-01-02"),
		EquityAsOfDate:   equityAsOf,
		CryptoAsOfDate:   cryptoAsOf,
		Regime:           latest,
		LiveBasisDetails: data.LiveBasis,
		RecentHistory5d:  recent,
	}, nil
}

func WriteDevRegimesCSV(path string, regimes []RegimePoint) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	w := csv.NewWriter(f)
	header := []string{
		"date",
		"vol_state", "raw_vol_state", "crisis_prob", "hamilton_high_vol_prob",
		"rv_20d", "rv_120d", "vol_ratio", "vix", "vix3m", "vix_term_slope",
		"trend_state", "raw_trend_state", "spy_er_20d", "spy_er_60d",
		"spy_ret_20d", "spy_ret_60d", "spy_ret_120d", "spy_dd_252d", "btc_er_20d", "btc_dd_252d",
		"corr_state", "raw_corr_state", "corr_spy_tlt_60d", "corr_spy_btc_60d",
		"carry_state", "raw_carry_state", "carry_available", "funding_7d_apr_pct", "funding_30d_apr_pct", "active_funding_symbols",
		"w_equity_trend", "w_bond_duration", "w_gold_commodity", "w_crypto_momentum", "w_crypto_carry", "w_cash_defensive",
	}
	if err := w.Write(header); err != nil {
		return err
	}

	for _, r := range regimes {
		if r.Date < DevStartDate || r.Date > DevEndDate {
			continue
		}
		rec := []string{
			r.Date,
			string(r.VolState), string(r.RawVolState), fmtFloat(r.CrisisProb), fmtFloat(r.HamiltonHighVolProb),
			fmtFloat(r.RV20), fmtFloat(r.RV120), fmtFloat(r.VolRatio), fmtFloat(r.VIX), fmtFloat(r.VIX3M), fmtFloat(r.VIXTermSlope),
			string(r.TrendState), string(r.RawTrendState), fmtFloat(r.SPY_ER20), fmtFloat(r.SPY_ER60),
			fmtFloat(r.SPY_Ret20), fmtFloat(r.SPY_Ret60), fmtFloat(r.SPY_Ret120), fmtFloat(r.SPY_DD252), fmtFloat(r.BTC_ER20), fmtFloat(r.BTC_DD252),
			string(r.CorrState), string(r.RawCorrState), fmtFloat(r.CorrSPYTLT60), fmtFloat(r.CorrSPYBTC60),
			string(r.CarryState), string(r.RawCarryState), strconv.FormatBool(r.CarryAvailable), fmtFloat(r.Funding7dAPRPct), fmtFloat(r.Funding30dAPRPct), strconv.Itoa(r.ActiveFundingSymbols),
			fmtFloat(r.RecommendedWeights.EquityTrend), fmtFloat(r.RecommendedWeights.BondDuration), fmtFloat(r.RecommendedWeights.GoldCommodity),
			fmtFloat(r.RecommendedWeights.CryptoMomentum), fmtFloat(r.RecommendedWeights.CryptoCarry), fmtFloat(r.RecommendedWeights.CashDefensive),
		}
		if err := w.Write(rec); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

func WriteJSONFile(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o644)
}

func FormatLiveSnapshotMarkdown(rep LiveSnapshotReport) string {
	r := rep.Regime
	var b strings.Builder
	fmt.Fprintf(&b, "# Live 4-Axis Institutional Regime Readout (%s)\n\n", rep.SnapshotDate)
	fmt.Fprintf(&b, "- Snapshot UTC: `%s`\n", rep.SnapshotUTC)
	fmt.Fprintf(&b, "- US Equity / VIX As-Of Close: `%s`\n", rep.EquityAsOfDate)
	fmt.Fprintf(&b, "- Crypto Spot / Funding As-Of: `%s`\n", rep.CryptoAsOfDate)
	fmt.Fprintf(&b, "- Mode: Read-Only Live Snapshot (isolated from `dev_cache/`)\n\n")

	fmt.Fprintf(&b, "## 4-Axis Regime Vector\n\n")
	fmt.Fprintf(&b, "| Axis | Committed State | Raw State | Key Causal Diagnostics |\n")
	fmt.Fprintf(&b, "| --- | --- | --- | --- |\n")
	fmt.Fprintf(&b, "| Axis 1 — Volatility | `%s` | `%s` | `crisis_prob=%.3f`, `hamilton_p_high=%.3f`, `VIX=%.2f`, `VIX/VIX3M=%.3f`, `RV20/RV120=%.2f` (`%.1f%%`/`%.1f%%`) |\n",
		r.VolState, r.RawVolState, r.CrisisProb, r.HamiltonHighVolProb, r.VIX, r.VIXTermSlope, r.VolRatio, r.RV20*100, r.RV120*100)
	fmt.Fprintf(&b, "| Axis 2 — Trend vs Chop | `%s` | `%s` | `SPY ER20=%.3f`, `ER60=%.3f`, `Ret20/60/120=%+.1f%%/%+.1f%%/%+.1f%%`, `SPY DD252=%.1f%%`, `BTC DD252=%.1f%%` |\n",
		r.TrendState, r.RawTrendState, r.SPY_ER20, r.SPY_ER60, r.SPY_Ret20*100, r.SPY_Ret60*100, r.SPY_Ret120*100, r.SPY_DD252*100, r.BTC_DD252*100)
	fmt.Fprintf(&b, "| Axis 3 — Cross-Asset Corr | `%s` | `%s` | `corr60(SPY,TLT)=%+.3f`, `corr60(SPY,BTC)=%+.3f` |\n",
		r.CorrState, r.RawCorrState, r.CorrSPYTLT60, r.CorrSPYBTC60)
	fmt.Fprintf(&b, "| Axis 4 — Crypto Carry | `%s` | `%s` | `Funding 7d=%.2f%% APR`, `30d=%.2f%% APR`, `Live Basis=%+.2f bps` (`%d` symbols) |\n\n",
		r.CarryState, r.RawCarryState, r.Funding7dAPRPct, r.Funding30dAPRPct, r.AvgBasisBps, r.ActiveFundingSymbols)

	fmt.Fprintf(&b, "## Live Binance USD-M Perp Basis\n\n")
	fmt.Fprintf(&b, "| Symbol | Mark Price | Index Price | Basis (bps) | Last 8h Funding (APR%%) |\n")
	fmt.Fprintf(&b, "| --- | ---: | ---: | ---: | ---: |\n")
	syms := make([]string, 0, len(rep.LiveBasisDetails))
	for sym := range rep.LiveBasisDetails {
		syms = append(syms, sym)
	}
	sort.Strings(syms)
	for _, sym := range syms {
		bp := rep.LiveBasisDetails[sym]
		fmt.Fprintf(&b, "| `%s` | %.2f | %.2f | %+.2f | %+.2f%% |\n",
			bp.Symbol, bp.MarkPrice, bp.IndexPrice, bp.BasisBps, bp.LastFundingRate*1095.0*100.0)
	}
	fmt.Fprintf(&b, "\n")

	w := r.RecommendedWeights
	fmt.Fprintf(&b, "## Recommended Sleeve Risk Weights\n\n")
	fmt.Fprintf(&b, "| Sleeve | Weight |\n")
	fmt.Fprintf(&b, "| --- | ---: |\n")
	fmt.Fprintf(&b, "| Equity Trend (`SPY/QQQ`) | %.1f%% |\n", w.EquityTrend*100)
	fmt.Fprintf(&b, "| Bond Duration (`TLT/IEF`) | %.1f%% |\n", w.BondDuration*100)
	fmt.Fprintf(&b, "| Gold & Commodity (`GLD/DBC`) | %.1f%% |\n", w.GoldCommodity*100)
	fmt.Fprintf(&b, "| Crypto Momentum (`BTC/ETH`) | %.1f%% |\n", w.CryptoMomentum*100)
	fmt.Fprintf(&b, "| Crypto Carry (`USD-M Funding`) | %.1f%% |\n", w.CryptoCarry*100)
	fmt.Fprintf(&b, "| Cash / Defensive (`T-Bill`) | %.1f%% |\n", w.CashDefensive*100)
	return b.String()
}

func fmtFloat(v float64) string {
	return strconv.FormatFloat(v, 'f', 6, 64)
}

func round4(v float64) float64 {
	return math.Round(v*10000.0) / 10000.0
}

func meanSlice(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	sum := 0.0
	for _, v := range xs {
		sum += v
	}
	return sum / float64(len(xs))
}

func sampleStd(xs []float64) float64 {
	if len(xs) < 2 {
		return 0
	}
	m := meanSlice(xs)
	s := 0.0
	for _, v := range xs {
		d := v - m
		s += d * d
	}
	return math.Sqrt(s / float64(len(xs)-1))
}

func medianSlice(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	cp := make([]float64, len(xs))
	copy(cp, xs)
	sort.Float64s(cp)
	mid := len(cp) / 2
	if len(cp)%2 == 1 {
		return cp[mid]
	}
	return 0.5 * (cp[mid-1] + cp[mid])
}
