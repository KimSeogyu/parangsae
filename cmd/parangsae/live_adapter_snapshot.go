package main

import (
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type liveAdapterOrderSnapshot struct {
	Symbol             string `json:"symbol"`
	Market             string `json:"market"`
	Side               string `json:"side"`
	TIF                string `json:"tif"`
	QtyTicks           int64  `json:"qty_ticks"`
	ExpectedPriceTicks int64  `json:"expected_price_ticks"`
	ReduceOnly         bool   `json:"reduce_only,omitempty"`
}

type liveAdapterSnapshot struct {
	Strategy       string                     `json:"strategy"`
	DecidedThrough timeline.Date              `json:"decided_through"`
	Peaks          map[string]int64           `json:"peaks,omitempty"`
	StoppedPeaks   map[string]int64           `json:"stopped_peaks,omitempty"`
	MonthlyPlan    *liveMonthlyPlanSnapshot   `json:"monthly_plan,omitempty"`
	Book           []liveAdapterOrderSnapshot `json:"book,omitempty"`
}

func liveAdapterSideLabel(side ledger.Side) (string, error) {
	switch side {
	case ledger.SideBuy:
		return "buy", nil
	case ledger.SideSell:
		return "sell", nil
	default:
		return "", fmt.Errorf("live adapter: invalid side %d", side)
	}
}

func liveAdapterTIFLabel(tif execution.TimeInForce) (string, error) {
	switch tif {
	case execution.TIFDay:
		return "DAY", nil
	case execution.TIFMOC:
		return "MOC", nil
	default:
		return "", fmt.Errorf("live adapter: unroutable tif %d", tif)
	}
}

func parseLiveAdapterSide(raw string) (ledger.Side, bool) {
	switch raw {
	case "buy":
		return ledger.SideBuy, true
	case "sell":
		return ledger.SideSell, true
	default:
		return 0, false
	}
}

func parseLiveAdapterTIF(raw string) (execution.TimeInForce, bool) {
	switch raw {
	case "DAY":
		return execution.TIFDay, true
	case "MOC":
		return execution.TIFMOC, true
	default:
		return 0, false
	}
}

func encodeLivePriceMap(in map[string]fixed.Price) map[string]int64 {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]int64, len(in))
	for k, v := range in {
		out[k] = v.Ticks()
	}
	return out
}

func decodeLivePriceMap(field string, in map[string]int64) (map[string]fixed.Price, error) {
	out := make(map[string]fixed.Price, len(in))
	for sym, ticks := range in {
		if sym == "" || sym != strings.TrimSpace(sym) || ticks <= 0 {
			return nil, fmt.Errorf("decode ledger snapshot: invalid adapter %s entry %q=%d", field, sym, ticks)
		}
		px, err := fixed.NewPrice(ticks)
		if err != nil {
			return nil, err
		}
		out[sym] = px
	}
	return out, nil
}

func encodeLiveAdapterOrder(o liveAdapterOrder) (liveAdapterOrderSnapshot, error) {
	mkt, err := FormatMarket(o.market)
	if err != nil {
		return liveAdapterOrderSnapshot{}, err
	}
	side, err := liveAdapterSideLabel(o.side)
	if err != nil {
		return liveAdapterOrderSnapshot{}, err
	}
	tif, err := liveAdapterTIFLabel(o.tif)
	if err != nil {
		return liveAdapterOrderSnapshot{}, err
	}
	return liveAdapterOrderSnapshot{
		Symbol: o.symbol, Market: mkt, Side: side, TIF: tif,
		QtyTicks: o.qty.Ticks(), ExpectedPriceTicks: o.expected.Ticks(), ReduceOnly: o.reduceOnly,
	}, nil
}

