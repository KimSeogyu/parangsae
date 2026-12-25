package court

import (
	"fmt"
	"sort"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/eval"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func judgeAccountingAndFills(track string, res runtime.RunResult) forward.PropositionSummary {
	prop := forward.PropositionSummary{ID: "P2"}
	if summary, ce, failed := checkCoreAccounting(track, res); failed {
		prop.Summary = summary
		prop.Counterexample = ce
		return prop
	}
	if summary, ce, failed := checkTerminalVerifiedMarks(res); failed {
		prop.Summary = summary
		prop.Counterexample = ce
		return prop
	}
	prop.Passed = true
	suffix := ""
	if track == TrackBetaAudit && !res.AllFillsVerifiedRaw {
		suffix = " (beta_audit: unverified adjusted bars permitted)"
	}
	prop.Summary = fmt.Sprintf("0-ULP conservation & fresh marks across %d fills (%d rejected)%s",
		res.FillCount, res.RejectedCount, suffix)
	return prop
}

func checkCoreAccounting(track string, res runtime.RunResult) (string, string, bool) {
	if !res.ConservationOK || res.ConservationErr != "" {
		return "ledger conservation violated", res.ConservationErr, true
	}
	if len(res.BankruptRealms) > 0 || res.LiquidationCount > 0 {
		realms := make([]string, len(res.BankruptRealms))
		for i, r := range res.BankruptRealms {
			realms[i] = r.String()
		}
		return "liquidation or realm bankruptcy triggered", fmt.Sprintf("liquidations=%d bankrupt_realms=%s",
			res.LiquidationCount, strings.Join(realms, ",")), true
	}
	if track == TrackAlpha && !res.AllFillsVerifiedRaw {
		return "unverified raw price used in fill", "AllFillsVerifiedRaw is false", true
	}
	return "", "", false
}

func checkTerminalVerifiedMarks(res runtime.RunResult) (string, string, bool) {
	for _, tpm := range res.TerminalOpenPositions {
		if tpm.ZeroBasisEntitlement {
			continue
		}
		if !tpm.VerifiedRaw {
			return "unverified terminal mark on open position",
				fmt.Sprintf("symbol=%s qty=%s lacks verified raw mark", tpm.InstrumentID.String(), tpm.Qty.String()), true
		}
	}
	return "", "", false
}

func formatReceiptMetrics(res runtime.RunResult, dsr eval.DSRResult, initRep fixed.Int128) (forward.ReceiptMetrics, error) {
	finalEq, rfEnd, netExcess := equitySummaryFromResult(res, initRep)
	mdd := 0.0
	if len(res.EquityCurve) > 0 {
		eqF := make([]float64, len(res.EquityCurve))
		for i, pt := range res.EquityCurve {
			eqF[i] = int128ToFloat(pt.Equity)
		}
		var err error
		if mdd, err = eval.MaxDrawdown(eqF); err != nil {
			return forward.ReceiptMetrics{}, err
		}
	}
	winRate := 0.0
	if res.TradeCount > 0 {
		winRate = float64(res.WinningTradeCount) / float64(res.TradeCount)
	}
	pnlHHI := computeNonFXPnLHHI(res.UnderlyingPnL)
	vals := [5]float64{dsr.AnnualSharpe, dsr.DSR, mdd, winRate, pnlHHI}
	var strs [5]string
	for i, f := range vals {
		s, err := eval.FormatStatFloat(f)
		if err != nil {
			return forward.ReceiptMetrics{}, err
		}
		strs[i] = s
	}
	return forward.ReceiptMetrics{
		FinalEquity: finalEq.String(),
		NetExcess:   netExcess.String(),
		RFEnd:       rfEnd.String(),
		Sharpe:      strs[0],
		DSR:         strs[1],
		MaxDrawdown: strs[2],
		WinRate:     strs[3],
		PnLHHI:      strs[4],
		TradeCount:  res.TradeCount,
		FillCount:   res.FillCount,
	}, nil
}

func computeNonFXPnLHHI(byCode map[string]runtime.UnderlyingPnL) float64 {
	codes := make([]string, 0, len(byCode))
	for c := range byCode {
		if !strings.HasPrefix(c, "FX:") {
			codes = append(codes, c)
		}
	}
	sort.Strings(codes)
	posWeights := make([]float64, 0, len(codes))
	for _, c := range codes {
		u := byCode[c]
		ex, err := sumFour(u.RealizedNetPnL, u.FundingAndDiv, u.EndOpenMTMPnL, u.NetCashFlowRFInt)
		if err != nil || ex.Sign() <= 0 {
			continue
		}
		posWeights = append(posWeights, int128ToFloat(ex))
	}
	return eval.HHI(posWeights)
}

type fxCaptureIterator struct {
	inner     forward.FactIterator
	interner  spec.InstrumentInterner
	cal       spec.Calendar
	interval  spec.ReturnInterval
	firstBkt  int64
	hasBkt    bool
	fxRates   map[string]fixed.Int128
	spotMarks map[string]fixed.Int128
}

func newFXCaptureIterator(inner forward.FactIterator, interner spec.InstrumentInterner, cal spec.Calendar, interval spec.ReturnInterval) *fxCaptureIterator {
	return &fxCaptureIterator{
		inner: inner, interner: interner, cal: cal, interval: interval,
		fxRates: make(map[string]fixed.Int128), spotMarks: make(map[string]fixed.Int128),
	}
}

