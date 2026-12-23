package pit

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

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

func (r *FundamentalRecord) Clone() any {
	if r == nil {
		return (*FundamentalRecord)(nil)
	}
	cp := *r
	return &cp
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
