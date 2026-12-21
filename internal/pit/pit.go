package pit

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/timeline"
)

var (
	ErrExtremeYield       = errors.New("pit: yield exceeds sanity bound")
	ErrFutureLeak         = errors.New("pit: future observation leaked")
	ErrEmptyRceptNo       = errors.New("pit: disclosure rcept_no required")
	ErrSupersedesCycle    = errors.New("pit: disclosure supersedes cycle or duplicate rcept_no")
	ErrInvalidSupersedes  = errors.New("pit: invalid disclosure supersedes target")
	ErrInvalidSplitRatio  = errors.New("pit: split ratio num and den must be positive")
	ErrInvalidMetricValue = errors.New("pit: invalid metric value or scale")
	ErrInvalidMetricUnit  = errors.New("pit: invalid metric unit")
	ErrInvalidFundamental = errors.New("pit: invalid fundamental record")
	ErrInvalidSeries      = errors.New("pit: invalid series record")
)

type DisclosureRecord struct {
	RceptNo     string
	Supersedes  string
	StockCode   string
	ReportName  string
	EventTs     timeline.EventTs
	AvailableTs timeline.AvailableTs
	Payload     any
}

func disclosureLess(a, b DisclosureRecord) bool {
	if a.AvailableTs.Micros() != b.AvailableTs.Micros() {
		return a.AvailableTs.Micros() < b.AvailableTs.Micros()
	}
	return a.RceptNo < b.RceptNo
}

type DisclosureIndex struct {
	byRcept    map[string]DisclosureRecord
	parent     map[string]string
	children   map[string][]string
	superseded map[string]bool
	active     []DisclosureRecord
}

func NewDisclosureIndex() *DisclosureIndex {
	return &DisclosureIndex{
		byRcept:    make(map[string]DisclosureRecord),
		parent:     make(map[string]string),
		children:   make(map[string][]string),
		superseded: make(map[string]bool),
	}
}

func (idx *DisclosureIndex) HasRcept(rceptNo string) bool {
	if idx == nil {
		return false
	}
	_, ok := idx.byRcept[strings.TrimSpace(rceptNo)]
	return ok
}

func (idx *DisclosureIndex) Add(rec DisclosureRecord) error {
	rceptNo := strings.TrimSpace(rec.RceptNo)
	if rceptNo == "" {
		return ErrEmptyRceptNo
	}
	rec.RceptNo = rceptNo
	rec.Supersedes = strings.TrimSpace(rec.Supersedes)
	rec.StockCode = strings.TrimSpace(rec.StockCode)
	if _, exists := idx.byRcept[rec.RceptNo]; exists {
		return fmt.Errorf("%w: duplicate %s", ErrSupersedesCycle, rec.RceptNo)
	}
	lineageSym := rec.StockCode
	if rec.Supersedes != "" {
		cur := rec.Supersedes
		for hops := 0; cur != ""; hops++ {
			if cur == rec.RceptNo || hops > len(idx.parent) {
				return fmt.Errorf("%w: %s -> %s", ErrSupersedesCycle, rec.RceptNo, rec.Supersedes)
			}
			if anc, ok := idx.byRcept[cur]; ok && anc.StockCode != "" {
				if lineageSym != "" && anc.StockCode != lineageSym {
					return fmt.Errorf("%w: cross-symbol supersede %s(%s) -> %s(%s)", ErrInvalidSupersedes, rec.RceptNo, lineageSym, anc.RceptNo, anc.StockCode)
				}
				lineageSym = anc.StockCode
			}
			cur = idx.parent[cur]
		}
		if prev, ok := idx.byRcept[rec.Supersedes]; ok {
			if rec.AvailableTs.Micros() < prev.AvailableTs.Micros() {
				return fmt.Errorf("%w: older available_ts %d supersedes newer %d (%s -> %s)", ErrInvalidSupersedes, rec.AvailableTs.Micros(), prev.AvailableTs.Micros(), rec.RceptNo, prev.RceptNo)
			}
		}
	}
	for _, childID := range idx.children[rec.RceptNo] {
		if child, ok := idx.byRcept[childID]; ok {
			if child.AvailableTs.Micros() < rec.AvailableTs.Micros() {
				return fmt.Errorf("%w: older available_ts %d supersedes newer %d (%s -> %s)", ErrInvalidSupersedes, child.AvailableTs.Micros(), rec.AvailableTs.Micros(), child.RceptNo, rec.RceptNo)
			}
		}
	}
	descQueue := append([]string(nil), idx.children[rec.RceptNo]...)
	seenDesc := make(map[string]bool, len(descQueue))
	for len(descQueue) > 0 {
		id := descQueue[0]
		descQueue = descQueue[1:]
		if seenDesc[id] {
			continue
		}
		seenDesc[id] = true
		if desc, ok := idx.byRcept[id]; ok && desc.StockCode != "" {
			if lineageSym != "" && desc.StockCode != lineageSym {
				return fmt.Errorf("%w: cross-symbol supersede %s(%s) -> %s(%s)", ErrInvalidSupersedes, desc.RceptNo, desc.StockCode, rec.RceptNo, lineageSym)
			}
			lineageSym = desc.StockCode
		}
		descQueue = append(descQueue, idx.children[id]...)
	}
	rec.Payload = timeline.ClonePayload(rec.Payload)
	if rec.Supersedes != "" {
		idx.parent[rec.RceptNo] = rec.Supersedes
		idx.children[rec.Supersedes] = append(idx.children[rec.Supersedes], rec.RceptNo)
		if !idx.superseded[rec.Supersedes] {
			idx.superseded[rec.Supersedes] = true
			idx.removeActive(rec.Supersedes)
		}
	}
	idx.byRcept[rec.RceptNo] = rec
	if !idx.superseded[rec.RceptNo] {
		idx.insertActive(rec)
	}
	return nil
}