func (c *fxCaptureIterator) Next() (timeline.Fact, bool) {
	f, ok := c.inner.Next()
	if !ok {
		return timeline.Fact{}, false
	}
	bkt := curveBucketKey(f.TS.SourceAvailable, c.interval, c.cal)
	if !c.hasBkt {
		c.firstBkt = bkt
		c.hasBkt = true
	}
	if bkt == c.firstBkt && c.interner != nil {
		if id, ok := c.interner.InstrumentByKey(f.InstrumentKey); ok {
			c.captureRate(f, id)
		}
	}
	return f, true
}

func (c *fxCaptureIterator) captureRate(f timeline.Fact, id spec.InstrumentID) {
	if f.Kind == timeline.FactFXRate {
		rate, ok := f.FXRate()
		if !ok || rate.Sign() <= 0 {
			return
		}
		pair := id.NativeSymbol
		if !strings.ContainsRune(pair, '/') && len(pair) == 6 {
			pair = pair[:3] + "/" + pair[3:]
		}
		if _, seen := c.fxRates[pair]; !seen {
			c.fxRates[pair] = rate
		}
		return
	}
	c.captureBNBSpot(f, id)
}

func (c *fxCaptureIterator) captureBNBSpot(f timeline.Fact, id spec.InstrumentID) {
	if id.VenueID != spec.VenueIDBinance || id.MarketType != spec.MarketSpot || !strings.HasPrefix(id.NativeSymbol, "BNB") {
		return
	}
	px := spotPriceOf(f)
	if px.Sign() <= 0 {
		return
	}
	if _, seen := c.spotMarks[id.NativeSymbol]; !seen {
		c.spotMarks[id.NativeSymbol] = px
	}
}

func spotPriceOf(f timeline.Fact) fixed.Int128 {
	switch f.Kind {
	case timeline.FactBar:
		if b, ok := f.Bar(); ok {
			return b.Close
		}
	case timeline.FactTradeTick:
		if tt, ok := f.TradeTick(); ok {
			return tt.Price
		}
	case timeline.FactQuoteL1:
		if q, ok := f.QuoteL1(); ok && q.BidPrice.Sign() > 0 && q.AskPrice.Sign() > 0 {
			sum, _ := q.BidPrice.Add(q.AskPrice)
			mid, _ := sum.MulDivFloor(fixed.Int128FromRaw(1), fixed.Int128FromRaw(2))
			return mid
		}
	}
	return fixed.Int128{}
}

func (c *fxCaptureIterator) capturedRates() fxRatesBundle {
	return fxRatesBundle{fx: c.fxRates, spot: c.spotMarks}
}

func (c *fxCaptureIterator) Err() error   { return c.inner.Err() }
func (c *fxCaptureIterator) Close() error { return c.inner.Close() }

type fxRatesBundle struct {
	fx   map[string]fixed.Int128
	spot map[string]fixed.Int128
}

func lookupFXConversion(from, to spec.AssetID, b fxRatesBundle) (fixed.Int128, bool) {
	if from == to {
		return fixed.ScaleInt128, true
	}
	if r, ok := b.fx[string(from)+"/"+string(to)]; ok && r.Sign() > 0 {
		return r, true
	}
	if inv, ok := b.fx[string(to)+"/"+string(from)]; ok && inv.Sign() > 0 {
		r, err := fixed.ScaleInt128.MulDivFloor(fixed.ScaleInt128, inv)
		return r, err == nil && r.Sign() > 0
	}
	if from == spec.AssetBNB {
		return lookupBNBSpotConversion(to, b)
	}
	return fixed.Int128{}, false
}

func lookupBNBSpotConversion(to spec.AssetID, b fxRatesBundle) (fixed.Int128, bool) {
	for _, q := range []spec.AssetID{spec.AssetUSDT, spec.AssetUSDC, spec.AssetUSD} {
		px, ok := b.spot["BNB"+string(q)]
		if !ok || px.Sign() <= 0 {
			continue
		}
		if qToRep, ok2 := lookupFXConversion(q, to, b); ok2 {
			r, err := px.MulDivFloor(qToRep, fixed.ScaleInt128)
			return r, err == nil && r.Sign() > 0
		}
	}
	return fixed.Int128{}, false
}

func computeInitialCapitalReporting(req TrialRequest, rates fxRatesBundle) (fixed.Int128, error) {
	var total fixed.Int128
	for _, assets := range req.InitialCapital {
		for asset, amt := range assets {
			if amt.IsZero() {
				continue
			}
			rate, ok := lookupFXConversion(asset, req.ReportingCurrency, rates)
			if !ok {
				return fixed.Int128{}, fmt.Errorf("%w: %s -> %s", ErrMissingFXRate, asset, req.ReportingCurrency)
			}
			conv, err := amt.MulDivFloor(rate, fixed.ScaleInt128)
			if err != nil {
				return fixed.Int128{}, err
			}
			total, err = total.Add(conv)
			if err != nil {
				return fixed.Int128{}, err
			}
		}
	}
	return total, nil
}
