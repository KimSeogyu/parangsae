package lftqvqm

import (
	"math"
	"sort"
	"strings"
)

func isExcludedQVSector(sector string) bool {
	s := strings.ToLower(strings.TrimSpace(sector))
	return s == "financials" || s == "real estate"
}

type ScreenResult struct {
	QV25Holdings   []HoldingWeight
	QM25Holdings   []HoldingWeight
	OverlapSymbols []string
	IdioVolWeights map[string]float64
	EWWeights      map[string]float64
	SMA12MWeights  map[string]float64
	MaxWeightIdio  float64
	SumWeightsIdio float64
	SumWeightsEW   float64
	SumWeightsSMA  float64
	AuditStats     AuditStats
}

type ScreenInput struct {
	Constituents []Constituent
	BarsBySym    map[string][]DailyBar
	FundsBySym   map[string]PITFundamental
	SPYBars      []DailyBar
	RFAnnual     float64
	Config       EngineConfig
	BaseStats    AuditStats
}

type candData struct {
	c     Constituent
	bars  []DailyBar
	td    int
	adv20 float64
	close float64
	adj   float64
	hasF  bool
	f     PITFundamental
	sFact float64
	mc    float64
	ev    float64
	ey    float64
	gpa   float64
	cfoA  float64
	negDA float64
	qComp float64
	ret12 float64
	fip   float64
	idio  float64
	beta  float64
}

func evaluateCandidateBase(c Constituent, in ScreenInput, stats *AuditStats) (*candData, bool) {
	bars, ok := in.BarsBySym[c.Symbol]
	if !ok || len(bars) == 0 {
		stats.SkippedReasons["missing_price"]++
		return nil, false
	}
	liq := ComputeStockLiquidity(bars)
	if liq.TradingDays < in.Config.MinTradingDays {
		stats.SkippedReasons["insufficient_history"]++
		return nil, false
	}
	if liq.ADV20 < in.Config.MinADV20 {
		stats.SkippedReasons["low_adv20"]++
		return nil, false
	}
	stats.LiquidityOK++

	idio, beta, idioOK := ComputeIdioVol60d(bars, in.SPYBars, in.Config.VolFloor, in.Config.VolCap)
	if !idioOK {
		stats.SkippedReasons["idio_vol_unavailable"]++
		return nil, false
	}
	f, hasF := in.FundsBySym[c.Symbol]
	return &candData{
		c: c, bars: bars, td: liq.TradingDays, adv20: liq.ADV20,
		close: liq.LastClose, adj: liq.LastAdj, hasF: hasF, f: f,
		sFact: f.SplitFactor, idio: idio, beta: beta,
	}, true
}

func populateQVFactors(cd *candData, stats *AuditStats) bool {
	if isExcludedQVSector(cd.c.GICSSector) {
		return false
	}
	if !cd.hasF {
		stats.SkippedReasons["missing_sec_facts"]++
		return false
	}
	f := cd.f
	if !f.EBITValid || !f.AssetsValid || f.Assets <= 0 || !f.SharesValid || f.Shares <= 0 || !f.CFOValid {
		stats.SkippedReasons["incomplete_core_pit_facts"]++
		return false
	}
	stats.NonFinREOK++
	mc := cd.close * f.Shares
	if mc <= 0 {
		stats.SkippedReasons["non_positive_market_cap"]++
		return false
	}
	ev := mc + f.TotalDebt - f.Cash
	if ev <= 0 {
		stats.SkippedReasons["non_positive_ev"]++
		return false
	}
	if f.EBIT <= 0 {
		stats.SkippedReasons["non_positive_ebit"]++
		return false
	}
	gpa := f.EBIT / f.Assets
	if f.GrossProfitValid {
		gpa = f.GrossProfit / f.Assets
	} else {
		stats.GPAFallbackCount++
	}
	cd.mc, cd.ev, cd.ey = mc, ev, f.EBIT/ev
	cd.gpa, cd.cfoA, cd.negDA = gpa, f.CFO/f.Assets, -f.TotalDebt/f.Assets
	return true
}

