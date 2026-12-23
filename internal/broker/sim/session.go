package sim

import (
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type marketCall string

const (
	callOpening marketCall = "opening"
	callRegular marketCall = "regular"
	callClosing marketCall = "closing"
)

const (
	openingCallLead        = 30 * time.Minute
	closingCallAfterOpen   = 6*time.Hour + 20*time.Minute
	kstTimestampLogPattern = "2006-01-02T15:04:05+09:00"
)

func shift(us timeline.UtcMicros, d time.Duration) timeline.UtcMicros {
	return us + timeline.UtcMicros(d.Microseconds())
}

func callAt(us timeline.UtcMicros) (marketCall, bool) {
	if !instrument.IsKRXTradingDay(timeline.DateFromKSTMicros(us)) {
		return "", false
	}
	return callAtTimeOfDay(us)
}

func callAtTimeOfDay(us timeline.UtcMicros) (marketCall, bool) {
	day := timeline.DateFromKSTMicros(us)
	open := day.KSTMarketOpenMicros()
	switch {
	case us < shift(open, -openingCallLead) || us >= day.KSTMarketCloseMicros():
		return "", false
	case us < open:
		return callOpening, true
	case us < shift(open, closingCallAfterOpen):
		return callRegular, true
	default:
		return callClosing, true
	}
}

func rowFinalAt(session timeline.Date) timeline.UtcMicros {
	return shift(session.KSTMarketCloseMicros(), kis.DailyRowFinalAfterClose)
}

func nextOpeningCall(session timeline.Date) timeline.UtcMicros {
	return shift(instrument.AddKRXTradingDays(session, 1).KSTMarketOpenMicros(), -openingCallLead)
}

func formatKST(us timeline.UtcMicros) string {
	return time.UnixMicro(int64(us)).UTC().Add(9 * time.Hour).Format(kstTimestampLogPattern)
}
