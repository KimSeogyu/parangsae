package instrpcta

import (
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	regimedetector "github.com/KimSeogyu/parangsae/internal/sleeves/regimedetector"
)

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
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("bis ws_cbpol HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	body, err := readBounded(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read bis ws_cbpol: %w", err)
	}
	return parseBISRateCSV(bytes.NewReader(body))
}

func parseBISRateCSV(body io.Reader) ([]RatePoint, error) {
	r := csv.NewReader(body)
	header, err := r.Read()
	if err != nil {
		return nil, err
	}
	periodIdx, valueIdx, err := findBISColumns(header)
	if err != nil {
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

func findBISColumns(header []string) (int, int, error) {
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
		return -1, -1, errors.New("bis response missing TIME_PERIOD or OBS_VALUE")
	}
	return periodIdx, valueIdx, nil
}

func FetchAndCacheLiveLookback(liveCacheDir string, asOfUTC time.Time) (AlignedMarket, error) {
	if err := os.MkdirAll(liveCacheDir, 0o755); err != nil {
		return AlignedMarket{}, err
	}
	client := regimedetector.NewReadOnlyHTTPClient(30 * time.Second)
	startTime := asOfUTC.AddDate(0, 0, -420)
	endUnix := asOfUTC.Add(24 * time.Hour).Unix()

	rawBars, err := fetchAndCacheLiveBars(client, liveCacheDir, startTime.Unix(), endUnix)
	if err != nil {
		return AlignedMarket{}, err
	}
	rfPoints, err := FetchBISPolicyRates(client, startTime.Format("2006-01-02"))
	if err != nil {
		return AlignedMarket{}, fmt.Errorf("fetch live bis rf: %w", err)
	}
	if err := writeRateCSV(filepath.Join(liveCacheDir, "rf_bis_us.csv"), rfPoints); err != nil {
		return AlignedMarket{}, err
	}
	funding, liveBasis, err := fetchAndCacheLiveFunding(client, liveCacheDir, asOfUTC)
	if err != nil {
		return AlignedMarket{}, err
	}
	return AlignMarketCausal(rawBars, rfPoints, funding, liveBasis)
}

func fetchAndCacheLiveBars(client *http.Client, liveCacheDir string, startUnix, endUnix int64) (map[string][]Bar, error) {
	rawBars := make(map[string][]Bar, len(LiveYahooUniverse))
	for _, sym := range LiveYahooUniverse {
		yBars, err := regimedetector.FetchYahooDaily(client, regimedetector.YahooFetchRequest{
			Symbol:    sym,
			StartUnix: startUnix,
			EndUnix:   endUnix,
			DevMode:   false,
		})
		if err != nil {
			return nil, fmt.Errorf("fetch live yahoo %s: %w", sym, err)
		}
		bars := convertYahooBars(yBars)
		rawBars[sym] = bars
		if err := writeBarsCSV(filepath.Join(liveCacheDir, yahooCacheFileForSymbol(sym)), bars); err != nil {
			return nil, err
		}
	}
	return rawBars, nil
}

func convertYahooBars(yBars []regimedetector.DailyBar) []Bar {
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
	return bars
}

func fetchAndCacheLiveFunding(
	client *http.Client,
	liveCacheDir string,
	asOfUTC time.Time,
) (map[string][]regimedetector.FundingPoint, map[string]regimedetector.LiveBasisPoint, error) {
	fundingStartMS := asOfUTC.AddDate(0, 0, -45).UnixMilli()
	fundingEndMS := asOfUTC.UnixMilli()
	funding := make(map[string][]regimedetector.FundingPoint, len(FundingSymbols))
	liveBasis := make(map[string]regimedetector.LiveBasisPoint, len(FundingSymbols))
	for _, sym := range FundingSymbols {
		pts, err := regimedetector.FetchBinanceFundingRange(client, regimedetector.BinanceFundingRequest{
			Symbol:  sym,
			StartMS: fundingStartMS,
			EndMS:   fundingEndMS,
			DevMode: false,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("fetch live funding %s: %w", sym, err)
		}
		funding[sym] = pts
		if err := writeFundingCSV(filepath.Join(liveCacheDir, fmt.Sprintf("binance_funding_%s.csv", sym)), pts); err != nil {
			return nil, nil, err
		}
		bp, err := regimedetector.FetchBinancePremiumIndex(client, sym)
		if err != nil {
			return nil, nil, fmt.Errorf("fetch live basis %s: %w", sym, err)
		}
		liveBasis[sym] = bp
	}
	return funding, liveBasis, nil
}

func ComputeSourceHashes(moduleDir string) (map[string]string, string, error) {
	hashes := make(map[string]string)
	var files []string
	err := filepath.WalkDir(moduleDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		rel, err := filepath.Rel(moduleDir, path)
		if err != nil {
			return err
		}
		files = append(files, rel)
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
