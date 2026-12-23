package series

import (
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestParseDecimalMetricAndCSV(t *testing.T) {
	v, e, err := ParseDecimalMetric("-300000000000000")
	if err != nil || v != -300_000_000_000_000 || e != 0 {
		t.Fatalf("got (%d,%d,%v)", v, e, err)
	}
	v, e, err = ParseDecimalMetric("1455.50")
	if err != nil || v != 14555 || e != -1 {
		t.Fatalf("got (%d,%d,%v)", v, e, err)
	}
	v, e, err = ParseDecimalMetric("-0.00")
	if err != nil || v != 0 || e != 0 {
		t.Fatalf("got (%d,%d,%v)", v, e, err)
	}
	for _, bad := range []string{"", "1e5", "NaN", "1.123456789", "1,000", "9223372036854775808"} {
		if _, _, err := ParseDecimalMetric(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}

	csvText := "\xEF\xBB\xBFdate,series,symbol,unit,value,available_ts,revision_id\n" +
		"2026-01-02,USDKRW,,INDEX,1455.20,2026-01-02T15:30:00+09:00,eod\n" +
		"2026-01-02,FLOW_FOREIGN_NET_KRW,005930,KRW,-250000000000,2026-01-02T18:00:00+09:00,eod\n"
	recs, err := ParseCSV(strings.NewReader(csvText))
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || recs[0].Series != "USDKRW" || recs[0].ScaleExp != -1 || recs[1].Unit != pit.UnitKRW || recs[1].Value != -250_000_000_000 {
		t.Fatalf("unexpected records: %+v", recs)
	}
	badAcausal := "date,series,symbol,unit,value,available_ts,revision_id\n2026-01-05,USDKRW,,INDEX,1450,2026-01-02T15:30:00+09:00,eod\n"
	if _, err := ParseCSV(strings.NewReader(badAcausal)); err == nil {
		t.Fatalf("expected acausal available_ts rejection")
	}
	badDate := timeline.MakeDate(2026, time.January, 2)
	if recs[0].Date != badDate {
		t.Fatalf("unexpected parsed date: %+v", recs[0].Date)
	}
	if _, err := ParseCSV(strings.NewReader("date,series,symbol,unit,value,available_ts\n2026-01-02,USD\x00KRW,,INDEX,1,2026-01-02T15:30:00+09:00\n")); err == nil {
		t.Fatalf("expected NUL byte rejection")
	}
	if _, err := ParseCSV(strings.NewReader("date,series,symbol,unit,value,available_ts\n2026-01-02,FLOW_FOREIGN_NET_KRW,,KRW,100,2026-01-02T18:00:00+09:00\n")); err == nil {
		t.Fatalf("expected empty symbol rejection for FLOW_ series")
	}
	if _, err := ParseCSV(strings.NewReader("date,series,symbol,unit,value,available_ts\n2026-01-02,USDKRW,,INDEX,1450,2026-01-01T14:59:59Z\n")); err == nil {
		t.Fatalf("expected TZ-normalized instant before KST date rejected")
	}
}
