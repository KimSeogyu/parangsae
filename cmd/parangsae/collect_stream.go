package main

import (
	"context"
	"errors"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func lastActiveKISDualBarDate(bars []kis.DualDailyBar) timeline.Date {
	var last timeline.Date
	for _, db := range bars {
		b := db.Bar
		if !b.IsDelisted && !b.IsHalted && b.Date.After(last) {
			last = b.Date
		}
	}
	return last
}

func lastActiveBarDate(bars []pit.MarketBar) timeline.Date {
	var last timeline.Date
	for _, b := range bars {
		if !b.IsDelisted && !b.IsHalted && b.Date.After(last) {
			last = b.Date
		}
	}
	return last
}

func hasAnyBarAfterDate(kisBars []kis.DualDailyBar, krxBars, fcBars []pit.MarketBar, after timeline.Date) bool {
	if len(kisBars) > 0 {
		for _, db := range kisBars {
			if db.Bar.Date.After(after) {
				return true
			}
		}
		return false
	}
	src := krxBars
	if len(src) == 0 {
		src = fcBars
	}
	for _, b := range src {
		if b.Date.After(after) {
			return true
		}
	}
	return false
}

func (cs *collectState) symbolFinalSession(sym string, onOrAfter timeline.Date) timeline.Date {
	if cs.usesFChartTier(sym) {
		return lastFinalKRXSession(cs.endDate, cs.fchartRecBySym[sym].CollectedAtUs)
	}
	for _, span := range cs.requiredSpans(sym) {
		if !onOrAfter.After(span.To) {
			return instrument.PrevOrSameKRXTradingDay(span.To)
		}
	}
	return cs.lastFinalSession
}

func (cs *collectState) resolveSymbolDelistInfo(ctx context.Context, sym string, windowNearLive bool) DelistInfo {
	kisBars, krxBars, fcBars := cs.kisBarsBySym[sym], cs.krxRawBarsBySym[sym], cs.fchartBarsBySym[sym]
	tLast := lastActiveSymbolDate(kisBars, krxBars, fcBars)
	windowFinal := cs.symbolFinalSession(sym, tLast)
	entry, ok := cs.fileMarketMap[sym]
	delist := lookupDelistFromMap(entry, ok, delistDateWindow{endDate: cs.endDate, tLast: tLast, windowFinal: windowFinal})
	if delist.IsDelisted || !windowNearLive || tLast.IsZero() || !tLast.Before(windowFinal) {
		return delist
	}
	if hasAnyBarAfterDate(kisBars, krxBars, fcBars, tLast) {
		return delist
	}
	if cs.checkKISDelisted(ctx, sym) {
		delist.IsDelisted = true
	}
	return delist
}

func (cs *collectState) checkKISDelisted(ctx context.Context, sym string) bool {
	meta, hasMeta := cs.kisMetaBySym[sym]
	if !hasMeta && cs.opt.useKIS {
		kc, err := cs.getKISClient()
		if err != nil {
			cs.logger.Warn("kis client init failed for delist check", "symbol", sym, "err", err)
			return false
		}
		fetched, mErr := kc.FetchSymbolMeta(ctx, sym)
		if mErr != nil {
			cs.logger.Warn("kis symbol meta fetch failed", "symbol", sym, "err", mErr)
			return false
		}
		meta, hasMeta = fetched, true
		cs.kisMetaBySym[sym] = fetched
	}
	return hasMeta && meta.IsDelisted
}

func (cs *collectState) appendDisclosureStreamRecords(out []streamjsonl.Record) ([]streamjsonl.Record, error) {
	for _, ld := range cs.linkedDocs {
		fam, ok := streamjsonl.DisclosureFamily(ld.Item.ReportNm)
		if !ok {
			continue
		}
		sym := ld.Item.StockCode
		fdt, err := parseFilingDate(ld.Item)
		if err != nil {
			return nil, collectExitError{code: 1, err: err}
		}
		mktStr, err := FormatMarket(cs.resolvedMarket[sym])
		if err != nil {
			return nil, collectExitError{code: 1, err: err}
		}
		out = append(out, streamjsonl.Record{
			Kind: "disclosure", Date: fdt, EventTs: ld.EventTs, AvailableTs: ld.AvailableTs,
			ReceivedTs: timeline.NewReceivedTs(ld.AvailableTs.Micros()), Symbol: sym, Market: mktStr,
			Disclosure: &streamjsonl.Disclosure{
				Family: fam, RceptNo: ld.Item.RceptNo, Supersedes: ld.Supersedes,
				CorpCode: ld.Item.CorpCode, CorpName: ld.Item.CorpName,
				ReportName: ld.Item.ReportNm, PlainText: ld.PlainText, TimeSource: ld.TimeSource,
			},
		})
	}
	return out, nil
}

func (cs *collectState) reconcileTargets(ctx context.Context, acc *streamCollectAcc) error {
	var failed []error
	for _, sym := range cs.targetSyms {
		if err := cs.appendSymbolRecords(ctx, sym, acc); err != nil {
			failed = append(failed, err)
		}
	}
	if len(failed) == 0 {
		return nil
	}
	return collectExitError{code: 1, err: errors.Join(failed...)}
}

func (cs *collectState) writeCollectStream(ctx context.Context) error {
	todayKST := timeline.DateFromKSTMicros(cs.collectStartUs)
	acc := &streamCollectAcc{
		windowNearLive: todayKST.DaysSince(instrument.PrevOrSameKRXTradingDay(cs.endDate)) <= 10,
		reconciled:     make(map[string][]pit.MarketBar, len(cs.targetSyms)),
		delistAvail:    make(map[string]timeline.UtcMicros, len(cs.targetSyms)),
	}
	if err := cs.reconcileTargets(ctx, acc); err != nil {
		return err
	}
	if err := cs.enforceExplicitUniverse(acc.reconciled); err != nil {
		return err
	}
	if err := cs.enforceSurvivorshipGate(acc.reconciled, acc.delistAvail); err != nil {
		return err
	}
	if err := cs.enforceBarsReachWindowEnd(acc); err != nil {
		return err
	}
	allRecords, err := cs.appendDisclosureStreamRecords(acc.records)
	if err != nil {
		return err
	}
	for _, sr := range cs.importedSeries {
		allRecords = append(allRecords, streamjsonl.Record{
			Kind: "series", Date: sr.Date, EventTs: timeline.NewEventTs(sr.Date.KSTDayStartMicros()),
			AvailableTs: sr.AvailableTs, ReceivedTs: timeline.NewReceivedTs(sr.AvailableTs.Micros()),
			Symbol: sr.Symbol, Series: &streamjsonl.Series{
				Series: sr.Series, Unit: sr.Unit, Value: sr.Value, ScaleExp: sr.ScaleExp, RevisionID: sr.RevisionID,
			},
		})
	}
	if err := WriteStreamJSONL(cs.opt.streamOut, allRecords); err != nil {
		cs.logger.Error("write stream jsonl failed", "path", cs.opt.streamOut, "err", err)
		return collectExitError{code: 1, err: err}
	}
	if _, _, err := loadReportedStream(cs.opt.streamOut, cs.logger); err != nil {
		cs.logger.Error("written stream jsonl does not load", "path", cs.opt.streamOut, "err", err)
		return collectExitError{code: 1, err: err}
	}
	cs.logger.Info("canonical stream jsonl written", "path", cs.opt.streamOut, "records", len(allRecords))
	return nil
}
