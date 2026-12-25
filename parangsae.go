// Package parangsae provides a causal multi-asset backtesting and epistemic validation facade.
package parangsae

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

//go:embed spec/markets/*.json
var embeddedMarketsFS embed.FS

// EmbeddedMarketsFS returns the embedded spec/markets filesystem containing default market specs.
func EmbeddedMarketsFS() (fs.FS, error) {
	return fs.Sub(embeddedMarketsFS, "spec/markets")
}

// Realm identifies an isolated execution environment, venue, and account.
type Realm struct{ Env, VenueID, AccountID string }

// InstrumentID uniquely identifies a tradable or reference instrument.
type InstrumentID struct{ VenueID, MarketType, NativeSymbol string }

// FactKind identifies the kind of market or corporate-action fact.
type FactKind string

const (
	// FactBar represents an OHLCV price bar.
	FactBar FactKind = "bar"
	// FactFundingRate represents a perpetual funding rate observation.
	FactFundingRate FactKind = "funding_rate"
	// FactMarkIndex represents a mark and index price observation.
	FactMarkIndex FactKind = "mark_index"
	// FactFXRate represents a foreign-exchange conversion rate.
	FactFXRate FactKind = "fx_rate"
	// FactUniverseStatus represents listing status transitions.
	FactUniverseStatus FactKind = "universe_status"
	// FactSeries represents a named macro or benchmark time series point.
	FactSeries FactKind = "series"
	// FactDividend represents a cash dividend corporate action.
	FactDividend FactKind = "dividend"
	// FactSplit represents a stock split or reverse split corporate action.
	FactSplit FactKind = "split"
)

// BarData holds decimal string fields of an OHLCV price bar.
type BarData struct{ Open, High, Low, Close, Volume, PrevClose string }

// FundingRateData holds the decimal funding rate string.
type FundingRateData struct{ Rate string }

// MarkIndexData holds mark, index, and optional underlying reference close prices.
type MarkIndexData struct{ Mark, Index, UnderlyingRefClose string }

// FXRateData holds a foreign-exchange pair and conversion rate.
type FXRateData struct{ FromAsset, ToAsset, Rate string }

// UniverseStatusData holds the listing status string.
type UniverseStatusData struct{ Status string }

// SeriesData holds a named time series observation.
type SeriesData struct{ Name, Value, Unit, RevisionID string }

// DividendData holds a cash dividend amount per share.
type DividendData struct{ CashPerShare string }

// SplitData holds a split ratio Num/Den.
type SplitData struct{ Num, Den int64 }

// BarInput specifies inputs to construct an OHLCV bar Fact.
type BarInput struct {
	AvailUs                                   int64
	ID                                        InstrumentID
	Open, High, Low, Close, Volume, PrevClose string
	VerifiedRaw                               bool
}

// SeriesInput specifies inputs to construct a named series Fact.
type SeriesInput struct {
	AvailUs                       int64
	ID                            InstrumentID
	Name, Value, Unit, RevisionID string
}

// Fact represents an immutable bitemporal market or corporate-action observation.
type Fact struct {
	id                 InstrumentID
	fromAsset, toAsset string
	raw                timeline.Fact
}

// Kind returns the facade FactKind of the fact.
func (f Fact) Kind() FactKind {
	switch f.raw.Kind {
	case timeline.FactBar:
		return FactBar
	case timeline.FactFundingRate:
		return FactFundingRate
	case timeline.FactMarkIndex:
		return FactMarkIndex
	case timeline.FactFXRate:
		return FactFXRate
	case timeline.FactUniverseStatus:
		return FactUniverseStatus
	case timeline.FactSeries:
		return FactSeries
	case timeline.FactCorpAction:
		if ca, ok := f.raw.CorpActionData(); ok && ca.Kind == timeline.CorpActionCashDividend {
			return FactDividend
		}
		if ca, ok := f.raw.CorpActionData(); ok && (ca.Kind == timeline.CorpActionSplit || ca.Kind == timeline.CorpActionReverseSplit) {
			return FactSplit
		}
	}
	return ""
}

