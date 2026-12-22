package regimedetector

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	DevWarmupStartDate  = "2014-01-01"
	DevStartDate        = "2015-01-01"
	DevEndDate          = "2024-12-31"
	HoldoutStartDate    = "2025-01-01"
	DevWarmupUnixSec    = int64(1388534400)
	HoldoutStartUnixSec = int64(1735689600)
	HoldoutStartUnixMS  = int64(1735689600000)
)

var (
	ErrHoldoutDateViolation = errors.New("dev fence violation: holdout date >= 2025-01-01 refused")
	ErrNonGetMethodRefused  = errors.New("read-only http guard: non-GET method refused")
)

func ValidateDevDate(date string) error {
	if len(date) != 10 {
		return fmt.Errorf("invalid date format %q", date)
	}
	if _, err := time.Parse("2006-01-02", date); err != nil {
		return fmt.Errorf("invalid date %q: %w", date, err)
	}
	if date >= HoldoutStartDate {
		return fmt.Errorf("%w: got %s", ErrHoldoutDateViolation, date)
	}
	return nil
}

func ValidateDevUnixSec(sec int64) error {
	if sec >= HoldoutStartUnixSec {
		return fmt.Errorf("%w: unix_sec=%d", ErrHoldoutDateViolation, sec)
	}
	return nil
}

func ValidateDevUnixMS(ms int64) error {
	if ms >= HoldoutStartUnixMS {
		return fmt.Errorf("%w: unix_ms=%d", ErrHoldoutDateViolation, ms)
	}
	return nil
}

type ReadOnlyRoundTripper struct {
	Base http.RoundTripper
}

func (r *ReadOnlyRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.Method != http.MethodGet {
		method := "<nil>"
		if req != nil {
			method = req.Method
		}
		return nil, fmt.Errorf("%w: method=%s", ErrNonGetMethodRefused, method)
	}
	base := r.Base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(req)
}

func NewReadOnlyHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: &ReadOnlyRoundTripper{Base: http.DefaultTransport},
	}
}

type CacheAuditResult struct {
	FilesChecked int `json:"files_checked"`
	TotalRows    int `json:"total_rows"`
	HoldoutRows  int `json:"holdout_rows"`
}

func AuditDevCacheDir(dir string) (CacheAuditResult, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return CacheAuditResult{}, err
	}
	var res CacheAuditResult
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".csv") {
			continue
		}
		fullPath := filepath.Join(dir, entry.Name())
		rows, holdout, err := auditCSVFileForHoldout(fullPath)
		if err != nil {
			return res, fmt.Errorf("audit %s: %w", entry.Name(), err)
		}
		res.FilesChecked++
		res.TotalRows += rows
		res.HoldoutRows += holdout
	}
	if res.HoldoutRows > 0 {
		return res, fmt.Errorf("%w: found %d holdout rows across %d files", ErrHoldoutDateViolation, res.HoldoutRows, res.FilesChecked)
	}
	return res, nil
}

func findAuditColumns(header []string) (int, int) {
	dateIdx := -1
	timeMSIdx := -1
	for i, col := range header {
		switch strings.TrimSpace(strings.ToLower(col)) {
		case "date":
			dateIdx = i
		case "time_ms":
			timeMSIdx = i
		}
	}
	return dateIdx, timeMSIdx
}

func isHoldoutRow(rec []string, dateIdx, timeMSIdx int) bool {
	if dateIdx >= 0 && dateIdx < len(rec) {
		if err := ValidateDevDate(strings.TrimSpace(rec[dateIdx])); err != nil {
			return true
		}
	}
	if timeMSIdx >= 0 && timeMSIdx < len(rec) {
		ms, err := strconv.ParseInt(strings.TrimSpace(rec[timeMSIdx]), 10, 64)
		if err != nil || ValidateDevUnixMS(ms) != nil {
			return true
		}
	}
	return false
}

func auditCSVFileForHoldout(path string) (int, int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = f.Close() }()

	reader := csv.NewReader(f)
	header, err := reader.Read()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return 0, 0, nil
		}
		return 0, 0, err
	}
	dateIdx, timeMSIdx := findAuditColumns(header)
	if dateIdx < 0 && timeMSIdx < 0 {
		return 0, 0, fmt.Errorf("csv %s missing date and time_ms columns", filepath.Base(path))
	}

	rows := 0
	holdout := 0
	for {
		rec, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return rows, holdout, err
		}
		rows++
		if isHoldoutRow(rec, dateIdx, timeMSIdx) {
			holdout++
		}
	}
	return rows, holdout, nil
}
