package court

import (
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/buyback"
	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func digestTestStream(t *testing.T) *timeline.Stream {
	t.Helper()
	day := timeline.MakeDate(2024, time.May, 2)
	var facts []timeline.Fact
	add := func(kind timeline.FactKind, symbol string, payload any) {
		us := day.KSTMarketCloseMicros() + timeline.UtcMicros(len(facts))
		facts = append(facts, timeline.Fact{
			TS:      timeline.Timestamps{Event: timeline.NewEventTs(us), Available: timeline.NewAvailableTs(us)},
			Seq:     uint64(len(facts) + 1),
			Symbol:  symbol,
			Kind:    kind,
			Payload: payload,
		})
	}
	price := func(won int64) fixed.Price {
		p, err := fixed.PriceFromInt(won)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	volume, err := fixed.QtyFromInt(1234)
	if err != nil {
		t.Fatal(err)
	}
	av := timeline.NewAvailableTs(day.KSTMarketCloseMicros())
	for i := range 300 {
		bar := pit.MarketBar{
			Date: day.AddDays(i), Symbol: "069500", Market: instrument.MarketKRXETF, RawOpen: price(100), RawHigh: price(120), RawLow: price(90),
			RawClose: price(int64(100 + i)), PrevClose: price(99), Volume: volume, IsHalted: i%7 == 0, VerifiedRaw: i%2 == 0,
		}
		if i%3 == 0 {
			add(timeline.FactBar, "069500", &bar)
			continue
		}
		add(timeline.FactBar, "069500", bar)
	}
	add(timeline.FactCorpAction, "069500", ledger.CorpAction{Date: day, Symbol: "069500", Kind: ledger.CorpCashDividend, CashPerShare: price(3), TaxBps: fixed.NewBps(1540)})
	add(timeline.FactFundamental, "005930", pit.FundamentalRecord{Symbol: "005930", Metric: "OP", PeriodEnd: day, ReportCode: "11011", FilingID: "f", Unit: pit.UnitKRW, Value: -100, ScaleExp: 2, AvailableTs: av})
	add(timeline.FactSeries, "", pit.SeriesRecord{Date: day, Series: "USDKRW", Unit: pit.UnitIndex, Value: 1350, RevisionID: "r1", AvailableTs: av})
	add(timeline.FactDisclosure, "005930", pit.DisclosureRecord{RceptNo: "20240502000001", StockCode: "005930", ReportName: "공개매수신고서", AvailableTs: av, Payload: event.ParsedDisclosure{
		Family: "tender", RceptNo: "20240502000001", EventDate: day, AvailableTs: av, Detail: tender.OfferDoc{RceptNo: "20240502000001", OfferPrice: price(70_000), IsCash: true},
	}})
	add(timeline.FactDisclosure, "005930", buyback.Doc{RceptNo: "20240502000002", AmountKRW: 5, Shares: 7})
	add(timeline.FactDisclosure, "005930", strings.Repeat("긴 본문 ", 9_000))
	add(timeline.FactDisclosure, "005930", []byte{0, 1, 255})
	add(timeline.FactDisclosure, "005930", []string{"fallback"})
	add(timeline.FactRiskHalt, "005930", true)
	add(timeline.FactRiskHalt, "005930", int64(-1))
	add(timeline.FactRiskHalt, "005930", nil)
	s, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestCanonicalStreamDigestEncodingIsPinned(t *testing.T) {
	const want = "a2e7196a096606ba1f0f5d0e1ea8e813995080adc42077501c1e00de736ee680"
	if got := canonicalStreamSHA256(digestTestStream(t)); got != want {
		t.Fatalf("canonical_stream:v2 digest = %s, want %s: recorded trials and receipts identify data by this encoding, so change its version tag instead", got, want)
	}
	if got, want := canonicalStreamSHA256(nil), "eeb5d9905a335282c0a3fa48133fe18a9fd2dbdf654a9f39e4a0c16b970d0d76"; got != want {
		t.Fatalf("empty stream digest = %s, want %s", got, want)
	}
}