func encodeLiveAdapterState(st *liveAdapterState) (*liveAdapterSnapshot, error) {
	if st == nil {
		return nil, nil
	}
	snap := &liveAdapterSnapshot{
		Strategy:       st.strategy,
		DecidedThrough: st.decidedThrough,
		Peaks:          encodeLivePriceMap(st.path.peaks),
		StoppedPeaks:   encodeLivePriceMap(st.path.stoppedPeaks),
		MonthlyPlan:    encodeLiveMonthlyPlan(st.path.plan),
	}
	for _, o := range st.book {
		os, err := encodeLiveAdapterOrder(o)
		if err != nil {
			return nil, err
		}
		snap.Book = append(snap.Book, os)
	}
	return snap, nil
}

func decodeLiveAdapterOrder(i int, o liveAdapterOrderSnapshot) (liveAdapterOrder, error) {
	if opendart.ValidateKRXSymbol(o.Symbol) != nil {
		return liveAdapterOrder{}, fmt.Errorf("decode ledger snapshot: adapter book[%d] has invalid symbol %q", i, o.Symbol)
	}
	mkt, err := ParseMarket(o.Market)
	if err != nil || !instrument.IsKRXExchangeMarket(mkt) {
		return liveAdapterOrder{}, fmt.Errorf("decode ledger snapshot: adapter book[%d] has invalid market %q", i, o.Market)
	}
	side, ok := parseLiveAdapterSide(o.Side)
	if !ok {
		return liveAdapterOrder{}, fmt.Errorf("decode ledger snapshot: adapter book[%d] has invalid side %q", i, o.Side)
	}
	tif, ok := parseLiveAdapterTIF(o.TIF)
	if !ok {
		return liveAdapterOrder{}, fmt.Errorf("decode ledger snapshot: adapter book[%d] has invalid tif %q", i, o.TIF)
	}
	if o.QtyTicks <= 0 || o.QtyTicks%fixed.Scale != 0 || o.ExpectedPriceTicks <= 0 {
		return liveAdapterOrder{}, fmt.Errorf("decode ledger snapshot: adapter book[%d] has non-positive or fractional qty/price", i)
	}
	if o.ReduceOnly && side != ledger.SideSell {
		return liveAdapterOrder{}, fmt.Errorf("decode ledger snapshot: adapter book[%d] is a reduce-only buy", i)
	}
	qty, err := fixed.NewQty(o.QtyTicks)
	if err != nil {
		return liveAdapterOrder{}, err
	}
	px, err := fixed.NewPrice(o.ExpectedPriceTicks)
	if err != nil {
		return liveAdapterOrder{}, err
	}
	return liveAdapterOrder{symbol: o.Symbol, market: mkt, side: side, tif: tif, qty: qty, expected: px, reduceOnly: o.ReduceOnly}, nil
}

func decodeLiveAdapterState(snap *liveAdapterSnapshot) (*liveAdapterState, error) {
	if snap == nil {
		return nil, nil
	}
	if snap.Strategy == "" || snap.Strategy != strings.TrimSpace(snap.Strategy) {
		return nil, fmt.Errorf("decode ledger snapshot: invalid adapter strategy %q", snap.Strategy)
	}
	if snap.DecidedThrough.IsZero() || !instrument.IsKRXTradingDay(snap.DecidedThrough) {
		return nil, fmt.Errorf("decode ledger snapshot: adapter decided_through %q is not a KRX session", snap.DecidedThrough.ISO())
	}
	peaks, err := decodeLivePriceMap("peaks", snap.Peaks)
	if err != nil {
		return nil, err
	}
	stopped, err := decodeLivePriceMap("stopped_peaks", snap.StoppedPeaks)
	if err != nil {
		return nil, err
	}
	plan, err := decodeLiveMonthlyPlan(snap.MonthlyPlan, snap.DecidedThrough)
	if err != nil {
		return nil, err
	}
	st := &liveAdapterState{strategy: snap.Strategy, decidedThrough: snap.DecidedThrough, path: liveAdapterPathState{peaks: peaks, stoppedPeaks: stopped, plan: plan}}
	for i, o := range snap.Book {
		order, err := decodeLiveAdapterOrder(i, o)
		if err != nil {
			return nil, err
		}
		st.book = append(st.book, order)
	}
	return st, nil
}
