package fchart

import (
	"testing"
	"time"

	"parangsae/internal/instrument"
	"parangsae/internal/timeline"
)

func TestParseFChartRespectsHoldoutMaxDateAndMarksAdjustedUnverified(t *testing.T) {
	xml := `<chartdata symbol="053110"><item data="20241227|1000|1050|990|1020|5000"/><item data="20250102|1100|1200|1050|1150|8000"/></chartdata>`
	bars, err := ParseFChartXML(xml, "053110", instrument.MarketKRXKOSDAQ, timeline.MakeDate(2024, time.December, 31))
	if err != nil {
		t.Fatal(err)
	}
	if len(bars) != 1 || bars[0].Date.ISO() != "2024-12-27" {
		t.Fatalf("holdout maxDate filter failed: %+v", bars)
	}
	if bars[0].VerifiedRaw {
		t.Fatalf("fchart-only adjusted bar must NOT set VerifiedRaw=true")
	}
}
