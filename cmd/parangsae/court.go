package main

import (
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"parangsae/internal/court"
	"parangsae/internal/engine"
	"parangsae/internal/event/rights"
	"parangsae/internal/event/tender"
	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/forward"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

const buyReserveHeadroomBps int64 = 100

func resolveBarMarket(bar pit.MarketBar) instrument.Market {
	if bar.Market != 0 {
		return bar.Market
	}
	return instrument.MarketKRXKOSPI
}

func sizeFiveSlotEntry(remCashTicks int64, rawClose fixed.Price) (fixed.Qty, int64, bool) {
	if remCashTicks <= 0 || rawClose.IsZero() {
		return fixed.Qty{}, 0, false
	}
	unitCostTicks, err := fixed.MulDivCeil(rawClose.Ticks(), fixed.BpsDenom+buyReserveHeadroomBps, fixed.BpsDenom)
	if err != nil || unitCostTicks <= 0 {
		return fixed.Qty{}, 0, false
	}
	budgetTicks := remCashTicks / 5
	shares := budgetTicks / unitCostTicks
	if shares <= 0 {
		return fixed.Qty{}, 0, false
	}
	qty, err := fixed.QtyFromInt(shares)
	if err != nil {
		return fixed.Qty{}, 0, false
	}
	reservedTicks, err := fixed.CheckedMul(shares, unitCostTicks)
	if err != nil || reservedTicks <= 0 || reservedTicks > remCashTicks {
		return fixed.Qty{}, 0, false
	}
	return qty, reservedTicks, true
}

type tenderExchangeStrat struct {
	minDiscountBps int64
	targetExit     map[string]timeline.Date
	entryEndDate   map[string]timeline.Date
	pendingRcept   map[string]string
	entryRoot      map[string]string
	entryAvail     map[string]timeline.AvailableTs
	cancelledAvail map[string]timeline.AvailableTs
	entered        map[string]bool
	filledRcepts   map[string]bool
	parentByRcept  map[string]string
}

func (s *tenderExchangeStrat) Name() string { return "kr_tender_exchange_v1" }

func (s *tenderExchangeStrat) markSymbolActiveOffersFilled(sym string, active []pit.DisclosureRecord) {
	if sym == "" {
		return
	}
	if r := s.pendingRcept[sym]; r != "" {
		s.filledRcepts[r] = true
		if root := disclosureLineageRoot(r, s.parentByRcept); root != "" {
			s.filledRcepts[root] = true
		}
	}
	entryRoot := s.entryRoot[sym]
	for _, disc := range active {
		doc, ok := disc.Payload.(tender.OfferDoc)
		if !ok || doc.StockCode != sym || doc.RceptNo == "" {
			continue
		}
		docRoot := disclosureLineageRoot(doc.RceptNo, s.parentByRcept)
		if entryRoot == "" || docRoot == entryRoot {
			s.filledRcepts[doc.RceptNo] = true
			s.filledRcepts[docRoot] = true
		}
	}
}

func (s *tenderExchangeStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.targetExit == nil {
		s.targetExit = make(map[string]timeline.Date)
	}
	if s.entryEndDate == nil {
		s.entryEndDate = make(map[string]timeline.Date)
	}
	if s.pendingRcept == nil {
		s.pendingRcept = make(map[string]string)
	}
	if s.entryRoot == nil {
		s.entryRoot = make(map[string]string)
	}
	if s.entryAvail == nil {
		s.entryAvail = make(map[string]timeline.AvailableTs)
	}
	if s.cancelledAvail == nil {
		s.cancelledAvail = make(map[string]timeline.AvailableTs)
	}
	if s.entered == nil {
		s.entered = make(map[string]bool)
	}
	if s.filledRcepts == nil {
		s.filledRcepts = make(map[string]bool)
	}
	if s.parentByRcept == nil {
		s.parentByRcept = make(map[string]string)
	}

	updateDisclosureParents(ctx, s.parentByRcept)
	activeDisclosures := ctx.ActiveDisclosures()
	heldSyms := ctx.HeldSymbols()
	for _, sym := range heldSyms {
		s.entered[sym] = true
		s.markSymbolActiveOffersFilled(sym, activeDisclosures)
	}
	for sym := range s.entered {
		s.markSymbolActiveOffersFilled(sym, activeDisclosures)
	}
	for sym := range s.targetExit {
		if ctx.PositionQty(sym).IsZero() && !ctx.HasPendingOrder(sym) {
			delete(s.targetExit, sym)
			delete(s.entryEndDate, sym)
			delete(s.pendingRcept, sym)
			delete(s.entryRoot, sym)
			delete(s.entryAvail, sym)
			delete(s.entered, sym)
		}
	}

	var cancelledHeld map[string]bool
	for _, disc := range activeDisclosures {
		resDoc, ok := disc.Payload.(tender.ResultDoc)
		if !ok || !resDoc.WasCancelled || resDoc.StockCode == "" {
			continue
		}
		if prev := s.cancelledAvail[resDoc.StockCode]; disc.AvailableTs.Micros() > prev.Micros() {
			s.cancelledAvail[resDoc.StockCode] = disc.AvailableTs
		}
		discRoot := disclosureLineageRoot(disc.RceptNo, s.parentByRcept)
		for _, ad := range activeDisclosures {
			if od, isOffer := ad.Payload.(tender.OfferDoc); isOffer && od.StockCode == resDoc.StockCode && ad.AvailableTs.Micros() <= disc.AvailableTs.Micros() && od.RceptNo != "" {
				if disc.Supersedes == "" || disclosureLineageRoot(od.RceptNo, s.parentByRcept) == discRoot {
					s.filledRcepts[od.RceptNo] = true
					s.filledRcepts[disclosureLineageRoot(od.RceptNo, s.parentByRcept)] = true
				}
			}
		}
		if ctx.PositionQty(resDoc.StockCode).IsZero() {
			continue
		}
		entryAv := s.entryAvail[resDoc.StockCode]
		entryRoot := s.entryRoot[resDoc.StockCode]
		matchesEntry := false
		if disc.Supersedes != "" && entryRoot != "" {
			matchesEntry = discRoot == entryRoot
		} else {
			matchesEntry = (disc.Supersedes != "" && disc.Supersedes == s.pendingRcept[resDoc.StockCode]) ||
				entryAv.Micros() == 0 ||
				disc.AvailableTs.Micros() >= entryAv.Micros()
		}
		if !matchesEntry {
			continue
		}
		if cancelledHeld == nil {
			cancelledHeld = make(map[string]bool)
		}
		cancelledHeld[resDoc.StockCode] = true
		s.targetExit[resDoc.StockCode] = ctx.Date()
		s.markSymbolActiveOffersFilled(resDoc.StockCode, activeDisclosures)
	}

	today := ctx.Date()
	type activeOfferInfo struct {
		doc     tender.OfferDoc
		avail   timeline.AvailableTs
		rceptNo string
	}
	latestOfferByRoot := make(map[string]activeOfferInfo)
	for _, disc := range activeDisclosures {
		od, ok := disc.Payload.(tender.OfferDoc)
		if !ok || od.StockCode == "" || od.RceptNo == "" {
			continue
		}
		root := disclosureLineageRoot(od.RceptNo, s.parentByRcept)
		prev, exists := latestOfferByRoot[root]
		if !exists || disc.AvailableTs.Micros() > prev.avail.Micros() ||
			(disc.AvailableTs.Micros() == prev.avail.Micros() && od.RceptNo > prev.rceptNo) {
			latestOfferByRoot[root] = activeOfferInfo{doc: od, avail: disc.AvailableTs, rceptNo: od.RceptNo}
		}
	}
	for _, sym := range heldSyms {
		if cancelledHeld[sym] {
			continue
		}
		entryRoot := s.entryRoot[sym]
		if entryRoot == "" {
			continue
		}
		offer, ok := latestOfferByRoot[entryRoot]
		if !ok || offer.doc.StockCode != sym {
			continue
		}
		if entryAv := s.entryAvail[sym]; entryAv.Micros() > 0 && offer.avail.Micros() < entryAv.Micros() {
			continue
		}
		if !offer.doc.IsCash || offer.doc.IsShareSwap || offer.doc.IsPreferred || offer.doc.Condition != tender.ConditionUnconditionalFull {
			s.targetExit[sym] = today
			continue
		}
		if !offer.doc.EndDate.IsZero() && offer.doc.EndDate != s.entryEndDate[sym] {
			s.entryEndDate[sym] = offer.doc.EndDate
			newExit := instrument.AddKRXTradingDays(offer.doc.EndDate, -3)
			if !newExit.After(today) {
				newExit = today
			}
			s.targetExit[sym] = newExit
		}
	}

	var orders []execution.OrderRequest
	for _, sym := range heldSyms {
		exitDate, hasExit := s.targetExit[sym]
		shouldExit := cancelledHeld[sym] || (hasExit && !ctx.Date().Before(exitDate))
		if !shouldExit || ctx.HasPendingOrder(sym) {
			continue
		}
		qty := ctx.PositionQty(sym)
		if qty.IsZero() {
			continue
		}
		s.markSymbolActiveOffersFilled(sym, activeDisclosures)
		mkt := instrument.MarketKRXKOSPI
		if bar, hasBar := ctx.LatestBar(sym); hasBar {
			mkt = resolveBarMarket(bar)
		}
		orders = append(orders, execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("exit:%s:%d", sym, ctx.DecisionTime().Micros()),
			Symbol:        sym,
			Market:        mkt,
			Side:          ledger.SideSell,
			Type:          execution.OrderMarket,
			Qty:           qty,
			Date:          ctx.Date(),
			ReduceOnly:    true,
		})
	}

	remCashTicks := ctx.Cash().Ticks()
	for _, disc := range activeDisclosures {
		doc, ok := disc.Payload.(tender.OfferDoc)
		if !ok || !doc.IsCash || doc.IsShareSwap || doc.IsPreferred || doc.Condition != tender.ConditionUnconditionalFull {
			continue
		}
		if doc.EndDate.IsZero() || !instrument.AddKRXTradingDays(doc.EndDate, -2).After(today) {
			continue
		}
		if cancelAv := s.cancelledAvail[doc.StockCode]; cancelAv.Micros() > 0 && cancelAv.Micros() >= disc.AvailableTs.Micros() {
			s.filledRcepts[doc.RceptNo] = true
			continue
		}
		docRoot := disclosureLineageRoot(doc.RceptNo, s.parentByRcept)
		if s.filledRcepts[doc.RceptNo] || s.filledRcepts[docRoot] {
			continue
		}
		if _, hasTarget := s.targetExit[doc.StockCode]; hasTarget {
			continue
		}
		if !ctx.PositionQty(doc.StockCode).IsZero() || ctx.HasPendingOrder(doc.StockCode) {
			continue
		}
		bar, hasBar := ctx.LatestBar(doc.StockCode)
		if !hasBar || !bar.VerifiedRaw || bar.IsHalted || bar.IsDelisted || bar.IsVITriggered || bar.Volume.IsZero() || bar.RawClose.IsZero() {
			continue
		}
		discBps, err := tender.DiscountBps(doc.OfferPrice, bar.RawClose)
		if err != nil || discBps.Int64() < s.minDiscountBps {
			continue
		}
		qty, reservedTicks, ok := sizeFiveSlotEntry(remCashTicks, bar.RawClose)
		if !ok {
			continue
		}
		remCashTicks -= reservedTicks

		exitDt := instrument.AddKRXTradingDays(doc.EndDate, -3)
		if !exitDt.After(today) {
			exitDt = instrument.AddKRXTradingDays(doc.EndDate, -2)
		}
		s.targetExit[doc.StockCode] = exitDt
		s.entryEndDate[doc.StockCode] = doc.EndDate
		s.pendingRcept[doc.StockCode] = doc.RceptNo
		s.entryRoot[doc.StockCode] = docRoot
		s.entryAvail[doc.StockCode] = disc.AvailableTs
		orders = append(orders, execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("entry:%s:%s:%d", doc.StockCode, doc.RceptNo, ctx.DecisionTime().Micros()),
			Symbol:        doc.StockCode,
			Market:        resolveBarMarket(bar),
			Side:          ledger.SideBuy,
			Type:          execution.OrderMarket,
			Qty:           qty,
			ExpectedPrice: bar.RawClose,
			Date:          today,
		})
	}
	return orders, nil
}

