package fchart

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func FuzzParseFChartXML(f *testing.F) {
	for _, seed := range []string{
		`<chartdata symbol="003410"><item data="20120614|880|1016|876|1019|326502"/><item data="20250625|1000|500|2000|1000|6216"/></chartdata>`,
		`<chartdata><!-- x --><![CDATA[ y ]]><item data="20240102|0|0|0|1000|0"/></chartdata>`,
		`<?xml version="1.0"?><protocol><chartdata symbol="005930"><item data="20231228|9900|10000|9800|9950|100" /><item data="20240102|10000|10000|9900|10050|12345" /></chartdata></protocol>`,
		"",
	} {
		f.Add(seed)
	}
	maxDate := timeline.MakeDate(2024, time.December, 31)
	f.Fuzz(func(t *testing.T, body string) {
		bars, _, err := ParseFChartXMLReport(body, "000001", instrument.MarketKRXKOSPI, DateWindow{Through: maxDate})
		if err != nil {
			return
		}
		for _, b := range bars {
			if b.Date.After(maxDate) {
				t.Fatalf("accepted bar after maxDate: %+v", b)
			}
			if b.IsHalted {
				continue
			}
			if b.RawLow.Ticks() > b.RawOpen.Ticks() || b.RawLow.Ticks() > b.RawClose.Ticks() || b.RawHigh.Ticks() < b.RawOpen.Ticks() || b.RawHigh.Ticks() < b.RawClose.Ticks() {
				t.Fatalf("accepted bar violates OHLC bounds: %+v", b)
			}
		}
	})
}
