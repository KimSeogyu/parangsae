package lftqvqm

import (
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"sort"
	"sync"
)

type fundOutcome struct {
	err         error
	cached      bool
	usedPred    bool
	splitFactor float64
}

type fetchJobContext struct {
	yahoo      *YahooPriceProvider
	secClient  *SECPITClient
	fullStart  string
	asOfDate   string
	mu         sync.Mutex
	barsBySym  map[string][]DailyBar
	fundsBySym map[string]PITFundamental
	stats      AuditStats
}

func (jc *fetchJobContext) recordPrice(sym string, res CachedBarsAndSplits, err error) {
	jc.mu.Lock()
	defer jc.mu.Unlock()
	if err != nil || len(res.Bars) == 0 {
		jc.stats.FailedPriceSymbols = append(jc.stats.FailedPriceSymbols, sym)
		return
	}
	jc.barsBySym[sym] = res.Bars
	jc.stats.PricedOK++
	if res.Cached {
		jc.stats.PriceCacheHits++
	}
}

func (jc *fetchJobContext) tryPredecessorCIK(c Constituent, cur PITFundamental, out fundOutcome) (PITFundamental, fundOutcome) {
	predCIK, ok := PredecessorCIKForSymbol(c.Symbol)
	if !ok || predCIK == c.CIK {
		return cur, out
	}
	pFacts, pCached, pErr := jc.secClient.FetchCompanyFacts(predCIK)
	if pErr != nil {
		return cur, out
	}
	pc := c
	pc.CIK = predCIK
	pFund := ExtractPITFundamental(pFacts, pc, jc.asOfDate, true)
	if !HasUsableCoreFacts(pFund) {
		return cur, out
	}
	return pFund, fundOutcome{cached: out.cached || pCached, usedPred: true, splitFactor: out.splitFactor}
}

func (jc *fetchJobContext) fetchFundamental(c Constituent, splits []SplitEvent) {
	if isExcludedQVSector(c.GICSSector) {
		return
	}
	if c.CIK == "" {
		jc.mu.Lock()
		jc.stats.FailedSECSymbols = append(jc.stats.FailedSECSymbols, c.Symbol)
		jc.mu.Unlock()
		return
	}
	facts, secCached, sErr := jc.secClient.FetchCompanyFacts(c.CIK)
	var fund PITFundamental
	if sErr == nil {
		fund = ExtractPITFundamental(facts, c, jc.asOfDate, false)
	}
	out := fundOutcome{err: sErr, cached: secCached, splitFactor: 1.0}
	if !HasUsableCoreFacts(fund) {
		fund, out = jc.tryPredecessorCIK(c, fund, out)
	}
	if out.err == nil {
		fund, out.splitFactor = AdjustSharesForSplits(fund, splits, jc.asOfDate)
	}
	jc.recordFund(c, fund, out)
}

func (jc *fetchJobContext) recordFund(c Constituent, fund PITFundamental, out fundOutcome) {
	jc.mu.Lock()
	defer jc.mu.Unlock()
	if out.err != nil {
		jc.stats.FailedSECSymbols = append(jc.stats.FailedSECSymbols, c.Symbol)
		return
	}
	jc.fundsBySym[c.Symbol] = fund
	jc.stats.SECOK++
	if out.cached {
		jc.stats.SECCacheHits++
	}
	if out.usedPred {
		jc.stats.PredecessorCIKFallbacks = append(jc.stats.PredecessorCIKFallbacks, fmt.Sprintf("%s:%s->%s", c.Symbol, c.CIK, fund.CIK))
	}
	if math.Abs(out.splitFactor-1.0) > 1e-9 {
		jc.stats.SplitAdjustedSymbols = append(jc.stats.SplitAdjustedSymbols, fmt.Sprintf("%s:%.4gx", c.Symbol, out.splitFactor))
	}
}

func (jc *fetchJobContext) runWorkers(constituents []Constituent) {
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
				res, pErr := jc.yahoo.FetchDailyBarsAndSplitsCached(c.Symbol, jc.fullStart, jc.asOfDate)
				jc.recordPrice(c.Symbol, res, pErr)
				jc.fetchFundamental(c, res.Splits)
			}
		}()
	}
	wg.Wait()
	sort.Strings(jc.stats.FailedPriceSymbols)
	sort.Strings(jc.stats.FailedSECSymbols)
	sort.Strings(jc.stats.PredecessorCIKFallbacks)
	sort.Strings(jc.stats.SplitAdjustedSymbols)
}

type rebalanceEnv struct {
	cfg        EngineConfig
	yahoo      *YahooPriceProvider
	secClient  *SECPITClient
	httpClient *http.Client
	spyBars    []DailyBar
	priorRows  []LiveAllocationSnapshot
	fullStart  string
	shortStart string
}

func runRebalance(env rebalanceEnv) (LiveAllocationSnapshot, error) {
	rfAnnual := 0.0
	if irxBars, _, irxErr := env.yahoo.FetchDailyBarsCached("^IRX", env.shortStart, env.cfg.AsOfDate); irxErr == nil && len(irxBars) > 0 {
		rfAnnual = extractLatestRFAnnual(irxBars)
	}
	constituents, err := LoadSP500Constituents(filepath.Join(env.cfg.OutDir, "live_cache"), env.cfg.AsOfDate, env.httpClient)
	if err != nil {
		return LiveAllocationSnapshot{}, err
	}
	jc := &fetchJobContext{
		yahoo: env.yahoo, secClient: env.secClient, fullStart: env.fullStart, asOfDate: env.cfg.AsOfDate,
		barsBySym:  make(map[string][]DailyBar, len(constituents)),
		fundsBySym: make(map[string]PITFundamental, len(constituents)),
		stats:      AuditStats{UniverseCount: len(constituents), SkippedReasons: make(map[string]int)},
	}
	jc.runWorkers(constituents)

	if len(env.priorRows) > 0 {
		for _, sym := range unionHeldSymbols(env.priorRows[len(env.priorRows)-1]) {
			if _, ok := jc.barsBySym[sym]; ok {
				continue
			}
			if bars, _, pErr := env.yahoo.FetchDailyBarsCached(sym, env.shortStart, env.cfg.AsOfDate); pErr == nil && len(bars) > 0 {
				jc.barsBySym[sym] = bars
			}
		}
	}
	return BuildRebalanceSnapshot(RebalanceInput{
		Constituents: constituents, BarsBySym: jc.barsBySym, FundsBySym: jc.fundsBySym,
		SPYBars: env.spyBars, RFAnnual: rfAnnual, PriorRows: env.priorRows, Config: env.cfg, BaseStats: jc.stats,
	})
}
