package pit

import (
	"fmt"
	"sort"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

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

func (r *SeriesRecord) Clone() any {
	if r == nil {
		return (*SeriesRecord)(nil)
	}
	cp := *r
	return &cp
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
