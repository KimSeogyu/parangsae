package fchart

import (
	"errors"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func w2December(from, through int) DateWindow {
	return DateWindow{From: timeline.MakeDate(2024, time.December, from), Through: timeline.MakeDate(2024, time.December, through)}
}

func TestW2FChartKeepsOnlyTheLatestPreWindowCloseAsBaseline(t *testing.T) {
	xml := `<chartdata symbol="008000">` +
		`<item data="20060221|905|901|890|910|1000"/>` +
		`<item data="20241212|48000|48100|47900|48000|5000"/>` +
		`<item data="20241213|49000|49100|48900|49000|5000"/>` +
		`<item data="20241216|50000|50100|49900|50000|5000"/>` +
		`<item data="20241217|50500|50600|50400|50500|5000"/>` +
		`<item data="20250106|905|901|890|910|1000"/>` +
		`</chartdata>`
	bars, normalized, err := ParseFChartXMLReport(xml, "008000", instrument.MarketKRXKOSPI, w2December(16, 31))
	if err != nil {
		t.Fatal(err)
	}
	if len(bars) != 3 || bars[0].Date.ISO() != "2024-12-13" || bars[1].Date.ISO() != "2024-12-16" || bars[2].Date.ISO() != "2024-12-17" {
		t.Fatalf("expected the 2024-12-13 baseline and the two window rows, got %+v", bars)
	}
	if bars[1].PrevClose.Ticks() != 49_000*fixed.Scale {
		t.Fatalf("expected the first window bar to chain from the 49000 baseline close, got %d", bars[1].PrevClose.Ticks())
	}
	if len(normalized) != 0 {
		t.Fatalf("skipped rows must not be reported as normalized, got %+v", normalized)
	}
}

func TestW2FChartBaselineSkipsZeroCloseRows(t *testing.T) {
	xml := `<chartdata symbol="008000">` +
		`<item data="20241212|48000|48100|47900|48000|5000"/>` +
		`<item data="20241213|0|0|0|0|0"/>` +
		`<item data="20241216|50000|50100|49900|50000|5000"/>` +
		`</chartdata>`
	bars, _, err := ParseFChartXMLReport(xml, "008000", instrument.MarketKRXKOSPI, w2December(16, 31))
	if err != nil {
		t.Fatal(err)
	}
	if len(bars) != 2 || bars[0].Date.ISO() != "2024-12-12" || bars[1].PrevClose.Ticks() != 48_000*fixed.Scale {
		t.Fatalf("expected the last non-zero close before the window as baseline, got %+v", bars)
	}
}

func TestW2FChartInvalidBaselineOrWindowRowFailsClosed(t *testing.T) {
	cases := map[string]string{
		"latest_pre_window_row_is_invalid": `<chartdata><item data="20241212|48000|48100|47900|48000|5000"/><item data="20241213|905|901|890|910|1000"/><item data="20241216|50000|50100|49900|50000|5000"/></chartdata>`,
		"window_row_is_invalid":            `<chartdata><item data="20241213|49000|49100|48900|49000|5000"/><item data="20241216|905|901|890|910|1000"/></chartdata>`,
	}
	for name, xml := range cases {
		t.Run(name, func(t *testing.T) {
			if bars, _, err := ParseFChartXMLReport(xml, "008000", instrument.MarketKRXKOSPI, w2December(16, 31)); !errors.Is(err, ErrMalformedItem) {
				t.Fatalf("expected ErrMalformedItem, got %+v err=%v", bars, err)
			}
		})
	}
}

func TestW2FChartConflictingBaselineRowsFailClosed(t *testing.T) {
	xml := `<chartdata><item data="20241213|49000|49100|48900|49000|5000"/><item data="20241213|49000|49100|48900|49000|5001"/><item data="20241216|50000|50100|49900|50000|5000"/></chartdata>`
	if bars, _, err := ParseFChartXMLReport(xml, "008000", instrument.MarketKRXKOSPI, w2December(16, 31)); !errors.Is(err, ErrConflictingDuplicateBar) {
		t.Fatalf("expected conflicting baseline rows to fail closed, got %+v err=%v", bars, err)
	}
}
