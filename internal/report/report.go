package report

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/eval"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var ErrInvalidReportInput = errors.New("report: invalid input")

type BenchmarkCurveRequest struct {
	Factory      forward.FactIteratorFactory
	ManifestPath string
	BenchmarkID  spec.InstrumentID
	Interval     spec.ReturnInterval
	Calendar     spec.Calendar
}

type curvePoint struct {
	key     int64
	date    timeline.Date
	availUs int64
	equity  float64
	rf      float64
}

type curveStats struct {
	cagr        float64
	annualVol   float64
	rawSharpe   float64
	exSharpe    float64
	maxDD       float64
	hasCurve    bool
	finalEquity float64
}

func RenderInternalHTML(verdict court.Verdict, devCurve, benchCurve []timeline.EquityPoint) ([]byte, error) {
	vm := buildTearsheetView(verdict, devCurve, benchCurve)
	var buf bytes.Buffer
	if err := tearsheetTmpl.Execute(&buf, vm); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func WriteInternalHTMLFile(path string, verdict court.Verdict, devCurve, benchCurve []timeline.EquityPoint) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("%w: empty output path", ErrInvalidReportInput)
	}
	b, err := RenderInternalHTML(verdict, devCurve, benchCurve)
	if err != nil {
		return err
	}
	return WriteArtifactFile(path, b)
}

func ExtractBenchmarkCurve(req BenchmarkCurveRequest) ([]timeline.EquityPoint, error) {
	if req.Factory == nil {
		return nil, fmt.Errorf("%w: nil fact factory", ErrInvalidReportInput)
	}
	if req.BenchmarkID.IsZero() {
		return nil, nil
	}
	if strings.TrimSpace(req.ManifestPath) == "" {
		return nil, fmt.Errorf("%w: empty manifest path", ErrInvalidReportInput)
	}
	meta, err := req.Factory.InspectManifest(req.ManifestPath)
	if err != nil {
		return nil, err
	}
	cal, interval, err := resolveBenchmarkCalendarAndInterval(req, meta)
	if err != nil {
		return nil, err
	}
	req.Calendar = cal
	req.Interval = interval
	filter, benchKey := benchmarkRangeFilter(meta, req.BenchmarkID)
	it, _, err := req.Factory.Open(req.ManifestPath, filter)
	if err != nil {
		return nil, err
	}
	defer func() { _ = it.Close() }()
	return collectBenchmarkPoints(it, req, benchKey)
}

func resolveBenchmarkCalendarAndInterval(req BenchmarkCurveRequest, meta forward.ManifestMeta) (spec.Calendar, spec.ReturnInterval, error) {
	cal := req.Calendar
	if cal == nil {
		var err error
		cal, err = assetClassCalendar(meta.AssetClass)
		if err != nil {
			return nil, "", err
		}
	}
	interval := req.Interval
	if interval == "" {
		interval = spec.ReturnInterval1D
	}
	if interval != spec.ReturnInterval1D && interval != spec.ReturnInterval1H {
		return nil, "", fmt.Errorf("%w: unsupported interval %q", ErrInvalidReportInput, interval)
	}
	if !cal.Is24x7() && interval == spec.ReturnInterval1H {
		return nil, "", fmt.Errorf("%w: 1h interval unsupported for %s calendar", ErrInvalidReportInput, cal.Name())
	}
	return cal, interval, nil
}

func benchmarkRangeFilter(meta forward.ManifestMeta, id spec.InstrumentID) (forward.RangeFilter, uint32) {
	filter := forward.RangeFilter{Kinds: []timeline.FactKind{timeline.FactBar, timeline.FactSeries}}
	var benchKey uint32
	if meta.Interner != nil {
		if k, ok := meta.Interner.KeyFor(id); ok {
			benchKey = k
			filter.InstrumentKeys = []uint32{k}
		}
	}
	if benchKey == 0 {
		filter.Kinds = []timeline.FactKind{timeline.FactSeries}
	}
	return filter, benchKey
}

