package instrpcta

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"
)

type ForwardSnapshotInput struct {
	Market    AlignedMarket
	AsOfDate  string
	AsOfUTC   time.Time
	ModuleDir string
	Config    EngineConfig
	PriorRows []LiveAllocationSnapshot
}

type ForwardRunInput struct {
	Market    AlignedMarket
	OutDir    string
	ModuleDir string
	AsOfDate  string
	AsOfUTC   time.Time
	Config    EngineConfig
}

func BuildLiveForwardSnapshot(in ForwardSnapshotInput) (LiveAllocationSnapshot, error) {
	sig, err := precomputeAllSignals(in.Market, in.Config)
	if err != nil {
		return LiveAllocationSnapshot{}, err
	}
	lastIdx := len(in.Market.Dates) - 1
	if lastIdx < 252 {
		return LiveAllocationSnapshot{}, fmt.Errorf("insufficient live lookback bars: got %d, need >= 253", len(in.Market.Dates))
	}
	dec := replayDecisionsTo(in.Market, sig, in.Config, lastIdx)
	sarRes, err := advanceForwardSARState(in.Market, lastIdx, in.PriorRows, in.Config)
	if err != nil {
		return LiveAllocationSnapshot{}, err
	}
	finalTarget := cloneWeightMap(dec.unthrottled)
	if sarRes.mult < 1.0 {
		finalTarget = applyExposureCaps(scaleWeights(dec.unthrottled, sarRes.mult), in.Config.SingleETFCap, in.Config.GrossCap)
	}
	srcHashes, combinedHash, err := ComputeSourceHashes(in.ModuleDir)
	if err != nil {
		return LiveAllocationSnapshot{}, err
	}
	return assembleLiveSnapshot(in, snapshotMeta{
		finalTarget:  finalTarget,
		srcHashes:    srcHashes,
		combinedHash: combinedHash,
		sig:          sig,
		dec:          dec,
		sarRes:       sarRes,
	}), nil
}

func replayDecisionsTo(market AlignedMarket, sig precomputedSignals, cfg EngineConfig, lastIdx int) dailyAllocationDecision {
	var sleeveW []float64
	sleeveWInited := false
	var dec dailyAllocationDecision
	for i := 0; i <= lastIdx; i++ {
		dec, sleeveW, sleeveWInited = computeDailyDecision(decisionInput{
			market:       market,
			sig:          sig,
			idx:          i,
			mode:         ModeInstRPCTA,
			cfg:          cfg,
			prevSleeveW:  sleeveW,
			sleeveInited: sleeveWInited,
		})
	}
	return dec
}

type snapshotMeta struct {
	finalTarget  map[string]float64
	srcHashes    map[string]string
	combinedHash string
	sig          precomputedSignals
	dec          dailyAllocationDecision
	sarRes       sarAdvanceResult
}

func assembleLiveSnapshot(in ForwardSnapshotInput, meta snapshotMeta) LiveAllocationSnapshot {
	lastIdx := len(in.Market.Dates) - 1
	gross, net, maxSingle := summarizeExposure(meta.finalTarget)
	cashW := math.Max(1.0-gross, 0.0)
	rpDay := meta.sig.rp[lastIdx]
	ctaDay := meta.sig.cta[lastIdx]
	qmDay := meta.sig.qm[lastIdx]
	return LiveAllocationSnapshot{
		AsOfDate:             in.AsOfDate,
		LastMarketBarDate:    in.Market.Dates[lastIdx],
		GeneratedAtUTC:       time.Now().UTC().Format(time.RFC3339),
		Mode:                 string(ModeInstRPCTA),
		ForwardPaperDay:      len(in.PriorRows),
		ETFTargetWeights:     meta.finalTarget,
		ShadowTargetWeights:  cloneWeightMap(meta.dec.unthrottled),
		GrossExposure:        gross,
		NetExposure:          net,
		TBillCashWeight:      cashW,
		TBillProxy:           "SGOV/SHV",
		MaxSingleETFGross:    maxSingle,
		SleeveWeights:        meta.dec.sleeveWeights,
		SleeveEWMAVols:       meta.dec.sleeveVols,
		RPERCWeights:         rpDay.Weights,
		RPERCRiskContrib:     rpDay.RiskContrib,
		RPERCTargetBudgets:   rpDay.TargetBudgets,
		RPERCMaxRCErr:        rpDay.MaxRCErr,
		RPERCInflationShock:  rpDay.InflationShock,
		CTASymWeights:        ctaDay.Weights,
		CTASymSignals:        ctaDay.DecayedSignals,
		MDI100d:              ctaDay.MDI100,
		QMSectorWeights:      qmDay.Weights,
		QMSectorPicks:        qmDay.Picks,
		QMCashWeight:         qmDay.CashWeight,
		Regime:               meta.sig.regimes[lastIdx],
		StructuralBreak:      meta.sig.smtStats[lastIdx],
		RiskLensMultiplier:   meta.dec.riskLensMult,
		VolTargetScalar:      meta.dec.volScalar,
		ExAntePortfolioVol:   meta.dec.exAnteVol,
		LiveEquity:           meta.sarRes.liveEq,
		ShadowEquity:         meta.sarRes.shadowEq,
		StopAndRestartMult:   meta.sarRes.mult,
		SARState:             meta.sarRes.sar,
		CarryOverlay:         computeCarryOverlayReadout(in.Market, in.AsOfUTC, in.Config),
		EngineSourceSHA256:   meta.srcHashes,
		CombinedSourceSHA256: meta.combinedHash,
	}
}

