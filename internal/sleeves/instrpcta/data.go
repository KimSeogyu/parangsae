package instrpcta

import (
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	regimedetector "parangsae/internal/sleeves/regimedetector"
)

func yahooCacheFileForSymbol(sym string) string {
	clean := strings.ReplaceAll(sym, "^", "IDX_")
	clean = strings.ReplaceAll(clean, "-", "_")
	return "yf_" + clean + ".csv"
}

func AuditDevCacheStrict(cacheDir string) (DevFenceAudit, error) {
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		return DevFenceAudit{}, err
	}
	var audit DevFenceAudit
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".csv") {
			continue
		}
		path := filepath.Join(cacheDir, entry.Name())
		rows, holdout, maxDate, err := auditCSVStrict(path)
		if err != nil {
			return audit, fmt.Errorf("audit %s: %w", entry.Name(), err)
		}
		audit.FilesChecked++
		audit.TotalRows += rows
		audit.HoldoutRows += holdout
		if maxDate > audit.MaxDateFound {
			audit.MaxDateFound = maxDate
		}
	}
	if audit.FilesChecked == 0 {
		return audit, errors.New("dev cache contains no csv files")
	}
	if audit.HoldoutRows != 0 {
		return audit, fmt.Errorf("%w: found %d holdout rows", regimedetector.ErrHoldoutDateViolation, audit.HoldoutRows)
	}
	if audit.MaxDateFound >= regimedetector.HoldoutStartDate {
		return audit, fmt.Errorf("%w: max date %s", regimedetector.ErrHoldoutDateViolation, audit.MaxDateFound)
	}
	return audit, nil
}

func auditCSVStrict(path string) (int, int, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, "", err
	}
	defer f.Close()

	r := csv.NewReader(f)
	header, err := r.Read()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return 0, 0, "", nil
		}
		return 0, 0, "", err
	}

	dateIdx := -1
	msIdx := -1
	for i, col := range header {
		switch strings.ToLower(strings.TrimSpace(col)) {
		case "date":
			dateIdx = i
		case "time_ms", "funding_time_ms":
			msIdx = i
		}
	}
	if dateIdx < 0 && msIdx < 0 {
		return 0, 0, "", fmt.Errorf("missing date/time column in %s", filepath.Base(path))
	}

	rows := 0
	holdout := 0
	maxDate := ""
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return rows, holdout, maxDate, err
		}
		rows++
		violated := false
		if dateIdx >= 0 && dateIdx < len(rec) {
			d := strings.TrimSpace(rec[dateIdx])
			if d > maxDate {
				maxDate = d
			}
			if regimedetector.ValidateDevDate(d) != nil {
				violated = true
			}
		}
		if msIdx >= 0 && msIdx < len(rec) {
			ms, err := strconv.ParseInt(strings.TrimSpace(rec[msIdx]), 10, 64)
			if err != nil || regimedetector.ValidateDevUnixMS(ms) != nil {
				violated = true
			}
		}
		if violated {
			holdout++
		}
	}
	return rows, holdout, maxDate, nil
}

func LoadDevMarketData(cacheDir string) (AlignedMarket, DevFenceAudit, error) {
	audit, err := AuditDevCacheStrict(cacheDir)
	if err != nil {
		return AlignedMarket{}, audit, err
	}

	rawBars := make(map[string][]Bar, len(LiveYahooUniverse))
	for _, sym := range LiveYahooUniverse {
		path := filepath.Join(cacheDir, yahooCacheFileForSymbol(sym))
		bars, err := readBarsCSV(path, true)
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
		regimeBars[sym] = rb
	}

	rfAligned := alignRatesCausal(dates, sortRatesCopy(rfPoints))

	return AlignedMarket{
		Dates:     dates,
		Bars:      alignedBars,
		SimpleRet: simpleRet,
		RfAnnual:  rfAligned,
		RegimeData: regimedetector.MarketData{
			Bars:      regimeBars,
			Funding:   funding,
			LiveBasis: liveBasis,
		},
	}, nil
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
	cp := make([]Bar, len(bars))
	copy(cp, bars)
	sort.Slice(cp, func(i, j int) bool {
		return cp[i].Date < cp[j].Date
	})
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
	cp := make([]RatePoint, len(pts))
	copy(cp, pts)
	sort.Slice(cp, func(i, j int) bool {
		return cp[i].Date < cp[j].Date
	})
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
		if b.Open > 0 {
			b.AdjOpen = b.Open * factor
		} else {
			b.AdjOpen = b.AdjClose
		}
	}
	if b.High > 0 {
		b.AdjHigh = b.High * factor
	} else {
		b.AdjHigh = math.Max(b.AdjOpen, b.AdjClose)
	}
	if b.Low > 0 {
		b.AdjLow = b.Low * factor
	} else {
		b.AdjLow = math.Min(b.AdjOpen, b.AdjClose)
	}
	return b
}

