package court

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"parangsae/internal/engine"
	"parangsae/internal/eval"
	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/forward"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

type Status string

const (
	StatusProvenValid Status = "PROVEN_VALID"
	StatusRefuted     Status = "REFUTED"
)

const MinDeflatedSharpeProb = 0.95

var (
	ErrMissingHoldoutStart = errors.New("court: HoldoutStart date required")
	ErrNonFiniteMetric     = errors.New("court: non-finite float in verdict appendix")
	ErrMissingTrialLog     = errors.New("court: TrialLogPath required to unlock holdout")
	ErrMissingStream       = errors.New("court: Stream required")
	ErrMissingStrategy     = errors.New("court: StrategyFactory required")
)

type Proposition struct {
	Index          int    `json:"index"`
	Name           string `json:"name"`
	Passed         bool   `json:"passed"`
	Summary        string `json:"summary"`
	Counterexample string `json:"counterexample,omitempty"`
}

type HoldoutMetrics struct {
	Evaluated        bool               `json:"evaluated"`
	NetExcessTicks   int64              `json:"net_excess_ticks"`
	RiskFreeEndTicks int64              `json:"risk_free_end_ticks"`
	FinalEquityTicks int64              `json:"final_equity_ticks"`
	Appendix         eval.AppendixStats `json:"appendix"`
}

type Verdict struct {
	Status            Status             `json:"status"`
	StrategyName      string             `json:"strategy_name"`
	HypothesisID      string             `json:"hypothesis_id"`
	PreregSHA256      string             `json:"prereg_sha256"`
	CumulativeTrialsM int                `json:"cumulative_trials_m"`
	Propositions      [4]Proposition     `json:"propositions"`
	NetExcessTicks    int64              `json:"net_excess_ticks"`
	RiskFreeEndTicks  int64              `json:"risk_free_end_ticks"`
	FinalEquityTicks  int64              `json:"final_equity_ticks"`
	Appendix          eval.AppendixStats `json:"appendix"`
	Holdout           *HoldoutMetrics    `json:"holdout,omitempty"`
}

type TrialRequest struct {
	HypothesisID      string
	PreregSHA256      string
	DataSHA256        string
	HoldoutSHA256     string
	CumulativeTrialsM int
	MaxTrialsM        int
	TrialLogPath      string
	Date              string
	Stream            *timeline.Stream
	StrategyFactory   func() engine.Strategy
	Config            engine.RunConfig
	UnlockHoldout     bool
	HoldoutStream     *timeline.Stream
}

func isFiniteFloat(x float64) bool {
	return !math.IsNaN(x) && !math.IsInf(x, 0)
}

func appendixFinite(a eval.AppendixStats) bool {
	return isFiniteFloat(a.WinRate) &&
		isFiniteFloat(a.AnnualSharpe) &&
		isFiniteFloat(a.MaxDrawdown) &&
		isFiniteFloat(a.DSR) &&
		isFiniteFloat(a.PnLHHI)
}

func MarshalVerdictJSON(v Verdict) ([]byte, error) {
	if !appendixFinite(v.Appendix) {
		return nil, ErrNonFiniteMetric
	}
	if v.Holdout != nil && !appendixFinite(v.Holdout.Appendix) {
		return nil, ErrNonFiniteMetric
	}
	return json.MarshalIndent(v, "", "  ")
}

type holdoutPrecheck struct {
	ok             bool
	summary        string
	counterexample string
}

func collectDisclosureRcepts(s *timeline.Stream) map[string]bool {
	if s == nil || s.Len() == 0 {
		return nil
	}
	lastAv, ok := s.LastAvailable()
	if !ok {
		return nil
	}
	out := make(map[string]bool)
	cur := s.Cursor()
	endDT := timeline.NewDecisionTime(lastAv.Micros())
	for {
		cf, ok := cur.NextAt(endDT)
		if !ok {
			break
		}
		f := cf.Value()
		if f.Kind == timeline.FactDisclosure {
			if rec, ok := f.Payload.(pit.DisclosureRecord); ok && rec.RceptNo != "" {
				out[rec.RceptNo] = true
			}
		}
	}
	return out
}