func (idx *DisclosureIndex) removeActive(rceptNo string) {
	prev, ok := idx.byRcept[rceptNo]
	if !ok || len(idx.active) == 0 {
		return
	}
	pos := sort.Search(len(idx.active), func(i int) bool {
		return !disclosureLess(idx.active[i], prev)
	})
	if pos < len(idx.active) && idx.active[pos].RceptNo == rceptNo {
		copy(idx.active[pos:], idx.active[pos+1:])
		idx.active[len(idx.active)-1] = DisclosureRecord{}
		idx.active = idx.active[:len(idx.active)-1]
	}
}

func (idx *DisclosureIndex) insertActive(rec DisclosureRecord) {
	n := len(idx.active)
	if n == 0 || disclosureLess(idx.active[n-1], rec) {
		idx.active = append(idx.active, rec)
		return
	}
	pos := sort.Search(n, func(i int) bool {
		return disclosureLess(rec, idx.active[i])
	})
	idx.active = append(idx.active, DisclosureRecord{})
	copy(idx.active[pos+1:], idx.active[pos:])
	idx.active[pos] = rec
}

func (idx *DisclosureIndex) Active() []DisclosureRecord {
	if idx == nil || len(idx.active) == 0 {
		return []DisclosureRecord{}
	}
	out := make([]DisclosureRecord, len(idx.active))
	for i, rec := range idx.active {
		rec.Payload = timeline.ClonePayload(rec.Payload)
		out[i] = rec
	}
	return out
}

func ResolveDisclosuresAt(records []DisclosureRecord, decision timeline.DecisionTime) ([]DisclosureRecord, error) {
	idx := NewDisclosureIndex()
	for _, r := range records {
		if r.AvailableTs.Micros() > decision.Micros() {
			continue
		}
		if err := idx.Add(r); err != nil {
			return nil, err
		}
	}
	return idx.Active(), nil
}

type BarHygiene uint8

const (
	HygieneOK BarHygiene = iota
	HygieneDelisted
	HygieneZeroPrice
	HygieneInvalidOHLC
	HygieneHalted
	HygieneUnverifiedRaw
	HygieneTickGridDistorted
	HygieneMissingPrevClose
	HygieneLimitUpLock
	HygieneLimitDownLock
	HygieneVIHalt
)

