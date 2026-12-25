package main

import (
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/signal"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	cryptoLotStepRaw  int64 = 1_000_000_000
	cryptoReserveBps  int64 = 600
	cryptoMinNotional int64 = 10
)

type cryptoFundingCarryStrat struct {
	window, periodsPerYear, maxAgeHours int
	feed                                stratFeedState
	op                                  signal.CausalOperator
}

type cryptoFundingCarrySnapshot struct {
	Feed stratFeedState `json:"feed"`
	Op   []byte         `json:"op"`
}

func newCryptoFundingCarryStrat() runtime.Strategy {
	return &cryptoFundingCarryStrat{window: 3, periodsPerYear: 1095, maxAgeHours: 24}
}

func (s *cryptoFundingCarryStrat) ensureInit() error {
	s.feed.ensureInit()
	if s.op != nil {
		return nil
	}
	op, err := signal.NewFundingCarry(s.window, s.periodsPerYear, time.Duration(s.maxAgeHours)*time.Hour)
	if err != nil {
		return err
	}
	s.op = op
	return nil
}

func (s *cryptoFundingCarryStrat) Ready() bool { return s.op != nil && s.op.Ready() }
func (s *cryptoFundingCarryStrat) CanonicalSpec() string {
	return fmt.Sprintf("crypto_funding_carry_v1(window=%d,ppy=%d,max_age_h=%d)", s.window, s.periodsPerYear, s.maxAgeHours)
}

func (s *cryptoFundingCarryStrat) OnFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	if err := s.ensureInit(); err != nil {
		return err
	}
	s.feed.onFact(ev.Value(), ev.AvailableTs(), view)
	return s.op.Step(ev, view)
}

func (s *cryptoFundingCarryStrat) OnWarmupFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	if err := s.OnFact(ev, view); err != nil {
		return err
	}
	if ev.Value().Kind == timeline.FactBar {
		s.feed.clearStep()
	}
	return nil
}

func (s *cryptoFundingCarryStrat) Snapshot() ([]byte, error) {
	if err := s.ensureInit(); err != nil {
		return nil, err
	}
	opData, err := s.op.Snapshot()
	if err != nil {
		return nil, err
	}
	return json.Marshal(cryptoFundingCarrySnapshot{Feed: s.feed, Op: opData})
}

func (s *cryptoFundingCarryStrat) Restore(data []byte) error {
	var snap cryptoFundingCarrySnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return err
	}
	s.feed = snap.Feed
	s.op = nil
	if err := s.ensureInit(); err != nil {
		return err
	}
	if len(snap.Op) > 0 {
		return s.op.Restore(snap.Op)
	}
	return nil
}

func cryptoPairSymbols() [2]string { return [2]string{"BTCUSDT", "ETHUSDT"} }

func (s *cryptoFundingCarryStrat) latestPrice(view runtime.PortfolioView, id spec.InstrumentID) (fixed.Int128, bool) {
	if px, _, ok := view.MarkPrice(id); ok && px.Sign() > 0 {
		return px, true
	}
	if bar, ok := s.feed.LatestBars[id]; ok && bar.Close.Sign() > 0 {
		return bar.Close, true
	}
	return fixed.Int128{}, false
}

func quantizeCryptoCarryQty(spotCap, perpCap, px fixed.Int128) (fixed.Int128, fixed.Int128, bool) {
	budget := spotCap
	if perpCap.Cmp(budget) < 0 {
		budget = perpCap
	}
	if budget.Sign() <= 0 || px.Sign() <= 0 {
		return fixed.Int128{}, fixed.Int128{}, false
	}
	resNum := fixed.Int128FromRaw(fixed.BpsDenom + cryptoReserveBps)
	resDen := fixed.Int128FromRaw(fixed.BpsDenom)
	effPx, err := px.MulDivCeil(resNum, resDen)
	if err != nil || effPx.Sign() <= 0 {
		return fixed.Int128{}, fixed.Int128{}, false
	}
	lotPx, err := effPx.MulDivCeil(fixed.Int128FromRaw(cryptoLotStepRaw), fixed.ScaleInt128)
	if err != nil || lotPx.Sign() <= 0 {
		return fixed.Int128{}, fixed.Int128{}, false
	}
	lotsRaw, err := budget.MulDivFloor(fixed.Int128FromRaw(1), lotPx)
	if err != nil {
		return fixed.Int128{}, fixed.Int128{}, false
	}
	lots, err := lotsRaw.RawToInt64()
	if err != nil || lots <= 0 {
		return fixed.Int128{}, fixed.Int128{}, false
	}
	qty := fixed.Int128FromRaw(lots * cryptoLotStepRaw)
	notional, err := qty.MulDivFloor(px, fixed.ScaleInt128)
	minNotional, _ := fixed.Int128FromInt(cryptoMinNotional)
	if err != nil || notional.Cmp(minNotional) < 0 {
		return fixed.Int128{}, fixed.Int128{}, false
	}
	reserved, err := qty.MulDivCeil(effPx, fixed.ScaleInt128)
	if err != nil || reserved.Sign() <= 0 {
		return fixed.Int128{}, fixed.Int128{}, false
	}
	return qty, reserved, true
}