func firstOverlappingDisclosureRcept(s *timeline.Stream, seen map[string]bool) string {
	if s == nil || s.Len() == 0 || len(seen) == 0 {
		return ""
	}
	lastAv, ok := s.LastAvailable()
	if !ok {
		return ""
	}
	cur := s.Cursor()
	endDT := timeline.NewDecisionTime(lastAv.Micros())
	for {
		cf, ok := cur.NextAt(endDT)
		if !ok {
			break
		}
		f := cf.Value()
		if f.Kind == timeline.FactDisclosure {
			if rec, ok := f.Payload.(pit.DisclosureRecord); ok && rec.RceptNo != "" && seen[rec.RceptNo] {
				return rec.RceptNo
			}
		}
	}
	return ""
}

func prevalidateHoldout(req TrialRequest) holdoutPrecheck {
	if strings.TrimSpace(req.PreregSHA256) == "" {
		return holdoutPrecheck{
			summary:        "missing preregistration sha256",
			counterexample: "prereg_sha256 is empty",
		}
	}
	if strings.TrimSpace(req.HypothesisID) == "" {
		return holdoutPrecheck{
			summary:        "missing hypothesis id",
			counterexample: "hypothesis_id is empty",
		}
	}
	if req.HoldoutStream == nil {
		return holdoutPrecheck{
			summary:        "missing holdout stream",
			counterexample: "holdout_stream is nil",
		}
	}
	cutoff := engine.HoldoutCutoff(req.Config.HoldoutStart)
	firstAv, ok := req.HoldoutStream.FirstAvailable()
	if !ok || firstAv.Micros() < cutoff.Micros() {
		ce := "holdout stream has 0 facts"
		if ok {
			ce = fmt.Sprintf("first_available=%d < cutoff=%d (%s 00:00 KST)", firstAv.Micros(), cutoff.Micros(), req.Config.HoldoutStart.ISO())
		}
		return holdoutPrecheck{
			summary:        "holdout stream empty or contains pre-holdout facts < HoldoutStart 00:00 KST",
			counterexample: ce,
		}
	}
	devRcepts := collectDisclosureRcepts(req.Stream.FilterBefore(cutoff))
	if dup := firstOverlappingDisclosureRcept(req.HoldoutStream, devRcepts); dup != "" {
		return holdoutPrecheck{
			summary:        "holdout stream shares disclosure RceptNo with dev window",
			counterexample: fmt.Sprintf("overlapping rcept_no=%s across dev and holdout", dup),
		}
	}
	return holdoutPrecheck{ok: true}
}

