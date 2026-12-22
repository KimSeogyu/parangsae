package lftqvqm

import (
	"math"
	"sort"
	"time"
)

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

type portfolioMarkReq struct {
	prevEq    float64
	oldW      map[string]float64
	newW      map[string]float64
	barsBySym map[string][]DailyBar
	prevDate  string
	curDate   string
	rfAnnual  float64
	costBpsRT float64
}

func markPortfolioStep(req portfolioMarkReq) (float64, float64, float64) {
	if req.prevEq <= 0 {
		return 0, 0, 0
	}
	if req.curDate <= req.prevDate {
		to := computeTurnover(req.oldW, req.newW)
		cost := req.prevEq * to * (req.costBpsRT / 10000.0)
		newEq := req.prevEq - cost
		return newEq, to, math.Abs((newEq - req.prevEq) + cost)
	}
	rfRet := req.rfAnnual * (calendarDaysBetween(req.prevDate, req.curDate) / 365.0)
	portRet := 0.0
	invested := 0.0
	for sym, w := range req.oldW {
		invested += w
		portRet += w * barReturnBetween(req.barsBySym[sym], req.prevDate, req.curDate)
	}
	portRet += (1.0 - invested) * rfRet
	eqGross := req.prevEq * (1.0 + portRet)

	to := computeTurnover(req.oldW, req.newW)
	cost := eqGross * to * (req.costBpsRT / 10000.0)
	newEq := eqGross - cost

	expectedDelta := req.prevEq*portRet - cost
	actualDelta := newEq - req.prevEq
	return newEq, to, math.Abs(actualDelta - expectedDelta)
}

type markedSleeves struct {
	eqIdio10 float64
	eqIdio20 float64
	eqEW10   float64
	eqEW20   float64
	eqSMA20  float64
	spyEq    float64
	rfEq     float64
	toIdio   float64
	toEW     float64
	toSMA    float64
	maxErr   float64
}

type markSleevesInput struct {
	prior       LiveAllocationSnapshot
	idioW       map[string]float64
	ewW         map[string]float64
	smaW        map[string]float64
	barsBySym   map[string][]DailyBar
	spyBars     []DailyBar
	lastBarDate string
	rfAnnual    float64
}

func markAllSleeves(in markSleevesInput) markedSleeves {
	prevDate := in.prior.LastMarketBarDate
	step := func(eq float64, oldW, newW map[string]float64, cost float64) (float64, float64, float64) {
		return markPortfolioStep(portfolioMarkReq{
			prevEq: eq, oldW: oldW, newW: newW, barsBySym: in.barsBySym,
			prevDate: prevDate, curDate: in.lastBarDate, rfAnnual: in.rfAnnual, costBpsRT: cost,
		})
	}
	eqIdio10, toIdio, e1 := step(in.prior.EquityIdio10bp, in.prior.IdioVolWeights, in.idioW, 10.0)
	eqIdio20, _, e2 := step(in.prior.EquityIdio20bp, in.prior.IdioVolWeights, in.idioW, 20.0)
	eqEW10, toEW, e3 := step(in.prior.EquityEW10bp, in.prior.EWWeights, in.ewW, 10.0)
	eqEW20, _, e4 := step(in.prior.EquityEW20bp, in.prior.EWWeights, in.ewW, 20.0)
	eqSMA20, toSMA, e5 := step(in.prior.EquitySMA12M20bp, in.prior.SMA12MWeights, in.smaW, 20.0)

	spyRet := barReturnBetween(in.spyBars, prevDate, in.lastBarDate)
	rfRet := 0.0
	if in.lastBarDate > prevDate {
		rfRet = in.rfAnnual * (calendarDaysBetween(prevDate, in.lastBarDate) / 365.0)
	}
	maxErr := in.prior.MaxConserveErr
	for _, ev := range []float64{e1, e2, e3, e4, e5} {
		if ev > maxErr {
			maxErr = ev
		}
	}
	return markedSleeves{
		eqIdio10: eqIdio10, eqIdio20: eqIdio20, eqEW10: eqEW10, eqEW20: eqEW20, eqSMA20: eqSMA20,
		spyEq: in.prior.SPYEquity * (1.0 + spyRet), rfEq: in.prior.RFEquity * (1.0 + rfRet),
		toIdio: toIdio, toEW: toEW, toSMA: toSMA, maxErr: maxErr,
	}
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