func cryptoExitPair(view runtime.PortfolioView, spotID, perpID spec.InstrumentID, availUs int64) []runtime.Intent {
	var intents []runtime.Intent
	if lq := longPositionQty(view, spotID); lq.Sign() > 0 {
		intents = append(intents, buildIntent(intentBuildReq{
			id: spotID, realm: realmForInstrument(view, spotID), side: spec.SideSell,
			orderType: spec.OrderMarket, tif: spec.TIFGTC, qty: lq,
			reduce: true, intentID: "fc-exit-spot:" + spotID.NativeSymbol + ":" + strconv.FormatInt(availUs, 10),
		}))
	}
	if sq := shortPositionQty(view, perpID); sq.Sign() > 0 {
		intents = append(intents, buildIntent(intentBuildReq{
			id: perpID, realm: realmForInstrument(view, perpID), side: spec.SideBuy,
			orderType: spec.OrderMarket, tif: spec.TIFGTC, qty: sq,
			reduce: true, intentID: "fc-exit-perp:" + perpID.NativeSymbol + ":" + strconv.FormatInt(availUs, 10),
		}))
	}
	return intents
}

type cryptoCarryPairReq struct {
	availUs          int64
	view             runtime.PortfolioView
	sym              string
	carry            fixed.Int128
	hasCarry         bool
	spotCap, perpCap fixed.Int128
}

func (s *cryptoFundingCarryStrat) stepPair(req cryptoCarryPairReq) ([]runtime.Intent, fixed.Int128) {
	spotID := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketSpot, NativeSymbol: req.sym}
	perpID := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: req.sym}
	if hasWorkingOrder(req.view, spotID) || hasWorkingOrder(req.view, perpID) {
		return nil, fixed.Int128{}
	}
	spotLong := longPositionQty(req.view, spotID)
	perpShort := shortPositionQty(req.view, perpID)
	if spotLong.Sign() > 0 || perpShort.Sign() > 0 {
		if !s.op.Ready() || !req.hasCarry || req.carry.Sign() <= 0 {
			return cryptoExitPair(req.view, spotID, perpID, req.availUs), fixed.Int128{}
		}
		return nil, fixed.Int128{}
	}
	if !s.op.Ready() || !req.hasCarry || req.carry.Sign() <= 0 {
		return nil, fixed.Int128{}
	}
	spotPx, okSpot := s.latestPrice(req.view, spotID)
	perpPx, okPerp := s.latestPrice(req.view, perpID)
	if !okSpot || !okPerp {
		return nil, fixed.Int128{}
	}
	refPx := spotPx
	if perpPx.Cmp(refPx) > 0 {
		refPx = perpPx
	}
	qty, reserved, ok := quantizeCryptoCarryQty(req.spotCap, req.perpCap, refPx)
	if !ok {
		return nil, fixed.Int128{}
	}
	ts := strconv.FormatInt(req.availUs, 10)
	intents := []runtime.Intent{
		buildIntent(intentBuildReq{
			id: spotID, realm: realmForInstrument(req.view, spotID), side: spec.SideBuy,
			orderType: spec.OrderMarket, tif: spec.TIFGTC, qty: qty,
			intentID: "fc-enter-spot:" + req.sym + ":" + ts,
		}),
		buildIntent(intentBuildReq{
			id: perpID, realm: realmForInstrument(req.view, perpID), side: spec.SideSell,
			orderType: spec.OrderMarket, tif: spec.TIFGTC, qty: qty,
			intentID: "fc-enter-perp:" + req.sym + ":" + ts,
		}),
	}
	return intents, reserved
}

func cryptoFreeBudget(view runtime.PortfolioView, id spec.InstrumentID) (fixed.Int128, error) {
	realm := realmForInstrument(view, id)
	if id.MarketType == spec.MarketSpot {
		return view.Cash(realm, spec.AssetUSDT), nil
	}
	return view.FreeMargin(realm, spec.AssetUSDT)
}

func cryptoFlatPairCount(view runtime.PortfolioView, syms [2]string) int64 {
	flatCount := int64(0)
	for _, sym := range syms {
		spotID := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketSpot, NativeSymbol: sym}
		perpID := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: sym}
		if longPositionQty(view, spotID).IsZero() && shortPositionQty(view, perpID).IsZero() {
			flatCount++
		}
	}
	return max(flatCount, 1)
}

func (s *cryptoFundingCarryStrat) carryVector(availUs int64) (signal.QuantizedVector, error) {
	if !s.op.Ready() {
		return signal.QuantizedVector{}, nil
	}
	q, err := s.op.QuantizedValue(availUs, fixed.RoundTrunc)
	if err != nil {
		return signal.QuantizedVector{}, err
	}
	return q.Value(), nil
}

func (s *cryptoFundingCarryStrat) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	if err := s.ensureInit(); err != nil {
		return nil, err
	}
	defer s.feed.clearStep()
	carryVec, err := s.carryVector(availUs)
	if err != nil {
		return nil, err
	}
	syms := cryptoPairSymbols()
	flatCount := cryptoFlatPairCount(view, syms)
	spotBudget, _ := cryptoFreeBudget(view, spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketSpot, NativeSymbol: syms[0]})
	perpBudget, err := cryptoFreeBudget(view, spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: syms[0]})
	if err != nil {
		return nil, err
	}
	var intents []runtime.Intent
	for _, sym := range syms {
		perpID := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: sym}
		carry, hasCarry := carryVec.Get(perpID)
		div := fixed.Int128FromRaw(flatCount)
		spotSlot, _ := spotBudget.MulDivFloor(fixed.Int128FromRaw(1), div)
		perpSlot, _ := perpBudget.MulDivFloor(fixed.Int128FromRaw(1), div)
		legIntents, reserved := s.stepPair(cryptoCarryPairReq{
			availUs: availUs, view: view, sym: sym,
			carry: carry, hasCarry: hasCarry, spotCap: spotSlot, perpCap: perpSlot,
		})
		intents = append(intents, legIntents...)
		if reserved.Sign() > 0 {
			spotBudget, _ = spotBudget.Sub(reserved)
			perpBudget, _ = perpBudget.Sub(reserved)
			flatCount = max(flatCount-1, 1)
		}
	}
	return intents, nil
}
