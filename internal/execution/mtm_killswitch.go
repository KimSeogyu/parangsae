package execution

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type markSample struct {
	tsUs  int64
	price fixed.Int128
}

type Watchdog struct {
	venue       spec.VenueSpec
	cal         spec.Calendar
	maxLoss     *MoneyLimit
	enabled     bool
	lastFeedUs  int64
	markWindow  map[spec.InstrumentID][]markSample
	feedSilence int64
	fxStaleDur  int64
}

func NewWatchdog(venue spec.VenueSpec, maxLoss *MoneyLimit) (*Watchdog, error) {
	cal, err := spec.CalendarByName(venue.ExecutionCalendar)
	if err != nil {
		return nil, err
	}
	var silenceUs, fxDurUs int64
	if venue.MaxFeedSilence != "" {
		if d, err := time.ParseDuration(venue.MaxFeedSilence); err == nil {
			silenceUs = d.Microseconds()
		}
	}
	if venue.MaxFXStalenessDuration != "" {
		if d, err := time.ParseDuration(venue.MaxFXStalenessDuration); err == nil {
			fxDurUs = d.Microseconds()
		}
	}
	return &Watchdog{
		venue: venue, cal: cal, maxLoss: maxLoss,
		markWindow:  make(map[spec.InstrumentID][]markSample),
		feedSilence: silenceUs, fxStaleDur: fxDurUs,
	}, nil
}

func (w *Watchdog) Enable(nowUs int64) {
	w.enabled = true
	w.lastFeedUs = nowUs
}

func (w *Watchdog) IsEnabled() bool {
	return w != nil && w.enabled
}

func (w *Watchdog) RecordMarketMark(id spec.InstrumentID, tsUs int64, price fixed.Int128) (bool, string) {
	w.lastFeedUs = max(w.lastFeedUs, tsUs)
	if !w.enabled || price.Sign() <= 0 || w.venue.MaxMarkJumpBps.Int64() <= 0 {
		w.appendMarkSample(id, tsUs, price)
		return false, ""
	}
	med, ok := w.trailingMedian(id, tsUs)
	w.appendMarkSample(id, tsUs, price)
	if !ok || med.Sign() <= 0 {
		return false, ""
	}
	diff, err := price.Sub(med)
	if err != nil {
		return true, "mark_jump_overflow"
	}
	absDiff, _ := diff.Abs()
	bps, err := absDiff.MulDivFloor(fixed.Int128FromRaw(fixed.BpsDenom), med)
	if err != nil || bps.Cmp(fixed.Int128FromRaw(w.venue.MaxMarkJumpBps.Int64())) > 0 {
		return true, fmt.Sprintf("mark jump on %s: %s vs median %s", id, price, med)
	}
	return false, ""
}

func (w *Watchdog) appendMarkSample(id spec.InstrumentID, tsUs int64, price fixed.Int128) {
	if price.Sign() <= 0 {
		return
	}
	cutoff := tsUs - 5*60*1_000_000
	buf := w.markWindow[id]
	kept := buf[:0]
	for _, s := range buf {
		if s.tsUs >= cutoff {
			kept = append(kept, s)
		}
	}
	w.markWindow[id] = append(kept, markSample{tsUs: tsUs, price: price})
}

func (w *Watchdog) trailingMedian(id spec.InstrumentID, tsUs int64) (fixed.Int128, bool) {
	cutoff := tsUs - 5*60*1_000_000
	var vals []fixed.Int128
	for _, s := range w.markWindow[id] {
		if s.tsUs >= cutoff {
			vals = append(vals, s.price)
		}
	}
	if len(vals) == 0 {
		return fixed.Int128{}, false
	}
	slices.SortFunc(vals, func(a, b fixed.Int128) int { return a.Cmp(b) })
	return vals[len(vals)/2], true
}

func (w *Watchdog) CheckFeedAndFX(nowUs int64, lastFX map[string]runtime.FXSnapshot) (bool, string) {
	if !w.enabled {
		return false, ""
	}
	if w.feedSilence > 0 && w.lastFeedUs > 0 && nowUs-w.lastFeedUs > w.feedSilence {
		return true, fmt.Sprintf("feed silence %dus > %dus", nowUs-w.lastFeedUs, w.feedSilence)
	}
	for pair, fx := range lastFX {
		if w.isFXStale(nowUs, fx.TsUtcUs) {
			return true, fmt.Sprintf("stale FX %s at %d", pair, fx.TsUtcUs)
		}
	}
	return false, ""
}

func (w *Watchdog) isFXStale(nowUs, tsUs int64) bool {
	if tsUs <= 0 || tsUs > nowUs {
		return true
	}
	if !w.cal.Is24x7() && w.venue.MaxFXStalenessSessions > 0 {
		curDay := w.cal.PrevOrSameTradingDay(w.cal.TradingDateAt(nowUs))
		limitDay := w.cal.AddTradingDays(w.cal.TradingDateAt(tsUs), w.venue.MaxFXStalenessSessions)
		return curDay.After(limitDay)
	}
	return w.fxStaleDur > 0 && nowUs-tsUs > w.fxStaleDur
}