func Judge(req TrialRequest) (Verdict, error) {
	if req.Config.HoldoutStart.IsZero() {
		return Verdict{}, ErrMissingHoldoutStart
	}
	if req.Stream == nil {
		return Verdict{}, ErrMissingStream
	}
	if req.StrategyFactory == nil {
		return Verdict{}, ErrMissingStrategy
	}
	baseStrat := req.StrategyFactory()
	if baseStrat == nil {
		return Verdict{}, ErrMissingStrategy
	}

	var pre holdoutPrecheck
	if req.UnlockHoldout {
		if strings.TrimSpace(req.TrialLogPath) == "" {
			return Verdict{}, ErrMissingTrialLog
		}
		pre = prevalidateHoldout(req)
	}

	effectiveM := req.CumulativeTrialsM
	if strings.TrimSpace(req.TrialLogPath) != "" && strings.TrimSpace(req.HypothesisID) != "" {
		holdoutUnlocked := pre.ok && req.UnlockHoldout
		statusLabel := "DEV"
		if holdoutUnlocked {
			statusLabel = "HOLDOUT_UNLOCKED"
		}
		trialDate := strings.TrimSpace(req.Date)
		if trialDate == "" {
			trialDate = time.Now().UTC().Format("2006-01-02")
		}
		m, err := forward.RecordTrial(strings.TrimSpace(req.TrialLogPath), forward.TrialRecord{
			HypothesisID:    strings.TrimSpace(req.HypothesisID),
			PreregSHA256:    strings.TrimSpace(req.PreregSHA256),
			DataSHA256:      req.DataSHA256,
			HoldoutSHA256:   req.HoldoutSHA256,
			HoldoutUnlocked: holdoutUnlocked,
			Status:          statusLabel,
			Date:            trialDate,
		})
		if err != nil {
			return Verdict{}, err
		}
		effectiveM = m
	}

	v := Verdict{
		Status:            StatusRefuted,
		StrategyName:      baseStrat.Name(),
		HypothesisID:      req.HypothesisID,
		PreregSHA256:      req.PreregSHA256,
		CumulativeTrialsM: effectiveM,
	}

	devCfg := req.Config
	devCfg.AllowHoldout = false
	devCfg.UnlockToken = nil
	devCfg.HoldoutSession = nil

	baseRes, err := engine.Run(req.Stream, baseStrat, devCfg)
	if err != nil {
		return v, err
	}

	devAppendix := buildAppendix(*baseRes, devCfg.IdleCashRateBps, effectiveM)
	p1 := judgeCausality(req.Stream, req.StrategyFactory, devCfg, baseRes)
	p2 := judgeAccountingAndFills(baseRes)
	p3, netExcess, rfEnd, finalEq := judgeRealEdgeAndFragility(req.Stream, req.StrategyFactory, devCfg, baseRes)
	p4, holdMetrics := judgeUnseenProof(req, effectiveM, devAppendix, pre)

	v.Propositions = [4]Proposition{p1, p2, p3, p4}
	v.NetExcessTicks = netExcess
	v.RiskFreeEndTicks = rfEnd
	v.FinalEquityTicks = finalEq
	v.Appendix = devAppendix
	v.Holdout = holdMetrics

	if p1.Passed && p2.Passed && p3.Passed && p4.Passed {
		v.Status = StatusProvenValid
	}
	return v, nil
}

func activeWindowStream(stream *timeline.Stream, cfg engine.RunConfig) *timeline.Stream {
	if cfg.AllowHoldout {
		if !cfg.HoldoutStart.IsZero() {
			return stream.FilterFrom(engine.HoldoutCutoff(cfg.HoldoutStart))
		}
		return stream
	}
	if !cfg.HoldoutStart.IsZero() {
		return stream.FilterBefore(engine.HoldoutCutoff(cfg.HoldoutStart))
	}
	return stream
}

func causalityCutoffIndices(n int) []int {
	if n < 2 {
		return nil
	}
	if n == 2 {
		return []int{0}
	}
	if n == 3 {
		return []int{0, 1}
	}
	raw := [3]int{n / 4, n / 2, (3 * n) / 4}
	out := make([]int, 0, 3)
	for _, idx := range raw {
		if idx < 0 {
			idx = 0
		}
		if idx > n-2 {
			idx = n - 2
		}
		if len(out) == 0 || out[len(out)-1] != idx {
			out = append(out, idx)
		}
	}
	return out
}

func mutateFutureFact(f timeline.Fact) timeline.Fact {
	switch p := f.Payload.(type) {
	case pit.MarketBar:
		px999, _ := fixed.PriceFromInt(999_000)
		px888, _ := fixed.PriceFromInt(888_000)
		px777, _ := fixed.PriceFromInt(777_000)
		vol1, _ := fixed.QtyFromInt(1)
		p.RawOpen = px999
		p.RawHigh = px999
		p.RawLow = px999
		p.RawClose = px999
		p.PrevClose = px888
		p.AdjClose = px777
		p.Volume = vol1
		p.IsHalted = !p.IsHalted
		p.IsDelisted = !p.IsDelisted
		f.Payload = p
	case pit.DisclosureRecord:
		p.ReportName = "MUTATED_FUTURE_DISCLOSURE"
		p.Supersedes = ""
		p.Payload = "MUTATED_PAYLOAD"
		f.Payload = p
	case ledger.CorpAction:
		px555, _ := fixed.PriceFromInt(555_000)
		if p.Symbol == "" {
			p.Symbol = f.Symbol
		}
		p.Kind = ledger.CorpCashDividend
		p.CashPerShare = px555
		p.Num = 1
		p.Den = 1
		p.EntitlementSymbol = ""
		f.Payload = p
	}
	return f
}

