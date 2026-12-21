package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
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

type streamInputRow struct {
	Date         string `json:"date"`
	Symbol       string `json:"symbol"`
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

type tenderExchangeStrat struct {
	minDiscountBps int64
	held           map[string]timeline.Date
}

func (s *tenderExchangeStrat) Name() string { return "kr_tender_exchange_v1" }

func (s *tenderExchangeStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.held == nil {
		s.held = make(map[string]timeline.Date)
	}
	var orders []execution.OrderRequest
	led := ctx.Ledger()
	for sym, exitDate := range s.held {
		if !ctx.Date().Before(exitDate) {
			if pos := led.Positions[sym]; pos != nil && !pos.Qty.IsZero() {
				orders = append(orders, execution.OrderRequest{
					ClientOrderID: fmt.Sprintf("exit:%s:%s", sym, ctx.Date().Compact()),
					Symbol:        sym,
					Market:        instrument.MarketKRXKOSPI,
					Side:          ledger.SideSell,
					Type:          execution.OrderMarket,
					Qty:           pos.Qty,
					Date:          ctx.Date(),
					ReduceOnly:    true,
				})
				delete(s.held, sym)
			}
		}
	}
	for _, disc := range ctx.ActiveDisclosures() {
		doc, ok := disc.Payload.(tender.OfferDoc)
		if !ok || !doc.IsCash || doc.IsPreferred || doc.Condition != tender.ConditionUnconditionalFull {
			continue
		}
		if _, already := s.held[doc.StockCode]; already {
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
		budgetTicks := led.Cash.Ticks() / 5
		shares := budgetTicks / bar.RawClose.Ticks()
		if shares <= 0 {
			continue
		}
		qty, err := fixed.QtyFromInt(shares)
		if err != nil {
			continue
		}
		exitDt := instrument.AddKRXTradingDays(doc.EndDate, -3)
		if exitDt.IsZero() || !exitDt.After(ctx.Date()) {
			exitDt = instrument.AddKRXTradingDays(ctx.Date(), 5)
		}
		s.held[doc.StockCode] = exitDt
		orders = append(orders, execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("entry:%s:%s", doc.StockCode, doc.RceptNo),
			Symbol:        doc.StockCode,
			Market:        instrument.MarketKRXKOSPI,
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
	held map[string]timeline.Date
}

func (s *rightsExchangeStrat) Name() string { return "kr_rights_exrights_v1" }

func (s *rightsExchangeStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.held == nil {
		s.held = make(map[string]timeline.Date)
	}
	var orders []execution.OrderRequest
	led := ctx.Ledger()
	for sym, exitDate := range s.held {
		if !ctx.Date().Before(exitDate) {
			if pos := led.Positions[sym]; pos != nil && !pos.Qty.IsZero() {
				orders = append(orders, execution.OrderRequest{
					ClientOrderID: fmt.Sprintf("rights-exit:%s:%s", sym, ctx.Date().Compact()),
					Symbol:        sym,
					Market:        instrument.MarketKRXKOSPI,
					Side:          ledger.SideSell,
					Type:          execution.OrderMarket,
					Qty:           pos.Qty,
					Date:          ctx.Date(),
					ReduceOnly:    true,
				})
				delete(s.held, sym)
			}
		}
	}
	for _, disc := range ctx.ActiveDisclosures() {
		doc, ok := disc.Payload.(rights.RightsOfferingDoc)
		if !ok || doc.Method != rights.MethodShareholderAllotment || doc.ExRightsDate.IsZero() {
			continue
		}
		if ctx.Date() != doc.ExRightsDate {
			continue
		}
		if _, already := s.held[doc.StockCode]; already {
			continue
		}
		bar, hasBar := ctx.LatestBar(doc.StockCode)
		if !hasBar || bar.RawClose.IsZero() {
			continue
		}
		budgetTicks := led.Cash.Ticks() / 5
		shares := budgetTicks / bar.RawClose.Ticks()
		if shares <= 0 {
			continue
		}
		qty, err := fixed.QtyFromInt(shares)
		if err != nil {
			continue
		}
		s.held[doc.StockCode] = instrument.AddKRXTradingDays(doc.ExRightsDate, 5)
		orders = append(orders, execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("rights-entry:%s:%s", doc.StockCode, doc.RceptNo),
			Symbol:        doc.StockCode,
			Market:        instrument.MarketKRXKOSPI,
			Side:          ledger.SideBuy,
			Type:          execution.OrderMarket,
			Qty:           qty,
			ExpectedPrice: bar.RawClose,
			Date:          ctx.Date(),
		})
	}
	return orders, nil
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
					Date: dt, Symbol: r.Symbol, Market: instrument.MarketKRXKOSPI,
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
	m, err := forward.RecordTrial(*trialLogPath, forward.TrialRecord{
		HypothesisID: *hypothesisID,
		PreregSHA256: preregHash,
		DataSHA256:   dataHash,
		Status:       "RUNNING",
		Date:         time.Now().UTC().Format("2006-01-02"),
	})
	if err != nil {
		logger.Error("record trial failed", "err", err)
		return 1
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
	req := court.TrialRequest{
		HypothesisID:      *hypothesisID,
		PreregSHA256:      preregHash,
		CumulativeTrialsM: m,
		Stream:            devStream,
		StrategyFactory:   factory,
		Config: engine.RunConfig{
			Mode:            execution.ModeBacktest,
			InitialCash:     initCash,
			Costs:           instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
			IdleCashRateBps: fixed.NewBps(*idleRateBps),
			FillDelayBars:   1,
			HoldoutStart:    timeline.MakeDate(2025, time.January, 1),
		},
	}
	if *unlockHoldout && *holdoutPath != "" {
		hs, _, err := loadStreamJSON(*holdoutPath)
		if err != nil {
			logger.Error("load holdout stream failed", "err", err)
			return 1
		}
		tok, err := engine.NewHoldoutUnlockToken(preregHash, *hypothesisID)
		if err != nil {
			logger.Error("unlock token failed", "err", err)
			return 1
		}
		req.HoldoutStream = hs
		req.HoldoutToken = tok
	}

	verdict, err := court.Judge(req)
	if err != nil {
		logger.Error("court judge failed", "err", err)
		return 1
	}
	fmt.Print(court.FormatVerdict(verdict))
	if *receiptOut != "" {
		b, _ := json.MarshalIndent(verdict, "", "  ")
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
