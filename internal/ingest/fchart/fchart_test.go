package fchart

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/venuehttp"
)

func won(t *testing.T, v int64) fixed.Int128 {
	t.Helper()
	x, err := fixed.Int128FromInt(v)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func TestParseFChartRespectsHoldoutMaxDateAndMarksAdjustedUnverified(t *testing.T) {
	xml := `<chartdata symbol="053110"><item data="20241226|950|1010|940|980|4000"/><item data="20241227|1000|1050|990|1020|5000"/><item data="20250102|1100|1200|1050|1150|8000"/></chartdata>`
	bars, _, err := ParseFChartXMLReport(xml, "053110", spec.BoardKOSDAQ, DateWindow{Through: timeline.MakeDate(2024, time.December, 31)})
	if err != nil {
		t.Fatal(err)
	}
	if len(bars) != 2 || bars[0].Date.ISO() != "2024-12-26" || bars[1].Date.ISO() != "2024-12-27" {
		t.Fatalf("holdout maxDate filter failed: %+v", bars)
	}
	if bars[1].PrevClose != won(t, 980) {
		t.Fatalf("expected PrevClose=980 on second bar, got %s", bars[1].PrevClose)
	}
	for _, b := range bars {
		if b.Flags&timeline.FactFlagBarVerifiedRaw != 0 {
			t.Fatalf("fchart-only adjusted bar must NOT set FactFlagBarVerifiedRaw: %+v", b)
		}
	}
}

func TestParseFChartRejectsHTMLBlockPageAndMalformedItems(t *testing.T) {
	if _, _, err := ParseFChartXMLReport(`<html><body>403 Rate Limit Block</body></html>`, "005930", spec.BoardKOSPI, DateWindow{}); !errors.Is(err, ErrInvalidFChartXML) {
		t.Fatalf("expected ErrInvalidFChartXML on HTML block page, got %v", err)
	}

	malformedCases := []string{
		`<chartdata><item bogus="1"/></chartdata>`,
		`<chartdata><item data="20241227|1000|1050|990|1020"/></chartdata>`,
		`<chartdata><item data="20241399|1000|1050|990|1020|5000"/></chartdata>`,
		`<chartdata><item data="20241227|1000|-5|990|1020|5000"/></chartdata>`,
		`<chartdata><item data="20241227|1000|1050|990|abc|5000"/></chartdata>`,
		`<chartdata><item data="20241227|1000|950|990|1020|5000"/></chartdata>`,
		`<chartdata><item data="20241227|1000|1050|1010|1020|5000"/></chartdata>`,
	}
	for i, xmlDoc := range malformedCases {
		if _, _, err := ParseFChartXMLReport(xmlDoc, "005930", spec.BoardKOSPI, DateWindow{}); !errors.Is(err, ErrMalformedItem) {
			t.Fatalf("case %d (%s): expected ErrMalformedItem, got %v", i, xmlDoc, err)
		}
	}

	haltedXML := `<chartdata><item data="20241226|1000|1050|990|1020|5000"/><item data="20241227|0|0|0|1020|0"/></chartdata>`
	haltedBars, _, err := ParseFChartXMLReport(haltedXML, "005930", spec.BoardKOSPI, DateWindow{})
	if err != nil || len(haltedBars) != 2 || haltedBars[1].Flags&timeline.FactFlagBarHalted == 0 || haltedBars[1].Flags&timeline.FactFlagBarVerifiedRaw != 0 {
		t.Fatalf("expected halted item to parse with FactFlagBarHalted and no VerifiedRaw, got %+v err=%v", haltedBars, err)
	}
}

func TestFetchDailyAdjustedValidatesSymbolAndBoundsResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("symbol") != "00593K" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`<chartdata symbol="00593K"><item data="20241227|50000|51000|49500|50500|120000"/></chartdata>`))
	}))
	defer srv.Close()

	c := New(srv.URL)
	for _, bad := range []string{"", "5930", "00593a", "005930&x=1"} {
		if _, _, err := c.FetchDailyAdjustedReport(context.Background(), DailyFetchRequest{Symbol: bad, Board: spec.BoardKOSPI, Count: 100}); !errors.Is(err, opendart.ErrInvalidKRXSymbol) {
			t.Fatalf("expected ErrInvalidKRXSymbol for %q, got %v", bad, err)
		}
	}
	bars, _, err := c.FetchDailyAdjustedReport(context.Background(), DailyFetchRequest{Symbol: "00593K", Board: spec.BoardKOSPI, Count: 100})
	if err != nil || len(bars) != 1 || bars[0].Close != won(t, 50_500) || bars[0].Flags&timeline.FactFlagBarVerifiedRaw != 0 {
		t.Fatalf("unexpected FetchDailyAdjusted result: %+v err=%v", bars, err)
	}

	cInsecure := New("http://fchart.stock.naver.com")
	if _, _, err := cInsecure.FetchDailyAdjustedReport(context.Background(), DailyFetchRequest{Symbol: "005930", Board: spec.BoardKOSPI}); !errors.Is(err, venuehttp.ErrInsecureScheme) {
		t.Fatalf("expected ErrInsecureScheme for non-loopback http, got %v", err)
	}

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://example.com", http.StatusFound)
	}))
	defer redirSrv.Close()
	cRedir := New(redirSrv.URL)
	if _, _, err := cRedir.FetchDailyAdjustedReport(context.Background(), DailyFetchRequest{Symbol: "005930", Board: spec.BoardKOSPI}); !errors.Is(err, ErrRedirectRefused) {
		t.Fatalf("expected ErrRedirectRefused on redirect, got %v", err)
	}
}