func judgeCausality(stream *timeline.Stream, factory func() engine.Strategy, cfg engine.RunConfig, baseRes *engine.RunResult) Proposition {
	prop := Proposition{
		Index: 1,
		Name:  "Causality (No Lookahead)",
	}
	winStream := activeWindowStream(stream, cfg)
	times := winStream.DecisionTimes()
	cutIndices := causalityCutoffIndices(len(times))
	if len(cutIndices) == 0 {
		prop.Passed = true
		prop.Summary = "0 future cutoffs required (<2 timestamps)"
		return prop
	}

	type cutoffOutcome struct {
		cutoff timeline.DecisionTime
		mutErr error
		runErr error
		mutRes *engine.RunResult
	}
	outcomes := make([]cutoffOutcome, len(cutIndices))
	strats := make([]engine.Strategy, len(cutIndices))
	for i := range cutIndices {
		strats[i] = factory()
	}

	var wg sync.WaitGroup
	for i, ci := range cutIndices {
		cutoff := times[ci]
		strat := strats[i]
		wg.Add(1)
		go func(slot int, cut timeline.DecisionTime, st engine.Strategy) {
			defer wg.Done()
			mutStream, err := winStream.MutateAfter(cut, mutateFutureFact)
			if err != nil {
				outcomes[slot] = cutoffOutcome{cutoff: cut, mutErr: err}
				return
			}
			mutRes, err := engine.Run(mutStream, st, cfg)
			outcomes[slot] = cutoffOutcome{cutoff: cut, runErr: err, mutRes: mutRes}
		}(i, cutoff, strat)
	}
	wg.Wait()

	for _, out := range outcomes {
		if out.mutErr != nil {
			prop.Summary = "future mutation construction failed"
			prop.Counterexample = fmt.Sprintf("mutate after cutoff=%d failed: %v", out.cutoff.Micros(), out.mutErr)
			return prop
		}
		if out.runErr != nil {
			prop.Summary = "mutated future simulation failed"
			prop.Counterexample = fmt.Sprintf("mutated run failed at cutoff=%d: %v", out.cutoff.Micros(), out.runErr)
			return prop
		}
		if diff := firstPrefixDiff(baseRes, out.mutRes, out.cutoff); diff != "" {
			prop.Counterexample = diff
			prop.Summary = "prefix changed under future mutation"
			return prop
		}
	}
	prop.Passed = true
	prop.Summary = "0-tick prefix diff across future price, disclosure & corporate action mutations"
	return prop
}

func compareFullOrderRequests(a, b execution.OrderRequest) int {
	if c := engine.CompareOrderRequests(a, b); c != 0 {
		return c
	}
	if a.Market != b.Market {
		if a.Market < b.Market {
			return -1
		}
		return 1
	}
	if a.ExpectedPrice.Ticks() != b.ExpectedPrice.Ticks() {
		if a.ExpectedPrice.Ticks() < b.ExpectedPrice.Ticks() {
			return -1
		}
		return 1
	}
	if a.ExpectedCost.Ticks() != b.ExpectedCost.Ticks() {
		if a.ExpectedCost.Ticks() < b.ExpectedCost.Ticks() {
			return -1
		}
		return 1
	}
	if c := a.Date.Compare(b.Date); c != 0 {
		return c
	}
	if a.ReduceOnly != b.ReduceOnly {
		if !a.ReduceOnly {
			return -1
		}
		return 1
	}
	return 0
}

func canonicalizeOrders(orders []execution.OrderRequest) []execution.OrderRequest {
	cp := make([]execution.OrderRequest, len(orders))
	copy(cp, orders)
	sort.SliceStable(cp, func(i, j int) bool {
		return compareFullOrderRequests(cp[i], cp[j]) < 0
	})
	return cp
}

