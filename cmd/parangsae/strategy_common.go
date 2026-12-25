package main

import (
	"errors"
	"strconv"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	buyReserveHeadroomBps  int64 = 100
	maxAbsReturnBps        int64 = 1_000_000
	rebalanceReserveBps    int64 = 150
	defaultRebalanceDriftB int64 = 500
	inverseVolScale        int64 = 10 * fixed.Scale
)

var (
	errRegimeSeriesMissing = errors.New("regime series is missing")
	errRegimeSeriesStale   = errors.New("regime series is stale")
	errRegimeSeriesInvalid = errors.New("regime series is unusable")
)

type stratBar struct {
	ID        spec.InstrumentID `json:"id"`
	Date      timeline.Date     `json:"date"`
	Open      fixed.Int128      `json:"open"`
	High      fixed.Int128      `json:"high"`
	Low       fixed.Int128      `json:"low"`
	Close     fixed.Int128      `json:"close"`
	PrevClose fixed.Int128      `json:"prev_close"`
	Volume    fixed.Int128      `json:"volume"`
	Flags     uint16            `json:"flags"`
	AvailUs   int64             `json:"avail_us"`
}

type stratSeriesRecord struct {
	Date    timeline.Date       `json:"date"`
	Series  string              `json:"series"`
	Symbol  string              `json:"symbol"`
	Unit    timeline.MetricUnit `json:"unit"`
	Value   fixed.Int128        `json:"value"`
	AvailUs int64               `json:"avail_us"`
}

type stratFeedState struct {
	LatestBars    map[spec.InstrumentID]stratBar `json:"latest_bars"`
	SymToID       map[string]spec.InstrumentID   `json:"sym_to_id"`
	StepBars      []stratBar                     `json:"step_bars"`
	LatestSeries  map[string]stratSeriesRecord   `json:"latest_series"`
	SeriesHistory map[string][]stratSeriesRecord `json:"series_history"`
}

func newStratFeedState() stratFeedState {
	return stratFeedState{
		LatestBars:    make(map[spec.InstrumentID]stratBar),
		SymToID:       make(map[string]spec.InstrumentID),
		LatestSeries:  make(map[string]stratSeriesRecord),
		SeriesHistory: make(map[string][]stratSeriesRecord),
	}
}

func (s *stratFeedState) ensureInit() {
	if s.LatestBars == nil {
		*s = newStratFeedState()
	}
}

func seriesMapKey(series, symbol string) string {
	return series + "\x00" + symbol
}

func krxCalendar() spec.Calendar {
	cal, _ := spec.CalendarByName("KRX")
	return cal
}

func tradingDateForID(id spec.InstrumentID, availUs int64) timeline.Date {
	switch id.VenueID {
	case spec.VenueIDKRX:
		return timeline.DateFromKSTMicros(timeline.UtcMicros(availUs))
	case spec.VenueIDUS:
		return timeline.DateFromNYMicros(timeline.UtcMicros(availUs))
	default:
		return timeline.DateFromUTCMicros(timeline.UtcMicros(availUs))
	}
}

func isVerifiedTradedBar(b stratBar) bool {
	if b.Flags&(timeline.FactFlagBarHalted|timeline.FactFlagBarDelisted) != 0 {
		return false
	}
	return b.Flags&timeline.FactFlagBarVerifiedRaw != 0 && b.Volume.Sign() > 0 && b.Close.Sign() > 0
}

func (s *stratFeedState) onFact(f timeline.Fact, availUs int64, view runtime.PortfolioView) {
	s.ensureInit()
	switch f.Kind {
	case timeline.FactBar:
		s.recordBar(f, availUs, view)
	case timeline.FactSeries:
		s.recordSeries(f, availUs)
	}
}

func (s *stratFeedState) recordBar(f timeline.Fact, availUs int64, view runtime.PortfolioView) {
	b, ok := f.Bar()
	if !ok {
		return
	}
	id, ok := view.InstrumentByKey(f.InstrumentKey)
	if !ok || id.IsZero() {
		return
	}
	sb := stratBar{
		ID: id, Date: tradingDateForID(id, availUs),
		Open: b.Open, High: b.High, Low: b.Low, Close: b.Close,
		PrevClose: b.PrevClose, Volume: b.Volume, Flags: b.Flags, AvailUs: availUs,
	}
	s.LatestBars[id] = sb
	s.SymToID[id.NativeSymbol] = id
	s.StepBars = append(s.StepBars, sb)
}

func (s *stratFeedState) recordSeries(f timeline.Fact, availUs int64) {
	sm, ok := f.SeriesMeta()
	if !ok {
		return
	}
	rec := stratSeriesRecord{
		Date: sm.Date, Series: sm.Series, Symbol: sm.Symbol,
		Unit: sm.Unit, Value: sm.Value, AvailUs: availUs,
	}
	k := seriesMapKey(sm.Series, sm.Symbol)
	s.LatestSeries[k] = rec
	s.SeriesHistory[k] = append(s.SeriesHistory[k], rec)
}

func (s *stratFeedState) clearStep() {
	s.StepBars = s.StepBars[:0]
}

