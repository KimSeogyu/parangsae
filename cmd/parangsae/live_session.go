package main

import (
	"time"

	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	liveMarketOrderCutoffAfterOpen = 6*time.Hour + 20*time.Minute
	liveOpeningAuctionLead         = 30 * time.Minute
)

type liveSessionWindows struct {
	marketOrders   bool
	cancels        bool
	openingAuction bool
	closingAuction bool
}

func krxRegularSessionWindows(now time.Time) liveSessionWindows {
	us := timeline.UtcMicros(now.UTC().UnixMicro())
	day := timeline.DateFromKSTMicros(us)
	if !instrument.IsKRXTradingDay(day) {
		return liveSessionWindows{}
	}
	open := day.KSTMarketOpenMicros()
	closeUs := day.KSTMarketCloseMicros()
	orderCutoff := open + timeline.UtcMicros(liveMarketOrderCutoffAfterOpen.Microseconds())
	preOpen := open - timeline.UtcMicros(liveOpeningAuctionLead.Microseconds())
	return liveSessionWindows{
		marketOrders:   us >= open && us < orderCutoff,
		cancels:        us >= open && us < closeUs,
		openingAuction: us >= preOpen && us < open,
		closingAuction: us >= orderCutoff && us < closeUs,
	}
}

var liveSessionWindowsAt = krxRegularSessionWindows