func (h BarHygiene) String() string {
	switch h {
	case HygieneOK:
		return "ok"
	case HygieneDelisted:
		return "delisted"
	case HygieneZeroPrice:
		return "zero_price"
	case HygieneInvalidOHLC:
		return "invalid_ohlc"
	case HygieneHalted:
		return "halted"
	case HygieneUnverifiedRaw:
		return "unverified_raw_price"
	case HygieneTickGridDistorted:
		return "tick_grid_distorted"
	case HygieneMissingPrevClose:
		return "missing_prev_close"
	case HygieneLimitUpLock:
		return "limit_up_lock"
	case HygieneLimitDownLock:
		return "limit_down_lock"
	case HygieneVIHalt:
		return "vi_halt"
	default:
		return "unknown"
	}
}

type MarketBar struct {
	Date          timeline.Date
	Symbol        string
	Market        instrument.Market
	Interval      instrument.BarInterval
	Session       instrument.Session
	BarStartUs    timeline.UtcMicros
	RawOpen       fixed.Price
	RawHigh       fixed.Price
	RawLow        fixed.Price
	RawClose      fixed.Price
	PrevClose     fixed.Price
	Volume        fixed.Qty
	IsHalted      bool
	IsVITriggered bool
	IsDelisted    bool
	VerifiedRaw   bool
}

func CheckKRXBarHygiene(bar MarketBar, isBuy bool) BarHygiene {
	if bar.IsDelisted {
		return HygieneDelisted
	}
	if bar.RawOpen.IsZero() || bar.RawHigh.IsZero() || bar.RawLow.IsZero() || bar.RawClose.IsZero() {
		return HygieneZeroPrice
	}
	if bar.RawLow.Ticks() > bar.RawOpen.Ticks() ||
		bar.RawLow.Ticks() > bar.RawClose.Ticks() ||
		bar.RawOpen.Ticks() > bar.RawHigh.Ticks() ||
		bar.RawClose.Ticks() > bar.RawHigh.Ticks() {
		return HygieneInvalidOHLC
	}
	if bar.IsHalted || bar.Volume.IsZero() {
		return HygieneHalted
	}
	if bar.IsVITriggered {
		return HygieneVIHalt
	}
	if !bar.VerifiedRaw {
		return HygieneUnverifiedRaw
	}
	if instrument.IsKRXExchangeMarket(bar.Market) {
		if !instrument.IsOnKRXTickGrid(bar.RawOpen, bar.Market, bar.Date) ||
			!instrument.IsOnKRXTickGrid(bar.RawHigh, bar.Market, bar.Date) ||
			!instrument.IsOnKRXTickGrid(bar.RawLow, bar.Market, bar.Date) ||
			!instrument.IsOnKRXTickGrid(bar.RawClose, bar.Market, bar.Date) {
			return HygieneTickGridDistorted
		}
		if bar.RawOpen == bar.RawHigh && bar.RawHigh == bar.RawLow && bar.RawLow == bar.RawClose {
			if bar.PrevClose.IsZero() {
				return HygieneMissingPrevClose
			}
			limitBps := instrument.KRXPriceLimitBps(bar.Date).Int64()
			if isBuy {
				diff := bar.RawClose.Ticks() - bar.PrevClose.Ticks()
				if diff > 0 {
					gainBps, err := fixed.MulDivFloor(diff, fixed.BpsDenom, bar.PrevClose.Ticks())
					if errors.Is(err, fixed.ErrOverflow) || (err == nil && gainBps >= limitBps-100) {
						return HygieneLimitUpLock
					}
				}
			} else {
				drop := bar.PrevClose.Ticks() - bar.RawClose.Ticks()
				if drop > 0 {
					lossBps, err := fixed.MulDivFloor(drop, fixed.BpsDenom, bar.PrevClose.Ticks())
					if errors.Is(err, fixed.ErrOverflow) || (err == nil && lossBps >= limitBps-100) {
						return HygieneLimitDownLock
					}
				}
			}
		}
	}
	return HygieneOK
}

