package sim

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/ledger"
)

func TestAnAccountDatedAheadOfTheClockIsRefusedOnLoad(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.publish(etf, 10_000, 23, map[int]int64{23: 300})
	v.now = kst(23, 18, 0, 0)
	v.wantBooked(paid(etf, 23, 300, 100))
	ahead := func(at time.Time) int64 { return at.UnixMicro() }
	order := func(m accountDocument) accountDocument { return m["orders"].([]any)[0].(accountDocument) }
	for name, change := range map[string]func(m accountDocument){
		"a distribution of a session to come": func(m accountDocument) {
			d := m["distributions"].([]any)[0].(accountDocument)
			d["ex_date"], d["booked_at_us"] = "2026-12-28", ahead(kst(28, 18, 0, 0))
		},
		"a distribution booked in a moment": func(m accountDocument) {
			m["distributions"].([]any)[0].(accountDocument)["booked_at_us"] = ahead(kst(23, 18, 0, 1))
		},
		"a fill booked in a moment": func(m accountDocument) {
			order(m)["fill"].(accountDocument)["booked_at_us"] = ahead(kst(23, 18, 0, 1))
		},
	} {
		if err := v.reopenEdited(change); !errors.Is(err, ErrAccountCorrupt) || !strings.Contains(err.Error(), "after the current time 2026-12-23T18:00:00+09:00") {
			t.Fatalf("%s: want a refusal that names the current time, got %v", name, err)
		}
	}
	v.wantBooked(paid(etf, 23, 300, 100))
	if err := v.broker.Close(); err != nil {
		t.Fatal(err)
	}
	v.now = kst(22, 10, 0, 0)
	if _, err := Open(v.config()); !errors.Is(err, ErrAccountCorrupt) || !strings.Contains(err.Error(), "if the clock was set back, start again after 2026-12-23T18:00:00+09:00") {
		t.Fatalf("a clock set back must be named as a possible cause with the time that ends it, got %v", err)
	}
	v.now = kst(23, 18, 0, 0)
	b, err := Open(v.config())
	if err != nil {
		t.Fatal(err)
	}
	v.broker = b
	v.wantBooked(paid(etf, 23, 300, 100))
}

func TestAnOrderAcceptedAheadOfTheClockIsRefusedOnLoad(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.quote(etf, 10_000, 1_000_000)
	v.now = kst(22, 15, 25, 0)
	v.mustSubmit("moc", etf, ledger.SideBuy, 10)
	if err := v.reopenEdited(func(m accountDocument) {
		o := m["orders"].([]any)[0].(accountDocument)
		o["session"], o["accepted_at_us"] = "2026-12-23", kst(23, 15, 25, 0).UnixMicro()
	}); !errors.Is(err, ErrAccountCorrupt) {
		t.Fatalf("want ErrAccountCorrupt, got %v", err)
	}
}
