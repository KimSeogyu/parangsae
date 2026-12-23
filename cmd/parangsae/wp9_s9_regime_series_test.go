package main

import (
	"errors"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func wp9RegimeBars(w *wp9Facts, dates []timeline.Date) {
	prevA, prevB := int64(30_000), int64(100_000)
	for i, d := range dates {
		curA, curB := prevA+150, prevB+100
		if i%5 == 2 {
			curA = prevA - 50
		}
		if i%4 == 1 {
			curB = prevB - 100
		}
		w.bar(d, "069500", instrument.MarketKRXETF, prevA, curA, prevA, true)
		w.bar(d, "148070", instrument.MarketKRXETF, prevB, curB, prevB, true)
		prevA, prevB = curA, curB
	}
}

func wp9RegimeSeriesSet(w *wp9Facts, d timeline.Date, availUs timeline.UtcMicros, vkospiUnit pit.MetricUnit) {
	w.series(d, availUs, "VKOSPI", vkospiUnit, 3000, -2)
	w.series(d, availUs, "USDKRW", pit.UnitIndex, 150000, -2)
	w.series(d, availUs, "KR_3Y_YIELD", pit.UnitBps, 420, 0)
}

func wp9RegimeStrategy() engine.Strategy {
	factory, err := resolveStrategyFactory("regime_switch")
	if err != nil {
		panic(err)
	}
	return factory()
}

func TestWP9RegimeSwitchRejectsStaleSeries(t *testing.T) {
	t.Parallel()
	dates := wp9Sessions(timeline.MakeDate(2024, time.January, 2), 60)
	var w wp9Facts
	wp9RegimeBars(&w, dates)
	wp9RegimeSeriesSet(&w, dates[0], dates[0].KSTMarketCloseMicros(), pit.UnitIndex)
	_, err := engine.Run(w.stream(t), wp9RegimeStrategy(), wp9CourtConfig(instrument.MarketKRXETF))
	if !errors.Is(err, errRegimeSeriesStale) {
		t.Fatalf("a stress print from %s must not drive the regime %d sessions later; want errRegimeSeriesStale, got %v", dates[0].ISO(), len(dates)-1, err)
	}
}

func TestWP9RegimeSwitchRejectsMissingSeries(t *testing.T) {
	t.Parallel()
	dates := wp9Sessions(timeline.MakeDate(2024, time.January, 2), 30)
	var w wp9Facts
	wp9RegimeBars(&w, dates)
	_, err := engine.Run(w.stream(t), wp9RegimeStrategy(), wp9CourtConfig(instrument.MarketKRXETF))
	if !errors.Is(err, errRegimeSeriesMissing) {
		t.Fatalf("without VKOSPI, USDKRW and KR_3Y_YIELD the regime rule cannot be evaluated; want errRegimeSeriesMissing, got %v", err)
	}
}

func TestWP9RegimeSwitchRejectsSeriesInUnexpectedUnit(t *testing.T) {
	t.Parallel()
	dates := wp9Sessions(timeline.MakeDate(2024, time.January, 2), 30)
	var w wp9Facts
	wp9RegimeBars(&w, dates)
	for _, d := range dates {
		wp9RegimeSeriesSet(&w, d, d.KSTMarketCloseMicros(), pit.UnitBps)
	}
	_, err := engine.Run(w.stream(t), wp9RegimeStrategy(), wp9CourtConfig(instrument.MarketKRXETF))
	if !errors.Is(err, errRegimeSeriesInvalid) {
		t.Fatalf("a VKOSPI print in BPS units is unusable, not absent; want errRegimeSeriesInvalid, got %v", err)
	}
}

func TestWP9RegimeSwitchAcceptsOneSessionPublicationLag(t *testing.T) {
	t.Parallel()
	dates := wp9Sessions(timeline.MakeDate(2024, time.January, 2), 60)
	var w wp9Facts
	wp9RegimeBars(&w, dates)
	wp9RegimeSeriesSet(&w, instrument.AddKRXTradingDays(dates[0], -1), dates[0].KSTMarketOpenMicros(), pit.UnitIndex)
	for i, d := range dates[:len(dates)-1] {
		wp9RegimeSeriesSet(&w, d, dates[i+1].KSTMarketOpenMicros(), pit.UnitIndex)
	}
	res, err := engine.Run(w.stream(t), wp9RegimeStrategy(), wp9CourtConfig(instrument.MarketKRXETF))
	if err != nil {
		t.Fatalf("series published the next morning are one session old at every close decision and must be accepted: %v", err)
	}
	if len(res.Fills) == 0 {
		t.Fatalf("regime_switch produced no fills on a fresh-series stream")
	}
}

func TestWP9RegimeSwitchRejectsPartiallyMissingSeries(t *testing.T) {
	t.Parallel()
	dates := wp9Sessions(timeline.MakeDate(2024, time.January, 2), 30)
	var w wp9Facts
	wp9RegimeBars(&w, dates)
	for _, d := range dates {
		w.series(d, d.KSTMarketCloseMicros(), "VKOSPI", pit.UnitIndex, 1800, -2)
	}
	_, err := engine.Run(w.stream(t), wp9RegimeStrategy(), wp9CourtConfig(instrument.MarketKRXETF))
	if !errors.Is(err, errRegimeSeriesMissing) {
		t.Fatalf("a fresh VKOSPI alone cannot stand in for absent USDKRW and KR_3Y_YIELD; want errRegimeSeriesMissing, got %v", err)
	}
}

func wp9NextMorningSeries(w *wp9Facts, d, publishedOn timeline.Date) {
	wp9CalmSeriesSet(w, d, publishedOn.KSTMarketOpenMicros()+30*60*1_000_000)
}

func wp9CalmSeriesSet(w *wp9Facts, d timeline.Date, availUs timeline.UtcMicros) {
	w.series(d, availUs, "VKOSPI", pit.UnitIndex, 1800, -2)
	w.series(d, availUs, "USDKRW", pit.UnitIndex, 133000, -2)
	w.series(d, availUs, "KR_3Y_YIELD", pit.UnitBps, 350, 0)
}

func TestWP9RegimeSwitchMeasuresSeriesLagFromLastCompletedSession(t *testing.T) {
	t.Parallel()
	dates := wp9Sessions(timeline.MakeDate(2024, time.January, 2), 40)
	var w wp9Facts
	wp9RegimeBars(&w, dates)
	wp9NextMorningSeries(&w, instrument.AddKRXTradingDays(dates[0], -1), dates[0])
	for i, d := range dates[:len(dates)-1] {
		wp9NextMorningSeries(&w, d, dates[i+1])
	}
	w.cashDividend(dates[30], "069500", instrument.MarketKRXETF, 50)
	res, err := engine.Run(w.stream(t), wp9RegimeStrategy(), wp9CourtConfig(instrument.MarketKRXETF))
	if err != nil {
		t.Fatalf("at the %s 09:00 distribution step the last completed session is %s, so the %s print published at 09:30 is still within one session: %v", dates[30].ISO(), dates[29].ISO(), dates[28].ISO(), err)
	}
	if len(res.Fills) == 0 {
		t.Fatalf("regime_switch produced no fills on a next-morning-series stream")
	}
}

func TestWP9RegimeSwitchRejectsStalePrintAtPreOpenStep(t *testing.T) {
	t.Parallel()
	dates := wp9Sessions(timeline.MakeDate(2024, time.January, 2), 31)
	bars, last, preOpen := dates[:29], dates[29], dates[30]
	var w wp9Facts
	wp9RegimeBars(&w, bars)
	wp9NextMorningSeries(&w, instrument.AddKRXTradingDays(bars[0], -1), bars[0])
	for i, d := range bars[:len(bars)-1] {
		wp9NextMorningSeries(&w, d, bars[i+1])
	}
	w.cashDividend(preOpen, "069500", instrument.MarketKRXETF, 50)
	_, err := engine.Run(w.stream(t), wp9RegimeStrategy(), wp9CourtConfig(instrument.MarketKRXETF))
	if !errors.Is(err, errRegimeSeriesStale) {
		t.Fatalf("at the %s 09:00 step the last completed session is %s; the newest print is dated %s, two sessions older, so it must fail with errRegimeSeriesStale, got %v", preOpen.ISO(), last.ISO(), bars[len(bars)-2].ISO(), err)
	}
}