func readBarsCSV(path string, devFence bool) ([]Bar, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	r := csv.NewReader(f)
	header, err := r.Read()
	if err != nil {
		return nil, err
	}
	colIdx := make(map[string]int, len(header))
	for i, h := range header {
		colIdx[strings.ToLower(strings.TrimSpace(h))] = i
	}
	getCol := func(rec []string, name string) (string, bool) {
		idx, ok := colIdx[name]
		if !ok || idx >= len(rec) {
			return "", false
		}
		return strings.TrimSpace(rec[idx]), true
	}

	var bars []Bar
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		d, ok := getCol(rec, "date")
		if !ok || d == "" {
			continue
		}
		if devFence {
			if err := regimedetector.ValidateDevDate(d); err != nil {
				return nil, err
			}
		}
		openVal := parseFloatOr(rec, colIdx, "open", 0)
		highVal := parseFloatOr(rec, colIdx, "high", 0)
		lowVal := parseFloatOr(rec, colIdx, "low", 0)
		closeVal := parseFloatOr(rec, colIdx, "close", 0)
		adjClose := parseFloatOr(rec, colIdx, "adj_close", closeVal)
		adjOpen := parseFloatOr(rec, colIdx, "adj_open", 0)
		vol := parseFloatOr(rec, colIdx, "volume", 0)
		if closeVal <= 0 {
			continue
		}
		bars = append(bars, normalizeBar(Bar{
			Date:     d,
			Open:     openVal,
			High:     highVal,
			Low:      lowVal,
			Close:    closeVal,
			AdjClose: adjClose,
			AdjOpen:  adjOpen,
			Volume:   vol,
		}))
	}
	return sortBarsCopy(bars), nil
}

func parseFloatOr(rec []string, colIdx map[string]int, name string, fallback float64) float64 {
	idx, ok := colIdx[name]
	if !ok || idx >= len(rec) {
		return fallback
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(rec[idx]), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return fallback
	}
	return v
}

func readRateCSV(path string, devFence bool) ([]RatePoint, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	r := csv.NewReader(f)
	if _, err := r.Read(); err != nil {
		return nil, err
	}
	var pts []RatePoint
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if len(rec) < 2 {
			continue
		}
		d := strings.TrimSpace(rec[0])
		if devFence {
			if err := regimedetector.ValidateDevDate(d); err != nil {
				return nil, err
			}
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(rec[1]), 64)
		if err != nil {
			continue
		}
		pts = append(pts, RatePoint{Date: d, RateAnnual: v})
	}
	return sortRatesCopy(pts), nil
}