type SECFiling struct {
	StartDate  timeline.Date
	EndDate    timeline.Date
	FiledDate  timeline.Date
	Form       string
	Accn       string
	ValueTicks int64
}

func isAmendedSECForm(form string) bool {
	return strings.HasSuffix(strings.ToUpper(strings.TrimSpace(form)), "/A")
}

func secFilingWins(cand, cur SECFiling) bool {
	if cand.FiledDate.After(cur.FiledDate) {
		return true
	}
	if cur.FiledDate.After(cand.FiledDate) {
		return false
	}
	candAm := isAmendedSECForm(cand.Form)
	curAm := isAmendedSECForm(cur.Form)
	if candAm != curAm {
		return candAm
	}
	if cand.Accn != cur.Accn {
		return cand.Accn > cur.Accn
	}
	if cand.Form != cur.Form {
		return cand.Form > cur.Form
	}
	return cand.ValueTicks > cur.ValueTicks
}

func SelectLatestSECPIT(filings []SECFiling, asOf timeline.Date) []SECFiling {
	type periodKey struct {
		start int
		end   int
	}
	best := make(map[periodKey]SECFiling)
	for _, f := range filings {
		if f.FiledDate.After(asOf) {
			continue
		}
		k := periodKey{start: f.StartDate.Int(), end: f.EndDate.Int()}
		cur, ok := best[k]
		if !ok || secFilingWins(f, cur) {
			best[k] = f
		}
	}
	out := make([]SECFiling, 0, len(best))
	for _, f := range best {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].EndDate.Int() != out[j].EndDate.Int() {
			return out[i].EndDate.Int() < out[j].EndDate.Int()
		}
		return out[i].StartDate.Int() < out[j].StartDate.Int()
	})
	return out
}

type SplitEvent struct {
	Date timeline.Date
	Num  int64
	Den  int64
}

func AdjustSharesForSplits(shares fixed.Qty, sharesEnd, asOf timeline.Date, splits []SplitEvent) (fixed.Qty, error) {
	cur := shares.Ticks()
	for _, sp := range splits {
		if !sp.Date.After(sharesEnd) || sp.Date.After(asOf) {
			continue
		}
		if sp.Num <= 0 || sp.Den <= 0 {
			return fixed.Qty{}, fmt.Errorf("%w: %d/%d", ErrInvalidSplitRatio, sp.Num, sp.Den)
		}
		var err error
		cur, err = fixed.MulDivFloor(cur, sp.Num, sp.Den)
		if err != nil {
			return fixed.Qty{}, err
		}
	}
	return fixed.NewQty(cur)
}

func CheckYieldSanity(yieldBps fixed.Bps, maxYieldBps fixed.Bps) error {
	if yieldBps.Int64() < 0 || yieldBps.Int64() > maxYieldBps.Int64() {
		return fmt.Errorf("%w: %d bps > max %d bps", ErrExtremeYield, yieldBps.Int64(), maxYieldBps.Int64())
	}
	return nil
}

const (
	MinMetricScaleExp int8 = -8
	MaxMetricScaleExp int8 = 0
)

type MetricUnit string

const (
	UnitKRW    MetricUnit = "KRW"
	UnitUSD    MetricUnit = "USD"
	UnitShares MetricUnit = "SHARES"
	UnitBps    MetricUnit = "BPS"
	UnitRatio  MetricUnit = "RATIO"
	UnitIndex  MetricUnit = "INDEX"
	UnitCount  MetricUnit = "COUNT"
)

func (u MetricUnit) Valid() bool {
	switch u {
	case UnitKRW, UnitUSD, UnitShares, UnitBps, UnitRatio, UnitIndex, UnitCount:
		return true
	default:
		return false
	}
}

