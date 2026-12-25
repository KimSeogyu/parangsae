package court

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type universeCostInfo struct {
	universe   []spec.InstrumentID
	realms     map[spec.InstrumentID]spec.Realm
	specSHA256 string
	costModel  forward.ReceiptCostModel
}

type universeSpecEntry struct {
	Instrument spec.InstrumentSpec `json:"instrument_spec"`
	Venue      spec.VenueSpec      `json:"venue_spec"`
	Listings   []spec.ListingSpec  `json:"listings"`
}

type universeBounds struct {
	idSet    map[spec.InstrumentID]spec.Board
	universe []spec.InstrumentID
	minUs    int64
	maxUs    int64
}

func collectUniverseAndBounds(devMeta forward.ManifestMeta, holdMeta *forward.ManifestMeta) universeBounds {
	idSet := tradableInstrumentSet(devMeta)
	minUs, maxUs := devMeta.MinAvailUs, devMeta.MaxAvailUs
	if holdMeta != nil {
		for id, board := range tradableInstrumentSet(*holdMeta) {
			if _, ok := idSet[id]; !ok {
				idSet[id] = board
			}
		}
		if holdMeta.MinAvailUs > 0 && (minUs == 0 || holdMeta.MinAvailUs < minUs) {
			minUs = holdMeta.MinAvailUs
		}
		if holdMeta.MaxAvailUs > maxUs {
			maxUs = holdMeta.MaxAvailUs
		}
	}
	universe := make([]spec.InstrumentID, 0, len(idSet))
	for id := range idSet {
		universe = append(universe, id)
	}
	slices.SortFunc(universe, func(a, b spec.InstrumentID) int { return strings.Compare(a.String(), b.String()) })
	return universeBounds{idSet: idSet, universe: universe, minUs: minUs, maxUs: maxUs}
}

func buildUniverseAndCostModel(req TrialRequest, devMeta forward.ManifestMeta, holdMeta *forward.ManifestMeta) (universeCostInfo, error) {
	b := collectUniverseAndBounds(devMeta, holdMeta)
	realms := make(map[spec.InstrumentID]spec.Realm, len(b.universe))
	for _, id := range b.universe {
		if r, ok := resolveInstrumentRealm(req, id); ok {
			realms[id] = r
		}
	}
	cm := forward.ReceiptCostModel{
		FeeBpsSource:      "listing_spec_effective_dated",
		SlippageModel:     "fixed_bps_plus_nxt_extra",
		BorrowFeeSource:   "listing_spec_default_borrow_bps",
		FundingMultiplier: 1,
	}
	specRecords, err := populateCostFloors(&cm, req, fixedFloorReq{
		reg: req.Registry, universe: b.universe, boards: b.idSet, minUs: b.minUs, maxUs: b.maxUs,
	})
	if err != nil {
		return universeCostInfo{}, err
	}
	specSHA, err := hashUniverseSpecs(specRecords)
	if err != nil {
		return universeCostInfo{}, err
	}
	return universeCostInfo{universe: b.universe, realms: realms, specSHA256: specSHA, costModel: cm}, nil
}

func populateCostFloors(cm *forward.ReceiptCostModel, req TrialRequest, fReq fixedFloorReq) ([]any, error) {
	if req.SelectsByFilings {
		tplFloors, recs, err := buildKRXTemplateFloors(fReq.reg, fReq.minUs, fReq.maxUs)
		cm.JudgedTemplateFloors = tplFloors
		return recs, err
	}
	instFloors, recs, err := buildFixedUniverseFloors(fReq)
	cm.JudgedCostFloors = instFloors
	return recs, err
}

type fixedFloorReq struct {
	reg      *spec.Registry
	universe []spec.InstrumentID
	boards   map[spec.InstrumentID]spec.Board
	minUs    int64
	maxUs    int64
}