// InstrumentID returns the instrument identifier associated with the fact.
func (f Fact) InstrumentID() InstrumentID { return f.id }

// Bar extracts bar data when the fact is FactBar.
func (f Fact) Bar() (BarData, bool) {
	b, ok := f.raw.Bar()
	return BarData{b.Open.String(), b.High.String(), b.Low.String(), b.Close.String(), b.Volume.String(), b.PrevClose.String()}, ok
}

// FundingRate extracts funding rate data when the fact is FactFundingRate.
func (f Fact) FundingRate() (FundingRateData, bool) {
	r, _, ok := f.raw.FundingRate()
	return FundingRateData{r.String()}, ok
}

// MarkIndex extracts mark and index data when the fact is FactMarkIndex.
func (f Fact) MarkIndex() (MarkIndexData, bool) {
	mi, ok := f.raw.MarkIndex()
	return MarkIndexData{mi.Mark.String(), mi.Index.String(), mi.UnderlyingRefClose.String()}, ok
}

// FXRate extracts foreign-exchange rate data when the fact is FactFXRate.
func (f Fact) FXRate() (FXRateData, bool) {
	rate, ok := f.raw.FXRate()
	from, to := f.fromAsset, f.toAsset
	if ok && from == "" && to == "" {
		from, to, _ = strings.Cut(f.id.NativeSymbol, "/")
	}
	return FXRateData{from, to, rate.String()}, ok
}

// UniverseStatus extracts universe status data when the fact is FactUniverseStatus.
func (f Fact) UniverseStatus() (UniverseStatusData, bool) {
	code, ok := f.raw.UniverseStatus()
	names := [3]string{"listed", "halted", "delisted"}
	if !ok || int(code) >= len(names) {
		return UniverseStatusData{}, false
	}
	return UniverseStatusData{names[code]}, true
}

// Series extracts series data when the fact is FactSeries.
func (f Fact) Series() (SeriesData, bool) {
	sm, ok := f.raw.SeriesMeta()
	return SeriesData{sm.Series, sm.Value.String(), sm.Unit.String(), sm.RevisionID}, ok
}

// Dividend extracts dividend data when the fact is FactDividend.
func (f Fact) Dividend() (DividendData, bool) {
	ca, ok := f.raw.CorpActionData()
	if !ok || ca.Kind != timeline.CorpActionCashDividend {
		return DividendData{}, false
	}
	return DividendData{ca.CashPerShare.String()}, true
}

// Split extracts split ratio data when the fact is FactSplit.
func (f Fact) Split() (SplitData, bool) {
	ca, ok := f.raw.CorpActionData()
	if !ok || (ca.Kind != timeline.CorpActionSplit && ca.Kind != timeline.CorpActionReverseSplit) {
		return SplitData{}, false
	}
	return SplitData{ca.Num, ca.Den}, true
}

// Intent describes an order submission or cancellation emitted by a strategy.
type Intent struct {
	Action, TargetClientOrderID string
	Realm                       Realm
	InstrumentID                InstrumentID
	Side, OrderType, TIF        string
	Qty, LimitPrice, StopPrice  string
	ReduceOnly                  bool
	LocateID                    string
}

// PortfolioView provides read-only point-in-time access to account balances, positions, and marks.
type PortfolioView interface {
	DefaultRealm() Realm
	Realms() []Realm
	RealmForInstrument(id InstrumentID) (Realm, bool)
	Cash(realm Realm, asset string) string
	FreeMargin(realm Realm, asset string) (string, error)
	PositionQty(realm Realm, id InstrumentID) string
	HeldInstruments(realm Realm) []InstrumentID
	MarkPrice(id InstrumentID) (string, bool)
	WorkingOrders(realm Realm, id InstrumentID) []string
	Equity(realm Realm, quoteAsset string) (string, error)
}