func CanonicalMetricValue(val int64, scaleExp int8) (int64, int8, error) {
	if val == math.MinInt64 || scaleExp < MinMetricScaleExp || scaleExp > MaxMetricScaleExp {
		return 0, 0, fmt.Errorf("%w: value=%d scale_exp=%d", ErrInvalidMetricValue, val, scaleExp)
	}
	if val == 0 {
		return 0, 0, nil
	}
	for scaleExp < 0 && val%10 == 0 {
		val /= 10
		scaleExp++
	}
	return val, scaleExp, nil
}

type FundamentalRecord struct {
	Symbol      string
	Metric      string
	PeriodStart timeline.Date
	PeriodEnd   timeline.Date
	ReportCode  string
	FilingID    string
	Unit        MetricUnit
	Value       int64
	ScaleExp    int8
	AvailableTs timeline.AvailableTs
}

func ValidateFundamentalRecord(rec FundamentalRecord) (FundamentalRecord, error) {
	if rec.Symbol == "" || strings.TrimSpace(rec.Symbol) != rec.Symbol {
		return FundamentalRecord{}, fmt.Errorf("%w: invalid symbol %q", ErrInvalidFundamental, rec.Symbol)
	}
	if rec.Metric == "" || strings.TrimSpace(rec.Metric) != rec.Metric {
		return FundamentalRecord{}, fmt.Errorf("%w: invalid metric %q", ErrInvalidFundamental, rec.Metric)
	}
	if rec.ReportCode == "" || strings.TrimSpace(rec.ReportCode) != rec.ReportCode {
		return FundamentalRecord{}, fmt.Errorf("%w: invalid report_code %q", ErrInvalidFundamental, rec.ReportCode)
	}
	if strings.TrimSpace(rec.FilingID) != rec.FilingID {
		return FundamentalRecord{}, fmt.Errorf("%w: invalid filing_id %q", ErrInvalidFundamental, rec.FilingID)
	}
	if rec.PeriodEnd.IsZero() {
		return FundamentalRecord{}, fmt.Errorf("%w: period_end required", ErrInvalidFundamental)
	}
	if !rec.PeriodStart.IsZero() && rec.PeriodEnd.Before(rec.PeriodStart) {
		return FundamentalRecord{}, fmt.Errorf("%w: period_end %s precedes period_start %s", ErrInvalidFundamental, rec.PeriodEnd.ISO(), rec.PeriodStart.ISO())
	}
	if !rec.Unit.Valid() {
		return FundamentalRecord{}, fmt.Errorf("%w: %q", ErrInvalidMetricUnit, rec.Unit)
	}
	if rec.AvailableTs.Micros() <= 0 {
		return FundamentalRecord{}, fmt.Errorf("%w: non-positive available_ts", ErrInvalidFundamental)
	}
	val, exp, err := CanonicalMetricValue(rec.Value, rec.ScaleExp)
	if err != nil {
		return FundamentalRecord{}, err
	}
	rec.Value = val
	rec.ScaleExp = exp
	return rec, nil
}

type fundamentalSymMetric struct {
	symbol string
	metric string
}

type fundamentalSpan struct {
	start int
	end   int
}

type FundamentalIndex struct {
	bySymMetric map[fundamentalSymMetric]map[fundamentalSpan]FundamentalRecord
}

func NewFundamentalIndex() *FundamentalIndex {
	return &FundamentalIndex{
		bySymMetric: make(map[fundamentalSymMetric]map[fundamentalSpan]FundamentalRecord),
	}
}

func fundamentalSameSpanWins(cand, cur FundamentalRecord) bool {
	if cand.AvailableTs.Micros() != cur.AvailableTs.Micros() {
		return cand.AvailableTs.Micros() > cur.AvailableTs.Micros()
	}
	if cand.FilingID != cur.FilingID {
		return cand.FilingID > cur.FilingID
	}
	if cand.ReportCode != cur.ReportCode {
		return cand.ReportCode > cur.ReportCode
	}
	if cand.ScaleExp != cur.ScaleExp {
		return cand.ScaleExp > cur.ScaleExp
	}
	return cand.Value > cur.Value
}

