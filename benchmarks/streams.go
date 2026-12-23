package benchmarks

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/data"
	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/strategy"
	"github.com/KimSeogyu/parangsae/timeline"
)

const l2StepMicros = 1_000_000

type barFactSpec struct {
	seq    uint64
	date   timeline.Date
	symIdx int
	step   int
	market instrument.Market
}

// BuildBarStream builds a deterministic multi-symbol daily OHLCV stream.
func BuildBarStream(symbols, steps int, market instrument.Market) (*timeline.Stream, error) {
	if symbols <= 0 || steps <= 0 {
		return nil, errors.New("benchmarks: symbols and steps must be positive")
	}
	if market == 0 {
		market = instrument.MarketUS
	}
	facts := make([]timeline.Fact, 0, symbols*steps)
	curDate := timeline.MakeDate(2024, time.January, 2)
	seq := uint64(0)
	for step := range steps {
		curDate = nextWeekday(curDate, step > 0)
		for symIdx := range symbols {
			seq++
			f, err := syntheticBarFact(barFactSpec{
				seq:    seq,
				date:   curDate,
				symIdx: symIdx,
				step:   step,
				market: market,
			})
			if err != nil {
				return nil, err
			}
			facts = append(facts, f)
		}
	}
	return timeline.NewStream(facts)
}

func nextWeekday(d timeline.Date, advance bool) timeline.Date {
	if advance {
		d = d.AddDays(1)
	}
	for d.Weekday() == time.Saturday || d.Weekday() == time.Sunday {
		d = d.AddDays(1)
	}
	return d
}

func syntheticBarFact(sp barFactSpec) (timeline.Fact, error) {
	sym := fmt.Sprintf("SYM%03d", sp.symIdx+1)
	wave := float64(((sp.step + sp.symIdx*3) % 11) - 5)
	base := 100.0 + float64(sp.symIdx)*5.0 + float64(sp.step)*0.05 + wave*0.4
	return strategy.NewBarFact(sp.seq, strategy.Bar{
		Date:        sp.date,
		Symbol:      sym,
		Market:      sp.market,
		Open:        base,
		High:        base + 1.5,
		Low:         base - 1.2,
		Close:       base + 0.3,
		PrevClose:   base - 0.1,
		Volume:      1_000_000,
		VerifiedRaw: true,
	})
}

// BuildL2Stream builds a deterministic L2 order book snapshot and delta stream.
func BuildL2Stream(steps int, market instrument.Market) (*timeline.Stream, error) {
	if steps < 2 {
		return nil, errors.New("benchmarks: L2 steps must be at least 2")
	}
	if market == 0 {
		market = instrument.MarketUS
	}
	mktName, err := instrument.FormatMarket(market)
	if err != nil {
		return nil, err
	}
	startUs := int64(timeline.MakeDate(2024, time.January, 2).USMarketOpenMicros())
	var sb strings.Builder
	var prevBid, prevAsk float64
	for i := range steps {
		bid := 100.0 + float64(i%5)*0.05
		ask := bid + 0.10
		appendL2StepJSON(&sb, l2StepSpec{
			mktName:  mktName,
			seq:      i + 1,
			tsUs:     startUs + int64(i)*l2StepMicros,
			bid:      bid,
			ask:      ask,
			prevBid:  prevBid,
			prevAsk:  prevAsk,
			hasPrior: i > 0,
		})
		prevBid = bid
		prevAsk = ask
	}
	return data.LoadOrderBookL2JSONL(strings.NewReader(sb.String()), "AAPL", market)
}

type l2StepSpec struct {
	mktName  string
	seq      int
	tsUs     int64
	bid      float64
	ask      float64
	prevBid  float64
	prevAsk  float64
	hasPrior bool
}

func appendL2StepJSON(sb *strings.Builder, sp l2StepSpec) {
	bidsJSON := fmt.Sprintf(`{"price":"%.2f","qty":"50"},{"price":"%.2f","qty":"100"}`, sp.bid, sp.bid-0.10)
	asksJSON := fmt.Sprintf(`{"price":"%.2f","qty":"50"},{"price":"%.2f","qty":"100"}`, sp.ask, sp.ask+0.10)
	if sp.hasPrior {
		bidsJSON = fmt.Sprintf(`{"price":"%.2f","qty":"0"},{"price":"%.2f","qty":"0"},%s`, sp.prevBid, sp.prevBid-0.10, bidsJSON)
		asksJSON = fmt.Sprintf(`{"price":"%.2f","qty":"0"},{"price":"%.2f","qty":"0"},%s`, sp.prevAsk, sp.prevAsk+0.10, asksJSON)
	}
	fmt.Fprintf(
		sb,
		`{"symbol":"AAPL","market":%q,"is_snapshot":%t,"sequence":%d,"timestamp_us":%d,"bids":[%s],"asks":[%s]}`+"\n",
		sp.mktName, !sp.hasPrior, sp.seq, sp.tsUs, bidsJSON, asksJSON,
	)
}

type equalRebalanceStrat struct {
	step int
}

func (*equalRebalanceStrat) Name() string {
	return "bench_equal_rebalance"
}

func (s *equalRebalanceStrat) OnBar(ctx *strategy.Context) ([]strategy.Order, error) {
	cur := s.step
	s.step++
	if cur%20 != 0 {
		return nil, nil
	}
	bars := ctx.StepBars()
	if len(bars) == 0 {
		return nil, nil
	}
	w := make(map[string]float64, len(bars))
	share := 0.9 / float64(len(bars))
	for _, b := range bars {
		w[b.Symbol] = share
	}
	return strategy.RebalanceWeights(ctx, w)
}

// NewRebalanceStrategy returns a deterministic multi-symbol equal-weight rebalance strategy.
func NewRebalanceStrategy() strategy.Strategy {
	return &equalRebalanceStrat{}
}

type l2BookPingPongStrat struct {
	step int
}

func (*l2BookPingPongStrat) Name() string {
	return "bench_l2_pingpong"
}

func (s *l2BookPingPongStrat) OnBar(ctx *strategy.Context) ([]strategy.Order, error) {
	s.step++
	if ctx.HasPendingOrder("AAPL") {
		return nil, nil
	}
	ob, ok := ctx.OrderBook("AAPL")
	if !ok || len(ob.Bids) == 0 || len(ob.Asks) == 0 {
		return nil, nil
	}
	pos := ctx.PositionQty("AAPL")
	if pos <= 0 {
		return []strategy.Order{mustIOCLimit(strategy.IOCLimitBuy("AAPL", 10, ob.Asks[0].Price+0.50))}, nil
	}
	ord := mustIOCLimit(strategy.IOCLimitSell("AAPL", pos, ob.Bids[0].Price-0.50))
	ord.ReduceOnly = true
	return []strategy.Order{ord}, nil
}

func mustIOCLimit(ord strategy.Order, err error) strategy.Order {
	if err != nil {
		return strategy.Order{}
	}
	return ord
}

// NewL2BookStrategy returns a deterministic L2 order book crossing strategy.
func NewL2BookStrategy() strategy.Strategy {
	return &l2BookPingPongStrat{}
}
