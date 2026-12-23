package fchart

import (
	"errors"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestWP5FChartOnGridUnadjustedInversionIsRejected(t *testing.T) {
	xml := `<chartdata symbol="005930"><item data="20240102|10000|10000|9900|10050|5000"/></chartdata>`
	if bars, _, err := ParseFChartXMLReport(xml, "005930", instrument.MarketKRXKOSPI, DateWindow{}); !errors.Is(err, ErrMalformedItem) {
		t.Fatalf("expected on-grid unadjusted close>high row to be rejected instead of clamped, got %+v err=%v", bars, err)
	}
}

func TestWP5FChartInversionBeyondOneTickIsRejected(t *testing.T) {
	cases := []string{
		`<chartdata symbol="005930"><item data="20240102|900000|895500|880000|900000|5000"/></chartdata>`,
		`<chartdata symbol="005930"><item data="20240102|20000|20200|20090|20100|5000"/></chartdata>`,
	}
	for _, xml := range cases {
		if bars, _, err := ParseFChartXMLReport(xml, "005930", instrument.MarketKRXKOSPI, DateWindow{}); !errors.Is(err, ErrMalformedItem) {
			t.Fatalf("expected inversion wider than one adjusted-price tick to be rejected, got %+v err=%v for %s", bars, err, xml)
		}
	}
}

func TestWP5FChartLowPricedOneWonDriftIsNormalizedAndReported(t *testing.T) {
	xml := `<chartdata symbol="000001"><item data="20240102|150|150|149|151|5000"/><item data="20240103|151|153|150|152|5000"/></chartdata>`
	bars, normalized, err := ParseFChartXMLReport(xml, "000001", instrument.MarketKRXKOSPI, DateWindow{})
	if err != nil {
		t.Fatalf("expected a one-won adjusted rounding drift to be normalized, got %v", err)
	}
	if len(bars) != 2 || bars[0].RawHigh.Ticks() != 151*fixed.Scale {
		t.Fatalf("expected high clamped to close 151, got %+v", bars)
	}
	if len(normalized) != 1 || normalized[0].Date != timeline.MakeDate(2024, time.January, 2) || normalized[0].Field != "high" || normalized[0].From.Ticks() != 150*fixed.Scale || normalized[0].To.Ticks() != 151*fixed.Scale {
		t.Fatalf("expected exactly one recorded high normalization on 2024-01-02, got %+v", normalized)
	}
}