func (w *Watchdog) EvaluateMTMBreach(st *runtime.RuntimeState, gl *ledger.GLControl, realm spec.Realm, nowUs int64) (bool, fixed.Int128, error) {
	if !w.enabled || w.maxLoss == nil || w.maxLoss.Amount.Sign() <= 0 || gl == nil {
		return false, fixed.Int128{}, nil
	}
	baseAsset := w.venue.AccountBaseCurrency
	fx3 := NewFXLookup(st.LastFX(), nowUs)
	marks := st.LastMarks()
	markFn := func(id spec.InstrumentID) (ledger.MarkQuote, bool) {
		mq, ok := marks[id]
		return mq, ok
	}
	eqNow, err := gl.AccountEquity(nowUs, baseAsset, markFn, fx3)
	if err != nil {
		return false, fixed.Int128{}, err
	}
	base := st.DailyPnLBaseline(realm)
	if base.RolloverDate == "" {
		return false, eqNow, nil
	}
	pnl, err := eqNow.Sub(base.EquityRollover)
	if err != nil {
		return false, eqNow, err
	}
	pnl, err = pnl.Sub(base.NetExternalCashFlowToday)
	if err != nil {
		return false, eqNow, err
	}
	limitBase, err := ConvertViaFX(w.maxLoss.Amount, w.maxLoss.Asset, baseAsset, fx3)
	if err != nil {
		return false, eqNow, err
	}
	negLimit, _ := limitBase.Neg()
	return pnl.Cmp(negLimit) < 0, eqNow, nil
}

func (w *Watchdog) NeedsDailyRollover(st *runtime.RuntimeState, realm spec.Realm, nowUs int64) (string, int64, bool) {
	curDate, boundaryUs := currentRolloverBoundary(w.venue.RolloverRule, nowUs)
	base := st.DailyPnLBaseline(realm)
	if base.RolloverDate == "" || (curDate > base.RolloverDate && nowUs >= boundaryUs) {
		return curDate, boundaryUs, true
	}
	return "", 0, false
}

func currentRolloverBoundary(rule spec.RolloverRule, nowUs int64) (string, int64) {
	offsetSec := rolloverTimezoneOffsetSec(rule.Timezone, nowUs)
	localUs := nowUs + int64(offsetSec)*1_000_000
	localT := time.UnixMicro(localUs).UTC()
	dateStr := fmt.Sprintf("%04d-%02d-%02d", localT.Year(), int(localT.Month()), localT.Day())
	boundaryLocal := time.Date(localT.Year(), localT.Month(), localT.Day(), rule.Hour, rule.Minute, 0, 0, time.UTC)
	boundaryUTCUs := boundaryLocal.UnixMicro() - int64(offsetSec)*1_000_000
	if nowUs < boundaryUTCUs {
		prev := boundaryLocal.AddDate(0, 0, -1)
		dateStr = fmt.Sprintf("%04d-%02d-%02d", prev.Year(), int(prev.Month()), prev.Day())
		boundaryUTCUs -= 24 * 3600 * 1_000_000
	}
	return dateStr, boundaryUTCUs
}

func rolloverTimezoneOffsetSec(tz string, nowUs int64) int {
	switch tz {
	case "Asia/Seoul":
		return 9 * 3600
	case "America/New_York":
		d := timeline.DateFromNYMicros(timeline.UtcMicros(nowUs))
		if d.USMarketOpenMicros() == timeline.UtcMicros(d.TimeUTC().UnixMicro()+13*3600*1_000_000+30*60*1_000_000) {
			return -4 * 3600
		}
		return -5 * 3600
	default:
		return 0
	}
}

func buildDailyRolloverFact(realm spec.Realm, dateStr string, boundaryUs int64, eq fixed.Int128) (timeline.Fact, error) {
	raw, err := json.Marshal(runtime.DailyRolloverPayload{
		RolloverDate: dateStr, RolloverTsUtcUs: boundaryUs, EquityRollover: eq,
	})
	if err != nil {
		return timeline.Fact{}, err
	}
	ts := timeline.Timestamps{SourceEvent: boundaryUs, SourceAvailable: boundaryUs, LocalReceived: boundaryUs}
	return timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceKillSwitch, ReasonCode: "daily_rollover",
		RealmKey: realm.String(), RawJSON: raw,
	}), nil
}

func buildDailyLossBreachedFact(realm spec.Realm, nowUs int64) timeline.Fact {
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	return timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceKillSwitch, ReasonCode: "daily_loss_breached",
		HaltReasonMask: uint16(runtime.HaltDailyLoss), RealmKey: realm.String(),
	})
}
