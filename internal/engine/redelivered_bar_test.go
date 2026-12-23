package engine

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	redeliveryHour   = timeline.UtcMicros(3_600_000_000)
	redeliveryMinute = timeline.UtcMicros(60_000_000)
)

var (
	redeliveryD0 = timeline.MakeDate(2024, time.September, 25)
	redeliveryD1 = timeline.MakeDate(2024, time.September, 26)
	redeliveryD2 = timeline.MakeDate(2024, time.September, 27)
	redeliveryD3 = timeline.MakeDate(2024, time.September, 30)
)

func redeliveryBar(t *testing.T, d timeline.Date, vol int64) timeline.Fact {
	t.Helper()
	return wp7Bar(t, d, "950110", instrument.MarketKRXKOSDAQ, 4_000, 4_100, 3_950, 4_050, 4_000, vol)
}

func deliverLater(f timeline.Fact, lag timeline.UtcMicros) timeline.Fact {
	av := f.TS.Available.Micros() + lag
	f.TS.Available = timeline.NewAvailableTs(av)
	f.TS.Received = timeline.NewReceivedTs(av)
	f.Seq++
	return f
}

func editBar(t *testing.T, f timeline.Fact, edit func(*pit.MarketBar)) timeline.Fact {
	t.Helper()
	bar, ok := f.Payload.(pit.MarketBar)
	if !ok {
		t.Fatalf("fact payload is %T, want pit.MarketBar", f.Payload)
	}
	edit(&bar)
	f.Payload = bar
	return f
}

func redeliveryBuy(t *testing.T, typ execution.OrderType, tif execution.TimeInForce, qty int64) execution.OrderRequest {
	t.Helper()
	req := execution.OrderRequest{ClientOrderID: "buy", Symbol: "950110", Market: instrument.MarketKRXKOSDAQ, Side: ledger.SideBuy, Type: typ, TIF: tif, Qty: wp7Q(t, qty)}
	if typ == execution.OrderLimit {
		req.LimitPrice = wp7P(t, 4_100)
	}
	return req
}

func runFirstDecisionOrder(t *testing.T, cfg RunConfig, req execution.OrderRequest, facts ...timeline.Fact) (*RunResult, error) {
	t.Helper()
	cfg.Mode = execution.ModeBacktest
	cfg.InitialCash, _ = fixed.CashFromInt(100_000_000)
	cfg.Costs = instrument.DefaultKRXSchedule(instrument.MarketKRXKOSDAQ)
	submitted := false
	return Run(mustStream(t, facts), &funcStrat{
		name: "first_decision_order",
		fn: func(*CausalContext) ([]execution.OrderRequest, error) {
			if submitted {
				return nil, nil
			}
			submitted = true
			return []execution.OrderRequest{req}, nil
		},
	}, cfg)
}

func requireFilledShares(t *testing.T, res *RunResult, err error, want map[timeline.Date]int64) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[timeline.Date]int64)
	for _, f := range res.Fills {
		got[f.Date] += f.Qty.Ticks()
	}
	if len(got) != len(want) {
		t.Fatalf("fill dates: got %v want %v (fills=%+v)", got, want, res.Fills)
	}
	for d, shares := range want {
		if got[d] != shares*fixed.Scale {
			t.Fatalf("filled on %s: got %s shares want %d (fills=%+v)", d.ISO(), fixed.FormatDecimal(got[d]), shares, res.Fills)
		}
	}
}

func TestRedeliveredBarNeverFillsPastItsVolume(t *testing.T) {
	submit := redeliveryBar(t, redeliveryD0, 10_000)
	bar := redeliveryBar(t, redeliveryD1, 400)
	next := redeliveryBar(t, redeliveryD2, 10)
	openUs := redeliveryD1.KSTMarketOpenMicros()
	withStart := func(f timeline.Fact, us timeline.UtcMicros) timeline.Fact {
		return editBar(t, f, func(b *pit.MarketBar) { b.BarStartUs = us })
	}
	minuteBar := editBar(t, bar, func(b *pit.MarketBar) { b.Interval = instrument.Interval1M })
	later := deliverLater(bar, redeliveryHour)
	gtcBuy := redeliveryBuy(t, execution.OrderLimit, execution.TIFGTC, 612)

	cases := []struct {
		name         string
		capBps       int64
		first        timeline.Fact
		redelivered  []timeline.Fact
		onD1, onNext int64
	}{
		{name: "control_single_delivery", first: bar, onD1: 400, onNext: 10},
		{name: "one_hour_later", first: bar, redelivered: []timeline.Fact{later}, onD1: 400, onNext: 10},
		{name: "control_single_delivery_under_ten_percent_cap", capBps: 1_000, first: bar, onD1: 40, onNext: 1},
		{name: "one_hour_later_under_ten_percent_cap", capBps: 1_000, first: bar, redelivered: []timeline.Fact{later}, onD1: 40, onNext: 1},
		{name: "same_available_ts", first: bar, redelivered: []timeline.Fact{deliverLater(bar, 0)}, onD1: 400, onNext: 10},
		{name: "after_the_next_session_bar", first: bar, redelivered: []timeline.Fact{deliverLater(bar, 26*redeliveryHour)}, onD1: 400, onNext: 10},
		{name: "corrected_volume", first: bar, redelivered: []timeline.Fact{editBar(t, later, func(b *pit.MarketBar) { b.Volume = wp7Q(t, 900) })}, onD1: 400, onNext: 10},
		{name: "daily_bar_with_explicit_open_start", first: bar, redelivered: []timeline.Fact{withStart(later, openUs)}, onD1: 400, onNext: 10},
		{name: "daily_bar_with_shifted_start", first: bar, redelivered: []timeline.Fact{withStart(later, openUs+redeliveryMinute)}, onD1: 400, onNext: 10},
		{name: "minute_bar_with_explicit_open_start", first: minuteBar, redelivered: []timeline.Fact{withStart(deliverLater(minuteBar, redeliveryHour), openUs)}, onD1: 400, onNext: 10},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := RunConfig{FillDelayBars: 1, MaxParticipationBps: fixed.NewBps(tc.capBps)}
			facts := append([]timeline.Fact{submit, tc.first, next}, tc.redelivered...)
			res, err := runFirstDecisionOrder(t, cfg, gtcBuy, facts...)
			requireFilledShares(t, res, err, map[timeline.Date]int64{redeliveryD1: tc.onD1, redeliveryD2: tc.onNext})
		})
	}
}