func TestASTRA34DuplicateFChartDatesDeduplicatedOrRejectedOnConflict(t *testing.T) {
	identicalXML := `<chartdata symbol="053110"><item data="20241226|950|1010|940|980|4000"/><item data="20241226|950|1010|940|980|4000"/><item data="20241227|1000|1050|990|1020|5000"/></chartdata>`
	bars, _, err := ParseFChartXMLReport(identicalXML, "053110", spec.BoardKOSDAQ, DateWindow{})
	if err != nil {
		t.Fatalf("expected identical duplicate date to deduplicate cleanly, got %v", err)
	}
	if len(bars) != 2 || bars[0].Date.ISO() != "2024-12-26" || bars[1].Date.ISO() != "2024-12-27" {
		t.Fatalf("expected 2 deduplicated bars, got %+v", bars)
	}
	if bars[1].PrevClose != won(t, 980) {
		t.Fatalf("expected PrevClose=980 on second bar, got %s", bars[1].PrevClose)
	}

	conflictCloseXML := `<chartdata symbol="053110"><item data="20241226|950|1010|940|980|4000"/><item data="20241226|950|1010|940|985|4000"/></chartdata>`
	if _, _, err := ParseFChartXMLReport(conflictCloseXML, "053110", spec.BoardKOSDAQ, DateWindow{}); err == nil || err.Error() != "fchart: conflicting duplicate bar on 2024-12-26" {
		t.Fatalf("expected conflicting duplicate bar error on close mismatch, got %v", err)
	}

	conflictVolXML := `<chartdata symbol="053110"><item data="20241227|1000|1050|990|1020|5000"/><item data="20241227|1000|1050|990|1020|5001"/></chartdata>`
	if _, _, err := ParseFChartXMLReport(conflictVolXML, "053110", spec.BoardKOSDAQ, DateWindow{}); err == nil || err.Error() != "fchart: conflicting duplicate bar on 2024-12-27" {
		t.Fatalf("expected conflicting duplicate bar error on volume mismatch, got %v", err)
	}
}

func TestParseFChartOutOfOrderRowsNeverLeakPostMaxDateCloseIntoPrevClose(t *testing.T) {
	xml := `<chartdata symbol="053110"><item data="20250102|1100|1200|1050|1150|8000"/><item data="20241227|1000|1050|990|1020|5000"/><item data="20241226|950|1010|940|980|4000"/></chartdata>`
	bars, _, err := ParseFChartXMLReport(xml, "053110", spec.BoardKOSDAQ, DateWindow{Through: timeline.MakeDate(2024, time.December, 31)})
	if err != nil {
		t.Fatal(err)
	}
	if len(bars) != 2 || bars[0].Date.ISO() != "2024-12-26" || bars[1].Date.ISO() != "2024-12-27" {
		t.Fatalf("bars must be ascending and capped at maxDate: %+v", bars)
	}
	if !bars[0].PrevClose.IsZero() {
		t.Fatalf("first bar PrevClose leaked post-maxDate close: %s", bars[0].PrevClose)
	}
	if bars[1].PrevClose != won(t, 980) {
		t.Fatalf("second bar PrevClose got %s", bars[1].PrevClose)
	}
}

func TestParseFChartNormalizesWildAdjustedRoundingDriftAndSkipsPostMaxDateBounds(t *testing.T) {
	xml := `<chartdata symbol="003410">` +
		`<item data="20120614|880|1016|876|1019|326502"/>` +
		`<item data="20151203|15350|15449|14950|15450|23290"/>` +
		`<item data="20110624|80880|83080|80790|83090|5178"/>` +
		`<item data="20250625|1000|500|2000|1000|6216"/>` +
		`</chartdata>`
	bars, _, err := ParseFChartXMLReport(xml, "003410", spec.BoardKOSPI, DateWindow{Through: timeline.MakeDate(2024, time.December, 31)})
	if err != nil {
		t.Fatalf("expected wild adjusted rounding drift to normalize cleanly and post-maxDate invalid row to be skipped, got %v", err)
	}
	if len(bars) != 3 {
		t.Fatalf("expected 3 bars, got %d", len(bars))
	}
	if bars[0].High != won(t, 83090) || bars[0].Flags&timeline.FactFlagBarVerifiedRaw != 0 {
		t.Fatalf("unexpected 2011-06-24 bar: %+v", bars[0])
	}
	if bars[1].High != won(t, 1019) || bars[1].Flags&timeline.FactFlagBarVerifiedRaw != 0 {
		t.Fatalf("unexpected 2012-06-14 bar: %+v", bars[1])
	}
	if bars[2].High != won(t, 15450) || bars[2].Flags&timeline.FactFlagBarVerifiedRaw != 0 {
		t.Fatalf("unexpected 2015-12-03 bar: %+v", bars[2])
	}

	lowDriftXML := `<chartdata symbol="000001"><item data="20240102|1000|1050|1002|1020|5000"/></chartdata>`
	lowBars, _, err := ParseFChartXMLReport(lowDriftXML, "000001", spec.BoardKOSPI, DateWindow{})
	if err != nil || len(lowBars) != 1 || lowBars[0].Low != won(t, 1000) {
		t.Fatalf("expected low rounding drift to clamp to min(O,C)=1000, got %+v err=%v", lowBars, err)
	}

	excessDriftXML := `<chartdata symbol="000001"><item data="20240102|1000|990|980|1000|5000"/></chartdata>`
	if _, _, err := ParseFChartXMLReport(excessDriftXML, "000001", spec.BoardKOSPI, DateWindow{}); !errors.Is(err, ErrMalformedItem) {
		t.Fatalf("expected >50bps high inversion to fail closed, got %v", err)
	}
}