func clampKeepCount(total int, pct float64) int {
	n := int(math.Ceil(pct * float64(total)))
	if n < 1 {
		return 1
	}
	if n > total {
		return total
	}
	return n
}

func selectQVPool(qvPool []*candData, cfg EngineConfig) []*candData {
	if len(qvPool) == 0 {
		return nil
	}
	gpas := make([]float64, len(qvPool))
	cfos := make([]float64, len(qvPool))
	negDs := make([]float64, len(qvPool))
	for i, cd := range qvPool {
		gpas[i], cfos[i], negDs[i] = cd.gpa, cd.cfoA, cd.negDA
	}
	rGPA := ComputePercentileRanks(gpas)
	rCFO := ComputePercentileRanks(cfos)
	rNegD := ComputePercentileRanks(negDs)
	for i, cd := range qvPool {
		cd.qComp = (rGPA[i] + rCFO[i] + rNegD[i]) / 3.0
	}
	sort.Slice(qvPool, func(i, j int) bool {
		if qvPool[i].qComp != qvPool[j].qComp {
			return qvPool[i].qComp > qvPool[j].qComp
		}
		return qvPool[i].c.Symbol < qvPool[j].c.Symbol
	})
	qFiltered := qvPool[:clampKeepCount(len(qvPool), cfg.QualityKeepPct)]
	sort.Slice(qFiltered, func(i, j int) bool {
		if qFiltered[i].ey != qFiltered[j].ey {
			return qFiltered[i].ey > qFiltered[j].ey
		}
		return qFiltered[i].c.Symbol < qFiltered[j].c.Symbol
	})
	return qFiltered[:min(cfg.TopNPerSleeve, len(qFiltered))]
}

func selectQMPool(qmPool []*candData, cfg EngineConfig) []*candData {
	if len(qmPool) == 0 {
		return nil
	}
	sort.Slice(qmPool, func(i, j int) bool {
		if qmPool[i].ret12 != qmPool[j].ret12 {
			return qmPool[i].ret12 > qmPool[j].ret12
		}
		return qmPool[i].c.Symbol < qmPool[j].c.Symbol
	})
	mFiltered := qmPool[:clampKeepCount(len(qmPool), cfg.MomKeepPct)]
	sort.Slice(mFiltered, func(i, j int) bool {
		if mFiltered[i].fip != mFiltered[j].fip {
			return mFiltered[i].fip < mFiltered[j].fip
		}
		if mFiltered[i].ret12 != mFiltered[j].ret12 {
			return mFiltered[i].ret12 > mFiltered[j].ret12
		}
		return mFiltered[i].c.Symbol < mFiltered[j].c.Symbol
	})
	return mFiltered[:min(cfg.TopNPerSleeve, len(mFiltered))]
}

func addSleeveWeights(pool []*candData, rawIdio, ewWeights map[string]float64) {
	sumInv := 0.0
	for _, cd := range pool {
		sumInv += 1.0 / cd.idio
	}
	if sumInv <= 0 {
		return
	}
	for _, cd := range pool {
		rawIdio[cd.c.Symbol] += 0.50 * (1.0 / cd.idio) / sumInv
		ewWeights[cd.c.Symbol] += 0.50 / float64(len(pool))
	}
}

type holdingBuildCtx struct {
	idioW map[string]float64
	ewW   map[string]float64
	qvSet map[string]bool
	qmSet map[string]bool
}

func toHoldingWeights(pool []*candData, ctx holdingBuildCtx) []HoldingWeight {
	out := make([]HoldingWeight, 0, len(pool))
	for _, cd := range pool {
		sym := cd.c.Symbol
		out = append(out, HoldingWeight{
			Symbol: sym, Security: cd.c.Security, GICSSector: cd.c.GICSSector, CIK: cd.c.CIK,
			UsedPredecessorCIK: cd.f.UsedPredecessorCIK, SplitFactor: cd.sFact,
			WeightIdio: ctx.idioW[sym], WeightEW: ctx.ewW[sym], IdioVol60d: cd.idio, BetaSPY60d: cd.beta,
			Close: cd.close, ADV20: cd.adv20, MarketCap: cd.mc, EnterpriseValue: cd.ev,
			EBIT: cd.f.EBIT, EBITYield: cd.ey, GPA: cd.gpa, GPAFallback: cd.f.GPAFallback,
			CFOToAssets: cd.cfoA, NegDebtToAssets: cd.negDA, QualityComposite: cd.qComp,
			Ret12_1: cd.ret12, FIP: cd.fip, InQV: ctx.qvSet[sym], InQM: ctx.qmSet[sym],
			FlowMode: cd.f.EBITFlowMode, LatestFilingDate: cd.f.LatestFilingDate, LatestPeriodEnd: cd.f.LatestPeriodEnd,
		})
	}
	return out
}