// NewBarFact constructs a FactBar from validated decimal bar inputs.
func NewBarFact(in BarInput) (Fact, error) {
	ts, err := makeFactTS(in.AvailUs, in.ID, true)
	if err != nil {
		return Fact{}, err
	}
	vals, err := parseBarDecimals(in)
	if err != nil {
		return Fact{}, err
	}
	var flags uint16
	if in.VerifiedRaw {
		flags |= timeline.FactFlagBarVerifiedRaw
	}
	p := timeline.BarPayload{Symbol: in.ID.NativeSymbol, Open: vals[0], High: vals[1], Low: vals[2], Close: vals[3], Volume: vals[4], PrevClose: vals[5], Flags: flags}
	return Fact{id: in.ID, raw: timeline.NewBarFact(ts, 0, p)}, nil
}

func parseBarDecimals(in BarInput) ([6]fixed.Int128, error) {
	var out [6]fixed.Int128
	for i, s := range [4]string{in.Open, in.High, in.Low, in.Close} {
		v, err := parseDec(s, true)
		if err != nil {
			return out, err
		}
		out[i] = v
	}
	if out[2].Cmp(out[0]) > 0 || out[2].Cmp(out[3]) > 0 || out[0].Cmp(out[1]) > 0 || out[3].Cmp(out[1]) > 0 {
		return out, errors.New("parangsae: invalid bar OHLC ordering")
	}
	var err error
	if out[4], err = parseDec(in.Volume, false); err != nil {
		return out, err
	}
	if strings.TrimSpace(in.PrevClose) != "" {
		out[5], err = parseDec(in.PrevClose, false)
	}
	return out, err
}

// NewDividendFact constructs a FactDividend corporate-action fact.
func NewDividendFact(availUs int64, id InstrumentID, cashPerShare string) (Fact, error) {
	ts, err := makeFactTS(availUs, id, true)
	if err != nil {
		return Fact{}, err
	}
	cash, err := parseDec(cashPerShare, true)
	if err != nil {
		return Fact{}, err
	}
	return Fact{id: id, raw: timeline.NewCorpActionFact(ts, 0, timeline.CorpActionPayload{Kind: timeline.CorpActionCashDividend, CashPerShare: cash})}, nil
}

// NewSplitFact constructs a FactSplit corporate-action fact for ratio num/den.
func NewSplitFact(availUs int64, id InstrumentID, num, den int64) (Fact, error) {
	ts, err := makeFactTS(availUs, id, true)
	if err != nil {
		return Fact{}, err
	}
	if num <= 0 || den <= 0 {
		return Fact{}, errors.New("parangsae: split num and den must be positive")
	}
	kind := timeline.CorpActionSplit
	if num < den {
		kind = timeline.CorpActionReverseSplit
	}
	return Fact{id: id, raw: timeline.NewCorpActionFact(ts, 0, timeline.CorpActionPayload{Kind: kind, Num: num, Den: den})}, nil
}

// NewFundingRateFact constructs a FactFundingRate observation.
func NewFundingRateFact(availUs int64, id InstrumentID, rate string) (Fact, error) {
	ts, err := makeFactTS(availUs, id, true)
	if err != nil {
		return Fact{}, err
	}
	r, err := fixed.ParseInt128(rate)
	if err != nil {
		return Fact{}, err
	}
	return Fact{id: id, raw: timeline.NewFundingRateFact(ts, 0, r, fixed.Int128{})}, nil
}

// NewMarkIndexFact constructs a FactMarkIndex observation with zero underlying reference close.
func NewMarkIndexFact(availUs int64, id InstrumentID, mark, index string) (Fact, error) {
	ts, err := makeFactTS(availUs, id, true)
	if err != nil {
		return Fact{}, err
	}
	m, err1 := parseDec(mark, true)
	idx, err2 := parseDec(index, true)
	if err := errors.Join(err1, err2); err != nil {
		return Fact{}, err
	}
	return Fact{id: id, raw: timeline.NewMarkIndexFact(ts, 0, timeline.MarkIndexPayload{Mark: m, Index: idx})}, nil
}

