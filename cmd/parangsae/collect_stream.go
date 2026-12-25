package main

import (
	"context"
	"errors"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/codec"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/storage/parquet"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/kis"
)

func lastActiveKISDualBarDate(bars []kis.DualDailyBar) timeline.Date {
	var last timeline.Date
	for _, db := range bars {
		b := db.Bar
		if !isBarDelisted(b) && !isBarHalted(b) && b.Date.After(last) {
			last = b.Date
		}
	}
	return last
}

func lastActiveBarDate(bars []timeline.BarPayload) timeline.Date {
	var last timeline.Date
	for _, b := range bars {
		if !isBarDelisted(b) && !isBarHalted(b) && b.Date.After(last) {
			last = b.Date
		}
	}
	return last
}

func hasAnyBarAfterDate(kisBars []kis.DualDailyBar, krxBars, fcBars []timeline.BarPayload, after timeline.Date) bool {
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
	cal, _ := spec.CalendarByName("KRX")
	for _, span := range cs.requiredSpans(sym) {
		if !onOrAfter.After(span.To) {
			return cal.PrevOrSameTradingDay(span.To)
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

func (cs *collectState) buildDisclosureFacts(acc *streamCollectAcc) error {
	cal, err := spec.CalendarByName("KRX")
	if err != nil {
		return collectExitError{code: 1, err: err}
	}
	for _, ld := range cs.linkedDocs {
		if _, ok := codec.DisclosureFamily(ld.Item.ReportNm); !ok {
			continue
		}
		f, q, err := cs.convertOneDisclosure(ld, cal, acc)
		if err != nil {
			return collectExitError{code: 1, err: err}
		}
		acc.facts = append(acc.facts, f)
		if q != nil {
			acc.quarantined = append(acc.quarantined, *q)
		}
	}
	return nil
}

func (cs *collectState) convertOneDisclosure(ld opendart.RawDisclosure, cal spec.Calendar, acc *streamCollectAcc) (timeline.Fact, *forward.QuarantinedDisclosureMeta, error) {
	sym := ld.Item.StockCode
	board := cs.resolvedBoard[sym]
	key := acc.interner.Intern(krxBoardInstrumentID(board, sym), board)
	in := event.DisclosureInput{
		RceptNo: ld.Item.RceptNo, RceptDt: ld.Item.RceptDt, StockCode: sym,
		CorpName: ld.Item.CorpName, ReportName: ld.Item.ReportNm, PlainText: ld.PlainText,
	}
	parsed, err := codec.ParseDisclosure(in)
	if err != nil {
		return timeline.Fact{}, nil, err
	}
	parsed.Supersedes = ld.Supersedes
	if ld.AvailableTs > 0 {
		parsed.AvailableTs = ld.AvailableTs
	}
	if parsed.EventDate.IsZero() {
		if parsed.EventDate, err = parseFilingDate(ld.Item); err != nil {
			return timeline.Fact{}, nil, err
		}
	}
	fact, err := codec.ToDisclosureFact(parsed, key, cal, acc.nextSeq())
	if err != nil {
		return timeline.Fact{}, nil, err
	}
	if q, isQ := parsed.StreamPayload().(event.QuarantinedDisclosure); isQ {
		meta := forward.QuarantinedDisclosureMeta{RceptNo: q.RceptNo, Family: string(q.Family), UnreadFields: q.UnreadFields}
		return fact, &meta, nil
	}
	return fact, nil, nil
}

func (cs *collectState) appendSeriesFacts(acc *streamCollectAcc) {
	for _, sr := range cs.importedSeries {
		var key uint32
		if sr.Symbol != "" {
			board := cs.resolvedBoard[sr.Symbol]
			if board == "" {
				board = spec.BoardKOSPI
			}
			key = acc.interner.Intern(krxBoardInstrumentID(board, sr.Symbol), board)
		}
		evUs := int64(sr.Date.KSTDayStartMicros())
		ts := timeline.Timestamps{SourceEvent: evUs, SourceAvailable: sr.AvailableTs, LocalReceived: sr.AvailableTs, IngestSeq: acc.nextSeq()}
		acc.facts = append(acc.facts, timeline.NewSeriesFact(ts, key, sr))
	}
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
	cal, _ := spec.CalendarByName("KRX")
	todayKST := timeline.DateFromKSTMicros(cs.collectStartUs)
	acc := &streamCollectAcc{
		windowNearLive: todayKST.DaysSince(cal.PrevOrSameTradingDay(cs.endDate)) <= 10,
		interner:       spec.NewMutableInternerFrom(nil),
		reconciled:     make(map[string][]timeline.BarPayload, len(cs.targetSyms)),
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
	if err := cs.buildDisclosureFacts(acc); err != nil {
		return err
	}
	cs.appendSeriesFacts(acc)
	return cs.commitParquetDataset(acc)
}

func (cs *collectState) commitParquetDataset(acc *streamCollectAcc) error {
	if len(acc.quarantined) > 0 {
		cs.logger.Warn("quarantined unreadable disclosures", "count", len(acc.quarantined), "quarantined", acc.quarantined)
	}
	meta := parquet.WriteMeta{
		Split: cs.opt.split, BarInterval: cs.opt.interval, AssetClass: spec.AssetClass(cs.opt.assetClass),
		Interner: acc.interner, QuarantinedDisclosures: acc.quarantined,
	}
	if cs.opt.split == "holdout" {
		meta.HoldoutStart, meta.HoldoutEnd = cs.holdoutStart.ISO(), cs.holdoutEnd.ISO()
	}
	bw, err := parquet.NewBucketWriter(cs.opt.outDir, cs.opt.manifestOut, meta, false)
	if err != nil {
		cs.logger.Error("init parquet writer failed", "err", err)
		return collectExitError{code: 1, err: err}
	}
	defer func() { _ = bw.Close() }()
	for _, f := range acc.facts {
		if err := bw.Add(f); err != nil {
			cs.logger.Error("add parquet fact failed", "kind", f.Kind.String(), "err", err)
			return collectExitError{code: 1, err: err}
		}
	}
	if _, err := bw.Commit(); err != nil {
		cs.logger.Error("commit parquet dataset failed", "err", err)
		return collectExitError{code: 1, err: err}
	}
	cs.logger.Info("parquet dataset written", "out_dir", cs.opt.outDir, "manifest", cs.opt.manifestOut, "facts", len(acc.facts))
	return nil
}