func readFundingCSV(path, symbol string, devFence bool) ([]regimedetector.FundingPoint, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	r := csv.NewReader(f)
	header, err := r.Read()
	if err != nil {
		return nil, err
	}
	colIdx := make(map[string]int, len(header))
	for i, h := range header {
		colIdx[strings.ToLower(strings.TrimSpace(h))] = i
	}
	msIdx, okMS := colIdx["funding_time_ms"]
	if !okMS {
		msIdx = colIdx["time_ms"]
	}
	dateIdx := colIdx["date"]
	rateIdx, okRate := colIdx["funding_rate"]
	if !okRate {
		rateIdx = colIdx["rate"]
	}
	markIdx, hasMark := colIdx["mark_price"]

	var pts []regimedetector.FundingPoint
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if msIdx >= len(rec) || dateIdx >= len(rec) || rateIdx >= len(rec) {
			continue
		}
		ms, err := strconv.ParseInt(strings.TrimSpace(rec[msIdx]), 10, 64)
		if err != nil {
			continue
		}
		d := strings.TrimSpace(rec[dateIdx])
		if devFence {
			if err := regimedetector.ValidateDevUnixMS(ms); err != nil {
				return nil, err
			}
			if err := regimedetector.ValidateDevDate(d); err != nil {
				return nil, err
			}
		}
		rate, err := strconv.ParseFloat(strings.TrimSpace(rec[rateIdx]), 64)
		if err != nil {
			continue
		}
		mark := 0.0
		if hasMark && markIdx < len(rec) {
			mark, _ = strconv.ParseFloat(strings.TrimSpace(rec[markIdx]), 64)
		}
		pts = append(pts, regimedetector.FundingPoint{
			Symbol:    symbol,
			TimeMS:    ms,
			Date:      d,
			Rate:      rate,
			MarkPrice: mark,
		})
	}
	sort.Slice(pts, func(i, j int) bool {
		return pts[i].TimeMS < pts[j].TimeMS
	})
	return pts, nil
}

