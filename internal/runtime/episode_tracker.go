package runtime

import (
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (acc *runAcc) sampleEquityBucket(ts int64) {
	cal := acc.st.calendarFor(acc.st.cfg.DefaultRealm, spec.ListingSpec{})
	bucketKey := int64(cal.TradingDateAt(ts).Int())
	if acc.st.cfg.EvalReturnInterval == spec.ReturnInterval1H && cal.Is24x7() {
		bucketKey = ts / 3_600_000_000
	}
	rep := acc.reportingCurrency()
	var totalEq, totalRF fixed.Int128
	for _, r := range acc.st.realms {
		if eq, err := acc.st.accounts[r].AccountEquity(ts, rep, acc.st.markLookup, acc.st.fxLookup); err == nil {
			totalEq, _ = totalEq.Add(eq)
		}
		if rf, err := acc.accrueRealmRF(r, ts, rep); err == nil {
			totalRF, _ = totalRF.Add(rf)
		}
	}
	pt := timeline.EquityPoint{AvailUs: ts, Equity: totalEq, RFBenchmark: totalRF}
	if idx, ok := acc.eqBuckets[bucketKey]; ok {
		acc.res.EquityCurve[idx] = pt
		return
	}
	acc.eqBuckets[bucketKey] = len(acc.res.EquityCurve)
	acc.res.EquityCurve = append(acc.res.EquityCurve, pt)
}

func (acc *runAcc) accrueRealmRF(r spec.Realm, ts int64, rep spec.AssetID) (fixed.Int128, error) {
	v, err := acc.st.cfg.Registry.Venue(r.VenueID)
	if err != nil {
		return fixed.Int128{}, err
	}
	cal, err := spec.CalendarByName(v.ExecutionCalendar)
	if err != nil {
		return fixed.Int128{}, err
	}
	d := cal.TradingDateAt(ts)
	prevD := acc.rfLastDay[r]
	days := int64(0)
	if !prevD.IsZero() {
		days = d.DaysSince(prevD)
	}
	if prevD.IsZero() || days > 0 {
		acc.rfLastDay[r] = d
	}
	var sum fixed.Int128
	for asset, bal := range acc.rfCash[r] {
		if days > 0 && asset != spec.AssetBNB {
			if rateBps, ok := v.RiskFreeRateBpsByCurrency[asset]; ok && rateBps.Int64() > 0 {
				interest, _ := ledger.AccrueDailyCompoundFloor(bal, rateBps, days)
				bal, _ = bal.Add(interest)
				acc.rfCash[r][asset] = bal
			}
		}
		conv, _ := bal.MulDivFloor(resolveReportingRate(acc.st, asset, rep), fixed.ScaleInt128)
		sum, _ = sum.Add(conv)
	}
	return sum, nil
}

func (acc *runAcc) reportingCurrency() spec.AssetID {
	if acc.st.cfg.ReportingCurrency != "" {
		return acc.st.cfg.ReportingCurrency
	}
	if v, err := acc.st.cfg.Registry.Venue(acc.st.cfg.DefaultRealm.VenueID); err == nil {
		return v.AccountBaseCurrency
	}
	return spec.AssetKRW
}

type episodeTracker struct {
	st        *RuntimeState
	byCode    map[string]*epUnderlyingAcc
	unsettled map[realmAssetKey][]pendingEpRef
}

func (acc *runAcc) shouldStopCutoff(ts int64) bool {
	cut := acc.st.cfg.PrefixHashCutoffUs
	if cut <= 0 || ts <= cut {
		return false
	}
	if !acc.cutoffHit {
		acc.cutoffHit = true
		acc.res.PrefixRollingHash = acc.st.rollingHash
	}
	if acc.st.cfg.StopAfterExtraTimestamps <= 0 {
		return false
	}
	if ts != acc.lastExtraTS {
		acc.lastExtraTS = ts
		acc.extraTS++
	}
	return acc.extraTS > acc.st.cfg.StopAfterExtraTimestamps
}

func (acc *runAcc) finalize() RunResult {
	acc.res.PrefixCheckpoints = acc.cps.compact()
	acc.res.RollingHash = acc.st.rollingHash
	acc.res.LiquidationCount = acc.st.liquidationCount
	for r := range acc.st.bankruptRealms {
		acc.res.BankruptRealms = append(acc.res.BankruptRealms, r)
	}
	slices.SortFunc(acc.res.BankruptRealms, func(a, b spec.Realm) int { return strings.Compare(a.String(), b.String()) })
	acc.collectTerminalAndConservation()
	acc.ep.finalize(acc)
	return acc.res
}

func (acc *runAcc) anyRealmHalted() bool {
	for _, r := range acc.st.realms {
		if acc.st.IsHalted(r) {
			return true
		}
	}
	return false
}

func (acc *runAcc) ingestStepOutput(ts int64, f timeline.Fact, out StepOutput) {
	if len(out.Intents) > 0 || len(out.Journal) > 0 || out.Halted {
		acc.groupMutated = true
	}
	acc.res.SentOrderCount += len(out.Intents)
	acc.res.RejectedCount += len(out.Rejects)
	for _, r := range out.Rejects {
		acc.res.RejectReasonCounts[r.ReasonCode]++
	}
	if f.Kind == timeline.FactOrderFill {
		id, _ := acc.st.cfg.Interner.InstrumentByKey(f.InstrumentKey)
		if meta, ok := f.ControlMeta(); ok {
			acc.recordFillMetric(ts, id, meta.Qty, meta.Price)
		}
	}
	for _, je := range out.Journal {
		if f.Kind == 0 && je.Kind == "fill" {
			acc.recordSimFillMetric(ts, je.Correlation.InstrumentID, je.Correlation.ClientOrderID)
		}
		recordJournalEntry(acc, je)
	}
}

func (acc *runAcc) recordFillMetric(ts int64, id spec.InstrumentID, qty, px fixed.Int128) {
	acc.res.FillCount++
	if acc.res.FirstFillUs == 0 {
		acc.res.FirstFillUs = ts
	}
	if !id.IsZero() && !acc.verifiedBar[id] && acc.st.cfg.Mode == RunModeSimulatedBacktest {
		acc.res.AllFillsVerifiedRaw = false
	}
	acc.ep.recordFillNotional(acc, id, qty, px)
}

func (acc *runAcc) recordSimFillMetric(ts int64, id spec.InstrumentID, cid string) {
	wo, ok := acc.st.OrderIncludingTerminal(cid)
	delta := fixed.Int128{}
	if ok {
		delta, _ = wo.CumFillNotional.Sub(acc.seenNotional[cid])
		acc.seenNotional[cid] = wo.CumFillNotional
	}
	acc.res.FillCount++
	if acc.res.FirstFillUs == 0 {
		acc.res.FirstFillUs = ts
	}
	if !id.IsZero() && !acc.verifiedBar[id] && acc.st.cfg.Mode == RunModeSimulatedBacktest {
		acc.res.AllFillsVerifiedRaw = false
	}
	if delta.Sign() <= 0 || id.IsZero() {
		return
	}
	rate := fixed.ScaleInt128
	if listing, err := acc.st.listingAt(id, acc.res.RunEndAvailUs); err == nil {
		rate = resolveReportingRate(acc.st, listing.QuoteAsset, acc.reportingCurrency())
	}
	conv, _ := delta.MulDivFloor(rate, fixed.ScaleInt128)
	acc.res.TotalFillNotionalReporting, _ = acc.res.TotalFillNotionalReporting.Add(conv)
}

func (acc *runAcc) collectTerminalAndConservation() {
	for _, r := range acc.st.realms {
		acc.collectRealmTerminal(r)
	}
}

func (acc *runAcc) collectRealmTerminal(r spec.Realm) {
	gl := acc.st.accounts[r]
	snap, err := gl.Snapshot()
	if err != nil {
		acc.res.ConservationOK, acc.res.ConservationErr = false, err.Error()
		return
	}
	if err := gl.Restore(snap); err != nil {
		acc.res.ConservationOK, acc.res.ConservationErr = false, err.Error()
	}
	for _, id := range acc.st.View().HeldInstruments(r) {
		pos := acc.st.View().Position(r, id)
		if pos.NetQty.IsZero() {
			continue
		}
		mq, _ := acc.st.markLookup(id)
		lastUs := selectDirectionalMarkTs(mq, id.MarketType, pos.NetQty.Sign())
		tpm := TerminalPositionMark{Realm: r, InstrumentID: id, Qty: pos.NetQty, LastMarkAvailUs: lastUs, VerifiedRaw: acc.verifiedBar[id]}
		if esMap := snap.EntitlementSpecs[acc.st.cfg.DefaultSleeveID]; esMap != nil {
			if es, ok := esMap[id]; ok {
				umq, _ := acc.st.markLookup(es.UnderlyingInstrumentID)
				uTs := selectDirectionalMarkTs(umq, es.UnderlyingInstrumentID.MarketType, 1)
				tpm.UnderlyingInstrumentID, tpm.UnderlyingLastMarkAvailUs = es.UnderlyingInstrumentID, uTs
				tpm.GrantAvailUs, tpm.ZeroBasisEntitlement = es.GrantAvailUs, umq.Price.Cmp(es.SubscriptionPrice) <= 0
				if _, hasOwn := acc.verifiedBar[id]; !hasOwn || mq.TsUtcUs == 0 {
					tpm.VerifiedRaw = acc.verifiedBar[es.UnderlyingInstrumentID]
				}
			}
		}
		acc.res.TerminalOpenPositions = append(acc.res.TerminalOpenPositions, tpm)
	}
}

func (e *episodeTracker) recordFillNotional(acc *runAcc, id spec.InstrumentID, qty, px fixed.Int128) {
	if id.IsZero() || qty.IsZero() || px.IsZero() {
		return
	}
	notional, _ := qty.MulDivFloor(px, fixed.ScaleInt128)
	listing, err := e.st.listingAt(id, acc.res.RunEndAvailUs)
	if err != nil {
		acc.res.TotalFillNotionalReporting, _ = acc.res.TotalFillNotionalReporting.Add(notional)
		return
	}
	conv, _ := notional.MulDivFloor(resolveReportingRate(e.st, listing.QuoteAsset, acc.reportingCurrency()), fixed.ScaleInt128)
	acc.res.TotalFillNotionalReporting, _ = acc.res.TotalFillNotionalReporting.Add(conv)
}

func recordJournalEntry(acc *runAcc, je ledger.JournalEntry) {
	acc.ep.recordJournal(je)
	if je.Kind != "fill" {
		return
	}
	isClose, netPnL := false, fixed.Int128{}
	for _, ln := range je.Lines {
		switch ln.Key.Bucket {
		case ledger.BucketPositionCost, ledger.BucketPerpLongNotional:
			if ln.Credit.Sign() > 0 {
				isClose = true
			}
		case ledger.BucketShortLiability, ledger.BucketPerpShortNotional:
			if ln.Debit.Sign() > 0 {
				isClose = true
			}
		case ledger.BucketRealizedPnL:
			netPnL, _ = netPnL.Add(ln.Credit)
			netPnL, _ = netPnL.Sub(ln.Debit)
		case ledger.BucketFeeExpense, ledger.BucketTaxExpense:
			netPnL, _ = netPnL.Sub(ln.Debit)
			netPnL, _ = netPnL.Add(ln.Credit)
		}
	}
	if isClose {
		acc.res.TradeCount++
		if netPnL.Sign() > 0 {
			acc.res.WinningTradeCount++
		}
	}
}
