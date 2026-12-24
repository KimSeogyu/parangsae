package court

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func withDollarSignal(t *testing.T, src *timeline.Stream, year int) *timeline.Stream {
	t.Helper()
	price, _ := fixed.PriceFromInt(500)
	volume, _ := fixed.QtyFromInt(1_000)
	var facts []timeline.Fact
	for f := range factsOf(src) {
		facts = append(facts, f)
	}
	for i, day := range []int{5, 6, 7} {
		date := timeline.MakeDate(year, time.March, day)
		us := date.USMarketCloseMicros()
		facts = append(facts, timeline.Fact{
			TS:  timeline.Timestamps{Event: timeline.NewEventTs(us), Available: timeline.NewAvailableTs(us)},
			Seq: uint64(20_000 + i), Symbol: "SPY", Kind: timeline.FactBar,
			Payload: pit.MarketBar{
				Date: date, Symbol: "SPY", Market: instrument.MarketUS, Volume: volume, VerifiedRaw: true,
				RawOpen: price, RawHigh: price, RawLow: price, RawClose: price, PrevClose: price,
			},
		})
	}
	return streamOfFacts(t, facts)
}

func TestAForeignSignalDoesNotSealTheHoldout(t *testing.T) {
	dev, hold := buildSyntheticEdgeStream(2024), buildSyntheticEdgeStream(2025)
	for name, tc := range map[string]struct{ dev, hold *timeline.Stream }{
		"in both streams":     {withDollarSignal(t, dev, 2024), withDollarSignal(t, hold, 2025)},
		"only in the holdout": {dev, withDollarSignal(t, hold, 2025)},
	} {
		v := w2JudgeOnLog(t, canonicalTestLog(t), "H_SIGNAL", func(req *TrialRequest) {
			w2Unlock(tc.hold)(req)
			req.Stream = tc.dev
		})
		if v.Status != StatusProvenValid {
			t.Errorf("%s: a symbol that is only watched must not stop the holdout:\n%s", name, FormatVerdict(v))
		}
	}
}

func TestAnyOrderCanFillLeavesRoomForTheDelayRun(t *testing.T) {
	date := timeline.MakeDate(2025, time.March, 4)
	openUs := date.KSTMarketOpenMicros()
	filing := func(us timeline.UtcMicros) timeline.Fact {
		return timeline.Fact{
			TS:   timeline.Timestamps{Event: timeline.NewEventTs(us), Available: timeline.NewAvailableTs(us)},
			Kind: timeline.FactDisclosure, Symbol: "001010", Seq: 1,
			Payload: pit.DisclosureRecord{RceptNo: "R1", StockCode: "001010", EventTs: timeline.NewEventTs(us), AvailableTs: timeline.NewAvailableTs(us)},
		}
	}
	day := func(seq uint64, d timeline.Date) timeline.Fact {
		return mkCourtBarFact(seq, d, "001010", 10_000, 0, true)
	}
	minute := func(i int) timeline.Fact {
		f := day(uint64(100+i), date)
		bar := f.Payload.(pit.MarketBar)
		bar.Interval, bar.BarStartUs = instrument.Interval1M, openUs+timeline.UtcMicros(i)*60_000_000
		us := bar.BarStartUs + 59_999_999
		f.Payload, f.TS = bar, timeline.Timestamps{Event: timeline.NewEventTs(us), Available: timeline.NewAvailableTs(us)}
		return f
	}
	next := instrument.AddKRXTradingDays(date, 1)
	last := instrument.AddKRXTradingDays(date, 2)
	for name, tc := range map[string]struct {
		facts []timeline.Fact
		want  bool
	}{
		"two sessions":                        {[]timeline.Fact{day(2, date), day(3, next)}, false},
		"three sessions":                      {[]timeline.Fact{day(2, date), day(3, next), day(4, last)}, true},
		"filing before the first of two bars": {[]timeline.Fact{filing(openUs - 1), day(2, date), day(3, next)}, true},
		"filing after the first open":         {[]timeline.Fact{filing(openUs), day(2, date), day(3, next)}, false},
		"three minutes of one session":        {[]timeline.Fact{minute(0), minute(1), minute(2)}, true},
		"two minutes of one session":          {[]timeline.Fact{minute(0), minute(1)}, false},
		"three books of one session":          {[]timeline.Fact{holdoutBookFact(1, 1, true), holdoutBookFact(2, 2, true), holdoutBookFact(3, 3, true)}, true},
		"two books":                           {[]timeline.Fact{holdoutBookFact(1, 1, true), holdoutBookFact(2, 2, true)}, false},
	} {
		if got := anyOrderCanFill(streamOfFacts(t, tc.facts), defaultCourtTestConfig()); got != tc.want {
			t.Errorf("%s: can fill = %v, want %v", name, got, tc.want)
		}
	}
}
