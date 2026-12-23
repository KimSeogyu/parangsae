package strategy

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/timeline"
)

type stubSource struct {
	date    timeline.Date
	dt      timeline.DecisionTime
	cash    fixed.Cash
	equity  fixed.Cash
	pos     map[string]fixed.Qty
	marks   map[string]fixed.Price
	bars    map[string]intpit.MarketBar
	step    []intpit.MarketBar
	pending map[string]bool
	series  map[string]intpit.SeriesRecord
}

func (s *stubSource) Date() timeline.Date                 { return s.date }
func (s *stubSource) DecisionTime() timeline.DecisionTime { return s.dt }
func (s *stubSource) Cash() fixed.Cash                    { return s.cash }
func (s *stubSource) Equity() (fixed.Cash, error)         { return s.equity, nil }
func (s *stubSource) PositionQty(sym string) fixed.Qty    { return s.pos[sym] }
func (s *stubSource) HeldSymbols() []string               { return []string{"069500"} }
func (s *stubSource) Mark(sym string) (fixed.Price, bool) { p, ok := s.marks[sym]; return p, ok }
func (s *stubSource) LatestBar(s2 string) (intpit.MarketBar, bool) {
	b, ok := s.bars[s2]
	return b, ok
}
func (s *stubSource) StepBars() []intpit.MarketBar    { return s.step }
func (s *stubSource) HasPendingOrder(sym string) bool { return s.pending[sym] }
func (s *stubSource) LatestSeries(ser, sym string) (intpit.SeriesRecord, bool) {
	r, ok := s.series[ser+":"+sym]
	return r, ok
}

func TestOrderBuildersRejectBadFloats(t *testing.T) {
	bad := []float64{math.NaN(), math.Inf(1), math.Inf(-1), 0, -5}
	for _, v := range bad {
		if _, err := PriceFromFloat(v); !errors.Is(err, ErrInvalidOrderInput) {
			t.Fatalf("PriceFromFloat(%v) = %v want ErrInvalidOrderInput", v, err)
		}
		if _, err := QtyFromFloat(v); !errors.Is(err, ErrInvalidOrderInput) {
			t.Fatalf("QtyFromFloat(%v) = %v want ErrInvalidOrderInput", v, err)
		}
	}
	if _, err := MarketBuy("", 1); !errors.Is(err, ErrInvalidOrderInput) {
		t.Fatal("empty symbol should error")
	}
	if _, err := MarketSell("AAPL", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := LimitBuy("AAPL", 1, 150.25); err != nil {
		t.Fatal(err)
	}
	if _, err := LimitSell("AAPL", 1, 155.5); err != nil {
		t.Fatal(err)
	}
}

func TestContextTargetSharesAndRebalance(t *testing.T) {
	d := timeline.MakeDate(2024, time.May, 2)
	p1, _ := fixed.PriceFromInt(10_000)
	p2, _ := fixed.PriceFromInt(20_000)
	q1, _ := fixed.QtyFromInt(100)
	c1, _ := fixed.CashFromInt(1_000_000)
	eq, _ := fixed.CashFromInt(2_000_000)
	src := &stubSource{
		date:    d,
		dt:      timeline.NewDecisionTime(d.KSTMarketCloseMicros()),
		cash:    c1,
		equity:  eq,
		pos:     map[string]fixed.Qty{"069500": q1},
		marks:   map[string]fixed.Price{"069500": p1, "114800": p2},
		bars:    map[string]intpit.MarketBar{"069500": {Date: d, Symbol: "069500", Market: instrument.MarketKRXETF, RawClose: p1, VerifiedRaw: true}, "114800": {Date: d, Symbol: "114800", Market: instrument.MarketKRXETF, RawClose: p2, VerifiedRaw: true}},
		step:    []intpit.MarketBar{{Date: d, Symbol: "069500", Market: instrument.MarketKRXETF, RawClose: p1, VerifiedRaw: true}},
		pending: map[string]bool{},
		series:  map[string]intpit.SeriesRecord{"VKOSPI:": {Date: d, Series: "VKOSPI", Unit: intpit.UnitIndex, Value: 1850, ScaleExp: -2, AvailableTs: timeline.NewAvailableTs(d.KSTMarketCloseMicros())}},
	}
	ctx := NewContext(ContextBindings{
		Date:            func() timeline.Date { return src.Date() },
		DecisionTime:    func() timeline.DecisionTime { return src.DecisionTime() },
		Cash:            func() fixed.Cash { return src.Cash() },
		Equity:          func() (fixed.Cash, error) { return src.Equity() },
		PositionQty:     src.PositionQty,
		HeldSymbols:     src.HeldSymbols,
		Mark:            src.Mark,
		LatestBar:       src.LatestBar,
		StepBars:        src.StepBars,
		HasPendingOrder: src.HasPendingOrder,
		LatestSeries:    src.LatestSeries,
	})
	if ctx.Date() != d || ctx.Cash() != 1_000_000 || ctx.CashFixed() != c1 {
		t.Fatal("context scalar mismatch")
	}
	if v, ok := ctx.Series("VKOSPI", ""); !ok || math.Abs(v-18.5) > 1e-9 {
		t.Fatalf("Series got %v, %v", v, ok)
	}
	if len(ctx.StepBars()) != 1 {
		t.Fatal("StepBars mismatch")
	}
	ord, ok, err := TargetShares(ctx, "069500", 80)
	if err != nil || !ok || ord.Side != SideSell || !ord.ReduceOnly {
		t.Fatalf("TargetShares got (%+v, %v, %v)", ord, ok, err)
	}
	orders, err := RebalanceWeights(ctx, map[string]float64{"069500": 0.25, "114800": 0.50})
	if err != nil || len(orders) != 2 {
		t.Fatalf("RebalanceWeights got (%+v, %v)", orders, err)
	}
	if orders[0].Side != SideSell || orders[1].Side != SideBuy {
		t.Fatalf("expected sell-first order: %+v", orders)
	}
}

func TestNewBarFact(t *testing.T) {
	d := timeline.MakeDate(2024, time.May, 2)
	f, err := NewBarFact(1, Bar{
		Date:        d,
		Symbol:      "AAPL",
		Market:      instrument.MarketUS,
		Open:        180,
		High:        182,
		Low:         179,
		Close:       181,
		PrevClose:   179.5,
		Volume:      1000,
		VerifiedRaw: true,
	})
	if err != nil || f.Kind != timeline.FactBar || f.Symbol != "AAPL" {
		t.Fatalf("NewBarFact got (%+v, %v)", f, err)
	}
}
