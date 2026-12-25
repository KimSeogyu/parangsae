package runtime

import (
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (acc *runAcc) applyRealmSettlement(r spec.Realm, ts int64) error {
	var due []ledger.PendingSettlement
	if snap, sErr := acc.st.accounts[r].Snapshot(); sErr == nil && len(snap.PendingSettlements) > 0 {
		for _, p := range snap.PendingSettlements {
			if p.MaturityAvailUs <= ts && p.RemainingAmount.Sign() > 0 {
				due = append(due, p)
			}
		}
	}
	entries, err := acc.st.accounts[r].ApplySettlement(ledger.SettlementRequest{AvailUs: ts})
	if err != nil {
		return err
	}
	acc.ingestStepOutput(ts, timeline.Fact{}, StepOutput{Journal: entries})
	acc.ep.recordDueSettlements(r, ts, due, entries)
	return nil
}

func (e *episodeTracker) recordJournal(je ledger.JournalEntry) {
	switch je.Kind {
	case "bootstrap", "external_cashflow", "interest", "insurance_clearance", "settlement":
		return
	case "fx":
		e.recordFXEntry(je)
		return
	}
	id := resolveEntryInstrument(je)
	if id.IsZero() {
		return
	}
	board, _ := e.st.cfg.Interner.BoardFor(id)
	inst, err := e.st.cfg.Registry.Instrument(id, board)
	if err != nil || inst.UnderlyingCode == "" {
		return
	}
	e.recordInstEntry(je, inst)
}

func (e *episodeTracker) recordFXEntry(je ledger.JournalEntry) {
	bucket := fxBucketName(je.Lines)
	if bucket == "" {
		return
	}
	u := e.ensureCode(bucket)
	w := newEpWindow()
	epIdx := len(u.episodes)
	u.episodes = append(u.episodes, w)
	u.lastEp = epIdx
	for _, ln := range je.Lines {
		a := ln.Key.AssetID
		switch ln.Key.Bucket {
		case ledger.BucketFXTranslation, ledger.BucketFeeExpense:
			d, _ := ln.Credit.Sub(ln.Debit)
			addAssetAmt(u.realized, a, d)
			addAssetAmt(w.realizedNet, a, d)
		case ledger.BucketSettledCash:
			d, _ := ln.Debit.Sub(ln.Credit)
			if !d.IsZero() {
				cf := cashFlowRecord{availUs: je.AvailUs, realm: ln.Key.Realm, asset: a, delta: d}
				u.cashFlows = append(u.cashFlows, cf)
				w.cashFlows = append(w.cashFlows, cf)
			}
		}
	}
}

func fxBucketName(lines []ledger.PostingLine) string {
	var a1, a2 spec.AssetID
	for _, ln := range lines {
		if ln.Key.Bucket != ledger.BucketFXTranslation {
			continue
		}
		if a1 == "" {
			a1 = ln.Key.AssetID
		} else if ln.Key.AssetID != a1 {
			a2 = ln.Key.AssetID
			break
		}
	}
	if a1 == "" || a2 == "" {
		return ""
	}
	if a1 > a2 {
		a1, a2 = a2, a1
	}
	return "FX:" + string(a1) + "/" + string(a2)
}

func (e *episodeTracker) finalize(acc *runAcc) {
	rep := acc.reportingCurrency()
	for _, r := range e.st.realms {
		e.finalizeRealmMTM(acc, r)
	}
	for code, u := range e.byCode {
		res := UnderlyingPnL{
			UnderlyingCode:   code,
			RealizedNetPnL:   e.convertNativeMap(u.realized, rep),
			FundingAndDiv:    e.convertNativeMap(u.fundingDiv, rep),
			EndOpenMTMPnL:    e.convertNativeMap(u.openMTM, rep),
			NetCashFlowRFInt: e.computeRFIntRep(u.cashFlows, acc.res.RunEndAvailUs, rep),
		}
		res.MaxEpisodePnL, res.MaxEpisodeNetCashFlowRFInt = e.maxEpisodeMetrics(u.episodes, acc.res.RunEndAvailUs, rep)
		acc.res.UnderlyingPnL[code] = res
	}
}

func (e *episodeTracker) finalizeRealmMTM(acc *runAcc, r spec.Realm) {
	for _, id := range e.st.View().HeldInstruments(r) {
		pos := e.st.View().Position(r, id)
		board, _ := e.st.cfg.Interner.BoardFor(id)
		inst, err := e.st.cfg.Registry.Instrument(id, board)
		listing, lErr := e.st.listingAt(id, acc.res.RunEndAvailUs)
		if err != nil || lErr != nil || pos.Unrealized.IsZero() {
			continue
		}
		asset := listing.QuoteAsset
		if id.MarketType == spec.MarketPerp && listing.MarginAsset != "" {
			asset = listing.MarginAsset
		}
		u := e.ensureCode(inst.UnderlyingCode)
		addAssetAmt(u.openMTM, asset, pos.Unrealized)
		if u.activeEp >= 0 && u.activeEp < len(u.episodes) {
			addAssetAmt(u.episodes[u.activeEp].openMTM, asset, pos.Unrealized)
		}
	}
}

func (e *episodeTracker) convertNativeMap(m map[spec.AssetID]fixed.Int128, rep spec.AssetID) fixed.Int128 {
	var total fixed.Int128
	for asset, amt := range m {
		if amt.IsZero() {
			continue
		}
		conv, _ := amt.MulDivFloor(resolveReportingRate(e.st, asset, rep), fixed.ScaleInt128)
		total, _ = total.Add(conv)
	}
	return total
}

func (e *episodeTracker) computeRFIntRep(flows []cashFlowRecord, endUs int64, rep spec.AssetID) fixed.Int128 {
	if len(flows) == 0 || endUs <= 0 {
		return fixed.Int128{}
	}
	byAsset := make(map[spec.AssetID]fixed.Int128)
	for _, cf := range flows {
		if intr := e.singleFlowRFInt(cf, endUs); !intr.IsZero() {
			addAssetAmt(byAsset, cf.asset, intr)
		}
	}
	return e.convertNativeMap(byAsset, rep)
}

func (e *episodeTracker) singleFlowRFInt(cf cashFlowRecord, endUs int64) fixed.Int128 {
	v, err := e.st.cfg.Registry.Venue(cf.realm.VenueID)
	if err != nil || cf.asset == spec.AssetBNB {
		return fixed.Int128{}
	}
	rateBps := v.RiskFreeRateBpsByCurrency[cf.asset]
	if rateBps.Int64() <= 0 {
		return fixed.Int128{}
	}
	cal, cErr := spec.CalendarByName(v.ExecutionCalendar)
	if cErr != nil {
		cal, _ = spec.CalendarByName("24x7")
	}
	days := cal.TradingDateAt(endUs).DaysSince(cal.TradingDateAt(cf.availUs))
	if days <= 0 {
		return fixed.Int128{}
	}
	absAmt, _ := cf.delta.Abs()
	intr, iErr := ledger.AccrueDailyCompoundFloor(absAmt, rateBps, days)
	if iErr != nil || intr.IsZero() {
		return fixed.Int128{}
	}
	if cf.delta.Sign() < 0 {
		intr, _ = intr.Neg()
	}
	return intr
}

func (e *episodeTracker) maxEpisodeMetrics(eps []*epWindow, endUs int64, rep spec.AssetID) (fixed.Int128, fixed.Int128) {
	if len(eps) == 0 {
		return fixed.Int128{}, fixed.Int128{}
	}
	var bestPnL, bestRF, bestTot fixed.Int128
	for i, w := range eps {
		pnL := e.convertNativeMap(w.realizedNet, rep)
		fd := e.convertNativeMap(w.fundingDiv, rep)
		mtm := e.convertNativeMap(w.openMTM, rep)
		epPnL, _ := pnL.Add(fd)
		epPnL, _ = epPnL.Add(mtm)
		epRF := e.computeRFIntRep(w.cashFlows, endUs, rep)
		tot, _ := epPnL.Add(epRF)
		if i == 0 || tot.Cmp(bestTot) > 0 {
			bestPnL, bestRF, bestTot = epPnL, epRF, tot
		}
	}
	return bestPnL, bestRF
}
