package main

import (
	"encoding/json"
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

type streamInputRow struct {
	Date         string `json:"date"`
	Symbol       string `json:"symbol"`
	Market       string `json:"market,omitempty"`
	Kind         string `json:"kind"`
	RawOpenWon   int64  `json:"raw_open_won,omitempty"`
	RawHighWon   int64  `json:"raw_high_won,omitempty"`
	RawLowWon    int64  `json:"raw_low_won,omitempty"`
	RawCloseWon  int64  `json:"raw_close_won,omitempty"`
	PrevCloseWon int64  `json:"prev_close_won,omitempty"`
	AdjCloseWon  int64  `json:"adj_close_won,omitempty"`
	Volume       int64  `json:"volume,omitempty"`
	VerifiedRaw  bool   `json:"verified_raw,omitempty"`
	RceptNo      string `json:"rcept_no,omitempty"`
	Supersedes   string `json:"supersedes,omitempty"`
	ReportName   string `json:"report_name,omitempty"`
	PlainText    string `json:"plain_text,omitempty"`
}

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
	pendingRcept   map[string]string
	filledRcepts   map[string]bool
}

func (s *tenderExchangeStrat) Name() string { return "kr_tender_exchange_v1" }

func (s *tenderExchangeStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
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
	for _, disc := range ctx.ActiveDisclosures() {
		doc, ok := disc.Payload.(tender.OfferDoc)
		if !ok || !doc.IsCash || doc.IsPreferred || doc.Condition != tender.ConditionUnconditionalFull {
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
		if !hasBar || bar.RawClose.IsZero() {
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
		if exitDt.IsZero() || !exitDt.After(ctx.Date()) {
			exitDt = instrument.AddKRXTradingDays(ctx.Date(), 5)
		}
		s.targetExit[doc.StockCode] = exitDt
		s.pendingRcept[doc.StockCode] = doc.RceptNo
		orders = append(orders, execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("entry:%s:%s:%d", doc.StockCode, doc.RceptNo, ctx.DecisionTime().Micros()),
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
		if !ok || doc.Method != rights.MethodShareholderAllotment || doc.ExRightsDate.IsZero() {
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
		if !hasBar || bar.RawClose.IsZero() {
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

func parseStreamMarket(raw string) instrument.Market {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "KOSDAQ", "KRX_KOSDAQ":
		return instrument.MarketKRXKOSDAQ
	case "US":
		return instrument.MarketUS
	default:
		return instrument.MarketKRXKOSPI
	}
}

func loadStreamJSON(path string) (*timeline.Stream, string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	var rows []streamInputRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, "", err
	}
	facts := make([]timeline.Fact, 0, len(rows))
	for i, r := range rows {
		dt, err := timeline.ParseDate(r.Date)
		if err != nil {
			continue
		}
		ts := timeline.Timestamps{
			Event:     timeline.NewEventTs(dt.KSTMarketCloseMicros()),
			Available: timeline.NewAvailableTs(dt.KSTMarketCloseMicros()),
			Received:  timeline.NewReceivedTs(dt.KSTMarketCloseMicros()),
		}
		switch r.Kind {
		case "bar":
			po, _ := fixed.PriceFromInt(r.RawOpenWon)
			ph, _ := fixed.PriceFromInt(r.RawHighWon)
			pl, _ := fixed.PriceFromInt(r.RawLowWon)
			pc, _ := fixed.PriceFromInt(r.RawCloseWon)
			pp, _ := fixed.PriceFromInt(r.PrevCloseWon)
			pa, _ := fixed.PriceFromInt(r.AdjCloseWon)
			qv, _ := fixed.QtyFromInt(r.Volume)
			facts = append(facts, timeline.Fact{
				TS: ts, Seq: uint64(i + 1), Symbol: r.Symbol, Kind: timeline.FactBar,
				Payload: pit.MarketBar{
					Date: dt, Symbol: r.Symbol, Market: parseStreamMarket(r.Market),
					RawOpen: po, RawHigh: ph, RawLow: pl, RawClose: pc, PrevClose: pp, AdjClose: pa,
					Volume: qv, IsHalted: r.RawOpenWon == 0 || r.Volume == 0, VerifiedRaw: r.VerifiedRaw,
				},
			})
		case "tender":
			doc, err := tender.ParseOfferDoc(r.RceptNo, r.Date, r.Symbol, "", r.ReportName, r.PlainText)
			if err != nil {
				continue
			}
			facts = append(facts, timeline.Fact{
				TS: ts, Seq: uint64(i + 1), Symbol: r.Symbol, Kind: timeline.FactDisclosure,
				Payload: pit.DisclosureRecord{
					RceptNo: r.RceptNo, Supersedes: r.Supersedes, StockCode: r.Symbol,
					ReportName: r.ReportName, EventTs: ts.Event, AvailableTs: ts.Available, Payload: doc,
				},
			})
		case "rights":
			doc, err := rights.ParseRightsDoc(r.RceptNo, r.Date, r.Symbol, "", r.ReportName, r.PlainText)
			if err != nil {
				continue
			}
			facts = append(facts, timeline.Fact{
				TS: ts, Seq: uint64(i + 1), Symbol: r.Symbol, Kind: timeline.FactDisclosure,
				Payload: pit.DisclosureRecord{
					RceptNo: r.RceptNo, Supersedes: r.Supersedes, StockCode: r.Symbol,
					ReportName: r.ReportName, EventTs: ts.Event, AvailableTs: ts.Available, Payload: doc,
				},
			})
		}
	}
	s, err := timeline.NewStream(facts)
	if err != nil {
		return nil, "", err
	}
	return s, forward.SHA256Bytes(raw), nil
}

func runCourt(args []string) int {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	fs := flag.NewFlagSet("court", flag.ContinueOnError)
	strategyName := fs.String("strategy", "tender", "strategy: tender | rights")
	hypothesisID := fs.String("hypothesis", "", "unique hypothesis id")
	preregPath := fs.String("prereg", "", "path to frozen preregistration markdown")
	streamPath := fs.String("stream", "", "path to dev bitemporal fact stream JSON")
	holdoutPath := fs.String("holdout-stream", "", "optional sealed holdout stream JSON")
	unlockHoldout := fs.Bool("unlock-holdout", false, "single-shot holdout unlock")
	trialLogPath := fs.String("trial-log", "./data/trials.jsonl", "append-only trial counter log")
	receiptOut := fs.String("receipt-out", "", "optional path to save verdict JSON receipt")
	initialKRW := fs.Int64("initial-krw", 100_000_000, "initial cash in KRW")
	idleRateBps := fs.Int64("idle-rate-bps", 300, "risk-free idle cash parking rate in bps")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	if *hypothesisID == "" || *preregPath == "" || *streamPath == "" {
		logger.Error("required flags: --hypothesis, --prereg, --stream")
		return 2
	}
	if *unlockHoldout && strings.TrimSpace(*holdoutPath) == "" {
		logger.Error("--holdout-stream is required when --unlock-holdout is set")
		return 2
	}

	var factory func() engine.Strategy
	switch *strategyName {
	case "tender":
		factory = func() engine.Strategy { return &tenderExchangeStrat{minDiscountBps: 100} }
	case "rights":
		factory = func() engine.Strategy { return &rightsExchangeStrat{} }
	default:
		logger.Error("unknown strategy", "strategy", *strategyName)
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
	devStream, dataHash, err := loadStreamJSON(*streamPath)
	if err != nil {
		logger.Error("load stream failed", "err", err)
		return 1
	}

	var hs *timeline.Stream
	var holdoutHash string
	if strings.TrimSpace(*holdoutPath) != "" {
		hs, holdoutHash, err = loadStreamJSON(*holdoutPath)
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
			Mode:            execution.ModeBacktest,
			InitialCash:     initCash,
			Costs:           instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
			IdleCashRateBps: fixed.NewBps(*idleRateBps),
			FillDelayBars:   1,
			HoldoutStart:    timeline.MakeDate(2025, time.January, 1),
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
