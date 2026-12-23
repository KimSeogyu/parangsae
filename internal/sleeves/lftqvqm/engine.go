package lftqvqm

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

const StrategyModeID = "LFT_QV_QM_SMART_QUARTERLY"

type RebalanceInput struct {
	Constituents []Constituent
	BarsBySym    map[string][]DailyBar
	FundsBySym   map[string]PITFundamental
	SPYBars      []DailyBar
	RFAnnual     float64
	PriorRows    []LiveAllocationSnapshot
	Config       EngineConfig
	BaseStats    AuditStats
}

func RunMTMUpdateFromProvider(provider PriceProvider, prior LiveAllocationSnapshot, asOfDate, moduleDir string) (LiveAllocationSnapshot, error) {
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

	rfAnnual := fetchRFAnnual(provider, shortStart, asOfDate, prior.AuditStats.RFAnnual)
	barsBySym, failed := fetchHeldBars(provider, unionHeldSymbols(prior), shortStart, asOfDate)
	barsBySym["SPY"] = spyBars

	newIdioW := cloneWeights(prior.IdioVolWeights)
	newEWW := cloneWeights(prior.EWWeights)
	newSMAW := make(map[string]float64)
	if spyAbove {
		newSMAW = cloneWeights(prior.IdioVolWeights)
	}
	m := markAllSleeves(markSleevesInput{
		prior: prior, idioW: newIdioW, ewW: newEWW, smaW: newSMAW,
		barsBySym: barsBySym, spyBars: spyBars, lastBarDate: lastBarDate, rfAnnual: rfAnnual,
	})
	srcHashes, combinedHash, err := ComputeSourceHashes(moduleDir)
	if err != nil {
		return LiveAllocationSnapshot{}, err
	}

	stats := prior.AuditStats
	stats.SPYClose, stats.SPYSMA252, stats.SPYAboveSMA252 = spyClose, spySMA, spyAbove
	stats.RFAnnual, stats.FailedPriceSymbols = rfAnnual, failed
	return LiveAllocationSnapshot{
		AsOfDate: asOfDate, LastMarketBarDate: lastBarDate,
		GeneratedAtUTC: time.Now().UTC().Format(time.RFC3339),
		Mode:           StrategyModeID, ModeExecuted: "FAST_MTM",
		ForwardPaperDay: prior.ForwardPaperDay + 1, RebalancedToday: false,
		LastRebalanceDate: prior.LastRebalanceDate, LastRebalanceMonth: prior.LastRebalanceMonth,
		EquityIdio10bp: m.eqIdio10, EquityIdio20bp: m.eqIdio20,
		EquityEW10bp: m.eqEW10, EquityEW20bp: m.eqEW20, EquitySMA12M20bp: m.eqSMA20,
		SPYEquity: m.spyEq, RFEquity: m.rfEq,
		TurnoverIdio: m.toIdio, TurnoverEW: m.toEW, TurnoverSMA12M: m.toSMA, MaxConserveErr: m.maxErr,
		QV25Holdings: prior.QV25Holdings, QM25Holdings: prior.QM25Holdings, OverlapSymbols: prior.OverlapSymbols,
		IdioVolWeights: newIdioW, EWWeights: newEWW, SMA12MWeights: newSMAW, MaxWeightIdio: prior.MaxWeightIdio,
		SumWeightsIdio: weightSum(newIdioW), SumWeightsEW: weightSum(newEWW), SumWeightsSMA12M: weightSum(newSMAW),
		SPYAboveSMA252: spyAbove, AuditStats: stats,
		EngineSourceSHA256: srcHashes, CombinedSourceSHA256: combinedHash,
	}, nil
}

func fetchRFAnnual(provider PriceProvider, startDate, endDate string, fallback float64) float64 {
	irxBars, err := provider.FetchDailyBars("^IRX", startDate, endDate)
	if err == nil && len(irxBars) > 0 {
		return extractLatestRFAnnual(irxBars)
	}
	return fallback
}

func fetchHeldBars(provider PriceProvider, held []string, startDate, endDate string) (map[string][]DailyBar, []string) {
	barsBySym := make(map[string][]DailyBar, len(held)+1)
	var failed []string
	for _, sym := range held {
		bars, err := provider.FetchDailyBars(sym, startDate, endDate)
		if err != nil || len(bars) == 0 {
			failed = append(failed, sym)
			continue
		}
		barsBySym[sym] = bars
	}
	return barsBySym, failed
}

