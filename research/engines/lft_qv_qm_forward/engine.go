package lftqvqm

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const StrategyModeID = "LFT_QV_QM_SMART_QUARTERLY"

func ComputeSourceHashes(moduleDir string) (map[string]string, string, error) {
	hashes := make(map[string]string)
	var files []string
	err := filepath.WalkDir(moduleDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasSuffix(d.Name(), ".go") {
			rel, err := filepath.Rel(moduleDir, path)
			if err != nil {
				return err
			}
			files = append(files, rel)
		}
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	sort.Strings(files)
	combined := sha256.New()
	for _, rel := range files {
		raw, err := os.ReadFile(filepath.Join(moduleDir, rel))
		if err != nil {
			return nil, "", err
		}
		sum := sha256.Sum256(raw)
		hexStr := hex.EncodeToString(sum[:])
		hashes[rel] = hexStr
		combined.Write([]byte(rel))
		combined.Write([]byte(":"))
		combined.Write([]byte(hexStr))
		combined.Write([]byte("\n"))
	}
	return hashes, hex.EncodeToString(combined.Sum(nil)), nil
}

func ReadForwardLedger(ledgerPath string) ([]LiveAllocationSnapshot, error) {
	f, err := os.Open(ledgerPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	var rows []LiveAllocationSnapshot
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var row LiveAllocationSnapshot
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return nil, fmt.Errorf("corrupt ledger row: %w", err)
		}
		rows = append(rows, row)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return rows, nil
}

func snapshotFilePath(outDir, asOfDate string) string {
	dateTag := strings.ReplaceAll(asOfDate, "-", "_")
	return filepath.Join(outDir, fmt.Sprintf("latest_allocation_%s.json", dateTag))
}

func writeSnapshotIfNeeded(snapPath string, snap LiveAllocationSnapshot, appended bool) error {
	if !appended {
		if _, err := os.Stat(snapPath); err == nil {
			return nil
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	rawJSON, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(snapPath, append(rawJSON, '\n'), 0o644)
}

func AppendForwardLedgerIdempotent(ledgerPath string, snapshot *LiveAllocationSnapshot) (bool, error) {
	if snapshot == nil || snapshot.AsOfDate == "" {
		return false, errors.New("snapshot missing as_of_date")
	}
	rows, err := ReadForwardLedger(ledgerPath)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if row.AsOfDate == snapshot.AsOfDate {
			*snapshot = row
			return false, nil
		}
	}
	snapshot.ForwardPaperDay = len(rows)
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(ledgerPath), 0o755); err != nil {
		return false, err
	}
	f, err := os.OpenFile(ledgerPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return false, err
	}
	defer f.Close()
	if _, err := f.Write(append(raw, '\n')); err != nil {
		return false, err
	}
	return true, nil
}

func ShouldRebalance(priorRows []LiveAllocationSnapshot, lastBarDate string, forceRebalance bool) bool {
	if len(priorRows) == 0 || forceRebalance {
		return true
	}
	prior := priorRows[len(priorRows)-1]
	if len(lastBarDate) < 7 {
		return false
	}
	month := lastBarDate[:7]
	if IsSmartQuarterlyMonthEnd(lastBarDate) && prior.LastRebalanceMonth != month {
		return true
	}
	return false
}

func extractLatestRFAnnual(irxBars []DailyBar) float64 {
	if len(irxBars) == 0 {
		return 0.0
	}
	raw := irxBars[len(irxBars)-1].Close
	if math.IsNaN(raw) || math.IsInf(raw, 0) || raw < 0 {
		return 0.0
	}
	rate := raw / 100.0
	if rate > 0.25 {
		rate = 0.25
	}
	return rate
}

func barReturnBetween(bars []DailyBar, prevDate, curDate string) float64 {
	if prevDate == "" || curDate == "" || curDate <= prevDate || len(bars) == 0 {
		return 0.0
	}
	var prevAdj float64
	var curAdj float64
	for _, b := range bars {
		if b.AdjClose <= 0 || math.IsNaN(b.AdjClose) || math.IsInf(b.AdjClose, 0) {
			continue
		}
		if b.Date <= prevDate {
			prevAdj = b.AdjClose
		}
		if b.Date <= curDate {
			curAdj = b.AdjClose
		}
	}
	if prevAdj <= 0 || curAdj <= 0 {
		return 0.0
	}
	return curAdj/prevAdj - 1.0
}

func calendarDaysBetween(d1, d2 string) float64 {
	t1, err1 := time.Parse("2006-01-02", d1)
	t2, err2 := time.Parse("2006-01-02", d2)
	if err1 != nil || err2 != nil || !t2.After(t1) {
		return 0
	}
	return t2.Sub(t1).Hours() / 24.0
}

func weightSum(w map[string]float64) float64 {
	s := 0.0
	for _, v := range w {
		s += v
	}
	return s
}

func cloneWeights(w map[string]float64) map[string]float64 {
	out := make(map[string]float64, len(w))
	for k, v := range w {
		out[k] = v
	}
	return out
}

func computeTurnover(oldW, newW map[string]float64) float64 {
	keys := make(map[string]bool, len(oldW)+len(newW))
	for k := range oldW {
		keys[k] = true
	}
	for k := range newW {
		keys[k] = true
	}
	diffSum := 0.0
	for k := range keys {
		diffSum += math.Abs(newW[k] - oldW[k])
	}
	oldCash := 1.0 - weightSum(oldW)
	newCash := 1.0 - weightSum(newW)
	diffSum += math.Abs(newCash - oldCash)
	return 0.5 * diffSum
}

func markPortfolioStep(
	prevEq float64,
	oldW map[string]float64,
	newW map[string]float64,
	barsBySym map[string][]DailyBar,
	prevDate, curDate string,
	rfAnnual float64,
	costBpsRT float64,
) (float64, float64, float64) {
	if prevEq <= 0 {
		return 0, 0, 0
	}
	if curDate <= prevDate {
		to := computeTurnover(oldW, newW)
		cost := prevEq * to * (costBpsRT / 10000.0)
		newEq := prevEq - cost
		errVal := math.Abs((newEq - prevEq) + cost)
		return newEq, to, errVal
	}
	rfRet := rfAnnual * (calendarDaysBetween(prevDate, curDate) / 365.0)
	portRet := 0.0
	invested := 0.0
	for sym, w := range oldW {
		invested += w
		portRet += w * barReturnBetween(barsBySym[sym], prevDate, curDate)
	}
	cashW := 1.0 - invested
	portRet += cashW * rfRet
	eqGross := prevEq * (1.0 + portRet)

	to := computeTurnover(oldW, newW)
	cost := eqGross * to * (costBpsRT / 10000.0)
	newEq := eqGross - cost

	expectedDelta := prevEq*portRet - cost
	actualDelta := newEq - prevEq
	conserveErr := math.Abs(actualDelta - expectedDelta)
	return newEq, to, conserveErr
}

func unionHeldSymbols(prior LiveAllocationSnapshot) []string {
	set := make(map[string]bool)
	for sym := range prior.IdioVolWeights {
		set[sym] = true
	}
	for sym := range prior.EWWeights {
		set[sym] = true
	}
	for sym := range prior.SMA12MWeights {
		set[sym] = true
	}
	out := make([]string, 0, len(set))
	for sym := range set {
		out = append(out, sym)
	}
	sort.Strings(out)
	return out
}

func RunMTMUpdateFromProvider(
	provider PriceProvider,
	prior LiveAllocationSnapshot,
	asOfDate string,
	moduleDir string,
) (LiveAllocationSnapshot, error) {
	asOfT, err := time.Parse("2006-01-02", asOfDate)
	if err != nil {
		return LiveAllocationSnapshot{}, fmt.Errorf("invalid as-of date %q: %w", asOfDate, err)
	}
	spyStart := asOfT.AddDate(0, 0, -450).Format("2006-01-02")
	shortStart := asOfT.AddDate(0, 0, -120).Format("2006-01-02")

	spyBars, err := provider.FetchDailyBars("SPY", spyStart, asOfDate)
	if err != nil || len(spyBars) == 0 {
		return LiveAllocationSnapshot{}, fmt.Errorf("mtm fetch SPY failed: %w", err)
	}
	lastBarDate := spyBars[len(spyBars)-1].Date
	spyClose, spySMA, spyOK := ComputeSMA(spyBars, 252)
	spyAbove := spyOK && spyClose > spySMA

	irxBars, err := provider.FetchDailyBars("^IRX", shortStart, asOfDate)
	rfAnnual := prior.AuditStats.RFAnnual
	if err == nil && len(irxBars) > 0 {
		rfAnnual = extractLatestRFAnnual(irxBars)
	}

	held := unionHeldSymbols(prior)
	barsBySym := make(map[string][]DailyBar, len(held)+1)
	barsBySym["SPY"] = spyBars
	failed := []string{}
	for _, sym := range held {
		bars, ferr := provider.FetchDailyBars(sym, shortStart, asOfDate)
		if ferr != nil || len(bars) == 0 {
			failed = append(failed, sym)
			continue
		}
		barsBySym[sym] = bars
	}

	newIdioW := cloneWeights(prior.IdioVolWeights)
	newEWW := cloneWeights(prior.EWWeights)
	newSMAW := make(map[string]float64)
	if spyAbove {
		newSMAW = cloneWeights(prior.IdioVolWeights)
	}

	prevDate := prior.LastMarketBarDate
	eqIdio10, toIdio, e1 := markPortfolioStep(prior.EquityIdio10bp, prior.IdioVolWeights, newIdioW, barsBySym, prevDate, lastBarDate, rfAnnual, 10.0)
	eqIdio20, _, e2 := markPortfolioStep(prior.EquityIdio20bp, prior.IdioVolWeights, newIdioW, barsBySym, prevDate, lastBarDate, rfAnnual, 20.0)
	eqEW10, toEW, e3 := markPortfolioStep(prior.EquityEW10bp, prior.EWWeights, newEWW, barsBySym, prevDate, lastBarDate, rfAnnual, 10.0)
	eqEW20, _, e4 := markPortfolioStep(prior.EquityEW20bp, prior.EWWeights, newEWW, barsBySym, prevDate, lastBarDate, rfAnnual, 20.0)
	eqSMA20, toSMA, e5 := markPortfolioStep(prior.EquitySMA12M20bp, prior.SMA12MWeights, newSMAW, barsBySym, prevDate, lastBarDate, rfAnnual, 20.0)

	spyRet := barReturnBetween(spyBars, prevDate, lastBarDate)
	rfRet := 0.0
	if lastBarDate > prevDate {
		rfRet = rfAnnual * (calendarDaysBetween(prevDate, lastBarDate) / 365.0)
	}
	spyEq := prior.SPYEquity * (1.0 + spyRet)
	rfEq := prior.RFEquity * (1.0 + rfRet)

	maxErr := prior.MaxConserveErr
	for _, ev := range []float64{e1, e2, e3, e4, e5} {
		if ev > maxErr {
			maxErr = ev
		}
	}

	srcHashes, combinedHash, err := ComputeSourceHashes(moduleDir)
	if err != nil {
		return LiveAllocationSnapshot{}, err
	}

	stats := prior.AuditStats
	stats.SPYClose = spyClose
	stats.SPYSMA252 = spySMA
	stats.SPYAboveSMA252 = spyAbove
	stats.RFAnnual = rfAnnual
	stats.FailedPriceSymbols = failed

	return LiveAllocationSnapshot{
		AsOfDate:             asOfDate,
		LastMarketBarDate:    lastBarDate,
		GeneratedAtUTC:       time.Now().UTC().Format(time.RFC3339),
		Mode:                 StrategyModeID,
		ModeExecuted:         "FAST_MTM",
		ForwardPaperDay:      prior.ForwardPaperDay + 1,
		RebalancedToday:      false,
		LastRebalanceDate:    prior.LastRebalanceDate,
		LastRebalanceMonth:   prior.LastRebalanceMonth,
		EquityIdio10bp:       eqIdio10,
		EquityIdio20bp:       eqIdio20,
		EquityEW10bp:         eqEW10,
		EquityEW20bp:         eqEW20,
		EquitySMA12M20bp:     eqSMA20,
		SPYEquity:            spyEq,
		RFEquity:             rfEq,
		TurnoverIdio:         toIdio,
		TurnoverEW:           toEW,
		TurnoverSMA12M:       toSMA,
		MaxConserveErr:       maxErr,
		QV25Holdings:         prior.QV25Holdings,
		QM25Holdings:         prior.QM25Holdings,
		OverlapSymbols:       prior.OverlapSymbols,
		IdioVolWeights:       newIdioW,
		EWWeights:            newEWW,
		SMA12MWeights:        newSMAW,
		MaxWeightIdio:        prior.MaxWeightIdio,
		SumWeightsIdio:       weightSum(newIdioW),
		SumWeightsEW:         weightSum(newEWW),
		SumWeightsSMA12M:     weightSum(newSMAW),
		SPYAboveSMA252:       spyAbove,
		AuditStats:           stats,
		EngineSourceSHA256:   srcHashes,
		CombinedSourceSHA256: combinedHash,
	}, nil
}

func BuildRebalanceSnapshot(
	constituents []Constituent,
	barsBySym map[string][]DailyBar,
	fundsBySym map[string]PITFundamental,
	spyBars []DailyBar,
	rfAnnual float64,
	priorRows []LiveAllocationSnapshot,
	cfg EngineConfig,
	baseStats AuditStats,
) (LiveAllocationSnapshot, error) {
	if len(spyBars) == 0 {
		return LiveAllocationSnapshot{}, errors.New("missing SPY bars")
	}
	lastBarDate := spyBars[len(spyBars)-1].Date
	res := RunScreen(constituents, barsBySym, fundsBySym, spyBars, rfAnnual, cfg, baseStats)

	if res.AuditStats.PricedOK < cfg.MinPricedGate {
		return LiveAllocationSnapshot{}, fmt.Errorf("price gate failed: priced_ok=%d < %d (universe=%d)", res.AuditStats.PricedOK, cfg.MinPricedGate, res.AuditStats.UniverseCount)
	}
	if res.AuditStats.NonFinREOK < cfg.MinNonFinFundamentalGate {
		return LiveAllocationSnapshot{}, fmt.Errorf("fundamental gate failed: non_fin_re_ok=%d < %d (sec_ok=%d)", res.AuditStats.NonFinREOK, cfg.MinNonFinFundamentalGate, res.AuditStats.SECOK)
	}

	eqIdio10, eqIdio20 := 1.0, 1.0
	eqEW10, eqEW20 := 1.0, 1.0
	eqSMA20 := 1.0
	spyEq, rfEq := 1.0, 1.0
	toIdio, toEW, toSMA := 0.0, 0.0, 0.0
	maxErr := 0.0

	if len(priorRows) > 0 {
		prior := priorRows[len(priorRows)-1]
		prevDate := prior.LastMarketBarDate
		var e1, e2, e3, e4, e5 float64
		eqIdio10, toIdio, e1 = markPortfolioStep(prior.EquityIdio10bp, prior.IdioVolWeights, res.IdioVolWeights, barsBySym, prevDate, lastBarDate, rfAnnual, 10.0)
		eqIdio20, _, e2 = markPortfolioStep(prior.EquityIdio20bp, prior.IdioVolWeights, res.IdioVolWeights, barsBySym, prevDate, lastBarDate, rfAnnual, 20.0)
		eqEW10, toEW, e3 = markPortfolioStep(prior.EquityEW10bp, prior.EWWeights, res.EWWeights, barsBySym, prevDate, lastBarDate, rfAnnual, 10.0)
		eqEW20, _, e4 = markPortfolioStep(prior.EquityEW20bp, prior.EWWeights, res.EWWeights, barsBySym, prevDate, lastBarDate, rfAnnual, 20.0)
		eqSMA20, toSMA, e5 = markPortfolioStep(prior.EquitySMA12M20bp, prior.SMA12MWeights, res.SMA12MWeights, barsBySym, prevDate, lastBarDate, rfAnnual, 20.0)
		spyRet := barReturnBetween(spyBars, prevDate, lastBarDate)
		rfRet := 0.0
		if lastBarDate > prevDate {
			rfRet = rfAnnual * (calendarDaysBetween(prevDate, lastBarDate) / 365.0)
		}
		spyEq = prior.SPYEquity * (1.0 + spyRet)
		rfEq = prior.RFEquity * (1.0 + rfRet)
		maxErr = prior.MaxConserveErr
		for _, ev := range []float64{e1, e2, e3, e4, e5} {
			if ev > maxErr {
				maxErr = ev
			}
		}
	}

	srcHashes, combinedHash, err := ComputeSourceHashes(cfg.ModuleDir)
	if err != nil {
		return LiveAllocationSnapshot{}, err
	}

	rebalMonth := ""
	if len(lastBarDate) >= 7 {
		rebalMonth = lastBarDate[:7]
	}

	return LiveAllocationSnapshot{
		AsOfDate:             cfg.AsOfDate,
		LastMarketBarDate:    lastBarDate,
		GeneratedAtUTC:       time.Now().UTC().Format(time.RFC3339),
		Mode:                 StrategyModeID,
		ModeExecuted:         "REBALANCE",
		ForwardPaperDay:      len(priorRows),
		RebalancedToday:      true,
		LastRebalanceDate:    lastBarDate,
		LastRebalanceMonth:   rebalMonth,
		EquityIdio10bp:       eqIdio10,
		EquityIdio20bp:       eqIdio20,
		EquityEW10bp:         eqEW10,
		EquityEW20bp:         eqEW20,
		EquitySMA12M20bp:     eqSMA20,
		SPYEquity:            spyEq,
		RFEquity:             rfEq,
		TurnoverIdio:         toIdio,
		TurnoverEW:           toEW,
		TurnoverSMA12M:       toSMA,
		MaxConserveErr:       maxErr,
		QV25Holdings:         res.QV25Holdings,
		QM25Holdings:         res.QM25Holdings,
		OverlapSymbols:       res.OverlapSymbols,
		IdioVolWeights:       res.IdioVolWeights,
		EWWeights:            res.EWWeights,
		SMA12MWeights:        res.SMA12MWeights,
		MaxWeightIdio:        res.MaxWeightIdio,
		SumWeightsIdio:       res.SumWeightsIdio,
		SumWeightsEW:         res.SumWeightsEW,
		SumWeightsSMA12M:     res.SumWeightsSMA,
		SPYAboveSMA252:       res.AuditStats.SPYAboveSMA252,
		AuditStats:           res.AuditStats,
		EngineSourceSHA256:   srcHashes,
		CombinedSourceSHA256: combinedHash,
	}, nil
}

func RunForwardLive(cfg EngineConfig) (LiveAllocationSnapshot, bool, error) {
	if _, err := time.Parse("2006-01-02", cfg.AsOfDate); err != nil {
		return LiveAllocationSnapshot{}, false, fmt.Errorf("invalid as-of date %q: %w", cfg.AsOfDate, err)
	}
	if err := os.MkdirAll(cfg.OutDir, 0o755); err != nil {
		return LiveAllocationSnapshot{}, false, err
	}
	ledgerPath := filepath.Join(cfg.OutDir, "forward_ledger.jsonl")
	snapPath := snapshotFilePath(cfg.OutDir, cfg.AsOfDate)

	priorRows, err := ReadForwardLedger(ledgerPath)
	if err != nil {
		return LiveAllocationSnapshot{}, false, err
	}
	for _, row := range priorRows {
		if row.AsOfDate == cfg.AsOfDate {
			if err := writeSnapshotIfNeeded(snapPath, row, false); err != nil {
				return LiveAllocationSnapshot{}, false, err
			}
			return row, false, nil
		}
	}

	liveCacheDir := filepath.Join(cfg.OutDir, "live_cache")
	priceCacheDir := filepath.Join(liveCacheDir, "prices")
	secCacheDir := filepath.Join(cfg.OutDir, "sec_cache")

	httpClient := &http.Client{Timeout: 30 * time.Second}
	yahoo := NewYahooPriceProvider(priceCacheDir, httpClient)
	secClient := NewSECPITClient(secCacheDir, cfg.SECMaxCacheAgeDays, httpClient)

	asOfT, _ := time.Parse("2006-01-02", cfg.AsOfDate)
	fullStart := asOfT.AddDate(0, 0, -520).Format("2006-01-02")
	shortStart := asOfT.AddDate(0, 0, -120).Format("2006-01-02")

	spyBars, _, err := yahoo.FetchDailyBarsCached("SPY", fullStart, cfg.AsOfDate)
	if err != nil || len(spyBars) == 0 {
		return LiveAllocationSnapshot{}, false, fmt.Errorf("fetch SPY failed: %w", err)
	}
	lastBarDate := spyBars[len(spyBars)-1].Date

	var snap LiveAllocationSnapshot
	if !ShouldRebalance(priorRows, lastBarDate, cfg.ForceRebalance) {
		prior := priorRows[len(priorRows)-1]
		snap, err = RunMTMUpdateFromProvider(yahoo, prior, cfg.AsOfDate, cfg.ModuleDir)
		if err != nil {
			return LiveAllocationSnapshot{}, false, err
		}
	} else {
		irxBars, _, irxErr := yahoo.FetchDailyBarsCached("^IRX", shortStart, cfg.AsOfDate)
		rfAnnual := 0.0
		if irxErr == nil && len(irxBars) > 0 {
			rfAnnual = extractLatestRFAnnual(irxBars)
		}

		constituents, err := LoadSP500Constituents(liveCacheDir, cfg.AsOfDate, httpClient)
		if err != nil {
			return LiveAllocationSnapshot{}, false, err
		}

		var mu sync.Mutex
		barsBySym := make(map[string][]DailyBar, len(constituents))
		fundsBySym := make(map[string]PITFundamental, len(constituents))
		baseStats := AuditStats{
			UniverseCount:  len(constituents),
			SkippedReasons: make(map[string]int),
		}

		const workers = 6
		jobs := make(chan Constituent, len(constituents))
		for _, c := range constituents {
			jobs <- c
		}
		close(jobs)

		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for c := range jobs {
					bars, splits, priceCached, pErr := yahoo.FetchDailyBarsAndSplitsCached(c.Symbol, fullStart, cfg.AsOfDate)
					mu.Lock()
					if pErr != nil || len(bars) == 0 {
						baseStats.FailedPriceSymbols = append(baseStats.FailedPriceSymbols, c.Symbol)
					} else {
						barsBySym[c.Symbol] = bars
						baseStats.PricedOK++
						if priceCached {
							baseStats.PriceCacheHits++
						}
					}
					mu.Unlock()

					if isExcludedQVSector(c.GICSSector) {
						continue
					}
					if c.CIK == "" {
						mu.Lock()
						baseStats.FailedSECSymbols = append(baseStats.FailedSECSymbols, c.Symbol)
						mu.Unlock()
						continue
					}

					facts, secCached, sErr := secClient.FetchCompanyFacts(c.CIK)
					var fund PITFundamental
					usedPred := false
					if sErr == nil {
						fund = ExtractPITFundamental(facts, c, cfg.AsOfDate, false)
					}
					if !HasUsableCoreFacts(fund) {
						if predCIK, ok := PredecessorCIKForSymbol(c.Symbol); ok && predCIK != c.CIK {
							pFacts, pCached, pSErr := secClient.FetchCompanyFacts(predCIK)
							if pSErr == nil {
								pc := c
								pc.CIK = predCIK
								pFund := ExtractPITFundamental(pFacts, pc, cfg.AsOfDate, true)
								if HasUsableCoreFacts(pFund) {
									fund = pFund
									sErr = nil
									secCached = secCached || pCached
									usedPred = true
								}
							}
						}
					}

					splitFactor := 1.0
					if sErr == nil {
						fund, splitFactor = AdjustSharesForSplits(fund, splits, cfg.AsOfDate)
					}

					mu.Lock()
					if sErr != nil {
						baseStats.FailedSECSymbols = append(baseStats.FailedSECSymbols, c.Symbol)
					} else {
						fundsBySym[c.Symbol] = fund
						baseStats.SECOK++
						if secCached {
							baseStats.SECCacheHits++
						}
						if usedPred {
							baseStats.PredecessorCIKFallbacks = append(baseStats.PredecessorCIKFallbacks, fmt.Sprintf("%s:%s->%s", c.Symbol, c.CIK, fund.CIK))
						}
						if math.Abs(splitFactor-1.0) > 1e-9 {
							baseStats.SplitAdjustedSymbols = append(baseStats.SplitAdjustedSymbols, fmt.Sprintf("%s:%.4gx", c.Symbol, splitFactor))
						}
					}
					mu.Unlock()
				}
			}()
		}
		wg.Wait()

		sort.Strings(baseStats.FailedPriceSymbols)
		sort.Strings(baseStats.FailedSECSymbols)
		sort.Strings(baseStats.PredecessorCIKFallbacks)
		sort.Strings(baseStats.SplitAdjustedSymbols)

		if len(priorRows) > 0 {
			for _, sym := range unionHeldSymbols(priorRows[len(priorRows)-1]) {
				if _, ok := barsBySym[sym]; ok {
					continue
				}
				if bars, _, pErr := yahoo.FetchDailyBarsCached(sym, shortStart, cfg.AsOfDate); pErr == nil && len(bars) > 0 {
					barsBySym[sym] = bars
				}
			}
		}

		snap, err = BuildRebalanceSnapshot(constituents, barsBySym, fundsBySym, spyBars, rfAnnual, priorRows, cfg, baseStats)
		if err != nil {
			return LiveAllocationSnapshot{}, false, err
		}
	}

	appended, err := AppendForwardLedgerIdempotent(ledgerPath, &snap)
	if err != nil {
		return LiveAllocationSnapshot{}, false, err
	}
	if err := writeSnapshotIfNeeded(snapPath, snap, appended); err != nil {
		return LiveAllocationSnapshot{}, false, err
	}
	return snap, appended, nil
}