func sameOrderRequestFields(a, b execution.OrderRequest) bool {
	return a.ClientOrderID == b.ClientOrderID &&
		a.Symbol == b.Symbol &&
		a.Market == b.Market &&
		a.Side == b.Side &&
		a.Type == b.Type &&
		a.TIF == b.TIF &&
		a.Qty.Ticks() == b.Qty.Ticks() &&
		a.LimitPrice.Ticks() == b.LimitPrice.Ticks() &&
		a.ExpectedPrice.Ticks() == b.ExpectedPrice.Ticks() &&
		a.ExpectedCost.Ticks() == b.ExpectedCost.Ticks() &&
		a.Date == b.Date &&
		a.ReduceOnly == b.ReduceOnly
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
		if aEq[i].Date != bEq[i].Date ||
			aEq[i].DecisionTime.Micros() != bEq[i].DecisionTime.Micros() ||
			aEq[i].Equity.Ticks() != bEq[i].Equity.Ticks() ||
			aEq[i].Cash.Ticks() != bEq[i].Cash.Ticks() ||
			aEq[i].PendingCash.Ticks() != bEq[i].PendingCash.Ticks() {
			return fmt.Sprintf("cutoff=%d date=%s equity point[%d] differs", cutoff.Micros(), aEq[i].Date.ISO(), i)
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
		if aDec[i].DecisionTime.Micros() != bDec[i].DecisionTime.Micros() {
			return fmt.Sprintf("cutoff=%d decision[%d] time %d != %d", cutoff.Micros(), i, aDec[i].DecisionTime.Micros(), bDec[i].DecisionTime.Micros())
		}
		if len(aDec[i].Orders) != len(bDec[i].Orders) {
			return fmt.Sprintf("cutoff=%d orders count at %d: %d != %d", cutoff.Micros(), aDec[i].DecisionTime.Micros(), len(aDec[i].Orders), len(bDec[i].Orders))
		}
		oa := canonicalizeOrders(aDec[i].Orders)
		ob := canonicalizeOrders(bDec[i].Orders)
		for j := range oa {
			if !sameOrderRequestFields(oa[j], ob[j]) {
				return fmt.Sprintf("cutoff=%d order[%d] differs at %d", cutoff.Micros(), j, aDec[i].DecisionTime.Micros())
			}
		}
	}

	if len(a.Fills) != len(a.FillDecisionTimes) || len(b.Fills) != len(b.FillDecisionTimes) {
		return fmt.Sprintf("cutoff=%d fill decision timestamp length mismatch", cutoff.Micros())
	}
	type timedFill struct {
		dt timeline.DecisionTime
		ev ledger.FillEvent
	}
	var aFills, bFills []timedFill
	for i, ev := range a.Fills {
		if a.FillDecisionTimes[i].Micros() <= cutoff.Micros() {
			aFills = append(aFills, timedFill{dt: a.FillDecisionTimes[i], ev: ev})
		}
	}
	for i, ev := range b.Fills {
		if b.FillDecisionTimes[i].Micros() <= cutoff.Micros() {
			bFills = append(bFills, timedFill{dt: b.FillDecisionTimes[i], ev: ev})
		}
	}
	if len(aFills) != len(bFills) {
		return fmt.Sprintf("cutoff=%d fill count %d != %d", cutoff.Micros(), len(aFills), len(bFills))
	}
	for i := range aFills {
		fa, fb := aFills[i].ev, bFills[i].ev
		if aFills[i].dt.Micros() != bFills[i].dt.Micros() ||
			fa.Date != fb.Date ||
			fa.SettleDate != fb.SettleDate ||
			fa.Symbol != fb.Symbol ||
			fa.Side != fb.Side ||
			fa.Qty.Ticks() != fb.Qty.Ticks() ||
			fa.Price.Ticks() != fb.Price.Ticks() ||
			fa.Fee.Ticks() != fb.Fee.Ticks() ||
			fa.Tax.Ticks() != fb.Tax.Ticks() {
			return fmt.Sprintf("cutoff=%d fill[%d] differs at %d", cutoff.Micros(), i, aFills[i].dt.Micros())
		}
	}

	var aRej, bRej []engine.RejectedOrder
	for _, r := range a.RejectedOrders {
		if r.DecisionTime.Micros() <= cutoff.Micros() {
			aRej = append(aRej, r)
		}
	}
	for _, r := range b.RejectedOrders {
		if r.DecisionTime.Micros() <= cutoff.Micros() {
			bRej = append(bRej, r)
		}
	}
	if len(aRej) != len(bRej) {
		return fmt.Sprintf("cutoff=%d rejected order count %d != %d", cutoff.Micros(), len(aRej), len(bRej))
	}
	for i := range aRej {
		ra, rb := aRej[i], bRej[i]
		if ra.DecisionTime.Micros() != rb.DecisionTime.Micros() ||
			ra.Date != rb.Date ||
			ra.ClientOrderID != rb.ClientOrderID ||
			ra.Symbol != rb.Symbol ||
			ra.Side != rb.Side ||
			ra.Reason != rb.Reason {
			return fmt.Sprintf("cutoff=%d rejected_order[%d] differs at %d", cutoff.Micros(), i, ra.DecisionTime.Micros())
		}
	}
	return ""
}