func BuildRebalanceSnapshot(in RebalanceInput) (LiveAllocationSnapshot, error) {
	if len(in.SPYBars) == 0 {
		return LiveAllocationSnapshot{}, errors.New("missing SPY bars")
	}
	lastBarDate := in.SPYBars[len(in.SPYBars)-1].Date
	res := RunScreen(ScreenInput{
		Constituents: in.Constituents, BarsBySym: in.BarsBySym, FundsBySym: in.FundsBySym,
		SPYBars: in.SPYBars, RFAnnual: in.RFAnnual, Config: in.Config, BaseStats: in.BaseStats,
	})
	if res.AuditStats.PricedOK < in.Config.MinPricedGate {
		return LiveAllocationSnapshot{}, fmt.Errorf("price gate failed: priced_ok=%d < %d (universe=%d)", res.AuditStats.PricedOK, in.Config.MinPricedGate, res.AuditStats.UniverseCount)
	}
	if res.AuditStats.NonFinREOK < in.Config.MinNonFinFundamentalGate {
		return LiveAllocationSnapshot{}, fmt.Errorf("fundamental gate failed: non_fin_re_ok=%d < %d (sec_ok=%d)", res.AuditStats.NonFinREOK, in.Config.MinNonFinFundamentalGate, res.AuditStats.SECOK)
	}

	m := markedSleeves{eqIdio10: 1.0, eqIdio20: 1.0, eqEW10: 1.0, eqEW20: 1.0, eqSMA20: 1.0, spyEq: 1.0, rfEq: 1.0}
	if len(in.PriorRows) > 0 {
		m = markAllSleeves(markSleevesInput{
			prior: in.PriorRows[len(in.PriorRows)-1], idioW: res.IdioVolWeights, ewW: res.EWWeights,
			smaW: res.SMA12MWeights, barsBySym: in.BarsBySym, spyBars: in.SPYBars,
			lastBarDate: lastBarDate, rfAnnual: in.RFAnnual,
		})
	}
	srcHashes, combinedHash, err := ComputeSourceHashes(in.Config.ModuleDir)
	if err != nil {
		return LiveAllocationSnapshot{}, err
	}
	rebalMonth := ""
	if len(lastBarDate) >= 7 {
		rebalMonth = lastBarDate[:7]
	}
	return LiveAllocationSnapshot{
		AsOfDate: in.Config.AsOfDate, LastMarketBarDate: lastBarDate,
		GeneratedAtUTC: time.Now().UTC().Format(time.RFC3339),
		Mode:           StrategyModeID, ModeExecuted: "REBALANCE",
		ForwardPaperDay: len(in.PriorRows), RebalancedToday: true,
		LastRebalanceDate: lastBarDate, LastRebalanceMonth: rebalMonth,
		EquityIdio10bp: m.eqIdio10, EquityIdio20bp: m.eqIdio20,
		EquityEW10bp: m.eqEW10, EquityEW20bp: m.eqEW20, EquitySMA12M20bp: m.eqSMA20,
		SPYEquity: m.spyEq, RFEquity: m.rfEq,
		TurnoverIdio: m.toIdio, TurnoverEW: m.toEW, TurnoverSMA12M: m.toSMA, MaxConserveErr: m.maxErr,
		QV25Holdings: res.QV25Holdings, QM25Holdings: res.QM25Holdings, OverlapSymbols: res.OverlapSymbols,
		IdioVolWeights: res.IdioVolWeights, EWWeights: res.EWWeights, SMA12MWeights: res.SMA12MWeights,
		MaxWeightIdio: res.MaxWeightIdio, SumWeightsIdio: res.SumWeightsIdio,
		SumWeightsEW: res.SumWeightsEW, SumWeightsSMA12M: res.SumWeightsSMA,
		SPYAboveSMA252: res.AuditStats.SPYAboveSMA252, AuditStats: res.AuditStats,
		EngineSourceSHA256: srcHashes, CombinedSourceSHA256: combinedHash,
	}, nil
}

func findPriorSnapshot(rows []LiveAllocationSnapshot, asOfDate string) (LiveAllocationSnapshot, bool) {
	for _, row := range rows {
		if row.AsOfDate == asOfDate {
			return row, true
		}
	}
	return LiveAllocationSnapshot{}, false
}

func RunForwardLive(cfg EngineConfig) (LiveAllocationSnapshot, bool, error) {
	asOfT, err := time.Parse("2006-01-02", cfg.AsOfDate)
	if err != nil {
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
	if row, ok := findPriorSnapshot(priorRows, cfg.AsOfDate); ok {
		return row, false, writeSnapshotIfNeeded(snapPath, row, false)
	}
	if err := checkAsOfAfterLedger(priorRows, cfg.AsOfDate); err != nil {
		return LiveAllocationSnapshot{}, false, err
	}

	httpClient := &http.Client{Timeout: 30 * time.Second}
	yahoo := NewYahooPriceProvider(filepath.Join(cfg.OutDir, "live_cache", "prices"), httpClient)
	secClient := NewSECPITClient(filepath.Join(cfg.OutDir, "sec_cache"), cfg.SECMaxCacheAgeDays, httpClient)
	fullStart := asOfT.AddDate(0, 0, -520).Format("2006-01-02")
	shortStart := asOfT.AddDate(0, 0, -120).Format("2006-01-02")

	spyBars, _, err := yahoo.FetchDailyBarsCached("SPY", fullStart, cfg.AsOfDate)
	if err != nil || len(spyBars) == 0 {
		return LiveAllocationSnapshot{}, false, fmt.Errorf("fetch SPY failed: %w", err)
	}
	var snap LiveAllocationSnapshot
	if !ShouldRebalance(priorRows, spyBars[len(spyBars)-1].Date, cfg.ForceRebalance) {
		snap, err = RunMTMUpdateFromProvider(yahoo, priorRows[len(priorRows)-1], cfg.AsOfDate, cfg.ModuleDir)
	} else {
		snap, err = runRebalance(rebalanceEnv{
			cfg: cfg, yahoo: yahoo, secClient: secClient, httpClient: httpClient,
			spyBars: spyBars, priorRows: priorRows, fullStart: fullStart, shortStart: shortStart,
		})
	}
	if err != nil {
		return LiveAllocationSnapshot{}, false, err
	}
	appended, err := AppendForwardLedgerIdempotent(ledgerPath, &snap)
	if err != nil {
		return LiveAllocationSnapshot{}, false, err
	}
	return snap, appended, writeSnapshotIfNeeded(snapPath, snap, appended)
}
