package court

import (
	"bufio"
	"encoding/json"
	"errors"
	"math"
	"math/bits"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type campaignStreamRecord struct {
	Kind        string               `json:"kind"`
	Date        timeline.Date        `json:"date"`
	EventTs     timeline.EventTs     `json:"event_ts"`
	AvailableTs timeline.AvailableTs `json:"available_ts"`
	ReceivedTs  timeline.ReceivedTs  `json:"received_ts"`
	Symbol      string               `json:"symbol"`
	Market      string               `json:"market"`
	Bar         *struct {
		RawOpen     fixed.Price `json:"raw_open"`
		RawHigh     fixed.Price `json:"raw_high"`
		RawLow      fixed.Price `json:"raw_low"`
		RawClose    fixed.Price `json:"raw_close"`
		PrevClose   fixed.Price `json:"prev_close"`
		Volume      fixed.Qty   `json:"volume"`
		IsHalted    bool        `json:"is_halted"`
		IsDelisted  bool        `json:"is_delisted"`
		VerifiedRaw bool        `json:"verified_raw"`
	} `json:"bar"`
	CorpAction *struct {
		ActionKind   string      `json:"action_kind"`
		CashPerShare fixed.Price `json:"cash_per_share"`
	} `json:"corp_action"`
}

func loadCampaignETFStream(t *testing.T, path string) *timeline.Stream {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()

	var facts []timeline.Fact
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	seq := uint64(0)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var rec campaignStreamRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			t.Fatalf("unmarshal line %d: %v", seq+1, err)
		}
		seq++
		ts := timeline.Timestamps{Event: rec.EventTs, Available: rec.AvailableTs, Received: rec.ReceivedTs}
		switch rec.Kind {
		case "bar":
			facts = append(facts, timeline.Fact{
				TS: ts, Seq: seq, Symbol: rec.Symbol, Kind: timeline.FactBar,
				Payload: pit.MarketBar{
					Date: rec.Date, Symbol: rec.Symbol, Market: instrument.MarketKRXETF,
					RawOpen: rec.Bar.RawOpen, RawHigh: rec.Bar.RawHigh, RawLow: rec.Bar.RawLow,
					RawClose: rec.Bar.RawClose, PrevClose: rec.Bar.PrevClose, Volume: rec.Bar.Volume,
					IsHalted: rec.Bar.IsHalted, IsDelisted: rec.Bar.IsDelisted, VerifiedRaw: rec.Bar.VerifiedRaw,
				},
			})
		case "corp_action":
			facts = append(facts, timeline.Fact{
				TS: ts, Seq: seq, Symbol: rec.Symbol, Kind: timeline.FactCorpAction,
				Payload: ledger.CorpAction{
					Date: rec.Date, Symbol: rec.Symbol, Market: instrument.MarketKRXETF,
					Kind: ledger.CorpCashDividend, CashPerShare: rec.CorpAction.CashPerShare,
				},
			})
		default:
			t.Fatalf("unexpected record kind %q", rec.Kind)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	s, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type cmpDatedClose struct {
	date timeline.Date
	px   fixed.Price
}

type cmpTRHistory struct {
	series map[string][]cmpDatedClose
}

func cmpMonthIndex(d timeline.Date) int {
	return d.Year()*12 + int(d.Month()) - 1
}

func cmpLastCompletedMonth(session timeline.Date) int {
	m := cmpMonthIndex(session)
	if cmpMonthIndex(instrument.AddKRXTradingDays(session, 1)) == m {
		return m - 1
	}
	return m
}

func (h cmpTRHistory) add(symbol string, d timeline.Date, px fixed.Price) {
	seq := h.series[symbol]
	if n := len(seq); n > 0 && !d.After(seq[n-1].date) {
		return
	}
	h.series[symbol] = append(seq, cmpDatedClose{date: d, px: px})
}

func (h cmpTRHistory) dropBefore(first timeline.Date) {
	for sym, seq := range h.series {
		n := 0
		for n < len(seq) && seq[n].date.Before(first) {
			n++
		}
		h.series[sym] = slices.Delete(seq, 0, n)
	}
}

func (h cmpTRHistory) lastClose(symbol string) (fixed.Price, bool) {
	seq := h.series[symbol]
	if len(seq) == 0 {
		return fixed.Price{}, false
	}
	return seq[len(seq)-1].px, true
}

func (h cmpTRHistory) rescale(symbol string, num, den int64) error {
	seq := h.series[symbol]
	for i := range seq {
		ticks, err := fixed.MulDivTrunc(seq[i].px.Ticks(), num, den)
		if err != nil {
			return err
		}
		if seq[i].px, err = fixed.NewPrice(ticks); err != nil {
			return err
		}
	}
	return nil
}

func (h cmpTRHistory) applyDistribution(symbol string, perShare fixed.Price) error {
	last, ok := h.lastClose(symbol)
	if !ok {
		return nil
	}
	return h.rescale(symbol, last.Ticks()-perShare.Ticks(), last.Ticks())
}

func (h cmpTRHistory) monthEndCloses(symbol string, month, n int) ([]int64, bool) {
	out := make([]int64, n)
	filled := 0
	seq := h.series[symbol]
	for i := len(seq) - 1; i >= 0 && filled < n; i-- {
		want := month - filled
		switch m := cmpMonthIndex(seq[i].date); {
		case m < want:
			return nil, false
		case m == want:
			out[n-1-filled] = seq[i].px.Ticks()
			filled++
		}
	}
	return out, filled == n
}

func (h cmpTRHistory) windowReturn(symbol string, month, months, skip int) (int64, bool, error) {
	closes, ok := h.monthEndCloses(symbol, month, months+1)
	if !ok {
		return 0, false, nil
	}
	first, last := closes[0], closes[months-skip]
	ret, err := fixed.MulDivTrunc(last-first, fixed.Scale, first)
	return ret, err == nil, err
}

func cmpIsqrtUint64(n uint64) uint64 {
	if n < 2 {
		return n
	}
	x := uint64(1) << ((bits.Len64(n) + 1) / 2)
	for {
		y := (x + n/x) / 2
		if y >= x {
			return x
		}
		x = y
	}
}

func (h cmpTRHistory) dailyVol(symbol string, month, sessions int) (int64, bool, error) {
	seq := h.series[symbol]
	end := len(seq)
	for end > 0 && cmpMonthIndex(seq[end-1].date) > month {
		end--
	}
	if end < sessions+1 || cmpMonthIndex(seq[end-1].date) != month {
		return 0, false, nil
	}
	closes := seq[end-sessions-1 : end]
	var sum, sumSquares int64
	for i := 1; i < len(closes); i++ {
		prev, cur := closes[i-1].px.Ticks(), closes[i].px.Ticks()
		ret, err := fixed.MulDivTrunc(cur-prev, fixed.Scale, prev)
		if err != nil {
			return 0, false, err
		}
		sq, err := fixed.CheckedMul(ret, ret)
		if err != nil {
			return 0, false, err
		}
		if sumSquares, err = fixed.CheckedAdd(sumSquares, sq); err != nil {
			return 0, false, err
		}
		if sum, err = fixed.CheckedAdd(sum, ret); err != nil {
			return 0, false, err
		}
	}
	n := int64(len(closes) - 1)
	meanSq, err := fixed.MulDivCeil(sum, sum, n)
	if err != nil {
		return 0, false, err
	}
	return int64(cmpIsqrtUint64(uint64((sumSquares - meanSq) / (n - 1)))), true, nil
}

var cmpMultiAssets = []string{
	"069500", "101280", "114260", "130680", "132030", "133690",
	"136340", "138230", "143850", "148070", "192090", "195930",
}

const cmpCashETF = "153130"

func cmpSortedSymbols() []string {
	out := append(slices.Clone(cmpMultiAssets), cmpCashETF)
	sort.Strings(out)
	return out
}

type cmpRuleFn func(h cmpTRHistory, month int) (map[string]int64, error)

func cmpSlotWeights(slots int, held []string) map[string]int64 {
	slotBps := fixed.BpsDenom / int64(slots)
	w := make(map[string]int64, len(held)+1)
	for _, s := range held {
		w[s] = slotBps
	}
	if idle := slots - len(held); idle > 0 {
		w[cmpCashETF] = slotBps * int64(idle)
	}
	return w
}

func cmpEqualWeightRule(h cmpTRHistory, month int) (map[string]int64, error) {
	var listed []string
	for _, sym := range cmpMultiAssets {
		if _, ok := h.monthEndCloses(sym, month, 1); ok {
			listed = append(listed, sym)
		}
	}
	if len(listed) == 0 {
		return nil, nil
	}
	return cmpSlotWeights(len(listed), listed), nil
}

func cmpRiskParityRule(h cmpTRHistory, month int) (map[string]int64, error) {
	type item struct {
		sym string
		w   int64
	}
	var items []item
	var total int64
	for _, sym := range cmpMultiAssets {
		vol, ok, err := h.dailyVol(sym, month, 60)
		if err != nil {
			return nil, err
		}
		if !ok || vol <= 0 {
			continue
		}
		inv := int64(1_000_000_000) / vol
		if inv <= 0 {
			continue
		}
		items = append(items, item{sym: sym, w: inv})
		total += inv
	}
	if total <= 0 {
		return nil, nil
	}
	out := make(map[string]int64, len(items))
	var allocated int64
	for _, it := range items {
		w := it.w * fixed.BpsDenom / total
		if w > 0 && allocated+w <= fixed.BpsDenom {
			out[it.sym] = w
			allocated += w
		}
	}
	return out, nil
}

func cmpMomentumRule(slots int) cmpRuleFn {
	return func(h cmpTRHistory, month int) (map[string]int64, error) {
		cashRet, ok, err := h.windowReturn(cmpCashETF, month, 12, 1)
		if err != nil || !ok {
			return nil, err
		}
		type scored struct {
			sym   string
			score int64
		}
		var list []scored
		for _, sym := range cmpMultiAssets {
			v, ok, err := h.windowReturn(sym, month, 12, 1)
			if err != nil {
				return nil, err
			}
			if ok {
				list = append(list, scored{sym: sym, score: v})
			}
		}
		if len(list) == 0 {
			return nil, nil
		}
		sort.Slice(list, func(i, j int) bool {
			if list[i].score != list[j].score {
				return list[i].score > list[j].score
			}
			return list[i].sym < list[j].sym
		})
		top := list[:min(slots, len(list))]
		var held []string
		for _, s := range top {
			if s.score > cashRet {
				held = append(held, s.sym)
			}
		}
		return cmpSlotWeights(slots, held), nil
	}
}

func cmpTrend10MRule(h cmpTRHistory, month int) (map[string]int64, error) {
	var held []string
	seenAny := false
	for _, sym := range cmpMultiAssets {
		closes, ok := h.monthEndCloses(sym, month, 10)
		if !ok {
			continue
		}
		seenAny = true
		var gap int64
		for _, px := range closes {
			var err error
			if gap, err = fixed.CheckedAdd(gap, closes[9]-px); err != nil {
				return nil, err
			}
		}
		if gap > 0 {
			held = append(held, sym)
		}
	}
	if !seenAny {
		return nil, nil
	}
	return cmpSlotWeights(len(cmpMultiAssets), held), nil
}

type cmpMonthlyETFStrat struct {
	name      string
	rule      cmpRuleFn
	hist      cmpTRHistory
	decidedOn timeline.Date
	targets   map[string]int64
}

func (s *cmpMonthlyETFStrat) Name() string { return s.name }

func (s *cmpMonthlyETFStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	closed := false
	for cf := range ctx.StepFacts() {
		switch p := cf.Value().Payload.(type) {
		case pit.MarketBar:
			if p.VerifiedRaw && !p.IsHalted && !p.IsDelisted && !p.Volume.IsZero() && p.RawClose.Ticks() > 0 {
				s.hist.add(p.Symbol, p.Date, p.RawClose)
			}
			closed = closed || p.Date == ctx.Date()
		case ledger.CorpAction:
			if p.Kind == ledger.CorpCashDividend {
				if err := s.hist.applyDistribution(p.Symbol, p.CashPerShare); err != nil {
					return nil, err
				}
			}
		}
	}
	if !closed {
		return nil, nil
	}
	month := cmpLastCompletedMonth(ctx.Date())
	if s.decidedOn.IsZero() || month > cmpLastCompletedMonth(s.decidedOn) {
		s.hist.dropBefore(instrument.AddKRXTradingDays(ctx.Date(), -299))
		weights, err := s.rule(s.hist, month)
		if err != nil {
			return nil, err
		}
		s.decidedOn = ctx.Date()
		if len(weights) == 0 {
			s.targets = nil
		} else {
			eq, err := ctx.Equity()
			if err != nil {
				return nil, err
			}
			s.targets = make(map[string]int64, len(cmpMultiAssets)+1)
			for _, sym := range cmpSortedSymbols() {
				s.targets[sym] = 0
				px, ok := s.hist.lastClose(sym)
				if !ok || weights[sym] == 0 {
					continue
				}
				val, _ := fixed.MulDivFloor(eq.Ticks(), weights[sym], fixed.BpsDenom)
				unitCost, _ := fixed.MulDivCeil(px.Ticks(), fixed.BpsDenom+150, fixed.BpsDenom)
				s.targets[sym] = val / unitCost
			}
		}
	}
	return s.orders(ctx), nil
}

func (s *cmpMonthlyETFStrat) orders(ctx *engine.CausalContext) []execution.OrderRequest {
	if len(s.targets) == 0 {
		return nil
	}
	symbols := cmpSortedSymbols()
	for _, sym := range symbols {
		if ctx.HasPendingOrder(sym) {
			return nil
		}
	}
	var orders []execution.OrderRequest
	sells := 0
	remCash := ctx.Cash().Ticks()
	dtStr := strconv.FormatInt(int64(ctx.DecisionTime().Micros()), 10)
	for _, sym := range symbols {
		bar, ok := ctx.LatestBar(sym)
		if !ok || bar.Date != ctx.Date() || !bar.VerifiedRaw || bar.IsHalted || bar.IsDelisted || bar.Volume.IsZero() || bar.RawClose.Ticks() <= 0 {
			continue
		}
		target := s.targets[sym]
		cur := ctx.PositionQty(sym).WholeInt()
		if target < cur {
			q, _ := fixed.QtyFromInt(cur - target)
			orders = slices.Insert(orders, sells, execution.OrderRequest{
				ClientOrderID: "reb-sell:" + sym + ":" + dtStr,
				Symbol:        sym,
				Market:        instrument.MarketKRXETF,
				Side:          ledger.SideSell,
				Type:          execution.OrderMarket,
				TIF:           execution.TIFMOC,
				Qty:           q,
				Date:          ctx.Date(),
				ReduceOnly:    true,
			})
			sells++
		} else if target > cur {
			unitCost, _ := fixed.MulDivCeil(bar.RawClose.Ticks(), fixed.BpsDenom+150, fixed.BpsDenom)
			want := min(target-cur, remCash/unitCost)
			if want <= 0 {
				continue
			}
			q, _ := fixed.QtyFromInt(want)
			reserved, _ := fixed.CheckedMul(want, unitCost)
			remCash -= reserved
			orders = append(orders, execution.OrderRequest{
				ClientOrderID: "reb-buy:" + sym + ":" + dtStr,
				Symbol:        sym,
				Market:        instrument.MarketKRXETF,
				Side:          ledger.SideBuy,
				Type:          execution.OrderMarket,
				TIF:           execution.TIFMOC,
				Qty:           q,
				ExpectedPrice: bar.RawClose,
				Date:          ctx.Date(),
			})
		}
	}
	return orders
}

func TestKRXETFCampaignReconciliation(t *testing.T) {
	streamPath := filepath.Join(courtRepoRoot, "data", "campaign_20261222", "etf_multi_2013_2024.jsonl")
	if _, err := os.Stat(streamPath); errors.Is(err, os.ErrNotExist) {
		t.Skipf("skipping KRX ETF campaign reconciliation: %s absent", streamPath)
	}
	stream := loadCampaignETFStream(t, streamPath)
	initCash, _ := fixed.CashFromInt(100_000_000)

	type refMetrics struct {
		btFinalEq float64
		btRawSR   float64
		btMDD     float64
		ntFinalEq float64
		ntRawSR   float64
		ntMDD     float64
		oldRej    int
	}
	cases := []struct {
		key  string
		name string
		rule cmpRuleFn
		ref  refMetrics
	}{
		{
			key: "etf_equal_weight", name: "kr_etf_equal_weight_v1", rule: cmpEqualWeightRule,
			ref: refMetrics{btFinalEq: 208683102.765, btRawSR: 0.864750, btMDD: 0.187607, ntFinalEq: 208161612, ntRawSR: 0.863291, ntMDD: 0.187001, oldRej: 53},
		},
		{
			key: "etf_risk_parity_v2", name: "kr_etf_risk_parity_v2", rule: cmpRiskParityRule,
			ref: refMetrics{btFinalEq: 149989197.339, btRawSR: 1.284566, btMDD: 0.070301, ntFinalEq: 149395964, ntRawSR: 1.357259, ntMDD: 0.071066, oldRej: 157},
		},
		{
			key: "etf_tsmom_12_1", name: "kr_etf_tsmom_12_1_v1", rule: cmpMomentumRule(12),
			ref: refMetrics{btFinalEq: 159085232.711, btRawSR: 0.783300, btMDD: 0.146848, ntFinalEq: 159019369, ntRawSR: 0.794127, ntMDD: 0.149467, oldRej: 229},
		},
		{
			key: "etf_trend_10m", name: "kr_etf_trend_10m_v1", rule: cmpTrend10MRule,
			ref: refMetrics{btFinalEq: 174691568.212, btRawSR: 0.986349, btMDD: 0.074224, ntFinalEq: 173478328, ntRawSR: 0.999488, ntMDD: 0.074738, oldRej: 290},
		},
		{
			key: "etf_relative_strength", name: "kr_etf_relative_strength_v1", rule: cmpMomentumRule(3),
			ref: refMetrics{btFinalEq: 234929660.476, btRawSR: 0.616923, btMDD: 0.267229, ntFinalEq: 227074281, ntRawSR: 0.600384, ntMDD: 0.277108, oldRej: 440},
		},
	}

	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			factory := func() engine.Strategy {
				return &cmpMonthlyETFStrat{
					name: tc.name,
					rule: tc.rule,
					hist: cmpTRHistory{series: make(map[string][]cmpDatedClose)},
				}
			}
			cfg := engine.RunConfig{
				Mode:                execution.ModeBacktest,
				InitialCash:         initCash,
				Costs:               instrument.DefaultKRXSchedule(instrument.MarketKRXETF),
				LiquidityPolicy:     instrument.LiquidityETFLP,
				IdleCashRateBps:     fixed.NewBps(300),
				FillDelayBars:       1,
				MaxParticipationBps: fixed.NewBps(1000),
				HoldoutStart:        timeline.MakeDate(2025, time.January, 1),
			}
			capCfg := cfg
			capCfg.LiquidityPolicy = instrument.LiquidityVolumeCap
			vCap, err := Judge(TrialRequest{
				HypothesisID:    "H_CAP_" + tc.key,
				PreregSHA256:    "a9f5333eb487f6adbed92443e8affd55c1fa9aacddaff26808205ac97d2cbac9",
				Stream:          stream,
				StrategyFactory: factory,
				Config:          capCfg,
				Track:           TrackBetaAudit,
			})
			if err != nil {
				t.Fatalf("VolumeCap Judge failed: %v", err)
			}
			t.Logf("%s [VolumeCap]: final_eq=%.2f rej=%d", tc.key, float64(vCap.FinalEquityTicks)/float64(fixed.Scale), vCap.AuditMetrics.RejectedCount)

			v, err := Judge(TrialRequest{
				HypothesisID:    "H_CMP_" + tc.key,
				PreregSHA256:    "a9f5333eb487f6adbed92443e8affd55c1fa9aacddaff26808205ac97d2cbac9",
				Stream:          stream,
				StrategyFactory: factory,
				Config:          cfg,
				Track:           TrackBetaAudit,
				BenchmarkSymbol: "069500",
			})
			if err != nil {
				t.Fatalf("Judge failed: %v", err)
			}
			if v.Status != StatusAuditPass {
				t.Fatalf("expected StatusAuditPass under LiquidityETFLP + TrackBetaAudit:\n%s", FormatVerdict(v))
			}
			if v.AuditMetrics == nil {
				t.Fatalf("missing AuditMetrics")
			}
			am := v.AuditMetrics
			finalEqKRW := float64(v.FinalEquityTicks) / float64(fixed.Scale)
			btRelErr := math.Abs(finalEqKRW-tc.ref.btFinalEq) / tc.ref.btFinalEq
			btSRDiff := math.Abs(am.RawAnnualSharpe - tc.ref.btRawSR)
			btMDDDiff := math.Abs(am.MaxDrawdown - tc.ref.btMDD)
			ntRelErr := math.Abs(finalEqKRW-tc.ref.ntFinalEq) / tc.ref.ntFinalEq
			ntSRDiff := math.Abs(am.RawAnnualSharpe - tc.ref.ntRawSR)
			ntMDDDiff := math.Abs(am.MaxDrawdown - tc.ref.ntMDD)

			t.Logf("%s: final_eq=%.2f (bt=%.2f rel=%.4f%%, nt=%.2f rel=%.4f%%) raw_sr=%.4f (bt=%.4f, nt=%.4f) ex_sr=%.4f cagr=%.4f vol=%.4f mdd=%.4f (bt=%.4f, nt=%.4f) rej=%d (old_cap=%d) bench_069500(cagr=%.4f sr=%.4f te=%.4f ir=%.4f beta=%.4f)",
				tc.key, finalEqKRW, tc.ref.btFinalEq, btRelErr*100, tc.ref.ntFinalEq, ntRelErr*100,
				am.RawAnnualSharpe, tc.ref.btRawSR, tc.ref.ntRawSR,
				am.ExcessAnnualSharpe, am.CAGR, am.AnnualVol, am.MaxDrawdown, tc.ref.btMDD, tc.ref.ntMDD,
				am.RejectedCount, tc.ref.oldRej,
				am.BenchmarkCAGR, am.BenchmarkSharpe, am.TrackingError, am.InformationRatio, am.Beta,
			)

			capRej := 0
			for _, r := range v.devRun.RejectedOrders {
				if r.Reason == "participation_cap_exceeded" || r.Reason == "partial_fill_participation_cap" {
					capRej++
				} else if r.Reason != "halted" && r.Reason != ledger.ErrInsufficientCash.Error() {
					t.Fatalf("%s unexpected rejection reason: date=%s sym=%s reason=%q", tc.key, r.Date.ISO(), r.Symbol, r.Reason)
				}
			}
			if capRej != 0 {
				t.Fatalf("%s under LiquidityETFLP: participation cap rejections = %d, want 0 (total rej=%d vs VolumeCap=%d)", tc.key, capRej, am.RejectedCount, vCap.AuditMetrics.RejectedCount)
			}
			if am.RejectedCount >= vCap.AuditMetrics.RejectedCount {
				t.Fatalf("%s under LiquidityETFLP: total rejected=%d not reduced below VolumeCap=%d", tc.key, am.RejectedCount, vCap.AuditMetrics.RejectedCount)
			}
			if min(btRelErr, ntRelErr) > 0.02 {
				t.Fatalf("%s final_eq=%.2f diverges > 2.0%% from both bt=%.2f (%.2f%%) and nt=%.2f (%.2f%%)",
					tc.key, finalEqKRW, tc.ref.btFinalEq, btRelErr*100, tc.ref.ntFinalEq, ntRelErr*100)
			}
			if min(btSRDiff, ntSRDiff) > 0.03 {
				t.Fatalf("%s raw_sr=%.4f diverges > 0.03 from both bt=%.4f and nt=%.4f", tc.key, am.RawAnnualSharpe, tc.ref.btRawSR, tc.ref.ntRawSR)
			}
			if min(btMDDDiff, ntMDDDiff) > 0.025 {
				t.Fatalf("%s mdd=%.4f diverges > 0.025 from both bt=%.4f and nt=%.4f", tc.key, am.MaxDrawdown, tc.ref.btMDD, tc.ref.ntMDD)
			}
		})
	}
}