func writeBarsCSV(path string, bars []Bar) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	w := csv.NewWriter(f)
	if err := w.Write([]string{"date", "open", "high", "low", "close", "adj_close", "adj_open", "volume"}); err != nil {
		return err
	}
	for _, b := range bars {
		rec := []string{
			b.Date,
			strconv.FormatFloat(b.Open, 'f', 8, 64),
			strconv.FormatFloat(b.High, 'f', 8, 64),
			strconv.FormatFloat(b.Low, 'f', 8, 64),
			strconv.FormatFloat(b.Close, 'f', 8, 64),
			strconv.FormatFloat(b.AdjClose, 'f', 8, 64),
			strconv.FormatFloat(b.AdjOpen, 'f', 8, 64),
			strconv.FormatFloat(b.Volume, 'f', 2, 64),
		}
		if err := w.Write(rec); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

func writeRateCSV(path string, pts []RatePoint) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	w := csv.NewWriter(f)
	if err := w.Write([]string{"date", "rate_annual"}); err != nil {
		return err
	}
	for _, p := range pts {
		rec := []string{p.Date, strconv.FormatFloat(p.RateAnnual, 'f', 8, 64)}
		if err := w.Write(rec); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

func writeFundingCSV(path string, pts []regimedetector.FundingPoint) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	w := csv.NewWriter(f)
	if err := w.Write([]string{"symbol", "funding_time_ms", "date", "funding_rate", "mark_price"}); err != nil {
		return err
	}
	for _, p := range pts {
		rec := []string{
			p.Symbol,
			strconv.FormatInt(p.TimeMS, 10),
			p.Date,
			strconv.FormatFloat(p.Rate, 'f', 10, 64),
			strconv.FormatFloat(p.MarkPrice, 'f', 4, 64),
		}
		if err := w.Write(rec); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

func FetchBISPolicyRates(client *http.Client, startDate string) ([]RatePoint, error) {
	endpoint := fmt.Sprintf("https://stats.bis.org/api/v2/data/dataflow/BIS/WS_CBPOL/1.0/D.US?startPeriod=%s&format=csv", startDate)
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("bis ws_cbpol HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	r := csv.NewReader(resp.Body)
	header, err := r.Read()
	if err != nil {
		return nil, err
	}
	periodIdx := -1
	valueIdx := -1
	for i, h := range header {
		switch strings.TrimSpace(h) {
		case "TIME_PERIOD":
			periodIdx = i
		case "OBS_VALUE":
			valueIdx = i
		}
	}
	if periodIdx < 0 || valueIdx < 0 {
		return nil, errors.New("bis response missing TIME_PERIOD or OBS_VALUE")
	}

	var pts []RatePoint
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if periodIdx >= len(rec) || valueIdx >= len(rec) {
			continue
		}
		d := strings.TrimSpace(rec[periodIdx])
		v, err := strconv.ParseFloat(strings.TrimSpace(rec[valueIdx]), 64)
		if err != nil || len(d) != 10 {
			continue
		}
		pts = append(pts, RatePoint{Date: d, RateAnnual: v / 100.0})
	}
	if len(pts) == 0 {
		return nil, errors.New("bis returned zero rate observations")
	}
	return sortRatesCopy(pts), nil
}

func FetchAndCacheLiveLookback(liveCacheDir string, asOfUTC time.Time) (AlignedMarket, error) {
	if err := os.MkdirAll(liveCacheDir, 0o755); err != nil {
		return AlignedMarket{}, err
	}
	client := regimedetector.NewReadOnlyHTTPClient(30 * time.Second)
	startTime := asOfUTC.AddDate(0, 0, -420)
	startUnix := startTime.Unix()
	endUnix := asOfUTC.Add(24 * time.Hour).Unix()

	rawBars := make(map[string][]Bar, len(LiveYahooUniverse))
	for _, sym := range LiveYahooUniverse {
		yBars, err := regimedetector.FetchYahooDaily(client, sym, startUnix, endUnix, false)
		if err != nil {
			return AlignedMarket{}, fmt.Errorf("fetch live yahoo %s: %w", sym, err)
		}
		bars := make([]Bar, 0, len(yBars))
		for _, yb := range yBars {
			bars = append(bars, normalizeBar(Bar{
				Date:     yb.Date,
				Open:     yb.Open,
				High:     yb.High,
				Low:      yb.Low,
				Close:    yb.Close,
				AdjClose: yb.AdjClose,
				Volume:   yb.Volume,
			}))
		}
		rawBars[sym] = bars
		if err := writeBarsCSV(filepath.Join(liveCacheDir, yahooCacheFileForSymbol(sym)), bars); err != nil {
			return AlignedMarket{}, err
		}
	}

	rfPoints, err := FetchBISPolicyRates(client, startTime.Format("2006-01-02"))
	if err != nil {
		return AlignedMarket{}, fmt.Errorf("fetch live bis rf: %w", err)
	}
	if err := writeRateCSV(filepath.Join(liveCacheDir, "rf_bis_us.csv"), rfPoints); err != nil {
		return AlignedMarket{}, err
	}

	fundingStartMS := asOfUTC.AddDate(0, 0, -45).UnixMilli()
	fundingEndMS := asOfUTC.UnixMilli()
	funding := make(map[string][]regimedetector.FundingPoint, len(FundingSymbols))
	liveBasis := make(map[string]regimedetector.LiveBasisPoint, len(FundingSymbols))
	for _, sym := range FundingSymbols {
		pts, err := regimedetector.FetchBinanceFundingRange(client, sym, fundingStartMS, fundingEndMS, false)
		if err != nil {
			return AlignedMarket{}, fmt.Errorf("fetch live funding %s: %w", sym, err)
		}
		funding[sym] = pts
		if err := writeFundingCSV(filepath.Join(liveCacheDir, fmt.Sprintf("binance_funding_%s.csv", sym)), pts); err != nil {
			return AlignedMarket{}, err
		}
		bp, err := regimedetector.FetchBinancePremiumIndex(client, sym)
		if err != nil {
			return AlignedMarket{}, fmt.Errorf("fetch live basis %s: %w", sym, err)
		}
		liveBasis[sym] = bp
	}

	return AlignMarketCausal(rawBars, rfPoints, funding, liveBasis)
}

func ComputeSourceHashes(moduleDir string) (map[string]string, string, error) {
	hashes := make(map[string]string)
	var files []string
	err := filepath.WalkDir(moduleDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasSuffix(d.Name(), ".go") {
			rel, err := filepath.Rel(moduleDir, path)
			if err != nil {
				return err
			}
			files = append(files, rel)
		}
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	sort.Strings(files)
	combined := sha256.New()
	for _, rel := range files {
		raw, err := os.ReadFile(filepath.Join(moduleDir, rel))
		if err != nil {
			return nil, "", err
		}
		sum := sha256.Sum256(raw)
		hexStr := hex.EncodeToString(sum[:])
		hashes[rel] = hexStr
		combined.Write([]byte(rel))
		combined.Write([]byte(":"))
		combined.Write([]byte(hexStr))
		combined.Write([]byte("\n"))
	}
	return hashes, hex.EncodeToString(combined.Sum(nil)), nil
}