func TestRedeliveredBarDoesNotCountAsAFillDelayBar(t *testing.T) {
	cfg := RunConfig{FillDelayBars: 2}
	buy := redeliveryBuy(t, execution.OrderMarket, execution.TIFDay, 50)
	bar := redeliveryBar(t, redeliveryD1, 400)
	facts := []timeline.Fact{redeliveryBar(t, redeliveryD0, 10_000), bar, redeliveryBar(t, redeliveryD2, 400), redeliveryBar(t, redeliveryD3, 400)}

	res, err := runFirstDecisionOrder(t, cfg, buy, facts...)
	requireFilledShares(t, res, err, map[timeline.Date]int64{redeliveryD2: 50})

	res, err = runFirstDecisionOrder(t, cfg, buy, append(facts, deliverLater(bar, redeliveryHour))...)
	requireFilledShares(t, res, err, map[timeline.Date]int64{redeliveryD2: 50})
}

func TestRedeliveredBarNeverAutoCoversPastItsVolume(t *testing.T) {
	expiry := timeline.MakeDate(2024, time.October, 10)
	cfg := RunConfig{FillDelayBars: 1, AllowShort: true, ShortMaturityDays: 5}
	short := redeliveryBuy(t, execution.OrderMarket, execution.TIFDay, 100)
	short.Side = ledger.SideSell
	short.LocateID = "LOC-1"
	thin := redeliveryBar(t, expiry, 40)
	facts := []timeline.Fact{redeliveryBar(t, redeliveryD0, 100_000), redeliveryBar(t, redeliveryD1, 100_000), thin}

	res, err := runFirstDecisionOrder(t, cfg, short, facts...)
	requireFilledShares(t, res, err, map[timeline.Date]int64{redeliveryD1: 100, expiry: 40})

	for name, lag := range map[string]timeline.UtcMicros{"same_available_ts": 0, "one_hour_later": redeliveryHour} {
		t.Run(name, func(t *testing.T) {
			res, err := runFirstDecisionOrder(t, cfg, short, append(facts[:len(facts):len(facts)], deliverLater(thin, lag))...)
			requireFilledShares(t, res, err, map[timeline.Date]int64{redeliveryD1: 100, expiry: 40})
		})
	}
}

func TestDistinctBarsOfOneDateFillSeparately(t *testing.T) {
	submit := redeliveryBar(t, redeliveryD0, 10_000)
	regular := redeliveryBar(t, redeliveryD1, 100)
	gtcBuy := redeliveryBuy(t, execution.OrderLimit, execution.TIFGTC, 612)

	t.Run("regular_and_nxt_sessions", func(t *testing.T) {
		inSession := func(s instrument.Session, lag timeline.UtcMicros) timeline.Fact {
			return editBar(t, deliverLater(regular, lag), func(b *pit.MarketBar) { b.Session = s })
		}
		res, err := runFirstDecisionOrder(t, RunConfig{FillDelayBars: 1}, gtcBuy, submit,
			inSession(instrument.SessionNXTPre, 0), deliverLater(regular, redeliveryHour), inSession(instrument.SessionNXTAfter, 2*redeliveryHour))
		requireFilledShares(t, res, err, map[timeline.Date]int64{redeliveryD1: 300})
	})

	t.Run("minute_bars_with_distinct_starts", func(t *testing.T) {
		minute := func(n timeline.UtcMicros) timeline.Fact {
			return editBar(t, deliverLater(regular, n*redeliveryMinute), func(b *pit.MarketBar) {
				b.Interval = instrument.Interval1M
				b.BarStartUs = redeliveryD1.KSTMarketOpenMicros() + n*redeliveryMinute
			})
		}
		res, err := runFirstDecisionOrder(t, RunConfig{FillDelayBars: 1}, gtcBuy, submit, minute(0), minute(1), minute(2))
		requireFilledShares(t, res, err, map[timeline.Date]int64{redeliveryD1: 300})
	})
}