func collectBenchmarkPoints(it forward.FactIterator, req BenchmarkCurveRequest, benchKey uint32) ([]timeline.EquityPoint, error) {
	var out []timeline.EquityPoint
	buckets := make(map[int64]int)
	for {
		f, ok := it.Next()
		if !ok {
			break
		}
		px, match := benchmarkPriceFromFact(f, req.BenchmarkID, benchKey)
		if !match || px.Sign() <= 0 {
			continue
		}
		key := curveBucketKey(f.TS.SourceAvailable, req.Interval, req.Calendar)
		pt := timeline.EquityPoint{AvailUs: f.TS.SourceAvailable, Equity: px, RFBenchmark: fixed.ScaleInt128}
		if idx, seen := buckets[key]; seen {
			out[idx] = pt
		} else {
			buckets[key] = len(out)
			out = append(out, pt)
		}
	}
	if err := it.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func benchmarkPriceFromFact(f timeline.Fact, benchID spec.InstrumentID, benchKey uint32) (fixed.Int128, bool) {
	switch f.Kind {
	case timeline.FactBar:
		if benchKey == 0 || f.InstrumentKey != benchKey {
			return fixed.Int128{}, false
		}
		b, ok := f.Bar()
		if !ok || b.Flags&timeline.FactFlagBarDelisted != 0 {
			return fixed.Int128{}, false
		}
		return b.Close, true
	case timeline.FactSeries:
		return benchmarkSeriesPrice(f, benchID, benchKey)
	default:
		return fixed.Int128{}, false
	}
}

func benchmarkSeriesPrice(f timeline.Fact, benchID spec.InstrumentID, benchKey uint32) (fixed.Int128, bool) {
	sm, ok := f.SeriesMeta()
	if !ok {
		return fixed.Int128{}, false
	}
	if benchKey != 0 && f.InstrumentKey == benchKey {
		return sm.Value, true
	}
	if sm.Series == benchID.NativeSymbol || sm.Symbol == benchID.NativeSymbol || sm.Symbol == benchID.String() {
		return sm.Value, true
	}
	return fixed.Int128{}, false
}

func assetClassCalendar(ac spec.AssetClass) (spec.Calendar, error) {
	switch ac {
	case spec.AssetKRXEquity:
		return spec.CalendarByName("KRX")
	case spec.AssetUSEquity:
		return spec.CalendarByName("NYSE")
	case spec.AssetCryptoSpotPerp, spec.AssetTokenizedEquity:
		return spec.CalendarByName("24x7")
	default:
		return nil, fmt.Errorf("%w: unsupported asset_class %q", ErrInvalidReportInput, ac)
	}
}

func curveBucketKey(availUs int64, interval spec.ReturnInterval, cal spec.Calendar) int64 {
	if interval == spec.ReturnInterval1H && cal.Is24x7() {
		return availUs / 3_600_000_000
	}
	return int64(cal.TradingDateAt(availUs).Int())
}

func sessionClosePoints(curve []timeline.EquityPoint, interval spec.ReturnInterval, cal spec.Calendar) []curvePoint {
	if len(curve) == 0 {
		return nil
	}
	out := make([]curvePoint, 0, len(curve))
	for _, pt := range curve {
		d := cal.TradingDateAt(pt.AvailUs)
		key := curveBucketKey(pt.AvailUs, interval, cal)
		cp := curvePoint{
			key:     key,
			date:    d,
			availUs: pt.AvailUs,
			equity:  int128ToFloat(pt.Equity),
			rf:      int128ToFloat(pt.RFBenchmark),
		}
		if n := len(out); n > 0 && out[n-1].key == key {
			out[n-1] = cp
			continue
		}
		out = append(out, cp)
	}
	return out
}

func computeCurveStats(curve []timeline.EquityPoint, initCash float64, interval spec.ReturnInterval, cal spec.Calendar) curveStats {
	if len(curve) < 2 {
		return curveStats{}
	}
	eq := make([]float64, len(curve))
	for i, pt := range curve {
		eq[i] = int128ToFloat(pt.Equity)
	}
	st := curveStats{hasCurve: true, finalEquity: eq[len(eq)-1]}
	if mdd, err := eval.MaxDrawdown(eq); err == nil {
		st.maxDD = mdd
	}
	days := float64(curve[len(curve)-1].AvailUs-curve[0].AvailUs) / 86_400_000_000.0
	if initCash > 0 && st.finalEquity > 0 && days > 0 {
		st.cagr = math.Pow(st.finalEquity/initCash, 365.25/days) - 1
	}
	if ret, err := eval.ReturnsFromCurve(curve, interval, cal); err == nil && ret.EffectivePeriods >= 2 {
		st.rawSharpe = eval.AnnualizedSharpe(ret.RawValues, ret.PeriodsPerYear)
		st.exSharpe = eval.AnnualizedSharpe(ret.ExcessValues, ret.PeriodsPerYear)
		st.annualVol = eval.SampleStd(ret.RawValues) * math.Sqrt(ret.PeriodsPerYear)
	}
	return st
}
