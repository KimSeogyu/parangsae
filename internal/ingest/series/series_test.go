package series

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestParseDecimalMetricAndCSV(t *testing.T) {
	v, err := ParseDecimalMetric("-300000000000000")
	wantBig, _ := fixed.Int128FromInt(-300_000_000_000_000)
	if err != nil || v != wantBig {
		t.Fatalf("got (%s,%v), want %s", v, err, wantBig)
	}
	v, err = ParseDecimalMetric("1455.50")
	wantFrac, _ := fixed.ParseInt128("1455.5")
	if err != nil || v != wantFrac {
		t.Fatalf("got (%s,%v), want %s", v, err, wantFrac)
	}
	v, err = ParseDecimalMetric("-0.00")
	if err != nil || !v.IsZero() {
		t.Fatalf("got (%s,%v), want zero", v, err)
	}
	v12, err := ParseDecimalMetric("+1.000000000001")
	want12, _ := fixed.ParseInt128("1.000000000001")
	if err != nil || v12 != want12 {
		t.Fatalf("got (%s,%v), want %s", v12, err, want12)
	}
	for _, bad := range []string{"", "1e5", "NaN", "1.1234567890123", "1,000", "1.", ".5", "999999999999999999999999999"} {
		if _, err := ParseDecimalMetric(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}

	csvText := "\xEF\xBB\xBFdate,series,symbol,unit,value,available_ts,revision_id\n" +
		"2026-01-02,USDKRW,,INDEX,1455.20,2026-01-02T15:30:00+09:00,eod\n" +
		"2026-01-02,FLOW_FOREIGN_NET_KRW,005930,KRW,-250000000000,2026-01-02T18:00:00+09:00,eod\n" +
		"2026-01-02,FLOW_FOREIGN_NET_KRW,005930,KRW,-250000000000,2026-01-02T18:00:00+09:00,eod\n"
	recs, err := ParseCSV(strings.NewReader(csvText))
	if err != nil {
		t.Fatal(err)
	}
	wantUSDKRW, _ := fixed.ParseInt128("1455.2")
	wantFlow, _ := fixed.Int128FromInt(-250_000_000_000)
	if len(recs) != 2 || recs[0].Series != "USDKRW" || recs[0].Value != wantUSDKRW || recs[1].Unit != timeline.UnitKRW || recs[1].Value != wantFlow {
		t.Fatalf("unexpected records: %+v", recs)
	}

	csvPath := filepath.Join(t.TempDir(), "series.csv")
	if err := os.WriteFile(csvPath, []byte(csvText), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadCSVFile(csvPath)
	if err != nil || len(loaded) != 2 {
		t.Fatalf("LoadCSVFile got len=%d err=%v", len(loaded), err)
	}

	badAcausal := "date,series,symbol,unit,value,available_ts,revision_id\n2026-01-05,USDKRW,,INDEX,1450,2026-01-02T15:30:00+09:00,eod\n"
	if _, err := ParseCSV(strings.NewReader(badAcausal)); err == nil {
		t.Fatalf("expected acausal available_ts rejection")
	}
	wantDate := timeline.MakeDate(2026, time.January, 2)
	if recs[0].Date != wantDate {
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
	if _, err := ParseCSV(strings.NewReader("date,series,symbol,unit,value,available_ts\n2026-01-02,FLOW_FOREIGN_NET_KRW,005930,USD,100,1767344400000000\n")); err == nil {
		t.Fatalf("expected mismatched unit rejection")
	}
	if _, err := ParseCSV(strings.NewReader("date,series,symbol,unit,value,available_ts,revision_id\n2026-01-02,USDKRW,,INDEX,1450,2026-01-02T15:30:00+09:00,eod\n2026-01-02,USDKRW,,INDEX,1451,2026-01-02T15:30:00+09:00,eod\n")); err == nil {
		t.Fatalf("expected conflicting duplicate rejection")
	}
}
