package instrpcta

import (
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"sort"
	"strings"

	regimedetector "github.com/KimSeogyu/parangsae/internal/sleeves/regimedetector"
)

func yahooCacheFileForSymbol(sym string) string {
	clean := strings.ReplaceAll(sym, "^", "IDX_")
	clean = strings.ReplaceAll(clean, "-", "_")
	return "yf_" + clean + ".csv"
}

func LoadDevMarketData(cacheDir string) (AlignedMarket, DevFenceAudit, error) {
	audit, err := AuditDevCacheStrict(cacheDir)
	if err != nil {
		return AlignedMarket{}, audit, err
	}

	rawBars := make(map[string][]Bar, len(LiveYahooUniverse))
	for _, sym := range LiveYahooUniverse {
		bars, err := readBarsCSV(filepath.Join(cacheDir, yahooCacheFileForSymbol(sym)), true)
		if err != nil {
			return AlignedMarket{}, audit, fmt.Errorf("load %s: %w", sym, err)
		}
		rawBars[sym] = bars
	}

	rfPoints, err := readRateCSV(filepath.Join(cacheDir, "rf_bis_us.csv"), true)
	if err != nil {
		return AlignedMarket{}, audit, fmt.Errorf("load rf_bis_us: %w", err)
	}

	funding := make(map[string][]regimedetector.FundingPoint, len(FundingSymbols))
	for _, sym := range FundingSymbols {
		path := filepath.Join(cacheDir, fmt.Sprintf("binance_funding_%s.csv", sym))
		pts, err := readFundingCSV(path, sym, true)
		if err != nil {
			return AlignedMarket{}, audit, fmt.Errorf("load funding %s: %w", sym, err)
		}
		funding[sym] = pts
	}

	aligned, err := AlignMarketCausal(rawBars, rfPoints, funding, nil)
	if err != nil {
		return AlignedMarket{}, audit, err
	}
	return aligned, audit, nil
}

func AlignMarketCausal(
	rawBars map[string][]Bar,
	rfPoints []RatePoint,
	funding map[string][]regimedetector.FundingPoint,
	liveBasis map[string]regimedetector.LiveBasisPoint,
) (AlignedMarket, error) {
	spyBars := sortBarsCopy(rawBars["SPY"])
	if len(spyBars) < 2 {
		return AlignedMarket{}, errors.New("insufficient SPY bars")
	}

	dates := make([]string, len(spyBars))
	for i, b := range spyBars {
		dates[i] = b.Date
	}

	alignedBars := make(map[string][]Bar, len(rawBars))
	simpleRet := make(map[string][]float64, len(rawBars))
	regimeBars := make(map[string][]regimedetector.DailyBar, len(rawBars))

	for sym, bars := range rawBars {
		sorted := sortBarsCopy(bars)
		ab := alignBarsCausal(dates, sorted)
		alignedBars[sym] = ab
		simpleRet[sym] = computeBarReturns(ab)
		regimeBars[sym] = toRegimeBars(sorted)
	}

	return AlignedMarket{
		Dates:     dates,
		Bars:      alignedBars,
		SimpleRet: simpleRet,
		RfAnnual:  alignRatesCausal(dates, sortRatesCopy(rfPoints)),
		RegimeData: regimedetector.MarketData{
			Bars:      regimeBars,
			Funding:   funding,
			LiveBasis: liveBasis,
		},
	}, nil
}

func toRegimeBars(sorted []Bar) []regimedetector.DailyBar {
	rb := make([]regimedetector.DailyBar, len(sorted))
	for i, b := range sorted {
		rb[i] = regimedetector.DailyBar{
			Date:     b.Date,
			Open:     b.Open,
			High:     b.High,
			Low:      b.Low,
			Close:    b.Close,
			AdjClose: b.AdjClose,
			Volume:   b.Volume,
		}
	}
	return rb
}

func alignBarsCausal(masterDates []string, bars []Bar) []Bar {
	out := make([]Bar, len(masterDates))
	if len(bars) == 0 {
		return out
	}
	j := 0
	var last Bar
	hasLast := false
	for i, d := range masterDates {
		for j < len(bars) && bars[j].Date <= d {
			if bars[j].Close > 0 {
				last = bars[j]
				hasLast = true
			}
			j++
		}
		if hasLast {
			cp := last
			cp.Date = d
			out[i] = cp
		} else {
			out[i] = Bar{Date: d}
		}
	}
	return out
}

func alignRatesCausal(masterDates []string, pts []RatePoint) []float64 {
	out := make([]float64, len(masterDates))
	j := 0
	lastRate := 0.0
	for i, d := range masterDates {
		for j < len(pts) && pts[j].Date <= d {
			lastRate = pts[j].RateAnnual
			j++
		}
		out[i] = lastRate
	}
	return out
}

func computeBarReturns(bars []Bar) []float64 {
	ret := make([]float64, len(bars))
	if len(bars) == 0 {
		return ret
	}
	ret[0] = math.NaN()
	for i := 1; i < len(bars); i++ {
		if bars[i-1].AdjClose > 0 && bars[i].AdjClose > 0 {
			ret[i] = bars[i].AdjClose/bars[i-1].AdjClose - 1.0
		} else {
			ret[i] = math.NaN()
		}
	}
	return ret
}

func sortBarsCopy(bars []Bar) []Bar {
	if len(bars) == 0 {
		return nil
	}
	cp := append([]Bar(nil), bars...)
	sort.Slice(cp, func(i, j int) bool { return cp[i].Date < cp[j].Date })
	dedup := cp[:0]
	for _, b := range cp {
		if len(dedup) > 0 && dedup[len(dedup)-1].Date == b.Date {
			dedup[len(dedup)-1] = b
			continue
		}
		dedup = append(dedup, b)
	}
	return dedup
}

func sortRatesCopy(pts []RatePoint) []RatePoint {
	if len(pts) == 0 {
		return nil
	}
	cp := append([]RatePoint(nil), pts...)
	sort.Slice(cp, func(i, j int) bool { return cp[i].Date < cp[j].Date })
	dedup := cp[:0]
	for _, p := range cp {
		if len(dedup) > 0 && dedup[len(dedup)-1].Date == p.Date {
			dedup[len(dedup)-1] = p
			continue
		}
		dedup = append(dedup, p)
	}
	return dedup
}

func normalizeBar(b Bar) Bar {
	if b.AdjClose <= 0 {
		b.AdjClose = b.Close
	}
	factor := 1.0
	if b.Close > 0 && b.AdjClose > 0 {
		factor = b.AdjClose / b.Close
	}
	if b.AdjOpen <= 0 {
		b.AdjOpen = b.AdjClose
		if b.Open > 0 {
			b.AdjOpen = b.Open * factor
		}
	}
	b.AdjHigh = math.Max(b.AdjOpen, b.AdjClose)
	if b.High > 0 {
		b.AdjHigh = b.High * factor
	}
	b.AdjLow = math.Min(b.AdjOpen, b.AdjClose)
	if b.Low > 0 {
		b.AdjLow = b.Low * factor
	}
	return b
}
