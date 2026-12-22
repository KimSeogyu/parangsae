package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"parangsae/internal/broker/kis"
	"parangsae/internal/instrument"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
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

func isFilingCoveredByVerifiedBars(bars []pit.MarketBar, delistAvailUs timeline.UtcMicros, filingDate timeline.Date, filingAvail timeline.AvailableTs) bool {
	hasAnyVerified := false
	for _, b := range bars {
		if b.VerifiedRaw && !b.IsDelisted && !b.IsHalted {
			hasAnyVerified = true
			break
		}
	}
	if !hasAnyVerified {
		return false
	}
	availUs := filingAvail.Micros()
	if availUs <= 0 {
		availUs = filingDate.KSTMarketOpenMicros() + eod1800OffsetMicros
	}
	needNextDay := availUs >= filingDate.KSTMarketCloseMicros()
	for _, b := range bars {
		if !b.VerifiedRaw || b.IsDelisted || b.IsHalted {
			continue
		}
		if b.Date.KSTMarketCloseMicros() > availUs && (!needNextDay || b.Date.After(filingDate)) {
			return true
		}
	}
	return delistAvailUs > availUs
}

func (cs *collectState) resolveSymbolDelistInfo(ctx context.Context, sym string, windowFinal timeline.Date, windowNearLive bool) DelistInfo {
	kisBars, krxBars, fcBars := cs.kisBarsBySym[sym], cs.krxRawBarsBySym[sym], cs.fchartBarsBySym[sym]
	tLast := lastActiveSymbolDate(kisBars, krxBars, fcBars)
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

func (cs *collectState) enforceSurvivorshipGate(reconciled map[string][]pit.MarketBar, delistAvail map[string]timeline.UtcMicros) error {
	if cs.opt.allowMissingDelisted {
		return nil
	}
	var missing []string
	for _, ld := range cs.linkedDocs {
		if _, ok := matchEventDisclosureFamily(ld.Item.ReportNm); !ok {
			continue
		}
		sym := ld.Item.StockCode
		fdt, err := parseFilingDate(ld.Item)
		if err != nil {
			return collectExitError{code: 1, err: err}
		}
		if !isFilingCoveredByVerifiedBars(reconciled[sym], delistAvail[sym], fdt, ld.AvailableTs) {
			missing = append(missing, fmt.Sprintf("%s(corp_code=%s,corp_name=%s,rcept_no=%s,rcept_dt=%s)",
				sym, cs.corpCodeBySym[sym], cs.corpNameBySym[sym], ld.Item.RceptNo, fdt.Compact()))
		}
	}
	if len(missing) > 0 {
		err := fmt.Errorf("%w: %s", ErrSurvivorshipGap, strings.Join(missing, ", "))
		cs.logger.Error("survivorship gate blocked stream output", "err", err)
		return collectExitError{code: 1, err: err}
	}
	return nil
}

func (cs *collectState) appendDisclosureStreamRecords(out []StreamRecord, reconciled map[string][]pit.MarketBar, delistAvail map[string]timeline.UtcMicros) ([]StreamRecord, error) {
	for _, ld := range cs.linkedDocs {
		fam, ok := matchEventDisclosureFamily(ld.Item.ReportNm)
		if !ok {
			continue
		}
		sym := ld.Item.StockCode
		fdt, err := parseFilingDate(ld.Item)
		if err != nil {
			return nil, collectExitError{code: 1, err: err}
		}
		if cs.opt.allowMissingDelisted && !isFilingCoveredByVerifiedBars(reconciled[sym], delistAvail[sym], fdt, ld.AvailableTs) {
			continue
		}
		mktStr, err := FormatMarket(cs.resolvedMarket[sym])
		if err != nil {
			return nil, collectExitError{code: 1, err: err}
		}
		out = append(out, StreamRecord{
			Kind: "disclosure", Date: fdt, EventTs: ld.EventTs, AvailableTs: ld.AvailableTs,
			ReceivedTs: timeline.NewReceivedTs(ld.AvailableTs.Micros()), Symbol: sym, Market: mktStr,
			Disclosure: &StreamDisclosure{
				Family: fam, RceptNo: ld.Item.RceptNo, Supersedes: ld.Supersedes,
				CorpCode: ld.Item.CorpCode, CorpName: ld.Item.CorpName,
				ReportName: ld.Item.ReportNm, PlainText: ld.PlainText, TimeSource: ld.TimeSource,
			},
		})
	}
	return out, nil
}

func (cs *collectState) writeCollectStream(ctx context.Context) error {
	windowFinal := instrument.PrevOrSameKRXTradingDay(cs.endDate)
	todayKST := timeline.DateFromKSTMicros(timeline.UtcMicros(time.Now().UTC().UnixMicro()))
	acc := &streamCollectAcc{
		windowFinal:    windowFinal,
		windowNearLive: todayKST.DaysSince(windowFinal) <= 10,
		reconciled:     make(map[string][]pit.MarketBar, len(cs.targetSyms)),
		delistAvail:    make(map[string]timeline.UtcMicros, len(cs.targetSyms)),
	}
	for _, sym := range cs.targetSyms {
		if err := cs.appendSymbolRecords(ctx, sym, acc); err != nil {
			return err
		}
	}
	if err := cs.enforceSurvivorshipGate(acc.reconciled, acc.delistAvail); err != nil {
		return err
	}
	allRecords, err := cs.appendDisclosureStreamRecords(acc.records, acc.reconciled, acc.delistAvail)
	if err != nil {
		return err
	}
	for _, sr := range cs.importedSeries {
		allRecords = append(allRecords, StreamRecord{
			Kind: "series", Date: sr.Date, EventTs: timeline.NewEventTs(sr.Date.KSTDayStartMicros()),
			AvailableTs: sr.AvailableTs, ReceivedTs: timeline.NewReceivedTs(sr.AvailableTs.Micros()),
			Symbol: sr.Symbol, Series: &StreamSeries{
				Series: sr.Series, Unit: sr.Unit, Value: sr.Value, ScaleExp: sr.ScaleExp, RevisionID: sr.RevisionID,
			},
		})
	}
	if err := WriteStreamJSONL(cs.opt.streamOut, allRecords); err != nil {
		cs.logger.Error("write stream jsonl failed", "path", cs.opt.streamOut, "err", err)
		return collectExitError{code: 1, err: err}
	}
	cs.logger.Info("canonical stream jsonl written", "path", cs.opt.streamOut, "records", len(allRecords))
	return nil
}
