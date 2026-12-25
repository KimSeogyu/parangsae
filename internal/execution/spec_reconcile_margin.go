package execution

import (
	"fmt"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type ledgerFXLookupAlias = ledger.FXLookup

type floorCheckArgs struct {
	payload forward.ReceiptPayloadV2
	id      spec.InstrumentID
	board   spec.Board
	judged  forward.JudgedCostFloors
}

func verifyFloorAgainstListing(req ReceiptCompatRequest, args floorCheckArgs) error {
	venue, err := req.Registry.Venue(args.id.VenueID)
	if err != nil {
		return UsageError(err.Error())
	}
	inst, err := req.Registry.Instrument(args.id, args.board)
	if err != nil {
		return UsageError(err.Error())
	}
	live, err := req.Registry.ListingAt(args.id, args.board, req.NowUs)
	if err != nil {
		return UsageError(err.Error())
	}
	if err := checkImmutableContractAttrs(venue, inst, live, args.judged); err != nil {
		return err
	}
	if err := checkCostAndHaircutFloors(costCheckArgs{live: live, board: args.board, judged: args.judged, nowUs: req.NowUs}, venue); err != nil {
		return err
	}
	return checkMarginTierSnapshots(marginCheckArgs{req: req, payload: args.payload, venue: venue, live: live, judged: args.judged})
}

func checkImmutableContractAttrs(venue spec.VenueSpec, inst spec.InstrumentSpec, live spec.ListingSpec, judged forward.JudgedCostFloors) error {
	liveCal := live.ExecutionCalendar
	if liveCal == "" {
		liveCal = venue.ExecutionCalendar
	}
	if judged.QuoteAsset != live.QuoteAsset || judged.MarginAsset != live.MarginAsset ||
		judged.MarginMode != live.MarginMode || judged.FundingIntervalDuration != live.FundingIntervalDuration ||
		judged.SettlementCycle != venue.SettlementCycle || judged.ExecutionCalendar != liveCal ||
		judged.UnderlyingReferenceCalendar != live.UnderlyingReferenceCalendar || judged.AllowShort != live.AllowShort {
		return UsageError(fmt.Sprintf("immutable contract mismatch for %s", live.InstrumentID))
	}
	if !inst.AssetClass.Valid() {
		return UsageError("invalid asset class")
	}
	return nil
}

type costCheckArgs struct {
	live   spec.ListingSpec
	board  spec.Board
	judged forward.JudgedCostFloors
	nowUs  int64
}

func checkCostAndHaircutFloors(a costCheckArgs, venue spec.VenueSpec) error {
	cal, err := spec.CalendarByName(a.judged.ExecutionCalendar)
	if err != nil {
		return UsageError(err.Error())
	}
	if err := checkTradingFeeFloors(a, cal); err != nil {
		return err
	}
	if a.live.AllowShort && shortTermsStricter(a.live, a.judged) {
		return UsageError(fmt.Sprintf("online short terms more strict than judged for %s", a.live.InstrumentID))
	}
	for _, asset := range mergeAssetKeys(a.judged.MarginCollateralHaircutBps, venue.MarginCollateralHaircutBps) {
		if spec.HaircutOrDefault(a.judged.MarginCollateralHaircutBps, asset).Int64() < spec.HaircutOrDefault(venue.MarginCollateralHaircutBps, asset).Int64() {
			return UsageError(fmt.Sprintf("online collateral haircut for %s exceeds judged", asset))
		}
	}
	return nil
}

func checkTradingFeeFloors(a costCheckArgs, cal spec.Calendar) error {
	liveTax := effectiveSellTaxBps(a.live, a.board, cal, a.nowUs)
	if a.judged.MinEffectiveSellTaxBps.Int64() < liveTax.Int64() ||
		a.judged.DividendWithholdingTaxBps.Int64() < a.live.DividendWithholdingTaxBps.Int64() ||
		a.judged.MakerFeeBps.Int64() < a.live.MakerFeeBps.Int64() ||
		a.judged.TakerFeeBps.Int64() < a.live.TakerFeeBps.Int64() ||
		a.judged.SlippageBps.Int64() < a.live.SlippageBps.Int64() ||
		a.judged.NXTSlippageExtraBps.Int64() < a.live.NXTSlippageExtraBps.Int64() ||
		a.judged.DefaultBorrowFeeBps.Int64() < a.live.DefaultBorrowFeeBps.Int64() ||
		a.judged.CollateralHaircutBps.Int64() < a.live.CollateralHaircutBps.Int64() {
		return UsageError(fmt.Sprintf("online listing cost higher than judged floor for %s", a.live.InstrumentID))
	}
	return nil
}

func shortTermsStricter(live spec.ListingSpec, judged forward.JudgedCostFloors) bool {
	return judged.ShortMaturityDays > live.ShortMaturityDays ||
		judged.ShortInitialMarginBps.Int64() < live.ShortInitialMarginBps.Int64() ||
		judged.ShortMaintenanceCollateralBps.Int64() < live.ShortMaintenanceCollateralBps.Int64()
}

type marginCheckArgs struct {
	req     ReceiptCompatRequest
	payload forward.ReceiptPayloadV2
	venue   spec.VenueSpec
	live    spec.ListingSpec
	judged  forward.JudgedCostFloors
}

func checkMarginTierSnapshots(a marginCheckArgs) error {
	if len(a.live.MarginTiers) == 0 && len(a.judged.MarginTierSnapshots) == 0 {
		return nil
	}
	nCap, maxJudgedLev := computeNCap(a.req, a.payload, a.judged)
	if nCap.Sign() <= 0 {
		return nil
	}
	liveTop := maxNotionalInTiers(a.live.MarginTiers)
	if liveTop.Cmp(nCap) < 0 {
		return UsageError(fmt.Sprintf("live top max_notional %s < n_cap %s", liveTop, nCap))
	}
	rule := lookupMarginRule(a.req.AssetSpecProvider, a.venue.VenueID)
	pts := collectTierBoundaryPoints(a.judged.MarginTierSnapshots, a.live.MarginTiers, nCap)
	for _, pt := range pts {
		if err := compareTierPointwise(tierPointCtx{rule: rule, venue: a.venue, live: a.live, snaps: a.judged.MarginTierSnapshots}, pt); err != nil {
			return err
		}
	}
	_ = maxJudgedLev
	return nil
}

func computeNCap(req ReceiptCompatRequest, p forward.ReceiptPayloadV2, judged forward.JudgedCostFloors) (fixed.Int128, fixed.Int128) {
	topJudged, maxLev := topJudgedTierMetrics(judged.MarginTierSnapshots)
	capRep, err := fixed.ParseInt128(p.InitialCapitalReporting)
	if err != nil || capRep.Sign() <= 0 {
		return topJudged, maxLev
	}
	capMargin := convertCapToMarginAsset(capRep, p.ReportingCurrency, judged.MarginAsset, req.FX)
	reach, err := capMargin.MulDivFloor(maxLev, fixed.ScaleInt128)
	if err != nil || reach.Sign() <= 0 || (topJudged.Sign() > 0 && topJudged.Cmp(reach) < 0) {
		return topJudged, maxLev
	}
	return reach, maxLev
}

func topJudgedTierMetrics(snaps [][]spec.MarginTier) (fixed.Int128, fixed.Int128) {
	var topJudged, maxLev fixed.Int128
	for _, snap := range snaps {
		if top := maxNotionalInTiers(snap); top.Cmp(topJudged) > 0 {
			topJudged = top
		}
		for _, t := range snap {
			if t.MaxLeverage.Cmp(maxLev) > 0 {
				maxLev = t.MaxLeverage
			}
		}
	}
	if maxLev.Sign() <= 0 {
		maxLev = fixed.ScaleInt128
	}
	return topJudged, maxLev
}

func convertCapToMarginAsset(capRep fixed.Int128, rep, margin spec.AssetID, fx ledgerFXLookupAlias) fixed.Int128 {
	if fx == nil || margin == "" || margin == rep {
		return capRep
	}
	if conv, err := ConvertViaFX(capRep, rep, margin, fx); err == nil {
		return conv
	}
	return capRep
}

func maxNotionalInTiers(tiers []spec.MarginTier) fixed.Int128 {
	var top fixed.Int128
	for _, t := range tiers {
		if t.MaxNotional.Cmp(top) > 0 {
			top = t.MaxNotional
		}
	}
	return top
}

func collectTierBoundaryPoints(snaps [][]spec.MarginTier, live []spec.MarginTier, nCap fixed.Int128) []fixed.Int128 {
	oneULP := fixed.Int128FromRaw(1)
	pts := []fixed.Int128{oneULP}
	addBoundary := func(b fixed.Int128) {
		if b.Sign() > 0 && b.Cmp(nCap) <= 0 {
			pts = append(pts, b)
		}
		if next, err := b.Add(oneULP); err == nil && next.Sign() > 0 && next.Cmp(nCap) <= 0 {
			pts = append(pts, next)
		}
	}
	for _, s := range snaps {
		for _, t := range s {
			addBoundary(t.MaxNotional)
		}
	}
	for _, t := range live {
		addBoundary(t.MaxNotional)
	}
	slices.SortFunc(pts, func(a, b fixed.Int128) int { return a.Cmp(b) })
	return slices.Compact(pts)
}

type tierPointCtx struct {
	rule  spec.MarginRule
	venue spec.VenueSpec
	live  spec.ListingSpec
	snaps [][]spec.MarginTier
}

type judgedMarginMin struct {
	IM     fixed.Int128
	MM     fixed.Int128
	MaxLev fixed.Int128
}

func compareTierPointwise(tc tierPointCtx, n fixed.Int128) error {
	liveCtx := spec.MarginContext{
		Venue: tc.venue, Listing: tc.live, MarginMode: tc.live.MarginMode,
		PositionQty: fixed.ScaleInt128, MarkPrice: n,
	}
	liveIM, err := evalRuleIM(tc.rule, liveCtx)
	if err != nil {
		return UsageError(err.Error())
	}
	liveMM, err := evalRuleMM(tc.rule, liveCtx)
	if err != nil {
		return UsageError(err.Error())
	}
	liveLev := tierLeverageAt(tc.live.MarginTiers, n)
	jm, ok := evalMinJudgedAt(tc, n)
	if !ok {
		return UsageError("no judged margin tier covers reachable notional")
	}
	if jm.IM.Cmp(liveIM) < 0 || jm.MM.Cmp(liveMM) < 0 || (liveLev.Sign() > 0 && jm.MaxLev.Cmp(liveLev) > 0) {
		return UsageError(fmt.Sprintf("live margin less strict or lower leverage than judged at notional %s", n))
	}
	return nil
}

func evalMinJudgedAt(tc tierPointCtx, n fixed.Int128) (judgedMarginMin, bool) {
	var res judgedMarginMin
	has := false
	for _, tiers := range tc.snaps {
		if maxNotionalInTiers(tiers).Cmp(n) < 0 {
			continue
		}
		tmp := tc.live
		tmp.MarginTiers = tiers
		ctx := spec.MarginContext{Venue: tc.venue, Listing: tmp, MarginMode: tmp.MarginMode, PositionQty: fixed.ScaleInt128, MarkPrice: n}
		im, err1 := evalRuleIM(tc.rule, ctx)
		mm, err2 := evalRuleMM(tc.rule, ctx)
		if err1 != nil || err2 != nil {
			continue
		}
		lev := tierLeverageAt(tiers, n)
		if !has {
			res, has = judgedMarginMin{IM: im, MM: mm, MaxLev: lev}, true
			continue
		}
		if im.Cmp(res.IM) < 0 {
			res.IM = im
		}
		if mm.Cmp(res.MM) < 0 {
			res.MM = mm
		}
		if lev.Cmp(res.MaxLev) > 0 {
			res.MaxLev = lev
		}
	}
	return res, has
}

func tierLeverageAt(tiers []spec.MarginTier, n fixed.Int128) fixed.Int128 {
	for i, t := range tiers {
		if n.Cmp(t.MaxNotional) <= 0 || i == len(tiers)-1 {
			return t.MaxLeverage
		}
	}
	return fixed.Int128{}
}