func buildSymbolSets(qvSel, qmSel []*candData) (map[string]bool, map[string]bool, []string) {
	qvSet := make(map[string]bool, len(qvSel))
	qmSet := make(map[string]bool, len(qmSel))
	for _, cd := range qvSel {
		qvSet[cd.c.Symbol] = true
	}
	for _, cd := range qmSel {
		qmSet[cd.c.Symbol] = true
	}
	var overlaps []string
	for sym := range qvSet {
		if qmSet[sym] {
			overlaps = append(overlaps, sym)
		}
	}
	sort.Strings(overlaps)
	return qvSet, qmSet, overlaps
}

func RunScreen(in ScreenInput) ScreenResult {
	stats := in.BaseStats
	if stats.SkippedReasons == nil {
		stats.SkippedReasons = make(map[string]int)
	}
	stats.UniverseCount = len(in.Constituents)

	spyClose, spySMA, spyOK := ComputeSMA(in.SPYBars, 252)
	stats.SPYClose, stats.SPYSMA252, stats.SPYAboveSMA252, stats.RFAnnual = spyClose, spySMA, spyOK && spyClose > spySMA, in.RFAnnual

	var qvPool, qmPool []*candData
	for _, c := range in.Constituents {
		cd, ok := evaluateCandidateBase(c, in, &stats)
		if !ok {
			continue
		}
		if ret12, fip, momOK := ComputeRet12_1AndFIP(cd.bars); momOK {
			cd.ret12, cd.fip = ret12, fip
			qmPool = append(qmPool, cd)
		} else {
			stats.SkippedReasons["mom_insufficient_253_bars"]++
		}
		if populateQVFactors(cd, &stats) {
			qvPool = append(qvPool, cd)
		}
	}
	stats.QVEligible, stats.QMEligible = len(qvPool), len(qmPool)

	qvSelected := selectQVPool(qvPool, in.Config)
	qmSelected := selectQMPool(qmPool, in.Config)
	qvSet, qmSet, overlaps := buildSymbolSets(qvSelected, qmSelected)
	stats.OverlapCount = len(overlaps)

	rawIdio := make(map[string]float64)
	ewWeights := make(map[string]float64)
	addSleeveWeights(qvSelected, rawIdio, ewWeights)
	addSleeveWeights(qmSelected, rawIdio, ewWeights)
	idioWeights := CapAndRenormalize(rawIdio, in.Config.MaxSingleWeight)

	smaWeights := make(map[string]float64)
	if stats.SPYAboveSMA252 {
		smaWeights = cloneWeights(idioWeights)
	}
	maxW := 0.0
	for _, w := range idioWeights {
		if w > maxW {
			maxW = w
		}
	}
	hCtx := holdingBuildCtx{idioW: idioWeights, ewW: ewWeights, qvSet: qvSet, qmSet: qmSet}
	return ScreenResult{
		QV25Holdings:   toHoldingWeights(qvSelected, hCtx),
		QM25Holdings:   toHoldingWeights(qmSelected, hCtx),
		OverlapSymbols: overlaps, IdioVolWeights: idioWeights, EWWeights: ewWeights, SMA12MWeights: smaWeights,
		MaxWeightIdio: maxW, SumWeightsIdio: weightSum(idioWeights), SumWeightsEW: weightSum(ewWeights),
		SumWeightsSMA: weightSum(smaWeights), AuditStats: stats,
	}
}