func (idx *FundamentalIndex) Add(rec FundamentalRecord) error {
	norm, err := ValidateFundamentalRecord(rec)
	if err != nil {
		return err
	}
	k := fundamentalSymMetric{symbol: norm.Symbol, metric: norm.Metric}
	spans := idx.bySymMetric[k]
	if spans == nil {
		spans = make(map[fundamentalSpan]FundamentalRecord)
		idx.bySymMetric[k] = spans
	}
	for _, existing := range spans {
		if existing.Unit != norm.Unit {
			return fmt.Errorf("%w: unit mismatch %q vs %q for %s/%s", ErrInvalidMetricUnit, norm.Unit, existing.Unit, norm.Symbol, norm.Metric)
		}
		break
	}
	sk := fundamentalSpan{start: norm.PeriodStart.Int(), end: norm.PeriodEnd.Int()}
	if cur, exists := spans[sk]; exists {
		if !fundamentalSameSpanWins(norm, cur) {
			return nil
		}
	}
	spans[sk] = norm
	return nil
}

func fundamentalLatestWins(cand, cur FundamentalRecord) bool {
	if cand.PeriodEnd.Int() != cur.PeriodEnd.Int() {
		return cand.PeriodEnd.Int() > cur.PeriodEnd.Int()
	}
	if cand.AvailableTs.Micros() != cur.AvailableTs.Micros() {
		return cand.AvailableTs.Micros() > cur.AvailableTs.Micros()
	}
	if cand.PeriodStart.Int() != cur.PeriodStart.Int() {
		return cand.PeriodStart.Int() < cur.PeriodStart.Int()
	}
	return cand.FilingID > cur.FilingID
}

func (idx *FundamentalIndex) Latest(symbol, metric string) (FundamentalRecord, bool) {
	if idx == nil {
		return FundamentalRecord{}, false
	}
	spans := idx.bySymMetric[fundamentalSymMetric{symbol: symbol, metric: metric}]
	if len(spans) == 0 {
		return FundamentalRecord{}, false
	}
	var best FundamentalRecord
	first := true
	for _, rec := range spans {
		if first || fundamentalLatestWins(rec, best) {
			best = rec
			first = false
		}
	}
	return best, true
}

func (idx *FundamentalIndex) History(symbol, metric string) []FundamentalRecord {
	if idx == nil {
		return nil
	}
	spans := idx.bySymMetric[fundamentalSymMetric{symbol: symbol, metric: metric}]
	if len(spans) == 0 {
		return nil
	}
	out := make([]FundamentalRecord, 0, len(spans))
	for _, rec := range spans {
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].PeriodEnd.Int() != out[j].PeriodEnd.Int() {
			return out[i].PeriodEnd.Int() < out[j].PeriodEnd.Int()
		}
		return out[i].PeriodStart.Int() < out[j].PeriodStart.Int()
	})
	return out
}

type SeriesRecord struct {
	Date        timeline.Date
	Series      string
	Symbol      string
	Unit        MetricUnit
	Value       int64
	ScaleExp    int8
	RevisionID  string
	AvailableTs timeline.AvailableTs
}

func ValidateSeriesRecord(rec SeriesRecord) (SeriesRecord, error) {
	if rec.Date.IsZero() {
		return SeriesRecord{}, fmt.Errorf("%w: date required", ErrInvalidSeries)
	}
	if rec.Series == "" || strings.TrimSpace(rec.Series) != rec.Series {
		return SeriesRecord{}, fmt.Errorf("%w: invalid series %q", ErrInvalidSeries, rec.Series)
	}
	if strings.TrimSpace(rec.Symbol) != rec.Symbol {
		return SeriesRecord{}, fmt.Errorf("%w: invalid symbol %q", ErrInvalidSeries, rec.Symbol)
	}
	if strings.TrimSpace(rec.RevisionID) != rec.RevisionID {
		return SeriesRecord{}, fmt.Errorf("%w: invalid revision_id %q", ErrInvalidSeries, rec.RevisionID)
	}
	if !rec.Unit.Valid() {
		return SeriesRecord{}, fmt.Errorf("%w: %q", ErrInvalidMetricUnit, rec.Unit)
	}
	if rec.AvailableTs.Micros() <= 0 {
		return SeriesRecord{}, fmt.Errorf("%w: non-positive available_ts", ErrInvalidSeries)
	}
	val, exp, err := CanonicalMetricValue(rec.Value, rec.ScaleExp)
	if err != nil {
		return SeriesRecord{}, err
	}
	rec.Value = val
	rec.ScaleExp = exp
	return rec, nil
}

