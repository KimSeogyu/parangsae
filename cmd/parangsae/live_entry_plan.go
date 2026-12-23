package main

import (
	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/rights"
	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type liveEntryVerdict uint8

const (
	liveEntryWait liveEntryVerdict = iota
	liveEntryEligible
	liveEntrySettled
)

type liveEntryPlan struct {
	verdict       liveEntryVerdict
	prefix        string
	exitDt        timeline.Date
	endDt         timeline.Date
	discountOffer fixed.Price
}

func (r *liveRunner) entryPlan(parsed event.ParsedDisclosure, filing liveFiling, today timeline.Date) liveEntryPlan {
	switch r.strategyName {
	case "kr_tender_exchange_v1":
		return r.tenderEntryPlan(parsed, filing, today)
	case "kr_rights_exrights_v1":
		return rightsEntryPlan(parsed, today)
	default:
		return liveEntryPlan{verdict: liveEntryWait}
	}
}

func (r *liveRunner) isAfterTenderCancel(filing liveFiling) bool {
	sym, rceptNo := filing.item.StockCode, filing.item.RceptNo
	cancelAv, cancelRc := r.state.cancelledAvail[sym], r.state.cancelledRcept[sym]
	if cancelRc != "" {
		return rceptNo > cancelRc && filing.seenUs >= cancelAv
	}
	return cancelAv == 0 || filing.seenUs > cancelAv
}

func (r *liveRunner) tenderEntryPlan(parsed event.ParsedDisclosure, filing liveFiling, today timeline.Date) liveEntryPlan {
	doc, ok := parsed.Detail.(tender.OfferDoc)
	if !ok || !isEligibleTenderOffer(doc) || doc.EndDate.IsZero() || doc.OfferPrice.IsZero() {
		return liveEntryPlan{verdict: liveEntrySettled}
	}
	if !instrument.AddKRXTradingDays(doc.EndDate, -2).After(today) || !r.isAfterTenderCancel(filing) {
		return liveEntryPlan{verdict: liveEntrySettled}
	}
	exitDt := instrument.AddKRXTradingDays(doc.EndDate, -3)
	if !exitDt.After(today) {
		exitDt = instrument.AddKRXTradingDays(doc.EndDate, -2)
	}
	return liveEntryPlan{verdict: liveEntryEligible, prefix: "entry", exitDt: exitDt, endDt: doc.EndDate, discountOffer: doc.OfferPrice}
}

func rightsEntryPlan(parsed event.ParsedDisclosure, today timeline.Date) liveEntryPlan {
	doc, ok := parsed.Detail.(rights.RightsOfferingDoc)
	if !ok || doc.IsWithdrawn || doc.IsPreferred || doc.Method != rights.MethodShareholderAllotment || doc.ExRightsDate.IsZero() || today.After(doc.ExRightsDate) {
		return liveEntryPlan{verdict: liveEntrySettled}
	}
	if today.Before(doc.ExRightsDate) {
		return liveEntryPlan{verdict: liveEntryWait}
	}
	return liveEntryPlan{verdict: liveEntryEligible, prefix: "rights-entry", exitDt: instrument.AddKRXTradingDays(doc.ExRightsDate, 5)}
}

func (p liveEntryPlan) spotClears(spot fixed.Price) bool {
	if p.discountOffer.IsZero() {
		return true
	}
	discBps, err := tender.DiscountBps(p.discountOffer, spot)
	return err == nil && discBps.Int64() >= 100
}