func summarizeExposure(weights map[string]float64) (float64, float64, float64) {
	gross, net, maxSingle := 0.0, 0.0, 0.0
	for _, sym := range AllETFSymbols {
		w := weights[sym]
		absW := math.Abs(w)
		gross += absW
		net += w
		if absW > maxSingle {
			maxSingle = absW
		}
	}
	return gross, net, maxSingle
}

func RunForwardLiveFromMarket(in ForwardRunInput) (LiveAllocationSnapshot, bool, error) {
	if err := os.MkdirAll(in.OutDir, 0o755); err != nil {
		return LiveAllocationSnapshot{}, false, err
	}
	ledgerPath := filepath.Join(in.OutDir, "forward_ledger.jsonl")
	snapPath := snapshotFilePath(in.OutDir, in.AsOfDate)
	priorRows, err := ReadForwardLedger(ledgerPath)
	if err != nil {
		return LiveAllocationSnapshot{}, false, err
	}
	if row, found := findPriorSnapshot(priorRows, in.AsOfDate); found {
		if err := writeSnapshotIfNeeded(snapPath, row, false); err != nil {
			return LiveAllocationSnapshot{}, false, err
		}
		return row, false, nil
	}
	snap, err := BuildLiveForwardSnapshot(ForwardSnapshotInput{
		Market:    in.Market,
		AsOfDate:  in.AsOfDate,
		AsOfUTC:   in.AsOfUTC,
		ModuleDir: in.ModuleDir,
		Config:    in.Config,
		PriorRows: priorRows,
	})
	if err != nil {
		return LiveAllocationSnapshot{}, false, err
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

func RunForwardLive(outDir, moduleDir, asOfDate string, cfg EngineConfig) (LiveAllocationSnapshot, bool, error) {
	asOfUTC, err := time.Parse("2006-01-02", asOfDate)
	if err != nil {
		return LiveAllocationSnapshot{}, false, fmt.Errorf("invalid as-of date %q: %w", asOfDate, err)
	}
	nowUTC := time.Now().UTC()
	if asOfDate == nowUTC.Format("2006-01-02") {
		asOfUTC = nowUTC
	} else {
		asOfUTC = asOfUTC.Add(23*time.Hour + 59*time.Minute)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return LiveAllocationSnapshot{}, false, err
	}
	ledgerPath := filepath.Join(outDir, "forward_ledger.jsonl")
	snapPath := snapshotFilePath(outDir, asOfDate)
	priorRows, err := ReadForwardLedger(ledgerPath)
	if err != nil {
		return LiveAllocationSnapshot{}, false, err
	}
	if row, found := findPriorSnapshot(priorRows, asOfDate); found {
		if err := writeSnapshotIfNeeded(snapPath, row, false); err != nil {
			return LiveAllocationSnapshot{}, false, err
		}
		return row, false, nil
	}
	if err := checkAsOfAfterLedger(priorRows, asOfDate); err != nil {
		return LiveAllocationSnapshot{}, false, err
	}
	market, err := FetchAndCacheLiveLookback(filepath.Join(outDir, "live_cache"), asOfUTC)
	if err != nil {
		return LiveAllocationSnapshot{}, false, err
	}
	return RunForwardLiveFromMarket(ForwardRunInput{
		Market:    market,
		OutDir:    outDir,
		ModuleDir: moduleDir,
		AsOfDate:  asOfDate,
		AsOfUTC:   asOfUTC,
		Config:    cfg,
	})
}