type rightsExchangeStrat struct {
	targetExit   map[string]timeline.Date
	pendingRcept map[string]string
	filledRcepts map[string]bool
}

func (s *rightsExchangeStrat) Name() string { return "kr_rights_exrights_v1" }

func (s *rightsExchangeStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.targetExit == nil {
		s.targetExit = make(map[string]timeline.Date)
	}
	if s.pendingRcept == nil {
		s.pendingRcept = make(map[string]string)
	}
	if s.filledRcepts == nil {
		s.filledRcepts = make(map[string]bool)
	}

	heldSyms := ctx.HeldSymbols()
	for _, sym := range heldSyms {
		if r := s.pendingRcept[sym]; r != "" {
			s.filledRcepts[r] = true
		}
	}
	for sym := range s.targetExit {
		if ctx.PositionQty(sym).IsZero() && !ctx.HasPendingOrder(sym) {
			delete(s.targetExit, sym)
			delete(s.pendingRcept, sym)
		}
	}

	var orders []execution.OrderRequest
	for _, sym := range heldSyms {
		exitDate, hasExit := s.targetExit[sym]
		if !hasExit || ctx.Date().Before(exitDate) || ctx.HasPendingOrder(sym) {
			continue
		}
		qty := ctx.PositionQty(sym)
		if qty.IsZero() {
			continue
		}
		mkt := instrument.MarketKRXKOSPI
		if bar, hasBar := ctx.LatestBar(sym); hasBar {
			mkt = resolveBarMarket(bar)
		}
		orders = append(orders, execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("rights-exit:%s:%d", sym, ctx.DecisionTime().Micros()),
			Symbol:        sym,
			Market:        mkt,
			Side:          ledger.SideSell,
			Type:          execution.OrderMarket,
			Qty:           qty,
			Date:          ctx.Date(),
			ReduceOnly:    true,
		})
	}

	remCashTicks := ctx.Cash().Ticks()
	for _, disc := range ctx.ActiveDisclosures() {
		doc, ok := disc.Payload.(rights.RightsOfferingDoc)
		if !ok || doc.IsWithdrawn || doc.IsPreferred || doc.Method != rights.MethodShareholderAllotment || doc.ExRightsDate.IsZero() {
			continue
		}
		if ctx.Date() != doc.ExRightsDate {
			continue
		}
		if s.filledRcepts[doc.RceptNo] {
			continue
		}
		if _, hasTarget := s.targetExit[doc.StockCode]; hasTarget {
			continue
		}
		if !ctx.PositionQty(doc.StockCode).IsZero() || ctx.HasPendingOrder(doc.StockCode) {
			continue
		}
		bar, hasBar := ctx.LatestBar(doc.StockCode)
		if !hasBar || bar.Date != doc.ExRightsDate || bar.RawClose.IsZero() {
			continue
		}
		qty, reservedTicks, ok := sizeFiveSlotEntry(remCashTicks, bar.RawClose)
		if !ok {
			continue
		}
		remCashTicks -= reservedTicks

		s.targetExit[doc.StockCode] = instrument.AddKRXTradingDays(doc.ExRightsDate, 5)
		s.pendingRcept[doc.StockCode] = doc.RceptNo
		orders = append(orders, execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("rights-entry:%s:%s:%d", doc.StockCode, doc.RceptNo, ctx.DecisionTime().Micros()),
			Symbol:        doc.StockCode,
			Market:        resolveBarMarket(bar),
			Side:          ledger.SideBuy,
			Type:          execution.OrderMarket,
			Qty:           qty,
			ExpectedPrice: bar.RawClose,
			Date:          ctx.Date(),
		})
	}
	return orders, nil
}