type seriesKey struct {
	series string
	symbol string
}

type SeriesIndex struct {
	byKey map[seriesKey][]SeriesRecord
}

func NewSeriesIndex() *SeriesIndex {
	return &SeriesIndex{
		byKey: make(map[seriesKey][]SeriesRecord),
	}
}

func seriesSameDateWins(cand, cur SeriesRecord) bool {
	if cand.AvailableTs.Micros() != cur.AvailableTs.Micros() {
		return cand.AvailableTs.Micros() > cur.AvailableTs.Micros()
	}
	if cand.RevisionID != cur.RevisionID {
		return cand.RevisionID > cur.RevisionID
	}
	if cand.ScaleExp != cur.ScaleExp {
		return cand.ScaleExp > cur.ScaleExp
	}
	return cand.Value > cur.Value
}

func (idx *SeriesIndex) Add(rec SeriesRecord) error {
	norm, err := ValidateSeriesRecord(rec)
	if err != nil {
		return err
	}
	k := seriesKey{series: norm.Series, symbol: norm.Symbol}
	slice := idx.byKey[k]
	if len(slice) > 0 && slice[0].Unit != norm.Unit {
		return fmt.Errorf("%w: unit mismatch %q vs %q for %s/%s", ErrInvalidMetricUnit, norm.Unit, slice[0].Unit, norm.Series, norm.Symbol)
	}
	target := norm.Date.Int()
	pos := sort.Search(len(slice), func(i int) bool {
		return slice[i].Date.Int() >= target
	})
	if pos < len(slice) && slice[pos].Date.Int() == target {
		cur := slice[pos]
		if !seriesSameDateWins(norm, cur) {
			return nil
		}
		slice[pos] = norm
		return nil
	}
	slice = append(slice, SeriesRecord{})
	copy(slice[pos+1:], slice[pos:])
	slice[pos] = norm
	idx.byKey[k] = slice
	return nil
}

func (idx *SeriesIndex) Latest(series, symbol string) (SeriesRecord, bool) {
	if idx == nil {
		return SeriesRecord{}, false
	}
	slice := idx.byKey[seriesKey{series: series, symbol: symbol}]
	if len(slice) == 0 {
		return SeriesRecord{}, false
	}
	return slice[len(slice)-1], true
}

func (b *MarketBar) Clone() any {
	if b == nil {
		return (*MarketBar)(nil)
	}
	cp := *b
	return &cp
}

func (r *FundamentalRecord) Clone() any {
	if r == nil {
		return (*FundamentalRecord)(nil)
	}
	cp := *r
	return &cp
}

func (r *SeriesRecord) Clone() any {
	if r == nil {
		return (*SeriesRecord)(nil)
	}
	cp := *r
	return &cp
}

func (r DisclosureRecord) Clone() any {
	r.Payload = timeline.ClonePayload(r.Payload)
	return r
}

func (r *DisclosureRecord) ClonePtr() any {
	if r == nil {
		return (*DisclosureRecord)(nil)
	}
	cp := *r
	cp.Payload = timeline.ClonePayload(cp.Payload)
	return &cp
}

func (idx *SeriesIndex) History(series, symbol string) []SeriesRecord {
	if idx == nil {
		return nil
	}
	slice := idx.byKey[seriesKey{series: series, symbol: symbol}]
	if len(slice) == 0 {
		return nil
	}
	out := make([]SeriesRecord, len(slice))
	copy(out, slice)
	return out
}