// NewFXRateFact constructs a FactFXRate observation from fromAsset to toAsset.
func NewFXRateFact(availUs int64, fromAsset, toAsset, rate string) (Fact, error) {
	from, to := strings.ToUpper(strings.TrimSpace(fromAsset)), strings.ToUpper(strings.TrimSpace(toAsset))
	if availUs <= 0 || from == "" || to == "" || from == to {
		return Fact{}, errors.New("parangsae: invalid fx timestamp or asset pair")
	}
	r, err := parseDec(rate, true)
	if err != nil {
		return Fact{}, err
	}
	id := InstrumentID{string(spec.VenueIDFX), string(spec.MarketFX), from + "/" + to}
	ts := timeline.Timestamps{SourceEvent: availUs, SourceAvailable: availUs, LocalReceived: availUs}
	return Fact{id: id, fromAsset: from, toAsset: to, raw: timeline.NewFXRateFact(ts, 0, r)}, nil
}

// NewUniverseStatusFact constructs a FactUniverseStatus observation.
func NewUniverseStatusFact(availUs int64, id InstrumentID, status string) (Fact, error) {
	ts, err := makeFactTS(availUs, id, true)
	if err != nil {
		return Fact{}, err
	}
	code, ok := map[string]uint8{"listed": timeline.UniverseListed, "halted": timeline.UniverseHalted, "delisted": timeline.UniverseDelisted}[strings.ToLower(strings.TrimSpace(status))]
	if !ok {
		return Fact{}, fmt.Errorf("parangsae: invalid universe status %q", status)
	}
	return Fact{id: id, raw: timeline.NewUniverseStatusFact(ts, 0, code)}, nil
}

// NewSeriesFact constructs a FactSeries observation.
func NewSeriesFact(in SeriesInput) (Fact, error) {
	ts, err := makeFactTS(in.AvailUs, in.ID, false)
	if err != nil {
		return Fact{}, err
	}
	val, err1 := fixed.ParseInt128(in.Value)
	unit, err2 := timeline.ParseMetricUnit(in.Unit)
	if err := errors.Join(err1, err2); err != nil {
		return Fact{}, err
	}
	p := timeline.SeriesPayload{
		Date: timeline.DateFromUTCMicros(timeline.UtcMicros(in.AvailUs)), Series: in.Name,
		Symbol: in.ID.NativeSymbol, Unit: unit, Value: val, RevisionID: in.RevisionID, AvailableTs: in.AvailUs,
	}
	if err := timeline.ValidateSeriesPayload(p); err != nil {
		return Fact{}, err
	}
	return Fact{id: in.ID, raw: timeline.NewSeriesFact(ts, 0, p)}, nil
}

func makeFactTS(availUs int64, id InstrumentID, requireID bool) (timeline.Timestamps, error) {
	if availUs <= 0 {
		return timeline.Timestamps{}, timeline.ErrInvalidTimestamp
	}
	sid := toSpecID(id)
	if requireID || !sid.IsZero() {
		if err := sid.Validate(); err != nil {
			return timeline.Timestamps{}, err
		}
	}
	return timeline.Timestamps{SourceEvent: availUs, SourceAvailable: availUs, LocalReceived: availUs}, nil
}

func parseDec(raw string, posOnly bool) (fixed.Int128, error) {
	v, err := fixed.ParseInt128(raw)
	if err != nil {
		return fixed.Int128{}, err
	}
	if (posOnly && v.Sign() <= 0) || (!posOnly && v.Sign() < 0) {
		return fixed.Int128{}, errors.New("parangsae: out-of-range decimal")
	}
	return v, nil
}