func buildFixedUniverseFloors(in fixedFloorReq) (map[spec.InstrumentID]forward.JudgedCostFloors, []any, error) {
	floors := make(map[spec.InstrumentID]forward.JudgedCostFloors, len(in.universe))
	recs := make([]any, 0, len(in.universe))
	for _, id := range in.universe {
		board := in.boards[id]
		inst, err := in.reg.Instrument(id, board)
		if err != nil {
			return nil, nil, err
		}
		venue, err := in.reg.Venue(id.VenueID)
		if err != nil {
			return nil, nil, err
		}
		listings, err := in.reg.ListingsInRange(id, board, in.minUs, in.maxUs)
		if err != nil {
			return nil, nil, err
		}
		floors[id] = aggregateCostFloors(venue, listings, floorWindow{board: board, minUs: in.minUs, maxUs: in.maxUs})
		recs = append(recs, universeSpecEntry{Instrument: inst, Venue: venue, Listings: listings})
	}
	return floors, recs, nil
}

func buildKRXTemplateFloors(reg *spec.Registry, minUs, maxUs int64) (map[string]forward.JudgedCostFloors, []any, error) {
	templates := []struct {
		mkt   spec.MarketType
		board spec.Board
	}{
		{spec.MarketEquity, spec.BoardKOSPI},
		{spec.MarketEquity, spec.BoardKOSDAQ},
		{spec.MarketETF, spec.BoardETF},
	}
	venue, err := reg.Venue(spec.VenueIDKRX)
	if err != nil {
		return nil, nil, err
	}
	floors := make(map[string]forward.JudgedCostFloors, len(templates))
	recs := make([]any, 0, len(templates))
	for _, tpl := range templates {
		probe := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: tpl.mkt, NativeSymbol: "000000"}
		inst, err := reg.Instrument(probe, tpl.board)
		if err != nil {
			continue
		}
		listings, err := reg.ListingsInRange(probe, tpl.board, minUs, maxUs)
		if err != nil {
			continue
		}
		key := fmt.Sprintf("%s:%s:%s:*", spec.VenueIDKRX, tpl.mkt, tpl.board)
		floors[key] = aggregateCostFloors(venue, listings, floorWindow{board: tpl.board, minUs: minUs, maxUs: maxUs})
		recs = append(recs, universeSpecEntry{Instrument: inst, Venue: venue, Listings: listings})
	}
	return floors, recs, nil
}

type floorWindow struct {
	board spec.Board
	minUs int64
	maxUs int64
}

func aggregateCostFloors(venue spec.VenueSpec, listings []spec.ListingSpec, w floorWindow) forward.JudgedCostFloors {
	first := listings[0]
	execCal := first.ExecutionCalendar
	if execCal == "" {
		execCal = venue.ExecutionCalendar
	}
	haircuts := maps.Clone(venue.MarginCollateralHaircutBps)
	if haircuts == nil {
		haircuts = make(map[spec.AssetID]fixed.Bps)
	}
	out := forward.JudgedCostFloors{
		QuoteAsset:                    first.QuoteAsset,
		MarginAsset:                   first.MarginAsset,
		SettlementCycle:               venue.SettlementCycle,
		MakerFeeBps:                   first.MakerFeeBps,
		TakerFeeBps:                   first.TakerFeeBps,
		SlippageBps:                   first.SlippageBps,
		NXTSlippageExtraBps:           first.NXTSlippageExtraBps,
		DefaultBorrowFeeBps:           first.DefaultBorrowFeeBps,
		DividendWithholdingTaxBps:     first.DividendWithholdingTaxBps,
		AllowShort:                    first.AllowShort,
		ShortInitialMarginBps:         first.ShortInitialMarginBps,
		ShortMaintenanceCollateralBps: first.ShortMaintenanceCollateralBps,
		ShortMaturityDays:             first.ShortMaturityDays,
		CollateralHaircutBps:          first.CollateralHaircutBps,
		MarginCollateralHaircutBps:    haircuts,
		MarginMode:                    first.MarginMode,
		FundingIntervalDuration:       first.FundingIntervalDuration,
		ExecutionCalendar:             execCal,
		UnderlyingReferenceCalendar:   first.UnderlyingReferenceCalendar,
		MarginTierSnapshots:           make([][]spec.MarginTier, 0, len(listings)),
	}
	minTax := fixed.BpsFull
	for _, l := range listings {
		updateMinCostFields(&out, l)
		tax := minListingSellTaxBps(l, w.board, w.minUs, w.maxUs)
		if tax.Int64() < minTax.Int64() {
			minTax = tax
		}
		out.MarginTierSnapshots = append(out.MarginTierSnapshots, slices.Clone(l.MarginTiers))
	}
	out.MinEffectiveSellTaxBps = minTax
	return out
}