func (s *stratFeedState) idForSymbol(sym string, view runtime.PortfolioView) (spec.InstrumentID, bool) {
	if id, ok := s.SymToID[sym]; ok {
		return id, true
	}
	if view == nil {
		return spec.InstrumentID{}, false
	}
	for _, e := range view.Entries() {
		if e.ID.NativeSymbol == sym {
			return e.ID, true
		}
	}
	return spec.InstrumentID{}, false
}

func sizeFiveSlotEntry(remCash, rawClose fixed.Int128) (fixed.Int128, fixed.Int128, bool) {
	if remCash.Sign() <= 0 || rawClose.Sign() <= 0 {
		return fixed.Int128{}, fixed.Int128{}, false
	}
	headNum := fixed.Int128FromRaw(fixed.BpsDenom + buyReserveHeadroomBps)
	headDen := fixed.Int128FromRaw(fixed.BpsDenom)
	unitCost, err := rawClose.MulDivCeil(headNum, headDen)
	if err != nil || unitCost.Sign() <= 0 {
		return fixed.Int128{}, fixed.Int128{}, false
	}
	slotCash, err := remCash.MulDivFloor(fixed.Int128FromRaw(1), fixed.Int128FromRaw(5))
	if err != nil || slotCash.Sign() <= 0 {
		return fixed.Int128{}, fixed.Int128{}, false
	}
	sharesRaw, err := slotCash.MulDivFloor(fixed.Int128FromRaw(1), unitCost)
	if err != nil {
		return fixed.Int128{}, fixed.Int128{}, false
	}
	shares, err := sharesRaw.RawToInt64()
	if err != nil || shares <= 0 {
		return fixed.Int128{}, fixed.Int128{}, false
	}
	qty, err := fixed.Int128FromInt(shares)
	if err != nil {
		return fixed.Int128{}, fixed.Int128{}, false
	}
	reserved, err := qty.MulDivCeil(unitCost, fixed.ScaleInt128)
	if err != nil || reserved.Sign() <= 0 || reserved.Cmp(remCash) > 0 {
		return fixed.Int128{}, fixed.Int128{}, false
	}
	return qty, reserved, true
}

func clampedReturnBps(cur, prev fixed.Int128) (int64, bool) {
	if cur.Sign() <= 0 || prev.Sign() <= 0 {
		return 0, false
	}
	diff, err := cur.Sub(prev)
	if err != nil {
		if cur.Cmp(prev) > 0 {
			return maxAbsReturnBps, true
		}
		return -maxAbsReturnBps, true
	}
	bps128, err := diff.MulDivTrunc(fixed.Int128FromRaw(fixed.BpsDenom), prev)
	if err != nil {
		if diff.Sign() > 0 {
			return maxAbsReturnBps, true
		}
		return -maxAbsReturnBps, true
	}
	bps, err := bps128.RawToInt64()
	if err != nil {
		if bps128.Sign() > 0 {
			return maxAbsReturnBps, true
		}
		return -maxAbsReturnBps, true
	}
	if bps > maxAbsReturnBps {
		return maxAbsReturnBps, true
	}
	if bps < -maxAbsReturnBps {
		return -maxAbsReturnBps, true
	}
	return bps, true
}

func realmForInstrument(view runtime.PortfolioView, id spec.InstrumentID) spec.Realm {
	if r, ok := view.RealmForInstrument(id); ok {
		return r
	}
	return view.DefaultRealm()
}

func hasWorkingOrder(view runtime.PortfolioView, id spec.InstrumentID) bool {
	return len(view.WorkingOrders(realmForInstrument(view, id), id)) > 0
}

func longPositionQty(view runtime.PortfolioView, id spec.InstrumentID) fixed.Int128 {
	pos := view.Position(realmForInstrument(view, id), id)
	if pos.NetQty.Sign() <= 0 {
		return fixed.Int128{}
	}
	return pos.NetQty
}

func shortPositionQty(view runtime.PortfolioView, id spec.InstrumentID) fixed.Int128 {
	pos := view.Position(realmForInstrument(view, id), id)
	if pos.NetQty.Sign() >= 0 {
		return fixed.Int128{}
	}
	absQ, _ := pos.NetQty.Abs()
	return absQ
}

type intentBuildReq struct {
	id        spec.InstrumentID
	realm     spec.Realm
	side      spec.Side
	orderType spec.OrderType
	tif       spec.TimeInForce
	qty       fixed.Int128
	limitPx   fixed.Int128
	reduce    bool
	locateID  string
	intentID  string
}

func buildIntent(req intentBuildReq) runtime.Intent {
	return runtime.Intent{
		IntentID:     req.intentID,
		Action:       runtime.IntentSubmit,
		Realm:        req.realm,
		InstrumentID: req.id,
		Side:         req.side,
		OrderType:    req.orderType,
		TIF:          req.tif,
		Qty:          req.qty,
		LimitPrice:   req.limitPx,
		ReduceOnly:   req.reduce,
		LocateID:     req.locateID,
	}
}

func makeIntentID(prefix, sym string, availUs int64) string {
	return prefix + ":" + sym + ":" + strconv.FormatInt(availUs, 10)
}
