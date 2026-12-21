package court

import (
	"fmt"
	"strings"

	"parangsae/internal/engine"
	"parangsae/internal/eval"
	"parangsae/internal/fixed"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

type Status string

const (
	StatusProvenValid Status = "PROVEN_VALID"
	StatusRefuted     Status = "REFUTED"
)

type Proposition struct {
	Index          int    `json:"index"`
	Name           string `json:"name"`
	Passed         bool   `json:"passed"`
	Summary        string `json:"summary"`
	Counterexample string `json:"counterexample,omitempty"`
}

type Verdict struct {
	Status            Status             `json:"status"`
	HypothesisID      string             `json:"hypothesis_id"`
	PreregSHA256      string             `json:"prereg_sha256"`
	CumulativeTrialsM int                `json:"cumulative_trials_m"`
	Propositions      [4]Proposition     `json:"propositions"`
	NetExcessTicks    int64              `json:"net_excess_ticks"`
	RiskFreeEndTicks  int64              `json:"risk_free_end_ticks"`
	FinalEquityTicks  int64              `json:"final_equity_ticks"`
	Appendix          eval.AppendixStats `json:"appendix"`
}

type TrialRequest struct {
	HypothesisID      string
	PreregSHA256      string
	CumulativeTrialsM int
	Stream            *timeline.Stream
	StrategyFactory   func() engine.Strategy
	Config            engine.RunConfig
	HoldoutStream     *timeline.Stream
	HoldoutToken      *engine.HoldoutUnlockToken
}

func Judge(req TrialRequest) (Verdict, error) {
	v := Verdict{
		Status:            StatusRefuted,
		HypothesisID:      req.HypothesisID,
		PreregSHA256:      req.PreregSHA256,
		CumulativeTrialsM: req.CumulativeTrialsM,
	}

	devCfg := req.Config
	devCfg.AllowHoldout = false
	devCfg.UnlockToken = nil

	baseRes, err := engine.Run(req.Stream, req.StrategyFactory(), devCfg)
	if err != nil {
		return v, err
	}

	p1 := judgeCausality(req.Stream, req.StrategyFactory, devCfg, baseRes)
	p2 := judgeAccountingAndFills(baseRes)
	p3, netExcess, rfEnd, finalEq := judgeRealEdgeAndFragility(req.Stream, req.StrategyFactory, devCfg, baseRes)
	p4 := judgeUnseenProof(req)

	v.Propositions = [4]Proposition{p1, p2, p3, p4}
	v.NetExcessTicks = netExcess
	v.RiskFreeEndTicks = rfEnd
	v.FinalEquityTicks = finalEq
	v.Appendix = buildAppendix(*baseRes, devCfg.IdleCashRateBps, req.CumulativeTrialsM)

	if p1.Passed && p2.Passed && p3.Passed && p4.Passed {
		v.Status = StatusProvenValid
	}
	return v, nil
}

func judgeCausality(stream *timeline.Stream, factory func() engine.Strategy, cfg engine.RunConfig, baseRes *engine.RunResult) Proposition {
	prop := Proposition{
		Index: 1,
		Name:  "Causality (No Lookahead)",
	}
	times := stream.DecisionTimes()
	if len(times) < 2 {
		prop.Passed = true
		prop.Summary = "0 future cutoffs required (<2 timestamps)"
		return prop
	}
	cutIndices := []int{len(times) / 3, (2 * len(times)) / 3}
	for _, ci := range cutIndices {
		if ci <= 0 || ci >= len(times) {
			continue
		}
		cutoff := times[ci]
		mutStream, err := stream.MutateAfter(cutoff, func(f timeline.Fact) timeline.Fact {
			switch p := f.Payload.(type) {
			case pit.MarketBar:
				badP, _ := fixed.PriceFromInt(999_999)
				p.RawOpen = badP
				p.RawHigh = badP
				p.RawLow = badP
				p.RawClose = badP
				f.Payload = p
			case pit.DisclosureRecord:
				p.ReportName = "MUTATED_FUTURE_AMENDMENT"
				p.Payload = nil
				f.Payload = p
			}
			return f
		})
		if err != nil {
			prop.Counterexample = fmt.Sprintf("mutate after cutoff=%d failed: %v", cutoff.Micros(), err)
			return prop
		}
		mutRes, err := engine.Run(mutStream, factory(), cfg)
		if err != nil {
			prop.Counterexample = fmt.Sprintf("mutated run failed at cutoff=%d: %v", cutoff.Micros(), err)
			return prop
		}
		if diff := firstPrefixDiff(baseRes, mutRes, cutoff); diff != "" {
			prop.Counterexample = diff
			prop.Summary = "prefix changed under future mutation"
			return prop
		}
	}
	prop.Passed = true
	prop.Summary = "0-tick prefix diff across future price & disclosure mutations"
	return prop
}

func firstPrefixDiff(a, b *engine.RunResult, cutoff timeline.DecisionTime) string {
	var aEq, bEq []engine.EquityPoint
	for _, pt := range a.EquityCurve {
		if pt.DecisionTime.Micros() <= cutoff.Micros() {
			aEq = append(aEq, pt)
		}
	}
	for _, pt := range b.EquityCurve {
		if pt.DecisionTime.Micros() <= cutoff.Micros() {
			bEq = append(bEq, pt)
		}
	}
	if len(aEq) != len(bEq) {
		return fmt.Sprintf("cutoff=%d equity count %d != %d", cutoff.Micros(), len(aEq), len(bEq))
	}
	for i := range aEq {
		if aEq[i].Equity.Ticks() != bEq[i].Equity.Ticks() || aEq[i].Cash.Ticks() != bEq[i].Cash.Ticks() {
			return fmt.Sprintf("cutoff=%d date=%s equity %d != %d", cutoff.Micros(), aEq[i].Date.ISO(), aEq[i].Equity.Ticks(), bEq[i].Equity.Ticks())
		}
	}
	var aDec, bDec []engine.DecisionRecord
	for _, d := range a.Decisions {
		if d.DecisionTime.Micros() <= cutoff.Micros() {
			aDec = append(aDec, d)
		}
	}
	for _, d := range b.Decisions {
		if d.DecisionTime.Micros() <= cutoff.Micros() {
			bDec = append(bDec, d)
		}
	}
	if len(aDec) != len(bDec) {
		return fmt.Sprintf("cutoff=%d decision count %d != %d", cutoff.Micros(), len(aDec), len(bDec))
	}
	for i := range aDec {
		if len(aDec[i].Orders) != len(bDec[i].Orders) {
			return fmt.Sprintf("cutoff=%d orders at %d differ", cutoff.Micros(), aDec[i].DecisionTime.Micros())
		}
		for j := range aDec[i].Orders {
			if aDec[i].Orders[j].Symbol != bDec[i].Orders[j].Symbol ||
				aDec[i].Orders[j].Qty.Ticks() != bDec[i].Orders[j].Qty.Ticks() ||
				aDec[i].Orders[j].Side != bDec[i].Orders[j].Side {
				return fmt.Sprintf("cutoff=%d order[%d] differs at %d", cutoff.Micros(), j, aDec[i].DecisionTime.Micros())
			}
		}
	}
	return ""
}

func judgeAccountingAndFills(res *engine.RunResult) Proposition {
	prop := Proposition{
		Index: 2,
		Name:  "Real Fills & Exact Conservation",
	}
	if res.ConservationErr != nil {
		prop.Counterexample = res.ConservationErr.Error()
		prop.Summary = "ledger conservation violated"
		return prop
	}
	if err := res.FinalLedger.VerifyConservation(res.Marks); err != nil {
		prop.Counterexample = err.Error()
		prop.Summary = "final big.Rat conservation check failed"
		return prop
	}
	prop.Passed = true
	prop.Summary = fmt.Sprintf("0-tick conservation verified across %d fills (%d unfillable orders rejected)", len(res.Fills), len(res.RejectedOrders))
	return prop
}

func computeRiskFreeEnd(cfg engine.RunConfig, curve []engine.EquityPoint) int64 {
	if len(curve) < 2 {
		return cfg.InitialCash.Ticks()
	}
	rfLed := ledger.New(cfg.InitialCash, ledger.AccountingFIFO)
	for i := 1; i < len(curve); i++ {
		days := curve[i].Date.DaysSince(curve[i-1].Date)
		if days > 0 {
			_ = rfLed.AccrueIdleCashInterest(cfg.IdleCashRateBps, days)
		}
	}
	return rfLed.Cash.Ticks()
}

func judgeRealEdgeAndFragility(stream *timeline.Stream, factory func() engine.Strategy, cfg engine.RunConfig, baseRes *engine.RunResult) (Proposition, int64, int64, int64) {
	prop := Proposition{
		Index: 3,
		Name:  "Real Edge & Fragility Survival",
	}
	rfEnd := computeRiskFreeEnd(cfg, baseRes.EquityCurve)
	finalEq := cfg.InitialCash.Ticks()
	if len(baseRes.EquityCurve) > 0 {
		finalEq = baseRes.EquityCurve[len(baseRes.EquityCurve)-1].Equity.Ticks()
	}
	netExcess := finalEq - rfEnd
	if len(baseRes.Fills) == 0 {
		prop.Summary = "zero fills executed"
		prop.Counterexample = "no executed trades to prove edge"
		return prop, netExcess, rfEnd, finalEq
	}
	if netExcess <= 0 {
		prop.Summary = "failed to beat risk-free cash baseline"
		prop.Counterexample = fmt.Sprintf("final=%s <= rf=%s", fixed.FormatDecimal(finalEq), fixed.FormatDecimal(rfEnd))
		return prop, netExcess, rfEnd, finalEq
	}

	delayCfg := cfg
	delayCfg.FillDelayBars = cfg.FillDelayBars + 1
	delayRes, err := engine.Run(stream, factory(), delayCfg)
	if err != nil {
		prop.Counterexample = fmt.Sprintf("+1 bar delay run error: %v", err)
		return prop, netExcess, rfEnd, finalEq
	}
	delayEq := cfg.InitialCash.Ticks()
	if len(delayRes.EquityCurve) > 0 {
		delayEq = delayRes.EquityCurve[len(delayRes.EquityCurve)-1].Equity.Ticks()
	}
	if delayEq-rfEnd <= 0 {
		prop.Summary = "edge collapses under +1 bar entry delay"
		prop.Counterexample = fmt.Sprintf("delay+1 excess=%s <= 0", fixed.FormatDecimal(delayEq-rfEnd))
		return prop, netExcess, rfEnd, finalEq
	}

	scaledCosts, err := cfg.Costs.Scaled(2)
	if err != nil {
		prop.Summary = "invalid 2x friction schedule"
		prop.Counterexample = fmt.Sprintf("2x cost scale error: %v", err)
		return prop, netExcess, rfEnd, finalEq
	}
	costCfg := cfg
	costCfg.Costs = scaledCosts
	costRes, err := engine.Run(stream, factory(), costCfg)
	if err != nil {
		prop.Counterexample = fmt.Sprintf("2x cost run error: %v", err)
		return prop, netExcess, rfEnd, finalEq
	}
	costEq := cfg.InitialCash.Ticks()
	if len(costRes.EquityCurve) > 0 {
		costEq = costRes.EquityCurve[len(costRes.EquityCurve)-1].Equity.Ticks()
	}
	if costEq-rfEnd <= 0 {
		prop.Summary = "edge collapses under 2x friction stress"
		prop.Counterexample = fmt.Sprintf("2x_cost excess=%s <= 0", fixed.FormatDecimal(costEq-rfEnd))
		return prop, netExcess, rfEnd, finalEq
	}

	var maxTrade int64
	for _, tr := range baseRes.TradePnLs {
		if tr.NetPnL.Ticks() > maxTrade {
			maxTrade = tr.NetPnL.Ticks()
		}
	}
	if len(baseRes.TradePnLs) < 2 || netExcess-maxTrade <= 0 {
		prop.Summary = "edge depends on single top-1 outlier trade"
		prop.Counterexample = fmt.Sprintf("trades=%d excess=%s top1=%s remaining=%s", len(baseRes.TradePnLs), fixed.FormatDecimal(netExcess), fixed.FormatDecimal(maxTrade), fixed.FormatDecimal(netExcess-maxTrade))
		return prop, netExcess, rfEnd, finalEq
	}

	prop.Passed = true
	prop.Summary = fmt.Sprintf("excess=%s survives +1bar(%s), 2x_cost(%s), drop_top1(%s)",
		fixed.FormatDecimal(netExcess),
		fixed.FormatDecimal(delayEq-rfEnd),
		fixed.FormatDecimal(costEq-rfEnd),
		fixed.FormatDecimal(netExcess-maxTrade),
	)
	return prop, netExcess, rfEnd, finalEq
}

func judgeUnseenProof(req TrialRequest) Proposition {
	prop := Proposition{
		Index: 4,
		Name:  "Unseen Proof (Prereg + Sealed Holdout)",
	}
	if req.PreregSHA256 == "" {
		prop.Summary = "missing preregistration sha256"
		prop.Counterexample = "prereg_sha256 is empty"
		return prop
	}
	if req.CumulativeTrialsM < 1 {
		prop.Summary = "trial counter M missing"
		prop.Counterexample = fmt.Sprintf("M=%d < 1", req.CumulativeTrialsM)
		return prop
	}
	if req.HoldoutToken == nil || req.HoldoutStream == nil {
		prop.Summary = fmt.Sprintf("dev-only check (M=%d); holdout remains sealed", req.CumulativeTrialsM)
		prop.Counterexample = "holdout not yet opened with single-use unlock token"
		return prop
	}
	holdCfg := req.Config
	holdCfg.AllowHoldout = true
	holdCfg.UnlockToken = req.HoldoutToken
	holdRes, err := engine.Run(req.HoldoutStream, req.StrategyFactory(), holdCfg)
	if err != nil {
		prop.Summary = "holdout run failed"
		prop.Counterexample = err.Error()
		return prop
	}
	holdStressCfg := req.Config
	holdStressCfg.HoldoutStart = timeline.Date{}
	holdStressCfg.AllowHoldout = false
	holdStressCfg.UnlockToken = nil

	h1 := judgeCausality(req.HoldoutStream, req.StrategyFactory, holdStressCfg, holdRes)
	if !h1.Passed {
		prop.Summary = "holdout failed causality"
		prop.Counterexample = h1.Counterexample
		return prop
	}
	h2 := judgeAccountingAndFills(holdRes)
	if !h2.Passed {
		prop.Summary = "holdout failed conservation"
		prop.Counterexample = h2.Counterexample
		return prop
	}
	h3, hExcess, _, _ := judgeRealEdgeAndFragility(req.HoldoutStream, req.StrategyFactory, holdStressCfg, holdRes)
	if !h3.Passed {
		prop.Summary = "holdout failed real edge & fragility"
		prop.Counterexample = h3.Counterexample
		return prop
	}
	prop.Passed = true
	prop.Summary = fmt.Sprintf("single-shot holdout PROVEN (M=%d, prereg=%s, excess=%s)", req.CumulativeTrialsM, req.PreregSHA256[:min(8, len(req.PreregSHA256))], fixed.FormatDecimal(hExcess))
	return prop
}

func buildAppendix(res engine.RunResult, idleRateBps fixed.Bps, trialsM int) eval.AppendixStats {
	st := eval.AppendixStats{
		TotalTrades:   len(res.TradePnLs),
		RejectedCount: len(res.RejectedOrders),
	}
	posPnLs := make([]float64, 0, len(res.TradePnLs))
	for _, tr := range res.TradePnLs {
		if tr.NetPnL.Ticks() > 0 {
			st.WinningTrades++
			posPnLs = append(posPnLs, float64(tr.NetPnL.Ticks())/float64(fixed.Scale))
		}
	}
	if st.TotalTrades > 0 {
		st.WinRate = float64(st.WinningTrades) / float64(st.TotalTrades)
	}
	st.PnLHHI = eval.HHI(posPnLs)
	n := len(res.EquityCurve)
	eq := make([]float64, n)
	dates := make([]timeline.Date, n)
	equityTicks := make([]int64, n)
	for i, pt := range res.EquityCurve {
		dates[i] = pt.Date
		equityTicks[i] = pt.Equity.Ticks()
		eq[i] = float64(pt.Equity.Ticks()) / float64(fixed.Scale)
	}
	if mdd, err := eval.MaxDrawdown(eq); err == nil {
		st.MaxDrawdown = mdd
	}
	excess, periodsPerYear := eval.DailyExcessReturns(dates, equityTicks, idleRateBps)
	if len(excess) >= 2 && periodsPerYear > 0 {
		st.AnnualSharpe = eval.AnnualizedSharpe(excess, periodsPerYear)
		st.DSR = eval.DSR(excess, max(1, trialsM), 0)
	}
	return st
}

func FormatVerdict(v Verdict) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "VERDICT: %s | Hypothesis=%s | M=%d | Prereg=%s\n", v.Status, v.HypothesisID, v.CumulativeTrialsM, v.PreregSHA256)
	for _, p := range v.Propositions {
		mark := "FALSE"
		if p.Passed {
			mark = "TRUE "
		}
		fmt.Fprintf(&sb, "  [%s] P%d %s: %s\n", mark, p.Index, p.Name, p.Summary)
		if !p.Passed && p.Counterexample != "" {
			fmt.Fprintf(&sb, "          -> Counterexample: %s\n", p.Counterexample)
		}
	}
	return sb.String()
}