func judgeAccountingAndFills(res *engine.RunResult) Proposition {
	prop := Proposition{
		Index: 2,
		Name:  "Real Fills & Exact Conservation",
	}
	if res == nil || res.FinalLedger == nil {
		prop.Summary = "nil run result or final ledger"
		prop.Counterexample = "missing FinalLedger"
		return prop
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
	if len(res.Fills) != len(res.FillDecisionTimes) {
		prop.Summary = "fill decision timestamp count mismatch"
		prop.Counterexample = fmt.Sprintf("fills=%d != fill_decision_times=%d", len(res.Fills), len(res.FillDecisionTimes))
		return prop
	}
	if !res.AllFillsVerifiedRaw {
		prop.Summary = "unverified raw price used in fill"
		prop.Counterexample = "AllFillsVerifiedRaw is false"
		return prop
	}
	if len(res.FinalLedger.Positions) > 0 {
		syms := make([]string, 0, len(res.FinalLedger.Positions))
		for sym, pos := range res.FinalLedger.Positions {
			if pos != nil && !pos.Qty.IsZero() {
				syms = append(syms, sym)
			}
		}
		sort.Strings(syms)
		for _, sym := range syms {
			pos := res.FinalLedger.Positions[sym]
			mark, hasMark := res.Marks[sym]
			verified := hasMark && res.VerifiedMarks[sym]
			zeroBasisEnt := hasMark && res.ZeroBasisEntitlements[sym] && pos.CostBasisTicks == 0 && mark.IsZero()
			if !verified && !zeroBasisEnt {
				prop.Summary = "unverified terminal mark on open position"
				prop.Counterexample = fmt.Sprintf("symbol=%s qty=%s lacks verified raw mark", sym, fixed.FormatDecimal(pos.Qty.Ticks()))
				return prop
			}
		}
	}
	prop.Passed = true
	prop.Summary = fmt.Sprintf("0-tick conservation & verified raw marks across %d fills (%d unfillable orders rejected)", len(res.Fills), len(res.RejectedOrders))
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

func finalEquityTicksOf(cfg engine.RunConfig, curve []engine.EquityPoint) int64 {
	if len(curve) == 0 {
		return cfg.InitialCash.Ticks()
	}
	return curve[len(curve)-1].Equity.Ticks()
}

func judgeRealEdgeAndFragility(stream *timeline.Stream, factory func() engine.Strategy, cfg engine.RunConfig, baseRes *engine.RunResult) (Proposition, int64, int64, int64) {
	prop := Proposition{
		Index: 3,
		Name:  "Real Edge & Fragility Survival",
	}
	rfEnd := computeRiskFreeEnd(cfg, baseRes.EquityCurve)
	finalEq := finalEquityTicksOf(cfg, baseRes.EquityCurve)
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
	delayStrat := factory()

	scaledCosts, scaleErr := cfg.Costs.Scaled(2)
	costCfg := cfg
	var costStrat engine.Strategy
	if scaleErr == nil {
		costCfg.Costs = scaledCosts
		costStrat = factory()
	}

	var (
		delayRes *engine.RunResult
		delayErr error
		costRes  *engine.RunResult
		costErr  error
		wg       sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		delayRes, delayErr = engine.Run(stream, delayStrat, delayCfg)
	}()
	if scaleErr == nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			costRes, costErr = engine.Run(stream, costStrat, costCfg)
		}()
	}
	wg.Wait()

	if delayErr != nil {
		prop.Summary = "+1 bar entry delay run failed"
		prop.Counterexample = fmt.Sprintf("+1 bar delay run error: %v", delayErr)
		return prop, netExcess, rfEnd, finalEq
	}
	delayRFEnd := computeRiskFreeEnd(delayCfg, delayRes.EquityCurve)
	delayEq := finalEquityTicksOf(delayCfg, delayRes.EquityCurve)
	delayExcess := delayEq - delayRFEnd
	if delayExcess <= 0 {
		prop.Summary = "edge collapses under +1 bar entry delay"
		prop.Counterexample = fmt.Sprintf("delay+1 excess=%s <= 0", fixed.FormatDecimal(delayExcess))
		return prop, netExcess, rfEnd, finalEq
	}

	if scaleErr != nil {
		prop.Summary = "invalid 2x friction schedule"
		prop.Counterexample = fmt.Sprintf("2x cost scale error: %v", scaleErr)
		return prop, netExcess, rfEnd, finalEq
	}
	if costErr != nil {
		prop.Summary = "2x friction stress run failed"
		prop.Counterexample = fmt.Sprintf("2x cost run error: %v", costErr)
		return prop, netExcess, rfEnd, finalEq
	}
	costRFEnd := computeRiskFreeEnd(costCfg, costRes.EquityCurve)
	costEq := finalEquityTicksOf(costCfg, costRes.EquityCurve)
	costExcess := costEq - costRFEnd
	if costExcess <= 0 {
		prop.Summary = "edge collapses under 2x friction stress"
		prop.Counterexample = fmt.Sprintf("2x_cost excess=%s <= 0", fixed.FormatDecimal(costExcess))
		return prop, netExcess, rfEnd, finalEq
	}

	var maxEpisode int64
	for _, ep := range baseRes.TradePnLs {
		if ep.NetPnL.Ticks() > maxEpisode {
			maxEpisode = ep.NetPnL.Ticks()
		}
	}
	if len(baseRes.TradePnLs) < 2 || netExcess-maxEpisode <= 0 {
		prop.Summary = "edge depends on single top-1 outlier episode"
		prop.Counterexample = fmt.Sprintf("episodes=%d excess=%s top1=%s remaining=%s", len(baseRes.TradePnLs), fixed.FormatDecimal(netExcess), fixed.FormatDecimal(maxEpisode), fixed.FormatDecimal(netExcess-maxEpisode))
		return prop, netExcess, rfEnd, finalEq
	}

	prop.Passed = true
	prop.Summary = fmt.Sprintf("excess=%s survives +1bar(%s), 2x_cost(%s), drop_top1(%s)",
		fixed.FormatDecimal(netExcess),
		fixed.FormatDecimal(delayExcess),
		fixed.FormatDecimal(costExcess),
		fixed.FormatDecimal(netExcess-maxEpisode),
	)
	return prop, netExcess, rfEnd, finalEq
}