func runCourt(args []string) int {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	fs := flag.NewFlagSet("court", flag.ContinueOnError)
	strategyName := fs.String("strategy", "tender", "strategy: tender | rights | etf_cta | etf_risk_parity | regime_switch | residual_mom | buyback_cliff | dividend_carry | cb_refix | flow_smart_money | nxt_post_disclosure")
	marketName := fs.String("market", "KRX_KOSPI", "default cost market: KRX_KOSPI | KRX_KOSDAQ | KRX_ETF | US")
	maxPartBps := fs.Int64("max-participation-bps", 0, "optional per-bar volume participation cap in bps [0..10000]")
	hypothesisID := fs.String("hypothesis", "", "unique hypothesis id")
	preregPath := fs.String("prereg", "", "path to frozen preregistration markdown")
	streamPath := fs.String("stream", "", "path to dev bitemporal fact stream JSONL")
	holdoutPath := fs.String("holdout-stream", "", "optional sealed holdout stream JSONL")
	unlockHoldout := fs.Bool("unlock-holdout", false, "single-shot holdout unlock")
	trialLogPath := fs.String("trial-log", "./data/trials.jsonl", "append-only trial counter log")
	receiptOut := fs.String("receipt-out", "", "optional path to save verdict JSON receipt")
	initialKRW := fs.Int64("initial-krw", 100_000_000, "initial cash in KRW")
	idleRateBps := fs.Int64("idle-rate-bps", 300, "risk-free idle cash parking rate in bps")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	if strings.TrimSpace(*hypothesisID) == "" || strings.TrimSpace(*preregPath) == "" || strings.TrimSpace(*streamPath) == "" {
		logger.Error("required flags: --hypothesis, --prereg, --stream")
		return 2
	}
	if strings.TrimSpace(*trialLogPath) == "" {
		logger.Error("--trial-log must be non-empty")
		return 2
	}
	if *unlockHoldout && strings.TrimSpace(*holdoutPath) == "" {
		logger.Error("--holdout-stream is required when --unlock-holdout is set")
		return 2
	}

	factory, err := resolveStrategyFactory(*strategyName)
	if err != nil {
		logger.Error("unknown strategy", "strategy", *strategyName, "err", err)
		return 2
	}
	mkt, err := ParseMarket(*marketName)
	if err != nil {
		logger.Error("invalid market", "market", *marketName, "err", err)
		return 2
	}
	if *maxPartBps < 0 || *maxPartBps > fixed.BpsDenom {
		logger.Error("invalid max-participation-bps", "value", *maxPartBps)
		return 2
	}

	initCash, err := fixed.CashFromInt(*initialKRW)
	if err != nil {
		logger.Error("invalid initial-krw", "err", err)
		return 2
	}

	preregHash, err := forward.SHA256File(*preregPath)
	if err != nil {
		logger.Error("hash prereg failed", "err", err)
		return 1
	}
	devStream, dataHash, err := LoadStreamJSONL(*streamPath)
	if err != nil {
		logger.Error("load stream failed", "err", err)
		return 1
	}

	var hs *timeline.Stream
	var holdoutHash string
	if strings.TrimSpace(*holdoutPath) != "" {
		hs, holdoutHash, err = LoadStreamJSONL(*holdoutPath)
		if err != nil {
			logger.Error("load holdout stream failed", "err", err)
			return 1
		}
	}

	req := court.TrialRequest{
		HypothesisID:    *hypothesisID,
		PreregSHA256:    preregHash,
		DataSHA256:      dataHash,
		HoldoutSHA256:   holdoutHash,
		TrialLogPath:    *trialLogPath,
		Stream:          devStream,
		StrategyFactory: factory,
		UnlockHoldout:   *unlockHoldout,
		HoldoutStream:   hs,
		Config: engine.RunConfig{
			Mode:                execution.ModeBacktest,
			InitialCash:         initCash,
			Costs:               instrument.DefaultKRXSchedule(mkt),
			IdleCashRateBps:     fixed.NewBps(*idleRateBps),
			FillDelayBars:       1,
			MaxParticipationBps: fixed.NewBps(*maxPartBps),
			HoldoutStart:        timeline.MakeDate(2025, time.January, 1),
		},
	}

	verdict, err := court.Judge(req)
	if err != nil {
		logger.Error("court judge failed", "err", err)
		return 1
	}
	fmt.Print(court.FormatVerdict(verdict))
	if *receiptOut != "" {
		b, err := court.MarshalVerdictJSON(verdict)
		if err != nil {
			logger.Error("marshal receipt failed", "err", err)
			return 1
		}
		if err := forward.WriteFileAtomic(*receiptOut, b, 0o600); err != nil {
			logger.Error("write receipt failed", "err", err)
			return 1
		}
	}
	if verdict.Status != court.StatusProvenValid {
		return 1
	}
	return 0
}
