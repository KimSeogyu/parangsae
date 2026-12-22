package engine

import (
	"parangsae/internal/instrument"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

type barIdentity struct {
	symbol   string
	date     timeline.Date
	interval instrument.BarInterval
	session  instrument.Session
	startUs  timeline.UtcMicros
}

func identifyBar(bar pit.MarketBar) barIdentity {
	id := barIdentity{symbol: bar.Symbol, date: bar.Date, interval: bar.Interval, session: bar.Session}
	if bar.Interval != instrument.Interval1D {
		id.startUs = BarOpenMicros(bar)
	}
	return id
}
