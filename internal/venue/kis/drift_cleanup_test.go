package kis

import (
	"encoding/json"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestConvertPeriodProfitDividendRow(t *testing.T) {
	cal, err := spec.CalendarByName("KRX")
	if err != nil {
		t.Fatalf("KRX calendar: %v", err)
	}
	row := kisPeriodProfitRow{
		TradDt:   "20260401",
		Pdno:     "005930",
		DvsnName: "현금배당입금",
		ExccAmt:  "50000",
	}
	ev, ok, err := convertPeriodProfitRow(cal, row, 1_000_000, 3)
	if err != nil || !ok {
		t.Fatalf("convertPeriodProfitRow: ok=%v err=%v", ok, err)
	}
	if ev.EventKind != "corp_action" {
		t.Fatalf("EventKind = %q, want corp_action", ev.EventKind)
	}
	if ev.InstrumentID.NativeSymbol != "005930" {
		t.Fatalf("InstrumentID = %v, want 005930", ev.InstrumentID)
	}
	var payload timeline.CorpActionPayload
	if err := json.Unmarshal(ev.PayloadJSON, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if payload.Kind != timeline.CorpActionCashDividend {
		t.Fatalf("payload.Kind = %v, want CorpActionCashDividend", payload.Kind)
	}
}
