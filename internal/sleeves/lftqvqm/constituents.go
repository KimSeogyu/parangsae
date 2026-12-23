package lftqvqm

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func fetchSP500RawCSV(client *http.Client) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, sp500CSVURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", defaultBrowserUA)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch sp500 constituents: %w", err)
	}
	body, readErr := readBounded(resp.Body, maxHTTPResponseBytes)
	_ = resp.Body.Close()
	if readErr != nil {
		return nil, fmt.Errorf("fetch sp500 constituents: %w", readErr)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch sp500 constituents HTTP %d", resp.StatusCode)
	}
	return body, nil
}

func LoadSP500Constituents(cacheDir, asOfDate string, client *http.Client) ([]Constituent, error) {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	cachePath := filepath.Join(cacheDir, fmt.Sprintf("sp500_constituents_%s.csv", strings.ReplaceAll(asOfDate, "-", "_")))
	raw, err := os.ReadFile(cachePath)
	if err != nil || len(raw) == 0 {
		raw, err = fetchSP500RawCSV(client)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(cacheDir, 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(cachePath, raw, 0o644); err != nil {
			return nil, err
		}
	}
	return ParseSP500ConstituentsCSV(string(raw))
}

func ParseSP500ConstituentsCSV(content string) ([]Constituent, error) {
	r := csv.NewReader(strings.NewReader(content))
	header, err := r.Read()
	if err != nil {
		return nil, err
	}
	col := csvColIndex(header)
	_, okSym := col["symbol"]
	_, okSec := col["gics sector"]
	_, okCIK := col["cik"]
	if !okSym || !okSec || !okCIK {
		return nil, errors.New("sp500 csv missing required columns")
	}

	seen := make(map[string]bool)
	var out []Constituent
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		c, ok := parseConstituentRecord(rec, col, seen)
		if ok {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Symbol < out[j].Symbol
	})
	return out, nil
}

func parseConstituentRecord(rec []string, col map[string]int, seen map[string]bool) (Constituent, bool) {
	rawSym, okSym := csvCell(rec, col, "symbol")
	sec, okSec := csvCell(rec, col, "gics sector")
	cik, okCIK := csvCell(rec, col, "cik")
	if !okSym || !okSec || !okCIK {
		return Constituent{}, false
	}
	sym := strings.ToUpper(rawSym)
	if sym == "" || seen[sym] {
		return Constituent{}, false
	}
	seen[sym] = true
	security := sym
	if name, ok := csvCell(rec, col, "security"); ok && name != "" {
		security = name
	}
	return Constituent{
		Symbol:     sym,
		Security:   security,
		GICSSector: sec,
		CIK:        NormalizeCIK(cik),
	}, true
}
