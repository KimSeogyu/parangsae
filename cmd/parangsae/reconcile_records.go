package main

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func firstTradableOpen(bars []pit.MarketBar, in sessionSpan) fixed.Price {
	for _, b := range bars {
		if !b.Date.Before(in.From) && !b.Date.After(in.To) && !b.IsDelisted && !b.IsHalted {
			return b.RawOpen
		}
	}
	return fixed.Price{}
}

func splitCorpAction(req reconcileRequest, ev opendart.CorpActionEvent, outBars []pit.MarketBar) (ledger.CorpAction, error) {
	cilPx := ev.CashPerShare
	if cilPx.IsZero() {
		cilPx = firstTradableOpen(outBars, sessionSpan{From: ev.EffectiveDate, To: req.spanEnd(ev.EffectiveDate)})
	}
	if cilPx.IsZero() && splitCanLeaveFraction(ev.Num, ev.Den) {
		return ledger.CorpAction{}, fmt.Errorf("%w: %s SPLIT %d/%d effective %s can leave fractional shares but has no cash-in-lieu price and no post-effective tradable bar; supply --market-map delist_date and cash_per_share for a delisted symbol, or move --to (or the end of --event-window) past the first session it trades again", ErrSurvivorshipGap, req.symbol, ev.Num, ev.Den, ev.EffectiveDate.ISO())
	}
	return ledger.CorpAction{Date: ev.EffectiveDate, Symbol: req.symbol, Kind: ledger.CorpSplit, Num: ev.Num, Den: ev.Den, CashPerShare: cilPx}, nil
}

func buildSingleCorpActionRecord(req reconcileRequest, ev opendart.CorpActionEvent, outBars []pit.MarketBar, usedTier3FChart bool) (streamjsonl.Record, bool, error) {
	var act ledger.CorpAction
	switch ev.Kind {
	case opendart.ActionSplit:
		var err error
		if act, err = splitCorpAction(req, ev, outBars); err != nil {
			return streamjsonl.Record{}, false, err
		}
	case opendart.ActionRightsIssue:
		if ev.Num <= 0 || ev.Den <= 0 {
			return streamjsonl.Record{}, false, fmt.Errorf("reconcile %s: invalid rights ratio %d/%d on %s", req.symbol, ev.Num, ev.Den, ev.EffectiveDate.ISO())
		}
		if usedTier3FChart {
			return streamjsonl.Record{}, false, nil
		}
		act = ledger.CorpAction{Date: ev.EffectiveDate, Symbol: req.symbol, Kind: ledger.CorpRightsEntitlement, Num: ev.Num, Den: ev.Den, CashPerShare: ev.CashPerShare, EntitlementSymbol: req.symbol + ".RT"}
	default:
		return streamjsonl.Record{}, false, nil
	}
	rec, err := streamjsonl.CorpActionRecord(act, req.market)
	return rec, err == nil, err
}

type corpRecordBuilder struct {
	req             reconcileRequest
	idx             corpActionIndex
	outBars         []pit.MarketBar
	usedTier3FChart bool
	effDelist       timeline.Date
}

func (bld corpRecordBuilder) activeOn(d timeline.Date) bool {
	return bld.effDelist.IsZero() || d.Before(bld.effDelist)
}

func (bld corpRecordBuilder) filedRecords() ([]streamjsonl.Record, error) {
	var recs []streamjsonl.Record
	for _, ev := range bld.idx.sorted {
		if ev.EffectiveDate.Before(bld.req.fromDate) || ev.EffectiveDate.After(bld.req.toDate) || !bld.activeOn(ev.EffectiveDate) {
			continue
		}
		rec, ok, err := buildSingleCorpActionRecord(bld.req, ev, bld.outBars, bld.usedTier3FChart)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		if ev.Kind == opendart.ActionSplit && bld.idx.synthesizedDates[ev.EffectiveDate.Int()] {
			rec.CorpAction.Provenance = streamjsonl.DerivedProvenance
		}
		recs = append(recs, rec)
	}
	return recs, nil
}

func (bld corpRecordBuilder) appendDerivedRecords(recs []streamjsonl.Record) ([]streamjsonl.Record, error) {
	for _, act := range bld.idx.derived {
		if !bld.activeOn(act.Date) {
			continue
		}
		rec, err := streamjsonl.CorpActionRecord(act, bld.req.market)
		if err != nil {
			return nil, err
		}
		rec.CorpAction.Provenance = streamjsonl.DerivedProvenance
		recs = append(recs, rec)
	}
	return recs, nil
}

func (bld corpRecordBuilder) appendDelistRecord(recs []streamjsonl.Record) ([]streamjsonl.Record, error) {
	eff := bld.effDelist
	if !bld.idx.delist.IsDelisted || eff.IsZero() || eff.Before(bld.req.fromDate) || eff.After(bld.req.toDate) {
		return recs, nil
	}
	if err := requireDelistingInTradedUnits(bld.idx.lastTradedDual, bld.idx.sorted, eff); err != nil {
		return nil, fmt.Errorf("reconcile %s: %w", bld.req.symbol, err)
	}
	rec, err := streamjsonl.CorpActionRecord(ledger.CorpAction{Date: eff, Symbol: bld.req.symbol, Kind: ledger.CorpDelist, CashPerShare: bld.idx.delist.CashPerShare}, bld.req.market)
	if err != nil {
		return nil, err
	}
	return append(recs, rec), nil
}

func buildCorpActionRecords(req reconcileRequest, idx corpActionIndex, outBars []pit.MarketBar, usedTier3FChart bool) ([]streamjsonl.Record, error) {
	bld := corpRecordBuilder{req: req, idx: idx, outBars: outBars, usedTier3FChart: usedTier3FChart, effDelist: applyDelistFlags(outBars, idx.delist)}
	recs, err := bld.filedRecords()
	if err != nil {
		return nil, err
	}
	if recs, err = bld.appendDerivedRecords(recs); err != nil {
		return nil, err
	}
	return bld.appendDelistRecord(recs)
}
