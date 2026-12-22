package lftqvqm

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

const (
	defaultSECUserAgent = "ParangsaeQuantResearch/1.0 (research@example.com)"
	secCompanyFactsTmpl = "https://data.sec.gov/api/xbrl/companyfacts/CIK%s.json"
	maxPeriodAgeDays    = 420
)

type SECPITClient struct {
	CacheDir    string
	UserAgent   string
	MaxCacheAge time.Duration
	Limiter     *rateLimiter
	HTTPClient  *http.Client
	MaxRetries  int
}

func NewSECPITClient(cacheDir string, maxCacheAgeDays int, client *http.Client) *SECPITClient {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	if maxCacheAgeDays <= 0 {
		maxCacheAgeDays = 7
	}
	return &SECPITClient{
		CacheDir:    cacheDir,
		UserAgent:   defaultSECUserAgent,
		MaxCacheAge: time.Duration(maxCacheAgeDays) * 24 * time.Hour,
		Limiter:     newRateLimiter(130 * time.Millisecond),
		HTTPClient:  client,
		MaxRetries:  3,
	}
}

func (c *SECPITClient) readCachedFacts(cachePath string) (CompanyFacts, bool) {
	if c.CacheDir == "" {
		return CompanyFacts{}, false
	}
	info, err := os.Stat(cachePath)
	if err != nil || time.Since(info.ModTime()) >= c.MaxCacheAge {
		return CompanyFacts{}, false
	}
	raw, err := os.ReadFile(cachePath)
	if err != nil || len(raw) == 0 {
		return CompanyFacts{}, false
	}
	var facts CompanyFacts
	if json.Unmarshal(raw, &facts) != nil {
		return CompanyFacts{}, false
	}
	return facts, true
}

func (c *SECPITClient) writeCachedFacts(cachePath, cik string, body []byte) error {
	if c.CacheDir == "" {
		return nil
	}
	if err := os.MkdirAll(c.CacheDir, 0o755); err != nil {
		return err
	}
	tmpFile, err := os.CreateTemp(c.CacheDir, fmt.Sprintf("CIK%s.*.tmp", cik))
	if err != nil {
		return err
	}
	tmp := tmpFile.Name()
	if _, err := tmpFile.Write(body); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, cachePath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (c *SECPITClient) doSECRequest(urlStr string) ([]byte, int, error) {
	req, err := http.NewRequest(http.MethodGet, urlStr, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", c.UserAgent)
	req.Header.Set("Accept", "application/json")

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	body, readErr := readBounded(resp.Body, maxSECCompanyFactsBytes)
	_ = resp.Body.Close()
	if readErr != nil {
		return nil, 0, readErr
	}
	return body, resp.StatusCode, nil
}

func (c *SECPITClient) attemptSECFetch(urlStr, cik, cachePath string) (CompanyFacts, bool, error) {
	body, status, err := c.doSECRequest(urlStr)
	if errors.Is(err, ErrResponseTooLarge) {
		return CompanyFacts{}, false, fmt.Errorf("sec CIK%s: %w", cik, err)
	}
	if err != nil {
		return CompanyFacts{}, true, err
	}
	if status == http.StatusTooManyRequests || status >= 500 {
		return CompanyFacts{}, true, fmt.Errorf("sec CIK%s HTTP %d", cik, status)
	}
	if status != http.StatusOK {
		return CompanyFacts{}, false, fmt.Errorf("sec CIK%s HTTP %d", cik, status)
	}
	var facts CompanyFacts
	if err := json.Unmarshal(body, &facts); err != nil {
		return CompanyFacts{}, false, fmt.Errorf("sec CIK%s json decode: %w", cik, err)
	}
	if err := c.writeCachedFacts(cachePath, cik, body); err != nil {
		return CompanyFacts{}, false, err
	}
	return facts, false, nil
}

func (c *SECPITClient) FetchCompanyFacts(rawCIK string) (CompanyFacts, bool, error) {
	cik := NormalizeCIK(rawCIK)
	if cik == "" {
		return CompanyFacts{}, false, fmt.Errorf("invalid cik %q", rawCIK)
	}
	cachePath := filepath.Join(c.CacheDir, fmt.Sprintf("CIK%s.json", cik))
	if facts, ok := c.readCachedFacts(cachePath); ok {
		return facts, true, nil
	}
	urlStr := fmt.Sprintf(secCompanyFactsTmpl, cik)
	maxRetries := max(c.MaxRetries, 3)
	if c.MaxRetries > 0 {
		maxRetries = c.MaxRetries
	}
	var lastErr error
	for attempt := 0; attempt < maxRetries; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(600*(1<<uint(attempt-1))) * time.Millisecond)
		}
		c.Limiter.Wait()
		facts, retryable, err := c.attemptSECFetch(urlStr, cik, cachePath)
		if err == nil {
			return facts, false, nil
		}
		if !retryable {
			return CompanyFacts{}, false, err
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("sec fetch failed")
	}
	return CompanyFacts{}, false, lastErr
}

func HasUsableCoreFacts(f PITFundamental) bool {
	return f.EBITValid && f.AssetsValid && f.Assets > 0
}

func AdjustSharesForSplits(f PITFundamental, splits []SplitEvent, asOfDate string) (PITFundamental, float64) {
	if !f.SharesValid || f.Shares <= 0 || f.SharesEnd == "" || len(splits) == 0 {
		return f, 1.0
	}
	factor := 1.0
	for _, s := range splits {
		if s.Numerator <= 0 || s.Denominator <= 0 || s.Date == "" {
			continue
		}
		if s.Date > f.SharesEnd && s.Date <= asOfDate {
			factor *= s.Numerator / s.Denominator
		}
	}
	if math.Abs(factor-1.0) > 1e-9 && factor > 0 {
		f.Shares *= factor
		f.SplitFactor = factor
		return f, factor
	}
	f.SplitFactor = 1.0
	return f, 1.0
}
