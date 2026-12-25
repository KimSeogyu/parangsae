package main

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func firstTradableOpen(bars []timeline.BarPayload, in sessionSpan) fixed.Int128 {
	for _, b := range bars {
		if !b.Date.Before(in.From) && !b.Date.After(in.To) && !isBarDelisted(b) && !isBarHalted(b) {
			return b.Open
		}
	}
	return fixed.Int128{}
}

func krxBoardInstrumentID(board spec.Board, symbol string) spec.InstrumentID {
	mt := spec.MarketEquity
	if board == spec.BoardETF {
		mt = spec.MarketETF
	}
	return spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: mt, NativeSymbol: symbol}
}

func splitCorpAction(req reconcileRequest, ev opendart.CorpActionEvent, outBars []timeline.BarPayload) (timeline.CorpActionPayload, error) {
	cilPx := ev.CashPerShare
	if cilPx.IsZero() {
		cilPx = firstTradableOpen(outBars, sessionSpan{From: ev.EffectiveDate, To: req.spanEnd(ev.EffectiveDate)})
	}
	if cilPx.IsZero() && splitCanLeaveFraction(ev.Num, ev.Den) {
		return timeline.CorpActionPayload{}, fmt.Errorf("%w: %s SPLIT %d/%d effective %s can leave fractional shares but has no cash-in-lieu price and no post-effective tradable bar; supply --market-map delist_date and cash_per_share for a delisted symbol, or move --to (or the end of --event-window) past the first session it trades again", ErrSurvivorshipGap, req.symbol, ev.Num, ev.Den, ev.EffectiveDate.ISO())
	}
	return timeline.CorpActionPayload{Kind: timeline.CorpActionSplit, Num: ev.Num, Den: ev.Den, CashPerShare: cilPx}, nil
}

func buildSingleCorpActionRecord(req reconcileRequest, ev opendart.CorpActionEvent, outBars []timeline.BarPayload, usedTier3FChart bool) (reconciledCorpAction, bool, error) {
	var payload timeline.CorpActionPayload
	switch ev.Kind {
	case opendart.ActionSplit:
		var err error
		if payload, err = splitCorpAction(req, ev, outBars); err != nil {
			return reconciledCorpAction{}, false, err
		}
	case opendart.ActionRightsIssue:
		if ev.Num <= 0 || ev.Den <= 0 {
			return reconciledCorpAction{}, false, fmt.Errorf("reconcile %s: invalid rights ratio %d/%d on %s", req.symbol, ev.Num, ev.Den, ev.EffectiveDate.ISO())
		}
		if usedTier3FChart {
			return reconciledCorpAction{}, false, nil
		}
		entID := krxBoardInstrumentID(req.board, req.symbol+".RT").String()
		payload = timeline.CorpActionPayload{
			Kind:                    timeline.CorpActionRightsEntitlement,
			EntitlementInstrumentID: entID,
			Num:                     ev.Num,
			Den:                     ev.Den,
			CashPerShare:            ev.CashPerShare,
		}
	default:
		return reconciledCorpAction{}, false, nil
	}
	return reconciledCorpAction{
		Date:    ev.EffectiveDate,
		Symbol:  req.symbol,
		Board:   req.board,
		Payload: payload,
	}, true, nil
}

type corpRecordBuilder struct {
	req             reconcileRequest
	idx             corpActionIndex
	outBars         []timeline.BarPayload
	usedTier3FChart bool
	effDelist       timeline.Date
}

func (bld corpRecordBuilder) activeOn(d timeline.Date) bool {
	return bld.effDelist.IsZero() || d.Before(bld.effDelist)
}

func (bld corpRecordBuilder) filedRecords() ([]reconciledCorpAction, error) {
	var recs []reconciledCorpAction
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
			rec.Derived = true
		}
		recs = append(recs, rec)
	}
	return recs, nil
}

func (bld corpRecordBuilder) appendDerivedRecords(recs []reconciledCorpAction) []reconciledCorpAction {
	for _, act := range bld.idx.derived {
		if !bld.activeOn(act.Date) {
			continue
		}
		act.Board = bld.req.board
		act.Derived = true
		recs = append(recs, act)
	}
	return recs
}

func (bld corpRecordBuilder) appendDelistRecord(recs []reconciledCorpAction) ([]reconciledCorpAction, error) {
	eff := bld.effDelist
	if !bld.idx.delist.IsDelisted || eff.IsZero() || eff.Before(bld.req.fromDate) || eff.After(bld.req.toDate) {
		return recs, nil
	}
	if err := requireDelistingInTradedUnits(bld.idx.lastTradedDual, bld.idx.sorted, eff); err != nil {
		return nil, fmt.Errorf("reconcile %s: %w", bld.req.symbol, err)
	}
	recs = append(recs, reconciledCorpAction{
		Date:   eff,
		Symbol: bld.req.symbol,
		Board:  bld.req.board,
		Payload: timeline.CorpActionPayload{
			Kind:         timeline.CorpActionDelist,
			CashPerShare: bld.idx.delist.CashPerShare,
		},
	})
	return recs, nil
}

func buildCorpActionRecords(req reconcileRequest, idx corpActionIndex, outBars []timeline.BarPayload, usedTier3FChart bool) ([]reconciledCorpAction, error) {
	bld := corpRecordBuilder{req: req, idx: idx, outBars: outBars, usedTier3FChart: usedTier3FChart, effDelist: applyDelistFlags(outBars, idx.delist)}
	recs, err := bld.filedRecords()
	if err != nil {
		return nil, err
	}
	recs = bld.appendDerivedRecords(recs)
	return bld.appendDelistRecord(recs)
}