func judgeUnseenProof(req TrialRequest, effectiveM int, devAppendix eval.AppendixStats, pre holdoutPrecheck) (Proposition, *HoldoutMetrics) {
	prop := Proposition{
		Index: 4,
		Name:  "Unseen Proof (Prereg + Sealed Holdout)",
	}
	prereg := strings.TrimSpace(req.PreregSHA256)
	hyp := strings.TrimSpace(req.HypothesisID)
	if prereg == "" {
		prop.Summary = "missing preregistration sha256"
		prop.Counterexample = "prereg_sha256 is empty"
		return prop, nil
	}
	if hyp == "" {
		prop.Summary = "missing hypothesis id"
		prop.Counterexample = "hypothesis_id is empty"
		return prop, nil
	}
	if effectiveM < 1 {
		prop.Summary = "trial counter M missing"
		prop.Counterexample = fmt.Sprintf("M=%d < 1", effectiveM)
		return prop, nil
	}
	if req.MaxTrialsM > 0 && effectiveM > req.MaxTrialsM {
		prop.Summary = "trial budget M exceeded prereg cap"
		prop.Counterexample = fmt.Sprintf("M=%d > max_trials_m=%d", effectiveM, req.MaxTrialsM)
		return prop, nil
	}
	if req.UnlockHoldout && !pre.ok {
		prop.Summary = pre.summary
		prop.Counterexample = pre.counterexample
		return prop, nil
	}
	if devAppendix.DSR < MinDeflatedSharpeProb {
		prop.Summary = fmt.Sprintf("deflated sharpe DSR=%.4f < %.2f at M=%d", devAppendix.DSR, MinDeflatedSharpeProb, effectiveM)
		prop.Counterexample = fmt.Sprintf("DSR=%.4f below threshold %.2f", devAppendix.DSR, MinDeflatedSharpeProb)
		return prop, nil
	}
	if !req.UnlockHoldout || req.HoldoutStream == nil {
		prop.Summary = "dev-only check passed M-deflated DSR; holdout remains sealed"
		prop.Counterexample = fmt.Sprintf("holdout sealed at M=%d (DSR=%.4f)", effectiveM, devAppendix.DSR)
		return prop, nil
	}

	tok, err := engine.NewHoldoutUnlockToken(prereg, hyp)
	if err != nil {
		prop.Summary = "holdout unlock token rejected"
		prop.Counterexample = err.Error()
		return prop, nil
	}
	sess, err := tok.OpenSession(prereg, hyp)
	if err != nil {
		prop.Summary = "holdout session open failed"
		prop.Counterexample = err.Error()
		return prop, nil
	}
	defer sess.Close()

	holdCfg := req.Config
	holdCfg.HoldoutStart = req.Config.HoldoutStart
	holdCfg.AllowHoldout = true
	holdCfg.UnlockToken = nil
	holdCfg.HoldoutSession = sess

	holdRes, err := engine.Run(req.HoldoutStream, req.StrategyFactory(), holdCfg)
	if err != nil {
		prop.Summary = "holdout run failed"
		prop.Counterexample = err.Error()
		return prop, nil
	}

	h1 := judgeCausality(req.HoldoutStream, req.StrategyFactory, holdCfg, holdRes)
	h2 := judgeAccountingAndFills(holdRes)
	h3, hExcess, hRFEnd, hFinalEq := judgeRealEdgeAndFragility(req.HoldoutStream, req.StrategyFactory, holdCfg, holdRes)
	hm := &HoldoutMetrics{
		Evaluated:        true,
		NetExcessTicks:   hExcess,
		RiskFreeEndTicks: hRFEnd,
		FinalEquityTicks: hFinalEq,
		Appendix:         buildAppendix(*holdRes, holdCfg.IdleCashRateBps, 1),
	}

	if !h1.Passed {
		prop.Summary = "holdout failed causality"
		prop.Counterexample = h1.Counterexample
		return prop, hm
	}
	if !h2.Passed {
		prop.Summary = "holdout failed conservation"
		prop.Counterexample = h2.Counterexample
		return prop, hm
	}
	if !h3.Passed {
		prop.Summary = "holdout failed real edge & fragility"
		prop.Counterexample = h3.Counterexample
		return prop, hm
	}
	prop.Passed = true
	prop.Summary = fmt.Sprintf("single-shot holdout PROVEN (M=%d, DSR=%.4f, prereg=%s, excess=%s)", effectiveM, devAppendix.DSR, prereg[:min(8, len(prereg))], fixed.FormatDecimal(hExcess))
	return prop, hm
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
	if len(res.Fills) > 0 {
		excess, periodsPerYear := eval.DailyExcessReturns(dates, equityTicks, idleRateBps)
		if len(excess) >= 2 && periodsPerYear > 0 {
			st.AnnualSharpe = eval.AnnualizedSharpe(excess, periodsPerYear)
			st.DSR = eval.DSR(excess, max(1, trialsM), 0)
		}
	}
	return st
}

func FormatVerdict(v Verdict) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "VERDICT: %s | Strategy=%s | Hypothesis=%s | M=%d | Prereg=%s\n", v.Status, v.StrategyName, v.HypothesisID, v.CumulativeTrialsM, v.PreregSHA256)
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