func updateMinCostFields(out *forward.JudgedCostFloors, l spec.ListingSpec) {
	if l.MakerFeeBps.Int64() < out.MakerFeeBps.Int64() {
		out.MakerFeeBps = l.MakerFeeBps
	}
	if l.TakerFeeBps.Int64() < out.TakerFeeBps.Int64() {
		out.TakerFeeBps = l.TakerFeeBps
	}
	if l.SlippageBps.Int64() < out.SlippageBps.Int64() {
		out.SlippageBps = l.SlippageBps
	}
	if l.NXTSlippageExtraBps.Int64() < out.NXTSlippageExtraBps.Int64() {
		out.NXTSlippageExtraBps = l.NXTSlippageExtraBps
	}
	if l.DefaultBorrowFeeBps.Int64() < out.DefaultBorrowFeeBps.Int64() {
		out.DefaultBorrowFeeBps = l.DefaultBorrowFeeBps
	}
	if l.DividendWithholdingTaxBps.Int64() < out.DividendWithholdingTaxBps.Int64() {
		out.DividendWithholdingTaxBps = l.DividendWithholdingTaxBps
	}
	if l.ShortInitialMarginBps.Int64() < out.ShortInitialMarginBps.Int64() {
		out.ShortInitialMarginBps = l.ShortInitialMarginBps
	}
	if l.ShortMaintenanceCollateralBps.Int64() < out.ShortMaintenanceCollateralBps.Int64() {
		out.ShortMaintenanceCollateralBps = l.ShortMaintenanceCollateralBps
	}
	if l.ShortMaturityDays > out.ShortMaturityDays {
		out.ShortMaturityDays = l.ShortMaturityDays
	}
	if l.CollateralHaircutBps.Int64() < out.CollateralHaircutBps.Int64() {
		out.CollateralHaircutBps = l.CollateralHaircutBps
	}
}

func minListingSellTaxBps(l spec.ListingSpec, board spec.Board, minUs, maxUs int64) fixed.Bps {
	switch l.SellTaxSchedule {
	case "none":
		return fixed.BpsZero
	case "fixed":
		return l.SellTaxBps
	case "krx_equity_statutory":
		return minKRXStatutoryTaxBps(board, minUs, maxUs)
	default:
		return l.SellTaxBps
	}
}

func minKRXStatutoryTaxBps(board spec.Board, minUs, maxUs int64) fixed.Bps {
	cal, err := spec.CalendarByName("KRX")
	if err != nil {
		return fixed.BpsZero
	}
	start := cal.TradingDateAt(minUs)
	end := cal.TradingDateAt(maxUs)
	if start.IsZero() || end.IsZero() {
		return spec.KRXSellTaxBps(board, timeline.MakeDate(2025, time.January, 2))
	}
	minTax := spec.KRXSellTaxBps(board, start)
	for y := start.Year(); y <= end.Year(); y++ {
		minTax = minYearKRXTax(board, y, [2]timeline.Date{start, end}, minTax)
	}
	return minTax
}

func minYearKRXTax(board spec.Board, y int, span [2]timeline.Date, minTax fixed.Bps) fixed.Bps {
	for _, probe := range []timeline.Date{
		timeline.MakeDate(y, time.January, 2),
		timeline.MakeDate(y, time.June, 3),
		timeline.MakeDate(y, time.December, 30),
	} {
		if probe.Before(span[0]) || probe.After(span[1]) {
			continue
		}
		if b := spec.KRXSellTaxBps(board, probe); b.Int64() < minTax.Int64() {
			minTax = b
		}
	}
	return minTax
}

func hashUniverseSpecs(recs []any) (string, error) {
	raw, err := json.Marshal(recs)
	if err != nil {
		return "", err
	}
	canon, ok := forward.CanonicalJSONBytes(raw)
	if !ok {
		return "", fmt.Errorf("court: failed to canonicalize universe specs")
	}
	return forward.SHA256Bytes(canon), nil
}
