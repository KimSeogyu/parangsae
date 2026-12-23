package timeline

import (
	"testing"
	"time"
)

func TestTimelineStreamAndObservation(t *testing.T) {
	d := MakeDate(2024, time.March, 5)
	parsed, err := ParseDate("2024-03-05")
	if err != nil || parsed != d {
		t.Fatalf("ParseDate got %v (%v) want %v", parsed, err, d)
	}
	kstUs := d.KSTMarketCloseMicros()
	if got := DateFromKSTMicros(kstUs); got != d {
		t.Fatalf("DateFromKSTMicros = %v want %v", got, d)
	}
	nyUs := d.USMarketCloseMicros()
	if got := DateFromNYMicros(nyUs); got != d {
		t.Fatalf("DateFromNYMicros = %v want %v", got, d)
	}
	ts := Timestamps{
		Event:     NewEventTs(kstUs),
		Available: NewAvailableTs(kstUs),
		Received:  NewReceivedTs(kstUs),
	}
	obs := NewObservation(ts, "ok")
	if _, ok := obs.CausalAt(NewDecisionTime(kstUs - 1)); ok {
		t.Fatal("observation leaked before available_ts")
	}
	c, ok := obs.CausalAt(NewDecisionTime(kstUs))
	if !ok || c.Value() != "ok" {
		t.Fatalf("CausalAt got (%v, %v)", c, ok)
	}
	s, err := NewStream([]Fact{
		{TS: ts, Seq: 1, Symbol: "005930", Kind: FactBar, Payload: "bar"},
	})
	if err != nil || s.Len() != 1 {
		t.Fatalf("NewStream len=%d err=%v", s.Len(), err)
	}
	if FactDisclosure == 0 || FactCorpAction == 0 || FactOrderUpdate == 0 ||
		FactSettlement == 0 || FactRiskHalt == 0 || FactFundamental == 0 || FactSeries == 0 {
		t.Fatal("expected non-zero FactKind constants")
	}
}
