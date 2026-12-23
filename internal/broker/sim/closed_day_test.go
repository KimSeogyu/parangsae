package sim

import (
	"errors"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestAnOrderOfADayThatTheCalendarClosedLaterDoesNotDamageTheAccount(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.quote(etf, 10_000, 1_000_000)
	v.trade("moc", 24, 15, 25, ledger.SideBuy, 10)
	v.now = kst(28, 8, 30, 0)
	v.wantOrder("moc", execution.StateExpired, 0, "0")
	if instrument.IsKRXTradingDay(dec(25)) {
		t.Fatal("scenario too weak: 2026-12-25 must be a closed day of this calendar")
	}
	acceptedAt := func(at time.Time, call marketCall) func(m accountDocument) {
		return func(m accountDocument) {
			o := m["orders"].([]any)[0].(accountDocument)
			o["session"], o["call"], o["accepted_at_us"] = "2026-12-25", call, at.UnixMicro()
		}
	}
	for call, at := range map[marketCall]time.Time{callOpening: kst(25, 8, 30, 0), callRegular: kst(25, 15, 19, 59), callClosing: kst(25, 15, 25, 0)} {
		if err := v.reopenEdited(acceptedAt(at, call)); err != nil {
			t.Fatalf("an expired order of a day that is closed now must stay readable: %v", err)
		}
	}
	for name, change := range map[string]func(m accountDocument){
		"another call":            acceptedAt(kst(25, 15, 25, 0), callRegular),
		"before the opening call": acceptedAt(kst(25, 8, 29, 59), callOpening),
		"after the closing call":  acceptedAt(kst(25, 15, 30, 0), callClosing),
		"another day":             acceptedAt(kst(24, 15, 25, 0), callClosing),
	} {
		if err := v.reopenEdited(change); !errors.Is(err, ErrAccountCorrupt) {
			t.Fatalf("%s: want ErrAccountCorrupt, got %v", name, err)
		}
	}
}

func TestASaleReleasedBeforeTheCalendarGainedAClosureDoesNotDamageTheAccount(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.publish(etf, 10_000, 22, nil)
	v.trade("exit", 22, 15, 25, ledger.SideSell, 100)
	v.now = kst(22, 18, 0, 0)
	v.settleAll()
	v.wantBooked()
	released := func(m accountDocument) {
		m["released_sales"] = []any{accountDocument{"symbol": etf, "market": instrument.MarketKRXETF, "since": "2026-12-21", "through": "2026-12-22"}}
	}
	withoutClosures := kst(22, 18, 0, 0).AddDate(0, 0, 28)
	if day := timeline.DateFromKSTMicros(timeline.UtcMicros(withoutClosures.UnixMicro())); !day.Before(instrument.AddKRXTradingDays(dec(22), lateFactorWatchSessions)) {
		t.Fatal("scenario too weak: this calendar has no closure inside the watch")
	}
	v.now = withoutClosures
	if err := v.reopenEdited(released); err != nil {
		t.Fatalf("a release that was due by a calendar with fewer closures must stay readable: %v", err)
	}
	v.now = withoutClosures.AddDate(0, 0, -1)
	if err := v.reopenEdited(released); !errors.Is(err, ErrAccountCorrupt) {
		t.Fatalf("twenty sessions never end in less than four weeks: want ErrAccountCorrupt, got %v", err)
	}
}
